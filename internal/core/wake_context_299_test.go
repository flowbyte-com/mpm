package internal

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestWakeContextActiveDirectivesHeadlineForm pins the #299 correction:
// the injected system-prompt block carries the active directive set in
// headline form with an instruction to fetch full text, independent of
// whether the directives happen to fall inside the 5-row Recent Memories
// window. A crowded recent-memory stream must not hide them.
func TestWakeContextActiveDirectivesHeadlineForm(t *testing.T) {
	dm := NewTestDM(t)
	t.Setenv("MPM_PROVENANCE_FRAMEWORK", "opencode")

	// Crowd the recent-memory window with non-directive rows so directives
	// cannot rely on recentMemories ordering.
	for i := 0; i < 6; i++ {
		if _, err := dm.SaveMemory("memories",
			"recent non-directive memory crowding the wake window",
			"", []string{"test"}, nil, nil, false, 5); err != nil {
			t.Fatalf("save recent memory: %v", err)
		}
	}
	// A framework-scoped directive must be included for opencode and not
	// for another framework.
	customID, err := dm.SaveMemory("directives",
		"Custom 299 directive headline. Full detail body is not inlined here.",
		"", []string{"prime_directive"}, map[string]interface{}{"scope": "framework:opencode"}, nil, true, 10)
	if err != nil {
		t.Fatalf("save directive: %v", err)
	}

	data, err := dm.GatherWakeContextReadOnly()
	if err != nil {
		t.Fatalf("GatherWakeContextReadOnly: %v", err)
	}
	if data.ActiveDirectives == nil {
		t.Fatal("active_directives must be a non-nil array")
	}
	if len(data.ActiveDirectives) == 0 {
		t.Fatal("active_directives is empty")
	}
	found := map[string]WakeContextDirective{}
	for _, d := range data.ActiveDirectives {
		found[d.ID] = d
		if strings.TrimSpace(d.Headline) == "" {
			t.Fatalf("directive %s has an empty headline", d.ID)
		}
	}
	if got, ok := found[customID]; !ok || !strings.Contains(got.Headline, "Custom 299 directive headline") {
		t.Fatalf("framework-scoped directive headline missing: %+v", got)
	}

	rendered := formatWakeContext(data)
	for _, want := range []string{
		"**Active Directives (",
		"headlines are discovery, not full instruction text",
		"at bootstrap, before substantive work, read the active directives in full with `mpm_context` action `read_directives`",
		"skip a redundant read only if the full current text was already delivered this session",
		"read_directives",
		customID,
		"Custom 299 directive headline",
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("system-prompt block missing %q:\n%s", want, rendered)
		}
	}
	if strings.Contains(rendered, "headlines only") {
		t.Fatalf("system-prompt block kept the old headlines-only instruction:\n%s", rendered)
	}

	// JSON wire form carries the same typed field.
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"active_directives":`) {
		t.Fatalf("JSON missing active_directives: %s", raw)
	}

	// Framework scope is respected: another framework does not see the
	// opencode-only directive.
	t.Setenv("MPM_PROVENANCE_FRAMEWORK", "other-framework")
	other, err := dm.GatherWakeContextReadOnly()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range other.ActiveDirectives {
		if d.ID == customID {
			t.Fatalf("framework-scoped directive leaked to another framework")
		}
	}
}

// TestWakeContextReadFailuresAreExplicit pins the per-read failure report:
// a non-fatal read failure must be named in the payload and rendered in the
// system prompt rather than silently omitted.
func TestWakeContextReadFailuresAreExplicit(t *testing.T) {
	dm := NewTestDM(t)
	if _, err := dm.SQLDB().Exec(`DROP VIEW IF EXISTS epistemic_pressure_v`); err != nil {
		t.Fatalf("drop view: %v", err)
	}

	data, err := dm.GatherWakeContextReadOnly()
	if err != nil {
		t.Fatalf("GatherWakeContextReadOnly: %v", err)
	}
	if data.ReadFailures == nil {
		t.Fatal("read_failures must be a non-nil array")
	}
	found := false
	for _, f := range data.ReadFailures {
		if f.Read == "epistemic_pressure" {
			found = true
			if strings.TrimSpace(f.Detail) == "" {
				t.Fatal("failure detail is empty")
			}
		}
	}
	if !found {
		t.Fatalf("expected epistemic_pressure read failure, got %+v", data.ReadFailures)
	}
	rendered := formatWakeContext(data)
	if !strings.Contains(rendered, "**Read Failures (") || !strings.Contains(rendered, "epistemic_pressure") {
		t.Fatalf("system-prompt block missing read failure report:\n%s", rendered)
	}
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"read_failures":[`) {
		t.Fatalf("JSON missing read_failures: %s", raw)
	}
}

// TestWakeContextReadFailuresEmptyOnHealthyRead is the non-vacuity control:
// a healthy gather reports an explicit empty array and no failure section.
func TestWakeContextReadFailuresEmptyOnHealthyRead(t *testing.T) {
	dm := NewTestDM(t)
	data, err := dm.GatherWakeContextReadOnly()
	if err != nil {
		t.Fatal(err)
	}
	if data.ReadFailures == nil || len(data.ReadFailures) != 0 {
		t.Fatalf("healthy read reported failures: %+v", data.ReadFailures)
	}
	rendered := formatWakeContext(data)
	if strings.Contains(rendered, "**Read Failures") {
		t.Fatalf("healthy system-prompt block rendered a failure section:\n%s", rendered)
	}
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"read_failures":[]`) {
		t.Fatalf("healthy JSON must carry an explicit empty read_failures array: %s", raw)
	}
}

// TestWakeOrientationRefusedProse pins the explicit REFUSED wording the
// five-element delivery contract requires when no launch identity exists.
func TestWakeOrientationRefusedProse(t *testing.T) {
	dm := NewTestLocalOnlyDM(t)
	unsetOrientationEnv(t)
	data, err := dm.GatherWakeContextReadOnly()
	if err != nil {
		t.Fatal(err)
	}
	if data.Orientation.Status != string(OrientationMissingAgentContext) {
		t.Fatalf("status = %q", data.Orientation.Status)
	}
	rendered := formatWakeContext(data)
	if !strings.Contains(rendered, "**Orientation:** REFUSED missing_agent_context") {
		t.Fatalf("refusal prose is not explicit: %s", rendered)
	}
}

// TestWakeOrientationExplicitProjectEnvDisambiguatesSameLabel proves the
// automatic-launch contract: MPM_AGENT_ID + MPM_AGENT_PROJECT selects the
// exact project for a label that exists in two registered projects, without
// inferring anything from cwd.
func TestWakeOrientationExplicitProjectEnvDisambiguatesSameLabel(t *testing.T) {
	dm := NewTestLocalOnlyDM(t)
	unsetOrientationEnv(t)
	const projA = "cpj-aaaaaaaaaaaaaaaa"
	const projB = "cpj-bbbbbbbbbbbbbbbb"
	seedOrientation(t, dm, "alpha", projA, "alpha-a", true)
	seedOrientation(t, dm, "alpha", projB, "alpha-b", false)

	t.Setenv(OrientationEnvAgentID, "alpha")
	t.Setenv(OrientationEnvAgentProject, projB)
	data, err := dm.GatherWakeContextReadOnly()
	if err != nil {
		t.Fatal(err)
	}
	o := data.Orientation
	if o.Status != string(OrientationOK) || o.ProjectID != projB || o.Address != "alpha-b" || o.AgentID != "alpha" {
		t.Fatalf("explicit project env did not select project B: %+v", o)
	}
	rendered := formatWakeContext(data)
	if !strings.Contains(rendered, "project "+projB+", address alpha-b") {
		t.Fatalf("rendered orientation = %s", rendered)
	}
}

// TestWakeContextEarlyReadFailuresSurviveInitialization is the regression
// for Charlie's blocking finding on the #299 re-review: ReadFailures was
// initialized only after the session and previous-session lookups, so an
// early append was overwritten. Both early paths must survive in the typed
// JSON array and in the rendered system-prompt section.
func TestWakeContextEarlyReadFailuresSurviveInitialization(t *testing.T) {
	assertEarlyFailure := func(t *testing.T, dm *DatabaseManager, read string) {
		t.Helper()
		data, err := dm.GatherWakeContextReadOnly()
		if err != nil {
			t.Fatalf("GatherWakeContextReadOnly: %v", err)
		}
		if data.ReadFailures == nil {
			t.Fatal("read_failures must be a non-nil array")
		}
		found := false
		for _, f := range data.ReadFailures {
			if f.Read == read {
				found = true
				if strings.TrimSpace(f.Detail) == "" {
					t.Fatalf("failure %q has an empty detail", read)
				}
			}
		}
		if !found {
			t.Fatalf("typed failure %q missing: %+v", read, data.ReadFailures)
		}
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		var decoded struct {
			ReadFailures []WakeContextReadFailure `json:"read_failures"`
		}
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatal(err)
		}
		found = false
		for _, f := range decoded.ReadFailures {
			if f.Read == read && f.Detail != "" {
				found = true
			}
		}
		if !found {
			t.Fatalf("JSON read_failures missing %q: %s", read, raw)
		}
		rendered := formatWakeContext(data)
		if !strings.Contains(rendered, "**Read Failures (") || !strings.Contains(rendered, read) {
			t.Fatalf("rendered Read Failures missing %q:\n%s", read, rendered)
		}
	}

	t.Run("session", func(t *testing.T) {
		dm := NewTestDM(t)
		if _, err := dm.SQLDB().Exec(`DROP TABLE IF EXISTS sessions`); err != nil {
			t.Fatalf("drop sessions: %v", err)
		}
		assertEarlyFailure(t, dm, "session")
	})

	t.Run("previous_session", func(t *testing.T) {
		dm, root := previousHandoffDM(t)
		seedActiveMPMSession(t, root, "mpm-s2")
		if _, err := dm.SQLDB().Exec(`DROP TABLE IF EXISTS session_handoffs`); err != nil {
			t.Fatalf("drop session_handoffs: %v", err)
		}
		assertEarlyFailure(t, dm, "previous_session")
	})
}
