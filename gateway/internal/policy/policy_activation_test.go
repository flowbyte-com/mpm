package policy

import (
	"strings"
	"testing"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
)

func activationPolicyConfig() *config.Config {
	return correspondenceConfig()
}

func TestActivationRequestFixedIdentityAndApprovedPair(t *testing.T) {
	cfg := activationPolicyConfig()
	base := map[string]interface{}{
		"message_id": "msg-0123456789abcdef", "target": "charlie",
		"reason": "commission alpha review", "idempotency_key": "activation-key-1",
	}

	// Omitted model+variant means the target default; no model/variant keys
	// are fabricated or silently defaulted by the gateway.
	call, err := ValidateAndTranslate("omega_activation_request", base, cfg)
	if err != nil {
		t.Fatalf("default selection refused: %v", err)
	}
	if call.Tool != "mpm_activation" || call.Action != "request" {
		t.Fatalf("unexpected backend call: %+v", call)
	}
	if call.Params["project_id"] != cfg.Identity.ProjectID {
		t.Fatalf("project not fixed from trusted config: %+v", call.Params)
	}
	for _, key := range []string{"target", "message_id", "reason", "idempotency_key"} {
		if call.Params[key] != base[key] {
			t.Fatalf("param %s = %v, want %v", key, call.Params[key], base[key])
		}
	}
	if _, present := call.Params["model"]; present {
		t.Fatalf("omitted model fabricated: %+v", call.Params)
	}
	if _, present := call.Params["variant"]; present {
		t.Fatalf("omitted variant fabricated: %+v", call.Params)
	}

	// Explicit exact model+variant pair is passed verbatim for the backend
	// to validate against the locally armed operator policy.
	pair := map[string]interface{}{
		"message_id": "msg-0123456789abcdef", "target": "charlie",
		"reason": "commission alpha review", "idempotency_key": "activation-key-2",
		"model": "opencode-go/deepseek-v4.1-flash", "variant": "max",
	}
	call, err = ValidateAndTranslate("omega_activation_request", pair, cfg)
	if err != nil {
		t.Fatalf("approved-shaped pair refused: %v", err)
	}
	if call.Params["model"] != pair["model"] || call.Params["variant"] != pair["variant"] {
		t.Fatalf("model/variant not passed through: %+v", call.Params)
	}

	// Every non-charlie target contract check below uses the existing
	// correspondence recipient allowlist.
	bravo := map[string]interface{}{
		"message_id": "msg-0123456789abcdef", "target": "bravo",
		"reason": "r", "idempotency_key": "k",
	}
	if _, err := ValidateAndTranslate("omega_activation_request", bravo, cfg); err != nil {
		t.Fatalf("allowlisted recipient bravo refused at gateway boundary: %v", err)
	}
}

func TestActivationRequestRefusals(t *testing.T) {
	cfg := activationPolicyConfig()
	base := func() map[string]interface{} {
		return map[string]interface{}{
			"message_id": "msg-0123456789abcdef", "target": "charlie",
			"reason": "commission review", "idempotency_key": "activation-key",
		}
	}
	cases := []struct {
		name string
		args map[string]interface{}
	}{
		{"missing message", map[string]interface{}{"target": "charlie", "reason": "r", "idempotency_key": "k"}},
		{"invalid message", map[string]interface{}{"message_id": "msg-xyz", "target": "charlie", "reason": "r", "idempotency_key": "k"}},
		{"missing target", map[string]interface{}{"message_id": "msg-0123456789abcdef", "reason": "r", "idempotency_key": "k"}},
		{"invalid target", map[string]interface{}{"message_id": "msg-0123456789abcdef", "target": "bad target", "reason": "r", "idempotency_key": "k"}},
		{"reserved omega", map[string]interface{}{"message_id": "msg-0123456789abcdef", "target": "omega", "reason": "r", "idempotency_key": "k"}},
		{"reserved Omega", map[string]interface{}{"message_id": "msg-0123456789abcdef", "target": "Omega", "reason": "r", "idempotency_key": "k"}},
		{"reserved OMEGA", map[string]interface{}{"message_id": "msg-0123456789abcdef", "target": "OMEGA", "reason": "r", "idempotency_key": "k"}},
		{"reserved oMeGa", map[string]interface{}{"message_id": "msg-0123456789abcdef", "target": "oMeGa", "reason": "r", "idempotency_key": "k"}},
		{"malformed leading punctuation", map[string]interface{}{"message_id": "msg-0123456789abcdef", "target": "-echo", "reason": "r", "idempotency_key": "k"}},
		{"malformed slash", map[string]interface{}{"message_id": "msg-0123456789abcdef", "target": "echo/gamma", "reason": "r", "idempotency_key": "k"}},
		{"malformed too long", map[string]interface{}{"message_id": "msg-0123456789abcdef", "target": strings.Repeat("y", 65), "reason": "r", "idempotency_key": "k"}},
		{"malformed non-ascii", map[string]interface{}{"message_id": "msg-0123456789abcdef", "target": "écho", "reason": "r", "idempotency_key": "k"}},
		{"target outside recipient allowlist", map[string]interface{}{"message_id": "msg-0123456789abcdef", "target": "alpha", "reason": "r", "idempotency_key": "k"}},
		{"case alias not on exact recipient allowlist", map[string]interface{}{"message_id": "msg-0123456789abcdef", "target": "Charlie", "reason": "r", "idempotency_key": "k"}},
		{"empty reason", map[string]interface{}{"message_id": "msg-0123456789abcdef", "target": "charlie", "reason": " ", "idempotency_key": "k"}},
		{"control reason", map[string]interface{}{"message_id": "msg-0123456789abcdef", "target": "charlie", "reason": "bad\nreason", "idempotency_key": "k"}},
		{"missing key", map[string]interface{}{"message_id": "msg-0123456789abcdef", "target": "charlie", "reason": "r"}},
		{"model without variant", func() map[string]interface{} { a := base(); a["model"] = "p/m"; return a }()},
		{"variant without model", func() map[string]interface{} { a := base(); a["variant"] = "max"; return a }()},
		{"model with hash variant", func() map[string]interface{} { a := base(); a["model"] = "p/m#max"; a["variant"] = "max"; return a }()},
		{"model without provider slash", func() map[string]interface{} { a := base(); a["model"] = "model"; a["variant"] = "max"; return a }()},
		{"invalid variant", func() map[string]interface{} { a := base(); a["model"] = "p/m"; a["variant"] = "bad variant"; return a }()},
		{"unknown field", func() map[string]interface{} { a := base(); a["extra"] = "x"; return a }()},
	}
	for _, k := range []string{"project_id", "sender", "address", "owner", "native_session_id", "epoch", "receipt", "workspace", "agent", "provider", "prompt"} {
		args := base()
		args[k] = "override"
		cases = append(cases, struct {
			name string
			args map[string]interface{}
		}{"override " + k, args})
	}
	for _, tc := range cases {
		if _, err := ValidateAndTranslate("omega_activation_request", tc.args, cfg); err == nil {
			t.Errorf("%s: expected refusal, got acceptance", tc.name)
		}
	}

	// Fixed identity is trusted config; a drifted config cannot expose the op.
	drifted := activationPolicyConfig()
	drifted.Identity.AgentID = "alpha"
	valid := base()
	if _, err := ValidateAndTranslate("omega_activation_request", valid, drifted); err == nil {
		t.Fatal("activation request accepted under drifted identity")
	}
	wrongProject := activationPolicyConfig()
	wrongProject.Identity.ProjectID = "cpj-0000000000000000"
	if _, err := ValidateAndTranslate("omega_activation_request", valid, wrongProject); err == nil {
		t.Fatal("activation request accepted under drifted project identity")
	}
	noRecipients := activationPolicyConfig()
	noRecipients.Correspondence.AllowedRecipients = nil
	if _, err := ValidateAndTranslate("omega_activation_request", valid, noRecipients); err == nil {
		t.Fatal("activation request accepted with no approved recipient allowlist")
	}
}

func TestActivationStatusPolicyAndReceiptReadback(t *testing.T) {
	cfg := activationPolicyConfig()
	call, err := ValidateAndTranslate("omega_activation_status", map[string]interface{}{}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if call.Tool != "mpm_activation" || call.Action != "status" ||
		call.Params["project_id"] != cfg.Identity.ProjectID {
		t.Fatalf("pilot status routing: %+v", call)
	}
	if _, present := call.Params["receipt"]; present {
		t.Fatalf("empty status fabricated receipt: %+v", call.Params)
	}
	call, err = ValidateAndTranslate("omega_activation_status", map[string]interface{}{
		"receipt": "req-0123456789abcdef",
	}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if call.Params["receipt"] != "req-0123456789abcdef" || call.Params["project_id"] != cfg.Identity.ProjectID {
		t.Fatalf("receipt status routing: %+v", call.Params)
	}
	// Empty optional receipt means pilot readback, not an error.
	call, err = ValidateAndTranslate("omega_activation_status", map[string]interface{}{"receipt": ""}, cfg)
	if err != nil || call.Params["receipt"] != nil {
		t.Fatalf("empty receipt readback: call=%+v err=%v", call, err)
	}

	for _, bad := range []interface{}{"req-xyz", "occ-0123456789abcdef", "req-0123456789ABCDEF", 42} {
		if _, err := ValidateAndTranslate("omega_activation_status", map[string]interface{}{"receipt": bad}, cfg); err == nil {
			t.Errorf("invalid receipt %v accepted", bad)
		}
	}
	args := map[string]interface{}{"unknown": "x"}
	if _, err := ValidateAndTranslate("omega_activation_status", args, cfg); err == nil {
		t.Fatal("unknown status field accepted")
	}
	for _, k := range []string{"project_id", "sender", "owner", "target", "message_id", "address"} {
		args := map[string]interface{}{k: "override"}
		if _, err := ValidateAndTranslate("omega_activation_status", args, cfg); err == nil || !strings.Contains(err.Error(), k) {
			t.Errorf("status override %s accepted or lacked field name: %v", k, err)
		}
	}
}

func TestAdditionalTargetsRequireExplicitRecipientPermission(t *testing.T) {
	cfg := activationPolicyConfig()
	cfg.Correspondence.AllowedRecipients = []string{"alpha", "charlie"}
	for _, target := range []string{"bravo", "delta"} {
		req := map[string]interface{}{
			"message_id": "msg-0123456789abcdef", "target": target,
			"reason": "review", "idempotency_key": target + "-1",
		}
		if _, err := ValidateAndTranslate("omega_activation_request", req, cfg); err == nil {
			t.Fatalf("unlisted %s accepted", target)
		}
		cfg.Correspondence.AllowedRecipients = append(cfg.Correspondence.AllowedRecipients, target)
		call, err := ValidateAndTranslate("omega_activation_request", req, cfg)
		if err != nil {
			t.Fatalf("allowlisted %s refused: %v", target, err)
		}
		if call.Params["target"] != target || call.Params["project_id"] != cfg.Identity.ProjectID {
			t.Fatalf("allowlisted %s translation = %+v", target, call.Params)
		}
	}
}

func TestActivationRequestArbitraryLabelsAndExplicitRecipientGates(t *testing.T) {
	cfg := activationPolicyConfig()
	cfg.Correspondence.AllowedRecipients = []string{"alpha", "charlie"}
	for _, target := range []string{
		"bravo", "delta", "echo", "gamma", "operator", "zeta", "Echo", "lane-3.v2",
	} {
		req := map[string]interface{}{
			"message_id": "msg-0123456789abcdef", "target": target,
			"reason": "review", "idempotency_key": target + "-1",
		}
		if _, err := ValidateAndTranslate("omega_activation_request", req, cfg); err == nil {
			t.Fatalf("unlisted %s accepted", target)
		}
		cfg.Correspondence.AllowedRecipients = append(cfg.Correspondence.AllowedRecipients, target)
		call, err := ValidateAndTranslate("omega_activation_request", req, cfg)
		if err != nil {
			t.Fatalf("explicitly allowlisted %s refused: %v", target, err)
		}
		if call.Params["target"] != target || call.Params["project_id"] != cfg.Identity.ProjectID {
			t.Fatalf("%s translation = %+v", target, call.Params)
		}
		// `operator` is an ordinary label: the fixed trusted identity remains
		// omega and no sender/identity override is fabricated from the target.
		if _, present := call.Params["sender"]; present {
			t.Fatalf("%s translation fabricated sender: %+v", target, call.Params)
		}
	}
	// Adding omega to the recipient allowlist must still never permit it.
	cfg.Correspondence.AllowedRecipients = append(cfg.Correspondence.AllowedRecipients, "omega", "Omega")
	for _, target := range []string{"omega", "Omega", "OMEGA", "oMeGa"} {
		req := map[string]interface{}{
			"message_id": "msg-0123456789abcdef", "target": target,
			"reason": "r", "idempotency_key": "omega-case-" + target,
		}
		if _, err := ValidateAndTranslate("omega_activation_request", req, cfg); err == nil {
			t.Fatalf("reserved target %q accepted even when allowlisted", target)
		}
	}
}
