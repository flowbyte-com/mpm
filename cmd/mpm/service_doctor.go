// cmd/mpm/service_doctor.go — DoctorService for Wave 2.
//
// DoctorService EARNED its existence (RFC §7) by owning aggregation
// behaviour that crosses five substrate paths:
//
//   - Database integrity (PRAGMA quick_check + page stats)
//   - Embeddings (count memories with NULL embeddings)
//   - Working Context orphans (scratchpads past decay_at)
//   - Scheduler (overdue wakes via HealthCheck)
//   - Review backlog (memories due for spaced reinforcement)
//
// If this service disappeared, every operator who wanted a single
// "is everything ok?" view would reimplement the cross-check
// aggregation. Aggregation IS behaviour — earned.
//
// Layering contract (RFC §7):
//   DoctorService composes queries across the substrate. It does
//   NOT call other services — doctor IS the composition. It does
//   NOT own rendering. It does NOT call commands.
//
// Reuses the legacy DoctorCheck/DoctorReport types in main.go so the
// engine-room `mpm ops doctor --deep-scan` and the top-level `mpm
// doctor` trust-signal flagship share the same canonical data
// shape. Differences are in which checks run and how the result
// renders — not in the data model.

package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	mpminternal "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/config"
	"github.com/flowbyte-com/mpm-core/tools"
	"github.com/flowbyte-com/mpm/internal/scheduler"
)

// DoctorService runs the cross-subsystem trust signals and assembles
// a legacy-DoctorReport.
type DoctorService struct {
	dm *mpminternal.DatabaseManager
}

// NewDoctorService returns the service. Returns nil if dm is nil.
func NewDoctorService(dm *mpminternal.DatabaseManager) *DoctorService {
	if dm == nil {
		return nil
	}
	return &DoctorService{dm: dm}
}

// healthCheck dispatches to HealthCheck (writable) or
// HealthCheckReadOnly (read-only) based on the handle's readOnly
// tag. The two methods are symmetric and refuse cross-mode calls;
// the dispatch keeps the call sites readable.
//
// Returns a map[string]interface{} shape compatible with both
// methods' return types (HealthCheck already returns the map;
// HealthCheckReadOnly returns a struct whose .Stats field is the
// same shape). The struct's .Warnings slice is appended to the
// map under the "warnings" key when present, so the renderer can
// surface partial-success messages without re-shaping the data.
func (s *DoctorService) healthCheck() (map[string]interface{}, error) {
	if s.dm == nil {
		return nil, fmt.Errorf("doctor: nil database handle")
	}
	if s.dm.IsReadOnly() {
		ro, err := s.dm.HealthCheckReadOnly()
		if err != nil {
			return ro.Stats, err
		}
		if len(ro.Warnings) > 0 {
			ro.Stats["warnings"] = ro.Warnings
		}
		return ro.Stats, nil
	}
	return s.dm.HealthCheck()
}

// Check runs every per-subsystem check and assembles the base
// DoctorReport. The base report is tallied before returning so
// callers that only inspect the base checks (e.g. tests) see
// populated counters. The handler appends probe-derived rows
// (Embedding / Critic) AFTER Check returns and then calls
// Tally(report) again so the count reflects every row the
// operator will see in the rendered output.
//
// Tally is idempotent — the second call in handleDoctor
// overwrites the first with the full picture. The structural
// invariant is "every visible row is counted exactly once";
// when to call Tally is a layer-of-concern choice, not a
// correctness choice.
//
// Returns (*DoctorReport, nil) on partial degradation. Returns
// (nil, error) only when the database is completely unreachable.
func (s *DoctorService) Check() (*DoctorReport, error) {
	if s.dm == nil {
		return nil, fmt.Errorf("nil database manager")
	}
	report := &DoctorReport{Checks: []DoctorCheck{}}
	startTime := time.Now().UTC()

	// Each check is a separate method — adding a check later doesn't
	// change Check() itself.
	report.Checks = append(report.Checks, s.checkDatabase())
	report.Checks = append(report.Checks, s.checkEmbeddings())
	report.Checks = append(report.Checks, s.checkEmbeddingIntegrity())
	report.Checks = append(report.Checks, s.checkEmbeddingProvider())
	report.Checks = append(report.Checks, s.checkWorkingContextOrphans())
	report.Checks = append(report.Checks, s.checkScheduler())
	report.Checks = append(report.Checks, s.checkWakeBacklog())
	report.Checks = append(report.Checks, s.checkChallengedMemories())
	report.Checks = append(report.Checks, s.checkReviewBacklog())
	report.Checks = append(report.Checks, s.checkMemoryLLM())

	// Tally the base checks so callers that only inspect this
	// report see populated counters. handleDoctor re-tallies
	// after appending probe rows; idempotency keeps both safe.
	report.Tally()
	_ = startTime // reserved for per-check timing in future waves

	// Additive observability synthesis (Doctor Wave 3). Wrapped in
	// safeCompute so a history-table failure never breaks the
	// current-health checks above. Detailed errors stay in the
	// watchdog / slog channels; Doctor surfaces only a bounded
	// "unavailable" flag plus component name (no raw Go error).
	if usage, usageErr := s.computeUsage(); usageErr == nil {
		report.Usage = usage
	} else {
		slog.Warn("doctor usage compute failed", "component", "tool_invocations", "err", usageErr.Error())
		report.Usage = &DoctorUsage{
			Unavailable: &DoctorUsageSectionError{
				Component:   "tool_invocations",
				Unavailable: true,
			},
		}
	}
	if att, attErr := s.computeAttention(); attErr == nil {
		report.Attention = att
	} else {
		slog.Warn("doctor attention compute failed", "component", "system_audit_log", "err", attErr.Error())
		report.Attention = &DoctorAttention{
			Unavailable: &DoctorAttentionSectionError{
				Component:   "system_audit_log",
				Unavailable: true,
			},
		}
	}

	return report, nil
}

// Tally walks report.Checks and updates the summary counters
// (Passed / Warnings / Failed / Informational). The handler MUST
// call this AFTER every row has been appended — including probe-
// derived rows, which the base Check() does not produce.
//
// Invariant: Tally is the single source of truth for the
// summary line. Every row with a non-empty Status participates
// exactly once; INFO rows increment Informational (not Warnings)
// so an absent optional feature cannot make the substrate
// appear unhealthy.
//
// 2026-09-19 release-pass: previously the tally ran inside
// Check() BEFORE the probe layer appended its rows, producing
// a summary that visibly undercounted the operator's view
// (e.g. "5 passed" when seven ✓ rows were on screen). The
// tally is now deferred so it sees exactly what the renderer
// renders.
func (r *DoctorReport) Tally() {
	r.Passed = 0
	r.Warnings = 0
	r.Failed = 0
	r.Informational = 0
	r.TotalChecks = len(r.Checks)
	for _, c := range r.Checks {
		switch c.Status {
		case "PASS":
			r.Passed++
		case "WARN":
			r.Warnings++
		case "FAIL":
			r.Failed++
		case "INFO":
			// 2026-09-14 release-pass: informational checks do
			// NOT increment warning or pass counts. The neutral
			// marker (○) renders alongside PASS / WARN / FAIL
			// but the overall summary excludes INFO so absence
			// of an optional feature cannot make the substrate
			// appear unhealthy.
			r.Informational++
		}
	}
}

// checkDatabase inspects integrity + busy_retries via HealthCheck
// (writable path) or HealthCheckReadOnly (read-only path). The
// dispatch is structural: the read-only path's "no writes" contract
// is enforced by the constructor tagging the handle, and the two
// methods refuse cross-mode calls.
func (s *DoctorService) checkDatabase() DoctorCheck {
	check := DoctorCheck{Name: "Database"}
	hc, err := s.healthCheck()
	if err != nil {
		check.Status = "FAIL"
		check.Message = fmt.Sprintf("health check failed: %v", err)
		// Surface the actual db path this doctor process is bound to,
		// not a hardcoded author-machine example. Operators on any
		// host need a path that exists on THEIR machine — the prior
		// "/home/v/.mpm/src/db/mpm.db" pointed only at the original
		// author's checkout.
		check.Details = []string{
			fmt.Sprintf("Inspect %s and run 'mpm ops doctor --deep-scan' for the integrity report.", s.dm.DBPath()),
		}
		return check
	}
	if ok, _ := hc["ok"].(bool); !ok {
		detail := "PRAGMA quick_check did not return 'ok'"
		if v, ok2 := hc["integrity_status"].(string); ok2 {
			detail = fmt.Sprintf("integrity status: %s", v)
		}
		check.Status = "FAIL"
		check.Message = detail
		check.Details = []string{"Run 'mpm ops doctor --deep-scan' for full breakdown."}
		return check
	}
	busy, _ := hc["busy_retries"].(uint64)
	pageCount, _ := hc["page_count"].(int64)
	check.Message = fmt.Sprintf("integrity ok | %d pages | %d busy retries", pageCount, busy)
	if busy > 100 {
		check.Status = "WARN"
		check.Details = []string{"Many busy retries — investigate WAL contention with 'mpm status'."}
		return check
	}
	check.Status = "PASS"
	return check
}

// checkEmbeddings inspects the embedding provenance of live memories.
// Reports per spec §7.1 table:
//
//	hash>0 AND no provider vectors → FAIL (fully degraded)
//	hash>0                        → WARN (legacy rows present)
//	no vector / total > 10%       → WARN (backfill needed)
//	all provider vectors          → PASS
//
// checkEmbeddings measures embedding COVERAGE against a statistical
// tolerance (it warns only when the shortfall exceeds 10% of rows).
//
// It deliberately does NOT validate payloads. Coverage is not validity —
// "12% of memories lack a vector" is a different claim from "the vectors
// we hold are decodable, finite and mutually comparable". As of
// 2026-10-13 that second claim was unverified anywhere, so a database
// holding empty, truncated, non-finite or mixed-dimension vectors
// reported PASS here. checkEmbeddingIntegrity (service_doctor_embedding_integrity.go)
// covers it.
//
// The two are deliberately separate rows: absence of an optional feature
// must not make the substrate look unhealthy, so this check keeps its
// forgiving tolerance, while integrity — which is about data that IS
// present — has none.
//
// 2026-10-23 (HAL-9001 Finding 5): this check counted the
// `embedding_source` LABEL, not the stored body:
//
//	providerCount := total - hashCount - nullCount
//
// `memories.embedding_source` DEFAULTS to 'provider' and is not set on
// the ordinary insert path, so a row holding NO vector at all was
// counted as provider-covered. On a clean install that produced "6
// memories, all provider-generated" directly above an integrity row
// reading "6 live memories have no vector" — the two rows contradicted
// each other and the coverage row was the one that lied.
//
// The correction measures the body: a row counts as covered only when
// it actually holds a vector. The population is ORDINARY memories —
// bootstrap directives are excluded and disclosed, because a directive
// is policy text and is never a vector-search candidate, so its absent
// vector is an expected policy choice rather than an indexing gap.
// Genuine gaps in ordinary memories are still reported and still WARN.
func (s *DoctorService) checkEmbeddings() DoctorCheck {
	check := DoctorCheck{Name: "Stored embeddings"}

	// ordTotal       — live ordinary memories (directives excluded)
	// ordVector      — ordinary live memories holding a vector body
	// providerVector — ordinary live memories holding a provider-sourced body
	// hashCount      — ordinary live memories carrying a legacy hash body
	// directiveCount — live directive rows
	var ordTotal, ordVector, providerVector, hashCount, directiveCount int
	if err := s.dm.QueryRowTracked(
		`SELECT
			COALESCE(SUM(CASE WHEN `+mpminternal.DirectiveExclusionClause+` THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN `+mpminternal.DirectiveExclusionClause+` AND `+hasVectorBodySQL+` THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN `+mpminternal.DirectiveExclusionClause+` AND embedding_source='provider' AND `+hasVectorBodySQL+` THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN `+mpminternal.DirectiveExclusionClause+` AND embedding_source='hash' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN `+mpminternal.DirectivePredicate+` THEN 1 ELSE 0 END), 0)
		FROM memories WHERE deleted_at IS NULL`,
	).Scan(&ordTotal, &ordVector, &providerVector, &hashCount, &directiveCount); err != nil {
		check.Status = "WARN"
		check.Message = fmt.Sprintf("could not count memories: %v", err)
		return check
	}

	noVector := ordTotal - ordVector

	// The directive population is disclosed rather than dropped: the
	// operator can see why the database holds rows without vectors.
	if directiveCount > 0 {
		check.Details = append(check.Details, fmt.Sprintf(
			"%d bootstrap directive rows are excluded from this count. A directive is "+
				"standing policy read at wake time, not a searchable memory, so it holds "+
				"no vector by design — this is not an indexing gap.", directiveCount))
	}

	switch {
	case hashCount > 0 && providerVector == 0:
		check.Status = "FAIL"
		check.Message = fmt.Sprintf("%d legacy hash rows; no real embeddings persisted; semantic search fully degraded", hashCount)
		check.Details = append(check.Details, "Run `mpm ops migrate-embeddings` to classify and remediate.")
	case hashCount > 0:
		check.Status = "WARN"
		check.Message = fmt.Sprintf("%d legacy hash rows present", hashCount)
		check.Details = append(check.Details, "Run `mpm ops migrate-embeddings` to classify and remediate.")
	case ordTotal == 0 && directiveCount > 0:
		check.Status = "PASS"
		check.Message = fmt.Sprintf("no memories stored; %d bootstrap directives present", directiveCount)
	case noVector > 0 && noVector*10 > ordTotal: // > 10%
		check.Status = "WARN"
		check.Message = fmt.Sprintf("%d / %d without embedding — run `mpm ops backfill-embeddings`", noVector, ordTotal)
	case providerVector == ordTotal:
		check.Status = "PASS"
		// Final release-pass wording (defect: doctor said "all from real
		// provider" while the embedding-provider check said "no
		// provider configured" — apparently contradictory). The two
		// checks now distinguish historical vs current state:
		// stored vectors are provider-generated (passive voice — does
		// not claim the provider is still reachable); the
		// EmbeddingProvider check reports whether NEW embeddings can
		// be generated.
		//
		// Final-pass wording: label this row "Stored embeddings" so
		// the historical-vs-current distinction is unambiguous in
		// the rendered output (the Embedding provider row directly
		// below is the forward-looking signal). The message stays in
		// passive voice so it doesn't claim current provider state.
		check.Message = fmt.Sprintf("%d memories, all provider-generated", ordTotal)
	default:
		// A shortfall below the 10% tolerance: the row stays PASS (the
		// coverage tolerance is deliberate), but the message no longer
		// claims "all" — it states the ratio, and the detail names the
		// shortfall. The integrity row reports the same fact without a
		// tolerance.
		check.Status = "PASS"
		check.Message = fmt.Sprintf("%d of %d memories carry a provider-generated vector", providerVector, ordTotal)
		check.Details = append(check.Details, fmt.Sprintf(
			"%d of %d live memories hold no vector. The shortfall is below this row's "+
				"10%% tolerance; the Embedding integrity row reports it without a tolerance.",
			noVector, ordTotal))
	}
	return check
}

// checkEmbeddingProvider reads the canonical EmbeddingConfig and surfaces
// the four provider states per spec §7.1 table.
// Does NOT perform a network probe; reads the cached config snapshot.
//
// 2026-09-14 release-pass: renamed "Embedding provider" → "Embedding model"
// to match the canonical terminology across all surfaces. The message
// format is `<model> · <provider>` parsed from the canonical
// `provider:model` wire shape (cfg.ProviderName). Absent state uses
// Status="INFO" (neutral — neither PASS nor WARN/FAIL) so the renderer
// emits the neutral ○ marker and the tally does not increment
// warning counts.
func (s *DoctorService) checkEmbeddingProvider() DoctorCheck {
	check := DoctorCheck{Name: "Embedding model"}
	cfg := mpminternal.DefaultEmbeddingConfig()
	switch {
	case cfg.IntentionallyDisabled:
		check.Status = "PASS"
		check.Message = "intentionally disabled"
		return check
	case cfg.Source == mpminternal.EmbeddingSourceAbsent:
		// Absence alone is informational. The rendered marker is
		// the neutral ○ (not ✓), and the tally does not increment
		// warning counts. Only configured-but-broken states warn.
		check.Status = "INFO"
		check.Message = "not configured · optional"
		check.Details = []string{"semantic / vector similarity retrieval is unavailable when absent; lexical and structured retrieval remain available."}
		return check
	case cfg.Status == mpminternal.EmbeddingStatusConfigured:
		note := ""
		if cfg.Source == mpminternal.EmbeddingSourceEnvFallback {
			note = " (legacy env fallback)"
		}
		check.Status = "PASS"
		check.Message = formatProviderModel(cfg.ProviderName) + note
		return check
	case cfg.Status == mpminternal.EmbeddingStatusUnreachable:
		check.Status = "WARN"
		check.Message = fmt.Sprintf("%s unreachable: %v", formatProviderModel(cfg.ProviderName), cfg.LastError)
		return check
	case cfg.Status == mpminternal.EmbeddingStatusMisconfigured:
		check.Status = "WARN"
		check.Message = fmt.Sprintf("misconfigured: %v", cfg.LastError)
		return check
	}
	check.Status = "WARN"
	check.Message = "unknown embedding state"
	return check
}

// formatProviderModel converts the canonical `<host>:<model>` wire
// shape (see internal/core/embeddings.go: providerName) to the
// user-facing `<model> · <Provider>` form. Examples:
//
//	"ollama:nomic-embed-text"  → "nomic-embed-text · Ollama"
//	"openai:text-embedding-3"   → "text-embedding-3 · OpenAI"
//	"null"                       → "not configured"
//
// The provider host is capitalised. The same provider/model split
// is performed by splitProviderModel in handlers_config.go; this
// helper exists only to add the `<model> · <Provider>` reformatting.
// This is presentation only — the underlying wire shape is unchanged.
func formatProviderModel(providerName string) string {
	if providerName == "" || providerName == "null" {
		return "not configured"
	}
	host, model := splitProviderModel(providerName)
	if model == "" {
		// No colon — pass through verbatim. Same fallback as
		// handlers_config.go.
		return providerName
	}
	return model + " · " + titleCaseASCII(host)
}

// titleCaseASCII capitalises the first ASCII letter. Examples:
// "ollama" → "Ollama", "openai" → "OpenAI", "custom" → "Custom".
// ASCII-only is adequate for the canonical provider hosts.
func titleCaseASCII(s string) string {
	if s == "" {
		return s
	}
	if s[0] >= 'a' && s[0] <= 'z' {
		return string(s[0]-32) + s[1:]
	}
	return s
}

// checkWorkingContextOrphans counts scratchpads past decay_at.
// OK if 0, WARN if 1-2, FAIL if many.
// P3 fix: use integer epoch comparison (decay_at is INTEGER Unix seconds),
// not string comparison against 'YYYY-MM-DD HH:MM:SS' which misclassifies.
func (s *DoctorService) checkWorkingContextOrphans() DoctorCheck {
	check := DoctorCheck{Name: "Working Context"}
	var n int
	err := s.dm.QueryRowTracked(
		`SELECT COUNT(*) FROM ephemeral_scratchpad WHERE decay_at IS NOT NULL AND decay_at < CAST(strftime('%s','now') AS INTEGER)`,
	).Scan(&n)
	if err != nil {
		check.Status = "WARN"
		check.Message = fmt.Sprintf("could not query scratchpad: %v", err)
		return check
	}
	if n == 0 {
		check.Status = "PASS"
		check.Message = "no orphaned scratchpads"
		return check
	}
	if n <= 2 {
		check.Status = "WARN"
		check.Message = fmt.Sprintf("%d scratchpad(s) past decay_at — promote or clear", n)
		check.Details = []string{"Run 'mpm ops gc' or individually 'mpm work show --session-id <id>' + 'promote|clear'."}
		return check
	}
	check.Status = "FAIL"
	check.Message = fmt.Sprintf("%d scratchpads past decay_at — cleanup isn't running", n)
	check.Details = []string{"Run 'mpm ops gc --shred-negative' to clear stale ephemeral state."}
	return check
}

// checkScheduler inspects scheduler daemon health: cron-wake retention,
// scheduler.state.json heartbeat (uptime, last-tick liveness). This is
// the DAEMON HEALTH signal — distinct from the Wake backlog check,
// which surfaces application-domain work that should have run by now.
//
// Final release-pass correction (2026-09-14): the previous code combined
// the daemon-health verdict with the actionable-overdue verdict, so a
// healthy scheduler with a domain-work backlog was reported as a
// scheduler daemon failure. The two are now separate DoctorCheck rows.
//
// This is the production entry point and always reads the real clock.
func (s *DoctorService) checkScheduler() DoctorCheck {
	return s.checkSchedulerAt(time.Now().Unix())
}

// checkSchedulerAt is checkScheduler with the evaluation second
// supplied by the caller. The seam exists for tests only; see
// cronRetentionStatusAt for why a second-order result needs pinning.
func (s *DoctorService) checkSchedulerAt(now int64) DoctorCheck {
	check := DoctorCheck{Name: "Scheduler"}

	// Cron-retention interpretation. Always computed (best-effort) so
	// the diagnostic surface is informative even when state-file or
	// HealthCheck are unavailable.
	check.CronRetention = s.cronRetentionStatusAt(now)

	// Daemon-only verdict. HealthCheck is used purely for the cron
	// retention surface here; actionable-overdue is reported by
	// checkWakeBacklog. s.healthCheck() dispatches to HealthCheck on
	// a writable handle and HealthCheckReadOnly on a read-only
	// handle, preserving the read-only contract for the doctor.
	hc, err := s.healthCheck()
	if err != nil {
		check.Status = cronRetentionToStatus(check.CronRetention)
		check.Message = cronRetentionToMessage(check.CronRetention)
		return check
	}

	// Cron retention severity alone drives the Scheduler row status.
	check.Status = cronRetentionToStatus(check.CronRetention)
	check.Message = cronRetentionToMessage(check.CronRetention)
	_ = hc
	return check
}

// checkWakeBacklog counts actionable overdue wakes (domain work that
// should have run by now and hasn't). Distinct from checkScheduler:
// a healthy scheduler daemon with a backlog is a domain-work concern,
// not a daemon failure. The verdict caps at WARN regardless of count.
func (s *DoctorService) checkWakeBacklog() DoctorCheck {
	check := DoctorCheck{Name: "Wake backlog"}
	hc, err := s.healthCheck()
	if err != nil {
		check.Status = "WARN"
		check.Message = "could not query wake backlog"
		return check
	}
	overdue, _ := hc["wakes_overdue"].(int64)
	_, msg, details := actionableOverdueVerdict(overdue)
	check.Status = overdueSeverityToStatus(statusSeverityForOverdue(overdue))
	check.Message = msg
	check.Details = details
	return check
}

// statusSeverityForOverdue maps the actionable-overdue count to a
// severity tier (0=PASS, 1=WARN). Backlog is never FAIL — a daemon can
// have an enormous backlog while remaining healthy.
func statusSeverityForOverdue(overdue int64) int {
	if overdue == 0 {
		return 0
	}
	return 1
}

// cronRetentionStatus computes the diagnostic-contract fields from the
// scheduler.state.json heartbeat plus a single bounded DB scan over
// scheduled_wakes. Constants come from internal/scheduler — never
// duplicated here.
//
// This is the production entry point and always reads the real clock.
// The seam exists so tests can evaluate the same logic against a fixed
// second; see cronRetentionStatusAt for why that matters.
func (s *DoctorService) cronRetentionStatus() *CronRetentionStatus {
	return s.cronRetentionStatusAt(time.Now().Unix())
}

// cronRetentionStatusAt is cronRetentionStatus with the evaluation
// second supplied by the caller.
//
// The cutoff comparison is strict-< against a whole Unix second, so any
// test that seeds a row relative to one time.Now() reading and then
// evaluates against a later one can cross a second boundary mid-run and
// observe a +1 backlog. Injecting the second makes "a row exactly at
// the cutoff is excluded" an exact assertion instead of a coin flip on
// how long the test took.
func (s *DoctorService) cronRetentionStatusAt(now int64) *CronRetentionStatus {
	out := &CronRetentionStatus{
		RetentionWindowSec: int64(scheduler.CronRetentionWindow.Seconds()),
		SweepCadenceSec:    int64(scheduler.CronRetentionCadence.Seconds()),
		NormalLimit:        scheduler.CronRetentionNormalLimit,
		CatchUpLimit:       scheduler.CronRetentionCatchUpLimit,
	}

	// Pending cron count (cheap single COUNT).
	if pending, err := s.cronPendingCount(); err == nil {
		out.Pending = pending
	}
	// Eligible cron backlog (bounded — LIMIT CronRetentionCatchUpLimit+1).
	if backlog, err := s.cronEligibleBacklog(now); err == nil {
		out.EligibleBacklog = backlog
	}

	// Scheduler uptime + last-tick liveness from scheduler.state.json.
	startedAt, lastTick, stateErr := readSchedulerStateHeartbeat(schedulerStatePath())
	if stateErr == nil && startedAt > 0 {
		out.SchedulerUptimeSec = now - startedAt
		// Cadence-derived last/next expected sweep — NOT the actual
		// last sweep (which is in-process and not persisted). The
		// diagnostic surfaces the SCHEDULED sweep boundaries; if the
		// daemon actually failed to a sweep, the live cron row count
		// will surface it via EligibleBacklog, not via the heartbeat.
		cadenceSec := int64(scheduler.CronRetentionCadence.Seconds())
		sweepCount := (now - startedAt) / cadenceSec
		lastExpectedSweep := startedAt + sweepCount*cadenceSec
		nextExpectedSweep := lastExpectedSweep + cadenceSec
		out.LastExpectedSweepAgoSec = now - lastExpectedSweep
		out.SecondsUntilNextExpectedSweep = nextExpectedSweep - now

		// Phase classification.
		if out.SchedulerUptimeSec < 2*cadenceSec {
			out.Phase = "startup_stabilization"
			out.Interpretation = "Recent cron wakes are intentionally retained. The first actual row retirement normally occurs around two hours after daemon start under the current hourly cadence and strict-< cutoff."
		} else {
			out.Phase = "steady"
			out.Interpretation = "Approximately one retention-window of recent cron wakes is expected at steady state; backlog pulses between sweeps."
		}

		// Stalled-detection. If last_tick is too old, flag FAIL.
		if lastTick > 0 {
			lastTickAge := now - lastTick
			if lastTickAge > 5*60 {
				// last tick > 5 min ago — the heartbeat is the
				// most authoritative liveness signal the cron
				// sweep relies on. Surface as a system-level
				// degraded verdict via Interpretation.
				if out.Interpretation != "" {
					out.Interpretation += " "
				}
				out.Interpretation += fmt.Sprintf("Scheduler last tick was %ds ago — daemon may be stalled.", lastTickAge)
			}
		}
	} else {
		// State file unreadable. Don't fabricate uptime. Phase stays empty.
		out.Phase = ""
	}
	return out
}

// cronPendingCount counts cron-kind scheduled_wakes with fired=0.
// Excludes fired rows because they're already retired.
func (s *DoctorService) cronPendingCount() (int, error) {
	var n int
	if err := s.dm.SQLDB().QueryRow(`
		SELECT COUNT(*) FROM scheduled_wakes
		WHERE fired = 0 AND ` + mpminternal.WakeCronKindFilter + `
	`).Scan(&n); err != nil {
		return 0, fmt.Errorf("cron pending count: %w", err)
	}
	return n, nil
}

// cronEligibleBacklog counts cron-kind scheduled_wakes whose
// target_time < cutoff (strict-< matches production semantics). The
// count is naturally bounded by elapsed_time × production_rate; even
// in runaway scenarios, an unbounded COUNT(*) is sub-millisecond on
// the cron rows because the idx_sw_pending partial index covers the
// (fired=0, target_time) lookup. The internal cron-retention sweep
// query uses LIMIT for its own cap; the diagnostic does not need it.
func (s *DoctorService) cronEligibleBacklog(nowUnix int64) (int, error) {
	cutoff := nowUnix - int64(scheduler.CronRetentionWindow.Seconds())
	var n int
	if err := s.dm.SQLDB().QueryRow(`
		SELECT COUNT(*) FROM scheduled_wakes
		WHERE fired = 0
		  AND target_time < ?
		  AND `+mpminternal.WakeCronKindFilter+`
	`, cutoff).Scan(&n); err != nil {
		return 0, fmt.Errorf("cron eligible backlog: %w", err)
	}
	return n, nil
}

// cronRetentionToStatus maps the retention fields onto PASS/WARN/FAIL.
// Classification ladder:
//
//	PASS — eligible backlog at or below the normal sweep capacity (60).
//	       A single normal sweep can clear the entire pool.
//
//	WARN — eligible backlog above normal capacity. The system has
//	       accumulated retention debt beyond what a single sweep can
//	       retire. Sustained WARN means multiple sweeps have been
//	       missed OR catch-up mode has been engaged (≥ 240).
//
//	FAIL — eligible backlog > 2 * CronRetentionCatchUpLimit (360).
//	       Multiple sweeps have been missed and the daemon is not
//	       retiring rows at the expected rate.
//
// Limitation: the diagnostic does not persist lastSweepUnix, so it
// cannot directly distinguish "between-sweep pulse with backlog
// just over 60" from "persistent retention debt". The classification
// uses capacity thresholds honestly — eligible > 60 means "at least
// one normal sweep couldn't clear the backlog" — and surfaces the
// limitation via the Phase + interpretation fields.
func cronRetentionToStatus(c *CronRetentionStatus) string {
	if c == nil {
		return "WARN"
	}
	// Stalled detector: if Interpretation mentions stalled, it's FAIL.
	if c.Interpretation != "" && containsStalledMarker(c.Interpretation) {
		return "FAIL"
	}
	if c.EligibleBacklog > 2*scheduler.CronRetentionCatchUpLimit {
		return "FAIL"
	}
	if c.EligibleBacklog >= scheduler.CronRetentionCatchUpThreshold {
		return "WARN"
	}
	if c.Phase == "steady" && c.EligibleBacklog > scheduler.CronRetentionNormalLimit {
		return "WARN"
	}
	return "PASS"
}

func containsStalledMarker(s string) bool {
	return strings.Contains(s, "stalled")
}

// cronRetentionToMessage renders the human-readable one-liner. Full
// detail lines go in Details.
func cronRetentionToMessage(c *CronRetentionStatus) string {
	if c == nil {
		return "scheduler state unavailable"
	}
	switch c.Phase {
	case "startup_stabilization":
		if c.EligibleBacklog > 0 {
			return fmt.Sprintf("cron wake retention healthy — startup stabilization (backlog %d will be retired at next sweep)", c.EligibleBacklog)
		}
		return "cron wake retention healthy — startup stabilization"
	case "steady":
		if c.EligibleBacklog > 0 {
			return fmt.Sprintf("cron wake retention healthy — %d rows eligible (next sweep in ~%dm)", c.EligibleBacklog, c.SecondsUntilNextExpectedSweep/60)
		}
		return "cron wake retention healthy — steady"
	default:
		return "scheduler state file unreadable — using actionable-overdue heuristic only"
	}
}

// actionableOverdueVerdict surfaces wake backlog as a domain work
// concern, NOT a scheduler daemon failure. Final release-pass
// correction (2026-09-13): the previous code conflated the two —
// "5+ wakes overdue" was reported as FAIL with the suggestion to
// restart mpm-scheduler. That conflation misleads operators: the
// scheduler daemon can be healthy (steady uptime, healthy sweep
// cadence, no cron backlog) while domain work is overdue. The
// scheduler daemon's own health is reported separately by the
// CronRetentionStatus fields (uptime, last sweep, etc.).
//
// Overdue wakes here mean: there are domain tasks (cascade reconciles,
// review reminders) that should have run by now and haven't. They
// are a backlog, not a daemon failure. The verdict caps at WARN
// regardless of count; an empty backlog is PASS.
func actionableOverdueVerdict(overdue int64) (int, string, []string) {
	if overdue == 0 {
		return 0, "no overdue wakes", nil
	}
	if overdue <= 5 {
		return 1, fmt.Sprintf("%d wake(s) overdue", overdue),
			[]string{"Domain work backlog — not a scheduler daemon failure. Run 'mpm ops review --stale' to triage."}
	}
	return 1, fmt.Sprintf("%d wakes overdue", overdue),
		[]string{"Domain work backlog — not a scheduler daemon failure. Run 'mpm ops review --stale' to triage."}
}

func statusSeverity(status string) int {
	switch status {
	case "PASS":
		return 0
	case "WARN":
		return 1
	default:
		return 2
	}
}

func overdueSeverityToStatus(sev int) string {
	switch sev {
	case 0:
		return "PASS"
	case 1:
		return "WARN"
	default:
		return "FAIL"
	}
}

// checkReviewBacklog counts the memories due for spaced review.
//
// The rule is the substrate's ONE rule (internal/core/review.go), and
// the window is its ONE constant. The check used to call
// GetSpacedReinforcementReview(14, 100) and report len(candidates) as
// the backlog size — which was a SAMPLE reported as a TOTAL, so a
// backlog of 160 was reported as "60 memories due" (the 100-candidate
// sample, truncated by the query's own ordering) and clearing it
// changed nothing.
//
// The count is now a real count, and the recommendation names the
// commands that actually do the work.
func (s *DoctorService) checkReviewBacklog() DoctorCheck {
	check := DoctorCheck{Name: "Review backlog"}
	dm := s.dm
	if dm == nil {
		check.Status = "WARN"
		check.Message = "could not query review candidates: no database"
		return check
	}

	n, err := dm.CountMemoriesDueForReview(mpminternal.ReviewDueAfterDays)
	if err != nil {
		check.Status = "WARN"
		check.Message = fmt.Sprintf("could not query review candidates: %v", err)
		return check
	}
	if n == 0 {
		check.Status = "PASS"
		check.Message = fmt.Sprintf("no memories due for review (window: %dd)", mpminternal.ReviewDueAfterDays)
		return check
	}
	check.Status = "WARN"
	if n <= 5 {
		check.Message = fmt.Sprintf("%d memories due for spaced review", n)
	} else {
		check.Message = fmt.Sprintf("%d memories due for spaced review (>5 considered backlog)", n)
	}
	// The recommendation has to be TRUE. "Run this to clear the
	// backlog" pointed at a command that only LISTED the backlog, so
	// following the instruction changed nothing and the warning
	// returned. It now names the two steps: list, then record.
	check.Details = []string{
		fmt.Sprintf("Run 'mpm ops review --stale' to list them (window: %dd).", mpminternal.ReviewDueAfterDays),
		"Then 'mpm ops review --ack <id>' (or '--ack-all') records the review and clears it.",
	}
	return check
}

// checkMemoryLLM inspects the canonical generative profile binding
// for memory operations (synthesis, planning, summarising). This is
// the primary/general LLM row Doctor surfaces; the runtime resolves
// it via cfg.ProfileFor("memory") (see cmd/mpm/main.go:resolveDashboardLLM
// and internal/core/synth/client.go:NewSynthClient). Distinct from the
// Critic slot (which is review-only) and the Embedding slot (which is
// retrieval-only).
//
// Memory LLM is classified as REQUIRED for normal LLM-backed MPM work:
// absence surfaces as WARN (not INFO) so operators see it on the
// Doctor trust-signal flagship. This asymmetry vs Embedding
// (INFO when absent) is intentional and matches the runtime contract:
// synthesis is required for memory consolidation; embedding is a
// retrieval-augmentation feature the substrate degrades gracefully
// without.
//
// Verdict matrix:
//
//	A. mpm_config.json absent (fresh install / test env) → INFO
//	B. mpm_config.json unreadable                       → WARN
//	C. binding == "disabled" sentinel                    → INFO
//	D. explicit binding points at a missing profile     → WARN
//	   (a genuinely broken binding, whether or not the
//	   default-profile fallback happens to cover for it)
//	E. no explicit binding and nothing resolves at all   → WARN
//	F. profile resolved but a required field is missing → WARN
//	   (provider / model / base_url — credential
//	   state is NEVER included in the message)
//	G. profile resolved and structurally complete       → PASS
//	   (the row names the source of the resolution: an
//	   explicit binding, the "default" profile, or the
//	   legacy synth block)
//
// 2026-10-23 (HAL-9001 Finding 3): this check used to read the
// RAW binding (`cfg.DefaultComponentProfile("memory")`) and
// report WARN "no profile configured" whenever Components["memory"]
// was unset — even when the runtime would happily resolve the
// memory component through Profiles["default"]. The onboarding
// wizard writes Profiles["default"] (the canonical destination,
// cmd/mpm/handlers_config.go:201) and does not write an explicit
// memory binding, so a correctly configured install was reported
// as having no memory LLM at all.
//
// The diagnostic now resolves through the SAME canonical resolver
// the runtime uses — config.ResolveProfile("memory") — whose
// documented precedence chain (internal/core/config/config.go:245)
// is: explicit binding, then Profiles["default"], then the legacy
// synth block. The dashboard (resolveDashboardLLM), the onboarding
// plan (planModelStep) and the synthesis worker already resolve
// that way; Doctor was the odd one out.
//
// The fallback is made VISIBLE rather than hidden: the row says
// which profile the component resolves to and whether that
// resolution was inherited. A broken explicit binding still WARNs,
// because an operator who bound "review" and got "default" has a
// configuration that does not do what they asked.
//
// The configuration model is deliberately NOT changed: the wizard
// still writes Profiles["default"], and the resolver still falls
// back to it. Binding every component explicitly at wizard time
// would change what `mpm config component list` reports for every
// operator without changing what the runtime actually resolves.
//
// The "config absent" branch (A) is INFO rather than WARN because
// it matches the dashboard's resolveDashboardLLM behaviour and
// avoids spurious warnings in test scenarios that don't write a
// mpm_config.json. A real operator with a configured install will
// always have the file present, so the WARN surface there is
// accurate. The asymmetry vs Embedding (also INFO when absent) is
// consistent: when the substrate has no configured providers at
// all, the trust-signal flagship should not light up.
//
// Actual endpoint reachability is reported separately by the probe
// layer (Critic row — when the profile fingerprint dedupes critic
// and memory into a single network probe). This check deliberately
// performs no IO; it shares the same fingerprint with Critic, so a
// second probe would duplicate network traffic for the same target.
func (s *DoctorService) checkMemoryLLM() DoctorCheck {
	check := DoctorCheck{Name: "Memory LLM"}

	// A. Distinguish "config file missing" from "config exists
	// but Components[memory] is unset". config.LoadConfig hides
	// the not-exist path behind an empty-defaults return; we
	// stat directly so the operator-facing verdict can be
	// honest about whether a config file is present at all.
	if _, statErr := os.Stat(config.ConfigPath()); errors.Is(statErr, fs.ErrNotExist) {
		check.Status = "INFO"
		check.Message = "no config file present"
		check.Details = []string{
			"Run 'mpm config' to set up a generative profile, or `mpm doctor` from a configured workspace.",
		}
		return check
	}

	cfg, err := config.LoadConfig()
	if err != nil || cfg == nil {
		// B. Config unreadable — we cannot diagnose the binding.
		// Fail safe as WARN rather than silently dropping the row,
		// so a config-file permission error surfaces on Doctor.
		check.Status = "WARN"
		check.Message = "could not read mpm_config.json"
		check.Details = []string{
			"Run 'mpm config show' to inspect the config or 'mpm doctor' as the config-owning user.",
		}
		return check
	}

	// C. Canonical resolution. Doctor and the runtime must agree on
	// what the memory component resolves to, so this is
	// config.ResolveProfile — the one precedence chain in the
	// package — rather than a hand-rolled read of the raw binding.
	resolution := cfg.ResolveProfile("memory")

	// C. binding == "disabled" sentinel — only meaningful for the
	// embedding component (per config.ResolveProfile); for memory
	// we surface INFO with the same wording the embedding check
	// uses for its disabled state, so operators see one consistent
	// vocabulary.
	if resolution.ConfiguredName == "disabled" {
		check.Status = "INFO"
		check.Message = "intentionally disabled"
		return check
	}

	// D. Explicit binding that points at a profile that does NOT
	// exist. This is a genuinely broken binding: the operator asked
	// for a specific profile and the runtime cannot give it to
	// them. The resolver falls through to Profiles["default"] (and
	// the row says so), but the verdict stays WARN — a silent
	// fallback would hide a configuration that does not do what the
	// operator asked for. The recommended `profile add` form uses
	// ONLY the documented noninteractive flags (--model,
	// --base-url) per the public CLI contract.
	if resolution.ConfiguredName != "" {
		if _, ok := cfg.Profiles[resolution.ConfiguredName]; !ok {
			check.Status = "WARN"
			check.Message = fmt.Sprintf("profile %q not found", resolution.ConfiguredName)
			check.Details = []string{
				fmt.Sprintf("Run 'mpm config profile add %s --model <model> --base-url <url>' to create it, or 'mpm config component set memory <other>' to rebind.", resolution.ConfiguredName),
			}
			if resolution.Profile != nil {
				check.Details = append(check.Details,
					fmt.Sprintf("Until then the runtime falls back to profile %q.", resolution.Profile.Name))
			}
			return check
		}
	}

	// E. Nothing resolves — no explicit binding, no "default"
	// profile, no legacy synth block. There is genuinely no usable
	// profile for the memory component.
	if resolution.Profile == nil {
		check.Status = "WARN"
		check.Message = "no profile configured"
		// Remediation uses ONLY the public `profile add` contract:
		// `--model` and `--base-url` (the flags advertised in
		// `mpm config profile add --help`). `--provider` is an
		// undocumented escape hatch on `profile add`; for branded
		// provider IDs the canonical path is
		// `mpm config profile set <name> provider <id>` against
		// an existing profile. Doctor must not advertise flags the
		// CLI does not list in its help surface.
		check.Details = []string{
			"Run 'mpm config profile add <name> --model <model> --base-url <url>' to create a profile,",
			"then 'mpm config component set memory <name>' to bind it.",
		}
		return check
	}

	p := resolution.Profile

	// F. profile exists but lacks a material field. The message
	// names the missing field(s) but NEVER includes the credential
	// (api_key) or any value-bearing secret. The remediation
	// command uses the canonical `profile set` path — one
	// command per missing field — and lists ONLY the fields
	// that are actually missing (so we don't tell the operator
	// to re-set fields that are already present). Placeholders
	// (<id>, <model>, <url>) are abstract; values must come from
	// the operator's environment, never from argv.
	var missing []string
	if p.Provider == "" {
		missing = append(missing, "provider")
	}
	if p.Model == "" {
		missing = append(missing, "model")
	}
	if p.BaseURL == "" {
		missing = append(missing, "base_url")
	}
	if len(missing) > 0 {
		check.Status = "WARN"
		check.Message = fmt.Sprintf("profile %q incomplete (missing: %s)", p.Name, strings.Join(missing, ", "))
		var details []string
		for _, f := range missing {
			details = append(details,
				fmt.Sprintf("Run 'mpm config profile set %s %s <value>' to complete the profile.", p.Name, f))
		}
		check.Details = details
		return check
	}

	// G. profile resolved and structurally complete — PASS.
	// Message uses the canonical `<model> · <Provider>` form
	// (formatProviderModel helper) so it matches the Embedding
	// model row. Network reachability is intentionally NOT
	// asserted here — that's the probe layer's job (Critic
	// row), which shares this profile's fingerprint and
	// therefore performs one IO, not two.
	//
	// The row also names WHERE the resolution came from, so an
	// inherited profile is never mistaken for an explicit binding.
	check.Status = "PASS"
	check.Message = formatProviderModel(p.Provider + ":" + p.Model)
	switch resolution.Source {
	case config.ResolutionDefault:
		check.Message += " (default profile)"
		check.Details = []string{
			"No explicit memory binding; the memory component resolves to the \"default\" profile.",
			"Run 'mpm config component set memory <name>' to bind a dedicated profile.",
		}
	case config.ResolutionLegacy:
		check.Message += " (legacy synth block)"
		check.Details = []string{
			"No explicit memory binding; the memory component resolves to the legacy \"synth\" block.",
			"Run 'mpm config profile add <name> --model <model> --base-url <url>' to migrate to a profile, then 'mpm config component set memory <name>' to bind it.",
		}
	}
	return check
}

// schedulerStatePath returns the canonical scheduler.state.json path.
// Indirected through a package variable so tests can override it without
// touching the production MPM_WORKSPACE / scheduler.StateFilePath()
// machinery — important because the live scheduler.state.json is
// written by a separate process (mpm-scheduler) and overwriting it
// from a unit test would corrupt live state.
var schedulerStatePath = func() string { return scheduler.StateFilePath() }

// readSchedulerStateHeartbeat reads the canonical scheduler.state.json
// (written by internal/scheduler.persistState on every tick) and
// returns process_started_unix + last_tick_unix. The diagnostic uses
// process_started_unix for uptime and last_tick_unix for liveness;
// it does NOT use lastSweepUnix (not persisted by design — see
// internal/scheduler/wake_expiration.go: cronRetentionState is in-process).
//
// Returns (0, 0, err) when the file is unreadable. Callers must handle
// the zero case as "state unavailable" rather than fabricating uptime.
func readSchedulerStateHeartbeat(path string) (int64, int64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, err
	}
	var s struct {
		LastTickUnix       int64 `json:"last_tick_unix"`
		ProcessStartedUnix int64 `json:"process_started_unix"`
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return 0, 0, err
	}
	return s.ProcessStartedUnix, s.LastTickUnix, nil
}

// computeUsage derives the Doctor Usage section from tool_invocations
// via bounded 24h / 7d windows. All queries are bounded by indexed
// timestamp predicates; no full-table scans. Returns a sentinel
// DoctorUsage with Unavailable populated if any query fails so the
// caller can still render the rest of Doctor.
func (s *DoctorService) computeUsage() (*DoctorUsage, error) {
	if s.dm == nil {
		return nil, fmt.Errorf("nil database manager")
	}
	u := &DoctorUsage{
		OutcomeDistribution: map[string]int{},
	}
	now := time.Now().UTC()
	cutoff24h := now.Add(-24 * time.Hour).Unix()
	cutoff7d := now.Add(-7 * 24 * time.Hour).Unix()

	// 1. 24h invocation count.
	if err := s.dm.SQLDB().QueryRow(
		`SELECT COUNT(*) FROM tool_invocations WHERE started_at >= ?`,
		cutoff24h,
	).Scan(&u.Window24hInvocations); err != nil {
		return nil, fmt.Errorf("tool_invocations 24h count: %w", err)
	}

	// 2. 7d invocation count.
	if err := s.dm.SQLDB().QueryRow(
		`SELECT COUNT(*) FROM tool_invocations WHERE started_at >= ?`,
		cutoff7d,
	).Scan(&u.Window7dInvocations); err != nil {
		return nil, fmt.Errorf("tool_invocations 7d count: %w", err)
	}

	// 3. Frameworks observed (7d). Bounded to top 20 by invocation
	// volume to keep the rendered list and the underlying scan
	// deterministic — the registered framework set is small but
	// row count grows without bound.
	rows, err := s.dm.SQLDB().Query(
		`SELECT framework_name FROM tool_invocations
		 WHERE started_at >= ? AND framework_name IS NOT NULL
		 GROUP BY framework_name ORDER BY framework_name LIMIT 20`,
		cutoff7d,
	)
	if err != nil {
		return nil, fmt.Errorf("tool_invocations frameworks: %w", err)
	}
	for rows.Next() {
		var fw string
		if scanErr := rows.Scan(&fw); scanErr != nil {
			rows.Close()
			return nil, fmt.Errorf("tool_invocations framework scan: %w", scanErr)
		}
		u.FrameworksObserved = append(u.FrameworksObserved, fw)
	}
	rows.Close()

	// 4. Most-used tools (7d, top 5).
	rows, err = s.dm.SQLDB().Query(
		`SELECT tool_name, COUNT(*) c FROM tool_invocations
		 WHERE started_at >= ?
		 GROUP BY tool_name ORDER BY c DESC, tool_name LIMIT 5`,
		cutoff7d,
	)
	if err != nil {
		return nil, fmt.Errorf("tool_invocations top-tools: %w", err)
	}
	for rows.Next() {
		var name string
		var count int
		if scanErr := rows.Scan(&name, &count); scanErr != nil {
			rows.Close()
			return nil, fmt.Errorf("tool_invocations top-tools scan: %w", scanErr)
		}
		u.MostUsedTools = append(u.MostUsedTools, DoctorUsedTool{Tool: name, Count: count})
	}
	rows.Close()

	// 5. Outcome distribution (7d). Includes legacy NULL outcome_class
	// rows as "historical/unclassified" — Doctor does not parse
	// error_message to backfill classification for those.
	rows, err = s.dm.SQLDB().Query(
		`SELECT outcome_class, COUNT(*) FROM tool_invocations
		 WHERE started_at >= ?
		 GROUP BY outcome_class`,
		cutoff7d,
	)
	if err != nil {
		return nil, fmt.Errorf("tool_invocations outcomes: %w", err)
	}
	for rows.Next() {
		var class sql.NullString
		var count int
		if scanErr := rows.Scan(&class, &count); scanErr != nil {
			rows.Close()
			return nil, fmt.Errorf("tool_invocations outcomes scan: %w", scanErr)
		}
		if class.Valid {
			u.OutcomeDistribution[class.String] = count
		} else {
			u.HistoricalUnclassified = count
		}
	}
	rows.Close()

	// 6. MCP tool registry size + exposure (in-memory, zero DB cost).
	u.RegisteredTools = len(tools.Registry)
	u.ExposedTools = defaultCoreToolCount()
	u.ExposedToolsUnfiltered = u.RegisteredTools
	u.MCPExposeAllEnv = os.Getenv("MPM_EXPOSE_ALL_TOOLS") != ""

	return u, nil
}

// defaultCoreToolCount returns the size of the canonical initial MCP
// surface (3: mpm_memory, mpm_context, mpm_help). The set lives in
// cmd/mpm-mcp/main.go:78-101; here we hardcode the same count so
// Doctor does not depend on mpm-mcp internals.
func defaultCoreToolCount() int { return 3 }

// parseUnixOrZero accepts either a unix-seconds integer or the legacy
// SQLite datetime format ("YYYY-MM-DD HH:MM:SS") and returns the
// canonical unix seconds. Zero means unknown / unparseable. Doctor
// treats both forms so the legacy migration window doesn't crash
// Attention rendering.
func parseUnixOrZero(s string) int64 {
	if s == "" {
		return 0
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n
	}
	if t, err := time.Parse("2006-01-02 15:04:05", s); err == nil {
		return t.Unix()
	}
	return 0
}

// computeAttention derives the Doctor Attention section from
// system_audit_log and audit_cluster_proposals. Three bounded
// sub-areas; no full-table scans.
func (s *DoctorService) computeAttention() (*DoctorAttention, error) {
	if s.dm == nil {
		return nil, fmt.Errorf("nil database manager")
	}
	a := &DoctorAttention{
		OperationalEvents: []DoctorOperationalEvent{},
		AuditClusters:     []DoctorAuditCluster{},
	}
	now := time.Now().UTC()
	cutoff7d := now.Add(-7 * 24 * time.Hour).Unix()

	// 0. Operator-attention backlog: lesson proposals awaiting review.
	//
	//     Counted FIRST and independently, because its failure mode is
	//     different from the audit-log queries below. Those describe
	//     operational history; this describes work the operator owes
	//     the substrate. A count that cannot be taken must degrade to
	//     "unavailable" FOR THIS FIELD ONLY — it must not take the
	//     operational and cluster sections down with it, and it must
	//     never be reported as 0.
	//
	//     A pending proposal is a DECISION NOT YET MADE, not a fault:
	//     it is deliberately not a Check, contributes nothing to
	//     Passed/Warnings/Failed, and cannot change the health verdict.
	if n, err := s.dm.CountPendingLessonProposals(); err == nil {
		a.LessonProposals = &pendingLessonProposalsJSON{Pending: &n}
	} else {
		slog.Warn("doctor lesson proposal count failed", "component", "lesson_proposals", "err", err.Error())
		unavailable := newPendingLessonProposalsJSON(nil)
		a.LessonProposals = &unavailable
	}

	// 1. Operational events: bounded recent audit_log rows where
	//    level IN (error, fatal, critical). Caller / policy failures
	//    (validation / not_found / conflict) and intentional security
	//    blocks are EXCLUDED — those are not MPM operational
	//    problems.
	rows, err := s.dm.SQLDB().Query(
		`SELECT component,
		        COALESCE(event_code, '') AS event_code,
		        COUNT(*) AS c,
		        CAST(MAX(COALESCE(CAST(strftime('%s', created_at) AS INTEGER), CAST(created_at AS INTEGER))) AS TEXT) AS last_seen
		 FROM system_audit_log
		 WHERE level IN ('error','fatal','critical')
		   AND COALESCE(CAST(strftime('%s', created_at) AS INTEGER), CAST(created_at AS INTEGER)) >= ?
		   AND component != 'security'
		 GROUP BY component, event_code
		 ORDER BY c DESC, last_seen DESC
		 LIMIT 5`,
		cutoff7d,
	)
	if err != nil {
		return nil, fmt.Errorf("system_audit_log operational: %w", err)
	}
	for rows.Next() {
		var ev DoctorOperationalEvent
		var lastSeenStr string
		if scanErr := rows.Scan(&ev.Component, &ev.EventCode, &ev.Count, &lastSeenStr); scanErr != nil {
			rows.Close()
			return nil, fmt.Errorf("system_audit_log operational scan: %w", scanErr)
		}
		ev.LastSeen = parseUnixOrZero(lastSeenStr)
		a.OperationalEvents = append(a.OperationalEvents, ev)
		a.OperationalIssues7d += ev.Count
	}
	rows.Close()

	// 2. Active audit clusters (bounded high-volume). last_seen is
	//    INTEGER per schema, but pre-migration rows may carry the
	//    legacy TEXT format ("YYYY-MM-DD HH:MM:SS"). Scan into a
	//    NullString and fall back gracefully so Doctor tolerates the
	//    mixed-type legacy state without crashing.
	rows, err = s.dm.SQLDB().Query(
		`SELECT component, count,
		        COALESCE(CAST(strftime('%s', last_seen) AS INTEGER), CAST(last_seen AS INTEGER)) AS last_seen,
		        status
		 FROM audit_cluster_proposals
		 WHERE status = 'active' AND count > 1
		 ORDER BY count DESC, COALESCE(CAST(strftime('%s', last_seen) AS INTEGER), CAST(last_seen AS INTEGER)) DESC
		 LIMIT 5`,
	)
	if err != nil {
		return nil, fmt.Errorf("audit_cluster_proposals: %w", err)
	}
	for rows.Next() {
		var cl DoctorAuditCluster
		var lastSeenRaw sql.NullString
		if scanErr := rows.Scan(&cl.Component, &cl.Count, &lastSeenRaw, &cl.Status); scanErr != nil {
			rows.Close()
			return nil, fmt.Errorf("audit_cluster_proposals scan: %w", scanErr)
		}
		if lastSeenRaw.Valid {
			cl.LastSeen = parseUnixOrZero(lastSeenRaw.String)
		}
		a.AuditClusters = append(a.AuditClusters, cl)
	}
	rows.Close()

	// 3. Security policy events: bounded count of deliberate
	//    sensitive / poison content blocks. NOT MPM failures.
	if err := s.dm.SQLDB().QueryRow(
		`SELECT COUNT(*) FROM system_audit_log
		 WHERE component = 'security'
		   AND event_code IN ('memory_save_sensitive_content_blocked',
		                     'memory_save_poison_content_blocked')
		   AND COALESCE(CAST(strftime('%s', created_at) AS INTEGER), CAST(created_at AS INTEGER)) >= ?`,
		cutoff7d,
	).Scan(&a.SecurityEvents7d); err != nil {
		return nil, fmt.Errorf("system_audit_log security: %w", err)
	}

	return a, nil
}
