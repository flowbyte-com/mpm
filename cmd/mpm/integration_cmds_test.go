package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runIntegrationCLI executes the freshly-built mpm binary against a
// disposable HOME whose canonical mpm-mcp path exists, so the emitted
// snippet resolves deterministically.
func runIntegrationCLI(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	return runIntegrationCLIWithEnv(t, nil, args...)
}

func runIntegrationCLIWithEnv(t *testing.T, extraEnv []string, args ...string) (string, string, error) {
	t.Helper()
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	home := t.TempDir()
	mcpPath := filepath.Join(home, ".mpm", "bin", "mpm-mcp")
	if err := os.MkdirAll(filepath.Dir(mcpPath), 0o700); err != nil {
		t.Fatalf("mkdir mcp dir: %v", err)
	}
	if err := os.WriteFile(mcpPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write fake mcp binary: %v", err)
	}
	cmd := exec.Command(mpmBin, args...)
	cmd.Env = append([]string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"MPM_SCHEDULER_DISABLED=1",
	}, extraEnv...)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func decodeJSONObject(t *testing.T, stdout, stderr string, err error) map[string]interface{} {
	t.Helper()
	if err != nil {
		t.Fatalf("command failed: %v\nstdout=%s\nstderr=%s", err, stdout, stderr)
	}
	var out map[string]interface{}
	if jerr := json.Unmarshal([]byte(stdout), &out); jerr != nil {
		t.Fatalf("stdout is not JSON: %v\nstdout=%s\nstderr=%s", jerr, stdout, stderr)
	}
	return out
}

func TestIntegrationExportMcp_DocumentedInvocations(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"default", []string{"integration", "export-mcp"}},
		{"framework claude-code", []string{"integration", "export-mcp", "--framework", "claude-code"}},
		{"framework claude-code json", []string{"integration", "export-mcp", "--framework", "claude-code", "--json"}},
		{"json only", []string{"integration", "export-mcp", "--json"}},
		{"framework hermes", []string{"integration", "export-mcp", "--framework", "hermes"}},
		{"framework opencl", []string{"integration", "export-mcp", "--framework", "opencl"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr, err := runIntegrationCLI(t, tc.args...)
			out := decodeJSONObject(t, stdout, stderr, err)

			var server map[string]interface{}
			switch tc.name {
			case "framework hermes":
				servers, _ := out["mcp_servers"].(map[string]interface{})
				server, _ = servers["mpm"].(map[string]interface{})
			case "framework opencl":
				server = out
			default:
				servers, _ := out["mcpServers"].(map[string]interface{})
				server, _ = servers["mpm"].(map[string]interface{})
			}
			if server == nil {
				t.Fatalf("emitted config missing mpm server: %s", stdout)
			}
			command, _ := server["command"].(string)
			if !strings.HasSuffix(command, filepath.Join(".mpm", "bin", "mpm-mcp")) {
				t.Fatalf("command = %q, want canonical installed mpm-mcp path", command)
			}
			if tc.name == "framework hermes" {
				envMap, _ := server["env"].(map[string]interface{})
				for key, want := range map[string]string{
					"MPM_PROVENANCE_FRAMEWORK": "hermes",
					"MPM_AGENT_ID":             "hermes",
					"MPM_AGENT_ADDRESS":        "hermes",
				} {
					if envMap[key] != want {
						t.Fatalf("hermes env[%s] = %v, want %q", key, envMap[key], want)
					}
				}
				if _, hasProject := envMap["MPM_AGENT_PROJECT"]; hasProject {
					t.Fatalf("unset MPM_AGENT_PROJECT must not be emitted: %v", envMap)
				}
			}
		})
	}
}

func TestIntegrationExportMcp_HermesEmitsOptionalAgentProject(t *testing.T) {
	stdout, stderr, err := runIntegrationCLIWithEnv(
		t,
		[]string{"MPM_AGENT_PROJECT=cpj-0102030405060708"},
		"integration", "export-mcp", "--framework", "hermes",
	)
	out := decodeJSONObject(t, stdout, stderr, err)
	servers, _ := out["mcp_servers"].(map[string]interface{})
	server, _ := servers["mpm"].(map[string]interface{})
	envMap, _ := server["env"].(map[string]interface{})
	if envMap["MPM_AGENT_PROJECT"] != "cpj-0102030405060708" {
		t.Fatalf("MPM_AGENT_PROJECT = %v, want explicit project assertion", envMap["MPM_AGENT_PROJECT"])
	}
	if envMap["MPM_AGENT_ID"] != "hermes" || envMap["MPM_AGENT_ADDRESS"] != "hermes" {
		t.Fatalf("identity env missing: %v", envMap)
	}
}

func TestIntegrationExportMcp_UnknownFrameworkRefused(t *testing.T) {
	stdout, stderr, err := runIntegrationCLI(t, "integration", "export-mcp", "--framework", "bogus")
	if err == nil {
		t.Fatalf("unknown framework must fail\nstdout=%s\nstderr=%s", stdout, stderr)
	}
	if !strings.Contains(stdout+stderr, "unknown framework") {
		t.Fatalf("expected unknown-framework error\nstdout=%s\nstderr=%s", stdout, stderr)
	}
}
