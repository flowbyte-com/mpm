package release_acceptance_test

// gateway_remote_bash_test.go — real disposable candidate proof for issue
// #327 (restricted remote Bash through the gateway).
//
// Everything lives in a disposable temp release/workspace/config/audit tree;
// no live installation, database, service, credential or gateway config is
// read or modified. The test drives the built mpm-gateway CLI, the real sealed
// launcher/outer boundary, and the privileged host-identity helper service
// (started from the same built binary via sudo when the test runner is not
// root) with a disposable approved workspace and the restricted daemon
// (uid/gid 1, nologin) fixture identity. The helper starts the nested sandbox
// under the real host-kernel daemon uid/gid and verifies host /proc identity
// and host-observed probe-file ownership. Under
// MPM_RELEASE_ACCEPTANCE_REQUIRE_HOST_HELPER=1 missing prerequisites FAIL
// rather than skip; the dedicated CI acceptance target sets that variable.

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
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

func remoteBashRequirement(t *testing.T, ok bool, msg string) {
	t.Helper()
	if ok {
		return
	}
	if os.Getenv("MPM_RELEASE_ACCEPTANCE_REQUIRE_HOST_HELPER") == "1" {
		t.Fatalf("required host-identity acceptance prerequisite missing: %s", msg)
	}
	t.Skip(msg)
}

func sudoAvailable() bool {
	if os.Geteuid() == 0 {
		return true
	}
	if _, err := exec.LookPath("sudo"); err != nil {
		return false
	}
	cmd := exec.Command("sudo", "-n", "true")
	return cmd.Run() == nil
}

func helperCommand(gatewayBin, configPath string, allowedUID, allowedGID int) *exec.Cmd {
	args := []string{"_remote-bash-helper", "--config", configPath,
		"--allowed-uid", strconv.Itoa(allowedUID), "--allowed-gid", strconv.Itoa(allowedGID)}
	if os.Geteuid() == 0 {
		return exec.Command(gatewayBin, args...)
	}
	return exec.Command("sudo", append([]string{"-n", gatewayBin}, args...)...)
}

type remoteBashHelper struct {
	cmd    *exec.Cmd
	done   chan error
	stderr bytes.Buffer
}

func startRemoteBashHelper(t *testing.T, gatewayBin, configPath, helperDir string, allowedUID, allowedGID int) *remoteBashHelper {
	t.Helper()
	cmd := helperCommand(gatewayBin, configPath, allowedUID, allowedGID)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=/nonexistent"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	h := &remoteBashHelper{cmd: cmd, done: make(chan error, 1)}
	cmd.Stdout = &h.stderr
	cmd.Stderr = &h.stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start remote-bash helper: %v", err)
	}
	go func() { h.done <- cmd.Wait() }()
	t.Cleanup(func() {
		select {
		case <-h.done:
			return
		default:
		}
		_ = syscall.Kill(-h.cmd.Process.Pid, syscall.SIGTERM)
		select {
		case <-h.done:
		case <-time.After(3 * time.Second):
			_ = syscall.Kill(-h.cmd.Process.Pid, syscall.SIGKILL)
			select {
			case <-h.done:
			case <-time.After(2 * time.Second):
			}
		}
	})
	sock := filepath.Join(helperDir, "helper.sock")
	deadline := time.Now().Add(10 * time.Second)
	for {
		if st, err := os.Lstat(sock); err == nil && st.Mode()&os.ModeSocket != 0 {
			return h
		}
		select {
		case err := <-h.done:
			t.Fatalf("remote-bash helper exited before ready: %v\n%s", err, h.stderr.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("remote-bash helper socket did not appear: %s\n%s", sock, h.stderr.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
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
	_, lookErr := exec.LookPath("bwrap")
	remoteBashRequirement(t, lookErr == nil, "bubblewrap unavailable; canonical CI installs it before this suite")
	_, lookErr = exec.LookPath("python3")
	remoteBashRequirement(t, lookErr == nil, "python3 unavailable for the trusted launcher")
	remoteBashRequirement(t, nestedBwrapAvailable(), "nested bubblewrap/user namespace unavailable")
	remoteBashRequirement(t, remoteBashFixtureIdentityAvailable(), "restricted daemon fixture identity unavailable")
	remoteBashRequirement(t, sudoAvailable(), "root helper service requires root or passwordless sudo to spawn the dedicated host identity")
	gatewayBin := findReleaseBinary(t, "mpm-gateway")
	backendBin := findReleaseBinary(t, "mpm-mcp")

	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	// Go temp directories are 0700; the dedicated fixture identity must be
	// able to traverse the disposable root to reach the approved workspace.
	for p := root; p != "/" && p != "/tmp" && p != "."; p = filepath.Dir(p) {
		if err := os.Chmod(p, 0755); err != nil {
			t.Fatalf("chmod traversable fixture path %s: %v", p, err)
		}
	}
	workspace := filepath.Join(root, "gateway workspace")
	approved := filepath.Join(root, "approved workspace")
	releaseDir := filepath.Join(root, "disposable release")
	helperDir := filepath.Join(root, "helper")
	releaseBin := filepath.Join(releaseDir, "bin")
	releaseTrusted := filepath.Join(releaseDir, "trusted")
	for _, d := range []string{
		filepath.Join(workspace, "src", "db"), filepath.Join(workspace, "audit"),
		approved, releaseBin, releaseTrusted, helperDir,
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
	// The disposable approved workspace must be writable by the dedicated
	// fixture identity (daemon uid/gid 1) so host-observed ownership is real.
	if err := os.Chmod(approved, 0777); err != nil {
		t.Fatal(err)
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
	cfgDoc := map[string]interface{}{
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
			"worker_helper":       helperDir,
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
	}
	writeActivationJSON(t, configPath, cfgDoc)

	// The privileged helper service runs as root (via sudo in CI) against the
	// disposable host config and enforces the dedicated host-kernel identity.
	startRemoteBashHelper(t, gatewayBin, configPath, helperDir, os.Getuid(), os.Getgid())

	// Missing helper fail-closed proof: status and doctor must report a blocker
	// and never PASS on a namespace-only check.
	missingHelperDir := filepath.Join(root, "missing-helper")
	if err := os.Mkdir(missingHelperDir, 0700); err != nil {
		t.Fatal(err)
	}
	missingCfg := cloneMap(cfgDoc)
	missingCfg["remote_bash"].(map[string]interface{})["worker_helper"] = missingHelperDir
	missingConfigPath := filepath.Join(releaseDir, "gateway-missing-helper.json")
	writeActivationJSON(t, missingConfigPath, missingCfg)
	missOut := gatewayRemoteBashCLI(t, workspace, gatewayBin, missingConfigPath, "status", "--json")
	var missDoc map[string]interface{}
	if err := json.Unmarshal([]byte(missOut), &missDoc); err != nil {
		t.Fatalf("decode missing-helper status: %v\n%s", err, missOut)
	}
	if missDoc["prerequisites_valid"] != false {
		t.Fatalf("status reported prerequisites_valid without helper: %s", missOut)
	}
	if !strings.Contains(missOut, "worker helper socket") || !strings.Contains(missOut, "identity:") {
		t.Fatalf("status blockers missing host identity helper failure: %s", missOut)
	}
	doctorCmd := exec.Command(gatewayBin, "doctor", "--config", missingConfigPath)
	doctorCmd.Env = append(isolatedChildEnv(workspace), "MPM_WORKSPACE="+workspace, "HOME="+workspace)
	doctorRaw, doctorErr := doctorCmd.CombinedOutput()
	if doctorErr == nil || !strings.Contains(string(doctorRaw), "remote_bash.prerequisites") ||
		!strings.Contains(string(doctorRaw), "FAIL") {
		t.Fatalf("doctor did not fail remote_bash.prerequisites without helper: err=%v\n%s", doctorErr, doctorRaw)
	}

	// Refusal of the gateway-service host uid as the dedicated identity: the
	// helper service itself refuses to start, and the config is fail-closed.
	badHelperDir := filepath.Join(root, "bad-helper")
	if err := os.Mkdir(badHelperDir, 0700); err != nil {
		t.Fatal(err)
	}
	badCfg := cloneMap(cfgDoc)
	badCfg["remote_bash"].(map[string]interface{})["identity"] = map[string]interface{}{
		"name": "mpm-remote-bash", "uid": os.Getuid(), "gid": os.Getgid(),
	}
	badCfg["remote_bash"].(map[string]interface{})["worker_helper"] = badHelperDir
	badConfigPath := filepath.Join(releaseDir, "gateway-host-uid-identity.json")
	writeActivationJSON(t, badConfigPath, badCfg)
	badHelper := helperCommand(gatewayBin, badConfigPath, os.Getuid(), os.Getgid())
	badHelper.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=/nonexistent"}
	badOut, badErr := badHelper.CombinedOutput()
	if badErr == nil || !strings.Contains(string(badOut), "dedicated identity") {
		t.Fatalf("helper accepted gateway host uid as dedicated identity: err=%v out=%s", badErr, badOut)
	}
	badDoctor := exec.Command(gatewayBin, "doctor", "--config", badConfigPath)
	badDoctor.Env = append(isolatedChildEnv(workspace), "MPM_WORKSPACE="+workspace, "HOME="+workspace)
	if out, err := badDoctor.CombinedOutput(); err == nil || !strings.Contains(string(out), "fall back") {
		t.Fatalf("doctor accepted gateway host uid as dedicated identity: err=%v out=%s", err, out)
	}

	// Local operator-only control, separate from local `mpm bash`.
	onOut := gatewayRemoteBashCLI(t, workspace, gatewayBin, configPath, "on", "--json")
	var onDoc map[string]interface{}
	if err := json.Unmarshal([]byte(onOut), &onDoc); err != nil || onDoc["enabled"] != true || onDoc["default_enabled"] != false || onDoc["prerequisites_valid"] != true {
		t.Fatalf("remote-bash on output = %q (%v)", onOut, err)
	}
	statusOut := gatewayRemoteBashCLI(t, workspace, gatewayBin, configPath, "status", "--json")
	var statusDoc map[string]interface{}
	if err := json.Unmarshal([]byte(statusOut), &statusDoc); err != nil || statusDoc["prerequisites_valid"] != true {
		t.Fatalf("remote-bash status with real helper = %q (%v)", statusOut, err)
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
		"command":   "id -u; id -g; printf 'ok-%s\\n' hidden; test ! -e /home/v/.mpm && echo nohome; touch /workspace/touched",
	})
	if isErr {
		sess.close(t)
		if strings.Contains(text, "isolation_unavailable") || strings.Contains(text, "identity_unavailable") {
			remoteBashRequirement(t, false, "nested isolation/host identity unavailable inside outer boundary: "+text)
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
	for _, want := range []string{"1\n1\n", "ok-hidden", "nohome"} {
		if !strings.Contains(output, want) {
			t.Fatalf("contained output missing %q: %q", want, output)
		}
	}
	touchedPath := filepath.Join(approved, "touched")
	touchedInfo, err := os.Lstat(touchedPath)
	if err != nil {
		t.Fatalf("approved workspace was not writable: %v", err)
	}
	touchedStat, ok := touchedInfo.Sys().(*syscall.Stat_t)
	if !ok || int(touchedStat.Uid) != 1 || int(touchedStat.Gid) != 1 {
		t.Fatalf("host-observed workspace file ownership = %+v, want dedicated uid/gid 1:1", touchedStat)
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

	// Explicit enable survives a gateway worker restart.
	sess.close(t)
	sess = start()
	text, isErr = sess.callTool(t, "omega_bash_run", map[string]interface{}{
		"workspace": "proj", "command": "echo restarted-ok",
	})
	if isErr || !strings.Contains(text, "restarted-ok") {
		sess.close(t)
		t.Fatalf("enabled state did not survive restart: %s", text)
	}

	// Active disable terminates a running command and its descendants in the
	// real host-identity sandbox.
	survived := filepath.Join(approved, "survived-disable")
	type toolReturn struct {
		text  string
		isErr bool
	}
	activeDone := make(chan toolReturn, 1)
	go func() {
		txt, e := sess.callTool(t, "omega_bash_run", map[string]interface{}{
			"workspace": "proj",
			"command":   "touch /workspace/active-start; (sleep 1; echo survived > /workspace/survived-disable) & sleep 30",
		})
		activeDone <- toolReturn{txt, e}
	}()
	activeStart := filepath.Join(approved, "active-start")
	activeDeadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(activeStart); err == nil {
			break
		}
		if time.Now().After(activeDeadline) {
			sess.close(t)
			t.Fatal("active command did not start before disable")
		}
		time.Sleep(20 * time.Millisecond)
	}
	offOut := gatewayRemoteBashCLI(t, workspace, gatewayBin, configPath, "off", "--json")
	var offDoc map[string]interface{}
	if err := json.Unmarshal([]byte(offOut), &offDoc); err != nil || offDoc["enabled"] != false {
		sess.close(t)
		t.Fatalf("remote-bash off output = %q (%v)", offOut, err)
	}
	select {
	case ret := <-activeDone:
		if ret.isErr || !strings.Contains(ret.text, `"outcome":"cancelled"`) || !strings.Contains(ret.text, `"reason":"disabled"`) {
			sess.close(t)
			t.Fatalf("active disable did not cancel running command: isErr=%v text=%s", ret.isErr, ret.text)
		}
	case <-time.After(6 * time.Second):
		sess.close(t)
		t.Fatal("active disable did not terminate running command")
	}
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(survived); !os.IsNotExist(err) {
		sess.close(t)
		t.Fatalf("descendant survived active disable: %v", err)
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

func cloneMap(in map[string]interface{}) map[string]interface{} {
	raw, _ := json.Marshal(in)
	var out map[string]interface{}
	_ = json.Unmarshal(raw, &out)
	return out
}
