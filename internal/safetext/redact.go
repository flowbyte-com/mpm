// Package safetext is the compatibility facade over the shared
// github.com/flowbyte-com/mpm-safetext module. The implementation lives in a
// standalone module so both the root mpm module and the mpm-core/tools module
// reuse the same redaction rules without a module cycle.
package safetext

import st "github.com/flowbyte-com/mpm-safetext"

func SensitiveKey(key string) bool { return st.SensitiveKey(key) }

func SanitizeText(raw string, maxBytes int, keepTail bool) (string, bool, bool) {
	return st.SanitizeText(raw, maxBytes, keepTail)
}

func SanitizeLine(raw string, maxBytes int) (string, bool, bool) {
	return st.SanitizeLine(raw, maxBytes)
}

func SanitizeMetadata(raw string, maxBytes int) string { return st.SanitizeMetadata(raw, maxBytes) }
