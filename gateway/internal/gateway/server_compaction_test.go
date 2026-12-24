package gateway

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/flowbyte-com/mpm-gateway/internal/audit"
	"github.com/flowbyte-com/mpm-gateway/internal/policy"
)

func compactionGatewayOps() []string {
	return []string{"omega_compaction_status", "omega_compaction_dispose"}
}

func TestCompactionGatewayOperationsAuditAndTranslation(t *testing.T) {
	const wakeID = "wk-0123456789abcdef0123456789abcdef"
	be := &workingContextFakeBackend{}
	be.fn = func(_ context.Context, call policy.BackendCall) (interface{}, error) {
		switch call.Action {
		case "compaction_wake_status":
			return mcp.NewToolResultText(`{"success":true,"pressure":{"raw_count":3,"threshold":1,"exceeded":true},"wakes":[{"id":"` + wakeID + `","stale":true}],"secret":"SECRET-STATUS-PAYLOAD"}`), nil
		case "compaction_wake_dispose":
			return mcp.NewToolResultText(`{"success":true,"wake_id":"` + wakeID + `","outcome":"stale_retired","duplicate":false,"secret":"SECRET-DISPOSE-PAYLOAD"}`), nil
		default:
			return mcp.NewToolResultText(`{"success":false,"reason":"unexpected"}`), nil
		}
	}
	s, auditPath := workingContextServerWithOps(t, be, compactionGatewayOps())

	statusRes := workingContextCall(t, s, "omega_compaction_status", map[string]interface{}{})
	if statusRes.IsError {
		t.Fatalf("status refused: %s", workingContextResultText(statusRes))
	}
	if be.count() != 1 || be.calls[0].Tool != "mpm_system" || be.calls[0].Action != "compaction_wake_status" {
		t.Fatalf("status backend call = %+v", be.calls)
	}
	if be.calls[0].Params["project_id"] != "cpj-f2fe1ca0fc4475d6" || be.calls[0].Params["agent_id"] != "omega" {
		t.Fatalf("status identity params = %+v", be.calls[0].Params)
	}

	disposeRes := workingContextCall(t, s, "omega_compaction_dispose", map[string]interface{}{"wake_id": wakeID})
	if disposeRes.IsError {
		t.Fatalf("dispose refused: %s", workingContextResultText(disposeRes))
	}
	if be.count() != 2 || be.calls[1].Action != "compaction_wake_dispose" {
		t.Fatalf("dispose backend call = %+v", be.calls)
	}
	p := be.calls[1].Params
	if p["project_id"] != "cpj-f2fe1ca0fc4475d6" || p["agent_id"] != "omega" ||
		p["wake_id"] != wakeID || p["max_batches"] != 5 {
		t.Fatalf("dispose params = %+v", p)
	}
	if _, hasForce := p["force"]; hasForce {
		t.Fatalf("dispose params carry force: %+v", p)
	}

	entries := workingContextAuditEntries(t, auditPath)
	if len(entries) != 2 {
		t.Fatalf("audit entries = %d, want 2", len(entries))
	}
	if entries[0].Operation != "omega_compaction_status" || !entries[0].OK || entries[0].Outcome != audit.OutcomeCompactionStatus {
		t.Fatalf("status audit = %+v", entries[0])
	}
	if entries[1].Operation != "omega_compaction_dispose" || !entries[1].OK || entries[1].Outcome != audit.OutcomeCompactionDisposed {
		t.Fatalf("dispose audit = %+v", entries[1])
	}
	rawAudit, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"SECRET-STATUS-PAYLOAD", "SECRET-DISPOSE-PAYLOAD", wakeID} {
		if strings.Contains(string(rawAudit), secret) {
			t.Fatalf("gateway audit leaked %q: %s", secret, rawAudit)
		}
	}
}

func TestCompactionGatewayRefusalsAndUnknownOutcome(t *testing.T) {
	const wakeID = "wk-0123456789abcdef0123456789abcdef"
	be := &workingContextFakeBackend{}
	be.fn = func(_ context.Context, _ policy.BackendCall) (interface{}, error) {
		return mcp.NewToolResultText(`{"success":false,"status":"not_compaction_wake","detail":"SECRET-DETAIL"}`), nil
	}
	s, auditPath := workingContextServerWithOps(t, be, compactionGatewayOps())

	refused := workingContextCall(t, s, "omega_compaction_dispose", map[string]interface{}{"wake_id": wakeID})
	if !refused.IsError {
		t.Fatal("structured backend refusal was reported as success")
	}
	text := workingContextResultText(refused)
	if !strings.Contains(text, "backend refused: compaction wake disposition not accepted") {
		t.Fatalf("refusal text = %q", text)
	}
	if strings.Contains(text, "SECRET-DETAIL") {
		t.Fatalf("refusal leaked backend detail: %q", text)
	}

	// Backend/transport error on a mutating operation is an unknown
	// outcome naming the wake_id as the replay identity, never a fresh key.
	be.fn = func(_ context.Context, _ policy.BackendCall) (interface{}, error) {
		return nil, context.DeadlineExceeded
	}
	unknown := workingContextCall(t, s, "omega_compaction_dispose", map[string]interface{}{"wake_id": wakeID})
	if !unknown.IsError {
		t.Fatal("unknown outcome reported as success")
	}
	text = workingContextResultText(unknown)
	if !strings.Contains(text, "same wake_id") || !strings.Contains(text, "never a different wake_id") {
		t.Fatalf("unknown outcome text = %q", text)
	}
	if strings.Contains(text, "idempotency_key") {
		t.Fatalf("unknown outcome text for wake_id path mentions idempotency_key: %q", text)
	}

	// Read-only status backend failure is a plain backend-unavailable refusal.
	statusFail := workingContextCall(t, s, "omega_compaction_status", map[string]interface{}{})
	if !statusFail.IsError || !strings.Contains(workingContextResultText(statusFail), "backend unavailable: request refused") {
		t.Fatalf("status backend failure: IsError=%v text=%q", statusFail.IsError, workingContextResultText(statusFail))
	}

	// Policy validation refuses identity/force/limit overrides before any backend call.
	callsBefore := be.count()
	for name, args := range map[string]map[string]interface{}{
		"force":           {"wake_id": wakeID, "force": true},
		"max_batches":     {"wake_id": wakeID, "max_batches": float64(9)},
		"project_id":      {"wake_id": wakeID, "project_id": "cpj-0000000000000000"},
		"agent_id":        {"wake_id": wakeID, "agent_id": "alpha"},
		"unknown":         {"wake_id": wakeID, "scope": "all"},
		"status override": {"project_id": "cpj-0000000000000000"},
	} {
		op := "omega_compaction_dispose"
		if name == "status override" {
			op = "omega_compaction_status"
		}
		res := workingContextCall(t, s, op, args)
		if !res.IsError {
			t.Errorf("%s: expected refusal, got success: %s", name, workingContextResultText(res))
		}
	}
	if be.count() != callsBefore {
		t.Fatalf("invalid requests reached the backend: %d -> %d", callsBefore, be.count())
	}

	entries := workingContextAuditEntries(t, auditPath)
	if len(entries) == 0 {
		t.Fatal("no audit entries recorded")
	}
	last := entries[len(entries)-1]
	if last.OK || last.Error != audit.CategoryValidationFailed {
		t.Fatalf("last audit entry = %+v", last)
	}
	var sawUnknown bool
	for _, e := range entries {
		if e.Operation == "omega_compaction_dispose" && e.Error == audit.CategoryBackendOutcomeUnknown && !e.OK && e.Outcome == "" {
			sawUnknown = true
		}
	}
	if !sawUnknown {
		t.Fatal("unknown-outcome audit entry missing")
	}
}

func TestCompactionToolDefsAnnotationsAndAllowlist(t *testing.T) {
	if mutatingOperation("omega_compaction_status") {
		t.Fatal("status classified as mutating")
	}
	if !mutatingOperation("omega_compaction_dispose") {
		t.Fatal("dispose not classified as mutating")
	}
	if outcomeFor("omega_compaction_status", false) != "" || outcomeFor("omega_compaction_dispose", false) != "" {
		t.Fatal("refused compaction ops must not record a success outcome")
	}
	if outcomeFor("omega_compaction_status", true) != audit.OutcomeCompactionStatus {
		t.Fatal("status outcome mismatch")
	}
	if outcomeFor("omega_compaction_dispose", true) != audit.OutcomeCompactionDisposed {
		t.Fatal("dispose outcome mismatch")
	}

	defs := ToolDefs()
	var status, dispose *mcp.Tool
	for i := range defs {
		switch defs[i].Name {
		case "omega_compaction_status":
			status = &defs[i]
		case "omega_compaction_dispose":
			dispose = &defs[i]
		}
	}
	if status == nil || dispose == nil {
		t.Fatalf("compaction tool defs missing: %+v", defs)
	}
	if status.Annotations.ReadOnlyHint == nil || !*status.Annotations.ReadOnlyHint {
		t.Fatal("status not marked read-only")
	}
	if dispose.Annotations.ReadOnlyHint == nil || *dispose.Annotations.ReadOnlyHint {
		t.Fatal("dispose must be marked non-read-only")
	}
	if dispose.Annotations.IdempotentHint == nil || !*dispose.Annotations.IdempotentHint {
		t.Fatal("dispose must be marked idempotent")
	}
	var statusSchema, disposeSchema map[string]interface{}
	if err := json.Unmarshal(status.RawInputSchema, &statusSchema); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(dispose.RawInputSchema, &disposeSchema); err != nil {
		t.Fatal(err)
	}
	if statusSchema["additionalProperties"] != false || disposeSchema["additionalProperties"] != false {
		t.Fatalf("compaction schemas not strict: status=%v dispose=%v", statusSchema, disposeSchema)
	}
	statusProps, _ := statusSchema["properties"].(map[string]interface{})
	if len(statusProps) != 0 {
		t.Fatalf("status must accept no arguments: %v", statusProps)
	}
	disposeProps, _ := disposeSchema["properties"].(map[string]interface{})
	for _, key := range []string{"wake_id", "max_batches"} {
		if _, ok := disposeProps[key]; !ok {
			t.Fatalf("dispose schema missing %q: %v", key, disposeProps)
		}
	}
	for _, forbidden := range []string{"project_id", "agent_id", "force", "scope"} {
		if _, ok := disposeProps[forbidden]; ok {
			t.Fatalf("dispose schema exposes caller override %q", forbidden)
		}
	}
	if dispose.Annotations.DestructiveHint == nil || *dispose.Annotations.DestructiveHint {
		t.Fatal("dispose must not be annotated destructive")
	}
}
