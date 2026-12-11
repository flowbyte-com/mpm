package cohort0031

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"
	"sync"

	"github.com/flowbyte-com/mpm/cohortsql"
)

type cell struct {
	T string `json:"t"`
	V any    `json:"v"`
}

func encodeValue(v any) cell {
	switch x := v.(type) {
	case nil:
		return cell{T: "n"}
	case bool:
		return cell{T: "b", V: x}
	case int64:
		return cell{T: "i", V: x}
	case float64:
		return cell{T: "r", V: x}
	case string:
		return cell{T: "s", V: x}
	case []byte:
		return cell{T: "x", V: base64.StdEncoding.EncodeToString(x)}
	default:
		b, _ := json.Marshal(v)
		return cell{T: "s", V: string(b)}
	}
}

func encodeRow(vals []any) []cell {
	out := make([]cell, len(vals))
	for i, v := range vals {
		out[i] = encodeValue(v)
	}
	return out
}

func encodeRows(rows [][]any) [][]cell {
	out := make([][]cell, 0, len(rows))
	for _, r := range rows {
		out = append(out, encodeRow(r))
	}
	return out
}

// mergeDependencyRows adds generic exact-ID reference rows to a category that
// may already contain explicitly extracted owned rows. Explicit rows are never
// discarded; identical encoded rows are collapsed so the result is
// deterministic regardless of discovery order.
func mergeDependencyRows(existing json.RawMessage, extra [][]cell) json.RawMessage {
	all := make([][]cell, 0)
	if len(existing) > 0 {
		if err := json.Unmarshal(existing, &all); err != nil {
			all = nil
		}
	}
	seen := make(map[string]bool, len(all)+len(extra))
	for _, r := range all {
		b, _ := json.Marshal(r)
		seen[string(b)] = true
	}
	for _, r := range extra {
		b, _ := json.Marshal(r)
		if !seen[string(b)] {
			seen[string(b)] = true
			all = append(all, r)
		}
	}
	b, _ := json.Marshal(all)
	return b
}

// ftsRowsForID is the independent rowid-based oracle for the approved owned
// memories_fts dependency. It does not use the generic exact-ID scan.
func ftsRowsForID(ctx context.Context, q cohortsql.Querier, id string) ([][]cell, error) {
	rows, err := cohortsql.RowsWhereCtx(ctx, q, "memories_fts",
		"rowid=(SELECT rowid FROM memories WHERE id=?)", id)
	if err != nil {
		return nil, err
	}
	return encodeRows(rows), nil
}

func hashJSON(v any) string {
	b, _ := json.Marshal(v)
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// MemoryFingerprint is a type-preserving fingerprint of every column of a
// memories row. NULL, integer, real, text and byte/blob values are distinct.
func MemoryFingerprint(db *sql.DB, id string) (string, error) {
	rows, err := cohortsql.RowsWhere(db, "memories", "id=?", id)
	if err != nil {
		return "", err
	}
	if len(rows) != 1 {
		return "", ErrAuthority
	}
	return hashJSON(encodeRow(rows[0])), nil
}

// DependencyCategory describes one reviewed dependency mapping row.
type DependencyCategory struct {
	Table     string
	Predicate string
	Args      int
}

// OwnedDependencies is the authoritative owned-reference mapping.
var OwnedDependencies = []DependencyCategory{
	{Table: "evidence", Predicate: "artifact_type='memory' AND artifact_id=?", Args: 1},
	{Table: "memory_revisions", Predicate: "memory_id=?", Args: 1},
	{Table: "artifact_provenance", Predicate: "artifact_type='memory' AND artifact_id=?", Args: 1},
	{Table: "retrieval_metadata", Predicate: "node_type='memories' AND node_id=?", Args: 1},
	{Table: "memory_settling_baselines", Predicate: "memory_id=?", Args: 1},
	{Table: "memory_reviews", Predicate: "memory_id=?", Args: 1},
	{Table: "skill_packages", Predicate: "skill_id=?", Args: 1},
	{Table: "capabilities", Predicate: "author_theory_id=?", Args: 1},
	{Table: "epistemic_provenance", Predicate: "source_id=? OR downstream_id=?", Args: 2},
	{Table: "topic_memberships", Predicate: "memory_id=?", Args: 1},
	{Table: "confidence_history", Predicate: "artifact_id=?", Args: 1},
}

// LogicalDependencies are full-row references found by exact-ID tokens in
// structured and known free-text fields.
var LogicalDependencies = []DependencyCategory{
	{Table: "lesson_proposals", Predicate: "source_ids LIKE ? OR content LIKE ? OR tags LIKE ?", Args: 3},
	{Table: "lessons_base", Predicate: "content LIKE ?", Args: 1},
}

// ReferenceBearingTables are non-owned tables in which an exact cohort-ID
// token is an established logical reference.
var ReferenceBearingTables = []string{
	"session_handoffs", "ephemeral_scratchpad", "pigeonhole_messages", "scheduled_wakes",
	"system_audit_log", "tool_invocations", "works", "work_events", "reference_docs",
	"reference_chunks", "reference_interactions", "agent_orientations", "agent_task_events",
	"agent_task_supersessions", "continuity_threads", "continuity_checkpoints",
	"epistemic_cascade_outbox", "blobs", "synth_runs", "drill_runs", "projects",
}

// AcceptedTables is the dynamically enumerated supported schema allowlist.
var AcceptedTables = []string{
	"admission_log", "agent_orientations", "agent_task_events", "agent_task_sessions", "agent_task_supersessions", "agent_tasks", "artifact_provenance", "audit_cluster_proposals", "blobs", "capabilities", "capability_dependencies", "capability_events", "capability_invocations", "confidence_history", "continuity_checkpoints", "continuity_threads", "drill_runs", "embedding_migration_log", "ephemeral_scratchpad", "epistemic_cascade_outbox", "epistemic_provenance", "evidence", "external_db_cursors", "lesson_proposals", "lessons_base", "lessons_fts", "lessons_fts_config", "lessons_fts_content", "lessons_fts_data", "lessons_fts_docsize", "lessons_fts_idx", "lifecycle_events", "memories", "memories_fts", "memories_fts_config", "memories_fts_content", "memories_fts_data", "memories_fts_docsize", "memories_fts_idx", "memory_reviews", "memory_revisions", "memory_settling_baselines", "pigeonhole_messages", "project_names", "projects", "raw_memories", "reference_chunks", "reference_chunks_fts", "reference_chunks_fts_config", "reference_chunks_fts_content", "reference_chunks_fts_data", "reference_chunks_fts_docsize", "reference_chunks_fts_idx", "reference_docs", "reference_interactions", "references_fts", "references_fts_config", "references_fts_content", "references_fts_data", "references_fts_docsize", "references_fts_idx", "retrieval_metadata", "scheduled_tasks", "scheduled_wakes", "scheduled_wakes_fts", "scheduled_wakes_fts_config", "scheduled_wakes_fts_content", "scheduled_wakes_fts_data", "scheduled_wakes_fts_docsize", "scheduled_wakes_fts_idx", "schema_migrations", "session_handoffs", "sessions", "sessions_fts", "sessions_fts_config", "sessions_fts_content", "sessions_fts_data", "sessions_fts_docsize", "sessions_fts_idx", "skill_package_blobs", "skill_package_files", "skill_packages", "synth_runs", "system_audit_log", "system_config", "tool_invocations", "topic_memberships", "topics", "topics_fts", "topics_fts_config", "topics_fts_content", "topics_fts_data", "topics_fts_docsize", "topics_fts_idx", "vector_assignments", "vector_clusters", "work_events", "work_purge_audit", "works",
}

// EnumerateTables enumerates the actual schema dynamically and reports any
// table outside the accepted allowlist. Unknown categories fail closed.
func EnumerateTables(db *sql.DB) ([]string, error) {
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		found = append(found, name)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	accepted := map[string]bool{}
	for _, t := range AcceptedTables {
		accepted[t] = true
	}
	for _, t := range found {
		if !accepted[t] {
			return nil, &UnexpectedCategoryError{Table: t}
		}
	}
	return found, nil
}

type UnexpectedCategoryError struct{ Table string }

func (e *UnexpectedCategoryError) Error() string {
	return "cohort0031: unexpected schema category: " + e.Table
}

func exactIDValue(v any, id string) bool {
	switch x := v.(type) {
	case string:
		return strings.Contains(x, id)
	case []byte:
		return strings.Contains(string(x), id)
	}
	return false
}

// excludedFromGenericFTS says whether a table must not be merged by the
// generic exact-ID scan. memories_fts is owned strictly by rowid; an exact-ID
// match in its content is a shared reference discovered by SharedReference.
func excludedFromGenericFTS(table string) bool {
	return table == "memories_fts"
}

// DependencyFingerprint hashes full rows for owned and logical categories and
// exact-ID references in known reference-bearing tables.
func DependencyFingerprint(db *sql.DB, id string) (string, error) {
	if _, err := EnumerateTables(db); err != nil {
		return "", err
	}
	cats := map[string]json.RawMessage{}
	for _, d := range OwnedDependencies {
		args := make([]any, d.Args)
		for i := range args {
			args[i] = id
		}
		rows, err := cohortsql.RowsWhere(db, d.Table, d.Predicate, args...)
		if err != nil {
			return "", err
		}
		list := make([]any, 0, len(rows))
		for _, r := range rows {
			list = append(list, encodeRow(r))
		}
		b, _ := json.Marshal(list)
		cats[d.Table] = b
	}
	fts, err := cohortsql.RowsWhere(db, "memories_fts", "rowid=(SELECT rowid FROM memories WHERE id=?)", id)
	if err != nil {
		return "", err
	}
	ftsList := make([]any, 0, len(fts))
	for _, r := range fts {
		ftsList = append(ftsList, encodeRow(r))
	}
	ftsJSON, _ := json.Marshal(ftsList)
	cats["memories_fts"] = ftsJSON

	pat := "%" + id + "%"
	for _, d := range LogicalDependencies {
		rows, err := cohortsql.RowsWhere(db, d.Table, d.Predicate, pat, pat, pat)
		if err != nil {
			return "", err
		}
		list := make([]any, 0, len(rows))
		for _, r := range rows {
			list = append(list, encodeRow(r))
		}
		b, _ := json.Marshal(list)
		cats[d.Table] = b
	}
	for _, t := range AcceptedTables {
		if excludedFromGenericFTS(t) {
			continue
		}
		rows, err := cohortsql.AllRows(db, t)
		if err != nil {
			return "", err
		}
		list := make([][]cell, 0)
		for _, r := range rows {
			for _, v := range r {
				if exactIDValue(v, id) {
					list = append(list, encodeRow(r))
					break
				}
			}
		}
		cats[t] = mergeDependencyRows(cats[t], list)
	}
	keys := make([]string, 0, len(cats))
	for k := range cats {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	ordered := map[string]json.RawMessage{}
	for _, k := range keys {
		ordered[k] = cats[k]
	}
	return hashJSON(ordered), nil
}

var referenceRowCache sync.Map

func referenceRows(ctx context.Context, q cohortsql.Querier, table string) ([][]any, error) {
	if cached, ok := referenceRowCache.Load(table); ok {
		return cached.([][]any), nil
	}
	predicate := "1=1"
	if table == "system_config" {
		predicate = "key NOT LIKE 'cohort.approval.%'"
	}
	rows, err := cohortsql.RowsWhereCtx(ctx, q, table, predicate)
	if err != nil {
		return nil, err
	}
	referenceRowCache.Store(table, rows)
	return rows, nil
}

// DependencyFingerprintCtx is the transaction-aware dependency fingerprint.
func DependencyFingerprintCtx(ctx context.Context, q cohortsql.Querier, id string) (string, error) {
	cats := map[string]json.RawMessage{}
	for _, d := range OwnedDependencies {
		args := make([]any, d.Args)
		for i := range args {
			args[i] = id
		}
		rows, err := cohortsql.RowsWhereCtx(ctx, q, d.Table, d.Predicate, args...)
		if err != nil {
			return "", err
		}
		list := make([]any, 0, len(rows))
		for _, r := range rows {
			list = append(list, encodeRow(r))
		}
		b, _ := json.Marshal(list)
		cats[d.Table] = b
	}
	fts, err := cohortsql.RowsWhereCtx(ctx, q, "memories_fts", "rowid=(SELECT rowid FROM memories WHERE id=?)", id)
	if err != nil {
		return "", err
	}
	list := make([]any, 0, len(fts))
	for _, r := range fts {
		list = append(list, encodeRow(r))
	}
	ftsJSON, _ := json.Marshal(list)
	cats["memories_fts"] = ftsJSON
	pat := "%" + id + "%"
	for _, d := range LogicalDependencies {
		rows, err := cohortsql.RowsWhereCtx(ctx, q, d.Table, d.Predicate, pat, pat, pat)
		if err != nil {
			return "", err
		}
		l := make([]any, 0, len(rows))
		for _, r := range rows {
			l = append(l, encodeRow(r))
		}
		b, _ := json.Marshal(l)
		cats[d.Table] = b
	}
	for _, t := range AcceptedTables {
		if excludedFromGenericFTS(t) {
			continue
		}
		rows, err := referenceRows(ctx, q, t)
		if err != nil {
			return "", err
		}
		l := make([][]cell, 0)
		for _, r := range rows {
			for _, v := range r {
				if exactIDValue(v, id) {
					l = append(l, encodeRow(r))
					break
				}
			}
		}
		cats[t] = mergeDependencyRows(cats[t], l)
	}
	keys := make([]string, 0, len(cats))
	for k := range cats {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	ordered := map[string]json.RawMessage{}
	for _, k := range keys {
		ordered[k] = cats[k]
	}
	return hashJSON(ordered), nil
}

// ownedRow reports whether a row is demonstrably owned by the candidate
// under the approved DEPENDENCY-MAPPING.md. All other rows remain subject to
// shared-reference discovery.
func ownedRow(table string, cols []string, vals []any, id string) bool {
	idx := map[string]int{}
	for i, c := range cols {
		idx[c] = i
	}
	str := func(column string) string {
		i, ok := idx[column]
		if !ok || i >= len(vals) {
			return ""
		}
		v, _ := vals[i].(string)
		return v
	}
	switch table {
	case "memories":
		return str("id") == id
	case "evidence":
		return str("artifact_type") == "memory" && str("artifact_id") == id
	case "memory_revisions":
		return str("memory_id") == id
	case "artifact_provenance":
		return str("artifact_type") == "memory" && str("artifact_id") == id
	case "retrieval_metadata":
		return str("node_type") == "memories" && str("node_id") == id
	case "memory_settling_baselines":
		return str("memory_id") == id
	case "memories_fts":
		// rowid is not projected by SELECT * on the virtual table; treat any
		// exact-ID row as shared rather than assuming ownership.
		return false
	}
	return false
}

// SharedReference scans every accepted table for an exact cohort-ID reference
// that is not demonstrably owned by the candidate. Only specifically
// authorised cohort.approval.* administrative records are excluded.
// ftsSharedReference examines FTS rows by physical rowid. Only the row whose
// rowid joins to the candidate memory is owned; every other row, including a
// byte-identical duplicate, is a shared reference. Value equality is never
// used to decide FTS ownership.
func ftsSharedReference(ctx context.Context, q cohortsql.Querier, id string) (bool, error) {
	candidateRowID := int64(-1)
	ridRows, err := q.QueryContext(ctx, `SELECT rowid FROM memories WHERE id=?`, id)
	if err != nil {
		return false, err
	}
	if ridRows.Next() {
		if err := ridRows.Scan(&candidateRowID); err != nil {
			ridRows.Close()
			return false, err
		}
	}
	ridRows.Close()

	rows, err := q.QueryContext(ctx, `SELECT rowid, content, collection, session_id, tags FROM memories_fts`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var rid int64
		var content, collection, sessionID, tags any
		if err := rows.Scan(&rid, &content, &collection, &sessionID, &tags); err != nil {
			return false, err
		}
		if rid == candidateRowID {
			continue
		}
		for _, v := range []any{content, collection, sessionID, tags} {
			if exactIDValue(v, id) {
				return true, nil
			}
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return false, nil
}

func SharedReference(ctx context.Context, q cohortsql.Querier, id string) (bool, error) {
	for _, table := range AcceptedTables {
		// FTS implementation tables duplicate the virtual table's rows in
		// storage form (blobs, doc sizes, blocks). The authoritative row
		// values and their shared references are examined on memories_fts.
		if strings.HasPrefix(table, "memories_fts_") {
			continue
		}
		if table == "memories_fts" {
			shared, err := ftsSharedReference(ctx, q, id)
			if err != nil {
				return false, err
			}
			if shared {
				return true, nil
			}
			continue
		}
		rows, err := referenceRows(ctx, q, table)
		if err != nil {
			return false, err
		}
		cols, err := cohortsql.TableColumns(ctx, q, table)
		if err != nil {
			return false, err
		}
		for _, row := range rows {
			if ownedRow(table, cols, row, id) {
				continue
			}
			for _, v := range row {
				if exactIDValue(v, id) {
					return true, nil
				}
			}
		}
	}
	return false, nil
}
