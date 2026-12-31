// activation_occupancy_probe.go — RCN-003B3 real runtime evidence probe.
//
// The probe answers one question for occupancy reconciliation: what does the
// owning runtime authoritatively report about the EXACT native session id?
// It never infers absence from a session-list page, elapsed time, a process
// name, a working directory, or missing metadata. It uses the runtime's
// exact session.get report and its persisted busy/idle transition state:
//
//   - exact session.get SessionNotFoundError for this id -> absent (release)
//   - session exists, open busy epoch (busy > idle or no idle) -> active
//     blocker (a started run is not verified ended; a crash/shutdown mid-run
//     also remains blocked, fail-closed)
//   - session exists, closed idle transition and terminal outcome
//     succeeded/failed/interrupted -> ended (release)
//   - anything else (error, malformed/partial response, mismatched id,
//     missing/unknown outcome metadata, unreachable runtime) -> unknown
//     (hard barrier)
//
// A persisted historical terminal outcome alone is NOT ended evidence: the
// runtime can resume/reuse a session and an active session still reports
// its previous terminal outcome until the next terminal transition.
package internal

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/flowbyte-com/mpm-core/config"
	oc "github.com/flowbyte-com/mpm-core/opencode"
)

// OccupancySessionInspector is the narrow read-only runtime observation the
// probe depends on. *opencode.Inspector satisfies it. No launch, review,
// agent check, list enumeration or assignment operation belongs here.
type OccupancySessionInspector interface {
	GetSession(ctx context.Context, sessionID string) (*oc.SessionState, error)
}

// OpenCodeOccupancySessionProbe adapts the runtime's exact session report to
// occupancy evidence. It preserves the exact project, owner and native
// session identity supplied by the reconciler from the durable occupancy
// row; it never accepts caller-supplied identity.
func OpenCodeOccupancySessionProbe(inspector OccupancySessionInspector) OccupancySessionProbe {
	return func(projectID, owner, nativeSessionID string) (OccupancySessionState, error) {
		if inspector == nil {
			return OccupancySessionUnknown, errors.New("occupancy probe: no runtime inspector is configured")
		}
		if strings.TrimSpace(projectID) == "" || strings.TrimSpace(owner) == "" || strings.TrimSpace(nativeSessionID) == "" {
			return OccupancySessionUnknown, errors.New("occupancy probe: exact project, owner and native session identity are required")
		}
		state, err := inspector.GetSession(context.Background(), nativeSessionID)
		if err != nil {
			if errors.Is(err, oc.ErrSessionNotFound) {
				return OccupancySessionAbsent, nil
			}
			return OccupancySessionUnknown, err
		}
		if state == nil {
			return OccupancySessionUnknown, errors.New("occupancy probe: runtime returned no session state")
		}
		if state.ID != nativeSessionID {
			return OccupancySessionUnknown, fmt.Errorf("occupancy probe: runtime returned state for %q, not %q", state.ID, nativeSessionID)
		}
		if state.Time == nil || state.Time.Created <= 0 || state.Time.Updated <= 0 {
			return OccupancySessionUnknown, errors.New("occupancy probe: session time metadata is missing or incomplete")
		}
		// time.busy is set when a run starts; time.idle when the run reaches
		// a terminal transition. An open busy epoch (busy > idle, or no idle
		// yet) is NOT ended evidence: it may be running right now, resumed,
		// or interrupted without a terminal update. Both block release.
		busyOpen := state.Time.Busy != nil && (state.Time.Idle == nil || *state.Time.Busy > *state.Time.Idle)
		if busyOpen {
			return OccupancySessionActive, nil
		}
		idleClosed := state.Time.Idle != nil && (state.Time.Busy == nil || *state.Time.Idle >= *state.Time.Busy)
		if !idleClosed {
			return OccupancySessionUnknown, errors.New("occupancy probe: session has no closed idle transition; liveness cannot be established")
		}
		switch state.Outcome {
		case "succeeded", "failed", "interrupted":
			return OccupancySessionEnded, nil
		case "":
			return OccupancySessionUnknown, errors.New("occupancy probe: session has no terminal outcome; ended cannot be established")
		default:
			return OccupancySessionUnknown, fmt.Errorf("occupancy probe: unrecognised runtime outcome %q", state.Outcome)
		}
	}
}

// DefaultOccupancySessionProbe builds the production probe from the trusted
// read-only OpenCode CLI candidate (explicit operator MPM_OPENCODE_BIN path or
// the canonical per-user CLI install location) and the MPM data directory. It
// never resolves a bare PATH `opencode`, which may be the desktop GUI
// launcher. Construction failure is not fatal here: reconciliation still
// fails closed with occupancy_unknown and no release.
func DefaultOccupancySessionProbe() OccupancySessionProbe {
	resolution, err := oc.ResolveCLI()
	if err != nil {
		return func(string, string, string) (OccupancySessionState, error) {
			return OccupancySessionUnknown, err
		}
	}
	inspector, err := oc.NewInspector(resolution.Path, config.GetMPMDir(), 0)
	if err != nil {
		return func(string, string, string) (OccupancySessionState, error) {
			return OccupancySessionUnknown, err
		}
	}
	return OpenCodeOccupancySessionProbe(inspector)
}
