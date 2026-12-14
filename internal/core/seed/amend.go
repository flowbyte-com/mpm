// amend.go — narrow, auditable amendment of one shipped prime directive.
//
// This is NOT general directive CRUD. It exists for exactly one row
// (mpm-seed-read-wake-context) and exactly one transition (the pristine
// version-1 seed to the version-2 runtime-independent-orientation text).
// It is reachable only from the operator CLI, never from MCP/gateway.
//
// Contract:
//   - the row id, is_prime_directive flag, collection, scope, tags, weight
//     and original provenance are preserved;
//   - the old content must match the known version-1 sha256 AND the stored
//     revision must be version 1 before anything is written;
//   - a row already carrying version-2 content is an idempotent no-op;
//   - customised, retired, non-prime or unknown state is refused and the
//     current hash/version are surfaced for operator resolution;
//   - the amendment is an in-place UPDATE, so the existing
//     memories_rev_au trigger records the new revision (provenance), and
//     an explicit seed_amendment metadata entry records why it changed.
package seed

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"
)

const (
	// ReadWakeContextSeedID is the one row this verb may amend.
	ReadWakeContextSeedID = "mpm-seed-read-wake-context"

	// ReadWakeContextV1SHA256 is the exact shipped version-1 content hash.
	ReadWakeContextV1SHA256 = "785d8ce35a232fe3d0713bc284a8d232e678c90de666511c49b6643666c2a222"

	// ReadWakeContextV2SHA256 is the exact corrected version-2 content hash.
	// It is the hash of the exact directive string (no trailing newline),
	// the same convention used for the version-1 hash above.
	ReadWakeContextV2SHA256 = "cb4d455376d334c1f7db96f176d605b79e9eb0e715734d4bcb975fad2dac99c2"

	// ReadWakeContextAmendmentVersion is the new memory_revisions version.
	ReadWakeContextAmendmentVersion = 2
)

// SeedAmendmentResult is the typed, auditable outcome of an amendment.
// Status is one of: would_apply, applied, already_applied, refused.
type SeedAmendmentResult struct {
	Status      string `json:"status"`
	ID          string `json:"id"`
	FromSHA256  string `json:"from_sha256,omitempty"`
	ToSHA256    string `json:"to_sha256"`
	FromVersion int    `json:"from_version,omitempty"`
	ToVersion   int    `json:"to_version,omitempty"`
	Detail      string `json:"detail,omitempty"`
}

func contentSHA256(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func seedByID(id string) (SeedDirective, bool) {
	for _, sd := range SeedDirectives {
		if sd.StableID == id {
			return sd, true
		}
	}
	return SeedDirective{}, false
}

// AmendReadWakeContextSeed upgrades a pristine version-1 row in place.
// dryRun performs every check and returns would_apply without writing.
func AmendReadWakeContextSeed(dm interface{ SQLDB() *sql.DB }, dryRun bool) (SeedAmendmentResult, error) {
	result := SeedAmendmentResult{ID: ReadWakeContextSeedID, ToSHA256: ReadWakeContextV2SHA256}

	target, ok := seedByID(ReadWakeContextSeedID)
	if !ok {
		result.Status = "refused"
		result.Detail = "target seed is absent from the registry"
		return result, nil
	}
	// Defensive: source text and the advertised hash must not drift apart.
	if got := contentSHA256(target.Content); got != ReadWakeContextV2SHA256 {
		result.Status = "refused"
		result.Detail = fmt.Sprintf("target content hash mismatch: source=%s advertised=%s", got, ReadWakeContextV2SHA256)
		return result, nil
	}

	db := dm.SQLDB()
	if db == nil {
		return result, fmt.Errorf("seed.AmendReadWakeContextSeed: db not initialized")
	}

	var content, collection, metadata string
	var prime int
	var deleted sql.NullInt64
	err := db.QueryRow(`SELECT content, collection, is_prime_directive, metadata, deleted_at FROM memories WHERE id = ?`,
		ReadWakeContextSeedID).Scan(&content, &collection, &prime, &metadata, &deleted)
	if err == sql.ErrNoRows {
		result.Status = "refused"
		result.Detail = "no row with that id; a fresh install seeds version 2 — use 'mpm ops init directives' to seed, not amend"
		return result, nil
	}
	if err != nil {
		return result, fmt.Errorf("amend lookup: %w", err)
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

	// Scope and provenance must still be the shipped ones. An operator
	// directive that merely reused the id is not ours to rewrite.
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
	if err := db.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM memory_revisions WHERE memory_id = ?`,
		ReadWakeContextSeedID).Scan(&version); err != nil {
		return result, fmt.Errorf("amend revision lookup: %w", err)
	}
	result.FromVersion = version

	// Already corrected: idempotent no-op, whatever the revision count.
	if result.FromSHA256 == ReadWakeContextV2SHA256 {
		result.Status = "already_applied"
		result.ToVersion = version
		result.Detail = "already carries version-2 content; nothing written"
		return result, nil
	}

	// Only a pristine version-1 row may be changed automatically.
	if result.FromSHA256 != ReadWakeContextV1SHA256 || version != 1 {
		result.Status = "refused"
		result.Detail = fmt.Sprintf("customised or unknown state (sha256=%s, revision=%d); preserved for operator resolution",
			result.FromSHA256, version)
		return result, nil
	}

	if dryRun {
		result.Status = "would_apply"
		result.ToVersion = ReadWakeContextAmendmentVersion
		result.Detail = "pristine version-1 row verified; no write in dry-run"
		return result, nil
	}

	// Add an explicit amendment record without disturbing the shipped
	// provenance, scope or prime marker.
	var metaObj map[string]any
	if err := json.Unmarshal([]byte(metadata), &metaObj); err != nil {
		return result, fmt.Errorf("amend metadata decode: %w", err)
	}
	metaObj["seed_amendment"] = map[string]any{
		"version":     ReadWakeContextAmendmentVersion,
		"from_sha256": ReadWakeContextV1SHA256,
		"to_sha256":   ReadWakeContextV2SHA256,
		"provider":    "mpm_ops_amend_seed",
		"source":      "seed_v2_runtime_independent_orientation",
		"at":          time.Now().UTC().Format(time.RFC3339),
	}
	newMeta, err := json.Marshal(metaObj)
	if err != nil {
		return result, fmt.Errorf("amend metadata encode: %w", err)
	}

	tx, err := db.Begin()
	if err != nil {
		return result, fmt.Errorf("amend begin: %w", err)
	}
	defer tx.Rollback()

	// Guard on the exact content and prime shape so a concurrent write
	// cannot be overwritten.
	res, err := tx.Exec(`
		UPDATE memories
		   SET content = ?, metadata = ?, updated_at = ?
		 WHERE id = ? AND content = ? AND is_prime_directive = 1
		   AND collection = 'directives' AND (deleted_at IS NULL OR deleted_at = 0)`,
		target.Content, string(newMeta), time.Now().Unix(),
		ReadWakeContextSeedID, content)
	if err != nil {
		return result, fmt.Errorf("amend update: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return result, fmt.Errorf("amend rows affected: %w", err)
	}
	if n != 1 {
		result.Status = "refused"
		result.Detail = "row changed concurrently; nothing written"
		return result, nil
	}

	// The AFTER UPDATE trigger must have recorded exactly the next revision.
	var newVersion int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM memory_revisions WHERE memory_id = ?`,
		ReadWakeContextSeedID).Scan(&newVersion); err != nil {
		return result, fmt.Errorf("amend revision verify: %w", err)
	}
	if newVersion != ReadWakeContextAmendmentVersion {
		result.Status = "refused"
		result.Detail = fmt.Sprintf("revision trigger did not record version %d (got %d); rolled back",
			ReadWakeContextAmendmentVersion, newVersion)
		return result, nil
	}
	if err := tx.Commit(); err != nil {
		return result, fmt.Errorf("amend commit: %w", err)
	}

	result.Status = "applied"
	result.ToVersion = newVersion
	result.Detail = "pristine version-1 seed amended in place; prime flag, id and provenance preserved"
	return result, nil
}
