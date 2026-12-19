package opencode

// output.go — read-only recent assistant output for an existing session.
//
// This reuses the exact read-only OpenCode API call already used by the
// reviewer capture path (`--standalone api session.message.list`). It never
// launches a session, creates state, marks messages or mutates the host
// store. User prompts and raw diagnostics are intentionally excluded: only
// assistant-authored text and tool-name markers are returned, still
// unbounded in trust (the caller must redact and bound before display).
//
// The Inspector's existing bounded subprocess lifecycle applies: deadline,
// cancellation, process-group cleanup, bounded capture and credential-free
// error classification.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// DefaultRecentAssistantMessages bounds how many assistant messages the
// monitor asks for unless a caller supplies its own cap.
const DefaultRecentAssistantMessages = 8

// maxRecentAssistantMessages is a defensive upper cap for this read-only
// helper. It keeps a malformed/unexpected API response from turning into an
// unbounded in-memory transcript.
const maxRecentAssistantMessages = 32

// RecentAssistantMessages returns up to maxMessages most-recent
// assistant-authored message renderings for the exact session id, oldest to
// newest. Assistant tool activity is represented only by `[tool <name>]`
// markers (from the same parser used by reviewer capture); no user prompt
// text, tool input/output or diagnostics are returned.
//
// An empty, valid message list returns an empty slice and nil error. A
// malformed response or failed bounded read returns an error whose text
// never contains the failed command's raw output.
func (i *Inspector) RecentAssistantMessages(ctx context.Context, sessionID string, maxMessages int) ([]string, error) {
	if i == nil {
		return nil, errors.New("opencode: recent output needs an inspector")
	}
	if strings.TrimSpace(sessionID) == "" {
		return nil, errors.New("opencode: recent output needs a session id")
	}
	if maxMessages <= 0 {
		maxMessages = DefaultRecentAssistantMessages
	}
	if maxMessages > maxRecentAssistantMessages {
		maxMessages = maxRecentAssistantMessages
	}
	if ctx == nil {
		ctx = context.Background()
	}
	out, err := runReadChild(ctx, i.bin, i.dir, i.timeout,
		"--standalone", "api", "session.message.list",
		"--param", "sessionID="+sessionID)
	if err != nil {
		return nil, fmt.Errorf("opencode: read recent session output: %w", err)
	}
	return parseRecentAssistantMessages(out, maxMessages)
}

func parseRecentAssistantMessages(out string, maxMessages int) ([]string, error) {
	var env struct {
		Data *[]reviewMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		return nil, fmt.Errorf("opencode: parse recent session output: %w", err)
	}
	if env.Data == nil {
		return nil, errors.New("opencode: parse recent session output: response has no data array")
	}
	msgs := make([]string, 0, len(*env.Data))
	for _, m := range *env.Data {
		if m.Type != "assistant" {
			continue
		}
		text := strings.TrimSpace(assistantText(m.Content))
		if text == "" {
			continue
		}
		msgs = append(msgs, text)
	}
	if maxMessages > 0 && len(msgs) > maxMessages {
		msgs = msgs[len(msgs)-maxMessages:]
	}
	return msgs, nil
}
