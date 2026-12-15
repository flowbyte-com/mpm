// ops_amend_registry_seed.go — `mpm ops amend-registry-seed` command.
//
// Narrow operator-only amendment for the rationalised seed rows. Every call
// must name an allowlisted seed AND assert the exact content hash and
// revision version of the row to change. Target text is always taken from
// the registry; no caller-supplied content is accepted. This does not
// replace or reopen the #297 wake-context verb.
package main

import (
	"encoding/json"
	"fmt"

	"github.com/flowbyte-com/mpm-core/seed"
	"github.com/flowbyte-com/mpm-core/usererror"
)

func handleOpsAmendRegistrySeed(args []string) int {
	id := ""
	fromSHA := ""
	fromVersion := -1
	dryRun := false
	asJSON := false

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--id":
			if i+1 >= len(args) {
				usererror.Usage("Usage: mpm ops amend-registry-seed --id <seed-id> --from-sha256 <hex> --from-version <n> [--dry-run] [--json]")
				return usererror.Error("--id requires a value")
			}
			i++
			id = args[i]
		case "--from-sha256":
			if i+1 >= len(args) {
				usererror.Usage("Usage: mpm ops amend-registry-seed --id <seed-id> --from-sha256 <hex> --from-version <n> [--dry-run] [--json]")
				return usererror.Error("--from-sha256 requires a value")
			}
			i++
			fromSHA = args[i]
		case "--from-version":
			if i+1 >= len(args) {
				usererror.Usage("Usage: mpm ops amend-registry-seed --id <seed-id> --from-sha256 <hex> --from-version <n> [--dry-run] [--json]")
				return usererror.Error("--from-version requires a value")
			}
			i++
			if _, err := fmt.Sscanf(args[i], "%d", &fromVersion); err != nil {
				usererror.Usage("Usage: mpm ops amend-registry-seed --id <seed-id> --from-sha256 <hex> --from-version <n> [--dry-run] [--json]")
				return usererror.Error("--from-version must be an integer: %s", args[i])
			}
		case "--dry-run":
			dryRun = true
		case "--json":
			asJSON = true
		case "help", "--help", "-h":
			fmt.Println("Usage: mpm ops amend-registry-seed --id <seed-id> --from-sha256 <hex> --from-version <n> [--dry-run] [--json]")
			fmt.Println()
			fmt.Println("  Amend one allowlisted rationalised seed row in place. The exact")
			fmt.Println("  from-hash and from-version must match the live row; target text")
			fmt.Println("  always comes from the registry. Customised or unknown state is")
			fmt.Println("  refused and left untouched.")
			fmt.Println("  --dry-run  verify and report without writing")
			fmt.Println("  --json     emit a typed result envelope")
			return 0
		default:
			usererror.Usage("Usage: mpm ops amend-registry-seed --id <seed-id> --from-sha256 <hex> --from-version <n> [--dry-run] [--json]")
			return usererror.Error("unknown flag: %s", args[i])
		}
	}

	if id == "" || fromSHA == "" || fromVersion < 1 {
		usererror.Usage("Usage: mpm ops amend-registry-seed --id <seed-id> --from-sha256 <hex> --from-version <n> [--dry-run] [--json]")
		return usererror.Error("--id, --from-sha256 and --from-version are all required")
	}

	dm := getDB()
	if dm == nil {
		return 1
	}

	result, err := seed.AmendRegistrySeed(dm, id, fromSHA, fromVersion, dryRun)
	if err != nil {
		printError("amend registry seed: %v", err)
		return 1
	}

	if asJSON {
		b, err := json.MarshalIndent(result, "", "  ")
		if err != nil {
			printError("amend registry seed result encoding: %v", err)
			return 1
		}
		fmt.Println(string(b))
	} else {
		fmt.Println("Registry seed amendment")
		fmt.Println("────────────────────────────────────────────────────────────")
		fmt.Printf("  id:           %s\n", result.ID)
		fmt.Printf("  status:       %s\n", result.Status)
		if result.FromSHA256 != "" {
			fmt.Printf("  from_sha256:  %s\n", result.FromSHA256)
		}
		fmt.Printf("  to_sha256:    %s\n", result.ToSHA256)
		if result.FromVersion > 0 {
			fmt.Printf("  from_version: %d\n", result.FromVersion)
		}
		if result.ToVersion > 0 {
			fmt.Printf("  to_version:   %d\n", result.ToVersion)
		}
		if result.Detail != "" {
			fmt.Printf("  detail:       %s\n", result.Detail)
		}
	}

	return 0
}
