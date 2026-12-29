package main

import (
	"context"
	"io"
	"strings"
	"testing"

	core "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/tools"
)

func TestCLIArtifactResolverFullReturnsUnboundedRawContent(t *testing.T) {
	dm := newTestDMForCmd(t)
	adapter := &callArtifactResolverAdapter{dm: dm}
	ctx := context.Background()
	long := strings.Repeat("cli-adapter-full-payload ", 250)

	memID, err := dm.SaveMemory("memories", long, "", []string{"full-test"}, nil, nil, false, 5)
	if err != nil {
		t.Fatal(err)
	}
	res, err := adapter.Resolve(ctx, tools.Pointer{Kind: "memory", ID: memID}, tools.ResolveOptions{Full: true})
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(res.Reader)
	res.Reader.Close()
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != long {
		t.Fatalf("CLI full memory resolution truncated: got %d bytes, want %d", len(body), len(long))
	}
	if res.Bounded {
		t.Fatal("CLI full resolution must not report bounded")
	}

	lesson, err := dm.AddLesson(long, core.LessonType("warning"), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	lres, err := adapter.Resolve(ctx, tools.Pointer{Kind: "lesson", ID: lesson.ID}, tools.ResolveOptions{Full: true})
	if err != nil {
		t.Fatal(err)
	}
	lbody, err := io.ReadAll(lres.Reader)
	lres.Reader.Close()
	if err != nil {
		t.Fatal(err)
	}
	if string(lbody) != long {
		t.Fatalf("CLI full lesson resolution truncated: got %d bytes, want %d", len(lbody), len(long))
	}
}

func TestCLIResolveFullViaHandlerPagesCompleteContent(t *testing.T) {
	dm := newTestDMForCmd(t)
	long := "\"start\" " + strings.Repeat("cli handler full é界 ", 2200) + " \"tail\""
	id, err := dm.SaveMemory("memories", long, "", []string{"full-test"}, nil, nil, false, 5)
	if err != nil {
		t.Fatal(err)
	}
	tools.SetResolver(&callArtifactResolverAdapter{dm: dm})
	t.Cleanup(func() { tools.SetResolver(nil) })

	offset := int64(0)
	var assembled strings.Builder
	for page := 0; ; page++ {
		if page > 10 {
			t.Fatal("CLI resolve pagination did not converge")
		}
		res, err := runHandler(dm, "mpm_resolve", map[string]interface{}{
			"uri":       "mpm://memory/" + id,
			"full":      true,
			"offset":    float64(offset),
			"max_bytes": float64(7),
		})
		if err != nil {
			t.Fatal(err)
		}
		resp := res.(map[string]interface{})
		if resp["total_bytes"] != int64(len(long)) {
			t.Fatalf("total_bytes = %v, want %d", resp["total_bytes"], len(long))
		}
		got, _ := resp["content"].(string)
		if page == 0 && len(got) <= 7 {
			t.Fatalf("full=true ignored max_bytes? page bytes=%d", len(got))
		}
		assembled.WriteString(got)
		if more, _ := resp["has_more"].(bool); !more {
			break
		}
		next, _ := resp["next_offset"].(int64)
		if next <= offset {
			t.Fatalf("next_offset=%d did not advance from %d", next, offset)
		}
		offset = next
	}
	if assembled.String() != long {
		t.Fatalf("CLI handler paging mismatch: got %d bytes, want %d", assembled.Len(), len(long))
	}
}
