package pigeonhole

// ack_batch_test.go — issue #306 operator cleanup slice: bounded explicit
// batch acknowledgement with non-mutating preview, exact (project, address)
// scope, atomic refusal of unsafe selections, idempotence, and thread
// integrity.

import (
	"database/sql"
	"encoding/json"
	"reflect"
	"testing"
)

func ackRowFingerprint(t *testing.T, db *sql.DB, id string) string {
	t.Helper()
	for _, row := range rowSnapshot(t, db) {
		var fields []interface{}
		if err := json.Unmarshal([]byte(row), &fields); err == nil &&
			len(fields) > 0 && fields[0] == id {
			return row
		}
	}
	t.Fatalf("row %s not found", id)
	return ""
}

func TestAckBatchPreviewApplyIdempotenceAndScope(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	testProject(t, dm, projOther)
	db := dm.SQLDB()

	// Mixed states in the selected mailbox, plus decoys in another project
	// with the same address and an overlapping address in the same project.
	insertStateRow(t, db, msgID(1), projHist, "omega", "alpha", "unread unacked", "body", nil, 100, nil, nil)
	insertStateRow(t, db, msgID(2), projHist, "omega", "alpha", "read unacked", "body", nil, 200, i64p(201), nil)
	insertStateRow(t, db, msgID(3), projHist, "omega", "alpha", "read acked", "body", nil, 300, i64p(301), i64p(302))
	insertStateRow(t, db, msgID(4), projOther, "omega", "alpha", "other project", "body", nil, 400, i64p(401), nil)
	insertStateRow(t, db, msgID(5), projHist, "omega", "alpha-2", "overlap address", "body", nil, 500, i64p(501), nil)
	insertStateRow(t, db, msgID(6), projHist, "omega", "alpha", "unselected read", "body", nil, 600, i64p(601), nil)

	before := rowSnapshot(t, db)
	decoyBefore := map[string]string{
		msgID(4): ackRowFingerprint(t, db, msgID(4)),
		msgID(5): ackRowFingerprint(t, db, msgID(5)),
		msgID(6): ackRowFingerprint(t, db, msgID(6)),
	}
	preview, err := s.AckBatch(AckBatchParams{
		ProjectID:  projHist,
		Address:    "alpha",
		MessageIDs: []string{msgID(1), msgID(2), msgID(3), msgID(1)},
		DryRun:     true,
	})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if !preview.Success || !preview.DryRun || preview.ProjectID != projHist ||
		preview.Address != "alpha" || !preview.ProjectLive {
		t.Fatalf("preview envelope = %+v", preview)
	}
	if preview.Selected != 3 || preview.DuplicatesRemoved != 1 ||
		preview.WouldAcknowledge != 2 || preview.NewlyAcknowledged != 0 ||
		preview.AlreadyAcknowledged != 1 {
		t.Fatalf("preview counters = %+v", preview)
	}
	wantStatuses := []string{AckItemWouldAcknowledge, AckItemWouldAcknowledge, AckItemAlreadyAcknowledged}
	if len(preview.Items) != 3 {
		t.Fatalf("preview items = %+v", preview.Items)
	}
	for i, want := range wantStatuses {
		if preview.Items[i].Status != want {
			t.Errorf("preview item %d status = %q, want %q", i, preview.Items[i].Status, want)
		}
	}
	if preview.Items[0].ReadAt != nil || preview.Items[1].ReadAt == nil ||
		*preview.Items[1].ReadAt != 201 || preview.Items[2].AcknowledgedAt == nil ||
		*preview.Items[2].AcknowledgedAt != 302 {
		t.Fatalf("preview item attribution = %+v", preview.Items)
	}
	wantBefore := MailboxCounts{
		Total: 4, NewMail: 1, Outstanding: 3, Unread: 1,
		UnreadUnacknowledged: 1, ReadUnacknowledged: 2,
		UnreadAcknowledged: 0, ReadAcknowledged: 1,
	}
	wantAfter := MailboxCounts{
		Total: 4, NewMail: 0, Outstanding: 1, Unread: 1,
		UnreadUnacknowledged: 0, ReadUnacknowledged: 1,
		UnreadAcknowledged: 1, ReadAcknowledged: 2,
	}
	if preview.CountsBefore != wantBefore || preview.CountsAfter != wantAfter {
		t.Fatalf("preview counts before=%+v after=%+v, want %+v -> %+v",
			preview.CountsBefore, preview.CountsAfter, wantBefore, wantAfter)
	}
	if !reflect.DeepEqual(before, rowSnapshot(t, db)) {
		t.Fatal("dry-run preview mutated the database")
	}

	// Applying the same selection is atomic and matches the projection.
	applied, err := s.AckBatch(AckBatchParams{
		ProjectID:  projHist,
		Address:    "alpha",
		MessageIDs: []string{msgID(1), msgID(2), msgID(3), msgID(1)},
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if applied.DryRun || applied.Selected != 3 || applied.DuplicatesRemoved != 1 ||
		applied.WouldAcknowledge != 2 || applied.NewlyAcknowledged != 2 ||
		applied.AlreadyAcknowledged != 1 {
		t.Fatalf("applied counters = %+v", applied)
	}
	if applied.CountsBefore != wantBefore || applied.CountsAfter != wantAfter {
		t.Fatalf("applied counts before=%+v after=%+v", applied.CountsBefore, applied.CountsAfter)
	}
	if applied.Items[0].Status != AckItemAcknowledged ||
		applied.Items[1].Status != AckItemAcknowledged ||
		applied.Items[2].Status != AckItemAlreadyAcknowledged {
		t.Fatalf("applied statuses = %+v", applied.Items)
	}
	if applied.Items[0].AcknowledgedAt == nil || applied.Items[0].AcknowledgedBy == nil ||
		*applied.Items[0].AcknowledgedBy != "alpha" {
		t.Fatalf("applied attribution = %+v", applied.Items[0])
	}
	if applied.Items[2].AcknowledgedAt == nil || *applied.Items[2].AcknowledgedAt != 302 {
		t.Fatalf("already-acknowledged timestamp changed: %+v", applied.Items[2])
	}

	// Only the selected mailbox rows changed; decoys and unselected mail did
	// not, and no row was deleted.
	after := rowSnapshot(t, db)
	if len(after) != len(before) {
		t.Fatalf("row count changed: %d -> %d", len(before), len(after))
	}
	for _, id := range []string{msgID(4), msgID(5), msgID(6)} {
		if decoyBefore[id] != ackRowFingerprint(t, db, id) {
			t.Errorf("unrelated row %s changed", id)
		}
	}
	unselected, err := s.Check(CheckParams{ProjectID: projHist, Address: "alpha"})
	if err != nil || unselected.Count != 1 || unselected.Messages[0].ID != msgID(6) {
		t.Fatalf("unselected outstanding mail = %+v, %v", unselected, err)
	}
	history, err := s.History(HistoryParams{ProjectID: projHist, Address: "alpha"})
	if err != nil || history.Count != 3 {
		t.Fatalf("history after batch ack = %+v, %v", history, err)
	}
	otherCheck, err := s.Check(CheckParams{ProjectID: projOther, Address: "alpha"})
	if err != nil || otherCheck.Count != 1 || otherCheck.Messages[0].ID != msgID(4) {
		t.Fatalf("other project mailbox changed: %+v, %v", otherCheck, err)
	}

	// Re-applying is idempotent and preserves the first acknowledgement time.
	repeat, err := s.AckBatch(AckBatchParams{
		ProjectID:  projHist,
		Address:    "alpha",
		MessageIDs: []string{msgID(1), msgID(2), msgID(3)},
	})
	if err != nil {
		t.Fatalf("repeat apply: %v", err)
	}
	if repeat.NewlyAcknowledged != 0 || repeat.AlreadyAcknowledged != 3 ||
		repeat.WouldAcknowledge != 0 {
		t.Fatalf("repeat counters = %+v", repeat)
	}
	for i, item := range repeat.Items {
		if item.Status != AckItemAlreadyAcknowledged {
			t.Errorf("repeat item %d status = %q", i, item.Status)
		}
		if item.AcknowledgedAt == nil || *item.AcknowledgedAt != *applied.Items[i].AcknowledgedAt {
			t.Errorf("repeat item %d timestamp changed: %v vs %v",
				i, item.AcknowledgedAt, applied.Items[i].AcknowledgedAt)
		}
	}
	if !reflect.DeepEqual(after, rowSnapshot(t, db)) {
		t.Fatal("idempotent repeat mutated the database")
	}
}

func TestAckBatchRefusesUnsafeSelectionsAtomically(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	testProject(t, dm, projOther)
	db := dm.SQLDB()

	insertStateRow(t, db, msgID(1), projHist, "omega", "alpha", "valid unread", "body", nil, 100, nil, nil)
	insertStateRow(t, db, msgID(2), projHist, "omega", "alpha", "valid read", "body", nil, 200, i64p(201), nil)
	insertStateRow(t, db, msgID(3), projOther, "omega", "alpha", "other project", "body", nil, 300, nil, nil)
	insertStateRow(t, db, msgID(4), projHist, "omega", "alpha-2", "other address", "body", nil, 400, nil, nil)
	before := rowSnapshot(t, db)

	notFoundCases := []struct {
		name string
		p    AckBatchParams
	}{
		{"wrong project", AckBatchParams{ProjectID: projHist, Address: "alpha", MessageIDs: []string{msgID(1), msgID(3)}}},
		{"wrong address", AckBatchParams{ProjectID: projHist, Address: "alpha", MessageIDs: []string{msgID(1), msgID(4)}}},
		{"wrong recipient", AckBatchParams{ProjectID: projHist, Address: "omega", MessageIDs: []string{msgID(1)}}},
		{"nonexistent", AckBatchParams{ProjectID: projHist, Address: "alpha", MessageIDs: []string{msgID(1), msgID(999)}}},
		{"unknown project", AckBatchParams{ProjectID: "cpj-0000000000000000", Address: "alpha", MessageIDs: []string{msgID(1)}}},
	}
	for _, tc := range notFoundCases {
		if _, err := s.AckBatch(tc.p); !IsCode(err, CodeNotFound) {
			t.Errorf("%s: err = %v, want %s", tc.name, err, CodeNotFound)
		}
		if !reflect.DeepEqual(before, rowSnapshot(t, db)) {
			t.Fatalf("%s mutated the database", tc.name)
		}
	}

	invalidCases := []struct {
		name string
		p    AckBatchParams
	}{
		{"empty ids", AckBatchParams{ProjectID: projHist, Address: "alpha"}},
		{"malformed id", AckBatchParams{ProjectID: projHist, Address: "alpha", MessageIDs: []string{msgID(1), "not-a-msg"}}},
		{"malformed project", AckBatchParams{ProjectID: "not-a-project", Address: "alpha", MessageIDs: []string{msgID(1)}}},
		{"empty project", AckBatchParams{ProjectID: "", Address: "alpha", MessageIDs: []string{msgID(1)}}},
		{"empty address", AckBatchParams{ProjectID: projHist, Address: "", MessageIDs: []string{msgID(1)}}},
		{"too many ids", AckBatchParams{ProjectID: projHist, Address: "alpha", MessageIDs: manyValidIDs(MaxBatchAckIDs + 1)}},
	}
	for _, tc := range invalidCases {
		if _, err := s.AckBatch(tc.p); !IsCode(err, CodeInvalid) {
			t.Errorf("%s: err = %v, want %s", tc.name, err, CodeInvalid)
		}
		if !reflect.DeepEqual(before, rowSnapshot(t, db)) {
			t.Fatalf("%s mutated the database", tc.name)
		}
	}

	// Dry-run refuses the same unsafe selection without mutating.
	if _, err := s.AckBatch(AckBatchParams{
		ProjectID: projHist, Address: "alpha",
		MessageIDs: []string{msgID(1), msgID(3)}, DryRun: true,
	}); !IsCode(err, CodeNotFound) {
		t.Fatalf("unsafe preview err = %v, want %s", err, CodeNotFound)
	}
	if !reflect.DeepEqual(before, rowSnapshot(t, db)) {
		t.Fatal("unsafe preview mutated the database")
	}

	// After all refusals the valid mail is still outstanding.
	page, err := s.Check(CheckParams{ProjectID: projHist, Address: "alpha"})
	if err != nil || page.Count != 2 {
		t.Fatalf("valid mail changed after refusals: %+v, %v", page, err)
	}
}

func manyValidIDs(n int) []string {
	out := make([]string, 0, n)
	for i := 1; i <= n; i++ {
		out = append(out, msgID(i+10000))
	}
	return out
}

func TestAckBatchWithdrawnProjectRemainsAckable(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	db := dm.SQLDB()
	insertStateRow(t, db, msgID(1), projHist, "omega", "alpha", "subj", "body", nil, 100, i64p(101), nil)
	if _, err := db.Exec(`UPDATE projects SET deleted_at = ?, deleted_by = 'test' WHERE id = ?`, 999, projHist); err != nil {
		t.Fatal(err)
	}
	preview, err := s.AckBatch(AckBatchParams{
		ProjectID: projHist, Address: "alpha", MessageIDs: []string{msgID(1)}, DryRun: true,
	})
	if err != nil || preview.ProjectLive || preview.WouldAcknowledge != 1 {
		t.Fatalf("withdrawn preview = %+v, %v", preview, err)
	}
	applied, err := s.AckBatch(AckBatchParams{
		ProjectID: projHist, Address: "alpha", MessageIDs: []string{msgID(1)},
	})
	if err != nil || applied.ProjectLive || applied.NewlyAcknowledged != 1 {
		t.Fatalf("withdrawn apply = %+v, %v", applied, err)
	}
}

func TestAckBatchPreservesActiveThread(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)

	root, err := s.Send(SendParams{
		ProjectID: projHist, Sender: "alpha", Recipient: "omega",
		Subject: "root", Body: "request", IdempotencyKey: "thread-root",
	})
	if err != nil {
		t.Fatal(err)
	}
	reply, err := s.Reply(ReplyParams{
		MessageID: root.MessageID, Sender: "omega", Body: "answer", IdempotencyKey: "thread-reply",
	})
	if err != nil {
		t.Fatal(err)
	}
	// A second, unrelated outstanding message in omega's mailbox must stay
	// untouched.
	keep, err := s.Send(SendParams{
		ProjectID: projHist, Sender: "alpha", Recipient: "omega",
		Subject: "keep", Body: "unselected", IdempotencyKey: "thread-keep",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read(root.MessageID, "omega"); err != nil {
		t.Fatal(err)
	}

	applied, err := s.AckBatch(AckBatchParams{
		ProjectID: projHist, Address: "omega", MessageIDs: []string{root.MessageID},
	})
	if err != nil || applied.NewlyAcknowledged != 1 {
		t.Fatalf("thread batch ack = %+v, %v", applied, err)
	}
	// The parent was acknowledged, never deleted; the reply edge is intact.
	parent, err := s.Peek(PeekParams{ProjectID: projHist, Address: "omega", MessageID: root.MessageID})
	if err != nil || parent.Message.AcknowledgedAt == nil || parent.Message.ReplyTo != nil {
		t.Fatalf("parent after batch ack = %+v, %v", parent, err)
	}
	child, err := s.Peek(PeekParams{ProjectID: projHist, Address: "omega", MessageID: reply.MessageID})
	if err != nil || child.Message.ReplyTo == nil || *child.Message.ReplyTo != root.MessageID ||
		child.Message.AcknowledgedAt != nil {
		t.Fatalf("reply after parent batch ack = %+v, %v", child, err)
	}
	conv, err := s.Conversation(ConversationParams{MessageID: root.MessageID, Address: "omega"})
	if err != nil || conv.RootID != root.MessageID || conv.Count != 2 {
		t.Fatalf("conversation after batch ack = %+v, %v", conv, err)
	}
	outstanding, err := s.Check(CheckParams{ProjectID: projHist, Address: "omega"})
	if err != nil || outstanding.Count != 1 || outstanding.Messages[0].ID != keep.MessageID {
		t.Fatalf("unselected outstanding mail after batch ack = %+v, %v", outstanding, err)
	}
}
