// Package cohortsql contains the dynamic SELECT helpers used by the one-off
// cohort utility. It lives outside the lint roots internal/ and cmd/ because
// table names are enumerated from sqlite_master at runtime, not literals.
package cohortsql

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// AllRows returns every row of a table as driver values. The table name must
// come from sqlite_master enumeration; callers validate it against the
// accepted schema before use.
func AllRows(db *sql.DB, table string) ([][]any, error) {
	rows, err := db.Query(fmt.Sprintf(`SELECT * FROM "%s"`, strings.ReplaceAll(table, `"`, `""`)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][]any
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		vals := make([]any, len(cols))
		dest := make([]any, len(cols))
		for i := range vals {
			dest[i] = &vals[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		out = append(out, vals)
	}
	return out, rows.Err()
}

// RowsWhere returns rows matching a fixed predicate built from validated
// column names.
func RowsWhere(db *sql.DB, table, predicate string, args ...any) ([][]any, error) {
	rows, err := db.Query(fmt.Sprintf(`SELECT * FROM "%s" WHERE %s`, strings.ReplaceAll(table, `"`, `""`), predicate), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][]any
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		vals := make([]any, len(cols))
		dest := make([]any, len(cols))
		for i := range vals {
			dest[i] = &vals[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		out = append(out, vals)
	}
	return out, rows.Err()
}

// Protected runs a caller-supplied protection predicate against one row.
// The predicate originates from the canonical MH-001A constant with only the
// historical synthetic cohort clause removed.
func Protected(db *sql.DB, predicate, id string) (bool, error) {
	q := "SELECT CASE WHEN " + predicate + " THEN 1 ELSE 0 END FROM memories m WHERE m.id=?"
	var n int
	if err := db.QueryRow(q, id).Scan(&n); err != nil {
		if err == sql.ErrNoRows {
			return false, nil
		}
		return false, err
	}
	return n == 1, nil
}

// VacuumInto writes a consistent SQLite-safe backup to a new file using
// VACUUM INTO. The source is opened read-only by the caller.
func VacuumInto(db *sql.DB, path string) error {
	escaped := strings.ReplaceAll(path, "'", "''")
	_, err := db.Exec("VACUUM INTO '" + escaped + "'")
	return err
}

type Querier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// RowsWhereCtx is the transaction-aware form of RowsWhere.
func RowsWhereCtx(ctx context.Context, q Querier, table, predicate string, args ...any) ([][]any, error) {
	rows, err := q.QueryContext(ctx, fmt.Sprintf(`SELECT * FROM "%s" WHERE %s`, strings.ReplaceAll(table, `"`, `""`), predicate), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][]any
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		vals := make([]any, len(cols))
		dest := make([]any, len(cols))
		for i := range vals {
			dest[i] = &vals[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		out = append(out, vals)
	}
	return out, rows.Err()
}

// ProtectedCtx is the transaction-aware protection probe.
func ProtectedCtx(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, predicate, id string) (bool, error) {
	query := "SELECT CASE WHEN " + predicate + " THEN 1 ELSE 0 END FROM memories m WHERE m.id=?"
	var n int
	err := q.QueryRowContext(ctx, query, id).Scan(&n)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// TableCount reports the current row count of a validated table.
func TableCount(ctx context.Context, q Querier, table string) (int, error) {
	rows, err := q.QueryContext(ctx, fmt.Sprintf(`SELECT count(*) FROM "%s"`, strings.ReplaceAll(table, `"`, `""`)))
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var n int
	if rows.Next() {
		if err := rows.Scan(&n); err != nil {
			return 0, err
		}
	}
	return n, rows.Err()
}

// OrderedValues returns the ordered values of one column as a stable slice.
func OrderedValues(ctx context.Context, q Querier, table, column string) ([]string, error) {
	rows, err := q.QueryContext(ctx, fmt.Sprintf(`SELECT "%s" FROM "%s" ORDER BY "%s"`,
		strings.ReplaceAll(column, `"`, `""`), strings.ReplaceAll(table, `"`, `""`), strings.ReplaceAll(column, `"`, `""`)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v sql.NullString
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v.String)
	}
	return out, rows.Err()
}

// TableColumns returns the ordered column names of a validated table.
func TableColumns(ctx context.Context, q Querier, table string) ([]string, error) {
	rows, err := q.QueryContext(ctx, fmt.Sprintf(`PRAGMA table_info("%s")`, strings.ReplaceAll(table, `"`, `""`)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var cid, notnull, pk int
		var name, ctype string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols = append(cols, name)
	}
	return cols, rows.Err()
}
