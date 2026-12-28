package tools

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	mpminternal "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/logs"
)

func TestMpmSystemLogsHandlerBoundsRedactionAndGatewayScope(t *testing.T) {
	dm := newTestDMForTools(t)
	now := time.Now().UTC()
	if _, err := dm.SQLDB().Exec(`INSERT INTO system_audit_log
		(id,level,component,message,stack_trace,context,created_at,mpm_session_id,event_code)
		VALUES (?,?,?,?,?,?,?,?,?)`,
		"aud-tool-1", "error", "security", "Authorization: Bearer sk-tool-secret-1234567890",
		"STACK_TOOL_SECRET", `{"raw":"CONTEXT_TOOL_SECRET"}`, now.Unix()-60, "sess-tool", "auth_failure"); err != nil {
		t.Fatal(err)
	}
	ac := mpminternal.ActiveContext{FrameworkName: "mcp"}
	res, err := handleMpmSystem(dm, ac, map[string]interface{}{
		"action": "logs",
		"params": map[string]interface{}{
			"source": "audit", "limit": float64(10),
		},
	})
	if err != nil {
		t.Fatalf("logs handler: %v", err)
	}
	m, ok := res.(map[string]interface{})
	if !ok || m["success"] != true || m["read_only"] != true {
		t.Fatalf("result envelope = %#v", res)
	}
	raw, _ := json.Marshal(m)
	for _, forbidden := range []string{"sk-tool-secret", "STACK_TOOL_SECRET", "CONTEXT_TOOL_SECRET"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("logs handler leaked %q: %s", forbidden, raw)
		}
	}
	if !strings.Contains(string(raw), "aud-tool-1") {
		t.Fatalf("expected audit entry missing: %s", raw)
	}
	if _, err := handleMpmSystem(dm, ac, map[string]interface{}{
		"action": "logs", "params": map[string]interface{}{"source": "not-a-source"},
	}); err == nil {
		t.Fatal("unknown source accepted")
	}
	if _, err := handleMpmSystem(dm, ac, map[string]interface{}{
		"action": "logs", "params": map[string]interface{}{"bogus": "x"},
	}); err == nil {
		t.Fatal("unknown param accepted")
	}
	if _, err := handleMpmSystem(dm, ac, map[string]interface{}{
		"action": "logs", "params": map[string]interface{}{"limit": float64(101)},
	}); err == nil {
		t.Fatal("over-limit accepted")
	}

	// Gateway context fixes project/agent and denies local-only sources.
	gw := mpminternal.ActiveContext{FrameworkName: "mpm-gateway", SessionID: "gw-sess"}
	if _, err := handleMpmSystem(dm, gw, map[string]interface{}{
		"action": "logs", "params": map[string]interface{}{"project_id": "cpj-9999999999999999"},
	}); err == nil {
		t.Fatal("foreign project accepted in gateway scope")
	}
	gwRes, err := handleMpmSystem(dm, gw, map[string]interface{}{
		"action": "logs",
		"params": map[string]interface{}{
			"project_id": logs.FixedOmegaProjectID, "agent_id": logs.FixedOmegaAgentID,
			"source": "mirror,scheduler-journal",
		},
	})
	if err != nil {
		t.Fatalf("gateway scope logs: %v", err)
	}
	gwRaw, _ := json.Marshal(gwRes)
	if !strings.Contains(string(gwRaw), `"status":"denied"`) || !strings.Contains(string(gwRaw), "operator_only") {
		t.Fatalf("gateway local-only source not denied: %s", gwRaw)
	}

	// Large result stays under both the handler cap and the MCP spill threshold.
	for i := 0; i < 80; i++ {
		if _, err := dm.SQLDB().Exec(`INSERT INTO system_audit_log
			(id,level,component,message,created_at) VALUES (?,?,?,?,?)`,
			"aud-bulk-"+string(rune('a'+i%26))+string(rune('0'+i/26)), "warn", "bulk",
			strings.Repeat("x", 300), now.Unix()-int64(i)); err != nil {
			t.Fatal(err)
		}
	}
	big, err := handleMpmSystem(dm, ac, map[string]interface{}{
		"action": "logs", "params": map[string]interface{}{"source": "audit", "limit": float64(100)},
	})
	if err != nil {
		t.Fatal(err)
	}
	bigRaw, _ := json.Marshal(big)
	if len(bigRaw) > maxLogsResultBytes {
		t.Fatalf("logs handler result %d > cap %d", len(bigRaw), maxLogsResultBytes)
	}
	if len(bigRaw) > DefaultOutputThresholdBytes() {
		t.Fatalf("logs handler result %d exceeds MCP spill threshold %d", len(bigRaw), DefaultOutputThresholdBytes())
	}
}
