package internal

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// MaintenanceManifest is the reviewed-candidate artifact defined by
// mh001a-r003. It contains candidate identities and state fingerprints only;
// no memory content is included.
type MaintenanceManifest struct {
	FormatVersion  string                 `json:"format_version"`
	PolicyVersion  string                 `json:"policy_version"`
	DatabaseID     MaintenanceDatabaseID  `json:"database_id"`
	Operation      string                 `json:"operation"`
	CreatedAt      int64                  `json:"created_at"`
	ExpiresAt      int64                  `json:"expires_at"`
	Candidates     []MaintenanceCandidate `json:"candidates"`
	CandidateCount int                    `json:"candidate_count"`
	PreviewCount   int                    `json:"preview_count"`
	ManifestDigest string                 `json:"manifest_digest,omitempty"`
}

type MaintenanceDatabaseID struct {
	Workspace      string `json:"workspace"`
	DBPath         string `json:"db_path"`
	ReleaseCommit  string `json:"release_commit"`
	SchemaVersion  int    `json:"schema_version"`
	MigrationCount int    `json:"migration_count"`
}

type MaintenanceCandidate struct {
	ID                 string   `json:"id"`
	EligibilityReasons []string `json:"eligibility_reasons"`
	StateFingerprint   string   `json:"state_fingerprint"`
}

type maintenanceApproval struct {
	ManifestDigest string                `json:"manifest_digest"`
	DatabaseID     MaintenanceDatabaseID `json:"database_id"`
	Operation      string                `json:"operation"`
	ApprovedIDs    []string              `json:"approved_ids"`
	CreatedAt      int64                 `json:"created_at"`
	ExpiresAt      int64                 `json:"expires_at"`
	Status         string                `json:"status"`
}

var (
	ErrMaintenanceReleaseIdentityUnavailable = errors.New("maintenance: running release identity unavailable")
	ErrMaintenanceReleaseMismatch            = errors.New("maintenance: release identity mismatch")
	ErrMaintenancePolicyMismatch             = errors.New("maintenance: policy version mismatch")
	ErrMaintenanceMissingApproval            = errors.New("maintenance: approval missing")
	ErrMaintenanceDigestMismatch             = errors.New("maintenance: manifest digest mismatch")
	ErrMaintenanceIdentityMismatch           = errors.New("maintenance: database identity mismatch")
	ErrMaintenanceExpired                    = errors.New("maintenance: approval expired")
	ErrMaintenanceOperationMismatch          = errors.New("maintenance: operation mismatch")
	ErrMaintenanceNotApproved                = errors.New("maintenance: approval not in approved state")
	ErrMaintenanceAccessDegraded             = errors.New("maintenance: access evidence degraded since approval")
)

func digestJSON(v interface{}) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// ComputeDigest sets the deterministic manifest digest. The digest field is
// excluded from the hashed representation.
func (m *MaintenanceManifest) ComputeDigest() error {
	m.ManifestDigest = ""
	d, err := digestJSON(m)
	if err != nil {
		return err
	}
	m.ManifestDigest = d
	return nil
}

// VerifyDigest recomputes and compares the manifest digest.
func (m *MaintenanceManifest) VerifyDigest() error {
	want := m.ManifestDigest
	m.ManifestDigest = ""
	d, err := digestJSON(m)
	m.ManifestDigest = want
	if err != nil {
		return err
	}
	if d != want {
		return ErrMaintenanceDigestMismatch
	}
	return nil
}

func databaseIDFromDB(db *sql.DB, workspace, dbPath, releaseCommit string) (MaintenanceDatabaseID, error) {
	id := MaintenanceDatabaseID{Workspace: workspace, DBPath: dbPath, ReleaseCommit: releaseCommit}
	if err := db.QueryRow(`PRAGMA schema_version`).Scan(&id.SchemaVersion); err != nil {
		return id, err
	}
	if err := db.QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&id.MigrationCount); err != nil {
		return id, err
	}
	return id, nil
}

// BuildMaintenanceManifest produces a read-only preview artifact for an
// operation. Only the default memory collection and non-protected rows are
// eligible.
func BuildMaintenanceManifest(db *sql.DB, workspace, dbPath, releaseCommit, operation string, now time.Time, previewLimit int) (*MaintenanceManifest, error) {
	if previewLimit <= 0 {
		previewLimit = 50
	}
	id, err := databaseIDFromDB(db, workspace, dbPath, releaseCommit)
	if err != nil {
		return nil, err
	}
	where := GenericRetentionEligibleSQL("m", false)
	if operation == "hard_delete" {
		where = GenericHardDeleteEligibleM
	}
	rows, err := db.Query(`SELECT m.id FROM memories m WHERE ` + where + ` ORDER BY m.created_at, m.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := &MaintenanceManifest{
		FormatVersion: "mpm-maintenance-candidate-manifest/v1",
		PolicyVersion: RetentionPolicyVersion,
		DatabaseID:    id,
		Operation:     operation,
		CreatedAt:     now.Unix(),
		ExpiresAt:     now.Add(24 * time.Hour).Unix(),
		Candidates:    []MaintenanceCandidate{},
	}
	for rows.Next() {
		var candidateID string
		if err := rows.Scan(&candidateID); err != nil {
			return nil, err
		}
		fp, err := candidateFingerprint(db, candidateID)
		if err != nil {
			return nil, err
		}
		m.Candidates = append(m.Candidates, MaintenanceCandidate{
			ID:                 candidateID,
			EligibilityReasons: []string{"policy:generic_retention_eligible"},
			StateFingerprint:   fp,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	m.CandidateCount = len(m.Candidates)
	if len(m.Candidates) > previewLimit {
		m.PreviewCount = previewLimit
	} else {
		m.PreviewCount = len(m.Candidates)
	}
	if err := m.ComputeDigest(); err != nil {
		return nil, err
	}
	return m, nil
}

// candidateFingerprint hashes the normative fields listed in the approved
// contract. Private memory content is not included.
type queryRower interface {
	QueryRow(query string, args ...interface{}) *sql.Row
}

func candidateFingerprint(db queryRower, id string) (string, error) {
	var (
		collection                             string
		createdAt, updatedAt, deletedAt        int64
		weight, reinforcement                  float64
		lastAccessed, expiresAt                sql.NullInt64
		isLTM, isDirective, synthetic          int
		metadataRaw, tagsRaw                   sql.NullString
		reuse, success, rmUpdated              sql.NullInt64
		rmLastRetrieved                        sql.NullInt64
		reviewDecision                         sql.NullString
		reviewedAt                             sql.NullInt64
		protected, qualifying, ageingProtected int
	)
	err := db.QueryRow(`
		SELECT m.collection, m.created_at, m.updated_at, COALESCE(m.deleted_at,0),
		       m.weight, m.reinforcement_count, m.last_accessed_at, m.expires_at,
		       COALESCE(m.is_long_term,0), COALESCE(m.is_prime_directive,0),
		       COALESCE(m.synthetic,0), m.metadata, m.tags,
		       COALESCE(r.reuse_count,0), COALESCE(r.success_count,0), r.last_retrieved_at, r.updated_at,
		       v.decision, v.reviewed_at,
		       CASE WHEN `+ProtectedWithKeepM+` THEN 1 ELSE 0 END,
		       CASE WHEN EXISTS (SELECT 1 FROM retrieval_metadata rr WHERE rr.node_id=m.id AND
		           (COALESCE(rr.success_count,0)>0 OR (COALESCE(rr.reuse_count,0)>=2 AND COALESCE(rr.last_retrieved_at,0)>=CAST(strftime('%s','now','-90 days') AS INTEGER))))
		           OR COALESCE(m.last_accessed_at,0)>0 OR COALESCE(m.reinforcement_count,0)>0
		           OR EXISTS (SELECT 1 FROM memory_reviews vv WHERE vv.memory_id=m.id AND vv.decision='keep')
		       THEN 1 ELSE 0 END,
		       CASE WHEN `+ProtectedWithKeepM+` THEN 1 ELSE 0 END
		FROM memories m
		LEFT JOIN retrieval_metadata r ON r.node_id=m.id
		LEFT JOIN memory_reviews v ON v.memory_id=m.id
		WHERE m.id = ?`, id).Scan(
		&collection, &createdAt, &updatedAt, &deletedAt,
		&weight, &reinforcement, &lastAccessed, &expiresAt,
		&isLTM, &isDirective, &synthetic, &metadataRaw, &tagsRaw,
		&reuse, &success, &rmLastRetrieved, &rmUpdated,
		&reviewDecision, &reviewedAt,
		&protected, &qualifying, &ageingProtected)
	if err != nil {
		return "", err
	}
	metadata := map[string]interface{}{}
	if metadataRaw.Valid && json.Valid([]byte(metadataRaw.String)) {
		var raw map[string]interface{}
		if json.Unmarshal([]byte(metadataRaw.String), &raw) == nil {
			for _, k := range []string{"status", "superseded", "invalidated", "retention"} {
				if v, ok := raw[k]; ok {
					metadata[k] = v
				}
			}
		}
	}
	fingerprint := map[string]interface{}{
		"collection": collection, "created_at": createdAt, "updated_at": updatedAt,
		"deleted_at": deletedAt, "weight": weight, "reinforcement_count": reinforcement,
		"last_accessed_at": nullInt(lastAccessed), "expires_at": nullInt(expiresAt),
		"is_long_term": isLTM, "is_prime_directive": isDirective, "synthetic": synthetic,
		"metadata": metadata, "tags": tagsRaw.String,
		"reuse_count": nullInt(reuse), "success_count": nullInt(success),
		"last_retrieved_at": nullInt(rmLastRetrieved), "retrieval_updated_at": nullInt(rmUpdated),
		"review_decision": reviewDecision.String, "reviewed_at": nullInt(reviewedAt),
		"protected_from_auto_prune": protected == 1, "qualifying_access": qualifying == 1,
		"protected_from_weight_ageing": ageingProtected == 1,
	}
	return digestJSON(fingerprint)
}

func nullInt(v sql.NullInt64) interface{} {
	if !v.Valid {
		return nil
	}
	return v.Int64
}

// WriteManifest writes the manifest atomically with owner-only permissions.
func WriteManifest(path string, m *MaintenanceManifest) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ReadManifest reads and verifies a manifest artifact.
func ReadManifest(path string) (*MaintenanceManifest, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m MaintenanceManifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	if err := m.VerifyDigest(); err != nil {
		return nil, err
	}
	return &m, nil
}

// CreateApproval stores an explicit reviewed-candidate approval in
// system_config. It is an accidental-execution safeguard, not an identity
// boundary.
func CreateApproval(dm *DatabaseManager, m *MaintenanceManifest, ids []string, now time.Time) error {
	if m == nil {
		return ErrMaintenanceMissingApproval
	}
	if err := m.VerifyDigest(); err != nil {
		return err
	}
	allowed := map[string]bool{}
	for _, c := range m.Candidates {
		allowed[c.ID] = true
	}
	seen := map[string]bool{}
	approved := []string{}
	for _, id := range ids {
		if !allowed[id] || seen[id] {
			continue
		}
		seen[id] = true
		approved = append(approved, id)
	}
	if len(approved) == 0 {
		return ErrMaintenanceMissingApproval
	}
	a := maintenanceApproval{
		ManifestDigest: m.ManifestDigest,
		DatabaseID:     m.DatabaseID,
		Operation:      m.Operation,
		ApprovedIDs:    approved,
		CreatedAt:      now.Unix(),
		ExpiresAt:      now.Add(24 * time.Hour).Unix(),
		Status:         "approved",
	}
	b, err := json.Marshal(a)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(b)
	_, err = dm.ExecTracked(`INSERT INTO system_config (key, raw_json, content_hash, updated_at, config_snapshot)
		VALUES (?, ?, ?, CAST(strftime('%s','now') AS INTEGER), '')`,
		5, MaintenanceApprovalPrefix+m.ManifestDigest, string(b), hex.EncodeToString(sum[:]))
	return err
}

// LoadApprovedIDs performs preliminary approval validation and returns the
// explicitly approved candidate ids. Authoritative validation still happens
// inside ApplyApprovedRetention's mutation transaction.
func LoadApprovedIDs(dm *DatabaseManager, manifestPath, operation, expectedRelease string, now time.Time) ([]string, error) {
	m, err := ReadManifest(manifestPath)
	if err != nil {
		return nil, err
	}
	if expectedRelease == "" || m.DatabaseID.ReleaseCommit != expectedRelease {
		return nil, ErrMaintenanceReleaseMismatch
	}
	if operation != "" && operation != m.Operation {
		return nil, ErrMaintenanceOperationMismatch
	}
	var raw string
	if err := dm.db.QueryRow(`SELECT raw_json FROM system_config WHERE key=?`, MaintenanceApprovalPrefix+m.ManifestDigest).Scan(&raw); err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrMaintenanceMissingApproval
		}
		return nil, err
	}
	var a maintenanceApproval
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		return nil, err
	}
	if a.Status != "approved" || a.ManifestDigest != m.ManifestDigest || a.DatabaseID != m.DatabaseID || a.Operation != m.Operation {
		return nil, ErrMaintenanceNotApproved
	}
	if now.Unix() > a.ExpiresAt {
		return nil, ErrMaintenanceExpired
	}
	if degradedSinceApproval(dm.db, a.CreatedAt) {
		return nil, ErrMaintenanceAccessDegraded
	}
	return a.ApprovedIDs, nil
}

// ApplyApprovedRetention validates and applies an approved manifest. All
// authoritative validation happens inside BEGIN IMMEDIATE; the optional
// skipped sink receives the number of approved ids skipped during revalidation.
func ApplyApprovedRetention(dm *DatabaseManager, manifestPath, operation, expectedRelease string, now time.Time, dryRun bool, skipped ...*int) (int, error) {
	recordSkipped := func() {
		if len(skipped) > 0 && skipped[0] != nil {
			*skipped[0]++
		}
	}
	m, err := ReadManifest(manifestPath)
	if err != nil {
		return 0, err
	}
	if expectedRelease == "" {
		return 0, ErrMaintenanceReleaseIdentityUnavailable
	}
	key := MaintenanceApprovalPrefix + m.ManifestDigest

	// BEGIN IMMEDIATE on a pinned connection: the write lock is acquired
	// before any validation, so concurrent appliers serialise here rather
	// than racing a deferred read-to-write upgrade.
	ctx := context.Background()
	conn, err := dm.db.Conn(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	tx := &immediateTx{conn: conn}
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return 0, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	// Authoritative validation inside the mutation transaction.
	if err := m.VerifyDigest(); err != nil {
		return 0, err
	}
	if m.PolicyVersion != RetentionPolicyVersion {
		return 0, ErrMaintenancePolicyMismatch
	}
	if m.DatabaseID.ReleaseCommit != expectedRelease || m.DatabaseID.ReleaseCommit == "" {
		return 0, ErrMaintenanceReleaseMismatch
	}
	if operation != "" && operation != m.Operation {
		return 0, ErrMaintenanceOperationMismatch
	}
	var raw string
	if err := tx.QueryRow(`SELECT raw_json FROM system_config WHERE key = ?`, key).Scan(&raw); err != nil {
		if err == sql.ErrNoRows {
			return 0, ErrMaintenanceMissingApproval
		}
		return 0, err
	}
	var approval maintenanceApproval
	if err := json.Unmarshal([]byte(raw), &approval); err != nil {
		return 0, err
	}
	if approval.ManifestDigest != m.ManifestDigest {
		return 0, ErrMaintenanceDigestMismatch
	}
	if approval.DatabaseID != m.DatabaseID {
		return 0, ErrMaintenanceIdentityMismatch
	}
	if approval.Operation != m.Operation || operation != "" && approval.Operation != operation {
		return 0, ErrMaintenanceOperationMismatch
	}
	if approval.Status != "approved" {
		return 0, ErrMaintenanceNotApproved
	}
	if now.Unix() > approval.ExpiresAt {
		return 0, ErrMaintenanceExpired
	}
	if degradedSinceApproval(tx, approval.CreatedAt) {
		return 0, ErrMaintenanceAccessDegraded
	}

	if _, err := tx.Exec(`CREATE TEMP TABLE IF NOT EXISTS mh001a_approved_ids (id TEXT PRIMARY KEY)`); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`DELETE FROM mh001a_approved_ids`); err != nil {
		return 0, err
	}
	for _, id := range approval.ApprovedIDs {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO mh001a_approved_ids (id) VALUES (?)`, id); err != nil {
			return 0, err
		}
	}

	applied := 0
	for _, id := range approval.ApprovedIDs {
		fp, err := candidateFingerprint(tx, id)
		if err == sql.ErrNoRows {
			// A missing approved row is a revalidation skip, not a failure.
			recordSkipped()
			continue
		}
		if err != nil {
			return 0, err
		}
		var expected string
		for _, c := range m.Candidates {
			if c.ID == id {
				expected = c.StateFingerprint
				break
			}
		}
		if expected == "" || expected != fp {
			recordSkipped()
			continue
		}
		where := GenericRetentionEligibleSQL("m", true) + ` AND m.id = ?`
		if approval.Operation == "hard_delete" {
			where = GenericHardDeleteEligibleM + ` AND EXISTS (SELECT 1 FROM mh001a_approved_ids ap WHERE ap.id = m.id) AND m.id = ?`
			res, err := tx.Exec(`DELETE FROM memories WHERE id IN (SELECT m.id FROM memories m WHERE `+where+`)`, id)
			if err != nil {
				return 0, err
			}
			n, _ := res.RowsAffected()
			applied += int(n)
		} else {
			res, err := tx.Exec(`UPDATE memories SET deleted_at = ? WHERE id IN (SELECT m.id FROM memories m WHERE `+where+`)`, now.Unix(), id)
			if err != nil {
				return 0, err
			}
			n, _ := res.RowsAffected()
			applied += int(n)
		}
	}
	if dryRun {
		return applied, nil
	}
	consumed := approval
	consumed.Status = "consumed"
	b, err := json.Marshal(consumed)
	if err != nil {
		return 0, err
	}
	sum := sha256.Sum256(b)
	if _, err := tx.Exec(`INSERT OR REPLACE INTO system_config (key, raw_json, content_hash, updated_at, config_snapshot)
		VALUES (?, ?, ?, CAST(strftime('%s','now') AS INTEGER), '')`, key, string(b), hex.EncodeToString(sum[:])); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	committed = true
	return applied, nil
}

// immediateTx is a write transaction opened with BEGIN IMMEDIATE on a pinned
// *sql.Conn. It satisfies queryRower and the Exec surface used by application.
type immediateTx struct {
	conn *sql.Conn
	ctx  context.Context
}

func (t *immediateTx) context() context.Context {
	if t.ctx == nil {
		return context.Background()
	}
	return t.ctx
}

func (t *immediateTx) QueryRow(query string, args ...interface{}) *sql.Row {
	return t.conn.QueryRowContext(t.context(), query, args...)
}

func (t *immediateTx) Exec(query string, args ...interface{}) (sql.Result, error) {
	return t.conn.ExecContext(t.context(), query, args...)
}

func (t *immediateTx) Commit() error {
	_, err := t.conn.ExecContext(t.context(), `COMMIT`)
	return err
}

func (t *immediateTx) Rollback() error {
	_, err := t.conn.ExecContext(t.context(), `ROLLBACK`)
	return err
}

type txDB struct{ tx *sql.Tx }

func (t txDB) QueryRow(query string, args ...interface{}) *sql.Row {
	return t.tx.QueryRow(query, args...)
}

func degradedSinceApproval(db queryRower, approvedAt int64) bool {
	var n int
	err := db.QueryRow(`SELECT count(*) FROM system_audit_log
		WHERE level='error' AND COALESCE(CAST(strftime('%s', created_at) AS INTEGER), CAST(created_at AS INTEGER)) > ? AND (message LIKE '%access_write_failed%' OR message LIKE '%degraded%')`, approvedAt).Scan(&n)
	if err != nil {
		return false
	}
	return n > 0
}
