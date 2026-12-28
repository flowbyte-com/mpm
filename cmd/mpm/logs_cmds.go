package main

// cmd/mpm/logs_cmds.go — issue #381 read-only unified diagnostic log view.
// This is a thin CLI over internal/core/logs; it never writes, rotates or purges.

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/flowbyte-com/mpm-core/logs"
	"github.com/flowbyte-com/mpm-core/usererror"
	"github.com/flowbyte-com/mpm/cmd/mpm/render"
)

type logsSourceFlag []string

func (s *logsSourceFlag) String() string { return strings.Join(*s, ",") }
func (s *logsSourceFlag) Set(v string) error {
	for _, p := range strings.Split(v, ",") {
		p = strings.TrimSpace(p)
		if p != "" {
			*s = append(*s, p)
		}
	}
	return nil
}

func printLogsHelp() int {
	fmt.Println(`mpm logs — read-only unified diagnostic log view

Usage:
  mpm logs [--source <name|all>]... [--severity <debug|info|warn|error|critical>]
           [--since <rfc3339|epoch>] [--until <rfc3339|epoch>]
           [--session <exact-id>] [--limit N] [--cursor <opaque>] [--json|-j]
  mpm logs --sources
  mpm logs --help

Sources (fixed registry; no arbitrary paths or units):
  audit, watchdog, invocations, activation, gateway, coordination
  local-only: mirror (metadata only; no previews), update (no paths),
              scheduler-journal, gateway-journal, monitor-journal
              (bounded redacted fixed-unit tails, CLI only)
  denied:     bash-local, bash-remote, transcripts

The default window is the last 24 hours and limit defaults to 50 (max 500).
Output is newest-first with an opaque keyset cursor. Every free-text field is
redacted and bounded; stack traces, raw context, previews, command text,
bodies, transcripts and arbitrary file paths are never returned.

Read-only: mpm logs never writes, rotates, purges, appends or creates a DB.`)
	return 0
}

func logsWorkspaceRoot() string {
	if env := strings.TrimSpace(os.Getenv("MPM_WORKSPACE")); env != "" {
		return filepath.Clean(env)
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".mpm")
}

func logsGatewayAuditPath(workspace string) string {
	base, err := os.UserConfigDir()
	if err != nil || base == "" {
		return ""
	}
	configPath := filepath.Join(base, "mpm", "gateway", "gateway.json")
	st, err := os.Lstat(configPath)
	if err != nil || st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() || st.Size() > 1024*1024 {
		return ""
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return ""
	}
	var doc struct {
		Audit struct {
			Path string `json:"path"`
		} `json:"audit"`
		Backend struct {
			Workspace string `json:"workspace"`
		} `json:"backend"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	// Only surface the audit path when the fixed per-user gateway config
	// belongs to this workspace. This preserves test/workspace isolation:
	// a temp-workspace `mpm logs` can never read the live gateway audit.
	if workspace == "" || filepath.Clean(strings.TrimSpace(doc.Backend.Workspace)) != filepath.Clean(workspace) {
		return ""
	}
	path := strings.TrimSpace(doc.Audit.Path)
	if path == "" || !filepath.IsAbs(path) {
		return ""
	}
	return filepath.Clean(path)
}

func logsOptions() (logs.Options, func()) {
	ws := logsWorkspaceRoot()
	opts := logs.Options{
		OperatorLocal:    true,
		AllowJournals:    true,
		Workspace:        ws,
		GatewayAuditPath: logsGatewayAuditPath(ws),
		DefaultLimit:     logs.DefaultLimit,
		MaxLimit:         logs.MaxLimit,
	}
	if ws != "" {
		opts.WatchdogPath = filepath.Join(ws, "src", "db", "watchdog.jsonl")
		opts.MirrorPath = filepath.Join(ws, "src", "db", "mirror.jsonl")
		opts.UpdatePath = filepath.Join(ws, "update-history.jsonl")
		opts.CoordinationPath = filepath.Join(ws, "coordination", "history.json")
	}
	// Prefer the existing read-only DatabaseManager pattern. Failure leaves
	// DB-backed sources truthfully unavailable while file sources still work.
	closeFn := func() {}
	workspaceExists := false
	if ws != "" {
		if st, err := os.Stat(ws); err == nil && st.IsDir() {
			workspaceExists = true
		}
	}
	if workspaceExists {
		if dm, err := getDBReadOnly(); err == nil && dm != nil {
			opts.DB = dm.SQLDB()
			if p := dm.WatchdogPath(); p != "" {
				opts.WatchdogPath = p
			}
			if dbp := dm.DBPath(); dbp != "" {
				opts.MirrorPath = filepath.Join(filepath.Dir(dbp), "mirror.jsonl")
			}
			closeFn = func() { _ = dm.Close() }
		}
	}
	return opts, closeFn
}

func handleLogs(args []string) int {
	fs := flag.NewFlagSet("logs", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var sources logsSourceFlag
	fs.Var(&sources, "source", "Source name or 'all' (repeatable/comma-separated)")
	showSources := fs.Bool("sources", false, "List the fixed source registry and access policy")
	severity := fs.String("severity", "", "Minimum severity: debug|info|warn|error|critical")
	sinceRaw := fs.String("since", "", "Start time (RFC3339 or epoch seconds; default 24h ago)")
	untilRaw := fs.String("until", "", "End time (RFC3339 or epoch seconds; default now)")
	session := fs.String("session", "", "Exact session identifier filter")
	limit := fs.Int("limit", 0, "Maximum entries (1..500; default 50)")
	cursor := fs.String("cursor", "", "Opaque pagination cursor from next_cursor")
	var jsonOut bool
	fs.BoolVar(&jsonOut, "json", false, "Emit machine-readable JSON")
	fs.BoolVar(&jsonOut, "j", false, "Alias for --json")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		usererror.Error("logs: unexpected argument %q", fs.Arg(0))
		return 2
	}
	if *showSources {
		return renderLogsSources()
	}
	since, err := logs.ParseTimeFlag(*sinceRaw)
	if err != nil {
		usererror.Error("logs: --since: %v", err)
		return 2
	}
	until, err := logs.ParseTimeFlag(*untilRaw)
	if err != nil {
		usererror.Error("logs: --until: %v", err)
		return 2
	}
	req := logs.Request{
		Sources:  []string(sources),
		Severity: *severity,
		Since:    since,
		Until:    until,
		Session:  *session,
		Limit:    *limit,
		Cursor:   *cursor,
	}
	opts, closeDB := logsOptions()
	defer closeDB()
	resp, err := logs.Query(context.Background(), opts, req)
	if err != nil {
		usererror.Error("logs: %v", err)
		return 1
	}
	if jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(resp); err != nil {
			usererror.Error("logs: encode: %v", err)
			return 1
		}
		return 0
	}
	return renderLogsHuman(resp)
}

func renderLogsSources() int {
	render.Heading(os.Stdout, "Logs")
	render.BlankLine(os.Stdout)
	render.Section(os.Stdout, "Fixed sources")
	for _, s := range logs.Registry() {
		render.Plainf(os.Stdout, "  %-18s scope=%-7s local=%-14s gateway=%-9s %s\n",
			s.Name, s.Scope, s.LocalAccess, s.GatewayAccess, s.Description)
	}
	render.BlankLine(os.Stdout)
	render.Hint(os.Stdout, "Request sources by fixed name only; arbitrary paths, journal units and selectors are refused.")
	return 0
}

func renderLogsHuman(resp *logs.Response) int {
	render.Heading(os.Stdout, "Logs")
	render.BlankLine(os.Stdout)
	render.Section(os.Stdout, "Sources")
	for _, s := range resp.Sources {
		line := s.Status
		if s.Reason != "" {
			line += " (" + s.Reason + ")"
		}
		render.Label(os.Stdout, s.Name, line)
	}
	render.BlankLine(os.Stdout)
	render.Section(os.Stdout, "Entries")
	if len(resp.Entries) == 0 {
		render.Plain(os.Stdout, "  No entries matched the filter.")
	} else {
		for _, e := range resp.Entries {
			line := fmt.Sprintf("%s  %-8s %-14s", e.TS, e.Severity, e.Source)
			if e.Event != "" {
				line += " " + e.Event
			}
			if e.Message != "" {
				line += " — " + e.Message
			}
			render.Plain(os.Stdout, "  "+line)
			var meta []string
			for _, key := range []string{"project_id", "agent", "session_id"} {
				switch key {
				case "project_id":
					if e.ProjectID != "" {
						meta = append(meta, "project="+e.ProjectID)
					}
				case "agent":
					if e.Agent != "" {
						meta = append(meta, "agent="+e.Agent)
					}
				case "session_id":
					if e.SessionID != "" {
						meta = append(meta, "session="+e.SessionID)
					}
				}
			}
			if len(meta) > 0 {
				render.Plain(os.Stdout, "      "+strings.Join(meta, " "))
			}
		}
	}
	render.BlankLine(os.Stdout)
	render.Label(os.Stdout, "returned", fmt.Sprintf("%d (limit %d)", resp.Count, resp.Limit))
	if resp.HasMore {
		if resp.NextCursor != "" {
			render.Hint(os.Stdout, "more entries available; next cursor: "+resp.NextCursor)
		} else {
			render.Hint(os.Stdout, "more entries may exist but the bounded scan window was exhausted; narrow the time range")
		}
	}
	if resp.Truncated {
		render.Hint(os.Stdout, "response is truncated by a bounded scan or byte cap")
	}
	return 0
}
