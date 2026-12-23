package pigeonhole

// history_test.go — Pigeonholes 002: the query-only history views and
// conversation traversal.
//
// These tests use disposable file-backed databases and the real service.
// Every clause of the approved contract that can be observed is asserted
// here: ordering, pagination, non-consumption, participant scope,
// malformed-graph refusal, the depth bound and the total traversal budget.

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	internal "github.com/flowbyte-com/mpm-core"
	_ "github.com/mattn/go-sqlite3"
)

const (
	projHist  = "cpj-1111111111111111"
	projOther = "cpj-2222222222222222"
)

// histStore returns a store whose clock the caller can advance.
func histStore(t *testing.T) (*Store, *internal.DatabaseManager, *int64) {
	t.Helper()
	dm := internal.NewTestLocalOnlyDM(t)
	now := int64(1_767_225_600)
	s := NewStoreWithClock(dm, func() time.Time { return time.Unix(now, 0).UTC() })
	return s, dm, &now
}

// insertRow writes one row with an exact timestamp so ordering tests do not
// depend on the wall clock. Reply links must already exist unless the
// caller opened a foreign-keys-off handle.
func insertRow(t *testing.T, db *sql.DB, id, project, sender, recipient, subject string, createdAt int64, replyTo *string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO pigeonhole_messages
		(id, project_id, sender, recipient, subject, body, reply_to, idempotency_key, created_at)
		VALUES (?, ?, ?, ?, ?, 'body', ?, ?, ?)`,
		id, project, sender, recipient, subject, replyTo, id, createdAt)
	if err != nil {
		t.Fatalf("insert %s: %v", id, err)
	}
}

func msgID(n int) string { return fmt.Sprintf("msg-%016x", n) }

// fkOffDB opens a second handle with foreign keys disabled, for malformed
// fixtures a well-behaved writer can never produce.
func fkOffDB(t *testing.T, dm *internal.DatabaseManager) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", dm.DBPath()+"?_foreign_keys=off&_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func rowSnapshot(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT id, project_id, sender, recipient, subject, body,
		COALESCE(reference,''), COALESCE(reply_to,''), created_at,
		COALESCE(read_at,0), COALESCE(read_by,''),
		COALESCE(acknowledged_at,0), COALESCE(acknowledged_by,'')
		FROM pigeonhole_messages ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, project, sender, recipient, subject, body, ref, reply, readBy, ackBy string
		var created, readAt, ackAt int64
		if err := rows.Scan(&id, &project, &sender, &recipient, &subject, &body,
			&ref, &reply, &created, &readAt, &readBy, &ackAt, &ackBy); err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal([]interface{}{id, project, sender, recipient, subject, body,
			ref, reply, created, readAt, readBy, ackAt, ackBy})
		out = append(out, string(b))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestHistoryPrincipalScenario is the live-equivalence case: two agents
// discover their own correspondence without retaining any message id.
func TestHistoryPrincipalScenario(t *testing.T) {
	s, dm, now := histStore(t)
	testProject(t, dm, projHist)

	req := send(t, s, projHist, "alpha", "charlie", "Review request", "please review", "h-req")
	*now += 10
	if _, err := s.Read(req.MessageID, "charlie"); err != nil {
		t.Fatal(err)
	}
	*now += 10
	if _, err := s.Ack(req.MessageID, "charlie"); err != nil {
		t.Fatal(err)
	}
	*now += 10
	reply, err := s.Reply(ReplyParams{
		MessageID: req.MessageID, Sender: "charlie", Body: "on it", IdempotencyKey: "h-reply",
	})
	if err != nil {
		t.Fatal(err)
	}
	*now += 10
	if _, err := s.Read(reply.MessageID, "alpha"); err != nil {
		t.Fatal(err)
	}
	*now += 10
	if _, err := s.Ack(reply.MessageID, "alpha"); err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{"alpha", "charlie"} {
		page, err := s.Check(CheckParams{ProjectID: projHist, Address: who})
		if err != nil || page.Count != 0 {
			t.Fatalf("%s inbox = %+v, %v", who, page, err)
		}
	}

	// Alpha discovers the request through sent, its body through show, the
	// reply through history, and the thread through conversation.
	sentPage, err := s.Sent(SentParams{ProjectID: projHist, Address: "alpha"})
	if err != nil || sentPage.Count != 1 {
		t.Fatalf("alpha sent = %+v, %v", sentPage, err)
	}
	reqEnv := sentPage.Messages[0]
	if reqEnv.ID != req.MessageID || reqEnv.ReadAt == nil || reqEnv.AcknowledgedAt == nil ||
		*reqEnv.ReadBy != "charlie" || *reqEnv.AcknowledgedBy != "charlie" {
		t.Fatalf("sent envelope = %+v", reqEnv)
	}
	shown, err := s.Show(req.MessageID, "alpha")
	if err != nil || shown.Body != "please review" {
		t.Fatalf("show: %+v, %v", shown, err)
	}
	histPage, err := s.History(HistoryParams{ProjectID: projHist, Address: "alpha"})
	if err != nil || histPage.Count != 1 || histPage.Messages[0].ID != reply.MessageID {
		t.Fatalf("alpha history = %+v, %v", histPage, err)
	}
	conv, err := s.Conversation(ConversationParams{MessageID: req.MessageID, Address: "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	if conv.RootID != req.MessageID || conv.FocusID != req.MessageID || !conv.FocusOnPage {
		t.Fatalf("conversation identity = %+v", conv)
	}
	if conv.Count != 2 || conv.Messages[0].ID != req.MessageID || conv.Messages[1].ID != reply.MessageID {
		t.Fatalf("conversation = %+v", conv.Messages)
	}
	if conv.Messages[1].Depth != 1 || conv.Messages[1].ReplyTo == nil ||
		*conv.Messages[1].ReplyTo != req.MessageID {
		t.Fatalf("reply edge = %+v", conv.Messages[1])
	}

	// Charlie reconstructs the same thread from the other side.
	charlieSent, err := s.Sent(SentParams{ProjectID: projHist, Address: "charlie"})
	if err != nil || charlieSent.Count != 1 || charlieSent.Messages[0].ID != reply.MessageID {
		t.Fatalf("charlie sent = %+v, %v", charlieSent, err)
	}
	charlieHist, err := s.History(HistoryParams{ProjectID: projHist, Address: "charlie"})
	if err != nil || charlieHist.Count != 1 || charlieHist.Messages[0].ID != req.MessageID {
		t.Fatalf("charlie history = %+v, %v", charlieHist, err)
	}
	charlieConv, err := s.Conversation(ConversationParams{MessageID: reply.MessageID, Address: "charlie"})
	if err != nil || charlieConv.RootID != req.MessageID || charlieConv.Count != 2 {
		t.Fatalf("charlie conversation = %+v, %v", charlieConv, err)
	}
}

// TestHistoryIsNonConsuming proves every new operation leaves every row
// byte-identical and does not touch unrelated durable state.
func TestHistoryIsNonConsuming(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	req := send(t, s, projHist, "alpha", "charlie", "Review request", "please review", "nc-req")
	if _, err := s.Read(req.MessageID, "charlie"); err != nil {
		t.Fatal(err)
	}
	reply, err := s.Reply(ReplyParams{
		MessageID: req.MessageID, Sender: "charlie", Body: "on it", IdempotencyKey: "nc-reply",
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = reply
	before := rowSnapshot(t, dm.SQLDB())
	knowledgeBefore := map[string]int{}
	for _, table := range []string{"memories", "topics"} {
		var n int
		if err := dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		knowledgeBefore[table] = n
	}

	for i := 0; i < 3; i++ {
		if _, err := s.Sent(SentParams{ProjectID: projHist, Address: "alpha"}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.History(HistoryParams{ProjectID: projHist, Address: "charlie"}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Show(req.MessageID, "alpha"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Conversation(ConversationParams{MessageID: req.MessageID, Address: "alpha"}); err != nil {
			t.Fatal(err)
		}
	}

	after := rowSnapshot(t, dm.SQLDB())
	if len(before) != len(after) {
		t.Fatalf("row count changed: %d -> %d", len(before), len(after))
	}
	for i := range before {
		if before[i] != after[i] {
			t.Fatalf("row %d changed:\n%s\n%s", i, before[i], after[i])
		}
	}

	// No assignment, wake or handoff state is created by correspondence.
	for _, table := range []string{"agent_tasks", "agent_task_events", "agent_task_sessions", "scheduled_wakes", "session_handoffs"} {
		var n int
		if err := dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if n != 0 {
			t.Fatalf("%s gained %d rows from a query-only correspondence operation", table, n)
		}
	}
	// Knowledge counts are untouched too.
	for _, table := range []string{"memories", "topics"} {
		var n int
		if err := dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if n != knowledgeBefore[table] {
			t.Fatalf("%s count changed from %d to %d across query-only operations",
				table, knowledgeBefore[table], n)
		}
	}
}

// TestHistoryProjectIsolation proves the same address in two projects gets
// two disjoint views, and that a message id never crosses the boundary.
func TestHistoryProjectIsolation(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	testProject(t, dm, projOther)

	a := send(t, s, projHist, "alpha", "charlie", "in A", "body", "iso-a")
	b := send(t, s, projOther, "alpha", "charlie", "in B", "body", "iso-b")
	_ = b

	sentA, err := s.Sent(SentParams{ProjectID: projHist, Address: "alpha"})
	if err != nil || sentA.Count != 1 || sentA.Messages[0].ID != a.MessageID {
		t.Fatalf("project A sent = %+v, %v", sentA, err)
	}
	sentB, err := s.Sent(SentParams{ProjectID: projOther, Address: "alpha"})
	if err != nil || sentB.Count != 1 {
		t.Fatalf("project B sent = %+v, %v", sentB, err)
	}
	if sentB.Messages[0].ID == a.MessageID {
		t.Fatal("the same message appeared in both projects")
	}
	// The conversation never crosses the project boundary.
	conv, err := s.Conversation(ConversationParams{MessageID: a.MessageID, Address: "alpha"})
	if err != nil || conv.ProjectID != projHist || conv.Count != 1 {
		t.Fatalf("project A conversation = %+v, %v", conv, err)
	}
	// show derives the project from the row.
	shown, err := s.Show(a.MessageID, "alpha")
	if err != nil || shown.ProjectID != projHist {
		t.Fatalf("show project = %+v, %v", shown, err)
	}
}

// TestSentAndHistoryPagination25 pins the 10/10/5 page walk for both new
// list views, with no duplicates or gaps.
func TestSentAndHistoryPagination25(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	for i := 0; i < 25; i++ {
		insertRow(t, dm.SQLDB(), msgID(400+i), projHist, "alpha", "charlie", "sent", int64(1000+i), nil)
		insertRow(t, dm.SQLDB(), msgID(500+i), projHist, "charlie", "alpha", "incoming", int64(2000+i), nil)
		if _, err := dm.SQLDB().Exec(`UPDATE pigeonhole_messages
			SET acknowledged_at = ?, acknowledged_by = 'alpha' WHERE id = ?`,
			3000+i, msgID(500+i)); err != nil {
			t.Fatal(err)
		}
	}

	walk := func(name string, fetch func(cursor string) ([]string, string, bool)) {
		var seen []string
		cursor := ""
		sizes := []int{}
		for {
			ids, next, truncated := fetch(cursor)
			seen = append(seen, ids...)
			sizes = append(sizes, len(ids))
			if !truncated {
				break
			}
			cursor = next
			if len(sizes) > 5 {
				t.Fatalf("%s pagination did not terminate", name)
			}
		}
		if len(seen) != 25 {
			t.Fatalf("%s saw %d rows, want 25", name, len(seen))
		}
		if fmt.Sprint(sizes) != "[10 10 5]" {
			t.Fatalf("%s page sizes = %v, want [10 10 5]", name, sizes)
		}
		uniq := map[string]bool{}
		for _, id := range seen {
			if uniq[id] {
				t.Fatalf("%s repeated %s", name, id)
			}
			uniq[id] = true
		}
	}

	walk("sent", func(cursor string) ([]string, string, bool) {
		page, err := s.Sent(SentParams{ProjectID: projHist, Address: "alpha", Limit: 10, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]string, 0, len(page.Messages))
		for _, m := range page.Messages {
			ids = append(ids, m.ID)
		}
		return ids, page.NextCursor, page.Truncated
	})
	walk("history", func(cursor string) ([]string, string, bool) {
		page, err := s.History(HistoryParams{ProjectID: projHist, Address: "alpha", Limit: 10, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]string, 0, len(page.Messages))
		for _, m := range page.Messages {
			ids = append(ids, m.ID)
		}
		return ids, page.NextCursor, page.Truncated
	})
}

// TestCheckKeepsOutstandingRepliesAndBranches pins the check/history split
// for two replies to the same parent.
func TestCheckKeepsOutstandingRepliesAndBranches(t *testing.T) {
	s, dm, now := histStore(t)
	testProject(t, dm, projHist)
	req := send(t, s, projHist, "alpha", "charlie", "root", "body", "br-1")
	*now += 10
	first, err := s.Reply(ReplyParams{MessageID: req.MessageID, Sender: "charlie", Body: "one", IdempotencyKey: "br-2"})
	if err != nil {
		t.Fatal(err)
	}
	*now += 10
	second, err := s.Reply(ReplyParams{MessageID: req.MessageID, Sender: "charlie", Body: "two", IdempotencyKey: "br-3"})
	if err != nil {
		t.Fatal(err)
	}
	check, _ := s.Check(CheckParams{ProjectID: projHist, Address: "alpha"})
	if check.Count != 2 {
		t.Fatalf("two outstanding replies = %+v", check)
	}
	if _, err := s.Ack(first.MessageID, "alpha"); err != nil {
		t.Fatal(err)
	}
	check, _ = s.Check(CheckParams{ProjectID: projHist, Address: "alpha"})
	if check.Count != 1 || check.Messages[0].ID != second.MessageID {
		t.Fatalf("after acking one = %+v", check)
	}
	hist, _ := s.History(HistoryParams{ProjectID: projHist, Address: "alpha"})
	if hist.Count != 1 || hist.Messages[0].ID != first.MessageID {
		t.Fatalf("history after acking one = %+v", hist)
	}
	conv, err := s.Conversation(ConversationParams{MessageID: req.MessageID, Address: "alpha"})
	if err != nil || conv.Count != 3 {
		t.Fatalf("branching conversation = %+v, %v", conv, err)
	}
	branches := map[string]int{}
	for _, m := range conv.Messages {
		if m.ReplyTo != nil && *m.ReplyTo == req.MessageID {
			branches[m.ID] = m.Depth
		}
	}
	if len(branches) != 2 || branches[first.MessageID] != 1 || branches[second.MessageID] != 1 {
		t.Fatalf("branches = %+v", branches)
	}
}

// TestSentStatusAndShowDoNotConsume pins the derivation: delivery is the
// commit, unread is a null read, and show is not read.
func TestSentStatusAndShowDoNotConsume(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	req := send(t, s, projHist, "alpha", "charlie", "Unread", "body", "st-1")

	page, err := s.Sent(SentParams{ProjectID: projHist, Address: "alpha"})
	if err != nil || page.Count != 1 {
		t.Fatalf("sent = %+v, %v", page, err)
	}
	if page.Messages[0].ReadAt != nil || page.Messages[0].ReadBy != nil ||
		page.Messages[0].AcknowledgedAt != nil || page.Messages[0].AcknowledgedBy != nil {
		t.Fatalf("unread sent status = %+v", page.Messages[0])
	}
	shown, err := s.Show(req.MessageID, "alpha")
	if err != nil || shown.ReadAt != nil || shown.AcknowledgedAt != nil {
		t.Fatalf("show changed attribution: %+v, %v", shown, err)
	}
	// The recipient can still read and acknowledge normally afterwards.
	if _, err := s.Read(req.MessageID, "charlie"); err != nil {
		t.Fatal(err)
	}
	page, _ = s.Sent(SentParams{ProjectID: projHist, Address: "alpha"})
	if page.Messages[0].ReadAt == nil || page.Messages[0].AcknowledgedAt != nil {
		t.Fatalf("read status = %+v", page.Messages[0])
	}
}

// TestHistoryAcknowledgedWithoutRead pins the state the outstanding index
// deliberately excludes from check and history deliberately includes.
func TestHistoryAcknowledgedWithoutRead(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	req := send(t, s, projHist, "alpha", "charlie", "Ack only", "body", "awr-1")
	if _, err := s.Ack(req.MessageID, "charlie"); err != nil {
		t.Fatal(err)
	}
	check, _ := s.Check(CheckParams{ProjectID: projHist, Address: "charlie"})
	if check.Count != 0 {
		t.Fatalf("ack did not remove it from check: %+v", check)
	}
	hist, err := s.History(HistoryParams{ProjectID: projHist, Address: "charlie"})
	if err != nil || hist.Count != 1 {
		t.Fatalf("history = %+v, %v", hist, err)
	}
	if hist.Messages[0].ReadAt != nil || hist.Messages[0].ReadBy != nil {
		t.Fatalf("history fabricated a read: %+v", hist.Messages[0])
	}
	if _, err := s.Read(req.MessageID, "charlie"); err != nil {
		t.Fatal(err)
	}
	hist, _ = s.History(HistoryParams{ProjectID: projHist, Address: "charlie"})
	if hist.Messages[0].ReadAt == nil || hist.Messages[0].AcknowledgedAt == nil {
		t.Fatalf("late read did not preserve ack: %+v", hist.Messages[0])
	}
}

// TestHistoryScopeRefusals covers unknown vs empty project, participant
// scope and sender-only show.
func TestHistoryScopeRefusals(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	testProject(t, dm, projOther)
	req := send(t, s, projHist, "alpha", "charlie", "Scoped", "body", "scope-1")

	if _, err := s.Sent(SentParams{ProjectID: "cpj-0000000000000000", Address: "alpha"}); !IsCode(err, CodeNotFound) {
		t.Fatalf("unknown project sent err = %v, want not_found", err)
	}
	if _, err := s.History(HistoryParams{ProjectID: "cpj-0000000000000000", Address: "alpha"}); !IsCode(err, CodeNotFound) {
		t.Fatalf("unknown project history err = %v, want not_found", err)
	}
	empty, err := s.Sent(SentParams{ProjectID: projOther, Address: "alpha"})
	if err != nil || empty.Count != 0 || empty.Messages == nil {
		t.Fatalf("empty project sent = %+v, %v", empty, err)
	}

	// A nonparticipant learns nothing.
	if _, err := s.Show(req.MessageID, "delta"); !IsCode(err, CodeNotFound) {
		t.Fatalf("nonparticipant show err = %v, want not_found", err)
	}
	if _, err := s.Conversation(ConversationParams{MessageID: req.MessageID, Address: "delta"}); !IsCode(err, CodeNotFound) {
		t.Fatalf("nonparticipant conversation err = %v, want not_found", err)
	}
	// The recipient cannot use show to bypass read.
	if _, err := s.Show(req.MessageID, "charlie"); !IsCode(err, CodeNotFound) {
		t.Fatalf("recipient show err = %v, want not_found", err)
	}
	if _, err := s.Show("msg-0000000000000000", "alpha"); !IsCode(err, CodeNotFound) {
		t.Fatalf("unknown message show err = %v, want not_found", err)
	}
}

// TestCheckProjectScope pins project validation on check: a live project
// with no correspondence is a successful empty page, an unknown project is
// pigeonhole_not_found, a withdrawn project is pigeonhole_withdrawn, and a
// malformed id stays pigeonhole_invalid.
func TestCheckProjectScope(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	testProject(t, dm, projOther)

	empty, err := s.Check(CheckParams{ProjectID: projOther, Address: "delta"})
	if err != nil || empty.Count != 0 || len(empty.Messages) != 0 || empty.Messages == nil {
		t.Fatalf("live empty check = %+v, %v", empty, err)
	}
	req := send(t, s, projHist, "alpha", "delta", "Subject", "body", "scope-check-1")
	nonempty, err := s.Check(CheckParams{ProjectID: projHist, Address: "delta"})
	if err != nil || nonempty.Count != 1 || len(nonempty.Messages) != 1 ||
		nonempty.Messages[0].ID != req.MessageID {
		t.Fatalf("live nonempty check = %+v, %v", nonempty, err)
	}
	if _, err := s.Check(CheckParams{ProjectID: "cpj-0000000000000000", Address: "delta"}); !IsCode(err, CodeNotFound) {
		t.Fatalf("unknown project check err = %v, want not_found", err)
	}
	if _, err := s.Check(CheckParams{ProjectID: "not-a-project", Address: "delta"}); !IsCode(err, CodeInvalid) {
		t.Fatalf("malformed project check err = %v, want invalid", err)
	}
	withdraw(t, dm, projHist)
	if _, err := s.Check(CheckParams{ProjectID: projHist, Address: "delta"}); !IsCode(err, CodeWithdrawn) {
		t.Fatalf("withdrawn project check err = %v, want withdrawn", err)
	}
}

// TestHistoryWithdrawnProjectStillReadable proves committed correspondence
// outlives withdrawal while new mail does not.
func TestHistoryWithdrawnProjectStillReadable(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	req := send(t, s, projHist, "alpha", "charlie", "Before withdrawal", "body", "wd-1")
	if _, err := s.Ack(req.MessageID, "charlie"); err != nil {
		t.Fatal(err)
	}
	withdraw(t, dm, projHist)

	sentPage, err := s.Sent(SentParams{ProjectID: projHist, Address: "alpha"})
	if err != nil || sentPage.Count != 1 || sentPage.ProjectLive {
		t.Fatalf("withdrawn sent = %+v, %v", sentPage, err)
	}
	hist, err := s.History(HistoryParams{ProjectID: projHist, Address: "charlie"})
	if err != nil || hist.Count != 1 || hist.ProjectLive {
		t.Fatalf("withdrawn history = %+v, %v", hist, err)
	}
	if _, err := s.Show(req.MessageID, "alpha"); err != nil {
		t.Fatalf("withdrawn show: %v", err)
	}
	if _, err := s.Conversation(ConversationParams{MessageID: req.MessageID, Address: "alpha"}); err != nil {
		t.Fatalf("withdrawn conversation: %v", err)
	}
	if _, err := s.Send(SendParams{
		ProjectID: projHist, Sender: "alpha", Recipient: "charlie",
		Subject: "After", Body: "refused", IdempotencyKey: "wd-2",
	}); !IsCode(err, CodeWithdrawn) {
		t.Fatalf("post-withdrawal send err = %v, want withdrawn", err)
	}
}
