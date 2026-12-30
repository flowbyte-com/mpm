// cmd/mpm-mcp — Native Go MCP server for MPM.
//
// Exposes MPM reasoning primitives to MCP clients (Claude Code, etc.)
// over stdio. Replaces the Python wrapper at .claude/mpm-mcp/server.py.
//
// Tools are no longer defined here — they live in internal/tools. This
// file is the thin MCP adapter: it iterates tools.Registry, builds the
// MCP Tool list (description + JSON schema), and dispatches incoming
// MCP requests to the unified handlers via a single adapter closure.
//
// Adding a new tool is now: (1) write handleFoo in internal/tools, (2)
// add a Tool entry to internal/tools/registry_list.go. The MCP server
// picks it up automatically — no edits here.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	core "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/tools"
	"github.com/flowbyte-com/mpm/internal/blobstore"
)

// blobStoreAdapter wraps the concrete *blobstore.FilesystemBackend so it
// satisfies the tools.blobStoreInterface expected by the tools package.
// Defined here (in the main module) because mpm-core cannot import the main
// module's internal/blobstore package.
type blobStoreAdapter struct {
	bs *blobstore.FilesystemBackend
}

func (a *blobStoreAdapter) Get(ctx context.Context, id string, opts tools.GetOptions) (io.ReadCloser, tools.Metadata, error) {
	reader, meta, err := a.bs.Get(ctx, id, blobstore.GetOptions{
		Offset:   opts.Offset,
		MaxBytes: opts.MaxBytes,
	})
	if err != nil {
		return nil, tools.Metadata{}, err
	}
	return reader, tools.Metadata{
		ContentType: meta.ContentType,
		SizeBytes:   meta.SizeBytes,
	}, nil
}

func (a *blobStoreAdapter) Search(ctx context.Context, id string, query tools.SearchQuery) ([]tools.Match, error) {
	matches, err := a.bs.Search(ctx, id, blobstore.SearchQuery{
		Query:           query.Query,
		Regex:           query.Regex,
		CaseInsensitive: query.CaseInsensitive,
		MaxMatches:      query.MaxMatches,
		MaxBytes:        query.MaxBytes,
	})
	if err != nil {
		return nil, err
	}
	result := make([]tools.Match, 0, len(matches))
	for _, m := range matches {
		result = append(result, tools.Match{
			LineNo:     m.LineNo,
			ByteOffset: m.ByteOffset,
			Snippet:    m.Snippet,
		})
	}
	return result, nil
}

// artifactResolverAdapter handles all Phase 2 pointer kinds. It satisfies
// tools.pointerResolverInterface. Blob resolution delegates to the
// blobStoreAdapter (Phase 1 behavior, bit-for-bit preserved). Memory,
// lesson, and theory resolutions use the DatabaseManager directly.
// Retrieval telemetry is recorded on every attempt (fire-and-forget).
type artifactResolverAdapter struct {
	blobBS *blobStoreAdapter
	dm     *core.DatabaseManager
}

func (a *artifactResolverAdapter) Resolve(ctx context.Context, p tools.Pointer, opts tools.ResolveOptions) (tools.Resolution, error) {
	switch p.Kind {
	case "blob":
		return a.resolveBlob(ctx, p, opts)
	case "work":
		return a.resolveWork(ctx, p, opts)
	case "memory":
		return a.resolveMemory(ctx, p, opts)
	case "lesson":
		return a.resolveLesson(ctx, p, opts)
	case "theory":
		return a.resolveTheory(ctx, p, opts)
	default:
		return tools.Resolution{}, fmt.Errorf("%w: Phase 2 supports blob/work/memory/lesson/theory", tools.ErrUnsupportedKind)
	}
}

// resolveBlob is Phase 1 blob resolution — bit-for-bit identical to the
// previous pointerResolverAdapter behavior.
func (a *artifactResolverAdapter) resolveBlob(ctx context.Context, p tools.Pointer, opts tools.ResolveOptions) (tools.Resolution, error) {
	reader, meta, err := a.blobBS.Get(ctx, p.ID, tools.GetOptions{})
	if err != nil {
		return tools.Resolution{}, err
	}
	defer reader.Close()

	content, err := io.ReadAll(reader)
	if err != nil {
		return tools.Resolution{}, err
	}
	bounded := false
	if !opts.Full && opts.MaxBytes > 0 && int64(len(content)) > opts.MaxBytes {
		content = content[:opts.MaxBytes]
		bounded = true
	}

	return tools.Resolution{
		Pointer:     "mpm://blob/" + p.ID,
		ContentType: meta.ContentType,
		Reader:      io.NopCloser(bytes.NewReader(content)),
		Metadata:    nil,
		Bounded:     bounded,
	}, nil
}

func (a *artifactResolverAdapter) resolveWork(ctx context.Context, p tools.Pointer, opts tools.ResolveOptions) (tools.Resolution, error) {
	work, err := a.dm.GetWork(p.ID)
	if err != nil {
		return tools.Resolution{}, err
	}

	content := work.Title
	if work.Content != "" {
		content = work.Title + "\n\n" + work.Content
	}

	bounded := false
	if !opts.Full {
		maxBytes := int(opts.MaxBytes)
		if maxBytes <= 0 {
			maxBytes = 512
		}
		bounded = len(content) > maxBytes
		if bounded {
			content = core.SummarizeWork(content, maxBytes)
		}
	}

	_ = a.dm.RecordRetrieval(p.ID, "work")

	return tools.Resolution{
		Pointer:     "mpm://work/" + p.ID,
		ContentType: "text/plain",
		Reader:      io.NopCloser(strings.NewReader(content)),
		Metadata:    nil,
		Bounded:     bounded,
	}, nil
}

func (a *artifactResolverAdapter) resolveMemory(ctx context.Context, p tools.Pointer, opts tools.ResolveOptions) (tools.Resolution, error) {
	mem, err := a.dm.GetMemory(p.ID)
	if err != nil {
		return tools.Resolution{}, err
	}
	content, _ := mem["content"].(string)

	// Bounded materialization: truncate to max_bytes, default 512 bytes.
	// Full requests the complete raw content for bounded page delivery by
	// the resolve handler.
	bounded := false
	if !opts.Full {
		maxBytes := int(opts.MaxBytes)
		if maxBytes <= 0 {
			maxBytes = 512
		}
		bounded = len(content) > maxBytes
		if bounded {
			content = core.SummarizeBounded(content, maxBytes)
		}
	}

	// Fire-and-forget retrieval telemetry.
	_ = a.dm.RecordRetrieval(p.ID, "memory")

	// stripUnboundedContent projects the stored row into a safe
	// resolution shape: the bounded content above is the only place
	// the full payload can appear. The raw `content` key is dropped
	// from the metadata projection so handleMpmResolve cannot echo it
	// via resp["metadata"].content. Stored state in the memories
	// table is NOT mutated — only the response projection is.
	return tools.Resolution{
		Pointer:     "mpm://memory/" + p.ID,
		ContentType: "text/plain",
		Reader:      io.NopCloser(strings.NewReader(content)),
		Metadata:    stripUnboundedContent(mem),
		Bounded:     bounded,
	}, nil
}

// stripUnboundedContent returns a shallow copy of mem with the
// `content` key removed. Stored state is not mutated. See
// resolveMetadataFor in the tools package for the matching handler-
// side projection — both call sites must agree so neither CLI nor
// MCP can leak the full body via metadata.content.
func stripUnboundedContent(mem map[string]interface{}) map[string]interface{} {
	if mem == nil {
		return nil
	}
	out := make(map[string]interface{}, len(mem))
	for k, v := range mem {
		if k == "content" {
			continue
		}
		out[k] = v
	}
	return out
}

func (a *artifactResolverAdapter) resolveLesson(ctx context.Context, p tools.Pointer, opts tools.ResolveOptions) (tools.Resolution, error) {
	lesson, err := a.dm.GetLesson(p.ID)
	if err != nil {
		return tools.Resolution{}, err
	}

	// Bounded by default to match mpm://memory/<id> / mpm://work/<id>
	// behaviour. The audit's data showed lesson spills up to 145 KB —
	// not always compact. Full requests the complete raw content for
	// bounded page delivery by the resolve handler.
	content := lesson.Content
	bounded := false
	if !opts.Full {
		maxBytes := int(opts.MaxBytes)
		if maxBytes <= 0 {
			maxBytes = 512
		}
		bounded = len(content) > maxBytes
		if bounded {
			content = core.SummarizeBounded(content, maxBytes)
		}
	}

	_ = a.dm.RecordRetrieval(p.ID, "lesson")

	return tools.Resolution{
		Pointer:     "mpm://lesson/" + p.ID,
		ContentType: "text/plain",
		Reader:      io.NopCloser(strings.NewReader(content)),
		Metadata: map[string]interface{}{
			"id":                  lesson.ID,
			"type":                string(lesson.Type),
			"tags":                lesson.Tags,
			"reinforcement_count": lesson.ReinforcementCount,
			"created":             lesson.Created,
		},
		Bounded: bounded,
	}, nil
}

func (a *artifactResolverAdapter) resolveTheory(ctx context.Context, p tools.Pointer, opts tools.ResolveOptions) (tools.Resolution, error) {
	mem, err := a.dm.GetMemory(p.ID)
	if err != nil {
		return tools.Resolution{}, err
	}
	collection, _ := mem["collection"].(string)
	if collection != "theories" {
		return tools.Resolution{}, fmt.Errorf("mpm://theory/%s: not a theory (collection=%q)", p.ID, collection)
	}
	content, _ := mem["content"].(string)

	// Bounded by default to match mpm://memory/<id> / mpm://lesson/<id>.
	// Theory rows share the same blob-spill risk as lessons (audit
	// showed mpm_resolve spilling at the 4.8K-token median), so the
	// default opt-in path has to be bounded to avoid pushing a 145KB
	// payload through one mpm_resolve call when the caller only wanted
	// a pointer-preview to decide whether to resolve. Full requests the
	// complete raw content for bounded page delivery by the handler.
	bounded := false
	if !opts.Full {
		maxBytes := int(opts.MaxBytes)
		if maxBytes <= 0 {
			maxBytes = 512
		}
		bounded = len(content) > maxBytes
		if bounded {
			content = core.SummarizeBounded(content, maxBytes)
		}
	}

	_ = a.dm.RecordRetrieval(p.ID, "theory")

	return tools.Resolution{
		Pointer:     "mpm://theory/" + p.ID,
		ContentType: "text/plain",
		Reader:      io.NopCloser(strings.NewReader(content)),
		Metadata: map[string]interface{}{
			"id":         mem["id"],
			"collection": collection,
			"weight":     mem["weight"],
			"tags":       mem["tags"],
		},
		Bounded: bounded,
	}, nil
}

const emptyWakeContext = "Wake context is empty. Ready for context."

// blobStore and outputPolicy_ are initialised once at server boot and closed
// over by mcpAdapter so every tool invocation can apply the output policy.
var (
	blobStore     blobstore.BlobStore // interface; concrete *FilesystemBackend set at boot
	outputPolicy_ tools.OutputPolicy
)

// RegisterAllTools registers every entry in tools.Registry on the given
// MCP server. The "mpm_route" tool is special: its handler closes over the
// router, which is constructed at server boot. We build it last with
// the live router instance instead of using the registry stub.
//
// This replaces the previous 35-line s.AddTool(...) block plus 30
// handle*() adapter functions — both have been moved to the registry
// or the single mcpAdapter closure below.
// CompactMpmContextDescription is the description registered for the
// mpm_context tool on the compact 3-tool MCP surface. The post-2026-
// 09-29 simplification needs this surface to teach the
// recent_activity / contextual_* distinction (the old managed-block
// §1.2 no longer carries it). Exposed as a package-level constant so
// the regression test in mpm_context_compact_distinction_test.go can
// register the same tool against a fresh server and assert that what
// clients receive contains the required semantics.
//
// Test the production-registered description, not the source string:
// the source may be reorganised in any way that preserves semantics
// (concatenation order, whitespace, surrounding prose); what matters
// is the string clients actually receive.
var CompactMpmContextDescription = "Session context. read_wake_context (browses recent " +
	"memories, overdue wakes); write_handoff / " +
	"read_handoff (session continuity); read_directives; " +
	"route (auto-selects mode/persona); query_global_rules. " +
	"For read_wake_context use projection=compact for " +
	"~130 token bounded output. recent_activity is the " +
	"chronological / observational activity feed (not " +
	"relevance-ranked); contextual_candidates, " +
	"contextual_selection, and contextual_materialization " +
	"are diagnostic surfaces for inspecting the contextual " +
	"routing pipeline (not part of normal session-start " +
	"workflow)."

// CompactMpmContextActionVocabulary is the action list the COMPACT
// mpm_context tool publishes to MCP clients.
//
// It is deliberately NOT the registry's mpm_context action enum, and the
// difference is load-bearing rather than cosmetic:
//
//   - the compact wrapper additionally accepts `write_handoff` and
//     `read_handoff`, which the compact adapter routes to the
//     mpm_handoff handler. The registry's mpm_context handler does not
//     serve them and rejects them as unknown actions;
//   - the compact wrapper publishes a shorter list than the registry
//     entry, which also carries retire_global_rule, recent_activity and
//     the three contextual_* diagnostics.
//
// So the compact MCP schema and the registered (CLI / substrate) schema
// describe two different surfaces. `mpm_help show mpm_context` returns
// the REGISTERED schema — the vocabulary the CLI enforces — and must
// not be described as "the schema the MCP surface publishes".
//
// Exposed as a package-level constant so the regression test can
// register the production tool against a fresh server and assert what
// clients actually receive.
var CompactMpmContextActionVocabulary = "read_wake_context | write_handoff | read_handoff | " +
	"read_directives | proactive_recall_hint | " +
	"query_global_rules | record_global_rule | route."

// registerCompactMpmContext registers the compact mpm_context tool.
//
// It is a named function rather than an inline registration so a test
// can register the PRODUCTION tool against a fresh server and read back
// the published schema — the same shape the compact-distinction
// regression test uses for the description. Duplicating the
// registration inside a test would let the test drift from what
// production actually publishes, which is precisely the distinction
// this file has to keep honest.
func registerCompactMpmContext(s *server.MCPServer, dm *core.DatabaseManager, ac core.ActiveContext) {
	s.AddTool(
		mcp.NewTool("mpm_context",
			mcp.WithDescription(CompactMpmContextDescription),
			mcp.WithString("action",
				mcp.Required(),
				mcp.Description(CompactMpmContextActionVocabulary),
			),
			mcp.WithObject("params",
				mcp.Description(
					"Per-action params. read_wake_context accepts "+
						"projection (compact|full). write_handoff "+
						"requires summary (string); read_handoff accepts "+
						"session_id (string). route accepts prompt (string)."),
			),
		),
		mcpAdapter(dm, ac, contextAdapter(dm, ac)),
	)
}

func RegisterAllTools(s *server.MCPServer, dm *core.DatabaseManager, ac core.ActiveContext, router *core.Router, bs *blobstore.FilesystemBackend, op tools.OutputPolicy) {
	blobStore = bs
	blobAdapter := &blobStoreAdapter{bs: bs}
	tools.SetBlobStore(blobAdapter)                                          // wire Phase 1 blob tools
	tools.SetResolver(&artifactResolverAdapter{blobBS: blobAdapter, dm: dm}) // wire Phase 2 mpm_resolve
	outputPolicy_ = op
	for _, tool := range tools.Registry {
		if tool.Name == "mpm_route" {
			continue // registered below with the live router closure
		}
		if defaultCoreTools[tool.Name] {
			// core tools are registered as compact versions via
			// closures below — the registry entry stays for CLI /
			// substrate use but is NOT registered with the MCP
			// server. Skipping here prevents name collisions.
			continue
		}
		s.AddTool(
			mcp.NewToolWithRawSchema(tool.Name, tool.Description, tool.Schema),
			mcpAdapter(dm, ac, tool.Handler),
		)
	}

	// mpm_route: needs the live *Router instance, not the registry stub.
	// The MCP server constructs the router once at boot from mode/*.md
	// and persona/*.md files; routing per-request is pure string
	// matching with zero parsing overhead.
	s.AddTool(
		mcp.NewTool("mpm_route",
			mcp.WithDescription(
				"Evaluate a user prompt and auto-select the best-matching MPM mode(s) "+
					"and persona. Modes use threshold filtering (multiple can activate); "+
					"personas use max-pooling (only the highest scorer wins, if any beats threshold 1). "+
					"Patterns are pre-compiled at server boot. Anti-patterns penalize false positives. "+
					"Returns a full diagnostic report with scores and triggers per component."),
			mcp.WithString("prompt",
				mcp.Required(),
				mcp.Description("The user prompt or message to route."),
			),
		),
		makeRouteHandler(router),
	)

	// Core surface — registered as compact closures with terse
	// descriptions and minimal schemas. The full Registry entries
	// remain canonical for CLI / substrate use; the MCP server
	// exposes the compact versions. WithToolFilter (set in main.go)
	// keeps only these from the registered set, so specialists from
	// the Registry above are filtered out of tools/list and
	// tools/call entirely. See docs/library/CONTEXT_EXPOSURE.md.

	// mpm_help: capability discovery. Registered as a closure
	// (not in tools.Registry) to avoid the init-order cycle that
	// arises when a registry entry's handler references the
	// registry itself.
	s.AddTool(
		mcp.NewTool("mpm_help",
			mcp.WithDescription(
				"Capability discovery. action=list: every MPM tool "+
					"name + reach_via_cli. action=show tool=<name>: "+
					"full description plus the registered JSON input "+
					"schema (input_schema: action vocabulary, required "+
					"fields, nested params). Specialists via 'mpm call <tool>'."),
			mcp.WithString("action",
				mcp.Required(),
				mcp.Description("list or show."),
			),
			mcp.WithString("tool",
				mcp.Description("Required for action=show."),
			),
		),
		makeHelpHandler(dm, ac),
	)

	// mpm_memory: compact surface. Full schema lives in
	// tools.Registry (used by CLI and substrate); the MCP server
	// exposes a minimal contract — enough for correct invocation.
	s.AddTool(
		mcp.NewTool("mpm_memory",
			mcp.WithDescription(
				"Persistent memory: save/query/show facts across "+
					"sessions. Required: action. Use projection=summary "+
					"(default, ~256 chars + pointer) for recall; "+
					"projection=full for unabridged content. delete is "+
					"reversible via restore; permanent shredding is "+
					"operator-only (CLI) and is refused here. Call "+
					"mpm_help show mpm_memory for the full schema."),
			mcp.WithString("action",
				mcp.Required(),
				mcp.Description("save | query | show | delete | restore | reinforce | weaken | snooze | patch | promote."),
			),
			mcp.WithObject("params",
				mcp.Description(
					"save: fact (string). query: query (string), "+
						"projection (summary|full), limit (number). "+
						"show: id (string). delete/restore: id (string). "+
						"reinforce/weaken: id (string), delta (number). "+
						"See mpm_help."),
			),
		),
		mcpAdapter(dm, ac, tools.MustByName("mpm_memory").Handler),
	)

	// mpm_context: compact surface. The wake-context action
	// (read_wake_context) is the most common; the other actions
	// (read_directives, proactive_recall_hint, query_global_rules,
	// record_global_rule, promote_to_global, route) remain
	// reachable via the full schema in tools.Registry.
	//
	// 2026-09-29 simplification: `recent_activity` and the three
	// `contextual_*` actions are diagnostic and observational surfaces
	// that the compact description used to omit. After dropping old
	// managed-block §1.2, agents connected through this compact
	// surface have no other source for the distinction. Added one
	// sentence below; full semantic coverage remains in
	// `internal/core/tools/registry_list.go::mpm_context` and
	// `mpm-agent-protocol.md §1.2`.
	registerCompactMpmContext(s, dm, ac)

	// mpm_help: capability discovery. Registered as a closure
	// (not in tools.Registry) to avoid the init-order cycle that
	// arises when a registry entry's handler references the
	// registry itself. Also covers handoff write/read so the model
	// has a single context surface for session state.
	//
	// (mpm_handoff and mpm_scratchpad removed from the initial
	// surface — handoff is reachable via mpm_context.write_handoff /
	// read_handoff; scratchpad is reachable via `mpm call
	// mpm_scratchpad` for sessions that need volatile state.)
}

// mcpAdapter wraps a registry HandlerFunc as an MCP server.ToolHandlerFunc.
//
// MCP requests arrive as mcp.CallToolRequest with arguments extracted via
// req.GetArguments() (a map[string]interface{}). The registry Handler
// already takes that shape directly — we just need to:
//   - convert errors to mcp.NewToolResultErrorFromErr
//   - apply the OutputPolicy (DecisionPass or DecisionSpill)
//   - convert the result to a JSON text result
//   - opportunistically fold any due scheduled_wakes into the response
//
// No arg-rewriting, no type assertions, no per-tool boilerplate. The
// contextAdapter is the closure used by the mpm_context MCP tool.
// It dispatches most actions to handleMpmContext, but routes the
// handoff sub-actions (write_handoff / read_handoff) to handleMpmHandoff
// — so the model has a single session-state surface covering wake,
// directives, route, and handoff in one tool. The full mpm_handoff
// tool (write/read/list/shred) remains in the substrate for direct
// access via `mpm call mpm_handoff`.
//
// D6: the adapter forwards the PER-CALL ActiveContext, not the captured
// process-level one. The captured `ac` has no per-call invocation id —
// mcpAdapter mints one per dispatch and hands it to the handler as the
// second argument. Using the captured one dropped the invocation
// identity on the floor for every mpm_context action, which meant a
// handoff written through `mpm_context write_handoff` produced a
// provenance row with no invocation id: the artifact existed and could
// not be joined back to the call that wrote it.
//
// The per-call context is a strict superset of the captured one (mcpAdapter
// copies it and fills in the invocation id), so nothing else changes.
func contextAdapter(dm *core.DatabaseManager, ac core.ActiveContext) tools.HandlerFunc {
	handoffHandler := tools.MustByName("mpm_handoff").Handler
	contextHandler := tools.MustByName("mpm_context").Handler
	return func(_ core.CoreDB, callAC core.ActiveContext, payload map[string]interface{}) (interface{}, error) {
		// Prefer the per-call context; fall back to the captured one if a
		// caller ever invokes the adapter without one.
		effectiveAC := callAC
		if effectiveAC.InvocationID == "" && ac.InvocationID != "" {
			effectiveAC = ac
		}
		action, _ := payload["action"].(string)
		switch action {
		case "write_handoff", "read_handoff":
			// Re-shape the action to what handleMpmHandoff expects.
			reshaped := map[string]interface{}{}
			for k, v := range payload {
				reshaped[k] = v
			}
			// Strip the "_handoff" suffix — write_handoff → write,
			// read_handoff → read. TrimSuffix, not TrimPrefix (the
			// latter was a typo that silently forwarded the model-
			// facing name unchanged into the substrate handler,
			// which then rejected it). 2026-09-08 regression guard:
			// TestContextAdapter_HandoffDispatchRewritesSuffix
			// pins this contract.
			reshaped["action"] = strings.TrimSuffix(action, "_handoff")
			return handoffHandler(dm, effectiveAC, reshaped)
		default:
			return contextHandler(dm, effectiveAC, payload)
		}
	}
}

// 30+ previous handle*() functions collapsed to this single closure.
func mcpAdapter(dm *core.DatabaseManager, ac core.ActiveContext, handler tools.HandlerFunc) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		payload := req.GetArguments()
		if payload == nil {
			payload = map[string]interface{}{}
		}
		// Per-call invocation correlation. Handler and audit share the same ID
		// so work_events.invocation_id == tool_invocations.invocation_id for
		// this turn. Honors MPM_FRAMEWORK/MPM_PROVENANCE_FRAMEWORK already on ac.
		callAC := ac
		// F11.1 (AR-001B): refresh the canonical MPM session identity on
		// every call. `ac` is built once at boot, but `mpm session
		// allocate`/`rotate` (and a handoff write) update the
		// workspace-scoped active.json while this process is running.
		// CurrentMPMSessionID reads that state and never allocates.
		// Deliberately NOT ActiveContext.SessionID (the native host
		// session) and not MPM_SESSION_ID (correlation metadata).
		callAC.MPMSessionID = core.CurrentMPMSessionIDFresh()
		if callAC.InvocationID == "" {
			callAC.InvocationID = uuid.NewString()
		}
		if callAC.FrameworkName == "" {
			callAC.FrameworkName = "mcp"
		} else if callAC.FrameworkName == "mcp" {
			// keep mcp
		}
		startedAt := time.Now()
		result, err := handler(dm, callAC, payload)
		completedAt := time.Now()
		// Audit insert is best-effort; audit failures must not propagate
		// to the MCP client (see audit_hook.go for isolation contract).
		//
		// issue #178 (F2): the insert is DEFERRED. It used to be paid
		// inline, with the substrate's full durable-write retry budget:
		// under a held write lock it delayed the MCP response by ~33 s
		// for a row the client never sees, and then lost the row
		// anyway. Deferred, the obligation is retried until it lands
		// and the response is not delayed.
		auditAC := callAC
		auditStatus := "success"
		if err != nil {
			auditStatus = "error"
		}
		// SNAPSHOT THE CLOSURE'S INPUTS.
		//
		// The closure below runs on the deferred queue's worker
		// goroutine, long after this function has returned. A Go
		// closure captures the VARIABLE, not its value, so capturing
		// `err` directly would have the worker read a variable this
		// scope keeps writing — the output-policy check below
		// reassigns `err` — which is a data race (and a wrong audit
		// row: the worker could read the policy error instead of the
		// handler's).
		//
		// Every value the closure needs is therefore copied into a
		// local that is never written again, so the worker sees a
		// snapshot of the dispatch as it was.
		auditErr := err
		auditToolName := req.Params.Name
		auditPayload := payload
		auditAction := extractAction(payload)
		//
		// The class is EVIDENCE, not telemetry.
		//
		// The per-invocation row is read by the drill scorer, the
		// recent-activity feed and the citation resolver, so its loss
		// is a loss of a record of what the agent did — not a lost
		// counter. The queue reserves capacity for evidence so that a
		// burst of retrieval telemetry cannot crowd it out.
		//
		// The refusal is HANDLED (issue #178, F2 remediation). A false
		// return means the row was NOT queued and will not be written
		// at all. The fallback is deliberately NOT a synchronous write:
		// under the saturation that causes a refusal, a synchronous
		// write would pay the full busy-handler wait on the MCP
		// response path and would most likely fail for the same
		// reason. The loss is REPORTED — loudly, with a count —
		// rather than paid for in the client's wall clock and then
		// lost anyway.
		accepted := core.DeferDurableWrite(core.DeferredWriteEvidence, "tool_invocations", func() error {
			return recordToolInvocation(dm, auditAC, auditToolName, auditPayload,
				startedAt, completedAt, auditAction, auditStatus, auditErr)
		})
		if !accepted {
			slog.Error("the per-invocation audit row was REFUSED by the deferred queue; this invocation was not recorded",
				"tool", auditToolName,
				"action", auditAction,
				"status", auditStatus,
				"class", "evidence",
				"consequence", "the invocation is not in tool_invocations")
		}
		if err != nil {
			// Partial-diagnostic preservation. A handler may return a
			// structured result together with the error (compact does on a
			// mid-drain failure, reporting failed_batch / failure_reason /
			// raw_remaining). NewToolResultErrorFromErr carried only the
			// error string, so the diagnostic was lost at the transport.
			//
			// The MCP tool-error semantics are deliberately UNCHANGED:
			// IsError stays true, and the first content block is still the
			// "<tool> failed: <err>" text, so any client that reads only
			// that sees exactly what it saw before. The structured payload
			// is appended as an ADDITIONAL block rather than replacing or
			// reshaping the error text.
			//
			// Appending — rather than returning a successful result carrying
			// the metadata — is the point: an actual operational failure
			// must never be laundered into a success to carry diagnostics.
			errResult := mcp.NewToolResultErrorFromErr(
				tools.ErrorTextForResult(req.Params.Name, err), err)
			if payload := partialResultPayload(result, err); payload != nil {
				errResult.Content = append(errResult.Content, payload)
			}
			return errResult, nil
		}

		// Marshal once — used for both output policy decision and response.
		jsonBytes, jErr := json.Marshal(result)
		if jErr != nil {
			jsonBytes = []byte(fmt.Sprintf("%q", fmt.Sprintf("%v", result)))
		}

		// Apply the output policy using the already-serialized bytes.
		decision, threshold, err := outputPolicy_.Apply(ctx, jsonBytes)
		if err != nil {
			// Policy check failed (e.g. context cancelled); return error.
			return mcp.NewToolResultError("output policy check failed: " + err.Error()), nil
		}

		// Phase 1 blob telemetry: log output policy decision.
		// Alpha-4 D-004: demoted to Debug — these are operational
		// telemetry, not operational faults. With mpm-mcp discarding
		// logs to io.Discard by default (see main.go), they don't
		// pollute the stdio protocol unless MPM_VERBOSE=1 is set.
		decisionStr := map[tools.Decision]string{tools.DecisionPass: "pass", tools.DecisionSpill: "spill"}[decision]
		slog.Debug("mcp_output_policy",
			"decision", decisionStr,
			"serialized_bytes", len(jsonBytes),
			"threshold_bytes", threshold,
			"tool", req.Params.Name,
		)

		var content []mcp.Content

		if decision == tools.DecisionSpill {
			// Never spill a resolve result into another pointer: resolving a
			// pointer must return content, not a pointer to a pointer. The
			// handler bounds its output below the threshold; this guard is
			// the fail-closed backstop against recursive indirection (#338).
			if req.Params.Name == "mpm_resolve" {
				return mcp.NewToolResultError(fmt.Sprintf(
					"mpm_resolve result exceeds the inline output threshold (%d > %d bytes); retry using offset/next_offset bounded pages (or set full=false with a smaller max_bytes)",
					len(jsonBytes), threshold)), nil
			}
			// Spill: store result in blob store and return an envelope.
			ttl := blobStore.TTL()
			meta := blobstore.Metadata{
				SourceTool:  req.Params.Name,
				SizeBytes:   int64(len(jsonBytes)),
				ContentType: "application/json",
				CreatedAt:   time.Now(),
				ExpiresAt:   time.Now().Add(ttl),
			}
			ptr, putErr := blobStore.Put(ctx, bytes.NewReader(jsonBytes), meta)
			if putErr != nil {
				slog.Error("mcp_spill_failed",
					"error", putErr.Error(),
					"serialized_bytes", len(jsonBytes),
					"tool", req.Params.Name,
				)
				return mcp.NewToolResultError("internal: spill failed; result suppressed"), nil
			}

			// Phase 1 blob telemetry: log successful spill.
			// Alpha-4 D-004: demoted to Debug — see sibling mcp_output_policy
			// note for rationale.
			slog.Debug("mcp_spill",
				"blob_id", ptr.ID,
				"size_bytes", meta.SizeBytes,
				"content_type", meta.ContentType,
				"expires_at_unix", meta.ExpiresAt.Unix(),
				"tool", req.Params.Name,
				"call_id", "", // not available in this context
			)

			// Build preview from first keys of the result object.
			preview := buildSpillPreview(jsonBytes)

			envelope := map[string]interface{}{
				"status":       "spilled",
				"pointer":      fmt.Sprintf("mpm://blob/%s", ptr.ID),
				"size_bytes":   int64(len(jsonBytes)),
				"content_type": "application/json",
				"source_tool":  req.Params.Name,
				"preview":      preview,
				"expires_at":   meta.ExpiresAt.Format(time.RFC3339),
			}
			envBytes, _ := json.Marshal(envelope)
			content = []mcp.Content{
				mcp.TextContent{Type: mcp.ContentTypeText, Text: string(envBytes)},
			}
		} else {
			// Pass: return the JSON result directly.
			content = []mcp.Content{
				mcp.TextContent{Type: mcp.ContentTypeText, Text: string(jsonBytes)},
			}
		}

		// Opportunistic wake fold — compatibility safety net for the
		// deadline-driven mpm-scheduler daemon. As of the deadline-driven
		// work, mpm-scheduler is the authoritative dispatcher for
		// notification-kind scheduled_wakes at their target_time. This
		// fold remains so that MCP tool responses surface due wakes to
		// the agent immediately, even when the daemon is unavailable,
		// and without waiting for the bounded-sleep floor in Run().
		//
		// Atomic safety: dm.CheckPendingWakes performs an UPDATE WHERE
		// fired=0 in a single transaction. The daemon's dispatchClaim
		// uses the same shape. Exactly one wins on a race.
		//
		// check for due wakes and prepend a visually distinct XML
		// notification block. Uses the raw JSON text for the primary
		// content so any client that doesn't understand the wake block
		// still gets clean machine-readable output.
		if dm != nil {
			if due, dErr := dm.CheckPendingWakes(time.Now(), nil); dErr == nil && len(due) > 0 {
				notification := core.FormatWakeNotification(due)
				prepended := make([]mcp.Content, 0, len(content)+1)
				prepended = append(prepended, mcp.TextContent{
					Type: mcp.ContentTypeText,
					Text: notification,
				})
				prepended = append(prepended, content...)
				content = prepended
			}
		}

		return &mcp.CallToolResult{Content: content}, nil
	}
}

// makeRouteHandler is the only per-tool MCP handler that survives —
// route closes over the *Router (constructed once at server boot),
// which is not in the registry because the registry has no router
// reference. Every other tool uses the generic mcpAdapter.
func makeRouteHandler(router *core.Router) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		prompt, _ := req.GetArguments()["prompt"].(string)
		if prompt == "" {
			return mcp.NewToolResultError("prompt is required"), nil
		}
		return jsonResult(router.Evaluate(prompt)), nil
	}
}

// makeHelpHandler serves mpm_help, MPM's capability-discovery surface.
//
// It iterates the live tools.Registry (the canonical source of truth)
// and emits a terse JSON catalog. Specialists that the default initial
// surface hides from tools/list are still listed here, with
// reach_via_cli pointing at the mpm call escape hatch — so agents that
// need a specialist tool have a deterministic discovery path that does
// not depend on host-side listChanged support.
//
// The show action returns the tool's description AND its registered
// JSON input schema, because the approved behavioural contract tells
// agents to obtain the appropriate schema before invoking an unfamiliar
// operation — and a description is not a schema.
//
// The catalogue itself lives in tools.Help, so the native MCP surface
// and the `mpm call mpm_help` CLI fallback cannot drift apart: an
// agent must not discover a different schema depending on which
// transport it used. This handler only adapts the MCP envelope (a JSON
// text result, or an error result) to that shared implementation.
func makeHelpHandler(dm *core.DatabaseManager, ac core.ActiveContext) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		action, _ := args["action"].(string)
		toolName, _ := args["tool"].(string)
		result, err := tools.Help(action, toolName)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return jsonResult(result), nil
	}
}

// jsonResult marshals v to JSON and wraps it in an mcp text result.
// Errors during marshalling fall back to a quoted string so the
// handler still returns a useful response.
func jsonResult(v interface{}) *mcp.CallToolResult {
	b, err := json.Marshal(v)
	if err != nil {
		return mcp.NewToolResultText(fmt.Sprintf("%q", fmt.Sprintf("%v", v)))
	}
	return mcp.NewToolResultText(string(b))
}

// mcpAdapterForTest wires test doubles into the global policy/blob vars
// and delegates to mcpAdapter. The defer restores the originals so tests
// are fully isolated from each other. Callers must call RestoreGlobals() after
// all adapter calls complete.
func mcpAdapterForTest(dm *core.DatabaseManager, ac core.ActiveContext, handler tools.HandlerFunc, bs blobstore.BlobStore, op tools.OutputPolicy) (func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error), func()) {
	origBS := blobStore
	origOP := outputPolicy_
	blobStore = bs
	outputPolicy_ = op
	restore := func() {
		blobStore = origBS
		outputPolicy_ = origOP
	}
	return mcpAdapter(dm, ac, handler), restore
}

// ── Arg helpers ────────────────────────────────────────────────────────────

// parseNum extracts a numeric value from a JSON-decoded arg.
// Defaults to def when the value is missing or the wrong type.
// Accepts float64, int, int64 (covers every JSON number encoding
// the MCP server is likely to see).
func parseNum(v interface{}, def float64) float64 {
	if v == nil {
		return def
	}
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	}
	return def
}

// stringArg returns the string value of v (empty string if not a string).
func stringArg(v interface{}) string {
	s, _ := v.(string)
	return s
}

// defaultString returns s (if non-string) or defaultStr.
func defaultString(v interface{}, defaultStr string) string {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return defaultStr
}

// parseStringSliceArg accepts a string (comma-separated) or []interface{}
// (each must be a string). Returns nil for any other shape or empty
// input. The opencode plugin emits arrays; many clients flatten to CSV
// when the tool schema is a string — accept both shapes.
func parseStringSliceArg(v interface{}) []string {
	switch t := v.(type) {
	case nil:
		return nil
	case string:
		if t == "" {
			return nil
		}
		parts := strings.Split(t, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
		return out
	case []interface{}:
		out := make([]string, 0, len(t))
		for _, x := range t {
			if s, ok := x.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return t
	}
	return nil
}

// partialResultPayload renders the structured partial diagnostic that a
// handler returned alongside an error, as a second MCP content block.
//
// Returns nil when the handler produced no diagnostic field, which keeps
// the common (nil, err) response byte-identical to what it was before
// partial-result preservation existed.
//
// The block is marked with a "partial_result" key so a client can tell
// it apart from the primary payload: this text is diagnostic detail
// accompanying a FAILURE, not a successful result. `success` is false
// inside it, matching the tool result's IsError=true.
func partialResultPayload(result interface{}, err error) mcp.Content {
	envelope := tools.ErrorEnvelopeWithResult(result, err)
	// Suppress the block when it would carry nothing the error text does
	// not already say.
	//
	// The test is "does the envelope contain a field beyond success and
	// error?", NOT "does it have more than two keys?". Those differ for a
	// result made up entirely of reserved keys — a handler returning
	// {"success":true,"error":"..."} produces a two-key envelope whose
	// values were OVERWRITTEN by the transport, so counting keys would
	// suppress a block that does carry the corrected verdict.
	if !tools.HasDiagnosticFields(envelope) {
		return nil
	}
	payload := map[string]interface{}{"partial_result": envelope}
	data, mErr := json.Marshal(payload)
	if mErr != nil {
		return nil
	}
	return mcp.TextContent{Type: mcp.ContentTypeText, Text: string(data)}
}

// buildSpillPreview extracts a preview from a spilled JSON result.
// Returns approximate item count and first few keys for the spill envelope.
func buildSpillPreview(jsonBytes []byte) map[string]interface{} {
	var v interface{}
	if err := json.Unmarshal(jsonBytes, &v); err != nil {
		return map[string]interface{}{"kind": "unknown", "approx_items": 0, "first_keys": []string{}}
	}

	result := map[string]interface{}{"kind": "unknown", "approx_items": 0, "first_keys": []string{}}

	switch val := v.(type) {
	case []interface{}:
		result["kind"] = "array"
		result["approx_items"] = len(val)
	case map[string]interface{}:
		result["kind"] = "json"
		result["approx_items"] = len(val)
		keys := make([]string, 0, 5)
		for k := range val {
			if len(keys) >= 5 {
				break
			}
			keys = append(keys, k)
		}
		result["first_keys"] = keys
	default:
		result["kind"] = fmt.Sprintf("%T", v)
	}

	return result
}
