package managed

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func fakeHealthResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func writeHealthPointer(t *testing.T, dir, raw string, mtime time.Time) string {
	t.Helper()
	p := filepath.Join(dir, "health-url")
	if err := os.WriteFile(p, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if !mtime.IsZero() {
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

func healthTestConfig(t *testing.T, urlFile string) *config.Config {
	t.Helper()
	return &config.Config{
		Mode:   config.ModeAuthorisedLive,
		Tunnel: config.Tunnel{HealthURLFile: urlFile},
		Audit:  config.Audit{Path: filepath.Join(t.TempDir(), "audit.jsonl")},
		Managed: config.Managed{
			UnitName:   "mpm-gateway.service",
			RuntimeDir: filepath.Dir(urlFile),
		},
	}
}

func TestObserveTunnelHealthUsesSnapshotNotPointerMtime(t *testing.T) {
	now := time.Date(2026, 12, 31, 17, 40, 38, 0, time.UTC)
	dir := t.TempDir()
	// The producer writes this pointer once at process start. A 2h old mtime
	// must not make the current producer snapshot stale.
	oldPointer := now.Add(-2 * time.Hour)
	p := writeHealthPointer(t, dir, "http://127.0.0.1:36711/some/path?token=sk-secret\n", oldPointer)
	cfg := healthTestConfig(t, p)
	before, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	called := 0
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		called++
		if r.Method != http.MethodGet || r.URL.Path != "/health" || r.URL.RawQuery != "" {
			t.Fatalf("unexpected health request: %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
		if r.URL.Host != "127.0.0.1:36711" {
			t.Fatalf("unexpected health host: %s", r.URL.Host)
		}
		body := `{"schema_version":1,"live":true,"ready":true,"snapshot_at":"` +
			now.Add(-2*time.Second).Format(time.RFC3339Nano) + `"}`
		return fakeHealthResponse(http.StatusOK, body), nil
	})}

	obs := observeTunnelHealth(cfg, now, client)
	if called != 1 {
		t.Fatalf("health requests = %d, want 1", called)
	}
	if obs.State != HealthStateObservedConnected || obs.Connected() == nil || !*obs.Connected() {
		t.Fatalf("observation = %+v, want observed connected", obs)
	}
	if obs.Source != healthSourceTunnel || obs.AgeSeconds == nil || *obs.AgeSeconds != 2 {
		t.Fatalf("observation metadata = %+v", obs)
	}
	if obs.Reason != "fresh health endpoint snapshot" || obs.ObservedAt == "" {
		t.Fatalf("observation reason/time = %+v", obs)
	}
	if strings.Contains(obs.Summary(), "sk-secret") || strings.Contains(obs.Reason, "sk-secret") {
		t.Fatalf("health observation leaked URL/credential: %+v", obs)
	}
	after, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if !before.ModTime().Equal(after.ModTime()) || before.Size() != after.Size() {
		t.Fatal("health observation mutated the pointer file")
	}
}

func TestObserveTunnelHealthStateTable(t *testing.T) {
	now := time.Date(2026, 12, 31, 17, 40, 38, 0, time.UTC)
	fresh := now.Add(-3 * time.Second).Format(time.RFC3339Nano)
	stale := now.Add(-45 * time.Second).Format(time.RFC3339Nano)
	future := now.Add(60 * time.Second).Format(time.RFC3339Nano)
	okBody := func(live, ready bool, ts string) string {
		b, _ := json.Marshal(map[string]interface{}{
			"schema_version": 1, "live": live, "ready": ready, "snapshot_at": ts,
		})
		return string(b)
	}
	dir := t.TempDir()
	validPointer := writeHealthPointer(t, dir, "http://127.0.0.1:4000\n", now.Add(-time.Hour))
	cfg := healthTestConfig(t, validPointer)

	cases := []struct {
		name       string
		pointer    string
		cfg        *config.Config
		client     *http.Client
		wantState  string
		wantConn   *bool
		wantAge    *int64
		wantReason string
	}{
		{name: "fresh connected", client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return fakeHealthResponse(200, okBody(true, true, fresh)), nil
		})}, wantState: HealthStateObservedConnected, wantConn: boolPtr(true), wantAge: int64Ptr(3)},
		{name: "fresh not ready", client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return fakeHealthResponse(200, okBody(true, false, fresh)), nil
		})}, wantState: HealthStateObservedDisconnected, wantConn: boolPtr(false), wantAge: int64Ptr(3), wantReason: "not ready"},
		{name: "fresh not live", client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return fakeHealthResponse(200, okBody(false, true, fresh)), nil
		})}, wantState: HealthStateObservedDisconnected, wantConn: boolPtr(false), wantAge: int64Ptr(3), wantReason: "not live"},
		{name: "stale connected snapshot", client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return fakeHealthResponse(200, okBody(true, true, stale)), nil
		})}, wantState: HealthStateStale, wantAge: int64Ptr(45), wantReason: "45s old (limit 30s)"},
		{name: "stale negative snapshot stays stale", client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return fakeHealthResponse(200, okBody(true, false, stale)), nil
		})}, wantState: HealthStateStale, wantAge: int64Ptr(45), wantReason: "45s old"},
		{name: "missing snapshot timestamp", client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return fakeHealthResponse(200, `{"live":true,"ready":true}`), nil
		})}, wantState: HealthStateUnknown, wantReason: "no timestamp"},
		{name: "invalid snapshot timestamp", client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return fakeHealthResponse(200, okBody(true, true, "yesterday")), nil
		})}, wantState: HealthStateUnknown, wantReason: "timestamp invalid"},
		{name: "malformed response", client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return fakeHealthResponse(200, `not-json`), nil
		})}, wantState: HealthStateUnknown, wantReason: "unreadable"},
		{name: "missing live ready fields", client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return fakeHealthResponse(200, `{"snapshot_at":"`+fresh+`"}`), nil
		})}, wantState: HealthStateUnknown, wantAge: int64Ptr(3), wantReason: "missing live/ready"},
		{name: "future snapshot", client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return fakeHealthResponse(200, okBody(true, true, future)), nil
		})}, wantState: HealthStateUnknown, wantReason: "future"},
		{name: "non-200 response", client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return fakeHealthResponse(503, `{}`), nil
		})}, wantState: HealthStateUnknown, wantReason: "http 503"},
		{name: "unreachable endpoint", client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("dial tcp refused")
		})}, wantState: HealthStateUnknown, wantReason: "unreachable"},
		{name: "missing pointer file", cfg: healthTestConfig(t, filepath.Join(t.TempDir(), "missing")), wantState: HealthStateUnavailable, wantReason: "no health observation"},
		{name: "non loopback endpoint", pointer: "http://example.com:4000\n", wantState: HealthStateUnavailable, wantReason: "invalid health endpoint"},
		{name: "empty pointer file", pointer: "\n", wantState: HealthStateUnavailable, wantReason: "invalid health endpoint"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			testCfg := tc.cfg
			if testCfg == nil {
				if tc.pointer != "" {
					p := writeHealthPointer(t, t.TempDir(), tc.pointer, now.Add(-time.Hour))
					testCfg = healthTestConfig(t, p)
				} else {
					testCfg = cfg
				}
			}
			client := tc.client
			if client == nil {
				client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
					t.Fatal("health endpoint must not be called for this case")
					return nil, errors.New("unexpected request")
				})}
			}
			obs := observeTunnelHealth(testCfg, now, client)
			if obs.State != tc.wantState {
				t.Fatalf("state = %q, want %q (obs=%+v)", obs.State, tc.wantState, obs)
			}
			gotConn := obs.Connected()
			if (gotConn == nil) != (tc.wantConn == nil) || (gotConn != nil && *gotConn != *tc.wantConn) {
				t.Fatalf("connected = %v, want %v", ptrBoolString(gotConn), ptrBoolString(tc.wantConn))
			}
			if tc.wantAge != nil {
				if obs.AgeSeconds == nil || *obs.AgeSeconds != *tc.wantAge {
					t.Fatalf("age = %v, want %d", ptrIntString(obs.AgeSeconds), *tc.wantAge)
				}
			}
			if tc.wantReason != "" && !strings.Contains(obs.Reason, tc.wantReason) {
				t.Fatalf("reason = %q, want substring %q", obs.Reason, tc.wantReason)
			}
			if obs.State != HealthStateObservedConnected && obs.Remediation == "" {
				t.Fatalf("non-connected state missing remediation: %+v", obs)
			}
		})
	}
}

func TestObserveTunnelHealthIdleReconnectAndReboot(t *testing.T) {
	base := time.Date(2026, 12, 31, 17, 40, 38, 0, time.UTC)
	dir := t.TempDir()
	pointer := writeHealthPointer(t, dir, "http://127.0.0.1:5001\n", base.Add(-time.Hour))
	cfg := healthTestConfig(t, pointer)

	// Idle connected: each producer snapshot is current even across a long
	// process uptime; the pointer file remains old and untouchable.
	for _, after := range []time.Duration{0, 2 * time.Hour} {
		now := base.Add(after)
		client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			body := `{"live":true,"ready":true,"snapshot_at":"` + now.Add(-time.Second).Format(time.RFC3339Nano) + `"}`
			return fakeHealthResponse(200, body), nil
		})}
		obs := observeTunnelHealth(cfg, now, client)
		if obs.State != HealthStateObservedConnected || obs.Connected() == nil || !*obs.Connected() {
			t.Fatalf("idle connected after %s = %+v", after, obs)
		}
	}

	// Producer stopped updating (or blocked): stale, not disconnected.
	staleNow := base.Add(2 * time.Hour)
	staleClient := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		body := `{"live":true,"ready":true,"snapshot_at":"` + staleNow.Add(-2*time.Minute).Format(time.RFC3339Nano) + `"}`
		return fakeHealthResponse(200, body), nil
	})}
	if obs := observeTunnelHealth(cfg, staleNow, staleClient); obs.State != HealthStateStale || obs.Connected() != nil {
		t.Fatalf("stale producer observation = %+v", obs)
	}

	// Tunnel restart: endpoint unreachable mid-restart is unknown, never a
	// definite disconnect.
	downClient := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("dial tcp: connection refused")
	})}
	if obs := observeTunnelHealth(cfg, staleNow.Add(time.Second), downClient); obs.State != HealthStateUnknown || obs.Connected() != nil {
		t.Fatalf("mid-restart observation = %+v", obs)
	}

	// Reboot/restart rewrites the pointer to a new endpoint; fresh producer
	// snapshot makes it observed connected again.
	if err := os.WriteFile(pointer, []byte("http://127.0.0.1:5002\n"), 0600); err != nil {
		t.Fatal(err)
	}
	reconnected := base.Add(3 * time.Hour)
	reconnectClient := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "127.0.0.1:5002" {
			t.Fatalf("reconnect used old endpoint %s", r.URL.Host)
		}
		body := `{"live":true,"ready":true,"snapshot_at":"` + reconnected.Add(-time.Second).Format(time.RFC3339Nano) + `"}`
		return fakeHealthResponse(200, body), nil
	})}
	if obs := observeTunnelHealth(cfg, reconnected, reconnectClient); obs.State != HealthStateObservedConnected || obs.Connected() == nil || !*obs.Connected() {
		t.Fatalf("reconnected observation = %+v", obs)
	}
}

func localSmokeAuditLine(ts time.Time) string {
	return `{"ts":"` + ts.Format(time.RFC3339Nano) + `","req":"smoke-1","transport":"stdio","operation":"tools/call","backend_tool":"mpm_search_memories","ok":true,"ms":4,"in_bytes":32,"out_bytes":128}` + "\n"
}

func TestLocalSmokeAuditNeverMakesUnknownHealthy(t *testing.T) {
	now := time.Date(2026, 12, 31, 17, 40, 38, 0, time.UTC)
	dir := t.TempDir()
	audit := filepath.Join(dir, "audit.jsonl")
	if err := os.WriteFile(audit, []byte(localSmokeAuditLine(now.Add(-2*time.Second))), 0600); err != nil {
		t.Fatal(err)
	}
	active := func(*config.Config, ...string) (string, error) { return "active", nil }
	pid := func(*config.Config) int { return 123 }
	noCall := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("missing pointer must not issue an HTTP request")
		return nil, errors.New("unexpected")
	})}
	run := func(t *testing.T, cfg *config.Config, client *http.Client) map[string]interface{} {
		t.Helper()
		cfg.Audit.Path = audit
		st, err := statusWithDeps(cfg, statusDeps{now: func() time.Time { return now }, client: client, service: active, pid: pid})
		if err != nil {
			t.Fatal(err)
		}
		return st
	}

	t.Run("missing producer stays unavailable", func(t *testing.T) {
		cfg := healthTestConfig(t, filepath.Join(dir, "missing-health-url"))
		st := run(t, cfg, noCall)
		if st["health_state"] != HealthStateUnavailable || st["tunnel_connected"] != nil {
			t.Fatalf("local smoke audit made missing health decisive: %+v", st)
		}
	})

	t.Run("stale producer stays stale", func(t *testing.T) {
		pointer := writeHealthPointer(t, dir, "http://127.0.0.1:4101\n", now.Add(-time.Hour))
		cfg := healthTestConfig(t, pointer)
		staleClient := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			body := `{"live":true,"ready":true,"snapshot_at":"` + now.Add(-45*time.Second).Format(time.RFC3339Nano) + `"}`
			return fakeHealthResponse(200, body), nil
		})}
		st := run(t, cfg, staleClient)
		if st["health_state"] != HealthStateStale || st["tunnel_connected"] != nil {
			t.Fatalf("local smoke audit made stale health decisive: %+v", st)
		}
		if st["health_observation_source"] != healthSourceTunnel {
			t.Fatalf("stale health source = %v, want %s", st["health_observation_source"], healthSourceTunnel)
		}
	})

	t.Run("unreachable producer stays unknown", func(t *testing.T) {
		pointer := writeHealthPointer(t, dir, "http://127.0.0.1:4102\n", now.Add(-time.Hour))
		cfg := healthTestConfig(t, pointer)
		downClient := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("dial tcp refused")
		})}
		st := run(t, cfg, downClient)
		if st["health_state"] != HealthStateUnknown || st["tunnel_connected"] != nil {
			t.Fatalf("local smoke audit made unreachable health decisive: %+v", st)
		}
	})

	t.Run("fresh observed disconnect remains distinct", func(t *testing.T) {
		pointer := writeHealthPointer(t, dir, "http://127.0.0.1:4103\n", now.Add(-time.Hour))
		cfg := healthTestConfig(t, pointer)
		disconnectedClient := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			body := `{"live":true,"ready":false,"snapshot_at":"` + now.Add(-2*time.Second).Format(time.RFC3339Nano) + `"}`
			return fakeHealthResponse(200, body), nil
		})}
		st := run(t, cfg, disconnectedClient)
		if st["health_state"] != HealthStateObservedDisconnected {
			t.Fatalf("health_state = %v, want observed_disconnected", st["health_state"])
		}
		if v, ok := st["tunnel_connected"].(bool); !ok || v {
			t.Fatalf("local smoke audit hid explicit disconnect: %+v", st)
		}
	})
}

func TestHealthClientRefusesRedirectsAndProxy(t *testing.T) {
	now := time.Date(2026, 12, 31, 17, 40, 38, 0, time.UTC)
	dir := t.TempDir()

	client := newHealthHTTPClient()
	if client.CheckRedirect == nil {
		t.Fatal("health client must refuse redirects")
	}
	tr, ok := client.Transport.(*http.Transport)
	if !ok || tr.Proxy != nil {
		t.Fatalf("health client transport must disable ambient proxy: %#v", client.Transport)
	}

	var targetHits int
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHits++
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"live":true,"ready":true,"snapshot_at":"`+now.Format(time.RFC3339Nano)+`"}`)
	}))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/health", http.StatusFound)
	}))
	defer redirect.Close()
	pointer := writeHealthPointer(t, dir, redirect.URL+"\n", now.Add(-time.Hour))
	cfg := healthTestConfig(t, pointer)
	obs := observeTunnelHealth(cfg, now, nil)
	if targetHits != 0 {
		t.Fatalf("health client followed redirect to target (%d hits)", targetHits)
	}
	if obs.State != HealthStateUnknown || !strings.Contains(obs.Reason, "redirect refused") {
		t.Fatalf("redirect observation = %+v, want unknown redirect refused", obs)
	}

	// A loopback health endpoint redirecting to a nonloopback destination is
	// refused by the production status client as well.
	nonLoopbackRedirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://198.51.100.10:8080/health", http.StatusFound)
	}))
	defer nonLoopbackRedirect.Close()
	nonLoopbackPointer := writeHealthPointer(t, dir, nonLoopbackRedirect.URL+"\n", now.Add(-time.Hour))
	nonLoopbackCfg := healthTestConfig(t, nonLoopbackPointer)
	active := func(*config.Config, ...string) (string, error) { return "active", nil }
	st, err := statusWithDeps(nonLoopbackCfg, statusDeps{
		now:     func() time.Time { return now },
		service: active,
		pid:     func(*config.Config) int { return 1 },
	})
	if err != nil {
		t.Fatal(err)
	}
	if st["health_state"] != HealthStateUnknown || st["tunnel_connected"] != nil {
		t.Fatalf("redirect to nonloopback status = %+v", st)
	}
	if reason, _ := st["health_observation_reason"].(string); !strings.Contains(reason, "redirect refused") {
		t.Fatalf("redirect reason = %q", reason)
	}
	if targetHits != 0 {
		t.Fatalf("health client followed redirect (%d hits)", targetHits)
	}
}

func TestReadLastAuditCategoryUsesBoundedTail(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.jsonl")
	if err := os.WriteFile(path, []byte(`{"error":"validation_failed"}`+"\n"+`{"ok":true}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := readLastAuditCategory(path); got != nil {
		t.Fatalf("last category after success = %v, want nil", got)
	}
	if err := os.WriteFile(path, []byte(`{"ok":true}`+"\n"+`{"error":"refused"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := readLastAuditCategory(path); got != "refused" {
		t.Fatalf("last category = %v, want refused", got)
	}
	if got := readLastAuditCategory(filepath.Join(dir, "missing")); got != nil {
		t.Fatalf("missing audit category = %v, want nil", got)
	}

	// An old error beyond the bounded tail is not scanned; a huge partial tail
	// line yields no category instead of reading the whole file.
	big := `{"error":"ancient"}` + "\n" + strings.Repeat("x", auditCategoryTailBytes+1024)
	if err := os.WriteFile(path, []byte(big), 0600); err != nil {
		t.Fatal(err)
	}
	if got := readLastAuditCategory(path); got != nil {
		t.Fatalf("unbounded tail scan returned %v, want nil", got)
	}
	// A complete recent line inside the tail is still read.
	tailFile := `{"error":"ancient"}` + "\n" + strings.Repeat(`{"pad":1}`+"\n", 6000) + `{"error":"refused"}` + "\n"
	if err := os.WriteFile(path, []byte(tailFile), 0600); err != nil {
		t.Fatal(err)
	}
	if got := readLastAuditCategory(path); got != "refused" {
		t.Fatalf("tail last category = %v, want refused", got)
	}
}

func TestStatusWithDepsReportsDistinctHealthAndNeverMutates(t *testing.T) {
	now := time.Date(2026, 12, 31, 17, 40, 38, 0, time.UTC)
	dir := t.TempDir()
	pointer := writeHealthPointer(t, dir, "http://127.0.0.1:4010\n", now.Add(-2*time.Hour))
	cfg := healthTestConfig(t, pointer)
	audit := filepath.Join(dir, "audit.jsonl")
	if err := os.WriteFile(audit, []byte(localSmokeAuditLine(now.Add(-10*time.Second))), 0600); err != nil {
		t.Fatal(err)
	}
	cfg.Audit.Path = audit

	beforePointer, _ := os.ReadFile(pointer)
	beforePointerStat, _ := os.Stat(pointer)
	beforeAudit, _ := os.ReadFile(audit)

	active := func(*config.Config, ...string) (string, error) { return "active", nil }
	pid := func(*config.Config) int { return 123 }
	freshBody := `{"live":true,"ready":true,"snapshot_at":"` + now.Add(-2*time.Second).Format(time.RFC3339Nano) + `"}`
	freshClient := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return fakeHealthResponse(200, freshBody), nil
	})}

	st, err := statusWithDeps(cfg, statusDeps{now: func() time.Time { return now }, client: freshClient, service: active, pid: pid})
	if err != nil {
		t.Fatal(err)
	}
	if st["health_state"] != HealthStateObservedConnected {
		t.Fatalf("health_state = %v", st["health_state"])
	}
	if v, ok := st["tunnel_connected"].(bool); !ok || !v {
		t.Fatalf("tunnel_connected = %v, want true", st["tunnel_connected"])
	}
	if st["health_observation_age_seconds"] != int64(2) {
		t.Fatalf("age = %v, want 2", st["health_observation_age_seconds"])
	}
	if st["health_observation_reason"] != "fresh health endpoint snapshot" {
		t.Fatalf("reason = %v", st["health_observation_reason"])
	}
	if st["health_observation_source"] != healthSourceTunnel {
		t.Fatalf("source = %v", st["health_observation_source"])
	}
	if st["health_observed_at"] == "" || st["health_remediation"] != "" {
		t.Fatalf("observed_at/remediation = %v / %v", st["health_observed_at"], st["health_remediation"])
	}
	if _, ok := st["health_observation_age_seconds"]; !ok {
		t.Fatal("health_observation_age_seconds key missing")
	}

	// Stale producer observation is NOT a definite disconnect, even with a
	// recent local smoke audit success entry.
	staleBody := `{"live":true,"ready":true,"snapshot_at":"` + now.Add(-45*time.Second).Format(time.RFC3339Nano) + `"}`
	staleClient := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return fakeHealthResponse(200, staleBody), nil
	})}
	st, err = statusWithDeps(cfg, statusDeps{now: func() time.Time { return now }, client: staleClient, service: active, pid: pid})
	if err != nil {
		t.Fatal(err)
	}
	if st["health_state"] != HealthStateStale {
		t.Fatalf("health_state = %v, want stale", st["health_state"])
	}
	if st["tunnel_connected"] != nil {
		t.Fatalf("stale tunnel_connected = %v, want nil", st["tunnel_connected"])
	}
	if st["health_observation_source"] != healthSourceTunnel {
		t.Fatalf("stale source = %v, want %s", st["health_observation_source"], healthSourceTunnel)
	}
	if st["health_observation_age_seconds"] != int64(45) {
		t.Fatalf("stale age = %v, want 45", st["health_observation_age_seconds"])
	}
	if !strings.Contains(st["health_observation_reason"].(string), "45s old") {
		t.Fatalf("stale reason = %v", st["health_observation_reason"])
	}
	if st["health_remediation"] == "" {
		t.Fatal("stale status missing remediation")
	}

	// Status only reads the audit log; it never appends or rewrites it.
	if cur, _ := os.ReadFile(audit); string(cur) != string(beforeAudit) {
		t.Fatal("status mutated the audit log")
	}

	// Fresh observed disconnect is false, distinct from stale/missing.
	disconnectedClient := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		body := `{"live":true,"ready":false,"snapshot_at":"` + now.Add(-2*time.Second).Format(time.RFC3339Nano) + `"}`
		return fakeHealthResponse(200, body), nil
	})}
	st, err = statusWithDeps(cfg, statusDeps{now: func() time.Time { return now }, client: disconnectedClient, service: active, pid: pid})
	if err != nil {
		t.Fatal(err)
	}
	if st["health_state"] != HealthStateObservedDisconnected {
		t.Fatalf("health_state = %v, want observed_disconnected", st["health_state"])
	}
	if v, ok := st["tunnel_connected"].(bool); !ok || v {
		t.Fatalf("observed disconnected tunnel_connected = %v, want false", st["tunnel_connected"])
	}

	// Inactive service: unavailable, never inferred disconnect, no health call.
	noCall := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("inactive service must not probe health endpoint")
		return nil, errors.New("unexpected")
	})}
	inactive := func(*config.Config, ...string) (string, error) { return "inactive", errors.New("exit status 3") }
	st, err = statusWithDeps(cfg, statusDeps{now: func() time.Time { return now }, client: noCall, service: inactive, pid: func(*config.Config) int { return 0 }})
	if err != nil {
		t.Fatal(err)
	}
	if st["health_state"] != HealthStateUnavailable || st["tunnel_connected"] != nil {
		t.Fatalf("inactive status = %+v", st)
	}
	if !strings.Contains(st["health_observation_reason"].(string), "not active") {
		t.Fatalf("inactive reason = %v", st["health_observation_reason"])
	}

	// Service state unavailable remains unavailable.
	noState := func(*config.Config, ...string) (string, error) { return "", errors.New("systemd unavailable") }
	st, err = statusWithDeps(cfg, statusDeps{now: func() time.Time { return now }, client: noCall, service: noState, pid: func(*config.Config) int { return 0 }})
	if err != nil {
		t.Fatal(err)
	}
	if st["health_state"] != HealthStateUnavailable || st["tunnel_connected"] != nil ||
		!strings.Contains(st["health_observation_reason"].(string), "service state unavailable") {
		t.Fatalf("no service state status = %+v", st)
	}

	afterPointer, _ := os.ReadFile(pointer)
	afterPointerStat, _ := os.Stat(pointer)
	if string(beforePointer) != string(afterPointer) || !beforePointerStat.ModTime().Equal(afterPointerStat.ModTime()) {
		t.Fatal("status mutated the health pointer file")
	}
	if _, err := json.Marshal(st); err != nil {
		t.Fatalf("status JSON marshal: %v", err)
	}
}

func boolPtr(v bool) *bool    { return &v }
func int64Ptr(v int64) *int64 { return &v }
func ptrBoolString(v *bool) string {
	if v == nil {
		return "nil"
	}
	if *v {
		return "true"
	}
	return "false"
}
func ptrIntString(v *int64) string {
	if v == nil {
		return "nil"
	}
	b, _ := json.Marshal(*v)
	return string(b)
}
