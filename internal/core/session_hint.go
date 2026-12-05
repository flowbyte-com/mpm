// session_hint.go — single source of truth for the "session_id is
// required" error message. The previous shape was a bare
// `fmt.Errorf("session_id is required")` scattered across every tool
// surface — the agent had to guess where to find one.
//
// The hint names the two EXECUTABLE recovery paths an agent has:
//
//  1. `mpm session allocate` ensures an MPM session id exists (allocating
//     in a fresh workspace) and prints it. `mpm session rotate` is the
//     explicit new-boundary variant.
//  2. Once a session exists, `mpm_context read_wake_context` returns it as
//     `session_current_id`; pass that value as the action's session_id.
//
// `MPM_SESSION_ID` is per-process correlation metadata, not the canonical
// MPM session identity (CurrentMPMSessionID reads active.json), so it is
// deliberately not advertised here as a recovery path.

package internal

import "fmt"

// ErrSessionIDRequired returns the canonical "session_id is required"
// error with a recovery hint. Used by every tool that requires
// session_id so the agent has a single, nameable place to look.
func ErrSessionIDRequired() error {
	return fmt.Errorf("session_id is required; run `mpm session allocate` to obtain an MPM session id, or pass the session_current_id returned by mpm_context read_wake_context when a session exists")
}
