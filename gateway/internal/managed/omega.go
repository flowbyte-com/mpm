package managed

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
	"github.com/flowbyte-com/mpm-gateway/internal/remotebash"
)

// OmegaCommandName is the stable root-owned local operator entry point for
// routine Omega remote-Bash on/off/status control.
const OmegaCommandName = "mpm-omega"

const omegaUsage = `Usage: sudo mpm-omega <on|off|status> [--json|-j] [--config PATH]

Stable root-owned local operator control for restricted Omega remote Bash.
Default is off and mode sandbox. The command reuses the installed privileged
helper and its existing operator controls; it never escalates privileges and
must be invoked explicitly with sudo/root.

Without --config it reads the canonical root-owned helper policy
(/etc/mpm-gateway/remote-bash-helper.json), validates the canonical operator
config through the policy's managed.config_path binding, and uses the root
policy's remote_bash worker_helper/state/history paths (the same paths the
privileged helper enforces). --config PATH selects an explicit root-owned,
non-writable, non-symlink policy copy for staging/testing (a user-writable
config is refused).

  on       fail closed unless the helper lifecycle, mode and runtime
           prerequisites/probe are verified; then enable and report the
           effective usable mode
  off      safely disable local remote Bash even when prerequisites fail or
           the helper is stale/absent; never reports usable access
  status   read-only effective mode/readiness report with actionable blockers

Mode selection remains the independent root-operator control
(mode sandbox|home) from the verified staged gateway entrypoint. Remote
callers cannot enable/disable/change mode, policy, identity or limits.
`

// ValidatePrivilegedEntrypoint requires the invoking executable and every
// parent directory to be root-owned and not group/other writable (sticky
// root-owned shared directories such as /tmp are permitted for ancestors).
// It is the elevated-entrypoint half of the independent trust root for
// privileged remote-bash operations.
func ValidatePrivilegedEntrypoint() error {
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

type omegaController interface {
	State() (remotebash.State, error)
	SetEnabled(bool) (remotebash.State, error)
	Status() (remotebash.Status, error)
}

type omegaDeps struct {
	euid                int
	trustedUID          int
	canonicalPolicyPath string
	checkEntrypoint     func() error
	checkLocalAuthority func() error
	inspectHelper       func(*config.Config) RemoteBashHelperStatus
	newController       func(*config.Config) omegaController
	out                 io.Writer
	errOut              io.Writer
}

// OmegaCommand is the production mpm-omega entry point.
func OmegaCommand(args []string) int {
	return runOmega(args, omegaDeps{
		euid:                os.Geteuid(),
		trustedUID:          0,
		canonicalPolicyPath: DefaultRemoteBashHelperConfigPath,
		checkEntrypoint:     ValidatePrivilegedEntrypoint,
		checkLocalAuthority: remotebash.CheckLocalAuthority,
		inspectHelper:       InspectRemoteBashHelper,
		newController: func(cfg *config.Config) omegaController {
			return remotebash.New(cfg.Backend.PilotRoot, cfg.RemoteBash)
		},
		out:    os.Stdout,
		errOut: os.Stderr,
	})
}

type omegaPolicy struct {
	Path           string
	Config         *config.Config
	CanonicalPath  string
	Canonical      *config.Config
	PolicyMatches  bool
	CanonicalDrift []string
	// CanonicalError records why the canonical operator config could not be
	// resolved or validated. It is a reported blocker, never an off/status
	// abort, so disabling access stays possible when prerequisites degrade.
	CanonicalError string
	// PolicyError records a full root-policy validation failure (runtime
	// prerequisites). on refuses while set; status reports it.
	PolicyError string
}

// loadOmegaPolicy reads a trusted root-owned policy/config copy and resolves
// the canonical operator config through the existing managed.config_path
// binding. Root trust and the self-contained remote_bash path/identity
// invariants are enforced here; runtime prerequisite checks (approved
// workspace availability, canonical config validity) are recorded as blockers
// so off/status still work when those fail. The root policy's remote_bash
// block remains authoritative for helper state/history paths; the canonical
// operator config is resolved for binding/drift reporting and never
// substitutes a different privileged state path.
func loadOmegaPolicy(path string, trustedUID int) (*omegaPolicy, error) {
	if strings.TrimSpace(path) == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path || hasASCIIControl(path) {
		return nil, fmt.Errorf("policy path must be an absolute clean path without control characters")
	}
	raw, err := readTrustedRegular(path, trustedUID)
	if err != nil {
		return nil, fmt.Errorf("root-owned trusted policy %s is required: %w", path, err)
	}
	st, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("inspect policy %s: %w", path, err)
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
		return nil, fmt.Errorf("policy %s must be a regular non-symlink file", path)
	}
	if st.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("policy %s has insecure mode %04o (want 0600 or stricter)", path, st.Mode().Perm())
	}
	cfg, err := config.ParseTrustedStatePolicy(raw)
	if err != nil {
		return nil, fmt.Errorf("policy %s: %w", path, err)
	}
	canonicalPath := strings.TrimSpace(cfg.Managed.ConfigPath)
	if canonicalPath == "" || !filepath.IsAbs(canonicalPath) || filepath.Clean(canonicalPath) != canonicalPath || hasASCIIControl(canonicalPath) {
		return nil, fmt.Errorf("policy %s has no valid managed.config_path canonical operator config binding; re-provision/refresh the helper from the canonical operator gateway config", path)
	}
	pol := &omegaPolicy{Path: path, Config: cfg, CanonicalPath: canonicalPath}
	if err := cfg.Validate(); err != nil {
		pol.PolicyError = err.Error()
	}
	if err := resolveOmegaCanonicalConfig(pol, canonicalPath); err != nil {
		pol.CanonicalError = err.Error()
	} else {
		pol.PolicyMatches = remoteBashPolicyEqual(cfg.RemoteBash, pol.Canonical.RemoteBash)
		if !pol.PolicyMatches {
			pol.CanonicalDrift = append(pol.CanonicalDrift, "root helper policy differs from the canonical operator config remote_bash block; the privileged helper enforces the root policy (sync explicitly or refresh from a verified release)")
		}
	}
	return pol, nil
}

func resolveOmegaCanonicalConfig(pol *omegaPolicy, canonicalPath string) error {
	cst, err := os.Lstat(canonicalPath)
	if err != nil {
		return fmt.Errorf("canonical operator config %s is unavailable: %w", canonicalPath, err)
	}
	if cst.Mode()&os.ModeSymlink != 0 || !cst.Mode().IsRegular() {
		return fmt.Errorf("canonical operator config %s must be a regular non-symlink file", canonicalPath)
	}
	canonical, err := config.Load(canonicalPath)
	if err != nil {
		return fmt.Errorf("canonical operator config %s is invalid: %w", canonicalPath, err)
	}
	if canonical.Managed.ConfigPath != canonicalPath {
		return fmt.Errorf("canonical operator config %s managed.config_path binding is %q, want the canonical self-binding", canonicalPath, canonical.Managed.ConfigPath)
	}
	pol.Canonical = canonical
	return nil
}

type omegaRequest struct {
	verb           string
	jsonOut        bool
	policyPath     string
	policyExplicit bool
}

func parseOmegaArgs(args []string) (omegaRequest, error) {
	req := omegaRequest{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-h" || a == "--help" || a == "help" {
			req.verb = "help"
			return req, nil
		}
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
		case a == "--json" || a == "-j":
			req.jsonOut = true
		case name == "--config":
			v, ok := take()
			if !ok || strings.TrimSpace(v) == "" {
				return req, fmt.Errorf("--config requires a value")
			}
			req.policyPath = v
			req.policyExplicit = true
		case strings.HasPrefix(a, "-"):
			return req, fmt.Errorf("unknown option %q", a)
		default:
			if req.verb != "" {
				return req, fmt.Errorf("unexpected argument %q", a)
			}
			req.verb = a
		}
	}
	if req.verb == "" {
		return req, fmt.Errorf("a verb is required (on, off, status)")
	}
	if req.verb != "on" && req.verb != "off" && req.verb != "status" {
		return req, fmt.Errorf("unknown verb %q (available: on, off, status)", req.verb)
	}
	return req, nil
}

type omegaStatusDoc struct {
	Success                     bool                    `json:"success"`
	Command                     string                  `json:"command"`
	Error                       string                  `json:"error,omitempty"`
	AlreadyEnabled              bool                    `json:"already_enabled,omitempty"`
	AlreadyDisabled             bool                    `json:"already_disabled,omitempty"`
	LocalOperatorControlOnly    bool                    `json:"local_operator_control_only"`
	RootRequired                bool                    `json:"root_required"`
	PolicyPath                  string                  `json:"policy_path,omitempty"`
	ConfigPath                  string                  `json:"config_path,omitempty"`
	PolicyMatchesOperatorConfig bool                    `json:"policy_matches_operator_config"`
	PolicyDrift                 []string                `json:"policy_drift,omitempty"`
	PolicyError                 string                  `json:"policy_error,omitempty"`
	CanonicalConfigError        string                  `json:"canonical_config_error,omitempty"`
	HelperLifecycleRequired     bool                    `json:"helper_lifecycle_required"`
	HelperReady                 bool                    `json:"helper_ready"`
	HelperLifecycle             *RemoteBashHelperStatus `json:"helper_lifecycle,omitempty"`
	Enabled                     bool                    `json:"enabled"`
	DefaultEnabled              bool                    `json:"default_enabled"`
	StateValid                  bool                    `json:"state_valid"`
	Mode                        string                  `json:"mode,omitempty"`
	ModeValid                   bool                    `json:"mode_valid"`
	ModeUpdatedAtRFC3339        string                  `json:"mode_updated_at_rfc3339,omitempty"`
	Effective                   string                  `json:"effective"`
	Usable                      bool                    `json:"usable"`
	Ready                       bool                    `json:"ready"`
	Readiness                   string                  `json:"readiness"`
	PrerequisitesValid          bool                    `json:"prerequisites_valid"`
	PrerequisiteBlockers        []string                `json:"prerequisite_blockers"`
	ModeBlockers                []string                `json:"mode_blockers"`
	IsolationProbeVerified      bool                    `json:"isolation_probe_verified"`
	WorkerHelper                string                  `json:"worker_helper,omitempty"`
	HistoryDir                  string                  `json:"history_dir,omitempty"`
	HistoryCount                int                     `json:"history_count"`
	HomeTarget                  *remotebash.HomeTarget  `json:"home_target,omitempty"`
	HomeExposureWarning         string                  `json:"home_exposure_warning,omitempty"`
	Actionable                  []string                `json:"actionable,omitempty"`
}

func buildOmegaDoc(req omegaRequest, pol *omegaPolicy, helper *RemoteBashHelperStatus, helperRequired bool, st remotebash.Status, err error) omegaStatusDoc {
	doc := omegaStatusDoc{
		Command:                  req.verb,
		LocalOperatorControlOnly: true,
		RootRequired:             true,
		DefaultEnabled:           false,
		StateValid:               st.StateValid,
		Enabled:                  st.Enabled,
		Mode:                     st.Mode,
		ModeValid:                st.ModeValid,
		ModeUpdatedAtRFC3339:     st.ModeUpdatedAtRFC3339,
		Effective:                st.Effective,
		PrerequisitesValid:       st.PrerequisitesValid,
		PrerequisiteBlockers:     append([]string{}, st.PrerequisiteBlockers...),
		ModeBlockers:             append([]string{}, st.ModeBlockers...),
		IsolationProbeVerified:   st.IsolationProbeVerified,
		WorkerHelper:             st.WorkerHelper,
		HistoryDir:               st.HistoryDir,
		HistoryCount:             st.HistoryCount,
		HomeTarget:               st.HomeTarget,
		HomeExposureWarning:      st.HomeExposureWarning,
		HelperLifecycleRequired:  helperRequired,
		HelperReady:              !helperRequired,
	}
	policyOK := true
	if pol != nil {
		doc.PolicyPath = pol.Path
		doc.ConfigPath = pol.CanonicalPath
		doc.PolicyMatchesOperatorConfig = pol.PolicyMatches
		doc.PolicyDrift = append(doc.PolicyDrift, pol.CanonicalDrift...)
		doc.PolicyError = pol.PolicyError
		doc.CanonicalConfigError = pol.CanonicalError
		if pol.CanonicalError != "" {
			policyOK = false
			doc.Actionable = appendUnique(doc.Actionable, "resolve canonical operator config: "+pol.CanonicalError)
		}
		if pol.PolicyError != "" {
			policyOK = false
			doc.Actionable = appendUnique(doc.Actionable, "resolve root helper policy validation: "+pol.PolicyError)
		}
	}
	if helper != nil {
		h := *helper
		doc.HelperLifecycle = &h
		if helperRequired {
			doc.HelperReady = helper.Ready
		}
	}
	if doc.PrerequisiteBlockers == nil {
		doc.PrerequisiteBlockers = []string{}
	}
	if doc.ModeBlockers == nil {
		doc.ModeBlockers = []string{}
	}
	if err == nil && policyOK && doc.HelperReady && doc.StateValid && doc.ModeValid && len(doc.ModeBlockers) == 0 && doc.PrerequisitesValid && doc.IsolationProbeVerified {
		doc.Ready = true
	}
	doc.Usable = doc.Ready && doc.Enabled && doc.Effective != "disabled" && doc.Effective != ""
	if err != nil && doc.Error == "" {
		doc.Error = err.Error()
	}
	switch {
	case !doc.StateValid || !doc.ModeValid:
		doc.Readiness = "invalid"
	case !doc.Ready:
		doc.Readiness = "not_ready"
	case doc.Usable:
		doc.Readiness = "usable"
	default:
		doc.Readiness = "disabled"
	}
	if !doc.Ready && doc.Error == "" {
		switch {
		case !doc.HelperReady:
			doc.Error = "remote Bash helper lifecycle is not ready"
		case !doc.StateValid:
			doc.Error = "remote Bash state is invalid"
		case !doc.ModeValid || len(doc.ModeBlockers) > 0:
			doc.Error = "remote Bash mode state is invalid"
		case !policyOK:
			if doc.CanonicalConfigError != "" {
				doc.Error = doc.CanonicalConfigError
			} else {
				doc.Error = doc.PolicyError
			}
		case !doc.PrerequisitesValid:
			doc.Error = "remote Bash prerequisites are not satisfied"
		case !doc.IsolationProbeVerified:
			doc.Error = "remote Bash runtime probe was not verified"
		}
	}
	if helper != nil {
		for _, hint := range helper.Actionable {
			doc.Actionable = appendUnique(doc.Actionable, hint)
		}
	}
	for _, b := range doc.ModeBlockers {
		doc.Actionable = appendUnique(doc.Actionable, "fix mode prerequisite: "+b)
	}
	for _, b := range doc.PrerequisiteBlockers {
		doc.Actionable = appendUnique(doc.Actionable, "fix prerequisite: "+b)
	}
	return doc
}

func appendUnique(list []string, v string) []string {
	for _, existing := range list {
		if existing == v {
			return list
		}
	}
	return append(list, v)
}

func writeOmegaJSON(out io.Writer, doc omegaStatusDoc) {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	_ = enc.Encode(doc)
}

func writeOmegaText(out io.Writer, doc omegaStatusDoc) {
	if doc.Command == "status" {
		fmt.Fprintln(out, "MPM · Omega Bash")
	} else {
		fmt.Fprintf(out, "MPM · Omega Bash · %s\n", doc.Command)
	}
	if doc.PolicyPath != "" {
		fmt.Fprintf(out, "  policy       %s\n", doc.PolicyPath)
	}
	if doc.ConfigPath != "" {
		fmt.Fprintf(out, "  config       %s\n", doc.ConfigPath)
		if !doc.PolicyMatchesOperatorConfig {
			fmt.Fprintln(out, "  drift        root helper policy differs from the canonical operator config")
		}
	}
	if doc.CanonicalConfigError != "" {
		fmt.Fprintf(out, "  config error %s\n", doc.CanonicalConfigError)
	}
	if doc.PolicyError != "" {
		fmt.Fprintf(out, "  policy error %s\n", doc.PolicyError)
	}
	stateLine := "○ disabled (default off)"
	if doc.Enabled {
		stateLine = "✓ enabled (local operator control)"
	} else if !doc.StateValid {
		stateLine = "! state invalid (fail-closed disabled)"
	}
	fmt.Fprintf(out, "  state        %s\n", stateLine)
	if doc.Command == "on" && doc.Success && doc.AlreadyEnabled {
		fmt.Fprintln(out, "  result       already enabled (no change)")
	} else if doc.Command == "off" && doc.Success && doc.AlreadyDisabled {
		fmt.Fprintln(out, "  result       already disabled (no change)")
	} else if doc.Command == "on" && doc.Success {
		fmt.Fprintln(out, "  result       enabled")
	} else if doc.Command == "off" && doc.Success {
		fmt.Fprintln(out, "  result       disabled")
	}
	modeLine := fmt.Sprintf("%s (valid=%v effective=%s)", doc.Mode, doc.ModeValid, doc.Effective)
	if doc.ModeUpdatedAtRFC3339 != "" {
		modeLine += " updated=" + doc.ModeUpdatedAtRFC3339
	}
	fmt.Fprintf(out, "  mode         %s\n", modeLine)
	switch doc.Readiness {
	case "usable":
		fmt.Fprintf(out, "  readiness    USABLE — effective=%s\n", doc.Effective)
	case "disabled":
		fmt.Fprintln(out, "  readiness    ready but disabled (effective=disabled; default off)")
	case "not_ready":
		fmt.Fprintln(out, "  readiness    NOT USABLE (effective=disabled)")
	default:
		fmt.Fprintln(out, "  readiness    INVALID STATE (fail-closed; effective=disabled)")
	}
	if doc.HelperLifecycleRequired {
		if doc.HelperLifecycle != nil {
			fmt.Fprintf(out, "  helper       ready=%v unit_present=%v enabled=%v binary_stale=%v omega_stale=%v socket=%v\n",
				doc.HelperLifecycle.Ready, doc.HelperLifecycle.UnitPresent, doc.HelperLifecycle.UnitEnabled,
				doc.HelperLifecycle.ExecutableStale, doc.HelperLifecycle.OmegaExecutableStale, doc.HelperLifecycle.SocketPresent)
		}
	} else {
		fmt.Fprintln(out, "  helper       lifecycle check applies to the canonical installed policy only")
	}
	if doc.HomeTarget != nil {
		fmt.Fprintf(out, "  home target  %s(%d:%d) path=%s valid=%v\n", doc.HomeTarget.Name, doc.HomeTarget.UID, doc.HomeTarget.GID, doc.HomeTarget.Path, doc.HomeTarget.Valid)
	}
	if doc.HomeExposureWarning != "" {
		fmt.Fprintf(out, "  WARNING      %s\n", doc.HomeExposureWarning)
	}
	fmt.Fprintf(out, "  prerequisites valid=%v isolation_probe_verified=%v\n", doc.PrerequisitesValid, doc.IsolationProbeVerified)
	for _, b := range doc.ModeBlockers {
		fmt.Fprintf(out, "    mode blocker: %s\n", b)
	}
	for _, b := range doc.PrerequisiteBlockers {
		fmt.Fprintf(out, "    blocker: %s\n", b)
	}
	if doc.Error != "" {
		fmt.Fprintf(out, "  error        %s\n", doc.Error)
	}
	if doc.HelperLifecycle != nil {
		for _, issue := range doc.HelperLifecycle.Issues {
			fmt.Fprintf(out, "    helper issue: %s\n", issue)
		}
	}
	seen := map[string]bool{}
	for _, hint := range doc.Actionable {
		if hint == "" || seen[hint] {
			continue
		}
		seen[hint] = true
		fmt.Fprintf(out, "    fix: %s\n", hint)
	}
}

func runOmega(args []string, deps omegaDeps) int {
	req, err := parseOmegaArgs(args)
	if err != nil {
		fmt.Fprintf(deps.errOut, "mpm-omega: %v\n", err)
		fmt.Fprintln(deps.errOut, "usage: sudo mpm-omega <on|off|status> [--json|-j] [--config PATH]")
		return 2
	}
	if req.verb == "help" {
		fmt.Fprint(deps.out, omegaUsage)
		return 0
	}
	if deps.euid != 0 {
		doc := omegaStatusDoc{Command: req.verb, LocalOperatorControlOnly: true, RootRequired: true,
			Error: "requires root local operator authority (run explicitly with sudo); never escalates privileges"}
		if req.jsonOut {
			writeOmegaJSON(deps.out, doc)
		} else {
			fmt.Fprintf(deps.errOut, "mpm-omega: %s\n", doc.Error)
		}
		return 1
	}
	if deps.checkEntrypoint != nil {
		if err := deps.checkEntrypoint(); err != nil {
			doc := omegaStatusDoc{Command: req.verb, LocalOperatorControlOnly: true, RootRequired: true,
				Error: fmt.Sprintf("privileged control requires a root-owned non-writable trusted entrypoint: %v", err)}
			if req.jsonOut {
				writeOmegaJSON(deps.out, doc)
			} else {
				fmt.Fprintf(deps.errOut, "mpm-omega: %s\n", doc.Error)
			}
			return 1
		}
	}
	if deps.checkLocalAuthority != nil {
		if err := deps.checkLocalAuthority(); err != nil {
			doc := omegaStatusDoc{Command: req.verb, LocalOperatorControlOnly: true, RootRequired: true,
				Error: fmt.Sprintf("local operator authority required: %v", err)}
			if req.jsonOut {
				writeOmegaJSON(deps.out, doc)
			} else {
				fmt.Fprintf(deps.errOut, "mpm-omega: %s\n", doc.Error)
			}
			return 1
		}
	}
	policyPath := deps.canonicalPolicyPath
	if req.policyExplicit {
		policyPath = req.policyPath
	}
	policyPath = filepath.Clean(policyPath)
	pol, err := loadOmegaPolicy(policyPath, deps.trustedUID)
	if err != nil {
		doc := omegaStatusDoc{Command: req.verb, LocalOperatorControlOnly: true, RootRequired: true,
			PolicyPath: policyPath, Error: err.Error()}
		if req.jsonOut {
			writeOmegaJSON(deps.out, doc)
		} else {
			fmt.Fprintf(deps.errOut, "mpm-omega %s: %v\n", req.verb, err)
		}
		return 1
	}
	helperRequired := filepath.Clean(policyPath) == filepath.Clean(deps.canonicalPolicyPath)
	var helper *RemoteBashHelperStatus
	if helperRequired && deps.inspectHelper != nil {
		h := deps.inspectHelper(pol.Config)
		helper = &h
	}
	mgr := deps.newController(pol.Config)

	switch req.verb {
	case "status":
		st, stErr := mgr.Status()
		doc := buildOmegaDoc(req, pol, helper, helperRequired, st, stErr)
		doc.Success = doc.Ready
		if !doc.Success && doc.Error == "" {
			doc.Error = "remote Bash is not ready"
		}
		if req.jsonOut {
			writeOmegaJSON(deps.out, doc)
		} else {
			writeOmegaText(deps.out, doc)
		}
		if !doc.Success {
			return 1
		}
		return 0

	case "on":
		st, stErr := mgr.Status()
		pre := buildOmegaDoc(req, pol, helper, helperRequired, st, stErr)
		if !pre.Ready {
			pre.Success = false
			if pre.Error == "" {
				if pre.Enabled {
					pre.Error = "remote Bash is enabled but NOT usable: prerequisites, mode or helper readiness are not satisfied"
				} else {
					pre.Error = "not enabled: remote Bash prerequisites, mode or helper readiness are not satisfied"
				}
			}
			if req.jsonOut {
				writeOmegaJSON(deps.out, pre)
			} else {
				writeOmegaText(deps.out, pre)
				fmt.Fprintf(deps.errOut, "mpm-omega on: %s\n", pre.Error)
			}
			return 1
		}
		if pre.Enabled && pre.Usable {
			pre.Success = true
			pre.AlreadyEnabled = true
			if req.jsonOut {
				writeOmegaJSON(deps.out, pre)
			} else {
				writeOmegaText(deps.out, pre)
			}
			return 0
		}
		if _, err := mgr.SetEnabled(true); err != nil {
			pre.Success = false
			pre.Error = fmt.Sprintf("enable failed: %v", err)
			if req.jsonOut {
				writeOmegaJSON(deps.out, pre)
			} else {
				writeOmegaText(deps.out, pre)
				fmt.Fprintf(deps.errOut, "mpm-omega on: %s\n", pre.Error)
			}
			return 1
		}
		st2, stErr2 := mgr.Status()
		doc := buildOmegaDoc(req, pol, helper, helperRequired, st2, stErr2)
		if !doc.Ready || !doc.Usable || !doc.Enabled || doc.Effective == "disabled" {
			reason := doc.Error
			if reason == "" {
				reason = "enabled locally but remote Bash is NOT usable (effective=disabled)"
			} else {
				reason = "enabled locally but NOT usable: " + reason
			}
			// Fail closed: post-enable verification failed, so roll back to
			// disabled rather than leaving latent enablement for a transient
			// failure to clear later.
			if _, rollbackErr := mgr.SetEnabled(false); rollbackErr != nil {
				doc.Success = false
				doc.Error = fmt.Sprintf("%s; rollback to disabled FAILED: %v (state may remain enabled)", reason, rollbackErr)
				if req.jsonOut {
					writeOmegaJSON(deps.out, doc)
				} else {
					writeOmegaText(deps.out, doc)
					fmt.Fprintf(deps.errOut, "mpm-omega on: %s\n", doc.Error)
				}
				return 1
			}
			st3, stErr3 := mgr.Status()
			rolled := buildOmegaDoc(req, pol, helper, helperRequired, st3, stErr3)
			rolled.Success = false
			if stErr3 != nil {
				rolled.Error = fmt.Sprintf("%s; rolled back to disabled (post-rollback status error: %v)", reason, stErr3)
			} else {
				rolled.Error = fmt.Sprintf("%s; rolled back to disabled", reason)
			}
			if req.jsonOut {
				writeOmegaJSON(deps.out, rolled)
			} else {
				writeOmegaText(deps.out, rolled)
				fmt.Fprintf(deps.errOut, "mpm-omega on: %s\n", rolled.Error)
			}
			return 1
		}
		doc.Success = true
		if req.jsonOut {
			writeOmegaJSON(deps.out, doc)
		} else {
			writeOmegaText(deps.out, doc)
		}
		return 0

	case "off":
		// Off must work safely even when prerequisites, mode or helper
		// readiness fail. If the helper runtime directory is absent, volatile
		// state is already default-off: report that truthfully without
		// creating directories.
		if _, statErr := os.Lstat(pol.Config.RemoteBash.WorkerHelper); statErr != nil {
			if !os.IsNotExist(statErr) {
				doc := omegaStatusDoc{Command: "off", LocalOperatorControlOnly: true, RootRequired: true,
					PolicyPath: pol.Path, ConfigPath: pol.CanonicalPath,
					Error: fmt.Sprintf("inspect helper worker directory %s: %v", pol.Config.RemoteBash.WorkerHelper, statErr)}
				if req.jsonOut {
					writeOmegaJSON(deps.out, doc)
				} else {
					fmt.Fprintf(deps.errOut, "mpm-omega off: %s\n", doc.Error)
				}
				return 1
			}
			doc := omegaStatusDoc{
				Success: true, Command: "off", AlreadyDisabled: true,
				LocalOperatorControlOnly: true, RootRequired: true,
				PolicyPath: pol.Path, ConfigPath: pol.CanonicalPath,
				PolicyMatchesOperatorConfig: pol.PolicyMatches, PolicyDrift: pol.CanonicalDrift,
				PolicyError: pol.PolicyError, CanonicalConfigError: pol.CanonicalError,
				HelperLifecycleRequired: helperRequired, HelperReady: !helperRequired,
				DefaultEnabled: false, StateValid: true, Mode: remotebash.ModeSandbox, ModeValid: true,
				Effective: "disabled", Readiness: "disabled",
				PrerequisitesValid: false, PrerequisiteBlockers: []string{"helper worker directory missing; remote Bash is default off"},
				ModeBlockers: []string{}, WorkerHelper: pol.Config.RemoteBash.WorkerHelper,
			}
			if pol.CanonicalError != "" {
				doc.Actionable = appendUnique(doc.Actionable, "resolve canonical operator config: "+pol.CanonicalError)
			}
			if pol.PolicyError != "" {
				doc.Actionable = appendUnique(doc.Actionable, "resolve root helper policy validation: "+pol.PolicyError)
			}
			if helper != nil {
				doc.HelperLifecycle = helper
				doc.HelperReady = helper.Ready
				for _, hint := range helper.Actionable {
					doc.Actionable = appendUnique(doc.Actionable, hint)
				}
			}
			if req.jsonOut {
				writeOmegaJSON(deps.out, doc)
			} else {
				writeOmegaText(deps.out, doc)
				fmt.Fprintf(deps.out, "  note         helper worker directory %s is absent; volatile state is default off\n", pol.Config.RemoteBash.WorkerHelper)
			}
			return 0
		}
		cur, stateErr := mgr.State()
		already := stateErr == nil && !cur.Enabled
		if stateErr != nil || cur.Enabled {
			if _, err := mgr.SetEnabled(false); err != nil {
				st, _ := mgr.Status()
				doc := buildOmegaDoc(req, pol, helper, helperRequired, st, err)
				doc.Success = false
				doc.Error = fmt.Sprintf("disable failed: %v", err)
				if req.jsonOut {
					writeOmegaJSON(deps.out, doc)
				} else {
					writeOmegaText(deps.out, doc)
					fmt.Fprintf(deps.errOut, "mpm-omega off: %s\n", doc.Error)
				}
				return 1
			}
		}
		st, stErr := mgr.Status()
		doc := buildOmegaDoc(req, pol, helper, helperRequired, st, stErr)
		doc.Success = true
		doc.AlreadyDisabled = already
		doc.Enabled = false
		doc.Effective = "disabled"
		doc.Usable = false
		if doc.Readiness == "usable" {
			doc.Readiness = "disabled"
		}
		if !doc.StateValid {
			// A fresh disable writes valid state; trust the resulting state.
			doc.StateValid = true
		}
		if req.jsonOut {
			writeOmegaJSON(deps.out, doc)
		} else {
			writeOmegaText(deps.out, doc)
		}
		return 0
	}
	return 2
}
