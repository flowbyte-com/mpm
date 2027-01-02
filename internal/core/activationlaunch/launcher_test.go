package activationlaunch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	core "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/projectbinding"
)

type launchFixture struct {
	t         *testing.T
	dm        *core.DatabaseManager
	project   string
	target    string
	address   string
	workspace string
	stateDir  string
	bin       string
	session   string
	cfg       Config
	req       core.ActivationLaunchRequest
}

func newLaunchFixture(t *testing.T) *launchFixture {
	t.Helper()
	dm := core.NewTestDM(t)
	f := &launchFixture{
		t:         t,
		dm:        dm,
		project:   "cpj-aaaaaaaaaaaaaaaa",
		target:    "alpha",
		address:   "alpha",
		workspace: t.TempDir(),
		stateDir:  t.TempDir(),
		session:   "ses_mpm_launch_test_0001",
	}
	if _, err := dm.SQLDB().Exec(`INSERT INTO projects (id) VALUES (?)`, f.project); err != nil {
		t.Fatalf("insert project: %v", err)
	}
	now := time.Now().Unix()
	if _, err := dm.SQLDB().Exec(
		`INSERT INTO agent_orientations
		 (agent_id, project_id, address, is_current, created_at, updated_at, created_by)
		 VALUES (?, ?, ?, 1, ?, ?, 'operator')`,
		f.target, f.project, f.address, now, now,
	); err != nil {
		t.Fatalf("insert orientation: %v", err)
	}
	id, err := projectbinding.BindingIdentity(f.workspace)
	if err != nil {
		t.Fatalf("binding identity: %v", err)
	}
	if _, err := dm.SQLDB().Exec(
		`INSERT INTO project_bindings (project_id, binding_key, kind, created_at, created_by)
		 VALUES (?, ?, ?, ?, 'operator')`,
		f.project, id.Key, id.Kind, now,
	); err != nil {
		t.Fatalf("insert project binding: %v", err)
	}
	if err := os.WriteFile(filepath.Join(f.stateDir, "outcome"), []byte("succeeded"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.bin = f.writeFakeOpenCode()
	f.cfg = Config{
		OpenCodeBin: f.bin,
		Targets: map[string]Target{
			"alpha": {
				Workspace:      f.workspace,
				Agent:          "build",
				Model:          "test/model",
				TimeoutSeconds: 5,
			},
		},
	}
	if err := f.cfg.Validate(); err != nil {
		t.Fatalf("fixture config invalid: %v", err)
	}
	occ, err := core.RegisterActivationOccupancy(dm, map[string]interface{}{
		"project_id":        f.project,
		"target":            f.target,
		"owner":             core.ActivationSchedulerOwner,
		"native_session_id": f.session,
		"idempotency_key":   "launch-fixture-" + f.session,
	})
	if err != nil {
		t.Fatalf("register occupancy: %v", err)
	}
	receipt, _ := occ["receipt"].(string)
	epoch, _ := occ["epoch"].(int64)
	f.req = core.ActivationLaunchRequest{
		ProjectID:       f.project,
		Target:          f.target,
		Address:         f.address,
		Owner:           core.ActivationSchedulerOwner,
		NativeSessionID: f.session,
		RequestIDs:      []string{"req-00000000000000aa"},
		OccupancyID:     receipt,
		OccupancyEpoch:  epoch,
	}
	return f
}

func (f *launchFixture) writeFakeOpenCode() string {
	f.t.Helper()
	bin := filepath.Join(f.t.TempDir(), "fake-opencode")
	script := `#!/bin/sh
state_dir='` + f.stateDir + `'
workspace='` + f.workspace + `'
case "$*" in
  *"debug agents"*)
    printf 'debug\n' >> "$state_dir/agents_calls"
    if [ -f "$state_dir/agents_fail_once" ]; then
      rm -f "$state_dir/agents_fail_once"
      echo "SECRET-AGENTS-MARKER" >&2
      exit 1
    fi
    if [ -f "$state_dir/agents_fail" ]; then
      echo "SECRET-AGENTS-MARKER" >&2
      exit 1
    fi
    if [ -f "$state_dir/agents_missing" ]; then
      echo '[{"id":"other","mode":"primary","permissions":[]}]'
      exit 0
    fi
    if [ -f "$state_dir/agents_parse" ]; then
      echo 'SECRET-AGENTS-MARKER-not-json'
      exit 0
    fi
    echo '[{"id":"build","mode":"primary","permissions":[]}]'
    exit 0;;
  *"session.list"*)
    if [ -f "$state_dir/inspect_fail" ]; then
      echo "SECRET-INSPECT-MARKER" >&2
      exit 1
    fi
    if [ ! -s "$state_dir/session" ]; then
      echo '{"data":[]}'
      exit 0
    fi
    sid=$(cat "$state_dir/session")
    ag=$(cat "$state_dir/agent")
    md=$(cat "$state_dir/model" 2>/dev/null)
    variant="default"
    if [ -n "$md" ]; then
      case "$md" in
        *"#"*) variant="${md#*#}"; md="${md%%#*}";;
      esac
      case "$md" in
        */*) prov="${md%%/*}"; mid="${md#*/}";;
        *) prov="test"; mid="$md";;
      esac
    else
      prov="test"; mid="test-model"
    fi
    outcome=$(cat "$state_dir/outcome")
    resp_id="$sid"
    resp_agent="$ag"
    resp_dir="$workspace"
    resp_prov="$prov"
    resp_mid="$mid"
    resp_variant="$variant"
    if [ -f "$state_dir/override_id" ]; then resp_id=$(cat "$state_dir/override_id"); fi
    if [ -f "$state_dir/override_agent" ]; then resp_agent=$(cat "$state_dir/override_agent"); fi
    if [ -f "$state_dir/override_dir" ]; then resp_dir=$(cat "$state_dir/override_dir"); fi
    if [ -f "$state_dir/override_provider" ]; then resp_prov=$(cat "$state_dir/override_provider"); fi
    if [ -f "$state_dir/override_model" ]; then resp_mid=$(cat "$state_dir/override_model"); fi
    if [ -f "$state_dir/override_variant" ]; then resp_variant=$(cat "$state_dir/override_variant"); fi
    printf '{"data":[{"id":"%s","agent":"%s","model":{"id":"%s","providerID":"%s","variant":"%s"},"outcome":"%s","location":{"directory":"%s"},"permissions":[]}]}\n' "$resp_id" "$resp_agent" "$resp_mid" "$resp_prov" "$resp_variant" "$outcome" "$resp_dir"
    exit 0;;
  *"run"*)
    printf 'run\n' >> "$state_dir/run_calls"
    if [ -f "$state_dir/run_heartbeat" ]; then
      while :; do
        printf 'heartbeat\n' >> "$state_dir/run_heartbeats"
        sleep 0.05
      done
    fi
    if [ -f "$state_dir/run_delay" ]; then
      sleep "$(cat "$state_dir/run_delay")"
    fi
    if [ -f "$state_dir/run_secret" ]; then
      cat "$state_dir/run_secret" >&2
    fi
    if [ -f "$state_dir/run_no_state" ]; then
      exit 1
    fi
    pwd > "$state_dir/run_pwd"
    env | grep -E '^MPM_AGENT_(ID|PROJECT|ADDRESS)=' | sort > "$state_dir/env_identity"
    : > "$state_dir/run_args"
    prev=""
    for a in "$@"; do
      printf '%s\n' "$a" >> "$state_dir/run_args"
      if [ "$prev" = "--session" ]; then printf '%s' "$a" > "$state_dir/session"; fi
      if [ "$prev" = "--agent" ]; then printf '%s' "$a" > "$state_dir/agent"; fi
      if [ "$prev" = "--model" ]; then printf '%s' "$a" > "$state_dir/model"; fi
      prev="$a"
    done
    if [ -f "$state_dir/run_exit" ]; then exit "$(cat "$state_dir/run_exit")"; fi
    exit 0;;
esac
exit 42
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		f.t.Fatal(err)
	}
	return bin
}

func (f *launchFixture) launcher() *Launcher {
	f.t.Helper()
	l, err := New(f.dm, f.cfg)
	if err != nil {
		f.t.Fatalf("activationlaunch.New: %v", err)
	}
	return l
}

func (f *launchFixture) touch(name string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.stateDir, name), []byte("1"), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *launchFixture) write(name, content string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.stateDir, name), []byte(content), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *launchFixture) countCalls(name string) int {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(f.stateDir, name))
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		f.t.Fatal(err)
	}
	return strings.Count(string(b), "\n")
}

func (f *launchFixture) read(name string) string {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(f.stateDir, name))
	if err != nil {
		return ""
	}
	return string(b)
}

func TestLauncherSuccessExactIdentityAndBootstrap(t *testing.T) {
	f := newLaunchFixture(t)
	result, err := f.launcher().LaunchActivation(context.Background(), f.req)
	if err != nil {
		t.Fatalf("LaunchActivation: %v", err)
	}
	if result.State != core.ActivationLaunchSucceeded {
		t.Fatalf("result = %+v, want succeeded", result)
	}
	if got := strings.TrimSpace(f.read("run_pwd")); got != f.workspace {
		t.Fatalf("runtime cwd = %q, want exact workspace %q", got, f.workspace)
	}
	rawArgs := strings.TrimSpace(f.read("run_args"))
	args := strings.Split(rawArgs, "\n")
	wantPairs := [][2]string{
		{"--session", f.session},
		{"--agent", "build"},
		{"--model", "test/model"},
		{"--title", "MPM activation alpha"},
	}
	for _, pair := range wantPairs {
		found := false
		for i := 0; i+1 < len(args); i++ {
			if args[i] == pair[0] && args[i+1] == pair[1] {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("runtime args lack %s=%s: %v", pair[0], pair[1], args)
		}
	}
	if len(args) == 0 || args[len(args)-1] != "You are Alpha. Check MPM." {
		t.Fatalf("minimal bootstrap prompt = %q", args[len(args)-1])
	}
	wantEnv := "MPM_AGENT_ADDRESS=alpha\nMPM_AGENT_ID=alpha\nMPM_AGENT_PROJECT=" + f.project + "\n"
	if got := f.read("env_identity"); got != wantEnv {
		t.Fatalf("launch identity env = %q, want %q", got, wantEnv)
	}
	// No correspondence/request body/reference ever appears in launch argv.
	for _, a := range args {
		for _, forbidden := range []string{"http://", "https://", "please review", "SECRET"} {
			if strings.Contains(a, forbidden) {
				t.Fatalf("launch argv leaked forbidden content %q: %v", a, args)
			}
		}
	}
	// Exact native session identity was passed through, not substituted.
	if got := f.read("session"); got != f.session {
		t.Fatalf("runtime session id = %q, want exact %q", got, f.session)
	}
	// The fixture's custom prompt path is also operator-controlled.
	f.cfg.Targets["alpha"] = Target{
		Workspace: f.workspace, Agent: "build", Model: "test/model",
		TimeoutSeconds: 5, BootstrapPrompt: "Scheduled bootstrap check.",
	}
	l := f.launcher()
	if _, err := l.LaunchActivation(context.Background(), f.req); err != nil {
		t.Fatalf("custom prompt LaunchActivation: %v", err)
	}
	args = strings.Split(strings.TrimSpace(f.read("run_args")), "\n")
	if len(args) == 0 || args[len(args)-1] != "Scheduled bootstrap check." {
		t.Fatalf("custom prompt argv = %v", args)
	}
}

func TestLauncherBravoTargetIdentityAndApprovedSelection(t *testing.T) {
	f := newLaunchFixture(t)
	now := time.Now().Unix()
	if _, err := f.dm.SQLDB().Exec(
		`INSERT INTO agent_orientations
		 (agent_id, project_id, address, is_current, created_at, updated_at, created_by)
		 VALUES ('bravo', ?, 'bravo', 1, ?, ?, 'operator')`,
		f.project, now, now,
	); err != nil {
		t.Fatalf("insert bravo orientation: %v", err)
	}
	session := "ses_mpm_bravo_launch_0002"
	occ, err := core.RegisterActivationOccupancy(f.dm, map[string]interface{}{
		"project_id":        f.project,
		"target":            "bravo",
		"owner":             core.ActivationSchedulerOwner,
		"native_session_id": session,
		"idempotency_key":   "launch-fixture-" + session,
	})
	if err != nil {
		t.Fatalf("register bravo occupancy: %v", err)
	}
	receipt, _ := occ["receipt"].(string)
	epoch, _ := occ["epoch"].(int64)
	f.cfg.Targets = map[string]Target{"bravo": {
		Workspace: f.workspace, Agent: "build", TimeoutSeconds: 5,
		ApprovedChoices: []ModelChoice{
			{Model: "test/model", Variant: "default", Default: true},
			{Model: "test/model", Variant: "max"},
		},
	}}
	req := f.req
	req.Target, req.Address = "bravo", "bravo"
	req.NativeSessionID = session
	req.OccupancyID, req.OccupancyEpoch = receipt, epoch
	req.SelectedModel, req.SelectedVariant = "test/model", "max"
	res, err := f.launcher().LaunchActivation(context.Background(), req)
	if err != nil {
		t.Fatalf("bravo LaunchActivation: %v", err)
	}
	if res.State != core.ActivationLaunchSucceeded || res.EffectiveModel != "test/model" || res.EffectiveVariant != "max" {
		t.Fatalf("bravo result = %+v", res)
	}
	args := strings.Split(strings.TrimSpace(f.read("run_args")), "\n")
	for _, pair := range [][2]string{
		{"--session", session},
		{"--agent", "build"},
		{"--model", "test/model#max"},
		{"--title", "MPM activation bravo"},
	} {
		found := false
		for i := 0; i+1 < len(args); i++ {
			if args[i] == pair[0] && args[i+1] == pair[1] {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("bravo argv lacks %s=%s: %v", pair[0], pair[1], args)
		}
	}
	if len(args) == 0 || args[len(args)-1] != "You are Bravo. Check MPM." {
		t.Fatalf("bravo bootstrap prompt = %v", args)
	}
	wantEnv := "MPM_AGENT_ADDRESS=bravo\nMPM_AGENT_ID=bravo\nMPM_AGENT_PROJECT=" + f.project + "\n"
	if got := f.read("env_identity"); got != wantEnv {
		t.Fatalf("bravo launch identity env = %q, want %q", got, wantEnv)
	}
}

func TestLauncherIdentityEnvOverridesInheritedValues(t *testing.T) {
	f := newLaunchFixture(t)
	// The scheduler's own process environment may carry unrelated or stale
	// identity variables; the launched session must get only the verified
	// target's exact identity, never a duplicate or inherited value.
	t.Setenv("MPM_AGENT_ID", "stale-other-agent")
	t.Setenv("MPM_AGENT_PROJECT", "cpj-ffffffffffffffff")
	t.Setenv("MPM_AGENT_ADDRESS", "stale-address")
	if _, err := f.launcher().LaunchActivation(context.Background(), f.req); err != nil {
		t.Fatalf("LaunchActivation: %v", err)
	}
	wantEnv := "MPM_AGENT_ADDRESS=alpha\nMPM_AGENT_ID=alpha\nMPM_AGENT_PROJECT=" + f.project + "\n"
	if got := f.read("env_identity"); got != wantEnv {
		t.Fatalf("launch identity env = %q, want %q", got, wantEnv)
	}
}

func TestLauncherConfigValidationStrictFailClosed(t *testing.T) {
	workspace := t.TempDir()
	symlinkDir := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(workspace, symlinkDir); err != nil {
		t.Fatal(err)
	}
	baseTarget := func() Target {
		return Target{Workspace: workspace, Agent: "build", TimeoutSeconds: 30}
	}
	cases := map[string]func() Config{
		"empty_targets": func() Config { return Config{} },
		"malformed_target": func() Config {
			return Config{Targets: map[string]Target{"bad target": baseTarget()}}
		},
		"reserved_omega_target": func() Config {
			return Config{Targets: map[string]Target{"oMeGa": baseTarget()}}
		},
		"relative_workspace": func() Config {
			tcfg := baseTarget()
			tcfg.Workspace = "relative/dir"
			return Config{Targets: map[string]Target{"alpha": tcfg}}
		},
		"missing_workspace": func() Config {
			tcfg := baseTarget()
			tcfg.Workspace = filepath.Join(t.TempDir(), "absent")
			return Config{Targets: map[string]Target{"alpha": tcfg}}
		},
		"symlink_workspace": func() Config {
			tcfg := baseTarget()
			tcfg.Workspace = symlinkDir
			return Config{Targets: map[string]Target{"alpha": tcfg}}
		},
		"invalid_agent": func() Config {
			tcfg := baseTarget()
			tcfg.Agent = "--evil"
			return Config{Targets: map[string]Target{"alpha": tcfg}}
		},
		"empty_agent": func() Config {
			tcfg := baseTarget()
			tcfg.Agent = ""
			return Config{Targets: map[string]Target{"alpha": tcfg}}
		},
		"invalid_model": func() Config {
			tcfg := baseTarget()
			tcfg.Model = "bad model with spaces"
			return Config{Targets: map[string]Target{"alpha": tcfg}}
		},
		"zero_timeout": func() Config {
			tcfg := baseTarget()
			tcfg.TimeoutSeconds = 0
			return Config{Targets: map[string]Target{"alpha": tcfg}}
		},
		"oversize_timeout": func() Config {
			tcfg := baseTarget()
			tcfg.TimeoutSeconds = MaxTimeoutSeconds + 1
			return Config{Targets: map[string]Target{"alpha": tcfg}}
		},
		"whitespace_prompt": func() Config {
			tcfg := baseTarget()
			tcfg.BootstrapPrompt = "   "
			return Config{Targets: map[string]Target{"alpha": tcfg}}
		},
		"oversize_prompt": func() Config {
			tcfg := baseTarget()
			tcfg.BootstrapPrompt = strings.Repeat("x", MaxBootstrapPromptBytes+1)
			return Config{Targets: map[string]Target{"alpha": tcfg}}
		},
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			if err := mk().Validate(); err == nil {
				t.Fatalf("invalid config %s was accepted", name)
			}
		})
	}
	// Strict JSON parsing: missing file, unknown field, trailing data.
	if _, err := LoadConfig(filepath.Join(t.TempDir(), "absent.json")); err == nil {
		t.Fatal("missing config file accepted")
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(fmt.Sprintf(
		`{"opencode_bin":"x","unknown":1,"targets":{"alpha":{"workspace":%q,"agent":"build","timeout_seconds":5}}}`,
		workspace)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); err == nil {
		t.Fatal("unknown top-level config field accepted")
	}
	if err := os.WriteFile(path, []byte(fmt.Sprintf(
		`{"targets":{"alpha":{"workspace":%q,"agent":"build","model":"test/model","timeout_seconds":5}}}`,
		workspace)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
}

func TestLauncherPreSpawnFailuresAreNotStarted(t *testing.T) {
	cases := map[string]func(*launchFixture) (core.ActivationLaunchRequest, Config, func()){
		"target_not_configured": func(f *launchFixture) (core.ActivationLaunchRequest, Config, func()) {
			req := f.req
			req.Target = "charlie"
			return req, f.cfg, nil
		},
		"wrong_owner": func(f *launchFixture) (core.ActivationLaunchRequest, Config, func()) {
			req := f.req
			req.Owner = "someone-else"
			return req, f.cfg, nil
		},
		"missing_session_id": func(f *launchFixture) (core.ActivationLaunchRequest, Config, func()) {
			req := f.req
			req.NativeSessionID = ""
			return req, f.cfg, nil
		},
		"missing_occupancy_fence": func(f *launchFixture) (core.ActivationLaunchRequest, Config, func()) {
			req := f.req
			req.OccupancyID = ""
			return req, f.cfg, nil
		},
		"stale_occupancy_epoch": func(f *launchFixture) (core.ActivationLaunchRequest, Config, func()) {
			req := f.req
			req.OccupancyEpoch++
			return req, f.cfg, nil
		},
		"released_occupancy": func(f *launchFixture) (core.ActivationLaunchRequest, Config, func()) {
			return f.req, f.cfg, func() {
				if _, err := f.dm.SQLDB().Exec(`UPDATE activation_occupancy SET state = 'released' WHERE id = ?`, f.req.OccupancyID); err != nil {
					f.t.Fatal(err)
				}
			}
		},
		"workspace_unbound": func(f *launchFixture) (core.ActivationLaunchRequest, Config, func()) {
			return f.req, f.cfg, func() {
				if _, err := f.dm.SQLDB().Exec(`DELETE FROM project_bindings WHERE project_id = ?`, f.project); err != nil {
					f.t.Fatal(err)
				}
			}
		},
		"orientation_address_mismatch": func(f *launchFixture) (core.ActivationLaunchRequest, Config, func()) {
			req := f.req
			req.Address = "beta"
			return req, f.cfg, nil
		},
		"orientation_withdrawn": func(f *launchFixture) (core.ActivationLaunchRequest, Config, func()) {
			return f.req, f.cfg, func() {
				if _, err := f.dm.SQLDB().Exec(
					`UPDATE agent_orientations SET withdrawn_at = ?, withdrawn_by = 'operator' WHERE agent_id = ? AND project_id = ?`,
					time.Now().Unix(), f.target, f.project,
				); err != nil {
					f.t.Fatal(err)
				}
			}
		},
		"verify_agent_failure_secret_not_leaked": func(f *launchFixture) (core.ActivationLaunchRequest, Config, func()) {
			return f.req, f.cfg, func() { f.touch("agents_fail") }
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			f := newLaunchFixture(t)
			req, cfg, mutate := setup(f)
			if mutate != nil {
				mutate()
			}
			f.cfg = cfg
			l := f.launcher()
			res, err := l.LaunchActivation(context.Background(), req)
			if err == nil || !errors.Is(err, core.ErrActivationLaunchNotStarted) {
				t.Fatalf("LaunchActivation = (%+v,%v), want ErrActivationLaunchNotStarted", res, err)
			}
			if strings.Contains(err.Error(), "SECRET-AGENTS-MARKER") {
				t.Fatalf("pre-spawn error leaked secret output: %v", err)
			}
			if f.read("run_args") != "" {
				t.Fatalf("pre-spawn failure spawned the runtime: args=%q", f.read("run_args"))
			}
		})
	}
	// A missing configured OpenCode binary is also a pre-launch config fault.
	f := newLaunchFixture(t)
	f.cfg.OpenCodeBin = filepath.Join(t.TempDir(), "missing-opencode")
	if _, err := New(f.dm, f.cfg); err == nil {
		t.Fatal("missing runtime binary accepted at construction")
	}
}

// Issue #398 regression fixture: a session can start in the exact configured
// workspace and later perform a supported in-session location switch (the
// runtime records a location-switched event with previous location equal to
// the launch workspace). Its final location.directory is therefore mutable
// current location, not the launch binding. With outcome=succeeded the
// launcher still fails closed as an ambiguous workspace_binding_mismatch and
// leaves occupancy occupied; scheduler orphan reconciliation (authoritative
// ended session evidence) is the safe recovery path.
func TestLauncherLocationSwitchAfterLaunchReportsWorkspaceBindingMismatch(t *testing.T) {
	f := newLaunchFixture(t)
	switched := t.TempDir()
	f.write("override_dir", switched)
	f.write("outcome", "succeeded")

	res, err := f.launcher().LaunchActivation(context.Background(), f.req)
	if err == nil || errors.Is(err, core.ErrActivationLaunchNotStarted) {
		t.Fatalf("result=(%+v,%v), want ambiguous non-not-started error", res, err)
	}
	if res.Diagnostic.FailureClass != "launch_ambiguous" ||
		res.Diagnostic.FailureCode != "workspace_binding_mismatch" ||
		res.Diagnostic.FailureSource != "opencode_launcher" {
		t.Fatalf("diagnostic = %+v, want launch_ambiguous/workspace_binding_mismatch", res.Diagnostic)
	}
	if got := strings.TrimSpace(f.read("run_pwd")); got != f.workspace {
		t.Fatalf("runtime launch cwd = %q, want exact workspace %q", got, f.workspace)
	}
	// The session was observed succeeded by the runtime, but correspondence
	// or the runtime outcome alone is not launch-binding success.
	if res.State != "" {
		t.Fatalf("result.State = %q, want empty ambiguous state", res.State)
	}
	var occState string
	if err := f.dm.SQLDB().QueryRow(
		`SELECT state FROM activation_occupancy WHERE id = ?`, f.req.OccupancyID,
	).Scan(&occState); err != nil {
		t.Fatal(err)
	}
	if occState != "occupied" {
		t.Fatalf("occupancy state = %q, want occupied fail-closed barrier", occState)
	}
}

func TestLauncherAmbiguousAndFailureOutcomes(t *testing.T) {
	t.Run("state_failed_is_terminal_failure", func(t *testing.T) {
		f := newLaunchFixture(t)
		f.write("outcome", "failed")
		res, err := f.launcher().LaunchActivation(context.Background(), f.req)
		if err != nil || res.State != core.ActivationLaunchFailed {
			t.Fatalf("result=(%+v,%v), want failed nil", res, err)
		}
	})
	t.Run("state_interrupted_is_terminal_failure", func(t *testing.T) {
		f := newLaunchFixture(t)
		f.write("outcome", "interrupted")
		res, err := f.launcher().LaunchActivation(context.Background(), f.req)
		if err != nil || res.State != core.ActivationLaunchFailed {
			t.Fatalf("result=(%+v,%v), want failed nil", res, err)
		}
	})
	t.Run("empty_outcome_is_ambiguous_not_process_exit_success", func(t *testing.T) {
		f := newLaunchFixture(t)
		f.write("outcome", "")
		res, err := f.launcher().LaunchActivation(context.Background(), f.req)
		if err == nil || errors.Is(err, core.ErrActivationLaunchNotStarted) {
			t.Fatalf("result=(%+v,%v), want ambiguous non-not-started error", res, err)
		}
	})
	t.Run("runtime_id_mismatch_is_ambiguous", func(t *testing.T) {
		f := newLaunchFixture(t)
		f.write("override_id", "ses_someone_else")
		res, err := f.launcher().LaunchActivation(context.Background(), f.req)
		if err == nil || errors.Is(err, core.ErrActivationLaunchNotStarted) {
			t.Fatalf("result=(%+v,%v), want ambiguous session binding error", res, err)
		}
	})
	t.Run("runtime_agent_mismatch_is_ambiguous", func(t *testing.T) {
		f := newLaunchFixture(t)
		f.write("override_agent", "other-agent")
		res, err := f.launcher().LaunchActivation(context.Background(), f.req)
		if err == nil || errors.Is(err, core.ErrActivationLaunchNotStarted) {
			t.Fatalf("result=(%+v,%v), want ambiguous agent binding error", res, err)
		}
	})
	t.Run("runtime_location_mismatch_is_ambiguous", func(t *testing.T) {
		f := newLaunchFixture(t)
		f.write("override_dir", t.TempDir())
		res, err := f.launcher().LaunchActivation(context.Background(), f.req)
		if err == nil || errors.Is(err, core.ErrActivationLaunchNotStarted) {
			t.Fatalf("result=(%+v,%v), want ambiguous workspace binding error", res, err)
		}
	})
	t.Run("runtime_model_mismatch_is_ambiguous", func(t *testing.T) {
		f := newLaunchFixture(t)
		f.write("override_model", "different-model")
		res, err := f.launcher().LaunchActivation(context.Background(), f.req)
		if err == nil || errors.Is(err, core.ErrActivationLaunchNotStarted) {
			t.Fatalf("result=(%+v,%v), want ambiguous model binding error", res, err)
		}
	})
	t.Run("inspect_failure_secret_not_leaked", func(t *testing.T) {
		f := newLaunchFixture(t)
		f.touch("inspect_fail")
		_, err := f.launcher().LaunchActivation(context.Background(), f.req)
		if err == nil || errors.Is(err, core.ErrActivationLaunchNotStarted) {
			t.Fatalf("err=%v, want ambiguous launch error", err)
		}
		if strings.Contains(err.Error(), "SECRET-INSPECT-MARKER") {
			t.Fatalf("ambiguous error leaked runtime output: %v", err)
		}
	})
	t.Run("run_exit_failure_secret_not_leaked", func(t *testing.T) {
		f := newLaunchFixture(t)
		f.write("run_secret", "SECRET-RUN-MARKER")
		f.touch("run_no_state")
		_, err := f.launcher().LaunchActivation(context.Background(), f.req)
		if err == nil || errors.Is(err, core.ErrActivationLaunchNotStarted) {
			t.Fatalf("err=%v, want ambiguous launch error", err)
		}
		if strings.Contains(err.Error(), "SECRET-RUN-MARKER") {
			t.Fatalf("ambiguous error leaked runtime output: %v", err)
		}
	})
	t.Run("timeout_is_ambiguous_and_terminates", func(t *testing.T) {
		f := newLaunchFixture(t)
		f.cfg.Targets["alpha"] = Target{
			Workspace: f.workspace, Agent: "build", Model: "test/model",
			TimeoutSeconds: 1,
		}
		f.write("run_delay", "5")
		start := time.Now()
		_, err := f.launcher().LaunchActivation(context.Background(), f.req)
		if err == nil || errors.Is(err, core.ErrActivationLaunchNotStarted) {
			t.Fatalf("timeout err=%v, want ambiguous", err)
		}
		if time.Since(start) > 4*time.Second {
			t.Fatalf("timeout did not bound launch: %s", time.Since(start))
		}
	})
	t.Run("cancellation_is_ambiguous", func(t *testing.T) {
		f := newLaunchFixture(t)
		f.write("run_delay", "5")
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel()
		_, err := f.launcher().LaunchActivation(ctx, f.req)
		if err == nil || errors.Is(err, core.ErrActivationLaunchNotStarted) {
			t.Fatalf("cancel err=%v, want ambiguous", err)
		}
	})
}

func TestLauncherEchoAndGammaTargetIdentityAndBootstrap(t *testing.T) {
	for _, target := range []string{"echo", "gamma"} {
		t.Run(target, func(t *testing.T) {
			f := newLaunchFixture(t)
			now := time.Now().Unix()
			if _, err := f.dm.SQLDB().Exec(
				`INSERT INTO agent_orientations
				 (agent_id, project_id, address, is_current, created_at, updated_at, created_by)
				 VALUES (?, ?, ?, 1, ?, ?, 'operator')`,
				target, f.project, target, now, now,
			); err != nil {
				t.Fatalf("insert %s orientation: %v", target, err)
			}
			session := "ses_mpm_" + target + "_launch_0003"
			occ, err := core.RegisterActivationOccupancy(f.dm, map[string]interface{}{
				"project_id":        f.project,
				"target":            target,
				"owner":             core.ActivationSchedulerOwner,
				"native_session_id": session,
				"idempotency_key":   "launch-fixture-" + session,
			})
			if err != nil {
				t.Fatalf("register %s occupancy: %v", target, err)
			}
			receipt, _ := occ["receipt"].(string)
			epoch, _ := occ["epoch"].(int64)
			f.cfg.Targets = map[string]Target{target: {
				Workspace: f.workspace, Agent: "build", TimeoutSeconds: 5,
				ApprovedChoices: []ModelChoice{{Model: "test/model", Variant: "default", Default: true}},
			}}
			req := f.req
			req.Target, req.Address = target, target
			req.NativeSessionID = session
			req.OccupancyID, req.OccupancyEpoch = receipt, epoch
			res, err := f.launcher().LaunchActivation(context.Background(), req)
			if err != nil {
				t.Fatalf("%s LaunchActivation: %v", target, err)
			}
			if res.State != core.ActivationLaunchSucceeded {
				t.Fatalf("%s result = %+v", target, res)
			}
			args := strings.Split(strings.TrimSpace(f.read("run_args")), "\n")
			wantPrompt := map[string]string{
				"echo": "You are Echo. Check MPM.", "gamma": "You are Gamma. Check MPM.",
			}[target]
			if len(args) == 0 || args[len(args)-1] != wantPrompt {
				t.Fatalf("%s bootstrap prompt = %v, want %q", target, args, wantPrompt)
			}
			foundTitle := false
			for i := 0; i+1 < len(args); i++ {
				if args[i] == "--title" && args[i+1] == "MPM activation "+target {
					foundTitle = true
				}
			}
			if !foundTitle {
				t.Fatalf("%s argv lacks exact title: %v", target, args)
			}
		})
	}
}

func TestLauncherConfigTargetNamesAndDefaultPrompt(t *testing.T) {
	cfg := Config{Targets: map[string]Target{
		"charlie":  {Workspace: t.TempDir(), Agent: "build", Model: "test/model", TimeoutSeconds: 5},
		"alpha":    {Workspace: t.TempDir(), Agent: "build", Model: "test/model", TimeoutSeconds: 5},
		"echo":     {Workspace: t.TempDir(), Agent: "build", Model: "test/model", TimeoutSeconds: 5},
		"gamma":    {Workspace: t.TempDir(), Agent: "build", Model: "test/model", TimeoutSeconds: 5},
		"operator": {Workspace: t.TempDir(), Agent: "build", Model: "test/model", TimeoutSeconds: 5},
	}}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	got := cfg.TargetNames()
	want := []string{"alpha", "charlie", "echo", "gamma", "operator"}
	if strings.Join(got, ",") != strings.Join(want, ",") || !sort.StringsAreSorted(got) {
		t.Fatalf("TargetNames = %v, want %v", got, want)
	}
	for target, wantPrompt := range map[string]string{
		"alpha": "You are Alpha. Check MPM.", "charlie": "You are Charlie. Check MPM.",
		"echo": "You are Echo. Check MPM.", "gamma": "You are Gamma. Check MPM.",
		"operator": "You are Operator. Check MPM.",
	} {
		if got := DefaultBootstrapPrompt(target); got != wantPrompt {
			t.Fatalf("default bootstrap prompt for %s = %q, want %q", target, got, wantPrompt)
		}
	}
}

func TestArbitraryTargetsRequireExplicitConfiguration(t *testing.T) {
	names := []string{"alpha", "bravo", "charlie", "delta", "echo", "gamma", "operator", "zeta"}
	cfg := Config{Targets: map[string]Target{}}
	for _, name := range names {
		if _, err := cfg.ResolveSelection(name, "", ""); err == nil {
			t.Fatalf("unconfigured %s accepted", name)
		}
		cfg.Targets[name] = Target{Workspace: t.TempDir(), Agent: "build", Model: "test/model", TimeoutSeconds: 5}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("valid target %s rejected: %v", name, err)
		}
		if err := cfg.Policy().Validate(); err != nil {
			t.Fatalf("derived policy for %s rejected: %v", name, err)
		}
		if _, err := cfg.ResolveSelection(name, "", ""); err != nil {
			t.Fatalf("configured %s unresolved: %v", name, err)
		}
	}
	if got := len(cfg.TargetNames()); got != len(names) {
		t.Fatalf("configured target count = %d, want %d", got, len(names))
	}
	if cfg.Targets["bravo"].Prompt("bravo") != "You are Bravo. Check MPM." ||
		cfg.Targets["delta"].Prompt("delta") != "You are Delta. Check MPM." ||
		cfg.Targets["echo"].Prompt("echo") != "You are Echo. Check MPM." ||
		cfg.Targets["gamma"].Prompt("gamma") != "You are Gamma. Check MPM." ||
		cfg.Targets["operator"].Prompt("operator") != "You are Operator. Check MPM." {
		t.Fatal("wrong target bootstrap prompt")
	}
	// `operator` is an ordinary valid label: configuration and the armed
	// policy treat it exactly like any other target and confer no privilege.
	if _, err := cfg.Policy().ResolveSelection("operator", "", ""); err != nil {
		t.Fatalf("operator label did not resolve as an ordinary target: %v", err)
	}
	// The coordinator identity is reserved in every case; malformed labels
	// and case-only aliases are refused, with no fixed target count.
	for _, name := range []string{"omega", "Omega", "OMEGA", "oMeGa"} {
		cfg.Targets[name] = Target{Workspace: t.TempDir(), Agent: "build", Model: "test/model", TimeoutSeconds: 5}
		if cfg.Validate() == nil || cfg.Policy().Validate() == nil {
			t.Fatalf("accepted reserved target label %q", name)
		}
		delete(cfg.Targets, name)
	}
	for _, name := range []string{"bad target", "-leading", ".leading", "a/b", strings.Repeat("x", MaxTargetBytes+1), "écho", "echo\n"} {
		cfg.Targets[name] = Target{Workspace: t.TempDir(), Agent: "build", Model: "test/model", TimeoutSeconds: 5}
		if cfg.Validate() == nil || cfg.Policy().Validate() == nil {
			t.Fatalf("accepted malformed target label %q", name)
		}
		delete(cfg.Targets, name)
	}
	cfg.Targets["Echo"] = Target{Workspace: t.TempDir(), Agent: "build", Model: "test/model", TimeoutSeconds: 5}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "case-only") {
		t.Fatalf("accepted case-only target alias: %v", err)
	}
	if cfg.Policy().Validate() == nil {
		t.Fatal("approved policy accepted case-only target alias")
	}
	delete(cfg.Targets, "Echo")
	// Disjoint worktree validation applies to arbitrary configured targets.
	shared := cfg.Targets["echo"]
	shared.Workspace = cfg.Targets["gamma"].Workspace
	cfg.Targets["echo"] = shared
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "separate worktree") {
		t.Fatalf("arbitrary targets accepted overlapping worktrees: %v", err)
	}
}
