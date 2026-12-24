package activationmonitor

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
)

const (
	defaultDashboardWidth   = 100
	defaultDashboardHeight  = 30
	maxDashboardBytes       = 16 * 1024
	maxDashboardHistory     = DefaultHistorySessions
	dashboardRecentLimit    = 3
	dashboardReportLimit    = 3
	dashboardAttentionLimit = 3
)

// DashboardOptions configures the read-only live TTY dashboard model.
type DashboardOptions struct {
	HistoryLimit    int
	InitialHistory  *HistoryView
	HistoryOnDemand bool
	// Now is the dashboard display clock for active elapsed; nil uses
	// time.Now. It never triggers database/runtime queries.
	Now func() time.Time
}

type dashboardUpdateMsg struct{ update Update }
type dashboardHistoryMsg struct {
	view HistoryView
	err  error
}
type dashboardClosedMsg struct{}
type dashboardTickMsg struct{}

// DashboardModel is a small bubbletea model over the shared Monitor reconcile
// loop. It is read-only and never delivers desktop notifications itself, so
// reopening/reconnecting it cannot replay notify-send deliveries or start a
// duplicate notification observer.
type DashboardModel struct {
	mon            *Monitor
	ctx            context.Context
	updates        <-chan Update
	historyLimit   int
	latest         Update
	hasUpdate      bool
	history        *HistoryView
	historyVisible bool
	historyLoading bool
	historyErr     string
	width          int
	height         int
	quitting       bool
	now            func() time.Time
	tickPending    bool
}

// NewDashboardModel builds a read-only live dashboard model consuming updates
// from updates (normally produced by Monitor.RunLoop in another goroutine).
func NewDashboardModel(mon *Monitor, updates <-chan Update, ctx context.Context, opts DashboardOptions) *DashboardModel {
	if ctx == nil {
		ctx = context.Background()
	}
	limit := opts.HistoryLimit
	if limit <= 0 {
		limit = maxDashboardHistory
	}
	if limit > MaxHistorySessions {
		limit = MaxHistorySessions
	}
	nowFn := opts.Now
	if nowFn == nil && mon != nil && mon.opts.Now != nil {
		nowFn = mon.opts.Now
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	m := &DashboardModel{
		mon:          mon,
		ctx:          ctx,
		updates:      updates,
		historyLimit: limit,
		width:        defaultDashboardWidth,
		height:       defaultDashboardHeight,
		now:          nowFn,
	}
	if opts.InitialHistory != nil {
		copyView := *opts.InitialHistory
		m.history = &copyView
		m.historyVisible = true
	} else if opts.HistoryOnDemand {
		m.historyVisible = true
		m.historyLoading = true
	}
	return m
}

func (m *DashboardModel) Init() tea.Cmd {
	cmds := []tea.Cmd{m.waitUpdate()}
	if m.historyLoading && m.mon != nil {
		cmds = append(cmds, m.loadHistory())
	}
	if len(cmds) == 1 {
		return cmds[0]
	}
	return tea.Batch(cmds...)
}

func (m *DashboardModel) hasActive() bool {
	return m.hasUpdate && len(m.latest.Snapshot.ActiveSessions) > 0
}

// tickActiveElapsed schedules one bounded one-second display tick only while
// active agents exist, so displayed elapsed stays truthful while active.
// Historical-only idle state schedules no tick and performs no polling.
func (m *DashboardModel) tickActiveElapsed() tea.Cmd {
	if !m.hasActive() || m.tickPending {
		return nil
	}
	m.tickPending = true
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return dashboardTickMsg{} })
}

func (m *DashboardModel) waitUpdate() tea.Cmd {
	return func() tea.Msg {
		select {
		case u, ok := <-m.updates:
			if !ok {
				return dashboardClosedMsg{}
			}
			return dashboardUpdateMsg{update: u}
		case <-m.ctx.Done():
			return dashboardClosedMsg{}
		}
	}
}

func (m *DashboardModel) loadHistory() tea.Cmd {
	mon := m.mon
	ctx := m.ctx
	limit := m.historyLimit
	return func() tea.Msg {
		if mon == nil {
			return dashboardHistoryMsg{err: fmt.Errorf("monitor is not configured")}
		}
		view, err := mon.History(ctx, limit)
		return dashboardHistoryMsg{view: view, err: err}
	}
}

func (m *DashboardModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case dashboardUpdateMsg:
		m.latest = msg.update
		m.hasUpdate = true
		return m, tea.Batch(m.waitUpdate(), m.tickActiveElapsed())
	case dashboardTickMsg:
		m.tickPending = false
		return m, m.tickActiveElapsed()
	case dashboardHistoryMsg:
		m.historyLoading = false
		if msg.err != nil {
			m.historyErr = sanitizeMetadata(msg.err.Error(), 200)
			return m, nil
		}
		view := msg.view
		m.history = &view
		m.historyErr = ""
		return m, nil
	case dashboardClosedMsg:
		m.quitting = true
		return m, tea.Quit
	case tea.WindowSizeMsg:
		if msg.Width > 0 {
			m.width = msg.Width
		}
		if msg.Height > 0 {
			m.height = msg.Height
		}
		return m, nil
	case tea.KeyMsg:
		switch msg.String() {
		case "q", "ctrl+c", "esc":
			m.quitting = true
			return m, tea.Quit
		case "h":
			if m.historyVisible {
				m.historyVisible = false
				return m, nil
			}
			m.historyVisible = true
			if !m.historyLoading {
				m.historyLoading = true
				m.historyErr = ""
				return m, m.loadHistory()
			}
			return m, nil
		}
	}
	return m, nil
}

func (m *DashboardModel) View() string {
	if !m.hasUpdate {
		// A distinct first line prevents the alternate-screen incremental
		// renderer from treating the real header as unchanged and skipping it
		// on the first authoritative frame.
		return "MPM activation dashboard — loading authoritative state…\n"
	}
	snap := m.latest.Snapshot
	if len(snap.ActiveSessions) > 0 && m.now != nil {
		now := m.now().UTC()
		active := append([]SessionView(nil), snap.ActiveSessions...)
		for i := range active {
			if active[i].StartedAt > 0 {
				secs := elapsedSeconds(now, active[i].StartedAt)
				active[i].ElapsedSeconds = secs
				active[i].Elapsed = formatElapsed(secs)
			}
		}
		snap.ActiveSessions = active
	}
	return renderDashboardView(snap, dashboardViewState{
		history:        m.history,
		historyVisible: m.historyVisible,
		historyLoading: m.historyLoading,
		historyErr:     m.historyErr,
	}, m.width, m.height)
}

type dashboardViewState struct {
	history        *HistoryView
	historyVisible bool
	historyLoading bool
	historyErr     string
}

// renderDashboardView renders one bounded live-dashboard frame. Every field
// already carries sanitized metadata; output excerpts are only present when
// explicitly requested via History. No ANSI escape sequences are generated.
func renderDashboardView(s Snapshot, state dashboardViewState, width, height int) string {
	if width <= 0 {
		width = defaultDashboardWidth
	}
	if height <= 0 {
		height = defaultDashboardHeight
	}
	if height < 8 {
		height = 8
	}
	if height > 80 {
		height = 80
	}

	header := []string{
		"MPM activation dashboard — read-only",
		fmt.Sprintf("updated: %s · recent window: %s", s.GeneratedAtRFC3339, formatElapsed(s.RecentWindowSeconds)),
		"completion scope: native session outcome only — a terminal session does not verify commissioned work.",
	}
	var body []string
	body = append(body, renderDashboardActive(s.ActiveSessions)...)
	body = append(body, renderDashboardAttention(s)...)
	// History is explicit/on-demand: when requested, show it before lower
	// sections so the excerpt stays visible within the bounded frame.
	body = append(body, renderDashboardHistory(state)...)
	body = append(body, renderDashboardTerminal(s.RecentSessions)...)
	body = append(body, renderDashboardReports(s.RecentAgentReports)...)
	footer := "controls: h historical excerpts on demand · q quit · read-only; desktop notifications only from --notify observer"

	// Reserve one row so the trailing newline/trailing line never causes the
	// alternate-screen renderer to drop the top header when height matches.
	maxBody := height - 1 - len(header) - 1
	if maxBody < 0 {
		maxBody = 0
	}
	if len(body) > maxBody {
		omitted := len(body) - maxBody + 1
		if maxBody > 0 {
			body = append(body[:maxBody-1], fmt.Sprintf("… (%d more dashboard lines bounded; enlarge terminal or use --once --json)", omitted))
		} else {
			body = []string{"… (terminal too small)"}
		}
	}
	lines := append(append([]string{}, header...), body...)
	lines = append(lines, footer)

	out := make([]string, 0, len(lines))
	var b strings.Builder
	for _, line := range lines {
		clean, _, _ := sanitizeLine(line, 1024)
		line = clipUTF8Line(clean, width)
		if b.Len()+len(line)+1 > maxDashboardBytes {
			out = append(out, "… (dashboard byte budget reached)")
			break
		}
		out = append(out, line)
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return strings.Join(out, "\n")
}

func renderDashboardActive(sessions []SessionView) []string {
	lines := []string{fmt.Sprintf("Active agents: %d", len(sessions))}
	if len(sessions) == 0 {
		return append(lines, "  (none)")
	}
	limit := len(sessions)
	if limit > DefaultHumanActiveLimit {
		limit = DefaultHumanActiveLimit
	}
	for i := 0; i < limit; i++ {
		s := sessions[i]
		model := modelRef(s.Model, s.ModelVariant)
		line := fmt.Sprintf("  agent=%s state=%s elapsed=%s model=%s session=%s",
			safeLabel(s.Agent, 64), safeLabel(s.State, 32), s.Elapsed,
			safeLabel(model, 160), safeLabel(s.NativeSessionID, 128))
		if s.Watchdog.ActivityStatus != "" {
			line += fmt.Sprintf(" activity=%s telemetry=%s",
				safeLabel(s.Watchdog.ActivityStatus, 32), safeLabel(s.Watchdog.TelemetryStatus, 32))
		}
		if s.Watchdog.LongRunExceeded {
			line += " long_run_exceeded=true"
		}
		lines = append(lines, line)
	}
	if limit < len(sessions) {
		lines = append(lines, fmt.Sprintf("  … and %d more active agents", len(sessions)-limit))
	}
	return lines
}

func renderDashboardAttention(s Snapshot) []string {
	var lines []string
	missing := 0
	unknownEvidence := 0
	questionReports := 0
	for _, r := range s.RecentAgentReports {
		if _, ok := isOutstandingReport(r); ok {
			questionReports++
		}
	}
	for _, sess := range s.RecentSessions {
		switch sess.Watchdog.ReplyStatus {
		case ReplyStatusMissingReply:
			missing++
		case ReplyStatusEvidenceUnavailable:
			unknownEvidence++
		}
	}
	var questionDetails, missingDetails, activeDetails, evidenceDetails []string
	for _, r := range s.RecentAgentReports {
		class, ok := isOutstandingReport(r)
		if !ok {
			continue
		}
		questionDetails = append(questionDetails, fmt.Sprintf("  %s report from=%s to=%s id=%s subject=%q",
			class, safeLabel(r.Sender, 32), safeLabel(r.Recipient, 32),
			safeLabel(r.ID, 32), safeLabel(r.Subject, 160)))
	}
	for _, sess := range s.RecentSessions {
		switch sess.Watchdog.ReplyStatus {
		case ReplyStatusMissingReply:
			missingDetails = append(missingDetails, fmt.Sprintf("  missing report agent=%s session=%s commission=%s reply_status=%s commissioned_work_verified=false",
				safeLabel(sess.Agent, 64), safeLabel(sess.NativeSessionID, 128),
				safeLabel(sess.Watchdog.CommissionMessageID, 64), ReplyStatusMissingReply))
		case ReplyStatusEvidenceUnavailable:
			evidenceDetails = append(evidenceDetails, fmt.Sprintf("  reply evidence unavailable agent=%s session=%s (not claimed missing)",
				safeLabel(sess.Agent, 64), safeLabel(sess.NativeSessionID, 128)))
		}
	}
	for _, sess := range s.ActiveSessions {
		if sess.Watchdog.LongRunExceeded {
			activeDetails = append(activeDetails, fmt.Sprintf("  active alert agent=%s condition=long_run_exceeded elapsed=%s",
				safeLabel(sess.Agent, 64), sess.Elapsed))
		}
		switch sess.Watchdog.ActivityStatus {
		case ActivityStatusObservedInactive:
			activeDetails = append(activeDetails, fmt.Sprintf("  active alert agent=%s condition=observed_inactive inactivity_elapsed=%s",
				safeLabel(sess.Agent, 64), safeLabel(sess.Watchdog.InactivityElapsed, 32)))
		case ActivityStatusTelemetryUnavailable:
			activeDetails = append(activeDetails, fmt.Sprintf("  active alert agent=%s condition=telemetry_unavailable (not inactivity; no hang claimed)",
				safeLabel(sess.Agent, 64)))
		}
	}
	activeAlerts := len(activeDetails)
	total := questionReports + missing + activeAlerts + unknownEvidence
	lines = append(lines, fmt.Sprintf("Attention: %d (outstanding questions/blocked=%d missing reports=%d active watchdog alerts=%d reply evidence unavailable=%d)",
		total, questionReports, missing, activeAlerts, unknownEvidence))
	if total == 0 {
		return append(lines, "  (none)")
	}
	// Priority: actionable question/blocked reports and missing reports stay
	// visible ahead of repeated reply-evidence-unavailable rows.
	details := append(append(append(append([]string{}, questionDetails...), missingDetails...), activeDetails...), evidenceDetails...)
	if len(details) > dashboardAttentionLimit {
		remaining := len(details) - dashboardAttentionLimit
		details = append(details[:dashboardAttentionLimit],
			fmt.Sprintf("  … (%d more attention items bounded; use --once --json for full metadata)", remaining))
	}
	return append(lines, details...)
}

func renderDashboardTerminal(sessions []SessionView) []string {
	lines := []string{fmt.Sprintf("Recent terminal outcomes: %d", len(sessions))}
	if len(sessions) == 0 {
		return append(lines, "  (none in the recent window)")
	}
	limit := len(sessions)
	if limit > dashboardRecentLimit {
		limit = dashboardRecentLimit
	}
	for i := 0; i < limit; i++ {
		s := sessions[i]
		outcome := ""
		if s.TerminalOutcome != nil {
			outcome = *s.TerminalOutcome
		}
		elapsed := s.Elapsed
		if s.ElapsedStatus == ElapsedStatusCompletionTimeNotRecorded {
			elapsed = "not recorded (completion time not recorded)"
		}
		lines = append(lines, fmt.Sprintf("  agent=%s state=%s outcome=%s elapsed=%s session=%s terminal_class=%s timeout_status=%s completion_scope=%s commissioned_work_verified=false",
			safeLabel(s.Agent, 64), safeLabel(s.State, 32), safeLabel(outcome, 32), elapsed,
			safeLabel(s.NativeSessionID, 128), safeLabel(s.Watchdog.TerminalClass, 32),
			safeLabel(s.Watchdog.TimeoutStatus, 32), CompletionScopeNativeOnly))
	}
	if limit < len(sessions) {
		lines = append(lines, fmt.Sprintf("  (showing latest %d of %d)", limit, len(sessions)))
	}
	return lines
}

func renderDashboardReports(reports []AgentReportView) []string {
	lines := []string{fmt.Sprintf("Agent correspondence summary: %d recent metadata rows", len(reports))}
	if len(reports) == 0 {
		return append(lines, "  (none in the recent window)")
	}
	limit := len(reports)
	if limit > dashboardReportLimit {
		limit = dashboardReportLimit
	}
	for i := 0; i < limit; i++ {
		r := reports[i]
		line := fmt.Sprintf("  from=%s to=%s elapsed=%s id=%s subject=%q",
			safeLabel(r.Sender, 32), safeLabel(r.Recipient, 32), r.Elapsed,
			safeLabel(r.ID, 32), safeLabel(r.Subject, 160))
		if class := reportAttentionClass(r.Subject); class != "" {
			line += fmt.Sprintf(" classification=%s replied=%t", class, r.Replied)
		}
		lines = append(lines, line)
	}
	if limit < len(reports) {
		lines = append(lines, fmt.Sprintf("  (showing latest %d of %d metadata rows)", limit, len(reports)))
	}
	return lines
}

func renderDashboardHistory(state dashboardViewState) []string {
	if !state.historyVisible {
		return []string{"Historical excerpts: on demand only — press h to fetch bounded redacted excerpts (never pushed repeatedly)"}
	}
	if state.historyLoading {
		return []string{"Historical excerpts (on demand): loading bounded excerpts…"}
	}
	if state.historyErr != "" {
		return []string{"Historical excerpts (on demand): unavailable — " + safeLabel(state.historyErr, 200)}
	}
	if state.history == nil {
		return []string{"Historical excerpts: press h to fetch on demand"}
	}
	h := state.history
	lines := []string{fmt.Sprintf("Historical excerpts (on demand): %d of %d recent sessions (bounded, redacted, never persisted)",
		len(h.Sessions), h.Total)}
	if len(h.Sessions) == 0 {
		return append(lines, "  (no recent sessions)")
	}
	for _, s := range h.Sessions {
		lines = append(lines, fmt.Sprintf("  agent=%s session=%s state=%s",
			safeLabel(s.Agent, 64), safeLabel(s.NativeSessionID, 128), safeLabel(s.State, 32)))
		switch s.Output.Status {
		case "available":
			note := "available"
			if s.Output.Truncated {
				note += ", truncated"
			}
			if s.Output.Redacted {
				note += ", redacted"
			}
			lines = append(lines, fmt.Sprintf("    output: %s (%s, %d bytes, %d messages)",
				note, s.Output.Source, s.Output.Bytes, s.Output.MessageCount))
			textLines := strings.Split(s.Output.Text, "\n")
			maxLines := 4
			for i, text := range textLines {
				if i >= maxLines {
					lines = append(lines, fmt.Sprintf("      … (%d more output lines bounded; use --once --json --history for the bounded excerpt)", len(textLines)-maxLines))
					break
				}
				lines = append(lines, "      "+text)
			}
		default:
			note := s.Output.Status
			if s.Output.Note != "" {
				note += " — " + safeLabel(s.Output.Note, 200)
			}
			lines = append(lines, "    output: "+note)
		}
	}
	if h.Truncated {
		lines = append(lines, fmt.Sprintf("  (requested %d; %d recent sessions exist)", h.Requested, h.Total))
	}
	return lines
}

func clipUTF8Line(s string, width int) string {
	if width <= 0 || utf8.RuneCountInString(s) <= width {
		return s
	}
	if width <= 1 {
		return "…"
	}
	runes := []rune(s)
	return string(runes[:width-1]) + "…"
}
