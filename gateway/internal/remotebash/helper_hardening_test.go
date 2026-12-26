package remotebash

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
)

func newHelperRefusalContext(t *testing.T, enabled bool) (*helperContext, string, string) {
	t.Helper()
	base := t.TempDir()
	helperDir := filepath.Join(base, "helper")
	if err := os.Mkdir(helperDir, 0755); err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(base, "ws")
	if err := os.Mkdir(ws, 0755); err != nil {
		t.Fatal(err)
	}
	rb := &config.RemoteBash{
		Identity:           config.RemoteBashIdentity{Name: "mpm-remote-bash", UID: 4242, GID: 4242},
		WorkerHelper:       helperDir,
		HistoryDir:         filepath.Join(base, "history"),
		ApprovedWorkspaces: []config.RemoteBashWorkspace{{Name: "proj", Path: ws}},
		Limits: config.RemoteBashLimits{
			DefaultTimeoutSeconds: 2, MaxTimeoutSeconds: 5,
			MaxOutputBytes: 4096, MaxCommandBytes: 100,
			MaxMemoryBytes: 256 << 20, MaxFileBytes: 16 << 20, MaxOpenFiles: 128,
		},
	}
	stateDir := filepath.Join(helperDir, "state")
	historyDir := filepath.Join(base, "history")
	store := New("", rb)
	store.stateDir = stateDir
	store.historyDir = historyDir
	hctx := &helperContext{
		uid: os.Geteuid(), rb: rb, dir: helperDir, stateDir: stateDir, historyDir: historyDir,
		store: store, lim: effectiveLimits(rb.Limits),
		mode: ModeState{Version: ModeVersion, Mode: ModeSandbox}, homeErr: ErrHomeAccessUnavailable,
	}
	if enabled {
		if err := os.MkdirAll(stateDir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(stateDir, "state.json"), []byte(`{"version":1,"enabled":true}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return hctx, ws, base
}

func TestHelperEnforcesDisabledAndRecordsSingleRefusal(t *testing.T) {
	hctx, ws, _ := newHelperRefusalContext(t, false)
	marker := filepath.Join(ws, "must-not-exist")
	resp := helperRun(context.Background(), hctx, helperRequest{
		Version: helperProtocolVersion, Operation: "run", Workspace: "proj",
		Command: "touch " + marker,
	})
	if resp.OK || resp.Reason != ReasonDisabled || resp.ErrorKind != "disabled" {
		t.Fatalf("disabled helper run response = %+v", resp)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("disabled helper run executed command: %v", err)
	}
	entries, err := hctx.store.readHistory()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected exactly one refusal history record, got %d: %+v", len(entries), entries)
	}
	if entries[0].Outcome != OutcomeRefused || entries[0].Reason != ReasonDisabled {
		t.Fatalf("refusal record = %+v", entries[0])
	}
	historyFile := hctx.store.historyPath()
	if !strings.HasPrefix(historyFile, hctx.historyDir+string(filepath.Separator)) {
		t.Fatalf("history file %s is not under separate durable history dir %s", historyFile, hctx.historyDir)
	}
	info, err := os.Stat(historyFile)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("history mode = %04o, want 0600", info.Mode().Perm())
	}
	dirInfo, err := os.Stat(hctx.historyDir)
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm() != 0700 {
		t.Fatalf("history dir mode = %04o, want 0700", dirInfo.Mode().Perm())
	}
	if _, err := os.Stat(hctx.stateDir); !os.IsNotExist(err) {
		t.Fatalf("disabled refusal created volatile state dir: %v", err)
	}
}

func TestHelperValidateDisabledRunsProbeReadOnly(t *testing.T) {
	hctx, ws, _ := newHelperRefusalContext(t, false)
	probeCalls := 0
	hctx.probeFn = func(ctx context.Context, rb *config.RemoteBash, workspacePath string, lim config.RemoteBashLimits) helperResponse {
		probeCalls++
		return helperResponse{
			Version: helperProtocolVersion, OK: true, Kind: "probe", Enabled: true, ProbeVerified: true,
			HostUID: 4242, HostGID: 4242, FileUID: 4242, FileGID: 4242, Mode: ModeSandbox, ModeValid: true,
		}
	}
	resp := helperValidate(context.Background(), hctx, helperRequest{
		Version: helperProtocolVersion, Operation: "validate", Workspace: "proj",
	})
	if !resp.OK || resp.Enabled || !resp.ProbeVerified {
		t.Fatalf("disabled validate response = %+v", resp)
	}
	if probeCalls != 1 {
		t.Fatalf("disabled validate probe calls = %d, want 1", probeCalls)
	}
	if _, err := os.Stat(hctx.stateDir); !os.IsNotExist(err) {
		t.Fatalf("read-only validate created state directory: %v", err)
	}
	if _, err := os.Stat(hctx.historyDir); !os.IsNotExist(err) {
		t.Fatalf("read-only validate created history directory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws, "state")); !os.IsNotExist(err) {
		t.Fatalf("validate created unexpected file: %v", err)
	}

	// A failed runtime probe must fail validate even while disabled so
	// status/doctor never report verified readiness from skipped checks.
	hctx.probeFn = func(ctx context.Context, rb *config.RemoteBash, workspacePath string, lim config.RemoteBashLimits) helperResponse {
		return helperResponse{
			Version: helperProtocolVersion, OK: false, Kind: "probe",
			ErrorKind: "isolation", Reason: ReasonIsolation, Error: "probe failed",
		}
	}
	resp = helperValidate(context.Background(), hctx, helperRequest{
		Version: helperProtocolVersion, Operation: "validate", Workspace: "proj",
	})
	if resp.OK || resp.ProbeVerified || resp.Reason != ReasonIsolation {
		t.Fatalf("disabled validate with failed probe = %+v", resp)
	}
}

func TestHelperInvalidAuthorizationAndAuditFailClosed(t *testing.T) {
	hctx, ws, _ := newHelperRefusalContext(t, false)
	if err := os.MkdirAll(hctx.stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	// Insecure state mode must refuse and still record the refusal separately.
	if err := os.WriteFile(filepath.Join(hctx.stateDir, "state.json"), []byte(`{"version":1,"enabled":true}`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(hctx.stateDir, "state.json"), 0644); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(ws, "must-not-exist")
	resp := helperRun(context.Background(), hctx, helperRequest{
		Version: helperProtocolVersion, Operation: "run", Workspace: "proj",
		Command: "touch " + marker,
	})
	if resp.OK || resp.Reason != ReasonStateInvalid || resp.ErrorKind != "state" {
		t.Fatalf("insecure state response = %+v", resp)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("insecure state executed command: %v", err)
	}

	// Valid enabled state with corrupt history fails closed without execution.
	historyPath := hctx.store.historyPath()
	if err := os.Remove(historyPath); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hctx.stateDir, "state.json"), []byte(`{"version":1,"enabled":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(historyPath, []byte("{not-json"), 0600); err != nil {
		t.Fatal(err)
	}
	resp = helperRun(context.Background(), hctx, helperRequest{
		Version: helperProtocolVersion, Operation: "run", Workspace: "proj",
		Command: "touch " + marker,
	})
	if resp.OK || resp.Reason != ReasonAuditAvailable || resp.ErrorKind != "audit" {
		t.Fatalf("corrupt history response = %+v", resp)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("corrupt history executed command: %v", err)
	}

	// Insecure history mode also fails closed before execution.
	if err := os.WriteFile(historyPath, []byte(`[]`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(historyPath, 0644); err != nil {
		t.Fatal(err)
	}
	resp = helperRun(context.Background(), hctx, helperRequest{
		Version: helperProtocolVersion, Operation: "run", Workspace: "proj",
		Command: "touch " + marker,
	})
	if resp.OK || resp.Reason != ReasonAuditAvailable || resp.ErrorKind != "audit" {
		t.Fatalf("insecure history response = %+v", resp)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("insecure history executed command: %v", err)
	}
}

func TestHelperRefusalsSanitizedAndNotDuplicated(t *testing.T) {
	hctx, _, _ := newHelperRefusalContext(t, true)
	secret := "sk-supersecrethelpersecret123456"
	resp := helperRun(context.Background(), hctx, helperRequest{
		Version: helperProtocolVersion, Operation: "run", Workspace: "../" + secret,
		Command: "echo " + secret,
	})
	if resp.OK || resp.Reason != ReasonInvalidWorkspace {
		t.Fatalf("invalid workspace response = %+v", resp)
	}
	raw, err := os.ReadFile(hctx.store.historyPath())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatalf("secret leaked into helper history: %s", raw)
	}
	entries, err := hctx.store.readHistory()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("one refused attempt produced %d records: %+v", len(entries), entries)
	}
	if !entries[0].CommandRedacted && !entries[0].CommandTruncated {
		t.Fatalf("refusal command not marked redacted/truncated: %+v", entries[0])
	}
}

func TestTrustedPathSubstitutionChecks(t *testing.T) {
	uid := os.Geteuid()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	good := filepath.Join(dir, "good")
	if err := os.WriteFile(good, []byte("data"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(good, 0644); err != nil {
		t.Fatal(err)
	}
	if err := validateTrustedRegularFile(good, uid, trustedFileOptions{noExec: true}); err != nil {
		t.Fatalf("valid trusted file refused: %v", err)
	}
	if err := validateTrustedRegularFile(good, uid+1, trustedFileOptions{noExec: true}); err == nil {
		t.Fatal("wrong-owner trusted file accepted")
	}
	if err := os.Chmod(good, 0664); err != nil {
		t.Fatal(err)
	}
	if err := validateTrustedRegularFile(good, uid, trustedFileOptions{noExec: true}); err == nil {
		t.Fatal("group-writable trusted file accepted")
	}
	if err := os.Chmod(good, 0755); err != nil {
		t.Fatal(err)
	}
	if err := validateTrustedRegularFile(good, uid, trustedFileOptions{noExec: true}); err == nil {
		t.Fatal("executable config accepted")
	}
	if err := validateTrustedRegularFile(good, uid, trustedFileOptions{executable: true}); err != nil {
		t.Fatalf("valid executable refused: %v", err)
	}
	if err := os.Chmod(good, 0644); err != nil {
		t.Fatal(err)
	}
	if err := validateTrustedRegularFile(good, uid, trustedFileOptions{executable: true}); err == nil {
		t.Fatal("non-executable dependency accepted")
	}
	// A trusted executable symlink is accepted only when the link and its
	// resolved target are both trusted; config/state/history remain strict.
	if err := os.Chmod(good, 0755); err != nil {
		t.Fatal(err)
	}
	execLink := filepath.Join(dir, "exec-link")
	if err := os.Symlink(good, execLink); err != nil {
		t.Fatal(err)
	}
	if err := validateTrustedExecutable(execLink, uid); err != nil {
		t.Fatalf("trusted executable symlink refused: %v", err)
	}
	if err := validateTrustedRegularFile(execLink, uid, trustedFileOptions{executable: true}); err == nil {
		t.Fatal("symlink accepted for strict regular file validation")
	}
	if err := validateTrustedExecutable(execLink, uid+1); err == nil {
		t.Fatal("executable symlink accepted with wrong trusted uid")
	}
	if err := os.Chmod(good, 0644); err != nil {
		t.Fatal(err)
	}
	if err := validateTrustedExecutable(execLink, uid); err == nil {
		t.Fatal("executable symlink to non-executable target accepted")
	}
	if err := os.Chmod(good, 0644); err != nil {
		t.Fatal(err)
	}
	// Private history/state requires 0600 or stricter.
	if err := os.Chmod(good, 0640); err != nil {
		t.Fatal(err)
	}
	if err := validateTrustedRegularFile(good, uid, trustedFileOptions{private: true, noExec: true}); err == nil {
		t.Fatal("0640 private file accepted")
	}
	if err := os.Chmod(good, 0600); err != nil {
		t.Fatal(err)
	}
	if err := validateTrustedRegularFile(good, uid, trustedFileOptions{private: true, noExec: true}); err != nil {
		t.Fatalf("0600 private file refused: %v", err)
	}

	link := filepath.Join(dir, "link")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	if err := validateTrustedRegularFile(link, uid, trustedFileOptions{noExec: true}); err == nil {
		t.Fatal("symlinked trusted file accepted")
	}

	// World-writable non-sticky parent must be refused.
	writable := filepath.Join(dir, "writable")
	if err := os.Mkdir(writable, 0777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(writable, 0777); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(writable, "file")
	if err := os.WriteFile(child, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := validateTrustedRegularFile(child, uid, trustedFileOptions{private: true, noExec: true}); err == nil {
		t.Fatal("file under world-writable parent accepted")
	}

	// Trusted directory ownership/mode checks.
	goodDir := filepath.Join(dir, "helper")
	if err := os.Mkdir(goodDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(goodDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := validateTrustedDir(goodDir, uid, true, false); err != nil {
		t.Fatalf("valid trusted directory refused: %v", err)
	}
	if err := os.Chmod(goodDir, 0775); err != nil {
		t.Fatal(err)
	}
	if err := validateTrustedDir(goodDir, uid, true, false); err == nil {
		t.Fatal("group-writable trusted directory accepted")
	}
	if err := os.Chmod(goodDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := validateTrustedDir(goodDir, uid, true, false); err == nil {
		t.Fatal("peer-unreadable socket directory accepted")
	}
	dirLink := filepath.Join(dir, "dirlink")
	if err := os.Symlink(goodDir, dirLink); err != nil {
		t.Fatal(err)
	}
	if err := validateTrustedDir(dirLink, uid, true, false); err == nil {
		t.Fatal("symlinked trusted directory accepted")
	}
}

func TestReadTrustedConfigEnforcesTrustAndParses(t *testing.T) {
	uid := os.Geteuid()
	root := t.TempDir()
	ws := filepath.Join(root, "ws")
	if err := os.MkdirAll(filepath.Join(ws, "src", "db"), 0755); err != nil {
		t.Fatal(err)
	}
	cfg := map[string]interface{}{
		"mode": "synthetic_pilot",
		"backend": map[string]interface{}{
			"binary": "/bin/true", "sha256": "abc",
			"workspace": ws, "db_path": filepath.Join(ws, "src", "db", "mpm.db"),
			"session_id": "helper-test", "pilot_root": ws,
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
		"audit":     map[string]interface{}{"path": filepath.Join(ws, "audit", "gateway.log")},
		"isolation": map[string]interface{}{"backend": "bubblewrap"},
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "gateway.json")
	if err := os.WriteFile(path, raw, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	parsed, err := readTrustedConfig(path, uid)
	if err != nil {
		t.Fatalf("valid trusted config refused: %v", err)
	}
	if parsed == nil || parsed.Backend.SessionID != "helper-test" {
		t.Fatalf("trusted config parse result = %+v", parsed)
	}
	if err := os.Chmod(path, 0664); err != nil {
		t.Fatal(err)
	}
	if _, err := readTrustedConfig(path, uid); err == nil {
		t.Fatal("group-writable config accepted")
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"mode":"synthetic_pilot","unknown":true}`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readTrustedConfig(path, uid); err == nil {
		t.Fatal("config with unknown field accepted")
	}
}

func TestStoreTrustValidation(t *testing.T) {
	uid := os.Geteuid()
	base := t.TempDir()
	if err := os.Chmod(base, 0755); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(base, "state")
	historyDir := filepath.Join(base, "history")
	if err := validateStateStoreTrust(stateDir, uid); err != nil {
		t.Fatalf("missing state directory should be allowed: %v", err)
	}
	if err := validateHistoryStoreTrust(historyDir, uid); err != nil {
		t.Fatalf("missing history directory should be allowed: %v", err)
	}
	for _, dir := range []string{stateDir, historyDir} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"state.json", ".lock"} {
		if err := os.WriteFile(filepath.Join(stateDir, name), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"history.json", ".lock"} {
		if err := os.WriteFile(filepath.Join(historyDir, name), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := validateStateStoreTrust(stateDir, uid); err != nil {
		t.Fatalf("valid state store refused: %v", err)
	}
	if err := validateHistoryStoreTrust(historyDir, uid); err != nil {
		t.Fatalf("valid history store refused: %v", err)
	}
	if err := os.Chmod(stateDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := validateStateStoreTrust(stateDir, uid); err == nil {
		t.Fatal("non-private state directory accepted")
	}
	if err := os.Chmod(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(stateDir, "state.json"), 0640); err != nil {
		t.Fatal(err)
	}
	if err := validateStateStoreTrust(stateDir, uid); err == nil {
		t.Fatal("group-readable state file accepted")
	}
	if err := os.Chmod(filepath.Join(stateDir, "state.json"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(historyDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := validateHistoryStoreTrust(historyDir, uid); err == nil {
		t.Fatal("non-private history directory accepted")
	}
	if err := os.Chmod(historyDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(historyDir, "history.json"), 0640); err != nil {
		t.Fatal(err)
	}
	if err := validateHistoryStoreTrust(historyDir, uid); err == nil {
		t.Fatal("group-readable history file accepted")
	}
	if err := os.Chmod(filepath.Join(historyDir, "history.json"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(stateDir, "link.json")
	if err := os.Symlink(filepath.Join(historyDir, "history.json"), link); err != nil {
		t.Fatal(err)
	}
	if err := validateTrustedRegularFile(link, uid, trustedFileOptions{private: true, noExec: true}); err == nil {
		t.Fatal("symlinked private store file accepted")
	}
	// Wrong-owner history directory is refused.
	if err := validateHistoryStoreTrust(historyDir, uid+1); err == nil {
		t.Fatal("wrong-owner history store accepted")
	}
}

func TestHelperProbeResponseMismatchStillRefusedWhenEnabled(t *testing.T) {
	// Ensure the client-side identity/ownership check is not skipped for an
	// enabled probe response.
	m, _ := newTestManager(t)
	m.runner = helperRunner{}
	dir := filepath.Join(t.TempDir(), "helper")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, helperSocketName)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.AcceptUnix()
			if err != nil {
				return
			}
			_, _ = bufio.NewReader(c).ReadBytes('\n')
			resp := helperResponse{
				Version: helperProtocolVersion, OK: true, Kind: "probe", Enabled: true, ProbeVerified: true,
				HostUID: 4242, HostGID: 4242, FileUID: 1000, FileGID: 4242, Mode: ModeSandbox, ModeValid: true,
			}
			raw, _ := json.Marshal(resp)
			raw = append(raw, '\n')
			_, _ = c.Write(raw)
			_ = c.Close()
		}
	}()
	m.Config.WorkerHelper = dir
	_, err = m.runner.Probe(context.Background(), m, m.Config.Identity, "proj", "/workspace", effectiveLimits(m.Config.Limits))
	if !errors.Is(err, ErrHostIdentityUnavailable) {
		t.Fatalf("mismatched enabled probe evidence not refused: %v", err)
	}
}

func TestHelperProbeRejectsDisabledUnverifiedResponse(t *testing.T) {
	start := func(t *testing.T, resp helperResponse) (*Manager, string) {
		t.Helper()
		m, _ := newTestManager(t)
		m.runner = helperRunner{}
		dir := filepath.Join(t.TempDir(), "helper")
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		sock := filepath.Join(dir, helperSocketName)
		ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		go func() {
			for {
				c, err := ln.AcceptUnix()
				if err != nil {
					return
				}
				_, _ = bufio.NewReader(c).ReadBytes('\n')
				raw, _ := json.Marshal(resp)
				raw = append(raw, '\n')
				_, _ = c.Write(raw)
				_ = c.Close()
			}
		}()
		m.Config.WorkerHelper = dir
		return m, sock
	}

	m, _ := start(t, helperResponse{
		Version: helperProtocolVersion, OK: true, Kind: "probe", Enabled: false, Mode: ModeSandbox, ModeValid: true,
	})
	_, err := m.runner.Probe(context.Background(), m, m.Config.Identity, "proj", "/workspace", effectiveLimits(m.Config.Limits))
	if !errors.Is(err, ErrHostIdentityUnavailable) {
		t.Fatalf("disabled unverified probe accepted: %v", err)
	}

	m, _ = start(t, helperResponse{
		Version: helperProtocolVersion, OK: true, Kind: "probe", Enabled: false, ProbeVerified: true,
		HostUID: 4242, HostGID: 4242, FileUID: 4242, FileGID: 4242, Mode: ModeSandbox, ModeValid: true,
	})
	if _, err := m.runner.Probe(context.Background(), m, m.Config.Identity, "proj", "/workspace", effectiveLimits(m.Config.Limits)); err != nil {
		t.Fatalf("verified disabled probe refused: %v", err)
	}

	m, _ = start(t, helperResponse{
		Version: helperProtocolVersion, OK: true, Kind: "probe", Enabled: false, ProbeVerified: true,
		HostUID: 4242, HostGID: 4242, FileUID: 1000, FileGID: 4242, Mode: ModeSandbox, ModeValid: true,
	})
	_, err = m.runner.Probe(context.Background(), m, m.Config.Identity, "proj", "/workspace", effectiveLimits(m.Config.Limits))
	if !errors.Is(err, ErrHostIdentityUnavailable) {
		t.Fatalf("disabled mismatched ownership probe accepted: %v", err)
	}
}

func TestHelperDurableHistorySurvivesVolatileStateLoss(t *testing.T) {
	hctx, ws, _ := newHelperRefusalContext(t, true)
	// Enabled refusal with invalid workspace (no probe/command execution).
	resp := helperRun(context.Background(), hctx, helperRequest{
		Version: helperProtocolVersion, Operation: "run", Workspace: "../bad", Command: "echo first",
	})
	if resp.OK || resp.Reason != ReasonInvalidWorkspace {
		t.Fatalf("enabled invalid workspace response = %+v", resp)
	}
	if entries, err := hctx.store.readHistory(); err != nil || len(entries) != 1 {
		t.Fatalf("initial history = %v %v", entries, err)
	}
	firstHistory := hctx.store.historyPath()
	if firstHistory == hctx.store.statePath() || filepath.Dir(firstHistory) == filepath.Dir(hctx.store.statePath()) {
		t.Fatalf("history %s and state %s share a volatile directory", firstHistory, hctx.store.statePath())
	}

	// Simulate volatile runtime state loss (for example tmpfs /run cleared on
	// reboot): authorization state disappears, durable history remains.
	if err := os.RemoveAll(hctx.stateDir); err != nil {
		t.Fatal(err)
	}
	st, err := hctx.store.State()
	if err != nil || st.Enabled {
		t.Fatalf("lost state did not fail closed to default off: %+v %v", st, err)
	}
	resp = helperRun(context.Background(), hctx, helperRequest{
		Version: helperProtocolVersion, Operation: "run", Workspace: "proj", Command: "touch " + filepath.Join(ws, "must-not-exist"),
	})
	if resp.OK || resp.Reason != ReasonDisabled {
		t.Fatalf("run with lost state = %+v", resp)
	}
	if _, err := os.Stat(filepath.Join(ws, "must-not-exist")); !os.IsNotExist(err) {
		t.Fatalf("lost state executed command: %v", err)
	}
	if entries, err := hctx.store.readHistory(); err != nil || len(entries) != 2 {
		t.Fatalf("history after state loss = %+v %v", entries, err)
	}
	if _, err := os.Stat(hctx.stateDir); !os.IsNotExist(err) {
		t.Fatalf("disabled refusal recreated volatile state directory: %v", err)
	}

	// Re-enable recreates volatile state while durable history accumulates.
	if _, err := hctx.store.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	resp = helperRun(context.Background(), hctx, helperRequest{
		Version: helperProtocolVersion, Operation: "run", Workspace: "../bad", Command: "echo after-restart",
	})
	if resp.OK || resp.Reason != ReasonInvalidWorkspace {
		t.Fatalf("post-restart refusal = %+v", resp)
	}
	entries, err := hctx.store.readHistory()
	if err != nil || len(entries) != 3 {
		t.Fatalf("history after re-enable = %+v %v", entries, err)
	}
	if entries[0].Reason != ReasonInvalidWorkspace || entries[1].Reason != ReasonDisabled || entries[2].Reason != ReasonInvalidWorkspace {
		t.Fatalf("history order/content after state loss = %+v", entries)
	}
	if info, err := os.Stat(hctx.historyDir); err != nil || info.Mode().Perm() != 0700 {
		t.Fatalf("durable history dir mode = %v %v", info, err)
	}
	if info, err := os.Stat(firstHistory); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("durable history file mode = %v %v", info, err)
	}
}

func TestMissingVolatileHelperDirAfterRebootIsActionableAndFailClosed(t *testing.T) {
	hctx, ws, _ := newHelperRefusalContext(t, true)
	// Record one durable history entry while the helper directory exists.
	resp := helperRun(context.Background(), hctx, helperRequest{
		Version: helperProtocolVersion, Operation: "run", Workspace: "../bad", Command: "echo before-reboot",
	})
	if resp.OK || resp.Reason != ReasonInvalidWorkspace {
		t.Fatalf("initial refusal response = %+v", resp)
	}
	historyFile := hctx.store.historyPath()
	if entries, err := hctx.store.readHistory(); err != nil || len(entries) != 1 {
		t.Fatalf("initial history = %+v %v", entries, err)
	}

	// Simulate a host reboot clearing the tmpfs /run directory: the root-owned
	// helper directory and its volatile state/socket disappear while durable
	// config/history outside /run remain.
	if err := os.RemoveAll(hctx.dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(hctx.dir); !os.IsNotExist(err) {
		t.Fatalf("helper directory was not removed: %v", err)
	}

	m, gatewayWorkspace := newTestManager(t)
	m.runner = helperRunner{}
	m.Config.WorkerHelper = hctx.dir
	m.Config.HistoryDir = hctx.historyDir

	blockers := m.PrerequisiteBlockers()
	joined := strings.Join(blockers, "\n")
	for _, want := range []string{
		"worker_helper directory " + hctx.dir + " is missing",
		"clear",
		"RuntimeDirectory=",
		"mpm-remote-bash-helper.service",
		"gateway/CONFIGURATION.md",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing-directory blocker lacks actionable detail %q: %v", want, blockers)
		}
	}
	report := m.PrerequisiteReport()
	if len(report.Blockers) == 0 || report.ProbeVerified {
		t.Fatalf("missing helper directory reported ready: %+v", report)
	}
	if _, err := os.Stat(hctx.dir); !os.IsNotExist(err) {
		t.Fatalf("failed preflight recreated the volatile helper directory: %v", err)
	}

	marker := filepath.Join(gatewayWorkspace, "must-not-exist")
	res, err := m.Run(context.Background(), RunRequest{Workspace: "proj", Command: "touch " + marker})
	if err == nil || res.Outcome != OutcomeRefused || res.Reason != ReasonIdentity {
		t.Fatalf("run with missing helper directory = %+v %v", res, err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("run executed despite missing helper directory")
	}
	if _, err := os.Stat(filepath.Join(ws, "must-not-exist")); !os.IsNotExist(err) {
		t.Fatal("command executed in approved workspace despite missing helper")
	}

	// Durable history survives the loss of volatile runtime state, and
	// authorization state fails closed to default off.
	st, err := hctx.store.State()
	if err != nil || st.Enabled {
		t.Fatalf("lost helper directory did not default to disabled: %+v %v", st, err)
	}
	entries, err := hctx.store.readHistory()
	if err != nil || len(entries) != 1 || entries[0].Reason != ReasonInvalidWorkspace {
		t.Fatalf("durable history after helper directory loss = %+v %v", entries, err)
	}
	if info, err := os.Stat(historyFile); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("durable history file after loss = %v %v", info, err)
	}
	if info, err := os.Stat(hctx.historyDir); err != nil || info.Mode().Perm() != 0700 {
		t.Fatalf("durable history dir after loss = %v %v", info, err)
	}
}

func TestMissingHelperSocketDiagnosticNamesService(t *testing.T) {
	m, _ := newTestManager(t)
	m.runner = helperRunner{}
	helperDir := filepath.Join(t.TempDir(), "helper")
	if err := os.Mkdir(helperDir, 0755); err != nil {
		t.Fatal(err)
	}
	m.Config.WorkerHelper = helperDir
	joined := strings.Join(m.PrerequisiteBlockers(), "\n")
	for _, want := range []string{"worker helper socket unavailable", "mpm-remote-bash-helper.service", "root-owned mode 0755", "gateway/CONFIGURATION.md"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing-socket blocker lacks actionable detail %q: %s", want, joined)
		}
	}
	if m.PrerequisiteReport().ProbeVerified {
		t.Fatal("missing helper socket reported probe verified")
	}
}

func TestHelperDurableHistoryRotation(t *testing.T) {
	hctx, _, _ := newHelperRefusalContext(t, false)
	seed := make([]Attempt, MaxHistoryEntries)
	for i := range seed {
		seed[i] = Attempt{
			ID: "seed-" + itoa(i), StartedAt: int64(i), StartedAtRFC3339: "2026-01-01T00:00:00Z",
			Outcome: OutcomeRefused, Reason: ReasonDisabled, Command: "true",
		}
	}
	if err := hctx.store.withHistoryLock(func() error { return hctx.store.writeHistoryLocked(seed) }); err != nil {
		t.Fatal(err)
	}
	resp := helperRun(context.Background(), hctx, helperRequest{
		Version: helperProtocolVersion, Operation: "run", Workspace: "proj", Command: "true",
	})
	if resp.OK || resp.Reason != ReasonDisabled {
		t.Fatalf("disabled run for rotation = %+v", resp)
	}
	entries, err := hctx.store.readHistory()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != MaxHistoryEntries {
		t.Fatalf("history length = %d, want %d", len(entries), MaxHistoryEntries)
	}
	if entries[0].ID != "seed-1" {
		t.Fatalf("oldest entry not rotated: first=%q", entries[0].ID)
	}
	if entries[len(entries)-1].Outcome != OutcomeRefused || entries[len(entries)-1].Reason != ReasonDisabled {
		t.Fatalf("newest rotated entry = %+v", entries[len(entries)-1])
	}
}

func TestHelperRunRecordsResolvedEmptyWorkspaceLabel(t *testing.T) {
	hctx, _, _ := newHelperRefusalContext(t, true)
	resp := helperRun(context.Background(), hctx, helperRequest{
		Version: helperProtocolVersion, Operation: "run", Workspace: "", Command: "true",
	})
	if resp.OK || resp.Reason != ReasonConfigInvalid {
		t.Fatalf("pre-spawn recheck refusal response = %+v", resp)
	}
	entries, err := hctx.store.readHistory()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected one audited attempt, got %+v", entries)
	}
	if entries[0].Workspace != "proj" {
		t.Fatalf("empty workspace label was not recorded as the resolved approved label: %+v", entries[0])
	}
}
