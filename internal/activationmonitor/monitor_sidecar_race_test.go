package activationmonitor

import (
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	core "github.com/flowbyte-com/mpm-core"
	_ "github.com/mattn/go-sqlite3"
)

const sidecarWriterHelperEnv = "MPM_TEST_SIDECAR_WRITER_HELPER"

// TestMonitorRecoversAfterSidecarReplacementDuringReopen reproduces the
// residual monitor race: the existing verified handle has its WAL removed,
// the monitor drops it and starts a read-only reopen, the SHM disappears while
// the candidate handle is open, and a separate writer commits into a
// replacement WAL/SHM generation. The monitor must reject the stale candidate
// and converge on a handle that reads the committed replacement state.
func TestMonitorRecoversAfterSidecarReplacementDuringReopen(t *testing.T) {
	ws, dbPath := diskMonitorFixture(t, false)
	old, err := reopenWorkspaceMonitor(t, ws)
	if err != nil {
		t.Fatalf("initial read-only open: %v", err)
	}
	info, err := statMainDatabase(dbPath)
	if err != nil {
		_ = old.Close()
		t.Fatalf("stat initial database: %v", err)
	}
	m := &Monitor{
		db:             old,
		dbPath:         dbPath,
		dbInfo:         info,
		dbVerified:     true,
		outputCache:    map[string]outputCacheEntry{},
		telemetryCache: map[string]telemetryCacheEntry{},
		activity:       map[string]*activityTrack{},
		replyTracks:    map[string]*replyTrack{},
		opts: Options{ReopenDB: func() (core.CoreDB, error) {
			return nil, fmt.Errorf("unconfigured reopen")
		}},
	}
	sibs, err := m.snapshotSiblingIdentities()
	if err != nil {
		_ = old.Close()
		t.Fatalf("snapshot initial sidecars: %v", err)
	}
	m.dbSiblings = sibs
	t.Cleanup(func() { _ = m.Close() })

	// The fixture test removes WAL first; this event is what makes the monitor
	// drop its verified handle and start reopening while SHM still exists.
	if err := os.Remove(dbPath + "-wal"); err != nil && !os.IsNotExist(err) {
		t.Fatalf("remove initial WAL: %v", err)
	}
	var reopenCalls int
	m.opts.ReopenDB = func() (core.CoreDB, error) {
		reopenCalls++
		candidate, err := reopenWorkspaceMonitor(t, ws)
		if err != nil {
			return nil, err
		}
		if reopenCalls != 1 {
			return candidate, nil
		}
		// The test's second sidecar removal arrives after this candidate has
		// opened. Dropping the pre-existing handle (old buggy DSN: READWRITE)
		// has already unlinked the old SHM path; the fixed read-only handle
		// leaves it present. Removing the SHM path here therefore leaves the
		// candidate holding a stale descriptor in one case and removes the
		// pre-existing sidecar in the other.
		if err := os.Remove(dbPath + "-shm"); err != nil && !os.IsNotExist(err) {
			_ = candidate.Close()
			return nil, err
		}
		if err := runSidecarWriterProcess(t, ws); err != nil {
			_ = candidate.Close()
			return nil, err
		}
		return candidate, nil
	}

	if err := m.ensureDatabase(); err != nil {
		t.Fatalf("ensureDatabase after sidecar replacement: %v", err)
	}
	if m.db == nil || m.db.SQLDB() == nil {
		t.Fatal("ensureDatabase returned without a verified handle")
	}
	var state string
	if err := m.db.SQLDB().QueryRow(
		`SELECT state FROM activation_attempts WHERE native_session_id = 'ses_disk_1'`,
	).Scan(&state); err != nil {
		t.Fatalf("query verified handle: %v", err)
	}
	if !strings.EqualFold(strings.TrimSpace(state), "succeeded") {
		t.Fatalf("verified handle state = %q, want committed succeeded", state)
	}
}

func runSidecarWriterProcess(t *testing.T, workspace string) error {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestSidecarWriterHelperProcess$", "-test.v") //nolint:gosec
	cmd.Dir = t.TempDir()
	// The child is this same test binary, an MPM-capable binary, so pin
	// MPM_WORKSPACE and HOME to temporary state rather than inheriting the
	// ambient environment's resolution paths.
	cmd.Env = append(os.Environ(),
		"MPM_WORKSPACE="+workspace,
		"HOME="+t.TempDir(),
		sidecarWriterHelperEnv+"=1",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("sidecar writer helper: %v\n%s", err, out)
	}
	return nil
}

func TestSidecarWriterHelperProcess(t *testing.T) {
	if os.Getenv(sidecarWriterHelperEnv) != "1" {
		t.Skip("helper process for TestMonitorRecoversAfterSidecarReplacementDuringReopen")
	}
	workspace := os.Getenv("MPM_WORKSPACE")
	dbPath := filepath.Join(workspace, "src", "db", "mpm.db")
	writer, err := sql.Open("sqlite3", dbPath+"?_busy_timeout=5000")
	if err != nil {
		t.Fatalf("open writer: %v", err)
	}
	tx, err := writer.Begin()
	if err != nil {
		_ = writer.Close()
		t.Fatalf("begin writer tx: %v", err)
	}
	var reqID string
	if err := tx.QueryRow(
		`SELECT request_id FROM activation_attempts WHERE native_session_id = 'ses_disk_1'`,
	).Scan(&reqID); err != nil {
		_ = tx.Rollback()
		_ = writer.Close()
		t.Fatalf("query request id: %v", err)
	}
	if _, err := tx.Exec(
		`UPDATE activation_attempts SET state = 'succeeded' WHERE native_session_id = 'ses_disk_1'`,
	); err != nil {
		_ = tx.Rollback()
		_ = writer.Close()
		t.Fatalf("update attempt: %v", err)
	}
	if _, err := tx.Exec(
		`UPDATE activation_requests SET state = 'succeeded' WHERE id = ?`, reqID,
	); err != nil {
		_ = tx.Rollback()
		_ = writer.Close()
		t.Fatalf("update request: %v", err)
	}
	if err := tx.Commit(); err != nil {
		_ = writer.Close()
		t.Fatalf("commit writer tx: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}
}
