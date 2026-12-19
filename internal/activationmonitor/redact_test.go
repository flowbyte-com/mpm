package activationmonitor

import (
	"strings"
	"testing"
)

func TestSanitizeTextProtectsAllReproducedCredentialFormats(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		secrets []string
	}{
		{
			name:    "authorization_basic",
			raw:     "Authorization: Basic dXNlcjpwYXNzd29yZA==",
			secrets: []string{"dXNlcjpwYXNzd29yZA=="},
		},
		{
			name:    "authorization_digest",
			raw:     `Authorization: Digest username="u", response="deadbeefsecret"`,
			secrets: []string{"deadbeefsecret", "username=\"u\""},
		},
		{
			name:    "json_object",
			raw:     `JSON {"password":"hunter2secret","api_key":"keysecret123","token":"toksecret456"}`,
			secrets: []string{"hunter2secret", "keysecret123", "toksecret456"},
		},
		{
			name:    "quoted_whitespace",
			raw:     `password = "my spaced passphrase"` + "\n" + `"client_secret": "another spaced secret"`,
			secrets: []string{"my spaced passphrase", "another spaced secret"},
		},
		{
			name: "environment_assignments",
			raw: strings.Join([]string{
				`SECRET_VALUE=topsecretvalue`,
				`aws_secret_access_key = wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY`,
				`api_key = anothersecret`,
				`client_secret: abcdef123456`,
				`YAML password: hunter2secret`,
			}, "\n"),
			secrets: []string{"topsecretvalue", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "anothersecret", "abcdef123456", "hunter2secret"},
		},
		{
			name: "url_and_bearer",
			raw: strings.Join([]string{
				`URL https://e.test/x?token=querysecret&ok=1`,
				`Bearer abcdefghijklmnop`,
				`sk-supersecret1234567890`,
				`ghp_abcdefghijklmnopqrstuvwxyz0123456789`,
				`github_pat_abcdefghijklmnopqrstuv`,
				`AKIAABCDEFGHIJKLMNOP`,
				`xoxb-1234567890-abcdefghij`,
			}, "\n"),
			secrets: []string{"querysecret", "abcdefghijklmnop", "sk-supersecret1234567890", "ghp_abcdefghijklmnopqrstuvwxyz0123456789",
				"github_pat_abcdefghijklmnopqrstuv", "AKIAABCDEFGHIJKLMNOP", "xoxb-1234567890-abcdefghij"},
		},
		{
			name:    "private_key_block",
			raw:     "before\n-----BEGIN PRIVATE KEY-----\nprivkeybody\n-----END PRIVATE KEY-----\nafter",
			secrets: []string{"privkeybody", "BEGIN PRIVATE KEY"},
		},
		{
			name: "terminal_sequences_and_unicode_controls",
			raw: "ESC \x1b[31mred\x1b[0m " +
				"OSC \x1b]0;title\x07 " +
				"C1 \u009b32mgreen " +
				"OSC52 \x1b]52;c;c2VjcmV0\x07 " +
				"DCS \x1bPqpayload\x1b\\ " +
				"BIDI \u202eoverride text",
			secrets: []string{"\x1b", "\x07", "\u009b", "\u202e", "]0;title", "]52;c;c2VjcmV0", "c2VjcmV0", "payload", "override"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text, redacted, _ := sanitizeText(tc.raw, 4096, true)
			if !redacted {
				t.Fatalf("redacted=false for %q -> %q", tc.raw, text)
			}
			for _, secret := range tc.secrets {
				if strings.Contains(text, secret) {
					t.Errorf("secret %q leaked in sanitized output: %q", secret, text)
				}
			}
			if strings.ContainsAny(text, "\x1b\x07\r") || strings.ContainsRune(text, '\u202e') || strings.ContainsRune(text, '\u009b') {
				t.Errorf("unsafe control survived: %q", text)
			}
			if strings.Contains(tc.raw, "PLAIN") {
				t.Fatal("test input misclassified")
			}
		})
	}
	// Plain text remains readable and is not falsely reported as redacted.
	clean, redacted, _ := sanitizeText("PLAIN_TEXT_OK\nordinary progress line", 4096, true)
	if redacted || !strings.Contains(clean, "PLAIN_TEXT_OK") || !strings.Contains(clean, "ordinary progress line") {
		t.Fatalf("plain text over-redacted: redacted=%v text=%q", redacted, clean)
	}
}

func TestSanitizeTextProtectsMetadataAndKeepsValidUTF8(t *testing.T) {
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
	if !strings.Contains(out, "é") || strings.ContainsRune(out, '\uFFFD') {
		t.Errorf("truncation broke UTF-8: %q", out)
	}

	subject, redacted, _ := sanitizeLine(`{"password":"subjsecret","token":"subjtoken"}`, 160)
	if !redacted || strings.Contains(subject, "subjsecret") || strings.Contains(subject, "subjtoken") {
		t.Fatalf("metadata subject leaked: redacted=%v %q", redacted, subject)
	}
	ref, redacted, _ := sanitizeLine(`{"api_key":"refsecret"}`, 256)
	if !redacted || strings.Contains(ref, "refsecret") {
		t.Fatalf("metadata reference leaked: redacted=%v %q", redacted, ref)
	}
}

func TestSanitizeLineCollapsesAndRedacts(t *testing.T) {
	out, redacted, _ := sanitizeLine("line one\n\tpassword=supersecret line two", 120)
	if !redacted || strings.Contains(out, "supersecret") || strings.ContainsAny(out, "\n\t") {
		t.Fatalf("sanitizeLine = %q redacted=%v", out, redacted)
	}
}
