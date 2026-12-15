package tools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	mpminternal "github.com/flowbyte-com/mpm-core"
)

// TestOrientationToolProjectDirParam pins the schema and the workspace-
// aware read path of the agent-facing tool.
func TestOrientationToolProjectDirParam(t *testing.T) {
	tool, ok := ByName("mpm_orientation")
	if !ok {
		t.Fatal("mpm_orientation is not registered")
	}
	var schema map[string]interface{}
	if err := json.Unmarshal(tool.Schema, &schema); err != nil {
		t.Fatal(err)
	}
	props, _ := schema["properties"].(map[string]interface{})
	params, _ := props["params"].(map[string]interface{})
	fields, _ := params["properties"].(map[string]interface{})
	if _, ok := fields["project_dir"]; !ok {
		t.Fatal("project_dir is missing from the mpm_orientation schema")
	}

	dm := mpminternal.NewTestLocalOnlyDM(t)
	const (
		projA = "cpj-aaaa000000000001"
		projB = "cpj-bbbb000000000002"
	)
	for _, id := range []string{projA, projB} {
		if _, err := dm.SQLDB().Exec(`INSERT INTO projects (id) VALUES (?)`, id); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().Unix()
	for _, row := range [][]interface{}{
		{"alpha", projA, "alpha", 1},
		{"alpha", projB, "alpha-two", 0},
	} {
		if _, err := dm.SQLDB().Exec(`
			INSERT INTO agent_orientations
				(agent_id, project_id, address, is_current, created_at, updated_at, created_by)
			VALUES (?, ?, ?, ?, ?, ?, 'operator')`,
			row[0], row[1], row[2], row[3], now, now); err != nil {
			t.Fatal(err)
		}
	}

	bind := func(dir, project string) string {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		canonical, err := mpminternal.CanonicalizeLocalPath(dir)
		if err != nil {
			t.Fatal(err)
		}
		key := "dir:" + canonical
		if _, err := dm.SQLDB().Exec(`
			INSERT INTO project_bindings (project_id, binding_key, kind, created_at, created_by)
			VALUES (?, ?, 'directory', ?, 'operator')`, project, key, now); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	root := t.TempDir()
	dirA := bind(filepath.Join(root, "a"), projA)
	dirB := bind(filepath.Join(root, "b"), projB)
	unbound := filepath.Join(root, "unregistered")
	if err := os.MkdirAll(unbound, 0700); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		dir     string
		status  string
		project string
		address string
	}{
		{dirA, "ok", projA, "alpha"},
		{dirB, "ok", projB, "alpha-two"},
		{unbound, "unbound_workspace", "", ""},
	} {
		res := orientationToolCall(t, dm, "resolve", map[string]interface{}{
			"agent_id": "alpha", "project_dir": tc.dir,
		})
		if got, _ := res["status"].(string); got != tc.status {
			t.Fatalf("resolve %s: status=%q want %q (%v)", tc.dir, got, tc.status, res)
		}
		if got, _ := res["project_id"].(string); got != tc.project {
			t.Fatalf("resolve %s: project=%q want %q", tc.dir, got, tc.project)
		}
		if got, _ := res["address"].(string); got != tc.address {
			t.Fatalf("resolve %s: address=%q want %q", tc.dir, got, tc.address)
		}
	}
}
