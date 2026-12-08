package cohort0031

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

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
	Digest    string            `json:"digest"`
	Removed   []string          `json:"removed"`
	Skipped   []string          `json:"skipped"`
	Reasons   map[string]string `json:"reasons"`
	Applied   int               `json:"applied"`
	Committed bool              `json:"committed"`
	At        int64             `json:"at"`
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
		dsn = "file:" + path + "?mode=ro&_foreign_keys=1&_busy_timeout=5000"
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
	UtilityBuild      string `json:"utility_build"`
	InstalledRelease  string `json:"installed_release"`
	InstalledCommit   string `json:"installed_commit"`
	CohortID          string `json:"cohort_id"`
	Operation         string `json:"operation"`
	PolicyVersion     string `json:"policy_version"`
	SchemaFingerprint string `json:"schema_fingerprint"`
}

func IdentityReport(workspace, utilityBuild string) (*Identity, error) {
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
	out := &Identity{UtilityBuild: utilityBuild, InstalledRelease: rel.Revision, InstalledCommit: rel.Commit,
		CohortID: CohortDigest, Operation: Operation, PolicyVersion: PolicyVersion, SchemaFingerprint: SchemaFingerprint}
	if rel.Revision != SupportedRelease || rel.Commit != SupportedReleaseCommit {
		return out, errors.New("cohort0031: installed release identity mismatch")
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
	var out []string
	for _, id := range r.Skipped {
		if fixed[id] {
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("cohort0031: prior manifest has no skipped fixed-cohort candidates")
	}
	return out, nil
}

// Prepare runs read-only preparation.
func Prepare(workspace, utilityBuild, resume string) (*Manifest, error) {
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
	m, _, _, err := PrepareArtifacts(db, workspace, dbPath, utilityBuild, ids, resume)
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
	if m.UtilityBuild != utilityBuild || m.InstalledRelease != SupportedRelease || m.SourceCommit != SupportedReleaseCommit {
		return nil, ErrAuthority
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
	if _, err := IdentityReport(workspace, utilityBuild); err != nil {
		return nil, err
	}
	if m.UtilityBuild != utilityBuild || m.InstalledRelease != SupportedRelease || m.SourceCommit != SupportedReleaseCommit {
		return nil, ErrAuthority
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
		a.ExportSHA256 != m.ExportSHA256 || a.BackupSHA256 != m.BackupSHA256 {
		return nil, ErrAuthority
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

	fixed := map[string]bool{}
	all, _ := CohortIDs()
	for _, id := range all {
		fixed[id] = true
	}
	result := &Result{Digest: m.Digest, Reasons: map[string]string{}, At: time.Now().Unix()}
	predicate := IndependentProtectionPredicate()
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
			continue
		}
		var expRow []cell
		if err := json.Unmarshal(ex.Rows[id], &expRow); err != nil || hashJSON(expRow) != fp.Memory {
			result.Skipped = append(result.Skipped, id)
			result.Reasons[id] = "export_state_mismatch"
			continue
		}
		protected, err := cohortsql.ProtectedCtx(ctx, conn, predicate, id)
		if err != nil {
			return nil, err
		}
		if protected {
			result.Skipped = append(result.Skipped, id)
			result.Reasons[id] = "independent_canonical_protection"
			continue
		}
		var keep int
		if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM memory_reviews WHERE memory_id=? AND decision='keep'`, id).Scan(&keep); err != nil {
			return nil, err
		}
		if keep > 0 {
			result.Skipped = append(result.Skipped, id)
			result.Reasons[id] = "review_keep"
			continue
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
	}
	if len(result.Removed) == 0 {
		return result, errors.New("cohort0031: zero eligible candidates")
	}
	a.Status = "consumed"
	b, _ := json.Marshal(a)
	if _, err := conn.ExecContext(ctx, `UPDATE system_config SET raw_json=? WHERE key=?`, string(b), ApprovalPrefix+m.Digest); err != nil {
		return nil, err
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return nil, err
	}
	committed = true
	result.Applied = len(result.Removed)
	result.Committed = true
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
	path := filepath.Join(workspace, "run", "cohort", CohortDigest, "retired.json")
	return writeAtomic(path, []byte(fmt.Sprintf("{\"retired_at\":%d}\n", time.Now().Unix())))
}

func isRetired(workspace string) bool {
	_, err := os.Stat(filepath.Join(workspace, "run", "cohort", CohortDigest, "retired.json"))
	return err == nil
}
