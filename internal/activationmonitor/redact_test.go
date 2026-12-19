package activationmonitor

import (
	"strings"
	"testing"
)

func TestSanitizeTextProtectsCredentialsAndKeepsValidUTF8(t *testing.T) {
	raw := "\x1b[32mworking\x1b[0m\n" +
		"Authorization: Bearer abcdefghijklmnop\n" +
		"url=https://example.test/x?token=querysecret&ok=1\n" +
		"-----BEGIN PRIVATE KEY-----\nprivate-key-body-secret\n-----END PRIVATE KEY-----\n" +
		strings.Repeat("é", 1000)
	out, redacted, truncated := sanitizeText(raw, 256, true)
	if !redacted || !truncated || len(out) > 256 || !strings.Contains(out, "…") {
		t.Fatalf("sanitize result redacted=%v truncated=%v bytes=%d out=%q", redacted, truncated, len(out), out)
	}
	for _, secret := range []string{
		"abcdefghijklmnop", "querysecret", "private-key-body-secret", "\x1b[", "BEGIN PRIVATE KEY",
	} {
		if strings.Contains(out, secret) {
			t.Errorf("sanitized output leaked %q: %q", secret, out)
		}
	}
	// Truncation must not cut a multi-byte rune.
	if !strings.Contains(out, "é") || strings.ContainsRune(out, '\uFFFD') {
		t.Errorf("truncation broke UTF-8: %q", out)
	}
}

func TestSanitizeLineCollapsesAndRedacts(t *testing.T) {
	out, redacted, _ := sanitizeLine("line one\n\tpassword=supersecret line two", 120)
	if !redacted || strings.Contains(out, "supersecret") || strings.ContainsAny(out, "\n\t") {
		t.Fatalf("sanitizeLine = %q redacted=%v", out, redacted)
	}
}
