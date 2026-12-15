package projectbinding

import (
	"errors"
	"testing"
	"time"

	internal "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/assignment"
)

const (
	projA = "cpj-aaaa000000000001"
	projB = "cpj-bbbb000000000002"
	projC = "cpj-cccc000000000003"
)

type fixture struct {
	dm    *internal.DatabaseManager
	store *Store
	auth  assignment.OperatorAuthority
	root  string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dm := internal.NewTestLocalOnlyDM(t)
	for _, id := range []string{projA, projB, projC} {
		if _, err := dm.SQLDB().Exec(`INSERT INTO projects (id) VALUES (?)`, id); err != nil {
			t.Fatalf("create project %s: %v", id, err)
		}
	}
	return &fixture{
		dm:    dm,
		store: NewStore(dm),
		auth:  assignment.NewLocalOperatorAuthority("operator"),
		root:  t.TempDir(),
	}
}

func (f *fixture) dir(name string) string {
	dir := f.root + "/" + name
	if err := mkdirAll(dir); err != nil {
		panic(err)
	}
	return dir
}

func TestBindIdempotentConflictAndRebind(t *testing.T) {
	f := newFixture(t)
	dir := f.dir("one")

	first, created, err := f.store.Bind(f.auth, projA, dir, false)
	if err != nil || !created {
		t.Fatalf("first bind: created=%v err=%v", created, err)
	}
	second, created, err := f.store.Bind(f.auth, projA, dir, false)
	if err != nil || created || second.ID != first.ID {
		t.Fatalf("idempotent bind: created=%v id=%d err=%v", created, second.ID, err)
	}

	if _, _, err := f.store.Bind(f.auth, projB, dir, false); !errors.Is(err, ErrConflict) {
		t.Fatalf("cross-project bind without --rebind: %v, want ErrConflict", err)
	}

	moved, created, err := f.store.Bind(f.auth, projB, dir, true)
	if err != nil || !created || moved.ProjectID != projB {
		t.Fatalf("rebind: %+v created=%v err=%v", moved, created, err)
	}

	rows, err := f.store.List("")
	if err != nil {
		t.Fatal(err)
	}
	live, withdrawn := 0, 0
	for _, row := range rows {
		if row.BindingKey == first.BindingKey {
			if row.WithdrawnAt != nil {
				withdrawn++
			} else if row.ProjectID == projB {
				live++
			}
		}
	}
	if live != 1 || withdrawn != 1 {
		t.Fatalf("rebind history live=%d withdrawn=%d, want 1/1", live, withdrawn)
	}

	res, err := f.store.Resolve(dir)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != ResolveBound || res.ProjectID != projB {
		t.Fatalf("resolve after rebind = %+v", res)
	}
}

func TestResolveUnboundAndAmbiguous(t *testing.T) {
	f := newFixture(t)
	unbound := f.dir("unregistered")
	res, err := f.store.Resolve(unbound)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != ResolveUnbound {
		t.Fatalf("unregistered status = %q, want %q", res.Status, ResolveUnbound)
	}

	parent := f.dir("parent")
	child := parent + "/child/grandchild"
	if err := mkdirAll(child); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.store.Bind(f.auth, projA, parent, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.store.Bind(f.auth, projB, parent+"/child", false); err != nil {
		t.Fatal(err)
	}
	res, err = f.store.Resolve(child)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != ResolveAmbiguous || len(res.Candidates) != 2 {
		t.Fatalf("nested resolve = %+v, want ambiguity with two candidates", res)
	}
}

func TestBindRejectsUnknownAndWithdrawnProjectWithoutCreation(t *testing.T) {
	f := newFixture(t)
	dir := f.dir("ghost")
	unknown := "cpj-dddd000000000004"
	if _, _, err := f.store.Bind(f.auth, unknown, dir, false); !errors.Is(err, ErrUnknownProject) {
		t.Fatalf("unknown project bind: %v, want ErrUnknownProject", err)
	}

	if _, err := f.dm.SQLDB().Exec(
		`UPDATE projects SET deleted_at = ?, deleted_by = 'operator' WHERE id = ?`,
		time.Now().Unix(), projC); err != nil {
		t.Fatal(err)
	}
	withdrawnDir := f.dir("withdrawn")
	if _, _, err := f.store.Bind(f.auth, projC, withdrawnDir, false); !errors.Is(err, ErrWithdrawnProject) {
		t.Fatalf("withdrawn project bind: %v, want ErrWithdrawnProject", err)
	}

	var count int
	if err := f.dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM projects`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 3 {
		t.Fatalf("projects count = %d, want 3 (no auto creation)", count)
	}
}

func TestBindRequiresOperatorAuthorityAndValidInput(t *testing.T) {
	f := newFixture(t)
	dir := f.dir("one")
	if _, _, err := f.store.Bind(nil, projA, dir, false); !errors.Is(err, ErrNotAuthorised) {
		t.Fatalf("nil authority: %v", err)
	}
	if _, _, err := f.store.Bind(f.auth, "alpha", dir, false); !errors.Is(err, ErrInvalidProject) {
		t.Fatalf("non-cpj project: %v", err)
	}
	if _, _, err := f.store.Bind(f.auth, projA, "", false); !errors.Is(err, ErrInvalidDirectory) {
		t.Fatalf("empty directory: %v", err)
	}
}

func TestUnbindIsIdempotent(t *testing.T) {
	f := newFixture(t)
	dir := f.dir("one")
	if _, _, err := f.store.Bind(f.auth, projA, dir, false); err != nil {
		t.Fatal(err)
	}
	yes, err := f.store.Unbind(f.auth, dir)
	if err != nil || !yes {
		t.Fatalf("first unbind: yes=%v err=%v", yes, err)
	}
	again, err := f.store.Unbind(f.auth, dir)
	if err != nil || again {
		t.Fatalf("second unbind: yes=%v err=%v", again, err)
	}
	res, err := f.store.Resolve(dir)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != ResolveUnbound {
		t.Fatalf("status after unbind = %q", res.Status)
	}
}

func TestResolveFromLinkedWorktreeSharesBinding(t *testing.T) {
	f := newFixture(t)
	repo := f.root + "/repo"
	if err := mkdirAll(repo); err != nil {
		t.Fatal(err)
	}
	initRepo(t, repo, "https://github.com/example/shared.git")
	worktree := f.root + "/linked"
	runGit(t, repo, "worktree", "add", "-q", "--detach", worktree, "HEAD")

	if _, _, err := f.store.Bind(f.auth, projA, repo, false); err != nil {
		t.Fatalf("bind repository: %v", err)
	}
	res, err := f.store.Resolve(worktree)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != ResolveBound || res.ProjectID != projA {
		t.Fatalf("linked worktree resolve = %+v", res)
	}

	other := f.root + "/other-checkout"
	if err := mkdirAll(other); err != nil {
		t.Fatal(err)
	}
	initRepo(t, other, "https://github.com/example/shared.git")
	res, err = f.store.Resolve(other)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != ResolveUnbound {
		t.Fatalf("unregistered checkout with the same remote = %+v", res)
	}
}

func TestSeveralDirectoriesPerProject(t *testing.T) {
	f := newFixture(t)
	for _, name := range []string{"mpm", "gateway"} {
		if _, _, err := f.store.Bind(f.auth, projA, f.dir(name), false); err != nil {
			t.Fatalf("bind %s: %v", name, err)
		}
	}
	for _, name := range []string{"mpm", "gateway"} {
		res, err := f.store.Resolve(f.dir(name))
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != ResolveBound || res.ProjectID != projA {
			t.Fatalf("resolve %s = %+v", name, res)
		}
	}
}
