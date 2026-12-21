package policy

import (
	"strings"
	"testing"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
)

func workingContextPolicyConfig() *config.Config {
	c := correspondenceConfig()
	c.Identity = config.Identity{AgentID: "omega", ProjectID: "cpj-f2fe1ca0fc4475d6", Address: "omega"}
	return c
}

func workingContextValidArgs() map[string]interface{} {
	return map[string]interface{}{
		"expected_revision":    float64(3),
		"idempotency_key":      "wc-key-1",
		"objective":            "Omega operational context",
		"verified_baseline":    []interface{}{"main bc98aa3d verified", "CI green"},
		"active_commissions":   []interface{}{map[string]interface{}{"status": "pending_send", "idempotency_key": "commission-1", "target": "alpha", "subject": "GO", "body": "implement #336", "reference": "https://github.com/flowbyte-com/mpm/issues/336"}},
		"next_actions":         []interface{}{"send commission", "verify CI"},
		"authority_references": []interface{}{"mpm://decision/0123456789abcdef", "mpm://memory/0123456789abcdef"},
		"blockers":             []interface{}{"none"},
		"evidence_references":  []interface{}{"https://github.com/flowbyte-com/mpm/issues/336"},
		"hypotheses":           []interface{}{"review will approve"},
	}
}

func TestWorkingContextReadMappingAndFixedIdentity(t *testing.T) {
	cfg := workingContextPolicyConfig()
	call, err := ValidateAndTranslate("omega_working_context_read", map[string]interface{}{}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if call.Tool != "mpm_continuity" || call.Action != "read" {
		t.Fatalf("read routing = %+v", call)
	}
	if call.Params["project_id"] != cfg.Identity.ProjectID || call.Params["agent_id"] != "omega" {
		t.Fatalf("read identity = %+v", call.Params)
	}
	for _, field := range []string{"project_id", "agent_id", "thread_id", "thread", "focus", "address", "sender", "recipient", "owner"} {
		args := map[string]interface{}{field: "override"}
		if _, err := ValidateAndTranslate("omega_working_context_read", args, cfg); err == nil {
			t.Errorf("read accepted %s override", field)
		}
	}
	if _, err := ValidateAndTranslate("omega_working_context_read", map[string]interface{}{"unknown": "x"}, cfg); err == nil {
		t.Fatal("read accepted unknown field")
	}
	for _, mutate := range []func(*config.Config){
		func(c *config.Config) { c.Identity.AgentID = "alpha" },
		func(c *config.Config) { c.Identity.Address = "alpha" },
		func(c *config.Config) { c.Identity.ProjectID = "cpj-0000000000000000" },
	} {
		drifted := workingContextPolicyConfig()
		mutate(drifted)
		if _, err := ValidateAndTranslate("omega_working_context_read", nil, drifted); err == nil {
			t.Error("read accepted under drifted fixed identity")
		}
	}
}

func TestWorkingContextReplaceMapping(t *testing.T) {
	cfg := workingContextPolicyConfig()
	call, err := ValidateAndTranslate("omega_working_context_replace", workingContextValidArgs(), cfg)
	if err != nil {
		t.Fatalf("valid replace refused: %v", err)
	}
	if call.Tool != "mpm_continuity" || call.Action != "replace" {
		t.Fatalf("replace routing = %+v", call)
	}
	if call.Params["project_id"] != cfg.Identity.ProjectID || call.Params["agent_id"] != "omega" {
		t.Fatalf("replace identity = %+v", call.Params)
	}
	if call.Params["expected_revision"] != int64(3) {
		t.Fatalf("expected_revision = %#v", call.Params["expected_revision"])
	}
	if call.Params["objective"] != "Omega operational context" || call.Params["idempotency_key"] != "wc-key-1" {
		t.Fatalf("replace core fields = %+v", call.Params)
	}
	commissions, ok := call.Params["active_commissions"].([]workingContextCommissionDoc)
	if !ok || len(commissions) != 1 || commissions[0].Status != "pending_send" || commissions[0].Reference != "https://github.com/flowbyte-com/mpm/issues/336" {
		t.Fatalf("active_commissions = %#v", call.Params["active_commissions"])
	}
	refs, ok := call.Params["authority_references"].([]string)
	if !ok || len(refs) != 2 || refs[0] != "mpm://decision/0123456789abcdef" {
		t.Fatalf("authority_references = %#v", call.Params["authority_references"])
	}

	// Optional arrays omitted normalize to empty, never null.
	minimal := map[string]interface{}{
		"expected_revision": float64(0), "idempotency_key": "k", "objective": "o",
	}
	call, err = ValidateAndTranslate("omega_working_context_replace", minimal, cfg)
	if err != nil {
		t.Fatalf("minimal replace refused: %v", err)
	}
	for _, key := range []string{"verified_baseline", "next_actions", "authority_references", "blockers", "evidence_references", "hypotheses"} {
		got, ok := call.Params[key].([]string)
		if !ok || len(got) != 0 {
			t.Errorf("omitted %s = %#v, want empty []string", key, call.Params[key])
		}
	}
}

func TestWorkingContextReplaceRefusals(t *testing.T) {
	cfg := workingContextPolicyConfig()
	base := func() map[string]interface{} { return workingContextValidArgs() }
	mutate := func(fn func(map[string]interface{})) map[string]interface{} {
		a := base()
		fn(a)
		return a
	}
	cases := []struct {
		name string
		args map[string]interface{}
	}{
		{"missing expected_revision", mutate(func(a map[string]interface{}) { delete(a, "expected_revision") })},
		{"negative expected_revision", mutate(func(a map[string]interface{}) { a["expected_revision"] = float64(-1) })},
		{"fractional expected_revision", mutate(func(a map[string]interface{}) { a["expected_revision"] = 1.5 })},
		{"string expected_revision", mutate(func(a map[string]interface{}) { a["expected_revision"] = "1" })},
		{"bool expected_revision", mutate(func(a map[string]interface{}) { a["expected_revision"] = true })},
		{"huge expected_revision", mutate(func(a map[string]interface{}) { a["expected_revision"] = float64(1 << 54) })},
		{"missing key", mutate(func(a map[string]interface{}) { delete(a, "idempotency_key") })},
		{"blank key", mutate(func(a map[string]interface{}) { a["idempotency_key"] = "  " })},
		{"oversize key", mutate(func(a map[string]interface{}) { a["idempotency_key"] = strings.Repeat("k", 129) })},
		{"control key", mutate(func(a map[string]interface{}) { a["idempotency_key"] = "bad\nkey" })},
		{"missing objective", mutate(func(a map[string]interface{}) { delete(a, "objective") })},
		{"empty objective", mutate(func(a map[string]interface{}) { a["objective"] = " " })},
		{"oversize objective", mutate(func(a map[string]interface{}) { a["objective"] = strings.Repeat("o", 201) })},
		{"control objective", mutate(func(a map[string]interface{}) { a["objective"] = "bad\tobjective" })},
		{"wrong baseline type", mutate(func(a map[string]interface{}) { a["verified_baseline"] = "not-array" })},
		{"non-string baseline item", mutate(func(a map[string]interface{}) { a["verified_baseline"] = []interface{}{"ok", 7} })},
		{"too many baseline items", mutate(func(a map[string]interface{}) {
			items := make([]interface{}, 13)
			for i := range items {
				items[i] = "x"
			}
			a["verified_baseline"] = items
		})},
		{"baseline item too long", mutate(func(a map[string]interface{}) { a["verified_baseline"] = []interface{}{strings.Repeat("x", 513)} })},
		{"wrong commissions type", mutate(func(a map[string]interface{}) { a["active_commissions"] = "x" })},
		{"non-object commission", mutate(func(a map[string]interface{}) { a["active_commissions"] = []interface{}{"x"} })},
		{"too many commissions", mutate(func(a map[string]interface{}) {
			items := make([]interface{}, 9)
			for i := range items {
				items[i] = map[string]interface{}{"status": "sent", "message_id": "msg-0123456789abcdef"}
			}
			a["active_commissions"] = items
		})},
		{"unknown commission field", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "sent", "message_id": "msg-0123456789abcdef", "extra": "x"}}
		})},
		{"missing commission status", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"message_id": "msg-0123456789abcdef"}}
		})},
		{"bad commission status", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "Pending Send", "message_id": "msg-0123456789abcdef"}}
		})},
		{"bad commission message id", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "sent", "message_id": "msg-xyz"}}
		})},
		{"bad commission receipt", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "queued", "receipt": "req-xyz"}}
		})},
		{"bad commission reply_to", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "pending_reply", "idempotency_key": "k", "reply_to": "msg-xyz"}}
		})},
		{"pending commission missing key", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "pending_send", "target": "alpha"}}
		})},
		{"pending send missing target", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "pending_send", "idempotency_key": "k", "subject": "s", "body": "b"}}
		})},
		{"pending send missing subject", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "pending_send", "idempotency_key": "k", "target": "alpha", "body": "b"}}
		})},
		{"pending send missing content", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "pending_send", "idempotency_key": "k", "target": "alpha", "subject": "s"}}
		})},
		{"pending send contradictory reply_to", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "pending_send", "idempotency_key": "k", "target": "alpha", "subject": "s", "body": "b", "reply_to": "msg-0123456789abcdef"}}
		})},
		{"pending send contradictory message_id", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "pending_send", "idempotency_key": "k", "target": "alpha", "subject": "s", "body": "b", "message_id": "msg-0123456789abcdef"}}
		})},
		{"pending reply missing reply_to", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "pending_reply", "idempotency_key": "k", "body": "b"}}
		})},
		{"pending reply missing content", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "pending_reply", "idempotency_key": "k", "reply_to": "msg-0123456789abcdef"}}
		})},
		{"pending reply contradictory target", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "pending_reply", "idempotency_key": "k", "reply_to": "msg-0123456789abcdef", "body": "b", "target": "alpha"}}
		})},
		{"pending reply contradictory message_id", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "pending_reply", "idempotency_key": "k", "reply_to": "msg-0123456789abcdef", "message_id": "msg-0123456789abcdef", "body": "b"}}
		})},
		{"pending activation missing target", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "pending_activation", "idempotency_key": "k", "message_id": "msg-0123456789abcdef", "reason": "r"}}
		})},
		{"pending activation missing message_id", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "pending_activation", "idempotency_key": "k", "target": "charlie", "reason": "r"}}
		})},
		{"pending activation missing reason", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "pending_activation", "idempotency_key": "k", "target": "charlie", "message_id": "msg-0123456789abcdef"}}
		})},
		{"pending send decision reference is context-only", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "pending_send", "idempotency_key": "k", "target": "alpha", "subject": "s", "reference": "mpm://decision/abc123"}}
		})},
		{"pending send evidence reference is context-only", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "pending_send", "idempotency_key": "k", "target": "alpha", "subject": "s", "reference": "mpm://evidence/abc123"}}
		})},
		{"pending reply decision reference is context-only", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "pending_reply", "idempotency_key": "k", "reply_to": "msg-0123456789abcdef", "reference": "mpm://decision/abc123"}}
		})},
		{"pending reply evidence reference is context-only", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "pending_reply", "idempotency_key": "k", "reply_to": "msg-0123456789abcdef", "reference": "mpm://evidence/abc123"}}
		})},
		{"pending activation target bad grammar", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "pending_activation", "idempotency_key": "k", "target": "bad target", "message_id": "msg-0123456789abcdef", "reason": "r"}}
		})},
		{"pending activation target reserved omega", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "pending_activation", "idempotency_key": "k", "target": "omega", "message_id": "msg-0123456789abcdef", "reason": "r"}}
		})},
		{"pending activation target reserved Omega", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "pending_activation", "idempotency_key": "k", "target": "Omega", "message_id": "msg-0123456789abcdef", "reason": "r"}}
		})},
		{"pending activation target reserved OMEGA", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "pending_activation", "idempotency_key": "k", "target": "OMEGA", "message_id": "msg-0123456789abcdef", "reason": "r"}}
		})},
		{"pending activation contradictory subject", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "pending_activation", "idempotency_key": "k", "target": "charlie", "message_id": "msg-0123456789abcdef", "reason": "r", "subject": "s"}}
		})},
		{"pending activation contradictory reply_to", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "pending_activation", "idempotency_key": "k", "target": "charlie", "message_id": "msg-0123456789abcdef", "reason": "r", "reply_to": "msg-0123456789abcdef"}}
		})},
		{"pending activation variant without model", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "pending_activation", "idempotency_key": "k", "target": "charlie", "message_id": "msg-0123456789abcdef", "reason": "r", "variant": "max"}}
		})},
		{"commission invalid UTF-8 reference", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "sent", "message_id": "msg-0123456789abcdef", "reference": "https://example.com/\xff"}}
		})},
		{"commission invalid UTF-8 body", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "sent", "message_id": "msg-0123456789abcdef", "body": "bad\xffbody"}}
		})},
		{"commission missing identifiers", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "done"}}
		})},
		{"commission model without variant", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "pending_activation", "idempotency_key": "k", "model": "test/model"}}
		})},
		{"commission bad model", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "pending_activation", "idempotency_key": "k", "model": "model", "variant": "max"}}
		})},
		{"commission bad variant", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "pending_activation", "idempotency_key": "k", "model": "test/model", "variant": "bad variant"}}
		})},
		{"commission bad reference", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "sent", "message_id": "msg-0123456789abcdef", "reference": "file:///etc/passwd"}}
		})},
		{"commission long target", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "sent", "message_id": "msg-0123456789abcdef", "target": strings.Repeat("t", 65)}}
		})},
		{"commission long subject", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "sent", "message_id": "msg-0123456789abcdef", "subject": strings.Repeat("s", 201)}}
		})},
		{"commission long body", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "sent", "message_id": "msg-0123456789abcdef", "body": strings.Repeat("b", 1025)}}
		})},
		{"commission long reason", mutate(func(a map[string]interface{}) {
			a["active_commissions"] = []interface{}{map[string]interface{}{"status": "sent", "message_id": "msg-0123456789abcdef", "reason": strings.Repeat("r", 129)}}
		})},
		{"invalid authority ref", mutate(func(a map[string]interface{}) { a["authority_references"] = []interface{}{"mpm://system/configure"} })},
		{"invalid authority ref http", mutate(func(a map[string]interface{}) { a["authority_references"] = []interface{}{"http://example.com"} })},
		{"invalid authority ref relative", mutate(func(a map[string]interface{}) { a["authority_references"] = []interface{}{"relative/path"} })},
		{"control authority ref", mutate(func(a map[string]interface{}) { a["authority_references"] = []interface{}{"https://example.com/a\nb"} })},
		{"wrong authority type", mutate(func(a map[string]interface{}) { a["authority_references"] = []interface{}{42} })},
		{"too many evidence refs", mutate(func(a map[string]interface{}) {
			items := make([]interface{}, 17)
			for i := range items {
				items[i] = "https://example.com/evidence"
			}
			a["evidence_references"] = items
		})},
		{"too many hypotheses", mutate(func(a map[string]interface{}) {
			items := make([]interface{}, 9)
			for i := range items {
				items[i] = "h"
			}
			a["hypotheses"] = items
		})},
		{"unknown field", mutate(func(a map[string]interface{}) { a["extra"] = "x" })},
	}
	for _, k := range []string{"project_id", "agent_id", "agent", "thread_id", "thread", "focus", "address", "sender", "recipient", "owner", "native_session_id", "epoch", "receipt", "workspace", "provider", "prompt", "state"} {
		cases = append(cases, struct {
			name string
			args map[string]interface{}
		}{"override " + k, mutate(func(a map[string]interface{}) { a[k] = "override" })})
	}
	// Total content >4096 bytes with every individual field within bounds.
	cases = append(cases, struct {
		name string
		args map[string]interface{}
	}{"total content oversize", mutate(func(a map[string]interface{}) {
		items := make([]interface{}, 12)
		for i := range items {
			items[i] = strings.Repeat("x", 400)
		}
		a["verified_baseline"] = items
	})})

	for _, tc := range cases {
		if _, err := ValidateAndTranslate("omega_working_context_replace", tc.args, cfg); err == nil {
			t.Errorf("%s: expected refusal, got acceptance", tc.name)
		}
	}

	for _, mutateCfg := range []func(*config.Config){
		func(c *config.Config) { c.Identity.AgentID = "alpha" },
		func(c *config.Config) { c.Identity.Address = "alpha" },
		func(c *config.Config) { c.Identity.ProjectID = "cpj-0000000000000000" },
	} {
		drifted := workingContextPolicyConfig()
		mutateCfg(drifted)
		if _, err := ValidateAndTranslate("omega_working_context_replace", base(), drifted); err == nil {
			t.Error("replace accepted under drifted fixed identity")
		}
	}
}

func TestWorkingContextPendingEnvelopesAndReplyMapping(t *testing.T) {
	cfg := workingContextPolicyConfig()
	args := workingContextValidArgs()
	args["active_commissions"] = []interface{}{
		map[string]interface{}{
			"status": "pending_reply", "idempotency_key": "reply-key-1",
			"reply_to": "msg-0123456789abcdef", "subject": "Re: GO",
			"body": "reply body", "reference": "https://github.com/flowbyte-com/mpm/pull/337",
		},
		map[string]interface{}{
			"status": "pending_activation", "idempotency_key": "act-key-1",
			"target": "charlie", "message_id": "msg-0123456789abcdef",
			"reason": "independent review", "model": "test/model", "variant": "max",
		},
	}
	call, err := ValidateAndTranslate("omega_working_context_replace", args, cfg)
	if err != nil {
		t.Fatalf("valid pending reply/activation envelopes refused: %v", err)
	}
	commissions, ok := call.Params["active_commissions"].([]workingContextCommissionDoc)
	if !ok || len(commissions) != 2 {
		t.Fatalf("commissions = %#v", call.Params["active_commissions"])
	}
	replyEntry := commissions[0]
	if replyEntry.Status != "pending_reply" || replyEntry.ReplyTo != "msg-0123456789abcdef" || replyEntry.IdempotencyKey != "reply-key-1" {
		t.Fatalf("pending_reply envelope = %+v", replyEntry)
	}
	// Recover the reply through the actual gateway mapping: the stored
	// reply_to becomes the backend reply message_id while the exact stored
	// body/reference/subject/key are preserved for idempotent retry.
	replyArgs := map[string]interface{}{
		"message_id": replyEntry.ReplyTo, "subject": replyEntry.Subject,
		"body": replyEntry.Body, "reference": replyEntry.Reference,
		"idempotency_key": replyEntry.IdempotencyKey,
	}
	replyCall, err := ValidateAndTranslate("omega_pigeonhole_reply", replyArgs, cfg)
	if err != nil {
		t.Fatalf("pending_reply envelope did not map to reply: %v", err)
	}
	if replyCall.Tool != "mpm_pigeonhole" || replyCall.Action != "reply" {
		t.Fatalf("reply mapping = %+v", replyCall)
	}
	if replyCall.Params["message_id"] != "msg-0123456789abcdef" ||
		replyCall.Params["body"] != "reply body" ||
		replyCall.Params["reference"] != "https://github.com/flowbyte-com/mpm/pull/337" ||
		replyCall.Params["idempotency_key"] != "reply-key-1" ||
		replyCall.Params["sender"] != "omega" {
		t.Fatalf("reply params = %+v", replyCall.Params)
	}

	actEntry := commissions[1]
	actArgs := map[string]interface{}{
		"target": actEntry.Target, "message_id": actEntry.MessageID,
		"reason": actEntry.Reason, "model": actEntry.Model,
		"variant": actEntry.Variant, "idempotency_key": actEntry.IdempotencyKey,
	}
	if _, err := ValidateAndTranslate("omega_activation_request", actArgs, cfg); err != nil {
		t.Fatalf("pending_activation envelope did not map to activation request: %v", err)
	}

	// Revoked live authority blocks recovery mapping: a target removed from
	// the trusted recipient allowlist cannot be reached by either a pending
	// send or a pending activation.
	revoked := workingContextPolicyConfig()
	revoked.Correspondence.AllowedRecipients = nil
	sendArgs := map[string]interface{}{
		"recipient": "alpha", "subject": "GO", "body": "implement #336", "idempotency_key": "commission-1",
	}
	if _, err := ValidateAndTranslate("omega_pigeonhole_send", sendArgs, revoked); err == nil {
		t.Fatal("pending send mapped with revoked recipient allowlist")
	}
	actArgs["target"] = "charlie"
	if _, err := ValidateAndTranslate("omega_activation_request", actArgs, revoked); err == nil {
		t.Fatal("pending activation mapped with revoked target allowlist")
	}
}

func pendingRecoveryActualArgs(op string, commission map[string]interface{}) map[string]interface{} {
	args := map[string]interface{}{}
	for k, v := range commission {
		if k == "status" {
			continue
		}
		if op == "omega_pigeonhole_send" && k == "target" {
			continue
		}
		if op == "omega_pigeonhole_reply" && k == "reply_to" {
			continue
		}
		args[k] = v
	}
	switch op {
	case "omega_pigeonhole_send":
		if v, ok := commission["target"]; ok {
			args["recipient"] = v
		}
	case "omega_pigeonhole_reply":
		if v, ok := commission["reply_to"]; ok {
			args["message_id"] = v
		}
	}
	return args
}

// TestPendingRecoveryValidationParityWithActualGatewayOperations compares the
// pending_send/pending_reply/pending_activation field validation with the
// actual gateway operations they replay through. Live authority checks
// (recipient/target allowlist, activation policy/provenance) are excluded by
// configuring the allowlist for the test targets; every accepted pending
// envelope must translate to its actual operation unchanged.
func TestPendingRecoveryValidationParityWithActualGatewayOperations(t *testing.T) {
	cfg := workingContextPolicyConfig()
	cfg.Correspondence.AllowedRecipients = []string{"alpha", "charlie", "bravo"}

	sendBase := func() map[string]interface{} {
		return map[string]interface{}{
			"status": "pending_send", "idempotency_key": "k",
			"target": "alpha", "subject": "s", "body": "b",
		}
	}
	replyBase := func() map[string]interface{} {
		return map[string]interface{}{
			"status": "pending_reply", "idempotency_key": "k",
			"reply_to": "msg-0123456789abcdef", "body": "b",
		}
	}
	actBase := func() map[string]interface{} {
		return map[string]interface{}{
			"status": "pending_activation", "idempotency_key": "k",
			"target": "charlie", "message_id": "msg-0123456789abcdef", "reason": "r",
		}
	}
	mut := func(base map[string]interface{}, fn func(map[string]interface{})) map[string]interface{} {
		out := map[string]interface{}{}
		for k, v := range base {
			out[k] = v
		}
		fn(out)
		return out
	}

	type parityCase struct {
		name        string
		op          string
		commission  map[string]interface{}
		wantPending bool
		wantActual  bool
	}
	cases := []parityCase{
		// pending_send
		{"send valid body", "omega_pigeonhole_send", sendBase(), true, true},
		{"send valid https reference", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) {
			m["reference"] = "https://github.com/flowbyte-com/mpm/pull/337"
		}), true, true},
		{"send valid typed mpm reference without body", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) {
			delete(m, "body")
			m["reference"] = "mpm://memory/0123456789abcdef"
		}), true, true},
		{"send missing target", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) { delete(m, "target") }), false, false},
		{"send missing subject", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) { delete(m, "subject") }), false, false},
		{"send missing body and reference", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) { delete(m, "body") }), false, false},
		{"send missing key", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) { delete(m, "idempotency_key") }), false, false},
		{"send whitespace target", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) { m["target"] = "   " }), false, false},
		{"send oversize target", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) { m["target"] = strings.Repeat("t", 65) }), false, false},
		{"send whitespace subject", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) { m["subject"] = "   " }), false, false},
		{"send oversize subject", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) { m["subject"] = strings.Repeat("s", 201) }), false, false},
		{"send control subject", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) { m["subject"] = "bad\x01subject" }), false, false},
		{"send body above compact bound passes actual", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) { m["body"] = strings.Repeat("b", 1025) }), false, true},
		{"send body above actual bound", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) { m["body"] = strings.Repeat("b", 16385) }), false, false},
		{"send decision reference", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) { m["reference"] = "mpm://decision/abc123" }), false, false},
		{"send evidence reference", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) { m["reference"] = "mpm://evidence/abc123" }), false, false},
		{"send http reference", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) { m["reference"] = "http://example.com/ref" }), false, false},
		{"send reference above compact bound passes actual", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) {
			m["reference"] = "https://example.com/" + strings.Repeat("r", 500)
		}), false, true},
		{"send reference above actual bound", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) {
			m["reference"] = "https://example.com/" + strings.Repeat("r", 2048)
		}), false, false},
		{"send whitespace key", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) { m["idempotency_key"] = "   " }), false, false},
		{"send oversize key", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) { m["idempotency_key"] = strings.Repeat("k", 129) }), false, false},
		{"send control key", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) { m["idempotency_key"] = "bad\nkey" }), false, false},
		{"send contradictory reply_to", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) { m["reply_to"] = "msg-0123456789abcdef" }), false, false},
		{"send contradictory message_id", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) { m["message_id"] = "msg-0123456789abcdef" }), false, false},
		{"send contradictory receipt", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) { m["receipt"] = "req-0123456789abcdef" }), false, false},
		{"send contradictory reason", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) { m["reason"] = "r" }), false, false},
		{"send contradictory model pair", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) {
			m["model"] = "test/model"
			m["variant"] = "max"
		}), false, false},
		{"send non-string target", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) { m["target"] = 7 }), false, false},
		{"send non-string subject", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) { m["subject"] = 7 }), false, false},
		{"send non-string body", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) { m["body"] = 7 }), false, false},
		{"send non-string reference", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) { m["reference"] = 7 }), false, false},
		{"send non-string key", "omega_pigeonhole_send", mut(sendBase(), func(m map[string]interface{}) { m["idempotency_key"] = 7 }), false, false},

		// pending_reply
		{"reply valid body", "omega_pigeonhole_reply", replyBase(), true, true},
		{"reply valid subject and https reference", "omega_pigeonhole_reply", mut(replyBase(), func(m map[string]interface{}) {
			m["subject"] = "Re: status"
			m["reference"] = "https://github.com/flowbyte-com/mpm/pull/337"
		}), true, true},
		{"reply valid typed mpm reference without body", "omega_pigeonhole_reply", mut(replyBase(), func(m map[string]interface{}) {
			delete(m, "body")
			m["reference"] = "mpm://work/0123456789abcdef"
		}), true, true},
		{"reply missing reply_to", "omega_pigeonhole_reply", mut(replyBase(), func(m map[string]interface{}) { delete(m, "reply_to") }), false, false},
		{"reply bad reply_to", "omega_pigeonhole_reply", mut(replyBase(), func(m map[string]interface{}) { m["reply_to"] = "msg-xyz" }), false, false},
		{"reply missing body and reference", "omega_pigeonhole_reply", mut(replyBase(), func(m map[string]interface{}) { delete(m, "body") }), false, false},
		{"reply whitespace subject", "omega_pigeonhole_reply", mut(replyBase(), func(m map[string]interface{}) { m["subject"] = "   " }), false, true},
		{"reply oversize subject", "omega_pigeonhole_reply", mut(replyBase(), func(m map[string]interface{}) { m["subject"] = strings.Repeat("s", 201) }), false, false},
		{"reply control subject", "omega_pigeonhole_reply", mut(replyBase(), func(m map[string]interface{}) { m["subject"] = "bad\x01subject" }), false, false},
		{"reply decision reference", "omega_pigeonhole_reply", mut(replyBase(), func(m map[string]interface{}) { m["reference"] = "mpm://decision/abc123" }), false, false},
		{"reply evidence reference", "omega_pigeonhole_reply", mut(replyBase(), func(m map[string]interface{}) { m["reference"] = "mpm://evidence/abc123" }), false, false},
		{"reply reference above compact bound passes actual", "omega_pigeonhole_reply", mut(replyBase(), func(m map[string]interface{}) {
			m["reference"] = "https://example.com/" + strings.Repeat("r", 500)
		}), false, true},
		{"reply reference above actual bound", "omega_pigeonhole_reply", mut(replyBase(), func(m map[string]interface{}) {
			m["reference"] = "https://example.com/" + strings.Repeat("r", 2048)
		}), false, false},
		{"reply body above compact bound passes actual", "omega_pigeonhole_reply", mut(replyBase(), func(m map[string]interface{}) { m["body"] = strings.Repeat("b", 1025) }), false, true},
		{"reply body control", "omega_pigeonhole_reply", mut(replyBase(), func(m map[string]interface{}) { m["body"] = "bad\x01body" }), false, false},
		{"reply whitespace key", "omega_pigeonhole_reply", mut(replyBase(), func(m map[string]interface{}) { m["idempotency_key"] = "   " }), false, false},
		{"reply oversize key", "omega_pigeonhole_reply", mut(replyBase(), func(m map[string]interface{}) { m["idempotency_key"] = strings.Repeat("k", 129) }), false, false},
		{"reply contradictory target", "omega_pigeonhole_reply", mut(replyBase(), func(m map[string]interface{}) { m["target"] = "alpha" }), false, false},
		{"reply contradictory reason", "omega_pigeonhole_reply", mut(replyBase(), func(m map[string]interface{}) { m["reason"] = "r" }), false, false},
		{"reply contradictory model pair", "omega_pigeonhole_reply", mut(replyBase(), func(m map[string]interface{}) {
			m["model"] = "test/model"
			m["variant"] = "max"
		}), false, false},
		{"reply non-string reply_to", "omega_pigeonhole_reply", mut(replyBase(), func(m map[string]interface{}) { m["reply_to"] = 7 }), false, false},
		{"reply non-string subject", "omega_pigeonhole_reply", mut(replyBase(), func(m map[string]interface{}) { m["subject"] = 7 }), false, false},
		{"reply non-string body", "omega_pigeonhole_reply", mut(replyBase(), func(m map[string]interface{}) { m["body"] = 7 }), false, false},
		{"reply non-string reference", "omega_pigeonhole_reply", mut(replyBase(), func(m map[string]interface{}) { m["reference"] = 7 }), false, false},
		{"reply non-string key", "omega_pigeonhole_reply", mut(replyBase(), func(m map[string]interface{}) { m["idempotency_key"] = 7 }), false, false},

		// pending_activation
		{"activation valid base", "omega_activation_request", actBase(), true, true},
		{"activation valid model and variant", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) {
			m["model"] = "test/model"
			m["variant"] = "max"
		}), true, true},
		{"activation target bad grammar", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) { m["target"] = "bad target" }), false, false},
		{"activation target reserved omega", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) { m["target"] = "omega" }), false, false},
		{"activation target reserved Omega", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) { m["target"] = "Omega" }), false, false},
		{"activation target reserved OMEGA", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) { m["target"] = "OMEGA" }), false, false},
		{"activation target leading space", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) { m["target"] = " charlie" }), false, false},
		{"activation target trailing space", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) { m["target"] = "charlie " }), false, false},
		{"activation target oversize", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) { m["target"] = strings.Repeat("t", 65) }), false, false},
		{"activation missing target", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) { delete(m, "target") }), false, false},
		{"activation missing message_id", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) { delete(m, "message_id") }), false, false},
		{"activation bad message_id", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) { m["message_id"] = "msg-xyz" }), false, false},
		{"activation missing reason", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) { delete(m, "reason") }), false, false},
		{"activation whitespace reason", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) { m["reason"] = "   " }), false, false},
		{"activation oversize reason", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) { m["reason"] = strings.Repeat("r", 129) }), false, false},
		{"activation control reason", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) { m["reason"] = "bad\x01reason" }), false, false},
		{"activation missing key", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) { delete(m, "idempotency_key") }), false, false},
		{"activation whitespace key", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) { m["idempotency_key"] = "   " }), false, false},
		{"activation oversize key", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) { m["idempotency_key"] = strings.Repeat("k", 129) }), false, false},
		{"activation model without variant", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) { m["model"] = "test/model" }), false, false},
		{"activation variant without model", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) { m["variant"] = "max" }), false, false},
		{"activation bad model", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) {
			m["model"] = "model"
			m["variant"] = "max"
		}), false, false},
		{"activation model with variant suffix", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) {
			m["model"] = "test/model#max"
			m["variant"] = "max"
		}), false, false},
		{"activation oversize model", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) {
			m["model"] = "test/" + strings.Repeat("m", 255)
			m["variant"] = "max"
		}), false, false},
		{"activation bad variant", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) {
			m["model"] = "test/model"
			m["variant"] = "bad variant"
		}), false, false},
		{"activation contradictory subject", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) { m["subject"] = "s" }), false, false},
		{"activation contradictory body", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) { m["body"] = "b" }), false, false},
		{"activation contradictory reference", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) { m["reference"] = "https://example.com/ref" }), false, false},
		{"activation contradictory reply_to", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) { m["reply_to"] = "msg-0123456789abcdef" }), false, false},
		{"activation contradictory receipt", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) { m["receipt"] = "req-0123456789abcdef" }), false, false},
		{"activation non-string target", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) { m["target"] = 7 }), false, false},
		{"activation non-string message_id", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) { m["message_id"] = 7 }), false, false},
		{"activation non-string reason", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) { m["reason"] = 7 }), false, false},
		{"activation non-string key", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) { m["idempotency_key"] = 7 }), false, false},
		{"activation non-string model", "omega_activation_request", mut(actBase(), func(m map[string]interface{}) {
			m["model"] = 7
			m["variant"] = "max"
		}), false, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, perr := ValidateAndTranslate("omega_working_context_replace", map[string]interface{}{
				"expected_revision":  float64(0),
				"idempotency_key":    "parity-key",
				"objective":          "parity",
				"active_commissions": []interface{}{tc.commission},
			}, cfg)
			pendingOK := perr == nil
			if pendingOK != tc.wantPending {
				t.Errorf("working-context pending acceptance = %v (err=%v), want %v", pendingOK, perr, tc.wantPending)
			}
			actualArgs := pendingRecoveryActualArgs(tc.op, tc.commission)
			_, aerr := ValidateAndTranslate(tc.op, actualArgs, cfg)
			actualOK := aerr == nil
			if actualOK != tc.wantActual {
				t.Errorf("actual %s acceptance = %v (err=%v), want %v", tc.op, actualOK, aerr, tc.wantActual)
			}
			if pendingOK && !actualOK {
				t.Errorf("pending envelope accepted but exact actual replay refused: %v", aerr)
			}
		})
	}

	// Context-only decision/evidence references remain valid outside pending
	// send/reply recovery envelopes.
	ctxArgs := workingContextValidArgs()
	ctxArgs["authority_references"] = []interface{}{"mpm://decision/0123456789abcdef", "mpm://evidence/0123456789abcdef"}
	ctxArgs["evidence_references"] = []interface{}{"mpm://evidence/0123456789abcdef", "mpm://decision/0123456789abcdef"}
	ctxArgs["active_commissions"] = []interface{}{map[string]interface{}{
		"status": "sent", "message_id": "msg-0123456789abcdef", "reference": "mpm://evidence/0123456789abcdef",
	}}
	if _, err := ValidateAndTranslate("omega_working_context_replace", ctxArgs, cfg); err != nil {
		t.Fatalf("context-only decision/evidence references refused: %v", err)
	}
}

func TestPendingRecoveryExactEnvelopeMapsToActualGatewayOperations(t *testing.T) {
	cfg := workingContextPolicyConfig()
	cfg.Correspondence.AllowedRecipients = []string{"alpha", "charlie", "bravo"}

	args := workingContextValidArgs()
	args["active_commissions"] = []interface{}{
		map[string]interface{}{
			"status": "pending_send", "idempotency_key": "send-key-1",
			"target": "alpha", "subject": "GO", "body": "implement",
			"reference": "mpm://memory/0123456789abcdef",
		},
		map[string]interface{}{
			"status": "pending_reply", "idempotency_key": "reply-key-1",
			"reply_to": "msg-1111111111111111", "subject": "Re: GO",
			"body": "reply body", "reference": "mpm://work/0123456789abcdef",
		},
		map[string]interface{}{
			"status": "pending_activation", "idempotency_key": "act-key-1",
			"target": "charlie", "message_id": "msg-2222222222222222",
			"reason": "independent review", "model": "test/model", "variant": "max",
		},
	}
	replaceCall, err := ValidateAndTranslate("omega_working_context_replace", args, cfg)
	if err != nil {
		t.Fatalf("valid pending envelopes refused: %v", err)
	}
	commissions, ok := replaceCall.Params["active_commissions"].([]workingContextCommissionDoc)
	if !ok || len(commissions) != 3 {
		t.Fatalf("commissions = %#v", replaceCall.Params["active_commissions"])
	}

	sendEntry := commissions[0]
	sendCall, err := ValidateAndTranslate("omega_pigeonhole_send", map[string]interface{}{
		"recipient": sendEntry.Target, "subject": sendEntry.Subject, "body": sendEntry.Body,
		"reference": sendEntry.Reference, "idempotency_key": sendEntry.IdempotencyKey,
	}, cfg)
	if err != nil {
		t.Fatalf("pending_send exact envelope refused: %v", err)
	}
	if sendCall.Tool != "mpm_pigeonhole" || sendCall.Action != "send" ||
		sendCall.Params["recipient"] != "alpha" || sendCall.Params["subject"] != "GO" ||
		sendCall.Params["body"] != "implement" || sendCall.Params["reference"] != "mpm://memory/0123456789abcdef" ||
		sendCall.Params["idempotency_key"] != "send-key-1" || sendCall.Params["sender"] != "omega" {
		t.Fatalf("send map = %+v", sendCall)
	}

	replyEntry := commissions[1]
	replyCall, err := ValidateAndTranslate("omega_pigeonhole_reply", map[string]interface{}{
		"message_id": replyEntry.ReplyTo, "subject": replyEntry.Subject, "body": replyEntry.Body,
		"reference": replyEntry.Reference, "idempotency_key": replyEntry.IdempotencyKey,
	}, cfg)
	if err != nil {
		t.Fatalf("pending_reply exact envelope refused: %v", err)
	}
	if replyCall.Tool != "mpm_pigeonhole" || replyCall.Action != "reply" ||
		replyCall.Params["message_id"] != "msg-1111111111111111" || replyCall.Params["subject"] != "Re: GO" ||
		replyCall.Params["body"] != "reply body" || replyCall.Params["reference"] != "mpm://work/0123456789abcdef" ||
		replyCall.Params["idempotency_key"] != "reply-key-1" || replyCall.Params["sender"] != "omega" {
		t.Fatalf("reply map = %+v", replyCall)
	}

	actEntry := commissions[2]
	actCall, err := ValidateAndTranslate("omega_activation_request", map[string]interface{}{
		"target": actEntry.Target, "message_id": actEntry.MessageID, "reason": actEntry.Reason,
		"idempotency_key": actEntry.IdempotencyKey, "model": actEntry.Model, "variant": actEntry.Variant,
	}, cfg)
	if err != nil {
		t.Fatalf("pending_activation exact envelope refused: %v", err)
	}
	if actCall.Tool != "mpm_activation" || actCall.Action != "request" ||
		actCall.Params["target"] != "charlie" || actCall.Params["message_id"] != "msg-2222222222222222" ||
		actCall.Params["reason"] != "independent review" || actCall.Params["idempotency_key"] != "act-key-1" ||
		actCall.Params["model"] != "test/model" || actCall.Params["variant"] != "max" {
		t.Fatalf("activation map = %+v", actCall)
	}
}
