// cmd/mpm/orientation_cmds.go — the `mpm orientation` namespace.
//
// ONE IMPLEMENTATION, TWO DOORS: every verb here calls the shared
// orientation service; the `mpm_orientation` MCP tool calls the same
// service, and both reach the SAME canonical resolver
// (internal.ResolveAgentOrientation). There is no second implementation
// of the selection rules.
//
// AUTHORITY:
//
//	configure, list and revoke are OPERATOR verbs. They are not exposed
//	through the agent-facing tool registry, and the MCP tool exposes only
//	the read-only resolve action. The operator authority is a service
//	boundary, NOT authentication: MPM runs in a single-operator trust
//	domain, so an agent running as the operator's own uid can reach these
//	verbs through the operator's binaries.
//
// ARGUMENT PRECEDENCE:
//
//	An explicit flag wins over the launch environment, and the launch
//	environment wins over "absent":
//
//	    --agent / MPM_AGENT_ID
//	    --project / MPM_AGENT_PROJECT
//	    --address / MPM_AGENT_ADDRESS
//
//	An EXPLICITLY EMPTY value is not the same as an absent one: an empty
//	agent label is invalid_agent_context, an absent one is
//	missing_agent_context. The environment is read with LookupEnv so a
//	variable set to "" is distinguishable from one that was never set.
//
// NOTHING ELSE SELECTS AN AGENT:
//
//	Not the prompt, not the model, not the provider, not the credentials,
//	not the working directory, not the git remote, not the default
//	`mpm_cli` attribution, and not OpenCode's lifecycle MPM_PROJECT_ID.
//	Those are different identity domains.

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	mpminternal "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/assignment"
	"github.com/flowbyte-com/mpm-core/orientation"
	"github.com/flowbyte-com/mpm-core/projectbinding"
	"github.com/flowbyte-com/mpm-core/usererror"
)

// handleOrientation dispatches `mpm orientation <verb>`.
func handleOrientation(args []string) int {
	if len(args) == 0 {
		printOrientationHelp()
		return 0
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "configure":
		return runOrientationVerb(rest, orientationConfigureVerb)
	case "list":
		return runOrientationVerb(rest, orientationListVerb)
	case "revoke":
		return runOrientationVerb(rest, orientationRevokeVerb)
	case "resolve":
		return runOrientationVerb(rest, orientationResolveVerb)
	case "help", "-h", "--help":
		printOrientationHelp()
		return 0
	default:
		usererror.Error("mpm orientation: unknown verb %q (available: configure, list, revoke, resolve)", sub)
		return 1
	}
}

// orientationFlags is the parsed flag set of one orientation verb.
type orientationFlags struct {
	json bool

	agentID    string
	agentSet   bool
	projectID  string
	projectSet bool
	address    string
	addressSet bool
	sessionID  string
	sessionSet bool

	projectDir    string
	projectDirSet bool

	current    bool
	currentSet bool

	limit    int
	limitSet bool
}

// orientationVerbFn runs one verb against the shared service.
type orientationVerbFn func(svc *orientation.Service, f *orientationFlags) (interface{}, error)

func runOrientationVerb(args []string, fn orientationVerbFn) int {
	for _, a := range args {
		if a == "-h" || a == "--help" || a == "help" {
			printOrientationHelp()
			return 0
		}
	}
	f, err := parseOrientationFlags(args)
	if err != nil {
		usererror.Error("mpm orientation: %v", err)
		return 1
	}
	dm := getDBConcrete()
	if dm == nil {
		usererror.Error("database unavailable")
		return 1
	}
	out, err := fn(orientation.NewService(dm), f)
	if err != nil {
		code := orientation.CodeOf(err)
		status := string(mpminternal.OrientationResolutionFailed)
		if code != "" {
			status = string(code)
		}
		if f.json {
			_ = writeOrientationJSON(map[string]interface{}{
				"success": false,
				"status":  status,
				"error":   err.Error(),
				"reason":  string(code),
			})
		} else {
			usererror.Error("mpm orientation: %v", err)
		}
		return 1
	}
	if f.json {
		if err := writeOrientationJSON(out); err != nil {
			usererror.Error("json encode failed: %v", err)
			return 1
		}
		// A typed refusal is not a successful resolution: the exit code
		// says so, and the JSON payload carries the typed status. This
		// mirrors the pigeonhole CLI, where an error exits non-zero in
		// both the human and the JSON form.
		if res, ok := out.(*mpminternal.OrientationResolution); ok && !res.Success {
			return 1
		}
		return 0
	}
	return renderOrientation(out)
}

func writeOrientationJSON(v interface{}) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func parseOrientationFlags(args []string) (*orientationFlags, error) {
	f := &orientationFlags{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		name, inline, hasInline := strings.Cut(arg, "=")
		take := func() (string, error) {
			if hasInline {
				return inline, nil
			}
			if i+1 >= len(args) {
				return "", fmt.Errorf("%s requires a value", name)
			}
			i++
			return args[i], nil
		}
		switch name {
		case "--json":
			f.json = true
		case "--current":
			f.current, f.currentSet = true, true
		case "--agent":
			v, err := take()
			if err != nil {
				return nil, err
			}
			f.agentID, f.agentSet = v, true
		case "--project":
			v, err := take()
			if err != nil {
				return nil, err
			}
			f.projectID, f.projectSet = v, true
		case "--address":
			v, err := take()
			if err != nil {
				return nil, err
			}
			f.address, f.addressSet = v, true
		case "--session-id":
			v, err := take()
			if err != nil {
				return nil, err
			}
			f.sessionID, f.sessionSet = v, true
		case "--project-dir":
			v, err := take()
			if err != nil {
				return nil, err
			}
			f.projectDir, f.projectDirSet = v, true
		case "--limit":
			v, err := take()
			if err != nil {
				return nil, err
			}
			var n int
			if _, err := fmt.Sscanf(v, "%d", &n); err != nil {
				return nil, fmt.Errorf("--limit must be an integer, got %q", v)
			}
			f.limit, f.limitSet = n, true
		default:
			return nil, fmt.Errorf("unknown flag: %s", arg)
		}
	}
	return f, nil
}

// orientationOperatorName is the attribution recorded on the rows an
// operator verb writes. It is a label, not a credential.
func orientationOperatorName(f *orientationFlags) string {
	if name := os.Getenv("USER"); name != "" {
		return name
	}
	return "operator"
}

// ── operator verbs ─────────────────────────────────────────────────────────

func orientationConfigureVerb(svc *orientation.Service, f *orientationFlags) (interface{}, error) {
	res, err := svc.Configure(
		assignment.NewLocalOperatorAuthority(orientationOperatorName(f)),
		orientation.ConfigureParams{
			AgentID:    f.agentID,
			ProjectID:  f.projectID,
			Address:    f.address,
			CurrentSet: f.currentSet,
			Current:    f.current,
		},
	)
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"success":            true,
		"agent_id":           res.AgentID,
		"project_id":         res.ProjectID,
		"address":            res.Address,
		"is_current":         res.IsCurrent,
		"created":            res.Created,
		"reactivated":        res.Reactivated,
		"current_changed":    res.CurrentChanged,
		"current_project_id": res.CurrentProjectID,
	}, nil
}

func orientationListVerb(svc *orientation.Service, f *orientationFlags) (interface{}, error) {
	limit := 0
	if f.limitSet {
		limit = f.limit
	}
	entries, err := svc.List(
		assignment.NewLocalOperatorAuthority(orientationOperatorName(f)),
		orientation.ListParams{AgentID: f.agentID, Limit: limit},
	)
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"success": true,
		"count":   len(entries),
		"entries": entries,
	}, nil
}

func orientationRevokeVerb(svc *orientation.Service, f *orientationFlags) (interface{}, error) {
	res, err := svc.Revoke(
		assignment.NewLocalOperatorAuthority(orientationOperatorName(f)),
		orientation.RevokeParams{AgentID: f.agentID, ProjectID: f.projectID},
	)
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"success":         true,
		"agent_id":        res.AgentID,
		"project_id":      res.ProjectID,
		"address":         res.Address,
		"revoked_at":      res.RevokedAt,
		"already_revoked": res.AlreadyRevoked,
	}, nil
}

// ── the read-only verb ─────────────────────────────────────────────────────

// orientationResolveVerb resolves one logical agent's orientation.
//
// The resolution is READ-ONLY. It never writes a row, never marks a
// message read, never acknowledges and never allocates or rotates a
// session.
func orientationResolveVerb(svc *orientation.Service, f *orientationFlags) (interface{}, error) {
	params := orientationResolveParams(f)
	res, err := projectbinding.ResolveOrientation(svc.DB(), params, f.projectDir, f.projectDirSet)
	if err != nil {
		return nil, err
	}
	return res, nil
}

// orientationResolveParams builds the resolver input from the flags and
// the launch environment.
//
// Precedence: an explicit flag wins over the environment; the environment
// wins over "absent". An explicitly EMPTY value is preserved as such:
// it is an invalid input, not an absent one.
func orientationResolveParams(f *orientationFlags) mpminternal.OrientationResolveParams {
	params := mpminternal.OrientationResolveParams{}

	if f.agentSet {
		params.AgentID, params.AgentIDSet = f.agentID, true
	}
	if f.projectSet {
		params.ProjectID, params.ProjectIDSet = f.projectID, true
	}
	if f.addressSet {
		params.Address, params.AddressSet = f.address, true
	}
	if f.sessionSet {
		params.SessionID, params.SessionIDSet = f.sessionID, true
	}

	// The launch environment fills only the inputs the caller left
	// unset. The merge lives in the shared service so the CLI and the
	// MCP surface cannot drift.
	return orientation.MergeEnvParams(params)
}

// renderOrientation prints the human form.
//
// An orientation is not an inbox. There is NO "GTFO" sentinel here: that
// convention belongs to `mpm pigeonhole check` only, and reusing it would
// make a refusal look like an empty mailbox.
func renderOrientation(out interface{}) int {
	switch v := out.(type) {
	case *mpminternal.OrientationResolution:
		if !v.Success {
			fmt.Printf("orientation refused: %s\n", v.Status)
			if v.Reason != "" {
				fmt.Printf("  %s\n", v.Reason)
			}
			if len(v.Candidates) > 0 {
				fmt.Println("  candidates:")
				for _, c := range v.Candidates {
					fmt.Printf("    %s  address %s  current=%t  live=%t\n",
						c.ProjectID, c.Address, c.IsCurrent, c.ProjectLive)
				}
				if v.CandidatesTruncated {
					fmt.Println("    (candidate list truncated)")
				}
			}
			return 1
		}
		fmt.Printf("orientation: %s\n", v.AgentID)
		fmt.Printf("  project:     %s  (source: %s)\n", v.ProjectID, v.ProjectSource)
		fmt.Printf("  address:     %s\n", v.Address)
		fmt.Printf("  outstanding: %d\n", v.Unacknowledged)
		if v.Retrieve.Tool != "" {
			fmt.Printf("  retrieve:    %s %s --project %s --address %s\n",
				v.Retrieve.Tool, v.Retrieve.Action,
				v.Retrieve.Params["project_id"], v.Retrieve.Params["address"])
		}
		return 0
	case map[string]interface{}:
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)
		return 0
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(out)
	return 0
}

func printOrientationHelp() int {
	fmt.Println(`mpm orientation — persistent, framework-neutral agent orientation

Orientation records where a LOGICAL AGENT is pointed: which project it
belongs to and which project-scoped pigeonhole address it uses there. It
is correspondence orientation, NOT authority: it grants no assignment, no
lease, no claim, no attempt, no merge and no execution.

  configure  create, re-activate or confirm one orientation (OPERATOR)
               --agent <label> --project <cpj-id> --address <addr>
               [--current] [--json]
  list       list the configured orientations (OPERATOR)
               [--agent <label>] [--limit N] [--json]
  revoke     softly withdraw one orientation (OPERATOR)
               --agent <label> --project <cpj-id> [--json]
  resolve    resolve this agent's orientation (read-only)
               [--agent <label>] [--project <cpj-id>] [--address <addr>]
               [--session-id <id>] [--project-dir <dir>] [--json]

Workspace-aware resolve: --project-dir looks up an operator registration
made with ` + "`mpm assignment bind-project`" + `. The registered cpj id is then
supplied as the explicit project to this resolver. A git remote, a
.mpm-project-id file, a path basename and an unregistered cwd never
select a project; an unbound, ambiguous or conflicting binding is a typed
refusal, never a fallback to the current orientation. Without
--project-dir the legacy explicit / current behaviour is unchanged.

Argument precedence: an explicit flag wins over the launch environment,
and the environment wins over absent. The environment variables are
MPM_AGENT_ID, MPM_AGENT_PROJECT and MPM_AGENT_ADDRESS. An explicitly
empty value is an INVALID input, not an absent one: an empty agent label
is invalid_agent_context, a missing one is missing_agent_context.

Agent label matching: an exact registered label wins; if none exists, a
unique case-insensitive match returns the canonical registered agent_id, so
normal capitalisation such as "Charlie" for registered "charlie" works.
Several case-distinct matches refuse ambiguous_agent rather than merging or
guessing; unknown labels refuse unknown_agent; unbound workspaces refuse
unbound_workspace. Labels are never trimmed or silently rewritten.

Orientation is NEVER inferred from the prompt, the model, the provider,
the credentials, recent correspondence, recent assignments, the working
directory, the git remote, the default mpm_cli attribution, or OpenCode's
lifecycle MPM_PROJECT_ID.

Address continuity: a project/address pair stays bound to its ORIGINAL
logical agent even after the orientation is revoked, so historical
correspondence cannot be silently redirected. Re-activating a revoked
relationship restores its original address. Explicit mailbox transfer,
aliasing and address renaming are not supported.

The MCP surface exposes ONLY the read-only resolve action (mpm_orientation
resolve). There is no MCP configure, revoke or other write action.

The empty human inbox prints exactly: GTFO — that sentinel belongs to
"mpm pigeonhole check" only. Orientation never prints it: a refusal is a
typed status, not an empty mailbox.`)
	return 0
}
