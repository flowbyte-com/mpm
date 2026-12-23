// wake_context_279_test.go — pins AR-001 F10 (#279).
//
// 1. Skill projections live in the memories table under collection='skills'.
//    Recent Memories must exclude them (they already have their own
//    structured Available Skills section) without removing skill discovery.
// 2. Recent Memories summaries were cut with summary[:80], producing a
//    silent byte cut that could split a UTF-8 rune. Long summaries must be
//    marked inside the intended 80-byte budget and cut on rune boundaries;
//    summaries that already fit stay unchanged.

package internal

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

func wakeContextSection(t *testing.T, rendered, heading string) string {
	t.Helper()
	start := strings.Index(rendered, heading)
	require.GreaterOrEqual(t, start, 0, "rendered wake context missing %q:\n%s", heading, rendered)
	rest := rendered[start+len(heading):]
	if next := strings.Index(rest, "\n**"); next >= 0 {
		rest = rest[:next]
	}
	return rest
}

func renderedRecentMemorySummary(t *testing.T, summary string) string {
	t.Helper()
	rendered := formatWakeContext(WakeContextData{
		RecentMemories: []WakeContextMemory{{ID: "m-279", Summary: summary}},
	})
	section := wakeContextSection(t, rendered, "**Recent Memories:**")
	line := strings.TrimSpace(section)
	require.True(t, strings.HasPrefix(line, "- "), "unexpected Recent Memories line: %q", line)
	return strings.TrimPrefix(line, "- ")
}

func TestWakeContext_ExcludesSkillProjectionsFromRecentMemories(t *testing.T) {
	dm := NewTestDM(t)

	const base int64 = 1798000000
	ordinaryIDs := make([]string, 0, 5)
	for i := 0; i < 5; i++ {
		id, err := dm.SaveMemory("memories", fmt.Sprintf("ordinary memory %d", i), "", []string{"test"}, nil, nil, false, 0.5)
		require.NoError(t, err)
		_, err = dm.db.Exec(`UPDATE memories SET created_at = ? WHERE id = ?`, base+int64(i), id)
		require.NoError(t, err)
		ordinaryIDs = append(ordinaryIDs, id)
	}

	skillContent := "---\nname: agentshell\nversion: 1.0.0\nwhen_to_use: when a test needs this exact skill\ndescription: saved skill raw projection\n---\nskill body"
	skillID, err := dm.SaveSkill("agentshell", "1.0.0", skillContent, "test-agent", false)
	require.NoError(t, err)
	// Make the skill the newest row in the memories table so pre-fix it
	// occupies the first Recent Memories slot.
	_, err = dm.db.Exec(`UPDATE memories SET created_at = ? WHERE id = ?`, base+100, skillID)
	require.NoError(t, err)

	recent, err := dm.recentMemories(5)
	require.NoError(t, err)
	require.Len(t, recent, 5)
	got := make(map[string]bool, len(recent))
	for _, m := range recent {
		got[m.ID] = true
	}
	require.False(t, got[skillID], "skill projection consumed a Recent Memories slot")
	for _, id := range ordinaryIDs {
		require.True(t, got[id], "ordinary memory %s was displaced from Recent Memories", id)
	}

	data, err := dm.GatherWakeContextReadOnly()
	require.NoError(t, err)
	require.Len(t, data.RecentMemories, 5)
	for _, m := range data.RecentMemories {
		require.NotEqual(t, skillID, m.ID, "skill projection leaked into wake context recent_memories")
	}

	// Skill discovery and its structured section remain intact.
	require.Len(t, data.AvailableSkills, 1)
	require.Equal(t, "agentshell", data.AvailableSkills[0].Name)
	require.Equal(t, "1.0.0", data.AvailableSkills[0].Version)

	rendered := formatWakeContext(data)
	require.Contains(t, rendered, "**Available Skills (count=1):**")
	require.Contains(t, rendered, "agentshell v1.0.0: when a test needs this exact skill")
	recentSection := wakeContextSection(t, rendered, "**Recent Memories:**")
	require.NotContains(t, recentSection, "agentshell", "raw skill projection rendered in Recent Memories")
	require.NotContains(t, recentSection, "---", "raw skill YAML rendered in Recent Memories")
	require.Contains(t, recentSection, "ordinary memory")
}

func TestWakeContext_RecentMemorySummaryTruncationUTF8Safe(t *testing.T) {
	ascii80 := strings.Repeat("a", 80)
	ascii81 := strings.Repeat("a", 81)
	multibyteFits := strings.Repeat("☃", 26) // 78 bytes, fits unchanged
	multibyteOver := strings.Repeat("☃", 27) // 81 bytes, must be cut
	splitBoundary := strings.Repeat("a", 76) + "☃" + "tail"

	cases := []struct {
		name      string
		summary   string
		wantUncut bool
		wantExact string
		wantRunes int
	}{
		{name: "short ASCII unchanged", summary: "short memory", wantUncut: true},
		{name: "exactly 80 ASCII bytes unchanged", summary: ascii80, wantUncut: true},
		{name: "81 ASCII bytes marked within budget", summary: ascii81, wantExact: strings.Repeat("a", 77) + "…"},
		{name: "multibyte that fits unchanged", summary: multibyteFits, wantUncut: true},
		{name: "multibyte over budget marked", summary: multibyteOver, wantRunes: 25},
		{name: "cut lands inside multibyte rune", summary: splitBoundary, wantExact: strings.Repeat("a", 76) + "…"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := renderedRecentMemorySummary(t, tc.summary)
			require.True(t, utf8.ValidString(got), "rendered summary is not valid UTF-8: %q", got)
			require.LessOrEqual(t, len(got), 80, "rendered summary exceeded 80-byte budget: %q", got)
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

func TestWakeContext_GatherRenderLongMemoryMarked(t *testing.T) {
	dm := NewTestDM(t)

	for _, content := range []string{
		"ASCII " + strings.Repeat("x", 200),
		"UTF8 " + strings.Repeat("☃", 90),
	} {
		_, err := dm.SaveMemory("memories", content, "", []string{"test"}, nil, nil, false, 0.5)
		require.NoError(t, err)
	}

	data, err := dm.GatherWakeContextReadOnly()
	require.NoError(t, err)
	rendered := formatWakeContext(data)
	section := wakeContextSection(t, rendered, "**Recent Memories:**")
	lines := strings.Split(strings.TrimSpace(section), "\n")
	require.Len(t, lines, 2)
	for _, line := range lines {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- "))
		if idx := strings.LastIndex(line, " ("); idx >= 0 && strings.HasSuffix(line, ")") {
			line = line[:idx]
		}
		require.True(t, utf8.ValidString(line), "rendered summary invalid UTF-8: %q", line)
		require.LessOrEqual(t, len(line), 80, "rendered summary over budget: %q", line)
		require.True(t, strings.HasSuffix(line, "…"), "long summary not marked: %q", line)
	}
}
