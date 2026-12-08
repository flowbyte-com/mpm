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
	Format            string                  `json:"format"`
	CohortID          string                  `json:"cohort_id"`
	Operation         string                  `json:"operation"`
	PolicyVersion     string                  `json:"policy_version"`
	SchemaFingerprint string                  `json:"schema_fingerprint"`
	SchemaFullHash    string                  `json:"schema_full_hash"`
	SourceCommit      string                  `json:"source_commit"`
	SourceTree        string                  `json:"source_tree"`
	InstalledRelease  string                  `json:"installed_release"`
	UtilityBuild      string                  `json:"utility_build"`
	Workspace         string                  `json:"workspace"`
	Database          string                  `json:"database"`
	IDs               []string                `json:"ids"`
	Fingerprints      map[string]Fingerprints `json:"fingerprints"`
	ExportID          string                  `json:"export_id"`
	ExportSHA256      string                  `json:"export_sha256"`
	BackupID          string                  `json:"backup_id"`
	BackupSHA256      string                  `json:"backup_sha256"`
	CreatedAt         int64                   `json:"created_at"`
	Digest            string                  `json:"digest"`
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
		Format: ExportFormat, CohortID: CohortDigest, SourceCommit: SupportedReleaseCommit,
		SourceTree: "", Workspace: workspace, Database: dbPath, CreatedAt: time.Now().Unix(),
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
		dep := map[string]any{}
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
			dep[d.Table] = list
		}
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
			dep[d.Table] = list
		}
		for _, t := range ReferenceBearingTables {
			rows, err := cohortsql.AllRows(db, t)
			if err != nil {
				return nil, "", "", err
			}
			list := make([]any, 0)
			for _, r := range rows {
				for _, v := range r {
					if exactIDValue(v, id) {
						list = append(list, encodeRow(r))
						break
					}
				}
			}
			dep[t] = list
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
	es, err := fileSHA(exportPath)
	if err != nil {
		return nil, "", "", err
	}
	bs, err := fileSHA(backupPath)
	if err != nil {
		return nil, "", "", err
	}
	m := &Manifest{
		Format: ManifestFormat, CohortID: CohortDigest, Operation: Operation,
		PolicyVersion: PolicyVersion, SchemaFingerprint: SchemaFingerprint,
		SchemaFullHash: SchemaFullHash, SourceCommit: SupportedReleaseCommit,
		InstalledRelease: SupportedRelease, UtilityBuild: utilityBuild,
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
	if e.Format != ExportFormat || e.CohortID != CohortDigest {
		return nil, ErrAuthority
	}
	return &e, nil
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
	if len(e.Rows) != len(m.IDs) || len(e.Dependencies) != len(m.IDs) {
		return errors.New("cohort0031: incomplete export")
	}
	for _, id := range m.IDs {
		if _, ok := e.Rows[id]; !ok {
			return errors.New("cohort0031: incomplete export")
		}
	}
	return nil
}
