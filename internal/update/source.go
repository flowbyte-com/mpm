package update

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// SourceKind names where a candidate comes from.
type SourceKind string

const (
	// SourceGitHub is the default: a published GitHub release.
	SourceGitHub SourceKind = "github"
	// SourceGit is an explicit development mode: a branch or commit.
	SourceGit SourceKind = "git"
	// SourceLocal is an explicit development mode: a local checkout.
	SourceLocal SourceKind = "local"
)

// Source is a resolved candidate: what to install and where it came
// from. Resolve it with ResolveSource; build it with BuildCandidate.
type Source struct {
	Kind SourceKind
	// Ref is the operator's request: version tag, branch, commit SHA or
	// directory. Empty means "the default" (latest stable release).
	Ref string
	// Rev is the immutable revision label the candidate will install
	// as (a tag like v0.2.0 for releases, a commit SHA otherwise).
	Rev string
	// Commit is the exact commit the candidate was built from.
	Commit string
	// Version is the product version string.
	Version string
}

// Candidate is a staged, unvalidated bundle directory plus its source
// identity.
type Candidate struct {
	Source Source
	// Dir is the assembled bundle directory, ready for ValidateBundle.
	Dir string
	// WorkDir is scratch the caller must remove (the download or clone
	// area). Empty when there is nothing to clean.
	WorkDir string
}

// ReleaseFetcher resolves and downloads published releases. The
// production implementation talks to the GitHub API; tests substitute a
// local HTTP server.
type ReleaseFetcher interface {
	// LatestStable resolves the newest published, non-draft,
	// non-prerelease release for the repository, or the exact release
	// named by tag ("" means latest).
	LatestStable(tag string) (ReleaseInfo, error)
	// DownloadBundle fetches and verifies the platform bundle for a
	// release into dir, returning the extracted bundle directory.
	DownloadBundle(info ReleaseInfo, dir string) (string, error)
}

// ReleaseInfo describes one published release.
type ReleaseInfo struct {
	Tag     string
	Commit  string
	Version string
	// Assets maps asset names to download URLs.
	Assets map[string]string
	// Checksums maps file names inside the bundle archive to hex
	// digests, parsed from the release's SHA256SUMS.
	Checksums map[string]string
}

// Builder turns a source checkout into a candidate bundle directory.
// The production implementation shells out to git/make; tests
// substitute a fake that assembles fixture bundles.
type Builder interface {
	// BuildFromCheckout builds the checkout at srcDir into a bundle at
	// dstDir (creating bin/, RELEASE.json, payload, schema DDL),
	// returning the exact commit the build came from.
	BuildFromCheckout(srcDir, dstDir string) (commit string, err error)
}

// FTS5BuildFlags are the three flags that must ALL be set for a working
// build (see AGENTS.md §1 — the third, -lm, is the one that gets
// missed). The updater builds with the same discipline as `make build`.
var (
	fts5CFLAGS  = "-DSQLITE_ENABLE_FTS5=1"
	fts5Tags    = "fts5"
	fts5Ldflags = "-lm"
)

// GoBuilder builds with the Go toolchain directly. It is what
// --branch/--commit/--from use: `make build` would work, but the
// updater must not assume a Makefile target it does not own, and must
// control the output directory precisely.
type GoBuilder struct {
	// Go is the go binary ("go" resolves via PATH).
	Go string
	// BuildFlags carries -tags/-ldflags provenance. Defaults apply the
	// FTS5 discipline and stamp buildinfo from the checkout.
	BuildFlags func(srcDir string) (cgoCFLAGS, cgoLDFLAGS, tags, ldflags string)
	// Binaries are the binaries to build, in promotion order. Defaults
	// to the five runtime binaries plus the standalone updater.
	Binaries []string
	// PayloadCheck, when true (default), requires the OpenCode payload
	// to stage — same fail-closed rule as validation.
	PayloadCheck bool
	// CacheDir overrides the directory the Go build cache lives in.
	// Empty means a scratch directory beside the candidate bundle,
	// never in the operator's HOME. A caller that builds several
	// candidates can point them at one cache.
	CacheDir string
	// GatewayTunnelClient names an explicitly supplied official tunnel-client
	// executable (the verified external dependency pinned in the gateway
	// release). Empty falls back to MPM_GATEWAY_TUNNEL_CLIENT, then to the
	// deterministic official-release fetch performed by the staging helper.
	// The helper verifies the exact compiled pin and fails closed.
	GatewayTunnelClient string
	// GatewayTunnelClientArchive names an explicitly supplied verified
	// official tunnel-client release archive (v0.0.23 zip) for offline
	// extraction. Empty falls back to MPM_GATEWAY_TUNNEL_CLIENT_ARCHIVE.
	GatewayTunnelClientArchive string

	// PayloadBuilder builds the checkout's runtime package payloads
	// before they are staged.
	//
	// Defaults to buildRuntimePayloads — the documented
	// `npm ci && npm run build` — because the compiled plugin output
	// is a build product that is not in source control. A checkout
	// that has not been built has no payload at all, and the only
	// alternative to building it is to copy whatever compiled files
	// happen to be lying around, which is how a bundle ends up
	// carrying a plugin built from a different revision.
	//
	// The environment tells the build where it may write: a scratch
	// tree for the isolated build, and a cache directory for the
	// toolchain's caches. Neither is ever inside the operator's HOME.
	//
	// A test may substitute its own builder; production never does.
	PayloadBuilder func(srcDir string, env payloadBuildEnv) (payloadSources, error)
}

func (b GoBuilder) binaries() []string {
	if len(b.Binaries) > 0 {
		return b.Binaries
	}
	return append(append([]string{}, runtimeBinaries...), UpdaterBinaryName)
}

// BuildFromCheckout implements Builder.
func (b GoBuilder) BuildFromCheckout(srcDir, dstDir string) (string, error) {
	commit, err := gitHeadCommit(srcDir)
	if err != nil {
		return "", err
	}
	tree := gitHeadTree(srcDir)
	version := readVersionFile(srcDir)
	goBin := b.Go
	if goBin == "" {
		goBin = "go"
	}
	binDir := filepath.Join(dstDir, "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		return "", err
	}
	cflags, ldflags, tags, ld := b.BuildFlagsOrDefault(srcDir)
	// The build cache lives in the caller's work area, never in the
	// operator's HOME. The updater inherits the operator's environment,
	// and the operator may run with HOME pointed at the data root
	// (isolated updates, tests); a GOCACHE under HOME would scatter
	// read-only module files across the installation and break
	// cleanup. The module cache itself is shared read-only, which is
	// safe and fast.
	workDir := filepath.Dir(dstDir)
	cacheRoot := b.CacheDir
	if cacheRoot == "" {
		cacheRoot = filepath.Join(workDir, "cache")
	}
	goCache := filepath.Join(cacheRoot, "go")
	if err := os.MkdirAll(goCache, 0755); err != nil {
		return "", err
	}
	// Build the gateway last: its compiled backend pin is derived from the
	// exact same-release mpm-mcp binary produced just before it.
	buildGateway := false
	ordered := make([]string, 0, len(b.binaries()))
	for _, bin := range b.binaries() {
		if bin == "mpm-gateway" {
			buildGateway = true
			continue
		}
		ordered = append(ordered, bin)
	}
	if buildGateway {
		ordered = append(ordered, "mpm-gateway")
	}
	for _, bin := range ordered {
		out := filepath.Join(binDir, bin)
		var cmd *exec.Cmd
		if bin == "mpm-gateway" {
			backendPath := filepath.Join(binDir, "mpm-mcp")
			backendSHA, backendVersion, err := gatewayBackendIdentity(backendPath, commit)
			if err != nil {
				return "", err
			}
			// The gateway is a nested Go module with its own module path and
			// go directive. Stamp its version package with the same source
			// provenance as the core binaries AND the compiled backend pin of
			// the same-release mpm-mcp binary.
			shortCommit := provenanceLdflag(ld, "ShortCommit")
			if shortCommit == "" {
				shortCommit = commit
				if len(shortCommit) > 8 {
					shortCommit = shortCommit[:8]
				}
			}
			dirty := provenanceLdflag(ld, "Dirty")
			if dirty == "" {
				dirty = "unknown"
			}
			buildType := provenanceLdflag(ld, "BuildType")
			if buildType == "" {
				buildType = "development"
			}
			gwLd := fmt.Sprintf("-X github.com/flowbyte-com/mpm-gateway/internal/version.Version=%s -X github.com/flowbyte-com/mpm-gateway/internal/version.Commit=%s -X github.com/flowbyte-com/mpm-gateway/internal/version.ShortCommit=%s -X github.com/flowbyte-com/mpm-gateway/internal/version.Dirty=%s -X github.com/flowbyte-com/mpm-gateway/internal/version.BuildType=%s -X github.com/flowbyte-com/mpm-gateway/internal/version.BuiltAt=%s -X github.com/flowbyte-com/mpm-gateway/internal/version.BackendPinnedSHA256=%s -X github.com/flowbyte-com/mpm-gateway/internal/version.BackendPinnedVersion=%s",
				version, commit, shortCommit, dirty, buildType, time.Unix(epochFromLdflags(ld), 0).UTC().Format(time.RFC3339), backendSHA, backendVersion)
			if epochFromLdflags(ld) == 0 {
				gwLd = fmt.Sprintf("-X github.com/flowbyte-com/mpm-gateway/internal/version.Version=%s -X github.com/flowbyte-com/mpm-gateway/internal/version.Commit=%s -X github.com/flowbyte-com/mpm-gateway/internal/version.ShortCommit=%s -X github.com/flowbyte-com/mpm-gateway/internal/version.Dirty=%s -X github.com/flowbyte-com/mpm-gateway/internal/version.BuildType=%s -X github.com/flowbyte-com/mpm-gateway/internal/version.BackendPinnedSHA256=%s -X github.com/flowbyte-com/mpm-gateway/internal/version.BackendPinnedVersion=%s",
					version, commit, shortCommit, dirty, buildType, backendSHA, backendVersion)
			}
			cmd = exec.Command(goBin, "build", "-trimpath", "-ldflags", gwLd, "-o", out, "./cmd/mpm-gateway") //nolint:gosec
			cmd.Dir = filepath.Join(srcDir, "gateway")
		} else {
			cmd = exec.Command(goBin, "build", "-tags", tags, "-ldflags", ld, "-o", out, "./cmd/"+bin) //nolint:gosec
			cmd.Dir = srcDir
		}
		cmd.Env = append(os.Environ(),
			"CGO_CFLAGS="+cflags, "CGO_LDFLAGS="+ldflags, "GOCACHE="+goCache,
			"GOTOOLCHAIN=auto")
		if raw, err := cmd.CombinedOutput(); err != nil {
			return "", fmt.Errorf("building %s failed: %v\n%s", bin, err, raw)
		}
		if bin == "mpm-gateway" {
			if err := verifyBuiltGatewayPin(filepath.Join(binDir, "mpm-gateway"), filepath.Join(binDir, "mpm-mcp")); err != nil {
				return "", err
			}
		}
	}
	if err := b.stageGatewayTrustedAssets(srcDir, dstDir); err != nil {
		return "", err
	}
	if err := WriteRelease(dstDir, commit, commit, tree, time.Now().Unix(), version); err != nil {
		return "", err
	}
	// The runtime package payload is a BUILD PRODUCT and must be built
	// from this checkout before it can be staged. Doing it here, in the
	// checkout the build came from, is what keeps the bundle's payload
	// and the bundle's identity describing the same revision.
	env := payloadBuildEnv{
		Scratch: filepath.Join(workDir, "payload-build"),
		Cache:   filepath.Join(cacheRoot, "npm"),
	}
	if err := os.MkdirAll(env.Scratch, 0755); err != nil {
		return "", err
	}
	sources, err := b.buildPayloads(srcDir, env)
	if err != nil {
		return "", err
	}
	// The release-scoped host assets come BEFORE the runtime payload,
	// exactly as install.sh and scripts/assemble-release-bundle.sh
	// order them. They are what the installed managed block points at
	// and what the per-adapter installers import by path, so a bundle
	// without them installs an installation whose own instructions are
	// dangling. The payload lands in the same adapter directory and its
	// validator only requires the files the payload manifest names, so
	// the two sets coexist.
	if err := stageHostAssets(srcDir, dstDir); err != nil {
		return "", err
	}
	if err := stagePayloads(srcDir, dstDir, sources); err != nil {
		if b.payloadRequired() {
			return "", err
		}
	}
	if err := stageSchemaDDL(srcDir, dstDir); err != nil {
		return "", err
	}
	return commit, nil
}

// buildPayloads builds the checkout's runtime package payloads, using
// the builder the caller supplied or the documented npm build.
func (b GoBuilder) buildPayloads(srcDir string, env payloadBuildEnv) (payloadSources, error) {
	if b.PayloadBuilder != nil {
		return b.PayloadBuilder(srcDir, env)
	}
	return buildRuntimePayloads(srcDir, env)
}

// provenanceLdflag extracts one string value stamped into internal/buildinfo
// by the provenance ldflags payload.
func provenanceLdflag(ld, field string) string {
	needle := ".buildinfo." + field + "="
	i := strings.Index(ld, needle)
	if i < 0 {
		return ""
	}
	rest := ld[i+len(needle):]
	if j := strings.IndexAny(rest, " \t\"'"); j >= 0 {
		rest = rest[:j]
	}
	return rest
}

// epochFromLdflags extracts the build epoch stamped into the mpm provenance
// ldflags when present; zero means no epoch could be recovered.
func epochFromLdflags(ld string) int64 {
	const needle = ".BuildEpoch="
	if i := strings.Index(ld, needle); i >= 0 {
		rest := ld[i+len(needle):]
		if j := strings.IndexAny(rest, " \t\"'"); j >= 0 {
			rest = rest[:j]
		}
		if n, err := strconv.ParseInt(rest, 10, 64); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

// gatewayBackendIdentity reads the exact same-release mpm-mcp binary's digest
// and self-reported version/commit identity. The expected commit must match
// the checkout's revision so a mixed release cannot be pinned.
func gatewayBackendIdentity(path, expectedCommit string) (string, string, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return "", "", fmt.Errorf("gateway build requires the same-release backend binary at %s: %w", path, err)
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
		return "", "", fmt.Errorf("gateway build backend %s must be a regular non-symlink file", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", "", fmt.Errorf("read gateway build backend %s: %w", path, err)
	}
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])
	proc := exec.Command(path, "--version") //nolint:gosec
	out, err := proc.Output()
	if err != nil {
		return "", "", fmt.Errorf("gateway build backend %s did not report its version: %w", path, err)
	}
	lines := strings.Split(string(out), "\n")
	if len(lines) == 0 || !strings.HasPrefix(lines[0], "MPM ") {
		return "", "", fmt.Errorf("gateway build backend %s did not report an MPM version line", path)
	}
	version := strings.TrimSpace(strings.TrimPrefix(lines[0], "MPM "))
	reportedCommit := ""
	for _, line := range lines[1:] {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "commit:") {
			reportedCommit = strings.TrimSpace(strings.TrimPrefix(trimmed, "commit:"))
			break
		}
	}
	if version == "" || reportedCommit == "" {
		return "", "", fmt.Errorf("gateway build backend %s did not report both version and commit identity", path)
	}
	if reportedCommit != expectedCommit {
		return "", "", fmt.Errorf("gateway build backend reports commit %q but this build expects %q; refusing to pin a mixed release", reportedCommit, expectedCommit)
	}
	return digest, version, nil
}

// verifyBuiltGatewayPin is a write-path read-back assertion: the gateway
// binary we just built must report the exact backend pin we stamped.
func verifyBuiltGatewayPin(gatewayPath, backendPath string) error {
	out, err := exec.Command(gatewayPath, "version", "--json").Output() //nolint:gosec
	if err != nil {
		return fmt.Errorf("built gateway did not report version JSON: %w", err)
	}
	var doc struct {
		PinnedBackendSHA256  string `json:"pinned_backend_sha256"`
		PinnedBackendVersion string `json:"pinned_backend_version"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		return fmt.Errorf("built gateway version JSON is invalid: %w", err)
	}
	raw, err := os.ReadFile(backendPath)
	if err != nil {
		return fmt.Errorf("read built backend for pin verification: %w", err)
	}
	sum := sha256.Sum256(raw)
	if doc.PinnedBackendSHA256 != hex.EncodeToString(sum[:]) || doc.PinnedBackendVersion == "" {
		return fmt.Errorf("built gateway does not carry the same-release backend pin")
	}
	return nil
}

// stageGatewayTrustedAssets stages the launcher and the verified official
// tunnel-client bytes into the candidate bundle. The backend is the
// same-release bin/mpm-mcp binary already built above; the staging helper
// verifies it against the gateway's compiled pin and writes the release
// manifest.
func (b GoBuilder) stageGatewayTrustedAssets(srcDir, dstDir string) error {
	helper := filepath.Join(srcDir, "scripts", "stage_gateway_trusted_assets.py")
	if _, err := os.Stat(helper); err != nil {
		return fmt.Errorf("the checkout has no gateway trusted-asset staging helper at %s: %w", helper, err)
	}
	python, err := pythonBinary()
	if err != nil {
		return err
	}
	args := []string{helper, "--source-root", srcDir, "--bundle", dstDir}
	if b.GatewayTunnelClient != "" {
		args = append(args, "--tunnel-client", b.GatewayTunnelClient)
	}
	if b.GatewayTunnelClientArchive != "" {
		args = append(args, "--tunnel-client-archive", b.GatewayTunnelClientArchive)
	}
	cmd := exec.Command(python, args...) //nolint:gosec
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("the gateway trusted assets could not be staged: %v\n%s", err, out)
	}
	return nil
}

// BuildFlagsOrDefault applies the FTS5 discipline with buildinfo
// stamping from the checkout.
//
// The ldflags come from scripts/build-provenance.sh — the same single
// source of truth `make build` uses — so a binary the updater builds
// carries the same identity a Makefile-built binary would. An
// unstamped binary would fail the anti-mixture check at validation
// time (fail closed); stamping here is what makes a development build
// installable.
func (b GoBuilder) BuildFlagsOrDefault(srcDir string) (cgoCFLAGS, cgoLDFLAGS, tags, ldflags string) {
	if b.BuildFlags != nil {
		return b.BuildFlags(srcDir)
	}
	return fts5CFLAGS, fts5Ldflags, fts5Tags, provenanceLdflags(srcDir)
}

// provenanceLdflags asks the checkout's own build-provenance script for
// the linker stamp. Empty on any failure: the candidate then builds
// unstamped and validation refuses it, rather than stamping a guess.
func provenanceLdflags(srcDir string) string {
	script := filepath.Join(srcDir, "scripts", "build-provenance.sh")
	out, err := exec.Command("bash", script, "ldflags").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func (b GoBuilder) payloadRequired() bool { return true }

// gitHeadTree returns the tree of the checkout's HEAD. An unavailable
// tree is reported as empty: the release can still be built, but the
// readiness checker cannot bind model-facing evidence to a source tree.
func gitHeadTree(srcDir string) string {
	out, err := exec.Command("git", "-C", srcDir, "rev-parse", "HEAD^{tree}").Output() //nolint:gosec
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// gitHeadCommit resolves a checkout to its immutable HEAD SHA without
// changing anything.
func gitHeadCommit(srcDir string) (string, error) {
	out, err := exec.Command("git", "-C", srcDir, "rev-parse", "HEAD").Output() //nolint:gosec
	if err != nil {
		return "", fmt.Errorf("could not resolve the checkout at %s to a commit: %w", srcDir, err)
	}
	sha := strings.TrimSpace(string(out))
	if len(sha) != 40 || strings.Trim(sha, "0123456789abcdef") != "" {
		return "", fmt.Errorf("the checkout at %s resolved to %q, which is not a commit SHA", srcDir, sha)
	}
	return sha, nil
}

// gitIsDirty reports uncommitted changes (tracked files) and untracked
// files that are not ignored. A dirty tree is refused by default: an
// update built from it would record a commit SHA that does not describe
// what was actually built.
func gitIsDirty(srcDir string) (bool, string, error) {
	out, err := exec.Command("git", "-C", srcDir, "status", "--porcelain").Output() //nolint:gosec
	if err != nil {
		return false, "", fmt.Errorf("could not inspect the checkout at %s: %w", srcDir, err)
	}
	s := strings.TrimSpace(string(out))
	return s != "", s, nil
}

func readVersionFile(srcDir string) string {
	raw, err := os.ReadFile(filepath.Join(srcDir, "VERSION"))
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(raw))
}

// stageSchemaDDL embeds the substrate's lifecycle_events DDL so the
// preflight travels with the bundle (same rule install.sh applies).
//
// IT FAILS CLOSED. A bundle with no preflight is a bundle whose
// schema-collision check silently degrades to a no-op: the updater
// would compare the live table against nothing and report success.
// That is the exact harm the preflight exists to prevent, and it is
// invisible until a destructive schema change reaches the live
// database.
//
// So an unreadable schema source is an error, and an unextractable
// DDL is an error. Neither is "this checkout ships no DDL": the
// substrate's schema is not optional, and a bundle that cannot carry
// it must not be published or installed.
func stageSchemaDDL(srcDir, dstDir string) error {
	raw, err := os.ReadFile(filepath.Join(srcDir, "internal", "core", "schema.go"))
	if err != nil {
		return fmt.Errorf("the checkout's substrate schema could not be read (%s): %w; a bundle without it would install a runtime whose schema-collision preflight cannot run", filepath.Join(srcDir, "internal", "core", "schema.go"), err)
	}
	ddl, err := extractLifecycleDDL(string(raw))
	if err != nil {
		return fmt.Errorf("the substrate's lifecycle_events DDL could not be extracted: %w; a bundle without it would install a runtime whose schema-collision preflight cannot run", err)
	}
	dir := filepath.Join(dstDir, "schema")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "lifecycle_events.sql"), []byte(ddl), 0644)
}

// GitHubFetcher is the production ReleaseFetcher: the public GitHub API
// for metadata, release asset URLs for the bundle. Ordinary users need
// no Go, Node or Git — just HTTPS to github.com.
type GitHubFetcher struct {
	// APIBase is the API root (default https://api.github.com).
	APIBase string
	// Repository is "owner/name" (default flowbyte-com/mpm).
	Repository string
	// Client bounds the whole operation. Defaults: 30s per request,
	// 512MiB download cap.
	Client *http.Client
	// PlatformAsset selects the bundle asset, e.g.
	// "mpm_v0.2.0_linux_amd64.tar.gz". Default: current platform.
	PlatformAsset func(tag string) string
	// Now supplies timestamps for provenance records.
	Now func() time.Time
}

func (f GitHubFetcher) apiBase() string {
	if f.APIBase != "" {
		return strings.TrimRight(f.APIBase, "/")
	}
	return "https://api.github.com"
}

func (f GitHubFetcher) repository() string {
	if f.Repository != "" {
		return f.Repository
	}
	return "flowbyte-com/mpm"
}

func (f GitHubFetcher) client() *http.Client {
	if f.Client != nil {
		return f.Client
	}
	return &http.Client{Timeout: 30 * time.Second}
}

// maxDownloadBytes bounds a bundle download. A release bundle is tens
// of megabytes; half a gigabyte is already absurd, and an unbounded
// read is an unnecessary way to be hurt by someone else's response.
const maxDownloadBytes = 512 << 20

func (f GitHubFetcher) getJSON(url string, v interface{}) error {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "mpm-update")
	resp, err := f.client().Do(req)
	if err != nil {
		return fmt.Errorf("could not reach the release service: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the release service answered HTTP %d for %s", resp.StatusCode, url)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, v)
}

// LatestStable implements ReleaseFetcher.
func (f GitHubFetcher) LatestStable(tag string) (ReleaseInfo, error) {
	var info ReleaseInfo
	base := f.apiBase() + "/repos/" + f.repository()
	if tag != "" {
		var rel githubRelease
		if err := f.getJSON(base+"/releases/tags/"+tag, &rel); err != nil {
			return info, fmt.Errorf("could not resolve release %s: %w", tag, err)
		}
		if rel.Draft {
			return info, fmt.Errorf("release %s is a draft; drafts are never installed", tag)
		}
		if rel.Prerelease {
			return info, fmt.Errorf("release %s is a prerelease; pass an explicit development source instead", tag)
		}
		return releaseInfoFrom(rel), nil
	}
	var rels []githubRelease
	if err := f.getJSON(base+"/releases?per_page=20", &rels); err != nil {
		return info, err
	}
	for _, rel := range rels {
		if rel.Draft || rel.Prerelease {
			continue
		}
		return releaseInfoFrom(rel), nil
	}
	return info, fmt.Errorf("no published stable release found for %s", f.repository())
}

type githubRelease struct {
	TagName    string `json:"tag_name"`
	Target     string `json:"target_commitish"`
	Prerelease bool   `json:"prerelease"`
	Draft      bool   `json:"draft"`
	Assets     []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
	} `json:"assets"`
}

func releaseInfoFrom(rel githubRelease) ReleaseInfo {
	info := ReleaseInfo{Tag: rel.TagName, Commit: rel.Target, Assets: map[string]string{}, Checksums: map[string]string{}}
	for _, a := range rel.Assets {
		info.Assets[a.Name] = a.URL
	}
	return info
}

// DownloadBundle implements ReleaseFetcher.
func (f GitHubFetcher) DownloadBundle(info ReleaseInfo, dir string) (string, error) {
	asset := f.PlatformAssetOrDefault(info.Tag)
	url, ok := info.Assets[asset]
	if !ok {
		return "", fmt.Errorf("release %s has no bundle for this platform (looked for %s)", info.Tag, asset)
	}
	sumsURL, ok := info.Assets["SHA256SUMS"]
	if !ok {
		return "", fmt.Errorf("release %s publishes no SHA256SUMS; refusing an unverifiable bundle", info.Tag)
	}
	work, err := os.MkdirTemp(dir, "download.")
	if err != nil {
		return "", err
	}
	archive := filepath.Join(work, asset)
	if err := f.downloadFile(url, archive); err != nil {
		os.RemoveAll(work)
		return "", err
	}
	sums, err := f.downloadBytes(sumsURL, 1<<20)
	if err != nil {
		os.RemoveAll(work)
		return "", fmt.Errorf("could not fetch SHA256SUMS: %w", err)
	}
	digest, ok := parseChecksumLine(string(sums), asset)
	if !ok {
		os.RemoveAll(work)
		return "", fmt.Errorf("SHA256SUMS does not cover %s; refusing an unverifiable bundle", asset)
	}
	if err := verifyFileSHA256(archive, digest); err != nil {
		os.RemoveAll(work)
		return "", err
	}
	extracted := filepath.Join(work, "bundle")
	if err := extractTarGz(archive, extracted); err != nil {
		os.RemoveAll(work)
		return "", fmt.Errorf("the release archive is not a safe bundle: %w", err)
	}
	return extracted, nil
}

// PlatformAssetOrDefault names the bundle asset for this platform.
func (f GitHubFetcher) PlatformAssetOrDefault(tag string) string {
	if f.PlatformAsset != nil {
		return f.PlatformAsset(tag)
	}
	return fmt.Sprintf("mpm_%s_linux_amd64.tar.gz", tag)
}

func (f GitHubFetcher) downloadFile(url, dst string) error {
	raw, err := f.downloadBytes(url, maxDownloadBytes+1)
	if err != nil {
		return err
	}
	if int64(len(raw)) > maxDownloadBytes {
		return fmt.Errorf("the download exceeds the %d-byte bound; refusing", maxDownloadBytes)
	}
	return os.WriteFile(dst, raw, 0600)
}

func (f GitHubFetcher) downloadBytes(url string, limit int64) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "mpm-update")
	resp, err := f.client().Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not download %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download failed with HTTP %d for %s", resp.StatusCode, url)
	}
	return io.ReadAll(io.LimitReader(resp.Body, limit))
}

func parseChecksumLine(sums, asset string) (string, bool) {
	for _, line := range strings.Split(sums, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		if name == asset && len(fields[0]) == 64 && isHex(fields[0]) {
			return strings.ToLower(fields[0]), true
		}
	}
	return "", false
}

func isHex(s string) bool {
	_, err := hex.DecodeString(s)
	return err == nil
}

func verifyFileSHA256(path, want string) error {
	fh, err := os.Open(path)
	if err != nil {
		return err
	}
	defer fh.Close()
	h := sha256.New()
	if _, err := io.Copy(h, fh); err != nil {
		return err
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != want {
		return fmt.Errorf("checksum mismatch: downloaded %s, expected %s; refusing a corrupt bundle", got, want)
	}
	return nil
}

// extractTarGz unpacks a bundle archive with fail-closed rules: no
// absolute paths, no "..", no symlinks or hardlinks, per-file and total
// size caps. A release archive that escapes its directory is an attack,
// not a bundle.
func extractTarGz(archive, dst string) error {
	fh, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer fh.Close()
	gz, err := gzip.NewReader(io.LimitReader(fh, maxDownloadBytes+1))
	if err != nil {
		return fmt.Errorf("not a gzip archive: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	const maxTotal = maxDownloadBytes
	var total int64
	if err := os.MkdirAll(dst, 0755); err != nil {
		return err
	}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink {
			return fmt.Errorf("archive contains a link %q; refusing", hdr.Name)
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeDir {
			continue
		}
		clean := filepath.Clean("/" + hdr.Name)[1:]
		if clean == "" || clean == "." || strings.HasPrefix(clean, "..") {
			return fmt.Errorf("archive contains an unsafe path %q; refusing", hdr.Name)
		}
		target := filepath.Join(dst, clean)
		if hdr.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(target, 0755); err != nil {
				return err
			}
			continue
		}
		if hdr.Size > 256<<20 {
			return fmt.Errorf("archive member %q exceeds the per-file bound; refusing", hdr.Name)
		}
		total += hdr.Size
		if total > maxTotal {
			return fmt.Errorf("archive exceeds the total size bound; refusing")
		}
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
		if err != nil {
			return err
		}
		_, err = io.CopyN(out, tr, hdr.Size)
		cerr := out.Close()
		if err != nil || cerr != nil {
			return fmt.Errorf("could not extract %q", hdr.Name)
		}
	}
}
