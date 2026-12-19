package activationmonitor

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// standaloneSecretPatterns mask credential formats that can appear without a
// key/value separator. Key/value and authorization-header material is handled
// by redactCredentials first.
var standaloneSecretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`sk-[A-Za-z0-9_-]{8,}`),
	regexp.MustCompile(`(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{16,}`),
	regexp.MustCompile(`github_pat_[A-Za-z0-9_]{16,}`),
	regexp.MustCompile(`(?:AKIA|ASIA)[0-9A-Z]{16}`),
	regexp.MustCompile(`xox[baprs]-[A-Za-z0-9-]{10,}`),
	regexp.MustCompile(`(?i)\b(?:bearer|basic|digest)\s+[A-Za-z0-9._~+/=-]{4,}`),
	regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`),
}

var privateKeyBlockPattern = regexp.MustCompile(`(?is)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`)

const truncatedSuffix = "…"

// sensitiveKey reports whether a key/header/env name should have its value
// suppressed. It is deliberately conservative: erring toward redaction is
// preferred over leaking a credential in an unfamiliar but keyed format.
func sensitiveKey(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	if k == "" {
		return false
	}
	for _, needle := range []string{
		"password", "passwd", "passphrase", "secret", "token",
		"apikey", "api_key", "api-key", "access_key", "access-key",
		"private_key", "private-key", "credential", "authorization",
		"auth", "cookie", "bearer",
	} {
		if strings.Contains(k, needle) {
			return true
		}
	}
	return false
}

func isKeyByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' ||
		b >= '0' && b <= '9' || b == '_' || b == '-' || b == '.' || b == '$' || b == '@'
}

func isQuoteByte(b byte) bool { return b == '"' || b == '\'' || b == '`' }

func lineEnd(s string, from int) int {
	if from >= len(s) {
		return len(s)
	}
	if i := strings.IndexByte(s[from:], '\n'); i >= 0 {
		return from + i
	}
	return len(s)
}

// redactCredentials masks quoted JSON/quoted shell values, environment and
// YAML assignments, URL token query parameters and full authorization-header
// values. A sensitive key with an unquoted value suppresses the remainder of
// that line; quoted values are parsed through their closing quote (with
// backslash escapes) so a quoted passphrase containing whitespace is fully
// removed. Malformed/unclosed quoted values fail closed to the line end.
func redactCredentials(s string) (string, bool) {
	var b strings.Builder
	b.Grow(len(s))
	redacted := false
	i := 0
	for i < len(s) {
		c := s[i]
		if c != ':' && c != '=' {
			b.WriteByte(c)
			i++
			continue
		}
		// Find the candidate key immediately before the separator, allowing
		// spaces and an optional quote around the key.
		j := i - 1
		for j >= 0 && (s[j] == ' ' || s[j] == '\t') {
			j--
		}
		if j < 0 {
			b.WriteByte(c)
			i++
			continue
		}
		var key string
		keyEnd := j + 1
		if isQuoteByte(s[j]) {
			q := s[j]
			k := j - 1
			for k >= 0 && s[k] != q {
				k--
			}
			if k < 0 {
				// Unbalanced quote before a separator: avoid guessing.
				b.WriteByte(c)
				i++
				continue
			}
			key = s[k+1 : j]
		} else {
			k := j
			for k >= 0 && isKeyByte(s[k]) {
				k--
			}
			key = s[k+1 : keyEnd]
		}
		if key == "" || !sensitiveKey(key) {
			b.WriteByte(c)
			i++
			continue
		}
		v := i + 1
		for v < len(s) && (s[v] == ' ' || s[v] == '\t') {
			v++
		}
		replacement := "[REDACTED]"
		valueEnd := v
		if v < len(s) && isQuoteByte(s[v]) {
			q := s[v]
			k := v + 1
			found := false
			for k < len(s) {
				if s[k] == '\\' && k+1 < len(s) {
					k += 2
					continue
				}
				if s[k] == q {
					k++
					found = true
					break
				}
				if s[k] == '\n' || s[k] == '\r' {
					break
				}
				k++
			}
			if found {
				valueEnd = k
				replacement = string(q) + "[REDACTED]" + string(q)
			} else {
				// Unterminated quote: suppress through this line.
				valueEnd = lineEnd(s, v)
				replacement = string(q) + "[REDACTED]"
			}
		} else {
			// Environment assignment, unquoted header remainder or bare
			// value: suppress through the end of the line. This covers
			// Basic/Digest authorization values and space-containing values
			// conservatively.
			valueEnd = lineEnd(s, v)
			replacement = "[REDACTED]"
		}
		// Builder holds s[:i] (the key was already copied byte-for-byte).
		b.WriteString(s[i:v])
		b.WriteString(replacement)
		redacted = true
		i = valueEnd
	}
	return b.String(), redacted
}

// skipCSI consumes a CSI parameter/intermediate sequence through its final
// byte 0x40..0x7e. Malformed input is skipped to end of string.
func skipCSI(s string, i int) int {
	for i < len(s) {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r >= 0x40 && r <= 0x7e {
			return i + size
		}
		i += size
	}
	return i
}

// skipStringTerminated consumes an OSC/DCS/SOS/PM/APC payload through BEL
// (0x07) or ST (ESC \ or U+009C). Malformed/unterminated sequences are
// suppressed to end of string.
func skipStringTerminated(s string, i int) int {
	for i < len(s) {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == 0x07 || r == 0x9c {
			return i + size
		}
		if r == 0x1b && i+size < len(s) && s[i+size] == '\\' {
			return i + size + 1
		}
		i += size
	}
	return i
}

// stripTerminalAndUnsafe removes complete terminal escape sequences
// (CSI/OSC/DCS/SOS/PM/APC, including OSC 52 clipboard payloads), C0/C1
// controls, DEL, and unsafe Unicode format controls (bidi overrides/isolates,
// zero-width formatting, BOM, etc.). Newlines and tabs are retained for
// readable multi-line output.
func stripTerminalAndUnsafe(s string) (string, bool) {
	out := make([]byte, 0, len(s))
	lineStart := 0
	dropLine := false
	changed := false
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			// Drop invalid UTF-8 bytes rather than emitting arbitrary bytes.
			changed = true
			i++
			continue
		}
		if dropLine {
			if r == '\n' {
				out = append(out, '\n')
				lineStart = len(out)
				dropLine = false
			}
			i += size
			continue
		}
		switch {
		case r == 0x1b: // ESC
			changed = true
			i += size
			if i >= len(s) {
				continue
			}
			next, nsize := utf8.DecodeRuneInString(s[i:])
			switch next {
			case '[': // CSI
				i += nsize
				i = skipCSI(s, i)
			case ']': // OSC (including OSC 52)
				i += nsize
				i = skipStringTerminated(s, i)
			case 'P', 'X', '^', '_': // DCS / SOS / PM / APC
				i += nsize
				i = skipStringTerminated(s, i)
			default:
				// Two-byte ESC sequence or malformed ESC: drop both bytes.
				i += nsize
			}
		case r == 0x9b: // C1 CSI
			changed = true
			i += size
			i = skipCSI(s, i)
		case r == 0x9d: // C1 OSC
			changed = true
			i += size
			i = skipStringTerminated(s, i)
		case r == 0x90 || r == 0x98 || r == 0x9e || r == 0x9f: // C1 string controls
			changed = true
			i += size
			i = skipStringTerminated(s, i)
		case r == '\n':
			out = append(out, '\n')
			lineStart = len(out)
			i += size
		case r == '\t':
			out = append(out, '\t')
			i += size
		case r == '\r':
			changed = true
			i += size
			if i < len(s) && s[i] == '\n' {
				continue
			}
			out = append(out, '\n')
			lineStart = len(out)
		case r < 0x20 || r == 0x7f:
			changed = true
			i += size // other C0 controls and DEL
		case r >= 0x80 && r <= 0x9f:
			changed = true
			i += size // other C1 controls
		case r == 0x2028 || r == 0x2029:
			changed = true
			out = append(out, '\n')
			lineStart = len(out)
			i += size
		case unicode.Is(unicode.Cf, r):
			// Format controls (bidi overrides/isolates, zero-width/BOM, etc.)
			// can make displayed text deceptive. Suppress the whole line rather
			// than rendering a reordered/partial view.
			changed = true
			out = out[:lineStart]
			dropLine = true
			i += size
		default:
			out = utf8.AppendRune(out, r)
			i += size
		}
	}
	return string(out), changed
}

// sanitizeText strips terminal/control sequences, redacts credential-like
// material and bounds the result. keepTail selects whether to retain the most
// recent suffix (session output) or the leading text (subjects/labels).
func sanitizeText(raw string, maxBytes int, keepTail bool) (text string, redacted bool, truncated bool) {
	if maxBytes <= 0 {
		maxBytes = 1
	}
	var clean string
	var sanitizedChanged bool
	clean, sanitizedChanged = stripTerminalAndUnsafe(raw)
	if sanitizedChanged {
		redacted = true
	}

	if privateKeyBlockPattern.MatchString(clean) {
		clean = privateKeyBlockPattern.ReplaceAllString(clean, "[REDACTED PRIVATE KEY MATERIAL]")
		redacted = true
	}
	var changed bool
	clean, changed = redactCredentials(clean)
	if changed {
		redacted = true
	}
	for _, pattern := range standaloneSecretPatterns {
		if !pattern.MatchString(clean) {
			continue
		}
		clean = pattern.ReplaceAllString(clean, "[REDACTED]")
		redacted = true
	}

	clean = strings.TrimSpace(clean)
	if truncateUTF8Bytes(clean, maxBytes, keepTail) != clean {
		clean = truncateUTF8Bytes(clean, maxBytes, keepTail)
		truncated = true
	}
	return clean, redacted, truncated
}

// truncateUTF8Bytes bounds s to at most maxBytes of valid UTF-8, cutting at a
// rune boundary and adding an ellipsis when content was removed.
func truncateUTF8Bytes(s string, maxBytes int, keepTail bool) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	suffixBytes := len(truncatedSuffix)
	if maxBytes <= suffixBytes {
		return string([]rune(truncatedSuffix)[:1])
	}
	budget := maxBytes - suffixBytes
	if keepTail {
		start := len(s) - budget
		for start < len(s) && !utf8.RuneStart(s[start]) {
			start++
		}
		return truncatedSuffix + s[start:]
	}
	end := budget
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	if end == 0 {
		// The first rune is larger than the byte budget.
		_, size := utf8.DecodeRuneInString(s)
		if size > maxBytes {
			return "?"
		}
		return s[:size]
	}
	return strings.TrimRight(s[:end], " \t\n") + truncatedSuffix
}

// sanitizeLine collapses line breaks and bounds a short metadata label.
func sanitizeLine(raw string, maxBytes int) (string, bool, bool) {
	text, redacted, truncated := sanitizeText(raw, maxBytes, false)
	text = strings.Join(strings.Fields(text), " ")
	return text, redacted, truncated
}

func sanitizeMetadata(raw string, maxBytes int) string {
	text, _, _ := sanitizeLine(raw, maxBytes)
	return text
}
