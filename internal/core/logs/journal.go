package logs

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const (
	maxJournalLines = 500
	maxJournalBytes = 2 * 1024 * 1024
)

var fixedJournalUnits = map[string]string{
	SourceSchedulerLog: UnitScheduler,
	SourceGatewayLog:   UnitGateway,
	SourceMonitorLog:   UnitMonitor,
}

func defaultJournalRunner(ctx context.Context, unit string, lines int) (string, error) {
	if lines <= 0 || lines > maxJournalLines {
		lines = maxJournalLines
	}
	path, err := exec.LookPath("journalctl")
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, path, "--user", "-u", unit, "-n", strconv.Itoa(lines), "--no-pager", "-o", "short-iso")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	data, rerr := io.ReadAll(io.LimitReader(stdout, maxJournalBytes+1))
	if rerr != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return "", rerr
	}
	if len(data) > maxJournalBytes {
		// Do not leave journalctl blocked on a full pipe after we stop
		// reading; kill it before waiting so the work stays bounded.
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return "", fmt.Errorf("journal output exceeded %d bytes", maxJournalBytes)
	}
	waitErr := cmd.Wait()
	if waitErr != nil && len(bytes.TrimSpace(data)) == 0 {
		return "", waitErr
	}
	return string(data), nil
}

func parseJournalTS(field string) (time.Time, bool) {
	for _, layout := range []string{
		time.RFC3339Nano,
		"2006-01-02T15:04:05-0700",
		"2006-01-02T15:04:05.999999999-0700",
		"2006-01-02 15:04:05",
	} {
		if t, err := time.Parse(layout, field); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func fetchJournal(ctx context.Context, st *queryState, source string) fetchResult {
	unit, ok := fixedJournalUnits[source]
	if !ok {
		return unavailable(source, "unit_not_allowed")
	}
	if !st.opts.AllowJournals {
		return unavailable(source, "journal_local_cli_only")
	}
	lines := maxJournalLines
	if st.maxScan > 0 && st.maxScan < lines {
		lines = st.maxScan
	}
	var runner JournalRunner = defaultJournalRunner
	if st.opts.JournalRunner != nil {
		runner = st.opts.JournalRunner
	}
	runCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := runner(runCtx, unit, lines)
	if err != nil {
		return unavailable(source, "journal_unavailable")
	}
	rawLines := strings.Split(strings.TrimRight(out, "\r\n"), "\n")
	entries := make([]Entry, 0, len(rawLines))
	scanned := 0
	truncated := false
	// journalctl -n emits chronological order; the unified surface is
	// newest-first, so walk the bounded tail backwards.
	for i := len(rawLines) - 1; i >= 0; i-- {
		if scanned >= st.maxScan {
			truncated = true
			break
		}
		line := strings.TrimRight(rawLines[i], "\r")
		if strings.TrimSpace(line) == "" || line == "-- No entries --" {
			continue
		}
		scanned++
		fields := strings.Fields(line)
		ts := time.Time{}
		if len(fields) > 0 {
			if t, ok := parseJournalTS(fields[0]); ok {
				ts = t
			}
		}
		if ts.IsZero() {
			// Unparseable journal line: keep it truthful by skipping it
			// rather than fabricating a timestamp.
			continue
		}
		if ts.Unix() < st.since {
			break // older lines are all older still
		}
		if ts.Unix() > st.until {
			continue
		}
		sev := SeverityInfo
		lower := strings.ToLower(line)
		switch {
		case strings.Contains(lower, "level=error") || strings.Contains(lower, " level=error ") || strings.Contains(line, " ERROR "):
			sev = SeverityError
		case strings.Contains(lower, "level=warn") || strings.Contains(lower, " level=warn ") || strings.Contains(line, " WARN "):
			sev = SeverityWarn
		case strings.Contains(lower, "level=debug"):
			sev = SeverityDebug
		}
		if severityRank(sev) < st.minRank {
			continue
		}
		msg, redacted, trunc := cleanMessage(line, MaxMessageBytes)
		e := Entry{
			TS: formatTS(ts), Source: source, ID: hashID("journal", unit, line),
			Severity: sev, Event: "journal.line", Message: msg, Scope: "local",
			Metadata: map[string]string{"unit": unit},
			Redacted: redacted, Truncated: trunc,
		}
		if !entryAfterCursor(e, st.cursor) {
			continue
		}
		entries = append(entries, e)
		if len(entries) >= st.req.Limit+1 {
			break
		}
	}
	return okOrEmpty(source, entries, truncated)
}
