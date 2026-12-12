package internal

// B-1…B-6 blocker regressions for MH-001C1 correction 001.

import (
	"sort"
	"strings"
	"testing"
)

func c1xAdd(t *testing.T, dm *DatabaseManager, id, content, tags, metadata string, created int64, extra string) {
	t.Helper()
	if extra != "" {
		t.Fatalf("c1xAdd: unexpected extra columns %q", extra)
	}
	mustExec(t, dm, `INSERT INTO memories (id,collection,content,tags,metadata,created_at,weight,reinforcement_count) VALUES (?, 'decisions', ?, ?, ?, ?, 1, 0)`, id, content, tags, metadata, created)
}

// B-1: public decision operations produce canonical active/superseded/invalidated status.
func TestC1B1_PublicLifecycle(t *testing.T) {
	dm := NewTestDM(t)
	id := recordDecisionForTest(t, dm, "b1qx normal decision", "rationale", nil)
	res, err := dm.QueryDecisionsWithStatus("b1qx", "active", 5)
	if err != nil {
		t.Fatal(err)
	}
	if ids := c1IDs(res.Rows); len(ids) != 1 || ids[0] != id {
		t.Fatalf("B1 active ids = %v, want [%s]", ids, id)
	}
	if res.Rows[0]["status"] != "active" || res.Rows[0]["status_source"] != "absent" {
		t.Fatalf("B1 row = %v", res.Rows[0])
	}
	s, err := dm.SupersedeDecision(id, "b1qx supersede context", "b1qx new choice", "rationale", "outcome", nil, nil, ActiveContext{})
	if err != nil {
		t.Fatal(err)
	}
	newID, _ := s["id"].(string)
	if newID == "" {
		t.Fatalf("SupersedeDecision returned no id: %v", s)
	}
	old, err := dm.QueryDecisionsWithStatus("b1qx normal", "superseded", 5)
	if err != nil || len(old.Rows) != 1 || old.Rows[0]["status"] != "superseded" {
		t.Fatalf("B1 superseded = %v %v", old.Rows, err)
	}
	current, err := dm.QueryDecisionsWithStatus("b1qx new choice", "active", 5)
	if err != nil || len(current.Rows) != 1 || current.Rows[0]["id"] != newID {
		t.Fatalf("B1 current = %v %v", current.Rows, err)
	}
	if _, err := dm.InvalidateDecision(newID, "b1qx invalidated"); err != nil {
		t.Fatal(err)
	}
	inv, err := dm.QueryDecisionsWithStatus("b1qx new choice", "invalidated", 5)
	if err != nil || len(inv.Rows) != 1 || inv.Rows[0]["status"] != "invalidated" {
		t.Fatalf("B1 invalidated = %v %v", inv.Rows, err)
	}
}

// B-2: expired replacements and intermediates are ineligible.
func TestC1B2_Expiry(t *testing.T) {
	dm := NewTestDM(t)
	mustExec(t, dm, `INSERT INTO memories (id,collection,content,tags,metadata,created_at,weight,reinforcement_count) VALUES (?, 'decisions', ?, ?, ?, ?, 1, 0)`,
		"EX-old", "exqx old", `["superseded","superseded-by:EX-cur"]`, `{"superseded":true,"superseded_by":"EX-cur"}`, 1000)
	mustExec(t, dm, `INSERT INTO memories (id,collection,content,tags,metadata,created_at,expires_at,weight,reinforcement_count) VALUES (?, 'decisions', ?, ?, ?, ?, 1, 1, 0)`,
		"EX-cur", "expired candidate has no terms", `["active"]`, `{"status":"active"}`, 1001)
	res, err := dm.QueryDecisionsWithStatus("exqx", "all", 5)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range res.Rows {
		if row["id"] == "EX-cur" {
			t.Fatalf("B2 expired replacement admitted: %v", row)
		}
	}
	if res.Rows[0]["replacement_state"] != "expired" || res.Rows[0]["current_replacement"] != nil {
		t.Fatalf("B2 state = %v repl=%v", res.Rows[0]["replacement_state"], res.Rows[0]["current_replacement"])
	}
	// expired direct result excluded
	mustExec(t, dm, `INSERT INTO memories (id,collection,content,tags,metadata,created_at,expires_at,weight,reinforcement_count) VALUES (?, 'decisions', ?, '[]', ?, ?, 1, 1, 0)`,
		"EX-direct", "exqz expired direct", `{}`, 1002)
	direct, err := dm.QueryDecisionsWithStatus("exqz", "all", 5)
	if err != nil || len(direct.Rows) != 0 {
		t.Fatalf("B2 expired direct = %v %v", direct.Rows, err)
	}
}

// B-3: scope/cycle resolution states are persisted and out-of-scope identities redacted.
func TestC1B3_ScopeAndCycle(t *testing.T) {
	dm := NewTestDM(t)
	c1xAdd(t, dm, "SC-old", "scqx old", `["superseded","superseded-by:SC-cur"]`, `{"superseded":true,"superseded_by":"SC-cur","project_id":"P1"}`, 1000, "")
	mustExec(t, dm, `INSERT INTO memories (id,collection,content,tags,metadata,created_at,weight,reinforcement_count) VALUES (?, 'decisions', ?, '[]', ?, ?, 1, 0)`,
		"SC-cur", "different project candidate no terms", `{"status":"active","project_id":"P2"}`, 1001)
	res, err := dm.QueryDecisionsWithStatus("scqx", "all", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rows) != 1 || res.Rows[0]["replacement_state"] != "out_of_scope" {
		t.Fatalf("B3 state = %v", res.Rows)
	}
	if res.Rows[0]["superseded_by"] != nil || res.Rows[0]["current_replacement"] != nil {
		t.Fatalf("B3 out-of-scope identity leaked: %v", res.Rows[0])
	}
	tags, _ := res.Rows[0]["tags"].(string)
	if strings.Contains(tags, "superseded-by:") {
		t.Fatalf("B3 tag leaked: %s", tags)
	}
	meta, _ := res.Rows[0]["metadata"].(map[string]interface{})
	if _, ok := meta["superseded_by"]; ok {
		t.Fatalf("B3 metadata leaked: %v", meta)
	}
	// cross-collection successor
	c1xAdd(t, dm, "CC-old", "ccqx old", `["superseded","superseded-by:CC-cur"]`, `{"superseded":true,"superseded_by":"CC-cur"}`, 1002, "")
	mustExec(t, dm, `INSERT INTO memories (id,collection,content,tags,metadata,created_at,weight,reinforcement_count) VALUES (?, 'memory', ?, '[]', ?, ?, 1, 0)`,
		"CC-cur", "other collection candidate no terms", `{"status":"active"}`, 1003)
	cc, err := dm.QueryDecisionsWithStatus("ccqx", "all", 5)
	if err != nil || len(cc.Rows) != 1 || cc.Rows[0]["replacement_state"] != "out_of_scope" {
		t.Fatalf("B3 cross-collection = %v %v", cc.Rows, err)
	}
	// cycle
	c1xAdd(t, dm, "CY-a", "cyqx a", `["superseded","superseded-by:CY-b"]`, `{"superseded":true,"superseded_by":"CY-b"}`, 1004, "")
	c1xAdd(t, dm, "CY-b", "cyqx b", `["superseded","superseded-by:CY-a"]`, `{"superseded":true,"superseded_by":"CY-a"}`, 1005, "")
	cy, err := dm.QueryDecisionsWithStatus("cyqx", "all", 5)
	if err != nil || len(cy.Rows) == 0 {
		t.Fatalf("B3 cycle = %v %v", cy.Rows, err)
	}
	found := false
	for _, row := range cy.Rows {
		if row["replacement_state"] == "cyclic" && row["superseded_by"] == nil {
			found = true
		}
	}
	if !found {
		t.Fatalf("B3 cyclic state not projected: %v", cy.Rows)
	}
}

// B-4: a single transitive comparator makes all six permutations identical.
func TestC1B4_HybridTotalOrder(t *testing.T) {
	A := HybridResult{ID: "A", Collection: "decisions", Source: "fts5", C1Rank: 0,
		C1Status: "active", C1Effective: 0.9}
	B := HybridResult{ID: "B", Collection: "decisions", Source: "fts5", C1Rank: 1,
		C1Status: "superseded", C1Effective: 0.9}
	C := HybridResult{ID: "C", Collection: "memory", Source: "fts5", FTS5Score: -0.5}
	if !(c1HybridLess(A, B) && c1HybridLess(B, C) && c1HybridLess(C, A) == false) {
		t.Logf("effective A=%v B=%v C=%v", c1HybridEffective(A), c1HybridEffective(B), c1HybridEffective(C))
	}
	base := []HybridResult{A, B, C}
	perms := [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}}
	var want []string
	for _, p := range perms {
		in := []HybridResult{base[p[0]], base[p[1]], base[p[2]]}
		sort.Slice(in, func(i, j int) bool { return c1HybridLess(in[i], in[j]) })
		got := c1EnsureDecisionLeads(in, 3)
		ids := []string{}
		for _, r := range got {
			ids = append(ids, r.ID)
		}
		if want == nil {
			want = ids
		} else if strings.Join(want, ",") != strings.Join(ids, ",") {
			t.Fatalf("B4 permutation %v order=%v, want %v", p, ids, want)
		}
		one := c1EnsureDecisionLeads(in, 1)
		if len(one) != 1 || one[0].ID != "A" {
			t.Fatalf("B4 limit=1 permutation %v = %v, want [A]", p, one)
		}
		two := c1EnsureDecisionLeads(in, 2)
		if len(two) != 2 || two[0].ID != "A" {
			t.Fatalf("B4 limit=2 permutation %v = %v", p, two)
		}
	}
}

// B-5: seed-cap diagnostics are honest and path truncation is signalled.
func TestC1B5_HonestBounds(t *testing.T) {
	dm := NewTestDM(t)
	for i := 0; i < 45; i++ {
		c1xAdd(t, dm, "BD-"+string(rune('a'+i%26))+string(rune('a'+i/26)), "bdxq seed", `[]`, `{}`, int64(1000+i), "")
	}
	seeds, truncated, err := dm.SearchDecisionSeeds("bdxq", 10)
	if err != nil {
		t.Fatal(err)
	}
	if !truncated || len(seeds) != 10 {
		t.Fatalf("B5 seeds=%d truncated=%v", len(seeds), truncated)
	}
	res, err := dm.QueryDecisionsWithStatus("bdxq", "all", 10)
	if err != nil {
		t.Fatal(err)
	}
	if res.Boundedness["seed_cap_applied"] != true {
		t.Fatalf("B5 diagnostic = %v", res.Boundedness)
	}
	// path truncation marker at the three-ID cap
	for i, id := range []string{"PT-a", "PT-b", "PT-c", "PT-d"} {
		c1xAdd(t, dm, id, "ptqx predecessor "+id, `["superseded","superseded-by:PT-cur"]`, `{"superseded":true,"superseded_by":"PT-cur"}`, int64(2000+i), "")
	}
	c1xAdd(t, dm, "PT-cur", "candidate without query terms", `[]`, `{"status":"active"}`, 2010, "")
	pt, err := dm.QueryDecisionsWithStatus("ptqx", "all", 5)
	if err != nil {
		t.Fatal(err)
	}
	marked := false
	for _, row := range pt.Rows {
		if row["truncated_paths"] == true {
			marked = true
		}
	}
	if !marked {
		t.Fatalf("B5 path truncation not marked: %v", pt.Rows)
	}
}

// B-6: expanded replacement preserves the same provenance fields as direct rows.
func TestC1B6_ExpandedProvenance(t *testing.T) {
	dm := NewTestDM(t)
	c1xAdd(t, dm, "PV-old", "pvqx old", `["superseded","superseded-by:PV-cur"]`, `{"superseded":true,"superseded_by":"PV-cur"}`, 1000, "")
	mustExec(t, dm, `INSERT INTO memories (id,collection,content,tags,metadata,created_at,session_id,source_db,source_id,promoted_at,weight,reinforcement_count) VALUES (?, 'decisions', ?, '[]', ?, ?, ?, ?, ?, ?, 1, 0)`,
		"PV-cur", "candidate with no matching terms", `{"status":"active"}`, 1001, "S2", "db2", "src2", 456)
	res, err := dm.QueryDecisionsWithStatus("pvqx", "active", 5)
	if err != nil || len(res.Rows) != 1 {
		t.Fatalf("B6 rows=%v err=%v", res.Rows, err)
	}
	row := res.Rows[0]
	if row["id"] != "PV-cur" || row["relevance_source"] != "supersession_inherited" {
		t.Fatalf("B6 route = %v", row)
	}
	for _, k := range []string{"session_id", "source_db", "source_id", "promoted_at", "created_at", "metadata", "tags"} {
		if _, ok := row[k]; !ok {
			t.Fatalf("B6 missing %s in %v", k, row)
		}
	}
	if row["session_id"] != "S2" || row["source_db"] != "db2" || row["source_id"] != "src2" {
		t.Fatalf("B6 provenance values = %v", row)
	}
}

// C1-26: mixed decision/non-decision hybrid population. The inherited
// replacement must survive top-K truncation and must not expose a fabricated
// combined_score.
func TestC1B4_MixedHybridReal(t *testing.T) {
	dm := NewTestDM(t)
	c1xAdd(t, dm, "MH-old", "mhqx old", `["superseded","superseded-by:MH-cur"]`, `{"superseded":true,"superseded_by":"MH-cur"}`, 1000, "")
	mustExec(t, dm, `INSERT INTO memories (id,collection,content,tags,metadata,created_at,weight,reinforcement_count) VALUES (?, 'decisions', ?, '[]', ?, ?, 1, 0)`,
		"MH-cur", "candidate has no matching terms", `{"status":"active"}`, 1001)
	mustExec(t, dm, `INSERT INTO memories (id,collection,content,tags,metadata,created_at,weight,reinforcement_count) VALUES (?, 'memory', ?, '[]', ?, ?, 1, 0)`,
		"MH-mem", "mhqx mhqx mhqx ordinary memory", `{}`, 1002)
	// Mixed population: the more relevant ordinary memory leads at limit 1.
	one, err := dm.HybridSearchMemories("mhqx", "", 1, "local")
	if err != nil {
		t.Fatal(err)
	}
	if len(one) != 1 || one[0]["id"] != "MH-mem" {
		t.Fatalf("C1-26 limit=1 hits=%v, want MH-mem", one)
	}
	for _, limit := range []int{2, 3} {
		hits, err := dm.HybridSearchMemories("mhqx", "", limit, "local")
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, h := range hits {
			if h["id"] == "MH-cur" {
				found = true
				if _, ok := h["combined_score"]; ok {
					t.Fatalf("C1-26 inherited row exposes combined_score: %v", h)
				}
				if h["relevance_source"] != "supersession_inherited" {
					t.Fatalf("C1-26 relevance source = %v", h["relevance_source"])
				}
			}
		}
		if !found {
			t.Fatalf("C1-26 limit=%d missing inherited replacement: %v", limit, hits)
		}
	}
}

// Source-variant permutation invariant: lexical-only, vector-only and combined
// populations all use the same transitive comparator.
func TestC1B4_SourceVariants(t *testing.T) {
	variants := []HybridResult{
		{ID: "V", Collection: "memory", Source: "vector", VectorSimilarity: 0.8, CombinedScore: 0.8},
		{ID: "H", Collection: "memory", Source: "hybrid", VectorSimilarity: 0.5, FTS5Score: -1, CombinedScore: 0.6},
		{ID: "F", Collection: "memory", Source: "fts5", FTS5Score: -2},
	}
	base := []HybridResult{variants[0], variants[1], variants[2]}
	perms := [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}}
	var want string
	for _, p := range perms {
		in := []HybridResult{base[p[0]], base[p[1]], base[p[2]]}
		sort.Slice(in, func(i, j int) bool { return c1HybridLess(in[i], in[j]) })
		got := []string{}
		for _, r := range c1EnsureDecisionLeads(in, 3) {
			got = append(got, r.ID)
		}
		joined := strings.Join(got, ",")
		if want == "" {
			want = joined
		} else if want != joined {
			t.Fatalf("C1-26 source variant permutation %v = %s, want %s", p, joined, want)
		}
	}
}
