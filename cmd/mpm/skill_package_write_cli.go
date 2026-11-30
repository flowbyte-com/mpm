// skill_package_write_cli.go — the operator-driven import and export
// commands of Stage P8.
//
// Design of record: PR #222 (docs/dev/skill-package-format-design-2026-11-04.md)
// §5.6 (import/export fidelity), §8.3 (import is CLI-only) and §8.4 (the
// command line).
//
// WHY THESE ARE HERE AND NOT ON THE MCP SURFACE
// ---------------------------------------------
// An agent-facing import would be the first action in the whole tool surface
// to accept a path that may name a directory, with no confinement and no
// operator-consent gate (§8.3, R4, O14). The design answers that by keeping
// import OPERATOR-DRIVEN: the CLI is the operator, it may name any path, and
// the importer still applies every path, size, type and scanner rule it
// applied before. Export writes to the filesystem for the same reason.
//
// The MCP surface therefore stays read-only (`files`, `read_file`, `verify`).
//
// WHAT THE SHIPPED IMPORTER DOES NOT SUPPORT
// ------------------------------------------
// §8.4's command line lists `--entrypoint` and `--name`. The shipped
// importer derives both from the package itself: the entrypoint is the
// `SKILL.md` at the package root, and the name comes from its frontmatter.
// There is no override in the import API, so these commands accept the flags
// only to REFUSE them with a precise explanation — silently ignoring an
// operator's request would be worse than saying it is unavailable.

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	mpminternal "github.com/flowbyte-com/mpm-core"
)

// handleSkillImport is `mpm skill import <path> [--version V]
// [--allow-binary] [--json]`.
func handleSkillImport(args []string) int {
	for _, a := range args {
		if a == "-h" || a == "--help" || a == "help" {
			printSkillImportHelp()
			return 0
		}
	}

	var (
		path        string
		version     string
		allowBinary bool
		jsonOut     bool
	)
	positionals := make([]string, 0, 1)

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--json":
			jsonOut = true
		case "--allow-binary":
			allowBinary = true
		case "--version", "version":
			if i+1 >= len(args) {
				printError("%s requires a value", args[i])
				return 1
			}
			i++
			version = args[i]
		case "--name", "--entrypoint":
			printError("mpm skill import: %s is not supported by the shipped importer. "+
				"The package's own frontmatter names the skill, and the package root determines "+
				"the entrypoint (`SKILL.md`).", args[i])
			return 1
		default:
			if strings.HasPrefix(args[i], "--") {
				printError("unknown flag: %s", args[i])
				return 1
			}
			positionals = append(positionals, args[i])
		}
	}

	if len(positionals) == 0 {
		printError("a package path is required (a directory, a .skill archive, or a SKILL.md)")
		return 1
	}
	if len(positionals) > 1 {
		printError("expected one package path, got %d", len(positionals))
		return 1
	}
	path = positionals[0]

	dm := getDBConcrete()
	if dm == nil {
		return 1
	}

	result, err := importPackageCLI(dm, path, version, allowBinary)
	if err != nil {
		return cliPackageImportFailure(err, jsonOut)
	}

	if jsonOut {
		return printPackageJSON(packageImportResponse(result))
	}

	fmt.Printf("Imported %s v%s as %s (%d file(s))\n",
		result.Name, result.Version, result.SkillID, len(result.Files))
	fmt.Printf("package_hash: %s\n", result.PackageHash)
	for _, warning := range result.Warnings {
		printWarning("%s", warning)
	}
	for _, advisory := range result.Advisories {
		printWarning("%s", advisory)
	}
	return 0
}

// importPackageCLI picks the import path that matches the operator's input.
//
// A `.skill`/`.zip` FILE is an archive; a DIRECTORY, or any other file
// (including a standalone `SKILL.md`), is the directory importer's input —
// which is the path that has no archive-root ambiguity because the operator
// named the root.
func importPackageCLI(dm *mpminternal.DatabaseManager, path, version string, allowBinary bool) (*mpminternal.PackageImportResult, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("inspect the package path %q: %w", path, err)
	}

	opts := mpminternal.PackageImportOptions{
		Path:            path,
		VersionOverride: version,
		AllowBinary:     allowBinary,
		AuthorAgent:     "operator",
	}

	if info.IsDir() {
		return dm.ImportSkillPackageFromDir(opts)
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".skill", ".zip":
		return dm.ImportSkillPackageFromArchive(opts)
	default:
		// A standalone Markdown file is a one-file package (§13 T02).
		return dm.ImportSkillPackageFromDir(opts)
	}
}

// cliPackageImportFailure renders an importer refusal.
func cliPackageImportFailure(err error, jsonOut bool) int {
	if jsonOut {
		// The importer's typed refusal carries its stable reason code;
		// every other failure (a path that does not exist, for example)
		// still gets a machine-readable success:false envelope.
		response := map[string]interface{}{
			"success": false,
			"error":   err.Error(),
		}
		var refusal *mpminternal.PackageImportError
		if ok := asPackageImportError(err, &refusal); ok {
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

// asPackageImportError is errors.As for the importer's typed refusal.
//
// It is a small named helper rather than an inline call so the import and
// export paths do not each import `errors` for a one-line assertion.
func asPackageImportError(err error, target **mpminternal.PackageImportError) bool {
	for err != nil {
		if e, ok := err.(*mpminternal.PackageImportError); ok {
			*target = e
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// handleSkillExport is `mpm skill export <name|id> [--version V]
// [--output FILE] [--json]`.
//
// The archive is built and verified by the substrate; this command decides
// where it is published. It never follows a symlink and never silently
// replaces an existing file's bytes without the operator having named that
// path explicitly (the default output name is the package's own archive
// name).
func handleSkillExport(args []string) int {
	for _, a := range args {
		if a == "-h" || a == "--help" || a == "help" {
			printSkillExportHelp()
			return 0
		}
	}

	var (
		flags     packageCLISelectorFlags
		output    string
		outputSet bool
	)
	positionals := make([]string, 0, 1)

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--json":
			flags.JSON = true
		case "--version", "version":
			if i+1 >= len(args) {
				printError("%s requires a value", args[i])
				return 1
			}
			i++
			flags.Version = args[i]
		case "--output":
			if i+1 >= len(args) {
				printError("--output requires a value")
				return 1
			}
			i++
			output = args[i]
			outputSet = true
		default:
			if strings.HasPrefix(args[i], "--") {
				printError("unknown flag: %s", args[i])
				return 1
			}
			positionals = append(positionals, args[i])
		}
	}

	if len(positionals) == 0 {
		printError("a skill name or id is required")
		return 1
	}
	if len(positionals) > 1 {
		printError("expected one skill name or id, got %d", len(positionals))
		return 1
	}
	flags.Positional = positionals[0]

	dm := getDBConcrete()
	if dm == nil {
		return 1
	}
	skillID, err := resolveSkillIDForExport(dm, flags)
	if err != nil {
		return cliPackageReadFailure(err, flags.JSON)
	}

	// A packaged skill exports its PACKAGE — the original entrypoint plus
	// every supporting file. An ordinary skill has no package row, and
	// P7's ExportSkillDocument carries it as a one-file package so the
	// same `.skill` transport moves either kind of skill.
	archive, err := dm.ExportSkillPackage(context.Background(), mpminternal.PackageSelector{SkillID: skillID})
	exportKind := "package"
	if err != nil {
		if mpminternal.PackageReadReasonOf(err) != mpminternal.PackageReadReasonPackageNotFound {
			return cliPackageReadFailure(err, flags.JSON)
		}
		archive, err = dm.ExportSkillDocument(context.Background(), skillID)
		exportKind = "document"
		if err != nil {
			return cliPackageReadFailure(err, flags.JSON)
		}
	}

	if !outputSet {
		output = archive.FileName
		// The default name is a convenience, not a licence to overwrite.
		// An operator who wants to replace an existing file names it with
		// --output; the default refuses and leaves the existing bytes alone.
		if _, err := os.Lstat(output); err == nil {
			printError("the default output %q already exists; pass --output to choose a path, or remove it", output)
			return 1
		} else if !os.IsNotExist(err) {
			printError("inspect the default output %q: %v", output, err)
			return 1
		}
	}
	if err := writePackageArchive(output, archive); err != nil {
		printError("%v", err)
		return 1
	}

	if flags.JSON {
		response := map[string]interface{}{
			"success":           true,
			"export_kind":       exportKind,
			"skill_id":          archive.SkillID,
			"name":              archive.Name,
			"version":           archive.Version,
			"entrypoint":        archive.Entrypoint,
			"entrypoint_sha256": archive.EntrypointSHA256,
			"package_hash":      archive.PackageHash,
			"file_count":        archive.FileCount,
			"file_name":         archive.FileName,
			"sha256":            archive.SHA256,
			"size_bytes":        archive.SizeBytes,
			"output":            output,
		}
		return printPackageJSON(response)
	}

	printSuccess("exported %s v%s to %s (%d file(s), sha256 %s)",
		archive.Name, archive.Version, output, archive.FileCount, archive.SHA256)
	return 0
}

// resolveSkillIDForExport turns the export selector into one canonical skill
// id, so the command can try the package export first and fall back to the
// one-file document export.
func resolveSkillIDForExport(dm *mpminternal.DatabaseManager, flags packageCLISelectorFlags) (string, error) {
	positional := strings.TrimSpace(flags.Positional)
	version := strings.TrimSpace(flags.Version)
	if positional == "" {
		return "", fmt.Errorf("a skill name or id is required")
	}
	if strings.HasPrefix(positional, "skill:") {
		if version != "" {
			return "", fmt.Errorf(
				"--version cannot be combined with a skill id; the id already names one version")
		}
		return positional, nil
	}
	if version != "" {
		return mpminternal.SkillIDForNameAndVersion(positional, version)
	}
	skill, err := dm.ReadSkill(positional, "")
	if err != nil {
		return "", fmt.Errorf("resolve the latest version of %q: %w", positional, err)
	}
	return skill.ID, nil
}

// writePackageArchive publishes one archive at the operator's path.
//
// The output path is inspected WITHOUT following links, and the archive is
// read BACK and its digest checked, exactly as the batch export checks its
// archives: a write that reported success but produced different bytes must
// not be reported as a good export.
func writePackageArchive(path string, archive *mpminternal.PackageExportArchive) error {
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("the output path %q is a symlink; refusing to follow it", path)
		}
		if info.IsDir() {
			return fmt.Errorf("the output path %q is a directory", path)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect the output path %q: %w", path, err)
	}

	if err := writeFileAtomically(path, archive.Content); err != nil {
		return err
	}

	published, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read back the published archive %q: %w", path, err)
	}
	sum := sha256.Sum256(published)
	if got := hex.EncodeToString(sum[:]); got != archive.SHA256 {
		return fmt.Errorf("the published archive %q hashes to %s, want %s", path, got, archive.SHA256)
	}
	return nil
}

// packageImportResponse is §8.5's import shape.
func packageImportResponse(result *mpminternal.PackageImportResult) map[string]interface{} {
	warnings := result.Warnings
	if warnings == nil {
		warnings = []string{}
	}
	advisories := result.Advisories
	if advisories == nil {
		advisories = []string{}
	}
	response := map[string]interface{}{
		"success":           true,
		"status":            string(result.Status),
		"skill_id":          result.SkillID,
		"name":              result.Name,
		"version":           result.Version,
		"declared_version":  nil,
		"version_override":  map[string]interface{}{"effective": result.Version, "reason": result.VersionSource},
		"entrypoint":        result.Entrypoint,
		"entrypoint_sha256": result.EntrypointSHA256,
		"projection_sha256": result.ProjectionSHA256,
		"package_hash":      result.PackageHash,
		"file_count":        len(result.Files),
		"warnings":          warnings,
		"advisories":        advisories,
		"errors":            []string{},
	}
	if result.DeclaredVersion != nil {
		response["declared_version"] = *result.DeclaredVersion
	}
	return response
}

// ─── Help pages ───────────────────────────────────────────────────────────

func printSkillImportHelp() {
	fmt.Println(`mpm skill import — Import a skill package (operator-driven)

Usage:
  mpm skill import <path> [--version V] [--allow-binary] [--json]

<p> may be a directory containing a package, a .skill ZIP archive, or a
single Markdown file (which becomes a one-file package).

Import is OPERATOR-ONLY. The agent-facing surface is read-only: no MCP
action imports a package and none accepts a filesystem path.

The importer canonicalises every path, bounds the file count and total size,
refuses a symlinked directory and refuses to leave the resolved import root.
Every file is scanned; a scanner that cannot run refuses the import rather
than reporting an unperformed scan as a pass.

Options:
  --version V     Override the effective version for a package that declares
                  none. Refused for a package that DOES declare a version.
  --allow-binary  Opt in to binary assets. Without it a binary asset is
                  refused. The bytes are only STORED, never executed.
  --json          Emit the machine-readable response shape

--name and --entrypoint are not accepted: the shipped importer derives the
skill from the package's frontmatter and the entrypoint (SKILL.md) from the
package root, and has no override for either.

Examples:
  mpm skill import ./system-prompt-writer/
  mpm skill import ./system-prompt-writer.skill --json
  mpm skill import ./SKILL.md --version 1.0.0-unversioned`)
}

func printSkillExportHelp() {
	fmt.Println(`mpm skill export — Export one skill package as a .skill archive

Usage:
  mpm skill export <name|id> [--version V] [--output FILE] [--json]

The archive is the deterministic transport: the same package exports to the
same bytes on every run. A packaged skill exports its PACKAGE — the original
entrypoint plus every supporting file. A skill that is not a package exports
as a one-file package, so the same .skill transport moves either kind. The
package is verified before it is serialised, and a damaged package is refused
— the export never writes an archive that misrepresents the stored bytes.

Export is operator-driven: it writes to the filesystem, so it is not on the
agent-facing MCP surface.

Options:
  --version V    The package's version (optional with a name: the latest
                 version is resolved when it is omitted)
  --output FILE  Where to write the archive (default: <name>-<version>.skill
                 in the current directory; the default refuses to overwrite an
                 existing file, so pass --output to replace one)
  --json         Emit the machine-readable response shape

The output path is never a symlink-following target, and the published file
is read back and its SHA-256 checked.

Examples:
  mpm skill export skill:system-prompt-writer-v1.0.0
  mpm skill export system-prompt-writer --version 1.0.0 --output /tmp/writer.skill
  mpm skill export skill:system-prompt-writer-v1.0.0 --json`)
}
