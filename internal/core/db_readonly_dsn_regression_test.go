package internal

import (
	"bytes"
	"database/sql"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	readOnlyWALHelperEnv     = "MPM_TEST_READONLY_WAL_HELPER"
	readOnlyWALReadyEnv      = "MPM_TEST_READONLY_WAL_READY"
	readOnlyWALReleaseEnv    = "MPM_TEST_READONLY_WAL_RELEASE"
	readOnlyWALHelperTimeout = 10 * time.Second
)

func TestSqliteReadOnlyDSN(t *testing.T) {
	tests := []struct {
		name string
		path string
		want string
	}{
		{name: "plain path", path: "/tmp/mpm/mpm.db", want: "file:/tmp/mpm/mpm.db?mode=ro"},
		{
			name: "URI reserved characters",
			path: "/tmp/100%/mpm?db#name.db",
			want: "file:/tmp/100%25/mpm%3Fdb%23name.db?mode=ro",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SqliteReadOnlyDSN(tt.path); got != tt.want {
				t.Fatalf("SqliteReadOnlyDSN(%q) = %q, want %q", tt.path, got, tt.want)
			}
		})
	}
}

func TestSqliteReadOnlyDSN_DoesNotCreateMissingFile(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.db")
	db, err := sql.Open("sqlite3", SqliteReadOnlyDSN(missing))
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	var one int
	if err := db.QueryRow(`SELECT 1`).Scan(&one); err == nil {
		t.Fatal("read-only URI opened a missing database instead of refusing")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("read-only URI created a missing database: stat err=%v", err)
	}
}

// TestNewDatabaseManagerReadOnly_RejectsWrites pins the read-only contract of
// the underlying SQLite handle itself. The constructor's readOnly flag is only
// an API boundary; the connection must also reject writes at the SQLite layer.
func TestNewDatabaseManagerReadOnly_RejectsWrites(t *testing.T) {
	workspace := t.TempDir()
	writable, err := NewDatabaseManager(workspace)
	if err != nil {
		t.Fatalf("NewDatabaseManager: %v", err)
	}
	if _, err := writable.SQLDB().Exec(
		`CREATE TABLE readonly_write_probe (id INTEGER PRIMARY KEY, state TEXT NOT NULL)`,
	); err != nil {
		_ = writable.Close()
		t.Fatalf("create probe table: %v", err)
	}
	if _, err := writable.SQLDB().Exec(
		`INSERT INTO readonly_write_probe (id, state) VALUES (1, 'running')`,
	); err != nil {
		_ = writable.Close()
		t.Fatalf("seed probe row: %v", err)
	}
	if err := writable.Close(); err != nil {
		t.Fatalf("close writable fixture: %v", err)
	}

	readOnly, err := NewDatabaseManagerReadOnly(workspace)
	if err != nil {
		t.Fatalf("NewDatabaseManagerReadOnly: %v", err)
	}
	defer func() { _ = readOnly.Close() }()

	if _, err := readOnly.SQLDB().Exec(
		`UPDATE readonly_write_probe SET state = 'mutated' WHERE id = 1`,
	); err == nil {
		t.Fatal("read-only handle accepted a write; expected SQLite readonly error")
	} else if !strings.Contains(strings.ToLower(err.Error()), "readonly") {
		t.Fatalf("write rejection error = %v, want SQLite readonly error", err)
	}

	var state string
	if err := readOnly.SQLDB().QueryRow(
		`SELECT state FROM readonly_write_probe WHERE id = 1`,
	).Scan(&state); err != nil {
		t.Fatalf("read probe row: %v", err)
	}
	if state != "running" {
		t.Fatalf("probe state = %q after rejected write, want running", state)
	}
}

// TestNewDatabaseManagerReadOnly_EscapesURIReservedPath pins that a database
// path containing SQLite URI reserved characters (% ? #) is percent-escaped
// and still opens the intended database read-only.
func TestNewDatabaseManagerReadOnly_EscapesURIReservedPath(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace#100%?ro")
	dbPath := filepath.Join(workspace, "src", "db", "mpm.db")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatalf("mkdir fixture: %v", err)
	}
	if err := os.WriteFile(MaintenanceLockPath(workspace), nil, 0o600); err != nil {
		t.Fatalf("create maintenance lock: %v", err)
	}

	// Seed through a file URL rather than the production DSN helpers so this
	// fixture does not assume the behavior under test.
	uri := (&url.URL{Scheme: "file", Path: dbPath, RawQuery: "_busy_timeout=5000"}).String()
	seed, err := sql.Open("sqlite3", uri)
	if err != nil {
		t.Fatalf("open seed db: %v", err)
	}
	if _, err := seed.Exec(`CREATE TABLE readonly_path_probe (id INTEGER PRIMARY KEY, state TEXT NOT NULL)`); err != nil {
		_ = seed.Close()
		t.Fatalf("create probe table: %v", err)
	}
	if _, err := seed.Exec(`INSERT INTO readonly_path_probe (id, state) VALUES (1, 'running')`); err != nil {
		_ = seed.Close()
		t.Fatalf("seed probe row: %v", err)
	}
	if err := seed.Close(); err != nil {
		t.Fatalf("close seed db: %v", err)
	}

	readOnly, err := NewDatabaseManagerReadOnly(workspace)
	if err != nil {
		t.Fatalf("NewDatabaseManagerReadOnly(%q): %v", workspace, err)
	}
	defer func() { _ = readOnly.Close() }()

	var state string
	if err := readOnly.SQLDB().QueryRow(
		`SELECT state FROM readonly_path_probe WHERE id = 1`,
	).Scan(&state); err != nil {
		t.Fatalf("query escaped db path: %v", err)
	}
	if state != "running" {
		t.Fatalf("escaped path probe state = %q, want running", state)
	}
	if _, err := readOnly.SQLDB().Exec(
		`UPDATE readonly_path_probe SET state = 'mutated' WHERE id = 1`,
	); err == nil {
		t.Fatal("read-only handle on escaped path accepted a write")
	}
}

// TestReadOnlyClosePreservesReplacementWALAndCommittedState reproduces the
// cross-process WAL loss path: a read-only reader keeps the old handle open
// while its sidecars are removed and a separate writer commits into a new
// WAL/SHM generation. Closing the stale reader must not unlink the replacement
// sidecars or discard the writer's committed transaction.
//
// A child process is required: POSIX fcntl record locks are per-process, so an
// in-process writer would mask the stale close behavior.
func TestReadOnlyClosePreservesReplacementWALAndCommittedState(t *testing.T) {
	workspace := t.TempDir()
	writable, err := NewDatabaseManager(workspace)
	if err != nil {
		t.Fatalf("NewDatabaseManager: %v", err)
	}
	if _, err := writable.SQLDB().Exec(
		`CREATE TABLE readonly_wal_probe (id INTEGER PRIMARY KEY, state TEXT NOT NULL)`,
	); err != nil {
		_ = writable.Close()
		t.Fatalf("create probe table: %v", err)
	}
	if _, err := writable.SQLDB().Exec(
		`INSERT INTO readonly_wal_probe (id, state) VALUES (1, 'running')`,
	); err != nil {
		_ = writable.Close()
		t.Fatalf("seed probe row: %v", err)
	}
	dbPath := writable.DBPath()
	if err := writable.Close(); err != nil {
		t.Fatalf("close writable fixture: %v", err)
	}

	controlDir := t.TempDir()
	readyPath := filepath.Join(controlDir, "ready")
	releasePath := filepath.Join(controlDir, "release")

	child := exec.Command(os.Args[0], "-test.run=^TestReadOnlyWALHelperProcess$", "-test.v") //nolint:gosec
	child.Dir = t.TempDir()
	// This child is this same test binary, an MPM-capable binary, so it must
	// not inherit an environment that could resolve the operator's MPM state.
	// MPM_WORKSPACE and HOME are both pinned to temporary directories.
	child.Env = append(os.Environ(),
		"MPM_WORKSPACE="+workspace,
		"HOME="+t.TempDir(),
		readOnlyWALHelperEnv+"=1",
		readOnlyWALReadyEnv+"="+readyPath,
		readOnlyWALReleaseEnv+"="+releasePath,
	)
	var out bytes.Buffer
	child.Stdout = &out
	child.Stderr = &out
	if err := child.Start(); err != nil {
		t.Fatalf("start read-only helper: %v", err)
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- child.Wait() }()
	waited := false
	t.Cleanup(func() {
		if waited {
			return
		}
		_ = child.Process.Kill()
		select {
		case <-waitCh:
		case <-time.After(2 * time.Second):
		}
	})

	waitForTestFile(t, readyPath, "read-only helper ready", 5*time.Second, &out)

	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Remove(dbPath + suffix); err != nil && !os.IsNotExist(err) {
			t.Fatalf("remove stale sidecar %s: %v", suffix, err)
		}
	}

	writer, err := sql.Open("sqlite3", SqliteWriteDSN(dbPath))
	if err != nil {
		t.Fatalf("open replacement writer: %v", err)
	}
	if _, err := writer.Exec(
		`UPDATE readonly_wal_probe SET state = 'succeeded' WHERE id = 1`,
	); err != nil {
		_ = writer.Close()
		t.Fatalf("commit replacement write: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close replacement writer: %v", err)
	}

	if _, err := os.Stat(dbPath + "-wal"); err != nil {
		t.Fatalf("setup: replacement WAL missing before reader close: %v\nhelper output:\n%s", err, out.String())
	}

	if err := os.WriteFile(releasePath, []byte("close"), 0o600); err != nil {
		t.Fatalf("release read-only helper: %v", err)
	}
	select {
	case err := <-waitCh:
		waited = true
		if err != nil {
			t.Fatalf("read-only helper failed: %v\noutput:\n%s", err, out.String())
		}
	case <-time.After(readOnlyWALHelperTimeout):
		t.Fatalf("timed out waiting for read-only helper close\noutput:\n%s", out.String())
	}

	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(dbPath + suffix); err != nil {
			t.Errorf("replacement sidecar %s missing after stale read-only close: %v", suffix, err)
		}
	}

	fresh, err := NewDatabaseManagerReadOnly(workspace)
	if err != nil {
		t.Fatalf("fresh NewDatabaseManagerReadOnly: %v", err)
	}
	defer func() { _ = fresh.Close() }()
	var state string
	if err := fresh.SQLDB().QueryRow(
		`SELECT state FROM readonly_wal_probe WHERE id = 1`,
	).Scan(&state); err != nil {
		t.Fatalf("fresh reader query: %v", err)
	}
	if state != "succeeded" {
		t.Fatalf("fresh reader state = %q, want committed succeeded", state)
	}
}

// TestReadOnlyWALHelperProcess is the child half of
// TestReadOnlyClosePreservesReplacementWALAndCommittedState. It opens the
// production read-only constructor, holds the handle open until released, and
// closes it in its own process so the close's POSIX locks are independent of
// the writer and the parent test process.
func TestReadOnlyWALHelperProcess(t *testing.T) {
	if os.Getenv(readOnlyWALHelperEnv) != "1" {
		t.Skip("helper process for TestReadOnlyClosePreservesReplacementWALAndCommittedState")
	}
	workspace := os.Getenv("MPM_WORKSPACE")
	readOnly, err := NewDatabaseManagerReadOnly(workspace)
	if err != nil {
		t.Fatalf("helper NewDatabaseManagerReadOnly(%q): %v", workspace, err)
	}
	defer func() { _ = readOnly.Close() }()

	var state string
	if err := readOnly.SQLDB().QueryRow(
		`SELECT state FROM readonly_wal_probe WHERE id = 1`,
	).Scan(&state); err != nil {
		t.Fatalf("helper initial query: %v", err)
	}
	if state != "running" {
		t.Fatalf("helper initial state = %q, want running", state)
	}
	if err := os.WriteFile(os.Getenv(readOnlyWALReadyEnv), []byte(state), 0o600); err != nil {
		t.Fatalf("write ready marker: %v", err)
	}

	deadline := time.Now().Add(readOnlyWALHelperTimeout)
	for {
		if _, err := os.Stat(os.Getenv(readOnlyWALReleaseEnv)); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for release marker")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitForTestFile(t *testing.T, path, label string, timeout time.Duration, output *bytes.Buffer) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s\nhelper output:\n%s", label, output.String())
}
