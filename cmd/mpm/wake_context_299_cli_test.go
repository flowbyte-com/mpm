package main

import (
	"strings"
	"testing"
)

// TestWakeContextCLISystemPromptDirectiveBootstrap exercises the real CLI
// system-prompt projection for the #299 directive correction: headlines are
// discovery only, the full active directive text is read at bootstrap
// before substantive work, and a redundant read is skipped only when the
// full current text was already delivered this session.
func TestWakeContextCLISystemPromptDirectiveBootstrap(t *testing.T) {
	ws := t.TempDir()
	payload := `{"action":"read_wake_context","params":{"format":"system-prompt"}}`
	out, errOut, code := orientRun(t, ws, nil, "call", "mpm_context", "--payload", payload)
	if code != 0 {
		t.Fatalf("read_wake_context system-prompt: rc=%d\n%s\n%s", code, out, errOut)
	}
	doc := orientJSON(t, out)
	content, _ := doc["content"].(string)
	for _, want := range []string{
		"**Active Directives (",
		"headlines are discovery, not full instruction text",
		"at bootstrap, before substantive work, read the active directives in full with `mpm_context` action `read_directives`",
		"skip a redundant read only if the full current text was already delivered this session",
	} {
		if !strings.Contains(content, want) {
			t.Fatalf("CLI system-prompt block missing %q:\n%s", want, content)
		}
	}
	if strings.Contains(content, "headlines only") {
		t.Fatalf("CLI system-prompt block kept the old headlines-only instruction:\n%s", content)
	}
}
