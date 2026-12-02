package orientation

import (
	"database/sql"
	"testing"
	"time"

	internal "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/assignment"
	"github.com/flowbyte-com/mpm-core/pigeonhole"
)

const (
	projA = "cpj-aaaaaaaaaaaaaaaa"
	projB = "cpj-bbbbbbbbbbbbbbbb"
	projC = "cpj-cccccccccccccccc"
)

func testService(t *testing.T) (*Service, *internal.DatabaseManager) {
	t.Helper()
	dm := internal.NewTestLocalOnlyDM(t)
	for _, id := range []string{projA, projB, projC} {
		if _, err := dm.SQLDB().Exec(`INSERT INTO projects (id) VALUES (?)`, id); err != nil {
			t.Fatalf("create project %s: %v", id, err)
		}
	}
	return NewService(dm), dm
}

func op() assignment.OperatorAuthority {
	return assignment.NewLocalOperatorAuthority("operator")
}

func configure(t *testing.T, svc *Service, agent, project, address string, current bool) *ConfigureResult {
	t.Helper()
	res, err := svc.Configure(op(), ConfigureParams{
		AgentID: agent, ProjectID: project, Address: address,
		CurrentSet: true, Current: current,
	})
	if err != nil {
		t.Fatalf("configure %s/%s: %v", agent, project, err)
	}
	return res
}

// TestConfigureInitialConfiguration proves the first configuration
// creates the relationship and records the operator attribution.
func TestConfigureInitialConfiguration(t *testing.T) {
	svc, dm := testService(t)

	res := configure(t, svc, "alpha", projA, "alpha", false)
	if !res.Created || res.Reactivated {
		t.Fatalf("configure result = %+v", res)
	}
	if res.IsCurrent {
		t.Fatal("a configuration without --current became the current selection")
	}

	var createdBy string
	var isCurrent int
	if err := dm.SQLDB().QueryRow(
		`SELECT created_by, is_current FROM agent_orientations WHERE agent_id = 'alpha' AND project_id = ?`,
		projA,
	).Scan(&createdBy, &isCurrent); err != nil {
		t.Fatal(err)
	}
	if createdBy != "operator" {
		t.Fatalf("created_by = %q, want operator", createdBy)
	}
	if isCurrent != 0 {
		t.Fatalf("is_current = %d, want 0", isCurrent)
	}
}

// TestConfigureIdenticalRetryIsIdempotent proves an identical
// configuration succeeds and changes nothing.
func TestConfigureIdenticalRetryIsIdempotent(t *testing.T) {
	svc, dm := testService(t)
	configure(t, svc, "alpha", projA, "alpha", true)

	res := configure(t, svc, "alpha", projA, "alpha", true)
	if res.Created || res.Reactivated {
		t.Fatalf("an identical retry created or reactivated a row: %+v", res)
	}
	var n int
	if err := dm.SQLDB().QueryRow(
		`SELECT COUNT(*) FROM agent_orientations WHERE agent_id = 'alpha'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("row count = %d, want 1", n)
	}
}

// TestConfigureAddsAnotherProject proves an agent can be oriented at more
// than one project.
func TestConfigureAddsAnotherProject(t *testing.T) {
	svc, _ := testService(t)
	configure(t, svc, "alpha", projA, "alpha", true)
	configure(t, svc, "alpha", projB, "alpha-b", false)

	entries, err := svc.List(op(), ListParams{AgentID: "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(entries))
	}
	// Deterministic order.
	if entries[0].ProjectID != projA || entries[1].ProjectID != projB {
		t.Fatalf("entries are not in deterministic order: %+v", entries)
	}
}

// TestConfigureCurrentSwitchIsAtomic proves the current selection moves
// as a whole: the previous current row is cleared in the same operation.
func TestConfigureCurrentSwitchIsAtomic(t *testing.T) {
	svc, dm := testService(t)
	configure(t, svc, "alpha", projA, "alpha", true)
	configure(t, svc, "alpha", projB, "alpha-b", false)

	res := configure(t, svc, "alpha", projB, "alpha-b", true)
	if !res.CurrentChanged {
		t.Fatalf("current_changed = false: %+v", res)
	}
	if res.CurrentProjectID != projB {
		t.Fatalf("current_project_id = %q, want %q", res.CurrentProjectID, projB)
	}

	var current []string
	rows, err := dm.SQLDB().Query(
		`SELECT project_id FROM agent_orientations
		  WHERE agent_id = 'alpha' AND is_current = 1 AND withdrawn_at IS NULL
		  ORDER BY project_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		current = append(current, id)
	}
	if len(current) != 1 || current[0] != projB {
		t.Fatalf("current selections = %v, want [%s]", current, projB)
	}
}

// TestConfigureWithoutCurrentDoesNotClearTheCurrentSelection pins the
// rule that omitting --current during an otherwise identical
// configuration must not inadvertently clear an existing current
// selection.
func TestConfigureWithoutCurrentDoesNotClearTheCurrentSelection(t *testing.T) {
	svc, dm := testService(t)
	configure(t, svc, "alpha", projA, "alpha", true)

	// The same relationship, configured again WITHOUT the current flag.
	res, err := svc.Configure(op(), ConfigureParams{
		AgentID: "alpha", ProjectID: projA, Address: "alpha",
		CurrentSet: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.CurrentChanged {
		t.Fatalf("an omitted --current changed the current selection: %+v", res)
	}

	var isCurrent int
	if err := dm.SQLDB().QueryRow(
		`SELECT is_current FROM agent_orientations WHERE agent_id = 'alpha' AND project_id = ?`,
		projA,
	).Scan(&isCurrent); err != nil {
		t.Fatal(err)
	}
	if isCurrent != 1 {
		t.Fatalf("is_current = %d, want 1: the current selection was cleared", isCurrent)
	}
	if res.CurrentProjectID != projA {
		t.Fatalf("current_project_id = %q, want %q", res.CurrentProjectID, projA)
	}
}

// TestConfigureRefusesAnAddressChange proves the address of an existing
// relationship is never silently changed.
func TestConfigureRefusesAnAddressChange(t *testing.T) {
	svc, _ := testService(t)
	configure(t, svc, "alpha", projA, "alpha", false)

	_, err := svc.Configure(op(), ConfigureParams{
		AgentID: "alpha", ProjectID: projA, Address: "alpha-renamed",
	})
	if err == nil {
		t.Fatal("the address of an existing relationship was changed")
	}
	if !IsCode(err, CodeConflict) {
		t.Fatalf("error code = %q, want %q (%v)", CodeOf(err), CodeConflict, err)
	}
}

// TestConfigureAddressOwnershipConflict proves a project/address pair
// stays bound to its ORIGINAL logical agent, even after the owning
// relationship is revoked.
func TestConfigureAddressOwnershipConflict(t *testing.T) {
	svc, _ := testService(t)
	configure(t, svc, "alpha", projA, "alpha", false)

	// A different logical agent cannot take the address while the
	// relationship is live.
	_, err := svc.Configure(op(), ConfigureParams{
		AgentID: "bravo", ProjectID: projA, Address: "alpha",
	})
	if err == nil || !IsCode(err, CodeConflict) {
		t.Fatalf("a live address was transferred: %v", err)
	}

	// Revoke the owning relationship: the row is retained, so the
	// address stays bound to the original logical agent.
	if _, err := svc.Revoke(op(), RevokeParams{AgentID: "alpha", ProjectID: projA}); err != nil {
		t.Fatal(err)
	}
	_, err = svc.Configure(op(), ConfigureParams{
		AgentID: "bravo", ProjectID: projA, Address: "alpha",
	})
	if err == nil || !IsCode(err, CodeConflict) {
		t.Fatalf("a revoked address was transferred to another logical agent: %v", err)
	}
}

// TestConfigureReactivationRestoresTheOriginalAddress proves a revoked
// relationship can be revived with its original address.
func TestConfigureReactivationRestoresTheOriginalAddress(t *testing.T) {
	svc, dm := testService(t)
	configure(t, svc, "alpha", projA, "alpha", true)

	if _, err := svc.Revoke(op(), RevokeParams{AgentID: "alpha", ProjectID: projA}); err != nil {
		t.Fatal(err)
	}

	// A DIFFERENT address cannot replace the original one.
	_, err := svc.Configure(op(), ConfigureParams{
		AgentID: "alpha", ProjectID: projA, Address: "alpha-2",
	})
	if err == nil || !IsCode(err, CodeConflict) {
		t.Fatalf("a revoked relationship was re-addressed: %v", err)
	}

	res := configure(t, svc, "alpha", projA, "alpha", false)
	if !res.Reactivated || res.Created {
		t.Fatalf("reactivation result = %+v", res)
	}
	var address string
	var withdrawn sql.NullInt64
	if err := dm.SQLDB().QueryRow(
		`SELECT address, withdrawn_at FROM agent_orientations
		  WHERE agent_id = 'alpha' AND project_id = ?`, projA,
	).Scan(&address, &withdrawn); err != nil {
		t.Fatal(err)
	}
	if address != "alpha" {
		t.Fatalf("address = %q, want alpha", address)
	}
	if withdrawn.Valid {
		t.Fatal("the reactivated row is still withdrawn")
	}
}

// TestRevokeIsIdempotent proves a repeated revocation succeeds and
// changes nothing.
func TestRevokeIsIdempotent(t *testing.T) {
	svc, dm := testService(t)
	configure(t, svc, "alpha", projA, "alpha", true)

	first, err := svc.Revoke(op(), RevokeParams{AgentID: "alpha", ProjectID: projA})
	if err != nil {
		t.Fatal(err)
	}
	if first.AlreadyRevoked {
		t.Fatal("the first revocation reported an already-revoked relationship")
	}

	second, err := svc.Revoke(op(), RevokeParams{AgentID: "alpha", ProjectID: projA})
	if err != nil {
		t.Fatalf("a repeated revocation failed: %v", err)
	}
	if !second.AlreadyRevoked {
		t.Fatal("the repeated revocation did not report already_revoked")
	}

	var n int
	if err := dm.SQLDB().QueryRow(
		`SELECT COUNT(*) FROM agent_orientations WHERE agent_id = 'alpha' AND withdrawn_at IS NOT NULL`,
	).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("withdrawn row count = %d, want 1", n)
	}
}

// TestRevokeClearsTheCurrentSelection proves a withdrawn relationship
// stops occupying the current slot.
func TestRevokeClearsTheCurrentSelection(t *testing.T) {
	svc, dm := testService(t)
	configure(t, svc, "alpha", projA, "alpha", true)

	if _, err := svc.Revoke(op(), RevokeParams{AgentID: "alpha", ProjectID: projA}); err != nil {
		t.Fatal(err)
	}
	var isCurrent int
	if err := dm.SQLDB().QueryRow(
		`SELECT is_current FROM agent_orientations WHERE agent_id = 'alpha' AND project_id = ?`,
		projA,
	).Scan(&isCurrent); err != nil {
		t.Fatal(err)
	}
	if isCurrent != 0 {
		t.Fatalf("is_current = %d, want 0", isCurrent)
	}
}

// TestRevokeUnknownRelationshipIsRefused proves revoking a relationship
// that never existed is an error, not a silent success.
func TestRevokeUnknownRelationshipIsRefused(t *testing.T) {
	svc, _ := testService(t)
	_, err := svc.Revoke(op(), RevokeParams{AgentID: "alpha", ProjectID: projA})
	if err == nil || !IsCode(err, CodeNotFound) {
		t.Fatalf("error = %v, want %q", err, CodeNotFound)
	}
}

// TestConfigureRequiresAnOperatorAuthority proves the write path is
// operator-only.
func TestConfigureRequiresAnOperatorAuthority(t *testing.T) {
	svc, _ := testService(t)
	_, err := svc.Configure(nil, ConfigureParams{
		AgentID: "alpha", ProjectID: projA, Address: "alpha",
	})
	if err == nil || !IsCode(err, CodeOperatorRequired) {
		t.Fatalf("error = %v, want %q", err, CodeOperatorRequired)
	}
	if _, err := svc.List(nil, ListParams{}); err == nil || !IsCode(err, CodeOperatorRequired) {
		t.Fatalf("list error = %v, want %q", err, CodeOperatorRequired)
	}
	if _, err := svc.Revoke(nil, RevokeParams{AgentID: "alpha", ProjectID: projA}); err == nil ||
		!IsCode(err, CodeOperatorRequired) {
		t.Fatalf("revoke error = %v, want %q", err, CodeOperatorRequired)
	}
}

// TestConfigureRefusesAnUnknownOrWithdrawnProject proves an orientation
// can only point at a live project.
func TestConfigureRefusesAnUnknownOrWithdrawnProject(t *testing.T) {
	svc, dm := testService(t)

	_, err := svc.Configure(op(), ConfigureParams{
		AgentID: "alpha", ProjectID: "cpj-0000000000000000", Address: "alpha",
	})
	if err == nil || !IsCode(err, CodeUnknownProject) {
		t.Fatalf("error = %v, want %q", err, CodeUnknownProject)
	}

	if _, err := dm.SQLDB().Exec(
		`UPDATE projects SET deleted_at = ?, deleted_by = 'operator' WHERE id = ?`,
		time.Now().Unix(), projA); err != nil {
		t.Fatal(err)
	}
	_, err = svc.Configure(op(), ConfigureParams{
		AgentID: "alpha", ProjectID: projA, Address: "alpha",
	})
	if err == nil || !IsCode(err, CodeWithdrawnProject) {
		t.Fatalf("error = %v, want %q", err, CodeWithdrawnProject)
	}
}

// TestConfigureValidatesItsInputs proves malformed parameters are
// refused before any write.
func TestConfigureValidatesItsInputs(t *testing.T) {
	svc, _ := testService(t)
	cases := []ConfigureParams{
		{AgentID: "", ProjectID: projA, Address: "alpha"},
		{AgentID: "alpha", ProjectID: "nope", Address: "alpha"},
		{AgentID: "alpha", ProjectID: projA, Address: ""},
		{AgentID: "alpha", ProjectID: projA, Address: "   "},
	}
	for i, c := range cases {
		if _, err := svc.Configure(op(), c); err == nil || !IsCode(err, CodeInvalid) {
			t.Fatalf("case %d: error = %v, want %q", i, err, CodeInvalid)
		}
	}
}

// TestListIsBoundedAndDeterministic proves the listing is bounded and
// ordered.
func TestListIsBoundedAndDeterministic(t *testing.T) {
	svc, _ := testService(t)
	configure(t, svc, "alpha", projA, "alpha", false)
	configure(t, svc, "alpha", projB, "alpha-b", false)
	configure(t, svc, "bravo", projA, "bravo", false)

	entries, err := svc.List(op(), ListParams{})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Fatalf("entries = %d, want 3", len(entries))
	}
	if entries[0].AgentID != "alpha" || entries[2].AgentID != "bravo" {
		t.Fatalf("entries are not in deterministic order: %+v", entries)
	}

	limited, err := svc.List(op(), ListParams{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(limited) != 1 {
		t.Fatalf("limited entries = %d, want 1", len(limited))
	}
}

// TestOrientationStoreDoesNotTouchCorrespondence proves configuring an
// orientation never writes a correspondence row.
func TestOrientationStoreDoesNotTouchCorrespondence(t *testing.T) {
	svc, dm := testService(t)
	if _, err := dm.SQLDB().Exec(`
		INSERT INTO pigeonhole_messages
			(id, project_id, sender, recipient, subject, body, idempotency_key, created_at)
		VALUES ('msg-0000000000000001', ?, 'bravo', 'alpha', 'hello', 'hi', 'k1', 1)`,
		projA); err != nil {
		t.Fatal(err)
	}
	var before int
	if err := dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM pigeonhole_messages`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	configure(t, svc, "alpha", projA, "alpha", true)
	if _, err := svc.Revoke(op(), RevokeParams{AgentID: "alpha", ProjectID: projA}); err != nil {
		t.Fatal(err)
	}
	var after int
	if err := dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM pigeonhole_messages`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if before != after {
		t.Fatalf("the correspondence row count changed: %d -> %d", before, after)
	}
}

// TestOrientationProjectIDMatchesThePigeonholeRule pins the parity
// between the root package's project-id validator and the pigeonhole
// service's, so the two cannot drift.
func TestOrientationProjectIDMatchesThePigeonholeRule(t *testing.T) {
	cases := []string{
		"cpj-aaaaaaaaaaaaaaaa",
		"cpj-0000000000000000",
		"cpj-AAAAAAAAAAAAAAAA",
		"cpj-aaaaaaaaaaaaaaa",
		"cpj-aaaaaaaaaaaaaaaaa",
		"proj-aaaaaaaaaaaaaaaa",
		"cpj-aaaaaaaaaaaaaaaZ",
		"",
	}
	for _, id := range cases {
		got := internal.ValidOrientationProjectID(id)
		want := pigeonhole.ValidProjectID(id)
		if got != want {
			t.Fatalf("project id %q: orientation=%t pigeonhole=%t", id, got, want)
		}
	}
}
