// cmd/mpm/activation_cmds.go — issue #317 local operator arming surface and
// issue #323 read-only session monitor.
//
// `mpm activation arm|status|disarm` is the smallest supported operator-only
// interface over the existing activation launch config, system_config limits,
// sanitised approved policy snapshot and explicit bounded lifetime launch
// budget. `mpm activation monitor` is a read-only CLI view; it is not an
// agent/MCP tool and never provides activation authority or remote
// enable/config/budget reset.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/flowbyte-com/mpm-core/activationlaunch"
	"github.com/flowbyte-com/mpm-core/usererror"
)

func activationHelpToken(s string) bool {
	return s == "help" || s == "-h" || s == "--help"
}

func handleActivation(args []string) int {
	if len(args) == 0 {
		printActivationHelp()
		return 0
	}
	for _, a := range args {
		if activationHelpToken(a) {
			printActivationHelp()
			return 0
		}
	}
	switch args[0] {
	case "arm":
		return handleActivationArm(args[1:])
	case "status":
		return handleActivationStatusCmd(args[1:])
	case "disarm":
		return handleActivationDisarm(args[1:])
	case "monitor":
		return handleActivationMonitor(args[1:])
	default:
		usererror.Error("mpm activation: unknown verb %q (available: arm, status, disarm, monitor)", args[0])
		return 1
	}
}

type activationArmFlags struct {
	configPath         string
	maxLaunches        int64
	maxLaunchesSet     bool
	expiresIn          string
	expiresInSet       bool
	unlimitedLaunches  bool
	maxInflight        int
	maxInflightSet     bool
	minIntervalSeconds int
	minIntervalSet     bool
	maxQueue           int
	maxQueueSet        bool
	json               bool
}

func parseActivationArmFlags(args []string) (*activationArmFlags, error) {
	f := &activationArmFlags{
		configPath:         activationlaunch.DefaultConfigPath(),
		maxInflight:        activationlaunch.DefaultMaxInflight,
		minIntervalSeconds: activationlaunch.DefaultMinIntervalSeconds,
		maxQueue:           activationlaunch.DefaultMaxQueue,
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		name, inline, hasInline := strings.Cut(arg, "=")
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
		parseInt := func(label, raw string) (int64, error) {
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				return 0, fmt.Errorf("%s must be an integer, got %q", label, raw)
			}
			return n, nil
		}
		switch name {
		case "--json", "-j":
			f.json = true
		case "--config":
			v, err := take()
			if err != nil {
				return nil, err
			}
			if strings.TrimSpace(v) == "" {
				return nil, fmt.Errorf("--config must not be empty")
			}
			f.configPath = v
		case "--max-launches":
			v, err := take()
			if err != nil {
				return nil, err
			}
			n, err := parseInt("--max-launches", v)
			if err != nil {
				return nil, err
			}
			f.maxLaunches, f.maxLaunchesSet = n, true
		case "--expires-in":
			v, err := take()
			if err != nil {
				return nil, err
			}
			if strings.TrimSpace(v) == "" {
				return nil, fmt.Errorf("--expires-in must not be empty")
			}
			f.expiresIn, f.expiresInSet = v, true
		case "--unlimited-launches":
			if hasInline {
				return nil, fmt.Errorf("--unlimited-launches does not take a value")
			}
			f.unlimitedLaunches = true
		case "--max-inflight":
			v, err := take()
			if err != nil {
				return nil, err
			}
			n, err := parseInt("--max-inflight", v)
			if err != nil {
				return nil, err
			}
			f.maxInflight, f.maxInflightSet = int(n), true
		case "--min-interval-seconds":
			v, err := take()
			if err != nil {
				return nil, err
			}
			n, err := parseInt("--min-interval-seconds", v)
			if err != nil {
				return nil, err
			}
			f.minIntervalSeconds, f.minIntervalSet = int(n), true
		case "--max-queue":
			v, err := take()
			if err != nil {
				return nil, err
			}
			n, err := parseInt("--max-queue", v)
			if err != nil {
				return nil, err
			}
			f.maxQueue, f.maxQueueSet = int(n), true
		default:
			return nil, fmt.Errorf("unknown flag: %s", arg)
		}
	}
	return f, nil
}

type activationStatusFlags struct {
	configPath string
	json       bool
}

func parseActivationStatusFlags(args []string) (*activationStatusFlags, error) {
	f := &activationStatusFlags{configPath: activationlaunch.DefaultConfigPath()}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		name, inline, hasInline := strings.Cut(arg, "=")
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
		switch name {
		case "--json", "-j":
			f.json = true
		case "--config":
			v, err := take()
			if err != nil {
				return nil, err
			}
			if strings.TrimSpace(v) == "" {
				return nil, fmt.Errorf("--config must not be empty")
			}
			f.configPath = v
		default:
			return nil, fmt.Errorf("unknown flag: %s", arg)
		}
	}
	return f, nil
}

func parseActivationExpiryDuration(raw string) (time.Duration, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, fmt.Errorf("--expires-in must not be empty")
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("--expires-in %q is not a valid duration", raw)
	}
	if d <= 0 {
		return 0, fmt.Errorf("--expires-in must be a positive duration")
	}
	if d%time.Second != 0 {
		return 0, fmt.Errorf("--expires-in must resolve to whole seconds")
	}
	return d, nil
}

func handleActivationArm(args []string) int {
	f, err := parseActivationArmFlags(args)
	if err != nil {
		usererror.Error("mpm activation arm: %v", err)
		return 1
	}
	if f.unlimitedLaunches && f.maxLaunchesSet {
		usererror.Error("mpm activation arm: --unlimited-launches cannot be combined with --max-launches")
		return 1
	}
	if f.maxInflightSet && (f.maxInflight < 1 || f.maxInflight > activationlaunch.MaxPilotInflight) {
		usererror.Error("mpm activation arm: --max-inflight must be 1..%d", activationlaunch.MaxPilotInflight)
		return 1
	}
	if f.maxQueueSet && (f.maxQueue < 1 || f.maxQueue > activationlaunch.MaxPilotQueue) {
		usererror.Error("mpm activation arm: --max-queue must be 1..%d", activationlaunch.MaxPilotQueue)
		return 1
	}
	if f.minIntervalSet && (f.minIntervalSeconds < 0 || f.minIntervalSeconds > activationlaunch.MaxPilotMinInterval) {
		usererror.Error("mpm activation arm: --min-interval-seconds must be 0..%d", activationlaunch.MaxPilotMinInterval)
		return 1
	}
	var expiryDuration time.Duration
	if f.expiresInSet {
		expiryDuration, err = parseActivationExpiryDuration(f.expiresIn)
		if err != nil {
			usererror.Error("mpm activation arm: %v", err)
			return 1
		}
	}
	cfg, err := activationlaunch.LoadConfig(f.configPath)
	if err != nil {
		usererror.Error("mpm activation arm: %v", err)
		return 1
	}
	dm := getDBConcrete()
	if dm == nil {
		usererror.Error("database unavailable")
		return 1
	}
	current, err := activationlaunch.LoadPilotSettingsChecked(dm)
	if err != nil {
		usererror.Error("mpm activation arm: %v", err)
		return 1
	}
	armedBefore := current.ArmedAt > 0
	// Re-arming to edit the launch config preserves currently armed limits
	// when a limit flag is omitted (explicit flags override; first arm uses
	// defaults). A preserved absolute expiry is never silently extended.
	if armedBefore {
		if !f.maxInflightSet {
			f.maxInflight = current.MaxInflight
		}
		if !f.minIntervalSet {
			f.minIntervalSeconds = current.MinIntervalSeconds
		}
		if !f.maxQueueSet {
			f.maxQueue = current.MaxQueue
		}
	}
	now := time.Now().UTC()
	expiresAt := int64(0)
	if armedBefore {
		expiresAt = current.ExpiresAt
	}
	if f.expiresInSet {
		expiresAt = now.Add(expiryDuration).Unix()
		if expiresAt <= now.Unix() {
			usererror.Error("mpm activation arm: --expires-in did not resolve to a future expiry")
			return 1
		}
	}
	maxTotalLaunches := current.MaxTotalLaunches
	unlimited := current.UnlimitedLaunches
	if f.maxLaunchesSet {
		if f.maxLaunches < 1 || f.maxLaunches > activationlaunch.MaxPilotLaunches {
			usererror.Error("mpm activation arm: max_launches must be 1..%d", activationlaunch.MaxPilotLaunches)
			return 1
		}
		maxTotalLaunches = f.maxLaunches
		unlimited = false
	} else if f.unlimitedLaunches {
		unlimited = true
		maxTotalLaunches = 0
	} else if !armedBefore {
		usererror.Error("mpm activation arm: --max-launches is required (explicit bounded lifetime launch budget), or use --expires-in <duration> --unlimited-launches")
		return 1
	}
	if unlimited {
		if expiresAt <= 0 {
			usererror.Error("mpm activation arm: --unlimited-launches requires a finite --expires-in window")
			return 1
		}
		maxTotalLaunches = 0
	} else if maxTotalLaunches <= 0 {
		usererror.Error("mpm activation arm: --max-launches is required (explicit bounded lifetime launch budget), or use --expires-in <duration> --unlimited-launches")
		return 1
	}
	if expiresAt > 0 && expiresAt <= now.Unix() {
		usererror.Error("mpm activation arm: armed activation authority window is expired; supply --expires-in <duration> to re-arm")
		return 1
	}
	status, err := activationlaunch.ArmPilot(dm, cfg, activationlaunch.ArmParams{
		MaxTotalLaunches:   maxTotalLaunches,
		ExpiresAt:          expiresAt,
		UnlimitedLaunches:  unlimited,
		MaxInflight:        f.maxInflight,
		MinIntervalSeconds: f.minIntervalSeconds,
		MaxQueue:           f.maxQueue,
		Now:                now,
	})
	if err != nil {
		usererror.Error("mpm activation arm: %v", err)
		return 1
	}
	return renderActivationOperatorStatus("arm", f.configPath, status, true, f.json)
}

func handleActivationDisarm(args []string) int {
	jsonOut := false
	for _, a := range args {
		switch a {
		case "--json", "-j":
			jsonOut = true
		default:
			usererror.Error("mpm activation disarm: unknown option %q", a)
			return 1
		}
	}
	dm := getDBConcrete()
	if dm == nil {
		usererror.Error("database unavailable")
		return 1
	}
	status, err := activationlaunch.DisarmPilot(dm)
	if err != nil {
		usererror.Error("mpm activation disarm: %v", err)
		return 1
	}
	return renderActivationOperatorStatus("disarm", activationlaunch.DefaultConfigPath(), status, false, jsonOut)
}

func handleActivationStatusCmd(args []string) int {
	f, err := parseActivationStatusFlags(args)
	if err != nil {
		usererror.Error("mpm activation status: %v", err)
		return 1
	}
	ro, err := getDBReadOnly()
	if err != nil || ro == nil {
		usererror.Error("mpm activation status: database unavailable: %v", err)
		return 1
	}
	defer ro.Close()
	status, matches, err := activationlaunch.ReadPilotStatusForOperator(ro, f.configPath)
	if err != nil {
		usererror.Error("mpm activation status: %v", err)
		return 1
	}
	return renderActivationOperatorStatus("status", f.configPath, status, matches, f.json)
}

func renderActivationOperatorStatus(command, configPath string, status activationlaunch.PilotStatus, configMatches bool, jsonOut bool) int {
	choices := map[string]activationlaunch.ApprovedTarget{}
	if status.ApprovedChoices != nil {
		choices = status.ApprovedChoices.Targets
	}
	if jsonOut {
		doc := map[string]interface{}{
			"success":                     true,
			"command":                     command,
			"config_path":                 configPath,
			"config_matches_armed_policy": configMatches,
			"enabled":                     status.Enabled,
			"effective_enabled":           status.EffectiveEnabled,
			"expired":                     status.Expired,
			"expires_at":                  status.ExpiresAt,
			"expires_at_rfc3339":          status.ExpiresAtRFC3339,
			"time_remaining_seconds":      status.TimeRemainingSeconds,
			"unlimited_launches":          status.UnlimitedLaunches,
			"policy_source":               status.PolicySource,
			"policy_valid":                status.PolicyValid,
			"max_inflight":                status.MaxInflight,
			"min_interval_seconds":        status.MinIntervalSeconds,
			"max_queue":                   status.MaxQueue,
			"max_total_launches":          status.MaxTotalLaunches,
			"armed_at":                    status.ArmedAt,
			"budget":                      status.Budget,
			"approved_choices":            choices,
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(doc); err != nil {
			usererror.Error("json encode failed: %v", err)
			return 1
		}
		return 0
	}
	fmt.Printf("activation pilot (%s): %s\n", command, activationEnabledLabel(status))
	fmt.Printf("  config:                 %s\n", configPath)
	fmt.Printf("  config matches armed:   %t\n", configMatches)
	fmt.Printf("  policy source/valid:    %s / %t\n", status.PolicySource, status.PolicyValid)
	fmt.Printf("  expiry:                 %s\n", activationExpiryLabel(status))
	if status.UnlimitedLaunches {
		fmt.Printf("  limits:                 max_inflight=%d min_interval_seconds=%d max_queue=%d max_total_launches=unlimited\n",
			status.MaxInflight, status.MinIntervalSeconds, status.MaxQueue)
		fmt.Printf("  budget:                 unlimited requests=%d launches=%d\n",
			status.Budget.RequestsAdmitted, status.Budget.LaunchesPerformed)
	} else {
		fmt.Printf("  limits:                 max_inflight=%d min_interval_seconds=%d max_queue=%d max_total_launches=%d\n",
			status.MaxInflight, status.MinIntervalSeconds, status.MaxQueue, status.MaxTotalLaunches)
		fmt.Printf("  budget:                 used=%d/%d requests=%d launches=%d remaining=%d exhausted=%t\n",
			status.Budget.Used, status.Budget.MaxTotalLaunches, status.Budget.RequestsAdmitted,
			status.Budget.LaunchesPerformed, status.Budget.Remaining, status.Budget.Exhausted)
	}
	if len(choices) > 0 {
		fmt.Println("  approved choices:")
		for target, t := range choices {
			fmt.Printf("    %s default=%s#%s\n", target, t.Default.Model, t.Default.Variant)
			for _, ch := range t.ApprovedChoices {
				fmt.Printf("      - %s#%s\n", ch.Model, ch.Variant)
			}
		}
	}
	return 0
}

func activationEnabledLabel(status activationlaunch.PilotStatus) string {
	if status.Expired {
		if status.Enabled {
			return "ENABLED (EXPIRED)"
		}
		return "DISABLED (EXPIRED)"
	}
	return enabledLabel(status.Enabled)
}

func activationExpiryLabel(status activationlaunch.PilotStatus) string {
	if status.ExpiresAt <= 0 {
		return "none (legacy policy)"
	}
	at := time.Unix(status.ExpiresAt, 0).UTC().Format(time.RFC3339)
	if status.Expired {
		return fmt.Sprintf("EXPIRED at %s (0s remaining)", at)
	}
	remaining := time.Duration(status.TimeRemainingSeconds) * time.Second
	return fmt.Sprintf("active until %s (%s remaining)", at, remaining.String())
}

func enabledLabel(enabled bool) string {
	if enabled {
		return "ENABLED"
	}
	return "DISABLED (safe default)"
}

func printActivationHelp() int {
	fmt.Println(`mpm activation — local operator-only bounded pilot arming

The scheduler-owned activation handler is disabled by default. The operator
edits ONE strict local launch config (activation-launch.json, mode 0600),
containing the approved workspace/agent/timeout per target and explicit
approved model+native-variant choices with exactly one default per target,
then arms the bounded pilot once. Omega can then submit exact-message
activation requests and read status remotely through the trusted gateway;
there is no remote enable/disable/config/budget-reset operation.

  arm        validate the config and atomically enable the armed pilot
               --config <path>           launch config path (default
                                         $MPM_ACTIVATION_LAUNCH_CONFIG or
                                         <MPM data root>/activation-launch.json)
               --max-launches <N>        explicit bounded lifetime budget
                                         (1..1000); required for legacy
                                         policies and bounded windows unless
                                         re-arming preserves the armed mode
               [--expires-in <duration>] finite authority window from now,
                                         e.g. 12h or 24h (positive, whole
                                         seconds; stored as durable absolute
                                         UTC expiry). Omit on re-arm to
                                         preserve the existing expiry (never
                                         extends it); supply to extend/re-arm
                                         after expiry
               [--unlimited-launches]    explicit opt-in to NO cumulative
                                         launch-count ceiling within a finite
                                         expiry window; requires --expires-in
                                         (or a preserved active expiry) and
                                         cannot combine with --max-launches
               [--max-inflight <N>]      default 1 (1..32); preserved on
                                         re-arm when omitted
               [--min-interval-seconds <N>] default 60 (0..86400); preserved
                                         on re-arm when omitted
               [--max-queue <N>]         default 50 (1..1000); preserved on
                                         re-arm when omitted
               [--json]
  status     read-only status of limits, expiry/time remaining, budget,
             approved choices/defaults
               [--config <path>] [--json]
  disarm     safe local kill switch: set activation.enabled=0 (no new claims;
             does not kill an already-running session, reset budgets, or
             mutate the activation ledger/occupancy); [--json]

Existing finite-budget policies without --expires-in keep legacy semantics
(no expiry, finite --max-launches required). A time-bound window with
--unlimited-launches is bounded by durable absolute UTC expiry only, not a
cumulative launch count. Expiry is enforced at request admission and at
scheduler dispatch/pre-spawn; already-running sessions may finish. Queued
requests left at expiry become unavailable (reason expired) and are not
silently replayed on a later re-arm. Status and correspondence remain
available after expiry. The operator alone extends or revokes authority by
re-arming or disarming locally.
  monitor    read-only live view of active and recently completed scheduler
             sessions plus recent agent-report metadata; uses Linux inotify
             plus bounded deadline timers for event/watchdog detection, never
             mutates ledger/correspondence state. On an interactive TTY without
             --notify it is a single bounded live dashboard (h = historical
             excerpts on demand, q = quit); pipes/JSON append concise real
             transitions only instead of replaying full historical snapshots.
             With --notify it remains the read-only background observer on a TTY.
               [--background] non-interactive single-instance read-only service
                            observer for the systemd user unit started with the
                            gateway (never enters the TTY dashboard; refuses
                            duplicate instances; combines with --notify for
                            automatic desktop notifications when the session
                            bus notification service is available (re-checked
                            on new events; graceful bounded headless fallback))
               [--notify]   single-instance read-only background observer:
                            desktop notifications via notify-send on launch,
                            completion, failure and incoming agent reports
                            (deduplicated across reopen); independent of the
                            dashboard; refuses a duplicate observer
               [--once]     print one bounded snapshot and exit
               [--history]  explicit on-demand bounded historical output
                            excerpts (also toggled with h in the dashboard)
               [--json|-j]  emit structured JSON (one object per update;
                            --history adds an additive history object)
               [--long-run <d>]    per-attempt long-run warning threshold
                                   (default 1h; elapsed runtime while active)
               [--inactivity <d>]  no-observable-session-activity warning
                                   threshold (default 15m; telemetry
                                   unavailable is reported separately and
                                   never called inactivity or a hang)
               [--reply-grace <d>] grace after a successful commissioned run
                                   before flagging no exact matching reply
                                   (default 5m; exact commission, project,
                                   sender/recipient; coalesced requests
                                   matched individually; receipt alone does
                                   not verify the work)
             Watchdog alerts are structured metadata only, deduplicated once
             per attempt/condition, silent for historical state at startup,
             and never infer a timeout: terminal_class=failed is a generic
             failure, stale is ambiguous, and confirmed_timeout requires
             explicit producer evidence (not recorded today; producer changes
             are scoped separately).
             A terminal native session outcome is explicitly distinguished
             from verified commissioned-work completion (never asserted).
             Passive output/telemetry resolves the OpenCode CLI without PATH:
             MPM_OPENCODE_BIN=<explicit-path> wins when set (must be a regular
             executable; operator-asserted trust), otherwise
             $HOME/.opencode/bin/opencode is used when it is a regular
             executable (location-trusted). Resolution never executes or
             probes contents, so it does not prove the file is the CLI. A bare
             PATH "opencode" is never resolved (it may be the desktop
             launcher). Missing/invalid runtime reports output/telemetry
             unavailable (inspect --once --json); the scheduler occupancy
             inspector uses the same resolution and fails closed as
             occupancy_unknown.

The armed policy snapshot contains only target names and approved
model/variant pairs/defaults in system_config; workspace paths, prompts and
binaries never enter remote status/audit. Re-run arm after editing the launch
config; the scheduler fails closed if the live config differs from the armed
snapshot. Models without configurable thinking are represented by their
explicit approved default pair only; unsupported/conflicting pairs fail
closed. Native variant "default" omits #variant in argv; other approved
variants pass provider/model#variant and are verified by exact runtime
session readback.`)
	return 0
}
