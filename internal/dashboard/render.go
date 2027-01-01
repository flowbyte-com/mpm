package dashboard

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/flowbyte-com/mpm/internal/safetext"
)

const (
	defaultRenderWidth = 120
	maxRenderHeight    = 200
	maxDashboardBytes  = 32 * 1024
)

// RenderJSON writes one complete dashboard frame as a single JSON object.
func RenderJSON(w io.Writer, snapshot Snapshot) error {
	if w == nil {
		return fmt.Errorf("dashboard: output writer is nil")
	}
	body, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "%s\n", body)
	return err
}

// RenderSnapshot renders one bounded read-only human-readable frame. A
// non-positive height means no vertical clipping (used by --once); a positive
// height bounds the frame to the terminal size. No ANSI escape sequences are
// generated and every dynamic value is sanitized and width-clipped.
func RenderSnapshot(s Snapshot, width, height int) string {
	if width <= 0 {
		width = defaultRenderWidth
	}
	header := []string{
		"MPM dashboard — read-only",
		"updated: " + safeText(s.GeneratedAtRFC3339, 64),
	}

	var body []string
	body = append(body, renderGateway(s.Gateway)...)
	body = append(body, renderScheduler(s.Scheduler)...)
	body = append(body, renderMonitor(s.ActivationMonitor)...)
	body = append(body, renderRunningAgents(s.RunningAgents)...)
	body = append(body, renderAssignments(s.CurrentAssignments)...)
	body = append(body, renderQueued(s.QueuedActivations)...)
	body = append(body, renderBudget(s.ActivationBudget)...)
	body = append(body, renderRecentSessions(s.RecentSessions)...)
	body = append(body, renderOmega(s.OmegaCorrespondence)...)
	body = append(body, "completion scope: native session outcome only — a terminal session does not verify commissioned work.")

	footer := "controls: q quit · read-only · no correspondence is consumed or acknowledged"

	if height > 0 {
		if height > maxRenderHeight {
			height = maxRenderHeight
		}
		if height < 8 {
			height = 8
		}
		maxBody := height - 1 - len(header) - 1
		if maxBody < 0 {
			maxBody = 0
		}
		if len(body) > maxBody {
			if maxBody > 1 {
				omitted := len(body) - maxBody + 1
				body = append(body[:maxBody-1], fmt.Sprintf("… (%d more dashboard lines bounded; enlarge terminal or use --once --json)", omitted))
			} else {
				body = []string{"… (terminal too small)"}
			}
		}
	}

	lines := append(append([]string{}, header...), body...)
	lines = append(lines, footer)
	return renderBoundedLines(lines, width)
}

func renderBoundedLines(lines []string, width int) string {
	out := make([]string, 0, len(lines))
	var b strings.Builder
	for _, line := range lines {
		clean := sanitizeRenderLine(line, 1024)
		clean = clipUTF8(clean, width)
		if b.Len()+len(clean)+1 > maxDashboardBytes {
			out = append(out, "… (dashboard byte budget reached)")
			break
		}
		out = append(out, clean)
		b.WriteString(clean)
		b.WriteByte('\n')
	}
	return strings.Join(out, "\n")
}

// sanitizeRenderLine removes terminal/control sequences and redacts
// credential-like values while preserving the renderer's leading indentation.
func sanitizeRenderLine(line string, maxBytes int) string {
	indent := 0
	for indent < len(line) && line[indent] == ' ' {
		indent++
	}
	clean, _, _ := safetext.SanitizeLine(line[indent:], maxBytes)
	if clean == "" {
		return ""
	}
	return strings.Repeat(" ", indent) + clean
}

func clipUTF8(s string, width int) string {
	if width <= 0 || utf8.RuneCountInString(s) <= width {
		return s
	}
	if width <= 1 {
		return "…"
	}
	runes := []rune(s)
	return string(runes[:width-1]) + "…"
}

func orUnknown(v string) string {
	if strings.TrimSpace(v) == "" {
		return "unknown"
	}
	return v
}

func renderGateway(g GatewayView) []string {
	lines := []string{fmt.Sprintf("Gateway: %s", g.Status)}
	lines = append(lines, fmt.Sprintf("  service=%s readiness=%s connectivity=%s",
		orUnknown(g.Service), orUnknown(g.Readiness), orUnknown(g.Connectivity)))
	if g.HealthObservation != "" {
		lines = append(lines, "  observation: "+g.HealthObservation)
	}
	var healthParts []string
	if g.HealthState != "" {
		healthParts = append(healthParts, "health_state="+g.HealthState)
	}
	if g.HealthObservationAgeSeconds != nil {
		healthParts = append(healthParts, fmt.Sprintf("observation_age=%ds", *g.HealthObservationAgeSeconds))
	}
	if g.HealthObservationReason != "" {
		healthParts = append(healthParts, "reason="+g.HealthObservationReason)
	}
	if g.HealthObservationSource != "" {
		healthParts = append(healthParts, "source="+g.HealthObservationSource)
	}
	if g.HealthObservedAt != "" {
		healthParts = append(healthParts, "observed_at="+g.HealthObservedAt)
	}
	if len(healthParts) > 0 {
		lines = append(lines, "  "+strings.Join(healthParts, " "))
	}
	if g.HealthRemediation != "" {
		lines = append(lines, "  remediation: "+g.HealthRemediation)
	}
	if g.Detail != "" {
		lines = append(lines, "  detail: "+g.Detail)
	}
	return lines
}

func renderScheduler(s SchedulerView) []string {
	lines := []string{fmt.Sprintf("Scheduler: %s", s.Status)}
	var parts []string
	if s.LastTickAt > 0 {
		parts = append(parts, fmt.Sprintf("last_tick_age=%s", durationSeconds(s.LastTickAgeSeconds)))
	}
	if s.UptimeSeconds > 0 {
		parts = append(parts, fmt.Sprintf("uptime=%s", durationSeconds(s.UptimeSeconds)))
	}
	if s.PID > 0 {
		parts = append(parts, fmt.Sprintf("pid=%d", s.PID))
	}
	if s.TickCount > 0 {
		parts = append(parts, fmt.Sprintf("tick_count=%d", s.TickCount))
	}
	if len(parts) > 0 {
		lines = append(lines, "  "+strings.Join(parts, " "))
	}
	if s.LastError != "" {
		lines = append(lines, "  last_error: "+s.LastError)
	}
	if s.Detail != "" {
		lines = append(lines, "  detail: "+s.Detail)
	}
	return lines
}

func renderMonitor(m MonitorHealthView) []string {
	lines := []string{fmt.Sprintf("Activation monitor: %s (background_observer=%s)",
		m.Status, orUnknown(m.BackgroundObserver))}
	if m.LastSnapshotAt != "" {
		lines = append(lines, "  last_snapshot: "+m.LastSnapshotAt)
	}
	if m.Detail != "" {
		lines = append(lines, "  detail: "+m.Detail)
	}
	return lines
}

func listHeader(name string, status State, count int, detail string) []string {
	if status == StateHealthy {
		return []string{fmt.Sprintf("%s: %d", name, count)}
	}
	line := fmt.Sprintf("%s: %s", name, status)
	if detail != "" {
		line += " — " + detail
	}
	return []string{line}
}

func renderRunningAgents(v RunningAgentsView) []string {
	lines := listHeader("Running agents", v.Status, v.Count, v.Detail)
	if v.Status != StateHealthy {
		return lines
	}
	if len(v.Items) == 0 {
		return append(lines, "  (none)")
	}
	for _, a := range v.Items {
		model := displayModel(a.Model, a.ModelVariant)
		if model == "" {
			model = "(model not recorded)"
		}
		line := fmt.Sprintf("  agent=%s state=%s elapsed=%s model=%s session=%s request=%s attempt=%s",
			orUnknown(a.Agent), orUnknown(a.State), orUnknown(a.Elapsed), model,
			orUnknown(a.NativeSessionID), orUnknown(a.RequestID), orUnknown(a.AttemptID))
		if a.CommissionMessageID != "" {
			line += " commission=" + a.CommissionMessageID
		}
		if a.ActivityStatus != "" {
			line += " activity=" + a.ActivityStatus
		}
		if a.LongRunExceeded {
			line += " long_run_exceeded=true"
		}
		lines = append(lines, line)
	}
	return lines
}

func renderAssignments(v CurrentAssignmentsView) []string {
	lines := listHeader("Current assignments", v.Status, v.Count, v.Detail)
	if v.Status != StateHealthy {
		return lines
	}
	if len(v.Items) == 0 {
		return append(lines, "  (none)")
	}
	for _, a := range v.Items {
		line := fmt.Sprintf("  id=%s recipient=%s role=%s state=%s age=%s project=%s",
			orUnknown(a.ID), orUnknown(a.Recipient), orUnknown(a.Role), orUnknown(a.State),
			orUnknown(a.Age), orUnknown(a.ProjectID))
		if a.Owner != "" {
			line += " owner=" + a.Owner
		}
		if a.Title != "" {
			line += fmt.Sprintf(" title=%q", a.Title)
		}
		lines = append(lines, line)
	}
	if v.Truncated {
		lines = append(lines, fmt.Sprintf("  … showing first %d live assignments; more exist", len(v.Items)))
	}
	return lines
}

func renderQueued(v QueuedActivationsView) []string {
	lines := listHeader("Queued activations", v.Status, v.Count, v.Detail)
	if v.Status != StateHealthy {
		return lines
	}
	if v.DispatchStatus != "" {
		line := fmt.Sprintf("  dispatch: %s", v.DispatchStatus)
		if v.DispatchBlocker != "" {
			line += " blocker=" + v.DispatchBlocker
		}
		if v.DispatchAge != "" {
			line += " age=" + v.DispatchAge
		}
		if v.DispatchRecovery != "" {
			line += " recovery=" + v.DispatchRecovery
		}
		lines = append(lines, line)
		if v.DispatchRecoveryNote != "" {
			lines = append(lines, "  recovery_note: "+v.DispatchRecoveryNote)
		}
	}
	if len(v.Items) == 0 {
		return append(lines, "  (none)")
	}
	for _, q := range v.Items {
		model := displayModel(q.Model, q.ModelVariant)
		if model == "" {
			model = "(model not recorded)"
		}
		line := fmt.Sprintf("  id=%s target=%s model=%s age=%s project=%s message=%s",
			orUnknown(q.ID), orUnknown(q.Target), model, orUnknown(q.Age),
			orUnknown(q.ProjectID), orUnknown(q.MessageID))
		if q.DispatchBarrier != "" {
			line += fmt.Sprintf(" dispatch_blocker=%s dispatch_age=%s", q.DispatchBarrier, orUnknown(q.DispatchAge))
		}
		lines = append(lines, line)
	}
	if v.Truncated {
		lines = append(lines, fmt.Sprintf("  … showing %d of %d queued activations", len(v.Items), v.Count))
	}
	return lines
}

func renderBudget(b ActivationBudgetView) []string {
	lines := []string{fmt.Sprintf("Activation budget: %s", b.Status)}
	if b.Status == StateUnavailable {
		if b.Detail != "" {
			lines = append(lines, "  detail: "+b.Detail)
		}
		return lines
	}
	lines = append(lines, fmt.Sprintf("  enabled=%t effective_enabled=%t expired=%t armed=%t policy_source=%s policy_valid=%t",
		b.Enabled, b.EffectiveEnabled, b.Expired, b.Armed, orUnknown(b.PolicySource), b.PolicyValid))
	if b.ExpiresAt > 0 {
		remaining := (time.Duration(b.TimeRemainingSeconds) * time.Second).String()
		lines = append(lines, fmt.Sprintf("  expiry: expires_at=%s remaining=%s expired=%t",
			b.ExpiresAtRFC3339, remaining, b.Expired))
	} else {
		lines = append(lines, "  expiry: none (legacy policy)")
	}
	if b.UnlimitedLaunches {
		lines = append(lines, fmt.Sprintf("  limits: max_inflight=%d max_queue=%d max_total_launches=unlimited",
			b.MaxInflight, b.MaxQueue))
		lines = append(lines, fmt.Sprintf("  budget: unlimited requests_admitted=%d launches_performed=%d",
			b.RequestsAdmitted, b.LaunchesPerformed))
	} else {
		lines = append(lines, fmt.Sprintf("  limits: max_inflight=%d max_queue=%d max_total_launches=%d",
			b.MaxInflight, b.MaxQueue, b.MaxTotalLaunches))
		lines = append(lines, fmt.Sprintf("  budget: used=%d remaining=%d exhausted=%t requests_admitted=%d launches_performed=%d",
			b.Used, b.Remaining, b.Exhausted, b.RequestsAdmitted, b.LaunchesPerformed))
	}
	lines = append(lines, fmt.Sprintf("  concurrency: active_sessions=%d/%d (%d%%) active_attempts=%d",
		b.ActiveSessions, b.MaxInflight, b.ConcurrencyUtilizationPct, b.ActiveAttempts))
	if b.Detail != "" {
		lines = append(lines, "  detail: "+b.Detail)
	}
	return lines
}

func renderRecentSessions(v RecentSessionsView) []string {
	lines := listHeader("Recent sessions", v.Status, v.Count, v.Detail)
	if v.Status != StateHealthy {
		return lines
	}
	if len(v.Items) == 0 {
		return append(lines, "  (none in the recent window)")
	}
	for _, s := range v.Items {
		model := displayModel(s.Model, s.ModelVariant)
		if model == "" {
			model = "(model not recorded)"
		}
		line := fmt.Sprintf("  agent=%s state=%s outcome=%s",
			orUnknown(s.Agent), orUnknown(s.State), orUnknown(s.Outcome))
		if s.FailureReason != "" {
			line += " failure_reasons=" + s.FailureReason
		} else if s.State != "succeeded" {
			line += " failure_reasons=reason_not_recorded"
		}
		if s.ReplyStatus != "" {
			line += " reply_status=" + s.ReplyStatus
		}
		line += fmt.Sprintf(" model=%s elapsed=%s session=%s",
			model, orUnknown(s.Elapsed), orUnknown(s.NativeSessionID))
		lines = append(lines, line)
	}
	return lines
}

func renderOmega(v OmegaCorrespondenceView) []string {
	lines := listHeader("Omega correspondence (outstanding, metadata only)", v.Status, v.Outstanding, v.Detail)
	if v.Status != StateHealthy {
		return lines
	}
	if len(v.Items) == 0 {
		return append(lines, "  (none)")
	}
	for _, m := range v.Items {
		lines = append(lines, fmt.Sprintf("  id=%s direction=%s from=%s to=%s project=%s age=%s read=%t acknowledged=%t",
			orUnknown(m.ID), orUnknown(m.Direction), orUnknown(m.Sender), orUnknown(m.Recipient),
			orUnknown(m.ProjectID), orUnknown(m.Age), m.Read, m.Acked))
	}
	if v.Truncated {
		lines = append(lines, fmt.Sprintf("  … showing %d of %d outstanding messages", len(v.Items), v.Outstanding))
	}
	return lines
}

func durationSeconds(sec int64) string {
	if sec < 0 {
		sec = 0
	}
	return (time.Duration(sec) * time.Second).String()
}
