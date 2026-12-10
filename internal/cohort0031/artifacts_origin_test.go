package cohort0031

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestVerifyArtifactOrigin pins the RC-11 artifact identity binding. The
// helper compares only workspace/database identity: candidate values and
// dependency fingerprints are deliberately irrelevant to this check, so a
// valid export from another database is refused even with identical content.
func TestVerifyArtifactOrigin(t *testing.T) {
	t.Setenv("MPM_DB_PATH", "")
	ws := t.TempDir()
	db := filepath.Join(ws, "src", "db", "mpm.db")
	other := t.TempDir()

	manifest := func() *Manifest {
		return &Manifest{Workspace: ws, Database: db}
	}
	export := func() *Export {
		return &Export{Workspace: ws, Database: db}
	}

	tests := []struct {
		name      string
		mutate    func(m *Manifest, e *Export)
		nilExport bool
		worksp    string
		wantErr   string
	}{
		{name: "matching identity accepted", worksp: ws},
		{
			name: "export database refused", worksp: ws, wantErr: "export database identity mismatch",
			mutate: func(m *Manifest, e *Export) { e.Database = filepath.Join(other, "src", "db", "mpm.db") },
		},
		{
			name: "export workspace refused", worksp: ws, wantErr: "export database identity mismatch",
			mutate: func(m *Manifest, e *Export) { e.Workspace = other },
		},
		{
			name: "manifest database refused", worksp: ws, wantErr: "manifest database identity mismatch",
			mutate: func(m *Manifest, e *Export) { m.Database = filepath.Join(other, "src", "db", "mpm.db") },
		},
		{
			name: "manifest workspace refused", worksp: ws, wantErr: "manifest database identity mismatch",
			mutate: func(m *Manifest, e *Export) { m.Workspace = other },
		},
		{
			name: "missing export database refused", worksp: ws, wantErr: "export database identity mismatch",
			mutate: func(m *Manifest, e *Export) { e.Database = "" },
		},
		{
			name: "missing export workspace refused", worksp: ws, wantErr: "export database identity mismatch",
			mutate: func(m *Manifest, e *Export) { e.Workspace = "" },
		},
		{
			name: "missing manifest database refused", worksp: ws, wantErr: "manifest database identity mismatch",
			mutate: func(m *Manifest, e *Export) { m.Database = "" },
		},
		{
			name: "missing manifest workspace refused", worksp: ws, wantErr: "manifest database identity mismatch",
			mutate: func(m *Manifest, e *Export) { m.Workspace = "" },
		},
		{
			name: "empty executing workspace refused", worksp: "", wantErr: "missing executing workspace identity",
		},
		{
			name: "missing export refused", worksp: ws, wantErr: "missing artifact identity", nilExport: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m, e := manifest(), export()
			if tc.mutate != nil {
				tc.mutate(m, e)
			}
			var checkE *Export
			if !tc.nilExport {
				checkE = e
			}
			err := verifyArtifactOrigin(m, checkE, tc.worksp)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("expected acceptance, got %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestVerifyArtifactOriginConflictingDBPath(t *testing.T) {
	ws := t.TempDir()
	t.Setenv("MPM_DB_PATH", filepath.Join(t.TempDir(), "src", "db", "mpm.db"))
	m := &Manifest{Workspace: ws, Database: filepath.Join(ws, "src", "db", "mpm.db")}
	e := &Export{Workspace: ws, Database: filepath.Join(ws, "src", "db", "mpm.db")}
	err := verifyArtifactOrigin(m, e, ws)
	if err == nil || !strings.Contains(err.Error(), "MPM_DB_PATH does not restate") {
		t.Fatalf("expected database-path conflict, got %v", err)
	}
}
