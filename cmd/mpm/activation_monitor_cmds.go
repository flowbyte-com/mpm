package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	core "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/config"
	oc "github.com/flowbyte-com/mpm-core/opencode"
	"github.com/flowbyte-com/mpm-core/usererror"
	"github.com/flowbyte-com/mpm/internal/activationmonitor"
)

type activationMonitorFlags struct {
	notify     bool
	background bool
	once       bool
	json       bool
	history    bool
	longRun    time.Duration
	inactivity time.Duration
	replyGrace time.Duration
}

func parseActivationMonitorFlags(args []string) (*activationMonitorFlags, error) {
	f := &activationMonitorFlags{
		longRun:    activationmonitor.DefaultLongRunThreshold,
		inactivity: activationmonitor.DefaultInactivityThreshold,
		replyGrace: activationmonitor.DefaultReplyGrace,
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		name, inline, hasInline := strings.Cut(arg, "=")
		take := func() (string, error) {
			if hasInline {
				return inline, nil
			}
			if i+1 >= len(args) {
				return "", fmt.Errorf("%s requires a value", name)
			}
			i++
			return args[i], nil
		}
		parseDuration := func(label, raw string) (time.Duration, error) {
			d, err := time.ParseDuration(strings.TrimSpace(raw))
			if err != nil || d <= 0 {
				return 0, fmt.Errorf("%s must be a positive duration (for example 45m or 15m), got %q", label, raw)
			}
			return d, nil
		}
		switch name {
		case "--notify", "--background", "--once", "--json", "-j", "--history":
			if hasInline {
				return nil, fmt.Errorf("%s does not take a value", name)
			}
			switch name {
			case "--notify":
				f.notify = true
			case "--background":
				f.background = true
			case "--once":
				f.once = true
			case "--json", "-j":
				f.json = true
			case "--history":
				f.history = true
			}
		case "--long-run":
			v, err := take()
			if err != nil {
				return nil, err
			}
			d, err := parseDuration(name, v)
			if err != nil {
				return nil, err
			}
			f.longRun = d
		case "--inactivity":
			v, err := take()
			if err != nil {
				return nil, err
			}
			d, err := parseDuration(name, v)
			if err != nil {
				return nil, err
			}
			f.inactivity = d
		case "--reply-grace":
			v, err := take()
			if err != nil {
				return nil, err
			}
			d, err := parseDuration(name, v)
			if err != nil {
				return nil, err
			}
			f.replyGrace = d
		default:
			return nil, fmt.Errorf("unknown flag: %s", arg)
		}
	}
	return f, nil
}

func handleActivationMonitor(args []string) int {
	f, err := parseActivationMonitorFlags(args)
	if err != nil {
		usererror.Error("mpm activation monitor: %v", err)
		return 1
	}
	if f.notify && f.once {
		usererror.Error("mpm activation monitor: --notify enables live desktop notifications; omit --once")
		return 1
	}
	if f.background && f.once {
		usererror.Error("mpm activation monitor: --background runs the non-interactive read-only service observer; omit --once")
		return 1
	}
	ro, err := getDBReadOnly()
	if err != nil || ro == nil {
		usererror.Error("mpm activation monitor: database unavailable (read-only; database must already exist): %v", err)
		return 1
	}
	opts := activationmonitor.Options{
		Now:                 time.Now,
		LongRunThreshold:    f.longRun,
		InactivityThreshold: f.inactivity,
		ReplyGrace:          f.replyGrace,
	}
	if reader := newActivationMonitorRuntimeReader(); reader != nil {
		opts.OutputReader = reader
		opts.TelemetryReader = reader
	}
	if f.once {
		defer ro.Close()
		mon, err := activationmonitor.New(ro, opts)
		if err != nil {
			usererror.Error("mpm activation monitor: %v", err)
			return 1
		}
		update, err := mon.Refresh(context.Background())
		if err != nil {
			usererror.Error("mpm activation monitor: %v", err)
			return 1
		}
		renderOpts := activationmonitor.RenderOptions{}
		if f.history {
			history, herr := mon.History(context.Background(), activationmonitor.DefaultHistorySessions)
			if herr != nil {
				usererror.Error("mpm activation monitor: history: %v", herr)
				return 1
			}
			renderOpts.History = &history
		}
		if f.json {
			if err := activationmonitor.RenderJSONWithOptions(os.Stdout, update, renderOpts); err != nil {
				usererror.Error("mpm activation monitor: %v", err)
				return 1
			}
		} else if err := activationmonitor.RenderHumanWithOptions(os.Stdout, update, renderOpts); err != nil {
			usererror.Error("mpm activation monitor: %v", err)
			return 1
		}
		return 0
	}
	opts.ReopenDB = func() (core.CoreDB, error) {
		dm, reopenErr := getDBReadOnly()
		if reopenErr != nil {
			return nil, reopenErr
		}
		return dm, nil
	}
	mon, err := activationmonitor.New(ro, opts)
	if err != nil {
		ro.Close()
		usererror.Error("mpm activation monitor: %v", err)
		return 1
	}
	defer mon.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// A background/notification observer is a single-instance scope per
	// database path; duplicate observers would duplicate desktop
	// notifications or journal streams. The live dashboard without --notify
	// or --background never acquires this lock and never sends notifications,
	// so dashboard reopen cannot replay or duplicate them.
	if f.notify || f.background {
		lock, lockErr := activationmonitor.AcquireObserverLock(ro.DBPath())
		if lockErr != nil {
			if f.background && errors.Is(lockErr, activationmonitor.ErrObserverAlreadyRunning) {
				usererror.Error("mpm activation monitor: another activation monitor instance is already running for this database")
				return 1
			}
			usererror.Error("mpm activation monitor: %v", lockErr)
			return 1
		}
		defer func() { _ = lock.Release() }()
	}
	var notifier activationmonitor.Notifier
	notifyActive := f.notify
	if f.notify {
		n, err := activationmonitor.NewNotifySend()
		if err != nil {
			if f.background {
				// Automatic monitor startup must remain useful on headless
				// hosts: keep the read-only observer running without desktop
				// notifications instead of crash-looping the systemd unit.
				usererror.Warn("activation monitor: %v; continuing read-only background observer without desktop notifications", err)
				notifyActive = false
			} else {
				usererror.Error("mpm activation monitor: %v", err)
				return 1
			}
		} else if f.background {
			if !activationmonitor.DesktopSessionAvailable() {
				usererror.Warn("activation monitor: no active user desktop session; continuing read-only background observer and skipping notifications until a session is available")
			}
			notifier = activationmonitor.SessionAwareNotifier{Inner: n}
		} else {
			notifier = n
		}
	}
	watcher, err := activationmonitor.NewInotifyWatcher(ro.DBPath())
	if err != nil {
		usererror.Error("mpm activation monitor: %v", err)
		return 1
	}
	var initialHistory *activationmonitor.HistoryView
	if f.history {
		history, herr := mon.History(ctx, activationmonitor.DefaultHistorySessions)
		if herr != nil {
			usererror.Error("mpm activation monitor: history: %v", herr)
			return 1
		}
		initialHistory = &history
	}
	// --notify and --background are always independent non-interactive
	// observers, even on a TTY; only the notification-free foreground path
	// may enter the live dashboard.
	if !f.json && !f.notify && !f.background && isatty(os.Stdout) && isatty(os.Stdin) {
		return runActivationDashboard(ctx, mon, watcher, initialHistory)
	}
	err = mon.Run(ctx, watcher, activationmonitor.RunOptions{
		Out:            os.Stdout,
		ErrOut:         os.Stderr,
		JSON:           f.json,
		Notify:         notifyActive,
		Notifier:       notifier,
		InitialHistory: initialHistory,
	})
	if err != nil {
		usererror.Error("mpm activation monitor: %v", err)
		return 1
	}
	return 0
}

// runActivationDashboard runs the single live read-only TTY dashboard over
// the shared Monitor loop. It never notifies; --notify is excluded from this
// path and remains the independent background observer.
func runActivationDashboard(parent context.Context, mon *activationmonitor.Monitor, watcher activationmonitor.EventSource, initialHistory *activationmonitor.HistoryView) int {
	runCtx, cancel := context.WithCancel(parent)
	defer cancel()
	updates := make(chan activationmonitor.Update, 1)
	loopDone := make(chan error, 1)
	go func() {
		loopErr := mon.RunLoop(runCtx, watcher, activationmonitor.RunOptions{
			ErrOut: os.Stderr,
		}, func(update activationmonitor.Update) error {
			select {
			case updates <- update:
			case <-runCtx.Done():
			}
			return nil
		})
		if loopErr != nil {
			close(updates)
		}
		loopDone <- loopErr
	}()
	model := activationmonitor.NewDashboardModel(mon, updates, runCtx, activationmonitor.DashboardOptions{
		InitialHistory: initialHistory,
	})
	prog := tea.NewProgram(model, tea.WithAltScreen(), tea.WithContext(runCtx))
	_, runErr := prog.Run()
	cancel()
	loopErr := <-loopDone
	if loopErr != nil {
		usererror.Error("mpm activation monitor: %v", loopErr)
		return 1
	}
	if runErr != nil && !errors.Is(runErr, tea.ErrProgramKilled) && !errors.Is(runErr, context.Canceled) {
		usererror.Error("mpm activation monitor: %v", runErr)
		return 1
	}
	return 0
}

// activationMonitorRuntimeReader adapts the existing read-only OpenCode
// inspector to the monitor's output and timing-telemetry interfaces. It never
// launches or mutates a session and exposes no session text through telemetry.
type activationMonitorRuntimeReader struct {
	insp              *oc.Inspector
	unavailableReason string
}

// newActivationMonitorRuntimeReader returns the existing read-only OpenCode
// inspector when a CLI candidate is trusted by explicit override or canonical
// install location. Resolution uses MPM_OPENCODE_BIN (an explicit operator
// path) or the canonical per-user install at $HOME/.opencode/bin/opencode; it
// never resolves a bare PATH `opencode`, which may be the desktop GUI
// launcher. Resolution checks only filesystem shape (regular executable) and
// never probes contents. Missing or invalid runtime support is not fatal: the
// monitor reports recent output and timing telemetry as unavailable with the
// bounded resolution reason.
func newActivationMonitorRuntimeReader() *activationMonitorRuntimeReader {
	resolution, err := oc.ResolveCLI()
	if err != nil {
		return &activationMonitorRuntimeReader{unavailableReason: oc.CLIUnavailableReason(err)}
	}
	insp, err := oc.NewInspector(resolution.Path, config.GetMPMDir(), 5*time.Second)
	if err != nil {
		return &activationMonitorRuntimeReader{unavailableReason: "inspector_unavailable"}
	}
	return &activationMonitorRuntimeReader{insp: insp}
}

func (r *activationMonitorRuntimeReader) RecentAssistantMessages(ctx context.Context, sessionID string, maxMessages int) ([]string, error) {
	if r == nil || r.insp == nil {
		return nil, errors.New("opencode inspector is unavailable")
	}
	return r.insp.RecentAssistantMessages(ctx, sessionID, maxMessages)
}

func (r *activationMonitorRuntimeReader) SessionTelemetry(ctx context.Context, sessionID string) (activationmonitor.SessionTelemetry, error) {
	base := activationmonitor.SessionTelemetry{
		Source: activationmonitor.TelemetrySourceLabel,
	}
	if r == nil || r.insp == nil {
		base.Reason = "inspector_unavailable"
		if r != nil && r.unavailableReason != "" {
			base.Reason = r.unavailableReason
		}
		return base, nil
	}
	state, err := r.insp.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, oc.ErrSessionNotFound) {
			base.Reason = "session_not_found"
			return base, nil
		}
		base.Reason = "query_failed"
		return base, err
	}
	if state == nil || state.Time == nil || state.Time.Updated <= 0 {
		base.Reason = "metadata_missing"
		return base, nil
	}
	busyOpen := state.Time.Busy != nil && (state.Time.Idle == nil || *state.Time.Busy > *state.Time.Idle)
	idleClosed := state.Time.Idle != nil && (state.Time.Busy == nil || *state.Time.Idle >= *state.Time.Busy)
	return activationmonitor.SessionTelemetry{
		Available:  true,
		Source:     activationmonitor.TelemetrySourceLabel,
		Outcome:    state.Outcome,
		CreatedAt:  state.Time.Created,
		UpdatedAt:  state.Time.Updated,
		BusyOpen:   busyOpen,
		IdleClosed: idleClosed,
	}, nil
}
