package internal

import (
	"strings"
	"testing"
)

// TestWakePigeonholesShedFirst preserves the 32 KB budget invariant: a
// pigeonhole hint that would push the payload over budget is shed first,
// and the truncated flag explains the emptiness rather than turning the
// hint into "not checked".
func TestWakePigeonholesShedFirst(t *testing.T) {
	data := WakeContextData{
		ContextVersion: "wake-context-v5",
		// Sized so the payload is over the cap with the pigeonhole hint,
		// but under it once only that hint is shed (the additive activation
		// block shifts the exact margin from the pre-#317 fixture).
		RecentTopics: []string{strings.Repeat("t", (31<<10)-64)},
		Pigeonholes: WakeContextPigeonholes{
			Checked:   true,
			ProjectID: "cpj-aaaaaaaaaaaaaaaa",
			Address:   "delta",
			Messages: []WakeContextPigeonhole{
				{ID: "msg-0000000000000000", Sender: "alpha", Subject: strings.Repeat("s", 200), CreatedAt: 1},
				{ID: "msg-1111111111111111", Sender: "bravo", Subject: strings.Repeat("s", 200), CreatedAt: 2},
				{ID: "msg-2222222222222222", Sender: "delta", Subject: strings.Repeat("s", 200), CreatedAt: 3},
			},
		},
	}
	b, err := EnforceSizeLimit(&data)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > MaxWakeContextBytes {
		t.Fatalf("payload is %d bytes, over the cap", len(b))
	}
	if len(data.Pigeonholes.Messages) != 0 || !data.Pigeonholes.Truncated {
		t.Fatalf("the hint was not shed first: messages=%d truncated=%v",
			len(data.Pigeonholes.Messages), data.Pigeonholes.Truncated)
	}
	if !data.Pigeonholes.Checked {
		t.Fatal("shedding must not turn a checked hint into 'not checked'")
	}
	if len(data.RecentTopics) == 0 {
		t.Fatal("the hint was shed but the other section was shed too: ordering was not exercised")
	}
}
