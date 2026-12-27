package logs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

type queryState struct {
	opts    Options
	req     Request
	now     time.Time
	since   int64
	until   int64
	minRank int
	cursor  *cursorKey
	sources []string
	maxScan int
}

type fetchResult struct {
	status  SourceStatus
	entries []Entry
}

// Query executes one bounded, read-only query over the fixed source registry.
func Query(ctx context.Context, opts Options, req Request) (*Response, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	st, err := prepare(opts, req)
	if err != nil {
		return nil, err
	}
	return executeQuery(ctx, st)
}

func prepare(opts Options, req Request) (*queryState, error) {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.MaxScan <= 0 {
		opts.MaxScan = DefaultMaxScan
	}
	if opts.DefaultLimit <= 0 {
		opts.DefaultLimit = DefaultLimit
	}
	if opts.MaxLimit <= 0 {
		opts.MaxLimit = MaxLimit
	}
	if opts.GatewayScope {
		if opts.FixedProjectID == "" {
			opts.FixedProjectID = FixedOmegaProjectID
		}
		if opts.FixedProjectID != FixedOmegaProjectID {
			return nil, fmt.Errorf("gateway logs requires the fixed Omega project identity")
		}
	}
	now := opts.Now().UTC()
	if req.Limit == 0 {
		req.Limit = opts.DefaultLimit
	}
	if req.Limit < 1 || req.Limit > opts.MaxLimit {
		return nil, fmt.Errorf("limit out of range (1..%d)", opts.MaxLimit)
	}
	if req.MaxBytes == 0 {
		req.MaxBytes = DefaultMaxBytes
	}
	if req.MaxBytes < 2048 {
		return nil, fmt.Errorf("max bytes too small (minimum 2048)")
	}
	if req.MaxBytes > 4*1024*1024 {
		req.MaxBytes = 4 * 1024 * 1024
	}
	minSev, ok := normalizeSeverityInput(req.Severity)
	if !ok {
		return nil, fmt.Errorf("severity must be one of debug|info|warn|error|critical")
	}
	since := req.Since
	until := req.Until
	if since < 0 || until < 0 {
		return nil, fmt.Errorf("since/until must be positive epoch seconds")
	}
	if until == 0 {
		until = now.Unix()
	}
	if since == 0 {
		since = until - int64(DefaultWindow/time.Second)
	}
	if since <= 0 {
		since = 1
	}
	if since > until {
		return nil, fmt.Errorf("since must not be after until")
	}
	req.Since, req.Until = since, until
	if req.Session != "" {
		if len(req.Session) > MaxFieldBytes || !controlFree(req.Session) || strings.ContainsAny(req.Session, " \t\r\n") {
			return nil, fmt.Errorf("session must be a bounded exact identifier")
		}
	}
	if req.ProjectID != "" && (len(req.ProjectID) > MaxFieldBytes || !controlFree(req.ProjectID)) {
		return nil, fmt.Errorf("project_id must be a bounded identifier")
	}
	if req.AgentID != "" && (len(req.AgentID) > MaxFieldBytes || !controlFree(req.AgentID)) {
		return nil, fmt.Errorf("agent_id must be a bounded identifier")
	}
	if opts.GatewayScope {
		if req.ProjectID != "" && req.ProjectID != opts.FixedProjectID {
			return nil, fmt.Errorf("project_id is fixed by trusted gateway scope")
		}
		if req.AgentID != "" && req.AgentID != FixedOmegaAgentID {
			return nil, fmt.Errorf("agent_id is fixed by trusted gateway scope")
		}
		req.ProjectID = opts.FixedProjectID
		req.AgentID = FixedOmegaAgentID
	}
	cursor, err := decodeCursor(req.Cursor)
	if err != nil {
		return nil, err
	}
	if cursor != nil {
		if _, ok := parseTS(cursor.TS); !ok {
			return nil, fmt.Errorf("cursor timestamp is invalid")
		}
	}
	sources, err := resolveSources(opts, req.Sources)
	if err != nil {
		return nil, err
	}
	return &queryState{
		opts: opts, req: req, now: now, since: since, until: until,
		minRank: severityRank(minSev), cursor: cursor, sources: sources,
		maxScan: opts.MaxScan,
	}, nil
}

func resolveSources(opts Options, requested []string) ([]string, error) {
	defaults := DefaultSourcesFor(opts)
	if len(requested) == 0 {
		return CanonicalSourceOrder(defaults), nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(name string) error {
		name = strings.TrimSpace(name)
		if name == "" {
			return nil
		}
		if name == "all" {
			for _, d := range defaults {
				if !seen[d] {
					seen[d] = true
					out = append(out, d)
				}
			}
			return nil
		}
		if !IsKnownSource(name) {
			return fmt.Errorf("unknown source %q (use mpm logs --sources)", name)
		}
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
		return nil
	}
	for _, raw := range requested {
		for _, part := range strings.Split(raw, ",") {
			if err := add(part); err != nil {
				return nil, err
			}
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("at least one source is required")
	}
	return CanonicalSourceOrder(out), nil
}

func executeQuery(ctx context.Context, st *queryState) (*Response, error) {
	resp := &Response{
		Success:     true,
		ReadOnly:    true,
		GeneratedAt: formatTS(st.now),
		Sources:     make([]SourceStatus, 0, len(st.sources)),
		Entries:     []Entry{},
		Limit:       st.req.Limit,
	}
	// Gateway scope session privacy: a session filter may only name the
	// gateway backend session or a fixed-project activation native session.
	if st.opts.GatewayScope && st.req.Session != "" {
		allowed, err := sessionAllowedForGateway(ctx, st, st.req.Session)
		if err != nil {
			return nil, err
		}
		if !allowed {
			for _, name := range st.sources {
				resp.Sources = append(resp.Sources, SourceStatus{
					Name: name, Status: StatusDenied, Reason: "session_not_in_scope", Scope: SourceScope(name),
				})
			}
			return resp, nil
		}
	}

	all := make([]Entry, 0, st.req.Limit+1)
	scanTruncated := false
	for _, name := range st.sources {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		allowed, reason := AccessFor(name, st.opts)
		if !allowed {
			resp.Sources = append(resp.Sources, SourceStatus{
				Name: name, Status: StatusDenied, Reason: reason, Scope: SourceScope(name),
			})
			continue
		}
		res := fetchSource(ctx, st, name)
		if res.status.Name == "" {
			res.status.Name = name
		}
		if res.status.Scope == "" {
			res.status.Scope = SourceScope(name)
		}
		// Central defense-in-depth projection: every source result passes
		// through the same time/severity/session/cursor, provenance and
		// redaction checks.
		filtered := make([]Entry, 0, len(res.entries))
		missingProvenance := 0
		foreignScope := 0
		for _, e := range res.entries {
			e = enforceEntryBounds(e)
			switch classifyEntry(st, e) {
			case matchOK:
				filtered = append(filtered, e)
			case matchMissingProvenance:
				missingProvenance++
			case matchForeignScope:
				foreignScope++
			}
		}
		res.entries = filtered
		// Sources may return records in storage order; normalize to the
		// unified newest-first order before applying the per-source bound so
		// a source can never bias the merged page toward its oldest rows.
		sort.SliceStable(res.entries, func(i, j int) bool {
			return entryLess(res.entries[i], res.entries[j])
		})
		wasAvailable := res.status.Status == StatusOK || res.status.Status == StatusEmpty
		if wasAvailable {
			res.status.Matched = len(res.entries)
			if len(res.entries) == 0 && res.status.Status == StatusOK {
				res.status.Status = StatusEmpty
			} else if len(res.entries) > 0 {
				res.status.Status = StatusOK
			}
		}
		if wasAvailable && (missingProvenance > 0 || foreignScope > 0) {
			reason := "foreign_scope_omitted"
			if missingProvenance > 0 {
				reason = "missing_required_provenance"
			}
			if len(res.entries) == 0 {
				res.status.Status = StatusDenied
				res.status.Reason = reason
				res.status.Matched = 0
			} else {
				res.status.Truncated = true
				if res.status.Reason == "" {
					res.status.Reason = reason
				}
			}
		}
		if len(res.entries) > st.req.Limit+1 {
			res.entries = res.entries[:st.req.Limit+1]
		}
		if res.status.Truncated {
			scanTruncated = true
		}
		resp.Sources = append(resp.Sources, res.status)
		all = append(all, res.entries...)
	}
	sort.SliceStable(all, func(i, j int) bool { return entryLess(all[i], all[j]) })
	// Remove any duplicate keys defensively (a source must still be unique).
	dedup := make([]Entry, 0, len(all))
	var prev Entry
	for i, e := range all {
		if i > 0 && e.TS == prev.TS && e.Source == prev.Source && e.ID == prev.ID {
			continue
		}
		dedup = append(dedup, e)
		prev = e
	}
	all = dedup

	page := all
	hasMore := false
	if len(all) > st.req.Limit {
		page = all[:st.req.Limit]
		hasMore = true
	}
	if scanTruncated && len(page) > 0 {
		hasMore = true
	}
	if len(page) > 0 && hasMore {
		resp.NextCursor = encodeCursor(page[len(page)-1])
	}
	// has_more from normal pagination is not truncation; truncation is
	// reported when a bounded scan or byte cap omitted older candidates.
	resp.Truncated = scanTruncated

	resp.Entries = page
	for i := range resp.Sources {
		count := 0
		for _, e := range page {
			if e.Source == resp.Sources[i].Name {
				count++
			}
		}
		resp.Sources[i].Returned = count
	}
	finalizePage(resp, hasMore, st, scanTruncated)
	return resp, nil
}

func finalizePage(resp *Response, hasMore bool, st *queryState, scanTruncated bool) {
	// Fit under the byte cap by trimming the oldest entries (the tail of
	// the newest-first page). The cursor points at the last kept entry so
	// the next page continues without gaps or duplicates.
	truncated := scanTruncated
	for {
		resp.Count = len(resp.Entries)
		resp.HasMore = hasMore
		resp.Truncated = truncated
		b, err := json.Marshal(resp)
		if err == nil && len(b) <= st.req.MaxBytes {
			return
		}
		if len(resp.Entries) == 0 {
			resp.Truncated = true
			resp.HasMore = false
			return
		}
		if len(resp.Entries) == 1 {
			if shrinkSingleEntry(resp, st.req.MaxBytes) {
				truncated = true
				continue
			}
			// Last resort: never return a response over the byte cap.
			resp.Entries = []Entry{}
			resp.Count = 0
			resp.Truncated = true
			resp.HasMore = false
			resp.NextCursor = ""
			return
		}
		resp.Entries = resp.Entries[:len(resp.Entries)-1]
		hasMore = true
		truncated = true
		resp.NextCursor = encodeCursor(resp.Entries[len(resp.Entries)-1])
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
}

type matchClass int

const (
	matchOK matchClass = iota
	matchFiltered
	matchMissingProvenance
	matchForeignScope
)

func isProjectScopedSource(source string) bool {
	switch source {
	case SourceActivation, SourceCoordination, SourceGateway:
		return true
	}
	return false
}

func sourceRequiresProject(source string) bool {
	return isProjectScopedSource(source)
}

func sourceRequiresAgent(e Entry) bool {
	switch e.Source {
	case SourceCoordination, SourceGateway:
		return true
	case SourceActivation:
		// Requests/attempts carry requester provenance. Occupancy has no
		// requester/agent column; it is required to carry project provenance
		// and is dropped whenever an exact agent filter/scope applies.
		return e.Event != "activation.occupancy"
	}
	return false
}

func classifyEntry(st *queryState, e Entry) matchClass {
	if e.TS == "" || e.ID == "" || e.Source == "" {
		return matchFiltered
	}
	t, ok := parseTS(e.TS)
	if !ok {
		return matchFiltered
	}
	sec := t.Unix()
	if sec < st.since || sec > st.until {
		return matchFiltered
	}
	if severityRank(normalizeSeverity(e.Severity)) < st.minRank {
		return matchFiltered
	}
	projectScoped := isProjectScopedSource(e.Source)
	if sourceRequiresProject(e.Source) && e.ProjectID == "" {
		return matchMissingProvenance
	}
	if sourceRequiresAgent(e) && e.Agent == "" {
		return matchMissingProvenance
	}
	if st.opts.GatewayScope && e.Source == SourceInvocations && e.SessionID == "" {
		return matchMissingProvenance
	}
	if st.req.ProjectID != "" {
		if e.ProjectID == "" {
			if projectScoped {
				return matchMissingProvenance
			}
		} else if e.ProjectID != st.req.ProjectID {
			return matchForeignScope
		}
	}
	if st.req.AgentID != "" {
		if e.Agent == "" {
			if projectScoped {
				return matchMissingProvenance
			}
		} else if e.Agent != st.req.AgentID {
			return matchForeignScope
		}
	}
	if st.req.Session != "" {
		if e.SessionID == "" {
			return matchMissingProvenance
		}
		if e.SessionID != st.req.Session {
			return matchFiltered
		}
	}
	if !entryAfterCursor(e, st.cursor) {
		return matchFiltered
	}
	return matchOK
}

func marshalFits(resp *Response, maxBytes int) bool {
	b, err := json.Marshal(resp)
	return err == nil && len(b) <= maxBytes
}

// shrinkSingleEntry keeps a single bounded entry within MaxBytes by dropping
// optional metadata/refs first and then shortening the sanitized message.
// The entry stays marked truncated and the page remains truthful.
func shrinkSingleEntry(resp *Response, maxBytes int) bool {
	if len(resp.Entries) != 1 {
		return false
	}
	e := &resp.Entries[0]
	e.Truncated = true
	if marshalFits(resp, maxBytes) {
		return true
	}
	for len(e.Metadata) > 0 {
		keys := make([]string, 0, len(e.Metadata))
		for k := range e.Metadata {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			if len(e.Metadata[keys[i]]) == len(e.Metadata[keys[j]]) {
				return keys[i] > keys[j]
			}
			return len(e.Metadata[keys[i]]) > len(e.Metadata[keys[j]])
		})
		delete(e.Metadata, keys[0])
		if marshalFits(resp, maxBytes) {
			return true
		}
	}
	e.Metadata = nil
	for len(e.Refs) > 0 {
		keys := make([]string, 0, len(e.Refs))
		for k := range e.Refs {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			if len(e.Refs[keys[i]]) == len(e.Refs[keys[j]]) {
				return keys[i] > keys[j]
			}
			return len(e.Refs[keys[i]]) > len(e.Refs[keys[j]])
		})
		delete(e.Refs, keys[0])
		if marshalFits(resp, maxBytes) {
			return true
		}
	}
	e.Refs = nil
	if e.Message != "" {
		runes := []rune(e.Message)
		lo, hi, best := 0, len(runes), -1
		for lo <= hi {
			mid := (lo + hi) / 2
			e.Message = string(runes[:mid])
			if marshalFits(resp, maxBytes) {
				best = mid
				lo = mid + 1
			} else {
				hi = mid - 1
			}
		}
		if best >= 0 {
			e.Message = string(runes[:best])
			return true
		}
		e.Message = ""
	}
	if e.Event != "" {
		e.Event = ""
		if marshalFits(resp, maxBytes) {
			return true
		}
	}
	return marshalFits(resp, maxBytes)
}

func enforceEntryBounds(e Entry) Entry {
	e.TS = chooseTS(e.TS)
	e.Source = cleanToken(e.Source, 64)
	e.ID = cleanToken(e.ID, 160)
	e.Severity = normalizeSeverity(e.Severity)
	ev, r1 := cleanField(e.Event, MaxFieldBytes)
	msg, r2, tr2 := cleanMessage(e.Message, MaxMessageBytes)
	e.Event = ev
	e.Message = msg
	e.Redacted = e.Redacted || r1 || r2
	e.Truncated = e.Truncated || tr2
	if e.SessionID != "" {
		s, r := cleanField(e.SessionID, MaxFieldBytes)
		e.SessionID = s
		e.Redacted = e.Redacted || r
	}
	if e.ProjectID != "" {
		s, r := cleanField(e.ProjectID, MaxFieldBytes)
		e.ProjectID = s
		e.Redacted = e.Redacted || r
	}
	if e.Agent != "" {
		s, r := cleanField(e.Agent, MaxFieldBytes)
		e.Agent = s
		e.Redacted = e.Redacted || r
	}
	if e.Refs != nil {
		refs := map[string]string{}
		for k, v := range e.Refs {
			if len(refs) >= MaxMetadataKeys {
				break
			}
			ck, _ := cleanField(k, 48)
			cv, r, tr := sanitizeText(v, MaxFieldBytes)
			if ck == "" || cv == "" {
				continue
			}
			refs[ck] = cv
			e.Redacted = e.Redacted || r
			e.Truncated = e.Truncated || tr
		}
		if len(refs) == 0 {
			e.Refs = nil
		} else {
			e.Refs = refs
		}
	}
	if e.Metadata != nil {
		meta := map[string]string{}
		for k, v := range e.Metadata {
			if len(meta) >= MaxMetadataKeys {
				e.Truncated = true
				break
			}
			ck, _ := cleanField(k, 48)
			cv, r, tr := sanitizeText(v, MaxMetaBytes)
			if ck == "" || cv == "" {
				continue
			}
			meta[ck] = cv
			e.Redacted = e.Redacted || r
			e.Truncated = e.Truncated || tr
		}
		if len(meta) == 0 {
			e.Metadata = nil
		} else {
			e.Metadata = meta
		}
	}
	return e
}

func chooseTS(raw string) string {
	if t, ok := parseTS(raw); ok {
		return formatTS(t)
	}
	return raw
}

func fetchSource(ctx context.Context, st *queryState, name string) fetchResult {
	switch name {
	case SourceAudit:
		return fetchAudit(ctx, st)
	case SourceWatchdog:
		return fetchWatchdog(ctx, st)
	case SourceInvocations:
		return fetchInvocations(ctx, st)
	case SourceActivation:
		return fetchActivation(ctx, st)
	case SourceGateway:
		return fetchGatewayAudit(ctx, st)
	case SourceCoordination:
		return fetchCoordination(ctx, st)
	case SourceMirror:
		return fetchMirror(ctx, st)
	case SourceUpdate:
		return fetchUpdate(ctx, st)
	case SourceSchedulerLog, SourceGatewayLog, SourceMonitorLog:
		return fetchJournal(ctx, st, name)
	default:
		return fetchResult{status: SourceStatus{Name: name, Status: StatusUnavailable, Reason: "unsupported_source", Scope: SourceScope(name)}}
	}
}

func unavailable(name, reason string) fetchResult {
	return fetchResult{status: SourceStatus{Name: name, Status: StatusUnavailable, Reason: reason, Scope: SourceScope(name)}}
}

func okOrEmpty(name string, entries []Entry, truncated bool) fetchResult {
	st := StatusEmpty
	if len(entries) > 0 {
		st = StatusOK
	}
	return fetchResult{
		status:  SourceStatus{Name: name, Status: st, Scope: SourceScope(name), Truncated: truncated},
		entries: entries,
	}
}

// sessionAllowedForGateway allows the gateway backend session and native
// sessions belonging to attempts of the fixed project only.
func sessionAllowedForGateway(ctx context.Context, st *queryState, session string) (bool, error) {
	if st.opts.GatewaySessionID != "" && session == st.opts.GatewaySessionID {
		return true, nil
	}
	if st.opts.DB == nil {
		return false, nil
	}
	var one int
	err := st.opts.DB.QueryRowContext(ctx, `
		SELECT 1 FROM activation_attempts a
		JOIN activation_requests r ON r.id = a.request_id
		WHERE a.native_session_id = ? AND r.project_id = ? LIMIT 1`,
		session, st.opts.FixedProjectID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		// A missing/unavailable activation ledger cannot authorise a session.
		if strings.Contains(err.Error(), "no such table") {
			return false, nil
		}
		return false, nil
	}
	return one == 1, nil
}
