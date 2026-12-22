// cmd/mpm-lint — the consolidated static analyzer.
//
// Replaces the eight standalone audit binaries (audit-scans, audit-closes,
// audit-tx, audit-ctx, audit-go, audit-mutex, audit-sql, audit-fd). Every
// rule's classification logic now lives in internal/audit and shares one
// walk: each .go file under the roots is parsed exactly once, and all
// selected rules run concurrently over the same ASTs.
//
// Report and gate output match the old binaries class-for-class:
//
//	mpm-lint                          # markdown report, all rules, stdout
//	mpm-lint --rule=sql,fd            # only the named rules
//	mpm-lint --json                   # JSON document on stdout
//	mpm-lint --gate                   # exit non-zero when a class exceeds
//	                                  # its threshold (stderr verdict)
//	mpm-lint --roots=a,b              # comma-separated root dirs
//	mpm-lint --include-tests          # also scan _test.go files
//
// Threshold flags follow the old per-auditor flag names, namespaced by
// rule: --max-<rule>-<class> (e.g. --max-sql-built, --max-fd-no-close).
// Zero-tolerance classes default to 0. Review classes whose legacy debt is
// grandfathered carry explicit fixed budgets from the committed
// baselines.json file (embedded below); thresholds never resolve to the
// measured count. --gate fails when a class exceeds its fixed budget and
// fails closed on any negative threshold.
//
// Update a review-class budget deliberately with:
//
//	go run ./cmd/mpm-lint --write-baseline cmd/mpm-lint/baselines.json
//
// and commit the reviewed baselines.json diff alongside the code change.
//
// The pre-commit hook runs `mpm-lint --gate` instead of the six separate
// audit gates; --rule is not needed there since all rules gate by default.
package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/flowbyte-com/mpm/internal/audit"
)

//go:embed baselines.json
var embeddedBaselines []byte

const baselineVersion = 1

// baselineClasses is the exact inventory of review classes whose fixed
// budgets are committed in baselines.json. Before #255 these classes used a
// -1 sentinel and ResolveRatchet replaced the threshold with the measured
// count, so growth never failed. Zero-tolerance classes are intentionally
// absent: they live in fixedThresholds and cannot be raised through the
// baseline file.
var baselineClasses = map[string][]string{
	"ctx": {
		audit.CtxPlainMissing,
		audit.CtxVoid,
	},
	"fd": {
		audit.FDUnknown,
		audit.FDExplicitClose,
	},
	"mutex": {
		audit.MuExplicitUnlock,
	},
	"sql": {
		audit.SQLUnknown,
		audit.SQLFmtSafe,
		audit.SQLConst,
	},
}

// fixedThresholds are the non-baseline defaults. Zero-tolerance fatal
// classes stay at 0; the two pre-existing fixed exceptions stay at 1.
// Keyed rule -> class -> fixed budget.
var fixedThresholds = map[string]map[string]int{
	"scans": {
		audit.ClassSilentContinue: 1,
		audit.ClassFakeHardFail:   0,
		audit.ClassNoCheck:        0,
	},
	"closes": {
		audit.QClassNoClose:       0,
		audit.QClassRowsDiscarded: 0,
		audit.QClassLoopDefer:     0,
		audit.QClassUnknown:       0,
	},
	"tx": {
		audit.TXClassExplicitRollback: 0,
		audit.TXClassCommitOnly:       0,
		audit.TXClassNoRollback:       0,
		audit.TXClassUnknown:          1,
	},
	"ctx": {
		audit.CtxInScopeDrop: 0,
		audit.CtxUnknown:     0,
	},
	"go": {
		audit.GoDetached: 0,
		audit.GoUnknown:  0,
	},
	"mutex": {
		audit.MuNoUnlock: 0,
		audit.MuUnknown:  0,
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

// baselineDoc is the committed baselines.json shape.
type baselineDoc struct {
	Version int                       `json:"version"`
	Budgets map[string]map[string]int `json:"budgets"`
}

// loadThresholds validates the committed baseline document and merges its
// fixed budgets with the hard-coded fixedThresholds. Review classes in
// baselineClasses must carry an explicit non-negative budget; unexpected
// rules or classes are rejected so the baseline cannot silently weaken a
// zero-tolerance check.
func loadThresholds(raw []byte) (map[string]map[string]int, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var doc baselineDoc
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("decode baselines.json: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, fmt.Errorf("baselines.json: trailing data after document")
	}
	if doc.Version != baselineVersion {
		return nil, fmt.Errorf("baselines.json: unsupported version %d (want %d)", doc.Version, baselineVersion)
	}
	if len(doc.Budgets) != len(baselineClasses) {
		return nil, fmt.Errorf("baselines.json: %d rules, want exactly %d", len(doc.Budgets), len(baselineClasses))
	}
	defaults := make(map[string]map[string]int, len(fixedThresholds))
	for rule, classes := range fixedThresholds {
		defaults[rule] = make(map[string]int, len(classes)+len(baselineClasses[rule]))
		for class, budget := range classes {
			defaults[rule][class] = budget
		}
	}
	for rule, wanted := range baselineClasses {
		budgets, ok := doc.Budgets[rule]
		if !ok {
			return nil, fmt.Errorf("baselines.json: missing rule %q", rule)
		}
		if len(budgets) != len(wanted) {
			return nil, fmt.Errorf("baselines.json: rule %q has %d classes, want %d", rule, len(budgets), len(wanted))
		}
		allowed := make(map[string]bool, len(wanted))
		for _, class := range wanted {
			allowed[class] = true
		}
		for class, budget := range budgets {
			if !allowed[class] {
				return nil, fmt.Errorf("baselines.json: %s/%s is not a baseline-backed review class", rule, class)
			}
			if budget < 0 {
				return nil, fmt.Errorf("baselines.json: %s/%s budget %d is negative", rule, class, budget)
			}
			if _, exists := defaults[rule][class]; exists {
				return nil, fmt.Errorf("baselines.json: %s/%s duplicates a fixed threshold", rule, class)
			}
			defaults[rule][class] = budget
		}
		for _, class := range wanted {
			if _, ok := budgets[class]; !ok {
				return nil, fmt.Errorf("baselines.json: missing budget for %s/%s", rule, class)
			}
		}
	}
	return defaults, nil
}

// measuredBaseline turns the current measured counts of every
// baseline-backed review class into a baseline document. It never touches
// zero-tolerance classes, so --write-baseline cannot raise a fatal rule.
func measuredBaseline(sitesByRule map[string][]audit.Site) baselineDoc {
	doc := baselineDoc{
		Version: baselineVersion,
		Budgets: make(map[string]map[string]int, len(baselineClasses)),
	}
	for rule, classes := range baselineClasses {
		counts := audit.CountByClass(sitesByRule[rule])
		doc.Budgets[rule] = make(map[string]int, len(classes))
		for _, class := range classes {
			doc.Budgets[rule][class] = counts[class]
		}
	}
	return doc
}

// marshalBaseline renders a baseline document deterministically: sorted
// keys, two-space indent, trailing newline.
func marshalBaseline(doc baselineDoc) ([]byte, error) {
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// writeBaselineFile validates and writes a baseline document. The document
// must reload cleanly, so an update can never commit an unusable baseline.
func writeBaselineFile(path string, doc baselineDoc) error {
	data, err := marshalBaseline(doc)
	if err != nil {
		return err
	}
	if _, err := loadThresholds(data); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// allRules builds the rule set in the canonical order.
func allRules() []audit.Rule {
	return []audit.Rule{
		audit.NewScansRule(),
		audit.NewClosesRule(),
		audit.NewTXRule(),
		audit.NewCtxRule(),
		audit.NewGoRule(),
		audit.NewMutexRule(),
		audit.NewSQLRule(),
		audit.NewFDRule(),
		audit.NewImportsRule(),
	}
}

// gateExitCode applies the explicit thresholds to the scanned sites, one
// rule at a time, and returns 0 (pass) or 1 (fail).
func gateExitCode(rules []audit.Rule, sitesByRule map[string][]audit.Site, thresholds map[string]map[string]int) int {
	exitCode := 0
	for _, r := range rules {
		max := map[string]int{}
		for class, budget := range thresholds[r.Name()] {
			max[class] = budget
		}
		checks := r.GateChecks(sitesByRule[r.Name()], max)
		if audit.RunGate(r.Name(), checks) != 0 {
			exitCode = 1
		}
	}
	return exitCode
}

func main() {
	defaults, err := loadThresholds(embeddedBaselines)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mpm-lint: %v\n", err)
		os.Exit(1)
	}

	var (
		jsonOut       = flag.Bool("json", false, "emit JSON document instead of markdown")
		includeTests  = flag.Bool("include-tests", false, "scan _test.go files too")
		rootsFlag     = flag.String("roots", "internal,cmd", "comma-separated root dirs to walk")
		jsonSidecar   = flag.String("json-out", "", "if set, also write JSON to this path")
		gate          = flag.Bool("gate", false, "exit non-zero when a class exceeds its threshold")
		rulesFlag     = flag.String("rule", "", "comma-separated rule names to run (default: all)")
		writeBaseline = flag.String("write-baseline", "", "write measured fixed budgets for baseline-backed review classes to this path and exit")
	)

	// Per-class threshold flags, namespaced by rule and replicating the old
	// per-auditor flags (--max-sql-built, --max-fd-no-close, ...). Class
	// names that already carry the rule prefix (tx-*, sql-*, ...) get the
	// prefix stripped so flags stay readable: --max-tx-commit-only.
	thresholdFlags := map[string]map[string]*int{}
	for rule, classes := range defaults {
		thresholdFlags[rule] = make(map[string]*int, len(classes))
		for class := range classes {
			tail := strings.TrimPrefix(class, rule+"-")
			name := "max-" + rule + "-" + tail
			thresholdFlags[rule][class] = flag.Int(name, defaults[rule][class], "threshold for "+class)
		}
	}

	flag.Parse()

	roots := strings.Split(*rootsFlag, ",")
	for i := range roots {
		roots[i] = strings.TrimSpace(roots[i])
	}

	rules := allRules()
	if *rulesFlag != "" {
		selected := map[string]bool{}
		for _, n := range strings.Split(*rulesFlag, ",") {
			selected[strings.TrimSpace(n)] = true
		}
		var filtered []audit.Rule
		for _, r := range rules {
			if selected[r.Name()] {
				filtered = append(filtered, r)
			}
		}
		rules = filtered
	}

	if *writeBaseline != "" {
		// A baseline update must measure the same universe the default gate
		// checks, and must be a deliberate standalone mode.
		explicitOverride := false
		flag.Visit(func(f *flag.Flag) {
			if strings.HasPrefix(f.Name, "max-") {
				explicitOverride = true
			}
		})
		if *gate || *jsonOut || *jsonSidecar != "" || *rulesFlag != "" || *includeTests || *rootsFlag != "internal,cmd" || explicitOverride {
			fmt.Fprintln(os.Stderr, "mpm-lint: --write-baseline is a standalone mode and does not accept --gate, --json, --json-out, --rule, --include-tests, --roots or --max-* overrides")
			os.Exit(2)
		}
		sitesByRule := audit.Run(roots, false, rules)
		doc := measuredBaseline(sitesByRule)
		if err := writeBaselineFile(*writeBaseline, doc); err != nil {
			fmt.Fprintf(os.Stderr, "mpm-lint: write baseline %s: %v\n", *writeBaseline, err)
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "mpm-lint: wrote fixed review-class baselines to %s\n", *writeBaseline)
		return
	}

	sitesByRule := audit.Run(roots, *includeTests, rules)

	if *jsonOut {
		emitJSON(os.Stdout, sitesByRule)
	} else {
		for _, r := range rules {
			r.EmitMarkdown(os.Stdout, sitesByRule[r.Name()])
		}
	}

	if *jsonSidecar != "" {
		f, err := os.Create(*jsonSidecar)
		if err != nil {
			fmt.Fprintf(os.Stderr, "mpm-lint: create %s: %v\n", *jsonSidecar, err)
			os.Exit(1)
		}
		emitJSON(f, sitesByRule)
		f.Close()
		fmt.Fprintf(os.Stderr, "mpm-lint: wrote JSON to %s\n", *jsonSidecar)
	}

	if *gate {
		thresholds := make(map[string]map[string]int, len(defaults))
		for rule, classes := range defaults {
			thresholds[rule] = make(map[string]int, len(classes))
			for class := range classes {
				thresholds[rule][class] = *thresholdFlags[rule][class]
			}
		}
		os.Exit(gateExitCode(rules, sitesByRule, thresholds))
	}
}

// emitJSON writes the per-rule document: {"<rule>": {total, sites}, ...}.
func emitJSON(w *os.File, sitesByRule map[string][]audit.Site) {
	doc := map[string]any{}
	for rule, sites := range sitesByRule {
		doc[rule] = struct {
			Total int          `json:"total"`
			Sites []audit.Site `json:"sites"`
		}{Total: len(sites), Sites: sites}
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(doc)
}
