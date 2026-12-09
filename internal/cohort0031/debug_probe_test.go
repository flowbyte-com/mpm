package cohort0031

import "testing"

func TestDebugSubsetManifest(t *testing.T) {
	path := "/tmp/opencode/mh001b-cases/prot-global/run/cohort/e2804ed431afc94a3ec4ff2de20abd9d65eebd5ff72b1b7c98eb65fb63d8fe74/manifest.json"
	m, err := LoadManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Log("digest", m.Digest, "build", m.UtilityBuild, "tree", m.UtilityTree, "dirty", m.UtilityDirty, "source", m.SourceCommit, m.SourceTree, "installed", m.InstalledRelease, m.InstalledCommit, "schema", m.SchemaFingerprint, m.SchemaFullHash, m.MigrationCount, "ids", len(m.IDs))
	ident, err := IdentityReport("/tmp/opencode/mh001b-cases/prot-global")
	if err != nil {
		t.Log("identity error", err)
	} else {
		t.Log("ident", ident.UtilityTree, ident.UtilityDirty, ident.InstalledCommit)
	}
}
