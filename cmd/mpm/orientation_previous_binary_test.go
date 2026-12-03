package main

// orientation_previous_binary_test.go — Pigeonholes 003 compatibility with
// the PREVIOUS binary, measured on disposable copies.
//
// The previous binary is not built by this suite: building it costs
// minutes and the measurement is an explicit, one-off compatibility
// check rather than a per-run gate. The test is therefore gated on
// MPM_PREVIOUS_BINARY and skipped when it is absent.
//
// What it measures, and why each half matters:
//
//	RUNTIME-ONLY ROLLBACK — the previous binary opens and writes a
//	migrated database. The orientation table is unknown to it, and an
//	unknown table is harmless: the previous binary must ignore it and
//	carry on with the correspondence.
//
//	DESTRUCTIVE RESTORATION — the previous binary restores a NEW-FORMAT
//	dump, i.e. one that carries `agent_orientations`. The restore
//	validator is fail-closed about objects it does not know, so this
//	path is EXPECTED to be refused. It is measured rather than assumed,
//	and the refusal is the finding.
//
// Both halves are measured on COPIES. The production database is never
// opened by this test.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/flowbyte-com/mpm/internal/testenv"
)

// orientationPreviousRun runs the previous binary against a workspace.
func orientationPreviousRun(t *testing.T, bin, ws, stdin string, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	// A HERMETIC environment, not the ambient one: the measurement must
	// not inherit whatever the developer's shell happened to export, and
	// the workspace pin is on the assignment so the subprocess guard can
	// see it.
	cmd.Env = testenv.WithExtra(t,
		"MPM_WORKSPACE="+ws,
		"MPM_SCHEDULER_DISABLED=1",
		"MPM_SHARED_DB=",
	)
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			t.Fatalf("run %v: %v", args, err)
		}
	}
	return stdout.String(), stderr.String(), code
}

// orientationCopyWorkspace copies a workspace tree so the measurement runs
// on a disposable copy.
func orientationCopyWorkspace(t *testing.T, ws string) string {
	t.Helper()
	dst := t.TempDir()
	err := filepath.Walk(ws, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(ws, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o600)
	})
	if err != nil {
		t.Fatalf("copy workspace: %v", err)
	}
	return dst
}

// TestOrientationPreviousBinaryCompatibility measures the previous
// binary's behaviour against a migrated database.
//
// Set MPM_PREVIOUS_BINARY to the path of a binary built from the
// canonical parent revision to run it.
func TestOrientationPreviousBinaryCompatibility(t *testing.T) {
	prev := os.Getenv("MPM_PREVIOUS_BINARY")
	if prev == "" {
		t.Skip("MPM_PREVIOUS_BINARY is not set: the previous-binary measurement is run explicitly")
	}
	if _, err := os.Stat(prev); err != nil {
		t.Fatalf("MPM_PREVIOUS_BINARY %q is not usable: %v", prev, err)
	}

	const project = "cpj-2424242424242424"
	seedWS := t.TempDir()
	seededMessageID := orientationSeedCLI(t, seedWS, project, "alpha", "alpha")

	// A disposable copy of the migrated database.
	copyWS := orientationCopyWorkspace(t, seedWS)

	// ── 1. The previous binary does not know the orientation surface ──
	out, errOut, code := orientationPreviousRun(t, prev, copyWS, "", "orientation", "resolve", "--json")
	t.Logf("previous binary `orientation resolve`: rc=%d stdout=%q stderr=%q", code, out, errOut)
	if code == 0 {
		t.Fatal("the previous binary answered an orientation command it does not have")
	}

	// ── 2. RUNTIME-ONLY ROLLBACK: the previous binary reads the
	// correspondence in the migrated database ──
	out, errOut, code = orientationPreviousRun(t, prev, copyWS, "", "pigeonhole", "check",
		"--project", project, "--address", "alpha", "--json")
	t.Logf("previous binary `pigeonhole check`: rc=%d stdout=%q stderr=%q", code, out, errOut)
	if code != 0 {
		t.Fatalf("the previous binary could not read the correspondence in the migrated database: rc=%d %s %s",
			code, out, errOut)
	}
	check := orientJSON(t, out)
	if n := len(check["messages"].([]interface{})); n != 1 {
		t.Fatalf("the previous binary saw %d messages, want 1", n)
	}

	// ── 3. RUNTIME-ONLY ROLLBACK: the previous binary WRITES the
	// migrated database ──
	out, errOut, code = orientationPreviousRun(t, prev, copyWS, "", "pigeonhole", "send",
		"--project", project, "--from", "alpha", "--to", "bravo",
		"--subject", "From the previous binary", "--body", "written by the old binary",
		"--idempotency-key", "previous-binary-write", "--json")
	t.Logf("previous binary `pigeonhole send`: rc=%d stdout=%q stderr=%q", code, out, errOut)
	if code != 0 {
		t.Fatalf("the previous binary could not write the migrated database: rc=%d %s %s", code, out, errOut)
	}
	previousMessageID := orientJSON(t, out)["message_id"].(string)

	// ── 4. The current binary still opens and resolves the migrated
	// database the previous binary wrote to ──
	res, code := orientResolve(t, copyWS, []string{"MPM_AGENT_ID=alpha"})
	if code != 0 {
		t.Fatalf("the current binary could not resolve against the database the previous binary wrote: %+v", res)
	}
	if res["project_id"] != project || res["address"] != "alpha" {
		t.Fatalf("resolved = %+v", res)
	}
	// The previous binary's message went to bravo, so alpha's mailbox
	// still holds exactly the seeded message.
	if res["unacknowledged"].(float64) != 1 {
		t.Fatalf("unacknowledged = %v, want 1 (the seeded message)", res["unacknowledged"])
	}
	var previousRows int
	if err := pigeonOpenDB(t, copyWS).QueryRow(
		`SELECT COUNT(*) FROM pigeonhole_messages WHERE id = ?`, previousMessageID).Scan(&previousRows); err != nil {
		t.Fatal(err)
	}
	if previousRows != 1 {
		t.Fatal("the message the previous binary wrote is not in the migrated database")
	}

	// ── 5. DESTRUCTIVE RESTORATION: a new-format dump carries the
	// orientation table, and the previous binary's restore validator is
	// fail-closed about objects it does not know ──
	newDump := filepath.Join(t.TempDir(), "new-format.sql")
	if out, errOut, code := orientationPreviousRun(t, prev, copyWS, "", "backup", newDump); code != 0 {
		t.Fatalf("previous binary backup: rc=%d %s %s", code, out, errOut)
	}
	body, err := os.ReadFile(newDump)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "agent_orientations") {
		t.Fatal("the previous binary's dump did not carry the orientation table")
	}
	t.Logf("the previous binary's dump carries agent_orientations (%d bytes)", len(body))

	out, errOut, code = orientationPreviousRun(t, prev, copyWS, "y\n", "restore-db", newDump)
	t.Logf("previous binary `restore-db` of a new-format dump: rc=%d stdout=%q stderr=%q", code, out, errOut)
	if code == 0 {
		t.Fatal("the previous binary restored a new-format dump carrying agent_orientations: " +
			"the restore validator was supposed to refuse the unknown table")
	}

	// ── 6. The DESTRUCTIVE path that IS safe: a genuinely PRE-003 dump
	// restores into the previous binary ──
	//
	// The pre-003 shape is produced by dropping the orientation objects
	// from a disposable copy and taking the dump from THAT database —
	// not by editing the dump text, because the orientation DDL is a
	// multi-line CREATE TABLE and a line filter would leave fragments
	// of it behind.
	pre003WS := orientationCopyWorkspace(t, seedWS)
	if _, err := pigeonOpenDB(t, pre003WS).Exec(`DROP TABLE agent_orientations`); err != nil {
		t.Fatalf("drop the orientation table: %v", err)
	}
	if _, err := pigeonOpenDB(t, pre003WS).Exec(
		`DELETE FROM schema_migrations WHERE id = 'agent_orientation_v1'`); err != nil {
		t.Fatalf("drop the migration sentinel: %v", err)
	}
	pre003 := filepath.Join(t.TempDir(), "pre-003.sql")
	if out, errOut, code := orientationPreviousRun(t, prev, pre003WS, "", "backup", pre003); code != 0 {
		t.Fatalf("previous binary backup of the pre-003 database: rc=%d %s %s", code, out, errOut)
	}
	pre003Body, err := os.ReadFile(pre003)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(pre003Body), "agent_orientations") {
		t.Fatal("the pre-003 dump still carries the orientation table")
	}
	out, errOut, code = orientationPreviousRun(t, prev, copyWS, "y\n", "restore-db", pre003)
	t.Logf("previous binary `restore-db` of a pre-003 dump: rc=%d stdout=%q stderr=%q", code, out, errOut)
	if code != 0 {
		t.Fatalf("the previous binary could not restore a pre-003 dump: rc=%d %s %s", code, out, errOut)
	}

	// ── 7. The current binary migrates the restored pre-003 database
	// and resolves against it ──
	out, errOut, code = pigeonRestoreRun(t, copyWS, "y\n", "restore-db", pre003)
	if code != 0 {
		t.Fatalf("the current binary could not restore the pre-003 dump: rc=%d %s %s", code, out, errOut)
	}
	orientConfigure(t, copyWS, "alpha", project, "alpha", true)
	res, code = orientResolve(t, copyWS, []string{"MPM_AGENT_ID=alpha"})
	if code != 0 {
		t.Fatalf("the migrated pre-003 restore does not resolve: %+v", res)
	}
	if res["project_id"] != project {
		t.Fatalf("resolved = %+v", res)
	}

	// The SEEDED correspondence survived the destructive round trip. The
	// pre-003 dump was taken from a copy of the seeded workspace, so it
	// carries the seeded message and not the one the previous binary
	// wrote during this test.
	var n int
	if err := pigeonOpenDB(t, copyWS).QueryRow(
		`SELECT COUNT(*) FROM pigeonhole_messages WHERE id = ?`, seededMessageID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("the seeded correspondence did not survive the destructive round trip")
	}

	// The previous binary's write DID survive the runtime-only rollback
	// (step 3), which is the half that is safe.
	var m int
	if err := pigeonOpenDB(t, copyWS).QueryRow(
		`SELECT COUNT(*) FROM pigeonhole_messages WHERE id = ?`, previousMessageID).Scan(&m); err != nil {
		t.Fatal(err)
	}
	t.Logf("the previous binary's message after the destructive round trip: %d rows (the pre-003 dump predates it)", m)
}
