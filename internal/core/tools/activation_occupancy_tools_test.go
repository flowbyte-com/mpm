package tools

import (
	"encoding/json"
	"strings"
	"testing"
)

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

	// No runtime evidence probe is wired at this slice: reconciliation is a
	// typed refusal, never a release. Automatic activation stays disabled.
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
