package tools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeFakeOpenCodeScript installs a controlled subprocess for the real
// runtime observation path. It is a shell script, not a Go mock: the tool
// handler still constructs the real inspector and reads its session.list
// response through the production subprocess boundary.
func writeFakeOpenCodeScript(t *testing.T, body string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fake-opencode")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

// jsonParams reproduces the exact decoding that happens on the CLI and MCP
// JSON boundaries: integral JSON numbers arrive as float64.
func jsonParams(t *testing.T, p map[string]interface{}) map[string]interface{} {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]interface{}
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestActivationOccupancyToolActions(t *testing.T) {
	dm, _ := activationFixture(t)
	// A failing runtime observation is the fail-closed path: reconciliation
	// must return occupancy_unknown and leave the occupancy untouched.
	t.Setenv("MPM_OPENCODE_BIN", writeFakeOpenCodeScript(t, "echo 'runtime unavailable' >&2; exit 1\n"))
	register := map[string]interface{}{
		"project_id": activationToolProject, "target": "charlie",
		"owner": "runtime", "native_session_id": "native-1",
		"idempotency_key": "occ-tool-key-1",
	}
	first := activationCall(t, dm, "occupancy_register", register)
	if first["success"] != true || first["state"] != "occupied" || first["address"] != "charlie" {
		t.Fatalf("register = %+v", first)
	}
	receipt, _ := first["receipt"].(string)
	if !strings.HasPrefix(receipt, "occ-") {
		t.Fatalf("receipt = %q", receipt)
	}
	epoch, _ := first["epoch"].(int64)

	retry := activationCall(t, dm, "occupancy_register", register)
	if retry["duplicate"] != true || retry["receipt"] != receipt {
		t.Fatalf("retry = %+v", retry)
	}

	status := activationCall(t, dm, "occupancy_status", map[string]interface{}{
		"project_id": activationToolProject, "receipt": receipt,
	})
	if status["success"] != true || status["state"] != "occupied" {
		t.Fatalf("status = %+v", status)
	}
	if _, leaked := status["body"]; leaked {
		t.Fatal("occupancy status leaked a body")
	}

	// An unreachable runtime is a hard barrier: reconciliation is a typed
	// refusal, never a release. Automatic activation stays disabled.
	reconcile := activationCall(t, dm, "occupancy_reconcile", map[string]interface{}{
		"project_id": activationToolProject, "receipt": receipt, "reason": "crash",
	})
	if reconcile["success"] != false || reconcile["status"] != "occupancy_unknown" {
		t.Fatalf("reconcile = %+v", reconcile)
	}

	wrongOwner := activationCall(t, dm, "occupancy_release", map[string]interface{}{
		"project_id": activationToolProject, "receipt": receipt,
		"owner": "someone-else", "native_session_id": "native-1",
		"epoch": epoch, "reason": "x",
	})
	if wrongOwner["success"] != false || wrongOwner["status"] != "occupancy_not_owner" {
		t.Fatalf("wrong owner release = %+v", wrongOwner)
	}

	release := activationCall(t, dm, "occupancy_release", map[string]interface{}{
		"project_id": activationToolProject, "receipt": receipt,
		"owner": "runtime", "native_session_id": "native-1",
		"epoch": epoch, "reason": "clean exit",
	})
	if release["success"] != true || release["state"] != "released" {
		t.Fatalf("release = %+v", release)
	}
	after := activationCall(t, dm, "occupancy_status", map[string]interface{}{
		"project_id": activationToolProject, "receipt": receipt,
	})
	if after["state"] != "released" {
		t.Fatalf("post-release status = %+v", after)
	}

	badProject := activationCall(t, dm, "occupancy_register", map[string]interface{}{
		"project_id": "/home/v/projects/mpm", "target": "charlie",
		"owner": "runtime", "native_session_id": "native-2",
		"idempotency_key": "occ-tool-bad",
	})
	if badProject["success"] != false || badProject["status"] != "invalid_input" {
		t.Fatalf("path as project = %+v", badProject)
	}
}

// TestActivationOccupancyToolReconcileRuntimeEvidence crosses the real tool
// boundary into the controlled runtime subprocess. The active/malformed/
// ended transitions prove the production probe is wired and that only
// authoritative evidence releases stale occupancy.
func TestActivationOccupancyToolReconcileRuntimeEvidence(t *testing.T) {
	dm, _ := activationFixture(t)
	response := filepath.Join(t.TempDir(), "session-get.json")
	bin := writeFakeOpenCodeScript(t,
		`case "$*" in *"session.get"*) cat "`+response+`"; exit 0;; esac; exit 2`+"\n")
	t.Setenv("MPM_OPENCODE_BIN", bin)

	first := activationCall(t, dm, "occupancy_register", jsonParams(t, map[string]interface{}{
		"project_id": activationToolProject, "target": "charlie",
		"owner": "runtime", "native_session_id": "ses_tool_probe",
		"idempotency_key": "occ-tool-probe-1",
	}))
	if first["success"] != true {
		t.Fatalf("register = %+v", first)
	}
	receipt, _ := first["receipt"].(string)
	reconcile := func() map[string]interface{} {
		return activationCall(t, dm, "occupancy_reconcile", map[string]interface{}{
			"project_id": activationToolProject, "receipt": receipt, "reason": "crash",
		})
	}
	status := func() string {
		out := activationCall(t, dm, "occupancy_status", map[string]interface{}{
			"project_id": activationToolProject, "receipt": receipt,
		})
		s, _ := out["state"].(string)
		return s
	}
	writeResponse := func(body string) {
		if err := os.WriteFile(response, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// An open busy epoch with a persisted historical terminal outcome ->
	// active blocker, never ended.
	writeResponse(`{"data":{"id":"ses_tool_probe","outcome":"succeeded","time":{"created":100,"updated":200,"busy":150,"idle":120}}}`)
	if out := reconcile(); out["success"] != false || out["status"] != "occupancy_active" {
		t.Fatalf("active reconcile = %+v", out)
	}
	if got := status(); got != "occupied" {
		t.Fatalf("active reconcile changed state: %q", got)
	}

	// Missing metadata is NOT absence evidence -> hard unknown barrier.
	writeResponse(`{}`)
	if out := reconcile(); out["success"] != false || out["status"] != "occupancy_unknown" {
		t.Fatalf("missing-data reconcile = %+v", out)
	}
	if got := status(); got != "occupied" {
		t.Fatalf("missing-data reconcile changed state: %q", got)
	}

	// Closed idle transition plus terminal outcome is verified ended
	// evidence -> stale release.
	writeResponse(`{"data":{"id":"ses_tool_probe","outcome":"succeeded","time":{"created":100,"updated":200,"busy":120,"idle":150}}}`)
	if out := reconcile(); out["success"] != true || out["state"] != "stale_released" || out["duplicate"] != false {
		t.Fatalf("ended reconcile = %+v", out)
	}
	if out := reconcile(); out["success"] != true || out["duplicate"] != true {
		t.Fatalf("repeat ended reconcile = %+v", out)
	}
	if got := status(); got != "stale_released" {
		t.Fatalf("post-release state = %q", got)
	}
}

// TestActivationOccupancyJSONBoundaryRelease is the regression for Charlie's
// blocking finding: a bare .(int64) assertion made every legitimate JSON
// caller's release return invalid_input, so the owner and fencing refusals
// were vacuous. These params cross a real JSON marshal/unmarshal boundary.
func TestActivationOccupancyJSONBoundaryRelease(t *testing.T) {
	dm, _ := activationFixture(t)
	first := activationCall(t, dm, "occupancy_register", jsonParams(t, map[string]interface{}{
		"project_id": activationToolProject, "target": "charlie",
		"owner": "runtime", "native_session_id": "native-1",
		"idempotency_key": "occ-json-key-1",
	}))
	if first["success"] != true {
		t.Fatalf("register = %+v", first)
	}
	receipt, _ := first["receipt"].(string)
	epoch, _ := first["epoch"].(int64)

	releaseWith := func(owner string, epochValue interface{}) map[string]interface{} {
		return activationCall(t, dm, "occupancy_release", jsonParams(t, map[string]interface{}{
			"project_id": activationToolProject, "receipt": receipt,
			"owner": owner, "native_session_id": "native-1",
			"epoch": epochValue, "reason": "boundary check",
		}))
	}

	// JSON integral numbers must reach the real typed safety refusals.
	wrongOwner := releaseWith("someone-else", float64(epoch))
	if wrongOwner["success"] != false || wrongOwner["status"] != "occupancy_not_owner" {
		t.Fatalf("JSON wrong-owner = %+v", wrongOwner)
	}
	fenced := releaseWith("runtime", float64(epoch+1))
	if fenced["success"] != false || fenced["status"] != "occupancy_fenced" {
		t.Fatalf("JSON fenced epoch = %+v", fenced)
	}
	nonIntegral := releaseWith("runtime", float64(epoch)+0.5)
	if nonIntegral["success"] != false || nonIntegral["status"] != "invalid_input" {
		t.Fatalf("JSON non-integral epoch = %+v", nonIntegral)
	}
	stringEpoch := releaseWith("runtime", "1")
	if stringEpoch["success"] != false || stringEpoch["status"] != "invalid_input" {
		t.Fatalf("JSON string epoch = %+v", stringEpoch)
	}

	// The exact owner with a JSON-decoded integral epoch releases normally.
	ok := releaseWith("runtime", float64(epoch))
	if ok["success"] != true || ok["state"] != "released" {
		t.Fatalf("JSON valid release = %+v", ok)
	}
}
