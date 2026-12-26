package remotebash

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
)

// trustedOperatorUID is the owner of privileged helper state, config,
// executables and their parent paths. The helper runs as root, so only root
// (the host operator trust boundary) may own or substitute those inputs.
const trustedOperatorUID = 0

const maxTrustedConfigBytes = 4 << 20

// trustedFileOptions selects additional safety checks for a trusted path.
type trustedFileOptions struct {
	private    bool // no group/other permission bits at all (0600 or stricter)
	executable bool // owner execute bit required
	noExec     bool // reject executable files
}

// validateTrustedParentChain rejects symlinked or writable parent
// directories. A sticky world-writable directory owned by root (for example
// /tmp) is allowed because an untrusted user cannot rename or remove another
// owner's entry inside it.
func validateTrustedParentChain(path string, trustedUID int) error {
	if strings.TrimSpace(path) == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.ContainsRune(path, '\x00') {
		return fmt.Errorf("trusted path must be absolute, clean and NUL-free: %q", path)
	}
	parent := filepath.Dir(path)
	if parent == path {
		return nil
	}
	var ancestors []string
	for p := parent; ; p = filepath.Dir(p) {
		ancestors = append(ancestors, p)
		if p == "/" || p == "." || p == string(filepath.Separator) {
			break
		}
	}
	for i := len(ancestors) - 1; i >= 0; i-- {
		dir := ancestors[i]
		st, err := os.Lstat(dir)
		if err != nil {
			return fmt.Errorf("trusted parent %s unavailable: %w", dir, err)
		}
		if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
			return fmt.Errorf("trusted parent %s must be a real non-symlink directory", dir)
		}
		uid, _, ok := fileOwnerGID(st)
		if !ok {
			return fmt.Errorf("trusted parent %s ownership unavailable", dir)
		}
		// In an unprivileged user namespace the host root may appear as the
		// overflow uid 65534; only the non-production test seam uses a
		// non-zero trustedUID and accepts that root-like mapping.
		rootLike := uid == 0 || (trustedUID != 0 && uid == 65534)
		if uid != trustedUID && !rootLike {
			return fmt.Errorf("trusted parent %s is owned by uid %d, not trusted uid %d", dir, uid, trustedUID)
		}
		perm := st.Mode().Perm()
		if perm&0o022 != 0 && !(rootLike && st.Mode()&os.ModeSticky != 0) {
			return fmt.Errorf("trusted parent %s has unsafe writable mode %04o", dir, perm)
		}
	}
	return nil
}

// validateTrustedDir checks a trusted directory and its parent chain.
func validateTrustedDir(path string, trustedUID int, peerTraverse bool, private bool) error {
	if err := validateTrustedParentChain(path, trustedUID); err != nil {
		return err
	}
	st, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("trusted directory %s unavailable: %w", path, err)
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
		return fmt.Errorf("trusted directory %s must be a real non-symlink directory", path)
	}
	uid, _, ok := fileOwnerGID(st)
	if !ok || uid != trustedUID {
		return fmt.Errorf("trusted directory %s is owned by uid %d, want trusted uid %d", path, uid, trustedUID)
	}
	if st.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
		return fmt.Errorf("trusted directory %s has forbidden setuid/setgid mode %04o", path, st.Mode().Perm())
	}
	perm := st.Mode().Perm()
	if perm&0o022 != 0 {
		return fmt.Errorf("trusted directory %s has unsafe writable mode %04o", path, perm)
	}
	if private && perm&0o077 != 0 {
		return fmt.Errorf("trusted private directory %s has insecure mode %04o", path, perm)
	}
	if peerTraverse && perm&0o001 == 0 {
		return fmt.Errorf("trusted socket directory %s is not traversable by the gateway peer (mode %04o)", path, perm)
	}
	return nil
}

// openTrustedRegular opens a regular file with O_NOFOLLOW after validating its
// parent path and descriptor ownership/mode. It does not trust the path
// resolution beyond the root-owned non-writable parents.
func openTrustedRegular(path string, trustedUID int, opts trustedFileOptions) (*os.File, os.FileInfo, error) {
	if err := validateTrustedParentChain(path, trustedUID); err != nil {
		return nil, nil, err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("open trusted file %s: %w", path, err)
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, fmt.Errorf("stat trusted file %s: %w", path, err)
	}
	if !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, fmt.Errorf("trusted file %s is not a regular non-symlink file", path)
	}
	uid, _, ok := fileOwnerGID(st)
	if !ok || uid != trustedUID {
		_ = f.Close()
		return nil, nil, fmt.Errorf("trusted file %s is owned by uid %d, want trusted uid %d", path, uid, trustedUID)
	}
	if st.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
		_ = f.Close()
		return nil, nil, fmt.Errorf("trusted file %s has forbidden setuid/setgid mode %04o", path, st.Mode().Perm())
	}
	perm := st.Mode().Perm()
	if perm&0o022 != 0 {
		_ = f.Close()
		return nil, nil, fmt.Errorf("trusted file %s has unsafe writable mode %04o", path, perm)
	}
	if opts.private && perm&0o077 != 0 {
		_ = f.Close()
		return nil, nil, fmt.Errorf("trusted private file %s has insecure mode %04o (want 0600 or stricter)", path, perm)
	}
	if opts.executable && perm&0o100 == 0 {
		_ = f.Close()
		return nil, nil, fmt.Errorf("trusted executable %s is not owner-executable (mode %04o)", path, perm)
	}
	if opts.noExec && perm&0o111 != 0 {
		_ = f.Close()
		return nil, nil, fmt.Errorf("trusted file %s must not be executable (mode %04o)", path, perm)
	}
	return f, st, nil
}

func validateTrustedRegularFile(path string, trustedUID int, opts trustedFileOptions) error {
	f, _, err := openTrustedRegular(path, trustedUID, opts)
	if err != nil {
		return err
	}
	return f.Close()
}

// readTrustedConfig reads and parses the helper's operator config from a
// root-owned non-substitutable path with O_NOFOLLOW and bounded bytes.
func readTrustedConfig(path string, trustedUID int) (*config.Config, error) {
	f, _, err := openTrustedRegular(path, trustedUID, trustedFileOptions{noExec: true})
	if err != nil {
		return nil, fmt.Errorf("remote-bash helper config: %w", err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxTrustedConfigBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read remote-bash helper config: %w", err)
	}
	if len(raw) > maxTrustedConfigBytes {
		return nil, fmt.Errorf("remote-bash helper config exceeds %d bytes", maxTrustedConfigBytes)
	}
	cfg, err := config.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("remote-bash helper config: %w", err)
	}
	return cfg, nil
}

// trustedExecutableDependencies returns the fixed host executables the helper
// invokes. The paths are not operator-configurable so they cannot be redirected.
func trustedExecutableDependencies() []string {
	return []string{defaultBwrapPath, defaultBashPath, defaultIDPath}
}

const defaultIDPath = "/usr/bin/id"

// validateTrustedExecutable validates a fixed host executable. A root-owned
// system symlink in a trusted, non-writable parent directory is allowed only
// when its resolved target is itself a trusted regular executable; the final
// target is opened O_NOFOLLOW and its own parent chain validated. Config,
// state, history and helper-self paths remain strictly non-symlink.
func validateTrustedExecutable(path string, trustedUID int) error {
	if err := validateTrustedParentChain(path, trustedUID); err != nil {
		return err
	}
	st, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("stat trusted executable %s: %w", path, err)
	}
	if st.Mode()&os.ModeSymlink != 0 {
		uid, _, ok := fileOwnerGID(st)
		if !ok || uid != trustedUID {
			return fmt.Errorf("trusted executable symlink %s is owned by uid %d, want trusted uid %d", path, uid, trustedUID)
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return fmt.Errorf("resolve trusted executable symlink %s: %w", path, err)
		}
		if !filepath.IsAbs(resolved) || filepath.Clean(resolved) != resolved {
			return fmt.Errorf("trusted executable symlink %s resolves to unsafe path %q", path, resolved)
		}
		path = resolved
	}
	return validateTrustedRegularFile(path, trustedUID, trustedFileOptions{executable: true})
}

// validateHelperExecutableTrust validates the helper binary itself plus every
// fixed executable dependency against ownership/mode/parent substitution.
func validateHelperExecutableTrust(trustedUID int) (string, error) {
	exe, err := os.Readlink("/proc/self/exe")
	if err != nil {
		exe, err = os.Executable()
		if err != nil {
			return "", fmt.Errorf("resolve helper executable: %w", err)
		}
	}
	if strings.HasSuffix(exe, " (deleted)") {
		return "", fmt.Errorf("helper executable was deleted or replaced: %s", exe)
	}
	if err := validateTrustedRegularFile(exe, trustedUID, trustedFileOptions{executable: true}); err != nil {
		return "", fmt.Errorf("helper executable trust: %w", err)
	}
	for _, dep := range trustedExecutableDependencies() {
		if err := validateTrustedExecutable(dep, trustedUID); err != nil {
			return "", fmt.Errorf("helper executable dependency trust: %w", err)
		}
	}
	if err := validateTrustedRegularFile("/etc/passwd", trustedUID, trustedFileOptions{noExec: true}); err != nil {
		return "", fmt.Errorf("helper passwd database trust: %w", err)
	}
	return exe, nil
}

// validatePrivateStoreDir validates a trusted private store directory and
// parent chain. A missing directory is allowed only when its parent chain is
// already trusted; the helper creates it with 0700 on first write.
func validatePrivateStoreDir(dir string, trustedUID int) error {
	if err := validateTrustedParentChain(dir, trustedUID); err != nil {
		return err
	}
	if _, err := os.Lstat(dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat trusted directory %s: %w", dir, err)
	}
	return validateTrustedDir(dir, trustedUID, false, true)
}

func validateStoreEntries(dir string, trustedUID int, names ...string) error {
	for _, name := range names {
		path := filepath.Join(dir, name)
		if _, err := os.Lstat(path); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf("stat trusted store entry %s: %w", path, err)
		}
		if err := validateTrustedRegularFile(path, trustedUID, trustedFileOptions{private: true, noExec: true}); err != nil {
			return err
		}
	}
	return nil
}

// validateStateStoreTrust validates the volatile root-owned authorization
// state directory (state.json and its lock).
func validateStateStoreTrust(stateDir string, trustedUID int) error {
	if err := validatePrivateStoreDir(stateDir, trustedUID); err != nil {
		return err
	}
	return validateStoreEntries(stateDir, trustedUID, "state.json", "mode.json", ".lock")
}

// validateHistoryStoreTrust validates the separate durable root-owned
// redacted history directory (history.json and its lock).
func validateHistoryStoreTrust(historyDir string, trustedUID int) error {
	if err := validatePrivateStoreDir(historyDir, trustedUID); err != nil {
		return err
	}
	return validateStoreEntries(historyDir, trustedUID, "history.json", ".lock")
}
