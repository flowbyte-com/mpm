// migration_pigeonholes.go — Pigeonholes 001: the durable, project-scoped
// addressed-correspondence table.
//
// ONE additive table, one sentinel. The DDL is transcribed from the
// approved design (issue #258 comment 7288539962, §4) and its SHA-256 is
// pinned by TestPigeonholesDDLIsByteIdentical, so the storage cannot
// drift from the proposal without failing the build.
//
// WHY A MIGRATION AND NOT BaseTables:
//
//	BaseTables is the slice attachShared propagates into the
//	cross-workspace `shared` schema. Correspondence is project-scoped
//	inside ONE workspace; broadcasting it would leak the same mailbox
//	into every workspace that reads the shared store. It also carries a
//	foreign key to `projects`, which exists only in the local schema.
//
// THE SENTINEL IS WRITTEN LAST, ON PURPOSE:
//
//	The DDL and the sentinel share the fatal migration transaction, so a
//	failure at any point rolls the whole thing back and
//	NewDatabaseManager returns an error rather than leaving a partial
//	mailbox schema. Idempotent via the `pigeonholes_v1` sentinel; every
//	statement is itself CREATE ... IF NOT EXISTS.
package internal

import (
	"database/sql"
	"fmt"
	"time"
)

// pigeonholesDDL is the approved Pigeonholes 001 storage. Do not
// reformat it: TestPigeonholesDDLIsByteIdentical pins its SHA-256.
const pigeonholesDDL = `CREATE TABLE IF NOT EXISTS pigeonhole_messages (
    id                TEXT PRIMARY KEY NOT NULL
                      CHECK (typeof(id) = 'text'
                             AND length(id) = 20
                             AND id GLOB 'msg-*'
                             AND substr(id, 5) NOT GLOB '*[^0-9a-f]*'),
    project_id        TEXT NOT NULL
                      REFERENCES projects(id) ON DELETE RESTRICT,
    sender            TEXT NOT NULL
                      CHECK (typeof(sender) = 'text'
                             AND length(CAST(sender AS BLOB)) BETWEEN 1 AND 64),
    recipient         TEXT NOT NULL
                      CHECK (typeof(recipient) = 'text'
                             AND length(CAST(recipient AS BLOB)) BETWEEN 1 AND 64),
    subject           TEXT NOT NULL
                      CHECK (typeof(subject) = 'text'
                             AND length(CAST(subject AS BLOB)) BETWEEN 1 AND 200
                             AND length(trim(subject)) > 0),
    body              TEXT NOT NULL DEFAULT ''
                      CHECK (typeof(body) = 'text'
                             AND length(CAST(body AS BLOB)) <= 65536),
    reference         TEXT
                      CHECK (reference IS NULL
                             OR (typeof(reference) = 'text'
                                 AND length(CAST(reference AS BLOB)) BETWEEN 1 AND 2048)),
    reply_to          TEXT,
    idempotency_key   TEXT NOT NULL
                      CHECK (typeof(idempotency_key) = 'text'
                             AND length(CAST(idempotency_key AS BLOB)) BETWEEN 1 AND 128
                             AND length(trim(idempotency_key)) > 0),
    created_at        INTEGER NOT NULL
                      CHECK (typeof(created_at) = 'integer' AND created_at > 0),
    read_at           INTEGER
                      CHECK (read_at IS NULL
                             OR (typeof(read_at) = 'integer' AND read_at > 0)),
    read_by           TEXT,
    acknowledged_at   INTEGER
                      CHECK (acknowledged_at IS NULL
                             OR (typeof(acknowledged_at) = 'integer' AND acknowledged_at > 0)),
    acknowledged_by   TEXT,
    CHECK (length(trim(body)) > 0 OR reference IS NOT NULL),
    CHECK (reply_to IS NULL OR reply_to <> id),
    CHECK ((read_at IS NULL AND read_by IS NULL)
           OR (read_at IS NOT NULL AND read_by IS NOT NULL
               AND read_by = recipient)),
    CHECK ((acknowledged_at IS NULL AND acknowledged_by IS NULL)
           OR (acknowledged_at IS NOT NULL AND acknowledged_by IS NOT NULL
               AND acknowledged_by = recipient)),
    UNIQUE (project_id, sender, idempotency_key),
    UNIQUE (id, project_id),
    FOREIGN KEY (reply_to, project_id)
        REFERENCES pigeonhole_messages(id, project_id) ON DELETE RESTRICT
);

CREATE INDEX IF NOT EXISTS idx_pigeonhole_outstanding
    ON pigeonhole_messages(project_id, recipient, created_at, id)
    WHERE acknowledged_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_pigeonhole_reply
    ON pigeonhole_messages(reply_to);`

// MigratePigeonholes creates pigeonhole_messages and its indexes.
//
// It MUST be called inside the fatal migration transaction in db.go,
// after MigrateContinuityProjectModel (the projects foreign key).
func MigratePigeonholes(tx *sql.Tx) error {
	const sentinel = "pigeonholes_v1"

	var applied int
	if err := tx.QueryRow(
		`SELECT COUNT(*) FROM schema_migrations WHERE id = ?`, sentinel,
	).Scan(&applied); err != nil {
		return fmt.Errorf("check %s sentinel: %w", sentinel, err)
	}
	if applied > 0 {
		return nil
	}

	if _, err := tx.Exec(pigeonholesDDL); err != nil {
		return fmt.Errorf("create pigeonhole_messages: %w", err)
	}

	// The sentinel is written LAST so an injected failure rolls the DDL
	// back with it.
	if _, err := tx.Exec(
		`INSERT OR IGNORE INTO schema_migrations (id, applied_at) VALUES (?, ?)`,
		sentinel, time.Now().Unix(),
	); err != nil {
		return fmt.Errorf("record %s sentinel: %w", sentinel, err)
	}
	return nil
}
