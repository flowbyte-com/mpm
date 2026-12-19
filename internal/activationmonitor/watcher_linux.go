//go:build linux

package activationmonitor

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

const inotifyWatchMask = unix.IN_CREATE | unix.IN_MODIFY | unix.IN_CLOSE_WRITE |
	unix.IN_MOVED_TO | unix.IN_MOVED_FROM | unix.IN_DELETE |
	unix.IN_DELETE_SELF | unix.IN_MOVE_SELF | unix.IN_ATTRIB

// InotifyWatcher watches the SQLite database directory (DB, WAL, SHM and
// journal siblings) for database changes. It blocks in poll(2) while idle,
// consuming no polling CPU, and uses an eventfd solely to wake a cancelled
// Wait promptly for clean shutdown.
type InotifyWatcher struct {
	fd     int
	wakeFD int
	dir    string
	dbBase string
	mu     sync.Mutex
	closed bool
}

// NewInotifyWatcher creates a Linux inotify watch for the directory holding
// dbPath. The database file itself need not be touched; its directory must
// exist.
func NewInotifyWatcher(dbPath string) (*InotifyWatcher, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, errors.New("inotify watcher: database path is empty")
	}
	dir := filepath.Dir(dbPath)
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return nil, fmt.Errorf("inotify watcher: initialize: %w", err)
	}
	wakeFD, err := unix.Eventfd(0, unix.EFD_CLOEXEC|unix.EFD_NONBLOCK)
	if err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("inotify watcher: eventfd: %w", err)
	}
	w := &InotifyWatcher{
		fd: fd, wakeFD: wakeFD, dir: dir, dbBase: filepath.Base(dbPath),
	}
	if err := w.addWatch(); err != nil {
		_ = w.Close()
		return nil, err
	}
	return w, nil
}

func (w *InotifyWatcher) addWatch() error {
	_, err := unix.InotifyAddWatch(w.fd, w.dir, inotifyWatchMask)
	if err != nil {
		return fmt.Errorf("inotify watcher: watch %s: %w", w.dir, err)
	}
	return nil
}

func (w *InotifyWatcher) relevantName(name string) bool {
	if name == "" {
		return true
	}
	name = strings.TrimRight(name, "\x00")
	if name == w.dbBase || name == w.dbBase+"-wal" ||
		name == w.dbBase+"-shm" || name == w.dbBase+"-journal" {
		return true
	}
	return false
}

// Wait blocks in poll(2) until a relevant database-directory event, a
// cancellation, or an inotify overflow/watch invalidation occurs.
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
		fds := []unix.PollFd{
			{Fd: int32(w.fd), Events: unix.POLLIN},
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
		change, ok, err := w.readEvents(buf)
		if err != nil {
			return Change{}, err
		}
		if ok {
			return change, nil
		}
	}
}

func (w *InotifyWatcher) readEvents(buf []byte) (Change, bool, error) {
	var (
		relevant bool
		missed   bool
		reason   string
		rearm    bool
	)
	for {
		n, err := unix.Read(w.fd, buf)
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
			mask := binary.LittleEndian.Uint32(buf[offset+4 : offset+8])
			nameLen := int(binary.LittleEndian.Uint32(buf[offset+12 : offset+16]))
			if 16+nameLen > n-offset || nameLen < 0 {
				return Change{}, false, errors.New("inotify watcher: malformed event")
			}
			name := string(buf[offset+16 : offset+16+nameLen])
			offset += 16 + nameLen

			if mask&unix.IN_Q_OVERFLOW != 0 {
				missed = true
				reason = "inotify_queue_overflow"
				continue
			}
			if mask&unix.IN_IGNORED != 0 {
				missed = true
				reason = "inotify_watch_invalidated"
				rearm = true
				continue
			}
			if mask&(unix.IN_DELETE_SELF|unix.IN_MOVE_SELF) != 0 {
				missed = true
				reason = "inotify_watch_self_changed"
				rearm = true
				continue
			}
			if w.relevantName(name) &&
				mask&(inotifyWatchMask|unix.IN_Q_OVERFLOW) != 0 {
				relevant = true
			}
		}
	}
	if rearm {
		if err := w.addWatch(); err != nil {
			return Change{}, false, err
		}
	}
	if missed {
		return Change{Missed: true, Reason: reason}, true, nil
	}
	if relevant {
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
