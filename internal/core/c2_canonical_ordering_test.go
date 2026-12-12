package internal

// Canonical non-decision ordering comparison for Correction 002. The expected
// values are the canonical base's exact output; they are asserted at both the
// base and the corrected head to prove hybrid retrieval policy is unchanged.

import "testing"

func TestC2CanonicalNonDecisionOrdering(t *testing.T) {
	rows := []HybridResult{
		{ID: "F1", Collection: "memory", Source: "fts5", FTS5Score: -0.9, CombinedScore: 0.47, Origin: "local", Weight: 1},
		{ID: "F2", Collection: "rules", Source: "fts5", FTS5Score: -0.9, CombinedScore: 0.47, Origin: "shared", Weight: 1},
		{ID: "H1", Collection: "memory", Source: "hybrid", CombinedScore: 0.6, Origin: "local", Weight: 2},
		{ID: "H2", Collection: "lessons", Source: "hybrid", CombinedScore: 0.6, Origin: "local", Weight: 1},
		{ID: "V1", Collection: "memory", Source: "vector", VectorSimilarity: 0.8, CombinedScore: 0.8, Origin: "local", Weight: 1},
		{ID: "S1", Collection: "memory", Source: "hybrid", CombinedScore: 0.5, Origin: "shared", Weight: 1},
	}
	out := applySharedPremium(append([]HybridResult{}, rows...), 6)
	wantIDs := []string{"V1", "F2", "H1", "H2", "S1", "F1"}
	wantScores := []float64{0.8, 0.6345, 0.6, 0.6, 0.6, 0.47}
	for i := range wantIDs {
		if out[i].ID != wantIDs[i] || out[i].CombinedScore != wantScores[i] {
			t.Fatalf("N1 canonical federated[%d] = %s/%v, want %s/%v", i, out[i].ID, out[i].CombinedScore, wantIDs[i], wantScores[i])
		}
	}

	dm := NewTestDM(t)
	for _, row := range []struct{ id, content string }{
		{"CD-1", "cdqx cdqx memory"},
		{"CD-2", "cdqx memory"},
		{"CD-3", "cdqx cdqx cdqx memory"},
	} {
		mustExec(t, dm, `INSERT INTO memories (id,collection,content,tags,metadata,created_at,weight,reinforcement_count) VALUES (?, 'memory', ?, '[]', '{}', 1000, 1, 0)`, row.id, row.content)
	}
	hits, err := dm.HybridSearchMemories("cdqx", "", 3, "local")
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"CD-3", "CD-1", "CD-2"} {
		if len(hits) <= i || hits[i]["id"] != want {
			t.Fatalf("N1 canonical hybrid[%d] = %v, want %s (all=%v)", i, hits[i], want, hits)
		}
	}
}
