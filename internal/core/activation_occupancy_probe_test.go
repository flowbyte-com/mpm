package internal

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	oc "github.com/flowbyte-com/mpm-core/opencode"
)

// writeOccupancyProbeScript installs a controlled subprocess that stands in
// for the OpenCode runtime. The production Inspector and subprocess path are
// still exercised: only the runtime's session.get response is controlled.
func writeOccupancyProbeScript(t *testing.T, sessionGetAction string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fake-opencode")
	script := "#!/bin/sh\ncase \"$*\" in\n  *\"session.get\"*) " +
		sessionGetAction + " ;;\nesac\nexit 2\n"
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

func writeOccupancyProbeLogScript(t *testing.T, path, label, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"" + label + " $*\" >> \"$OCCUPANCY_PROBE_CALL_LOG\"\n" +
		body
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestDefaultOccupancySessionProbeUsesVerifiedUserCLIAndNeverPATHDesktop(t *testing.T) {
	home := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "probe-calls.log")
	t.Setenv("HOME", home)
	t.Setenv("MPM_OPENCODE_BIN", "")
	t.Setenv("MPM_WORKSPACE", t.TempDir())
	t.Setenv("OCCUPANCY_PROBE_CALL_LOG", logPath)

	canonical := filepath.Join(home, ".opencode", "bin", "opencode")
	writeOccupancyProbeLogScript(t, canonical, "canonical-cli",
		"case \"$*\" in\n"+
			"  *\"session.get\"*) printf '%s\\n' '{\"data\":{\"id\":\"ses_probe_1\",\"outcome\":\"succeeded\",\"time\":{\"created\":100,\"updated\":200,\"busy\":120,\"idle\":150}}}'; exit 0;;\n"+
			"esac\n"+
			"exit 2\n")
	desktopDir := t.TempDir()
	writeOccupancyProbeLogScript(t, filepath.Join(desktopDir, "opencode"), "desktop",
		"exit 97\n")
	t.Setenv("PATH", desktopDir+":/usr/bin:/bin")

	state, err := DefaultOccupancySessionProbe()(orientProjA, "runtime", "ses_probe_1")
	if err != nil || state != OccupancySessionEnded {
		t.Fatalf("probe state=%q err=%v, want ended", state, err)
	}
	callsBytes, _ := os.ReadFile(logPath)
	calls := string(callsBytes)
	if strings.Contains(calls, "desktop") {
		t.Fatalf("desktop launcher invoked by scheduler probe:\n%s", calls)
	}
	if !strings.Contains(calls, "canonical-cli") || !strings.Contains(calls, "session.get") {
		t.Fatalf("canonical CLI did not receive exact session.get:\n%s", calls)
	}
}

func TestDefaultOccupancySessionProbeMissingCLIWithPATHDesktopIsUnknown(t *testing.T) {
	home := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "probe-calls.log")
	t.Setenv("HOME", home)
	t.Setenv("MPM_OPENCODE_BIN", "")
	t.Setenv("MPM_WORKSPACE", t.TempDir())
	t.Setenv("OCCUPANCY_PROBE_CALL_LOG", logPath)
	desktopDir := t.TempDir()
	writeOccupancyProbeLogScript(t, filepath.Join(desktopDir, "opencode"), "desktop",
		"exit 97\n")
	t.Setenv("PATH", desktopDir+":/usr/bin:/bin")

	state, err := DefaultOccupancySessionProbe()(orientProjA, "runtime", "ses_probe_1")
	if err == nil || state != OccupancySessionUnknown {
		t.Fatalf("probe state=%q err=%v, want unknown with error", state, err)
	}
	if calls, _ := os.ReadFile(logPath); len(calls) != 0 {
		t.Fatalf("missing CLI probe invoked a binary:\n%s", calls)
	}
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
		sessionGet  string
		wantCode    string
		wantState   string
		wantRelease bool
	}{
		{
			// A persisted historical terminal outcome is NOT ended while an
			// open busy epoch (busy > idle) exists: active/resumed session.
			name:       "active_busy_gt_idle_with_historical_terminal",
			sessionGet: `echo '{"data":{"id":"ses_probe_1","outcome":"succeeded","time":{"created":100,"updated":200,"busy":150,"idle":120}}}'; exit 0`,
			wantCode:   "occupancy_active",
			wantState:  "occupied",
		},
		{
			name:       "active_busy_without_idle",
			sessionGet: `echo '{"data":{"id":"ses_probe_1","outcome":"succeeded","time":{"created":100,"updated":200,"busy":150}}}'; exit 0`,
			wantCode:   "occupancy_active",
			wantState:  "occupied",
		},
		{
			name:        "ended_succeeded",
			sessionGet:  `echo '{"data":{"id":"ses_probe_1","outcome":"succeeded","time":{"created":100,"updated":200,"busy":120,"idle":150}}}'; exit 0`,
			wantState:   "stale_released",
			wantRelease: true,
		},
		{
			name:        "ended_failed",
			sessionGet:  `echo '{"data":{"id":"ses_probe_1","outcome":"failed","time":{"created":100,"updated":200,"busy":120,"idle":150}}}'; exit 0`,
			wantState:   "stale_released",
			wantRelease: true,
		},
		{
			name:        "ended_interrupted",
			sessionGet:  `echo '{"data":{"id":"ses_probe_1","outcome":"interrupted","time":{"created":100,"updated":200,"busy":120,"idle":150}}}'; exit 0`,
			wantState:   "stale_released",
			wantRelease: true,
		},
		{
			name:        "ended_legacy_no_busy",
			sessionGet:  `echo '{"data":{"id":"ses_probe_1","outcome":"succeeded","time":{"created":100,"updated":200,"idle":150}}}'; exit 0`,
			wantState:   "stale_released",
			wantRelease: true,
		},
		{
			name:        "absent_exact_session_not_found",
			sessionGet:  `echo '{"_tag":"SessionNotFoundError","sessionID":"ses_probe_1","message":"Session not found: ses_probe_1"}'; exit 1`,
			wantState:   "stale_released",
			wantRelease: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, dm := occFixture(t)
			reg := occMustRegister(t, dm, occParams(orientProjA, "alpha", "runtime", "ses_probe_1", "probe-key-"+tc.name))
			receipt, _ := reg["receipt"].(string)
			bin := writeOccupancyProbeScript(t, tc.sessionGet)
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
		name       string
		sessionGet string
		timeout    time.Duration
	}{
		{name: "malformed_json", sessionGet: `echo 'not-json'; exit 0`},
		{name: "missing_data_field", sessionGet: `echo '{}'; exit 0`},
		{name: "null_data_field", sessionGet: `echo '{"data":null}'; exit 0`},
		{name: "wrong_data_shape", sessionGet: `echo '{"data":[]}'; exit 0`},
		{
			name:       "mismatched_session_id",
			sessionGet: `echo '{"data":{"id":"ses_other","outcome":"succeeded","time":{"created":100,"updated":200,"busy":120,"idle":150}}}'; exit 0`,
		},
		{
			name:       "missing_time_metadata",
			sessionGet: `echo '{"data":{"id":"ses_probe_1","outcome":"succeeded"}}'; exit 0`,
		},
		{
			name:       "incomplete_time_metadata",
			sessionGet: `echo '{"data":{"id":"ses_probe_1","outcome":"succeeded","time":{"created":0,"updated":0,"idle":150}}}'; exit 0`,
		},
		{
			name:       "missing_outcome_with_closed_idle",
			sessionGet: `echo '{"data":{"id":"ses_probe_1","time":{"created":100,"updated":200,"busy":120,"idle":150}}}'; exit 0`,
		},
		{
			name:       "unrecognised_outcome",
			sessionGet: `echo '{"data":{"id":"ses_probe_1","outcome":"cancelled","time":{"created":100,"updated":200,"busy":120,"idle":150}}}'; exit 0`,
		},
		{
			name:       "no_idle_transition",
			sessionGet: `echo '{"data":{"id":"ses_probe_1","outcome":"succeeded","time":{"created":100,"updated":200}}}'; exit 0`,
		},
		{
			name:       "not_found_wrong_session_id",
			sessionGet: `echo '{"_tag":"SessionNotFoundError","sessionID":"ses_other","message":"Session not found: ses_other"}'; exit 1`,
		},
		{
			name:       "not_found_missing_message",
			sessionGet: `echo '{"_tag":"SessionNotFoundError","sessionID":"ses_probe_1","message":""}'; exit 1`,
		},
		{
			name:       "not_found_wrong_tag",
			sessionGet: `echo '{"_tag":"InvalidRequestError","sessionID":"ses_probe_1","message":"bad"}'; exit 1`,
		},
		{
			name:       "not_found_trailing_data",
			sessionGet: `echo '{"_tag":"SessionNotFoundError","sessionID":"ses_probe_1","message":"Session not found"}{"extra":1}'; exit 1`,
		},
		{
			name:       "not_found_extra_field",
			sessionGet: `echo '{"_tag":"SessionNotFoundError","sessionID":"ses_probe_1","message":"Session not found","extra":true}'; exit 1`,
		},
		{name: "command_failure", sessionGet: `echo 'runtime down' >&2; exit 1`},
		{
			name:       "read_timeout",
			sessionGet: `sleep 2; echo '{"data":{"id":"ses_probe_1","outcome":"succeeded","time":{"created":100,"updated":200,"busy":120,"idle":150}}}'; exit 0`,
			timeout:    150 * time.Millisecond,
		},
		{
			name:       "not_found_then_timeout",
			sessionGet: `echo '{"_tag":"SessionNotFoundError","sessionID":"ses_probe_1","message":"Session not found: ses_probe_1"}'; sleep 2; exit 1`,
			timeout:    150 * time.Millisecond,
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
			bin := writeOccupancyProbeScript(t, tc.sessionGet)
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

	// Reproduce the old false-absence failure: session.list's first page
	// omits the target (it is on a later page), while the exact session.get
	// reports the target as actively busy. The corrected probe must use the
	// exact lookup and preserve occupancy instead of releasing as absent.
	t.Run("old_false_absence_target_on_later_page", func(t *testing.T) {
		_, dm := occFixture(t)
		reg := occMustRegister(t, dm, occParams(orientProjA, "alpha", "runtime", "ses_probe_1", "probe-key-later-page"))
		receipt, _ := reg["receipt"].(string)
		bin := filepath.Join(t.TempDir(), "fake-opencode")
		script := `#!/bin/sh
case "$*" in
  *"session.list"*)
    echo '{"data":[{"id":"ses_other","outcome":"succeeded","time":{"created":100,"updated":200,"busy":120,"idle":150}}],"cursor":{"previous":null,"next":null}}'
    exit 0;;
  *"session.get"*)
    echo '{"data":{"id":"ses_probe_1","outcome":"succeeded","time":{"created":100,"updated":200,"busy":150,"idle":120}}}'
    exit 0;;
esac
exit 2
`
		if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		probe := OpenCodeOccupancySessionProbe(occupancyProbeInspector(t, bin, time.Second))
		_, err := occupancyReconcileWithProbe(t, dm, receipt, probe)
		occRefusalCode(t, err, "occupancy_active")
		status, serr := ActivationOccupancyStatus(dm, map[string]interface{}{
			"project_id": orientProjA, "receipt": receipt,
		})
		if serr != nil || status["state"] != "occupied" {
			t.Fatalf("old false-absence failure: status=%+v err=%v", status, serr)
		}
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

		response := writeTempResponse(t, `{"data":{"id":"ses_reuse","outcome":"succeeded","time":{"created":100,"updated":200,"busy":120,"idle":150}}}`)
		bin := writeOccupancyProbeScript(t, `cat "`+response+`"; exit 0`)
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

		// The reused session is active again: persisted historical terminal
		// outcome remains, but busy > idle proves an open busy epoch. It must
		// block rather than release.
		if err := os.WriteFile(response, []byte(`{"data":{"id":"ses_reuse","outcome":"succeeded","time":{"created":100,"updated":300,"busy":250,"idle":150}}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err = occupancyReconcileWithProbe(t, dm, newReceipt, probe)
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
	bad := probeGetSessionFunc(func(context.Context, string) (*oc.SessionState, error) {
		return &oc.SessionState{
			ID:      "ses_other",
			Outcome: "succeeded",
			Time:    &oc.SessionTime{Created: 100, Updated: 200, Idle: int64Ptr(150)},
		}, nil
	})
	got, err := OpenCodeOccupancySessionProbe(bad)("cpj-bbbbbbbbbbbbbbbb", "runtime", "ses_x")
	if err == nil || got != OccupancySessionUnknown {
		t.Fatalf("mismatched inspector identity = (%q,%v), want unknown/error", got, err)
	}
}

type probeGetSessionFunc func(context.Context, string) (*oc.SessionState, error)

func (f probeGetSessionFunc) GetSession(ctx context.Context, sessionID string) (*oc.SessionState, error) {
	return f(ctx, sessionID)
}

func int64Ptr(v int64) *int64 { return &v }

func writeTempResponse(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "session-get.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
