package gateway

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/flowbyte-com/mpm-gateway/internal/audit"
	"github.com/flowbyte-com/mpm-gateway/internal/policy"
)

func logsTS(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000000Z") }

func logsResultDoc(t *testing.T, res *mcp.CallToolResult) map[string]interface{} {
	t.Helper()
	if res.IsError {
		t.Fatalf("omega_logs refused: %s", workingContextResultText(res))
	}
	var outer map[string]interface{}
	if err := json.Unmarshal([]byte(workingContextResultText(res)), &outer); err != nil {
		t.Fatalf("omega_logs outer JSON: %v: %s", err, workingContextResultText(res))
	}
	if outer["success"] != true || outer["operation"] != "omega_logs" {
		t.Fatalf("outer envelope = %+v", outer)
	}
	result, ok := outer["result"].(map[string]interface{})
	if !ok {
		t.Fatalf("missing result: %+v", outer)
	}
	return result
}

func TestOmegaLogsMergesGatewayAuditAndEnforcesScope(t *testing.T) {
	now := time.Now().UTC()
	backendPayload := map[string]interface{}{
		"success": true, "read_only": true, "generated_at": logsTS(now),
		"sources": []map[string]interface{}{
			{"name": "audit", "status": "ok", "scope": "host"},
			{"name": "gateway", "status": "unavailable", "reason": "gateway_audit_path_not_configured", "scope": "project"},
			{"name": "activation", "status": "ok", "scope": "project"},
		},
		"entries": []map[string]interface{}{
			{"ts": logsTS(now.Add(-100 * time.Second)), "source": "audit", "id": "audit-1", "severity": "error", "event": "audit.security", "message": "AUDIT_LOG_LINE", "scope": "host"},
			{"ts": logsTS(now.Add(-200 * time.Second)), "source": "activation", "id": "att-fixed", "severity": "error", "event": "activation.attempt", "message": "SECRET_BACKEND_LOG_MESSAGE", "project_id": fixedLogsProjectID, "agent": "omega", "scope": "project"},
			{"ts": logsTS(now.Add(-30 * time.Second)), "source": "activation", "id": "att-foreign", "severity": "error", "event": "activation.attempt", "message": "FOREIGN_PROJECT_LEAK", "project_id": "cpj-9999999999999999", "agent": "omega", "scope": "project"},
			{"ts": logsTS(now.Add(-20 * time.Second)), "source": "mirror", "id": "mirror-leak", "severity": "info", "event": "memory_created", "message": "MIRROR_LEAK", "scope": "local"},
			{"ts": logsTS(now.Add(-10 * time.Second)), "source": "gateway", "id": "spoof-gateway", "severity": "info", "event": "fake", "message": "SPOOF_GATEWAY", "scope": "project"},
		},
		"count": 5, "limit": 26, "has_more": false, "truncated": false,
	}
	rawPayload, _ := json.Marshal(backendPayload)
	be := &workingContextFakeBackend{fn: func(_ context.Context, call policy.BackendCall) (interface{}, error) {
		return mcp.NewToolResultText(string(rawPayload)), nil
	}}
	s, auditPath := workingContextServerWithOps(t, be, []string{"omega_logs"})
	// Prepopulate one gateway audit entry; the gateway-local source must merge it.
	seedEntry := audit.Entry{
		TS: now.Add(-50 * time.Second).Format(time.RFC3339Nano), Req: "req-old", Transport: "stdio",
		Operation: "mpm_get_memory", BackendTool: "mpm_memory", BackendAct: "show",
		OK: true, Ms: 5, InBytes: 10, OutBytes: 20, Outcome: audit.OutcomeCorrespondenceRead,
	}
	seedRaw, _ := json.Marshal(seedEntry)
	f, err := os.OpenFile(auditPath, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(append(seedRaw, '\n')); err != nil {
		t.Fatal(err)
	}
	f.Close()

	res := workingContextCall(t, s, "omega_logs", map[string]interface{}{})
	doc := logsResultDoc(t, res)
	if doc["success"] != true || doc["read_only"] != true {
		t.Fatalf("logs result flags = %+v", doc)
	}
	entries, _ := doc["entries"].([]interface{})
	if len(entries) != 3 {
		t.Fatalf("merged entries = %d, want 3: %+v", len(entries), entries)
	}
	text, _ := json.Marshal(doc)
	for _, forbidden := range []string{"FOREIGN_PROJECT_LEAK", "MIRROR_LEAK", "SPOOF_GATEWAY", "att-foreign", "mirror-leak"} {
		if strings.Contains(string(text), forbidden) {
			t.Fatalf("omega_logs leaked %q: %s", forbidden, text)
		}
	}
	if !strings.Contains(string(text), "req-old") || !strings.Contains(string(text), "audit-1") {
		t.Fatalf("expected merged gateway and backend entries: %s", text)
	}
	if be.count() != 1 {
		t.Fatalf("backend calls = %d", be.count())
	}
	p := be.calls[0].Params
	if p["project_id"] != fixedLogsProjectID || p["agent_id"] != "omega" ||
		p["source"] != "all" || p["limit"] != 26 {
		t.Fatalf("backend params = %+v", p)
	}
	// Source statuses: gateway is ok, activation is marked for omitted foreign content.
	var gwStatus, actStatus map[string]interface{}
	for _, raw := range doc["sources"].([]interface{}) {
		st := raw.(map[string]interface{})
		switch st["name"] {
		case "gateway":
			gwStatus = st
		case "activation":
			actStatus = st
		}
	}
	if gwStatus == nil || gwStatus["status"] != "ok" {
		t.Fatalf("gateway source status = %+v", gwStatus)
	}
	if actStatus == nil || actStatus["reason"] != "foreign_scope_omitted" {
		t.Fatalf("activation source status = %+v", actStatus)
	}
	// Gateway audit is metadata-only: log message content never enters it.
	auditRaw, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"AUDIT_LOG_LINE", "SECRET_BACKEND_LOG_MESSAGE"} {
		if strings.Contains(string(auditRaw), secret) {
			t.Fatalf("gateway audit leaked log content %q: %s", secret, auditRaw)
		}
	}
	entriesAudit := workingContextAuditEntries(t, auditPath)
	last := entriesAudit[len(entriesAudit)-1]
	if last.Operation != "omega_logs" || !last.OK || last.Outcome != audit.OutcomeLogsRead {
		t.Fatalf("omega_logs audit record = %+v", last)
	}
}

func TestOmegaLogsCursorPaginationByteCapAndRefusals(t *testing.T) {
	now := time.Now().UTC()
	// Cursor round-trip over gateway audit source only.
	be := &workingContextFakeBackend{fn: func(_ context.Context, _ policy.BackendCall) (interface{}, error) {
		return mcp.NewToolResultText(`{"success":true,"read_only":true,"sources":[{"name":"gateway","status":"unavailable","scope":"project"}],"entries":[],"count":0,"limit":2}`), nil
	}}
	s, auditPath := workingContextServerWithOps(t, be, []string{"omega_logs"})
	for i := 0; i < 2; i++ {
		e := audit.Entry{
			TS:  now.Add(-time.Duration(60*(i+1)) * time.Second).Format(time.RFC3339Nano),
			Req: "req-" + string(rune('a'+i)), Transport: "stdio", Operation: "mpm_history", OK: true,
		}
		raw, _ := json.Marshal(e)
		f, _ := os.OpenFile(auditPath, os.O_APPEND|os.O_WRONLY, 0600)
		if _, err := f.Write(append(raw, '\n')); err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
	// Audit file already contains the two seeded entries plus the omega_logs
	// record from the first call; the seeded entries are distinguishable by
	// their operation name. Request one entry at a time via source=gateway.
	first := logsResultDoc(t, workingContextCall(t, s, "omega_logs", map[string]interface{}{"source": "gateway", "limit": float64(1)}))
	firstEntries := first["entries"].([]interface{})
	if len(firstEntries) != 1 || first["has_more"] != true || first["next_cursor"] == "" {
		t.Fatalf("first gateway page = %+v", first)
	}
	firstID := firstEntries[0].(map[string]interface{})["id"].(string)
	second := logsResultDoc(t, workingContextCall(t, s, "omega_logs", map[string]interface{}{
		"source": "gateway", "limit": float64(1), "cursor": first["next_cursor"],
	}))
	secondEntries := second["entries"].([]interface{})
	if len(secondEntries) != 1 {
		t.Fatalf("second gateway page = %+v", second)
	}
	if secondEntries[0].(map[string]interface{})["id"].(string) == firstID {
		t.Fatalf("cursor returned duplicate gateway entry %q", firstID)
	}

	// Byte cap: backend returns many large entries; gateway trims below the
	// spill threshold and reports continuation.
	bigEntries := make([]map[string]interface{}, 0, 25)
	for i := 0; i < 25; i++ {
		bigEntries = append(bigEntries, map[string]interface{}{
			"ts": logsTS(now.Add(-time.Duration(i+10) * time.Second)), "source": "audit",
			"id": "big-" + string(rune('a'+i%26)), "severity": "info", "event": "bulk",
			"message": strings.Repeat("x", 700), "scope": "host",
		})
	}
	bigResp := map[string]interface{}{
		"success": true, "read_only": true, "generated_at": logsTS(now),
		"sources": []map[string]interface{}{{"name": "audit", "status": "ok", "scope": "host"}},
		"entries": bigEntries, "count": 25, "limit": 26, "has_more": false, "truncated": false,
	}
	bigRaw, _ := json.Marshal(bigResp)
	be.fn = func(_ context.Context, _ policy.BackendCall) (interface{}, error) {
		return mcp.NewToolResultText(string(bigRaw)), nil
	}
	big := workingContextCall(t, s, "omega_logs", map[string]interface{}{"source": "audit", "limit": float64(25)})
	if big.IsError {
		t.Fatalf("big logs refused: %s", workingContextResultText(big))
	}
	bigText := workingContextResultText(big)
	if len(bigText) > maxGatewayLogsBytes {
		t.Fatalf("gateway response %d exceeds cap %d", len(bigText), maxGatewayLogsBytes)
	}
	if strings.Contains(bigText, `"status":"spilled"`) || strings.Contains(bigText, `"pointer"`) {
		t.Fatalf("logs response spilled recursively: %s", bigText[:200])
	}
	var bigOuter map[string]interface{}
	_ = json.Unmarshal([]byte(bigText), &bigOuter)
	bigRes := bigOuter["result"].(map[string]interface{})
	if bigRes["truncated"] != true || bigRes["has_more"] != true || bigRes["next_cursor"] == "" {
		t.Fatalf("byte-capped page missing continuation: %+v", bigRes)
	}
	if len(bigRes["entries"].([]interface{})) >= 25 {
		t.Fatalf("byte cap did not trim entries: %+v", len(bigRes["entries"].([]interface{})))
	}

	// Overrides rejected before backend; explicit local-only source yields denied status.
	callsBefore := be.count()
	for name, args := range map[string]map[string]interface{}{
		"project":   {"project_id": "cpj-0000000000000000"},
		"agent":     {"agent_id": "alpha"},
		"path":      {"path": "/etc/passwd"},
		"unit":      {"unit": "ssh.service"},
		"backend":   {"backend": "mpm_memory"},
		"max_bytes": {"max_bytes": float64(999999)},
		"unknown":   {"bogus": "x"},
		"limit":     {"limit": float64(26)},
	} {
		res := workingContextCall(t, s, "omega_logs", args)
		if !res.IsError {
			t.Errorf("%s override accepted: %s", name, workingContextResultText(res))
		}
	}
	if be.count() != callsBefore {
		t.Fatalf("invalid requests reached backend: %d -> %d", callsBefore, be.count())
	}
	be.fn = func(_ context.Context, _ policy.BackendCall) (interface{}, error) {
		return mcp.NewToolResultText(`{"success":true,"read_only":true,"sources":[{"name":"mirror","status":"denied","reason":"operator_only","scope":"local"}],"entries":[],"count":0,"limit":2}`), nil
	}
	denied := logsResultDoc(t, workingContextCall(t, s, "omega_logs", map[string]interface{}{"source": "mirror"}))
	statuses := denied["sources"].([]interface{})
	if len(statuses) != 1 || statuses[0].(map[string]interface{})["status"] != "denied" ||
		statuses[0].(map[string]interface{})["reason"] != "operator_only" {
		t.Fatalf("mirror denied status = %+v", statuses)
	}
}

func TestOmegaLogsToolDefAndOutcome(t *testing.T) {
	if mutatingOperation("omega_logs") {
		t.Fatal("omega_logs must be read-only")
	}
	if outcomeFor("omega_logs", false) != "" || outcomeFor("omega_logs", true) != audit.OutcomeLogsRead {
		t.Fatalf("omega_logs outcomes: false=%q true=%q", outcomeFor("omega_logs", false), outcomeFor("omega_logs", true))
	}
	var tool *mcp.Tool
	defs := ToolDefs()
	for i := range defs {
		if defs[i].Name == "omega_logs" {
			tool = &defs[i]
		}
	}
	if tool == nil {
		t.Fatal("omega_logs missing from ToolDefs")
	}
	if tool.Annotations.ReadOnlyHint == nil || !*tool.Annotations.ReadOnlyHint {
		t.Fatal("omega_logs not marked read-only")
	}
	var schema map[string]interface{}
	if err := json.Unmarshal(tool.RawInputSchema, &schema); err != nil {
		t.Fatal(err)
	}
	if schema["additionalProperties"] != false {
		t.Fatal("omega_logs schema not strict")
	}
	props := schema["properties"].(map[string]interface{})
	for _, forbidden := range []string{"project_id", "agent_id", "path", "unit", "backend", "command", "workspace", "max_bytes"} {
		if _, ok := props[forbidden]; ok {
			t.Fatalf("omega_logs schema exposes forbidden override %q", forbidden)
		}
	}
	for _, want := range []string{"source", "severity", "since", "until", "session", "limit", "cursor"} {
		if _, ok := props[want]; !ok {
			t.Fatalf("omega_logs schema missing %q: %+v", want, props)
		}
	}
}

func TestOmegaLogsGatewayLocalTiePagination(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	ts := now.Add(-10 * time.Minute)
	be := &workingContextFakeBackend{fn: func(_ context.Context, _ policy.BackendCall) (interface{}, error) {
		return mcp.NewToolResultText(`{"success":true,"read_only":true,"sources":[{"name":"gateway","status":"unavailable","scope":"project"}],"entries":[],"count":0,"limit":3}`), nil
	}}
	s, auditPath := workingContextServerWithOps(t, be, []string{"omega_logs"})
	for i := 0; i < 12; i++ {
		e := audit.Entry{
			TS: ts.Format(time.RFC3339Nano), Req: "req-tie-" + string(rune('a'+i)),
			Transport: "stdio", Operation: "mpm_history", OK: true,
		}
		raw, _ := json.Marshal(e)
		f, err := os.OpenFile(auditPath, os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(append(raw, '\n')); err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
	seen := map[string]bool{}
	cursor := ""
	for pages := 0; ; pages++ {
		if pages > 30 {
			t.Fatal("gateway local pagination did not terminate")
		}
		args := map[string]interface{}{"source": "gateway", "limit": float64(2)}
		if cursor != "" {
			args["cursor"] = cursor
		}
		doc := logsResultDoc(t, workingContextCall(t, s, "omega_logs", args))
		for _, raw := range doc["entries"].([]interface{}) {
			id := raw.(map[string]interface{})["id"].(string)
			if seen[id] {
				t.Fatalf("duplicate gateway-local entry across pages: %s", id)
			}
			seen[id] = true
		}
		if doc["has_more"] != true {
			break
		}
		next, _ := doc["next_cursor"].(string)
		if next == "" {
			t.Fatal("has_more without next_cursor")
		}
		cursor = next
	}
	if len(seen) != 12 {
		t.Fatalf("gateway-local tie pagination saw %d unique entries, want 12", len(seen))
	}
}

func TestOmegaLogsMissingProvenanceFailsClosed(t *testing.T) {
	now := time.Now().UTC()
	t.Run("project sources require exact provenance while host metadata stays allowed", func(t *testing.T) {
		payload := map[string]interface{}{
			"success": true, "read_only": true, "generated_at": logsTS(now),
			"sources": []map[string]interface{}{
				{"name": "audit", "status": "ok", "scope": "host"},
				{"name": "watchdog", "status": "ok", "scope": "host"},
				{"name": "activation", "status": "ok", "scope": "project"},
				{"name": "coordination", "status": "ok", "scope": "project"},
			},
			"entries": []map[string]interface{}{
				{"ts": logsTS(now.Add(-5 * time.Minute)), "source": "audit", "id": "audit-host", "severity": "info", "message": "AUDIT_HOST_OK", "scope": "host"},
				{"ts": logsTS(now.Add(-4 * time.Minute)), "source": "watchdog", "id": "wd-host", "severity": "info", "message": "WATCHDOG_HOST_OK", "scope": "host"},
				{"ts": logsTS(now.Add(-3 * time.Minute)), "source": "activation", "id": "act-missing", "severity": "error", "message": "MISSING_ACTIVATION", "scope": "project"},
				{"ts": logsTS(now.Add(-2 * time.Minute)), "source": "coordination", "id": "coord-noagent", "severity": "error", "message": "MISSING_COORD", "project_id": fixedLogsProjectID, "scope": "project"},
				{"ts": logsTS(now.Add(-time.Minute)), "source": "audit", "id": "audit-foreign", "severity": "info", "message": "FOREIGN_AUDIT", "project_id": "cpj-9999999999999999", "scope": "host"},
			},
			"count": 5, "limit": 26, "has_more": false, "truncated": false,
		}
		raw, _ := json.Marshal(payload)
		be := &workingContextFakeBackend{fn: func(context.Context, policy.BackendCall) (interface{}, error) {
			return mcp.NewToolResultText(string(raw)), nil
		}}
		s, _ := workingContextServerWithOps(t, be, []string{"omega_logs"})
		doc := logsResultDoc(t, workingContextCall(t, s, "omega_logs", map[string]interface{}{}))
		text, _ := json.Marshal(doc)
		for _, forbidden := range []string{"MISSING_ACTIVATION", "MISSING_COORD", "FOREIGN_AUDIT", "coord-noagent", "act-missing"} {
			if strings.Contains(string(text), forbidden) {
				t.Fatalf("omega_logs returned missing/foreign provenance %q: %s", forbidden, text)
			}
		}
		for _, want := range []string{"AUDIT_HOST_OK", "WATCHDOG_HOST_OK"} {
			if !strings.Contains(string(text), want) {
				t.Fatalf("host metadata %q was over-dropped: %s", want, text)
			}
		}
		statuses := map[string]map[string]interface{}{}
		for _, rawStatus := range doc["sources"].([]interface{}) {
			st := rawStatus.(map[string]interface{})
			statuses[st["name"].(string)] = st
		}
		for _, name := range []string{"activation", "coordination"} {
			st := statuses[name]
			if st == nil || st["status"] != "denied" || st["reason"] != "missing_required_provenance" {
				t.Fatalf("%s status = %+v", name, st)
			}
		}
	})

	t.Run("exact session filter rejects absent session", func(t *testing.T) {
		payload := map[string]interface{}{
			"success": true, "read_only": true, "generated_at": logsTS(now),
			"sources": []map[string]interface{}{
				{"name": "audit", "status": "ok", "scope": "host"},
				{"name": "activation", "status": "ok", "scope": "project"},
				{"name": "invocations", "status": "ok", "scope": "host"},
			},
			"entries": []map[string]interface{}{
				{"ts": logsTS(now.Add(-3 * time.Minute)), "source": "audit", "id": "audit-nosess", "severity": "info", "message": "MISSING_SESSION_AUDIT", "scope": "host"},
				{"ts": logsTS(now.Add(-2 * time.Minute)), "source": "audit", "id": "audit-wrongsess", "severity": "info", "message": "FOREIGN_SESSION_AUDIT", "session_id": "other-session", "scope": "host"},
				{"ts": logsTS(now.Add(-time.Minute)), "source": "activation", "id": "act-nosess", "severity": "error", "message": "MISSING_SESSION_ACT", "project_id": fixedLogsProjectID, "agent": "omega", "scope": "project"},
				{"ts": logsTS(now), "source": "invocations", "id": "inv-nosess", "severity": "info", "message": "MISSING_SESSION_INV", "scope": "host"},
			},
			"count": 4, "limit": 26, "has_more": false, "truncated": false,
		}
		raw, _ := json.Marshal(payload)
		be := &workingContextFakeBackend{fn: func(context.Context, policy.BackendCall) (interface{}, error) {
			return mcp.NewToolResultText(string(raw)), nil
		}}
		s, _ := workingContextServerWithOps(t, be, []string{"omega_logs"})
		doc := logsResultDoc(t, workingContextCall(t, s, "omega_logs", map[string]interface{}{
			"session": "gw-sess", "limit": float64(25),
		}))
		text, _ := json.Marshal(doc)
		for _, forbidden := range []string{"MISSING_SESSION_AUDIT", "FOREIGN_SESSION_AUDIT", "MISSING_SESSION_ACT", "MISSING_SESSION_INV"} {
			if strings.Contains(string(text), forbidden) {
				t.Fatalf("exact session filter returned %q: %s", forbidden, text)
			}
		}
		if entries, _ := doc["entries"].([]interface{}); len(entries) != 0 {
			t.Fatalf("exact session filter returned entries: %+v", entries)
		}
	})
}

func TestOmegaLogsNoncanonicalCursorDoesNotDuplicate(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	ts := now.Add(-5 * time.Minute)
	be := &workingContextFakeBackend{fn: func(context.Context, policy.BackendCall) (interface{}, error) {
		return mcp.NewToolResultText(`{"success":true,"read_only":true,"sources":[],"entries":[],"count":0,"limit":2}`), nil
	}}
	s, auditPath := workingContextServerWithOps(t, be, []string{"omega_logs"})
	e := audit.Entry{
		TS: ts.Format(time.RFC3339Nano), Req: "req-canon",
		Transport: "stdio", Operation: "mpm_history", OK: true,
	}
	raw, _ := json.Marshal(e)
	f, err := os.OpenFile(auditPath, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(append(raw, '\n')); err != nil {
		t.Fatal(err)
	}
	f.Close()
	first := logsResultDoc(t, workingContextCall(t, s, "omega_logs", map[string]interface{}{"source": "gateway", "limit": float64(1)}))
	firstEntries := first["entries"].([]interface{})
	if len(firstEntries) != 1 {
		t.Fatalf("first page = %+v", first)
	}
	firstID := firstEntries[0].(map[string]interface{})["id"].(string)
	parsed, err := time.Parse(time.RFC3339Nano, ts.Format(time.RFC3339Nano))
	if err != nil {
		t.Fatal(err)
	}
	rawCursor, _ := json.Marshal(map[string]interface{}{
		"v": 1, "ts": parsed.UTC().Format(time.RFC3339), "source": "gateway", "id": firstID,
	})
	cursor := base64.RawURLEncoding.EncodeToString(rawCursor)
	second := logsResultDoc(t, workingContextCall(t, s, "omega_logs", map[string]interface{}{
		"source": "gateway", "limit": float64(1), "cursor": cursor,
	}))
	if entries, _ := second["entries"].([]interface{}); len(entries) != 0 {
		t.Fatalf("equivalent noncanonical timestamp cursor duplicated entry: %+v", entries)
	}
}
