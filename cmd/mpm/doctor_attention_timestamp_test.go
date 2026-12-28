package main

import (
	"testing"
	"time"
)

// TestDoctorAttentionHandlesLegacyTextTimestamps pins that Doctor's bounded
// attention queries still find recent legacy audit rows whose created_at /
// last_seen were persisted as "YYYY-MM-DD HH:MM:SS" TEXT, and parse the
// resulting epoch order/values without degrading to zero.
func TestDoctorAttentionHandlesLegacyTextTimestamps(t *testing.T) {
	dm := newDoctorTestDM(t)
	now := time.Now().UTC()
	legacy := now.Add(-2 * time.Hour).Format("2006-01-02 15:04:05")
	if _, err := dm.SQLDB().Exec(`
		INSERT INTO system_audit_log
		    (id, level, component, message, stack_trace, context, created_at, event_code)
		VALUES ('legacy-text-audit', 'error', 'substrate', 'legacy failure', '', NULL, ?, 'legacy_code')`,
		legacy); err != nil {
		t.Fatalf("seed legacy audit row: %v", err)
	}
	if _, err := dm.SQLDB().Exec(`
		INSERT INTO audit_cluster_proposals
		    (cluster_key, component, message_hash, count, first_seen, last_seen, status)
		VALUES ('legacy-cluster', 'substrate', 'sha256:legacy', 3, ?, ?, 'active')`,
		legacy, legacy); err != nil {
		t.Fatalf("seed legacy cluster: %v", err)
	}
	report, err := NewDoctorService(dm).Check()
	if err != nil {
		t.Fatalf("DoctorService.Check: %v", err)
	}
	if report.Attention == nil {
		t.Fatal("Attention section is nil")
	}
	if len(report.Attention.OperationalEvents) == 0 {
		t.Fatalf("legacy text audit row missing from operational events: %+v", report.Attention)
	}
	if got := report.Attention.OperationalEvents[0]; got.Component != "substrate" || got.LastSeen <= 0 {
		t.Fatalf("operational event = %+v, want component=substrate with positive last_seen", got)
	}
	if len(report.Attention.AuditClusters) == 0 || report.Attention.AuditClusters[0].LastSeen <= 0 {
		t.Fatalf("legacy text cluster missing last_seen: %+v", report.Attention.AuditClusters)
	}
}
