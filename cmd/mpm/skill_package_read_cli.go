// skill_package_read_cli.go — the CLI side of Stage P8's read-only package
// surface.
//
// Design of record: PR #222 (docs/dev/skill-package-format-design-2026-11-04.md)
// §8.3 (the read-only agent-facing surface), §8.4 (the command line) and
// §8.5 (the response shapes).
//
// WHAT THIS FILE IS
// -----------------
// Three read-only operator commands over an already-imported package:
//
//	mpm skill files     <name|id> [--version V] [--json]
//	mpm skill read-file <name|id> --path P [--offset N] [--limit N]
//	                             [--max-bytes N] [--raw] [--json]
//	mpm skill verify    <name|id> [--version V] [--json]
//
// They are the CLI mirror of the `mpm_skills` actions `files`, `read_file`
// and `verify`, and they present the shapes §8.5 pins.
//
// WHAT THIS FILE IS NOT
// ---------------------
// Nothing here imports, exports, writes or repairs a package. `--path` names
// a canonical PACKAGE-RELATIVE path, never a host filesystem path, and the
// reader validates it before any row is looked up. Import and export remain
// operator features of their own; they are not part of this read surface.
//
// The underlying reader takes a name AND a version, and never picks a
// version silently. The CLI may resolve a name alone to that name's latest
// version, because the operator is the one asking; it does so ABOVE the
// reader, through the ordinary skill lookup, and the reader still receives
// one unambiguous package.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	mpminternal "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/usererror"
)

// packageCLISelectorFlags is the selector state the read commands and the
// export command share.
type packageCLISelectorFlags struct {
	// Positional is the <name|id> argument.
	Positional string

	// Version is --version's value, when supplied.
	Version string

	// JSON requests the machine-readable response shape.
	JSON bool
}

// handleSkillFiles is `mpm skill files <name|id> [--version V] [--json]`.
func handleSkillFiles(args []string) int {
	for _, a := range args {
		if a == "-h" || a == "--help" || a == "help" {
			printSkillFilesHelp()
			return 0
		}
	}

	flags, err := parsePackageCLISelector(args)
	if err != nil {
		return cliPackageReadFailure(err, packageCLIJSONRequested(args))
	}

	dm := getDB()
	if dm == nil {
		return 1
	}
	selector, err := resolvePackageCLISelector(dm, flags)
	if err != nil {
		return cliPackageReadFailure(err, flags.JSON)
	}

	listing, err := dm.PackageFiles(context.Background(), selector)
	if err != nil {
		return cliPackageReadFailure(err, flags.JSON)
	}

	if flags.JSON {
		return printPackageJSON(packageFilesResponse(listing))
	}

	fmt.Printf("Package %s v%s — %d file(s)\n", listing.Name, listing.Version, listing.FileCount)
	fmt.Printf("package_hash: %s\n", listing.PackageHash)
	for _, f := range listing.Files {
		fmt.Printf("  %-40s %8d  %-10s secret=%t poison=%t\n",
			f.Path, f.SizeBytes, string(f.Role), f.Scanned.Secret, f.Scanned.Poison)
	}
	return 0
}

// handleSkillReadFile is `mpm skill read-file <name|id> --path P ...`.
//
// Without --json the file's content is written to standard output exactly
// as the reader returned it. With --raw that is the file's bytes (so it is
// safe for a binary asset); without --raw it is the text rendering. A
// truncated read reports how to resume on standard error, and a terminal
// `line_too_large` response says that resuming cannot help.
func handleSkillReadFile(args []string) int {
	for _, a := range args {
		if a == "-h" || a == "--help" || a == "help" {
			printSkillReadFileHelp()
			return 0
		}
	}

	selectorFlags, path, bounds, err := parsePackageCLIReadFile(args)
	if err != nil {
		return cliPackageReadFailure(err, packageCLIJSONRequested(args))
	}

	dm := getDB()
	if dm == nil {
		return 1
	}
	selector, err := resolvePackageCLISelector(dm, selectorFlags)
	if err != nil {
		return cliPackageReadFailure(err, selectorFlags.JSON)
	}

	content, err := dm.PackageReadFile(context.Background(), selector, path, bounds)
	if err != nil {
		return cliPackageReadFailure(err, selectorFlags.JSON)
	}

	if selectorFlags.JSON {
		response, err := packageReadFileResponse(content)
		if err != nil {
			return cliPackageReadFailure(err, selectorFlags.JSON)
		}
		return printPackageJSON(response)
	}

	if bounds.Raw {
		if _, err := os.Stdout.Write(content.Content); err != nil {
			printError("write the file content: %v", err)
			return 1
		}
	} else {
		fmt.Print(string(content.Content))
	}

	if content.Truncated {
		if content.Terminal {
			usererror.Warn("[terminal: %s — this file cannot be served at this byte cap; raise --max-bytes]",
				content.Reason)
		} else if content.NextOffset != nil {
			usererror.Warn("[truncated before line %d; resume with --offset %d]",
				*content.NextOffset, *content.NextOffset)
		}
	}
	return 0
}

// handleSkillVerify is `mpm skill verify <name|id> [--version V] [--json]`.
//
// Damage is a RESULT: the report is printed either way, and the exit code
// says whether the package verified (0) or not (1).
func handleSkillVerify(args []string) int {
	for _, a := range args {
		if a == "-h" || a == "--help" || a == "help" {
			printSkillVerifyHelp()
			return 0
		}
	}

	flags, err := parsePackageCLISelector(args)
	if err != nil {
		return cliPackageReadFailure(err, packageCLIJSONRequested(args))
	}

	dm := getDB()
	if dm == nil {
		return 1
	}
	selector, err := resolvePackageCLISelector(dm, flags)
	if err != nil {
		return cliPackageReadFailure(err, flags.JSON)
	}

	result, err := dm.PackageVerify(context.Background(), selector)
	if err != nil {
		return cliPackageReadFailure(err, flags.JSON)
	}

	if flags.JSON {
		code := printPackageJSON(packageVerifyResponse(result))
		if code != 0 {
			return code
		}
	} else {
		fmt.Printf("Package %s v%s — %d file(s)\n", result.Name, result.Version, result.FileCount)
		if result.Verified {
			printSuccess("verified (%d checks)", len(result.Checks))
		} else {
			printWarning("NOT verified (%d failure(s) of %d checks)",
				len(result.Failures), len(result.Checks))
			for _, failure := range result.Failures {
				if failure.Path != "" {
					fmt.Printf("  %s %s: %s\n", failure.Check, failure.Path, failure.Detail)
				} else {
					fmt.Printf("  %s: %s\n", failure.Check, failure.Detail)
				}
			}
		}
	}
	if !result.Verified {
		return 1
	}
	return 0
}

// parsePackageCLISelector reads the selector flags the three commands share.
//
// `--version` is also accepted as a bare `version` token because the
// router's global flag pass rewrites `-v`/`--version` into that literal
// before the handler sees it. Accepting both spellings keeps the documented
// command line working and keeps the version flag distinct from a positional
// token (a skill whose NAME is exactly "version" is still addressed by its
// canonical id, because the bare token is consumed as the flag's value).
func parsePackageCLISelector(args []string) (packageCLISelectorFlags, error) {
	var flags packageCLISelectorFlags
	positionals := make([]string, 0, 1)

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--json":
			flags.JSON = true
		case "--version", "version":
			if i+1 >= len(args) {
				return flags, fmt.Errorf("%s requires a value", args[i])
			}
			i++
			flags.Version = args[i]
		default:
			if strings.HasPrefix(args[i], "--") {
				return flags, fmt.Errorf("unknown flag: %s", args[i])
			}
			positionals = append(positionals, args[i])
		}
	}

	if len(positionals) == 0 {
		return flags, fmt.Errorf("a skill name or id is required")
	}
	if len(positionals) > 1 {
		return flags, fmt.Errorf("expected one skill name or id, got %d", len(positionals))
	}
	flags.Positional = positionals[0]
	return flags, nil
}

// parsePackageCLIReadFile reads the read-file command's flags.
func parsePackageCLIReadFile(args []string) (packageCLISelectorFlags, string, mpminternal.PackageReadBounds, error) {
	var (
		flags  packageCLISelectorFlags
		path   string
		bounds mpminternal.PackageReadBounds
	)
	positionals := make([]string, 0, 1)

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--json":
			flags.JSON = true
		case "--raw":
			bounds.Raw = true
		case "--version", "version":
			if i+1 >= len(args) {
				return flags, path, bounds, fmt.Errorf("%s requires a value", args[i])
			}
			i++
			flags.Version = args[i]
		case "--path":
			if i+1 >= len(args) {
				return flags, path, bounds, fmt.Errorf("--path requires a value")
			}
			i++
			path = args[i]
		case "--offset":
			n, err := packageCLIIntFlag(args, i, "--offset")
			if err != nil {
				return flags, path, bounds, err
			}
			i++
			bounds.Offset = n
		case "--limit":
			n, err := packageCLIIntFlag(args, i, "--limit")
			if err != nil {
				return flags, path, bounds, err
			}
			i++
			bounds.Limit = n
		case "--max-bytes":
			n, err := packageCLIIntFlag(args, i, "--max-bytes")
			if err != nil {
				return flags, path, bounds, err
			}
			i++
			bounds.MaxBytes = n
		default:
			if strings.HasPrefix(args[i], "--") {
				return flags, path, bounds, fmt.Errorf("unknown flag: %s", args[i])
			}
			positionals = append(positionals, args[i])
		}
	}

	if path == "" {
		return flags, path, bounds, fmt.Errorf("--path is required (a package-relative path such as references/templates.md)")
	}
	if len(positionals) == 0 {
		return flags, path, bounds, fmt.Errorf("a skill name or id is required")
	}
	if len(positionals) > 1 {
		return flags, path, bounds, fmt.Errorf("expected one skill name or id, got %d", len(positionals))
	}
	flags.Positional = positionals[0]
	return flags, path, bounds, nil
}

// packageCLIIntFlag parses the integer that follows args[i].
func packageCLIIntFlag(args []string, i int, name string) (int, error) {
	if i+1 >= len(args) {
		return 0, fmt.Errorf("%s requires a value", name)
	}
	n, err := strconv.Atoi(args[i+1])
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer, got %q", name, args[i+1])
	}
	return n, nil
}

// resolvePackageCLISelector turns <name|id> [+ --version] into the reader's
// selector.
//
// A name alone is resolved to that name's latest version HERE, because the
// CLI is the operator's surface and the design allows it above the API. The
// reader itself never chooses a version: it receives a skill id or a
// name-and-version pair, both unambiguous.
func resolvePackageCLISelector(dm mpminternal.CoreDB, flags packageCLISelectorFlags) (mpminternal.PackageSelector, error) {
	positional := strings.TrimSpace(flags.Positional)
	version := strings.TrimSpace(flags.Version)

	if positional == "" {
		return mpminternal.PackageSelector{}, fmt.Errorf("a skill name or id is required")
	}

	if strings.HasPrefix(positional, "skill:") {
		if version != "" {
			return mpminternal.PackageSelector{}, fmt.Errorf(
				"--version cannot be combined with a skill id; the id already names one version")
		}
		return mpminternal.PackageSelector{SkillID: positional}, nil
	}

	if version != "" {
		return mpminternal.PackageSelector{Name: positional, Version: version}, nil
	}

	// A name without a version: resolve the latest version above the
	// reader, which never picks one silently.
	skill, err := dm.ReadSkill(positional, "")
	if err != nil {
		return mpminternal.PackageSelector{}, fmt.Errorf("resolve the latest version of %q: %w", positional, err)
	}
	return mpminternal.PackageSelector{SkillID: skill.ID}, nil
}

// cliPackageReadFailure renders a reader refusal.
//
// With --json the refusal is a `success:false` document carrying the stable
// reason code, so a script can branch on the vocabulary. Without it the
// operator gets the reader's own message on standard error.
func cliPackageReadFailure(err error, jsonOut bool) int {
	if jsonOut {
		// Every failure in JSON mode is a JSON document, including the
		// ones that happen before the reader is reached (flag parsing,
		// selector resolution, encoding). The typed reader refusal adds
		// its stable reason code; a generic error still gets a
		// machine-readable success:false envelope.
		response := map[string]interface{}{
			"success": false,
			"error":   err.Error(),
		}
		var refusal *mpminternal.PackageReadError
		if errors.As(err, &refusal) {
			response["reason"] = string(refusal.Reason)
			if refusal.Path != "" {
				response["path"] = refusal.Path
			}
		}
		if code := printPackageJSON(response); code != 0 {
			return code
		}
		return 1
	}
	printError("%v", err)
	return 1
}

// packageCLIJSONRequested reports whether the argument list asks for the
// machine-readable response. It is used for failures raised BEFORE the
// flag parser returns its own JSON flag, so a parse error still honours
// the requested output mode.
func packageCLIJSONRequested(args []string) bool {
	for _, arg := range args {
		if arg == "--json" {
			return true
		}
	}
	return false
}

// printPackageJSON writes one indented JSON document and a newline.
func printPackageJSON(value interface{}) int {
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		printError("encode the response: %v", err)
		return 1
	}
	fmt.Println(string(encoded))
	return 0
}

// ─── The §8.5 response shapes ─────────────────────────────────────────────
//
// These mappers mirror the tool layer's, because §8.5 pins ONE shape for
// the CLI and the MCP surface. The file record is P2's own
// PackageManifestFile, whose JSON tags already carry §5.5's shape, so the
// listing's mapper is a wrapper rather than a field-by-field copy.

func packageFilesResponse(listing *mpminternal.PackageFileListing) map[string]interface{} {
	files := listing.Files
	if files == nil {
		files = []mpminternal.PackageManifestFile{}
	}
	return map[string]interface{}{
		"success":      true,
		"skill_id":     listing.SkillID,
		"name":         listing.Name,
		"version":      listing.Version,
		"package_hash": listing.PackageHash,
		"count":        listing.FileCount,
		"files":        files,
	}
}

func packageReadFileResponse(content *mpminternal.PackageFileContent) (map[string]interface{}, error) {
	encoded, err := content.EncodedContent()
	if err != nil {
		return nil, err
	}
	response := map[string]interface{}{
		"success":     true,
		"path":        content.Path,
		"sha256":      content.SHA256,
		"size_bytes":  content.SizeBytes,
		"content":     encoded,
		"encoding":    content.Encoding,
		"truncated":   content.Truncated,
		"offset":      content.Offset,
		"next_offset": nil,
		"source":      content.Source,
		"scanned":     content.Scanned,
		"lines":       content.Lines,
	}
	if content.NextOffset != nil {
		response["next_offset"] = *content.NextOffset
	}
	if content.Terminal {
		response["terminal"] = true
		response["reason"] = string(content.Reason)
	}
	return response, nil
}

func packageVerifyResponse(result *mpminternal.PackageVerificationResult) map[string]interface{} {
	checks := result.Checks
	if checks == nil {
		checks = []string{}
	}
	failures := make([]map[string]interface{}, 0, len(result.Failures))
	for _, failure := range result.Failures {
		failures = append(failures, map[string]interface{}{
			"check":  failure.Check,
			"path":   failure.Path,
			"detail": failure.Detail,
		})
	}
	return map[string]interface{}{
		"success":      true,
		"skill_id":     result.SkillID,
		"name":         result.Name,
		"version":      result.Version,
		"package_hash": result.PackageHash,
		"file_count":   result.FileCount,
		"verified":     result.Verified,
		"checks":       checks,
		"failures":     failures,
	}
}

// ─── Help pages ───────────────────────────────────────────────────────────

func printSkillFilesHelp() {
	fmt.Println(`mpm skill files — List a skill package's files (metadata only)

Usage:
  mpm skill files <name|id> [--version V] [--json]

The listing carries each file's canonical package-relative path, SHA-256,
size, content type, role, executable flag and the scanners that actually ran
on it. It carries NO file content: use 'mpm skill read-file' for one file.

A package is named by its canonical skill id, or by a name and a version.
When a name is given without --version, the latest version of that name is
resolved before the package is read.

Options:
  --version V   The package's version (optional with a name: the latest
                version is resolved when it is omitted)
  --json        Emit the machine-readable response shape

Examples:
  mpm skill files skill:system-prompt-writer-v1.0.0
  mpm skill files system-prompt-writer --version 1.0.0 --json`)
}

func printSkillReadFileHelp() {
	fmt.Println(`mpm skill read-file — Read one file of a skill package

Usage:
  mpm skill read-file <name|id> --path P [--offset N] [--limit N]
                      [--max-bytes N] [--raw] [--version V] [--json]

--path is a canonical PACKAGE-RELATIVE path such as references/templates.md.
It is never a host filesystem path.

The read is progressive: offset and limit count LINES, max_bytes counts
CONTENT bytes. The default byte cap is 64 KiB and the hard cap is 1 MiB. A
truncated read reports the line to resume from; a terminal 'line_too_large'
response cannot be resumed at that cap.

--raw writes the exact bytes (base64 under --json) instead of the text
rendering; it is required for a binary asset.

Options:
  --path P       The package-relative file to read (required)
  --offset N     Zero-based line index to start at
  --limit N      Maximum number of lines (0 = no line-count bound)
  --max-bytes N  Maximum content bytes (default 65536; hard cap 1048576)
  --raw          Return the exact bytes rather than a text rendering
  --version V    The package's version (optional with a name: the latest
                 version is resolved when it is omitted)
  --json         Emit the machine-readable response shape

Examples:
  mpm skill read-file skill:system-prompt-writer-v1.0.0 --path SKILL.md
  mpm skill read-file system-prompt-writer --version 1.0.0 \
      --path references/templates.md --max-bytes 8192 --json`)
}

func printSkillVerifyHelp() {
	fmt.Println(`mpm skill verify — Re-hash a skill package and report its integrity

Usage:
  mpm skill verify <name|id> [--version V] [--json]

verify is read-only and repairs nothing. It re-hashes every stored file,
checks the manifest against its recorded package hash, reconciles the file
rows with the manifest, and checks the entrypoint and projection hashes.

A damaged package is REPORTED, not treated as a command failure: the report
names the failed checks. The command exits 0 when the package verified and
1 when it did not, so a script can act on the result.

Options:
  --version V   The package's version (optional with a name: the latest
                version is resolved when it is omitted)
  --json        Emit the machine-readable response shape

Examples:
  mpm skill verify skill:system-prompt-writer-v1.0.0
  mpm skill verify system-prompt-writer --version 1.0.0 --json`)
}
