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
