package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestActivationCLIArmStatusDisarm(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := orientWorkspace(t, "cpj-5656565656565656")
	cfgPath := filepath.Join(t.TempDir(), "activation-launch.json")
	body := `{
  "targets": {
    "charlie": {
      "workspace": "` + ws + `",
      "agent": "build",
      "timeout_seconds": 30,
      "approved_choices": [
        {"model":"test/model","variant":"default","default":true},
        {"model":"test/model","variant":"max"}
      ]
    }
  }
}`
	if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	// --max-launches is mandatory: arming cannot silently omit the lifetime
	// budget or enable activation on a bad invocation.
	out, errOut, code := orientRun(t, ws, nil, "activation", "arm", "--config", cfgPath, "--json")
	if code == 0 || (!strings.Contains(out+errOut, "--max-launches") && !strings.Contains(out+errOut, "max-launches")) {
		t.Fatalf("arm without budget: rc=%d out=%s err=%s", code, out, errOut)
	}
	out, errOut, code = orientRun(t, ws, nil, "activation", "arm", "--config", cfgPath, "--max-launches", "0", "--json")
	if code == 0 {
		t.Fatalf("arm with zero budget succeeded: %s %s", out, errOut)
	}

	armOut, armErr, code := orientRun(t, ws, nil,
		"activation", "arm", "--config", cfgPath, "--max-launches", "2",
		"--max-inflight", "3", "--min-interval-seconds", "5", "--max-queue", "7", "--json")
	if code != 0 {
		t.Fatalf("arm: rc=%d out=%s err=%s", code, armOut, armErr)
	}
	arm := orientJSON(t, armOut)
	if arm["success"] != true || arm["command"] != "arm" || arm["enabled"] != true ||
		arm["config_matches_armed_policy"] != true || arm["policy_valid"] != true ||
		arm["max_total_launches"] != float64(2) || arm["max_inflight"] != float64(3) ||
		arm["min_interval_seconds"] != float64(5) || arm["max_queue"] != float64(7) {
		t.Fatalf("arm JSON = %+v", arm)
	}
	choices, ok := arm["approved_choices"].(map[string]interface{})
	if !ok || choices["charlie"] == nil {
		t.Fatalf("arm approved choices = %+v", arm["approved_choices"])
	}
	budget, _ := arm["budget"].(map[string]interface{})
	if budget["max_total_launches"] != float64(2) || budget["remaining"] != float64(2) ||
		budget["requests_admitted"] != float64(0) || budget["exhausted"] != false {
		t.Fatalf("arm budget = %+v", budget)
	}
	if strings.Contains(armOut, ws) {
		t.Fatalf("arm status leaked operator workspace path: %s", armOut)
	}

	statusOut, statusErr, code := orientRun(t, ws, nil, "activation", "status", "--config", cfgPath, "--json")
	if code != 0 {
		t.Fatalf("status: rc=%d out=%s err=%s", code, statusOut, statusErr)
	}
	status := orientJSON(t, statusOut)
	if status["success"] != true || status["command"] != "status" || status["enabled"] != true ||
		status["config_matches_armed_policy"] != true || status["max_total_launches"] != float64(2) {
		t.Fatalf("status JSON = %+v", status)
	}
	if choices, _ := status["approved_choices"].(map[string]interface{}); choices["charlie"] == nil {
		t.Fatalf("status approved choices = %+v", status["approved_choices"])
	}

	// Editing the config without re-arming is visible as a policy mismatch.
	if err := os.WriteFile(cfgPath, []byte(strings.Replace(body, "test/model", "changed/model", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	statusOut, statusErr, code = orientRun(t, ws, nil, "activation", "status", "--config", cfgPath, "--json")
	if code != 0 {
		t.Fatalf("mismatch status: rc=%d out=%s err=%s", code, statusOut, statusErr)
	}
	if status := orientJSON(t, statusOut); status["config_matches_armed_policy"] != false {
		t.Fatalf("status failed to report config mismatch: %+v", status)
	}

	// Disarm is the local safe kill switch; it preserves armed policy,
	// limits and budget while disabling new claims.
	disarmOut, disarmErr, code := orientRun(t, ws, nil, "activation", "disarm", "--json")
	if code != 0 {
		t.Fatalf("disarm: rc=%d out=%s err=%s", code, disarmOut, disarmErr)
	}
	disarm := orientJSON(t, disarmOut)
	if disarm["success"] != true || disarm["command"] != "disarm" || disarm["enabled"] != false ||
		disarm["max_total_launches"] != float64(2) || disarm["policy_valid"] != true {
		t.Fatalf("disarm JSON = %+v", disarm)
	}
	if choices, _ := disarm["approved_choices"].(map[string]interface{}); choices["charlie"] == nil {
		t.Fatalf("disarm dropped armed policy choices: %+v", disarm["approved_choices"])
	}
	// Disarm did not reset the budget baseline.
	if budget, _ := disarm["budget"].(map[string]interface{}); budget["max_total_launches"] != float64(2) {
		t.Fatalf("disarm budget = %+v", budget)
	}
	statusOut, _, code = orientRun(t, ws, nil, "activation", "status", "--config", cfgPath, "--json")
	if code != 0 {
		t.Fatalf("post-disarm status failed: %s", statusOut)
	}
	if status := orientJSON(t, statusOut); status["enabled"] != false || status["max_total_launches"] != float64(2) {
		t.Fatalf("post-disarm status = %+v", status)
	}

	// Unknown verb and invalid config fail closed with non-zero exit.
	if out, errOut, code := orientRun(t, ws, nil, "activation", "bogus"); code == 0 || !strings.Contains(out+errOut, "unknown verb") {
		t.Fatalf("unknown activation verb: rc=%d out=%s err=%s", code, out, errOut)
	}
	if err := os.WriteFile(cfgPath, []byte(`{"targets":{"charlie":{"workspace":"`+ws+`","agent":"build","timeout_seconds":30}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, errOut, code := orientRun(t, ws, nil, "activation", "arm", "--config", cfgPath, "--max-launches", "1"); code == 0 {
		t.Fatalf("arm accepted missing model/choices: out=%s err=%s", out, errOut)
	}
}

func TestActivationHelpIsLocalAndDescriptive(t *testing.T) {
	out, errOut, code := orientRun(t, t.TempDir(), nil, "activation", "--help")
	if code != 0 {
		t.Fatalf("activation --help rc=%d err=%s", code, errOut)
	}
	for _, want := range []string{"arm", "status", "disarm", "--max-launches", "approved", "default"} {
		if !strings.Contains(out, want) {
			t.Fatalf("activation help lacks %q:\n%s", want, out)
		}
	}
}
