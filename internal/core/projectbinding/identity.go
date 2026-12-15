// Package projectbinding owns the operator-registered mapping from a
// local project directory or git-repository identity to an existing
// project in the projects substrate.
//
// It deliberately does NOT derive a project from a path. The identity
// produced here is only a KEY used to look up a registration made by an
// operator. A git remote, a .mpm-project-id file, a lifecycle pj_ id, a
// directory basename and an unregistered cwd never select a project.
package projectbinding

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	internal "github.com/flowbyte-com/mpm-core"
)

const (
	// KindGit is a repository identity keyed by the common git dir.
	KindGit = "git"
	// KindDirectory is a non-git directory identity keyed by its
	// canonical path.
	KindDirectory = "directory"

	gitPrefix = "git:"
	dirPrefix = "dir:"

	gitProbeTimeout = 5 * time.Second
)

// Identity is the canonical lookup key of a registered binding.
type Identity struct {
	// Key is the exact binding_key stored in the substrate.
	Key string
	// Kind is KindGit or KindDirectory.
	Kind string
	// CanonicalDir is the canonical form of the caller's directory.
	CanonicalDir string
	// CommonDir is set for KindGit and is the canonical common git dir.
	CommonDir string
}

// BindingIdentity derives a LOOKUP KEY for a local directory. It does not
// read any project id and does not consult the database.
//
// A git repository is keyed by its common git directory so a linked
// worktree shares the registration of its parent repository. A non-git
// directory is keyed by its canonical path (symlinks resolved). The git
// remote URL is never read: two checkouts of the same remote are distinct
// local identities unless each is registered.
func BindingIdentity(dir string) (Identity, error) {
	canonical, err := internal.CanonicalizeLocalPath(dir)
	if err != nil {
		return Identity{}, fmt.Errorf("%w: %v", ErrInvalidDirectory, err)
	}
	info, err := os.Stat(canonical)
	if err != nil || !info.IsDir() {
		return Identity{}, fmt.Errorf("%w: %q is not a directory", ErrInvalidDirectory, dir)
	}

	if common, ok := gitCommonDir(canonical); ok {
		resolved, err := internal.CanonicalizeLocalPath(common)
		if err == nil {
			common = resolved
		}
		return Identity{
			Key:          gitPrefix + common,
			Kind:         KindGit,
			CanonicalDir: canonical,
			CommonDir:    common,
		}, nil
	}

	return Identity{
		Key:          dirPrefix + canonical,
		Kind:         KindDirectory,
		CanonicalDir: canonical,
	}, nil
}

// CandidateKeys returns the live binding keys that may legitimately
// describe an input directory.
//
// For a git repository only the exact common-dir key is considered: an
// unregistered repository must stay unbound even if a parent directory
// happens to be registered, and a git remote never selects a project.
// For a non-git directory the exact key and its registered ancestors are
// considered; if those ancestors point at different projects the caller
// must refuse with an ambiguity outcome rather than choose one.
func CandidateKeys(id Identity) []string {
	if id.Kind == KindGit {
		return []string{id.Key}
	}
	keys := []string{id.Key}
	dir := id.CanonicalDir
	for {
		parent := filepath.Dir(dir)
		if parent == dir || parent == "" {
			break
		}
		keys = append(keys, dirPrefix+parent)
		dir = parent
	}
	return keys
}

// gitCommonDir asks git for the repository's common git directory. This
// is the same narrow probe the dispatch worktree provisioner uses; all
// GIT_* variables are stripped so a caller's environment cannot redirect
// it, and it is bounded by a timeout.
func gitCommonDir(dir string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), gitProbeTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--git-common-dir")
	cmd.Env = withoutGitEnv(os.Environ())
	out, err := cmd.Output()
	if err != nil || ctx.Err() != nil {
		return "", false
	}
	value := strings.TrimSpace(string(out))
	if value == "" {
		return "", false
	}
	if !filepath.IsAbs(value) {
		value = filepath.Join(dir, value)
	}
	return value, true
}

func withoutGitEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, entry := range env {
		if strings.HasPrefix(entry, "GIT_") {
			continue
		}
		out = append(out, entry)
	}
	return out
}
