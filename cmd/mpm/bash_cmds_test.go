package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/flowbyte-com/mpm/internal/testenv"
)

func parseJSONObject(t *testing.T, out string) map[string]interface{} {
	t.Helper()
	var doc map[string]interface{}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &doc); err != nil {
		t.Fatalf("parse JSON output: %v\n%s", err, out)
	}
	return doc
}

func TestBashCLIHelpIsInertAndLocalOnly(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := t.TempDir()
	cases := [][]string{
		{"bash"},
		{"bash", "--help"},
		{"bash", "run", "--help"},
		{"bash", "history", "--help"},
		{"bash", "status", "--help"},
		{"bash", "on", "--help"},
		{"bash", "off", "--help"},
		{"help", "bash"},
	}
	for _, args := range cases {
		out, errOut, code := orientRun(t, ws, nil, args...)
		if code != 0 {
			t.Fatalf("%v rc=%d out=%s err=%s", args, code, out, errOut)
		}
		if strings.TrimSpace(out) == "" {
			t.Fatalf("%v printed no help", args)
		}
	}
	out, _, _ := orientRun(t, ws, nil, "bash", "--help")
	for _, want := range []string{"local-only", "disabled by default", "run", "history", "status", "on", "off", "1000", "no privilege elevation", "no remote"} {
		if !strings.Contains(strings.ToLower(out), strings.ToLower(want)) {
			t.Fatalf("bash help missing %q:\n%s", want, out)
		}
	}
	if _, err := os.Stat(filepath.Join(ws, "bash")); !os.IsNotExist(err) {
		t.Fatalf("help request created bash state directory: %v", err)
	}

	// No remote/MCP tool or generic call surface exists.
	if out, errOut, code := orientRun(t, ws, nil, "call", "mpm_bash", "--payload", `{"action":"run"}`); code == 0 && !strings.Contains(out+errOut, "unknown") {
		t.Fatalf("mpm_bash unexpectedly callable: out=%s err=%s", out, errOut)
	}
}

func TestBashCLIDisabledControlsHistoryAndRedaction(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := t.TempDir()
	marker := filepath.Join(ws, "marker")

	// Read-only status is disabled by default and creates no files.
	out, errOut, code := orientRun(t, ws, nil, "bash", "status", "--json")
	if code != 0 {
		t.Fatalf("status rc=%d out=%s err=%s", code, out, errOut)
	}
	st := parseJSONObject(t, out)
	if st["enabled"] != false || st["state_valid"] != true || st["local_only"] != true ||
		st["remote_surface"] != false || st["privilege_elevation"] != false ||
		st["history_limit"] != float64(1000) || st["history_count"] != float64(0) {
		t.Fatalf("initial status = %+v", st)
	}
	if _, err := os.Stat(filepath.Join(ws, "bash")); !os.IsNotExist(err) {
		t.Fatalf("status --json created bash directory: %v", err)
	}

	// Disabled run is refused, never executes, and is recorded as a refusal.
	out, errOut, code = orientRun(t, ws, nil, "bash", "run", "--json", "--", "touch "+marker)
	if code != 1 {
		t.Fatalf("disabled run rc=%d out=%s err=%s", code, out, errOut)
	}
	res := parseJSONObject(t, out)
	if res["success"] != false || res["outcome"] != "refused" || res["reason"] != "disabled" {
		t.Fatalf("disabled run JSON = %+v", res)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("disabled run executed command: %v", err)
	}
	histOut, histErr, code := orientRun(t, ws, nil, "bash", "history", "--json")
	if code != 0 {
		t.Fatalf("history rc=%d out=%s err=%s", code, histOut, histErr)
	}
	hist := parseJSONObject(t, histOut)
	if hist["count"] != float64(1) || hist["total"] != float64(1) {
		t.Fatalf("history after disabled refusal = %+v", hist)
	}
	entry := hist["entries"].([]interface{})[0].(map[string]interface{})
	if entry["outcome"] != "refused" || entry["reason"] != "disabled" {
		t.Fatalf("disabled history entry = %+v", entry)
	}

	// Enable locally; state and history are private.
	onOut, onErr, code := orientRun(t, ws, nil, "bash", "on", "--json")
	if code != 0 {
		t.Fatalf("on rc=%d out=%s err=%s", code, onOut, onErr)
	}
	if on := parseJSONObject(t, onOut); on["enabled"] != true || on["success"] != true {
		t.Fatalf("on JSON = %+v", on)
	}
	if info, err := os.Stat(filepath.Join(ws, "bash")); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("bash dir mode=%v err=%v", info.Mode().Perm(), err)
	}
	if info, err := os.Stat(filepath.Join(ws, "bash", "state.json")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("state mode=%v err=%v", info.Mode().Perm(), err)
	}

	// Human run passes bounded output through and exits 0.
	out, errOut, code = orientRun(t, ws, nil, "bash", "run", "--", "echo hello-bash")
	if code != 0 || strings.TrimSpace(out) != "hello-bash" {
		t.Fatalf("human run rc=%d out=%q err=%s", code, out, errOut)
	}

	// Child exit status and timeout terminal exit codes are preserved.
	_, _, code = orientRun(t, ws, nil, "bash", "run", "--", "exit 42")
	if code != 42 {
		t.Fatalf("exit status = %d, want 42", code)
	}
	timeoutOut, timeoutErr, code := orientRun(t, ws, nil, "bash", "run", "--timeout", "200ms", "--json", "--", "trap '' TERM; sleep 10")
	if code != 124 {
		t.Fatalf("timeout rc=%d out=%s err=%s", code, timeoutOut, timeoutErr)
	}
	timeoutJSON := parseJSONObject(t, timeoutOut)
	if timeoutJSON["outcome"] != "timeout" || timeoutJSON["process_group_cleaned"] != true {
		t.Fatalf("timeout JSON = %+v", timeoutJSON)
	}

	// Output bound is enforced; JSON mode returns metadata only.
	out, errOut, code = orientRun(t, ws, nil, "bash", "run", "--max-output", "8", "--", "printf ABCDEFGHIJKLMNOP")
	if code != 0 || out != "ABCDEFGH" {
		t.Fatalf("bounded output rc=%d out=%q err=%s", code, out, errOut)
	}
	if !strings.Contains(errOut, "output truncated") {
		t.Fatalf("missing truncation notice on stderr: %q", errOut)
	}
	jsonOut, _, code := orientRun(t, ws, nil, "bash", "run", "--json", "--", "printf JSONEFFECT")
	if code != 0 || strings.Contains(jsonOut, "JSONEFFECT") {
		t.Fatalf("json run leaked/captured output rc=%d out=%s", code, jsonOut)
	}
	if jr := parseJSONObject(t, jsonOut); jr["outcome"] != "success" || jr["output_bytes"] != float64(10) || jr["exit_code"] != float64(0) {
		t.Fatalf("json run = %+v", jr)
	}

	// Secret command text is sanitized before persistence; stdout is not stored.
	secret := "cli-topsecret-value-987"
	_, _, code = orientRun(t, ws, nil, "bash", "run", "--json", "--", "DB_PASSWORD='"+secret+"' true; head -c 16 /dev/zero | tr '\\0' Z")
	if code != 0 {
		t.Fatalf("secret run failed: %d", code)
	}
	historyRaw, err := os.ReadFile(filepath.Join(ws, "bash", "history.json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(historyRaw, []byte(secret)) || bytes.Contains(historyRaw, []byte("ZZZZ")) {
		t.Fatalf("history persisted secret/output: %s", historyRaw)
	}
	if !bytes.Contains(historyRaw, []byte("[REDACTED]")) {
		t.Fatalf("history missing redaction marker: %s", historyRaw)
	}
	if info, err := os.Stat(filepath.Join(ws, "bash", "history.json")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("history mode=%v err=%v", info.Mode().Perm(), err)
	}

	// Negative controls: unknown options/verbs and privilege flags fail.
	for _, args := range [][]string{
		{"bash", "bogus"},
		{"bash", "run", "--bogus", "true"},
		{"bash", "run", "--sudo", "id"},
		{"bash", "run", "--user", "root", "id"},
		{"bash", "history", "--limit", "0"},
		{"bash", "history", "--limit", "1001"},
		{"bash", "history", "--bogus"},
	} {
		if _, errOut, code := orientRun(t, ws, nil, args...); code == 0 {
			t.Fatalf("%v accepted: %s", args, errOut)
		}
	}

	// Disable is immediate; next run is refused.
	offOut, offErr, code := orientRun(t, ws, nil, "bash", "off", "--json")
	if code != 0 {
		t.Fatalf("off rc=%d out=%s err=%s", code, offOut, offErr)
	}
	if off := parseJSONObject(t, offOut); off["enabled"] != false || off["success"] != true {
		t.Fatalf("off JSON = %+v", off)
	}
	if _, _, code := orientRun(t, ws, nil, "bash", "run", "--", "true"); code != 1 {
		t.Fatalf("run after off rc=%d", code)
	}
}

func TestBashCLIFailsClosedOnAuditFailure(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := t.TempDir()
	if out, errOut, code := orientRun(t, ws, nil, "bash", "on", "--json"); code != 0 {
		t.Fatalf("on rc=%d out=%s err=%s", code, out, errOut)
	}
	historyPath := filepath.Join(ws, "bash", "history.json")
	if err := os.WriteFile(historyPath, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(ws, "audit-marker")
	out, errOut, code := orientRun(t, ws, nil, "bash", "run", "--json", "--", "touch "+marker)
	if code == 0 || !strings.Contains(out+errOut, "audit") {
		t.Fatalf("corrupt history run rc=%d out=%s err=%s", code, out, errOut)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("command executed despite corrupt audit history: %v", err)
	}
	// Insecure history permissions also fail closed before execution.
	if err := os.WriteFile(historyPath, []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(historyPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, errOut, code := orientRun(t, ws, nil, "bash", "run", "--", "touch "+marker); code == 0 {
		t.Fatalf("insecure history run accepted: out=%s err=%s", out, errOut)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("command executed despite insecure history: %v", err)
	}
}

func TestBashCLIConcurrentRunsKeepBoundedHistory(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := t.TempDir()
	if out, errOut, code := orientRun(t, ws, nil, "bash", "on", "--json"); code != 0 {
		t.Fatalf("on rc=%d out=%s err=%s", code, out, errOut)
	}
	const n = 12
	cmds := make([]*exec.Cmd, n)
	for i := 0; i < n; i++ {
		cmd := exec.Command(mpmBin, "bash", "run", "--json", "--", "true")
		cmd.Env = testenv.WithExtra(t, "MPM_WORKSPACE="+ws, "MPM_SCHEDULER_DISABLED=1")
		cmds[i] = cmd
	}
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := range cmds {
		wg.Add(1)
		go func(cmd *exec.Cmd) {
			defer wg.Done()
			if out, err := cmd.CombinedOutput(); err != nil {
				errs <- fmt.Errorf("%v: %s", err, out)
			}
		}(cmds[i])
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent run: %v", err)
	}
	out, errOut, code := orientRun(t, ws, nil, "bash", "history", "--json", "--limit", "1000")
	if code != 0 {
		t.Fatalf("history rc=%d out=%s err=%s", code, out, errOut)
	}
	doc := parseJSONObject(t, out)
	if doc["total"] != float64(n) || doc["count"] != float64(n) {
		t.Fatalf("concurrent history = %+v", doc)
	}
	var entries []map[string]interface{}
	raw, err := os.ReadFile(filepath.Join(ws, "bash", "history.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatalf("history JSON not valid after concurrency: %v", err)
	}
	if len(entries) != n {
		t.Fatalf("stored entries = %d, want %d", len(entries), n)
	}
	for _, e := range entries {
		if e["outcome"] != "success" {
			t.Fatalf("concurrent entry = %+v", e)
		}
	}
}

func TestBashCLIHistoryRotationTrimsToLatest1000(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := t.TempDir()
	if out, errOut, code := orientRun(t, ws, nil, "bash", "on", "--json"); code != 0 {
		t.Fatalf("on rc=%d out=%s err=%s", code, out, errOut)
	}
	// Pre-seed 1004 valid private records, then one real CLI run must trim to
	// the newest 1000 (dropping old-0000..old-0004).
	type rec struct {
		ID                 string `json:"id"`
		StartedAt          int64  `json:"started_at"`
		StartedAtRFC3339   string `json:"started_at_rfc3339"`
		CompletedAt        int64  `json:"completed_at,omitempty"`
		CompletedAtRFC3339 string `json:"completed_at_rfc3339,omitempty"`
		DurationMs         int64  `json:"duration_ms"`
		Outcome            string `json:"outcome"`
		Command            string `json:"command"`
		CommandRedacted    bool   `json:"command_redacted"`
		CommandTruncated   bool   `json:"command_truncated"`
	}
	seeded := make([]rec, 0, 1004)
	for i := 0; i < 1004; i++ {
		seeded = append(seeded, rec{
			ID: fmt.Sprintf("old-%04d", i), StartedAt: int64(1700000000 + i),
			StartedAtRFC3339: "2023-11-14T22:13:20Z", DurationMs: 0,
			Outcome: "success", Command: "true",
		})
	}
	raw, err := json.Marshal(seeded)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "bash", "history.json"), append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, errOut, code := orientRun(t, ws, nil, "bash", "run", "--json", "--", "true"); code != 0 {
		t.Fatalf("run rc=%d out=%s err=%s", code, out, errOut)
	}
	out, errOut, code := orientRun(t, ws, nil, "bash", "history", "--json", "--limit", "1000")
	if code != 0 {
		t.Fatalf("history rc=%d out=%s err=%s", code, out, errOut)
	}
	doc := parseJSONObject(t, out)
	if doc["total"] != float64(1000) || doc["count"] != float64(1000) {
		t.Fatalf("rotated history counts = %+v", doc)
	}
	entries := doc["entries"].([]interface{})
	first := entries[0].(map[string]interface{})
	last := entries[len(entries)-1].(map[string]interface{})
	if first["outcome"] != "success" || last["id"] != "old-0005" {
		t.Fatalf("rotation window first=%+v last=%+v", first, last)
	}
}
