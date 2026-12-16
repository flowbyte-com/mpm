// handlers_orientation.go — the mpm_orientation MCP/`mpm call` surface.
//
// ONE ACTION, READ-ONLY:
//
//	This tool exposes exactly one action, `resolve`. There is no
// configure, no revoke, no list and no other write action, and no
// payload field — including a `confirm` field — can create or change an
// orientation. The operator verbs live on the `mpm orientation` CLI and
// are absent from the agent-facing registry on purpose.
//
// ONE IMPLEMENTATION:
//
//	The CLI (`mpm orientation resolve`) and this handler are two doors
//	into the SAME service (github.com/flowbyte-com/mpm-core/orientation),
//	and both reach the SAME canonical resolver
//	(internal.ResolveAgentOrientation). There is no second implementation
//	of the selection rules.
//
// IDENTITY:
//
//	Orientation is resolved ONLY from an explicit agent label plus the
//	operator-configured rows. Matching is exact-first; when no exact
//	registered label exists, a unique case-insensitive match returns the
//	canonical registered identity (ambiguous case collisions refuse
//	ambiguous_agent). This handler does NOT read the per-call attribution
//	label: an agent's identity must never be derived from another agent's
//	most recent call, and the default `mpm_cli` attribution is not an
//	orientation context. The launch environment (MPM_AGENT_ID and
//	friends) is a PROCESS-level fallback — it describes the process, not
//	the connected client.

package tools

import (
	"fmt"

	mpminternal "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/orientation"
	"github.com/flowbyte-com/mpm-core/projectbinding"
)

// orientationParamNames is the exact set of parameters the resolve
// action accepts. Anything else is refused.
var orientationParamNames = map[string]bool{
	"agent_id":    true,
	"project_id":  true,
	"address":     true,
	"session_id":  true,
	"project_dir": true,
}

// handleMpmOrientation dispatches the single read-only orientation
// action.
func handleMpmOrientation(dm mpminternal.CoreDB, _ mpminternal.ActiveContext, payload map[string]interface{}) (interface{}, error) {
	params, err := extractParamsOrFail("mpm_orientation", payload)
	if err != nil {
		return nil, err
	}
	action, _ := payload["action"].(string)

	switch action {
	case "resolve":
		p, projectDir, projectDirSet, refusal := orientationResolveParams(params)
		if refusal != nil {
			return refusal, nil
		}
		res, err := projectbinding.ResolveOrientation(dm, p, projectDir, projectDirSet)
		if err != nil {
			return nil, err
		}
		return res, nil

	default:
		// The action list is the LAST clause: the registry/dispatcher
		// parity guard parses the text after "Valid actions include "
		// as the dispatcher's public action set, so a trailing
		// explanation with a comma in it would be read as an action.
		return nil, fmt.Errorf(
			"unknown action %q for mpm_orientation: orientation is configured "+
				"by the operator through `mpm orientation configure` and the "+
				"agent-facing surface exposes no write action. "+
				"Valid actions include resolve", action)
	}
}

// orientationResolveParams validates and assembles the resolver input.
//
// Strict validation: an unknown parameter is refused, and a parameter
// with the wrong scalar type is refused in the same typed vocabulary as
// an unusable value. An EXPLICITLY EMPTY string is NOT an absent
// parameter: it reaches the resolver as an unusable value, because
// "the caller computed an empty label" and "the caller supplied no
// label" are different bugs.
func orientationResolveParams(params map[string]interface{}) (mpminternal.OrientationResolveParams, string, bool, *mpminternal.OrientationResolution) {
	for k := range params {
		if !orientationParamNames[k] {
			return mpminternal.OrientationResolveParams{}, "", false, mpminternal.NewOrientationRefusal(
				mpminternal.OrientationInvalidAgentContext,
				fmt.Sprintf("unknown parameter %q for mpm_orientation resolve; accepted parameters are agent_id, project_id, address, session_id, project_dir", k))
		}
	}

	var p mpminternal.OrientationResolveParams

	agent, agentSet, err := orientationStringParam(params, "agent_id")
	if err != nil {
		return mpminternal.OrientationResolveParams{}, "", false, mpminternal.NewOrientationRefusal(
			mpminternal.OrientationInvalidAgentContext, err.Error())
	}
	p.AgentID, p.AgentIDSet = agent, agentSet

	project, projectSet, err := orientationStringParam(params, "project_id")
	if err != nil {
		return mpminternal.OrientationResolveParams{}, "", false, mpminternal.NewOrientationRefusal(
			mpminternal.OrientationInvalidProjectContext, err.Error())
	}
	p.ProjectID, p.ProjectIDSet = project, projectSet

	address, addressSet, err := orientationStringParam(params, "address")
	if err != nil {
		return mpminternal.OrientationResolveParams{}, "", false, mpminternal.NewOrientationRefusal(
			mpminternal.OrientationInvalidAddressContext, err.Error())
	}
	p.Address, p.AddressSet = address, addressSet

	session, sessionSet, err := orientationStringParam(params, "session_id")
	if err != nil {
		return mpminternal.OrientationResolveParams{}, "", false, mpminternal.NewOrientationRefusal(
			mpminternal.OrientationInvalidSessionContext, err.Error())
	}
	p.SessionID, p.SessionIDSet = session, sessionSet

	projectDir, projectDirSet, err := orientationStringParam(params, "project_dir")
	if err != nil {
		return mpminternal.OrientationResolveParams{}, "", false, mpminternal.NewOrientationRefusal(
			mpminternal.OrientationInvalidProjectDir, err.Error())
	}

	// The launch environment fills only the inputs the caller left
	// unset. It is a PROCESS-level fallback: it describes this process,
	// not the connected client.
	return orientation.MergeEnvParams(p), projectDir, projectDirSet, nil
}

// orientationStringParam reads one optional string parameter,
// distinguishing an absent parameter from an explicitly empty one.
func orientationStringParam(params map[string]interface{}, key string) (string, bool, error) {
	raw, present := params[key]
	if !present || raw == nil {
		return "", false, nil
	}
	s, ok := raw.(string)
	if !ok {
		return "", true, fmt.Errorf("%s must be a string, got %T", key, raw)
	}
	return s, true, nil
}
