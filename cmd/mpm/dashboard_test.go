package main

import (
	"bufio"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/flowbyte-com/mpm/internal/dashboard"
	"github.com/flowbyte-com/mpm/internal/testenv"
)

func seedDashboardQueuedRequest(t *testing.T, db *sql.DB, project, target, model, variant string, createdAt int64) string {
	t.Helper()
	n := monitorSeedSeq.Add(1)
	reqID := fmt.Sprintf("req-%016x", n)
	msgID := fmt.Sprintf("msg-%016x", n+0x700000)
	if _, err := db.Exec(
		`INSERT INTO activation_requests
		 (id, project_id, requester, target, message_id, reason, idempotency_key,
		  state, epoch, created_at, requested_model, requested_variant, selected_model, selected_variant)
		 VALUES (?, ?, 'omega', ?, ?, 'dashboard fixture', ?, 'queued', 1, ?, ?, ?, ?, ?)`,
		reqID, project, target, msgID, fmt.Sprintf("dash-queued-key-%d", n), createdAt, model, variant, model, variant); err != nil {
		t.Fatalf("seed queued request: %v", err)
	}
	return reqID
}

func seedDashboardAssignment(t *testing.T, db *sql.DB, project, recipient, title string, createdAt int64) string {
	t.Helper()
	n := monitorSeedSeq.Add(1)
	id := fmt.Sprintf("at-%016x", n)
	if _, err := db.Exec(
		`INSERT INTO agent_tasks
		 (id, project_id, root_id, parent_id, depth, title, objective, recipient, role, state,
		  idempotency_key, claim_epoch, max_depth, max_tasks, max_concurrency, max_resource_units,
		  resource_units, permitted_operations, eligible_recipients, payload, created_at, updated_at)
		 VALUES (?, ?, ?, NULL, 0, ?, 'dashboard assignment', ?, 'implementer', 'enqueued',
		         ?, 0, 1, 2, 1, 1, 0, '["read"]', ?, '{}', ?, ?)`,
		id, project, id, title, recipient, fmt.Sprintf("dash-assignment-key-%d", n),
		`["`+recipient+`"]`, createdAt, createdAt); err != nil {
		t.Fatalf("seed assignment: %v", err)
	}
	return id
}

func seedDashboardConfig(t *testing.T, db *sql.DB, key, raw string) {
	t.Helper()
	if _, err := db.Exec(
		`INSERT OR REPLACE INTO system_config (key, raw_json, content_hash) VALUES (?, ?, '')`,
		key, raw); err != nil {
		t.Fatalf("seed system_config %s: %v", key, err)
	}
}

func writeDashboardSchedulerState(t *testing.T, ws string, now int64) {
	t.Helper()
	dir := filepath.Join(ws, "run")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir run: %v", err)
	}
	body := fmt.Sprintf(`{"last_tick_unix":%d,"process_started_unix":%d,"tick_count":9,"pid":123,"last_status":"ok","last_error":""}`,
		now-2, now-120)
	if err := os.WriteFile(filepath.Join(dir, "scheduler.state"), []byte(body), 0o600); err != nil {
		t.Fatalf("write scheduler.state: %v", err)
	}
}

func TestDashboardOnceJSONHumanHelpReadOnly(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := orientWorkspace(t, monitorTestProject)
	db := monitorOpenDB(t, ws)
	now := time.Now().Unix()
	monitorSeedAttempt(t, db, monitorTestProject, "alpha", "running", "running",
		"ses_dash_alpha", "provider/model-a", "max", now-90)
	monitorSeedAttempt(t, db, monitorTestProject, "charlie", "succeeded", "succeeded",
		"ses_dash_charlie", "provider/model-b", "default", now-300)
	monitorSeedAttempt(t, db, monitorTestProject, "delta", "failed", "failed",
		"ses_dash_delta", "provider/model-c", "default", now-600)
	seedDashboardQueuedRequest(t, db, monitorTestProject, "bravo", "provider/model-q", "default", now-30)
	seedDashboardAssignment(t, db, monitorTestProject, "alpha", "dashboard assignment sk-dash-secret-1234567890", now-20)
	secret := "sk-dash-secret-1234567890"
	fromOmega := monitorSeedReport(t, db, monitorTestProject, "omega", "alpha",
		"commission "+secret, "body must never appear "+secret, now-15)
	toOmega := monitorSeedReport(t, db, monitorTestProject, "alpha", "omega",
		"report "+secret, "report body must never appear", now-10)
	ackedID := monitorSeedReport(t, db, monitorTestProject, "omega", "alpha",
		"acked "+secret, "acked body never appears", now-5)
	if _, err := db.Exec(`UPDATE pigeonhole_messages SET read_at=?, read_by='alpha', acknowledged_at=?, acknowledged_by='alpha' WHERE id=?`,
		now-4, now-3, ackedID); err != nil {
		t.Fatalf("ack fixture message: %v", err)
	}
	if _, err := db.Exec(`UPDATE pigeonhole_messages SET read_at=?, read_by='omega' WHERE id=?`, now-2, toOmega); err != nil {
		t.Fatalf("mark fixture read: %v", err)
	}
	writeDashboardSchedulerState(t, ws, now)
	seedDashboardConfig(t, db, "activation.enabled", "1")
	seedDashboardConfig(t, db, "activation.max_inflight", "2")
	seedDashboardConfig(t, db, "activation.max_queue", "5")
	seedDashboardConfig(t, db, "activation.max_total_launches", "10")
	seedDashboardConfig(t, db, "activation.budget_base_requests", "0")
	seedDashboardConfig(t, db, "activation.budget_base_launches", "0")
	seedDashboardConfig(t, db, "activation.armed_at", "1700000000")

	beforeDigest := monitorDBDigest(t, ws)
	var beforeRead, beforeAck int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pigeonhole_messages WHERE read_at IS NOT NULL`).Scan(&beforeRead); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM pigeonhole_messages WHERE acknowledged_at IS NOT NULL`).Scan(&beforeAck); err != nil {
		t.Fatal(err)
	}

	env := monitorOrientEnv(t, ws, "/usr/bin:/bin:/usr/local/go/bin")
	out, errOut, code := orientRun(t, ws, env, "dashboard", "--once", "--json")
	if code != 0 {
		t.Fatalf("dashboard --once --json: rc=%d out=%s err=%s", code, out, errOut)
	}
	doc := orientJSON(t, out)
	if doc["success"] != true || doc["command"] != "dashboard" || doc["read_only"] != true {
		t.Fatalf("envelope = %+v", doc)
	}
	gw := doc["gateway"].(map[string]interface{})
	if gw["status"] != "unavailable" || gw["service"] != "unavailable" {
		t.Fatalf("gateway section = %+v", gw)
	}
	sched := doc["scheduler"].(map[string]interface{})
	if sched["status"] != "healthy" {
		t.Fatalf("scheduler section = %+v", sched)
	}
	monitor := doc["activation_monitor"].(map[string]interface{})
	if monitor["status"] != "healthy" {
		t.Fatalf("activation monitor section = %+v", monitor)
	}
	running := doc["running_agents"].(map[string]interface{})
	if running["status"] != "healthy" || running["count"] != float64(1) {
		t.Fatalf("running_agents = %+v", running)
	}
	runItem := running["items"].([]interface{})[0].(map[string]interface{})
	if runItem["agent"] != "alpha" || runItem["model"] != "provider/model-a" || runItem["state"] != "running" {
		t.Fatalf("running agent = %+v", runItem)
	}
	if runItem["elapsed"] != "1m30s" && !strings.HasPrefix(runItem["elapsed"].(string), "1m3") {
		t.Fatalf("running elapsed = %v", runItem["elapsed"])
	}
	assignments := doc["current_assignments"].(map[string]interface{})
	if assignments["status"] != "healthy" || assignments["count"] != float64(1) {
		t.Fatalf("current_assignments = %+v", assignments)
	}
	queued := doc["queued_activations"].(map[string]interface{})
	if queued["status"] != "healthy" || queued["count"] != float64(1) {
		t.Fatalf("queued_activations = %+v", queued)
	}
	budget := doc["activation_budget"].(map[string]interface{})
	if budget["status"] != "healthy" || budget["max_inflight"] != float64(2) ||
		budget["active_sessions"] != float64(1) || budget["concurrency_utilization_percent"] != float64(50) {
		t.Fatalf("activation_budget = %+v", budget)
	}
	recent := doc["recent_sessions"].(map[string]interface{})
	if recent["status"] != "healthy" || recent["count"] != float64(2) {
		t.Fatalf("recent_sessions = %+v", recent)
	}
	failureReasonsFound := false
	for _, raw := range recent["items"].([]interface{}) {
		item := raw.(map[string]interface{})
		if item["state"] == "failed" {
			if !strings.Contains(item["failure_reason"].(string), "terminal_class=generic_failure") {
				t.Fatalf("failed session failure_reason = %v", item["failure_reason"])
			}
			failureReasonsFound = true
		}
	}
	if !failureReasonsFound {
		t.Fatalf("failed recent session missing: %+v", recent)
	}
	omega := doc["omega_correspondence"].(map[string]interface{})
	if omega["status"] != "healthy" || omega["outstanding"] != float64(2) {
		t.Fatalf("omega_correspondence = %+v", omega)
	}
	omegaItems := omega["items"].([]interface{})
	seen := map[string]map[string]interface{}{}
	for _, raw := range omegaItems {
		item := raw.(map[string]interface{})
		seen[item["id"].(string)] = item
	}
	if _, ok := seen[ackedID]; ok {
		t.Fatalf("acknowledged message appeared outstanding: %+v", omega)
	}
	if item := seen[fromOmega]; item == nil || item["direction"] != "from_omega" || item["read"] != false {
		t.Fatalf("from-omega item = %+v", item)
	}
	if item := seen[toOmega]; item == nil || item["direction"] != "to_omega" || item["read"] != true {
		t.Fatalf("to-omega item = %+v", item)
	}

	human, humanErr, code := orientRun(t, ws, env, "dashboard", "--once")
	if code != 0 {
		t.Fatalf("dashboard --once: rc=%d out=%s err=%s", code, human, humanErr)
	}
	for _, want := range []string{
		"MPM dashboard — read-only",
		"Gateway: unavailable",
		"Scheduler: healthy",
		"Activation monitor: healthy",
		"Running agents: 1",
		"  agent=alpha",
		"Current assignments: 1",
		"Queued activations: 1",
		"Activation budget: healthy",
		"Recent sessions: 2",
		"failure_reasons=",
		"Omega correspondence (outstanding, metadata only): 2",
	} {
		if !strings.Contains(human, want) {
			t.Errorf("dashboard --once missing %q:\n%s", want, human)
		}
	}
	for _, leaked := range []string{secret, "body must never appear", "report body must never appear"} {
		if strings.Contains(out, leaked) || strings.Contains(human, leaked) {
			t.Fatalf("dashboard output leaked sensitive data %q", leaked)
		}
	}
	if strings.Contains(out, "\x1b[") || strings.Contains(human, "\x1b[") {
		t.Fatalf("dashboard output contains ANSI escape")
	}
	humanLines := strings.Split(strings.TrimRight(human, "\n"), "\n")
	if len(humanLines) > 80 || len(human) > 12000 {
		t.Fatalf("dashboard --once not bounded: %d lines, %d bytes", len(humanLines), len(human))
	}

	// Non-TTY without --once emits one bounded frame and exits.
	oneFrame, oneErr, code := orientRun(t, ws, env, "dashboard")
	if code != 0 || !strings.Contains(oneFrame, "Running agents: 1") {
		t.Fatalf("dashboard non-tty default: rc=%d out=%s err=%s", code, oneFrame, oneErr)
	}

	helpOut, helpErr, code := orientRun(t, ws, env, "dashboard", "--help")
	if code != 0 {
		t.Fatalf("dashboard --help: rc=%d err=%s", code, helpErr)
	}
	for _, want := range []string{"--once", "--json", "read-only", "gateway", "scheduler"} {
		if !strings.Contains(strings.ToLower(helpOut), strings.ToLower(want)) {
			t.Errorf("dashboard help missing %q:\n%s", want, helpOut)
		}
	}

	badOut, badErr, code := orientRun(t, ws, env, "dashboard", "--bogus")
	if code == 0 {
		t.Fatalf("dashboard --bogus accepted: out=%s err=%s", badOut, badErr)
	}

	afterDigest := monitorDBDigest(t, ws)
	if beforeDigest != afterDigest {
		t.Fatal("dashboard mutated database state")
	}
	var afterRead, afterAck int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pigeonhole_messages WHERE read_at IS NOT NULL`).Scan(&afterRead); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM pigeonhole_messages WHERE acknowledged_at IS NOT NULL`).Scan(&afterAck); err != nil {
		t.Fatal(err)
	}
	if beforeRead != afterRead || beforeAck != afterAck {
		t.Fatalf("dashboard consumed or acknowledged correspondence: read %d->%d ack %d->%d", beforeRead, afterRead, beforeAck, afterAck)
	}
}

func TestDashboardDegradesWhenDatabaseUnavailable(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := t.TempDir()
	env := monitorOrientEnv(t, ws, "/usr/bin:/bin:/usr/local/go/bin")
	out, errOut, code := orientRun(t, ws, env, "dashboard", "--once", "--json")
	if code != 0 {
		t.Fatalf("dashboard --once --json without db: rc=%d out=%s err=%s", code, out, errOut)
	}
	doc := orientJSON(t, out)
	if doc["success"] != true || doc["command"] != "dashboard" {
		t.Fatalf("envelope = %+v", doc)
	}
	if doc["scheduler"].(map[string]interface{})["status"] != "inactive" {
		t.Fatalf("missing scheduler state should be inactive: %+v", doc["scheduler"])
	}
	if doc["gateway"].(map[string]interface{})["status"] != "unavailable" {
		t.Fatalf("missing gateway should be unavailable: %+v", doc["gateway"])
	}
	if doc["activation_monitor"].(map[string]interface{})["status"] != "unavailable" {
		t.Fatalf("missing db should make monitor unavailable: %+v", doc["activation_monitor"])
	}
	for _, section := range []string{"running_agents", "current_assignments", "queued_activations", "activation_budget", "recent_sessions", "omega_correspondence"} {
		if doc[section].(map[string]interface{})["status"] != "unavailable" {
			t.Errorf("%s status = %v, want unavailable", section, doc[section].(map[string]interface{})["status"])
		}
	}
	if _, err := os.Stat(filepath.Join(ws, "src", "db", "mpm.db")); !os.IsNotExist(err) {
		t.Fatalf("dashboard created a database: err=%v", err)
	}
}

func TestMapGatewayStatusOutputStates(t *testing.T) {
	cases := []struct {
		name       string
		raw        string
		wantStatus dashboard.State
		wantSvc    string
		wantConn   string
		wantReady  string
	}{
		{"healthy", `{"unit_active":"active","mcp_ready":true,"tunnel_connected":true,"health_state":"observed_connected","health_observation":"observed connected: fresh health endpoint snapshot"}`, dashboard.StateHealthy, "active", "connected", "ready"},
		{"active not ready", `{"unit_active":"active","mcp_ready":false,"tunnel_connected":true,"health_state":"observed_connected","health_observation":"observed connected"}`, dashboard.StateUnhealthy, "active", "connected", "not_ready"},
		{"active observed disconnected", `{"unit_active":"active","mcp_ready":true,"tunnel_connected":false,"health_state":"observed_disconnected","health_observation":"observed disconnected: health reports tunnel not ready","health_observation_reason":"health reports tunnel not ready"}`, dashboard.StateUnhealthy, "active", "disconnected", "ready"},
		{"active stale is degraded not disconnect", `{"unit_active":"active","mcp_ready":true,"tunnel_connected":null,"health_state":"stale","health_observation":"stale: health observation is 1223s old (limit 30s)","health_observation_age_seconds":1223,"health_observation_reason":"health observation is 1223s old (limit 30s)","health_observation_source":"tunnel_health","health_observed_at":"2026-12-31T17:23:44Z","health_remediation":"do not treat a stale observation as disconnected or restart solely on it"}`, dashboard.StateDegraded, "active", "stale", "ready"},
		{"active connectivity unavailable", `{"unit_active":"active","mcp_ready":true,"tunnel_connected":null,"health_state":"unavailable","health_observation":"unavailable: no health observation"}`, dashboard.StateDegraded, "active", "unavailable", "ready"},
		{"active connectivity unknown", `{"unit_active":"active","mcp_ready":true,"tunnel_connected":null,"health_state":"unknown","health_observation":"unknown: health endpoint unreachable"}`, dashboard.StateDegraded, "active", "unknown", "ready"},
		{"legacy false is not definite disconnect", `{"unit_active":"active","mcp_ready":true,"tunnel_connected":false,"health_observation":"stale health observation"}`, dashboard.StateDegraded, "active", "unknown", "ready"},
		{"active unknown connectivity", `{"unit_active":"active","mcp_ready":true,"tunnel_connected":null,"health_observation":"unverified"}`, dashboard.StateDegraded, "active", "unknown", "ready"},
		{"inactive", `{"unit_active":"inactive","mcp_ready":null,"tunnel_connected":null,"health_state":"unavailable","health_observation":"unverified"}`, dashboard.StateInactive, "inactive", "unavailable", "unknown"},
		{"failed", `{"unit_active":"failed","mcp_ready":null,"tunnel_connected":null,"health_state":"unavailable","health_observation":"unverified"}`, dashboard.StateUnhealthy, "failed", "unavailable", "unknown"},
		{"missing fields", `{}`, dashboard.StateUnknown, "unknown", "unknown", "unknown"},
		{"malformed", `not json`, dashboard.StateUnknown, "unknown", "unknown", "unknown"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := mapGatewayStatusOutput([]byte(tc.raw))
			if v.Status != tc.wantStatus || v.Service != tc.wantSvc || v.Connectivity != tc.wantConn || v.Readiness != tc.wantReady {
				t.Fatalf("mapped = %+v", v)
			}
		})
	}
	stale := mapGatewayStatusOutput([]byte(`{"unit_active":"active","mcp_ready":true,"tunnel_connected":null,"health_state":"stale","health_observation":"stale: health observation is 1223s old (limit 30s)","health_observation_age_seconds":1223,"health_observation_reason":"health observation is 1223s old (limit 30s)","health_observation_source":"tunnel_health","health_observed_at":"2026-12-31T17:23:44Z","health_remediation":"do not restart solely on stale observation"}`))
	if stale.HealthState != "stale" || stale.HealthObservationAgeSeconds == nil || *stale.HealthObservationAgeSeconds != 1223 {
		t.Fatalf("stale observation metadata = %+v", stale)
	}
	if !strings.Contains(stale.HealthObservationReason, "1223s old") || stale.HealthObservationSource != "tunnel_health" ||
		stale.HealthObservedAt != "2026-12-31T17:23:44Z" || !strings.Contains(stale.HealthRemediation, "restart solely") {
		t.Fatalf("stale observation details = %+v", stale)
	}
	if !strings.Contains(stale.Detail, "stale") || !strings.Contains(stale.Detail, "not observed disconnected") {
		t.Fatalf("stale detail = %q", stale.Detail)
	}
	redacted := mapGatewayStatusOutput([]byte(`{"unit_active":"active","mcp_ready":true,"tunnel_connected":true,"health_state":"observed_connected","health_observation":"Bearer sk-gateway-secret-1234567890","health_observation_reason":"token=sk-gateway-secret-1234567890","health_remediation":"Bearer sk-gateway-secret-1234567890"}`))
	for _, got := range []string{redacted.HealthObservation, redacted.HealthObservationReason, redacted.HealthRemediation} {
		if strings.Contains(got, "sk-gateway-secret") || !strings.Contains(got, "REDACTED") {
			t.Fatalf("gateway observation field not redacted: %q", got)
		}
	}
}

func TestDashboardLiveTTYEventRefreshResizeAndCleanExit(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := orientWorkspace(t, monitorTestProject)
	db := monitorOpenDB(t, ws)
	now := time.Now().Unix()
	monitorSeedAttempt(t, db, monitorTestProject, "alpha", "running", "running",
		"ses_dash_tty_alpha", "provider/model-a", "default", now-30)
	writeDashboardSchedulerState(t, ws, now)
	secret := "sk-dash-tty-secret-1234567890"
	seedDashboardAssignment(t, db, monitorTestProject, "alpha", "tty assignment "+secret, now-10)

	env := append(testenv.WithExtra(t,
		"MPM_WORKSPACE="+ws,
		"MPM_SCHEDULER_DISABLED=1",
		"MPM_LOG=error",
		"TERM=xterm-256color",
		"NO_COLOR=1",
	), monitorEnvExtras("/usr/bin:/bin:/usr/local/go/bin")...)
	cmd := exec.Command(mpmBin, "dashboard")
	cmd.Env = env
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 24, Cols: 100})
	if err != nil {
		t.Skipf("pseudo-terminal unavailable: %v", err)
	}
	defer ptmx.Close()
	var mu sync.Mutex
	var screen strings.Builder
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		buf := make([]byte, 4096)
		for {
			n, readErr := ptmx.Read(buf)
			if n > 0 {
				chunk := string(buf[:n])
				mu.Lock()
				screen.WriteString(chunk)
				mu.Unlock()
				if strings.Contains(chunk, "\x1b[6n") {
					_, _ = ptmx.Write([]byte("\x1b[1;1R"))
				}
				if strings.Contains(chunk, "\x1b]11;?") {
					_, _ = ptmx.Write([]byte("\x1b]11;rgb:0000/0000/0000\x1b\\"))
				}
			}
			if readErr != nil {
				return
			}
		}
	}()
	view := func() string {
		mu.Lock()
		defer mu.Unlock()
		return screen.String()
	}
	wait := func(label string, timeout time.Duration, cond func(string) bool) string {
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) {
			if s := view(); cond(s) {
				return s
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s; view=%q", label, view())
		return ""
	}
	initial := wait("dashboard render", 6*time.Second, func(s string) bool {
		return strings.Contains(s, "MPM dashboard — read-only") &&
			strings.Contains(s, "Running agents: 1") &&
			strings.Contains(s, "Scheduler: healthy")
	})
	if strings.Contains(initial, secret) {
		t.Fatalf("live dashboard leaked secret: %q", initial)
	}

	// Resize the terminal; the renderer must survive without exiting.
	if err := pty.Setsize(ptmx, &pty.Winsize{Rows: 18, Cols: 72}); err != nil {
		t.Fatalf("resize pty: %v", err)
	}

	// A database change must refresh the dashboard through the existing
	// activation monitor event source (no manual keypress).
	seedDashboardQueuedRequest(t, db, monitorTestProject, "bravo", "provider/model-q", "default", time.Now().Unix())
	wait("event-driven queued activation", 6*time.Second, func(s string) bool {
		return strings.Contains(s, "Queued activations: 1")
	})

	if _, err := ptmx.Write([]byte("q")); err != nil {
		t.Fatalf("press q: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("dashboard exit: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("dashboard did not exit on q: %q", view())
	}
	<-readDone
}

func TestDashboardJSONStreamLiveEmitsAndStopsOnInterrupt(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := orientWorkspace(t, monitorTestProject)
	db := monitorOpenDB(t, ws)
	now := time.Now().Unix()
	monitorSeedAttempt(t, db, monitorTestProject, "alpha", "running", "running",
		"ses_dash_json_alpha", "provider/model-a", "default", now-30)
	writeDashboardSchedulerState(t, ws, now)

	env := append(testenv.WithExtra(t,
		"MPM_WORKSPACE="+ws,
		"MPM_SCHEDULER_DISABLED=1",
		"MPM_LOG=error",
	), monitorEnvExtras("/usr/bin:/bin:/usr/local/go/bin")...)
	cmd := exec.Command(mpmBin, "dashboard", "--json")
	cmd.Env = env
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start dashboard --json: %v", err)
	}
	reader := bufio.NewReader(stdout)
	line, err := reader.ReadString('\n')
	if err != nil {
		_ = cmd.Process.Kill()
		t.Fatalf("read first JSON line: %v", err)
	}
	doc := orientJSON(t, line)
	if doc["success"] != true || doc["command"] != "dashboard" || doc["read_only"] != true {
		_ = cmd.Process.Kill()
		t.Fatalf("live JSON envelope = %+v", doc)
	}
	if doc["running_agents"].(map[string]interface{})["count"] != float64(1) {
		_ = cmd.Process.Kill()
		t.Fatalf("live JSON running_agents = %+v", doc["running_agents"])
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		_ = cmd.Process.Kill()
		t.Fatalf("signal interrupt: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("dashboard --json interrupted exit: %v", err)
		}
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("dashboard --json did not exit on interrupt")
	}
}
