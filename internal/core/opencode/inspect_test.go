package opencode

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestParseSessionListDistinguishesAbsentFromMissingMetadata(t *testing.T) {
	state, err := parseSessionList(`{"data":[{"id":"ses_one","outcome":"succeeded"}]}`, "ses_one")
	if err != nil || state == nil || state.ID != "ses_one" || state.Outcome != "succeeded" {
		t.Fatalf("matching session = %+v err=%v", state, err)
	}

	// An explicit empty data array is the runtime's own statement that it
	// knows no such session.
	if _, err := parseSessionList(`{"data":[]}`, "ses_one"); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("explicit empty list error = %v, want ErrSessionNotFound", err)
	}

	// Missing metadata is an observation failure, never a not-found answer.
	for name, body := range map[string]string{
		"missing_data":    `{}`,
		"null_data":       `{"data":null}`,
		"wrong_shape":     `{"data":{}}`,
		"malformed_json":  `not-json`,
		"duplicate_match": `{"data":[{"id":"ses_one","outcome":"succeeded"},{"id":"ses_one","outcome":"failed"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseSessionList(body, "ses_one"); err == nil || errors.Is(err, ErrSessionNotFound) {
				t.Fatalf("body %q => err %v, want non-not-found failure", body, err)
			}
		})
	}
	if _, err := parseSessionList(`{"data":[]}`, "  "); err == nil {
		t.Fatal("empty session id must be refused")
	}
}

func TestInspectorIsReadOnlyAndUsesRealSubprocessPath(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "fake-opencode")
	script := `#!/bin/sh
case "$*" in
  *"session.list"*) echo '{"data":[{"id":"ses_inspected","outcome":"succeeded"}]}'; exit 0;;
esac
exit 2
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	inspector, err := NewInspector(bin, dir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	state, err := inspector.Inspect(context.Background(), "ses_inspected")
	if err != nil || state == nil || state.ID != "ses_inspected" || state.Outcome != "succeeded" {
		t.Fatalf("Inspect = %+v err=%v", state, err)
	}

	// Missing data through the real subprocess path is not absence.
	failBin := filepath.Join(t.TempDir(), "fake-opencode")
	if err := os.WriteFile(failBin, []byte("#!/bin/sh\necho '{}'; exit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	failInspector, err := NewInspector(failBin, t.TempDir(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := failInspector.Inspect(context.Background(), "ses_inspected"); err == nil || errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("missing data Inspect err = %v, want non-not-found failure", err)
	}

	if _, err := NewInspector(bin, filepath.Join(dir, "missing"), time.Second); err == nil {
		t.Fatal("missing inspector directory must be refused")
	}
	if _, err := NewInspector("", dir, time.Second); err == nil {
		t.Fatal("empty inspector binary must be refused")
	}
}

func TestRuntimeInspectRejectsMissingDataAndDuplicateIDs(t *testing.T) {
	workspace := t.TempDir()
	for name, body := range map[string]string{
		"missing_data": `{}`,
		"duplicate_id": `{"data":[{"id":"ses_x","outcome":"succeeded"},{"id":"ses_x","outcome":"failed"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "fake-opencode")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\necho '"+body+"'; exit 0\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			rt, err := NewRuntime(Config{
				Root: workspace, OpenCodeBin: bin, AllowedAgents: []string{"mpm-worker"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := rt.Inspect(context.Background(), "ses_x"); err == nil || errors.Is(err, ErrSessionNotFound) {
				t.Fatalf("Inspect err = %v, want non-not-found failure", err)
			}
		})
	}
}
