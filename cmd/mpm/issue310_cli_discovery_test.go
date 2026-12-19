// issue310_cli_discovery_test.go — acceptance coverage for issue #310.
//
// The observed friction: an agent with a fresh session and no source
// checkout needed four discovery calls (CLI help, SPEC search, internal
// source search, registry/test inspection) before it could construct a
// valid `mpm_handoff` write. The fixes exercised here are:
//
//   - `mpm call <tool> --help` (and -h) renders the named tool's
//     action-specific discovery page, not the generic `mpm call` page;
//   - `mpm help <tool>`, `mpm call <tool> --help` and
//     `mpm call mpm_help show` all read the same registered schema;
//   - discovery is inert (no database, no handoff write, no wake read);
//   - the example printed by discovery is a valid payload that writes a
//     handoff whose continuation fields round-trip;
//   - malformed payloads still fail with a structured error and do not
//     persist a handoff.
//
// Every subprocess runs from a temp CWD outside the source checkout and
// an isolated testenv workspace. This is also the fresh-session trace:
// one discovery call (`mpm call mpm_handoff --help`) is sufficient to
// discover the contract and write using the printed example, compared
// with the four-call source/docs sequence in the issue.

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/flowbyte-com/mpm/internal/testenv"
)

type issue310Result struct {
	stdout string
	stderr string
	code   int
}

func issue310Run(t *testing.T, bin, cwd string, args ...string) issue310Result {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = cwd
	cmd.Env = testenv.WithExtra(t, "MPM_SCHEDULER_DISABLED=1", "MPM_LOG=error")
	var so, se bytes.Buffer
	cmd.Stdout = &so
	cmd.Stderr = &se
	err := cmd.Run()
	code := 0
	if exitErr, ok := err.(*exec.ExitError); ok {
		code = exitErr.ExitCode()
	} else if err != nil {
		t.Fatalf("run %v: %v\nstdout=%s\nstderr=%s", args, err, so.String(), se.String())
	}
	return issue310Result{stdout: so.String(), stderr: se.String(), code: code}
}

func issue310DecodeJSON(t *testing.T, label, stdout string) map[string]interface{} {
	t.Helper()
	var env map[string]interface{}
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &env); err != nil {
		t.Fatalf("%s: stdout is not a JSON envelope: %v\n%s", label, err, stdout)
	}
	return env
}

// issue310ExtractExample finds the printed CLI example for an action in
// the discovery page and returns its JSON payload.
func issue310ExtractExample(t *testing.T, out, tool, action string) string {
	t.Helper()
	prefix := "mpm call " + tool + " --payload "
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, prefix) {
			continue
		}
		quoted := strings.TrimPrefix(trimmed, prefix)
		if quoted == "'<json>'" || len(quoted) < 2 || quoted[0] != '\'' || quoted[len(quoted)-1] != '\'' {
			continue
		}
		payload := strings.ReplaceAll(quoted[1:len(quoted)-1], `'\''`, `'`)
		var env map[string]interface{}
		if err := json.Unmarshal([]byte(payload), &env); err != nil {
			continue
		}
		if env["action"] == action {
			return payload
		}
	}
	t.Fatalf("no printed example for %s action %q in discovery output:\n%s", tool, action, out)
	return ""
}

func TestIssue310_CallToToolHelpWorksOutsideCheckoutAndIsInert(t *testing.T) {
	bin := mpmCmd(t)
	cwd := t.TempDir()

	forms := []struct {
		name string
		args []string
	}{
		{"call --help", []string{"call", "mpm_handoff", "--help"}},
		{"call -h", []string{"call", "mpm_handoff", "-h"}},
		{"help tool", []string{"help", "mpm_handoff"}},
	}
	for _, form := range forms {
		t.Run(form.name, func(t *testing.T) {
			r := issue310Run(t, bin, cwd, form.args...)
			if r.code != 0 {
				t.Fatalf("discovery exited %d\nstdout=%s\nstderr=%s", r.code, r.stdout, r.stderr)
			}
			combined := r.stdout + r.stderr
			for _, want := range []string{
				"write [state-changing]",
				"read [read-only by default; state-changing with mark_read=true]",
				"list [read-only]",
				"shred [state-changing]",
				"summary",
				"session_id",
				"commitments",
				"open_questions",
				"clean|crashed|interrupted|force_end",
				"Required in params: summary",
				`"action":"write"`,
				"Discovery is read-only",
			} {
				if !strings.Contains(combined, want) {
					t.Errorf("discovery output missing %q", want)
				}
			}
			for _, forbidden := range []string{"registry_list.go", "handlers.go", "cmd/mpm", "internal/core"} {
				if strings.Contains(combined, forbidden) {
					t.Errorf("discovery output exposes implementation path %q; a source checkout must not be needed", forbidden)
				}
			}
		})
	}

	// JSON discovery must report the same registered schema, including
	// examples and effect annotations added for issue #310.
	t.Run("mpm_help show", func(t *testing.T) {
		r := issue310Run(t, bin, cwd, "call", "mpm_help", "--payload",
			`{"action":"show","params":{"tool":"mpm_handoff"}}`)
		if r.code != 0 {
			t.Fatalf("mpm_help show exited %d\nstdout=%s\nstderr=%s", r.code, r.stdout, r.stderr)
		}
		env := issue310DecodeJSON(t, "mpm_help show", r.stdout)
		schema, ok := env["input_schema"].(map[string]interface{})
		if !ok {
			t.Fatalf("input_schema missing: %v", env)
		}
		branches, ok := schema["oneOf"].([]interface{})
		if !ok || len(branches) != 4 {
			t.Fatalf("schema oneOf has %v branches, want 4", schema["oneOf"])
		}
		for _, raw := range branches {
			b, _ := raw.(map[string]interface{})
			if b["x-mpm-effect"] == nil || b["description"] == nil || b["examples"] == nil {
				t.Errorf("action branch missing discovery metadata: %v", b)
			}
		}
	})

	// Discovery must not create the database, a handoff, or any workspace
	// state. If it had consumed wake state it would also have opened DB.
	if _, err := os.Stat(testenv.DBPath(t)); !os.IsNotExist(err) {
		t.Fatalf("discovery created the database at %s (os.Stat err=%v)", testenv.DBPath(t), err)
	}
	if entries, err := os.ReadDir(testenv.Workspace(t)); err == nil && len(entries) != 0 {
		t.Errorf("discovery created workspace entries: %v", entries)
	}
}

func TestIssue310_FreshSessionDiscoveryThenRealHandoffWriteAndInvalidInput(t *testing.T) {
	bin := mpmCmd(t)
	cwd := t.TempDir()

	// One discovery call is all a fresh session needs to construct the
	// write payload: take the printed example verbatim.
	help := issue310Run(t, bin, cwd, "call", "mpm_handoff", "--help")
	if help.code != 0 {
		t.Fatalf("discovery exited %d\nstdout=%s\nstderr=%s", help.code, help.stdout, help.stderr)
	}
	writePayload := issue310ExtractExample(t, help.stdout, "mpm_handoff", "write")
	var writeObj map[string]interface{}
	if err := json.Unmarshal([]byte(writePayload), &writeObj); err != nil {
		t.Fatalf("extracted write example is not JSON: %v\n%s", err, writePayload)
	}
	params, _ := writeObj["params"].(map[string]interface{})
	if params == nil {
		t.Fatalf("write example has no params: %s", writePayload)
	}
	for _, field := range []string{"summary", "session_id", "state", "commitments", "open_questions"} {
		if _, ok := params[field]; !ok {
			t.Errorf("write example missing %q: %s", field, writePayload)
		}
	}

	// Execute the advertised example against the isolated workspace.
	write := issue310Run(t, bin, cwd, "call", "mpm_handoff", "--payload", writePayload)
	if write.code != 0 {
		t.Fatalf("write using advertised example exited %d\nstdout=%s\nstderr=%s",
			write.code, write.stdout, write.stderr)
	}
	writeEnv := issue310DecodeJSON(t, "handoff write", write.stdout)
	if writeEnv["success"] != true {
		t.Fatalf("handoff write did not succeed: %s", write.stdout)
	}
	if id, _ := writeEnv["handoff_id"].(string); id == "" {
		t.Fatalf("handoff write returned no handoff_id: %s", write.stdout)
	}

	// Read it back through list and verify the example's continuation
	// fields persisted with the documented semantics.
	list := issue310Run(t, bin, cwd, "call", "mpm_handoff", "--payload",
		`{"action":"list","params":{"limit":10}}`)
	if list.code != 0 {
		t.Fatalf("handoff list exited %d\nstdout=%s\nstderr=%s", list.code, list.stdout, list.stderr)
	}
	listEnv := issue310DecodeJSON(t, "handoff list", list.stdout)
	results, _ := listEnv["results"].([]interface{})
	if len(results) != 1 {
		t.Fatalf("handoff list results = %v, want 1", listEnv["results"])
	}
	handoff, _ := results[0].(map[string]interface{})
	if handoff["summary"] != params["summary"] {
		t.Errorf("persisted summary = %v, want %v", handoff["summary"], params["summary"])
	}
	if handoff["session_id"] != params["session_id"] {
		t.Errorf("persisted session_id = %v, want %v", handoff["session_id"], params["session_id"])
	}
	if handoff["ended_state"] != params["state"] {
		t.Errorf("persisted ended_state = %v, want %v", handoff["ended_state"], params["state"])
	}
	for _, field := range []string{"commitments", "open_questions"} {
		want, _ := params[field].([]interface{})
		got, _ := handoff[field].([]interface{})
		if len(got) != len(want) {
			t.Errorf("persisted %s = %v, want %v", field, got, want)
			continue
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("persisted %s[%d] = %v, want %v", field, i, got[i], want[i])
			}
		}
	}

	// Discovery on a seeded workspace must still leave every row/byte
	// intact — in particular the handoff's read state and wake state.
	before := digestDB(t, testenv.DBPath(t))
	for _, args := range [][]string{
		{"call", "mpm_handoff", "--help"},
		{"help", "mpm_handoff"},
		{"call", "mpm_help", "--payload", `{"action":"show","params":{"tool":"mpm_handoff"}}`},
	} {
		r := issue310Run(t, bin, cwd, args...)
		if r.code != 0 {
			t.Errorf("discovery %v exited %d\nstdout=%s\nstderr=%s", args, r.code, r.stdout, r.stderr)
		}
	}
	if after := digestDB(t, testenv.DBPath(t)); after != before {
		t.Errorf("discovery mutated the seeded database: before=%s after=%s", before, after)
	}

	// Invalid input must fail loudly and must not write another handoff.
	invalid := []struct {
		name    string
		payload string
		wantErr string
	}{
		{"missing summary", `{"action":"write","params":{}}`, "summary is required"},
		{"invalid state", `{"action":"write","params":{"summary":"x","state":"bogus"}}`, "force_end"},
		{"scalar commitments", `{"action":"write","params":{"summary":"x","commitments":"not-an-array"}}`, "commitments"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			r := issue310Run(t, bin, cwd, "call", "mpm_handoff", "--payload", tc.payload)
			if r.code == 0 {
				t.Fatalf("invalid payload exited 0\nstdout=%s", r.stdout)
			}
			env := issue310DecodeJSON(t, "invalid "+tc.name, r.stdout)
			if env["success"] != false {
				t.Errorf("invalid payload success = %v, want false", env["success"])
			}
			msg, _ := env["error"].(string)
			if !strings.Contains(msg, tc.wantErr) {
				t.Errorf("error = %q, want it to mention %q", msg, tc.wantErr)
			}
		})
	}
	afterInvalid := issue310Run(t, bin, cwd, "call", "mpm_handoff", "--payload",
		`{"action":"list","params":{"limit":10}}`)
	if afterInvalid.code != 0 {
		t.Fatalf("post-invalid list exited %d\nstdout=%s\nstderr=%s", afterInvalid.code, afterInvalid.stdout, afterInvalid.stderr)
	}
	afterEnv := issue310DecodeJSON(t, "post-invalid list", afterInvalid.stdout)
	if got, _ := afterEnv["count"].(float64); int(got) != 1 {
		t.Errorf("post-invalid handoff count = %v, want 1", afterEnv["count"])
	}
}

// TestIssue310_HelpMpmHelpMatchesCallHelp pins F9: `mpm help mpm_help`
// is equivalent to `mpm call mpm_help --help` and remains inert.
func TestIssue310_HelpMpmHelpMatchesCallHelp(t *testing.T) {
	bin := mpmCmd(t)
	cwd := t.TempDir()

	help := issue310Run(t, bin, cwd, "help", "mpm_help")
	if help.code != 0 {
		t.Fatalf("mpm help mpm_help exited %d\nstdout=%s\nstderr=%s", help.code, help.stdout, help.stderr)
	}
	call := issue310Run(t, bin, cwd, "call", "mpm_help", "--help")
	if call.code != 0 {
		t.Fatalf("mpm call mpm_help --help exited %d\nstdout=%s\nstderr=%s", call.code, call.stdout, call.stderr)
	}
	if help.stdout != call.stdout || help.stderr != call.stderr {
		t.Errorf("mpm help mpm_help output differs from mpm call mpm_help --help\nhelp stdout:\n%s\ncall stdout:\n%s\nhelp stderr:%s\ncall stderr:%s",
			help.stdout, call.stdout, help.stderr, call.stderr)
	}
	for _, want := range []string{"mpm call mpm_help — capability discovery", `"action":"list"`, `"action":"show"`, "Discovery is read-only"} {
		if !strings.Contains(help.stdout, want) {
			t.Errorf("mpm help mpm_help missing %q\n%s", want, help.stdout)
		}
	}
	if _, err := os.Stat(testenv.DBPath(t)); !os.IsNotExist(err) {
		t.Fatalf("mpm help mpm_help created the database at %s (os.Stat err=%v)", testenv.DBPath(t), err)
	}
	if entries, err := os.ReadDir(testenv.Workspace(t)); err == nil && len(entries) != 0 {
		t.Errorf("mpm help mpm_help created workspace entries: %v", entries)
	}
}

// TestIssue310_EvidenceAndTheoriesDiscoveryActionableAndInert pins F3:
// required-only branches (mpm_evidence) and nested params.oneOf
// (mpm_theories) render actionable discovery output without opening a DB.
func TestIssue310_EvidenceAndTheoriesDiscoveryActionableAndInert(t *testing.T) {
	bin := mpmCmd(t)
	cwd := t.TempDir()

	cases := []struct {
		name string
		args []string
		want []string
	}{
		{
			name: "evidence help",
			args: []string{"help", "mpm_evidence"},
			want: []string{
				"Required in params: artifact_id, type, source_group, created_by",
				"Required in params: artifact_id, artifact_type",
				"source_group",
				"enum=memory|theory|decision|lesson|work",
				"reference_url",
			},
		},
		{
			name: "evidence call help",
			args: []string{"call", "mpm_evidence", "--help"},
			want: []string{
				"Required in params: artifact_id, type, source_group, created_by",
				"Required in params: artifact_id, artifact_type",
			},
		},
		{
			name: "theories help",
			args: []string{"help", "mpm_theories"},
			want: []string{
				"oneOf[1]:",
				"required: hypothesis",
				"oneOf[2]:",
				"required: conclusion",
				"winner_id",
				"At least one outcome is required",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := issue310Run(t, bin, cwd, tc.args...)
			if r.code != 0 {
				t.Fatalf("discovery exited %d\nstdout=%s\nstderr=%s", r.code, r.stdout, r.stderr)
			}
			for _, want := range tc.want {
				if !strings.Contains(r.stdout, want) {
					t.Errorf("discovery output missing %q\n%s", want, r.stdout)
				}
			}
			if strings.Contains(r.stdout, "(no action-specific params declared)") && tc.name == "evidence help" {
				t.Errorf("mpm_evidence discovery falsely claims no action-specific params\n%s", r.stdout)
			}
		})
	}
	if _, err := os.Stat(testenv.DBPath(t)); !os.IsNotExist(err) {
		t.Fatalf("discovery created the database at %s (os.Stat err=%v)", testenv.DBPath(t), err)
	}
	if entries, err := os.ReadDir(testenv.Workspace(t)); err == nil && len(entries) != 0 {
		t.Errorf("discovery created workspace entries: %v", entries)
	}
}
