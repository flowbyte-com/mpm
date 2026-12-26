package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func gatewayTestBundle(t *testing.T, script string) (string, string) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir := t.TempDir()
	exe := filepath.Join(dir, "mpm")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if script != "" {
		p := filepath.Join(dir, "mpm-gateway")
		if err := os.WriteFile(p, []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return exe, filepath.Join(dir, "argv.txt")
}

const gatewayRecorder = "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$MPM_TEST_RECORD\"\nexit 0\n"

func TestGatewayAdoptReleaseBoolFlagParsingAndConflicts(t *testing.T) {
	exe, record := gatewayTestBundle(t, gatewayRecorder)
	t.Setenv("MPM_TEST_RECORD", record)

	accepted := [][]string{
		{"setup", "--adopt-release"},
		{"setup", "--adopt-release=true"},
		{"setup", "--adopt-release=1"},
		{"setup", "-adopt-release"},
		{"setup", "--adopt-release=false"},
		{"setup", "--adopt-release", "--adopt-release=true"},
		{"setup", "--adopt-release=false", "--adopt-release=0"},
	}
	for _, args := range accepted {
		if err := validateGatewayArgs("setup", args[1:]); err != nil {
			t.Fatalf("valid gateway flags %v refused: %v", args, err)
		}
	}
	conflicting := [][]string{
		{"setup", "--adopt-release", "--adopt-release=false"},
		{"setup", "--adopt-release=false", "--adopt-release"},
		{"setup", "--adopt-release=1", "--adopt-release=0"},
		{"setup", "-adopt-release", "--adopt-release=false"},
	}
	for _, args := range conflicting {
		err := validateGatewayArgs("setup", args[1:])
		if err == nil || !strings.Contains(err.Error(), "conflicting duplicate flag --adopt-release") {
			t.Fatalf("conflicting adoption flags %v not refused consistently: %v", args, err)
		}
		if code := gatewayCommand(exe, args); code == 0 {
			t.Fatalf("gatewayCommand accepted conflicting adoption flags %v", args)
		}
		if _, err := os.Stat(record); !os.IsNotExist(err) {
			t.Fatalf("conflicting adoption flags %v launched the gateway sibling", args)
		}
	}
	for _, args := range [][]string{
		{"setup", "--adopt-release=maybe"},
		{"setup", "--adopt-release="},
		{"setup", "--adopt-release", "false"},
	} {
		if code := gatewayCommand(exe, args); code == 0 {
			t.Fatalf("invalid adoption flag form %v accepted", args)
		}
		if _, err := os.Stat(record); !os.IsNotExist(err) {
			t.Fatalf("invalid adoption flag form %v launched sibling", args)
		}
	}
}

func TestGatewayHelpDoesNotLaunchSibling(t *testing.T) {
	exe, record := gatewayTestBundle(t, gatewayRecorder)
	for _, args := range [][]string{{}, {"help"}, {"--help"}} {
		if code := gatewayCommand(exe, args); code != 0 {
			t.Fatalf("help %v returned %d", args, code)
		}
	}
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Fatal("help launched the sibling binary")
	}
}

func TestGatewayDelegatesVerbsAndFlags(t *testing.T) {
	exe, record := gatewayTestBundle(t, gatewayRecorder)
	t.Setenv("MPM_TEST_RECORD", record)
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"status", "--config", "/x/gateway.json"}, "status\n--config\n/x/gateway.json\n"},
		{[]string{"config", "--config=/x/gateway.json", "--json"}, "config\n--config=/x/gateway.json\n--json\n"},
		{[]string{"logs", "--config", "/x/gateway.json", "--limit", "20"}, "logs\n--config\n/x/gateway.json\n--limit\n20\n"},
		{[]string{"setup", "--config", "/x/gateway.json", "--credential-ref", "file:/x/key"}, "setup\n--config\n/x/gateway.json\n--credential-ref\nfile:/x/key\n"},
		// The gateway sibling resolves its own default when --config is absent.
		{[]string{"setup"}, "setup\n"},
		{[]string{"doctor"}, "doctor\n"},
		{[]string{"start"}, "start\n"},
		{[]string{"status", "--json"}, "status\n--json\n"},
		{[]string{"stop"}, "stop\n"},
		{[]string{"setup", "--tunnel-id", "tunnel_0123456789abcdef0123456789abcdef", "--mode", "synthetic_pilot"}, "setup\n--tunnel-id\ntunnel_0123456789abcdef0123456789abcdef\n--mode\nsynthetic_pilot\n"},
		{[]string{"setup", "--adopt-from", "/x/gateway.json"}, "setup\n--adopt-from\n/x/gateway.json\n"},
		{[]string{"setup", "--allowed-recipients", "charlie,bravo"}, "setup\n--allowed-recipients\ncharlie,bravo\n"},
		{[]string{"setup", "--adopt-release"}, "setup\n--adopt-release\n"},
	}
	for _, c := range cases {
		if code := gatewayCommand(exe, c.args); code != 0 {
			t.Fatalf("%v returned %d", c.args, code)
		}
		got, err := os.ReadFile(record)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != c.want {
			t.Fatalf("%v: argv %q want %q", c.args, string(got), c.want)
		}
		_ = os.Remove(record)
	}
}

func TestGatewayRefusesUnsupportedInput(t *testing.T) {
	exe, record := gatewayTestBundle(t, gatewayRecorder)
	t.Setenv("MPM_TEST_RECORD", record)
	bad := [][]string{
		{"serve", "--config", "/x"},
		{"_tunnel-run", "--config", "/x"},
		{"_tunnel-mcp", "--config", "/x"},
		{"unknown", "--config", "/x"},
		{"status", "--config", "/x", "--bogus"},
		{"status", "--config", "/x", "positional"},
	}
	for _, args := range bad {
		if code := gatewayCommand(exe, args); code == 0 {
			t.Fatalf("accepted unsupported gateway input %v", args)
		}
		if _, err := os.Stat(record); !os.IsNotExist(err) {
			t.Fatalf("unsupported input %v launched sibling", args)
		}
		_ = os.Remove(record)
	}
}

func TestGatewaySiblingMissingFailsClosed(t *testing.T) {
	exe, _ := gatewayTestBundle(t, "")
	if code := gatewayCommand(exe, []string{"status", "--config", "/x"}); code == 0 {
		t.Fatal("missing mpm-gateway sibling reported success")
	}
}

func TestGatewayRemoteBashDelegationSurface(t *testing.T) {
	for _, args := range [][]string{
		{"on"}, {"off"}, {"mode", "sandbox"}, {"mode", "home", "--json"}, {"status", "--json"}, {"history", "--limit", "5"},
		{"--config", "/x", "status", "--json"}, {"help"},
		{"provision", "--config", "/x/gateway.json", "--allowed-uid", "1000", "--allowed-gid", "1000", "--json"},
		{"refresh", "--config", "/x/gateway.json"},
	} {
		if err := validateGatewayArgs("remote-bash", args); err != nil {
			t.Errorf("valid remote-bash args %v refused: %v", args, err)
		}
	}
	for _, args := range [][]string{
		{"enable"}, {"on", "extra"}, {"mode"}, {"mode", "root"}, {"mode", "home", "extra"}, {"on", "--bogus"}, {"--config"},
	} {
		if err := validateGatewayArgs("remote-bash", args); err == nil {
			t.Errorf("invalid remote-bash args %v accepted", args)
		}
	}
	// Other gateway verbs keep the strict no-positional contract.
	if err := validateGatewayArgs("status", []string{"positional"}); err == nil {
		t.Fatal("positional accepted for status")
	}
}

func TestGatewayContractSurface(t *testing.T) {
	// Keep the delegated verb set aligned with the recorded sibling contract.
	want := []string{"setup", "config", "doctor", "start", "stop", "restart", "status", "logs", "remote-bash"}
	if len(gatewayVerbs) != len(want) {
		t.Fatalf("gateway verbs = %d, want %d", len(gatewayVerbs), len(want))
	}
	for _, verb := range want {
		if !gatewayVerbs[verb] {
			t.Fatalf("missing verb %s", verb)
		}
	}
	if !gatewayFlags["config"] {
		t.Fatal("config flag must be part of the delegated contract")
	}
	if !gatewayFlags["adopt-from"] || !gatewayFlags["allowed-recipients"] {
		t.Fatal("guided setup flags must be delegated")
	}
	for _, flag := range []string{"allowed-uid", "allowed-gid"} {
		if !gatewayFlags[flag] {
			t.Fatalf("helper provisioning flag %q must be delegated", flag)
		}
	}
	for _, verb := range want {
		if err := validateGatewayArgs(verb, nil); err != nil {
			t.Fatalf("%s without --config must be delegated: %v", verb, err)
		}
	}
}

func TestGatewayPreservesSiblingExitCodeWithoutConfig(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir := t.TempDir()
	exe := filepath.Join(dir, "mpm")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "mpm-gateway"), []byte("#!/bin/sh\nexit 7\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if code := gatewayCommand(exe, []string{"status"}); code != 7 {
		t.Fatalf("exit code = %d, want sibling's 7", code)
	}
}

func TestRootProvisioningEntrypointRequiresTrustedNonWritableRelease(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "mpm")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := validateRootProvisioningEntrypoint(exe, 0, os.Getuid()); err != nil {
		t.Fatalf("trusted fixture entrypoint refused: %v", err)
	}
	otherUID := os.Getuid() + 1
	if otherUID == 65534 {
		otherUID++
	}
	if err := validateRootProvisioningEntrypoint(exe, 0, otherUID); err == nil ||
		!strings.Contains(err.Error(), "not trusted") {
		t.Fatalf("untrusted entrypoint accepted for root provisioning: %v", err)
	}
	if err := os.Chmod(exe, 0777); err != nil {
		t.Fatal(err)
	}
	if err := validateRootProvisioningEntrypoint(exe, 0, os.Getuid()); err == nil ||
		!strings.Contains(err.Error(), "writable mode") {
		t.Fatalf("writable entrypoint accepted for root provisioning: %v", err)
	}
	if err := validateRootProvisioningEntrypoint(exe, 1000, os.Getuid()); err != nil {
		t.Fatalf("non-root entrypoint check should be inert: %v", err)
	}
}

func TestGatewayRefusesElevatedProvisioningFromUntrustedEntrypoint(t *testing.T) {
	exe, record := gatewayTestBundle(t, gatewayRecorder)
	t.Setenv("MPM_TEST_RECORD", record)
	old := gatewayEffectiveUID
	gatewayEffectiveUID = func() int { return 0 }
	defer func() { gatewayEffectiveUID = old }()
	for _, args := range [][]string{
		{"remote-bash", "provision", "--config", "/x/gateway.json"},
		{"remote-bash", "mode", "home", "--config", "/x/gateway.json"},
		{"remote-bash", "on", "--config", "/x/gateway.json"},
	} {
		code := gatewayCommand(exe, args)
		if code == 0 {
			t.Fatalf("root privileged command %v from an untrusted user-writable entrypoint was accepted", args)
		}
		if _, err := os.Stat(record); !os.IsNotExist(err) {
			t.Fatalf("untrusted elevated command %v launched the gateway sibling", args)
		}
	}
}
