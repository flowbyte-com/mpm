package opencode

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFakeCLI(t *testing.T, path string, mode os.FileMode) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestResolveCLIExplicitOverrideWins(t *testing.T) {
	home := t.TempDir()
	writeFakeCLI(t, filepath.Join(home, ".opencode", "bin", "opencode"), 0o755)
	explicit := writeFakeCLI(t, filepath.Join(t.TempDir(), "custom-opencode"), 0o700)

	got, err := ResolveCLIWith(
		func(key string) string {
			if key == EnvOpenCodeBin {
				return explicit
			}
			return ""
		},
		func() (string, error) { return home, nil },
	)
	if err != nil {
		t.Fatalf("ResolveCLIWith: %v", err)
	}
	if got.Path != explicit || got.Source != CLISourceConfigured {
		t.Fatalf("resolution = %+v, want explicit %s", got, explicit)
	}
}

func TestResolveCLIConfiguredPathFailureDoesNotFallBack(t *testing.T) {
	home := t.TempDir()
	writeFakeCLI(t, filepath.Join(home, ".opencode", "bin", "opencode"), 0o755)
	dir := t.TempDir()
	notExecutable := writeFakeCLI(t, filepath.Join(t.TempDir(), "not-exec"), 0o644)

	cases := []struct {
		name   string
		value  string
		reason string
	}{
		{"bare_name", "opencode", "configured_cli_not_path"},
		{"missing", filepath.Join(t.TempDir(), "missing-opencode"), "configured_cli_invalid"},
		{"directory", dir, "cli_not_regular"},
		{"not_executable", notExecutable, "cli_not_executable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ResolveCLIWith(
				func(key string) string {
					if key == EnvOpenCodeBin {
						return tc.value
					}
					return ""
				},
				func() (string, error) { return home, nil },
			)
			if err == nil {
				t.Fatalf("ResolveCLIWith accepted %q", tc.value)
			}
			if got := CLIUnavailableReason(err); got != tc.reason {
				t.Fatalf("reason = %q, want %q (err=%v)", got, tc.reason, err)
			}
		})
	}
}

func TestResolveCLISelectsCanonicalUserInstallNotPATHDesktop(t *testing.T) {
	home := t.TempDir()
	canonical := writeFakeCLI(t, filepath.Join(home, ".opencode", "bin", "opencode"), 0o755)
	desktopDir := t.TempDir()
	writeFakeCLI(t, filepath.Join(desktopDir, "opencode"), 0o755)
	t.Setenv("PATH", desktopDir)

	got, err := ResolveCLIWith(
		func(string) string { return "" },
		func() (string, error) { return home, nil },
	)
	if err != nil {
		t.Fatalf("ResolveCLIWith: %v", err)
	}
	if got.Path != canonical || got.Source != CLISourceUserInstall {
		t.Fatalf("resolution = %+v, want canonical user install %s", got, canonical)
	}
}

func TestResolveCLIMissingCLIWithPATHDesktopFailsClosed(t *testing.T) {
	home := t.TempDir()
	desktopDir := t.TempDir()
	writeFakeCLI(t, filepath.Join(desktopDir, "opencode"), 0o755)
	t.Setenv("PATH", desktopDir)

	_, err := ResolveCLIWith(
		func(string) string { return "" },
		func() (string, error) { return home, nil },
	)
	if err == nil {
		t.Fatal("ResolveCLIWith selected a PATH executable")
	}
	if got := CLIUnavailableReason(err); got != "cli_not_found" {
		t.Fatalf("reason = %q, want cli_not_found (err=%v)", got, err)
	}
	if strings.Contains(err.Error(), desktopDir) {
		t.Fatalf("missing canonical CLI error unexpectedly names PATH desktop %q: %v", desktopDir, err)
	}
}

func TestResolveCLICanonicalNonExecutableFailsClosed(t *testing.T) {
	home := t.TempDir()
	writeFakeCLI(t, filepath.Join(home, ".opencode", "bin", "opencode"), 0o644)

	_, err := ResolveCLIWith(
		func(string) string { return "" },
		func() (string, error) { return home, nil },
	)
	if err == nil {
		t.Fatal("ResolveCLIWith accepted a non-executable canonical CLI")
	}
	if got := CLIUnavailableReason(err); got != "cli_not_executable" {
		t.Fatalf("reason = %q, want cli_not_executable", got)
	}
}

func TestResolveCLIHomeUnavailable(t *testing.T) {
	_, err := ResolveCLIWith(
		func(string) string { return "" },
		func() (string, error) { return "", nil },
	)
	if err == nil {
		t.Fatal("ResolveCLIWith succeeded without a home directory")
	}
	if got := CLIUnavailableReason(err); got != "user_home_unavailable" {
		t.Fatalf("reason = %q, want user_home_unavailable", got)
	}
}

func TestResolveCLICanonicalSymlinkToExecutable(t *testing.T) {
	home := t.TempDir()
	target := writeFakeCLI(t, filepath.Join(t.TempDir(), "versioned-opencode"), 0o755)
	canonical := filepath.Join(home, ".opencode", "bin", "opencode")
	if err := os.MkdirAll(filepath.Dir(canonical), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, canonical); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	got, err := ResolveCLIWith(
		func(string) string { return "" },
		func() (string, error) { return home, nil },
	)
	if err != nil || got.Path != canonical {
		t.Fatalf("resolution = %+v err=%v, want canonical symlink path", got, err)
	}
}
