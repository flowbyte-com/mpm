package activationmonitor

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

const (
	// DefaultHumanRecentLimit bounds the concise default human recent-session
	// summary. Full metadata remains available via --json and on-demand
	// history/detail views; the default live view must never replay the full
	// 20-session list into terminal scrollback.
	DefaultHumanRecentLimit = 5
	// DefaultHumanReportLimit bounds the concise default human report list.
	DefaultHumanReportLimit = 5
	// DefaultHumanActiveLimit bounds the active session list in human views.
	DefaultHumanActiveLimit = 10
)

// RenderOptions configures optional explicit presentation content.
type RenderOptions struct {
	// History is explicit on-demand historical session output excerpts.
	// Nil means none were requested and no historical output is shown.
	History *HistoryView
}

type renderEnvelope struct {
	Success             bool              `json:"success"`
	Command             string            `json:"command"`
	ReadOnly            bool              `json:"read_only"`
	Baseline            bool              `json:"baseline,omitempty"`
	Events              []Event           `json:"events,omitempty"`
	GeneratedAt         int64             `json:"generated_at"`
	GeneratedAtRFC3339  string            `json:"generated_at_rfc3339"`
	RecentWindowSeconds int64             `json:"recent_window_seconds"`
	Watchdog            WatchdogConfig    `json:"watchdog"`
	ActiveSessions      []SessionView     `json:"active_sessions"`
	RecentSessions      []SessionView     `json:"recent_sessions"`
	RecentAgentReports  []AgentReportView `json:"recent_agent_reports"`
	History             *HistoryView      `json:"history,omitempty"`
}

// RenderJSON writes one JSON object (single-line; suitable for --once and
// newline-delimited live updates) to w. It preserves the existing envelope;
// RenderJSONWithOptions adds history only when explicitly requested.
func RenderJSON(w io.Writer, update Update) error {
	return RenderJSONWithOptions(w, update, RenderOptions{})
}

// RenderJSONWithOptions writes the JSON update envelope with optional
// explicit on-demand history. No terminal escape sequences are emitted.
func RenderJSONWithOptions(w io.Writer, update Update, opts RenderOptions) error {
	ev := update.Events
	if ev == nil {
		ev = []Event{}
	}
	env := renderEnvelope{
		Success:             true,
		Command:             "monitor",
		ReadOnly:            true,
		Baseline:            update.Baseline,
		Events:              ev,
		GeneratedAt:         update.Snapshot.GeneratedAt,
		GeneratedAtRFC3339:  update.Snapshot.GeneratedAtRFC3339,
		RecentWindowSeconds: update.Snapshot.RecentWindowSeconds,
		Watchdog:            update.Snapshot.Watchdog,
		ActiveSessions:      nonNilSessions(update.Snapshot.ActiveSessions),
		RecentSessions:      nonNilSessions(update.Snapshot.RecentSessions),
		RecentAgentReports:  nonNilReports(update.Snapshot.RecentAgentReports),
		History:             opts.History,
	}
	body, err := json.Marshal(env)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "%s\n", body)
	return err
}

// RenderHuman writes the concise bounded human-readable read-only view.
func RenderHuman(w io.Writer, update Update) error {
	return RenderHumanWithOptions(w, update, RenderOptions{})
}

// RenderHumanWithOptions writes the concise bounded human view. The default
// startup view includes every active session (bounded) and only a succinct
// bounded recent-session/report summary; historical transcript excerpts are
// included only when opts.History is explicitly supplied.
func RenderHumanWithOptions(w io.Writer, update Update, opts RenderOptions) error {
	s := update.Snapshot
	var b strings.Builder
	fmt.Fprintf(&b, "MPM activation monitor — read-only%s\n", liveLabel(update.Baseline))
	fmt.Fprintf(&b, "updated: %s · recent window: %s\n", s.GeneratedAtRFC3339, formatElapsed(s.RecentWindowSeconds))
	fmt.Fprintln(&b, "completion scope: native session outcome only — a terminal session does not verify commissioned work.")
	fmt.Fprintln(&b)
	writeActiveSection(&b, s.ActiveSessions)
	fmt.Fprintln(&b)
	writeRecentSection(&b, s.RecentSessions, opts.History != nil)
	fmt.Fprintln(&b)
	writeReportSection(&b, s.RecentAgentReports)
	if opts.History != nil {
		fmt.Fprintln(&b)
		writeHistorySection(&b, opts.History)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// RenderTransitions writes concise append-only lines for actual new state
// transitions/reports. It is the non-TTY default live output so pipes and
// captured logs do not accumulate repeated full historical snapshots.
func RenderTransitions(w io.Writer, update Update) error {
	var b strings.Builder
	for _, ev := range update.Events {
		switch ev.Kind {
		case "launch":
			fmt.Fprintf(&b, "transition: launch agent=%s session=%s state=%s\n",
				safeLabel(ev.Agent, 64), safeLabel(ev.SessionID, 128), safeLabel(ev.State, 32))
		case "completion", "failure":
			line := fmt.Sprintf("transition: %s agent=%s session=%s terminal outcome: %s completion_scope=%s commissioned_work_verified=false",
				ev.Kind, safeLabel(ev.Agent, 64), safeLabel(ev.SessionID, 128),
				safeLabel(ev.State, 32), CompletionScopeNativeOnly)
			if ev.TerminalClass != "" {
				line += " terminal_class=" + safeLabel(ev.TerminalClass, 32)
			}
			if ev.TimeoutStatus != "" {
				line += " timeout_status=" + safeLabel(ev.TimeoutStatus, 32)
			}
			safe, _, _ := sanitizeLine(line, 640)
			b.WriteString(safe)
			b.WriteByte('\n')
		case "report":
			fmt.Fprintf(&b, "transition: report from=%s to=%s (metadata only)\n",
				safeLabel(ev.Sender, 64), safeLabel(ev.Recipient, 64))
		default:
			line := "transition: " + ev.Kind + " " + ev.Body
			safe, _, _ := sanitizeLine(line, 768)
			b.WriteString(safe)
			b.WriteByte('\n')
		}
	}
	if b.Len() == 0 {
		return nil
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func liveLabel(baseline bool) string {
	if baseline {
		return " · startup snapshot"
	}
	return ""
}

func writeActiveSection(b *strings.Builder, sessions []SessionView) {
	fmt.Fprintf(b, "Active sessions: %d\n", len(sessions))
	if len(sessions) == 0 {
		fmt.Fprintln(b, "  (none)")
		return
	}
	limit := len(sessions)
	truncated := 0
	if limit > DefaultHumanActiveLimit {
		truncated = limit - DefaultHumanActiveLimit
		limit = DefaultHumanActiveLimit
	}
	for i := 0; i < limit; i++ {
		s := sessions[i]
		model := modelRef(s.Model, s.ModelVariant)
		fmt.Fprintf(b, "  agent=%s model=%s session=%s state=%s elapsed=%s\n",
			safeLabel(s.Agent, 64), safeLabel(model, 160),
			safeLabel(s.NativeSessionID, 128), safeLabel(s.State, 32), s.Elapsed)
		fmt.Fprintf(b, "    attempt=%s request=%s project=%s\n",
			safeLabel(s.AttemptID, 40), safeLabel(s.RequestID, 40), safeLabel(s.ProjectID, 40))
		fmt.Fprintln(b, "    terminal outcome: none (native session active)")
		fmt.Fprintf(b, "    watchdog long_run_threshold=%s exceeded=%t inactivity_threshold=%s activity=%s inactivity_elapsed=%s telemetry=%s",
			safeLabel(s.Watchdog.LongRunThreshold, 32), s.Watchdog.LongRunExceeded,
			safeLabel(s.Watchdog.InactivityThreshold, 32),
			safeLabel(s.Watchdog.ActivityStatus, 32),
			safeLabel(s.Watchdog.InactivityElapsed, 32),
			safeLabel(s.Watchdog.TelemetryStatus, 32))
		if s.Watchdog.TelemetryNote != "" {
			fmt.Fprintf(b, " (%s)", safeLabel(s.Watchdog.TelemetryNote, 128))
		}
		b.WriteByte('\n')
		fmt.Fprintf(b, "    completion scope=%s commissioned_work_verified=%t — %s\n",
			CompletionScopeNativeOnly, s.CommissionedWorkVerified, CommissionedWorkNote)
		writeOutput(b, s.Output)
	}
	if truncated > 0 {
		fmt.Fprintf(b, "  … and %d more active sessions (use --once --json for the complete metadata list)\n", truncated)
	}
}

func writeRecentSection(b *strings.Builder, sessions []SessionView, historyRequested bool) {
	fmt.Fprintf(b, "Recently completed sessions: %d\n", len(sessions))
	if len(sessions) == 0 {
		fmt.Fprintln(b, "  (none)")
		return
	}
	limit := len(sessions)
	if limit > DefaultHumanRecentLimit {
		limit = DefaultHumanRecentLimit
	}
	if limit < len(sessions) {
		fmt.Fprintf(b, "  (succinct summary: showing latest %d of %d; old history is not replayed)\n", limit, len(sessions))
	}
	for i := 0; i < limit; i++ {
		s := sessions[i]
		model := modelRef(s.Model, s.ModelVariant)
		elapsed := s.Elapsed
		if s.ElapsedStatus == ElapsedStatusCompletionTimeNotRecorded {
			elapsed = "not recorded (completion time not recorded)"
		}
		fmt.Fprintf(b, "  agent=%s model=%s session=%s state=%s elapsed=%s\n",
			safeLabel(s.Agent, 64), safeLabel(model, 160),
			safeLabel(s.NativeSessionID, 128), safeLabel(s.State, 32), elapsed)
		fmt.Fprintf(b, "    attempt=%s request=%s project=%s\n",
			safeLabel(s.AttemptID, 40), safeLabel(s.RequestID, 40), safeLabel(s.ProjectID, 40))
		outcome := ""
		if s.TerminalOutcome != nil {
			outcome = *s.TerminalOutcome
		}
		fmt.Fprintf(b, "    terminal outcome: %s (native session terminal)\n", safeLabel(outcome, 32))
		fmt.Fprintf(b, "    terminal class=%s timeout_status=%s timeout_evidence=%s\n",
			safeLabel(s.Watchdog.TerminalClass, 32),
			safeLabel(s.Watchdog.TimeoutStatus, 32),
			safeLabel(s.Watchdog.TimeoutEvidence, 128))
		if s.Watchdog.ReplyStatus != "" {
			fmt.Fprintf(b, "    reply status=%s commission=%s grace=%s remaining=%ds — %s\n",
				safeLabel(s.Watchdog.ReplyStatus, 32),
				safeLabel(s.Watchdog.CommissionMessageID, 64),
				safeLabel(s.Watchdog.ReplyGrace, 32),
				s.Watchdog.ReplyGraceRemainingSeconds,
				replyEvidenceNote(s.Watchdog.ReplyStatus, safeLabel(s.Watchdog.ReplyEvidence, 128)))
		}
		fmt.Fprintf(b, "    completion scope=%s commissioned_work_verified=%t — %s\n",
			CompletionScopeNativeOnly, s.CommissionedWorkVerified, CommissionedWorkNote)
	}
	if len(sessions) > 0 {
		if historyRequested {
			fmt.Fprintln(b, "  historical output excerpts: requested (bounded excerpts below)")
		} else {
			fmt.Fprintln(b, "  historical output excerpts: not queried by default (on demand: --history or dashboard h)")
		}
	}
}

func writeReportSection(b *strings.Builder, reports []AgentReportView) {
	fmt.Fprintf(b, "Recent agent reports (metadata only; never read or acknowledged): %d\n", len(reports))
	if len(reports) == 0 {
		fmt.Fprintln(b, "  (none in the recent window)")
		return
	}
	limit := len(reports)
	if limit > DefaultHumanReportLimit {
		limit = DefaultHumanReportLimit
	}
	if limit < len(reports) {
		fmt.Fprintf(b, "  (showing latest %d of %d metadata rows; use --once --json for the complete list)\n", limit, len(reports))
	}
	for i := 0; i < limit; i++ {
		r := reports[i]
		fmt.Fprintf(b, "  elapsed=%s id=%s from=%s to=%s subject=%q",
			r.Elapsed, safeLabel(r.ID, 32), safeLabel(r.Sender, 32),
			safeLabel(r.Recipient, 32), safeLabel(r.Subject, 160))
		if r.Reference != "" {
			fmt.Fprintf(b, " reference=%q", safeLabel(r.Reference, 200))
		}
		if class := reportAttentionClass(r.Subject); class != "" {
			fmt.Fprintf(b, " classification=%s replied=%t", class, r.Replied)
		}
		b.WriteByte('\n')
	}
}

func writeHistorySection(b *strings.Builder, h *HistoryView) {
	if h == nil {
		return
	}
	fmt.Fprintf(b, "Historical output excerpts (on demand): %d of %d recent sessions (bounded)\n",
		len(h.Sessions), h.Total)
	if h.Note != "" {
		fmt.Fprintf(b, "  note: %s\n", safeLabel(h.Note, 200))
	}
	if len(h.Sessions) == 0 {
		fmt.Fprintln(b, "  (no recent sessions)")
		return
	}
	for _, s := range h.Sessions {
		model := modelRef(s.Model, s.ModelVariant)
		fmt.Fprintf(b, "  agent=%s model=%s session=%s state=%s\n",
			safeLabel(s.Agent, 64), safeLabel(model, 160),
			safeLabel(s.NativeSessionID, 128), safeLabel(s.State, 32))
		writeOutput(b, s.Output)
	}
	if h.Truncated {
		fmt.Fprintf(b, "  (truncated: requested %d, %d recent sessions exist)\n", h.Requested, h.Total)
	}
}

func writeOutput(b *strings.Builder, out SessionOutputView) {
	switch out.Status {
	case "available":
		state := "available"
		if out.Truncated {
			state += ", truncated"
		}
		if out.Redacted {
			state += ", redacted"
		}
		fmt.Fprintf(b, "    recent output: %s (%s, %d bytes, %d messages)\n",
			state, out.Source, out.Bytes, out.MessageCount)
		for _, line := range strings.Split(out.Text, "\n") {
			fmt.Fprintf(b, "      %s\n", line)
		}
	case "empty":
		fmt.Fprintf(b, "    recent output: none observed (%s)\n", out.Source)
	default:
		if out.Note != "" {
			fmt.Fprintf(b, "    recent output: %s — %s\n", out.Status, safeLabel(out.Note, 200))
		} else {
			fmt.Fprintf(b, "    recent output: %s\n", out.Status)
		}
	}
}

// reportAttentionClass classifies metadata-only report subjects carrying the
// documented unattended question/blocked markers. It never reads or infers
// message body content.
func reportAttentionClass(subject string) string {
	up := strings.ToUpper(subject)
	switch {
	case strings.Contains(up, "BLOCKED"):
		return "blocked"
	case strings.Contains(up, "QUESTION"):
		return "question"
	case strings.Contains(up, "OPERATOR REQUIRED"):
		return "operator_required"
	default:
		return ""
	}
}

func isOutstandingReport(r AgentReportView) (string, bool) {
	class := reportAttentionClass(r.Subject)
	if class == "" || r.Replied {
		return "", false
	}
	return class, true
}

func nonNilSessions(in []SessionView) []SessionView {
	if in == nil {
		return []SessionView{}
	}
	return in
}

func nonNilReports(in []AgentReportView) []AgentReportView {
	if in == nil {
		return []AgentReportView{}
	}
	return in
}
