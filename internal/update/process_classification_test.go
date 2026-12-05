// process_classification_test.go — AR-001C F16 deterministic fixtures.
//
// The original audit found chrome_crashpad_handler, opencode-pty and the
// updater itself reported as "OpenCode sessions". These fixtures use a fake
// /proc tree so classification is reproducible without touching real host
// processes.
package update

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFakeProcess(t *testing.T, root string, pid int, exeTarget string, argv ...string) {
	t.Helper()
	dir := filepath.Join(root, itoa(pid))
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if exeTarget != "" {
		if err := os.Symlink(exeTarget, filepath.Join(dir, "exe")); err != nil {
			t.Fatal(err)
		}
	}
	parts := append([]string{}, argv...)
	raw := strings.Join(parts, "\x00") + "\x00"
	if err := os.WriteFile(filepath.Join(dir, "cmdline"), []byte(raw), 0644); err != nil {
		t.Fatal(err)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func withFakeProcessTree(t *testing.T, setup func(root, dataRoot string)) StaleReport {
	t.Helper()
	old := procFSRoot
	root := t.TempDir()
	procFSRoot = root
	t.Cleanup(func() { procFSRoot = old })

	dataRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataRoot, "releases", "rev-current", "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dataRoot, "releases", "rev-old", "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("releases/rev-current", filepath.Join(dataRoot, "current")); err != nil {
		t.Fatal(err)
	}
	if setup != nil {
		setup(root, dataRoot)
	}
	rep, err := ScanLiveProcesses(dataRoot)
	if err != nil {
		t.Fatalf("ScanLiveProcesses: %v", err)
	}
	return rep
}

func TestF16_OpenCodeHostClassificationWithFixtures(t *testing.T) {
	rep := withFakeProcessTree(t, func(root, dataRoot string) {
		writeFakeProcess(t, root, 100, filepath.Join(dataRoot, "releases", "rev-old", "bin", "mpm"), "mpm", "scheduler")
		writeFakeProcess(t, root, 101, "/usr/bin/opencode", "opencode", "serve")
		writeFakeProcess(t, root, 102, "/usr/bin/chrome_crashpad_handler", "chrome_crashpad_handler", "--user-data-dir=/home/v/.opencode")
		writeFakeProcess(t, root, 103, "/usr/bin/opencode-pty", "opencode-pty", "--helper")
		writeFakeProcess(t, root, 104, "/usr/bin/mpm-update", "mpm-update", "--status")
		writeFakeProcess(t, root, 105, "", "")
		writeFakeProcess(t, root, 106, filepath.Join(dataRoot, "releases", "rev-current", "bin", "mpm"), "mpm", "scheduler")
	})

	if len(rep.OpenCodeSessions) != 1 || rep.OpenCodeSessions[0].PID != 101 {
		t.Fatalf("want exactly the real host pid 101, got %#v", rep.OpenCodeSessions)
	}
	if len(rep.Stale) != 1 || rep.Stale[0].PID != 100 {
		t.Fatalf("want stale MPM pid 100, got %#v", rep.Stale)
	}
	if len(rep.Unknown) != 1 || rep.Unknown[0].PID != 105 {
		t.Fatalf("want unreadable pid 105 reported as unknown, got %#v", rep.Unknown)
	}
	for _, p := range rep.Processes {
		switch p.PID {
		case 102, 103, 104:
			if p.OpenCode {
				t.Fatalf("helper pid %d was misreported as an OpenCode session", p.PID)
			}
		}
	}
	text := FormatStaleReport(rep)
	for _, want := range []string{"OpenCode host process", "unreadable evidence", "STALE"} {
		if !strings.Contains(text, want) {
			t.Fatalf("report missing %q:\n%s", want, text)
		}
	}
}

func TestF16_isAgentSessionRejectsHelpersAndPathMentions(t *testing.T) {
	caseTests := []struct {
		name  string
		exe   string
		argv  []string
		agent bool
	}{
		{"host binary", "opencode", []string{"opencode", "serve"}, true},
		{"host path in argv", "node", []string{"node", "/home/v/.opencode/bin/opencode", "run"}, true},
		{"crash handler", "chrome_crashpad_handler", []string{"chrome_crashpad_handler", "/home/v/.opencode/bin/opencode"}, false},
		{"pty helper", "opencode-pty", []string{"opencode-pty"}, false},
		{"updater", "mpm-update", []string{"mpm-update", "--status"}, false},
		{"mpm binary", "mpm", []string{"mpm", "call"}, false},
		{"unrelated", "firefox", []string{"firefox", "https://opencode.ai"}, false},
	}
	for _, tc := range caseTests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isAgentSession(tc.exe, tc.argv); got != tc.agent {
				t.Fatalf("isAgentSession(%q, %v) = %v, want %v", tc.exe, tc.argv, got, tc.agent)
			}
		})
	}
}

func TestF16_NoHostRunningIsNotAReadinessClaim(t *testing.T) {
	rep := withFakeProcessTree(t, func(root, dataRoot string) {
		writeFakeProcess(t, root, 100, filepath.Join(dataRoot, "releases", "rev-old", "bin", "mpm"), "mpm", "scheduler")
	})
	if len(rep.OpenCodeSessions) != 0 {
		t.Fatalf("no host process exists, got %#v", rep.OpenCodeSessions)
	}
	if len(rep.Stale) != 1 {
		t.Fatalf("expected stale MPM process only, got %#v", rep.Stale)
	}
	text := FormatStaleReport(rep)
	if strings.Contains(text, "OpenCode session(s) detected") {
		t.Fatalf("must not report a session when none exists:\n%s", text)
	}
}
