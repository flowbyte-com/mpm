// Command mpm-gateway is a small standalone MCP gateway in front of a
// sandboxed mpm-mcp backend and an isolated pilot workspace.
//
// Usage:
//
//	mpm-gateway --help
//	mpm-gateway version [--config PATH]
//	mpm-gateway doctor [--config PATH]
//	mpm-gateway tools [--config PATH]
//	mpm-gateway serve --config PATH [--transport stdio|http]
package main

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/flowbyte-com/mpm-gateway/internal/audit"
	"github.com/flowbyte-com/mpm-gateway/internal/backend"
	"github.com/flowbyte-com/mpm-gateway/internal/config"
	"github.com/flowbyte-com/mpm-gateway/internal/gateway"
	"github.com/flowbyte-com/mpm-gateway/internal/managed"
	"github.com/flowbyte-com/mpm-gateway/internal/policy"
	"github.com/flowbyte-com/mpm-gateway/internal/remotebash"
	"github.com/flowbyte-com/mpm-gateway/internal/version"
)

// defaultConfig is the stable per-user configuration path. An explicit
// --config PATH remains available and is used by the original workflow.
var defaultConfig = managed.DefaultConfigPath()

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "--help", "-h", "help":
		usage()
	case "version", "--version", "-V":
		cmdVersion(flagSet("version"))
	case "doctor":
		cmdManagedDoctor(flagSet("doctor"))
	case "tools":
		cmdTools(flagSet("tools"))
	case "serve":
		cmdServe(flagSet("serve"))
	case "setup":
		cmdSetup(flagSet("setup"))
	case "config":
		cmdConfig(flagSet("config"))
	case "start":
		cmdStart(flagSet("start"))
	case "stop":
		cmdStop(flagSet("stop"))
	case "restart":
		cmdRestart(flagSet("restart"))
	case "status":
		cmdStatus(flagSet("status"))
	case "logs":
		cmdLogs(flagSet("logs"))
	case "remote-bash":
		os.Exit(cmdRemoteBash(os.Args[2:]))
	case "_remote-bash-helper":
		os.Exit(cmdRemoteBashHelper(os.Args[2:]))
	case "_remote-bash-worker":
		os.Exit(remotebash.RunHostWorker(os.Args[2:]))
	case "_wait-helper":
		cmdWaitHelper(os.Args[2:])
	case "_frameguard":
		cmdFrameGuard(os.Args[2:])
	case "_tunnel-run":
		cmdTunnelRun(flagSet("_tunnel-run"))
	case "_tunnel-mcp":
		cmdTunnelMCP(os.Args[2:])
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", os.Args[1])
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, `mpm-gateway %s — isolated MCP gateway for a pilot MPM workspace.

Commands (all use the per-user default config unless --config PATH is given):
  setup                     guided setup; discovers approved installed
                            components and writes a 0600 configuration.
                            --tunnel-id, --credential-ref, --mode,
                            --adopt-from PATH and --adopt-release are optional.
                            --adopt-release explicitly adopts the running
                            release layout for an existing valid config.
                            Never starts gateway.
  config                    sanitised configuration view [--json]
  doctor                    verify identity, mode, boundary and invariants
  tools                     show the effective read allowlist
  start|stop|restart        manage the operator-installed user service
  status                    sanitised service/health view [--json]
  logs                      bounded, redacted journal tail [--limit N]
  remote-bash on|off|mode|status|history|provision|refresh
                            local root-operator-only control for restricted
                            remote Bash (separate from local mpm bash);
                            default off and sandbox mode; volatile state and
                            mode under worker_helper/state and durable redacted
                            history under history_dir (default
                            /var/lib/mpm-remote-bash-helper).
                            provision|refresh explicitly (as root/sudo, never
                            auto-elevated) installs/refreshes the verified
                            release helper binary, preserves existing root
                            policy, renders the root systemd unit and enables
                            the helper service
  version                   build + backend identity
  serve --config PATH       sealed-token stdio worker (explicit config only)

Default config: %s
OpenAI Secure MCP Tunnel is the only supported transport. Native HTTP and
direct unconfined serving are refused. Live institutional mode is never
activated by setup, install, update or synthetic testing.
`, version.Version, defaultConfig)
}

func flagSet(cmd string) *flag.FlagSet {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.String("config", defaultConfig, "path to gateway config JSON")
	if cmd == "serve" {
		fs.String("transport", "stdio", "transport to serve: stdio (only supported transport)")
	}
	if cmd == "config" || cmd == "status" || cmd == "doctor" || cmd == "version" ||
		cmd == "start" || cmd == "stop" || cmd == "restart" {
		fs.Bool("json", false, "emit JSON")
	}
	if cmd == "logs" {
		fs.Int("limit", 100, "bounded number of journal lines")
		fs.Bool("follow", false, "follow journal (explicit operator termination)")
	}
	if cmd == "setup" {
		fs.String("mode", config.ModeAuthorisedLive, "synthetic_pilot or authorised_live")
		fs.String("pilot-root", "", "authoritative workspace root (synthetic mode)")
		fs.String("tunnel-id", "", "OpenAI tunnel identifier (prompted if omitted in live mode)")
		fs.String("credential-ref", "", "file: or env: reference; env var or private prompt if omitted")
		fs.String("allowed-recipients", "", "comma-separated registered correspondence recipients (none until set)")
		fs.String("adopt-from", "", "adopt an existing valid config without changing its values")
		fs.Bool("adopt-release", false, "explicitly adopt the running release layout for an existing valid config")
		// Explicit-path overrides retain the original workflow. Approved
		// identities are still checked against compiled pins.
		fs.String("backend", "", "pinned mpm-mcp executable (override discovery)")
		fs.String("backend-sha256", "", "pinned mpm-mcp digest (must equal approved pin)")
		fs.String("db-path", "", "authoritative database path (override)")
		fs.String("session-id", "", "backend session identity")
		fs.Bool("expose-all-tools", true, "required backend tool-exposure invariant")
		fs.String("tunnel-client", "", "official tunnel-client executable (override)")
		fs.String("tunnel-client-sha256", "", "pinned tunnel-client digest (must equal approved pin)")
		fs.String("manifest", "", "launcher manifest path (override)")
		fs.String("launcher", "", "trusted launch-sandbox.py path (override)")
		fs.String("unit", "mpm-gateway.service", "systemd user unit name")
		fs.String("runtime-dir", "", "private runtime directory (override)")
		fs.String("log-path", "", "bounded operational log path (override)")
		fs.String("audit-path", "", "metadata-only audit path (override)")
		fs.String("audit-root", "", "live-mode separate audit root (override)")
	}
	if err := fs.Parse(os.Args[2:]); err != nil {
		os.Exit(2)
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "%s: unexpected positional argument(s): %s\n", cmd, strings.Join(fs.Args(), " "))
		os.Exit(2)
	}
	return fs
}

// rejectConflictingAdoptReleaseFlags keeps the direct gateway CLI aligned with
// the MPM delegation layer: repeated --adopt-release flags with different
// boolean values are conflicting and refused before any setup mutation.
func rejectConflictingAdoptReleaseFlags(args []string) error {
	seen := false
	value := false
	for _, a := range args {
		if a == "--" {
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			continue
		}
		raw := strings.TrimPrefix(a, "-")
		raw = strings.TrimPrefix(raw, "-")
		name, val := raw, ""
		hasEq := false
		if j := strings.IndexByte(raw, '='); j >= 0 {
			name, val, hasEq = raw[:j], raw[j+1:], true
		}
		if name != "adopt-release" {
			continue
		}
		parsed := true
		if hasEq {
			b, err := strconv.ParseBool(val)
			if err != nil {
				return fmt.Errorf("invalid boolean value %q for --adopt-release", val)
			}
			parsed = b
		}
		if seen && parsed != value {
			return fmt.Errorf("conflicting duplicate flag --adopt-release values %v and %v", value, parsed)
		}
		seen = true
		value = parsed
	}
	return nil
}

func loadConfig(fs *flag.FlagSet) *config.Config {
	path := fs.Lookup("config").Value.String()
	cfg, err := config.Load(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "config error: %v\n", err)
		os.Exit(1)
	}
	return cfg
}

func cmdVersion(fs *flag.FlagSet) {
	if lookupBool(fs, "json") {
		out := map[string]interface{}{
			"version":                      version.Version,
			"commit":                       version.Commit,
			"short_commit":                 version.ShortCommit,
			"dirty":                        version.Dirty,
			"build_type":                   version.BuildType,
			"built_at":                     version.BuiltAt,
			"build_class":                  version.BuildClass,
			"pinned_backend_version":       version.BackendPinnedVersion,
			"pinned_backend_sha256":        version.BackendPinnedSHA256,
			"pinned_tunnel_client_version": version.TunnelClientPinnedVersion,
			"pinned_tunnel_client_sha256":  version.TunnelClientPinnedSHA256,
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)
		return
	}
	fmt.Printf("mpm-gateway %s (commit %s, built %s)\n", version.Version, version.Commit, version.BuiltAt)
	fmt.Printf("build_class: %s\n", version.BuildClass)
	fmt.Printf("pinned backend mpm-mcp %s sha256:%s\n", version.BackendPinnedVersion, version.BackendPinnedSHA256)
	path := fs.Lookup("config").Value.String()
	cfg, err := config.Load(path)
	if err != nil {
		fmt.Printf("config %s: not loaded (%v)\n", path, err)
		return
	}
	sum, err := backend.Digest(cfg.Backend.Binary)
	if err != nil {
		fmt.Printf("backend binary %s: unreadable (%v)\n", cfg.Backend.Binary, err)
		return
	}
	match := sum == cfg.Backend.SHA256 && sum == version.BackendPinnedSHA256
	fmt.Printf("backend binary %s\n  live sha256: %s\n  pinned:      %s\n  match: %v\n", cfg.Backend.Binary, sum, cfg.Backend.SHA256, match)
}

func cmdTools(fs *flag.FlagSet) {
	_ = loadConfig(fs) // fail fast on an unreadable config; the list itself is static
	fmt.Printf("gateway allowlist (%d operations):\n", len(policy.Ops))
	for _, o := range policy.Ops {
		action := o.BackendAction
		if action == "" {
			action = "(flat params)"
		}
		fmt.Printf("  %-24s %s  → %s/%s\n", o.Name, o.Description, o.BackendTool, action)
	}
	fmt.Println("everything else is refused (default-deny, enforced on list and call).")
}

// verifyLauncherBoundary refuses direct serving. Proof material from the
// environment is checked only in combination with kernel-observed confinement
// and launcher ancestry; no caller-supplied namespace identifier is trusted.
// Remaining assumption: the local operator and the trusted launcher binary are
// inside the trust boundary. No resistance to a hostile privileged host
// administrator is claimed.
// verifyLauncherBoundary refuses direct serving. Instead of trusting
// caller-supplied namespace claims or ancestor PIDs (invisible inside the
// launcher's new PID/user namespaces), it verifies kernel-observable mounts
// that only the trusted launcher's single outer bwrap boundary creates, plus
// no-new-privileges and sealed executable identity. Remaining assumption: the
// local operator and trusted launcher binary are inside the trust boundary;
// no resistance to a hostile privileged host administrator is claimed.
func verifyLauncherBoundary(cfg *config.Config) error {
	const proofPath = "/gateway-boundary-proof"
	if os.Getenv("MPM_GATEWAY_BOUNDARY_PROOF") != proofPath {
		return fmt.Errorf("boundary proof must be launcher-supplied at %s", proofPath)
	}
	raw, err := os.ReadFile(proofPath)
	if err != nil {
		return fmt.Errorf("boundary proof unreadable: %w", err)
	}
	var proof struct {
		Token string `json:"token"`
	}
	if json.Unmarshal(raw, &proof) != nil || subtle.ConstantTimeCompare([]byte(proof.Token), []byte(os.Getenv("MPM_GATEWAY_WORKER_TOKEN"))) != 1 {
		return fmt.Errorf("worker token mismatch")
	}
	status, err := os.ReadFile("/proc/self/status")
	if err != nil || !strings.Contains(string(status), "NoNewPrivs:\t1") {
		return fmt.Errorf("required no-new-privileges confinement property missing")
	}
	for _, line := range strings.Split(string(status), "\n") {
		if strings.HasPrefix(line, "CapEff:") {
			value := strings.TrimSpace(strings.TrimPrefix(line, "CapEff:"))
			if strings.Trim(value, "0") != "" {
				return fmt.Errorf("confined worker must have no effective capabilities")
			}
		}
	}
	mountinfo, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return fmt.Errorf("cannot inspect confinement mounts: %w", err)
	}
	newRoot, proofRO, configRO := false, false, false
	for _, line := range strings.Split(string(mountinfo), "\n") {
		f := strings.Fields(line)
		if len(f) < 8 {
			continue
		}
		if f[4] == "/" && strings.Contains(line, "/newroot / ") && strings.Contains(line, " - tmpfs ") {
			newRoot = true
		}
		if f[4] == proofPath && strings.Contains(f[5], "ro") {
			proofRO = true
		}
		if f[4] == "/gateway-config.json" && strings.Contains(f[5], "ro") {
			configRO = true
		}
	}
	if !newRoot || !proofRO || !configRO {
		return fmt.Errorf("launcher boundary mounts not established")
	}
	st, err := os.Lstat("/backend")
	if err != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("launcher-supplied sealed backend missing")
	}
	sum, err := backend.Digest("/backend")
	if err != nil || sum != cfg.Backend.SHA256 {
		return fmt.Errorf("sealed backend identity mismatch")
	}
	return nil
}

// cmdFrameGuard is the smallest transport adaptation: it relays a backend
// stdio stream with a hard per-frame bound before MCP JSON decoding.
// Internal worker mode; not part of the documented operator CLI.
func cmdFrameGuard(args []string) {
	if len(args) < 3 || args[0] != "--max" || args[2] != "--" {
		fmt.Fprintln(os.Stderr, "frameguard: usage: _frameguard --max N -- <backend> [args...]")
		os.Exit(2)
	}
	max := 0
	if _, err := fmt.Sscanf(args[1], "%d", &max); err != nil || max <= 0 {
		fmt.Fprintln(os.Stderr, "frameguard: invalid max")
		os.Exit(2)
	}
	cmd := exec.Command(args[3], args[4:]...)
	cmd.Env = os.Environ()
	cmd.Stdin = os.Stdin
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		fmt.Fprintf(os.Stderr, "frameguard: stdout pipe: %v\n", err)
		os.Exit(1)
	}
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "frameguard: start: %v\n", err)
		os.Exit(1)
	}
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 4096), max)
	for sc.Scan() {
		fmt.Fprintln(os.Stdout, sc.Text())
	}
	if err := sc.Err(); err != nil {
		fmt.Fprintf(os.Stderr, "frameguard: bounded read failed: %v\n", err)
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		os.Exit(1)
	}
	if err := cmd.Wait(); err != nil {
		fmt.Fprintf(os.Stderr, "frameguard: backend exit: %v\n", err)
		os.Exit(1)
	}
}

func cmdServe(fs *flag.FlagSet) {
	explicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "config" {
			explicit = true
		}
	})
	if !explicit {
		fmt.Fprintln(os.Stderr, "serve requires explicit --config (no silent defaults for the workspace)")
		os.Exit(1)
	}
	cfg := loadConfig(fs)
	// R3/RCN-003B1-O B-08: serve is a worker mode reachable only through the
	// trusted launcher's single outer boundary. Caller-supplied proof files,
	// tokens and namespace claims are not authority. Confinement is derived
	// from kernel-observable state and launcher process ancestry.
	if os.Getenv("MPM_GATEWAY_WORKER_TOKEN") == "" {
		fmt.Fprintln(os.Stderr, "serve refused: worker mode requires trusted launcher token")
		os.Exit(1)
	}
	if err := verifyLauncherBoundary(cfg); err != nil {
		fmt.Fprintf(os.Stderr, "serve refused: %v\n", err)
		os.Exit(1)
	}
	if os.Getenv("MPM_GATEWAY_BACKEND") == "" {
		fmt.Fprintln(os.Stderr, "serve refused: launcher-supplied sealed backend required")
		os.Exit(1)
	}
	if cfg.Transports.HTTP.Enabled {
		fmt.Fprintln(os.Stderr, "serve refused: HTTP transport deferred to RCN-003")
		os.Exit(1)
	}
	log, err := audit.Open(cfg.Audit.Path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "audit: %v\n", err)
		os.Exit(1)
	}
	defer log.Close()

	be, err := backend.New(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "backend: %v\n", err)
		os.Exit(1)
	}
	defer be.Close()

	bearer := ""
	if cfg.Transports.HTTP.Enabled {
		bearer = os.Getenv(cfg.Transports.HTTP.BearerTokenEnv)
		if bearer == "" {
			fmt.Fprintf(os.Stderr, "http enabled but env %s is empty — refusing unauthenticated HTTP\n", cfg.Transports.HTTP.BearerTokenEnv)
			os.Exit(1)
		}
	}
	gw := gateway.New(cfg, be, log, bearer)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	transport := fs.Lookup("transport").Value.String()
	switch transport {
	case "stdio":
		if !cfg.Transports.Stdio.Enabled {
			fmt.Fprintln(os.Stderr, "stdio transport is not enabled in config")
			os.Exit(1)
		}
		fmt.Fprintln(os.Stderr, "mpm-gateway serving stdio (pilot workspace only)")
		if err := gw.ServeStdio(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "stdio: %v\n", err)
			os.Exit(1)
		}
	case "http":
		if !cfg.Transports.HTTP.Enabled {
			fmt.Fprintln(os.Stderr, "http transport is not enabled in config")
			os.Exit(1)
		}
		srv := &http.Server{Addr: cfg.Transports.HTTP.Listen, Handler: gw.HTTPHandler()}
		go func() {
			<-ctx.Done()
			shut, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = srv.Shutdown(shut)
		}()
		fmt.Fprintf(os.Stderr, "mpm-gateway serving http on %s/mcp (loopback, bearer auth)\n", cfg.Transports.HTTP.Listen)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			fmt.Fprintf(os.Stderr, "http: %v\n", err)
			os.Exit(1)
		}
	default:
		fmt.Fprintf(os.Stderr, "unknown transport %q (stdio|http)\n", transport)
		os.Exit(1)
	}
}

func cmdSetup(fs *flag.FlagSet) {
	if err := rejectConflictingAdoptReleaseFlags(os.Args[2:]); err != nil {
		fmt.Fprintf(os.Stderr, "setup: %v\n", err)
		os.Exit(2)
	}
	val := func(name string) string {
		f := fs.Lookup(name)
		if f == nil {
			return ""
		}
		return f.Value.String()
	}
	// An explicitly provided --config overrides the per-user default; leaving
	// it unset selects the stable default and remains safe on retry.
	cfgArg := val("config")
	if cfgArg == defaultConfig {
		cfgArg = ""
	}
	res, err := managed.GuidedSetup(managed.GuidedOptions{
		ConfigPath: cfgArg, Mode: val("mode"), TunnelID: val("tunnel-id"),
		CredentialRef: val("credential-ref"), PilotRoot: val("pilot-root"),
		AllowedRecipients: splitRecipients(val("allowed-recipients")),
		DBPath:            val("db-path"), ExposeAllTools: lookupBool(fs, "expose-all-tools"),
		SessionID: val("session-id"), UnitName: val("unit"), AdoptFrom: val("adopt-from"),
		AdoptRelease:    lookupBool(fs, "adopt-release"),
		OverrideBackend: val("backend"), OverrideBackendSHA: val("backend-sha256"),
		OverrideTunnelClient: val("tunnel-client"), OverrideTunnelClientSHA: val("tunnel-client-sha256"),
		OverrideLauncher: val("launcher"), OverrideManifest: val("manifest"),
		OverrideRuntimeDir: val("runtime-dir"), OverrideLogPath: val("log-path"),
		OverrideAuditPath: val("audit-path"), OverrideAuditRoot: val("audit-root"),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "setup: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("setup: %s %s (0600, %s); %s\n",
		res.Action, res.ConfigPath, res.Mode, res.Detail)
}

func cmdConfig(fs *flag.FlagSet) {
	cfg := loadConfig(fs)
	b := lookupBool(fs, "json")
	v := managed.View(cfg)
	if b {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(v)
		return
	}
	raw, _ := json.MarshalIndent(v, "", "  ")
	fmt.Println(string(raw))
}

func printChecks(checks []managed.Check, asJSON bool) {
	fail, warn := false, false
	for _, c := range checks {
		if c.Status == "FAIL" {
			fail = true
		}
		if c.Status == "WARN" {
			warn = true
		}
	}
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		result := "ok"
		if fail {
			result = "fail"
		} else if warn {
			result = "warn"
		}
		_ = enc.Encode(map[string]interface{}{"result": result, "checks": checks})
	} else {
		for _, c := range checks {
			fmt.Printf("CHECK %-24s %s %s\n", c.Name, c.Status, c.Detail)
		}
		if fail {
			fmt.Println("RESULT fail")
		} else if warn {
			fmt.Println("RESULT warn")
		} else {
			fmt.Println("RESULT ok")
		}
	}
	if fail {
		os.Exit(1)
	}
	if warn {
		os.Exit(2)
	}
}

func cmdManagedDoctor(fs *flag.FlagSet) {
	cfg := loadConfig(fs)
	printChecks(managed.Doctor(cfg), lookupBool(fs, "json"))
}

func printGatewayActionResult(cmd string, cfg *config.Config, action, detail string, asJSON bool) {
	if !asJSON {
		fmt.Printf("%s: %s\n", cmd, detail)
		return
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(map[string]interface{}{
		"success": true, "command": cmd, "action": action,
		"unit": cfg.Managed.UnitName, "detail": detail,
		"activation_monitor": managed.InspectActivationMonitor(cfg),
	})
}

func cmdStart(fs *flag.FlagSet) {
	cfg := loadConfig(fs)
	if err := managed.Start(cfg); err != nil {
		fmt.Fprintf(os.Stderr, "start: %v\n", err)
		os.Exit(1)
	}
	printGatewayActionResult("start", cfg, "started", "service active and end-to-end retrieval smoke passed", lookupBool(fs, "json"))
}

func cmdStop(fs *flag.FlagSet) {
	cfg := loadConfig(fs)
	if err := managed.Stop(cfg); err != nil {
		fmt.Fprintf(os.Stderr, "stop: %v\n", err)
		os.Exit(1)
	}
	printGatewayActionResult("stop", cfg, "stopped", "service stopped; runtime files removed", lookupBool(fs, "json"))
}

func cmdRestart(fs *flag.FlagSet) {
	cfg := loadConfig(fs)
	if err := managed.Restart(cfg); err != nil {
		fmt.Fprintf(os.Stderr, "restart: %v\n", err)
		os.Exit(1)
	}
	printGatewayActionResult("restart", cfg, "restarted", "service active and end-to-end retrieval smoke passed", lookupBool(fs, "json"))
}

func cmdStatus(fs *flag.FlagSet) {
	st, err := managed.Status(loadConfig(fs))
	if err != nil {
		fmt.Fprintf(os.Stderr, "status: %v\n", err)
		os.Exit(1)
	}
	b := lookupBool(fs, "json")
	if b {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(st)
		return
	}
	raw, _ := json.MarshalIndent(st, "", "  ")
	fmt.Println(string(raw))
}

func cmdLogs(fs *flag.FlagSet) {
	limit := lookupInt(fs, "limit")
	follow := lookupBool(fs, "follow")
	if err := managed.Logs(loadConfig(fs), limit, follow); err != nil {
		fmt.Fprintf(os.Stderr, "logs: %v\n", err)
		os.Exit(1)
	}
}

func cmdWaitHelper(args []string) {
	fs := flag.NewFlagSet("_wait-helper", flag.ContinueOnError)
	cfgPath := fs.String("config", defaultConfig, "path to gateway config JSON")
	timeoutRaw := fs.String("timeout", "30s", "bounded wait duration")
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}
	if fs.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "_wait-helper: unexpected arguments")
		os.Exit(2)
	}
	timeout, err := time.ParseDuration(*timeoutRaw)
	if err != nil || timeout <= 0 || timeout > 5*time.Minute {
		fmt.Fprintln(os.Stderr, "_wait-helper: --timeout must be a positive duration up to 5m")
		os.Exit(2)
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "_wait-helper: config error: %v\n", err)
		os.Exit(1)
	}
	if err := managed.WaitForRemoteBashHelper(cfg, timeout); err != nil {
		fmt.Fprintf(os.Stderr, "_wait-helper: %v\n", err)
		os.Exit(1)
	}
	if cfg.RemoteBash != nil {
		// The cross-boundary wait also fails closed when the installed helper
		// lifecycle is missing/stale/mismatched after a release update, so a
		// reboot cannot silently start the gateway against an old helper.
		st := managed.InspectRemoteBashHelper(cfg)
		if !st.Ready {
			fmt.Fprintln(os.Stderr, "_wait-helper: remote-bash helper lifecycle not ready:")
			for _, issue := range st.Issues {
				fmt.Fprintf(os.Stderr, "  issue: %s\n", issue)
			}
			for _, hint := range st.Actionable {
				fmt.Fprintf(os.Stderr, "  fix:   %s\n", hint)
			}
			os.Exit(1)
		}
	}
}

func cmdTunnelRun(fs *flag.FlagSet) {
	if err := managed.RunTunnel(loadConfig(fs)); err != nil {
		fmt.Fprintf(os.Stderr, "tunnel: %v\n", err)
		os.Exit(1)
	}
}

func cmdTunnelMCP(args []string) {
	fs := flag.NewFlagSet("_tunnel-mcp", flag.ContinueOnError)
	cfg := fs.String("config", "", "sandbox config path")
	man := fs.String("manifest", "", "launcher manifest path")
	launcher := fs.String("launcher", "", "trusted launcher path")
	if err := fs.Parse(args); err != nil || *cfg == "" || *man == "" {
		fmt.Fprintln(os.Stderr, "_tunnel-mcp: --config and --manifest are required")
		os.Exit(2)
	}
	if err := managed.TunnelMCP(*cfg, *man, *launcher); err != nil {
		fmt.Fprintf(os.Stderr, "_tunnel-mcp: %v\n", err)
		os.Exit(1)
	}
}

func splitRecipients(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func lookupBool(fs *flag.FlagSet, name string) bool {
	f := fs.Lookup(name)
	if f == nil {
		return false
	}
	b, _ := strconv.ParseBool(f.Value.String())
	return b
}

func lookupInt(fs *flag.FlagSet, name string) int {
	f := fs.Lookup(name)
	if f == nil {
		return 0
	}
	n, _ := strconv.Atoi(f.Value.String())
	return n
}

// cmdRemoteBash is the local operator-only control surface for restricted
// remote Bash. It is deliberately separate from the local `mpm bash on|off`
// switch: enabling local bash never enables remote bash. Remote callers have
// no enable/disable, policy, limit or identity operation.
// cmdRemoteBashHelper is the operator-provisioned privileged helper service.
// It is intentionally hidden from the public command list and must run as
// root from the same installed binary with the host gateway config.
func cmdRemoteBashHelper(args []string) int {
	cfgPath := ""
	allowedUID, allowedGID := -1, -1
	printUnit := false
	usage := "usage: mpm-gateway _remote-bash-helper --config PATH --allowed-uid UID --allowed-gid GID [--print-systemd-unit]"
	for i := 0; i < len(args); i++ {
		a := args[i]
		name, inline, hasInline := strings.Cut(a, "=")
		take := func() (string, bool) {
			if hasInline {
				return inline, true
			}
			if i+1 >= len(args) {
				return "", false
			}
			i++
			return args[i], true
		}
		switch name {
		case "--config":
			v, ok := take()
			if !ok {
				fmt.Fprintln(os.Stderr, "remote-bash-helper: --config requires a value")
				return 2
			}
			cfgPath = v
		case "--allowed-uid":
			v, ok := take()
			if !ok {
				fmt.Fprintln(os.Stderr, "remote-bash-helper: --allowed-uid requires a value")
				return 2
			}
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				fmt.Fprintln(os.Stderr, "remote-bash-helper: --allowed-uid must be a positive uid")
				return 2
			}
			allowedUID = n
		case "--allowed-gid":
			v, ok := take()
			if !ok {
				fmt.Fprintln(os.Stderr, "remote-bash-helper: --allowed-gid requires a value")
				return 2
			}
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				fmt.Fprintln(os.Stderr, "remote-bash-helper: --allowed-gid must be a positive gid")
				return 2
			}
			allowedGID = n
		case "--print-systemd-unit":
			printUnit = true
		case "-h", "--help", "help":
			fmt.Fprintln(os.Stderr, usage)
			return 0
		default:
			fmt.Fprintf(os.Stderr, "remote-bash-helper: unknown argument %q\n", a)
			return 2
		}
	}
	if cfgPath == "" || allowedUID <= 0 || allowedGID <= 0 {
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
	if printUnit {
		cfg, err := config.Load(cfgPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "remote-bash-helper: config error: %v\n", err)
			return 1
		}
		unit, err := managed.RemoteBashHelperUnitText(cfg, allowedUID, allowedGID)
		if err != nil {
			fmt.Fprintf(os.Stderr, "remote-bash-helper: %v\n", err)
			return 1
		}
		fmt.Print(unit)
		return 0
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := remotebash.RunHostHelper(ctx, remotebash.HostHelperOptions{
		ConfigPath: cfgPath, AllowedUID: allowedUID, AllowedGID: allowedGID,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "remote-bash-helper: %v\n", err)
		return 1
	}
	return 0
}

func resolveProvisionConfigPath(cfgPath string) string {
	if cfgPath != defaultConfig {
		return cfgPath
	}
	if _, err := os.Stat(cfgPath); err == nil {
		return cfgPath
	}
	// Under sudo, HOME usually points at the target account's home. If the
	// stable per-user config is not there, look for the invoking operator's
	// stable config using SUDO_USER so the simple provisioning command does
	// not select /root/.config by accident.
	sudoUser := strings.TrimSpace(os.Getenv("SUDO_USER"))
	if sudoUser == "" {
		return cfgPath
	}
	u, err := user.Lookup(sudoUser)
	if err != nil || u.HomeDir == "" {
		return cfgPath
	}
	candidate := filepath.Join(u.HomeDir, ".config", "mpm", "gateway", "gateway.json")
	if _, err := os.Stat(candidate); err == nil {
		return candidate
	}
	return cfgPath
}

func envPositiveID(name string) int {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

func validatePrivilegedEntrypoint() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	real, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return fmt.Errorf("resolve entrypoint %s: %w", exe, err)
	}
	info, err := os.Lstat(real)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("entrypoint %s is not a regular non-symlink file", real)
	}
	ownerAt := func(fi os.FileInfo) (int, bool) {
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			return 0, false
		}
		return int(st.Uid), true
	}
	uid, ok := ownerAt(info)
	if !ok || uid != 0 {
		return fmt.Errorf("entrypoint %s is owned by uid %d, not root", real, uid)
	}
	if perm := info.Mode().Perm(); perm&0o022 != 0 {
		return fmt.Errorf("entrypoint %s has unsafe writable mode %04o", real, perm)
	}
	for p := filepath.Dir(real); ; p = filepath.Dir(p) {
		di, err := os.Lstat(p)
		if err != nil {
			return fmt.Errorf("entrypoint parent %s unavailable: %w", p, err)
		}
		if di.Mode()&os.ModeSymlink != 0 || !di.IsDir() {
			return fmt.Errorf("entrypoint parent %s must be a real non-symlink directory", p)
		}
		duid, ok := ownerAt(di)
		if !ok || duid != 0 {
			return fmt.Errorf("entrypoint parent %s is owned by uid %d, not root", p, duid)
		}
		if perm := di.Mode().Perm(); perm&0o022 != 0 && di.Mode()&os.ModeSticky == 0 {
			return fmt.Errorf("entrypoint parent %s has unsafe writable mode %04o", p, perm)
		}
		if p == "/" || p == "." {
			break
		}
	}
	return nil
}

func cmdRemoteBash(args []string) int {
	cfgPath := defaultConfig
	jsonOut := false
	limit := remotebash.DefaultHistoryLimit
	allowedUID := 0
	allowedGID := 0
	verb := ""
	modeArg := ""
	usage := `Usage: sudo mpm-gateway remote-bash [--config PATH] <on|off|mode sandbox|home|status|history|provision|refresh> [--json|-j] [--limit N] [--allowed-uid UID --allowed-gid GID]

Local root-operator-only control for restricted remote Bash. Default is off
and mode sandbox. In helper-managed mode volatile authorization state lives
root-owned under <worker_helper>/state (0700/0600, e.g. under /run, default
off and sandbox after reboot or missing/invalid state) and durable redacted
history lives root-owned under history_dir (0700/0600, default
/var/lib/mpm-remote-bash-helper, newest 1000 attempts across restarts and
reboots). The privileged helper independently enforces enablement, mode,
protected pre-execution audit and trusted paths for every request. Remote
callers and socket peers cannot enable/disable/change mode, change policy,
permissions, limits or identity, and only root can read the history. The
policy (dedicated identity, approved workspaces and limits) is operator-owned
gateway configuration; this command only controls the local enablement/mode
state and reads the private redacted history.

mode sandbox|home selects the execution mode independent of on|off: sandbox
is the restricted dedicated-identity default; home runs under the validated
operator UID/GID with the operator home directory mounted read-write plus the
approved workspace, retaining no-network/no-privileged-IPC/no-elevation
isolation. WARNING: home mode grants the remote command read/write access to
all operator-user readable/writable home files, including configuration,
credentials, keys, shell history, gateway config, the MPM repository/database
and audit logs. Privileged remote-bash commands must be invoked from a
root-owned staged executable under sudo (never a user-writable release).

provision|refresh explicitly installs/refreshes the root-owned helper binary
from the verified running release, preserves an existing root policy copy
(creating it only when absent), renders the root systemd unit with the real
installed paths, and enables/restarts the helper service through systemd. It
must be invoked explicitly as root/sudo (no automatic privilege escalation).
The gateway service identity defaults to SUDO_UID/SUDO_GID for --allowed-uid/
--allowed-gid when those flags are omitted; pass them explicitly if absent.`
	for i := 0; i < len(args); i++ {
		a := args[i]
		name, inline, hasInline := strings.Cut(a, "=")
		take := func() (string, bool) {
			if hasInline {
				return inline, true
			}
			if i+1 >= len(args) {
				return "", false
			}
			i++
			return args[i], true
		}
		switch {
		case a == "-h" || a == "--help" || a == "help":
			fmt.Println(usage)
			return 0
		case a == "--json" || a == "-j":
			jsonOut = true
		case name == "--config":
			v, ok := take()
			if !ok {
				fmt.Fprintln(os.Stderr, "remote-bash: --config requires a value")
				return 2
			}
			cfgPath = v
		case name == "--allowed-uid":
			v, ok := take()
			if !ok {
				fmt.Fprintln(os.Stderr, "remote-bash: --allowed-uid requires a value")
				return 2
			}
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				fmt.Fprintln(os.Stderr, "remote-bash: --allowed-uid must be a positive uid")
				return 2
			}
			allowedUID = n
		case name == "--allowed-gid":
			v, ok := take()
			if !ok {
				fmt.Fprintln(os.Stderr, "remote-bash: --allowed-gid requires a value")
				return 2
			}
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				fmt.Fprintln(os.Stderr, "remote-bash: --allowed-gid must be a positive gid")
				return 2
			}
			allowedGID = n
		case name == "--limit":
			v, ok := take()
			if !ok {
				fmt.Fprintln(os.Stderr, "remote-bash: --limit requires a value")
				return 2
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > remotebash.MaxHistoryEntries {
				fmt.Fprintf(os.Stderr, "remote-bash: --limit must be between 1 and %d\n", remotebash.MaxHistoryEntries)
				return 2
			}
			limit = n
		case strings.HasPrefix(a, "-"):
			fmt.Fprintf(os.Stderr, "remote-bash: unknown option %q\n", a)
			return 2
		default:
			if verb == "" {
				verb = a
			} else if verb == "mode" && modeArg == "" && (a == "sandbox" || a == "home") {
				modeArg = a
			} else if verb == "mode" && modeArg == "" {
				fmt.Fprintf(os.Stderr, "remote-bash: mode must be sandbox or home (got %q)\n", a)
				return 2
			} else {
				fmt.Fprintf(os.Stderr, "remote-bash: unexpected argument %q\n", a)
				return 2
			}
		}
	}
	if verb == "" {
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
	if verb != "on" && verb != "off" && verb != "mode" && verb != "status" && verb != "history" && verb != "provision" && verb != "refresh" {
		fmt.Fprintf(os.Stderr, "remote-bash: unknown verb %q (available: on, off, mode, status, history, provision, refresh)\n", verb)
		return 2
	}
	if verb == "mode" && modeArg == "" {
		fmt.Fprintln(os.Stderr, "remote-bash: mode requires sandbox or home")
		return 2
	}
	if os.Geteuid() == 0 {
		if err := validatePrivilegedEntrypoint(); err != nil {
			fmt.Fprintf(os.Stderr, "remote-bash: privileged commands require a root-owned non-writable staged executable: %v; stage the verified release root-owned and invoke its staged entrypoint under sudo\n", err)
			return 1
		}
	}
	if verb == "provision" || verb == "refresh" {
		cfgPath = resolveProvisionConfigPath(cfgPath)
		if allowedUID == 0 {
			allowedUID = envPositiveID("SUDO_UID")
		}
		if allowedGID == 0 {
			allowedGID = envPositiveID("SUDO_GID")
		}
		if allowedUID <= 0 || allowedGID <= 0 {
			msg := "remote-bash provision requires positive --allowed-uid and --allowed-gid for the gateway service identity (or SUDO_UID/SUDO_GID when run via sudo)"
			if jsonOut {
				_ = json.NewEncoder(os.Stdout).Encode(map[string]interface{}{"success": false, "command": "provision", "error": msg})
			} else {
				fmt.Fprintln(os.Stderr, "remote-bash: "+msg)
			}
			return 2
		}
		res, err := managed.ProvisionRemoteBashHelper(managed.HelperProvisionOptions{
			ConfigPath: cfgPath, AllowedUID: allowedUID, AllowedGID: allowedGID,
		})
		if err != nil {
			if jsonOut {
				_ = json.NewEncoder(os.Stdout).Encode(map[string]interface{}{
					"success": false, "command": "provision", "error": err.Error(), "result": res,
				})
			} else {
				fmt.Fprintf(os.Stderr, "remote-bash %s: %v\n", verb, err)
			}
			return 1
		}
		if jsonOut {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			if err := enc.Encode(res); err != nil {
				fmt.Fprintf(os.Stderr, "remote-bash provision: json encode failed: %v\n", err)
				return 1
			}
			return 0
		}
		fmt.Println("MPM · Remote Bash · helper provisioned")
		fmt.Printf("  release      commit %s version %s\n", res.ReleaseCommit, res.ReleaseVersion)
		fmt.Printf("  binary       %s sha256=%s action=%s\n", res.HelperExecutable, res.ExecutableSHA256, res.BinaryAction)
		fmt.Printf("  root policy  %s action=%s preserved=%v\n", res.PolicyPath, res.PolicyAction, res.PolicyPreserved)
		fmt.Printf("  unit         %s action=%s enabled=%v service_restarted=%v socket_ready=%v\n",
			res.UnitPath, res.UnitAction, res.UnitEnabled, res.ServiceRestarted, res.SocketReady)
		for _, d := range res.Diagnostics {
			fmt.Printf("  diagnostic   %s\n", d)
		}
		return 0
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "remote-bash: config error: %v\n", err)
		return 1
	}
	mgr := remotebash.New(cfg.Backend.PilotRoot, cfg.RemoteBash)
	switch verb {
	case "on", "off":
		st, err := mgr.SetEnabled(verb == "on")
		if err != nil {
			fmt.Fprintf(os.Stderr, "remote-bash %s: %v\n", verb, err)
			return 1
		}
		status, _ := mgr.Status()
		if jsonOut {
			doc := map[string]interface{}{
				"success": true, "command": verb, "enabled": st.Enabled,
				"default_enabled": false, "local_operator_control_only": true,
				"remote_surface": true, "updated_at": st.UpdatedAt,
				"updated_at_rfc3339":       st.UpdatedAtRFC3339,
				"mode":                     status.Mode,
				"mode_valid":               status.ModeValid,
				"mode_updated_at":          status.ModeUpdatedAt,
				"mode_updated_at_rfc3339":  status.ModeUpdatedAtRFC3339,
				"effective":                status.Effective,
				"mode_blockers":            status.ModeBlockers,
				"prerequisites_valid":      status.PrerequisitesValid,
				"prerequisite_blockers":    status.PrerequisiteBlockers,
				"isolation_probe_verified": status.IsolationProbeVerified,
			}
			if status.HomeTarget != nil {
				doc["home_target"] = status.HomeTarget
			}
			if status.HomeExposureWarning != "" {
				doc["home_exposure_warning"] = status.HomeExposureWarning
			}
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			if err := enc.Encode(doc); err != nil {
				fmt.Fprintf(os.Stderr, "remote-bash %s: json encode failed: %v\n", verb, err)
				return 1
			}
			return 0
		}
		if verb == "on" {
			fmt.Println("remote bash enabled locally (operator-only; default off).")
		} else {
			fmt.Println("remote bash disabled locally; active commands are terminated.")
		}
		if len(status.PrerequisiteBlockers) > 0 {
			fmt.Println("prerequisites incomplete (execution will fail closed):")
			for _, b := range status.PrerequisiteBlockers {
				fmt.Printf("  - %s\n", b)
			}
		}
		return 0
	case "mode":
		ms, err := mgr.SetMode(modeArg)
		if err != nil {
			if jsonOut {
				_ = json.NewEncoder(os.Stdout).Encode(map[string]interface{}{"success": false, "command": "mode", "mode": modeArg, "error": err.Error()})
			} else {
				fmt.Fprintf(os.Stderr, "remote-bash mode: %v\n", err)
			}
			return 1
		}
		status, _ := mgr.Status()
		if jsonOut {
			doc := map[string]interface{}{
				"success": true, "command": "mode", "mode": ms.Mode, "mode_valid": true,
				"updated_at": ms.UpdatedAt, "updated_at_rfc3339": ms.UpdatedAtRFC3339,
				"enabled": status.Enabled, "effective": status.Effective,
				"prerequisites_valid":      status.PrerequisitesValid,
				"prerequisite_blockers":    status.PrerequisiteBlockers,
				"mode_blockers":            status.ModeBlockers,
				"isolation_probe_verified": status.IsolationProbeVerified,
			}
			if status.HomeTarget != nil {
				doc["home_target"] = status.HomeTarget
			}
			if status.HomeExposureWarning != "" {
				doc["home_exposure_warning"] = status.HomeExposureWarning
			}
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			if err := enc.Encode(doc); err != nil {
				fmt.Fprintf(os.Stderr, "remote-bash mode: json encode failed: %v\n", err)
				return 1
			}
			return 0
		}
		fmt.Printf("remote bash mode set to %s (local operator-only; effective %s).\n", ms.Mode, status.Effective)
		if ms.Mode == remotebash.ModeHome {
			fmt.Println("WARNING: " + remotebash.HomeExposureWarning)
		}
		if len(status.PrerequisiteBlockers) > 0 {
			fmt.Println("prerequisites incomplete (execution will fail closed):")
			for _, b := range status.PrerequisiteBlockers {
				fmt.Printf("  - %s\n", b)
			}
		}
		return 0
	case "status":
		helperLifecycle := managed.InspectRemoteBashHelper(cfg)
		st, err := mgr.Status()
		if err != nil {
			if jsonOut {
				doc := map[string]interface{}{
					"success": false, "command": "status",
					"state_valid": st.StateValid, "enabled": st.Enabled,
					"mode": st.Mode, "mode_valid": st.ModeValid, "effective": st.Effective,
					"mode_blockers":         st.ModeBlockers,
					"prerequisite_blockers": st.PrerequisiteBlockers,
					"error":                 err.Error(),
				}
				if st.ModeUpdatedAtRFC3339 != "" {
					doc["mode_updated_at"] = st.ModeUpdatedAt
					doc["mode_updated_at_rfc3339"] = st.ModeUpdatedAtRFC3339
				}
				if st.HomeTarget != nil {
					doc["home_target"] = st.HomeTarget
				}
				if st.HomeExposureWarning != "" {
					doc["home_exposure_warning"] = st.HomeExposureWarning
				}
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				_ = enc.Encode(doc)
			} else {
				fmt.Fprintf(os.Stderr, "remote-bash status: %v\n", err)
			}
			return 1
		}
		if jsonOut {
			doc := map[string]interface{}{
				"success": true, "command": "status",
				"enabled": st.Enabled, "default_enabled": st.DefaultEnabled,
				"local_operator_control_only": st.LocalOperatorControlOnly,
				"remote_surface":              st.RemoteSurface, "state_valid": st.StateValid,
				"configured": st.Configured, "approved_workspaces": st.ApprovedWorkspaces,
				"identity_name": st.IdentityName, "identity_uid": st.IdentityUID,
				"identity_gid":             st.IdentityGID,
				"worker_helper":            st.WorkerHelper,
				"history_dir":              st.HistoryDir,
				"prerequisites_valid":      st.PrerequisitesValid,
				"prerequisite_blockers":    st.PrerequisiteBlockers,
				"isolation_probe_verified": st.IsolationProbeVerified,
				"history_count":            st.HistoryCount, "history_limit": st.HistoryLimit,
				"history_redacted_count":   st.HistoryRedactedCount,
				"default_timeout_seconds":  st.DefaultTimeoutSeconds,
				"max_timeout_seconds":      st.MaxTimeoutSeconds,
				"default_max_output_bytes": st.DefaultMaxOutputBytes,
				"max_output_bytes_limit":   st.MaxOutputBytesLimit,
				"max_command_bytes":        st.MaxCommandBytes,
				"history_protection":       st.HistoryProtection,
				"isolation_policy":         st.IsolationPolicy,
				"mode":                     st.Mode,
				"mode_valid":               st.ModeValid,
				"mode_updated_at":          st.ModeUpdatedAt,
				"mode_updated_at_rfc3339":  st.ModeUpdatedAtRFC3339,
				"effective":                st.Effective,
				"mode_blockers":            st.ModeBlockers,
				"home_exposure_warning":    st.HomeExposureWarning,
				"helper_lifecycle":         helperLifecycle,
			}
			if st.HomeTarget != nil {
				doc["home_target"] = st.HomeTarget
			}
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			if err := enc.Encode(doc); err != nil {
				fmt.Fprintf(os.Stderr, "remote-bash status: json encode failed: %v\n", err)
				return 1
			}
			return 0
		}
		stateLine := "○ disabled (default off)"
		if st.Enabled {
			stateLine = "✓ enabled (local operator control)"
		}
		fmt.Println("MPM · Remote Bash")
		fmt.Printf("  state        %s\n", stateLine)
		fmt.Printf("  mode         %s (valid=%v effective=%s updated=%s)\n", st.Mode, st.ModeValid, st.Effective, st.ModeUpdatedAtRFC3339)
		if st.HomeTarget != nil {
			fmt.Printf("  home target  %s(%d:%d) path=%s valid=%v\n", st.HomeTarget.Name, st.HomeTarget.UID, st.HomeTarget.GID, st.HomeTarget.Path, st.HomeTarget.Valid)
		}
		if st.HomeExposureWarning != "" {
			fmt.Printf("  WARNING      %s\n", st.HomeExposureWarning)
		}
		for _, b := range st.ModeBlockers {
			fmt.Printf("  mode blocker %s\n", b)
		}
		fmt.Printf("  policy       configured=%v workspaces=%v identity=%s(%d:%d) helper=%s history_dir=%s\n",
			st.Configured, st.ApprovedWorkspaces, st.IdentityName, st.IdentityUID, st.IdentityGID, st.WorkerHelper, st.HistoryDir)
		fmt.Printf("  prerequisites valid=%v isolation_probe_verified=%v\n", st.PrerequisitesValid, st.IsolationProbeVerified)
		for _, b := range st.PrerequisiteBlockers {
			fmt.Printf("    blocker: %s\n", b)
		}
		fmt.Printf("  history      %d attempts stored · latest %d retained · %d redacted/truncated\n",
			st.HistoryCount, st.HistoryLimit, st.HistoryRedactedCount)
		fmt.Printf("  timeout      default %ds · max %ds\n", st.DefaultTimeoutSeconds, st.MaxTimeoutSeconds)
		fmt.Printf("  output       %d bytes (stdout+stderr combined; never retained)\n", st.DefaultMaxOutputBytes)
		fmt.Printf("  helper unit  present=%v enabled=%v executable=%s stale=%v policy=%v socket=%v ready=%v\n",
			helperLifecycle.UnitPresent, helperLifecycle.UnitEnabled, helperLifecycle.ExecutablePath,
			helperLifecycle.ExecutableStale, helperLifecycle.PolicyPresent, helperLifecycle.SocketPresent, helperLifecycle.Ready)
		for _, issue := range helperLifecycle.Issues {
			fmt.Printf("    issue: %s\n", issue)
		}
		for _, hint := range helperLifecycle.Actionable {
			fmt.Printf("    fix: %s\n", hint)
		}
		fmt.Printf("  control      local operator only; remote cannot enable/change policy/limits/identity\n")
		return 0
	case "history":
		entries, total, err := mgr.History(limit)
		if err != nil {
			fmt.Fprintf(os.Stderr, "remote-bash history: %v\n", err)
			return 1
		}
		if jsonOut {
			doc := map[string]interface{}{
				"success": true, "command": "history",
				"count": len(entries), "limit": limit, "total": total, "entries": entries,
			}
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			if err := enc.Encode(doc); err != nil {
				fmt.Fprintf(os.Stderr, "remote-bash history: json encode failed: %v\n", err)
				return 1
			}
			return 0
		}
		fmt.Println("MPM · Remote Bash · history")
		fmt.Printf("showing %d of %d stored attempts (latest %d retained; stdout/stderr never retained)\n",
			len(entries), total, remotebash.MaxHistoryEntries)
		if len(entries) == 0 {
			fmt.Println("  (no remote bash attempts recorded)")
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
			ws := ""
			if e.Workspace != "" {
				ws = " workspace=" + e.Workspace
			}
			when := e.StartedAtRFC3339
			if e.CompletedAtRFC3339 != "" {
				when = e.CompletedAtRFC3339
			}
			fmt.Printf("  %s outcome=%s%s%s%s duration_ms=%d%s\n    %s\n",
				when, e.Outcome, exit, reason, ws, e.DurationMs, flags, e.Command)
		}
		return 0
	}
	return 2
}
