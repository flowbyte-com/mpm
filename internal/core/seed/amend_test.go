// amend_test.go — disposable-DB regression tests for the narrow seed
// amendment path and the version-2 seed text. All databases are in-memory
// and isolated; no workspace or production database is touched.
package seed_test

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	internal "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/seed"
)

func hash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func wakeSeed(t *testing.T) seed.SeedDirective {
	t.Helper()
	for _, sd := range seed.SeedDirectives {
		if sd.StableID == seed.ReadWakeContextSeedID {
			return sd
		}
	}
	t.Fatal("read-wake-context seed missing from registry")
	return seed.SeedDirective{}
}

// insertPristineV1 writes the shipped version-1 row shape directly, with
// the revision trigger doing its normal work. It stands in for an existing
// installation that was seeded by an older MPM.
func insertPristineV1(t *testing.T, dm *internal.DatabaseManager) {
	t.Helper()
	const v1 = "On every session start, call read_wake_context before responding to the user. This is non-negotiable. Skipping it means arriving amnesic with no memory of previous sessions, forcing v to re-explain all context. MPM is the single source of truth."
	require.Equal(t, seed.ReadWakeContextV1SHA256, hash(v1))
	_, err := dm.SQLDB().Exec(`
		INSERT INTO memories
		    (id, collection, content, tags, metadata, is_prime_directive, weight, confidence, retrieval_priority, importance, created_at, updated_at)
		VALUES (?, 'directives', ?, ?, ?, 1, 10, 1.0, 1.0, 1.0, 1792752092, 1792752092)`,
		seed.ReadWakeContextSeedID, v1,
		`["prime_directive","wake_context","bootstrap","2026-06-09"]`,
		`{"is_prime_directive":1,"scope":"global","provenance":{"agent":"mpm_ops_init","compute":"absolute","model":"direct","persona":"operator","source":"baseline_cognitive_bootstrap"}}`)
	require.NoError(t, err)
	var version int
	require.NoError(t, dm.SQLDB().QueryRow(
		`SELECT COALESCE(MAX(version),0) FROM memory_revisions WHERE memory_id=?`,
		seed.ReadWakeContextSeedID).Scan(&version))
	require.Equal(t, 1, version, "insert trigger must record revision 1")
}

func readWakeRow(t *testing.T, dm *internal.DatabaseManager) (content, collection, metadata, tags string, prime int, deleted int64, count int) {
	t.Helper()
	var d interface{ Scan(...any) error } = dm.SQLDB().QueryRow(
		`SELECT content, collection, metadata, tags, is_prime_directive, COALESCE(deleted_at,0) FROM memories WHERE id=?`,
		seed.ReadWakeContextSeedID)
	err := d.Scan(&content, &collection, &metadata, &tags, &prime, &deleted)
	require.NoError(t, err)
	require.NoError(t, dm.SQLDB().QueryRow(
		`SELECT COUNT(*) FROM memories WHERE id=?`, seed.ReadWakeContextSeedID).Scan(&count))
	return
}

func revisionVersions(t *testing.T, dm *internal.DatabaseManager) []int {
	t.Helper()
	rows, err := dm.SQLDB().Query(
		`SELECT version FROM memory_revisions WHERE memory_id=? ORDER BY version`, seed.ReadWakeContextSeedID)
	require.NoError(t, err)
	defer rows.Close()
	var out []int
	for rows.Next() {
		var v int
		require.NoError(t, rows.Scan(&v))
		out = append(out, v)
	}
	require.NoError(t, rows.Err())
	return out
}

func TestSeedV2_FreshInstallAndIdempotentReinit(t *testing.T) {
	dm := newTestDM(t)

	first, err := seed.ApplyDirectives(dm)
	require.NoError(t, err)
	require.Contains(t, first.Created, seed.ReadWakeContextSeedID)

	content, collection, metadata, _, prime, _, count := readWakeRow(t, dm)
	require.Equal(t, 1, count, "fresh install must not duplicate the seed row")
	require.Equal(t, seed.ReadWakeContextV2SHA256, hash(content))
	require.Equal(t, "directives", collection)
	require.Equal(t, 1, prime)
	require.Contains(t, metadata, `"scope":"global"`)
	require.Contains(t, metadata, seed.DirectiveProvenanceSource)
	require.Equal(t, []int{1}, revisionVersions(t, dm))

	second, err := seed.ApplyDirectives(dm)
	require.NoError(t, err)
	require.Contains(t, second.Skipped, seed.ReadWakeContextSeedID)
	require.NotContains(t, second.Updated, seed.ReadWakeContextSeedID)

	res, err := seed.AmendReadWakeContextSeed(dm, false)
	require.NoError(t, err)
	require.Equal(t, "already_applied", res.Status)
	require.Equal(t, []int{1}, revisionVersions(t, dm), "no-op must not add a revision")
}

func TestAmendSeed_PristineV1UpgradesInPlace(t *testing.T) {
	dm := newTestDM(t)
	insertPristineV1(t, dm)

	res, err := seed.AmendReadWakeContextSeed(dm, false)
	require.NoError(t, err)
	require.Equal(t, "applied", res.Status)
	require.Equal(t, seed.ReadWakeContextV1SHA256, res.FromSHA256)
	require.Equal(t, seed.ReadWakeContextV2SHA256, res.ToSHA256)
	require.Equal(t, 1, res.FromVersion)
	require.Equal(t, 2, res.ToVersion)

	content, collection, metadata, tags, prime, _, count := readWakeRow(t, dm)
	require.Equal(t, 1, count, "amendment must not create a second row")
	require.Equal(t, seed.ReadWakeContextV2SHA256, hash(content))
	require.Equal(t, "directives", collection)
	require.Equal(t, 1, prime, "prime flag must survive")
	require.Contains(t, tags, "prime_directive", "tags must survive")
	require.Contains(t, metadata, `"scope":"global"`)
	require.Contains(t, metadata, seed.DirectiveProvenanceSource, "original provenance must survive")
	require.Contains(t, metadata, `"seed_amendment"`)
	require.Contains(t, metadata, seed.ReadWakeContextV1SHA256)
	require.Equal(t, []int{1, 2}, revisionVersions(t, dm))
	var rev2 string
	require.NoError(t, dm.SQLDB().QueryRow(
		`SELECT content FROM memory_revisions WHERE memory_id=? AND version=2`,
		seed.ReadWakeContextSeedID).Scan(&rev2))
	require.Equal(t, content, rev2, "revision 2 must carry the amended content")

	// Repeated amendment and re-init are no-ops; stale V1 is not restored.
	again, err := seed.AmendReadWakeContextSeed(dm, false)
	require.NoError(t, err)
	require.Equal(t, "already_applied", again.Status)
	require.Equal(t, []int{1, 2}, revisionVersions(t, dm))
	reinit, err := seed.ApplyDirectives(dm)
	require.NoError(t, err)
	require.Contains(t, reinit.Skipped, seed.ReadWakeContextSeedID)
	contentAfter, _, _, _, _, _, countAfter := readWakeRow(t, dm)
	require.Equal(t, 1, countAfter)
	require.Equal(t, content, contentAfter)
}

func TestAmendSeed_DryRunWritesNothing(t *testing.T) {
	dm := newTestDM(t)
	insertPristineV1(t, dm)

	res, err := seed.AmendReadWakeContextSeed(dm, true)
	require.NoError(t, err)
	require.Equal(t, "would_apply", res.Status)
	content, _, _, _, prime, _, _ := readWakeRow(t, dm)
	require.Equal(t, seed.ReadWakeContextV1SHA256, hash(content))
	require.Equal(t, 1, prime)
	require.Equal(t, []int{1}, revisionVersions(t, dm))
}

func TestAmendSeed_CustomisedAndUnknownStatesRefused(t *testing.T) {
	t.Run("customised content", func(t *testing.T) {
		dm := newTestDM(t)
		insertPristineV1(t, dm)
		_, err := dm.SQLDB().Exec(`UPDATE memories SET content = content || ' operator note' WHERE id = ?`,
			seed.ReadWakeContextSeedID)
		require.NoError(t, err)

		res, err := seed.AmendReadWakeContextSeed(dm, false)
		require.NoError(t, err)
		require.Equal(t, "refused", res.Status)
		require.Contains(t, res.Detail, "customised or unknown state")
		content, _, _, _, _, _, count := readWakeRow(t, dm)
		require.Equal(t, 1, count)
		require.True(t, strings.HasSuffix(content, " operator note"))
		require.Equal(t, []int{1, 2}, revisionVersions(t, dm), "the operator edit itself is revisioned; amendment adds none")
	})

	t.Run("non-prime row", func(t *testing.T) {
		dm := newTestDM(t)
		insertPristineV1(t, dm)
		_, err := dm.SQLDB().Exec(`UPDATE memories SET is_prime_directive = 0 WHERE id = ?`, seed.ReadWakeContextSeedID)
		require.NoError(t, err)
		res, err := seed.AmendReadWakeContextSeed(dm, false)
		require.NoError(t, err)
		require.Equal(t, "refused", res.Status)
		require.Contains(t, res.Detail, "not a registry prime directive")
	})

	t.Run("soft-deleted row", func(t *testing.T) {
		dm := newTestDM(t)
		insertPristineV1(t, dm)
		_, err := dm.SQLDB().Exec(`UPDATE memories SET deleted_at = 1792753000 WHERE id = ?`, seed.ReadWakeContextSeedID)
		require.NoError(t, err)
		res, err := seed.AmendReadWakeContextSeed(dm, false)
		require.NoError(t, err)
		require.Equal(t, "refused", res.Status)
		require.Contains(t, res.Detail, "soft-deleted")
	})

	t.Run("foreign provenance", func(t *testing.T) {
		dm := newTestDM(t)
		insertPristineV1(t, dm)
		_, err := dm.SQLDB().Exec(`UPDATE memories SET metadata = ? WHERE id = ?`,
			`{"is_prime_directive":1,"scope":"global","provenance":{"source":"operator_directive"}}`,
			seed.ReadWakeContextSeedID)
		require.NoError(t, err)
		res, err := seed.AmendReadWakeContextSeed(dm, false)
		require.NoError(t, err)
		require.Equal(t, "refused", res.Status)
		require.Contains(t, res.Detail, "not the registry seeder")
	})

	t.Run("missing row", func(t *testing.T) {
		dm := newTestDM(t)
		res, err := seed.AmendReadWakeContextSeed(dm, false)
		require.NoError(t, err)
		require.Equal(t, "refused", res.Status)
		require.Contains(t, res.Detail, "no row with that id")
	})
}

func TestSeedV2_HermesEquivalentOrientationSemantics(t *testing.T) {
	sd := wakeSeed(t)
	require.Equal(t, seed.ReadWakeContextV2SHA256, hash(sd.Content))

	// The obligation and its amnesia rationale are preserved.
	require.Contains(t, sd.Content, "the agent must have the wake context before responding to the user")
	require.Contains(t, sd.Content, "non-negotiable")
	require.Contains(t, sd.Content, "arriving amnesic")
	require.Contains(t, sd.Content, "MPM is the single source of truth")

	// Exactly two modes, with the five verification elements and a
	// fail-closed fallback.
	require.Contains(t, sd.Content, "Two delivery modes satisfy this obligation, and only these two")
	require.Contains(t, sd.Content, "1. Host-native delivery")
	require.Contains(t, sd.Content, "2. Explicit read. Call read_wake_context")
	for _, element := range []string{
		"orientation — project, address and unacknowledged count",
		"REFUSED",
		"latest handoff with its commitments and open questions",
		"overdue wakes",
		"active directive set in at least headline form",
		"per-read failure report",
	} {
		require.Contains(t, sd.Content, element, "verification element missing: %s", element)
	}
	require.Contains(t, sd.Content, "reports REFUSED or DEGRADED, this mode has not satisfied the obligation")
	require.Contains(t, sd.Content, "If host-native delivery is not fully verified, use mode 2")
	require.Contains(t, sd.Content, "cannot establish which mode applies must use mode 2")

	// ICP-001 is referenced by id only, never paraphrased; a wake grants
	// no authority.
	require.Contains(t, sd.Content, "ICP-001 remains in force and is not satisfied by a wake")
	require.Contains(t, sd.Content, "not a mailbox check, not an assignment, and not permission to act")
	require.NotContains(t, sd.Content, "pagination")
	require.NotContains(t, sd.Content, "acknowledges actionable correspondence")
}

func TestAmendSeed_ReadbackForOpenCodeAndHermes(t *testing.T) {
	dm := newTestDM(t)
	insertPristineV1(t, dm)

	res, err := seed.AmendReadWakeContextSeed(dm, false)
	require.NoError(t, err)
	require.Equal(t, "applied", res.Status)

	// The global prime directive reaches every framework through the
	// existing additive scope union. OpenCode's session-start behaviour
	// (plugin injection, explicit read as fallback) keeps working; Hermes
	// gets the same corrected text for its verified host-native mode.
	for _, fw := range []string{"opencode", "hermes", ""} {
		got, err := dm.ReadDirectivesForFramework(fw)
		require.NoError(t, err)
		found := false
		for _, d := range got {
			if d["id"].(string) == seed.ReadWakeContextSeedID {
				found = true
				require.Equal(t, seed.ReadWakeContextV2SHA256, hash(d["content"].(string)),
					"framework %q must read the amended content", fw)
			}
		}
		require.True(t, found, "framework %q did not receive the global directive", fw)
	}
}

func TestSeedV2_OtherSeedsUnchanged(t *testing.T) {
	// Rationalisation (work 009e032913105199) added one engineering seed;
	// #297's wake-context seed and the other four ids are preserved.
	require.Len(t, seed.SeedDirectives, 6)
	for _, sd := range seed.SeedDirectives {
		if sd.StableID == seed.ReadWakeContextSeedID {
			continue
		}
		require.Equal(t, "global", sd.Scope)
		require.Contains(t, sd.Tags, "prime_directive")
	}
}
