package policy

import (
	"strings"
	"testing"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
)

func correspondenceConfig() *config.Config {
	c := testConfig()
	c.Identity = config.Identity{AgentID: "omega", ProjectID: "cpj-f2fe1ca0fc4475d6", Address: "omega"}
	c.Correspondence = config.Correspondence{AllowedRecipients: []string{"charlie", "bravo"}}
	return c
}

func TestPigeonholeFixedAttribution(t *testing.T) {
	cfg := correspondenceConfig()
	call, err := ValidateAndTranslate("omega_pigeonhole_send", map[string]interface{}{
		"recipient": "charlie", "subject": "hello", "body": "body",
		"idempotency_key": "key-1",
	}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if call.Tool != "mpm_pigeonhole" || call.Action != "send" {
		t.Fatalf("unexpected backend call: %+v", call)
	}
	if call.Params["project_id"] != cfg.Identity.ProjectID || call.Params["sender"] != "omega" {
		t.Fatalf("sender/project not fixed from trusted config: %+v", call.Params)
	}
	if call.Params["recipient"] != "charlie" || call.Params["body"] != "body" {
		t.Fatalf("recipient/body lost: %+v", call.Params)
	}

	// Caller-supplied routing is refused, never silently ignored.
	for _, field := range []string{"sender", "project_id", "address"} {
		args := map[string]interface{}{
			"recipient": "charlie", "subject": "hello", "body": "body", "idempotency_key": "key-1",
		}
		args[field] = "attacker"
		if _, err := ValidateAndTranslate("omega_pigeonhole_send", args, cfg); err == nil {
			t.Fatalf("caller-supplied %s accepted", field)
		}
	}
}

func TestPigeonholeRecipientIsolation(t *testing.T) {
	cfg := correspondenceConfig()
	args := map[string]interface{}{"recipient": "alpha", "subject": "hello", "body": "body", "idempotency_key": "key-1"}
	if _, err := ValidateAndTranslate("omega_pigeonhole_send", args, cfg); err == nil {
		t.Fatal("recipient outside trusted allowlist accepted")
	}
	cfg.Correspondence.AllowedRecipients = nil
	if _, err := ValidateAndTranslate("omega_pigeonhole_send", args, cfg); err == nil {
		t.Fatal("send accepted with no approved recipients")
	}
	for _, bad := range []string{"charlie\nrecipient", "", strings.Repeat("x", 65), "../charlie"} {
		args["recipient"] = bad
		if _, err := ValidateAndTranslate("omega_pigeonhole_send", args, cfg); err == nil {
			t.Fatalf("invalid recipient %q accepted", bad)
		}
	}
}

func TestPigeonholeTypedReferences(t *testing.T) {
	cfg := correspondenceConfig()
	good := []string{
		"mpm://memory/9fc44c7f55f9f799",
		"mpm://work/d31c4d4a2228db39",
		"mpm://lesson/abc123",
		"mpm://theory/abc123",
		"mpm://blob/abc123",
		"mpm://assignment/abc123",
		"mpm://handoff/abc123",
		"https://github.com/flowbyte-com/mpm/pull/291",
	}
	for _, ref := range good {
		args := map[string]interface{}{"recipient": "charlie", "subject": "s", "reference": ref, "idempotency_key": "k-" + ref[:4]}
		if _, err := ValidateAndTranslate("omega_pigeonhole_send", args, cfg); err != nil {
			t.Fatalf("valid reference %q refused: %v", ref, err)
		}
	}
	bad := []string{
		"file:///etc/passwd", "http://example.com", "/etc/passwd", "relative/path",
		"mpm://system/configure", "mpm://memory/../../etc", "mpm://memory/a\nb",
		"https://example.com/\nX", strings.Repeat("mpm://memory/", 200),
	}
	for _, ref := range bad {
		args := map[string]interface{}{"recipient": "charlie", "subject": "s", "reference": ref, "idempotency_key": "k"}
		if _, err := ValidateAndTranslate("omega_pigeonhole_send", args, cfg); err == nil {
			t.Fatalf("unsafe reference %q accepted", ref)
		}
	}
}

func TestPigeonholeBoundsAndRequiredFields(t *testing.T) {
	cfg := correspondenceConfig()
	base := map[string]interface{}{"recipient": "charlie", "subject": "s", "body": "b", "idempotency_key": "k"}
	cases := []map[string]interface{}{
		{"recipient": "charlie", "subject": "s", "idempotency_key": "k"}, // no body or reference
		{"recipient": "charlie", "subject": strings.Repeat("s", 201), "body": "b", "idempotency_key": "k"},
		{"recipient": "charlie", "subject": "  ", "body": "b", "idempotency_key": "k"},
		{"recipient": "charlie", "subject": "s", "body": strings.Repeat("b", 16385), "idempotency_key": "k"},
		{"recipient": "charlie", "subject": "s", "body": "b", "idempotency_key": strings.Repeat("k", 129)},
		{"recipient": "charlie", "subject": "s", "body": "b", "idempotency_key": "  "},
		{"recipient": "charlie", "subject": "s", "body": "b", "idempotency_key": "k", "bogus": "x"},
	}
	for i, args := range cases {
		if _, err := ValidateAndTranslate("omega_pigeonhole_send", args, cfg); err == nil {
			t.Fatalf("case %d accepted malformed/oversized input", i)
		}
	}
	if _, err := ValidateAndTranslate("omega_pigeonhole_send", base, cfg); err != nil {
		t.Fatalf("valid baseline refused: %v", err)
	}
}

func TestPigeonholeInboxReadReplyAndCheck(t *testing.T) {
	cfg := correspondenceConfig()
	check, err := ValidateAndTranslate("omega_pigeonhole_check", map[string]interface{}{"limit": float64(25), "cursor": "opaque", "state": "unread"}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if check.Action != "check" || check.Params["project_id"] != cfg.Identity.ProjectID || check.Params["address"] != "omega" ||
		check.Params["cursor"] != "opaque" || check.Params["state"] != "unread" {
		t.Fatalf("check routing not fixed: %+v", check.Params)
	}
	if _, err := ValidateAndTranslate("omega_pigeonhole_check", map[string]interface{}{"limit": float64(26)}, cfg); err == nil {
		t.Fatal("check limit above configured max_limit accepted")
	}
	if _, err := ValidateAndTranslate("omega_pigeonhole_check", map[string]interface{}{"limit": float64(101)}, cfg); err == nil {
		t.Fatal("check limit above 100 accepted")
	}
	if _, err := ValidateAndTranslate("omega_pigeonhole_check", map[string]interface{}{"state": "deleted"}, cfg); err == nil {
		t.Fatal("unknown check state accepted")
	}
	read, err := ValidateAndTranslate("omega_pigeonhole_read", map[string]interface{}{"message_id": "msg-0123456789abcdef"}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if read.Params["address"] != "omega" || read.Params["message_id"] != "msg-0123456789abcdef" {
		t.Fatalf("read routing not fixed: %+v", read.Params)
	}
	for _, bad := range []string{"msg-xyz", "other-0123456789abcdef", "msg-0123456789ABCDEF"} {
		if _, err := ValidateAndTranslate("omega_pigeonhole_read", map[string]interface{}{"message_id": bad}, cfg); err == nil {
			t.Fatalf("invalid message id %q accepted", bad)
		}
	}
	reply, err := ValidateAndTranslate("omega_pigeonhole_reply", map[string]interface{}{
		"message_id": "msg-0123456789abcdef", "body": "thanks", "idempotency_key": "reply-1",
	}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Params["sender"] != "omega" {
		t.Fatalf("reply sender not fixed: %+v", reply.Params)
	}
	if _, present := reply.Params["recipient"]; present {
		t.Fatal("reply allowed caller-selected recipient")
	}
	if _, err := ValidateAndTranslate("omega_pigeonhole_reply", map[string]interface{}{
		"message_id": "msg-0123456789abcdef", "body": "thanks", "idempotency_key": "reply-1", "sender": "alpha",
	}, cfg); err == nil {
		t.Fatal("reply accepted caller-supplied sender")
	}
	addr, err := ValidateAndTranslate("omega_pigeonhole_address", nil, cfg)
	if err != nil || addr.Action != "address" || addr.Params["address"] != "omega" {
		t.Fatalf("address op failed: %+v %v", addr, err)
	}
}

func TestPigeonholeNoPassthrough(t *testing.T) {
	if _, err := ValidateAndTranslate("mpm_pigeonhole", map[string]interface{}{"action": "send"}, correspondenceConfig()); err == nil {
		t.Fatal("raw backend tool name accepted")
	}
	if _, err := ValidateAndTranslate("omega_pigeonhole_ack", nil, correspondenceConfig()); err == nil {
		t.Fatal("unapproved pigeonhole action accepted")
	}
}

// TestPigeonholeAckRequiresExplicitOptInAndFixedScope pins the operator
// opt-in and fixed project/recipient scope for exact-message acknowledgement.
func TestPigeonholeAckRequiresExplicitOptInAndFixedScope(t *testing.T) {
	cfg := correspondenceConfig()
	args := map[string]interface{}{"message_id": "msg-0123456789abcdef"}
	if _, err := ValidateAndTranslate("omega_pigeonhole_ack", args, cfg); err == nil {
		t.Fatal("ack accepted without explicit operator opt-in")
	}
	cfg.Operations = []string{"omega_pigeonhole_ack"}
	call, err := ValidateAndTranslate("omega_pigeonhole_ack", args, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if call.Tool != "mpm_pigeonhole" || call.Action != "ack" ||
		call.Params["message_id"] != "msg-0123456789abcdef" ||
		call.Params["project_id"] != cfg.Identity.ProjectID ||
		call.Params["address"] != "omega" {
		t.Fatalf("ack routing not fixed: %+v", call)
	}
	for _, bad := range []interface{}{"msg-xyz", "other-0123456789abcdef", "msg-0123456789ABCDEF", float64(1)} {
		if _, err := ValidateAndTranslate("omega_pigeonhole_ack", map[string]interface{}{"message_id": bad}, cfg); err == nil {
			t.Fatalf("invalid message id %v accepted", bad)
		}
	}
	for _, field := range []string{"sender", "project_id", "address", "recipient"} {
		mut := map[string]interface{}{"message_id": "msg-0123456789abcdef", field: "attacker"}
		if _, err := ValidateAndTranslate("omega_pigeonhole_ack", mut, cfg); err == nil {
			t.Fatalf("caller-supplied %s accepted", field)
		}
	}
	if _, err := ValidateAndTranslate("omega_pigeonhole_ack", map[string]interface{}{
		"message_id": "msg-0123456789abcdef", "bogus": true,
	}, cfg); err == nil {
		t.Fatal("unknown field accepted")
	}
	// The fixed identity must remain Omega/fixed-project scoped.
	bad := correspondenceConfig()
	bad.Operations = []string{"omega_pigeonhole_ack"}
	bad.Identity.Address = "delta"
	if _, err := ValidateAndTranslate("omega_pigeonhole_ack", args, bad); err == nil {
		t.Fatal("ack accepted for non-Omega fixed identity")
	}
	badProject := correspondenceConfig()
	badProject.Operations = []string{"omega_pigeonhole_ack"}
	badProject.Identity.ProjectID = "cpj-0123456789abcdef"
	if _, err := ValidateAndTranslate("omega_pigeonhole_ack", args, badProject); err == nil {
		t.Fatal("ack accepted for non-fixed project identity")
	}
	badAgent := correspondenceConfig()
	badAgent.Operations = []string{"omega_pigeonhole_ack"}
	badAgent.Identity.AgentID = "delta"
	if _, err := ValidateAndTranslate("omega_pigeonhole_ack", args, badAgent); err == nil {
		t.Fatal("ack accepted for non-Omega agent identity")
	}
}
