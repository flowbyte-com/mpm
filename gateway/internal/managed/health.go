package managed

import (
	"bufio"
	"encoding/json"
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
// observation time. Freshness is the producer snapshot timestamp.
const (
	HealthStateObservedConnected    = "observed_connected"
	HealthStateObservedDisconnected = "observed_disconnected"
	HealthStateStale                = "stale"
	HealthStateUnknown              = "unknown"
	HealthStateUnavailable          = "unavailable"

	healthSourceTunnel = "tunnel_health"
	healthSourceAudit  = "gateway_audit"

	// HealthSnapshotFreshness bounds how old a tunnel-client health snapshot
	// may be before it is stale rather than a current observation.
	HealthSnapshotFreshness = 30 * time.Second
	// RoundTripEvidenceFreshness bounds how long a successful authorised
	// gateway request is meaningful evidence of remote connectivity. It is
	// fallback evidence only when the health producer is not decisive, and it
	// never overrides a fresh explicit observation.
	RoundTripEvidenceFreshness = 60 * time.Second

	healthResponseLimit  = 8192
	healthAuditLineLimit = 64 * 1024
	healthClockSkew      = 5 * time.Second
	healthRequestTimeout = 3 * time.Second
)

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

type auditEvidence struct {
	LastCategory interface{}
	LastSuccess  time.Time
	HasSuccess   bool
}

// readAuditEvidence scans the bounded metadata audit log once for the last
// category and the newest successful request timestamp. Only allowlisted
// metadata is read; bodies and credentials never appear in the audit log.
func readAuditEvidence(path string) auditEvidence {
	var ev auditEvidence
	if strings.TrimSpace(path) == "" {
		return ev
	}
	f, err := os.Open(path)
	if err != nil {
		return ev
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 4096), healthAuditLineLimit)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var e struct {
			TS    string `json:"ts"`
			OK    bool   `json:"ok"`
			Error string `json:"error"`
		}
		if json.Unmarshal([]byte(line), &e) != nil {
			continue
		}
		ev.LastCategory = nil
		if e.Error != "" {
			ev.LastCategory = e.Error
		}
		if !e.OK || e.Error != "" {
			continue
		}
		t, err := time.Parse(time.RFC3339Nano, e.TS)
		if err != nil {
			continue
		}
		if !ev.HasSuccess || t.After(ev.LastSuccess) {
			ev.LastSuccess = t
			ev.HasSuccess = true
		}
	}
	return ev
}

// observeHealth evaluates the producer health snapshot and falls back to a
// bounded recent successful gateway round-trip only when the producer is not
// decisive. It performs no writes and never prints a health URL.
func observeHealth(cfg *config.Config, ev auditEvidence) HealthObservation {
	return observeHealthWith(cfg, time.Now(), &http.Client{Timeout: healthRequestTimeout}, ev)
}

func observeHealthWith(cfg *config.Config, now time.Time, client *http.Client, ev auditEvidence) HealthObservation {
	obs := observeTunnelHealth(cfg, now, client)
	if obs.State == HealthStateObservedConnected || obs.State == HealthStateObservedDisconnected {
		return obs
	}
	if auditObs, ok := recentRoundTripEvidence(now, ev); ok {
		return auditObs
	}
	return obs
}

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
		client = &http.Client{Timeout: healthRequestTimeout}
	}
	req, err := http.NewRequest(http.MethodGet, u.String(), nil)
	if err != nil {
		return healthUnavailable("invalid health endpoint")
	}
	resp, err := client.Do(req)
	if err != nil {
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

func recentRoundTripEvidence(now time.Time, ev auditEvidence) (HealthObservation, bool) {
	if !ev.HasSuccess {
		return HealthObservation{}, false
	}
	age := now.Sub(ev.LastSuccess)
	if age > RoundTripEvidenceFreshness || age < -healthClockSkew {
		return HealthObservation{}, false
	}
	if age < 0 {
		age = 0
	}
	ageSeconds := int64(age / time.Second)
	return HealthObservation{
		State:      HealthStateObservedConnected,
		Reason:     "recent successful gateway request within freshness window",
		Source:     healthSourceAudit,
		ObservedAt: ev.LastSuccess.UTC().Format(time.RFC3339),
		AgeSeconds: &ageSeconds,
	}, true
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
