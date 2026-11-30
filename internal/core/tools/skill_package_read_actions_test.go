// skill_package_read_actions_test.go — Stage P8: the read-only package
// surface on `mpm_skills`.
//
// Design of record: PR #222 §8.3 (the read-only agent-facing surface), §8.5
// (the wire shapes), §8.6 (bounded reads) and §13 T39.
//
// The contract pinned here:
//
//   - `files` returns METADATA ONLY — its response carries no package byte;
//   - `read_file` returns ONE file, with the encoding named and the
//     provenance the reader recorded, and a bounded read advances a LINE
//     index;
//   - `verify` reports damage as a result, not as an error;
//   - a name alone does not identify a package (the reader never picks a
//     version silently);
//   - `path` is a PACKAGE-RELATIVE name: a host filesystem path is refused,
//     and no action accepts one (R4 / T39).

package tools

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	mpminternal "github.com/flowbyte-com/mpm-core"
)

func p8SkillFilesResponse(t *testing.T, dm *mpminternal.DatabaseManager, params map[string]interface{}) map[string]interface{} {
	t.Helper()
	raw, err := handleMpmSkills(dm, mpminternal.ActiveContext{}, map[string]interface{}{
		"action": "files",
		"params": params,
	})
	if err != nil {
		t.Fatalf("mpm_skills files: %v", err)
	}
	response, ok := raw.(map[string]interface{})
	if !ok {
		t.Fatalf("files returned %T, want a map", raw)
	}
	return response
}

// TestP8MCPFilesReturnsMetadataOnly pins the listing's shape and the fact
// that it carries no content.
func TestP8MCPFilesReturnsMetadataOnly(t *testing.T) {
	dm := p3ToolsDM(t)
	reference := "THE REFERENCE BODY — must never appear in a listing\n"
	imported := p6ToolsImportPackage(t, dm, "p8-files", "1.0.0", map[string][]byte{
		"references/templates.md": []byte(reference),
	})

	response := p8SkillFilesResponse(t, dm, map[string]interface{}{
		"skill_id": imported.SkillID,
	})

	if response["success"] != true {
		t.Fatalf("success = %v, want true: %v", response["success"], response)
	}
	if response["package_hash"] != imported.PackageHash {
		t.Errorf("package_hash = %v, want %s", response["package_hash"], imported.PackageHash)
	}
	if response["count"] != 2 {
		t.Errorf("count = %v, want 2", response["count"])
	}
	files, ok := response["files"].([]mpminternal.PackageManifestFile)
	if !ok {
		t.Fatalf("files = %T, want []PackageManifestFile", response["files"])
	}
	if len(files) != 2 {
		t.Fatalf("files carries %d entries, want 2", len(files))
	}
	// Deterministic canonical-path order.
	if files[0].Path != "SKILL.md" || files[1].Path != "references/templates.md" {
		t.Errorf("file order = %q, %q", files[0].Path, files[1].Path)
	}
	for _, file := range files {
		if file.Scanned.Secret != true {
			t.Errorf("%s: the secret scanner did not run", file.Path)
		}
	}

	// The listing carries no content. A structural check and a byte check,
	// because the reference body is the thing a listing must never inline.
	if _, present := response["content"]; present {
		t.Error("the listing carries a `content` field")
	}
	encoded, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("marshal the listing: %v", err)
	}
	if strings.Contains(string(encoded), strings.TrimSpace(reference)) {
		t.Error("the listing inlined a file's content")
	}
}

// TestP8MCPReadFileReturnsBytesAndProvenance pins one file read.
func TestP8MCPReadFileReturnsBytesAndProvenance(t *testing.T) {
	dm := p3ToolsDM(t)
	reference := "the reference body\n"
	imported := p6ToolsImportPackage(t, dm, "p8-read", "1.0.0", map[string][]byte{
		"references/templates.md": []byte(reference),
	})

	raw, err := handleMpmSkills(dm, mpminternal.ActiveContext{}, map[string]interface{}{
		"action": "read_file",
		"params": map[string]interface{}{
			"skill_id": imported.SkillID,
			"path":     "references/templates.md",
		},
	})
	if err != nil {
		t.Fatalf("mpm_skills read_file: %v", err)
	}
	response := raw.(map[string]interface{})

	if response["success"] != true {
		t.Fatalf("success = %v, want true: %v", response["success"], response)
	}
	if response["path"] != "references/templates.md" {
		t.Errorf("path = %v", response["path"])
	}
	if response["content"] != reference {
		t.Errorf("content = %q, want %q", response["content"], reference)
	}
	if response["encoding"] != "utf-8" {
		t.Errorf("encoding = %v, want utf-8", response["encoding"])
	}
	if response["source"] != mpminternal.PackageReadSourceSkillPackage {
		t.Errorf("source = %v, want %s", response["source"], mpminternal.PackageReadSourceSkillPackage)
	}
	if response["truncated"] != false {
		t.Errorf("truncated = %v, want false", response["truncated"])
	}
	if response["next_offset"] != nil {
		t.Errorf("next_offset = %v, want nil (null)", response["next_offset"])
	}
	scanned, ok := response["scanned"].(mpminternal.PackageScanStatus)
	if !ok || !scanned.Secret || !scanned.Poison {
		t.Errorf("scanned = %#v, want both scanners to have run", response["scanned"])
	}

	// The returned hash is the stored file's, and the entrypoint's original
	// bytes are available by their canonical path.
	if response["sha256"] == "" {
		t.Error("the response carries no sha256")
	}
	raw, err = handleMpmSkills(dm, mpminternal.ActiveContext{}, map[string]interface{}{
		"action": "read_file",
		"params": map[string]interface{}{
			"skill_id": imported.SkillID,
			"path":     "SKILL.md",
		},
	})
	if err != nil {
		t.Fatalf("mpm_skills read_file SKILL.md: %v", err)
	}
	entry := raw.(map[string]interface{})
	if entry["sha256"] != imported.EntrypointSHA256 {
		t.Errorf("the entrypoint read's sha256 is %v, want the ORIGINAL entrypoint's %s",
			entry["sha256"], imported.EntrypointSHA256)
	}
}

// TestP8MCPReadFileIsBoundedAndAdvancesALineIndex pins §8.6 through the
// action: the offset is a LINE index, a truncated response carries the next
// one, and resuming returns the following line.
func TestP8MCPReadFileIsBoundedAndAdvancesALineIndex(t *testing.T) {
	dm := p3ToolsDM(t)
	imported := p6ToolsImportPackage(t, dm, "p8-bounded", "1.0.0", nil)

	read := func(params map[string]interface{}) map[string]interface{} {
		t.Helper()
		base := map[string]interface{}{
			"skill_id": imported.SkillID,
			"path":     "SKILL.md",
		}
		for k, v := range params {
			base[k] = v
		}
		raw, err := handleMpmSkills(dm, mpminternal.ActiveContext{}, map[string]interface{}{
			"action": "read_file",
			"params": base,
		})
		if err != nil {
			t.Fatalf("mpm_skills read_file: %v", err)
		}
		return raw.(map[string]interface{})
	}

	first := read(map[string]interface{}{"limit": 1})
	if first["truncated"] != true {
		t.Fatalf("truncated = %v, want true", first["truncated"])
	}
	next, ok := first["next_offset"].(int)
	if !ok {
		t.Fatalf("next_offset = %T (%v), want an int", first["next_offset"], first["next_offset"])
	}
	if next <= 0 {
		t.Fatalf("next_offset = %d, want a positive line index", next)
	}

	second := read(map[string]interface{}{"limit": 1, "offset": next})
	secondNext, _ := second["next_offset"].(int)
	if secondNext <= next {
		t.Errorf("resuming at %d did not advance (next_offset=%d), which breaks the progress guarantee",
			next, secondNext)
	}
	if second["content"] == first["content"] {
		t.Errorf("resuming returned the same line: %q", second["content"])
	}
}

// TestP8MCPReadFileNamesTheEncodingForRawBytes pins the binary contract: a
// binary asset is refused as text, and `raw` carries the exact bytes as
// base64 under the encoding the response names.
func TestP8MCPReadFileNamesTheEncodingForRawBytes(t *testing.T) {
	dm := p3ToolsDM(t)
	binary := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0xff, 0x00}
	tree := map[string][]byte{
		"SKILL.md":        []byte("---\nname: p8-binary\nversion: 1.0.0\ndescription: binary\nwhen_to_use: test\n---\nbody\n"),
		"assets/logo.png": binary,
	}
	imported, err := dm.ImportSkillPackageFromDir(mpminternal.PackageImportOptions{
		Path:        p6ToolsPackageTree(t, tree),
		AllowBinary: true,
	})
	if err != nil {
		t.Fatalf("import the binary package: %v", err)
	}

	call := func(raw bool) map[string]interface{} {
		t.Helper()
		params := map[string]interface{}{
			"skill_id": imported.SkillID,
			"path":     "assets/logo.png",
		}
		if raw {
			params["raw"] = true
		}
		out, err := handleMpmSkills(dm, mpminternal.ActiveContext{}, map[string]interface{}{
			"action": "read_file",
			"params": params,
		})
		if err != nil {
			t.Fatalf("mpm_skills read_file: %v", err)
		}
		return out.(map[string]interface{})
	}

	// Without raw, a binary asset is refused; binary bytes must never be
	// passed through a text field by accident.
	refused := call(false)
	if refused["success"] != false {
		t.Fatalf("a binary read without raw succeeded: %v", refused)
	}
	if refused["reason"] != string(mpminternal.PackageReadReasonBinaryRequiresRaw) {
		t.Errorf("reason = %v, want %s", refused["reason"], mpminternal.PackageReadReasonBinaryRequiresRaw)
	}

	// With raw, the exact bytes are carried, and the encoding is named.
	got := call(true)
	if got["success"] != true {
		t.Fatalf("the raw read failed: %v", got)
	}
	if got["encoding"] != mpminternal.PackageReadEncodingBase64 {
		t.Errorf("encoding = %v, want %s", got["encoding"], mpminternal.PackageReadEncodingBase64)
	}
	encoded, ok := got["content"].(string)
	if !ok {
		t.Fatalf("content = %T, want a base64 string", got["content"])
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("the content is not base64: %v", err)
	}
	if string(decoded) != string(binary) {
		t.Errorf("the raw bytes differ: got %x, want %x", decoded, binary)
	}
}

// TestP8MCPVerifyReportsAnIntactPackage pins the integrity report.
func TestP8MCPVerifyReportsAnIntactPackage(t *testing.T) {
	dm := p3ToolsDM(t)
	// The name deliberately avoids "-v": skill names containing it are
	// rejected because they collide with the id format's "-v<version>"
	// separator (internal/core/skill.go).
	imported := p6ToolsImportPackage(t, dm, "p8-check", "1.0.0", nil)

	raw, err := handleMpmSkills(dm, mpminternal.ActiveContext{}, map[string]interface{}{
		"action": "verify",
		"params": map[string]interface{}{"skill_id": imported.SkillID},
	})
	if err != nil {
		t.Fatalf("mpm_skills verify: %v", err)
	}
	response := raw.(map[string]interface{})
	if response["success"] != true {
		t.Fatalf("success = %v, want true: %v", response["success"], response)
	}
	if response["verified"] != true {
		t.Fatalf("an intact package did not verify: %v", response)
	}
	failures, ok := response["failures"].([]map[string]interface{})
	if !ok || len(failures) != 0 {
		t.Errorf("failures = %#v, want an empty array", response["failures"])
	}
	checks, ok := response["checks"].([]string)
	if !ok || len(checks) == 0 {
		t.Fatalf("checks = %#v, want the names of the checks that ran", response["checks"])
	}
	want := map[string]bool{
		mpminternal.PackageVerifyCheckManifestHash:     true,
		mpminternal.PackageVerifyCheckBlobHash:         true,
		mpminternal.PackageVerifyCheckEntrypoint:       true,
		mpminternal.PackageVerifyCheckProjection:       true,
		mpminternal.PackageVerifyCheckVersion:          true,
		mpminternal.PackageVerifyCheckFileMetadata:     true,
		mpminternal.PackageVerifyCheckManifestValid:    true,
		mpminternal.PackageVerifyCheckManifestIdentity: true,
	}
	for _, check := range checks {
		delete(want, check)
	}
	if len(want) != 0 {
		t.Errorf("the report did not name checks %v", want)
	}
}

// TestP8MCPPackageActionsRefuseAnAmbiguousName pins the selector rule: a
// name alone does not identify one package, and the reader never picks a
// version silently.
func TestP8MCPPackageActionsRefuseAnAmbiguousName(t *testing.T) {
	dm := p3ToolsDM(t)
	p6ToolsImportPackage(t, dm, "p8-byname", "1.0.0", nil)

	for _, action := range []string{"files", "verify", "read_file"} {
		params := map[string]interface{}{"name": "p8-byname"}
		if action == "read_file" {
			params["path"] = "SKILL.md"
		}
		raw, err := handleMpmSkills(dm, mpminternal.ActiveContext{}, map[string]interface{}{
			"action": action,
			"params": params,
		})
		if err != nil {
			t.Fatalf("%s: unexpected Go error: %v", action, err)
		}
		response := raw.(map[string]interface{})
		if response["success"] != false {
			t.Errorf("%s: a name without a version succeeded: %v", action, response)
		}
		if response["reason"] != string(mpminternal.PackageReadReasonSelectorInvalid) {
			t.Errorf("%s: reason = %v, want %s", action, response["reason"],
				mpminternal.PackageReadReasonSelectorInvalid)
		}
	}
}

// TestP8MCPPackagePathIsNeverAFilesystemPath pins R4 / T39: the read_file
// `path` is a canonical PACKAGE-RELATIVE name, and a host path is refused
// before any row is looked up.
func TestP8MCPPackagePathIsNeverAFilesystemPath(t *testing.T) {
	dm := p3ToolsDM(t)
	imported := p6ToolsImportPackage(t, dm, "p8-path", "1.0.0", nil)

	for _, path := range []string{"/etc/passwd", "../escape.md", "a/../../b.md", ""} {
		raw, err := handleMpmSkills(dm, mpminternal.ActiveContext{}, map[string]interface{}{
			"action": "read_file",
			"params": map[string]interface{}{
				"skill_id": imported.SkillID,
				"path":     path,
			},
		})
		if err != nil {
			t.Fatalf("read_file(%q): unexpected Go error: %v", path, err)
		}
		response := raw.(map[string]interface{})
		if response["success"] != false {
			t.Errorf("read_file(%q) succeeded: %v", path, response)
		}
		if response["reason"] != string(mpminternal.PackageReadReasonInvalidPath) {
			t.Errorf("read_file(%q): reason = %v, want %s", path, response["reason"],
				mpminternal.PackageReadReasonInvalidPath)
		}
	}
}

// TestP8MCPRegistryRegistersTheReadActions pins the registry surface: the
// three actions are in the enum, the params describe read_file's bounds,
// and the description names the package-relative path rule.
//
// This is the schema-guard pin P8's acceptance requires; T39 is the
// negative half, pinned by TestP8MCPPackageActionsAcceptNoFilesystemPath.
func TestP8MCPRegistryRegistersTheReadActions(t *testing.T) {
	var found *Tool
	for i := range Registry {
		if Registry[i].Name == "mpm_skills" {
			found = &Registry[i]
			break
		}
	}
	if found == nil {
		t.Fatal("mpm_skills not registered")
	}

	var schema map[string]interface{}
	if err := json.Unmarshal(found.Schema, &schema); err != nil {
		t.Fatalf("the schema is not valid JSON: %v", err)
	}
	actionField, ok := schema["properties"].(map[string]interface{})["action"].(map[string]interface{})
	if !ok {
		t.Fatal("mpm_skills schema has no action field")
	}
	enum, ok := actionField["enum"].([]interface{})
	if !ok {
		t.Fatal("mpm_skills action field has no enum")
	}
	for _, want := range []string{"files", "read_file", "verify"} {
		if !contains(enum, want) {
			t.Errorf("the action enum is missing %q", want)
		}
	}
	// Import and export are operator-only. An agent-facing action that
	// creates a package or writes to the filesystem is exactly what R4
	// forbids.
	for _, forbidden := range []string{"import", "export"} {
		if contains(enum, forbidden) {
			t.Errorf("the action enum carries the operator-only action %q", forbidden)
		}
	}
	if !strings.Contains(string(found.Schema), `"path"`) {
		t.Error("the schema does not declare read_file's path parameter")
	}
	// The description must make the two load-bearing facts discoverable:
	// the path is package-relative, and the surface is read-only.
	for _, want := range []string{"files", "read_file", "verify", "PACKAGE-RELATIVE", "read-only"} {
		if !strings.Contains(found.Description, want) {
			t.Errorf("the mpm_skills description must mention %q", want)
		}
	}
	if strings.Contains(found.Description, "import action") {
		t.Error("the description advertises an import action on the agent-facing surface")
	}
}

// TestP8MCPPackageActionsAcceptNoFilesystemPath pins the negative half of
// T39 at the SCHEMA level: no package read parameter is a host path. The
// only path-shaped parameter is read_file's `path`, and its description
// says package-relative.
func TestP8MCPPackageActionsAcceptNoFilesystemPath(t *testing.T) {
	var found *Tool
	for i := range Registry {
		if Registry[i].Name == "mpm_skills" {
			found = &Registry[i]
			break
		}
	}
	if found == nil {
		t.Fatal("mpm_skills not registered")
	}
	for _, forbidden := range []string{"filepath", "filesystem_path", "import_path", "output_path"} {
		if strings.Contains(string(found.Schema), `"`+forbidden+`"`) {
			t.Errorf("mpm_skills declares a filesystem-shaped parameter %q", forbidden)
		}
	}
}

// TestP8T32DiscoveryNeverCarriesPackageBytes pins design acceptance T32:
// even with 200 packaged skills, the agent-facing discovery surfaces
// (`mpm_skills list` and the wake context) carry NO package byte, and the
// wake catalogue stays bounded.
//
// The sentinel is deliberately distinctive and large: it lives only inside
// a stored package file, so its appearance anywhere in either response
// would mean the discovery surface had started inlining package content.
func TestP8T32DiscoveryNeverCarriesPackageBytes(t *testing.T) {
	dm := p3ToolsDM(t)
	sentinel := "T32-PACKAGE-BYTE-SENTINEL-4938201"
	block := strings.Repeat("Z", 2048)
	for i := 0; i < 200; i++ {
		name := fmt.Sprintf("t32-packaged-%03d", i)
		p6ToolsImportPackage(t, dm, name, "1.0.0", map[string][]byte{
			"references/big.md": []byte(sentinel + "\n" + block + "\n"),
		})
	}

	rawList, err := handleMpmSkills(dm, mpminternal.ActiveContext{}, map[string]interface{}{
		"action": "list",
		"params": map[string]interface{}{},
	})
	if err != nil {
		t.Fatalf("mpm_skills list: %v", err)
	}
	list := mustMarshalJSON(rawList)
	if strings.Contains(list, sentinel) || strings.Contains(list, block) {
		t.Fatal("the skill list carried package bytes (T32)")
	}
	if count, ok := rawList.(map[string]interface{})["count"].(int); !ok || count != 200 {
		t.Fatalf("list count = %v, want 200 packaged skills", rawList.(map[string]interface{})["count"])
	}

	rawWake, err := handleMpmContext(dm, mpminternal.ActiveContext{}, map[string]interface{}{
		"action": "read_wake_context",
		"params": map[string]interface{}{},
	})
	if err != nil {
		t.Fatalf("read_wake_context: %v", err)
	}
	wake := mustMarshalJSON(rawWake)
	if strings.Contains(wake, sentinel) || strings.Contains(wake, block) {
		t.Fatal("the wake context carried package bytes (T32)")
	}
	envelope, ok := rawWake.(map[string]interface{})
	if !ok {
		t.Fatalf("wake returned %T, want a map", rawWake)
	}
	if skills, ok := envelope["available_skills"].([]mpminternal.SkillSummary); ok && len(skills) > 20 {
		t.Fatalf("available_skills has %d entries, want the 20-entry cap (T32)", len(skills))
	}
}

// TestP8MCPIntegrityRefusalCarriesTheReasonCode pins the P8 mapping of an
// integrity failure onto the read-only MCP surface: a corrupted stored blob
// is refused with the reader's stable reason code and NO content, and
// `verify` reports the failed check as a result rather than an error.
func TestP8MCPIntegrityRefusalCarriesTheReasonCode(t *testing.T) {
	dm := p3ToolsDM(t)
	reference := "the original reference bytes\n"
	imported := p6ToolsImportPackage(t, dm, "p8-integrity", "1.0.0", map[string][]byte{
		"references/templates.md": []byte(reference),
	})
	sum := sha256.Sum256([]byte(reference))
	blobSHA := hex.EncodeToString(sum[:])
	if _, err := dm.SQLDB().Exec(
		`UPDATE skill_package_blobs SET content = ? WHERE sha256 = ?`,
		[]byte("the tampered bytes\n"), blobSHA); err != nil {
		t.Fatalf("mutate the blob: %v", err)
	}

	rawRead, err := handleMpmSkills(dm, mpminternal.ActiveContext{}, map[string]interface{}{
		"action": "read_file",
		"params": map[string]interface{}{
			"skill_id": imported.SkillID,
			"path":     "references/templates.md",
		},
	})
	if err != nil {
		t.Fatalf("mpm_skills read_file on a corrupted blob: %v", err)
	}
	read, ok := rawRead.(map[string]interface{})
	if !ok {
		t.Fatalf("read_file returned %T, want a map", rawRead)
	}
	if read["success"] != false || read["reason"] != "content_hash_mismatch" {
		t.Fatalf("the corrupted read is %#v, want success:false/content_hash_mismatch", read)
	}
	if _, carried := read["content"]; carried {
		t.Fatal("the corrupted read returned content")
	}

	rawVerify, err := handleMpmSkills(dm, mpminternal.ActiveContext{}, map[string]interface{}{
		"action": "verify",
		"params": map[string]interface{}{"skill_id": imported.SkillID},
	})
	if err != nil {
		t.Fatalf("mpm_skills verify on a corrupted blob: %v", err)
	}
	verify, ok := rawVerify.(map[string]interface{})
	if !ok {
		t.Fatalf("verify returned %T, want a map", rawVerify)
	}
	if verify["verified"] != false {
		t.Fatalf("a corrupted package verified: %#v", verify)
	}
	failures, ok := verify["failures"].([]map[string]interface{})
	if !ok {
		t.Fatalf("failures = %T, want a list of maps", verify["failures"])
	}
	found := false
	for _, failure := range failures {
		if failure["check"] == "blob_content_hash" {
			found = true
		}
	}
	if !found {
		t.Fatalf("the verify report does not name blob_content_hash: %#v", failures)
	}
}

// TestP8MCPReadFileTerminalLineTooLargeIsPinned pins the one bounded-read
// result a caller MUST NOT resume: the reader's terminal
// `line_too_large` outcome reaches the MCP surface marked terminal, with
// its reason code, a next_offset that cannot advance, and no content.
func TestP8MCPReadFileTerminalLineTooLargeIsPinned(t *testing.T) {
	dm := p3ToolsDM(t)
	long := strings.Repeat("x", 4096)
	imported := p6ToolsImportPackage(t, dm, "p8-terminal", "1.0.0", map[string][]byte{
		"references/long.md": []byte(long + "\nshort\n"),
	})

	raw, err := handleMpmSkills(dm, mpminternal.ActiveContext{}, map[string]interface{}{
		"action": "read_file",
		"params": map[string]interface{}{
			"skill_id":  imported.SkillID,
			"path":      "references/long.md",
			"max_bytes": 64,
		},
	})
	if err != nil {
		t.Fatalf("mpm_skills read_file: %v", err)
	}
	read, ok := raw.(map[string]interface{})
	if !ok {
		t.Fatalf("read_file returned %T, want a map", raw)
	}
	if read["terminal"] != true || read["reason"] != "line_too_large" {
		t.Fatalf("the terminal response is %#v, want terminal/line_too_large", read)
	}
	if read["truncated"] != true {
		t.Fatalf("truncated = %v, want true", read["truncated"])
	}
	if read["content"] != "" {
		t.Fatalf("the terminal response carried content: %v", read["content"])
	}
	if read["next_offset"] != read["offset"] {
		t.Fatalf("next_offset = %v, offset = %v; resuming must not advance",
			read["next_offset"], read["offset"])
	}
}
