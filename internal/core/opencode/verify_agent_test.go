package opencode

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeVerifyFake(t *testing.T, script string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fake-opencode")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

func verifyAgentError(t *testing.T, err error) *AgentVerifyError {
	t.Helper()
	if err == nil {
		t.Fatal("VerifyAgent unexpectedly succeeded")
	}
	var ave *AgentVerifyError
	if !errors.As(err, &ave) {
		t.Fatalf("error type = %T (%v), want *AgentVerifyError", err, err)
	}
	return ave
}

// TestVerifyAgentClassifiesGenuineMissingDefinition proves a successful agent
// listing that genuinely omits the requested definition is reported as a
// non-transient missing agent, never as a command/parse/timeout failure.
func TestVerifyAgentClassifiesGenuineMissingDefinition(t *testing.T) {
	bin := writeVerifyFake(t, `echo '[{"id":"other","mode":"primary","permissions":[]}]'; exit 0`)
	rt, err := NewRuntime(Config{
		Root:          t.TempDir(),
		OpenCodeBin:   bin,
		AllowedAgents: []string{"mpm-worker"},
	})
	if err != nil {
		t.Fatal(err)
	}
	err = rt.VerifyAgent(context.Background(), "mpm-worker")
	ave := verifyAgentError(t, err)
	if ave.Class != VerifyAgentMissing {
		t.Fatalf("class = %q, want %q", ave.Class, VerifyAgentMissing)
	}
	if ave.Transient() {
		t.Fatal("a genuinely missing agent must never be transient/retryable")
	}
	if ave.Agent != "mpm-worker" {
		t.Fatalf("agent = %q, want mpm-worker", ave.Agent)
	}
}

// TestVerifyAgentClassifiesExitFailureWithSafeMetadata proves a failing
// verification command is distinct from a missing agent and carries bounded
// metadata only (exit code, byte count, digest — never captured text).
func TestVerifyAgentClassifiesExitFailureWithSafeMetadata(t *testing.T) {
	const secret = "SYNTHETIC-VERIFY-SECRET-MARKER"
	bin := writeVerifyFake(t, `echo "`+secret+`" >&2; exit 7`)
	rt, err := NewRuntime(Config{
		Root:          t.TempDir(),
		OpenCodeBin:   bin,
		AllowedAgents: []string{"mpm-worker"},
	})
	if err != nil {
		t.Fatal(err)
	}
	err = rt.VerifyAgent(context.Background(), "mpm-worker")
	ave := verifyAgentError(t, err)
	if ave.Class != VerifyCheckExitFailure {
		t.Fatalf("class = %q, want %q", ave.Class, VerifyCheckExitFailure)
	}
	if !ave.Transient() {
		t.Fatal("a verification command exit failure must be transient")
	}
	if ave.ExitCode != 7 {
		t.Fatalf("exit code = %d, want 7", ave.ExitCode)
	}
	if ave.OutputBytes == 0 || ave.OutputSHA256 == "" {
		t.Fatalf("bounded output metadata missing: bytes=%d digest=%q", ave.OutputBytes, ave.OutputSHA256)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("VerifyAgent leaked captured output: %v", err)
	}
	if !strings.Contains(err.Error(), "sha256:") {
		t.Fatalf("error carries no bounded-output digest: %v", err)
	}
	// Existing callers rely on the safe read-command classification chain.
	var rce *readCommandError
	if !errors.As(err, &rce) {
		t.Fatalf("error chain lost *readCommandError: %v", err)
	}
	if rce.class != LaunchExitFailure || rce.exitCode != 7 {
		t.Fatalf("readCommandError metadata = %+v", rce)
	}
}

// TestVerifyAgentClassifiesParseFailureDistinctly proves a normal-exit but
// unparseable agent list is a parse failure (transient), not a missing agent,
// and never leaks the raw response text.
func TestVerifyAgentClassifiesParseFailureDistinctly(t *testing.T) {
	const secret = "SYNTHETIC-PARSE-SECRET-MARKER"
	raw := `{"data":"` + secret + `"} trailing`
	script := `printf '%s' '` + raw + `'; exit 0`
	bin := writeVerifyFake(t, script)
	rt, err := NewRuntime(Config{
		Root:          t.TempDir(),
		OpenCodeBin:   bin,
		AllowedAgents: []string{"mpm-worker"},
	})
	if err != nil {
		t.Fatal(err)
	}
	err = rt.VerifyAgent(context.Background(), "mpm-worker")
	ave := verifyAgentError(t, err)
	if ave.Class != VerifyCheckParseFailed {
		t.Fatalf("class = %q, want %q", ave.Class, VerifyCheckParseFailed)
	}
	if !ave.Transient() {
		t.Fatal("a parse failure must be transient")
	}
	if ave.OutputBytes != len(raw) {
		t.Fatalf("output bytes = %d, want %d", ave.OutputBytes, len(raw))
	}
	if ave.OutputSHA256 != digestOf(raw) {
		t.Fatalf("output digest = %q, want %q", ave.OutputSHA256, digestOf(raw))
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("VerifyAgent leaked raw agent list output: %v", err)
	}
}

// TestVerifyAgentClassifiesTimeout proves the bounded read deadline produces
// a distinct timeout class within the configured bound.
func TestVerifyAgentClassifiesTimeout(t *testing.T) {
	bin := writeVerifyFake(t, `sleep 30; exit 0`)
	rt, err := NewRuntime(Config{
		Root:          t.TempDir(),
		OpenCodeBin:   bin,
		AllowedAgents: []string{"mpm-worker"},
		ReadTimeout:   200 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err = rt.VerifyAgent(context.Background(), "mpm-worker")
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("timeout verification took %s; read deadline did not bound it", elapsed)
	}
	ave := verifyAgentError(t, err)
	if ave.Class != VerifyCheckTimeout {
		t.Fatalf("class = %q, want %q", ave.Class, VerifyCheckTimeout)
	}
	if !ave.Transient() {
		t.Fatal("a verification timeout must be transient")
	}
}

// TestVerifyAgentClassifiesStartFailure proves a runtime binary that cannot
// start is a start failure, distinct from a missing agent definition.
func TestVerifyAgentClassifiesStartFailure(t *testing.T) {
	rt, err := NewRuntime(Config{
		Root:          t.TempDir(),
		OpenCodeBin:   filepath.Join(t.TempDir(), "absent-opencode"),
		AllowedAgents: []string{"mpm-worker"},
	})
	if err != nil {
		t.Fatal(err)
	}
	err = rt.VerifyAgent(context.Background(), "mpm-worker")
	ave := verifyAgentError(t, err)
	if ave.Class != VerifyCheckStartFailed {
		t.Fatalf("class = %q, want %q", ave.Class, VerifyCheckStartFailed)
	}
	if !ave.Transient() {
		t.Fatal("a verification start failure must be transient")
	}
}

// TestVerifyAgentAllowListAndCancellationAreNotTransient proves neither an
// allow-list refusal nor caller cancellation is classified as a retryable
// command failure; the allow-list refusal never spawns the binary.
func TestVerifyAgentAllowListAndCancellationAreNotTransient(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "spawned")
	bin := writeVerifyFake(t, `echo spawned > "`+marker+`"; exit 0`)
	rt, err := NewRuntime(Config{
		Root:          t.TempDir(),
		OpenCodeBin:   bin,
		AllowedAgents: []string{"mpm-worker"},
	})
	if err != nil {
		t.Fatal(err)
	}
	err = rt.VerifyAgent(context.Background(), "other")
	ave := verifyAgentError(t, err)
	if ave.Class != VerifyAgentNotAllowed || ave.Transient() {
		t.Fatalf("allow-list refusal = class=%q transient=%v", ave.Class, ave.Transient())
	}
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Fatal("allow-list refusal spawned the runtime binary")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = rt.VerifyAgent(ctx, "mpm-worker")
	ave = verifyAgentError(t, err)
	if ave.Class != VerifyCheckCancelled || ave.Transient() {
		t.Fatalf("cancellation = class=%q transient=%v", ave.Class, ave.Transient())
	}
}
