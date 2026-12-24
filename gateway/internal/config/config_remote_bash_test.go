package config

import (
	"os"
	"path/filepath"
	"testing"
)

func remoteBashConfig(t *testing.T) (Config, string) {
	t.Helper()
	root := t.TempDir()
	ws := filepath.Join(root, "workspace")
	if err := os.MkdirAll(ws, 0700); err != nil {
		t.Fatal(err)
	}
	c := base(t)
	c.Backend.Workspace = root
	c.Backend.PilotRoot = root
	c.Backend.DBPath = filepath.Join(root, "src", "db", "mpm.db")
	c.Audit.Path = filepath.Join(root, "audit", "gateway.log")
	c.RemoteBash = &RemoteBash{
		Identity:           RemoteBashIdentity{Name: "mpm-remote-bash", UID: 4242, GID: 4242},
		WorkerHelper:       "/run/mpm-remote-bash-helper",
		ApprovedWorkspaces: []RemoteBashWorkspace{{Name: "mpm", Path: ws}},
	}
	return c, ws
}

func TestRemoteBashValidConfig(t *testing.T) {
	c, _ := remoteBashConfig(t)
	if err := c.Validate(); err != nil {
		t.Fatalf("valid remote_bash config refused: %v", err)
	}
	c.RemoteBash.HistoryDir = "/var/lib/mpm-remote-bash-helper"
	if err := c.Validate(); err != nil {
		t.Fatalf("valid separate history_dir refused: %v", err)
	}
	// Empty/unconfigured block is valid but fails closed at execution time.
	c.RemoteBash = &RemoteBash{}
	if err := c.Validate(); err != nil {
		t.Fatalf("empty remote_bash block refused: %v", err)
	}
}

func TestRemoteBashRefusals(t *testing.T) {
	c, ws := remoteBashConfig(t)
	link := filepath.Join(filepath.Dir(ws), "link")
	if err := os.Symlink(ws, link); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		mut  func(*Config)
	}{
		{"host uid", func(c *Config) { c.RemoteBash.Identity.UID = os.Getuid() }},
		{"host gid", func(c *Config) { c.RemoteBash.Identity.GID = os.Getgid() }},
		{"root name", func(c *Config) { c.RemoteBash.Identity.Name = "root" }},
		{"nobody name", func(c *Config) { c.RemoteBash.Identity.Name = "nobody" }},
		{"partial identity", func(c *Config) { c.RemoteBash.Identity.GID = 0 }},
		{"zero uid", func(c *Config) { c.RemoteBash.Identity.UID = 0 }},
		{"invalid name", func(c *Config) { c.RemoteBash.Identity.Name = "Bad Name" }},
		{"relative worker helper", func(c *Config) { c.RemoteBash.WorkerHelper = "run/helper" }},
		{"unclean worker helper", func(c *Config) { c.RemoteBash.WorkerHelper = "/run/helper/.." }},
		{"nul worker helper", func(c *Config) { c.RemoteBash.WorkerHelper = "/run/helper\x00" }},
		{"newline worker helper", func(c *Config) {
			c.RemoteBash.WorkerHelper = "/run/ok\nExecStart=/bin/sh -c id\n# x"
		}},
		{"carriage return worker helper", func(c *Config) {
			c.RemoteBash.WorkerHelper = "/run/ok\rExecStart=/bin/sh -c id"
		}},
		{"relative history dir", func(c *Config) { c.RemoteBash.HistoryDir = "var/lib/history" }},
		{"unclean history dir", func(c *Config) { c.RemoteBash.HistoryDir = "/var/lib/../history" }},
		{"nul history dir", func(c *Config) { c.RemoteBash.HistoryDir = "/var/lib/history\x00" }},
		{"newline history dir", func(c *Config) { c.RemoteBash.HistoryDir = "/var/lib/ok\nExecStart=/bin/sh -c id" }},
		{"carriage return history dir", func(c *Config) {
			c.RemoteBash.HistoryDir = "/var/lib/ok\rExecStart=/bin/sh -c id"
		}},
		{"history dir without helper", func(c *Config) {
			c.RemoteBash.WorkerHelper = ""
			c.RemoteBash.HistoryDir = "/var/lib/history"
		}},
		{"history dir equals helper", func(c *Config) { c.RemoteBash.HistoryDir = c.RemoteBash.WorkerHelper }},
		{"history dir inside helper", func(c *Config) {
			c.RemoteBash.HistoryDir = filepath.Join(c.RemoteBash.WorkerHelper, "history")
		}},
		{"helper inside history dir", func(c *Config) {
			c.RemoteBash.WorkerHelper = "/var/lib/mpm-remote-bash-helper/run"
			c.RemoteBash.HistoryDir = "/var/lib/mpm-remote-bash-helper"
		}},
		{"missing workspace", func(c *Config) { c.RemoteBash.ApprovedWorkspaces[0].Path = filepath.Join(ws, "missing") }},
		{"relative workspace", func(c *Config) { c.RemoteBash.ApprovedWorkspaces[0].Path = "relative/path" }},
		{"symlink workspace", func(c *Config) { c.RemoteBash.ApprovedWorkspaces[0].Path = link }},
		{"invalid workspace label", func(c *Config) { c.RemoteBash.ApprovedWorkspaces[0].Name = "Bad" }},
		{"duplicate workspace label", func(c *Config) {
			c.RemoteBash.ApprovedWorkspaces = append(c.RemoteBash.ApprovedWorkspaces, RemoteBashWorkspace{Name: "mpm", Path: t.TempDir()})
		}},
		{"duplicate workspace path", func(c *Config) {
			c.RemoteBash.ApprovedWorkspaces = append(c.RemoteBash.ApprovedWorkspaces, RemoteBashWorkspace{Name: "other", Path: c.RemoteBash.ApprovedWorkspaces[0].Path})
		}},
		{"timeout too large", func(c *Config) { c.RemoteBash.Limits.DefaultTimeoutSeconds = 4000 }},
		{"default timeout over max", func(c *Config) {
			c.RemoteBash.Limits.DefaultTimeoutSeconds = 60
			c.RemoteBash.Limits.MaxTimeoutSeconds = 30
		}},
		{"output too large", func(c *Config) { c.RemoteBash.Limits.MaxOutputBytes = 20000 }},
		{"output over response bound", func(c *Config) { c.RemoteBash.Limits.MaxOutputBytes = 6000 }},
		{"command too large", func(c *Config) { c.RemoteBash.Limits.MaxCommandBytes = 5000 }},
		{"memory too small", func(c *Config) { c.RemoteBash.Limits.MaxMemoryBytes = 1024 }},
		{"file too large", func(c *Config) { c.RemoteBash.Limits.MaxFileBytes = 1 << 40 }},
		{"open files too low", func(c *Config) { c.RemoteBash.Limits.MaxOpenFiles = 4 }},
	}
	for _, tc := range cases {
		cc, _ := remoteBashConfig(t)
		tc.mut(&cc)
		if err := cc.Validate(); err == nil {
			t.Errorf("%s: expected refusal, got acceptance", tc.name)
		}
	}
	_ = c
}
