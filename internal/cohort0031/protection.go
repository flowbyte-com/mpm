package cohort0031

import (
	"database/sql"
	"strings"

	core "github.com/flowbyte-com/mpm-core"

	"github.com/flowbyte-com/mpm/cohortsql"
)

// IndependentProtectionPredicate is the canonical MH-001A protection
// expression with ONLY the historical synthetic-cohort tag clause removed.
func IndependentProtectionPredicate() string {
	clause := "OR COALESCE(m.tags, '') LIKE '%stress-test-day5%'"
	p := strings.Replace(core.ProtectedFromAutoPruneM, clause, "", 1)
	if p == core.ProtectedFromAutoPruneM {
		panic("cohort0031: canonical synthetic clause not found")
	}
	return p
}

// IndependentlyProtected checks every canonical protection except the
// historical synthetic clause, plus reviewed keep.
func IndependentlyProtected(db *sql.DB, id string) (bool, error) {
	hit, err := cohortsql.Protected(db, IndependentProtectionPredicate(), id)
	if err != nil || hit {
		return hit, err
	}
	var keep int
	err = db.QueryRow(`SELECT count(*) FROM memory_reviews WHERE memory_id=? AND decision='keep'`, id).Scan(&keep)
	return keep > 0, err
}
