package audit

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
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
