package gateway

import (
	"context"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/flowbyte-com/mpm-gateway/internal/audit"
	"github.com/flowbyte-com/mpm-gateway/internal/policy"
)

func TestBackendEnvelopeFailed(t *testing.T) {
	if !backendEnvelopeFailed(mcp.NewToolResultText(`{"success":false,"reason":"pigeonhole_not_found"}`)) {
		t.Fatal("structured backend refusal was reported as delivered")
	}
	if backendEnvelopeFailed(mcp.NewToolResultText(`{"success":true,"duplicate":true,"message_id":"msg-0123456789abcdef"}`)) {
		t.Fatal("successful durable receipt classified as failure")
	}
	if backendEnvelopeFailed(mcp.NewToolResultText("plain text result")) {
		t.Fatal("non-envelope result classified as failure")
	}
}

func TestCorrespondenceMessageIDIsDurableOnly(t *testing.T) {
	got := correspondenceMessageID(mcp.NewToolResultText(`{"success":true,"message_id":"msg-0123456789abcdef","body":"secret"}`))
	if got != "msg-0123456789abcdef" {
		t.Fatalf("durable message id missing: %q", got)
	}
	if got := correspondenceMessageID(mcp.NewToolResultText(`{"message_id":"attacker supplied"}`)); got != "" {
		t.Fatalf("non-durable id accepted: %q", got)
	}
}

func TestActivationOutcomeForAllowlist(t *testing.T) {
	if outcomeFor("omega_activation_request", false) != "" || outcomeFor("omega_activation_status", false) != "" {
		t.Fatal("refused activation operation must not record a success outcome")
	}
	if got := outcomeFor("omega_activation_request", true); got != audit.OutcomeActivationRequested {
		t.Fatalf("request outcome = %q", got)
	}
	if got := outcomeFor("omega_activation_status", true); got != audit.OutcomeActivationStatus {
		t.Fatalf("status outcome = %q", got)
	}
}

func TestCorrespondenceAckOutcomeAndMessageID(t *testing.T) {
	if got := outcomeFor("omega_pigeonhole_ack", false); got != "" {
		t.Fatalf("refused ack outcome = %q", got)
	}
	if got := outcomeFor("omega_pigeonhole_ack", true); got != audit.OutcomeCorrespondenceAcknowledged {
		t.Fatalf("ack outcome = %q", got)
	}
	got := correspondenceMessageID(mcp.NewToolResultText(`{"success":true,"message_id":"msg-0123456789abcdef","already_acknowledged":true}`))
	if got != "msg-0123456789abcdef" {
		t.Fatalf("ack message id = %q", got)
	}
	if !mutatingOperation("omega_pigeonhole_ack") {
		t.Fatal("ack must be treated as mutating for unknown-outcome safety")
	}
}

func TestToolDefsAnnotationsReflectMutationSemantics(t *testing.T) {
	type want struct {
		idempotent  bool
		destructive bool
	}
	mutating := map[string]want{
		"omega_pigeonhole_read":         {idempotent: true, destructive: false},
		"omega_pigeonhole_ack":          {idempotent: true, destructive: false},
		"omega_pigeonhole_send":         {idempotent: false, destructive: false},
		"omega_pigeonhole_reply":        {idempotent: false, destructive: false},
		"omega_activation_request":      {idempotent: true, destructive: false},
		"omega_working_context_replace": {idempotent: true, destructive: false},
		"omega_compaction_dispose":      {idempotent: true, destructive: false},
		"omega_bash_run":                {idempotent: false, destructive: true},
	}
	defs := ToolDefs()
	seen := make(map[string]bool, len(defs))
	for _, def := range defs {
		seen[def.Name] = true
		ann := def.Annotations
		if ann.ReadOnlyHint == nil || ann.DestructiveHint == nil || ann.IdempotentHint == nil {
			t.Fatalf("%s missing annotation hints", def.Name)
		}
		if w, ok := mutating[def.Name]; ok {
			if *ann.ReadOnlyHint {
				t.Errorf("%s is mutating but marked read-only", def.Name)
			}
			if ann.Title == "Institutional knowledge retrieval (logical read scope)" {
				t.Errorf("%s carries the read-only scope title", def.Name)
			}
			if *ann.IdempotentHint != w.idempotent {
				t.Errorf("%s idempotent = %v, want %v", def.Name, *ann.IdempotentHint, w.idempotent)
			}
			if *ann.DestructiveHint != w.destructive {
				t.Errorf("%s destructive = %v, want %v", def.Name, *ann.DestructiveHint, w.destructive)
			}
			continue
		}
		if !*ann.ReadOnlyHint {
			t.Errorf("%s unexpectedly marked non-read-only", def.Name)
		}
		if *ann.DestructiveHint {
			t.Errorf("%s read-only operation marked destructive", def.Name)
		}
	}
	for name := range mutating {
		if !seen[name] {
			t.Errorf("expected mutating operation %s not advertised", name)
		}
	}
}

func TestPigeonholeAckOptInGatewayCallAndAudit(t *testing.T) {
	var calls []struct {
		tool string
		act  string
		args map[string]interface{}
	}
	be := &workingContextFakeBackend{fn: func(_ context.Context, call policy.BackendCall) (interface{}, error) {
		calls = append(calls, struct {
			tool string
			act  string
			args map[string]interface{}
		}{call.Tool, call.Action, call.Params})
		return mcp.NewToolResultText(`{"success":true,"message_id":"msg-0123456789abcdef","acknowledged_at":1798530000,"already_acknowledged":false}`), nil
	}}
	args := map[string]interface{}{"message_id": "msg-0123456789abcdef"}

	// Default / unlisted ack fails before any backend call.
	denied, _ := workingContextServerWithOps(t, be, []string{"omega_pigeonhole_check"})
	res := workingContextCall(t, denied, "omega_pigeonhole_ack", args)
	if !res.IsError || len(calls) != 0 {
		t.Fatalf("ack without opt-in: IsError=%v calls=%d text=%q", res.IsError, len(calls), workingContextResultText(res))
	}

	// Explicit opt-in allows the exact fixed-scope acknowledgement and
	// records the metadata-only outcome with the durable message id.
	allowed, auditPath := workingContextServerWithOps(t, be, []string{"omega_pigeonhole_ack"})
	res = workingContextCall(t, allowed, "omega_pigeonhole_ack", args)
	if res.IsError {
		t.Fatalf("opted-in ack refused: %s", workingContextResultText(res))
	}
	if len(calls) != 1 || calls[0].tool != "mpm_pigeonhole" || calls[0].act != "ack" ||
		calls[0].args["message_id"] != "msg-0123456789abcdef" ||
		calls[0].args["project_id"] != "cpj-f2fe1ca0fc4475d6" ||
		calls[0].args["address"] != "omega" {
		t.Fatalf("backend call = %+v", calls)
	}
	entries := workingContextAuditEntries(t, auditPath)
	if len(entries) != 1 {
		t.Fatalf("audit entries = %d, want 1", len(entries))
	}
	e := entries[0]
	if !e.OK || e.Outcome != audit.OutcomeCorrespondenceAcknowledged || e.MessageID != "msg-0123456789abcdef" || e.Operation != "omega_pigeonhole_ack" {
		t.Fatalf("ack audit = %+v", e)
	}
}
