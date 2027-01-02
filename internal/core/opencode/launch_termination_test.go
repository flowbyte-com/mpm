package opencode

// Regression coverage for #379 F2: a run terminated by MPM's own deadline or
// by caller cancellation must retain its truthful termination cause even when
// the native session state is observable afterwards. An observed terminal
// outcome (including "succeeded") never turns an MPM kill into success.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// activeFramework writes a fake OpenCode CLI whose run path stays
// continuously active (heartbeats) until MPM terminates its process group.
// session.list reads the pre-seeded state directory so the test controls the
// observed session outcome or absence.
func activeFramework(t *testing.T, workspace, stateDir string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fake-opencode")
	script := fmt.Sprintf(`#!/bin/sh
state_dir='%s'
workspace='%s'
case "$*" in
  *"debug agents"*)
    echo '[{"id":"mpm-worker","mode":"primary","permissions":[]}]'
    exit 0;;
  *"session.list"*)
    if [ -f "$state_dir/inspect_fail" ]; then
      echo "SECRET-INSPECT-MARKER" >&2
      exit 1
    fi
    if [ -f "$state_dir/not_found" ]; then
      echo '{"data":[]}'
      exit 0
    fi
    outcome=$(cat "$state_dir/outcome" 2>/dev/null)
    sid=$(cat "$state_dir/session")
    printf '{"data":[{"id":"%%s","agent":"mpm-worker","model":{"id":"test-model","providerID":"provider"},"outcome":"%%s","location":{"directory":"%%s"},"permissions":[]}]}\n' "$sid" "$outcome" "$workspace"
    exit 0;;
  *"run"*)
    prev=""
    for a in "$@"; do
      if [ "$prev" = "--session" ]; then printf '%%s' "$a" > "$state_dir/session"; fi
      prev="$a"
    done
    echo "active" > "$state_dir/started"
    while :; do
      printf 'heartbeat\n' >> "$state_dir/heartbeats"
      sleep 0.05
    done;;
esac
exit 2
`, stateDir, workspace)
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

func countLines(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatal(err)
	}
	return strings.Count(string(b), "\n")
}

func TestLaunchMPMTerminationCausePreservedWithObservedState(t *testing.T) {
	cases := []struct {
		name                 string
		outcome              string
		notFound             bool
		inspectFail          bool
		wantStateObserved    bool
		wantInferenceUnknown bool
		wantInspectFailure   InspectFailureClass
	}{
		{name: "observed_succeeded", outcome: "succeeded", wantStateObserved: true},
		{name: "observed_failed", outcome: "failed", wantStateObserved: true},
		{name: "observed_interrupted", outcome: "interrupted", wantStateObserved: true},
		{name: "observed_empty_outcome", outcome: "", wantStateObserved: true, wantInferenceUnknown: true},
		{name: "missing_session", notFound: true, wantInferenceUnknown: true, wantInspectFailure: InspectNotFound},
		{name: "inspection_unavailable", inspectFail: true, wantInferenceUnknown: true, wantInspectFailure: InspectUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			workspace := t.TempDir()
			stateDir := t.TempDir()
			bin := activeFramework(t, workspace, stateDir)
			sessionID := "ses_f2_" + tc.name
			if err := os.WriteFile(filepath.Join(stateDir, "session"), []byte(sessionID), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(stateDir, "outcome"), []byte(tc.outcome), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.notFound {
				if err := os.WriteFile(filepath.Join(stateDir, "not_found"), []byte("1"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.inspectFail {
				if err := os.WriteFile(filepath.Join(stateDir, "inspect_fail"), []byte("1"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			rt, err := NewRuntime(Config{
				Root:          t.TempDir(),
				OpenCodeBin:   bin,
				Model:         "provider/test-model",
				AllowedAgents: []string{"mpm-worker"},
				Timeout:       400 * time.Millisecond,
			})
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			res, launchErr := rt.Launch(context.Background(), LaunchRequest{
				SessionID: sessionID,
				Agent:     "mpm-worker",
				Workspace: workspace,
				Title:     "f2 " + tc.name,
				Prompt:    "work",
			})
			elapsed := time.Since(start)
			if elapsed > 5*time.Second {
				t.Fatalf("terminated launch returned after %s", elapsed)
			}
			if launchErr == nil {
				t.Fatalf("terminated launch returned nil error; result=%+v", res)
			}
			var le *LaunchError
			if !errors.As(launchErr, &le) {
				t.Fatalf("launch error %T = %v, want *LaunchError", launchErr, launchErr)
			}
			if le.RunFailure != LaunchDeadlineExceeded {
				t.Fatalf("RunFailure = %q, want %q", le.RunFailure, LaunchDeadlineExceeded)
			}
			if le.InspectFailure != tc.wantInspectFailure {
				t.Fatalf("InspectFailure = %q, want %q", le.InspectFailure, tc.wantInspectFailure)
			}
			if le.StateObserved != tc.wantStateObserved {
				t.Fatalf("StateObserved = %v, want %v", le.StateObserved, tc.wantStateObserved)
			}
			if le.InferenceUnknown != tc.wantInferenceUnknown {
				t.Fatalf("InferenceUnknown = %v, want %v", le.InferenceUnknown, tc.wantInferenceUnknown)
			}
			if res == nil || res.InferredOK {
				t.Fatalf("terminated result = %+v, want non-nil with InferredOK=false", res)
			}
			if tc.wantStateObserved {
				if res.State == nil {
					t.Fatal("observed state was dropped from the result")
				}
				if res.State.ID != sessionID || res.State.Outcome != tc.outcome {
					t.Fatalf("result state = id %q outcome %q, want %q/%q",
						res.State.ID, res.State.Outcome, sessionID, tc.outcome)
				}
			} else if res.State != nil {
				t.Fatalf("missing session produced state %+v", res.State)
			}
			if ge := countLines(t, filepath.Join(stateDir, "heartbeats")); ge < 1 {
				t.Fatalf("fake CLI was not continuously active before termination (heartbeats=%d)", ge)
			}
			// The owned process group must be gone after the run returns.
			before := countLines(t, filepath.Join(stateDir, "heartbeats"))
			time.Sleep(150 * time.Millisecond)
			if after := countLines(t, filepath.Join(stateDir, "heartbeats")); after != before {
				t.Fatalf("terminated CLI kept writing heartbeats: before=%d after=%d", before, after)
			}
		})
	}
}

func TestLaunchCallerCancellationRetainsTruthfulCause(t *testing.T) {
	for _, tc := range []struct {
		name   string
		parent func() (context.Context, context.CancelFunc, func())
	}{
		{
			name: "explicit_cancel",
			parent: func() (context.Context, context.CancelFunc, func()) {
				ctx, cancel := context.WithCancel(context.Background())
				return ctx, cancel, cancel
			},
		},
		{
			name: "caller_deadline",
			parent: func() (context.Context, context.CancelFunc, func()) {
				ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
				return ctx, cancel, func() {}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workspace := t.TempDir()
			stateDir := t.TempDir()
			bin := activeFramework(t, workspace, stateDir)
			sessionID := "ses_f2_cancel_" + tc.name
			if err := os.WriteFile(filepath.Join(stateDir, "session"), []byte(sessionID), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(stateDir, "outcome"), []byte("succeeded"), 0o600); err != nil {
				t.Fatal(err)
			}
			rt, err := NewRuntime(Config{
				Root:          t.TempDir(),
				OpenCodeBin:   bin,
				Model:         "provider/test-model",
				AllowedAgents: []string{"mpm-worker"},
				Timeout:       5 * time.Second,
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel, trigger := tc.parent()
			defer cancel()
			type outcome struct {
				res *LaunchResult
				err error
			}
			done := make(chan outcome, 1)
			go func() {
				res, err := rt.Launch(ctx, LaunchRequest{
					SessionID: sessionID,
					Agent:     "mpm-worker",
					Workspace: workspace,
					Title:     "cancel " + tc.name,
					Prompt:    "work",
				})
				done <- outcome{res: res, err: err}
			}()
			deadline := time.Now().Add(3 * time.Second)
			for countLines(t, filepath.Join(stateDir, "heartbeats")) < 1 {
				if time.Now().After(deadline) {
					t.Fatal("fake CLI never started")
				}
				time.Sleep(10 * time.Millisecond)
			}
			trigger()
			var got outcome
			select {
			case got = <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("cancelled launch did not return")
			}
			if got.err == nil {
				t.Fatalf("cancelled launch returned nil error; result=%+v", got.res)
			}
			var le *LaunchError
			if !errors.As(got.err, &le) {
				t.Fatalf("launch error %T = %v, want *LaunchError", got.err, got.err)
			}
			if le.RunFailure != LaunchCancelled {
				t.Fatalf("RunFailure = %q, want %q", le.RunFailure, LaunchCancelled)
			}
			if got.res != nil && got.res.InferredOK {
				t.Fatalf("cancelled launch result claimed inferred success: %+v", got.res)
			}
		})
	}
}
