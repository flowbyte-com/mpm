package tools

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"unicode/utf8"

	mpminternal "github.com/flowbyte-com/mpm-core"
)

func resolveMapForTest(t *testing.T, payload map[string]interface{}) map[string]interface{} {
	t.Helper()
	out, err := handleMpmResolve(nil, mpminternal.ActiveContext{}, payload)
	if err != nil {
		t.Fatalf("resolve %v: %v", payload, err)
	}
	resp, ok := out.(map[string]interface{})
	if !ok {
		t.Fatalf("resolve returned %T", out)
	}
	return resp
}

func resolveInt64Field(t *testing.T, resp map[string]interface{}, key string) int64 {
	t.Helper()
	v, ok := resp[key].(int64)
	if !ok {
		t.Fatalf("%s = %#v (%T), want int64", key, resp[key], resp[key])
	}
	return v
}

func resolveBoolField(t *testing.T, resp map[string]interface{}, key string) bool {
	t.Helper()
	v, ok := resp[key].(bool)
	if !ok {
		t.Fatalf("%s = %#v (%T), want bool", key, resp[key], resp[key])
	}
	return v
}

func assertResolveBelowSpillThreshold(t *testing.T, resp map[string]interface{}) {
	t.Helper()
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) >= DefaultOutputThresholdBytes() {
		t.Fatalf("resolve response = %d bytes, want below spill threshold %d", len(raw), DefaultOutputThresholdBytes())
	}
}

func TestResolveFullTruePagesCompleteContentRecoverably(t *testing.T) {
	// Quote-heavy UTF-8 content forces JSON escaping overhead in addition to
	// raw byte size, so a single full=true response cannot fit inline.
	content := "\"start\" " + strings.Repeat("é\"quoted\" 界 ", 2500) + " \"tail\""
	if len(content) < 30000 {
		t.Fatalf("fixture too small: %d", len(content))
	}
	saved := globalResolver
	globalResolver = &largeContentResolver{content: content}
	t.Cleanup(func() { globalResolver = saved })

	const uri = "mpm://blob/11111111-2222-3333-4444-555555555555"
	offset := int64(0)
	var assembled strings.Builder
	for page := 0; ; page++ {
		if page > 20 {
			t.Fatal("pagination did not converge")
		}
		resp := resolveMapForTest(t, map[string]interface{}{
			"uri":       uri,
			"full":      true,
			"offset":    float64(offset),
			"max_bytes": float64(10), // full=true must bypass this cap
		})
		assertResolveBelowSpillThreshold(t, resp)
		if resolveInt64Field(t, resp, "total_bytes") != int64(len(content)) {
			t.Fatalf("total_bytes = %v, want %d", resp["total_bytes"], len(content))
		}
		if resolveInt64Field(t, resp, "offset") != offset {
			t.Fatalf("offset = %v, want %d", resp["offset"], offset)
		}
		got, _ := resp["content"].(string)
		if !utf8.ValidString(got) {
			t.Fatalf("page %d content is not valid UTF-8", page)
		}
		if page == 0 && len(got) <= 10 {
			t.Fatalf("full=true honored max_bytes cap: page bytes = %d", len(got))
		}
		if br, _ := resp["bytes_returned"].(int); br != len(got) {
			t.Fatalf("bytes_returned = %v, want %d", resp["bytes_returned"], len(got))
		}
		next := resolveInt64Field(t, resp, "next_offset")
		if next != offset+int64(len(got)) {
			t.Fatalf("next_offset = %d, want %d", next, offset+int64(len(got)))
		}
		hasMore := resolveBoolField(t, resp, "has_more")
		bounded := resolveBoolField(t, resp, "bounded")
		if bounded != hasMore {
			t.Fatalf("bounded = %v, has_more = %v", bounded, hasMore)
		}
		if hasMore && len(got) == 0 {
			t.Fatal("has_more=true with empty page cannot make progress")
		}
		assembled.WriteString(got)
		if !hasMore {
			break
		}
		offset = next
	}
	if assembled.String() != content {
		t.Fatalf("reassembled content mismatch: got %d bytes, want %d", assembled.Len(), len(content))
	}
}

func TestResolveLargeMaxBytesRecoverableInPages(t *testing.T) {
	content := strings.Repeat("partial max_bytes payload ", 1200)
	saved := globalResolver
	globalResolver = &largeContentResolver{content: content}
	t.Cleanup(func() { globalResolver = saved })

	const uri = "mpm://blob/22222222-2222-3333-4444-555555555555"
	offset := int64(0)
	var assembled strings.Builder
	for page := 0; ; page++ {
		if page > 10 {
			t.Fatal("pagination did not converge")
		}
		resp := resolveMapForTest(t, map[string]interface{}{
			"uri":       uri,
			"offset":    float64(offset),
			"max_bytes": float64(20000),
		})
		assertResolveBelowSpillThreshold(t, resp)
		got, _ := resp["content"].(string)
		if len(got) > 20000 {
			t.Fatalf("page %d returned %d bytes > max_bytes 20000", page, len(got))
		}
		assembled.WriteString(got)
		if !resolveBoolField(t, resp, "has_more") {
			break
		}
		next := resolveInt64Field(t, resp, "next_offset")
		if next <= offset {
			t.Fatalf("next_offset=%d did not advance from %d", next, offset)
		}
		offset = next
	}
	if assembled.String() != content {
		t.Fatalf("reassembled content mismatch: got %d bytes, want %d", assembled.Len(), len(content))
	}
}

func TestResolveDefaultProjectionExposesRecoveryPagination(t *testing.T) {
	content := strings.Repeat("default page slice ", 2000)
	saved := globalResolver
	globalResolver = &largeContentResolver{content: content}
	t.Cleanup(func() { globalResolver = saved })

	resp := resolveMapForTest(t, map[string]interface{}{
		"uri": "mpm://blob/33333333-2222-3333-4444-555555555555",
	})
	assertResolveBelowSpillThreshold(t, resp)
	if !resolveBoolField(t, resp, "bounded") {
		t.Fatal("oversized default response not marked bounded")
	}
	if !resolveBoolField(t, resp, "has_more") {
		t.Fatal("oversized default response missing has_more")
	}
	next := resolveInt64Field(t, resp, "next_offset")
	if next <= 0 || resolveInt64Field(t, resp, "total_bytes") != int64(len(content)) {
		t.Fatalf("pagination fields = offset %v next %v total %v", resp["offset"], resp["next_offset"], resp["total_bytes"])
	}
	// Recovery via explicit offset is available on the default path too.
	nextResp := resolveMapForTest(t, map[string]interface{}{
		"uri":    "mpm://blob/33333333-2222-3333-4444-555555555555",
		"offset": float64(next),
	})
	second, _ := nextResp["content"].(string)
	if second == "" || !strings.HasPrefix(content[next:], second) {
		t.Fatalf("offset recovery did not continue at %d", next)
	}
}

func TestResolveRejectsInvalidOffset(t *testing.T) {
	saved := globalResolver
	globalResolver = &largeContentResolver{content: "short"}
	t.Cleanup(func() { globalResolver = saved })
	for _, bad := range []interface{}{float64(-1), float64(1.5), "3", true} {
		_, err := handleMpmResolve(nil, mpminternal.ActiveContext{}, map[string]interface{}{
			"uri":    "mpm://blob/44444444-2222-3333-4444-555555555555",
			"offset": bad,
		})
		if err == nil {
			t.Fatalf("offset %#v was accepted", bad)
		}
	}
}

func TestMpmResolveContractDocumentsBoundedPaging(t *testing.T) {
	tool, ok := ByName("mpm_resolve")
	if !ok {
		t.Fatal("mpm_resolve missing from registry")
	}
	for _, want := range []string{"full=true", "next_offset", "has_more", "bounded"} {
		if !strings.Contains(tool.Description, want) {
			t.Errorf("mpm_resolve description missing %q", want)
		}
	}
	schema := string(tool.Schema)
	for _, want := range []string{`"offset"`, `"full"`, `"max_bytes"`} {
		if !strings.Contains(schema, want) {
			t.Errorf("mpm_resolve schema missing %q: %s", want, schema)
		}
	}
}

type hugeMetadataResolver struct {
	content  string
	metadata map[string]interface{}
}

func (r *hugeMetadataResolver) Resolve(_ context.Context, p Pointer, _ ResolveOptions) (Resolution, error) {
	return Resolution{
		Pointer:     "mpm://memory/" + p.ID,
		ContentType: "text/plain",
		Reader:      io.NopCloser(strings.NewReader(r.content)),
		Metadata:    r.metadata,
	}, nil
}

func TestResolveDropsOversizedMetadataToPreserveContentProgress(t *testing.T) {
	saved := globalResolver
	globalResolver = &hugeMetadataResolver{
		content:  "payload-content",
		metadata: map[string]interface{}{"id": "m1", "blob_metadata": strings.Repeat("M", 30000)},
	}
	t.Cleanup(func() { globalResolver = saved })

	resp := resolveMapForTest(t, map[string]interface{}{
		"uri":  "mpm://memory/5555555555555555",
		"full": true,
	})
	assertResolveBelowSpillThreshold(t, resp)
	if got, _ := resp["content"].(string); got != "payload-content" {
		t.Fatalf("content = %q, want payload-content", got)
	}
	if _, ok := resp["metadata"]; ok {
		t.Fatal("oversized metadata was not dropped to preserve bounded progress")
	}
	if resolveBoolField(t, resp, "has_more") {
		t.Fatal("single-page content reported has_more")
	}
}
