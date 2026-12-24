// wake_context_352_test.go — pins milestone UTF-8-safe marked truncation
// from issue #352, sharing the render-time truncation semantics added
// for Recent Memories in #279.
//
// The Recent Milestones formatter previously cut with summary[:120] and
// appended an ellipsis, which could split a multi-byte rune and exceeded
// the intended 120-byte budget. Long summaries must now be marked inside
// the 120-byte budget on a rune boundary; summaries that already fit stay
// unchanged and unmarked.

package internal

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

func renderedMilestoneSummary(t *testing.T, summary string) string {
	t.Helper()
	rendered := formatWakeContext(WakeContextData{
		RecentMilestones: []WakeContextMemory{{ID: "m-352", Summary: summary}},
	})
	section := wakeContextSection(t, rendered, "**Recent Milestones:**")
	line := strings.TrimSpace(section)
	require.True(t, strings.HasPrefix(line, "- "), "unexpected Recent Milestones line: %q", line)
	return strings.TrimPrefix(line, "- ")
}

func TestWakeContext_MilestoneSummaryTruncationUTF8Safe(t *testing.T) {
	ascii120 := strings.Repeat("a", 120)
	ascii121 := strings.Repeat("a", 121)
	multibyteFits := strings.Repeat("☃", 40) // 120 bytes, fits unchanged
	multibyteOver := strings.Repeat("☃", 41) // 123 bytes, must be cut
	splitBoundary := strings.Repeat("a", 116) + "☃" + "tail"

	cases := []struct {
		name      string
		summary   string
		wantUncut bool
		wantExact string
		wantRunes int
	}{
		{name: "short ASCII unchanged", summary: "milestone run", wantUncut: true},
		{name: "exactly 120 ASCII bytes unchanged", summary: ascii120, wantUncut: true},
		{name: "121 ASCII bytes marked within budget", summary: ascii121, wantExact: strings.Repeat("a", 117) + "…"},
		{name: "multibyte that fits unchanged", summary: multibyteFits, wantUncut: true},
		{name: "multibyte over budget marked", summary: multibyteOver, wantRunes: 39},
		{name: "cut lands inside multibyte rune", summary: splitBoundary, wantExact: strings.Repeat("a", 116) + "…"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := renderedMilestoneSummary(t, tc.summary)
			require.True(t, utf8.ValidString(got), "rendered summary is not valid UTF-8: %q", got)
			require.LessOrEqual(t, len(got), 120, "rendered summary exceeded 120-byte budget: %q", got)
			if tc.wantUncut {
				require.Equal(t, tc.summary, got, "untruncated summary must be unchanged and unmarked")
				require.False(t, strings.HasSuffix(got, "…"), "untruncated summary was marked: %q", got)
				return
			}
			require.True(t, strings.HasSuffix(got, "…"), "truncated summary must be marked: %q", got)
			cut := strings.TrimSuffix(got, "…")
			require.True(t, strings.HasPrefix(tc.summary, cut), "marked summary must be a prefix of the original: %q", got)
			require.Less(t, len(cut), len(tc.summary), "marked summary did not remove any content")
			if tc.wantExact != "" {
				require.Equal(t, tc.wantExact, got)
			}
			if tc.wantRunes > 0 {
				require.Equal(t, tc.wantRunes, utf8.RuneCountInString(cut))
			}
		})
	}
}

func TestWakeContext_RenderedMilestonePreservesAgeSuffix(t *testing.T) {
	summary := strings.Repeat("a", 121)
	rendered := formatWakeContext(WakeContextData{
		RecentMilestones: []WakeContextMemory{{
			ID:        "m-352",
			Summary:   summary,
			CreatedAt: "2026-12-23T19:00:00Z",
		}},
	})
	section := wakeContextSection(t, rendered, "**Recent Milestones:**")
	line := strings.TrimSpace(section)
	require.True(t, strings.HasPrefix(line, "- "), "unexpected Recent Milestones line: %q", line)
	require.Equal(t, "- "+strings.Repeat("a", 117)+"… (2026-12-23)", line)
}
