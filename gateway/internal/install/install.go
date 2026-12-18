// Package install discovers the approved components of a versioned gateway
// installation from the running executable.
//
// Discovery locates paths; it never grants approval. A discovered binary is
// accepted only when its digest matches a pin supplied by the trusted caller
// (compiled into the release binary). Hashing arbitrary discovered bytes and
// treating the result as authority is explicitly not done here.
package install

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	binDirName       = "bin"
	trustedDirName   = "trusted"
	backendName      = "mpm-mcp"
	launcherName     = "launch-sandbox.py"
	tunnelClientName = "tunnel-client-official"
)

// Pins are the trusted approvals supplied by the caller. An empty pin refuses
// the corresponding component rather than approving whatever was discovered.
type Pins struct {
	BackendSHA256      string
	TunnelClientSHA256 string
}

// Layout is a verified, approved installation.
type Layout struct {
	Exe                string
	ReleaseDir         string
	Backend            string
	BackendSHA256      string
	Launcher           string
	TunnelClient       string
	TunnelClientSHA256 string
	GatewaySHA256      string
}

// Digest returns the SHA-256 of a regular file.
func Digest(path string) (string, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() || st.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("%s is not a regular file", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:]), nil
}

// noSymlinkComponents refuses a symlink anywhere between stop and path, so a
// discovered component cannot be substituted through the filesystem.
func noSymlinkComponents(path, stop string) error {
	p := filepath.Clean(path)
	root := filepath.Clean(stop)
	for {
		st, err := os.Lstat(p)
		if err == nil && st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s must not be a symlink", p)
		}
		if p == root || p == "/" || p == "." {
			return nil
		}
		parent := filepath.Dir(p)
		if parent == p {
			return nil
		}
		p = parent
	}
}

// VerifyComponent checks that an explicit component path is a regular file
// with no symlink component between stop and path.
func VerifyComponent(path, stop string) error {
	if path == "" {
		return fmt.Errorf("component path is empty")
	}
	if err := noSymlinkComponents(path, stop); err != nil {
		return err
	}
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	return nil
}

// Discover resolves exe to its versioned release, locates the trusted
// components and checks each approved binary against the supplied pins.
func Discover(exe string, pins Pins) (*Layout, error) {
	if exe == "" {
		var err error
		exe, err = os.Executable()
		if err != nil {
			return nil, fmt.Errorf("install: resolve executable: %w", err)
		}
	}
	real, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return nil, fmt.Errorf("install: resolve installation path: %w", err)
	}
	binDir := filepath.Dir(real)
	if filepath.Base(binDir) != binDirName {
		return nil, fmt.Errorf("install: gateway must run from a versioned release bin/ directory (%s)", binDir)
	}
	releaseDir := filepath.Dir(binDir)
	trustedDir := filepath.Join(releaseDir, trustedDirName)
	if st, err := os.Stat(trustedDir); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("install: trusted component directory missing: %s", trustedDir)
	}

	// The consolidated release builds the backend from the same canonical
	// source revision as the core binaries and carries it at bin/mpm-mcp;
	// the gateway's compiled pin is stamped from that exact build. Older
	// separately packaged releases carried trusted/mpm-mcp, so retain that
	// path as the fallback when the same-release bin/mpm-mcp is absent.
	backend := filepath.Join(releaseDir, binDirName, backendName)
	if _, err := os.Lstat(backend); os.IsNotExist(err) {
		backend = filepath.Join(trustedDir, backendName)
	}
	launcher := filepath.Join(trustedDir, launcherName)
	client := filepath.Join(trustedDir, tunnelClientName)
	for _, p := range []string{real, backend, launcher, client} {
		if err := noSymlinkComponents(p, releaseDir); err != nil {
			return nil, fmt.Errorf("install: %w", err)
		}
	}

	if pins.BackendSHA256 == "" {
		return nil, fmt.Errorf("install: no approved backend pin available")
	}
	bsum, err := Digest(backend)
	if err != nil {
		return nil, fmt.Errorf("install: approved backend unreadable: %w", err)
	}
	if bsum != pins.BackendSHA256 {
		return nil, fmt.Errorf("install: backend identity changed (expected pin %s, found %s); refusing substitution", pins.BackendSHA256, bsum)
	}
	if pins.TunnelClientSHA256 == "" {
		return nil, fmt.Errorf("install: no approved tunnel-client pin available")
	}
	csum, err := Digest(client)
	if err != nil {
		return nil, fmt.Errorf("install: approved tunnel-client unreadable: %w", err)
	}
	if csum != pins.TunnelClientSHA256 {
		return nil, fmt.Errorf("install: tunnel-client identity changed (expected pin %s, found %s); refusing substitution", pins.TunnelClientSHA256, csum)
	}
	if st, err := os.Stat(launcher); err != nil || !st.Mode().IsRegular() {
		return nil, fmt.Errorf("install: trusted launcher missing or not a regular file: %s", launcher)
	}
	gsum, err := Digest(real)
	if err != nil {
		return nil, fmt.Errorf("install: gateway executable unreadable: %w", err)
	}
	return &Layout{
		Exe: real, ReleaseDir: releaseDir,
		Backend: backend, BackendSHA256: bsum,
		Launcher:     launcher,
		TunnelClient: client, TunnelClientSHA256: csum,
		GatewaySHA256: gsum,
	}, nil
}

// Manifest is the minimal authority consumed by the trusted launcher. It is
// derived from a verified Layout and an explicit authoritative root.
type Manifest struct {
	PilotRoot     string `json:"pilot_root"`
	GatewayBinary string `json:"gateway_binary"`
	GatewaySHA256 string `json:"gateway_sha256"`
	BackendBinary string `json:"backend_binary"`
	BackendSHA256 string `json:"backend_sha256"`
}

// ManifestBytes renders the derived manifest for a verified layout and root.
func ManifestBytes(l *Layout, root string) ([]byte, error) {
	if l == nil || root == "" {
		return nil, fmt.Errorf("install: layout and authoritative root required")
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("install: resolve authoritative root: %w", err)
	}
	m := Manifest{
		PilotRoot: realRoot, GatewayBinary: l.Exe, GatewaySHA256: l.GatewaySHA256,
		BackendBinary: l.Backend, BackendSHA256: l.BackendSHA256,
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

// ManifestMatches reports whether path already holds the exact derived
// manifest, so setup can avoid needless rewrites on retry.
func ManifestMatches(path string, want []byte) bool {
	got, err := os.ReadFile(path)
	return err == nil && string(got) == string(want)
}

// AtomicWrite writes raw to path with mode 0600 via a same-directory temporary
// file and rename. Existing files are replaced only by an explicit caller.
func AtomicWrite(path string, raw []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".gateway-setup-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	// tmp.Chmod(0600) established the final mode before the rename; rename is
	// the commit point and has no post-rename chmod that could fail ambiguously.
	return nil
}

// DefaultStateDir is the stable per-user location for operator-owned gateway
// state. It is deliberately outside any versioned release directory so a
// release pointer change cannot silently reselect it.
func DefaultStateDir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("install: user config dir unavailable: %w", err)
	}
	if base == "" || !filepath.IsAbs(base) {
		return "", fmt.Errorf("install: invalid user config dir")
	}
	return filepath.Join(base, "mpm", "gateway"), nil
}

// Paths collects the stable state paths derived from a state directory.
type Paths struct {
	StateDir   string
	ConfigPath string
	Manifest   string
	RuntimeDir string
	Credential string
	LogPath    string
	AuditRoot  string
	AuditPath  string
}

// DerivePaths returns operator state paths under stateDir. Callers must ensure
// the audit boundary is outside the institutional data directory.
func DerivePaths(stateDir string) Paths {
	return Paths{
		StateDir:   stateDir,
		ConfigPath: filepath.Join(stateDir, "gateway.json"),
		Manifest:   filepath.Join(stateDir, "launch-manifest.json"),
		RuntimeDir: filepath.Join(stateDir, "runtime"),
		Credential: filepath.Join(stateDir, "runtime.key"),
		LogPath:    filepath.Join(stateDir, "runtime", "gateway.log"),
		AuditRoot:  filepath.Join(stateDir, "audit"),
		AuditPath:  filepath.Join(stateDir, "audit", "gateway.log"),
	}
}

// ValidateCredentialFile checks the protected file reference shape and mode
// without reading or returning any credential value.
func ValidateCredentialFile(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("credential file must be a regular file")
	}
	if st.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("credential file must be private (0600)")
	}
	return nil
}

// WriteCredentialFile creates or replaces a private 0600 credential file.
// The value is accepted as a parameter only from a trusted prompt/reference,
// never from argv, config output, logs or audit records.
func WriteCredentialFile(path, value string) error {
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("credential value is empty")
	}
	return AtomicWrite(path, append([]byte(strings.TrimSpace(value)), '\n'))
}
