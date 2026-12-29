// Package gateway builds the public MCP server shared by both transports.
//
// Five tools, one handler path, one policy, one backend adapter. A tool
// call is: size-check → strict unmarshal → policy translate → backend call
// → size-check → audit → respond. Anything else is refused. No result is
// returned unless its audit record was written successfully.
package gateway

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/flowbyte-com/mpm-gateway/internal/audit"
	"github.com/flowbyte-com/mpm-gateway/internal/backend"
	"github.com/flowbyte-com/mpm-gateway/internal/config"
	"github.com/flowbyte-com/mpm-gateway/internal/policy"
	"github.com/flowbyte-com/mpm-gateway/internal/remotebash"
	"github.com/flowbyte-com/mpm-gateway/internal/stdiofilter"
)

// backendCaller is the one method the request path needs from the backend.
// *backend.Backend is the production implementation; the interface also lets
// the server's policy/audit/refusal path be exercised with disposable test
// doubles without weakening any production boundary.
type backendCaller interface {
	Call(ctx context.Context, call policy.BackendCall) (interface{}, error)
}

// strictSchema builds a locked-down input schema: exact properties,
// required list, additionalProperties false.
func strictSchema(props map[string]interface{}, required []string) json.RawMessage {
	raw, _ := json.Marshal(map[string]interface{}{
		"type":                 "object",
		"properties":           props,
		"required":             required,
		"additionalProperties": false,
	})
	return raw
}

// ToolDefs advertises the approved operations with strict schemas.
func ToolDefs() []mcp.Tool {
	// Annotations are descriptive metadata for the client, not a security
	// boundary and not a claim that the corpus is physically immutable.
	tools := make([]mcp.Tool, 0, len(policy.Ops))
	for _, op := range policy.Ops {
		ro, no, yes := true, false, true
		switch op.Name {
		case "omega_pigeonhole_read", "omega_pigeonhole_ack",
			"omega_activation_request", "omega_working_context_replace",
			"omega_compaction_dispose":
			// Side-effecting but retry-safe: first-read attribution,
			// idempotent acknowledgement/request/replacement/disposition.
			ro = false
		case "omega_pigeonhole_send", "omega_pigeonhole_reply":
			// Each call mints a new durable message.
			ro, yes = false, false
		case "omega_bash_run":
			// Arbitrary bounded commands may modify or delete files and are
			// not idempotent.
			ro, no, yes = false, true, false
		}
		title := "Institutional knowledge retrieval (logical read scope)"
		if !ro {
			title = "MPM gateway operation (fixed Omega identity)"
		}
		if op.Name == "omega_bash_run" {
			title = "Restricted operator-approved command execution"
		}
		ann := mcp.ToolAnnotation{
			Title:        title,
			ReadOnlyHint: &ro, DestructiveHint: &no,
			IdempotentHint: &yes, OpenWorldHint: &no,
		}
		t := mcp.NewToolWithRawSchema(op.Name, op.Description, strictSchema(op.Props, op.Required))
		t.Annotations = ann
		tools = append(tools, t)
	}
	return tools
}

// Server wires policy, backend, audit, and limits into an MCP server.
type Server struct {
	mcp          *server.MCPServer
	cfg          *config.Config
	be           backendCaller
	audit        *audit.Logger
	remoteBash   *remotebash.Manager
	auditRefused bool
	seq          int64
	bearer       string
}

// auditDestinationOK fails closed when the configured audit destination is
// not the one the logger was opened on, or when it points into the
// production workspace. The pilot must never write its audit trail there.
func auditDestinationOK(cfg *config.Config, log *audit.Logger) bool {
	if cfg == nil || log == nil || cfg.Audit.Path == "" || !filepath.IsAbs(cfg.Audit.Path) {
		return false
	}
	path := filepath.Clean(cfg.Audit.Path)
	if log.Path() != path {
		return false
	}
	prod := filepath.Clean(config.ProductionWorkspace)
	return path != prod && !strings.HasPrefix(path, prod+string(os.PathSeparator))
}

// New builds the gateway server. bearer is the expected HTTP bearer token
// (empty when HTTP is disabled).
func New(cfg *config.Config, be *backend.Backend, log *audit.Logger, bearer string) *Server {
	s := &Server{cfg: cfg, be: be, audit: log, bearer: bearer}
	if cfg != nil {
		s.remoteBash = remotebash.New(cfg.Backend.Workspace, cfg.RemoteBash)
	}
	if !auditDestinationOK(cfg, log) {
		// No usable audit destination: every request must fail closed.
		s.auditRefused = true
	}
	ms := server.NewMCPServer("mpm-gateway", "0.1.0",
		server.WithToolCapabilities(true),
	)
	allowed := map[string]bool{}
	explicit := map[string]bool{}
	if cfg != nil {
		for _, name := range cfg.Operations {
			allowed[name] = true
			explicit[name] = true
		}
	}
	for _, t := range ToolDefs() {
		// Exact-message acknowledgement is an explicit operator opt-in:
		// it is never enabled merely by an empty/permissive baseline list.
		if t.Name == "omega_pigeonhole_ack" && !explicit[t.Name] {
			continue
		}
		if len(allowed) > 0 && !allowed[t.Name] {
			continue
		}
		tool := t
		ms.AddTool(tool, s.handle(tool.Name))
	}
	s.mcp = ms
	return s
}

// MCP exposes the underlying server for both transports.
func (s *Server) MCP() *server.MCPServer { return s.mcp }

const auditFailureMessage = "audit failure: request refused"

func auditFailureResult() (*mcp.CallToolResult, error) {
	return mcp.NewToolResultError(auditFailureMessage), nil
}

func (s *Server) handle(op string) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if s == nil || s.cfg == nil {
			return auditFailureResult()
		}
		start := time.Now()
		reqID := fmt.Sprintf("gw-%d", atomic.AddInt64(&s.seq, 1))
		transport := transportOf(ctx)

		rawArgs, _ := json.Marshal(req.Params.Arguments)
		if len(rawArgs) > s.cfg.Limits.MaxRequestBytes {
			return s.finish(transport, reqID, op, "", "", audit.CategoryRequestTooLarge,
				false, start, len(rawArgs), 0, "", "request too large", "")
		}
		args, ok := req.Params.Arguments.(map[string]interface{})
		if req.Params.Arguments != nil && !ok {
			return s.finish(transport, reqID, op, "", "", audit.CategoryValidationFailed,
				false, start, len(rawArgs), 0, "", "arguments must be an object", "")
		}
		if args == nil {
			args = map[string]interface{}{}
		}
		if err := policy.CheckQueryLength(args, s.cfg.Limits.MaxQueryChars); err != nil {
			return s.finish(transport, reqID, op, "", "", audit.CategoryValidationFailed,
				false, start, len(rawArgs), 0, "", err.Error(), "")
		}
		call, err := policy.ValidateAndTranslate(op, args, s.cfg)
		if err != nil {
			return s.finish(transport, reqID, op, "", "", audit.CategoryValidationFailed,
				false, start, len(rawArgs), 0, "", err.Error(), "")
		}
		if op == "omega_bash_run" {
			return s.handleRemoteBash(ctx, transport, reqID, op, call, rawArgs, start)
		}
		if op == "omega_logs" {
			return s.handleLogs(ctx, transport, reqID, op, call, rawArgs, start)
		}
		res, err := s.be.Call(ctx, call)
		if ctxErr := ctx.Err(); ctxErr != nil {
			// Cancellation recognised at any point wins over a late backend
			// result: no knowledge is delivered. For a mutating operation the
			// call may already have committed, so the outcome is unknown, not
			// a confirmed refusal.
			if mutatingOperation(op) {
				return s.finish(transport, reqID, op, call.Tool, call.Action,
					audit.CategoryBackendOutcomeUnknown, false, start, len(rawArgs), 0, "",
					unknownOutcomeText(op, "request cancelled after dispatch: outcome unknown; "), "")
			}
			return s.finish(transport, reqID, op, call.Tool, call.Action,
				audit.CategoryRefused, false, start, len(rawArgs), 0, "", "request cancelled", "")
		}
		if err != nil {
			if mutatingOperation(op) {
				return s.finish(transport, reqID, op, call.Tool, call.Action, audit.CategoryBackendOutcomeUnknown,
					false, start, len(rawArgs), 0, "", unknownOutcomeText(op, "backend result unknown: the operation may have committed; "), "")
			}
			return s.finish(transport, reqID, op, call.Tool, call.Action, audit.CategoryBackendUnavailable,
				false, start, len(rawArgs), 0, "", "backend unavailable: request refused", "")
		}
		if backendEnvelopeFailed(res) {
			refusal := "backend refused: no durable delivery recorded"
			switch op {
			case "omega_activation_request":
				refusal = "backend refused: activation request not accepted"
			case "omega_activation_status":
				refusal = "backend refused: activation status unavailable or not found"
			case "omega_working_context_read":
				refusal = "backend refused: working context unavailable"
			case "omega_working_context_replace":
				refusal = "backend refused: working context replacement not accepted"
			case "omega_compaction_status":
				refusal = "backend refused: compaction status unavailable"
			case "omega_compaction_dispose":
				refusal = "backend refused: compaction wake disposition not accepted"
			case "omega_logs":
				refusal = "backend refused: logs query refused"
			}
			return s.finish(transport, reqID, op, call.Tool, call.Action, audit.CategoryRefused,
				false, start, len(rawArgs), 0, "", refusal, "")
		}
		messageID := ""
		if op == "omega_pigeonhole_send" || op == "omega_pigeonhole_reply" || op == "omega_pigeonhole_ack" {
			messageID = correspondenceMessageID(res)
		}
		out, err := json.Marshal(map[string]interface{}{
			"success": true, "operation": op,
			"backend_tool": call.Tool, "backend_action": call.Action,
			"result": res,
		})
		if err != nil {
			return s.finish(transport, reqID, op, call.Tool, call.Action, audit.CategoryEncodeFailed,
				false, start, len(rawArgs), 0, "", "result encoding failed", "")
		}
		if len(out) > s.cfg.Limits.MaxResponseBytes {
			return s.finish(transport, reqID, op, call.Tool, call.Action, audit.CategoryResponseTooLarge,
				false, start, len(rawArgs), len(out), "", "response too large: refused (narrow the query)", "")
		}
		return s.finish(transport, reqID, op, call.Tool, call.Action, "",
			true, start, len(rawArgs), len(out), string(out), "", messageID)
	}
}

// unknownOutcomeText names the identity a replay must preserve. Most
// mutating operations key retry safety on idempotency_key; the
// fixed-scope compaction-wake disposition is idempotent by wake_id.
func unknownOutcomeText(op, prefix string) string {
	if op == "omega_compaction_dispose" {
		return prefix + "retry the exact same request with the same wake_id, never a different wake_id"
	}
	if op == "omega_pigeonhole_ack" {
		return prefix + "retry the exact same message_id; acknowledgement is idempotent by message identity, never acknowledge a different message"
	}
	if strings.HasPrefix(prefix, "request cancelled") {
		return prefix + "retry the exact same request with the same idempotency_key; do not mint a new key"
	}
	return prefix + "retry the exact same request with the same idempotency_key, never a new key"
}

// handleRemoteBash executes the gateway-local restricted remote-bash path.
// It never reaches the backend mpm-mcp child and never logs the command,
// output or workspace path; audit remains metadata-only.
func (s *Server) handleRemoteBash(ctx context.Context, transport, reqID, op string, call policy.BackendCall, rawArgs []byte, start time.Time) (*mcp.CallToolResult, error) {
	if s.remoteBash == nil {
		return s.finishWithMode(transport, reqID, op, call.Tool, call.Action, audit.CategoryRefused,
			false, start, len(rawArgs), 0, "", "remote bash unavailable: gateway has no workspace root", "", "")
	}
	ws, _ := call.Params["workspace"].(string)
	cmd, _ := call.Params["command"].(string)
	res, runErr := s.remoteBash.Run(ctx, remotebash.RunRequest{Workspace: ws, Command: cmd})
	mode := res.Mode
	if ctxErr := ctx.Err(); ctxErr != nil {
		return s.finishWithMode(transport, reqID, op, call.Tool, call.Action, audit.CategoryRefused,
			false, start, len(rawArgs), 0, "", "request cancelled", "", mode)
	}
	if runErr != nil || res.Outcome == remotebash.OutcomeRefused {
		reason := res.Reason
		if reason == "" && runErr != nil {
			reason = remotebash.ReasonAuditWrite
		}
		return s.finishWithMode(transport, reqID, op, call.Tool, call.Action, audit.CategoryRefused,
			false, start, len(rawArgs), 0, "", "remote bash refused: "+safeRemoteBashReason(reason), "", mode)
	}
	out, err := json.Marshal(map[string]interface{}{
		"success": true, "operation": op,
		"backend_tool": call.Tool, "backend_action": call.Action,
		"result": res,
	})
	if err != nil {
		return s.finishWithMode(transport, reqID, op, call.Tool, call.Action, audit.CategoryEncodeFailed,
			false, start, len(rawArgs), 0, "", "result encoding failed", "", mode)
	}
	if len(out) > s.cfg.Limits.MaxResponseBytes {
		return s.finishWithMode(transport, reqID, op, call.Tool, call.Action, audit.CategoryResponseTooLarge,
			false, start, len(rawArgs), len(out), "", "response too large: refused", "", mode)
	}
	return s.finishWithMode(transport, reqID, op, call.Tool, call.Action, "",
		true, start, len(rawArgs), len(out), string(out), "", "", mode)
}

// safeRemoteBashReason maps a runner reason onto a bounded refusal token.
func safeRemoteBashReason(reason string) string {
	switch reason {
	case remotebash.ReasonDisabled:
		return "disabled"
	case remotebash.ReasonStateInvalid:
		return "state_invalid"
	case remotebash.ReasonConfigInvalid:
		return "config_invalid"
	case remotebash.ReasonUnconfigured:
		return "unconfigured"
	case remotebash.ReasonWorkspace:
		return "workspace_not_approved"
	case remotebash.ReasonInvalidWorkspace:
		return "invalid_workspace"
	case remotebash.ReasonIdentity:
		return "identity_unavailable"
	case remotebash.ReasonIsolation:
		return "isolation_unavailable"
	case remotebash.ReasonEmptyCommand:
		return "empty_command"
	case remotebash.ReasonCommandTooLong:
		return "command_too_long"
	case remotebash.ReasonAuditAvailable, remotebash.ReasonAuditWrite:
		return "audit_failure"
	case remotebash.ReasonStartFailed, remotebash.ReasonShellUnavailable:
		return "start_failed"
	case remotebash.ReasonLocalAuthority:
		return "local_authority_required"
	case remotebash.ReasonModeChanged:
		return "mode_changed"
	case remotebash.ReasonHomeAccessUnavailable:
		return "home_access_unavailable"
	default:
		return "refused"
	}
}

var correspondenceMessageIDPattern = regexp.MustCompile(`^msg-[0-9a-f]{16}$`)

// mutatingOperation reports whether a backend call can create a durable side
// effect. A transport/backend error or post-dispatch cancellation on such a
// call leaves the outcome unknown: the commit may already have happened.
func mutatingOperation(op string) bool {
	switch op {
	case "omega_pigeonhole_send", "omega_pigeonhole_reply", "omega_pigeonhole_ack", "omega_activation_request",
		"omega_working_context_replace", "omega_compaction_dispose":
		return true
	}
	return false
}

// backendEnvelopeFailed detects a backend tool that returned a structured
// success:false envelope. A mutation must never be reported as delivered when
// the backend recorded no durable write. No backend text is echoed.
func backendEnvelopeFailed(res interface{}) bool {
	r, ok := res.(*mcp.CallToolResult)
	if !ok || r == nil {
		return false
	}
	for _, c := range r.Content {
		t, ok := c.(mcp.TextContent)
		if !ok {
			continue
		}
		var v struct {
			Success *bool `json:"success"`
		}
		if json.Unmarshal([]byte(t.Text), &v) == nil && v.Success != nil && !*v.Success {
			return true
		}
	}
	return false
}

// correspondenceMessageID extracts only the durable backend-issued ID. It
// never reads message bodies, references or caller-supplied fields.
func correspondenceMessageID(res interface{}) string {
	r, ok := res.(*mcp.CallToolResult)
	if !ok || r == nil {
		return ""
	}
	for _, c := range r.Content {
		t, ok := c.(mcp.TextContent)
		if !ok {
			continue
		}
		var v struct {
			MessageID string `json:"message_id"`
		}
		if json.Unmarshal([]byte(t.Text), &v) == nil && correspondenceMessageIDPattern.MatchString(v.MessageID) {
			return v.MessageID
		}
	}
	return ""
}

func outcomeFor(op string, ok bool) string {
	if !ok {
		return ""
	}
	switch op {
	case "omega_pigeonhole_send":
		return audit.OutcomeCorrespondenceSent
	case "omega_pigeonhole_reply":
		return audit.OutcomeCorrespondenceReplied
	case "omega_pigeonhole_read":
		return audit.OutcomeCorrespondenceRead
	case "omega_pigeonhole_ack":
		return audit.OutcomeCorrespondenceAcknowledged
	case "omega_pigeonhole_check":
		return audit.OutcomeCorrespondenceChecked
	case "omega_pigeonhole_address":
		return audit.OutcomeCorrespondenceAddress
	case "omega_activation_request":
		return audit.OutcomeActivationRequested
	case "omega_activation_status":
		return audit.OutcomeActivationStatus
	case "omega_working_context_read":
		return audit.OutcomeWorkingContextRead
	case "omega_working_context_replace":
		return audit.OutcomeWorkingContextReplaced
	case "omega_bash_run":
		return audit.OutcomeRemoteBashRun
	case "omega_compaction_status":
		return audit.OutcomeCompactionStatus
	case "omega_compaction_dispose":
		return audit.OutcomeCompactionDisposed
	case "omega_logs":
		return audit.OutcomeLogsRead
	}
	return ""
}

// finish is the single exit path for every request. It writes the audit
// record first; a success result is only possible when that write succeeded.
// category is an allowlisted audit category, never an error string — raw
// backend text and caller-controlled names/queries never reach the log.
func (s *Server) finish(transport, req, op, tool, action, category string, ok bool, start time.Time, in, out int, success, refusal, messageID string) (*mcp.CallToolResult, error) {
	return s.finishWithMode(transport, req, op, tool, action, category, ok, start, in, out, success, refusal, messageID, "")
}

func (s *Server) finishWithMode(transport, req, op, tool, action, category string, ok bool, start time.Time, in, out int, success, refusal, messageID, mode string) (*mcp.CallToolResult, error) {
	if err := s.recordWithMode(transport, req, op, tool, action, category, ok, start, in, out, messageID, mode); err != nil {
		// Best effort: leave an audit_failed trace if the first write was
		// transiently broken. The request is refused either way.
		_ = s.record(transport, req, op, tool, action, audit.CategoryAuditFailed, false, start, in, out, "")
		return auditFailureResult()
	}
	if ok {
		return mcp.NewToolResultText(success), nil
	}
	return mcp.NewToolResultError(refusal), nil
}

func (s *Server) record(transport, req, op, tool, action, category string, ok bool, start time.Time, in, out int, messageID string) error {
	return s.recordWithMode(transport, req, op, tool, action, category, ok, start, in, out, messageID, "")
}

func (s *Server) recordWithMode(transport, req, op, tool, action, category string, ok bool, start time.Time, in, out int, messageID, mode string) error {
	if s.auditRefused || s.audit == nil {
		return fmt.Errorf("audit unavailable for request %s", req)
	}
	return s.audit.Record(audit.Entry{
		Req: req, Transport: transport, Operation: op,
		BackendTool: tool, BackendAct: action,
		OK: ok, Ms: time.Since(start).Milliseconds(),
		InBytes: in, OutBytes: out, Error: category,
		Outcome: outcomeFor(op, ok), MessageID: messageID, Mode: mode,
	})
}

// ServeStdio runs the loopback-process transport (local trust).
func (s *Server) ServeStdio(ctx context.Context) error {
	// Bounded, strict framing before any MCP JSON decoding. Diagnostics and
	// protocol errors go to stdout only as valid JSON-RPC; startup logs on stderr.
	filtered := stdiofilter.Filter(os.Stdin, os.Stdout, s.cfg.Limits.MaxRequestBytes)
	ss := server.NewStdioServer(s.mcp)
	return ss.Listen(ctx, filtered, os.Stdout)
}

// HTTPHandler returns the Streamable-HTTP handler at /mcp behind bearer
// auth. Non-loopback binding is refused by config validation, not here.
func (s *Server) HTTPHandler() http.Handler {
	mux := http.NewServeMux()
	hs := server.NewStreamableHTTPServer(s.mcp, server.WithEndpointPath("/mcp"))
	mux.Handle("/mcp", s.withBearer(hs))
	return mux
}

func (s *Server) withBearer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.bearer == "" {
			http.Error(w, "http auth not configured", http.StatusInternalServerError)
			return
		}
		got := r.Header.Get("Authorization")
		want := "Bearer " + s.bearer
		if got == "" || subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="mpm-gateway"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r.WithContext(withTransport(r.Context(), "http")))
	})
}

// transportOf reads the transport label stashed in the request context.
func transportOf(ctx context.Context) string {
	if v, ok := ctx.Value(transportKey{}).(string); ok && v != "" {
		return v
	}
	return "stdio"
}

type transportKey struct{}

func withTransport(ctx context.Context, t string) context.Context {
	return context.WithValue(ctx, transportKey{}, t)
}
