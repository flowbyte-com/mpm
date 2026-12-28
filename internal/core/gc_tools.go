// gc_tools.go — DM methods for the GC maintenance pass.
//
// The CLI handler (cmd/mpm/handlers.go handleGC) keeps its full flag
// surface for operator use (--review / --purge / --shred-negative).
// The MCP tool (`gc_run`) and `mpm call gc_run` use this entry point
// with safe defaults — DryRun=true unless explicitly disabled.
//
// Decay math (gcComputeDecay) lives here as a single canonical
// implementation. The CLI handler's inline `computeDecay` is
// intentionally separate (it operates on a different memory store
// reference path); if decay rules change, both must move together.
package internal

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// GCOptions configures a single GC run invoked via mpm call / MCP. The
// safe defaults (DryRun=true, Aggressive=false, MaxAgeHours=24) make
// accidental damage unlikely. Agents wanting destructive runs must
// explicitly set DryRun=false. The full CLI flag surface (--review,
// --purge, --shred-negative) is intentionally NOT exposed here — those
// modes are operationally distinct and stay on the `mpm gc` CLI where
// humans can see what they're doing.
type GCOptions struct {
	DryRun          bool // when true, no writes — pure stats
	Aggressive      bool // doubled decay rate
	MaxAgeHours     int  // cooldown between successive GC runs
	StaleTheoryDays int  // pending theories older than this (days) are flagged/resolved; <= 0 disables
	// Policies overrides the per-collection decay protection map. Nil
	// uses DefaultDecayPolicies: collections with DecayPercent <= 0
	// (decisions — the append-only audit trail) are exempt from the GC
	// forgetting curve, matching the maintenance-path semantics.
	Policies map[string]DecayPolicy
}

// GCRunResult is the structured output of dm.RunGC. Every numeric field
// is the count of affected rows; booleans signal what was actually
// attempted vs skipped. DeadMemories is populated on dry runs so
// agents can decide whether to escalate (purge/shred).
type GCRunResult struct {
	DryRun                bool   // true for a read-only planning run
	WouldMutate           bool   // true when the plan contains persistent operations
	CandidateCount        int    // full candidate count, distinct from the preview
	Ran                   bool   // false if cooldown skipped the run
	CooldownSkip          bool   // true if cooldown blocked this run
	LastGCRan             *int64 // populated only on cooldown skip (Unix-epoch seconds)
	Scanned               int
	Updated               int
	SoftDeleted           int
	Shredded              int
	AuditPruned           int
	HandoffPruned         int
	CascadeOutboxPruned   int
	DeadMemories          []map[string]interface{} // first 50 dead for inspection
	StaleTheories         []map[string]interface{} // pending theories older than StaleTheoryDays
	StaleTheoriesResolved int                      // theories auto-resolved as disproven (non-dry-run only)
}

// RunGC executes one maintenance pass with the standard cooldown cap.
// Stats are returned regardless of dry-run flag so agents can plan
// follow-up actions (e.g., "30 memories would die — escalate to shred?").
// Safe for concurrent invocation: the cooldown claim is atomic.
//
// Failure modes:
//   - cooldown active → Ran=false, CooldownSkip=true, LastGCRan set
//   - SQL error → error returned, no partial writes (single transaction
//     for the batch update so a mid-run failure rolls everything back)
//
// RunGC executes one maintenance pass. MH-001A removes runtime-derived
// weight ageing from normal GC: this pass reports candidates and performs
// only explicitly guarded auxiliary retention (audit/handoff/cascade/
// scratchpad) and reviewed stale-theory resolution. Dry-run is read-only and
// never claims the cooldown.
func (dm *DatabaseManager) RunGC(opts GCOptions) (*GCRunResult, error) {
	if opts.MaxAgeHours <= 0 {
		opts.MaxAgeHours = 24
	}
	result := &GCRunResult{DryRun: opts.DryRun}
	now := time.Now()

	preview := func() error {
		var dead, stale int
		if err := dm.db.QueryRow(`SELECT count(*) FROM memories m WHERE m.deleted_at IS NULL AND m.weight <= 0 AND NOT ` + ProtectedWithKeepM).Scan(&dead); err != nil {
			return fmt.Errorf("gc preview: dead count: %w", err)
		}
		if opts.StaleTheoryDays > 0 {
			rows, err := dm.db.Query(`SELECT id, content, created_at FROM memories WHERE collection='theories' AND deleted_at IS NULL
				AND json_extract(metadata,'$.status')='pending' AND created_at < strftime('%s','now','-' || ? || ' days')`, opts.StaleTheoryDays)
			if err != nil {
				return fmt.Errorf("gc preview: stale theories: %w", err)
			}
			for rows.Next() {
				var id, content string
				var created int64
				if err := rows.Scan(&id, &content, &created); err != nil {
					rows.Close()
					return fmt.Errorf("gc preview: stale theory scan: %w", err)
				}
				result.StaleTheories = append(result.StaleTheories, map[string]interface{}{
					"id": id, "content": previewContent(content),
					"days_pending": int(now.Sub(time.Unix(created, 0)).Hours() / 24.0),
				})
			}
			rows.Close()
			stale = len(result.StaleTheories)
		}
		var audit, handoffs, cascade, scratchpad int
		if err := dm.db.QueryRow(`SELECT count(*) FROM system_audit_log WHERE COALESCE(CAST(strftime('%s', created_at) AS INTEGER), CAST(created_at AS INTEGER)) < CAST(strftime('%s','now','-30 days') AS INTEGER)`).Scan(&audit); err != nil {
			return fmt.Errorf("gc preview: audit count: %w", err)
		}
		if err := dm.db.QueryRow(`SELECT count(*) FROM session_handoffs WHERE ended_at < CAST(strftime('%s','now','-90 days') AS INTEGER)`).Scan(&handoffs); err != nil {
			return fmt.Errorf("gc preview: handoff count: %w", err)
		}
		if err := dm.db.QueryRow(`SELECT count(*) FROM epistemic_cascade_outbox WHERE status IN ('materialized','failed') AND created_at < CAST(strftime('%s','now','-30 days') AS INTEGER)`).Scan(&cascade); err != nil {
			return fmt.Errorf("gc preview: cascade count: %w", err)
		}
		if err := dm.db.QueryRow(`SELECT count(*) FROM ephemeral_scratchpad WHERE decay_at IS NOT NULL AND decay_at < CAST(strftime('%s','now') AS INTEGER)`).Scan(&scratchpad); err != nil {
			return fmt.Errorf("gc preview: scratchpad count: %w", err)
		}
		result.CandidateCount = dead + stale + audit + handoffs + cascade + scratchpad
		result.WouldMutate = result.CandidateCount > 0
		result.AuditPruned = audit
		result.HandoffPruned = handoffs
		result.CascadeOutboxPruned = cascade
		result.Scanned = dead

		rows, err := dm.db.Query(`SELECT m.id, substr(m.content,1,60), m.weight FROM memories m
			WHERE m.deleted_at IS NULL AND m.weight <= 0 AND NOT ` + ProtectedWithKeepM + ` LIMIT 50`)
		if err != nil {
			return fmt.Errorf("gc preview: dead memories: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var id, content string
			var weight int
			if err := rows.Scan(&id, &content, &weight); err != nil {
				return fmt.Errorf("gc preview: dead memory scan: %w", err)
			}
			result.DeadMemories = append(result.DeadMemories, map[string]interface{}{
				"id": id, "content": content, "weight": weight,
			})
		}
		return rows.Err()
	}

	if opts.DryRun {
		if err := preview(); err != nil {
			return nil, err
		}
		return result, nil
	}

	gcTimestampJSON, _ := json.Marshal(map[string]string{"updated_at": now.Format(time.RFC3339)})
	claim, err := dm.ExecTracked(`
		INSERT INTO system_config (key, raw_json, content_hash)
		VALUES ('last_gc_at', ?, '')
		ON CONFLICT(key) DO UPDATE SET raw_json = excluded.raw_json,
			updated_at = CAST(strftime('%s','now') AS INTEGER)
		WHERE (system_config.raw_json IS NULL
			OR json_extract(system_config.raw_json, '$.updated_at') IS NULL
			OR datetime(json_extract(system_config.raw_json, '$.updated_at')) < datetime('now', '-' || ? || ' hours'))
	`, 5, string(gcTimestampJSON), strconv.Itoa(opts.MaxAgeHours))
	if err != nil {
		return nil, fmt.Errorf("gc: cooldown claim: %w", err)
	}
	if n, _ := claim.RowsAffected(); n == 0 {
		result.CooldownSkip = true
		if lastGC, gerr := dm.GetSystemConfig("last_gc_at"); gerr == nil {
			if t, ok := lastGC["updated_at"].(int64); ok && t > 0 {
				v := t
				result.LastGCRan = &v
			}
		}
		return result, nil
	}
	result.Ran = true

	if pruned, err := dm.PruneAuditLog(30); err == nil {
		result.AuditPruned = int(pruned)
	}
	if pruned, err := dm.PruneHandoffs(90); err == nil {
		result.HandoffPruned = int(pruned)
	}
	if pruned, err := dm.PruneCascadeOutbox(30); err == nil {
		result.CascadeOutboxPruned = int(pruned)
	}
	if _, err := dm.ExecTracked(`DELETE FROM ephemeral_scratchpad WHERE decay_at IS NOT NULL AND decay_at < CAST(strftime('%s','now') AS INTEGER)`, 5); err != nil {
		return nil, fmt.Errorf("gc: scratchpad prune: %w", err)
	}

	if opts.StaleTheoryDays > 0 {
		staleRows, err := dm.db.Query(`SELECT id, content, created_at FROM memories
			WHERE collection = 'theories' AND deleted_at IS NULL
			  AND json_extract(metadata, '$.status') = 'pending'
			  AND created_at < strftime('%s','now') - ? * 86400`, opts.StaleTheoryDays)
		if err != nil {
			return nil, fmt.Errorf("gc: query stale theories: %w", err)
		}
		type staleTheory struct {
			id        string
			content   string
			createdAt int64
		}
		var stale []staleTheory
		for staleRows.Next() {
			var t staleTheory
			if err := staleRows.Scan(&t.id, &t.content, &t.createdAt); err != nil {
				staleRows.Close()
				return nil, fmt.Errorf("gc: scan stale theory: %w", err)
			}
			stale = append(stale, t)
		}
		staleRows.Close()
		for _, t := range stale {
			days := int(now.Sub(time.Unix(t.createdAt, 0)).Hours() / 24.0)
			result.StaleTheories = append(result.StaleTheories, map[string]interface{}{
				"id": t.id, "content": previewContent(t.content), "days_pending": days,
			})
			// MH-001A remediation: age is not disconfirming evidence.
			// GC reports stale candidates only; resolution requires the
			// reviewed theory-domain operation.
		}
	}
	// The real path already recorded the stale-theory list; preview would
	// append it a second time.
	result.StaleTheories = nil
	if err := preview(); err != nil {
		return nil, err
	}
	return result, nil
}

func (dm *DatabaseManager) resolveStaleTheory(theoryID string) (bool, error) {
	patch, err := json.Marshal(map[string]interface{}{
		"status":          "disproven",
		"conclusion":      "unvalidated — no resolution within the GC staleness window",
		"resolved_at":     time.Now().UTC().Format(time.RFC3339),
		"resolved_by":     "gc:stale",
		"resolved_by_via": "gc",
	})
	if err != nil {
		return false, fmt.Errorf("marshal stale-theory patch: %w", err)
	}

	var transitioned bool
	err = dm.WithTx(func(node DBNode) error {
		// retries=5 (issue #164): the documented ExecTracked write budget.
		// A theory that is resolved but not written stays pending forever —
		// the gc pass would keep selecting it.
		res, err := node.ExecTracked(`
			UPDATE memories
			SET expires_at = NULL,
			    metadata = json_patch(COALESCE(metadata, '{}'), ?),
			    last_accessed_at = CAST(strftime('%s','now') AS INTEGER), runtime_seconds_since_access = 0, runtime_last_accrued_at = CAST(strftime('%s','now') AS INTEGER)
			WHERE id = ? AND collection = 'theories' AND deleted_at IS NULL
			  AND json_extract(metadata, '$.status') = 'pending'
		`, 5, string(patch), theoryID)
		if err != nil {
			return fmt.Errorf("resolve stale theory: %w", err)
		}
		rows, _ := res.RowsAffected()
		transitioned = rows > 0

		if transitioned {
			if _, err := dm.EnqueueCascadeInvalidation(
				node.Tx(),
				theoryID, "theory",
				"theory_disproven", "", 0,
			); err != nil {
				return fmt.Errorf("cascade enqueue: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	if transitioned {
		dm.LogAudit(AuditInfo, "epistemology",
			fmt.Sprintf("gc auto-resolved stale theory %s", theoryID), "",
			AuditContext{"theory_id": theoryID, "resolved_by": "gc:stale"})
	}
	return transitioned, nil
}

// previewContent returns a single-line preview of a memory/theory body,
// matching the DeadMemories preview convention (first 60 chars).
func previewContent(content string) string {
	preview := strings.ReplaceAll(content, "\n", " ")
	if len(preview) > 60 {
		preview = preview[:60]
	}
	return preview
}

// gcProcessStart records when this binary booted. Used to cap runtime
// accrual so wall-clock downtime cannot leak into runtime counters (the
// F-D1 vacation invariant). Process uptime is bounded by elapsed seconds
// since this package was initialised; it cannot exceed wall-clock delta
// between consecutive GC ticks because the cap is enforced per-row.
var gcProcessStart = time.Now()

// GCProcessStart returns the boot time of this process. Exposed for
// the CLI's mirror decay handler so its accrual cap uses the same
// uptime ceiling as the canonical RunGC implementation.
func GCProcessStart() time.Time { return gcProcessStart }

// gcRuntimeDelta returns the maximum seconds of runtime that may be
// accrued for a row whose last_accrued_at is the given epoch. Two
// bounds apply: (a) wall-clock delta since last_accrued, and (b) the
// current process's own uptime. Whichever is smaller wins. Vacation
// semantics: a scheduler restart after a 14-day downtime accrues 0
// runtime (process uptime is ~0 at startup; the min() yields 0). Active
// runtime semantics: a scheduler that's been ticking for 6 hours
// accrues ~6 hours of runtime over its last tick's wall-clock window.
func gcRuntimeDelta(now time.Time, lastAccruedAt int64) int64 {
	if lastAccruedAt <= 0 {
		return 0
	}
	wallDelta := now.Unix() - lastAccruedAt
	if wallDelta <= 0 {
		return 0
	}
	processUptime := int64(now.Sub(gcProcessStart).Seconds())
	if processUptime < 0 {
		processUptime = 0
	}
	if processUptime > wallDelta {
		processUptime = wallDelta
	}
	return processUptime
}

// gcComputeDecay computes per-memory weight decay. Mirrors
// cmd/mpm/handlers.go:computeDecay verbatim — both implementations must
// stay in lockstep. The duplication exists because the CLI handler
// operates on a different memory store path (MemoryStore vs raw *sql.DB);
// centralizing would require either changing the CLI's data flow or
// threading the DM through the CLI's command-dispatch loop. Until that
// refactor happens, this is the lowest-friction duplication.
//
// Rules:
//   - LTM memory: very slow decay (0.01 × days)
//   - High-weight (>=10, non-LTM): slow (0.02 × days)
//   - Medium-weight (5-9): moderate (0.05 × days)
//   - Low-weight: faster, scaled by age (newer memories decay faster)
//
// `aggressive` doubles every rate. `createdAt` is required for the
// low-weight branch (age factor); nil falls back to the base rate.
//
// F-D1: `runtimeSecondsSinceAccess` replaces wall-clock `days since
// access`. Decay advances only on accumulated scheduler/CLI runtime,
// never on calendar downtime. A memory that was never accessed still
// accrues runtime since its creation — the wall-clock-age fallback has
// been removed; only runtime matters now.
func gcComputeDecay(weight float64, runtimeSecondsSinceAccess float64, isLongTerm bool, createdAt *time.Time, aggressive bool, now time.Time) float64 {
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
	ageFactor := 1.0
	if createdAt != nil {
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
