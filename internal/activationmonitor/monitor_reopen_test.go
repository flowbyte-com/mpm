package activationmonitor

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	core "github.com/flowbyte-com/mpm-core"
)

const diskMonitorProject = "cpj-5555555555555555"

func diskMonitorFixture(t *testing.T, keepWriter bool) (ws, dbPath string) {
	t.Helper()
	ws = t.TempDir()
	dm, err := core.NewDatabaseManager(ws)
	if err != nil {
		t.Fatalf("NewDatabaseManager(%q): %v", ws, err)
	}
	now := time.Now().Unix()
	if _, err := dm.SQLDB().Exec(`INSERT OR IGNORE INTO projects (id) VALUES (?)`, diskMonitorProject); err != nil {
		dm.Close()
		t.Fatalf("seed project: %v", err)
	}
	if _, err := dm.SQLDB().Exec(
		`INSERT INTO activation_requests
		 (id, project_id, requester, target, message_id, reason, idempotency_key,
		  state, epoch, created_at, selected_model, selected_variant, effective_model, effective_variant)
		 VALUES ('req-0000000000000001', ?, 'omega', 'alpha', 'msg-0000000000000001', 'disk fixture', 'disk-key-1',
		  'running', 1, ?, 'provider/disk', 'default', 'provider/disk', 'default')`,
		diskMonitorProject, now-10,
	); err != nil {
		dm.Close()
		t.Fatalf("seed request: %v", err)
	}
	if _, err := dm.SQLDB().Exec(
		`INSERT INTO activation_attempts
		 (id, request_id, attempt, claim_epoch, owner, native_session_id, state, created_at,
		  selected_model, selected_variant, effective_model, effective_variant)
		 VALUES ('att-0000000000000001', 'req-0000000000000001', 1, 1, 'mpm-scheduler', 'ses_disk_1', 'running', ?,
		  'provider/disk', 'default', 'provider/disk', 'default')`,
		now-10,
	); err != nil {
		dm.Close()
		t.Fatalf("seed attempt: %v", err)
	}
	dbPath = dm.DBPath()
	if keepWriter {
		t.Cleanup(func() { _ = dm.Close() })
	} else if err := dm.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}
	return ws, dbPath
}

func reopenWorkspaceMonitor(t *testing.T, ws string) (core.CoreDB, error) {
	t.Helper()
	return core.NewDatabaseManagerReadOnly(ws)
}

func readMonitorSidecarTemplates(t *testing.T, dbPath string) map[string][]byte {
	t.Helper()
	out := make(map[string][]byte, 2)
	for _, suffix := range []string{"-wal", "-shm"} {
		body, err := os.ReadFile(dbPath + suffix)
		if err != nil {
			t.Fatalf("read %s%s: %v", dbPath, suffix, err)
		}
		out[suffix] = body
	}
	return out
}

func replaceMonitorSidecars(t *testing.T, dbPath string, bodies map[string][]byte) {
	t.Helper()
	for suffix, body := range bodies {
		tmp := dbPath + suffix + ".replacement"
		if err := os.WriteFile(tmp, body, 0o600); err != nil {
			t.Fatalf("write sidecar replacement %s: %v", suffix, err)
		}
		if err := os.Rename(tmp, dbPath+suffix); err != nil {
			t.Fatalf("replace sidecar %s: %v", suffix, err)
		}
	}
}

func TestMonitorReopenSelfCreatedSidecarsNoChurn(t *testing.T) {
	ws, dbPath := diskMonitorFixture(t, false)
	ro, err := core.NewDatabaseManagerReadOnly(ws)
	if err != nil {
		t.Fatalf("initial read-only open: %v", err)
	}
	var opens atomic.Int64
	mon, err := New(ro, Options{
		Now: func() time.Time { return time.Now() },
		ReopenDB: func() (core.CoreDB, error) {
			opens.Add(1)
			return reopenWorkspaceMonitor(t, ws)
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = mon.Close() })

	up, err := mon.Refresh(context.Background())
	if err != nil {
		t.Fatalf("startup Refresh: %v", err)
	}
	if len(up.Snapshot.ActiveSessions) != 1 || up.Snapshot.ActiveSessions[0].NativeSessionID != "ses_disk_1" {
		t.Fatalf("startup snapshot = %+v", up.Snapshot)
	}
	firstOpens := opens.Load()
	if firstOpens == 0 || firstOpens > 2 {
		t.Fatalf("startup validated reopen count = %d, want 1 or confirmation pair 2", firstOpens)
	}
	if _, err := os.Stat(dbPath + "-wal"); err != nil {
		t.Fatalf("self-created WAL sidecar missing after open: %v", err)
	}
	if _, err := os.Stat(dbPath + "-shm"); err != nil {
		t.Fatalf("self-created SHM sidecar missing after open: %v", err)
	}

	if _, err := mon.Refresh(context.Background()); err != nil {
		t.Fatalf("second Refresh: %v", err)
	}
	if got := opens.Load(); got != firstOpens {
		t.Fatalf("self-created sidecars caused reopen churn: opens %d -> %d", firstOpens, got)
	}
}

func TestMonitorReopenRejectsSidecarReplacementDuringOpen(t *testing.T) {
	ws, dbPath := diskMonitorFixture(t, true)
	bodies := readMonitorSidecarTemplates(t, dbPath)
	ro, err := core.NewDatabaseManagerReadOnly(ws)
	if err != nil {
		t.Fatalf("initial read-only open: %v", err)
	}
	var opens atomic.Int64
	var mutate atomic.Bool
	mutate.Store(true)
	mon, err := New(ro, Options{
		Now: func() time.Time { return time.Now() },
		ReopenDB: func() (core.CoreDB, error) {
			opens.Add(1)
			db, err := reopenWorkspaceMonitor(t, ws)
			if err != nil {
				return nil, err
			}
			if mutate.Load() {
				replaceMonitorSidecars(t, dbPath, bodies)
			}
			return db, nil
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = mon.Close() })

	if _, err := mon.Refresh(context.Background()); !errors.Is(err, ErrDatabaseUnavailable) {
		t.Fatalf("Refresh under sidecar replacement err = %v, want ErrDatabaseUnavailable", err)
	}
	if got := opens.Load(); got != maxDatabaseReopenAttempts {
		t.Fatalf("reopen attempts under persistent sidecar mutation = %d, want %d", got, maxDatabaseReopenAttempts)
	}

	mutate.Store(false)
	up, err := mon.Refresh(context.Background())
	if err != nil {
		t.Fatalf("Refresh after sidecar mutation stopped: %v", err)
	}
	if len(up.Snapshot.ActiveSessions) != 1 || up.Snapshot.ActiveSessions[0].NativeSessionID != "ses_disk_1" {
		t.Fatalf("snapshot after mutation stopped = %+v", up.Snapshot)
	}
}

func TestMonitorReopenRejectsSidecarRemovalDuringOpen(t *testing.T) {
	ws, dbPath := diskMonitorFixture(t, false)
	ro, err := core.NewDatabaseManagerReadOnly(ws)
	if err != nil {
		t.Fatalf("initial read-only open: %v", err)
	}
	var opens atomic.Int64
	var remove atomic.Bool
	remove.Store(true)
	mon, err := New(ro, Options{
		Now: func() time.Time { return time.Now() },
		ReopenDB: func() (core.CoreDB, error) {
			opens.Add(1)
			db, err := reopenWorkspaceMonitor(t, ws)
			if err != nil {
				return nil, err
			}
			if remove.Load() {
				for _, suffix := range []string{"-wal", "-shm"} {
					if err := os.Remove(dbPath + suffix); err != nil && !os.IsNotExist(err) {
						_ = db.Close()
						return nil, err
					}
				}
			}
			return db, nil
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = mon.Close() })

	if _, err := mon.Refresh(context.Background()); !errors.Is(err, ErrDatabaseUnavailable) {
		t.Fatalf("Refresh under sidecar removal err = %v, want ErrDatabaseUnavailable", err)
	}
	if got := opens.Load(); got != maxDatabaseReopenAttempts {
		t.Fatalf("reopen attempts under persistent sidecar removal = %d, want %d", got, maxDatabaseReopenAttempts)
	}

	remove.Store(false)
	if _, err := mon.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh after sidecar removal stopped: %v", err)
	}
}

func TestMonitorReopenStatErrorFailsClosedWithoutChurn(t *testing.T) {
	ws, dbPath := diskMonitorFixture(t, true)
	ro, err := core.NewDatabaseManagerReadOnly(ws)
	if err != nil {
		t.Fatalf("initial read-only open: %v", err)
	}
	var opens atomic.Int64
	mon, err := New(ro, Options{
		Now: func() time.Time { return time.Now() },
		ReopenDB: func() (core.CoreDB, error) {
			opens.Add(1)
			return reopenWorkspaceMonitor(t, ws)
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = mon.Close() })
	if _, err := mon.Refresh(context.Background()); err != nil {
		t.Fatalf("startup Refresh: %v", err)
	}
	baselineOpens := opens.Load()
	if baselineOpens != 1 {
		t.Fatalf("startup validated reopen count = %d, want 1", baselineOpens)
	}

	origStat := statFile
	defer func() { statFile = origStat }()
	var failWAL atomic.Bool
	failWAL.Store(true)
	statFile = func(name string) (os.FileInfo, error) {
		if failWAL.Load() && strings.HasSuffix(name, "-wal") {
			return nil, &os.PathError{Op: "stat", Path: name, Err: syscall.EACCES}
		}
		return origStat(name)
	}

	if _, err := mon.Refresh(context.Background()); !errors.Is(err, ErrDatabaseUnavailable) {
		t.Fatalf("Refresh under sidecar stat error err = %v, want ErrDatabaseUnavailable", err)
	}
	if got := opens.Load(); got != baselineOpens {
		t.Fatalf("sidecar stat error triggered reopen churn: %d -> %d", baselineOpens, got)
	}

	failWAL.Store(false)
	if _, err := mon.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh after stat error cleared: %v", err)
	}

	// ENOENT remains a positive "absent" identity distinct from other errors.
	id, err := statFileIdentity(dbPath + "-definitely-absent")
	if err != nil || id.exists {
		t.Fatalf("missing sidecar identity = %+v, err=%v; want absent,nil", id, err)
	}
	failWAL.Store(true)
	if _, err := statFileIdentity(dbPath + "-wal"); !errors.Is(err, ErrDatabaseUnavailable) {
		t.Fatalf("non-ENOENT sidecar stat error = %v, want ErrDatabaseUnavailable", err)
	}
}
