// ar001b_f11_stdio_test.go — AR-001B final F11 regression.
//
// F11.1: a long-lived mpm-mcp process must refresh the canonical MPM session
// context on every call, so `mpm session allocate`/`rotate` are observed
// without restarting the server.
//
// F11.2: a PRESENT malformed explicit session_id must refuse instead of
// falling back to the canonical session and mutating it.
//
// These tests exercise the real stdio server (`mpmStdioClient`) and the real
// CLI allocate/rotate commands. No direct handler injection.
package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runMpmCLI(t *testing.T, bin, workspace, dbPath string, args ...string) string {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = append(os.Environ(),
		"MPM_WORKSPACE="+workspace,
		"MPM_DB_PATH="+dbPath,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("mpm %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func scratchpadCall(t *testing.T, c *mcpStdioClient, action string, params map[string]interface{}) map[string]interface{} {
	t.Helper()
	return c.call("tools/call", map[string]interface{}{
		"name": "mpm_scratchpad",
		"arguments": map[string]interface{}{
			"action": action,
			"params": params,
		},
	})
}

// lastLineWithPrefix tolerates earlier warning lines on stderr (mpm emits a
// permissions warning for a fresh TempDir on some hosts).
func lastLineWithPrefix(out, prefix string) string {
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, prefix) {
			return strings.TrimPrefix(line, prefix)
		}
	}
	return ""
}

func TestMCPCanonicalSessionRefreshAndScratchpadFallback(t *testing.T) {
	c, dbPath := newMCPStdioClient(t)
	workspace := filepath.Dir(filepath.Dir(filepath.Dir(dbPath)))
	mpmBin := buildMPMBinForHelpParity(t)

	// F11.1 before allocation: omitted session refuses.
	before := scratchpadCall(t, c, "flush", map[string]interface{}{"thesis": "before"})
	beforeText := c.textContent(before)
	if !strings.Contains(beforeText, "session_id is required") || !strings.Contains(beforeText, "mpm session allocate") {
		t.Fatalf("before allocation: want canonical refusal, got %q", beforeText)
	}

	// Allocate through the real CLI; the SAME MCP process must see it.
	alloc := runMpmCLI(t, mpmBin, workspace, dbPath, "session", "allocate")
	id := lastLineWithPrefix(alloc, "mpm_session_id: ")
	if !strings.HasPrefix(id, "mpm-") {
		t.Fatalf("allocate output: %q", alloc)
	}

	// read_wake_context through the same process reports the same id.
	wake := c.call("tools/call", map[string]interface{}{
		"name":      "mpm_context",
		"arguments": map[string]interface{}{"action": "read_wake_context", "params": map[string]interface{}{}},
	})
	wakeJSON := c.jsonResult(wake)
	if wakeJSON["session_current_id"] != id {
		t.Fatalf("wake session_current_id=%v, allocated=%s", wakeJSON["session_current_id"], id)
	}

	// Omitted-session flush now succeeds under the canonical id.
	flushed := scratchpadCall(t, c, "flush", map[string]interface{}{"thesis": "canonical-thesis"})
	if isErr, _ := flushed["isError"].(bool); isErr {
		t.Fatalf("omitted-session flush still refused: %s", c.textContent(flushed))
	}
	readCanonical := scratchpadCall(t, c, "read", map[string]interface{}{})
	row := c.jsonResult(readCanonical)
	if row["thesis"] != "canonical-thesis" || row["session_id"] != id {
		t.Fatalf("canonical read: %#v (want thesis canonical-thesis, session %s)", row, id)
	}

	// Explicit session remains authoritative and isolated.
	explicit := scratchpadCall(t, c, "flush", map[string]interface{}{
		"session_id": "mcp-explicit-session", "thesis": "explicit-thesis",
	})
	if isErr, _ := explicit["isError"].(bool); isErr {
		t.Fatalf("explicit flush failed: %s", c.textContent(explicit))
	}
	explicitRead := c.jsonResult(scratchpadCall(t, c, "read", map[string]interface{}{"session_id": "mcp-explicit-session"}))
	if explicitRead["thesis"] != "explicit-thesis" || explicitRead["session_id"] != "mcp-explicit-session" {
		t.Fatalf("explicit read: %#v", explicitRead)
	}

	// Malformed explicit values must refuse and leave both rows untouched.
	// The MCP schema may reject some shapes before the handler; either way
	// no scratchpad mutation is permitted.
	malformed := map[string]interface{}{
		"null":    nil,
		"number":  float64(42),
		"boolean": true,
		"array":   []interface{}{"x"},
		"object":  map[string]interface{}{"x": "y"},
	}
	for name, bad := range malformed {
		t.Run("malformed/"+name, func(t *testing.T) {
			res := scratchpadCall(t, c, "flush", map[string]interface{}{
				"session_id": bad, "thesis": "malformed-write",
			})
			if isErr, _ := res["isError"].(bool); !isErr {
				t.Fatalf("malformed %s succeeded: %s", name, c.textContent(res))
			}
			// Canonical row unchanged.
			row := c.jsonResult(scratchpadCall(t, c, "read", map[string]interface{}{}))
			if row["thesis"] != "canonical-thesis" {
				t.Fatalf("malformed %s mutated canonical: %#v", name, row)
			}
			// Explicit row unchanged.
			row = c.jsonResult(scratchpadCall(t, c, "read", map[string]interface{}{"session_id": "mcp-explicit-session"}))
			if row["thesis"] != "explicit-thesis" {
				t.Fatalf("malformed %s mutated explicit: %#v", name, row)
			}
		})
	}

	// Malformed promote must not delete the canonical row or create a memory.
	promote := scratchpadCall(t, c, "promote", map[string]interface{}{"session_id": float64(1)})
	if isErr, _ := promote["isError"].(bool); !isErr {
		t.Fatalf("malformed promote succeeded: %s", c.textContent(promote))
	}
	row = c.jsonResult(scratchpadCall(t, c, "read", map[string]interface{}{}))
	if row["thesis"] != "canonical-thesis" {
		t.Fatalf("malformed promote mutated canonical: %#v", row)
	}

	// F11.1 refresh after a supported session transition: rotate, then the
	// NEXT call in the same process must use the new canonical id.
	rotated := runMpmCLI(t, mpmBin, workspace, dbPath, "session", "rotate")
	newID := lastLineWithPrefix(rotated, "rotated mpm_session_id: ")
	if !strings.HasPrefix(newID, "mpm-") || newID == id {
		t.Fatalf("rotate output: %q", rotated)
	}
	rotatedFlush := scratchpadCall(t, c, "flush", map[string]interface{}{"thesis": "rotated-thesis"})
	if isErr, _ := rotatedFlush["isError"].(bool); isErr {
		t.Fatalf("post-rotate flush refused: %s", c.textContent(rotatedFlush))
	}
	row = c.jsonResult(scratchpadCall(t, c, "read", map[string]interface{}{}))
	if row["thesis"] != "rotated-thesis" || row["session_id"] != newID {
		t.Fatalf("post-rotate read: %#v (want session %s)", row, newID)
	}
	// The old canonical row is no longer the implicit target.
	oldRead := scratchpadCall(t, c, "read", map[string]interface{}{"session_id": id})
	if isErr, _ := oldRead["isError"].(bool); isErr {
		t.Fatalf("explicit old-session read failed: %s", c.textContent(oldRead))
	}

	// Workspace isolation: a second MCP process/workspace has no canonical
	// session and cannot see either scratchpad.
	c2, _ := newMCPStdioClient(t)
	res2 := scratchpadCall(t, c2, "read", map[string]interface{}{})
	if isErr, _ := res2["isError"].(bool); !isErr {
		t.Fatalf("second workspace unexpectedly had a canonical scratchpad: %s", c.textContent(res2))
	}
}

func TestMCPMalformedSessionNeverFallsBackWithoutCanonical(t *testing.T) {
	c, _ := newMCPStdioClient(t)
	for _, bad := range []interface{}{nil, float64(3), true, []interface{}{"x"}, map[string]interface{}{"x": "y"}} {
		res := scratchpadCall(t, c, "flush", map[string]interface{}{
			"session_id": bad, "thesis": "must-not-write",
		})
		if isErr, _ := res["isError"].(bool); !isErr {
			data, _ := json.Marshal(res)
			t.Fatalf("malformed session without canonical succeeded: %s", data)
		}
	}
}
