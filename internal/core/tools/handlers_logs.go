package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	mpminternal "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/logs"
)

// maxLogsResultBytes keeps the handler result below the MCP OutputPolicy
// spill threshold (20480 bytes default) so logs never recursively spill into
// a pointer envelope. The gateway enforces its own tighter response cap.
const maxLogsResultBytes = 16384

func logsWorkspaceForDB(dbPath string) string {
	if env := strings.TrimSpace(os.Getenv("MPM_WORKSPACE")); env != "" {
		return filepath.Clean(env)
	}
	if dbPath == "" {
		return ""
	}
	dbDir := filepath.Dir(filepath.Clean(dbPath))
	// Canonical layout is <workspace>/src/db/mpm.db.
	if filepath.Base(filepath.Dir(dbDir)) == "src" {
		return filepath.Dir(filepath.Dir(dbDir))
	}
	return filepath.Dir(dbDir)
}

func logsOptionsForTool(dm mpminternal.CoreDB, ac mpminternal.ActiveContext) logs.Options {
	dbPath := ""
	if dm != nil {
		dbPath = dm.DBPath()
	}
	opts := logs.Options{
		Workspace:      logsWorkspaceForDB(dbPath),
		OperatorLocal:  false, // operator-only mirror/update metadata is local CLI only
		AllowJournals:  false, // local CLI only; backend never shells to journalctl
		GatewayScope:   ac.FrameworkName == "mpm-gateway",
		FixedProjectID: logs.FixedOmegaProjectID,
		DefaultLimit:   25,
		MaxLimit:       100,
	}
	if dm != nil {
		opts.DB = dm.SQLDB()
		opts.WatchdogPath = dm.WatchdogPath()
		dbp := dm.DBPath()
		if dbp != "" {
			opts.MirrorPath = filepath.Join(filepath.Dir(dbp), "mirror.jsonl")
		}
	}
	if opts.Workspace != "" {
		opts.UpdatePath = filepath.Join(opts.Workspace, "update-history.jsonl")
		opts.CoordinationPath = filepath.Join(opts.Workspace, "coordination", "history.json")
	}
	if opts.GatewayScope {
		opts.GatewaySessionID = ac.SessionID
	}
	return opts
}

func logsPayloadNumberOrString(raw interface{}) (int64, error) {
	switch v := raw.(type) {
	case nil:
		return 0, nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || v != math.Trunc(v) || v <= 0 {
			return 0, fmt.Errorf("must be a positive integer epoch or RFC3339 string")
		}
		return int64(v), nil
	case int:
		if v <= 0 {
			return 0, fmt.Errorf("must be positive")
		}
		return int64(v), nil
	case int64:
		if v <= 0 {
			return 0, fmt.Errorf("must be positive")
		}
		return v, nil
	case json.Number:
		n, err := v.Int64()
		if err != nil || n <= 0 {
			return 0, fmt.Errorf("must be a positive integer epoch or RFC3339 string")
		}
		return n, nil
	case string:
		return logs.ParseTimeFlag(v)
	default:
		return 0, fmt.Errorf("must be epoch seconds or RFC3339")
	}
}

func logsPayloadLimit(raw interface{}, def, max int) (int, error) {
	if raw == nil {
		return def, nil
	}
	var n int
	switch v := raw.(type) {
	case float64:
		if v != math.Trunc(v) {
			return 0, fmt.Errorf("limit must be an integer")
		}
		n = int(v)
	case int:
		n = v
	case json.Number:
		i, err := v.Int64()
		if err != nil {
			return 0, fmt.Errorf("limit must be an integer")
		}
		n = int(i)
	default:
		return 0, fmt.Errorf("limit must be an integer")
	}
	if n < 1 || n > max {
		return 0, fmt.Errorf("limit out of range (1..%d)", max)
	}
	return n, nil
}

func handleLogsQuery(dm mpminternal.CoreDB, ac mpminternal.ActiveContext, p map[string]interface{}) (interface{}, error) {
	allowed := map[string]bool{
		"source": true, "sources": true, "severity": true, "since": true, "until": true,
		"session": true, "limit": true, "cursor": true, "project_id": true, "agent_id": true,
	}
	for k := range p {
		if !allowed[k] {
			return nil, fmt.Errorf("unknown param %q for mpm_system logs", k)
		}
	}
	var sources []string
	for _, key := range []string{"source", "sources"} {
		raw, ok := p[key]
		if !ok || raw == nil {
			continue
		}
		switch v := raw.(type) {
		case string:
			sources = append(sources, v)
		case []interface{}:
			for _, item := range v {
				s, ok := item.(string)
				if !ok {
					return nil, fmt.Errorf("%s entries must be strings", key)
				}
				sources = append(sources, s)
			}
		default:
			return nil, fmt.Errorf("%s must be a string or string array", key)
		}
	}
	severity, _ := p["severity"].(string)
	if raw, ok := p["severity"]; ok && raw != nil {
		if _, ok := raw.(string); !ok {
			return nil, fmt.Errorf("severity must be a string")
		}
	}
	session, _ := p["session"].(string)
	if raw, ok := p["session"]; ok && raw != nil {
		if _, ok := raw.(string); !ok {
			return nil, fmt.Errorf("session must be a string")
		}
	}
	cursor, _ := p["cursor"].(string)
	if raw, ok := p["cursor"]; ok && raw != nil {
		if _, ok := raw.(string); !ok {
			return nil, fmt.Errorf("cursor must be a string")
		}
	}
	projectID, _ := p["project_id"].(string)
	if raw, ok := p["project_id"]; ok && raw != nil {
		if _, ok := raw.(string); !ok {
			return nil, fmt.Errorf("project_id must be a string")
		}
	}
	agentID, _ := p["agent_id"].(string)
	if raw, ok := p["agent_id"]; ok && raw != nil {
		if _, ok := raw.(string); !ok {
			return nil, fmt.Errorf("agent_id must be a string")
		}
	}
	since, err := logsPayloadNumberOrString(p["since"])
	if err != nil {
		return nil, fmt.Errorf("since: %w", err)
	}
	until, err := logsPayloadNumberOrString(p["until"])
	if err != nil {
		return nil, fmt.Errorf("until: %w", err)
	}
	opts := logsOptionsForTool(dm, ac)
	limit, err := logsPayloadLimit(p["limit"], opts.DefaultLimit, opts.MaxLimit)
	if err != nil {
		return nil, err
	}
	req := logs.Request{
		Sources: sources, Severity: severity, Since: since, Until: until,
		Session: session, Limit: limit, Cursor: cursor,
		ProjectID: projectID, AgentID: agentID,
		MaxBytes: maxLogsResultBytes,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	resp, err := logs.Query(ctx, opts, req)
	if err != nil {
		return nil, err
	}
	out := map[string]interface{}{
		"success":      resp.Success,
		"read_only":    resp.ReadOnly,
		"generated_at": resp.GeneratedAt,
		"sources":      resp.Sources,
		"entries":      resp.Entries,
		"count":        resp.Count,
		"limit":        resp.Limit,
		"has_more":     resp.HasMore,
		"truncated":    resp.Truncated,
	}
	if resp.NextCursor != "" {
		out["next_cursor"] = resp.NextCursor
	}
	return out, nil
}
