package internal

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

const activationIdentityProject = "cpj-1212121212121212"

func seedActivationIdentityRow(t *testing.T, dm *DatabaseManager, reqID, attID, target, session, owner, reqState, attState string, claimEpoch int64) {
	t.Helper()
	if _, err := dm.SQLDB().Exec(`INSERT OR IGNORE INTO projects (id) VALUES (?)`, activationIdentityProject); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if _, err := dm.SQLDB().Exec(
		`INSERT INTO activation_requests
		 (id, project_id, requester, target, message_id, reason, idempotency_key, state, epoch, created_at)
		 VALUES (?, ?, 'omega', ?, ?, 'commission', ?, ?, 5, ?)`,
		reqID, activationIdentityProject, target,
		"msg-"+strings.TrimPrefix(reqID, "req-"), "idem-"+reqID, reqState, now,
	); err != nil {
		t.Fatalf("seed activation request: %v", err)
	}
	if _, err := dm.SQLDB().Exec(
		`INSERT INTO activation_attempts
		 (id, request_id, attempt, claim_epoch, owner, native_session_id, state, created_at)
		 VALUES (?, ?, 1, ?, ?, ?, ?, ?)`,
		attID, reqID, claimEpoch, owner, session, attState, now,
	); err != nil {
		t.Fatalf("seed activation attempt: %v", err)
	}
}

func clearActivationIdentityEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"MPM_PROVENANCE_FRAMEWORK_SESSION_ID", "MPM_SESSION_ID"} {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}
}

func TestWakeActivationCorrelationMatchedManualAndUnverified(t *testing.T) {
	clearActivationIdentityEnv(t)
	dm := NewTestLocalOnlyDM(t)
	session := "ses_mpm_activation_session_0001"
	seedActivationIdentityRow(t, dm, "req-00000000000000a1", "att-00000000000000a1",
		"charlie", session, ActivationSchedulerOwner, "running", "running", 5)

	// Manual session with its own host identity sees none.
	t.Setenv("MPM_PROVENANCE_FRAMEWORK_SESSION_ID", "ses_manual_other_0001")
	manual, err := dm.GatherWakeContextReadOnly()
	if err != nil {
		t.Fatal(err)
	}
	if manual.Activation.Status != "none" || len(manual.Activation.Requests) != 0 ||
		manual.Activation.NativeSessionID != "ses_manual_other_0001" {
		t.Fatalf("manual activation correlation = %+v", manual.Activation)
	}
	rendered := formatWakeContext(manual)
	if !strings.Contains(rendered, "**Activation:** none") {
		t.Fatalf("manual session prose lacks none marker: %s", rendered)
	}

	// MPM_SESSION_ID alone is never used for activation correlation.
	clearActivationIdentityEnv(t)
	t.Setenv("MPM_SESSION_ID", session)
	noHost, err := dm.GatherWakeContextReadOnly()
	if err != nil {
		t.Fatal(err)
	}
	if noHost.Activation.Status != "unverified" {
		t.Fatalf("MPM_SESSION_ID falsely correlated activation: %+v", noHost.Activation)
	}

	// Trusted host-supplied framework session id matches the scheduler-owned
	// attempt row and yields exact receipt/attempt/message/epoch identity.
	t.Setenv("MPM_PROVENANCE_FRAMEWORK_SESSION_ID", session)
	matched, err := dm.GatherWakeContextReadOnly()
	if err != nil {
		t.Fatal(err)
	}
	a := matched.Activation
	if a.Status != "matched" || a.Owner != ActivationSchedulerOwner ||
		a.ProjectID != activationIdentityProject || a.Target != "charlie" ||
		a.NativeSessionID != session || len(a.Requests) != 1 || a.RequestsTruncated {
		t.Fatalf("matched activation correlation = %+v", a)
	}
	r := a.Requests[0]
	if r.Receipt != "req-00000000000000a1" || r.AttemptID != "att-00000000000000a1" ||
		r.MessageID != "msg-00000000000000a1" || r.Owner != ActivationSchedulerOwner ||
		r.Epoch != 5 || r.RequestState != "running" || r.AttemptState != "running" {
		t.Fatalf("matched request correlation = %+v", r)
	}
	prose := formatWakeContext(matched)
	if !strings.Contains(prose, "**Activation:** scheduler-launched by mpm-scheduler") ||
		!strings.Contains(prose, "request=req-00000000000000a1") ||
		!strings.Contains(prose, "attempt=att-00000000000000a1") {
		t.Fatalf("matched prose missing trusted correlation: %s", prose)
	}

	// The field is always present on the wire and carries no request body.
	raw, err := json.Marshal(matched)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc["activation"]; !ok {
		t.Fatal("activation field omitted from wake JSON")
	}
	if strings.Contains(string(raw), "commission") {
		t.Fatal("wake activation payload leaked request reason/body text")
	}
}

func TestWakeActivationCorrelationAmbiguousAndBrokenFailsClosed(t *testing.T) {
	clearActivationIdentityEnv(t)
	dm := NewTestLocalOnlyDM(t)
	session := "ses_mpm_activation_session_0002"
	// Same host session id on two different targets is ambiguous.
	seedActivationIdentityRow(t, dm, "req-00000000000000b1", "att-00000000000000b1",
		"charlie", session, ActivationSchedulerOwner, "running", "running", 6)
	seedActivationIdentityRow(t, dm, "req-00000000000000b2", "att-00000000000000b2",
		"alpha", session, ActivationSchedulerOwner, "running", "running", 6)
	t.Setenv("MPM_PROVENANCE_FRAMEWORK_SESSION_ID", session)
	data, err := dm.GatherWakeContextReadOnly()
	if err != nil {
		t.Fatal(err)
	}
	if data.Activation.Status != "ambiguous" || len(data.Activation.Requests) != 0 {
		t.Fatalf("ambiguous correlation = %+v", data.Activation)
	}
	if prose := formatWakeContext(data); !strings.Contains(prose, "**Activation:** ambiguous") {
		t.Fatalf("ambiguous prose = %s", prose)
	}

	// Non-scheduler owner is never treated as trusted scheduler launch.
	session2 := "ses_manual_owner_0002"
	seedActivationIdentityRow(t, dm, "req-00000000000000b3", "att-00000000000000b3",
		"charlie", session2, "manual", "running", "running", 6)
	t.Setenv("MPM_PROVENANCE_FRAMEWORK_SESSION_ID", session2)
	data2, err := dm.GatherWakeContextReadOnly()
	if err != nil {
		t.Fatal(err)
	}
	if data2.Activation.Status != "ambiguous" || len(data2.Activation.Requests) != 0 {
		t.Fatalf("manual-owned attempt falsely matched scheduler: %+v", data2.Activation)
	}
}
