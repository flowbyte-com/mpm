package internal

// MH-001C2 regression suite. All fixtures are disposable (NewTestDM).

import (
	"strings"
	"testing"
)

func c2InsertRow(t *testing.T, dm *DatabaseManager, id, collection, content, tags, metadata string, created int64, expires *int64) {
	t.Helper()
	if expires == nil {
		mustExec(t, dm, `INSERT INTO memories (id,collection,content,tags,metadata,created_at,weight,reinforcement_count) VALUES (?,?,?,?,?,?,1,0)`,
			id, collection, content, tags, metadata, created)
		return
	}
	mustExec(t, dm, `INSERT INTO memories (id,collection,content,tags,metadata,created_at,expires_at,weight,reinforcement_count) VALUES (?,?,?,?,?,?,?,1,0)`,
		id, collection, content, tags, metadata, created, *expires)
}

func c2MapIDs(rows []map[string]interface{}) []string {
	out := []string{}
	for _, r := range rows {
		out = append(out, r["id"].(string))
	}
	return out
}

func c2AssertIDs(t *testing.T, got, want []string) {
	t.Helper()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("ids=%v want=%v", got, want)
	}
}

func TestC2LexicalTokenANDParity(t *testing.T) {
	dm := NewTestDM(t)
	c2InsertRow(t, dm, "LX-far", "memories", "c2alpha intervening c2beta words", `[]`, `{}`, 1000, nil)
	c2InsertRow(t, dm, "LX-farD", "decisions", "c2alpha intervening c2beta words", `[]`, `{}`, 1001, nil)
	c2InsertRow(t, dm, "LX-farT", "theories", "c2alpha intervening c2beta words", `[]`, `{"status":"pending"}`, 1002, nil)
	c2InsertRow(t, dm, "LX-one", "decisions", "c2alpha only", `[]`, `{}`, 1003, nil)
	c2InsertRow(t, dm, "LX-other", "decisions", "c2beta first c2alpha second", `[]`, `{}`, 1004, nil)
	c2InsertRow(t, dm, "LX-phrase", "memories", "c2alpha c2beta", `[]`, `{}`, 1005, nil)
	c2InsertRow(t, dm, "LX-near", "memories", "c2alpha almost c2beta", `[]`, `{}`, 1006, nil)

	mem, err := dm.HybridSearchMemories("c2alpha c2beta", "memories", 20, "local")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"LX-far"} {
		found := false
		for _, id := range c2MapIDs(mem) {
			if id == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("memory token-AND missing %s: %v", want, c2MapIDs(mem))
		}
	}

	dec, err := dm.QueryDecisionsWithStatus("c2alpha c2beta", "all", 20)
	if err != nil {
		t.Fatal(err)
	}
	decIDs := c1IDs(dec.Rows)
	if len(decIDs) != 2 || !strings.Contains(strings.Join(decIDs, ","), "LX-other") || !strings.Contains(strings.Join(decIDs, ","), "LX-farD") {
		t.Fatalf("decision token-AND ids=%v want both non-adjacent rows", decIDs)
	}

	thy, err := dm.QueryTheories("c2alpha c2beta", 20)
	if err != nil {
		t.Fatal(err)
	}
	c2AssertIDs(t, c2MapIDs(thy), []string{"LX-farT"})
}

func TestC2LexicalSingleTermAndOrder(t *testing.T) {
	dm := NewTestDM(t)
	c2InsertRow(t, dm, "SO-one", "decisions", "c2alpha only", `[]`, `{}`, 1000, nil)
	c2InsertRow(t, dm, "SO-both", "decisions", "c2beta then c2alpha", `[]`, `{}`, 1001, nil)
	res, err := dm.QueryDecisionsWithStatus("c2alpha c2beta", "all", 10)
	if err != nil {
		t.Fatal(err)
	}
	c2AssertIDs(t, c1IDs(res.Rows), []string{"SO-both"})
	res, err = dm.QueryDecisionsWithStatus("c2beta c2alpha", "all", 10)
	if err != nil {
		t.Fatal(err)
	}
	c2AssertIDs(t, c1IDs(res.Rows), []string{"SO-both"})
}

func TestC2DeliberatePhrasePathUnchanged(t *testing.T) {
	dm := NewTestDM(t)
	c2InsertRow(t, dm, "PH-exact", "memories", "c2alpha c2beta", `[]`, `{}`, 1000, nil)
	c2InsertRow(t, dm, "PH-near", "memories", "c2alpha almost c2beta", `[]`, `{}`, 1001, nil)
	rows, err := dm.SearchMemories("c2alpha c2beta", "memories", false, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	c2AssertIDs(t, c2MapIDs(rows), []string{"PH-exact"})
}

func TestC2LexicalEscapingAndMalformed(t *testing.T) {
	dm := NewTestDM(t)
	c2InsertRow(t, dm, "ES-quote", "decisions", `c2quo"te c2beta`, `[]`, `{}`, 1000, nil)
	c2InsertRow(t, dm, "ES-punct", "decisions", "c2punct.c2under_score c2beta", `[]`, `{}`, 1001, nil)
	for _, q := range []string{"", "   "} {
		if _, err := dm.QueryDecisionsWithStatus(q, "all", 10); err == nil {
			t.Fatalf("empty query %q must be rejected by the existing contract", q)
		}
	}
	for _, q := range []string{"(((", "c2quo\"te c2beta"} {
		res, err := dm.QueryDecisionsWithStatus(q, "all", 10)
		if err != nil {
			t.Fatalf("malformed query %q errored: %v", q, err)
		}
		_ = res.Rows
	}
	res, err := dm.QueryDecisionsWithStatus("c2punct c2under score c2beta", "all", 10)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, id := range c1IDs(res.Rows) {
		if id == "ES-punct" {
			found = true
		}
	}
	if !found {
		t.Fatalf("punctuation tokenisation lost ES-punct: %v", c1IDs(res.Rows))
	}
}

func TestC2LexicalBoundsAndLifecycle(t *testing.T) {
	dm := NewTestDM(t)
	expired := int64(1)
	c2InsertRow(t, dm, "BD-expired", "decisions", "c2alpha c2beta", `[]`, `{}`, 1000, &expired)
	c2InsertRow(t, dm, "BD-live", "decisions", "c2alpha c2beta", `[]`, `{"status":"active"}`, 1001, nil)
	res, err := dm.QueryDecisionsWithStatus("c2alpha c2beta", "all", 10)
	if err != nil {
		t.Fatal(err)
	}
	c2AssertIDs(t, c1IDs(res.Rows), []string{"BD-live"})
	res, err = dm.QueryDecisionsWithStatus("c2alpha c2beta", "active", 10)
	if err != nil {
		t.Fatal(err)
	}
	c2AssertIDs(t, c1IDs(res.Rows), []string{"BD-live"})
	res, err = dm.QueryDecisionsWithStatus("c2alpha c2beta", "superseded", 10)
	if err != nil || len(res.Rows) != 0 {
		t.Fatalf("superseded filter rows=%v err=%v", res.Rows, err)
	}
}

func TestC2TheoryTagFilter(t *testing.T) {
	dm := NewTestDM(t)
	for i, tc := range []struct {
		id, tags, status string
	}{
		{"TG-a", `["c2tag-A"]`, "pending"},
		{"TG-b", `["c2tag-B"]`, "pending"},
		{"TG-untagged", `[]`, "pending"},
		{"TG-multi", `["c2tag-A","c2tag-B"]`, "proven"},
		{"TG-statusless", `["c2tag-A"]`, ""},
	} {
		meta := `{}`
		if tc.status != "" {
			meta = `{"status":"` + tc.status + `"}`
		}
		c2InsertRow(t, dm, tc.id, "theories", "thqz hypothesis", tc.tags, meta, int64(1000+i), nil)
	}
	all, err := dm.ListTheories(TheoryFilter{Status: "all", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 5 {
		t.Fatalf("no-filter rows=%d want 5", len(all))
	}
	filtered, err := dm.ListTheories(TheoryFilter{Status: "all", Tags: []string{"c2tag-A"}, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	c2AssertIDs(t, c2MapIDs(filtered), []string{"TG-statusless", "TG-multi", "TG-a"})
	filtered, err = dm.ListTheories(TheoryFilter{Status: "all", Tags: []string{"c2tag-A", "c2tag-B"}, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	c2AssertIDs(t, c2MapIDs(filtered), []string{"TG-statusless", "TG-multi", "TG-b", "TG-a"})
	filtered, err = dm.ListTheories(TheoryFilter{Status: "all", Tags: []string{"c2tag-none"}, Limit: 50})
	if err != nil || len(filtered) != 0 {
		t.Fatalf("non-matching tag rows=%v err=%v", filtered, err)
	}
}

func TestC2TheoryStatusVisibilityAndTransition(t *testing.T) {
	dm := NewTestDM(t)
	c2InsertRow(t, dm, "ST-pending", "theories", "stqz pending", `[]`, `{"status":"pending"}`, 1000, nil)
	c2InsertRow(t, dm, "ST-statusless", "theories", "stqz statusless", `[]`, `{}`, 1001, nil)
	rows, err := dm.QueryTheories("stqz", 10)
	if err != nil {
		t.Fatal(err)
	}
	statuses := map[string]string{}
	for _, r := range rows {
		statuses[r["id"].(string)] = r["status"].(string)
	}
	if statuses["ST-pending"] != "pending" || statuses["ST-statusless"] != "pending" {
		t.Fatalf("canonical status visibility=%v", statuses)
	}
	// Existing supported lifecycle transition remains intact.
	res, err := dm.ResolveTheory("ST-pending", "evidence", "proven")
	if err != nil {
		t.Fatal(err)
	}
	if res["status"] != "proven" {
		t.Fatalf("resolve response=%v", res)
	}
	list, err := dm.ListTheories(TheoryFilter{Status: "proven", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	c2AssertIDs(t, c2MapIDs(list), []string{"ST-pending"})
	// Statusless rows remain outside strict pending by the pinned health metric.
	pending, err := dm.ListTheories(TheoryFilter{Status: "pending", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range pending {
		if r["id"] == "ST-statusless" {
			t.Fatal("statusless theory must not inflate the pinned pending metric")
		}
	}
}
