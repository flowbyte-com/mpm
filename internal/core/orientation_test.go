package internal

import (
	"os"
	"strings"
	"testing"
	"time"
)

const (
	orientProjA = "cpj-aaaaaaaaaaaaaaaa"
	orientProjB = "cpj-bbbbbbbbbbbbbbbb"
	orientProjC = "cpj-cccccccccccccccc"
)

// orientFixture is a disposable workspace with projects and orientation
// rows.
type orientFixture struct {
	dm   *DatabaseManager
	auth string
}

func newOrientFixture(t *testing.T) *orientFixture {
	t.Helper()
	dm := NewTestLocalOnlyDM(t)
	for _, id := range []string{orientProjA, orientProjB, orientProjC} {
		if _, err := dm.SQLDB().Exec(`INSERT INTO projects (id) VALUES (?)`, id); err != nil {
			t.Fatalf("create project %s: %v", id, err)
		}
	}
	return &orientFixture{dm: dm, auth: "operator"}
}

// orientRow inserts one orientation row directly, so the resolver tests
// do not depend on the operator store's semantics.
func (f *orientFixture) orientRow(t *testing.T, agent, project, address string, current bool, withdrawn bool) {
	t.Helper()
	now := time.Now().Unix()
	var withdrawnAt any
	var withdrawnBy any
	if withdrawn {
		withdrawnAt = now
		withdrawnBy = "operator"
	}
	cur := 0
	if current {
		cur = 1
	}
	if _, err := f.dm.SQLDB().Exec(`
		INSERT INTO agent_orientations
			(agent_id, project_id, address, is_current, created_at, updated_at, created_by, withdrawn_at, withdrawn_by)
		VALUES (?, ?, ?, ?, ?, ?, 'operator', ?, ?)`,
		agent, project, address, cur, now, now, withdrawnAt, withdrawnBy); err != nil {
		t.Fatalf("insert orientation %s/%s: %v", agent, project, err)
	}
}

func (f *orientFixture) withdrawProject(t *testing.T, id string) {
	t.Helper()
	if _, err := f.dm.SQLDB().Exec(
		`UPDATE projects SET deleted_at = ?, deleted_by = 'operator' WHERE id = ?`,
		time.Now().Unix(), id); err != nil {
		t.Fatalf("withdraw project %s: %v", id, err)
	}
}

func (f *orientFixture) resolve(t *testing.T, p OrientationResolveParams) *OrientationResolution {
	t.Helper()
	res, err := ResolveAgentOrientation(f.dm, p)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	return res
}

func agentParams(agent string) OrientationResolveParams {
	return OrientationResolveParams{AgentID: agent, AgentIDSet: true}
}

// ── input validation ───────────────────────────────────────────────────────

// TestOrientationDistinguishesAbsentFromExplicitlyEmpty pins the rule
// that an absent label and an explicitly empty label are different bugs.
func TestOrientationDistinguishesAbsentFromExplicitlyEmpty(t *testing.T) {
	f := newOrientFixture(t)

	res := f.resolve(t, OrientationResolveParams{})
	if res.Status != OrientationMissingAgentContext {
		t.Fatalf("absent label status = %q, want %q", res.Status, OrientationMissingAgentContext)
	}
	if res.Success {
		t.Fatal("an absent label resolved successfully")
	}

	res = f.resolve(t, OrientationResolveParams{AgentID: "", AgentIDSet: true})
	if res.Status != OrientationInvalidAgentContext {
		t.Fatalf("empty label status = %q, want %q", res.Status, OrientationInvalidAgentContext)
	}

	res = f.resolve(t, OrientationResolveParams{AgentID: "   ", AgentIDSet: true})
	if res.Status != OrientationInvalidAgentContext {
		t.Fatalf("whitespace label status = %q, want %q", res.Status, OrientationInvalidAgentContext)
	}

	res = f.resolve(t, OrientationResolveParams{
		AgentID: strings.Repeat("a", OrientationMaxAgentLabelBytes+1), AgentIDSet: true,
	})
	if res.Status != OrientationInvalidAgentContext {
		t.Fatalf("oversized label status = %q, want %q", res.Status, OrientationInvalidAgentContext)
	}
}

// TestOrientationRejectsInvalidProjectAddressAndSession pins the typed
// validation of the optional inputs.
func TestOrientationRejectsInvalidProjectAddressAndSession(t *testing.T) {
	f := newOrientFixture(t)
	f.orientRow(t, "alpha", orientProjA, "alpha", true, false)

	res := f.resolve(t, OrientationResolveParams{
		AgentID: "alpha", AgentIDSet: true, ProjectID: "", ProjectIDSet: true,
	})
	if res.Status != OrientationInvalidProjectContext {
		t.Fatalf("empty project status = %q, want %q", res.Status, OrientationInvalidProjectContext)
	}

	res = f.resolve(t, OrientationResolveParams{
		AgentID: "alpha", AgentIDSet: true, ProjectID: "not-a-project", ProjectIDSet: true,
	})
	if res.Status != OrientationInvalidProjectContext {
		t.Fatalf("malformed project status = %q, want %q", res.Status, OrientationInvalidProjectContext)
	}

	res = f.resolve(t, OrientationResolveParams{
		AgentID: "alpha", AgentIDSet: true, Address: "", AddressSet: true,
	})
	if res.Status != OrientationInvalidAddressContext {
		t.Fatalf("empty address status = %q, want %q", res.Status, OrientationInvalidAddressContext)
	}

	res = f.resolve(t, OrientationResolveParams{
		AgentID: "alpha", AgentIDSet: true, SessionID: "", SessionIDSet: true,
	})
	if res.Status != OrientationInvalidSessionContext {
		t.Fatalf("empty session status = %q, want %q", res.Status, OrientationInvalidSessionContext)
	}
}

// ── the resolution contract ────────────────────────────────────────────────

func TestOrientationUnknownAgent(t *testing.T) {
	f := newOrientFixture(t)
	res := f.resolve(t, agentParams("nobody"))
	if res.Status != OrientationUnknownAgent {
		t.Fatalf("status = %q, want %q", res.Status, OrientationUnknownAgent)
	}
	if res.ProjectID != "" || res.Address != "" || res.Retrieve.Tool != "" {
		t.Fatalf("a refusal claimed an orientation: %+v", res)
	}
}

func TestOrientationSingleOrientation(t *testing.T) {
	f := newOrientFixture(t)
	f.orientRow(t, "alpha", orientProjA, "alpha", false, false)

	res := f.resolve(t, agentParams("alpha"))
	if !res.Success || res.Status != OrientationOK {
		t.Fatalf("status = %q success=%t", res.Status, res.Success)
	}
	if res.ProjectID != orientProjA || res.Address != "alpha" {
		t.Fatalf("project/address = %q/%q", res.ProjectID, res.Address)
	}
	if res.ProjectSource != OrientationSourceSingleOrientation {
		t.Fatalf("source = %q, want %q", res.ProjectSource, OrientationSourceSingleOrientation)
	}
	if !res.ProjectLive {
		t.Fatal("project_live = false")
	}
	if res.Retrieve.Tool != "mpm_pigeonhole" || res.Retrieve.Action != "check" {
		t.Fatalf("retrieve = %+v", res.Retrieve)
	}
	if res.Retrieve.Params["project_id"] != orientProjA || res.Retrieve.Params["address"] != "alpha" {
		t.Fatalf("retrieve params = %+v", res.Retrieve.Params)
	}
}

func TestOrientationCurrentSelectionWinsOverSingle(t *testing.T) {
	f := newOrientFixture(t)
	f.orientRow(t, "alpha", orientProjA, "alpha", false, false)
	f.orientRow(t, "alpha", orientProjB, "alpha-b", true, false)

	res := f.resolve(t, agentParams("alpha"))
	if !res.Success || res.ProjectID != orientProjB {
		t.Fatalf("project = %q, want %q", res.ProjectID, orientProjB)
	}
	if res.ProjectSource != OrientationSourceExplicitCurrent {
		t.Fatalf("source = %q, want %q", res.ProjectSource, OrientationSourceExplicitCurrent)
	}
}

func TestOrientationExplicitProjectSelection(t *testing.T) {
	f := newOrientFixture(t)
	f.orientRow(t, "alpha", orientProjA, "alpha", false, false)
	f.orientRow(t, "alpha", orientProjB, "alpha-b", true, false)

	res := f.resolve(t, OrientationResolveParams{
		AgentID: "alpha", AgentIDSet: true, ProjectID: orientProjA, ProjectIDSet: true,
	})
	if !res.Success || res.ProjectID != orientProjA {
		t.Fatalf("project = %q, want %q", res.ProjectID, orientProjA)
	}
	if res.ProjectSource != OrientationSourceExplicitProject {
		t.Fatalf("source = %q, want %q", res.ProjectSource, OrientationSourceExplicitProject)
	}
}

func TestOrientationUnknownProject(t *testing.T) {
	f := newOrientFixture(t)
	f.orientRow(t, "alpha", orientProjA, "alpha", false, false)
	res := f.resolve(t, OrientationResolveParams{
		AgentID: "alpha", AgentIDSet: true, ProjectID: "cpj-0000000000000000", ProjectIDSet: true,
	})
	if res.Status != OrientationUnknownProject {
		t.Fatalf("status = %q, want %q", res.Status, OrientationUnknownProject)
	}
}

// TestOrientationUnknownAgentIsReportedFirst pins the validation order:
// the AGENT is the subject of the resolution, so an agent with no
// orientation history is reported as unknown before any project question
// is asked.
func TestOrientationUnknownAgentIsReportedFirst(t *testing.T) {
	f := newOrientFixture(t)
	res := f.resolve(t, OrientationResolveParams{
		AgentID: "nobody", AgentIDSet: true, ProjectID: "cpj-0000000000000000", ProjectIDSet: true,
	})
	if res.Status != OrientationUnknownAgent {
		t.Fatalf("status = %q, want %q", res.Status, OrientationUnknownAgent)
	}
}

func TestOrientationConflictingConfiguration(t *testing.T) {
	f := newOrientFixture(t)
	f.orientRow(t, "alpha", orientProjA, "alpha", false, false)

	// The agent is not configured for the explicitly selected project.
	res := f.resolve(t, OrientationResolveParams{
		AgentID: "alpha", AgentIDSet: true, ProjectID: orientProjB, ProjectIDSet: true,
	})
	if res.Status != OrientationConflictingConfiguration {
		t.Fatalf("status = %q, want %q", res.Status, OrientationConflictingConfiguration)
	}

	// The address assertion contradicts the configuration.
	res = f.resolve(t, OrientationResolveParams{
		AgentID: "alpha", AgentIDSet: true, Address: "not-alpha", AddressSet: true,
	})
	if res.Status != OrientationConflictingConfiguration {
		t.Fatalf("status = %q, want %q", res.Status, OrientationConflictingConfiguration)
	}
	if res.ProjectID != "" || res.Address != "" {
		t.Fatalf("a refusal claimed an orientation: %+v", res)
	}

	// The matching address assertion succeeds.
	res = f.resolve(t, OrientationResolveParams{
		AgentID: "alpha", AgentIDSet: true, Address: "alpha", AddressSet: true,
	})
	if !res.Success {
		t.Fatalf("a matching address assertion was refused: %+v", res)
	}
}

func TestOrientationWithdrawnProjectNeverFallsBack(t *testing.T) {
	f := newOrientFixture(t)
	f.orientRow(t, "alpha", orientProjA, "alpha", true, false)
	f.orientRow(t, "alpha", orientProjB, "alpha-b", false, false)
	f.withdrawProject(t, orientProjA)

	// The CURRENT project is withdrawn: refuse, never fall back to B.
	res := f.resolve(t, agentParams("alpha"))
	if res.Status != OrientationWithdrawnProject {
		t.Fatalf("status = %q, want %q", res.Status, OrientationWithdrawnProject)
	}
	if res.ProjectID != "" {
		t.Fatalf("a withdrawn project fell back to %q", res.ProjectID)
	}

	// The explicitly selected project is withdrawn: refuse.
	res = f.resolve(t, OrientationResolveParams{
		AgentID: "alpha", AgentIDSet: true, ProjectID: orientProjA, ProjectIDSet: true,
	})
	if res.Status != OrientationWithdrawnProject {
		t.Fatalf("status = %q, want %q", res.Status, OrientationWithdrawnProject)
	}
}

func TestOrientationSingleNonRevokedOrientationWithWithdrawnProject(t *testing.T) {
	f := newOrientFixture(t)
	f.orientRow(t, "alpha", orientProjA, "alpha", false, false)
	f.withdrawProject(t, orientProjA)

	res := f.resolve(t, agentParams("alpha"))
	if res.Status != OrientationWithdrawnProject {
		t.Fatalf("status = %q, want %q", res.Status, OrientationWithdrawnProject)
	}
}

func TestOrientationSeveralNonRevokedWithNoLiveProject(t *testing.T) {
	f := newOrientFixture(t)
	f.orientRow(t, "alpha", orientProjA, "alpha", false, false)
	f.orientRow(t, "alpha", orientProjB, "alpha-b", false, false)
	f.withdrawProject(t, orientProjA)
	f.withdrawProject(t, orientProjB)

	res := f.resolve(t, agentParams("alpha"))
	if res.Status != OrientationMissingProjectContext {
		t.Fatalf("status = %q, want %q", res.Status, OrientationMissingProjectContext)
	}
}

func TestOrientationAllRevokedIsMissingProjectNotUnknownAgent(t *testing.T) {
	f := newOrientFixture(t)
	f.orientRow(t, "alpha", orientProjA, "alpha", false, true)

	res := f.resolve(t, agentParams("alpha"))
	if res.Status != OrientationMissingProjectContext {
		t.Fatalf("status = %q, want %q", res.Status, OrientationMissingProjectContext)
	}
	if res.Status == OrientationUnknownAgent {
		t.Fatal("a known agent with revoked orientations was reported as unknown")
	}
}

func TestOrientationSeveralNonRevokedOneLive(t *testing.T) {
	f := newOrientFixture(t)
	f.orientRow(t, "alpha", orientProjA, "alpha", false, false)
	f.orientRow(t, "alpha", orientProjB, "alpha-b", false, false)
	f.withdrawProject(t, orientProjB)

	res := f.resolve(t, agentParams("alpha"))
	if !res.Success || res.ProjectID != orientProjA {
		t.Fatalf("project = %q, want %q", res.ProjectID, orientProjA)
	}
	if res.ProjectSource != OrientationSourceSingleLiveOrientation {
		t.Fatalf("source = %q, want %q", res.ProjectSource, OrientationSourceSingleLiveOrientation)
	}
}

func TestOrientationAmbiguityRefusesWithBoundedCandidates(t *testing.T) {
	f := newOrientFixture(t)
	f.orientRow(t, "alpha", orientProjA, "alpha", false, false)
	f.orientRow(t, "alpha", orientProjB, "alpha-b", false, false)
	f.orientRow(t, "alpha", orientProjC, "alpha-c", false, false)

	res := f.resolve(t, agentParams("alpha"))
	if res.Status != OrientationAmbiguousProject {
		t.Fatalf("status = %q, want %q", res.Status, OrientationAmbiguousProject)
	}
	if len(res.Candidates) != 3 {
		t.Fatalf("candidates = %d, want 3", len(res.Candidates))
	}
	// Deterministic ordering: by project id.
	if res.Candidates[0].ProjectID != orientProjA ||
		res.Candidates[1].ProjectID != orientProjB ||
		res.Candidates[2].ProjectID != orientProjC {
		t.Fatalf("candidates are not in deterministic order: %+v", res.Candidates)
	}
	if res.ProjectID != "" || res.Address != "" || res.Retrieve.Tool != "" {
		t.Fatalf("an ambiguity refusal claimed an orientation: %+v", res)
	}
}

func TestOrientationStaleSessionBinding(t *testing.T) {
	f := newOrientFixture(t)
	f.orientRow(t, "alpha", orientProjA, "alpha", false, false)

	res := f.resolve(t, OrientationResolveParams{
		AgentID: "alpha", AgentIDSet: true, SessionID: "not-the-current-session", SessionIDSet: true,
	})
	if res.Status != OrientationStaleSessionBinding {
		t.Fatalf("status = %q, want %q", res.Status, OrientationStaleSessionBinding)
	}

	// The current session id satisfies the assertion.
	current := CurrentMPMSessionID()
	if current != "" {
		res = f.resolve(t, OrientationResolveParams{
			AgentID: "alpha", AgentIDSet: true, SessionID: current, SessionIDSet: true,
		})
		if !res.Success {
			t.Fatalf("the current session id was refused: %+v", res)
		}
	}
}

// TestOrientationResolutionIsNonConsuming proves the resolver never
// touches a correspondence row.
func TestOrientationResolutionIsNonConsuming(t *testing.T) {
	f := newOrientFixture(t)
	f.orientRow(t, "alpha", orientProjA, "alpha", false, false)

	if _, err := f.dm.SQLDB().Exec(`
		INSERT INTO pigeonhole_messages
			(id, project_id, sender, recipient, subject, body, idempotency_key, created_at)
		VALUES ('msg-0000000000000001', ?, 'bravo', 'alpha', 'hello', 'hi', 'k1', 1)`,
		orientProjA); err != nil {
		t.Fatal(err)
	}
	before := correspondenceRowCount(t, f.dm)
	res := f.resolve(t, agentParams("alpha"))
	if !res.Success {
		t.Fatalf("resolution failed: %+v", res)
	}
	if res.Unacknowledged != 1 {
		t.Fatalf("unacknowledged = %d, want 1", res.Unacknowledged)
	}
	after := correspondenceRowCount(t, f.dm)
	if before != after {
		t.Fatalf("the resolver changed the correspondence row count: %d -> %d", before, after)
	}
	// Nothing was marked read or acknowledged.
	var read, acked int
	if err := f.dm.SQLDB().QueryRow(`
		SELECT COUNT(*) FROM pigeonhole_messages WHERE read_at IS NOT NULL`).Scan(&read); err != nil {
		t.Fatal(err)
	}
	if err := f.dm.SQLDB().QueryRow(`
		SELECT COUNT(*) FROM pigeonhole_messages WHERE acknowledged_at IS NOT NULL`).Scan(&acked); err != nil {
		t.Fatal(err)
	}
	if read != 0 || acked != 0 {
		t.Fatalf("the resolver consumed correspondence: read=%d acked=%d", read, acked)
	}
}

func correspondenceRowCount(t *testing.T, dm *DatabaseManager) int {
	t.Helper()
	var n int
	if err := dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM pigeonhole_messages`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// ── the launch environment ─────────────────────────────────────────────────

// TestOrientationEnvMerge pins the precedence rules: an explicit argument
// wins over the environment, and an explicitly EMPTY environment value is
// an invalid input rather than an absent one.
func TestOrientationEnvMerge(t *testing.T) {
	t.Setenv("MPM_AGENT_ID", "alpha")
	t.Setenv("MPM_AGENT_PROJECT", orientProjA)
	t.Setenv("MPM_AGENT_ADDRESS", "alpha")

	merged := MergeOrientationEnvParams(OrientationResolveParams{})
	if merged.AgentID != "alpha" || !merged.AgentIDSet {
		t.Fatalf("env agent = %q set=%t", merged.AgentID, merged.AgentIDSet)
	}
	if merged.ProjectID != orientProjA || !merged.ProjectIDSet {
		t.Fatalf("env project = %q set=%t", merged.ProjectID, merged.ProjectIDSet)
	}
	if merged.Address != "alpha" || !merged.AddressSet {
		t.Fatalf("env address = %q set=%t", merged.Address, merged.AddressSet)
	}

	// An explicit argument wins.
	merged = MergeOrientationEnvParams(OrientationResolveParams{
		AgentID: "bravo", AgentIDSet: true,
	})
	if merged.AgentID != "bravo" {
		t.Fatalf("explicit agent = %q, want bravo", merged.AgentID)
	}

	// An explicitly empty environment value is present, not absent.
	t.Setenv("MPM_AGENT_ID", "")
	merged = MergeOrientationEnvParams(OrientationResolveParams{})
	if !merged.AgentIDSet {
		t.Fatal("an explicitly empty MPM_AGENT_ID was treated as absent")
	}
	if merged.AgentID != "" {
		t.Fatalf("merged agent = %q, want empty", merged.AgentID)
	}
}

// TestOrientationDoesNotUseTheDefaultAttribution proves the substrate's
// default `mpm_cli` attribution is not an orientation context.
func TestOrientationDoesNotUseTheDefaultAttribution(t *testing.T) {
	os.Unsetenv("MPM_AGENT_ID")
	f := newOrientFixture(t)
	f.orientRow(t, "mpm_cli", orientProjA, "mpm-cli", false, false)

	res := f.resolve(t, MergeOrientationEnvParams(OrientationResolveParams{}))
	if res.Status != OrientationMissingAgentContext {
		t.Fatalf("status = %q, want %q", res.Status, OrientationMissingAgentContext)
	}
}
