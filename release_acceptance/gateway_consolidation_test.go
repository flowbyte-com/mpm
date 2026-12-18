package release_acceptance_test

// gateway_consolidation_test.go — real disposable candidate proof for #315.
//
// This test drives the actual artifacts `make build` produces (mpm,
// mpm-mcp and mpm-gateway) through the trusted launcher's real sealed
// bubblewrap boundary. It proves:
//
//   * the candidate gateway carries the exact compiled backend pin of the
//     same-release mpm-mcp artifact and reports matching source provenance;
//   * a same-release mpm-mcp at bin/mpm-mcp is the gateway's backend identity;
//   * the real gateway -> sealed backend path accepts a fresh check yielding
//     a versioned check:v2 cursor and refuses a legacy unversioned cursor.
//
// Everything lives in a disposable temp release/workspace/config/audit tree;
// no live installation, database, service, credential or gateway config is
// read or modified. When bubblewrap is unavailable the test skips with an
// explicit reason (canonical CI installs bubblewrap before this suite).

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	gatewayOfficialTunnelPin = "6e70d8b256390aa4b7382a5a621eb48450e96606700c43e1afa438539c8dd906"
	gatewayFixtureProjectID  = "cpj-f2fe1ca0fc4475d6"
)

func sha256HexFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func isolatedChildEnv(homeWorkspace string) []string {
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + homeWorkspace,
		"MPM_WORKSPACE=" + homeWorkspace,
		"TMPDIR=/tmp",
		"LANG=C",
	}
	return env
}

func runPinnedCmd(t *testing.T, envHome string, name string, args ...string) (string, string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Env = isolatedChildEnv(envHome)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("%s %v failed: %v\nstdout=%s\nstderr=%s", name, args, err, stdout.String(), stderr.String())
	}
	return stdout.String(), stderr.String()
}

func TestGatewayConsolidationCandidateBackendProvenanceAndCursorBehavior(t *testing.T) {
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bubblewrap unavailable; canonical CI installs it before this suite")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 unavailable for the trusted launcher")
	}
	mpmBin := findReleaseBinary(t, "mpm")
	backendBin := findReleaseBinary(t, "mpm-mcp")
	gatewayBin := findReleaseBinary(t, "mpm-gateway")

	// --- Same-release backend provenance from the compiled gateway pin ---
	versionHome := t.TempDir()
	gwVersionOut, _ := runPinnedCmd(t, versionHome, gatewayBin, "version", "--json")
	var gwVersion struct {
		Version             string `json:"version"`
		Commit              string `json:"commit"`
		ShortCommit         string `json:"short_commit"`
		Dirty               string `json:"dirty"`
		BuildType           string `json:"build_type"`
		PinnedBackendSHA    string `json:"pinned_backend_sha256"`
		PinnedBackendVer    string `json:"pinned_backend_version"`
		PinnedTunnelSHA     string `json:"pinned_tunnel_client_sha256"`
		PinnedTunnelVersion string `json:"pinned_tunnel_client_version"`
	}
	if err := json.Unmarshal([]byte(gwVersionOut), &gwVersion); err != nil {
		t.Fatalf("gateway version --json invalid: %v\n%s", err, gwVersionOut)
	}
	backendSHA := sha256HexFile(t, backendBin)
	if gwVersion.PinnedBackendSHA != backendSHA {
		t.Fatalf("gateway compiled backend pin = %s, want actual same-release mpm-mcp sha256 %s",
			gwVersion.PinnedBackendSHA, backendSHA)
	}
	if gwVersion.PinnedBackendVer == "" {
		t.Fatal("gateway version --json reports no pinned backend version")
	}
	if gwVersion.PinnedTunnelSHA != gatewayOfficialTunnelPin || gwVersion.PinnedTunnelVersion != "0.0.23" {
		t.Fatalf("gateway tunnel-client pin drifted: %s/%s", gwVersion.PinnedTunnelVersion, gwVersion.PinnedTunnelSHA)
	}
	backendVersionOut, _ := runPinnedCmd(t, versionHome, backendBin, "--version")
	backendCommit := ""
	firstBackendLine := ""
	for i, line := range strings.Split(backendVersionOut, "\n") {
		if i == 0 {
			firstBackendLine = strings.TrimSpace(line)
		}
		if strings.HasPrefix(strings.TrimSpace(line), "commit:") {
			backendCommit = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "commit:"))
		}
	}
	if len(backendCommit) != 40 || gwVersion.Commit != backendCommit {
		t.Fatalf("candidate provenance mismatch: gateway commit %q, backend commit %q", gwVersion.Commit, backendCommit)
	}
	if strings.TrimPrefix(firstBackendLine, "MPM ") != gwVersion.PinnedBackendVer {
		t.Fatalf("gateway pinned backend version %q != mpm-mcp reported identity %q",
			gwVersion.PinnedBackendVer, firstBackendLine)
	}
	mpmVersionOut, _ := runPinnedCmd(t, versionHome, mpmBin, "version", "--json")
	var mpmInfo versionInfo
	if err := json.Unmarshal([]byte(mpmVersionOut), &mpmInfo); err != nil {
		t.Fatalf("mpm version --json invalid: %v", err)
	}
	if mpmInfo.Commit != gwVersion.Commit {
		t.Fatalf("gateway/core build provenance mismatch: gateway %q, core %q", gwVersion.Commit, mpmInfo.Commit)
	}
	if len(gwVersion.ShortCommit) != 8 || !strings.HasPrefix(gwVersion.Commit, gwVersion.ShortCommit) {
		t.Fatalf("gateway short_commit = %q, commit = %q", gwVersion.ShortCommit, gwVersion.Commit)
	}
	if gwVersion.BuildType == "" || gwVersion.BuildType != mpmInfo.BuildType {
		t.Fatalf("gateway build_type = %q, core build_type = %q", gwVersion.BuildType, mpmInfo.BuildType)
	}
	wantDirty := "unknown"
	switch mpmInfo.DirtyState {
	case "clean":
		wantDirty = "false"
	case "dirty":
		wantDirty = "true"
	}
	if gwVersion.Dirty != wantDirty {
		t.Fatalf("gateway dirty = %q, core dirty_state = %q", gwVersion.Dirty, mpmInfo.DirtyState)
	}

	// --- Disposable release + synthetic workspace ---
	root := t.TempDir()
	releaseDir := filepath.Join(root, "disposable release with spaces")
	releaseBin := filepath.Join(releaseDir, "bin")
	releaseTrusted := filepath.Join(releaseDir, "trusted")
	workspace := filepath.Join(root, "synthetic workspace with spaces")
	if err := os.MkdirAll(releaseBin, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(releaseTrusted, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workspace, "src", "db"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workspace, "audit"), 0700); err != nil {
		t.Fatal(err)
	}
	copyExecutable := func(src, dst string) string {
		t.Helper()
		raw, err := os.ReadFile(src)
		if err != nil {
			t.Fatalf("read %s: %v", src, err)
		}
		if err := os.WriteFile(dst, raw, 0700); err != nil {
			t.Fatalf("write %s: %v", dst, err)
		}
		sum := sha256.Sum256(raw)
		return hex.EncodeToString(sum[:])
	}
	releaseGateway := filepath.Join(releaseBin, "mpm-gateway")
	releaseBackend := filepath.Join(releaseBin, "mpm-mcp")
	releaseGatewaySHA := copyExecutable(gatewayBin, releaseGateway)
	releaseBackendSHA := copyExecutable(backendBin, releaseBackend)
	if releaseGatewaySHA == "" || releaseBackendSHA != backendSHA {
		t.Fatal("disposable release copy digests mismatch")
	}
	launcherSrc := filepath.Join("..", "gateway", "scripts", "launch-sandbox.py")
	launcherDst := filepath.Join(releaseTrusted, "launch-sandbox.py")
	launcherRaw, err := os.ReadFile(launcherSrc)
	if err != nil {
		t.Fatalf("read launcher %s: %v", launcherSrc, err)
	}
	if err := os.WriteFile(launcherDst, launcherRaw, 0700); err != nil {
		t.Fatal(err)
	}

	// Create the real schema through the built mpm binary, then make the
	// fixture project live in that disposable DB.
	runPinnedCmd(t, workspace, mpmBin, "status")
	dbPath := filepath.Join(workspace, "src", "db", "mpm.db")
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("fresh workspace DB not created at %s: %v", dbPath, err)
	}
	seedProject := "import sqlite3, sys\n" +
		"conn = sqlite3.connect(sys.argv[1])\n" +
		"conn.execute('INSERT INTO projects (id) VALUES (?)', (sys.argv[2],))\n" +
		"conn.commit()\nconn.close()\n"
	runPinnedCmd(t, workspace, "python3", "-c", seedProject, dbPath, gatewayFixtureProjectID)

	manifestPath := filepath.Join(releaseDir, "launch-manifest.json")
	configPath := filepath.Join(releaseDir, "gateway.json")
	manifest := map[string]interface{}{
		"pilot_root":     workspace,
		"gateway_binary": releaseGateway,
		"gateway_sha256": releaseGatewaySHA,
		"backend_binary": releaseBackend,
		"backend_sha256": releaseBackendSHA,
	}
	writeJSONFile := func(path string, value interface{}) {
		t.Helper()
		raw, err := json.MarshalIndent(value, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(raw, '\n'), 0600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	writeJSONFile(manifestPath, manifest)
	config := map[string]interface{}{
		"mode": "synthetic_pilot",
		"backend": map[string]interface{}{
			"binary": releaseBackend, "sha256": releaseBackendSHA,
			"workspace": workspace, "db_path": dbPath,
			"pilot_root": workspace, "session_id": "gw-integration",
			"expose_all_tools": true,
		},
		"identity": map[string]interface{}{
			"agent_id": "omega", "project_id": gatewayFixtureProjectID, "address": "omega",
		},
		"transports": map[string]interface{}{
			"stdio": map[string]interface{}{"enabled": true},
			"http":  map[string]interface{}{"enabled": false},
		},
		"limits": map[string]interface{}{
			"max_query_chars": 300, "default_limit": 10, "max_limit": 25,
			"max_request_bytes": 8192, "max_response_bytes": 32768,
			"backend_timeout_ms": 30000, "max_concurrency": 8,
		},
		"audit":     map[string]interface{}{"path": filepath.Join(workspace, "audit", "gateway.log")},
		"isolation": map[string]interface{}{"backend": "bubblewrap"},
		"correspondence": map[string]interface{}{
			"allowed_recipients": []string{"omega"},
		},
	}
	writeJSONFile(configPath, config)

	// --- Real launcher + gateway + sealed backend MCP path ---
	sess := startGatewayLauncherSession(t, workspace, launcherDst, manifestPath, configPath)
	defer sess.close(t)

	sess.request(t, "initialize", map[string]interface{}{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]interface{}{},
		"clientInfo":      map[string]interface{}{"name": "release-acceptance", "version": "1"},
	})
	sess.notify(t, "notifications/initialized", map[string]interface{}{})

	send := func(i int) string {
		t.Helper()
		text, isErr := sess.callTool(t, "omega_pigeonhole_send", map[string]interface{}{
			"recipient": "omega", "subject": fmt.Sprintf("integration fixture %d", i),
			"body": "fixture body", "idempotency_key": fmt.Sprintf("integration-key-%d", i),
		})
		if isErr {
			t.Fatalf("gateway send %d refused: %s", i, text)
		}
		backendDoc := decodeGatewayBackendJSON(t, text)
		if backendDoc["success"] != true {
			t.Fatalf("gateway send %d backend response: %v", i, backendDoc)
		}
		id, _ := backendDoc["message_id"].(string)
		if !strings.HasPrefix(id, "msg-") {
			t.Fatalf("gateway send %d returned no durable msg id: %v", i, backendDoc)
		}
		return id
	}
	send(1)
	send(2)

	// Fresh check page returns a versioned check:v2 cursor when truncated.
	checkText, isErr := sess.callTool(t, "omega_pigeonhole_check", map[string]interface{}{"limit": 1})
	if isErr {
		t.Fatalf("fresh gateway check refused: %s", checkText)
	}
	checkDoc := decodeGatewayBackendJSON(t, checkText)
	if checkDoc["success"] != true {
		t.Fatalf("fresh gateway check backend response: %v", checkDoc)
	}
	if checkDoc["truncated"] != true {
		t.Fatalf("fixture expected a truncated first page: %v", checkDoc)
	}
	nextCursor, _ := checkDoc["next_cursor"].(string)
	rawCursor, err := base64.RawURLEncoding.DecodeString(nextCursor)
	if err != nil || !strings.HasPrefix(string(rawCursor), "check:v2:") {
		t.Fatalf("gateway delivered non-versioned check cursor %q (decoded=%q, err=%v)", nextCursor, rawCursor, err)
	}

	// The versioned cursor continues pagination through the same real path.
	contText, isErr := sess.callTool(t, "omega_pigeonhole_check", map[string]interface{}{
		"limit": 1, "cursor": nextCursor,
	})
	if isErr {
		t.Fatalf("versioned cursor continuation refused: %s", contText)
	}
	contDoc := decodeGatewayBackendJSON(t, contText)
	if contDoc["success"] != true {
		t.Fatalf("versioned continuation response: %v", contDoc)
	}
	msgs, _ := contDoc["messages"].([]interface{})
	if len(msgs) != 1 {
		t.Fatalf("versioned continuation returned %d messages, want 1", len(msgs))
	}

	// A legacy unversioned cursor (the pre-#314 ascending format) is refused
	// fail-closed by the real backend through the gateway.
	legacy := base64.RawURLEncoding.EncodeToString([]byte("1010:msg-000000000000000a"))
	legacyText, legacyIsErr := sess.callTool(t, "omega_pigeonhole_check", map[string]interface{}{
		"limit": 10, "cursor": legacy,
	})
	if !legacyIsErr {
		t.Fatalf("legacy unversioned check cursor was accepted through the real gateway/backend path: %s", legacyText)
	}
	if !strings.Contains(legacyText, "backend refused") {
		t.Fatalf("legacy cursor refusal did not come from backend envelope: %q", legacyText)
	}

	// Corroborate the gateway refusal against the actual .build/bin/mpm-mcp
	// binary directly: the backend must return pigeonhole_invalid with the
	// #314 restart-from-fresh-check guidance for the legacy cursor shape.
	backendSess := startBackendSession(t, workspace, backendBin, dbPath)
	defer backendSess.close(t)
	backendSess.request(t, "initialize", map[string]interface{}{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]interface{}{},
		"clientInfo":      map[string]interface{}{"name": "release-acceptance-backend", "version": "1"},
	})
	backendSess.notify(t, "notifications/initialized", map[string]interface{}{})
	rawReply, _ := backendSess.callTool(t, "mpm_pigeonhole", map[string]interface{}{
		"action": "check",
		"params": map[string]interface{}{
			"project_id": gatewayFixtureProjectID, "address": "omega",
			"limit": 10, "cursor": legacy,
		},
	})
	var backendRefusal map[string]interface{}
	if err := json.Unmarshal([]byte(rawReply), &backendRefusal); err != nil {
		t.Fatalf("direct backend pigeonhole refusal is not JSON: %v\n%s", err, rawReply)
	}
	if backendRefusal["success"] != false || backendRefusal["reason"] != "pigeonhole_invalid" {
		t.Fatalf("direct backend legacy cursor response = %v", backendRefusal)
	}
	if errMsg, _ := backendRefusal["error"].(string); !strings.Contains(errMsg, "legacy unversioned check cursor") ||
		!strings.Contains(errMsg, "restart from a fresh check") {
		t.Fatalf("direct backend legacy cursor refusal lacks #314 guidance: %q", errMsg)
	}
}

type gatewayLauncherSession struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	scanner *bufio.Scanner
	stderr  bytes.Buffer
	nextID  int64
}

func startMCPSession(t *testing.T, cmd *exec.Cmd, dir string) *gatewayLauncherSession {
	t.Helper()
	cmd.Dir = dir
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	s := &gatewayLauncherSession{cmd: cmd, stdin: stdin}
	cmd.Stderr = &s.stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start MCP subprocess %s: %v", cmd.Path, err)
	}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 4096), 1<<20)
	s.scanner = sc
	return s
}

func startGatewayLauncherSession(t *testing.T, workspace, launcher, manifest, config string) *gatewayLauncherSession {
	t.Helper()
	cmd := exec.Command("python3", launcher, "--manifest", manifest, "--config", config)
	cmd.Env = isolatedChildEnv(workspace)
	return startMCPSession(t, cmd, workspace)
}

func startBackendSession(t *testing.T, workspace, backend, dbPath string) *gatewayLauncherSession {
	t.Helper()
	cmd := exec.Command(backend)
	cmd.Env = append(isolatedChildEnv(workspace),
		"MPM_EXPOSE_ALL_TOOLS=1",
		"MPM_REQUIRED_DB_PATH="+dbPath,
	)
	return startMCPSession(t, cmd, workspace)
}

func (s *gatewayLauncherSession) close(t *testing.T) {
	t.Helper()
	if s.stdin != nil {
		_ = s.stdin.Close()
	}
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Wait()
	}
}

func (s *gatewayLauncherSession) writeJSON(t *testing.T, value interface{}) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.stdin.Write(append(raw, '\n')); err != nil {
		t.Fatalf("write MCP frame: %v\nstderr=%s", err, s.stderr.String())
	}
}

func (s *gatewayLauncherSession) notify(t *testing.T, method string, params interface{}) {
	t.Helper()
	s.writeJSON(t, map[string]interface{}{"jsonrpc": "2.0", "method": method, "params": params})
}

func (s *gatewayLauncherSession) request(t *testing.T, method string, params interface{}) map[string]interface{} {
	t.Helper()
	s.nextID++
	id := s.nextID
	s.writeJSON(t, map[string]interface{}{
		"jsonrpc": "2.0", "id": id, "method": method, "params": params,
	})
	for s.scanner.Scan() {
		line := s.scanner.Bytes()
		var msg map[string]interface{}
		if err := json.Unmarshal(line, &msg); err != nil {
			t.Fatalf("gateway emitted non-JSON frame %q: %v", line, err)
		}
		if msg["id"] == float64(id) {
			if errObj, ok := msg["error"]; ok {
				t.Fatalf("gateway MCP error for %s: %v", method, errObj)
			}
			return msg
		}
	}
	t.Fatalf("gateway ended before response to %s; stderr=%s", method, s.stderr.String())
	return nil
}

func (s *gatewayLauncherSession) callTool(t *testing.T, name string, arguments map[string]interface{}) (string, bool) {
	t.Helper()
	resp := s.request(t, "tools/call", map[string]interface{}{
		"name": name, "arguments": arguments,
	})
	result, ok := resp["result"].(map[string]interface{})
	if !ok {
		t.Fatalf("tools/call %s response has no result object: %v", name, resp)
	}
	isError, _ := result["isError"].(bool)
	contents, _ := result["content"].([]interface{})
	if len(contents) == 0 {
		t.Fatalf("tools/call %s returned no content: %v", name, resp)
	}
	var texts []string
	for _, raw := range contents {
		if item, ok := raw.(map[string]interface{}); ok {
			if text, ok := item["text"].(string); ok {
				texts = append(texts, text)
			}
		}
	}
	return strings.Join(texts, "\n"), isError
}

// decodeGatewayBackendJSON unwraps the gateway's outer JSON success envelope
// and the backend MCP CallToolResult text into the backend tool's own JSON.
func decodeGatewayBackendJSON(t *testing.T, text string) map[string]interface{} {
	t.Helper()
	var outer map[string]interface{}
	if err := json.Unmarshal([]byte(text), &outer); err != nil {
		t.Fatalf("gateway outer JSON invalid: %v\n%s", err, text)
	}
	if outer["success"] != true {
		t.Fatalf("gateway outer envelope failed: %v", outer)
	}
	res, ok := outer["result"].(map[string]interface{})
	if !ok {
		t.Fatalf("gateway outer result is not an object: %v", outer)
	}
	contents, _ := res["content"].([]interface{})
	if len(contents) == 0 {
		t.Fatalf("backend result has no content: %v", res)
	}
	for _, raw := range contents {
		item, _ := raw.(map[string]interface{})
		body, _ := item["text"].(string)
		var backend map[string]interface{}
		if json.Unmarshal([]byte(body), &backend) == nil && backend != nil {
			return backend
		}
	}
	t.Fatalf("backend result content was not JSON: %v", res)
	return nil
}
