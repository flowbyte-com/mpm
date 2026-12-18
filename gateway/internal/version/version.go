// Package version carries gateway build identity, stamped via ldflags.
package version

// Defaults when built without ldflags (dev builds). Release builds stamp
// these via -X github.com/flowbyte-com/mpm-gateway/internal/version.X=...
var (
	Version     = "0.1.0-dev"
	Commit      = "unknown"
	ShortCommit = "unknown"
	Dirty       = "unknown"
	BuildType   = "development"
	BuiltAt     = "unknown"
)

// BackendPinnedSHA256 is the pinned mpm-mcp backend digest this gateway
// release was built and verified against. It is stamped at build time from the
// exact backend binary built from the same MPM source revision (see
// scripts/build-gateway-binary.sh and internal/update GoBuilder); a direct
// gateway-module build without that stamp has an empty pin and fails closed.
var BackendPinnedSHA256 = ""

// BackendPinnedVersion is the human-readable identity reported by the
// same-release mpm-mcp backend at build time.
var BackendPinnedVersion = ""

// TunnelClientPinnedSHA256 is the independently accepted official OpenAI
// tunnel-client executable digest (Linux amd64, v0.0.23). Guided setup uses
// this compiled-in pin to approve a discovered client; it never approves an
// arbitrary discovered binary merely because it can be hashed.
const TunnelClientPinnedSHA256 = "6e70d8b256390aa4b7382a5a621eb48450e96606700c43e1afa438539c8dd906"

// TunnelClientPinnedVersion is the human-readable official client version.
const TunnelClientPinnedVersion = "0.0.23"
