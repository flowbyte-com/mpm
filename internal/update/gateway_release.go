package update

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type gatewayReleaseRecord struct {
	Path    string `json:"path"`
	SHA256  string `json:"sha256"`
	Version string `json:"version"`
	Commit  string `json:"commit"`
}

type gatewayReleaseManifest struct {
	Version      int                  `json:"version"`
	Gateway      gatewayReleaseRecord `json:"gateway"`
	Backend      gatewayReleaseRecord `json:"backend"`
	TunnelClient gatewayReleaseRecord `json:"tunnel_client"`
	Launcher     gatewayReleaseRecord `json:"launcher"`
}

func validLowerHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func gatewayReleaseManifestProblems(bundleDir string, scope BundleScope) []string {
	manifestPath := filepath.Join(bundleDir, filepath.FromSlash(gatewayReleaseManifestRelPath))
	fi, err := os.Lstat(manifestPath)
	if err != nil {
		if os.IsNotExist(err) {
			if scope == ScopeCandidate {
				return []string{"bundle is missing trusted/gateway-release.json (gateway release manifest)"}
			}
			return nil
		}
		return []string{fmt.Sprintf("bundle's trusted/gateway-release.json could not be inspected: %v", err)}
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return []string{"bundle's trusted/gateway-release.json is a symlink; refusing"}
	}
	if !fi.Mode().IsRegular() {
		return []string{"bundle's trusted/gateway-release.json is not a regular file"}
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return []string{fmt.Sprintf("bundle's trusted/gateway-release.json could not be read: %v", err)}
	}
	var doc gatewayReleaseManifest
	if err := json.Unmarshal(raw, &doc); err != nil {
		return []string{fmt.Sprintf("bundle's trusted/gateway-release.json is not readable JSON: %v", err)}
	}
	if doc.Version != 1 {
		return []string{"bundle's trusted/gateway-release.json must be version 1"}
	}
	var problems []string
	check := func(section string, rec gatewayReleaseRecord, wantPath string, extra ...string) {
		if rec.Path != wantPath {
			problems = append(problems, fmt.Sprintf("bundle's trusted/gateway-release.json section %q must name path %q", section, wantPath))
		}
		if !validLowerHexSHA256(rec.SHA256) {
			problems = append(problems, fmt.Sprintf("bundle's trusted/gateway-release.json section %q has an invalid sha256", section))
		}
		for _, field := range extra {
			var value string
			switch field {
			case "version":
				value = rec.Version
			case "commit":
				value = rec.Commit
			}
			if strings.TrimSpace(value) == "" {
				problems = append(problems, fmt.Sprintf("bundle's trusted/gateway-release.json section %q is missing %s", section, field))
			}
		}
		full := filepath.Join(bundleDir, filepath.FromSlash(wantPath))
		fi, err := os.Lstat(full)
		if err != nil {
			problems = append(problems, fmt.Sprintf("bundle's trusted/gateway-release.json names %s, which is missing: %v", wantPath, err))
			return
		}
		if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			problems = append(problems, fmt.Sprintf("bundle's trusted/gateway-release.json names %s, which is not a regular non-symlink file", wantPath))
			return
		}
		got, err := fileSHA256(full)
		if err != nil {
			problems = append(problems, fmt.Sprintf("bundle's trusted/gateway-release.json could not hash %s: %v", wantPath, err))
			return
		}
		if got != rec.SHA256 {
			problems = append(problems, fmt.Sprintf("bundle's trusted/gateway-release.json says %s has sha256 %s but it has %s", wantPath, rec.SHA256, got))
		}
	}
	check("gateway", doc.Gateway, "bin/mpm-gateway", "version", "commit")
	check("backend", doc.Backend, "bin/mpm-mcp", "version")
	check("tunnel_client", doc.TunnelClient, "trusted/tunnel-client-official", "version")
	check("launcher", doc.Launcher, "trusted/launch-sandbox.py")
	return problems
}
