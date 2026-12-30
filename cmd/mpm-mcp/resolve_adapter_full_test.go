package main

import (
	"context"
	"io"
	"strings"
	"testing"

	core "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/tools"
)

func TestArtifactResolverFullReturnsUnboundedRawContent(t *testing.T) {
	dm := newIsolatedTestDM(t)
	adapter := &artifactResolverAdapter{dm: dm}
	ctx := context.Background()

	long := strings.Repeat("adapter-full-payload ", 200) // ~4.2 KB
	memID, err := dm.SaveMemory("memories", long, "", []string{"full-test"}, nil, nil, false, 5)
	if err != nil {
		t.Fatal(err)
	}
	lesson, err := dm.AddLesson(long, core.LessonType("warning"), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	theoryID, err := dm.SaveMemory("theories", long, "", []string{"full-test"}, nil, nil, false, 5)
	if err != nil {
		t.Fatal(err)
	}
	work, err := dm.CreateWorkWithContext("full-title", long, "session-full-test", core.ActiveContext{})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		ptr  tools.Pointer
		want string
	}{
		{"memory", tools.Pointer{Kind: "memory", ID: memID}, long},
		{"lesson", tools.Pointer{Kind: "lesson", ID: lesson.ID}, long},
		{"theory", tools.Pointer{Kind: "theory", ID: theoryID}, long},
		{"work", tools.Pointer{Kind: "work", ID: work.ID}, "full-title\n\n" + long},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := adapter.Resolve(ctx, tc.ptr, tools.ResolveOptions{Full: true})
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(res.Reader)
			res.Reader.Close()
			if err != nil {
				t.Fatal(err)
			}
			if string(body) != tc.want {
				t.Fatalf("full resolution truncated: got %d bytes, want %d", len(body), len(tc.want))
			}
			if res.Bounded {
				t.Fatal("full resolution must not report bounded")
			}

			bounded, err := adapter.Resolve(ctx, tc.ptr, tools.ResolveOptions{})
			if err != nil {
				t.Fatal(err)
			}
			short, err := io.ReadAll(bounded.Reader)
			bounded.Reader.Close()
			if err != nil {
				t.Fatal(err)
			}
			if !bounded.Bounded || len(short) >= len(tc.want) {
				t.Fatalf("default resolution not bounded: bounded=%v bytes=%d", bounded.Bounded, len(short))
			}
		})
	}
}
