package gateway

import (
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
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
