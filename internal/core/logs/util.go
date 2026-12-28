package logs

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/flowbyte-com/mpm-safetext"
)

const tsLayout = "2006-01-02T15:04:05.000000000Z"

func formatTS(t time.Time) string {
	return t.UTC().Format(tsLayout)
}

func parseTS(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05", "2006-01-02 15:04:05.999999999"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func severityRank(s string) int {
	switch s {
	case SeverityDebug:
		return 0
	case SeverityInfo:
		return 1
	case SeverityWarn:
		return 2
	case SeverityError:
		return 3
	case SeverityCritical:
		return 4
	default:
		return -1
	}
}

func normalizeSeverityInput(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return SeverityDebug, true
	}
	if severityRank(s) < 0 {
		return "", false
	}
	return s, true
}

func normalizeSeverity(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if severityRank(s) < 0 {
		return SeverityInfo
	}
	return s
}

func sanitizeText(raw string, max int) (string, bool, bool) {
	return safetext.SanitizeLine(raw, max)
}

func cleanMessage(raw string, max int) (string, bool, bool) {
	return sanitizeText(raw, max)
}

func cleanField(raw string, max int) (string, bool) {
	text, redacted, _ := sanitizeText(raw, max)
	return text, redacted
}

func cleanToken(raw string, max int) string {
	t, _, _ := sanitizeText(strings.TrimSpace(raw), max)
	return t
}

func hashID(prefix string, parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	sum := hex.EncodeToString(h.Sum(nil))[:16]
	if prefix == "" {
		return sum
	}
	return prefix + "-" + sum
}

func controlFree(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

type cursorKey struct {
	Version int    `json:"v"`
	TS      string `json:"ts"`
	Source  string `json:"source"`
	ID      string `json:"id"`
}

func encodeCursor(e Entry) string {
	b, _ := json.Marshal(cursorKey{Version: 1, TS: e.TS, Source: e.Source, ID: e.ID})
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeCursor(raw string) (*cursorKey, error) {
	if raw == "" {
		return nil, nil
	}
	if len(raw) > MaxCursorBytes {
		return nil, fmt.Errorf("cursor exceeds %d bytes", MaxCursorBytes)
	}
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil, fmt.Errorf("cursor is not valid opaque base64url")
	}
	var c cursorKey
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("cursor is malformed")
	}
	if c.Version != 1 {
		return nil, fmt.Errorf("unsupported cursor version")
	}
	t, ok := parseTS(c.TS)
	if !ok {
		return nil, fmt.Errorf("cursor timestamp is invalid")
	}
	// Canonicalize the timestamp to the single stored representation so a
	// caller cannot express the same instant in a different RFC3339 form and
	// make raw string keyset comparisons duplicate or skip entries.
	c.TS = formatTS(t)
	if !IsKnownSource(c.Source) {
		return nil, fmt.Errorf("cursor source is invalid")
	}
	if c.ID == "" || len(c.ID) > 256 || !controlFree(c.ID) {
		return nil, fmt.Errorf("cursor id is invalid")
	}
	return &c, nil
}

// entryAfterCursor implements the deterministic newest-first ordering:
// (ts desc, source asc, id desc). It reports whether e is strictly after c.
func entryAfterCursor(e Entry, c *cursorKey) bool {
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

func entryLess(a, b Entry) bool {
	if a.TS != b.TS {
		return a.TS > b.TS
	}
	if a.Source != b.Source {
		return a.Source < b.Source
	}
	return a.ID > b.ID
}

// sqlCursorClause returns a conservative bound for integer-second source
// timestamps. Exact ordering is still enforced by entryAfterCursor in Go.
func sqlCursorClause(source string, c *cursorKey, col, idCol string, args *[]interface{}) string {
	if c == nil {
		return ""
	}
	ct, ok := parseTS(c.TS)
	if !ok {
		return ""
	}
	sec := ct.Unix()
	nanos := ct.Nanosecond()
	cmp := ">="
	switch {
	case source == c.Source:
		if nanos == 0 {
			*args = append(*args, sec, sec, c.ID)
			return fmt.Sprintf(" AND (%s < ? OR (%s = ? AND %s < ?))", col, col, idCol)
		}
		*args = append(*args, sec)
		return fmt.Sprintf(" AND %s <= ?", col)
	case source > c.Source:
		*args = append(*args, sec)
		return fmt.Sprintf(" AND %s <= ?", col)
	default: // source < c.Source
		if nanos > 0 {
			*args = append(*args, sec)
			return fmt.Sprintf(" AND %s <= ?", col)
		}
		*args = append(*args, sec)
		return fmt.Sprintf(" AND %s < ?", col)
	}
	_ = cmp
	return ""
}

// ParseTimeFlag parses a CLI/MCP time value: positive epoch seconds or
// RFC3339/RFC3339Nano.
func ParseTimeFlag(raw string) (int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	if n, err := time.ParseDuration("0s"); err == nil {
		_ = n
	}
	if allDigitsASCII(raw) {
		var n int64
		for _, c := range raw {
			n = n*10 + int64(c-'0')
			if n > 1<<62 {
				return 0, fmt.Errorf("timestamp out of range")
			}
		}
		if n <= 0 {
			return 0, fmt.Errorf("timestamp must be positive")
		}
		return n, nil
	}
	t, ok := parseTS(raw)
	if !ok {
		return 0, fmt.Errorf("must be epoch seconds or RFC3339")
	}
	return t.Unix(), nil
}

func allDigitsASCII(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
