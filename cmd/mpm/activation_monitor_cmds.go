package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	core "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/config"
	oc "github.com/flowbyte-com/mpm-core/opencode"
	"github.com/flowbyte-com/mpm-core/usererror"
	"github.com/flowbyte-com/mpm/internal/activationmonitor"
)

type activationMonitorFlags struct {
	notify bool
	once   bool
	json   bool
}

func parseActivationMonitorFlags(args []string) (*activationMonitorFlags, error) {
	f := &activationMonitorFlags{}
	for _, arg := range args {
		switch arg {
		case "--notify":
			f.notify = true
		case "--once":
			f.once = true
		case "--json", "-j":
			f.json = true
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
	ro, err := getDBReadOnly()
	if err != nil || ro == nil {
		usererror.Error("mpm activation monitor: database unavailable (read-only; database must already exist): %v", err)
		return 1
	}
	opts := activationmonitor.Options{
		Now:          time.Now,
		OutputReader: newActivationMonitorOutputReader(),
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
		if f.json {
			if err := activationmonitor.RenderJSON(os.Stdout, update); err != nil {
				usererror.Error("mpm activation monitor: %v", err)
				return 1
			}
		} else if err := activationmonitor.RenderHuman(os.Stdout, update); err != nil {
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
	var notifier activationmonitor.Notifier
	if f.notify {
		n, err := activationmonitor.NewNotifySend()
		if err != nil {
			usererror.Error("mpm activation monitor: %v", err)
			return 1
		}
		notifier = n
	}
	watcher, err := activationmonitor.NewInotifyWatcher(ro.DBPath())
	if err != nil {
		usererror.Error("mpm activation monitor: %v", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err = mon.Run(ctx, watcher, activationmonitor.RunOptions{
		Out:      os.Stdout,
		ErrOut:   os.Stderr,
		JSON:     f.json,
		Notify:   f.notify,
		Notifier: notifier,
	})
	if err != nil {
		usererror.Error("mpm activation monitor: %v", err)
		return 1
	}
	return 0
}

// newActivationMonitorOutputReader returns the existing read-only OpenCode
// inspector when the runtime executable is available. Missing runtime support
// is not fatal: the monitor reports recent output as unavailable.
func newActivationMonitorOutputReader() activationmonitor.OutputReader {
	bin := os.Getenv(oc.EnvOpenCodeBin)
	if strings.TrimSpace(bin) == "" {
		bin = "opencode"
	}
	resolved, err := exec.LookPath(bin)
	if err != nil {
		return nil
	}
	insp, err := oc.NewInspector(resolved, config.GetMPMDir(), 5*time.Second)
	if err != nil {
		return nil
	}
	return insp
}
