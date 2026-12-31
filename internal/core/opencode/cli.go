package opencode

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// CLIResolution describes the read-only OpenCode CLI candidate selected for
// passive observation (the activation monitor/dashboard and scheduler
// occupancy inspector). Path is always an explicit filesystem path; a bare
// executable name is never returned.
//
// Selection establishes path identity and filesystem shape only (a regular
// executable). It does not read or execute the file to prove that it is the
// OpenCode CLI, so callers must not describe the result as a content-verified
// CLI.
type CLIResolution struct {
	Path   string
	Source string
}

const (
	// CLISourceConfigured is an explicit MPM_OPENCODE_BIN override. The
	// operator asserts the path names the CLI; resolution checks only that it
	// is an explicit regular executable path and never probes its contents.
	CLISourceConfigured = "configured"
	// CLISourceUserInstall is the canonical per-user CLI install path
	// ($HOME/.opencode/bin/opencode), trusted by location convention rather
	// than by content inspection.
	CLISourceUserInstall = "user_install"
)

// CLIResolveError carries a bounded, stable reason for an unresolved runtime
// so passive observers can report honest unavailable telemetry without
// leaking arbitrary filesystem details into structured output.
type CLIResolveError struct {
	Reason string
	Path   string
	Err    error
}

func (e *CLIResolveError) Error() string {
	if e == nil {
		return "opencode CLI unavailable"
	}
	if e.Path != "" && e.Err != nil {
		return fmt.Sprintf("opencode CLI %q unavailable (%s): %v", e.Path, e.Reason, e.Err)
	}
	if e.Path != "" {
		return fmt.Sprintf("opencode CLI %q unavailable (%s)", e.Path, e.Reason)
	}
	if e.Err != nil {
		return fmt.Sprintf("opencode CLI unavailable (%s): %v", e.Reason, e.Err)
	}
	return fmt.Sprintf("opencode CLI unavailable (%s)", e.Reason)
}

func (e *CLIResolveError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// CLIUnavailableReason returns the stable reason token for a resolution
// failure, or "" when err is nil.
func CLIUnavailableReason(err error) string {
	if err == nil {
		return ""
	}
	var ce *CLIResolveError
	if errors.As(err, &ce) && ce.Reason != "" {
		return ce.Reason
	}
	return "cli_unavailable"
}

// ResolveCLI resolves the OpenCode CLI candidate for passive read-only
// observation.
//
// Precedence is deliberately narrow and PATH-independent:
//
//  1. MPM_OPENCODE_BIN, when set, must be an explicit path to a regular
//     executable. A broken configured path is an error, never a reason to
//     fall through to another binary. This is operator-asserted trust: the
//     path is accepted by shape and is not proven to be a CLI.
//  2. The canonical per-user CLI install at $HOME/.opencode/bin/opencode,
//     when it is a regular executable. This is location-trusted by
//     convention and likewise not content-verified.
//  3. Failure with a stable reason.
//
// PATH is never consulted. The desktop launcher is commonly installed as
// `opencode` on the system PATH while the genuine CLI lives under the user's
// home; resolving a bare `opencode` (especially under a systemd service PATH)
// can select the desktop GUI. Passive observers must not launch, probe or
// execute a candidate to classify it, so resolution cannot distinguish a CLI
// from any other regular executable placed at an accepted path; that
// distinction rests on the canonical location or the operator's explicit
// override.
func ResolveCLI() (CLIResolution, error) {
	return ResolveCLIWith(os.Getenv, os.UserHomeDir)
}

// ResolveCLIWith is ResolveCLI with injected environment/home lookup for
// deterministic tests.
func ResolveCLIWith(getenv func(string) string, userHomeDir func() (string, error)) (CLIResolution, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	if userHomeDir == nil {
		userHomeDir = os.UserHomeDir
	}

	if raw := strings.TrimSpace(getenv(EnvOpenCodeBin)); raw != "" {
		path, err := validateExplicitCLIPath(raw)
		if err != nil {
			return CLIResolution{}, err
		}
		return CLIResolution{Path: path, Source: CLISourceConfigured}, nil
	}

	home, err := userHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		if err == nil {
			err = errors.New("home directory is empty")
		}
		return CLIResolution{}, &CLIResolveError{Reason: "user_home_unavailable", Err: err}
	}
	candidate := filepath.Join(home, ".opencode", "bin", "opencode")
	if err := validateCLIExecutable(candidate, "cli_not_found"); err != nil {
		return CLIResolution{}, err
	}
	return CLIResolution{Path: candidate, Source: CLISourceUserInstall}, nil
}

func validateExplicitCLIPath(raw string) (string, error) {
	if filepath.Base(raw) == raw {
		return "", &CLIResolveError{
			Reason: "configured_cli_not_path",
			Path:   raw,
			Err:    errors.New("must be an explicit path, not a bare executable name"),
		}
	}
	path := raw
	if !filepath.IsAbs(path) {
		abs, err := filepath.Abs(path)
		if err != nil {
			return "", &CLIResolveError{Reason: "configured_cli_invalid", Path: raw, Err: err}
		}
		path = abs
	}
	if err := validateCLIExecutable(path, "configured_cli_invalid"); err != nil {
		return "", err
	}
	return path, nil
}

func validateCLIExecutable(path, missingReason string) error {
	info, err := os.Stat(path)
	if err != nil {
		reason := "cli_invalid"
		if os.IsNotExist(err) {
			reason = missingReason
		}
		return &CLIResolveError{Reason: reason, Path: path, Err: err}
	}
	if !info.Mode().IsRegular() {
		return &CLIResolveError{
			Reason: "cli_not_regular",
			Path:   path,
			Err:    fmt.Errorf("not a regular file (mode %s)", info.Mode()),
		}
	}
	if info.Mode().Perm()&0o111 == 0 {
		return &CLIResolveError{
			Reason: "cli_not_executable",
			Path:   path,
			Err:    fmt.Errorf("not executable (mode %s)", info.Mode().Perm()),
		}
	}
	return nil
}
