package audit

import (
	"io"
	"os"
	"strings"
	"testing"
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

func TestRunGateFixedBudgets(t *testing.T) {
	cases := []struct {
		name       string
		check      GateCheck
		want       int
		wantStatus string
	}{
		{
			name:       "growth above fixed budget fails",
			check:      GateCheck{Name: "class", Actual: 4, Threshold: 3},
			want:       1,
			wantStatus: "FAIL",
		},
		{
			name:       "at fixed budget passes",
			check:      GateCheck{Name: "class", Actual: 3, Threshold: 3},
			want:       0,
			wantStatus: "ok",
		},
		{
			name:       "reduction below fixed budget passes",
			check:      GateCheck{Name: "class", Actual: 2, Threshold: 3},
			want:       0,
			wantStatus: "ok",
		},
		{
			name:       "zero tolerance at zero passes",
			check:      GateCheck{Name: "class", Actual: 0, Threshold: 0},
			want:       0,
			wantStatus: "ok",
		},
		{
			name:       "zero tolerance growth fails",
			check:      GateCheck{Name: "class", Actual: 1, Threshold: 0},
			want:       1,
			wantStatus: "FAIL",
		},
		{
			name:       "negative threshold fails closed",
			check:      GateCheck{Name: "class", Actual: 0, Threshold: -1},
			want:       1,
			wantStatus: "FAIL (negative threshold)",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var rc int
			stderr := captureStderr(t, func() {
				rc = RunGate("fixture", []GateCheck{tc.check})
			})
			if rc != tc.want {
				t.Fatalf("RunGate rc = %d, want %d\n%s", rc, tc.want, stderr)
			}
			if !strings.Contains(stderr, tc.wantStatus) {
				t.Fatalf("stderr missing %q:\n%s", tc.wantStatus, stderr)
			}
		})
	}
}

// TestRuleGateChecksNeverSelfRatchet is the regression lock for #255: a
// threshold supplied in the max map must be used verbatim, never replaced by
// the measured count. Before the fix every rule called ResolveRatchet, which
// rewrote negative thresholds to Actual so an increase could never fail.
func TestRuleGateChecksNeverSelfRatchet(t *testing.T) {
	rules := []Rule{
		NewScansRule(),
		NewClosesRule(),
		NewTXRule(),
		NewCtxRule(),
		NewGoRule(),
		NewMutexRule(),
		NewSQLRule(),
		NewFDRule(),
		NewImportsRule(),
	}
	for _, r := range rules {
		t.Run(r.Name(), func(t *testing.T) {
			classes := r.GateChecks(nil, map[string]int{})
			if len(classes) == 0 {
				t.Fatal("rule returned no gate checks")
			}
			var sites []Site
			max := map[string]int{}
			counts := map[string]int{}
			for i, c := range classes {
				if c.Threshold != 0 {
					t.Fatalf("missing budget for %s resolved to %d, want 0 (fail closed)", c.Name, c.Threshold)
				}
				max[c.Name] = i + 2
				counts[c.Name] = i + 5
				for j := 0; j < counts[c.Name]; j++ {
					sites = append(sites, Site{Classification: c.Name})
				}
			}
			got := r.GateChecks(sites, max)
			if len(got) != len(classes) {
				t.Fatalf("got %d checks, want %d", len(got), len(classes))
			}
			for _, c := range got {
				if c.Actual != counts[c.Name] {
					t.Fatalf("%s: actual = %d, want %d", c.Name, c.Actual, counts[c.Name])
				}
				if c.Threshold != max[c.Name] {
					t.Fatalf("%s: threshold = %d, want fixed budget %d (actual %d)",
						c.Name, c.Threshold, max[c.Name], c.Actual)
				}
				if c.Actual <= c.Threshold {
					t.Fatalf("%s: fixture must exceed budget: actual=%d threshold=%d",
						c.Name, c.Actual, c.Threshold)
				}
			}
		})
	}
}
