// rationalisation_test.go — disposable-DB tests for seeded directive
// rationalisation (work 009e032913105199). No production database is used.
package seed_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	internal "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/seed"
)

const (
	clusterBefore            = "709e8b1ccaf5dbbae2ba0549720cc9a48edba742898d67d6ce027f2d3fd2009a"
	clusterAfter             = "186e781f9dc488a351e44fccd9305ed50173a71ae314ea94c92103a4f870dbb0"
	wakeBefore               = "fa83ad8495ea432c0eff709cb1904b5fe01435fc8d1b958f24736954c8576bc7"
	wakeAfter                = "1114d62f8495ebf58858a174f7c4bde3f3f6cf537d7350c448079773ee3846b2"
	daemonBefore             = "e1890452cf47bf54af031171e51bb34e2751753f8eef71ee5436625dfd425f28"
	daemonAfter              = "5db02f3b22b161627ed3ba03d23edabf052684193a11165295882b1da08c9677"
	epistemicBeforeCanonical = "dfbf0b0d0e3aeea98d5c953e0bcb29d07cf6c5930b252385ee2af4b6172f8d85"
	epistemicBeforeLive      = "d178d97194a8ec59ec98b8e572e8adb067059c1322d444d0372eed2a52d5ecf4"
	epistemicAfter           = "3fff4b810ebf592f93addc41fc3c56cc42f9bbdaaa2157817b7f76949df69308"
	engineeringAfter         = "3e8351d1777c5e952a8a2079ebeaece799dd8afcbf48f096f25157e622880e04"
	engineeringID            = "mpm-seed-engineering-discipline"
)

func seedContent(t *testing.T, id string) string {
	t.Helper()
	for _, sd := range seed.SeedDirectives {
		if sd.StableID == id {
			return sd.Content
		}
	}
	t.Fatalf("seed %s missing", id)
	return ""
}

func insertOldSeed(t *testing.T, dm *internal.DatabaseManager, id, content, metadata string, version int) {
	t.Helper()
	_, err := dm.SQLDB().Exec(`
		INSERT INTO memories
		    (id, collection, content, tags, metadata, is_prime_directive, weight, confidence, retrieval_priority, importance, created_at, updated_at)
		VALUES (?, 'directives', ?, ?, ?, 1, 10, 1.0, 1.0, 1.0, 1792752092, 1792752092)`,
		id, content, `["prime_directive"]`, metadata)
	require.NoError(t, err)
	_, err = dm.SQLDB().Exec(`DELETE FROM memory_revisions WHERE memory_id = ?`, id)
	require.NoError(t, err)
	_, err = dm.SQLDB().Exec(`
		INSERT INTO memory_revisions (memory_id, version, content, weight, collection, is_long_term, created_at)
		VALUES (?, ?, ?, 10, 'directives', 0, 1792752092)`, id, version, content)
	require.NoError(t, err)
}

const seedMeta = `{"is_prime_directive":1,"scope":"global","provenance":{"agent":"mpm_ops_init","compute":"absolute","model":"direct","persona":"operator","source":"baseline_cognitive_bootstrap"}}`

func rowState(t *testing.T, dm *internal.DatabaseManager, id string) (content, metadata string, prime int, count, version int) {
	t.Helper()
	var d interface{ Scan(...any) error } = dm.SQLDB().QueryRow(
		`SELECT content, metadata, is_prime_directive FROM memories WHERE id = ?`, id)
	require.NoError(t, d.Scan(&content, &metadata, &prime))
	require.NoError(t, dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM memories WHERE id = ?`, id).Scan(&count))
	require.NoError(t, dm.SQLDB().QueryRow(
		`SELECT COALESCE(MAX(version),0) FROM memory_revisions WHERE memory_id = ?`, id).Scan(&version))
	return
}

func TestRationalisation_FreshInstallSeedsAllSixWithExactHashes(t *testing.T) {
	dm := newTestDM(t)
	first, err := seed.ApplyDirectives(dm)
	require.NoError(t, err)
	require.Len(t, seed.SeedDirectives, 6)
	require.Len(t, first.Created, 6)

	expected := map[string]string{
		seed.ReadWakeContextSeedID:             seed.ReadWakeContextV2SHA256,
		"mpm-seed-session-end-cluster-triage":  clusterAfter,
		"mpm-seed-wake-triage-policy":          wakeAfter,
		"mpm-seed-daemon-health":               daemonAfter,
		"mpm-seed-epistemic-compaction-policy": epistemicAfter,
		engineeringID:                          engineeringAfter,
	}
	for id, want := range expected {
		content, metadata, prime, count, version := rowState(t, dm, id)
		require.Equal(t, 1, count, "no duplicate row for %s", id)
		require.Equal(t, 1, prime, "prime flag preserved for %s", id)
		require.Equal(t, want, hash(content), "hash mismatch for %s", id)
		require.Contains(t, metadata, `"scope":"global"`)
		require.Contains(t, metadata, seed.DirectiveProvenanceSource)
		require.Equal(t, 1, version)
	}

	// Re-init is a no-op and does not restore an older wording.
	second, err := seed.ApplyDirectives(dm)
	require.NoError(t, err)
	require.Len(t, second.Skipped, 6)
	require.Empty(t, second.Created)
	thirdContent, _, _, count, version := rowState(t, dm, "mpm-seed-epistemic-compaction-policy")
	require.Equal(t, 1, count)
	require.Equal(t, 1, version)
	require.Equal(t, epistemicAfter, hash(thirdContent))
}

func TestRationalisation_NewSeedCreatedOnExistingInstallWithoutDuplicates(t *testing.T) {
	dm := newTestDM(t)
	// Simulate an existing install: all five original seeds, no engineering seed.
	for _, sd := range seed.SeedDirectives {
		if sd.StableID == engineeringID {
			continue
		}
		_, err := dm.SQLDB().Exec(`INSERT OR IGNORE INTO memories
			(id, collection, content, tags, metadata, is_prime_directive, weight, confidence, retrieval_priority, importance, created_at, updated_at)
			VALUES (?, 'directives', ?, ?, ?, 1, 10, 1.0, 1.0, 1.0, 1792752092, 1792752092)`,
			sd.StableID, sd.Content, `["prime_directive"]`, seedMeta)
		require.NoError(t, err)
	}
	first, err := seed.ApplyDirectives(dm)
	require.NoError(t, err)
	require.Contains(t, first.Created, engineeringID)
	_, _, prime, count, version := rowState(t, dm, engineeringID)
	require.Equal(t, 1, count)
	require.Equal(t, 1, prime)
	require.Equal(t, 1, version)
	second, err := seed.ApplyDirectives(dm)
	require.NoError(t, err)
	require.Contains(t, second.Skipped, engineeringID)
	require.NotContains(t, second.Created, engineeringID)
}

func TestRationalisation_ExplicitHashVersionAmendment(t *testing.T) {
	dm := newTestDM(t)
	// Use the real old cluster content for a clean cluster upgrade.
	oldCluster := "Before session_end: call list_active_clusters. For each unknown cluster that represents an unresolved critical failure, include its cluster_key and a one-line context note in the open_questions payload of session_end. This is how clusters survive the 7-day rolling-window decay — the agent explicitly carries forward what matters across session boundaries (and across vacations). Do NOT carry forward clusters that are snoozed (status=snoozed), resolved (status=resolved), or whose cluster_key appears in an active theory/decision (those are already tracked; re-mentioning is noise). Do NOT mix cluster_keys into commitments — commitments are promises of future labor, clusters are unresolved state of the system. The two fields have different semantics."
	require.Equal(t, clusterBefore, hash(oldCluster))
	insertOldSeed(t, dm, "mpm-seed-session-end-cluster-triage", oldCluster, seedMeta, 1)

	res, err := seed.AmendRegistrySeed(dm, "mpm-seed-session-end-cluster-triage", clusterBefore, 1, true)
	require.NoError(t, err)
	require.Equal(t, "would_apply", res.Status)
	content, _, _, _, version := rowState(t, dm, "mpm-seed-session-end-cluster-triage")
	require.Equal(t, clusterBefore, hash(content))
	require.Equal(t, 1, version)

	res, err = seed.AmendRegistrySeed(dm, "mpm-seed-session-end-cluster-triage", clusterBefore, 1, false)
	require.NoError(t, err)
	require.Equal(t, "applied", res.Status)
	require.Equal(t, clusterAfter, res.ToSHA256)
	require.Equal(t, 2, res.ToVersion)
	content, metadata, prime, count, version := rowState(t, dm, "mpm-seed-session-end-cluster-triage")
	require.Equal(t, 1, count)
	require.Equal(t, 1, prime)
	require.Equal(t, clusterAfter, hash(content))
	require.Equal(t, 2, version)
	require.Contains(t, metadata, `"scope":"global"`)
	require.Contains(t, metadata, seed.DirectiveProvenanceSource)
	require.Contains(t, metadata, `"seed_amendment"`)

	again, err := seed.AmendRegistrySeed(dm, "mpm-seed-session-end-cluster-triage", clusterBefore, 1, false)
	require.NoError(t, err)
	require.Equal(t, "already_applied", again.Status)
	_, _, _, count, version = rowState(t, dm, "mpm-seed-session-end-cluster-triage")
	require.Equal(t, 1, count)
	require.Equal(t, 2, version)
}

func TestRationalisation_DriftedLiveEpistemicRowProposalIsHashAndRevisionBound(t *testing.T) {
	dm := newTestDM(t)
	// The actual live drifted text, hash d178d971..., revision 1.
	live := "When the wake context reports epistemic_pressure.exceeded=true (typically from the canonical `epistemic-compaction` scheduled task; verify via `mpm tasks list`), run:\n\n  mpm call mpm_system --payload '{\"action\":\"compact\",\"params\":{\"force\":false,\"max_batches\":5}}'\n\nto drain eligible raw memories into lessons.\n\nforce=false is the safe reflex: the drain stops as soon as raw_count <= threshold. Do NOT pass force=true from a scheduled wake — that bypasses the pressure gate and is the explicit operator/agent choice, not a scheduled-task reflex. The 50-item per-batch cap and max_batches safety cap are not affected by force.\n\nInspect the response's stop_reason and raw_remaining:\n  - \"no_work\"              → no eligible raw memories\n  - \"completed\"            → eligible rows consumed; raw_remaining may be > 0 (ineligible rows do not count)\n  - \"threshold_reached\"    → pressure relieved; eligible rows may remain below the gate\n  - \"max_batches_reached\"  → safety cap hit; re-run next scheduled cycle to continue\n  - \"failure\"              → mid-drain batch failure; earlier batches are durable, log the failure_reason, do NOT retry inside the same wake\n\nsuccess=true does NOT mean raw_remaining == 0. success=false is set ONLY on a mid-drain batch failure. The wake is timely if overdue_secs <= 86400 (24h); beyond that it is stale — see mpm-seed-wake-triage-policy.\n\nThis directive is invoked by the canonical epistemic-compaction scheduled task. The scheduler only delivers the wake; it does NOT invoke compaction itself. The agent owns this reflex."
	require.Equal(t, epistemicBeforeLive, hash(live))
	insertOldSeed(t, dm, "mpm-seed-epistemic-compaction-policy", live, seedMeta, 1)

	// Wrong explicit guard must not write.
	bad, err := seed.AmendRegistrySeed(dm, "mpm-seed-epistemic-compaction-policy", epistemicBeforeCanonical, 1, false)
	require.NoError(t, err)
	require.Equal(t, "refused", bad.Status)
	require.Contains(t, bad.Detail, "explicit guard mismatch")
	content, _, _, _, version := rowState(t, dm, "mpm-seed-epistemic-compaction-policy")
	require.Equal(t, epistemicBeforeLive, hash(content))
	require.Equal(t, 1, version)

	// Correct live drift hash/revision applies the rationalised text.
	res, err := seed.AmendRegistrySeed(dm, "mpm-seed-epistemic-compaction-policy", epistemicBeforeLive, 1, false)
	require.NoError(t, err)
	require.Equal(t, "applied", res.Status)
	require.Equal(t, epistemicAfter, res.ToSHA256)
	content, _, _, count, version := rowState(t, dm, "mpm-seed-epistemic-compaction-policy")
	require.Equal(t, 1, count)
	require.Equal(t, epistemicAfter, hash(content))
	require.Equal(t, 2, version)
}

func TestRationalisation_AmendmentRefusalsAndAllowlist(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*internal.DatabaseManager)
		id    string
		sha   string
		ver   int
		want  string
	}{
		{"customised content", func(dm *internal.DatabaseManager) {
			insertOldSeed(t, dm, "mpm-seed-daemon-health", daemonBefore, seedMeta, 1)
			dm.SQLDB().Exec(`UPDATE memories SET content = content || ' operator note' WHERE id = ?`, "mpm-seed-daemon-health")
		}, "mpm-seed-daemon-health", daemonBefore, 1, "explicit guard mismatch"},
		{"wrong revision", func(dm *internal.DatabaseManager) {
			insertOldSeed(t, dm, "mpm-seed-daemon-health", daemonBefore, seedMeta, 2)
		}, "mpm-seed-daemon-health", daemonBefore, 1, "explicit guard mismatch"},
		{"soft deleted", func(dm *internal.DatabaseManager) {
			insertOldSeed(t, dm, "mpm-seed-daemon-health", daemonBefore, seedMeta, 1)
			dm.SQLDB().Exec(`UPDATE memories SET deleted_at = 1792753000 WHERE id = ?`, "mpm-seed-daemon-health")
		}, "mpm-seed-daemon-health", daemonBefore, 1, "soft-deleted"},
		{"missing row", func(dm *internal.DatabaseManager) {}, "mpm-seed-daemon-health", daemonBefore, 1, "no row with that id"},
		{"wake context excluded", func(dm *internal.DatabaseManager) {}, seed.ReadWakeContextSeedID, seed.ReadWakeContextV1SHA256, 1, "not an allowlisted"},
		{"ICP-001 excluded", func(dm *internal.DatabaseManager) {}, "ICP-001", strings.Repeat("a", 64), 1, "not an allowlisted"},
		{"bad hash shape", func(dm *internal.DatabaseManager) {}, "mpm-seed-daemon-health", "xyz", 1, "64 lowercase hex"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dm := newTestDM(t)
			tc.setup(dm)
			res, err := seed.AmendRegistrySeed(dm, tc.id, tc.sha, tc.ver, false)
			require.NoError(t, err)
			require.Equal(t, "refused", res.Status)
			require.Contains(t, res.Detail, tc.want)
		})
	}
}

func TestRationalisation_WordingAndLifecycleSemantics(t *testing.T) {
	ep := seedContent(t, "mpm-seed-epistemic-compaction-policy")
	require.Equal(t, epistemicAfter, hash(ep))
	require.Contains(t, ep, "PENDING lesson proposal, never a trusted lesson")
	require.Contains(t, ep, "only an operator promotion makes it durable knowledge")
	require.Contains(t, ep, "force=false")
	require.Contains(t, ep, "Never pass force=true from a wake")
	require.Contains(t, ep, "do not retry inside the same wake")
	require.Contains(t, ep, "retire it through the wake lifecycle")
	require.NotContains(t, ep, "into lessons")
	require.NotContains(t, ep, "record_global_rule")
	require.NotContains(t, ep, "Block 1")

	wt := seedContent(t, "mpm-seed-wake-triage-policy")
	require.Equal(t, wakeAfter, hash(wt))
	require.Contains(t, wt, "not by its delivery envelope")
	require.Contains(t, wt, "critical, urgent or immediate")
	require.Contains(t, wt, "retire it through the wake lifecycle")
	require.NotContains(t, wt, "record_global_rule")
	require.NotContains(t, wt, "MCP")
	require.NotContains(t, wt, "telemetry")

	cl := seedContent(t, "mpm-seed-session-end-cluster-triage")
	require.Equal(t, clusterAfter, hash(cl))
	require.Contains(t, cl, "capability your host exposes")
	require.Contains(t, cl, "mpm_system.list_clusters")
	require.Contains(t, cl, "open_questions")
	require.NotContains(t, cl, "list_active_clusters")

	dh := seedContent(t, "mpm-seed-daemon-health")
	require.Equal(t, daemonAfter, hash(dh))
	require.Contains(t, dh, "host-specific")
	require.Contains(t, dh, "does not mandate any service-manager command")
	require.NotContains(t, dh, "systemctl")
	require.NotContains(t, dh, "journalctl")
	require.NotContains(t, dh, "eCryptfs")

	eng := seedContent(t, engineeringID)
	require.Equal(t, engineeringAfter, hash(eng))
	for _, phrase := range []string{
		"simplest adequate solution", "reuse existing capabilities",
		"stay in scope", "safeguards proportionate", "delegated authority",
		"independent review", "stop when the acceptance criteria are met",
		"grants no new operational authority", "does not override explicit operator restrictions",
	} {
		require.Contains(t, eng, phrase)
	}
	require.Less(t, len(eng), 900, "engineering seed must stay concise")

	// Frozen seeds are unchanged.
	require.Equal(t, seed.ReadWakeContextV2SHA256, hash(seedContent(t, seed.ReadWakeContextSeedID)))
}

func TestRationalisation_ReadbackForOpenCodeAndHermes(t *testing.T) {
	dm := newTestDM(t)
	_, err := seed.ApplyDirectives(dm)
	require.NoError(t, err)
	for _, fw := range []string{"opencode", "hermes", ""} {
		got, err := dm.ReadDirectivesForFramework(fw)
		require.NoError(t, err)
		ids := map[string]string{}
		for _, d := range got {
			ids[d["id"].(string)] = d["content"].(string)
		}
		require.Len(t, ids, 6, "all six global seeds reach %q", fw)
		require.Equal(t, epistemicAfter, hash(ids["mpm-seed-epistemic-compaction-policy"]))
		require.Equal(t, engineeringAfter, hash(ids[engineeringID]))
		require.Equal(t, seed.ReadWakeContextV2SHA256, hash(ids[seed.ReadWakeContextSeedID]))
	}
}
