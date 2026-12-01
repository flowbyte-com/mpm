package pigeonhole

// history_traversal_test.go — ordering, pagination, depth, traversal
// budget and malformed-graph refusal for Pigeonholes 002.

import (
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

// buildChain inserts a linear reply chain of n nodes and returns the ids in
// creation order (index 0 is the root).
func buildChain(t *testing.T, db *sql.DB, project string, n int, base int64) []string {
	t.Helper()
	ids := make([]string, 0, n)
	var parent *string
	for i := 0; i < n; i++ {
		id := msgID(100000 + i)
		sender, recipient := "alpha", "charlie"
		if i%2 == 1 {
			sender, recipient = "charlie", "alpha"
		}
		insertRow(t, db, id, project, sender, recipient, "chain", base+int64(i), parent)
		parent = &id
		ids = append(ids, id)
	}
	return ids
}

func TestConversationBranchesAndOrdering(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	root := msgID(1)
	insertRow(t, dm.SQLDB(), root, projHist, "alpha", "charlie", "root", 10, nil)
	replyA := msgID(2)
	rA := root
	insertRow(t, dm.SQLDB(), replyA, projHist, "charlie", "alpha", "A", 20, &rA)
	replyB := msgID(3)
	insertRow(t, dm.SQLDB(), replyB, projHist, "charlie", "alpha", "B", 15, &rA)
	deep := msgID(4)
	insertRow(t, dm.SQLDB(), deep, projHist, "alpha", "charlie", "C", 25, &replyA)

	page, err := s.Conversation(ConversationParams{MessageID: root, Address: "alpha", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{root, replyB, replyA, deep}
	if page.Count != len(want) {
		t.Fatalf("count = %d, want %d: %+v", page.Count, len(want), page.Messages)
	}
	for i, id := range want {
		if page.Messages[i].ID != id {
			t.Fatalf("message %d = %s, want %s (branches must interleave chronologically)",
				i, page.Messages[i].ID, id)
		}
	}
	if page.Messages[1].Depth != 1 || page.Messages[2].Depth != 1 || page.Messages[3].Depth != 2 {
		t.Fatalf("depths = %d,%d,%d", page.Messages[1].Depth, page.Messages[2].Depth, page.Messages[3].Depth)
	}
	if page.Messages[3].ReplyTo == nil || *page.Messages[3].ReplyTo != replyA {
		t.Fatalf("deep reply edge = %+v", page.Messages[3])
	}
}

func TestConversationFocusIsDiscoveredFromTheMiddle(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	ids := buildChain(t, dm.SQLDB(), projHist, 3, 10)
	page, err := s.Conversation(ConversationParams{MessageID: ids[2], Address: "charlie"})
	if err != nil {
		t.Fatal(err)
	}
	if page.RootID != ids[0] || page.FocusID != ids[2] || !page.FocusOnPage {
		t.Fatalf("identity = %+v", page)
	}
	if page.Messages[0].ID != ids[0] || page.Messages[2].Depth != 2 {
		t.Fatalf("thread = %+v", page.Messages)
	}
}

// TestConversationNonMonotonicTimestamps proves the root is authoritative
// and is not promised to be the physical first row.
func TestConversationNonMonotonicTimestamps(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	root := msgID(10)
	insertRow(t, dm.SQLDB(), root, projHist, "alpha", "charlie", "late root", 200, nil)
	child := msgID(11)
	insertRow(t, dm.SQLDB(), child, projHist, "charlie", "alpha", "early reply", 100, &root)

	page, err := s.Conversation(ConversationParams{MessageID: child, Address: "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	if page.RootID != root {
		t.Fatalf("root_id = %s, want %s", page.RootID, root)
	}
	if page.Messages[0].ID != child || page.Messages[1].ID != root {
		t.Fatalf("chronological order = %+v", page.Messages)
	}
	if page.Messages[0].Depth != 1 || page.Messages[1].Depth != 0 {
		t.Fatalf("depths = %d,%d", page.Messages[0].Depth, page.Messages[1].Depth)
	}
}

func TestListPaginationEqualTimestamps(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	const n = 5
	for i := 1; i <= n; i++ {
		insertRow(t, dm.SQLDB(), msgID(i), projHist, "alpha", "charlie", "same second", 500, nil)
	}
	var seen []string
	cursor := ""
	for pages := 0; ; pages++ {
		page, err := s.Sent(SentParams{ProjectID: projHist, Address: "alpha", Limit: 2, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range page.Messages {
			seen = append(seen, m.ID)
		}
		if !page.Truncated {
			break
		}
		cursor = page.NextCursor
		if pages > n {
			t.Fatal("pagination did not terminate")
		}
	}
	if len(seen) != n {
		t.Fatalf("seen %d rows, want %d: %v", len(seen), n, seen)
	}
	for i := 1; i < len(seen); i++ {
		if seen[i-1] <= seen[i] {
			t.Fatalf("ids are not strictly descending: %v", seen)
		}
	}
}

func TestConversationFocusOnALaterPage(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	ids := buildChain(t, dm.SQLDB(), projHist, 60, 1000)
	focus := ids[len(ids)-1]

	page, err := s.Conversation(ConversationParams{MessageID: focus, Address: "alpha", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if page.FocusOnPage || !page.Truncated {
		t.Fatalf("page 1 = %+v", page)
	}
	page2, err := s.Conversation(ConversationParams{
		MessageID: focus, Address: "alpha", Limit: 50, Cursor: page.NextCursor,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !page2.FocusOnPage || page2.Truncated || page2.Count != 10 {
		t.Fatalf("page 2 = %+v", page2)
	}
	if page2.RootID != ids[0] {
		t.Fatalf("root moved between pages: %s", page2.RootID)
	}
}

func TestConversationStablePagination(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	ids := buildChain(t, dm.SQLDB(), projHist, 30, 2000)

	first, err := s.Conversation(ConversationParams{MessageID: ids[0], Address: "alpha", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.Conversation(ConversationParams{MessageID: ids[0], Address: "alpha", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if first.NextCursor != again.NextCursor || first.Count != again.Count {
		t.Fatalf("unchanged data produced a different page: %+v vs %+v", first, again)
	}
	for i := range first.Messages {
		if first.Messages[i].ID != again.Messages[i].ID {
			t.Fatalf("page drifted at %d", i)
		}
	}
}

func TestConversationConcurrentAppendBetweenPages(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	root := msgID(20)
	insertRow(t, dm.SQLDB(), root, projHist, "alpha", "charlie", "root", 10, nil)
	child := msgID(21)
	insertRow(t, dm.SQLDB(), child, projHist, "charlie", "alpha", "child", 20, &root)

	page, err := s.Conversation(ConversationParams{MessageID: root, Address: "alpha", Limit: 1})
	if err != nil || page.Count != 1 || page.Messages[0].ID != root || !page.Truncated {
		t.Fatalf("page 1 = %+v, %v", page, err)
	}
	late := msgID(22)
	insertRow(t, dm.SQLDB(), late, projHist, "charlie", "alpha", "late", 30, &root)

	page2, err := s.Conversation(ConversationParams{
		MessageID: root, Address: "alpha", Limit: 1, Cursor: page.NextCursor,
	})
	if err != nil {
		t.Fatal(err)
	}
	if page2.Count != 1 || page2.Messages[0].ID != child {
		t.Fatalf("page 2 = %+v; the concurrent append must not push an unseen earlier row aside", page2)
	}
	page3, err := s.Conversation(ConversationParams{
		MessageID: root, Address: "alpha", Limit: 1, Cursor: page2.NextCursor,
	})
	if err != nil {
		t.Fatal(err)
	}
	if page3.Count != 1 || page3.Messages[0].ID != late {
		t.Fatalf("page 3 = %+v; a later-created message appears on a later ascending page", page3)
	}
}

func TestConversationCursorScopeAndInvalidity(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	ids := buildChain(t, dm.SQLDB(), projHist, 3, 10)
	sentCursor := encodeListCursor(cursorSent, 10, ids[0])
	convCursor := encodeListCursor(cursorConversation, 10, ids[0])
	checkCursor := encodeCursor(10, ids[0])

	cases := []struct {
		name   string
		cursor string
		call   func(string) error
	}{
		{"sent cursor to history", sentCursor, func(c string) error {
			_, err := s.History(HistoryParams{ProjectID: projHist, Address: "charlie", Cursor: c})
			return err
		}},
		{"conversation cursor to sent", convCursor, func(c string) error {
			_, err := s.Sent(SentParams{ProjectID: projHist, Address: "alpha", Cursor: c})
			return err
		}},
		{"check cursor to sent", checkCursor, func(c string) error {
			_, err := s.Sent(SentParams{ProjectID: projHist, Address: "alpha", Cursor: c})
			return err
		}},
		{"garbage", "!!!not-base64!!!", func(c string) error {
			_, err := s.Conversation(ConversationParams{MessageID: ids[0], Address: "alpha", Cursor: c})
			return err
		}},
	}
	for _, tc := range cases {
		if err := tc.call(tc.cursor); !IsCode(err, CodeInvalid) {
			t.Errorf("%s: err = %v, want invalid", tc.name, err)
		}
	}
}

func TestConversationDepthBound(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	ids := buildChain(t, dm.SQLDB(), projHist, 130, 100)

	page, err := s.Conversation(ConversationParams{MessageID: ids[0], Address: "alpha", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if !page.DepthLimited {
		t.Fatal("a 130-node chain did not report depth_limited")
	}
	if page.Truncated != true {
		t.Fatal("the page was also cut by the limit and must say so")
	}
	for _, m := range page.Messages {
		if m.Depth > MaxConversationDepth {
			t.Fatalf("returned depth %d beyond the bound", m.Depth)
		}
	}

	// A focus deeper than the ancestor bound cannot establish its root.
	_, err = s.Conversation(ConversationParams{MessageID: ids[129], Address: "alpha"})
	if !IsCode(err, CodeHistoryTooDeep) {
		t.Fatalf("deep focus err = %v, want too_deep", err)
	}
}

func TestConversationTraversalBudget(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	root := msgID(1)
	insertRow(t, dm.SQLDB(), root, projHist, "alpha", "charlie", "wide", 10, nil)

	tx, err := dm.SQLDB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.Prepare(`INSERT INTO pigeonhole_messages
		(id, project_id, sender, recipient, subject, body, reply_to, idempotency_key, created_at)
		VALUES (?, ?, 'charlie', 'alpha', 'wide child', 'body', ?, ?, 20)`)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < MaxConversationNodes; i++ {
		id := msgID(10_000 + i)
		if _, err := stmt.Exec(id, projHist, root, id); err != nil {
			t.Fatal(err)
		}
	}
	stmt.Close()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	_, err = s.Conversation(ConversationParams{MessageID: root, Address: "alpha", Limit: 100})
	if !IsCode(err, CodeHistoryTooLarge) {
		t.Fatalf("wide conversation err = %v, want history_too_large", err)
	}
}

func TestConversationMalformedHistory(t *testing.T) {
	t.Run("missing parent", func(t *testing.T) {
		s, dm, _ := histStore(t)
		testProject(t, dm, projHist)
		raw := fkOffDB(t, dm)
		missing := "msg-00000000000000ff"
		child := msgID(1)
		insertRow(t, raw, child, projHist, "alpha", "charlie", "orphan", 10, &missing)
		_, err := s.Conversation(ConversationParams{MessageID: child, Address: "alpha"})
		if !IsCode(err, CodeMalformedHistory) {
			t.Fatalf("err = %v, want malformed_history", err)
		}
	})

	t.Run("cross-project parent", func(t *testing.T) {
		s, dm, _ := histStore(t)
		testProject(t, dm, projHist)
		testProject(t, dm, projOther)
		raw := fkOffDB(t, dm)
		parent := msgID(2)
		insertRow(t, raw, parent, projHist, "alpha", "charlie", "parent", 10, nil)
		child := msgID(3)
		insertRow(t, raw, child, projOther, "charlie", "alpha", "child", 20, &parent)
		_, err := s.Conversation(ConversationParams{MessageID: child, Address: "alpha"})
		if !IsCode(err, CodeMalformedHistory) {
			t.Fatalf("err = %v, want malformed_history", err)
		}
	})

	t.Run("participant mismatch", func(t *testing.T) {
		s, dm, _ := histStore(t)
		testProject(t, dm, projHist)
		parent := msgID(4)
		insertRow(t, dm.SQLDB(), parent, projHist, "alpha", "charlie", "parent", 10, nil)
		child := msgID(5)
		insertRow(t, dm.SQLDB(), child, projHist, "charlie", "delta", "wrong pair", 20, &parent)
		_, err := s.Conversation(ConversationParams{MessageID: parent, Address: "alpha"})
		if !IsCode(err, CodeMalformedHistory) {
			t.Fatalf("err = %v, want malformed_history", err)
		}
	})

	t.Run("cycle", func(t *testing.T) {
		s, dm, _ := histStore(t)
		testProject(t, dm, projHist)
		a := msgID(6)
		insertRow(t, dm.SQLDB(), a, projHist, "alpha", "charlie", "a", 10, nil)
		b := msgID(7)
		insertRow(t, dm.SQLDB(), b, projHist, "charlie", "alpha", "b", 20, &a)
		if _, err := dm.SQLDB().Exec(`UPDATE pigeonhole_messages SET reply_to = ? WHERE id = ?`, b, a); err != nil {
			t.Fatal(err)
		}
		_, err := s.Conversation(ConversationParams{MessageID: a, Address: "alpha"})
		if !IsCode(err, CodeMalformedHistory) {
			t.Fatalf("err = %v, want malformed_history", err)
		}
	})

	t.Run("missing project row", func(t *testing.T) {
		s, dm, _ := histStore(t)
		testProject(t, dm, projHist)
		root := msgID(8)
		insertRow(t, dm.SQLDB(), root, projHist, "alpha", "charlie", "root", 10, nil)
		raw := fkOffDB(t, dm)
		if _, err := raw.Exec(`DELETE FROM projects WHERE id = ?`, projHist); err != nil {
			t.Fatal(err)
		}
		_, err := s.Conversation(ConversationParams{MessageID: root, Address: "alpha"})
		if !IsCode(err, CodeMalformedHistory) {
			t.Fatalf("err = %v, want malformed_history", err)
		}
	})
}

func TestConversationSelfAddressed(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	root := msgID(30)
	insertRow(t, dm.SQLDB(), root, projHist, "alpha", "alpha", "note to self", 10, nil)
	child := msgID(31)
	insertRow(t, dm.SQLDB(), child, projHist, "alpha", "alpha", "second note", 20, &root)
	page, err := s.Conversation(ConversationParams{MessageID: child, Address: "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	if page.RootID != root || page.Count != 2 || page.Messages[1].Depth != 1 {
		t.Fatalf("self-addressed conversation = %+v", page)
	}
	// A nonparticipant is still refused: the pair is {alpha}, not "everyone".
	if _, err := s.Conversation(ConversationParams{MessageID: child, Address: "charlie"}); !IsCode(err, CodeNotFound) {
		t.Fatalf("nonparticipant err = %v", err)
	}
}

// TestConversationReturnsEnvelopesOnly pins the bounded projection: no
// body, no reference, and every branch/edge preserved.
func TestConversationReturnsEnvelopesOnly(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	root := msgID(40)
	insertRow(t, dm.SQLDB(), root, projHist, "alpha", "charlie", "root", 10, nil)
	child := msgID(41)
	insertRow(t, dm.SQLDB(), child, projHist, "charlie", "alpha", "child", 20, &root)

	page, err := s.Conversation(ConversationParams{MessageID: root, Address: "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	blob, _ := json.Marshal(page)
	var doc map[string]interface{}
	if err := json.Unmarshal(blob, &doc); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(doc["messages"])
	text := string(raw)
	if strings.Contains(text, `"body"`) || strings.Contains(text, `"reference"`) {
		t.Fatalf("conversation leaked content fields: %s", text)
	}
	for _, field := range []string{"root_id", "focus_id", "focus_on_page", "depth_limited", "project_live"} {
		if _, ok := doc[field]; !ok {
			t.Fatalf("conversation payload is missing %q", field)
		}
	}
}

func TestListLimitContract(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	for i := 0; i < 3; i++ {
		insertRow(t, dm.SQLDB(), msgID(50+i), projHist, "alpha", "charlie", "x", int64(10+i), nil)
	}
	if _, err := s.Sent(SentParams{ProjectID: projHist, Address: "alpha", Limit: -1}); !IsCode(err, CodeInvalid) {
		t.Fatalf("negative limit err = %v", err)
	}
	page, err := s.Sent(SentParams{ProjectID: projHist, Address: "alpha", Limit: 1000})
	if err != nil || page.Count != 3 {
		t.Fatalf("clamped limit = %+v, %v", page, err)
	}
}

// TestHistoryQueryPlans pins the index usage the migration exists for.
func TestHistoryQueryPlans(t *testing.T) {
	_, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	for i := 0; i < 30; i++ {
		insertRow(t, dm.SQLDB(), msgID(200+i), projHist, "alpha", "charlie", "x", int64(100+i), nil)
	}
	db := dm.SQLDB()

	plan := func(query string, args ...interface{}) string {
		t.Helper()
		rows, err := db.Query("EXPLAIN QUERY PLAN "+query, args...)
		if err != nil {
			t.Fatalf("explain: %v", err)
		}
		defer rows.Close()
		var details []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				t.Fatal(err)
			}
			details = append(details, detail)
		}
		return strings.Join(details, " | ")
	}

	sentPlan := plan(sentSelect+` ORDER BY created_at DESC, id DESC LIMIT 21`, projHist, "alpha")
	if !strings.Contains(sentPlan, "idx_pigeonhole_sent") {
		t.Fatalf("sent plan does not use idx_pigeonhole_sent: %s", sentPlan)
	}
	if strings.Contains(strings.ToUpper(sentPlan), "TEMP B-TREE") {
		t.Fatalf("sent plan still sorts: %s", sentPlan)
	}

	historyPlan := plan(historySelect+` ORDER BY created_at DESC, id DESC LIMIT 21`, projHist, "charlie")
	if !strings.Contains(historyPlan, "idx_pigeonhole_acknowledged") {
		t.Fatalf("history plan does not use idx_pigeonhole_acknowledged: %s", historyPlan)
	}
	if strings.Contains(strings.ToUpper(historyPlan), "TEMP B-TREE") {
		t.Fatalf("history plan still sorts: %s", historyPlan)
	}

	convPlan := plan(conversationChildSelect, "msg-0000000000000000", 10)
	if !strings.Contains(convPlan, "idx_pigeonhole_reply") {
		t.Fatalf("conversation child plan does not use idx_pigeonhole_reply: %s", convPlan)
	}
	// The reply index must terminate the scan, not merely feed a sort.
	// A TEMP B-TREE here means SQLite read the parent's entire fan-out
	// before applying the remaining-budget LIMIT, so enumeration work
	// grows with fan-out even though the returned row count does not.
	if strings.Contains(strings.ToUpper(convPlan), "TEMP B-TREE") {
		t.Fatalf("conversation child enumeration sorts the whole fan-out before LIMIT: %s", convPlan)
	}

	checkPlan := plan(`SELECT id, sender, subject, created_at, reply_to, read_at
		FROM pigeonhole_messages
		WHERE project_id = ? AND recipient = ? AND acknowledged_at IS NULL
		ORDER BY created_at ASC, id ASC LIMIT 21`, projHist, "charlie")
	if !strings.Contains(checkPlan, "idx_pigeonhole_outstanding") {
		t.Fatalf("check plan no longer uses idx_pigeonhole_outstanding: %s", checkPlan)
	}
}

// TestConversationRejectsReversedDirection is the explicit reversal
// invariant: the pair may be the same and the row still wrong.
func TestConversationRejectsReversedDirection(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	root := msgID(60)
	insertRow(t, dm.SQLDB(), root, projHist, "alpha", "charlie", "root", 10, nil)
	// Same participant pair, same direction as the parent: not a reply.
	bad := msgID(61)
	insertRow(t, dm.SQLDB(), bad, projHist, "alpha", "charlie", "not a reply", 20, &root)
	_, err := s.Conversation(ConversationParams{MessageID: root, Address: "alpha"})
	if !IsCode(err, CodeMalformedHistory) {
		t.Fatalf("err = %v, want malformed_history", err)
	}
}

var _ = strconv.Itoa

// TestConversationExactBudgetBoundary pins the inclusive edge of the
// 10,000-node budget: 10,000 nodes traverse, 10,001 refuse.
func TestConversationExactBudgetBoundary(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)

	insertWide := func(rootID string, n, base int) {
		tx, err := dm.SQLDB().Begin()
		if err != nil {
			t.Fatal(err)
		}
		stmt, err := tx.Prepare(`INSERT INTO pigeonhole_messages
			(id, project_id, sender, recipient, subject, body, reply_to, idempotency_key, created_at)
			VALUES (?, ?, 'charlie', 'alpha', 'child', 'body', ?, ?, 20)`)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < n; i++ {
			id := msgID(base + i)
			if _, err := stmt.Exec(id, projHist, rootID, id); err != nil {
				t.Fatal(err)
			}
		}
		stmt.Close()
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}

	// Exactly 10,000 nodes: one root plus 9,999 children.
	exact := msgID(800_000)
	insertRow(t, dm.SQLDB(), exact, projHist, "alpha", "charlie", "exact", 10, nil)
	insertWide(exact, MaxConversationNodes-1, 900_000)
	page, err := s.Conversation(ConversationParams{MessageID: exact, Address: "alpha", Limit: 100})
	if err != nil {
		t.Fatalf("exactly %d nodes were refused: %v", MaxConversationNodes, err)
	}
	if page.Count != 100 || !page.Truncated {
		t.Fatalf("exact-budget page = %+v", page)
	}

	// One node over: refused, and no page is returned.
	over := msgID(801_000)
	insertRow(t, dm.SQLDB(), over, projHist, "alpha", "charlie", "over", 10, nil)
	insertWide(over, MaxConversationNodes, 920_000)
	page, err = s.Conversation(ConversationParams{MessageID: over, Address: "alpha", Limit: 100})
	if !IsCode(err, CodeHistoryTooLarge) {
		t.Fatalf("err = %v, want history_too_large", err)
	}
	if page != nil {
		t.Fatalf("a refused conversation returned a partial page: %+v", page)
	}
}

// TestConversationBudgetAcrossBranches proves the budget is global to the
// traversal, not per branch.
func TestConversationBudgetAcrossBranches(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	root := msgID(810_000)
	insertRow(t, dm.SQLDB(), root, projHist, "alpha", "charlie", "root", 10, nil)

	tx, err := dm.SQLDB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	childStmt, err := tx.Prepare(`INSERT INTO pigeonhole_messages
		(id, project_id, sender, recipient, subject, body, reply_to, idempotency_key, created_at)
		VALUES (?, ?, 'charlie', 'alpha', 'branch', 'body', ?, ?, 20)`)
	if err != nil {
		t.Fatal(err)
	}
	leafStmt, err := tx.Prepare(`INSERT INTO pigeonhole_messages
		(id, project_id, sender, recipient, subject, body, reply_to, idempotency_key, created_at)
		VALUES (?, ?, 'alpha', 'charlie', 'leaf', 'body', ?, ?, 30)`)
	if err != nil {
		t.Fatal(err)
	}
	var branches []string
	for b := 0; b < 3; b++ {
		id := msgID(811_000 + b)
		if _, err := childStmt.Exec(id, projHist, root, id); err != nil {
			t.Fatal(err)
		}
		branches = append(branches, id)
	}
	for b, branch := range branches {
		for i := 0; i < 4000; i++ {
			id := msgID(820_000 + b*10_000 + i)
			if _, err := leafStmt.Exec(id, projHist, branch, id); err != nil {
				t.Fatal(err)
			}
		}
	}
	childStmt.Close()
	leafStmt.Close()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	page, err := s.Conversation(ConversationParams{MessageID: root, Address: "alpha", Limit: 100})
	if !IsCode(err, CodeHistoryTooLarge) {
		t.Fatalf("err = %v, want history_too_large across branches", err)
	}
	if page != nil {
		t.Fatalf("a refused conversation returned a partial page: %+v", page)
	}
}

// TestConversationMalformedOutsideFirstPage proves a page is validated as
// a whole: a malformed descendant that would fall on a later page still
// refuses page one.
func TestConversationMalformedOutsideFirstPage(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	ids := buildChain(t, dm.SQLDB(), projHist, 60, 5000)
	// The last node breaks the reversal contract (same pair, same
	// direction as its parent).
	if _, err := dm.SQLDB().Exec(`UPDATE pigeonhole_messages
		SET sender = 'alpha', recipient = 'charlie'
		WHERE id = ?`, ids[len(ids)-1]); err != nil {
		t.Fatal(err)
	}
	// Even with a page of 10, the malformed row (depth 59) is validated
	// and page one is refused rather than partially exposed.
	page, err := s.Conversation(ConversationParams{
		MessageID: ids[0], Address: "alpha", Limit: 10,
	})
	if !IsCode(err, CodeMalformedHistory) {
		t.Fatalf("err = %v, want malformed_history", err)
	}
	if page != nil {
		t.Fatalf("a malformed thread returned a partial page: %+v", page)
	}
}
