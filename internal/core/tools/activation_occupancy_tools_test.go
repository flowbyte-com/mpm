package tools

import (
	"strings"
	"testing"
)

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
