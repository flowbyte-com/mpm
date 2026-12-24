// wake_context_read_only_test.go — issue #364 F1 regression at the tool surface.
//
// The Claude Code SessionStart hook validates wake content before consuming the
// handoff. `read_wake_context` therefore supports a read-only preview that
// returns the rendered wake context plus the exact handoff id without marking
// that handoff read. Callers acknowledge the exact validated handoff afterwards.
package tools

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	mpminternal "github.com/flowbyte-com/mpm-core"
)

func TestWakeContextReadOnly_PreviewDoesNotConsumeAndReturnsExactHandoffID(t *testing.T) {
	dm := newTestIsolatedDM(t)
	h, err := dm.EndSession(
		"sess-readonly", "READONLY-MARKER summary", "clean",
		[]string{"READONLY-MARKER commitment"}, []string{"READONLY-MARKER question"},
	)
	if err != nil {
		t.Fatalf("EndSession: %v", err)
	}

	res, err := handleReadWakeContext(dm, mpminternal.ActiveContext{}, map[string]interface{}{
		"format":    "system-prompt",
		"read_only": true,
	})
	if err != nil {
		t.Fatalf("read-only system-prompt wake failed: %v", err)
	}
	m, ok := res.(map[string]interface{})
	if !ok {
		t.Fatalf("wake result = %T, want map", res)
	}
	if m["success"] != true {
		t.Fatalf("wake result success = %v, want true", m["success"])
	}
	if m["format"] != "system-prompt" {
		t.Fatalf("wake result format = %v, want system-prompt", m["format"])
	}
	content, _ := m["content"].(string)
	if !strings.Contains(content, "READONLY-MARKER summary") {
		t.Fatalf("read-only wake content omitted handoff summary:\n%s", content)
	}
	if got, _ := m["handoff_id"].(string); got != h.ID {
		t.Fatalf("handoff_id = %q, want exact handoff id %q", got, h.ID)
	}

	unread, err := dm.GetLatestUnreadHandoff()
	if err != nil {
		t.Fatalf("read-only wake consumed the handoff: %v", err)
	}
	if unread.ID != h.ID {
		t.Fatalf("latest unread handoff = %q, want %q", unread.ID, h.ID)
	}
	if unread.ReadAt != nil {
		t.Fatalf("read-only wake marked handoff read_at=%v", unread.ReadAt)
	}

	// The caller can now acknowledge the exact validated handoff.
	ack, err := handleMpmHandoff(dm, mpminternal.ActiveContext{}, map[string]interface{}{
		"action": "read",
		"params": map[string]interface{}{
			"handoff_id": h.ID,
			"mark_read":  true,
		},
	})
	if err != nil {
		t.Fatalf("exact handoff acknowledgement failed: %v", err)
	}
	ackMap, _ := ack.(map[string]interface{})
	if ackMap["success"] != true {
		t.Fatalf("acknowledgement success = %v, want true", ackMap["success"])
	}
	if _, err := dm.GetLatestUnreadHandoff(); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("handoff still unread after exact acknowledgement: err=%v", err)
	}
	readBack, err := dm.GetHandoffByID(h.ID)
	if err != nil {
		t.Fatalf("GetHandoffByID after acknowledgement: %v", err)
	}
	if readBack.ReadAt == nil {
		t.Fatalf("acknowledged handoff %q has nil read_at", h.ID)
	}
}

func TestWakeContextReadOnly_CompactPreviewDoesNotConsume(t *testing.T) {
	dm := newTestIsolatedDM(t)
	h, err := dm.EndSession("sess-compact-ro", "COMPACT-RO marker", "clean", nil, nil)
	if err != nil {
		t.Fatalf("EndSession: %v", err)
	}
	if _, err := handleReadWakeContext(dm, mpminternal.ActiveContext{}, map[string]interface{}{
		"projection": "compact",
		"read_only":  true,
	}); err != nil {
		t.Fatalf("compact read-only wake failed: %v", err)
	}
	unread, err := dm.GetLatestUnreadHandoff()
	if err != nil {
		t.Fatalf("compact read-only wake consumed the handoff: %v", err)
	}
	if unread.ID != h.ID {
		t.Fatalf("latest unread handoff = %q, want %q", unread.ID, h.ID)
	}
}

func TestWakeContextReadOnly_InvalidTypeRejected(t *testing.T) {
	dm := newTestIsolatedDM(t)
	for _, bad := range []interface{}{"true", 1, []interface{}{true}} {
		_, err := handleReadWakeContext(dm, mpminternal.ActiveContext{}, map[string]interface{}{
			"format":    "system-prompt",
			"read_only": bad,
		})
		if err == nil {
			t.Fatalf("non-boolean read_only (%T) must error", bad)
		}
		if !strings.Contains(err.Error(), "read_only") {
			t.Fatalf("error must mention read_only, got: %v", err)
		}
	}
}

func TestMpmContextSchema_AdvertisesReadOnlyWakePreview(t *testing.T) {
	tool, ok := ByName("mpm_context")
	if !ok {
		t.Fatal("mpm_context tool not found in Registry")
	}
	var schema struct {
		Properties struct {
			Params struct {
				Properties map[string]struct {
					Type string `json:"type"`
				} `json:"properties"`
			} `json:"params"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(tool.Schema, &schema); err != nil {
		t.Fatalf("mpm_context schema is not valid JSON: %v", err)
	}
	prop, ok := schema.Properties.Params.Properties["read_only"]
	if !ok {
		t.Fatal("mpm_context schema must advertise read_only for read-only wake preview")
	}
	if prop.Type != "boolean" {
		t.Fatalf("mpm_context.read_only.type = %q, want boolean", prop.Type)
	}
}
