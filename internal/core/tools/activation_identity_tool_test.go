package tools

import (
	"os"
	"strings"
	"testing"
	"time"

	mpminternal "github.com/flowbyte-com/mpm-core"
)

func TestReadWakeContextExposesTypedActivationCorrelation(t *testing.T) {
	for _, k := range []string{"MPM_PROVENANCE_FRAMEWORK_SESSION_ID", "MPM_SESSION_ID"} {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}
	dm := newTestDMForTools(t)
	project := "cpj-6767676767676767"
	session := "ses_mpm_tool_activation_0001"
	now := time.Now().Unix()
	if _, err := dm.SQLDB().Exec(`INSERT INTO projects (id) VALUES (?)`, project); err != nil {
		t.Fatal(err)
	}
	if _, err := dm.SQLDB().Exec(
		`INSERT INTO activation_requests
		 (id, project_id, requester, target, message_id, reason, idempotency_key, state, epoch, created_at)
		 VALUES ('req-00000000000000d1', ?, 'omega', 'charlie', 'msg-00000000000000d1',
		         'commission', 'activation-identity-tool-key', 'succeeded', 7, ?)`,
		project, now,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := dm.SQLDB().Exec(
		`INSERT INTO activation_attempts
		 (id, request_id, attempt, claim_epoch, owner, native_session_id, state, created_at)
		 VALUES ('att-00000000000000d1', 'req-00000000000000d1', 1, 7, ?, ?, 'succeeded', ?)`,
		mpminternal.ActivationSchedulerOwner, session, now,
	); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MPM_PROVENANCE_FRAMEWORK_SESSION_ID", session)
	raw, err := handleMpmContext(dm, mpminternal.ActiveContext{}, map[string]interface{}{
		"action": "read_wake_context", "params": map[string]interface{}{},
	})
	if err != nil {
		t.Fatalf("read_wake_context: %v", err)
	}
	result, ok := raw.(map[string]interface{})
	if !ok {
		t.Fatalf("read_wake_context result = %T", raw)
	}
	act, ok := result["activation"].(mpminternal.WakeContextActivation)
	if !ok {
		t.Fatalf("activation field = %T (%v)", result["activation"], result["activation"])
	}
	if act.Status != "matched" || act.NativeSessionID != session || act.ProjectID != project ||
		act.Target != "charlie" || len(act.Requests) != 1 ||
		act.Requests[0].Receipt != "req-00000000000000d1" ||
		act.Requests[0].AttemptID != "att-00000000000000d1" ||
		act.Requests[0].Epoch != 7 || act.Requests[0].RequestState != "succeeded" {
		t.Fatalf("typed activation correlation = %+v", act)
	}

	// System-prompt prose is derived from the same trusted correlation.
	proseRaw, err := handleMpmContext(dm, mpminternal.ActiveContext{}, map[string]interface{}{
		"action": "read_wake_context", "params": map[string]interface{}{"format": "system-prompt"},
	})
	if err != nil {
		t.Fatalf("read_wake_context system-prompt: %v", err)
	}
	prose, _ := proseRaw.(map[string]interface{})
	got, _ := prose["content"].(string)
	if !strings.Contains(got, "**Activation:** scheduler-launched by mpm-scheduler") ||
		!strings.Contains(got, "request=req-00000000000000d1") {
		t.Fatalf("system-prompt lacks activation correlation: %s", got)
	}
}
