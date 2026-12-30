package managed

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
	"github.com/flowbyte-com/mpm-gateway/internal/remotebash"
)

type fakeOmegaController struct {
	state           remotebash.State
	stateErr        error
	setErr          error
	disableErr      error
	failWhenEnabled bool
	base            remotebash.Status
	setCalls        []bool
	statusCalls     int
}

func (f *fakeOmegaController) State() (remotebash.State, error) {
	if f.stateErr != nil {
		return remotebash.State{}, f.stateErr
	}
	return f.state, nil
}

func (f *fakeOmegaController) SetEnabled(enabled bool) (remotebash.State, error) {
	f.setCalls = append(f.setCalls, enabled)
	if f.setErr != nil {
		return remotebash.State{}, f.setErr
	}
	if !enabled && f.disableErr != nil {
		return remotebash.State{}, f.disableErr
	}
	f.state = remotebash.State{Version: remotebash.StateVersion, Enabled: enabled}
	return f.state, nil
}

func (f *fakeOmegaController) Status() (remotebash.Status, error) {
	f.statusCalls++
	st := f.base
	if f.failWhenEnabled && f.state.Enabled {
		st.PrerequisitesValid = false
		st.PrerequisiteBlockers = []string{"probe: injected post-enable probe failure"}
		st.IsolationProbeVerified = false
	}
	st.Enabled = f.state.Enabled
	st.DefaultEnabled = false
	st.LocalOperatorControlOnly = true
	st.StateValid = f.stateErr == nil
	if f.stateErr != nil {
		st.Enabled = false
	}
	if st.ModeBlockers == nil {
		st.ModeBlockers = []string{}
	}
	if st.PrerequisiteBlockers == nil {
		st.PrerequisiteBlockers = []string{}
	}
	healthy := f.stateErr == nil && st.StateValid && st.ModeValid && len(st.ModeBlockers) == 0 &&
		st.PrerequisitesValid && st.IsolationProbeVerified
	if healthy && st.Enabled {
		st.Effective = st.Mode
	} else {
		st.Effective = "disabled"
	}
	if f.base.Mode == "" {
		st.Mode = remotebash.ModeSandbox
	}
	return st, f.stateErr
}

func healthyOmegaBase() remotebash.Status {
	return remotebash.Status{
		StateValid: true, Mode: remotebash.ModeSandbox, ModeValid: true,
		ModeBlockers: []string{}, PrerequisitesValid: true,
		PrerequisiteBlockers: []string{}, IsolationProbeVerified: true,
		HistoryCount: 0, WorkerHelper: "/run/mpm-remote-bash-helper",
		HistoryDir: "/var/lib/mpm-remote-bash-helper",
	}
}

func readyHelperStatus() RemoteBashHelperStatus {
	return RemoteBashHelperStatus{
		Configured: true, Ready: true, UnitPresent: true, UnitEnabled: true,
		ExecutablePresent: true, OmegaExecutablePresent: true, PolicyPresent: true, SocketPresent: true,
		Issues: []string{}, Actionable: []string{},
	}
}

func omegaFixture(t *testing.T) (cfgPath string, ctrl *fakeOmegaController, deps omegaDeps, out, errOut *bytes.Buffer) {
	t.Helper()
	base := t.TempDir()
	worker := filepath.Join(base, "helper")
	if err := os.MkdirAll(worker, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(base, 0755); err != nil {
		t.Fatal(err)
	}
	history := filepath.Join(base, "history")
	cfgPath, _ = helperPolicyConfig(t, worker, history)
	// helperPolicyConfig uses its own t.TempDir base for config; make its
	// parent chain traversable/trusted for current uid fixture.
	ctrl = &fakeOmegaController{base: healthyOmegaBase()}
	out, errOut = &bytes.Buffer{}, &bytes.Buffer{}
	helperReady := readyHelperStatus()
	deps = omegaDeps{
		euid:                0,
		trustedUID:          os.Geteuid(),
		canonicalPolicyPath: cfgPath,
		checkEntrypoint:     func() error { return nil },
		checkLocalAuthority: func() error { return nil },
		inspectHelper:       func(*config.Config) RemoteBashHelperStatus { return helperReady },
		newController:       func(*config.Config) omegaController { return ctrl },
		out:                 out,
		errOut:              errOut,
	}
	return cfgPath, ctrl, deps, out, errOut
}

func TestOmegaStatusDefaultOffReadyJSON(t *testing.T) {
	cfgPath, ctrl, deps, out, _ := omegaFixture(t)
	code := runOmega([]string{"status", "--json"}, deps)
	if code != 0 {
		t.Fatalf("status exit = %d, want 0; out=%s", code, out.String())
	}
	var doc map[string]interface{}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("decode status JSON: %v\n%s", err, out.String())
	}
	if doc["success"] != true || doc["enabled"] != false || doc["effective"] != "disabled" {
		t.Fatalf("default status = %s", out.String())
	}
	if doc["mode"] != "sandbox" || doc["mode_valid"] != true || doc["usable"] != false || doc["readiness"] != "disabled" {
		t.Fatalf("default readiness fields = %s", out.String())
	}
	if doc["config_path"] != cfgPath || doc["policy_path"] != cfgPath || doc["policy_matches_operator_config"] != true {
		t.Fatalf("canonical binding fields = %s", out.String())
	}
	if doc["helper_ready"] != true || doc["helper_lifecycle_required"] != true {
		t.Fatalf("helper lifecycle fields = %s", out.String())
	}
	if len(ctrl.setCalls) != 0 {
		t.Fatalf("status changed state: %v", ctrl.setCalls)
	}
}

func TestOmegaOnOffIdempotenceAndEffectiveMode(t *testing.T) {
	_, ctrl, deps, out, _ := omegaFixture(t)
	if code := runOmega([]string{"on", "--json"}, deps); code != 0 {
		t.Fatalf("on exit = %d: %s", code, out.String())
	}
	if len(ctrl.setCalls) != 1 || ctrl.setCalls[0] != true {
		t.Fatalf("on set calls = %v", ctrl.setCalls)
	}
	var doc map[string]interface{}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc["success"] != true || doc["enabled"] != true || doc["effective"] != "sandbox" || doc["usable"] != true || doc["readiness"] != "usable" {
		t.Fatalf("on output = %s", out.String())
	}

	out.Reset()
	if code := runOmega([]string{"on", "--json"}, deps); code != 0 {
		t.Fatalf("idempotent on exit = %d: %s", code, out.String())
	}
	if len(ctrl.setCalls) != 1 {
		t.Fatalf("idempotent on rewrote state: %v", ctrl.setCalls)
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc["success"] != true || doc["already_enabled"] != true || doc["usable"] != true {
		t.Fatalf("idempotent on output = %s", out.String())
	}

	out.Reset()
	if code := runOmega([]string{"off", "--json"}, deps); code != 0 {
		t.Fatalf("off exit = %d: %s", code, out.String())
	}
	if len(ctrl.setCalls) != 2 || ctrl.setCalls[1] != false {
		t.Fatalf("off set calls = %v", ctrl.setCalls)
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc["success"] != true || doc["enabled"] != false || doc["effective"] != "disabled" || doc["usable"] != false {
		t.Fatalf("off output = %s", out.String())
	}

	out.Reset()
	if code := runOmega([]string{"off", "--json"}, deps); code != 0 {
		t.Fatalf("idempotent off exit = %d: %s", code, out.String())
	}
	if len(ctrl.setCalls) != 2 {
		t.Fatalf("idempotent off rewrote state: %v", ctrl.setCalls)
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc["success"] != true || doc["already_disabled"] != true || doc["effective"] != "disabled" {
		t.Fatalf("idempotent off output = %s", out.String())
	}
}

func TestOmegaOnFailsClosedOnPrerequisitesModeAndHelperLifecycle(t *testing.T) {
	t.Run("prerequisites", func(t *testing.T) {
		_, ctrl, deps, out, _ := omegaFixture(t)
		ctrl.base.PrerequisitesValid = false
		ctrl.base.PrerequisiteBlockers = []string{"workspace \"pilot\" unavailable: no such file"}
		ctrl.base.IsolationProbeVerified = false
		code := runOmega([]string{"on", "--json"}, deps)
		if code == 0 {
			t.Fatalf("on accepted failed prerequisites: %s", out.String())
		}
		if len(ctrl.setCalls) != 0 {
			t.Fatalf("on changed state despite failed prerequisites: %v", ctrl.setCalls)
		}
		var doc map[string]interface{}
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		if doc["success"] != false || doc["enabled"] != false || doc["usable"] != false || doc["readiness"] != "not_ready" {
			t.Fatalf("on failure output = %s", out.String())
		}
		if !strings.Contains(out.String(), "workspace") {
			t.Fatalf("on failure missing blocker: %s", out.String())
		}
	})

	t.Run("invalid mode", func(t *testing.T) {
		_, ctrl, deps, out, _ := omegaFixture(t)
		ctrl.base.ModeValid = false
		ctrl.base.Mode = ""
		ctrl.base.ModeBlockers = []string{"mode: corrupt mode state"}
		if code := runOmega([]string{"on", "--json"}, deps); code == 0 {
			t.Fatalf("on accepted invalid mode: %s", out.String())
		}
		if len(ctrl.setCalls) != 0 {
			t.Fatalf("on enabled with invalid mode: %v", ctrl.setCalls)
		}
		if !strings.Contains(out.String(), "corrupt mode state") {
			t.Fatalf("invalid mode blocker missing: %s", out.String())
		}
	})

	t.Run("helper lifecycle", func(t *testing.T) {
		_, ctrl, deps, out, _ := omegaFixture(t)
		bad := readyHelperStatus()
		bad.Ready = false
		bad.OmegaExecutableStale = true
		bad.Issues = []string{"mpm-omega entrypoint is stale"}
		bad.Actionable = []string{"refresh the stable mpm-omega entrypoint from the verified release: sudo mpm gateway remote-bash provision"}
		deps.inspectHelper = func(*config.Config) RemoteBashHelperStatus { return bad }
		if code := runOmega([]string{"on", "--json"}, deps); code == 0 {
			t.Fatalf("on accepted stale helper: %s", out.String())
		}
		if len(ctrl.setCalls) != 0 {
			t.Fatalf("on enabled despite stale helper: %v", ctrl.setCalls)
		}
		for _, want := range []string{"stale", "refresh the stable mpm-omega"} {
			if !strings.Contains(out.String(), want) {
				t.Fatalf("helper failure missing %q: %s", want, out.String())
			}
		}
		// Status also fails closed with actionable helper remediation.
		out.Reset()
		if code := runOmega([]string{"status", "--json"}, deps); code == 0 {
			t.Fatalf("status reported success with stale helper: %s", out.String())
		}
		if !strings.Contains(out.String(), "helper_lifecycle") || !strings.Contains(out.String(), "mpm-omega entrypoint is stale") {
			t.Fatalf("status helper diagnostics = %s", out.String())
		}
	})
}

func TestOmegaOffWorksWithFailedPrerequisitesInvalidModeAndStaleHelper(t *testing.T) {
	_, ctrl, deps, out, _ := omegaFixture(t)
	ctrl.state = remotebash.State{Version: remotebash.StateVersion, Enabled: true}
	ctrl.base.PrerequisitesValid = false
	ctrl.base.PrerequisiteBlockers = []string{"identity: dedicated host identity unverified"}
	ctrl.base.IsolationProbeVerified = false
	ctrl.base.ModeValid = false
	ctrl.base.ModeBlockers = []string{"mode: corrupt mode state"}
	bad := readyHelperStatus()
	bad.Ready = false
	bad.Issues = []string{"helper binary is stale"}
	bad.Actionable = []string{"refresh the helper binary from the verified release: sudo mpm gateway remote-bash provision"}
	deps.inspectHelper = func(*config.Config) RemoteBashHelperStatus { return bad }

	code := runOmega([]string{"off", "--json"}, deps)
	if code != 0 {
		t.Fatalf("off failed with bad prerequisites/helper: %d %s", code, out.String())
	}
	if len(ctrl.setCalls) != 1 || ctrl.setCalls[0] != false {
		t.Fatalf("off set calls = %v", ctrl.setCalls)
	}
	var doc map[string]interface{}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc["success"] != true || doc["enabled"] != false || doc["effective"] != "disabled" || doc["usable"] != false {
		t.Fatalf("off output after failures = %s", out.String())
	}
}

func TestOmegaOffAbsentHelperWorkerDirIsSafeAlreadyDisabled(t *testing.T) {
	cfgPath, ctrl, deps, out, _ := omegaFixture(t)
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "missing-helper")
	cfg.RemoteBash.WorkerHelper = missing
	raw, _ := json.MarshalIndent(cfg, "", "  ")
	if err := os.WriteFile(cfgPath, append(raw, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	deps.inspectHelper = func(*config.Config) RemoteBashHelperStatus {
		return RemoteBashHelperStatus{Configured: true, Ready: false, Issues: []string{"worker helper socket missing"}}
	}
	code := runOmega([]string{"off", "--json"}, deps)
	if code != 0 {
		t.Fatalf("off with absent helper worker dir failed: %d %s", code, out.String())
	}
	if len(ctrl.setCalls) != 0 {
		t.Fatalf("off with absent worker dir attempted state write: %v", ctrl.setCalls)
	}
	var doc map[string]interface{}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc["success"] != true || doc["enabled"] != false || doc["already_disabled"] != true || doc["effective"] != "disabled" {
		t.Fatalf("off absent worker dir output = %s", out.String())
	}
}

func TestOmegaOffAndStatusWorkWhenRuntimePrerequisitesFail(t *testing.T) {
	t.Run("missing approved workspace", func(t *testing.T) {
		cfgPath, ctrl, deps, out, _ := omegaFixture(t)
		cfg, err := config.Load(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		missing := filepath.Join(t.TempDir(), "gone")
		cfg.RemoteBash.ApprovedWorkspaces = append(cfg.RemoteBash.ApprovedWorkspaces,
			config.RemoteBashWorkspace{Name: "gone", Path: missing})
		raw, _ := json.MarshalIndent(cfg, "", "  ")
		if err := os.WriteFile(cfgPath, append(raw, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
		ctrl.state = remotebash.State{Version: remotebash.StateVersion, Enabled: true}
		ctrl.base.PrerequisitesValid = false
		ctrl.base.PrerequisiteBlockers = []string{`workspace "gone" unavailable: no such file or directory`}
		ctrl.base.IsolationProbeVerified = false

		if code := runOmega([]string{"off", "--json"}, deps); code != 0 {
			t.Fatalf("off with missing workspace failed: %d %s", code, out.String())
		}
		if len(ctrl.setCalls) != 1 || ctrl.setCalls[0] != false {
			t.Fatalf("off set calls with missing workspace = %v", ctrl.setCalls)
		}
		var doc map[string]interface{}
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
			t.Fatalf("decode off: %v\n%s", err, out.String())
		}
		if doc["success"] != true || doc["enabled"] != false || doc["effective"] != "disabled" || doc["usable"] != false {
			t.Fatalf("off missing workspace output = %s", out.String())
		}

		out.Reset()
		before := len(ctrl.setCalls)
		if code := runOmega([]string{"status", "--json"}, deps); code == 0 {
			t.Fatalf("status reported success with missing workspace: %s", out.String())
		}
		if len(ctrl.setCalls) != before {
			t.Fatalf("status changed state with missing workspace: %v", ctrl.setCalls)
		}
		doc = nil
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
			t.Fatalf("decode status: %v\n%s", err, out.String())
		}
		if doc["ready"] != false || doc["usable"] != false || doc["effective"] != "disabled" || doc["readiness"] != "not_ready" {
			t.Fatalf("status missing workspace output = %s", out.String())
		}
		if !strings.Contains(out.String(), "gone") || !strings.Contains(out.String(), "canonical_config_error") {
			t.Fatalf("status missing workspace blockers = %s", out.String())
		}

		out.Reset()
		if code := runOmega([]string{"on", "--json"}, deps); code == 0 {
			t.Fatalf("on accepted missing workspace: %s", out.String())
		}
		if len(ctrl.setCalls) != before {
			t.Fatalf("on changed state with missing workspace: %v", ctrl.setCalls)
		}
	})

	t.Run("missing canonical config", func(t *testing.T) {
		cfgPath, ctrl, deps, out, _ := omegaFixture(t)
		cfg, err := config.Load(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		missing := filepath.Join(t.TempDir(), "missing-canonical.json")
		cfg.Managed.ConfigPath = missing
		raw, _ := json.MarshalIndent(cfg, "", "  ")
		if err := os.WriteFile(cfgPath, append(raw, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
		ctrl.state = remotebash.State{Version: remotebash.StateVersion, Enabled: true}

		if code := runOmega([]string{"off", "--json"}, deps); code != 0 {
			t.Fatalf("off with missing canonical config failed: %d %s", code, out.String())
		}
		if len(ctrl.setCalls) != 1 || ctrl.setCalls[0] != false {
			t.Fatalf("off set calls with missing canonical config = %v", ctrl.setCalls)
		}
		var doc map[string]interface{}
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
			t.Fatalf("decode off: %v\n%s", err, out.String())
		}
		if doc["success"] != true || doc["enabled"] != false || doc["effective"] != "disabled" || doc["usable"] != false {
			t.Fatalf("off missing canonical config output = %s", out.String())
		}
		if !strings.Contains(out.String(), "canonical operator config") || !strings.Contains(out.String(), "unavailable") {
			t.Fatalf("off missing canonical config diagnostic = %s", out.String())
		}

		before := len(ctrl.setCalls)
		out.Reset()
		if code := runOmega([]string{"on", "--json"}, deps); code == 0 {
			t.Fatalf("on accepted missing canonical config: %s", out.String())
		}
		if len(ctrl.setCalls) != before {
			t.Fatalf("on changed state with missing canonical config: %v", ctrl.setCalls)
		}
		if !strings.Contains(out.String(), "canonical operator config") {
			t.Fatalf("on missing canonical config diagnostic = %s", out.String())
		}

		out.Reset()
		if code := runOmega([]string{"status", "--json"}, deps); code == 0 {
			t.Fatalf("status reported success with missing canonical config: %s", out.String())
		}
		if len(ctrl.setCalls) != before {
			t.Fatalf("status changed state with missing canonical config: %v", ctrl.setCalls)
		}
		doc = nil
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
			t.Fatalf("decode status: %v\n%s", err, out.String())
		}
		if doc["ready"] != false || doc["usable"] != false || doc["effective"] != "disabled" || doc["readiness"] != "not_ready" {
			t.Fatalf("status missing canonical config output = %s", out.String())
		}
		if doc["canonical_config_error"] == nil ||
			!strings.Contains(fmt.Sprint(doc["canonical_config_error"]), "canonical operator config") {
			t.Fatalf("status missing canonical config error field = %s", out.String())
		}
	})
}

func TestOmegaOnPostEnableVerificationFailureRollsBackAndRecovers(t *testing.T) {
	_, ctrl, deps, out, _ := omegaFixture(t)
	ctrl.failWhenEnabled = true
	if code := runOmega([]string{"on", "--json"}, deps); code == 0 {
		t.Fatalf("on succeeded despite post-enable verification failure: %s", out.String())
	}
	if len(ctrl.setCalls) != 2 || ctrl.setCalls[0] != true || ctrl.setCalls[1] != false {
		t.Fatalf("on post-enable failure set calls = %v, want [true false]", ctrl.setCalls)
	}
	if ctrl.state.Enabled {
		t.Fatal("post-enable verification failure left enabled state on disk")
	}
	var doc map[string]interface{}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("decode failed on: %v\n%s", err, out.String())
	}
	if doc["success"] != false || doc["enabled"] != false || doc["usable"] != false {
		t.Fatalf("failed on output = %s", out.String())
	}
	if !strings.Contains(out.String(), "rolled back to disabled") {
		t.Fatalf("failed on rollback diagnostic = %s", out.String())
	}

	// Recovery: once the transient probe failure clears, on succeeds.
	ctrl.failWhenEnabled = false
	out.Reset()
	if code := runOmega([]string{"on", "--json"}, deps); code != 0 {
		t.Fatalf("on recovery failed: %d %s", code, out.String())
	}
	if !ctrl.state.Enabled {
		t.Fatal("recovered on did not enable state")
	}
	if len(ctrl.setCalls) != 3 || ctrl.setCalls[2] != true {
		t.Fatalf("recovery set calls = %v, want trailing true", ctrl.setCalls)
	}
	doc = nil
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc["success"] != true || doc["enabled"] != true || doc["usable"] != true || doc["readiness"] != "usable" {
		t.Fatalf("recovered on output = %s", out.String())
	}
}

func TestOmegaOnRollbackFailureReportedTruthfully(t *testing.T) {
	_, ctrl, deps, out, _ := omegaFixture(t)
	ctrl.failWhenEnabled = true
	ctrl.disableErr = errors.New("injected rollback failure")
	if code := runOmega([]string{"on", "--json"}, deps); code == 0 {
		t.Fatalf("on succeeded despite post-enable and rollback failure: %s", out.String())
	}
	if len(ctrl.setCalls) != 2 || ctrl.setCalls[0] != true || ctrl.setCalls[1] != false {
		t.Fatalf("set calls = %v, want [true false]", ctrl.setCalls)
	}
	var doc map[string]interface{}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("decode: %v\n%s", err, out.String())
	}
	if doc["success"] != false || doc["enabled"] != true {
		t.Fatalf("rollback failure output not truthful: %s", out.String())
	}
	if !strings.Contains(out.String(), "rollback to disabled FAILED") ||
		!strings.Contains(out.String(), "injected rollback failure") {
		t.Fatalf("rollback failure diagnostic = %s", out.String())
	}
}

func TestOmegaUnauthorizedAndInvalidInvocations(t *testing.T) {
	_, ctrl, deps, out, errOut := omegaFixture(t)

	deps.euid = 1000
	code := runOmega([]string{"on", "--json"}, deps)
	if code != 1 {
		t.Fatalf("non-root on exit = %d", code)
	}
	if !strings.Contains(out.String(), "requires root") || len(ctrl.setCalls) != 0 {
		t.Fatalf("non-root refusal = %s calls=%v", out.String(), ctrl.setCalls)
	}

	deps.euid = 0
	deps.checkEntrypoint = func() error { return errors.New("entrypoint is owned by uid 1000, not root") }
	out.Reset()
	if code := runOmega([]string{"status"}, deps); code != 1 {
		t.Fatalf("untrusted entrypoint exit = %d", code)
	}
	if !strings.Contains(errOut.String(), "root-owned non-writable trusted entrypoint") {
		t.Fatalf("untrusted entrypoint error = %s", errOut.String())
	}

	deps.checkEntrypoint = func() error { return nil }
	deps.checkLocalAuthority = func() error { return errors.New("effective uid 0 differs from real uid 1000") }
	out.Reset()
	errOut.Reset()
	if code := runOmega([]string{"off", "--json"}, deps); code != 1 {
		t.Fatalf("setuid/local authority refusal exit = %d", code)
	}
	if !strings.Contains(out.String(), "local operator authority required") || len(ctrl.setCalls) != 0 {
		t.Fatalf("local authority refusal = %s calls=%v", out.String(), ctrl.setCalls)
	}

	deps.checkLocalAuthority = func() error { return nil }
	for _, args := range [][]string{
		{}, {"enable"}, {"on", "extra"}, {"on", "--bogus"}, {"status", "--config"},
	} {
		errOut.Reset()
		if code := runOmega(args, deps); code != 2 {
			t.Fatalf("invalid args %v exit = %d, want 2; err=%s", args, code, errOut.String())
		}
	}
	out.Reset()
	if code := runOmega([]string{"--help"}, deps); code != 0 || !strings.Contains(out.String(), "sudo mpm-omega") {
		t.Fatalf("help exit=%d out=%s", code, out.String())
	}
}

func TestOmegaPolicyTrustAndCanonicalBinding(t *testing.T) {
	cfgPath, ctrl, deps, out, _ := omegaFixture(t)

	t.Run("user-writable policy refused", func(t *testing.T) {
		bad := cfgPath + ".writable"
		raw, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(bad, raw, 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(bad, 0644); err != nil {
			t.Fatal(err)
		}
		before := len(ctrl.setCalls)
		code := runOmega([]string{"on", "--config", bad, "--json"}, deps)
		if code == 0 {
			t.Fatalf("user-writable policy accepted: %s", out.String())
		}
		if len(ctrl.setCalls) != before {
			t.Fatalf("user-writable policy changed state")
		}
	})

	t.Run("symlink policy refused", func(t *testing.T) {
		link := cfgPath + ".link"
		if err := os.Symlink(cfgPath, link); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		if code := runOmega([]string{"status", "--config", link, "--json"}, deps); code == 0 {
			t.Fatalf("symlink policy accepted: %s", out.String())
		}
	})

	t.Run("missing canonical binding refused", func(t *testing.T) {
		raw, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]interface{}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		delete(doc, "managed")
		rewritten, _ := json.MarshalIndent(doc, "", "  ")
		bad := cfgPath + ".nobinding"
		if err := os.WriteFile(bad, append(rewritten, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		code := runOmega([]string{"status", "--config", bad, "--json"}, deps)
		if code == 0 {
			t.Fatalf("policy without managed.config_path accepted: %s", out.String())
		}
		if !strings.Contains(out.String(), "managed.config_path") {
			t.Fatalf("missing binding error = %s", out.String())
		}
	})

	t.Run("canonical drift reported without changing root policy state", func(t *testing.T) {
		// Copy the policy to a distinct path bound to the canonical operator
		// config; then change the canonical config limits so drift is visible.
		polPath := filepath.Join(t.TempDir(), "root-policy.json")
		raw, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(polPath, raw, 0600); err != nil {
			t.Fatal(err)
		}
		canonical, err := config.Load(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		canonical.RemoteBash.Limits.MaxTimeoutSeconds = 42
		rawCanonical, _ := json.MarshalIndent(canonical, "", "  ")
		if err := os.WriteFile(cfgPath, append(rawCanonical, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
		// Explicit non-canonical policy path: helper lifecycle is not gated.
		deps.inspectHelper = nil
		out.Reset()
		code := runOmega([]string{"status", "--config", polPath, "--json"}, deps)
		if code != 0 {
			t.Fatalf("drift status exit = %d: %s", code, out.String())
		}
		if !strings.Contains(out.String(), `"policy_matches_operator_config": false`) ||
			!strings.Contains(out.String(), "root helper policy differs") {
			t.Fatalf("drift warning missing: %s", out.String())
		}
	})
}

func TestInspectRemoteBashHelperChecksOmegaEntrypoint(t *testing.T) {
	base := t.TempDir()
	_, exe, _ := releaseFixture(t)
	worker, err := os.MkdirTemp("", "mpmh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(worker) })
	cfgPath, _ := helperPolicyConfig(t, worker, filepath.Join(base, "var", "lib", "mpm-remote-bash-helper"))
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	omegaPath := filepath.Join(base, "usr", "local", "bin", "mpm-omega")
	paths := helperInspectPaths{
		Executable:       filepath.Join(base, "usr", "local", "libexec", "mpm", "mpm-gateway"),
		PolicyPath:       filepath.Join(base, "etc", "mpm-gateway", "remote-bash-helper.json"),
		OmegaExecutable:  omegaPath,
		UnitPath:         filepath.Join(base, "etc", "systemd", "system", RemoteBashHelperUnitName),
		WantsDir:         filepath.Join(base, "etc", "systemd", "system", "multi-user.target.wants"),
		ExpectedExe:      exe,
		ProvisionCommand: "sudo mpm gateway remote-bash provision --config '/x/gateway.json'",
	}
	if err := os.MkdirAll(filepath.Dir(paths.Executable), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.Executable, mustRead(t, exe), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(paths.PolicyPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.PolicyPath, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	unit, err := RemoteBashHelperUnitTextWith(cfg, 1000, 1000, RemoteBashHelperUnitOptions{
		Executable: paths.Executable, ConfigPath: paths.PolicyPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(paths.UnitPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.UnitPath, []byte(unit), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.WantsDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(paths.UnitPath, filepath.Join(paths.WantsDir, RemoteBashHelperUnitName)); err != nil {
		t.Fatal(err)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(worker, "helper.sock"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	st := inspectRemoteBashHelperWithPaths(cfg, paths)
	if st.Ready {
		t.Fatalf("missing omega entrypoint reported ready: %+v", st)
	}
	joined := strings.Join(append(append([]string{}, st.Issues...), st.Actionable...), "\n")
	if !strings.Contains(joined, "mpm-omega entrypoint missing") {
		t.Fatalf("missing omega diagnostic not reported: %s", joined)
	}
	if err := os.MkdirAll(filepath.Dir(omegaPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(omegaPath, []byte("stale omega"), 0755); err != nil {
		t.Fatal(err)
	}
	st = inspectRemoteBashHelperWithPaths(cfg, paths)
	if st.Ready || !st.OmegaExecutablePresent || !st.OmegaExecutableStale {
		t.Fatalf("stale omega entrypoint diagnostics = %+v", st)
	}
	if err := os.WriteFile(omegaPath, mustRead(t, exe), 0755); err != nil {
		t.Fatal(err)
	}
	st = inspectRemoteBashHelperWithPaths(cfg, paths)
	if !st.Ready || !st.OmegaExecutablePresent || st.OmegaExecutableStale {
		t.Fatalf("clean omega entrypoint not ready: %+v", st)
	}
	if err := os.Chmod(omegaPath, 0777); err != nil {
		t.Fatal(err)
	}
	st = inspectRemoteBashHelperWithPaths(cfg, paths)
	if st.Ready || !strings.Contains(strings.Join(st.Issues, "\n"), "unsafe mode") {
		t.Fatalf("writable omega entrypoint diagnostics = %+v", st)
	}
}
