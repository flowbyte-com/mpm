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

func TestParseSessionGetAndNotFound(t *testing.T) {
	state, err := parseSessionGet(`{"data":{"id":"ses_one","outcome":"succeeded","time":{"created":100,"updated":200,"busy":150,"idle":120}}}`, "ses_one")
	if err != nil || state == nil || state.ID != "ses_one" || state.Time == nil {
		t.Fatalf("parsed session = %+v err=%v", state, err)
	}
	if state.Time.Busy == nil || *state.Time.Busy != 150 || state.Time.Idle == nil || *state.Time.Idle != 120 {
		t.Fatalf("parsed time = %+v", state.Time)
	}
	for name, body := range map[string]string{
		"missing_data": `{}`,
		"null_data":    `{"data":null}`,
		"wrong_shape":  `{"data":[]}`,
		"mismatch_id":  `{"data":{"id":"ses_other","outcome":"succeeded","time":{"created":100,"updated":200,"idle":150}}}`,
		"missing_id":   `{"data":{"outcome":"succeeded","time":{"created":100,"updated":200,"idle":150}}}`,
		"malformed":    `not-json`,
	} {
		t.Run("get_"+name, func(t *testing.T) {
			if _, err := parseSessionGet(body, "ses_one"); err == nil || errors.Is(err, ErrSessionNotFound) {
				t.Fatalf("body %q => err %v, want non-not-found failure", body, err)
			}
		})
	}

	exact := `{"_tag":"SessionNotFoundError","sessionID":"ses_one","message":"Session not found: ses_one"}`
	if !parseSessionNotFound(exact, "ses_one") {
		t.Fatal("exact SessionNotFoundError was not accepted")
	}
	for name, body := range map[string]string{
		"wrong_id":      `{"_tag":"SessionNotFoundError","sessionID":"ses_other","message":"Session not found: ses_other"}`,
		"wrong_tag":     `{"_tag":"InvalidRequestError","sessionID":"ses_one","message":"bad"}`,
		"empty_message": `{"_tag":"SessionNotFoundError","sessionID":"ses_one","message":""}`,
		"missing_tag":   `{"sessionID":"ses_one","message":"Session not found"}`,
		"extra_field":   `{"_tag":"SessionNotFoundError","sessionID":"ses_one","message":"Session not found","extra":true}`,
		"trailing":      `{"_tag":"SessionNotFoundError","sessionID":"ses_one","message":"Session not found"}{"extra":1}`,
		"malformed":     `not-json`,
	} {
		t.Run("not_found_"+name, func(t *testing.T) {
			if parseSessionNotFound(body, "ses_one") {
				t.Fatalf("body %q wrongly accepted as not-found", body)
			}
		})
	}
}

func TestInspectorGetSessionUsesExactLookupSubprocessPath(t *testing.T) {
	dir := t.TempDir()
	response := filepath.Join(dir, "response.json")
	bin := filepath.Join(dir, "fake-opencode")
	script := `#!/bin/sh
case "$*" in
  *"session.get"*) cat "` + response + `"; exit "$FAKE_EXIT";;
esac
exit 9
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_EXIT", "0")
	if err := os.WriteFile(response, []byte(`{"data":{"id":"ses_inspected","outcome":"succeeded","time":{"created":100,"updated":200,"busy":150,"idle":120}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	inspector, err := NewInspector(bin, dir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	state, err := inspector.GetSession(context.Background(), "ses_inspected")
	if err != nil || state == nil || state.ID != "ses_inspected" || state.Time == nil || *state.Time.Busy != 150 {
		t.Fatalf("GetSession = %+v err=%v", state, err)
	}

	// Exact documented 404 body is the only not-found path.
	t.Setenv("FAKE_EXIT", "1")
	if err := os.WriteFile(response, []byte(`{"_tag":"SessionNotFoundError","sessionID":"ses_inspected","message":"Session not found: ses_inspected"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := inspector.GetSession(context.Background(), "ses_inspected"); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("exact 404 error = %v, want ErrSessionNotFound", err)
	}

	// Incomplete/wrong not-found output is an inspection failure, and no
	// captured output is leaked through the diagnostic.
	const secret = "SYNTHETIC-SECRET-MARKER"
	for name, body := range map[string]string{
		"missing_id":    `{"_tag":"SessionNotFoundError","message":"Session not found"}`,
		"wrong_tag":     `{"_tag":"InvalidRequestError","sessionID":"ses_inspected","message":"bad"}`,
		"garbage":       secret,
		"missing_field": `{"data":{}}`,
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(response, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := inspector.GetSession(context.Background(), "ses_inspected"); err == nil || errors.Is(err, ErrSessionNotFound) {
				t.Fatalf("body %q => err %v, want non-not-found failure", body, err)
			} else if strings.Contains(err.Error(), secret) {
				t.Fatalf("GetSession leaked captured output: %v", err)
			}
		})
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
