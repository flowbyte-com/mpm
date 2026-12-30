package managed

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
)

func releaseFixture(t *testing.T) (releaseDir, exe, digest string) {
	t.Helper()
	return releaseFixtureWithGateway(t, "verified gateway release fixture", "rev-373")
}

func releaseFixtureWithGateway(t *testing.T, gatewayBody, commit string) (releaseDir, exe, digest string) {
	t.Helper()
	base := t.TempDir()
	release := filepath.Join(base, "releases", "rev-373")
	bin := filepath.Join(release, "bin")
	trusted := filepath.Join(release, "trusted")
	for _, d := range []string{bin, trusted} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		filepath.Join(bin, "mpm-gateway"):                gatewayBody,
		filepath.Join(bin, "mpm-mcp"):                    "verified backend fixture",
		filepath.Join(trusted, "tunnel-client-official"): "verified tunnel client fixture",
		filepath.Join(trusted, "launch-sandbox.py"):      "verified launcher fixture",
	}
	digests := map[string]string{}
	for p, body := range files {
		mode := os.FileMode(0644)
		if strings.HasSuffix(p, "mpm-gateway") {
			mode = 0755
		}
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(p, "mpm-gateway") {
			if err := os.Chmod(p, 0755); err != nil {
				t.Fatal(err)
			}
		}
		h := sha256.Sum256([]byte(body))
		digests[p] = hex.EncodeToString(h[:])
	}
	manifest := map[string]interface{}{
		"version": 1,
		"gateway": map[string]string{
			"path": "bin/mpm-gateway", "sha256": digests[filepath.Join(bin, "mpm-gateway")],
			"version": "0.1.0-dev", "commit": commit,
		},
		"backend": map[string]string{
			"path": "bin/mpm-mcp", "sha256": digests[filepath.Join(bin, "mpm-mcp")], "version": "0.1.0-dev",
		},
		"tunnel_client": map[string]string{
			"path": "trusted/tunnel-client-official", "sha256": digests[filepath.Join(trusted, "tunnel-client-official")], "version": "0.0.23",
		},
		"launcher": map[string]string{
			"path": "trusted/launch-sandbox.py", "sha256": digests[filepath.Join(trusted, "launch-sandbox.py")],
		},
	}
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(trusted, "gateway-release.json"), append(raw, '\n'), 0644); err != nil {
		t.Fatal(err)
	}
	return release, filepath.Join(bin, "mpm-gateway"), digests[filepath.Join(bin, "mpm-gateway")]
}

func helperPolicyConfig(t *testing.T, worker, history string) (string, string) {
	t.Helper()
	base := t.TempDir()
	ws := filepath.Join(base, "workspace")
	if err := os.MkdirAll(ws, 0755); err != nil {
		t.Fatal(err)
	}
	o := setupOptions(t)
	o.ConfigPath = filepath.Join(base, "gateway.json")
	o.SandboxConfig = o.ConfigPath
	o.PilotRoot = ws
	o.BackendBinary = filepath.Join(ws, "mpm-mcp")
	o.BackendDBPath = filepath.Join(ws, "src", "db", "mpm.db")
	o.AuditPath = filepath.Join(ws, "audit", "gateway.log")
	o.ManifestPath = filepath.Join(ws, "launch-manifest.json")
	o.LauncherPath = filepath.Join(ws, "launch-sandbox.py")
	o.RuntimeDir = filepath.Join(base, "runtime")
	if err := os.MkdirAll(filepath.Join(ws, "src", "db"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "mpm-mcp"), []byte("backend"), 0700); err != nil {
		t.Fatal(err)
	}
	credPath := strings.TrimPrefix(o.CredentialRef, "file:")
	if err := os.WriteFile(credPath, []byte("key"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Setup(o); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(o.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.RemoteBash = &config.RemoteBash{
		Identity:     config.RemoteBashIdentity{Name: "mpm-remote-bash", UID: 64100, GID: 64100},
		WorkerHelper: worker,
		HistoryDir:   history,
		ApprovedWorkspaces: []config.RemoteBashWorkspace{
			{Name: "pilot", Path: ws},
		},
		Limits: config.RemoteBashLimits{
			DefaultTimeoutSeconds: 30, MaxTimeoutSeconds: 600,
			MaxOutputBytes: 4096, MaxCommandBytes: 2048,
			MaxMemoryBytes: 2 << 30, MaxFileBytes: 64 << 20, MaxOpenFiles: 256,
		},
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(o.ConfigPath, append(raw, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	return o.ConfigPath, ws
}

func TestRemoteBashHelperUnitTextExplicitPathsAndWaitStep(t *testing.T) {
	cfg := &config.Config{RemoteBash: &config.RemoteBash{
		WorkerHelper: "/run/mpm-remote-bash-helper",
		HistoryDir:   "/var/lib/mpm-remote-bash-helper",
	}}
	unit, err := RemoteBashHelperUnitTextWith(cfg, 1000, 1000, RemoteBashHelperUnitOptions{
		Executable: "/usr/local/libexec/mpm/mpm-gateway",
		ConfigPath: "/etc/mpm-gateway/custom-policy.json",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"ExecStart='/usr/local/libexec/mpm/mpm-gateway' _remote-bash-helper --config '/etc/mpm-gateway/custom-policy.json' --allowed-uid 1000 --allowed-gid 1000",
		"RuntimeDirectory=mpm-remote-bash-helper",
		"StateDirectory=mpm-remote-bash-helper",
		"WantedBy=multi-user.target",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit missing %q:\n%s", want, unit)
		}
	}
	gateway := &config.Config{Managed: config.Managed{ConfigPath: "/tmp/gateway.json", ServiceSec: 30}}
	gwUnit := UnitText(gateway)
	for _, want := range []string{
		"RequiresMountsFor=%h",
		"ExecStartPre=", " _wait-helper --config '/tmp/gateway.json' --timeout 30s",
		"ExecStart=", " _tunnel-run --config '/tmp/gateway.json'",
	} {
		if !strings.Contains(gwUnit, want) {
			t.Errorf("gateway unit missing %q:\n%s", want, gwUnit)
		}
	}
}

func TestVerifyGatewayReleaseChecksManifestAndDigests(t *testing.T) {
	_, exe, sum := releaseFixture(t)
	trustedUID := os.Getuid()
	rel, err := verifyGatewayRelease(exe, trustedUID)
	if err != nil {
		t.Fatalf("valid release fixture refused: %v", err)
	}
	if rel.Commit != "rev-373" || rel.SHA256 != sum {
		t.Fatalf("unexpected release identity: %+v", rel)
	}
	// Tampering with a release asset must fail closed.
	backend := filepath.Join(filepath.Dir(filepath.Dir(exe)), "bin", "mpm-mcp")
	if err := os.WriteFile(backend, []byte("tampered"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyGatewayRelease(exe, trustedUID); err == nil || !strings.Contains(err.Error(), "mpm-mcp") {
		t.Fatalf("tampered release accepted: %v", err)
	}
	if _, err := verifyGatewayRelease("/bin/true", trustedUID); err == nil {
		t.Fatal("non-release executable accepted")
	}
}

func TestVerifyGatewayReleaseRefusesCoTamperedBinaryAndManifestInUntrustedTree(t *testing.T) {
	release, exe, _ := releaseFixture(t)
	// Rewrite the gateway binary and its manifest together so both remain
	// internally consistent. A user-writable release tree must still be
	// refused because the trust root is independent of that tree.
	newBody := []byte("co-tampered gateway binary")
	if err := os.WriteFile(exe, newBody, 0755); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(release, "trusted", "gateway-release.json")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]interface{}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256(newBody)
	gw := doc["gateway"].(map[string]interface{})
	gw["sha256"] = hex.EncodeToString(h[:])
	rewritten, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, append(rewritten, '\n'), 0644); err != nil {
		t.Fatal(err)
	}
	untrustedUID := os.Getuid() + 1
	if untrustedUID == 65534 {
		untrustedUID++
	}
	if _, err := verifyGatewayRelease(exe, untrustedUID); err == nil ||
		!strings.Contains(err.Error(), "not trusted") {
		t.Fatalf("co-tampered untrusted release accepted: %v", err)
	}
	// Write permissions in the trusted tree are also refused.
	if err := os.Chmod(filepath.Dir(filepath.Dir(exe)), 0777); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyGatewayRelease(exe, os.Getuid()); err == nil ||
		!strings.Contains(err.Error(), "writable mode") {
		t.Fatalf("writable release tree accepted: %v", err)
	}
}

func TestProvisionRemoteBashHelperRefusesUntrustedReleaseBeforeRootInstall(t *testing.T) {
	base := t.TempDir()
	_, exe, _ := releaseFixture(t)
	worker, err := os.MkdirTemp("", "mpmh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(worker) })
	cfgPath, _ := helperPolicyConfig(t, worker, filepath.Join(base, "var", "lib", "mpm-remote-bash-helper"))
	trustedUID := os.Getuid() + 1
	if trustedUID == 65534 {
		trustedUID++
	}
	destExe := filepath.Join(base, "usr", "local", "libexec", "mpm", "mpm-gateway")
	_, err = provisionRemoteBashHelper(HelperProvisionOptions{
		ConfigPath: cfgPath, AllowedUID: 1000, AllowedGID: 1000,
		HelperExecutablePath: destExe,
		HelperConfigPath:     filepath.Join(base, "etc", "mpm-gateway", "remote-bash-helper.json"),
		UnitPath:             filepath.Join(base, "etc", "systemd", "system", RemoteBashHelperUnitName),
		WantsDir:             filepath.Join(base, "etc", "systemd", "system", "multi-user.target.wants"),
		ExecutablePath:       exe, trustedUID: trustedUID, trustedGID: os.Getegid(),
		skipReadiness: true,
	}, 0)
	if err == nil || !strings.Contains(err.Error(), "not trusted") {
		t.Fatalf("untrusted provisioning source accepted: %v", err)
	}
	if _, statErr := os.Lstat(destExe); !os.IsNotExist(statErr) {
		t.Fatalf("untrusted provisioning wrote destination %s", destExe)
	}
}

func TestProvisionRemoteBashHelperRefusesNonRootAndNeverEscalates(t *testing.T) {
	_, err := provisionRemoteBashHelper(HelperProvisionOptions{ConfigPath: "/nonexistent"}, 1000)
	if err == nil {
		t.Fatal("non-root provisioning accepted")
	}
	for _, want := range []string{"must run as root", "never escalates privileges"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("root refusal missing %q: %v", want, err)
		}
	}
}

func TestProvisionRemoteBashHelperInstallsVerifiedReleaseAndUnit(t *testing.T) {
	base := t.TempDir()
	_, exe, sum := releaseFixture(t)
	worker, err := os.MkdirTemp("", "mpmh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(worker) })
	history := filepath.Join(base, "var", "lib", "mpm-remote-bash-helper")
	if err := os.MkdirAll(worker, 0755); err != nil {
		t.Fatal(err)
	}
	cfgPath, _ := helperPolicyConfig(t, worker, history)
	trustedUID, trustedGID := os.Getuid(), os.Getegid()
	destExe := filepath.Join(base, "usr", "local", "libexec", "mpm", "mpm-gateway")
	destOmega := filepath.Join(base, "usr", "local", "bin", "mpm-omega")
	destCfg := filepath.Join(base, "etc", "mpm-gateway", "remote-bash-helper.json")
	unitPath := filepath.Join(base, "etc", "systemd", "system", RemoteBashHelperUnitName)
	wantsDir := filepath.Join(base, "etc", "systemd", "system", "multi-user.target.wants")
	if err := os.MkdirAll(wantsDir, 0755); err != nil {
		t.Fatal(err)
	}
	var calls []string
	fakeSystemctl := func(args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		if len(args) == 2 && args[0] == "enable" {
			_ = os.Symlink(unitPath, filepath.Join(wantsDir, RemoteBashHelperUnitName))
		}
		return "", nil
	}
	res, err := provisionRemoteBashHelper(HelperProvisionOptions{
		ConfigPath: cfgPath, AllowedUID: 1000, AllowedGID: 1000,
		HelperExecutablePath: destExe, HelperConfigPath: destCfg, OmegaExecutablePath: destOmega,
		UnitPath: unitPath, WantsDir: wantsDir, ExecutablePath: exe,
		Systemctl:  fakeSystemctl,
		trustedUID: trustedUID, trustedGID: trustedGID,
		skipReadiness: true,
	}, 0)
	if err != nil {
		t.Fatalf("provision failed: %v", err)
	}
	if !res.Success || res.BinaryAction != "installed" || res.OmegaAction != "installed" || res.PolicyAction != "created" || res.UnitAction != "written" {
		t.Fatalf("unexpected provision result: %+v", res)
	}
	if res.OmegaExecutable != destOmega {
		t.Fatalf("omega entrypoint = %q, want %q", res.OmegaExecutable, destOmega)
	}
	if got, err := fileDigest(destOmega); err != nil || got != sum {
		t.Fatalf("installed omega entrypoint digest = %s, want %s (%v)", got, sum, err)
	}
	if info, err := os.Stat(destOmega); err != nil || info.Mode().Perm() != 0755 {
		t.Fatalf("installed omega entrypoint mode = %v, want 0755 (%v)", info, err)
	}
	gotSum, err := fileDigest(destExe)
	if err != nil || gotSum != sum {
		t.Fatalf("installed helper digest = %s, want %s (%v)", gotSum, sum, err)
	}
	if info, err := os.Stat(destExe); err != nil || info.Mode().Perm() != 0755 {
		t.Fatalf("installed helper mode = %v, want 0755 (%v)", info, err)
	}
	if info, err := os.Stat(destCfg); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("root helper policy mode = %v, want 0600 (%v)", info, err)
	}
	unitRaw, err := os.ReadFile(unitPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"ExecStart='" + destExe + "' _remote-bash-helper --config '" + destCfg + "' --allowed-uid 1000 --allowed-gid 1000",
		"WantedBy=multi-user.target",
		"worker_helper " + worker + " is outside /run",
		"history_dir " + history + " is outside /var/lib",
	} {
		if !strings.Contains(string(unitRaw), want) {
			t.Errorf("installed unit missing %q:\n%s", want, unitRaw)
		}
	}
	wantCalls := []string{
		"daemon-reload",
		"enable " + RemoteBashHelperUnitName,
		"restart " + RemoteBashHelperUnitName,
	}
	if strings.Join(calls, "|") != strings.Join(wantCalls, "|") {
		t.Fatalf("systemctl calls = %v, want %v", calls, wantCalls)
	}
	if !res.UnitEnabled {
		t.Fatal("UnitEnabled false after fake enable symlink")
	}

	// A second provision against the same release refreshes nothing and
	// preserves the root policy untouched.
	policyBefore, _ := os.ReadFile(destCfg)
	res2, err := provisionRemoteBashHelper(HelperProvisionOptions{
		ConfigPath: cfgPath, AllowedUID: 1000, AllowedGID: 1000,
		HelperExecutablePath: destExe, HelperConfigPath: destCfg, OmegaExecutablePath: destOmega,
		UnitPath: unitPath, WantsDir: wantsDir, ExecutablePath: exe,
		Systemctl:  fakeSystemctl,
		trustedUID: trustedUID, trustedGID: trustedGID,
		skipReadiness: true,
	}, 0)
	if err != nil {
		t.Fatalf("second provision failed: %v", err)
	}
	if res2.BinaryAction != "unchanged" || res2.OmegaAction != "unchanged" || res2.PolicyAction != "preserved" || res2.UnitAction != "unchanged" {
		t.Fatalf("second provision actions drifted: %+v", res2)
	}
	policyAfter, _ := os.ReadFile(destCfg)
	if string(policyAfter) != string(policyBefore) {
		t.Fatal("existing root policy was rewritten on refresh")
	}

	// A stale installed helper binary is refreshed and a mismatched unit is
	// rewritten from the verified release.
	if err := os.WriteFile(destExe, []byte("stale helper"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unitPath, []byte("[Unit]\nDescription=stale\n[Service]\nExecStart=/usr/local/libexec/mpm-gateway-helper _remote-bash-helper --config /old --allowed-uid 1 --allowed-gid 1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	res3, err := provisionRemoteBashHelper(HelperProvisionOptions{
		ConfigPath: cfgPath, AllowedUID: 1000, AllowedGID: 1000,
		HelperExecutablePath: destExe, HelperConfigPath: destCfg, OmegaExecutablePath: destOmega,
		UnitPath: unitPath, WantsDir: wantsDir, ExecutablePath: exe,
		Systemctl:  fakeSystemctl,
		trustedUID: trustedUID, trustedGID: trustedGID,
		skipReadiness: true,
	}, 0)
	if err != nil {
		t.Fatalf("refresh failed: %v", err)
	}
	if res3.BinaryAction != "refreshed" || res3.OmegaAction != "unchanged" || res3.UnitAction != "written" {
		t.Fatalf("refresh actions = %+v", res3)
	}
	gotSum, _ = fileDigest(destExe)
	if gotSum != sum {
		t.Fatalf("refreshed helper digest = %s, want %s", gotSum, sum)
	}
	if err := os.WriteFile(destOmega, []byte("stale omega entrypoint"), 0755); err != nil {
		t.Fatal(err)
	}
	res4, err := provisionRemoteBashHelper(HelperProvisionOptions{
		ConfigPath: cfgPath, AllowedUID: 1000, AllowedGID: 1000,
		HelperExecutablePath: destExe, HelperConfigPath: destCfg, OmegaExecutablePath: destOmega,
		UnitPath: unitPath, WantsDir: wantsDir, ExecutablePath: exe,
		Systemctl:  fakeSystemctl,
		trustedUID: trustedUID, trustedGID: trustedGID,
		skipReadiness: true,
	}, 0)
	if err != nil {
		t.Fatalf("omega refresh failed: %v", err)
	}
	if res4.OmegaAction != "refreshed" || res4.BinaryAction != "unchanged" {
		t.Fatalf("omega refresh actions = %+v", res4)
	}
	if got, _ := fileDigest(destOmega); got != sum {
		t.Fatalf("refreshed omega entrypoint digest = %s, want %s", got, sum)
	}
}

func TestInspectRemoteBashHelperDetectsMissingStaleAndPathMismatch(t *testing.T) {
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
	paths := helperInspectPaths{
		Executable:       filepath.Join(base, "usr", "local", "libexec", "mpm", "mpm-gateway"),
		PolicyPath:       filepath.Join(base, "etc", "mpm-gateway", "remote-bash-helper.json"),
		UnitPath:         filepath.Join(base, "etc", "systemd", "system", RemoteBashHelperUnitName),
		WantsDir:         filepath.Join(base, "etc", "systemd", "system", "multi-user.target.wants"),
		ExpectedExe:      exe,
		ProvisionCommand: "sudo mpm gateway remote-bash provision --config '/x/gateway.json'",
	}
	st := inspectRemoteBashHelperWithPaths(cfg, paths)
	if st.Ready || st.UnitPresent || st.ExecutablePresent || st.PolicyPresent {
		t.Fatalf("empty fixture reported ready: %+v", st)
	}
	joined := strings.Join(append(append([]string{}, st.Issues...), st.Actionable...), "\n")
	for _, want := range []string{"unit missing", "helper binary missing", "root helper policy missing", "provision"} {
		if !strings.Contains(joined, want) {
			t.Errorf("diagnostics missing %q:\n%s", want, joined)
		}
	}

	// Create a mismatched unit, a stale binary and a policy file; expect
	// actionable mismatch/staleness diagnostics.
	if err := os.MkdirAll(filepath.Dir(paths.Executable), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.Executable, []byte("stale helper"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(paths.PolicyPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.PolicyPath, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(paths.UnitPath), 0755); err != nil {
		t.Fatal(err)
	}
	staleUnit := "[Unit]\nDescription=stale\n[Service]\nExecStart='/usr/local/libexec/mpm-gateway-helper' _remote-bash-helper --config '/etc/mpm-gateway/other.json' --allowed-uid 1000 --allowed-gid 1000\n"
	if err := os.WriteFile(paths.UnitPath, []byte(staleUnit), 0644); err != nil {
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
	st = inspectRemoteBashHelperWithPaths(cfg, paths)
	if st.Ready || !st.ExecutableStale || !st.UnitEnabled || !st.SocketPresent {
		t.Fatalf("mismatched/stale fixture diagnostics = %+v", st)
	}
	joined = strings.Join(st.Issues, "\n")
	for _, want := range []string{
		"ExecStart executable", "does not match the canonical helper path",
		"--config", "does not match the canonical root policy path",
		"helper binary is stale",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("mismatch/stale diagnostics missing %q:\n%s", want, joined)
		}
	}

	// Make every path correct except the policy content (presence only):
	// diagnostics should become ready.
	if err := os.WriteFile(paths.Executable, mustRead(t, exe), 0755); err != nil {
		t.Fatal(err)
	}
	unit, err := RemoteBashHelperUnitTextWith(cfg, 1000, 1000, RemoteBashHelperUnitOptions{
		Executable: paths.Executable, ConfigPath: paths.PolicyPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.UnitPath, []byte(unit), 0644); err != nil {
		t.Fatal(err)
	}
	st = inspectRemoteBashHelperWithPaths(cfg, paths)
	if !st.Ready || len(st.Issues) != 0 {
		t.Fatalf("clean fixture not ready: %+v", st)
	}
}

func TestWaitForRemoteBashHelper(t *testing.T) {
	if err := WaitForRemoteBashHelper(&config.Config{}, time.Millisecond); err != nil {
		t.Fatalf("unconfigured remote bash should not wait: %v", err)
	}
	base := t.TempDir()
	cfg := &config.Config{
		Backend: config.Backend{PilotRoot: base},
		RemoteBash: &config.RemoteBash{
			WorkerHelper: filepath.Join(base, "missing-helper"),
		},
	}
	err := WaitForRemoteBashHelper(cfg, time.Millisecond)
	if err == nil {
		t.Fatal("missing helper did not time out")
	}
	for _, want := range []string{"not ready", "sudo mpm gateway remote-bash provision", "mpm-remote-bash-helper.service"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("wait error missing %q: %v", want, err)
		}
	}
}

func fileDigest(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:]), nil
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestProvisionRemoteBashHelperOmegaEntrypointUpgradeAndRollback(t *testing.T) {
	base := t.TempDir()
	_, exeA, sumA := releaseFixtureWithGateway(t, "verified omega release A", "rev-a")
	_, exeB, sumB := releaseFixtureWithGateway(t, "verified omega release B", "rev-b")
	if sumA == sumB {
		t.Fatal("upgrade fixture releases unexpectedly digest-identical")
	}
	worker, err := os.MkdirTemp("", "mpmh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(worker) })
	if err := os.MkdirAll(worker, 0755); err != nil {
		t.Fatal(err)
	}
	cfgPath, _ := helperPolicyConfig(t, worker, filepath.Join(base, "var", "lib", "mpm-remote-bash-helper"))
	trustedUID, trustedGID := os.Getuid(), os.Getegid()
	destExe := filepath.Join(base, "usr", "local", "libexec", "mpm", "mpm-gateway")
	destOmega := filepath.Join(base, "usr", "local", "bin", "mpm-omega")
	destCfg := filepath.Join(base, "etc", "mpm-gateway", "remote-bash-helper.json")
	unitPath := filepath.Join(base, "etc", "systemd", "system", RemoteBashHelperUnitName)
	wantsDir := filepath.Join(base, "etc", "systemd", "system", "multi-user.target.wants")
	if err := os.MkdirAll(wantsDir, 0755); err != nil {
		t.Fatal(err)
	}
	fakeSystemctl := func(args ...string) (string, error) {
		if len(args) == 2 && args[0] == "enable" {
			_ = os.Symlink(unitPath, filepath.Join(wantsDir, RemoteBashHelperUnitName))
		}
		return "", nil
	}
	provision := func(exe, wantSum string) *HelperProvisionResult {
		t.Helper()
		res, err := provisionRemoteBashHelper(HelperProvisionOptions{
			ConfigPath: cfgPath, AllowedUID: 1000, AllowedGID: 1000,
			HelperExecutablePath: destExe, HelperConfigPath: destCfg, OmegaExecutablePath: destOmega,
			UnitPath: unitPath, WantsDir: wantsDir, ExecutablePath: exe,
			Systemctl:  fakeSystemctl,
			trustedUID: trustedUID, trustedGID: trustedGID,
			skipReadiness: true,
		}, 0)
		if err != nil {
			t.Fatalf("provision release %s failed: %v", exe, err)
		}
		for _, p := range []string{destExe, destOmega} {
			if got, _ := fileDigest(p); got != wantSum {
				t.Fatalf("%s digest = %s, want %s", p, got, wantSum)
			}
		}
		return res
	}
	if res := provision(exeA, sumA); res.OmegaAction != "installed" || res.ReleaseCommit != "rev-a" {
		t.Fatalf("release A provision = %+v", res)
	}
	if res := provision(exeB, sumB); res.OmegaAction != "refreshed" || res.ReleaseCommit != "rev-b" {
		t.Fatalf("release B upgrade = %+v", res)
	}
	// Rollback to verified release A restores both stable installed paths.
	if res := provision(exeA, sumA); res.OmegaAction != "refreshed" || res.ReleaseCommit != "rev-a" {
		t.Fatalf("rollback to release A = %+v", res)
	}
}
