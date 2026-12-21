package internal

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func workingContextSeedProject(t *testing.T, dm CoreDB, project string) {
	t.Helper()
	if _, err := dm.SQLDB().Exec(`INSERT OR IGNORE INTO projects (id, created_by) VALUES (?, 'operator')`, project); err != nil {
		t.Fatalf("seed project %s: %v", project, err)
	}
}

func workingContextCount(t *testing.T, dm CoreDB, table string) int {
	t.Helper()
	var n int
	if err := dm.QueryRowTracked(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func workingContextBaseContent(objective string) WorkingContextContent {
	return WorkingContextContent{
		Objective:           objective,
		VerifiedBaseline:    []string{"canonical main verified"},
		ActiveCommissions:   []WorkingContextCommission{{Status: "pending_send", IdempotencyKey: "commission-1", Target: "alpha", Subject: "GO", Body: "implement issue"}},
		NextActions:         []string{"send commission"},
		AuthorityReferences: []string{"mpm://decision/0123456789abcdef"},
		Blockers:            []string{"none"},
		EvidenceReferences:  []string{"https://github.com/flowbyte-com/mpm/issues/336"},
		Hypotheses:          []string{"receiver is idle"},
	}
}

func TestWorkingContextReadEmptyIsNonMutating(t *testing.T) {
	dm, err := NewDatabaseManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dm.Close()

	// Missing fixed project is a typed refusal, not a lazy project creation.
	if _, err := ReadOmegaWorkingContext(dm, time.Unix(1_800_000_000, 0)); err == nil {
		t.Fatal("read succeeded without the fixed project")
	} else {
		var we *WorkingContextError
		if !errors.As(err, &we) || we.Code != "project_not_found" {
			t.Fatalf("read missing project error = %v", err)
		}
	}
	if got := workingContextCount(t, dm, "projects"); got != 0 {
		t.Fatalf("read created %d project row(s)", got)
	}

	workingContextSeedProject(t, dm, OmegaWorkingContextProjectID)
	res, err := ReadOmegaWorkingContext(dm, time.Unix(1_800_000_000, 0))
	if err != nil {
		t.Fatalf("empty read: %v", err)
	}
	if res.Exists || res.HasCheckpoint || res.Checkpoint != nil || res.Revision != 0 {
		t.Fatalf("empty read = %+v", res)
	}
	if workingContextCount(t, dm, "continuity_threads") != 0 || workingContextCount(t, dm, "continuity_checkpoints") != 0 {
		t.Fatal("empty read mutated continuity tables")
	}
}

func TestWorkingContextReplaceAtomicRetryConflictAndCurrentOnly(t *testing.T) {
	dm, err := NewDatabaseManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dm.Close()
	workingContextSeedProject(t, dm, OmegaWorkingContextProjectID)

	now := time.Unix(1_800_000_000, 0)
	content1 := workingContextBaseContent("first objective")
	first, err := ReplaceOmegaWorkingContext(dm, WorkingContextReplaceParams{
		ProjectID: OmegaWorkingContextProjectID, AgentID: OmegaWorkingContextAgentID,
		ExpectedRevision: 0, IdempotencyKey: "wc-key-1", Content: content1,
		Writer: WorkingContextWriter{MPMSessionID: "mpm-test", FrameworkName: "opencode", ActorKind: "agent", ModelName: "test-model"},
		Now:    now,
	})
	if err != nil {
		t.Fatalf("first replace: %v", err)
	}
	if first.Duplicate || first.Revision != 1 || first.CurrentRevision != 1 || !strings.HasPrefix(first.CheckpointID, "ck-") || len(first.CheckpointID) != 19 {
		t.Fatalf("first replace receipt = %+v", first)
	}
	if first.CheckpointID != workingContextCheckpointID(first.ThreadID, "wc-key-1") {
		t.Fatalf("checkpoint id is not deterministic: %q", first.CheckpointID)
	}
	if got := workingContextCount(t, dm, "continuity_threads"); got != 1 {
		t.Fatalf("threads = %d, want 1", got)
	}
	if got := workingContextCount(t, dm, "continuity_checkpoints"); got != 1 {
		t.Fatalf("checkpoints = %d, want 1", got)
	}

	read, err := ReadOmegaWorkingContext(dm, now.Add(5*time.Second))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !read.Exists || !read.HasCheckpoint || read.Revision != 1 || read.CurrentCheckpointID != first.CheckpointID {
		t.Fatalf("read after first = %+v", read)
	}
	if read.Checkpoint == nil || read.Checkpoint.Objective != "first objective" || read.Checkpoint.AgeSeconds != 5 {
		t.Fatalf("checkpoint after first = %+v", read.Checkpoint)
	}
	if read.Checkpoint.Writer.MPMSessionID != "mpm-test" || read.Checkpoint.Writer.FrameworkName != "opencode" ||
		read.Checkpoint.Writer.ActorKind != "agent" || read.Checkpoint.Writer.ModelName != "test-model" {
		t.Fatalf("writer metadata = %+v", read.Checkpoint.Writer)
	}
	if len(read.Checkpoint.ActiveCommissions) != 1 || read.Checkpoint.ActiveCommissions[0].IdempotencyKey != "commission-1" {
		t.Fatalf("commission round trip = %+v", read.Checkpoint.ActiveCommissions)
	}
	if len(read.Checkpoint.AuthorityReferences) != 1 || len(read.Checkpoint.EvidenceReferences) != 1 {
		t.Fatalf("reference round trip = %+v", read.Checkpoint)
	}

	// Read is non-consuming/non-mutating.
	beforeUpdated := workingContextThreadUpdatedAt(t, dm)
	for i := 0; i < 2; i++ {
		if _, err := ReadOmegaWorkingContext(dm, now.Add(10*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	if workingContextCount(t, dm, "continuity_checkpoints") != 1 || workingContextThreadUpdatedAt(t, dm) != beforeUpdated {
		t.Fatal("read mutated continuity state")
	}

	// Second replacement supersedes the first; old checkpoint remains history.
	content2 := workingContextBaseContent("second objective")
	content2.ActiveCommissions = []WorkingContextCommission{{Status: "sent", MessageID: "msg-0123456789abcdef", IdempotencyKey: "commission-1", Target: "alpha"}}
	second, err := ReplaceOmegaWorkingContext(dm, WorkingContextReplaceParams{
		ProjectID: OmegaWorkingContextProjectID, AgentID: OmegaWorkingContextAgentID,
		ExpectedRevision: 1, IdempotencyKey: "wc-key-2", Content: content2, Now: now.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("second replace: %v", err)
	}
	if second.Duplicate || second.Revision != 2 || second.CurrentRevision != 2 || second.CheckpointID == first.CheckpointID {
		t.Fatalf("second receipt = %+v", second)
	}
	if got := workingContextCount(t, dm, "continuity_checkpoints"); got != 2 {
		t.Fatalf("checkpoints = %d, want 2 (append-only history)", got)
	}
	read2, err := ReadOmegaWorkingContext(dm, now.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if read2.Revision != 2 || read2.Checkpoint == nil || read2.Checkpoint.ID != second.CheckpointID ||
		read2.Checkpoint.Objective != "second objective" || read2.Checkpoint.Supersedes != first.CheckpointID {
		t.Fatalf("current-only read = %+v", read2)
	}
	if strings.Contains(read2.Checkpoint.Objective, "first") {
		t.Fatal("read returned superseded content as current")
	}
	var oldObjective string
	if err := dm.QueryRowTracked(`SELECT headline FROM continuity_checkpoints WHERE id = ?`, first.CheckpointID).Scan(&oldObjective); err != nil {
		t.Fatal(err)
	}
	if oldObjective != "first objective" {
		t.Fatalf("superseded checkpoint mutated: %q", oldObjective)
	}

	// Identical retry returns the original receipt/checkpoint without writing.
	retry, err := ReplaceOmegaWorkingContext(dm, WorkingContextReplaceParams{
		ProjectID: OmegaWorkingContextProjectID, AgentID: OmegaWorkingContextAgentID,
		ExpectedRevision: 1, IdempotencyKey: "wc-key-2", Content: content2, Now: now.Add(3 * time.Minute),
	})
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if !retry.Duplicate || retry.CheckpointID != second.CheckpointID || retry.Revision != 2 ||
		retry.CurrentRevision != 2 || retry.CurrentCheckpointID != second.CheckpointID || retry.CreatedAt != second.CreatedAt {
		t.Fatalf("retry receipt = %+v", retry)
	}
	if got := workingContextCount(t, dm, "continuity_checkpoints"); got != 2 {
		t.Fatalf("retry wrote a new checkpoint: %d", got)
	}

	// Conflicting reuse of the same key/content is refused.
	conflictContent := content2
	conflictContent.Objective = "conflicting objective"
	_, err = ReplaceOmegaWorkingContext(dm, WorkingContextReplaceParams{
		ProjectID: OmegaWorkingContextProjectID, AgentID: OmegaWorkingContextAgentID,
		ExpectedRevision: 1, IdempotencyKey: "wc-key-2", Content: conflictContent, Now: now.Add(4 * time.Minute),
	})
	var we *WorkingContextError
	if !errors.As(err, &we) || we.Code != "idempotency_conflict" || we.CurrentRevision != 2 ||
		we.CurrentCheckpointID != second.CheckpointID || !we.HasCurrent || we.CurrentAgeSeconds != 180 {
		t.Fatalf("idempotency conflict error = %#v", err)
	}

	// Stale expected revision is refused with current metadata.
	third := workingContextBaseContent("third objective")
	_, err = ReplaceOmegaWorkingContext(dm, WorkingContextReplaceParams{
		ProjectID: OmegaWorkingContextProjectID, AgentID: OmegaWorkingContextAgentID,
		ExpectedRevision: 1, IdempotencyKey: "wc-key-3", Content: third, Now: now.Add(5 * time.Minute),
	})
	we = nil
	if !errors.As(err, &we) || we.Code != "revision_conflict" || we.CurrentRevision != 2 ||
		we.CurrentCheckpointID != second.CheckpointID || we.CurrentAgeSeconds != 240 {
		t.Fatalf("revision conflict error = %#v", err)
	}
	if got := workingContextCount(t, dm, "continuity_checkpoints"); got != 2 {
		t.Fatalf("conflicts wrote checkpoints: %d", got)
	}

	// Wrong fixed identity and oversize content are refused before writing.
	_, err = ReplaceOmegaWorkingContext(dm, WorkingContextReplaceParams{
		ProjectID: "cpj-0000000000000000", AgentID: OmegaWorkingContextAgentID,
		ExpectedRevision: 2, IdempotencyKey: "wc-key-other", Content: third,
	})
	if !errors.As(err, &we) || we.Code != "invalid_input" {
		t.Fatalf("wrong project error = %#v", err)
	}
	oversize := workingContextBaseContent("oversize")
	oversize.VerifiedBaseline = make([]string, 12)
	for i := range oversize.VerifiedBaseline {
		oversize.VerifiedBaseline[i] = strings.Repeat("x", 400)
	}
	_, err = ReplaceOmegaWorkingContext(dm, WorkingContextReplaceParams{
		ProjectID: OmegaWorkingContextProjectID, AgentID: OmegaWorkingContextAgentID,
		ExpectedRevision: 2, IdempotencyKey: "wc-key-oversize", Content: oversize,
	})
	we = nil
	if !errors.As(err, &we) || we.Code != "oversize" {
		t.Fatalf("oversize error = %#v", err)
	}
	if got := workingContextCount(t, dm, "continuity_checkpoints"); got != 2 {
		t.Fatalf("invalid/oversize wrote checkpoints: %d", got)
	}
}

func workingContextThreadUpdatedAt(t *testing.T, dm CoreDB) int64 {
	t.Helper()
	var updated int64
	if err := dm.QueryRowTracked(`SELECT updated_at FROM continuity_threads WHERE project_id = ? AND focus = ?`, OmegaWorkingContextProjectID, OmegaWorkingContextFocus).Scan(&updated); err != nil {
		t.Fatal(err)
	}
	return updated
}

func TestWorkingContextConcurrentWritersSingleWinner(t *testing.T) {
	ws := t.TempDir()
	dm1, err := NewDatabaseManager(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer dm1.Close()
	workingContextSeedProject(t, dm1, OmegaWorkingContextProjectID)
	dm2, err := NewDatabaseManager(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer dm2.Close()

	const writers = 6
	start := make(chan struct{})
	type outcome struct {
		res *WorkingContextReplaceResult
		err error
	}
	results := make(chan outcome, writers)
	var wg sync.WaitGroup
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			dm := dm1
			if i%2 == 1 {
				dm = dm2
			}
			content := workingContextBaseContent("concurrent writer " + string(rune('A'+i)))
			content.ActiveCommissions = nil
			res, err := ReplaceOmegaWorkingContext(dm, WorkingContextReplaceParams{
				ProjectID: OmegaWorkingContextProjectID, AgentID: OmegaWorkingContextAgentID,
				ExpectedRevision: 0, IdempotencyKey: "concurrent-" + string(rune('a'+i)),
				Content: content,
				Now:     time.Unix(1_800_000_000+int64(i), 0),
			})
			results <- outcome{res: res, err: err}
		}(i)
	}
	close(start)
	wg.Wait()
	close(results)

	successes := 0
	conflicts := 0
	for out := range results {
		if out.err == nil {
			successes++
			if out.res.Duplicate || out.res.Revision != 1 {
				t.Errorf("winner receipt = %+v", out.res)
			}
			continue
		}
		var we *WorkingContextError
		if !errors.As(out.err, &we) || we.Code != "revision_conflict" {
			t.Errorf("concurrent writer error = %#v", out.err)
			continue
		}
		conflicts++
		if we.CurrentRevision != 1 || we.CurrentCheckpointID == "" {
			t.Errorf("conflict metadata = %+v", we)
		}
	}
	if successes != 1 || conflicts != writers-1 {
		t.Fatalf("successes=%d conflicts=%d, want 1/%d", successes, conflicts, writers-1)
	}
	if got := workingContextCount(t, dm1, "continuity_checkpoints"); got != 1 {
		t.Fatalf("checkpoints = %d, want 1", got)
	}
}

func TestWorkingContextInjectedFailureRollsBackCheckpointAndThread(t *testing.T) {
	dm, err := NewDatabaseManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dm.Close()
	workingContextSeedProject(t, dm, OmegaWorkingContextProjectID)

	if _, err := dm.SQLDB().Exec(`
		CREATE TRIGGER fail_working_context_update
		BEFORE UPDATE ON continuity_threads
		BEGIN
			SELECT RAISE(ABORT, 'injected thread update failure');
		END`); err != nil {
		t.Fatalf("install failure trigger: %v", err)
	}
	content := workingContextBaseContent("interrupted")
	_, err = ReplaceOmegaWorkingContext(dm, WorkingContextReplaceParams{
		ProjectID: OmegaWorkingContextProjectID, AgentID: OmegaWorkingContextAgentID,
		ExpectedRevision: 0, IdempotencyKey: "interrupted-key", Content: content,
		Now: time.Unix(1_800_000_000, 0),
	})
	if err == nil {
		t.Fatal("injected failure did not abort replace")
	}
	if workingContextCount(t, dm, "continuity_threads") != 0 || workingContextCount(t, dm, "continuity_checkpoints") != 0 {
		t.Fatalf("interrupted transaction left partial state: threads=%d checkpoints=%d",
			workingContextCount(t, dm, "continuity_threads"), workingContextCount(t, dm, "continuity_checkpoints"))
	}
	if _, err := dm.SQLDB().Exec(`DROP TRIGGER fail_working_context_update`); err != nil {
		t.Fatal(err)
	}
	res, err := ReplaceOmegaWorkingContext(dm, WorkingContextReplaceParams{
		ProjectID: OmegaWorkingContextProjectID, AgentID: OmegaWorkingContextAgentID,
		ExpectedRevision: 0, IdempotencyKey: "interrupted-key", Content: content,
		Now: time.Unix(1_800_000_060, 0),
	})
	if err != nil {
		t.Fatalf("retry after removing failure: %v", err)
	}
	if res.Duplicate || res.Revision != 1 {
		t.Fatalf("retry receipt = %+v", res)
	}
	if workingContextCount(t, dm, "continuity_threads") != 1 || workingContextCount(t, dm, "continuity_checkpoints") != 1 {
		t.Fatal("retry did not leave exactly one thread/checkpoint")
	}
}

func TestWorkingContextPendingEnvelopeValidation(t *testing.T) {
	valid := map[string]WorkingContextCommission{
		"pending_send": {
			Status: "pending_send", IdempotencyKey: "k", Target: "alpha",
			Subject: "GO", Body: "implement", Reference: "mpm://memory/0123456789abcdef",
		},
		"pending_reply": {
			Status: "pending_reply", IdempotencyKey: "k", ReplyTo: "msg-0123456789abcdef",
			Body: "reply body", Reference: "mpm://work/0123456789abcdef",
		},
		"pending_activation": {
			Status: "pending_activation", IdempotencyKey: "k", Target: "charlie",
			MessageID: "msg-0123456789abcdef", Reason: "review",
			Model: "test/model", Variant: "max",
		},
		"non-pending context reference": {
			Status: "sent", MessageID: "msg-0123456789abcdef",
			Reference: "mpm://decision/0123456789abcdef",
		},
	}
	for name, commission := range valid {
		content := workingContextBaseContent("valid " + name)
		content.ActiveCommissions = []WorkingContextCommission{commission}
		if err := ValidateWorkingContextContent(&content); err != nil {
			t.Errorf("valid %s envelope refused: %v", name, err)
		}
	}

	invalid := []struct {
		name       string
		commission WorkingContextCommission
	}{
		{"pending_send missing target", WorkingContextCommission{Status: "pending_send", IdempotencyKey: "k", Subject: "s", Body: "b"}},
		{"pending_send missing subject", WorkingContextCommission{Status: "pending_send", IdempotencyKey: "k", Target: "alpha", Body: "b"}},
		{"pending_send missing content", WorkingContextCommission{Status: "pending_send", IdempotencyKey: "k", Target: "alpha", Subject: "s"}},
		{"pending_send only key", WorkingContextCommission{Status: "pending_send", IdempotencyKey: "only-key"}},
		{"pending_send contradictory reply_to", WorkingContextCommission{Status: "pending_send", IdempotencyKey: "k", Target: "alpha", Subject: "s", Body: "b", ReplyTo: "msg-0123456789abcdef"}},
		{"pending_send contradictory message_id", WorkingContextCommission{Status: "pending_send", IdempotencyKey: "k", Target: "alpha", Subject: "s", Body: "b", MessageID: "msg-0123456789abcdef"}},
		{"pending_send contradictory receipt", WorkingContextCommission{Status: "pending_send", IdempotencyKey: "k", Target: "alpha", Subject: "s", Body: "b", Receipt: "req-0123456789abcdef"}},
		{"pending_send contradictory reason", WorkingContextCommission{Status: "pending_send", IdempotencyKey: "k", Target: "alpha", Subject: "s", Body: "b", Reason: "r"}},
		{"pending_send contradictory model pair", WorkingContextCommission{Status: "pending_send", IdempotencyKey: "k", Target: "alpha", Subject: "s", Body: "b", Model: "test/model", Variant: "max"}},
		{"pending_reply missing reply_to", WorkingContextCommission{Status: "pending_reply", IdempotencyKey: "k", Body: "b"}},
		{"pending_reply missing content", WorkingContextCommission{Status: "pending_reply", IdempotencyKey: "k", ReplyTo: "msg-0123456789abcdef"}},
		{"pending_reply only key", WorkingContextCommission{Status: "pending_reply", IdempotencyKey: "only-key"}},
		{"pending_reply contradictory target", WorkingContextCommission{Status: "pending_reply", IdempotencyKey: "k", ReplyTo: "msg-0123456789abcdef", Body: "b", Target: "alpha"}},
		{"pending_reply contradictory message_id", WorkingContextCommission{Status: "pending_reply", IdempotencyKey: "k", ReplyTo: "msg-0123456789abcdef", MessageID: "msg-0123456789abcdef", Body: "b"}},
		{"pending_reply contradictory reason", WorkingContextCommission{Status: "pending_reply", IdempotencyKey: "k", ReplyTo: "msg-0123456789abcdef", Body: "b", Reason: "r"}},
		{"pending_activation missing target", WorkingContextCommission{Status: "pending_activation", IdempotencyKey: "k", MessageID: "msg-0123456789abcdef", Reason: "r"}},
		{"pending_activation missing message_id", WorkingContextCommission{Status: "pending_activation", IdempotencyKey: "k", Target: "charlie", Reason: "r"}},
		{"pending_activation missing reason", WorkingContextCommission{Status: "pending_activation", IdempotencyKey: "k", Target: "charlie", MessageID: "msg-0123456789abcdef"}},
		{"pending_activation only key", WorkingContextCommission{Status: "pending_activation", IdempotencyKey: "only-key"}},
		{"pending_activation contradictory reply_to", WorkingContextCommission{Status: "pending_activation", IdempotencyKey: "k", Target: "charlie", MessageID: "msg-0123456789abcdef", Reason: "r", ReplyTo: "msg-0123456789abcdef"}},
		{"pending_activation contradictory subject", WorkingContextCommission{Status: "pending_activation", IdempotencyKey: "k", Target: "charlie", MessageID: "msg-0123456789abcdef", Reason: "r", Subject: "s"}},
		{"pending_activation contradictory reference", WorkingContextCommission{Status: "pending_activation", IdempotencyKey: "k", Target: "charlie", MessageID: "msg-0123456789abcdef", Reason: "r", Reference: "https://example.com/ref"}},
		{"pending_activation model without variant", WorkingContextCommission{Status: "pending_activation", IdempotencyKey: "k", Target: "charlie", MessageID: "msg-0123456789abcdef", Reason: "r", Model: "test/model"}},
		{"pending_activation variant without model", WorkingContextCommission{Status: "pending_activation", IdempotencyKey: "k", Target: "charlie", MessageID: "msg-0123456789abcdef", Reason: "r", Variant: "max"}},
		{"pending_send reference decision context-only", WorkingContextCommission{Status: "pending_send", IdempotencyKey: "k", Target: "alpha", Subject: "s", Reference: "mpm://decision/abc123"}},
		{"pending_send reference evidence context-only", WorkingContextCommission{Status: "pending_send", IdempotencyKey: "k", Target: "alpha", Subject: "s", Reference: "mpm://evidence/abc123"}},
		{"pending_reply reference decision context-only", WorkingContextCommission{Status: "pending_reply", IdempotencyKey: "k", ReplyTo: "msg-0123456789abcdef", Reference: "mpm://decision/abc123"}},
		{"pending_reply reference evidence context-only", WorkingContextCommission{Status: "pending_reply", IdempotencyKey: "k", ReplyTo: "msg-0123456789abcdef", Reference: "mpm://evidence/abc123"}},
		{"pending_activation target bad grammar", WorkingContextCommission{Status: "pending_activation", IdempotencyKey: "k", Target: "bad target", MessageID: "msg-0123456789abcdef", Reason: "r"}},
		{"pending_activation target reserved omega", WorkingContextCommission{Status: "pending_activation", IdempotencyKey: "k", Target: "omega", MessageID: "msg-0123456789abcdef", Reason: "r"}},
		{"pending_activation target reserved Omega", WorkingContextCommission{Status: "pending_activation", IdempotencyKey: "k", Target: "Omega", MessageID: "msg-0123456789abcdef", Reason: "r"}},
		{"pending_activation target reserved OMEGA", WorkingContextCommission{Status: "pending_activation", IdempotencyKey: "k", Target: "OMEGA", MessageID: "msg-0123456789abcdef", Reason: "r"}},
		{"pending_activation target leading space", WorkingContextCommission{Status: "pending_activation", IdempotencyKey: "k", Target: " charlie", MessageID: "msg-0123456789abcdef", Reason: "r"}},
		{"pending_activation target trailing space", WorkingContextCommission{Status: "pending_activation", IdempotencyKey: "k", Target: "charlie ", MessageID: "msg-0123456789abcdef", Reason: "r"}},
		{"pending_activation target punctuation prefix", WorkingContextCommission{Status: "pending_activation", IdempotencyKey: "k", Target: "-charlie", MessageID: "msg-0123456789abcdef", Reason: "r"}},
		{"pending_activation target oversize", WorkingContextCommission{Status: "pending_activation", IdempotencyKey: "k", Target: strings.Repeat("t", 65), MessageID: "msg-0123456789abcdef", Reason: "r"}},
		{"invalid UTF-8 reference", WorkingContextCommission{Status: "pending_send", IdempotencyKey: "k", Target: "alpha", Subject: "s", Reference: "https://example.com/\xff"}},
		{"invalid UTF-8 body", WorkingContextCommission{Status: "pending_send", IdempotencyKey: "k", Target: "alpha", Subject: "s", Body: "bad\xffbody"}},
		{"whitespace body without reference", WorkingContextCommission{Status: "pending_send", IdempotencyKey: "k", Target: "alpha", Subject: "s", Body: "   "}},
	}
	for _, tc := range invalid {
		content := workingContextBaseContent(tc.name)
		content.ActiveCommissions = []WorkingContextCommission{tc.commission}
		err := ValidateWorkingContextContent(&content)
		if err == nil {
			t.Errorf("%s: malformed pending envelope accepted", tc.name)
			continue
		}
		var we *WorkingContextError
		if !errors.As(err, &we) || we.Code != "invalid_input" {
			t.Errorf("%s: error = %#v, want invalid_input", tc.name, err)
		}
	}
}

func TestWorkingContextContextOnlyReferencesKeepDecisionEvidence(t *testing.T) {
	content := workingContextBaseContent("context-only references")
	content.AuthorityReferences = []string{"mpm://decision/0123456789abcdef", "mpm://evidence/0123456789abcdef"}
	content.EvidenceReferences = []string{"mpm://evidence/0123456789abcdef", "mpm://decision/0123456789abcdef"}
	content.ActiveCommissions = []WorkingContextCommission{{
		Status: "sent", MessageID: "msg-0123456789abcdef",
		Reference: "mpm://evidence/0123456789abcdef",
	}}
	if err := ValidateWorkingContextContent(&content); err != nil {
		t.Fatalf("context-only decision/evidence references refused: %v", err)
	}
}
