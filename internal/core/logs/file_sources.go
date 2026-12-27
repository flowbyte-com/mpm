package logs

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	maxJSONLReadBytes         = 8 * 1024 * 1024
	maxJSONLCompressedBytes   = 16 * 1024 * 1024
	maxJSONLDecompressedBytes = 64 * 1024 * 1024
)

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// readGzipNewestTail decompresses a bounded gzip rotation while retaining the
// rolling newest maxJSONLReadBytes tail. The result matches the plain-file
// reader semantics: when clipped, older bytes are discarded and any partial
// leading line is removed so the newest complete records remain.
func readGzipNewestTail(fh io.Reader) ([]byte, bool, error) {
	cr := &countingReader{r: io.LimitReader(fh, maxJSONLCompressedBytes+1)}
	gz, err := gzip.NewReader(cr)
	if err != nil {
		return nil, false, err
	}
	defer gz.Close()
	tail := make([]byte, 0, 64*1024)
	buf := make([]byte, 32*1024)
	total := 0
	for {
		n, rerr := gz.Read(buf)
		if n > 0 {
			total += n
			if total > maxJSONLDecompressedBytes {
				return nil, false, fmt.Errorf("gzip log exceeds decompressed bound")
			}
			if n >= maxJSONLReadBytes {
				tail = append(tail[:0], buf[n-maxJSONLReadBytes:n]...)
			} else if len(tail)+n > maxJSONLReadBytes {
				excess := len(tail) + n - maxJSONLReadBytes
				tail = append(tail[excess:], buf[:n]...)
			} else {
				tail = append(tail, buf[:n]...)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			if cr.n > maxJSONLCompressedBytes {
				return nil, false, fmt.Errorf("gzip log exceeds compressed bound")
			}
			return nil, false, rerr
		}
	}
	if cr.n > maxJSONLCompressedBytes {
		return nil, false, fmt.Errorf("gzip log exceeds compressed bound")
	}
	clipped := total > maxJSONLReadBytes
	if clipped {
		if i := bytes.IndexByte(tail, '\n'); i >= 0 {
			tail = tail[i+1:]
		} else {
			tail = nil
		}
	}
	return tail, clipped, nil
}

type jsonlFile struct {
	path string
	gz   bool
}

// buildJSONLFiles returns the active file first, then gzip rotations newest
// first. Missing files are healthy (empty); symlinks/non-regular files fail
// closed so a read cannot be redirected to arbitrary data.
func buildJSONLFiles(base string) ([]jsonlFile, error) {
	if base == "" {
		return nil, nil
	}
	var out []jsonlFile
	add := func(path string, gz bool) error {
		st, err := os.Lstat(path)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
			return fmt.Errorf("unsafe log path")
		}
		out = append(out, jsonlFile{path: path, gz: gz})
		return nil
	}
	if err := add(base, false); err != nil {
		return nil, err
	}
	matches, err := filepath.Glob(base + ".*.gz")
	if err != nil {
		return nil, err
	}
	type rot struct {
		path string
		mod  time.Time
	}
	rots := make([]rot, 0, len(matches))
	for _, m := range matches {
		st, err := os.Lstat(m)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
			return nil, fmt.Errorf("unsafe log rotation")
		}
		rots = append(rots, rot{path: m, mod: st.ModTime()})
	}
	sort.Slice(rots, func(i, j int) bool {
		if rots[i].mod.Equal(rots[j].mod) {
			return rots[i].path > rots[j].path
		}
		return rots[i].mod.After(rots[j].mod)
	})
	for _, r := range rots {
		out = append(out, jsonlFile{path: r.path, gz: true})
	}
	return out, nil
}

// readLinesNewest reads a bounded slice of a file and returns its lines in
// newest-first order. The returned bool reports that older bytes were not
// read because of the bounded read window.
func readLinesNewest(f jsonlFile) ([]string, bool, error) {
	var data []byte
	clipped := false
	if f.gz {
		fh, err := os.Open(f.path)
		if err != nil {
			return nil, false, err
		}
		defer fh.Close()
		data, clipped, err = readGzipNewestTail(fh)
		if err != nil {
			return nil, false, err
		}
	} else {
		fh, err := os.Open(f.path)
		if err != nil {
			return nil, false, err
		}
		defer fh.Close()
		st, err := fh.Stat()
		if err != nil {
			return nil, false, err
		}
		start := int64(0)
		if st.Size() > maxJSONLReadBytes {
			start = st.Size() - maxJSONLReadBytes
			clipped = true
		}
		if _, err := fh.Seek(start, io.SeekStart); err != nil {
			return nil, false, err
		}
		data, err = io.ReadAll(io.LimitReader(fh, maxJSONLReadBytes+1))
		if err != nil {
			return nil, false, err
		}
		if len(data) > maxJSONLReadBytes {
			// The file grew past the read window during this read; keep the
			// newest bounded tail and drop the partial leading line.
			data = data[len(data)-maxJSONLReadBytes:]
			clipped = true
		}
		if clipped {
			// Drop a partial leading line after seeking into the file.
			if i := bytes.IndexByte(data, '\n'); i >= 0 {
				data = data[i+1:]
			} else {
				data = nil
			}
		}
	}
	data = bytes.TrimRight(data, "\r\n")
	if len(data) == 0 {
		return nil, clipped, nil
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	var lines []string
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		lines = append(lines, line)
	}
	if err := sc.Err(); err != nil {
		return nil, clipped, err
	}
	for i, j := 0, len(lines)-1; i < j; i, j = i+1, j-1 {
		lines[i], lines[j] = lines[j], lines[i]
	}
	return lines, clipped, nil
}

// scanJSONLNewest visits lines newest-first with a per-source scan budget.
// fn returns stop=true when the consumer has enough candidates. The returned
// truncated bool is true only when the budget/read window stopped the scan
// before the consumer was satisfied and unread lines may remain.
func scanJSONLNewest(ctx context.Context, files []jsonlFile, maxScan int, fn func(line string) (stop bool)) (scanned int, stopped bool, truncated bool, err error) {
	if maxScan <= 0 {
		maxScan = DefaultMaxScan
	}
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return scanned, false, false, err
		}
		lines, clipped, rerr := readLinesNewest(f)
		if rerr != nil {
			return scanned, false, false, rerr
		}
		for _, line := range lines {
			if scanned >= maxScan {
				return scanned, false, true, nil
			}
			scanned++
			if fn(line) {
				return scanned, true, false, nil
			}
		}
		if clipped {
			return scanned, false, true, nil
		}
	}
	return scanned, false, false, nil
}

func mapString(m map[string]interface{}, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			switch t := v.(type) {
			case string:
				if t != "" {
					return t
				}
			case float64:
				return strconv.FormatFloat(t, 'f', -1, 64)
			case json.Number:
				return t.String()
			case bool:
				if t {
					return "true"
				}
				return "false"
			}
		}
	}
	return ""
}

func mapInt64(m map[string]interface{}, keys ...string) (int64, bool) {
	for _, k := range keys {
		v, ok := m[k]
		if !ok {
			continue
		}
		switch t := v.(type) {
		case float64:
			return int64(t), true
		case json.Number:
			n, err := t.Int64()
			return n, err == nil
		case int64:
			return t, true
		case int:
			return int64(t), true
		case string:
			n, err := strconv.ParseInt(t, 10, 64)
			return n, err == nil
		}
	}
	return 0, false
}

func decodeJSONObject(line string) (map[string]interface{}, bool) {
	dec := json.NewDecoder(strings.NewReader(line))
	dec.UseNumber()
	var m map[string]interface{}
	if err := dec.Decode(&m); err != nil || m == nil {
		return nil, false
	}
	return m, true
}

func lineTS(m map[string]interface{}, keys ...string) (string, bool) {
	raw := mapString(m, keys...)
	if raw == "" {
		return "", false
	}
	if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return formatTS(time.Unix(n, 0).UTC()), true
	}
	t, ok := parseTS(raw)
	if !ok {
		return "", false
	}
	return formatTS(t), true
}

func fetchWatchdog(ctx context.Context, st *queryState) fetchResult {
	if st.req.Session != "" {
		return okOrEmpty(SourceWatchdog, nil, false)
	}
	path := st.opts.WatchdogPath
	if path == "" {
		return unavailable(SourceWatchdog, "path_not_configured")
	}
	files, err := buildJSONLFiles(path)
	if err != nil {
		return unavailable(SourceWatchdog, "unsafe_or_unreadable_path")
	}
	if len(files) == 0 {
		return okOrEmpty(SourceWatchdog, nil, false)
	}
	entries := make([]Entry, 0, st.req.Limit+1)
	var truncated bool
	scanned, _, trunc, serr := scanJSONLNewest(ctx, files, st.maxScan, func(line string) bool {
		m, ok := decodeJSONObject(line)
		if !ok {
			return false
		}
		ts, ok := lineTS(m, "ts", "timestamp")
		if !ok {
			return false
		}
		t, _ := parseTS(ts)
		if t.Unix() < st.since {
			return true // chronological source: remaining lines are older
		}
		if t.Unix() > st.until {
			return false
		}
		op := mapString(m, "op", "operation")
		if op == "queryrow" {
			op = "query_row"
		} else if op == "synthesize_error" {
			op = "synthesize_failed"
		}
		level := mapString(m, "level")
		sev := SeverityInfo
		switch strings.ToLower(level) {
		case "warn", "warning":
			sev = SeverityWarn
		case "error":
			sev = SeverityError
		case "fatal", "critical":
			sev = SeverityCritical
		case "debug":
			sev = SeverityDebug
		case "info", "":
			sev = SeverityInfo
		}
		if severityRank(sev) < st.minRank {
			return false
		}
		detailRaw := mapString(m, "detail")
		errorRaw := mapString(m, "error", "err")
		msgRaw := detailRaw
		if msgRaw == "" {
			msgRaw = errorRaw
		}
		if msgRaw == "" {
			msgRaw = op
		}
		msg, r1, tr1 := cleanMessage(msgRaw, MaxMessageBytes)
		event, r2 := cleanField(op, MaxFieldBytes)
		meta := map[string]string{
			"op":     cleanToken(op, MaxFieldBytes),
			"reason": cleanToken(mapString(m, "reason"), 64),
			"level":  cleanToken(level, 32),
		}
		if ms, ok := mapInt64(m, "duration_ms"); ok {
			meta["duration_ms"] = strconv.FormatInt(ms, 10)
		} else if ms, ok := mapInt64(m, "duration"); ok {
			meta["duration_ms"] = strconv.FormatInt(ms, 10)
		}
		if retries, ok := mapInt64(m, "retries"); ok && retries > 0 {
			meta["retries"] = strconv.FormatInt(retries, 10)
		}
		if shape := mapString(m, "sql_shape"); shape != "" {
			cleaned, r, tr := cleanMessage(shape, 256)
			meta["sql_shape"] = cleaned
			r2 = r2 || r
			r1 = r1 || tr
		}
		if errorRaw != "" && errorRaw != msgRaw {
			cleaned, r, tr := cleanMessage(errorRaw, 256)
			meta["error"] = cleaned
			r1 = r1 || r
			r2 = r2 || tr
		}
		e := Entry{
			TS: ts, Source: SourceWatchdog, ID: hashID("wd", line),
			Severity: sev, Event: event, Message: msg, Scope: "host",
			Metadata: meta, Redacted: r1 || r2, Truncated: tr1,
		}
		if !entryAfterCursor(e, st.cursor) {
			return false
		}
		entries = append(entries, e)
		return false
	})
	if serr != nil {
		return unavailable(SourceWatchdog, "read_failed")
	}
	_ = scanned
	truncated = trunc
	return okOrEmpty(SourceWatchdog, entries, truncated)
}

func fetchMirror(ctx context.Context, st *queryState) fetchResult {
	if st.req.Session != "" {
		return okOrEmpty(SourceMirror, nil, false)
	}
	if !st.opts.OperatorLocal {
		return unavailable(SourceMirror, "operator_only")
	}
	path := st.opts.MirrorPath
	if path == "" {
		return unavailable(SourceMirror, "path_not_configured")
	}
	files, err := buildJSONLFiles(path)
	if err != nil {
		return unavailable(SourceMirror, "unsafe_or_unreadable_path")
	}
	if len(files) == 0 {
		return okOrEmpty(SourceMirror, nil, false)
	}
	entries := make([]Entry, 0, st.req.Limit+1)
	_, _, trunc, serr := scanJSONLNewest(ctx, files, st.maxScan, func(line string) bool {
		m, ok := decodeJSONObject(line)
		if !ok {
			return false
		}
		ts, ok := lineTS(m, "ts", "timestamp")
		if !ok {
			return false
		}
		t, _ := parseTS(ts)
		if t.Unix() < st.since {
			return true
		}
		if t.Unix() > st.until {
			return false
		}
		op := mapString(m, "op", "operation")
		sev := SeverityInfo
		switch op {
		case "embedding_failure":
			sev = SeverityError
		case "blocked_attempt", "contradiction_found":
			sev = SeverityWarn
		}
		if severityRank(sev) < st.minRank {
			return false
		}
		// Deliberately never read/return preview or full content fields.
		reasonRaw := mapString(m, "reason")
		msgRaw := reasonRaw
		if msgRaw == "" {
			msgRaw = op
		}
		msg, r1, tr1 := cleanMessage(msgRaw, MaxMessageBytes)
		event, r2 := cleanField(op, MaxFieldBytes)
		meta := map[string]string{"op": cleanToken(op, MaxFieldBytes)}
		addMeta := func(k, v string) {
			if v == "" {
				return
			}
			cleaned, r, tr := sanitizeText(v, MaxMetaBytes)
			meta[k] = cleaned
			r1 = r1 || r
			r2 = r2 || tr
		}
		addMeta("artifact_id", mapString(m, "id"))
		addMeta("collection", mapString(m, "collection"))
		addMeta("source", mapString(m, "source"))
		addMeta("digest", mapString(m, "digest"))
		addMeta("reason", reasonRaw)
		addMeta("pattern_family", mapString(m, "pattern_family"))
		addMeta("content_length", mapString(m, "content_length"))
		addMeta("action", mapString(m, "action"))
		addMeta("attempt_type", mapString(m, "type"))
		e := Entry{
			TS: ts, Source: SourceMirror, ID: hashID("mirror", line),
			Severity: sev, Event: event, Message: msg, Scope: "local",
			Metadata: meta, Redacted: r1 || r2, Truncated: tr1,
		}
		if !entryAfterCursor(e, st.cursor) {
			return false
		}
		entries = append(entries, e)
		return false
	})
	if serr != nil {
		return unavailable(SourceMirror, "read_failed")
	}
	return okOrEmpty(SourceMirror, entries, trunc)
}

func fetchUpdate(ctx context.Context, st *queryState) fetchResult {
	if st.req.Session != "" {
		return okOrEmpty(SourceUpdate, nil, false)
	}
	if !st.opts.OperatorLocal {
		return unavailable(SourceUpdate, "operator_only")
	}
	path := st.opts.UpdatePath
	if path == "" {
		return unavailable(SourceUpdate, "path_not_configured")
	}
	files, err := buildJSONLFiles(path)
	if err != nil {
		return unavailable(SourceUpdate, "unsafe_or_unreadable_path")
	}
	if len(files) == 0 {
		return okOrEmpty(SourceUpdate, nil, false)
	}
	entries := make([]Entry, 0, st.req.Limit+1)
	_, _, trunc, serr := scanJSONLNewest(ctx, files, st.maxScan, func(line string) bool {
		m, ok := decodeJSONObject(line)
		if !ok {
			return false
		}
		ts, ok := lineTS(m, "ts")
		if !ok {
			return false
		}
		t, _ := parseTS(ts)
		if t.Unix() < st.since {
			return true
		}
		if t.Unix() > st.until {
			return false
		}
		action := mapString(m, "action")
		outcome := mapString(m, "outcome")
		sev := SeverityInfo
		switch outcome {
		case "failed":
			sev = SeverityError
		case "refused":
			sev = SeverityWarn
		}
		if severityRank(sev) < st.minRank {
			return false
		}
		event, r1 := cleanField(action, MaxFieldBytes)
		msg, r2, tr1 := cleanMessage(outcome, 64)
		meta := map[string]string{
			"action":  cleanToken(action, 64),
			"outcome": cleanToken(outcome, 64),
		}
		for k, src := range map[string]string{
			"from_rev": "from_rev", "to_rev": "to_rev", "source": "source",
			"commit": "commit", "schema_changed": "schema_changed",
		} {
			if v := mapString(m, src); v != "" {
				cleaned, r := cleanField(v, MaxMetaBytes)
				meta[k] = cleaned
				r1 = r1 || r
			}
		}
		e := Entry{
			TS: ts, Source: SourceUpdate, ID: hashID("update", line),
			Severity: sev, Event: event, Message: msg, Scope: "local",
			Metadata: meta, Redacted: r1 || r2, Truncated: tr1,
		}
		if !entryAfterCursor(e, st.cursor) {
			return false
		}
		entries = append(entries, e)
		return false
	})
	if serr != nil {
		return unavailable(SourceUpdate, "read_failed")
	}
	return okOrEmpty(SourceUpdate, entries, trunc)
}

func fetchGatewayAudit(ctx context.Context, st *queryState) fetchResult {
	if st.req.Session != "" {
		return okOrEmpty(SourceGateway, nil, false)
	}
	path := st.opts.GatewayAuditPath
	if path == "" {
		return unavailable(SourceGateway, "gateway_audit_path_not_configured")
	}
	files, err := buildJSONLFiles(path)
	if err != nil {
		return unavailable(SourceGateway, "unsafe_or_unreadable_path")
	}
	if len(files) == 0 {
		return okOrEmpty(SourceGateway, nil, false)
	}
	entries := make([]Entry, 0, st.req.Limit+1)
	_, _, trunc, serr := scanJSONLNewest(ctx, files, st.maxScan, func(line string) bool {
		m, ok := decodeJSONObject(line)
		if !ok {
			return false
		}
		ts, ok := lineTS(m, "ts")
		if !ok {
			return false
		}
		t, _ := parseTS(ts)
		if t.Unix() < st.since {
			return true
		}
		if t.Unix() > st.until {
			return false
		}
		okVal := mapString(m, "ok") == "true"
		sev := SeverityInfo
		if !okVal {
			sev = SeverityError
		}
		if severityRank(sev) < st.minRank {
			return false
		}
		op := mapString(m, "operation")
		errCat := mapString(m, "error")
		rawMsg := op
		if !okVal && errCat != "" {
			rawMsg = op + " error=" + errCat
		}
		event, r1 := cleanField(op, MaxFieldBytes)
		msg, r2, tr1 := cleanMessage(rawMsg, MaxMessageBytes)
		meta := map[string]string{
			"req":            cleanToken(mapString(m, "req"), MaxMetaBytes),
			"transport":      cleanToken(mapString(m, "transport"), 64),
			"operation":      cleanToken(op, MaxFieldBytes),
			"backend_tool":   cleanToken(mapString(m, "backend_tool"), MaxFieldBytes),
			"backend_action": cleanToken(mapString(m, "backend_action"), MaxFieldBytes),
			"ok":             mapString(m, "ok"),
		}
		for _, k := range []string{"ms", "in_bytes", "out_bytes"} {
			if v := mapString(m, k); v != "" {
				meta[k] = v
			}
		}
		if errCat != "" {
			meta["error"] = cleanToken(errCat, 64)
		}
		if v := mapString(m, "outcome"); v != "" {
			meta["outcome"] = cleanToken(v, 64)
		}
		if v := mapString(m, "message_id"); v != "" {
			meta["message_id"] = cleanToken(v, 64)
		}
		refs := map[string]string{}
		if reqID := mapString(m, "req"); reqID != "" {
			refs["req"] = cleanToken(reqID, MaxFieldBytes)
		}
		if mid := mapString(m, "message_id"); mid != "" {
			refs["message_id"] = cleanToken(mid, MaxFieldBytes)
		}
		e := Entry{
			TS: ts, Source: SourceGateway, ID: hashID("gw", line),
			Severity: sev, Event: event, Message: msg,
			ProjectID: FixedOmegaProjectID, Agent: FixedOmegaAgentID, Scope: "project",
			Refs: nonEmptyMap(refs), Metadata: meta,
			Redacted: r1 || r2, Truncated: tr1,
		}
		if !entryAfterCursor(e, st.cursor) {
			return false
		}
		entries = append(entries, e)
		return false
	})
	if serr != nil {
		return unavailable(SourceGateway, "read_failed")
	}
	return okOrEmpty(SourceGateway, entries, trunc)
}
