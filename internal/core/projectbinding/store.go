package projectbinding

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	internal "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/assignment"
)

var (
	// ErrNotAuthorised marks a write attempted without operator authority.
	ErrNotAuthorised = errors.New("projectbinding: operator authority required")
	// ErrInvalidDirectory marks an unusable project directory.
	ErrInvalidDirectory = errors.New("projectbinding: invalid project directory")
	// ErrInvalidProject marks a non-exact project id.
	ErrInvalidProject = errors.New("projectbinding: invalid project id")
	// ErrUnknownProject marks a project id that does not exist.
	ErrUnknownProject = errors.New("projectbinding: unknown project")
	// ErrWithdrawnProject marks a project that has been withdrawn.
	ErrWithdrawnProject = errors.New("projectbinding: withdrawn project")
	// ErrConflict marks a key already registered to another project.
	ErrConflict = errors.New("projectbinding: conflicting binding")
)

// ResolveStatus is the typed outcome of a binding lookup.
type ResolveStatus string

const (
	// ResolveBound means exactly one live project is registered.
	ResolveBound ResolveStatus = "bound"
	// ResolveUnbound means no live registration matches the identity.
	ResolveUnbound ResolveStatus = "unbound_workspace"
	// ResolveAmbiguous means matching registrations point at different
	// projects; the caller must select explicitly.
	ResolveAmbiguous ResolveStatus = "ambiguous_binding"
)

// Binding is one registration, live or withdrawn.
type Binding struct {
	ID          int64  `json:"id"`
	ProjectID   string `json:"project_id"`
	BindingKey  string `json:"binding_key"`
	Kind        string `json:"kind"`
	CreatedAt   int64  `json:"created_at"`
	CreatedBy   string `json:"created_by,omitempty"`
	WithdrawnAt *int64 `json:"withdrawn_at,omitempty"`
	WithdrawnBy string `json:"withdrawn_by,omitempty"`
}

// Resolved is a read-only binding lookup outcome. On ambiguity it
// carries every distinct candidate project id, never a chosen one.
type Resolved struct {
	Status     ResolveStatus `json:"status"`
	BindingKey string        `json:"binding_key,omitempty"`
	ProjectID  string        `json:"project_id,omitempty"`
	Candidates []string      `json:"candidates,omitempty"`
	Reason     string        `json:"reason,omitempty"`
}

// Store owns binding writes (operator-only) and lookups (read-only).
type Store struct {
	db  internal.CoreDB
	now func() int64
}

// NewStore builds a binding store over the shared substrate.
func NewStore(db internal.CoreDB) *Store {
	return &Store{db: db, now: time.Now().Unix}
}

// Bind registers dir to an existing live project. Re-registering the
// same key to the same project is idempotent. Moving a key to another
// project requires rebind=true; the old row is withdrawn in the same
// transaction so the change is explicit and visible.
func (s *Store) Bind(auth assignment.OperatorAuthority, projectID, dir string, rebind bool) (*Binding, bool, error) {
	if auth == nil {
		return nil, false, ErrNotAuthorised
	}
	if !internal.ValidOrientationProjectID(projectID) {
		return nil, false, fmt.Errorf("%w: %q", ErrInvalidProject, projectID)
	}
	id, err := BindingIdentity(dir)
	if err != nil {
		return nil, false, err
	}

	var out *Binding
	created := false
	err = s.db.WithTx(func(node internal.DBNode) error {
		live, err := projectLiveTx(node, projectID)
		if err != nil {
			return err
		}
		if !live {
			withdrawn, err := projectExistsTx(node, projectID)
			if err != nil {
				return err
			}
			if withdrawn {
				return fmt.Errorf("%w: %q", ErrWithdrawnProject, projectID)
			}
			return fmt.Errorf("%w: %q", ErrUnknownProject, projectID)
		}

		existing, err := bindingByKeyTx(node, id.Key)
		if err != nil {
			return err
		}
		if existing != nil {
			if existing.ProjectID == projectID {
				out = existing
				return nil
			}
			if !rebind {
				return fmt.Errorf("%w: %q is registered to %q; pass --rebind to move it explicitly", ErrConflict, id.Key, existing.ProjectID)
			}
			now := s.now()
			if _, err := node.ExecTracked(`
				UPDATE project_bindings
				   SET withdrawn_at = ?, withdrawn_by = ?
				 WHERE id = ? AND withdrawn_at IS NULL`,
				5, now, auth.Actor().Address, existing.ID,
			); err != nil {
				return fmt.Errorf("withdraw binding: %w", err)
			}
		}

		now := s.now()
		if _, err := node.ExecTracked(`
			INSERT INTO project_bindings (project_id, binding_key, kind, created_at, created_by)
			VALUES (?, ?, ?, ?, ?)`,
			5, projectID, id.Key, id.Kind, now, auth.Actor().Address,
		); err != nil {
			return fmt.Errorf("insert binding: %w", err)
		}

		// READ-BACK: an INSERT that returns nil does not prove persistence.
		row, err := bindingByKeyTx(node, id.Key)
		if err != nil {
			return err
		}
		if row == nil || row.ProjectID != projectID || row.WithdrawnAt != nil {
			return fmt.Errorf("projectbinding: binding %q was written but cannot be read back", id.Key)
		}
		out = row
		created = true
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return out, created, nil
}

// Unbind withdraws the exact live registration for dir. It is
// idempotent: an already-unbound key is not an error.
func (s *Store) Unbind(auth assignment.OperatorAuthority, dir string) (bool, error) {
	if auth == nil {
		return false, ErrNotAuthorised
	}
	id, err := BindingIdentity(dir)
	if err != nil {
		return false, err
	}
	withdrawn := false
	err = s.db.WithTx(func(node internal.DBNode) error {
		row, err := bindingByKeyTx(node, id.Key)
		if err != nil {
			return err
		}
		if row == nil {
			return nil
		}
		now := s.now()
		if _, err := node.ExecTracked(`
			UPDATE project_bindings
			   SET withdrawn_at = ?, withdrawn_by = ?
			 WHERE id = ? AND withdrawn_at IS NULL`,
			5, now, auth.Actor().Address, row.ID,
		); err != nil {
			return fmt.Errorf("withdraw binding: %w", err)
		}
		after, err := bindingByKeyTx(node, id.Key)
		if err != nil {
			return err
		}
		if after != nil {
			return fmt.Errorf("projectbinding: binding %q still live after withdrawal", id.Key)
		}
		withdrawn = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return withdrawn, nil
}

// List returns every registration, optionally filtered by project,
// newest first. Withdrawn rows are retained so a rebind is visible.
func (s *Store) List(projectID string) ([]Binding, error) {
	var out []Binding
	err := s.db.WithTx(func(node internal.DBNode) error {
		const query = `
			SELECT id, project_id, binding_key, kind, created_at, created_by, withdrawn_at, withdrawn_by
			  FROM project_bindings
			 ORDER BY id DESC`
		rows, err := node.QueryTracked(query)
		if err != nil {
			return fmt.Errorf("list bindings: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			b, err := scanBinding(rows)
			if err != nil {
				return err
			}
			if projectID == "" || b.ProjectID == projectID {
				out = append(out, *b)
			}
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("list bindings rows: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []Binding{}
	}
	return out, nil
}

// Resolve is a READ-ONLY lookup. It supplies a project id to the caller;
// it never creates a project, an orientation or a mailbox.
func (s *Store) Resolve(dir string) (*Resolved, error) {
	id, err := BindingIdentity(dir)
	if err != nil {
		return nil, err
	}
	return resolveKeys(s.db, CandidateKeys(id))
}

func resolveKeys(db internal.OrientationDB, keys []string) (*Resolved, error) {
	var out *Resolved
	err := db.WithTx(func(node internal.DBNode) error {
		ids, err := bindingProjectsTx(node, keys)
		if err != nil {
			return err
		}
		switch len(ids) {
		case 0:
			out = &Resolved{
				Status:     ResolveUnbound,
				BindingKey: keys[0],
				Reason:     "no operator-registered binding matches this project directory",
			}
		case 1:
			out = &Resolved{Status: ResolveBound, BindingKey: keys[0], ProjectID: ids[0]}
		default:
			out = &Resolved{
				Status:     ResolveAmbiguous,
				BindingKey: keys[0],
				Candidates: ids,
				Reason:     "several registered bindings match this directory; select a project explicitly",
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func bindingProjectsTx(node internal.DBNode, keys []string) ([]string, error) {
	seen := map[string]bool{}
	ids := []string{}
	for _, key := range keys {
		found, err := bindingProjectsForKey(node, key)
		if err != nil {
			return nil, err
		}
		for _, id := range found {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	return ids, nil
}

// bindingProjectsForKey uses a defer in a bounded helper so every query
// is closed on every return path, including early errors.
func bindingProjectsForKey(node internal.DBNode, key string) ([]string, error) {
	const query = `
		SELECT project_id FROM project_bindings
		 WHERE binding_key = ? AND withdrawn_at IS NULL`
	rows, err := node.QueryTracked(query, key)
	if err != nil {
		return nil, fmt.Errorf("lookup binding %q: %w", key, err)
	}
	defer rows.Close()

	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan binding: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("binding rows: %w", err)
	}
	return ids, nil
}

func bindingByKeyTx(node internal.DBNode, key string) (*Binding, error) {
	const query = `
		SELECT id, project_id, binding_key, kind, created_at, created_by, withdrawn_at, withdrawn_by
		  FROM project_bindings WHERE binding_key = ? AND withdrawn_at IS NULL`
	row := node.QueryRowTracked(query, key)
	b, err := scanBinding(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read binding %q: %w", key, err)
	}
	return b, nil
}

type bindingScanner interface {
	Scan(dest ...interface{}) error
}

func scanBinding(row bindingScanner) (*Binding, error) {
	var b Binding
	var createdBy, withdrawnBy sql.NullString
	var withdrawnAt sql.NullInt64
	if err := row.Scan(&b.ID, &b.ProjectID, &b.BindingKey, &b.Kind, &b.CreatedAt,
		&createdBy, &withdrawnAt, &withdrawnBy); err != nil {
		return nil, err
	}
	b.CreatedBy = createdBy.String
	b.WithdrawnBy = withdrawnBy.String
	if withdrawnAt.Valid {
		v := withdrawnAt.Int64
		b.WithdrawnAt = &v
	}
	return &b, nil
}

func projectLiveTx(node internal.DBNode, id string) (bool, error) {
	const query = `SELECT 1 FROM projects WHERE id = ? AND deleted_at IS NULL`
	var one int
	err := node.QueryRowTracked(query, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check project %q: %w", id, err)
	}
	return true, nil
}

func projectExistsTx(node internal.DBNode, id string) (bool, error) {
	const query = `SELECT 1 FROM projects WHERE id = ?`
	var one int
	err := node.QueryRowTracked(query, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check project history %q: %w", id, err)
	}
	return true, nil
}

// formatCandidates is used by the orientation helper's refusal reason.
func formatCandidates(ids []string) string {
	return strings.Join(ids, ", ")
}
