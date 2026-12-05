package update

import (
	"fmt"
	"path/filepath"
)

// ReadinessVerdict is the updater-side readiness signal.
//
// It is deliberately narrower than the A-E host-readiness checker:
// stale MPM processes are a definite "restart before trusting the
// runtime" condition, while an empty active release or unreadable
// evidence is reported as unknown rather than a pass. The full
// checker remains the authoritative verdict.
func ReadinessVerdict(st Status) (verdict, detail string, exit int) {
	if len(st.Stale.Stale) > 0 {
		return "STALE", fmt.Sprintf("%d MPM process(es) predate the active release; restart them", len(st.Stale.Stale)), 1
	}
	if st.Stale.ActiveRev == "" {
		return "UNKNOWN", "no active release, so running processes cannot be compared to one", 0
	}
	if st.Stale.UnknownCount > 0 {
		return "UNKNOWN", fmt.Sprintf("%d process(es) had unreadable evidence; no readiness claim made", st.Stale.UnknownCount), 0
	}
	return "OK", "no stale MPM processes detected (process inventory is not the full A-E check)", 0
}

// StatusService is one service's health in the status report.
type StatusService struct {
	Name   string `json:"name"`
	Active bool   `json:"active"`
}

// StatusReport is the machine-readable form of `update --status`.
// Both `mpm-update` and the in-process `mpm update` path marshal this
// same shape, so the two surfaces cannot drift.
type StatusReport struct {
	ActiveRev         string          `json:"active_rev"`
	ActiveCommit      string          `json:"active_commit,omitempty"`
	ActiveVersion     string          `json:"active_version,omitempty"`
	PreviousRev       string          `json:"previous_rev,omitempty"`
	StableUpdater     bool            `json:"stable_updater"`
	Services          []StatusService `json:"services"`
	Processes         []LiveProcess   `json:"processes"`
	OpenCodeHosts     int             `json:"opencode_hosts"`
	StaleMPMProcesses int             `json:"stale_mpm_processes"`
	UnknownEvidence   int             `json:"unknown_evidence_count"`
	ReadinessVerdict  string          `json:"readiness_verdict"`
	ReadinessDetail   string          `json:"readiness_detail,omitempty"`
	ReadinessCheck    string          `json:"readiness_check"`
}

// BuildStatusReport assembles the report. Unknown evidence is
// summarized by count, never emitted as a list: a report that repeats
// every kernel thread is the flood this field exists to avoid.
func BuildStatusReport(st Status, dataRoot string) StatusReport {
	verdict, detail, _ := ReadinessVerdict(st)
	out := StatusReport{
		ActiveRev:         st.ActiveRev,
		ActiveCommit:      st.ActiveCommit,
		ActiveVersion:     st.ActiveVersion,
		PreviousRev:       st.PreviousRev,
		StableUpdater:     st.StableUpdater,
		OpenCodeHosts:     len(st.Stale.OpenCodeSessions),
		StaleMPMProcesses: len(st.Stale.Stale),
		UnknownEvidence:   st.Stale.UnknownCount,
		ReadinessVerdict:  verdict,
		ReadinessDetail:   detail,
		ReadinessCheck:    filepath.Join(dataRoot, "current", "agent_installation", "mpm-opencode", "scripts", "check_host_readiness.py"),
	}
	for _, p := range st.Stale.Processes {
		if !p.Unknown {
			out.Processes = append(out.Processes, p)
		}
	}
	for _, s := range st.Services {
		out.Services = append(out.Services, StatusService{Name: s.Name, Active: s.Active})
	}
	return out
}
