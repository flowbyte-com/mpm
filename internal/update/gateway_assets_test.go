package update

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateBundleRequiresGatewayTrustedAssets(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "candidate")
	b := fakeBuilder{commit: "abababababababababababababababababababab"}
	if _, err := b.BuildFromCheckout(t.TempDir(), dir); err != nil {
		t.Fatal(err)
	}
	if rep := ValidateBundle(dir, ""); !rep.Valid {
		t.Fatalf("well-formed fixture rejected: %v", rep.ValidationError())
	}

	// Missing trusted supporting asset is refused.
	if err := os.Remove(filepath.Join(dir, "trusted", "tunnel-client-official")); err != nil {
		t.Fatal(err)
	}
	rep := ValidateBundle(dir, "")
	if rep.Valid {
		t.Fatal("bundle without trusted/tunnel-client-official accepted")
	}
	if !strings.Contains(rep.ValidationError().Error(), "trusted/tunnel-client-official") {
		t.Fatalf("missing trusted asset refusal = %v", rep.ValidationError())
	}

	// Restore it, then substitute a symlink.
	if err := writeTestGatewayTrusted(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "trusted", "launch-sandbox.py")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/bin/sh", filepath.Join(dir, "trusted", "launch-sandbox.py")); err != nil {
		t.Fatal(err)
	}
	rep = ValidateBundle(dir, "")
	if rep.Valid || !strings.Contains(rep.ValidationError().Error(), "symlink") {
		t.Fatalf("symlink trusted launcher = valid=%v err=%v", rep.Valid, rep.ValidationError())
	}
}

func TestValidateBundleRequiresMatchingGatewayReleaseManifest(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "candidate")
	b := fakeBuilder{commit: "adadadadadadadadadadadadadadadadadadadad"}
	if _, err := b.BuildFromCheckout(t.TempDir(), dir); err != nil {
		t.Fatal(err)
	}
	if rep := ValidateBundle(dir, ""); !rep.Valid {
		t.Fatalf("well-formed fixture rejected: %v", rep.ValidationError())
	}
	manifest := filepath.Join(dir, "trusted", "gateway-release.json")
	if err := os.Remove(manifest); err != nil {
		t.Fatal(err)
	}
	rep := ValidateBundle(dir, "")
	if rep.Valid || !strings.Contains(rep.ValidationError().Error(), "gateway-release.json") {
		t.Fatalf("candidate without gateway release manifest accepted: %v", rep.ValidationError())
	}
	if err := writeTestGatewayTrusted(dir); err != nil {
		t.Fatal(err)
	}
	// Tamper the backend bytes after the manifest was generated.
	backend := filepath.Join(dir, "bin", "mpm-mcp")
	raw, err := os.ReadFile(backend)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backend, append(raw, []byte("# substituted\n")...), 0755); err != nil {
		t.Fatal(err)
	}
	rep = ValidateBundle(dir, "")
	if rep.Valid || !strings.Contains(rep.ValidationError().Error(), "gateway-release-manifest") {
		t.Fatalf("mismatched gateway release manifest accepted: %v", rep.ValidationError())
	}
}

func TestValidateBundleRequiresGatewayBinaryInCandidate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "candidate")
	b := fakeBuilder{commit: "acacacacacacacacacacacacacacacacacacacac"}
	if _, err := b.BuildFromCheckout(t.TempDir(), dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "bin", "mpm-gateway")); err != nil {
		t.Fatal(err)
	}
	rep := ValidateBundle(dir, "")
	if rep.Valid || !strings.Contains(rep.ValidationError().Error(), "bin/mpm-gateway") {
		t.Fatalf("candidate without gateway accepted: %v", rep.ValidationError())
	}
}
