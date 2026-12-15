// amend_registry.go — narrow, explicitly bounded amendment of rationalised
// seed rows on existing installations.
//
// This is deliberately NOT general directive CRUD and does not reopen PR #297:
// the wake-context v1→v2 verb remains the only path for that row. Here the
// operator must name an allowlisted seed AND supply the exact content hash and
// revision version of the row being amended, so a customised or drifted row
// can never be silently replaced. Target text always comes from the registry;
// no caller-supplied content is accepted.
package seed

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// RationalisationAmendmentIDs is the complete allowlist for this verb.
// ICP-001 (operator-authored) and the #297 wake-context row are excluded.
var RationalisationAmendmentIDs = map[string]bool{
	"mpm-seed-session-end-cluster-triage":  true,
	"mpm-seed-wake-triage-policy":          true,
	"mpm-seed-daemon-health":               true,
	"mpm-seed-epistemic-compaction-policy": true,
}

// AmendRegistrySeed upgrades one allowlisted seed row in place. fromSHA256
// and fromVersion are explicit operator assertions about the live row; both
// must match before a write is attempted. dryRun performs every check.
func AmendRegistrySeed(dm interface{ SQLDB() *sql.DB }, id, fromSHA256 string, fromVersion int, dryRun bool) (SeedAmendmentResult, error) {
	result := SeedAmendmentResult{ID: id}

	if !RationalisationAmendmentIDs[id] {
		result.Status = "refused"
		result.Detail = "id is not an allowlisted rationalisation seed (use the #297 verb for wake-context; ICP-001 is operator-authored)"
		return result, nil
	}
	target, ok := seedByID(id)
	if !ok {
		result.Status = "refused"
		result.Detail = "target seed is absent from the registry"
		return result, nil
	}
	result.ToSHA256 = contentSHA256(target.Content)
	if len(fromSHA256) != 64 || strings.ToLower(fromSHA256) != fromSHA256 {
		result.Status = "refused"
		result.Detail = "from-sha256 must be 64 lowercase hex characters"
		return result, nil
	}
	if fromVersion < 1 {
		result.Status = "refused"
		result.Detail = "from-version must be a positive revision number"
		return result, nil
	}

	db := dm.SQLDB()
	if db == nil {
		return result, fmt.Errorf("seed.AmendRegistrySeed: db not initialized")
	}

	var content, collection, metadata string
	var prime int
	var deleted sql.NullInt64
	err := db.QueryRow(`SELECT content, collection, is_prime_directive, metadata, deleted_at FROM memories WHERE id = ?`,
		id).Scan(&content, &collection, &prime, &metadata, &deleted)
	if err == sql.ErrNoRows {
		result.Status = "refused"
		result.Detail = "no row with that id; 'mpm ops init directives' seeds new installations, it does not amend arbitrary rows"
		return result, nil
	}
	if err != nil {
		return result, fmt.Errorf("registry amendment lookup: %w", err)
	}
	result.FromSHA256 = contentSHA256(content)
	if deleted.Valid && deleted.Int64 > 0 {
		result.Status = "refused"
		result.Detail = "row is soft-deleted; revive it explicitly before amending"
		return result, nil
	}
	if prime != 1 || collection != "directives" {
		result.Status = "refused"
		result.Detail = fmt.Sprintf("not a registry prime directive (is_prime_directive=%d, collection=%q)", prime, collection)
		return result, nil
	}

	var meta struct {
		Scope      string `json:"scope"`
		Provenance struct {
			Source string `json:"source"`
		} `json:"provenance"`
	}
	if err := json.Unmarshal([]byte(metadata), &meta); err != nil {
		result.Status = "refused"
		result.Detail = fmt.Sprintf("unreadable metadata: %v", err)
		return result, nil
	}
	if meta.Provenance.Source != DirectiveProvenanceSource {
		result.Status = "refused"
		result.Detail = fmt.Sprintf("provenance source %q is not the registry seeder", meta.Provenance.Source)
		return result, nil
	}
	if meta.Scope != "" && meta.Scope != "global" {
		result.Status = "refused"
		result.Detail = fmt.Sprintf("scope %q is not the seeded global scope", meta.Scope)
		return result, nil
	}

	var version int
	if err := db.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM memory_revisions WHERE memory_id = ?`, id).Scan(&version); err != nil {
		return result, fmt.Errorf("registry amendment revision lookup: %w", err)
	}
	result.FromVersion = version

	if result.FromSHA256 == result.ToSHA256 {
		result.Status = "already_applied"
		result.ToVersion = version
		result.Detail = "already carries the rationalised content; nothing written"
		return result, nil
	}

	// The operator's explicit assertions must describe the row we just read.
	if fromSHA256 != result.FromSHA256 || fromVersion != version {
		result.Status = "refused"
		result.Detail = fmt.Sprintf("explicit guard mismatch: row has sha256=%s revision=%d, expected sha256=%s revision=%d; preserved for operator resolution",
			result.FromSHA256, version, fromSHA256, fromVersion)
		return result, nil
	}

	if dryRun {
		result.Status = "would_apply"
		result.ToVersion = version + 1
		result.Detail = "explicit hash/revision guard verified; no write in dry-run"
		return result, nil
	}

	var metaObj map[string]any
	if err := json.Unmarshal([]byte(metadata), &metaObj); err != nil {
		return result, fmt.Errorf("registry amendment metadata decode: %w", err)
	}
	metaObj["seed_amendment"] = map[string]any{
		"provider":     "mpm_ops_amend_registry_seed",
		"source":       "seeded_directive_rationalisation_2026_12_15",
		"from_sha256":  fromSHA256,
		"to_sha256":    result.ToSHA256,
		"from_version": fromVersion,
		"to_version":   version + 1,
		"at":           time.Now().UTC().Format(time.RFC3339),
	}
	newMeta, err := json.Marshal(metaObj)
	if err != nil {
		return result, fmt.Errorf("registry amendment metadata encode: %w", err)
	}

	tx, err := db.Begin()
	if err != nil {
		return result, fmt.Errorf("registry amendment begin: %w", err)
	}
	defer tx.Rollback()

	res, err := tx.Exec(`
		UPDATE memories
		   SET content = ?, metadata = ?, updated_at = ?
		 WHERE id = ? AND content = ? AND is_prime_directive = 1
		   AND collection = 'directives' AND (deleted_at IS NULL OR deleted_at = 0)`,
		target.Content, string(newMeta), time.Now().Unix(), id, content)
	if err != nil {
		return result, fmt.Errorf("registry amendment update: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return result, fmt.Errorf("registry amendment rows affected: %w", err)
	}
	if n != 1 {
		result.Status = "refused"
		result.Detail = "row changed concurrently; nothing written"
		return result, nil
	}

	var newVersion int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM memory_revisions WHERE memory_id = ?`, id).Scan(&newVersion); err != nil {
		return result, fmt.Errorf("registry amendment revision verify: %w", err)
	}
	if newVersion != version+1 {
		result.Status = "refused"
		result.Detail = fmt.Sprintf("revision trigger did not record version %d (got %d); rolled back", version+1, newVersion)
		return result, nil
	}
	if err := tx.Commit(); err != nil {
		return result, fmt.Errorf("registry amendment commit: %w", err)
	}

	result.Status = "applied"
	result.ToVersion = newVersion
	result.Detail = "rationalised content applied in place; stable id, prime flag, scope, tags and original provenance preserved"
	return result, nil
}
