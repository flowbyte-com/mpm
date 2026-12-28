package logs

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"
)

func dbUnavailable(st *queryState, name string) (fetchResult, bool) {
	if st.opts.DB == nil {
		return unavailable(name, "database_unavailable"), true
	}
	return fetchResult{}, false
}

// auditEpochSQL compares epoch INTEGER columns and legacy ISO TEXT rows
// uniformly as Unix seconds. SQLite evaluates TEXT > INTEGER as true, which
// made range queries, ordering and retention miss legacy text timestamps.
func auditEpochSQL(column string) string {
	return fmt.Sprintf("COALESCE(CAST(strftime('%%s', %s) AS INTEGER), CAST(%s AS INTEGER))", column, column)
}

func sqlTimestamp(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return formatTS(time.Unix(n, 0).UTC()), true
	}
	if t, ok := parseTS(raw); ok {
		return formatTS(t), true
	}
	return "", false
}

func fetchAudit(ctx context.Context, st *queryState) fetchResult {
	if res, ok := dbUnavailable(st, SourceAudit); ok {
		return res
	}
	createdEpoch := auditEpochSQL("created_at")
	args := []interface{}{st.since, st.until}
	q := `SELECT id, COALESCE(level,''), COALESCE(component,''), COALESCE(message,''),
	             COALESCE(event_code,''), COALESCE(mpm_session_id,''), COALESCE(framework_session_id,''),
	             COALESCE(invocation_id,''), COALESCE(framework_name,''), CAST(created_at AS TEXT)
	      FROM system_audit_log
	      WHERE ` + createdEpoch + ` >= ? AND ` + createdEpoch + ` <= ?`
	minLevelClause := ""
	switch st.minRank {
	case 0:
	case 1:
		minLevelClause = " AND LOWER(level) NOT IN ('debug','trace')"
	case 2:
		minLevelClause = " AND LOWER(level) IN ('warn','warning','error','fatal','critical')"
	case 3:
		minLevelClause = " AND LOWER(level) IN ('error','fatal','critical')"
	case 4:
		minLevelClause = " AND LOWER(level) IN ('fatal','critical')"
	}
	q += minLevelClause
	if st.req.Session != "" {
		q += " AND (mpm_session_id = ? OR framework_session_id = ?)"
		args = append(args, st.req.Session, st.req.Session)
	}
	q += sqlCursorClause(SourceAudit, st.cursor, createdEpoch, "id", &args)
	q += " ORDER BY " + createdEpoch + " DESC, id DESC LIMIT ?"
	args = append(args, st.req.Limit+1)
	rows, err := st.opts.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return unavailable(SourceAudit, "query_failed")
	}
	defer rows.Close()
	entries := make([]Entry, 0, st.req.Limit+1)
	for rows.Next() {
		var id, level, comp, msg, eventCode, mpmSession, fwSession, invID, fwName, created string
		if err := rows.Scan(&id, &level, &comp, &msg, &eventCode, &mpmSession, &fwSession, &invID, &fwName, &created); err != nil {
			return unavailable(SourceAudit, "query_failed")
		}
		ts, ok := sqlTimestamp(created)
		if !ok {
			continue
		}
		msg, redacted, trunc := cleanMessage(msg, MaxMessageBytes)
		event := eventCode
		if event == "" {
			event = comp
		}
		event, rEvent := cleanField(event, MaxFieldBytes)
		refs := map[string]string{}
		if invID != "" {
			refs["invocation_id"], _ = cleanField(invID, MaxFieldBytes)
		}
		meta := map[string]string{
			"component":    cleanToken(comp, MaxFieldBytes),
			"native_level": cleanToken(level, 32),
		}
		if eventCode != "" {
			meta["event_code"] = cleanToken(eventCode, MaxFieldBytes)
		}
		if fwName != "" {
			meta["framework_name"] = cleanToken(fwName, MaxFieldBytes)
		}
		session := mpmSession
		if session == "" {
			session = fwSession
		}
		if st.req.Session != "" && (mpmSession == st.req.Session || fwSession == st.req.Session) {
			session = st.req.Session
		}
		sev := normalizeSeverity(auditSeverity(level))
		entries = append(entries, Entry{
			TS: ts, Source: SourceAudit, ID: id, Severity: sev,
			Event: event, Message: msg, SessionID: session,
			Scope: "host", Refs: nonEmptyMap(refs), Metadata: meta,
			Redacted: redacted || rEvent, Truncated: trunc,
		})
	}
	if rows.Err() != nil {
		return unavailable(SourceAudit, "query_failed")
	}
	return okOrEmpty(SourceAudit, entries, false)
}

func auditSeverity(level string) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug", "trace":
		return SeverityDebug
	case "info":
		return SeverityInfo
	case "warn", "warning":
		return SeverityWarn
	case "error":
		return SeverityError
	case "fatal", "critical":
		return SeverityCritical
	default:
		return SeverityInfo
	}
}

func gatewayAllowedSessions(ctx context.Context, st *queryState) (map[string]bool, error) {
	allowed := map[string]bool{}
	if st.opts.GatewaySessionID != "" {
		allowed[st.opts.GatewaySessionID] = true
	}
	if st.opts.DB == nil {
		return allowed, nil
	}
	rows, err := st.opts.DB.QueryContext(ctx, `
		SELECT DISTINCT a.native_session_id
		FROM activation_attempts a
		JOIN activation_requests r ON r.id = a.request_id
		WHERE r.project_id = ? AND a.native_session_id IS NOT NULL AND a.native_session_id <> ''`,
		st.opts.FixedProjectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		if len(allowed) < 10000 {
			allowed[s] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return allowed, nil
}

func fetchInvocations(ctx context.Context, st *queryState) fetchResult {
	if st.minRank > severityRank(SeverityError) {
		return okOrEmpty(SourceInvocations, nil, false)
	}
	if res, ok := dbUnavailable(st, SourceInvocations); ok {
		return res
	}
	var allowedSessions map[string]bool
	if st.opts.GatewayScope {
		var err error
		allowedSessions, err = gatewayAllowedSessions(ctx, st)
		if err != nil {
			return unavailable(SourceInvocations, "query_failed")
		}
	}
	args := []interface{}{st.since, st.until}
	q := `SELECT id, COALESCE(session_id,''), COALESCE(tool_name,''), COALESCE(action,''),
	             COALESCE(invocation_id,''), COALESCE(actor_kind,''), COALESCE(framework_name,''),
	             COALESCE(mpm_session_id,''), COALESCE(framework_session_id,''),
	             COALESCE(result_status,''), COALESCE(outcome_class,''), COALESCE(outcome_code,''),
	             CAST(started_at AS TEXT), COALESCE(duration_ms,0), COALESCE(error_message,'')
	      FROM tool_invocations
	      WHERE started_at >= ? AND started_at <= ?`
	if st.minRank >= severityRank(SeverityWarn) {
		q += " AND result_status = 'error'"
	}
	if st.req.Session != "" {
		q += " AND (session_id = ? OR mpm_session_id = ? OR framework_session_id = ?)"
		args = append(args, st.req.Session, st.req.Session, st.req.Session)
	}
	if st.opts.GatewayScope {
		q += ` AND (session_id = ? OR mpm_session_id = ? OR framework_session_id = ?
		          OR session_id IN (
			SELECT a.native_session_id FROM activation_attempts a
			JOIN activation_requests r ON r.id = a.request_id
			WHERE r.project_id = ?)
		          OR mpm_session_id IN (
			SELECT a.native_session_id FROM activation_attempts a
			JOIN activation_requests r ON r.id = a.request_id
			WHERE r.project_id = ?)
		          OR framework_session_id IN (
			SELECT a.native_session_id FROM activation_attempts a
			JOIN activation_requests r ON r.id = a.request_id
			WHERE r.project_id = ?))`
		args = append(args, st.opts.GatewaySessionID, st.opts.GatewaySessionID, st.opts.GatewaySessionID,
			st.opts.FixedProjectID, st.opts.FixedProjectID, st.opts.FixedProjectID)
	}
	q += sqlCursorClause(SourceInvocations, st.cursor, "started_at", "id", &args)
	q += " ORDER BY started_at DESC, id DESC LIMIT ?"
	args = append(args, st.req.Limit+1)
	rows, err := st.opts.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return unavailable(SourceInvocations, "query_failed")
	}
	defer rows.Close()
	entries := make([]Entry, 0, st.req.Limit+1)
	for rows.Next() {
		var id, sessionID, toolName, action, invID, actorKind, fwName, mpmSession, fwSession string
		var resultStatus, outcomeClass, outcomeCode, started, errMsg string
		var duration int64
		if err := rows.Scan(&id, &sessionID, &toolName, &action, &invID, &actorKind, &fwName,
			&mpmSession, &fwSession, &resultStatus, &outcomeClass, &outcomeCode, &started, &duration, &errMsg); err != nil {
			return unavailable(SourceInvocations, "query_failed")
		}
		ts, ok := sqlTimestamp(started)
		if !ok {
			continue
		}
		sev := SeverityInfo
		if resultStatus == "error" {
			sev = SeverityError
		}
		event := cleanToken(strings.TrimPrefix(toolName+"."+action, "."), MaxFieldBytes)
		msg := cleanToken(resultStatus, 32)
		if outcomeClass != "" {
			msg += " outcome=" + cleanToken(outcomeClass, 64)
		}
		if outcomeCode != "" {
			msg += " code=" + cleanToken(outcomeCode, 64)
		}
		meta := map[string]string{
			"tool":          cleanToken(toolName, MaxFieldBytes),
			"action":        cleanToken(action, MaxFieldBytes),
			"actor_kind":    cleanToken(actorKind, 64),
			"result_status": cleanToken(resultStatus, 32),
			"duration_ms":   strconv.FormatInt(duration, 10),
		}
		if fwName != "" {
			meta["framework_name"] = cleanToken(fwName, MaxFieldBytes)
		}
		if outcomeClass != "" {
			meta["outcome_class"] = cleanToken(outcomeClass, 64)
		}
		if outcomeCode != "" {
			meta["outcome_code"] = cleanToken(outcomeCode, 64)
		}
		redacted, trunc := false, false
		if errMsg != "" {
			cleaned, r, tr := cleanMessage(errMsg, 256)
			meta["error"] = cleaned
			redacted, trunc = r, tr
		}
		session := sessionID
		if session == "" {
			session = mpmSession
		}
		if session == "" {
			session = fwSession
		}
		if st.req.Session != "" && (sessionID == st.req.Session || mpmSession == st.req.Session || fwSession == st.req.Session) {
			session = st.req.Session
		}
		if st.opts.GatewayScope {
			// Never surface an out-of-scope session id merely because a row
			// matched the allowed scope through a different identity column.
			projected := ""
			for _, cand := range []string{sessionID, mpmSession, fwSession} {
				if cand != "" && allowedSessions[cand] {
					projected = cand
					break
				}
			}
			if st.req.Session != "" && allowedSessions[st.req.Session] &&
				(sessionID == st.req.Session || mpmSession == st.req.Session || fwSession == st.req.Session) {
				projected = st.req.Session
			}
			if projected == "" {
				continue
			}
			session = projected
		}
		refs := map[string]string{}
		if invID != "" {
			refs["invocation_id"], _ = cleanField(invID, MaxFieldBytes)
		}
		entries = append(entries, Entry{
			TS: ts, Source: SourceInvocations, ID: id, Severity: sev,
			Event: event, Message: msg, SessionID: session,
			Scope: "host", Refs: nonEmptyMap(refs), Metadata: meta,
			Redacted: redacted, Truncated: trunc,
		})
	}
	if rows.Err() != nil {
		return unavailable(SourceInvocations, "query_failed")
	}
	return okOrEmpty(SourceInvocations, entries, false)
}

func fetchActivation(ctx context.Context, st *queryState) fetchResult {
	if res, ok := dbUnavailable(st, SourceActivation); ok {
		return res
	}
	projectID := st.req.ProjectID
	if st.opts.GatewayScope {
		projectID = st.opts.FixedProjectID
	}
	var entries []Entry
	var anyOK bool
	var partial bool
	var firstReason string

	// Requests.
	{
		args := []interface{}{st.since, st.until}
		q := `SELECT ID, COALESCE(project_id,''), COALESCE(requester,''), COALESCE(target,''),
		             COALESCE(message_id,''), COALESCE(state,''), CAST(created_at AS TEXT),
		             COALESCE(failure_class,''), COALESCE(failure_code,''), COALESCE(failure_source,''),
		             COALESCE(timeout_status,''), COALESCE(timeout_evidence,'')
		      FROM activation_requests
		      WHERE created_at >= ? AND created_at <= ?`
		if projectID != "" {
			q += " AND project_id = ?"
			args = append(args, projectID)
		}
		if st.req.AgentID != "" {
			q += " AND requester = ?"
			args = append(args, st.req.AgentID)
		}
		if st.req.Session != "" {
			q += ` AND EXISTS (SELECT 1 FROM activation_attempts a WHERE a.request_id = activation_requests.id AND a.native_session_id = ?)`
			args = append(args, st.req.Session)
		}
		q += sqlCursorClause(SourceActivation, st.cursor, "created_at", "id", &args)
		q += " ORDER BY created_at DESC, id DESC LIMIT ?"
		args = append(args, st.req.Limit+1)
		rows, err := st.opts.DB.QueryContext(ctx, q, args...)
		if err == nil {
			anyOK = true
			for rows.Next() {
				var id, pid, requester, target, messageID, state, created string
				var failureClass, failureCode, failureSource, timeoutStatus, timeoutEvidence string
				if err := rows.Scan(&id, &pid, &requester, &target, &messageID, &state, &created,
					&failureClass, &failureCode, &failureSource, &timeoutStatus, &timeoutEvidence); err != nil {
					firstReason = "query_failed"
					partial = true
					break
				}
				ts, ok := sqlTimestamp(created)
				if !ok {
					continue
				}
				sev := activationSeverity(state)
				terminalClass, tStatus, tEvidence := activationDiagnosticProjection(state,
					failureClass, failureCode, failureSource, timeoutStatus, timeoutEvidence)
				meta := map[string]string{
					"state":            cleanToken(state, 32),
					"target":           cleanToken(target, 64),
					"terminal_class":   terminalClass,
					"timeout_status":   tStatus,
					"timeout_evidence": tEvidence,
				}
				addActivationFailureMeta(meta, failureClass, failureCode, failureSource)
				refs := map[string]string{"receipt": cleanToken(id, MaxFieldBytes)}
				if messageID != "" {
					refs["message_id"] = cleanToken(messageID, MaxFieldBytes)
				}
				sessionID := ""
				if st.req.Session != "" {
					// The query's EXISTS clause proved this request has an
					// attempt for the requested session; surface that exact
					// session so the central session filter stays truthful.
					sessionID = st.req.Session
				}
				entries = append(entries, Entry{
					TS: ts, Source: SourceActivation, ID: id, Severity: sev,
					Event:     "activation.request",
					Message:   fmt.Sprintf("state=%s target=%s", cleanToken(state, 32), cleanToken(target, 64)),
					SessionID: sessionID, ProjectID: pid, Agent: cleanToken(requester, 64), Scope: "project",
					Refs: refs, Metadata: meta,
				})
			}
			if rows.Err() != nil {
				firstReason = "query_failed"
				partial = true
			}
			rows.Close()
		} else {
			firstReason = "query_failed"
			partial = true
		}
	}

	// Attempts (join requests for project/target provenance).
	{
		args := []interface{}{st.since, st.until}
		q := `SELECT a.ID, a.request_id, COALESCE(r.project_id,''), COALESCE(a.owner,''),
		             COALESCE(a.native_session_id,''), COALESCE(a.state,''), CAST(a.created_at AS TEXT),
		             COALESCE(r.requester,''), COALESCE(r.target,''), COALESCE(r.message_id,''),
		             COALESCE(a.failure_class,''), COALESCE(a.failure_code,''), COALESCE(a.failure_source,''),
		             COALESCE(a.timeout_status,''), COALESCE(a.timeout_evidence,'')
		      FROM activation_attempts a
		      JOIN activation_requests r ON r.id = a.request_id
		      WHERE a.created_at >= ? AND a.created_at <= ?`
		if projectID != "" {
			q += " AND r.project_id = ?"
			args = append(args, projectID)
		}
		if st.req.AgentID != "" {
			q += " AND r.requester = ?"
			args = append(args, st.req.AgentID)
		}
		if st.req.Session != "" {
			q += " AND a.native_session_id = ?"
			args = append(args, st.req.Session)
		}
		q += sqlCursorClause(SourceActivation, st.cursor, "a.created_at", "a.id", &args)
		q += " ORDER BY a.created_at DESC, a.id DESC LIMIT ?"
		args = append(args, st.req.Limit+1)
		rows, err := st.opts.DB.QueryContext(ctx, q, args...)
		if err == nil {
			anyOK = true
			for rows.Next() {
				var id, requestID, pid, owner, nativeSession, state, created, requester, target, messageID string
				var failureClass, failureCode, failureSource, timeoutStatus, timeoutEvidence string
				if err := rows.Scan(&id, &requestID, &pid, &owner, &nativeSession, &state, &created, &requester, &target, &messageID,
					&failureClass, &failureCode, &failureSource, &timeoutStatus, &timeoutEvidence); err != nil {
					firstReason = "query_failed"
					partial = true
					break
				}
				ts, ok := sqlTimestamp(created)
				if !ok {
					continue
				}
				sev := activationSeverity(state)
				terminalClass, tStatus, tEvidence := activationDiagnosticProjection(state,
					failureClass, failureCode, failureSource, timeoutStatus, timeoutEvidence)
				meta := map[string]string{
					"state":            cleanToken(state, 32),
					"target":           cleanToken(target, 64),
					"owner":            cleanToken(owner, 64),
					"terminal_class":   terminalClass,
					"timeout_status":   tStatus,
					"timeout_evidence": tEvidence,
				}
				addActivationFailureMeta(meta, failureClass, failureCode, failureSource)
				refs := map[string]string{
					"receipt":    cleanToken(requestID, MaxFieldBytes),
					"attempt_id": cleanToken(id, MaxFieldBytes),
				}
				if messageID != "" {
					refs["message_id"] = cleanToken(messageID, MaxFieldBytes)
				}
				entries = append(entries, Entry{
					TS: ts, Source: SourceActivation, ID: id, Severity: sev,
					Event:     "activation.attempt",
					Message:   fmt.Sprintf("state=%s target=%s", cleanToken(state, 32), cleanToken(target, 64)),
					SessionID: cleanToken(nativeSession, MaxFieldBytes),
					ProjectID: pid, Agent: cleanToken(requester, 64), Scope: "project",
					Refs: refs, Metadata: meta,
				})
			}
			if rows.Err() != nil {
				firstReason = "query_failed"
				partial = true
			}
			rows.Close()
		} else {
			// Attempts table should exist with the ledger; if it does not,
			// keep request rows but report the degraded source truthfully.
			firstReason = "query_failed"
			partial = true
		}
	}

	// Occupancy is optional across older/minimal fixtures; tolerate absence.
	{
		args := []interface{}{st.since, st.until}
		q := `SELECT o.id, COALESCE(o.project_id,''), COALESCE(o.target,''), COALESCE(o.address,''),
		             COALESCE(o.native_session_id,''), COALESCE(o.state,''), CAST(o.created_at AS TEXT),
		             COALESCE((SELECT r.requester
		                         FROM activation_attempts a
		                         JOIN activation_requests r ON r.id = a.request_id
		                        WHERE o.native_session_id <> ''
		                          AND a.native_session_id = o.native_session_id
		                          AND r.project_id = o.project_id
		                        ORDER BY a.created_at DESC, a.id DESC LIMIT 1), '')
		      FROM activation_occupancy o
		      WHERE o.created_at >= ? AND o.created_at <= ?`
		if projectID != "" {
			q += " AND o.project_id = ?"
			args = append(args, projectID)
		}
		if st.req.Session != "" {
			q += " AND o.native_session_id = ?"
			args = append(args, st.req.Session)
		}
		q += sqlCursorClause(SourceActivation, st.cursor, "o.created_at", "o.id", &args)
		q += " ORDER BY o.created_at DESC, o.id DESC LIMIT ?"
		args = append(args, st.req.Limit+1)
		rows, err := st.opts.DB.QueryContext(ctx, q, args...)
		if err == nil {
			for rows.Next() {
				var id, pid, target, address, nativeSession, state, created, requester string
				if err := rows.Scan(&id, &pid, &target, &address, &nativeSession, &state, &created, &requester); err != nil {
					partial = true
					break
				}
				ts, ok := sqlTimestamp(created)
				if !ok {
					continue
				}
				sev := SeverityInfo
				if state == "stale_released" {
					sev = SeverityWarn
				}
				entries = append(entries, Entry{
					TS: ts, Source: SourceActivation, ID: id, Severity: sev,
					Event:     "activation.occupancy",
					Message:   fmt.Sprintf("state=%s target=%s", cleanToken(state, 32), cleanToken(target, 64)),
					SessionID: cleanToken(nativeSession, MaxFieldBytes),
					ProjectID: pid, Agent: cleanToken(requester, 64), Scope: "project",
					Metadata: map[string]string{
						"state":   cleanToken(state, 32),
						"target":  cleanToken(target, 64),
						"address": cleanToken(address, MaxFieldBytes),
					},
				})
			}
			if rows.Err() != nil {
				partial = true
			}
			rows.Close()
		} else if !strings.Contains(err.Error(), "no such table") {
			// Occupancy is optional in older/minimal fixtures, but any other
			// failure degrades the source truthfully.
			partial = true
		}
	}

	if !anyOK {
		return unavailable(SourceActivation, "query_failed")
	}
	if partial {
		return fetchResult{
			status: SourceStatus{
				Name: SourceActivation, Status: StatusUnavailable,
				Reason: "partial_query_failed", Scope: SourceScope(SourceActivation),
			},
			entries: entries,
		}
	}
	if firstReason != "" && len(entries) == 0 {
		return unavailable(SourceActivation, firstReason)
	}
	return okOrEmpty(SourceActivation, entries, false)
}

func activationSeverity(state string) string {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "failed", "unavailable":
		return SeverityError
	case "stale":
		return SeverityWarn
	default:
		return SeverityInfo
	}
}

// activationDiagnosticProjection uses producer-recorded structured
// diagnostics when present. Legacy rows (all diagnostic columns empty) keep
// the explicit unavailable/unknown projection; timeout is never inferred
// from elapsed runtime or state alone.
func activationDiagnosticProjection(state, failureClass, failureCode, failureSource, timeoutStatus, timeoutEvidence string) (terminalClass, outTimeoutStatus, outTimeoutEvidence string) {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "succeeded":
		return "succeeded", "not_applicable", ""
	}
	if fc := cleanToken(failureClass, 64); fc != "" {
		terminalClass = fc
		if strings.TrimSpace(timeoutStatus) == "confirmed" {
			terminalClass = "confirmed_timeout"
		}
		outTimeoutStatus = cleanToken(timeoutStatus, 32)
		if outTimeoutStatus == "" {
			outTimeoutStatus = "unavailable"
		}
		outTimeoutEvidence = cleanToken(timeoutEvidence, MaxMetaBytes)
		if outTimeoutEvidence == "" && outTimeoutStatus == "unavailable" {
			outTimeoutEvidence = "producer_does_not_record_timeout_evidence"
		}
		return terminalClass, outTimeoutStatus, outTimeoutEvidence
	}
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "failed":
		return "generic_failure", "unavailable", "producer_does_not_record_timeout_evidence"
	case "stale":
		return "ambiguous_stale", "unavailable", "producer_does_not_record_timeout_evidence"
	default:
		return "unknown", "unavailable", "producer_does_not_record_timeout_evidence"
	}
}

func addActivationFailureMeta(meta map[string]string, failureClass, failureCode, failureSource string) {
	if v := cleanToken(failureClass, 64); v != "" {
		meta["failure_class"] = v
	}
	if v := cleanToken(failureCode, 64); v != "" {
		meta["failure_code"] = v
	}
	if v := cleanToken(failureSource, 128); v != "" {
		meta["failure_source"] = v
	}
}

func nonEmptyMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	return m
}

// ensure sql import used even when future changes remove Scan references.
var _ = sql.ErrNoRows
