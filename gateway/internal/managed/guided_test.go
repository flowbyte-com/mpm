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
	if len(cfg.Operations) != 23 || cfg.Identity.AgentID != "omega" {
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
	if cfg.Identity.Address != "omega" || len(cfg.Operations) != 23 {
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

func copyReleaseForTest(t *testing.T, srcRelease, dstRelease string) string {
	t.Helper()
	for _, rel := range []string{
		"bin/mpm-gateway",
		"trusted/mpm-mcp",
		"trusted/launch-sandbox.py",
		"trusted/tunnel-client-official",
	} {
		raw, err := os.ReadFile(filepath.Join(srcRelease, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		dst := filepath.Join(dstRelease, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, raw, 0700); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dstRelease, "bin", "mpm-gateway")
}

func TestGuidedSetupAdoptReleasePreservesStateAndBacksUp(t *testing.T) {
	old := newGuidedFixture(t)
	o := old.options()
	testCredential(&o, "sk-adopt-release-secret")
	first, err := GuidedSetup(o)
	if err != nil {
		t.Fatal(err)
	}
	oldRaw, _ := os.ReadFile(first.ConfigPath)
	oldManifest, _ := os.ReadFile(filepath.Join(old.state, "launch-manifest.json"))
	credentialPath := filepath.Join(old.state, "runtime.key")
	beforeCred, _ := os.ReadFile(credentialPath)
	auditPath := filepath.Join(old.pilot, "audit", "gateway.log")
	const auditBody = "{\"category\":\"prior-audit\"}\n"
	if err := os.WriteFile(auditPath, []byte(auditBody), 0600); err != nil {
		t.Fatal(err)
	}

	// A distinct release directory with the same approved component bytes.
	newRelease := filepath.Join(t.TempDir(), "new release with spaces")
	newExe := copyReleaseForTest(t, old.release, newRelease)

	adopt := old.options()
	adopt.Exe = newExe
	adopt.AdoptRelease = true
	res, err := GuidedSetup(adopt)
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != "adopted-release" || res.ConfigPath != first.ConfigPath {
		t.Fatalf("adoption result = %+v", res)
	}
	cfg, err := config.Load(res.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Backend.Binary != filepath.Join(newRelease, "trusted", "mpm-mcp") ||
		cfg.Tunnel.ClientExecutable != filepath.Join(newRelease, "trusted", "tunnel-client-official") ||
		cfg.Managed.LauncherPath != filepath.Join(newRelease, "trusted", "launch-sandbox.py") ||
		cfg.Managed.ConfigPath != first.ConfigPath ||
		cfg.Managed.ManifestPath != filepath.Join(old.state, "launch-manifest.json") {
		t.Fatalf("adopted release paths = backend=%s tunnel=%s launcher=%s config=%s manifest=%s",
			cfg.Backend.Binary, cfg.Tunnel.ClientExecutable, cfg.Managed.LauncherPath,
			cfg.Managed.ConfigPath, cfg.Managed.ManifestPath)
	}
	if cfg.Mode != old.options().Mode || cfg.Backend.PilotRoot != old.pilot ||
		cfg.Tunnel.ID != old.options().TunnelID ||
		cfg.Tunnel.CredentialRef != "file:"+credentialPath ||
		cfg.Audit.Path != auditPath || cfg.Audit.Root != old.pilot ||
		cfg.Identity.AgentID != "omega" || len(cfg.Operations) != 23 ||
		cfg.Backend.ExposeAllTools != true {
		t.Fatalf("adoption changed preserved settings: %+v", cfg)
	}
	afterCred, _ := os.ReadFile(credentialPath)
	if string(afterCred) != string(beforeCred) {
		t.Fatal("adoption replaced the credential file")
	}
	afterAudit, _ := os.ReadFile(auditPath)
	if string(afterAudit) != auditBody {
		t.Fatal("adoption disturbed audit history")
	}
	backupCfg, err := os.ReadFile(first.ConfigPath + ".pre-adopt-release")
	if err != nil {
		t.Fatal(err)
	}
	if string(backupCfg) != string(oldRaw) {
		t.Fatal("config backup is not the pre-adoption bytes")
	}
	backupManifest, err := os.ReadFile(filepath.Join(old.state, "launch-manifest.json.pre-adopt-release"))
	if err != nil {
		t.Fatal(err)
	}
	if string(backupManifest) != string(oldManifest) {
		t.Fatal("manifest backup is not the pre-adoption bytes")
	}
	for _, p := range []string{first.ConfigPath, first.ConfigPath + ".pre-adopt-release",
		filepath.Join(old.state, "launch-manifest.json"), filepath.Join(old.state, "launch-manifest.json.pre-adopt-release")} {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0600 {
			t.Fatalf("%s mode = %o, want 0600", p, st.Mode().Perm())
		}
	}
	manifestNow, _ := os.ReadFile(filepath.Join(old.state, "launch-manifest.json"))
	manifest, err := install.ManifestBytes(mustDiscover(t, newExe, old.pins), old.pilot)
	if err != nil {
		t.Fatal(err)
	}
	if string(manifestNow) != string(manifest) ||
		!strings.Contains(string(manifestNow), filepath.Join(newRelease, "bin", "mpm-gateway")) {
		t.Fatalf("adopted manifest was not bound to the new release: %s", manifestNow)
	}

	// Idempotent retry must not disturb the backup or rewrite the config.
	second, err := GuidedSetup(adopt)
	if err != nil {
		t.Fatal(err)
	}
	if second.Action != "unchanged" {
		t.Fatalf("second adoption action = %s", second.Action)
	}
	backupCfg2, _ := os.ReadFile(first.ConfigPath + ".pre-adopt-release")
	if string(backupCfg2) != string(oldRaw) {
		t.Fatal("idempotent retry altered the rollback backup")
	}

	// Explicit rollback: restore the pre-adoption config and manifest copies.
	// The restored config validates and names the prior release paths again.
	if err := os.WriteFile(first.ConfigPath, backupCfg2, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old.state, "launch-manifest.json"), backupManifest, 0600); err != nil {
		t.Fatal(err)
	}
	restored, err := config.Load(first.ConfigPath)
	if err != nil {
		t.Fatalf("restored pre-adoption config invalid: %v", err)
	}
	if restored.Backend.Binary != filepath.Join(old.release, "trusted", "mpm-mcp") ||
		restored.Tunnel.ClientExecutable != filepath.Join(old.release, "trusted", "tunnel-client-official") {
		t.Fatalf("restored config did not return to the prior release paths: %+v", restored)
	}
	restoredManifest, _ := os.ReadFile(filepath.Join(old.state, "launch-manifest.json"))
	if string(restoredManifest) != string(oldManifest) {
		t.Fatal("restored manifest differs from the pre-adoption manifest")
	}
}

func mustDiscover(t *testing.T, exe string, pins install.Pins) *install.Layout {
	t.Helper()
	l, err := install.Discover(exe, pins)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestGuidedSetupAdoptReleaseRefusesMissingOrChangedAssets(t *testing.T) {
	old := newGuidedFixture(t)
	o := old.options()
	testCredential(&o, "sk-adopt-refuse")
	first, err := GuidedSetup(o)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(first.ConfigPath)

	newRelease := filepath.Join(t.TempDir(), "new release")
	newExe := copyReleaseForTest(t, old.release, newRelease)
	if err := os.WriteFile(filepath.Join(newRelease, "trusted", "mpm-mcp"), []byte("substituted"), 0700); err != nil {
		t.Fatal(err)
	}
	adopt := old.options()
	adopt.Exe = newExe
	adopt.AdoptRelease = true
	if _, err := GuidedSetup(adopt); err == nil || !strings.Contains(err.Error(), "identity changed") {
		t.Fatalf("changed release asset accepted: %v", err)
	}
	after, _ := os.ReadFile(first.ConfigPath)
	if string(after) != string(before) {
		t.Fatal("failed adoption modified config")
	}

	// No existing config: --adopt-release is not a creation mode.
	fresh := newGuidedFixture(t)
	noConfig := fresh.options()
	noConfig.AdoptRelease = true
	if _, err := GuidedSetup(noConfig); err == nil || !strings.Contains(err.Error(), "requires an existing approved config") {
		t.Fatalf("adopt-release without existing config = %v", err)
	}

	// --adopt-release and --adopt-from are ambiguous.
	both := old.options()
	both.AdoptRelease = true
	both.AdoptFrom = first.ConfigPath
	if _, err := GuidedSetup(both); err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("combined adoption flags accepted: %v", err)
	}
}
