package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestActivationCLIExpiryUnlimitedWindowsAndLimits(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := orientWorkspace(t, "cpj-7575757575757575")
	cfgPath := filepath.Join(t.TempDir(), "activation-launch.json")
	body := `{"targets":{"charlie":{"workspace":"` + ws + `","agent":"build","timeout_seconds":30,"approved_choices":[{"model":"test/model","variant":"default","default":true}]}}}`
	if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	// Invalid expiry/unlimited combinations fail closed without arming.
	for _, args := range [][]string{
		{"activation", "arm", "--config", cfgPath, "--expires-in", "12h", "--unlimited-launches", "--max-launches", "2", "--json"},
		{"activation", "arm", "--config", cfgPath, "--unlimited-launches", "--json"},
		{"activation", "arm", "--config", cfgPath, "--expires-in", "12", "--max-launches", "1", "--json"},
		{"activation", "arm", "--config", cfgPath, "--expires-in", "0s", "--max-launches", "1", "--json"},
		{"activation", "arm", "--config", cfgPath, "--expires-in", "-1h", "--max-launches", "1", "--json"},
		{"activation", "arm", "--config", cfgPath, "--expires-in", "500ms", "--max-launches", "1", "--json"},
		{"activation", "arm", "--config", cfgPath, "--expires-in", "999999999999999999999h", "--max-launches", "1", "--json"},
		{"activation", "arm", "--config", cfgPath, "--expires-in", "12h", "--json"},
	} {
		out, errOut, code := orientRun(t, ws, nil, args...)
		if code == 0 {
			t.Fatalf("invalid arm %v succeeded: out=%s err=%s", args, out, errOut)
		}
	}
	// Finite time-bound window, with supported cap4/queue6/lower interval.
	before := time.Now().Unix()
	armOut, armErr, code := orientRun(t, ws, nil,
		"activation", "arm", "--config", cfgPath,
		"--expires-in", "12h", "--max-launches", "2",
		"--max-inflight", "4", "--max-queue", "6", "--min-interval-seconds", "5", "--json")
	if code != 0 {
		t.Fatalf("bounded window arm: rc=%d out=%s err=%s", code, armOut, armErr)
	}
	arm := orientJSON(t, armOut)
	expiresAt, _ := arm["expires_at"].(float64)
	if arm["success"] != true || arm["enabled"] != true || arm["effective_enabled"] != true ||
		arm["expired"] != false || arm["unlimited_launches"] != false ||
		arm["max_inflight"] != float64(4) || arm["max_queue"] != float64(6) ||
		arm["max_total_launches"] != float64(2) ||
		int64(expiresAt) < before+int64((12*time.Hour)/time.Second)-10 ||
		int64(expiresAt) > time.Now().Unix()+int64((12*time.Hour)/time.Second)+10 {
		t.Fatalf("bounded window arm JSON = %+v", arm)
	}
	if remaining, _ := arm["time_remaining_seconds"].(float64); remaining <= 43100 || remaining > 43210 {
		t.Fatalf("time_remaining_seconds = %v", arm["time_remaining_seconds"])
	}
	budget, _ := arm["budget"].(map[string]interface{})
	if budget["max_total_launches"] != float64(2) || budget["unlimited"] != nil {
		t.Fatalf("bounded budget = %+v", budget)
	}

	// Re-arm without --expires-in preserves the absolute expiry (never
	// silently extends) while explicit count flag changes the budget.
	rearmOut, rearmErr, code := orientRun(t, ws, nil,
		"activation", "arm", "--config", cfgPath, "--max-launches", "4", "--json")
	if code != 0 {
		t.Fatalf("re-arm preserving expiry: rc=%d out=%s err=%s", code, rearmOut, rearmErr)
	}
	rearm := orientJSON(t, rearmOut)
	if rearm["expires_at"] != arm["expires_at"] || rearm["max_total_launches"] != float64(4) ||
		rearm["max_inflight"] != float64(4) || rearm["max_queue"] != float64(6) {
		t.Fatalf("re-arm changed expiry/limits unexpectedly: %+v", rearm)
	}

	// Explicit time-bound unlimited-count opt-in.
	unlimOut, unlimErr, code := orientRun(t, ws, nil,
		"activation", "arm", "--config", cfgPath,
		"--expires-in", "24h", "--unlimited-launches", "--json")
	if code != 0 {
		t.Fatalf("unlimited window arm: rc=%d out=%s err=%s", code, unlimOut, unlimErr)
	}
	unlim := orientJSON(t, unlimOut)
	ubudget, _ := unlim["budget"].(map[string]interface{})
	if unlim["unlimited_launches"] != true || unlim["max_total_launches"] != float64(0) ||
		ubudget["unlimited"] != true || ubudget["exhausted"] != false {
		t.Fatalf("unlimited arm JSON = %+v", unlim)
	}
	// Text status shows expiry/time remaining and unlimited budget truthfully.
	textOut, textErr, code := orientRun(t, ws, nil, "activation", "status", "--config", cfgPath)
	if code != 0 || !strings.Contains(textOut, "expiry:") || !strings.Contains(textOut, "remaining") ||
		!strings.Contains(textOut, "max_total_launches=unlimited") {
		t.Fatalf("text status missing expiry/unlimited: rc=%d out=%s err=%s", code, textOut, textErr)
	}
	// Disarm preserves expiry/unlimited metadata and stops claims.
	disarmOut, disarmErr, code := orientRun(t, ws, nil, "activation", "disarm", "--json")
	if code != 0 {
		t.Fatalf("disarm: rc=%d out=%s err=%s", code, disarmOut, disarmErr)
	}
	disarm := orientJSON(t, disarmOut)
	if disarm["enabled"] != false || disarm["expires_at"] != unlim["expires_at"] ||
		disarm["unlimited_launches"] != true {
		t.Fatalf("disarm = %+v", disarm)
	}

	// Help documents both new flags and semantics.
	helpOut, _, code := orientRun(t, ws, nil, "activation", "--help")
	if code != 0 || !strings.Contains(helpOut, "--expires-in") ||
		!strings.Contains(helpOut, "--unlimited-launches") ||
		!strings.Contains(helpOut, "expiry") {
		t.Fatalf("activation help missing expiry flags: %s", helpOut)
	}
}
