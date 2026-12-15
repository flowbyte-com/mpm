package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestProjectBindingSessionFlow drives the ordinary session-facing flow
// through the real CLI: two projects, the same label, two bound
// workspaces, distinct project-qualified mailbox contexts.
func TestProjectBindingSessionFlow(t *testing.T) {
	ws := t.TempDir()
	const (
		projA = "cpj-aaaa000000000001"
		projB = "cpj-bbbb000000000002"
	)
	for _, project := range []string{projA, projB} {
		out, errOut, code := orientRun(t, ws, nil, "assignment", "create-project", "--id", project, "--json")
		if code != 0 {
			t.Fatalf("create-project %s: code=%d out=%s err=%s", project, code, out, errOut)
		}
	}
	steps := [][]string{
		{"orientation", "configure", "--agent", "alpha", "--project", projA, "--address", "alpha", "--current", "--json"},
		{"orientation", "configure", "--agent", "alpha", "--project", projB, "--address", "alpha-two", "--json"},
	}
	for _, args := range steps {
		if _, errOut, code := orientRun(t, ws, nil, args...); code != 0 {
			t.Fatalf("configure %v: code=%d err=%s", args, code, errOut)
		}
	}

	dirA := filepath.Join(ws, "a")
	dirB := filepath.Join(ws, "b")
	unbound := filepath.Join(ws, "unregistered")
	for _, dir := range []string{dirA, dirB, unbound} {
		if err := mkdirAllForBindingTest(dir); err != nil {
			t.Fatal(err)
		}
	}
	binds := [][]string{
		{"assignment", "bind-project", "--project-id", projA, "--dir", dirA, "--json"},
		{"assignment", "bind-project", "--project-id", projB, "--dir", dirB, "--json"},
	}
	for _, args := range binds {
		out, errOut, code := orientRun(t, ws, nil, args...)
		if code != 0 {
			t.Fatalf("bind %v: code=%d out=%s err=%s", args, code, out, errOut)
		}
		doc := orientJSON(t, out)
		if created, _ := doc["created"].(bool); !created {
			t.Fatalf("bind %v was not created: %v", args, doc)
		}
	}

	cases := []struct {
		dir         string
		project     string
		wantStatus  string
		wantProject string
		wantAddress string
	}{
		{dirA, "", "ok", projA, "alpha"},
		{dirB, "", "ok", projB, "alpha-two"},
		{unbound, "", "unbound_workspace", "", ""},
		{dirA, projB, "conflicting_binding", "", ""},
	}
	for _, tc := range cases {
		args := []string{"orientation", "resolve", "--agent", "alpha", "--project-dir", tc.dir, "--json"}
		if tc.project != "" {
			args = append(args, "--project", tc.project)
		}
		out, errOut, code := orientRun(t, ws, nil, args...)
		doc := orientJSON(t, out)
		if code == 0 && tc.wantStatus != "ok" {
			t.Fatalf("resolve %s: expected a typed refusal, got code=0 %v", tc.dir, doc)
		}
		if got, _ := doc["status"].(string); got != tc.wantStatus {
			t.Fatalf("resolve %s: status=%q want %q (out=%s err=%s)", tc.dir, got, tc.wantStatus, out, errOut)
		}
		if got, _ := doc["project_id"].(string); got != tc.wantProject {
			t.Fatalf("resolve %s: project=%q want %q", tc.dir, got, tc.wantProject)
		}
		if got, _ := doc["address"].(string); got != tc.wantAddress {
			t.Fatalf("resolve %s: address=%q want %q", tc.dir, got, tc.wantAddress)
		}
	}

	// Rebind is explicit and visible; the old row is retained.
	out, errOut, code := orientRun(t, ws, nil,
		"assignment", "bind-project", "--project-id", projB, "--dir", dirA, "--rebind", "--json")
	if code != 0 {
		t.Fatalf("rebind: code=%d out=%s err=%s", code, out, errOut)
	}
	listOut, listErr, code := orientRun(t, ws, nil, "assignment", "list-bindings", "--json")
	if code != 0 {
		t.Fatalf("list-bindings: code=%d err=%s", code, listErr)
	}
	if !contains(listOut, "withdrawn_at") {
		t.Fatalf("list-bindings omitted withdrawn history: %s", listOut)
	}
	out, _, _ = orientRun(t, ws, nil, "orientation", "resolve", "--agent", "alpha", "--project-dir", dirA, "--json")
	doc := orientJSON(t, out)
	if got, _ := doc["project_id"].(string); got != projB {
		t.Fatalf("resolve after rebind: project=%q want %q", got, projB)
	}

	// Without --project-dir the legacy current orientation is unchanged.
	out, _, code = orientRun(t, ws, nil, "orientation", "resolve", "--agent", "alpha", "--json")
	if code != 0 {
		t.Fatalf("legacy resolve failed: %s", out)
	}
	doc = orientJSON(t, out)
	if got, _ := doc["project_id"].(string); got != projA {
		t.Fatalf("legacy resolve project=%q want %q", got, projA)
	}
}

// TestProjectBindingMcpParam pins the agent-facing tool surface.
func TestProjectBindingMcpParam(t *testing.T) {
	ws := t.TempDir()
	const projA = "cpj-aaaa000000000001"
	if _, errOut, code := orientRun(t, ws, nil, "assignment", "create-project", "--id", projA, "--json"); code != 0 {
		t.Fatalf("create-project: code=%d err=%s", code, errOut)
	}
	dir := filepath.Join(ws, "a")
	if err := mkdirAllForBindingTest(dir); err != nil {
		t.Fatal(err)
	}
	if _, errOut, code := orientRun(t, ws, nil,
		"orientation", "configure", "--agent", "alpha", "--project", projA, "--address", "alpha", "--current", "--json"); code != 0 {
		t.Fatalf("configure: code=%d err=%s", code, errOut)
	}
	if _, errOut, code := orientRun(t, ws, nil,
		"assignment", "bind-project", "--project-id", projA, "--dir", dir, "--json"); code != 0 {
		t.Fatalf("bind: code=%d err=%s", code, errOut)
	}

	payload := `{"action":"resolve","params":{"agent_id":"alpha","project_dir":"` + dir + `"}}`
	out, errOut, code := orientRun(t, ws, nil, "call", "mpm_orientation", "--payload", payload)
	if code != 0 {
		t.Fatalf("mpm_orientation: code=%d out=%s err=%s", code, out, errOut)
	}
	doc := orientJSON(t, out)
	if got, _ := doc["status"].(string); got != "ok" {
		t.Fatalf("mpm_orientation status=%q want ok: %v", got, doc)
	}
	if got, _ := doc["project_id"].(string); got != projA {
		t.Fatalf("mpm_orientation project=%q want %q", got, projA)
	}
}

func mkdirAllForBindingTest(path string) error {
	return os.MkdirAll(path, 0700)
}
