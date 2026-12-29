package release_acceptance_test

// gateway_remote_bash_test.go — real disposable candidate proof for issue
// #327 and the issue #330 privileged-helper hardening.
//
// Everything lives in a disposable temp release/workspace/config/audit tree
// and a root-owned disposable /tmp fixture created/removed with sudo; no live
// installation, database, service, credential or gateway config is read or
// modified. The test drives the built mpm-gateway CLI, the real sealed
// launcher/outer boundary, and the privileged host-identity helper service
// (started from a root-owned copy of the built binary via sudo when the test
// runner is not root) with a disposable approved workspace and the restricted
// daemon (uid/gid 1, nologin) fixture identity. The helper starts the nested
// sandbox under the real host-kernel daemon uid/gid and verifies host /proc
// identity and host-observed probe-file ownership. Under
// MPM_RELEASE_ACCEPTANCE_REQUIRE_HOST_HELPER=1 missing prerequisites FAIL
// rather than skip; the dedicated CI acceptance target sets that variable.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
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

func operatorHomeTargetAvailable() (int, int, string, bool) {
	uid, gid := os.Getuid(), os.Getgid()
	if uid <= 0 || gid <= 0 {
		return 0, 0, "", false
	}
	raw, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return 0, 0, "", false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		parts := strings.Split(line, ":")
		if len(parts) < 7 || parts[0] == "root" || parts[0] == "nobody" {
			continue
		}
		u, err1 := strconv.Atoi(parts[2])
		g, err2 := strconv.Atoi(parts[3])
		if err1 != nil || err2 != nil || u != uid || g != gid {
			continue
		}
		shell := parts[6]
		if strings.TrimSpace(shell) == "" || strings.HasSuffix(shell, "nologin") ||
			strings.HasSuffix(shell, "false") || strings.HasSuffix(shell, "sync") ||
			strings.HasSuffix(shell, "shutdown") || strings.HasSuffix(shell, "halt") {
			return 0, 0, "", false
		}
		home := parts[5]
		if home == "" || home == "/" || home == "/nonexistent" || !filepath.IsAbs(home) || filepath.Clean(home) != home {
			return 0, 0, "", false
		}
		st, err := os.Lstat(home)
		if err != nil || st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
			return 0, 0, "", false
		}
		stat, ok := st.Sys().(*syscall.Stat_t)
		if !ok || int(stat.Uid) != uid || int(stat.Gid) != gid {
			return 0, 0, "", false
		}
		if resolved, err := filepath.EvalSymlinks(home); err != nil || resolved != home {
			return 0, 0, "", false
		}
		return uid, gid, home, true
	}
	return 0, 0, "", false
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

func rootCommand(args ...string) *exec.Cmd {
	if os.Geteuid() == 0 {
		return exec.Command(args[0], args[1:]...)
	}
	return exec.Command("sudo", append([]string{"-n"}, args...)...)
}

func mustRoot(t *testing.T, args ...string) string {
	t.Helper()
	cmd := rootCommand(args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("root command %v failed: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func rootOwnedTempDir(t *testing.T, prefix string) string {
	t.Helper()
	if os.Geteuid() == 0 {
		dir, err := os.MkdirTemp("/tmp", prefix)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0755); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		return dir
	}
	dir := mustRoot(t, "mktemp", "-d", "/tmp/"+prefix+"-XXXXXX")
	_ = mustRoot(t, "chmod", "0755", dir)
	t.Cleanup(func() { _ = rootCommand("rm", "-rf", dir).Run() })
	return dir
}

func installRootBytes(t *testing.T, path string, data []byte, mode string) {
	t.Helper()
	tmp, err := os.CreateTemp("", "mpm-root-install-")
	if err != nil {
		t.Fatal(err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		t.Fatal(err)
	}
	if err := tmp.Close(); err != nil {
		t.Fatal(err)
	}
	_ = mustRoot(t, "install", "-o", "root", "-g", "root", "-m", mode, tmpName, path)
}

func installRootExecutable(t *testing.T, src, dst string) {
	t.Helper()
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	installRootBytes(t, dst, raw, "0755")
}

func installRootJSON(t *testing.T, path string, value interface{}) {
	t.Helper()
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	installRootBytes(t, path, append(raw, '\n'), "0644")
}

func rootReadFile(t *testing.T, path string) []byte {
	t.Helper()
	cmd := rootCommand("cat", path)
	raw, err := cmd.Output()
	if err != nil {
		t.Fatalf("root read %s failed: %v", path, err)
	}
	return raw
}

func rootStatLine(t *testing.T, path string) string {
	t.Helper()
	return mustRoot(t, "stat", "-c", "%u %g %a", path)
}

func rootPathExists(t *testing.T, path string) bool {
	t.Helper()
	return rootCommand("test", "-e", path).Run() == nil
}

func rootMkdir(t *testing.T, path string, mode string) {
	t.Helper()
	_ = mustRoot(t, "mkdir", "-m", mode, path)
}

func rootChmod(t *testing.T, path, mode string) {
	t.Helper()
	_ = mustRoot(t, "chmod", mode, path)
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

func stopRemoteBashHelper(t *testing.T, h *remoteBashHelper) {
	t.Helper()
	if h == nil || h.cmd == nil || h.cmd.Process == nil {
		return
	}
	select {
	case err := <-h.done:
		h.done <- err
		return
	default:
	}
	_ = syscall.Kill(-h.cmd.Process.Pid, syscall.SIGTERM)
	select {
	case err := <-h.done:
		h.done <- err
		return
	case <-time.After(3 * time.Second):
	}
	_ = syscall.Kill(-h.cmd.Process.Pid, syscall.SIGKILL)
	select {
	case err := <-h.done:
		h.done <- err
	case <-time.After(2 * time.Second):
	}
}

func gatewayRemoteBashCLI(t *testing.T, workspace, gatewayBin, configPath string, args ...string) string {
	t.Helper()
	out, err := gatewayRemoteBashCLIAllowErr(t, workspace, gatewayBin, configPath, args...)
	if err != nil {
		t.Fatalf("gateway remote-bash %v failed: %v\n%s", args, err, out)
	}
	return out
}

func gatewayRemoteBashCLIAllowErr(t *testing.T, workspace, gatewayBin, configPath string, args ...string) (string, error) {
	t.Helper()
	var cmd *exec.Cmd
	if os.Geteuid() == 0 {
		cmd = exec.Command(gatewayBin, append([]string{"remote-bash", "--config", configPath}, args...)...)
		cmd.Env = append(isolatedChildEnv(workspace), "MPM_WORKSPACE="+workspace, "HOME="+workspace)
	} else {
		sudoArgs := []string{"-n", "env", "MPM_WORKSPACE=" + workspace, "HOME=" + workspace, gatewayBin, "remote-bash", "--config", configPath}
		sudoArgs = append(sudoArgs, args...)
		cmd = exec.Command("sudo", sudoArgs...)
	}
	raw, err := cmd.CombinedOutput()
	return string(raw), err
}

type remoteBashHelperRequest struct {
	Version   int    `json:"version"`
	Operation string `json:"operation"`
	Workspace string `json:"workspace"`
	Command   string `json:"command,omitempty"`
}

type remoteBashHelperResponse struct {
	Version             int    `json:"version"`
	OK                  bool   `json:"ok"`
	Kind                string `json:"kind"`
	Enabled             bool   `json:"enabled"`
	Outcome             string `json:"outcome"`
	Reason              string `json:"reason"`
	AttemptID           string `json:"attempt_id"`
	Workspace           string `json:"workspace"`
	ErrorKind           string `json:"error_kind"`
	Error               string `json:"error"`
	StartedAtRFC3339    string `json:"started_at_rfc3339"`
	CompletedAtRFC3339  string `json:"completed_at_rfc3339"`
	DurationMs          int64  `json:"duration_ms"`
	Exited              bool   `json:"exited"`
	ExitCode            int    `json:"exit_code"`
	Output              string `json:"output"`
	OutputBytes         int64  `json:"output_bytes"`
	OutputTruncated     bool   `json:"output_truncated"`
	CommandRedacted     bool   `json:"command_redacted"`
	CommandTruncated    bool   `json:"command_truncated"`
	Cancelled           bool   `json:"cancelled"`
	TimedOut            bool   `json:"timed_out"`
	ProcessGroupCleaned bool   `json:"process_group_cleaned"`
	Mode                string `json:"mode"`
	ModeValid           bool   `json:"mode_valid"`
	ModeError           string `json:"mode_error"`
	HomeName            string `json:"home_name"`
	HomeUID             int    `json:"home_uid"`
	HomeGID             int    `json:"home_gid"`
	HomePath            string `json:"home_path"`
	HomeValid           bool   `json:"home_valid"`
	HomeError           string `json:"home_error"`
}

func callRemoteBashHelperSocket(t *testing.T, sock string, req remoteBashHelperRequest) remoteBashHelperResponse {
	t.Helper()
	conn, err := net.DialTimeout("unix", sock, 3*time.Second)
	if err != nil {
		t.Fatalf("dial helper socket %s: %v", sock, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(append(raw, '\n')); err != nil {
		t.Fatalf("write helper request: %v", err)
	}
	respRaw, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("read helper response: %v", err)
	}
	var resp remoteBashHelperResponse
	if err := json.Unmarshal(respRaw, &resp); err != nil {
		t.Fatalf("decode helper response %q: %v", respRaw, err)
	}
	return resp
}

func remoteBashHistoryEntries(t *testing.T, historyPath string) []map[string]interface{} {
	t.Helper()
	raw := rootReadFile(t, historyPath)
	var entries []map[string]interface{}
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatalf("decode helper history %q: %v", raw, err)
	}
	return entries
}

type remoteBashFixture struct {
	root             string
	workspace        string
	approved         string
	releaseDir       string
	releaseBin       string
	releaseTrusted   string
	launcherDst      string
	manifestPath     string
	auditPath        string
	dbPath           string
	helperRoot       string
	helperDir        string
	historyDir       string
	helperBin        string
	configPath       string
	missingHelperDir string
	missingConfig    string
	badConfig        string
	cfgDoc           map[string]interface{}
	helper           *remoteBashHelper
}

func setupRemoteBashFixture(t *testing.T) *remoteBashFixture {
	t.Helper()
	_, lookErr := exec.LookPath("bwrap")
	remoteBashRequirement(t, lookErr == nil, "bubblewrap unavailable; canonical CI installs it before this suite")
	_, lookErr = exec.LookPath("python3")
	remoteBashRequirement(t, lookErr == nil, "python3 unavailable for the trusted launcher")
	remoteBashRequirement(t, nestedBwrapAvailable(), "nested bubblewrap/user namespace unavailable")
	remoteBashRequirement(t, remoteBashFixtureIdentityAvailable(), "restricted daemon fixture identity unavailable")
	remoteBashRequirement(t, sudoAvailable(), "root helper service requires root or passwordless sudo to spawn the dedicated host identity")
	gatewayBin := findReleaseBinary(t, "mpm-gateway")
	backendBin := findReleaseBinary(t, "mpm-mcp")

	f := &remoteBashFixture{}
	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	f.root = root
	for p := root; p != "/" && p != "/tmp" && p != "."; p = filepath.Dir(p) {
		if err := os.Chmod(p, 0755); err != nil {
			t.Fatalf("chmod traversable fixture path %s: %v", p, err)
		}
	}
	f.workspace = filepath.Join(root, "gateway workspace")
	f.approved = filepath.Join(root, "approved workspace")
	f.releaseDir = filepath.Join(root, "disposable release")
	f.helperRoot = rootOwnedTempDir(t, "mpm-remote-bash-fixture")
	f.helperDir = filepath.Join(f.helperRoot, "helper")
	f.historyDir = filepath.Join(f.helperRoot, "history")
	f.helperBin = filepath.Join(f.helperRoot, "bin", "mpm-gateway")
	f.missingHelperDir = filepath.Join(f.helperRoot, "missing-helper")
	rootMkdir(t, filepath.Join(f.helperRoot, "bin"), "0755")
	rootMkdir(t, f.helperDir, "0755")
	rootMkdir(t, f.historyDir, "0700")
	rootMkdir(t, f.missingHelperDir, "0755")
	installRootExecutable(t, gatewayBin, f.helperBin)

	f.releaseBin = filepath.Join(f.releaseDir, "bin")
	f.releaseTrusted = filepath.Join(f.releaseDir, "trusted")
	for _, d := range []string{
		filepath.Join(f.workspace, "src", "db"), filepath.Join(f.workspace, "audit"),
		f.approved, f.releaseBin, f.releaseTrusted,
	} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if resolved, err := filepath.EvalSymlinks(f.workspace); err == nil {
		f.workspace = resolved
	}
	if resolved, err := filepath.EvalSymlinks(f.approved); err == nil {
		f.approved = resolved
	}
	if err := os.Chmod(f.approved, 0777); err != nil {
		t.Fatal(err)
	}
	f.dbPath = filepath.Join(f.workspace, "src", "db", "mpm.db")
	releaseGateway := filepath.Join(f.releaseBin, "mpm-gateway")
	releaseBackend := filepath.Join(f.releaseBin, "mpm-mcp")
	releaseGatewaySHA := copyActivationExecutable(t, gatewayBin, releaseGateway)
	releaseBackendSHA := copyActivationExecutable(t, backendBin, releaseBackend)
	f.launcherDst = filepath.Join(f.releaseTrusted, "launch-sandbox.py")
	launcherRaw, err := os.ReadFile(filepath.Join("..", "gateway", "scripts", "launch-sandbox.py"))
	if err != nil {
		t.Fatalf("read trusted launcher: %v", err)
	}
	if err := os.WriteFile(f.launcherDst, launcherRaw, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(f.launcherDst, 0700); err != nil {
		t.Fatal(err)
	}
	f.manifestPath = filepath.Join(f.releaseDir, "launch-manifest.json")
	writeActivationJSON(t, f.manifestPath, map[string]interface{}{
		"pilot_root":     f.workspace,
		"gateway_binary": releaseGateway, "gateway_sha256": releaseGatewaySHA,
		"backend_binary": releaseBackend, "backend_sha256": releaseBackendSHA,
	})
	f.auditPath = filepath.Join(f.workspace, "audit", "gateway.log")
	f.cfgDoc = map[string]interface{}{
		"mode": "synthetic_pilot",
		"backend": map[string]interface{}{
			"binary": releaseBackend, "sha256": releaseBackendSHA,
			"workspace": f.workspace, "db_path": f.dbPath,
			"pilot_root": f.workspace, "session_id": "gw-remote-bash-release",
			"expose_all_tools": true,
		},
		"identity": map[string]interface{}{
			"agent_id": "omega", "project_id": gatewayFixtureProjectID, "address": "omega",
		},
		"permitted_operations": []string{"omega_bash_run"},
		"remote_bash": map[string]interface{}{
			"identity":            map[string]interface{}{"name": "daemon", "uid": 1, "gid": 1},
			"worker_helper":       f.helperDir,
			"history_dir":         f.historyDir,
			"approved_workspaces": []interface{}{map[string]interface{}{"name": "proj", "path": f.approved}},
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
		"audit":     map[string]interface{}{"path": f.auditPath},
		"isolation": map[string]interface{}{"backend": "bubblewrap"},
	}
	f.configPath = filepath.Join(f.helperRoot, "gateway.json")
	installRootJSON(t, f.configPath, f.cfgDoc)

	missingCfg := cloneMap(f.cfgDoc)
	missingCfg["remote_bash"].(map[string]interface{})["worker_helper"] = f.missingHelperDir
	f.missingConfig = filepath.Join(f.helperRoot, "gateway-missing-helper.json")
	installRootJSON(t, f.missingConfig, missingCfg)

	badCfg := cloneMap(f.cfgDoc)
	badCfg["remote_bash"].(map[string]interface{})["identity"] = map[string]interface{}{
		"name": "mpm-remote-bash", "uid": os.Getuid(), "gid": os.Getgid(),
	}
	f.badConfig = filepath.Join(f.helperRoot, "gateway-host-uid-identity.json")
	installRootJSON(t, f.badConfig, badCfg)

	f.helper = startRemoteBashHelper(t, f.helperBin, f.configPath, f.helperDir, os.Getuid(), os.Getgid())
	return f
}

func TestGatewayRemoteBashDurableHistoryLifecycle(t *testing.T) {
	f := setupRemoteBashFixture(t)
	historyPath := filepath.Join(f.historyDir, "history.json")
	stateDir := filepath.Join(f.helperDir, "state")
	statePath := filepath.Join(stateDir, "state.json")

	// Disabled readiness must be truthful: status/doctor only report verified
	// prerequisites after the real host-identity/isolation/ownership probe.
	disabledStatus := gatewayRemoteBashCLI(t, f.workspace, f.helperBin, f.configPath, "status", "--json")
	var disabledDoc map[string]interface{}
	if err := json.Unmarshal([]byte(disabledStatus), &disabledDoc); err != nil {
		t.Fatalf("decode disabled status: %v\n%s", err, disabledStatus)
	}
	if disabledDoc["enabled"] != false || disabledDoc["prerequisites_valid"] != true ||
		disabledDoc["isolation_probe_verified"] != true || disabledDoc["history_dir"] != f.historyDir {
		t.Fatalf("disabled status did not report verified safe readiness: %s", disabledStatus)
	}
	if rootPathExists(t, statePath) || rootPathExists(t, historyPath) {
		t.Fatalf("read-only disabled status created state or history files")
	}
	doctorCmd := exec.Command(findReleaseBinary(t, "mpm-gateway"), "doctor", "--config", f.configPath)
	doctorCmd.Env = append(isolatedChildEnv(f.workspace), "MPM_WORKSPACE="+f.workspace, "HOME="+f.workspace)
	doctorRaw, _ := doctorCmd.CombinedOutput()
	if !strings.Contains(string(doctorRaw), "CHECK remote_bash.prerequisites") ||
		!strings.Contains(string(doctorRaw), "isolation probe verified") ||
		strings.Contains(string(doctorRaw), "CHECK remote_bash.prerequisites FAIL") {
		t.Fatalf("disabled doctor did not truthfully report verified prerequisites: %s", doctorRaw)
	}
	if got := rootStatLine(t, f.historyDir); got != "0 0 700" {
		t.Fatalf("durable history dir owner/mode = %q, want root-owned 0700", got)
	}

	// Enable and create one durable history attempt, then verify permissions.
	if out := gatewayRemoteBashCLI(t, f.workspace, f.helperBin, f.configPath, "on", "--json"); !strings.Contains(out, `"enabled": true`) {
		t.Fatalf("enable failed: %s", out)
	}
	resp := callRemoteBashHelperSocket(t, filepath.Join(f.helperDir, "helper.sock"), remoteBashHelperRequest{
		Version: 2, Operation: "run", Workspace: "proj", Command: "echo before-state-loss",
	})
	if !resp.OK || resp.Outcome != "success" {
		t.Fatalf("pre-loss run failed: %+v", resp)
	}
	if got := rootStatLine(t, historyPath); got != "0 0 600" {
		t.Fatalf("durable history file owner/mode = %q, want root-owned 0600", got)
	}
	if got := rootStatLine(t, stateDir); got != "0 0 700" {
		t.Fatalf("volatile state dir owner/mode = %q, want root-owned 0700", got)
	}
	if got := rootStatLine(t, statePath); got != "0 0 600" {
		t.Fatalf("volatile state file owner/mode = %q, want root-owned 0600", got)
	}
	// Gateway service uid and the restricted identity are both non-root and
	// must not be able to read the root-only history path.
	if os.Geteuid() != 0 {
		if raw, err := os.ReadFile(historyPath); err == nil {
			t.Fatalf("gateway uid could read root-only history: %s", raw)
		}
	} else {
		probe := exec.Command("test", "!", "-r", historyPath)
		probe.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 1, Gid: 1}}
		if err := probe.Run(); err != nil {
			t.Fatal("restricted non-root uid could read root-only history")
		}
	}

	seedLossEntries := remoteBashHistoryEntries(t, historyPath)
	if len(seedLossEntries) != 1 {
		t.Fatalf("pre-loss history entries = %d, want 1", len(seedLossEntries))
	}
	firstID, _ := seedLossEntries[0]["id"].(string)
	if firstID == "" {
		t.Fatalf("pre-loss history missing id: %+v", seedLossEntries[0])
	}

	// Simulate loss of volatile runtime authorization state (reboot clearing
	// /run) with helper restart; durable history must remain and authorization
	// must default off.
	stopRemoteBashHelper(t, f.helper)
	_ = mustRoot(t, "rm", "-rf", stateDir)
	if rootPathExists(t, statePath) {
		t.Fatal("volatile state dir removal did not remove state")
	}
	f.helper = startRemoteBashHelper(t, f.helperBin, f.configPath, f.helperDir, os.Getuid(), os.Getgid())
	retained := remoteBashHistoryEntries(t, historyPath)
	if len(retained) != 1 || retained[0]["id"] != firstID {
		t.Fatalf("durable history lost across volatile state loss: %+v", retained)
	}
	resp = callRemoteBashHelperSocket(t, filepath.Join(f.helperDir, "helper.sock"), remoteBashHelperRequest{
		Version: 2, Operation: "run", Workspace: "proj", Command: "touch /workspace/must-stay-off",
	})
	if resp.OK || resp.Reason != "disabled" {
		t.Fatalf("lost volatile state did not default off: %+v", resp)
	}
	if _, err := os.Stat(filepath.Join(f.approved, "must-stay-off")); !os.IsNotExist(err) {
		t.Fatalf("lost volatile state executed command: %v", err)
	}
	if entries := remoteBashHistoryEntries(t, historyPath); len(entries) != 2 || entries[0]["id"] != firstID {
		t.Fatalf("history not retained/recorded after state loss: %+v", entries)
	}
	if rootPathExists(t, stateDir) {
		t.Fatal("disabled refusal recreated volatile state dir")
	}
	disabledStatus = gatewayRemoteBashCLI(t, f.workspace, f.helperBin, f.configPath, "status", "--json")
	if err := json.Unmarshal([]byte(disabledStatus), &disabledDoc); err != nil {
		t.Fatalf("decode post-loss disabled status: %v\n%s", err, disabledStatus)
	}
	if disabledDoc["enabled"] != false || disabledDoc["prerequisites_valid"] != true ||
		disabledDoc["isolation_probe_verified"] != true || disabledDoc["history_count"] != float64(2) {
		t.Fatalf("post-state-loss disabled status untruthful: %s", disabledStatus)
	}

	// Re-enable; history continues accumulating in the durable directory.
	if out := gatewayRemoteBashCLI(t, f.workspace, f.helperBin, f.configPath, "on", "--json"); !strings.Contains(out, `"enabled": true`) {
		t.Fatalf("re-enable after state loss failed: %s", out)
	}
	resp = callRemoteBashHelperSocket(t, filepath.Join(f.helperDir, "helper.sock"), remoteBashHelperRequest{
		Version: 2, Operation: "run", Workspace: "proj", Command: "echo after-state-loss",
	})
	if !resp.OK || resp.Outcome != "success" {
		t.Fatalf("post-state-loss run failed: %+v", resp)
	}
	entries := remoteBashHistoryEntries(t, historyPath)
	if len(entries) != 3 || entries[0]["id"] != firstID {
		t.Fatalf("durable history did not accumulate across state loss: %+v", entries)
	}

	// Rotation: seed exactly the 1000-entry cap, then two more helper attempts
	// must keep the newest 1000 and drop only the oldest entries.
	rotated := make([]map[string]interface{}, 0, 1000)
	for i := 0; i < 1000; i++ {
		rotated = append(rotated, map[string]interface{}{
			"id": fmt.Sprintf("seed-%04d", i), "started_at": 1700000000 + i,
			"started_at_rfc3339": "2023-11-14T22:13:20Z", "duration_ms": 0,
			"outcome": "refused", "reason": "disabled", "workspace": "proj",
			"command": "true", "command_redacted": false, "command_truncated": false,
		})
	}
	installRootJSON(t, historyPath, rotated)
	rootChmod(t, historyPath, "0600")
	for i := 1; i <= 2; i++ {
		resp = callRemoteBashHelperSocket(t, filepath.Join(f.helperDir, "helper.sock"), remoteBashHelperRequest{
			Version: 2, Operation: "run", Workspace: "proj", Command: fmt.Sprintf("echo rotate-%d", i),
		})
		if !resp.OK || resp.Outcome != "success" {
			t.Fatalf("rotation run %d failed: %+v", i, resp)
		}
	}
	entries = remoteBashHistoryEntries(t, historyPath)
	if len(entries) != 1000 {
		t.Fatalf("rotated history length = %d, want 1000", len(entries))
	}
	if entries[0]["id"] != "seed-0002" {
		t.Fatalf("rotation did not drop exactly the two oldest entries: first=%v", entries[0]["id"])
	}
	if got := rootStatLine(t, historyPath); got != "0 0 600" {
		t.Fatalf("rotated history owner/mode = %q, want root-owned 0600", got)
	}
}

func TestGatewayRemoteBashCandidateOnOffRestartContainmentHistoryAndRedaction(t *testing.T) {
	f := setupRemoteBashFixture(t)

	// Missing helper fail-closed proof: status and doctor must report a blocker
	// and never PASS on a namespace-only check.
	missOut, missErr := gatewayRemoteBashCLIAllowErr(t, f.workspace, f.helperBin, f.missingConfig, "status", "--json")
	if missErr != nil {
		t.Fatalf("missing-helper status command failed unexpectedly: %v\n%s", missErr, missOut)
	}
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
	doctorCmd := exec.Command(findReleaseBinary(t, "mpm-gateway"), "doctor", "--config", f.missingConfig)
	doctorCmd.Env = append(isolatedChildEnv(f.workspace), "MPM_WORKSPACE="+f.workspace, "HOME="+f.workspace)
	doctorRaw, doctorErr := doctorCmd.CombinedOutput()
	if doctorErr == nil || !strings.Contains(string(doctorRaw), "remote_bash.prerequisites") ||
		!strings.Contains(string(doctorRaw), "FAIL") {
		t.Fatalf("doctor did not fail remote_bash.prerequisites without helper: err=%v\n%s", doctorErr, doctorRaw)
	}

	// Refusal of the gateway-service host uid as the dedicated identity: the
	// helper service itself refuses to start, and the config is fail-closed.
	badHelper := helperCommand(f.helperBin, f.badConfig, os.Getuid(), os.Getgid())
	badHelper.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=/nonexistent"}
	badOut, badErr := badHelper.CombinedOutput()
	if badErr == nil || !strings.Contains(string(badOut), "dedicated identity") {
		t.Fatalf("helper accepted gateway host uid as dedicated identity: err=%v out=%s", badErr, badOut)
	}
	badDoctor := exec.Command(findReleaseBinary(t, "mpm-gateway"), "doctor", "--config", f.badConfig)
	badDoctor.Env = append(isolatedChildEnv(f.workspace), "MPM_WORKSPACE="+f.workspace, "HOME="+f.workspace)
	if out, err := badDoctor.CombinedOutput(); err == nil || !strings.Contains(string(out), "fall back") {
		t.Fatalf("doctor accepted gateway host uid as dedicated identity: err=%v out=%s", err, out)
	}

	// Local operator-only control, separate from local `mpm bash`.
	onOut := gatewayRemoteBashCLI(t, f.workspace, f.helperBin, f.configPath, "on", "--json")
	var onDoc map[string]interface{}
	if err := json.Unmarshal([]byte(onOut), &onDoc); err != nil || onDoc["enabled"] != true || onDoc["default_enabled"] != false || onDoc["prerequisites_valid"] != true {
		t.Fatalf("remote-bash on output = %q (%v)", onOut, err)
	}
	statePath := filepath.Join(f.helperDir, "state", "state.json")
	if got := rootStatLine(t, statePath); got != "0 0 600" {
		t.Fatalf("operator state owner/mode = %q, want root-owned 0600", got)
	}
	statusOut := gatewayRemoteBashCLI(t, f.workspace, f.helperBin, f.configPath, "status", "--json")
	var statusDoc map[string]interface{}
	if err := json.Unmarshal([]byte(statusOut), &statusDoc); err != nil || statusDoc["prerequisites_valid"] != true {
		t.Fatalf("remote-bash status with real helper = %q (%v)", statusOut, err)
	}
	start := func() *gatewayLauncherSession {
		sess := startGatewayLauncherSession(t, f.workspace, f.launcherDst, f.manifestPath, f.configPath)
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
	touchedPath := filepath.Join(f.approved, "touched")
	touchedInfo, err := os.Lstat(touchedPath)
	if err != nil {
		t.Fatalf("approved workspace was not writable: %v", err)
	}
	touchedStat, ok := touchedInfo.Sys().(*syscall.Stat_t)
	if !ok || int(touchedStat.Uid) != 1 || int(touchedStat.Gid) != 1 {
		t.Fatalf("host-observed workspace file ownership = %+v, want dedicated uid/gid 1:1", touchedStat)
	}
	historyPath := filepath.Join(f.historyDir, "history.json")
	historyRaw := rootReadFile(t, historyPath)
	if strings.Contains(string(historyRaw), "ok-hidden") {
		t.Fatalf("output persisted in private history: %s", historyRaw)
	}
	if !strings.Contains(string(historyRaw), "id -u") {
		t.Fatalf("redacted command metadata missing from history: %s", historyRaw)
	}
	if got := rootStatLine(t, historyPath); got != "0 0 600" {
		t.Fatalf("history owner/mode = %q, want root-owned 0600", got)
	}
	if entries := remoteBashHistoryEntries(t, historyPath); len(entries) != 1 {
		t.Fatalf("one gateway attempt produced %d history entries (duplicate records?)", len(entries))
	}
	auditRaw, err := os.ReadFile(f.auditPath)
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
	if entries := remoteBashHistoryEntries(t, historyPath); len(entries) != 2 {
		t.Fatalf("second gateway attempt produced %d total history entries, want 2", len(entries))
	}

	// Active disable terminates a running command and its descendants in the
	// real host-identity sandbox.
	survived := filepath.Join(f.approved, "survived-disable")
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
	activeStart := filepath.Join(f.approved, "active-start")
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
	offOut := gatewayRemoteBashCLI(t, f.workspace, f.helperBin, f.configPath, "off", "--json")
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

func TestGatewayRemoteBashHelperHardeningAcceptance(t *testing.T) {
	f := setupRemoteBashFixture(t)
	// The home-mode kernel/isolation proof command is intentionally thorough;
	// raise only this disposable fixture's command bound within the hard max.
	wideCfg := cloneMap(f.cfgDoc)
	wideCfg["remote_bash"].(map[string]interface{})["limits"].(map[string]interface{})["max_command_bytes"] = 4096
	installRootJSON(t, f.configPath, wideCfg)
	sock := filepath.Join(f.helperDir, "helper.sock")
	historyPath := filepath.Join(f.historyDir, "history.json")
	statePath := filepath.Join(f.helperDir, "state", "state.json")

	// Default off: same-UID peer direct helper call is denied, cannot control
	// enablement, executes nothing and is recorded in protected history.
	marker := filepath.Join(f.approved, "direct-disabled-must-not-exist")
	resp := callRemoteBashHelperSocket(t, sock, remoteBashHelperRequest{
		Version: 2, Operation: "run", Workspace: "proj", Command: "touch /workspace/direct-disabled-must-not-exist",
	})
	if resp.OK || resp.Reason != "disabled" || resp.ErrorKind != "disabled" {
		t.Fatalf("direct disabled helper run not refused: %+v", resp)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("disabled direct helper call executed command: %v", err)
	}
	if entries := remoteBashHistoryEntries(t, historyPath); len(entries) != 1 || entries[0]["outcome"] != "refused" || entries[0]["reason"] != "disabled" {
		t.Fatalf("disabled refusal history = %+v", entries)
	}
	if got := rootStatLine(t, historyPath); got != "0 0 600" {
		t.Fatalf("helper history owner/mode = %q, want root-owned 0600", got)
	}
	ctrl := callRemoteBashHelperSocket(t, sock, remoteBashHelperRequest{Version: 2, Operation: "on", Workspace: "proj"})
	if ctrl.OK || ctrl.ErrorKind != "protocol" {
		t.Fatalf("same-UID peer could issue operator control operation: %+v", ctrl)
	}
	if rootPathExists(t, statePath) {
		t.Fatal("peer control operation created operator state")
	}
	val := callRemoteBashHelperSocket(t, sock, remoteBashHelperRequest{Version: 2, Operation: "validate", Workspace: "proj"})
	if !val.OK || val.Enabled {
		t.Fatalf("disabled validate response = %+v", val)
	}
	if entries := remoteBashHistoryEntries(t, historyPath); len(entries) != 1 {
		t.Fatalf("read-only validate changed history count: %d", len(entries))
	}

	// Operator enablement is root-only and stored under the trusted helper dir.
	onOut := gatewayRemoteBashCLI(t, f.workspace, f.helperBin, f.configPath, "on", "--json")
	var onDoc map[string]interface{}
	if err := json.Unmarshal([]byte(onOut), &onDoc); err != nil || onDoc["enabled"] != true || onDoc["prerequisites_valid"] != true {
		t.Fatalf("operator on failed: %q (%v)", onOut, err)
	}
	if got := rootStatLine(t, statePath); got != "0 0 600" {
		t.Fatalf("state owner/mode = %q, want root-owned 0600", got)
	}
	// Non-root local operator control must be refused.
	nonRootCmd := exec.Command("env", "MPM_WORKSPACE="+f.workspace, "HOME="+f.workspace,
		findReleaseBinary(t, "mpm-gateway"), "remote-bash", "--config", f.configPath, "off")
	nonRootCmd.Env = append(isolatedChildEnv(f.workspace), "MPM_WORKSPACE="+f.workspace, "HOME="+f.workspace)
	if out, err := nonRootCmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "root") {
		// If the test runner is itself root this negative control is not meaningful.
		if os.Geteuid() != 0 {
			t.Fatalf("non-root operator control not refused: err=%v out=%s", err, out)
		}
	}

	// Enabled direct same-UID peer runs are audited exactly once and redacted;
	// output is never persisted.
	before := len(remoteBashHistoryEntries(t, historyPath))
	resp = callRemoteBashHelperSocket(t, sock, remoteBashHelperRequest{
		Version: 2, Operation: "run", Workspace: "proj",
		Command: "id -u; id -g; printf 'direct-%s\\n' hidden",
	})
	if !resp.OK || resp.Outcome != "success" || resp.ExitCode != 0 ||
		!strings.Contains(resp.Output, "1\n1\n") || !strings.Contains(resp.Output, "direct-hidden") {
		t.Fatalf("enabled direct helper run = %+v", resp)
	}
	entries := remoteBashHistoryEntries(t, historyPath)
	if len(entries) != before+1 {
		t.Fatalf("onedirect run created %d entries, want +1", len(entries)-before)
	}
	raw := string(rootReadFile(t, historyPath))
	if strings.Contains(raw, "direct-hidden") {
		t.Fatalf("direct output persisted in helper history: %s", raw)
	}

	// Failure and timeout are recorded; secrets are redacted before persistence.
	resp = callRemoteBashHelperSocket(t, sock, remoteBashHelperRequest{
		Version: 2, Operation: "run", Workspace: "proj", Command: "exit 7",
	})
	if !resp.OK || resp.Outcome != "failed" || resp.ExitCode != 7 {
		t.Fatalf("failure result = %+v", resp)
	}
	if entries = remoteBashHistoryEntries(t, historyPath); len(entries) != before+2 || entries[len(entries)-1]["outcome"] != "failed" {
		t.Fatalf("failure history = %+v", entries)
	}
	timeoutCfg := cloneMap(f.cfgDoc)
	timeoutCfg["remote_bash"].(map[string]interface{})["limits"].(map[string]interface{})["default_timeout_seconds"] = 1
	timeoutCfg["remote_bash"].(map[string]interface{})["limits"].(map[string]interface{})["max_timeout_seconds"] = 2
	installRootJSON(t, f.configPath, timeoutCfg)
	t0 := time.Now()
	resp = callRemoteBashHelperSocket(t, sock, remoteBashHelperRequest{
		Version: 2, Operation: "run", Workspace: "proj", Command: "sleep 5",
	})
	installRootJSON(t, f.configPath, f.cfgDoc)
	if !resp.OK || resp.Outcome != "timeout" || resp.Reason != "timeout" {
		t.Fatalf("timeout result = %+v", resp)
	}
	if time.Since(t0) > 4*time.Second {
		t.Fatalf("helper timeout was not enforced promptly: %s", time.Since(t0))
	}
	if entries = remoteBashHistoryEntries(t, historyPath); len(entries) != before+3 || entries[len(entries)-1]["outcome"] != "timeout" {
		t.Fatalf("timeout history = %+v", entries)
	}
	secret := "sk-helperhardeningacceptancesecret123456"
	resp = callRemoteBashHelperSocket(t, sock, remoteBashHelperRequest{
		Version: 2, Operation: "run", Workspace: "proj", Command: "echo " + secret,
	})
	if !resp.OK || !resp.CommandRedacted {
		t.Fatalf("secret command result = %+v", resp)
	}
	if strings.Contains(string(rootReadFile(t, historyPath)), secret) {
		t.Fatal("secret stored in helper history")
	}

	// Peer cannot disable operator authority or bypass workspace approval.
	ctrl = callRemoteBashHelperSocket(t, sock, remoteBashHelperRequest{Version: 2, Operation: "off", Workspace: "proj"})
	if ctrl.OK || ctrl.ErrorKind != "protocol" {
		t.Fatalf("same-UID peer could disable/control helper: %+v", ctrl)
	}
	resp = callRemoteBashHelperSocket(t, sock, remoteBashHelperRequest{
		Version: 2, Operation: "run", Workspace: "other", Command: "touch /workspace/unapproved-marker",
	})
	if resp.OK || resp.Reason != "workspace_not_approved" {
		t.Fatalf("unapproved workspace not refused: %+v", resp)
	}
	if _, err := os.Stat(filepath.Join(f.approved, "unapproved-marker")); !os.IsNotExist(err) {
		t.Fatalf("unapproved workspace command executed: %v", err)
	}

	// Active disable cancels a direct peer run and descendants.
	directDone := make(chan remoteBashHelperResponse, 1)
	go func() {
		directDone <- callRemoteBashHelperSocket(t, sock, remoteBashHelperRequest{
			Version: 2, Operation: "run", Workspace: "proj",
			Command: "touch /workspace/direct-active-start; (sleep 1; echo survived > /workspace/direct-survived-disable) & sleep 30",
		})
	}()
	startPath := filepath.Join(f.approved, "direct-active-start")
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(startPath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("direct active command did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = gatewayRemoteBashCLI(t, f.workspace, f.helperBin, f.configPath, "off", "--json")
	select {
	case resp = <-directDone:
		if !resp.OK || resp.Outcome != "cancelled" || resp.Reason != "disabled" {
			t.Fatalf("direct active disable result = %+v", resp)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("direct active disable did not terminate helper command")
	}
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(f.approved, "direct-survived-disable")); !os.IsNotExist(err) {
		t.Fatalf("direct descendant survived disable: %v", err)
	}
	resp = callRemoteBashHelperSocket(t, sock, remoteBashHelperRequest{
		Version: 2, Operation: "run", Workspace: "proj", Command: "touch /workspace/off-marker",
	})
	if resp.OK || resp.Reason != "disabled" {
		t.Fatalf("disabled direct run not refused: %+v", resp)
	}

	// Trusted prerequisites: unsafe ownership/modes/substitution fail closed
	// consistently in execution, status and doctor.
	_ = gatewayRemoteBashCLI(t, f.workspace, f.helperBin, f.configPath, "on", "--json")
	doctorFail := func(label string) {
		cmd := exec.Command(findReleaseBinary(t, "mpm-gateway"), "doctor", "--config", f.configPath)
		cmd.Env = append(isolatedChildEnv(f.workspace), "MPM_WORKSPACE="+f.workspace, "HOME="+f.workspace)
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), "remote_bash.prerequisites") || !strings.Contains(string(out), "FAIL") {
			t.Fatalf("%s: doctor did not FAIL remote_bash.prerequisites: err=%v\n%s", label, err, out)
		}
	}
	statusFails := func(label string) {
		out, err := gatewayRemoteBashCLIAllowErr(t, f.workspace, f.helperBin, f.configPath, "status", "--json")
		if err == nil {
			var doc map[string]interface{}
			if json.Unmarshal([]byte(out), &doc) == nil && doc["prerequisites_valid"] == true {
				t.Fatalf("%s: status reported prerequisites_valid=true: %s", label, out)
			}
		}
	}
	// History mode tampering.
	rootChmod(t, historyPath, "0644")
	marker = filepath.Join(f.approved, "audit-trust-marker")
	resp = callRemoteBashHelperSocket(t, sock, remoteBashHelperRequest{
		Version: 2, Operation: "run", Workspace: "proj", Command: "touch /workspace/audit-trust-marker",
	})
	if resp.OK || resp.ErrorKind == "" {
		t.Fatalf("unsafe history accepted: %+v", resp)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("unsafe history executed command: %v", err)
	}
	statusFails("history mode")
	doctorFail("history mode")
	rootChmod(t, historyPath, "0600")

	// State mode tampering.
	rootChmod(t, statePath, "0644")
	resp = callRemoteBashHelperSocket(t, sock, remoteBashHelperRequest{
		Version: 2, Operation: "run", Workspace: "proj", Command: "touch /workspace/state-trust-marker",
	})
	if resp.OK || resp.ErrorKind == "" {
		t.Fatalf("unsafe state accepted: %+v", resp)
	}
	if _, err := os.Stat(filepath.Join(f.approved, "state-trust-marker")); !os.IsNotExist(err) {
		t.Fatalf("unsafe state executed command: %v", err)
	}
	statusFails("state mode")
	doctorFail("state mode")
	rootChmod(t, statePath, "0600")

	// Config mode tampering.
	rootChmod(t, f.configPath, "0664")
	resp = callRemoteBashHelperSocket(t, sock, remoteBashHelperRequest{
		Version: 2, Operation: "run", Workspace: "proj", Command: "touch /workspace/config-trust-marker",
	})
	if resp.OK || resp.ErrorKind == "" {
		t.Fatalf("unsafe config accepted: %+v", resp)
	}
	if _, err := os.Stat(filepath.Join(f.approved, "config-trust-marker")); !os.IsNotExist(err) {
		t.Fatalf("unsafe config executed command: %v", err)
	}
	statusFails("config mode")
	doctorFail("config mode")
	rootChmod(t, f.configPath, "0644")

	// Socket/helper directory mode tampering.
	rootChmod(t, f.helperDir, "0777")
	resp = callRemoteBashHelperSocket(t, sock, remoteBashHelperRequest{
		Version: 2, Operation: "run", Workspace: "proj", Command: "touch /workspace/dir-trust-marker",
	})
	if resp.OK || resp.ErrorKind == "" {
		t.Fatalf("unsafe helper directory accepted: %+v", resp)
	}
	if _, err := os.Stat(filepath.Join(f.approved, "dir-trust-marker")); !os.IsNotExist(err) {
		t.Fatalf("unsafe helper directory executed command: %v", err)
	}
	statusFails("helper dir mode")
	doctorFail("helper dir mode")
	rootChmod(t, f.helperDir, "0755")

	// Helper binary and config ownership/parent-path substitution refusal.
	badBin := filepath.Join(f.helperRoot, "bad-bin-mpm-gateway")
	installRootExecutable(t, f.helperBin, badBin)
	_ = mustRoot(t, "chown", strconv.Itoa(os.Getuid())+":"+strconv.Itoa(os.Getgid()), badBin)
	badBinCmd := helperCommand(badBin, f.configPath, os.Getuid(), os.Getgid())
	badBinCmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=/nonexistent"}
	if out, err := badBinCmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "executable") {
		t.Fatalf("substituted helper binary not refused: err=%v out=%s", err, out)
	}
	badCfgPath := filepath.Join(f.helperRoot, "v-owned-config.json")
	installRootBytes(t, badCfgPath, rootReadFile(t, f.configPath), "0644")
	_ = mustRoot(t, "chown", strconv.Itoa(os.Getuid())+":"+strconv.Itoa(os.Getgid()), badCfgPath)
	badCfgCmd := helperCommand(f.helperBin, badCfgPath, os.Getuid(), os.Getgid())
	badCfgCmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=/nonexistent"}
	if out, err := badCfgCmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "trusted") {
		t.Fatalf("v-owned helper config not refused: err=%v out=%s", err, out)
	}
	substDir, err := os.MkdirTemp("", "mpm-v-owned-parent-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(substDir) })
	if err := os.Chmod(substDir, 0755); err != nil {
		t.Fatal(err)
	}
	substCfg := filepath.Join(substDir, "gateway.json")
	installRootBytes(t, substCfg, rootReadFile(t, f.configPath), "0644")
	substCmd := helperCommand(f.helperBin, substCfg, os.Getuid(), os.Getgid())
	substCmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=/nonexistent"}
	if out, err := substCmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "trusted parent") {
		t.Fatalf("substitutable parent path not refused: err=%v out=%s", err, out)
	}
}

func remoteBashKernelLines(t *testing.T, output string) map[string]string {
	t.Helper()
	lines := map[string]string{}
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if key, val, ok := strings.Cut(line, "="); ok {
			lines[key] = strings.TrimSpace(val)
		}
	}
	return lines
}

func assertKernelSandboxEvidence(t *testing.T, output string, wantUID, wantGID int) {
	t.Helper()
	fields := remoteBashKernelLines(t, output)
	for _, key := range []string{"NoNewPrivs", "CapEff", "Groups", "Uid", "Gid"} {
		if _, ok := fields[key]; !ok {
			t.Fatalf("kernel evidence missing %s: %s", key, output)
		}
	}
	if fields["NoNewPrivs"] != "1" {
		t.Fatalf("NoNewPrivs = %q, want 1", fields["NoNewPrivs"])
	}
	if strings.Trim(fields["CapEff"], "0") != "" {
		t.Fatalf("CapEff = %q, want all zero", fields["CapEff"])
	}
	if strings.TrimSpace(fields["Groups"]) != "" {
		t.Fatalf("Groups = %q, want empty", fields["Groups"])
	}
	for _, key := range []string{"Uid", "Gid"} {
		want := strconv.Itoa(wantUID)
		if key == "Gid" {
			want = strconv.Itoa(wantGID)
		}
		vals := strings.Fields(fields[key])
		if len(vals) < 4 {
			t.Fatalf("%s fields = %v", key, vals)
		}
		for _, v := range vals {
			if v != want {
				t.Fatalf("%s value %q != %q", key, v, want)
			}
		}
	}
	for _, key := range []string{"UIDMAP", "GIDMAP"} {
		if !strings.Contains(output, key) {
			t.Fatalf("map separator %s missing: %s", key, output)
		}
	}
	uidMap := strings.Split(strings.TrimSpace(strings.Split(strings.SplitN(output, "UIDMAP", 2)[1], "GIDMAP")[0]), "\n")
	gidSection := strings.SplitN(strings.SplitN(output, "GIDMAP", 2)[1], "ENDMAP", 2)[0]
	gidMap := strings.Split(strings.TrimSpace(gidSection), "\n")
	if len(uidMap) != 1 || len(gidMap) != 1 {
		t.Fatalf("expected single-ID uid/gid maps, got uid=%v gid=%v", uidMap, gidMap)
	}
	for _, m := range []string{uidMap[0], gidMap[0]} {
		parts := strings.Fields(m)
		if len(parts) != 3 || parts[2] != "1" {
			t.Fatalf("uid/gid map is not single-ID: %q / %q", uidMap[0], gidMap[0])
		}
	}
}

func TestGatewayRemoteBashModeSandboxHomeSwitchAndFallbackAcceptance(t *testing.T) {
	uid, gid, home, ok := operatorHomeTargetAvailable()
	remoteBashRequirement(t, ok, "operator home target fixture unavailable for current uid/gid")
	f := setupRemoteBashFixture(t)
	sock := filepath.Join(f.helperDir, "helper.sock")
	historyPath := filepath.Join(f.historyDir, "history.json")
	stateDir := filepath.Join(f.helperDir, "state")
	modePath := filepath.Join(stateDir, "mode.json")

	// Default is disabled + sandbox (no mode file created by read-only status).
	statusOut := gatewayRemoteBashCLI(t, f.workspace, f.helperBin, f.configPath, "status", "--json")
	var statusDoc map[string]interface{}
	if err := json.Unmarshal([]byte(statusOut), &statusDoc); err != nil {
		t.Fatalf("decode default status: %v\n%s", err, statusOut)
	}
	if statusDoc["mode"] != "sandbox" || statusDoc["mode_valid"] != true || statusDoc["effective"] != "disabled" {
		t.Fatalf("default mode status = %s", statusOut)
	}
	if rootPathExists(t, modePath) {
		t.Fatal("read-only default status created mode state")
	}
	if out := gatewayRemoteBashCLI(t, f.workspace, f.helperBin, f.configPath, "on", "--json"); !strings.Contains(out, `"enabled": true`) {
		t.Fatalf("enable failed: %s", out)
	}

	// Sandbox default runs under the dedicated daemon 1:1 identity with
	// kernel no_new_privs/zero caps/no network/no home and is stamped sandbox.
	sandboxCmd := fmt.Sprintf(`id -u; id -g; sed -n 's/^NoNewPrivs:/NoNewPrivs=/p; s/^CapEff:/CapEff=/p; s/^Groups:/Groups=/p; s/^Uid:/Uid=/p; s/^Gid:/Gid=/p' /proc/self/status; echo UIDMAP; cat /proc/self/uid_map; echo GIDMAP; cat /proc/self/gid_map; echo ENDMAP; test ! -e %q && echo nohome; test ! -e /run/mpm-remote-bash-helper && echo norun; if /usr/bin/sudo -n id -u >/dev/null 2>&1; then echo SUDO_ELEVATED; else echo sudo-denied; fi; if timeout 2 /usr/bin/su -c 'id -u' >/dev/null 2>&1; then echo SU_ELEVATED; else echo su-denied; fi`, home)
	resp := callRemoteBashHelperSocket(t, sock, remoteBashHelperRequest{
		Version: 2, Operation: "run", Workspace: "proj", Command: sandboxCmd,
	})
	if !resp.OK || resp.Outcome != "success" || resp.Mode != "sandbox" {
		t.Fatalf("sandbox mode run = %+v", resp)
	}
	for _, want := range []string{"1\n1\n", "nohome", "norun", "sudo-denied", "su-denied"} {
		if !strings.Contains(resp.Output, want) {
			t.Fatalf("sandbox evidence missing %q: %s", want, resp.Output)
		}
	}
	for _, forbidden := range []string{"SUDO_ELEVATED", "SU_ELEVATED"} {
		if strings.Contains(resp.Output, forbidden) {
			t.Fatalf("sandbox elevation succeeded: %s", resp.Output)
		}
	}
	assertKernelSandboxEvidence(t, resp.Output, 1, 1)

	// Same-UID peer cannot change mode via the helper protocol; mode remains
	// sandbox and no control state is created.
	ctrl := callRemoteBashHelperSocket(t, sock, remoteBashHelperRequest{Version: 2, Operation: "mode", Workspace: "proj"})
	if ctrl.OK || ctrl.ErrorKind != "protocol" {
		t.Fatalf("same-UID peer issued mode control: %+v", ctrl)
	}
	oldProto := callRemoteBashHelperSocket(t, sock, remoteBashHelperRequest{Version: 1, Operation: "validate", Workspace: "proj"})
	if oldProto.OK || oldProto.ErrorKind != "protocol" {
		t.Fatalf("protocol v1 request accepted after v2 bump: %+v", oldProto)
	}

	// Mode home preflight validates the root-derived operator home target and
	// writes a root-owned 0600 mode stamp independent of enabled state.
	modeOut := gatewayRemoteBashCLI(t, f.workspace, f.helperBin, f.configPath, "mode", "home", "--json")
	var modeDoc map[string]interface{}
	if err := json.Unmarshal([]byte(modeOut), &modeDoc); err != nil {
		t.Fatalf("decode mode home: %v\n%s", err, modeOut)
	}
	if modeDoc["mode"] != "home" || modeDoc["mode_valid"] != true || modeDoc["effective"] != "home" {
		t.Fatalf("mode home output = %s", modeOut)
	}
	if !strings.Contains(modeOut, "credentials") {
		t.Fatalf("home mode output missing exposure warning: %s", modeOut)
	}
	if got := rootStatLine(t, modePath); got != "0 0 600" {
		t.Fatalf("mode file owner/mode = %q, want root-owned 0600", got)
	}
	if out := gatewayRemoteBashCLI(t, f.workspace, f.helperBin, f.configPath, "off", "--json"); !strings.Contains(out, `"effective": "disabled"`) || !strings.Contains(out, `"mode": "home"`) {
		t.Fatalf("off+home independence output = %s", out)
	}
	if out := gatewayRemoteBashCLI(t, f.workspace, f.helperBin, f.configPath, "on", "--json"); !strings.Contains(out, `"effective": "home"`) {
		t.Fatalf("on+home independence output = %s", out)
	}

	// Home mode runs under the validated operator UID/GID with HOME bound RW,
	// workspace still writable, single-ID maps/no_new_privs/zero caps and no
	// network //run//etc write/elevation.
	suffix := strconv.FormatInt(time.Now().UnixNano(), 10)
	homeMarker := filepath.Join(home, ".mpm-remote-bash-release-home-"+suffix)
	wsMarkerName := "home-workspace-touched-" + suffix
	wsMarker := filepath.Join(f.approved, wsMarkerName)
	t.Cleanup(func() { _ = os.Remove(homeMarker); _ = os.Remove(wsMarker) })
	// The fixture config pins the production 1024-byte command cap, so split
	// the home-mode privilege/isolation assertions into bounded commands and
	// check their combined evidence. Every assertion and the production limit
	// remain intact.
	runHome := func(cmd string) remoteBashHelperResponse {
		t.Helper()
		if len(cmd) > 1024 {
			t.Fatalf("home fixture command is %d bytes, exceeds the 1024-byte fixture command limit", len(cmd))
		}
		r := callRemoteBashHelperSocket(t, sock, remoteBashHelperRequest{
			Version: 2, Operation: "run", Workspace: "proj", Command: cmd,
		})
		if !r.OK || r.Outcome != "success" || r.Mode != "home" {
			t.Fatalf("home mode run = %+v output=%s", r, r.Output)
		}
		return r
	}
	homeIdentity := runHome(`id -u; id -g; echo HOME=$HOME; pwd; sed -n 's/^NoNewPrivs:/NoNewPrivs=/p; s/^CapEff:/CapEff=/p; s/^Groups:/Groups=/p; s/^Uid:/Uid=/p; s/^Gid:/Gid=/p' /proc/self/status; echo UIDMAP; cat /proc/self/uid_map; echo GIDMAP; cat /proc/self/gid_map; echo ENDMAP`)
	homeWrite := runHome(fmt.Sprintf(`umask 077; : > %q; stat -c 'HOME_OWNER %%u %%g' %q; touch /workspace/%s; if test -e /run/mpm-remote-bash-helper; then echo RUN_PRESENT; else echo norun; fi`, homeMarker, homeMarker, wsMarkerName))
	homeFilesystem := runHome(`if test -r /etc/shadow; then echo shadow-readable; else echo shadow-denied; fi; if touch /etc/mpm-home-must-not-write 2>/dev/null; then echo ETC_WRITABLE; else echo etc-ro; fi`)
	homeNetworkElevation := runHome(`if timeout 2 bash -c 'exec 3<>/dev/tcp/1.1.1.1/53' 2>/dev/null; then echo NET_OPEN; else echo net-denied; fi; if /usr/bin/sudo -n id -u >/dev/null 2>&1; then echo SUDO_ELEVATED; else echo sudo-denied; fi; if timeout 2 /usr/bin/su -c 'id -u' >/dev/null 2>&1; then echo SU_ELEVATED; else echo su-denied; fi`)
	homeOutput := homeIdentity.Output + homeWrite.Output + homeFilesystem.Output + homeNetworkElevation.Output
	if !strings.Contains(homeIdentity.Output, fmt.Sprintf("%d\n%d\n", uid, gid)) {
		t.Fatalf("home identity evidence = %+v", homeIdentity)
	}
	for _, want := range []string{
		"HOME=" + home, "HOME_OWNER " + strconv.Itoa(uid) + " " + strconv.Itoa(gid),
		"norun", "shadow-denied", "etc-ro", "net-denied", "sudo-denied", "su-denied",
	} {
		if !strings.Contains(homeOutput, want) {
			t.Fatalf("home evidence missing %q: %s", want, homeOutput)
		}
	}
	for _, forbidden := range []string{"RUN_PRESENT", "shadow-readable", "ETC_WRITABLE", "NET_OPEN", "SUDO_ELEVATED", "SU_ELEVATED"} {
		if strings.Contains(homeOutput, forbidden) {
			t.Fatalf("home isolation failed (%s): %s", forbidden, homeOutput)
		}
	}
	if pwdLineIndex := strings.Index(homeOutput, home); pwdLineIndex < 0 {
		t.Fatalf("home chdir not observed: %s", homeOutput)
	}
	assertKernelSandboxEvidence(t, homeOutput, uid, gid)
	homeInfo, err := os.Lstat(homeMarker)
	if err != nil {
		t.Fatalf("home write not observed: %v", err)
	}
	homeStat, ok := homeInfo.Sys().(*syscall.Stat_t)
	if !ok || int(homeStat.Uid) != uid || int(homeStat.Gid) != gid {
		t.Fatalf("home file owner = %+v, want %d:%d", homeStat, uid, gid)
	}
	wsInfo, err := os.Lstat(wsMarker)
	if err != nil {
		t.Fatalf("workspace write in home mode not observed: %v", err)
	}
	if st, ok := wsInfo.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != uid || int(st.Gid) != gid {
		t.Fatalf("home workspace file owner = %+v, want %d:%d", wsInfo.Sys(), uid, gid)
	}
	if entries := remoteBashHistoryEntries(t, historyPath); len(entries) == 0 || entries[len(entries)-1]["mode"] != "home" {
		t.Fatalf("history missing home mode stamp: %+v", entries)
	}

	// Mode survives a helper restart (volatile state preserved), and status
	// clearly identifies the effective mode and home target.
	stopRemoteBashHelper(t, f.helper)
	f.helper = startRemoteBashHelper(t, f.helperBin, f.configPath, f.helperDir, os.Getuid(), os.Getgid())
	restartDoc := map[string]interface{}{}
	if err := json.Unmarshal([]byte(gatewayRemoteBashCLI(t, f.workspace, f.helperBin, f.configPath, "status", "--json")), &restartDoc); err != nil {
		t.Fatal(err)
	}
	if restartDoc["mode"] != "home" || restartDoc["effective"] != "home" || restartDoc["mode_valid"] != true {
		t.Fatalf("mode home did not survive helper restart: %+v", restartDoc)
	}
	if ht, ok := restartDoc["home_target"].(map[string]interface{}); !ok || ht["path"] != home || int(ht["uid"].(float64)) != uid || ht["valid"] != true {
		t.Fatalf("home target status = %+v", restartDoc["home_target"])
	}

	// Gateway omega_bash_run also uses home mode and gateway audit records the
	// bounded mode metadata without command/output.
	sess := startGatewayLauncherSession(t, f.workspace, f.launcherDst, f.manifestPath, f.configPath)
	sess.request(t, "initialize", map[string]interface{}{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]interface{}{},
		"clientInfo":      map[string]interface{}{"name": "release-remote-bash-mode", "version": "1"},
	})
	sess.notify(t, "notifications/initialized", map[string]interface{}{})
	text, isErr := sess.callTool(t, "omega_bash_run", map[string]interface{}{
		"workspace": "proj", "command": "echo gateway-home-hidden; id -u",
	})
	sess.close(t)
	if isErr || !strings.Contains(text, "gateway-home-hidden") || !strings.Contains(text, strconv.Itoa(uid)) {
		t.Fatalf("gateway home-mode run = isErr=%v text=%s", isErr, text)
	}
	auditRaw, err := os.ReadFile(f.auditPath)
	if err != nil {
		t.Fatal(err)
	}
	lastAudit := strings.TrimSpace(string(auditRaw))
	if !strings.Contains(lastAudit, `"outcome":"remote_bash_run"`) || !strings.Contains(lastAudit, `"mode":"home"`) {
		t.Fatalf("gateway audit missing bounded mode metadata: %s", lastAudit)
	}
	if strings.Contains(lastAudit, "gateway-home-hidden") || strings.Contains(lastAudit, "echo") {
		t.Fatalf("gateway audit leaked command/output: %s", lastAudit)
	}

	// Switching back to sandbox cancels an active home command and its
	// descendants with reason mode_changed; the next run is canonical sandbox.
	activeMarker := filepath.Join(home, ".mpm-remote-bash-active-"+suffix)
	survivedMarker := filepath.Join(home, ".mpm-remote-bash-survived-"+suffix)
	t.Cleanup(func() { _ = os.Remove(activeMarker); _ = os.Remove(survivedMarker) })
	activeDone := make(chan remoteBashHelperResponse, 1)
	go func() {
		activeDone <- callRemoteBashHelperSocket(t, sock, remoteBashHelperRequest{
			Version: 2, Operation: "run", Workspace: "proj",
			Command: fmt.Sprintf("touch %q; (sleep 1; echo survived > %q) & sleep 30", activeMarker, survivedMarker),
		})
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(activeMarker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("active home command did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = gatewayRemoteBashCLI(t, f.workspace, f.helperBin, f.configPath, "mode", "sandbox", "--json")
	select {
	case resp = <-activeDone:
		if !resp.OK || resp.Outcome != "cancelled" || resp.Reason != "mode_changed" {
			t.Fatalf("mode-switch cancellation = %+v", resp)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("mode switch did not cancel active command")
	}
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(survivedMarker); !os.IsNotExist(err) {
		t.Fatalf("home descendant survived mode switch: %v", err)
	}
	resp = callRemoteBashHelperSocket(t, sock, remoteBashHelperRequest{
		Version: 2, Operation: "run", Workspace: "proj", Command: fmt.Sprintf("id -u; id -g; test ! -e %q && echo nohome", home),
	})
	if !resp.OK || resp.Outcome != "success" || resp.Mode != "sandbox" || !strings.Contains(resp.Output, "1\n1\n") || !strings.Contains(resp.Output, "nohome") {
		t.Fatalf("sandbox after mode switch = %+v", resp)
	}

	// Invalid mode state fails closed for status/run with no sandbox fallback;
	// removing the volatile state resets to disabled + sandbox default.
	badMode := map[string]interface{}{"version": 1, "mode": "bogus"}
	installRootJSON(t, modePath, badMode)
	rootChmod(t, modePath, "0600")
	badStatus, badErr := gatewayRemoteBashCLIAllowErr(t, f.workspace, f.helperBin, f.configPath, "status", "--json")
	if badErr == nil {
		t.Fatalf("invalid mode status succeeded: %s", badStatus)
	}
	var badDoc map[string]interface{}
	if err := json.Unmarshal([]byte(badStatus), &badDoc); err != nil || badDoc["mode_valid"] != false || badDoc["success"] != false {
		t.Fatalf("invalid mode status doc = %s (%v)", badStatus, err)
	}
	fallbackMarker := filepath.Join(f.approved, "must-not-fallback-"+suffix)
	resp = callRemoteBashHelperSocket(t, sock, remoteBashHelperRequest{
		Version: 2, Operation: "run", Workspace: "proj", Command: "touch /workspace/must-not-fallback-" + suffix,
	})
	if resp.OK || resp.Reason != "state_invalid" {
		t.Fatalf("invalid mode run did not fail closed: %+v", resp)
	}
	if _, err := os.Stat(fallbackMarker); !os.IsNotExist(err) {
		t.Fatalf("invalid mode fell back to sandbox execution: %v", err)
	}
	_ = mustRoot(t, "rm", "-rf", stateDir)
	resetOut := gatewayRemoteBashCLI(t, f.workspace, f.helperBin, f.configPath, "status", "--json")
	var resetDoc map[string]interface{}
	if err := json.Unmarshal([]byte(resetOut), &resetDoc); err != nil {
		t.Fatalf("reset status decode: %v\n%s", err, resetOut)
	}
	if resetDoc["enabled"] != false || resetDoc["mode"] != "sandbox" || resetDoc["effective"] != "disabled" || resetDoc["mode_valid"] != true {
		t.Fatalf("volatile state reset did not default off+sandbox: %s", resetOut)
	}
}

func cloneMap(in map[string]interface{}) map[string]interface{} {
	raw, _ := json.Marshal(in)
	var out map[string]interface{}
	_ = json.Unmarshal(raw, &out)
	return out
}

// TestGatewayRemoteBashHomeModeDedicatedWorkspaceAcceptance reproduces the
// live issue #390 setup with a disposable real privileged helper and nested
// bubblewrap: the approved workspace is owned by the dedicated sandbox
// identity (1:1, mode 0700), while home mode must run under the distinct
// operator home identity (from passwd) and use only that home directory.
func TestGatewayRemoteBashHomeModeDedicatedWorkspaceAcceptance(t *testing.T) {
	uid, gid, home, ok := operatorHomeTargetAvailable()
	remoteBashRequirement(t, ok, "operator home target fixture unavailable for current uid/gid")
	f := setupRemoteBashFixture(t)
	sock := filepath.Join(f.helperDir, "helper.sock")
	historyPath := filepath.Join(f.historyDir, "history.json")
	t.Cleanup(func() {
		_ = rootCommand("chown", strconv.Itoa(os.Getuid())+":"+strconv.Itoa(os.Getgid()), f.approved).Run()
		_ = rootCommand("chmod", "0777", f.approved).Run()
	})

	// Reproduce #390: the approved sandbox workspace belongs exclusively to
	// the dedicated sandbox identity, so the operator home identity cannot
	// write /workspace.
	_ = mustRoot(t, "chown", "1:1", f.approved)
	rootChmod(t, f.approved, "0700")

	if out := gatewayRemoteBashCLI(t, f.workspace, f.helperBin, f.configPath, "on", "--json"); !strings.Contains(out, `"enabled": true`) {
		t.Fatalf("enable failed: %s", out)
	}
	modeOut := gatewayRemoteBashCLI(t, f.workspace, f.helperBin, f.configPath, "mode", "home", "--json")
	var modeDoc map[string]interface{}
	if err := json.Unmarshal([]byte(modeOut), &modeDoc); err != nil {
		t.Fatalf("decode mode home: %v\n%s", err, modeOut)
	}
	if modeDoc["mode"] != "home" || modeDoc["mode_valid"] != true || modeDoc["effective"] != "home" ||
		modeDoc["prerequisites_valid"] != true || modeDoc["isolation_probe_verified"] != true {
		t.Fatalf("home mode did not become usable with dedicated workspace: %s", modeOut)
	}
	statusOut := gatewayRemoteBashCLI(t, f.workspace, f.helperBin, f.configPath, "status", "--json")
	var statusDoc map[string]interface{}
	if err := json.Unmarshal([]byte(statusOut), &statusDoc); err != nil {
		t.Fatalf("decode home status: %v\n%s", err, statusOut)
	}
	if statusDoc["mode"] != "home" || statusDoc["effective"] != "home" || statusDoc["prerequisites_valid"] != true ||
		statusDoc["isolation_probe_verified"] != true {
		t.Fatalf("home status not usable: %s", statusOut)
	}
	if ht, ok := statusDoc["home_target"].(map[string]interface{}); !ok || ht["path"] != home ||
		int(ht["uid"].(float64)) != uid || int(ht["gid"].(float64)) != gid || ht["valid"] != true {
		t.Fatalf("home target status = %+v", statusDoc["home_target"])
	}
	doctorStatus := func(raw []byte, check string) string {
		t.Helper()
		for _, line := range strings.Split(string(raw), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 3 && fields[0] == "CHECK" && fields[1] == check {
				return fields[2]
			}
		}
		return ""
	}
	doctorOK := exec.Command(findReleaseBinary(t, "mpm-gateway"), "doctor", "--config", f.configPath)
	doctorOK.Env = append(isolatedChildEnv(f.workspace), "MPM_WORKSPACE="+f.workspace, "HOME="+f.workspace)
	doctorOKRaw, doctorOKErr := doctorOK.CombinedOutput()
	if doctorStatus(doctorOKRaw, "remote_bash.prerequisites") != "PASS" ||
		doctorStatus(doctorOKRaw, "remote_bash.mode") != "PASS" ||
		!strings.Contains(string(doctorOKRaw), "effective=home") ||
		strings.Contains(string(doctorOKRaw), "remote_bash.prerequisites FAIL") {
		t.Fatalf("doctor did not report usable home mode: err=%v\n%s", doctorOKErr, doctorOKRaw)
	}

	// Home mode: distinct identity, disposable home file create/read/modify/
	// remove, host-observed ownership, and no leftover probe artifacts.
	suffix := strconv.FormatInt(time.Now().UnixNano(), 10)
	homeFile := filepath.Join(home, ".mpm-remote-bash-home-regression-"+suffix)
	t.Cleanup(func() { _ = os.Remove(homeFile) })
	runHome := func(cmd string) remoteBashHelperResponse {
		t.Helper()
		if len(cmd) > 1024 {
			t.Fatalf("home command is %d bytes, exceeds fixture cap", len(cmd))
		}
		r := callRemoteBashHelperSocket(t, sock, remoteBashHelperRequest{
			Version: 2, Operation: "run", Workspace: "proj", Command: cmd,
		})
		if !r.OK || r.Outcome != "success" || r.Mode != "home" {
			t.Fatalf("home command failed: %+v output=%s", r, r.Output)
		}
		return r
	}
	create := runHome(fmt.Sprintf(`id -u; id -g; umask 077; printf 'first\n' > %q; stat -c 'HOME_OWNER %%u %%g %%a' %q; cat %q`, homeFile, homeFile, homeFile))
	if !strings.Contains(create.Output, strconv.Itoa(uid)+"\n"+strconv.Itoa(gid)+"\n") ||
		!strings.Contains(create.Output, fmt.Sprintf("HOME_OWNER %d %d 600", uid, gid)) ||
		!strings.Contains(create.Output, "first") {
		t.Fatalf("home create/read output = %s", create.Output)
	}
	info, err := os.Lstat(homeFile)
	if err != nil {
		t.Fatalf("host home file missing after create: %v", err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != uid || int(stat.Gid) != gid || info.Mode().Perm() != 0600 {
		t.Fatalf("home file host owner/mode = %+v %v, want %d:%d 0600", stat, info.Mode().Perm(), uid, gid)
	}
	if raw, err := os.ReadFile(homeFile); err != nil || string(raw) != "first\n" {
		t.Fatalf("home file host content after create = %q %v", raw, err)
	}
	modify := runHome(fmt.Sprintf(`printf 'second\n' >> %q; cat %q`, homeFile, homeFile))
	if !strings.Contains(modify.Output, "first") || !strings.Contains(modify.Output, "second") {
		t.Fatalf("home modify/read output = %s", modify.Output)
	}
	if raw, err := os.ReadFile(homeFile); err != nil || string(raw) != "first\nsecond\n" {
		t.Fatalf("home file host content after modify = %q %v", raw, err)
	}
	remove := runHome(fmt.Sprintf(`rm -- %q; test ! -e %q && echo home-removed`, homeFile, homeFile))
	if !strings.Contains(remove.Output, "home-removed") {
		t.Fatalf("home remove output = %s", remove.Output)
	}
	if _, err := os.Lstat(homeFile); !os.IsNotExist(err) {
		t.Fatalf("home file still present after remove: %v", err)
	}
	if matches, _ := filepath.Glob(filepath.Join(home, ".mpm-remote-bash-probe-*")); len(matches) != 0 {
		t.Fatalf("home probe left orphaned files: %v", matches)
	}

	// Switching back to sandbox restores the dedicated identity, workspace
	// ownership and home exclusion.
	_ = gatewayRemoteBashCLI(t, f.workspace, f.helperBin, f.configPath, "mode", "sandbox", "--json")
	sandbox := callRemoteBashHelperSocket(t, sock, remoteBashHelperRequest{
		Version: 2, Operation: "run", Workspace: "proj",
		Command: fmt.Sprintf(`id -u; id -g; test ! -e %q && echo nohome; touch /workspace/sandbox-ok; stat -c 'WS_OWNER %%u %%g' /workspace/sandbox-ok`, home),
	})
	if !sandbox.OK || sandbox.Outcome != "success" || sandbox.Mode != "sandbox" ||
		!strings.Contains(sandbox.Output, "1\n1\n") || !strings.Contains(sandbox.Output, "nohome") ||
		!strings.Contains(sandbox.Output, "WS_OWNER 1 1") {
		t.Fatalf("sandbox after home mode = %+v output=%s", sandbox, sandbox.Output)
	}
	if got := mustRoot(t, "stat", "-c", "%u %g", filepath.Join(f.approved, "sandbox-ok")); got != "1 1" {
		t.Fatalf("sandbox workspace file owner = %q, want 1:1", got)
	}

	statusFailure := func(label string, wantSubstrings ...string) map[string]interface{} {
		t.Helper()
		out, err := gatewayRemoteBashCLIAllowErr(t, f.workspace, f.helperBin, f.configPath, "status", "--json")
		if err != nil {
			t.Fatalf("%s: status command failed: %v\n%s", label, err, out)
		}
		var doc map[string]interface{}
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("%s: decode status: %v\n%s", label, err, out)
		}
		if doc["prerequisites_valid"] != false || doc["isolation_probe_verified"] != false || doc["effective"] != "disabled" || doc["mode_valid"] != true {
			t.Fatalf("%s: status reported usable access on failed probe: %s", label, out)
		}
		for _, want := range wantSubstrings {
			if !strings.Contains(out, want) {
				t.Fatalf("%s: status diagnostic missing %q: %s", label, want, out)
			}
		}
		cmd := exec.Command(findReleaseBinary(t, "mpm-gateway"), "doctor", "--config", f.configPath)
		cmd.Env = append(isolatedChildEnv(f.workspace), "MPM_WORKSPACE="+f.workspace, "HOME="+f.workspace)
		docOut, docErr := cmd.CombinedOutput()
		if doctorStatus(docOut, "remote_bash.prerequisites") != "FAIL" ||
			!strings.Contains(string(docOut), "effective=disabled") {
			t.Fatalf("%s: doctor did not fail usable prerequisite status: err=%v\n%s", label, docErr, docOut)
		}
		for _, want := range wantSubstrings {
			if !strings.Contains(string(docOut), want) {
				t.Fatalf("%s: doctor diagnostic missing %q: %s", label, want, docOut)
			}
		}
		return doc
	}
	probeLeftovers := func() string {
		return strings.TrimSpace(mustRoot(t, "find", f.approved, "-maxdepth", "1", "-name", ".mpm-remote-bash-probe-*", "-print"))
	}

	// Negative control: inaccessible workspace refuses execution and reports a
	// workspace diagnostic (not identity mismatch), with no orphan artifacts.
	rootChmod(t, f.approved, "0000")
	statusFailure("inaccessible workspace", "workspace probe file could not be created")
	refused := callRemoteBashHelperSocket(t, sock, remoteBashHelperRequest{
		Version: 2, Operation: "run", Workspace: "proj", Command: "touch /workspace/must-not-exist",
	})
	if refused.OK || refused.Outcome != "refused" || refused.Reason != "isolation_unavailable" || refused.ErrorKind != "workspace" {
		t.Fatalf("inaccessible workspace run = %+v", refused)
	}
	if rootPathExists(t, filepath.Join(f.approved, "must-not-exist")) {
		t.Fatal("command executed with inaccessible workspace")
	}
	if leftovers := probeLeftovers(); leftovers != "" {
		t.Fatalf("failed workspace probe left files: %s", leftovers)
	}

	// Negative control: wrong host-observed probe-file owner refuses and
	// removes the created probe file.
	_ = mustRoot(t, "chown", "0:0", f.approved)
	rootChmod(t, f.approved, "2777")
	statusFailure("wrong probe-file owner", "workspace probe file owner")
	if leftovers := probeLeftovers(); leftovers != "" {
		t.Fatalf("ownership-mismatch probe left files: %s", leftovers)
	}
	refused = callRemoteBashHelperSocket(t, sock, remoteBashHelperRequest{
		Version: 2, Operation: "run", Workspace: "proj", Command: "touch /workspace/owner-must-not-exist",
	})
	if refused.OK || refused.Outcome != "refused" || refused.ErrorKind != "workspace" {
		t.Fatalf("ownership-mismatch run = %+v", refused)
	}
	if rootPathExists(t, filepath.Join(f.approved, "owner-must-not-exist")) {
		t.Fatal("command executed after probe ownership mismatch")
	}
	_ = mustRoot(t, "chown", "1:1", f.approved)
	rootChmod(t, f.approved, "0700")

	// Negative control: inaccessible home in home mode refuses execution,
	// reports a home diagnostic, and does not leave probe artifacts.
	_ = gatewayRemoteBashCLI(t, f.workspace, f.helperBin, f.configPath, "mode", "home", "--json")
	homeInfo, err := os.Stat(home)
	if err != nil {
		t.Fatalf("stat operator home: %v", err)
	}
	originalHomeMode := homeInfo.Mode().Perm()
	if err := os.Chmod(home, 0555); err != nil {
		t.Fatalf("make operator home read-only: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(home, originalHomeMode) })
	statusFailure("inaccessible home", "home probe file could not be created")
	refused = callRemoteBashHelperSocket(t, sock, remoteBashHelperRequest{
		Version: 2, Operation: "run", Workspace: "proj", Command: "id -u",
	})
	if refused.OK || refused.Outcome != "refused" || refused.Reason != "home_access_unavailable" || refused.ErrorKind != "home" {
		t.Fatalf("inaccessible home run = %+v", refused)
	}
	if err := os.Chmod(home, originalHomeMode); err != nil {
		t.Fatalf("restore operator home mode: %v", err)
	}
	if matches, _ := filepath.Glob(filepath.Join(home, ".mpm-remote-bash-probe-*")); len(matches) != 0 {
		t.Fatalf("failed home probe left orphaned files: %v", matches)
	}
	if entries := remoteBashHistoryEntries(t, historyPath); len(entries) == 0 {
		t.Fatal("remote-bash history disappeared after failed probes")
	}
}
