package release_acceptance_test

// gateway_adoption_marker_test.go — real-binary proof that an interrupted
// adoption transaction marker is fail-closed for every lifecycle verb except
// stop. Both a mismatched config/manifest pair and an already-matching pair
// are exercised through the built mpm-gateway binary directly and through the
// built `mpm gateway` delegation CLI, with a fake systemctl recording every
// invocation. No live config, service, credential or workspace is touched.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type gatewayMarkerFixture struct {
	root          string
	home          string
	configHome    string
	workspace     string
	releaseDir    string
	siblingMPM    string
	siblingGW     string
	manifestPath  string
	configPath    string
	markerPath    string
	configBackup  string
	manifestBakup string
	unitPath      string
	runtimeDir    string
	profilePath   string
	systemctlLog  string
	systemctlDir  string
}

func copyExecutableBytes(t *testing.T, src, dst string) {
	t.Helper()
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, raw, 0700); err != nil {
		t.Fatalf("write %s: %v", dst, err)
	}
}

func fileDigest(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func writeMarkerFixtureFile(t *testing.T, path string, raw []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, mode); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func newGatewayMarkerFixture(t *testing.T, mismatched bool, mpmBin, gatewayBin string) gatewayMarkerFixture {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "home with spaces")
	configHome := filepath.Join(home, ".config")
	workspace := filepath.Join(root, "pilot workspace with spaces")
	for _, d := range []string{
		filepath.Join(workspace, "src", "db"),
		filepath.Join(workspace, "audit"),
		filepath.Join(home, ".local", "state"),
	} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(workspace, "src", "db", "mpm.db"), []byte("fixture db"), 0600); err != nil {
		t.Fatal(err)
	}

	releaseDir := filepath.Join(root, "releases", "combined marker release with spaces")
	siblingMPM := filepath.Join(releaseDir, "bin", "mpm")
	siblingGW := filepath.Join(releaseDir, "bin", "mpm-gateway")
	copyExecutableBytes(t, mpmBin, siblingMPM)
	copyExecutableBytes(t, gatewayBin, siblingGW)

	oldRelease := filepath.Join(root, "releases", "old marker release")
	oldBackendPath := filepath.Join(oldRelease, "bin", "mpm-mcp")
	writeMarkerFixtureFile(t, oldBackendPath, []byte("old marker backend fixture\n"), 0700)
	currentBackendPath := filepath.Join(root, "current backend with spaces", "mpm-mcp")
	writeMarkerFixtureFile(t, currentBackendPath, []byte("current marker backend fixture\n"), 0700)

	credentialPath := filepath.Join(root, "marker credential.key")
	writeMarkerFixtureFile(t, credentialPath, []byte("sk-marker-fixture-only\n"), 0600)
	launcherPath := filepath.Join(root, "launch-sandbox-marker.py")
	writeMarkerFixtureFile(t, launcherPath, []byte("#!/usr/bin/env python3\nprint('marker launcher fixture')\n"), 0700)

	stateDir := filepath.Join(configHome, "mpm", "gateway")
	manifestPath := filepath.Join(stateDir, "launch-manifest.json")
	configPath := filepath.Join(stateDir, "gateway.json")
	runtimeDir := filepath.Join(stateDir, "runtime")
	unitName := "mpm-gateway-marker-test.service"

	manifest := map[string]interface{}{
		"pilot_root":     workspace,
		"gateway_binary": siblingGW,
		"gateway_sha256": fileDigest(t, siblingGW),
		"backend_binary": currentBackendPath,
		"backend_sha256": fileDigest(t, currentBackendPath),
	}
	rawManifest, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeMarkerFixtureFile(t, manifestPath, append(rawManifest, '\n'), 0600)

	configBackend := currentBackendPath
	if mismatched {
		configBackend = oldBackendPath
	}
	config := map[string]interface{}{
		"mode": "synthetic_pilot",
		"backend": map[string]interface{}{
			"binary": configBackend, "sha256": fileDigest(t, configBackend),
			"workspace": workspace, "db_path": filepath.Join(workspace, "src", "db", "mpm.db"),
			"pilot_root": workspace, "session_id": "gw-marker",
			"expose_all_tools": true,
		},
		"tunnel": map[string]interface{}{
			"id":              "tunnel_0123456789abcdef0123456789abcdef",
			"credential_ref":  "file:" + credentialPath,
			"health_url_file": filepath.Join(runtimeDir, "health-url"),
			"health_listen":   "127.0.0.1:0",
		},
		"identity": map[string]interface{}{
			"agent_id": "omega", "project_id": "cpj-f2fe1ca0fc4475d6", "address": "omega",
		},
		"managed": map[string]interface{}{
			"unit_name": unitName, "runtime_dir": runtimeDir,
			"log_path":    filepath.Join(runtimeDir, "gateway.log"),
			"config_path": configPath, "manifest_path": manifestPath,
			"launcher_path": launcherPath, "service_timeout_sec": 5,
		},
		"transports": map[string]interface{}{
			"stdio": map[string]interface{}{"enabled": true},
			"http":  map[string]interface{}{"enabled": false},
		},
		"limits": map[string]interface{}{
			"max_query_chars": 300, "default_limit": 10, "max_limit": 25,
			"max_request_bytes": 8192, "max_response_bytes": 32768,
			"backend_timeout_ms": 30000, "max_concurrency": 8,
		},
		"audit":     map[string]interface{}{"path": filepath.Join(workspace, "audit", "gateway.log")},
		"isolation": map[string]interface{}{"backend": "bubblewrap"},
	}
	rawConfig, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeMarkerFixtureFile(t, configPath, append(rawConfig, '\n'), 0600)

	systemctlDir := filepath.Join(root, "fake systemctl bin")
	systemctlLog := filepath.Join(root, "systemctl-argv.log")
	systemctlPath := filepath.Join(systemctlDir, "systemctl")
	stub := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + fmt.Sprintf("%q", systemctlLog) + "\nexit 0\n"
	writeMarkerFixtureFile(t, systemctlPath, []byte(stub), 0700)

	markerPath := configPath + ".adopt-release-transaction"
	configBackup := configPath + ".pre-adopt-release"
	manifestBackup := manifestPath + ".pre-adopt-release"
	// Preserve rollback material sentinels to prove lifecycle refusals never
	// touch or clear them.
	writeMarkerFixtureFile(t, configBackup, rawConfig, 0600)
	writeMarkerFixtureFile(t, manifestBackup, rawManifest, 0600)

	return gatewayMarkerFixture{
		root: root, home: home, configHome: configHome, workspace: workspace,
		releaseDir: releaseDir, siblingMPM: siblingMPM, siblingGW: siblingGW,
		manifestPath: manifestPath, configPath: configPath, markerPath: markerPath,
		configBackup: configBackup, manifestBakup: manifestBackup,
		unitPath:   filepath.Join(configHome, "systemd", "user", unitName),
		runtimeDir: runtimeDir, profilePath: filepath.Join(runtimeDir, "tunnel-profile.yaml"),
		systemctlLog: systemctlLog, systemctlDir: systemctlDir,
	}
}

func (f gatewayMarkerFixture) writeMarker(t *testing.T) {
	t.Helper()
	writeMarkerFixtureFile(t, f.markerPath, []byte("{\"version\":1}\n"), 0600)
}

func (f gatewayMarkerFixture) env() []string {
	basePath := os.Getenv("PATH")
	return []string{
		"PATH=" + f.systemctlDir + ":" + basePath,
		"HOME=" + f.home,
		"XDG_CONFIG_HOME=" + f.configHome,
		"MPM_WORKSPACE=" + f.workspace,
		"MPM_SCHEDULER_DISABLED=1",
		"TMPDIR=/tmp",
		"LANG=C",
	}
}

func (f gatewayMarkerFixture) run(t *testing.T, bin string, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = f.env()
	out, err := cmd.CombinedOutput()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			t.Fatalf("run %s %v: %v", bin, args, err)
		}
	}
	return string(out), "", code
}

func (f gatewayMarkerFixture) requireCleanNoManagerMutation(t *testing.T, what string) {
	t.Helper()
	if raw, err := os.ReadFile(f.systemctlLog); err == nil && strings.TrimSpace(string(raw)) != "" {
		t.Fatalf("%s invoked systemctl despite the marker: %q", what, string(raw))
	}
	for _, p := range []string{f.profilePath, f.unitPath} {
		if _, err := os.Lstat(p); err == nil {
			t.Fatalf("%s mutated %s despite the marker", what, p)
		}
	}
	for _, p := range []string{f.markerPath, f.configBackup, f.manifestBakup} {
		if _, err := os.Lstat(p); err != nil {
			t.Fatalf("%s removed %s: %v", what, p, err)
		}
	}
}

func (f gatewayMarkerFixture) resetSystemctlLog(t *testing.T) {
	t.Helper()
	_ = os.Remove(f.systemctlLog)
}

func TestGatewayAdoptionMarkerBlocksLifecycleExceptStopWithBuiltBinaries(t *testing.T) {
	mpmBin := findReleaseBinary(t, "mpm")
	gatewayBin := findReleaseBinary(t, "mpm-gateway")

	for _, tc := range []struct {
		name       string
		mismatched bool
	}{
		{name: "mismatched-config-and-manifest", mismatched: true},
		{name: "already-matching-pair", mismatched: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGatewayMarkerFixture(t, tc.mismatched, mpmBin, gatewayBin)

			// Baseline: the fixture config itself is valid and doctor would
			// pass absent the marker, so every refusal below is attributable
			// to the interrupted-adoption marker.
			out, _, code := f.run(t, gatewayBin, "doctor", "--config", f.configPath)
			if code != 0 || !strings.Contains(out, "RESULT ok") {
				t.Fatalf("baseline doctor without marker: rc=%d output=%s", code, out)
			}
			f.writeMarker(t)

			// Every lifecycle verb except stop must fail closed.
			for _, cc := range []struct {
				label string
				bin   string
				args  []string
			}{
				{"direct-gateway-doctor", gatewayBin, []string{"doctor", "--config", f.configPath}},
				{"direct-gateway-start", gatewayBin, []string{"start", "--config", f.configPath}},
				{"direct-gateway-restart", gatewayBin, []string{"restart", "--config", f.configPath}},
				{"cli-doctor", f.siblingMPM, []string{"gateway", "doctor", "--config", f.configPath}},
				{"cli-start", f.siblingMPM, []string{"gateway", "start", "--config", f.configPath}},
				{"cli-restart", f.siblingMPM, []string{"gateway", "restart", "--config", f.configPath}},
				{"direct-gateway-setup", gatewayBin, []string{"setup", "--config", f.configPath}},
				{"direct-gateway-setup-adopt", gatewayBin, []string{"setup", "--config", f.configPath, "--adopt-release"}},
				{"cli-setup", f.siblingMPM, []string{"gateway", "setup", "--config", f.configPath}},
				{"cli-setup-adopt", f.siblingMPM, []string{"gateway", "setup", "--config", f.configPath, "--adopt-release"}},
			} {
				f.resetSystemctlLog(t)
				out, _, code := f.run(t, cc.bin, cc.args...)
				if code == 0 {
					t.Fatalf("%s accepted despite adoption marker: %s", cc.label, out)
				}
				for _, want := range []string{"unfinished adoption transaction marker", f.markerPath, "recoverable", "stop remains available"} {
					if !strings.Contains(out, want) {
						t.Fatalf("%s refusal missing %q: %s", cc.label, want, out)
					}
				}
				f.requireCleanNoManagerMutation(t, cc.label)
			}

			// Stop remains available through both surfaces, invokes only the
			// service manager stop path, and preserves the marker/backups.
			for _, cc := range []struct {
				label string
				bin   string
				args  []string
			}{
				{"direct-gateway-stop", gatewayBin, []string{"stop", "--config", f.configPath}},
				{"cli-stop", f.siblingMPM, []string{"gateway", "stop", "--config", f.configPath}},
			} {
				f.resetSystemctlLog(t)
				out, _, code := f.run(t, cc.bin, cc.args...)
				if code != 0 {
					t.Fatalf("%s with marker failed: rc=%d output=%s", cc.label, code, out)
				}
				raw, err := os.ReadFile(f.systemctlLog)
				if err != nil || !strings.Contains(string(raw), "stop") {
					t.Fatalf("%s did not invoke systemctl stop: log=%q err=%v", cc.label, string(raw), err)
				}
				for _, p := range []string{f.markerPath, f.configBackup, f.manifestBakup} {
					if _, err := os.Lstat(p); err != nil {
						t.Fatalf("%s removed %s: %v", cc.label, p, err)
					}
				}
			}
		})
	}
}
