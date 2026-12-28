package logs

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

func TestActivationDiagnosticsProjectionAndOccupancyProvenance(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "mpm.db")
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	testSchema(t, db)
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	ts := now.Add(-time.Minute).Unix()
	if _, err := db.Exec(`INSERT INTO activation_requests
		(id,project_id,requester,target,message_id,reason,idempotency_key,state,epoch,created_at,
		 failure_class,failure_code,failure_source,timeout_status,timeout_evidence)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		"req-0000000000000001", FixedOmegaProjectID, "omega", "alpha", "msg-1111111111111111",
		"reason", "key-1", "failed", 1, ts,
		"launch_ambiguous", "command_deadline_exceeded", "opencode_launcher",
		"confirmed", "opencode_launcher:command_deadline_exceeded"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO activation_attempts
		(id,request_id,attempt,claim_epoch,owner,native_session_id,state,created_at,
		 failure_class,failure_code,failure_source,timeout_status,timeout_evidence)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		"att-0000000000000001", "req-0000000000000001", 1, 1, "mpm-scheduler",
		"native-diag-session", "failed", ts,
		"launch_ambiguous", "command_deadline_exceeded", "opencode_launcher",
		"confirmed", "opencode_launcher:command_deadline_exceeded"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO activation_occupancy
		(id,project_id,target,address,owner,native_session_id,idempotency_key,epoch,state,reason,created_at,released_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		"occ-0000000000000001", FixedOmegaProjectID, "alpha", "alpha", "mpm-scheduler",
		"native-diag-session", "activation:native-diag-session", 1, "released", "launch_failed", ts, ts); err != nil {
		t.Fatal(err)
	}
	ro, err := sql.Open("sqlite3", "file:"+dbPath+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	opts := Options{
		DB: ro, Now: func() time.Time { return now },
		GatewayScope: true, FixedProjectID: FixedOmegaProjectID, GatewaySessionID: "gw-live-001",
	}
	resp, err := Query(context.Background(), opts, Request{
		Sources: []string{SourceActivation}, Limit: 10,
		ProjectID: FixedOmegaProjectID, AgentID: FixedOmegaAgentID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Entries) != 3 {
		t.Fatalf("activation entries = %d, want request+attempt+occupancy: %+v / sources=%+v", len(resp.Entries), resp.Entries, resp.Sources)
	}
	var sawAttempt, sawOccupancy bool
	for _, e := range resp.Entries {
		switch e.Event {
		case "activation.attempt":
			sawAttempt = true
			if e.Metadata["terminal_class"] != "confirmed_timeout" ||
				e.Metadata["failure_class"] != "launch_ambiguous" ||
				e.Metadata["failure_code"] != "command_deadline_exceeded" ||
				e.Metadata["failure_source"] != "opencode_launcher" ||
				e.Metadata["timeout_status"] != "confirmed" ||
				e.Metadata["timeout_evidence"] != "opencode_launcher:command_deadline_exceeded" {
				t.Fatalf("attempt metadata = %+v", e.Metadata)
			}
		case "activation.occupancy":
			sawOccupancy = true
			if e.Agent != FixedOmegaAgentID {
				t.Fatalf("occupancy agent = %q, want linked requester %q", e.Agent, FixedOmegaAgentID)
			}
		}
	}
	if !sawAttempt || !sawOccupancy {
		t.Fatalf("missing attempt/occupancy: %+v", resp.Entries)
	}
	if resp.Sources[0].Status != StatusOK || resp.Sources[0].Reason == "missing_required_provenance" {
		t.Fatalf("activation source status = %+v", resp.Sources[0])
	}
}
