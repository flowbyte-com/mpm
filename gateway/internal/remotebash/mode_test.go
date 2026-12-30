package remotebash

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
)

func TestModeDefaultSandboxAndControl(t *testing.T) {
	m, _ := newTestManager(t)
	ms, err := m.Mode()
	if err != nil || ms.Mode != ModeSandbox {
		t.Fatalf("default mode = %+v %v", ms, err)
	}
	if _, err := os.Stat(m.modePath()); !os.IsNotExist(err) {
		t.Fatalf("read-only mode read created mode state: %v", err)
	}
	status, err := m.Status()
	if err != nil {
		t.Fatal(err)
	}
	if status.Mode != ModeSandbox || !status.ModeValid || status.Effective != "disabled" {
		t.Fatalf("default status mode fields = %+v", status)
	}
	if status.ModeBlockers == nil || status.HomeTarget != nil {
		t.Fatalf("default mode blockers/home target = %+v", status)
	}
	if _, err := m.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	status, err = m.Status()
	if err != nil {
		t.Fatal(err)
	}
	if status.Effective != ModeSandbox {
		t.Fatalf("effective sandbox status = %+v", status)
	}
	if _, err := m.SetMode(ModeHome); !errors.Is(err, ErrHomeAccessUnavailable) {
		t.Fatalf("non-helper home mode error = %v", err)
	}
	if _, err := m.SetMode("root"); err == nil {
		t.Fatal("invalid mode accepted")
	}
	if _, err := m.SetMode(ModeSandbox); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(m.modePath())
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("mode file mode = %04o, want 0600", info.Mode().Perm())
	}
	ms, err = m.Mode()
	if err != nil || ms.Mode != ModeSandbox || ms.Version != ModeVersion || ms.UpdatedAt == 0 {
		t.Fatalf("persisted mode = %+v %v", ms, err)
	}
}

func TestModeInvalidStateFailsClosed(t *testing.T) {
	cases := map[string]string{
		"corrupt":       `{not-json`,
		"unknown-field": `{"version":1,"mode":"sandbox","extra":true}`,
		"bad-version":   `{"version":2,"mode":"sandbox"}`,
		"missing-ver":   `{"mode":"sandbox"}`,
		"bad-mode":      `{"version":1,"mode":"root"}`,
		"missing-mode":  `{"version":1}`,
		"trailing":      `{"version":1,"mode":"sandbox"} {}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			m, _ := newTestManager(t)
			if err := os.MkdirAll(m.stateDirPath(), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(m.modePath(), []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := m.Mode(); err == nil {
				t.Fatalf("invalid mode state accepted: %s", body)
			}
			status, err := m.Status()
			if err == nil || status.ModeValid || len(status.ModeBlockers) == 0 {
				t.Fatalf("invalid mode status = %+v %v", status, err)
			}
			if _, err := m.SetEnabled(true); err != nil {
				t.Fatal(err)
			}
			res, err := m.Run(context.Background(), RunRequest{Workspace: "proj", Command: "true"})
			if err == nil || res.Outcome != OutcomeRefused || res.Reason != ReasonStateInvalid {
				t.Fatalf("invalid mode run = %+v %v", res, err)
			}
		})
	}
	// Unsafe permissions are refused by mode/status/run.
	m, _ := newTestManager(t)
	if err := os.MkdirAll(m.stateDirPath(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.modePath(), []byte(`{"version":1,"mode":"sandbox"}`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(m.modePath(), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Mode(); err == nil {
		t.Fatal("insecure mode file accepted")
	}
	if err := validateStateStoreTrust(m.stateDirPath(), os.Geteuid()); err == nil {
		t.Fatal("state store trust accepted insecure mode.json")
	}
}

func TestHelperModeRefusalsAndHistoryModeStamp(t *testing.T) {
	// Invalid mode state fails closed before execution and records a refusal
	// without a fabricated mode stamp.
	hctx, ws, _ := newHelperRefusalContext(t, true)
	hctx.modeErr = errors.New("corrupt mode state")
	marker := filepath.Join(ws, "mode-invalid-marker")
	resp := helperRun(context.Background(), hctx, helperRequest{
		Version: helperProtocolVersion, Operation: "run", Workspace: "proj", Command: "touch " + marker,
	})
	if resp.OK || resp.Reason != ReasonStateInvalid || resp.ErrorKind != "state" || resp.Mode != "" {
		t.Fatalf("invalid mode helper run = %+v", resp)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("invalid mode executed command: %v", err)
	}
	entries, err := hctx.store.readHistory()
	if err != nil || len(entries) == 0 || entries[len(entries)-1].Mode != "" || entries[len(entries)-1].Reason != ReasonStateInvalid {
		t.Fatalf("invalid mode refusal history = %+v %v", entries, err)
	}

	// Valid home mode with an unavailable home target fails closed with
	// home_access_unavailable (never silently falls back to sandbox).
	hctx, ws, _ = newHelperRefusalContext(t, true)
	hctx.mode = ModeState{Version: ModeVersion, Mode: ModeHome}
	hctx.homeErr = errors.New("operator home path unavailable")
	marker = filepath.Join(ws, "home-unavailable-marker")
	resp = helperRun(context.Background(), hctx, helperRequest{
		Version: helperProtocolVersion, Operation: "run", Workspace: "proj", Command: "touch " + marker,
	})
	if resp.OK || resp.Reason != ReasonHomeAccessUnavailable || resp.ErrorKind != "home" || resp.Mode != ModeHome {
		t.Fatalf("home unavailable helper run = %+v", resp)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("home unavailable executed command: %v", err)
	}
	entries, err = hctx.store.readHistory()
	if err != nil || len(entries) == 0 || entries[len(entries)-1].Mode != ModeHome || entries[len(entries)-1].Reason != ReasonHomeAccessUnavailable {
		t.Fatalf("home refusal history = %+v %v", entries, err)
	}

	// Validate/probe fail closed and skip the probe when mode/home state is
	// invalid or the home target is unavailable.
	hctx, _, _ = newHelperRefusalContext(t, false)
	hctx.modeErr = errors.New("bad mode")
	probeCalls := 0
	hctx.probeFn = func(context.Context, *config.RemoteBash, string, config.RemoteBashLimits) helperResponse {
		probeCalls++
		return helperResponse{Version: helperProtocolVersion, OK: true, Kind: "probe", ProbeVerified: true}
	}
	resp = helperValidate(context.Background(), hctx, helperRequest{Version: helperProtocolVersion, Operation: "validate", Workspace: "proj"})
	if resp.OK || resp.Reason != ReasonStateInvalid || resp.ModeError == "" || probeCalls != 0 {
		t.Fatalf("validate invalid mode = %+v probeCalls=%d", resp, probeCalls)
	}
	hctx, _, _ = newHelperRefusalContext(t, false)
	hctx.mode = ModeState{Version: ModeVersion, Mode: ModeHome}
	hctx.homeErr = errors.New("no home")
	resp = helperValidate(context.Background(), hctx, helperRequest{Version: helperProtocolVersion, Operation: "validate", Workspace: "proj"})
	if resp.OK || resp.Reason != ReasonHomeAccessUnavailable || resp.Mode != ModeHome || resp.HomeValid || probeCalls != 0 {
		t.Fatalf("validate home unavailable = %+v probeCalls=%d", resp, probeCalls)
	}
}

func TestResolveHomeTarget(t *testing.T) {
	uid, gid := os.Getuid(), os.Getgid()
	if uid <= 0 || gid <= 0 {
		t.Skip("valid operator home target fixture requires a non-root test uid/gid")
	}
	base := t.TempDir()
	home := filepath.Join(base, "home")
	if err := os.Mkdir(home, 0755); err != nil {
		t.Fatal(err)
	}
	writePasswd := func(t *testing.T, line string) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "passwd")
		if err := os.WriteFile(p, []byte(line+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	rb := &config.RemoteBash{
		WorkerHelper: filepath.Join(base, "helper"),
		HistoryDir:   filepath.Join(base, "history"),
	}
	goodLine := fmt.Sprintf("operator:x:%d:%d::%s:/bin/bash", uid, gid, home)
	passwd := writePasswd(t, goodLine)
	target, err := resolveHomeTarget(uid, gid, passwd, rb)
	if err != nil || !target.Valid || target.Name != "operator" || target.UID != uid || target.GID != gid || target.Path != home {
		t.Fatalf("valid home target = %+v %v", target, err)
	}
	cases := []struct {
		name   string
		line   string
		uid    int
		gid    int
		rb     *config.RemoteBash
		wantIn string
	}{
		{"nologin", fmt.Sprintf("operator:x:%d:%d::%s:/usr/sbin/nologin", uid, gid, home), uid, gid, rb, "login account"},
		{"root-name", fmt.Sprintf("root:x:%d:%d::%s:/bin/bash", uid, gid, home), uid, gid, rb, "not allowed"},
		{"nobody-name", fmt.Sprintf("nobody:x:%d:%d::%s:/bin/bash", uid, gid, home), uid, gid, rb, "not allowed"},
		{"gid-mismatch", fmt.Sprintf("operator:x:%d:%d::%s:/bin/bash", uid, gid+1, home), uid, gid, rb, "does not match allowed gateway gid"},
		{"missing-account", goodLine, uid + 1, gid, rb, "does not exist"},
		{"wrong-owner", fmt.Sprintf("operator:x:%d:%d::%s:/bin/bash", uid+1, gid, home), uid + 1, gid, rb, "is owned by uid:gid"},
		{"missing-home", fmt.Sprintf("operator:x:%d:%d::%s:/bin/bash", uid, gid, filepath.Join(base, "missing")), uid, gid, rb, "unavailable"},
		{"root-home", fmt.Sprintf("operator:x:%d:%d::/:/bin/bash", uid, gid), uid, gid, rb, "not a real user home"},
		{"nonexistent-home", fmt.Sprintf("operator:x:%d:%d::/nonexistent:/bin/bash", uid, gid), uid, gid, rb, "not a real user home"},
		{"overlap-helper", goodLine, uid, gid, &config.RemoteBash{WorkerHelper: home, HistoryDir: filepath.Join(base, "history")}, "overlaps trusted/system path"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := resolveHomeTarget(tc.uid, tc.gid, writePasswd(t, tc.line), tc.rb)
			if err == nil || !strings.Contains(err.Error(), tc.wantIn) {
				t.Fatalf("resolveHomeTarget error = %v, want %q", err, tc.wantIn)
			}
		})
	}
	// Symlinked home is refused.
	link := filepath.Join(base, "homelink")
	if err := os.Symlink(home, link); err != nil {
		t.Fatal(err)
	}
	_, err = resolveHomeTarget(uid, gid, writePasswd(t, fmt.Sprintf("operator:x:%d:%d::%s:/bin/bash", uid, gid, link)), rb)
	if err == nil || !strings.Contains(err.Error(), "real non-symlink directory") {
		t.Fatalf("symlink home error = %v", err)
	}
}

func TestBuildHomeBwrapArgvAndSandboxUnchanged(t *testing.T) {
	base := t.TempDir()
	workspace := filepath.Join(base, "workspace")
	home := filepath.Join(base, "home")
	if err := os.Mkdir(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	lim := effectiveLimits(config.RemoteBashLimits{})
	id := config.RemoteBashIdentity{Name: "v", UID: 1000, GID: 1000}
	command := []string{"/usr/bin/bash", "-c", "echo hi"}
	homeArgv, err := buildHomeBwrapArgv("/usr/bin/bwrap", "/usr/bin/bash", id, workspace, home, lim, command)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(homeArgv, "\x00")
	for _, want := range []string{
		"--unshare-all", "--die-with-parent", "--clearenv", "--new-session",
		"--bind\x00" + workspace + "\x00/workspace",
		"--bind\x00" + home + "\x00" + home,
		"--chdir\x00" + home,
		"--setenv\x00HOME\x00" + home,
		"--uid\x001000", "--gid\x001000",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("home argv missing %q: %v", want, homeArgv)
		}
	}
	for _, forbidden := range []string{"/run", "/run/user", "/var/lib", "MPM_GATEWAY", "OPENAI", "--share-net"} {
		if strings.Contains(joined, forbidden) {
			t.Errorf("home argv exposes forbidden %q: %v", forbidden, homeArgv)
		}
	}
	sandboxArgv, err := buildBwrapArgv("/usr/bin/bwrap", "/usr/bin/bash", id, workspace, lim, command)
	if err != nil {
		t.Fatal(err)
	}
	sandboxJoined := strings.Join(sandboxArgv, "\x00")
	if strings.Contains(sandboxJoined, home) {
		t.Fatalf("sandbox argv exposes home path: %v", sandboxArgv)
	}
	if !strings.Contains(sandboxJoined, "--bind\x00"+workspace+"\x00/workspace") ||
		!strings.Contains(sandboxJoined, "--setenv\x00HOME\x00/workspace") ||
		!strings.Contains(sandboxJoined, "--chdir\x00/workspace") {
		t.Fatalf("sandbox argv drifted: %v", sandboxArgv)
	}
	if _, err := buildHomeBwrapArgv("/usr/bin/bwrap", "/usr/bin/bash", id, workspace, "relative/home", lim, command); err == nil {
		t.Fatal("relative home path accepted")
	}
}

func helperModeSocketFixture(t *testing.T, resp helperResponse) *Manager {
	t.Helper()
	m, _ := newTestManager(t)
	m.runner = helperRunner{}
	dir := filepath.Join(t.TempDir(), "helper")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(dir, helperSocketName), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.AcceptUnix()
			if err != nil {
				return
			}
			_, _ = bufio.NewReader(c).ReadBytes('\n')
			raw, _ := json.Marshal(resp)
			raw = append(raw, '\n')
			_, _ = c.Write(raw)
			_ = c.Close()
		}
	}()
	m.Config.WorkerHelper = dir
	return m
}

func TestHelperClientValidatesModeAndHomeEvidence(t *testing.T) {
	lim := config.RemoteBashLimits{DefaultTimeoutSeconds: 2, MaxTimeoutSeconds: 5, MaxOutputBytes: 1024, MaxCommandBytes: 100, MaxMemoryBytes: 16 << 20, MaxFileBytes: 1 << 20, MaxOpenFiles: 16}
	baseProbe := helperResponse{
		Version: helperProtocolVersion, OK: true, Kind: "probe", Enabled: true, ProbeVerified: true,
		Mode: ModeSandbox, ModeValid: true, HostUID: 4242, HostGID: 4242, FileUID: 4242, FileGID: 4242,
	}
	m := helperModeSocketFixture(t, baseProbe)
	if _, err := m.runner.Probe(context.Background(), m, m.Config.Identity, "proj", "/workspace", lim); err != nil {
		t.Fatalf("valid sandbox probe refused: %v", err)
	}
	bad := baseProbe
	bad.Mode = ""
	m = helperModeSocketFixture(t, bad)
	if _, err := m.runner.Probe(context.Background(), m, m.Config.Identity, "proj", "/workspace", lim); !errors.Is(err, ErrHostIdentityUnavailable) {
		t.Fatalf("omitted probe mode accepted: %v", err)
	}
	home := helperResponse{
		Version: helperProtocolVersion, OK: true, Kind: "probe", Enabled: true, ProbeVerified: true,
		Mode: ModeHome, ModeValid: true, HostUID: 1000, HostGID: 1000, FileUID: 1000, FileGID: 1000,
		HomeName: "v", HomeUID: 1000, HomeGID: 1000, HomePath: "/home/v", HomeValid: true,
	}
	m = helperModeSocketFixture(t, home)
	info, err := m.runner.Probe(context.Background(), m, m.Config.Identity, "proj", "/workspace", lim)
	if err != nil || info.Mode != ModeHome || info.HomeTarget == nil || info.HomeTarget.Path != "/home/v" {
		t.Fatalf("valid home probe = %+v %v", info, err)
	}
	badHome := home
	badHome.HomeUID = 1001
	m = helperModeSocketFixture(t, badHome)
	if _, err := m.runner.Probe(context.Background(), m, m.Config.Identity, "proj", "/workspace", lim); !errors.Is(err, ErrHomeAccessUnavailable) {
		t.Fatalf("inconsistent home probe accepted: %v", err)
	}
	hr := helperRunner{}
	badRunMode := helperResponse{Version: helperProtocolVersion, OK: true, Kind: "run", Mode: "root", Outcome: OutcomeSuccess}
	m = helperModeSocketFixture(t, badRunMode)
	if _, err := hr.RunAttempt(context.Background(), m, RunRequest{Workspace: "proj", Command: "true"}); err == nil {
		t.Fatal("run response with invalid mode accepted")
	}
	missingRunMode := helperResponse{Version: helperProtocolVersion, OK: true, Kind: "run", Outcome: OutcomeSuccess}
	m = helperModeSocketFixture(t, missingRunMode)
	if _, err := hr.RunAttempt(context.Background(), m, RunRequest{Workspace: "proj", Command: "true"}); err == nil {
		t.Fatal("run response without mode accepted")
	}
}

type failingHomeProbeRunner struct {
	err error
}

func (f failingHomeProbeRunner) Probe(ctx context.Context, m *Manager, id config.RemoteBashIdentity, workspaceLabel, workspacePath string, lim config.RemoteBashLimits) (ProbeInfo, error) {
	return ProbeInfo{
		Mode: ModeHome, ModeValid: true, ModeKnown: true,
		HomeTarget: &HomeTarget{Name: "operator", UID: 1000, GID: 1000, Path: "/home/operator", Valid: true},
	}, f.err
}

func (f failingHomeProbeRunner) Execute(ctx context.Context, m *Manager, id config.RemoteBashIdentity, workspaceLabel, workspacePath, command string, lim config.RemoteBashLimits, out *outputCapture) (sandboxExecResult, error) {
	return sandboxExecResult{}, f.err
}

func TestStatusDoesNotReportEffectiveHomeWhenProbeFails(t *testing.T) {
	m, _ := newTestManager(t)
	if _, err := m.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(m.stateDirPath(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.modePath(), []byte(`{"version":1,"mode":"home","updated_at":1798536475,"updated_at_rfc3339":"2026-12-29T10:00:00Z"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	m.runner = failingHomeProbeRunner{err: ErrHostIdentityUnavailable}
	status, err := m.Status()
	if err != nil {
		t.Fatal(err)
	}
	if !status.Enabled || status.Mode != ModeHome || !status.ModeValid {
		t.Fatalf("configured home mode state lost: %+v", status)
	}
	if status.PrerequisitesValid || status.IsolationProbeVerified {
		t.Fatalf("failed probe reported usable prerequisites: %+v", status)
	}
	if status.Effective != "disabled" {
		t.Fatalf("effective = %q, want disabled when prerequisites fail: %+v", status.Effective, status)
	}
	if len(status.PrerequisiteBlockers) == 0 {
		t.Fatalf("missing prerequisite blocker: %+v", status)
	}
	report := m.PrerequisiteReport()
	if report.Effective != "disabled" {
		t.Fatalf("prerequisite report effective = %q, want disabled", report.Effective)
	}
}

func TestHelperProbeScriptsUseModeAppropriateTarget(t *testing.T) {
	homeScript := helperProbeScript(ModeHome, "probe-name")
	if !strings.Contains(homeScript, `"$HOME/probe-name"`) || strings.Contains(homeScript, "/workspace/") {
		t.Fatalf("home probe script targets wrong path: %q", homeScript)
	}
	sandboxScript := helperProbeScript(ModeSandbox, "probe-name")
	if !strings.Contains(sandboxScript, "/workspace/probe-name") || strings.Contains(sandboxScript, "$HOME/") {
		t.Fatalf("sandbox probe script targets wrong path: %q", sandboxScript)
	}
	argv := []string{"/usr/bin/bwrap", "--tmpfs", "/tmp", "--chdir", "/workspace", "--uid", "1"}
	got := probeBwrapArgv(argv)
	if len(got) < 5 || got[3] != "--chdir" || got[4] != "/tmp" {
		t.Fatalf("probe bwrap argv did not move chdir to /tmp: %v", got)
	}
	if argv[4] != "/workspace" {
		t.Fatalf("probe bwrap helper mutated original argv: %v", argv)
	}
}

func TestWorkspaceProbeFailureIsDistinctDiagnostic(t *testing.T) {
	m := helperModeSocketFixture(t, helperResponse{
		Version: helperProtocolVersion, OK: false, Kind: "probe",
		Mode: ModeSandbox, ModeValid: true,
		ErrorKind: "workspace", Reason: ReasonIsolation,
		Error: "workspace probe file could not be created by the restricted identity",
	})
	report := m.PrerequisiteReport()
	if report.ProbeVerified || report.Effective != "disabled" {
		t.Fatalf("workspace probe failure reported usable access: %+v", report)
	}
	joined := strings.Join(report.Blockers, "\n")
	if !strings.Contains(joined, "workspace:") || !strings.Contains(joined, "workspace probe file could not be created") {
		t.Fatalf("workspace probe failure diagnostic not distinct: %v", report.Blockers)
	}
	if strings.Contains(joined, "identity:") {
		t.Fatalf("workspace write failure mislabeled as identity: %v", report.Blockers)
	}
}
