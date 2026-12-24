// compaction_wake.go — fixed-Omega remote disposition of the scheduled
// epistemic-compaction wake (issue #347).
//
// The nightly `epistemic-compaction` scheduled task injects one
// kind=cron scheduled_wakes row with reason `cron:epistemic-compaction`.
// The opportunistic fold delivers that wake to the agent on its next
// MPM call. A local agent can invoke mpm_system action=compact and
// mpm_wakes resolve directly; remote Omega cannot — the gateway's
// allowlist exposes neither. This file supplies the narrow backend
// machinery behind two reviewed gateway operations:
//
//   - CompactionWakeStatus: read-only pressure gauge plus a bounded list
//     of recent compaction wakes (full ids, age/staleness, recorded
//     disposition).
//   - DisposeCompactionWake: one exact compaction wake id → either
//     retire a stale (>24h) wake without compacting, or run ONE bounded
//     force=false CompactEpistemologyDrain (existing machinery) and
//     record a durable, replay-safe receipt in the wake row's metadata.
//
// Invariants:
//
//   - force is structurally absent: CompactEpistemologyDrain is always
//     called with force=false. The throttle gate stays in force.
//   - A stale wake is never compacted; it is retired with reason
//     obsolete (fired via wake-resolver if still pending). A delivered
//     (already-fired) stale wake records the same disposition without
//     rewriting the fold's fired_at.
//   - The shared semantic-stage budget is passed through unchanged to
//     CompactEpistemologyDrain. This surface neither widens nor games
//     it, and it stops on the drain's first stop_reason.
//   - The drain still records synthesis as PENDING lesson proposals;
//     nothing here promotes a lesson.
//   - Replay-safe: a durable claim is written before any synthesis.
//     Repeating the same wake id returns the recorded receipt (or the
//     in-progress claim) and never drains a second time. A crash after
//     the claim leaves the claim truthful (in_progress) rather than
//     inviting a duplicate drain.
//   - No new table/column/migration: the disposition lives in the
//     wake row's existing metadata JSON under the fixed key
//     `remote_compaction_disposition`, preserving all prior keys
//     (kind/task_id/directive_id/expired).
package internal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"
)

const (
	// RemoteCompactionWakeReason is the reason carried by the
	// scheduled epistemic-compaction cron wake.
	RemoteCompactionWakeReason = "cron:epistemic-compaction"
	// RemoteCompactionWakeTaskID is the scheduled_tasks id whose cron
	// produces the compaction wake.
	RemoteCompactionWakeTaskID = "epistemic-compaction"
	// RemoteCompactionDefaultMaxBatches is the default semantic-stage
	// budget for one remote disposition (matches the documented
	// force=false/max_batches=5 runbook).
	RemoteCompactionDefaultMaxBatches = 5
	// RemoteCompactionMaxBatches is the existing hard cap on semantic
	// stages per drain invocation (compactDrainMaxBatchesHardCap).
	RemoteCompactionMaxBatches = compactDrainMaxBatchesHardCap
	// RemoteCompactionStaleAfterSeconds is the seeded 24-hour stale
	// boundary: a wake older than this is retired, never compacted.
	RemoteCompactionStaleAfterSeconds int64 = 24 * 60 * 60
	// RemoteCompactionStatusWakeLimit is the fixed number of recent
	// compaction wakes returned by status.
	RemoteCompactionStatusWakeLimit = 10
	// RemoteCompactionDispositionMetadataKey is the metadata key holding
	// the durable disposition receipt.
	RemoteCompactionDispositionMetadataKey = "remote_compaction_disposition"

	remoteCompactionReceiptVersion  = 1
	remoteCompactionFailureMaxBytes = 512
	remoteCompactionMetadataRetries = 5
)

// CompactionWakeRefusal is a typed, structured refusal from the fixed
// compaction-wake surface. Callers map Code to a truthful success:false
// envelope; the wake row is left untouched.
type CompactionWakeRefusal struct {
	Code   string
	Detail string
}

func (e *CompactionWakeRefusal) Error() string {
	if e == nil {
		return ""
	}
	if e.Detail != "" {
		return e.Code + ": " + e.Detail
	}
	return e.Code
}

// remoteCompactionDrainSummary is the durable record of one drain
// attempt. Force is always recorded false.
type remoteCompactionDrainSummary struct {
	Force               bool     `json:"force"`
	StopReason          string   `json:"stop_reason"`
	SkippedReason       string   `json:"skipped_reason,omitempty"`
	BatchesProcessed    int      `json:"batches_processed"`
	RawProcessed        int      `json:"raw_processed"`
	LessonsCreated      int      `json:"lessons_created"`
	ProposalsCreated    int      `json:"proposals_created"`
	RawRemaining        int      `json:"raw_remaining"`
	ActionablePending   int      `json:"actionable_pending"`
	SemanticStagesSpent int      `json:"semantic_stages_spent"`
	RowsDeferred        int      `json:"rows_deferred"`
	RawDeferred         int      `json:"raw_deferred"`
	FailedBatch         int      `json:"failed_batch,omitempty"`
	FailureReason       string   `json:"failure_reason,omitempty"`
	ProposalIDs         []string `json:"proposal_ids,omitempty"`
	DeferralBatchIDs    []string `json:"deferral_batch_ids,omitempty"`
}

// remoteCompactionReceipt is the durable disposition record stored in
// the wake row's metadata. ClaimToken is internal to the in_progress
// claim and omitted once a terminal outcome is recorded.
type remoteCompactionReceipt struct {
	Version        int                           `json:"version"`
	Outcome        string                        `json:"outcome"`
	ClaimToken     string                        `json:"claim_token,omitempty"`
	StartedAt      int64                         `json:"started_at"`
	FinishedAt     int64                         `json:"finished_at,omitempty"`
	MaxBatches     int                           `json:"max_batches,omitempty"`
	WakeAgeSeconds int64                         `json:"wake_age_seconds"`
	RetiredReason  string                        `json:"retired_reason,omitempty"`
	Drain          *remoteCompactionDrainSummary `json:"drain,omitempty"`
}

type compactionWakeRow struct {
	targetTime int64
	reason     string
	fired      int
	firedAt    sql.NullInt64
	firedBy    sql.NullString
	createdBy  string
	metadata   sql.NullString
}

func readCompactionWakeRow(node DBNode, wakeID string) (*compactionWakeRow, error) {
	var row compactionWakeRow
	err := node.QueryRowTracked(`
		SELECT target_time, reason, fired, fired_at, fired_by, created_by, metadata
		FROM scheduled_wakes WHERE id = ?
	`, wakeID).Scan(&row.targetTime, &row.reason, &row.fired, &row.firedAt, &row.firedBy, &row.createdBy, &row.metadata)
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func isValidRemoteCompactionOutcome(outcome string) bool {
	switch outcome {
	case "in_progress", "completed", "stopped", "failed", "stale_retired":
		return true
	}
	return false
}

func parseWakeMetadataDoc(metadata sql.NullString) map[string]json.RawMessage {
	doc := map[string]json.RawMessage{}
	if !metadata.Valid || strings.TrimSpace(metadata.String) == "" {
		return doc
	}
	var parsed map[string]json.RawMessage
	if err := json.Unmarshal([]byte(metadata.String), &parsed); err != nil || parsed == nil {
		return doc
	}
	return parsed
}

func wakeMetadataStringValue(doc map[string]json.RawMessage, key string) string {
	raw, ok := doc[key]
	if !ok {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

func parseRemoteCompactionReceipt(doc map[string]json.RawMessage) (*remoteCompactionReceipt, bool, error) {
	raw, ok := doc[RemoteCompactionDispositionMetadataKey]
	if !ok {
		return nil, false, nil
	}
	var r remoteCompactionReceipt
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, true, fmt.Errorf("malformed %s receipt: %w", RemoteCompactionDispositionMetadataKey, err)
	}
	if r.Version != remoteCompactionReceiptVersion {
		return nil, true, fmt.Errorf("unsupported %s receipt version %d", RemoteCompactionDispositionMetadataKey, r.Version)
	}
	if !isValidRemoteCompactionOutcome(r.Outcome) {
		return nil, true, fmt.Errorf("invalid %s outcome %q", RemoteCompactionDispositionMetadataKey, r.Outcome)
	}
	if r.Outcome == "in_progress" && r.ClaimToken == "" {
		return nil, true, fmt.Errorf("%s in_progress receipt has no claim token", RemoteCompactionDispositionMetadataKey)
	}
	if r.StartedAt <= 0 {
		return nil, true, fmt.Errorf("%s receipt has no started_at", RemoteCompactionDispositionMetadataKey)
	}
	return &r, true, nil
}

func metadataWithRemoteCompactionReceipt(metadata sql.NullString, receipt *remoteCompactionReceipt) (string, error) {
	if WakeMetadataIsCorruptValue(metadata) {
		return "", fmt.Errorf("refusing to overwrite corrupt wake metadata")
	}
	doc := parseWakeMetadataDoc(metadata)
	rawReceipt, err := json.Marshal(receipt)
	if err != nil {
		return "", fmt.Errorf("marshal remote compaction receipt: %w", err)
	}
	doc[RemoteCompactionDispositionMetadataKey] = rawReceipt
	out, err := json.Marshal(doc)
	if err != nil {
		return "", fmt.Errorf("marshal wake metadata with receipt: %w", err)
	}
	return string(out), nil
}

func remoteCompactionReceiptMap(wakeID string, r *remoteCompactionReceipt, duplicate bool) map[string]interface{} {
	out := map[string]interface{}{
		"success":          true,
		"wake_id":          wakeID,
		"outcome":          r.Outcome,
		"duplicate":        duplicate,
		"started_at":       r.StartedAt,
		"wake_age_seconds": r.WakeAgeSeconds,
		"stale":            r.WakeAgeSeconds > RemoteCompactionStaleAfterSeconds,
	}
	if r.FinishedAt != 0 {
		out["finished_at"] = r.FinishedAt
	}
	if r.MaxBatches != 0 {
		out["max_batches"] = r.MaxBatches
	}
	if r.RetiredReason != "" {
		out["retired_reason"] = r.RetiredReason
	}
	if r.Drain != nil {
		drain := map[string]interface{}{
			"force":                 r.Drain.Force,
			"stop_reason":           r.Drain.StopReason,
			"batches_processed":     r.Drain.BatchesProcessed,
			"raw_processed":         r.Drain.RawProcessed,
			"lessons_created":       r.Drain.LessonsCreated,
			"proposals_created":     r.Drain.ProposalsCreated,
			"raw_remaining":         r.Drain.RawRemaining,
			"actionable_pending":    r.Drain.ActionablePending,
			"semantic_stages_spent": r.Drain.SemanticStagesSpent,
			"rows_deferred":         r.Drain.RowsDeferred,
			"raw_deferred":          r.Drain.RawDeferred,
		}
		if r.Drain.SkippedReason != "" {
			drain["skipped_reason"] = r.Drain.SkippedReason
		}
		if r.Drain.FailedBatch != 0 {
			drain["failed_batch"] = r.Drain.FailedBatch
		}
		if r.Drain.FailureReason != "" {
			drain["failure_reason"] = r.Drain.FailureReason
		}
		if len(r.Drain.ProposalIDs) > 0 {
			drain["proposal_ids"] = append([]string(nil), r.Drain.ProposalIDs...)
		}
		if len(r.Drain.DeferralBatchIDs) > 0 {
			drain["deferral_batch_ids"] = append([]string(nil), r.Drain.DeferralBatchIDs...)
		}
		out["drain"] = drain
	}
	return out
}

func remoteCompactionDispositionSummary(r *remoteCompactionReceipt) map[string]interface{} {
	out := map[string]interface{}{
		"outcome":    r.Outcome,
		"started_at": r.StartedAt,
	}
	if r.FinishedAt != 0 {
		out["finished_at"] = r.FinishedAt
	}
	if r.MaxBatches != 0 {
		out["max_batches"] = r.MaxBatches
	}
	if r.RetiredReason != "" {
		out["retired_reason"] = r.RetiredReason
	}
	if r.Drain != nil {
		out["compaction_executed"] = true
		out["stop_reason"] = r.Drain.StopReason
		out["raw_remaining"] = r.Drain.RawRemaining
		out["actionable_pending"] = r.Drain.ActionablePending
		out["proposals_created"] = r.Drain.ProposalsCreated
		if r.Drain.FailedBatch != 0 {
			out["failed_batch"] = r.Drain.FailedBatch
		}
	} else {
		out["compaction_executed"] = false
	}
	return out
}

func remoteCompactionDrainSummaryFromResult(result *CompactEpistemologyDrainResult, drainErr error, dm CoreDB) *remoteCompactionDrainSummary {
	summary := &remoteCompactionDrainSummary{Force: false}
	if result == nil {
		summary.StopReason = "failure"
		if drainErr != nil {
			summary.FailureReason = truncateString(strings.ToValidUTF8(drainErr.Error(), "\uFFFD"), remoteCompactionFailureMaxBytes)
		}
		if pressure, err := gatherEpistemicPressureFrom(dm); err == nil {
			summary.RawRemaining = pressure.RawCount
			summary.ActionablePending = pressure.ActionablePending
		}
		return summary
	}

	summary.StopReason = result.StopReason
	summary.SkippedReason = result.SkippedReason
	summary.BatchesProcessed = result.BatchesProcessed
	summary.RawProcessed = result.RawProcessed
	summary.LessonsCreated = result.LessonsCreated
	summary.ProposalsCreated = result.ProposalsCreated
	summary.RawRemaining = result.RawRemaining
	summary.ActionablePending = result.ActionablePending
	summary.SemanticStagesSpent = result.StagesSpent
	summary.RowsDeferred = result.RowsDeferred
	summary.RawDeferred = result.RawDeferred
	summary.FailedBatch = result.FailedBatch
	summary.FailureReason = truncateString(strings.ToValidUTF8(result.FailureReason, "\uFFFD"), remoteCompactionFailureMaxBytes)
	if len(result.ProposalIDs) > 0 {
		summary.ProposalIDs = append([]string(nil), result.ProposalIDs...)
	}
	if len(result.DeferralBatchIDs) > 0 {
		summary.DeferralBatchIDs = append([]string(nil), result.DeferralBatchIDs...)
	}
	if drainErr != nil {
		if summary.StopReason != "failure" {
			summary.StopReason = "failure"
		}
		if summary.FailureReason == "" {
			summary.FailureReason = truncateString(strings.ToValidUTF8(drainErr.Error(), "\uFFFD"), remoteCompactionFailureMaxBytes)
		}
	}
	if !result.Success && summary.StopReason == "" {
		summary.StopReason = "failure"
	}
	return summary
}

func logCompactionWakeDisposition(dm CoreDB, wakeID string, r *remoteCompactionReceipt) {
	ctx := AuditContext{
		"wake_id": wakeID,
		"outcome": r.Outcome,
	}
	if r.RetiredReason != "" {
		ctx["retired_reason"] = r.RetiredReason
	}
	if r.Drain != nil {
		ctx["stop_reason"] = r.Drain.StopReason
		ctx["raw_remaining"] = r.Drain.RawRemaining
		ctx["actionable_pending"] = r.Drain.ActionablePending
		ctx["proposals_created"] = r.Drain.ProposalsCreated
	}
	if r.Outcome == "stale_retired" {
		dm.LogAudit(AuditInfo, "wake-resolver",
			fmt.Sprintf("resolve_wake %s reason=%s", wakeID, r.RetiredReason), "", ctx)
		return
	}
	dm.LogAudit(AuditInfo, "remote_compaction",
		fmt.Sprintf("compaction wake disposition wake=%s outcome=%s", wakeID, r.Outcome), "", ctx)
}

// CompactionWakeStatus is read-only: it returns the canonical pressure
// gauge plus a bounded newest-first list of compaction wakes, each with
// its full id, age/staleness and any durable disposition summary. It
// never writes scheduled_wakes (the MCP adapter's normal opportunistic
// fold remains the only delivery path).
func CompactionWakeStatus(dm CoreDB, now time.Time, limit int) (map[string]interface{}, error) {
	if limit <= 0 || limit > 25 {
		limit = RemoteCompactionStatusWakeLimit
	}
	pressure, err := gatherEpistemicPressureFrom(dm)
	if err != nil {
		return nil, fmt.Errorf("compaction wake status: pressure: %w", err)
	}

	ctx := context.Background()
	rows, err := dm.SQLDB().QueryContext(ctx, `
		SELECT id, reason, target_time, fired, fired_at, fired_by, created_by, metadata
		FROM scheduled_wakes
		WHERE reason = ?
		ORDER BY target_time DESC, created_at DESC, id DESC
		LIMIT ?
	`, RemoteCompactionWakeReason, limit)
	if err != nil {
		return nil, fmt.Errorf("compaction wake status: list wakes: %w", err)
	}
	defer rows.Close()

	nowUnix := now.Unix()
	wakes := make([]map[string]interface{}, 0)
	for rows.Next() {
		var (
			id, reason, createdBy string
			targetTime            int64
			fired                 int
			firedAt               sql.NullInt64
			firedBy               sql.NullString
			metadata              sql.NullString
		)
		if err := rows.Scan(&id, &reason, &targetTime, &fired, &firedAt, &firedBy, &createdBy, &metadata); err != nil {
			return nil, fmt.Errorf("compaction wake status: scan wake: %w", err)
		}
		age := nowUnix - targetTime
		overdue := age
		if overdue < 0 {
			overdue = 0
		}
		entry := map[string]interface{}{
			"id":              id,
			"reason":          reason,
			"target_time":     targetTime,
			"target_iso":      time.Unix(targetTime, 0).UTC().Format(time.RFC3339),
			"age_seconds":     age,
			"overdue_seconds": overdue,
			"stale":           age > RemoteCompactionStaleAfterSeconds,
			"due":             targetTime <= nowUnix,
			"fired":           fired != 0,
			"created_by":      createdBy,
		}
		if firedAt.Valid {
			entry["fired_at"] = firedAt.Int64
		}
		if firedBy.Valid && firedBy.String != "" {
			entry["fired_by"] = firedBy.String
		}
		if WakeMetadataIsCorruptValue(metadata) {
			entry["metadata_corrupt"] = true
			wakes = append(wakes, entry)
			continue
		}
		doc := parseWakeMetadataDoc(metadata)
		if kind := wakeMetadataStringValue(doc, "kind"); kind != "" {
			entry["kind"] = kind
		}
		if taskID := wakeMetadataStringValue(doc, "task_id"); taskID != "" {
			entry["task_id"] = taskID
		}
		if directiveID := wakeMetadataStringValue(doc, "directive_id"); directiveID != "" {
			entry["directive_id"] = truncateString(directiveID, 256)
		}
		receipt, has, perr := parseRemoteCompactionReceipt(doc)
		if perr != nil {
			entry["disposition_corrupt"] = true
		} else if has {
			entry["disposition"] = remoteCompactionDispositionSummary(receipt)
		}
		wakes = append(wakes, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("compaction wake status: iterate wakes: %w", err)
	}

	return map[string]interface{}{
		"pressure":            pressure,
		"wakes":               wakes,
		"count":               len(wakes),
		"wake_limit":          limit,
		"stale_after_seconds": RemoteCompactionStaleAfterSeconds,
	}, nil
}

// DisposeCompactionWake disposes one exact compaction wake for fixed
// Omega. It returns a truthful disposition envelope (success:true means
// the disposition receipt was recorded; inspect outcome/stop_reason)
// or a *CompactionWakeRefusal for a malformed/unknown/ineligible wake.
func DisposeCompactionWake(dm CoreDB, wakeID string, maxBatches int, ac ActiveContext) (map[string]interface{}, error) {
	return disposeCompactionWakeAt(dm, wakeID, maxBatches, ac, time.Now())
}

func disposeCompactionWakeAt(dm CoreDB, wakeID string, maxBatches int, ac ActiveContext, now time.Time) (map[string]interface{}, error) {
	if wakeID == "" {
		return nil, &CompactionWakeRefusal{Code: "wake_id_required", Detail: "wake_id is required"}
	}
	if maxBatches == 0 {
		maxBatches = RemoteCompactionDefaultMaxBatches
	}
	if maxBatches < 1 || maxBatches > RemoteCompactionMaxBatches {
		return nil, &CompactionWakeRefusal{
			Code:   "invalid_max_batches",
			Detail: fmt.Sprintf("max_batches must be between 1 and %d", RemoteCompactionMaxBatches),
		}
	}

	nowUnix := now.Unix()
	claimKind := ""
	var claimReceipt remoteCompactionReceipt
	var claimToken string

	txErr := dm.WithTx(func(node DBNode) error {
		claimKind = ""
		claimReceipt = remoteCompactionReceipt{}
		claimToken = ""

		row, err := readCompactionWakeRow(node, wakeID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return &CompactionWakeRefusal{Code: "wake_not_found", Detail: fmt.Sprintf("wake %q not found", wakeID)}
			}
			return fmt.Errorf("compaction wake dispose: lookup: %w", err)
		}
		if WakeMetadataIsCorruptValue(row.metadata) {
			return &CompactionWakeRefusal{
				Code:   "corrupt_metadata",
				Detail: "wake metadata is not a parseable JSON document; the row is left untouched",
			}
		}
		doc := parseWakeMetadataDoc(row.metadata)
		if row.reason != RemoteCompactionWakeReason ||
			wakeMetadataStringValue(doc, "kind") != "cron" ||
			wakeMetadataStringValue(doc, "task_id") != RemoteCompactionWakeTaskID {
			return &CompactionWakeRefusal{
				Code:   "not_compaction_wake",
				Detail: "only the cron:epistemic-compaction wake is in scope for this disposition path",
			}
		}

		existing, has, perr := parseRemoteCompactionReceipt(doc)
		if perr != nil {
			return &CompactionWakeRefusal{Code: "corrupt_disposition", Detail: perr.Error()}
		}
		if has {
			claimKind = "existing"
			claimReceipt = *existing
			return nil
		}

		age := nowUnix - row.targetTime
		if age < 0 {
			return &CompactionWakeRefusal{
				Code:   "not_due",
				Detail: fmt.Sprintf("wake target_time is %d seconds in the future", -age),
			}
		}

		if age > RemoteCompactionStaleAfterSeconds {
			receipt := remoteCompactionReceipt{
				Version:        remoteCompactionReceiptVersion,
				Outcome:        "stale_retired",
				StartedAt:      nowUnix,
				FinishedAt:     nowUnix,
				WakeAgeSeconds: age,
				RetiredReason:  "obsolete",
			}
			newMeta, merr := metadataWithRemoteCompactionReceipt(row.metadata, &receipt)
			if merr != nil {
				return merr
			}
			newFired, newFiredAt, newFiredBy := row.fired, row.firedAt, row.firedBy
			if row.fired == 0 {
				newFired = 1
				newFiredAt = sql.NullInt64{Int64: nowUnix, Valid: true}
				newFiredBy = sql.NullString{String: "wake-resolver", Valid: true}
			}
			res, uerr := node.ExecTracked(`
				UPDATE scheduled_wakes
				SET metadata = ?, fired = ?, fired_at = ?, fired_by = ?
				WHERE id = ? AND fired = ? AND COALESCE(metadata, '') = COALESCE(?, '')
			`, remoteCompactionMetadataRetries, newMeta, newFired, newFiredAt, newFiredBy, wakeID, row.fired, row.metadata)
			if uerr != nil {
				return fmt.Errorf("compaction wake dispose: retire stale wake: %w", uerr)
			}
			affected, aerr := res.RowsAffected()
			if aerr != nil {
				return fmt.Errorf("compaction wake dispose: retire rows affected: %w", aerr)
			}
			if affected != 1 {
				return fmt.Errorf("compaction wake dispose: retire stale wake CAS wrote %d rows", affected)
			}
			check, cerr := readCompactionWakeRow(node, wakeID)
			if cerr != nil {
				return fmt.Errorf("compaction wake dispose: read back stale retire: %w", cerr)
			}
			if check.fired != 1 {
				return fmt.Errorf("compaction wake dispose: stale retire read back fired=%d, want 1", check.fired)
			}
			checkDoc := parseWakeMetadataDoc(check.metadata)
			readReceipt, ok, rerr := parseRemoteCompactionReceipt(checkDoc)
			if rerr != nil || !ok || !reflect.DeepEqual(readReceipt, &receipt) {
				return fmt.Errorf("compaction wake dispose: stale retire read back receipt mismatch (%v)", rerr)
			}
			claimKind = "stale"
			claimReceipt = receipt
			return nil
		}

		token, terr := newWakeID()
		if terr != nil {
			return fmt.Errorf("compaction wake dispose: claim token: %w", terr)
		}
		receipt := remoteCompactionReceipt{
			Version:        remoteCompactionReceiptVersion,
			Outcome:        "in_progress",
			ClaimToken:     token,
			StartedAt:      nowUnix,
			MaxBatches:     maxBatches,
			WakeAgeSeconds: age,
		}
		newMeta, merr := metadataWithRemoteCompactionReceipt(row.metadata, &receipt)
		if merr != nil {
			return merr
		}
		res, uerr := node.ExecTracked(`
			UPDATE scheduled_wakes
			SET metadata = ?
			WHERE id = ? AND fired = ? AND COALESCE(metadata, '') = COALESCE(?, '')
		`, remoteCompactionMetadataRetries, newMeta, wakeID, row.fired, row.metadata)
		if uerr != nil {
			return fmt.Errorf("compaction wake dispose: claim in progress: %w", uerr)
		}
		affected, aerr := res.RowsAffected()
		if aerr != nil {
			return fmt.Errorf("compaction wake dispose: claim rows affected: %w", aerr)
		}
		if affected != 1 {
			return fmt.Errorf("compaction wake dispose: claim CAS wrote %d rows", affected)
		}
		check, cerr := readCompactionWakeRow(node, wakeID)
		if cerr != nil {
			return fmt.Errorf("compaction wake dispose: read back claim: %w", cerr)
		}
		checkDoc := parseWakeMetadataDoc(check.metadata)
		readReceipt, ok, rerr := parseRemoteCompactionReceipt(checkDoc)
		if rerr != nil || !ok || readReceipt.Outcome != "in_progress" || readReceipt.ClaimToken != token {
			return fmt.Errorf("compaction wake dispose: claim read back mismatch (%v)", rerr)
		}
		claimToken = token
		claimKind = "timely"
		claimReceipt = receipt
		return nil
	})
	if txErr != nil {
		return nil, txErr
	}

	switch claimKind {
	case "existing":
		return remoteCompactionReceiptMap(wakeID, &claimReceipt, true), nil
	case "stale":
		logCompactionWakeDisposition(dm, wakeID, &claimReceipt)
		return remoteCompactionReceiptMap(wakeID, &claimReceipt, false), nil
	case "timely":
		// The claim is durable and committed before any synthesis.
		result, drainErr := dm.CompactEpistemologyDrain(context.Background(), false, maxBatches, ac)
		final := remoteCompactionReceipt{
			Version:        remoteCompactionReceiptVersion,
			StartedAt:      claimReceipt.StartedAt,
			FinishedAt:     time.Now().Unix(),
			MaxBatches:     maxBatches,
			WakeAgeSeconds: claimReceipt.WakeAgeSeconds,
			Drain:          remoteCompactionDrainSummaryFromResult(result, drainErr, dm),
		}
		failed := drainErr != nil || result == nil || !result.Success || final.Drain.StopReason == "failure"
		switch {
		case failed:
			final.Outcome = "failed"
		case final.Drain.StopReason == "no_work" || final.Drain.StopReason == "completed":
			final.Outcome = "completed"
		case final.Drain.StopReason == "threshold_reached" || final.Drain.StopReason == "max_batches_reached":
			final.Outcome = "stopped"
		default:
			final.Outcome = "failed"
		}

		finalizeErr := dm.WithTx(func(node DBNode) error {
			row, err := readCompactionWakeRow(node, wakeID)
			if err != nil {
				return fmt.Errorf("compaction wake dispose: reload for finalize: %w", err)
			}
			if WakeMetadataIsCorruptValue(row.metadata) {
				return &CompactionWakeRefusal{Code: "corrupt_metadata", Detail: "wake metadata became corrupt before finalize"}
			}
			doc := parseWakeMetadataDoc(row.metadata)
			current, has, perr := parseRemoteCompactionReceipt(doc)
			if perr != nil {
				return &CompactionWakeRefusal{Code: "corrupt_disposition", Detail: perr.Error()}
			}
			if !has || current.Outcome != "in_progress" || current.ClaimToken != claimToken {
				return &CompactionWakeRefusal{
					Code:   "claim_conflict",
					Detail: "the in_progress claim owns a different receipt; refusing to overwrite",
				}
			}
			newMeta, merr := metadataWithRemoteCompactionReceipt(row.metadata, &final)
			if merr != nil {
				return merr
			}
			res, uerr := node.ExecTracked(`
				UPDATE scheduled_wakes
				SET metadata = ?
				WHERE id = ? AND fired = ? AND COALESCE(metadata, '') = COALESCE(?, '')
			`, remoteCompactionMetadataRetries, newMeta, wakeID, row.fired, row.metadata)
			if uerr != nil {
				return fmt.Errorf("compaction wake dispose: record final receipt: %w", uerr)
			}
			affected, aerr := res.RowsAffected()
			if aerr != nil {
				return fmt.Errorf("compaction wake dispose: finalize rows affected: %w", aerr)
			}
			if affected != 1 {
				return fmt.Errorf("compaction wake dispose: finalize CAS wrote %d rows", affected)
			}
			check, cerr := readCompactionWakeRow(node, wakeID)
			if cerr != nil {
				return fmt.Errorf("compaction wake dispose: read back final receipt: %w", cerr)
			}
			checkDoc := parseWakeMetadataDoc(check.metadata)
			readReceipt, ok, rerr := parseRemoteCompactionReceipt(checkDoc)
			if rerr != nil || !ok || !reflect.DeepEqual(readReceipt, &final) {
				return fmt.Errorf("compaction wake dispose: final receipt read back mismatch (%v)", rerr)
			}
			return nil
		})
		if finalizeErr != nil {
			return nil, fmt.Errorf("compaction wake dispose: finalize: %w", finalizeErr)
		}
		logCompactionWakeDisposition(dm, wakeID, &final)
		return remoteCompactionReceiptMap(wakeID, &final, false), nil
	default:
		return nil, fmt.Errorf("compaction wake dispose: internal claim kind %q", claimKind)
	}
}
