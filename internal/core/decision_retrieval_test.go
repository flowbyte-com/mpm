package internal

// C1 acceptance fixtures (design revision 003) executed against a disposable
// test database. Fixture IDs mirror the approved acceptance contract.

import (
	"strings"
	"testing"
)

const c1FixtureToken = "c1qzxhv"

func c1InsertDecision(t *testing.T, dm *DatabaseManager, id, content, tags, metadata string, created int64) {
	t.Helper()
	mustExec(t, dm, `INSERT INTO memories (id, collection, content, tags, metadata, created_at, weight, reinforcement_count) VALUES (?, 'decisions', ?, ?, ?, ?, 1, 0)`,
		id, content, tags, metadata, created)
}

func c1Tags(parts ...string) string {
	return `["` + strings.Join(parts, `","`) + `"]`
}

func c1IDs(rows []map[string]interface{}) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		if id, ok := r["id"].(string); ok {
			out = append(out, id)
		}
	}
	return out
}

// C1-02: a stronger lexical predecessor must not displace its replacement.
func TestC1_02_WithinFamilyAuthority(t *testing.T) {
	dm := NewTestDM(t)
	old := "C1-B-strong-old"
	cur := "C1-B-current"
	c1InsertDecision(t, dm, old, c1FixtureToken+" "+c1FixtureToken+" "+c1FixtureToken,
		c1Tags("superseded", "superseded-by:"+cur),
		`{"superseded":true,"superseded_by":"`+cur+`"}`, 1000)
	c1InsertDecision(t, dm, cur, c1FixtureToken+" current rule",
		c1Tags("active"), `{"status":"active"}`, 1001)
	res, err := dm.QueryDecisionsWithStatus(c1FixtureToken, "all", 2)
	if err != nil {
		t.Fatal(err)
	}
	ids := c1IDs(res.Rows)
	if len(ids) != 2 || ids[0] != cur || ids[1] != old {
		t.Fatalf("C1-02 order = %v, want [%s %s]", ids, cur, old)
	}
	if res.Rows[0]["status"] != "active" || res.Rows[1]["status"] != "superseded" {
		t.Fatalf("C1-02 status fields = %v %v", res.Rows[0]["status"], res.Rows[1]["status"])
	}
}

// C1-07: relevance, not status, governs unrelated families.
func TestC1_07_BetweenFamilyRelevance(t *testing.T) {
	dm := NewTestDM(t)
	hist := "C1-E-historical"
	active := "C1-E-active"
	c1InsertDecision(t, dm, hist, c1FixtureToken+" "+c1FixtureToken+" "+c1FixtureToken,
		c1Tags("superseded"), `{"superseded":true}`, 1000)
	c1InsertDecision(t, dm, active, c1FixtureToken+" unrelated current",
		c1Tags("active"), `{"status":"active"}`, 1001)
	res, err := dm.QueryDecisionsWithStatus(c1FixtureToken, "all", 2)
	if err != nil {
		t.Fatal(err)
	}
	ids := c1IDs(res.Rows)
	if len(ids) != 2 || ids[0] != hist || ids[1] != active {
		t.Fatalf("C1-07 order = %v, want [%s %s]", ids, hist, active)
	}
}

// C1-04/05/C1-21: replacement with no query terms is found through a
// superseded seed and returned by a current-only query with limit=1.
func TestC1_21_ActiveOnlyReplacementDiscovery(t *testing.T) {
	dm := NewTestDM(t)
	old := "C1-D-old"
	cur := "C1-D-current"
	c1InsertDecision(t, dm, old, c1FixtureToken+" old rule",
		c1Tags("superseded", "superseded-by:"+cur),
		`{"superseded":true,"superseded_by":"`+cur+`"}`, 1000)
	c1InsertDecision(t, dm, cur, "replacement has no matching terms at all",
		c1Tags("active"), `{"status":"active"}`, 1001)
	res, err := dm.QueryDecisionsWithStatus(c1FixtureToken, "active", 1)
	if err != nil {
		t.Fatal(err)
	}
	ids := c1IDs(res.Rows)
	if len(ids) != 1 || ids[0] != cur {
		t.Fatalf("C1-21 ids = %v, want [%s]", ids, cur)
	}
	if res.Rows[0]["status"] != "active" || res.Rows[0]["relevance_source"] != "supersession_inherited" {
		t.Fatalf("C1-21 metadata = %v", res.Rows[0])
	}
	paths, _ := res.Rows[0]["supersession_paths"].([]string)
	if len(paths) != 1 || paths[0] != old {
		t.Fatalf("C1-21 paths = %v, want [%s]", paths, old)
	}
	all, err := dm.QueryDecisionsWithStatus(c1FixtureToken, "all", 2)
	if err != nil {
		t.Fatal(err)
	}
	if ids := c1IDs(all.Rows); len(ids) < 2 || ids[0] != cur || ids[1] != old {
		t.Fatalf("C1-04 status=all order = %v", ids)
	}
	hist, err := dm.QueryDecisionsWithStatus(c1FixtureToken, "superseded", 2)
	if err != nil {
		t.Fatal(err)
	}
	if ids := c1IDs(hist.Rows); len(ids) != 1 || ids[0] != old {
		t.Fatalf("C1-10 historical-only ids = %v", ids)
	}
}

// C1-23: multiple predecessors do not inflate family relevance.
func TestC1_23_NoCumulativeFamilyRelevance(t *testing.T) {
	dm := NewTestDM(t)
	cur := "C1-current"
	c1InsertDecision(t, dm, "C1-p1", c1FixtureToken+" p1",
		c1Tags("superseded", "superseded-by:"+cur), `{"superseded":true,"superseded_by":"`+cur+`"}`, 1000)
	c1InsertDecision(t, dm, "C1-p2", c1FixtureToken+" p2",
		c1Tags("superseded", "superseded-by:"+cur), `{"superseded":true,"superseded_by":"`+cur+`"}`, 1001)
	c1InsertDecision(t, dm, cur, c1FixtureToken+" current", c1Tags("active"), `{"status":"active"}`, 1002)
	other := "C1-other"
	c1InsertDecision(t, dm, other, c1FixtureToken+" unrelated", c1Tags("active"), `{"status":"active"}`, 1003)
	res, err := dm.QueryDecisionsWithStatus(c1FixtureToken, "all", 3)
	if err != nil {
		t.Fatal(err)
	}
	ids := c1IDs(res.Rows)
	if len(ids) != 3 || ids[0] != cur {
		t.Fatalf("C1-23 order = %v, want current first", ids)
	}
	paths, _ := res.Rows[0]["supersession_paths"].([]string)
	if len(paths) > 3 {
		t.Fatalf("C1-23 paths not bounded: %v", paths)
	}
}

// C1-13 and C1-12: legacy status and explicit invalid-status failure.
func TestC1_13_15_StatusContract(t *testing.T) {
	dm := NewTestDM(t)
	c1InsertDecision(t, dm, "C1-absent", c1FixtureToken+" absent", c1Tags("old"), `{}`, 1000)
	c1InsertDecision(t, dm, "C1-legacy", c1FixtureToken+" legacy", c1Tags("old"), `{"status":"confirmed"}`, 1001)
	res, err := dm.QueryDecisionsWithStatus(c1FixtureToken, "all", 2)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]map[string]interface{}{}
	for _, row := range res.Rows {
		if id, ok := row["id"].(string); ok {
			byID[id] = row
		}
	}
	if byID["C1-absent"] == nil || byID["C1-absent"]["status"] != "active" || byID["C1-absent"]["status_source"] != "absent" {
		t.Fatalf("C1-B1 absent status must be active/absent: %v", byID["C1-absent"])
	}
	if byID["C1-legacy"] == nil || byID["C1-legacy"]["status"] != "legacy" || byID["C1-legacy"]["status_source"] != "metadata" {
		t.Fatalf("C1-13 genuine legacy row = %v", byID["C1-legacy"])
	}
	active, err := dm.QueryDecisionsWithStatus(c1FixtureToken, "active", 2)
	if err != nil {
		t.Fatal(err)
	}
	if ids := c1IDs(active.Rows); len(ids) != 1 || ids[0] != "C1-absent" {
		t.Fatalf("C1-B1 active ids = %v, want [C1-absent]", ids)
	}
	if _, err := dm.QueryDecisionsWithStatus(c1FixtureToken, "confirmed", 2); err == nil {
		t.Fatal("C1-12: unsupported status must fail explicitly")
	}
}

// C1-25/C1-26: hybrid expansion before top-K and mixed ordering.
func TestC1_25_HybridReplacementBeforeTopK(t *testing.T) {
	dm := NewTestDM(t)
	old := "C1-H-old"
	cur := "C1-H-current"
	c1InsertDecision(t, dm, old, c1FixtureToken+" "+c1FixtureToken+" old",
		c1Tags("superseded", "superseded-by:"+cur), `{"superseded":true,"superseded_by":"`+cur+`"}`, 1000)
	c1InsertDecision(t, dm, cur, "no matching terms in this replacement",
		c1Tags("active"), `{"status":"active"}`, 1001)
	hits, err := dm.HybridSearchMemories(c1FixtureToken, "", 1, "local")
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 {
		t.Fatal("C1-25: no hybrid hits")
	}
	if hits[0]["id"] != cur {
		t.Fatalf("C1-25 top hit = %v, want %s", hits[0]["id"], cur)
	}
	if hits[0]["status"] != "active" || hits[0]["relevance_source"] != "supersession_inherited" {
		t.Fatalf("C1-25 metadata = %v", hits[0])
	}
}

// C1-18/C1-20: non-decision responses are unchanged.
func TestC1_18_NonDecisionResponseCompatibility(t *testing.T) {
	dm := NewTestDM(t)
	mustExec(t, dm, `INSERT INTO memories (id, collection, content, tags, metadata, created_at, weight, reinforcement_count) VALUES (?, 'memory', ?, '[]', '{}', ?, 1, 0)`,
		"C1-memory", c1FixtureToken+" ordinary memory", 1000)
	res, err := dm.QueryDecisionsWithStatus(c1FixtureToken, "all", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rows) != 0 {
		t.Fatalf("C1-18: decision query returned non-decision rows: %v", res.Rows)
	}
	hits, err := dm.HybridSearchMemories(c1FixtureToken, "memory", 2, "local")
	if err != nil || len(hits) == 0 {
		t.Fatalf("C1-18: ordinary memory search broken: %v %v", hits, err)
	}
	for _, k := range []string{"status", "status_source", "current_replacement", "relevance_source"} {
		if _, ok := hits[0][k].(string); ok {
			t.Fatalf("C1-18: non-decision row gained %s", k)
		}
	}
}
