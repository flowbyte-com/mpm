// Package seed holds the Baseline Cognitive Bootstrap — the reference
// prime directives that close MPM's advanced cognitive loops.
//
// Tiered fallback seeding (2026-08-19): the five baseline directives
// ARE auto-loaded into the LOCAL store at boot (NewDatabaseManager
// calls ApplyDirectives on every production constructor). A standalone
// runtime without MPM_SHARED_DB is never directive-blind — the
// constitutional rules of engagement (wake-context reads, cluster
// triage, wake triage, daemon health, epistemic compaction) are always
// present. The hermetic
// test constructor (NewDatabaseManagerForDB + InitSchema) deliberately
// does NOT seed, so fixtures assert on their own rows. Idempotent by
// stable-id primary key: existing rows with matching content are
// skipped, operator edits are preserved and flagged, never overwritten.
//
// `mpm ops init directives` remains available for manual re-init (e.g.
// after an accidental shred, or to seed the shared DB of a
// multi-agent workspace).
//
// What the Baseline Cognitive Bootstrap provides
// ---------------------------------------------
//
// MPM ships advanced cognitive machinery: wake_context surfacing,
// audit_cluster_proposals, propose_theory, list_active_clusters. None
// of it works without specific agent behaviors — wake must be read at
// session start, clusters must be triaged at session end, decisions
// must carry rationale. These directives are the "operating manual"
// that closes those loops.
//
// If an operator is building a custom agent workflow that doesn't
// want MPM's default event triage, they skip `mpm ops init directives`
// and seed their own. The seed file is intentionally short — it's a
// starting point, not a complete directive library. Each operator's
// actual prime directives should grow from their own usage.
//
// Editing the registry
// --------------------
//
// The SeedDirectives slice below is the single source of truth. To
// add a new baseline directive, append a SeedDirective entry and
// commit. To deprecate one, remove the entry — operators who already
// seeded it will keep it (the seed command never deletes), but new
// installs won't get it.
package seed

import (
	"crypto/sha256"
	"fmt"
)

// SeedDirective is one entry in the Baseline Cognitive Bootstrap.
// Each entry maps a stable ID (used as the memory row's primary key)
// to the directive content the operator will see.
//
// StableID must be human-readable and stable across versions — once
// an entry has been seeded, the same StableID is used to detect
// "already seeded" on re-run. Changing StableID creates a duplicate.
// Changing Content is a semantic update: the seed command will see
// the existing row's content differs from the new seed and surface
// that as a divergence (manual operator decision required).
type SeedDirective struct {
	// StableID is the memory row's primary key. Once seeded, the same
	// ID is used to detect prior seeding. Convention: mpm-seed-<slug>.
	StableID string

	// Tags are stored as a JSON array string on the memory row.
	// 'prime_directive' is the conventional marker; the rest provide
	// semantic territory for proactive_recall_hint.
	Tags []string

	// Content is the directive text — what the agent will read via
	// read_directives on every wake.
	Content string

	// Scope controls which agent frameworks this directive applies to.
	// Valid grammar (case-sensitive, flat string):
	//   - "global"                  — every agent framework
	//   - "framework:<id>"          — only the framework named <id>
	//   - "" (unset)                — treated as "global" at materialization
	//
	// Evaluated centrally by the substrate at wake-projection time
	// (ReadDirectivesForFramework), not by individual agent plugins.
	// See docs/library/directives.md for the full contract.
	Scope string
}

// SeedDirectives is the canonical registry of baseline prime directives.
// Order is preserved at seed time but does not affect runtime retrieval
// (read_directives returns rows by created_at or weight).
//
// Edit this slice to add or deprecate baseline directives. Existing
// rows in operator DBs are never modified by `mpm ops init directives`.
var SeedDirectives = []SeedDirective{
	{
		// The original prime directive. Closed-loop: wake → context → response.
		// Seeded first because everything else assumes the agent has
		// already read its context.
		StableID: "mpm-seed-read-wake-context",
		Tags:     []string{"prime_directive", "wake_context", "bootstrap", "2026-06-09"},
		Scope:    "global",
		// Version 2 (runtime-independent orientation): the obligation and its
		// amnesia rationale are unchanged; two delivery modes are now allowed,
		// with a five-element verification test and a fail-closed explicit-read
		// fallback. ICP-001 is referenced by id, never restated. A wake grants
		// no authority. Existing installations are NOT changed by the seed
		// engine; the narrow `mpm ops amend-seed` verb upgrades only a pristine
		// version-1 row and refuses customised/unknown state.
		Content: "On every session start, the agent must have the wake context before responding to the user. This is non-negotiable. Skipping it means arriving amnesic with no memory of previous sessions, forcing v to re-explain all context. MPM is the single source of truth.\n\nTwo delivery modes satisfy this obligation, and only these two:\n\n1. Host-native delivery. A host may inject the wake context before the agent's first turn, but only if the agent can verify the injection. Verification requires the injected block to state all of the following: this agent's orientation \u2014 project, address and unacknowledged count, or an explicit REFUSED status with its reason; the latest handoff with its commitments and open questions; any overdue wakes; the active directive set in at least headline form, with the instruction to fetch full text on demand; and an explicit per-read failure report whenever any read failed. If the block is absent, if any of those elements is missing, or if it reports REFUSED or DEGRADED, this mode has not satisfied the obligation.\n\n2. Explicit read. Call read_wake_context before responding.\n\nIf host-native delivery is not fully verified, use mode 2 before doing institutional work, and state plainly that orientation could not be confirmed. An agent that cannot establish which mode applies must use mode 2.\n\nHost-native delivery waives no other obligation and grants no authority. ICP-001 remains in force and is not satisfied by a wake: a wake provides orientation, not a mailbox check, not an assignment, and not permission to act.",
	},
	{
		// The cluster-triage directive. Closed-loop: write-side
		// audit_cluster_proposals (7d rolling decay) → read-side
		// list_active_clusters → act-side session_handoff carry-forward.
		// Without this directive, clusters detected at end-of-session
		// are silently lost to the rolling window — the agent must
		// explicitly bridge the time gap by writing critical cluster_keys
		// into open_questions. See decision memory 802c9ea446c67343
		// (three-layer architecture) and the discussion thread on
		// vacation-proof audit survival.
		StableID: "mpm-seed-session-end-cluster-triage",
		Tags:     []string{"prime_directive", "cluster", "auditing", "session_lifecycle", "2026-07-02"},
		Scope:    "global",
		// Rationalised 2026-12-15 (work 009e032913105199, Charlie evaluation de0c298e):
		// see /home/v/incident-evidence/seeded-directive-rationalisation/WORDING.md.
		Content: "At session end, inspect active clusters with the cluster-listing capability your host exposes; where available that is mpm_system.list_clusters. If the capability is not exposed, report the gap and do not guess a tool name. For each unresolved critical cluster, carry its key and a one-line context note in the handoff's open_questions so it survives the rolling audit decay. Omit snoozed, resolved and already-tracked clusters. Keep clusters out of commitments: commitments are future work, open_questions are unresolved state.",
	},
	{
		// The wake-triage directive. Closed-loop: CheckPendingWakes
		// runs on every tool call (and on read_wake_context at boot),
		// surfacing due/overdue scheduled tasks as a prepended
		// <system_wake_notification> block in the MCP Content array.
		// Without an explicit triage rule the agent has no deterministic
		// way to decide whether to alert the user about a wake that
		// fired while the system was offline — or whether to silently
		// archive it. The default policy below is a 24-hour staleness
		// threshold; below the threshold the wake is timely and should
		// interrupt the user, above it the wake is stale and should be
		// archived via mpm call record_global_rule (with a brief note
		// to the user that it expired). Critical wakes (marked with
		// a 'critical' or 'urgent' tag in the reason) bypass the
		// staleness threshold and always interrupt — see decision
		// memory 0de920abbef2c6f9 for the original Spain WC theory
		// that motivated the wake infrastructure.
		StableID: "mpm-seed-wake-triage-policy",
		Tags:     []string{"prime_directive", "wake", "triage", "notification", "2026-07-09"},
		Scope:    "global",
		// Rationalised 2026-12-15 (work 009e032913105199, Charlie evaluation de0c298e):
		// see /home/v/incident-evidence/seeded-directive-rationalisation/WORDING.md.
		Content: "Triage a wake by its reason and age, not by its delivery envelope. A wake no more than 24 hours old is timely: surface its reason promptly and continue. A wake whose reason says critical, urgent or immediate interrupts regardless of age. A wake older than 24 hours is stale: do not act on it; retire it through the wake lifecycle with an obsolete or superseded reason and continue. Never write a global rule just to archive a wake. A wake is information, not authority, not an assignment, and not a mailbox check. If a wake cannot be triaged safely, say so and leave it unretried rather than guessing.",
	},
	{
		// The daemon-health directive. Closed-loop: agent wake (session start)
		// → systemctl --user is-active mpm-scheduler → if inactive, start it
		// → if still inactive, escalate to v with journal tail. Two distinct
		// inactive states need different framing — Lazy-Start Architecture is
		// EXPECTED on encrypted /home (the daemon is designed to stay dead at
		// boot until the agent's wake event triggers post-decryption spin-up;
		// lesson 24be03ec71a5981f codifies this), runtime death from a clean
		// context canceled exit is UNEXPECTED and the vital-signs check is
		// the workaround until the structural root-cause lands (memory
		// 9e7830172663ed29 documents the 2026-07-22 incident). Recovery
		// sequence is the same for both scenarios. Do NOT call mpm stats,
		// scheduled-wake tooling, or any daemon-dependent substrate operation
		// until the daemon is confirmed active — the substrate is unsafe to
		// query when the daemon is dead.
		StableID: "mpm-seed-daemon-health",
		Tags:     []string{"prime_directive", "scheduler", "host-scoped", "2026-12-15"},
		Scope:    "global",
		// Rationalised 2026-12-15 (work 009e032913105199, Charlie evaluation de0c298e):
		// see /home/v/incident-evidence/seeded-directive-rationalisation/WORDING.md.
		Content: "Scheduler health is host-specific; this directive does not mandate any service-manager command or filesystem assumption. Where your host's documentation or scoped instructions define a scheduler health check and recovery procedure, follow it when a wake or host signal indicates the scheduler is unavailable; otherwise report the gap without improvising. Escalate unresolved unavailability with the evidence your host provides, and avoid scheduler-dependent operations until health is confirmed.",
	},
	{
		// The epistemic-compaction reflex directive. Closed-loop: scheduled
		// wake (id `epistemic-compaction`, cron `0 3 * * *`) → agent reads
		// this directive → invokes mpm_system.compact with force=false →
		// bounded drain reduces raw_count below threshold. The scheduler
		// ONLY delivers the wake; it does NOT perform LLM compaction
		// itself. The agent owns this reflex.
		//
		// force=false is the safe reflex: the drain stops as soon as
		// raw_count <= threshold. Do NOT pass force=true from a
		// scheduled wake — that bypasses the pressure gate and is the
		// explicit operator/agent choice, not a scheduled-task reflex.
		// The 50-item per-batch cap and max_batches safety cap are not
		// affected by force.
		//
		// Inspect the response's stop_reason and raw_remaining:
		//   "no_work"              → no eligible raw memories
		//   "completed"            → eligible rows consumed; raw_remaining
		//                            may be > 0 if ineligible rows remain
		//   "threshold_reached"    → pressure relieved; eligible rows
		//                            may remain below the gate
		//   "max_batches_reached"  → safety cap hit; re-run next cycle
		//   "failure"              → mid-drain batch failure; earlier
		//                            batches are durable, log the
		//                            failure_reason, do NOT retry
		//                            inside the same wake
		//
		// success=true does NOT mean raw_remaining == 0. success=false
		// is set ONLY on a mid-drain batch failure.
		StableID: "mpm-seed-epistemic-compaction-policy",
		Tags:     []string{"prime_directive", "epistemic_pressure", "compaction", "scheduled_directive", "2026-09-01"},
		Scope:    "global",
		// Rationalised 2026-12-15 (work 009e032913105199, Charlie evaluation de0c298e):
		// see /home/v/incident-evidence/seeded-directive-rationalisation/WORDING.md.
		Content: "When epistemic pressure is exceeded, the scheduled epistemic-compaction task has delivered the wake; the scheduler does not compact. If your host exposes the compaction capability, drain eligible raw memories with the safe defaults: force=false, a bounded batch, and a bounded number of batches. The drain records each synthesis as a PENDING lesson proposal, never a trusted lesson; only an operator promotion makes it durable knowledge. Never pass force=true from a wake \u2014 it bypasses the pressure gate and is an explicit operator choice. Stop on the first non-continuing stop_reason (no_work, threshold_reached, max_batches_reached, failure); report the reason and remaining backlog, and do not retry inside the same wake. success=true does not mean the backlog is zero. A wake older than 24 hours is stale: do not compact on it; retire it through the wake lifecycle with an obsolete or superseded reason and continue. If the capability is unavailable, report the gap rather than improvising.",
	},
	{
		// Engineering-discipline directive (2026-12-15). Applies to
		// engineering work only; it grants no operational authority and
		// does not override explicit operator restrictions.
		StableID: "mpm-seed-engineering-discipline",
		Tags:     []string{"prime_directive", "engineering", "discipline", "2026-12-15"},
		Scope:    "global",
		Content:  "When doing engineering work: pursue the authorised objective with the simplest adequate solution; reuse existing capabilities before adding abstractions, dependencies or infrastructure; stay in scope and record unrelated issues separately unless they block the objective; address known defects and reasonably foreseeable failures with safeguards proportionate to likelihood and consequence; use delegated authority without repetitive approval cycles, escalating material decisions outside the mandate; expect independent review to assess correctness, security, maintainability and unnecessary complexity; stop when the acceptance criteria are met. This grants no new operational authority and does not override explicit operator restrictions.",
	},
}

// ContentHash returns a stable SHA-256 fingerprint of the directive's
// content. Used by `mpm ops init directives` to detect when an existing
// row's content has drifted from the seed (which means the operator
// edited it locally — the seed command must not overwrite their edit).
func (s SeedDirective) ContentHash() string {
	sum := sha256.Sum256([]byte(s.Content))
	return fmt.Sprintf("%x", sum)
}

// SeedSummary is the human-readable report printed by
// `mpm ops init directives` after a run. Created/Updated/Skipped
// counts let the operator see exactly what happened without
// re-running query_long_term_memory.
type SeedSummary struct {
	Created []string // StableIDs that were inserted as new rows
	Skipped []string // StableIDs that already existed with matching content
	Updated []string // StableIDs where the local row's content drifted from the seed (operator's edit preserved; flagged for visibility)

	// Revived is the bucket for a SOFT-DELETED row that was restored
	// while its content DRIFTED from the seed.
	//
	// It is a bucket of its own because the two cases need different
	// operator guidance, and because a drifted revival must never be
	// reported as a fresh creation:
	//
	//   - Updated (live row, drifted): the operator's edit is
	//     preserved and the row was always there.
	//   - Revived (soft-deleted row, drifted): the operator's edit is
	//     preserved AND the row is live again.
	//
	// A soft-deleted row whose content still MATCHES the seed is
	// restored exactly and reported under Created: nothing was
	// customised, so nothing was lost, and the baseline is back.
	Revived []string

	// Drifted is the capability-specific drift bucket. It
	// carries the same meaning as Updated but is named
	// differently because capabilities have a stricter
	// contract (the source_code IS the executable; drift is
	// a behavioral change, not just a content edit). Skills
	// and directives use Updated; capabilities use Drifted
	// to make the contract difference explicit in the
	// summary report. CLI / MCP render both buckets
	// identically — the name difference is internal.
	Drifted []string
}
