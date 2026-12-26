package activationmonitor

import (
	"os"
	"path/filepath"
	"testing"
)

func TestObserverLockActiveProbeIsReadOnlyAndDetectsHolder(t *testing.T) {
	runDir := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", runDir)
	dbPath := filepath.Join(t.TempDir(), "mpm.db")

	active, err := ObserverLockActive(dbPath)
	if err != nil {
		t.Fatalf("probe absent lock: %v", err)
	}
	if active {
		t.Fatal("absent observer lock reported active")
	}
	lockPath := observerLockPath(dbPath)
	if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
		t.Fatalf("read-only probe created the lock file: err=%v", err)
	}

	lock, err := AcquireObserverLock(dbPath)
	if err != nil {
		t.Fatalf("acquire observer lock: %v", err)
	}
	active, err = ObserverLockActive(dbPath)
	if err != nil {
		t.Fatalf("probe held lock: %v", err)
	}
	if !active {
		t.Fatal("held observer lock not reported active")
	}
	if err := lock.Release(); err != nil {
		t.Fatalf("release observer lock: %v", err)
	}
	active, err = ObserverLockActive(dbPath)
	if err != nil {
		t.Fatalf("probe released lock: %v", err)
	}
	if active {
		t.Fatal("released observer lock still reported active")
	}
}
