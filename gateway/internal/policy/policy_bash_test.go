package policy

import (
	"strings"
	"testing"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
)

func remoteBashPolicyConfig() *config.Config {
	c := correspondenceConfig()
	c.RemoteBash = &config.RemoteBash{
		Identity:           config.RemoteBashIdentity{Name: "mpm-remote-bash", UID: 4242, GID: 4242},
		ApprovedWorkspaces: []config.RemoteBashWorkspace{{Name: "mpm", Path: "/workspaces/mpm"}},
	}
	return c
}

func TestRemoteBashRunFixedIdentityAndApprovedWorkspace(t *testing.T) {
	cfg := remoteBashPolicyConfig()
	call, err := ValidateAndTranslate("omega_bash_run", map[string]interface{}{
		"workspace": "mpm",
		"command":   "printf '%s\\n' hello\nprintf '%s\\n' world",
	}, cfg)
	if err != nil {
		t.Fatalf("valid remote bash call refused: %v", err)
	}
	if call.Tool != "mpm_remote_bash" || call.Action != "run" {
		t.Fatalf("unexpected backend call: %+v", call)
	}
	if call.Params["workspace"] != "mpm" || call.Params["project_id"] != cfg.Identity.ProjectID {
		t.Fatalf("workspace/project params drifted: %+v", call.Params)
	}
	if !strings.Contains(call.Params["command"].(string), "hello") {
		t.Fatalf("command lost: %+v", call.Params)
	}
}

func TestRemoteBashRunRefusals(t *testing.T) {
	cfg := remoteBashPolicyConfig()
	base := func() map[string]interface{} {
		return map[string]interface{}{"workspace": "mpm", "command": "echo ok"}
	}
	cases := []struct {
		name string
		args map[string]interface{}
	}{
		{"missing workspace", map[string]interface{}{"command": "echo ok"}},
		{"missing command", map[string]interface{}{"workspace": "mpm"}},
		{"empty command", map[string]interface{}{"workspace": "mpm", "command": "   "}},
		{"non-string command", map[string]interface{}{"workspace": "mpm", "command": 42}},
		{"path workspace", map[string]interface{}{"workspace": "/workspaces/mpm", "command": "echo ok"}},
		{"traversal workspace", map[string]interface{}{"workspace": "../mpm", "command": "echo ok"}},
		{"unapproved workspace", map[string]interface{}{"workspace": "other", "command": "echo ok"}},
		{"control command", map[string]interface{}{"workspace": "mpm", "command": "echo\x00ok"}},
		{"oversized command", map[string]interface{}{"workspace": "mpm", "command": strings.Repeat("x", maxRemoteBashCommandBytes+1)}},
		{"unknown field", func() map[string]interface{} { a := base(); a["extra"] = "x"; return a }()},
	}
	for _, k := range []string{
		"project_id", "sender", "address", "owner", "identity", "uid", "gid",
		"enabled", "enable", "disable", "policy", "permissions", "limits", "limit",
		"timeout", "timeout_seconds", "max_output", "max_output_bytes",
		"path", "workspace_path", "approved_workspaces",
	} {
		args := base()
		args[k] = "override"
		cases = append(cases, struct {
			name string
			args map[string]interface{}
		}{"override " + k, args})
	}
	for _, tc := range cases {
		if _, err := ValidateAndTranslate("omega_bash_run", tc.args, cfg); err == nil {
			t.Errorf("%s: expected refusal, got acceptance", tc.name)
		}
	}

	drifted := remoteBashPolicyConfig()
	drifted.Identity.AgentID = "alpha"
	if _, err := ValidateAndTranslate("omega_bash_run", base(), drifted); err == nil {
		t.Fatal("remote bash accepted under drifted identity")
	}
	unconfigured := remoteBashPolicyConfig()
	unconfigured.RemoteBash = nil
	if _, err := ValidateAndTranslate("omega_bash_run", base(), unconfigured); err == nil {
		t.Fatal("remote bash accepted with no operator policy")
	}
}
