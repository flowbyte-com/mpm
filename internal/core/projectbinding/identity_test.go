package projectbinding

import (
	"os/exec"
	"strings"
	"testing"
)

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v: %s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func initRepo(t *testing.T, dir, remote string) {
	t.Helper()
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "config", "user.email", "test@example.invalid")
	runGit(t, dir, "config", "user.name", "test")
	if err := writeFile(dir+"/f", "x"); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "f")
	runGit(t, dir, "commit", "-qm", "init")
	if remote != "" {
		runGit(t, dir, "remote", "add", "origin", remote)
	}
}

func TestBindingIdentityUsesCommonGitDirForLinkedWorktree(t *testing.T) {
	repo := t.TempDir()
	initRepo(t, repo, "https://github.com/example/shared.git")
	worktree := t.TempDir() + "/wt"
	runGit(t, repo, "worktree", "add", "-q", "--detach", worktree, "HEAD")

	mainID, err := BindingIdentity(repo)
	if err != nil {
		t.Fatal(err)
	}
	wtID, err := BindingIdentity(worktree)
	if err != nil {
		t.Fatal(err)
	}
	if mainID.Kind != KindGit || wtID.Kind != KindGit {
		t.Fatalf("kinds = %q/%q, want git/git", mainID.Kind, wtID.Kind)
	}
	if mainID.Key != wtID.Key {
		t.Fatalf("linked worktree key %q differs from repository key %q", wtID.Key, mainID.Key)
	}
	if !strings.HasPrefix(mainID.Key, gitPrefix) {
		t.Fatalf("git key %q lacks the git prefix", mainID.Key)
	}

	other := t.TempDir()
	initRepo(t, other, "https://github.com/example/shared.git")
	otherID, err := BindingIdentity(other)
	if err != nil {
		t.Fatal(err)
	}
	if otherID.Key == mainID.Key {
		t.Fatal("an unregistered second checkout of the same remote shares the local key")
	}
}

func TestBindingIdentityDirectoryAndCandidateAncestors(t *testing.T) {
	root := t.TempDir()
	dir := root + "/repo/sub/deep"
	if err := mkdirAll(dir); err != nil {
		t.Fatal(err)
	}
	id, err := BindingIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	if id.Kind != KindDirectory || !strings.HasPrefix(id.Key, dirPrefix) {
		t.Fatalf("identity = %+v, want a dir: key", id)
	}
	keys := CandidateKeys(id)
	if len(keys) < 3 || keys[0] != id.Key {
		t.Fatalf("candidate keys = %v", keys)
	}
	found := false
	for _, key := range keys {
		if strings.HasSuffix(key, "/sub") {
			found = true
		}
	}
	if !found {
		t.Fatalf("candidate keys do not include the registered ancestor /sub: %v", keys)
	}
}

func TestBindingIdentityRejectsMissingOrFile(t *testing.T) {
	if _, err := BindingIdentity(t.TempDir() + "/absent"); err == nil {
		t.Fatal("missing directory was accepted")
	}
	f := t.TempDir() + "/file"
	if err := writeFile(f, "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := BindingIdentity(f); err == nil {
		t.Fatal("a regular file was accepted as a directory")
	}
}
