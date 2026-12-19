//go:build !linux

package activationmonitor

import (
	"context"
	"errors"
)

// InotifyWatcher is unavailable outside Linux. The type exists so the CLI
// compiles everywhere and reports a clear platform error instead of a build
// failure.
type InotifyWatcher struct{}

func NewInotifyWatcher(string) (*InotifyWatcher, error) {
	return nil, errors.New("activation monitor notifications require Linux inotify (this platform is unsupported)")
}

func (w *InotifyWatcher) Wait(context.Context) (Change, error) {
	return Change{}, errors.New("activation monitor: inotify is unsupported on this platform")
}

func (w *InotifyWatcher) Close() error { return nil }
