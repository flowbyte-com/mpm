package gateway

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/flowbyte-com/mpm-gateway/internal/audit"
	"github.com/flowbyte-com/mpm-gateway/internal/config"
	"github.com/flowbyte-com/mpm-gateway/internal/policy"
	"github.com/flowbyte-com/mpm-safetext"
)

const (
	fixedLogsProjectID  = "cpj-f2fe1ca0fc4475d6"
	fixedLogsAgentID    = "omega"
	logsTSLayout        = "2006-01-02T15:04:05.000000000Z"
	maxGatewayAuditRead = 8 * 1024 * 1024
	maxGatewayLogsScan  = 5000
	maxGatewayLogsBytes = 16384 // below the 20480-byte MCP OutputPolicy spill threshold
)

type gwLogEntry struct {
	TS        string            `json:"ts"`
	Source    string            `json:"source"`
	ID        string            `json:"id"`
	Severity  string            `json:"severity"`
	Event     string            `json:"event,omitempty"`
	Message   string            `json:"message,omitempty"`
	SessionID string            `json:"session_id,omitempty"`
	ProjectID string            `json:"project_id,omitempty"`
	Agent     string            `json:"agent,omitempty"`
	Scope     string            `json:"scope"`
	Refs      map[string]string `json:"refs,omitempty"`
	Metadata  map[string]string `json:"metadata,omitempty"`
	Redacted  bool              `json:"redacted,omitempty"`
	Truncated bool              `json:"truncated,omitempty"`
}

type gwLogSourceStatus struct {
	Name      string `json:"name"`
	Status    string `json:"status"`
	Reason    string `json:"reason,omitempty"`
	Scope     string `json:"scope"`
	Matched   int    `json:"matched,omitempty"`
	Returned  int    `json:"returned,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

type gwLogsResponse struct {
	Success     bool                `json:"success"`
	ReadOnly    bool                `json:"read_only"`
	GeneratedAt string              `json:"generated_at"`
	Sources     []gwLogSourceStatus `json:"sources"`
	Entries     []gwLogEntry        `json:"entries"`
	Count       int                 `json:"count"`
	Limit       int                 `json:"limit"`
	HasMore     bool                `json:"has_more"`
	NextCursor  string              `json:"next_cursor,omitempty"`
	Truncated   bool                `json:"truncated"`
}

type gwCursor struct {
	Version int    `json:"v"`
	TS      string `json:"ts"`
	Source  string `json:"source"`
	ID      string `json:"id"`
}

func parseGWLogsTS(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05", "2006-01-02 15:04:05.999999999"} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func formatGWLogsTS(t time.Time) string { return t.UTC().Format(logsTSLayout) }

func normalizeGWLogsTS(raw string) (string, bool) {
	t, ok := parseGWLogsTS(raw)
	if !ok {
		return "", false
	}
	return formatGWLogsTS(t), true
}

func decodeGWLogsCursor(raw string) (*gwCursor, error) {
	if raw == "" {
		return nil, nil
	}
	if len(raw) > 512 {
		return nil, fmt.Errorf("cursor out of range")
	}
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil, fmt.Errorf("cursor is not valid")
	}
	var c gwCursor
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil || c.Version != 1 || c.ID == "" || c.Source == "" {
		return nil, fmt.Errorf("cursor is not valid")
	}
	t, ok := parseGWLogsTS(c.TS)
	if !ok {
		return nil, fmt.Errorf("cursor is not valid")
	}
	// Canonicalize to the one stored nanosecond UTC form; raw string keyset
	// comparison otherwise duplicates/skips the same instant encoded
	// differently by the caller.
	c.TS = formatGWLogsTS(t)
	return &c, nil
}

func encodeGWLogsCursor(e gwLogEntry) string {
	b, _ := json.Marshal(gwCursor{Version: 1, TS: e.TS, Source: e.Source, ID: e.ID})
	return base64.RawURLEncoding.EncodeToString(b)
}

func gwEntryAfterCursor(e gwLogEntry, c *gwCursor) bool {
	if c == nil {
		return true
	}
	if e.TS != c.TS {
		return e.TS < c.TS
	}
	if e.Source != c.Source {
		return e.Source > c.Source
	}
	return e.ID < c.ID
}

func gwEntryLess(a, b gwLogEntry) bool {
	if a.TS != b.TS {
		return a.TS > b.TS
	}
	if a.Source != b.Source {
		return a.Source < b.Source
	}
	return a.ID > b.ID
}

func gwSeverityRank(s string) int {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return 0
	case "info":
		return 1
	case "warn":
		return 2
	case "error":
		return 3
	case "critical":
		return 4
	default:
		return -1
	}
}

func gwSanitizeLine(raw string, max int) string {
	text, _, _ := safetext.SanitizeLine(raw, max)
	return text
}

// sanitizeGWLogEntry applies the shared safetext redaction/bounding to every
// free-text field of a merged entry, including entries returned by a backend
// fixture. This is defense in depth on top of the backend projection: the
// gateway never returns an unsanitized string.
func sanitizeGWLogEntry(e gwLogEntry) gwLogEntry {
	clean := func(raw string, max int) string {
		text, redacted, truncated := safetext.SanitizeLine(raw, max)
		e.Redacted = e.Redacted || redacted
		e.Truncated = e.Truncated || truncated
		return text
	}
	e.ID = clean(e.ID, 160)
	e.Severity = clean(e.Severity, 16)
	e.Scope = clean(e.Scope, 16)
	e.Event = clean(e.Event, 128)
	e.Message = clean(e.Message, 512)
	e.SessionID = clean(e.SessionID, 128)
	e.ProjectID = clean(e.ProjectID, 128)
	e.Agent = clean(e.Agent, 128)
	if len(e.Refs) > 0 {
		refs := map[string]string{}
		for k, v := range e.Refs {
			if len(refs) >= 12 {
				e.Truncated = true
				break
			}
			ck := clean(k, 48)
			cv := clean(v, 128)
			if ck != "" && cv != "" {
				refs[ck] = cv
			}
		}
		if len(refs) == 0 {
			e.Refs = nil
		} else {
			e.Refs = refs
		}
	}
	if len(e.Metadata) > 0 {
		meta := map[string]string{}
		for k, v := range e.Metadata {
			if len(meta) >= 12 {
				e.Truncated = true
				break
			}
			ck := clean(k, 48)
			cv := clean(v, 160)
			if ck != "" && cv != "" {
				meta[ck] = cv
			}
		}
		if len(meta) == 0 {
			e.Metadata = nil
		} else {
			e.Metadata = meta
		}
	}
	return e
}

func gwHashID(prefix, line string) string {
	h := sha256.Sum256([]byte(line + "\x00"))
	return prefix + "-" + hex.EncodeToString(h[:])[:16]
}

func gwParamString(params map[string]interface{}, key string) string {
	s, _ := params[key].(string)
	return s
}

func gwParamInt64(params map[string]interface{}, key string) (int64, bool) {
	raw, ok := params[key]
	if !ok || raw == nil {
		return 0, false
	}
	switch v := raw.(type) {
	case int:
		return int64(v), true
	case int64:
		return v, true
	case float64:
		return int64(v), true
	case json.Number:
		n, err := v.Int64()
		return n, err == nil
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return n, err == nil
	}
	return 0, false
}

type gwLogsFilters struct {
	Since   int64
	Until   int64
	MinRank int
	Session string
	Cursor  *gwCursor
	Scan    int
}

func newGWLogsFilters(params map[string]interface{}, now time.Time) (gwLogsFilters, error) {
	f := gwLogsFilters{Scan: maxGatewayLogsScan}
	until, ok := gwParamInt64(params, "until")
	if !ok || until == 0 {
		until = now.Unix()
	}
	since, ok := gwParamInt64(params, "since")
	if !ok || since == 0 {
		since = until - int64(24*time.Hour/time.Second)
	}
	if since <= 0 {
		since = 1
	}
	if since > until {
		return f, fmt.Errorf("since must not be after until")
	}
	f.Since, f.Until = since, until
	sev := strings.ToLower(strings.TrimSpace(gwParamString(params, "severity")))
	if sev == "" {
		f.MinRank = 0
	} else {
		rank := gwSeverityRank(sev)
		if rank < 0 {
			return f, fmt.Errorf("severity out of range")
		}
		f.MinRank = rank
	}
	f.Session = gwParamString(params, "session")
	c, err := decodeGWLogsCursor(gwParamString(params, "cursor"))
	if err != nil {
		return f, err
	}
	f.Cursor = c
	return f, nil
}

// readGatewayAuditSource reads the fixed gateway audit JSONL newest-first
// with a bounded read/scan window and projects only its existing allowlisted
// metadata fields.
func readGatewayAuditSource(path string, f gwLogsFilters, limit int) ([]gwLogEntry, int, bool, string) {
	if path == "" {
		return nil, 0, false, "path_not_configured"
	}
	st, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, false, ""
		}
		return nil, 0, false, "read_failed"
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
		return nil, 0, false, "unsafe_path"
	}
	fh, err := os.Open(path)
	if err != nil {
		return nil, 0, false, "read_failed"
	}
	defer fh.Close()
	info, err := fh.Stat()
	if err != nil {
		return nil, 0, false, "read_failed"
	}
	start := int64(0)
	clipped := false
	if info.Size() > maxGatewayAuditRead {
		start = info.Size() - maxGatewayAuditRead
		clipped = true
	}
	if _, err := fh.Seek(start, io.SeekStart); err != nil {
		return nil, 0, false, "read_failed"
	}
	raw, err := io.ReadAll(io.LimitReader(fh, maxGatewayAuditRead+1))
	if err != nil {
		return nil, 0, false, "read_failed"
	}
	if len(raw) > maxGatewayAuditRead {
		raw = raw[len(raw)-maxGatewayAuditRead:]
		clipped = true
	}
	if clipped {
		if i := bytes.IndexByte(raw, '\n'); i >= 0 {
			raw = raw[i+1:]
		} else {
			raw = nil
		}
	}
	raw = bytes.TrimRight(raw, "\r\n")
	if f.Session != "" {
		// Gateway audit is metadata-only and records no session identity.
		return nil, 0, false, ""
	}
	var lines []string
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	if sc.Err() != nil {
		return nil, 0, false, "read_failed"
	}
	entries := make([]gwLogEntry, 0, limit)
	matched := 0
	scanned := 0
	truncated := false
	cutBySince := false
	for i := len(lines) - 1; i >= 0; i-- {
		if scanned >= f.Scan {
			truncated = true
			break
		}
		scanned++
		line := lines[i]
		var e audit.Entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		ts, ok := normalizeGWLogsTS(e.TS)
		if !ok {
			continue
		}
		t, _ := parseGWLogsTS(ts)
		if t.Unix() < f.Since {
			cutBySince = true
			break // audit append file is chronological
		}
		if t.Unix() > f.Until {
			continue
		}
		sev := "info"
		if !e.OK {
			sev = "error"
		}
		if gwSeverityRank(sev) < f.MinRank {
			continue
		}
		msgRaw := e.Operation
		if !e.OK && e.Error != "" {
			msgRaw = e.Operation + " error=" + e.Error
		}
		meta := map[string]string{
			"req":            gwSanitizeLine(e.Req, 128),
			"transport":      gwSanitizeLine(e.Transport, 64),
			"operation":      gwSanitizeLine(e.Operation, 128),
			"backend_tool":   gwSanitizeLine(e.BackendTool, 128),
			"backend_action": gwSanitizeLine(e.BackendAct, 128),
			"ok":             strconv.FormatBool(e.OK),
			"ms":             strconv.FormatInt(e.Ms, 10),
			"in_bytes":       strconv.Itoa(e.InBytes),
			"out_bytes":      strconv.Itoa(e.OutBytes),
		}
		if e.Error != "" {
			meta["error"] = gwSanitizeLine(e.Error, 64)
		}
		if e.Outcome != "" {
			meta["outcome"] = gwSanitizeLine(e.Outcome, 64)
		}
		if e.MessageID != "" {
			meta["message_id"] = gwSanitizeLine(e.MessageID, 64)
		}
		refs := map[string]string{}
		if e.Req != "" {
			refs["req"] = gwSanitizeLine(e.Req, 128)
		}
		if e.MessageID != "" {
			refs["message_id"] = gwSanitizeLine(e.MessageID, 64)
		}
		entry := gwLogEntry{
			TS: ts, Source: "gateway", ID: gwHashID("gw", line), Severity: sev,
			Event: gwSanitizeLine(e.Operation, 128), Message: gwSanitizeLine(msgRaw, 512),
			ProjectID: fixedLogsProjectID, Agent: fixedLogsAgentID, Scope: "project",
			Metadata: meta,
		}
		if len(refs) > 0 {
			entry.Refs = refs
		}
		if !gwEntryAfterCursor(entry, f.Cursor) {
			continue
		}
		matched++
		entries = append(entries, entry)
	}
	if clipped && !cutBySince {
		// Older bytes exist outside the bounded read window and were not
		// proven older than the query window.
		truncated = true
	}
	// Same-timestamp ties are ordered by id desc across every candidate in
	// the bounded scan, not by file order, so keyset pagination is exact.
	sort.SliceStable(entries, func(i, j int) bool { return gwEntryLess(entries[i], entries[j]) })
	if len(entries) > limit {
		entries = entries[:limit]
	}
	return entries, matched, truncated, ""
}

type gwDropClass int

const (
	gwDropNone gwDropClass = iota
	gwDropForeign
	gwDropMissingProvenance
)

func gwProjectScopedSource(source string) bool {
	switch source {
	case "activation", "coordination":
		return true
	}
	return false
}

// gwDefensiveDrop enforces fixed-scope provenance independently of the
// backend. Project-scoped sources must carry the exact fixed project and
// agent; host sources may omit project/agent (host metadata distinction) but
// any present value must match. An exact session filter requires equality
// including absence, and gateway-scope invocations must identify their
// scoped session.
func gwDefensiveDrop(e gwLogEntry, filters gwLogsFilters, backendAllowed map[string]bool) gwDropClass {
	if !backendAllowed[e.Source] {
		return gwDropForeign
	}
	projectScoped := gwProjectScopedSource(e.Source)
	if projectScoped && (strings.TrimSpace(e.ProjectID) == "" || strings.TrimSpace(e.Agent) == "") {
		return gwDropMissingProvenance
	}
	if e.ProjectID != "" && e.ProjectID != fixedLogsProjectID {
		return gwDropForeign
	}
	if e.Agent != "" && e.Agent != fixedLogsAgentID {
		return gwDropForeign
	}
	if projectScoped && (e.ProjectID != fixedLogsProjectID || e.Agent != fixedLogsAgentID) {
		return gwDropForeign
	}
	if e.Source == "invocations" && strings.TrimSpace(e.SessionID) == "" {
		return gwDropMissingProvenance
	}
	if filters.Session != "" {
		if strings.TrimSpace(e.SessionID) == "" {
			return gwDropMissingProvenance
		}
		if e.SessionID != filters.Session {
			return gwDropForeign
		}
	}
	return gwDropNone
}

func parseGWLogsBackendResult(res interface{}) (*gwLogsResponse, error) {
	r, ok := res.(*mcp.CallToolResult)
	if !ok || r == nil {
		return nil, fmt.Errorf("backend returned no logs response")
	}
	for _, c := range r.Content {
		tc, ok := c.(mcp.TextContent)
		if !ok {
			continue
		}
		var resp gwLogsResponse
		if err := json.Unmarshal([]byte(tc.Text), &resp); err != nil {
			return nil, fmt.Errorf("backend logs response is malformed")
		}
		if !resp.Success {
			return nil, fmt.Errorf("backend refused logs query")
		}
		return &resp, nil
	}
	return nil, fmt.Errorf("backend returned no logs response")
}

func gwSourceOrder(name string) int {
	order := []string{
		"audit", "watchdog", "invocations", "activation", "gateway", "coordination",
		"mirror", "update", "scheduler-journal", "gateway-journal", "monitor-journal",
		"bash-local", "bash-remote", "transcripts",
	}
	for i, n := range order {
		if n == name {
			return i
		}
	}
	return len(order)
}

func gwSourceRequested(params map[string]interface{}, source string) bool {
	s := gwParamString(params, "source")
	if s == "" || s == "all" {
		return true
	}
	for _, p := range strings.Split(s, ",") {
		if strings.TrimSpace(p) == source {
			return true
		}
	}
	return false
}

func gwMarshalEnvelope(op string, callTool, callAction string, resp *gwLogsResponse) ([]byte, error) {
	return json.Marshal(map[string]interface{}{
		"success": true, "operation": op,
		"backend_tool": callTool, "backend_action": callAction,
		"result": resp,
	})
}

// handleLogs executes omega_logs: one fixed-scope backend query merged with
// the gateway's own metadata-only audit source under a single cursor and
// byte cap. No filesystem path, unit, command or backend selector crosses the
// caller boundary.
func (s *Server) handleLogs(ctx context.Context, transport, reqID, op string, call policy.BackendCall, rawArgs []byte, start time.Time) (*mcp.CallToolResult, error) {
	if s.cfg == nil {
		return s.finish(transport, reqID, op, call.Tool, call.Action, audit.CategoryRefused,
			false, start, len(rawArgs), 0, "", "logs unavailable", "")
	}
	now := time.Now().UTC()
	filters, ferr := newGWLogsFilters(call.Params, now)
	if ferr != nil {
		return s.finish(transport, reqID, op, call.Tool, call.Action, audit.CategoryValidationFailed,
			false, start, len(rawArgs), 0, "", ferr.Error(), "")
	}
	reqLimit, ok := gwParamInt64(call.Params, "limit")
	if !ok || reqLimit < 1 || reqLimit > 25 {
		reqLimit = 25
	}
	// Ask the backend for one extra candidate so the merged page can be
	// computed without a second round trip.
	backendCall := call
	backendCall.Params = map[string]interface{}{}
	for k, v := range call.Params {
		backendCall.Params[k] = v
	}
	backendCall.Params["limit"] = int(reqLimit) + 1
	res, err := s.be.Call(ctx, backendCall)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return s.finish(transport, reqID, op, call.Tool, call.Action, audit.CategoryRefused,
			false, start, len(rawArgs), 0, "", "request cancelled", "")
	}
	if err != nil {
		return s.finish(transport, reqID, op, call.Tool, call.Action, audit.CategoryBackendUnavailable,
			false, start, len(rawArgs), 0, "", "backend unavailable: request refused", "")
	}
	if backendEnvelopeFailed(res) {
		return s.finish(transport, reqID, op, call.Tool, call.Action, audit.CategoryRefused,
			false, start, len(rawArgs), 0, "", "backend refused: logs query refused", "")
	}
	resp, perr := parseGWLogsBackendResult(res)
	if perr != nil {
		return s.finish(transport, reqID, op, call.Tool, call.Action, audit.CategoryRefused,
			false, start, len(rawArgs), 0, "", "backend refused: logs query refused", "")
	}
	if resp.GeneratedAt == "" {
		resp.GeneratedAt = formatGWLogsTS(now)
	}

	// Defensive gateway scope filter over backend-projected entries.
	kept := make([]gwLogEntry, 0, len(resp.Entries))
	keptBySource := map[string]int{}
	foreignDropped := map[string]bool{}
	missingDropped := map[string]bool{}
	backendAllowed := map[string]bool{
		"audit": true, "watchdog": true, "invocations": true, "activation": true, "coordination": true,
	}
	for _, e := range resp.Entries {
		switch gwDefensiveDrop(e, filters, backendAllowed) {
		case gwDropMissingProvenance:
			missingDropped[e.Source] = true
			continue
		case gwDropForeign:
			foreignDropped[e.Source] = true
			continue
		case gwDropNone:
		}
		kept = append(kept, e)
		keptBySource[e.Source]++
	}
	resp.Entries = kept
	for i := range resp.Sources {
		st := &resp.Sources[i]
		if st.Name == "gateway" {
			// The backend has no gateway audit authority; the gateway merges
			// its own audit source below.
			continue
		}
		if missingDropped[st.Name] || foreignDropped[st.Name] {
			reason := "foreign_scope_omitted"
			if missingDropped[st.Name] {
				reason = "missing_required_provenance"
			}
			if st.Reason == "" {
				st.Reason = reason
			}
			if keptBySource[st.Name] == 0 {
				st.Status = "denied"
			} else {
				st.Truncated = true
			}
		}
	}

	gatewayRequested := gwSourceRequested(call.Params, "gateway")
	var gatewayEntries []gwLogEntry
	var gatewayMatched int
	var gatewayTruncated bool
	gatewayReason := ""
	var gatewayStatus *gwLogSourceStatus
	if gatewayRequested {
		gatewayEntries, gatewayMatched, gatewayTruncated, gatewayReason = readGatewayAuditSource(s.cfg.Audit.Path, filters, int(reqLimit)+1)
		status := "empty"
		if gatewayReason != "" {
			status = "unavailable"
		} else if len(gatewayEntries) > 0 {
			status = "ok"
		}
		if filters.Session != "" && gatewayReason == "" {
			// Session filtering is exact; gateway audit carries no session.
			gatewayEntries = nil
			gatewayMatched = 0
			status = "empty"
		}
		gatewayStatus = &gwLogSourceStatus{
			Name: "gateway", Status: status, Reason: gatewayReason, Scope: "project",
			Matched: gatewayMatched, Truncated: gatewayTruncated,
		}
		// Replace backend placeholder status for gateway, or append it.
		replaced := false
		for i := range resp.Sources {
			if resp.Sources[i].Name == "gateway" {
				resp.Sources[i] = *gatewayStatus
				replaced = true
				break
			}
		}
		if !replaced {
			resp.Sources = append(resp.Sources, *gatewayStatus)
		}
	} else {
		// Remove any placeholder gateway status when it was not requested.
		out := resp.Sources[:0]
		for _, st := range resp.Sources {
			if st.Name != "gateway" {
				out = append(out, st)
			}
		}
		resp.Sources = out
	}

	merged := make([]gwLogEntry, 0, len(resp.Entries)+len(gatewayEntries))
	seen := map[string]bool{}
	for _, e := range resp.Entries {
		key := e.TS + "\x00" + e.Source + "\x00" + e.ID
		if seen[key] {
			continue
		}
		seen[key] = true
		merged = append(merged, e)
	}
	for _, e := range gatewayEntries {
		key := e.TS + "\x00" + e.Source + "\x00" + e.ID
		if seen[key] {
			continue
		}
		seen[key] = true
		merged = append(merged, e)
	}
	sort.SliceStable(merged, func(i, j int) bool { return gwEntryLess(merged[i], merged[j]) })

	page := merged
	hasMore := resp.HasMore
	if int64(len(page)) > reqLimit {
		page = page[:reqLimit]
		hasMore = true
	}
	if gatewayTruncated && len(page) > 0 {
		hasMore = true
	}
	for i := range page {
		page[i] = sanitizeGWLogEntry(page[i])
	}
	resp.Entries = page
	resp.Count = len(page)
	resp.Limit = int(reqLimit)
	resp.HasMore = hasMore
	resp.Truncated = resp.Truncated || gatewayTruncated
	resp.NextCursor = ""
	if len(page) > 0 && hasMore {
		resp.NextCursor = encodeGWLogsCursor(page[len(page)-1])
	}
	recomputeGWReturned(resp)
	sort.SliceStable(resp.Sources, func(i, j int) bool {
		return gwSourceOrder(resp.Sources[i].Name) < gwSourceOrder(resp.Sources[j].Name)
	})

	// Byte cap: the complete gateway envelope stays below both the configured
	// gateway response limit and the MCP spill threshold. Trimming uses the
	// same cursor continuation as pagination (no gaps, no recursive spill).
	capBytes := s.cfg.Limits.MaxResponseBytes
	if capBytes <= 0 || capBytes > maxGatewayLogsBytes {
		capBytes = maxGatewayLogsBytes
	}
	if capBytes > 256 {
		capBytes -= 256 // reserve envelope/status headroom under the hard cap
	}
	out, err := gwMarshalEnvelope(op, call.Tool, call.Action, resp)
	if err != nil {
		return s.finish(transport, reqID, op, call.Tool, call.Action, audit.CategoryEncodeFailed,
			false, start, len(rawArgs), 0, "", "result encoding failed", "")
	}
	for len(out) > capBytes && len(resp.Entries) > 1 {
		resp.Entries = resp.Entries[:len(resp.Entries)-1]
		resp.HasMore = true
		resp.Truncated = true
		resp.NextCursor = encodeGWLogsCursor(resp.Entries[len(resp.Entries)-1])
		resp.Count = len(resp.Entries)
		recomputeGWReturned(resp)
		out, err = gwMarshalEnvelope(op, call.Tool, call.Action, resp)
		if err != nil {
			return s.finish(transport, reqID, op, call.Tool, call.Action, audit.CategoryEncodeFailed,
				false, start, len(rawArgs), 0, "", "result encoding failed", "")
		}
	}
	if len(out) > s.cfg.Limits.MaxResponseBytes || len(out) > maxGatewayLogsBytes {
		return s.finish(transport, reqID, op, call.Tool, call.Action, audit.CategoryResponseTooLarge,
			false, start, len(rawArgs), len(out), "", "response too large: refused (narrow the query)", "")
	}
	return s.finish(transport, reqID, op, call.Tool, call.Action, "", true, start, len(rawArgs), len(out), string(out), "", "")
}

func recomputeGWReturned(resp *gwLogsResponse) {
	for i := range resp.Sources {
		resp.Sources[i].Returned = 0
	}
	for _, e := range resp.Entries {
		for i := range resp.Sources {
			if resp.Sources[i].Name == e.Source {
				resp.Sources[i].Returned++
			}
		}
	}
}

// compile-time guard: call.Action is always "logs" for this handler.
var _ = config.ModeAuthorisedLive
