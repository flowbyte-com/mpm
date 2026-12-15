// Package orientation is the operator-facing service for Pigeonholes 003.
//
// It owns the WRITE half of the orientation relation — configure, list and
// revoke — and delegates the READ half to the canonical resolver in the
// root package (internal.ResolveAgentOrientation). There is exactly one
// resolver; this package does not contain a second copy of the selection
// rules.
//
// WHY THE SPLIT:
//
//	The write half needs the assignment.OperatorAuthority boundary, and
//	the assignment package imports the root package. The read half must be
//	callable from the root package's wake-context assembler. Keeping the
//	resolver in the root package and the operator store here is what lets
//	both hold without an import cycle.
//
// AUTHORITY:
//
//	Configure, list and revoke are OPERATOR-only. They are not exposed
//	through the agent-facing tool registry, and the MCP tool exposes only
//	the read-only resolve action. The operator authority is a service
//	boundary, NOT authentication: MPM runs in a single-operator trust
//	domain, so an agent running as the operator's own uid can reach the
//	operator verbs through the operator's binaries. What the boundary
//	does is make the operator path explicit in the call and keep the
//	agent-facing surface structurally unable to choose it.
//
// WHAT THIS PACKAGE DOES NOT DO:
//
//	It grants no execution authority. Configuring an orientation does not
//	create an assignment, claim a lease, create an attempt, approve a
//	merge, launch a runtime or trigger execution. It never writes a
//	correspondence row.
package orientation

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	internal "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/assignment"
)

// Code is the stable, machine-readable refusal vocabulary of the
// operator-facing surface.
type Code string

const (
	// CodeInvalid is a malformed parameter.
	CodeInvalid Code = "orientation_invalid"
	// CodeConflict is a configuration conflict: an address owned by
	// another logical agent, or an attempt to change the address of an
	// existing relationship.
	CodeConflict Code = "orientation_conflict"
	// CodeNotFound is a missing orientation row.
	CodeNotFound Code = "orientation_not_found"
	// CodeUnknownProject is a project id that does not exist.
	CodeUnknownProject Code = "orientation_unknown_project"
	// CodeWithdrawnProject is a project that has been withdrawn.
	CodeWithdrawnProject Code = "orientation_withdrawn_project"
	// CodeOperatorRequired is a missing operator authority.
	CodeOperatorRequired Code = "orientation_operator_required"
)

// Error is a typed refusal. It is never used for a durable success.
type Error struct {
	Code   Code
	Detail string
}

func (e *Error) Error() string { return string(e.Code) + ": " + e.Detail }

// IsCode reports whether err is a typed refusal with the given code.
func IsCode(err error, code Code) bool {
	var refusal *Error
	return errors.As(err, &refusal) && refusal.Code == code
}

// CodeOf returns the typed code, or "" for a non-typed error.
func CodeOf(err error) Code {
	var refusal *Error
	if errors.As(err, &refusal) {
		return refusal.Code
	}
	return ""
}

func invalidf(format string, args ...interface{}) error {
	return &Error{Code: CodeInvalid, Detail: fmt.Sprintf(format, args...)}
}

func conflictf(format string, args ...interface{}) error {
	return &Error{Code: CodeConflict, Detail: fmt.Sprintf(format, args...)}
}

func notFoundf(format string, args ...interface{}) error {
	return &Error{Code: CodeNotFound, Detail: fmt.Sprintf(format, args...)}
}

func unknownProjectf(format string, args ...interface{}) error {
	return &Error{Code: CodeUnknownProject, Detail: fmt.Sprintf(format, args...)}
}

func withdrawnProjectf(format string, args ...interface{}) error {
	return &Error{Code: CodeWithdrawnProject, Detail: fmt.Sprintf(format, args...)}
}

// DB is the narrow substrate surface the service needs. Both the
// DatabaseManager and CoreDB satisfy it.
type DB interface {
	WithTx(fn func(internal.DBNode) error) error
	SQLDB() *sql.DB
}

// Clock is the service's time source, in unix seconds. Tests inject a
// frozen clock; production uses time.Now().UTC().
type Clock func() time.Time

func realClock() time.Time { return time.Now().UTC() }

// Service is the orientation service. It is safe for concurrent use:
// every mutation runs in one substrate transaction and the storage
// constraints are the concurrency authority.
type Service struct {
	db    DB
	clock Clock
}

// NewService returns a Service backed by db with the production clock.
func NewService(db DB) *Service { return NewServiceWithClock(db, realClock) }

// NewServiceWithClock returns a Service with an injected clock.
func NewServiceWithClock(db DB, clock Clock) *Service {
	if clock == nil {
		clock = realClock
	}
	return &Service{db: db, clock: clock}
}

// Now is the service's current time in unix seconds.
func (s *Service) Now() int64 { return s.clock().Unix() }

// The launch environment variables that carry an explicit orientation
// context. They are defined in the root package so the wake-context
// assembler and this package read the SAME names.
const (
	// EnvAgentID carries the logical agent label.
	EnvAgentID = internal.OrientationEnvAgentID
	// EnvAgentProject carries an exact cpj- project id.
	EnvAgentProject = internal.OrientationEnvAgentProject
	// EnvAgentAddress carries a project-scoped address assertion.
	EnvAgentAddress = internal.OrientationEnvAgentAddress
)

// MergeEnvParams fills the UNSET orientation inputs from the launch
// environment.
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
// The implementation lives in the root package so the wake-context
// assembler and this service cannot drift.
func MergeEnvParams(p internal.OrientationResolveParams) internal.OrientationResolveParams {
	return internal.MergeOrientationEnvParams(p)
}

// Resolve delegates to the canonical resolver in the root package.
//
// It is the SAME function the CLI verb, the MCP action and the wake
// context call. This method exists so the surfaces have a single import
// and a single seam — not because there is a second implementation.
func (s *Service) Resolve(params internal.OrientationResolveParams) (*internal.OrientationResolution, error) {
	return internal.ResolveAgentOrientation(s.db, params)
}

// DB exposes the service's narrow substrate surface to a surface that
// must compose this resolver with another READ-ONLY lookup in the same
// snapshot (workspace-aware resolution). It grants no write capability.
func (s *Service) DB() DB { return s.db }

// ConfigureParams is one operator configuration request.
type ConfigureParams struct {
	// AgentID is the logical agent label. It is compared EXACTLY and is
	// never trimmed, folded or rewritten.
	AgentID string
	// ProjectID is the exact `cpj-` project id.
	ProjectID string
	// Address is the project-scoped pigeonhole address.
	Address string
	// CurrentSet reports whether the caller asked for this relationship
	// to become the agent's current project. When it is false the
	// current selection is left EXACTLY as it was: an otherwise
	// identical configuration without --current must not clear an
	// existing current selection.
	CurrentSet bool
	// Current is the requested current selection. It is only consulted
	// when CurrentSet is true.
	Current bool
}

// ConfigureResult is the receipt of one configuration operation.
type ConfigureResult struct {
	AgentID   string `json:"agent_id"`
	ProjectID string `json:"project_id"`
	Address   string `json:"address"`
	// IsCurrent is the relationship's current flag AFTER the operation.
	IsCurrent bool `json:"is_current"`
	// Created is true when a new orientation row was inserted.
	Created bool `json:"created"`
	// Reactivated is true when a revoked relationship was revived with
	// its ORIGINAL address.
	Reactivated bool `json:"reactivated"`
	// CurrentChanged is true when the current selection moved as part of
	// this operation.
	CurrentChanged bool `json:"current_changed"`
	// CurrentProjectID is the agent's current project after the
	// operation. Empty when the agent has no current selection.
	CurrentProjectID string `json:"current_project_id,omitempty"`
}

// Configure creates, re-activates or confirms one orientation.
//
// The semantics are deliberately explicit:
//
//   - A NEW relationship is inserted with is_current = 0 unless the
//     caller asked for the current selection.
//   - An IDENTICAL configuration retry succeeds and changes nothing.
//   - An EXISTING relationship whose address differs is REFUSED. The
//     address of a live relationship is never silently changed; explicit
//     mailbox transfer, aliasing and renaming are out of scope.
//   - A REVOKED relationship is re-activated with its ORIGINAL address.
//   - A project/address pair already owned by ANOTHER logical agent is
//     REFUSED, even when the owning relationship has been revoked: the
//     address identifies retained correspondence, and redirecting it
//     would silently move that history.
//   - The current selection moves ATOMICALLY: the previous current row
//     and the new current row change in the same transaction.
//
// No correspondence row is touched.
func (s *Service) Configure(auth assignment.OperatorAuthority, p ConfigureParams) (*ConfigureResult, error) {
	if auth == nil {
		return nil, &Error{Code: CodeOperatorRequired, Detail: "configure requires an operator authority"}
	}
	actor := auth.Actor().Address
	if actor == "" {
		actor = "operator"
	}
	if !validLabel(p.AgentID) {
		return nil, invalidf("the agent label must be 1..%d bytes and not whitespace-only",
			internal.OrientationMaxAgentLabelBytes)
	}
	if !internal.ValidOrientationProjectID(p.ProjectID) {
		return nil, invalidf("the project id must be exactly cpj- plus 16 lowercase hex characters")
	}
	if !validAddress(p.Address) {
		return nil, invalidf("the address must be 1..%d bytes and not whitespace-only",
			internal.OrientationMaxAddressBytes)
	}

	now := s.Now()
	result := &ConfigureResult{AgentID: p.AgentID, ProjectID: p.ProjectID, Address: p.Address}

	err := s.db.WithTx(func(node internal.DBNode) error {
		// The project must exist and still be live: orienting an agent
		// at a withdrawn project would create a relationship that can
		// only ever refuse.
		var (
			projectID sql.NullString
			deletedAt sql.NullInt64
		)
		err := node.QueryRowTracked(
			`SELECT id, deleted_at FROM projects WHERE id = ?`, p.ProjectID,
		).Scan(&projectID, &deletedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return unknownProjectf("project %s does not exist", p.ProjectID)
		}
		if err != nil {
			return fmt.Errorf("orientation: read project: %w", err)
		}
		if !projectID.Valid || projectID.String != p.ProjectID {
			return unknownProjectf("project %s does not exist", p.ProjectID)
		}
		if deletedAt.Valid {
			return withdrawnProjectf("project %s has been withdrawn", p.ProjectID)
		}

		// The existing relationship, if any.
		var (
			storedAddress sql.NullString
			withdrawnAt   sql.NullInt64
			isCurrent     int
		)
		err = node.QueryRowTracked(
			`SELECT address, withdrawn_at, is_current
			   FROM agent_orientations
			  WHERE agent_id = ? AND project_id = ?`,
			p.AgentID, p.ProjectID,
		).Scan(&storedAddress, &withdrawnAt, &isCurrent)
		exists := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("orientation: read relationship: %w", err)
		}

		if exists {
			// The address of an existing relationship is never silently
			// changed.
			if storedAddress.String != p.Address {
				return conflictf(
					"the relationship %s/%s already uses address %q; changing it is not supported",
					p.AgentID, p.ProjectID, storedAddress.String)
			}
			if withdrawnAt.Valid {
				// Re-activation: same row, same address, same owner.
				if _, err := node.ExecTracked(
					`UPDATE agent_orientations
					    SET withdrawn_at = NULL, withdrawn_by = NULL,
					        is_current = 0, updated_at = ?
					  WHERE agent_id = ? AND project_id = ?`,
					5, now, p.AgentID, p.ProjectID,
				); err != nil {
					return fmt.Errorf("orientation: reactivate relationship: %w", err)
				}
				result.Reactivated = true
			}
		} else {
			// A new relationship. The address must not already be owned
			// in this project — by ANY logical agent, live or revoked.
			var owner sql.NullString
			err := node.QueryRowTracked(
				`SELECT agent_id FROM agent_orientations
				  WHERE project_id = ? AND address = ?`,
				p.ProjectID, p.Address,
			).Scan(&owner)
			if err == nil && owner.Valid && owner.String != p.AgentID {
				return conflictf(
					"address %q in project %s is owned by logical agent %q and is not transferable",
					p.Address, p.ProjectID, owner.String)
			}
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("orientation: check address ownership: %w", err)
			}
			if _, err := node.ExecTracked(
				`INSERT INTO agent_orientations
				        (agent_id, project_id, address, is_current,
				         created_at, updated_at, created_by)
				 VALUES (?, ?, ?, 0, ?, ?, ?)`,
				5, p.AgentID, p.ProjectID, p.Address, now, now, actor,
			); err != nil {
				return fmt.Errorf("orientation: insert relationship: %w", err)
			}
			result.Created = true
		}

		// The current selection moves atomically, in this transaction.
		if p.CurrentSet && p.Current {
			if isCurrent != 1 || withdrawnAt.Valid {
				if _, err := node.ExecTracked(
					`UPDATE agent_orientations
					    SET is_current = 0, updated_at = ?
					  WHERE agent_id = ? AND is_current = 1 AND withdrawn_at IS NULL
					    AND project_id <> ?`,
					5, now, p.AgentID, p.ProjectID,
				); err != nil {
					return fmt.Errorf("orientation: clear previous current selection: %w", err)
				}
				if _, err := node.ExecTracked(
					`UPDATE agent_orientations
					    SET is_current = 1, updated_at = ?
					  WHERE agent_id = ? AND project_id = ?`,
					5, now, p.AgentID, p.ProjectID,
				); err != nil {
					return fmt.Errorf("orientation: set current selection: %w", err)
				}
				result.CurrentChanged = true
			}
		}

		// Write-path read-back: an INSERT that returned nil does not
		// prove persistence. Re-read the row and verify it.
		var (
			readAddress   sql.NullString
			readCurrent   int
			readWithdrawn sql.NullInt64
		)
		if err := node.QueryRowTracked(
			`SELECT address, is_current, withdrawn_at
			   FROM agent_orientations
			  WHERE agent_id = ? AND project_id = ?`,
			p.AgentID, p.ProjectID,
		).Scan(&readAddress, &readCurrent, &readWithdrawn); err != nil {
			return fmt.Errorf("orientation: read back relationship: %w", err)
		}
		if !readAddress.Valid || readAddress.String != p.Address {
			return fmt.Errorf("orientation: relationship did not persist as configured")
		}
		if readWithdrawn.Valid {
			return fmt.Errorf("orientation: relationship did not persist as configured")
		}
		result.IsCurrent = readCurrent == 1

		// Report the agent's current project AFTER the operation.
		var currentProject sql.NullString
		if err := node.QueryRowTracked(
			`SELECT project_id FROM agent_orientations
			  WHERE agent_id = ? AND is_current = 1 AND withdrawn_at IS NULL`,
			p.AgentID,
		).Scan(&currentProject); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("orientation: read current selection: %w", err)
		}
		if currentProject.Valid {
			result.CurrentProjectID = currentProject.String
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// RevokeParams is one operator revocation request.
type RevokeParams struct {
	AgentID   string
	ProjectID string
}

// RevokeResult is the receipt of one revocation.
type RevokeResult struct {
	AgentID   string `json:"agent_id"`
	ProjectID string `json:"project_id"`
	Address   string `json:"address"`
	// RevokedAt is when the relationship was withdrawn. Zero when the
	// relationship was already revoked.
	RevokedAt int64 `json:"revoked_at,omitempty"`
	// AlreadyRevoked is true when the relationship had already been
	// revoked: the operation is idempotent and changed nothing.
	AlreadyRevoked bool `json:"already_revoked"`
}

// Revoke softly withdraws one orientation relationship.
//
// The withdrawal is SOFT: the row is retained. It keeps owning its
// project/address pair, so the address cannot be silently acquired by
// another logical agent and the correspondence addressed to it keeps its
// owner. The current flag is cleared, because a withdrawn relationship
// must not occupy the current slot.
//
// Revoking an already-revoked relationship succeeds and changes nothing:
// the operation is idempotent. Revoking a relationship that never existed
// is refused.
func (s *Service) Revoke(auth assignment.OperatorAuthority, p RevokeParams) (*RevokeResult, error) {
	if auth == nil {
		return nil, &Error{Code: CodeOperatorRequired, Detail: "revoke requires an operator authority"}
	}
	actor := auth.Actor().Address
	if actor == "" {
		actor = "operator"
	}
	if !validLabel(p.AgentID) {
		return nil, invalidf("the agent label must be 1..%d bytes and not whitespace-only",
			internal.OrientationMaxAgentLabelBytes)
	}
	if !internal.ValidOrientationProjectID(p.ProjectID) {
		return nil, invalidf("the project id must be exactly cpj- plus 16 lowercase hex characters")
	}

	now := s.Now()
	result := &RevokeResult{AgentID: p.AgentID, ProjectID: p.ProjectID}

	err := s.db.WithTx(func(node internal.DBNode) error {
		var (
			address     sql.NullString
			withdrawnAt sql.NullInt64
		)
		err := node.QueryRowTracked(
			`SELECT address, withdrawn_at
			   FROM agent_orientations
			  WHERE agent_id = ? AND project_id = ?`,
			p.AgentID, p.ProjectID,
		).Scan(&address, &withdrawnAt)
		if errors.Is(err, sql.ErrNoRows) {
			return notFoundf("no orientation relationship for %s in project %s", p.AgentID, p.ProjectID)
		}
		if err != nil {
			return fmt.Errorf("orientation: read relationship: %w", err)
		}
		result.Address = address.String
		if withdrawnAt.Valid {
			// Idempotent: already revoked.
			result.AlreadyRevoked = true
			result.RevokedAt = withdrawnAt.Int64
			return nil
		}
		if _, err := node.ExecTracked(
			`UPDATE agent_orientations
			    SET withdrawn_at = ?, withdrawn_by = ?, is_current = 0, updated_at = ?
			  WHERE agent_id = ? AND project_id = ?`,
			5, now, actor, now, p.AgentID, p.ProjectID,
		); err != nil {
			return fmt.Errorf("orientation: withdraw relationship: %w", err)
		}

		// Write-path read-back.
		var readWithdrawn sql.NullInt64
		var readBy sql.NullString
		if err := node.QueryRowTracked(
			`SELECT withdrawn_at, withdrawn_by
			   FROM agent_orientations
			  WHERE agent_id = ? AND project_id = ?`,
			p.AgentID, p.ProjectID,
		).Scan(&readWithdrawn, &readBy); err != nil {
			return fmt.Errorf("orientation: read back withdrawal: %w", err)
		}
		if !readWithdrawn.Valid {
			return fmt.Errorf("orientation: withdrawal did not persist")
		}
		result.RevokedAt = readWithdrawn.Int64
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// ListParams is one operator listing request.
type ListParams struct {
	// AgentID optionally restricts the listing to one logical agent.
	AgentID string
	// Limit bounds the result. Zero means the default.
	Limit int
}

// List entry bounds.
const (
	// DefaultListLimit is the default number of orientation rows a
	// listing returns.
	DefaultListLimit = 50
	// MaxListLimit is the hard bound.
	MaxListLimit = 200
)

// ListEntry is one orientation relationship as the operator sees it.
type ListEntry struct {
	AgentID     string  `json:"agent_id"`
	ProjectID   string  `json:"project_id"`
	Address     string  `json:"address"`
	IsCurrent   bool    `json:"is_current"`
	Live        bool    `json:"live"`
	ProjectLive bool    `json:"project_live"`
	CreatedAt   int64   `json:"created_at"`
	UpdatedAt   int64   `json:"updated_at"`
	CreatedBy   string  `json:"created_by,omitempty"`
	WithdrawnAt *int64  `json:"withdrawn_at,omitempty"`
	WithdrawnBy *string `json:"withdrawn_by,omitempty"`
}

// List returns the orientation relationships, live and revoked, in a
// deterministic order.
//
// A revoked relationship is listed because it still owns its project and
// address: the operator must be able to see that ownership.
func (s *Service) List(auth assignment.OperatorAuthority, p ListParams) ([]ListEntry, error) {
	if auth == nil {
		return nil, &Error{Code: CodeOperatorRequired, Detail: "list requires an operator authority"}
	}
	if p.AgentID != "" && !validLabel(p.AgentID) {
		return nil, invalidf("the agent label must be 1..%d bytes and not whitespace-only",
			internal.OrientationMaxAgentLabelBytes)
	}
	limit := p.Limit
	if limit <= 0 {
		limit = DefaultListLimit
	}
	if limit > MaxListLimit {
		limit = MaxListLimit
	}

	out := make([]ListEntry, 0, limit)
	err := s.db.WithTx(func(node internal.DBNode) error {
		rows, err := node.QueryTracked(
			`SELECT o.agent_id, o.project_id, o.address, o.is_current,
			        o.created_at, o.updated_at, o.created_by,
			        o.withdrawn_at, o.withdrawn_by,
			        p.id, p.deleted_at
			   FROM agent_orientations o
			   LEFT JOIN projects p ON p.id = o.project_id
			  WHERE (? = '' OR o.agent_id = ?)
			  ORDER BY o.agent_id ASC, o.project_id ASC
			  LIMIT ?`,
			p.AgentID, p.AgentID, limit,
		)
		if err != nil {
			return fmt.Errorf("orientation: list relationships: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var (
				e           ListEntry
				isCurrent   int
				createdBy   sql.NullString
				withdrawnAt sql.NullInt64
				withdrawnBy sql.NullString
				projectID   sql.NullString
				projectDel  sql.NullInt64
			)
			if err := rows.Scan(
				&e.AgentID, &e.ProjectID, &e.Address, &isCurrent,
				&e.CreatedAt, &e.UpdatedAt, &createdBy,
				&withdrawnAt, &withdrawnBy,
				&projectID, &projectDel,
			); err != nil {
				return fmt.Errorf("orientation: scan relationship: %w", err)
			}
			e.IsCurrent = isCurrent == 1
			e.Live = !withdrawnAt.Valid
			e.CreatedBy = createdBy.String
			if withdrawnAt.Valid {
				v := withdrawnAt.Int64
				e.WithdrawnAt = &v
			}
			if withdrawnBy.Valid {
				v := withdrawnBy.String
				e.WithdrawnBy = &v
			}
			e.ProjectLive = projectID.Valid && projectID.String == e.ProjectID && !projectDel.Valid
			out = append(out, e)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("orientation: iterate relationships: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// validLabel mirrors the storage's label bound.
func validLabel(label string) bool {
	if len(label) == 0 || len(label) > internal.OrientationMaxAgentLabelBytes {
		return false
	}
	return strings.TrimSpace(label) != ""
}

// validAddress mirrors the storage's address bound.
func validAddress(address string) bool {
	if len(address) == 0 || len(address) > internal.OrientationMaxAddressBytes {
		return false
	}
	return strings.TrimSpace(address) != ""
}
