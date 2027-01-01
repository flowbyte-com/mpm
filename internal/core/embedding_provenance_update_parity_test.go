// embedding_provenance_update_parity_test.go — pins the embedding-provenance
// contract on BOTH UpdateMemory implementations.
//
// Issue #256: MemoryStore.UpdateMemory stamped the embedding provenance
// columns (embedding_source, embedding_dimension, embedding_model) when it
// wrote a replacement vector, while DatabaseManager.UpdateMemory wrote the
// vector alone. Both implement the same public update concept, so a memory
// updated through the manager carried a vector and a fingerprint that
// disagreed — or a stale model that made the row invisible to the
// active-model semantic-retrieval filter.
//
// The contract pinned here is identical for both paths:
//
//   - a fresh embedding replaces the vector AND its provenance:
//     source='provider', dimension=len(vector), model=active fingerprint;
//   - a nil embedding (NullProvider, disabled/absent provider, provider
//     error, or a provider returning an invalid zero-length vector)
//     preserves BOTH the existing vector and its existing provenance —
//     including any stale/invalid stored dimension — untouched;
//   - packaged-skill refusal remains fail closed and writes nothing, even
//     when a fresh embedding would otherwise be available.

package internal

import (
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
)

// provenanceStubProvider is a deterministic embedding provider for these
// tests. It returns the same vector for every input (so the dimension probe
// and the content embed agree) or the configured error.
type provenanceStubProvider struct {
	name string
	vec  []float32
	err  error
}

func (p provenanceStubProvider) Embed(text string) ([]float32, error) {
	if p.err != nil {
		return nil, p.err
	}
	if p.vec == nil {
		return nil, nil
	}
	out := make([]float32, len(p.vec))
	copy(out, p.vec)
	return out, nil
}

func (p provenanceStubProvider) Name() string { return p.name }

// installProvenanceStubProvider installs a deterministic embedding config
// for the duration of the test and clears the process-wide dimension cache
// on both sides, because ActiveEmbeddingDimension caches per model name.
func installProvenanceStubProvider(t *testing.T, source EmbeddingSource, p EmbeddingProvider) {
	t.Helper()
	ResetActiveEmbeddingDimensionForTest()
	prev := SetEmbedConfigForTest(&EmbeddingConfig{
		Source:       source,
		ProviderName: p.Name(),
		Provider:     p,
		Status:       EmbeddingStatusConfigured,
	})
	t.Cleanup(func() {
		SetEmbedConfigForTest(prev)
		ResetActiveEmbeddingDimensionForTest()
	})
}

type updateProvenanceRow struct {
	Content            string
	Embedding          sql.NullString
	EmbeddingSource    sql.NullString
	EmbeddingDimension sql.NullInt64
	EmbeddingModel     sql.NullString
	ContentHash        sql.NullString
}

func readUpdateProvenanceRow(t *testing.T, dm *DatabaseManager, id string) updateProvenanceRow {
	t.Helper()
	var r updateProvenanceRow
	err := dm.SQLDB().QueryRow(`
		SELECT content, embedding, embedding_source, embedding_dimension,
		       embedding_model, content_hash
		FROM memories WHERE id = ?
	`, id).Scan(&r.Content, &r.Embedding, &r.EmbeddingSource,
		&r.EmbeddingDimension, &r.EmbeddingModel, &r.ContentHash)
	if err != nil {
		t.Fatalf("read update provenance row %s: %v", id, err)
	}
	return r
}

// seedUpdateProvenanceRow inserts a memory row with a known old vector and
// provenance, so a test can tell a preserved fingerprint from a replaced one.
func seedUpdateProvenanceRow(t *testing.T, dm *DatabaseManager, id, content string, vec []float32, source string, dim sql.NullInt64, model string) updateProvenanceRow {
	t.Helper()
	embJSON, err := json.Marshal(vec)
	if err != nil {
		t.Fatalf("marshal seed embedding: %v", err)
	}
	var dimArg interface{}
	if dim.Valid {
		dimArg = dim.Int64
	}
	_, err = dm.SQLDB().Exec(`
		INSERT INTO memories
			(id, collection, content, tags, metadata, created_at, embedding,
			 embedding_source, embedding_dimension, embedding_model, content_hash)
		VALUES (?, 'memories', ?, '[]', '{}', CAST(strftime('%s','now') AS INTEGER), ?,
		        ?, ?, ?, 'old-hash')
	`, id, content, string(embJSON), source, dimArg, model)
	if err != nil {
		t.Fatalf("seed update provenance row %s: %v", id, err)
	}
	return readUpdateProvenanceRow(t, dm, id)
}

// updateProvenancePath identifies one of the two UpdateMemory
// implementations under test.
type updateProvenancePath struct {
	name string
	call func(t *testing.T, dm *DatabaseManager, id, content string) error
}

func updateProvenancePaths() []updateProvenancePath {
	return []updateProvenancePath{
		{
			name: "DatabaseManager.UpdateMemory",
			call: func(t *testing.T, dm *DatabaseManager, id, content string) error {
				t.Helper()
				return dm.UpdateMemory(id, content,
					map[string]interface{}{"kind": "test"},
					map[string]interface{}{"revision": 2})
			},
		},
		{
			name: "MemoryStore.UpdateMemory",
			call: func(t *testing.T, dm *DatabaseManager, id, content string) error {
				t.Helper()
				store := &MemoryStore{DM: dm, DB: &SQLiteConnection{DB: dm.SQLDB()}}
				return store.UpdateMemory(id, content,
					[]string{"test"},
					map[string]interface{}{"revision": 2})
			},
		},
	}
}

// TestUpdateMemoryFreshEmbeddingStampsProvenance pins parity for the
// replacement case: both paths write the new vector AND its fingerprint.
//
// This is the pre-fix defect reproduction: DatabaseManager.UpdateMemory
// wrote the vector while leaving the old dimension/model in place, so the
// row's fingerprint described a vector it no longer held (and semantic
// retrieval filtered it under the old model).
func TestUpdateMemoryFreshEmbeddingStampsProvenance(t *testing.T) {
	const id = "prov-fresh"
	newVec := []float32{0.25, 0.5, 0.75, 1.0}
	installProvenanceStubProvider(t, EmbeddingSourceProfile,
		provenanceStubProvider{name: "stub:new-model", vec: newVec})

	for _, path := range updateProvenancePaths() {
		t.Run(path.name, func(t *testing.T) {
			dm := NewTestDM(t)
			seedUpdateProvenanceRow(t, dm, id, "old content",
				[]float32{0.1, 0.2}, "provider",
				sql.NullInt64{Int64: 2, Valid: true}, "old:model")

			if err := path.call(t, dm, id, "new content"); err != nil {
				t.Fatalf("update failed: %v", err)
			}

			row := readUpdateProvenanceRow(t, dm, id)
			if row.Content != "new content" {
				t.Errorf("content = %q, want %q", row.Content, "new content")
			}
			wantEmb, _ := json.Marshal(newVec)
			if row.Embedding.String != string(wantEmb) {
				t.Errorf("embedding = %s, want %s", row.Embedding.String, string(wantEmb))
			}
			if row.EmbeddingSource.String != "provider" {
				t.Errorf("embedding_source = %q, want %q", row.EmbeddingSource.String, "provider")
			}
			if !row.EmbeddingDimension.Valid || row.EmbeddingDimension.Int64 != int64(len(newVec)) {
				t.Errorf("embedding_dimension = %v, want %d", row.EmbeddingDimension, len(newVec))
			}
			if row.EmbeddingModel.String != "stub:new-model" {
				t.Errorf("embedding_model = %q, want %q", row.EmbeddingModel.String, "stub:new-model")
			}
		})
	}
}

// TestUpdateMemoryNoReplacementPreservesProvenance pins that when no
// replacement vector exists, BOTH paths leave the existing vector and its
// provenance byte-for-byte untouched. That includes:
//
//   - an absent/disabled provider (nil, nil from EmbedText);
//   - a provider error;
//   - a provider returning an invalid zero-length vector (EmbedText treats
//     that as an error);
//   - a stale/invalid stored dimension — preservation does not silently
//     rewrite provenance that describes the still-stored vector.
func TestUpdateMemoryNoReplacementPreservesProvenance(t *testing.T) {
	cases := []struct {
		name      string
		setup     func(t *testing.T)
		oldDim    sql.NullInt64
		oldModel  string
		oldSource string
	}{
		{
			name: "nil embedding from NullProvider",
			setup: func(t *testing.T) {
				installProvenanceStubProvider(t, EmbeddingSourceAbsent, NullProvider{})
			},
			oldDim:    sql.NullInt64{Int64: 3, Valid: true},
			oldModel:  "old:model",
			oldSource: "provider",
		},
		{
			name: "provider error",
			setup: func(t *testing.T) {
				installProvenanceStubProvider(t, EmbeddingSourceProfile,
					provenanceStubProvider{name: "stub:down", err: errors.New("provider unavailable")})
			},
			oldDim:    sql.NullInt64{Int64: 3, Valid: true},
			oldModel:  "old:model",
			oldSource: "provider",
		},
		{
			name: "invalid zero-length vector",
			setup: func(t *testing.T) {
				installProvenanceStubProvider(t, EmbeddingSourceProfile,
					provenanceStubProvider{name: "stub:empty", vec: []float32{}})
			},
			oldDim:    sql.NullInt64{Int64: 3, Valid: true},
			oldModel:  "old:model",
			oldSource: "provider",
		},
		{
			name: "stale invalid stored dimension preserved on nil embedding",
			setup: func(t *testing.T) {
				installProvenanceStubProvider(t, EmbeddingSourceDisabled, NullProvider{})
			},
			oldDim:    sql.NullInt64{Int64: 999, Valid: true},
			oldModel:  "stale:model",
			oldSource: "provider",
		},
	}

	for _, path := range updateProvenancePaths() {
		for _, tc := range cases {
			t.Run(path.name+"/"+tc.name, func(t *testing.T) {
				tc.setup(t)
				dm := NewTestDM(t)
				oldVec := []float32{0.125, 0.25, 0.5}
				before := seedUpdateProvenanceRow(t, dm, "prov-preserve", "old content",
					oldVec, tc.oldSource, tc.oldDim, tc.oldModel)

				if err := path.call(t, dm, "prov-preserve", "new content"); err != nil {
					t.Fatalf("update failed: %v", err)
				}

				after := readUpdateProvenanceRow(t, dm, "prov-preserve")
				if after.Content != "new content" {
					t.Errorf("content = %q, want %q", after.Content, "new content")
				}
				if after.Embedding != before.Embedding {
					t.Errorf("embedding changed despite no replacement: %v -> %v",
						before.Embedding, after.Embedding)
				}
				if after.EmbeddingSource != before.EmbeddingSource {
					t.Errorf("embedding_source changed: %v -> %v",
						before.EmbeddingSource, after.EmbeddingSource)
				}
				if after.EmbeddingDimension != before.EmbeddingDimension {
					t.Errorf("embedding_dimension changed: %v -> %v",
						before.EmbeddingDimension, after.EmbeddingDimension)
				}
				if after.EmbeddingModel != before.EmbeddingModel {
					t.Errorf("embedding_model changed: %v -> %v",
						before.EmbeddingModel, after.EmbeddingModel)
				}
				if after.ContentHash.String == before.ContentHash.String {
					t.Errorf("content_hash was not updated with the new content")
				}
			})
		}
	}
}

// TestUpdateMemoryUnchangedVectorStillStampsCurrentProvenance pins the
// unchanged-embedding case: when the provider returns the same vector that
// is already stored, both paths still stamp the CURRENT provenance. The
// vector bytes did not move, but the row's fingerprint must still describe
// the active provider/model rather than a stale one.
func TestUpdateMemoryUnchangedVectorStillStampsCurrentProvenance(t *testing.T) {
	vec := []float32{0.5, 0.25, 0.125}
	installProvenanceStubProvider(t, EmbeddingSourceProfile,
		provenanceStubProvider{name: "stub:current-model", vec: vec})

	for _, path := range updateProvenancePaths() {
		t.Run(path.name, func(t *testing.T) {
			dm := NewTestDM(t)
			seedUpdateProvenanceRow(t, dm, "prov-unchanged", "old content",
				vec, "hash", sql.NullInt64{Int64: 256, Valid: true}, "stale:model")

			if err := path.call(t, dm, "prov-unchanged", "new content"); err != nil {
				t.Fatalf("update failed: %v", err)
			}

			row := readUpdateProvenanceRow(t, dm, "prov-unchanged")
			wantEmb, _ := json.Marshal(vec)
			if row.Embedding.String != string(wantEmb) {
				t.Errorf("embedding = %s, want unchanged %s", row.Embedding.String, string(wantEmb))
			}
			if row.EmbeddingSource.String != "provider" {
				t.Errorf("embedding_source = %q, want %q", row.EmbeddingSource.String, "provider")
			}
			if !row.EmbeddingDimension.Valid || row.EmbeddingDimension.Int64 != int64(len(vec)) {
				t.Errorf("embedding_dimension = %v, want %d", row.EmbeddingDimension, len(vec))
			}
			if row.EmbeddingModel.String != "stub:current-model" {
				t.Errorf("embedding_model = %q, want %q", row.EmbeddingModel.String, "stub:current-model")
			}
		})
	}
}

// TestUpdateMemoryNullStoredEmbeddingStaysNull pins the stored-nil case:
// a row with a SQL NULL embedding and null provenance stays that way when
// the update has no replacement vector, on both paths.
func TestUpdateMemoryNullStoredEmbeddingStaysNull(t *testing.T) {
	installProvenanceStubProvider(t, EmbeddingSourceAbsent, NullProvider{})

	for _, path := range updateProvenancePaths() {
		t.Run(path.name, func(t *testing.T) {
			dm := NewTestDM(t)
			_, err := dm.SQLDB().Exec(`
				INSERT INTO memories
					(id, collection, content, tags, metadata, created_at,
					 embedding, embedding_source, embedding_dimension, embedding_model)
				VALUES ('prov-null', 'memories', 'old content', '[]', '{}',
				        CAST(strftime('%s','now') AS INTEGER), NULL, 'null', NULL, NULL)
			`)
			if err != nil {
				t.Fatalf("seed null embedding row: %v", err)
			}

			if err := path.call(t, dm, "prov-null", "new content"); err != nil {
				t.Fatalf("update failed: %v", err)
			}

			row := readUpdateProvenanceRow(t, dm, "prov-null")
			if row.Content != "new content" {
				t.Errorf("content = %q, want %q", row.Content, "new content")
			}
			if row.Embedding.Valid {
				t.Errorf("embedding = %v, want SQL NULL", row.Embedding)
			}
			if row.EmbeddingSource.String != "null" || !row.EmbeddingSource.Valid {
				t.Errorf("embedding_source = %v, want %q", row.EmbeddingSource, "null")
			}
			if row.EmbeddingDimension.Valid {
				t.Errorf("embedding_dimension = %v, want SQL NULL", row.EmbeddingDimension)
			}
			if row.EmbeddingModel.Valid {
				t.Errorf("embedding_model = %v, want SQL NULL", row.EmbeddingModel)
			}
		})
	}
}

// TestUpdateMemoryFreshEmbeddingReplacesInvalidStoredDimension pins that a
// fresh vector repairs stale/invalid provenance: both paths stamp the
// actual new length and active model, even when the row previously carried
// a wrong dimension.
func TestUpdateMemoryFreshEmbeddingReplacesInvalidStoredDimension(t *testing.T) {
	newVec := []float32{1, 2, 3, 4, 5}
	installProvenanceStubProvider(t, EmbeddingSourceProfile,
		provenanceStubProvider{name: "stub:repair-model", vec: newVec})

	for _, path := range updateProvenancePaths() {
		t.Run(path.name, func(t *testing.T) {
			dm := NewTestDM(t)
			seedUpdateProvenanceRow(t, dm, "prov-repair", "old content",
				[]float32{0.1, 0.2, 0.3}, "provider",
				sql.NullInt64{Int64: 999, Valid: true}, "stale:model")

			if err := path.call(t, dm, "prov-repair", "new content"); err != nil {
				t.Fatalf("update failed: %v", err)
			}

			row := readUpdateProvenanceRow(t, dm, "prov-repair")
			if !row.EmbeddingDimension.Valid || row.EmbeddingDimension.Int64 != int64(len(newVec)) {
				t.Errorf("embedding_dimension = %v, want %d", row.EmbeddingDimension, len(newVec))
			}
			if row.EmbeddingModel.String != "stub:repair-model" {
				t.Errorf("embedding_model = %q, want %q", row.EmbeddingModel.String, "stub:repair-model")
			}
			if row.EmbeddingSource.String != "provider" {
				t.Errorf("embedding_source = %q, want %q", row.EmbeddingSource.String, "provider")
			}
		})
	}
}

// TestUpdateMemoryPackageRefusalPreservesProvenanceWithActiveProvider pins
// that the package-immutability refusal remains fail closed on both paths
// even when a configured provider would produce a fresh embedding.
func TestUpdateMemoryPackageRefusalPreservesProvenanceWithActiveProvider(t *testing.T) {
	const id = "prov-packaged"
	installProvenanceStubProvider(t, EmbeddingSourceProfile,
		provenanceStubProvider{name: "stub:refused-model", vec: []float32{9, 9, 9, 9}})

	for _, path := range updateProvenancePaths() {
		t.Run(path.name, func(t *testing.T) {
			dm := p3DM(t)
			fixture := p3SeedPackagedSkill(t, dm, "packaged", "1.0.0")
			p3SetEmbedding(t, dm.SQLDB(), fixture.skillID)

			before := readUpdateProvenanceRow(t, dm, fixture.skillID)
			err := path.call(t, dm, fixture.skillID, "an OVERWRITTEN body")
			if err == nil {
				t.Fatal("UpdateMemory overwrote a packaged skill")
			}
			if !errors.Is(err, ErrPackageImmutable) {
				t.Errorf("error = %v, want package_immutable", err)
			}
			after := readUpdateProvenanceRow(t, dm, fixture.skillID)
			if before != after {
				t.Errorf("refused update changed the row:\n  before: %+v\n  after:  %+v", before, after)
			}
		})
	}
}
