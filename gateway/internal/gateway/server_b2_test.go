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
