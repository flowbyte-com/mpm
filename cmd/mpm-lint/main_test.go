package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/flowbyte-com/mpm/internal/audit"
)

func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe stderr: %v", err)
	}
	os.Stderr = w
	defer func() { os.Stderr = old }()
	fn()
	if err := w.Close(); err != nil {
		t.Fatalf("close stderr pipe: %v", err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read stderr pipe: %v", err)
	}
	return string(out)
}

func TestLoadedThresholdsMatchInventory(t *testing.T) {
	defaults, err := loadThresholds(embeddedBaselines)
	if err != nil {
		t.Fatalf("load committed baselines: %v", err)
	}

	wantBaseline := map[string]map[string]int{
		"ctx": {
			audit.CtxPlainMissing: 863,
			audit.CtxVoid:         164,
		},
		"fd": {
			audit.FDUnknown:       0,
			audit.FDExplicitClose: 22,
		},
		"mutex": {
			audit.MuExplicitUnlock: 36,
		},
		"sql": {
			audit.SQLUnknown: 114,
			audit.SQLFmtSafe: 136,
			audit.SQLConst:   82,
		},
	}
	if len(baselineClasses) != len(wantBaseline) {
		t.Fatalf("baselineClasses has %d rules, want %d", len(baselineClasses), len(wantBaseline))
	}
	for rule, wanted := range wantBaseline {
		got := baselineClasses[rule]
		if len(got) != len(wanted) {
			t.Fatalf("baselineClasses[%s] has %d classes, want %d", rule, len(got), len(wanted))
		}
		for class := range wanted {
			found := false
			for _, gotClass := range got {
				if gotClass == class {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("baselineClasses[%s] missing %s", rule, class)
			}
		}
		for class, budget := range wanted {
			if defaults[rule][class] != budget {
				t.Fatalf("defaults[%s][%s] = %d, want committed baseline %d",
					rule, class, defaults[rule][class], budget)
			}
		}
	}

	// Fixed/zero-tolerance classes must stay hard-coded and non-negative.
	for rule, classes := range fixedThresholds {
		for class, budget := range classes {
			if budget < 0 {
				t.Fatalf("fixedThresholds[%s][%s] = %d, must not be negative", rule, class, budget)
			}
			if defaults[rule][class] != budget {
				t.Fatalf("defaults[%s][%s] = %d, want fixed %d", rule, class, defaults[rule][class], budget)
			}
		}
	}
	zeroChecks := map[string]map[string]int{
		"ctx": {
			audit.CtxInScopeDrop: 0,
			audit.CtxUnknown:     0,
		},
		"tx": {
			audit.TXClassExplicitRollback: 0,
			audit.TXClassCommitOnly:       0,
			audit.TXClassNoRollback:       0,
		},
		"sql": {
			audit.SQLBuilt: 0,
		},
		"fd": {
			audit.FDNoClose:    0,
			audit.FDRemoveOnly: 0,
		},
		"imports": {
			audit.ImportsForbidden: 0,
		},
	}
	for rule, classes := range zeroChecks {
		for class, want := range classes {
			if defaults[rule][class] != want {
				t.Fatalf("zero-tolerance defaults[%s][%s] = %d, want %d",
					rule, class, defaults[rule][class], want)
			}
		}
	}
	if defaults["scans"][audit.ClassSilentContinue] != 1 ||
		defaults["tx"][audit.TXClassUnknown] != 1 {
		t.Fatalf("pre-existing fixed exceptions changed: scans/silent-continue=%d tx/tx-unknown=%d",
			defaults["scans"][audit.ClassSilentContinue], defaults["tx"][audit.TXClassUnknown])
	}

	// Every gated class in every rule must have an explicit budget, and no
	// budget may exist for a class the rule does not gate.
	rules := allRules()
	if len(defaults) != len(rules) {
		t.Fatalf("defaults has %d rules, want %d", len(defaults), len(rules))
	}
	for _, r := range rules {
		checkNames := map[string]bool{}
		for _, c := range r.GateChecks(nil, map[string]int{}) {
			checkNames[c.Name] = true
		}
		if len(defaults[r.Name()]) != len(checkNames) {
			t.Fatalf("rule %s has %d defaults, want %d gated classes",
				r.Name(), len(defaults[r.Name()]), len(checkNames))
		}
		for class := range checkNames {
			if _, ok := defaults[r.Name()][class]; !ok {
				t.Fatalf("rule %s class %s has no explicit budget", r.Name(), class)
			}
		}
		for class := range defaults[r.Name()] {
			if !checkNames[class] {
				t.Fatalf("rule %s budget %s is not a gated class", r.Name(), class)
			}
		}
	}
}

func embeddedBaselineDoc(t *testing.T) baselineDoc {
	t.Helper()
	var doc baselineDoc
	if err := json.Unmarshal(embeddedBaselines, &doc); err != nil {
		t.Fatalf("decode embedded baselines: %v", err)
	}
	return doc
}

func TestLoadThresholdsRejectsInvalidBaselines(t *testing.T) {
	mutations := []struct {
		name   string
		mutate func(*baselineDoc)
	}{
		{
			name: "wrong version",
			mutate: func(doc *baselineDoc) {
				doc.Version = 2
			},
		},
		{
			name: "negative budget",
			mutate: func(doc *baselineDoc) {
				doc.Budgets["ctx"]["ctx-plain-missing"] = -1
			},
		},
		{
			name: "missing baseline class",
			mutate: func(doc *baselineDoc) {
				delete(doc.Budgets["ctx"], audit.CtxVoid)
			},
		},
		{
			name: "extra non-baseline class",
			mutate: func(doc *baselineDoc) {
				doc.Budgets["ctx"][audit.CtxUnknown] = 1
			},
		},
		{
			name: "attempt to budget a zero-tolerance class",
			mutate: func(doc *baselineDoc) {
				doc.Budgets["mutex"] = map[string]int{audit.MuNoUnlock: 1}
			},
		},
		{
			name: "unknown rule",
			mutate: func(doc *baselineDoc) {
				delete(doc.Budgets, "mutex")
				doc.Budgets["go"] = map[string]int{audit.GoDetached: 1}
			},
		},
	}
	for _, tc := range mutations {
		t.Run(tc.name, func(t *testing.T) {
			doc := embeddedBaselineDoc(t)
			tc.mutate(&doc)
			raw, err := marshalBaseline(doc)
			if err != nil {
				t.Fatalf("marshal mutated baseline: %v", err)
			}
			if _, err := loadThresholds(raw); err == nil {
				t.Fatal("loadThresholds accepted an invalid baseline")
			}
		})
	}

	rawCases := []struct {
		name string
		raw  []byte
	}{
		{
			name: "invalid JSON",
			raw:  []byte(`{`),
		},
		{
			name: "unknown field",
			raw:  []byte(`{"version":1,"budgets":{},"unexpected":true}`),
		},
		{
			name: "trailing JSON document",
			raw:  append(append([]byte{}, embeddedBaselines...), []byte("\n{}")...),
		},
	}
	for _, tc := range rawCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := loadThresholds(tc.raw); err == nil {
				t.Fatal("loadThresholds accepted malformed baseline JSON")
			}
		})
	}
}

func sitesFromCounts(counts map[string]map[string]int) map[string][]audit.Site {
	sitesByRule := make(map[string][]audit.Site, len(counts))
	for rule, classes := range counts {
		for class, n := range classes {
			for i := 0; i < n; i++ {
				sitesByRule[rule] = append(sitesByRule[rule], audit.Site{Classification: class})
			}
		}
	}
	return sitesByRule
}

func cloneCounts(in map[string]map[string]int) map[string]map[string]int {
	out := make(map[string]map[string]int, len(in))
	for rule, classes := range in {
		out[rule] = make(map[string]int, len(classes))
		for class, n := range classes {
			out[rule][class] = n
		}
	}
	return out
}

func TestMeasuredBaselineRoundTripAndGateTransitions(t *testing.T) {
	counts := map[string]map[string]int{
		"ctx": {
			audit.CtxPlainMissing: 4,
			audit.CtxVoid:         2,
		},
		"fd": {
			audit.FDUnknown:       0,
			audit.FDExplicitClose: 1,
		},
		"mutex": {
			audit.MuExplicitUnlock: 3,
		},
		"sql": {
			audit.SQLUnknown: 5,
			audit.SQLFmtSafe: 6,
			audit.SQLConst:   7,
		},
	}

	doc := measuredBaseline(sitesFromCounts(counts))
	raw1, err := marshalBaseline(doc)
	if err != nil {
		t.Fatalf("marshal baseline: %v", err)
	}
	raw2, err := marshalBaseline(measuredBaseline(sitesFromCounts(counts)))
	if err != nil {
		t.Fatalf("marshal baseline again: %v", err)
	}
	if !bytes.Equal(raw1, raw2) {
		t.Fatal("baseline serialization is not deterministic")
	}
	if len(raw1) == 0 || raw1[len(raw1)-1] != '\n' {
		t.Fatal("baseline output must end with a newline")
	}
	thresholds, err := loadThresholds(raw1)
	if err != nil {
		t.Fatalf("reload measured baseline: %v", err)
	}
	for rule, classes := range counts {
		for class, want := range classes {
			if thresholds[rule][class] != want {
				t.Fatalf("thresholds[%s][%s] = %d, want %d", rule, class, thresholds[rule][class], want)
			}
		}
	}

	path := filepath.Join(t.TempDir(), "baselines.json")
	if err := writeBaselineFile(path, doc); err != nil {
		t.Fatalf("writeBaselineFile: %v", err)
	}
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read written baseline: %v", err)
	}
	if !bytes.Equal(written, raw1) {
		t.Fatal("written baseline bytes differ from deterministic marshal")
	}

	rules := allRules()
	gate := func(sites map[string][]audit.Site, thresholds map[string]map[string]int) int {
		var rc int
		_ = captureStderr(t, func() {
			rc = gateExitCode(rules, sites, thresholds)
		})
		return rc
	}

	if rc := gate(sitesFromCounts(counts), thresholds); rc != 0 {
		t.Fatalf("gate at committed baseline = %d, want 0", rc)
	}

	reduced := cloneCounts(counts)
	reduced["ctx"][audit.CtxPlainMissing] = 3
	if rc := gate(sitesFromCounts(reduced), thresholds); rc != 0 {
		t.Fatalf("gate after baseline reduction = %d, want 0", rc)
	}

	grown := cloneCounts(counts)
	grown["ctx"][audit.CtxPlainMissing] = 5
	if rc := gate(sitesFromCounts(grown), thresholds); rc != 1 {
		t.Fatalf("gate after unexpected growth = %d, want 1", rc)
	}

	updatedRaw, err := marshalBaseline(measuredBaseline(sitesFromCounts(grown)))
	if err != nil {
		t.Fatalf("marshal updated baseline: %v", err)
	}
	updated, err := loadThresholds(updatedRaw)
	if err != nil {
		t.Fatalf("reload updated baseline: %v", err)
	}
	if updated["ctx"][audit.CtxPlainMissing] != 5 {
		t.Fatalf("updated baseline = %d, want 5", updated["ctx"][audit.CtxPlainMissing])
	}
	if rc := gate(sitesFromCounts(grown), updated); rc != 0 {
		t.Fatalf("gate after deliberate baseline update = %d, want 0", rc)
	}
}

func TestGateFixtureNegativeControl(t *testing.T) {
	root := t.TempDir()
	rules := allRules()
	scan := func() map[string][]audit.Site {
		return audit.Run([]string{root}, false, rules)
	}
	gate := func(sites map[string][]audit.Site, thresholds map[string]map[string]int) int {
		var rc int
		_ = captureStderr(t, func() {
			rc = gateExitCode(rules, sites, thresholds)
		})
		return rc
	}
	thresholdsFrom := func(sites map[string][]audit.Site) map[string]map[string]int {
		raw, err := marshalBaseline(measuredBaseline(sites))
		if err != nil {
			t.Fatalf("marshal measured baseline: %v", err)
		}
		out, err := loadThresholds(raw)
		if err != nil {
			t.Fatalf("load measured baseline: %v", err)
		}
		return out
	}

	emptySites := scan()
	baseline := thresholdsFrom(emptySites)
	if rc := gate(emptySites, baseline); rc != 0 {
		t.Fatalf("empty fixture gate = %d, want 0", rc)
	}

	fixture := `package fixture

func one(db interface{}) {
	q := build()
	db.Exec(q)
}

func build() string { return "SELECT 1" }
`
	if err := os.WriteFile(filepath.Join(root, "fixture.go"), []byte(fixture), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	withSite := scan()
	if reflect.DeepEqual(measuredBaseline(withSite), measuredBaseline(emptySites)) {
		t.Fatal("negative-control fixture produced no counted baseline site")
	}
	if rc := gate(withSite, baseline); rc != 1 {
		t.Fatalf("gate with new counted site and unchanged budget = %d, want 1", rc)
	}

	updated := thresholdsFrom(withSite)
	if rc := gate(withSite, updated); rc != 0 {
		t.Fatalf("gate after deliberate baseline update = %d, want 0", rc)
	}

	if err := os.Remove(filepath.Join(root, "fixture.go")); err != nil {
		t.Fatalf("remove fixture: %v", err)
	}
	if rc := gate(scan(), updated); rc != 0 {
		t.Fatalf("gate after removal (baseline reduction) = %d, want 0", rc)
	}
}
