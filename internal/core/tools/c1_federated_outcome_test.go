package tools

// MH-001C3-B Correction 001: federated channel outcome acceptance matrix.
import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	mpminternal "github.com/flowbyte-com/mpm-core"
)

const c1Secret = "C1-SK-secret-sk-9944-Authorization-Bearer-secret"

type c1MatrixProvider struct {
	queryCalls int
	failLocal  bool
	failShared bool
	vec        []float32
}

func (p *c1MatrixProvider) Embed(text string) ([]float32, error) {
	if text == "x" {
		return []float32{1, 0, 0}, nil // fingerprint probe always succeeds
	}
	p.queryCalls++
	fail := (p.queryCalls == 1 && p.failLocal) || (p.queryCalls == 2 && p.failShared)
	if fail {
		return nil, errors.New("provider failed: api_key=" + c1Secret + " body=" + c1Secret)
	}
	return p.vec, nil
}
func (p *c1MatrixProvider) Name() string { return "c1-matrix-v1" }

func c1SeedFederated(t *testing.T, dm *mpminternal.DatabaseManager, withLocal, withShared bool) {
	t.Helper()
	emb, _ := json.Marshal([]float32{1, 0, 0})
	model := mpminternal.CurrentEmbeddingFingerprint().Model
	if withLocal {
		_, err := dm.SQLDB().Exec(`INSERT INTO memories(id,collection,content,tags,metadata,created_at,weight,reinforcement_count,embedding,embedding_source,embedding_dimension,embedding_model) VALUES('C1F-local','memories','c1fqx local','[]','{}',1000,1,0,?,'provider',3,?)`, string(emb), model)
		if err != nil {
			t.Fatal(err)
		}
	}
	if withShared {
		_, err := dm.SQLDB().Exec(`INSERT INTO shared.memories(id,collection,content,tags,weight,is_global,created_at,embedding,embedding_source,embedding_dimension,embedding_model) VALUES('C1F-shared','rules','c1fqx shared','[]',5,1,1000,?,'provider',3,?)`, string(emb), model)
		if err != nil {
			t.Fatal(err)
		}
	}
}

func c1Public(t *testing.T, dm *mpminternal.DatabaseManager, params map[string]interface{}, projection string) (map[string]interface{}, string) {
	t.Helper()
	p := map[string]interface{}{"query": "c1fqx", "limit": 5}
	for k, v := range params {
		p[k] = v
	}
	if projection != "" {
		p["projection"] = projection
	}
	tool, _ := ByName("mpm_memory")
	res, err := tool.Handler(dm, mpminternal.ActiveContext{}, map[string]interface{}{"action": "query", "params": p})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(res)
	var doc map[string]interface{}
	_ = json.Unmarshal(raw, &doc)
	return doc, string(raw)
}

func c1Ret(t *testing.T, doc map[string]interface{}) map[string]interface{} {
	t.Helper()
	ret, ok := doc["retrieval"].(map[string]interface{})
	if !ok {
		t.Fatalf("retrieval missing: %v", doc)
	}
	return ret
}

func c1Ch(t *testing.T, ret map[string]interface{}, key string) map[string]interface{} {
	t.Helper()
	ch, ok := ret[key].(map[string]interface{})
	if !ok {
		t.Fatalf("%s missing: %v", key, ret)
	}
	return ch
}

func TestC1FederatedOutcomeMatrix(t *testing.T) {
	cases := []struct {
		name                 string
		failLocal, failShared bool
		localVec, sharedVec   bool
		wantStatus            string
		wantLocal, wantShared string
	}{
		{"both_executed", false, false, true, true, "executed", "executed", "executed"},
		{"local_ok_shared_failed", false, true, true, true, "failed", "executed", "failed"},
		{"local_failed_shared_ok", true, false, true, true, "failed", "failed", "executed"},
		{"both_failed", true, true, true, true, "failed", "failed", "failed"},
		{"local_zero_shared_candidates", false, false, false, true, "executed", "no_candidates", "executed"},
		{"local_candidates_shared_zero", false, false, true, false, "executed", "executed", "no_candidates"},
		{"both_zero", false, false, false, false, "no_candidates", "no_candidates", "no_candidates"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dm := newTestSharedDM(t)
			p := &c1MatrixProvider{vec: []float32{1, 0, 0}, failLocal: tc.failLocal, failShared: tc.failShared}
			prev := mpminternal.SetEmbedConfigForTest(&mpminternal.EmbeddingConfig{
				Source: mpminternal.EmbeddingSourceProfile, ProviderName: p.Name(), Provider: p, Status: mpminternal.EmbeddingStatusConfigured,
			})
			t.Cleanup(func() { mpminternal.SetEmbedConfigForTest(prev) })
			c1SeedFederated(t, dm, tc.localVec, tc.sharedVec)
			doc, raw := c1Public(t, dm, map[string]interface{}{}, "")
			ret := c1Ret(t, doc)
			ch := c1Ch(t, ret, "vector_channel")
			arms := c1Ch(t, ret, "vector_channel_arms")
			local := c1Ch(t, arms, "local")
			shared := c1Ch(t, arms, "shared")
			if ch["status"] != tc.wantStatus || local["status"] != tc.wantLocal || shared["status"] != tc.wantShared {
				t.Fatalf("status aggregate=%v local=%v shared=%v want %s/%s/%s", ch, local, shared, tc.wantStatus, tc.wantLocal, tc.wantShared)
			}
			if strings.Contains(raw, c1Secret) || strings.Contains(raw, "api_key=") || strings.Contains(raw, "Authorization") {
				t.Fatalf("secret leaked: %s", raw)
			}
			if p.queryCalls != 2 {
				t.Fatalf("provider query calls=%d want 2", p.queryCalls)
			}
		})
	}
}

func TestC1FederatedDisabledUnconfiguredAndScopes(t *testing.T) {
	dm := newTestSharedDM(t)
	c1SeedFederated(t, dm, true, true)
	for _, tc := range []struct {
		name, status, reason string
		cfg                  *mpminternal.EmbeddingConfig
	}{
		{"unconfigured", "unavailable", "no_provider", &mpminternal.EmbeddingConfig{Source: mpminternal.EmbeddingSourceAbsent, ProviderName: "null", Provider: mpminternal.NullProvider{}, Status: mpminternal.EmbeddingStatusNull}},
		{"disabled", "not_requested", "intentionally_disabled", &mpminternal.EmbeddingConfig{Source: mpminternal.EmbeddingSourceDisabled, ProviderName: "null", Provider: mpminternal.NullProvider{}, Status: mpminternal.EmbeddingStatusNull, IntentionallyDisabled: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prev := mpminternal.SetEmbedConfigForTest(tc.cfg)
			defer mpminternal.SetEmbedConfigForTest(prev)
			doc, _ := c1Public(t, dm, map[string]interface{}{}, "")
			ret := c1Ret(t, doc)
			ch := c1Ch(t, ret, "vector_channel")
			if ch["status"] != tc.status || ch["reason"] != tc.reason {
				t.Fatalf("status=%v want %s/%s", ch, tc.status, tc.reason)
			}
		})
	}
	p := &c1MatrixProvider{vec: []float32{1, 0, 0}}
	prev := mpminternal.SetEmbedConfigForTest(&mpminternal.EmbeddingConfig{Source: mpminternal.EmbeddingSourceProfile, ProviderName: p.Name(), Provider: p, Status: mpminternal.EmbeddingStatusConfigured})
	defer mpminternal.SetEmbedConfigForTest(prev)
	for _, params := range []map[string]interface{}{{"scope": "all"}, {}} {
		doc, _ := c1Public(t, dm, params, "full")
		ret := c1Ret(t, doc)
		if _, ok := ret["vector_channel_arms"]; !ok {
			t.Fatalf("federated arms missing for params %v", params)
		}
	}
	// Regression controls: local and keyword-only shared.
	for _, params := range []map[string]interface{}{{"scope": "local"}, {"scope": "shared"}} {
		doc, _ := c1Public(t, dm, params, "")
		ret := c1Ret(t, doc)
		if _, ok := ret["vector_channel_arms"]; ok {
			t.Fatalf("non-federated scope must not carry arms: %v", params)
		}
	}
}

func TestC1CandidatePreservationInFederatedPath(t *testing.T) {
	dm := newTestSharedDM(t)
	p := &c1MatrixProvider{vec: []float32{1, 0, 0}}
	prev := mpminternal.SetEmbedConfigForTest(&mpminternal.EmbeddingConfig{Source: mpminternal.EmbeddingSourceProfile, ProviderName: p.Name(), Provider: p, Status: mpminternal.EmbeddingStatusConfigured})
	defer mpminternal.SetEmbedConfigForTest(prev)
	c1SeedFederated(t, dm, true, true)
	legacy, err := dm.HybridSearchMemories("c1fqx", "", 5, "all")
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := dm.HybridSearchMemoriesOutcome("c1fqx", "", 5, "all")
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(legacy)
	b, _ := json.Marshal(outcome.Rows)
	if string(a) != string(b) {
		t.Fatalf("federated candidates changed:\n%s\n%s", a, b)
	}
}
