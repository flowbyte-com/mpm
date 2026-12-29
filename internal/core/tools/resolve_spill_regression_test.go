package tools

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	mpminternal "github.com/flowbyte-com/mpm-core"
)

type largeContentResolver struct {
	content string
}

func (r *largeContentResolver) Resolve(_ context.Context, p Pointer, _ ResolveOptions) (Resolution, error) {
	return Resolution{
		Pointer:     "mpm://blob/" + p.ID,
		ContentType: "application/json",
		Reader:      io.NopCloser(strings.NewReader(r.content)),
		Bounded:     false,
	}, nil
}

// TestMpmResolveResponseBoundedBelowSpillThreshold pins the #338 recursive
// spill defect: resolving a spilled blob returned a resolve result larger
// than the MCP spill threshold, which the transport spilled to another blob
// pointer (and on repeat grew again). The resolve handler must bound its own
// response below the threshold and mark it bounded instead of emitting an
// oversize payload for the transport to spill recursively.
func TestMpmResolveResponseBoundedBelowSpillThreshold(t *testing.T) {
	content := strings.Repeat("quoted \"payload\" ABCDEFGHIJ ", 1200) // >30 KB JSON-escaped
	saved := globalResolver
	globalResolver = &largeContentResolver{content: content}
	t.Cleanup(func() { globalResolver = saved })

	out, err := handleMpmResolve(nil, mpminternal.ActiveContext{}, map[string]interface{}{
		"uri": "mpm://blob/11111111-2222-3333-4444-555555555555",
	})
	if err != nil {
		t.Fatal(err)
	}
	resp, ok := out.(map[string]interface{})
	if !ok {
		t.Fatalf("resolve returned %T", out)
	}
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) >= DefaultOutputThresholdBytes() {
		t.Fatalf("resolve response = %d bytes, want below spill threshold %d", len(raw), DefaultOutputThresholdBytes())
	}
	if resp["bounded"] != true {
		t.Fatalf("bounded = %v, want true for trimmed resolve response", resp["bounded"])
	}
	got, _ := resp["content"].(string)
	if got == "" || len(got) >= len(content) {
		t.Fatalf("content was not bounded: len(got)=%d len(orig)=%d", len(got), len(content))
	}
	if !strings.HasPrefix(content, got) {
		t.Fatal("bounded content is not a prefix of the resolved payload")
	}
}
