package managed

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
	"github.com/flowbyte-com/mpm-gateway/internal/install"
)

type guidedFixture struct {
	release string
	exe     string
	pins    install.Pins
	state   string
	pilot   string
}

func newGuidedFixture(t *testing.T) guidedFixture {
	t.Helper()
	base := filepath.Join(t.TempDir(), "operator area")
	release := filepath.Join(base, "release with spaces")
	bin := filepath.Join(release, "bin")
	trusted := filepath.Join(release, "trusted")
	for _, d := range []string{bin, trusted} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		filepath.Join(bin, "mpm-gateway"):                "gateway fixture bytes",
		filepath.Join(trusted, "mpm-mcp"):                "backend fixture bytes",
		filepath.Join(trusted, "launch-sandbox.py"):      "launcher fixture bytes",
		filepath.Join(trusted, "tunnel-client-official"): "client fixture bytes",
	}
	for p, content := range files {
		if err := os.WriteFile(p, []byte(content), 0700); err != nil {
			t.Fatal(err)
		}
	}
	sum := func(p string) string {
		s, err := install.Digest(p)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	state := filepath.Join(base, "state with spaces")
	pilot := filepath.Join(base, "pilot with spaces")
	if err := os.MkdirAll(filepath.Join(pilot, "src", "db"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pilot, "src", "db", "mpm.db"), []byte("db"), 0600); err != nil {
		t.Fatal(err)
	}
	return guidedFixture{
		release: release,
		exe:     filepath.Join(bin, "mpm-gateway"),
		pins: install.Pins{
			BackendSHA256:      sum(filepath.Join(trusted, "mpm-mcp")),
			TunnelClientSHA256: sum(filepath.Join(trusted, "tunnel-client-official")),
		},
		state: state, pilot: pilot,
	}
}

func (f guidedFixture) options() GuidedOptions {
	return GuidedOptions{
		StateDir: f.state, Mode: config.ModeSyntheticPilot, PilotRoot: f.pilot,
		TunnelID: "tunnel_0123456789abcdef0123456789abcdef", Exe: f.exe,
		ExposeAllTools: true, pinsOverride: f.pins,
		Prompt: func(string, bool) (string, error) { return "unused", nil },
		Env:    func(string) string { return "" },
	}
}

func testCredential(o *GuidedOptions, value string) {
	o.Env = func(name string) string {
		if name == "OPENAI_TUNNEL_API_KEY" {
			return value
		}
		return ""
	}
}

func TestGuidedSetupCreatesPrivateConfigAndArtifacts(t *testing.T) {
	f := newGuidedFixture(t)
	o := f.options()
	secret := "sk-guided-secret-value"
	testCredential(&o, secret)
	res, err := GuidedSetup(o)
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != "created" || res.Mode != config.ModeSyntheticPilot {
		t.Fatalf("unexpected result: %+v", res)
	}
	st, err := os.Stat(res.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0600 {
		t.Fatalf("config mode = %o", st.Mode().Perm())
	}
	raw, _ := os.ReadFile(res.ConfigPath)
	if strings.Contains(string(raw), secret) {
		t.Fatal("literal credential written to config")
	}
	cfg, err := config.Load(res.ConfigPath)
	if err != nil {
		t.Fatalf("generated config invalid: %v", err)
	}
	if cfg.Tunnel.CredentialRef != "file:"+filepath.Join(f.state, "runtime.key") {
		t.Fatalf("unexpected credential reference: %s", cfg.Tunnel.CredentialRef)
	}
	if len(cfg.Operations) != 18 || cfg.Identity.AgentID != "omega" {
		t.Fatalf("authority drifted: ops=%d identity=%s", len(cfg.Operations), cfg.Identity.AgentID)
	}
	for _, p := range []string{
		filepath.Join(f.state, "launch-manifest.json"),
		filepath.Join(f.pilot, "audit", "gateway.log"),
		filepath.Join(f.state, "runtime.key"),
	} {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatalf("missing artifact %s: %v", p, err)
		}
		if st.Mode().Perm() != 0600 {
			t.Fatalf("artifact %s mode = %o", p, st.Mode().Perm())
		}
	}
}

func TestGuidedSetupIdempotentRetryPreservesAuditAndCredential(t *testing.T) {
	f := newGuidedFixture(t)
	o := f.options()
	testCredential(&o, "sk-retry-secret")
	first, err := GuidedSetup(o)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(first.ConfigPath)
	audit := filepath.Join(f.pilot, "audit", "gateway.log")
	if err := os.WriteFile(audit, []byte("{\"category\":\"prior\"}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	second, err := GuidedSetup(o)
	if err != nil {
		t.Fatal(err)
	}
	if second.Action != "unchanged" {
		t.Fatalf("retry action = %s", second.Action)
	}
	after, _ := os.ReadFile(first.ConfigPath)
	if string(before) != string(after) {
		t.Fatal("retry rewrote config")
	}
	gotAudit, _ := os.ReadFile(audit)
	if string(gotAudit) != "{\"category\":\"prior\"}\n" {
		t.Fatal("retry disturbed audit history")
	}
}

func TestGuidedSetupAdoptsExistingConfig(t *testing.T) {
	f := newGuidedFixture(t)
	o := f.options()
	testCredential(&o, "sk-adopt-secret")
	src, err := GuidedSetup(o)
	if err != nil {
		t.Fatal(err)
	}
	srcKey, _ := os.ReadFile(filepath.Join(f.state, "runtime.key"))
	adoptOpts := f.options()
	adoptOpts.ConfigPath = filepath.Join(f.state, "adopted", "gateway.json")
	adoptOpts.AdoptFrom = src.ConfigPath
	res, err := GuidedSetup(adoptOpts)
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != "adopted" {
		t.Fatalf("adopt action = %s", res.Action)
	}
	adoptedKey, _ := os.ReadFile(filepath.Join(f.state, "runtime.key"))
	if string(srcKey) != string(adoptedKey) {
		t.Fatal("adoption replaced the credential")
	}
	cfg, err := config.Load(res.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Managed.ConfigPath != res.ConfigPath || cfg.Tunnel.ID != o.TunnelID {
		t.Fatalf("adoption lost identity/path: %+v", cfg.Managed)
	}
}

func TestGuidedSetupRefusesInvalidExistingConfig(t *testing.T) {
	f := newGuidedFixture(t)
	o := f.options()
	cfgPath := filepath.Join(f.state, "gateway.json")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte("not json"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := GuidedSetup(o); err == nil || !strings.Contains(err.Error(), "not overwritten") {
		t.Fatalf("invalid existing config not refused: %v", err)
	}
	got, _ := os.ReadFile(cfgPath)
	if string(got) != "not json" {
		t.Fatal("invalid config was modified")
	}
}

func TestGuidedSetupUsesPrivatePrompt(t *testing.T) {
	f := newGuidedFixture(t)
	o := f.options()
	prompted := false
	o.Prompt = func(prompt string, secret bool) (string, error) {
		if !secret {
			return o.TunnelID, nil
		}
		prompted = true
		return "sk-prompt-secret", nil
	}
	o.CredentialRef = ""
	o.TunnelID = ""
	res, err := GuidedSetup(o)
	if err != nil {
		t.Fatal(err)
	}
	if !prompted {
		t.Fatal("private credential prompt not used")
	}
	raw, _ := os.ReadFile(res.ConfigPath)
	if strings.Contains(string(raw), "sk-prompt-secret") {
		t.Fatal("prompted secret leaked into config")
	}
}

func TestGuidedSetupRefusesChangedApprovalAndLiteralCredential(t *testing.T) {
	f := newGuidedFixture(t)
	o := f.options()
	testCredential(&o, "sk-value")
	backend := filepath.Join(f.release, "trusted", "mpm-mcp")
	if err := os.WriteFile(backend, []byte("substituted backend"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := GuidedSetup(o); err == nil || !strings.Contains(err.Error(), "identity changed") {
		t.Fatalf("changed approved binary not refused: %v", err)
	}
	f = newGuidedFixture(t)
	o = f.options()
	o.CredentialRef = "literalSecretWithoutReference"
	if _, err := GuidedSetup(o); err == nil {
		t.Fatal("literal credential reference accepted")
	}
}

func TestGuidedSetupLiveModeUsesAuthoritativeRoot(t *testing.T) {
	if _, err := os.Stat(config.ProductionWorkspace); err != nil {
		t.Skip("authoritative root absent outside the operator host")
	}
	f := newGuidedFixture(t)
	o := f.options()
	o.Mode = config.ModeAuthorisedLive
	testCredential(&o, "sk-live-fixture")
	res, err := GuidedSetup(o)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(res.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Mode != config.ModeAuthorisedLive || cfg.Backend.DBPath != "/home/v/.mpm/src/db/mpm.db" {
		t.Fatalf("live config not bound to authoritative root: %+v", cfg.Backend)
	}
	if cfg.Identity.Address != "omega" || len(cfg.Operations) != 18 {
		t.Fatal("fixed identity or allowlist drifted")
	}
	if cfg.Audit.Root == "" || cfg.Audit.Path == "" {
		t.Fatal("separate audit boundary missing")
	}
}

func TestDefaultConfigPathIsStable(t *testing.T) {
	p := DefaultConfigPath()
	if p == "" || strings.Contains(filepath.ToSlash(p), "/releases/") {
		t.Fatalf("unstable default config path: %q", p)
	}
	st, err := os.Stat(filepath.Dir(p))
	if err == nil && !st.IsDir() {
		t.Fatal("default config parent is not a directory")
	}
}

func TestConfigViewRemainsSanitised(t *testing.T) {
	f := newGuidedFixture(t)
	o := f.options()
	testCredential(&o, "sk-view-secret")
	res, err := GuidedSetup(o)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(res.ConfigPath)
	var cfg config.Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	view, _ := json.Marshal(View(&cfg))
	if strings.Contains(string(view), "sk-view-secret") {
		t.Fatal("sanitised view leaked credential")
	}
}
