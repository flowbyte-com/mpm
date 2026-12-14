package tools

// MH-001C3-B: truthful semantic-channel outcome on mpm_memory/MCP.
// Adversarial provider errors contain synthetic secret markers that must
// never escape into a public response.

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	mpminternal "github.com/flowbyte-com/mpm-core"
)

type c3bOKProvider struct{ vec []float32 }

func (p c3bOKProvider) Embed(string) ([]float32, error) { return p.vec, nil }
func (p c3bOKProvider) Name() string                    { return "c3b-ok-v1" }

type c3bFailProvider struct{ err error }

func (p c3bFailProvider) Embed(string) ([]float32, error) { return nil, p.err }
func (p c3bFailProvider) Name() string                    { return "c3b-fail-v1" }

func c3bPin(t *testing.T, cfg *mpminternal.EmbeddingConfig) {
	t.Helper()
	prev := mpminternal.SetEmbedConfigForTest(cfg)
	t.Cleanup(func() {
		if prev != nil {
			mpminternal.SetEmbedConfigForTest(prev)
		} else {
			mpminternal.ResetEmbedConfigForTest()
		}
	})
}

func c3bSeed(t *testing.T, dm *mpminternal.DatabaseManager, id, content string, withEmbedding bool) {
	t.Helper()
	if !withEmbedding {
		_, err := dm.SQLDB().Exec(`INSERT INTO memories(id,collection,content,tags,metadata,created_at,weight,reinforcement_count) VALUES(?, 'memories', ?, '[]', '{}', 1000, 1, 0)`, id, content)
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	emb, _ := json.Marshal([]float32{1, 0, 0})
	_, err := dm.SQLDB().Exec(`INSERT INTO memories(id,collection,content,tags,metadata,created_at,weight,reinforcement_count,embedding,embedding_source,embedding_dimension,embedding_model) VALUES(?, 'memories', ?, '[]', '{}', 1000, 1, 0, ?, 'provider', 3, ?)`,
		id, content, string(emb), mpminternal.CurrentEmbeddingFingerprint().Model)
	if err != nil {
		t.Fatal(err)
	}
}

func c3bQuery(t *testing.T, dm *mpminternal.DatabaseManager, payload map[string]interface{}) (map[string]interface{}, string) {
	t.Helper()
	tool, ok := ByName("mpm_memory")
	if !ok {
		t.Fatal("mpm_memory not registered")
	}
	res, err := tool.Handler(dm, mpminternal.ActiveContext{}, payload)
	if err != nil {
		t.Fatal(err)
	}
	m, ok := res.(map[string]interface{})
	if !ok {
		t.Fatalf("response shape %T", res)
	}
	b, _ := json.Marshal(m)
	return m, string(b)
}

func c3bChannel(t *testing.T, resp map[string]interface{}) map[string]interface{} {
	t.Helper()
	raw, _ := json.Marshal(resp)
	var doc map[string]interface{}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	ret, ok := doc["retrieval"].(map[string]interface{})
	if !ok {
		t.Fatalf("retrieval block missing: %v", doc)
	}
	ch, ok := ret["vector_channel"].(map[string]interface{})
	if !ok {
		t.Fatalf("vector_channel missing: %v", ret)
	}
	return ch
}

func TestC3BChannelSuccessAndNoCandidates(t *testing.T) {
	dm := newTestDMForTools(t)
	c3bPin(t, &mpminternal.EmbeddingConfig{
		Source: mpminternal.EmbeddingSourceProfile, ProviderName: "c3b-ok-v1",
		Provider: c3bOKProvider{vec: []float32{1, 0, 0}}, Status: mpminternal.EmbeddingStatusConfigured,
	})
	c3bSeed(t, dm, "C3B-ok", "c3bqx lexical target", true)
	resp, _ := c3bQuery(t, dm, map[string]interface{}{"action": "query", "params": map[string]interface{}{"query": "c3bqx", "limit": 5, "scope": "local"}})
	ch := c3bChannel(t, resp)
	if ch["status"] != "executed" {
		t.Fatalf("successful channel status=%v", ch)
	}
	// No compatible embeddings: lexical rows only, semantic arm executed
	// successfully with zero candidates.
	dm2 := newTestDMForTools(t)
	c3bSeed(t, dm2, "C3B-none", "c3bqz lexical only", false)
	resp2, _ := c3bQuery(t, dm2, map[string]interface{}{"action": "query", "params": map[string]interface{}{"query": "c3bqz", "limit": 5, "scope": "local"}})
	ch2 := c3bChannel(t, resp2)
	if ch2["status"] != "no_candidates" {
		t.Fatalf("zero-candidate channel status=%v", ch2)
	}
}

func TestC3BChannelFailureWithSecretRedaction(t *testing.T) {
	const marker = "C3B-SECRET-sk-9f8e7d-Authorization-Bearer-xyz"
	errText := "provider request failed: api_key=" + marker + " base_url=https://secret.invalid/v1 body=" + marker
	dm := newTestDMForTools(t)
	c3bSeed(t, dm, "C3B-fail", "c3brx lexical target", false)
	c3bPin(t, &mpminternal.EmbeddingConfig{
		Source: mpminternal.EmbeddingSourceProfile, ProviderName: "c3b-fail-v1",
		Provider: c3bFailProvider{err: errors.New(errText)}, Status: mpminternal.EmbeddingStatusConfigured,
	})
	resp, raw := c3bQuery(t, dm, map[string]interface{}{"action": "query", "params": map[string]interface{}{"query": "c3brx", "limit": 5, "scope": "local"}})
	ch := c3bChannel(t, resp)
	if ch["status"] != "failed" || ch["reason"] != "provider_error" {
		t.Fatalf("failed channel status=%v", ch)
	}
	for _, leaked := range []string{marker, "api_key=", "Authorization", "secret.invalid", "body="} {
		if strings.Contains(raw, leaked) {
			t.Fatalf("public response leaked %q: %s", leaked, raw)
		}
	}
	// Lexical fallback still returned the candidate with unchanged provenance.
	if resp["count"] != 1 {
		t.Fatalf("fallback count=%v", resp["count"])
	}
	_, rawDoc := c3bQuery(t, dm, map[string]interface{}{"action": "query", "params": map[string]interface{}{"query": "c3brx", "limit": 5, "scope": "local"}})
	var doc map[string]interface{}
	_ = json.Unmarshal([]byte(rawDoc), &doc)
	ret := doc["retrieval"].(map[string]interface{})
	if ret["sources"].(map[string]interface{})["fts5"] != float64(1) {
		t.Fatalf("lexical fallback provenance changed: %v", ret)
	}
}

func TestC3BChannelUnavailableNotRequestedAndEmpty(t *testing.T) {
	dm := newTestDMForTools(t)
	c3bSeed(t, dm, "C3B-na", "c3bsx lexical target", false)
	c3bPin(t, &mpminternal.EmbeddingConfig{
		Source: mpminternal.EmbeddingSourceAbsent, ProviderName: "null",
		Provider: mpminternal.NullProvider{}, Status: mpminternal.EmbeddingStatusNull,
	})
	resp, _ := c3bQuery(t, dm, map[string]interface{}{"action": "query", "params": map[string]interface{}{"query": "c3bsx", "limit": 5, "scope": "local"}})
	if ch := c3bChannel(t, resp); ch["status"] != "unavailable" {
		t.Fatalf("unconfigured channel status=%v", ch)
	}

	c3bPin(t, &mpminternal.EmbeddingConfig{
		Source: mpminternal.EmbeddingSourceDisabled, ProviderName: "null",
		Provider: mpminternal.NullProvider{}, Status: mpminternal.EmbeddingStatusNull, IntentionallyDisabled: true,
	})
	resp, _ = c3bQuery(t, dm, map[string]interface{}{"action": "query", "params": map[string]interface{}{"query": "c3bsx", "limit": 5, "scope": "local"}})
	if ch := c3bChannel(t, resp); ch["status"] != "not_requested" {
		t.Fatalf("disabled channel status=%v", ch)
	}

	c3bPin(t, &mpminternal.EmbeddingConfig{
		Source: mpminternal.EmbeddingSourceProfile, ProviderName: "c3b-ok-v1",
		Provider: c3bOKProvider{vec: []float32{1, 0, 0}}, Status: mpminternal.EmbeddingStatusConfigured,
	})
	resp, _ = c3bQuery(t, dm, map[string]interface{}{"action": "query", "params": map[string]interface{}{"query": "c3bsx", "limit": 5, "scope": "shared"}})
	if ch := c3bChannel(t, resp); ch["status"] != "not_requested" || ch["reason"] != "keyword_only_scope" {
		t.Fatalf("keyword-only scope status=%v", ch)
	}
}

func TestC3BRowsUnchangedByOutcomeMetadata(t *testing.T) {
	dm := newTestDMForTools(t)
	c3bSeed(t, dm, "C3B-same", "c3btx identical retrieval", false)
	c3bPin(t, &mpminternal.EmbeddingConfig{
		Source: mpminternal.EmbeddingSourceAbsent, ProviderName: "null",
		Provider: mpminternal.NullProvider{}, Status: mpminternal.EmbeddingStatusNull,
	})
	legacy, err := dm.HybridSearchMemories("c3btx", "", 5, "local")
	if err != nil {
		t.Fatal(err)
	}
	withOutcome, err := dm.HybridSearchMemoriesOutcome("c3btx", "", 5, "local")
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(legacy)
	b, _ := json.Marshal(withOutcome.Rows)
	if string(a) != string(b) {
		t.Fatalf("outcome metadata changed rows:\n%s\n%s", a, b)
	}
}

func TestC3BWhitespaceAndEmptyQueryContract(t *testing.T) {
	dm := newTestDMForTools(t)
	tool, _ := ByName("mpm_memory")
	_, err := tool.Handler(dm, mpminternal.ActiveContext{}, map[string]interface{}{
		"action": "query", "params": map[string]interface{}{"query": ""},
	})
	if err == nil {
		t.Fatal("empty query must remain rejected by the existing contract")
	}
	// Whitespace-only is not an empty string under the current public
	// contract; its behaviour is recorded, notchanged here.
	resp, _ := c3bQuery(t, dm, map[string]interface{}{"action": "query", "params": map[string]interface{}{"query": "   ", "limit": 5, "scope": "local"}})
	t.Logf("whitespace-only query response count=%v", resp["count"])
}
