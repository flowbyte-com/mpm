package activationmonitor

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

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
}

// RenderJSON writes one JSON object (single-line; suitable for --once and
// newline-delimited live updates) to w.
func RenderJSON(w io.Writer, update Update) error {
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
	}
	body, err := json.Marshal(env)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "%s\n", body)
	return err
}

// RenderHuman writes the bounded human-readable read-only view.
func RenderHuman(w io.Writer, update Update) error {
	s := update.Snapshot
	var b strings.Builder
	fmt.Fprintf(&b, "MPM activation monitor — read-only%s\n", liveLabel(update.Baseline))
	fmt.Fprintf(&b, "updated: %s · recent window: %s\n", s.GeneratedAtRFC3339, formatElapsed(s.RecentWindowSeconds))
	fmt.Fprintln(&b, "completion scope: native session outcome only — a terminal session does not verify commissioned work.")
	fmt.Fprintln(&b)
	writeSessionSection(&b, "Active sessions", s.ActiveSessions, false)
	fmt.Fprintln(&b)
	writeSessionSection(&b, "Recently completed sessions", s.RecentSessions, true)
	fmt.Fprintln(&b)
	fmt.Fprintf(&b, "Recent agent reports (metadata only; never read or acknowledged): %d\n", len(s.RecentAgentReports))
	if len(s.RecentAgentReports) == 0 {
		fmt.Fprintln(&b, "  (none in the recent window)")
	}
	for _, r := range s.RecentAgentReports {
		fmt.Fprintf(&b, "  elapsed=%s id=%s from=%s to=%s subject=%q",
			r.Elapsed, safeLabel(r.ID, 32), safeLabel(r.Sender, 32),
			safeLabel(r.Recipient, 32), safeLabel(r.Subject, 160))
		if r.Reference != "" {
			fmt.Fprintf(&b, " reference=%q", safeLabel(r.Reference, 200))
		}
		b.WriteByte('\n')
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

func writeSessionSection(b *strings.Builder, title string, sessions []SessionView, recent bool) {
	fmt.Fprintf(b, "%s: %d\n", title, len(sessions))
	if len(sessions) == 0 {
		fmt.Fprintln(b, "  (none)")
		return
	}
	for _, s := range sessions {
		model := modelRef(s.Model, s.ModelVariant)
		fmt.Fprintf(b, "  agent=%s model=%s session=%s state=%s elapsed=%s\n",
			safeLabel(s.Agent, 64), safeLabel(model, 160),
			safeLabel(s.NativeSessionID, 128), safeLabel(s.State, 32), s.Elapsed)
		fmt.Fprintf(b, "    attempt=%s request=%s project=%s\n",
			safeLabel(s.AttemptID, 40), safeLabel(s.RequestID, 40), safeLabel(s.ProjectID, 40))
		if s.Terminal {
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
		} else {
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
		}
		fmt.Fprintf(b, "    completion scope=%s commissioned_work_verified=%t — %s\n",
			CompletionScopeNativeOnly, s.CommissionedWorkVerified, CommissionedWorkNote)
		if recent && s.Output.Status == "not_collected" {
			fmt.Fprintln(b, "    recent output: not collected for historical session")
			continue
		}
		writeOutput(b, s.Output)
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
