package release_acceptance_test

// gateway_activation_test.go — real disposable candidate proof for issue
// #317 (bounded Omega remote activation).
//
// Everything lives in a disposable temp release/workspace/config/audit tree;
// no live installation, database, service, credential or gateway config is
// read or modified. The test drives the built artifacts through the real
// sealed launcher and backend, a local operator `mpm activation arm/disarm`
// and the real host `mpm-scheduler` tick with a controlled fake OpenCode
// binary (no real provider call). When bubblewrap is unavailable the test
// skips explicitly, like the consolidation acceptance test.

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

func writeActivationJSON(t *testing.T, path string, value interface{}) {
	t.Helper()
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func copyActivationExecutable(t *testing.T, src, dst string) string {
	t.Helper()
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	if err := os.WriteFile(dst, raw, 0700); err != nil {
		t.Fatalf("write %s: %v", dst, err)
	}
	sum := sha256HexFile(t, dst)
	return sum
}

func startActivationBackendSession(t *testing.T, workspace, backend, dbPath string, extraEnv ...string) *gatewayLauncherSession {
	t.Helper()
	cmd := exec.Command(backend)
	cmd.Env = append(isolatedChildEnv(workspace),
		"MPM_EXPOSE_ALL_TOOLS=1",
		"MPM_REQUIRED_DB_PATH="+dbPath,
	)
	cmd.Env = append(cmd.Env, extraEnv...)
	sess := startMCPSession(t, cmd, workspace)
	sess.request(t, "initialize", map[string]interface{}{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]interface{}{},
		"clientInfo":      map[string]interface{}{"name": "release-activation-backend", "version": "1"},
	})
	sess.notify(t, "notifications/initialized", map[string]interface{}{})
	return sess
}

func activationGatewayOK(t *testing.T, sess *gatewayLauncherSession, tool string, args map[string]interface{}) (string, map[string]interface{}) {
	t.Helper()
	text, isErr := sess.callTool(t, tool, args)
	if isErr {
		t.Fatalf("gateway %s refused unexpectedly: %s", tool, text)
	}
	return text, decodeGatewayBackendJSON(t, text)
}

func activationGatewayRefused(t *testing.T, sess *gatewayLauncherSession, tool string, args map[string]interface{}) string {
	t.Helper()
	text, isErr := sess.callTool(t, tool, args)
	if !isErr {
		t.Fatalf("gateway %s accepted forbidden request: %s", tool, text)
	}
	return text
}

func activationRequestRowCount(t *testing.T, dbPath string) int {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+dbPath+"?_busy_timeout=5000")
	if err != nil {
		t.Fatalf("open disposable db: %v", err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM activation_requests`).Scan(&n); err != nil {
		t.Fatalf("count activation requests: %v", err)
	}
	return n
}

func activationAttemptStats(t *testing.T, dbPath string) (attempts, distinctSessions int) {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+dbPath+"?_busy_timeout=5000")
	if err != nil {
		t.Fatalf("open disposable db: %v", err)
	}
	defer db.Close()
	if err := db.QueryRow(`SELECT COUNT(*) FROM activation_attempts`).Scan(&attempts); err != nil {
		t.Fatalf("count activation attempts: %v", err)
	}
	if err := db.QueryRow(`SELECT COUNT(DISTINCT native_session_id) FROM activation_attempts`).Scan(&distinctSessions); err != nil {
		t.Fatalf("count activation sessions: %v", err)
	}
	return attempts, distinctSessions
}

func TestGatewayActivationCandidateSealedBoundArmDisarmLaunchStatusAndIdentity(t *testing.T) {
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bubblewrap unavailable; canonical CI installs it before this suite")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 unavailable for the trusted launcher")
	}
	mpmBin := findReleaseBinary(t, "mpm")
	backendBin := findReleaseBinary(t, "mpm-mcp")
	gatewayBin := findReleaseBinary(t, "mpm-gateway")
	schedulerBin := findReleaseBinary(t, "mpm-scheduler")

	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	workspace := filepath.Join(root, "activation workspace with spaces")
	operatorDir := filepath.Join(root, "operator area")
	releaseDir := filepath.Join(root, "disposable release")
	releaseBin := filepath.Join(releaseDir, "bin")
	releaseTrusted := filepath.Join(releaseDir, "trusted")
	for _, d := range []string{
		filepath.Join(workspace, "src", "db"), filepath.Join(workspace, "audit"),
		operatorDir, releaseBin, releaseTrusted, filepath.Join(operatorDir, "fake-state"),
	} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if resolved, err := filepath.EvalSymlinks(workspace); err == nil {
		workspace = resolved
	}
	dbPath := filepath.Join(workspace, "src", "db", "mpm.db")

	releaseGateway := filepath.Join(releaseBin, "mpm-gateway")
	releaseBackend := filepath.Join(releaseBin, "mpm-mcp")
	releaseGatewaySHA := copyActivationExecutable(t, gatewayBin, releaseGateway)
	releaseBackendSHA := copyActivationExecutable(t, backendBin, releaseBackend)
	if releaseGatewaySHA == "" || releaseBackendSHA == "" {
		t.Fatal("disposable release copy digests missing")
	}
	launcherDst := filepath.Join(releaseTrusted, "launch-sandbox.py")
	launcherRaw, err := os.ReadFile(filepath.Join("..", "gateway", "scripts", "launch-sandbox.py"))
	if err != nil {
		t.Fatalf("read trusted launcher: %v", err)
	}
	if err := os.WriteFile(launcherDst, launcherRaw, 0700); err != nil {
		t.Fatal(err)
	}

	// Disposable project, workspace binding and target orientation via the
	// built operator CLI.
	runPinnedCmd(t, workspace, mpmBin, "assignment", "create-project", "--id", gatewayFixtureProjectID, "--json")
	runPinnedCmd(t, workspace, mpmBin, "assignment", "bind-project", "--project-id", gatewayFixtureProjectID, "--dir", workspace, "--json")
	runPinnedCmd(t, workspace, mpmBin, "orientation", "configure", "--agent", "charlie", "--project", gatewayFixtureProjectID, "--address", "charlie", "--current", "--json")

	// Controlled native runtime stub (no provider call). It writes a
	// separate report artifact, which is deliberately NOT treated as
	// commissioned-work verification by MPM status.
	fakeState := filepath.Join(operatorDir, "fake-state")
	fakeOpenCode := filepath.Join(operatorDir, "fake-opencode")
	fakeScript := `#!/bin/sh
state_dir='` + fakeState + `'
workspace='` + workspace + `'
case "$*" in
  *"debug agents"*) echo '[{"id":"build","mode":"primary","permissions":[]}]'; exit 0;;
  *"run"*)
    : > "$state_dir/run_args"
    pwd > "$state_dir/run_pwd"
    prev=""
    sess=""
    for a in "$@"; do
      printf '%s\n' "$a" >> "$state_dir/run_args"
      if [ "$prev" = "--session" ]; then sess="$a"; printf '%s' "$a" > "$state_dir/session"; fi
      if [ "$prev" = "--agent" ]; then printf '%s' "$a" > "$state_dir/agent"; fi
      if [ "$prev" = "--model" ]; then printf '%s' "$a" > "$state_dir/model"; fi
      prev="$a"
    done
    printf 'agent-report session=%s workspace=%s\n' "$sess" "$(pwd)" > "$state_dir/agent-report.txt"
    exit 0;;
  *"session.list"*)
    sid=$(cat "$state_dir/session" 2>/dev/null)
    ag=$(cat "$state_dir/agent" 2>/dev/null)
    md=$(cat "$state_dir/model" 2>/dev/null)
    variant="default"
    case "$md" in *"#"*) variant="${md#*#}"; md="${md%%#*}";; esac
    case "$md" in */*) prov="${md%%/*}"; mid="${md#*/}";; *) prov="test"; mid="$md";; esac
    printf '{"data":[{"id":"%s","agent":"%s","model":{"id":"%s","providerID":"%s","variant":"%s"},"outcome":"succeeded","location":{"directory":"%s"},"permissions":[]}]}\n' "$sid" "$ag" "$mid" "$prov" "$variant" "$workspace"
    exit 0;;
esac
exit 42
`
	if err := os.WriteFile(fakeOpenCode, []byte(fakeScript), 0700); err != nil {
		t.Fatal(err)
	}

	// Operator-owned launch config lives outside the gateway workspace; the
	// sealed backend must read approved choices from the DB armed snapshot.
	activationCfgPath := filepath.Join(operatorDir, "activation-launch.json")
	writeActivationJSON(t, activationCfgPath, map[string]interface{}{
		"opencode_bin": fakeOpenCode,
		"targets": map[string]interface{}{
			"charlie": map[string]interface{}{
				"workspace": workspace, "agent": "build", "timeout_seconds": 20,
				"approved_choices": []interface{}{
					map[string]interface{}{"model": "test/model", "variant": "default", "default": true},
					map[string]interface{}{"model": "test/model", "variant": "max"},
				},
			},
		},
	})
	// Local operator arms the bounded pilot once with explicit budget limits.
	runPinnedCmd(t, workspace, mpmBin,
		"activation", "arm", "--config", activationCfgPath,
		"--max-launches", "3", "--max-inflight", "1", "--min-interval-seconds", "0",
		"--max-queue", "5", "--json")

	manifestPath := filepath.Join(releaseDir, "launch-manifest.json")
	configPath := filepath.Join(releaseDir, "gateway.json")
	writeActivationJSON(t, manifestPath, map[string]interface{}{
		"pilot_root":     workspace,
		"gateway_binary": releaseGateway, "gateway_sha256": releaseGatewaySHA,
		"backend_binary": releaseBackend, "backend_sha256": releaseBackendSHA,
	})
	writeActivationJSON(t, configPath, map[string]interface{}{
		"mode": "synthetic_pilot",
		"backend": map[string]interface{}{
			"binary": releaseBackend, "sha256": releaseBackendSHA,
			"workspace": workspace, "db_path": dbPath,
			"pilot_root": workspace, "session_id": "gw-activation-release",
			"expose_all_tools": true,
		},
		"identity": map[string]interface{}{
			"agent_id": "omega", "project_id": gatewayFixtureProjectID, "address": "omega",
		},
		"transports": map[string]interface{}{
			"stdio": map[string]interface{}{"enabled": true},
			"http":  map[string]interface{}{"enabled": false},
		},
		"limits": map[string]interface{}{
			"max_query_chars": 300, "default_limit": 10, "max_limit": 25,
			"max_request_bytes": 8192, "max_response_bytes": 65536,
			"backend_timeout_ms": 30000, "max_concurrency": 8,
		},
		"audit":     map[string]interface{}{"path": filepath.Join(workspace, "audit", "gateway.log")},
		"isolation": map[string]interface{}{"backend": "bubblewrap"},
		"correspondence": map[string]interface{}{
			"allowed_recipients": []string{"omega", "charlie"},
		},
	})

	sess := startGatewayLauncherSession(t, workspace, launcherDst, manifestPath, configPath)
	defer sess.close(t)
	sess.request(t, "initialize", map[string]interface{}{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]interface{}{},
		"clientInfo":      map[string]interface{}{"name": "release-activation", "version": "1"},
	})
	sess.notify(t, "notifications/initialized", map[string]interface{}{})

	// Pilot policy readback from the armed DB snapshot inside the sealed
	// backend: choices/defaults visible; operator workspace/config absent.
	pilotText, pilot := activationGatewayOK(t, sess, "omega_activation_status", map[string]interface{}{})
	if pilot["success"] != true || pilot["scope"] != "pilot" {
		t.Fatalf("pilot status = %v", pilot)
	}
	pilotInfo, _ := pilot["pilot"].(map[string]interface{})
	if pilotInfo["enabled"] != true || pilotInfo["policy_valid"] != true ||
		pilotInfo["policy_source"] != "armed" || pilotInfo["max_total_launches"] != float64(3) ||
		pilotInfo["max_inflight"] != float64(1) || pilotInfo["max_queue"] != float64(5) {
		t.Fatalf("pilot readback = %+v", pilotInfo)
	}
	approved, _ := pilot["approved_choices"].(map[string]interface{})
	charlieChoices, _ := approved["charlie"].(map[string]interface{})
	defChoice, _ := charlieChoices["default"].(map[string]interface{})
	if defChoice["model"] != "test/model" || defChoice["variant"] != "default" {
		t.Fatalf("approved default readback = %+v", charlieChoices)
	}
	for _, leak := range []string{workspace, activationCfgPath, "fake-opencode"} {
		if strings.Contains(pilotText, leak) {
			t.Fatalf("sealed pilot readback leaked %q: %s", leak, pilotText)
		}
	}

	// Gateway-policy negative controls: no backend call, no activation row.
	activationGatewayRefused(t, sess, "omega_activation_request", map[string]interface{}{
		"message_id": "msg-0123456789abcdef", "target": "charlie", "reason": "r",
		"idempotency_key": "neg-workspace", "workspace": "/tmp/override",
	})
	activationGatewayRefused(t, sess, "omega_activation_request", map[string]interface{}{
		"message_id": "msg-0123456789abcdef", "target": "omega", "reason": "r", "idempotency_key": "neg-omega",
	})
	activationGatewayRefused(t, sess, "omega_activation_request", map[string]interface{}{
		"message_id": "msg-0123456789abcdef", "target": "charlie", "reason": "r",
		"idempotency_key": "neg-model", "model": "test/model",
	})
	activationGatewayRefused(t, sess, "omega_activation_request", map[string]interface{}{
		"message_id": "msg-0123456789abcdef", "target": "charlie", "reason": "r",
		"idempotency_key": "neg-project", "project_id": "cpj-0000000000000000",
	})
	activationGatewayRefused(t, sess, "omega_activation_status", map[string]interface{}{
		"receipt": "req-0123456789abcdef", "project_id": "cpj-0000000000000000",
	})
	unknownText := activationGatewayRefused(t, sess, "omega_activation_status", map[string]interface{}{
		"receipt": "req-0000000000000000",
	})
	if !strings.Contains(unknownText, "backend refused") {
		t.Fatalf("unknown receipt refusal did not come from backend envelope: %q", unknownText)
	}
	if got := activationRequestRowCount(t, dbPath); got != 0 {
		t.Fatalf("gateway validation refusals wrote %d activation rows", got)
	}

	sendMessage := func(key string) string {
		t.Helper()
		_, doc := activationGatewayOK(t, sess, "omega_pigeonhole_send", map[string]interface{}{
			"recipient": "charlie", "subject": "activation " + key, "body": "durable commission " + key,
			"idempotency_key": key,
		})
		id, _ := doc["message_id"].(string)
		if !strings.HasPrefix(id, "msg-") {
			t.Fatalf("send %s returned no durable msg id: %v", key, doc)
		}
		return id
	}

	msg1 := sendMessage("activation-msg-1")
	_, req1 := activationGatewayOK(t, sess, "omega_activation_request", map[string]interface{}{
		"message_id": msg1, "target": "charlie", "reason": "commission review 1",
		"idempotency_key": "activation-key-1",
	})
	receipt1, _ := req1["receipt"].(string)
	if req1["success"] != true || req1["state"] != "queued" || req1["duplicate"] != false ||
		!strings.HasPrefix(receipt1, "req-") || req1["selected_model"] != "test/model" ||
		req1["selected_variant"] != "default" || req1["requested_model"] != "" {
		t.Fatalf("request 1 = %+v", req1)
	}

	_, status1 := activationGatewayOK(t, sess, "omega_activation_status", map[string]interface{}{"receipt": receipt1})
	if status1["success"] != true || status1["scope"] != "request" || status1["state"] != "queued" ||
		status1["selected_model"] != "test/model" || status1["selected_variant"] != "default" ||
		status1["effective_model"] != "" || status1["completion_scope"] != "native_session_outcome_only" ||
		status1["commissioned_work_verified"] != false {
		t.Fatalf("queued status 1 = %+v", status1)
	}
	if barriers, _ := status1["barriers"].([]interface{}); len(barriers) != 0 {
		t.Fatalf("unexpected queued barriers: %+v", status1)
	}

	// Idempotent duplicate and conflicting retry behaviour through gateway.
	_, dup := activationGatewayOK(t, sess, "omega_activation_request", map[string]interface{}{
		"message_id": msg1, "target": "charlie", "reason": "commission review 1",
		"idempotency_key": "activation-key-1",
	})
	if dup["success"] != true || dup["duplicate"] != true || dup["receipt"] != receipt1 ||
		dup["selected_model"] != "test/model" || dup["selected_variant"] != "default" {
		t.Fatalf("duplicate request = %+v", dup)
	}
	activationGatewayRefused(t, sess, "omega_activation_request", map[string]interface{}{
		"message_id": msg1, "target": "charlie", "reason": "different reason",
		"idempotency_key": "activation-key-1",
	})
	// Nonexistent message provenance refusal must not write a row.
	activationGatewayRefused(t, sess, "omega_activation_request", map[string]interface{}{
		"message_id": "msg-0000000000000000", "target": "charlie", "reason": "nonexistent",
		"idempotency_key": "activation-nonexistent",
	})
	// Consumed (read) message refusal.
	msgRead := sendMessage("activation-msg-read")
	readBackend := startActivationBackendSession(t, workspace, releaseBackend, dbPath)
	readReply, _ := readBackend.callTool(t, "mpm_pigeonhole", map[string]interface{}{
		"action": "read",
		"params": map[string]interface{}{"message_id": msgRead, "address": "charlie"},
	})
	var readDoc map[string]interface{}
	if err := json.Unmarshal([]byte(readReply), &readDoc); err != nil || readDoc["success"] != true {
		t.Fatalf("mark message read failed: %v %s", err, readReply)
	}
	readBackend.close(t)
	activationGatewayRefused(t, sess, "omega_activation_request", map[string]interface{}{
		"message_id": msgRead, "target": "charlie", "reason": "already read",
		"idempotency_key": "activation-read-key",
	})
	if got := activationRequestRowCount(t, dbPath); got != 1 {
		t.Fatalf("refusals unexpectedly wrote rows: count=%d, want 1", got)
	}

	// Explicit approved model+variant pair selected per request. Ensure
	// receipt 1 has an earlier durable created_at second than receipt 2 so
	// the default-pair group is deterministically first in the scheduler's
	// created_at/id queue order (the later 1-launch re-arm budget only
	// admits one group).
	time.Sleep(1100 * time.Millisecond)
	msg2 := sendMessage("activation-msg-2")
	_, req2 := activationGatewayOK(t, sess, "omega_activation_request", map[string]interface{}{
		"message_id": msg2, "target": "charlie", "reason": "commission review 2",
		"idempotency_key": "activation-key-2", "model": "test/model", "variant": "max",
	})
	receipt2, _ := req2["receipt"].(string)
	if req2["success"] != true || req2["requested_model"] != "test/model" ||
		req2["requested_variant"] != "max" || req2["selected_model"] != "test/model" ||
		req2["selected_variant"] != "max" {
		t.Fatalf("request 2 = %+v", req2)
	}

	// Local operator disarm blocks claims; queued status surfaces disabled.
	runPinnedCmd(t, workspace, mpmBin, "activation", "disarm", "--json")
	_, disarmedPilot := activationGatewayOK(t, sess, "omega_activation_status", map[string]interface{}{})
	if p, _ := disarmedPilot["pilot"].(map[string]interface{}); p["enabled"] != false || p["policy_valid"] != true {
		t.Fatalf("disarmed pilot readback = %+v", disarmedPilot)
	}
	_, disarmedStatus := activationGatewayOK(t, sess, "omega_activation_status", map[string]interface{}{"receipt": receipt1})
	if barriers, _ := disarmedStatus["barriers"].([]interface{}); !activationContains(barriers, "disabled") {
		t.Fatalf("disarmed queued status lacks disabled barrier: %+v", disarmedStatus)
	}

	// Third admission while disabled succeeds as queued; fourth exceeds the
	// explicit lifetime budget and is refused with no row written.
	msg3 := sendMessage("activation-msg-3")
	_, req3 := activationGatewayOK(t, sess, "omega_activation_request", map[string]interface{}{
		"message_id": msg3, "target": "charlie", "reason": "commission review 3",
		"idempotency_key": "activation-key-3",
	})
	receipt3, _ := req3["receipt"].(string)
	if req3["success"] != true || req3["duplicate"] != false {
		t.Fatalf("request 3 while disabled = %+v", req3)
	}
	_, status3 := activationGatewayOK(t, sess, "omega_activation_status", map[string]interface{}{"receipt": receipt3})
	barriers3, _ := status3["barriers"].([]interface{})
	if !activationContains(barriers3, "disabled") || activationContains(barriers3, "budget_exhausted") {
		t.Fatalf("request 3 dispatch barrier readback = %+v", status3)
	}
	admission3, _ := status3["admission_barriers"].([]interface{})
	if !activationContains(admission3, "budget_exhausted") {
		t.Fatalf("request 3 admission saturation readback = %+v", status3)
	}
	msg4 := sendMessage("activation-msg-4")
	activationGatewayRefused(t, sess, "omega_activation_request", map[string]interface{}{
		"message_id": msg4, "target": "charlie", "reason": "commission review 4",
		"idempotency_key": "activation-key-4",
	})
	if got := activationRequestRowCount(t, dbPath); got != 3 {
		t.Fatalf("budget refusal wrote row: count=%d, want 3", got)
	}

	// Re-arm locally with a fresh bounded budget (same approved policy) and
	// run the real scheduler daemon for one controlled launch. Budget=1
	// allows only the default-pair group (receipts 1 and 3 coalesced); receipt
	// 2 (max variant) must remain queued behind the budget barrier.
	runPinnedCmd(t, workspace, mpmBin,
		"activation", "arm", "--config", activationCfgPath,
		"--max-launches", "1", "--max-inflight", "1", "--min-interval-seconds", "0",
		"--max-queue", "5", "--json")

	schedCmd := exec.Command(schedulerBin,
		"--interval", "1s", "--heartbeat", "0", "--db", dbPath,
		"--lock", filepath.Join(workspace, "scheduler.lock"), "--log-level", "error")
	// Explicitly re-state both isolated pins in the guard-recognized form
	// (Go os/exec dedups Env with later entries winning); the workspace
	// helper already sets them and we never inherit ambient operator state.
	schedCmd.Env = append(isolatedChildEnv(workspace),
		"MPM_WORKSPACE="+workspace,
		"HOME="+workspace,
		"MPM_ACTIVATION_LAUNCH_CONFIG="+activationCfgPath,
	)
	var schedOut bytes.Buffer
	schedCmd.Stdout = &schedOut
	schedCmd.Stderr = &schedOut
	if err := schedCmd.Start(); err != nil {
		t.Fatalf("start scheduler: %v", err)
	}
	schedStopped := false
	stopScheduler := func() {
		if schedStopped || schedCmd.Process == nil {
			return
		}
		_ = schedCmd.Process.Signal(syscall.SIGTERM)
		done := make(chan error, 1)
		go func() { done <- schedCmd.Wait() }()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			_ = schedCmd.Process.Kill()
			<-done
		}
		schedStopped = true
	}
	defer stopScheduler()

	var final1 map[string]interface{}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		text, isErr := sess.callTool(t, "omega_activation_status", map[string]interface{}{"receipt": receipt1})
		if !isErr {
			doc := decodeGatewayBackendJSON(t, text)
			if doc["state"] == "succeeded" {
				final1 = doc
				break
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	if final1 == nil {
		stopScheduler()
		diagText, _ := sess.callTool(t, "omega_activation_status", map[string]interface{}{"receipt": receipt1})
		t.Fatalf("scheduler did not complete launch within timeout; status=%s stderr=%s", diagText, schedOut.String())
	}
	stopScheduler()

	sessionID, _ := final1["native_session_id"].(string)
	if sessionID == "" || final1["attempt_id"] == "" || final1["owner"] != "mpm-scheduler" ||
		final1["selected_model"] != "test/model" || final1["selected_variant"] != "default" ||
		final1["effective_model"] != "test/model" || final1["effective_variant"] != "default" ||
		final1["completion_scope"] != "native_session_outcome_only" ||
		final1["commissioned_work_verified"] != false {
		t.Fatalf("launched status 1 = %+v", final1)
	}
	_, final3 := activationGatewayOK(t, sess, "omega_activation_status", map[string]interface{}{"receipt": receipt3})
	if final3["state"] != "succeeded" || final3["native_session_id"] != sessionID ||
		final3["selected_variant"] != "default" || final3["effective_variant"] != "default" {
		t.Fatalf("coalesced status 3 = %+v", final3)
	}
	_, final2 := activationGatewayOK(t, sess, "omega_activation_status", map[string]interface{}{"receipt": receipt2})
	if final2["state"] != "queued" || final2["selected_variant"] != "max" {
		t.Fatalf("max-variant request should remain queued behind budget: %+v", final2)
	}
	if barriers, _ := final2["barriers"].([]interface{}); !activationContains(barriers, "budget_exhausted") {
		t.Fatalf("queued request 2 lacks budget barrier: %+v", final2)
	}
	attempts, distinctSessions := activationAttemptStats(t, dbPath)
	if attempts != 2 || distinctSessions != 1 {
		t.Fatalf("unexpected attempt ledger: attempts=%d sessions=%d (want 2 attempts coalesced into 1 session)", attempts, distinctSessions)
	}
	if got := activationRequestRowCount(t, dbPath); got != 3 {
		t.Fatalf("scheduler/refusals changed request count: %d", got)
	}

	// The fake agent wrote a report artifact and executed in the exact
	// workspace; MPM status still only claims native session outcome, never
	// commissioned-work completion from process exit alone.
	reportRaw, err := os.ReadFile(filepath.Join(fakeState, "agent-report.txt"))
	if err != nil {
		t.Fatalf("fake agent report missing: %v", err)
	}
	if !strings.Contains(string(reportRaw), "session="+sessionID) || !strings.Contains(string(reportRaw), "workspace="+workspace) {
		t.Fatalf("agent report content = %q", reportRaw)
	}
	if pwd := strings.TrimSpace(string(mustReadFile(t, filepath.Join(fakeState, "run_pwd")))); pwd != workspace {
		t.Fatalf("fake runtime cwd = %q, want %q", pwd, workspace)
	}
	runArgs := string(mustReadFile(t, filepath.Join(fakeState, "run_args")))
	if !strings.Contains(runArgs, "--model\ntest/model\n") {
		t.Fatalf("default launch argv lacks native default model: %q", runArgs)
	}

	// Truthful trusted launch/session/receipt correlation: the same host
	// framework session id used by the scheduler-launched agent sees matched
	// receipts 1 and 3; a manual session sees none (never impersonation).
	matchedBackend := startActivationBackendSession(t, workspace, releaseBackend, dbPath,
		"MPM_PROVENANCE_FRAMEWORK_SESSION_ID="+sessionID)
	wakeReply, _ := matchedBackend.callTool(t, "mpm_context", map[string]interface{}{
		"action": "read_wake_context", "params": map[string]interface{}{},
	})
	var wakeDoc map[string]interface{}
	if err := json.Unmarshal([]byte(wakeReply), &wakeDoc); err != nil {
		t.Fatalf("matched wake context not JSON: %v\n%s", err, wakeReply)
	}
	activationBlock, _ := wakeDoc["activation"].(map[string]interface{})
	if activationBlock["status"] != "matched" || activationBlock["native_session_id"] != sessionID ||
		activationBlock["project_id"] != gatewayFixtureProjectID || activationBlock["target"] != "charlie" ||
		activationBlock["owner"] != "mpm-scheduler" {
		t.Fatalf("matched wake activation = %+v", wakeDoc["activation"])
	}
	linked, _ := activationBlock["requests"].([]interface{})
	if len(linked) != 2 || !activationLinkedReceipt(linked, receipt1) || !activationLinkedReceipt(linked, receipt3) {
		t.Fatalf("matched wake linked receipts = %+v", activationBlock["requests"])
	}
	// System-prompt prose carries the same trusted correlation.
	proseReply, _ := matchedBackend.callTool(t, "mpm_context", map[string]interface{}{
		"action": "read_wake_context", "params": map[string]interface{}{"format": "system-prompt"},
	})
	if !strings.Contains(proseReply, "scheduler-launched by mpm-scheduler") || !strings.Contains(proseReply, receipt1) {
		t.Fatalf("system-prompt wake lacks scheduler correlation: %s", proseReply)
	}
	matchedBackend.close(t)

	manualBackend := startActivationBackendSession(t, workspace, releaseBackend, dbPath,
		"MPM_PROVENANCE_FRAMEWORK_SESSION_ID=ses_manual_release_activation")
	manualReply, _ := manualBackend.callTool(t, "mpm_context", map[string]interface{}{
		"action": "read_wake_context", "params": map[string]interface{}{},
	})
	var manualDoc map[string]interface{}
	if err := json.Unmarshal([]byte(manualReply), &manualDoc); err != nil {
		t.Fatalf("manual wake context not JSON: %v", err)
	}
	manualBlock, _ := manualDoc["activation"].(map[string]interface{})
	if manualBlock["status"] != "none" {
		t.Fatalf("manual session activation correlation = %+v", manualDoc["activation"])
	}
	manualBackend.close(t)

	// Metadata-only gateway audit: activation outcomes recorded, no
	// operator paths, model/choices, prompts or message bodies.
	auditRaw, err := os.ReadFile(filepath.Join(workspace, "audit", "gateway.log"))
	if err != nil {
		t.Fatalf("read gateway audit: %v", err)
	}
	auditText := string(auditRaw)
	if !strings.Contains(auditText, `"outcome":"activation_requested"`) ||
		!strings.Contains(auditText, `"outcome":"activation_status"`) {
		t.Fatalf("gateway audit lacks activation outcomes:\n%s", auditText)
	}
	for _, leak := range []string{
		workspace, activationCfgPath, "test/model", "commission review", "durable commission",
		"fake-opencode", sessionID,
	} {
		if strings.Contains(auditText, leak) {
			t.Fatalf("gateway audit leaked %q:\n%s", leak, auditText)
		}
	}
}

func activationContains(items []interface{}, want string) bool {
	for _, raw := range items {
		if s, _ := raw.(string); s == want {
			return true
		}
	}
	return false
}

func activationLinkedReceipt(linked []interface{}, receipt string) bool {
	for _, raw := range linked {
		if m, ok := raw.(map[string]interface{}); ok && m["receipt"] == receipt {
			return true
		}
	}
	return false
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return raw
}
