//go:build linux

package activationmonitor

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestInotifyWatcherDetectsDatabaseWalChange(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "mpm.db")
	if err := os.WriteFile(dbPath, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	w, err := NewInotifyWatcher(dbPath)
	if err != nil {
		t.Fatalf("NewInotifyWatcher: %v", err)
	}
	defer w.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	got := make(chan Change, 1)
	errCh := make(chan error, 1)
	go func() {
		ch, err := w.Wait(ctx)
		if err != nil {
			errCh <- err
			return
		}
		got <- ch
	}()
	// Let Wait enter poll before writing. The write itself is the event.
	time.Sleep(20 * time.Millisecond)
	if err := os.WriteFile(filepath.Join(dir, "mpm.db-wal"), []byte("wal-change"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case ch := <-got:
		if ch.Missed || ch.Reason == "" {
			t.Fatalf("change = %+v, want immediate database change", ch)
		}
	case err := <-errCh:
		t.Fatalf("Wait error: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("inotify watcher did not report the database change promptly")
	}
}

func TestInotifyWatcherCancelAndClose(t *testing.T) {
	dir := t.TempDir()
	w, err := NewInotifyWatcher(filepath.Join(dir, "mpm.db"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := w.Wait(ctx)
		errCh <- err
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-errCh:
		if err == nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("Wait on cancelled context = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Wait did not wake on context cancellation")
	}
	if err := w.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("idempotent Close: %v", err)
	}
	if _, err := NewInotifyWatcher(""); err == nil {
		t.Fatal("empty database path accepted")
	}
	// A missing database directory is watched through its nearest existing
	// ancestor so it can be recovered when recreated. Closing it must not
	// create any missing directory/files.
	missingDir := filepath.Join(t.TempDir(), "missing", "src", "db")
	wm, err := NewInotifyWatcher(filepath.Join(missingDir, "mpm.db"))
	if err != nil {
		t.Fatalf("missing watch directory should watch nearest ancestor: %v", err)
	}
	if err := wm.Close(); err != nil {
		t.Fatalf("close missing-dir watcher: %v", err)
	}
	if _, err := os.Stat(missingDir); !os.IsNotExist(err) {
		t.Fatalf("watcher created missing directory: %v", err)
	}
}

func TestInotifyWatcherOverflowIsMissedEvent(t *testing.T) {
	rf, wf, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer rf.Close()
	raw := make([]byte, 16)
	binary.LittleEndian.PutUint32(raw[0:4], 0xffffffff)
	binary.LittleEndian.PutUint32(raw[4:8], unix.IN_Q_OVERFLOW)
	binary.LittleEndian.PutUint32(raw[8:12], 0)
	binary.LittleEndian.PutUint32(raw[12:16], 0)
	if _, err := wf.Write(raw); err != nil {
		t.Fatal(err)
	}
	_ = wf.Close()
	w := &InotifyWatcher{fd: int(rf.Fd()), wakeFD: -1}
	ch, ok, err := w.readEvents(int(rf.Fd()), make([]byte, 4096))
	if err != nil || !ok {
		t.Fatalf("readEvents overflow ok=%v err=%v", ok, err)
	}
	if !ch.Missed || ch.Reason != "inotify_queue_overflow" {
		t.Fatalf("overflow change = %+v", ch)
	}
}
