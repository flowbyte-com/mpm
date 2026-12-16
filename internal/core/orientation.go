// orientation.go — Pigeonholes 003: the canonical, read-only agent
// orientation resolver.
//
// WHAT ORIENTATION IS:
//
//	A logical agent's identity is independent of its MPM session, its
//	native framework session, its model, its provider, its credentials
//	and its current execution attempt. Orientation records where such an
//	agent is pointed: which project it belongs to and which
//	project-scoped pigeonhole address it uses there. It is correspondence
//	orientation, NOT authority: resolving an orientation grants no
//	assignment, no lease, no claim, no attempt, no merge and no execution.
//
// ONE RESOLVER:
//
//	This file is the ONLY implementation of the resolution contract. The
//	`mpm orientation resolve` CLI verb, the read-only `mpm_orientation`
//	MCP action and the wake-context projection all call
//	ResolveAgentOrientation. There is no framework adapter that re-derives
//	logical identity, and no second copy of the precedence rules.
//
// NEVER INFERRED:
//
//	Orientation is resolved ONLY from an explicit agent label plus the
//	operator-configured rows in `agent_orientations`. It is never
//	inferred from natural-language instructions, provider or model,
//	credentials, recent correspondence, recent assignments, the working
//	directory, the git remote, the default `mpm_cli` attribution, or
//	OpenCode's lifecycle `MPM_PROJECT_ID`. Those are different identity
//	domains and none of them may silently select a project.
//
// WHY THIS FILE LIVES IN THE ROOT PACKAGE:
//
//	The wake-context assembler (same package) must be able to call the
//	resolver without an import cycle, and the operator-only store — which
//	reuses assignment.OperatorAuthority — lives in the sibling
//	`internal/core/orientation` package and delegates here.
package internal

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
)

// OrientationStatus is the stable, machine-readable outcome vocabulary.
// A caller branches on the status rather than parsing prose.
type OrientationStatus string

const (
	// OrientationOK is the only successful status.
	OrientationOK OrientationStatus = "ok"

	// OrientationMissingAgentContext: no agent label was supplied at
	// all (no CLI/MCP argument and no MPM_AGENT_ID in the environment).
	OrientationMissingAgentContext OrientationStatus = "missing_agent_context"

	// OrientationInvalidAgentContext: an agent label WAS supplied but is
	// empty, whitespace-only or longer than the storage bound. An
	// explicitly empty label is NOT the same as an absent one.
	OrientationInvalidAgentContext OrientationStatus = "invalid_agent_context"

	// OrientationUnknownAgent: the agent label is well-formed but has no
	// orientation history at all.
	OrientationUnknownAgent OrientationStatus = "unknown_agent"

	// OrientationAmbiguousAgent: the supplied label matched no exact
	// registered agent label, and more than one registered label differs
	// only by case. The resolver refuses rather than guessing between
	// case-distinct identities.
	OrientationAmbiguousAgent OrientationStatus = "ambiguous_agent"

	// OrientationMissingProjectContext: the agent IS known, but no
	// project can be selected — every orientation has been revoked, or
	// several non-revoked orientations exist and none of them points at a
	// live project. This is deliberately distinct from unknown_agent:
	// the agent exists, its project context does not.
	OrientationMissingProjectContext OrientationStatus = "missing_project_context"

	// OrientationAmbiguousProject: several live projects are selectable
	// and no current selection disambiguates them. The resolver refuses
	// and returns bounded candidates; it never guesses.
	OrientationAmbiguousProject OrientationStatus = "ambiguous_project"

	// OrientationUnknownProject: the explicitly supplied project id is
	// well-formed but no such project exists.
	OrientationUnknownProject OrientationStatus = "unknown_project"

	// OrientationWithdrawnProject: the selected project has been
	// withdrawn. The resolver NEVER falls back to another project.
	OrientationWithdrawnProject OrientationStatus = "withdrawn_project"

	// OrientationConflictingConfiguration: the explicit inputs contradict
	// the operator's configuration — the agent has no live orientation for
	// the explicitly selected project, or the address assertion differs
	// from the configured address.
	OrientationConflictingConfiguration OrientationStatus = "conflicting_configuration"

	// OrientationStaleSessionBinding: an explicitly supplied session id
	// does not match the current MPM session. The session id is an
	// ASSERTION, never an identity selector.
	OrientationStaleSessionBinding OrientationStatus = "stale_session_binding"

	// OrientationInvalidProjectContext: a project id WAS supplied but is
	// not an exact `cpj-` id.
	OrientationInvalidProjectContext OrientationStatus = "invalid_project_context"

	// OrientationInvalidAddressContext: an address assertion WAS
	// supplied but is empty, whitespace-only or longer than the storage
	// bound. Distinct from conflicting_configuration, which means the
	// assertion was well-formed but contradicted the configuration.
	OrientationInvalidAddressContext OrientationStatus = "invalid_address_context"

	// OrientationInvalidSessionContext: a session id WAS supplied but is
	// empty, whitespace-only or implausibly long.
	OrientationInvalidSessionContext OrientationStatus = "invalid_session_context"

	// OrientationResolutionFailed: the resolver could not complete for an
	// operational reason (a database read failed). It is NOT a refusal
	// and NOT an empty mailbox.
	OrientationResolutionFailed OrientationStatus = "resolution_failed"

	// OrientationBudgetOmitted: the wake-context payload shed the
	// orientation field to stay inside the 32 KB budget. The field is
	// recoverable through the resolver.
	OrientationBudgetOmitted OrientationStatus = "budget_omitted"

	// OrientationInvalidProjectDir: a workspace-aware resolve was asked
	// for a project directory that is empty, missing or not a directory.
	// It is distinct from an unbound workspace, which is a valid
	// directory with no registration.
	OrientationInvalidProjectDir OrientationStatus = "invalid_project_dir"

	// OrientationUnboundWorkspace: the project directory has no operator
	// registration. The workspace-aware path NEVER falls back to the
	// agent's current orientation.
	OrientationUnboundWorkspace OrientationStatus = "unbound_workspace"

	// OrientationAmbiguousBinding: matching registrations point at
	// several projects. The caller must select one explicitly.
	OrientationAmbiguousBinding OrientationStatus = "ambiguous_binding"

	// OrientationConflictingBinding: an explicit project was supplied and
	// the workspace binding resolves to a different project. The
	// workspace-aware path never silently changes mailbox scope.
	OrientationConflictingBinding OrientationStatus = "conflicting_binding"
)

// Orientation bounds. The label and address bounds are the same ones the
// DDL enforces, so a value the resolver accepts is a value the storage
// can hold.
const (
	// OrientationMaxAgentLabelBytes is the maximum logical agent label.
	OrientationMaxAgentLabelBytes = 64
	// OrientationMaxAddressBytes is the maximum project-scoped address.
	OrientationMaxAddressBytes = 64
	// OrientationMaxSessionIDBytes bounds an explicit session assertion.
	OrientationMaxSessionIDBytes = 128
	// OrientationMaxCandidates bounds the ambiguity candidate list.
	OrientationMaxCandidates = 20
)

// Orientation project sources. The source says WHY a project was
// selected, so a caller can tell an explicit choice from a configured
// default.
const (
	// OrientationSourceExplicitProject: the project was named by the
	// caller.
	OrientationSourceExplicitProject = "explicit_project"
	// OrientationSourceExplicitCurrent: the project was the operator's
	// configured current selection for this agent.
	OrientationSourceExplicitCurrent = "explicit_current"
	// OrientationSourceSingleOrientation: the agent has exactly one
	// non-revoked orientation.
	OrientationSourceSingleOrientation = "single_orientation"
	// OrientationSourceSingleLiveOrientation: the agent has several
	// non-revoked orientations but exactly one of them points at a live
	// project.
	OrientationSourceSingleLiveOrientation = "single_live_orientation"
)

// OrientationResolveParams is the explicit resolver input.
//
// The *Set fields distinguish an ABSENT input from an EXPLICITLY EMPTY
// one. An absent agent label is missing_agent_context; an explicitly
// empty one is invalid_agent_context. The distinction matters because a
// caller that computed an empty label must not be told "you did not
// supply one" — the two are different bugs.
type OrientationResolveParams struct {
	// AgentID is the logical agent label.
	AgentID string
	// AgentIDSet reports whether the label was supplied at all.
	AgentIDSet bool

	// ProjectID is an optional exact `cpj-` project id.
	ProjectID string
	// ProjectIDSet reports whether the project was supplied at all.
	ProjectIDSet bool

	// Address is an optional assertion of the configured address. It is
	// only ever compared against the configured value; it never selects.
	Address string
	// AddressSet reports whether the address was supplied at all.
	AddressSet bool

	// SessionID is an optional assertion of the current MPM session.
	SessionID string
	// SessionIDSet reports whether the session id was supplied at all.
	SessionIDSet bool
}

// OrientationCandidate is one alternative project in an ambiguity
// refusal. It carries no orientation claim: it is a bounded list of
// what the operator could choose next.
type OrientationCandidate struct {
	ProjectID   string `json:"project_id"`
	Address     string `json:"address"`
	IsCurrent   bool   `json:"is_current"`
	ProjectLive bool   `json:"project_live"`
}

// OrientationRetrieve is the exact retrieval instruction for the
// resolved mailbox. It carries no correspondence body and no reference.
type OrientationRetrieve struct {
	Tool   string            `json:"tool,omitempty"`
	Action string            `json:"action,omitempty"`
	Params map[string]string `json:"params,omitempty"`
}

// OrientationResolution is the canonical resolver result.
//
// A refusal carries Status, Success=false and an explanatory Reason. It
// NEVER carries a project id, an address or a retrieval instruction: a
// refusal must not look like a partial success.
type OrientationResolution struct {
	Success bool              `json:"success"`
	Status  OrientationStatus `json:"status"`
	// AgentID is the canonical registered agent label on success. A
	// normal-capitalisation input (e.g. "Charlie" for registered
	// "charlie") resolves to the stored canonical identity. It is empty
	// on a refusal.
	AgentID string `json:"agent_id"`
	// ProjectID, Address and ProjectSource are present only on success.
	ProjectID     string `json:"project_id,omitempty"`
	Address       string `json:"address,omitempty"`
	ProjectLive   bool   `json:"project_live,omitempty"`
	ProjectSource string `json:"project_source,omitempty"`
	// Unacknowledged is the outstanding correspondence count for the
	// resolved address. It is a COUNT, not a list: no body and no
	// reference is ever returned.
	Unacknowledged int `json:"unacknowledged"`
	// Candidates is the bounded alternative list of an ambiguity
	// refusal. It is never nil.
	Candidates []OrientationCandidate `json:"candidates"`
	// CandidatesTruncated reports that the candidate list was cut by
	// OrientationMaxCandidates.
	CandidatesTruncated bool `json:"candidates_truncated"`
	// Retrieve is the exact retrieval instruction for the resolved
	// mailbox. It is empty on every refusal.
	Retrieve OrientationRetrieve `json:"retrieve"`
	// Reason explains a refusal in prose. It is advisory only: callers
	// branch on Status.
	Reason string `json:"reason,omitempty"`
}

// OrientationDB is the narrow substrate surface the resolver needs.
//
// It is deliberately smaller than CoreDB: the resolver performs a single
// consistent READ transaction and nothing else.
type OrientationDB interface {
	SQLDB() *sql.DB
	WithTx(fn func(DBNode) error) error
}

// orientationRow is one stored orientation row plus the liveness of the
// project it points at.
type orientationRow struct {
	AgentID       string
	ProjectID     string
	Address       string
	IsCurrent     bool
	CreatedAt     int64
	UpdatedAt     int64
	CreatedBy     string
	WithdrawnAt   *int64
	WithdrawnBy   *string
	ProjectExists bool
	ProjectLive   bool
}

// Revoked reports whether the orientation has been softly withdrawn.
func (r orientationRow) Revoked() bool { return r.WithdrawnAt != nil }

// The launch environment variables that carry an explicit orientation
// context.
const (
	// OrientationEnvAgentID carries the logical agent label.
	OrientationEnvAgentID = "MPM_AGENT_ID"
	// OrientationEnvAgentProject carries an exact cpj- project id.
	OrientationEnvAgentProject = "MPM_AGENT_PROJECT"
	// OrientationEnvAgentAddress carries a project-scoped address
	// assertion.
	OrientationEnvAgentAddress = "MPM_AGENT_ADDRESS"
)

// MergeOrientationEnvParams fills the UNSET orientation inputs from the
// launch environment.
//
// Precedence: an explicit argument wins over the environment, and the
// environment wins over "absent". An EXPLICITLY EMPTY environment value
// is preserved as such: it is an invalid input, not an absent one.
//
// PROCESS SCOPE — READ THIS BEFORE RELYING ON THE ENVIRONMENT:
//
//	These variables belong to a PROCESS, not to a client, a session or a
//	tool call. An MCP server that serves several clients shares one
//	process environment, so the environment fallback describes THAT
//	PROCESS, not the client that happens to be connected. A per-client
//	identity is therefore never available through the environment, and the
//	resolver never derives one client's identity from another client's
//	most recent call: it does not read the per-call attribution label at
//	all.
//
//	Where per-client context matters, the caller must pass the agent
//	explicitly, or the process must be launched with the correct
//	variables for that one logical agent.
//
// MPM_AGENT_ID is read here and NOT through the substrate's agent
// attribution helper: that helper defaults to `mpm_cli`, and the default
// attribution is not an orientation context.
func MergeOrientationEnvParams(p OrientationResolveParams) OrientationResolveParams {
	if !p.AgentIDSet {
		if v, ok := os.LookupEnv(OrientationEnvAgentID); ok {
			p.AgentID, p.AgentIDSet = v, true
		}
	}
	if !p.ProjectIDSet {
		if v, ok := os.LookupEnv(OrientationEnvAgentProject); ok {
			p.ProjectID, p.ProjectIDSet = v, true
		}
	}
	if !p.AddressSet {
		if v, ok := os.LookupEnv(OrientationEnvAgentAddress); ok {
			p.Address, p.AddressSet = v, true
		}
	}
	return p
}

// ValidOrientationProjectID reports whether id is exactly `cpj-` plus
// 16 lowercase hex characters.
//
// It is the same rule the pigeonhole service applies (see
// pigeonhole.ValidProjectID), restated here because the root package
// cannot import the pigeonhole package without an import cycle. The
// parity between the two is pinned by a cross-package test.
func ValidOrientationProjectID(id string) bool {
	if len(id) != 20 || !strings.HasPrefix(id, "cpj-") {
		return false
	}
	for i := 4; i < len(id); i++ {
		c := id[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// validOrientationLabel reports whether label is a usable logical agent
// label: 1..64 bytes and not whitespace-only. Labels are never trimmed or
// rewritten. Resolution matches an exact registered label first; only when
// none exists does a unique case-insensitive match canonicalise to the
// stored registered label. Several case-distinct matches refuse
// ambiguous_agent. Addresses remain strictly case-sensitive.
func validOrientationLabel(label string) bool {
	if len(label) == 0 || len(label) > OrientationMaxAgentLabelBytes {
		return false
	}
	return strings.TrimSpace(label) != ""
}

// validOrientationAddress reports whether address is a usable
// project-scoped address: 1..64 bytes and not whitespace-only.
// Addresses are CASE-SENSITIVE and are never rewritten.
func validOrientationAddress(address string) bool {
	if len(address) == 0 || len(address) > OrientationMaxAddressBytes {
		return false
	}
	return strings.TrimSpace(address) != ""
}

// validOrientationSessionID reports whether a session assertion is
// usable.
func validOrientationSessionID(id string) bool {
	if len(id) == 0 || len(id) > OrientationMaxSessionIDBytes {
		return false
	}
	return strings.TrimSpace(id) != ""
}

// orientationRefusal builds a typed refusal. It never carries a project
// id, an address or a retrieval instruction.
func orientationRefusal(status OrientationStatus, reason string) *OrientationResolution {
	return NewOrientationRefusal(status, reason)
}

// NewOrientationRefusal builds a typed refusal result.
//
// It is exported so a surface that validates its OWN inputs (a wrong
// scalar type, an unknown parameter) can report the refusal in the same
// vocabulary as the resolver. A refusal never carries a project id, an
// address or a retrieval instruction.
func NewOrientationRefusal(status OrientationStatus, reason string) *OrientationResolution {
	return &OrientationResolution{
		Success:    false,
		Status:     status,
		Candidates: []OrientationCandidate{},
		Reason:     reason,
	}
}

// ResolveAgentOrientation resolves one logical agent's orientation.
//
// It is READ-ONLY. It never writes a row, never marks a message read,
// never acknowledges, never claims an assignment, never allocates,
// rotates or persists a session, and never touches the working
// directory, the git remote or any framework metadata.
//
// The whole resolution — the orientation rows, the project liveness and
// the outstanding correspondence count — runs inside ONE consistent
// database snapshot, so a concurrent configuration change cannot produce
// a mixed answer (an orientation from before the change and a count from
// after it).
//
// The agent label is matched EXACT first. If no exact registered label
// exists, a case-insensitive match is accepted only when it identifies
// exactly one registered agent label; the result then carries that
// canonical registered label. Several case-distinct matches refuse
// ambiguous_agent. Labels are never trimmed or otherwise rewritten.
//
// The typed outcomes are:
//
//	missing_agent_context   no label was supplied at all
//	invalid_agent_context   the label was supplied but is unusable
//	unknown_agent           the label has no orientation history
//	ambiguous_agent         the label matches several case-distinct registered labels
//	invalid_project_context the project id is not an exact cpj- id
//	unknown_project         the project id does not exist
//	withdrawn_project       the selected project has been withdrawn
//	conflicting_configuration the explicit inputs contradict the configuration
//	missing_project_context the agent is known but no project is selectable
//	ambiguous_project       several live projects are selectable
//	stale_session_binding   the session assertion does not match
//	ok                      the orientation resolved
//
// A typed refusal is returned as a result with Success=false and a nil
// error. An operational failure is returned as a Go error.
func ResolveAgentOrientation(db OrientationDB, params OrientationResolveParams) (*OrientationResolution, error) {
	if db == nil {
		return nil, errors.New("orientation: nil database")
	}

	// ── 1. Validate the explicit inputs ──────────────────────────────────
	//
	// Validation happens BEFORE any read: an unusable input is a refusal,
	// not a query.
	if !params.AgentIDSet {
		return orientationRefusal(OrientationMissingAgentContext,
			"no agent label was supplied; set MPM_AGENT_ID or pass the agent explicitly"), nil
	}
	if !validOrientationLabel(params.AgentID) {
		return orientationRefusal(OrientationInvalidAgentContext,
			fmt.Sprintf("the agent label must be 1..%d bytes and not whitespace-only", OrientationMaxAgentLabelBytes)), nil
	}
	if params.ProjectIDSet && !ValidOrientationProjectID(params.ProjectID) {
		return orientationRefusal(OrientationInvalidProjectContext,
			"the project id must be exactly cpj- plus 16 lowercase hex characters"), nil
	}
	if params.AddressSet && !validOrientationAddress(params.Address) {
		return orientationRefusal(OrientationInvalidAddressContext,
			fmt.Sprintf("the address must be 1..%d bytes and not whitespace-only", OrientationMaxAddressBytes)), nil
	}
	if params.SessionIDSet && !validOrientationSessionID(params.SessionID) {
		return orientationRefusal(OrientationInvalidSessionContext,
			fmt.Sprintf("the session id must be 1..%d bytes and not whitespace-only", OrientationMaxSessionIDBytes)), nil
	}

	// ── 2. One consistent read snapshot ──────────────────────────────────
	var out *OrientationResolution
	if err := db.WithTx(func(node DBNode) error {
		res, err := resolveOrientationSnapshot(node, params)
		if err != nil {
			return err
		}
		out = res
		return nil
	}); err != nil {
		return nil, fmt.Errorf("orientation: resolve snapshot: %w", err)
	}
	return out, nil
}

// resolveOrientationSnapshot performs the resolution against one
// consistent snapshot.
func resolveOrientationSnapshot(node DBNode, params OrientationResolveParams) (*OrientationResolution, error) {
	agentID, rows, refusal, err := resolveOrientationAgentRows(node, params.AgentID)
	if err != nil {
		return nil, err
	}
	if refusal != nil {
		return refusal, nil
	}

	nonRevoked := make([]orientationRow, 0, len(rows))
	for _, r := range rows {
		if !r.Revoked() {
			nonRevoked = append(nonRevoked, r)
		}
	}
	// A KNOWN agent whose orientations have all been revoked has no
	// project context. It is not an unknown agent: the operator knows it.
	if len(nonRevoked) == 0 {
		return orientationRefusal(OrientationMissingProjectContext,
			fmt.Sprintf("agent %q has orientation history but every orientation has been revoked", agentID)), nil
	}

	var selected *orientationRow
	source := ""

	if params.ProjectIDSet {
		// ── Explicit project selection ──
		//
		// The project's own liveness is checked BEFORE the orientation
		// row: a caller who names a withdrawn project gets
		// withdrawn_project, not a configuration complaint.
		exists, live, err := loadProjectLiveness(node, params.ProjectID)
		if err != nil {
			return nil, err
		}
		if !exists {
			return orientationRefusal(OrientationUnknownProject,
				fmt.Sprintf("project %s does not exist", params.ProjectID)), nil
		}
		if !live {
			return orientationRefusal(OrientationWithdrawnProject,
				fmt.Sprintf("project %s has been withdrawn", params.ProjectID)), nil
		}
		for i := range nonRevoked {
			if nonRevoked[i].ProjectID == params.ProjectID {
				selected = &nonRevoked[i]
				break
			}
		}
		if selected == nil {
			return orientationRefusal(OrientationConflictingConfiguration,
				fmt.Sprintf("agent %q has no live orientation for project %s", agentID, params.ProjectID)), nil
		}
		source = OrientationSourceExplicitProject
	} else {
		// ── Configured current selection ──
		current := make([]orientationRow, 0, 1)
		for _, r := range nonRevoked {
			if r.IsCurrent {
				current = append(current, r)
			}
		}
		switch {
		case len(current) == 1:
			// A withdrawn current project is a refusal, never a fallback
			// to another project.
			if !current[0].ProjectLive {
				return orientationRefusal(OrientationWithdrawnProject,
					fmt.Sprintf("the current project %s of agent %q has been withdrawn",
						current[0].ProjectID, agentID)), nil
			}
			selected = &current[0]
			source = OrientationSourceExplicitCurrent
		case len(current) > 1:
			// The partial unique index makes this unreachable, but the
			// resolver must not silently pick one if the index is ever
			// bypassed by a hand-edited database.
			return orientationRefusal(OrientationAmbiguousProject,
				fmt.Sprintf("agent %q has %d current project selections", agentID, len(current))), nil
		default:
			// ── Single selectable live-project orientation ──
			live := make([]orientationRow, 0, len(nonRevoked))
			for _, r := range nonRevoked {
				if r.ProjectLive {
					live = append(live, r)
				}
			}
			switch {
			case len(live) == 1:
				selected = &live[0]
				if len(nonRevoked) == 1 {
					source = OrientationSourceSingleOrientation
				} else {
					source = OrientationSourceSingleLiveOrientation
				}
			case len(live) == 0:
				// Every candidate points at a withdrawn project. With
				// exactly one non-revoked orientation the caller asked
				// for an agent that exists and has one project, and that
				// project is gone: say so. With several, no project is
				// selectable at all.
				if len(nonRevoked) == 1 {
					return orientationRefusal(OrientationWithdrawnProject,
						fmt.Sprintf("the only project %s of agent %q has been withdrawn",
							nonRevoked[0].ProjectID, agentID)), nil
				}
				return orientationRefusal(OrientationMissingProjectContext,
					fmt.Sprintf("agent %q has %d orientations but none points at a live project",
						agentID, len(nonRevoked))), nil
			default:
				return orientationAmbiguous(agentID, live), nil
			}
		}
	}

	// ── 3. Address assertion ─────────────────────────────────────────────
	//
	// The address assertion is compared against the SELECTED row,
	// whichever route selected it. It never selects a row: it only
	// detects a contradiction between the caller's expectation and the
	// operator's configuration.
	if params.AddressSet && params.Address != selected.Address {
		return orientationRefusal(OrientationConflictingConfiguration,
			fmt.Sprintf("the asserted address %q differs from the configured address %q for project %s",
				params.Address, selected.Address, selected.ProjectID)), nil
	}

	// ── 4. Session assertion ─────────────────────────────────────────────
	//
	// The session id is an ASSERTION, never an identity selector. It is
	// checked after the selection so a configuration refusal is reported
	// as such. The resolver never allocates, rotates or persists a
	// session to make an assertion succeed.
	if params.SessionIDSet {
		current := CurrentMPMSessionID()
		if params.SessionID != current {
			return orientationRefusal(OrientationStaleSessionBinding,
				fmt.Sprintf("the asserted session %q is not the current MPM session", params.SessionID)), nil
		}
	}

	// ── 5. Outstanding correspondence count ──────────────────────────────
	//
	// This is the same pure COUNT the pigeonhole address report uses. It
	// never reads a body, never marks read and never acknowledges.
	var outstanding int
	if err := node.QueryRowTracked(
		`SELECT COUNT(*) FROM pigeonhole_messages
		  WHERE project_id = ? AND recipient = ? AND acknowledged_at IS NULL`,
		selected.ProjectID, selected.Address,
	).Scan(&outstanding); err != nil {
		return nil, fmt.Errorf("orientation: count outstanding correspondence: %w", err)
	}

	return &OrientationResolution{
		Success:        true,
		Status:         OrientationOK,
		AgentID:        agentID,
		ProjectID:      selected.ProjectID,
		Address:        selected.Address,
		ProjectLive:    true,
		ProjectSource:  source,
		Unacknowledged: outstanding,
		Candidates:     []OrientationCandidate{},
		Retrieve: OrientationRetrieve{
			Tool:   "mpm_pigeonhole",
			Action: "check",
			Params: map[string]string{
				"project_id": selected.ProjectID,
				"address":    selected.Address,
			},
		},
	}, nil
}

// resolveOrientationAgentRows returns the canonical registered agent label
// and its retained orientation rows.
//
// Exact matching always wins. Only when no exact registered label exists
// does the resolver try a case-insensitive match: one unique registered
// label canonicalises to that stored identity; several are refused as
// ambiguous_agent; none stays unknown_agent. This never creates, merges or
// guesses an identity.
func resolveOrientationAgentRows(node DBNode, supplied string) (string, []orientationRow, *OrientationResolution, error) {
	rows, err := loadOrientationRows(node, supplied)
	if err != nil {
		return "", nil, nil, err
	}
	if len(rows) > 0 {
		return supplied, rows, nil, nil
	}

	matches, err := caseInsensitiveAgentLabels(node, supplied)
	if err != nil {
		return "", nil, nil, err
	}
	switch len(matches) {
	case 0:
		return "", nil, orientationRefusal(OrientationUnknownAgent,
			fmt.Sprintf("agent %q has no orientation history", supplied)), nil
	case 1:
		canonical := matches[0]
		rows, err = loadOrientationRows(node, canonical)
		if err != nil {
			return "", nil, nil, err
		}
		return canonical, rows, nil, nil
	default:
		return "", nil, orientationRefusal(OrientationAmbiguousAgent,
			fmt.Sprintf("agent label %q matches %d registered labels that differ only by case; pass the exact registered label",
				supplied, len(matches))), nil
	}
}

// caseInsensitiveAgentLabels lists the distinct registered agent labels
// equal to supplied under Unicode simple case folding, in deterministic
// order. It never creates or aliases a label.
func caseInsensitiveAgentLabels(node DBNode, supplied string) ([]string, error) {
	rows, err := node.QueryTracked(
		`SELECT DISTINCT agent_id FROM agent_orientations ORDER BY agent_id ASC`,
	)
	if err != nil {
		return nil, fmt.Errorf("orientation: list agent labels: %w", err)
	}
	defer rows.Close()

	out := make([]string, 0, 2)
	for rows.Next() {
		var label string
		if err := rows.Scan(&label); err != nil {
			return nil, fmt.Errorf("orientation: scan agent label: %w", err)
		}
		if strings.EqualFold(label, supplied) {
			out = append(out, label)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("orientation: iterate agent labels: %w", err)
	}
	return out, nil
}

// orientationAmbiguous builds the bounded ambiguity refusal.
func orientationAmbiguous(agentID string, live []orientationRow) *OrientationResolution {
	candidates := make([]OrientationCandidate, 0, len(live))
	truncated := false
	for i, r := range live {
		if i >= OrientationMaxCandidates {
			truncated = true
			break
		}
		candidates = append(candidates, OrientationCandidate{
			ProjectID:   r.ProjectID,
			Address:     r.Address,
			IsCurrent:   r.IsCurrent,
			ProjectLive: r.ProjectLive,
		})
	}
	res := orientationRefusal(OrientationAmbiguousProject,
		fmt.Sprintf("agent %q has %d live projects and no current selection", agentID, len(live)))
	res.Candidates = candidates
	res.CandidatesTruncated = truncated
	return res
}

// loadOrientationRows reads every RETAINED orientation row for an agent,
// ordered by project id. Retained means live or revoked: the retained
// rows are what keeps a project/address pair bound to its original
// logical agent.
func loadOrientationRows(node DBNode, agentID string) ([]orientationRow, error) {
	rows, err := node.QueryTracked(
		`SELECT o.agent_id, o.project_id, o.address, o.is_current,
		        o.created_at, o.updated_at, o.created_by,
		        o.withdrawn_at, o.withdrawn_by,
		        p.id, p.deleted_at
		   FROM agent_orientations o
		   LEFT JOIN projects p ON p.id = o.project_id
		  WHERE o.agent_id = ?
		  ORDER BY o.project_id ASC`,
		agentID,
	)
	if err != nil {
		return nil, fmt.Errorf("orientation: read orientation rows: %w", err)
	}
	defer rows.Close()

	out := make([]orientationRow, 0, 4)
	for rows.Next() {
		var (
			r           orientationRow
			isCurrent   int
			withdrawnAt sql.NullInt64
			withdrawnBy sql.NullString
			createdBy   sql.NullString
			projectID   sql.NullString
			projectDel  sql.NullInt64
		)
		if err := rows.Scan(
			&r.AgentID, &r.ProjectID, &r.Address, &isCurrent,
			&r.CreatedAt, &r.UpdatedAt, &createdBy,
			&withdrawnAt, &withdrawnBy,
			&projectID, &projectDel,
		); err != nil {
			return nil, fmt.Errorf("orientation: scan orientation row: %w", err)
		}
		r.IsCurrent = isCurrent == 1
		r.CreatedBy = createdBy.String
		if withdrawnAt.Valid {
			v := withdrawnAt.Int64
			r.WithdrawnAt = &v
		}
		if withdrawnBy.Valid {
			v := withdrawnBy.String
			r.WithdrawnBy = &v
		}
		r.ProjectExists = projectID.Valid && projectID.String == r.ProjectID
		r.ProjectLive = r.ProjectExists && !projectDel.Valid
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("orientation: iterate orientation rows: %w", err)
	}
	return out, nil
}

// loadProjectLiveness reports whether a project exists and whether it is
// still live.
func loadProjectLiveness(node DBNode, projectID string) (bool, bool, error) {
	var (
		id      sql.NullString
		deleted sql.NullInt64
	)
	err := node.QueryRowTracked(
		`SELECT id, deleted_at FROM projects WHERE id = ?`, projectID,
	).Scan(&id, &deleted)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("orientation: read project: %w", err)
	}
	exists := id.Valid && id.String == projectID
	return exists, exists && !deleted.Valid, nil
}
