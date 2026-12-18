package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/flowbyte-com/mpm/internal/testenv"
)

func writeGatewayTestFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func gatewayTestReleaseDir(t *testing.T, root, name string) (exe, sibling string) {
	t.Helper()
	bin := filepath.Join(root, "releases", name, "bin")
	exe = filepath.Join(bin, "mpm")
	sibling = filepath.Join(bin, "mpm-gateway")
	writeGatewayTestFile(t, exe, "#!/bin/sh\nexit 0\n", 0700)
	return exe, sibling
}

func installGatewayConfigManifest(t *testing.T, gatewayBinary string, manifestExtra string) (configPath, manifestPath string) {
	t.Helper()
	dir, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, "mpm", "gateway")
	manifestPath = filepath.Join(state, "launch-manifest-b2.json")
	configPath = filepath.Join(state, "gateway.json")
	sum, err := fileSHA256(gatewayBinary)
	if err != nil {
		t.Fatal(err)
	}
	manifest := `{
  "pilot_root": "/tmp/pilot root",
  "gateway_binary": ` + quoteJSON(gatewayBinary) + `,
  "gateway_sha256": "` + sum + `",
  "backend_binary": "/tmp/approved backend/mpm-mcp",
  "backend_sha256": "` + strings.Repeat("a", 64) + `"
}`
	if manifestExtra != "" {
		manifest = manifestExtra
	}
	writeGatewayTestFile(t, manifestPath, manifest+"\n", 0600)
	cfg := `{
  "mode": "synthetic_pilot",
  "managed": {
    "manifest_path": ` + quoteJSON(manifestPath) + `,
    "config_path": ` + quoteJSON(configPath) + `
  }
}`
	writeGatewayTestFile(t, configPath, cfg+"\n", 0600)
	return configPath, manifestPath
}

func quoteJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestGatewayResolutionCombinedSiblingWithoutConfig(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	exe, sibling := gatewayTestReleaseDir(t, t.TempDir(), "combined release with spaces")
	writeGatewayTestFile(t, sibling, "#!/bin/sh\nexit 0\n", 0700)
	got, err := resolveGatewayExecutable(exe, []string{"status"})
	if err != nil || got != sibling {
		t.Fatalf("combined sibling resolution = %q, %v; want %q", got, err, sibling)
	}
}

func TestGatewayResolutionCoreOnlyUsesApprovedManifest(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	oldExe, oldGateway := gatewayTestReleaseDir(t, t.TempDir(), "rcn old release with spaces")
	writeGatewayTestFile(t, oldGateway, "#!/bin/sh\nexit 7\n", 0700)
	if oldExe == "" {
		t.Fatal("fixture missing old exe")
	}
	installGatewayConfigManifest(t, oldGateway, "")

	// A newer core-only release has no sibling mpm-gateway, but its mpm must
	// still delegate to the explicitly approved gateway release.
	currentExe, _ := gatewayTestReleaseDir(t, t.TempDir(), "core only release")
	got, err := resolveGatewayExecutable(currentExe, []string{"status", "--json"})
	if err != nil || got != oldGateway {
		t.Fatalf("core-only manifest resolution = %q, %v; want %q", got, err, oldGateway)
	}
	// Explicit --config selects the config that owns the approved manifest.
	cfg, _ := os.UserConfigDir()
	explicit := filepath.Join(cfg, "mpm", "gateway", "gateway.json")
	got, err = resolveGatewayExecutable(currentExe, []string{"stop", "--config", explicit})
	if err != nil || got != oldGateway {
		t.Fatalf("explicit config resolution = %q, %v; want %q", got, err, oldGateway)
	}
}

func TestGatewayResolutionRefusesMissingTamperedAndMalformed(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	exe, sibling := gatewayTestReleaseDir(t, t.TempDir(), "core only release")

	if _, err := resolveGatewayExecutable(exe, []string{"start"}); err == nil ||
		!strings.Contains(err.Error(), "no approved gateway executable") || !strings.Contains(err.Error(), sibling) {
		t.Fatalf("missing sibling/config refusal = %v", err)
	}

	oldExe, oldGateway := gatewayTestReleaseDir(t, t.TempDir(), "approved old release")
	if oldExe == "" {
		t.Fatal("fixture")
	}
	writeGatewayTestFile(t, oldGateway, "#!/bin/sh\nexit 0\n", 0700)
	_, manifestPath := installGatewayConfigManifest(t, oldGateway, "")

	// Tampered bytes with the manifest digest no longer matching.
	writeGatewayTestFile(t, oldGateway, "#!/bin/sh\necho substituted\n", 0700)
	if _, err := resolveGatewayExecutable(exe, []string{"doctor"}); err == nil ||
		!strings.Contains(err.Error(), "is substituted") {
		t.Fatalf("substituted gateway refusal = %v", err)
	}

	// Restore matching bytes, then corrupt the manifest.
	writeGatewayTestFile(t, oldGateway, "#!/bin/sh\nexit 0\n", 0700)
	installGatewayConfigManifest(t, oldGateway, `{"gateway_binary":`+quoteJSON(oldGateway)+`,"gateway_sha256":"bad","backend_binary":"/x","backend_sha256":"bad","pilot_root":"/x"}`)
	if _, err := resolveGatewayExecutable(exe, []string{"doctor"}); err == nil ||
		!strings.Contains(err.Error(), "invalid gateway_sha256") {
		t.Fatalf("tampered manifest refusal = %v", err)
	}

	// Malformed manifest JSON.
	writeGatewayTestFile(t, manifestPath, "{not-json\n", 0600)
	if _, err := resolveGatewayExecutable(exe, []string{"doctor"}); err == nil ||
		!strings.Contains(err.Error(), "not valid JSON") {
		t.Fatalf("malformed manifest refusal = %v", err)
	}

	// Symlinked approved executable is refused.
	installGatewayConfigManifest(t, oldGateway, "")
	if err := os.Remove(oldGateway); err != nil {
		t.Fatal(err)
	}
	realGateway := filepath.Join(t.TempDir(), "real gateway")
	writeGatewayTestFile(t, realGateway, "#!/bin/sh\nexit 0\n", 0700)
	if err := os.Symlink(realGateway, oldGateway); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveGatewayExecutable(exe, []string{"doctor"}); err == nil ||
		!strings.Contains(err.Error(), "symlink") {
		t.Fatalf("symlink gateway refusal = %v", err)
	}
}

func TestGatewayResolutionAmbiguousStopAndExplicitAdoption(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	oldExe, oldGateway := gatewayTestReleaseDir(t, t.TempDir(), "old approved release")
	if oldExe == "" {
		t.Fatal("fixture")
	}
	writeGatewayTestFile(t, oldGateway, "#!/bin/sh\nexit 0\n", 0700)
	installGatewayConfigManifest(t, oldGateway, "")

	newExe, newGateway := gatewayTestReleaseDir(t, t.TempDir(), "new installed release")
	writeGatewayTestFile(t, newGateway, "#!/bin/sh\nexit 0\n", 0700)

	for _, verb := range []string{"status", "doctor", "start", "restart"} {
		_, err := resolveGatewayExecutable(newExe, []string{verb})
		if err == nil || !strings.Contains(err.Error(), "ambiguous gateway executable") ||
			!strings.Contains(err.Error(), "--adopt-release") {
			t.Fatalf("%s ambiguity refusal = %v", verb, err)
		}
	}
	// stop remains possible against the approved manifest gateway.
	if got, err := resolveGatewayExecutable(newExe, []string{"stop"}); err != nil || got != oldGateway {
		t.Fatalf("stop on ambiguous release = %q, %v; want %q", got, err, oldGateway)
	}
	// Explicit adoption selects the running release sibling.
	if got, err := resolveGatewayExecutable(newExe, []string{"setup", "--adopt-release"}); err != nil || got != newGateway {
		t.Fatalf("setup --adopt-release resolution = %q, %v; want %q", got, err, newGateway)
	}
	// Plain setup must not silently pick either binary.
	if _, err := resolveGatewayExecutable(newExe, []string{"setup"}); err == nil ||
		!strings.Contains(err.Error(), "ambiguous gateway executable") {
		t.Fatalf("plain setup ambiguity = %v", err)
	}
	if _, err := resolveGatewayExecutable(newExe, []string{"status", "--adopt-release"}); err == nil ||
		!strings.Contains(err.Error(), "valid only with gateway setup") {
		t.Fatalf("adopt-release outside setup = %v", err)
	}
}

func runGatewayCLIRelease(t *testing.T, releaseExe string, home, configHome, ws string, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(releaseExe, args...)
	cmd.Env = testenv.WithExtra(t,
		"HOME="+home, "XDG_CONFIG_HOME="+configHome,
		"MPM_WORKSPACE="+ws, "MPM_SCHEDULER_DISABLED=1")
	var out, errOut strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			t.Fatalf("run %s %v: %v", releaseExe, args, err)
		}
	}
	return out.String(), errOut.String(), code
}

func writeGatewayRecorder(t *testing.T, path, logPath string) {
	t.Helper()
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + quoteJSON(logPath) + "\nexit 0\n"
	writeGatewayTestFile(t, path, script, 0700)
}

func TestGatewayCLICombinedInstallationAndSeparatelyPinnedLifecycle(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	home := t.TempDir()
	configHome := filepath.Join(home, ".config")
	ws := filepath.Join(t.TempDir(), "workspace with spaces")
	if err := os.MkdirAll(ws, 0700); err != nil {
		t.Fatal(err)
	}

	// ---- Combined disposable installation: bin/mpm + sibling mpm-gateway ----
	combinedDir := filepath.Join(t.TempDir(), "releases", "combined with spaces", "bin")
	if err := os.MkdirAll(combinedDir, 0700); err != nil {
		t.Fatal(err)
	}
	mpmBytes, err := os.ReadFile(mpmBin)
	if err != nil {
		t.Fatal(err)
	}
	combinedMPM := filepath.Join(combinedDir, "mpm")
	if err := os.WriteFile(combinedMPM, mpmBytes, 0700); err != nil {
		t.Fatal(err)
	}
	combinedLog := filepath.Join(t.TempDir(), "combined-gateway.log")
	writeGatewayRecorder(t, filepath.Join(combinedDir, "mpm-gateway"), combinedLog)
	for _, verb := range []string{"start", "status", "doctor", "stop"} {
		out, errOut, code := runGatewayCLIRelease(t, combinedMPM, home, configHome, ws, "gateway", verb)
		if code != 0 {
			t.Fatalf("combined mpm gateway %s: rc=%d out=%q err=%q", verb, code, out, errOut)
		}
	}
	gotLog, _ := os.ReadFile(combinedLog)
	for _, verb := range []string{"start", "status", "doctor", "stop"} {
		if !strings.Contains(string(gotLog), verb+"\n") {
			t.Fatalf("combined gateway delegation missing %s: %q", verb, gotLog)
		}
	}

	// ---- Separately pinned gateway: core-only bin/mpm + explicit manifest ----
	oldDir := filepath.Join(t.TempDir(), "releases", "approved old with spaces")
	oldGateway := filepath.Join(oldDir, "bin", "mpm-gateway")
	oldLog := filepath.Join(t.TempDir(), "old-gateway.log")
	writeGatewayRecorder(t, oldGateway, oldLog)
	requireNoSiblingDir := filepath.Join(t.TempDir(), "releases", "core only", "bin")
	if err := os.MkdirAll(requireNoSiblingDir, 0700); err != nil {
		t.Fatal(err)
	}
	coreMPM := filepath.Join(requireNoSiblingDir, "mpm")
	if err := os.WriteFile(coreMPM, mpmBytes, 0700); err != nil {
		t.Fatal(err)
	}
	oldSum, err := fileSHA256(oldGateway)
	if err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(configHome, "mpm", "gateway")
	manifestPath := filepath.Join(stateDir, "launch-manifest-b2.json")
	configPath := filepath.Join(stateDir, "gateway.json")
	writeGatewayTestFile(t, manifestPath, `{
  "pilot_root": "/tmp/pilot",
  "gateway_binary": `+quoteJSON(oldGateway)+`,
  "gateway_sha256": "`+oldSum+`",
  "backend_binary": "/tmp/approved backend/mpm-mcp",
  "backend_sha256": "`+strings.Repeat("b", 64)+`"
}
`, 0600)
	writeGatewayTestFile(t, configPath, `{
  "mode": "synthetic_pilot",
  "managed": {"manifest_path": `+quoteJSON(manifestPath)+`, "config_path": `+quoteJSON(configPath)+`}
}
`, 0600)
	for _, verb := range []string{"start", "status", "doctor", "stop"} {
		out, errOut, code := runGatewayCLIRelease(t, coreMPM, home, configHome, ws, "gateway", verb)
		if code != 0 {
			t.Fatalf("core-only mpm gateway %s: rc=%d out=%q err=%q", verb, code, out, errOut)
		}
	}
	gotOld, _ := os.ReadFile(oldLog)
	for _, verb := range []string{"start", "status", "doctor", "stop"} {
		if !strings.Contains(string(gotOld), verb+"\n") {
			t.Fatalf("core-only delegation missing %s: %q", verb, gotOld)
		}
	}

	// Ambiguity fails closed except stop (approved manifest) and explicit
	// adoption (running release sibling).
	newLog := filepath.Join(t.TempDir(), "new-gateway.log")
	writeGatewayRecorder(t, filepath.Join(combinedDir, "mpm-gateway"), newLog)
	out, errOut, code := runGatewayCLIRelease(t, combinedMPM, home, configHome, ws, "gateway", "status")
	if code == 0 || !strings.Contains(out+errOut, "ambiguous gateway executable") {
		t.Fatalf("ambiguous combined CLI status: rc=%d out=%q err=%q", code, out, errOut)
	}
	out, errOut, code = runGatewayCLIRelease(t, combinedMPM, home, configHome, ws, "gateway", "stop")
	if code != 0 || !strings.Contains(string(mustReadFile(t, oldLog)), "stop\n") {
		t.Fatalf("ambiguous stop should use approved manifest gateway: rc=%d out=%q err=%q", code, out, errOut)
	}
	out, errOut, code = runGatewayCLIRelease(t, combinedMPM, home, configHome, ws, "gateway", "setup", "--adopt-release")
	if code != 0 || !strings.Contains(string(mustReadFile(t, newLog)), "setup --adopt-release\n") {
		t.Fatalf("explicit adoption did not select running release: rc=%d out=%q err=%q", code, out, errOut)
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
