package localbash

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
)

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand failure is effectively unreachable on supported hosts;
		// fall back to a time-based value rather than panicking.
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// readHistory loads the bounded history file. Missing history yields an
// empty slice, never a created file. Insecure or corrupt history fails closed.
func (m *Manager) readHistory() ([]Attempt, error) {
	path := m.historyPath()
	if err := verifyPrivatePath(path); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return []Attempt{}, nil
		}
		return nil, fmt.Errorf("read bash history: %w", err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil, fmt.Errorf("bash history is empty/corrupt")
	}
	var entries []Attempt
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, fmt.Errorf("invalid bash history: %w", err)
	}
	if entries == nil {
		entries = []Attempt{}
	}
	for i := range entries {
		if strings.TrimSpace(entries[i].ID) == "" || strings.TrimSpace(entries[i].Outcome) == "" {
			return nil, fmt.Errorf("invalid bash history entry at index %d", i)
		}
	}
	return entries, nil
}

func trimHistory(entries []Attempt) []Attempt {
	if len(entries) <= MaxHistoryEntries {
		return entries
	}
	return append([]Attempt(nil), entries[len(entries)-MaxHistoryEntries:]...)
}

func (m *Manager) writeHistoryLocked(entries []Attempt) error {
	entries = trimHistory(entries)
	if entries == nil {
		entries = []Attempt{}
	}
	data, err := json.Marshal(entries)
	if err != nil {
		return fmt.Errorf("encode bash history: %w", err)
	}
	data = append(data, '\n')
	return atomicWritePrivate(m.historyPath(), data)
}

// RecordRefusal persists one refused attempt (for example disabled state or
// an invalid command) with no execution. It fails if the private history
// cannot be read, verified or replaced.
func (m *Manager) recordAttempt(a Attempt) error {
	return m.withLock(func() error {
		entries, err := m.readHistory()
		if err != nil {
			return err
		}
		entries = append(entries, a)
		return m.writeHistoryLocked(entries)
	})
}

// beginAttempt persists a running placeholder before any child process is
// started. Returned errors mean the audit record could not be written, which
// callers must treat as a fail-closed refusal to execute.
func (m *Manager) beginAttempt(command string, redacted, truncated bool, started time.Time) (Attempt, error) {
	a := Attempt{
		ID:               fmt.Sprintf("bash-%d-%s", started.UnixNano(), randomHex(8)),
		StartedAt:        started.Unix(),
		StartedAtRFC3339: started.UTC().Format(time.RFC3339),
		DurationMs:       0,
		Outcome:          OutcomeRunning,
		Command:          command,
		CommandRedacted:  redacted,
		CommandTruncated: truncated,
	}
	err := m.withLock(func() error {
		entries, err := m.readHistory()
		if err != nil {
			return err
		}
		entries = append(entries, a)
		return m.writeHistoryLocked(entries)
	})
	return a, err
}

// finishAttempt updates the running record in place. A missing record is an
// audit failure (never silently dropped).
func (m *Manager) finishAttempt(id, outcome string, exitCode *int, reason string, completed time.Time, duration time.Duration, cleaned bool) error {
	return m.withLock(func() error {
		entries, err := m.readHistory()
		if err != nil {
			return err
		}
		idx := -1
		for i := len(entries) - 1; i >= 0; i-- {
			if entries[i].ID == id {
				idx = i
				break
			}
		}
		if idx < 0 {
			return fmt.Errorf("bash history attempt %s is missing", id)
		}
		entries[idx].Outcome = outcome
		entries[idx].Reason = reason
		entries[idx].ExitCode = exitCode
		entries[idx].CompletedAt = completed.Unix()
		entries[idx].CompletedAtRFC3339 = completed.UTC().Format(time.RFC3339)
		entries[idx].DurationMs = duration.Milliseconds()
		entries[idx].ProcessGroupCleaned = cleaned
		return m.writeHistoryLocked(entries)
	})
}

// History returns the newest attempts first, bounded to limit entries. limit
// zero uses DefaultHistoryLimit. The total is the stored history size before
// the page limit is applied.
func (m *Manager) History(limit int) (entries []Attempt, total int, err error) {
	if limit == 0 {
		limit = DefaultHistoryLimit
	}
	if limit < 1 || limit > MaxHistoryEntries {
		return nil, 0, fmt.Errorf("limit must be between 1 and %d", MaxHistoryEntries)
	}
	all, err := m.readHistory()
	if err != nil {
		return nil, 0, err
	}
	total = len(all)
	out := make([]Attempt, 0, minInt(limit, len(all)))
	for i := len(all) - 1; i >= 0 && len(out) < limit; i-- {
		e := all[i]
		cmd, redacted, truncated := SanitizeCommand(e.Command)
		e.Command = cmd
		e.CommandRedacted = e.CommandRedacted || redacted
		e.CommandTruncated = e.CommandTruncated || truncated
		out = append(out, e)
	}
	return out, total, nil
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
