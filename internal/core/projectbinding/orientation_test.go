package projectbinding

import (
	"testing"
	"time"

	internal "github.com/flowbyte-com/mpm-core"
)

type orientationFixture struct {
	dm      *internal.DatabaseManager
	root    string
	current string
}

func newOrientationFixture(t *testing.T) *orientationFixture {
	t.Helper()
	dm := internal.NewTestLocalOnlyDM(t)
	for _, id := range []string{projA, projB} {
		if _, err := dm.SQLDB().Exec(`INSERT INTO projects (id) VALUES (?)`, id); err != nil {
			t.Fatalf("create project %s: %v", id, err)
		}
	}
	return &orientationFixture{dm: dm, root: t.TempDir(), current: projA}
}

func (f *orientationFixture) bind(t *testing.T, project, name string) string {
	t.Helper()
	dir := f.root + "/" + name
	if err := mkdirAll(dir); err != nil {
		t.Fatal(err)
	}
	auth := assignmentAuthorityForTest()
	store := NewStore(f.dm)
	if _, _, err := store.Bind(auth, project, dir, false); err != nil {
		t.Fatalf("bind %s -> %s: %v", dir, project, err)
	}
	return dir
}

func (f *orientationFixture) orient(t *testing.T, agent, project, address string, current bool) {
	t.Helper()
	now := time.Now().Unix()
	cur := 0
	if current {
		cur = 1
	}
	if _, err := f.dm.SQLDB().Exec(`
		INSERT INTO agent_orientations
			(agent_id, project_id, address, is_current, created_at, updated_at, created_by)
		VALUES (?, ?, ?, ?, ?, ?, 'operator')`,
		agent, project, address, cur, now, now); err != nil {
		t.Fatalf("orient %s/%s: %v", agent, project, err)
	}
}

func (f *orientationFixture) resolve(t *testing.T, dir string, explicitProject string) *internal.OrientationResolution {
	t.Helper()
	p := internal.OrientationResolveParams{AgentID: "alpha", AgentIDSet: true}
	if explicitProject != "" {
		p.ProjectID, p.ProjectIDSet = explicitProject, true
	}
	res, err := ResolveOrientation(f.dm, p, dir, true)
	if err != nil {
		t.Fatalf("resolve %s: %v", dir, err)
	}
	return res
}

func TestWorkspaceAwareSameLabelDistinctProjects(t *testing.T) {
	f := newOrientationFixture(t)
	f.orient(t, "alpha", projA, "alpha", true)
	f.orient(t, "alpha", projB, "alpha-two", false)
	dirA := f.bind(t, projA, "a")
	dirB := f.bind(t, projB, "b")

	a := f.resolve(t, dirA, "")
	if a.Status != internal.OrientationOK || a.ProjectID != projA || a.Address != "alpha" {
		t.Fatalf("resolve A = %+v", a)
	}
	b := f.resolve(t, dirB, "")
	if b.Status != internal.OrientationOK || b.ProjectID != projB || b.Address != "alpha-two" {
		t.Fatalf("resolve B = %+v", b)
	}
	if a.ProjectID == b.ProjectID || a.Address == b.Address {
		t.Fatal("same label in two bound projects collapsed to one context")
	}
}

func TestWorkspaceAwareRefusalsAndLegacyBehaviour(t *testing.T) {
	f := newOrientationFixture(t)
	f.orient(t, "alpha", projA, "alpha", true)
	f.orient(t, "alpha", projB, "alpha-two", false)
	dirA := f.bind(t, projA, "a")
	f.bind(t, projB, "b")
	unbound := f.root + "/unregistered"
	if err := mkdirAll(unbound); err != nil {
		t.Fatal(err)
	}

	res := f.resolve(t, unbound, "")
	if res.Status != internal.OrientationUnboundWorkspace || res.ProjectID != "" {
		t.Fatalf("unbound resolve = %+v", res)
	}
	res = f.resolve(t, dirA, projB)
	if res.Status != internal.OrientationConflictingBinding || res.ProjectID != "" {
		t.Fatalf("explicit-vs-binding conflict = %+v", res)
	}

	// Legacy path with no project_dir keeps the current orientation.
	legacy, err := internal.ResolveAgentOrientation(f.dm,
		internal.OrientationResolveParams{AgentID: "alpha", AgentIDSet: true})
	if err != nil {
		t.Fatal(err)
	}
	if legacy.Status != internal.OrientationOK || legacy.ProjectID != projA || legacy.ProjectSource != internal.OrientationSourceExplicitCurrent {
		t.Fatalf("legacy resolve = %+v", legacy)
	}

	noLabel, err := ResolveOrientation(f.dm,
		internal.OrientationResolveParams{}, dirA, true)
	if err != nil {
		t.Fatal(err)
	}
	if noLabel.Status != internal.OrientationMissingAgentContext {
		t.Fatalf("missing label under workspace-aware resolve = %+v", noLabel)
	}
}

// TestWorkspaceAwareNormalCapitalisationAndFailClosed pins that the
// case-insensitive bootstrap fallback composes with the explicit registered
// workspace binding: a title-case name resolves to the canonical registered
// identity at the bound project, while an unbound directory still refuses
// unbound_workspace rather than resolving from the path or current state.
func TestWorkspaceAwareNormalCapitalisationAndFailClosed(t *testing.T) {
	f := newOrientationFixture(t)
	f.orient(t, "charlie", projA, "charlie", true)
	dirA := f.bind(t, projA, "a")
	unbound := f.root + "/unregistered"
	if err := mkdirAll(unbound); err != nil {
		t.Fatal(err)
	}

	p := internal.OrientationResolveParams{AgentID: "Charlie", AgentIDSet: true}
	res, err := ResolveOrientation(f.dm, p, dirA, true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != internal.OrientationOK || res.AgentID != "charlie" ||
		res.ProjectID != projA || res.Address != "charlie" {
		t.Fatalf("title-case workspace resolve = %+v", res)
	}

	res, err = ResolveOrientation(f.dm, p, unbound, true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != internal.OrientationUnboundWorkspace || res.ProjectID != "" || res.Address != "" {
		t.Fatalf("unbound title-case resolve = %+v", res)
	}
}

func TestWorkspaceAwareAmbiguousBinding(t *testing.T) {
	f := newOrientationFixture(t)
	f.orient(t, "alpha", projA, "alpha", true)
	f.orient(t, "alpha", projB, "alpha-two", false)
	parent := f.root + "/parent"
	child := parent + "/child/deep"
	if err := mkdirAll(child); err != nil {
		t.Fatal(err)
	}
	auth := assignmentAuthorityForTest()
	store := NewStore(f.dm)
	if _, _, err := store.Bind(auth, projA, parent, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Bind(auth, projB, parent+"/child", false); err != nil {
		t.Fatal(err)
	}
	res := f.resolve(t, child, "")
	if res.Status != internal.OrientationAmbiguousBinding || len(res.Candidates) != 2 ||
		res.ProjectID != "" || res.Address != "" || res.Retrieve.Tool != "" {
		t.Fatalf("ambiguous binding = %+v", res)
	}
	liveness := map[string]bool{}
	for _, c := range res.Candidates {
		liveness[c.ProjectID] = c.ProjectLive
	}
	if !liveness[projA] || !liveness[projB] {
		t.Fatalf("ambiguous binding candidate liveness = %+v, want both live", res.Candidates)
	}
}

// TestWorkspaceAwareAmbiguousBindingLivenessSnapshot pins that candidate
// liveness comes from the same snapshot as the refusal: a withdrawn
// candidate reports project_live=false while a live sibling stays true,
// and the ambiguity refusal is preserved.
func TestWorkspaceAwareAmbiguousBindingLivenessSnapshot(t *testing.T) {
	f := newOrientationFixture(t)
	f.orient(t, "alpha", projA, "alpha", true)
	f.orient(t, "alpha", projB, "alpha-two", false)
	parent := f.root + "/parent"
	child := parent + "/child/deep"
	if err := mkdirAll(child); err != nil {
		t.Fatal(err)
	}
	auth := assignmentAuthorityForTest()
	store := NewStore(f.dm)
	if _, _, err := store.Bind(auth, projA, parent, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Bind(auth, projB, parent+"/child", false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.dm.SQLDB().Exec(
		`UPDATE projects SET deleted_at = ?, deleted_by = 'operator' WHERE id = ?`,
		time.Now().Unix(), projB); err != nil {
		t.Fatal(err)
	}
	res := f.resolve(t, child, "")
	if res.Status != internal.OrientationAmbiguousBinding || len(res.Candidates) != 2 || res.ProjectID != "" {
		t.Fatalf("ambiguous binding after withdrawal = %+v", res)
	}
	liveness := map[string]bool{}
	for _, c := range res.Candidates {
		liveness[c.ProjectID] = c.ProjectLive
	}
	if !liveness[projA] || liveness[projB] {
		t.Fatalf("ambiguous binding candidate liveness = %+v, want %s live and %s nonlive",
			res.Candidates, projA, projB)
	}
}
