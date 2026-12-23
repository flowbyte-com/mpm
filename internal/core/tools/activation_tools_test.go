package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	mpminternal "github.com/flowbyte-com/mpm-core"
)

const activationToolProject = "cpj-bbbbbbbbbbbbbbbb"

// setActivationTestPolicy installs a disposable strict launch config with
// approved model+variant choices/defaults for alpha and charlie on separate
// worktree paths and points the activation policy loader at it.
func setActivationTestPolicy(t *testing.T) string {
	t.Helper()
	alphaWorkspace := t.TempDir()
	charlieWorkspace := t.TempDir()
	cfgPath := filepath.Join(t.TempDir(), "activation-launch.json")
	body := `{
  "targets": {
    "alpha": {
      "workspace": "` + alphaWorkspace + `", "agent": "build", "timeout_seconds": 30,
      "approved_choices": [
        {"model":"test/model","variant":"default","default":true},
        {"model":"test/model","variant":"max"}
      ]
    },
    "charlie": {
      "workspace": "` + charlieWorkspace + `", "agent": "build", "timeout_seconds": 30,
      "approved_choices": [
        {"model":"test/model","variant":"default","default":true},
        {"model":"test/model","variant":"max"}
      ]
    }
  }
}`
	if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MPM_ACTIVATION_LAUNCH_CONFIG", cfgPath)
	return cfgPath
}

func activationFixture(t *testing.T) (*mpminternal.DatabaseManager, string) {
	t.Helper()
	setActivationTestPolicy(t)
	dm := newTestDMForTools(t)
	if _, err := dm.SQLDB().Exec(`INSERT OR IGNORE INTO projects (id) VALUES (?)`, activationToolProject); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if _, err := dm.SQLDB().Exec(
		`INSERT OR IGNORE INTO agent_orientations
		 (agent_id, project_id, address, is_current, created_at, updated_at, created_by)
		 VALUES ('charlie', ?, 'charlie', 1, ?, ?, 'operator')`,
		activationToolProject, now, now,
	); err != nil {
		t.Fatal(err)
	}
	send := pigeonToolCall(t, dm, "send", map[string]interface{}{
		"project_id": activationToolProject, "sender": "omega", "recipient": "charlie",
		"subject": "activation trigger", "body": "please review", "idempotency_key": "omega-trigger-1",
	})
	id, _ := send["message_id"].(string)
	if !strings.HasPrefix(id, "msg-") {
		t.Fatalf("message id = %q", id)
	}
	return dm, id
}

func activationCall(t *testing.T, dm mpminternal.CoreDB, action string, params map[string]interface{}) map[string]interface{} {
	t.Helper()
	raw, err := handleMpmActivation(dm, mpminternal.ActiveContext{}, map[string]interface{}{"action": action, "params": params})
	if err != nil {
		t.Fatalf("mpm_activation %s: %v", action, err)
	}
	out, ok := raw.(map[string]interface{})
	if !ok {
		t.Fatalf("%s returned %T", action, raw)
	}
	return out
}

func activationParams(messageID, key string) map[string]interface{} {
	return map[string]interface{}{
		"project_id": activationToolProject, "target": "charlie",
		"message_id": messageID, "reason": "correspondence review", "idempotency_key": key,
	}
}

func TestActivationToolRegistered(t *testing.T) {
	if _, ok := ByName("mpm_activation"); !ok {
		t.Fatal("mpm_activation is not registered")
	}
}

func TestActivationRequestProvenanceRetryAndEpoch(t *testing.T) {
	dm, messageID := activationFixture(t)
	first := activationCall(t, dm, "request", activationParams(messageID, "act-key-1"))
	if first["success"] != true || first["duplicate"] != false {
		t.Fatalf("first request = %+v", first)
	}
	receipt, _ := first["receipt"].(string)
	if !strings.HasPrefix(receipt, "req-") {
		t.Fatalf("receipt = %q", receipt)
	}
	firstEpoch, _ := first["epoch"].(int64)

	retry := activationCall(t, dm, "request", activationParams(messageID, "act-key-1"))
	if retry["duplicate"] != true || retry["receipt"] != receipt || retry["epoch"] != firstEpoch {
		t.Fatalf("retry = %+v", retry)
	}

	// Conflicting binding on the same key is refused with no second row.
	conflict := activationParams(messageID, "act-key-1")
	conflict["reason"] = "different reason"
	bad := activationCall(t, dm, "request", conflict)
	if bad["success"] != false || bad["reason"] != "idempotency_conflict" {
		t.Fatalf("conflict = %+v", bad)
	}

	// A distinct request gets the next durable epoch.
	second := activationCall(t, dm, "request", activationParams(messageID, "act-key-2"))
	if second["success"] != true {
		t.Fatalf("second request = %+v", second)
	}
	secondEpoch, _ := second["epoch"].(int64)
	if secondEpoch <= firstEpoch {
		t.Fatalf("epoch not monotonic: %d then %d", firstEpoch, secondEpoch)
	}

	status := activationCall(t, dm, "status", map[string]interface{}{"receipt": receipt})
	if status["success"] != true || status["state"] != "queued" || status["target"] != "charlie" {
		t.Fatalf("status = %+v", status)
	}
	if _, hasBody := status["body"]; hasBody {
		t.Fatal("status leaked a message body")
	}
}

func TestActivationProvenanceRefusals(t *testing.T) {
	dm, messageID := activationFixture(t)

	// Message addressed to another recipient is not bound to this target.
	other := pigeonToolCall(t, dm, "send", map[string]interface{}{
		"project_id": activationToolProject, "sender": "omega", "recipient": "alpha",
		"subject": "other", "body": "x", "idempotency_key": "omega-other-1",
	})
	otherID, _ := other["message_id"].(string)
	bad := activationCall(t, dm, "request", activationParams(otherID, "act-key-other"))
	if bad["success"] != false || bad["reason"] != "message_binding_mismatch" {
		t.Fatalf("wrong recipient accepted: %+v", bad)
	}

	// Non-Omega sender is refused.
	foreign := pigeonToolCall(t, dm, "send", map[string]interface{}{
		"project_id": activationToolProject, "sender": "alpha", "recipient": "charlie",
		"subject": "foreign", "body": "x", "idempotency_key": "foreign-1",
	})
	foreignID, _ := foreign["message_id"].(string)
	bad = activationCall(t, dm, "request", activationParams(foreignID, "act-key-foreign"))
	if bad["success"] != false || bad["reason"] != "message_binding_mismatch" {
		t.Fatalf("foreign sender accepted: %+v", bad)
	}

	// A read message is no longer pending.
	read := pigeonToolCall(t, dm, "read", map[string]interface{}{"message_id": messageID, "address": "charlie"})
	if read["success"] != true {
		t.Fatalf("read = %+v", read)
	}
	bad = activationCall(t, dm, "request", activationParams(messageID, "act-key-read"))
	if bad["success"] != false || bad["reason"] != "message_not_pending" {
		t.Fatalf("read message accepted: %+v", bad)
	}

	// Unknown id and cross-project id fail closed.
	unknown := activationParams("msg-0000000000000abc", "act-key-unknown")
	bad = activationCall(t, dm, "request", unknown)
	if bad["success"] != false || bad["reason"] != "message_not_found" {
		t.Fatalf("unknown message accepted: %+v", bad)
	}
	cross := activationParams(messageID, "act-key-cross")
	cross["project_id"] = "cpj-cccccccccccccccc"
	bad = activationCall(t, dm, "request", cross)
	if bad["success"] != false {
		t.Fatalf("cross-project request accepted: %+v", bad)
	}
	var count int
	if err := dm.QueryRowTracked(`SELECT COUNT(*) FROM activation_requests`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("refusals wrote %d request rows", count)
	}
}

func TestActivationClaimFenceAndRestart(t *testing.T) {
	setActivationTestPolicy(t)
	// File-backed DB so a second manager models a real process restart.
	path := filepath.Join(t.TempDir(), "activation.db")
	dm, err := mpminternal.NewDatabaseManager(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := dm.InitSchema(); err != nil {
		t.Fatal(err)
	}
	seedActivationFixture(t, dm, activationToolProject)

	first := activationCall(t, dm, "request", activationParams("msg-0000000000000001", "act-key-claim"))
	if first["success"] != true {
		t.Fatalf("request = %+v", first)
	}
	receipt, _ := first["receipt"].(string)
	epoch, _ := first["epoch"].(int64)

	claim, err := claimActivation(dm, receipt, "scheduler", "native-session-1")
	if err != nil || claim["duplicate"] != false || claim["claim_epoch"] != epoch {
		t.Fatalf("claim = %+v err=%v", claim, err)
	}
	replay, err := claimActivation(dm, receipt, "scheduler", "native-session-1")
	if err != nil || replay["duplicate"] != true {
		t.Fatalf("replay = %+v err=%v", replay, err)
	}
	if _, err := claimActivation(dm, receipt, "other-owner", "native-session-2"); err == nil || !strings.Contains(err.Error(), "epoch_taken") {
		t.Fatalf("stale owner not refused: %v", err)
	}
	if ok, err := completeActivation(dm, receipt, 1, epoch-1, "succeeded"); err != nil || ok {
		t.Fatalf("stale epoch completed: ok=%v err=%v", ok, err)
	}
	if ok, err := completeActivation(dm, receipt, 1, epoch, "succeeded"); err != nil || !ok {
		t.Fatalf("current epoch refused: ok=%v err=%v", ok, err)
	}
	if err := dm.Close(); err != nil {
		t.Fatal(err)
	}

	// New manager on the same file: durable epoch and request state persist.
	reopened, err := mpminternal.NewDatabaseManager(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var counter int64
	if err := reopened.QueryRowTracked(`SELECT next_epoch FROM activation_epochs WHERE scope='activation'`).Scan(&counter); err != nil {
		t.Fatal(err)
	}
	if counter <= epoch {
		t.Fatalf("epoch counter did not persist: counter=%d used=%d", counter, epoch)
	}
	nextEpoch, err := activationEpochOnNode(reopened)
	if err != nil {
		t.Fatal(err)
	}
	if nextEpoch <= epoch {
		t.Fatalf("next epoch did not advance: %d then %d", epoch, nextEpoch)
	}
	status := activationCall(t, reopened, "status", map[string]interface{}{"receipt": receipt})
	if status["success"] != true || status["state"] != "claimed" {
		t.Fatalf("post-restart status = %+v", status)
	}
}

func activationEpochOnNode(dm mpminternal.CoreDB) (int64, error) {
	var epoch int64
	err := dm.WithTx(func(node mpminternal.DBNode) error {
		var e error
		epoch, e = activationEpoch(node)
		return e
	})
	return epoch, err
}

func seedActivationFixture(t *testing.T, dm mpminternal.CoreDB, project string) {
	t.Helper()
	now := time.Now().Unix()
	if _, err := dm.SQLDB().Exec(`INSERT OR IGNORE INTO projects (id) VALUES (?)`, project); err != nil {
		t.Fatal(err)
	}
	if _, err := dm.SQLDB().Exec(
		`INSERT OR IGNORE INTO agent_orientations
		 (agent_id, project_id, address, is_current, created_at, updated_at, created_by)
		 VALUES ('charlie', ?, 'charlie', 1, ?, ?, 'operator')`,
		project, now, now,
	); err != nil {
		t.Fatal(err)
	}
	// A directly seeded Omega-sent pending message with a deterministic id.
	if _, err := dm.SQLDB().Exec(
		`INSERT OR IGNORE INTO pigeonhole_messages
		 (id, project_id, sender, recipient, subject, body, idempotency_key, created_at)
		 VALUES ('msg-0000000000000001', ?, 'omega', 'charlie', 'trigger', 'body', 'seed-1', ?)`,
		project, now,
	); err != nil {
		t.Fatal(err)
	}
}

func TestActivationRetryAfterEligibilityChange(t *testing.T) {
	dm, messageID := activationFixture(t)
	params := activationParams(messageID, "stable-retry-key")
	first := activationCall(t, dm, "request", params)
	if first["success"] != true || first["duplicate"] != false {
		t.Fatalf("first request = %+v", first)
	}
	receipt, _ := first["receipt"].(string)
	epoch, _ := first["epoch"].(int64)

	// The triggering message is read, so pending eligibility no longer holds.
	read := pigeonToolCall(t, dm, "read", map[string]interface{}{"message_id": messageID, "address": "charlie"})
	if read["success"] != true {
		t.Fatalf("read = %+v", read)
	}
	retry := activationCall(t, dm, "request", params)
	if retry["success"] != true || retry["duplicate"] != true || retry["receipt"] != receipt || retry["epoch"] != epoch {
		t.Fatalf("retry after read = %+v", retry)
	}

	// The target's orientation is withdrawn, so resolution no longer succeeds.
	now := time.Now().Unix()
	if _, err := dm.SQLDB().Exec(
		`UPDATE agent_orientations SET withdrawn_at = ?, withdrawn_by = 'operator'
		  WHERE agent_id = 'charlie' AND project_id = ?`,
		now, activationToolProject,
	); err != nil {
		t.Fatal(err)
	}
	retry = activationCall(t, dm, "request", params)
	if retry["success"] != true || retry["duplicate"] != true || retry["receipt"] != receipt {
		t.Fatalf("retry after orientation change = %+v", retry)
	}

	// A genuinely different binding on the same key is still refused.
	conflict := activationParams(messageID, "stable-retry-key")
	conflict["message_id"] = "msg-0000000000000abc"
	bad := activationCall(t, dm, "request", conflict)
	if bad["success"] != false || bad["reason"] != "idempotency_conflict" {
		t.Fatalf("conflicting retry = %+v", bad)
	}
}

func TestActivationArbitraryTargetsExplicitProvenanceAndIdentity(t *testing.T) {
	targets := []string{"echo", "gamma", "operator"}
	entries := make([]string, 0, len(targets))
	for _, target := range targets {
		ws := t.TempDir()
		entries = append(entries, fmt.Sprintf(
			`%q: {"workspace": %q, "agent": "build", "timeout_seconds": 30, "approved_choices": [{"model": "test/model", "variant": "default", "default": true}]}`,
			target, ws,
		))
	}
	cfgPath := filepath.Join(t.TempDir(), "activation-launch.json")
	if err := os.WriteFile(cfgPath, []byte(`{"targets": {`+strings.Join(entries, ",")+`}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MPM_ACTIVATION_LAUNCH_CONFIG", cfgPath)

	dm := newTestDMForTools(t)
	if _, err := dm.SQLDB().Exec(`INSERT OR IGNORE INTO projects (id) VALUES (?)`, activationToolProject); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	for _, target := range append(append([]string{}, targets...), "zeta") {
		if _, err := dm.SQLDB().Exec(
			`INSERT OR IGNORE INTO agent_orientations
			 (agent_id, project_id, address, is_current, created_at, updated_at, created_by)
			 VALUES (?, ?, ?, 1, ?, ?, 'operator')`,
			target, activationToolProject, target, now, now,
		); err != nil {
			t.Fatal(err)
		}
	}
	messages := map[string]string{}
	sendTo := func(target, key string) string {
		t.Helper()
		send := pigeonToolCall(t, dm, "send", map[string]interface{}{
			"project_id": activationToolProject, "sender": "omega", "recipient": target,
			"subject": "activation " + target, "body": "please review", "idempotency_key": key,
		})
		id, _ := send["message_id"].(string)
		if !strings.HasPrefix(id, "msg-") {
			t.Fatalf("message id for %s = %q", target, id)
		}
		return id
	}
	for _, target := range targets {
		messages[target] = sendTo(target, "omega-trigger-"+target)
	}
	messages["zeta"] = sendTo("zeta", "omega-trigger-zeta")

	// Arbitrary labels including `operator` are ordinary targets with exact
	// message provenance, idempotency and resolved selection.
	for _, target := range targets {
		params := map[string]interface{}{
			"project_id": activationToolProject, "target": target, "message_id": messages[target],
			"reason": "provenance review", "idempotency_key": "act-" + target,
		}
		out := activationCall(t, dm, "request", params)
		if out["success"] != true || out["target"] != target || out["state"] != "queued" ||
			out["selected_model"] != "test/model" || out["selected_variant"] != "default" {
			t.Fatalf("%s request = %+v", target, out)
		}
		retry := activationCall(t, dm, "request", params)
		if retry["success"] != true || retry["duplicate"] != true || retry["receipt"] != out["receipt"] {
			t.Fatalf("%s idempotent retry = %+v", target, retry)
		}
	}
	// A message addressed to one target cannot activate another target.
	cross := map[string]interface{}{
		"project_id": activationToolProject, "target": "echo", "message_id": messages["gamma"],
		"reason": "cross-target", "idempotency_key": "act-cross-target",
	}
	if out := activationCall(t, dm, "request", cross); out["success"] != false || out["reason"] != "message_binding_mismatch" {
		t.Fatalf("cross-target provenance = %+v", out)
	}
	// Registered but unconfigured/unapproved target fails closed.
	zeta := map[string]interface{}{
		"project_id": activationToolProject, "target": "zeta", "message_id": messages["zeta"],
		"reason": "unconfigured", "idempotency_key": "act-unconfigured-zeta",
	}
	if out := activationCall(t, dm, "request", zeta); out["success"] != false || out["reason"] != "target_not_allowed" {
		t.Fatalf("unconfigured zeta request = %+v", out)
	}
	// Malformed and reserved labels are refused at the input boundary; a
	// case-only alias does not resolve to a differently-cased exact identity.
	for _, bad := range []string{"bad target", "-echo", "echo/1", "omega", "Omega", "OMEGA", "oMeGa", strings.Repeat("x", 65)} {
		params := map[string]interface{}{
			"project_id": activationToolProject, "target": bad, "message_id": messages["echo"],
			"reason": "bad label", "idempotency_key": "act-bad-" + bad,
		}
		if out := activationCall(t, dm, "request", params); out["success"] != false || out["reason"] != "invalid_input" {
			t.Fatalf("malformed/reserved target %q = %+v", bad, out)
		}
	}
	alias := map[string]interface{}{
		"project_id": activationToolProject, "target": "Echo", "message_id": messages["echo"],
		"reason": "alias", "idempotency_key": "act-case-alias",
	}
	if out := activationCall(t, dm, "request", alias); out["success"] != false || out["reason"] != "unavailable" {
		t.Fatalf("case-only alias request = %+v", out)
	}
	var rows int
	if err := dm.QueryRowTracked(`SELECT COUNT(*) FROM activation_requests`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != len(targets) {
		t.Fatalf("accepted request rows = %d, want %d", rows, len(targets))
	}
}
