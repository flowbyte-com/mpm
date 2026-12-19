package opencode

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeOutputScript(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-opencode")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestInspectorRecentAssistantMessagesFiltersAndBounds(t *testing.T) {
	payload := `{"data":[
	  {"type":"user","text":"user prompt must not be shown"},
	  {"type":"assistant","content":[{"type":"text","text":"first assistant"},{"type":"tool","name":"bash"}]},
	  {"type":"assistant","content":[{"type":"text","text":"second assistant"}]},
	  {"type":"assistant","content":[{"type":"tool","name":"read"}]},
	  {"type":"assistant","content":[{"type":"text","text":"third assistant"}]}
	]}`
	bin := writeOutputScript(t, `printf '%s\n' '`+payload+`'`+"\nexit 0\n")
	insp, err := NewInspector(bin, t.TempDir(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := insp.RecentAssistantMessages(context.Background(), "ses_output", 2)
	if err != nil {
		t.Fatalf("RecentAssistantMessages: %v", err)
	}
	if len(msgs) != 2 {
		t.Fatalf("messages = %#v, want last 2", msgs)
	}
	if msgs[0] != "[tool read]" || msgs[1] != "third assistant" {
		t.Fatalf("messages = %#v", msgs)
	}
	// Tool-only assistant messages are represented by the marker when
	// selected; user prompts are never returned.
	all, err := insp.RecentAssistantMessages(context.Background(), "ses_output", 8)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(all, "\n---\n")
	if !strings.Contains(joined, "first assistant") || !strings.Contains(joined, "[tool bash]") ||
		strings.Contains(joined, "user prompt") {
		t.Fatalf("assistant output = %#v", all)
	}
}

func TestInspectorRecentAssistantMessagesMalformedAndSafeFailure(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name string
		body string
	}{
		{"missing_data", `printf '%s\n' '{"data":null}'; exit 0`},
		{"not_json", `printf '%s\n' 'not json'; exit 0`},
		{"empty_id", `printf '%s\n' '{"data":[]}'; exit 0`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := writeOutputScript(t, tc.body)
			insp, err := NewInspector(bin, dir, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "empty_id" {
				if _, err := insp.RecentAssistantMessages(context.Background(), "", 4); err == nil {
					t.Fatal("empty session id accepted")
				}
				return
			}
			if _, err := insp.RecentAssistantMessages(context.Background(), "ses_bad", 4); err == nil {
				t.Fatalf("%s response accepted", tc.name)
			}
		})
	}
	secret := "sk-secret-from-runtime-stderr-1234567890"
	bin := writeOutputScript(t, `echo '`+secret+`' >&2; exit 7`)
	insp, err := NewInspector(bin, dir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, err = insp.RecentAssistantMessages(context.Background(), "ses_fail", 4)
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("failed runtime error = %v (secret leaked=%v)", err, err != nil && strings.Contains(err.Error(), secret))
	}
}
