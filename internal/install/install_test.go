package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fixture struct {
	dir  string
	exe  string
	pins Pins
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "release with spaces")
	bin := filepath.Join(dir, binDirName)
	trusted := filepath.Join(dir, trustedDirName)
	for _, d := range []string{bin, trusted} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		filepath.Join(bin, "mpm-gateway"):        "gateway-bytes",
		filepath.Join(trusted, backendName):      "backend-bytes",
		filepath.Join(trusted, launcherName):     "launcher-bytes",
		filepath.Join(trusted, tunnelClientName): "client-bytes",
	}
	sums := map[string]string{}
	for p, content := range files {
		if err := os.WriteFile(p, []byte(content), 0700); err != nil {
			t.Fatal(err)
		}
		sum, err := Digest(p)
		if err != nil {
			t.Fatal(err)
		}
		sums[p] = sum
	}
	exe := filepath.Join(bin, "mpm-gateway")
	return fixture{
		dir: dir, exe: exe,
		pins: Pins{BackendSHA256: sums[filepath.Join(trusted, backendName)], TunnelClientSHA256: sums[filepath.Join(trusted, tunnelClientName)]},
	}
}

func TestDiscoverApprovesOnlyPinnedComponents(t *testing.T) {
	f := newFixture(t)
	l, err := Discover(f.exe, f.pins)
	if err != nil {
		t.Fatal(err)
	}
	if l.ReleaseDir != f.dir || l.BackendSHA256 != f.pins.BackendSHA256 || l.TunnelClientSHA256 != f.pins.TunnelClientSHA256 {
		t.Fatalf("unexpected verified layout: %+v", l)
	}
	if l.GatewaySHA256 == "" || l.Launcher == "" {
		t.Fatal("gateway/launcher identity missing")
	}
}

func TestDiscoverRefusesChangedOrUnpinnedComponents(t *testing.T) {
	f := newFixture(t)
	if _, err := Discover(f.exe, Pins{TunnelClientSHA256: f.pins.TunnelClientSHA256}); err == nil {
		t.Fatal("missing backend pin accepted")
	}
	if err := os.WriteFile(filepath.Join(f.dir, trustedDirName, backendName), []byte("substituted"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := Discover(f.exe, f.pins); err == nil || !strings.Contains(err.Error(), "identity changed") {
		t.Fatalf("changed backend not refused: %v", err)
	}
}

func TestDiscoverRefusesSymlinkSubstitution(t *testing.T) {
	f := newFixture(t)
	backend := filepath.Join(f.dir, trustedDirName, backendName)
	if err := os.Remove(backend); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/bin/true", backend); err != nil {
		t.Fatal(err)
	}
	if _, err := Discover(f.exe, f.pins); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("symlink substitution not refused: %v", err)
	}
}

func TestManifestAndAtomicWrite(t *testing.T) {
	f := newFixture(t)
	l, err := Discover(f.exe, f.pins)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "authoritative root")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	want, err := ManifestBytes(l, root)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"pilot_root", "gateway_sha256", "backend_sha256"} {
		if !strings.Contains(string(want), s) {
			t.Fatalf("manifest missing %s", s)
		}
	}
	p := filepath.Join(root, "manifest with spaces.json")
	if err := AtomicWrite(p, want); err != nil {
		t.Fatal(err)
	}
	if !ManifestMatches(p, want) {
		t.Fatal("manifest mismatch")
	}
	st, _ := os.Stat(p)
	if st.Mode().Perm() != 0600 {
		t.Fatalf("manifest mode = %o", st.Mode().Perm())
	}
	if err := AtomicWrite(p, []byte("replacement")); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(p)
	if string(got) != "replacement" {
		t.Fatal("atomic replace failed")
	}
}

func TestDefaultStateDirOutsideReleases(t *testing.T) {
	p, err := DefaultStateDir()
	if err != nil {
		t.Skipf("no user config dir: %v", err)
	}
	if strings.Contains(filepath.ToSlash(p), "/releases/") {
		t.Fatalf("default state dir inside releases: %s", p)
	}
}
