//go:build linux

package activationmonitor

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

const inotifyWatchMask = unix.IN_CREATE | unix.IN_MODIFY | unix.IN_CLOSE_WRITE |
	unix.IN_MOVED_TO | unix.IN_MOVED_FROM | unix.IN_DELETE |
	unix.IN_DELETE_SELF | unix.IN_MOVE_SELF | unix.IN_ATTRIB

type watchSpec struct {
	path  string
	kind  string // "target" (watched database dir) or "ancestor"
	child string // next path component from ancestor toward the target dir
}

// InotifyWatcher watches the SQLite database directory (DB, WAL, SHM and
// journal siblings) for database changes. It also maintains a watch on the
// nearest existing ancestor when the database directory is temporarily
// absent, so renamed/replaced directories can be re-armed without polling.
// It blocks in poll(2) while idle, consuming no polling CPU, and uses an
// eventfd solely to wake a cancelled Wait promptly for clean shutdown.
type InotifyWatcher struct {
	fd      int
	wakeFD  int
	dir     string
	dbBase  string
	mu      sync.Mutex
	closed  bool
	watches map[int]watchSpec
}

// NewInotifyWatcher creates a Linux inotify watch rooted at the directory
// holding dbPath. Missing directory components are handled by watching the
// nearest existing ancestor until re-appearance.
func NewInotifyWatcher(dbPath string) (*InotifyWatcher, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, errors.New("inotify watcher: database path is empty")
	}
	dir := filepath.Clean(filepath.Dir(dbPath))
	if _, err := os.Stat(filepath.Dir(dir)); err != nil && !os.IsNotExist(err) && !errors.Is(err, syscall.ENOTDIR) {
		return nil, fmt.Errorf("inotify watcher: stat database parent: %w", err)
	}
	wakeFD, err := unix.Eventfd(0, unix.EFD_CLOEXEC|unix.EFD_NONBLOCK)
	if err != nil {
		return nil, fmt.Errorf("inotify watcher: eventfd: %w", err)
	}
	w := &InotifyWatcher{
		fd: -1, wakeFD: wakeFD, dir: dir, dbBase: filepath.Base(dbPath),
		watches: map[int]watchSpec{},
	}
	if err := w.rearm(); err != nil {
		_ = unix.Close(wakeFD)
		return nil, err
	}
	return w, nil
}

func nearestExistingAncestor(target string) (string, string, error) {
	target = filepath.Clean(target)
	path := target
	for {
		info, err := os.Stat(path)
		if err == nil && info.IsDir() {
			rel, rerr := filepath.Rel(path, target)
			if rerr != nil {
				return "", "", rerr
			}
			if rel == "." || rel == "" {
				return path, "", nil
			}
			parts := strings.Split(rel, string(filepath.Separator))
			return path, parts[0], nil
		}
		if err != nil && !os.IsNotExist(err) && !errors.Is(err, syscall.ENOTDIR) {
			return "", "", err
		}
		parent := filepath.Dir(path)
		if parent == path {
			return "", "", fmt.Errorf("no existing directory ancestor for %s", target)
		}
		path = parent
	}
}

// rearm rebuilds the inotify watch set on a fresh descriptor. It watches the
// database directory and its parent when present; otherwise it watches the
// nearest existing ancestor for the next path component needed.
func (w *InotifyWatcher) rearm() error {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		newFD, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
		if err != nil {
			return fmt.Errorf("inotify watcher: initialize: %w", err)
		}
		watches := map[int]watchSpec{}
		add := func(path, kind, child string) error {
			wd, werr := unix.InotifyAddWatch(newFD, path, inotifyWatchMask)
			if werr != nil {
				return fmt.Errorf("inotify watcher: watch %s: %w", path, werr)
			}
			watches[wd] = watchSpec{path: path, kind: kind, child: child}
			return nil
		}
		if info, statErr := os.Stat(w.dir); statErr == nil && info.IsDir() {
			err = add(w.dir, "target", "")
			if err == nil {
				parent := filepath.Dir(w.dir)
				if pinfo, perr := os.Stat(parent); perr == nil && pinfo.IsDir() {
					err = add(parent, "ancestor", filepath.Base(w.dir))
				}
			}
		} else {
			ancestor, child, aerr := nearestExistingAncestor(w.dir)
			if aerr != nil {
				err = fmt.Errorf("inotify watcher: locate ancestor: %w", aerr)
			} else {
				err = add(ancestor, "ancestor", child)
			}
		}
		if err != nil {
			_ = unix.Close(newFD)
			lastErr = err
			if attempt < 2 {
				continue // a concurrent rename may have raced the stat/add
			}
			return fmt.Errorf("inotify watcher: arm: %w", lastErr)
		}
		w.mu.Lock()
		old := w.fd
		w.fd = newFD
		w.watches = watches
		closed := w.closed
		w.mu.Unlock()
		if closed {
			_ = unix.Close(newFD)
			return errors.New("inotify watcher: closed")
		}
		if old >= 0 {
			_ = unix.Close(old)
		}
		return nil
	}
	return fmt.Errorf("inotify watcher: arm: %w", lastErr)
}

func (w *InotifyWatcher) relevantName(name string) bool {
	if name == "" {
		return false
	}
	name = strings.TrimRight(name, "\x00")
	switch name {
	case w.dbBase, w.dbBase + "-wal", w.dbBase + "-shm", w.dbBase + "-journal",
		w.dbBase + ".lock", w.dbBase + ".schema-init.lock":
		return true
	}
	return false
}

// Wait blocks in poll(2) until a relevant database-directory event, a
// cancellation, an inotify overflow, or a watched path/directory change
// requires re-arming.
func (w *InotifyWatcher) Wait(ctx context.Context) (Change, error) {
	if w == nil {
		return Change{}, errors.New("inotify watcher: nil watcher")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Change{}, err
	}
	stop := context.AfterFunc(ctx, func() { w.wake() })
	defer stop()
	buf := make([]byte, 16*1024)
	for {
		if err := ctx.Err(); err != nil {
			return Change{}, err
		}
		w.mu.Lock()
		fd := w.fd
		closed := w.closed
		w.mu.Unlock()
		if closed || fd < 0 {
			return Change{}, errors.New("inotify watcher: closed")
		}
		fds := []unix.PollFd{
			{Fd: int32(fd), Events: unix.POLLIN},
			{Fd: int32(w.wakeFD), Events: unix.POLLIN},
		}
		n, err := unix.Poll(fds, -1)
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return Change{}, fmt.Errorf("inotify watcher: poll: %w", err)
		}
		if n < 0 {
			continue
		}
		if fds[0].Revents&unix.POLLNVAL != 0 {
			return Change{}, errors.New("inotify watcher: descriptor became invalid")
		}
		if fds[1].Revents != 0 {
			w.drainWake()
			if err := ctx.Err(); err != nil {
				return Change{}, err
			}
		}
		if fds[0].Revents&(unix.POLLIN|unix.POLLERR|unix.POLLHUP) == 0 {
			continue
		}
		if fds[0].Revents&unix.POLLIN == 0 && fds[0].Revents&(unix.POLLERR|unix.POLLHUP) != 0 {
			return Change{}, errors.New("inotify watcher: descriptor reported an error")
		}
		change, ok, err := w.readEvents(fd, buf)
		if err != nil {
			return Change{}, err
		}
		if ok {
			return change, nil
		}
	}
}

func (w *InotifyWatcher) readEvents(fd int, buf []byte) (Change, bool, error) {
	var (
		overflow        bool
		targetInvalid   bool
		ancestorChanged bool
		dbChanged       bool
	)
	for {
		n, err := unix.Read(fd, buf)
		if err != nil {
			if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EWOULDBLOCK) {
				break
			}
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return Change{}, false, fmt.Errorf("inotify watcher: read: %w", err)
		}
		if n <= 0 {
			break
		}
		offset := 0
		for offset+16 <= n {
			wd := int(int32(binary.LittleEndian.Uint32(buf[offset : offset+4])))
			mask := binary.LittleEndian.Uint32(buf[offset+4 : offset+8])
			nameLen := int(binary.LittleEndian.Uint32(buf[offset+12 : offset+16]))
			if 16+nameLen > n-offset || nameLen < 0 {
				return Change{}, false, errors.New("inotify watcher: malformed event")
			}
			name := strings.TrimRight(string(buf[offset+16:offset+16+nameLen]), "\x00")
			offset += 16 + nameLen

			if mask&unix.IN_Q_OVERFLOW != 0 {
				overflow = true
				continue
			}
			spec, ok := w.watches[wd]
			if !ok {
				// A stale descriptor from an old watch set: re-arm to avoid
				// silently relying on an obsolete watch.
				targetInvalid = true
				continue
			}
			switch spec.kind {
			case "target":
				if mask&(unix.IN_IGNORED|unix.IN_DELETE_SELF|unix.IN_MOVE_SELF) != 0 {
					targetInvalid = true
					continue
				}
				if w.relevantName(name) && mask&inotifyWatchMask != 0 {
					dbChanged = true
				}
			case "ancestor":
				if mask&(unix.IN_IGNORED|unix.IN_DELETE_SELF|unix.IN_MOVE_SELF) != 0 {
					ancestorChanged = true
					continue
				}
				if spec.child != "" && name == spec.child &&
					mask&(unix.IN_CREATE|unix.IN_DELETE|unix.IN_MOVED_TO|unix.IN_MOVED_FROM|unix.IN_ATTRIB|unix.IN_CLOSE_WRITE|unix.IN_MODIFY) != 0 {
					ancestorChanged = true
				}
			}
		}
	}
	if overflow {
		if err := w.rearm(); err != nil {
			return Change{}, false, err
		}
		return Change{Missed: true, Reason: "inotify_queue_overflow"}, true, nil
	}
	if targetInvalid || ancestorChanged {
		reason := "inotify_watch_invalidated"
		if ancestorChanged && !targetInvalid {
			reason = "inotify_target_path_changed"
		}
		if err := w.rearm(); err != nil {
			return Change{}, false, err
		}
		return Change{Missed: true, Reason: reason}, true, nil
	}
	if dbChanged {
		return Change{Reason: "database_changed"}, true, nil
	}
	return Change{}, false, nil
}

func (w *InotifyWatcher) wake() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || w.wakeFD < 0 {
		return
	}
	var one [8]byte
	binary.LittleEndian.PutUint64(one[:], 1)
	_, _ = unix.Write(w.wakeFD, one[:])
}

func (w *InotifyWatcher) drainWake() {
	var one [8]byte
	for {
		_, err := unix.Read(w.wakeFD, one[:])
		if err != nil {
			return
		}
	}
}

// Close releases the inotify and eventfd descriptors. It is idempotent.
func (w *InotifyWatcher) Close() error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	var first error
	if w.fd >= 0 {
		if err := unix.Close(w.fd); err != nil {
			first = err
		}
		w.fd = -1
	}
	if w.wakeFD >= 0 {
		if err := unix.Close(w.wakeFD); err != nil && first == nil {
			first = err
		}
		w.wakeFD = -1
	}
	return first
}
