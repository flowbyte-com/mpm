package cohort0031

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

	"github.com/flowbyte-com/mpm/cohortsql"
)

type Fingerprints struct {
	Memory     string `json:"memory"`
	Dependency string `json:"dependency"`
}

type Manifest struct {
	Format                 string                  `json:"format"`
	CohortID               string                  `json:"cohort_id"`
	Operation              string                  `json:"operation"`
	PolicyVersion          string                  `json:"policy_version"`
	SchemaFingerprint      string                  `json:"schema_fingerprint"`
	SchemaFullHash         string                  `json:"schema_full_hash"`
	SourceCommit           string                  `json:"source_commit"`
	SourceTree             string                  `json:"source_tree"`
	SourceDirty            string                  `json:"source_dirty"`
	InstalledRelease       string                  `json:"installed_release"`
	InstalledCommit        string                  `json:"installed_commit"`
	UtilityBuild           string                  `json:"utility_build"`
	UtilityTree            string                  `json:"utility_tree"`
	UtilityDirty           string                  `json:"utility_dirty"`
	MigrationCount         int                     `json:"migration_count"`
	MigrationInventoryHash string                  `json:"migration_inventory_hash"`
	BackupAllRows          int                     `json:"backup_all_rows"`
	BackupActiveRows       int                     `json:"backup_active_rows"`
	Workspace              string                  `json:"workspace"`
	Database               string                  `json:"database"`
	IDs                    []string                `json:"ids"`
	Fingerprints           map[string]Fingerprints `json:"fingerprints"`
	ExportID               string                  `json:"export_id"`
	ExportSHA256           string                  `json:"export_sha256"`
	BackupID               string                  `json:"backup_id"`
	BackupSHA256           string                  `json:"backup_sha256"`
	CreatedAt              int64                   `json:"created_at"`
	Digest                 string                  `json:"digest"`
}

type Export struct {
	Format       string                     `json:"format"`
	CohortID     string                     `json:"cohort_id"`
	SourceCommit string                     `json:"source_commit"`
	SourceTree   string                     `json:"source_tree"`
	Workspace    string                     `json:"workspace"`
	Database     string                     `json:"database"`
	CreatedAt    int64                      `json:"created_at"`
	Rows         map[string]json.RawMessage `json:"rows"`
	Dependencies map[string]json.RawMessage `json:"dependencies"`
}

func fileSHA(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:]), nil
}

func digestManifest(m *Manifest) (string, error) {
	copy := *m
	copy.Digest = ""
	b, err := json.Marshal(&copy)
	if err != nil {
		return "", err
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:]), nil
}

func writeAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	f, err := os.OpenFile(tmp, os.O_RDWR, 0600)
	if err == nil {
		_ = f.Sync()
		_ = f.Close()
	}
	return os.Rename(tmp, path)
}

// PrepareArtifacts performs read-only preparation: full export, online backup,
// manifests and per-ID fingerprints. It never writes to the source database.
func PrepareArtifacts(db *sql.DB, workspace, dbPath, utilityBuild string, ids []string, resume string) (*Manifest, string, string, error) {
	if _, err := EnumerateTables(db); err != nil {
		return nil, "", "", err
	}
	fp, full, err := cohortsql.SchemaIdentity(db)
	if err != nil {
		return nil, "", "", err
	}
	if fp != SchemaFingerprint || full != SchemaFullHash {
		return nil, "", "", errors.New("cohort0031: unsupported database schema identity")
	}
	var migrations int
	if err := db.QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&migrations); err != nil || migrations != 26 {
		return nil, "", "", errors.New("cohort0031: unsupported migration inventory")
	}
	mih, err := cohortsql.MigrationInventoryHash(context.Background(), db)
	if err != nil || mih != MigrationInventoryHash {
		return nil, "", "", errors.New("cohort0031: unsupported migration inventory")
	}
	installed, err := IdentityReport(workspace)
	if err != nil {
		return nil, "", "", err
	}
	fixed, err := CohortIDs()
	if err != nil {
		return nil, "", "", err
	}
	fixedSet := map[string]bool{}
	for _, id := range fixed {
		fixedSet[id] = true
	}
	selected := ids
	if resume != "" {
		prior, err := LoadManifest(filepath.Join(workspace, "run", "cohort", CohortDigest, "manifest.json"))
		if err != nil {
			return nil, "", "", err
		}
		if prior.CohortID != CohortDigest || prior.Digest != resume {
			return nil, "", "", ErrAuthority
		}
		skipped, err := LoadPriorSkipped(workspace, resume)
		if err != nil {
			return nil, "", "", err
		}
		selected = skipped
	}
	for _, id := range selected {
		if !fixedSet[id] {
			return nil, "", "", ErrAuthority
		}
	}
	ex := &Export{
		Format: ExportFormat, CohortID: CohortDigest, SourceCommit: BuildCommit(),
		SourceTree: SourceTree, Workspace: workspace, Database: dbPath, CreatedAt: time.Now().Unix(),
		Rows: map[string]json.RawMessage{}, Dependencies: map[string]json.RawMessage{},
	}
	fps := map[string]Fingerprints{}
	for _, id := range selected {
		memRows, err := cohortsql.RowsWhere(db, "memories", "id=?", id)
		if err != nil || len(memRows) != 1 {
			return nil, "", "", errors.New("cohort0031: missing candidate row")
		}
		memJSON, _ := json.Marshal(encodeRow(memRows[0]))
		ex.Rows[id] = memJSON
		dep := map[string]json.RawMessage{}
		for _, d := range OwnedDependencies {
			args := make([]any, d.Args)
			for i := range args {
				args[i] = id
			}
			rows, err := cohortsql.RowsWhere(db, d.Table, d.Predicate, args...)
			if err != nil {
				return nil, "", "", err
			}
			list := make([]any, 0, len(rows))
			for _, r := range rows {
				list = append(list, encodeRow(r))
			}
			b, _ := json.Marshal(list)
			dep[d.Table] = b
		}
		// Explicit approved owned FTS rows are discovered by rowid join; the
		// generic exact-ID scan below cannot find them and must not replace
		// them. Keep this in lockstep with DependencyFingerprintCtx.
		fts, err := ftsRowsForID(context.Background(), db, id)
		if err != nil {
			return nil, "", "", err
		}
		dep["memories_fts"], _ = json.Marshal(fts)
		pat := "%" + id + "%"
		for _, d := range LogicalDependencies {
			rows, err := cohortsql.RowsWhere(db, d.Table, d.Predicate, pat, pat, pat)
			if err != nil {
				return nil, "", "", err
			}
			list := make([]any, 0, len(rows))
			for _, r := range rows {
				list = append(list, encodeRow(r))
			}
			b, _ := json.Marshal(list)
			dep[d.Table] = b
		}
		for _, t := range AcceptedTables {
			if excludedFromGenericFTS(t) {
				continue
			}
			predicate := "1=1"
			if t == "system_config" {
				predicate = "key NOT LIKE 'cohort.approval.%'"
			}
			rows, err := cohortsql.RowsWhere(db, t, predicate)
			if err != nil {
				return nil, "", "", err
			}
			list := make([][]cell, 0)
			for _, r := range rows {
				for _, v := range r {
					if exactIDValue(v, id) {
						list = append(list, encodeRow(r))
						break
					}
				}
			}
			// Never discard explicitly extracted owned dependencies (notably
			// the rowid-joined memories_fts rows) with a generic ID scan.
			dep[t] = mergeDependencyRows(dep[t], list)
		}
		depJSON, _ := json.Marshal(dep)
		ex.Dependencies[id] = depJSON
		dfp, err := DependencyFingerprintCtx(context.Background(), db, id)
		if err != nil {
			return nil, "", "", err
		}
		fps[id] = Fingerprints{Memory: hashJSON(encodeRow(memRows[0])), Dependency: dfp}
	}
	mdir := filepath.Join(workspace, "run", "cohort", CohortDigest)
	if err := os.MkdirAll(mdir, 0700); err != nil {
		return nil, "", "", err
	}
	exportID := time.Now().UTC().Format("20060102T150405Z")
	exportPath := filepath.Join(mdir, "export-"+exportID+".json")
	exportBytes, err := json.Marshal(ex)
	if err != nil {
		return nil, "", "", err
	}
	if err := writeAtomic(exportPath, exportBytes); err != nil {
		return nil, "", "", err
	}
	backupPath := filepath.Join(mdir, "backup-"+exportID+".db")
	if err := cohortsql.VacuumInto(db, backupPath); err != nil {
		return nil, "", "", err
	}
	if err := os.Chmod(backupPath, 0600); err != nil {
		return nil, "", "", err
	}
	bdb, err := openReadOnlyDB(backupPath)
	if err != nil {
		return nil, "", "", err
	}
	var backupAll, backupActive int
	if err := bdb.QueryRow(`SELECT count(*) FROM memories`).Scan(&backupAll); err != nil {
		bdb.Close()
		return nil, "", "", err
	}
	if err := bdb.QueryRow(`SELECT count(*) FROM memories WHERE deleted_at IS NULL`).Scan(&backupActive); err != nil {
		bdb.Close()
		return nil, "", "", err
	}
	bdb.Close()
	es, err := fileSHA(exportPath)
	if err != nil {
		return nil, "", "", err
	}
	bs, err := fileSHA(backupPath)
	if err != nil {
		return nil, "", "", err
	}
	m := &Manifest{
		BackupAllRows: backupAll, BackupActiveRows: backupActive,
		Format: ManifestFormat, CohortID: CohortDigest, Operation: Operation,
		PolicyVersion: PolicyVersion, SchemaFingerprint: SchemaFingerprint,
		SchemaFullHash: full, SourceCommit: BuildCommit(), SourceTree: SourceTree,
		SourceDirty: SourceDirty, InstalledRelease: installed.InstalledRelease,
		InstalledCommit: installed.InstalledCommit, UtilityBuild: utilityBuild,
		UtilityTree: SourceTree, UtilityDirty: SourceDirty, MigrationCount: migrations, MigrationInventoryHash: mih,
		Workspace: workspace, Database: dbPath, IDs: selected, Fingerprints: fps,
		ExportID: exportID, ExportSHA256: es, BackupID: exportID, BackupSHA256: bs,
		CreatedAt: time.Now().Unix(),
	}
	digest, err := digestManifest(m)
	if err != nil {
		return nil, "", "", err
	}
	m.Digest = digest
	mBytes, _ := json.MarshalIndent(m, "", " ")
	if err := writeAtomic(filepath.Join(mdir, "manifest.json"), mBytes); err != nil {
		return nil, "", "", err
	}
	return m, exportPath, backupPath, nil
}

func LoadManifest(path string) (*Manifest, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	d, err := digestManifest(&m)
	if err != nil || d != m.Digest {
		return nil, errors.New("cohort0031: manifest digest mismatch")
	}
	if m.CohortID != CohortDigest || m.Operation != Operation || m.PolicyVersion != PolicyVersion {
		return nil, ErrAuthority
	}
	return &m, nil
}

func LoadExport(path string) (*Export, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var e Export
	if err := json.Unmarshal(b, &e); err != nil {
		return nil, err
	}
	if e.Format != ExportFormat || e.CohortID != CohortDigest || e.SourceCommit != BuildCommit() || e.SourceTree != SourceTree {
		return nil, ErrAuthority
	}
	return &e, nil
}

// canonicalWorkspaceAndDB returns the executing workspace and database using
// the same identity representation as the rest of the utility: the workspace
// root and its canonical <workspace>/src/db/mpm.db path, compared as cleaned
// absolute paths. An empty or unresolvable identity fails closed.
func canonicalWorkspaceAndDB(workspace string) (string, string, error) {
	if workspace == "" {
		return "", "", errors.New("cohort0031: missing executing workspace identity")
	}
	ws, err := filepath.Abs(workspace)
	if err != nil {
		return "", "", errors.New("cohort0031: invalid executing workspace identity")
	}
	ws = filepath.Clean(ws)
	db, err := DBPath(workspace)
	if err != nil {
		return "", "", err
	}
	db, err = filepath.Abs(db)
	if err != nil {
		return "", "", errors.New("cohort0031: invalid executing database identity")
	}
	db = filepath.Clean(db)
	if ws == "" || db == "" {
		return "", "", errors.New("cohort0031: incomplete executing identity")
	}
	return ws, db, nil
}

func sameIdentityPath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	aa, errA := filepath.Abs(a)
	bb, errB := filepath.Abs(b)
	if errA != nil || errB != nil {
		return false
	}
	return filepath.Clean(aa) == filepath.Clean(bb)
}

// verifyArtifactOrigin binds the recovery artifacts to the executing
// workspace and database. This is an artifact-level check: failure refuses the
// whole operation, while a changed candidate remains an individual skip. The
// approval inherits the binding through the manifest digest it records.
func verifyArtifactOrigin(m *Manifest, e *Export, workspace string) error {
	ws, db, err := canonicalWorkspaceAndDB(workspace)
	if err != nil {
		return err
	}
	if m == nil || e == nil {
		return errors.New("cohort0031: missing artifact identity")
	}
	if !sameIdentityPath(m.Workspace, ws) || !sameIdentityPath(m.Database, db) {
		return errors.New("cohort0031: manifest database identity mismatch")
	}
	if !sameIdentityPath(e.Workspace, ws) || !sameIdentityPath(e.Database, db) {
		return errors.New("cohort0031: export database identity mismatch")
	}
	return nil
}

// VerifyBackup checks that the backup is a valid SQLite database with the
// approved schema, provenance counts and candidate state. A correct digest
// over invalid bytes never establishes a valid backup.
func VerifyBackup(m *Manifest, workspace string) error {
	path := filepath.Join(workspace, "run", "cohort", CohortDigest, "backup-"+m.BackupID+".db")
	db, err := openReadOnlyDB(path)
	if err != nil {
		return errors.New("cohort0031: backup cannot be opened: " + err.Error())
	}
	defer db.Close()
	status := ""
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&status); err != nil || status != "ok" {
		return errors.New("cohort0031: backup integrity check failed")
	}
	fp, full, err := cohortsql.SchemaIdentity(db)
	if err != nil || fp != m.SchemaFingerprint || full != m.SchemaFullHash {
		return errors.New("cohort0031: backup schema identity mismatch")
	}
	var all, active int
	if err := db.QueryRow(`SELECT count(*) FROM memories`).Scan(&all); err != nil || all != m.BackupAllRows {
		return errors.New("cohort0031: backup provenance count mismatch")
	}
	if err := db.QueryRow(`SELECT count(*) FROM memories WHERE deleted_at IS NULL`).Scan(&active); err != nil || active != m.BackupActiveRows {
		return errors.New("cohort0031: backup provenance count mismatch")
	}
	var migrations int
	if err := db.QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&migrations); err != nil || migrations != m.MigrationCount {
		return errors.New("cohort0031: backup migration inventory mismatch")
	}
	mih, err := cohortsql.MigrationInventoryHash(context.Background(), db)
	if err != nil || mih != m.MigrationInventoryHash {
		return errors.New("cohort0031: backup migration inventory mismatch")
	}
	for _, id := range m.IDs {
		fp, err := MemoryFingerprint(db, id)
		if err != nil || fp != m.Fingerprints[id].Memory {
			return errors.New("cohort0031: backup candidate state mismatch: " + id)
		}
	}
	return nil
}

// verifyFTSCompleteness checks each candidate's owned FTS dependency against
// an independent rowid-based query of the recovery backup. A manifest and
// export that agree on an empty or altered FTS population are incomplete.
func verifyFTSCompleteness(m *Manifest, e *Export, workspace string) error {
	path := filepath.Join(workspace, "run", "cohort", CohortDigest, "backup-"+m.BackupID+".db")
	db, err := openReadOnlyDB(path)
	if err != nil {
		return err
	}
	defer db.Close()
	for _, id := range m.IDs {
		dep, ok := e.Dependencies[id]
		if !ok {
			return errors.New("cohort0031: incomplete export dependencies: " + id)
		}
		var depMap map[string]json.RawMessage
		if err := json.Unmarshal(dep, &depMap); err != nil {
			return errors.New("cohort0031: export dependency unreadable: " + id)
		}
		var exported [][]cell
		if err := json.Unmarshal(depMap["memories_fts"], &exported); err != nil {
			return errors.New("cohort0031: export FTS dependency unreadable: " + id)
		}
		actual, err := ftsRowsForID(context.Background(), db, id)
		if err != nil {
			return err
		}
		if hashJSON(actual) != hashJSON(exported) {
			return errors.New("cohort0031: incomplete export FTS dependencies: " + id)
		}
	}
	return nil
}

// VerifyArtifacts checks artifact-level properties only. Candidate-level
// comparison happens separately and never causes whole-operation refusal.
func VerifyArtifacts(m *Manifest, workspace string) error {
	mdir := filepath.Join(workspace, "run", "cohort", CohortDigest)
	ePath := filepath.Join(mdir, "export-"+m.ExportID+".json")
	bPath := filepath.Join(mdir, "backup-"+m.BackupID+".db")
	es, err := fileSHA(ePath)
	if err != nil || es != m.ExportSHA256 {
		return errors.New("cohort0031: export missing or digest mismatch")
	}
	bs, err := fileSHA(bPath)
	if err != nil || bs != m.BackupSHA256 {
		return errors.New("cohort0031: backup missing or digest mismatch")
	}
	e, err := LoadExport(ePath)
	if err != nil {
		return err
	}
	if err := verifyArtifactOrigin(m, e, workspace); err != nil {
		return err
	}
	if len(e.Rows) != len(m.IDs) || len(e.Dependencies) != len(m.IDs) {
		return errors.New("cohort0031: incomplete export")
	}
	expectedDeps := map[string]bool{}
	for _, t := range AcceptedTables {
		expectedDeps[t] = true
	}
	for _, id := range m.IDs {
		row, ok := e.Rows[id]
		if !ok {
			return errors.New("cohort0031: incomplete export rows")
		}
		var cells []cell
		if err := json.Unmarshal(row, &cells); err != nil || hashJSON(cells) != m.Fingerprints[id].Memory {
			return errors.New("cohort0031: export memory state mismatch: " + id)
		}
		dep, ok := e.Dependencies[id]
		if !ok {
			return errors.New("cohort0031: incomplete export dependencies")
		}
		var depMap map[string]json.RawMessage
		if err := json.Unmarshal(dep, &depMap); err != nil {
			return errors.New("cohort0031: export dependency unreadable")
		}
		if len(depMap) != len(expectedDeps) {
			return errors.New("cohort0031: export dependency key set mismatch")
		}
		for k := range depMap {
			if !expectedDeps[k] {
				return errors.New("cohort0031: export dependency key substitution")
			}
		}
		if hashJSON(depMap) != m.Fingerprints[id].Dependency {
			return errors.New("cohort0031: export dependency state mismatch: " + id)
		}
	}
	if err := verifyFTSCompleteness(m, e, workspace); err != nil {
		return err
	}
	return VerifyBackup(m, workspace)
}
