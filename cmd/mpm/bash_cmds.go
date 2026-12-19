// bash_cmds.go — local operator-only `mpm bash` command family.
//
// This surface is CLI-only by design: it is not registered in the tool
// registry, not exposed over MCP or the gateway, and has no remote execution
// path. It runs with the invoking local user's authority and refuses
// privilege elevation. Default state is disabled.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/flowbyte-com/mpm-core/config"
	"github.com/flowbyte-com/mpm-core/usererror"
	"github.com/flowbyte-com/mpm/internal/localbash"
)

func bashHelpToken(s string) bool {
	return s == "help" || s == "-h" || s == "--help"
}

func bashManager() *localbash.Manager {
	return localbash.New(config.GetWorkspace())
}

func handleBash(args []string) int {
	if len(args) == 0 {
		return printBashHelp()
	}
	if args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		return printBashHelp()
	}
	switch args[0] {
	case "run":
		return handleBashRun(args[1:])
	case "history":
		return handleBashHistory(args[1:])
	case "status":
		return handleBashStatus(args[1:])
	case "on":
		return handleBashSetEnabled(args[1:], true)
	case "off":
		return handleBashSetEnabled(args[1:], false)
	default:
		usererror.Error("mpm bash: unknown verb %q (available: run, history, status, on, off)", args[0])
		return 1
	}
}

func printBashHelp() int {
	fmt.Println(`MPM · Bash — local operator-only bash runner and bounded private history

This command is local-only and disabled by default. There is no remote
surface, MCP tool or gateway operation. It runs with the invoking user's
authority and enforces no privilege elevation (refuses setuid/setgid shells;
no sudo/su path), and it is not a sandbox.

Usage:
  mpm bash run [options] [--] <bash command> [args...]
  mpm bash history [--limit N] [--json|-j]
  mpm bash status [--json|-j]
  mpm bash on [--json|-j]
  mpm bash off [--json|-j]

run options:
  --timeout <duration>          command bound (default 30s; max 1h)
  --max-output <bytes>          combined stdout+stderr display bound
                                (default 65536; max 1048576)
  --cwd <path>                  working directory for the command
  --json|-j                     structured result only (child output is not
                                forwarded; raw output is never retained)
  --                            end of options; remaining tokens are the
                                bash command string joined by spaces
  -h, --help                    show help without running anything

run exit codes: 0 success; child exit status on command failure; 124 timeout;
130 cancelled/interrupted; 127 shell start failure; 1 refusal/audit failure.
The child runs in its own process group; timeout/cancellation and leftover
group members are terminated on cleanup.

history:
  Retains the newest 1000 attempts in a private 0600 JSON file under the 0700
  workspace bash directory, updated atomically under an exclusive lock. It
  includes refusals, failures and timeouts with UTC timestamps, outcome, exit
  status where available and the sanitized/redacted command text (bounded to
  2048 bytes). Child stdout/stderr, environment, paths and raw commands are
  never retained. Sanitization uses the conservative shared credential and
  terminal-control sanitizer; it is heuristic, can over-redact benign text and
  cannot guarantee detection of every unknown or obfuscated secret. History
  permissions/ownership/symlink integrity are verified and audit failure
  fails closed: no command executes unless the pre-execution audit record can
  be written. Corrupt state fails closed (disabled).`)
	return 0
}

func printBashRunHelp() int {
	fmt.Println(`Usage: mpm bash run [options] [--] <bash command> [args...]

Runs one bash command locally when ` + "`mpm bash on`" + ` has enabled this
workspace's local bash runner. Disabled by default; no remote/MCP/gateway
surface and no privilege elevation.

Options:
  --timeout <duration>   bound (default 30s; max 1h); accepts Go duration
                         strings (e.g. 500ms, 30s, 2m) or integer seconds
  --max-output <bytes>   combined stdout+stderr display cap
                         (default 65536; max 1048576)
  --cwd <path>           working directory (must exist)
  --json, -j             print structured outcome metadata only; child output
                         is not forwarded and is never persisted
  --                     stop option parsing; the remaining args form the
                         bash command string (joined with spaces)
  -h, --help             show this help

The command is passed to bash -c in its own process group. On timeout or
cancellation the group is terminated and leftovers are killed on cleanup.
History stores only sanitized, redacted, bounded command text and outcome
metadata — never stdout/stderr.`)
	return 0
}

func printBashHistoryHelp() int {
	fmt.Println(`Usage: mpm bash history [--limit N] [--json|-j]

Show newest-first bounded attempt history (latest 1000 retained). Entries
include refusals, failures and timeouts with timestamps, outcome, exit status
where available, and redacted bounded command text. No stdout/stderr is
retained.

Options:
  --limit N    entries to show (1..1000; default 50)
  --json, -j   structured JSON output
  -h, --help   show this help`)
	return 0
}

func printBashStatusHelp() int {
	fmt.Println(`Usage: mpm bash status [--json|-j]

Read-only status of local bash enablement, history count and configured
limits. Missing state means disabled (the default); corrupt state or insecure
history fails closed with a clear error.

Options:
  --json, -j   structured JSON output
  -h, --help   show this help`)
	return 0
}

func printBashToggleHelp(verb string) int {
	fmt.Printf(`Usage: mpm bash %s [--json|-j]

Locally %s the operator-only bash runner for this workspace. This is a local
control only; there is no remote/MCP/gateway control and no privilege
elevation.

Options:
  --json, -j   structured JSON output
  -h, --help   show this help
`, verb, map[string]string{"on": "enable", "off": "disable"}[verb])
	return 0
}

type bashRunFlags struct {
	timeout      time.Duration
	maxOutput    int
	timeoutSet   bool
	maxOutputSet bool
	cwd          string
	json         bool
	command      string
	help         bool
}

func parseBashDuration(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, fmt.Errorf("timeout must not be empty")
	}
	if d, err := time.ParseDuration(raw); err == nil {
		return d, nil
	}
	if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return time.Duration(n) * time.Second, nil
	}
	return 0, fmt.Errorf("invalid timeout %q (use e.g. 500ms, 30s, 2m or integer seconds)", raw)
}

func parseBashRunArgs(args []string) (*bashRunFlags, error) {
	f := &bashRunFlags{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		name, inline, hasInline := strings.Cut(a, "=")
		take := func() (string, error) {
			if hasInline {
				return inline, nil
			}
			if i+1 >= len(args) {
				return "", fmt.Errorf("%s requires a value", name)
			}
			i++
			return args[i], nil
		}
		switch {
		case a == "--":
			f.command = strings.Join(args[i+1:], " ")
			return f, nil
		case a == "--json" || a == "-j":
			f.json = true
		case a == "--help" || a == "-h" || a == "help":
			f.help = true
			return f, nil
		case name == "--timeout":
			v, err := take()
			if err != nil {
				return nil, err
			}
			d, err := parseBashDuration(v)
			if err != nil {
				return nil, err
			}
			if d < time.Millisecond || d > localbash.MaxTimeout {
				return nil, fmt.Errorf("--timeout must be between 1ms and %s", localbash.MaxTimeout)
			}
			f.timeout, f.timeoutSet = d, true
		case name == "--max-output":
			v, err := take()
			if err != nil {
				return nil, err
			}
			n, err := strconv.Atoi(v)
			if err != nil {
				return nil, fmt.Errorf("--max-output must be an integer byte count")
			}
			if n < 1 || n > localbash.MaxMaxOutputBytes {
				return nil, fmt.Errorf("--max-output must be between 1 and %d bytes", localbash.MaxMaxOutputBytes)
			}
			f.maxOutput, f.maxOutputSet = n, true
		case name == "--cwd":
			v, err := take()
			if err != nil {
				return nil, err
			}
			if strings.TrimSpace(v) == "" {
				return nil, fmt.Errorf("--cwd must not be empty")
			}
			f.cwd = v
		case strings.HasPrefix(a, "-"):
			return nil, fmt.Errorf("unknown option %q for `mpm bash run` (use -- before a command beginning with '-')", a)
		default:
			f.command = strings.Join(args[i:], " ")
			return f, nil
		}
	}
	return f, nil
}

func handleBashRun(args []string) int {
	if len(args) == 0 {
		return printBashRunHelp()
	}
	f, err := parseBashRunArgs(args)
	if err != nil {
		usererror.Error("mpm bash run: %v", err)
		return 1
	}
	if f.help {
		return printBashRunHelp()
	}
	if f.cwd != "" {
		info, err := os.Stat(f.cwd)
		if err != nil {
			usererror.Error("mpm bash run: --cwd %s is unavailable: %v", f.cwd, err)
			return 1
		}
		if !info.IsDir() {
			usererror.Error("mpm bash run: --cwd %s is not a directory", f.cwd)
			return 1
		}
	}

	mgr := bashManager()
	mgr.StreamOutput = !f.json

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	req := localbash.RunRequest{
		Command:        f.command,
		Timeout:        f.timeout,
		MaxOutputBytes: f.maxOutput,
		Dir:            f.cwd,
		Stdin:          os.Stdin,
		Stdout:         os.Stdout,
		Stderr:         os.Stderr,
	}
	res, runErr := mgr.Run(ctx, req)

	if f.json {
		doc := map[string]interface{}{
			"success":               runErr == nil && res.Outcome == localbash.OutcomeSuccess,
			"command":               "run",
			"outcome":               res.Outcome,
			"duration_ms":           res.DurationMs,
			"output_bytes":          res.OutputBytes,
			"output_truncated":      res.OutputTruncated,
			"command_redacted":      res.CommandRedacted,
			"command_truncated":     res.CommandTruncated,
			"process_group_cleaned": res.ProcessGroupCleaned,
		}
		if res.ExitCode != nil {
			doc["exit_code"] = *res.ExitCode
		}
		if res.Reason != "" {
			doc["reason"] = res.Reason
		}
		if res.StartedAtRFC3339 != "" {
			doc["started_at"] = res.StartedAt
			doc["started_at_rfc3339"] = res.StartedAtRFC3339
			doc["completed_at"] = res.CompletedAt
			doc["completed_at_rfc3339"] = res.CompletedAtRFC3339
		}
		if runErr != nil {
			doc["error"] = runErr.Error()
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if encErr := enc.Encode(doc); encErr != nil {
			usererror.Error("mpm bash run: json encode failed: %v", encErr)
			return 1
		}
		if runErr != nil {
			usererror.Error("mpm bash run: %v", runErr)
		}
		return bashRunExitCode(res, runErr)
	}

	if runErr != nil {
		usererror.Error("mpm bash run: %v", runErr)
	}
	switch res.Outcome {
	case localbash.OutcomeRefused:
		switch res.Reason {
		case localbash.ReasonDisabled:
			usererror.Error("mpm bash: disabled (default off); run `mpm bash on` to enable locally")
		case localbash.ReasonEmptyCommand:
			// runErr already reported if present
		}
	case localbash.OutcomeTimeout:
		timeout := f.timeout
		if timeout == 0 {
			timeout = localbash.DefaultTimeout
		}
		usererror.Error("mpm bash: command timed out after %s; process group terminated", timeout)
	case localbash.OutcomeCancelled:
		usererror.Error("mpm bash: command cancelled; process group terminated")
	}
	if res.OutputTruncated && res.Outcome != localbash.OutcomeRefused {
		limit := f.maxOutput
		if limit == 0 {
			limit = localbash.DefaultMaxOutputBytes
		}
		usererror.Warn("mpm bash: output truncated at %d bytes (stdout+stderr combined)", limit)
	}
	return bashRunExitCode(res, runErr)
}

func bashRunExitCode(res localbash.RunResult, runErr error) int {
	if runErr != nil {
		if res.Reason == localbash.ReasonShellUnavail || res.Reason == localbash.ReasonStartFailed {
			return 127
		}
		return 1
	}
	switch res.Outcome {
	case localbash.OutcomeSuccess:
		return 0
	case localbash.OutcomeFailed:
		if res.ExitCode != nil && *res.ExitCode > 0 && *res.ExitCode <= 255 {
			return *res.ExitCode
		}
		return 1
	case localbash.OutcomeTimeout:
		return 124
	case localbash.OutcomeCancelled:
		return 130
	default:
		return 1
	}
}

func handleBashHistory(args []string) int {
	limit := localbash.DefaultHistoryLimit
	jsonOut := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		name, inline, hasInline := strings.Cut(a, "=")
		switch {
		case a == "-h" || a == "--help" || a == "help":
			return printBashHistoryHelp()
		case a == "--json" || a == "-j":
			jsonOut = true
		case name == "--limit" || a == "-l":
			var raw string
			if hasInline {
				raw = inline
			} else {
				if i+1 >= len(args) {
					usererror.Error("mpm bash history: --limit requires a value")
					return 1
				}
				i++
				raw = args[i]
			}
			n, err := strconv.Atoi(raw)
			if err != nil || n < 1 || n > localbash.MaxHistoryEntries {
				usererror.Error("mpm bash history: --limit must be an integer between 1 and %d", localbash.MaxHistoryEntries)
				return 1
			}
			limit = n
		default:
			usererror.Error("mpm bash history: unknown option %q", a)
			return 1
		}
	}

	mgr := bashManager()
	entries, total, err := mgr.History(limit)
	if err != nil {
		usererror.Error("mpm bash history: %v", err)
		return 1
	}
	if jsonOut {
		doc := map[string]interface{}{
			"success": true,
			"command": "history",
			"count":   len(entries),
			"limit":   limit,
			"total":   total,
			"entries": entries,
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(doc); err != nil {
			usererror.Error("mpm bash history: json encode failed: %v", err)
			return 1
		}
		return 0
	}
	fmt.Println("MPM · Bash · history")
	fmt.Printf("showing %d of %d stored attempts (latest %d retained; stdout/stderr never retained)\n",
		len(entries), total, localbash.MaxHistoryEntries)
	if len(entries) == 0 {
		fmt.Println("  (no bash attempts recorded)")
		return 0
	}
	for _, e := range entries {
		flags := ""
		if e.CommandRedacted {
			flags += " redacted"
		}
		if e.CommandTruncated {
			flags += " truncated"
		}
		exit := ""
		if e.ExitCode != nil {
			exit = fmt.Sprintf(" exit=%d", *e.ExitCode)
		}
		reason := ""
		if e.Reason != "" {
			reason = " reason=" + e.Reason
		}
		when := e.StartedAtRFC3339
		if e.CompletedAtRFC3339 != "" {
			when = e.CompletedAtRFC3339
		}
		fmt.Printf("  %s outcome=%s%s%s duration_ms=%d%s\n    %s\n",
			when, e.Outcome, exit, reason, e.DurationMs, flags, e.Command)
	}
	return 0
}

func handleBashStatus(args []string) int {
	jsonOut := false
	for _, a := range args {
		switch a {
		case "-h", "--help", "help":
			return printBashStatusHelp()
		case "--json", "-j":
			jsonOut = true
		default:
			usererror.Error("mpm bash status: unknown option %q", a)
			return 1
		}
	}
	mgr := bashManager()
	st, err := mgr.Status()
	if err != nil {
		if jsonOut {
			doc := map[string]interface{}{
				"success":     false,
				"command":     "status",
				"state_valid": st.StateValid,
				"enabled":     st.Enabled,
				"error":       err.Error(),
			}
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(doc)
		}
		usererror.Error("mpm bash status: %v", err)
		return 1
	}
	if jsonOut {
		doc := map[string]interface{}{
			"success":                    true,
			"command":                    "status",
			"enabled":                    st.Enabled,
			"default_enabled":            st.DefaultEnabled,
			"local_only":                 st.LocalOnly,
			"remote_surface":             st.RemoteSurface,
			"privilege_elevation":        st.PrivilegeElevation,
			"state_valid":                st.StateValid,
			"history_count":              st.HistoryCount,
			"history_limit":              st.HistoryLimit,
			"history_redacted_count":     st.HistoryRedactedCount,
			"default_timeout_seconds":    st.DefaultTimeoutSeconds,
			"max_timeout_seconds":        st.MaxTimeoutSeconds,
			"default_max_output_bytes":   st.DefaultMaxOutputBytes,
			"max_output_bytes_limit":     st.MaxOutputBytesLimit,
			"max_command_bytes":          st.MaxCommandBytes,
			"history_protection":         st.HistoryProtection,
			"privilege_elevation_policy": st.PrivilegeElevationPolicy,
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(doc); err != nil {
			usererror.Error("mpm bash status: json encode failed: %v", err)
			return 1
		}
		return 0
	}
	stateLine := "○ disabled (default off)"
	if st.Enabled {
		stateLine = "✓ enabled (local operator-only)"
	}
	fmt.Println("MPM · Bash")
	fmt.Printf("  state      %s\n", stateLine)
	fmt.Printf("  history    %d attempts stored · latest %d retained · %d redacted/truncated\n",
		st.HistoryCount, st.HistoryLimit, st.HistoryRedactedCount)
	fmt.Printf("  timeout    default %ds · max %ds\n", st.DefaultTimeoutSeconds, st.MaxTimeoutSeconds)
	fmt.Printf("  output     default %d bytes · max %d bytes (stdout+stderr combined; never retained)\n",
		st.DefaultMaxOutputBytes, st.MaxOutputBytesLimit)
	fmt.Printf("  history    %s\n", st.HistoryProtection)
	fmt.Printf("  authority  local only (no MCP/gateway/remote surface); no privilege elevation\n")
	return 0
}

func handleBashSetEnabled(args []string, enabled bool) int {
	verb := "off"
	if enabled {
		verb = "on"
	}
	jsonOut := false
	for _, a := range args {
		switch a {
		case "-h", "--help", "help":
			return printBashToggleHelp(verb)
		case "--json", "-j":
			jsonOut = true
		default:
			usererror.Error("mpm bash %s: unknown option %q", verb, a)
			return 1
		}
	}
	mgr := bashManager()
	st, err := mgr.SetEnabled(enabled)
	if err != nil {
		usererror.Error("mpm bash %s: %v", verb, err)
		return 1
	}
	if jsonOut {
		doc := map[string]interface{}{
			"success":             true,
			"command":             verb,
			"enabled":             st.Enabled,
			"local_only":          true,
			"remote_surface":      false,
			"privilege_elevation": false,
			"updated_at":          st.UpdatedAt,
			"updated_at_rfc3339":  st.UpdatedAtRFC3339,
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(doc); err != nil {
			usererror.Error("mpm bash %s: json encode failed: %v", verb, err)
			return 1
		}
		return 0
	}
	if enabled {
		fmt.Println("mpm bash enabled locally (operator-only; default off).")
	} else {
		fmt.Println("mpm bash disabled locally.")
	}
	return 0
}
