package release_acceptance_test

// gateway_remote_bash_test.go — real disposable candidate proof for issue
// #327 (restricted remote Bash through the gateway).
//
// Everything lives in a disposable temp release/workspace/config/audit tree;
// no live installation, database, service, credential or gateway config is
// read or modified. The test drives the built mpm-gateway CLI and the real
// sealed launcher/outer boundary with a disposable approved workspace and the
// restricted daemon (uid/gid 1, nologin) fixture identity inside the nested
// sandbox. It skips explicitly when nested bubblewrap/user namespaces or the
// fixture identity are unavailable.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func remoteBashFixtureIdentityAvailable() bool {
	raw, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		parts := strings.Split(line, ":")
		if len(parts) >= 7 && parts[0] == "daemon" && parts[2] == "1" && parts[3] == "1" &&
			(strings.HasSuffix(parts[6], "nologin") || strings.HasSuffix(parts[6], "false")) {
			return true
		}
	}
	return false
}

func nestedBwrapAvailable() bool {
	probe := exec.Command("bwrap",
		"--unshare-all", "--die-with-parent", "--clearenv",
		"--ro-bind", "/usr", "/usr", "--ro-bind", "/lib", "/lib", "--ro-bind", "/lib64", "/lib64",
		"--ro-bind", "/etc", "/etc", "--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp",
		"--uid", "1", "--gid", "1", "/usr/bin/id", "-u")
	out, err := probe.CombinedOutput()
	return err == nil && strings.TrimSpace(string(out)) == "1"
}

func gatewayRemoteBashCLI(t *testing.T, workspace, gatewayBin, configPath string, args ...string) string {
	t.Helper()
	cmd := exec.Command(gatewayBin, append([]string{"remote-bash", "--config", configPath}, args...)...)
	cmd.Env = append(isolatedChildEnv(workspace), "MPM_WORKSPACE="+workspace, "HOME="+workspace)
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("gateway remote-bash %v failed: %v\n%s", args, err, raw)
	}
	return string(raw)
}

func TestGatewayRemoteBashCandidateOnOffRestartContainmentHistoryAndRedaction(t *testing.T) {
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bubblewrap unavailable; canonical CI installs it before this suite")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 unavailable for the trusted launcher")
	}
	if !nestedBwrapAvailable() {
		t.Skip("nested bubblewrap/user namespace unavailable")
	}
	if !remoteBashFixtureIdentityAvailable() {
		t.Skip("restricted daemon fixture identity unavailable")
	}
	gatewayBin := findReleaseBinary(t, "mpm-gateway")
	backendBin := findReleaseBinary(t, "mpm-mcp")

	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	workspace := filepath.Join(root, "gateway workspace")
	approved := filepath.Join(root, "approved workspace")
	releaseDir := filepath.Join(root, "disposable release")
	releaseBin := filepath.Join(releaseDir, "bin")
	releaseTrusted := filepath.Join(releaseDir, "trusted")
	for _, d := range []string{
		filepath.Join(workspace, "src", "db"), filepath.Join(workspace, "audit"),
		approved, releaseBin, releaseTrusted,
	} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if resolved, err := filepath.EvalSymlinks(workspace); err == nil {
		workspace = resolved
	}
	if resolved, err := filepath.EvalSymlinks(approved); err == nil {
		approved = resolved
	}
	dbPath := filepath.Join(workspace, "src", "db", "mpm.db")
	releaseGateway := filepath.Join(releaseBin, "mpm-gateway")
	releaseBackend := filepath.Join(releaseBin, "mpm-mcp")
	releaseGatewaySHA := copyActivationExecutable(t, gatewayBin, releaseGateway)
	releaseBackendSHA := copyActivationExecutable(t, backendBin, releaseBackend)
	launcherDst := filepath.Join(releaseTrusted, "launch-sandbox.py")
	launcherRaw, err := os.ReadFile(filepath.Join("..", "gateway", "scripts", "launch-sandbox.py"))
	if err != nil {
		t.Fatalf("read trusted launcher: %v", err)
	}
	if err := os.WriteFile(launcherDst, launcherRaw, 0700); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(releaseDir, "launch-manifest.json")
	configPath := filepath.Join(releaseDir, "gateway.json")
	auditPath := filepath.Join(workspace, "audit", "gateway.log")
	writeActivationJSON(t, manifestPath, map[string]interface{}{
		"pilot_root":     workspace,
		"gateway_binary": releaseGateway, "gateway_sha256": releaseGatewaySHA,
		"backend_binary": releaseBackend, "backend_sha256": releaseBackendSHA,
	})
	writeActivationJSON(t, configPath, map[string]interface{}{
		"mode": "synthetic_pilot",
		"backend": map[string]interface{}{
			"binary": releaseBackend, "sha256": releaseBackendSHA,
			"workspace": workspace, "db_path": dbPath,
			"pilot_root": workspace, "session_id": "gw-remote-bash-release",
			"expose_all_tools": true,
		},
		"identity": map[string]interface{}{
			"agent_id": "omega", "project_id": gatewayFixtureProjectID, "address": "omega",
		},
		"permitted_operations": []string{"omega_bash_run"},
		"remote_bash": map[string]interface{}{
			"identity":            map[string]interface{}{"name": "daemon", "uid": 1, "gid": 1},
			"approved_workspaces": []interface{}{map[string]interface{}{"name": "proj", "path": approved}},
			"limits": map[string]interface{}{
				"default_timeout_seconds": 10, "max_timeout_seconds": 20,
				"max_output_bytes": 1024, "max_command_bytes": 1024,
				"max_memory_bytes": 268435456, "max_file_bytes": 16777216, "max_open_files": 128,
			},
		},
		"transports": map[string]interface{}{
			"stdio": map[string]interface{}{"enabled": true},
			"http":  map[string]interface{}{"enabled": false},
		},
		"limits": map[string]interface{}{
			"max_query_chars": 300, "default_limit": 10, "max_limit": 25,
			"max_request_bytes": 8192, "max_response_bytes": 65536,
			"backend_timeout_ms": 30000, "max_concurrency": 8,
		},
		"audit":     map[string]interface{}{"path": auditPath},
		"isolation": map[string]interface{}{"backend": "bubblewrap"},
	})

	// Local operator-only control, separate from local `mpm bash`.
	onOut := gatewayRemoteBashCLI(t, workspace, gatewayBin, configPath, "on", "--json")
	var onDoc map[string]interface{}
	if err := json.Unmarshal([]byte(onOut), &onDoc); err != nil || onDoc["enabled"] != true || onDoc["default_enabled"] != false {
		t.Fatalf("remote-bash on output = %q (%v)", onOut, err)
	}
	start := func() *gatewayLauncherSession {
		sess := startGatewayLauncherSession(t, workspace, launcherDst, manifestPath, configPath)
		sess.request(t, "initialize", map[string]interface{}{
			"protocolVersion": "2025-06-18",
			"capabilities":    map[string]interface{}{},
			"clientInfo":      map[string]interface{}{"name": "release-remote-bash", "version": "1"},
		})
		sess.notify(t, "notifications/initialized", map[string]interface{}{})
		return sess
	}
	sess := start()
	text, isErr := sess.callTool(t, "omega_bash_run", map[string]interface{}{
		"workspace": "proj",
		"command":   "id -u; printf 'ok-%s\\n' hidden; test ! -e /home/v/.mpm && echo nohome; touch /workspace/touched",
	})
	if isErr {
		sess.close(t)
		if strings.Contains(text, "isolation_unavailable") {
			t.Skipf("nested isolation unavailable inside outer boundary: %s", text)
		}
		t.Fatalf("omega_bash_run refused unexpectedly: %s", text)
	}
	var env map[string]interface{}
	if err := json.Unmarshal([]byte(text), &env); err != nil {
		t.Fatalf("decode gateway envelope: %v\n%s", err, text)
	}
	result, _ := env["result"].(map[string]interface{})
	output, _ := result["output"].(string)
	if result["outcome"] != "success" || result["exit_code"] != float64(0) {
		t.Fatalf("remote bash result = %+v", result)
	}
	for _, want := range []string{"1\n", "ok-hidden", "nohome"} {
		if !strings.Contains(output, want) {
			t.Fatalf("contained output missing %q: %q", want, output)
		}
	}
	if _, err := os.Stat(filepath.Join(approved, "touched")); err != nil {
		t.Fatalf("approved workspace was not writable: %v", err)
	}
	historyRaw, err := os.ReadFile(filepath.Join(workspace, "remote-bash", "history.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(historyRaw), "ok-hidden") {
		t.Fatalf("output persisted in private history: %s", historyRaw)
	}
	if !strings.Contains(string(historyRaw), "id -u") {
		t.Fatalf("redacted command metadata missing from history: %s", historyRaw)
	}
	auditRaw, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(auditRaw), "ok-hidden") || strings.Contains(string(auditRaw), "printf") {
		t.Fatalf("gateway audit leaked command/output: %s", auditRaw)
	}
	if !strings.Contains(string(auditRaw), `"outcome":"remote_bash_run"`) {
		t.Fatalf("gateway audit missing metadata outcome: %s", auditRaw)
	}

	// Negative controls through the real gateway policy.
	for name, args := range map[string]map[string]interface{}{
		"path workspace":    {"workspace": "/etc", "command": "true"},
		"unapproved":        {"workspace": "other", "command": "true"},
		"enable override":   {"workspace": "proj", "command": "true", "enabled": true},
		"policy override":   {"workspace": "proj", "command": "true", "policy": "x"},
		"limits override":   {"workspace": "proj", "command": "true", "limits": map[string]interface{}{"timeout": 1}},
		"identity override": {"workspace": "proj", "command": "true", "identity": "root"},
	} {
		if _, refused := sess.callTool(t, "omega_bash_run", args); !refused {
			t.Fatalf("%s: forbidden request was accepted", name)
		}
	}

	// Explicit enable survives a gateway worker restart; off blocks new runs
	// and persists across another restart.
	sess.close(t)
	sess = start()
	text, isErr = sess.callTool(t, "omega_bash_run", map[string]interface{}{
		"workspace": "proj", "command": "echo restarted-ok",
	})
	if isErr || !strings.Contains(text, "restarted-ok") {
		sess.close(t)
		t.Fatalf("enabled state did not survive restart: %s", text)
	}
	offOut := gatewayRemoteBashCLI(t, workspace, gatewayBin, configPath, "off", "--json")
	var offDoc map[string]interface{}
	if err := json.Unmarshal([]byte(offOut), &offDoc); err != nil || offDoc["enabled"] != false {
		sess.close(t)
		t.Fatalf("remote-bash off output = %q (%v)", offOut, err)
	}
	text, isErr = sess.callTool(t, "omega_bash_run", map[string]interface{}{
		"workspace": "proj", "command": "echo must-not-run",
	})
	if !isErr || !strings.Contains(text, "disabled") {
		sess.close(t)
		t.Fatalf("off did not block new run: %s", text)
	}
	sess.close(t)
	sess = start()
	defer sess.close(t)
	text, isErr = sess.callTool(t, "omega_bash_run", map[string]interface{}{
		"workspace": "proj", "command": "echo still-disabled",
	})
	if !isErr || !strings.Contains(text, "disabled") {
		t.Fatalf("disabled state did not survive restart: %s", text)
	}
}
