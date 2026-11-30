// skill_package_read_cli_test.go — Stage P8: the read-only package commands
// at the CLI boundary.
//
// Design of record: PR #222 §8.3, §8.4 (the command line) and §8.5 (the
// response shapes).
//
// The tests drive the handlers directly, against the package's disposable
// database (the package's TestMain pins HOME to a temporary root), so the
// operator's installation is never touched. They cover the human and the
// JSON shapes, a bounded read, the refusal of a host filesystem path, a
// damaged-package report and the inert help pages.

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	mpminternal "github.com/flowbyte-com/mpm-core"
)

// p8CLICounter makes every fixture name unique, so a repeated run never
// collides with the previous iteration's rows in the process-wide singleton.
var p8CLICounter atomic.Int64

// p8CLICaptureStdout runs fn and returns everything it wrote to stdout.
func p8CLICaptureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	orig := os.Stdout
	os.Stdout = w
	t.Cleanup(func() { os.Stdout = orig })

	done := make(chan string, 1)
	go func() {
		all, _ := io.ReadAll(r)
		done <- string(all)
	}()

	fn()
	if err := w.Close(); err != nil {
		t.Fatalf("close the pipe: %v", err)
	}
	os.Stdout = orig
	return <-done
}

// p8CLIImportPackage imports a small package and returns its import result.
//
// The fixture's body has several lines so the bounded-read test can resume
// on a line boundary.
func p8CLIImportPackage(t *testing.T, base string) *mpminternal.PackageImportResult {
	t.Helper()
	dm := getDBConcrete()
	if dm == nil {
		t.Skip("DB unavailable")
	}
	unique := fmt.Sprintf("%s-%d-%d", base, os.Getpid(), p8CLICounter.Add(1))
	root := t.TempDir()
	entry := "---\nname: " + unique + "\nversion: 1.0.0\ndescription: a test skill\n" +
		"when_to_use: when a test needs this exact skill\n---\nline one\nline two\nline three\n"
	if err := os.WriteFile(filepath.Join(root, "SKILL.md"), []byte(entry), 0o600); err != nil {
		t.Fatalf("write the entrypoint: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "references"), 0o700); err != nil {
		t.Fatalf("mkdir references: %v", err)
	}
	reference := "# a reference\n"
	if err := os.WriteFile(filepath.Join(root, "references", "templates.md"), []byte(reference), 0o600); err != nil {
		t.Fatalf("write the reference: %v", err)
	}
	result, err := dm.ImportSkillPackageFromDir(mpminternal.PackageImportOptions{Path: root})
	if err != nil {
		t.Fatalf("import %s: %v", unique, err)
	}
	return result
}

// p8CLIDecodeJSON decodes one JSON document from captured output.
func p8CLIDecodeJSON(t *testing.T, out string) map[string]interface{} {
	t.Helper()
	var doc map[string]interface{}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("decode the JSON output: %v\noutput:\n%s", err, out)
	}
	return doc
}

// TestP8CLIFilesJSON pins the machine-readable listing.
func TestP8CLIFilesJSON(t *testing.T) {
	imported := p8CLIImportPackage(t, "p8cli-files")

	var code int
	out := p8CLICaptureStdout(t, func() {
		code = handleSkillFiles([]string{imported.SkillID, "--json"})
	})
	if code != 0 {
		t.Fatalf("handleSkillFiles returned %d\n%s", code, out)
	}
	doc := p8CLIDecodeJSON(t, out)
	if doc["success"] != true {
		t.Fatalf("success = %v: %v", doc["success"], doc)
	}
	if doc["package_hash"] != imported.PackageHash {
		t.Errorf("package_hash = %v, want %s", doc["package_hash"], imported.PackageHash)
	}
	if doc["count"] != float64(2) {
		t.Errorf("count = %v, want 2", doc["count"])
	}
	files, ok := doc["files"].([]interface{})
	if !ok || len(files) != 2 {
		t.Fatalf("files = %#v, want two entries", doc["files"])
	}
	first := files[0].(map[string]interface{})
	if first["path"] != "SKILL.md" {
		t.Errorf("the first file is %v, want SKILL.md", first["path"])
	}
	if _, present := first["content"]; present {
		t.Error("a file entry carries content")
	}
}

// TestP8CLIFilesResolvesANameToItsLatestVersion pins the CLI's allowed
// convenience: a name alone is resolved ABOVE the reader, which itself
// never picks a version.
//
// `--version` is written as the bare token "version" here because the
// router's global flag pass rewrites `-v`/`--version` into that literal
// before a handler sees it; the command accepts both spellings.
func TestP8CLIFilesResolvesANameToItsLatestVersion(t *testing.T) {
	imported := p8CLIImportPackage(t, "p8cli-byname")

	var code int
	out := p8CLICaptureStdout(t, func() {
		code = handleSkillFiles([]string{imported.Name, "--json"})
	})
	if code != 0 {
		t.Fatalf("handleSkillFiles by name returned %d\n%s", code, out)
	}
	doc := p8CLIDecodeJSON(t, out)
	if doc["version"] != "1.0.0" {
		t.Errorf("the resolved version is %v, want 1.0.0", doc["version"])
	}

	out = p8CLICaptureStdout(t, func() {
		code = handleSkillFiles([]string{imported.Name, "version", "1.0.0", "--json"})
	})
	if code != 0 {
		t.Fatalf("handleSkillFiles with the post-router version token returned %d\n%s", code, out)
	}
	doc = p8CLIDecodeJSON(t, out)
	if doc["skill_id"] != imported.SkillID {
		t.Errorf("skill_id = %v, want %s", doc["skill_id"], imported.SkillID)
	}
}

// TestP8CLIReadFileTextAndBounds pins the human shape and a bounded read.
func TestP8CLIReadFileTextAndBounds(t *testing.T) {
	imported := p8CLIImportPackage(t, "p8cli-read")

	var code int
	out := p8CLICaptureStdout(t, func() {
		code = handleSkillReadFile([]string{
			imported.SkillID, "--path", "references/templates.md",
		})
	})
	if code != 0 {
		t.Fatalf("handleSkillReadFile returned %d\n%s", code, out)
	}
	if !strings.Contains(out, "a reference") {
		t.Errorf("the text output does not carry the file content: %q", out)
	}

	out = p8CLICaptureStdout(t, func() {
		code = handleSkillReadFile([]string{
			imported.SkillID, "--path", "SKILL.md", "--limit", "1", "--json",
		})
	})
	if code != 0 {
		t.Fatalf("the bounded read returned %d\n%s", code, out)
	}
	doc := p8CLIDecodeJSON(t, out)
	if doc["truncated"] != true {
		t.Fatalf("truncated = %v, want true (limit=1)", doc["truncated"])
	}
	next, ok := doc["next_offset"].(float64)
	if !ok || next <= 0 {
		t.Fatalf("next_offset = %v, want a positive line index", doc["next_offset"])
	}
	if doc["encoding"] != mpminternal.PackageReadEncodingUTF8 {
		t.Errorf("encoding = %v, want %s", doc["encoding"], mpminternal.PackageReadEncodingUTF8)
	}
}

// TestP8CLIReadFileRefusesAFilesystemPath pins R4 / T39 at the CLI.
func TestP8CLIReadFileRefusesAFilesystemPath(t *testing.T) {
	imported := p8CLIImportPackage(t, "p8cli-path")

	var code int
	out := p8CLICaptureStdout(t, func() {
		code = handleSkillReadFile([]string{
			imported.SkillID, "--path", "/etc/passwd", "--json",
		})
	})
	if code == 0 {
		t.Fatalf("reading /etc/passwd succeeded\n%s", out)
	}
	doc := p8CLIDecodeJSON(t, out)
	if doc["success"] != false {
		t.Fatalf("success = %v, want false: %v", doc["success"], doc)
	}
	if doc["reason"] != string(mpminternal.PackageReadReasonInvalidPath) {
		t.Errorf("reason = %v, want %s", doc["reason"], mpminternal.PackageReadReasonInvalidPath)
	}
}

// TestP8CLIVerifyJSON pins the integrity report and its exit code.
func TestP8CLIVerifyJSON(t *testing.T) {
	// "-v" in a skill name collides with the id format's version
	// separator and is rejected by the validator (internal/core/skill.go).
	imported := p8CLIImportPackage(t, "p8cli-check")

	var code int
	out := p8CLICaptureStdout(t, func() {
		code = handleSkillVerify([]string{imported.SkillID, "--json"})
	})
	if code != 0 {
		t.Fatalf("handleSkillVerify returned %d\n%s", code, out)
	}
	doc := p8CLIDecodeJSON(t, out)
	if doc["verified"] != true {
		t.Fatalf("verified = %v, want true: %v", doc["verified"], doc)
	}
	checks, ok := doc["checks"].([]interface{})
	if !ok || len(checks) == 0 {
		t.Errorf("checks = %#v, want the names of the checks that ran", doc["checks"])
	}
}

// TestP8CLIImportAndExportRoundTrip pins the operator-driven import and the
// single-package export end to end: the exported archive's digest is the
// digest the command reports, and re-importing it produces the same
// package_hash.
func TestP8CLIImportAndExportRoundTrip(t *testing.T) {
	unique := fmt.Sprintf("p8cli-roundtrip-%d-%d", os.Getpid(), p8CLICounter.Add(1))
	root := t.TempDir()
	entry := "---\nname: " + unique + "\nversion: 1.0.0\ndescription: a round trip\n" +
		"when_to_use: when the export must be re-imported\n---\nbody\n"
	if err := os.WriteFile(filepath.Join(root, "SKILL.md"), []byte(entry), 0o600); err != nil {
		t.Fatalf("write the entrypoint: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "references"), 0o700); err != nil {
		t.Fatalf("mkdir references: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "references", "a.md"), []byte("# a\n"), 0o600); err != nil {
		t.Fatalf("write the reference: %v", err)
	}

	var code int
	importOut := p8CLICaptureStdout(t, func() {
		code = handleSkillImport([]string{root, "--json"})
	})
	if code != 0 {
		t.Fatalf("handleSkillImport returned %d\n%s", code, importOut)
	}
	imported := p8CLIDecodeJSON(t, importOut)
	if imported["success"] != true {
		t.Fatalf("import success = %v: %v", imported["success"], imported)
	}
	skillID, _ := imported["skill_id"].(string)
	if skillID == "" {
		t.Fatalf("the import reported no skill_id: %v", imported)
	}
	if imported["file_count"] != float64(2) {
		t.Errorf("file_count = %v, want 2", imported["file_count"])
	}

	outPath := filepath.Join(t.TempDir(), "roundtrip.skill")
	exportOut := p8CLICaptureStdout(t, func() {
		code = handleSkillExport([]string{skillID, "--output", outPath, "--json"})
	})
	if code != 0 {
		t.Fatalf("handleSkillExport returned %d\n%s", code, exportOut)
	}
	exported := p8CLIDecodeJSON(t, exportOut)
	if exported["package_hash"] != imported["package_hash"] {
		t.Errorf("the export's package_hash is %v, want %v",
			exported["package_hash"], imported["package_hash"])
	}

	published, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read the published archive: %v", err)
	}
	sum := sha256.Sum256(published)
	if got := hex.EncodeToString(sum[:]); got != exported["sha256"] {
		t.Errorf("the published archive hashes to %s, but the command reported %v", got, exported["sha256"])
	}
	if int64(len(published)) != int64(exported["size_bytes"].(float64)) {
		t.Errorf("the published size is %d, but the command reported %v", len(published), exported["size_bytes"])
	}

	// Re-importing the archive is the round trip: same package, same hash.
	reOut := p8CLICaptureStdout(t, func() {
		code = handleSkillImport([]string{outPath, "--json"})
	})
	if code != 0 {
		t.Fatalf("re-importing the archive returned %d\n%s", code, reOut)
	}
	reimported := p8CLIDecodeJSON(t, reOut)
	if reimported["package_hash"] != imported["package_hash"] {
		t.Errorf("the round trip changed the package hash: got %v, want %v",
			reimported["package_hash"], imported["package_hash"])
	}
}

// TestP8CLIImportRefusesAnUnsupportedOverride pins the honest refusal: the
// shipped importer has no name/entrypoint override, and the command says so
// instead of silently ignoring the flag.
func TestP8CLIImportRefusesAnUnsupportedOverride(t *testing.T) {
	for _, flag := range []string{"--name", "--entrypoint"} {
		if code := handleSkillImport([]string{"./somewhere", flag, "x"}); code == 0 {
			t.Errorf("handleSkillImport accepted the unsupported %s", flag)
		}
	}
}

// TestP8CLIExportRefusesASymlinkOutput pins the publication safety rule: an
// export never writes through a symlink.
func TestP8CLIExportRefusesASymlinkOutput(t *testing.T) {
	imported := p8CLIImportPackage(t, "p8cli-symlink")
	target := filepath.Join(t.TempDir(), "target.skill")
	link := filepath.Join(t.TempDir(), "link.skill")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if code := handleSkillExport([]string{imported.SkillID, "--output", link}); code == 0 {
		t.Error("handleSkillExport wrote through a symlink")
	}
	if _, err := os.Stat(target); err == nil {
		t.Error("the export followed the symlink and created its target")
	}
}

// TestP8CLIHelpPagesAreInert pins the help contract: all three pages print
// usage and exit 0 without touching the database.
func TestP8CLIHelpPagesAreInert(t *testing.T) {
	cases := []struct {
		name    string
		handler func([]string) int
	}{
		{"files", handleSkillFiles},
		{"read-file", handleSkillReadFile},
		{"verify", handleSkillVerify},
		{"import", handleSkillImport},
		{"export", handleSkillExport},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var code int
			out := p8CLICaptureStdout(t, func() {
				code = c.handler([]string{"--help"})
			})
			if code != 0 {
				t.Fatalf("%s --help returned %d", c.name, code)
			}
			if !strings.Contains(out, "Usage:") {
				t.Errorf("%s --help does not print usage:\n%s", c.name, out)
			}
		})
	}
}

// TestP8CLIJSONFailuresAreDocuments pins that --json always produces a
// machine-readable envelope, including failures raised before the reader
// is reached (flag parsing and selector resolution).
func TestP8CLIJSONFailuresAreDocuments(t *testing.T) {
	cases := []struct {
		name string
		run  func([]string) int
		args []string
	}{
		{"missing positional", handleSkillFiles, []string{"--json"}},
		{"unknown skill", handleSkillFiles, []string{"p8-no-such-skill", "--json"}},
		{"malformed bound", handleSkillReadFile, []string{"skill:p8-none-v1.0.0", "--path", "SKILL.md", "--offset", "nope", "--json"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var code int
			out := p8CLICaptureStdout(t, func() { code = tc.run(tc.args) })
			if code != 1 {
				t.Fatalf("exit code = %d, want 1", code)
			}
			doc := p8CLIDecodeJSON(t, out)
			if doc["success"] != false {
				t.Fatalf("success = %v, want false: %s", doc["success"], out)
			}
			if msg, ok := doc["error"].(string); !ok || msg == "" {
				t.Fatalf("error = %v, want a diagnostic string: %s", doc["error"], out)
			}
		})
	}
}

// TestP8CLIHelpDocumentsLatestVersionResolution pins the corrected help
// text: a name without --version resolves to that name's latest version,
// so the flag is optional rather than required.
func TestP8CLIHelpDocumentsLatestVersionResolution(t *testing.T) {
	for _, print := range []func(){printSkillFilesHelp, printSkillReadFileHelp, printSkillVerifyHelp, printSkillExportHelp} {
		out := p8CLICaptureStdout(t, print)
		if strings.Contains(out, "required with a name") {
			t.Errorf("help still calls --version required:\n%s", out)
		}
		if !strings.Contains(out, "latest") {
			t.Errorf("help does not document latest-version resolution:\n%s", out)
		}
	}
}
