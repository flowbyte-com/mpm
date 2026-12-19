// Package activationmonitor provides the read-only `mpm activation monitor`
// view and optional immediate desktop notifications for scheduler-launched
// activation sessions.
//
// The package never writes the MPM database or consumes correspondence: it
// only selects existing activation ledger and pigeonhole metadata rows through
// a caller-supplied read-only database handle, plus the existing read-only
// OpenCode session.message.list API for bounded assistant output.
package activationmonitor

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// redactionPatterns mask credential-like material before any monitor text is
// written to a terminal, JSON stream or desktop notification. The list is a
// defence in depth; the monitor also avoids reading user prompts, message
// bodies and raw runtime output.
var redactionPatterns = []*regexp.Regexp{
	regexp.MustCompile(`sk-[A-Za-z0-9_-]{8,}`),
	regexp.MustCompile(`(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{16,}`),
	regexp.MustCompile(`github_pat_[A-Za-z0-9_]{16,}`),
	regexp.MustCompile(`AKIA[0-9A-Z]{16}`),
	regexp.MustCompile(`xox[baprs]-[A-Za-z0-9-]{10,}`),
	regexp.MustCompile(`(?i)bearer\s+[A-Za-z0-9._~+/-]{8,}=*`),
	regexp.MustCompile(`(?i)(?:api[_-]?key|apikey|secret|password|passwd|token|authorization|auth)\s*[:=]\s*[^\s,;]+`),
	regexp.MustCompile(`(?i)([?&](?:token|key|api_key|access_token|sig|signature)=)[^&\s]+`),
	regexp.MustCompile(`(?i)([A-Za-z_][A-Za-z0-9_]*(?:key|secret|token|password|passwd|auth)[A-Za-z0-9_]*)\s*[:=]\s*[^\s,;]+`),
}

var privateKeyBlockPattern = regexp.MustCompile(`(?is)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`)

var ansiEscapePattern = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

const truncatedSuffix = "…"

// sanitizeText strips terminal/control sequences, redacts credential-like
// material and bounds the result. keepTail selects whether to retain the most
// recent suffix (session output) or the leading text (subjects/labels).
func sanitizeText(raw string, maxBytes int, keepTail bool) (text string, redacted bool, truncated bool) {
	if maxBytes <= 0 {
		maxBytes = 1
	}
	clean := strings.ReplaceAll(raw, "\r\n", "\n")
	clean = strings.ReplaceAll(clean, "\r", "\n")
	clean = ansiEscapePattern.ReplaceAllString(clean, "")

	// Strip C0/C1 control characters except newline and tab.
	var b strings.Builder
	for _, r := range clean {
		switch {
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
			// drop terminal controls
		default:
			b.WriteRune(r)
		}
	}
	clean = b.String()

	if privateKeyBlockPattern.MatchString(clean) {
		clean = privateKeyBlockPattern.ReplaceAllString(clean, "[REDACTED PRIVATE KEY MATERIAL]")
		redacted = true
	}
	for _, pattern := range redactionPatterns {
		if !pattern.MatchString(clean) {
			continue
		}
		clean = pattern.ReplaceAllStringFunc(clean, func(match string) string {
			// Preserve a leading key/URL parameter name where the pattern
			// captured it; never echo the value.
			if strings.ContainsAny(match, "=&") {
				if eq := strings.IndexByte(match, '='); eq > 0 && eq < 64 {
					return match[:eq+1] + "[REDACTED]"
				}
			}
			if colon := strings.IndexByte(match, ':'); colon > 0 && colon < 64 {
				return match[:colon+1] + " [REDACTED]"
			}
			return "[REDACTED]"
		})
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
