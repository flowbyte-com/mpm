package activationlaunch

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	core "github.com/flowbyte-com/mpm-core"
)

func selectionConfig(t *testing.T) Config {
	t.Helper()
	ws := t.TempDir()
	return Config{Targets: map[string]Target{
		"alpha": {
			Workspace: ws, Agent: "build", TimeoutSeconds: 30,
			ApprovedChoices: []ModelChoice{
				{Model: "test/model", Variant: "max"},
				{Model: "test/model", Variant: "default", Default: true},
			},
		},
		"charlie": {
			Workspace: t.TempDir(), Agent: "build", Model: "legacy/model", Variant: "",
			TimeoutSeconds: 30, BootstrapPrompt: "SECRET operator prompt",
		},
	}}
}

func TestConfigApprovedChoicesAndLegacyNormalization(t *testing.T) {
	cfg := selectionConfig(t)
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid selection config rejected: %v", err)
	}
	if got := cfg.Targets["charlie"].NormalizedChoices(); len(got) != 1 || got[0].Model != "legacy/model" ||
		got[0].Variant != "default" || !got[0].Default {
		t.Fatalf("legacy normalization = %+v", got)
	}
	alpha := cfg.Targets["alpha"].NormalizedChoices()
	if len(alpha) != 2 || alpha[1].Variant != "default" {
		t.Fatalf("approved normalization = %+v", alpha)
	}

	policy := cfg.Policy()
	if err := policy.Validate(); err != nil {
		t.Fatalf("derived policy invalid: %v", err)
	}
	if policy.Targets["alpha"].Default.Model != "test/model" || policy.Targets["alpha"].Default.Variant != "default" ||
		policy.Targets["charlie"].Default.Model != "legacy/model" {
		t.Fatalf("policy defaults = %+v", policy)
	}
	raw, _ := json.Marshal(policy)
	text := string(raw)
	for _, forbidden := range []string{t.TempDir(), "SECRET", "build"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("sanitised policy leaked operator detail %q: %s", forbidden, text)
		}
	}
	if !PolicyMatches(cfg, policy) {
		t.Fatal("PolicyMatches rejected canonical derived policy")
	}
	changed := cfg
	changed.Targets = map[string]Target{
		"alpha": cfg.Targets["alpha"], "charlie": cfg.Targets["charlie"],
	}
	c := changed.Targets["charlie"]
	c.Model = "other/model"
	changed.Targets["charlie"] = c
	if PolicyMatches(changed, policy) {
		t.Fatal("PolicyMatches ignored a changed approved model")
	}
	// Complete config digest catches operator-only changes that are
	// deliberately absent from the remote sanitised policy.
	baseDigest := ConfigDigest(cfg)
	if baseDigest == "" {
		t.Fatal("ConfigDigest returned empty")
	}
	opOnly := cfg
	opOnly.Targets = map[string]Target{"alpha": cfg.Targets["alpha"], "charlie": cfg.Targets["charlie"]}
	ct := opOnly.Targets["charlie"]
	ct.TimeoutSeconds = ct.TimeoutSeconds + 1
	opOnly.Targets["charlie"] = ct
	if !PolicyMatches(opOnly, policy) {
		t.Fatal("operator-only timeout change unexpectedly altered sanitised policy")
	}
	if ConfigDigest(opOnly) == baseDigest {
		t.Fatal("ConfigDigest ignored operator-only timeout change")
	}
}

func TestConfigSelectionValidationRefusals(t *testing.T) {
	ws := t.TempDir()
	base := func() Config {
		return Config{Targets: map[string]Target{"alpha": {
			Workspace: ws, Agent: "build", TimeoutSeconds: 30,
			ApprovedChoices: []ModelChoice{{Model: "p/m", Variant: "default", Default: true}},
		}}}
	}
	cases := map[string]func(*Config){
		"model_required_without_choices": func(c *Config) {
			t := c.Targets["alpha"]
			t.ApprovedChoices = nil
			c.Targets["alpha"] = t
		},
		"mix_legacy_and_choices": func(c *Config) {
			t := c.Targets["alpha"]
			t.Model = "p/m"
			c.Targets["alpha"] = t
		},
		"no_default": func(c *Config) {
			t := c.Targets["alpha"]
			t.ApprovedChoices[0].Default = false
			c.Targets["alpha"] = t
		},
		"two_defaults": func(c *Config) {
			t := c.Targets["alpha"]
			t.ApprovedChoices = append(t.ApprovedChoices, ModelChoice{Model: "p/other", Variant: "max", Default: true})
			c.Targets["alpha"] = t
		},
		"duplicate_pair": func(c *Config) {
			t := c.Targets["alpha"]
			t.ApprovedChoices = append(t.ApprovedChoices, ModelChoice{Model: "p/m", Variant: "default"})
			c.Targets["alpha"] = t
		},
		"invalid_model_no_slash": func(c *Config) {
			t := c.Targets["alpha"]
			t.ApprovedChoices[0].Model = "model"
			c.Targets["alpha"] = t
		},
		"model_with_hash": func(c *Config) {
			t := c.Targets["alpha"]
			t.ApprovedChoices[0].Model = "p/m#max"
			c.Targets["alpha"] = t
		},
		"invalid_variant": func(c *Config) {
			t := c.Targets["alpha"]
			t.ApprovedChoices[0].Variant = "bad variant"
			c.Targets["alpha"] = t
		},
		"legacy_invalid_variant": func(c *Config) {
			t := c.Targets["alpha"]
			t.ApprovedChoices = nil
			t.Model = "p/m"
			t.Variant = "--bad"
			c.Targets["alpha"] = t
		},
		"omega_target": func(c *Config) {
			c.Targets = map[string]Target{"omega": c.Targets["alpha"]}
		},
		"omega_upper_target": func(c *Config) {
			c.Targets = map[string]Target{"Omega": c.Targets["alpha"]}
		},
		"malformed_target_label": func(c *Config) {
			c.Targets = map[string]Target{"bad target": c.Targets["alpha"]}
		},
		"case_alias_duplicate": func(c *Config) {
			c.Targets["Alpha"] = Target{
				Workspace: t.TempDir(), Agent: "build", TimeoutSeconds: 30,
				ApprovedChoices: []ModelChoice{{Model: "p/m", Variant: "default", Default: true}},
			}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			c := base()
			mutate(&c)
			if err := c.Validate(); err == nil {
				t.Fatalf("%s accepted invalid config", name)
			}
		})
	}
}

func TestApprovedPolicyRejectsReservedMalformedAndAliasedLabels(t *testing.T) {
	choice := []ModelChoice{{Model: "p/m", Variant: "default", Default: true}}
	mk := func() ApprovedTarget {
		return ApprovedTarget{
			Default:         ModelChoice{Model: "p/m", Variant: "default"},
			ApprovedChoices: choice,
		}
	}
	for _, name := range []string{"omega", "Omega", "OMEGA", "oMeGa", "bad name", "-leading", "a/b", strings.Repeat("a", MaxTargetBytes+1)} {
		p := ApprovedPolicy{Version: 1, Targets: map[string]ApprovedTarget{name: mk()}}
		if err := p.Validate(); err == nil {
			t.Fatalf("approved policy accepted invalid/reserved target %q", name)
		}
	}
	alias := ApprovedPolicy{Version: 1, Targets: map[string]ApprovedTarget{"echo": mk(), "Echo": mk()}}
	if err := alias.Validate(); err == nil || !strings.Contains(err.Error(), "case-only") {
		t.Fatalf("approved policy accepted case-only alias: %v", err)
	}
	valid := ApprovedPolicy{Version: 1, Targets: map[string]ApprovedTarget{
		"echo": mk(), "gamma": mk(), "operator": mk(), "lane-3.v2": mk(),
	}}
	if err := valid.Validate(); err != nil {
		t.Fatalf("approved policy rejected valid arbitrary labels: %v", err)
	}
}

func TestArbitraryTargetLabelsBeyondSixConfiguredAndArmed(t *testing.T) {
	targets := []string{"alpha", "bravo", "charlie", "delta", "echo", "gamma", "operator", "zeta"}
	cfg := Config{Targets: map[string]Target{}}
	for _, name := range targets {
		cfg.Targets[name] = Target{
			Workspace: t.TempDir(), Agent: "build", TimeoutSeconds: 20,
			ApprovedChoices: []ModelChoice{{Model: name + "/model", Variant: "default", Default: true}},
		}
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("eight valid targets rejected: %v", err)
	}
	if err := cfg.Policy().Validate(); err != nil {
		t.Fatalf("derived eight-target policy rejected: %v", err)
	}
	if got := len(cfg.TargetNames()); got != len(targets) {
		t.Fatalf("configured targets = %d, want %d", got, len(targets))
	}
	for _, name := range targets {
		ch, err := cfg.Policy().ResolveSelection(name, "", "")
		if err != nil || ch.Model != name+"/model" || ch.Variant != "default" {
			t.Fatalf("%s default selection = (%+v,%v)", name, ch, err)
		}
	}
	// Target-local model choices never cross targets, including arbitrary
	// and `operator` labels.
	if _, err := cfg.Policy().ResolveSelection("echo", "gamma/model", "default"); err == nil {
		t.Fatal("echo accepted gamma's approved model pair")
	}
	if _, err := cfg.Policy().ResolveSelection("operator", "echo/model", "default"); err == nil {
		t.Fatal("operator label accepted echo's approved model pair")
	}
	if _, err := cfg.Policy().ResolveSelection("omega", "", ""); err == nil {
		t.Fatal("reserved omega resolved as a configured target")
	}

	dm, _ := armTestDB(t)
	status, err := ArmPilot(dm, cfg, ArmParams{
		MaxTotalLaunches: 8, MaxInflight: 2, MinIntervalSeconds: 0, MaxQueue: 4,
	})
	if err != nil {
		t.Fatalf("arm eight-target config: %v", err)
	}
	if status.ApprovedChoices == nil || len(status.ApprovedChoices.Targets) != len(targets) {
		t.Fatalf("armed approved policy = %+v", status.ApprovedChoices)
	}
	if status.MaxInflight != 2 || status.MaxQueue != 4 || status.MaxTotalLaunches != 8 {
		t.Fatalf("armed bounds changed: %+v", status)
	}
	stored, present, err := LoadArmedPolicy(dm)
	if err != nil || !present || stored.Validate() != nil || len(stored.Targets) != len(targets) {
		t.Fatalf("stored armed policy = present=%v err=%v policy=%+v", present, err, stored)
	}
}

func TestConfigRefusesOverlappingTargetWorktrees(t *testing.T) {
	wsA := t.TempDir()
	wsB := t.TempDir()
	nested := filepath.Join(wsA, "nested")
	if err := os.Mkdir(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	target := func(ws string) Target {
		return Target{Workspace: ws, Agent: "build", Model: "test/model", TimeoutSeconds: 5}
	}
	cases := map[string]map[string]Target{
		"equal_alpha_bravo": {"alpha": target(wsA), "bravo": target(wsA)},
		"equal_bravo_delta": {"bravo": target(wsA), "delta": target(wsA)},
		"parent_child":      {"bravo": target(wsA), "delta": target(nested)},
		"child_parent":      {"delta": target(nested), "bravo": target(wsA)},
	}
	for name, targets := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := Config{Targets: targets}
			if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "separate worktree") {
				t.Fatalf("%s accepted or error unclear: %v", name, err)
			}
		})
	}
	distinct := Config{Targets: map[string]Target{
		"alpha": target(wsA), "bravo": target(wsB), "charlie": target(t.TempDir()), "delta": target(t.TempDir()),
	}}
	if err := distinct.Validate(); err != nil {
		t.Fatalf("distinct worktrees refused: %v", err)
	}
	dm, _ := armTestDB(t)
	if _, err := ArmPilot(dm, Config{Targets: map[string]Target{"bravo": target(wsA), "delta": target(wsA)}}, ArmParams{MaxTotalLaunches: 1}); err == nil {
		t.Fatal("arm accepted overlapping target worktrees")
	}
	if LoadPilotSettings(dm).Enabled {
		t.Fatal("refused overlapping-worktree arm enabled activation")
	}
}

func TestExtendedTargetsPreserveArmedPolicyAndLimits(t *testing.T) {
	dm, _ := armTestDB(t)
	cfgV1 := selectionConfig(t)
	if err := cfgV1.Validate(); err != nil {
		t.Fatal(err)
	}
	params := ArmParams{MaxTotalLaunches: 6, MaxInflight: 2, MinIntervalSeconds: 30, MaxQueue: 3, Now: time.Unix(1_800_000_000, 0)}
	statusV1, err := ArmPilot(dm, cfgV1, params)
	if err != nil {
		t.Fatalf("arm v1: %v", err)
	}
	oldPolicy, present, err := LoadArmedPolicy(dm)
	if err != nil || !present {
		t.Fatalf("load v1 policy: present=%v err=%v", present, err)
	}
	if err := oldPolicy.Validate(); err != nil {
		t.Fatalf("v1 armed policy invalid: %v", err)
	}
	if len(cfgV1.Policy().Targets) != 2 {
		t.Fatalf("base config implicitly gained targets: %+v", cfgV1.Policy().Targets)
	}
	if _, err := cfgV1.Policy().ResolveSelection("bravo", "", ""); err == nil {
		t.Fatal("unconfigured bravo resolved")
	}

	cfgV2 := Config{Targets: map[string]Target{}}
	for name, target := range cfgV1.Targets {
		cfgV2.Targets[name] = target
	}
	cfgV2.Targets["bravo"] = Target{
		Workspace: t.TempDir(), Agent: "build", TimeoutSeconds: 20,
		ApprovedChoices: []ModelChoice{{Model: "bravo/model", Variant: "max", Default: true}},
	}
	cfgV2.Targets["delta"] = Target{
		Workspace: t.TempDir(), Agent: "build", TimeoutSeconds: 20,
		ApprovedChoices: []ModelChoice{{Model: "delta/model", Variant: "default", Default: true}},
	}
	if err := cfgV2.Validate(); err != nil {
		t.Fatalf("extended config invalid: %v", err)
	}
	if _, err := cfgV2.Policy().ResolveSelection("bravo", "test/model", "max"); err == nil {
		t.Fatal("bravo accepted alpha's approved pair")
	}
	if got, err := cfgV2.Policy().ResolveSelection("bravo", "", ""); err != nil || got.Model != "bravo/model" || got.Variant != "max" {
		t.Fatalf("bravo default selection = (%+v,%v)", got, err)
	}
	if err := oldPolicy.Validate(); err != nil {
		t.Fatalf("existing alpha/charlie armed policy no longer validates: %v", err)
	}

	statusV2, err := ArmPilot(dm, cfgV2, params)
	if err != nil {
		t.Fatalf("re-arm extended config: %v", err)
	}
	if statusV2.MaxInflight != params.MaxInflight || statusV2.MinIntervalSeconds != params.MinIntervalSeconds ||
		statusV2.MaxQueue != params.MaxQueue || statusV2.MaxTotalLaunches != params.MaxTotalLaunches {
		t.Fatalf("re-arm changed caps: v1=%+v v2=%+v", statusV1, statusV2)
	}
	if statusV2.ApprovedChoices == nil || len(statusV2.ApprovedChoices.Targets) != 4 {
		t.Fatalf("extended approved policy = %+v", statusV2.ApprovedChoices)
	}
	for _, name := range []string{"alpha", "charlie"} {
		before, _ := json.Marshal(statusV1.ApprovedChoices.Targets[name])
		after, _ := json.Marshal(statusV2.ApprovedChoices.Targets[name])
		if string(before) != string(after) {
			t.Fatalf("existing target %s policy changed: before=%s after=%s", name, before, after)
		}
	}
}

func TestPolicyResolveSelectionExactPairs(t *testing.T) {
	cfg := selectionConfig(t)
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	p := cfg.Policy()
	def, err := p.ResolveSelection("alpha", "", "")
	if err != nil || def.Model != "test/model" || def.Variant != "default" {
		t.Fatalf("default resolve = (%+v,%v)", def, err)
	}
	max, err := p.ResolveSelection("alpha", "test/model", "max")
	if err != nil || max.Variant != "max" {
		t.Fatalf("approved pair resolve = (%+v,%v)", max, err)
	}
	for _, bad := range []struct{ target, model, variant string }{
		{"alpha", "test/model", ""},
		{"alpha", "", "max"},
		{"alpha", "test/other", "max"},
		{"alpha", "p/m", "max"},
		{"charlie", "legacy/model", "max"},
		{"alpha", "bad model", "max"},
		{"dave", "", ""},
	} {
		if _, err := p.ResolveSelection(bad.target, bad.model, bad.variant); err == nil {
			t.Errorf("unapproved selection %+v accepted", bad)
		}
	}
	if _, err := p.RevalidateSelection("alpha", "", ""); err == nil {
		t.Fatal("empty persisted selection passed revalidation")
	}
	if got, err := p.RevalidateSelection("alpha", "test/model", "default"); err != nil || got.Variant != "default" {
		t.Fatalf("revalidate approved = (%+v,%v)", got, err)
	}
	if ModelArg(ModelChoice{Model: "p/m", Variant: "default"}) != "p/m" ||
		ModelArg(ModelChoice{Model: "p/m", Variant: "max"}) != "p/m#max" {
		t.Fatal("ModelArg native variant rendering mismatch")
	}
}

func armTestDB(t *testing.T) (*core.DatabaseManager, string) {
	t.Helper()
	dm := core.NewTestDM(t)
	project := "cpj-3434343434343434"
	if _, err := dm.SQLDB().Exec(`INSERT INTO projects (id) VALUES (?)`, project); err != nil {
		t.Fatal(err)
	}
	return dm, project
}

func insertActivationBudgetRow(t *testing.T, dm *core.DatabaseManager, project, target, reqSuffix string, attempts ...string) {
	t.Helper()
	now := time.Now().Unix()
	reqID := "req-" + reqSuffix
	msgID := "msg-" + reqSuffix
	if _, err := dm.SQLDB().Exec(
		`INSERT INTO activation_requests
		 (id, project_id, requester, target, message_id, reason, idempotency_key, state, epoch, created_at)
		 VALUES (?, ?, 'omega', ?, ?, 'budget fixture', ?, 'queued', 1, ?)`,
		reqID, project, target, msgID, "budget-key-"+reqSuffix, now,
	); err != nil {
		t.Fatal(err)
	}
	for i, session := range attempts {
		attID := fmt.Sprintf("att-%s%02x", reqSuffix, i)
		if _, err := dm.SQLDB().Exec(
			`INSERT INTO activation_attempts
			 (id, request_id, attempt, claim_epoch, owner, native_session_id, state, created_at)
			 VALUES (?, ?, ?, 1, ?, ?, 'succeeded', ?)`,
			attID, reqID, i+1, core.ActivationSchedulerOwner, session, now,
		); err != nil {
			t.Fatal(err)
		}
	}
}

func TestArmDisarmBudgetAndPolicySnapshot(t *testing.T) {
	dm, project := armTestDB(t)
	cfgPath := filepath.Join(t.TempDir(), "activation-launch.json")
	cfg := selectionConfig(t)
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	rawCfg, _ := json.Marshal(cfg)
	if err := os.WriteFile(cfgPath, rawCfg, 0o600); err != nil {
		t.Fatal(err)
	}

	// Default is disabled with no budget.
	initial := LoadPilotSettings(dm)
	if initial.Enabled || initial.MaxTotalLaunches != 0 {
		t.Fatalf("default pilot settings not disabled: %+v", initial)
	}
	// Existing rows at arm time form the baseline, not budget usage.
	insertActivationBudgetRow(t, dm, project, "alpha", "00000000000000a1")

	// Invalid arm inputs fail closed without enabling or writing policy.
	for _, p := range []ArmParams{
		{MaxTotalLaunches: 0},
		{MaxTotalLaunches: -1},
		{MaxTotalLaunches: MaxPilotLaunches + 1},
		{MaxTotalLaunches: 1, MaxInflight: MaxPilotInflight + 1},
		{MaxTotalLaunches: 1, MaxQueue: MaxPilotQueue + 1},
		{MaxTotalLaunches: 1, MinIntervalSeconds: -1},
	} {
		if _, err := ArmPilot(dm, cfg, p); err == nil {
			t.Fatalf("invalid arm params accepted: %+v", p)
		}
	}
	if LoadPilotSettings(dm).Enabled {
		t.Fatal("invalid arm attempt enabled the pilot")
	}

	armedAt := time.Unix(1_800_000_000, 0)
	status, err := ArmPilot(dm, cfg, ArmParams{
		MaxTotalLaunches: 2, MaxInflight: 1, MinIntervalSeconds: 30, MaxQueue: 3, Now: armedAt,
	})
	if err != nil {
		t.Fatalf("ArmPilot: %v", err)
	}
	if !status.Enabled || !status.PolicyValid || status.ArmedAt != armedAt.Unix() ||
		status.MaxTotalLaunches != 2 || status.Budget.Used != 0 || status.Budget.Remaining != 2 {
		t.Fatalf("armed status = %+v", status)
	}
	if status.ApprovedChoices == nil || status.ApprovedChoices.Targets["alpha"].Default.Variant != "default" {
		t.Fatalf("armed approved choices = %+v", status.ApprovedChoices)
	}
	// The stored sanitised snapshot contains no workspace, prompt or binary.
	storedCfg, err := dm.GetSystemConfig(ConfigKeyPolicy)
	if err != nil {
		t.Fatal(err)
	}
	policyRaw, _ := storedCfg["raw_json"].(string)
	for _, forbidden := range []string{cfg.Targets["alpha"].Workspace, "SECRET operator prompt", "opencode"} {
		if strings.Contains(policyRaw, forbidden) {
			t.Fatalf("armed policy snapshot leaked %q: %s", forbidden, policyRaw)
		}
	}
	jsonStatus, _ := json.Marshal(status)
	for _, forbidden := range []string{cfg.Targets["alpha"].Workspace, "SECRET operator prompt"} {
		if strings.Contains(string(jsonStatus), forbidden) {
			t.Fatalf("pilot status leaked operator detail %q", forbidden)
		}
	}

	// Relative budget counts: new admissions + distinct launch sessions.
	insertActivationBudgetRow(t, dm, project, "charlie", "00000000000000b1", "ses_budget_1")
	budget, err := ReadPilotBudget(dm, LoadPilotSettings(dm))
	if err != nil {
		t.Fatal(err)
	}
	if budget.RequestsAdmitted != 1 || budget.LaunchesPerformed != 1 || budget.Used != 1 || budget.Remaining != 1 || budget.Exhausted {
		t.Fatalf("budget after one admission+launch = %+v", budget)
	}
	// Multiple attempts sharing one native session count as one launch.
	insertActivationBudgetRow(t, dm, project, "charlie", "00000000000000b2", "ses_budget_1")
	// Two requests coalesced into one session: max(requests=2, launches=1)=2.
	budget, _ = ReadPilotBudget(dm, LoadPilotSettings(dm))
	if budget.RequestsAdmitted != 2 || budget.LaunchesPerformed != 1 || budget.Used != 2 || !budget.Exhausted || budget.Remaining != 0 {
		t.Fatalf("coalesced budget = %+v", budget)
	}

	// Operator status reports config match and sanitised policy.
	opStatus, matches, err := ReadPilotStatusForOperator(dm, cfgPath)
	if err != nil || !matches || !opStatus.Enabled || opStatus.ApprovedChoices == nil {
		t.Fatalf("operator status matches=%v err=%v status=%+v", matches, err, opStatus)
	}

	// Disarm is the safe kill switch: enabled=0 only, preserving policy,
	// limits, budget state and ledger rows.
	disarmed, err := DisarmPilot(dm)
	if err != nil {
		t.Fatal(err)
	}
	if disarmed.Enabled {
		t.Fatal("disarmed pilot still enabled")
	}
	settings := LoadPilotSettings(dm)
	if settings.MaxTotalLaunches != 2 || settings.MaxInflight != 1 || settings.MinIntervalSeconds != 30 ||
		settings.MaxQueue != 3 || settings.ArmedAt != armedAt.Unix() {
		t.Fatalf("disarm changed preserved limits: %+v", settings)
	}
	policy, present, err := LoadArmedPolicy(dm)
	if err != nil || !present || policy.Validate() != nil {
		t.Fatalf("disarm removed/corrupted armed policy: present=%v err=%v", present, err)
	}
	budget, _ = ReadPilotBudget(dm, settings)
	if budget.Used != 2 || !budget.Exhausted {
		t.Fatalf("disarm reset budget: %+v", budget)
	}
	var reqCount int
	if err := dm.QueryRowTracked(`SELECT COUNT(*) FROM activation_requests`).Scan(&reqCount); err != nil || reqCount != 3 {
		t.Fatalf("disarm mutated ledger: count=%d err=%v", reqCount, err)
	}

	// Remote policy resolution prefers the armed snapshot even with no file.
	t.Setenv(EnvConfigPath, filepath.Join(t.TempDir(), "absent.json"))
	p, source, err := ResolvePolicyForRemote(dm, "")
	if err != nil || source != "armed" || !PolicyMatches(cfg, p) {
		t.Fatalf("remote armed policy = source=%s err=%v p=%+v", source, err, p)
	}
}

func TestResolvePolicyForRemoteFallbackAndCorruption(t *testing.T) {
	dm, _ := armTestDB(t)
	// No armed snapshot: falls back to the configured file.
	cfg := selectionConfig(t)
	cfgPath := filepath.Join(t.TempDir(), "activation-launch.json")
	rawCfg, _ := json.Marshal(cfg)
	if err := os.WriteFile(cfgPath, rawCfg, 0o600); err != nil {
		t.Fatal(err)
	}
	p, source, err := ResolvePolicyForRemote(dm, cfgPath)
	if err != nil || source != "config_file" || p.Targets["alpha"].Default.Variant != "default" {
		t.Fatalf("fallback policy source=%s err=%v p=%+v", source, err, p)
	}
	// Corrupted stored snapshot fails closed rather than falling back.
	if err := dm.WithTx(func(node core.DBNode) error {
		return writeActivationConfigTx(node, ConfigKeyPolicy, "{not-json")
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ResolvePolicyForRemote(dm, cfgPath); err == nil {
		t.Fatal("corrupted armed policy snapshot accepted")
	}
}
