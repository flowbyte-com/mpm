// activation_occupancy_probe.go — RCN-003B3 real runtime evidence probe.
//
// The probe answers one question for occupancy reconciliation: what does the
// owning runtime authoritatively report about the EXACT native session id?
// It never infers absence from elapsed time, a process name, a working
// directory, or missing metadata. A complete, explicit runtime response is
// required for any stale release:
//
//   - session listed with no terminal outcome  -> active  (blocker)
//   - session listed with a terminal outcome   -> ended   (release eligible)
//   - runtime explicitly reports no such session -> absent (release eligible)
//   - anything else (error, malformed/partial response, ambiguous entry,
//     unrecognised outcome, unreachable runtime) -> unknown (hard barrier)
package internal

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/flowbyte-com/mpm-core/config"
	oc "github.com/flowbyte-com/mpm-core/opencode"
)

// OccupancySessionInspector is the narrow read-only runtime observation the
// probe depends on. *opencode.Runtime and *opencode.Inspector both satisfy
// it. No launch, review, agent check or assignment operation belongs here.
type OccupancySessionInspector interface {
	Inspect(ctx context.Context, sessionID string) (*oc.SessionState, error)
}

// OpenCodeOccupancySessionProbe adapts the runtime's own session report to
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
		state, err := inspector.Inspect(context.Background(), nativeSessionID)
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
		switch state.Outcome {
		case "":
			// The runtime knows the session and has not reported an ending.
			// It may still be working; this is never absence evidence.
			return OccupancySessionActive, nil
		case "succeeded", "failed":
			return OccupancySessionEnded, nil
		default:
			return OccupancySessionUnknown, fmt.Errorf("occupancy probe: unrecognised runtime outcome %q", state.Outcome)
		}
	}
}

// DefaultOccupancySessionProbe builds the production probe from the same
// operator-selected runtime binary the dispatcher uses and the MPM data
// directory. Construction failure is not fatal here: reconciliation still
// fails closed with occupancy_unknown and no release.
func DefaultOccupancySessionProbe() OccupancySessionProbe {
	bin := os.Getenv(oc.EnvOpenCodeBin)
	if bin == "" {
		bin = "opencode"
	}
	inspector, err := oc.NewInspector(bin, config.GetMPMDir(), 0)
	if err != nil {
		return func(string, string, string) (OccupancySessionState, error) {
			return OccupancySessionUnknown, err
		}
	}
	return OpenCodeOccupancySessionProbe(inspector)
}
