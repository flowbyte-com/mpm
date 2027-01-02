// runtime.go — the only code in MPM that talks to OpenCode.
//
// # THE ARCHITECTURAL RULE
//
// This is a TRANSLATOR between MPM assignment state and OpenCode runtime
// state. It does not implement inference, model selection, tool execution
// or a conversation loop — OpenCode owns all of that. What lives here is:
//
//   - which agent definition may be used (and that it exists);
//   - how a session is created or resumed (the caller-minted id);
//   - what the runtime actually did (its own `outcome`, not an inference
//     from the existence of a session);
//   - whether the runtime ran where it was told to.
//
// # NO OPERATING-SYSTEM CONTAINMENT
//
// MPM is an agent orchestration, memory and continuity system. It does not
// create namespaces, mount filesystems, isolate credentials or run an
// inference relay. The process below is an ordinary child of the MPM
// process: it inherits the operator's environment and the runtime's own
// configuration, and the runtime's tool permissions and the deployment
// environment provide whatever isolation the operator wants.
//
// That is deliberate. An agent with the operator's operating-system
// permissions can reach what the operator can reach; MPM does not pretend
// otherwise, and an external container, dedicated user account or virtual
// machine is where that boundary belongs.
//
// THE COMMANDS
//
//	opencode --standalone run --session <id> --agent <a> [--model <m>] \
//	    --title <t> <prompt>
//
//	  `--session <id>` is the idempotency lever: it creates the session
//	  with the CALLER's id if it does not exist, and CONTINUES it if it
//	  does. `session.create` always mints its own id and is not
//	  idempotent, so it is not used.
//
//	opencode --standalone api session.list
//
//	  The read path for the runtime's OWN report: `outcome` (succeeded /
//	  failed), `location.directory`, `agent` and `model`.
//
//	opencode --standalone debug agents
//
//	  The only reliable way to read the agent definitions the runtime
//	  knows. `agent.get` answers 404 even for a known agent, so the debug
//	  surface is what this package uses.
package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// EnvOpenCodeBin names the OpenCode binary the runtime drives.
const EnvOpenCodeBin = "MPM_OPENCODE_BIN"

// Config is one OpenCode integration's fixed configuration.
type Config struct {
	// Root is MPM's own directory for this runtime: the review snapshot
	// and the captured evidence live here. It is NOT a sandbox root; it
	// is MPM state.
	Root string
	// OpenCodeBin is the runtime binary.
	OpenCodeBin string
	// Model is the runtime model identifier, "provider/model". Empty
	// means the framework's own configured default is used.
	Model string
	// RepoPath is the repository a REVIEW examines. Unused by the worker
	// path, whose workspace comes from the launch request.
	RepoPath string
	// AllowedAgents is the explicit allow-list. An agent not in it is
	// refused BEFORE any session is created, regardless of whether the
	// runtime would have failed anyway.
	AllowedAgents []string
	// Timeout bounds one whole launch.
	Timeout time.Duration
	// ReadTimeout bounds one read-only runtime command (session list,
	// agent list, message stream). Zero means the default.
	ReadTimeout time.Duration
}

// LaunchIdentity is the exact process-level orientation identity for one
// single-logical-agent OpenCode process. The runtime writes only the three
// fixed MPM_AGENT_* variables; it is not an arbitrary environment overlay.
type LaunchIdentity struct {
	AgentID   string
	ProjectID string
	Address   string
}

// LaunchRequest is one bounded execution.
type LaunchRequest struct {
	// SessionID is CALLER-MINTED and is what recovery reconciles on.
	SessionID string
	// Agent is an allow-listed agent definition name.
	Agent string
	// Workspace is the authorised worktree, absolute.
	Workspace string
	// Title is a bounded human label for the session.
	Title string
	// Prompt is the bounded objective plus its references.
	Prompt string
	// Identity is the optional exact launch identity stamped into the child
	// as MPM_AGENT_ID, MPM_AGENT_PROJECT and MPM_AGENT_ADDRESS, replacing
	// inherited values of the same names. All three fields must be set
	// together; the zero value stamps nothing.
	Identity LaunchIdentity
}

// SessionState is the runtime's own report about a session.
type SessionState struct {
	ID          string          `json:"id"`
	Agent       string          `json:"agent"`
	Model       SessionModel    `json:"model"`
	Outcome     string          `json:"outcome"`
	Location    SessionLocation `json:"location"`
	Permissions []SessionPerm   `json:"permissions"`
	Time        *SessionTime    `json:"time,omitempty"`
}

// SessionTime is the runtime's own persisted session timing report. Busy is
// set when a run starts and Idle when a run reaches a terminal transition;
// outcome alone is historical and never proves the current run ended.
type SessionTime struct {
	Created  int64  `json:"created"`
	Updated  int64  `json:"updated"`
	Busy     *int64 `json:"busy,omitempty"`
	Idle     *int64 `json:"idle,omitempty"`
	Viewed   *int64 `json:"viewed,omitempty"`
	Archived *int64 `json:"archived,omitempty"`
}

// SessionModel is the model the session actually used.
type SessionModel struct {
	ID         string `json:"id"`
	ProviderID string `json:"providerID"`
	// Variant is the native OpenCode model variant the runtime actually
	// selected (for example "default", "low", "high", "max"). It is
	// reported by the runtime's own session state; MPM never invents it.
	Variant string `json:"variant"`
}

// SessionLocation is where the session ran.
type SessionLocation struct {
	Directory string `json:"directory"`
}

// SessionPerm is one session-level permission override.
type SessionPerm struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
}

// LaunchResult is what one execution actually did.
type LaunchResult struct {
	SessionID  string
	ExitCode   int
	Output     string
	State      *SessionState
	InferredOK bool
}

// LaunchFailureClass is the COMMAND half of a launch failure. It is a
// classification, not a copy of the command's error.
type LaunchFailureClass string

const (
	// LaunchStartFailed says the command could not be started at all.
	LaunchStartFailed LaunchFailureClass = "command_start_failed"
	// LaunchExitFailure says the command started and exited unsuccessfully.
	LaunchExitFailure LaunchFailureClass = "command_exit_failure"
	// LaunchDeadlineExceeded says the command did not finish within its
	// deadline and its process group was terminated.
	LaunchDeadlineExceeded LaunchFailureClass = "command_deadline_exceeded"
	// LaunchCancelled says the CALLER cancelled the run and its process
	// group was terminated.
	LaunchCancelled LaunchFailureClass = "command_cancelled"
)

// InspectFailureClass is the SESSION half of a launch failure.
type InspectFailureClass string

const (
	// InspectNotFound says the runtime does not know the session.
	InspectNotFound InspectFailureClass = "session_not_found"
	// InspectUnavailable says the runtime could not be asked.
	InspectUnavailable InspectFailureClass = "inspection_failed"
)

// LaunchError preserves the SAFE, structured diagnostics of an unsuccessful
// launch: one whose native session state could not be read, or whose command
// was terminated by MPM's deadline or caller cancellation.
//
// IT DELIBERATELY CARRIES NO RAW OUTPUT. stdout and stderr may contain the
// prompt, model output or a credential a misconfigured runtime printed. The
// bytes and their SHA-256 are retained as evidence; the text is not. A
// caller can say WHERE the launch failed without reproducing WHAT it printed.
//
// StateObserved is false unless the runtime actually returned a state.
// InferenceUnknown is true whenever no trustworthy terminal state was
// observed: a failed command does NOT prove the provider was never called.
type LaunchError struct {
	RunFailure       LaunchFailureClass
	ExitCode         int
	InspectFailure   InspectFailureClass
	StateObserved    bool
	InferenceUnknown bool
	OutputBytes      int
	OutputSHA256     string
}

// Error is the bounded, credential-free explanation recorded by the adapter.
func (e *LaunchError) Error() string {
	parts := make([]string, 0, 4)
	switch e.RunFailure {
	case LaunchStartFailed:
		parts = append(parts, "the command could not start")
	case LaunchExitFailure:
		parts = append(parts, fmt.Sprintf("the command exited unsuccessfully (exit %d)", e.ExitCode))
	case LaunchDeadlineExceeded:
		parts = append(parts,
			"the command did not finish within its deadline and its process group was terminated")
	case LaunchCancelled:
		parts = append(parts,
			"the caller cancelled the command and its process group was terminated")
	}
	switch e.InspectFailure {
	case InspectNotFound:
		parts = append(parts, "the native session was not found")
	case InspectUnavailable:
		parts = append(parts, "the native session could not be inspected")
	}
	if !e.StateObserved {
		parts = append(parts, "no session state was observed; inference is unknown")
	} else if e.InferenceUnknown {
		parts = append(parts, "the session state has no terminal outcome; inference is unknown")
	}
	if e.OutputBytes > 0 {
		parts = append(parts, fmt.Sprintf(
			"bounded output %d bytes sha256:%s", e.OutputBytes, e.OutputSHA256))
	}
	if len(parts) == 0 {
		parts = append(parts, "the launch produced no usable session state")
	}
	return "opencode: launch incomplete: " + strings.Join(parts, "; ")
}

// newLaunchError classifies a launch failure without retaining raw output.
// newLaunchError assembles the SAFE launch diagnostic from a child run
// and the inspection outcome. It carries the class, the exit status where
// reliably available, and the bounded-output digest — never the captured
// text.
func newLaunchError(cr *childResult, inspectErr error, res *LaunchResult) *LaunchError {
	le := &LaunchError{ExitCode: cr.exitCode}
	if res != nil {
		le.StateObserved = res.State != nil
		le.InferenceUnknown = res.State == nil || res.State.Outcome == ""
		if cr.combinedBytes > 0 {
			le.OutputBytes = cr.combinedBytes
			le.OutputSHA256 = cr.combinedDigest
		}
	} else {
		le.InferenceUnknown = true
	}
	if class, failed := classifyChild(cr); failed {
		le.RunFailure = class
	}
	if inspectErr != nil {
		if errors.Is(inspectErr, ErrSessionNotFound) {
			le.InspectFailure = InspectNotFound
		} else {
			le.InspectFailure = InspectUnavailable
		}
	}
	return le
}

// ErrSessionNotFound says the runtime has NEVER HEARD of a session.
//
// It is deliberately distinct from "the runtime could not be asked". The
// adapter's recovery depends on the difference: a session the runtime does
// not know is the SAFE case (nothing was created, so reusing the recorded
// id cannot duplicate anything), whereas an unreachable runtime is the
// AMBIGUOUS case and must stop the retry.
var ErrSessionNotFound = errors.New("opencode: the runtime does not know that session")

// Runtime is the real OpenCode boundary.
type Runtime struct {
	cfg Config
	Now func() time.Time
}

// NewRuntime validates and returns a Runtime.
func NewRuntime(cfg Config) (*Runtime, error) {
	if cfg.Root == "" || cfg.OpenCodeBin == "" {
		return nil, errors.New("opencode: the runtime needs a state directory and a binary")
	}
	if len(cfg.AllowedAgents) == 0 {
		return nil, errors.New("opencode: the runtime has an empty agent allow-list")
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 30 * time.Minute
	}
	if cfg.ReadTimeout <= 0 {
		cfg.ReadTimeout = defaultReadTimeout
	}
	if err := os.MkdirAll(cfg.Root, 0o700); err != nil {
		return nil, fmt.Errorf("opencode: create the runtime's state directory: %w", err)
	}
	return &Runtime{cfg: cfg, Now: func() time.Time { return time.Now().UTC() }}, nil
}

// Config returns the runtime's configuration.
func (r *Runtime) Config() Config { return r.cfg }

// AgentAllowed reports whether the name is on the explicit allow-list.
//
// This is checked BEFORE a session exists. The measured host behaviour is a
// RUNTIME failure (`AgentNotFoundError`) rather than a create-time refusal,
// so relying on the host would mean creating a session — and burning a run
// — before learning the name was wrong.
func (r *Runtime) AgentAllowed(name string) bool {
	for _, a := range r.cfg.AllowedAgents {
		if a == name {
			return true
		}
	}
	return false
}

// VerifyAgent proves the runtime knows the definition.
//
// THE PERMISSIONS ARE THE FRAMEWORK'S. MPM used to reject a definition whose
// resolved permissions re-opened execution or egress, because the contained
// worker's sandbox was MPM's own and the check was part of that boundary.
// Without that boundary the definition, its permissions and the operator's
// framework configuration are the authority — MPM asking the runtime for an
// effective permission set and overriding it would be exactly the kind of
// application-level substitute for operating-system privilege separation
// this design rejects.
//
// Existence is still checked, because a missing definition would otherwise
// fail AFTER the attempt was recorded, and an operator cannot act on that.
//
// Every failure is an *AgentVerifyError so callers can distinguish a genuine
// missing definition from a failed verification command without inspecting
// raw runtime output.
func (r *Runtime) VerifyAgent(ctx context.Context, name string) error {
	if !r.AgentAllowed(name) {
		return &AgentVerifyError{Class: VerifyAgentNotAllowed, Agent: name}
	}
	agents, err := r.listAgents(ctx)
	if err != nil {
		return classifyVerifyError(name, err)
	}
	for i := range agents {
		if agents[i].ID == name {
			return nil
		}
	}
	return &AgentVerifyError{Class: VerifyAgentMissing, Agent: name}
}

// AgentVerifyFailureClass is the bounded classification of a VerifyAgent
// refusal. It never carries captured runtime output.
type AgentVerifyFailureClass string

const (
	// VerifyAgentNotAllowed says the requested name is not on the runtime's
	// explicit allow-list.
	VerifyAgentNotAllowed AgentVerifyFailureClass = "agent_not_allowed"
	// VerifyAgentMissing says the runtime listed its definitions successfully
	// and the requested name was genuinely absent.
	VerifyAgentMissing AgentVerifyFailureClass = "agent_missing"
	// VerifyCheckStartFailed says the read-only verification command could
	// not be started at all.
	VerifyCheckStartFailed AgentVerifyFailureClass = "check_start_failed"
	// VerifyCheckExitFailure says the verification command started and
	// exited unsuccessfully.
	VerifyCheckExitFailure AgentVerifyFailureClass = "check_exit_failure"
	// VerifyCheckTimeout says the verification command exceeded its bounded
	// read deadline and its process group was terminated.
	VerifyCheckTimeout AgentVerifyFailureClass = "check_timeout"
	// VerifyCheckCancelled says the caller cancelled the verification.
	VerifyCheckCancelled AgentVerifyFailureClass = "check_cancelled"
	// VerifyCheckParseFailed says the verification command exited normally
	// but its agent list could not be parsed.
	VerifyCheckParseFailed AgentVerifyFailureClass = "check_parse_failed"
	// VerifyCheckFailed is the bounded fallback for an unclassified
	// verification failure.
	VerifyCheckFailed AgentVerifyFailureClass = "check_failed"
)

// AgentVerifyError is the SAFE classification of a VerifyAgent failure.
// It carries only bounded metadata (class, exit status and output digest) —
// never the captured text.
type AgentVerifyError struct {
	Class        AgentVerifyFailureClass
	Agent        string
	ExitCode     int
	OutputBytes  int
	OutputSHA256 string
	// Err is the underlying safe error chain, when one exists.
	Err error
}

// Transient reports whether one bounded retry of the read-only verification
// is safe and may recover. A genuine missing agent, an allow-list refusal and
// caller cancellation are never transient.
func (e *AgentVerifyError) Transient() bool {
	if e == nil {
		return false
	}
	switch e.Class {
	case VerifyCheckStartFailed, VerifyCheckExitFailure, VerifyCheckTimeout, VerifyCheckParseFailed, VerifyCheckFailed:
		return true
	default:
		return false
	}
}

func (e *AgentVerifyError) Error() string {
	if e == nil {
		return "opencode: agent verification failed"
	}
	var b strings.Builder
	b.WriteString("opencode: verify agent ")
	if e.Agent != "" {
		b.WriteString(fmt.Sprintf("%q", e.Agent))
		b.WriteString(" ")
	}
	switch e.Class {
	case VerifyAgentNotAllowed:
		b.WriteString("refused: agent is not on the allow-list")
	case VerifyAgentMissing:
		b.WriteString("refused: the runtime does not know that agent definition")
	case VerifyCheckStartFailed:
		b.WriteString("check failed: the verification command could not start")
	case VerifyCheckExitFailure:
		b.WriteString("check failed: the verification command exited unsuccessfully")
	case VerifyCheckTimeout:
		b.WriteString("check failed: the verification command exceeded its read deadline")
	case VerifyCheckCancelled:
		b.WriteString("check failed: the verification command was cancelled")
	case VerifyCheckParseFailed:
		b.WriteString("check failed: the verification command returned an unparseable agent list")
	default:
		b.WriteString("check failed: the verification command failed")
	}
	if e.Class == VerifyCheckExitFailure || e.ExitCode != 0 {
		b.WriteString(fmt.Sprintf(" (exit %d)", e.ExitCode))
	}
	if e.OutputBytes > 0 {
		b.WriteString(fmt.Sprintf(" (%d bytes sha256:%s)", e.OutputBytes, e.OutputSHA256))
	}
	return b.String()
}

// Unwrap preserves any underlying safe classification error.
func (e *AgentVerifyError) Unwrap() error { return e.Err }

// agentListParseError marks a bounded parse failure of the agent list so it
// is distinguishable from a failed read command. It never retains the raw
// response text.
type agentListParseError struct {
	err    error
	bytes  int
	digest string
}

func (e *agentListParseError) Error() string {
	msg := "opencode: parse the agent definitions"
	if e.bytes > 0 {
		msg += fmt.Sprintf(" (%d bytes sha256:%s)", e.bytes, e.digest)
	}
	if e.err != nil {
		msg += ": " + e.err.Error()
	}
	return msg
}

func (e *agentListParseError) Unwrap() error { return e.err }

func classifyVerifyError(agent string, err error) *AgentVerifyError {
	ave := &AgentVerifyError{Agent: agent, Class: VerifyCheckFailed, Err: err}
	var parseErr *agentListParseError
	if errors.As(err, &parseErr) {
		ave.Class = VerifyCheckParseFailed
		ave.OutputBytes = parseErr.bytes
		ave.OutputSHA256 = parseErr.digest
		return ave
	}
	var rce *readCommandError
	if errors.As(err, &rce) {
		switch rce.class {
		case LaunchStartFailed:
			ave.Class = VerifyCheckStartFailed
		case LaunchExitFailure:
			ave.Class = VerifyCheckExitFailure
			ave.ExitCode = rce.exitCode
		case LaunchDeadlineExceeded:
			ave.Class = VerifyCheckTimeout
		case LaunchCancelled:
			ave.Class = VerifyCheckCancelled
		default:
			ave.Class = VerifyCheckFailed
		}
		ave.OutputBytes = rce.outputBytes
		ave.OutputSHA256 = rce.outputDigest
	}
	return ave
}

type agentInfo struct {
	ID          string        `json:"id"`
	Mode        string        `json:"mode"`
	Permissions []SessionPerm `json:"permissions"`
}

func (r *Runtime) listAgents(ctx context.Context) ([]agentInfo, error) {
	out, err := r.runRead(ctx, r.cfg.OpenCodeBin, "--standalone", "debug", "agents")
	if err != nil {
		return nil, fmt.Errorf("opencode: list the agent definitions: %w", err)
	}
	var agents []agentInfo
	if err := json.Unmarshal([]byte(out), &agents); err != nil {
		return nil, &agentListParseError{err: err, bytes: len(out), digest: digestOf(out)}
	}
	return agents, nil
}

// Launch runs the objective and returns what the runtime reported. It NEVER
// derives success from the existence of a session.
//
// The process is an ordinary child of MPM: it runs in the authorised
// workspace, under the operator's environment, with the runtime's own
// configuration and credentials. No namespace, mount or relay is involved.
func (r *Runtime) Launch(ctx context.Context, req LaunchRequest) (*LaunchResult, error) {
	if req.SessionID == "" {
		return nil, errors.New("opencode: a launch needs a caller-minted session id")
	}
	if !r.AgentAllowed(req.Agent) {
		return nil, fmt.Errorf("opencode: agent %q is not on the allow-list", req.Agent)
	}
	if !filepath.IsAbs(req.Workspace) {
		return nil, fmt.Errorf("opencode: the workspace must be absolute, got %q", req.Workspace)
	}
	launchEnv, envErr := launchEnvForIdentity(req.Identity)
	if envErr != nil {
		return nil, envErr
	}

	// The definition must exist before anything is recorded against it.
	if err := r.VerifyAgent(ctx, req.Agent); err != nil {
		return nil, err
	}

	argv := []string{
		"--standalone", "run",
		"--session", req.SessionID,
		"--agent", req.Agent,
	}
	if r.cfg.Model != "" {
		argv = append(argv, "--model", r.cfg.Model)
	}
	argv = append(argv, "--title", req.Title, req.Prompt)

	// ONE shared subprocess lifecycle: deadline, cancellation that
	// terminates the owned process group, bounded capture, reaping.
	cr, cerr := runChild(ctx, childConfig{
		bin:     r.cfg.OpenCodeBin,
		args:    argv,
		dir:     req.Workspace,
		timeout: r.cfg.Timeout,
		env:     launchEnv,
	})
	if cerr != nil {
		return nil, cerr
	}
	res := &LaunchResult{
		SessionID: req.SessionID,
		// The combined capture is what the digest covers; it is the same
		// material the old single buffer held.
		Output: cr.stdout + cr.stderr,
	}
	if cr.started {
		res.ExitCode = cr.exitCode
	}
	if cr.waitErr != nil {
		res.InferredOK = false
	}

	// The runtime's own report is authoritative. A session that exists
	// proves nothing; its `outcome` does.
	state, inspectErr := r.Inspect(ctx, req.SessionID)
	if inspectErr != nil {
		res.InferredOK = false
		// THE FAILURE IS NOT DISCARDED. The command may have failed, the
		// inspection may have failed, or both — and the raw output may
		// contain anything. Preserve the CLASSIFICATION, exit code and
		// bounded-output digest, never the text.
		return res, newLaunchError(cr, inspectErr, res)
	}
	if state == nil {
		res.InferredOK = false
		return res, newLaunchError(cr,
			errors.New("the runtime returned no state"), res)
	}
	res.State = state
	res.InferredOK = state.Outcome == "succeeded"

	// AN MPM TERMINATION IS NEVER DISCARDED WHEN A STATE IS OBSERVABLE.
	// The process group was terminated because the run's own deadline or
	// the caller's cancellation fired; a session report read back after
	// the kill (even "succeeded") is not launch success. Preserve the
	// termination cause alongside the observed state.
	if cr.terminated {
		res.InferredOK = false
		return res, newLaunchError(cr, nil, res)
	}

	// A non-termination COMMAND FAILURE WITH A RECORDED TERMINAL STATE IS
	// NOT A LAUNCH FAILURE: the runtime's own report is authoritative, and
	// the adapter records what it said. It is also not a success unless the
	// state says so.
	return res, nil
}

// Inspect reads a session's OWN report.
func (r *Runtime) Inspect(ctx context.Context, sessionID string) (*SessionState, error) {
	out, err := r.runRead(ctx, r.cfg.OpenCodeBin, "--standalone", "api", "session.list")
	if err != nil {
		return nil, err
	}
	return parseSessionList(out, sessionID)
}

// Inspector is a READ-ONLY exact-session observer. It has no launch or
// review path: only the runtime's session.get report for one exact session
// id can be read. This is the narrow observation path occupancy
// reconciliation uses; it does not enumerate or paginate session lists.
type Inspector struct {
	bin     string
	dir     string
	timeout time.Duration
}

// NewInspector builds a read-only inspector bound to an explicit binary and
// an EXISTING working directory. It never creates the directory and cannot
// launch, verify or review an agent.
func NewInspector(bin, dir string, timeout time.Duration) (*Inspector, error) {
	if bin == "" {
		return nil, errors.New("opencode: an inspector needs a binary")
	}
	if dir == "" {
		return nil, errors.New("opencode: an inspector needs a working directory")
	}
	info, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("opencode: inspector directory %q: %w", dir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("opencode: inspector directory %q is not a directory", dir)
	}
	if timeout <= 0 {
		timeout = defaultReadTimeout
	}
	return &Inspector{bin: bin, dir: dir, timeout: timeout}, nil
}

// GetSession reads the runtime's exact report for one session id through
// session.get. Absence is reported ONLY when the runtime returns the
// documented SessionNotFoundError for the exact requested id. Every other
// non-success or malformed response is an inspection failure (unknown),
// never absence.
func (i *Inspector) GetSession(ctx context.Context, sessionID string) (*SessionState, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, errors.New("opencode: an inspection needs a session id")
	}
	cr, cerr := runChild(ctx, childConfig{
		bin:     i.bin,
		args:    []string{"--standalone", "api", "session.get", "--param", "sessionID=" + sessionID},
		dir:     i.dir,
		timeout: i.timeout,
	})
	if cerr != nil {
		return nil, cerr
	}
	if cr.waitErr != nil {
		// A classified API response is only usable when the read command ran
		// to a normal exit; a terminated/timed-out child is an observation
		// failure even if it printed a not-found body first.
		if cr.started && !cr.terminated && parseSessionNotFound(cr.stdout, sessionID) {
			return nil, fmt.Errorf("%w: %q", ErrSessionNotFound, sessionID)
		}
		return nil, newReadCommandError(cr, i.bin)
	}
	return parseSessionGet(cr.stdout, sessionID)
}

// parseSessionGet reads {"data": Session.Info} from the exact-session
// endpoint. A missing/ambiguous envelope or a mismatched id is an
// observation failure, never absence.
func parseSessionGet(out, sessionID string) (*SessionState, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, errors.New("opencode: an inspection needs a session id")
	}
	var env struct {
		Data *SessionState `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		return nil, fmt.Errorf("opencode: parse session report: %w", err)
	}
	if env.Data == nil {
		return nil, errors.New("opencode: parse session report: response has no data object")
	}
	if env.Data.ID != sessionID {
		return nil, fmt.Errorf("opencode: session report id %q does not match requested %q", env.Data.ID, sessionID)
	}
	return env.Data, nil
}

// parseSessionNotFound accepts only the documented 404 SessionNotFoundError
// body for the exact requested id. Missing metadata, a different tag/id, or
// trailing data is not absence evidence.
func parseSessionNotFound(out, sessionID string) bool {
	if strings.TrimSpace(sessionID) == "" {
		return false
	}
	var doc struct {
		Tag       string `json:"_tag"`
		SessionID string `json:"sessionID"`
		Message   string `json:"message"`
	}
	dec := json.NewDecoder(strings.NewReader(out))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return false
	}
	var trailing interface{}
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return false
	}
	return doc.Tag == "SessionNotFoundError" && doc.SessionID == sessionID && doc.Message != ""
}

// parseSessionList reads the runtime's own session report. A response that
// does not explicitly carry a data array is NOT evidence that a session is
// absent: missing metadata is an observation failure, never a deletion
// signal. Duplicate entries for one id are likewise ambiguous and refused.
func parseSessionList(out, sessionID string) (*SessionState, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, errors.New("opencode: an inspection needs a session id")
	}
	var env struct {
		Data *[]SessionState `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		return nil, fmt.Errorf("opencode: parse the session list: %w", err)
	}
	if env.Data == nil {
		return nil, errors.New("opencode: parse the session list: response has no data array")
	}
	var found *SessionState
	for i := range *env.Data {
		if (*env.Data)[i].ID != sessionID {
			continue
		}
		if found != nil {
			return nil, fmt.Errorf("opencode: session %q appears more than once in the session list; observation ambiguous", sessionID)
		}
		state := (*env.Data)[i]
		found = &state
	}
	if found == nil {
		return nil, fmt.Errorf("%w: %q", ErrSessionNotFound, sessionID)
	}
	return found, nil
}

// readTimeout is the bounded deadline for one read command.
func (r *Runtime) readTimeout() time.Duration {
	if r.cfg.ReadTimeout <= 0 {
		return defaultReadTimeout
	}
	return r.cfg.ReadTimeout
}

// runRead runs one read-only runtime command with MPM's own working
// directory and the framework's environment.
//
// The command is BOUNDED (its own deadline, and any earlier caller
// cancellation) and its failure is SAFE: the classification, the exit
// status and a digest — never the captured text, which may contain
// anything the framework printed, including credentials.
func (r *Runtime) runRead(ctx context.Context, bin string, args ...string) (string, error) {
	return runReadChild(ctx, bin, r.cfg.Root, r.readTimeout(), args...)
}

// runReadChild is the shared bounded read command used by both the full
// Runtime and the read-only Inspector.
func runReadChild(ctx context.Context, bin, dir string, timeout time.Duration, args ...string) (string, error) {
	cr, cerr := runChild(ctx, childConfig{
		bin:     bin,
		args:    args,
		dir:     dir,
		timeout: timeout,
	})
	if cerr != nil {
		return "", cerr
	}
	if cr.waitErr != nil {
		return "", newReadCommandError(cr, bin)
	}
	return cr.stdout, nil
}
