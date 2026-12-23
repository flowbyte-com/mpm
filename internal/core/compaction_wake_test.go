package internal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const remoteCompactionTestMeta = `{"kind":"cron","source":"cron","task_id":"epistemic-compaction","directive_id":"mpm-seed-epistemic-compaction-policy"}`

func remoteCompactionTestID(hex string) string {
	return "wk-" + strings.Repeat("0", 32-len(hex)) + hex
}

func seedRemoteCompactionWake(t *testing.T, dm *DatabaseManager, id string, targetTime int64, fired int, firedAt *int64, metadata string) {
	t.Helper()
	if metadata == "" {
		metadata = remoteCompactionTestMeta
	}
	var firedAtArg interface{}
	if firedAt != nil {
		firedAtArg = *firedAt
	}
	if _, err := dm.SQLDB().Exec(`
		INSERT INTO scheduled_wakes (id, target_time, reason, fired, fired_at, created_by, metadata)
		VALUES (?, ?, ?, ?, ?, 'mpm-scheduler', ?)
	`, id, targetTime, RemoteCompactionWakeReason, fired, firedAtArg, metadata); err != nil {
		t.Fatalf("seed wake %s: %v", id, err)
	}
}

func setRemoteCompactionThreshold(t *testing.T, dm *DatabaseManager, threshold int) {
	t.Helper()
	if _, err := dm.SQLDB().Exec(`DELETE FROM system_config WHERE key IN ('compaction', 'compaction.last_run')`); err != nil {
		t.Fatalf("clear compaction config: %v", err)
	}
	if _, err := dm.SQLDB().Exec(`
		INSERT INTO system_config (key, raw_json, content_hash) VALUES ('compaction', ?, '')
	`, fmt.Sprintf(`{"raw_threshold":%d}`, threshold)); err != nil {
		t.Fatalf("seed compaction threshold: %v", err)
	}
}

func seedRemoteCompactionRaw(t *testing.T, dm *DatabaseManager, n int) {
	t.Helper()
	base := time.Now().UTC().Add(-2 * time.Hour)
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("rc-raw-%04d", i)
		ts := base.Add(time.Duration(i) * time.Second).Format(time.RFC3339Nano)
		if _, err := dm.SQLDB().Exec(`
			INSERT INTO memories (id, collection, content, created_at, updated_at)
			VALUES (?, 'memories', ?, ?, ?)
		`, id, fmt.Sprintf("remote compaction raw %d", i), ts, ts); err != nil {
			t.Fatalf("seed raw %d: %v", i, err)
		}
	}
}

func remoteCompactionSynthOK() (string, error) {
	b, _ := json.Marshal(CompactLesson{
		Title: "Remote compaction synthesized lesson",
		Body:  "Synthesized from raw memories by the bounded remote drain.",
		Tags:  []string{"remote-compaction-test"},
	})
	return string(b), nil
}

func remoteCompactionWakeMetaString(t *testing.T, dm *DatabaseManager, id string) string {
	t.Helper()
	var meta string
	if err := dm.QueryRowTracked(`SELECT COALESCE(metadata, '') FROM scheduled_wakes WHERE id = ?`, id).Scan(&meta); err != nil {
		t.Fatalf("read wake metadata %s: %v", id, err)
	}
	return meta
}

func remoteCompactionStoredReceipt(t *testing.T, dm *DatabaseManager, id string) *remoteCompactionReceipt {
	t.Helper()
	meta := remoteCompactionWakeMetaString(t, dm, id)
	doc := parseWakeMetadataDoc(sql.NullString{String: meta, Valid: meta != ""})
	r, has, err := parseRemoteCompactionReceipt(doc)
	if err != nil {
		t.Fatalf("parse disposition receipt %s: %v (meta=%s)", id, err, meta)
	}
	if !has {
		t.Fatalf("wake %s has no disposition receipt (meta=%s)", id, meta)
	}
	return r
}

func TestCompactionWakeStatus_ReadOnlyAndScoped(t *testing.T) {
	dm := NewTestDM(t)
	now := time.Unix(1_810_000_000, 0)
	setRemoteCompactionThreshold(t, dm, 1)
	seedRemoteCompactionRaw(t, dm, 2)

	timelyID := remoteCompactionTestID("11111111111111111111111111111111")
	staleID := remoteCompactionTestID("22222222222222222222222222222222")
	otherID := remoteCompactionTestID("33333333333333333333333333333333")
	seedRemoteCompactionWake(t, dm, timelyID, now.Add(-10*time.Minute).Unix(), 1, nil, "")
	seedRemoteCompactionWake(t, dm, staleID, now.Add(-25*time.Hour).Unix(), 0, nil, "")
	if _, err := dm.SQLDB().Exec(`
		INSERT INTO scheduled_wakes (id, target_time, reason, fired, created_by, metadata)
		VALUES (?, ?, 'cron:other-task', 0, 'mpm-scheduler', '{"kind":"cron","task_id":"other-task"}')
	`, otherID, now.Add(-time.Minute).Unix()); err != nil {
		t.Fatalf("seed unrelated wake: %v", err)
	}
	beforeMeta := remoteCompactionWakeMetaString(t, dm, timelyID)
	before := map[string]int{}
	for _, id := range []string{timelyID, staleID} {
		var fired int
		if err := dm.QueryRowTracked(`SELECT fired FROM scheduled_wakes WHERE id = ?`, id).Scan(&fired); err != nil {
			t.Fatal(err)
		}
		before[id] = fired
	}

	status, err := CompactionWakeStatus(dm, now, RemoteCompactionStatusWakeLimit)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	pressure, ok := status["pressure"].(EpistemicPressureData)
	if !ok {
		t.Fatalf("pressure type = %T", status["pressure"])
	}
	if pressure.RawCount != 2 || pressure.ActionablePending != 2 || !pressure.Exceeded {
		t.Fatalf("pressure = %+v", pressure)
	}
	wakes, ok := status["wakes"].([]map[string]interface{})
	if !ok {
		t.Fatalf("wakes type = %T", status["wakes"])
	}
	if len(wakes) != 2 {
		t.Fatalf("wakes = %d, want 2 (only cron:epistemic-compaction rows)", len(wakes))
	}
	if wakes[0]["id"] != timelyID || wakes[0]["stale"] != false || wakes[0]["fired"] != true {
		t.Fatalf("timely wake row = %+v", wakes[0])
	}
	if wakes[1]["id"] != staleID || wakes[1]["stale"] != true || wakes[1]["fired"] != false {
		t.Fatalf("stale wake row = %+v", wakes[1])
	}
	if wakes[0]["overdue_seconds"].(int64) != 600 || wakes[0]["age_seconds"].(int64) != 600 {
		t.Fatalf("timely age fields = %+v", wakes[0])
	}
	if _, exists := wakes[0]["disposition"]; exists {
		t.Fatalf("undisposed wake unexpectedly has disposition: %+v", wakes[0])
	}
	if got := remoteCompactionWakeMetaString(t, dm, timelyID); got != beforeMeta {
		t.Fatalf("status mutated metadata: %q != %q", got, beforeMeta)
	}
	for id, fired := range before {
		var got int
		if err := dm.QueryRowTracked(`SELECT fired FROM scheduled_wakes WHERE id = ?`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != fired {
			t.Fatalf("status mutated fired for %s: %d != %d", id, got, fired)
		}
	}
}

func TestDisposeCompactionWake_StaleRetiresWithoutCompaction(t *testing.T) {
	dm := NewTestDM(t)
	now := time.Unix(1_810_000_000, 0)
	var synthCalls atomic.Int32
	withMockSynth(t, func(context.Context, []string) (string, error) {
		synthCalls.Add(1)
		return remoteCompactionSynthOK()
	})
	staleID := remoteCompactionTestID("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	seedRemoteCompactionWake(t, dm, staleID, now.Add(-25*time.Hour).Unix(), 0, nil, "")
	origDoc := parseWakeMetadataDoc(sql.NullString{String: remoteCompactionWakeMetaString(t, dm, staleID), Valid: true})

	res, err := disposeCompactionWakeAt(dm, staleID, 5, ActiveContext{MPMSessionID: "mpm-test"}, now)
	if err != nil {
		t.Fatalf("stale dispose: %v", err)
	}
	if res["outcome"] != "stale_retired" || res["duplicate"] != false || res["stale"] != true || res["retired_reason"] != "obsolete" {
		t.Fatalf("stale result = %+v", res)
	}
	if _, exists := res["drain"]; exists {
		t.Fatalf("stale result unexpectedly contains drain: %+v", res)
	}
	if synthCalls.Load() != 0 {
		t.Fatalf("stale wake invoked synthesis %d times", synthCalls.Load())
	}

	var fired, firedAt int64
	var firedBy string
	if err := dm.QueryRowTracked(`
		SELECT fired, COALESCE(fired_at, 0), COALESCE(fired_by, '') FROM scheduled_wakes WHERE id = ?
	`, staleID).Scan(&fired, &firedAt, &firedBy); err != nil {
		t.Fatal(err)
	}
	if fired != 1 || firedAt != now.Unix() || firedBy != "wake-resolver" {
		t.Fatalf("stale retirement row: fired=%d fired_at=%d fired_by=%q", fired, firedAt, firedBy)
	}

	metaAfter := remoteCompactionWakeMetaString(t, dm, staleID)
	docAfter := parseWakeMetadataDoc(sql.NullString{String: metaAfter, Valid: true})
	for _, key := range []string{"kind", "source", "task_id", "directive_id"} {
		if wakeMetadataStringValue(docAfter, key) != wakeMetadataStringValue(origDoc, key) {
			t.Fatalf("stale retire lost metadata key %q: %s", key, metaAfter)
		}
	}
	receipt := remoteCompactionStoredReceipt(t, dm, staleID)
	if receipt.Version != remoteCompactionReceiptVersion || receipt.Outcome != "stale_retired" ||
		receipt.RetiredReason != "obsolete" || receipt.Drain != nil {
		t.Fatalf("stale receipt = %+v", receipt)
	}

	// Replay is idempotent and does not rewrite fired_at or compact.
	replay, err := disposeCompactionWakeAt(dm, staleID, 5, ActiveContext{}, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("stale replay: %v", err)
	}
	if replay["outcome"] != "stale_retired" || replay["duplicate"] != true {
		t.Fatalf("stale replay result = %+v", replay)
	}
	if synthCalls.Load() != 0 {
		t.Fatalf("stale replay invoked synthesis %d times", synthCalls.Load())
	}
	var firedAtAfterReplay int64
	if err := dm.QueryRowTracked(`SELECT COALESCE(fired_at, 0) FROM scheduled_wakes WHERE id = ?`, staleID).Scan(&firedAtAfterReplay); err != nil {
		t.Fatal(err)
	}
	if firedAtAfterReplay != now.Unix() {
		t.Fatalf("stale replay rewrote fired_at: %d != %d", firedAtAfterReplay, now.Unix())
	}
	if got := remoteCompactionWakeMetaString(t, dm, staleID); got != metaAfter {
		t.Fatalf("stale replay rewrote metadata: %q != %q", got, metaAfter)
	}

	// A stale wake already marked fired by the opportunistic fold is
	// likewise retired without compaction, preserving the fold fired_at.
	firedStaleID := remoteCompactionTestID("abababababababababababababababab")
	oldFiredAt := now.Add(-24*time.Hour - time.Minute).Unix()
	seedRemoteCompactionWake(t, dm, firedStaleID, oldFiredAt, 1, &oldFiredAt, "")
	firedRes, err := disposeCompactionWakeAt(dm, firedStaleID, 5, ActiveContext{}, now)
	if err != nil {
		t.Fatalf("fired stale dispose: %v", err)
	}
	if firedRes["outcome"] != "stale_retired" || firedRes["duplicate"] != false {
		t.Fatalf("fired stale result = %+v", firedRes)
	}
	if synthCalls.Load() != 0 {
		t.Fatalf("fired stale wake invoked synthesis %d times", synthCalls.Load())
	}
	var firedAtPreserved int64
	var firedByPreserved string
	if err := dm.QueryRowTracked(`
		SELECT COALESCE(fired_at, 0), COALESCE(fired_by, '') FROM scheduled_wakes WHERE id = ?
	`, firedStaleID).Scan(&firedAtPreserved, &firedByPreserved); err != nil {
		t.Fatal(err)
	}
	if firedAtPreserved != oldFiredAt || firedByPreserved != "" {
		t.Fatalf("delivered stale wake rewrote lifecycle: fired_at=%d fired_by=%q", firedAtPreserved, firedByPreserved)
	}

	status, err := CompactionWakeStatus(dm, now, RemoteCompactionStatusWakeLimit)
	if err != nil {
		t.Fatal(err)
	}
	wakes := status["wakes"].([]map[string]interface{})
	var sawStaleStatus bool
	for _, w := range wakes {
		if w["id"] == staleID {
			disp, ok := w["disposition"].(map[string]interface{})
			if !ok || disp["outcome"] != "stale_retired" || disp["compaction_executed"] != false || disp["retired_reason"] != "obsolete" {
				t.Fatalf("status disposition = %+v", w["disposition"])
			}
			sawStaleStatus = true
		}
	}
	if !sawStaleStatus {
		t.Fatalf("status missing stale disposition: %+v", wakes)
	}
}

func TestDisposeCompactionWake_TimelyAboveThresholdPendingProposals(t *testing.T) {
	dm := NewTestDM(t)
	now := time.Unix(1_810_000_000, 0)
	setRemoteCompactionThreshold(t, dm, 1)
	seedRemoteCompactionRaw(t, dm, 3)

	var synthCalls atomic.Int32
	withMockSynth(t, func(context.Context, []string) (string, error) {
		synthCalls.Add(1)
		return remoteCompactionSynthOK()
	})

	wakeID := remoteCompactionTestID("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
	seedRemoteCompactionWake(t, dm, wakeID, now.Add(-5*time.Minute).Unix(), 1, nil, "")
	res, err := disposeCompactionWakeAt(dm, wakeID, 0, ActiveContext{MPMSessionID: "mpm-test", FrameworkName: "mcp"}, now)
	if err != nil {
		t.Fatalf("timely dispose: %v", err)
	}
	if res["outcome"] != "completed" || res["duplicate"] != false || res["stale"] != false {
		t.Fatalf("timely result = %+v", res)
	}
	if res["max_batches"] != 5 {
		t.Fatalf("default max_batches = %v, want 5", res["max_batches"])
	}
	drain, ok := res["drain"].(map[string]interface{})
	if !ok {
		t.Fatalf("drain type = %T", res["drain"])
	}
	if drain["force"] != false || drain["stop_reason"] != "completed" || drain["batches_processed"] != 1 ||
		drain["raw_processed"] != 3 || drain["lessons_created"] != 0 || drain["proposals_created"] != 1 ||
		drain["raw_remaining"] != 0 || drain["actionable_pending"] != 0 || drain["semantic_stages_spent"] != 1 {
		t.Fatalf("drain summary = %+v", drain)
	}
	proposalIDs, _ := drain["proposal_ids"].([]string)
	if len(proposalIDs) != 1 {
		t.Fatalf("proposal_ids = %#v", drain["proposal_ids"])
	}
	if synthCalls.Load() != 1 {
		t.Fatalf("synthesis calls = %d, want 1", synthCalls.Load())
	}

	var proposalCount, lessonCount int
	if err := dm.QueryRowTracked(`SELECT COUNT(*) FROM lesson_proposals WHERE status = 'pending'`).Scan(&proposalCount); err != nil {
		t.Fatal(err)
	}
	if err := dm.QueryRowTracked(`SELECT COUNT(*) FROM lessons_base`).Scan(&lessonCount); err != nil {
		t.Fatal(err)
	}
	if proposalCount != 1 || lessonCount != 0 {
		t.Fatalf("pending proposals=%d trusted lessons=%d, want 1/0", proposalCount, lessonCount)
	}

	receipt := remoteCompactionStoredReceipt(t, dm, wakeID)
	if receipt.Outcome != "completed" || receipt.Drain == nil || receipt.Drain.StopReason != "completed" ||
		receipt.Drain.Force || receipt.Drain.ProposalsCreated != 1 || receipt.Drain.LessonsCreated != 0 {
		t.Fatalf("stored receipt = %+v", receipt)
	}

	replay, err := disposeCompactionWakeAt(dm, wakeID, 3, ActiveContext{}, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("timely replay: %v", err)
	}
	if replay["outcome"] != "completed" || replay["duplicate"] != true {
		t.Fatalf("timely replay = %+v", replay)
	}
	if synthCalls.Load() != 1 {
		t.Fatalf("replay drained again: synthesis calls = %d", synthCalls.Load())
	}
	if err := dm.QueryRowTracked(`SELECT COUNT(*) FROM lesson_proposals`).Scan(&proposalCount); err != nil {
		t.Fatal(err)
	}
	if proposalCount != 1 {
		t.Fatalf("replay created extra proposals: %d", proposalCount)
	}
}

func TestDisposeCompactionWake_BoundedPartialMaxBatches(t *testing.T) {
	dm := NewTestDM(t)
	now := time.Unix(1_810_000_000, 0)
	setRemoteCompactionThreshold(t, dm, 1)
	seedRemoteCompactionRaw(t, dm, 60)

	var synthCalls atomic.Int32
	withMockSynth(t, func(_ context.Context, raw []string) (string, error) {
		synthCalls.Add(1)
		return remoteCompactionSynthOK()
	})

	wakeID := remoteCompactionTestID("cccccccccccccccccccccccccccccccc")
	seedRemoteCompactionWake(t, dm, wakeID, now.Add(-time.Minute).Unix(), 1, nil, "")
	res, err := disposeCompactionWakeAt(dm, wakeID, 1, ActiveContext{}, now)
	if err != nil {
		t.Fatalf("partial dispose: %v", err)
	}
	if res["outcome"] != "stopped" || res["duplicate"] != false {
		t.Fatalf("partial result = %+v", res)
	}
	drain := res["drain"].(map[string]interface{})
	if drain["stop_reason"] != "max_batches_reached" || drain["batches_processed"] != 1 ||
		drain["raw_processed"] != 50 || drain["proposals_created"] != 1 ||
		drain["raw_remaining"] != 10 || drain["actionable_pending"] != 10 ||
		drain["semantic_stages_spent"] != 1 {
		t.Fatalf("partial drain = %+v", drain)
	}
	if synthCalls.Load() != 1 {
		t.Fatalf("synthesis calls = %d, want 1 (one bounded stage)", synthCalls.Load())
	}

	replay, err := disposeCompactionWakeAt(dm, wakeID, 1, ActiveContext{}, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("partial replay: %v", err)
	}
	if replay["outcome"] != "stopped" || replay["duplicate"] != true {
		t.Fatalf("partial replay = %+v", replay)
	}
	replayDrain := replay["drain"].(map[string]interface{})
	if replayDrain["stop_reason"] != "max_batches_reached" || replayDrain["raw_remaining"] != 10 {
		t.Fatalf("replay drain changed: %+v", replayDrain)
	}
	if synthCalls.Load() != 1 {
		t.Fatalf("partial replay drained again: synthesis calls = %d", synthCalls.Load())
	}
}

func TestDisposeCompactionWake_BelowThresholdDoesNotCompact(t *testing.T) {
	dm := NewTestDM(t)
	now := time.Unix(1_810_000_000, 0)
	setRemoteCompactionThreshold(t, dm, 10)
	seedRemoteCompactionRaw(t, dm, 3)

	var synthCalls atomic.Int32
	withMockSynth(t, func(context.Context, []string) (string, error) {
		synthCalls.Add(1)
		return remoteCompactionSynthOK()
	})

	wakeID := remoteCompactionTestID("dddddddddddddddddddddddddddddddd")
	seedRemoteCompactionWake(t, dm, wakeID, now.Add(-time.Minute).Unix(), 1, nil, "")
	res, err := disposeCompactionWakeAt(dm, wakeID, 5, ActiveContext{}, now)
	if err != nil {
		t.Fatalf("below-threshold dispose: %v", err)
	}
	if res["outcome"] != "stopped" {
		t.Fatalf("below-threshold result = %+v", res)
	}
	drain := res["drain"].(map[string]interface{})
	if drain["stop_reason"] != "threshold_reached" || drain["skipped_reason"] != "below_threshold" ||
		drain["batches_processed"] != 0 || drain["proposals_created"] != 0 ||
		drain["raw_remaining"] != 3 || drain["actionable_pending"] != 3 ||
		drain["semantic_stages_spent"] != 0 {
		t.Fatalf("below-threshold drain = %+v", drain)
	}
	if synthCalls.Load() != 0 {
		t.Fatalf("pressure gate bypassed: synthesis calls = %d", synthCalls.Load())
	}
}

func TestDisposeCompactionWake_FailureTruthfulAndReplaySafe(t *testing.T) {
	dm := NewTestDM(t)
	now := time.Unix(1_810_000_000, 0)
	setRemoteCompactionThreshold(t, dm, 1)
	seedRemoteCompactionRaw(t, dm, 3)

	var synthCalls atomic.Int32
	withMockSynth(t, func(context.Context, []string) (string, error) {
		synthCalls.Add(1)
		return "", fmt.Errorf("model provider unavailable (test)")
	})

	wakeID := remoteCompactionTestID("eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee")
	seedRemoteCompactionWake(t, dm, wakeID, now.Add(-time.Minute).Unix(), 1, nil, "")
	res, err := disposeCompactionWakeAt(dm, wakeID, 5, ActiveContext{}, now)
	if err != nil {
		t.Fatalf("failure dispose: %v", err)
	}
	if res["success"] != true || res["outcome"] != "failed" || res["duplicate"] != false {
		t.Fatalf("failure result = %+v", res)
	}
	drain := res["drain"].(map[string]interface{})
	if drain["stop_reason"] != "failure" || drain["batches_processed"] != 0 ||
		!strings.Contains(fmt.Sprint(drain["failure_reason"]), "model provider unavailable") {
		t.Fatalf("failure drain = %+v", drain)
	}
	if synthCalls.Load() != 1 {
		t.Fatalf("failure synthesis calls = %d", synthCalls.Load())
	}
	var proposalCount int
	if err := dm.QueryRowTracked(`SELECT COUNT(*) FROM lesson_proposals`).Scan(&proposalCount); err != nil {
		t.Fatal(err)
	}
	if proposalCount != 0 {
		t.Fatalf("failed drain persisted %d proposals", proposalCount)
	}

	replay, err := disposeCompactionWakeAt(dm, wakeID, 5, ActiveContext{}, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("failure replay: %v", err)
	}
	if replay["outcome"] != "failed" || replay["duplicate"] != true {
		t.Fatalf("failure replay = %+v", replay)
	}
	if synthCalls.Load() != 1 {
		t.Fatalf("failure replay retried synthesis: calls = %d", synthCalls.Load())
	}
}

func TestDisposeCompactionWake_ConcurrentClaimBlocksReplay(t *testing.T) {
	dm := NewTestDM(t)
	now := time.Unix(1_810_000_000, 0)
	setRemoteCompactionThreshold(t, dm, 1)
	seedRemoteCompactionRaw(t, dm, 3)

	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	withMockSynth(t, func(context.Context, []string) (string, error) {
		if calls.Add(1) == 1 {
			once.Do(func() { close(started) })
		}
		<-release
		return remoteCompactionSynthOK()
	})

	wakeID := remoteCompactionTestID("ffffffffffffffffffffffffffffffff")
	seedRemoteCompactionWake(t, dm, wakeID, now.Add(-time.Minute).Unix(), 1, nil, "")
	type outcome struct {
		res map[string]interface{}
		err error
	}
	firstCh := make(chan outcome, 1)
	go func() {
		res, err := disposeCompactionWakeAt(dm, wakeID, 5, ActiveContext{}, now)
		firstCh <- outcome{res: res, err: err}
	}()
	<-started

	second, err := disposeCompactionWakeAt(dm, wakeID, 5, ActiveContext{}, now)
	if err != nil {
		t.Fatalf("concurrent second call: %v", err)
	}
	if second["outcome"] != "in_progress" || second["duplicate"] != true {
		t.Fatalf("concurrent second result = %+v", second)
	}
	if calls.Load() != 1 {
		t.Fatalf("in_progress replay started a second drain: calls=%d", calls.Load())
	}
	close(release)

	first := <-firstCh
	if first.err != nil {
		t.Fatalf("first dispose: %v", first.err)
	}
	if first.res["outcome"] != "completed" || first.res["duplicate"] != false {
		t.Fatalf("first result = %+v", first.res)
	}
	third, err := disposeCompactionWakeAt(dm, wakeID, 5, ActiveContext{}, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("final replay: %v", err)
	}
	if third["outcome"] != "completed" || third["duplicate"] != true {
		t.Fatalf("final replay = %+v", third)
	}
	if calls.Load() != 1 {
		t.Fatalf("replay drained again: calls=%d", calls.Load())
	}
}

func TestDisposeCompactionWake_Refusals(t *testing.T) {
	dm := NewTestDM(t)
	now := time.Unix(1_810_000_000, 0)

	// Not found.
	missing := remoteCompactionTestID("99999999999999999999999999999991")
	if _, err := disposeCompactionWakeAt(dm, missing, 5, ActiveContext{}, now); err == nil {
		t.Fatal("missing wake accepted")
	} else {
		var cr *CompactionWakeRefusal
		if !errors.As(err, &cr) || cr.Code != "wake_not_found" {
			t.Fatalf("missing wake error = %v", err)
		}
	}

	// Not the compaction wake.
	other := remoteCompactionTestID("99999999999999999999999999999992")
	if _, err := dm.SQLDB().Exec(`
		INSERT INTO scheduled_wakes (id, target_time, reason, fired, created_by, metadata)
		VALUES (?, ?, 'cron:other-task', 0, 'mpm-scheduler', '{"kind":"cron","task_id":"other-task"}')
	`, other, now.Add(-time.Minute).Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := disposeCompactionWakeAt(dm, other, 5, ActiveContext{}, now); err == nil {
		t.Fatal("unrelated wake accepted")
	} else {
		var cr *CompactionWakeRefusal
		if !errors.As(err, &cr) || cr.Code != "not_compaction_wake" {
			t.Fatalf("unrelated wake error = %v", err)
		}
	}
	var otherMeta string
	if err := dm.QueryRowTracked(`SELECT metadata FROM scheduled_wakes WHERE id = ?`, other).Scan(&otherMeta); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(otherMeta, RemoteCompactionDispositionMetadataKey) {
		t.Fatalf("refusal mutated unrelated wake metadata: %s", otherMeta)
	}

	// Future wake is not due.
	future := remoteCompactionTestID("99999999999999999999999999999993")
	seedRemoteCompactionWake(t, dm, future, now.Add(time.Hour).Unix(), 0, nil, "")
	if _, err := disposeCompactionWakeAt(dm, future, 5, ActiveContext{}, now); err == nil {
		t.Fatal("future wake accepted")
	} else {
		var cr *CompactionWakeRefusal
		if !errors.As(err, &cr) || cr.Code != "not_due" {
			t.Fatalf("future wake error = %v", err)
		}
	}

	// Corrupt metadata is refused and left verbatim.
	corrupt := remoteCompactionTestID("99999999999999999999999999999994")
	corruptMeta := `{"kind":"cron"`
	seedRemoteCompactionWake(t, dm, corrupt, now.Add(-time.Minute).Unix(), 0, nil, corruptMeta)
	if _, err := disposeCompactionWakeAt(dm, corrupt, 5, ActiveContext{}, now); err == nil {
		t.Fatal("corrupt metadata accepted")
	} else {
		var cr *CompactionWakeRefusal
		if !errors.As(err, &cr) || cr.Code != "corrupt_metadata" {
			t.Fatalf("corrupt metadata error = %v", err)
		}
	}
	var gotCorrupt string
	if err := dm.QueryRowTracked(`SELECT metadata FROM scheduled_wakes WHERE id = ?`, corrupt).Scan(&gotCorrupt); err != nil {
		t.Fatal(err)
	}
	if gotCorrupt != corruptMeta {
		t.Fatalf("corrupt metadata overwritten: %q != %q", gotCorrupt, corruptMeta)
	}

	// Invalid stage budget is refused before any claim.
	if _, err := disposeCompactionWakeAt(dm, missing, RemoteCompactionMaxBatches+1, ActiveContext{}, now); err == nil {
		t.Fatal("oversized max_batches accepted")
	} else {
		var cr *CompactionWakeRefusal
		if !errors.As(err, &cr) || cr.Code != "invalid_max_batches" {
			t.Fatalf("max_batches error = %v", err)
		}
	}
}

func TestCompactionWake_NormalFoldDeliveryUnchangedAndRepeatedDelivery(t *testing.T) {
	dm := NewTestDM(t)
	now := time.Unix(1_810_000_000, 0)
	setRemoteCompactionThreshold(t, dm, 10) // below threshold: no synthesis is needed

	wakeID := remoteCompactionTestID("12121212121212121212121212121212")
	otherID := remoteCompactionTestID("34343434343434343434343434343434")
	seedRemoteCompactionWake(t, dm, wakeID, now.Add(-100*time.Second).Unix(), 0, nil, "")
	if _, err := dm.SQLDB().Exec(`
		INSERT INTO scheduled_wakes (id, target_time, reason, fired, created_by, metadata)
		VALUES (?, ?, 'cron:other-task', 0, 'mpm-scheduler', '{"kind":"cron","task_id":"other-task"}')
	`, otherID, now.Add(-100*time.Second).Unix()); err != nil {
		t.Fatal(err)
	}

	delivered, err := dm.CheckPendingWakes(now, nil)
	if err != nil {
		t.Fatalf("fold delivery: %v", err)
	}
	if len(delivered) != 2 {
		t.Fatalf("normal fold delivered %d wakes, want 2", len(delivered))
	}
	status, err := CompactionWakeStatus(dm, now, RemoteCompactionStatusWakeLimit)
	if err != nil {
		t.Fatal(err)
	}
	wakes := status["wakes"].([]map[string]interface{})
	if len(wakes) != 1 || wakes[0]["id"] != wakeID || wakes[0]["fired"] != true {
		t.Fatalf("status after fold = %+v", wakes)
	}

	res, err := disposeCompactionWakeAt(dm, wakeID, 5, ActiveContext{}, now)
	if err != nil {
		t.Fatalf("dispose delivered wake: %v", err)
	}
	if res["outcome"] != "completed" {
		t.Fatalf("disposed delivered wake = %+v", res)
	}
	drain := res["drain"].(map[string]interface{})
	if drain["stop_reason"] != "no_work" || drain["batches_processed"] != 0 {
		t.Fatalf("no-work drain = %+v", drain)
	}

	// A delivered wake is never folded again; disposition response is replayable.
	redelivered, err := dm.CheckPendingWakes(now.Add(time.Minute), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(redelivered) != 0 {
		t.Fatalf("delivered wake redelivered: %+v", redelivered)
	}
	replay, err := disposeCompactionWakeAt(dm, wakeID, 5, ActiveContext{}, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if replay["duplicate"] != true || replay["outcome"] != "completed" {
		t.Fatalf("disposition replay = %+v", replay)
	}
}
