package gateway

import (
	"testing"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/flowbyte-com/mpm-gateway/internal/audit"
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
