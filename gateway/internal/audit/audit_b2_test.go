package audit

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCorrespondenceAuditMetadataIsBounded(t *testing.T) {
	p := filepath.Join(t.TempDir(), "audit.jsonl")
	log, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	if err := log.Record(Entry{
		Operation: "omega_pigeonhole_send",
		OK:        true,
		Outcome:   OutcomeCorrespondenceSent,
		MessageID: "msg-0123456789abcdef",
	}); err != nil {
		t.Fatal(err)
	}
	if err := log.Record(Entry{
		Operation: "omega_pigeonhole_send",
		OK:        true,
		Outcome:   "attacker-controlled-outcome",
		MessageID: "sk-secret-from-a-message-body",
	}); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var rows []Entry
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var e Entry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, e)
	}
	if len(rows) != 2 || rows[0].Outcome != OutcomeCorrespondenceSent || rows[0].MessageID != "msg-0123456789abcdef" {
		t.Fatalf("first row metadata lost: %+v", rows)
	}
	if rows[1].Outcome != "" || rows[1].MessageID != "" {
		t.Fatalf("unallowlisted outcome or non-message-id leaked: %+v", rows[1])
	}
}

func TestActivationAuditOutcomesAreMetadataOnly(t *testing.T) {
	p := filepath.Join(t.TempDir(), "audit.jsonl")
	log, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	for _, outcome := range []string{OutcomeActivationRequested, OutcomeActivationStatus} {
		if err := log.Record(Entry{
			Operation: "omega_activation_request",
			OK:        true,
			Outcome:   outcome,
		}); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("audit lines = %d", len(lines))
	}
	for i, want := range []string{OutcomeActivationRequested, OutcomeActivationStatus} {
		var got Entry
		if err := json.Unmarshal([]byte(lines[i]), &got); err != nil {
			t.Fatal(err)
		}
		if got.Outcome != want || got.Operation != "omega_activation_request" || got.MessageID != "" {
			t.Fatalf("audit row %d = %+v", i, got)
		}
	}
}
