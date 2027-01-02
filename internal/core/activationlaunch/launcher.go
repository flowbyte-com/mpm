// activationlaunch/launcher.go — RCN-003B3 production OpenCode launcher.
//
// This is the narrow production implementation of core.ActivationLauncher.
// It uses the existing supported opencode.Runtime (caller-minted session
// id, allow-listed agent definition, exact workspace) and fixed operator
// configuration. It never accepts commands, paths, models, environment,
// credentials or prompts from correspondence/request fields.
//
// The launcher proves its preconditions BEFORE spawning:
//   - configured target/agent/workspace/model/timeout are exact and bounded;
//   - the workspace is operator-registered to the exact request project and
//     the canonical orientation address matches the request;
//   - the exact-owner occupancy fence is active (`occupied`, matching id,
//     project, address, owner, native session id and epoch);
//   - the configured OpenCode agent definition exists before any session
//     is created.
//
// After the runtime returns, it verifies the native session's OWN report:
// exact requested session id, configured agent, exact workspace directory,
// model (when configured), and terminal outcome. A spawned process or exit
// code is never treated as proof of a successful agent session. Wrong or
// missing identity/outcome is an AMBIGUOUS error (not ErrActivationLaunchNotStarted)
// so the scheduler records a hard barrier and keeps occupancy occupied.
package activationlaunch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	core "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/config"
	oc "github.com/flowbyte-com/mpm-core/opencode"
	"github.com/flowbyte-com/mpm-core/projectbinding"
)

type operatorPolicyFence struct {
	settings PilotSettings
}

// Launcher is the production OpenCode ActivationLauncher.
type Launcher struct {
	dm         core.CoreDB
	cfg        Config
	opencode   string
	stateBase  string
	configPath string
	fence      *operatorPolicyFence
}

// New validates the configuration, resolves the OpenCode binary and builds
// the production launcher. Errors here are pre-launch configuration faults.
// If an explicit operator launch-config path is present in the environment,
// it is also used for the fresh pre-spawn policy fence.
func New(dm core.CoreDB, cfg Config) (*Launcher, error) {
	return NewWithConfigPath(dm, cfg, os.Getenv(EnvConfigPath))
}

// NewWithConfigPath is New for the production scheduler, which owns the
// exact live launch-config path it read at tick start. When an armed policy
// snapshot exists, LaunchActivation rechecks the current armed snapshot,
// pilot settings/enabled flag, full config digest and live config file
// before any spawn preparation and again immediately before spawn.
func NewWithConfigPath(dm core.CoreDB, cfg Config, configPath string) (*Launcher, error) {
	if dm == nil {
		return nil, errors.New("activation launcher: database is required")
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("activation launcher config invalid: %w", err)
	}
	bin := cfg.OpenCodeBin
	if bin == "" {
		bin = os.Getenv(oc.EnvOpenCodeBin)
	}
	if bin == "" {
		bin = "opencode"
	}
	resolved, err := resolveExecutable(bin)
	if err != nil {
		return nil, fmt.Errorf("activation launcher: %w", err)
	}
	base := filepath.Join(config.GetMPMDir(), "opencode", "activations")
	l := &Launcher{
		dm:         dm,
		cfg:        cfg,
		opencode:   resolved,
		stateBase:  base,
		configPath: configPath,
	}
	// Production claiming always has an operator-armed snapshot. When it is
	// present, capture the settings/enabled state at launcher construction so
	// the pre-spawn fence can refuse a later disarm/settings/policy/config
	// change after claim. Direct legacy launcher unit seams without an armed
	// snapshot keep the original tick-snapshot behavior.
	_, present, aerr := LoadArmedPolicy(dm)
	if aerr != nil {
		return nil, fmt.Errorf("activation launcher: armed operator policy unreadable: %w", aerr)
	}
	if present {
		settings, serr := LoadPilotSettingsChecked(dm)
		if serr != nil {
			return nil, fmt.Errorf("activation launcher: operator settings unreadable: %w", serr)
		}
		l.fence = &operatorPolicyFence{settings: settings}
	}
	return l, nil
}

// currentOperatorConfig re-verifies the current local operator policy/settings
// and live config before any spawn. It fails closed if the pilot was disarmed,
// its settings changed/re-armed, the armed policy/digest changed, or the live
// config file was edited/replaced/unavailable since the launcher snapshot.
func (l *Launcher) currentOperatorConfig() (Config, error) {
	if l.fence == nil {
		return l.cfg, nil
	}
	settings, settingsErr := LoadPilotSettingsChecked(l.dm)
	if settingsErr != nil {
		return Config{}, errors.New("operator activation settings are malformed or unreadable")
	}
	if !settings.Enabled {
		return Config{}, errors.New("operator activation is disabled")
	}
	if IsActivationExpired(settings, time.Now().UTC().Unix()) {
		return Config{}, errors.New("operator activation authority window has expired")
	}
	if settings != l.fence.settings {
		return Config{}, errors.New("operator activation settings changed after claim")
	}
	armed, present, err := LoadArmedPolicy(l.dm)
	if err != nil {
		return Config{}, errors.New("operator armed policy snapshot is unreadable")
	}
	if !present {
		return Config{}, errors.New("operator activation is no longer armed")
	}
	matches, err := ConfigMatchesArmed(l.dm, l.cfg, armed)
	if err != nil || !matches {
		return Config{}, errors.New("operator approved policy or config digest changed after claim")
	}
	if strings.TrimSpace(l.configPath) != "" {
		liveCfg, err := LoadConfig(l.configPath)
		if err != nil {
			return Config{}, errors.New("current operator launch config is unavailable or invalid")
		}
		if ConfigDigest(liveCfg) != ConfigDigest(l.cfg) || !PolicyMatches(l.cfg, liveCfg.Policy()) {
			return Config{}, errors.New("current operator launch config changed after claim")
		}
		return liveCfg, nil
	}
	return l.cfg, nil
}

func resolveExecutable(name string) (string, error) {
	if filepath.IsAbs(name) {
		info, err := os.Stat(name)
		if err != nil {
			return "", fmt.Errorf("runtime binary is not usable: %w", err)
		}
		if info.IsDir() || info.Mode()&0o111 == 0 {
			return "", errors.New("runtime binary is not an executable file")
		}
		return name, nil
	}
	p, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("runtime binary was not found on PATH: %w", err)
	}
	return p, nil
}

func prelaunchDiagnostic(code string) core.ActivationLaunchDiagnostic {
	if code == "" {
		code = "prelaunch_refused"
	}
	return core.ActivationLaunchDiagnostic{
		FailureClass: "prelaunch_refused", FailureCode: code, FailureSource: "opencode_launcher",
		TimeoutStatus:   core.ActivationTimeoutNotConfirmed,
		TimeoutEvidence: "opencode_launcher:" + code,
	}
}

func notStartedResult(code, detail string) (core.ActivationLaunchResult, error) {
	return core.ActivationLaunchResult{Diagnostic: prelaunchDiagnostic(code)}, notStarted(detail)
}

// verifyAgentRetryBackoff bounds the single retry of a transient read-only
// agent verification. It is deliberately short: verification is a bounded
// read, not a launch.
const verifyAgentRetryBackoff = 200 * time.Millisecond

// verifyAgentForLaunch performs the pre-launch agent existence check and
// allows exactly ONE bounded retry for a transient read-only verification
// failure (spawn/exit/timeout/parse). A genuine missing definition, an
// allow-list refusal or caller cancellation is never retried. No native
// session is created by this check; the caller rechecks policy and occupancy
// fences after it returns and before any spawn.
func verifyAgentForLaunch(ctx context.Context, rt *oc.Runtime, agent string) error {
	err := rt.VerifyAgent(ctx, agent)
	if err == nil {
		return nil
	}
	ave, ok := launchErrorAsVerify(err)
	if !ok || !ave.Transient() || ctx.Err() != nil {
		return err
	}
	timer := time.NewTimer(verifyAgentRetryBackoff)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return err
	case <-timer.C:
	}
	return rt.VerifyAgent(ctx, agent)
}

func launchErrorAsVerify(err error) (*oc.AgentVerifyError, bool) {
	var ave *oc.AgentVerifyError
	if errors.As(err, &ave) {
		return ave, true
	}
	return nil, false
}

// verifyEvidence renders bounded, credential-free metadata for the persisted
// diagnostic. It never includes captured runtime output.
func verifyEvidence(ave *oc.AgentVerifyError) string {
	parts := []string{"opencode_verify:" + string(ave.Class)}
	if ave.Class == oc.VerifyCheckExitFailure || ave.ExitCode != 0 {
		parts = append(parts, fmt.Sprintf("exit=%d", ave.ExitCode))
	}
	if ave.OutputBytes > 0 {
		digest := ave.OutputSHA256
		if len(digest) > 16 {
			digest = digest[:16]
		}
		parts = append(parts, fmt.Sprintf("bytes=%d", ave.OutputBytes), "sha256="+digest)
	}
	return strings.Join(parts, ":")
}

// verifyFailureResult maps a classified VerifyAgent failure to a stable
// prelaunch refusal code. A genuine missing definition keeps the historical
// runtime_agent_unavailable code; transient command/parse/timeout failures
// are distinct so they are never misreported as a missing agent.
func verifyFailureResult(err error) (core.ActivationLaunchResult, error) {
	ave, ok := launchErrorAsVerify(err)
	if !ok {
		return notStartedResult("runtime_agent_unavailable", "configured runtime agent is not available")
	}
	code := "runtime_agent_check_failed"
	detail := "configured runtime agent verification failed"
	switch ave.Class {
	case oc.VerifyAgentMissing:
		code = "runtime_agent_unavailable"
		detail = "configured runtime agent is not available"
	case oc.VerifyAgentNotAllowed:
		code = "runtime_agent_not_allowed"
		detail = "configured runtime agent is not on the allow-list"
	case oc.VerifyCheckStartFailed:
		code = "runtime_agent_check_start_failed"
	case oc.VerifyCheckExitFailure:
		code = "runtime_agent_check_exit_failure"
	case oc.VerifyCheckTimeout:
		code = "runtime_agent_check_timeout"
	case oc.VerifyCheckCancelled:
		code = "runtime_agent_check_cancelled"
	case oc.VerifyCheckParseFailed:
		code = "runtime_agent_check_parse_failed"
	}
	return core.ActivationLaunchResult{Diagnostic: core.ActivationLaunchDiagnostic{
		FailureClass:    "prelaunch_refused",
		FailureCode:     code,
		FailureSource:   "opencode_launcher",
		TimeoutStatus:   core.ActivationTimeoutNotConfirmed,
		TimeoutEvidence: verifyEvidence(ave),
	}}, notStarted(detail)
}

func ambiguousResult(code, detail string) (core.ActivationLaunchResult, error) {
	if code == "" {
		code = "invalid_runtime_readback"
	}
	return core.ActivationLaunchResult{Diagnostic: core.ActivationLaunchDiagnostic{
		FailureClass: "launch_ambiguous", FailureCode: code, FailureSource: "opencode_launcher",
		TimeoutStatus:   core.ActivationTimeoutNotConfirmed,
		TimeoutEvidence: "opencode_launcher:" + code,
	}}, errors.New("activation launch outcome is ambiguous: " + detail)
}

func launchErrorDiagnostic(le *oc.LaunchError) core.ActivationLaunchDiagnostic {
	code := ""
	if le.RunFailure != "" {
		code = string(le.RunFailure)
	} else if le.InspectFailure != "" {
		code = string(le.InspectFailure)
	}
	if code == "" {
		code = "ambiguous"
	}
	timeoutStatus := core.ActivationTimeoutNotConfirmed
	if le.RunFailure == oc.LaunchDeadlineExceeded {
		timeoutStatus = core.ActivationTimeoutConfirmed
	}
	return core.ActivationLaunchDiagnostic{
		FailureClass: "launch_ambiguous", FailureCode: code, FailureSource: "opencode_launcher",
		TimeoutStatus: timeoutStatus, TimeoutEvidence: "opencode_launcher:" + code,
	}
}

// LaunchActivation implements core.ActivationLauncher.
func (l *Launcher) LaunchActivation(ctx context.Context, req core.ActivationLaunchRequest) (core.ActivationLaunchResult, error) {
	if l == nil || l.dm == nil {
		return notStartedResult("launcher_unconfigured", "launcher is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := l.cfg.Targets[req.Target]; !ok {
		return notStartedResult("target_not_allowlisted", "target is not in the operator launch allowlist")
	}
	if !core.ValidOrientationProjectID(req.ProjectID) {
		return notStartedResult("invalid_project_id", "project id is not an exact cpj- identifier")
	}
	if req.Address == "" || hasControl(req.Address) || len(req.Address) > core.OrientationMaxAddressBytes {
		return notStartedResult("invalid_address", "canonical address identity is invalid")
	}
	if req.Owner != core.ActivationSchedulerOwner {
		return notStartedResult("invalid_owner", "owner is not the exact scheduler owner")
	}
	if req.NativeSessionID == "" || hasControl(req.NativeSessionID) || len(req.NativeSessionID) > core.OrientationMaxSessionIDBytes {
		return notStartedResult("invalid_session_id", "native session id is invalid")
	}
	if req.OccupancyID == "" || req.OccupancyEpoch < 1 {
		return notStartedResult("missing_occupancy_fence", "exact-owner occupancy fence is required")
	}
	// Fresh current-policy fence before any spawn preparation: verify the
	// current armed policy/digest, pilot enabled/settings and live operator
	// config still match the tick snapshot captured when the claim began.
	currentCfg, fenceErr := l.currentOperatorConfig()
	if fenceErr != nil {
		return notStartedResult("policy_fence_refused", "operator policy fence: "+fenceErr.Error())
	}
	tcfg, ok := currentCfg.Targets[req.Target]
	if !ok {
		return notStartedResult("target_not_allowlisted", "target is not in the current operator launch allowlist")
	}
	// Revalidate the selected model+native-variant pair against the fresh
	// current operator policy immediately before any spawn preparation. A
	// legacy empty selection resolves to the current operator default; an
	// explicit pair must still be approved exactly. Unsupported/conflicting
	// choices fail closed as a pre-launch refusal.
	selection, selErr := currentCfg.Policy().ResolveSelection(req.Target, req.SelectedModel, req.SelectedVariant)
	if selErr != nil {
		return notStartedResult("selection_not_approved", "approved model/variant selection is not valid: "+selErr.Error())
	}

	// Re-verify the workspace is the exact canonical directory now (the
	// filesystem may have changed since config load).
	canonical, err := core.CanonicalizeLocalPath(tcfg.Workspace)
	if err != nil || canonical != tcfg.Workspace {
		return notStartedResult("workspace_invalid", "configured workspace is no longer the exact canonical directory")
	}
	info, err := os.Stat(canonical)
	if err != nil || !info.IsDir() {
		return notStartedResult("workspace_invalid", "configured workspace is not an existing directory")
	}

	// Workspace must be operator-registered to this exact project, and the
	// canonical target orientation must resolve to the exact request address.
	orientation, err := projectbinding.ResolveOrientation(l.dm, core.OrientationResolveParams{
		AgentID: req.Target, AgentIDSet: true,
		ProjectID: req.ProjectID, ProjectIDSet: true,
	}, tcfg.Workspace, true)
	if err != nil {
		return notStartedResult("orientation_binding_refused", "workspace binding/orientation resolution failed")
	}
	if orientation == nil || !orientation.Success || !orientation.ProjectLive ||
		orientation.ProjectID != req.ProjectID || orientation.Address != req.Address ||
		orientation.AgentID != req.Target {
		return notStartedResult("orientation_binding_refused", "workspace is not registered to the exact project/target/address")
	}

	if err := l.verifyOccupancyFence(req); err != nil {
		return core.ActivationLaunchResult{Diagnostic: prelaunchDiagnostic("occupancy_fence_refused")}, err
	}

	root := filepath.Join(l.stateBase, req.ProjectID, req.Target)
	rt, err := oc.NewRuntime(oc.Config{
		Root:          root,
		OpenCodeBin:   l.opencode,
		Model:         ModelArg(selection),
		AllowedAgents: []string{tcfg.Agent},
		Timeout:       tcfg.Timeout(),
	})
	if err != nil {
		return notStartedResult("runtime_init_failed", "runtime state initialization failed")
	}
	if err := verifyAgentForLaunch(ctx, rt, tcfg.Agent); err != nil {
		return verifyFailureResult(err)
	}
	if ctx.Err() != nil {
		return notStartedResult("cancelled_before_launch", "context cancelled before runtime spawn")
	}
	// Re-check immediately before spawn after the bounded agent verification
	// command. If the occupancy fence was released/changed concurrently, or
	// the operator disarmed/re-armed/edited config after claim, do not launch
	// blind; revalidate the selected pair against the fresh current policy.
	if err := l.verifyOccupancyFence(req); err != nil {
		return core.ActivationLaunchResult{Diagnostic: prelaunchDiagnostic("occupancy_fence_refused")}, err
	}
	freshCfg, fenceErr := l.currentOperatorConfig()
	if fenceErr != nil {
		return notStartedResult("policy_fence_refused", "operator policy fence: "+fenceErr.Error())
	}
	if _, selErr := freshCfg.Policy().ResolveSelection(req.Target, req.SelectedModel, req.SelectedVariant); selErr != nil {
		return notStartedResult("selection_not_approved", "approved model/variant selection is not valid: "+selErr.Error())
	}

	prompt := tcfg.Prompt(req.Target)
	title := "MPM activation " + req.Target
	// The launched OpenCode process serves exactly one verified logical
	// agent, so stamp its canonical orientation as process-level launch
	// context. The wake-context orientation then resolves without an
	// operator prompt, and every child inherits the same exact identity.
	res, launchErr := rt.Launch(ctx, oc.LaunchRequest{
		SessionID: req.NativeSessionID,
		Agent:     tcfg.Agent,
		Workspace: tcfg.Workspace,
		Title:     title,
		Prompt:    prompt,
		Identity: oc.LaunchIdentity{
			AgentID:   orientation.AgentID,
			ProjectID: orientation.ProjectID,
			Address:   orientation.Address,
		},
	})
	if launchErr != nil {
		var le *oc.LaunchError
		if errors.As(launchErr, &le) {
			if le.RunFailure == oc.LaunchStartFailed && !le.StateObserved {
				diag := core.ActivationLaunchDiagnostic{
					FailureClass: "launch_not_started", FailureCode: string(le.RunFailure),
					FailureSource: "opencode_launcher", TimeoutStatus: core.ActivationTimeoutNotConfirmed,
					TimeoutEvidence: "opencode_launcher:" + string(le.RunFailure),
				}
				return core.ActivationLaunchResult{Diagnostic: diag}, notStarted("runtime command could not start")
			}
			// Timeout, cancellation, exit failure or unreadable session
			// report after the command started is ambiguous: preserve the
			// hard barrier and never claim success from a spawned process.
			return core.ActivationLaunchResult{Diagnostic: launchErrorDiagnostic(le)},
				fmt.Errorf("activation launch outcome is ambiguous: %s", le.Error())
		}
		// Launch returns a non-LaunchError only for pre-run verification
		// failures (the run itself failed before spawning did not happen).
		if _, isVerify := launchErrorAsVerify(launchErr); isVerify {
			return verifyFailureResult(launchErr)
		}
		return notStartedResult("runtime_preflight_refused", "runtime pre-launch verification failed")
	}
	if res == nil || res.State == nil {
		return ambiguousResult("runtime_readback_invalid", "runtime produced no session state")
	}
	state := res.State
	if res.SessionID != req.NativeSessionID || state.ID != req.NativeSessionID {
		return ambiguousResult("session_binding_mismatch", "native session id binding mismatch")
	}
	if state.Agent != tcfg.Agent {
		return ambiguousResult("agent_binding_mismatch", "runtime reported a different agent definition")
	}
	if filepath.Clean(state.Location.Directory) != tcfg.Workspace {
		return ambiguousResult("workspace_binding_mismatch", "runtime reported a different workspace directory")
	}
	if !modelMatches(selection.Model, state.Model) {
		return ambiguousResult("model_binding_mismatch", "runtime reported a different model")
	}
	if state.Model.Variant != selection.Variant {
		return ambiguousResult("model_variant_mismatch", "runtime reported a different model variant")
	}
	effectiveModel := state.Model.ID
	if state.Model.ProviderID != "" && effectiveModel != "" {
		effectiveModel = state.Model.ProviderID + "/" + effectiveModel
	}
	effectiveVariant := state.Model.Variant
	switch state.Outcome {
	case "succeeded":
		return core.ActivationLaunchResult{
			State:          core.ActivationLaunchSucceeded,
			EffectiveModel: effectiveModel, EffectiveVariant: effectiveVariant,
		}, nil
	case "failed", "interrupted":
		return core.ActivationLaunchResult{
			State:          core.ActivationLaunchFailed,
			EffectiveModel: effectiveModel, EffectiveVariant: effectiveVariant,
			Diagnostic: core.ActivationLaunchDiagnostic{
				FailureClass: "runtime_reported_failure", FailureCode: state.Outcome,
				FailureSource: "opencode_session_state", TimeoutStatus: core.ActivationTimeoutNotConfirmed,
				TimeoutEvidence: "opencode_session_state:" + state.Outcome,
			},
		}, nil
	case "":
		return ambiguousResult("missing_terminal_outcome", "runtime reported no terminal session outcome")
	default:
		return ambiguousResult("unrecognized_terminal_outcome", "unrecognised runtime session outcome")
	}
}

func (l *Launcher) verifyOccupancyFence(req core.ActivationLaunchRequest) error {
	var n int
	err := l.dm.QueryRowTracked(
		`SELECT COUNT(*) FROM activation_occupancy
		  WHERE id = ? AND project_id = ? AND address = ? AND owner = ?
		    AND native_session_id = ? AND state = 'occupied' AND epoch = ?`,
		req.OccupancyID, req.ProjectID, req.Address, req.Owner,
		req.NativeSessionID, req.OccupancyEpoch,
	).Scan(&n)
	if err != nil || n != 1 {
		return notStarted("exact-owner occupancy fence is not active")
	}
	return nil
}

func modelMatches(want string, got oc.SessionModel) bool {
	if got.ID == "" {
		return false
	}
	if i := strings.Index(want, "/"); i > 0 {
		provider, id := want[:i], want[i+1:]
		return got.ProviderID == provider && got.ID == id
	}
	return got.ID == want
}

func notStarted(detail string) error {
	return fmt.Errorf("%w: %s", core.ErrActivationLaunchNotStarted, detail)
}
