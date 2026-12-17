package main

import (
	"os"
	"path/filepath"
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

func TestGatewayContractSurface(t *testing.T) {
	// Keep the delegated verb set aligned with the recorded sibling contract.
	want := []string{"setup", "config", "doctor", "start", "stop", "restart", "status", "logs"}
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
