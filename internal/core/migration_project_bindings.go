// migration_project_bindings.go — operator-registered binding from a
// canonical local directory / git-repository identity to an existing live
// project in the projects substrate.
//
// WHAT THIS TABLE IS:
//
//	One row per registration of a local identity. The identity is a
//	KEY, never a project selector: a git repository is keyed by its
//	common git directory (so linked worktrees share one key), and a
//	non-git directory by its canonical path (symlinks resolved). A git
//	remote, .mpm-project-id file, path basename, lifecycle pj_ id or
//	unregistered cwd NEVER creates or selects a binding.
//
// Several keys may point at one project (for example an MPM repository
// and a gateway repository). Rebinding is explicit: the old row is
// withdrawn (with attribution) and a new row is inserted in the same
// transaction. Withdrawn rows are retained so a rebind never silently
// redirects historical mail.
//
// WHY A MIGRATION AND NOT BaseTables:
//
//	BaseTables is propagated into the cross-workspace shared schema by
//	attachShared. Bindings are workspace-local and carry a foreign key
//	to projects, which exists only in the local schema.
//
// THE SENTINEL IS WRITTEN LAST, ON PURPOSE:
//
//	DDL and sentinel share the fatal migration transaction in db.go. A
//	sentinel written first would claim a delta that a later failure
//	could roll back, so the database would skip the table forever.
package internal

import (
	"database/sql"
	"fmt"
	"time"
)

// projectBindingsDDL is the workspace-project-addressing storage.
// CREATE ... IF NOT EXISTS makes a retry safe.
const projectBindingsDDL = `CREATE TABLE IF NOT EXISTS project_bindings (
    id           INTEGER PRIMARY KEY,
    project_id   TEXT NOT NULL REFERENCES projects(id) ON DELETE RESTRICT,
    binding_key  TEXT NOT NULL CHECK (typeof(binding_key) = 'text' AND length(binding_key) > 0),
    kind         TEXT NOT NULL CHECK (kind IN ('git', 'directory')),
    created_at   INTEGER NOT NULL CHECK (typeof(created_at) = 'integer' AND created_at > 0),
    created_by   TEXT,
    withdrawn_at INTEGER CHECK (withdrawn_at IS NULL OR (typeof(withdrawn_at) = 'integer' AND withdrawn_at > 0)),
    withdrawn_by TEXT,
    CHECK ((withdrawn_at IS NULL AND withdrawn_by IS NULL)
           OR (withdrawn_at IS NOT NULL AND withdrawn_by IS NOT NULL))
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_project_bindings_live_key
    ON project_bindings(binding_key) WHERE withdrawn_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_project_bindings_project
    ON project_bindings(project_id);`

// MigrateProjectBindings creates project_bindings and its indexes.
//
// It MUST be called inside the fatal migration transaction in db.go,
// after MigrateContinuityProjectModel (the projects foreign key).
func MigrateProjectBindings(tx *sql.Tx) error {
	const sentinel = "project_bindings_v1"

	var applied int
	if err := tx.QueryRow(
		`SELECT COUNT(*) FROM schema_migrations WHERE id = ?`, sentinel,
	).Scan(&applied); err != nil {
		return fmt.Errorf("check %s sentinel: %w", sentinel, err)
	}
	if applied > 0 {
		return nil
	}

	if _, err := tx.Exec(projectBindingsDDL); err != nil {
		return fmt.Errorf("create project_bindings: %w", err)
	}

	if _, err := tx.Exec(
		`INSERT OR IGNORE INTO schema_migrations (id, applied_at) VALUES (?, ?)`,
		sentinel, time.Now().Unix(),
	); err != nil {
		return fmt.Errorf("record %s sentinel: %w", sentinel, err)
	}
	return nil
}
