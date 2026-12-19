package activationmonitor

import "github.com/flowbyte-com/mpm/internal/safetext"

// Thin local wrappers keep the monitor's existing sanitizer call sites and
// package-level redaction tests intact while the shared implementation lives
// in internal/safetext (reused by the local bash history store).
func sanitizeText(raw string, maxBytes int, keepTail bool) (string, bool, bool) {
	return safetext.SanitizeText(raw, maxBytes, keepTail)
}

func sanitizeLine(raw string, maxBytes int) (string, bool, bool) {
	return safetext.SanitizeLine(raw, maxBytes)
}

func sanitizeMetadata(raw string, maxBytes int) string {
	return safetext.SanitizeMetadata(raw, maxBytes)
}

func sensitiveKey(key string) bool {
	return safetext.SensitiveKey(key)
}
