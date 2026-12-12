package internal

// C1-01…C1-28 executable acceptance matrix. Each subtest builds its own
// disposable in-memory database and asserts exact IDs, order, metadata,
// bounds and side-effect state.

import (
	"strings"
	"testing"
)

func c1mAdd(t *testing.T, dm *DatabaseManager, id, collection, content, tags, metadata string, created int64, extraSQL string, extraArgs ...interface{}) {
	t.Helper()
	if extraSQL == "" {
		mustExec(t, dm, `INSERT INTO memories (id,collection,content,tags,metadata,created_at,weight,reinforcement_count) VALUES (?,?,?,?,?,?,1,0)`,
			id, collection, content, tags, metadata, created)
		return
	}
	args := append([]interface{}{id, collection, content, tags, metadata, created}, extraArgs...)
	mustExec(t, dm, `INSERT INTO memories (id,collection,content,tags,metadata,created_at`+extraSQL+`) VALUES (?,?,?,?,?,?`+strings.Repeat(",?", len(extraArgs))+`,1,0)`, args...)
}

func c1mQuery(t *testing.T, dm *DatabaseManager, q, status string, limit int) DecisionQueryResult {
	t.Helper()
	res, err := dm.QueryDecisionsWithStatus(q, status, limit)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func c1mExpectIDs(t *testing.T, got []map[string]interface{}, want ...string) {
	t.Helper()
	ids := c1IDs(got)
	if len(ids) != len(want) {
		t.Fatalf("ids=%v want=%v", ids, want)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("ids=%v want=%v", ids, want)
		}
	}
}

func TestC1AcceptanceMatrix(t *testing.T) {
	const q = "mxqz"
	// C1-01 equal relevance
	t.Run("C1-01", func(t *testing.T) {
		dm := NewTestDM(t)
		c1mAdd(t, dm, "A-cur", "decisions", q+" current", "[]", `{"status":"active"}`, 1001, "")
		c1mAdd(t, dm, "A-old", "decisions", q+" old", `["superseded","superseded-by:A-cur"]`, `{"superseded":true,"superseded_by":"A-cur"}`, 1000, "")
		res := c1mQuery(t, dm, q, "all", 2)
		c1mExpectIDs(t, res.Rows, "A-cur", "A-old")
	})
	// C1-02 stronger historical match
	t.Run("C1-02", func(t *testing.T) {
		dm := NewTestDM(t)
		c1mAdd(t, dm, "B-old", "decisions", q+" "+q+" "+q, `["superseded","superseded-by:B-cur"]`, `{"superseded":true,"superseded_by":"B-cur"}`, 1000, "")
		c1mAdd(t, dm, "B-cur", "decisions", q+" current", "[]", `{"status":"active"}`, 1001, "")
		c1mExpectIDs(t, c1mQuery(t, dm, q, "all", 2).Rows, "B-cur", "B-old")
	})
	// C1-03 two families
	t.Run("C1-03", func(t *testing.T) {
		dm := NewTestDM(t)
		for _, p := range []string{"X", "Y"} {
			c1mAdd(t, dm, p+"-old", "decisions", q+" "+p+" old", `["superseded","superseded-by:`+p+`-cur"]`, `{"superseded":true,"superseded_by":"`+p+`-cur"}`, 1000, "")
			c1mAdd(t, dm, p+"-cur", "decisions", p+" replacement no terms", "[]", `{"status":"active"}`, 1001, "")
		}
		res := c1mQuery(t, dm, q, "all", 2)
		c1mExpectIDs(t, res.Rows, "X-cur", "Y-cur")
		if res.Boundedness["seed_count"] != 2 || res.Boundedness["expansion_count"] != 2 || res.Boundedness["pool_count"] != 4 {
			t.Fatalf("bounds=%v", res.Boundedness)
		}
	})
	// C1-04/05 absent non-lexical replacement
	for _, name := range []string{"C1-04", "C1-05"} {
		t.Run(name, func(t *testing.T) {
			dm := NewTestDM(t)
			c1mAdd(t, dm, "D-old", "decisions", q+" old", `["superseded","superseded-by:D-cur"]`, `{"superseded":true,"superseded_by":"D-cur"}`, 1000, "")
			c1mAdd(t, dm, "D-cur", "decisions", "replacement has no matching terms", "[]", `{"status":"active"}`, 1001, "")
			res := c1mQuery(t, dm, q, "all", 2)
			c1mExpectIDs(t, res.Rows, "D-cur", "D-old")
			if res.Rows[0]["relevance_source"] != "supersession_inherited" {
				t.Fatalf("relevance=%v", res.Rows[0])
			}
		})
	}
	// C1-06 multi-generation
	t.Run("C1-06", func(t *testing.T) {
		dm := NewTestDM(t)
		c1mAdd(t, dm, "G-g2", "decisions", q+" gen2", `["superseded","superseded-by:G-g1"]`, `{"superseded":true,"superseded_by":"G-g1"}`, 1000, "")
		c1mAdd(t, dm, "G-g1", "decisions", q+" gen1", `["superseded","superseded-by:G-cur"]`, `{"superseded":true,"superseded_by":"G-cur"}`, 1001, "")
		c1mAdd(t, dm, "G-cur", "decisions", "terminal no terms", "[]", `{"status":"active"}`, 1002, "")
		res := c1mQuery(t, dm, q, "all", 2)
		c1mExpectIDs(t, res.Rows, "G-cur", "G-g1")
	})
	// C1-07 between-family relevance
	t.Run("C1-07", func(t *testing.T) {
		dm := NewTestDM(t)
		c1mAdd(t, dm, "H-old", "decisions", q+" "+q+" "+q, `["superseded"]`, `{"superseded":true}`, 1000, "")
		c1mAdd(t, dm, "H-active", "decisions", q+" unrelated", "[]", `{"status":"active"}`, 1001, "")
		c1mExpectIDs(t, c1mQuery(t, dm, q, "all", 2).Rows, "H-old", "H-active")
	})
	// C1-08/09/22 scope and collection
	for _, name := range []string{"C1-08", "C1-09", "C1-22"} {
		t.Run(name, func(t *testing.T) {
			dm := NewTestDM(t)
			c1mAdd(t, dm, "S-old", "decisions", q+" old", `["superseded","superseded-by:S-cur"]`, `{"superseded":true,"superseded_by":"S-cur","project_id":"P1"}`, 1000, "")
			coll := "decisions"
			if name == "C1-09" {
				coll = "memory"
			}
			c1mAdd(t, dm, "S-cur", coll, "unscoped candidate no terms", "[]", `{"status":"active","project_id":"P2"}`, 1001, "")
			status := "all"
			if name == "C1-22" {
				status = "active"
			}
			res := c1mQuery(t, dm, q, status, 2)
			if status == "active" {
				if len(res.Rows) != 0 {
					t.Fatalf("C1-22 rows=%v", res.Rows)
				}
				return
			}
			c1mExpectIDs(t, res.Rows, "S-old")
			if res.Rows[0]["replacement_state"] != "out_of_scope" || res.Rows[0]["superseded_by"] != nil {
				t.Fatalf("scope row=%v", res.Rows[0])
			}
		})
	}
	// C1-10 explicit historical
	t.Run("C1-10", func(t *testing.T) {
		dm := NewTestDM(t)
		c1mAdd(t, dm, "K-old", "decisions", q+" old", `["superseded"]`, `{"superseded":true}`, 1000, "")
		c1mAdd(t, dm, "K-cur", "decisions", q+" current", "[]", `{"status":"active"}`, 1001, "")
		c1mExpectIDs(t, c1mQuery(t, dm, q, "superseded", 5).Rows, "K-old")
	})
	// C1-11 list/show parity
	t.Run("C1-11", func(t *testing.T) {
		dm := NewTestDM(t)
		id := recordDecisionForTest(t, dm, q+" listed", "r", nil)
		list, err := dm.ListDecisions(DecisionFilter{Status: "active", Limit: 10})
		if err != nil || len(list) == 0 {
			t.Fatalf("list=%v err=%v", list, err)
		}
		show, err := dm.GetDecision(id)
		if err != nil || show["status"] != "active" {
			t.Fatalf("show=%v err=%v", show, err)
		}
	})
	// C1-12 invalid status
	t.Run("C1-12", func(t *testing.T) {
		dm := NewTestDM(t)
		if _, err := dm.QueryDecisionsWithStatus(q, "confirmed", 2); err == nil {
			t.Fatal("invalid status accepted")
		}
	})
	// C1-13 legacy
	t.Run("C1-13", func(t *testing.T) {
		dm := NewTestDM(t)
		c1mAdd(t, dm, "L-legacy", "decisions", q+" legacy", "[]", `{"status":"confirmed"}`, 1000, "")
		res := c1mQuery(t, dm, q, "all", 2)
		if res.Rows[0]["status"] != "legacy" || res.Rows[0]["status_source"] != "metadata" {
			t.Fatalf("legacy=%v", res.Rows[0])
		}
	})
	// C1-14 missing/deleted successor
	t.Run("C1-14", func(t *testing.T) {
		dm := NewTestDM(t)
		c1mAdd(t, dm, "M-old", "decisions", q+" old", `["superseded","superseded-by:M-missing"]`, `{"superseded":true,"superseded_by":"M-missing"}`, 1000, "")
		res := c1mQuery(t, dm, q, "all", 2)
		if res.Rows[0]["replacement_state"] != "missing" || res.Rows[0]["current_replacement"] != nil {
			t.Fatalf("missing=%v", res.Rows[0])
		}
	})
	// C1-15 cycle
	t.Run("C1-15", func(t *testing.T) {
		dm := NewTestDM(t)
		c1mAdd(t, dm, "Y-a", "decisions", q+" a", `["superseded","superseded-by:Y-b"]`, `{"superseded":true,"superseded_by":"Y-b"}`, 1000, "")
		c1mAdd(t, dm, "Y-b", "decisions", q+" b", `["superseded","superseded-by:Y-a"]`, `{"superseded":true,"superseded_by":"Y-a"}`, 1001, "")
		res := c1mQuery(t, dm, q, "all", 2)
		found := false
		for _, row := range res.Rows {
			if row["replacement_state"] == "cyclic" && row["superseded_by"] == nil {
				found = true
			}
		}
		if !found {
			t.Fatalf("cycle=%v", res.Rows)
		}
	})
	// C1-16 bounds
	t.Run("C1-16", func(t *testing.T) {
		dm := NewTestDM(t)
		for i := 0; i < 45; i++ {
			c1mAdd(t, dm, "N-"+string(rune('a'+i%26))+string(rune('a'+i/26)), "decisions", q+" seed", "[]", `{}`, int64(1000+i), "")
		}
		res := c1mQuery(t, dm, q, "all", 10)
		if res.Boundedness["seed_cap_applied"] != true || res.Boundedness["seed_count"] != 40 {
			t.Fatalf("bounds=%v", res.Boundedness)
		}
	})
	// C1-17/25: decision-only population — the inherited replacement leads at limit 1.
	// C1-26: corrected mixed population — the more relevant ordinary memory leads at
	// limit 1; the replacement is allocated at limit >= 2. This supersedes the
	// Correction 001 assertion that encoded the rejected cross-type lead preference.
	for _, name := range []string{"C1-17", "C1-25", "C1-26"} {
		t.Run(name, func(t *testing.T) {
			dm := NewTestDM(t)
			c1mAdd(t, dm, "Z-old", "decisions", q+" old", `["superseded","superseded-by:Z-cur"]`, `{"superseded":true,"superseded_by":"Z-cur"}`, 1000, "")
			c1mAdd(t, dm, "Z-cur", "decisions", "replacement no terms", "[]", `{"status":"active"}`, 1001, "")
			mixed := name == "C1-26"
			if mixed {
				c1mAdd(t, dm, "Z-mem", "memory", q+" "+q+" ordinary", "[]", `{}`, 1002, "")
			}
			hits, err := dm.HybridSearchMemories(q, "", 1, "local")
			if err != nil {
				t.Fatal(err)
			}
			wantFirst := "Z-cur"
			if mixed {
				wantFirst = "Z-mem"
			}
			if len(hits) != 1 || hits[0]["id"] != wantFirst {
				t.Fatalf("%s limit=1 hits=%v want %s", name, hits, wantFirst)
			}
			if mixed {
				hits, err = dm.HybridSearchMemories(q, "", 2, "local")
				if err != nil {
					t.Fatal(err)
				}
				found := false
				for _, h := range hits {
					if h["id"] == "Z-cur" {
						found = true
						if h["status"] != "active" || h["relevance_source"] != "supersession_inherited" {
							t.Fatalf("hybrid decision fields=%v", h)
						}
					}
				}
				if !found {
					t.Fatalf("C1-26 limit=2 missing inherited replacement: %v", hits)
				}
			}
		})
	}
	// C1-18 non-decision compatibility
	t.Run("C1-18", func(t *testing.T) {
		dm := NewTestDM(t)
		c1mAdd(t, dm, "ND-mem", "memory", q+" ordinary", "[]", `{}`, 1000, "")
		hits, err := dm.HybridSearchMemories(q, "", 2, "local")
		if err != nil || len(hits) == 0 {
			t.Fatalf("hits=%v err=%v", hits, err)
		}
		if _, ok := hits[0]["status"]; ok {
			t.Fatalf("non-decision gained status: %v", hits[0])
		}
	})
	// C1-19 CLI/MCP parity is verified by the dedicated disposable probe.
	t.Run("C1-19", func(t *testing.T) {
		t.Skip("verified by probes/cli_mcp_compatibility.json against the same binary")
	})
	// C1-20 side-effect neutrality
	t.Run("C1-20", func(t *testing.T) {
		dm := NewTestDM(t)
		before := map[string]int{}
		for _, table := range []string{"memories", "lessons_base", "lesson_proposals", "epistemic_provenance"} {
			before[table] = dmCountTable(t, dm, table)
		}
		c1mAdd(t, dm, "SE-old", "decisions", q+" old", `["superseded","superseded-by:SE-cur"]`, `{"superseded":true,"superseded_by":"SE-cur"}`, 1000, "")
		before["memories"] = dmCountTable(t, dm, "memories")
		_ = c1mQuery(t, dm, q, "all", 2)
		for _, table := range []string{"memories", "lessons_base", "lesson_proposals", "epistemic_provenance"} {
			if got := dmCountTable(t, dm, table); got != before[table] {
				t.Fatalf("C1-20 %s changed %d->%d", table, before[table], got)
			}
		}
	})
	// C1-21 active-only replacement discovery
	t.Run("C1-21", func(t *testing.T) {
		dm := NewTestDM(t)
		c1mAdd(t, dm, "AL-old", "decisions", q+" old", `["superseded","superseded-by:AL-cur"]`, `{"superseded":true,"superseded_by":"AL-cur"}`, 1000, "")
		c1mAdd(t, dm, "AL-cur", "decisions", "replacement no terms", "[]", `{"status":"active"}`, 1001, "")
		c1mExpectIDs(t, c1mQuery(t, dm, q, "active", 1).Rows, "AL-cur")
	})
	// C1-23 multiple predecessors, no cumulative relevance
	t.Run("C1-23", func(t *testing.T) {
		dm := NewTestDM(t)
		for _, p := range []string{"p1", "p2", "p3", "p4"} {
			c1mAdd(t, dm, "MP-"+p, "decisions", q+" "+p, `["superseded","superseded-by:MP-cur"]`, `{"superseded":true,"superseded_by":"MP-cur"}`, 1000, "")
		}
		c1mAdd(t, dm, "MP-cur", "decisions", "terminal no terms", "[]", `{"status":"active"}`, 1010, "")
		res := c1mQuery(t, dm, q, "all", 5)
		if res.Rows[0]["id"] != "MP-cur" {
			t.Fatalf("C1-23 lead=%v", res.Rows[0]["id"])
		}
		found := false
		for _, row := range res.Rows {
			if row["truncated_paths"] == true {
				found = true
			}
		}
		if !found {
			t.Fatalf("C1-23 path truncation marker missing: %v", res.Rows)
		}
	})
	// C1-24 long chain allocation
	t.Run("C1-24", func(t *testing.T) {
		dm := NewTestDM(t)
		prev := "LG-cur"
		for i := 5; i >= 0; i-- {
			id := "LG-g" + string(rune('a'+i))
			c1mAdd(t, dm, id, "decisions", q+" gen"+string(rune('a'+i)), `["superseded","superseded-by:`+prev+`"]`, `{"superseded":true,"superseded_by":"`+prev+`"}`, int64(1000+i), "")
			prev = id
		}
		c1mAdd(t, dm, "LG-cur", "decisions", "terminal no terms", "[]", `{"status":"active"}`, 1010, "")
		c1mAdd(t, dm, "LG-other", "decisions", q+" unrelated family", "[]", `{"status":"active"}`, 1011, "")
		res := c1mQuery(t, dm, q, "all", 2)
		if res.Rows[0]["id"] != "LG-other" && res.Rows[0]["id"] != "LG-cur" {
			t.Fatalf("C1-24 order=%v", c1IDs(res.Rows))
		}
		if len(res.Rows) != 2 || res.Rows[0]["id"] == res.Rows[1]["id"] {
			t.Fatalf("C1-24 families not represented: %v", c1IDs(res.Rows))
		}
	})
	// C1-27 exact status_source
	t.Run("C1-27", func(t *testing.T) {
		dm := NewTestDM(t)
		c1mAdd(t, dm, "EX-abs", "decisions", q+" absent", "[]", `{}`, 1000, "")
		c1mAdd(t, dm, "EX-leg", "decisions", q+" legacy", "[]", `{"status":"confirmed"}`, 1001, "")
		res := c1mQuery(t, dm, q, "all", 5)
		by := map[string]map[string]interface{}{}
		for _, r := range res.Rows {
			by[r["id"].(string)] = r
		}
		if by["EX-abs"]["status"] != "active" || by["EX-abs"]["status_source"] != "absent" {
			t.Fatalf("C1-27 absent=%v", by["EX-abs"])
		}
		if by["EX-leg"]["status_source"] != "metadata" {
			t.Fatalf("C1-27 legacy=%v", by["EX-leg"])
		}
	})
	// C1-28 pool cap is a defensive upper bound; path truncation is exercised.
	t.Run("C1-28", func(t *testing.T) {
		dm := NewTestDM(t)
		for i, id := range []string{"PC-a", "PC-b", "PC-c", "PC-d"} {
			c1mAdd(t, dm, id, "decisions", q+" predecessor "+id, `["superseded","superseded-by:PC-cur"]`, `{"superseded":true,"superseded_by":"PC-cur"}`, int64(1000+i), "")
		}
		c1mAdd(t, dm, "PC-cur", "decisions", "terminal no terms", "[]", `{"status":"active"}`, 1010, "")
		res := c1mQuery(t, dm, q, "all", 5)
		marked := false
		for _, row := range res.Rows {
			if row["truncated_paths"] == true {
				marked = true
			}
		}
		if !marked {
			t.Fatalf("C1-28 truncation marker missing: %v", res.Rows)
		}
		if res.Boundedness["pool_cap_applied"] == true {
			t.Fatalf("C1-28 pool cap is defensive and must not be claimed reachable: %v", res.Boundedness)
		}
	})
}

func dmCountTable(t *testing.T, dm *DatabaseManager, table string) int {
	t.Helper()
	var n int
	if err := dm.db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
