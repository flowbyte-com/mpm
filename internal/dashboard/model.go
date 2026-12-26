package dashboard

import (
	"context"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

const (
	defaultModelWidth  = 120
	defaultModelHeight = 40
)

// ModelOptions configures the read-only live dashboard TUI model.
type ModelOptions struct {
	Width  int
	Height int
	// Now is the display clock for locally-advancing active elapsed time.
	// Nil uses time.Now.
	Now func() time.Time
}

type snapshotMsg struct{ snapshot Snapshot }
type updatesClosedMsg struct{}
type elapsedTickMsg struct{}

// Model is a small bubbletea model consuming complete read-only Snapshots.
// It does not poll the database or providers; the runner sends snapshots on
// events and bounded external-state refreshes.
type Model struct {
	ctx         context.Context
	updates     <-chan Snapshot
	latest      Snapshot
	hasSnapshot bool
	width       int
	height      int
	quitting    bool
	now         func() time.Time
	tickPending bool
}

// NewModel builds the live dashboard model.
func NewModel(updates <-chan Snapshot, ctx context.Context, opts ModelOptions) *Model {
	if ctx == nil {
		ctx = context.Background()
	}
	width := opts.Width
	if width <= 0 {
		width = defaultModelWidth
	}
	height := opts.Height
	if height <= 0 {
		height = defaultModelHeight
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Model{
		ctx:     ctx,
		updates: updates,
		width:   width,
		height:  height,
		now:     nowFn,
	}
}

func (m *Model) Init() tea.Cmd {
	return tea.Batch(m.waitUpdate(), m.tickActiveElapsed())
}

func (m *Model) waitUpdate() tea.Cmd {
	return func() tea.Msg {
		select {
		case s, ok := <-m.updates:
			if !ok {
				return updatesClosedMsg{}
			}
			return snapshotMsg{snapshot: s}
		case <-m.ctx.Done():
			return updatesClosedMsg{}
		}
	}
}

func (m *Model) hasActive() bool {
	return m.hasSnapshot && len(m.latest.RunningAgents.Items) > 0
}

func (m *Model) tickActiveElapsed() tea.Cmd {
	if !m.hasActive() || m.tickPending {
		return nil
	}
	m.tickPending = true
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return elapsedTickMsg{} })
}

// Update handles snapshots, terminal resize, clean exit keys and the bounded
// elapsed-time tick while active agents exist.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case snapshotMsg:
		m.latest = msg.snapshot
		m.hasSnapshot = true
		return m, tea.Batch(m.waitUpdate(), m.tickActiveElapsed())
	case elapsedTickMsg:
		m.tickPending = false
		return m, m.tickActiveElapsed()
	case updatesClosedMsg:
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
		}
	}
	return m, nil
}

// View renders the current bounded frame.
func (m *Model) View() string {
	if !m.hasSnapshot {
		return "MPM dashboard — loading authoritative state…\n"
	}
	snap := m.latest
	if len(snap.RunningAgents.Items) > 0 && m.now != nil {
		now := m.now().UTC()
		items := append([]RunningAgentView(nil), snap.RunningAgents.Items...)
		for i := range items {
			if items[i].StartedAt > 0 {
				sec := now.Unix() - items[i].StartedAt
				if sec < 0 {
					sec = 0
				}
				items[i].ElapsedSeconds = sec
				items[i].Elapsed = (time.Duration(sec) * time.Second).String()
			}
		}
		snap.RunningAgents.Items = items
	}
	return RenderSnapshot(snap, m.width, m.height)
}
