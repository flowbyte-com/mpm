// migration_activation.go — RCN-003B3 S1: assignment-independent activation
// ledger. No foreign key to agent_tasks, no assignment claim and no lease
// authority. The epoch counter is the durable fence source (P1).
package internal

import (
	"database/sql"
	"fmt"
	"time"
)

// activationDDL is pinned by TestActivationDDLIsByteIdentical. Do not
// reformat it.
const activationDDL = `CREATE TABLE IF NOT EXISTS activation_epochs (
    scope        TEXT PRIMARY KEY NOT NULL CHECK (scope = 'activation'),
    next_epoch   INTEGER NOT NULL CHECK (next_epoch >= 1)
);
CREATE TABLE IF NOT EXISTS activation_requests (
    id              TEXT PRIMARY KEY NOT NULL
                      CHECK (typeof(id) = 'text' AND id GLOB 'req-*'
                             AND length(id) = 20
                             AND substr(id, 5) NOT GLOB '*[^0-9a-f]*'),
    project_id      TEXT NOT NULL REFERENCES projects(id) ON DELETE RESTRICT,
    requester       TEXT NOT NULL CHECK (requester = 'omega'),
    target          TEXT NOT NULL
                      CHECK (typeof(target) = 'text'
                             AND length(CAST(target AS BLOB)) BETWEEN 1 AND 64),
    message_id      TEXT NOT NULL
                      CHECK (typeof(message_id) = 'text'
                             AND length(message_id) = 20
                             AND message_id GLOB 'msg-*'
                             AND substr(message_id, 5) NOT GLOB '*[^0-9a-f]*'),
    reason          TEXT NOT NULL
                      CHECK (length(CAST(reason AS BLOB)) BETWEEN 1 AND 128),
    idempotency_key TEXT NOT NULL
                      CHECK (length(CAST(idempotency_key AS BLOB)) BETWEEN 1 AND 128),
    state           TEXT NOT NULL DEFAULT 'queued'
                      CHECK (state IN ('queued','claimed','running','succeeded','failed','stale','unavailable')),
    epoch           INTEGER NOT NULL CHECK (epoch >= 1),
    created_at      INTEGER NOT NULL CHECK (typeof(created_at) = 'integer'),
    UNIQUE (project_id, requester, idempotency_key),
    UNIQUE (project_id, requester, target, message_id, idempotency_key)
);
CREATE TABLE IF NOT EXISTS activation_attempts (
    id               TEXT PRIMARY KEY NOT NULL
                       CHECK (typeof(id) = 'text' AND id GLOB 'att-*'),
    request_id       TEXT NOT NULL REFERENCES activation_requests(id) ON DELETE RESTRICT,
    attempt          INTEGER NOT NULL CHECK (attempt >= 1),
    claim_epoch      INTEGER NOT NULL CHECK (claim_epoch >= 1),
    owner            TEXT NOT NULL CHECK (length(CAST(owner AS BLOB)) BETWEEN 1 AND 128),
    native_session_id TEXT NOT NULL CHECK (length(CAST(native_session_id AS BLOB)) BETWEEN 1 AND 128),
    state            TEXT NOT NULL DEFAULT 'claimed'
                       CHECK (state IN ('claimed','running','succeeded','failed','stale')),
    created_at       INTEGER NOT NULL CHECK (created_at >= 0),
    UNIQUE (request_id, attempt)
);
CREATE INDEX IF NOT EXISTS activation_requests_queue
    ON activation_requests(project_id, requester, state, created_at);
CREATE INDEX IF NOT EXISTS activation_attempts_request
    ON activation_attempts(request_id, claim_epoch);
`

// MigrateActivation creates the assignment-independent activation ledger and
// seeds the single durable epoch counter. It MUST run inside the fatal
// migration transaction in db.go, after MigratePigeonholes (the message
// provenance table) and MigrateAgentOrientation (project relation).
func MigrateActivation(tx *sql.Tx) error {
	const sentinel = "activation_v1"
	var applied int
	if err := tx.QueryRow(
		`SELECT COUNT(*) FROM schema_migrations WHERE id = ?`, sentinel,
	).Scan(&applied); err != nil {
		return fmt.Errorf("check %s sentinel: %w", sentinel, err)
	}
	if applied > 0 {
		return nil
	}
	if _, err := tx.Exec(activationDDL); err != nil {
		return fmt.Errorf("create activation ledger: %w", err)
	}
	if _, err := tx.Exec(
		`INSERT OR IGNORE INTO activation_epochs(scope, next_epoch) VALUES ('activation', 1)`,
	); err != nil {
		return fmt.Errorf("seed activation epoch counter: %w", err)
	}
	if _, err := tx.Exec(
		`INSERT OR IGNORE INTO schema_migrations (id, applied_at) VALUES (?, ?)`,
		sentinel, time.Now().Unix(),
	); err != nil {
		return fmt.Errorf("record %s sentinel: %w", sentinel, err)
	}
	return nil
}
