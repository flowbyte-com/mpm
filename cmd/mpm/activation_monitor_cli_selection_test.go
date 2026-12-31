package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func monitorFakeRuntimeCLI(t *testing.T, path, label, sessionID string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	listPayload := `{"data":[{"type":"assistant","content":[{"type":"text","text":"assistant output from ` + label + `"}]}]}`
	statePayload := fmt.Sprintf(
		`{"data":{"id":"%s","outcome":"succeeded","time":{"created":100,"updated":%d,"busy":120,"idle":150}}}`,
		sessionID, time.Now().Unix(),
	)
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"" + label + " $*\" >> \"$MPM_RUNTIME_CALL_LOG\"\n" +
		"case \"$*\" in\n" +
		"  *\"session.message.list\"*) printf '%s\\n' '" + listPayload + "'; exit 0;;\n" +
		"  *\"session.get\"*) printf '%s\\n' '" + statePayload + "'; exit 0;;\n" +
		"esac\n" +
		"exit 2\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
}

func monitorFakeDesktopCLI(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"desktop $*\" >> \"$MPM_RUNTIME_CALL_LOG\"\n" +
		"exit 97\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
}

func monitorCLISelectionFixture(t *testing.T, sessionID string) (string, string) {
	t.Helper()
	ws := orientWorkspace(t, monitorTestProject)
	db := monitorOpenDB(t, ws)
	monitorSeedAttempt(t, db, monitorTestProject, "alpha", "running", "running",
		sessionID, "provider/cli-selection", "default", time.Now().Unix()-30)
	return ws, monitorDBDigest(t, ws)
}

func TestActivationMonitorRuntimeCLISelectionNeverInvokesDesktop(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}

	t.Run("automatic selects canonical user CLI over service PATH desktop", func(t *testing.T) {
		const sessionID = "ses_395_canonical"
		ws, before := monitorCLISelectionFixture(t, sessionID)
		home := t.TempDir()
		canonical := filepath.Join(home, ".opencode", "bin", "opencode")
		monitorFakeRuntimeCLI(t, canonical, "canonical-cli", sessionID)
		desktopDir := t.TempDir()
		monitorFakeDesktopCLI(t, filepath.Join(desktopDir, "opencode"))
		callLog := filepath.Join(t.TempDir(), "runtime-calls.log")
		env := []string{
			"HOME=" + home,
			"PATH=" + desktopDir + ":/usr/bin:/bin",
			"MPM_LOG=error",
			"MPM_RUNTIME_CALL_LOG=" + callLog,
		}
		// Run twice to cover both startup and repeated inspection/resolution.
		for i := 0; i < 2; i++ {
			out, errOut, code := orientRun(t, ws, env, "activation", "monitor", "--once", "--json")
			if code != 0 {
				t.Fatalf("run %d: rc=%d out=%s err=%s", i, code, out, errOut)
			}
			doc := orientJSON(t, out)
			active := doc["active_sessions"].([]interface{})
			if len(active) != 1 {
				t.Fatalf("run %d active_sessions = %+v", i, active)
			}
			sess := active[0].(map[string]interface{})
			output := sess["output"].(map[string]interface{})
			if output["status"] != "available" ||
				!strings.Contains(output["text"].(string), "assistant output from canonical-cli") {
				t.Fatalf("run %d output = %+v", i, output)
			}
			watchdog := sess["watchdog"].(map[string]interface{})
			if watchdog["telemetry_status"] != "available" {
				t.Fatalf("run %d watchdog = %+v", i, watchdog)
			}
		}
		calls := monitorReadFile(callLog)
		if strings.Contains(calls, "desktop") {
			t.Fatalf("desktop launcher was invoked:\n%s", calls)
		}
		if !strings.Contains(calls, "canonical-cli") ||
			!strings.Contains(calls, "session.message.list") ||
			!strings.Contains(calls, "session.get") {
			t.Fatalf("canonical CLI missing expected read-only calls:\n%s", calls)
		}
		if after := monitorDBDigest(t, ws); before != after {
			t.Fatal("monitor mutated database state")
		}
	})

	t.Run("missing CLI reports honest unavailable and never probes PATH desktop", func(t *testing.T) {
		const sessionID = "ses_395_missing"
		ws, before := monitorCLISelectionFixture(t, sessionID)
		home := t.TempDir()
		desktopDir := t.TempDir()
		monitorFakeDesktopCLI(t, filepath.Join(desktopDir, "opencode"))
		callLog := filepath.Join(t.TempDir(), "runtime-calls.log")
		env := []string{
			"HOME=" + home,
			"PATH=" + desktopDir + ":/usr/bin:/bin",
			"MPM_LOG=error",
			"MPM_RUNTIME_CALL_LOG=" + callLog,
		}
		out, errOut, code := orientRun(t, ws, env, "activation", "monitor", "--once", "--json")
		if code != 0 {
			t.Fatalf("rc=%d out=%s err=%s", code, out, errOut)
		}
		doc := orientJSON(t, out)
		sess := doc["active_sessions"].([]interface{})[0].(map[string]interface{})
		output := sess["output"].(map[string]interface{})
		if output["status"] != "unavailable" {
			t.Fatalf("output = %+v, want unavailable", output)
		}
		watchdog := sess["watchdog"].(map[string]interface{})
		if watchdog["telemetry_status"] != "unavailable" {
			t.Fatalf("watchdog = %+v, want telemetry unavailable", watchdog)
		}
		if note, _ := watchdog["telemetry_note"].(string); !strings.Contains(note, "cli_not_found") {
			t.Fatalf("telemetry_note = %q, want cli_not_found", note)
		}
		if calls := monitorReadFile(callLog); calls != "" {
			t.Fatalf("missing CLI unexpectedly invoked a binary:\n%s", calls)
		}
		if after := monitorDBDigest(t, ws); before != after {
			t.Fatal("monitor mutated database state")
		}
	})

	t.Run("explicit override wins over canonical CLI and PATH desktop", func(t *testing.T) {
		const sessionID = "ses_395_override"
		ws, _ := monitorCLISelectionFixture(t, sessionID)
		home := t.TempDir()
		monitorFakeRuntimeCLI(t, filepath.Join(home, ".opencode", "bin", "opencode"), "canonical-cli", sessionID)
		override := filepath.Join(t.TempDir(), "custom-opencode")
		monitorFakeRuntimeCLI(t, override, "override-cli", sessionID)
		desktopDir := t.TempDir()
		monitorFakeDesktopCLI(t, filepath.Join(desktopDir, "opencode"))
		callLog := filepath.Join(t.TempDir(), "runtime-calls.log")
		env := []string{
			"HOME=" + home,
			"PATH=" + desktopDir + ":/usr/bin:/bin",
			"MPM_OPENCODE_BIN=" + override,
			"MPM_LOG=error",
			"MPM_RUNTIME_CALL_LOG=" + callLog,
		}
		out, errOut, code := orientRun(t, ws, env, "activation", "monitor", "--once", "--json")
		if code != 0 {
			t.Fatalf("rc=%d out=%s err=%s", code, out, errOut)
		}
		doc := orientJSON(t, out)
		sess := doc["active_sessions"].([]interface{})[0].(map[string]interface{})
		output := sess["output"].(map[string]interface{})
		if output["status"] != "available" ||
			!strings.Contains(output["text"].(string), "assistant output from override-cli") {
			t.Fatalf("output = %+v", output)
		}
		calls := monitorReadFile(callLog)
		if strings.Contains(calls, "desktop") || strings.Contains(calls, "canonical-cli") {
			t.Fatalf("wrong binary invoked:\n%s", calls)
		}
		if !strings.Contains(calls, "override-cli") {
			t.Fatalf("override CLI was not invoked:\n%s", calls)
		}
	})

	t.Run("invalid explicit override fails closed without fallback", func(t *testing.T) {
		const sessionID = "ses_395_bad_override"
		ws, _ := monitorCLISelectionFixture(t, sessionID)
		home := t.TempDir()
		monitorFakeRuntimeCLI(t, filepath.Join(home, ".opencode", "bin", "opencode"), "canonical-cli", sessionID)
		desktopDir := t.TempDir()
		monitorFakeDesktopCLI(t, filepath.Join(desktopDir, "opencode"))
		callLog := filepath.Join(t.TempDir(), "runtime-calls.log")
		env := []string{
			"HOME=" + home,
			"PATH=" + desktopDir + ":/usr/bin:/bin",
			"MPM_OPENCODE_BIN=" + filepath.Join(t.TempDir(), "missing-opencode"),
			"MPM_LOG=error",
			"MPM_RUNTIME_CALL_LOG=" + callLog,
		}
		out, errOut, code := orientRun(t, ws, env, "activation", "monitor", "--once", "--json")
		if code != 0 {
			t.Fatalf("rc=%d out=%s err=%s", code, out, errOut)
		}
		doc := orientJSON(t, out)
		sess := doc["active_sessions"].([]interface{})[0].(map[string]interface{})
		output := sess["output"].(map[string]interface{})
		if output["status"] != "unavailable" {
			t.Fatalf("output = %+v, want unavailable", output)
		}
		if calls := monitorReadFile(callLog); calls != "" {
			t.Fatalf("invalid override fell back to another binary:\n%s", calls)
		}
	})
}
