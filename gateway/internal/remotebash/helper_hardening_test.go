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
		ApprovedWorkspaces: []config.RemoteBashWorkspace{{Name: "proj", Path: ws}},
		Limits: config.RemoteBashLimits{
			DefaultTimeoutSeconds: 2, MaxTimeoutSeconds: 5,
			MaxOutputBytes: 4096, MaxCommandBytes: 100,
			MaxMemoryBytes: 256 << 20, MaxFileBytes: 16 << 20, MaxOpenFiles: 128,
		},
	}
	stateDir := filepath.Join(helperDir, "state")
	store := New("", rb)
	store.stateDir = stateDir
	hctx := &helperContext{
		uid: os.Geteuid(), rb: rb, dir: helperDir, stateDir: stateDir,
		store: store, lim: effectiveLimits(rb.Limits),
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
	info, err := os.Stat(filepath.Join(hctx.stateDir, "history.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("history mode = %04o, want 0600", info.Mode().Perm())
	}
	dirInfo, err := os.Stat(hctx.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm() != 0700 {
		t.Fatalf("state dir mode = %04o, want 0700", dirInfo.Mode().Perm())
	}
}

func TestHelperValidateDisabledIsReadOnly(t *testing.T) {
	hctx, ws, _ := newHelperRefusalContext(t, false)
	resp := helperValidate(context.Background(), hctx, helperRequest{
		Version: helperProtocolVersion, Operation: "validate", Workspace: "proj",
	})
	if !resp.OK || resp.Enabled {
		t.Fatalf("disabled validate response = %+v", resp)
	}
	if _, err := os.Stat(hctx.stateDir); !os.IsNotExist(err) {
		t.Fatalf("read-only validate created state directory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws, "state")); !os.IsNotExist(err) {
		t.Fatalf("validate created unexpected file: %v", err)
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
	if err := os.Remove(filepath.Join(hctx.stateDir, "history.json")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hctx.stateDir, "state.json"), []byte(`{"version":1,"enabled":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hctx.stateDir, "history.json"), []byte("{not-json"), 0600); err != nil {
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
	if err := os.WriteFile(filepath.Join(hctx.stateDir, "history.json"), []byte(`[]`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(hctx.stateDir, "history.json"), 0644); err != nil {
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
	raw, err := os.ReadFile(filepath.Join(hctx.stateDir, "history.json"))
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
	if err := validateStoreTrust(stateDir, uid); err != nil {
		t.Fatalf("missing state directory should be allowed: %v", err)
	}
	if err := os.Mkdir(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"state.json", "history.json", ".lock"} {
		if err := os.WriteFile(filepath.Join(stateDir, name), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := validateStoreTrust(stateDir, uid); err != nil {
		t.Fatalf("valid store refused: %v", err)
	}
	if err := os.Chmod(stateDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := validateStoreTrust(stateDir, uid); err == nil {
		t.Fatal("non-private state directory accepted")
	}
	if err := os.Chmod(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(stateDir, "state.json"), 0640); err != nil {
		t.Fatal(err)
	}
	if err := validateStoreTrust(stateDir, uid); err == nil {
		t.Fatal("group-readable state file accepted")
	}
	if err := os.Chmod(filepath.Join(stateDir, "state.json"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(stateDir, "link.json")
	if err := os.Symlink(filepath.Join(stateDir, "history.json"), link); err != nil {
		t.Fatal(err)
	}
	if err := validateTrustedRegularFile(link, uid, trustedFileOptions{private: true, noExec: true}); err == nil {
		t.Fatal("symlinked private store file accepted")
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
				Version: helperProtocolVersion, OK: true, Kind: "probe", Enabled: true,
				HostUID: 4242, HostGID: 4242, FileUID: 1000, FileGID: 4242,
			}
			raw, _ := json.Marshal(resp)
			raw = append(raw, '\n')
			_, _ = c.Write(raw)
			_ = c.Close()
		}
	}()
	m.Config.WorkerHelper = dir
	err = m.runner.Probe(context.Background(), m, m.Config.Identity, "proj", "/workspace", effectiveLimits(m.Config.Limits))
	if !errors.Is(err, ErrHostIdentityUnavailable) {
		t.Fatalf("mismatched enabled probe evidence not refused: %v", err)
	}
}
