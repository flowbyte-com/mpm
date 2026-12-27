package policy

import (
	"strings"
	"testing"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
)

func TestLogsPolicyTranslationFixedScopeAndValidation(t *testing.T) {
	cfg := testConfigWithIdentity()
	call, err := ValidateAndTranslate("omega_logs", map[string]interface{}{
		"source": "activation", "severity": "warn", "since": float64(1700000000),
		"until": "2024-01-02T00:00:00Z", "session": "native-fixed", "limit": float64(7), "cursor": "opaque-cursor",
	}, cfg)
	if err != nil {
		t.Fatalf("valid omega_logs refused: %v", err)
	}
	if call.Tool != "mpm_system" || call.Action != "logs" {
		t.Fatalf("translation = %s/%s", call.Tool, call.Action)
	}
	p := call.Params
	if p["project_id"] != fixedActivationProjectID || p["agent_id"] != "omega" {
		t.Fatalf("fixed identity params = %+v", p)
	}
	if p["source"] != "activation" || p["severity"] != "warn" || p["session"] != "native-fixed" ||
		p["limit"] != 7 || p["cursor"] != "opaque-cursor" {
		t.Fatalf("translated params = %+v", p)
	}
	if p["since"] != int64(1700000000) || p["until"] != int64(1704153600) {
		t.Fatalf("time translation = %+v", p)
	}
	// Default limit is bounded to 25.
	def, err := ValidateAndTranslate("omega_logs", map[string]interface{}{}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if def.Params["source"] != "all" || def.Params["limit"] != 25 {
		t.Fatalf("defaults = %+v", def.Params)
	}
	// Source enum accepts denied local-only names for truthful status.
	if _, err := ValidateAndTranslate("omega_logs", map[string]interface{}{"source": "mirror"}, cfg); err != nil {
		t.Fatalf("explicit local-only source should translate to denied status: %v", err)
	}
	// Overrides and malformed inputs refused before backend.
	bad := []struct {
		name string
		args map[string]interface{}
	}{
		{"project override", map[string]interface{}{"project_id": "cpj-0000000000000000"}},
		{"agent override", map[string]interface{}{"agent_id": "alpha"}},
		{"sender override", map[string]interface{}{"sender": "alpha"}},
		{"path override", map[string]interface{}{"path": "/etc/passwd"}},
		{"unit override", map[string]interface{}{"unit": "ssh.service"}},
		{"journal override", map[string]interface{}{"journal": "all"}},
		{"backend override", map[string]interface{}{"backend": "mpm-memory"}},
		{"tool override", map[string]interface{}{"tool": "mpm_memory"}},
		{"workspace override", map[string]interface{}{"workspace": "/"}},
		{"max_bytes override", map[string]interface{}{"max_bytes": float64(999999)}},
		{"follow", map[string]interface{}{"follow": true}},
		{"unknown field", map[string]interface{}{"unknown": "x"}},
		{"source unknown", map[string]interface{}{"source": "syslog"}},
		{"severity unknown", map[string]interface{}{"severity": "fatal"}},
		{"limit zero", map[string]interface{}{"limit": float64(0)}},
		{"limit over", map[string]interface{}{"limit": float64(26)}},
		{"limit fractional", map[string]interface{}{"limit": 2.5}},
		{"since invalid", map[string]interface{}{"since": "not-a-time"}},
		{"since negative", map[string]interface{}{"since": float64(-1)}},
		{"since after until", map[string]interface{}{"since": float64(200), "until": float64(100)}},
		{"session control", map[string]interface{}{"session": "bad\nsession"}},
		{"session too long", map[string]interface{}{"session": strings.Repeat("a", 129)}},
		{"cursor too long", map[string]interface{}{"cursor": strings.Repeat("a", 513)}},
		{"cursor control", map[string]interface{}{"cursor": "bad\ncursor"}},
	}
	for _, c := range bad {
		if _, err := ValidateAndTranslate("omega_logs", c.args, cfg); err == nil {
			t.Errorf("%s: expected refusal", c.name)
		}
	}
	// Drifted identity is refused.
	drifted := *cfg
	drifted.Identity.ProjectID = "cpj-0000000000000000"
	if _, err := ValidateAndTranslate("omega_logs", map[string]interface{}{}, &drifted); err == nil {
		t.Fatal("drifted identity accepted")
	}
}

func testConfigWithIdentity() *config.Config {
	cfg := testConfig()
	cfg.Identity = config.Identity{AgentID: "omega", ProjectID: fixedActivationProjectID, Address: "omega"}
	return cfg
}
