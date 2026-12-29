package pigeonhole

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	internal "github.com/flowbyte-com/mpm-core"
	_ "github.com/mattn/go-sqlite3"
)

func testStore(t *testing.T) (*Store, *internal.DatabaseManager) {
	t.Helper()
	dm := internal.NewTestLocalOnlyDM(t)
	return NewStore(dm), dm
}

func testProject(t *testing.T, dm *internal.DatabaseManager, id string) string {
	t.Helper()
	if _, err := dm.SQLDB().Exec(`INSERT INTO projects (id) VALUES (?)`, id); err != nil {
		t.Fatalf("create project: %v", err)
	}
	return id
}

func withdraw(t *testing.T, dm *internal.DatabaseManager, id string) {
	t.Helper()
	if _, err := dm.SQLDB().Exec(
		`UPDATE projects SET deleted_at = ?, deleted_by = 'operator' WHERE id = ?`,
		time.Now().Unix(), id); err != nil {
		t.Fatalf("withdraw project: %v", err)
	}
}

const (
	projA = "cpj-aaaaaaaaaaaaaaaa"
	projB = "cpj-bbbbbbbbbbbbbbbb"
)

func send(t *testing.T, s *Store, project, sender, recipient, subject, body, key string) *SendResult {
	t.Helper()
	res, err := s.Send(SendParams{
		ProjectID: project, Sender: sender, Recipient: recipient,
		Subject: subject, Body: body, IdempotencyKey: key,
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	return res
}

func TestSendCheckReadAckLifecycle(t *testing.T) {
	s, dm := testStore(t)
	testProject(t, dm, projA)

	receipt := send(t, s, projA, "alpha", "delta", "Review request", "please review", "req-1")
	if receipt.Duplicate || !ValidMessageID(receipt.MessageID) {
		t.Fatalf("receipt = %+v", receipt)
	}

	page, err := s.Check(CheckParams{ProjectID: projA, Address: "delta"})
	if err != nil || page.Count != 1 || page.Messages[0].ID != receipt.MessageID {
		t.Fatalf("check: %+v, %v", page, err)
	}
	if page.Messages[0].Subject != "Review request" {
		t.Errorf("envelope subject = %q", page.Messages[0].Subject)
	}

	read, err := s.Read(receipt.MessageID, "delta")
	if err != nil || !read.FirstRead || read.Message.Body != "please review" {
		t.Fatalf("read: %+v, %v", read, err)
	}
	// Reading does not acknowledge: check still lists it.
	page, _ = s.Check(CheckParams{ProjectID: projA, Address: "delta"})
	if page.Count != 1 {
		t.Fatalf("read removed the message from check: %+v", page)
	}
	// A second read returns the same first-read timestamp.
	again, err := s.Read(receipt.MessageID, "delta")
	if err != nil || again.FirstRead || *again.Message.ReadAt != *read.Message.ReadAt {
		t.Fatalf("repeat read: %+v, %v", again, err)
	}
	// Ack then check hides it, but it stays readable by id.
	ack, err := s.Ack(receipt.MessageID, "delta")
	if err != nil || ack.AlreadyAcknowledged {
		t.Fatalf("ack: %+v, %v", ack, err)
	}
	page, _ = s.Check(CheckParams{ProjectID: projA, Address: "delta"})
	if page.Count != 0 {
		t.Fatalf("acked message still listed: %+v", page)
	}
	kept, err := s.Read(receipt.MessageID, "delta")
	if err != nil || kept.Message.AcknowledgedAt == nil {
		t.Fatalf("acked message is not readable: %+v, %v", kept, err)
	}
	repeat, err := s.Ack(receipt.MessageID, "delta")
	if err != nil || !repeat.AlreadyAcknowledged || repeat.AcknowledgedAt != ack.AcknowledgedAt {
		t.Fatalf("repeat ack: %+v, %v", repeat, err)
	}

	status, err := s.Address(projA, "delta")
	if err != nil || !status.ProjectLive || status.Outstanding != 0 {
		t.Fatalf("address: %+v, %v", status, err)
	}
}

func TestAckWithoutReadAndReadAfterAck(t *testing.T) {
	s, dm := testStore(t)
	testProject(t, dm, projA)
	r := send(t, s, projA, "alpha", "delta", "Status", "body", "k1")

	ack, err := s.Ack(r.MessageID, "delta")
	if err != nil || ack.AlreadyAcknowledged {
		t.Fatalf("ack: %+v, %v", ack, err)
	}
	read, err := s.Read(r.MessageID, "delta")
	if err != nil {
		t.Fatal(err)
	}
	if read.Message.ReadAt == nil {
		t.Error("read after ack did not set read_at")
	}
	if read.Message.AcknowledgedAt == nil || *read.Message.AcknowledgedAt != ack.AcknowledgedAt {
		t.Error("read after ack changed the acknowledgement")
	}
}

func TestIdempotencyAndConflicts(t *testing.T) {
	s, dm := testStore(t)
	testProject(t, dm, projA)
	testProject(t, dm, projB)

	first := send(t, s, projA, "alpha", "delta", "Subject", "body", "key")
	dup := send(t, s, projA, "alpha", "delta", "Subject", "body", "key")
	if dup.MessageID != first.MessageID || !dup.Duplicate {
		t.Fatalf("identical retry = %+v, want duplicate of %s", dup, first.MessageID)
	}
	var rows int
	dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM pigeonhole_messages`).Scan(&rows)
	if rows != 1 {
		t.Fatalf("rows = %d, want 1", rows)
	}

	_, err := s.Send(SendParams{ProjectID: projA, Sender: "alpha", Recipient: "delta",
		Subject: "Subject", Body: "different", IdempotencyKey: "key"})
	if !IsCode(err, CodeConflict) {
		t.Fatalf("conflicting retry = %v, want conflict", err)
	}
	// Same key, different sender/project: distinct messages.
	other := send(t, s, projA, "bravo", "delta", "Subject", "body", "key")
	if other.MessageID == first.MessageID || other.Duplicate {
		t.Fatalf("different sender shared a receipt: %+v", other)
	}
	otherProject := send(t, s, projB, "alpha", "delta", "Subject", "body", "key")
	if otherProject.MessageID == first.MessageID {
		t.Fatal("different projects shared a receipt")
	}
}

func TestReplyCorrelationAndDirection(t *testing.T) {
	s, dm := testStore(t)
	testProject(t, dm, projA)
	orig := send(t, s, projA, "alpha", "delta", "Review request", "please review", "req-1")

	reply, err := s.Reply(ReplyParams{MessageID: orig.MessageID, Sender: "delta",
		Body: "on it", IdempotencyKey: "reply-1"})
	if err != nil {
		t.Fatalf("reply: %v", err)
	}
	if reply.ReplyTo == nil || *reply.ReplyTo != orig.MessageID || reply.Recipient != "alpha" {
		t.Fatalf("reply = %+v", reply)
	}
	msg, _ := s.Read(reply.MessageID, "alpha")
	if msg.Message.Subject != "Re: Review request" {
		t.Errorf("default subject = %q", msg.Message.Subject)
	}
	// The original was neither read nor acked by the reply. Inspect the
	// stored row directly so this assertion does not itself mark a read.
	var readAt, ackAt sql.NullInt64
	if err := dm.SQLDB().QueryRow(`SELECT read_at, acknowledged_at
		FROM pigeonhole_messages WHERE id = ?`, orig.MessageID).Scan(&readAt, &ackAt); err != nil {
		t.Fatalf("inspect original: %v", err)
	}
	if readAt.Valid || ackAt.Valid {
		t.Errorf("reply mutated the original: read=%v ack=%v", readAt.Valid, ackAt.Valid)
	}
	// Third address / wrong target refused.
	if _, err := s.Reply(ReplyParams{MessageID: orig.MessageID, Sender: "bravo", Body: "x", IdempotencyKey: "reply-2"}); !IsCode(err, CodeNotFound) {
		t.Fatalf("third address reply = %v, want not_found", err)
	}
	// Reply to the reply correlates to the reply.
	back, err := s.Reply(ReplyParams{MessageID: reply.MessageID, Sender: "alpha", Body: "reviewed", IdempotencyKey: "reply-3"})
	if err != nil || back.ReplyTo == nil || *back.ReplyTo != reply.MessageID {
		t.Fatalf("reply to reply: %+v, %v", back, err)
	}
	// Identical reply retry returns the same receipt; conflicting retry refused.
	dup, err := s.Reply(ReplyParams{MessageID: orig.MessageID, Sender: "delta", Body: "on it", IdempotencyKey: "reply-1"})
	if err != nil || !dup.Duplicate || dup.MessageID != reply.MessageID {
		t.Fatalf("reply retry: %+v, %v", dup, err)
	}
	if _, err := s.Reply(ReplyParams{MessageID: orig.MessageID, Sender: "delta", Body: "changed", IdempotencyKey: "reply-1"}); !IsCode(err, CodeConflict) {
		t.Fatalf("conflicting reply retry = %v", err)
	}
}

func TestWithdrawalSemantics(t *testing.T) {
	s, dm := testStore(t)
	testProject(t, dm, projA)
	orig := send(t, s, projA, "alpha", "delta", "Subject", "body", "k1")
	withdraw(t, dm, projA)

	// New mail refused.
	if _, err := s.Send(SendParams{ProjectID: projA, Sender: "alpha", Recipient: "delta",
		Subject: "New", Body: "body", IdempotencyKey: "k2"}); !IsCode(err, CodeWithdrawn) {
		t.Fatalf("new send to withdrawn project = %v", err)
	}
	if _, err := s.Reply(ReplyParams{MessageID: orig.MessageID, Sender: "delta",
		Body: "reply", IdempotencyKey: "k3"}); !IsCode(err, CodeWithdrawn) {
		t.Fatalf("reply to withdrawn project = %v", err)
	}
	// Identical retry returns the durable receipt even after withdrawal.
	dup, err := s.Send(SendParams{ProjectID: projA, Sender: "alpha", Recipient: "delta",
		Subject: "Subject", Body: "body", IdempotencyKey: "k1"})
	if err != nil || !dup.Duplicate || dup.MessageID != orig.MessageID {
		t.Fatalf("retry after withdrawal = %+v, %v", dup, err)
	}
	// A conflicting retry still conflicts.
	if _, err := s.Send(SendParams{ProjectID: projA, Sender: "alpha", Recipient: "delta",
		Subject: "Subject", Body: "other", IdempotencyKey: "k1"}); !IsCode(err, CodeConflict) {
		t.Fatalf("conflicting retry after withdrawal = %v", err)
	}
	// Existing mail remains readable and ackable.
	if _, err := s.Read(orig.MessageID, "delta"); err != nil {
		t.Fatalf("read after withdrawal: %v", err)
	}
	if _, err := s.Ack(orig.MessageID, "delta"); err != nil {
		t.Fatalf("ack after withdrawal: %v", err)
	}
	// Address reports the withdrawn state, not an error.
	status, err := s.Address(projA, "delta")
	if err != nil || status.ProjectLive {
		t.Fatalf("address after withdrawal: %+v, %v", status, err)
	}
}

func TestConcurrentSameKeySendsConverge(t *testing.T) {
	s, dm := testStore(t)
	testProject(t, dm, projA)
	const n = 8
	var wg sync.WaitGroup
	results := make([]*SendResult, n)
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = s.Send(SendParams{
				ProjectID: projA, Sender: "alpha", Recipient: "delta",
				Subject: "Concurrent", Body: "body", IdempotencyKey: "same-key",
			})
		}(i)
	}
	wg.Wait()
	var id string
	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Fatalf("send %d: %v", i, errs[i])
		}
		if id == "" {
			id = results[i].MessageID
		} else if results[i].MessageID != id {
			t.Fatalf("converged on two ids: %s and %s", id, results[i].MessageID)
		}
	}
	var rows int
	dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM pigeonhole_messages`).Scan(&rows)
	if rows != 1 {
		t.Fatalf("rows = %d, want exactly 1", rows)
	}
}

func TestConcurrentReadAndAckConverge(t *testing.T) {
	s, dm := testStore(t)
	testProject(t, dm, projA)
	r := send(t, s, projA, "alpha", "delta", "Subject", "body", "k")

	var wg sync.WaitGroup
	readTimes := make([]int64, 4)
	ackTimes := make([]int64, 4)
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			res, err := s.Read(r.MessageID, "delta")
			if err != nil {
				t.Errorf("concurrent read: %v", err)
				return
			}
			readTimes[i] = *res.Message.ReadAt
		}(i)
		go func(i int) {
			defer wg.Done()
			res, err := s.Ack(r.MessageID, "delta")
			if err != nil {
				t.Errorf("concurrent ack: %v", err)
				return
			}
			ackTimes[i] = res.AcknowledgedAt
		}(i)
	}
	wg.Wait()
	for i := 1; i < 4; i++ {
		if readTimes[i] != readTimes[0] {
			t.Fatalf("read timestamps diverged: %v", readTimes)
		}
		if ackTimes[i] != ackTimes[0] {
			t.Fatalf("ack timestamps diverged: %v", ackTimes)
		}
	}
}

// TestWithdrawalCannotRaceACommittedSend proves the liveness predicate is
// part of the INSERT, not an application-level check. A withdrawal holds
// the write lock; the send waits, then sees the withdrawn project and
// inserts nothing.
func TestWithdrawalCannotRaceACommittedSend(t *testing.T) {
	s, dm := testStore(t)
	testProject(t, dm, projA)

	// A separate connection owns the withdrawal transaction.
	raw, err := sql.Open("sqlite3", dm.DBPath()+"?_busy_timeout=5000")
	if err != nil {
		t.Fatalf("open raw connection: %v", err)
	}
	defer raw.Close()
	tx, err := raw.Begin()
	if err != nil {
		t.Fatalf("begin withdrawal: %v", err)
	}
	if _, err := tx.Exec(`UPDATE projects SET deleted_at = ? WHERE id = ?`, time.Now().Unix(), projA); err != nil {
		tx.Rollback()
		t.Fatalf("withdraw: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		_, serr := s.Send(SendParams{ProjectID: projA, Sender: "alpha", Recipient: "delta",
			Subject: "Racing", Body: "body", IdempotencyKey: "race-key"})
		done <- serr
	}()
	// Give the send a moment to reach the write lock, then commit.
	time.Sleep(100 * time.Millisecond)
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit withdrawal: %v", err)
	}
	select {
	case serr := <-done:
		if !IsCode(serr, CodeWithdrawn) {
			t.Fatalf("racing send = %v, want withdrawn", serr)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("racing send did not return")
	}
	var rows int
	dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM pigeonhole_messages`).Scan(&rows)
	if rows != 0 {
		t.Fatalf("a message was committed after withdrawal: rows=%d", rows)
	}
}

func TestCheckPaginationIsBoundedAndStable(t *testing.T) {
	s, dm := testStore(t)
	testProject(t, dm, projA)
	var ids []string
	for i := 0; i < 25; i++ {
		r := send(t, s, projA, "alpha", "delta", fmt.Sprintf("Subject %02d", i), "body", fmt.Sprintf("k%02d", i))
		ids = append(ids, r.MessageID)
	}
	var seen []string
	cursor := ""
	pages := 0
	for {
		page, err := s.Check(CheckParams{ProjectID: projA, Address: "delta", Limit: 10, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Messages) > 10 {
			t.Fatalf("page exceeds limit: %d", len(page.Messages))
		}
		for _, m := range page.Messages {
			seen = append(seen, m.ID)
		}
		pages++
		if !page.Truncated {
			if page.NextCursor != "" {
				t.Errorf("empty page carries a cursor")
			}
			break
		}
		if page.NextCursor == "" {
			t.Fatal("truncated page carries no cursor")
		}
		cursor = page.NextCursor
	}
	if pages != 3 || len(seen) != 25 {
		t.Fatalf("pages=%d seen=%d", pages, len(seen))
	}
	seenSet := map[string]bool{}
	for _, id := range seen {
		if seenSet[id] {
			t.Fatalf("duplicate %s in paginated discovery", id)
		}
		seenSet[id] = true
	}
	for _, id := range ids {
		if !seenSet[id] {
			t.Fatalf("message %s missing from pagination", id)
		}
	}
	// Clamping and invalid input.
	page, err := s.Check(CheckParams{ProjectID: projA, Address: "delta", Limit: 1000})
	if err != nil || len(page.Messages) > MaxCheckLimit {
		t.Fatalf("limit clamp: %d, %v", len(page.Messages), err)
	}
	if _, err := s.Check(CheckParams{ProjectID: projA, Address: "delta", Limit: -1}); !IsCode(err, CodeInvalid) {
		t.Fatalf("negative limit = %v", err)
	}
	if _, err := s.Check(CheckParams{ProjectID: projA, Address: "delta", Cursor: "not-a-cursor"}); !IsCode(err, CodeInvalid) {
		t.Fatalf("invalid cursor = %v", err)
	}
}

func TestMalformedInputLeavesNoState(t *testing.T) {
	s, dm := testStore(t)
	testProject(t, dm, projA)
	cases := []SendParams{
		{ProjectID: "bad", Sender: "alpha", Recipient: "delta", Subject: "s", Body: "b", IdempotencyKey: "k"},
		{ProjectID: projA, Sender: "", Recipient: "delta", Subject: "s", Body: "b", IdempotencyKey: "k"},
		{ProjectID: projA, Sender: "alpha", Recipient: "", Subject: "s", Body: "b", IdempotencyKey: "k"},
		{ProjectID: projA, Sender: "alpha", Recipient: "delta", Subject: "   ", Body: "b", IdempotencyKey: "k"},
		{ProjectID: projA, Sender: "alpha", Recipient: "delta", Subject: "s", Body: "", IdempotencyKey: "k"},
		{ProjectID: projA, Sender: "alpha", Recipient: "delta", Subject: "s", Body: "b", IdempotencyKey: "   "},
		{ProjectID: projA, Sender: "alpha", Recipient: "delta", Subject: strings.Repeat("s", MaxSubjectBytes+1), Body: "b", IdempotencyKey: "k"},
		{ProjectID: projA, Sender: "alpha", Recipient: "delta", Subject: "s", Body: strings.Repeat("b", MaxBodyBytes+1), IdempotencyKey: "k"},
		{ProjectID: projA, Sender: "alpha", Recipient: "delta", Subject: "s", Body: "", Reference: strPtr(""), IdempotencyKey: "k"},
		{ProjectID: projA, Sender: "alpha", Recipient: "delta", Subject: "s", Body: "b", IdempotencyKey: strings.Repeat("k", MaxKeyBytes+1)},
	}
	for i, c := range cases {
		if _, err := s.Send(c); !IsCode(err, CodeInvalid) {
			t.Errorf("case %d: %v, want invalid", i, err)
		}
	}
	var rows int
	dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM pigeonhole_messages`).Scan(&rows)
	if rows != 0 {
		t.Fatalf("malformed input left %d rows", rows)
	}
}

func TestReadAndAckRefuseNonRecipients(t *testing.T) {
	s, dm := testStore(t)
	testProject(t, dm, projA)
	r := send(t, s, projA, "alpha", "delta", "Subject", "body", "k")
	for _, addr := range []string{"alpha", "bravo", "delta "} {
		if _, err := s.Read(r.MessageID, addr); !IsCode(err, CodeNotFound) {
			t.Errorf("read as %q = %v, want not_found", addr, err)
		}
		if _, err := s.Ack(r.MessageID, addr); !IsCode(err, CodeNotFound) {
			t.Errorf("ack as %q = %v, want not_found", addr, err)
		}
	}
	if _, err := s.Read("msg-0000000000000000", "delta"); !IsCode(err, CodeNotFound) {
		t.Errorf("unknown message = %v", err)
	}
}

func TestHintIsBoundedAndCarriesNoContent(t *testing.T) {
	s, dm := testStore(t)
	testProject(t, dm, projA)
	recipient := "delta"
	for i := 0; i < 5; i++ {
		send(t, s, projA, "alpha", recipient, fmt.Sprintf("Subject %d", i), "SECRET BODY", fmt.Sprintf("k%d", i))
	}
	hint, err := s.Hint(projA, recipient)
	if err != nil {
		t.Fatal(err)
	}
	if !hint.Checked || hint.Unacknowledged != 5 || !hint.Truncated {
		t.Fatalf("hint = %+v", hint)
	}
	if len(hint.Messages) != MaxHintMessages {
		t.Fatalf("hint carries %d messages, want %d", len(hint.Messages), MaxHintMessages)
	}
	for _, e := range hint.Messages {
		if e.ID == "" || e.Sender == "" || e.Subject == "" {
			t.Errorf("incomplete envelope: %+v", e)
		}
	}
	// No body/reference fields exist on Envelope at all; assert the
	// serialised hint cannot contain the sentinel body.
	if strings.Contains(fmt.Sprintf("%+v", hint), "SECRET BODY") {
		t.Fatal("hint leaked a body")
	}
}

func TestCheckDoesNotMutateOtherSubsystems(t *testing.T) {
	s, dm := testStore(t)
	testProject(t, dm, projA)
	// Seed the unrelated durable surfaces the proposal names.
	if _, err := dm.SQLDB().Exec(`INSERT INTO scheduled_wakes
		(id, target_time, reason, created_by) VALUES ('wake-x', ?, 'seeded', 'test')`,
		time.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatalf("seed wake: %v", err)
	}
	before := map[string]int{}
	for _, table := range []string{"agent_tasks", "agent_task_events", "agent_task_sessions",
		"scheduled_wakes", "session_handoffs", "memories"} {
		var n int
		dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n)
		before[table] = n
	}
	r := send(t, s, projA, "alpha", "delta", "Subject", "body", "k")
	s.Check(CheckParams{ProjectID: projA, Address: "delta"})
	if _, err := s.Peek(PeekParams{ProjectID: projA, Address: "delta", MessageID: r.MessageID}); err != nil {
		t.Fatalf("peek: %v", err)
	}
	s.Read(r.MessageID, "delta")
	s.Ack(r.MessageID, "delta")
	s.Hint(projA, "delta")
	for table, want := range before {
		var got int
		dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&got)
		if got != want {
			t.Errorf("%s changed from %d to %d", table, want, got)
		}
	}
}

func strPtr(s string) *string { return &s }

func TestForeignKeysPreventCrossProjectReply(t *testing.T) {
	s, dm := testStore(t)
	testProject(t, dm, projA)
	testProject(t, dm, projB)
	r := send(t, s, projA, "alpha", "delta", "Subject", "body", "k")

	// A direct SQL insert that names a project other than the parent's
	// must be refused by the composite foreign key.
	_, err := dm.SQLDB().Exec(`INSERT INTO pigeonhole_messages
		(id, project_id, sender, recipient, subject, body, reply_to, idempotency_key, created_at)
		VALUES ('msg-1111111111111111', ?, 'delta', 'alpha', 'Re', 'body', ?, 'k2', ?)`,
		projB, r.MessageID, time.Now().Unix())
	if err == nil {
		t.Fatal("a cross-project reply was stored")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "foreign key") {
		t.Fatalf("refusal was not a foreign-key refusal: %v", err)
	}
}

var _ = errors.Is // keep errors imported for future assertions

// TestCrashBeforeCommitLeavesNoRow proves the commit is the delivery
// boundary: an inserted-but-uncommitted row is gone after the connection
// closes.
func TestCrashBeforeCommitLeavesNoRow(t *testing.T) {
	_, dm := testStore(t)
	testProject(t, dm, projA)

	raw, err := sql.Open("sqlite3", dm.DBPath()+"?_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := raw.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO pigeonhole_messages
		(id, project_id, sender, recipient, subject, body, idempotency_key, created_at)
		VALUES ('msg-2222222222222222', ?, 'alpha', 'delta', 'Subject', 'body', 'crash', ?)`,
		projA, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	// "Crash": close the connection without COMMIT.
	_ = raw.Close()

	var rows int
	dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM pigeonhole_messages`).Scan(&rows)
	if rows != 0 {
		t.Fatalf("an uncommitted message survived: %d rows", rows)
	}
}

// TestLostResponseRecoversTheDurableReceipt simulates a process dying
// after COMMIT but before the caller saw the response: the same-key retry
// returns the same durable receipt, and an ack retry returns the existing
// state.
func TestLostResponseRecoversTheDurableReceipt(t *testing.T) {
	s, dm := testStore(t)
	testProject(t, dm, projA)
	first := send(t, s, projA, "alpha", "delta", "Subject", "body", "lost-1")
	// The caller never saw `first`; retry.
	second, err := s.Send(SendParams{ProjectID: projA, Sender: "alpha", Recipient: "delta",
		Subject: "Subject", Body: "body", IdempotencyKey: "lost-1"})
	if err != nil || !second.Duplicate || second.MessageID != first.MessageID {
		t.Fatalf("lost-response retry = %+v, %v", second, err)
	}
	ack, err := s.Ack(first.MessageID, "delta")
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.Ack(first.MessageID, "delta")
	if err != nil || !again.AlreadyAcknowledged || again.AcknowledgedAt != ack.AcknowledgedAt {
		t.Fatalf("ack retry after lost response = %+v, %v", again, err)
	}
}

// TestAckInProjectScopesProjectAndRecipient pins explicit exact-message ack
// scoping: when project_id is supplied the message must belong to both that
// project and the recipient address. Wrong project or wrong recipient is
// not_found (never leaks existence), and a repeat ack remains idempotent.
func TestAckInProjectScopesProjectAndRecipient(t *testing.T) {
	s, dm := testStore(t)
	testProject(t, dm, projA)
	testProject(t, dm, projB)

	msgA := send(t, s, projA, "alpha", "omega", "A", "body", "k-a")
	msgB := send(t, s, projB, "alpha", "omega", "B", "body", "k-b")

	// Wrong project for the exact message: refused, not acknowledged.
	if _, err := s.AckInProject(projA, msgB.MessageID, "omega"); !IsCode(err, CodeNotFound) {
		t.Fatalf("cross-project ack = %v, want %s", err, CodeNotFound)
	}
	// Wrong recipient inside the matching project.
	if _, err := s.AckInProject(projA, msgA.MessageID, "delta"); !IsCode(err, CodeNotFound) {
		t.Fatalf("wrong-recipient ack = %v, want %s", err, CodeNotFound)
	}
	// Malformed project id is invalid, not a silent unscoped ack.
	if _, err := s.AckInProject("not-a-project", msgA.MessageID, "omega"); !IsCode(err, CodeInvalid) {
		t.Fatalf("malformed project ack = %v, want %s", err, CodeInvalid)
	}

	first, err := s.AckInProject(projA, msgA.MessageID, "omega")
	if err != nil || first.AlreadyAcknowledged {
		t.Fatalf("scoped ack = %+v, %v", first, err)
	}
	repeat, err := s.AckInProject(projA, msgA.MessageID, "omega")
	if err != nil || !repeat.AlreadyAcknowledged || repeat.AcknowledgedAt != first.AcknowledgedAt {
		t.Fatalf("repeat scoped ack = %+v, %v", repeat, err)
	}
	other, err := s.AckInProject(projB, msgB.MessageID, "omega")
	if err != nil || other.AlreadyAcknowledged {
		t.Fatalf("other project ack = %+v, %v", other, err)
	}
}
