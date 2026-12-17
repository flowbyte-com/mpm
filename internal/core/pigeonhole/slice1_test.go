package pigeonhole

// slice1_test.go — issue #306 slice 1: newest-first inbox ordering, split
// read/ack counts, explicit states and filters, stable keyset pagination
// with concurrent arrivals, and bounded non-consuming peek previews.

import (
	"database/sql"
	"encoding/base64"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func i64p(v int64) *int64 { return &v }

// insertStateRow writes one disposable fixture row with exact timestamp
// and read/ack state so tests do not depend on the wall clock or on a
// long chain of lifecycle calls.
func insertStateRow(t *testing.T, db *sql.DB, id, project, sender, recipient, subject, body string,
	ref *string, createdAt int64, readAt, ackAt *int64) {
	t.Helper()
	var refArg interface{}
	if ref != nil {
		refArg = *ref
	}
	var readArg, readByArg interface{}
	if readAt != nil {
		readArg = *readAt
		readByArg = recipient
	}
	var ackArg, ackByArg interface{}
	if ackAt != nil {
		ackArg = *ackAt
		ackByArg = recipient
	}
	if _, err := db.Exec(`INSERT INTO pigeonhole_messages
		(id, project_id, sender, recipient, subject, body, reference,
		 idempotency_key, created_at, read_at, read_by, acknowledged_at, acknowledged_by)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, project, sender, recipient, subject, body, refArg,
		id, createdAt, readArg, readByArg, ackArg, ackByArg); err != nil {
		t.Fatalf("insert fixture %s: %v", id, err)
	}
}

func messageIDs(msgs []Envelope) []string {
	out := make([]string, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, m.ID)
	}
	return out
}

func TestCheckNewestFirstStatesAndSplitCounts(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	testProject(t, dm, projOther)
	db := dm.SQLDB()

	// Four combinations for recipient alpha in projHist.
	insertStateRow(t, db, msgID(1), projHist, "omega", "alpha", "unread unacked", "body", nil, 100, nil, nil)
	insertStateRow(t, db, msgID(2), projHist, "omega", "alpha", "read unacked", "body", nil, 200, i64p(201), nil)
	insertStateRow(t, db, msgID(3), projHist, "omega", "alpha", "unread acked", "body", nil, 300, nil, i64p(301))
	insertStateRow(t, db, msgID(4), projHist, "omega", "alpha", "read acked", "body", nil, 400, i64p(401), i64p(402))
	// Same address in another project and an overlapping address in the
	// same project must not contribute to this mailbox.
	insertStateRow(t, db, msgID(5), projOther, "omega", "alpha", "other project", "body", nil, 500, nil, nil)
	insertStateRow(t, db, msgID(6), projHist, "omega", "alpha-2", "other address", "body", nil, 600, nil, nil)

	before := rowSnapshot(t, db)

	page, err := s.Check(CheckParams{ProjectID: projHist, Address: "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	if page.State != CheckStateOutstanding {
		t.Fatalf("default state = %q", page.State)
	}
	if got, want := messageIDs(page.Messages), []string{msgID(2), msgID(1)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("default order = %v, want %v", got, want)
	}
	if page.Messages[0].ReadAt == nil || *page.Messages[0].ReadAt != 201 ||
		page.Messages[0].ReadBy == nil || *page.Messages[0].ReadBy != "alpha" {
		t.Fatalf("read attribution = %+v", page.Messages[0])
	}
	wantCounts := MailboxCounts{
		Total: 4, NewMail: 1, Outstanding: 2, Unread: 2,
		UnreadUnacknowledged: 1, ReadUnacknowledged: 1,
		UnreadAcknowledged: 1, ReadAcknowledged: 1,
	}
	if page.Counts != wantCounts {
		t.Fatalf("counts = %+v, want %+v", page.Counts, wantCounts)
	}

	// The accepted alias canonicalises to outstanding.
	alias, err := s.Check(CheckParams{ProjectID: projHist, Address: "alpha", State: "unacked"})
	if err != nil || alias.State != CheckStateOutstanding || alias.Count != 2 {
		t.Fatalf("unacked alias = %+v, %v", alias, err)
	}

	cases := []struct {
		state string
		ids   []string
	}{
		{CheckStateUnread, []string{msgID(3), msgID(1)}},
		{CheckStateUnreadUnacknowledged, []string{msgID(1)}},
		{CheckStateReadUnacknowledged, []string{msgID(2)}},
		{CheckStateUnreadAcknowledged, []string{msgID(3)}},
		{CheckStateReadAcknowledged, []string{msgID(4)}},
	}
	for _, tc := range cases {
		p, err := s.Check(CheckParams{ProjectID: projHist, Address: "alpha", State: tc.state})
		if err != nil {
			t.Fatalf("state %s: %v", tc.state, err)
		}
		if p.State != tc.state {
			t.Errorf("state %s echoed %q", tc.state, p.State)
		}
		if got := messageIDs(p.Messages); !reflect.DeepEqual(got, tc.ids) {
			t.Errorf("state %s ids = %v, want %v", tc.state, got, tc.ids)
		}
		if p.Counts != wantCounts {
			t.Errorf("state %s counts = %+v, want mailbox-wide %+v", tc.state, p.Counts, wantCounts)
		}
	}
	// The acknowledged combinations carry their stored attribution.
	acked, err := s.Check(CheckParams{ProjectID: projHist, Address: "alpha", State: CheckStateUnreadAcknowledged})
	if err != nil || len(acked.Messages) != 1 {
		t.Fatalf("unread acked = %+v, %v", acked, err)
	}
	if acked.Messages[0].ReadAt != nil || acked.Messages[0].AcknowledgedAt == nil ||
		*acked.Messages[0].AcknowledgedAt != 301 || acked.Messages[0].AcknowledgedBy == nil ||
		*acked.Messages[0].AcknowledgedBy != "alpha" {
		t.Fatalf("acknowledged attribution = %+v", acked.Messages[0])
	}
	readAcked, err := s.Check(CheckParams{ProjectID: projHist, Address: "alpha", State: CheckStateReadAcknowledged})
	if err != nil || len(readAcked.Messages) != 1 || readAcked.Messages[0].ReadBy == nil ||
		readAcked.Messages[0].AcknowledgedBy == nil {
		t.Fatalf("read acked = %+v, %v", readAcked, err)
	}

	// Overlapping scope and exact address remain distinct.
	otherAddr, err := s.Check(CheckParams{ProjectID: projHist, Address: "alpha-2"})
	if err != nil || otherAddr.Count != 1 || otherAddr.Counts.Total != 1 || otherAddr.Messages[0].ID != msgID(6) {
		t.Fatalf("overlapping address = %+v, %v", otherAddr, err)
	}
	otherProj, err := s.Check(CheckParams{ProjectID: projOther, Address: "alpha"})
	if err != nil || otherProj.Count != 1 || otherProj.Counts.Total != 1 || otherProj.Messages[0].ID != msgID(5) {
		t.Fatalf("overlapping project = %+v, %v", otherProj, err)
	}

	status, err := s.Address(projHist, "alpha")
	if err != nil || status.Outstanding != 2 || status.Counts != wantCounts {
		t.Fatalf("address counts = %+v, %v", status, err)
	}

	// Bad inputs are typed refusals.
	for _, p := range []CheckParams{
		{ProjectID: projHist, Address: "alpha", State: "bogus"},
		{ProjectID: projHist, Address: "alpha", Since: -1},
		{ProjectID: projHist, Address: "alpha", Sender: strings.Repeat("a", MaxAddressBytes+1)},
		{ProjectID: projHist, Address: "alpha", Subject: strings.Repeat("s", MaxSubjectBytes+1)},
		{ProjectID: projHist, Address: "alpha", Reference: strings.Repeat("r", MaxReferenceBytes+1)},
	} {
		if _, err := s.Check(p); !IsCode(err, CodeInvalid) {
			t.Errorf("invalid check %+v = %v, want invalid", p, err)
		}
	}

	// All read-only observation leaves every row byte-for-byte unchanged.
	if after := rowSnapshot(t, db); !reflect.DeepEqual(before, after) {
		t.Fatalf("check/address mutated state:\nbefore=%v\nafter=%v", before, after)
	}
}

func TestCheckFiltersAndEscaping(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	testProject(t, dm, projOther)
	db := dm.SQLDB()
	ref306 := "https://github.com/flowbyte-com/mpm/pull/306"
	ref311 := "https://github.com/flowbyte-com/mpm/pull/311"

	// Mixed senders, subjects, references, times and states.
	insertStateRow(t, db, msgID(1), projHist, "alpha", "charlie", "Review request: PR #306", "b", &ref306, 100, nil, nil)
	insertStateRow(t, db, msgID(2), projHist, "alpha-2", "charlie", "review follow-up", "b", &ref311, 200, nil, nil)
	insertStateRow(t, db, msgID(3), projHist, "alpha", "charlie", "Unrelated 100% done_ here", "b", nil, 300, i64p(301), nil)
	insertStateRow(t, db, msgID(4), projHist, "bravo", "charlie", "REVIEW REQUEST", "b", &ref306, 400, nil, i64p(401))
	insertStateRow(t, db, msgID(5), projHist, "alpha", "charlie", "other", "b", strPtr("ref_under_score"), 500, nil, nil)
	insertStateRow(t, db, msgID(6), projHist, "alpha", "bravo", "review request elsewhere", "b", &ref306, 600, nil, nil)
	insertStateRow(t, db, msgID(7), projOther, "alpha", "charlie", "review request other project", "b", &ref306, 700, nil, nil)

	check := func(p CheckParams) *CheckPage {
		t.Helper()
		if p.ProjectID == "" {
			p.ProjectID = projHist
		}
		if p.Address == "" {
			p.Address = "charlie"
		}
		page, err := s.Check(p)
		if err != nil {
			t.Fatalf("check %+v: %v", p, err)
		}
		return page
	}

	all := check(CheckParams{})
	if got, want := messageIDs(all.Messages), []string{msgID(5), msgID(3), msgID(2), msgID(1)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("all outstanding = %v, want %v", got, want)
	}
	if all.Counts.Total != 5 || all.Counts.UnreadAcknowledged != 1 || all.Counts.ReadAcknowledged != 0 {
		// charlie's mailbox in projHist has 4 outstanding + 1 acked-unread = 5.
		t.Fatalf("mailbox counts = %+v", all.Counts)
	}

	if got, want := messageIDs(check(CheckParams{Sender: "alpha"}).Messages), []string{msgID(5), msgID(3), msgID(1)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("sender filter = %v, want %v", got, want)
	}
	if got, want := messageIDs(check(CheckParams{Subject: "review"}).Messages), []string{msgID(2), msgID(1)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("subject substring = %v, want %v", got, want)
	}
	if p := check(CheckParams{Subject: "REVIEW", State: CheckStateUnreadAcknowledged}); len(p.Messages) != 1 || p.Messages[0].ID != msgID(4) {
		t.Fatalf("unread acked subject filter = %+v", p.Messages)
	}
	if p := check(CheckParams{Subject: "%"}); len(p.Messages) != 1 || p.Messages[0].ID != msgID(3) {
		t.Fatalf("literal %% filter = %v", messageIDs(p.Messages))
	}
	if p := check(CheckParams{Subject: "_"}); len(p.Messages) != 1 || p.Messages[0].ID != msgID(3) {
		t.Fatalf("literal _ filter = %v", messageIDs(p.Messages))
	}
	if p := check(CheckParams{Reference: ref306}); len(p.Messages) != 1 || p.Messages[0].ID != msgID(1) {
		t.Fatalf("exact reference filter = %v", messageIDs(p.Messages))
	}
	if p := check(CheckParams{Reference: "pull/306"}); len(p.Messages) != 0 {
		t.Fatalf("reference filter was not exact: %v", messageIDs(p.Messages))
	}
	if p := check(CheckParams{Reference: ref306, State: CheckStateUnreadAcknowledged}); len(p.Messages) != 1 || p.Messages[0].ID != msgID(4) {
		t.Fatalf("reference + state = %v", messageIDs(p.Messages))
	}
	if got, want := messageIDs(check(CheckParams{Since: 200}).Messages), []string{msgID(5), msgID(3), msgID(2)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("since inclusive 200 = %v, want %v", got, want)
	}
	if got, want := messageIDs(check(CheckParams{Since: 201}).Messages), []string{msgID(5), msgID(3)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("since inclusive 201 = %v, want %v", got, want)
	}
	if got, want := messageIDs(check(CheckParams{Sender: "alpha", Subject: "review", Since: 50}).Messages), []string{msgID(1)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("combined filters = %v, want %v", got, want)
	}
	// Counts stay mailbox-wide under every filter/state/limit.
	filtered := check(CheckParams{Sender: "alpha", Limit: 1})
	if filtered.Count != 1 || !filtered.Truncated || filtered.Counts != all.Counts {
		t.Fatalf("filtered counts/page = %+v", filtered)
	}
}

func TestCheckPaginationNewestFirstIdenticalTimestampsAndFullFinalPage(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	db := dm.SQLDB()

	// 25 identical timestamps: the id is the deterministic DESC tie-breaker.
	for i := 1; i <= 25; i++ {
		insertStateRow(t, db, msgID(i), projHist, "omega", "alpha", fmt.Sprintf("same second %d", i), "b", nil, 1000, nil, nil)
	}
	seen := make([]string, 0, 25)
	cursor := ""
	pages := 0
	for {
		page, err := s.Check(CheckParams{ProjectID: projHist, Address: "alpha", Limit: 10, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		seen = append(seen, messageIDs(page.Messages)...)
		pages++
		if !page.Truncated {
			if page.NextCursor != "" {
				t.Fatalf("untruncated page carried a cursor: %+v", page)
			}
			break
		}
		if page.NextCursor == "" {
			t.Fatal("truncated page carried no cursor")
		}
		// The check cursor is a versioned base64url
		// `check:v2:<created_at>:<id>` position.
		raw, err := base64.RawURLEncoding.DecodeString(page.NextCursor)
		if err != nil {
			t.Fatalf("cursor is not base64url: %v", err)
		}
		parts := strings.Split(string(raw), ":")
		last := page.Messages[len(page.Messages)-1]
		if len(parts) != 4 || parts[0] != "check" || parts[1] != "v2" ||
			parts[2] != "1000" || parts[3] != last.ID {
			t.Fatalf("cursor %q does not encode %+v", string(raw), last)
		}
		if len(page.NextCursor) > 128 {
			t.Fatalf("check cursor is %d bytes, want at most 128", len(page.NextCursor))
		}
		cursor = page.NextCursor
	}
	if pages != 3 || len(seen) != 25 {
		t.Fatalf("pages=%d seen=%d, want 3 and 25", pages, len(seen))
	}
	for i, id := range seen {
		want := msgID(25 - i)
		if id != want {
			t.Fatalf("seen[%d] = %s, want %s (strict descending id)", i, id, want)
		}
	}

	// Full final page: 20 rows in pages of 10 means page 2 is full and
	// untruncated with no cursor; an explicit cursor at its last row then
	// exhausts to an empty, untruncated page with no cursor.
	for i := 1; i <= 20; i++ {
		insertStateRow(t, db, msgID(100+i), projHist, "omega", "bravo", fmt.Sprintf("exact %d", i), "b", nil, int64(2000+i), nil, nil)
	}
	first, err := s.Check(CheckParams{ProjectID: projHist, Address: "bravo", Limit: 10})
	if err != nil || !first.Truncated || len(first.Messages) != 10 {
		t.Fatalf("exact page 1 = %+v, %v", first, err)
	}
	second, err := s.Check(CheckParams{ProjectID: projHist, Address: "bravo", Limit: 10, Cursor: first.NextCursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Messages) != 10 || second.Truncated || second.NextCursor != "" {
		t.Fatalf("full final page = %+v", second)
	}
	if second.Messages[0].ID != msgID(110) || second.Messages[9].ID != msgID(101) {
		t.Fatalf("full final page order = %v", messageIDs(second.Messages))
	}
	exhausted, err := s.Check(CheckParams{
		ProjectID: projHist, Address: "bravo", Limit: 10,
		Cursor: encodeCursor(second.Messages[9].CreatedAt, second.Messages[9].ID),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(exhausted.Messages) != 0 || exhausted.Truncated || exhausted.NextCursor != "" || exhausted.Count != 0 {
		t.Fatalf("exhausted cursor = %+v", exhausted)
	}
}

func TestCheckPaginationOver100AndConcurrentArrivalContract(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	db := dm.SQLDB()

	// Over 100 messages: default limit 20 walks 6 pages; explicit over-max
	// clamps to 100 and still reaches all 105 without loss or duplication.
	for i := 1; i <= 105; i++ {
		insertStateRow(t, db, msgID(i), projHist, "omega", "alpha", fmt.Sprintf("m %d", i), "b", nil, int64(1000+i), nil, nil)
	}
	walk := func(limit int) []string {
		t.Helper()
		var ids []string
		cursor := ""
		for pages := 0; ; pages++ {
			if pages > 110 {
				t.Fatal("pagination did not terminate")
			}
			p, err := s.Check(CheckParams{ProjectID: projHist, Address: "alpha", Limit: limit, Cursor: cursor})
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, messageIDs(p.Messages)...)
			if !p.Truncated {
				if p.NextCursor != "" {
					t.Fatalf("final page carried cursor: %+v", p)
				}
				break
			}
			cursor = p.NextCursor
		}
		return ids
	}
	defaultWalk := walk(0)
	if len(defaultWalk) != 105 || defaultWalk[0] != msgID(105) || defaultWalk[104] != msgID(1) {
		t.Fatalf("default walk len=%d first=%v last=%v", len(defaultWalk), defaultWalk[0], defaultWalk[len(defaultWalk)-1])
	}
	clamped := walk(1000)
	if !reflect.DeepEqual(clamped, defaultWalk) {
		t.Fatal("clamped 100-limit walk differed from default walk")
	}
	seen := map[string]bool{}
	for i, id := range defaultWalk {
		if seen[id] {
			t.Fatalf("duplicate %s", id)
		}
		seen[id] = true
		if want := msgID(105 - i); id != want {
			t.Fatalf("walk[%d]=%s want %s", i, id, want)
		}
	}

	// Concurrent-arrival contract on a clean mailbox with limit 2.
	for i := 1; i <= 6; i++ {
		insertStateRow(t, db, msgID(200+i), projHist, "omega", "bravo", fmt.Sprintf("base %d", i), "b", nil, int64(i*10), nil, nil)
	}
	p1, err := s.Check(CheckParams{ProjectID: projHist, Address: "bravo", Limit: 2})
	if err != nil || len(p1.Messages) != 2 || p1.Messages[0].ID != msgID(206) || p1.Messages[1].ID != msgID(205) {
		t.Fatalf("concurrent page1 = %+v, %v", p1, err)
	}
	// Arrivals committed after page 1 but before page 2:
	//   id 210 @100 and id 207 @50 sort BEFORE the cursor (50, 205):
	//     not retroactively inserted into this walk.
	//   id 200 @50 sorts AFTER the cursor: it may appear later in this walk.
	insertStateRow(t, db, msgID(210), projHist, "omega", "bravo", "arrival newer", "b", nil, 100, nil, nil)
	insertStateRow(t, db, msgID(207), projHist, "omega", "bravo", "arrival same-second newer id", "b", nil, 50, nil, nil)
	insertStateRow(t, db, msgID(200), projHist, "omega", "bravo", "arrival same-second older id", "b", nil, 50, nil, nil)

	var continuation []string
	cursor := p1.NextCursor
	for {
		p, err := s.Check(CheckParams{ProjectID: projHist, Address: "bravo", Limit: 2, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		continuation = append(continuation, messageIDs(p.Messages)...)
		if !p.Truncated {
			break
		}
		cursor = p.NextCursor
	}
	wantContinuation := []string{msgID(200), msgID(204), msgID(203), msgID(202), msgID(201)}
	if !reflect.DeepEqual(continuation, wantContinuation) {
		t.Fatalf("continuation = %v, want %v", continuation, wantContinuation)
	}
	walked := append(messageIDs(p1.Messages), continuation...)
	for _, id := range []string{msgID(210), msgID(207)} {
		for _, got := range walked {
			if got == id {
				t.Fatalf("arrival %s sorted before cursor was retroactively inserted: %v", id, walked)
			}
		}
	}
	for _, id := range []string{msgID(206), msgID(205), msgID(204), msgID(203), msgID(202), msgID(201)} {
		found := false
		for _, got := range walked {
			if got == id {
				found = true
			}
		}
		if !found {
			t.Fatalf("older eligible %s was omitted: %v", id, walked)
		}
	}

	// A fresh check discovers the concurrent arrivals, newest first.
	fresh, err := s.Check(CheckParams{ProjectID: projHist, Address: "bravo", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := messageIDs(fresh.Messages), []string{
		msgID(210), msgID(206), msgID(207), msgID(205), msgID(200),
		msgID(204), msgID(203), msgID(202), msgID(201),
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("fresh check after arrivals = %v, want %v", got, want)
	}
}

// TestCheckCursorUpgradeRejectsLegacyAscending walks the exact
// baseline-to-head cursor upgrade boundary. Baseline d377c34c issued the
// untagged ascending cursor base64url("1010:msg-000000000000000a") for the
// 25-message fixture below; head b5358c3e silently reinterpreted that cursor
// as a descending position, returning 9 already-seen rows with
// truncated:false and omitting the 15 unseen rows. The legacy cursor must
// now fail closed with restart guidance, and a fresh versioned walk must
// reach every row exactly once.
func TestCheckCursorUpgradeRejectsLegacyAscending(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	db := dm.SQLDB()

	for i := 1; i <= 25; i++ {
		insertStateRow(t, db, msgID(i), projHist, "omega", "delta",
			fmt.Sprintf("msg %d", i), "b", nil, int64(1000+i), nil, nil)
	}

	legacyRaw := "1010:" + msgID(10)
	legacyCursor := base64.RawURLEncoding.EncodeToString([]byte(legacyRaw))
	if legacyCursor != "MTAxMDptc2ctMDAwMDAwMDAwMDAwMDAwYQ" {
		t.Fatalf("legacy baseline cursor fixture drifted: %q", legacyCursor)
	}

	before := rowSnapshot(t, db)
	page, err := s.Check(CheckParams{
		ProjectID: projHist, Address: "delta", Limit: 10, Cursor: legacyCursor,
	})
	if page != nil || !IsCode(err, CodeInvalid) {
		t.Fatalf("legacy ascending cursor returned page %+v, err %v; want fail-closed invalid", page, err)
	}
	if !strings.Contains(err.Error(), "legacy unversioned check cursor") ||
		!strings.Contains(err.Error(), "restart from a fresh check without a cursor") {
		t.Fatalf("legacy cursor refusal lacks actionable restart guidance: %v", err)
	}
	// Any other well-formed legacy unversioned position is refused the same way.
	otherLegacy := base64.RawURLEncoding.EncodeToString([]byte("1001:" + msgID(1)))
	if page, err := s.Check(CheckParams{
		ProjectID: projHist, Address: "delta", Limit: 10, Cursor: otherLegacy,
	}); page != nil || !IsCode(err, CodeInvalid) ||
		!strings.Contains(err.Error(), "restart from a fresh check without a cursor") {
		t.Fatalf("other legacy cursor returned page %+v, err %v", page, err)
	}
	// Other operations' cursors remain operation-scoped and invalid for check.
	sentCursor := encodeListCursor(cursorSent, 1010, msgID(10))
	if page, err := s.Check(CheckParams{
		ProjectID: projHist, Address: "delta", Limit: 10, Cursor: sentCursor,
	}); page != nil || !IsCode(err, CodeInvalid) {
		t.Fatalf("sent cursor on check returned page %+v, err %v", page, err)
	}
	badVersion := base64.RawURLEncoding.EncodeToString([]byte("check:v3:1010:" + msgID(10)))
	if page, err := s.Check(CheckParams{
		ProjectID: projHist, Address: "delta", Limit: 10, Cursor: badVersion,
	}); page != nil || !IsCode(err, CodeInvalid) {
		t.Fatalf("unknown check cursor version returned page %+v, err %v", page, err)
	}

	// Restarting from a fresh check works: versioned cursors walk all 25
	// messages newest first with no repeats or omissions and stay well
	// inside the gateway's 128-byte opaque cursor bound.
	cursor := ""
	var got []string
	pages := 0
	for {
		if pages > 10 {
			t.Fatal("fresh versioned walk did not terminate")
		}
		p, err := s.Check(CheckParams{
			ProjectID: projHist, Address: "delta", Limit: 10, Cursor: cursor,
		})
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, messageIDs(p.Messages)...)
		pages++
		if !p.Truncated {
			if p.NextCursor != "" {
				t.Fatalf("final page carried cursor: %+v", p)
			}
			break
		}
		if len(p.NextCursor) > 128 {
			t.Fatalf("check cursor is %d bytes, want at most 128", len(p.NextCursor))
		}
		decoded, err := base64.RawURLEncoding.DecodeString(p.NextCursor)
		if err != nil || !strings.HasPrefix(string(decoded), "check:v2:") {
			t.Fatalf("check cursor %q is not a versioned check:v2 position", p.NextCursor)
		}
		cursor = p.NextCursor
	}
	if pages != 3 || len(got) != 25 {
		t.Fatalf("fresh walk pages=%d rows=%d, want 3 and 25", pages, len(got))
	}
	for i, id := range got {
		if want := msgID(25 - i); id != want {
			t.Fatalf("fresh walk[%d]=%s, want %s", i, id, want)
		}
	}

	// The refusal is pure observation: no row changed.
	if after := rowSnapshot(t, db); !reflect.DeepEqual(before, after) {
		t.Fatalf("check with legacy cursor mutated state:\nbefore=%v\nafter=%v", before, after)
	}
}

func TestPeekBoundedNonConsumingAndExactScope(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	testProject(t, dm, projOther)
	db := dm.SQLDB()

	// 10,000 ASCII bytes + 1,000 two-byte runes = 12,000 body bytes.
	body := strings.Repeat("a", 10000) + strings.Repeat("é", 1000)
	insertStateRow(t, db, msgID(1), projHist, "alpha", "charlie", "long body", body, strPtr("ref-1"), 100, nil, nil)
	insertStateRow(t, db, msgID(2), projHist, "alpha", "charlie", "short utf8", "héllo", nil, 200, nil, nil)
	insertStateRow(t, db, msgID(3), projHist, "alpha", "charlie", "reference only", "", strPtr("only-ref"), 300, nil, nil)
	insertStateRow(t, db, msgID(4), projOther, "alpha", "charlie", "other project", "secret", nil, 400, nil, nil)
	insertStateRow(t, db, msgID(5), projHist, "alpha", "charlie", "leading rune", "éé", nil, 500, nil, nil)

	before := rowSnapshot(t, db)

	// Default 1024-byte preview: bounded, UTF-8 safe, metadata only.
	res, err := s.Peek(PeekParams{ProjectID: projHist, Address: "charlie", MessageID: msgID(1)})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Success || res.ProjectID != projHist || res.Address != "charlie" ||
		res.Message.ID != msgID(1) || res.Message.Subject != "long body" ||
		res.Message.Reference == nil || *res.Message.Reference != "ref-1" ||
		res.Message.ReadAt != nil || res.Message.AcknowledgedAt != nil {
		t.Fatalf("peek metadata = %+v", res)
	}
	if res.BodyBytes != len(body) || res.PreviewBytes != DefaultPreviewBytes ||
		len(res.BodyPreview) != DefaultPreviewBytes || !res.BodyTruncated {
		t.Fatalf("default preview bounds = body=%d preview=%d len=%d truncated=%v",
			res.BodyBytes, res.PreviewBytes, len(res.BodyPreview), res.BodyTruncated)
	}
	if !utf8.ValidString(res.BodyPreview) || res.BodyPreview != body[:DefaultPreviewBytes] {
		t.Fatal("default preview is not the exact valid UTF-8 prefix")
	}

	// The sender is also a participant in the exact project/address scope.
	if senderPeek, err := s.Peek(PeekParams{ProjectID: projHist, Address: "alpha", MessageID: msgID(2)}); err != nil ||
		senderPeek.BodyPreview != "héllo" || senderPeek.BodyTruncated {
		t.Fatalf("sender peek = %+v, %v", senderPeek, err)
	}
	// A boundary inside a multi-byte rune truncates without splitting it.
	short, err := s.Peek(PeekParams{ProjectID: projHist, Address: "charlie", MessageID: msgID(2), MaxPreviewBytes: 4})
	if err != nil || short.PreviewBytes != 4 || short.BodyPreview != "hél" ||
		len(short.BodyPreview) > 4 || !utf8.ValidString(short.BodyPreview) || !short.BodyTruncated {
		t.Fatalf("utf8 boundary peek = %+v, %v", short, err)
	}
	tiny, err := s.Peek(PeekParams{ProjectID: projHist, Address: "charlie", MessageID: msgID(2), MaxPreviewBytes: 1})
	if err != nil || tiny.BodyPreview != "h" || tiny.PreviewBytes != 1 || !utf8.ValidString(tiny.BodyPreview) || !tiny.BodyTruncated {
		t.Fatalf("single-byte preview = %+v, %v", tiny, err)
	}
	subRune, err := s.Peek(PeekParams{ProjectID: projHist, Address: "charlie", MessageID: msgID(5), MaxPreviewBytes: 1})
	if err != nil || subRune.BodyPreview != "" || subRune.PreviewBytes != 0 || !utf8.ValidString(subRune.BodyPreview) || !subRune.BodyTruncated {
		t.Fatalf("sub-rune preview = %+v, %v", subRune, err)
	}
	// Over-maximum clamps to 8192 bytes.
	clamped, err := s.Peek(PeekParams{ProjectID: projHist, Address: "charlie", MessageID: msgID(1), MaxPreviewBytes: 100000})
	if err != nil || clamped.PreviewBytes != MaxPreviewBytes || len(clamped.BodyPreview) != MaxPreviewBytes || !clamped.BodyTruncated {
		t.Fatalf("clamped preview = %+v, %v", clamped, err)
	}
	// Small bodies and reference-only bodies are untruncated.
	if small, err := s.Peek(PeekParams{ProjectID: projHist, Address: "charlie", MessageID: msgID(2), MaxPreviewBytes: 100}); err != nil ||
		small.BodyPreview != "héllo" || small.BodyTruncated || small.BodyBytes != len("héllo") {
		t.Fatalf("small preview = %+v, %v", small, err)
	}
	if empty, err := s.Peek(PeekParams{ProjectID: projHist, Address: "charlie", MessageID: msgID(3)}); err != nil ||
		empty.BodyBytes != 0 || empty.PreviewBytes != 0 || empty.BodyPreview != "" || empty.BodyTruncated {
		t.Fatalf("reference-only preview = %+v, %v", empty, err)
	}

	// Exact project/address scope: wrong participant, wrong project and
	// non-participant addresses are not_found, never a partial leak.
	for _, p := range []PeekParams{
		{ProjectID: projHist, Address: "bravo", MessageID: msgID(1)},
		{ProjectID: projHist, Address: "alpha-2", MessageID: msgID(1)},
		{ProjectID: projOther, Address: "charlie", MessageID: msgID(1)},
		{ProjectID: projHist, Address: "charlie", MessageID: msgID(4)}, // row belongs to projOther
		{ProjectID: projHist, Address: "charlie", MessageID: msgID(999)},
	} {
		if _, err := s.Peek(p); !IsCode(err, CodeNotFound) {
			t.Errorf("out-of-scope peek %+v = %v, want not_found", p, err)
		}
	}
	for _, p := range []PeekParams{
		{ProjectID: "bad", Address: "charlie", MessageID: msgID(1)},
		{ProjectID: projHist, Address: "", MessageID: msgID(1)},
		{ProjectID: projHist, Address: "charlie", MessageID: "bad"},
		{ProjectID: projHist, Address: "charlie", MessageID: msgID(1), MaxPreviewBytes: -1},
	} {
		if _, err := s.Peek(p); !IsCode(err, CodeInvalid) {
			t.Errorf("invalid peek %+v = %v, want invalid", p, err)
		}
	}

	// Peek never consumes: every row is unchanged before explicit read/ack.
	if after := rowSnapshot(t, db); !reflect.DeepEqual(before, after) {
		t.Fatalf("peek mutated state:\nbefore=%v\nafter=%v", before, after)
	}

	// After an explicit read/ack, peek reports the attribution without
	// changing it.
	if _, err := s.Read(msgID(1), "charlie"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Ack(msgID(1), "charlie"); err != nil {
		t.Fatal(err)
	}
	afterRead := rowSnapshot(t, db)
	attributed, err := s.Peek(PeekParams{ProjectID: projHist, Address: "charlie", MessageID: msgID(1)})
	if err != nil || attributed.Message.ReadAt == nil || attributed.Message.AcknowledgedAt == nil ||
		attributed.Message.ReadBy == nil || *attributed.Message.ReadBy != "charlie" ||
		attributed.Message.AcknowledgedBy == nil || *attributed.Message.AcknowledgedBy != "charlie" {
		t.Fatalf("attributed peek = %+v, %v", attributed, err)
	}
	if after := rowSnapshot(t, db); !reflect.DeepEqual(afterRead, after) {
		t.Fatal("peek mutated attribution")
	}
}

// TestCheckNewestFirstUsesExistingOutstandingIndex proves slice 1 adds no
// schema: the partial outstanding index already supports the descending
// newest-first keyset walk.
func TestCheckNewestFirstUsesExistingOutstandingIndex(t *testing.T) {
	_, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	insertStateRow(t, dm.SQLDB(), msgID(1), projHist, "alpha", "delta", "s", "b", nil, 100, nil, nil)
	rows, err := dm.SQLDB().Query(`EXPLAIN QUERY PLAN
		SELECT id, sender, subject, created_at, reply_to, read_at, read_by,
			acknowledged_at, acknowledged_by
		FROM pigeonhole_messages
		WHERE project_id = ? AND recipient = ? AND acknowledged_at IS NULL
		ORDER BY created_at DESC, id DESC LIMIT 21`, projHist, "delta")
	if err != nil {
		t.Fatal(err)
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
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	plan := strings.Join(details, " | ")
	if !strings.Contains(plan, "idx_pigeonhole_outstanding") {
		t.Fatalf("newest-first check plan does not use idx_pigeonhole_outstanding: %s", plan)
	}
	if strings.Contains(strings.ToUpper(plan), "TEMP B-TREE") {
		t.Fatalf("newest-first check plan sorts the mailbox: %s", plan)
	}
}

func TestHintNewestThreeAndPreservedShape(t *testing.T) {
	s, dm, _ := histStore(t)
	testProject(t, dm, projHist)
	db := dm.SQLDB()
	for i := 1; i <= 5; i++ {
		insertStateRow(t, db, msgID(i), projHist, "omega", "alpha", fmt.Sprintf("hint %d", i), "SECRET BODY", nil, int64(i*10), nil, nil)
	}
	hint, err := s.Hint(projHist, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if !hint.Checked || hint.Unacknowledged != 5 || !hint.Truncated || len(hint.Messages) != MaxHintMessages {
		t.Fatalf("hint = %+v", hint)
	}
	got := messageIDs(hint.Messages)
	want := []string{msgID(5), msgID(4), msgID(3)}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("hint newest three = %v, want %v", got, want)
	}
	if strings.Contains(fmt.Sprintf("%+v", hint), "SECRET BODY") {
		t.Fatal("hint leaked a body")
	}
}
