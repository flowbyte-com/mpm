package main

// Thin MPM CLI delegation to the separate mpm-gateway runtime.
//
// The gateway owns all state, configuration, mode selection, identity binding
// and service control. This namespace only resolves the sibling executable,
// validates the operator-facing verb/flag surface and forwards stdio plus
// signals through runSibling. It never imports the gateway module, never
// invents a second process manager and never exposes worker-only verbs.

import (
	"fmt"
	"os"
	"strings"

	"github.com/flowbyte-com/mpm-core/usererror"
)

var gatewayVerbs = map[string]bool{
	"setup": true, "config": true, "doctor": true,
	"start": true, "stop": true, "restart": true,
	"status": true, "logs": true,
}

// gatewayFlags is the operator-facing flag contract. The gateway binary is
// the authority on values; the MPM CLI refuses flag names it does not know.
var gatewayFlags = map[string]bool{
	"config": true, "json": true, "limit": true, "follow": true,
	"mode": true, "pilot-root": true, "backend": true, "backend-sha256": true,
	"db-path": true, "session-id": true, "expose-all-tools": true,
	"tunnel-id": true, "tunnel-client": true, "tunnel-client-sha256": true,
	"credential-ref": true, "manifest": true, "launcher": true,
	"unit": true, "runtime-dir": true, "log-path": true,
	"audit-path": true, "audit-root": true,
	"adopt-from": true, "allowed-recipients": true,
	"help": true,
}

func handleGatewayCommand(args []string) int {
	exe, err := os.Executable()
	if err != nil {
		usererror.Error("gateway: cannot determine mpm executable path: %v", err)
		return 1
	}
	return gatewayCommand(exe, args)
}

func gatewayCommand(exe string, args []string) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		printGatewayHelp()
		return 0
	}
	verb := args[0]
	if !gatewayVerbs[verb] {
		usererror.Error("gateway: unknown subcommand %q (see `mpm gateway help`)", verb)
		return 2
	}
	if err := validateGatewayArgs(verb, args[1:]); err != nil {
		usererror.Error("gateway: %v", err)
		return 2
	}
	path, err := siblingBinaryFrom(exe, "mpm-gateway")
	if err != nil {
		usererror.Error("gateway: %v", err)
		return 1
	}
	return runSibling(path, append([]string{verb}, args[1:]...))
}

var gatewayBoolFlags = map[string]bool{
	"json": true, "follow": true, "expose-all-tools": true, "help": true,
}

// validateGatewayArgs checks only the flag surface. --config is deliberately
// optional: the gateway sibling resolves its own stable per-user default from
// the trusted installation, so this delegation layer never selects a config.
func validateGatewayArgs(verb string, args []string) error {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			return fmt.Errorf("unexpected positional argument %q for %s", a, verb)
		}
		name := strings.TrimLeft(a, "-")
		hasValue := false
		if j := strings.IndexByte(name, '='); j >= 0 {
			name = name[:j]
		} else {
			hasValue = true
		}
		if !gatewayFlags[name] {
			return fmt.Errorf("unknown flag %q for %s", a, verb)
		}
		if hasValue && !gatewayBoolFlags[name] {
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return fmt.Errorf("%s requires a value", a)
			}
			i++
		}
	}
	return nil
}
