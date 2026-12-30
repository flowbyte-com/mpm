package tools

import "encoding/json"

// Registry is the single authoritative list of every MPM tool.
// Both `mpm call <name>` (CLI) and the MCP server iterate this slice.
//
// Adding a new tool:
//  1. Write the handler in handlers.go (signature: HandlerFunc).
//  2. Append a Tool entry below with name, description, schema, handler.
//  3. Done. Both surfaces pick it up automatically.
//
// Schema field is a raw JSON-Schema snippet. Both the CLI (for
// future `--help` introspection) and the MCP server (via
// NewToolWithRawSchema) consume it. Hand-writing JSON-Schema is
// verbose but explicit and survives the absence of a schema-builder
// dependency. See schema_test.go for a coverage check that every
// Registry entry has a non-empty schema.
//
// The Registry is intentionally a slice, not a map. Linear scan is
// fine for ~50 tools; the explicit ordering makes this file readable
// as a directory of capabilities.
var Registry = []Tool{
	{
		Name: "mpm_memory",
		Description: `Persistent memory for facts, learnings, and context the agent needs to carry across sessions.
Use when: you learn something worth remembering (a fact, a lesson, a decision context); you need to find something you previously stored; or you want to mark something as long-term and suppress it from casual retrieval; you want to commit a milestone against a long-term goal (commit_milestone).
Do not use when: the information is ephemeral working context (use mpm_scratchpad instead); you are making a commitment or tracking work (use mpm_work instead).
For broad queries, projection defaults to 'summary' to keep context bounded. Use projection='full' or mpm_resolve ONLY when reading the complete unabridged content of a specific pointer.
Lifecycle asymmetry: delete is soft (the row stays with deleted_at stamped; action=restore brings it back). Reversible via action=restore.
Lifecycle asymmetry: permanent shredding (hard delete with cascade cleanup of dependent topic_memberships, memory_revisions, confidence_history — and a linked theory) is operator-only and is NOT an agent action. It is refused at the execution point for MCP and 'mpm call'; no payload field unlocks it. An operator can shred permanently with 'mpm memory shred <id>'. Agents retire memories with action=delete and undo with action=restore.
Lifecycle asymmetry: weaken uses an internal floor-protected path (the weight cannot drop below the safety floor of 1). reinforce and weaken accept the same delta shape but their internal mechanics differ; the user-visible contract is symmetric.`,

		Schema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"action": {"type": "string", "enum": ["save","query","show","delete","restore","reinforce","weaken","snooze","set_weight","patch","promote","review","synthesize","challenge","restore_challenge","commit_milestone"]},
				"params": {
					"type": "object",
					"properties": {
						"fact":             {"type": "string"},
						"collection":       {"type": "string"},
						"tags":            {"type": "array", "items": {"type": "string"}},
						"weight":          {"type": "number"},
						"ttl":             {"type": "string"},
						"query":           {"type": "string"},
						"limit":           {"type": "number"},
						"scope":           {"type": "string", "enum": ["all","local","shared"]},
						"projection":      {"type": "string", "enum": ["summary", "full"], "default": "summary", "description": "Output detail level. Defaults to summary."},
						"memory_id":       {"type": "string", "description": "Canonical id field (snake_case). The legacy camelCase alias 'memoryId' is still accepted at runtime for backward compat but is no longer advertised as a valid schema field."},
						"delta":           {"type": "number"},
						"days":            {"type": "number"},
						"patch":           {"type": "object"},
						"evidence":         {"type": "string", "description": "action=challenge only: the observation that contradicts the memory. Other actions reject a non-empty value rather than discard it; to attach evidence to a saved memory use mpm_evidence action=add."},
						"summary":         {"type": "string"},
						"flavor":          {"type": "string", "enum": ["shipped","insight"]},
						"_confidence_band": {"type": "string"},
						"_reasoning_depth": {"type": "string"}
					},
					"additionalProperties": true
				}
			},
			"required": ["action"]
		}`),
		Handler: handleMpmMemory,
	},
	{
		Name: "mpm_theories",
		Description: `Hypothesis management with explicit validation criteria and resolution.
Use when: you form a hypothesis about causality ("I think the FTS tokenizer is producing different results on this OS") and can define a concrete test that would confirm or disprove it. Theories are not guesses — they are testable claims with defined success conditions.
Do not use when: you just want to remember something (mpm_memory); you have a confirmed decision (mpm_decisions).`,
		Schema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"action": {"type": "string", "enum": ["propose","resolve","show","list","query"]},
				"params": {
					"type": "object",
					"oneOf": [
						{
							"properties": {
								"hypothesis":        {"type": "string", "minLength": 1, "description": "Required. The hypothesis being proposed."},
								"validation_criteria": {"type": "string"},
								"tags":             {"type": "array", "items": {"type": "string"}},
								"dependencies":     {"type": "array", "items": {"type": "string"}},
								"source_ids":       {"type": "array", "items": {"type": "string"}},
								"source_type":      {"type": "string", "enum": ["memory","theory","decision","lesson","work","tool_invocation"], "description": "Optional. Declares the type of EVERY id in source_ids, so each citation is typed and validated: a cited id that does not resolve as that type rejects the whole proposal and leaves no partial record. Omit it and the citations are recorded in the historical untyped way (type auto-resolved, not validated)."}
							},
							"required": ["hypothesis"]
						},
						{
							"properties": {
								"id":         {"type": "string", "description": "Canonical: the id of the theory being resolved. At least one identity field is required - id, or the compatibility aliases theoryId / theory_id.", "examples": ["T-8f3c1a9d2b7e405"]},
								"theoryId":   {"type": "string", "description": "Compatibility alias for id."},
								"theory_id":  {"type": "string", "description": "Compatibility alias for id."},
								"conclusion": {"type": "string", "minLength": 1, "description": "Required. What the evidence showed - free text.", "examples": ["The reproduction ran on 3 machines with the same result"]},
								"status":     {"type": "string", "description": "Canonical outcome: proven or disproven. At least one outcome is required - status, a status alias, or an arbitration winner. The handler reads the outcome from status, then new_status, then newStatus - the first non-empty one wins - and refuses two supplied keys that disagree; it never reads new_status when both status and newStatus are supplied.", "examples": ["proven", "disproven"]},
								"newStatus":  {"type": "string", "description": "Compatibility alias for status (proven | disproven). The handler reads the outcome from status, then new_status, then newStatus - the first non-empty one wins."},
								"new_status": {"type": "string", "description": "Compatibility alias for status (proven | disproven). The handler reads the outcome from status, then new_status, then newStatus - the first non-empty one wins."},
								"winner_id":  {"type": "string", "description": "Canonical: the id of the winning theory. An arbitration winner selects the outcome, so it needs no status - and a status supplied alongside it is ignored, exactly as the handler ignores it."},
								"winnerId":   {"type": "string", "description": "Compatibility alias for winner_id."}
							},
							"required": ["conclusion"],
							"allOf": [
								{"anyOf": [
									{"required": ["id"],        "properties": {"id":        {"minLength": 1}}},
									{"required": ["theoryId"],  "properties": {"theoryId":  {"minLength": 1}}},
									{"required": ["theory_id"], "properties": {"theory_id": {"minLength": 1}}}
								]},
								{"anyOf": [
									{"required": ["status"],     "properties": {"status":     {"minLength": 1}}},
									{"required": ["newStatus"],  "properties": {"newStatus":  {"minLength": 1}}},
									{"required": ["new_status"], "properties": {"new_status": {"minLength": 1}}},
									{"required": ["winner_id"],  "properties": {"winner_id":  {"minLength": 1}}},
									{"required": ["winnerId"],   "properties": {"winnerId":   {"minLength": 1}}}
								]},
								{"anyOf": [
									{"anyOf": [
										{"required": ["winner_id"], "properties": {"winner_id": {"minLength": 1}}},
										{"required": ["winnerId"],  "properties": {"winnerId":  {"minLength": 1}}}
									]},
									{"not": {"anyOf": [
										{"required": ["winner_id"], "properties": {"winner_id": {"minLength": 1}}},
										{"required": ["winnerId"],  "properties": {"winnerId":  {"minLength": 1}}}
									]},
									 "allOf": [
										{"anyOf": [
											{"not": {"required": ["status"],     "properties": {"status":     {"minLength": 1}}}},
											{"required": ["status"],             "properties": {"status":     {"minLength": 1, "enum": ["proven", "disproven"]}}}
										]},
										{"anyOf": [
											{"not": {"required": ["newStatus"],  "properties": {"newStatus":  {"minLength": 1}}}},
											{"required": ["newStatus"],          "properties": {"newStatus":  {"minLength": 1, "enum": ["proven", "disproven"]}}}
										]},
										{"anyOf": [
											{"not": {"required": ["new_status"], "properties": {"new_status": {"minLength": 1}}}},
											{"required": ["new_status"],         "properties": {"new_status": {"minLength": 1}},
											 "anyOf": [
												{"not": {"allOf": [
													{"required": ["status"],    "properties": {"status":    {"minLength": 1}}},
													{"required": ["newStatus"], "properties": {"newStatus": {"minLength": 1}}}
												]},
												 "properties": {"new_status": {"enum": ["proven", "disproven"]}}},
												{"allOf": [
													{"required": ["status"],    "properties": {"status":    {"minLength": 1}}},
													{"required": ["newStatus"], "properties": {"newStatus": {"minLength": 1}}}
												]}
											 ]}
										]}
									 ]}
								]}
							]
						}
					],
					"additionalProperties": true
				}
			},
			"required": ["action"]
		}`),
		Handler: handleMpmTheories,
	},
	{
		Name: "mpm_decisions",
		Description: `Immutable record of architectural choices and the reasoning behind them.
Use when: you make a choice between approaches ("we chose SQLite WAL mode over DELETE journal for concurrent access") and want to preserve the rationale so future-you understands why, even when the alternative is no longer fresh in context.
Do not use when: the choice is trivial or easily reversible; you just want to store a fact (mpm_memory).`,
		Schema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"action": {"type": "string", "enum": ["record","supersede","invalidate","show","list","query"]},
				"params": {"type": "object", "description": "Action-specific params envelope. Per-action shape is constrained by the oneOf branches below; the top-level declaration here exists so the schema accurately reflects what handleMpmDecisions reads (via extractParamsOrFail)."}
			},
			"required": ["action"],
			"oneOf": [
				{
					"description": "State-changing: record a new decision. Required: params.choice. Optional: params.context, params.rationale, params.outcome, params.tags, params.source_ids.",
					"x-mpm-effect": "state-changing",
					"properties": {
						"action": {"const": "record"},
						"params": {
							"type": "object",
							"properties": {
								"choice":    {"type": "string"},
								"context":   {"type": "string"},
								"rationale": {"type": "string"},
								"outcome":   {"type": "string"},
								"tags":      {"type": "array", "items": {"type": "string"}},
								"source_ids": {"type": "array", "items": {"type": "string"}}
							},
							"required": ["choice"],
							"additionalProperties": true
						}
					},
					"required": ["params"]
				},
				{
					"description": "State-changing: supersede a decision with a replacement. Required: params.id (alias params.original_id) and params.choice. Optional: params.context, params.rationale, params.outcome, params.tags, params.source_ids.",
					"x-mpm-effect": "state-changing",
					"properties": {
						"action": {"const": "supersede"},
						"params": {
							"type": "object",
							"properties": {
								"id":          {"type": "string", "description": "Canonical id of the decision being superseded."},
								"original_id": {"type": "string", "description": "Backward-compat alias for id."},
								"choice":    {"type": "string"},
								"context":   {"type": "string"},
								"rationale": {"type": "string"},
								"outcome":   {"type": "string"},
								"tags":      {"type": "array", "items": {"type": "string"}},
								"source_ids": {"type": "array", "items": {"type": "string"}}
							},
							"required": ["choice"],
							"anyOf": [
								{"required": ["id"]},
								{"required": ["original_id"]}
							],
							"additionalProperties": true
						}
					},
					"required": ["params"]
				},
				{
					"description": "State-changing: invalidate a decision without a replacement. Required: params.id (alias params.decision_id). Optional: params.reason.",
					"x-mpm-effect": "state-changing",
					"properties": {
						"action": {"const": "invalidate"},
						"params": {
							"type": "object",
							"properties": {
								"id":          {"type": "string", "description": "Canonical id of the decision being invalidated."},
								"decision_id": {"type": "string", "description": "Backward-compat alias for id."},
								"reason":      {"type": "string"}
							},
							"anyOf": [
								{"required": ["id"]},
								{"required": ["decision_id"]}
							],
							"additionalProperties": true
						}
					},
					"required": ["params"]
				},
				{
					"description": "Read-only: return one decision by params.id.",
					"x-mpm-effect": "read-only",
					"properties": {
						"action": {"const": "show"},
						"params": {
							"type": "object",
							"properties": {
								"id": {"type": "string"}
							},
							"required": ["id"],
							"additionalProperties": true
						}
					},
					"required": ["params"]
				},
				{
					"description": "Read-only: list decisions. Optional: params.status (active|all|superseded|invalidated), params.limit, params.tags.",
					"x-mpm-effect": "read-only",
					"properties": {
						"action": {"const": "list"},
						"params": {
							"type": "object",
							"properties": {
								"status": {"type": "string"},
								"limit":  {"type": "number"},
								"tags":   {"type": "array", "items": {"type": "string"}}
							},
							"additionalProperties": true
						}
					},
					"required": ["params"]
				},
				{
					"description": "Read-only: free-text FTS query over decisions. Required: params.query. Optional: params.status (active|all|superseded|invalidated), params.limit.",
					"x-mpm-effect": "read-only",
					"properties": {
						"action": {"const": "query"},
						"params": {
							"type": "object",
							"properties": {
								"query":  {"type": "string"},
								"status": {"type": "string"},
								"limit":  {"type": "number"}
							},
							"required": ["query"],
							"additionalProperties": true
						}
					},
					"required": ["params"]
				}
			]
		}`),
		Handler: handleMpmDecisions,
	},
	{
		Name: "mpm_lessons",
		Description: `Durable lessons from failures, anti-patterns, and hard-won insights.
Use when: something failed and you want to make sure the system never repeats the same mistake; you encounter an unexpected success and want to record why it worked; you want to tag a memory as a "warning" or "practice" so it surfaces in future relevant contexts.
Do not use when: you are documenting a decision (mpm_decisions) or forming a testable hypothesis (mpm_theories).
For broad queries, projection defaults to 'summary' to keep context bounded. Use projection='full' or mpm_resolve ONLY when reading the complete unabridged content of a specific pointer.
TRUST ASYMMETRY: a lesson is TRUSTED ON ARRIVAL — the lesson surface has no pending state, so a row there is immediately in the trusted retrieval set. Creating one is therefore OPERATOR-ONLY and is refused at the execution point for MCP and 'mpm call'; no payload field unlocks it. An agent records the experience with action=propose, which writes a PENDING proposal that an operator reviews and promotes with 'mpm lesson promote <id>'. A proposal is NOT a lesson: it does not appear in lesson search, lesson list, or the wake context until it is promoted.
Lifecycle asymmetry: delete is soft and reversible via action=restore. Permanent shredding (hard delete of the row and its FTS entry) is operator-only and is NOT an agent action: it is refused at the execution point for MCP and 'mpm call', and no payload field unlocks it. An operator can shred permanently with 'mpm lesson shred <id>'.`,
		Schema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"action": {"type": "string", "enum": ["propose","search","list","delete","restore"]},
				"params": {
					"type": "object",
					"properties": {
						"fact":       {"type": "string", "description": "The lesson text. Required by action=propose."},
						"type":      {"type": "string", "enum": ["insight","warning","practice"]},
						"tags":      {"type": "array", "items": {"type": "string"}},
						"query":     {"type": "string"},
						"id":        {"type": "string", "description": "Canonical id (used by delete/restore)."},
						"lesson_id": {"type": "string", "description": "Backward-compat alias for id on delete/restore."},
						"projection": {"type": "string", "enum": ["summary", "full"], "default": "summary", "description": "Output detail level. Defaults to summary."}
					},
					"additionalProperties": true
				}
			},
			"required": ["action"]
		}`),
		Handler: handleMpmLessons,
	},
	{
		Name: "mpm_topics",
		Description: `Topic labels for clustering related memories and organizing knowledge.
Use when: you want to link multiple memories under a shared theme ("UN-system", "Qatar-Mission", "eCryptfs-boot-order") so future queries can surface the full cluster with a single term.
Do not use when: you just want to store a single fact (mpm_memory save); you need to track work (mpm_work).`,
		Schema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"action": {"type": "string", "enum": ["create","search","link","unlink","list","show"]},
				"params": {
					"type": "object",
					"properties": {
						"name":        {"type": "string"},
						"description": {"type": "string"},
						"query":      {"type": "string"},
						"limit":     {"type": "number"},
						"memory_id": {"type": "string"},
						"topic_id":  {"type": "string"}
					},
					"additionalProperties": true
				}
			},
			"required": ["action"]
		}`),
		Handler: handleMpmTopics,
	},
	{
		Name: "mpm_references",
		Description: `Search and read previously ingested external documents: PDFs, specs, API and framework documentation, whitepapers, books, fetched web pages.
Use when: you need authoritative source material — API references, framework manuals, specifications, or previously acquired external material. Search first (action search with a query), then read the document itself with action read using the id — do not act on a search-result summary alone.

REFERENCES ARE A SEPARATE SUBSYSTEM FROM MEMORIES: a memory query or collection listing does not establish whether the reference corpus holds a document, so an empty memory search is NOT evidence of absence. Search here before concluding something is unavailable.

Every result carries a freshness classification (current, stale, version-bound, historical, unknown); check it before relying on technical documentation, because a reference can be relevant and still be not current.

Getting material in:
- action add takes EITHER "filepath" (a local document: .md, .txt, .html, .pdf, .epub) OR "url" (an http(s) documentation page MPM fetches for you), plus optional "tags", "reason" and "chunk_size". Supplying both is an error, never a silent preference.
- action import takes "documents": [{path|url, tags, reason}] for a whole corpus, and reports each document's own status.
- Ingestion is idempotent: the same source resolves to the same document, so re-adding unchanged material writes nothing.
- To check what is already there, action list enumerates the corpus and action search looks it up.

Read the outcome, not just success: "status" is imported | updated | unchanged | duplicate. "duplicate" means several existing documents already resolve to that source and nothing was written — the repair is the CLI diagnostic "mpm reference duplicates". "pending_embeddings" > 0 means lexical search works but semantic search does not yet see those chunks; "semantic_searchable" says which.

Search results carry provenance: doc_title, section, source_path (absolute path or effective URL), source_kind, chunk_id and doc_id. Cite from those rather than restating the body.

Do not use when: the material is ephemeral, or you only want to record a URL for later — use mpm_evidence action=add with reference_url, which stores the pointer durably on the evidence row without fetching it.`,
		Schema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"action": {"type": "string", "enum": ["add","import","read","search","list"]},
				"params": {
					"type": "object",
					"properties": {
						"filepath":     {"type": "string", "description": "action=add: local document to ingest (.md, .txt, .html, .pdf, .epub). Mutually exclusive with url."},
						"url":          {"type": "string", "description": "action=add: http(s) documentation page to fetch and ingest. Mutually exclusive with filepath. Loopback, private, link-local and non-http(s) destinations are refused."},
						"title":        {"type": "string", "description": "Optional title override; otherwise the document's own title (or the filename) is used."},
						"tags":         {"type": "array", "items": {"type": "string"}, "description": "Labels for the document. Merged with any tags already stored for the same source."},
						"reason":       {"type": "string", "description": "Why this document is being imported (the seed of the admission justification)."},
						"chunk_size":   {"type": "integer", "minimum": 64, "maximum": 2048, "description": "Target chunk size in tokens. Defaults to 512."},
						"documents":    {"type": "array", "items": {"type": "object"}, "description": "action=import: inline list of {path|url, tags, reason, title, chunk_size}. Each entry reports its own status."},
						"manifest":     {"type": "string", "description": "action=import: path to a JSON manifest {\"documents\": [...]} instead of an inline list."},
						"query":        {"type": "string", "description": "action=search: what to look for. Natural-language questions work; an all-token match is tried first."},
						"id":           {"type": "string", "description": "Reference doc id; required for the read action."},
						"limit":        {"type": "integer", "minimum": 1, "description": "Maximum number of results to return for the search action. Defaults to 20."},
						"offset":       {"type": "integer", "minimum": 0, "description": "Number of results to skip before returning rows. Defaults to 0."},
						"vector_weight": {"type": "number",  "minimum": 0, "maximum": 1, "description": "Weighting between lexical (FTS5) and vector similarity in the hybrid reference search. 0.0 = pure lexical, 1.0 = pure vector. Defaults to 0.5; values outside [0, 1] are clamped to 0.5."}
					},
					"additionalProperties": true
				}
			},
			"required": ["action"]
		}`),
		Handler: handleMpmReferences,
	},
	{
		Name: "mpm_evidence",
		Description: `Attach observations, test results, or external references as evidence to any artifact.
Use when: you want to substantiate a memory, theory, or decision with a concrete observation ("tested on 3 machines, same result"), a test output, a reproduction case, or an external source.
Do not use when: you are storing raw facts without evidentiary context (mpm_memory save). Evidence gives artifacts weight — use it when the truth of something is important enough to require proof.
Per-action requirements: list requires BOTH artifact_id and artifact_type (an artifact id alone is not enough to select a type-scoped evidence row). add requires artifact_id, type, source_group and created_by.`,
		Schema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"action": {"type": "string", "enum": ["add","list","source_groups"]},
				"params": {
					"type": "object",
					"properties": {
						"artifact_id":         {"type": "string"},
						"artifact_type":        {"type": "string", "enum": ["memory","theory","decision","lesson","work"],
							"description": "The artifact the evidence is attached to. The vocabulary is exactly the evidence table's CHECK constraint (memory, theory, decision, lesson, work) — 'skill' was previously advertised here and rejected by the database."},
						"type":               {"type": "string"},
						"source_group":        {"type": "string", "enum": ["filesystem","test","api_response","manual_review","git","ci","external","tool_invocation","api_call","process"],
							"description": "outcome=filesystem,test,api_response,manual_review; audit=git,ci,external; action=tool_invocation,api_call,process. Unknown values are rejected (F6)."},
						"strength":           {"type": "number"},
						"independence_factor": {"type": "number"},
						"created_by":         {"type": "string"},
						"notes":              {"type": "string"},
						"reference_url": {"type": "string", "description": "Optional explicit external reference identifying where this evidence came from. User-supplied reference metadata: MPM stores and returns it verbatim and does NOT fetch, resolve, or verify it. Must be an absolute http/https URL. Omit when there is no external reference. A reference identifies a source; it is not evidence that the source is correct, and it does not affect strength, confidence, or verification."}
					},
					"additionalProperties": true
				}
			},
			"required": ["action"],
			"oneOf": [
				{
					"properties": {
						"action": {"const": "add"},
						"params": {"type": "object", "required": ["artifact_id", "type", "source_group", "created_by"]}
					},
					"required": ["params"]
				},
				{
					"properties": {
						"action": {"const": "list"},
						"params": {"type": "object", "required": ["artifact_id", "artifact_type"]}
					},
					"required": ["params"]
				},
				{
					"properties": {
						"action": {"const": "source_groups"},
						"params": {"type": "object"}
					}
				}
			]
		}`),
		Handler: handleMpmEvidence,
	},
	{
		Name: "mpm_confidence",
		Description: `Inspect and reason about the system's certainty regarding any stored artifact.
Use when: you need to understand how reliable a piece of information is before acting on it; you want to see the evidence weight behind a memory, theory, or decision; you suspect memory degradation and want to audit the system's confidence signal.
Do not use when: you just want to store a fact (mpm_memory save).`,
		Schema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"action": {"type": "string", "enum": ["show","recompute","explain","history","changes","trend","quality"]},
				"params": {
					"type": "object",
					"properties": {
						"artifact_id":      {"type": "string", "description": "Artifact id for show, recompute, explain, history, trend, and optional changes filter."},
						"artifact_type":    {"type": "string", "description": "Artifact type (memory, theory, decision, lesson, work) for show, recompute, explain, history, trend, and optional changes filter."},
						"limit":            {"type": "number", "description": "Maximum rows for history or changes."},
						"since":            {"type": "number", "description": "changes only: absolute epoch-seconds lower bound."},
						"since_seconds_ago": {"type": "number", "description": "changes only: relative lookback window in seconds (wins over since when present)."},
						"window_days":      {"type": "number", "description": "trend only: lookback window in days (default 30)."}
					},
					"additionalProperties": true
				}
			},
			"required": ["action"]
		}`),
		Handler: handleMpmConfidence,
	},
	{
		Name: "mpm_retrieval_diagnose",
		Description: `Diagnostic for retrieval pipeline failures. Run this when your query returns unexpected results, zero results, or results in the wrong order.
Use when: you search for something you know is in memory but it doesn't appear; you want to understand why a particular result ranked where it did; you are debugging FTS5 behavior or retrieval ranking.
Returns per-node diagnostics: BM25 score, reuse count, last-retrieved timestamp, and success count for each node in the result set. Use trace=true for the full 3-stage pipeline breakdown.`,
		Schema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"query":      {"type": "string", "description": "The FTS query string (same contract as mpm_memory query)."},
				"limit":      {"type": "number", "description": "Max results to diagnose (default 10)."},
				"collection": {"type": "string", "description": "Optional collection filter (memories, lessons, decisions, theories, skills)."},
				"scope":      {"type": "string", "enum": ["all", "local", "shared"], "default": "all"},
				"trace":      {"type": "boolean", "default": false, "description": "When true, returns a 3-stage pipeline diagnostic. Cost: one extra FTS5 round-trip per call."}
			},
			"required": ["query"]
		}`),
		Handler: handleMpmRetrievalDiagnose,
	},
	{
		Name: "mpm_context",
		Description: `Agent session state, mode routing, directive management, and the canonical wake-context delivery surface.
action=read_wake_context is the NORMAL continuity entry point at session start AND continuation. The wake payload carries bounded orientation fields (mode, persona, recent topics, recent memories, recent milestones, last handoff, open work, overdue scheduled wakes, active directive headlines with a full-text fetch instruction, per-read failure reports, a bounded <available_skills> catalogue) AND the additive <contextual_focus> field — bounded inherited working awareness from the routing pipeline. The contextual_focus is NOT something agents reproduce; it is delivered automatically as part of read_wake_context. Use projection="compact" for a small id+summary envelope when you only need re-orientation signals; the full WakeContextData is the default and includes contextual_focus. Set params.read_only=true for a non-consuming preview; it returns the exact handoff_id so the caller can validate the wake content and then acknowledge that exact handoff.
Use when: you need to wake up at session start or after a long pause; understand the current agent mode/persona; trigger a mode or persona switch; read active behavioral directives governing the current session; query proactive recall for conversation-relevant memories; record / query / retire global house rules that every agent on the workstation should see; promote a local memory to the shared substrate.
Route is especially useful: give it a user prompt and it returns the best-matching mode(s) and persona with scoring.
action=recent_activity is for explicit factual-history investigation: "what did agents write recently?" / "what changed?" / "what did other agents do?". It returns the chronological semantic activity feed (successful mutating actions across mpm tools, newest-first, bounded by limit). recent_activity is NOT relevance-ranked — it answers "what semantic durable activity happened?" not "what matters now?". Default scope: agent + human + unknown; drill/system/maintenance excluded (use mpm_system query_audit_log for that surface). Filters: framework_name, session_id, actor_kind (agent|human|unknown|all), since (unix seconds), artifact_type (tool name), result_status (success|error|all — defaults to success). Use result_status=error or =all when investigating a failed call: failed invocations are always persisted, but are invisible through this action unless you ask for them. The result envelope includes count, scanned_rows, scan_limit, truncated, and history_exhausted so callers can distinguish a true short history from a scan-budget-truncated result.
action=contextual_candidates, action=contextual_selection, and action=contextual_materialization are DIAGNOSTIC surfaces for inspecting the contextual routing pipeline (discovery → deterministic selection → bounded materialization). They are NOT part of the normal session-start workflow; the integrated result lives in the read_wake_context <contextual_focus> field. Use them when debugging routing decisions, writing tests against the pipeline, or inspecting the policy directly. recent_activity answers "what HAPPENED?"; contextual_candidates answers "what might matter, and why?"; contextual_selection answers "which pointer metadata was chosen, in what order, and with what rationale?"; contextual_materialization answers "what bounded detail envelope would the selected items produce?". The three diagnostic actions are observational — they do not mutate any persistent state and may be called repeatedly with identical inputs for identical outputs. Do not chain the three manually to reconstruct the integrated result; the wake payload already contains it.
Lifecycle asymmetry: promote_to_global is one-way / additive. The local memory row stays; the shared copy is created alongside (per Phase 3 of the shared-epistemology design). There is no demote operation. To "remove" a shared rule, use retire_global_rule — it stamps retired_at and the row is filtered from default queries (recoverable via query with include_retired=true).`,
		Schema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"action": {"type": "string", "enum": ["read_wake_context","read_directives","proactive_recall_hint","query_global_rules","record_global_rule","retire_global_rule","promote_to_global","route","recent_activity","contextual_candidates","contextual_selection","contextual_materialization"]},
				"params": {
					"type": "object",
					"properties": {
						"projection":          {"type": "string", "enum": ["compact"], "description": "Wake-context projection. 'compact' returns a small id+summary envelope and OMITS orientation; other values fall through to the full WakeContextData branch. Other canonical projection values (summary, full) belong to mpm_memory query, not mpm_context."},
						"format":              {"type": "string", "enum": ["system-prompt"], "description": "Wake-context output format. 'system-prompt' returns the prose body the host injects into the model-facing system prompt. Omit for the full WakeContextData JSON."},
						"read_only":           {"type": "boolean", "default": false, "description": "When true, read wake context without consuming the latest unread handoff. With format='system-prompt' the envelope also returns handoff_id for the exact handoff included in the content, so a caller can validate wake content before acknowledging that handoff."},
						"conversation_text":   {"type": "string"},
						"max_hints":          {"type": "number"},
						"min_score":          {"type": "number"},
						"query":              {"type": "string"},
						"limit":             {"type": "number"},
						"fact":              {"type": "string"},
						"confirm":           {"type": "boolean"},
						"tags":              {"type": "string"},
						"weight":            {"type": "number"},
						"provenance":        {"type": "string"},
						"memory_id":         {"type": "string"},
						"rule_id":           {"type": "string"},
						"reason":            {"type": "string"},
						"include_retired":   {"type": "boolean"},
						"prompt":            {"type": "string"},
						"result_status":     {"type": "string", "enum": ["success", "error", "all"], "description": "recent_activity only: which persisted tool outcomes to show. Omit for 'success' — failed invocations are always written to tool_invocations but are invisible unless you ask for them. Use 'error' or 'all' when investigating a failed call. Declared without a JSON Schema 'default' on purpose, matching the sibling action-specific params (projection, format): this params object is shared across all twelve mpm_context actions, and eleven of them ignore result_status entirely, so a schema-level default would advertise a value for a parameter that has no meaning on the other eleven."}
					},
					"additionalProperties": true
				}
			},
			"required": ["action"]
		}`),
		Handler: handleMpmContext,
	},
	{
		Name: "mpm_skills",
		Description: `Reusable procedural knowledge stored as markdown with YAML frontmatter.
Use when: you develop a workflow that works well and want to固化 it as a persistent skill that can be listed, read by name, and reused across sessions without re-inventing the procedure. The save action requires content (the skill markdown body) and name. Skills are versioned and can be shared globally or kept local to this workstation.
Package read surface (read-only): files lists a package's file metadata (paths, hashes, sizes, roles and the per-scanner status); read_file reads ONE file of the package by its PACKAGE-RELATIVE path, optionally bounded with offset/limit/max_bytes/raw; verify re-hashes every stored file and reports the package's integrity under stable check names. The path parameter is a package-relative name, NEVER a filesystem path. Import and export are not on this surface: no agent-facing action accepts a filesystem path and no action can create a package. A package is named by skill_id, or by name AND version — a name alone does not identify one package and is refused.
Lifecycle asymmetry: delete is soft (the row stays with deleted_at stamped; save with force=true resurrects the tombstoned row). This is deliberately different from mpm_memory.shred, which is permanent and irrecoverable.
Lifecycle asymmetry: promote_to_global is one-way / additive. The local row is preserved (Phase 3 of shared-epistemology design); there is no demote operation. To retire a globally-promoted skill, shred the local copy if you want it gone from the workstation, or rely on the shared substrate's own lifecycle.`,
		Schema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"action": {"type": "string", "enum": ["save","read","list","delete","promote_to_global","workshop","files","read_file","verify"]},
				"params": {
					"type": "object",
					"properties": {
						"name":    {"type": "string"},
						"version": {"type": "string"},
						"content": {"type": "string"},
						"author": {"type": "string"},
						"force":  {"type": "boolean"},
						"scope":  {"type": "string", "enum": ["all","local","shared"]},
						"skill_id": {"type": "string"},
						"path":     {"type": "string", "description": "read_file: a PACKAGE-RELATIVE canonical path (for example references/templates.md). It is never a host filesystem path."},
						"offset":   {"type": "number", "description": "read_file: zero-based LINE index to start at."},
						"limit":    {"type": "number", "description": "read_file: maximum number of LINES to return. Zero means no line-count bound."},
						"max_bytes": {"type": "number", "description": "read_file: maximum CONTENT bytes to return. Default 64 KiB; hard cap 1 MiB."},
						"raw":      {"type": "boolean", "description": "read_file: return the exact bytes as base64 instead of a text rendering."},
						"confirm":   {"type": "boolean"},
						"mode":             {"type": "string", "enum": ["form","refine"]},
						"intent":           {"type": "string"},
						"change_type":      {"type": "string", "enum": ["correction","extension","restructuring","purpose_change"]},
						"decision_model":   {"type": "object"},
						"proposal":         {"type": "object"},
						"task_context":     {"type": "string"},
						"workflow_description": {"type": "string"},
						"failure_recovery": {"type": "string"},
						"recent_actions":   {"type": "array", "items": {"type": "string"}},
						"evidence":         {"type": "object"},
						"workshop_key":     {"type": "string"}
					},
					"additionalProperties": true
				}
			},
			"required": ["action"]
		}`),
		Handler: handleMpmSkills,
	},
	{
		Name: "mpm_wakes",
		Description: `Deferred work triggers scheduled for future execution.
Use when: you need to schedule a check-in, reminder, or follow-up task to fire automatically at a specific time without the agent running continuously. Wakes survive agent restarts — the scheduler fires them regardless of what session is active.
Tasks (upsert_task) are recurring cron-style triggers; one-shot wakes (schedule) fire once and are marked fired.
Lifecycle asymmetry: delete_task is permanent removal of the task row. For reversibility / preserving history, prefer upsert_task with status='paused' (the row stays, the scheduler skips it, you can flip back to 'active' later without losing state).
The resolve action is the explicit, audited mechanism for retiring a wake without consuming it through the delivery path (the CheckPendingWakes / list cycle). Idempotent; retires only the agent-owned kinds (notification — explicit or untagged — cascade and cron); a scheduler-owned or unknown kind is refused with status not_a_wake and the wake stays pending for its handler. Required params: wake_id, reason (reconciled|obsolete|superseded|already_satisfied). The reason taxonomy is canonical and bounded — see internal/core/wake_tools.go:isValidWakeResolveReason. Every ownership refusal returns success=false with a status and leaves the row untouched. A row whose metadata is present, non-empty and not a parseable JSON document is refused with status corrupt_metadata: its owner cannot be determined, so the agent may not retire it — reading it as untagged would let the agent retire scheduler-owned work whose handler never ran. Metadata that is absent or empty is not corrupt: it reads as untagged, which is agent-owned.

Wake ownership: a wake kind has exactly one owner. The agent owns notification (explicit or untagged), cascade and cron — the kinds the check surface delivers and retires. Every other kind (snapshot, critic_audit, gc, broadcast, cascade_summary, drill, and any unknown kind) belongs to the scheduler, which runs it through a registered handler. The check action therefore never retires a scheduler-owned wake: kinds=["*"] surfaces every AGENT-OWNED pending wake, and a kinds list naming a scheduler-owned kind surfaces nothing. The list action is a read-only queue inspection and is not narrowed.

Arming authorisation: the schedule action may arm only the kinds the agent owns (notification, cascade, cron, or untagged). A request naming a scheduler-owned kind (drill, broadcast, snapshot, gc, critic_audit, cascade_summary) or an unknown kind is refused and creates no wake row; the error names the kind and the armable set. A metadata.kind that is present but not a string is refused as malformed. Internal producers (the scheduler's ingest handler, the cascade materializer, the reconcile loop, the cron runner) keep their existing capabilities and arm through the DB-layer producer, which is not narrowed.

Cron-wake retention model (the bookkeeping rows emitted by recurring cron tasks):

- Each cron task (e.g. epistemic-compaction on a 1-minute schedule) emits one scheduled_wakes row per minute, tagged kind=cron.
- These rows are intentionally retained for ~1 hour (CronRetentionWindow), then retired by the cron-retention sweep in wake_expiration.go.
- Sweep cadence is ~1 hour; normal cap is 60 rows per sweep; catch-up cap is 180 rows when the eligible backlog >= 240.
- Strict '<' cutoff means a row is only eligible after it is strictly more than 1 hour old.
- After a fresh daemon start, the first actual row retirement normally occurs around T+2h (the runOnce sweep at +0h seeds the cadence, the +1h gate-pass finds 0 eligible due to the strict-'<' cutoff, and the +2h sweep is the first to retire rows). Subsequent sweeps run every hour.
- At steady state, the pending cron-wake pool oscillates between ~0 (just after a sweep) and ~60 (just before the next). ~1 retention-window of recent cron rows is the steady-state contract — NOT a fixed count.
- Diagnose retention health via 'mpm doctor' (which surfaces the cron_retention phase + backlog + sweep timing) or 'mpm status --json'. A nonzero eligible backlog is normal between sweep opportunities; only backlog past an expected sweep opportunity is degraded.
- The retention logic itself is in internal/scheduler/wake_expiration.go (CronRetention* constants and CronRetentionTickHandler).`,
		Schema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"action": {"type": "string", "enum": ["schedule","check","check_pending_event","list","digest","resolve","upsert_task","list_tasks","delete_task"]},
				"params": {
					"type": "object",
					"properties": {
						"reason":         {"type": "string"},
						"target_time":   {"type": "string"},
						"theory_id":     {"type": "string"},
						"metadata":      {"type": "object", "description": "Optional wake metadata. The 'kind' discriminator selects the wake's owner: 'notification' (the default when absent), 'cascade' and 'cron' are agent-owned and may be armed; any other value is scheduler-owned and the schedule action refuses it."},
						"kinds":        {"type": "array", "items": {"type": "string"}},
						"session_id":    {"type": "string"},
						"include_fired":  {"type": "boolean"},
						"overdue_only":   {"type": "boolean"},
						"limit":         {"type": "number"},
						"top_n":         {"type": "number"},
						"id":           {"type": "string"},
						"name":         {"type": "string"},
						"cron_expr":    {"type": "string"},
						"directive_id": {"type": "string"},
						"status":      {"type": "string", "enum": ["active","paused"]},
						"wake_id":      {"type": "string", "description": "resolve action: the wake to retire. id / wakeId also accepted."},
						"resolve_reason":   {"type": "string", "enum": ["reconciled","obsolete","superseded","already_satisfied"], "description": "resolve action: canonical reason taxonomy"},
						"result_reference": {"type": "string", "description": "resolve action: opaque pointer recorded in audit (e.g. theory id that was disproven, new artifact id that superseded the downstream)"}
					},
					"additionalProperties": true
				}
			},
			"required": ["action"]
		}`),
		Handler: handleMpmWakes,
	},

	// ── Handoff primitive (inter-session communication) ──────────────────

	{
		Name: "mpm_handoff",
		Description: `Inter-session communication: write, read, and audit handoff records.
Use when: you are ending a session and need to leave a summary for the next session to pick up. The handoff record is the bridge between two distinct agent shifts — it carries the session summary, not the work itself.
CRITICAL: the write action requires a non-empty summary. Mid-session acknowledgements (ok/thanks/ty/ack) are NOT session-closing events — do not write a handoff in response to a chat ack; only do so at genuine session closure.
Optional commitments and open_questions are persisted and round-tripped: open_questions surface in the next session's wake context. Keep them short — the handoff is a bridge, not a work log (use mpm_work for tasks, mpm_theories for testable questions).`,
		Schema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"action": {"type": "string", "enum": ["write","read","list","shred"]},
				"params": {"type": "object", "description": "Action-specific params envelope. Per-action shape is constrained by the oneOf branches below; the top-level declaration here exists so the schema accurately reflects what handleMpmHandoff reads (via extractParamsOrFail)."}
			},
			"required": ["action"],
			"oneOf": [
				{
					"description": "State-changing: create or update the session-end handoff. Required: params.summary. Optional: params.session_id (session association), params.state, params.commitments, params.open_questions. Compatibility identity keys params.framework_session_id and params.mpm_session_id are accepted and currently ignored (not persisted). Unknown params are ignored, not rejected — the schema documents the contract and is not enforced at runtime. Use only at genuine session closure, not for mid-session acknowledgements.",
					"x-mpm-effect": "state-changing",
					"properties": {
						"action": {"const": "write"},
						"params": {
							"type": "object",
							"description": "Unknown params are ignored (not rejected). Compatibility identity keys framework_session_id and mpm_session_id are accepted and currently ignored.",
							"properties": {
								"summary": {
									"type": "string",
									"minLength": 1,
									"description": "Required, non-empty. What completed in this session and what the next session needs to know."
								},
								"session_id": {
									"type": "string",
									"description": "Optional session association. Omit for a new handoff with a fresh MPM-allocated session identity; reusing a non-empty session_id updates that session's handoff in place and preserves its id."
								},
								"state": {
									"type": "string",
									"enum": ["clean", "crashed", "interrupted", "force_end"],
									"default": "clean",
									"description": "Optional ended-state classification. Allowed values: clean, crashed, interrupted, force_end. Defaults to clean."
								},
								"commitments": {
									"type": "array",
									"items": {"type": "string"},
									"description": "Optional array of strings. Concrete next actions or ongoing obligations for the next session. Persisted and round-tripped."
								},
								"open_questions": {
									"type": "array",
									"items": {"type": "string"},
									"description": "Optional array of strings. Unresolved questions or blockers. Persisted and surfaced in the next session's wake context."
								},
								"framework_session_id": {
									"type": "string",
									"description": "Accepted compatibility identity key (host-owned) for forward compatibility; currently read and ignored by the write path and not persisted on the handoff row. Use session_id for the persisted session association."
								},
								"mpm_session_id": {
									"type": "string",
									"description": "Accepted compatibility identity key (MPM-owned) for forward compatibility; currently read and ignored by the write path — the handoff always receives the workspace's MPM-allocated session identity."
								}
							},
							"required": ["summary"],
							"additionalProperties": true
						}
					},
					"required": ["params"],
					"examples": [
						{"action": "write", "params": {"summary": "Completed parser fix; tests pass; PR ready for review.", "session_id": "sess-alpha-001", "state": "clean", "commitments": ["Address review comments"], "open_questions": ["Should the parser cache errors?"]}}
					]
				},
				{
					"description": "Read-only by default: return one handoff by params.handoff_id, or the latest handoff, or the latest unread handoff when params.unread=true. Set params.mark_read=true to mark the returned handoff read (state-changing). Does not consume wake state by default.",
					"x-mpm-effect": "read-only by default; state-changing with mark_read=true",
					"properties": {
						"action": {"const": "read"},
						"params": {
							"type": "object",
							"properties": {
								"handoff_id": {"type": "string", "description": "Read this specific handoff. Omit to read the latest handoff (or the latest unread when unread=true)."},
								"id":         {"type": "string", "description": "Alias for handoff_id."},
								"unread":     {"type": "boolean", "description": "Only consider unread handoffs. Default false (latest regardless of read state)."},
								"mark_read":  {"type": "boolean", "description": "Mark the returned handoff read after returning. Default false."}
							},
							"additionalProperties": true
						}
					},
					"examples": [
						{"action": "read", "params": {"handoff_id": "handoff-id"}}
					]
				},
				{
					"description": "Read-only: list recent handoffs newest first. Optional params.limit: omitted defaults to 10; values 1-500 are honored as given; values <=0 or >500 fall back to 50. Optional params.unread (default false).",
					"x-mpm-effect": "read-only",
					"properties": {
						"action": {"const": "list"},
						"params": {
							"type": "object",
							"properties": {
								"unread":     {"type": "boolean", "description": "Only list unread handoffs. Default false."},
								"limit":      {"type": "number", "default": 10, "description": "Maximum handoffs to return. Omitted defaults to 10; values 1-500 are honored; values <=0 or >500 fall back to 50 (the substrate fallback)."}
							},
							"additionalProperties": true
						}
					},
					"examples": [
						{"action": "list", "params": {"limit": 10, "unread": false}}
					]
				},
				{
					"description": "State-changing: permanently delete one handoff by params.handoff_id (aliases params.id, or params.session_id for the session's handoff). Idempotent on an unknown id; cannot be undone.",
					"x-mpm-effect": "state-changing",
					"properties": {
						"action": {"const": "shred"},
						"params": {
							"type": "object",
							"properties": {
								"handoff_id": {"type": "string", "description": "The id of the handoff to delete permanently."},
								"id":         {"type": "string", "description": "Alias for handoff_id."},
								"session_id": {"type": "string", "description": "Alias for handoff_id: resolve the handoff by session id when no id is supplied."}
							},
							"anyOf": [
								{"required": ["handoff_id"]},
								{"required": ["id"]},
								{"required": ["session_id"]}
							],
							"additionalProperties": true
						}
					},
					"required": ["params"],
					"examples": [
						{"action": "shred", "params": {"handoff_id": "handoff-id"}}
					]
				}
			]
		}`),
		Handler: handleMpmHandoff,
	},

	// ── Scratchpad primitive (intra-session volatile memory) ─────────────

	{
		Name: "mpm_scratchpad",
		Description: `Intra-session volatile working memory for thoughts, partial conclusions, and working context that may not survive to the next session.
Use when: you are mid-thought on something complex and need to externalize your working state so you can recover if the session crashes; you want to capture a partial result that is not yet ready to be a proper memory; you need to preserve a chain of reasoning that spans multiple turns.
Promote to memory when the thought is complete and worth preserving. Discard when the thread is abandoned. Scratchpads are not cross-session — they are for within-session resilience only.`,
		Schema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"action": {"type": "string", "enum": ["flush","read","discard","promote"]},
				"params": {"type": "object", "description": "Action-specific params envelope. Per-action shape is constrained by the oneOf branches below; session_id is optional when the canonical MPM session is already resolved in context."}
			},
			"required": ["action"],
			"oneOf": [
				{
					"description": "State-changing: overwrite the scratchpad for a session. Required: params.thesis. Optional: params.session_id, params.supporting.",
					"x-mpm-effect": "state-changing",
					"properties": {
						"action": {"const": "flush"},
						"params": {
							"type": "object",
							"properties": {
								"session_id": {"type": "string"},
								"thesis":     {"type": "string"},
								"supporting": {"type": "string"}
							},
							"required": ["thesis"],
							"additionalProperties": true
						}
					},
					"required": ["params"]
				},
				{
					"description": "Read-only: read the scratchpad for a session. Optional: params.session_id.",
					"x-mpm-effect": "read-only",
					"properties": {
						"action": {"const": "read"},
						"params": {
							"type": "object",
							"properties": {"session_id": {"type": "string"}},
							"additionalProperties": true
						}
					},
					"required": ["params"]
				},
				{
					"description": "State-changing: delete the scratchpad for a session. Optional: params.session_id.",
					"x-mpm-effect": "state-changing",
					"properties": {
						"action": {"const": "discard"},
						"params": {
							"type": "object",
							"properties": {"session_id": {"type": "string"}},
							"additionalProperties": true
						}
					},
					"required": ["params"]
				},
				{
					"description": "State-changing: promote the scratchpad to a memory, then delete it. Optional: params.session_id.",
					"x-mpm-effect": "state-changing",
					"properties": {
						"action": {"const": "promote"},
						"params": {
							"type": "object",
							"properties": {"session_id": {"type": "string"}},
							"additionalProperties": true
						}
					},
					"required": ["params"]
				}
			]
		}`),
		Handler: handleMpmScratchpad,
	},

	// ── System & maintenance ─────────────────────────────────────────────

	{
		Name: "mpm_system",
		Description: `Maintenance, diagnostics, and housekeeping for the MPM substrate.
Use when: you need to run a lifecycle decay sweep (gc_run); compact raw memories into lessons (compact); check SQLite integrity (health_check); audit the anomaly ledger (query_audit_log); inspect bounded redacted diagnostic logs (logs); manage or dismiss audit clusters; list active audit clusters (list_clusters); surface critic-emitted findings (critic_findings).
This tool is for system health — not for daily agent work. Prefer specific tools for regular operations.

Per-action semantics:

- gc_run: Lifecycle decay sweep. Optional params: dry_run (default true), aggressive, max_age_hours (default 24). gc_run is NOT for epistemic compaction — it decays stale/expired artifacts by age. Use "compact" instead when epistemic_pressure.exceeded is true.

- compact: Drain eligible raw memories into LESSON PROPOSALS in sequential batches of at most 50 (the LLM context safeguard); each batch is independently synthesized, validated, and committed. TRUST: the drain records its synthesis as a PENDING lesson proposal (lesson_proposals), NOT as a trusted lesson — the raw memories it reads are agent-writable, so the derivation is the agent's and an operator must review it. The operator promotes it with 'mpm lesson promote <id>'; until then it is invisible to every trusted read path (search, lists, wake context). lessons_created is therefore always 0; read proposals_created and proposal_ids instead. force=false (default) RELIEVES pressure — the drain stops as soon as raw_count <= threshold and may leave eligible raw memories remaining. force=true DRAINS everything — the threshold gate is bypassed and the drain continues until the substrate is empty or the per-invocation cap is hit. force does NOT widen the 50-item per-batch limit. A refused batch is NOT an error: the model declining to synthesise a lesson is a considered judgement, so the rows are annotated and held back (deferred) instead of being offered again on the next drain. Optional params: force (default false), max_batches (default 8, hard cap 8, silently clamped) — a budget of SEMANTIC STAGES, not batches: a successful batch costs 1 stage, a refused batch costs 3 (the attempt plus up to two split children). Result envelope: success (false ONLY on mid-drain failure), batches_processed, raw_processed, lessons_created (always 0 — see TRUST above), proposals_created, raw_remaining, semantic_stages_spent, rows_deferred, raw_deferred, actionable_pending, deferral_batch_ids, proposal_ids, stop_reason ("no_work" | "completed" | "threshold_reached" | "max_batches_reached" | "failure"), skipped_reason (set on no_work / threshold_reached / synthesis_refused), and failed_batch + failure_reason on "failure". Inspect actionable_pending (not raw_remaining) to know whether work is still OFFERABLE: raw_remaining includes rows the model has declined, which no amount of re-invoking this tool will clear. Requeueing those is an operator-only CLI action and is deliberately not exposed here.

- logs: Read-only unified diagnostic log query over fixed MPM sources (audit, watchdog, invocations, activation, gateway, coordination; local-only mirror/update metadata and fixed journal tails only through the local mpm logs CLI). Filters: source, severity (minimum), since/until (epoch seconds or RFC3339), session exact, limit (1..100, default 25), cursor. Results are newest-first with per-source ok/empty/unavailable/denied statuses and an opaque keyset cursor; free text is redacted and bounded, and stack traces, previews, command text, message bodies, transcripts and arbitrary paths are never returned. In gateway scope the fixed project/agent and gateway/activation session privacy apply.

- compaction_wake_status: Fixed-Omega read-only inventory for the remote gateway's compaction wake path (issue #347). Requires project_id and agent_id naming the fixed institutional project cpj-f2fe1ca0fc4475d6 and Omega identity omega; overrides are refused. Non-mutating: returns the canonical epistemic pressure gauge plus a bounded newest-first list of recent cron:epistemic-compaction wakes with full ids, age/staleness and any durable disposition summary. Does not fold, acknowledge, retire or compact.

- compaction_wake_dispose: Fixed-Omega durable, replay-safe disposition of ONE exact cron:epistemic-compaction wake (wk-<32 hex>). Requires project_id, agent_id (fixed), wake_id; optional max_batches (1..8, default 5) is the existing semantic-stage budget. force is structurally fixed false and cannot be supplied. A wake older than 24 hours is stale: it is retired with reason obsolete and NEVER compacted. A timely wake runs one bounded CompactEpistemologyDrain(force=false) — synthesis remains PENDING lesson proposals, stop_reason and remaining backlog are reported truthfully in drain. The durable outcome (completed | stopped | failed | stale_retired | in_progress) is recorded in the wake metadata; repeating the same wake_id returns the recorded receipt (duplicate:true) and never drains twice. An interrupted in_progress claim is reported as blocked rather than retried.`,
		Schema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"action": {"type": "string", "enum": ["gc_run","compact","health_check","migrate","query_audit_log","logs","list_clusters","snooze_cluster","unsnooze_cluster","resolve_cluster","annotate_cluster","critic_findings","event_ingest","event_counters","compaction_wake_status","compaction_wake_dispose"]},
				"params": {"type": "object", "description": "Action-specific params envelope. Per-action shape is constrained by the oneOf branches below; the top-level declaration here exists so the schema accurately reflects what handleMpmSystem reads (via extractParamsOrFail)."}
			},
			"required": ["action"],
			"oneOf": [
				{
					"properties": {
						"action": {"const": "gc_run"},
						"params": {
							"type": "object",
							"properties": {
								"dry_run":           {"type": "boolean", "default": true,  "description": "Lifecycle decay sweep. Optional. Default true (safe default — no destructive work)."},
								"aggressive":        {"type": "boolean", "default": false, "description": "Enable aggressive pruning beyond the safe default. Optional."},
								"max_age_hours":     {"type": "number",  "default": 24,    "description": "Max age (hours) for stale artifacts. Default 24."},
								"stale_theory_days": {"type": "number",  "default": 30,    "description": "Age threshold (days) past which theories are flagged stale. Default 30; values <0 are clamped to 0."}
							},
							"additionalProperties": false
						}
					},
					"required": ["params"]
				},
				{
					"properties": {
						"action": {"const": "compact"},
						"params": {
							"type": "object",
							"properties": {
								"force":       {"type": "boolean", "default": false, "description": "Bypass the pressure threshold gate so the drain processes every eligible row regardless of raw_count vs threshold. force does NOT widen the 50-item per-batch limit."},
								"max_batches": {"type": "number",  "default": 8,     "description": "Per-invocation safety budget, counted in SEMANTIC STAGES rather than batches: a successful batch costs 1, a refused batch costs 3 (the attempt plus up to two split children). Default 8, hard cap 8, silently clamped. Read semantic_stages_spent on the result to see what the budget actually bought."}
							},
							"additionalProperties": false
						}
					},
					"required": ["params"]
				},
				{
					"properties": {
						"action": {"const": "health_check"},
						"params": {"type": "object", "properties": {}, "additionalProperties": false}
					},
					"required": ["params"]
				},
				{
					"properties": {
						"action": {"const": "migrate"},
						"params": {
							"type": "object",
							"properties": {
								"confirm":      {"type": "boolean", "description": "Required explicit acknowledgement that this bulk database write is intentional. Must be the boolean literal true. Migration is not a read operation; it stages rows in raw_memories, promotes them to memories, or rejects a staged batch via UPDATE. The handler refuses any other value (omitted, false, null, string \"true\", numeric 1) so an agent cannot autonomously trigger persistent state changes."},
								"from_path":    {"type": "string",  "description": "Path to a markdown or json file to stage. Required unless commit_batch or undo_batch is supplied."},
								"format":       {"type": "string",  "description": "File format. 'auto' (default) infers from extension; 'markdown' or 'json' explicit."},
								"label":        {"type": "string",  "description": "Short batch label used in the generated batch_id."},
								"dry_run":      {"type": "boolean", "description": "Do not commit or undo; only stage and report stats."},
								"commit":       {"type": "boolean", "description": "After staging, promote the batch to memories."},
								"commit_batch": {"type": "string",  "description": "Promote a previously-staged batch by id. Mutually exclusive with from_path / undo_batch."},
								"undo_batch":   {"type": "string",  "description": "Tombstone a previously-staged batch by id. Mutually exclusive with from_path / commit_batch."}
							},
							"required": ["confirm"],
							"additionalProperties": false
						}
					},
					"required": ["params"]
				},
				{
					"properties": {
						"action": {"const": "query_audit_log"},
						"params": {
							"type": "object",
							"properties": {
								"level":         {"type": "string",  "description": "Audit level filter. Lowercase canonical values: debug/info/warn/error. Other values return 0 hits."},
								"component":     {"type": "string",  "description": "Filter by audit component name."},
								"artifact_id":   {"type": "string",  "description": "Filter by artifact id (memory/decision/theory/lesson/work)."},
								"days":          {"type": "number",  "default": 7, "description": "Lookback window in days. Ignored when 'since' is supplied. Default 7."},
								"since":         {"type": "number",  "description": "Absolute epoch-seconds cutoff. Wins over 'days' when both are present. Future values clamp to 1 day."},
								"limit":         {"type": "number",  "default": 20, "description": "Max rows to return. Default 20."},
								"include_stack": {"type": "boolean", "default": false, "description": "Include the audit stack trace when available. Default false."}
							},
							"additionalProperties": false
						}
					},
					"required": ["params"]
				},
				{
					"properties": {
						"action": {"const": "logs"},
						"params": {
							"type": "object",
							"properties": {
								"source": {"oneOf": [{"type": "string"}, {"type": "array", "items": {"type": "string"}}], "description": "Fixed source name, 'all', or array of names. Unknown names refused; local-only/denied names return truthful per-source status."},
								"sources": {"type": "array", "items": {"type": "string"}, "description": "Alias for multiple fixed source names."},
								"severity": {"type": "string", "enum": ["debug","info","warn","error","critical"], "description": "Minimum normalized severity threshold."},
								"since": {"oneOf": [{"type": "number"}, {"type": "string"}], "description": "Window start: epoch seconds or RFC3339. Default 24h before until/now."},
								"until": {"oneOf": [{"type": "number"}, {"type": "string"}], "description": "Window end: epoch seconds or RFC3339. Default now."},
								"session": {"type": "string", "description": "Exact session identifier filter (no fuzzy matching)."},
								"limit": {"type": "integer", "minimum": 1, "maximum": 100, "default": 25, "description": "Maximum entries per page."},
								"cursor": {"type": "string", "description": "Opaque keyset cursor from next_cursor."},
								"project_id": {"type": "string", "description": "Optional project scope filter; gateway scope fixes this to cpj-f2fe1ca0fc4475d6."},
								"agent_id": {"type": "string", "description": "Optional agent scope filter; gateway scope fixes this to omega."}
							},
							"additionalProperties": false
						}
					},
					"required": ["params"]
				},
				{
					"properties": {
						"action": {"const": "list_clusters"},
						"params": {"type": "object", "properties": {}, "additionalProperties": false}
					},
					"required": ["params"]
				},
				{
					"properties": {
						"action": {"const": "snooze_cluster"},
						"params": {
							"type": "object",
							"properties": {
								"cluster_key":  {"type": "string", "description": "Primary key from list_clusters. Required."},
								"snooze_until": {"type": "string", "description": "Reactivation cutoff. ISO 8601 absolute ('2026-07-12T12:00:00Z') OR Go duration ('24h', '7d', '1h30m'). Required."},
								"reason":       {"type": "string", "description": "Audit-friendly note. Optional."}
							},
							"required": ["cluster_key", "snooze_until"],
							"additionalProperties": false
						}
					},
					"required": ["params"]
				},
				{
					"properties": {
						"action": {"const": "unsnooze_cluster"},
						"params": {
							"type": "object",
							"properties": {
								"cluster_key": {"type": "string", "description": "Primary key from list_clusters. Required."},
								"reason":      {"type": "string", "description": "Audit-friendly note explaining why the cluster is being reactivated. Optional."}
							},
							"required": ["cluster_key"],
							"additionalProperties": false
						}
					},
					"required": ["params"]
				},
				{
					"properties": {
						"action": {"const": "resolve_cluster"},
						"params": {
							"type": "object",
							"properties": {
								"cluster_key": {"type": "string", "description": "Primary key from list_clusters. Required."},
								"reason":      {"type": "string", "description": "Audit-friendly note explaining root cause. Optional."}
							},
							"required": ["cluster_key"],
							"additionalProperties": false
						}
					},
					"required": ["params"]
				},
				{
					"properties": {
						"action": {"const": "annotate_cluster"},
						"params": {
							"type": "object",
							"properties": {
								"cluster_key": {"type": "string", "description": "Primary key (from list_clusters or remembered historical key for resolved clusters). Required."},
								"annotation":  {"type": "string", "description": "Substantive insight text appended to the audit trail verbatim. Required."},
								"reason":      {"type": "string", "description": "Short label (e.g. 'post-mortem', 'week-later-refinement'). Optional."}
							},
							"required": ["cluster_key", "annotation"],
							"additionalProperties": false
						}
					},
					"required": ["params"]
				},
				{
					"properties": {
						"action": {"const": "critic_findings"},
						"params": {
							"type": "object",
							"properties": {
								"limit": {"type": "number", "default": 50, "description": "Max rows to return. Default 50."}
							},
							"additionalProperties": false
						}
					},
					"required": ["params"]
				},
				{
					"properties": {
						"action": {"const": "event_ingest"},
						"params": {
							"type": "object",
							"properties": {
								"schema_version": {"type": "string", "description": "The event schema version. Must be \"mpm-event/0.1\" and must equal the envelope's own schema_version. The ingest endpoint is the version authority: an unrecognised version is REJECTED and counted, never silently ignored."},
								"event": {"type": "object", "description": "One mpm-event/0.1 envelope, verbatim. It is validated against the contract's frozen field set, the closed event-type vocabulary, the structural meta allowlist and the hard limits. Capturing an observation creates NO memory, lesson, decision or theory."}
							},
							"required": ["schema_version", "event"],
							"additionalProperties": false
						}
					},
					"required": ["params"]
				},
				{
					"properties": {
						"action": {"const": "event_counters"},
						"params": {
							"type": "object",
							"properties": {},
							"additionalProperties": false
						}
					},
					"required": ["params"]
				},
				{
					"properties": {
						"action": {"const": "compaction_wake_status"},
						"params": {
							"type": "object",
							"properties": {
								"project_id": {"type": "string", "description": "Fixed institutional project id cpj-f2fe1ca0fc4475d6; overrides are refused."},
								"agent_id":   {"type": "string", "description": "Fixed Omega identity omega; overrides are refused."}
							},
							"required": ["project_id", "agent_id"],
							"additionalProperties": false
						}
					},
					"required": ["params"]
				},
				{
					"properties": {
						"action": {"const": "compaction_wake_dispose"},
						"params": {
							"type": "object",
							"properties": {
								"project_id": {"type": "string", "description": "Fixed institutional project id cpj-f2fe1ca0fc4475d6; overrides are refused."},
								"agent_id":   {"type": "string", "description": "Fixed Omega identity omega; overrides are refused."},
								"wake_id":    {"type": "string", "description": "Exact cron:epistemic-compaction wake id (wk-<32 hex>)."},
								"max_batches": {"type": "integer", "minimum": 1, "maximum": 8, "default": 5, "description": "Semantic-stage budget for the bounded force=false drain (1..8, default 5). force is structurally fixed false."}
							},
							"required": ["project_id", "agent_id", "wake_id"],
							"additionalProperties": false
						}
					},
					"required": ["params"]
				}
			]
		}`),
		Handler: handleMpmSystem,
	},
	{
		Name: "mpm_log_to_changelog",
		Description: `Self-report agent work as a structured changelog entry tied to a git commit SHA.
Use when: you have completed a meaningful unit of work (a fix, a feature, a refactor) and want to record it in the project changelog with a reference to the commit that shipped it. The changelog entry is permanent and queryable.

Optional assertion params (epistemic confirmation / contradiction, see docs/library/epistemic-confirmation.md):
  - confirms_lesson_id / confirms_decision_id / confirms_theory_id (string or array of strings): the named artifacts this commit explicitly validates; each produces an evidence row of type 'reproduction' (+0.85) and a confidence recompute against the asserted artifact.
  - contradicts_lesson_id / contradicts_decision_id / contradicts_theory_id (string or array of strings): the named artifacts this commit explicitly shows to be wrong; each produces an evidence row of type 'challenge' (-0.6) and a confidence recompute. A contradiction strong enough to cross confidence below 0.3 triggers the existing cascade invalidation machinery.

Every assertion is explicit-only — no keyword matching, no semantic inference. An empty or absent param is a no-op; both directions can coexist in one call; all assertions and the changelog memory write share a single transaction (all-or-nothing atomicity).`,
		Schema:  json.RawMessage(`{"type":"object","properties":{"fact":{"type":"string","description":"Changelog prose for this commit."},"commit_hash":{"type":"string","description":"Full 40-character SHA-1 of the commit being recorded (strict retrospective contract)."},"tags":{"oneOf":[{"type":"string"},{"type":"array","items":{"type":"string"}}],"description":"Tags as a comma-separated string OR a JSON array of strings."},"confirms_lesson_id":{"oneOf":[{"type":"string"},{"type":"array","items":{"type":"string"}}],"description":"Lesson id(s) this commit validates. Each produces one evidence row of type reproduction (+0.85) and a confidence recompute."},"confirms_decision_id":{"oneOf":[{"type":"string"},{"type":"array","items":{"type":"string"}}],"description":"Decision id(s) this commit validates. Each produces one evidence row of type reproduction (+0.85) and a confidence recompute."},"confirms_theory_id":{"oneOf":[{"type":"string"},{"type":"array","items":{"type":"string"}}],"description":"Theory id(s) this commit validates. Each produces one evidence row of type reproduction (+0.85) and a confidence recompute."},"contradicts_lesson_id":{"oneOf":[{"type":"string"},{"type":"array","items":{"type":"string"}}],"description":"Lesson id(s) this commit shows to be wrong. Each produces one evidence row of type challenge (-0.6) and a confidence recompute; crossing confidence below 0.3 triggers the existing cascade invalidation hook."},"contradicts_decision_id":{"oneOf":[{"type":"string"},{"type":"array","items":{"type":"string"}}],"description":"Decision id(s) this commit shows to be wrong. Same semantics as contradicts_lesson_id."},"contradicts_theory_id":{"oneOf":[{"type":"string"},{"type":"array","items":{"type":"string"}}],"description":"Theory id(s) this commit shows to be wrong. Same semantics as contradicts_lesson_id."}},"required":["fact","commit_hash"]}`),
		Handler: handleMpmLogToChangelog,
	},
	{
		Name: "mpm_request_review",
		Description: `Concurrent multi-component review: ask multiple independent perspectives to evaluate the same artifact simultaneously.
Use when: you want cross-validation before committing a significant decision; you need a second opinion on a memory, theory, or architecture choice; you want to stress-test a plan against different agent personas (memory, critic, scheduler) at the same time.
Each component responds independently and in parallel. One component's failure does not block the others. No consensus synthesis — you read all responses and decide.`,
		Schema:  json.RawMessage(`{"type":"object","properties":{"components":{"type":"array","items":{"type":"string"},"description":"Substrate component names to review (e.g. ['memory','critic']). Required, at least one."},"prompt":{"type":"string","description":"The instruction sent to every component. Required."},"artifacts":{"type":"array","items":{"type":"string"},"description":"Optional memory ids. Bodies are fetched from the database and passed to every component as pre-resolved text."},"strategy":{"type":"string","enum":["parallel"],"default":"parallel"},"timeout_secs":{"type":"number"}},"required":["components","prompt"]}`),
		Handler: handleMpmRequestReview,
	},

	// ── Phase 1: Pointer / Blob tools ──────────────────────────────────────

	{
		Name: "mpm_resolve",
		Description: `Resolve a mpm:// URI to its content. Phase 2 supports mpm://blob/<id>, mpm://work/<id>, mpm://memory/<id>, mpm://lesson/<id>, and mpm://theory/<id>.
Use when: you have a pointer from a previous result and need to dereference it to get the actual content. Responses are always bounded below the MCP inline spill threshold and are never recursively spilled.
By default you get a bounded projection; max_bytes is the per-request content byte ceiling (default 512 for non-blob artifacts; blobs use the inline budget). full=true requests the complete unabridged payload and ignores max_bytes.
Both modes recover oversized content in bounded pages: follow next_offset with offset=next_offset (keeping the same full/max_bytes settings) while has_more is true. Every page while has_more is true advances by at least one whole UTF-8 rune (max_bytes is a soft ceiling below one rune). Metadata that cannot fit within the bound is omitted and flagged with metadata_truncated=true and metadata_bytes.`,
		Schema:  json.RawMessage(`{"type":"object","properties":{"uri":{"type":"string","description":"mpm://blob/|work/|memory/|lesson/|theory/<id>"},"offset":{"type":"integer","minimum":0,"description":"Byte offset into the resolved content; use next_offset from a previous bounded response to continue."},"max_bytes":{"type":"integer","description":"Per-response content ceiling in bytes when full=false (default 512 for non-blob artifacts). Ignored when full=true; responses remain bounded and paged."},"full":{"type":"boolean","description":"Request the complete unabridged payload across bounded pages (ignores max_bytes). Default false (bounded projection); follow next_offset while has_more."}},"required":["uri"]}`),
		Handler: handleMpmResolve,
	},
	// ── Memory primitives ──
	// (challenge / restore_challenge live as actions under mpm_memory —
	//  the standalone mpm_challenge tool was retired on 2026-09-05
	//  because it duplicated mpm_memory.challenge with the same wire
	//  contract; see docs/library/onboarding-mcp-native-audit-2026-09-05.md
	//  Part C / follow-up commit log.)

	{
		Name: "mpm_blob_read",
		Description: `Read a raw blob by ID with optional byte offset and server-side size cap.
Use when: you need the raw bytes of a blob (a spilled tool result, a large document, binary data) and want server-side pagination rather than fetching the entire thing.
For pointer dereferencing with content type awareness, prefer mpm_resolve.`,
		Schema:  json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"},"offset":{"type":"integer","default":0},"max_bytes":{"type":"integer","default":51200}},"required":["id"]}`),
		Handler: handleMpmBlobRead,
	},
	{
		Name: "mpm_blob_search",
		Description: `Server-side regex search within a blob's content.
Use when: you have a blob ID and need to find a specific pattern inside it without downloading and scanning the entire thing. The search runs server-side and returns matching snippets with byte offsets.
For indexed search across all memories, use mpm_memory query.`,
		Schema:  json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"},"query":{"type":"string","maxLength":256},"regex":{"type":"boolean","default":false},"case_insensitive":{"type":"boolean","default":false},"max_matches":{"type":"integer","default":20},"max_bytes":{"type":"integer","default":51200}},"required":["id","query"]}`),
		Handler: handleMpmBlobSearch,
	},

	// ── Work primitive ────────────────────────────────────────────────

	{
		Name: "mpm_work",
		Description: `Named work items with an immutable event ledger: create, complete, cancel, or track history.
Use when: you have made a commitment to do something that will span multiple sessions; you need to track a task's progress over time; you want to record a note or completion evidence against a specific piece of work.
The event ledger (history) provides full provenance: who created it, when it was completed, what evidence was attached.
CRITICAL: the complete action requires work_id. Host session termination does NOT auto-complete a work item — the agent decides when work is done and calls action=complete explicitly.
ARCHIVE: action=archive removes a FINISHED (done or cancelled) item from wake context and every default listing, without deleting anything; action=unarchive puts it back. Archiving never reopens work. Listing accepts an independent visibility filter: active (default) | archived | all.
Do not use when: you just want to store a fact or insight (mpm_memory save).`,
		Schema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"action": {"type": "string", "enum": ["create","list","show","update","complete","cancel","history","note","reopen","archive","unarchive","resolve_contradiction"]}
			},
			"required": ["action"],
			"oneOf": [
				{
					"properties": {
						"action": {"const": "create"},
						"params": {
							"type": "object",
							"properties": {
								"title":      {"type": "string"},
								"content":    {"type": "string"},
								"session_id": {"type": "string"}
							},
							"required": ["title"],
							"additionalProperties": true
						}
					},
					"required": ["params"]
				},
				{
					"properties": {
						"action": {"const": "list"},
						"params": {
							"type": "object",
							"properties": {
								"status":     {"type": "string", "enum": ["open","done","cancelled","all"], "default": "open", "description": "Lifecycle axis. Independent of visibility."},
								"visibility": {"type": "string", "enum": ["active","archived","all"], "default": "active", "description": "Operational-view axis. active excludes archived work; archived returns only archived work; all is the active+archived union. Independent of status."},
								"limit":      {"type": "integer"}
							},
							"additionalProperties": true
						}
					}
				},
				{
					"properties": {
						"action": {"const": "show"},
						"params": {
							"type": "object",
							"properties": {"work_id": {"type": "string"}},
							"required": ["work_id"],
							"additionalProperties": true
						}
					},
					"required": ["params"]
				},
				{
					"properties": {
						"action": {"const": "update"},
						"params": {
							"type": "object",
							"properties": {
								"work_id":    {"type": "string"},
								"title":       {"type": "string"},
								"content":     {"type": "string"},
								"status":      {"type": "string", "enum": ["open","done","cancelled"]}
							},
							"required": ["work_id"],
							"additionalProperties": true
						}
					},
					"required": ["params"]
				},
				{
					"properties": {
						"action": {"const": "complete"},
						"params": {
							"type": "object",
							"properties": {
								"work_id": {"type": "string", "description": "Canonical id."},
								"id":      {"type": "string", "description": "Alias for work_id."},
								"note":    {"type": "string"}
							},
							"anyOf": [
								{"required": ["work_id"]},
								{"required": ["id"]}
							],
							"additionalProperties": true
						}
					},
					"required": ["params"]
				},
				{
					"properties": {
						"action": {"const": "cancel"},
						"params": {
							"type": "object",
							"properties": {"work_id": {"type": "string"}, "note": {"type": "string"}},
							"required": ["work_id"],
							"additionalProperties": true
						}
					},
					"required": ["params"]
				},
				{
					"properties": {
						"action": {"const": "history"},
						"params": {
							"type": "object",
							"properties": {"work_id": {"type": "string"}},
							"required": ["work_id"],
							"additionalProperties": true
						}
					},
					"required": ["params"]
				},
				{
					"properties": {
						"action": {"const": "note"},
						"params": {
							"type": "object",
							"properties": {"work_id": {"type": "string"}, "note": {"type": "string"}},
							"required": ["work_id"],
							"additionalProperties": true
						}
					},
					"required": ["params"]
				},
				{
					"properties": {
						"action": {"const": "reopen"},
						"params": {
							"type": "object",
							"properties": {"work_id": {"type": "string"}},
							"required": ["work_id"],
							"additionalProperties": true
						}
					},
					"required": ["params"]
				},
				{
					"properties": {
						"action": {"const": "archive"},
						"params": {
							"type": "object",
							"properties": {
								"work_id": {"type": "string", "description": "Canonical id. The 'id' key is accepted as an alias."},
								"id":      {"type": "string", "description": "Alias for work_id."},
								"note":    {"type": "string"}
							},
							"anyOf": [
								{"required": ["work_id"]},
								{"required": ["id"]}
							],
							"additionalProperties": true
						}
					},
					"required": ["params"]
				},
				{
					"properties": {
						"action": {"const": "unarchive"},
						"params": {
							"type": "object",
							"properties": {
								"work_id": {"type": "string", "description": "Canonical id. The 'id' key is accepted as an alias."},
								"id":      {"type": "string", "description": "Alias for work_id."},
								"note":    {"type": "string"}
							},
							"anyOf": [
								{"required": ["work_id"]},
								{"required": ["id"]}
							],
							"additionalProperties": true
						}
					},
					"required": ["params"]
				},
				{
					"properties": {
						"action": {"const": "resolve_contradiction"},
						"params": {
							"type": "object",
							"properties": {
								"work_id": {"type": "string"},
								"reason":  {"type": "string", "minLength": 1, "description": "Required audit-trail explanation for resolving the contradiction. Enforced by handleResolveContradictionWork."}
							},
							"required": ["work_id", "reason"],
							"additionalProperties": true
						}
					},
					"required": ["params"]
				}
			]
		}`),
		Handler: handleMpmWork,
	},
	{
		Name: "mpm_assignment",
		Description: `Durable multi-agent assignment coordination: work addressed to an agent, with leases, a ledger and an operator gate.
Use when: you have been handed work (action=inbox to list what is addressed to you); you are taking work (action=acknowledge, then action=accept to commit to it); you are holding work (action=claim takes a fenced lease, action=renew extends it, action=start, action=complete); you are splitting work (action=delegate creates a bounded child inside the root's budgets); you are reviewing someone else's work (action=record-review); or you are withdrawing (action=cancel, action=refuse).
Do not use when: you want to create a project or the top-level work order (an operator creates both — no agent action can); you want to approve something (the operator's gate is reached by action=handoff and only the operator can approve it); you want general notes (use mpm_memory).
Delivery is at-least-once, never exactly-once: re-read your inbox, and every action is idempotent in effect because the state machine refuses a transition that is not legal from the current state.
Authority boundary: creating a project, creating a root and recording an operator approval are ABSENT from this tool — not refused by a flag, not present at all. A confirmation field is not a credential.`,
		Schema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"action": {"type": "string", "enum": ["inbox","show","history","tree","deliver","acknowledge","accept","refuse","claim","renew","start","complete","delegate","cancel","note","record-review","handoff"]},
				"params": {
					"type": "object",
					"properties": {
						"id":               {"type": "string", "description": "The assignment id. Required by every action except inbox and tree."},
						"root_id":          {"type": "string", "description": "The root of the delegation tree. Required by action=tree."},
						"recipient":        {"type": "string", "description": "The address the work is addressed to. Required by action=inbox."},
						"project_id":       {"type": "string"},
						"states":           {"type": "array", "items": {"type": "string"}, "description": "Optional state filter for action=inbox."},
						"limit":            {"type": "number", "description": "Optional row limit for action=inbox."},
						"epoch":            {"type": "number", "description": "The claim epoch the caller holds. Every write is fenced by it: a stale epoch matches no row."},
						"owner":            {"type": "string", "description": "The holder of the lease. Required by action=claim and action=renew."},
						"lease_seconds":    {"type": "number", "description": "The length of the lease. Required by action=claim and action=renew."},
						"actor":            {"type": "string", "description": "Who is writing the row. ATTRIBUTION, not identity: it is recorded and never grants authority."},
						"actor_kind":       {"type": "string"},
						"note":             {"type": "string"},
						"parent_id":        {"type": "string", "description": "The assignment being delegated from. Required by action=delegate."},
						"title":            {"type": "string", "description": "Required by action=delegate."},
						"objective":        {"type": "string", "description": "Required by action=delegate."},
						"role":             {"type": "string", "enum": ["implementer","reviewer"], "description": "Required by action=delegate. A reviewer reviews; an implementer implements."},
						"idempotency_key":  {"type": "string", "description": "Required by action=delegate. A repeated key resolves to the existing assignment."},
						"resource_units":   {"type": "number"},
						"issue_ref":        {"type": "string"},
						"pr_ref":           {"type": "string"},
						"base_sha":         {"type": "string"},
						"head_sha":         {"type": "string"},
						"reviewed_sha":     {"type": "string"},
						"findings_sha256":  {"type": "string"},
						"evidence_ref":     {"type": "string"},
						"payload":          {"type": "object", "description": "The free-form payload. A reviewer names its subject in payload.review_target."},
						"verdict":          {"type": "string", "enum": ["passed","changes_requested"], "description": "Required by action=record-review."},
						"awaiting_action":  {"type": "string", "description": "The EXACT action the operator is being asked to authorise. Required by action=handoff."}
					},
					"additionalProperties": true
				}
			},
			"required": ["action"]
		}`),
		Handler: handleMpmAssignment,
	},
	{
		Name: "mpm_pigeonhole",
		Description: `Durable, project-scoped addressed correspondence (Pigeonholes 002).
Use when: you need to leave an addressed message for another stable agent address in the same project, to check your own inbox at session start, or to reconstruct correspondence you already sent or acknowledged. A message is correspondence, not authority: no action creates an assignment, claims a lease, creates an attempt, approves a merge, launches a runtime or triggers execution. There is no broadcast, multi-recipient send, delete, import/export or host-file action. Call check at session start rather than polling; check is pure and does not mark messages read. check lists newest first with deterministic pagination, returns whole-mailbox split counts for all four read/ack combinations and optional state/sender/subject/reference/since filters; its serialized response is bounded below the MCP spill threshold (large pages trim with next_cursor continuation rather than spilling). peek returns metadata plus a bounded non-consuming body preview (default 1024, max 8192 bytes, explicit body_truncated) scoped to exact project_id/address and never changes read/ack state. read records first-read attribution; ack explicitly confirms receipt and is not assignment acceptance. sent lists what you sent with the recipient's read/ack status; history lists acknowledged incoming mail; show returns a full message to its SENDER only and never marks it read; conversation traverses the reply_to thread (envelopes only, never bodies) and is bounded by depth and a total node budget. The query-only actions never mark read, acknowledge or mutate. The stable address is (project_id, address) and is independent of session, process, framework, model and provider. Addresses are caller-supplied labels in a single-operator trust domain, not authenticated identities.`,
		Schema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"action": {"type": "string", "enum": ["send","check","read","ack","reply","address","sent","history","show","conversation","peek"]},
				"params": {
					"type": "object",
					"properties": {
						"project_id":     {"type": "string", "description": "Exact cpj- project id. Required by send, check, address, sent, history and peek (exact project scope); optional exact project scope for ack."},
						"sender":         {"type": "string", "description": "The caller-supplied sender label. Required by send and reply; optional exact sender filter for check."},
						"recipient":      {"type": "string", "description": "The caller-supplied recipient label. Required by send."},
						"subject":        {"type": "string", "description": "1..200 UTF-8 bytes and not whitespace-only. Required by send; optional for reply (defaults to Re: <original subject>); optional ASCII case-insensitive substring filter for check."},
						"body":           {"type": "string", "description": "Message body, at most 65536 bytes. A body or a reference is required."},
						"reference":      {"type": "string", "description": "An opaque pointer (issue URL, mpm:// URI, file/log path). MPM never fetches or resolves it. A body or a reference is required; optional exact reference filter for check."},
						"idempotency_key":{"type": "string", "description": "1..128 bytes and not whitespace-only. Required by send and reply; identical retries return the same durable receipt, conflicts are refused."},
						"message_id":     {"type": "string", "description": "A msg- message id. Required by read, ack, reply, show, conversation and peek."},
						"address":        {"type": "string", "description": "The caller-supplied mailbox label. Required by check, read, ack, address, sent, history, show, conversation and peek; peek requires the address be a participant in the exact project."},
						"state":          {"type": "string", "description": "check view: outstanding (default; alias unacked), unread, or an exact read/ack combination unread_unacknowledged, read_unacknowledged, unread_acknowledged, read_acknowledged."},
						"since":          {"type": "number", "description": "check filter: inclusive lower bound on created_at in unix seconds; negative is invalid."},
						"max_preview_bytes":{"type": "number", "description": "peek preview bound: default 1024, maximum 8192 bytes, UTF-8-safe; larger values clamp, negative is invalid."},
						"limit":          {"type": "number", "description": "Page size. check/sent/history: default 20, maximum 100; conversation: default 50, maximum 100. Larger values clamp; negative is invalid. check may return fewer than requested to stay below the MCP spill threshold, with next_cursor continuation."},
						"cursor":         {"type": "string", "description": "An opaque next_cursor from the previous page, at most 128 bytes. Cursors are operation-scoped: sent, history and conversation refuse a cursor issued by another operation and keep their existing kind-tagged formats. check issues versioned check:v2 descending cursors and refuses a legacy unversioned check cursor fail-closed with restart-from-fresh-check guidance."}
					},
					"additionalProperties": false
				}
			},
			"required": ["action"]
		}`),
		Handler: handleMpmPigeonhole,
	},
	{
		Name:        "mpm_orientation",
		Description: `Persistent, framework-neutral agent orientation (Pigeonholes 003). Use when: you need to find out which project and which project-scoped mailbox you are oriented to, so you can check your correspondence without being handed a project id and an address. A logical agent's identity is independent of its session, framework, model, provider, credentials and current assignment; orientation records where such an agent is pointed. This tool is READ-ONLY: the only action is resolve, and there is no configure, revoke, list or any other write action. An operator configures orientation through "mpm orientation configure". The agent label is matched exact-first; when no exact registered label exists, a unique case-insensitive match returns that canonical registered agent_id (normal capitalisation such as Charlie for registered charlie works), while several case-distinct matches refuse ambiguous_agent rather than merging or guessing. Resolution never infers an agent from the prompt, the model, the provider, the credentials, recent correspondence, recent assignments, the working directory, the git remote, the default mpm_cli attribution, or a host lifecycle project id. The agent_id parameter is explicit; MPM_AGENT_ID, MPM_AGENT_PROJECT and MPM_AGENT_ADDRESS are a PROCESS-level fallback, so a server that serves several clients describes the process, not the connected client — pass agent_id explicitly when the client matters. An optional project_dir is a workspace-aware path: the directory must have an operator-registered binding to an existing project; that exact cpj id is then supplied to this resolver. A git remote, a .mpm-project-id file, a path basename, a lifecycle pj_ id and an unregistered cwd never select a project; an unbound, ambiguous or conflicting binding is a typed refusal, never a fallback to the current orientation. A refusal carries a typed status (missing_agent_context, invalid_agent_context, unknown_agent, ambiguous_agent, missing_project_context, ambiguous_project, unknown_project, withdrawn_project, conflicting_configuration, stale_session_binding, invalid_project_context, invalid_address_context, invalid_session_context, invalid_project_dir, unbound_workspace, ambiguous_binding, conflicting_binding) and never a partial project or address. The resolution is non-consuming: it counts outstanding mail and never marks it read.`,
		Schema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"action": {"type": "string", "enum": ["resolve"], "description": "The only action. There is no write action."},
				"params": {
					"type": "object",
					"properties": {
						"agent_id":   {"type": "string", "description": "The logical agent label. Exact, 1..64 bytes, not whitespace-only. Falls back to MPM_AGENT_ID when omitted; an explicitly empty value is invalid, not absent."},
						"project_id": {"type": "string", "description": "An exact cpj- project id to select instead of the configured current or single orientation. Falls back to MPM_AGENT_PROJECT when omitted. An explicitly empty or malformed value is invalid."},
						"address":    {"type": "string", "description": "An assertion of the configured project-scoped address. It is only compared against the configuration; it never selects one. Falls back to MPM_AGENT_ADDRESS when omitted."},
						"session_id": {"type": "string", "description": "An ASSERTION of the current MPM session id. It is never an identity selector; a mismatch is refused as stale_session_binding. It never allocates or rotates a session."},
						"project_dir": {"type": "string", "description": "A local project directory whose OPERATOR-REGISTERED binding supplies the exact cpj project id to this resolver. The git remote, a .mpm-project-id file, a path basename and an unregistered cwd never select a project. Unbound, ambiguous or conflicting bindings are typed refusals; no fallback to the current orientation."}
					},
					"additionalProperties": false
				}
			},
			"required": ["action"]
		}`),
		Handler: handleMpmOrientation,
	},
	{
		Name:        "mpm_activation",
		Description: `RCN-003B3 issue #317 activation ledger and bounded remote activation backend. request creates a durable, retry-stable activation request ONLY after transactionally verifying an existing Omega-sent message in the fixed project, addressed to the orientation-resolved target and still pending; it resolves an optional operator-approved model+native-variant pair (or the target default) against the locally armed sanitised policy, persists requested/selected/effective settings, enforces idempotency conflicts and the explicit lifetime budget/queue bounds, and returns a req- receipt and durable epoch. status is a bounded read-only projection: omit receipt for armed disabled/enabled limits, budget and approved choices/defaults; supply a req- receipt for exact request/attempt/receipt/native-session identity, truthful queued barriers, requested/selected/effective model+variant, and explicit native-outcome-only completion scope. occupancy_register/occupancy_release/occupancy_status manage the exact-owner, project-qualified runtime occupancy record. occupancy_reconcile consults the runtime's exact session.get report for the recorded native session id plus persisted busy/idle transition state: exact 404 absence or a closed idle transition with a terminal outcome may release stale occupancy; an open busy epoch blocks; missing/incomplete metadata, historical terminal outcome without closed idle, unreachable or malformed evidence is a hard occupancy_unknown barrier. The scheduler-owned agent_activation tick handler claims/coalesces queued requests under bounds and reconciles with occupancy fencing; it uses the production OpenCode launcher only when activation is explicitly armed and the live launch config matches the armed policy, and is disabled by default (activation.enabled=0). A missing/invalid/mismatched configuration fails closed. No assignment FK, no lease mutation, no generic backend passthrough and no remote enable/config/budget reset. Claiming, completion and automatic activation remain scheduler-owned and disabled by default. A request or occupancy record never confers execution authority.`,
		Schema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"action": {"type": "string", "enum": ["request","status","occupancy_register","occupancy_release","occupancy_reconcile","occupancy_status"]},
				"params": {
					"type": "object",
					"properties": {
						"project_id":      {"type": "string", "description": "Exact cpj- project id; must equal the fixed institutional project."},
						"target":          {"type": "string", "description": "Operator-registered logical agent label."},
						"message_id":      {"type": "string", "description": "Existing durable msg- id, Omega-sent and pending."},
						"reason":          {"type": "string", "description": "Bounded request, release or reconciliation reason."},
						"idempotency_key": {"type": "string", "description": "Stable 1..128 byte retry key; conflicting selection/fields are refused."},
						"model":           {"type": "string", "description": "Optional operator-approved provider/model from status readback; supply together with variant (omit both for the target default)."},
						"variant":         {"type": "string", "description": "Optional operator-approved native OpenCode model variant; supply together with model (omit both for the target default)."},
						"receipt":         {"type": "string", "description": "req- receipt for request status, occ- receipt for occupancy actions; omit for pilot policy/budget readback."},
						"owner":           {"type": "string", "description": "Exact registering owner identity; no inferred authority."},
						"native_session_id": {"type": "string", "description": "Explicit native session identity for occupancy."},
						"epoch":           {"type": "integer", "description": "Fencing epoch from activation_epochs for fenced release."}
					},
					"additionalProperties": false
				}
			},
			"required": ["action"]
		}`),
		Handler: handleMpmActivation,
	},
	{
		Name:        "mpm_continuity",
		Description: `Fixed-scope Omega durable working-context continuity (issue #336). read is non-consuming and returns only the current checkpoint of the fixed Omega thread in project cpj-f2fe1ca0fc4475d6; it never mutates state or creates a project/thread. replace atomically appends one bounded compact checkpoint and advances the thread resume pointer under a required expected_revision compare-and-swap using the existing Stage-1 continuity_threads/continuity_checkpoints schema; older checkpoints remain append-only audit history and are never returned as current. State is typed and bounded: objective (<=200 bytes), verified_baseline, active_commissions (typed status/message_id/receipt/idempotency_key/target/reply_to/subject/body/reason/reference/model/variant entries), next_actions, authority_references, blockers, evidence_references and hypotheses; total canonical content is capped at 4096 bytes with explicit oversize refusal and never silent truncation. The required idempotency_key makes lost-response retries return the original checkpoint receipt (duplicate:true); stale expected_revision or conflicting key reuse is refused with typed revision_conflict/idempotency_conflict and current metadata. pending_send/pending_activation entries carry a durable pre-action intent and exact stable retry envelope. Working context is informational only and never authority: commissions, activations, directives and scope checks remain authoritative. Identity is fixed; project_id/agent_id must name the fixed Omega project/identity and caller/thread overrides are refused. No generic writes, schema change, datastore, history enumeration or deletion.`,
		Schema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"action": {"type": "string", "enum": ["read","replace"]},
				"params": {
					"type": "object",
					"properties": {
						"project_id": {"type": "string", "description": "Fixed institutional project id cpj-f2fe1ca0fc4475d6; overrides are refused."},
						"agent_id": {"type": "string", "description": "Fixed Omega identity omega; overrides are refused."},
						"expected_revision": {"type": "integer", "minimum": 0, "description": "replace only: required current thread revision observed before this replacement (0 initial). Stale values are refused with revision_conflict."},
						"idempotency_key": {"type": "string", "description": "replace only: required 1..128 byte stable retry key. Identical retry returns the original receipt; conflicting reuse is refused."},
						"objective": {"type": "string", "description": "replace only: required current objective, 1..200 bytes."},
						"verified_baseline": {"type": "array", "items": {"type": "string"}, "description": "Verified baseline statements (<=12 items, each <=512 bytes)."},
						"active_commissions": {"type": "array", "items": {"type": "object", "properties": {
							"status": {"type": "string", "description": "Bounded lowercase status token, e.g. pending_send, sent, pending_activation, queued, running, complete."},
							"message_id": {"type": "string", "description": "msg-<16 hex> commission/result or source message id."},
							"receipt": {"type": "string", "description": "req-<16 hex> activation receipt."},
							"idempotency_key": {"type": "string", "description": "Stable idempotency key (required for pending_* recovery entries)."},
							"target": {"type": "string", "description": "Bounded recipient/target address."},
							"reply_to": {"type": "string", "description": "Optional msg-<16 hex> original for a pending reply."},
							"subject": {"type": "string", "description": "Optional pending-send subject (<=200 bytes)."},
							"body": {"type": "string", "description": "Optional compact pending-send body (<=1024 bytes); use a reference for larger material."},
							"reason": {"type": "string", "description": "Optional pending-activation reason (<=128 bytes)."},
							"reference": {"type": "string", "description": "Optional allowlisted mpm:// pointer or https:// URL (pending_send/pending_reply require correspondence-replayable mpm:// kinds memory/work/lesson/theory/blob/assignment/handoff or https://)."},
							"model": {"type": "string", "description": "Optional pending-activation approved provider/model."},
							"variant": {"type": "string", "description": "Optional pending-activation approved variant."}
						}, "required": ["status"], "additionalProperties": false}, "description": "Typed active commission/receipt pointers and pending recovery intents (<=8 items). Each entry needs message_id, receipt or idempotency_key."},
						"next_actions": {"type": "array", "items": {"type": "string"}, "description": "Ordered next actions (<=12 items, each <=512 bytes)."},
						"authority_references": {"type": "array", "items": {"type": "string"}, "description": "Allowlisted mpm:// pointers or https:// URLs to authoritative directives/decisions/commissions (<=12 items)."},
						"blockers": {"type": "array", "items": {"type": "string"}, "description": "Current blockers (<=12 items, each <=512 bytes)."},
						"evidence_references": {"type": "array", "items": {"type": "string"}, "description": "Allowlisted mpm:// pointers or https:// URLs to evidence (<=16 items, e.g. commit/CI/report links)."},
						"hypotheses": {"type": "array", "items": {"type": "string"}, "description": "Unverified assumptions (<=8 items, each <=512 bytes)."}
					},
					"additionalProperties": false
				}
			},
			"required": ["action"]
		}`),
		Handler: handleMpmContinuity,
	},
}

// ByName returns the tool with the given name, or false.
// O(n) scan is fine for ~50 tools; the alternative is a name→index
// map built at init() if the registry grows past a few hundred.
func ByName(name string) (Tool, bool) {
	for _, t := range Registry {
		if t.Name == name {
			return t, true
		}
	}
	return Tool{}, false
}

// MustByName is the panicking form of ByName. Use only at server
// boot when wiring closures, where a missing entry is a programming
// error and the alternative (silent empty handler) is worse.
func MustByName(name string) Tool {
	t, ok := ByName(name)
	if !ok {
		panic("tools.MustByName: registry has no entry for " + name)
	}
	return t
}

// Names returns every registered tool name in registry order.
// Used by `mpm call --help` and the MCP ListTools handler.
func Names() []string {
	out := make([]string, 0, len(Registry))
	for _, t := range Registry {
		out = append(out, t.Name)
	}
	return out

}
