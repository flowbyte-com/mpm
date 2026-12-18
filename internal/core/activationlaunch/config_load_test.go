package activationlaunch

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func validConfigJSON(workspace string) []byte {
	return []byte(fmt.Sprintf(
		`{"opencode_bin":"/optional/opencode","targets":{"alpha":{"workspace":%q,"agent":"build","timeout_seconds":5,"approved_choices":[{"model":"test/model","variant":"default","default":true}]}}}`,
		workspace))
}

func TestLoadConfigRequiresRegularNonSymlinkMode0600(t *testing.T) {
	workspace := t.TempDir()
	body := validConfigJSON(workspace)
	dir := t.TempDir()
	path := filepath.Join(dir, "activation-launch.json")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if cfg, err := LoadConfig(path); err != nil || cfg.Targets["alpha"].Workspace != workspace {
		t.Fatalf("valid 0600 config rejected: cfg=%+v err=%v", cfg, err)
	}

	// Loose permissions are refused exactly, with no enable/read side effect.
	for _, mode := range []os.FileMode{0o644, 0o640, 0o400, 0o700} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(path); err == nil || !strings.Contains(err.Error(), "0600") {
			t.Fatalf("mode %04o accepted or error lacks 0600: %v", mode, err)
		}
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}

	// A symlink to a valid 0600 file is refused (the link object is not a
	// regular file).
	linkPath := filepath.Join(dir, "activation-link.json")
	if err := os.Symlink(path, linkPath); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(linkPath); err == nil || !strings.Contains(strings.ToLower(err.Error()), "non-symlink") {
		t.Fatalf("symlink config accepted or error unclear: %v", err)
	}

	// Directory and device paths are refused as non-regular without reading.
	if _, err := LoadConfig(dir); err == nil || !strings.Contains(err.Error(), "regular") {
		t.Fatalf("directory config accepted or error unclear: %v", err)
	}
	if _, err := os.Stat("/dev/null"); err == nil {
		if _, err := LoadConfig("/dev/null"); err == nil || !strings.Contains(err.Error(), "regular") {
			t.Fatalf("device config accepted or error unclear: %v", err)
		}
	}

	// FIFO must be refused promptly by descriptor validation, never blocked
	// waiting for a writer.
	fifoPath := filepath.Join(dir, "activation-fifo")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	fifoErr := make(chan error, 1)
	go func() {
		_, err := LoadConfig(fifoPath)
		fifoErr <- err
	}()
	select {
	case err := <-fifoErr:
		if err == nil || !strings.Contains(err.Error(), "regular") {
			t.Fatalf("FIFO config accepted or error unclear: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("LoadConfig blocked on FIFO instead of failing closed")
	}

	// Unreadable file fails closed on open/read errors.
	if os.Geteuid() != 0 {
		if err := os.Chmod(path, 0o000); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(path); err == nil {
			t.Fatal("unreadable config accepted")
		}
		if err := os.Chmod(path, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := LoadConfig(filepath.Join(dir, "absent.json")); err == nil {
		t.Fatal("absent config accepted")
	}
}
