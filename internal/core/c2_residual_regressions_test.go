package internal

// MH-001C1 Correction 002 — focused regressions for the two residual
// blockers. Every case calls a real production function that exists at both
// the rejected and corrected heads, so each regression fails at e41c63cd… for
// the confirmed reason and passes at the corrected head.

import (
	"encoding/json"
	"strings"
	"testing"
)

var c2OrderPerms = [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}}

func c2ThreeRows() []HybridResult {
	return []HybridResult{
		{ID: "A", Collection: "decisions", Source: "fts5", FTS5Score: -0.6,
			CombinedScore: 0.6, C1Status: "active", C1Rank: 0, C1Effective: 0.6},
		{ID: "N1", Collection: "memory", Source: "hybrid", VectorSimilarity: 0.5, CombinedScore: 0.5},
		{ID: "N2", Collection: "memory", Source: "vector", VectorSimilarity: 0.9, CombinedScore: 0.4},
	}
}

func c2ResultIDs(rows []HybridResult) string {
	ids := []string{}
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	return strings.Join(ids, ",")
}

// N-1: the actual federated re-ranker must be a single coherent relation.
// Charlie's three-row counterexample previously produced three distinct orders.
func TestC2N1_FederatedPermutationLimits(t *testing.T) {
	base := c2ThreeRows()
	want := map[int]string{1: "A", 2: "A,N1", 3: "A,N1,N2"}
	for _, p := range c2OrderPerms {
		in := []HybridResult{base[p[0]], base[p[1]], base[p[2]]}
		for _, limit := range []int{1, 2, 3} {
			got := c2ResultIDs(applySharedPremium(append([]HybridResult{}, in...), limit))
			if got != want[limit] {
				t.Fatalf("N1 federated perm=%v limit=%d order=%q want %q", p, limit, got, want[limit])
			}
		}
	}
}

// N-1 control: equal blended scores, sources and weights fall through to
// collection then ID, and the canonical local/shared premium is unchanged.
func TestC2N1_FederatedTiesAndPremium(t *testing.T) {
	rows := []HybridResult{
		{ID: "z", Collection: "lessons", Source: "hybrid", CombinedScore: 0.5, Origin: "local", Weight: 1},
		{ID: "a", Collection: "rules", Source: "hybrid", CombinedScore: 0.5, Origin: "local", Weight: 1},
		{ID: "b", Collection: "memory", Source: "hybrid", CombinedScore: 0.5, Origin: "local", Weight: 1},
		{ID: "s", Collection: "memory", Source: "hybrid", CombinedScore: 0.5, Origin: "shared", Weight: 1},
	}
	got := applySharedPremium(rows, 4)
	// shared 0.5*1.20=0.6 leads; the tied local rows sort by collection then ID.
	if want := "s,z,b,a"; c2ResultIDs(got) != want {
		t.Fatalf("N1 ties/premium order=%q want %q", c2ResultIDs(got), want)
	}
	if got[0].CombinedScore != 0.6 {
		t.Fatalf("N1 shared premium score=%v want 0.6", got[0].CombinedScore)
	}
}

// N-1: the real hybrid entrypoint must not displace a more relevant ordinary
// memory solely because a decision is a family leader.
func TestC2N1_RealHybridCrossTypeControl(t *testing.T) {
	dm := NewTestDM(t)
	mustExec(t, dm, `INSERT INTO memories (id,collection,content,tags,metadata,created_at,weight,reinforcement_count) VALUES (?, 'decisions', ?, ?, ?, ?, 1, 0)`,
		"MX-old", "mxqz mxqz mxqz old", `["superseded","superseded-by:MX-cur"]`, `{"superseded":true,"superseded_by":"MX-cur"}`, 1000)
	mustExec(t, dm, `INSERT INTO memories (id,collection,content,tags,metadata,created_at,weight,reinforcement_count) VALUES (?, 'decisions', ?, '[]', ?, ?, 1, 0)`,
		"MX-cur", "no matching terms here", `{"status":"active"}`, 1001)
	mustExec(t, dm, `INSERT INTO memories (id,collection,content,tags,metadata,created_at,weight,reinforcement_count) VALUES (?, 'memory', ?, '[]', ?, ?, 1, 0)`,
		"MX-mem", "mxqz mxqz mxqz ordinary memory", `{}`, 1002)

	one, err := dm.HybridSearchMemories("mxqz", "", 1, "local")
	if err != nil {
		t.Fatal(err)
	}
	if len(one) != 1 || one[0]["id"] != "MX-mem" {
		t.Fatalf("N1 MX limit=1 hits=%v want MX-mem", one)
	}
	three, err := dm.HybridSearchMemories("mxqz", "", 3, "local")
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	pos := map[string]int{}
	for i, h := range three {
		id, _ := h["id"].(string)
		ids = append(ids, id)
		pos[id] = i
	}
	if want := "MX-mem,MX-cur,MX-old"; strings.Join(ids, ",") != want {
		t.Fatalf("N1 MX limit=3 ids=%v want %s", ids, want)
	}
	if pos["MX-cur"] >= pos["MX-old"] {
		t.Fatalf("N1 replacement must precede its predecessor: %v", ids)
	}
	cur := three[pos["MX-cur"]]
	if cur["relevance_source"] != "supersession_inherited" {
		t.Fatalf("N1 inherited label missing: %v", cur)
	}
	if _, ok := cur["combined_score"]; ok {
		t.Fatalf("N1 inherited relevance emitted as measured score: %v", cur)
	}
}

// N-1: decision-only population keeps the C1-25 guarantee that a non-lexical
// replacement is discoverable and leads at limit 1.
func TestC2N1_ReplacementDiscoverable(t *testing.T) {
	dm := NewTestDM(t)
	mustExec(t, dm, `INSERT INTO memories (id,collection,content,tags,metadata,created_at,weight,reinforcement_count) VALUES (?, 'decisions', ?, ?, ?, ?, 1, 0)`,
		"DP-old", "dpxq old", `["superseded","superseded-by:DP-cur"]`, `{"superseded":true,"superseded_by":"DP-cur"}`, 1000)
	mustExec(t, dm, `INSERT INTO memories (id,collection,content,tags,metadata,created_at,weight,reinforcement_count) VALUES (?, 'decisions', ?, '[]', ?, ?, 1, 0)`,
		"DP-cur", "candidate with no matching terms", `{"status":"active"}`, 1001)
	hits, err := dm.HybridSearchMemories("dpxq", "", 1, "local")
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0]["id"] != "DP-cur" {
		t.Fatalf("N1 replacement hits=%v want DP-cur", hits)
	}
}

// N-1 control: unrelated ordinary memories keep their relative order and two
// decision families compete without a global decision priority.
func TestC2N1_MultipleFamiliesAndMemoryOrder(t *testing.T) {
	dm := NewTestDM(t)
	for _, f := range []string{"FA", "FB"} {
		mustExec(t, dm, `INSERT INTO memories (id,collection,content,tags,metadata,created_at,weight,reinforcement_count) VALUES (?, 'decisions', ?, ?, ?, ?, 1, 0)`,
			f+"-old", "fmxq "+f+" old", `["superseded","superseded-by:`+f+`-cur"]`, `{"superseded":true,"superseded_by":"`+f+`-cur"}`, 1000)
		mustExec(t, dm, `INSERT INTO memories (id,collection,content,tags,metadata,created_at,weight,reinforcement_count) VALUES (?, 'decisions', ?, '[]', ?, ?, 1, 0)`,
			f+"-cur", "candidate without terms "+f, `{"status":"active"}`, 1001)
	}
	mustExec(t, dm, `INSERT INTO memories (id,collection,content,tags,metadata,created_at,weight,reinforcement_count) VALUES (?, 'memory', ?, '[]', ?, ?, 1, 0)`,
		"PM-1", "fmxq fmxq fmxq first memory", `{}`, 1002)
	mustExec(t, dm, `INSERT INTO memories (id,collection,content,tags,metadata,created_at,weight,reinforcement_count) VALUES (?, 'memory', ?, '[]', ?, ?, 1, 0)`,
		"PM-2", "fmxq second memory", `{}`, 1003)
	hits, err := dm.HybridSearchMemories("fmxq", "", 6, "local")
	if err != nil {
		t.Fatal(err)
	}
	pos := map[string]int{}
	for i, h := range hits {
		pos[h["id"].(string)] = i
	}
	for _, f := range []string{"FA", "FB"} {
		if _, ok := pos[f+"-cur"]; !ok {
			t.Fatalf("N1 missing replacement %s-cur: %v", f, hits)
		}
		if pos[f+"-cur"] >= pos[f+"-old"] {
			t.Fatalf("N1 %s replacement must lead its predecessor: %v", f, hits)
		}
	}
	if pos["PM-1"] >= pos["PM-2"] {
		t.Fatalf("N1 unrelated memory order changed: %v", hits)
	}
}

// c2PublicPathBytes reads the serialized supersession_paths field from the
// actual public map, not from an internal slice.
func c2PublicPathBytes(t *testing.T, item map[string]interface{}) (int, bool) {
	t.Helper()
	encoded, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &raw); err != nil {
		t.Fatal(err)
	}
	field, ok := raw["supersession_paths"]
	if !ok {
		return 0, false
	}
	_, truncated := item["truncated_paths"]
	if string(field) == "null" {
		return len(field), truncated
	}
	return len(field), truncated
}

func c2PathRow(paths []string, truncated bool) map[string]interface{} {
	m := hybridResultsToMaps([]HybridResult{{
		ID: "PB-cur", Collection: "decisions", Source: "fts5", C1Rank: 0,
		C1Status: "active", C1SupersessionPaths: paths, C1TruncatedPaths: truncated,
	}})
	return m[0]
}

// N-2: the exact rejected-head 613-byte hybrid failure.
func TestC2N2_Exact613ByteHybridFailure(t *testing.T) {
	a := "QC-a" + strings.Repeat("a", 299)
	b := "QC-b" + strings.Repeat("b", 299)
	item := c2PathRow([]string{a, b}, false)
	n, truncated := c2PublicPathBytes(t, item)
	if n > 512 || !truncated {
		t.Fatalf("N2 hybrid paths bytes=%d truncated=%v must be <=512 and marked", n, truncated)
	}
	paths, _ := item["supersession_paths"].([]string)
	if len(paths) != 1 || paths[0] != a {
		t.Fatalf("N2 deterministic first path = %v want [%s]", paths, a)
	}
}

// N-2: both public projections enforce the same count and serialized-byte caps.
func TestC2N2_AllPathBoundaries(t *testing.T) {
	longA := strings.Repeat("a", 200)
	longB := strings.Repeat("b", 200)
	longC := strings.Repeat("c", 200)
	caseOK := strings.Repeat("x", 168) // 168+167+167+10 = 512
	escaped := `q\"uote\\slash` + "é中"
	cases := []struct {
		name     string
		paths    []string
		upstream bool
		wantLen  int
		wantTr   bool
	}{
		{"no-paths", nil, false, 4, false},
		{"one-short", []string{"P-a"}, false, 7, false},
		{"three-short", []string{"P-a", "P-b", "P-c"}, false, 19, false},
		{"four-ids", []string{"P-a", "P-b", "P-c", "P-d"}, false, 19, true},
		{"three-long-bytes", []string{longA, longB, longC}, false, 407, true},
		{"exactly-512", []string{caseOK, caseOK[:167], caseOK[:167]}, false, 512, false},
		{"single-oversize", []string{strings.Repeat("z", 600)}, false, 2, true},
		{"multibyte-escaped", []string{escaped}, false, len(mustC2JSON([]string{escaped})), false},
		{"upstream-truncated", nil, true, 4, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			item := c2PathRow(tc.paths, tc.upstream)
			n, truncated := c2PublicPathBytes(t, item)
			if n > 512 {
				t.Fatalf("N2 %s serialized bytes=%d exceeds 512", tc.name, n)
			}
			if n != tc.wantLen {
				t.Fatalf("N2 %s bytes=%d want %d", tc.name, n, tc.wantLen)
			}
			if truncated != tc.wantTr {
				t.Fatalf("N2 %s truncated=%v want %v", tc.name, truncated, tc.wantTr)
			}
			// No identifier may be partially truncated.
			if ids, ok := item["supersession_paths"].([]string); ok {
				for _, id := range ids {
					found := false
					for _, src := range tc.paths {
						if id == src {
							found = true
						}
					}
					if !found {
						t.Fatalf("N2 %s has partial identifier %q", tc.name, id)
					}
				}
			}
		})
	}
}

func mustC2JSON(v interface{}) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// N-2: the decision-query projection uses the same bounded representation on
// the exact long-predecessor population that produces 613 bytes unboundedly.
func TestC2N2_DecisionQueryParity(t *testing.T) {
	dm := NewTestDM(t)
	a := "DQA" + strings.Repeat("a", 300)
	b := "DQB" + strings.Repeat("b", 300)
	for i, id := range []string{a, b} {
		mustExec(t, dm, `INSERT INTO memories (id,collection,content,tags,metadata,created_at,weight,reinforcement_count) VALUES (?, 'decisions', ?, ?, ?, ?, 1, 0)`,
			id, "dqa predecessor", `["superseded","superseded-by:DQA-cur"]`, `{"superseded":true,"superseded_by":"DQA-cur"}`, int64(1000+i))
	}
	mustExec(t, dm, `INSERT INTO memories (id,collection,content,tags,metadata,created_at,weight,reinforcement_count) VALUES (?, 'decisions', ?, '[]', ?, ?, 1, 0)`,
		"DQA-cur", "no matching terms", `{"status":"active"}`, 1002)
	res, err := dm.QueryDecisionsWithStatus("dqa", "active", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rows) != 1 || res.Rows[0]["id"] != "DQA-cur" {
		t.Fatalf("N2 decision query rows=%v", res.Rows)
	}
	n, truncated := c2PublicPathBytes(t, res.Rows[0])
	if n > 512 || !truncated {
		t.Fatalf("N2 decision paths bytes=%d truncated=%v must be <=512 and marked", n, truncated)
	}
}

// N-1: the hybrid_search boundary uses the same single coherent relation.
// c1FinalizeHybridOrder is the function HybridSearchMemories calls before
// truncation; the rejected head used a C1Status-guarded dispatch here.
func TestC2N1_HybridBoundaryPermutationLimits(t *testing.T) {
	base := c2ThreeRows()
	want := map[int]string{1: "N1", 2: "N1,A", 3: "N1,A,N2"}
	for _, p := range c2OrderPerms {
		in := []HybridResult{base[p[0]], base[p[1]], base[p[2]]}
		for _, limit := range []int{1, 2, 3} {
			got := c2ResultIDs(c1FinalizeHybridOrder(append([]HybridResult{}, in...), limit))
			if got != want[limit] {
				t.Fatalf("N1 hybrid perm=%v limit=%d order=%q want %q", p, limit, got, want[limit])
			}
		}
	}
}
