package logs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	maxCoordinationFileBytes = 4 * 1024 * 1024
	maxCoordinationRecords   = 1000
	maxEvidenceRefs          = 8
)

type coordinationRecord struct {
	ID              string   `json:"id"`
	TS              string   `json:"ts"`
	ProjectID       string   `json:"project_id"`
	Agent           string   `json:"agent"`
	WakeID          string   `json:"wake_id,omitempty"`
	Trigger         string   `json:"trigger,omitempty"`
	Outcome         string   `json:"outcome"`
	EvidenceRefs    []string `json:"evidence_refs,omitempty"`
	Blocker         string   `json:"blocker,omitempty"`
	Summary         string   `json:"summary,omitempty"`
	TerminalClass   string   `json:"terminal_class,omitempty"`
	TimeoutStatus   string   `json:"timeout_status,omitempty"`
	TimeoutEvidence string   `json:"timeout_evidence,omitempty"`
}

type coordinationEnvelope struct {
	Entries []coordinationRecord `json:"entries"`
}

func fetchCoordination(ctx context.Context, st *queryState) fetchResult {
	if st.req.Session != "" {
		return okOrEmpty(SourceCoordination, nil, false)
	}
	path := st.opts.CoordinationPath
	if path == "" && st.opts.Workspace != "" {
		path = filepath.Join(st.opts.Workspace, "coordination", "history.json")
	}
	if path == "" {
		return unavailable(SourceCoordination, "path_not_configured")
	}
	if err := verifyCoordinationPath(path); err != nil {
		if os.IsNotExist(err) {
			return okOrEmpty(SourceCoordination, nil, false)
		}
		return unavailable(SourceCoordination, "unsafe_or_insecure_path")
	}
	if st, err := os.Lstat(path); err != nil {
		if os.IsNotExist(err) {
			return okOrEmpty(SourceCoordination, nil, false)
		}
		return unavailable(SourceCoordination, "read_failed")
	} else if st.Size() > maxCoordinationFileBytes {
		return unavailable(SourceCoordination, "file_too_large")
	}
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return okOrEmpty(SourceCoordination, nil, false)
		}
		return unavailable(SourceCoordination, "read_failed")
	}
	raw, rerr := io.ReadAll(io.LimitReader(f, maxCoordinationFileBytes+1))
	cerr := f.Close()
	if rerr != nil {
		return unavailable(SourceCoordination, "read_failed")
	}
	if cerr != nil {
		return unavailable(SourceCoordination, "read_failed")
	}
	if len(raw) > maxCoordinationFileBytes {
		return unavailable(SourceCoordination, "file_too_large")
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return unavailable(SourceCoordination, "corrupt")
	}
	var records []coordinationRecord
	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trimmed, "[") {
		if err := json.Unmarshal([]byte(trimmed), &records); err != nil {
			return unavailable(SourceCoordination, "corrupt")
		}
	} else {
		var env coordinationEnvelope
		if err := json.Unmarshal([]byte(trimmed), &env); err != nil {
			return unavailable(SourceCoordination, "corrupt")
		}
		records = env.Entries
	}
	// Order by timestamp before enforcing the rolling 1,000-record reader
	// cap; equal timestamps keep file order for deterministic rotation.
	sort.SliceStable(records, func(i, j int) bool {
		ti, oki := parseTS(records[i].TS)
		tj, okj := parseTS(records[j].TS)
		if oki && okj {
			return ti.Before(tj)
		}
		if oki != okj {
			return !oki
		}
		return false
	})
	truncated := false
	if len(records) > maxCoordinationRecords {
		records = records[len(records)-maxCoordinationRecords:]
		truncated = true
	}
	entries := make([]Entry, 0, len(records))
	for _, rec := range records {
		if err := ctx.Err(); err != nil {
			return unavailable(SourceCoordination, "cancelled")
		}
		if rec.ProjectID != "" && st.req.ProjectID != "" && rec.ProjectID != st.req.ProjectID {
			continue
		}
		if st.opts.GatewayScope && rec.ProjectID != st.opts.FixedProjectID {
			continue
		}
		agent := rec.Agent
		if agent == "" {
			agent = FixedOmegaAgentID
		}
		if st.req.AgentID != "" && agent != st.req.AgentID {
			continue
		}
		ts, ok := parseTS(rec.TS)
		if !ok {
			continue
		}
		if ts.Unix() < st.since || ts.Unix() > st.until {
			continue
		}
		sev := SeverityInfo
		switch strings.ToLower(rec.Outcome) {
		case "failed":
			sev = SeverityError
		case "blocked":
			sev = SeverityWarn
		}
		if severityRank(sev) < st.minRank {
			continue
		}
		id := rec.ID
		if id == "" || len(id) > 128 || !controlFree(id) {
			id = "coord-" + shortHash(rec.TS+"\x00"+rec.ProjectID+"\x00"+agent+"\x00"+rec.WakeID+"\x00"+rec.Outcome+"\x00"+rec.Summary)
		}
		summary := ""
		redacted := false
		truncEntry := false
		if rec.Summary != "" {
			var r, tr bool
			summary, r, tr = cleanMessage(rec.Summary, 256)
			redacted = redacted || r
			truncEntry = truncEntry || tr
		}
		blocker := ""
		if rec.Blocker != "" {
			var r, tr bool
			blocker, r, tr = cleanMessage(rec.Blocker, 256)
			redacted = redacted || r
			truncEntry = truncEntry || tr
		}
		msg := "outcome=" + cleanToken(rec.Outcome, 64)
		if summary != "" {
			msg += " summary=" + summary
		}
		if blocker != "" {
			msg += " blocker=" + blocker
		}
		event := rec.Trigger
		if event == "" {
			event = rec.Outcome
		}
		event, rEv := cleanField(event, MaxFieldBytes)
		meta := map[string]string{
			"outcome": cleanToken(rec.Outcome, 64),
		}
		addToken := func(k, v string, max int) {
			if strings.TrimSpace(v) == "" {
				return
			}
			cleaned, r := cleanField(v, max)
			meta[k] = cleaned
			redacted = redacted || r
		}
		addToken("wake_id", rec.WakeID, MaxFieldBytes)
		addToken("trigger", rec.Trigger, MaxFieldBytes)
		addToken("terminal_class", rec.TerminalClass, 64)
		addToken("timeout_status", rec.TimeoutStatus, 64)
		addToken("timeout_evidence", rec.TimeoutEvidence, MaxMetaBytes)
		if refs := safeEvidenceRefs(rec.EvidenceRefs); len(refs) > 0 {
			meta["evidence_refs"] = strings.Join(refs, ",")
		}
		e := Entry{
			TS: formatTS(ts), Source: SourceCoordination, ID: id,
			Severity: sev, Event: event, Message: msg,
			ProjectID: cleanToken(rec.ProjectID, MaxFieldBytes),
			Agent:     cleanToken(agent, 64), Scope: "project",
			Metadata: meta, Redacted: redacted || rEv, Truncated: truncEntry,
		}
		entries = append(entries, e)
	}
	return okOrEmpty(SourceCoordination, entries, truncated)
}

func verifyCoordinationPath(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
		return fmt.Errorf("unsafe coordination history path")
	}
	if st.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("coordination history permissions too wide")
	}
	dir := filepath.Dir(path)
	di, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if di.Mode()&os.ModeSymlink != 0 || !di.IsDir() {
		return fmt.Errorf("unsafe coordination history directory")
	}
	if di.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("coordination history directory permissions too wide")
	}
	return nil
}

func safeEvidenceRefs(raw []string) []string {
	out := make([]string, 0, maxEvidenceRefs)
	for _, r := range raw {
		if len(out) >= maxEvidenceRefs {
			break
		}
		r = strings.TrimSpace(r)
		if r == "" || len(r) > 256 || !controlFree(r) || strings.ContainsAny(r, " \t\r\n") {
			continue
		}
		if !(strings.HasPrefix(r, "mpm://") || strings.HasPrefix(r, "https://") ||
			strings.HasPrefix(r, "msg-") || strings.HasPrefix(r, "req-") ||
			strings.HasPrefix(r, "wk-") || strings.HasPrefix(r, "att-")) {
			continue
		}
		cleaned, redacted, truncated := cleanMessage(r, 256)
		if redacted || cleaned != r {
			continue
		}
		_ = truncated
		out = append(out, cleaned)
	}
	return out
}

func shortHash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])[:16]
}
