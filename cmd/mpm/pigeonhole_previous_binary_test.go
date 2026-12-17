package main

// pigeonhole_previous_binary_test.go — actual baseline-to-head regression
// for the Pigeonholes 004 S1 check cursor upgrade.
//
// The previous binary is not built by this suite (as with the orientation
// previous-binary compatibility test). Set MPM_PREVIOUS_BINARY to the path
// of the baseline binary to run it; the test skips otherwise.
//
// Measured on disposable workspaces only: the baseline binary issues a
// legacy untagged ascending cursor; the freshly built current binary must
// refuse it fail-closed with restart guidance, while a fresh check with
// versioned cursors reaches every message.

import (
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/flowbyte-com/mpm/internal/testenv"
)

func previousPigeonholeRun(t *testing.T, bin, ws string, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = testenv.WithExtra(t, "MPM_WORKSPACE="+ws, "MPM_SCHEDULER_DISABLED=1", "MPM_SHARED_DB=")
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			t.Fatalf("run %v: %v", args, err)
		}
	}
	return stdout.String(), stderr.String(), code
}

// TestPigeonholePreviousBinaryCursorUpgrade measures the actual
// baseline-to-head cursor contract when MPM_PREVIOUS_BINARY is set.
func TestPigeonholePreviousBinaryCursorUpgrade(t *testing.T) {
	prev := os.Getenv("MPM_PREVIOUS_BINARY")
	if prev == "" {
		t.Skip("MPM_PREVIOUS_BINARY is not set: the baseline-to-head cursor measurement is run explicitly")
	}
	if _, err := os.Stat(prev); err != nil {
		t.Fatalf("MPM_PREVIOUS_BINARY %q is not usable: %v", prev, err)
	}
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}

	const project = "cpj-aaaaaaaaaaaaaaab"
	ws := t.TempDir()
	if out, errOut, code := previousPigeonholeRun(t, prev, ws,
		"assignment", "create-project", "--id", project, "--json"); code != 0 {
		t.Fatalf("baseline create-project: rc=%d %s %s", code, out, errOut)
	}
	sent := map[string]bool{}
	for i := 1; i <= 25; i++ {
		out, errOut, code := previousPigeonholeRun(t, prev, ws, "pigeonhole", "send",
			"--project", project, "--from", "omega", "--to", "delta",
			"--subject", fmt.Sprintf("baseline %d", i), "--body", "body",
			"--idempotency-key", fmt.Sprintf("baseline-key-%02d", i), "--json")
		if code != 0 {
			t.Fatalf("baseline send %d: rc=%d %s %s", i, code, out, errOut)
		}
		doc := pigeonJSON(t, out)
		id, _ := doc["message_id"].(string)
		if id == "" || sent[id] {
			t.Fatalf("baseline send %d receipt = %+v", i, doc)
		}
		sent[id] = true
	}

	// The baseline binary is the old ascending check: it returns the oldest
	// page and issues an untagged second-part-msg-id cursor.
	out, errOut, code := previousPigeonholeRun(t, prev, ws, "pigeonhole", "check",
		"--project", project, "--address", "delta", "--limit", "10", "--json")
	if code != 0 {
		t.Fatalf("baseline check: rc=%d %s %s", code, out, errOut)
	}
	basePage := pigeonJSON(t, out)
	legacyCursor, _ := basePage["next_cursor"].(string)
	if basePage["truncated"] != true || legacyCursor == "" {
		t.Fatalf("baseline first page = %+v", basePage)
	}
	rawLegacy, err := base64.RawURLEncoding.DecodeString(legacyCursor)
	if err != nil {
		t.Fatalf("baseline cursor %q is not base64url: %v", legacyCursor, err)
	}
	if parts := strings.Split(string(rawLegacy), ":"); len(parts) != 2 ||
		!strings.HasPrefix(parts[1], "msg-") {
		t.Fatalf("baseline cursor payload %q is not the legacy untagged shape", rawLegacy)
	}

	// The current binary must refuse the baseline-issued cursor fail-closed
	// instead of silently dropping unseen rows.
	out, errOut, code = pigeonRun(t, ws, "pigeonhole", "check",
		"--project", project, "--address", "delta", "--limit", "10",
		"--cursor", legacyCursor, "--json")
	if code == 0 {
		t.Fatalf("head accepted legacy baseline cursor (silent-drop regression): %s %s", out, errOut)
	}
	refused := pigeonJSON(t, out)
	if refused["success"] != false || refused["reason"] != "pigeonhole_invalid" {
		t.Fatalf("head legacy cursor refusal = %+v", refused)
	}
	detail, _ := refused["error"].(string)
	if !strings.Contains(detail, "legacy unversioned check cursor") ||
		!strings.Contains(detail, "restart from a fresh check without a cursor") {
		t.Fatalf("head legacy cursor refusal lacks actionable guidance: %q", detail)
	}

	// Restarting fresh with head cursors reaches all 25 baseline messages.
	cursor := ""
	walked := map[string]bool{}
	for pages := 0; ; pages++ {
		if pages > 10 {
			t.Fatal("head versioned walk did not terminate")
		}
		args := []string{"pigeonhole", "check", "--project", project,
			"--address", "delta", "--limit", "10", "--json"}
		if cursor != "" {
			args = append(args, "--cursor", cursor)
		}
		out, errOut, code := pigeonRun(t, ws, args...)
		if code != 0 {
			t.Fatalf("head check: rc=%d %s %s", code, out, errOut)
		}
		page := pigeonJSON(t, out)
		for _, raw := range page["messages"].([]interface{}) {
			id := raw.(map[string]interface{})["id"].(string)
			if walked[id] {
				t.Fatalf("duplicate %s in head fresh walk", id)
			}
			walked[id] = true
		}
		if page["truncated"] != true {
			if page["next_cursor"] != "" {
				t.Fatalf("final page carried cursor: %+v", page)
			}
			break
		}
		cursor, _ = page["next_cursor"].(string)
		if len(cursor) == 0 || len(cursor) > 128 {
			t.Fatalf("head cursor length=%d, want 1..128", len(cursor))
		}
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || !strings.HasPrefix(string(raw), "check:v2:") {
			t.Fatalf("head cursor %q is not versioned check:v2", cursor)
		}
	}
	if len(walked) != len(sent) {
		t.Fatalf("head fresh walk saw %d rows, want %d", len(walked), len(sent))
	}
	for id := range sent {
		if !walked[id] {
			t.Fatalf("head fresh walk omitted %s", id)
		}
	}
}
