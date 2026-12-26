//go:build linux

package activationmonitor

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// ErrObserverAlreadyRunning reports that another notification observer holds
// the single-instance lock for this database scope.
var ErrObserverAlreadyRunning = errors.New("activation monitor: another notification observer is already running for this database")

// ObserverLock is an advisory single-instance lock for the read-only
// background notification observer. It holds no database handle, writes no
// application state, and never blocks (non-blocking flock).
type ObserverLock struct {
	file *os.File
}

func observerLockPath(dbPath string) string {
	abs, err := filepath.Abs(dbPath)
	if err != nil {
		abs = filepath.Clean(dbPath)
	}
	if resolved, evalErr := filepath.EvalSymlinks(abs); evalErr == nil {
		abs = resolved
	}
	sum := sha256.Sum256([]byte(filepath.Clean(abs)))
	dir := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR"))
	if dir == "" {
		dir = os.TempDir()
	} else if st, statErr := os.Stat(dir); statErr != nil || !st.IsDir() {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "mpm-activation-observer-"+hex.EncodeToString(sum[:8])+".lock")
}

// AcquireObserverLock takes the non-blocking exclusive lock for the database
// path's observer scope. It creates only a tiny advisory lock file (no
// content) outside the workspace/database; a second observer fails closed
// with ErrObserverAlreadyRunning instead of duplicating notifications.
func AcquireObserverLock(dbPath string) (*ObserverLock, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, errors.New("activation monitor: observer lock requires a database path")
	}
	path := observerLockPath(dbPath)
	file, err := openObserverLockFile(path)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return nil, ErrObserverAlreadyRunning
		}
		return nil, fmt.Errorf("activation monitor: observer lock flock: %w", err)
	}
	return &ObserverLock{file: file}, nil
}

// ObserverLockActive probes whether a notification observer currently holds
// the single-instance lock for the database scope. It is deliberately
// read-only: it never creates the lock file, takes only a non-blocking
// shared lock on an existing file, and releases it immediately. A missing
// lock file means no observer is running.
func ObserverLockActive(dbPath string) (bool, error) {
	if strings.TrimSpace(dbPath) == "" {
		return false, errors.New("activation monitor: observer lock probe requires a database path")
	}
	path := observerLockPath(dbPath)
	file, err := os.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("activation monitor: observer lock probe open: %w", err)
	}
	defer file.Close()
	if err := unix.Flock(int(file.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return true, nil
		}
		return false, fmt.Errorf("activation monitor: observer lock probe flock: %w", err)
	}
	_ = unix.Flock(int(file.Fd()), unix.LOCK_UN)
	return false, nil
}

func openObserverLockFile(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("activation monitor: observer lock open: %w", err)
	}
	return file, nil
}

// Release unlocks and closes the advisory lock file. It is safe on nil.
func (l *ObserverLock) Release() error {
	if l == nil || l.file == nil {
		return nil
	}
	unlockErr := unix.Flock(int(l.file.Fd()), unix.LOCK_UN)
	closeErr := l.file.Close()
	l.file = nil
	if unlockErr != nil && !errors.Is(unlockErr, syscall.EBADF) {
		return unlockErr
	}
	return closeErr
}
