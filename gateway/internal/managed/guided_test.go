package managed

import (
	"encoding/json"
	"errors"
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
		filepath.Join(bin, "mpm-mcp"):                    "backend fixture bytes",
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
			BackendSHA256:      sum(filepath.Join(bin, "mpm-mcp")),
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
	if len(cfg.Operations) != 28 || cfg.Identity.AgentID != "omega" {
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
	backend := filepath.Join(f.release, "bin", "mpm-mcp")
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
	if cfg.Identity.Address != "omega" || len(cfg.Operations) != 28 {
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
		"bin/mpm-mcp",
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
	if cfg.Backend.Binary != filepath.Join(newRelease, "bin", "mpm-mcp") ||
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
		cfg.Identity.AgentID != "omega" || len(cfg.Operations) != 28 ||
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
	if restored.Backend.Binary != filepath.Join(old.release, "bin", "mpm-mcp") ||
		restored.Tunnel.ClientExecutable != filepath.Join(old.release, "trusted", "tunnel-client-official") {
		t.Fatalf("restored config did not return to the prior release paths: %+v", restored)
	}
	restoredManifest, _ := os.ReadFile(filepath.Join(old.state, "launch-manifest.json"))
	if string(restoredManifest) != string(oldManifest) {
		t.Fatal("restored manifest differs from the pre-adoption manifest")
	}
}

func TestGuidedSetupAdoptReleaseHandlesChangedPinsExplicitly(t *testing.T) {
	old := newGuidedFixture(t)
	firstOpts := old.options()
	testCredential(&firstOpts, "sk-adopt-new-pin")
	first, err := GuidedSetup(firstOpts)
	if err != nil {
		t.Fatal(err)
	}
	oldConfig, _ := os.ReadFile(first.ConfigPath)
	oldManifest, _ := os.ReadFile(filepath.Join(old.state, "launch-manifest.json"))

	// Build a distinct next release whose same-release backend bytes differ,
	// so the new gateway's compiled pin differs from the old config's pin.
	newRelease := filepath.Join(t.TempDir(), "next release with spaces")
	newExe := copyReleaseForTest(t, old.release, newRelease)
	newBackendBytes := []byte("next release backend fixture bytes")
	newBackendPath := filepath.Join(newRelease, "bin", "mpm-mcp")
	if err := os.WriteFile(newBackendPath, newBackendBytes, 0700); err != nil {
		t.Fatal(err)
	}
	newBackendSum, err := install.Digest(newBackendPath)
	if err != nil {
		t.Fatal(err)
	}
	newPins := install.Pins{
		BackendSHA256:      newBackendSum,
		TunnelClientSHA256: old.pins.TunnelClientSHA256,
	}
	if newBackendSum == old.pins.BackendSHA256 {
		t.Fatal("fixture must change the backend digest")
	}

	adopt := firstOpts
	adopt.Exe = newExe
	adopt.AdoptRelease = true
	adopt.pinsOverride = newPins
	res, err := GuidedSetup(adopt)
	if err != nil {
		t.Fatalf("explicit adoption across changed pins failed closed unexpectedly: %v", err)
	}
	if res.Action != "adopted-release" {
		t.Fatalf("adoption action = %s", res.Action)
	}
	cfg, err := config.Load(first.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Backend.Binary != newBackendPath || cfg.Backend.SHA256 != newBackendSum {
		t.Fatalf("adopted config backend = %s/%s, want %s/%s", cfg.Backend.Binary, cfg.Backend.SHA256, newBackendPath, newBackendSum)
	}
	if cfg.Tunnel.ID != old.options().TunnelID || cfg.Identity.AgentID != "omega" || len(cfg.Operations) != 28 {
		t.Fatalf("adoption changed preserved authority: %+v", cfg)
	}
	gotConfig, _ := os.ReadFile(first.ConfigPath + ".pre-adopt-release")
	if string(gotConfig) != string(oldConfig) {
		t.Fatal("pre-adoption config backup differs from old config")
	}
	gotManifest, _ := os.ReadFile(filepath.Join(old.state, "launch-manifest.json") + ".pre-adopt-release")
	if string(gotManifest) != string(oldManifest) {
		t.Fatal("pre-adoption manifest backup differs from old manifest")
	}
}

func TestGuidedSetupOrdinarySetupDoesNotRepointManifest(t *testing.T) {
	old := newGuidedFixture(t)
	o := old.options()
	testCredential(&o, "sk-ordinary-no-repin")
	first, err := GuidedSetup(o)
	if err != nil {
		t.Fatal(err)
	}
	oldConfig, _ := os.ReadFile(first.ConfigPath)
	oldManifestPath := filepath.Join(old.state, "launch-manifest.json")
	oldManifest, _ := os.ReadFile(oldManifestPath)

	newRelease := filepath.Join(t.TempDir(), "new installed release with spaces")
	newExe := copyReleaseForTest(t, old.release, newRelease)
	ordinary := old.options()
	ordinary.Exe = newExe
	ordinary.AdoptRelease = false
	res, err := GuidedSetup(ordinary)
	if err != nil {
		t.Fatalf("ordinary setup on a same-pin config failed: %v", err)
	}
	if res.Action != "unchanged" {
		t.Fatalf("ordinary setup action = %s, want unchanged", res.Action)
	}
	if got, _ := os.ReadFile(first.ConfigPath); string(got) != string(oldConfig) {
		t.Fatal("ordinary setup rewrote the existing config")
	}
	if got, _ := os.ReadFile(oldManifestPath); string(got) != string(oldManifest) {
		t.Fatal("ordinary setup rewrote the pinned launch manifest to another release")
	}
}

func TestGuidedSetupAdoptReleasePermissionFailuresLeavePairIntact(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission-failure test requires non-root filesystem semantics")
	}
	for _, mode := range []string{"manifest-write", "config-write"} {
		t.Run(mode, func(t *testing.T) {
			old := newGuidedFixture(t)
			o := old.options()
			testCredential(&o, "sk-adopt-permission")
			separateManifestDir := filepath.Join(t.TempDir(), "separate manifest dir")
			o.OverrideManifest = filepath.Join(separateManifestDir, "launch-manifest.json")
			first, err := GuidedSetup(o)
			if err != nil {
				t.Fatal(err)
			}
			configDir := filepath.Dir(first.ConfigPath)
			manifestPath := o.OverrideManifest
			manifestDir := filepath.Dir(manifestPath)
			configBefore, _ := os.ReadFile(first.ConfigPath)
			manifestBefore, _ := os.ReadFile(manifestPath)

			newRelease := filepath.Join(t.TempDir(), "permission next release")
			newExe := copyReleaseForTest(t, old.release, newRelease)
			newBackendPath := filepath.Join(newRelease, "bin", "mpm-mcp")
			if err := os.WriteFile(newBackendPath, []byte("different next backend bytes"), 0700); err != nil {
				t.Fatal(err)
			}
			newBackendSum, _ := install.Digest(newBackendPath)
			adopt := o
			adopt.OverrideManifest = ""
			adopt.Exe = newExe
			adopt.AdoptRelease = true
			adopt.pinsOverride = install.Pins{
				BackendSHA256:      newBackendSum,
				TunnelClientSHA256: old.pins.TunnelClientSHA256,
			}

			readonlyDir := manifestDir
			if mode == "config-write" {
				readonlyDir = configDir
			}
			if err := os.Chmod(readonlyDir, 0500); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = os.Chmod(readonlyDir, 0700) }()
			_, err = GuidedSetup(adopt)
			if err == nil {
				t.Fatalf("adoption with read-only %s unexpectedly succeeded", mode)
			}
			if got, _ := os.ReadFile(first.ConfigPath); string(got) != string(configBefore) {
				t.Fatal("failed adoption changed the existing config")
			}
			if got, _ := os.ReadFile(manifestPath); string(got) != string(manifestBefore) {
				t.Fatal("failed adoption changed the existing manifest")
			}
			for _, p := range []string{
				manifestPath + ".adopt-release-transaction",
				first.ConfigPath + ".adopt-release-transaction",
				first.ConfigPath + ".pre-adopt-release",
				manifestPath + ".pre-adopt-release",
			} {
				if _, err := os.Lstat(p); err == nil {
					t.Fatalf("failed adoption left transaction/backup state at %s", p)
				}
			}
			for _, dir := range []string{configDir, manifestDir} {
				leftovers, _ := filepath.Glob(filepath.Join(dir, ".gateway-setup-*"))
				if len(leftovers) != 0 {
					t.Fatalf("failed adoption left staging files in %s: %v", dir, leftovers)
				}
			}
		})
	}
}

func TestGuidedSetupAdoptReleaseRefusesExistingTransactionMarker(t *testing.T) {
	old := newGuidedFixture(t)
	o := old.options()
	testCredential(&o, "sk-adopt-marker")
	first, err := GuidedSetup(o)
	if err != nil {
		t.Fatal(err)
	}
	oldConfig, _ := os.ReadFile(first.ConfigPath)
	oldManifest, _ := os.ReadFile(filepath.Join(old.state, "launch-manifest.json"))
	marker := first.ConfigPath + ".adopt-release-transaction"
	if err := os.WriteFile(marker, []byte("{\"version\":1}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	newRelease := filepath.Join(t.TempDir(), "marker next release")
	newExe := copyReleaseForTest(t, old.release, newRelease)
	adopt := o
	adopt.Exe = newExe
	adopt.AdoptRelease = true
	if _, err := GuidedSetup(adopt); err == nil || !strings.Contains(err.Error(), "unfinished adoption transaction marker") {
		t.Fatalf("existing adoption marker not refused fail-closed: %v", err)
	}
	if got, _ := os.ReadFile(first.ConfigPath); string(got) != string(oldConfig) {
		t.Fatal("marker refusal changed config")
	}
	if got, _ := os.ReadFile(filepath.Join(old.state, "launch-manifest.json")); string(got) != string(oldManifest) {
		t.Fatal("marker refusal changed manifest")
	}
}

func TestGuidedSetupRefusesTransactionMarkerOnUnchangedAndOrdinarySetup(t *testing.T) {
	f := newGuidedFixture(t)
	o := f.options()
	testCredential(&o, "sk-marker-unchanged")
	first, err := GuidedSetup(o)
	if err != nil {
		t.Fatal(err)
	}
	oldConfig, _ := os.ReadFile(first.ConfigPath)
	oldManifestPath := filepath.Join(f.state, "launch-manifest.json")
	oldManifest, _ := os.ReadFile(oldManifestPath)
	marker := first.ConfigPath + ".adopt-release-transaction"
	if err := os.WriteFile(marker, []byte("{\"version\":1}\n"), 0600); err != nil {
		t.Fatal(err)
	}

	// Ordinary setup on an existing already-matching config must refuse.
	if _, err := GuidedSetup(o); err == nil || !strings.Contains(err.Error(), "unfinished adoption transaction marker") {
		t.Fatalf("ordinary setup ignored adoption marker: %v", err)
	}
	// Explicit --adopt-release on an already-matching config (the unchanged
	// retry branch) must refuse too, without clearing the marker.
	unchangedAdopt := o
	unchangedAdopt.AdoptRelease = true
	if _, err := GuidedSetup(unchangedAdopt); err == nil || !strings.Contains(err.Error(), "unfinished adoption transaction marker") {
		t.Fatalf("unchanged adopt-release ignored adoption marker: %v", err)
	}
	if got, _ := os.ReadFile(first.ConfigPath); string(got) != string(oldConfig) {
		t.Fatal("marker refusal changed config")
	}
	if got, _ := os.ReadFile(oldManifestPath); string(got) != string(oldManifest) {
		t.Fatal("marker refusal changed manifest")
	}
	if _, err := os.Lstat(marker); err != nil {
		t.Fatalf("marker was silently cleared or removed: %v", err)
	}
	if _, err := os.Lstat(first.ConfigPath + ".pre-adopt-release"); err == nil {
		t.Fatal("marker refusal created adoption backup material")
	}
}

func newChangedAdoption(t *testing.T, overrideManifest bool) (guidedFixture, GuidedOptions, string, string) {
	t.Helper()
	old := newGuidedFixture(t)
	o := old.options()
	testCredential(&o, "sk-adopt-rename")
	if overrideManifest {
		o.OverrideManifest = filepath.Join(t.TempDir(), "separate manifest dir", "launch-manifest.json")
	}
	first, err := GuidedSetup(o)
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := o.OverrideManifest
	if manifestPath == "" {
		manifestPath = filepath.Join(old.state, "launch-manifest.json")
	}
	newRelease := filepath.Join(t.TempDir(), "rename next release with spaces")
	newExe := copyReleaseForTest(t, old.release, newRelease)
	newBackendPath := filepath.Join(newRelease, "bin", "mpm-mcp")
	if err := os.WriteFile(newBackendPath, []byte("different next backend for rename tests"), 0700); err != nil {
		t.Fatal(err)
	}
	newBackendSum, err := install.Digest(newBackendPath)
	if err != nil {
		t.Fatal(err)
	}
	adopt := o
	adopt.OverrideManifest = ""
	adopt.Exe = newExe
	adopt.AdoptRelease = true
	adopt.pinsOverride = install.Pins{
		BackendSHA256:      newBackendSum,
		TunnelClientSHA256: old.pins.TunnelClientSHA256,
	}
	return old, adopt, first.ConfigPath, manifestPath
}

func TestGuidedSetupAdoptReleaseManifestRenameFailureLeavesPairUnchanged(t *testing.T) {
	_, adopt, configPath, manifestPath := newChangedAdoption(t, false)
	configBefore, _ := os.ReadFile(configPath)
	manifestBefore, _ := os.ReadFile(manifestPath)
	origRename := renameStagedFile
	t.Cleanup(func() { renameStagedFile = origRename })
	renameStagedFile = func(old, new string) error {
		if new == manifestPath {
			return errors.New("injected manifest rename failure")
		}
		return origRename(old, new)
	}
	_, err := GuidedSetup(adopt)
	if err == nil {
		t.Fatal("adoption with manifest rename failure unexpectedly succeeded")
	}
	if !strings.Contains(err.Error(), "prior config and manifest unchanged") {
		t.Fatalf("manifest rename failure error = %v", err)
	}
	if got, _ := os.ReadFile(configPath); string(got) != string(configBefore) {
		t.Fatal("manifest rename failure changed config")
	}
	if got, _ := os.ReadFile(manifestPath); string(got) != string(manifestBefore) {
		t.Fatal("manifest rename failure changed manifest")
	}
	for _, p := range []string{
		configPath + ".adopt-release-transaction",
		configPath + ".pre-adopt-release",
		manifestPath + ".pre-adopt-release",
	} {
		if _, err := os.Lstat(p); err == nil {
			t.Fatalf("manifest rename failure left transaction material at %s", p)
		}
	}
	for _, dir := range []string{filepath.Dir(configPath), filepath.Dir(manifestPath)} {
		leftovers, _ := filepath.Glob(filepath.Join(dir, ".gateway-setup-*"))
		if len(leftovers) != 0 {
			t.Fatalf("manifest rename failure left staging files in %s: %v", dir, leftovers)
		}
	}
}

func TestGuidedSetupAdoptReleaseConfigRenameFailureRollsBackManifest(t *testing.T) {
	_, adopt, configPath, manifestPath := newChangedAdoption(t, false)
	configBefore, _ := os.ReadFile(configPath)
	manifestBefore, _ := os.ReadFile(manifestPath)
	origRename := renameStagedFile
	t.Cleanup(func() { renameStagedFile = origRename })
	renameStagedFile = func(old, new string) error {
		if new == configPath {
			return errors.New("injected config rename failure")
		}
		return origRename(old, new)
	}
	_, err := GuidedSetup(adopt)
	if err == nil {
		t.Fatal("adoption with config rename failure unexpectedly succeeded")
	}
	if !strings.Contains(err.Error(), "prior config and manifest restored") ||
		strings.Contains(err.Error(), "unchanged") {
		t.Fatalf("config rename failure error claimed wrong outcome: %v", err)
	}
	if got, _ := os.ReadFile(configPath); string(got) != string(configBefore) {
		t.Fatal("config rename failure did not restore config")
	}
	if got, _ := os.ReadFile(manifestPath); string(got) != string(manifestBefore) {
		t.Fatal("config rename failure did not roll back already-renamed manifest")
	}
	if st, err := os.Stat(configPath); err != nil || st.Mode().Perm() != 0600 {
		t.Fatalf("restored config mode = %v, %v; want 0600", st, err)
	}
	if st, err := os.Stat(manifestPath); err != nil || st.Mode().Perm() != 0600 {
		t.Fatalf("restored manifest mode = %v, %v; want 0600", st, err)
	}
	for _, p := range []string{
		configPath + ".adopt-release-transaction",
		configPath + ".pre-adopt-release",
		manifestPath + ".pre-adopt-release",
	} {
		if _, err := os.Lstat(p); err == nil {
			t.Fatalf("config rename rollback left transaction material at %s", p)
		}
	}
	for _, dir := range []string{filepath.Dir(configPath), filepath.Dir(manifestPath)} {
		leftovers, _ := filepath.Glob(filepath.Join(dir, ".gateway-setup-*"))
		if len(leftovers) != 0 {
			t.Fatalf("config rename rollback left staging files in %s: %v", dir, leftovers)
		}
	}
}

func TestGuidedSetupAdoptReleaseIncompleteRollbackPreservesRecoveryMaterial(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission-failure test requires non-root filesystem semantics")
	}
	_, adopt, configPath, manifestPath := newChangedAdoption(t, true)
	manifestDir := filepath.Dir(manifestPath)
	origRename := renameStagedFile
	t.Cleanup(func() {
		renameStagedFile = origRename
		_ = os.Chmod(manifestDir, 0700)
	})
	renameStagedFile = func(old, new string) error {
		if new == configPath {
			// The manifest rename already succeeded; prevent rollback from
			// rewriting the manifest so the incomplete-recovery path runs.
			if err := os.Chmod(manifestDir, 0500); err != nil {
				return err
			}
			return errors.New("injected config rename failure")
		}
		return origRename(old, new)
	}
	_, err := GuidedSetup(adopt)
	if err == nil {
		t.Fatal("adoption with incomplete rollback unexpectedly succeeded")
	}
	msg := err.Error()
	if !strings.Contains(msg, "rollback incomplete") ||
		!strings.Contains(msg, "recovery marker") ||
		!strings.Contains(msg, "preserved") {
		t.Fatalf("incomplete rollback did not report preserved recovery state: %v", err)
	}
	if strings.Contains(msg, "prior config and manifest restored") ||
		strings.Contains(msg, "prior config and manifest unchanged") {
		t.Fatalf("incomplete rollback made a false restored/unchanged claim: %v", err)
	}
	for _, p := range []string{
		configPath + ".adopt-release-transaction",
		configPath + ".pre-adopt-release",
		manifestPath + ".pre-adopt-release",
	} {
		if _, statErr := os.Lstat(p); statErr != nil {
			t.Fatalf("incomplete rollback did not preserve %s: %v", p, statErr)
		}
	}
	if got, _ := os.ReadFile(configPath); string(got) == "" {
		t.Fatal("incomplete rollback lost the config")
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
	if err := os.WriteFile(filepath.Join(newRelease, "bin", "mpm-mcp"), []byte("substituted"), 0700); err != nil {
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
