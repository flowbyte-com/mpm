//go:build !linux

package activationmonitor

import "errors"

// ErrObserverAlreadyRunning reports that another notification observer holds
// the single-instance lock for this database scope.
var ErrObserverAlreadyRunning = errors.New("activation monitor: another notification observer is already running for this database")

// ObserverLock is a compatibility no-op outside Linux (the live inotify
// observer is Linux-only; --once and tests remain portable).
type ObserverLock struct{}

// AcquireObserverLock is a no-op outside Linux.
func AcquireObserverLock(dbPath string) (*ObserverLock, error) {
	if dbPath == "" {
		return nil, errors.New("activation monitor: observer lock requires a database path")
	}
	return &ObserverLock{}, nil
}

// Release releases the no-op lock.
func (l *ObserverLock) Release() error { return nil }
