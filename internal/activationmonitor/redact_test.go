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

func TestSanitizeTextCoversRestoredCredentialForms(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		secrets []string
		keeps   []string
	}{
		{
			name: "url_query_key_sig_signature",
			raw: strings.Join([]string{
				"URLKEY https://e.test/x?key=querykeysecret&ok=1",
				"URLSIG https://e.test/x?sig=sigsecret123456&ok=1",
				"URLSIGNATURE https://e.test/x?signature=signaturesecret123456&ok=1",
				"URLAMZ https://s3.example/x?X-Amz-Signature=amzsigsecret123456&X-Amz-Credential=amzcredsecret",
				"URLGOOG https://storage.example/x?X-Goog-Signature=googsigsecret123456",
			}, "\n"),
			secrets: []string{
				"querykeysecret", "sigsecret123456", "signaturesecret123456",
				"amzsigsecret123456", "amzcredsecret", "googsigsecret123456",
			},
			keeps: []string{"URLKEY", "&ok=1", "URLAMZ", "X-Amz-Signature=[REDACTED]", "X-Amz-Credential=[REDACTED]"},
		},
		{
			name: "keyed_assignments_and_json",
			raw: strings.Join([]string{
				"SIGNING_KEY=signingkeysecret",
				"ENCRYPTION_KEY=encryptionkeysecret",
				"KEY=plainkeysecret",
				"SIG=sigvarbsecret",
				"SIGNATURE=signaturevarsecret",
				`JSONKEY {"signing_key":"jsonsigningkeysecret"}`,
				`JSONSIG {"signature":"jsonsignaturesecret"}`,
				"CONCAT SIGNINGKEY=concatsecret1 ENCRYPTIONKEY=concatsecret2 APIKEY=concatsecret3",
				"camel signingKey=camelsecret1 encryptionKey=camelsecret2",
			}, "\n"),
			secrets: []string{
				"signingkeysecret", "encryptionkeysecret", "plainkeysecret",
				"sigvarbsecret", "signaturevarsecret", "jsonsigningkeysecret",
				"jsonsignaturesecret", "concatsecret1", "concatsecret2",
				"concatsecret3", "camelsecret1", "camelsecret2",
			},
			keeps: []string{"SIGNING_KEY=[REDACTED]", "JSONKEY", `"signing_key":"[REDACTED]"`},
		},
		{
			name:    "cli_flags",
			raw:     `FLAG --api-key cliflagsecret --format json` + "\n" + `FLAG2 --signing-key "spaced flag secret" --verbose` + "\n" + `FLAG3 --signature=sigflagsecret`,
			secrets: []string{"cliflagsecret", "spaced flag secret", "sigflagsecret"},
			keeps:   []string{"--format json", "--verbose", "FLAG3 --signature=[REDACTED]"},
		},
		{
			name:    "url_userinfo",
			raw:     `USERINFO https://user:userinfopass@example.test/path?ok=1` + "\n" + `DB postgres://admin:dbpasssecret@db.internal/app`,
			secrets: []string{"userinfopass", "dbpasssecret", "user:"},
			keeps:   []string{"https://[REDACTED]@example.test/path?ok=1", "postgres://[REDACTED]@db.internal/app"},
		},
		{
			name:    "google_api_key",
			raw:     `GOOGLE AIzaSyA1234567890abcdefghijklmnopqrstuv`,
			secrets: []string{"AIzaSyA1234567890abcdefghijklmnopqrstuv"},
			keeps:   []string{"GOOGLE "},
		},
		{
			name: "yaml_block_scalar",
			raw: strings.Join([]string{
				"password: |",
				"  blockyamlsecret",
				"  secondblockline",
				"next: visible",
				"signing_key: >-",
				"  foldedsecret",
				"visible: yes",
			}, "\n"),
			secrets: []string{"blockyamlsecret", "secondblockline", "foldedsecret"},
			keeps:   []string{"next: visible", "visible: yes", "[REDACTED]"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, redacted, _ := sanitizeText(tc.raw, 8192, false)
			if !redacted {
				t.Fatalf("redacted=false for %q -> %q", tc.raw, out)
			}
			for _, secret := range tc.secrets {
				if strings.Contains(out, secret) {
					t.Errorf("secret %q leaked: %q", secret, out)
				}
			}
			for _, keep := range tc.keeps {
				if !strings.Contains(out, keep) {
					t.Errorf("ordinary/context text %q was unexpectedly removed:\n%s", keep, out)
				}
			}
		})
	}
}

func TestSensitiveKeyIdentifierCoverageAndNegativeControls(t *testing.T) {
	for _, key := range []string{
		"key", "KEY", "sig", "SIG", "signature", "SIGNATURE",
		"signing_key", "SIGNING_KEY", "encryption_key", "ENCRYPTION_KEY",
		"SIGNINGKEY", "ENCRYPTIONKEY", "APIKEY", "apiKey", "signingKey",
		"encryptionKey", "X-Amz-Signature", "X-Amz-Credential",
		"X-Goog-Signature", "proxy-authorization", "SECRET_VALUE",
		"client_secret", "aws_secret_access_key", "sigv4", "keyId", "KEYID",
		"somekey", "my_key", "keysomething", "signatureId", "sigValue", "mysecretkeyvalue",
	} {
		if !sensitiveKey(key) {
			t.Errorf("sensitiveKey(%q) = false, want true", key)
		}
	}
	for _, key := range []string{
		"monkey", "hockey", "turkey", "keyboard", "keyword", "author",
		"design", "assign", "signal", "status", "model", "variant",
		"session", "notification", "reference", "tokenizer", "normal",
		"signing", "",
	} {
		if sensitiveKey(key) {
			t.Errorf("sensitiveKey(%q) = true, want false (ordinary identifier)", key)
		}
	}
}

func TestSanitizeTextPreservesOrdinaryReadableOutput(t *testing.T) {
	raw := strings.Join([]string{
		"PLAIN_TEXT_OK",
		"ordinary progress line with details and punctuation.",
		`{"status":"ok","message":"deployment completed","model":"provider/model","variant":"max"}`,
		`https://example.test/search?q=hello&page=2`,
		`https://example.test/path@notuserinfo`,
		`--verbose --format json`,
		`monkey=banana keyboard = mechanical`,
		`author: charlie design: review signal: green`,
		`signature review looks good`,
	}, "\n")
	out, redacted, truncated := sanitizeText(raw, 8192, false)
	if redacted || truncated {
		t.Fatalf("ordinary readable output was redacted/truncated: redacted=%v truncated=%v out=%q", redacted, truncated, out)
	}
	if out != strings.TrimSpace(raw) {
		t.Fatalf("ordinary readable output changed:\n got: %q\nwant: %q", out, strings.TrimSpace(raw))
	}
}

func TestSanitizeLineCoversRestoredFormsInMetadata(t *testing.T) {
	subject, redacted, _ := sanitizeLine(
		`status {"signing_key":"metajsonsecret"} ?key=metaquerykeysecret&sig=metasigsecret&ok=1`,
		4096,
	)
	if !redacted {
		t.Fatal("metadata subject not marked redacted")
	}
	for _, secret := range []string{"metajsonsecret", "metaquerykeysecret", "metasigsecret"} {
		if strings.Contains(subject, secret) {
			t.Errorf("metadata subject leaked %q: %q", secret, subject)
		}
	}
	if !strings.Contains(subject, "status ") || !strings.Contains(subject, "&ok=1") {
		t.Errorf("metadata subject lost ordinary context: %q", subject)
	}

	ref, redacted, _ := sanitizeLine(
		`https://e.test/x?signature=metasignaturesecret&X-Amz-Signature=metaamzsecret&key=metakeysecret&page=2`,
		4096,
	)
	if !redacted {
		t.Fatal("metadata reference not marked redacted")
	}
	for _, secret := range []string{"metasignaturesecret", "metaamzsecret", "metakeysecret"} {
		if strings.Contains(ref, secret) {
			t.Errorf("metadata reference leaked %q: %q", secret, ref)
		}
	}
	if !strings.Contains(ref, "page=2") {
		t.Errorf("metadata reference lost benign query parameter: %q", ref)
	}

	plain, redacted, _ := sanitizeLine("completion report for issue 323", 160)
	if redacted || plain != "completion report for issue 323" {
		t.Fatalf("ordinary metadata was redacted: redacted=%v %q", redacted, plain)
	}
}
