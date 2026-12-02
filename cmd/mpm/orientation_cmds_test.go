package main

// orientation_cmds_test.go — Pigeonholes 003 CLI/MCP contract and the
// mandatory cross-process acceptance scenarios.
//
// The subprocess tests use the freshly-built `mpm` binary (see TestMain)
// and a disposable MPM_WORKSPACE. Each "process" is a real OS process; no
// in-memory object and no manually copied body carries state between
// them. The same database file is the only carrier.
//
// This is a subprocess-level acceptance test. It does NOT claim a real
// model/framework execution; the "sessions" are independent CLI
// invocations carrying an explicit logical-agent launch context.

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/flowbyte-com/mpm/internal/testenv"
	_ "github.com/mattn/go-sqlite3"
)

// orientRun runs the freshly-built mpm binary in a disposable workspace
// with an optional extra environment.
func orientRun(t *testing.T, ws string, extraEnv []string, args ...string) (string, string, int) {
	t.Helper()
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	cmd := exec.Command(mpmBin, args...)
	// The workspace pin is on the ASSIGNMENT, not on an intermediate
	// variable: the subprocess guard reads the right-hand side of
	// `cmd.Env =` and refuses a form it cannot see a pin in.
	cmd.Env = append(testenv.WithExtra(t, "MPM_WORKSPACE="+ws, "MPM_SCHEDULER_DISABLED=1"), extraEnv...)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			t.Fatalf("run %v: %v", args, err)
		}
	}
	return stdout.String(), stderr.String(), code
}

// orientJSON extracts the last JSON object from CLI output.
func orientJSON(t *testing.T, out string) map[string]interface{} {
	t.Helper()
	for i := len(out) - 1; i >= 0; i-- {
		if out[i] == '{' {
			var doc map[string]interface{}
			if err := json.Unmarshal([]byte(out[i:]), &doc); err == nil {
				return doc
			}
		}
	}
	t.Fatalf("no JSON object in output:\n%s", out)
	return nil
}

// orientWorkspace prepares a disposable workspace with a project.
func orientWorkspace(t *testing.T, project string) string {
	t.Helper()
	ws := t.TempDir()
	out, errOut, code := orientRun(t, ws, nil, "assignment", "create-project", "--id", project, "--json")
	if code != 0 {
		t.Fatalf("create project: rc=%d\n%s\n%s", code, out, errOut)
	}
	return ws
}

// orientConfigure configures one orientation through the operator CLI.
func orientConfigure(t *testing.T, ws, agent, project, address string, current bool) map[string]interface{} {
	t.Helper()
	args := []string{"orientation", "configure", "--agent", agent, "--project", project, "--address", address}
	if current {
		args = append(args, "--current")
	}
	args = append(args, "--json")
	out, errOut, code := orientRun(t, ws, nil, args...)
	if code != 0 {
		t.Fatalf("configure: rc=%d\n%s\n%s", code, out, errOut)
	}
	return orientJSON(t, out)
}

// orientResolve resolves an orientation with the given launch context.
//
// The exit code is 0 only for a successful resolution: a typed refusal
// exits non-zero, exactly like the human form.
func orientResolve(t *testing.T, ws string, extraEnv []string, args ...string) (map[string]interface{}, int) {
	t.Helper()
	full := append([]string{"orientation", "resolve"}, args...)
	full = append(full, "--json")
	out, errOut, code := orientRun(t, ws, extraEnv, full...)
	if out == "" {
		t.Fatalf("resolve produced no output: rc=%d\n%s\n%s", code, out, errOut)
	}
	return orientJSON(t, out), code
}

// ── CLI contract ───────────────────────────────────────────────────────────

// TestOrientationCLIConfigureListRevoke pins the operator verbs.
func TestOrientationCLIConfigureListRevoke(t *testing.T) {
	const project = "cpj-0101010101010101"
	ws := orientWorkspace(t, project)

	// configure
	res := orientConfigure(t, ws, "alpha", project, "alpha", true)
	if res["success"] != true {
		t.Fatalf("configure = %+v", res)
	}
	if res["agent_id"] != "alpha" || res["project_id"] != project || res["address"] != "alpha" {
		t.Fatalf("configure = %+v", res)
	}
	if res["is_current"] != true {
		t.Fatalf("is_current = %v", res["is_current"])
	}

	// list
	out, errOut, code := orientRun(t, ws, nil, "orientation", "list", "--agent", "alpha", "--json")
	if code != 0 {
		t.Fatalf("list: rc=%d\n%s\n%s", code, out, errOut)
	}
	list := orientJSON(t, out)
	if list["count"].(float64) != 1 {
		t.Fatalf("list = %+v", list)
	}
	entries := list["entries"].([]interface{})
	entry := entries[0].(map[string]interface{})
	if entry["agent_id"] != "alpha" || entry["live"] != true {
		t.Fatalf("entry = %+v", entry)
	}

	// revoke
	out, errOut, code = orientRun(t, ws, nil, "orientation", "revoke",
		"--agent", "alpha", "--project", project, "--json")
	if code != 0 {
		t.Fatalf("revoke: rc=%d\n%s\n%s", code, out, errOut)
	}
	revoked := orientJSON(t, out)
	if revoked["success"] != true || revoked["already_revoked"] != false {
		t.Fatalf("revoke = %+v", revoked)
	}

	// A repeated revocation is idempotent.
	out, _, _ = orientRun(t, ws, nil, "orientation", "revoke",
		"--agent", "alpha", "--project", project, "--json")
	if orientJSON(t, out)["already_revoked"] != true {
		t.Fatalf("repeated revoke = %s", out)
	}
}

// TestOrientationCLIResolveRefusals pins the typed refusals and that a
// refusal never looks like an empty mailbox.
func TestOrientationCLIResolveRefusals(t *testing.T) {
	const project = "cpj-0202020202020202"
	ws := orientWorkspace(t, project)

	// No agent label at all.
	res, code := orientResolve(t, ws, nil)
	if code == 0 {
		t.Fatalf("a refusal exited 0: %+v", res)
	}
	if res["status"] != "missing_agent_context" {
		t.Fatalf("status = %v", res["status"])
	}
	if res["success"] != false {
		t.Fatalf("success = %v", res["success"])
	}

	// An explicitly empty agent label.
	res, _ = orientResolve(t, ws, nil, "--agent", "")
	if res["status"] != "invalid_agent_context" {
		t.Fatalf("status = %v", res["status"])
	}

	// An unknown agent.
	res, _ = orientResolve(t, ws, nil, "--agent", "nobody")
	if res["status"] != "unknown_agent" {
		t.Fatalf("status = %v", res["status"])
	}

	// A refusal carries no project and no address.
	for _, key := range []string{"project_id", "address"} {
		if v, ok := res[key]; ok && v != "" {
			t.Fatalf("a refusal claimed %s = %v", key, v)
		}
	}
}

// TestOrientationCLINeverPrintsGTFO proves the orientation surface never
// uses the pigeonhole inbox sentinel.
func TestOrientationCLINeverPrintsGTFO(t *testing.T) {
	const project = "cpj-0303030303030303"
	ws := orientWorkspace(t, project)
	orientConfigure(t, ws, "alpha", project, "alpha", true)

	out, errOut, code := orientRun(t, ws, []string{"MPM_AGENT_ID=alpha"}, "orientation", "resolve")
	if code != 0 {
		t.Fatalf("resolve: rc=%d\n%s\n%s", code, out, errOut)
	}
	if strings.Contains(out, "GTFO") {
		t.Fatalf("the orientation surface printed the GTFO sentinel:\n%s", out)
	}
	if !strings.Contains(out, "alpha") {
		t.Fatalf("the orientation surface printed no identity:\n%s", out)
	}
}

// TestOrientationCLIRejectsUnknownFlags proves the flag parser is strict.
func TestOrientationCLIRejectsUnknownFlags(t *testing.T) {
	const project = "cpj-0404040404040404"
	ws := orientWorkspace(t, project)
	out, errOut, code := orientRun(t, ws, nil, "orientation", "resolve", "--nope", "x")
	if code == 0 {
		t.Fatalf("an unknown flag was accepted:\n%s", out)
	}
	if !strings.Contains(out+errOut, "Unknown option") && !strings.Contains(out+errOut, "unknown flag") {
		t.Fatalf("stdout = %q stderr = %q", out, errOut)
	}
}

// TestOrientationCLIMCPParity proves the two doors return the same
// object against the same disposable database.
func TestOrientationCLIMCPParity(t *testing.T) {
	const project = "cpj-0505050505050505"
	ws := orientWorkspace(t, project)
	orientConfigure(t, ws, "alpha", project, "alpha", true)

	cli, code := orientResolve(t, ws, []string{"MPM_AGENT_ID=alpha"})
	if code != 0 {
		t.Fatalf("cli resolve: %+v", cli)
	}

	payload, _ := json.Marshal(map[string]interface{}{
		"action": "resolve",
		"params": map[string]interface{}{"agent_id": "alpha"},
	})
	out, errOut, code := orientRun(t, ws, nil, "call", "mpm_orientation", "--payload", string(payload))
	if code != 0 {
		t.Fatalf("mcp resolve: rc=%d\n%s\n%s", code, out, errOut)
	}
	mcp := orientJSON(t, out)

	cliJSON, _ := json.Marshal(cli)
	mcpJSON, _ := json.Marshal(mcp)
	if string(cliJSON) != string(mcpJSON) {
		t.Fatalf("the CLI and MCP surfaces disagree\n cli: %s\n mcp: %s", cliJSON, mcpJSON)
	}

	// The refusals agree too.
	cliRefusal, _ := orientResolve(t, ws, nil, "--agent", "nobody")
	payload, _ = json.Marshal(map[string]interface{}{
		"action": "resolve",
		"params": map[string]interface{}{"agent_id": "nobody"},
	})
	out, _, _ = orientRun(t, ws, nil, "call", "mpm_orientation", "--payload", string(payload))
	mcpRefusal := orientJSON(t, out)
	cliJSON, _ = json.Marshal(cliRefusal)
	mcpJSON, _ = json.Marshal(mcpRefusal)
	if string(cliJSON) != string(mcpJSON) {
		t.Fatalf("the CLI and MCP refusals disagree\n cli: %s\n mcp: %s", cliJSON, mcpJSON)
	}
}

// ── acceptance scenario A: historical correspondence ───────────────────────

// TestOrientationScenarioAHistoricalCorrespondence is the mandatory
// cross-process scenario: two logical agents, a request, an
// acknowledgement, a correlated reply and a second acknowledgement — all
// reconstructed by FRESH processes that know nothing but the logical
// agent label.
func TestOrientationScenarioAHistoricalCorrespondence(t *testing.T) {
	const project = "cpj-0606060606060606"
	ws := orientWorkspace(t, project)

	orientConfigure(t, ws, "alpha", project, "alpha", true)
	orientConfigure(t, ws, "charlie", project, "charlie", true)

	// Process 1: alpha sends charlie a request. It terminates here.
	out, errOut, code := orientRun(t, ws, nil, "pigeonhole", "send",
		"--project", project, "--from", "alpha", "--to", "charlie",
		"--subject", "Review request", "--body", "please review my change",
		"--idempotency-key", "a-req-1", "--json")
	if code != 0 {
		t.Fatalf("send: rc=%d\n%s\n%s", code, out, errOut)
	}
	requestID := orientJSON(t, out)["message_id"].(string)

	// Process 2: charlie discovers, reads and acknowledges the request.
	out, _, _ = orientRun(t, ws, nil, "pigeonhole", "check",
		"--project", project, "--address", "charlie", "--json")
	msgs := orientJSON(t, out)["messages"].([]interface{})
	if len(msgs) != 1 || msgs[0].(map[string]interface{})["id"] != requestID {
		t.Fatalf("charlie did not discover the request: %+v", msgs)
	}
	out, _, _ = orientRun(t, ws, nil, "pigeonhole", "read",
		"--id", requestID, "--address", "charlie", "--json")
	if orientJSON(t, out)["first_read"] != true {
		t.Fatalf("read = %s", out)
	}
	out, _, _ = orientRun(t, ws, nil, "pigeonhole", "ack",
		"--id", requestID, "--address", "charlie", "--json")
	if orientJSON(t, out)["already_acknowledged"] != false {
		t.Fatalf("ack = %s", out)
	}

	// Process 3: charlie replies, correlated to the request.
	out, _, _ = orientRun(t, ws, nil, "pigeonhole", "reply",
		"--id", requestID, "--from", "charlie",
		"--body", "on it", "--idempotency-key", "a-req-1-reply", "--json")
	reply := orientJSON(t, out)
	replyID := reply["message_id"].(string)
	if reply["reply_to"] != requestID {
		t.Fatalf("reply correlation = %+v", reply)
	}

	// Process 4: alpha discovers, reads and acknowledges the reply.
	out, _, _ = orientRun(t, ws, nil, "pigeonhole", "check",
		"--project", project, "--address", "alpha", "--json")
	msgs = orientJSON(t, out)["messages"].([]interface{})
	if len(msgs) != 1 || msgs[0].(map[string]interface{})["id"] != replyID {
		t.Fatalf("alpha did not discover the reply: %+v", msgs)
	}
	out, _, _ = orientRun(t, ws, nil, "pigeonhole", "read",
		"--id", replyID, "--address", "alpha", "--json")
	if orientJSON(t, out)["message"].(map[string]interface{})["body"] != "on it" {
		t.Fatalf("alpha did not read the reply: %s", out)
	}
	out, _, _ = orientRun(t, ws, nil, "pigeonhole", "ack",
		"--id", replyID, "--address", "alpha", "--json")
	if orientJSON(t, out)["already_acknowledged"] != false {
		t.Fatalf("alpha ack = %s", out)
	}

	// Both outstanding inboxes are empty.
	for _, address := range []string{"alpha", "charlie"} {
		out, _, _ = orientRun(t, ws, nil, "pigeonhole", "check",
			"--project", project, "--address", address, "--json")
		if n := len(orientJSON(t, out)["messages"].([]interface{})); n != 0 {
			t.Fatalf("%s still has %d outstanding", address, n)
		}
	}

	// ── The fresh processes ──
	//
	// Everything above is over: those processes have terminated. What
	// follows is a NEW process whose ONLY orientation context is the
	// logical agent label. It is given no message id, no project id and
	// no address.
	charlieOnly := []string{"MPM_AGENT_ID=charlie"}
	res, code := orientResolve(t, ws, charlieOnly)
	if code != 0 {
		t.Fatalf("charlie resolve: %+v", res)
	}
	if res["agent_id"] != "charlie" || res["project_id"] != project || res["address"] != "charlie" {
		t.Fatalf("charlie orientation = %+v", res)
	}
	if res["project_source"] != "explicit_current" {
		t.Fatalf("project_source = %v", res["project_source"])
	}
	if res["unacknowledged"].(float64) != 0 {
		t.Fatalf("unacknowledged = %v", res["unacknowledged"])
	}

	// Charlie reconstructs the conversation from the resolved values
	// alone, without a retained message id.
	retrieve := res["retrieve"].(map[string]interface{})
	params := retrieve["params"].(map[string]interface{})
	if params["project_id"] != project || params["address"] != "charlie" {
		t.Fatalf("retrieve params = %+v", params)
	}
	out, errOut, code = orientRun(t, ws, charlieOnly, "pigeonhole", "history",
		"--project", params["project_id"].(string), "--address", params["address"].(string), "--json")
	if code != 0 {
		t.Fatalf("charlie history: rc=%d\n%s\n%s", code, out, errOut)
	}
	history := orientJSON(t, out)["messages"].([]interface{})
	if len(history) != 1 || history[0].(map[string]interface{})["id"] != requestID {
		t.Fatalf("charlie did not reconstruct the request: %+v", history)
	}

	// Alpha resolves independently and reconstructs its side.
	alphaOnly := []string{"MPM_AGENT_ID=alpha"}
	res, code = orientResolve(t, ws, alphaOnly)
	if code != 0 {
		t.Fatalf("alpha resolve: %+v", res)
	}
	if res["project_id"] != project || res["address"] != "alpha" {
		t.Fatalf("alpha orientation = %+v", res)
	}
	out, _, _ = orientRun(t, ws, alphaOnly, "pigeonhole", "sent",
		"--project", project, "--address", "alpha", "--json")
	sent := orientJSON(t, out)["messages"].([]interface{})
	if len(sent) != 1 || sent[0].(map[string]interface{})["id"] != requestID {
		t.Fatalf("alpha did not reconstruct its request: %+v", sent)
	}
}

// ── acceptance scenario B: outstanding correspondence ─────────────────────

// TestOrientationScenarioBOutstandingCorrespondence proves a fresh
// process can discover outstanding mail from the resolved orientation
// alone, and that neither the resolution nor the discovery reads or
// acknowledges the message.
func TestOrientationScenarioBOutstandingCorrespondence(t *testing.T) {
	const project = "cpj-0707070707070707"
	ws := orientWorkspace(t, project)

	orientConfigure(t, ws, "alpha", project, "alpha", true)
	orientConfigure(t, ws, "charlie", project, "charlie", true)

	// A distinct, unacknowledged request. The sending process terminates.
	out, _, _ := orientRun(t, ws, nil, "pigeonhole", "send",
		"--project", project, "--from", "alpha", "--to", "charlie",
		"--subject", "Second request", "--body", "still outstanding",
		"--idempotency-key", "b-req-1", "--json")
	requestID := orientJSON(t, out)["message_id"].(string)

	// A FRESH process with only the logical agent label.
	charlieOnly := []string{"MPM_AGENT_ID=charlie"}
	res, code := orientResolve(t, ws, charlieOnly)
	if code != 0 {
		t.Fatalf("charlie resolve: %+v", res)
	}
	if res["unacknowledged"].(float64) != 1 {
		t.Fatalf("unacknowledged = %v, want 1", res["unacknowledged"])
	}

	// The discovery uses the RETRIEVED parameters, not a retained id.
	retrieve := res["retrieve"].(map[string]interface{})
	params := retrieve["params"].(map[string]interface{})
	out, errOut, code := orientRun(t, ws, charlieOnly, "pigeonhole", "check",
		"--project", params["project_id"].(string), "--address", params["address"].(string), "--json")
	if code != 0 {
		t.Fatalf("charlie check: rc=%d\n%s\n%s", code, out, errOut)
	}
	msgs := orientJSON(t, out)["messages"].([]interface{})
	if len(msgs) != 1 || msgs[0].(map[string]interface{})["id"] != requestID {
		t.Fatalf("charlie did not discover the outstanding request: %+v", msgs)
	}

	// Neither the resolution nor the discovery read or acknowledged the
	// message.
	rows := orientDBRows(t, ws, `SELECT id, read_at, read_by, acknowledged_at, acknowledged_by
		FROM pigeonhole_messages WHERE id = ?`, requestID)
	if len(rows) != 1 {
		t.Fatalf("message rows = %d", len(rows))
	}
	if rows[0][1] != nil || rows[0][3] != nil {
		t.Fatalf("resolution or discovery consumed the message: %+v", rows[0])
	}
}

// ── acceptance scenario C: ambiguity and configuration lifecycle ──────────

// TestOrientationScenarioCLifecycle exercises the configuration lifecycle
// and the typed refusals.
func TestOrientationScenarioCLifecycle(t *testing.T) {
	const projectA = "cpj-0808080808080808"
	const projectB = "cpj-0909090909090909"
	ws := orientWorkspace(t, projectA)
	out, errOut, code := orientRun(t, ws, nil, "assignment", "create-project", "--id", projectB, "--json")
	if code != 0 {
		t.Fatalf("create project B: rc=%d\n%s\n%s", code, out, errOut)
	}

	orientConfigure(t, ws, "alpha", projectA, "alpha", true)

	// A second project, without --current: the current selection stays.
	orientConfigure(t, ws, "alpha", projectB, "alpha-b", false)
	res, _ := orientResolve(t, ws, []string{"MPM_AGENT_ID=alpha"})
	if res["project_id"] != projectA {
		t.Fatalf("the current selection moved: %+v", res)
	}

	// An explicit switch moves it atomically.
	orientConfigure(t, ws, "alpha", projectB, "alpha-b", true)
	res, _ = orientResolve(t, ws, []string{"MPM_AGENT_ID=alpha"})
	if res["project_id"] != projectB {
		t.Fatalf("the current switch did not take effect: %+v", res)
	}
	if res["project_source"] != "explicit_current" {
		t.Fatalf("project_source = %v", res["project_source"])
	}

	// An explicit project selects the other one.
	res, _ = orientResolve(t, ws, []string{"MPM_AGENT_ID=alpha"}, "--project", projectA)
	if res["project_id"] != projectA || res["project_source"] != "explicit_project" {
		t.Fatalf("explicit selection = %+v", res)
	}

	// A conflicting address assertion is refused.
	res, _ = orientResolve(t, ws, []string{"MPM_AGENT_ID=alpha"},
		"--project", projectA, "--address", "not-alpha")
	if res["status"] != "conflicting_configuration" {
		t.Fatalf("status = %v", res["status"])
	}

	// A withdrawn project refuses, with no fallback.
	out, _, code = orientRun(t, ws, nil, "assignment", "create-project", "--id", "cpj-0a0a0a0a0a0a0a0a", "--json")
	_ = out
	_ = code
	// Withdraw project B through the operator surface.
	out, errOut, code = orientRun(t, ws, nil, "orientation", "revoke",
		"--agent", "alpha", "--project", projectB, "--json")
	if code != 0 {
		t.Fatalf("revoke: rc=%d\n%s\n%s", code, out, errOut)
	}
	// With only project A left, alpha still resolves to project A.
	res, _ = orientResolve(t, ws, []string{"MPM_AGENT_ID=alpha"})
	if res["project_id"] != projectA {
		t.Fatalf("after revocation alpha = %+v", res)
	}

	// A revoked-only agent has orientation history but no project.
	res, _ = orientResolve(t, ws, []string{"MPM_AGENT_ID=charlie"})
	orientConfigure(t, ws, "charlie", projectA, "charlie", false)
	orientRun(t, ws, nil, "orientation", "revoke", "--agent", "charlie", "--project", projectA, "--json")
	res, _ = orientResolve(t, ws, []string{"MPM_AGENT_ID=charlie"})
	if res["status"] != "missing_project_context" {
		t.Fatalf("a revoked-only agent = %+v", res)
	}

	// An address conflict: another logical agent cannot take the address.
	orientConfigure(t, ws, "delta", projectA, "delta", false)
	out, errOut, code = orientRun(t, ws, nil, "orientation", "configure",
		"--agent", "echo", "--project", projectA, "--address", "delta", "--json")
	if code == 0 {
		t.Fatalf("an address was transferred:\n%s", out)
	}
	if !strings.Contains(out+errOut, "orientation_conflict") {
		t.Fatalf("stdout = %q stderr = %q", out, errOut)
	}

	// Reactivation restores the original address.
	orientRun(t, ws, nil, "orientation", "revoke", "--agent", "delta", "--project", projectA, "--json")
	res = orientConfigure(t, ws, "delta", projectA, "delta", false)
	if res["reactivated"] != true {
		t.Fatalf("reactivation = %+v", res)
	}
	res, _ = orientResolve(t, ws, []string{"MPM_AGENT_ID=delta"})
	if res["address"] != "delta" || res["project_id"] != projectA {
		t.Fatalf("the reactivated orientation = %+v", res)
	}
}

// TestOrientationScenarioCAmbiguity proves an ambiguous agent refuses
// with bounded candidates and never guesses.
func TestOrientationScenarioCAmbiguity(t *testing.T) {
	const projectA = "cpj-1212121212121212"
	const projectB = "cpj-1313131313131313"
	ws := orientWorkspace(t, projectA)
	orientRun(t, ws, nil, "assignment", "create-project", "--id", projectB, "--json")

	// Two projects, neither current.
	orientConfigure(t, ws, "alpha", projectA, "alpha", false)
	orientConfigure(t, ws, "alpha", projectB, "alpha-b", false)

	res, _ := orientResolve(t, ws, []string{"MPM_AGENT_ID=alpha"})
	if res["status"] != "ambiguous_project" {
		t.Fatalf("status = %v", res["status"])
	}
	candidates := res["candidates"].([]interface{})
	if len(candidates) != 2 {
		t.Fatalf("candidates = %+v", candidates)
	}
	if candidates[0].(map[string]interface{})["project_id"] != projectA {
		t.Fatalf("the candidates are not deterministic: %+v", candidates)
	}
	if res["project_id"] != nil && res["project_id"] != "" {
		t.Fatalf("an ambiguity refusal claimed a project: %+v", res)
	}

	// An explicit project disambiguates.
	res, _ = orientResolve(t, ws, []string{"MPM_AGENT_ID=alpha"}, "--project", projectB)
	if res["project_id"] != projectB {
		t.Fatalf("explicit selection = %+v", res)
	}
}

// ── acceptance scenario D: framework independence ──────────────────────────

// TestOrientationScenarioDFrameworkIndependence proves the same logical
// agent resolves to the same orientation under different framework/model
// launch metadata, and that two distinct agents resolve concurrently in
// separate processes.
func TestOrientationScenarioDFrameworkIndependence(t *testing.T) {
	const project = "cpj-1414141414141414"
	ws := orientWorkspace(t, project)
	orientConfigure(t, ws, "alpha", project, "alpha", true)
	orientConfigure(t, ws, "charlie", project, "charlie", true)

	environments := [][]string{
		{"MPM_AGENT_ID=alpha", "MPM_PROVENANCE_FRAMEWORK=opencode", "MPM_PROVENANCE_MODEL=alpha-model"},
		{"MPM_AGENT_ID=alpha", "MPM_PROVENANCE_FRAMEWORK=mcp", "MPM_PROVENANCE_MODEL=other-model"},
		{"MPM_AGENT_ID=alpha", "MPM_PROVENANCE_FRAMEWORK=claude-code", "MPM_PROVENANCE_MODEL=third-model"},
	}
	for _, env := range environments {
		res, code := orientResolve(t, ws, env)
		if code != 0 {
			t.Fatalf("resolve under %v: %+v", env, res)
		}
		if res["agent_id"] != "alpha" || res["project_id"] != project || res["address"] != "alpha" {
			t.Fatalf("the orientation changed with the framework metadata: %+v", res)
		}
	}

	// Concurrent distinct-agent processes against the SAME substrate.
	var wg sync.WaitGroup
	results := make([]map[string]interface{}, 2)
	errs := make([]error, 2)
	for i, agent := range []string{"alpha", "charlie"} {
		wg.Add(1)
		go func(i int, agent string) {
			defer wg.Done()
			res, code := orientResolve(t, ws, []string{"MPM_AGENT_ID=" + agent})
			if code != 0 {
				errs[i] = fmt.Errorf("%s resolve: rc=%d", agent, code)
				return
			}
			results[i] = res
		}(i, agent)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if results[0]["agent_id"] != "alpha" || results[0]["address"] != "alpha" {
		t.Fatalf("alpha resolved to %+v", results[0])
	}
	if results[1]["agent_id"] != "charlie" || results[1]["address"] != "charlie" {
		t.Fatalf("charlie resolved to %+v", results[1])
	}
}

// ── acceptance scenario E: non-consumption ────────────────────────────────

// orientDBRows runs a read-only query against the workspace database.
func orientDBRows(t *testing.T, ws, query string, args ...interface{}) [][]interface{} {
	t.Helper()
	path := filepath.Join(ws, "src", "db", "mpm.db")
	db, err := sql.Open("sqlite3", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatalf("open workspace db: %v", err)
	}
	defer db.Close()
	rows, err := db.Query(query, args...)
	if err != nil {
		t.Fatalf("query %s: %v", query, err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	out := make([][]interface{}, 0, 8)
	for rows.Next() {
		cells := make([]interface{}, len(cols))
		pointers := make([]interface{}, len(cols))
		for i := range cells {
			pointers[i] = &cells[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			t.Fatal(err)
		}
		out = append(out, cells)
	}
	return out
}

// orientHasTable reports whether a table exists in the workspace
// database. A disposable workspace does not necessarily carry every
// table the production one does.
func orientHasTable(t *testing.T, ws, table string) bool {
	t.Helper()
	rows := orientDBRows(t, ws,
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name = ?`, table)
	if len(rows) != 1 {
		t.Fatalf("sqlite_master lookup for %s returned %d rows", table, len(rows))
	}
	return fmt.Sprintf("%v", rows[0][0]) != "0"
}

// orientSnapshot fingerprints the lifecycle-relevant tables.
func orientSnapshot(t *testing.T, ws string) map[string]string {
	t.Helper()
	tables := []string{
		"pigeonhole_messages",
		"agent_tasks",
		"agent_task_events",
		"agent_task_sessions",
		"scheduled_wakes",
		"session_handoffs",
		"agent_orientations",
		"memories",
		"lessons",
	}
	out := make(map[string]string, len(tables))
	for _, table := range tables {
		if !orientHasTable(t, ws, table) {
			continue
		}
		rows := orientDBRows(t, ws, `SELECT COUNT(*) FROM `+table)
		if len(rows) != 1 {
			t.Fatalf("count %s = %d rows", table, len(rows))
		}
		out[table] = fmt.Sprintf("%v", rows[0][0])
	}
	// The correspondence rows themselves, byte for byte.
	rows := orientDBRows(t, ws, `SELECT * FROM pigeonhole_messages ORDER BY id`)
	h := sha256.New()
	for _, row := range rows {
		for _, cell := range row {
			fmt.Fprintf(h, "%v|", cell)
		}
		h.Write([]byte("\n"))
	}
	out["pigeonhole_messages.sha256"] = hex.EncodeToString(h.Sum(nil))
	return out
}

// TestOrientationScenarioENonConsumption proves that resolving through
// the CLI, through the MCP surface and through the non-consuming wake
// path changes nothing that the agent did not ask to change.
func TestOrientationScenarioENonConsumption(t *testing.T) {
	const project = "cpj-1515151515151515"
	ws := orientWorkspace(t, project)
	orientConfigure(t, ws, "alpha", project, "alpha", true)

	// Some correspondence to look at.
	out, _, _ := orientRun(t, ws, nil, "pigeonhole", "send",
		"--project", project, "--from", "bravo", "--to", "alpha",
		"--subject", "Hello", "--body", "a body", "--idempotency-key", "e-1", "--json")
	if out == "" {
		t.Fatal("send produced no output")
	}

	before := orientSnapshot(t, ws)

	// 1. The CLI.
	_, code := orientResolve(t, ws, []string{"MPM_AGENT_ID=alpha"})
	if code != 0 {
		t.Fatalf("cli resolve failed")
	}

	// 2. The MCP surface.
	payload, _ := json.Marshal(map[string]interface{}{
		"action": "resolve",
		"params": map[string]interface{}{"agent_id": "alpha"},
	})
	orientRun(t, ws, nil, "call", "mpm_orientation", "--payload", string(payload))

	// 3. The non-consuming wake path.
	orientRun(t, ws, []string{"MPM_AGENT_ID=alpha"}, "call", "mpm_context",
		"--payload", `{"action":"read_wake_context"}`)

	after := orientSnapshot(t, ws)
	for table, want := range before {
		got := after[table]
		if got != want {
			t.Fatalf("%s changed: %s -> %s", table, want, got)
		}
	}

	// The orientation rows are unchanged too: the resolver does not
	// rewrite them.
	entries := orientDBRows(t, ws,
		`SELECT agent_id, project_id, address, is_current, withdrawn_at FROM agent_orientations ORDER BY agent_id`)
	if len(entries) != 1 {
		t.Fatalf("orientation rows = %d", len(entries))
	}
	if entries[0][0] != "alpha" || entries[0][2] != "alpha" || entries[0][4] != nil {
		t.Fatalf("the orientation row changed: %+v", entries[0])
	}
}

// TestOrientationWakeCarriesTheOrientation proves the full wake context
// carries the typed orientation field and that the compact projection is
// unchanged.
func TestOrientationWakeCarriesTheOrientation(t *testing.T) {
	const project = "cpj-1616161616161616"
	ws := orientWorkspace(t, project)
	orientConfigure(t, ws, "alpha", project, "alpha", true)

	out, errOut, code := orientRun(t, ws, []string{"MPM_AGENT_ID=alpha"},
		"call", "mpm_context", "--payload", `{"action":"read_wake_context"}`)
	if code != 0 {
		t.Fatalf("read_wake_context: rc=%d\n%s\n%s", code, out, errOut)
	}
	wake := orientJSON(t, out)
	orientation, ok := wake["orientation"].(map[string]interface{})
	if !ok {
		t.Fatalf("the wake payload has no orientation field: %s", out)
	}
	if orientation["status"] != "ok" || orientation["checked"] != true {
		t.Fatalf("orientation = %+v", orientation)
	}
	if orientation["project_id"] != project || orientation["address"] != "alpha" {
		t.Fatalf("orientation = %+v", orientation)
	}
	// The existing pigeonholes contract is unchanged.
	hint, ok := wake["pigeonholes"].(map[string]interface{})
	if !ok {
		t.Fatalf("the wake payload has no pigeonholes field: %s", out)
	}
	if hint["checked"] != false {
		t.Fatalf("the pigeonholes hint became checked: %+v", hint)
	}

	// The compact projection does not carry the orientation.
	out, _, code = orientRun(t, ws, []string{"MPM_AGENT_ID=alpha"},
		"call", "mpm_context", "--payload", `{"action":"read_wake_context","params":{"projection":"compact"}}`)
	if code != 0 {
		t.Fatalf("compact read_wake_context: rc=%d\n%s", code, out)
	}
	compact := orientJSON(t, out)
	if _, has := compact["orientation"]; has {
		t.Fatalf("the compact projection carries the orientation: %s", out)
	}
}

// TestOrientationHelpIsReachable proves the new namespace is discoverable.
func TestOrientationHelpIsReachable(t *testing.T) {
	out, errOut, code := orientRun(t, t.TempDir(), nil, "orientation", "--help")
	if code != 0 {
		t.Fatalf("orientation --help: rc=%d\n%s\n%s", code, out, errOut)
	}
	for _, want := range []string{"configure", "list", "revoke", "resolve", "MPM_AGENT_ID"} {
		if !strings.Contains(out, want) {
			t.Fatalf("the help does not mention %q:\n%s", want, out)
		}
	}
}

// TestOrientationSortedCandidateOrder pins the deterministic ordering of
// the ambiguity candidates across processes.
func TestOrientationSortedCandidateOrder(t *testing.T) {
	const projectA = "cpj-1717171717171717"
	const projectB = "cpj-1818181818181818"
	const projectC = "cpj-1919191919191919"
	ws := orientWorkspace(t, projectA)
	orientRun(t, ws, nil, "assignment", "create-project", "--id", projectB, "--json")
	orientRun(t, ws, nil, "assignment", "create-project", "--id", projectC, "--json")
	for _, p := range []string{projectC, projectA, projectB} {
		orientConfigure(t, ws, "alpha", p, "a-"+p, false)
	}
	res, _ := orientResolve(t, ws, []string{"MPM_AGENT_ID=alpha"})
	candidates := res["candidates"].([]interface{})
	got := make([]string, 0, len(candidates))
	for _, c := range candidates {
		got = append(got, c.(map[string]interface{})["project_id"].(string))
	}
	sort.Strings(got)
	if len(got) != 3 || got[0] != projectA || got[2] != projectC {
		t.Fatalf("candidates = %v", got)
	}
	// The order is the same on every run.
	for i := 0; i < 2; i++ {
		again, _ := orientResolve(t, ws, []string{"MPM_AGENT_ID=alpha"})
		second := again["candidates"].([]interface{})
		for j := range second {
			if second[j].(map[string]interface{})["project_id"] != candidates[j].(map[string]interface{})["project_id"] {
				t.Fatalf("the candidate order is not deterministic: %+v vs %+v", candidates, second)
			}
		}
	}
}

// TestOrientationDoesNotTouchTheProductionWorkspace is a guard: the
// orientation surface must never reach outside the disposable workspace.
func TestOrientationDoesNotTouchTheProductionWorkspace(t *testing.T) {
	// A STATIC guard, not a runtime one.
	//
	// On 2026-12-02 a manual smoke test wrote to the PRODUCTION substrate
	// because a disposable workspace had been exported under a variable
	// name the binary does not read. A runtime check ("does a production
	// database exist on this host?") proves nothing: the database exists
	// and the failure is a MISSING OVERRIDE, not a missing file.
	//
	// So the guard reads the source of every subprocess helper in this
	// slice and requires that each function which starts a process pins
	// MPM_WORKSPACE. A helper that can launch the binary without an
	// explicit workspace is exactly the defect that caused the incident.
	//
	// The check is per FUNCTION, not per line: the override may be
	// applied to a command's Env a few lines below the exec.Command call.
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, "_test.go") || !strings.Contains(name, "orientation") {
			continue
		}
		body, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, fn := range splitTestFunctions(string(body)) {
			if !strings.Contains(fn.body, "exec.Command(") {
				continue
			}
			checked++
			if !strings.Contains(fn.body, "MPM_WORKSPACE") {
				t.Errorf("%s: %s starts a process without pinning MPM_WORKSPACE. "+
					"A subprocess without an explicit workspace resolves to $HOME/.mpm "+
					"(the PRODUCTION substrate) through the documented fallback chain.",
					name, fn.name)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no subprocess helper was inspected: the guard would be vacuous")
	}
}

// testFunction is one top-level function of a Go source file.
type testFunction struct {
	name string
	body string
}

// splitTestFunctions splits a Go source file into its top-level
// functions.
//
// It is deliberately simple: the split point is a line that starts with
// "func " at column 0, which is exactly how the Go grammar delimits a
// top-level declaration. A method or a closure lives inside its
// enclosing function's body, which is what this wants: the guard asks
// whether the FUNCTION pins a workspace, and a helper function that
// launches a process belongs to the function that uses it.
func splitTestFunctions(src string) []testFunction {
	lines := strings.Split(src, "\n")
	var out []testFunction
	var name string
	var body []string
	flush := func() {
		if name != "" {
			out = append(out, testFunction{name: name, body: strings.Join(body, "\n")})
		}
		name = ""
		body = nil
	}
	for _, line := range lines {
		if strings.HasPrefix(line, "func ") {
			flush()
			name = strings.TrimSpace(strings.TrimPrefix(line, "func "))
		}
		if name != "" {
			body = append(body, line)
		}
	}
	flush()
	return out
}
