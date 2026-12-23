// wake_rendering_352_test.go — pins legacy `mpm wake` CLI parity for
// issue #352: the handleWake recent_memories query must exclude skill
// projections (collection='skills'), which have their own discovery
// surface, without displacing ordinary memories.

package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWakeCLI_ExcludesSkillProjectionsFromRecentMemories(t *testing.T) {
	workspace(t)
	dm := getDBConcrete()
	require.NotNil(t, dm)

	const base int64 = 1798000000
	ordinaryIDs := make([]string, 0, 3)
	ordinaryContents := make([]string, 0, 3)
	for i := 0; i < 3; i++ {
		content := fmt.Sprintf("ordinary memory %d", i)
		id, err := dm.SaveMemory("memories", content, "", []string{"test"}, nil, nil, false, 0.5)
		require.NoError(t, err)
		_, err = dm.SQLDB().Exec(`UPDATE memories SET created_at = ? WHERE id = ?`, base+int64(i), id)
		require.NoError(t, err)
		ordinaryIDs = append(ordinaryIDs, id)
		ordinaryContents = append(ordinaryContents, content)
	}

	skillContent := "---\nname: wakeskill\nversion: 1.0.0\nwhen_to_use: when a test needs this exact skill\ndescription: saved skill raw projection\n---\nskill body"
	skillID, err := dm.SaveSkill("wakeskill", "1.0.0", skillContent, "test-agent", false)
	require.NoError(t, err)
	// Make the skill projection the newest row so, before the fix, it
	// occupies the first recent-memory slot and displaces an ordinary row.
	_, err = dm.SQLDB().Exec(`UPDATE memories SET created_at = ? WHERE id = ?`, base+100, skillID)
	require.NoError(t, err)

	code, out := runCLI(t, "wake", "--json")
	require.Equal(t, 0, code, "wake --json failed: %s", out)

	var res struct {
		RecentMemories []struct {
			ID        string `json:"id"`
			Content   string `json:"content"`
			CreatedAt string `json:"created_at"`
		} `json:"recent_memories"`
	}
	require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(out)), &res), "unexpected wake --json output: %s", out)

	ids := make([]string, 0, len(res.RecentMemories))
	contents := make([]string, 0, len(res.RecentMemories))
	for _, m := range res.RecentMemories {
		ids = append(ids, m.ID)
		contents = append(contents, m.Content)
	}
	require.NotContains(t, ids, skillID, "skill projection leaked into legacy wake recent_memories")
	for _, id := range ordinaryIDs {
		require.Contains(t, ids, id, "ordinary memory %s was displaced from legacy wake recent_memories", id)
	}
	for _, content := range contents {
		require.NotContains(t, content, "wakeskill", "raw skill projection rendered in legacy wake recent context")
		require.NotContains(t, content, "skill body", "raw skill projection rendered in legacy wake recent context")
	}
	for _, content := range ordinaryContents {
		require.Contains(t, contents, content, "ordinary memory content missing from legacy wake recent_memories")
	}

	humanCode, humanOut := runCLI(t, "wake")
	require.Equal(t, 0, humanCode, "wake failed: %s", humanOut)
	require.NotContains(t, humanOut, "wakeskill", "raw skill projection leaked into legacy wake human output")
	require.Contains(t, humanOut, "ordinary memory 2", "newest ordinary memory missing from legacy wake human output")
}
