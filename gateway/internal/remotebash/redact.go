// Package remotebash owns the restricted remote Bash runner and bounded
// private attempt history. The conservative sanitizer below mirrors
// internal/safetext/redact.go for the separate gateway Go module.
package remotebash

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// standaloneSecretPatterns mask credential formats that can appear without a
// key/value separator. Key/value, URL, CLI-option and authorization-header
// material is handled by the structured credential passes first.
var standaloneSecretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`sk-[A-Za-z0-9_-]{8,}`),
	regexp.MustCompile(`(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{16,}`),
	regexp.MustCompile(`github_pat_[A-Za-z0-9_]{16,}`),
	regexp.MustCompile(`(?:AKIA|ASIA)[0-9A-Z]{16}`),
	regexp.MustCompile(`AIza[0-9A-Za-z_-]{20,}`),
	regexp.MustCompile(`xox[baprs]-[A-Za-z0-9-]{10,}`),
	regexp.MustCompile(`(?i)\b(?:bearer|basic|digest)\s+[A-Za-z0-9._~+/=-]{4,}`),
	regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`),
}

var privateKeyBlockPattern = regexp.MustCompile(`(?is)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`)

const truncatedSuffix = "…"

// sensitiveKeyTokens are identifier components that unambiguously name
// credential-bearing material when they appear as a whole token.
var sensitiveKeyTokens = map[string]struct{}{
	"password": {}, "passwords": {}, "passwd": {}, "passphrase": {}, "passphrases": {},
	"secret": {}, "secrets": {}, "token": {}, "tokens": {},
	"key": {}, "keys": {}, "apikey": {}, "apikeys": {},
	"credential": {}, "credentials": {},
	"authorization": {}, "auth": {}, "authentication": {}, "oauth": {}, "oauth2": {},
	"cookie": {}, "cookies": {}, "bearer": {},
	"sig": {}, "sigs": {}, "signature": {}, "signatures": {},
	"jwt": {},
}

// benignKeyTokens are ordinary words containing "key" that must not be
// misclassified as credential identifiers. They remain readable in output.
var benignKeyTokens = map[string]struct{}{
	"monkey": {}, "donkey": {}, "turkey": {}, "hockey": {}, "whiskey": {},
	"jockey": {}, "lackey": {}, "turnkey": {}, "keyboard": {}, "keyword": {},
	"keynote": {}, "keypad": {}, "keyhole": {}, "keystone": {}, "keystroke": {},
}

var keyMetadataSuffixes = map[string]struct{}{
	"id": {}, "ids": {}, "name": {}, "value": {}, "values": {}, "pair": {},
	"pairs": {}, "secret": {}, "token": {}, "file": {}, "path": {}, "ring": {},
	"store": {}, "version": {}, "type": {}, "prefix": {}, "suffix": {},
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// splitKeyTokens splits an identifier on punctuation, camelCase and
// acronym-to-word boundaries (SIGNING_KEY -> signing, key;
// signingKey -> signing, key; X-Amz-Signature -> x, amz, signature).
func splitKeyTokens(key string) []string {
	runes := []rune(key)
	out := make([]string, 0, 4)
	cur := make([]rune, 0, 16)
	flush := func() {
		if len(cur) > 0 {
			out = append(out, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if unicode.IsUpper(r) && len(cur) > 0 {
			prev := runes[i-1]
			nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
			if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextLower) {
				flush()
			}
		}
		cur = append(cur, r)
	}
	flush()
	return out
}

func keyTokenSensitive(tok string) bool {
	if _, ok := sensitiveKeyTokens[tok]; ok {
		return true
	}
	// AWS SigV4-style identifiers.
	if strings.HasPrefix(tok, "sigv") && len(tok) > 4 && allDigits(tok[4:]) {
		return true
	}
	if _, benign := benignKeyTokens[tok]; benign {
		return false
	}
	// Any other identifier containing "key" (APIKEY, SIGNINGKEY, somekey,
	// keysomething, keyId, etc.) is conservatively credential-like. Ordinary
	// words such as monkey/keyboard/keyword are exempted above.
	if strings.Contains(tok, "key") {
		return true
	}
	if strings.HasSuffix(tok, "sig") && len(tok) > 3 {
		return true
	}
	if strings.HasPrefix(tok, "sig") && len(tok) > 3 {
		if _, ok := keyMetadataSuffixes[tok[3:]]; ok {
			return true
		}
	}
	for _, suffix := range []string{
		"secret", "secrets", "password", "passwd", "passphrase", "token", "tokens",
		"credential", "credentials", "signature", "signatures", "authorization",
		"cookie", "cookies", "bearer",
	} {
		if strings.HasSuffix(tok, suffix) && len(tok) > len(suffix) {
			return true
		}
	}
	for _, prefix := range []string{
		"password", "passwd", "passphrase", "secret", "credential",
		"signature", "authorization",
	} {
		if strings.HasPrefix(tok, prefix) && len(tok) > len(prefix) {
			return true
		}
	}
	if strings.HasPrefix(tok, "key") && len(tok) > 3 {
		if _, ok := keyMetadataSuffixes[tok[3:]]; ok {
			return true
		}
	}
	if strings.HasPrefix(tok, "token") && len(tok) > 5 {
		if _, ok := keyMetadataSuffixes[tok[5:]]; ok {
			return true
		}
	}
	return false
}

// SensitiveKey reports whether a key/header/env/query/flag name should have
// its value suppressed. It is deliberately conservative, but tokenizes names
// so ordinary words (monkey, keyboard, design, author) are not misclassified.
func SensitiveKey(key string) bool {
	tokens := splitKeyTokens(strings.TrimSpace(key))
	if len(tokens) == 0 {
		return false
	}
	for _, tok := range tokens {
		if keyTokenSensitive(tok) {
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

func leadingIndent(line string) int {
	n := 0
	for n < len(line) && (line[n] == ' ' || line[n] == '\t') {
		n++
	}
	return n
}

func yamlLineKey(line string) (key, rest string, ok bool) {
	trim := strings.TrimLeft(line, " \t")
	if strings.HasPrefix(trim, "- ") {
		trim = strings.TrimLeft(trim[2:], " \t")
	}
	if trim == "" {
		return "", "", false
	}
	if isQuoteByte(trim[0]) {
		q := trim[0]
		end := strings.IndexByte(trim[1:], q)
		if end < 0 {
			return "", "", false
		}
		key = trim[1 : 1+end]
		after := trim[2+end:]
		if !strings.HasPrefix(after, ":") {
			return "", "", false
		}
		return key, after[1:], true
	}
	colon := strings.IndexByte(trim, ':')
	if colon <= 0 {
		return "", "", false
	}
	key = strings.TrimSpace(trim[:colon])
	if key == "" {
		return "", "", false
	}
	return key, trim[colon+1:], true
}

func isBlockScalarIndicator(rest string) bool {
	v := strings.TrimSpace(rest)
	if v == "" || (v[0] != '|' && v[0] != '>') {
		return false
	}
	i := 1
	for i < len(v) && (v[i] == '+' || v[i] == '-' || (v[i] >= '1' && v[i] <= '9')) {
		i++
	}
	tail := strings.TrimSpace(v[i:])
	return tail == "" || strings.HasPrefix(tail, "#")
}

// redactYAMLBlockScalars suppresses the indented payload of a block scalar
// (e.g. "password: |") whose key is credential-like. The key header itself is
// still processed by redactCredentials.
func redactYAMLBlockScalars(s string) (string, bool) {
	if !strings.Contains(s, ":") || (!strings.Contains(s, "|") && !strings.Contains(s, ">")) {
		return s, false
	}
	lines := strings.SplitAfter(s, "\n")
	var b strings.Builder
	b.Grow(len(s))
	changed := false
	inBlock := false
	baseIndent := 0
	for _, raw := range lines {
		line := raw
		nl := ""
		if strings.HasSuffix(line, "\n") {
			line = strings.TrimSuffix(line, "\n")
			nl = "\n"
		}
		if inBlock {
			if strings.TrimSpace(line) == "" {
				b.WriteString(raw)
				continue
			}
			indent := leadingIndent(line)
			if indent > baseIndent {
				b.WriteString(line[:indent])
				b.WriteString("[REDACTED]")
				b.WriteString(nl)
				changed = true
				continue
			}
			inBlock = false
		}
		if key, rest, ok := yamlLineKey(line); ok && SensitiveKey(key) && isBlockScalarIndicator(rest) {
			inBlock = true
			baseIndent = leadingIndent(line)
		}
		b.WriteString(raw)
	}
	if !changed {
		return s, false
	}
	return b.String(), true
}

func isURLAuthorityEnd(b byte) bool {
	switch b {
	case '/', '?', '#', ' ', '\t', '\r', '\n', '"', '\'', '`', '<', '>', ')', ']', '}':
		return true
	}
	return false
}

// redactURLUserinfo suppresses credentials in URL authority userinfo
// (https://user:password@host/path) while preserving the host and path.
func redactURLUserinfo(s string) (string, bool) {
	var b strings.Builder
	last := 0
	changed := false
	pos := 0
	for pos < len(s) {
		idx := strings.Index(s[pos:], "://")
		if idx < 0 {
			break
		}
		authStart := pos + idx + 3
		end := authStart
		for end < len(s) && !isURLAuthorityEnd(s[end]) {
			end++
		}
		seg := s[authStart:end]
		at := strings.LastIndexByte(seg, '@')
		if at > 0 {
			b.WriteString(s[last:authStart])
			b.WriteString("[REDACTED]")
			last = authStart + at
			changed = true
		}
		pos = end
	}
	if !changed {
		return s, false
	}
	b.WriteString(s[last:])
	return b.String(), true
}

func isFlagStart(s string, i int) bool {
	if i > 0 {
		switch s[i-1] {
		case ' ', '\t', '\n', '\r', '(', '[', '{', '"', '\'', '`', '=', ':':
		default:
			return false
		}
	}
	j := i + 1
	if j < len(s) && s[j] == '-' {
		j++
	}
	if j >= len(s) {
		return false
	}
	c := s[j]
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func isFlagNameByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' ||
		b >= '0' && b <= '9' || b == '_' || b == '-' || b == '.'
}

func scanFlagValue(s string, v int) (int, string, bool) {
	if v >= len(s) {
		return 0, "", false
	}
	if isQuoteByte(s[v]) {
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
			return k, string(q) + "[REDACTED]" + string(q), true
		}
		return lineEnd(s, v), string(q) + "[REDACTED]", true
	}
	k := v
	for k < len(s) && s[k] != ' ' && s[k] != '\t' && s[k] != '\n' && s[k] != '\r' {
		k++
	}
	return k, "[REDACTED]", true
}

// redactCLIOptions suppresses the value of space-separated or '='-joined
// credential command-line flags (e.g. --api-key secret, --signing-key=...).
func redactCLIOptions(s string) (string, bool) {
	var b strings.Builder
	b.Grow(len(s))
	changed := false
	i := 0
	for i < len(s) {
		if s[i] != '-' || !isFlagStart(s, i) {
			b.WriteByte(s[i])
			i++
			continue
		}
		prefix := 1
		if i+1 < len(s) && s[i+1] == '-' {
			prefix = 2
		}
		j := i + prefix
		nameStart := j
		for j < len(s) && isFlagNameByte(s[j]) {
			j++
		}
		if j == nameStart || !SensitiveKey(s[nameStart:j]) {
			b.WriteString(s[i:j])
			i = j
			continue
		}
		if j < len(s) && s[j] == '=' {
			v := j + 1
			for v < len(s) && (s[v] == ' ' || s[v] == '\t') {
				v++
			}
			if v >= len(s) || s[v] == '\n' || s[v] == '\r' {
				b.WriteString(s[i : j+1])
				i = j + 1
				continue
			}
			valueEnd, replacement, ok := scanFlagValue(s, v)
			if !ok {
				b.WriteByte(s[i])
				i++
				continue
			}
			b.WriteString(s[i:v])
			b.WriteString(replacement)
			changed = true
			i = valueEnd
			continue
		}
		k := j
		for k < len(s) && (s[k] == ' ' || s[k] == '\t') {
			k++
		}
		if k == j || k >= len(s) || s[k] == '\n' || s[k] == '\r' {
			b.WriteString(s[i:j])
			i = j
			continue
		}
		valueEnd, replacement, ok := scanFlagValue(s, k)
		if !ok {
			b.WriteString(s[i:j])
			i = j
			continue
		}
		b.WriteString(s[i:k])
		b.WriteString(replacement)
		changed = true
		i = valueEnd
	}
	if !changed {
		return s, false
	}
	return b.String(), true
}

func isURLQueryKey(s string, keyStart int) bool {
	if keyStart <= 0 || keyStart > len(s) {
		return false
	}
	prev := s[keyStart-1]
	return prev == '?' || prev == '&'
}

func isURLQueryValueEnd(b byte) bool {
	switch b {
	case '&', '#', ' ', '\t', '\r', '\n', '"', '\'', '`', '<', '>', ')', ']', '}', ';':
		return true
	}
	return false
}

// redactCredentials masks quoted JSON/quoted shell values, environment and
// YAML assignments, URL query parameters, CLI-style key/values and full
// authorization-header values. A sensitive key with an unquoted value
// suppresses the remainder of that line (except URL query parameters, whose
// value ends at the query delimiter); quoted values are parsed through their
// closing quote (with backslash escapes) so a quoted passphrase containing
// whitespace is fully removed. Malformed/unclosed quoted values fail closed
// to the line end.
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
		keyStart := -1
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
			keyStart = k + 1
			key = s[keyStart:j]
		} else {
			k := j
			for k >= 0 && isKeyByte(s[k]) {
				k--
			}
			keyStart = k + 1
			key = s[keyStart:keyEnd]
		}
		if key == "" || !SensitiveKey(key) {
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
		switch {
		case v < len(s) && isQuoteByte(s[v]):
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
		case c == '=' && isURLQueryKey(s, keyStart):
			k := v
			for k < len(s) && !isURLQueryValueEnd(s[k]) {
				k++
			}
			valueEnd = k
			replacement = "[REDACTED]"
		default:
			// Environment assignment, CLI-style key/value, unquoted header
			// remainder or bare value: suppress through end of line.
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

// SanitizeText strips terminal/control sequences, redacts credential-like
// material and bounds the result. keepTail selects whether to retain the most
// recent suffix (session output) or the leading text (subjects/labels).
func SanitizeText(raw string, maxBytes int, keepTail bool) (text string, redacted bool, truncated bool) {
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
	for _, pass := range []func(string) (string, bool){
		redactYAMLBlockScalars,
		redactURLUserinfo,
		redactCLIOptions,
		redactCredentials,
	} {
		var changed bool
		clean, changed = pass(clean)
		if changed {
			redacted = true
		}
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

// SanitizeLine collapses line breaks and bounds a short metadata label.
func SanitizeLine(raw string, maxBytes int) (string, bool, bool) {
	text, redacted, truncated := SanitizeText(raw, maxBytes, false)
	text = strings.Join(strings.Fields(text), " ")
	return text, redacted, truncated
}

func SanitizeMetadata(raw string, maxBytes int) string {
	text, _, _ := SanitizeLine(raw, maxBytes)
	return text
}
