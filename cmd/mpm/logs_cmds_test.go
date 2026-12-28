package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func timeNowUnix() int64           { return time.Now().Unix() }
func timeRFC3339(sec int64) string { return time.Unix(sec, 0).UTC().Format(time.RFC3339) }

func TestLogsCLIReadOnlyRedactedJSONAndHelp(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := orientWorkspace(t, monitorTestProject)
	db := monitorOpenDB(t, ws)
	now := timeNowUnix()
	if _, err := db.Exec(`INSERT INTO system_audit_log
		(id,level,component,message,stack_trace,context,created_at,mpm_session_id,event_code)
		VALUES (?,?,?,?,?,?,?,?,?)`,
		"aud-cli-1", "error", "security", "Authorization: Bearer sk-cli-secret-1234567890", "STACK_CLI_SECRET",
		`{"context":"CONTEXT_CLI_SECRET"}`, now-60, "sess-cli", "auth_failure"); err != nil {
		t.Fatal(err)
	}
	dbDir := filepath.Join(ws, "src", "db")
	if err := os.WriteFile(filepath.Join(dbDir, "watchdog.jsonl"), []byte(
		`{"v":2,"ts":"`+timeRFC3339(now-120)+`","level":"error","op":"exec","detail":"password=CLI_WD_SECRET","error":"token=CLI_WD_ERR"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dbDir, "mirror.jsonl"), []byte(
		`{"v":2,"ts":"`+timeRFC3339(now-180)+`","op":"memory_created","id":"mem-cli","preview":"CLI_PREVIEW_SECRET","reason":"ok"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	coordDir := filepath.Join(ws, "coordination")
	if err := os.MkdirAll(coordDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(coordDir, "history.json"), []byte(
		`[{"id":"coord-cli","ts":"`+timeRFC3339(now-240)+`","project_id":"cpj-f2fe1ca0fc4475d6","agent":"omega","outcome":"completed","summary":"token=CLI_COORD_SECRET"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	before := monitorDBDigest(t, ws)
	out, errOut, code := orientRun(t, ws, nil, "logs", "--json", "--source", "audit,watchdog,coordination,mirror", "--limit", "20")
	if code != 0 {
		t.Fatalf("mpm logs --json rc=%d err=%s out=%s", code, errOut, out)
	}
	var doc map[string]interface{}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("mpm logs --json not JSON: %v\n%s", err, out)
	}
	if doc["success"] != true || doc["read_only"] != true {
		t.Fatalf("envelope flags: %+v", doc)
	}
	for _, forbidden := range []string{"sk-cli-secret", "STACK_CLI_SECRET", "CONTEXT_CLI_SECRET", "CLI_WD_SECRET", "CLI_WD_ERR", "CLI_PREVIEW_SECRET", "CLI_COORD_SECRET"} {
		if strings.Contains(out, forbidden) {
			t.Errorf("logs output leaked %q: %s", forbidden, out)
		}
	}
	if !strings.Contains(out, "coord-cli") || !strings.Contains(out, "aud-cli-1") {
		t.Fatalf("expected seeded entries in output: %s", out)
	}
	if monitorDBDigest(t, ws) != before {
		t.Fatal("mpm logs mutated the database")
	}
	// --sources lists fixed names without filesystem paths.
	srcOut, srcErr, srcCode := orientRun(t, ws, nil, "logs", "--sources")
	if srcCode != 0 {
		t.Fatalf("logs --sources rc=%d err=%s", srcCode, srcErr)
	}
	for _, want := range []string{"audit", "watchdog", "activation", "coordination", "mirror", "bash-remote"} {
		if !strings.Contains(srcOut, want) {
			t.Errorf("--sources missing %q:\n%s", want, srcOut)
		}
	}
	if strings.Contains(srcOut, ws) || strings.Contains(srcOut, "/home/") {
		t.Fatalf("--sources leaked paths:\n%s", srcOut)
	}
	helpOut, _, helpCode := orientRun(t, ws, nil, "logs", "--help")
	if helpCode != 0 || !strings.Contains(helpOut, "mpm logs") || !strings.Contains(helpOut, "read-only") {
		t.Fatalf("logs --help rc=%d out=%s", helpCode, helpOut)
	}
	badOut, badErr, badCode := orientRun(t, ws, nil, "logs", "--bogus")
	if badCode == 0 {
		t.Fatalf("unknown option accepted: out=%s err=%s", badOut, badErr)
	}
}

func TestLogsCLIMissingWorkspaceCreatesNoDatabase(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := filepath.Join(t.TempDir(), "absent-ws")
	out, errOut, code := orientRun(t, ws, nil, "logs", "--json", "--source", "audit,watchdog")
	if code != 0 {
		t.Fatalf("logs without db rc=%d err=%s out=%s", code, errOut, out)
	}
	var doc map[string]interface{}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(ws, "src", "db", "mpm.db")); !os.IsNotExist(err) {
		t.Fatalf("logs created a database: %v", err)
	}
}
