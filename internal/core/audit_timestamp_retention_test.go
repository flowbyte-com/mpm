package internal

import (
	"fmt"
	"testing"
	"time"
)

func TestAuditWritersPersistEpochTimestamps(t *testing.T) {
	dm := NewTestDM(t)
	before := time.Now().Unix() - 5
	if err := dm.LogAuditErr(AuditError, "timestamp-probe", "epoch event", "stack", nil); err != nil {
		t.Fatalf("LogAuditErr: %v", err)
	}
	dm.LogAuditForInvocation(AuditInfo, "timestamp-probe", "invocation event",
		"inv-1", "mpm-session-1", "mcp", "framework-session-1", "probe_code", nil)
	after := time.Now().Unix() + 5

	rows, err := dm.SQLDB().Query(`SELECT typeof(created_at), created_at, component FROM system_audit_log WHERE component = 'timestamp-probe' ORDER BY created_at`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var typ, component string
		var created int64
		if err := rows.Scan(&typ, &created, &component); err != nil {
			t.Fatal(err)
		}
		seen++
		if typ != "integer" {
			t.Errorf("system_audit_log.created_at typeof = %q, want integer", typ)
		}
		if created < before || created > after {
			t.Errorf("system_audit_log.created_at = %d, want epoch in [%d,%d]", created, before, after)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if seen != 2 {
		t.Fatalf("audit rows = %d, want 2", seen)
	}

	var firstType, lastType string
	var firstSeen, lastSeen int64
	if err := dm.SQLDB().QueryRow(`SELECT typeof(first_seen), typeof(last_seen), first_seen, last_seen
		FROM audit_cluster_proposals WHERE component = 'timestamp-probe' LIMIT 1`).Scan(&firstType, &lastType, &firstSeen, &lastSeen); err != nil {
		t.Fatal(err)
	}
	if firstType != "integer" || lastType != "integer" {
		t.Errorf("cluster timestamp types = %s/%s, want integer/integer", firstType, lastType)
	}
	if firstSeen < before || lastSeen < before || firstSeen > after || lastSeen > after {
		t.Errorf("cluster timestamps = %d/%d, want epoch in [%d,%d]", firstSeen, lastSeen, before, after)
	}
}

func TestAuditQueryAndPruneHandleLegacyTextTimestamps(t *testing.T) {
	dm := NewTestDM(t)
	now := time.Now().UTC()
	recentText := now.Add(-1 * time.Hour).Format("2006-01-02 15:04:05")
	oldText := now.Add(-40 * 24 * time.Hour).Format("2006-01-02 15:04:05")
	if _, err := dm.SQLDB().Exec(`INSERT INTO system_audit_log (id, level, component, message, created_at) VALUES
		('legacy-recent', 'error', 'legacy', 'recent legacy text timestamp', ?),
		('legacy-old', 'error', 'legacy', 'old legacy text timestamp', ?)`, recentText, oldText); err != nil {
		t.Fatal(err)
	}
	if err := dm.LogAuditErr(AuditError, "legacy", "new epoch timestamp", "stack", nil); err != nil {
		t.Fatal(err)
	}

	rows, err := dm.QueryAuditLog("", "legacy", "", 2, 20, false)
	if err != nil {
		t.Fatalf("QueryAuditLog: %v", err)
	}
	foundRecent := false
	for _, row := range rows {
		if row["id"] == "legacy-recent" {
			foundRecent = true
		}
		if row["id"] == "legacy-old" {
			t.Fatalf("QueryAuditLog(2 days) returned 40-day-old text row")
		}
	}
	if !foundRecent {
		t.Fatalf("QueryAuditLog missed recent legacy text timestamp row; rows=%v", rows)
	}
	if len(rows) != 2 {
		t.Fatalf("QueryAuditLog rows = %d, want 2 (legacy text + new epoch)", len(rows))
	}
	for _, row := range rows {
		created, ok := row["created_at"].(string)
		if !ok || len(created) != len("2006-01-02 15:04:05") || created[4] != '-' || created[10] != ' ' {
			t.Fatalf("QueryAuditLog created_at = %q, want formatted date string", row["created_at"])
		}
	}
	pruned, err := dm.PruneAuditLog(30)
	if err != nil {
		t.Fatalf("PruneAuditLog: %v", err)
	}
	if pruned != 1 {
		t.Fatalf("PruneAuditLog deleted %d rows, want 1 (the 40-day-old legacy text row)", pruned)
	}
	for _, id := range []string{"legacy-recent"} {
		var n int
		if err := dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM system_audit_log WHERE id = ?`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Errorf("recent legacy row %s was pruned", id)
		}
	}
	var oldN int
	if err := dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM system_audit_log WHERE id = 'legacy-old'`).Scan(&oldN); err != nil {
		t.Fatal(err)
	}
	if oldN != 0 {
		t.Errorf("old legacy text row remains after prune")
	}
}

func TestClusterCounterResetHandlesLegacyTextLastSeen(t *testing.T) {
	dm := NewTestDM(t)
	oldText := time.Now().UTC().Add(-30 * 24 * time.Hour).Format("2006-01-02 15:04:05")
	component, message := "cluster-legacy", "legacy cluster message"
	msgHash := HashMessage(message)
	key := ClusterKey(component, msgHash)
	if _, err := dm.SQLDB().Exec(`INSERT INTO audit_cluster_proposals
		(cluster_key, component, message_hash, count, first_seen, last_seen, status)
		VALUES (?, ?, ?, 7, ?, ?, 'active')`, key, component, msgHash, oldText, oldText); err != nil {
		t.Fatal(err)
	}
	if err := dm.LogAuditErr(AuditError, component, message, "stack", nil); err != nil {
		t.Fatal(err)
	}
	var count int
	var firstType string
	var firstSeen int64
	if err := dm.SQLDB().QueryRow(`SELECT count, typeof(first_seen), first_seen FROM audit_cluster_proposals WHERE cluster_key = ?`, key).Scan(&count, &firstType, &firstSeen); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("count = %d, want 1 after window reset from legacy text last_seen", count)
	}
	if firstType != "integer" || firstSeen < time.Now().Unix()-5 {
		t.Errorf("first_seen = %v (%s), want refreshed integer epoch", firstSeen, firstType)
	}
}

func TestActiveClustersReadsLegacyTextTimestamps(t *testing.T) {
	dm := NewTestDM(t)
	now := time.Now().UTC()
	legacy := now.Add(-2 * time.Hour).Format("2006-01-02 15:04:05")
	component, message := "cluster-read-legacy", "legacy active cluster"
	msgHash := HashMessage(message)
	key := ClusterKey(component, msgHash)
	if _, err := dm.SQLDB().Exec(`INSERT INTO audit_cluster_proposals
		(cluster_key, component, message_hash, count, first_seen, last_seen, status)
		VALUES (?, ?, ?, 5, ?, ?, 'active')`, key, component, msgHash, legacy, legacy); err != nil {
		t.Fatal(err)
	}
	known, unknown, err := dm.ActiveClusters()
	if err != nil {
		t.Fatalf("ActiveClusters: %v", err)
	}
	found := false
	for _, c := range append(append([]ClusterProposal{}, known...), unknown...) {
		if c.Key != key {
			continue
		}
		found = true
		if c.FirstSeen != legacy || c.LastSeen != legacy {
			t.Fatalf("legacy cluster timestamps = %q/%q, want raw preserved %q", c.FirstSeen, c.LastSeen, legacy)
		}
	}
	if !found {
		t.Fatalf("legacy cluster %s not returned (known=%v unknown=%v)", key, known, unknown)
	}
	epochKey := ClusterKey("cluster-read-epoch", HashMessage("epoch active cluster"))
	epochValue := now.Unix()
	if _, err := dm.SQLDB().Exec(`INSERT INTO audit_cluster_proposals
		(cluster_key, component, message_hash, count, first_seen, last_seen, status)
		VALUES (?, ?, ?, 5, ?, ?, 'active')`, epochKey, "cluster-read-epoch",
		HashMessage("epoch active cluster"), epochValue, epochValue); err != nil {
		t.Fatal(err)
	}
	known, unknown, err = dm.ActiveClusters()
	if err != nil {
		t.Fatalf("ActiveClusters (epoch): %v", err)
	}
	wantEpoch := fmt.Sprintf("%d", epochValue)
	found = false
	for _, c := range append(append([]ClusterProposal{}, known...), unknown...) {
		if c.Key != epochKey {
			continue
		}
		found = true
		if c.FirstSeen != wantEpoch || c.LastSeen != wantEpoch {
			t.Fatalf("epoch cluster timestamps = %q/%q, want %q", c.FirstSeen, c.LastSeen, wantEpoch)
		}
	}
	if !found {
		t.Fatalf("epoch cluster %s not returned", epochKey)
	}
}
