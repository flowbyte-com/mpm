package tools

import (
	"encoding/json"
	"strings"
	"testing"

	mpminternal "github.com/flowbyte-com/mpm-core"
)

// TestWakeContextSystemPromptCarriesFiveElements pins the #299 delivery
// correction through the real tool handler: the model-facing system-prompt
// body carries the active directive headlines with a fetch-full-text
// instruction, and the JSON wake payload carries the typed
// active_directives and read_failures fields.
func TestWakeContextSystemPromptCarriesFiveElements(t *testing.T) {
	dm := newTestDMForTools(t)
	dirID, err := dm.SaveMemory("directives",
		"Wake-headline contract has a visible active directive headline.",
		"", []string{"prime_directive"}, nil, nil, true, 10)
	if err != nil {
		t.Fatalf("save directive: %v", err)
	}
	res, err := handleMpmContext(dm, mpminternal.ActiveContext{FrameworkName: "opencode"}, map[string]interface{}{
		"action": "read_wake_context",
		"params": map[string]interface{}{"format": "system-prompt"},
	})
	if err != nil {
		t.Fatalf("system-prompt read: %v", err)
	}
	m, _ := res.(map[string]interface{})
	content, _ := m["content"].(string)
	for _, want := range []string{
		"**Active Directives (",
		"headlines are discovery, not full instruction text",
		"at bootstrap, before substantive work, read the active directives in full with `mpm_context` action `read_directives`",
		"skip a redundant read only if the full current text was already delivered this session",
		"read_directives",
		dirID,
		"Wake-headline contract has a visible active directive headline",
		"**Orientation:** REFUSED missing_agent_context",
	} {
		if !strings.Contains(content, want) {
			t.Fatalf("system-prompt body missing %q:\n%s", want, content)
		}
	}
	// The orientation refusal is explicit and truthful; no identity was
	// invented from cwd, model or host metadata.
	if strings.Contains(content, "**Orientation:** alpha") {
		t.Fatalf("system-prompt fabricated an orientation:\n%s", content)
	}

	full, err := handleMpmContext(dm, mpminternal.ActiveContext{FrameworkName: "opencode"}, map[string]interface{}{
		"action": "read_wake_context",
		"params": map[string]interface{}{},
	})
	if err != nil {
		t.Fatalf("full read: %v", err)
	}
	raw, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"active_directives":[`, `"read_failures":[]`, `"orientation":`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("full wake payload missing %s: %s", want, raw)
		}
	}
}

// TestWakeContextSystemPromptCarriesReadFailures pins the model-facing
// rendering of a non-fatal read failure through the real handler.
func TestWakeContextSystemPromptCarriesReadFailures(t *testing.T) {
	dm := newTestDMForTools(t)
	if _, err := dm.SQLDB().Exec(`DROP VIEW IF EXISTS epistemic_pressure_v`); err != nil {
		t.Fatalf("drop view: %v", err)
	}
	res, err := handleMpmContext(dm, mpminternal.ActiveContext{FrameworkName: "opencode"}, map[string]interface{}{
		"action": "read_wake_context",
		"params": map[string]interface{}{"format": "system-prompt"},
	})
	if err != nil {
		t.Fatalf("system-prompt read: %v", err)
	}
	m, _ := res.(map[string]interface{})
	content, _ := m["content"].(string)
	for _, want := range []string{"**Read Failures (", "epistemic_pressure"} {
		if !strings.Contains(content, want) {
			t.Fatalf("system-prompt body missing %q:\n%s", want, content)
		}
	}
}
