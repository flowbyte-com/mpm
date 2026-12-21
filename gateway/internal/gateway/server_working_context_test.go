package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/flowbyte-com/mpm-gateway/internal/audit"
	"github.com/flowbyte-com/mpm-gateway/internal/config"
	"github.com/flowbyte-com/mpm-gateway/internal/policy"
)

type workingContextFakeBackend struct {
	mu    sync.Mutex
	calls []policy.BackendCall
	fn    func(context.Context, policy.BackendCall) (interface{}, error)
}

func (f *workingContextFakeBackend) Call(ctx context.Context, call policy.BackendCall) (interface{}, error) {
	f.mu.Lock()
	f.calls = append(f.calls, call)
	fn := f.fn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, call)
	}
	return mcp.NewToolResultText(`{"success":true}`), nil
}

func (f *workingContextFakeBackend) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func workingContextServer(t *testing.T, be *workingContextFakeBackend) (*Server, string) {
	t.Helper()
	return workingContextServerWithOps(t, be, []string{"omega_working_context_read", "omega_working_context_replace"})
}

func workingContextServerWithOps(t *testing.T, be *workingContextFakeBackend, ops []string) (*Server, string) {
	t.Helper()
	return workingContextServerWithOpsAndMutate(t, be, ops, nil)
}

func workingContextServerWithOpsAndMutate(t *testing.T, be *workingContextFakeBackend, ops []string, mutate func(*config.Config)) (*Server, string) {
	t.Helper()
	root := t.TempDir()
	auditPath := filepath.Join(root, "audit.log")
	cfg := &config.Config{
		Mode:           config.ModeSyntheticPilot,
		Identity:       config.Identity{AgentID: "omega", ProjectID: "cpj-f2fe1ca0fc4475d6", Address: "omega"},
		Operations:     ops,
		Correspondence: config.Correspondence{AllowedRecipients: []string{"charlie", "alpha"}},
		Limits: config.Limits{
			MaxQueryChars: 300, DefaultLimit: 10, MaxLimit: 25,
			MaxRequestBytes: 8192, MaxResponseBytes: 32768,
			BackendTimeoutMs: 30000, MaxConcurrency: 8,
		},
		Audit: config.Audit{Path: auditPath},
		Backend: config.Backend{
			Workspace: root, PilotRoot: root, DBPath: filepath.Join(root, "src/db/mpm.db"),
			SessionID: "gw-wc-test",
		},
		Isolation: config.Isolation{Backend: "bubblewrap"},
	}
	if mutate != nil {
		mutate(cfg)
	}
	log, err := audit.Open(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })
	s := New(cfg, nil, log, "")
	s.be = be
	return s, auditPath
}

func workingContextCall(t *testing.T, s *Server, op string, args map[string]interface{}) *mcp.CallToolResult {
	t.Helper()
	h := s.handle(op)
	res, err := h(context.Background(), mcp.CallToolRequest{Params: mcp.CallToolParams{Name: op, Arguments: args}})
	if err != nil {
		t.Fatalf("handle %s: %v", op, err)
	}
	return res
}

func workingContextResultText(res *mcp.CallToolResult) string {
	var sb strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(mcp.TextContent); ok {
			sb.WriteString(tc.Text)
		}
	}
	return sb.String()
}

func workingContextAuditEntries(t *testing.T, path string) []audit.Entry {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var entries []audit.Entry
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var e audit.Entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("audit line %q: %v", line, err)
		}
		entries = append(entries, e)
	}
	return entries
}

func TestWorkingContextGatewayAuditIsMetadataOnlyAndRefusalsFailClosed(t *testing.T) {
	be := &workingContextFakeBackend{fn: func(_ context.Context, call policy.BackendCall) (interface{}, error) {
		switch call.Action {
		case "read":
			return mcp.NewToolResultText(`{"success":true,"checkpoint":{"objective":"SECRET-READ-OBJECTIVE-XYZ"}}`), nil
		case "replace":
			return mcp.NewToolResultText(`{"success":true,"checkpoint_id":"ck-0123456789abcdef","duplicate":false}`), nil
		default:
			return mcp.NewToolResultText(`{"success":false,"reason":"unexpected"}`), nil
		}
	}}
	s, auditPath := workingContextServer(t, be)

	readRes := workingContextCall(t, s, "omega_working_context_read", map[string]interface{}{})
	if readRes.IsError {
		t.Fatalf("read refused: %s", workingContextResultText(readRes))
	}
	if be.count() != 1 || be.calls[0].Tool != "mpm_continuity" || be.calls[0].Action != "read" {
		t.Fatalf("read backend call = %+v", be.calls)
	}
	if be.calls[0].Params["project_id"] != "cpj-f2fe1ca0fc4475d6" || be.calls[0].Params["agent_id"] != "omega" {
		t.Fatalf("read identity params = %+v", be.calls[0].Params)
	}

	secretObjective := "SECRET-OBJECTIVE-XYZ"
	secretBody := "SECRET-BODY-XYZ"
	secretKey := "SECRET-IDEM-KEY-XYZ"
	replaceArgs := map[string]interface{}{
		"expected_revision": float64(0),
		"idempotency_key":   secretKey,
		"objective":         secretObjective,
		"verified_baseline": []interface{}{"baseline"},
		"active_commissions": []interface{}{map[string]interface{}{
			"status": "pending_send", "idempotency_key": secretKey, "target": "alpha",
			"subject": "GO", "body": secretBody,
		}},
		"next_actions": []interface{}{"next"},
	}
	repRes := workingContextCall(t, s, "omega_working_context_replace", replaceArgs)
	if repRes.IsError {
		t.Fatalf("replace refused: %s", workingContextResultText(repRes))
	}
	if be.count() != 2 || be.calls[1].Action != "replace" {
		t.Fatalf("replace backend call count=%d calls=%+v", be.count(), be.calls)
	}

	entries := workingContextAuditEntries(t, auditPath)
	if len(entries) != 2 {
		t.Fatalf("audit entries = %d, want 2", len(entries))
	}
	if entries[0].Operation != "omega_working_context_read" || !entries[0].OK || entries[0].Outcome != audit.OutcomeWorkingContextRead {
		t.Fatalf("read audit = %+v", entries[0])
	}
	if entries[1].Operation != "omega_working_context_replace" || !entries[1].OK || entries[1].Outcome != audit.OutcomeWorkingContextReplaced {
		t.Fatalf("replace audit = %+v", entries[1])
	}
	rawAudit, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"SECRET-READ-OBJECTIVE-XYZ", secretObjective, secretBody, secretKey, "ck-0123456789abcdef"} {
		if strings.Contains(string(rawAudit), secret) {
			t.Fatalf("gateway audit leaked context metadata/content %q: %s", secret, rawAudit)
		}
	}

	// Backend structured refusal becomes a bounded gateway refusal and the
	// backend message/context is neither echoed nor logged.
	be.fn = func(_ context.Context, _ policy.BackendCall) (interface{}, error) {
		return mcp.NewToolResultText(`{"success":false,"reason":"revision_conflict","detail":"SECRET-BACKEND-DETAIL"}`), nil
	}
	refused := workingContextCall(t, s, "omega_working_context_replace", replaceArgs)
	if !refused.IsError {
		t.Fatal("backend success:false was reported as success")
	}
	refusedText := workingContextResultText(refused)
	if !strings.Contains(refusedText, "working context replacement not accepted") || strings.Contains(refusedText, "SECRET-BACKEND-DETAIL") {
		t.Fatalf("bounded refusal = %q", refusedText)
	}
	entries = workingContextAuditEntries(t, auditPath)
	last := entries[len(entries)-1]
	if last.OK || last.Error != audit.CategoryRefused || last.Outcome != "" {
		t.Fatalf("refusal audit = %+v", last)
	}
	if strings.Contains(string(mustRead(t, auditPath)), "SECRET-BACKEND-DETAIL") {
		t.Fatal("gateway audit leaked raw backend refusal detail")
	}

	// Policy validation refusal never reaches the backend.
	before := be.count()
	bad := map[string]interface{}{"expected_revision": float64(0), "idempotency_key": "k", "objective": "o", "project_id": "cpj-0000000000000000"}
	badRes := workingContextCall(t, s, "omega_working_context_replace", bad)
	if !badRes.IsError || be.count() != before {
		t.Fatalf("override refusal: isError=%v calls=%d", badRes.IsError, be.count())
	}
	entries = workingContextAuditEntries(t, auditPath)
	last = entries[len(entries)-1]
	if last.OK || last.Error != audit.CategoryValidationFailed || last.Outcome != "" {
		t.Fatalf("validation audit = %+v", last)
	}

	// Oversize request (transport bound) and oversize content (semantic bound)
	// fail closed with no truncation and no backend call.
	oversizeRequest := map[string]interface{}{
		"expected_revision": float64(0), "idempotency_key": "k", "objective": strings.Repeat("o", 9000),
	}
	before = be.count()
	tooLarge := workingContextCall(t, s, "omega_working_context_replace", oversizeRequest)
	if !tooLarge.IsError || be.count() != before {
		t.Fatalf("oversize request accepted or reached backend")
	}
	entries = workingContextAuditEntries(t, auditPath)
	last = entries[len(entries)-1]
	if last.OK || last.Error != audit.CategoryRequestTooLarge {
		t.Fatalf("request-too-large audit = %+v", last)
	}

	items := make([]interface{}, 12)
	for i := range items {
		items[i] = strings.Repeat("x", 400)
	}
	oversizeContent := map[string]interface{}{
		"expected_revision": float64(0), "idempotency_key": "k", "objective": "o", "verified_baseline": items,
	}
	before = be.count()
	tooLarge = workingContextCall(t, s, "omega_working_context_replace", oversizeContent)
	if !tooLarge.IsError || be.count() != before {
		t.Fatalf("oversize content accepted or reached backend")
	}
	entries = workingContextAuditEntries(t, auditPath)
	last = entries[len(entries)-1]
	if last.OK || last.Error != audit.CategoryValidationFailed {
		t.Fatalf("oversize-content audit = %+v", last)
	}

	// Oversize backend result is refused, never truncated/delivered.
	be.fn = func(_ context.Context, _ policy.BackendCall) (interface{}, error) {
		return mcp.NewToolResultText(`{"success":true,"blob":"` + strings.Repeat("z", 40000) + `"}`), nil
	}
	hugeRes := workingContextCall(t, s, "omega_working_context_read", map[string]interface{}{})
	if !hugeRes.IsError {
		t.Fatal("oversize backend response delivered")
	}
	entries = workingContextAuditEntries(t, auditPath)
	last = entries[len(entries)-1]
	if last.OK || last.Error != audit.CategoryResponseTooLarge {
		t.Fatalf("response-too-large audit = %+v", last)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestWorkingContextToolSchemasStrictAndAnnotated(t *testing.T) {
	defs := ToolDefs()
	byName := map[string]mcp.Tool{}
	for _, d := range defs {
		byName[d.Name] = d
	}
	read, ok := byName["omega_working_context_read"]
	if !ok {
		t.Fatal("read op missing from ToolDefs")
	}
	replace, ok := byName["omega_working_context_replace"]
	if !ok {
		t.Fatal("replace op missing from ToolDefs")
	}
	if read.Annotations.ReadOnlyHint == nil || !*read.Annotations.ReadOnlyHint {
		t.Fatal("read op must be annotated read-only")
	}
	if replace.Annotations.ReadOnlyHint == nil || *replace.Annotations.ReadOnlyHint {
		t.Fatal("replace op must not be annotated read-only")
	}
	if replace.Annotations.DestructiveHint == nil || *replace.Annotations.DestructiveHint {
		t.Fatal("replace is append-only and must not be annotated destructive")
	}
	if replace.Annotations.IdempotentHint == nil || !*replace.Annotations.IdempotentHint {
		t.Fatal("replace is idempotent-retry-safe and must be annotated idempotent")
	}

	var readSchema map[string]interface{}
	if err := json.Unmarshal(read.RawInputSchema, &readSchema); err != nil {
		t.Fatal(err)
	}
	if readSchema["additionalProperties"] != false {
		t.Fatalf("read schema not strict: %v", readSchema)
	}
	var replaceSchema map[string]interface{}
	if err := json.Unmarshal(replace.RawInputSchema, &replaceSchema); err != nil {
		t.Fatal(err)
	}
	if replaceSchema["additionalProperties"] != false {
		t.Fatalf("replace schema not strict: %v", replaceSchema)
	}
	props, _ := replaceSchema["properties"].(map[string]interface{})
	for _, key := range []string{"expected_revision", "idempotency_key", "objective", "verified_baseline", "active_commissions", "next_actions", "authority_references", "blockers", "evidence_references", "hypotheses"} {
		if _, ok := props[key]; !ok {
			t.Errorf("replace schema missing %q", key)
		}
	}
	for _, forbidden := range []string{"project_id", "agent_id", "thread_id", "focus", "address"} {
		if _, ok := props[forbidden]; ok {
			t.Errorf("replace schema exposes caller identity/thread field %q", forbidden)
		}
	}
	// No write authority beyond the two fixed-name operations.
	if len(defs) != len(policy.Ops) {
		t.Fatalf("ToolDefs len=%d policy.Ops len=%d", len(defs), len(policy.Ops))
	}
}

func TestWorkingContextAuditOutcomesAllowlisted(t *testing.T) {
	if outcomeFor("omega_working_context_read", false) != "" || outcomeFor("omega_working_context_replace", false) != "" {
		t.Fatal("refused continuity operation recorded a success outcome")
	}
	if got := outcomeFor("omega_working_context_read", true); got != audit.OutcomeWorkingContextRead {
		t.Fatalf("read outcome = %q", got)
	}
	if got := outcomeFor("omega_working_context_replace", true); got != audit.OutcomeWorkingContextReplaced {
		t.Fatalf("replace outcome = %q", got)
	}
}

func TestMutatingBackendFailureIsUnknownOutcomeNotRefusal(t *testing.T) {
	be := &workingContextFakeBackend{fn: func(_ context.Context, _ policy.BackendCall) (interface{}, error) {
		return nil, errors.New("simulated transport loss after dispatch")
	}}
	s, auditPath := workingContextServerWithOps(t, be, []string{
		"omega_working_context_read", "omega_working_context_replace",
		"omega_pigeonhole_send", "omega_pigeonhole_reply", "omega_activation_request",
	})

	replaceArgs := map[string]interface{}{
		"expected_revision": float64(0), "idempotency_key": "wc-unknown-1",
		"objective": "objective",
	}
	cases := []struct {
		op   string
		args map[string]interface{}
	}{
		{"omega_working_context_replace", replaceArgs},
		{"omega_pigeonhole_send", map[string]interface{}{
			"recipient": "charlie", "subject": "s", "body": "b", "idempotency_key": "send-unknown-1",
		}},
		{"omega_pigeonhole_reply", map[string]interface{}{
			"message_id": "msg-0123456789abcdef", "body": "b", "idempotency_key": "reply-unknown-1",
		}},
		{"omega_activation_request", map[string]interface{}{
			"message_id": "msg-0123456789abcdef", "target": "charlie", "reason": "review", "idempotency_key": "act-unknown-1",
		}},
	}
	for _, tc := range cases {
		res := workingContextCall(t, s, tc.op, tc.args)
		if !res.IsError {
			t.Fatalf("%s: backend error not reported as error", tc.op)
		}
		text := strings.ToLower(workingContextResultText(res))
		if !strings.Contains(text, "unknown") || !strings.Contains(text, "same idempotency_key") || !strings.Contains(text, "never a new key") {
			t.Errorf("%s: mutating transport failure not surfaced as unknown-outcome exact-key retry: %q", tc.op, text)
		}
		if strings.Contains(text, "request refused") {
			t.Errorf("%s: mutating transport failure mis-surfaced as confirmed refusal: %q", tc.op, text)
		}
		entries := workingContextAuditEntries(t, auditPath)
		last := entries[len(entries)-1]
		if last.OK || last.Error != audit.CategoryBackendOutcomeUnknown || last.Outcome != "" {
			t.Errorf("%s: unknown-outcome audit = %+v", tc.op, last)
		}
	}

	// A read-only backend error stays a bounded unavailable refusal.
	readRes := workingContextCall(t, s, "omega_working_context_read", map[string]interface{}{})
	readText := strings.ToLower(workingContextResultText(readRes))
	if !readRes.IsError || !strings.Contains(readText, "backend unavailable: request refused") || strings.Contains(readText, "unknown") {
		t.Fatalf("read backend error = %q", readText)
	}
	entries := workingContextAuditEntries(t, auditPath)
	last := entries[len(entries)-1]
	if last.OK || last.Error != audit.CategoryBackendUnavailable || last.Outcome != "" {
		t.Fatalf("read backend failure audit = %+v", last)
	}
}

func TestPendingReplyRecoveryGatewayMappingKeepsExactEnvelope(t *testing.T) {
	const replyID = "msg-0123456789abcdef"
	var replyCalls []policy.BackendCall
	be := &workingContextFakeBackend{}
	be.fn = func(_ context.Context, call policy.BackendCall) (interface{}, error) {
		switch call.Action {
		case "replace":
			return mcp.NewToolResultText(`{"success":true,"duplicate":false,"checkpoint_id":"ck-0123456789abcdef"}`), nil
		case "reply":
			replyCalls = append(replyCalls, call)
			dup := len(replyCalls) > 1
			return mcp.NewToolResultText(`{"success":true,"duplicate":` + strconv.FormatBool(dup) + `,"message_id":"` + replyID + `","reply_to":"msg-1111111111111111"}`), nil
		default:
			return mcp.NewToolResultText(`{"success":false}`), nil
		}
	}
	s, _ := workingContextServerWithOps(t, be, []string{
		"omega_working_context_replace", "omega_pigeonhole_reply",
	})
	replaceArgs := map[string]interface{}{
		"expected_revision": float64(0), "idempotency_key": "wc-pending-reply",
		"objective": "reply recovery",
		"active_commissions": []interface{}{map[string]interface{}{
			"status": "pending_reply", "idempotency_key": "reply-gw-1",
			"reply_to": "msg-1111111111111111", "subject": "Re: status",
			"body": "reply body", "reference": "https://github.com/flowbyte-com/mpm/pull/337",
		}},
	}
	if res := workingContextCall(t, s, "omega_working_context_replace", replaceArgs); res.IsError {
		t.Fatalf("pending_reply replace refused: %s", workingContextResultText(res))
	}
	replyArgs := map[string]interface{}{
		"message_id": "msg-1111111111111111", "subject": "Re: status",
		"body": "reply body", "reference": "https://github.com/flowbyte-com/mpm/pull/337",
		"idempotency_key": "reply-gw-1",
	}
	first := workingContextCall(t, s, "omega_pigeonhole_reply", replyArgs)
	if first.IsError {
		t.Fatalf("first reply refused: %s", workingContextResultText(first))
	}
	retry := workingContextCall(t, s, "omega_pigeonhole_reply", replyArgs)
	if retry.IsError {
		t.Fatalf("exact-key retry refused: %s", workingContextResultText(retry))
	}
	if len(replyCalls) != 2 {
		t.Fatalf("reply backend calls = %d, want 2", len(replyCalls))
	}
	for i, call := range replyCalls {
		if call.Tool != "mpm_pigeonhole" || call.Action != "reply" ||
			call.Params["message_id"] != "msg-1111111111111111" ||
			call.Params["subject"] != "Re: status" ||
			call.Params["body"] != "reply body" ||
			call.Params["reference"] != "https://github.com/flowbyte-com/mpm/pull/337" ||
			call.Params["idempotency_key"] != "reply-gw-1" ||
			call.Params["sender"] != "omega" {
			t.Fatalf("reply backend call %d = %+v", i, call)
		}
	}
	retryText := workingContextResultText(retry)
	if !strings.Contains(retryText, `duplicate\":true`) ||
		!strings.Contains(retryText, replyID) {
		t.Fatalf("exact-key retry result = %s", retryText)
	}
}

func TestRecoveryReplayBlockedByRevokedAuthorityReachesNoBackend(t *testing.T) {
	be := &workingContextFakeBackend{fn: func(_ context.Context, _ policy.BackendCall) (interface{}, error) {
		return mcp.NewToolResultText(`{"success":true}`), nil
	}}
	s, auditPath := workingContextServerWithOpsAndMutate(t, be, []string{
		"omega_pigeonhole_send", "omega_activation_request",
	}, func(c *config.Config) {
		// Operator revokes the trusted recipient/target allowlist after the
		// pending intent was persisted.
		c.Correspondence.AllowedRecipients = nil
	})
	sendRes := workingContextCall(t, s, "omega_pigeonhole_send", map[string]interface{}{
		"recipient": "alpha", "subject": "GO", "body": "implement #336", "idempotency_key": "pending-send-1",
	})
	if !sendRes.IsError {
		t.Fatal("replay send with revoked allowlist was accepted")
	}
	actRes := workingContextCall(t, s, "omega_activation_request", map[string]interface{}{
		"message_id": "msg-0123456789abcdef", "target": "charlie",
		"reason": "review", "idempotency_key": "pending-activation-1",
	})
	if !actRes.IsError {
		t.Fatal("replay activation with revoked allowlist was accepted")
	}
	if be.count() != 0 {
		t.Fatalf("revoked recovery reached backend %d time(s)", be.count())
	}
	entries := workingContextAuditEntries(t, auditPath)
	if len(entries) != 2 {
		t.Fatalf("audit entries = %d, want 2", len(entries))
	}
	for i, entry := range entries {
		if entry.OK || entry.Error != audit.CategoryValidationFailed || entry.Outcome != "" {
			t.Fatalf("audit entry %d = %+v", i, entry)
		}
	}
}

func TestMutatingCancellationAfterDispatchIsUnknownOutcomeAndMetadataOnly(t *testing.T) {
	ops := []string{
		"omega_working_context_read", "omega_working_context_replace",
		"omega_pigeonhole_send", "omega_pigeonhole_reply", "omega_activation_request",
		"omega_pigeonhole_check",
	}
	be := &workingContextFakeBackend{}
	s, auditPath := workingContextServerWithOps(t, be, ops)

	mutating := []struct {
		name    string
		op      string
		args    map[string]interface{}
		markers []string
	}{
		{
			name: "working_context_replace", op: "omega_working_context_replace",
			args: map[string]interface{}{
				"expected_revision": float64(0),
				"idempotency_key":   "CANCEL-SECRET-KEY-WC",
				"objective":         "CANCEL-SECRET-OBJECTIVE-WC",
			},
			markers: []string{"CANCEL-SECRET-KEY-WC", "CANCEL-SECRET-OBJECTIVE-WC"},
		},
		{
			name: "pigeonhole_send", op: "omega_pigeonhole_send",
			args: map[string]interface{}{
				"recipient": "charlie", "subject": "CANCEL-SECRET-SUBJECT-SEND",
				"body": "CANCEL-SECRET-BODY-SEND", "reference": "https://example.com/CANCEL-SECRET-REF-SEND",
				"idempotency_key": "CANCEL-SECRET-KEY-SEND",
			},
			markers: []string{"CANCEL-SECRET-SUBJECT-SEND", "CANCEL-SECRET-BODY-SEND", "CANCEL-SECRET-REF-SEND", "CANCEL-SECRET-KEY-SEND"},
		},
		{
			name: "pigeonhole_reply", op: "omega_pigeonhole_reply",
			args: map[string]interface{}{
				"message_id": "msg-0123456789abcdef", "subject": "CANCEL-SECRET-SUBJECT-REPLY",
				"body": "CANCEL-SECRET-BODY-REPLY", "reference": "https://example.com/CANCEL-SECRET-REF-REPLY",
				"idempotency_key": "CANCEL-SECRET-KEY-REPLY",
			},
			markers: []string{"CANCEL-SECRET-SUBJECT-REPLY", "CANCEL-SECRET-BODY-REPLY", "CANCEL-SECRET-REF-REPLY", "CANCEL-SECRET-KEY-REPLY"},
		},
		{
			name: "activation_request", op: "omega_activation_request",
			args: map[string]interface{}{
				"message_id": "msg-0123456789abcdef", "target": "charlie",
				"reason": "CANCEL-SECRET-REASON-ACT", "idempotency_key": "CANCEL-SECRET-KEY-ACT",
			},
			markers: []string{"CANCEL-SECRET-REASON-ACT", "CANCEL-SECRET-KEY-ACT"},
		},
	}

	for _, tc := range mutating {
		t.Run(tc.name, func(t *testing.T) {
			dispatched := false
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			be.fn = func(_ context.Context, _ policy.BackendCall) (interface{}, error) {
				dispatched = true
				cancel()
				// A late success result must not override observed cancellation.
				return mcp.NewToolResultText(`{"success":true,"message_id":"msg-0123456789abcdef","receipt":"req-0123456789abcdef"}`), nil
			}
			before := len(workingContextAuditEntries(t, auditPath))
			res, err := s.handle(tc.op)(ctx, mcp.CallToolRequest{Params: mcp.CallToolParams{Name: tc.op, Arguments: tc.args}})
			if err != nil {
				t.Fatalf("handle %s: %v", tc.op, err)
			}
			if !dispatched {
				t.Fatal("backend was not dispatched before cancellation")
			}
			if !res.IsError {
				t.Fatal("post-dispatch cancellation was reported as success")
			}
			text := strings.ToLower(workingContextResultText(res))
			if !strings.Contains(text, "unknown") || !strings.Contains(text, "same idempotency_key") ||
				(!strings.Contains(text, "never a new key") && !strings.Contains(text, "do not mint a new key")) {
				t.Errorf("post-dispatch cancellation not surfaced as unknown outcome with exact-key retry: %q", text)
			}
			if strings.Contains(text, "request refused") || strings.Contains(text, "backend unavailable") {
				t.Errorf("post-dispatch cancellation mis-surfaced as confirmed refusal: %q", text)
			}
			entries := workingContextAuditEntries(t, auditPath)
			if len(entries) != before+1 {
				t.Fatalf("audit entries = %d, want %d", len(entries), before+1)
			}
			last := entries[len(entries)-1]
			if last.Operation != tc.op || last.OK || last.Error != audit.CategoryBackendOutcomeUnknown || last.Outcome != "" || last.MessageID != "" {
				t.Errorf("%s cancellation audit = %+v", tc.op, last)
			}
			rawAudit := string(mustRead(t, auditPath))
			for _, marker := range tc.markers {
				if strings.Contains(rawAudit, marker) {
					t.Fatalf("gateway audit leaked caller content %q: %s", marker, rawAudit)
				}
			}
		})
	}

	readOnly := []struct {
		name string
		op   string
		args map[string]interface{}
	}{
		{"working_context_read", "omega_working_context_read", map[string]interface{}{}},
		{"pigeonhole_check", "omega_pigeonhole_check", map[string]interface{}{}},
	}
	for _, tc := range readOnly {
		t.Run(tc.name+" read-only contrast", func(t *testing.T) {
			dispatched := false
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			be.fn = func(_ context.Context, _ policy.BackendCall) (interface{}, error) {
				dispatched = true
				cancel()
				return mcp.NewToolResultText(`{"success":true}`), nil
			}
			before := len(workingContextAuditEntries(t, auditPath))
			res, err := s.handle(tc.op)(ctx, mcp.CallToolRequest{Params: mcp.CallToolParams{Name: tc.op, Arguments: tc.args}})
			if err != nil {
				t.Fatalf("handle %s: %v", tc.op, err)
			}
			if !dispatched {
				t.Fatal("backend was not dispatched before cancellation")
			}
			if !res.IsError {
				t.Fatal("cancelled read-only operation was reported as success")
			}
			text := strings.ToLower(workingContextResultText(res))
			if !strings.Contains(text, "request cancelled") || strings.Contains(text, "unknown outcome") {
				t.Errorf("read-only cancellation = %q, want plain cancelled refusal", text)
			}
			entries := workingContextAuditEntries(t, auditPath)
			if len(entries) != before+1 {
				t.Fatalf("audit entries = %d, want %d", len(entries), before+1)
			}
			last := entries[len(entries)-1]
			if last.Operation != tc.op || last.OK || last.Error != audit.CategoryRefused || last.Outcome != "" || last.MessageID != "" {
				t.Errorf("%s cancelled read audit = %+v", tc.op, last)
			}
		})
	}
}
