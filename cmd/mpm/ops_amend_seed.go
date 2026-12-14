// ops_amend_seed.go — `mpm ops amend-seed` command.
//
// The smallest supported, auditable amendment path for an existing
// installation's prime directive seed. Operator CLI only: this verb is
// deliberately NOT exposed through MCP or the gateway, and it never
// creates a new directive row, deletes one, or runs SQL chosen by the
// caller. It upgrades exactly one pristine version-1 row in place.
package main

import (
	"encoding/json"
	"fmt"

	"github.com/flowbyte-com/mpm-core/seed"
	"github.com/flowbyte-com/mpm-core/usererror"
)

func handleOpsAmendSeed(args []string) int {
	dryRun := false
	asJSON := false
	for _, arg := range args {
		switch arg {
		case "--dry-run":
			dryRun = true
		case "--json":
			asJSON = true
		case "help", "--help", "-h":
			fmt.Println("Usage: mpm ops amend-seed [--dry-run] [--json]")
			fmt.Println()
			fmt.Println("  Amend the pristine version-1 mpm-seed-read-wake-context seed in place")
			fmt.Println("  to the version-2 runtime-independent-orientation text.")
			fmt.Println("  --dry-run  verify and report without writing")
			fmt.Println("  --json     emit a typed result envelope")
			fmt.Println()
			fmt.Println("  Customised, retired, non-prime or unknown state is refused and left")
			fmt.Println("  untouched; the current hash and revision are reported for the operator.")
			return 0
		default:
			usererror.Usage("Usage: mpm ops amend-seed [--dry-run] [--json]")
			return usererror.Error("unknown flag: %s", arg)
		}
	}

	dm := getDB()
	if dm == nil {
		return 1
	}

	result, err := seed.AmendReadWakeContextSeed(dm, dryRun)
	if err != nil {
		printError("amend seed: %v", err)
		return 1
	}

	if asJSON {
		b, err := json.MarshalIndent(result, "", "  ")
		if err != nil {
			printError("amend seed result encoding: %v", err)
			return 1
		}
		fmt.Println(string(b))
	} else {
		fmt.Println("Prime directive seed amendment")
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

	// A refusal is a completed, truthful report — not a process failure.
	// The operator must be able to script this verb without conflating
	// "state was preserved and surfaced" with an infrastructure error.
	return 0
}
