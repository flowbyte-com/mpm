package managed

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
)

// Gateway tunnel health is an evidence problem, not a boolean. The official
// tunnel client is the producer: it publishes a loopback health endpoint via
// a pointer file and serves a snapshot with `live`, `ready` and `snapshot_at`.
// The pointer file is written once at process start, so its mtime is NOT the
// observation time. Freshness is the producer snapshot timestamp, and the
// producer /health snapshot is the sole connectivity evidence: local gateway
// audit success cannot distinguish a loopback smoke from a remote round-trip.
const (
	HealthStateObservedConnected    = "observed_connected"
	HealthStateObservedDisconnected = "observed_disconnected"
	HealthStateStale                = "stale"
	HealthStateUnknown              = "unknown"
	HealthStateUnavailable          = "unavailable"

	healthSourceTunnel = "tunnel_health"

	// HealthSnapshotFreshness bounds how old a tunnel-client health snapshot
	// may be before it is stale rather than a current observation.
	HealthSnapshotFreshness = 30 * time.Second

	healthResponseLimit  = 8192
	healthClockSkew      = 5 * time.Second
	healthRequestTimeout = 3 * time.Second
)

var errHealthRedirectRefused = errors.New("health endpoint redirect refused")

// newHealthHTTPClient builds the bounded client used for loopback health
// reads. It refuses redirects and disables ambient HTTP proxying so the
// validated loopback endpoint cannot be redirected or proxied elsewhere.
func newHealthHTTPClient() *http.Client {
	var rt http.RoundTripper
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		tr := base.Clone()
		tr.Proxy = nil
		rt = tr
	}
	return &http.Client{
		Timeout:   healthRequestTimeout,
		Transport: rt,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errHealthRedirectRefused
		},
	}
}

// HealthObservation is the shared bounded tunnel connectivity model consumed
// by `mpm gateway status`, `mpm status` and the read-only dashboard. State is
// one of observed_connected, observed_disconnected, stale, unknown or
// unavailable. Connected() returns true/false only for an explicit current
// observation; stale/missing evidence yields nil.
type HealthObservation struct {
	State       string `json:"state"`
	Reason      string `json:"reason,omitempty"`
	Source      string `json:"source,omitempty"`
	ObservedAt  string `json:"observed_at,omitempty"`
	AgeSeconds  *int64 `json:"age_seconds,omitempty"`
	Remediation string `json:"remediation,omitempty"`
}

// Connected maps the explicit observation states to the legacy tri-state
// tunnel_connected field. Only fresh explicit evidence is true/false.
func (h HealthObservation) Connected() *bool {
	switch h.State {
	case HealthStateObservedConnected:
		v := true
		return &v
	case HealthStateObservedDisconnected:
		v := false
		return &v
	default:
		return nil
	}
}

// Summary is the bounded human/backward-compatible observation string.
func (h HealthObservation) Summary() string {
	switch h.State {
	case HealthStateObservedConnected:
		if h.Reason != "" {
			return "observed connected: " + h.Reason
		}
		return "observed connected"
	case HealthStateObservedDisconnected:
		if h.Reason != "" {
			return "observed disconnected: " + h.Reason
		}
		return "observed disconnected"
	case HealthStateStale:
		if h.Reason != "" {
			return "stale: " + h.Reason
		}
		return "stale health observation"
	case HealthStateUnavailable:
		if h.Reason != "" {
			return "unavailable: " + h.Reason
		}
		return "health observation unavailable"
	default:
		if h.Reason != "" {
			return "unknown: " + h.Reason
		}
		return "health observation unknown"
	}
}

// observeTunnelHealth evaluates the producer health snapshot. It performs no
// writes, never prints a health URL and never uses local gateway audit
// entries as connectivity evidence.
func observeTunnelHealth(cfg *config.Config, now time.Time, client *http.Client) HealthObservation {
	if cfg == nil || strings.TrimSpace(cfg.Tunnel.HealthURLFile) == "" {
		return healthUnavailable("no health endpoint configured")
	}
	raw, err := os.ReadFile(cfg.Tunnel.HealthURLFile)
	if err != nil {
		return healthUnavailable("no health observation")
	}
	// The URL file is a discovery pointer written when the producer starts.
	// Its mtime is not a health observation timestamp; only the producer's
	// snapshot_at is. Deliberately do not stat/mtime-check this file.
	u, err := url.Parse(strings.TrimSpace(string(raw)))
	if err != nil || u.Scheme != "http" || u.Host == "" || !isLoopback(u.Hostname()) {
		return healthUnavailable("invalid health endpoint")
	}
	u.RawQuery = ""
	u.Path = "/health"
	u.Fragment = ""
	if client == nil {
		client = newHealthHTTPClient()
	}
	req, err := http.NewRequest(http.MethodGet, u.String(), nil)
	if err != nil {
		return healthUnavailable("invalid health endpoint")
	}
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, errHealthRedirectRefused) {
			return healthUnknown("health endpoint redirect refused")
		}
		return healthUnknown("health endpoint unreachable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return healthUnknown(fmt.Sprintf("health endpoint refused (http %d)", resp.StatusCode))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, healthResponseLimit+1))
	if err != nil || len(body) > healthResponseLimit {
		return healthUnknown("health response unreadable")
	}
	var snap struct {
		Live       *bool  `json:"live"`
		Ready      *bool  `json:"ready"`
		SnapshotAt string `json:"snapshot_at"`
	}
	if json.Unmarshal(body, &snap) != nil {
		return healthUnknown("health response unreadable")
	}
	ts := strings.TrimSpace(snap.SnapshotAt)
	if ts == "" {
		return healthUnknown("health observation has no timestamp")
	}
	observedAt, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return healthUnknown("health observation timestamp invalid")
	}
	age := now.Sub(observedAt)
	if age < -healthClockSkew {
		return healthUnknown("health observation timestamp is in the future")
	}
	if age < 0 {
		age = 0
	}
	ageSeconds := int64(age / time.Second)
	if age > HealthSnapshotFreshness {
		return HealthObservation{
			State:      HealthStateStale,
			Reason:     fmt.Sprintf("health observation is %ds old (limit %ds)", ageSeconds, int(HealthSnapshotFreshness/time.Second)),
			Source:     healthSourceTunnel,
			ObservedAt: observedAt.UTC().Format(time.RFC3339),
			AgeSeconds: &ageSeconds,
			Remediation: "do not treat a stale observation as disconnected or restart solely on it; " +
				"verify the tunnel-client health endpoint is updating and inspect `mpm gateway doctor`",
		}
	}
	base := HealthObservation{
		Source:     healthSourceTunnel,
		ObservedAt: observedAt.UTC().Format(time.RFC3339),
		AgeSeconds: &ageSeconds,
	}
	if snap.Live == nil || snap.Ready == nil {
		base.State = HealthStateUnknown
		base.Reason = "health response missing live/ready state"
		base.Remediation = "do not infer disconnect from absent health evidence; inspect the tunnel-client health endpoint"
		return base
	}
	if !*snap.Live {
		base.State = HealthStateObservedDisconnected
		base.Reason = "health reports tunnel not live"
		base.Remediation = "inspect tunnel-client logs and `mpm gateway doctor`; restart only after confirming the tunnel is not live"
		return base
	}
	if !*snap.Ready {
		base.State = HealthStateObservedDisconnected
		base.Reason = "health reports tunnel not ready"
		base.Remediation = "inspect tunnel-client logs and `mpm gateway doctor`; restart only after confirming the tunnel is not ready"
		return base
	}
	base.State = HealthStateObservedConnected
	base.Reason = "fresh health endpoint snapshot"
	return base
}

func healthUnavailable(reason string) HealthObservation {
	return HealthObservation{
		State:       HealthStateUnavailable,
		Reason:      reason,
		Remediation: "do not infer disconnect from absent evidence; verify tunnel configuration and that tunnel-client publishes its health endpoint",
	}
}

func healthUnknown(reason string) HealthObservation {
	return HealthObservation{
		State:       HealthStateUnknown,
		Reason:      reason,
		Remediation: "do not infer disconnect from missing evidence; inspect tunnel-client health and run `mpm gateway doctor`",
	}
}
