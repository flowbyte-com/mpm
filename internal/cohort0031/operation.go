package cohort0031

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	mpmcore "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm/cohortsql"
)

type Approval struct {
	Status       string   `json:"status"`
	Digest       string   `json:"digest"`
	IDs          []string `json:"ids"`
	ExportSHA256 string   `json:"export_sha256"`
	BackupSHA256 string   `json:"backup_sha256"`
	ExpiresAt    int64    `json:"expires_at"`
	Operator     string   `json:"operator"`
	CreatedAt    int64    `json:"created_at"`
}

type Result struct {
	Digest         string            `json:"digest"`
	ManifestDigest string            `json:"manifest_digest"`
	ApprovalDigest string            `json:"approval_digest"`
	ApprovedIDs    []string          `json:"approved_ids"`
	Dispositions   map[string]string `json:"dispositions"`
	Removed        []string          `json:"removed"`
	Skipped        []string          `json:"skipped"`
	Reasons        map[string]string `json:"reasons"`
	Applied        int               `json:"applied"`
	Committed      bool              `json:"committed"`
	ApprovalStatus string            `json:"approval_status"`
	PerTable       map[string]int    `json:"per_table"`
	At             int64             `json:"at"`
}

func digestResult(r *Result) (string, error) {
	c := *r
	c.Digest = ""
	b, err := json.Marshal(&c)
	if err != nil {
		return "", err
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:]), nil
}

func Workspace() string {
	if w := os.Getenv("MPM_WORKSPACE"); w != "" {
		return w
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".mpm")
}

func DBPath(workspace string) (string, error) {
	p := filepath.Join(workspace, "src", "db", "mpm.db")
	if override := os.Getenv("MPM_DB_PATH"); override != "" && override != p {
		return "", errors.New("cohort0031: MPM_DB_PATH does not restate the workspace database")
	}
	return p, nil
}

func openDB(path string, ro bool) (*sql.DB, error) {
	dsn := "file:" + path + "?_foreign_keys=1&_busy_timeout=5000"
	if ro {
		dsn = mpmcore.SqliteReadOnlyDSN(path) + "&_foreign_keys=1&_busy_timeout=5000"
	}
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, err
	}
	if err := db.Ping(); err != nil {
		return nil, err
	}
	return db, nil
}

func openReadOnlyDB(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite3", mpmcore.SqliteReadOnlyDSN(path)+"&_foreign_keys=1&_busy_timeout=5000")
	if err != nil {
		return nil, err
	}
	if err := db.Ping(); err != nil {
		return nil, err
	}
	return db, nil
}

func manifestPath(workspace, supplied string) (string, error) {
	canonical := filepath.Join(workspace, "run", "cohort", CohortDigest, "manifest.json")
	if supplied == "" {
		return canonical, nil
	}
	abs, err := filepath.Abs(supplied)
	if err != nil {
		return "", err
	}
	cAbs, err := filepath.Abs(canonical)
	if err != nil {
		return "", err
	}
	if abs != cAbs {
		return "", errors.New("cohort0031: --manifest must name the canonical manifest path")
	}
	return abs, nil
}

func enumerateTablesConn(ctx context.Context, conn *sql.Conn) error {
	rows, err := conn.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		return err
	}
	defer rows.Close()
	accepted := map[string]bool{}
	for _, t := range AcceptedTables {
		accepted[t] = true
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		if !accepted[name] {
			return &UnexpectedCategoryError{Table: name}
		}
	}
	return rows.Err()
}

// Identity verifies utility build identity and installed release separately.
type Identity struct {
	UtilityBuild           string `json:"utility_build"`
	UtilityTree            string `json:"utility_tree"`
	UtilityDirty           string `json:"utility_dirty"`
	InstalledRelease       string `json:"installed_release"`
	InstalledCommit        string `json:"installed_commit"`
	CohortID               string `json:"cohort_id"`
	Operation              string `json:"operation"`
	PolicyVersion          string `json:"policy_version"`
	SchemaFingerprint      string `json:"schema_fingerprint"`
	SchemaFullHash         string `json:"schema_full_hash"`
	MigrationCount         int    `json:"migration_count"`
	MigrationInventoryHash string `json:"migration_inventory_hash"`
}

// IdentityReport verifies the actual installed release and database schema.
func IdentityReport(workspace string) (*Identity, error) {
	b, err := os.ReadFile(filepath.Join(workspace, "current", "RELEASE.json"))
	if err != nil {
		return nil, errors.New("cohort0031: installed release manifest unavailable: " + err.Error())
	}
	var rel struct {
		Revision string `json:"revision"`
		Commit   string `json:"commit"`
	}
	if err := json.Unmarshal(b, &rel); err != nil {
		return nil, err
	}
	dbPath, err := DBPath(workspace)
	if err != nil {
		return nil, err
	}
	db, err := openReadOnlyDB(dbPath)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	fp, full, err := cohortsql.SchemaIdentity(db)
	if err != nil {
		return nil, err
	}
	mih, err := cohortsql.MigrationInventoryHash(context.Background(), db)
	if err != nil {
		return nil, err
	}
	var migrations int
	if err := db.QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&migrations); err != nil {
		return nil, err
	}
	out := &Identity{
		UtilityBuild: BuildCommit(), UtilityTree: SourceTree, UtilityDirty: SourceDirty,
		InstalledRelease: rel.Revision, InstalledCommit: rel.Commit,
		CohortID: CohortDigest, Operation: Operation, PolicyVersion: PolicyVersion,
		SchemaFingerprint: fp, SchemaFullHash: full, MigrationCount: migrations, MigrationInventoryHash: mih,
	}
	if rel.Revision != SupportedRelease || rel.Commit != SupportedReleaseCommit {
		return out, errors.New("cohort0031: installed release identity mismatch")
	}
	if fp != SchemaFingerprint || full != SchemaFullHash || migrations != 26 || mih != MigrationInventoryHash {
		return out, errors.New("cohort0031: unsupported database schema identity")
	}
	if BuildCommit() == "" || BuildCommit() == "unknown" || SourceTree == "" || SourceDirty == "" || SourceDirty == "unknown" {
		return out, errors.New("cohort0031: incomplete utility build identity")
	}
	if _, err := CohortIDs(); err != nil {
		return out, err
	}
	return out, nil
}

func LoadPriorSkipped(workspace, digest string) ([]string, error) {
	fixed := map[string]bool{}
	ids, err := CohortIDs()
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		fixed[id] = true
	}
	m, err := LoadManifest(filepath.Join(workspace, "run", "cohort", CohortDigest, "manifest.json"))
	if err != nil {
		return nil, err
	}
	if m.Digest != digest {
		return nil, ErrAuthority
	}
	b, err := os.ReadFile(filepath.Join(workspace, "run", "cohort", CohortDigest, "result.json"))
	if err != nil {
		return nil, err
	}
	var r Result
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	dg, err := digestResult(&r)
	if err != nil || dg != r.Digest || !r.Committed || r.Applied <= 0 ||
		r.ManifestDigest != m.Digest || r.ApprovalDigest != m.Digest {
		return nil, errors.New("cohort0031: prior result is not an authoritative committed partial result")
	}
	// Verify the prior approval was consumed.
	db, err := openReadOnlyDB(filepath.Join(workspace, "src/db/mpm.db"))
	if err != nil {
		return nil, err
	}
	var raw string
	err = db.QueryRow(`SELECT raw_json FROM system_config WHERE key=?`, ApprovalPrefix+m.Digest).Scan(&raw)
	db.Close()
	if err != nil {
		return nil, err
	}
	var a Approval
	if json.Unmarshal([]byte(raw), &a) != nil || a.Status != "consumed" || !sameIDs(a.IDs, r.ApprovedIDs) {
		return nil, errors.New("cohort0031: prior approval does not match committed result")
	}
	removed := map[string]bool{}
	skipped := map[string]bool{}
	for _, id := range r.Removed {
		removed[id] = true
	}
	for _, id := range r.Skipped {
		skipped[id] = true
	}
	if len(removed)+len(skipped) != len(r.ApprovedIDs) || len(r.Removed) != r.Applied {
		return nil, errors.New("cohort0031: prior result accounting mismatch")
	}
	priorIDs := map[string]bool{}
	for _, id := range m.IDs {
		priorIDs[id] = true
	}
	var out []string
	for _, id := range r.Skipped {
		if fixed[id] && priorIDs[id] && !removed[id] {
			out = append(out, id)
		} else {
			return nil, errors.New("cohort0031: resume candidate outside prior skipped set")
		}
	}
	if len(out) == 0 {
		return nil, errors.New("cohort0031: prior manifest has no skipped fixed-cohort candidates")
	}
	return out, nil
}

// Prepare runs read-only preparation.
func Prepare(workspace, supplied, resume string) (*Manifest, error) {
	if _, err := manifestPath(workspace, supplied); err != nil {
		return nil, err
	}
	dbPath, err := DBPath(workspace)
	if err != nil {
		return nil, err
	}
	db, err := openDB(dbPath, true)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	ids, err := CohortIDs()
	if err != nil {
		return nil, err
	}
	m, _, _, err := PrepareArtifacts(db, workspace, dbPath, BuildCommit(), ids, resume)
	return m, err
}

// Approve verifies artifacts and writes a separate cohort-specific approval.
func Approve(workspace, supplied, operator string, utilityBuild string) (*Approval, error) {
	path, err := manifestPath(workspace, supplied)
	if err != nil {
		return nil, err
	}
	m, err := LoadManifest(path)
	if err != nil {
		return nil, err
	}
	if isRetired(workspace) {
		return nil, errors.New("cohort0031: utility retired")
	}
	ident, err := IdentityReport(workspace)
	if err != nil {
		return nil, err
	}
	if m.UtilityBuild != utilityBuild {
		return nil, errors.New("cohort0031: utility build identity mismatch")
	}
	if m.UtilityTree != ident.UtilityTree || m.UtilityDirty != ident.UtilityDirty || m.SourceTree != ident.UtilityTree {
		return nil, errors.New("cohort0031: source tree identity mismatch")
	}
	if m.InstalledRelease != ident.InstalledRelease || m.InstalledCommit != ident.InstalledCommit || m.SourceCommit != BuildCommit() {
		return nil, errors.New("cohort0031: source or installed release identity mismatch")
	}
	if m.SchemaFingerprint != ident.SchemaFingerprint || m.SchemaFullHash != ident.SchemaFullHash || m.MigrationCount != ident.MigrationCount || m.MigrationInventoryHash != ident.MigrationInventoryHash {
		return nil, errors.New("cohort0031: schema identity mismatch")
	}
	if err := VerifyArtifacts(m, workspace); err != nil {
		return nil, err
	}
	dbPath, err := DBPath(workspace)
	if err != nil {
		return nil, err
	}
	db, err := openDB(dbPath, false)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	if _, err := EnumerateTables(db); err != nil {
		return nil, err
	}
	var priorRaw, priorHash string
	err = db.QueryRow(`SELECT raw_json, content_hash FROM system_config WHERE key=?`, ApprovalPrefix+m.Digest).Scan(&priorRaw, &priorHash)
	if err == nil {
		var prior Approval
		if json.Unmarshal([]byte(priorRaw), &prior) == nil {
			if prior.Status == "consumed" || priorHash != hashJSON(&prior) {
				return nil, errors.New("cohort0031: approval already consumed or hash inconsistent")
			}
		}
	} else if err != sql.ErrNoRows {
		return nil, err
	}
	a := &Approval{Status: "approved", Digest: m.Digest, IDs: m.IDs, ExportSHA256: m.ExportSHA256,
		BackupSHA256: m.BackupSHA256, ExpiresAt: time.Now().Add(24 * time.Hour).Unix(),
		Operator: operator, CreatedAt: time.Now().Unix()}
	b, _ := json.Marshal(a)
	_, err = db.Exec(`INSERT OR REPLACE INTO system_config (key, raw_json, content_hash) VALUES (?, ?, ?)`,
		ApprovalPrefix+m.Digest, string(b), hashJSON(a))
	if err != nil {
		return nil, err
	}
	return a, nil
}

// Execute performs the authoritative one-off removal.
func Execute(workspace, supplied, utilityBuild string) (*Result, error) {
	path, err := manifestPath(workspace, supplied)
	if err != nil {
		return nil, err
	}
	m, err := LoadManifest(path)
	if err != nil {
		return nil, err
	}
	if _, err := IdentityReport(workspace); err != nil {
		return nil, err
	}
	if m.UtilityBuild != utilityBuild {
		return nil, errors.New("cohort0031: utility build identity mismatch")
	}
	if m.InstalledRelease != SupportedRelease || m.SourceCommit != utilityBuild {
		return nil, errors.New("cohort0031: source or installed release identity mismatch")
	}
	if isRetired(workspace) {
		return nil, errors.New("cohort0031: utility retired")
	}
	// Artifact-level verification before taking the write lock.
	if err := VerifyArtifacts(m, workspace); err != nil {
		return nil, err
	}
	dbPath, err := DBPath(workspace)
	if err != nil {
		return nil, err
	}
	db, err := openDB(dbPath, false)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return nil, err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(ctx, `ROLLBACK`)
		}
	}()
	if err := enumerateTablesConn(ctx, conn); err != nil {
		return nil, err
	}
	mih, err := cohortsql.MigrationInventoryHash(ctx, conn)
	if err != nil || mih != m.MigrationInventoryHash {
		return nil, errors.New("cohort0031: migration inventory mismatch")
	}

	// Authoritative approval revalidation inside the transaction.
	var raw string
	if err := conn.QueryRowContext(ctx, `SELECT raw_json FROM system_config WHERE key=?`, ApprovalPrefix+m.Digest).Scan(&raw); err != nil {
		return nil, err
	}
	var a Approval
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		return nil, err
	}
	if a.Status != "approved" || a.Digest != m.Digest || a.ExpiresAt <= time.Now().Unix() ||
		a.ExportSHA256 != m.ExportSHA256 || a.BackupSHA256 != m.BackupSHA256 || !sameIDs(a.IDs, m.IDs) {
		return nil, ErrAuthority
	}
	var storedHash string
	if err := conn.QueryRowContext(ctx, `SELECT content_hash FROM system_config WHERE key=?`, ApprovalPrefix+m.Digest).Scan(&storedHash); err != nil || storedHash != hashJSON(&a) {
		return nil, errors.New("cohort0031: approval content hash mismatch")
	}
	// Artifact identities are re-verified inside the transaction to prevent
	// substitution between validation and execution.
	if err := VerifyArtifacts(m, workspace); err != nil {
		return nil, err
	}
	exportPath := filepath.Join(workspace, "run", "cohort", CohortDigest, "export-"+m.ExportID+".json")
	ex, err := LoadExport(exportPath)
	if err != nil {
		return nil, err
	}
	// Authoritative re-check inside the pinned transaction prevents an
	// identity substitution between the pre-lock and in-transaction stages.
	if err := verifyArtifactOrigin(m, ex, workspace); err != nil {
		return nil, err
	}

	fixed := map[string]bool{}
	all, _ := CohortIDs()
	for _, id := range all {
		fixed[id] = true
	}
	result := &Result{Digest: m.Digest, ManifestDigest: m.Digest, ApprovalDigest: a.Digest,
		ApprovedIDs: a.IDs, Dispositions: map[string]string{}, Reasons: map[string]string{},
		PerTable: map[string]int{}, ApprovalStatus: "approved", At: time.Now().Unix()}
	predicate := IndependentProtectionPredicate()
	accountingTables := []string{"memories", "evidence", "memory_revisions", "artifact_provenance",
		"retrieval_metadata", "memory_settling_baselines", "memories_fts"}
	beforeCounts := map[string]int{}
	for _, t := range accountingTables {
		n, err := cohortsql.TableCount(ctx, conn, t)
		if err != nil {
			return nil, err
		}
		beforeCounts[t] = n
	}
candidateLoop:
	for _, id := range a.IDs {
		if !fixed[id] {
			return nil, ErrAuthority
		}
		memRows, err := cohortsql.RowsWhereCtx(ctx, conn, "memories", "id=?", id)
		if err != nil {
			return nil, err
		}
		if len(memRows) != 1 {
			result.Skipped = append(result.Skipped, id)
			result.Reasons[id] = "missing_candidate"
			result.Dispositions[id] = "skipped"
			continue
		}
		currentMem := hashJSON(encodeRow(memRows[0]))
		currentDep, err := DependencyFingerprintCtx(ctx, conn, id)
		if err != nil {
			return nil, err
		}
		fp, ok := m.Fingerprints[id]
		if !ok || currentMem != fp.Memory || currentDep != fp.Dependency {
			result.Skipped = append(result.Skipped, id)
			result.Reasons[id] = "state_fingerprint_changed"
			result.Dispositions[id] = "skipped"
			continue
		}
		// Independent rowid-based current-state comparison: a subsequent FTS
		// change is an individual skip, not a whole-operation refusal.
		currentFTS, err := ftsRowsForID(ctx, conn, id)
		if err != nil {
			return nil, err
		}
		var expDepMap map[string]json.RawMessage
		if err := json.Unmarshal(ex.Dependencies[id], &expDepMap); err != nil {
			return nil, err
		}
		var expFTS [][]cell
		if err := json.Unmarshal(expDepMap["memories_fts"], &expFTS); err != nil {
			return nil, err
		}
		if hashJSON(currentFTS) != hashJSON(expFTS) {
			result.Skipped = append(result.Skipped, id)
			result.Reasons[id] = "state_fingerprint_changed"
			result.Dispositions[id] = "skipped"
			continue
		}
		var expRow []cell
		if err := json.Unmarshal(ex.Rows[id], &expRow); err != nil || hashJSON(expRow) != fp.Memory {
			result.Skipped = append(result.Skipped, id)
			result.Reasons[id] = "export_state_mismatch"
			result.Dispositions[id] = "skipped"
			continue
		}
		var expDep map[string]json.RawMessage
		if err := json.Unmarshal(ex.Dependencies[id], &expDep); err != nil || hashJSON(expDep) != fp.Dependency {
			result.Skipped = append(result.Skipped, id)
			result.Reasons[id] = "export_dependency_mismatch"
			result.Dispositions[id] = "skipped"
			continue
		}
		protected, err := cohortsql.ProtectedCtx(ctx, conn, predicate, id)
		if err != nil {
			return nil, err
		}
		if protected {
			result.Skipped = append(result.Skipped, id)
			result.Reasons[id] = "independent_canonical_protection"
			result.Dispositions[id] = "skipped"
			continue
		}
		var keep int
		if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM memory_reviews WHERE memory_id=? AND decision='keep'`, id).Scan(&keep); err != nil {
			return nil, err
		}
		if keep > 0 {
			result.Skipped = append(result.Skipped, id)
			result.Reasons[id] = "review_keep"
			result.Dispositions[id] = "skipped"
			continue
		}
		shared, err := SharedReference(ctx, conn, id)
		if err != nil {
			return nil, err
		}
		if shared {
			result.Skipped = append(result.Skipped, id)
			result.Reasons[id] = "shared_dependency"
			result.Dispositions[id] = "skipped"
			continue candidateLoop
		}
		// Eligible: delete owned rows explicitly, then the memory row.
		for _, stmt := range []string{
			`DELETE FROM evidence WHERE artifact_type='memory' AND artifact_id=?`,
			`DELETE FROM artifact_provenance WHERE artifact_type='memory' AND artifact_id=?`,
			`DELETE FROM retrieval_metadata WHERE node_type='memories' AND node_id=?`,
		} {
			if _, err := conn.ExecContext(ctx, stmt, id); err != nil {
				return nil, err
			}
		}
		if _, err := conn.ExecContext(ctx, `DELETE FROM memories WHERE id=?`, id); err != nil {
			return nil, err
		}
		result.Removed = append(result.Removed, id)
		result.Dispositions[id] = "removed"
	}
	for _, t := range accountingTables {
		n, err := cohortsql.TableCount(ctx, conn, t)
		if err != nil {
			return nil, err
		}
		result.PerTable[t] = beforeCounts[t] - n
	}
	if len(result.Removed) == 0 {
		dg, _ := digestResult(result)
		result.Digest = dg
		result.ApprovalStatus = "approved"
		data, _ := json.MarshalIndent(result, "", " ")
		_ = writeAtomic(filepath.Join(workspace, "run", "cohort", CohortDigest, "result.json"), data)
		return result, errors.New("cohort0031: zero eligible candidates")
	}
	a.Status = "consumed"
	b, _ := json.Marshal(a)
	if _, err := conn.ExecContext(ctx, `UPDATE system_config SET raw_json=?, content_hash=? WHERE key=?`, string(b), hashJSON(&a), ApprovalPrefix+m.Digest); err != nil {
		return nil, err
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return nil, err
	}
	committed = true
	result.Applied = len(result.Removed)
	result.Committed = true
	result.ApprovalStatus = "consumed"
	dg, _ := digestResult(result)
	result.Digest = dg
	data, _ := json.MarshalIndent(result, "", " ")
	if err := writeAtomic(filepath.Join(workspace, "run", "cohort", CohortDigest, "result.json"), data); err != nil {
		return nil, err
	}
	return result, nil
}

// StatusPath resolves the read-only result path for a canonical manifest.
func StatusPath(workspace, supplied string) (string, error) {
	if _, err := manifestPath(workspace, supplied); err != nil {
		return "", err
	}
	return filepath.Join(workspace, "run", "cohort", CohortDigest, "result.json"), nil
}

// Retire marks the one-off utility retired after a successful remediation.
func Retire(workspace string) error {
	b, err := os.ReadFile(filepath.Join(workspace, "run", "cohort", CohortDigest, "result.json"))
	if err != nil {
		return errors.New("cohort0031: retirement requires a committed result")
	}
	var r Result
	if json.Unmarshal(b, &r) != nil || !r.Committed || r.Applied <= 0 {
		return errors.New("cohort0031: retirement requires a successful committed operation")
	}
	dg, err := digestResult(&r)
	if err != nil || dg != r.Digest {
		return errors.New("cohort0031: result digest mismatch")
	}
	path := filepath.Join(workspace, "run", "cohort", CohortDigest, "retired.json")
	return writeAtomic(path, []byte(fmt.Sprintf("{\"retired_at\":%d}\n", time.Now().Unix())))
}

func isRetired(workspace string) bool {
	_, err := os.Stat(filepath.Join(workspace, "run", "cohort", CohortDigest, "retired.json"))
	return err == nil
}

func sameIDs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
