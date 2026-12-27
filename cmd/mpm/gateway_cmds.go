package main

// Thin MPM CLI delegation to the separate mpm-gateway runtime.
//
// The gateway owns all state, configuration, mode selection, identity binding
// and service control. This namespace only resolves the gateway executable,
// validates the operator-facing verb/flag surface and forwards stdio plus
// signals through runSibling. It never imports the gateway module, never
// invents a second process manager and never exposes worker-only verbs.
//
// EXECUTABLE RESOLUTION (issue #315 / gateway issue #10):
//
//  1. A combined release ships bin/mpm-gateway beside bin/mpm. With no
//     operator-approved manifest this sibling is the executable.
//  2. An existing operator config may name an approved launch manifest whose
//     gateway_binary and gateway_sha256 bind the exact approved executable.
//     That explicit approval wins when the sibling is absent (a core-only
//     update retaining a separately pinned gateway) and when it matches the
//     sibling. A manifest that names a different executable than the sibling
//     is ambiguous and refused, except for `stop` (which must remain available
//     against the approved gateway) and the explicit `setup --adopt-release`
//     adoption action.
//  3. Missing, substituted, symlinked or malformed executable/manifest inputs
//     fail closed with actionable diagnostics. There is no PATH fallback,
//     glob or latest-release selection.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/flowbyte-com/mpm-core/usererror"
)

var gatewayVerbs = map[string]bool{
	"setup": true, "config": true, "doctor": true,
	"start": true, "stop": true, "restart": true,
	"status": true, "logs": true, "remote-bash": true,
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
	"adopt-from": true, "adopt-release": true, "allowed-recipients": true,
	"allowed-uid": true, "allowed-gid": true,
	"help": true,
}

var gatewayEffectiveUID = os.Geteuid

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
	if verb == "remote-bash" && gatewayIsPrivilegedRemoteBash(args[1:]) {
		if err := validateRootProvisioningEntrypoint(exe, gatewayEffectiveUID(), 0); err != nil {
			usererror.Error("gateway: privileged remote-bash commands require a root-owned non-writable release/staging entrypoint: %v; stage the verified release root-owned and invoke its staged mpm entrypoint under sudo", err)
			return 1
		}
	}
	path, err := resolveGatewayExecutable(exe, args)
	if err != nil {
		usererror.Error("gateway: %v", err)
		return 1
	}
	return runSibling(path, append([]string{verb}, args[1:]...))
}

func gatewayIsPrivilegedRemoteBash(args []string) bool {
	if len(args) == 0 {
		return false
	}
	_, positionals, err := parseGatewayFlagsWithPositionals(args)
	if err != nil || len(positionals) == 0 {
		return false
	}
	switch positionals[0] {
	case "on", "off", "mode", "status", "history", "provision", "refresh":
		return true
	default:
		return false
	}
}

func gatewayEntryOwnerUID(info os.FileInfo) (int, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(st.Uid), true
}

// validateRootProvisioningEntrypoint refuses to run root-sensitive helper
// provisioning from an executable or ancestor directory that a non-root user
// can rewrite. This is the elevated-entrypoint half of the independent trust
// root: a root-owned, non-writable staged release is required.
func validateRootProvisioningEntrypoint(exe string, euid, trustedUID int) error {
	if euid != 0 {
		return nil
	}
	real, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return fmt.Errorf("resolve entrypoint %s: %w", exe, err)
	}
	trusted := func(uid int) bool {
		return uid == trustedUID || uid == 0 || (trustedUID != 0 && uid == 65534)
	}
	info, err := os.Lstat(real)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("entrypoint %s is not a regular non-symlink file", real)
	}
	uid, ok := gatewayEntryOwnerUID(info)
	if !ok || !trusted(uid) {
		return fmt.Errorf("entrypoint %s is owned by uid %d, not trusted uid %d", real, uid, trustedUID)
	}
	if perm := info.Mode().Perm(); perm&0o022 != 0 {
		return fmt.Errorf("entrypoint %s has unsafe writable mode %04o", real, perm)
	}
	for p := filepath.Dir(real); ; p = filepath.Dir(p) {
		di, err := os.Lstat(p)
		if err != nil {
			return fmt.Errorf("entrypoint parent %s unavailable: %w", p, err)
		}
		if di.Mode()&os.ModeSymlink != 0 || !di.IsDir() {
			return fmt.Errorf("entrypoint parent %s must be a real non-symlink directory", p)
		}
		duid, ok := gatewayEntryOwnerUID(di)
		if !ok || !trusted(duid) {
			return fmt.Errorf("entrypoint parent %s is owned by uid %d, not trusted uid %d", p, duid, trustedUID)
		}
		rootLike := duid == 0 || (trustedUID != 0 && duid == 65534)
		if perm := di.Mode().Perm(); perm&0o022 != 0 && !(rootLike && di.Mode()&os.ModeSticky != 0) {
			return fmt.Errorf("entrypoint parent %s has unsafe writable mode %04o", p, perm)
		}
		if p == "/" || p == "." {
			break
		}
	}
	return nil
}

var gatewayBoolFlags = map[string]bool{
	"json": true, "follow": true, "expose-all-tools": true,
	"adopt-release": true, "help": true,
}

// gatewayFlagLabel renders the canonical operator-facing spelling of a
// delegated flag for parse diagnostics.
func gatewayFlagLabel(name string) string {
	switch name {
	case "config":
		return "--config"
	case "adopt-release":
		return "--adopt-release"
	default:
		return "--" + name
	}
}

// parseGatewayFlags parses the delegated flag surface with Go flag semantics:
// boolean flags accept bare form or =<bool> parsed by strconv.ParseBool, and
// string flags accept --name value or --name=value. It rejects unknown flags,
// unexpected positionals, invalid boolean values and conflicting duplicate
// values BEFORE resolution or delegation can cause any mutation.
func parseGatewayFlags(args []string) (map[string]string, error) {
	values, positionals, err := parseGatewayFlagsWithPositionals(args)
	if err != nil {
		return nil, err
	}
	if len(positionals) > 0 {
		return nil, fmt.Errorf("unexpected positional argument %q", positionals[0])
	}
	return values, nil
}

func parseGatewayFlagsWithPositionals(args []string) (map[string]string, []string, error) {
	values := map[string]string{}
	var positionals []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			if i+1 < len(args) {
				positionals = append(positionals, args[i+1:]...)
			}
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			positionals = append(positionals, a)
			continue
		}
		raw := a[1:]
		if strings.HasPrefix(raw, "-") {
			raw = raw[1:]
		}
		if raw == "" || strings.HasPrefix(raw, "-") {
			return nil, nil, fmt.Errorf("unknown flag %q", a)
		}
		name, value := raw, ""
		hasEq := false
		if j := strings.IndexByte(raw, '='); j >= 0 {
			name, value, hasEq = raw[:j], raw[j+1:], true
		}
		if !gatewayFlags[name] {
			return nil, nil, fmt.Errorf("unknown flag %q", a)
		}
		if gatewayBoolFlags[name] {
			if !hasEq {
				value = "true"
			} else {
				b, err := strconv.ParseBool(value)
				if err != nil {
					return nil, nil, fmt.Errorf("invalid boolean value %q for %s", value, gatewayFlagLabel(name))
				}
				if b {
					value = "true"
				} else {
					value = "false"
				}
			}
		} else if !hasEq {
			if i+1 >= len(args) {
				return nil, nil, fmt.Errorf("%s requires a value", gatewayFlagLabel(name))
			}
			i++
			value = args[i]
		}
		if prev, seen := values[name]; seen && prev != value {
			return nil, nil, fmt.Errorf("conflicting duplicate flag %s values %q and %q", gatewayFlagLabel(name), prev, value)
		}
		values[name] = value
	}
	return values, positionals, nil
}

// parseGatewayFlagsForVerb keeps the strict no-positional contract for every
// gateway verb except remote-bash, which accepts one local control subverb
// (on|off|mode sandbox|home|status|history|provision|refresh|help).
func parseGatewayFlagsForVerb(verb string, args []string) (map[string]string, error) {
	if verb != "remote-bash" {
		return parseGatewayFlags(args)
	}
	values, positionals, err := parseGatewayFlagsWithPositionals(args)
	if err != nil {
		return nil, err
	}
	if len(positionals) > 2 {
		return nil, fmt.Errorf("unexpected positional argument %q", positionals[2])
	}
	if len(positionals) == 1 {
		switch positionals[0] {
		case "on", "off", "status", "history", "provision", "refresh", "help", "-h", "--help":
		case "mode":
			return nil, fmt.Errorf("remote-bash mode requires sandbox or home")
		default:
			return nil, fmt.Errorf("unknown remote-bash subcommand %q", positionals[0])
		}
	}
	if len(positionals) == 2 {
		if positionals[0] != "mode" {
			return nil, fmt.Errorf("unexpected positional argument %q", positionals[1])
		}
		if positionals[1] != "sandbox" && positionals[1] != "home" {
			return nil, fmt.Errorf("remote-bash mode must be sandbox or home (got %q)", positionals[1])
		}
	}
	return values, nil
}

// validateGatewayArgs checks only the flag surface. --config is deliberately
// optional: the gateway sibling resolves its own stable per-user default from
// the trusted installation, so this delegation layer never selects a config.
func validateGatewayArgs(verb string, args []string) error {
	if _, err := parseGatewayFlagsForVerb(verb, args); err != nil {
		return fmt.Errorf("%s: %v", verb, err)
	}
	return nil
}

func defaultGatewayConfigPath() string {
	base, err := os.UserConfigDir()
	if err != nil || base == "" {
		return ""
	}
	return filepath.Join(base, "mpm", "gateway", "gateway.json")
}

type gatewayConfigSelection struct {
	Managed struct {
		ManifestPath string `json:"manifest_path"`
	} `json:"managed"`
}

type gatewayManifestSelection struct {
	PilotRoot     string `json:"pilot_root"`
	GatewayBinary string `json:"gateway_binary"`
	GatewaySHA256 string `json:"gateway_sha256"`
	BackendBinary string `json:"backend_binary"`
	BackendSHA256 string `json:"backend_sha256"`
}

func isHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func regularExecutable(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("is a symlink")
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("is not a regular file")
	}
	if st.Mode().Perm()&0111 == 0 {
		return fmt.Errorf("is not executable")
	}
	return nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func loadApprovedGatewayManifest(manifestPath string) (string, string, error) {
	if !filepath.IsAbs(manifestPath) {
		return "", "", fmt.Errorf("approved manifest path %q must be absolute", manifestPath)
	}
	if err := regularManifestFile(manifestPath); err != nil {
		return "", "", fmt.Errorf("approved manifest %s %v", manifestPath, err)
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return "", "", fmt.Errorf("approved manifest %s unreadable: %v", manifestPath, err)
	}
	var m gatewayManifestSelection
	if err := json.Unmarshal(raw, &m); err != nil {
		return "", "", fmt.Errorf("approved manifest %s is not valid JSON: %v", manifestPath, err)
	}
	if m.GatewayBinary == "" || !filepath.IsAbs(m.GatewayBinary) {
		return "", "", fmt.Errorf("approved manifest %s names no absolute gateway_binary", manifestPath)
	}
	if !isHexSHA256(m.GatewaySHA256) {
		return "", "", fmt.Errorf("approved manifest %s has an invalid gateway_sha256", manifestPath)
	}
	if m.BackendBinary == "" || !filepath.IsAbs(m.BackendBinary) || !isHexSHA256(m.BackendSHA256) {
		return "", "", fmt.Errorf("approved manifest %s has an incomplete backend identity", manifestPath)
	}
	if m.PilotRoot == "" || !filepath.IsAbs(m.PilotRoot) {
		return "", "", fmt.Errorf("approved manifest %s has no absolute pilot_root", manifestPath)
	}
	if err := regularExecutable(m.GatewayBinary); err != nil {
		return "", "", fmt.Errorf("approved gateway executable %s %v", m.GatewayBinary, err)
	}
	sum, err := fileSHA256(m.GatewayBinary)
	if err != nil {
		return "", "", fmt.Errorf("approved gateway executable %s unreadable: %v", m.GatewayBinary, err)
	}
	if sum != m.GatewaySHA256 {
		return "", "", fmt.Errorf("approved gateway executable %s is substituted: sha256 %s does not match manifest %s", m.GatewayBinary, sum, m.GatewaySHA256)
	}
	return filepath.Clean(m.GatewayBinary), manifestPath, nil
}

func regularManifestFile(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("is a symlink")
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("is not a regular file")
	}
	return nil
}

// readOperatorConfigManifest returns the manifest path named by an existing
// operator config. A missing config is not an error (fresh installation);
// an existing malformed config fails closed.
func readOperatorConfigManifest(configPath string) (manifestPath, configNote string, exists bool, err error) {
	if configPath == "" {
		return "", "", false, nil
	}
	abs, aerr := filepath.Abs(configPath)
	if aerr != nil {
		return "", "", false, fmt.Errorf("resolve gateway config path %q: %v", configPath, aerr)
	}
	st, lerr := os.Lstat(abs)
	if lerr != nil {
		if os.IsNotExist(lerr) {
			return "", abs, false, nil
		}
		return "", abs, false, fmt.Errorf("inspect gateway config %s: %v", abs, lerr)
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return "", abs, true, fmt.Errorf("gateway config %s is a symlink; refusing", abs)
	}
	if !st.Mode().IsRegular() {
		return "", abs, true, fmt.Errorf("gateway config %s is not a regular file", abs)
	}
	raw, rerr := os.ReadFile(abs)
	if rerr != nil {
		return "", abs, true, fmt.Errorf("gateway config %s unreadable: %v", abs, rerr)
	}
	var cfg gatewayConfigSelection
	if json.Unmarshal(raw, &cfg) != nil {
		return "", abs, true, fmt.Errorf("gateway config %s is not valid JSON", abs)
	}
	return strings.TrimSpace(cfg.Managed.ManifestPath), abs, true, nil
}

// resolveGatewayExecutable is the single trusted resolution path for the
// gateway binary. See the package comment for precedence and refusals.
func resolveGatewayExecutable(exe string, args []string) (string, error) {
	if exe == "" {
		return "", fmt.Errorf("cannot resolve gateway executable: the mpm executable path is empty")
	}
	verb := ""
	if len(args) > 0 {
		verb = args[0]
	}
	sibling := filepath.Join(filepath.Dir(exe), "mpm-gateway")
	siblingErr := regularExecutable(sibling)
	siblingOK := siblingErr == nil

	flags, err := parseGatewayFlagsForVerb(verb, args[1:])
	if err != nil {
		return "", err
	}
	cfgValue, cfgPresent := flags["config"]
	configPath := ""
	defaulted := false
	if cfgPresent {
		configPath = cfgValue
	} else {
		configPath = defaultGatewayConfigPath()
		defaulted = true
	}
	manifestPath, configNote, configExists, err := readOperatorConfigManifest(configPath)
	if err != nil {
		return "", err
	}
	configLabel := configNote
	if configLabel == "" && defaulted {
		configLabel = "the stable per-user gateway config"
	}

	approvedGateway := ""
	if configExists && manifestPath != "" {
		approvedGateway, _, err = loadApprovedGatewayManifest(manifestPath)
		if err != nil {
			return "", err
		}
	}

	adopt := flags["adopt-release"] == "true"
	if adopt {
		if verb != "setup" {
			return "", fmt.Errorf("--adopt-release is valid only with gateway setup")
		}
		if !siblingOK {
			if siblingErr != nil {
				return "", fmt.Errorf("cannot adopt the installed release: %s %v", sibling, siblingErr)
			}
			return "", fmt.Errorf("cannot adopt the installed release: %s is missing", sibling)
		}
		return sibling, nil
	}

	if approvedGateway != "" {
		if siblingOK {
			if filepath.Clean(sibling) == approvedGateway {
				return sibling, nil
			}
			if verb == "stop" {
				// Stop must remain possible for the explicitly approved gateway
				// even after another release was installed but not adopted.
				return approvedGateway, nil
			}
			return "", fmt.Errorf("ambiguous gateway executable: installed release provides %s but approved manifest names %s; refusing to choose. Run `mpm gateway setup --adopt-release` to explicitly adopt the installed release, or restore the approved release", sibling, approvedGateway)
		}
		return approvedGateway, nil
	}

	if siblingOK {
		return sibling, nil
	}
	if configExists && manifestPath == "" {
		return "", fmt.Errorf("no approved gateway executable: %s is missing and %s names no managed.manifest_path; install a combined release containing mpm-gateway or run `mpm gateway setup` against an approved release", sibling, configLabel)
	}
	if siblingErr != nil {
		return "", fmt.Errorf("no approved gateway executable: %s %v%s; install a combined release containing mpm-gateway or run `mpm gateway setup` against an approved release", sibling, siblingErr, configDetail(configExists, configLabel))
	}
	return "", fmt.Errorf("no approved gateway executable: %s is missing%s; install a combined release containing mpm-gateway or run `mpm gateway setup` against an approved release", sibling, configDetail(configExists, configLabel))
}

func configDetail(exists bool, label string) string {
	if exists {
		return fmt.Sprintf(" (%s has no approved manifest)", label)
	}
	return fmt.Sprintf(" (no approved config at %s)", label)
}
