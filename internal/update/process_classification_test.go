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

func TestF16_SplitCmdlineHandlesRewrittenTitles(t *testing.T) {
	// Electron rewrites /proc/pid/cmdline to one space-separated
	// string; the classifier must still see --type= and the role
	// tokens.
	parts := splitCmdline([]byte("/opt/OpenCode/ai.opencode --type=zygote --no-zygote-sandbox\x00"))
	if !isElectronHelper(parts) {
		t.Fatalf("rewritten title hid the Electron role: %q", parts)
	}
	serve := splitCmdline([]byte("opencode-cli serve --service\x00"))
	if !isOpenCodeServerCLI("opencode-cli", serve) {
		t.Fatalf("rewritten title hid the server role: %q", serve)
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
		// Plausible host evidence exists, but /proc/<pid>/exe is unreadable:
		// report it compactly as unknown rather than dropping or listing per PID.
		if err := os.WriteFile(filepath.Join(root, "105", "comm"), []byte("ai.opencode\n"), 0644); err != nil {
			t.Fatal(err)
		}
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
	if strings.Contains(text, "pid 105") {
		t.Fatalf("unknown evidence must be summarized, not listed per PID:\n%s", text)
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
		{"shell mentioning host", "bash", []string{"bash", "-c", "/home/v/.opencode/bin/opencode run"}, false},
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

func TestF16_DesktopAndServerHostForms(t *testing.T) {
	cases := []struct {
		name  string
		exe   string
		argv  []string
		agent bool
	}{
		{"desktop host", "ai.opencode", []string{"/opt/OpenCode/ai.opencode"}, true},
		{"desktop zygote helper", "ai.opencode", []string{"/opt/OpenCode/ai.opencode", "--type=zygote"}, false},
		{"desktop renderer helper", "ai.opencode", []string{"/opt/OpenCode/ai.opencode", "--type=renderer"}, false},
		{"desktop gpu helper", "ai.opencode", []string{"/opt/OpenCode/ai.opencode", "--type=gpu-process"}, false},
		{"server cli", "opencode-cli", []string{"opencode-cli", "serve", "--service"}, true},
		{"cli help is not a host", "opencode-cli", []string{"opencode-cli", "--help"}, false},
		{"pty helper", "opencode-pty", []string{"opencode-pty"}, false},
		{"crash handler", "chrome_crashpad_handler", []string{"chrome_crashpad_handler", "/opt/OpenCode/ai.opencode"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isAgentSession(tc.exe, tc.argv); got != tc.agent {
				t.Fatalf("isAgentSession(%q, %v) = %v, want %v", tc.exe, tc.argv, got, tc.agent)
			}
		})
	}
}

func TestF16_ScaleFixtureDoesNotFloodUnreadableDetails(t *testing.T) {
	const irrelevant = 200
	rep := withFakeProcessTree(t, func(root, dataRoot string) {
		for i := 1000; i < 1000+irrelevant; i++ {
			dir := filepath.Join(root, itoa(i))
			if err := os.MkdirAll(dir, 0755); err != nil {
				t.Fatal(err)
			}
			// Kernel threads have no exe and an irrelevant comm.
			if err := os.WriteFile(filepath.Join(dir, "comm"), []byte("kworker/1:0\n"), 0644); err != nil {
				t.Fatal(err)
			}
		}
		writeFakeProcess(t, root, 101, "/opt/OpenCode/ai.opencode", "/opt/OpenCode/ai.opencode")
		writeFakeProcess(t, root, 102, "/opt/OpenCode/ai.opencode", "/opt/OpenCode/ai.opencode", "--type=renderer")
		writeFakeProcess(t, root, 103, "/home/v/.config/ai.opencode.desktop/cli/2.4.4-x64/opencode-cli", "opencode-cli", "serve", "--service")
		writeFakeProcess(t, root, 100, filepath.Join(dataRoot, "releases", "rev-old", "bin", "mpm"), "mpm", "scheduler")
	})
	if rep.UnknownCount != 0 || len(rep.Unknown) != 0 {
		t.Fatalf("irreachable kernel threads must be skipped, got count=%d list=%#v", rep.UnknownCount, rep.Unknown)
	}
	if len(rep.OpenCodeSessions) != 2 || rep.OpenCodeSessions[0].PID != 101 || rep.OpenCodeSessions[1].PID != 103 {
		t.Fatalf("desktop host/server missing or helper overreported: %#v", rep.OpenCodeSessions)
	}
	if len(rep.Stale) != 1 {
		t.Fatalf("stale MPM process missing: %#v", rep.Stale)
	}
	text := FormatStaleReport(rep)
	if strings.Contains(text, "unreadable evidence") {
		t.Fatalf("scale fixture must not flood unreadable details:\n%s", text)
	}
	for _, want := range []string{"ai.opencode", "STALE", "OpenCode host process"} {
		if !strings.Contains(text, want) {
			t.Fatalf("actionable information missing (%q):\n%s", want, text)
		}
	}
}

func TestF16_UnreadableNodeHostIsPreservedAsUnknown(t *testing.T) {
	rep := withFakeProcessTree(t, func(root, dataRoot string) {
		// The demonstrated case: /proc/<pid>/exe is unreadable, comm is
		// `node`, and the readable command line names the host. Dropping
		// it would convert relevant inaccessible evidence into absence.
		writeFakeProcess(t, root, 201, "", "node", "/opt/opencode/bin/opencode", "run")
		if err := os.WriteFile(filepath.Join(root, "201", "comm"), []byte("node\n"), 0644); err != nil {
			t.Fatal(err)
		}
	})
	if rep.UnknownCount != 1 || len(rep.Unknown) != 1 || rep.Unknown[0].PID != 201 {
		t.Fatalf("relevant unreadable host must be one compact unknown: count=%d %#v", rep.UnknownCount, rep.Unknown)
	}
	text := FormatStaleReport(rep)
	if !strings.Contains(text, "1 process(es) had unreadable evidence") {
		t.Fatalf("human report lost the uncertainty summary:\n%s", text)
	}
	jsonReport := BuildStatusReport(Status{Stale: rep}, "/tmp/ws")
	if jsonReport.UnknownEvidence != 1 || len(jsonReport.Processes) != 0 {
		t.Fatalf("JSON report must summarize unknown evidence, not list it: %#v", jsonReport)
	}
}

func TestF16_IrrelevantUnreadableEvidenceStaysCompact(t *testing.T) {
	rep := withFakeProcessTree(t, func(root, dataRoot string) {
		for i := 300; i < 340; i++ {
			writeFakeProcess(t, root, i, "", "/usr/bin/unrelated", "--flag")
			if err := os.WriteFile(filepath.Join(root, itoa(i), "comm"), []byte("unrelated\n"), 0644); err != nil {
				t.Fatal(err)
			}
		}
	})
	if rep.UnknownCount != 0 {
		t.Fatalf("irrelevant unreadable processes became unknown: %d", rep.UnknownCount)
	}
	text := FormatStaleReport(rep)
	if strings.Contains(text, "unreadable evidence") {
		t.Fatalf("irrelevant inaccessible processes restored per-process noise:\n%s", text)
	}
}

func TestF16_GenericOpencodeElectronHelperIsExcluded(t *testing.T) {
	cases := []struct {
		name string
		exe  string
		argv []string
		want bool
	}{
		{"opencode renderer", "opencode", []string{"opencode", "--type=renderer"}, false},
		{"opencode gpu", "opencode", []string{"opencode", "--type=gpu-process"}, false},
		{"opencode host", "opencode", []string{"opencode", "serve"}, true},
		{"ai.opencode renderer", "ai.opencode", []string{"ai.opencode", "--type=renderer"}, false},
		{"opencode-cli service", "opencode-cli", []string{"opencode-cli", "serve", "--service"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isAgentSession(tc.exe, tc.argv); got != tc.want {
				t.Fatalf("isAgentSession(%q, %v) = %v, want %v", tc.exe, tc.argv, got, tc.want)
			}
		})
	}
}
