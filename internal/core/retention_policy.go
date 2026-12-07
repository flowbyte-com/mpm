package internal

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// RetentionPolicyVersion is the policy identifier bound into reviewed
// maintenance manifests. It must change when any eligibility predicate in
// this file changes.
const RetentionPolicyVersion = "mh001a-r003"

const (
	// MaintenanceLastWeightAgeingAtKey is the persisted watermark for the
	// seven-day stability-tier ageing step.
	MaintenanceLastWeightAgeingAtKey = "maintenance.last_weight_ageing_at"
	// MaintenanceApprovalPrefix is the system_config key prefix for
	// reviewed-candidate approvals. The suffix is the manifest digest.
	MaintenanceApprovalPrefix = "maintenance.approval."
	// SyntheticQuarantineTag marks the accepted synthetic cohort.
	SyntheticQuarantineTag = "stress-test-day5"
	// AccessPreferenceWindowDays is the approved aggregate reuse window.
	AccessPreferenceWindowDays = 90
	// AgeingIntervalDays is the approved stability-tier step interval.
	AgeingIntervalDays = 7
)

// ProtectedFromAutoPruneM is the literal protection predicate for the
// canonical memories alias `m`. It is a constant so every SQL call site
// remains statically classified by mpm-lint.
const ProtectedFromAutoPruneM = `(
		m.collection <> 'memories'
		OR COALESCE(m.is_prime_directive, 0) = 1
		OR COALESCE(m.is_long_term, 0) = 1
		OR m.weight >= 10
		OR (COALESCE(json_valid(m.metadata), 0) = 1 AND COALESCE(json_extract(m.metadata, '$.status'), '') IN ('challenged', 'proven', 'disproven'))
		OR (COALESCE(json_valid(m.metadata), 0) = 1 AND (
			COALESCE(json_extract(m.metadata, '$.superseded'), 0) = 1 OR
			COALESCE(json_extract(m.metadata, '$.invalidated'), 0) = 1))
		OR (COALESCE(json_valid(m.metadata), 0) = 1 AND COALESCE(json_extract(m.metadata, '$.retention'), '') = 'protected')
		OR COALESCE(m.synthetic, 0) = 1
		OR COALESCE(m.tags, '') LIKE '%stress-test-day5%'
		OR COALESCE(m.last_accessed_at, 0) > 0
		OR COALESCE(m.reinforcement_count, 0) > 0
		OR (EXISTS (SELECT 1 FROM sqlite_master WHERE type='table' AND name='retrieval_metadata') AND EXISTS (
			SELECT 1 FROM retrieval_metadata rm
			WHERE rm.node_id = m.id AND (
				COALESCE(rm.success_count, 0) > 0 OR
				(COALESCE(rm.reuse_count, 0) >= 2 AND
				 COALESCE(rm.last_retrieved_at, 0) >= CAST(strftime('%s','now','-90 days') AS INTEGER))
			))
		)
	)`

// ReviewKeepProtectionM is the review-keep clause for alias m.
const ReviewKeepProtectionM = ` OR EXISTS (SELECT 1 FROM memory_reviews rv WHERE rv.memory_id = m.id AND rv.decision = 'keep')`

// AgeingEligibleM is the literal ageing predicate for alias m.
const AgeingEligibleM = `m.deleted_at IS NULL
		AND m.collection = 'memories'
		AND typeof(m.weight) IN ('integer','real')
		AND m.weight > 1.0 AND m.weight < 10.0
		AND NOT ` + ProtectedFromAutoPruneM

// IsGenericRetentionEligibleCollection implements deny-by-default collection
// eligibility: only the ordinary memory collection may be selected by
// generic policy retention. Session, curated and domain collections are not.
func IsGenericRetentionEligibleCollection(collection string) bool {
	return collection == "memories"
}

// ProtectedFromAutoPruneSQL returns a SQL boolean expression for alias a.
// It is the single source of the mandatory protection predicate and must be
// reused by every generic retention/ageing mutation boundary.
func ProtectedFromAutoPruneSQL(a string) string {
	return fmt.Sprintf(`(
		%[1]s.collection <> 'memories'
		OR COALESCE(%[1]s.is_prime_directive, 0) = 1
		OR COALESCE(%[1]s.is_long_term, 0) = 1
		OR %[1]s.weight >= 10
		OR (COALESCE(json_valid(%[1]s.metadata), 0) = 1 AND COALESCE(json_extract(%[1]s.metadata, '$.status'), '') IN ('challenged', 'proven', 'disproven'))
		OR (COALESCE(json_valid(%[1]s.metadata), 0) = 1 AND (
			COALESCE(json_extract(%[1]s.metadata, '$.superseded'), 0) = 1 OR
			COALESCE(json_extract(%[1]s.metadata, '$.invalidated'), 0) = 1))
		OR (COALESCE(json_valid(%[1]s.metadata), 0) = 1 AND COALESCE(json_extract(%[1]s.metadata, '$.retention'), '') = 'protected')
		OR COALESCE(%[1]s.synthetic, 0) = 1
		OR COALESCE(%[1]s.tags, '') LIKE '%%`+SyntheticQuarantineTag+`%%'
		OR COALESCE(%[1]s.last_accessed_at, 0) > 0
		OR COALESCE(%[1]s.reinforcement_count, 0) > 0
		OR (EXISTS (SELECT 1 FROM sqlite_master WHERE type='table' AND name='retrieval_metadata') AND EXISTS (
			SELECT 1 FROM retrieval_metadata rm
			WHERE rm.node_id = %[1]s.id AND (
				COALESCE(rm.success_count, 0) > 0 OR
				(COALESCE(rm.reuse_count, 0) >= 2 AND
				 COALESCE(rm.last_retrieved_at, 0) >= CAST(strftime('%%s','now','-`+fmt.Sprint(AccessPreferenceWindowDays)+` days') AS INTEGER))
			))
		)
	)`, a)
}

// GenericRetentionEligibleSQL returns the full eligibility predicate for
// ordinary-memory policy retention. approvedOnly restricts the candidate set
// to explicitly approved ids when true.
func GenericRetentionEligibleSQL(a string, approvedOnly bool) string {
	if a == "m" {
		predicate := ProtectedWithKeepM
		base := `m.deleted_at IS NULL
		AND m.collection = 'memories'
		AND NOT ` + predicate
		if approvedOnly {
			base += ` AND EXISTS (SELECT 1 FROM mh001a_approved_ids ap WHERE ap.id = m.id)`
		}
		return base
	}
	base := fmt.Sprintf(`%s.deleted_at IS NULL
		AND %s.collection = 'memories'
		AND NOT (%s OR EXISTS (SELECT 1 FROM memory_reviews rv WHERE rv.memory_id = %s.id AND rv.decision = 'keep'))`, a, a, ProtectedFromAutoPruneSQL(a), a)
	if approvedOnly {
		base += fmt.Sprintf(` AND EXISTS (SELECT 1 FROM mh001a_approved_ids ap WHERE ap.id = %s.id)`, a)
	}
	return base
}

// AgeingEligibleForDBM returns the ageing predicate appropriate to the
// database's schema: review-keep protection applies only when the review
// table exists.
func AgeingEligibleForDBM(q interface {
	QueryRow(string, ...interface{}) *sql.Row
}) string {
	if HasTable(q, "memory_reviews") {
		return AgeingEligibleWithKeepM
	}
	return AgeingEligibleM
}

// AgeingEligibleSQL returns the SQL predicate for stability-tier ageing.
// Weight representation is retained; malformed and non-finite values are
// excluded by the typeof and comparison guards.
func AgeingEligibleSQL(a string) string {
	if a == "m" {
		return AgeingEligibleWithKeepM
	}
	return fmt.Sprintf(`%s.deleted_at IS NULL
		AND %s.collection = 'memories'
		AND typeof(%s.weight) IN ('integer','real')
		AND %s.weight > 1.0 AND %s.weight < 10.0
		AND NOT (%s OR EXISTS (SELECT 1 FROM memory_reviews rv WHERE rv.memory_id = %s.id AND rv.decision = 'keep'))`, a, a, a, a, a, ProtectedFromAutoPruneSQL(a), a)
}

// ProtectedWithKeepM is the grouped protection expression including the
// operator review-keep protection. Outer eligibility must use
// NOT (ProtectedWithKeepM), never NOT (mandatory) OR keep.
const ProtectedWithKeepM = `(` + ProtectedFromAutoPruneM + ReviewKeepProtectionM + `)`

// AgeingEligibleWithKeepM is the ageing predicate with review-keep protection.
const AgeingEligibleWithKeepM = `m.deleted_at IS NULL
		AND m.collection = 'memories'
		AND typeof(m.weight) IN ('integer','real')
		AND m.weight > 1.0 AND m.weight < 10.0
		AND NOT ` + ProtectedWithKeepM

// ProtectionForDBM returns the grouped protection expression for alias m,
// including review-keep protection only when that table exists.
func ProtectionForDBM(q interface {
	QueryRow(string, ...interface{}) *sql.Row
}) string {
	if HasTable(q, "memory_reviews") {
		return ProtectedWithKeepM
	}
	return ProtectedFromAutoPruneM
}

// GenericHardDeleteEligibleM selects previously soft-deleted ordinary rows
// that pass mandatory protection, for approved hard-delete manifests.
const GenericHardDeleteEligibleM = `m.deleted_at IS NOT NULL
		AND m.collection = 'memories'
		AND NOT ` + ProtectedWithKeepM

// approvedIDClause restricts a candidate subquery to reviewed ids when a
// non-empty approval is supplied.
func approvedIDClause(ids []string) (string, []interface{}) {
	if len(ids) == 0 {
		return "", nil
	}
	parts := make([]string, len(ids))
	args := make([]interface{}, len(ids))
	for i, id := range ids {
		parts[i] = "?"
		args[i] = id
	}
	return " AND m.id IN (" + strings.Join(parts, ",") + ")", args
}

// IsGenericRetentionProtected reports whether a specific memory id is
// protected from generic delete/shred/prune paths.
func IsGenericRetentionProtected(q interface {
	QueryRow(string, ...interface{}) *sql.Row
}, id string) (bool, error) {
	var protected int
	err := q.QueryRow(`SELECT CASE WHEN `+ProtectedFromAutoPruneM+` THEN 1 ELSE 0 END
		FROM memories m WHERE m.id = ?`, id).Scan(&protected)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("retention protection probe: %w", err)
	}
	if protected == 1 {
		return true, nil
	}
	if HasTable(q, "memory_reviews") {
		var keep int
		err := q.QueryRow(`SELECT count(*) FROM memory_reviews WHERE memory_id=? AND decision='keep'`, id).Scan(&keep)
		if err == nil && keep > 0 {
			return true, nil
		}
	}
	return false, nil
}

// DomainProtectedCollections are collections whose rows must never be
// deleted through a generic memory route.
var ErrRequiresReviewedCandidates = errors.New("requires_reviewed_candidates")

var DomainProtectedCollections = []string{"decisions", "theories", "skills", "directives"}

func collectionInList(collection string, list []string) bool {
	for _, c := range list {
		if strings.EqualFold(collection, c) {
			return true
		}
	}
	return false
}

// IsDomainProtectedCollection reports whether a collection is governed by a
// separate domain lifecycle rather than generic memory deletion.
func IsDomainProtectedCollection(collection string) bool {
	return collectionInList(collection, DomainProtectedCollections) || !IsGenericRetentionEligibleCollection(collection)
}

// HasTable reports whether a named table exists in the connected database.
func HasTable(q interface {
	QueryRow(string, ...interface{}) *sql.Row
}, name string) bool {
	var n int
	err := q.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n)
	if err != nil {
		return false
	}
	return n > 0
}

// ProtectedFromAutoPruneForDB includes review-keep protection only when the
// memory_reviews table exists in this database.
func ProtectedFromAutoPruneForDB(q interface {
	QueryRow(string, ...interface{}) *sql.Row
}, a string) string {
	clause := ProtectedFromAutoPruneSQL(a)
	if HasTable(q, "memory_reviews") {
		clause += ReviewKeepProtectionSQL(a)
	}
	return clause
}

// ReviewKeepProtectionSQL returns the operator-review protection clause.
// Callers append it only when the memory_reviews table exists.
func ReviewKeepProtectionSQL(a string) string {
	return fmt.Sprintf(` OR EXISTS (SELECT 1 FROM memory_reviews rv WHERE rv.memory_id = %s.id AND rv.decision = 'keep')`, a)
}
