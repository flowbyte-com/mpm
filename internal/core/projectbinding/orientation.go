package projectbinding

import (
	"database/sql"
	"fmt"

	internal "github.com/flowbyte-com/mpm-core"
)

// inlineDB lets the canonical resolver run inside an already-open
// snapshot. It is READ-ONLY: WithTx executes the callback on the same
// node instead of starting a nested transaction, so the binding lookup
// and the orientation resolution see one consistent view. The resolver
// never calls SQLDB(), so that method is unused.
type inlineDB struct {
	node internal.DBNode
}

func (d inlineDB) SQLDB() *sql.DB { return nil }

func (d inlineDB) WithTx(fn func(internal.DBNode) error) error {
	return fn(d.node)
}

// ResolveOrientation is the workspace-aware front door.
//
// With no project_dir it delegates unchanged to the canonical resolver,
// preserving explicit project selection and the legacy current-orientation
// behaviour (including missing_agent_context).
//
// With a project_dir it looks up an OPERATOR-REGISTERED binding key for
// that directory, then supplies the exact cpj- project id to the
// existing resolver. An unbound, ambiguous or conflicting binding is a
// typed refusal: there is no fallback to an unrelated current
// orientation and no implicit project creation.
func ResolveOrientation(db internal.OrientationDB, p internal.OrientationResolveParams, projectDir string, projectDirSet bool) (*internal.OrientationResolution, error) {
	if !projectDirSet {
		return internal.ResolveAgentOrientation(db, p)
	}
	id, err := BindingIdentity(projectDir)
	if err != nil {
		return internal.NewOrientationRefusal(internal.OrientationInvalidProjectDir, err.Error()), nil
	}

	var out *internal.OrientationResolution
	err = db.WithTx(func(node internal.DBNode) error {
		ids, err := bindingProjectsTx(node, CandidateKeys(id))
		if err != nil {
			return err
		}
		switch len(ids) {
		case 0:
			out = internal.NewOrientationRefusal(internal.OrientationUnboundWorkspace,
				"no operator-registered binding matches this project directory; register it with `mpm assignment bind-project`")
			return nil
		case 1:
			// One registered project: proceed.
		default:
			candidates := make([]internal.OrientationCandidate, 0, len(ids))
			for _, projectID := range ids {
				// Populate liveness from this same snapshot. A missing or
				// withdrawn project is not live; the snapshot cannot tell us
				// otherwise, so never default to a stale true.
				live, err := projectLiveTx(node, projectID)
				if err != nil {
					return err
				}
				candidates = append(candidates, internal.OrientationCandidate{
					ProjectID:   projectID,
					ProjectLive: live,
				})
			}
			refusal := internal.NewOrientationRefusal(internal.OrientationAmbiguousBinding,
				fmt.Sprintf("the directory matches bindings to %s; select a project explicitly", formatCandidates(ids)))
			refusal.Candidates = candidates
			out = refusal
			return nil
		}

		bound := ids[0]
		if p.ProjectIDSet {
			if p.ProjectID != bound {
				out = internal.NewOrientationRefusal(internal.OrientationConflictingBinding,
					fmt.Sprintf("the explicit project %q conflicts with the registered binding to %q", p.ProjectID, bound))
				return nil
			}
		} else {
			p.ProjectID = bound
			p.ProjectIDSet = true
		}

		res, err := internal.ResolveAgentOrientation(inlineDB{node}, p)
		if err != nil {
			return err
		}
		out = res
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("projectbinding: resolve orientation: %w", err)
	}
	return out, nil
}
