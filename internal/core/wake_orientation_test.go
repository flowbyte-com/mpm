package internal

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// seedOrientation inserts one operator-configured orientation row.
func seedOrientation(t *testing.T, dm *DatabaseManager, agent, project, address string, current bool) {
	t.Helper()
	if _, err := dm.SQLDB().Exec(`INSERT INTO projects (id) VALUES (?)`, project); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	cur := 0
	if current {
		cur = 1
	}
	if _, err := dm.SQLDB().Exec(`
		INSERT INTO agent_orientations
			(agent_id, project_id, address, is_current, created_at, updated_at, created_by)
		VALUES (?, ?, ?, ?, 1, 1, 'operator')`, agent, project, address, cur); err != nil {
		t.Fatalf("seed orientation: %v", err)
	}
}

// unsetOrientationEnv guarantees that no launch variable is present.
//
// The variables are registered with t.Setenv first so the original value
// is restored at cleanup, and then removed so the resolver sees them as
// ABSENT rather than as explicitly empty.
func unsetOrientationEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		OrientationEnvAgentID,
		OrientationEnvAgentProject,
		OrientationEnvAgentAddress,
	} {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}
}

// TestWakeOrientationMissingContext proves the field is ALWAYS present
// and that "no agent label" is distinguishable from "resolved".
func TestWakeOrientationMissingContext(t *testing.T) {
	dm := NewTestLocalOnlyDM(t)
	unsetOrientationEnv(t)

	data, err := dm.GatherWakeContextReadOnly()
	if err != nil {
		t.Fatal(err)
	}
	if data.Orientation.Status != string(OrientationMissingAgentContext) {
		t.Fatalf("status = %q, want %q", data.Orientation.Status, OrientationMissingAgentContext)
	}
	if data.Orientation.Checked {
		t.Fatal("checked = true without an agent label")
	}
	if data.Orientation.ProjectID != "" || data.Orientation.Address != "" {
		t.Fatalf("the field claimed an orientation: %+v", data.Orientation)
	}
	if data.Orientation.Candidates == nil {
		t.Fatal("candidates must be an empty array, not null")
	}

	// The field is always present on the wire.
	b, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["orientation"]; !ok {
		t.Fatal("the orientation field is missing from the payload")
	}
}

// TestWakeOrientationResolves proves a successful resolution reaches the
// wake context with the project, the address, the outstanding count and
// the exact retrieval instruction — and with no correspondence body.
func TestWakeOrientationResolves(t *testing.T) {
	dm := NewTestLocalOnlyDM(t)
	const project = "cpj-eeeeeeeeeeeeeeee"
	seedOrientation(t, dm, "alpha", project, "alpha", true)
	if _, err := dm.SQLDB().Exec(`
		INSERT INTO pigeonhole_messages
			(id, project_id, sender, recipient, subject, body, idempotency_key, created_at)
		VALUES ('msg-0000000000000001', ?, 'bravo', 'alpha', 'hello', 'a body', 'k1', 1)`,
		project); err != nil {
		t.Fatal(err)
	}
	unsetOrientationEnv(t)
	t.Setenv(OrientationEnvAgentID, "alpha")

	data, err := dm.GatherWakeContextReadOnly()
	if err != nil {
		t.Fatal(err)
	}
	o := data.Orientation
	if o.Status != string(OrientationOK) || !o.Checked {
		t.Fatalf("orientation = %+v", o)
	}
	if o.AgentID != "alpha" || o.ProjectID != project || o.Address != "alpha" {
		t.Fatalf("orientation = %+v", o)
	}
	if o.Unacknowledged != 1 {
		t.Fatalf("unacknowledged = %d, want 1", o.Unacknowledged)
	}
	if o.Retrieve.Tool != "mpm_pigeonhole" || o.Retrieve.Action != "check" {
		t.Fatalf("retrieve = %+v", o.Retrieve)
	}
	if o.Retrieve.Params["project_id"] != project || o.Retrieve.Params["address"] != "alpha" {
		t.Fatalf("retrieve params = %+v", o.Retrieve.Params)
	}

	// No body and no reference anywhere in the payload.
	b, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "a body") {
		t.Fatal("the wake payload carries a correspondence body")
	}
}

// TestWakeOrientationTypedRefusal proves a refusal is reported as a
// refusal and is never read as an empty mailbox.
func TestWakeOrientationTypedRefusal(t *testing.T) {
	dm := NewTestLocalOnlyDM(t)
	unsetOrientationEnv(t)
	t.Setenv(OrientationEnvAgentID, "nobody")

	data, err := dm.GatherWakeContextReadOnly()
	if err != nil {
		t.Fatal(err)
	}
	o := data.Orientation
	if o.Status != string(OrientationUnknownAgent) {
		t.Fatalf("status = %q, want %q", o.Status, OrientationUnknownAgent)
	}
	if o.Checked {
		t.Fatal("checked = true for a refusal")
	}
	if o.ProjectID != "" || o.Address != "" || o.Unacknowledged != 0 {
		t.Fatalf("a refusal claimed an orientation: %+v", o)
	}
}

// TestWakeOrientationShedFirst pins the 32 KB budget invariant: the
// orientation field sheds first and carries an EXPLICIT omission status,
// so a shed field is never read as an empty mailbox.
func TestWakeOrientationShedFirst(t *testing.T) {
	orient := WakeContextOrientation{
		Status:      string(OrientationOK),
		Checked:     true,
		AgentID:     "alpha",
		ProjectID:   "cpj-aaaaaaaaaaaaaaaa",
		Address:     "alpha",
		ProjectLive: true,
		Retrieve: WakeContextOrientationRetrieve{
			Tool: "mpm_pigeonhole", Action: "check",
			Params: map[string]string{"project_id": "cpj-aaaaaaaaaaaaaaaa", "address": "alpha"},
		},
	}
	// The payload is sized so that it is over the cap by LESS than the
	// bytes the orientation shed actually saves: shedding the orientation
	// alone brings it under, so the tier ordering is genuinely exercised.
	saved := wakeOrientationShedSaving(t, orient)
	if saved <= 0 {
		t.Fatalf("shedding the orientation would save %d bytes", saved)
	}
	data := wakePayloadNearCap(t, orient, MaxWakeContextBytes+saved/2)

	b, err := EnforceSizeLimit(&data)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > MaxWakeContextBytes {
		t.Fatalf("payload is %d bytes, over the cap", len(b))
	}
	if data.Orientation.Status != string(OrientationBudgetOmitted) {
		t.Fatalf("status = %q, want %q", data.Orientation.Status, OrientationBudgetOmitted)
	}
	if !data.Orientation.Truncated {
		t.Fatal("the shed field does not carry the truncation flag")
	}
	if data.Orientation.Checked {
		t.Fatal("a shed field must not read as a checked, empty mailbox")
	}
	if data.Orientation.ProjectID != "" || data.Orientation.Address != "" {
		t.Fatalf("the shed field kept an orientation: %+v", data.Orientation)
	}
	if !strings.Contains(data.Orientation.Reason, "mpm orientation resolve") {
		t.Fatalf("the shed field does not say how to recover: %q", data.Orientation.Reason)
	}
	// The never-shed section survived: only the orientation tier fired.
	if data.AuditSummary == "" {
		t.Fatal("the orientation was shed but another section was shed too: ordering was not exercised")
	}
}

// wakeOrientationShedSaving measures how many bytes the budget shed
// actually saves when it replaces the filled orientation with the
// budget-omitted marker.
func wakeOrientationShedSaving(t *testing.T, orient WakeContextOrientation) int {
	t.Helper()
	filled, err := json.Marshal(WakeContextData{ContextVersion: "wake-context-v5", Orientation: orient})
	if err != nil {
		t.Fatal(err)
	}
	shed, err := json.Marshal(WakeContextData{
		ContextVersion: "wake-context-v5",
		Orientation: WakeContextOrientation{
			Status:     string(OrientationBudgetOmitted),
			Truncated:  true,
			Candidates: []WakeContextOrientationCandidate{},
			Reason:     wakeOrientationBudgetReason,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return len(filled) - len(shed)
}

// wakePayloadNearCap builds a wake payload whose marshalled size is as
// close to target as a bounded search can get. The filler is a string
// field that no shed tier can drop, so the only thing the budget can act
// on is the orientation.
func wakePayloadNearCap(t *testing.T, orient WakeContextOrientation, target int) WakeContextData {
	t.Helper()
	lo, hi := 0, 64<<10
	for lo < hi {
		mid := (lo + hi) / 2
		d := WakeContextData{
			ContextVersion: "wake-context-v5",
			AuditSummary:   strings.Repeat("a", mid),
			Orientation:    orient,
		}
		b, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		if len(b) < target {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return WakeContextData{
		ContextVersion: "wake-context-v5",
		AuditSummary:   strings.Repeat("a", lo),
		Orientation:    orient,
	}
}

// TestWakeOrientationShedsBeforeThePigeonholesHint pins the shedding
// order: the orientation field is the first tier, because it is entirely
// recoverable through the resolver.
func TestWakeOrientationShedsBeforeThePigeonholesHint(t *testing.T) {
	if len(wakeContextTruncatedFieldNames) == 0 || wakeContextTruncatedFieldNames[0] != "orientation" {
		t.Fatalf("the shedding order starts with %v, want [orientation ...]",
			wakeContextTruncatedFieldNames)
	}
	seen := map[string]bool{}
	for _, name := range wakeContextTruncatedFieldNames {
		if seen[name] {
			t.Fatalf("the shedding order repeats %q", name)
		}
		seen[name] = true
	}
	for _, want := range []string{"orientation", "pigeonholes", "available_skills", "recent_activity", "recent_topics"} {
		if !seen[want] {
			t.Fatalf("the shedding order lost the %q tier: %v", want, wakeContextTruncatedFieldNames)
		}
	}
}

// TestWakeOrientationLeavesThePigeonholesContractAlone proves the
// existing pigeonholes hint contract is unchanged: it is still
// checked=false without an explicit project/address pair.
func TestWakeOrientationLeavesThePigeonholesContractAlone(t *testing.T) {
	dm := NewTestLocalOnlyDM(t)
	const project = "cpj-ffffffffffffffff"
	seedOrientation(t, dm, "alpha", project, "alpha", true)
	unsetOrientationEnv(t)
	t.Setenv(OrientationEnvAgentID, "alpha")

	data, err := dm.GatherWakeContextReadOnly()
	if err != nil {
		t.Fatal(err)
	}
	if data.Pigeonholes.Checked {
		t.Fatal("the pigeonholes hint became checked without an explicit project/address pair")
	}
	if data.Pigeonholes.ProjectID != "" || data.Pigeonholes.Address != "" {
		t.Fatalf("the pigeonholes hint was repopulated by orientation: %+v", data.Pigeonholes)
	}
	if data.Orientation.Status != string(OrientationOK) {
		t.Fatalf("orientation = %+v", data.Orientation)
	}
}

// TestWakeOrientationIsNonConsuming proves the orientation projection
// introduces NO handoff consumption: the read-only path leaves the
// handoff unread, and the consuming path still consumes it exactly once.
func TestWakeOrientationIsNonConsuming(t *testing.T) {
	dm := NewTestLocalOnlyDM(t)
	const project = "cpj-1111111111111111"
	seedOrientation(t, dm, "alpha", project, "alpha", true)
	unsetOrientationEnv(t)
	t.Setenv(OrientationEnvAgentID, "alpha")

	if _, err := dm.EndSession("sess-orientation", "orientation does not consume handoffs", "clean", nil, nil); err != nil {
		t.Fatal(err)
	}

	// The read-only path must not consume the handoff.
	data, err := dm.GatherWakeContextReadOnly()
	if err != nil {
		t.Fatal(err)
	}
	if data.Orientation.Status != string(OrientationOK) {
		t.Fatalf("orientation = %+v", data.Orientation)
	}
	if data.LastHandoff == nil {
		t.Fatal("the read-only wake path did not surface the handoff")
	}
	// It is still unread: a second read-only pass sees it again.
	data2, err := dm.GatherWakeContextReadOnly()
	if err != nil {
		t.Fatal(err)
	}
	if data2.LastHandoff == nil {
		t.Fatal("the read-only wake path consumed the handoff")
	}

	// The consuming path still consumes it: the existing lifecycle is
	// unchanged.
	data3, err := dm.GatherWakeContext()
	if err != nil {
		t.Fatal(err)
	}
	if data3.LastHandoff == nil {
		t.Fatal("the consuming wake path did not surface the handoff")
	}
	data4, err := dm.GatherWakeContext()
	if err != nil {
		t.Fatal(err)
	}
	if data4.LastHandoff != nil {
		t.Fatal("the consuming wake path did not consume the handoff")
	}
	if data4.Orientation.Status != string(OrientationOK) {
		t.Fatalf("orientation = %+v", data4.Orientation)
	}
}

// TestWakeOrientationProseRender proves the human projection carries one
// orientation line, and that a refusal is rendered as its typed status
// rather than as an empty mailbox.
func TestWakeOrientationProseRender(t *testing.T) {
	ok := formatWakeOrientation(WakeContextOrientation{
		Status: string(OrientationOK), Checked: true, AgentID: "alpha",
		ProjectID: "cpj-aaaaaaaaaaaaaaaa", Address: "alpha", Unacknowledged: 3,
	})
	if !strings.Contains(ok, "alpha") || !strings.Contains(ok, "3 outstanding") {
		t.Fatalf("orientation line = %q", ok)
	}

	refused := formatWakeOrientation(WakeContextOrientation{
		Status: string(OrientationUnknownAgent),
	})
	if !strings.Contains(refused, string(OrientationUnknownAgent)) {
		t.Fatalf("refusal line = %q", refused)
	}
	if strings.Contains(refused, "0 outstanding") {
		t.Fatalf("a refusal rendered as an empty mailbox: %q", refused)
	}
}
