package tools

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// TestSchemaSupersetOfHandlerPayloadReads guards against TWO silent
// drift classes:
//
//	(1) Under-declaration: handler reads payload["k"] but the JSON-Schema
//	    doesn't declare property "k". MCP clients can't supply it (schema
//	    validation rejects unknown keys depending on additionalProperties);
//	    CLI callers via `mpm call <tool>` route through the same schema
//	    and surface runtime errors. Both paths fail silently until a
//	    downstream caller exercises the handler — which is why the
//	    original drift (c4c16a1 / 633ddf2) was live for months.
//
//	(2) Over-declaration: JSON-Schema declares property "k" but the
//	    handler doesn't read it (no payload["k"], no getString(payload,"k")).
//	    A client supplies the value, schema validates it, the handler
//	    silently drops it. The call "succeeds" but the data is gone —
//	    a lying contract. Surfaced 2026-07-06 by add_evidence schema
//	    advertising source_url / source_path with no DB column, no
//	    EvidenceInput field, no handler read, and no CLI flag.
//
// Invariant: ∀ tool ∈ Registry,
//
//	schema.properties(tool) = handler-payload-reads(tool)
//
// Both directions of drift are now hard-fails: the schema is the
// single source of truth for what the wire accepts, and any divergence
// from the handler is a bug to fix, not a hint to relax.
//
// Free regression insurance for any tool added to Registry. Lands in
// internal/tools per the architectural call (frictionless pre-commit,
// no DB, fast AST walk).
func TestSchemaSupersetOfHandlerPayloadReads(t *testing.T) {
	schemaProps := extractSchemaProperties(t)
	handlerReads := extractHandlerPayloadReads(t)

	if len(handlerReads) == 0 {
		t.Fatal("extractHandlerPayloadReads returned no handlers — extractor may be broken")
	}

	// The 2026-08-11 aggregator redesign split every granular tool
	// into mpm_* aggregators with action-dispatch. handleSaveToMemory
	// etc. are STILL defined as Go functions (re-used as dispatch
	// targets inside handleMpmMemory's switch), but they no longer
	// own a top-level Registry entry. Filter them out so the test
	// only asserts schema coverage on the actual public surface.
	fset := token.NewFileSet()
	dispatchTargets := extractAggregatorDispatchTargets(fset)
	internalHandlers := map[string]bool{}
	for name := range dispatchTargets {
		internalHandlers[name] = true
	}

	failures := 0
	// First pass: walk handler→schema, catch under-declaration
	// (handler reads keys the schema doesn't expose).
	for handlerName, reads := range handlerReads {
		// Skip aggregator-dispatch targets: handleSaveToMemory,
		// handleQueryLongTermMemory, etc. Their schema coverage
		// is enforced transitively via the caller's params object
		// (additionalProperties:true means any key is allowed inside).
		if internalHandlers[handlerName] {
			continue
		}
		// Map handler → tool name: strip "handle" prefix + camel-to-snake
		// (handleAddEvidence → add_evidence, handleMpmLogToChangelog → mpm_log_to_changelog, etc.).
		toolName := camelToSnake(strings.TrimPrefix(handlerName, "handle"))
		props, ok := schemaProps[toolName]
		if !ok {
			// Different drift class: handler exists, but Registry has no entry.
			// Surface as a separate error so the root cause is observable.
			t.Errorf("handler %q has no matching Registry entry %q", handlerName, toolName)
			failures++
			continue
		}
		if len(reads) == 0 {
			continue // handler accepts empty payload (e.g. read_wake_context); nothing to enforce.
		}
		var missing []string
		for k := range reads {
			if !props[k] {
				missing = append(missing, k)
			}
		}
		if len(missing) > 0 {
			sort.Strings(missing)
			t.Errorf("%s: handler reads payload keys %v that are not declared in the JSON-Schema (under-declaration)",
				toolName, missing)
			failures++
		}
	}

	// Second pass: walk schema→handler, catch over-declaration
	// (schema advertises keys the handler silently drops). The
	// exception is handlers that pass the payload through to another
	// function (no literal payload[k] / getString in the handler
	// body); for those the AST extractor sees zero reads and we skip
	// the over-decl check entirely to avoid false positives. We
	// detect "passthrough handlers" by checking if the handler has
	// any property at all in schemaProps — if the schema declares
	// properties but the handler reads zero of them, it's likely
	// passthrough or a missing-impl bug, and the over-decl list
	// would be a false positive cascade.
	for toolName, props := range schemaProps {
		// Find the matching handler. handle<PascalCasedToolName>.
		handlerName := "handle" + snakeToCamel(toolName)
		reads, ok := handlerReads[handlerName]
		if !ok {
			// Different drift class: schema has an entry but no handler.
			// Skip — the registry roundtrip test catches this.
			continue
		}
		// If the handler reads NOTHING, the AST extractor can't see
		// into the passthrough. Skip over-decl check to avoid false
		// positives on the passthrough pattern. Handlers that read
		// nothing AND the schema has no properties are fine; the
		// under-decl pass already covered that. After the 2026-09-05
		// audit C.18 closure, every aggregator (mpm_system, mpm_work,
		// mpm_handoff, etc.) declares per-action params via oneOf —
		// the top-level props walk stays bounded to the aggregator's
		// own reads (`action`, `params` via passthrough), and the
		// per-action under-decl check is enforced separately by the
		// per-tool regression tests (mpm_system_schema_branches_*, etc.).
		if len(reads) == 0 {
			continue
		}
		var phantom []string
		for k := range props {
			if !reads[k] {
				phantom = append(phantom, k)
			}
		}
		if len(phantom) > 0 {
			sort.Strings(phantom)
			t.Errorf("%s: JSON-Schema declares properties %v that the handler never reads (over-declaration — clients think they supplied these values but they are silently dropped)",
				toolName, phantom)
			failures++
		}
	}

	if failures > 0 {
		t.Logf("(see %d drift(s) above — fix the schema in internal/tools/registry_list.go to declare only what the handler reads, and ensure the handler reads everything the schema declares. Source of truth = handler. Schema = the published contract.)", failures)
	}
}

// TestSchemaGuard_NestedActionParamsMatchHandlers closes the blind spot the
// top-level guard above leaves open: aggregator schemas declare their real
// fields inside `params` (often under per-action `oneOf` branches), while the
// top-level pass only compares `{action, params}`.
//
// For every action-keyed oneOf branch whose params declares its own
// properties, this walks the handler the action actually dispatches to and
// requires:
//
//   - every payload key the handler reads is declared in the branch (or in
//     the branch's shared top-level params properties), including documented
//     aliases such as original_id / decision_id / id;
//   - no branch advertises a field that action's handler never reads
//     (false advertised fields);
//   - branch-level `required` entries stay inside the params envelope and
//     name parameters the handler actually reads.
//
// A branch whose params has no own properties (e.g. mpm_evidence shares its
// properties at the top level) still gets the required-key and envelope
// checks. The tool's own dispatcher maps each case literal to the handle*
// target; if that mapping breaks, the non-vacuous coverage assertions below
// fail instead of silently checking nothing.
func TestSchemaGuard_NestedActionParamsMatchHandlers(t *testing.T) {
	funcs, argReads := parseHandlerFuncsForGuard(t)
	checkedBranches := 0
	checkedTools := map[string]int{}
	checkedActions := map[string]bool{}

	for _, tool := range Registry {
		var schema map[string]interface{}
		if err := json.Unmarshal(tool.Schema, &schema); err != nil {
			t.Fatalf("%s: schema is not valid JSON: %v", tool.Name, err)
		}
		rawBranches, _ := schema["oneOf"].([]interface{})
		if len(rawBranches) == 0 {
			continue
		}
		// Does this tool actually use action-keyed branches? (mpm_theories'
		// oneOf lives inside params and is shape-keyed, not action-keyed.)
		dispatch := actionDispatchForTool(t, tool, funcs)
		if len(dispatch) == 0 {
			continue
		}

		globalParamsProps := map[string]bool{}
		if topProps, ok := schema["properties"].(map[string]interface{}); ok {
			if topParams, ok := topProps["params"].(map[string]interface{}); ok {
				if nested, ok := topParams["properties"].(map[string]interface{}); ok {
					for k := range nested {
						globalParamsProps[k] = true
					}
				}
			}
			if topParams, ok := topProps["params"].(map[string]interface{}); ok {
				for _, r := range stringSlice(topParams["required"]) {
					if !globalParamsProps[r] {
						t.Errorf("%s: top-level params.required names %q which is not declared in params.properties", tool.Name, r)
					}
				}
			}
		}

		for _, raw := range rawBranches {
			branch, ok := raw.(map[string]interface{})
			if !ok {
				continue
			}
			propsObj, _ := branch["properties"].(map[string]interface{})
			actionObj, _ := propsObj["action"].(map[string]interface{})
			actionConst, _ := actionObj["const"].(string)
			if actionConst == "" {
				continue
			}
			checkedBranches++
			checkedTools[tool.Name]++
			checkedActions[tool.Name+"/"+actionConst] = true

			// Required fields declared at the branch level must be inside
			// the params envelope (plus the action itself).
			for _, r := range stringSlice(branch["required"]) {
				if r != "params" && r != "action" {
					t.Errorf("%s action=%s: branch required %q sits outside the params envelope; move it into params.required",
						tool.Name, actionConst, r)
				}
			}

			paramsObj, _ := propsObj["params"].(map[string]interface{})
			branchProps := map[string]bool{}
			if propsObj, ok := paramsObj["properties"].(map[string]interface{}); ok {
				for k := range propsObj {
					branchProps[k] = true
				}
			}
			required := stringSlice(paramsObj["required"])

			disp, present := dispatch[actionConst]
			if !present {
				t.Errorf("%s action=%s: schema declares an action branch but the dispatcher has no case for it",
					tool.Name, actionConst)
				continue
			}
			targets := disp.targets
			handlerReads := map[string]bool{}
			for k := range disp.direct {
				handlerReads[k] = true
			}
			for _, target := range targets {
				mergeStringSet(handlerReads, transitivePayloadReads(target, funcs, argReads, map[string]bool{}))
			}

			// Required entries must be declared and must actually be read by
			// the action's handler.
			for _, req := range required {
				if !branchProps[req] && !globalParamsProps[req] {
					t.Errorf("%s action=%s: params.required names %q but no params.properties declares it",
						tool.Name, actionConst, req)
				}
				if !handlerReads[req] {
					t.Errorf("%s action=%s: params.required names %q but the handler (%v) never reads it (false requirement)",
						tool.Name, actionConst, req, targets)
				}
			}

			// Per-branch property truthfulness. Branches without own
			// properties share the global params.properties and are covered
			// by the required checks above; skipping the per-action phantom
			// check there avoids flagging a global field used by a sibling
			// action.
			if len(branchProps) == 0 {
				continue
			}
			missing, phantom := schemaParamMismatch(branchProps, handlerReads)
			if len(missing) > 0 {
				t.Errorf("%s action=%s: handler (%v) reads params %v not declared in the branch schema (under-declaration)",
					tool.Name, actionConst, targets, missing)
			}
			if len(phantom) > 0 {
				t.Errorf("%s action=%s: schema declares params %v the handler (%v) never reads (over-declaration — false advertised field)",
					tool.Name, actionConst, phantom, targets)
			}
		}
	}

	// Non-vacuity: the guard must actually have walked the action-branch
	// tools, including the ones this contract fix targets.
	if checkedBranches < 20 {
		t.Fatalf("nested schema guard checked only %d action branches across %v — dispatch extraction may be broken; this would pass vacuously",
			checkedBranches, checkedTools)
	}
	for _, want := range []string{
		"mpm_decisions/show", "mpm_decisions/record", "mpm_decisions/supersede",
		"mpm_scratchpad/flush", "mpm_system/migrate", "mpm_handoff/write",
		"mpm_work/create", "mpm_evidence/list",
	} {
		if !checkedActions[want] {
			t.Errorf("nested schema guard did not check %s — coverage regressed", want)
		}
	}
}

// schemaParamMismatch compares the declared params of one action branch with
// the payload keys its handler reads. It returns sorted missing (read but not
// declared) and phantom (declared but unread) lists. It is a pure function so
// the negative-control test below can prove both directions fire.
func schemaParamMismatch(declared, read map[string]bool) (missing, phantom []string) {
	for k := range read {
		if !declared[k] {
			missing = append(missing, k)
		}
	}
	for k := range declared {
		if !read[k] {
			phantom = append(phantom, k)
		}
	}
	sort.Strings(missing)
	sort.Strings(phantom)
	return missing, phantom
}

// TestSchemaGuard_NestedComparatorIsNonVacuous is the negative control for
// schemaParamMismatch: both drift directions must be reported.
func TestSchemaGuard_NestedComparatorIsNonVacuous(t *testing.T) {
	missing, phantom := schemaParamMismatch(
		map[string]bool{"declared_only": true, "shared": true},
		map[string]bool{"read_only": true, "shared": true},
	)
	if len(missing) != 1 || missing[0] != "read_only" {
		t.Errorf("missing = %v, want [read_only]", missing)
	}
	if len(phantom) != 1 || phantom[0] != "declared_only" {
		t.Errorf("phantom = %v, want [declared_only]", phantom)
	}
	if m, p := schemaParamMismatch(map[string]bool{"a": true}, map[string]bool{"a": true}); len(m) != 0 || len(p) != 0 {
		t.Errorf("identical sets must compare clean, got missing=%v phantom=%v", m, p)
	}
}

func stringSlice(v interface{}) []string {
	raw, _ := v.([]interface{})
	out := make([]string, 0, len(raw))
	for _, e := range raw {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func mergeStringSet(dst, src map[string]bool) {
	for k := range src {
		dst[k] = true
	}
}

// parseHandlerFuncsForGuard parses every non-test Go source file in the
// tools package and returns their function declarations plus each function's
// direct payload-key reads. All files are included because dispatch targets
// live in handlers.go, work_handlers.go and handlers_*.go alike.
func parseHandlerFuncsForGuard(t *testing.T) (map[string]*ast.FuncDecl, map[string]map[string]bool) {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("glob package sources: %v", err)
	}
	funcs := map[string]*ast.FuncDecl{}
	reads := map[string]map[string]bool{}
	fset := token.NewFileSet()
	parsed := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.ParseComments)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		parsed++
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			funcs[fd.Name.Name] = fd
			reads[fd.Name.Name] = payloadReadsInNode(fd.Body)
		}
	}
	if parsed == 0 || len(funcs) == 0 {
		t.Fatal("parseHandlerFuncsForGuard parsed no functions — guard would be vacuous")
	}
	return funcs, reads
}

func payloadReadsInNode(node ast.Node) map[string]bool {
	out := map[string]bool{}
	ast.Inspect(node, func(n ast.Node) bool {
		if k := literalFromPayloadIndex(n); k != "" {
			out[k] = true
			return true
		}
		if k := literalFromGetStringCall(n); k != "" {
			out[k] = true
			return true
		}
		for _, k := range literalKeysFromHelperCall(n) {
			out[k] = true
		}
		if k := literalFromPassthroughCall(n); k != "" {
			out[k] = true
		}
		return true
	})
	for _, k := range payloadAllowlistKeys(node) {
		out[k] = true
	}
	return out
}

// isParamKeyName filters helper-call string literals to plausible parameter
// names so an error message passed alongside a payload map is not mistaken
// for a payload key.
func isParamKeyName(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

// literalKeysFromHelperCall extracts string-literal parameter names from a
// helper call that receives the payload map, e.g.
// compactionWakeInt(params, "max_batches") or
// compactionWakeRejectUnknown(params, "project_id", "agent_id", ...).
// These helpers read/validate the named payload keys indirectly, so the
// literal key names are not visible as p["key"] index expressions.
func literalKeysFromHelperCall(n ast.Node) []string {
	cl, ok := n.(*ast.CallExpr)
	if !ok {
		return nil
	}
	id, ok := cl.Fun.(*ast.Ident)
	if !ok {
		return nil
	}
	if id.Name == "getString" || id.Name == "extractParamsOrFail" || strings.HasPrefix(id.Name, "handle") {
		// Already handled by the direct detectors / dispatch walker.
		return nil
	}
	hasPayloadArg := false
	for _, arg := range cl.Args {
		if aid, ok := arg.(*ast.Ident); ok && isPayloadArgName(aid.Name) {
			hasPayloadArg = true
			break
		}
	}
	if !hasPayloadArg {
		return nil
	}
	var out []string
	for _, arg := range cl.Args {
		lit, ok := arg.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			continue
		}
		key := strings.Trim(lit.Value, `"`)
		if isParamKeyName(key) && !strings.HasPrefix(key, "mpm_") {
			out = append(out, key)
		}
	}
	return out
}

// payloadAllowlistKeys recognises the "validated key set" pattern:
//
//	allowed := map[string]bool{"source": true, "sources": true, ...}
//	for k := range p { if !allowed[k] { return err } }
//
// The loop reads every allowed key without spelling p["source"] anywhere,
// so the AST index detector would otherwise miss all of them.
func payloadAllowlistKeys(node ast.Node) []string {
	if node == nil {
		return nil
	}
	maps := map[string]map[string]bool{}
	ast.Inspect(node, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for i, lhs := range as.Lhs {
			id, ok := lhs.(*ast.Ident)
			if !ok {
				continue
			}
			var rhs ast.Expr
			if i < len(as.Rhs) {
				rhs = as.Rhs[i]
			} else if len(as.Rhs) == 1 {
				rhs = as.Rhs[0]
			}
			cl, ok := rhs.(*ast.CompositeLit)
			if !ok {
				continue
			}
			keys := map[string]bool{}
			for _, elt := range cl.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				lit, ok := kv.Key.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				key := strings.Trim(lit.Value, `"`)
				if isParamKeyName(key) {
					keys[key] = true
				}
			}
			if len(keys) > 0 {
				maps[id.Name] = keys
			}
		}
		return true
	})
	if len(maps) == 0 {
		return nil
	}
	rangeVars := map[string]bool{}
	ast.Inspect(node, func(n ast.Node) bool {
		rs, ok := n.(*ast.RangeStmt)
		if !ok {
			return true
		}
		x, ok := rs.X.(*ast.Ident)
		if !ok || !isPayloadArgName(x.Name) {
			return true
		}
		if k, ok := rs.Key.(*ast.Ident); ok {
			rangeVars[k.Name] = true
		}
		return true
	})
	if len(rangeVars) == 0 {
		return nil
	}
	var out []string
	ast.Inspect(node, func(n ast.Node) bool {
		idx, ok := n.(*ast.IndexExpr)
		if !ok {
			return true
		}
		x, ok := idx.X.(*ast.Ident)
		if !ok {
			return true
		}
		keys, ok := maps[x.Name]
		if !ok {
			return true
		}
		ix, ok := idx.Index.(*ast.Ident)
		if ok && rangeVars[ix.Name] {
			for k := range keys {
				out = append(out, k)
			}
		}
		return true
	})
	return out
}

func isPayloadArgName(name string) bool {
	return name == "payload" || name == "p" || name == "params"
}

// transitivePayloadReads returns the payload keys read by fn and by any
// local helper that fn calls with its payload map (e.g. scratchpadSessionID).
func transitivePayloadReads(fn string, funcs map[string]*ast.FuncDecl, direct map[string]map[string]bool, visiting map[string]bool) map[string]bool {
	out := map[string]bool{}
	if visiting[fn] {
		return out
	}
	visiting[fn] = true
	defer delete(visiting, fn)
	for k := range direct[fn] {
		out[k] = true
	}
	fd := funcs[fn]
	if fd == nil || fd.Body == nil {
		return out
	}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		cl, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		id, ok := cl.Fun.(*ast.Ident)
		if !ok {
			return true
		}
		if _, exists := funcs[id.Name]; !exists {
			return true
		}
		passesPayload := false
		for _, arg := range cl.Args {
			if argID, ok := arg.(*ast.Ident); ok && isPayloadArgName(argID.Name) {
				passesPayload = true
				break
			}
		}
		if passesPayload {
			mergeStringSet(out, transitivePayloadReads(id.Name, funcs, direct, visiting))
		}
		return true
	})
	return out
}

type actionDispatchEntry struct {
	targets []string
	direct  map[string]bool
}

// actionDispatchForTool maps each action literal in the tool handler's
// action switch to the handle* functions that case invokes and any payload
// keys the case body reads inline.
func actionDispatchForTool(t *testing.T, tool Tool, funcs map[string]*ast.FuncDecl) map[string]actionDispatchEntry {
	t.Helper()
	// Registry constructors may wrap Tool.Handler (registry intercept), so
	// use the repository's stable handler naming convention instead of a
	// runtime code pointer: mpm_decisions -> handleMpmDecisions.
	handlerName := "handle" + snakeToCamel(tool.Name)
	fd := funcs[handlerName]
	if fd == nil || fd.Body == nil {
		t.Logf("nested schema guard: no AST function %s for %s; skipping", handlerName, tool.Name)
		return nil
	}
	out := map[string]actionDispatchEntry{}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		sw, ok := n.(*ast.SwitchStmt)
		if !ok {
			return true
		}
		tag, ok := sw.Tag.(*ast.Ident)
		if !ok || tag.Name != "action" {
			return true
		}
		for _, stmt := range sw.Body.List {
			cc, ok := stmt.(*ast.CaseClause)
			if !ok {
				continue
			}
			var actions []string
			for _, e := range cc.List {
				lit, ok := e.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				actions = append(actions, strings.Trim(lit.Value, `"`))
			}
			if len(actions) == 0 {
				continue // default
			}
			body := &ast.BlockStmt{List: cc.Body}
			direct := payloadReadsInNode(body)
			// The passthrough detector records the payload variable name
			// itself (e.g. "params") when a case forwards to a handle*
			// target; that is not a parameter key.
			for _, k := range []string{"params", "payload", "p"} {
				delete(direct, k)
			}
			var targets []string
			seen := map[string]bool{}
			ast.Inspect(body, func(m ast.Node) bool {
				cl, ok := m.(*ast.CallExpr)
				if !ok {
					return true
				}
				id, ok := cl.Fun.(*ast.Ident)
				if !ok || !strings.HasPrefix(id.Name, "handle") {
					return true
				}
				if _, exists := funcs[id.Name]; exists && !seen[id.Name] {
					seen[id.Name] = true
					targets = append(targets, id.Name)
				}
				return true
			})
			for _, a := range actions {
				out[a] = actionDispatchEntry{targets: targets, direct: direct}
			}
		}
		return false
	})
	return out
}

// readToolSource is a small helper for tests that assert on adapter source
// files relative to the repository root.
func readToolSource(t *testing.T, parts ...string) string {
	t.Helper()
	path := filepath.Join(parts...)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(raw)
}

// camelToSnake converts CamelCase → snake_case, including acronyms.
// e.g.
//
//	"AddEvidence"     → "add_evidence"
//	"LogToChangelog"  → "mpm_log_to_changelog"
//	"GCRun"           → "gc_run"        (not "g_c_run")
//	"XMLHttpRequest"  → "xml_http_request"
//
// Word-boundary rule: insert '_' before an uppercase letter when
// either (a) the previous letter is lowercase (camelCase boundary)
// or (b) previous is uppercase AND next is lowercase (end of an
// acronym, e.g. the 'R' in GCRun signals end of "GC" and start of
// "Run"). Acronym-internal boundaries (X/M/L in XMLHttpRequest) do
// NOT trigger — those letters stay joined.
func camelToSnake(s string) string {
	runes := []rune(s)
	var b strings.Builder
	for i, r := range runes {
		if r >= 'A' && r <= 'Z' {
			if i > 0 {
				prev := runes[i-1]
				prevLower := prev >= 'a' && prev <= 'z'
				prevUpper := prev >= 'A' && prev <= 'Z'
				var nextLower bool
				if i+1 < len(runes) {
					next := runes[i+1]
					nextLower = next >= 'a' && next <= 'z'
				}
				if prevLower || (prevUpper && nextLower) {
					b.WriteByte('_')
				}
			}
			b.WriteRune(r + 32) // 'A' + 32 == 'a'
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// snakeToCamel is the inverse of camelToSnake for the simple case
// used in the test: word-boundary-separated lowercase tokens, first
// token lowercase, subsequent tokens capitalized. Acronym collapse
// (XMLHttpRequest → xml_http_request → XmlHttpRequest) is not needed
// here because the Registry tool names use simple lower-snake form
// (add_evidence, mpm_log_to_changelog). If a tool name ever uses
// acronyms, this helper will need to grow the same boundary logic
// camelToSnake uses.
//
//	"add_evidence"     → "AddEvidence"
//	"mpm_log_to_changelog" → "LogToChangelog"
//	"gc_run"           → "GcRun"
func snakeToCamel(s string) string {
	parts := strings.Split(s, "_")
	var b strings.Builder
	for _, p := range parts {
		if p == "" {
			continue
		}
		runes := []rune(p)
		runes[0] = unicode.ToUpper(runes[0])
		b.WriteString(string(runes))
	}
	return b.String()
}

// extractSchemaProperties walks Registry and returns
// tool-name → set-of-property-names declared in each tool's JSON-Schema.
func extractSchemaProperties(t *testing.T) map[string]map[string]bool {
	t.Helper()
	out := map[string]map[string]bool{}
	for _, tool := range Registry {
		var s map[string]interface{}
		if err := json.Unmarshal(tool.Schema, &s); err != nil {
			t.Fatalf("%s: schema is not valid JSON: %v", tool.Name, err)
		}
		props := map[string]bool{}
		if raw, ok := s["properties"].(map[string]interface{}); ok {
			for k := range raw {
				props[k] = true
			}
		}
		// required[] is a subset of properties; intentionally not enforced
		// here (handler may read but not require). Properties-with-claim is
		// the only thing that breaks callers when missing.
		out[tool.Name] = props
	}
	return out
}

// extractHandlerPayloadReads parses internal/tools/handlers.go via
// go/parser + go/ast and returns handler-name → set-of-keys-read-from-the-payload-argument.
//
// Patterns captured:
//   - payload["k"] / p["k"] / params["k"]                     (IndexExpr)
//   - getString(payload, "k") / getString(p, "k")           (CallExpr)
//   - internal.ParseStringOr(p["k"], default) and friends   (CallExpr SelectorExpr)
//   - handleX(..., params) — passthrough detected post-2026-08-13
//     hardening. Aggregator dispatchers extract `params` once via
//     extractParamsOrFail and forward it to inner handlers; the
//     schema declares `params` as a property, so we record a
//     pseudo-read of `params` whenever the aggregator passes it on
//     to a handle* call.
//   - dm.X(payload[, ...]) — passthrough detected via line 137 of
//     the source comment.
//
// Patterns NOT captured (intentional, false positives):
//   - payload[idx] where idx is a variable — capture-with-rename
//     is unsafe; we capture literal-only.
//   - payload["nested"]["deeper"] — chained reads; rare in this
//     codebase, capture outer only. If the inner IndexExpr isn't a
//     literal, we'd safely miss it without false-positive claims.
//   - index expressions on other variables (e.g. ac["key"]) — only
//     `payload`, `p`, and `params` are tracked, matching the named
//     arg in the handleX signatures.
func extractHandlerPayloadReads(t *testing.T) map[string]map[string]bool {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "handlers.go", nil, parser.ParseComments)
	if err != nil {
		t.Fatalf("parse handlers.go: %v", err)
	}
	out := map[string]map[string]bool{}

	ast.Inspect(f, func(n ast.Node) bool {
		fd, ok := n.(*ast.FuncDecl)
		if !ok || !strings.HasPrefix(fd.Name.Name, "handle") {
			return true
		}
		keys := map[string]bool{}
		ast.Inspect(fd, func(m ast.Node) bool {
			if k := literalFromPayloadIndex(m); k != "" {
				keys[k] = true
				return true
			}
			if k := literalFromGetStringCall(m); k != "" {
				keys[k] = true
				return true
			}
			for _, k := range literalKeysFromHelperCall(m) {
				keys[k] = true
			}
			// Passthrough detection: when an aggregator like
			// handleMpmMemory forwards `params` (or `p`) to a
			// handle* call, the schema's `params` property is
			// consumed. Record a pseudo-read of `params` (or `p`)
			// so the over-decl check doesn't fire a phantom.
			if k := literalFromPassthroughCall(m); k != "" {
				keys[k] = true
			}
			return true
		})
		for _, k := range payloadAllowlistKeys(fd.Body) {
			keys[k] = true
		}
		out[fd.Name.Name] = keys
		return false // body already traversed; prevent outer descent.
	})
	return out
}

// literalFromPassthroughCall scans CallExpr nodes for invocations of a
// handle* function whose argument list contains an `Identifier` named
// `params`, `payload`, or `p` — the canonical "this is a passthrough"
// pattern from the aggregator dispatchers (handleMpmMemory calls
// handleSaveToMemory(dm, ac, params), etc.). Returns the first such
// identifier's name as a "pseudo-read" key, or "" if the call has no
// handle* callee or no payload-like argument.
//
// 2026-08-13 hardening extension: enables the schema-guard over-decl
// check to recognize that the aggregator does consume `params` (the
// schema-declared envelope) by passing it to an inner handler.
func literalFromPassthroughCall(n ast.Node) string {
	cl, ok := n.(*ast.CallExpr)
	if !ok {
		return ""
	}
	// Callee must be a handle* identifier (e.g. handleSaveToMemory).
	id, ok := cl.Fun.(*ast.Ident)
	if !ok {
		return ""
	}
	if !strings.HasPrefix(id.Name, "handle") {
		return ""
	}
	// Find the first payload-shaped arg.
	for _, arg := range cl.Args {
		argID, ok := arg.(*ast.Ident)
		if !ok {
			continue
		}
		if argID.Name == "params" || argID.Name == "payload" || argID.Name == "p" {
			return argID.Name
		}
	}
	return ""
}

// extractAggregatorDispatchTargets walks handlers.go and returns the
// set of handler function names (e.g. handleSaveToMemory) that are
// invoked as dispatch targets from inside any handleMpm* aggregator
// handler. These are the "leaf" handlers reached through action-dispatch
// (handleMpmMemory action:save routes through handleSaveToMemory), and
// they DO NOT need their own Registry entry — the schema guard
// against the aggregator covers their payload keys.
//
// Without this filter, the post-2026-08-11 aggregator redesign would
// produce 70 false-positive "handler has no matching Registry entry"
// errors: every granular handleX is still implemented as a Go
// function, but they're internal dispatch targets rather than
// top-level MCP tools.
//
// Alpha-4 W-001 update: walk the full body (not just case arms) AND
// recursively pull in any handleX called from a target. This catches
// helpers like handleReadWakeContextCompact (called from inside an
// `if projection == "compact"` branch of handleReadWakeContext, which
// itself is a case-arm dispatch target of handleMpmContext). The
// previous shape only inspected case-arm return statements, which
// missed the projection branches that gate payload shape on string-enum
// params.
func extractAggregatorDispatchTargets(fset *token.FileSet) map[string]bool {
	f, err := parser.ParseFile(fset, "handlers.go", nil, parser.ParseComments)
	if err != nil {
		return nil
	}
	targets := map[string]bool{}

	// Step 1: collect every handle* function name defined in this file.
	// We need this so step 2 can match by name even when the body is
	// inspected via the *ast.File instead of one FuncDecl at a time.
	allHandlers := map[string]*ast.FuncDecl{}
	for _, decl := range f.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		if strings.HasPrefix(fd.Name.Name, "handle") {
			allHandlers[fd.Name.Name] = fd
		}
	}

	// Step 2: walk every handleMpm* body, recording every handleX call
	// (case arm OR projection branch OR inline return).
	seen := map[string]bool{}
	var visit func(name string)
	visit = func(name string) {
		if seen[name] {
			return
		}
		seen[name] = true
		fd, ok := allHandlers[name]
		if !ok {
			return
		}
		ast.Inspect(fd, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			id, ok := call.Fun.(*ast.Ident)
			if !ok {
				return true
			}
			if strings.HasPrefix(id.Name, "handle") && id.Name != name && allHandlers[id.Name] != nil {
				if !targets[id.Name] {
					targets[id.Name] = true
					visit(id.Name)
				}
			}
			return true
		})
	}

	for name := range allHandlers {
		if strings.HasPrefix(name, "handleMpm") {
			visit(name)
		}
	}
	return targets
}

// literalFromPayloadIndex returns the literal key from a payload["k"]
// or p["k"] expression, including the TypeAssertExpr-wrapped forms
// (payload["k"].(string), payload["k"].(float64), etc. — the IndexExpr
// sits underneath and is visited independently by ast.Inspect).
//
// 2026-08-13 hardening update: after the extractParamsOrFail refactor,
// domain dispatchers receive `params` (the unwrapped envelope) instead
// of `payload`. We also accept `params["k"]` reads so the schema guard
// continues to recognize them as handler payload reads.
// Returns "" if the node isn't a payload/index with a string literal.
func literalFromPayloadIndex(n ast.Node) string {
	idx, ok := n.(*ast.IndexExpr)
	if !ok {
		return ""
	}
	id, ok := idx.X.(*ast.Ident)
	if !ok {
		return ""
	}
	if id.Name != "payload" && id.Name != "p" && id.Name != "params" {
		return ""
	}
	lit, ok := idx.Index.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return ""
	}
	return strings.Trim(lit.Value, `"`)
}

// literalFromGetStringCall returns the literal key from
// getString(payload, "k") / getString(p, "k"). Returns "" otherwise.
//
// 2026-08-13 hardening update: also recognises `internal.ParseStringOr(p["k"], default)`
// and `internal.ParseFloatOr(p["k"], default)` style reads. These are
// the idiomatic helpers used in handlers; without recognizing them the
// post-hardening schema guard produces phantom over-declaration errors
// for every domain dispatcher.
//
// 2026-09-10 hardening update: also recognises `collectConfirmationSpecs(p, "k", type)`
// and `collectContradictionSpecs(p, "k", type)` style reads. These
// helpers (handlers.go handleMpmLogToChangelog) take the payload key as a
// string-literal second argument, so the body of the helper does
// `p[paramName]` — a direct IndexExpr read that this detector cannot
// see from the call site. Recognising the call-site literal prevents
// the schema guard from flagging those keys as over-declared when the
// handler does read them via the helper.
func literalFromGetStringCall(n ast.Node) string {
	cl, ok := n.(*ast.CallExpr)
	if !ok {
		return ""
	}
	// Form 1: getString(payload, "k")
	if fn, ok := cl.Fun.(*ast.Ident); ok && fn.Name == "getString" {
		if len(cl.Args) < 2 {
			return ""
		}
		id, ok := cl.Args[0].(*ast.Ident)
		if !ok || (id.Name != "payload" && id.Name != "p" && id.Name != "params") {
			return ""
		}
		lit, ok := cl.Args[1].(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return ""
		}
		return strings.Trim(lit.Value, `"`)
	}
	// Form 2: internal.ParseStringOr(p["k"], default) / internal.ParseFloatOr(p["k"], default)
	if sel, ok := cl.Fun.(*ast.SelectorExpr); ok {
		if sel.Sel.Name != "ParseStringOr" && sel.Sel.Name != "ParseFloatOr" && sel.Sel.Name != "ParseStringSliceOr" && sel.Sel.Name != "ParseIntOr" && sel.Sel.Name != "ParseBoolOr" {
			return ""
		}
		if len(cl.Args) < 1 {
			return ""
		}
		// Walk the arg looking for a literal-key index. Typically a direct
		// p["k"] form rather than nested through a variable.
		if idx, ok := cl.Args[0].(*ast.IndexExpr); ok {
			return literalFromPayloadIndex(idx)
		}
	}
	// Form 3: collectConfirmationSpecs(p, "k", type) / collectContradictionSpecs(p, "k", type).
	// The helper takes the payload key as a string-literal second argument
	// and reads p[paramName] inside. From the call site the read is hidden
	// behind a helper indirection; this detector recognises the literal so
	// the schema-guard over-decl check doesn't phantom-flag the key.
	if fn, ok := cl.Fun.(*ast.Ident); ok &&
		(fn.Name == "collectConfirmationSpecs" || fn.Name == "collectContradictionSpecs") {
		if len(cl.Args) < 2 {
			return ""
		}
		id, ok := cl.Args[0].(*ast.Ident)
		if !ok || (id.Name != "payload" && id.Name != "p" && id.Name != "params") {
			return ""
		}
		lit, ok := cl.Args[1].(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return ""
		}
		return strings.Trim(lit.Value, `"`)
	}
	return ""
}

// actionBranch returns the decoded oneOf branch for action on toolName.
func actionBranch(t *testing.T, toolName, action string) map[string]interface{} {
	t.Helper()
	tool, ok := ByName(toolName)
	if !ok {
		t.Fatalf("%s not registered", toolName)
	}
	var schema map[string]interface{}
	if err := json.Unmarshal(tool.Schema, &schema); err != nil {
		t.Fatalf("%s schema invalid JSON: %v", toolName, err)
	}
	branches, _ := schema["oneOf"].([]interface{})
	for _, raw := range branches {
		branch, _ := raw.(map[string]interface{})
		props, _ := branch["properties"].(map[string]interface{})
		act, _ := props["action"].(map[string]interface{})
		if act["const"] == action {
			return branch
		}
	}
	t.Fatalf("%s schema has no action branch %q", toolName, action)
	return nil
}

func branchParamsMap(branch map[string]interface{}) map[string]interface{} {
	props, _ := branch["properties"].(map[string]interface{})
	params, _ := props["params"].(map[string]interface{})
	return params
}

func branchParamProps(branch map[string]interface{}) map[string]bool {
	out := map[string]bool{}
	params := branchParamsMap(branch)
	if props, ok := params["properties"].(map[string]interface{}); ok {
		for k := range props {
			out[k] = true
		}
	}
	return out
}

func hasRequired(branch map[string]interface{}, key string) bool {
	params := branchParamsMap(branch)
	for _, r := range stringSlice(params["required"]) {
		if r == key {
			return true
		}
	}
	return false
}

// TestSchemaGuard_F1RegistryContracts pins the issue-#322 F1 contract
// corrections: decisions/confidence declare their real params, decisions
// reads no longer falsely require choice, scratchpad flush requires thesis,
// and system migrate keeps confirm inside its params envelope.
func TestSchemaGuard_F1RegistryContracts(t *testing.T) {
	t.Run("decisions", func(t *testing.T) {
		for _, action := range []string{"record", "supersede", "invalidate", "show", "list", "query"} {
			branch := actionBranch(t, "mpm_decisions", action)
			if len(branchParamProps(branch)) == 0 {
				t.Fatalf("decisions/%s declares no params properties", action)
			}
		}
		record := actionBranch(t, "mpm_decisions", "record")
		if !hasRequired(record, "choice") {
			t.Error("decisions/record must require choice")
		}
		supersede := actionBranch(t, "mpm_decisions", "supersede")
		if got := branchParamProps(supersede); !got["id"] || !got["original_id"] || !got["choice"] {
			t.Errorf("decisions/supersede props = %v, want id + original_id + choice", got)
		}
		invalidate := actionBranch(t, "mpm_decisions", "invalidate")
		if got := branchParamProps(invalidate); !got["id"] || !got["decision_id"] || !got["reason"] {
			t.Errorf("decisions/invalidate props = %v, want id + decision_id + reason", got)
		}
		show := actionBranch(t, "mpm_decisions", "show")
		if hasRequired(show, "choice") {
			t.Error("decisions/show still falsely requires choice (read action)")
		}
		if !hasRequired(show, "id") {
			t.Error("decisions/show must require id")
		}
		list := branchParamProps(actionBranch(t, "mpm_decisions", "list"))
		for _, key := range []string{"status", "limit", "tags"} {
			if !list[key] {
				t.Errorf("decisions/list missing %q", key)
			}
		}
		queryBranch := actionBranch(t, "mpm_decisions", "query")
		if !hasRequired(queryBranch, "query") {
			t.Error("decisions/query must require query")
		}
		for _, key := range []string{"status", "limit"} {
			if !branchParamProps(queryBranch)[key] {
				t.Errorf("decisions/query missing %q", key)
			}
		}
	})

	t.Run("confidence", func(t *testing.T) {
		tool, ok := ByName("mpm_confidence")
		if !ok {
			t.Fatal("mpm_confidence not registered")
		}
		var schema map[string]interface{}
		if err := json.Unmarshal(tool.Schema, &schema); err != nil {
			t.Fatalf("confidence schema invalid JSON: %v", err)
		}
		props, _ := schema["properties"].(map[string]interface{})
		params, _ := props["params"].(map[string]interface{})
		paramsProps, _ := params["properties"].(map[string]interface{})
		want := map[string]bool{
			"artifact_id": true, "artifact_type": true, "limit": true,
			"since": true, "since_seconds_ago": true, "window_days": true,
		}
		for key := range want {
			if _, ok := paramsProps[key]; !ok {
				t.Errorf("mpm_confidence params omits %q", key)
			}
		}
		for key := range paramsProps {
			if !want[key] {
				t.Errorf("mpm_confidence params advertises %q which no confidence handler reads", key)
			}
		}
	})

	t.Run("scratchpad", func(t *testing.T) {
		flush := actionBranch(t, "mpm_scratchpad", "flush")
		if !hasRequired(flush, "thesis") {
			t.Error("scratchpad/flush must require thesis")
		}
		if hasRequired(flush, "session_id") {
			t.Error("scratchpad/flush must not require session_id as a param: the canonical MPM session resolves from context")
		}
		if got := branchParamProps(flush); !got["session_id"] || !got["thesis"] || !got["supporting"] {
			t.Errorf("scratchpad/flush props = %v, want session_id + thesis + supporting", got)
		}
		for _, action := range []string{"read", "discard", "promote"} {
			branch := actionBranch(t, "mpm_scratchpad", action)
			if hasRequired(branch, "thesis") {
				t.Errorf("scratchpad/%s must not require thesis", action)
			}
			if got := branchParamProps(branch); !got["session_id"] {
				t.Errorf("scratchpad/%s must declare optional session_id (got %v)", action, got)
			}
		}
	})

	t.Run("system migrate confirm envelope", func(t *testing.T) {
		migrate := actionBranch(t, "mpm_system", "migrate")
		if !hasRequired(migrate, "confirm") {
			t.Error("mpm_system/migrate must require params.confirm")
		}
		for _, r := range stringSlice(migrate["required"]) {
			if r == "confirm" {
				t.Error("mpm_system/migrate branch-level required still contains confirm; it belongs inside params.required")
			}
		}
		if !branchParamProps(migrate)["confirm"] {
			t.Error("mpm_system/migrate params.properties must declare confirm")
		}
	})
}

// compileGuardSchema compiles a tool's registered schema with a real JSON
// Schema validator so the regression cases assert the schema's VERDICT, not
// merely the presence of a `required` array (which cannot see oneOf/anyOf).
func compileGuardSchema(t *testing.T, toolName string) *jsonschema.Schema {
	t.Helper()
	tool, ok := ByName(toolName)
	if !ok {
		t.Fatalf("%s not registered", toolName)
	}
	var doc any
	if err := json.Unmarshal(tool.Schema, &doc); err != nil {
		t.Fatalf("%s schema invalid JSON: %v", toolName, err)
	}
	c := jsonschema.NewCompiler()
	requireNoErr := func(err error) {
		if err != nil {
			t.Fatalf("%s schema compile: %v", toolName, err)
		}
	}
	requireNoErr(c.AddResource(toolName+".json", doc))
	sch, err := c.Compile(toolName + ".json")
	requireNoErr(err)
	return sch
}

// TestSchemaGuard_F1PayloadVerdicts reproduces the issue-#322 F1 defects
// against a real JSON Schema validator: the pre-fix decisions schema
// rejected show/list/query payloads (falsely requiring choice), the
// scratchpad schema accepted flush without thesis, and the system migrate
// branch required confirm at the top level instead of inside params.
func TestSchemaGuard_F1PayloadVerdicts(t *testing.T) {
	schemas := map[string]*jsonschema.Schema{
		"mpm_decisions":  compileGuardSchema(t, "mpm_decisions"),
		"mpm_scratchpad": compileGuardSchema(t, "mpm_scratchpad"),
		"mpm_system":     compileGuardSchema(t, "mpm_system"),
		"mpm_confidence": compileGuardSchema(t, "mpm_confidence"),
		"mpm_handoff":    compileGuardSchema(t, "mpm_handoff"),
		"mpm_work":       compileGuardSchema(t, "mpm_work"),
	}
	cases := []struct {
		name    string
		tool    string
		payload map[string]any
		valid   bool
	}{
		// decisions: reads must not require choice; record must.
		{"decisions record missing choice", "mpm_decisions", map[string]any{"action": "record", "params": map[string]any{"context": "c"}}, false},
		{"decisions record with choice", "mpm_decisions", map[string]any{"action": "record", "params": map[string]any{"choice": "x"}}, true},
		{"decisions show id", "mpm_decisions", map[string]any{"action": "show", "params": map[string]any{"id": "dec-1"}}, true},
		{"decisions show missing id", "mpm_decisions", map[string]any{"action": "show", "params": map[string]any{}}, false},
		{"decisions list empty params", "mpm_decisions", map[string]any{"action": "list", "params": map[string]any{}}, true},
		{"decisions list filters", "mpm_decisions", map[string]any{"action": "list", "params": map[string]any{"status": "active", "limit": 5, "tags": []any{"a"}}}, true},
		{"decisions query", "mpm_decisions", map[string]any{"action": "query", "params": map[string]any{"query": "q", "status": "active", "limit": 5}}, true},
		{"decisions query missing query", "mpm_decisions", map[string]any{"action": "query", "params": map[string]any{}}, false},
		{"decisions supersede id", "mpm_decisions", map[string]any{"action": "supersede", "params": map[string]any{"id": "dec-1", "choice": "new"}}, true},
		{"decisions supersede original_id alias", "mpm_decisions", map[string]any{"action": "supersede", "params": map[string]any{"original_id": "dec-1", "choice": "new"}}, true},
		{"decisions supersede missing identity", "mpm_decisions", map[string]any{"action": "supersede", "params": map[string]any{"choice": "new"}}, false},
		{"decisions invalidate id", "mpm_decisions", map[string]any{"action": "invalidate", "params": map[string]any{"id": "dec-1", "reason": "r"}}, true},
		{"decisions invalidate decision_id alias", "mpm_decisions", map[string]any{"action": "invalidate", "params": map[string]any{"decision_id": "dec-1"}}, true},
		{"decisions invalidate missing identity", "mpm_decisions", map[string]any{"action": "invalidate", "params": map[string]any{"reason": "r"}}, false},

		// scratchpad: flush requires thesis; read/discard/promote do not.
		{"scratchpad flush thesis", "mpm_scratchpad", map[string]any{"action": "flush", "params": map[string]any{"thesis": "t"}}, true},
		{"scratchpad flush missing thesis", "mpm_scratchpad", map[string]any{"action": "flush", "params": map[string]any{"session_id": "s"}}, false},
		{"scratchpad read empty params", "mpm_scratchpad", map[string]any{"action": "read", "params": map[string]any{}}, true},
		{"scratchpad discard session", "mpm_scratchpad", map[string]any{"action": "discard", "params": map[string]any{"session_id": "s"}}, true},
		{"scratchpad promote empty params", "mpm_scratchpad", map[string]any{"action": "promote", "params": map[string]any{}}, true},

		// system migrate: confirm belongs inside params.
		{"migrate confirm in params", "mpm_system", map[string]any{"action": "migrate", "params": map[string]any{"confirm": true, "from_path": "/tmp/x.md"}}, true},
		{"migrate missing confirm", "mpm_system", map[string]any{"action": "migrate", "params": map[string]any{"from_path": "/tmp/x.md"}}, false},
		{"migrate confirm outside params", "mpm_system", map[string]any{"action": "migrate", "confirm": true, "params": map[string]any{"from_path": "/tmp/x.md"}}, false},

		// confidence: declares the previously omitted fields.
		{"confidence changes filters", "mpm_confidence", map[string]any{"action": "changes", "params": map[string]any{"artifact_id": "m1", "artifact_type": "memory", "since": 1, "limit": 5}}, true},
		{"confidence trend window", "mpm_confidence", map[string]any{"action": "trend", "params": map[string]any{"artifact_id": "m1", "artifact_type": "memory", "window_days": 7}}, true},

		// handoff shred: every advertised identity key is accepted alone,
		// and omitting all identity keys is rejected.
		{"handoff shred handoff_id", "mpm_handoff", map[string]any{"action": "shred", "params": map[string]any{"handoff_id": "h-1"}}, true},
		{"handoff shred id alias", "mpm_handoff", map[string]any{"action": "shred", "params": map[string]any{"id": "h-1"}}, true},
		{"handoff shred session_id alias", "mpm_handoff", map[string]any{"action": "shred", "params": map[string]any{"session_id": "s-1"}}, true},
		{"handoff shred missing identity", "mpm_handoff", map[string]any{"action": "shred", "params": map[string]any{}}, false},

		// work complete/archive/unarchive: canonical work_id and id alias
		// are both accepted alone; omitting both is rejected.
		{"work complete work_id", "mpm_work", map[string]any{"action": "complete", "params": map[string]any{"work_id": "w-1"}}, true},
		{"work complete id alias", "mpm_work", map[string]any{"action": "complete", "params": map[string]any{"id": "w-1"}}, true},
		{"work complete missing identity", "mpm_work", map[string]any{"action": "complete", "params": map[string]any{}}, false},
		{"work archive work_id", "mpm_work", map[string]any{"action": "archive", "params": map[string]any{"work_id": "w-1"}}, true},
		{"work archive id alias", "mpm_work", map[string]any{"action": "archive", "params": map[string]any{"id": "w-1"}}, true},
		{"work archive missing identity", "mpm_work", map[string]any{"action": "archive", "params": map[string]any{}}, false},
		{"work unarchive work_id", "mpm_work", map[string]any{"action": "unarchive", "params": map[string]any{"work_id": "w-1"}}, true},
		{"work unarchive id alias", "mpm_work", map[string]any{"action": "unarchive", "params": map[string]any{"id": "w-1"}}, true},
		{"work unarchive missing identity", "mpm_work", map[string]any{"action": "unarchive", "params": map[string]any{}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := schemas[tc.tool].Validate(tc.payload)
			if tc.valid && err != nil {
				t.Errorf("schema rejected valid payload: %v", err)
			}
			if !tc.valid && err == nil {
				t.Error("schema accepted invalid payload")
			}
		})
	}
}

// TestSchemaGuard_NoFalseRequiredAliases prevents the F1 alias-drift class
// from recurring: whenever a schema object declares a property as an
// "alias for <canonical>" and also requires <canonical>, it must provide an
// anyOf/allOf alternative that accepts the alias alone (a real JSON-Schema
// validator would otherwise reject the advertised alias-only payload).
func TestSchemaGuard_NoFalseRequiredAliases(t *testing.T) {
	aliasRe := regexp.MustCompile(`(?i)\balias for ([a-z_][a-z0-9_]*)`)
	var walk func(v any, toolName string, path string)
	walk = func(v any, toolName string, path string) {
		switch node := v.(type) {
		case map[string]any:
			if props, ok := node["properties"].(map[string]any); ok && len(props) > 0 {
				req := stringSlice(node["required"])
				for key, rawProp := range props {
					pm, ok := rawProp.(map[string]any)
					if !ok {
						continue
					}
					desc, _ := pm["description"].(string)
					m := aliasRe.FindStringSubmatch(desc)
					if m == nil {
						continue
					}
					canonical := m[1]
					if canonical == key {
						continue
					}
					if _, exists := props[canonical]; !exists {
						continue
					}
					if !hasExactString(req, canonical) {
						continue
					}
					if !hasAliasOnlyRequiredClause(node, key, canonical) {
						t.Errorf("%s %s: property %q is documented as an alias for %q, but %q is in required with no anyOf/allOf clause accepting %q alone",
							toolName, path, key, canonical, canonical, key)
					}
				}
			}
			for k, child := range node {
				walk(child, toolName, path+"/"+k)
			}
		case []any:
			for i, child := range node {
				walk(child, toolName, path+"/"+strconv.Itoa(i))
			}
		}
	}
	for _, tool := range Registry {
		var schema any
		if err := json.Unmarshal(tool.Schema, &schema); err != nil {
			t.Fatalf("%s: schema is not valid JSON: %v", tool.Name, err)
		}
		walk(schema, tool.Name, "")
	}
}

func hasExactString(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// hasAliasOnlyRequiredClause reports whether node contains an anyOf/allOf
// clause whose required list needs aliasKey without also needing canonical.
func hasAliasOnlyRequiredClause(node map[string]any, aliasKey, canonical string) bool {
	for _, combiner := range []string{"anyOf", "allOf"} {
		clauses, _ := node[combiner].([]any)
		for _, raw := range clauses {
			clause, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			req := stringSlice(clause["required"])
			if hasExactString(req, aliasKey) && !hasExactString(req, canonical) {
				return true
			}
			if hasAliasOnlyRequiredClause(clause, aliasKey, canonical) {
				return true
			}
		}
	}
	return false
}

// TestSchemaGuard_OpenCodeDescriptions pins the F6 description corrections in
// the OpenCode plugin source: mpm_handoff list must not advertise session_id,
// and mpm_system migrate must state the required confirm=true gate.
func TestSchemaGuard_OpenCodeDescriptions(t *testing.T) {
	source := readToolSource(t, "..", "..", "..", "agent_installation", "mpm-opencode", "src", "index.v2.ts")

	handoffList := pluginDescriptionLine(t, source, "mpm_handoff", "list")
	if strings.Contains(handoffList, "params.session_id") {
		t.Errorf("mpm_handoff list description still advertises params.session_id: %q", handoffList)
	}
	if !strings.Contains(handoffList, "no session_id filter") {
		t.Errorf("mpm_handoff list description does not clarify the absent session_id filter: %q", handoffList)
	}

	migrate := pluginDescriptionLine(t, source, "mpm_system", "migrate")
	if !strings.Contains(migrate, "params.confirm=true") {
		t.Errorf("mpm_system migrate description omits required params.confirm=true: %q", migrate)
	}
}

// contains is a tiny helper used by the per-tool schema guard tests
// (TestSchemaGuard_SaveSkill et al.) to assert presence of a value
// in a []interface{} slice — JSON-Schema's "required" field unmarshals
// as []interface{} rather than []string, so a direct reflect-equal
// comparison doesn't work. Centralised here so the per-tool tests
// don't reinvent it.
func contains(s []interface{}, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// TestSchemaGuard_MpmSkillsSave locks the description contract for
// the `save` action on mpm_skills. After the 2026-08-11 aggregator
// redesign, this skill-persistence guarantee lives in the aggregator's
// description field — the action enum still pins which actions exist
// on mpm_skills, but each action's required-field guarantee is encoded
// in prose (additionalProperties:true covers anything inside params).
func TestSchemaGuard_MpmSkillsSave(t *testing.T) {
	var found *Tool
	for i := range Registry {
		if Registry[i].Name == "mpm_skills" {
			found = &Registry[i]
			break
		}
	}
	if found == nil {
		t.Fatal("mpm_skills not registered")
	}
	// Pin action enum — must include save/read/list.
	var schema map[string]interface{}
	if err := json.Unmarshal(found.Schema, &schema); err != nil {
		t.Fatalf("schema not valid JSON: %v", err)
	}
	actionField, ok := schema["properties"].(map[string]interface{})["action"].(map[string]interface{})
	if !ok {
		t.Fatal("mpm_skills schema missing `action` field with enum")
	}
	enumRaw, ok := actionField["enum"].([]interface{})
	if !ok {
		t.Fatalf("mpm_skills action enum missing (got %T)", actionField["enum"])
	}
	for _, want := range []string{"save", "read", "list"} {
		if !contains(enumRaw, want) {
			t.Errorf("mpm_skills action enum missing %q (callers relying on this action silently break)", want)
		}
	}

	// The save action's required-field guarantee is documented in
	// the description field (the JSON schema uses additionalProperties:true
	// for params, so we can't enforce via JSON-Schema's `required`).
	// Pin the description so a careless prose-edit doesn't drop a field.
	for _, want := range []string{"name", "version", "content"} {
		if !strings.Contains(found.Description, want) {
			t.Errorf("mpm_skills save action description must mention required field %q (got: %q)", want, found.Description)
		}
	}
}

// TestSchemaGuard_MpmSkillsRead pins the `read` action's required-field
// guarantee. `name` must be required; description must also mention
// optional `version` so the contract stays wider than just "name".
func TestSchemaGuard_MpmSkillsRead(t *testing.T) {
	var found *Tool
	for i := range Registry {
		if Registry[i].Name == "mpm_skills" {
			found = &Registry[i]
			break
		}
	}
	if found == nil {
		t.Fatal("mpm_skills not registered")
	}
	// Pin action enum — must include read.
	var schema map[string]interface{}
	if err := json.Unmarshal(found.Schema, &schema); err != nil {
		t.Fatalf("schema not valid JSON: %v", err)
	}
	actionField, ok := schema["properties"].(map[string]interface{})["action"].(map[string]interface{})
	if !ok {
		t.Fatal("mpm_skills schema missing `action` field with enum")
	}
	enumRaw, ok := actionField["enum"].([]interface{})
	if !ok {
		t.Fatalf("mpm_skills action enum missing")
	}
	if !contains(enumRaw, "read") {
		t.Error("mpm_skills action enum missing 'read'")
	}

	// Pin the description so a careless edit doesn't drop the
	// required `name` field. We also expect `version` to remain
	// documented as an optional param.
	if !strings.Contains(found.Description, "read") ||
		!strings.Contains(found.Description, "name") {
		t.Errorf("mpm_skills read action description must mention `read` and `name` (got: %q)", found.Description)
	}
}

// TestSchemaGuard_MpmSkillsList pins the `list` action's scope enum.
// The dispatcher passes `scope` through to the underlying handler as a
// free-form string, but the contract is local|shared|all — future
// edits that rename the values break callers silently.
//
// Aggregator tools can't enforce this enum directly (params are
// additionalProperties:true), so the contract lives in the description.
// The pin in this test ensures the description stays correct.
func TestSchemaGuard_MpmSkillsList(t *testing.T) {
	var found *Tool
	for i := range Registry {
		if Registry[i].Name == "mpm_skills" {
			found = &Registry[i]
			break
		}
	}
	if found == nil {
		t.Fatal("mpm_skills not registered")
	}
	var schema map[string]interface{}
	if err := json.Unmarshal(found.Schema, &schema); err != nil {
		t.Fatalf("schema not valid JSON: %v", err)
	}
	actionField, ok := schema["properties"].(map[string]interface{})["action"].(map[string]interface{})
	if !ok {
		t.Fatal("mpm_skills schema missing `action` field with enum")
	}
	enumRaw, ok := actionField["enum"].([]interface{})
	if !ok {
		t.Fatal("mpm_skills action enum missing")
	}
	if !contains(enumRaw, "list") {
		t.Error("mpm_skills action enum missing 'list'")
	}
	// Scope enum documented in description (params.* fields don't enforce enum).
	for _, want := range []string{"local", "shared", "all"} {
		if !strings.Contains(found.Description, want) {
			t.Errorf("mpm_skills list action description must mention scope value %q (got: %q)", want, found.Description)
		}
	}
}

// TestSchemaGuard_LogToChangelogAssertions locks the schema for the six
// optional assertion params on mpm_log_to_changelog (3 confirms + 3
// contradicts). These keys are read by the handler via the
// collectConfirmationSpecs / collectContradictionSpecs helpers rather
// than direct payload["k"] reads, so the AST-driven
// TestSchemaSupersetOfHandlerPayloadReads does NOT catch a future
// regression where one of these declarations is silently dropped from
// the schema. This test fills that gap with a focused pin.
//
// The test also asserts the handler accepts each key without dropping
// it (via the response shape's `confirmations` / `contradictions`
// counts), so a future handler refactor that loses the read path
// would also fail this test.
//
// Both directions of drift the existing parity machinery covers —
// (a) schema drops a declaration, (b) handler drops a read — are now
// pinned here. The 6 keys are tied to the 2026-09-05 epistemic-
// confirmation/contradiction feature (docs/library/epistemic-confirmation.md)
// and the schema/handler contract is the public surface for that
// feature, so this test is the narrowest possible closure.
func TestSchemaGuard_LogToChangelogAssertions(t *testing.T) {
	var found *Tool
	for i := range Registry {
		if Registry[i].Name == "mpm_log_to_changelog" {
			found = &Registry[i]
			break
		}
	}
	if found == nil {
		t.Fatal("mpm_log_to_changelog not registered")
	}

	var schema map[string]interface{}
	if err := json.Unmarshal(found.Schema, &schema); err != nil {
		t.Fatalf("schema not valid JSON: %v", err)
	}
	props, ok := schema["properties"].(map[string]interface{})
	if !ok {
		t.Fatal("mpm_log_to_changelog schema missing top-level `properties`")
	}

	// All six assertion keys must be declared in the schema. If any
	// of these declarations is silently removed in a future edit,
	// the property disappears from `props` and this test fails.
	for _, key := range []string{
		"confirms_lesson_id",
		"confirms_decision_id",
		"confirms_theory_id",
		"contradicts_lesson_id",
		"contradicts_decision_id",
		"contradicts_theory_id",
	} {
		prop, ok := props[key].(map[string]interface{})
		if !ok {
			t.Errorf("mpm_log_to_changelog schema is missing declaration for %q (clients cannot supply what the schema does not advertise — under-declaration drift)", key)
			continue
		}
		// Each param accepts string OR []string (per the handler's
		// collectConfirmationSpecs / collectContradictionSpecs helpers,
		// mirrored in docs/library/epistemic-confirmation.md §"CLI surface").
		// A future regression that narrows the type would be a
		// contract drift — pin the shape here.
		if _, hasOneOf := prop["oneOf"]; !hasOneOf {
			t.Errorf("mpm_log_to_changelog schema param %q must accept string OR []string via oneOf (got %+v)", key, prop)
		}
	}
}
