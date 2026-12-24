package policy

import (
	"testing"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
)

func compactionTestConfig() *config.Config {
	return &config.Config{
		Identity: config.Identity{AgentID: "omega", ProjectID: "cpj-f2fe1ca0fc4475d6", Address: "omega"},
		Limits: config.Limits{
			MaxQueryChars: 300, DefaultLimit: 10, MaxLimit: 25,
			MaxRequestBytes: 8192, MaxResponseBytes: 32768,
			BackendTimeoutMs: 30000, MaxConcurrency: 8,
		},
	}
}

func TestCompactionWakePolicyMappings(t *testing.T) {
	cfg := compactionTestConfig()
	const wakeID = "wk-0123456789abcdef0123456789abcdef"

	status, err := ValidateAndTranslate("omega_compaction_status", map[string]interface{}{}, cfg)
	if err != nil {
		t.Fatalf("status mapping: %v", err)
	}
	if status.Tool != "mpm_system" || status.Action != "compaction_wake_status" {
		t.Fatalf("status call = %+v", status)
	}
	if status.Params["project_id"] != "cpj-f2fe1ca0fc4475d6" || status.Params["agent_id"] != "omega" {
		t.Fatalf("status identity params = %+v", status.Params)
	}

	dispose, err := ValidateAndTranslate("omega_compaction_dispose", map[string]interface{}{"wake_id": wakeID}, cfg)
	if err != nil {
		t.Fatalf("dispose mapping: %v", err)
	}
	if dispose.Tool != "mpm_system" || dispose.Action != "compaction_wake_dispose" {
		t.Fatalf("dispose call = %+v", dispose)
	}
	if dispose.Params["project_id"] != "cpj-f2fe1ca0fc4475d6" || dispose.Params["agent_id"] != "omega" ||
		dispose.Params["wake_id"] != wakeID || dispose.Params["max_batches"] != 5 {
		t.Fatalf("dispose params = %+v", dispose.Params)
	}
	if _, hasForce := dispose.Params["force"]; hasForce {
		t.Fatalf("dispose params unexpectedly carry force: %+v", dispose.Params)
	}

	explicit, err := ValidateAndTranslate("omega_compaction_dispose", map[string]interface{}{
		"wake_id": wakeID, "max_batches": float64(3),
	}, cfg)
	if err != nil {
		t.Fatalf("explicit max_batches: %v", err)
	}
	if explicit.Params["max_batches"] != 3 {
		t.Fatalf("max_batches = %v, want 3", explicit.Params["max_batches"])
	}

	overrides := []struct {
		name string
		op   string
		args map[string]interface{}
	}{
		{"status identity override", "omega_compaction_status", map[string]interface{}{"project_id": "cpj-0000000000000000"}},
		{"status agent override", "omega_compaction_status", map[string]interface{}{"agent_id": "alpha"}},
		{"status force", "omega_compaction_status", map[string]interface{}{"force": true}},
		{"status unknown field", "omega_compaction_status", map[string]interface{}{"unknown": "x"}},
		{"dispose missing wake", "omega_compaction_dispose", map[string]interface{}{}},
		{"dispose short wake", "omega_compaction_dispose", map[string]interface{}{"wake_id": "wk-short"}},
		{"dispose wrong prefix", "omega_compaction_dispose", map[string]interface{}{"wake_id": "msg-0123456789abcdef"}},
		{"dispose max 0", "omega_compaction_dispose", map[string]interface{}{"wake_id": wakeID, "max_batches": float64(0)}},
		{"dispose max 9", "omega_compaction_dispose", map[string]interface{}{"wake_id": wakeID, "max_batches": float64(9)}},
		{"dispose max negative", "omega_compaction_dispose", map[string]interface{}{"wake_id": wakeID, "max_batches": float64(-1)}},
		{"dispose max fractional", "omega_compaction_dispose", map[string]interface{}{"wake_id": wakeID, "max_batches": 1.5}},
		{"dispose max string", "omega_compaction_dispose", map[string]interface{}{"wake_id": wakeID, "max_batches": "3"}},
		{"dispose force", "omega_compaction_dispose", map[string]interface{}{"wake_id": wakeID, "force": true}},
		{"dispose project override", "omega_compaction_dispose", map[string]interface{}{"wake_id": wakeID, "project_id": "cpj-0000000000000000"}},
		{"dispose agent override", "omega_compaction_dispose", map[string]interface{}{"wake_id": wakeID, "agent_id": "alpha"}},
		{"dispose unknown field", "omega_compaction_dispose", map[string]interface{}{"wake_id": wakeID, "scope": "all"}},
	}
	for _, tc := range overrides {
		if _, err := ValidateAndTranslate(tc.op, tc.args, cfg); err == nil {
			t.Errorf("%s: expected refusal, got acceptance", tc.name)
		}
	}

	drifted := compactionTestConfig()
	drifted.Identity.ProjectID = "cpj-0000000000000000"
	if _, err := ValidateAndTranslate("omega_compaction_status", map[string]interface{}{}, drifted); err == nil {
		t.Error("status accepted with drifted identity")
	}
	if _, err := ValidateAndTranslate("omega_compaction_dispose", map[string]interface{}{"wake_id": wakeID}, drifted); err == nil {
		t.Error("dispose accepted with drifted identity")
	}
}
