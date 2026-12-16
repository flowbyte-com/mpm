package internal

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	oc "github.com/flowbyte-com/mpm-core/opencode"
)

// writeOccupancyProbeScript installs a controlled subprocess that stands in
// for the OpenCode runtime. The production Inspector and subprocess path are
// still exercised: only the runtime's session.list output is controlled.
func writeOccupancyProbeScript(t *testing.T, sessionListAction string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fake-opencode")
	script := "#!/bin/sh\ncase \"$*\" in\n  *\"session.list\"*) " +
		sessionListAction + " ;;\nesac\nexit 2\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

func occupancyProbeInspector(t *testing.T, bin string, timeout time.Duration) *oc.Inspector {
	t.Helper()
	inspector, err := oc.NewInspector(bin, t.TempDir(), timeout)
	if err != nil {
		t.Fatalf("NewInspector: %v", err)
	}
	return inspector
}

func occupancyReconcileWithProbe(t *testing.T, dm CoreDB, receipt string, probe OccupancySessionProbe) (map[string]interface{}, error) {
	t.Helper()
	return ReconcileActivationOccupancy(dm, map[string]interface{}{
		"project_id": orientProjA, "receipt": receipt, "reason": "stale evidence test",
	}, probe)
}

func TestOpenCodeOccupancyProbeVerifiedEvidence(t *testing.T) {
	cases := []struct {
		name        string
		sessionList string
		wantCode    string
		wantState   string
		wantRelease bool
	}{
		{
			name:        "active_empty_outcome",
			sessionList: `echo '{"data":[{"id":"ses_probe_1","outcome":""}]}'; exit 0`,
			wantCode:    "occupancy_active",
			wantState:   "occupied",
		},
		{
			name:        "active_missing_outcome_field",
			sessionList: `echo '{"data":[{"id":"ses_probe_1"}]}'; exit 0`,
			wantCode:    "occupancy_active",
			wantState:   "occupied",
		},
		{
			name:        "ended_succeeded",
			sessionList: `echo '{"data":[{"id":"ses_probe_1","outcome":"succeeded"}]}'; exit 0`,
			wantState:   "stale_released",
			wantRelease: true,
		},
		{
			name:        "ended_failed",
			sessionList: `echo '{"data":[{"id":"ses_probe_1","outcome":"failed"}]}'; exit 0`,
			wantState:   "stale_released",
			wantRelease: true,
		},
		{
			name:        "absent_explicit_empty_data",
			sessionList: `echo '{"data":[]}'; exit 0`,
			wantState:   "stale_released",
			wantRelease: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, dm := occFixture(t)
			reg := occMustRegister(t, dm, occParams(orientProjA, "alpha", "runtime", "ses_probe_1", "probe-key-"+tc.name))
			receipt, _ := reg["receipt"].(string)
			bin := writeOccupancyProbeScript(t, tc.sessionList)
			probe := OpenCodeOccupancySessionProbe(occupancyProbeInspector(t, bin, time.Second))

			out, err := occupancyReconcileWithProbe(t, dm, receipt, probe)
			if tc.wantRelease {
				if err != nil || out["state"] != tc.wantState || out["duplicate"] != false {
					t.Fatalf("reconcile = %+v err=%v", out, err)
				}
			} else {
				occRefusalCode(t, err, tc.wantCode)
			}

			status, serr := ActivationOccupancyStatus(dm, map[string]interface{}{
				"project_id": orientProjA, "receipt": receipt,
			})
			if serr != nil || status["state"] != tc.wantState {
				t.Fatalf("post-reconcile status = %+v err=%v, want state %q", status, serr, tc.wantState)
			}
		})
	}
}

func TestOpenCodeOccupancyProbeAmbiguousAndFailureEvidence(t *testing.T) {
	cases := []struct {
		name        string
		sessionList string
		timeout     time.Duration
	}{
		{name: "malformed_json", sessionList: `echo 'not-json'; exit 0`},
		{name: "missing_data_field", sessionList: `echo '{}'; exit 0`},
		{name: "null_data_field", sessionList: `echo '{"data":null}'; exit 0`},
		{name: "wrong_data_shape", sessionList: `echo '{"data":{}}'; exit 0`},
		{
			name:        "duplicate_matching_entry",
			sessionList: `echo '{"data":[{"id":"ses_probe_1","outcome":"succeeded"},{"id":"ses_probe_1","outcome":"failed"}]}'; exit 0`,
		},
		{
			name:        "unrecognised_outcome",
			sessionList: `echo '{"data":[{"id":"ses_probe_1","outcome":"cancelled"}]}'; exit 0`,
		},
		{name: "command_failure", sessionList: `echo 'runtime down' >&2; exit 1`},
		{
			name:        "read_timeout",
			sessionList: `sleep 2; echo '{"data":[]}'; exit 0`,
			timeout:     150 * time.Millisecond,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, dm := occFixture(t)
			reg := occMustRegister(t, dm, occParams(orientProjA, "alpha", "runtime", "ses_probe_1", "probe-key-"+tc.name))
			receipt, _ := reg["receipt"].(string)
			timeout := tc.timeout
			if timeout <= 0 {
				timeout = time.Second
			}
			bin := writeOccupancyProbeScript(t, tc.sessionList)
			probe := OpenCodeOccupancySessionProbe(occupancyProbeInspector(t, bin, timeout))

			_, err := occupancyReconcileWithProbe(t, dm, receipt, probe)
			occRefusalCode(t, err, "occupancy_unknown")

			status, serr := ActivationOccupancyStatus(dm, map[string]interface{}{
				"project_id": orientProjA, "receipt": receipt,
			})
			if serr != nil || status["state"] != "occupied" {
				t.Fatalf("unknown evidence changed state: %+v err=%v", status, serr)
			}
		})
	}

	t.Run("start_failure", func(t *testing.T) {
		_, dm := occFixture(t)
		reg := occMustRegister(t, dm, occParams(orientProjA, "alpha", "runtime", "ses_probe_1", "probe-key-start"))
		receipt, _ := reg["receipt"].(string)
		bin := filepath.Join(t.TempDir(), "does-not-exist")
		probe := OpenCodeOccupancySessionProbe(occupancyProbeInspector(t, bin, time.Second))
		_, err := occupancyReconcileWithProbe(t, dm, receipt, probe)
		occRefusalCode(t, err, "occupancy_unknown")
	})
}

func TestOpenCodeOccupancyProbeExactIdentityAndReuse(t *testing.T) {
	// The probe is given the exact project/owner/native-session identity
	// recorded in the durable row, never caller fields supplied alongside
	// the reconciliation request.
	t.Run("exact_row_identity_only", func(t *testing.T) {
		_, dm := occFixture(t)
		reg := occMustRegister(t, dm, occParams(orientProjA, "alpha", "runtime", "ses_exact_1", "probe-key-exact"))
		receipt, _ := reg["receipt"].(string)
		var gotProject, gotOwner, gotSession string
		probe := func(project, owner, session string) (OccupancySessionState, error) {
			gotProject, gotOwner, gotSession = project, owner, session
			return OccupancySessionAbsent, nil
		}
		out, err := ReconcileActivationOccupancy(dm, map[string]interface{}{
			"project_id": orientProjA, "receipt": receipt, "reason": "exact",
			"owner": "forged", "native_session_id": "ses_forged",
		}, probe)
		if err != nil || out["state"] != "stale_released" {
			t.Fatalf("reconcile = %+v err=%v", out, err)
		}
		if gotProject != orientProjA || gotOwner != "runtime" || gotSession != "ses_exact_1" {
			t.Fatalf("probe identity = (%q,%q,%q), want exact row values", gotProject, gotOwner, gotSession)
		}
	})

	// A reused session id must be observed through its CURRENT report, and
	// the old released receipt must never be probed or rewritten again.
	t.Run("session_reuse_after_release", func(t *testing.T) {
		_, dm := occFixture(t)
		first := occMustRegister(t, dm, occParams(orientProjA, "alpha", "runtime", "ses_reuse", "probe-key-reuse-1"))
		oldReceipt, _ := first["receipt"].(string)
		oldEpoch, _ := first["epoch"].(int64)

		bin := writeOccupancyProbeScript(t, `cat "`+writeTempResponse(t, `{"data":[{"id":"ses_reuse","outcome":"succeeded"}]}`)+`"; exit 0`)
		probe := OpenCodeOccupancySessionProbe(occupancyProbeInspector(t, bin, time.Second))
		out, err := occupancyReconcileWithProbe(t, dm, oldReceipt, probe)
		if err != nil || out["state"] != "stale_released" {
			t.Fatalf("first release = %+v err=%v", out, err)
		}

		// Re-registering the same address and even the same native session id
		// is a NEW occupancy with a new receipt and a higher epoch.
		second := occMustRegister(t, dm, occParams(orientProjA, "alpha", "runtime", "ses_reuse", "probe-key-reuse-2"))
		newReceipt, _ := second["receipt"].(string)
		newEpoch, _ := second["epoch"].(int64)
		if newReceipt == oldReceipt || newEpoch <= oldEpoch {
			t.Fatalf("re-registration did not advance identity: old=(%s,%d) new=(%s,%d)",
				oldReceipt, oldEpoch, newReceipt, newEpoch)
		}

		// The reused session is now actively running: the new occupancy must
		// block rather than release.
		activeBin := writeOccupancyProbeScript(t, `echo '{"data":[{"id":"ses_reuse","outcome":""}]}'; exit 0`)
		activeProbe := OpenCodeOccupancySessionProbe(occupancyProbeInspector(t, activeBin, time.Second))
		_, err = occupancyReconcileWithProbe(t, dm, newReceipt, activeProbe)
		occRefusalCode(t, err, "occupancy_active")

		// Reconciling the old receipt is an idempotent replay: the probe is
		// not called and the new occupancy is untouched.
		calls := 0
		countingProbe := func(string, string, string) (OccupancySessionState, error) {
			calls++
			return OccupancySessionAbsent, nil
		}
		replay, err := occupancyReconcileWithProbe(t, dm, oldReceipt, countingProbe)
		if err != nil || replay["state"] != "stale_released" || replay["duplicate"] != true {
			t.Fatalf("old receipt replay = %+v err=%v", replay, err)
		}
		if calls != 0 {
			t.Fatalf("old receipt replay called probe %d times", calls)
		}
		status, serr := ActivationOccupancyStatus(dm, map[string]interface{}{
			"project_id": orientProjA, "receipt": newReceipt,
		})
		if serr != nil || status["state"] != "occupied" {
			t.Fatalf("new occupancy changed by old replay: %+v err=%v", status, serr)
		}
	})
}

func TestOpenCodeOccupancyProbeRefusesMissingIdentity(t *testing.T) {
	probe := OpenCodeOccupancySessionProbe(nil)
	if state, err := probe("cpj-bbbbbbbbbbbbbbbb", "runtime", "ses_x"); err == nil || state != OccupancySessionUnknown {
		t.Fatalf("nil inspector probe = (%q,%v), want unknown/error", state, err)
	}
	if _, err := probe("", "runtime", "ses_x"); err == nil {
		t.Fatal("empty project must fail closed")
	}
	if _, err := probe("cpj-bbbbbbbbbbbbbbbb", "", "ses_x"); err == nil {
		t.Fatal("empty owner must fail closed")
	}
	if _, err := probe("cpj-bbbbbbbbbbbbbbbb", "runtime", "   "); err == nil {
		t.Fatal("empty session id must fail closed")
	}

	// A mismatched state id from a custom inspector is not identity-verified
	// evidence and must not release.
	bad := probeInspectorFunc(func(context.Context, string) (*oc.SessionState, error) {
		return &oc.SessionState{ID: "ses_other", Outcome: "succeeded"}, nil
	})
	got, err := OpenCodeOccupancySessionProbe(bad)("cpj-bbbbbbbbbbbbbbbb", "runtime", "ses_x")
	if err == nil || got != OccupancySessionUnknown {
		t.Fatalf("mismatched inspector identity = (%q,%v), want unknown/error", got, err)
	}
}

type probeInspectorFunc func(context.Context, string) (*oc.SessionState, error)

func (f probeInspectorFunc) Inspect(ctx context.Context, sessionID string) (*oc.SessionState, error) {
	return f(ctx, sessionID)
}

func writeTempResponse(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "session-list.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
