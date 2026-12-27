package logs

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

func testSchema(t *testing.T, db *sql.DB) {
	t.Helper()
	stmts := []string{
		`CREATE TABLE system_audit_log (
			id TEXT PRIMARY KEY, level TEXT, component TEXT, message TEXT,
			stack_trace TEXT, context JSON, created_at INTEGER,
			invocation_id TEXT, mpm_session_id TEXT, framework_name TEXT,
			framework_session_id TEXT, event_code TEXT)`,
		`CREATE TABLE tool_invocations (
			id TEXT PRIMARY KEY, session_id TEXT, tool_name TEXT, action TEXT,
			invocation_id TEXT, actor_kind TEXT, framework_name TEXT,
			payload_hash TEXT, result_status TEXT, started_at INTEGER,
			completed_at INTEGER, duration_ms INTEGER, error_message TEXT,
			mpm_session_id TEXT, framework_session_id TEXT,
			outcome_class TEXT, outcome_code TEXT)`,
		`CREATE TABLE activation_requests (
			id TEXT PRIMARY KEY, project_id TEXT, requester TEXT, target TEXT,
			message_id TEXT, reason TEXT, idempotency_key TEXT, state TEXT,
			epoch INTEGER, created_at INTEGER)`,
		`CREATE TABLE activation_attempts (
			id TEXT PRIMARY KEY, request_id TEXT, attempt INTEGER, claim_epoch INTEGER,
			owner TEXT, native_session_id TEXT, state TEXT, created_at INTEGER)`,
		`CREATE TABLE activation_occupancy (
			id TEXT PRIMARY KEY, project_id TEXT, target TEXT, address TEXT,
			owner TEXT, native_session_id TEXT, idempotency_key TEXT,
			epoch INTEGER, state TEXT, reason TEXT, created_at INTEGER, released_at INTEGER)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("schema: %v", err)
		}
	}
}

func fileDigest(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func TestQueryRedactionAllowlistAndReadOnly(t *testing.T) {
	dir := t.TempDir()
	ws := filepath.Join(dir, "ws")
	dbPath := filepath.Join(ws, "src", "db", "mpm.db")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	testSchema(t, db)
	now := time.Now().UTC().Truncate(time.Second)
	ts := now.Add(-time.Minute).Unix()
	if _, err := db.Exec(`INSERT INTO system_audit_log
		(id,level,component,message,stack_trace,context,created_at,invocation_id,mpm_session_id,framework_name,framework_session_id,event_code)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		"aud-1", "error", "security",
		`Authorization: Bearer sk-super-secret-1234567890 password=hunter2`,
		"STACK_SECRET_TRACE", `{"raw_context":"CONTEXT_SECRET"}`, ts,
		"inv-1", "sess-a", "mcp", "", "auth_failure"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO tool_invocations
		(id,session_id,tool_name,action,invocation_id,actor_kind,framework_name,payload_hash,result_status,started_at,completed_at,duration_ms,error_message,mpm_session_id,framework_session_id,outcome_class,outcome_code)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		"inv-row-1", "sess-a", "mpm_memory", "save", "inv-1", "agent", "mcp", "payloadhash",
		"error", ts+1, ts+2, 12, "token=SECRET_ERROR_TOKEN", "", "", "validation", "bad_input"); err != nil {
		t.Fatal(err)
	}
	// activation fixed and foreign projects
	if _, err := db.Exec(`INSERT INTO activation_requests VALUES (?,?,?,?,?,?,?,?,?,?)`,
		"req-0000000000000001", FixedOmegaProjectID, "omega", "alpha", "msg-1111111111111111",
		"SECRET_REASON_BODY", "key1", "failed", 1, ts+2); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO activation_requests VALUES (?,?,?,?,?,?,?,?,?,?)`,
		"req-0000000000000002", "cpj-9999999999999999", "omega", "bravo", "msg-2222222222222222",
		"FOREIGN_REASON", "key2", "running", 1, ts+3); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO activation_attempts VALUES (?,?,?,?,?,?,?,?)`,
		"att-0000000000000001", "req-0000000000000001", 1, 1, "mpm-scheduler",
		"native-sess-1", "failed", ts+3); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	dbDir := filepath.Join(ws, "src", "db")
	watchdog := filepath.Join(dbDir, "watchdog.jsonl")
	if err := os.WriteFile(watchdog, []byte(
		`{"v":2,"ts":"`+formatTS(now.Add(-2*time.Minute))+`","level":"error","op":"exec","reason":"sql_error","duration_ms":5,"sql_shape":"INSERT INTO memories (?)","detail":"failed Authorization: Bearer SECRET_WD","error":"password=SECRET_WD_PASSWORD"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mirror := filepath.Join(dbDir, "mirror.jsonl")
	if err := os.WriteFile(mirror, []byte(
		`{"v":2,"ts":"`+formatTS(now.Add(-3*time.Minute))+`","op":"memory_created","id":"mem-1","collection":"memories","source":"claude-code","preview":"PREVIEW_MUST_NOT_LEAK","digest":"sha256:abcd","reason":"safe reason"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	updatePath := filepath.Join(ws, "update-history.jsonl")
	if err := os.WriteFile(updatePath, []byte(
		`{"ts":"`+formatTS(now.Add(-4*time.Minute))+`","action":"update","from_rev":"a","to_rev":"b","source":"github","commit":"abc123","outcome":"success","detail":"DETAIL_SECRET","backup_dir":"/private/BACKUP_SECRET","schema_changed":false}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	coordDir := filepath.Join(ws, "coordination")
	if err := os.MkdirAll(coordDir, 0o700); err != nil {
		t.Fatal(err)
	}
	coordPath := filepath.Join(coordDir, "history.json")
	coords := []coordinationRecord{
		{ID: "coord-1", TS: formatTS(now.Add(-5 * time.Minute)), ProjectID: FixedOmegaProjectID, Agent: "omega", WakeID: "wk-1", Outcome: "blocked", Summary: "summary token=SECRET_COORD password=SECRET_CPASS", Blocker: "blocked sk-secret-coord-1234567890", EvidenceRefs: []string{"msg-1111111111111111", "https://example.com/x"}},
	}
	rawCoord, _ := json.Marshal(coords)
	if err := os.WriteFile(coordPath, rawCoord, 0o600); err != nil {
		t.Fatal(err)
	}
	beforeDigest := map[string]string{
		"db": fileDigest(t, dbPath), "wd": fileDigest(t, watchdog),
		"mirror": fileDigest(t, mirror), "update": fileDigest(t, updatePath), "coord": fileDigest(t, coordPath),
	}
	roDB, err := sql.Open("sqlite3", "file:"+dbPath+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer roDB.Close()
	opts := Options{
		DB: roDB, Workspace: ws,
		WatchdogPath: watchdog, MirrorPath: mirror, UpdatePath: updatePath, CoordinationPath: coordPath,
		OperatorLocal: true, AllowJournals: false,
		Now: func() time.Time { return now },
	}
	resp, err := Query(context.Background(), opts, Request{
		Sources: []string{"audit", "watchdog", "invocations", "activation", "coordination", "mirror", "update", "bash-local"},
		Limit:   50,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !resp.Success || !resp.ReadOnly {
		t.Fatalf("envelope flags: %+v", resp)
	}
	allJSON, _ := json.Marshal(resp)
	for _, forbidden := range []string{
		"sk-super-secret", "hunter2", "STACK_SECRET_TRACE", "CONTEXT_SECRET",
		"SECRET_ERROR_TOKEN", "SECRET_REASON_BODY", "SECRET_WD", "SECRET_WD_PASSWORD",
		"PREVIEW_MUST_NOT_LEAK", "DETAIL_SECRET", "BACKUP_SECRET", "SECRET_COORD",
		"SECRET_CPASS", "sk-secret-coord",
	} {
		if strings.Contains(string(allJSON), forbidden) {
			t.Errorf("response leaked forbidden %q: %s", forbidden, allJSON)
		}
	}
	var deniedBash bool
	for _, s := range resp.Sources {
		if s.Name == "bash-local" {
			deniedBash = s.Status == StatusDenied && s.Reason == "command_content_excluded"
		}
	}
	if !deniedBash {
		t.Errorf("bash-local should be denied with explicit reason: %+v", resp.Sources)
	}
	// Read-only: file contents unchanged.
	if fileDigest(t, dbPath) != beforeDigest["db"] || fileDigest(t, watchdog) != beforeDigest["wd"] ||
		fileDigest(t, mirror) != beforeDigest["mirror"] || fileDigest(t, updatePath) != beforeDigest["update"] ||
		fileDigest(t, coordPath) != beforeDigest["coord"] {
		t.Fatal("query mutated a source file")
	}
}

func TestPaginationCursorByteCapAndScanTruncation(t *testing.T) {
	dir := t.TempDir()
	ws := filepath.Join(dir, "ws")
	dbDir := filepath.Join(ws, "src", "db")
	if err := os.MkdirAll(dbDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dbDir, "mpm.db")
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	testSchema(t, db)
	now := time.Now().UTC().Truncate(time.Second)
	base := now.Add(-time.Hour).Unix()
	for i := 0; i < 12; i++ {
		msg := fmt.Sprintf("entry-%02d %s", i, strings.Repeat("x", 200))
		if _, err := db.Exec(`INSERT INTO system_audit_log (id,level,component,message,created_at) VALUES (?,?,?,?,?)`,
			fmt.Sprintf("aud-%02d", i), "info", "test", msg, base+int64(i)); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	// Same-second ties across watchdog file.
	wd := filepath.Join(dbDir, "watchdog.jsonl")
	var b strings.Builder
	for i := 0; i < 4; i++ {
		fmt.Fprintf(&b, `{"v":2,"ts":"%s","level":"warn","op":"query","detail":"tie-%d"}`+"\n",
			formatTS(time.Unix(base+20, 0).UTC()), i)
	}
	if err := os.WriteFile(wd, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	ro, err := sql.Open("sqlite3", "file:"+dbPath+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	opts := Options{
		DB: ro, Workspace: ws, WatchdogPath: wd, OperatorLocal: true,
		Now: func() time.Time { return now }, MaxScan: 5000,
	}
	seen := map[string]bool{}
	cursor := ""
	pages := 0
	for {
		pages++
		if pages > 20 {
			t.Fatal("pagination did not terminate")
		}
		resp, err := Query(context.Background(), opts, Request{Sources: []string{"audit", "watchdog"}, Limit: 5, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range resp.Entries {
			key := e.Source + ":" + e.ID
			if seen[key] {
				t.Fatalf("duplicate entry across pages: %s", key)
			}
			seen[key] = true
		}
		if !resp.HasMore {
			break
		}
		if resp.NextCursor == "" {
			t.Fatal("has_more without next_cursor")
		}
		cursor = resp.NextCursor
	}
	if len(seen) != 16 {
		t.Fatalf("pagination saw %d unique entries, want 16", len(seen))
	}
	if _, err := Query(context.Background(), opts, Request{Sources: []string{"audit"}, Cursor: "not-a-cursor"}); err == nil {
		t.Fatal("invalid cursor was accepted")
	}
	// Byte cap trims the page and preserves a continuation cursor.
	small, err := Query(context.Background(), opts, Request{
		Sources: []string{"audit", "watchdog"}, Limit: 12, MaxBytes: 2048,
	})
	if err != nil {
		t.Fatal(err)
	}
	bjson, _ := json.Marshal(small)
	if len(bjson) > 2048 {
		t.Fatalf("byte cap exceeded: %d > 2048", len(bjson))
	}
	if !small.Truncated || !small.HasMore || small.NextCursor == "" {
		t.Fatalf("byte-trimmed page must be truncated with has_more and cursor: %+v", small)
	}
	// Scan budget exhaustion is reported truthfully.
	truncOpts := opts
	truncOpts.MaxScan = 2
	tr, err := Query(context.Background(), truncOpts, Request{Sources: []string{"watchdog"}, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if !tr.Truncated {
		t.Fatalf("scan-capped response must set truncated: %+v", tr)
	}
	for _, s := range tr.Sources {
		if s.Name == "watchdog" && !s.Truncated {
			t.Fatalf("watchdog status should be truncated: %+v", s)
		}
	}
}

func TestGatewayScopePrivacyAndTimeoutTruthfulness(t *testing.T) {
	dir := t.TempDir()
	ws := filepath.Join(dir, "ws")
	dbDir := filepath.Join(ws, "src", "db")
	if err := os.MkdirAll(dbDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dbDir, "mpm.db")
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	testSchema(t, db)
	now := time.Now().UTC().Truncate(time.Second)
	ts := now.Add(-time.Minute).Unix()
	exec := func(q string, args ...interface{}) {
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	exec(`INSERT INTO activation_requests VALUES (?,?,?,?,?,?,?,?,?,?)`,
		"req-0000000000000001", FixedOmegaProjectID, "omega", "alpha", "msg-1111111111111111", "r", "k1", "failed", 1, ts)
	exec(`INSERT INTO activation_requests VALUES (?,?,?,?,?,?,?,?,?,?)`,
		"req-0000000000000002", "cpj-9999999999999999", "omega", "bravo", "msg-2222222222222222", "r", "k2", "failed", 1, ts+1)
	exec(`INSERT INTO activation_attempts VALUES (?,?,?,?,?,?,?,?)`,
		"att-0000000000000001", "req-0000000000000001", 1, 1, "mpm-scheduler", "native-fixed", "failed", ts)
	exec(`INSERT INTO activation_attempts VALUES (?,?,?,?,?,?,?,?)`,
		"att-0000000000000002", "req-0000000000000002", 1, 1, "mpm-scheduler", "native-foreign", "succeeded", ts+1)
	exec(`INSERT INTO tool_invocations
		(id,session_id,tool_name,action,invocation_id,actor_kind,framework_name,payload_hash,result_status,started_at,mpm_session_id,framework_session_id)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		"inv-gw", "gw-sess", "mpm_system", "logs", "i1", "agent", "mpm-gateway", "h", "success", ts, "", "")
	exec(`INSERT INTO tool_invocations
		(id,session_id,tool_name,action,invocation_id,actor_kind,framework_name,payload_hash,result_status,started_at,mpm_session_id,framework_session_id)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		"inv-foreign", "other-sess", "mpm_memory", "save", "i2", "agent", "mcp", "h", "success", ts+1, "", "")
	exec(`INSERT INTO tool_invocations
		(id,session_id,tool_name,action,invocation_id,actor_kind,framework_name,payload_hash,result_status,started_at,mpm_session_id,framework_session_id)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		"inv-act-sess", "some-other", "mpm_activation", "status", "i3", "agent", "mcp", "h", "success", ts+2, "", "native-fixed")
	exec(`INSERT INTO tool_invocations
		(id,session_id,tool_name,action,invocation_id,actor_kind,framework_name,payload_hash,result_status,started_at,mpm_session_id,framework_session_id)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		"inv-act-sid", "native-fixed", "mpm_activation", "status", "i4", "agent", "mcp", "h", "success", ts+3, "", "")
	db.Close()
	coordDir := filepath.Join(ws, "coordination")
	os.MkdirAll(coordDir, 0o700)
	coordPath := filepath.Join(coordDir, "history.json")
	coords := []coordinationRecord{
		{ID: "coord-fixed", TS: formatTS(time.Unix(ts, 0).UTC()), ProjectID: FixedOmegaProjectID, Agent: "omega", Outcome: "completed", Summary: "ok"},
		{ID: "coord-foreign", TS: formatTS(time.Unix(ts+1, 0).UTC()), ProjectID: "cpj-9999999999999999", Agent: "omega", Outcome: "failed", Summary: "FOREIGN_SUMMARY"},
	}
	raw, _ := json.Marshal(coords)
	os.WriteFile(coordPath, raw, 0o600)
	ro, err := sql.Open("sqlite3", "file:"+dbPath+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	opts := Options{
		DB: ro, Workspace: ws, CoordinationPath: coordPath,
		GatewayScope: true, FixedProjectID: FixedOmegaProjectID, GatewaySessionID: "gw-sess",
		Now: func() time.Time { return now },
	}
	resp, err := Query(context.Background(), opts, Request{
		Sources: []string{"activation", "invocations", "coordination", "mirror", "scheduler-journal"},
		Limit:   50, ProjectID: FixedOmegaProjectID, AgentID: FixedOmegaAgentID,
	})
	if err != nil {
		t.Fatal(err)
	}
	j, _ := json.Marshal(resp)
	for _, forbidden := range []string{"FOREIGN_SUMMARY", "cpj-9999999999999999", "native-foreign", "inv-foreign", "req-0000000000000002", "some-other"} {
		if strings.Contains(string(j), forbidden) {
			t.Errorf("gateway response leaked foreign/denied content %q: %s", forbidden, j)
		}
	}
	var sawMirrorDenied, sawJournalDenied bool
	for _, s := range resp.Sources {
		switch s.Name {
		case "mirror":
			sawMirrorDenied = s.Status == StatusDenied && s.Reason == "operator_only"
		case "scheduler-journal":
			sawJournalDenied = s.Status == StatusDenied && s.Reason == "journal_local_only"
		}
	}
	if !sawMirrorDenied || !sawJournalDenied {
		t.Fatalf("expected denied statuses for mirror/journal: %+v", resp.Sources)
	}
	var sawTimeout, sawTerminal bool
	for _, e := range resp.Entries {
		if e.Source == "activation" && e.Event == "activation.attempt" && e.Metadata["timeout_status"] == "unavailable" {
			sawTimeout = true
			sawTerminal = e.Metadata["terminal_class"] == "generic_failure" &&
				e.Metadata["timeout_evidence"] == "producer_does_not_record_timeout_evidence"
		}
	}
	if !sawTimeout || !sawTerminal {
		t.Fatalf("missing truthful timeout projection: %+v", resp.Entries)
	}
	// Foreign project filter at the API boundary is refused.
	if _, err := Query(context.Background(), opts, Request{ProjectID: "cpj-9999999999999999"}); err == nil {
		t.Fatal("foreign project_id was accepted in gateway scope")
	}
	// Foreign session filter is denied with a truthful per-source status.
	foreignResp, err := Query(context.Background(), opts, Request{Sources: []string{"invocations", "activation"}, Session: "native-foreign"})
	if err != nil {
		t.Fatal(err)
	}
	if len(foreignResp.Entries) != 0 || len(foreignResp.Sources) == 0 {
		t.Fatalf("foreign session returned entries: %+v", foreignResp)
	}
	for _, s := range foreignResp.Sources {
		if s.Status != StatusDenied || s.Reason != "session_not_in_scope" {
			t.Fatalf("foreign session status not denied: %+v", s)
		}
	}
	// Fixed-project activation native session is allowed.
	allowed, err := Query(context.Background(), opts, Request{Sources: []string{"invocations", "activation", "coordination"}, Session: "native-fixed"})
	if err != nil {
		t.Fatal(err)
	}
	foundInv := false
	for _, e := range allowed.Entries {
		if e.Source == "invocations" && e.SessionID == "native-fixed" {
			foundInv = true
		}
	}
	if !foundInv {
		t.Fatalf("allowed fixed-project activation session not returned: %+v", allowed.Entries)
	}
}

func TestJournalBoundedFixedUnitsAndMissingSourcesNoCreation(t *testing.T) {
	dir := t.TempDir()
	ws := filepath.Join(dir, "ws")
	now := time.Now().UTC().Truncate(time.Second)
	var gotUnit string
	var gotLines int
	runner := func(_ context.Context, unit string, lines int) (string, error) {
		gotUnit = unit
		gotLines = lines
		return fmt.Sprintf("%s host mpm-scheduler[1]: level=error password=JOURNAL_SECRET\n%s host mpm-scheduler[1]: line2\n",
			now.Add(-time.Minute).Format("2006-01-02T15:04:05-0700"),
			now.Add(-2*time.Minute).Format("2006-01-02T15:04:05-0700")), nil
	}
	opts := Options{
		Workspace: ws, OperatorLocal: true, AllowJournals: true,
		JournalRunner: runner, Now: func() time.Time { return now },
		DefaultLimit: 50, MaxLimit: 500,
	}
	resp, err := Query(context.Background(), opts, Request{Sources: []string{SourceSchedulerLog}})
	if err != nil {
		t.Fatal(err)
	}
	if gotUnit != UnitScheduler || gotLines != 500 {
		t.Fatalf("journal runner invocation unit=%q lines=%d", gotUnit, gotLines)
	}
	j, _ := json.Marshal(resp)
	if strings.Contains(string(j), "JOURNAL_SECRET") {
		t.Fatalf("journal secret leaked: %s", j)
	}
	if len(resp.Entries) != 2 {
		t.Fatalf("journal entries = %d, want 2", len(resp.Entries))
	}
	if _, err := Query(context.Background(), opts, Request{Sources: []string{"arbitrary-unit"}}); err == nil {
		t.Fatal("arbitrary source name accepted")
	}
	// Missing local files are empty/unavailable, never created.
	opts2 := Options{Workspace: ws, OperatorLocal: true, AllowJournals: false, Now: func() time.Time { return now }}
	resp2, err := Query(context.Background(), opts2, Request{Sources: []string{"mirror", "update", "coordination", "scheduler-journal"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp2.Entries) != 0 {
		t.Fatalf("missing sources returned entries: %+v", resp2.Entries)
	}
	for _, s := range resp2.Sources {
		if s.Name == "scheduler-journal" && (s.Status != StatusDenied || s.Reason != "journal_local_cli_only") {
			t.Fatalf("journal should be denied when not CLI-enabled: %+v", s)
		}
	}
	entries, err := os.ReadDir(ws)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("read-only query created files in workspace: %v", entries)
	}
}

func TestCoordinationPermissionFailClosed(t *testing.T) {
	dir := t.TempDir()
	coordDir := filepath.Join(dir, "coordination")
	if err := os.MkdirAll(coordDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(coordDir, "history.json")
	if err := os.WriteFile(path, []byte(`[]`), 0o644); err != nil {
		t.Fatal(err)
	}
	// Make the wide mode explicit so the fixture does not depend on the
	// caller's umask (a private umask otherwise masks the 0644 write).
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	opts := Options{CoordinationPath: path, OperatorLocal: true, Now: time.Now}
	resp, err := Query(context.Background(), opts, Request{Sources: []string{"coordination"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Sources) != 1 || resp.Sources[0].Status != StatusUnavailable || resp.Sources[0].Reason != "unsafe_or_insecure_path" {
		t.Fatalf("wide-permission coordination file not refused: %+v", resp.Sources)
	}
}

func TestCoordinationRollingReaderCapsNewestThousand(t *testing.T) {
	dir := t.TempDir()
	coordDir := filepath.Join(dir, "coordination")
	if err := os.MkdirAll(coordDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(coordDir, "history.json")
	base := time.Now().UTC().Truncate(time.Second)
	recs := make([]coordinationRecord, 0, 1001)
	for i := 0; i < 1001; i++ {
		// Write newest-first in the fixture to prove the reader orders by ts
		// before applying the rolling 1000-record cap.
		ts := base.Add(-time.Duration(i) * time.Second)
		recs = append(recs, coordinationRecord{
			ID: fmt.Sprintf("coord-%04d", 1000-i), TS: formatTS(ts),
			ProjectID: FixedOmegaProjectID, Agent: "omega", Outcome: "completed",
			Summary: fmt.Sprintf("record-%04d", 1000-i),
		})
	}
	raw, _ := json.Marshal(recs)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	opts := Options{CoordinationPath: path, OperatorLocal: true, Now: func() time.Time { return base.Add(time.Minute) }}
	resp, err := Query(context.Background(), opts, Request{Sources: []string{"coordination"}, Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if !resp.Truncated || len(resp.Sources) != 1 || !resp.Sources[0].Truncated {
		t.Fatalf("1001-record source did not report rollover truncation: %+v", resp.Sources)
	}
	// Newest 1000 retained means the oldest record (coord-0000) is absent;
	// coord-0001..coord-1000 remain, newest coord-1000 first.
	if len(resp.Entries) != 5 || resp.Entries[0].ID != "coord-1000" || resp.Entries[4].ID != "coord-0996" {
		t.Fatalf("newest-first cap order = %+v", resp.Entries)
	}
	var seenOldest bool
	cursor := ""
	for {
		r, err := Query(context.Background(), opts, Request{Sources: []string{"coordination"}, Limit: 500, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range r.Entries {
			if e.ID == "coord-0000" {
				seenOldest = true
			}
		}
		if !r.HasMore {
			break
		}
		cursor = r.NextCursor
	}
	if seenOldest {
		t.Fatal("reader exposed the trimmed 1001st coordination record")
	}
}

func TestCoordinationOversizeFileFailsClosedWithoutRead(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "coordination")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "history.json")
	if err := os.WriteFile(path, []byte(`[]`), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxCoordinationFileBytes + 1); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	resp, err := Query(context.Background(), Options{CoordinationPath: path, OperatorLocal: true}, Request{Sources: []string{"coordination"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Sources) != 1 || resp.Sources[0].Status != StatusUnavailable || resp.Sources[0].Reason != "file_too_large" {
		t.Fatalf("oversize coordination status = %+v", resp.Sources)
	}
}

func TestSeverityThresholdFiltersAuditLevelsTruthfully(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "mpm.db")
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	testSchema(t, db)
	now := time.Now().UTC().Truncate(time.Second)
	base := now.Add(-time.Minute).Unix()
	for i, level := range []string{"debug", "info", "warning", "error", "fatal"} {
		if _, err := db.Exec(`INSERT INTO system_audit_log (id,level,component,message,created_at) VALUES (?,?,?,?,?)`,
			fmt.Sprintf("sev-%d", i), level, "test", "msg-"+level, base+int64(i)); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	ro, err := sql.Open("sqlite3", "file:"+dbPath+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	opts := Options{DB: ro, Now: func() time.Time { return now }}
	cases := []struct {
		sev     string
		wantLen int
	}{
		{"debug", 5},
		{"info", 4},
		{"warn", 3},
		{"error", 2},
		{"critical", 1},
	}
	for _, tc := range cases {
		resp, err := Query(context.Background(), opts, Request{Sources: []string{"audit"}, Severity: tc.sev, Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.Entries) != tc.wantLen {
			t.Fatalf("severity=%s entries=%d want=%d: %+v", tc.sev, len(resp.Entries), tc.wantLen, resp.Entries)
		}
		for _, e := range resp.Entries {
			if severityRank(e.Severity) < severityRank(tc.sev) {
				t.Fatalf("severity=%s returned %s entry: %+v", tc.sev, e.Severity, e)
			}
		}
	}
}
