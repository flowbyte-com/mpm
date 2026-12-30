package release_acceptance_test

// gateway_omega_cli_test.go — disposable real CLI acceptance for issue #392:
// stable root-owned mpm-omega on/off/status interface reusing the existing
// privileged helper controls and canonical operator-config binding.
//
// Everything lives in disposable root-owned temp paths; no live /etc,
// /usr/local, service, database, credential or gateway config is touched.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func omegaCLIAllowErr(t *testing.T, workspace, omegaBin, configPath string, args ...string) (string, error) {
	t.Helper()
	all := append([]string{"--config", configPath}, args...)
	var cmd *exec.Cmd
	if os.Geteuid() == 0 {
		cmd = exec.Command(omegaBin, all...)
		cmd.Env = append(isolatedChildEnv(workspace), "MPM_WORKSPACE="+workspace, "HOME="+workspace)
	} else {
		sudoArgs := append([]string{"-n", "env", "MPM_WORKSPACE=" + workspace, "HOME=" + workspace, omegaBin}, all...)
		cmd = exec.Command("sudo", sudoArgs...)
	}
	raw, err := cmd.CombinedOutput()
	return string(raw), err
}

func omegaCLI(t *testing.T, workspace, omegaBin, configPath string, args ...string) string {
	t.Helper()
	out, err := omegaCLIAllowErr(t, workspace, omegaBin, configPath, args...)
	if err != nil {
		t.Fatalf("mpm-omega %v failed: %v\n%s", args, err, out)
	}
	return out
}

func writeRootPrivateJSON(t *testing.T, path string, value interface{}) {
	t.Helper()
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	installRootBytes(t, path, append(raw, '\n'), "0600")
}

func TestGatewayOmegaCLIOnOffStatusIdempotenceAndBindingAcceptance(t *testing.T) {
	f := setupRemoteBashFixture(t)
	gatewayBin := findReleaseBinary(t, "mpm-gateway")

	// Install the single verified release binary as the stable mpm-omega
	// entry point in a root-owned, non-writable trusted fixture location.
	omegaBin := filepath.Join(f.helperRoot, "bin", "mpm-omega")
	installRootExecutable(t, gatewayBin, omegaBin)

	// Canonical operator config with the existing managed.config_path binding
	// (synthetic mode fixture, root-owned private policy copy).
	clone := cloneMap(f.cfgDoc)
	omegaCfgPath := filepath.Join(f.helperRoot, "omega-gateway.json")
	clone["managed"] = map[string]interface{}{
		"unit_name":   "mpm-gateway.service",
		"runtime_dir": filepath.Join(f.workspace, "runtime"),
		"log_path":    filepath.Join(f.workspace, "runtime", "gateway.log"),
		"config_path": omegaCfgPath,
	}
	writeRootPrivateJSON(t, omegaCfgPath, clone)

	// Default status: disabled, sandbox, ready prerequisites, usable=false.
	out := omegaCLI(t, f.workspace, omegaBin, omegaCfgPath, "status", "--json")
	var doc map[string]interface{}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("decode default omega status: %v\n%s", err, out)
	}
	if doc["success"] != true || doc["enabled"] != false || doc["mode"] != "sandbox" ||
		doc["mode_valid"] != true || doc["effective"] != "disabled" || doc["usable"] != false ||
		doc["readiness"] != "disabled" {
		t.Fatalf("default omega status = %s", out)
	}
	if doc["config_path"] != omegaCfgPath || doc["policy_matches_operator_config"] != true {
		t.Fatalf("canonical binding/status fields = %s", out)
	}
	statePath := filepath.Join(f.helperDir, "state", "state.json")
	if rootPathExists(t, statePath) {
		t.Fatal("read-only omega status created state")
	}

	// On: enables, reports usable effective mode, writes root 0600 state.
	out = omegaCLI(t, f.workspace, omegaBin, omegaCfgPath, "on", "--json")
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("decode omega on: %v\n%s", err, out)
	}
	if doc["success"] != true || doc["enabled"] != true || doc["effective"] != "sandbox" ||
		doc["usable"] != true || doc["readiness"] != "usable" {
		t.Fatalf("omega on output = %s", out)
	}
	if got := rootStatLine(t, statePath); got != "0 0 600" {
		t.Fatalf("state file owner/mode = %q, want root-owned 0600", got)
	}
	resp := callRemoteBashHelperSocket(t, filepath.Join(f.helperDir, "helper.sock"), remoteBashHelperRequest{
		Version: 2, Operation: "run", Workspace: "proj",
		Command: "id -u; if /usr/bin/sudo -n id -u >/dev/null 2>&1; then echo SUDO_ELEVATED; else echo sudo-denied; fi; if timeout 2 /usr/bin/su -c 'id -u' >/dev/null 2>&1; then echo SU_ELEVATED; else echo su-denied; fi",
	})
	if !resp.OK || resp.Outcome != "success" {
		t.Fatalf("remote command after omega on failed: %+v", resp)
	}
	for _, want := range []string{"1\n", "sudo-denied", "su-denied"} {
		if !strings.Contains(resp.Output, want) {
			t.Fatalf("remote command after omega on missing %q: %s", want, resp.Output)
		}
	}
	for _, forbidden := range []string{"SUDO_ELEVATED", "SU_ELEVATED"} {
		if strings.Contains(resp.Output, forbidden) {
			t.Fatalf("remote command after omega on elevated: %s", resp.Output)
		}
	}

	// Idempotent on does not rewrite state and remains usable.
	out = omegaCLI(t, f.workspace, omegaBin, omegaCfgPath, "on", "--json")
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("decode idempotent omega on: %v\n%s", err, out)
	}
	if doc["success"] != true || doc["already_enabled"] != true || doc["usable"] != true {
		t.Fatalf("idempotent omega on = %s", out)
	}

	// Off: blocks new runs, effective disabled, root-owned state preserved.
	out = omegaCLI(t, f.workspace, omegaBin, omegaCfgPath, "off", "--json")
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("decode omega off: %v\n%s", err, out)
	}
	if doc["success"] != true || doc["enabled"] != false || doc["effective"] != "disabled" || doc["usable"] != false {
		t.Fatalf("omega off output = %s", out)
	}
	resp = callRemoteBashHelperSocket(t, filepath.Join(f.helperDir, "helper.sock"), remoteBashHelperRequest{
		Version: 2, Operation: "run", Workspace: "proj", Command: "id -u",
	})
	if resp.OK || resp.Reason != "disabled" {
		t.Fatalf("remote command after omega off was not refused disabled: %+v", resp)
	}
	out = omegaCLI(t, f.workspace, omegaBin, omegaCfgPath, "off", "--json")
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	if doc["already_disabled"] != true || doc["success"] != true {
		t.Fatalf("idempotent omega off = %s", out)
	}

	// Invalid mode fails on closed without enabling; off still works safely.
	stateDir := filepath.Join(f.helperDir, "state")
	modePath := filepath.Join(stateDir, "mode.json")
	installRootBytes(t, modePath, []byte("{not-json"), "0600")
	out, err := omegaCLIAllowErr(t, f.workspace, omegaBin, omegaCfgPath, "on", "--json")
	if err == nil {
		t.Fatalf("omega on accepted invalid mode: %s", out)
	}
	if !strings.Contains(out, "corrupt mode state") && !strings.Contains(out, "invalid") {
		t.Fatalf("omega on invalid mode missing blocker: %s", out)
	}
	out = omegaCLI(t, f.workspace, omegaBin, omegaCfgPath, "off", "--json")
	if !strings.Contains(out, `"success": true`) || !strings.Contains(out, `"effective": "disabled"`) {
		t.Fatalf("omega off with invalid mode = %s", out)
	}
	_ = mustRoot(t, "rm", "-f", modePath)

	// Unauthorized non-root invocation is refused without changing state.
	var nonRoot *exec.Cmd
	if os.Geteuid() == 0 {
		nonRoot = exec.Command(omegaBin, "--config", omegaCfgPath, "on", "--json")
		nonRoot.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 1, Gid: 1}}
	} else {
		nonRoot = exec.Command(omegaBin, "--config", omegaCfgPath, "on", "--json")
	}
	nonRoot.Env = append(isolatedChildEnv(f.workspace), "MPM_WORKSPACE="+f.workspace, "HOME="+f.workspace)
	nonOut, nonErr := nonRoot.CombinedOutput()
	if nonErr == nil {
		t.Fatalf("non-root omega on succeeded: %s", nonOut)
	}
	if !strings.Contains(string(nonOut), "requires root") {
		t.Fatalf("non-root refusal message = %s", nonOut)
	}
	stateRaw := string(rootReadFile(t, statePath))
	if strings.Contains(stateRaw, `"enabled": true`) {
		t.Fatalf("non-root invocation changed enabled state: %s", stateRaw)
	}

	// User-writable config and untrusted entrypoint are refused under root.
	userDir := t.TempDir()
	userCfg := filepath.Join(userDir, "gateway.json")
	rawCfg := rootReadFile(t, omegaCfgPath)
	if err := os.WriteFile(userCfg, rawCfg, 0600); err != nil {
		t.Fatal(err)
	}
	out, err = omegaCLIAllowErr(t, f.workspace, omegaBin, userCfg, "status", "--json")
	if err == nil {
		t.Fatalf("user-writable omega config accepted: %s", out)
	}
	if !strings.Contains(out, "owned by uid") && !strings.Contains(out, "trusted") {
		t.Fatalf("user-writable config refusal = %s", out)
	}

	untrustedBin := filepath.Join(userDir, "mpm-omega")
	// Copy the real binary bytes into the user-writable path.
	binRaw, err := os.ReadFile(gatewayBin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(untrustedBin, binRaw, 0755); err != nil {
		t.Fatal(err)
	}
	out, err = omegaCLIAllowErr(t, f.workspace, untrustedBin, omegaCfgPath, "status", "--json")
	if err == nil {
		t.Fatalf("user-writable omega entrypoint accepted under root: %s", out)
	}
	if !strings.Contains(out, "root-owned") && !strings.Contains(out, "owned by uid") {
		t.Fatalf("untrusted entrypoint refusal = %s", out)
	}

	// Runtime-prerequisite regression: off/status stay safe and truthful even
	// when an approved workspace is missing or the canonical config is
	// unavailable. First enable with the valid policy so off must actively
	// disable.
	omegaCLI(t, f.workspace, omegaBin, omegaCfgPath, "on", "--json")
	missingWS := cloneMap(f.cfgDoc)
	rb := cloneMap(missingWS["remote_bash"].(map[string]interface{}))
	rb["approved_workspaces"] = []interface{}{
		map[string]interface{}{"name": "gone", "path": filepath.Join(f.helperRoot, "missing-workspace")},
	}
	missingWS["remote_bash"] = rb
	missingWSPath := filepath.Join(f.helperRoot, "omega-missing-workspace.json")
	missingWS["managed"] = map[string]interface{}{
		"unit_name":   "mpm-gateway.service",
		"runtime_dir": filepath.Join(f.workspace, "runtime"),
		"log_path":    filepath.Join(f.workspace, "runtime", "gateway.log"),
		"config_path": missingWSPath,
	}
	writeRootPrivateJSON(t, missingWSPath, missingWS)

	out = omegaCLI(t, f.workspace, omegaBin, missingWSPath, "off", "--json")
	doc = nil
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("decode omega off missing workspace: %v\n%s", err, out)
	}
	if doc["success"] != true || doc["enabled"] != false || doc["effective"] != "disabled" {
		t.Fatalf("omega off missing workspace = %s", out)
	}
	if raw := string(rootReadFile(t, statePath)); strings.Contains(raw, `"enabled": true`) {
		t.Fatalf("omega off missing workspace left enabled state: %s", raw)
	}
	out, err = omegaCLIAllowErr(t, f.workspace, omegaBin, missingWSPath, "on", "--json")
	if err == nil {
		t.Fatalf("omega on accepted missing workspace: %s", out)
	}
	if !strings.Contains(out, "gone") && !strings.Contains(out, "canonical operator config") {
		t.Fatalf("omega on missing workspace diagnostic = %s", out)
	}
	out, err = omegaCLIAllowErr(t, f.workspace, omegaBin, missingWSPath, "status", "--json")
	if err == nil {
		t.Fatalf("omega status reported success with missing workspace: %s", out)
	}
	doc = nil
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("decode omega status missing workspace: %v\n%s", err, out)
	}
	if doc["ready"] != false || doc["usable"] != false || doc["effective"] != "disabled" || doc["readiness"] != "not_ready" {
		t.Fatalf("omega status missing workspace = %s", out)
	}

	missingCanonicalPath := filepath.Join(f.helperRoot, "omega-missing-canonical.json")
	missingCanonical := cloneMap(f.cfgDoc)
	missingCanonical["managed"] = map[string]interface{}{
		"unit_name":   "mpm-gateway.service",
		"runtime_dir": filepath.Join(f.workspace, "runtime"),
		"log_path":    filepath.Join(f.workspace, "runtime", "gateway.log"),
		"config_path": filepath.Join(f.helperRoot, "does-not-exist.json"),
	}
	writeRootPrivateJSON(t, missingCanonicalPath, missingCanonical)
	out, err = omegaCLIAllowErr(t, f.workspace, omegaBin, missingCanonicalPath, "status", "--json")
	if err == nil {
		t.Fatalf("omega status reported success with missing canonical config: %s", out)
	}
	doc = nil
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("decode omega status missing canonical config: %v\n%s", err, out)
	}
	if doc["ready"] != false || doc["effective"] != "disabled" || doc["readiness"] != "not_ready" {
		t.Fatalf("omega status missing canonical config = %s", out)
	}
	if !strings.Contains(out, "canonical operator config") && !strings.Contains(out, "config_error") {
		t.Fatalf("omega status missing canonical config diagnostic = %s", out)
	}
	out = omegaCLI(t, f.workspace, omegaBin, missingCanonicalPath, "off", "--json")
	if !strings.Contains(out, `"success": true`) || !strings.Contains(out, `"effective": "disabled"`) {
		t.Fatalf("omega off missing canonical config = %s", out)
	}
}

func TestGatewayOmegaCLIEntrypointDispatchAndRootRefusal(t *testing.T) {
	gatewayBin := findReleaseBinary(t, "mpm-gateway")
	dir := t.TempDir()
	omegaBin := filepath.Join(dir, "mpm-omega")
	raw, err := os.ReadFile(gatewayBin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(omegaBin, raw, 0755); err != nil {
		t.Fatal(err)
	}
	// mpm-omega argv0 dispatch, help, and invalid-argument exit code work
	// without root.
	help := exec.Command(omegaBin, "--help")
	help.Env = append(isolatedChildEnv(dir), "MPM_WORKSPACE="+dir, "HOME="+dir)
	helpOut, err := help.CombinedOutput()
	if err != nil || !strings.Contains(string(helpOut), "sudo mpm-omega <on|off|status>") {
		t.Fatalf("mpm-omega --help = %v %s", err, helpOut)
	}
	alias := exec.Command(gatewayBin, "omega", "--help")
	alias.Env = append(isolatedChildEnv(dir), "MPM_WORKSPACE="+dir, "HOME="+dir)
	if out, err := alias.CombinedOutput(); err != nil || !strings.Contains(string(out), "sudo mpm-omega <on|off|status>") {
		t.Fatalf("mpm-gateway omega --help = %v %s", err, out)
	}
	bad := exec.Command(omegaBin, "enable")
	bad.Env = append(isolatedChildEnv(dir), "MPM_WORKSPACE="+dir, "HOME="+dir)
	if err := bad.Run(); err == nil {
		t.Fatal("invalid mpm-omega verb accepted")
	}

	// Non-root execution refuses local operator control before any config read.
	nonRoot := exec.Command(omegaBin, "status")
	nonRoot.Env = append(isolatedChildEnv(dir), "MPM_WORKSPACE="+dir, "HOME="+dir)
	if os.Geteuid() == 0 {
		nonRoot.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 1, Gid: 1}}
	}
	nonOut, nonErr := nonRoot.CombinedOutput()
	if nonErr == nil {
		t.Fatalf("non-root mpm-omega status succeeded: %s", nonOut)
	}
	if !strings.Contains(string(nonOut), "requires root") {
		t.Fatalf("non-root mpm-omega refusal = %s", nonOut)
	}
}
