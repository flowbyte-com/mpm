package main

import (
	"encoding/json"
	"fmt"
	"github.com/flowbyte-com/mpm-core/usererror"
	"log/slog"
	"strconv"
	"strings"
	"time"

	mpminternal "github.com/flowbyte-com/mpm-core"
)

// ============================================================================
// Handler: gc (garbage collection / memory decay)
// ============================================================================

// gcOptions declares every option `mpm gc` accepts.
//
// The command read its arguments by SCANNING for known spellings, so an
// unrecognised option was silently ignored and the sweep RAN: `mpm gc
// --anything` performed the decay sweep over the operator's memories.
// The declaration below lets the shared helper reject it.
//
// The set is the scanner's set, exactly: --dry-run, --aggressive,
// --review, --purge, --shred-negative and --max-age=N, plus the --json
// output flag the command already honoured.
func gcOptions() []OptionSpec {
	return []OptionSpec{
		HelpOption,
		{Name: "json", Aliases: []string{"j"}, Usage: "Output JSON for tool integration", Kind: OptBool},
		{Name: "dry-run", Usage: "Report what would change, without changing it", Kind: OptBool},
		{Name: "aggressive", Usage: "Also decay long-term memories", Kind: OptBool},
		{Name: "review", Usage: "Soft-delete the dead and zombie memories", Kind: OptBool},
		{Name: "purge", Usage: "Hard-delete the reviewed memories", Kind: OptBool},
		{Name: "shred-negative", Usage: "Hard-delete negative-weight memories", Kind: OptBool},
		{Name: "max-age", Usage: "The age, in hours, above which a memory is dead", Kind: OptInt, ValueName: "N", ValueForm: "=N", DefaultText: "default 24"},
		{Name: "manifest", Usage: "Reviewed-candidate manifest for hard deletion", Kind: OptString},
		{Name: "approval", Usage: "Approved manifest digest for hard deletion", Kind: OptString},
	}
}

func handleGC(args []string) int {
	// An unrecognised option is rejected BEFORE the sweep runs. The
	// command used to ignore it and decay the operator's memories.
	if rc := RejectUnknownOptionInArgs("gc", "mpm gc [options]", gcOptions(), args); rc != 0 {
		return rc
	}

	jsonOutput, _ := ExtractJSONFlag(args)
	dryRun := false
	aggressive := false
	review := false
	purge := false
	maxAgeHours := 24
	manifestPath := ""
	approvalDigest := ""
	_ = aggressive // retained as a compatibility flag; runtime ageing is disabled

	for _, arg := range args {
		if arg == "--dry-run" {
			dryRun = true
		}
		if arg == "--aggressive" {
			aggressive = true
		}
		if arg == "--review" {
			review = true
		}
		if arg == "--purge" {
			purge = true
		}
		if arg == "--shred-negative" {
			dryRun = false // explicit override to allow actual shredding
		}
		if strings.HasPrefix(arg, "--max-age=") {
			fmt.Sscanf(arg, "--max-age=%d", &maxAgeHours)
		}
		if strings.HasPrefix(arg, "--manifest=") {
			manifestPath = strings.TrimPrefix(arg, "--manifest=")
		}
		if strings.HasPrefix(arg, "--approval=") {
			approvalDigest = strings.TrimPrefix(arg, "--approval=")
		}
	}

	dm := getDB()
	if dm == nil {
		return 1
	}

	// --shred-negative: hard-delete negative-weight memories that have a proven theory
	if shredNegative := func() bool {
		for _, arg := range args {
			if arg == "--shred-negative" {
				return true
			}
		}
		return false
	}(); shredNegative {
		if !dryRun && (manifestPath == "" || approvalDigest == "") {
			usererror.Error("gc --shred-negative requires --manifest and --approval")
			return 1
		}
		negMemories, err := dm.GetNegativeWeightMemories()
		if err != nil {
			// Fail closed. The previous shape printed the error and then
			// fell through to "No negative-weight memories found." with
			// exit 0 — a failed READ reported as a successful empty scan.
			usererror.Error("gc --shred-negative: could not read negative-weight memories: %v", err)
			return 1
		}
		if len(negMemories) == 0 {
			fmt.Println("No negative-weight memories found.")
			return 0
		}
		fmt.Printf("Found %d negative-weight memories:\n\n", len(negMemories))
		var shredded, shredFailures int
		for _, m := range negMemories {
			id, _ := m["id"].(string)
			weight, _ := m["weight"].(int)
			theory, err := dm.GetProvenTheoryForMemory(id)
			if err != nil {
				usererror.Warn("error checking theory: %s: %v", id, err)
				shredFailures++
				continue
			}
			if theory != nil {
				if dryRun {
					fmt.Printf("  [%s] weight=%d → WOULD SHRED (proven theory %s)\n", id, weight, theory["id"])
				} else {
					if err := dm.ShredMemory(id); err != nil {
						usererror.Warn("shred error: %s: %v", id, err)
						shredFailures++
						continue
					}
					fmt.Printf("  [%s] weight=%d → SHREDDED (proven theory %s)\n", id, weight, theory["id"])
					shredded++
				}
			} else {
				fmt.Printf("  [%s] weight=%d → SKIP (no proven theory)\n", id, weight)
			}
		}
		if !dryRun && shredded > 0 {
			fmt.Printf("\nShredded %d memories with proven theories.\n", shredded)
		}
		if shredFailures > 0 {
			// A partially-failed destructive sweep must not read as a
			// clean one.
			usererror.Error("gc --shred-negative: %d memory/memories could NOT be shredded; the store is NOT fully swept", shredFailures)
			return 1
		}
		return 0
	}

	now := time.Now()
	// Key name MUST be "updated_at" — the cooldown SQL reads $.updated_at
	// (handlers.go:960) and the "Skipped: last gc was X" branch (line 968)
	// reads lastGC["updated_at"]. A previous version used "timestamp" here,
	// which made the cooldown check permanently see NULL (json_extract on a
	// missing key returns NULL → the < comparison short-circuits → every
	// GC run reported rowsAffected=0 and printed "Skipped"). Fixed 2026-06-26.
	gcTimestampJSON, _ := json.Marshal(map[string]string{"updated_at": now.Format(time.RFC3339)})

	// Dry runs are read-only — they don't claim the cooldown. Otherwise a
	// user inspecting the dead-memory preview would block their next real
	// GC for 24h. The cooldown is only meaningful for runs that mutate
	// state (decay writes, purge, review soft-deletes).
	if !dryRun {
		// Atomic frequency cap: claim the GC slot by lazy-initialising the
		// last_gc_at row, then doing a compare-and-swap against its timestamp.
		// The previous plain UPDATE returned 0 rowsAffected on a fresh DB (no
		// row existed) which the engine then misread as "cooldown active",
		// silently aborting the maintenance loop. The upsert pattern fixes this:
		//   - row missing                  → INSERT happens           → rowsAffected=1 (claim)
		//   - row exists, no updated_at    → UPDATE fires (no timestamp to gate on) → rowsAffected=1 (claim)
		//   - row exists, old timestamp    → ON CONFLICT UPDATE fires  → rowsAffected=1 (claim)
		//   - row exists, hot timestamp    → ON CONFLICT UPDATE no-ops → rowsAffected=0 (skip)
		//   - operator deleted             → next run self-heals      → rowsAffected=1 (claim)
		// The empty-JSON case ('{}') used to silently no-op because json_extract
		// on a missing key returns NULL, and `NULL < <anything>` is NULL (falsy),
		// short-circuiting the WHERE clause. Adding the explicit IS NULL clause
		// treats "no timestamp" as "claim it" — same semantic as a fresh row.
		// The cooldown check is inside the DO UPDATE WHERE clause so the
		// atomicity of the compare-and-swap is preserved across concurrent
		// GC invocations.
		result, err := dm.ExecTracked(`
			INSERT INTO system_config (key, raw_json, content_hash)
			VALUES ('last_gc_at', ?, '')
			ON CONFLICT(key) DO UPDATE SET
			  raw_json = excluded.raw_json,
			  updated_at = CAST(strftime('%s','now') AS INTEGER)
			WHERE (
			  system_config.raw_json IS NULL
			  OR json_extract(system_config.raw_json, '$.updated_at') IS NULL
			  OR datetime(json_extract(system_config.raw_json, '$.updated_at')) < datetime('now', '-' || ? || ' hours')
			)
		`, 5, string(gcTimestampJSON), strconv.Itoa(maxAgeHours))
		if err != nil {
			usererror.Error("gc: cooldown claim: %v", err)
			return 1
		}
		rowsAffected, _ := result.RowsAffected()
		if rowsAffected == 0 {
			// last_gc_at was updated by another process while we were working — skip this run.
			// Re-read and report the actual last GC time.
			lastGC, _ := dm.GetSystemConfig("last_gc_at")
			if updatedAt, ok := lastGC["updated_at"].(string); ok {
				if last, parseErr := time.Parse(time.RFC3339, updatedAt); parseErr == nil {
					fmt.Printf("Skipped: last gc was %s\n", last.Format("2006-01-02 15:04"))
					return 0
				}
			}
			fmt.Println("Skipped: recent GC detected")
			return 0
		}
		// Atomic update succeeded — we have the lock. Proceed with GC.
		// Note: all subsequent work happens AFTER this atomic check-and-set.
	}

	// Purge mode: hard delete old reviewed memories and exit.
	//
	// deleted_at is stored as INTEGER Unix epoch (matches expires_at).
	// Comparison is integer-vs-integer via strftime('%s','now', ...).
	// ROLLBACK WARNING: SQLite compares INTEGER < TEXT as TRUE regardless
	// of value. If you revert the Go binary that writes deleted_at as
	// integer, FIRST run the reverse migration or every soft-deleted row
	// in the database will be shredded by this sweep:
	//
	//   UPDATE memories
	//   SET deleted_at = datetime(deleted_at, 'unixepoch')
	//   WHERE typeof(deleted_at) = 'integer';
	if purge && !dryRun {
		if manifestPath == "" || approvalDigest == "" {
			usererror.Error("gc --purge requires --manifest and --approval for hard deletion")
			return 1
		}
		dmManager, ok := dm.(*mpminternal.DatabaseManager)
		if !ok {
			usererror.Error("gc --purge requires the shared DatabaseManager")
			return 1
		}
		m, err := mpminternal.ReadManifest(manifestPath)
		if err != nil {
			usererror.Error("gc --purge: %v", err)
			return 1
		}
		if m.ManifestDigest != approvalDigest {
			usererror.Error("gc --purge: approval digest does not match manifest")
			return 1
		}
		rel, err := releaseIdentity()
		if err != nil {
			usererror.Error("gc --purge: %v", err)
			return 1
		}
		purged, err := mpminternal.ApplyApprovedRetention(dmManager, manifestPath, "hard_delete", rel, time.Now(), false)
		if err != nil {
			usererror.Error("gc --purge: %v", err)
			return 1
		}
		fmt.Printf("Purged %d approved candidate(s)\n", purged)
		return 0
	}
	if purge && dryRun {
		// Surface the purge intent without writing.
		fmt.Println("Dry run: --purge would hard-delete soft-deleted memories older than 30 days.")
	}

	// A failed maintenance sweep must be visible in the RUN, not only in a
	// structured log line: `mpm ops gc` exiting 0 while a requested sweep
	// did nothing reads as "the store is clean" when it is not. The sweep
	// is not fatal to the rest of the pass (decay and review still run),
	// but it is counted and the command exits non-zero.
	maintenanceFailures := 0
	pruneFailed := func(what string, err error) {
		maintenanceFailures++
		slog.Warn(what+" prune failed", "error", err.Error())
		usererror.Error("gc: %s prune failed: %v", what, err)
	}

	// Audit log retention sweep — drop entries older than 30 days. Wired
	// into the GC cycle rather than a separate cron because GC is the
	// canonical cleanup pass and we want one place to tune retention.
	if !dryRun {
		if pruned, err := dm.PruneAuditLog(30); err != nil {
			pruneFailed("audit log", err)
		} else if pruned > 0 {
			fmt.Printf("Pruned %d audit log entries older than 30 days\n", pruned)
		}

		// Session handoffs retention sweep — 90 days. Handoffs are
		// higher-signal, lower-volume than audit log, so they get a longer
		// retention window. The next session may need to look back more than
		// 30 days to understand a long-running project.
		if pruned, err := dm.PruneHandoffs(90); err != nil {
			pruneFailed("session handoffs", err)
		} else if pruned > 0 {
			fmt.Printf("Pruned %d session handoffs older than 90 days\n", pruned)
		}

		// Cascade outbox retention sweep — 30 days. Terminal intents
		// (materialized/failed) accumulate monotonically with every
		// shred event; without a sweep the table grows forever.
		if pruned, err := dm.PruneCascadeOutbox(30); err != nil {
			pruneFailed("cascade outbox", err)
		} else if pruned > 0 {
			fmt.Printf("Pruned %d terminal cascade intents older than 30 days\n", pruned)
		}
	}

	// Capture monotonic clock offset once at start of GC run to prevent clock-rollback exploits.
	// Using a captured "now" ensures all time calculations within this GC pass use the same
	// reference point, even if the system clock goes backward mid-run.
	// MH-001A: normal CLI GC no longer applies or proposes runtime-derived
	// weight ageing. Candidate reporting is based on current persisted state
	// only; the stability-tier ageing step belongs to explicit maintenance.
	var deadMemories []map[string]interface{}
	updated, scanned := 0, 0
	rows, err := dm.SQLDB().Query(`SELECT m.id, SUBSTR(m.content, 1, 60), m.weight FROM memories m
		WHERE m.deleted_at IS NULL AND m.weight <= 0 AND NOT ` + mpminternal.ProtectedWithKeepM + ` LIMIT 50`)
	if err != nil {
		usererror.Error("gc: could not read the dead-memory preview: %v", err)
		return 1
	}
	for rows.Next() {
		scanned++
		var id, content string
		var weight int
		if err := rows.Scan(&id, &content, &weight); err != nil {
			rows.Close()
			usererror.Error("gc: could not scan the dead-memory preview: %v", err)
			return 1
		}
		deadMemories = append(deadMemories, map[string]interface{}{
			"id": id, "content": content, "weight": weight,
		})
	}
	rows.Close()

	// --review mode: soft-delete all dead and zombie memories (LTM already excluded above).
	// Also catches existing zombies (weight <= 0 from previous GC runs that were never cleaned).
	if review && !dryRun {
		softDeleted, softDeleteFailures := 0, 0
		for _, m := range deadMemories {
			id, _ := m["id"].(string)
			res, err := dm.ExecTracked(`UPDATE memories SET deleted_at = CAST(strftime('%s','now') AS INTEGER) WHERE id = ? AND deleted_at IS NULL`, 5, id)
			if err != nil {
				softDeleteFailures++
				slog.Warn("gc soft-delete failed", "id", id, "error", err)
				usererror.Error("gc --review: soft-delete %s failed: %v", id, err)
				continue
			}
			// Count what actually changed, not what was attempted. A
			// row that was already tombstoned (deleted concurrently)
			// matches no row under the `deleted_at IS NULL` guard and is
			// neither a soft-delete nor a failure.
			n, err := res.RowsAffected()
			if err != nil {
				softDeleteFailures++
				slog.Warn("gc soft-delete row count unavailable", "id", id, "error", err)
				usererror.Error("gc --review: cannot confirm the soft-delete of %s: %v", id, err)
				continue
			}
			if n > 0 {
				softDeleted++
			}
		}
		// Clean any lingering zombies not caught by this pass
		if _, err := dm.ExecTracked(`UPDATE memories SET deleted_at = CAST(strftime('%s','now') AS INTEGER) WHERE weight <= 0 AND is_long_term = 0 AND deleted_at IS NULL`, 5); err != nil {
			softDeleteFailures++
			slog.Warn("gc zombie cleanup failed", "error", err)
			usererror.Error("gc --review: zombie cleanup failed: %v", err)
		}
		// Report what actually happened. The previous shape printed
		// len(deadMemories) — the number ATTEMPTED — so a failed update
		// was reported as a successful soft delete.
		if softDeleted > 0 {
			fmt.Printf("Soft-deleted %d dead memories\n", softDeleted)
		}
		if softDeleteFailures > 0 {
			fmt.Printf("%d dead memories could NOT be soft-deleted\n", softDeleteFailures)
			maintenanceFailures += softDeleteFailures
		}
	}

	// Update last_gc_at timestamp
	if !dryRun {
		dm.SaveSystemConfig("last_gc_at", string(gcTimestampJSON), "", "")
	}

	// Output
	if jsonOutput {
		type gcResult struct {
			Scanned             int                      `json:"scanned"`
			Updated             int                      `json:"updated"`
			DeadCount           int                      `json:"dead_count"`
			DeadMemories        []map[string]interface{} `json:"dead_memories,omitempty"`
			DryRun              bool                     `json:"dry_run"`
			MaintenanceFailures int                      `json:"maintenance_failures"`
		}
		result := gcResult{
			Scanned:             scanned,
			Updated:             updated,
			DeadCount:           len(deadMemories),
			DeadMemories:        deadMemories,
			DryRun:              dryRun,
			MaintenanceFailures: maintenanceFailures,
		}
		data, _ := json.Marshal(result)
		fmt.Println(string(data))
	} else {
		fmt.Printf("Scanned: %d | Updated: %d | Dead: %d\n", scanned, updated, len(deadMemories))
		if len(deadMemories) > 0 {
			fmt.Println("\nDead memories (weight <= 0):")
			for _, m := range deadMemories {
				content := m["content"].(string)
				if len(content) > 60 {
					content = content[:60] + "…"
				}
				fmt.Printf("  [%s] %s\n", m["id"].(string)[:8], content)
			}
		}
	}
	if maintenanceFailures > 0 {
		usererror.Error("gc: %d maintenance operation(s) failed; the store is NOT fully swept (see messages above)", maintenanceFailures)
		return 1
	}
	return 0
}

// computeDecay returns the weight decay amount for a memory.
// All math is float64; only the final value is truncated on DB write.
// Uses a pre-captured "now" timestamp to prevent clock-rollback exploits.
//
// F-D1: `runtimeSecondsSinceAccess` replaces wall-clock `daysSinceAccess`.
// Decay advances only on accumulated scheduler/CLI runtime, never on
// calendar downtime. Wall-clock vacay cannot decay memory; active
// runtime still does. The accrual step happens before this function is
// called so the counter already reflects bounded runtime since last
// access.
func computeDecay(weight float64, runtimeSecondsSinceAccess float64, isLongTerm bool, createdAt *time.Time, aggressive bool, now time.Time) float64 {
	multiplier := 1.0
	if aggressive {
		multiplier = 2.0
	}
	runtimeDays := runtimeSecondsSinceAccess / 86400.0

	if isLongTerm {
		return runtimeDays * 0.01 * multiplier
	}
	if weight >= 10 {
		return runtimeDays * 0.02 * multiplier
	}
	if weight >= 5 {
		return runtimeDays * 0.05 * multiplier
	}

	// Low-weight: decay scales with age (newer = faster decay)
	ageFactor := 1.0
	if createdAt != nil {
		// Use the captured monotonic reference: runtime-days since
		// creation. Note that createdAt is set to wall-clock insertion
		// time, so this is effectively "process uptime + wall-clock from
		// creation to first boot" — bounded enough for age-factor purposes.
		runtimeDaysSinceCreated := now.Sub(*createdAt).Seconds() / 86400.0
		if runtimeDaysSinceCreated > 30.0 {
			ageFactor = 1.0
		} else {
			ageFactor = runtimeDaysSinceCreated / 30.0
		}
	}
	baseDecay := 0.1 + 0.2*ageFactor
	return runtimeDays * baseDecay * multiplier
}

// handleRestore recovers a soft-deleted memory by clearing deleted_at and preserving
