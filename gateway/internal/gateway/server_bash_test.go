package gateway

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/flowbyte-com/mpm-gateway/internal/audit"
	"github.com/flowbyte-com/mpm-gateway/internal/config"
)

func bashTestServer(t *testing.T, rb *config.RemoteBash) (*Server, string, string) {
	t.Helper()
	root := t.TempDir()
	ws := filepath.Join(root, "ws")
	if err := os.MkdirAll(ws, 0700); err != nil {
		t.Fatal(err)
	}
	auditDir := filepath.Join(root, "audit")
	if err := os.MkdirAll(auditDir, 0700); err != nil {
		t.Fatal(err)
	}
	auditPath := filepath.Join(auditDir, "gateway.log")
	cfg := &config.Config{
		Mode: config.ModeSyntheticPilot,
		Backend: config.Backend{
			Workspace: root, PilotRoot: root, DBPath: filepath.Join(root, "src/db/mpm.db"),
			SessionID: "gw-bash-test",
		},
		Identity:   config.Identity{AgentID: "omega", ProjectID: "cpj-f2fe1ca0fc4475d6", Address: "omega"},
		Operations: []string{"omega_bash_run"},
		RemoteBash: rb,
		Transports: config.Transports{Stdio: config.Stdio{Enabled: true}},
		Limits:     config.Limits{MaxQueryChars: 300, DefaultLimit: 10, MaxLimit: 25, MaxRequestBytes: 8192, MaxResponseBytes: 32768, BackendTimeoutMs: 30000, MaxConcurrency: 8},
		Audit:      config.Audit{Path: auditPath},
		Isolation:  config.Isolation{Backend: "bubblewrap"},
	}
	if rb != nil && len(rb.ApprovedWorkspaces) == 0 {
		rb.ApprovedWorkspaces = []config.RemoteBashWorkspace{{Name: "mpm", Path: ws}}
	}
	log, err := audit.Open(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })
	return New(cfg, nil, log, ""), root, auditPath
}

func callBash(t *testing.T, s *Server, args map[string]interface{}) *mcp.CallToolResult {
	t.Helper()
	h := s.handle("omega_bash_run")
	res, err := h(context.Background(), mcp.CallToolRequest{Params: mcp.CallToolParams{Name: "omega_bash_run", Arguments: args}})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func resultTextOf(res *mcp.CallToolResult) string {
	var sb strings.Builder
	for _, c := range res.Content {
		if t, ok := c.(mcp.TextContent); ok {
			sb.WriteString(t.Text)
		}
	}
	return sb.String()
}

func TestRemoteBashOutcomeAllowlist(t *testing.T) {
	if outcomeFor("omega_bash_run", false) != "" {
		t.Fatal("refused remote bash must not record a success outcome")
	}
	if got := outcomeFor("omega_bash_run", true); got != audit.OutcomeRemoteBashRun {
		t.Fatalf("remote bash outcome = %q", got)
	}
}

func TestRemoteBashDefaultOffRefusedAndAuditedMetadataOnly(t *testing.T) {
	rb := &config.RemoteBash{
		Identity: config.RemoteBashIdentity{Name: "mpm-remote-bash", UID: 4242, GID: 4242},
	}
	s, _, auditPath := bashTestServer(t, rb)
	res := callBash(t, s, map[string]interface{}{"workspace": "mpm", "command": "printf 'out-%s\\n' hidden"})
	if !res.IsError {
		t.Fatal("default-off remote bash was not refused")
	}
	if !strings.Contains(resultTextOf(res), "disabled") {
		t.Fatalf("refusal missing disabled reason: %s", resultTextOf(res))
	}
	raw, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(strings.Split(strings.TrimSpace(string(raw)), "\n")[0])
	if strings.Contains(line, "printf") || strings.Contains(line, "out-hidden") {
		t.Fatalf("gateway audit leaked command text: %s", line)
	}
	var entry audit.Entry
	if err := json.Unmarshal([]byte(line), &entry); err != nil {
		t.Fatal(err)
	}
	if entry.Operation != "omega_bash_run" || entry.OK || entry.Error != audit.CategoryRefused || entry.Mode != "sandbox" {
		t.Fatalf("unexpected audit entry: %+v", entry)
	}
	// Refusal is recorded in the private redacted history; child output is not
	// present because nothing executed and output is never persisted.
	hist, err := os.ReadFile(filepath.Join(s.cfg.Backend.Workspace, "remote-bash", "history.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(hist), "out-hidden") {
		t.Fatalf("output persisted in history: %s", hist)
	}
	if !strings.Contains(string(hist), "printf") {
		t.Fatalf("expected refusal history entry: %s", hist)
	}
}

func TestRemoteBashRejectsOverridesAndUnapprovedWorkspace(t *testing.T) {
	rb := &config.RemoteBash{
		Identity: config.RemoteBashIdentity{Name: "mpm-remote-bash", UID: 4242, GID: 4242},
	}
	s, _, _ := bashTestServer(t, rb)
	for name, args := range map[string]map[string]interface{}{
		"enable":     {"workspace": "mpm", "command": "true", "enabled": true},
		"policy":     {"workspace": "mpm", "command": "true", "policy": "x"},
		"limits":     {"workspace": "mpm", "command": "true", "limits": map[string]interface{}{"timeout": 1}},
		"identity":   {"workspace": "mpm", "command": "true", "identity": "root"},
		"uid":        {"workspace": "mpm", "command": "true", "uid": 0},
		"path":       {"workspace": "/etc", "command": "true"},
		"unapproved": {"workspace": "other", "command": "true"},
	} {
		res := callBash(t, s, args)
		if !res.IsError {
			t.Errorf("%s: override/unapproved request accepted: %s", name, resultTextOf(res))
		}
	}
}
