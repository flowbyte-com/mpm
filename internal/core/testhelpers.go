// Package internal — test helpers (test-only, exported so cmd/mpm/*_test.go
// and internal/tools/*_test.go can share them).
//
// This file is NOT a _test.go file because test helpers must be importable
// from sibling packages (cmd/mpm, internal/tools). The single sql.Open call
// below is whitelisted in TestDatabaseManagerIsOnlyOwnerOfSqlOpen with a
// justifying comment.
package internal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	sqlite3 "github.com/mattn/go-sqlite3"
)

// testDBCounter is incremented per call to NewTestDM, giving every test
// a uniquely-named shared-cache in-memory database. The DSN form
// `file:<unique>?mode=memory&cache=shared` is the same one already used
// by changelog_mcp_test.go / call_log_to_changelog_test.go /
// changelog_synthesis_test.go — keeps the whole codebase on one DSN
// strategy.
//
// Why cache=shared matters: bare ":memory:" gives each pooled connection
// its OWN private DB. If the schema is initialised on conn A and a query
// later lands on conn B, conn B sees an empty database. cache=shared makes
// every connection to the same `file:NAME` see the same in-memory store.
var testDBCounter int64

// PinIsolatedWorkspace points MPM_WORKSPACE at a throwaway directory for
// the duration of the test, so ambient runtime state follows the test
// instead of the operator's real installation.
//
// This is the second half of NewTestDM's hermeticity. Isolating the
// DATABASE is not enough: a surprising number of MPM operations resolve
// workspace-scoped state through config.GetMPMDir() rather than through
// the database they are operating on. active.json (and its cross-process
// lock) hold the workspace's lifecycle identity; toxicphrases.txt holds
// the workspace's phrase list. Both are reachable from ordinary memory
// and handoff writes, so a hermetic test manager that left MPM_WORKSPACE
// pointing at $HOME/.mpm would mint a session identity inside — and take
// an exclusive flock on — the operator's real files.
//
// An already-set MPM_WORKSPACE is respected and left alone: callers that
// deliberately pinned a workspace (NewTestSharedDM and friends) keep
// their choice, and this helper never clobbers intent.
//
// **But a preset is VERIFIED before it is trusted.** The earlier shape
// returned immediately on any non-empty MPM_WORKSPACE, which meant an
// INHERITED environment variable could aim a test at the operator's
// production workspace: `$HOME/.mpm` is where `active.json`, the
// cross-process lock, `toxicphrases.txt` and the database itself live.
// A test run with MPM_WORKSPACE pointing there wrote into the operator's
// installation — the in-memory database kept the ROWS out of it, but the
// workspace-scoped FILES still landed.
//
// So the preset is validated, and a preset that resolves to the
// production workspace — or to anything inside it — is REFUSED, loudly,
// before the database or the workspace is initialised. See
// ValidateTestWorkspace for the exact rule.
//
// Note: t.Setenv is incompatible with t.Parallel. A test that wants
// parallel execution cannot use a hermetic manager, because a hermetic
// manager is by definition a process-global environment change.
func PinIsolatedWorkspace(t *testing.T) {
	t.Helper()
	if err := pinIsolatedWorkspace(t); err != nil {
		t.Fatalf("refusing an unsafe MPM_WORKSPACE for a test: %v", err)
	}
}

// pinIsolatedWorkspace is the error-returning form of
// PinIsolatedWorkspace.
//
// The split exists so the refusal is directly assertable: `t.Fatalf`
// ends the test goroutine, which makes a negative test awkward to
// write. The decision — and every side effect — is identical in both
// forms: the pinned workspace is validated BEFORE the manager is
// constructed, so nothing is written to an unsafe workspace.
func pinIsolatedWorkspace(t *testing.T) error {
	t.Helper()
	if ws := os.Getenv("MPM_WORKSPACE"); ws != "" {
		if err := ValidateTestWorkspace(ws); err != nil {
			return err
		}
		return nil
	}
	// The temporary ROOT is validated before anything is created inside
	// it, so a refusal happens before a single directory is made.
	if err := ValidateTestWorkspace(os.TempDir()); err != nil {
		return fmt.Errorf("the temporary directory root is not usable as a test workspace: %w", err)
	}
	pinned := t.TempDir()
	if err := ValidateTestWorkspace(pinned); err != nil {
		return fmt.Errorf("the pinned test workspace is not safe: %w", err)
	}
	t.Setenv("MPM_WORKSPACE", pinned)
	return nil
}

// ValidateTestWorkspace reports whether ws is safe for a test to use as
// its MPM workspace.
//
// A test workspace must be DISPOSABLE. The one path that is not is the
// operator's production workspace — `$HOME/.mpm` — and anything inside
// it.
//
// The rule is deliberately BLANKET:
//
//   - equality with the production workspace is refused;
//   - any path INSIDE the production workspace is refused;
//   - a path that reaches either through `..` segments or through a
//     symlink is refused, because both are resolved before the
//     comparison;
//   - a path that cannot be resolved at all is refused, because an
//     unverifiable path cannot be cleared;
//   - an empty path is refused, because it means "no workspace given",
//     which resolves to the production workspace.
//
// A SAFE preset workspace is ACCEPTED. Tests that deliberately pin a
// disposable workspace keep their choice; the guard exists to stop an
// INHERITED environment variable from aiming a test at production, not
// to forbid deliberate pinning.
//
// This is a TEST-side guard. It is not a runtime restriction: the
// production path (config.GetMPMDir) is untouched, and a real operator
// who legitimately points MPM_WORKSPACE at `$HOME/.mpm` is unaffected.
func ValidateTestWorkspace(ws string) error {
	if strings.TrimSpace(ws) == "" {
		return fmt.Errorf("the workspace is empty, which resolves to the production workspace")
	}
	prod, err := productionWorkspacePath()
	if err != nil {
		return err
	}
	prodResolved, err := canonicalPath(prod)
	if err != nil {
		return fmt.Errorf("the production workspace cannot be verified: %w", err)
	}
	wsResolved, err := canonicalPath(ws)
	if err != nil {
		return fmt.Errorf("the workspace cannot be verified: %w", err)
	}
	if pathWithin(prodResolved, wsResolved) {
		return fmt.Errorf("the workspace %q resolves to %q, which is the production workspace or lives inside it",
			ws, wsResolved)
	}
	return nil
}

// productionWorkspacePath returns the operator's production MPM
// workspace path — `$HOME/.mpm` — WITHOUT creating it.
//
// config.GetMPMDir is deliberately NOT used for this: it calls
// os.MkdirAll on the path it returns, so asking it "where is the
// production workspace?" would CREATE the production workspace as a side
// effect of the very check that is meant to protect it.
func productionWorkspacePath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("the home directory cannot be determined, so the production workspace cannot be identified: %w", err)
	}
	return filepath.Join(home, ".mpm"), nil
}

// canonicalPath resolves p to an absolute, symlink-free path.
//
// The path need not exist. A preset workspace that has not been created
// yet is legitimate — several tests pin one and let the substrate create
// it — so when the leaf does not exist, the longest existing ancestor is
// resolved and the missing tail is re-appended.
//
// A path that cannot be resolved for any OTHER reason — a permission
// error, a symlink loop — is returned as an error: an unverifiable path
// cannot be cleared, and the guard fails closed on it.
func canonicalPath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("cannot make %q absolute: %w", p, err)
	}
	abs = filepath.Clean(abs)

	missing := ""
	current := abs
	for {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			if missing == "" {
				return resolved, nil
			}
			return filepath.Join(resolved, missing), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("cannot resolve %q: %w", current, err)
		}
		parent := filepath.Dir(current)
		if parent == current {
			// The filesystem root itself does not exist: nothing can
			// be verified from here.
			return "", fmt.Errorf("cannot resolve %q: %w", p, err)
		}
		missing = filepath.Join(filepath.Base(current), missing)
		current = parent
	}
}

// pathWithin reports whether candidate is parent itself or lies inside
// it.
//
// The comparison is path-aware, not string-prefix: filepath.Rel emits
// `..` segments for anything outside the parent, so a sibling whose name
// merely shares a prefix (`/home/v/.mpm-backup` against `/home/v/.mpm`)
// is correctly reported as OUTSIDE. A prefix comparison would get that
// wrong, and would be wrong in the dangerous direction.
func pathWithin(parent, candidate string) bool {
	if parent == candidate {
		return true
	}
	rel, err := filepath.Rel(parent, candidate)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return !filepath.IsAbs(rel)
}

// NewTestDM returns a hermetic DatabaseManager backed by an in-memory SQLite
// database. The DB lives only for the duration of the test (registered with
// t.Cleanup) and is isolated from every other test that runs in the same
// `go test` invocation — no cross-test interference, no prod-DB pollution,
// no leftover rows in ~/.mpm/src/db/mpm.db from a test run.
//
// "Hermetic" covers the whole workspace, not just the database. The helper
// pins an isolated MPM_WORKSPACE (see PinIsolatedWorkspace) so that
// workspace-scoped state — active.json and its lock, toxicphrases.txt —
// is created inside the test's own tree. Isolating the database alone
// left those files being created in the operator's real ~/.mpm by every
// handoff write and every memory save.
//
// Use this everywhere tests previously constructed a tempfile via
// `t.TempDir() + sql.Open("sqlite3", filepath.Join(tmp, "X.db"))`. The
// consolidation is deliberate: nine near-identical helpers existed before
// this, all drifting in lockstep until one of them broke (the same drift
// pattern as the WakeContextData handler-copy bug caught on 2026-07-06).
// One helper, one DSN strategy, no drift surface.
//
// Memory store callers that need both DM and DB on the same store can do:
//
//	dm := NewTestDM(t)
//	store := &MemoryStore{DM: dm, DB: &SQLiteConnection{DB: dm.SQLDB()}}
//
// (matching the pattern in cmd/mpm/call_evidence_test.go).
func NewTestDM(t *testing.T) *DatabaseManager {
	t.Helper()

	PinIsolatedWorkspace(t)

	// Every NewTestDM call gets its own unique in-memory namespace. The
	// mattn/go-sqlite3 DSN semantics: every sql.Open call against the same
	// `file:NAME?mode=memory&cache=shared` joins the same in-memory cache;
	// closing the last reference releases the memory.
	//
	// Schema initialisation is the dominant per-test cost: initUnifiedSchema
	// issues hundreds of SQLite statements (DDL, migrations, FTS setup), so a
	// fresh InitSchema per test adds up to minutes across the full suite. We
	// therefore build one migrated template database per test binary and
	// clone it into each fresh in-memory database with SQLite's online backup
	// API. The clone is a byte-for-byte copy of the exact schema (including
	// schema_migrations sentinels and FTS shadow tables) produced by the
	// production InitSchema path, and each test still gets its own isolated
	// database and connection pool.
	n := atomic.AddInt64(&testDBCounter, 1)
	dsn := fmt.Sprintf("file:mpm-memtest-%d?mode=memory&cache=shared", n)

	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		t.Fatalf("NewTestDM: sql.Open(%q): %v", dsn, err)
	}

	if err := cloneTestDMTemplate(db); err != nil {
		db.Close()
		t.Fatalf("NewTestDM: clone schema template: %v", err)
	}

	dm := NewDatabaseManagerForDB(db)
	// initUnifiedSchema's connection pragmas are a no-op for this in-memory
	// database: journal_mode=WAL does not apply to :memory:; busy_timeout
	// already defaults to the driver's 5000; and synchronous has no disk
	// to sync. No extra SQL call site is needed here.
	t.Cleanup(func() {
		// Closing the *sql.DB releases the last reference to the shared
		// cache, letting SQLite reclaim the memory immediately rather than
		// waiting for GC.
		dm.Close()
	})
	return dm
}

// NewTestFreshDM returns a hermetic in-memory DatabaseManager with no
// schema initialised yet. It exists for the small set of tests that
// exercise InitSchema itself (first-boot logging, migration probes):
// NewTestDM clones an already-migrated template and therefore cannot
// observe InitSchema's own side effects. Callers must call InitSchema
// explicitly; ordinary fixtures should use NewTestDM.
func NewTestFreshDM(t *testing.T) *DatabaseManager {
	t.Helper()

	PinIsolatedWorkspace(t)

	n := atomic.AddInt64(&testDBCounter, 1)
	dsn := fmt.Sprintf("file:mpm-memtest-%d?mode=memory&cache=shared", n)
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		t.Fatalf("NewTestFreshDM: sql.Open(%q): %v", dsn, err)
	}
	dm := NewDatabaseManagerForDB(db)
	t.Cleanup(func() { dm.Close() })
	return dm
}

// testDMTemplate holds the lazily-initialised, fully-migrated in-memory
// database that NewTestDM clones for each test. Keeping the template
// connection open and serialising clones avoids repeating InitSchema's
// several hundred DDL/migration statements per test while preserving full
// per-test isolation (each test receives its own copy).
var (
	testDMTemplateOnce sync.Once
	testDMTemplateMu   sync.Mutex

	testDMTemplateDB   *sql.DB
	testDMTemplateConn *sql.Conn
	testDMTemplateSQL  *sqlite3.SQLiteConn
	testDMTemplateErr  error
)

func initTestDMTemplate() {
	testDMTemplateOnce.Do(func() {
		dsn := "file:mpm-memtest-template?mode=memory&cache=shared"
		db, err := sql.Open("sqlite3", dsn)
		if err != nil {
			testDMTemplateErr = fmt.Errorf("sql.Open(%q): %w", dsn, err)
			return
		}
		dm := NewDatabaseManagerForDB(db)
		if err := dm.InitSchema(); err != nil {
			db.Close()
			testDMTemplateErr = fmt.Errorf("InitSchema: %w", err)
			return
		}
		conn, err := db.Conn(context.Background())
		if err != nil {
			db.Close()
			testDMTemplateErr = fmt.Errorf("pin template connection: %w", err)
			return
		}
		var sc *sqlite3.SQLiteConn
		if err := conn.Raw(func(dc any) error {
			s, ok := dc.(*sqlite3.SQLiteConn)
			if !ok {
				return fmt.Errorf("unexpected driver connection type %T", dc)
			}
			sc = s
			return nil
		}); err != nil {
			conn.Close()
			db.Close()
			testDMTemplateErr = fmt.Errorf("resolve template driver connection: %w", err)
			return
		}
		testDMTemplateDB = db
		testDMTemplateConn = conn
		testDMTemplateSQL = sc
	})
}

// cloneTestDMTemplate copies the migrated template schema into dst using
// SQLite's online backup API. dst must be a newly opened, empty database.
func cloneTestDMTemplate(dst *sql.DB) error {
	testDMTemplateMu.Lock()
	defer testDMTemplateMu.Unlock()

	initTestDMTemplate()
	if testDMTemplateErr != nil {
		return testDMTemplateErr
	}

	ctx := context.Background()
	dstConn, err := dst.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire destination connection: %w", err)
	}
	defer dstConn.Close()

	if err := dstConn.Raw(func(dc any) error {
		dstSQL, ok := dc.(*sqlite3.SQLiteConn)
		if !ok {
			return fmt.Errorf("unexpected destination driver connection type %T", dc)
		}
		backup, err := dstSQL.Backup("main", testDMTemplateSQL, "main")
		if err != nil {
			return fmt.Errorf("backup init: %w", err)
		}
		for {
			done, err := backup.Step(-1)
			if err != nil {
				_ = backup.Finish()
				return fmt.Errorf("backup step: %w", err)
			}
			if done {
				break
			}
		}
		if err := backup.Finish(); err != nil {
			return fmt.Errorf("backup finish: %w", err)
		}
		return nil
	}); err != nil {
		return err
	}
	return nil
}

// NewTestStoreOnDM returns a MemoryStore bound to an existing hermetic
// DatabaseManager — the sanctioned way for a test to build a
// MemoryStore.
//
// It exists because the obvious alternative, `NewMemoryStore("")`, is
// not a test constructor at all. `NewMemoryStore(_ string)` discards
// its path argument and always resolves `config.GetMPMDir()`, so every
// call points the store at the operator's real database. A store built
// that way is inert only until something calls InitSQLite(), which
// GetByID does automatically when s.DB == nil (memory.go:1185) — at
// which point the full DDL, including four FTS5 virtual tables, is
// written to ~/.mpm/src/db/mpm.db. The repo-wide AST guard in
// test_db_safety_test.go fails any test file that calls it.
//
// Callers that need a MemoryStore with no DatabaseManager behind it
// (to exercise InitSQLite's own DDL) should build the struct literal
// with an explicit SQLiteDBPath under t.TempDir() instead — see
// newTestStore in schema_foundation_test.go.
func NewTestStoreOnDM(t *testing.T, dm *DatabaseManager) *MemoryStore {
	t.Helper()
	if dm == nil {
		t.Fatal("NewTestStoreOnDM: nil DatabaseManager")
	}
	return &MemoryStore{
		DM:           dm,
		DB:           &SQLiteConnection{DB: dm.SQLDB()},
		SQLiteDBPath: dm.DBPath(),
		Collections:  []string{},
	}
}

// NewTestSharedDM opens a hermetic DatabaseManager with a local tmpfile
// DB and an ATTACHed shared tmpfile DB — both rooted at t.TempDir().
//
// Replaces the previous pattern of using NewDatabaseManager("") with
// only MPM_SHARED_DB set, which left the local DB pointed at the real
// workspace (~/.mpm/src/db/mpm.db). Every `make test` run polluted the
// workspace with ~22 leftover rows from TestHandlePromoteToGlobal_* and
// TestPromoteToGlobal_*.
//
// Fix: MPM_WORKSPACE redirects the local DB to a tmpdir. NewDatabaseManager
// derives its dbPath from config.GetMPMDir(), which honours MPM_WORKSPACE.
// The shared DB lives next to it in the same tmpdir. Both DBs (and the
// watchdog.jsonl that NewDatabaseManager derives from dbPath) are
// cleaned up via t.Cleanup. The previous pattern also wrote watchdog
// entries to ~/.mpm/src/db/watchdog.jsonl on every test call, which
// contributed to that file's unbounded growth.
//
// For tests that need to verify the "shared DB not attached" path
// (RecordGlobalRule / PromoteToGlobal refuse to fall through to local
// without a shared DB), see NewTestLocalOnlyDM.
func NewTestSharedDM(t *testing.T) *DatabaseManager {
	t.Helper()
	tmpDir := t.TempDir()
	t.Setenv("MPM_WORKSPACE", tmpDir)
	t.Setenv("MPM_SHARED_DB", filepath.Join(tmpDir, "shared.db"))

	dm, err := NewDatabaseManager("")
	if err != nil {
		t.Fatalf("NewTestSharedDM: NewDatabaseManager: %v", err)
	}
	t.Cleanup(func() { dm.Close() })
	return dm
}

// NewTestLocalOnlyDM opens a hermetic DatabaseManager with a local
// tmpfile DB and NO shared DB attached. For tests that exercise the
// "shared DB not configured" path. Setting MPM_WORKSPACE keeps these
// tests from polluting the workspace the way the previous pattern did
// (the previous code used NewDatabaseManager("") directly, which
// always opens ~/.mpm/src/db/mpm.db regardless of intent).
func NewTestLocalOnlyDM(t *testing.T) *DatabaseManager {
	t.Helper()
	tmpDir := t.TempDir()
	t.Setenv("MPM_WORKSPACE", tmpDir)
	t.Setenv("MPM_SHARED_DB", "")

	dm, err := NewDatabaseManager("")
	if err != nil {
		t.Fatalf("NewTestLocalOnlyDM: NewDatabaseManager: %v", err)
	}
	t.Cleanup(func() { dm.Close() })
	return dm
}

// OpenLegacyMemoriesDB builds a raw *sql.DB whose `memories` table
// mirrors the pre-2026-09-04 shape: created_at is nullable,
// INTEGER-affinity, no DEFAULT. schema_migrations is also created
// (empty) so a migration can record its sentinel.
//
// Used by tests that need to exercise the legacy DB path — the
// canonical BaseTables DDL now declares created_at NOT NULL, so any
// test that needs to simulate a NULL row or a pre-fix schema has to
// bypass NewTestDM (which would apply the modern shape). Returns
// the raw *sql.DB so callers can drive migration functions
// directly without going through DatabaseManager.
//
// Not a NewTestDM replacement — use NewTestDM whenever you don't
// specifically need the legacy shape.
func OpenLegacyMemoriesDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:legacy-memories-test?mode=memory&cache=shared")
	if err != nil {
		t.Fatalf("OpenLegacyMemoriesDB: sql.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	// Legacy-shape memories table: created_at nullable, no DEFAULT,
	// no NOT NULL. Mirrors the pre-fix d4cfbfa outcome on a database
	// that never inherited the canonical BaseTables DEFAULT clause.
	_, err = db.Exec(`
		CREATE TABLE memories (
			id TEXT PRIMARY KEY,
			collection TEXT,
			content TEXT,
			session_id TEXT,
			tags TEXT,
			metadata TEXT,
			embedding BLOB,
			weight REAL,
			confidence REAL,
			retrieval_priority REAL,
			importance REAL,
			created_at INTEGER,
			updated_at INTEGER,
			deleted_at INTEGER,
			reference_id TEXT,
			content_hash TEXT,
			is_prime_directive INTEGER,
			toxicity_score REAL,
			is_long_term INTEGER,
			reinforcement_count INTEGER,
			last_accessed_at INTEGER,
			expires_at INTEGER,
			source_db TEXT,
			source_id TEXT,
			promoted_at REAL,
			is_global INTEGER
		);
		CREATE TABLE schema_migrations (
			id TEXT PRIMARY KEY,
			applied_at INTEGER NOT NULL
		);
	`)
	if err != nil {
		t.Fatalf("OpenLegacyMemoriesDB: create legacy schema: %v", err)
	}
	return db
}
