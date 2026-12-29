/**
 * mpm-opencode — OpenCode plugin that wires MPM's cognitive substrate in
 * as 17 typed tools (a curated subset of the full 22-tool MPM registry:
 * 21 Registry entries + the mpm_help discovery closure registered via
 * cmd/mpm-mcp).
 *
 * Architecture: lightweight adapter. No domain logic, no LLM prompts, no
 * caching. Each tool is a thin transport shim that stringifies its
 * payload and spawns `mpm call <tool> --payload '<json>'` as a subprocess.
 * The 13 Domain Tools use the "Fat RPC" `{action, params}` shape; the 3
 * Standalones use their own narrow schemas. The backend (mpm) handles
 * dispatch, validation, schema, and persistence.
 *
 * This is a deliberate replacement for the legacy 77-tool plugin that
 * shipped before the 13-aggregator schema collapse (2026-08-11). The
 * legacy plugin generated one tool per (action, artifact-type) pair —
 * ~15KB of prompt bloat per agent. The 17-tool adapter collapses to
 * one Zod schema shape with free-form `params`, validated by the mpm
 * backend. Tools in the full 22-tool registry not exposed here
 * (`mpm_work`, `mpm_resolve`, `mpm_blob_read`,
 * `mpm_blob_search`) remain reachable via the CLI fallback.
 *
 * Note on default MCP surface: the model-facing initial MCP surface
 * that the canonical `mpm-mcp` server exposes at session start is the
 * compact 3-tool surface (mpm_memory, mpm_context, mpm_help);
 * `MPM_EXPOSE_ALL_TOOLS=1` restores the full 22-tool surface. The
 * OpenCode plugin does NOT use `mpm-mcp` — it registers its own typed
 * tools via OpenCode's plugin API, so this filter does not apply.
 *
 * Boot-time health check: on plugin initialization we ping
 * `mpm call mpm_system action:health_check` with a 2s timeout. If the
 * ping fails or the response reports degraded scheduler/DB state,
 * we emit a loud warning to the OpenCode boot log so the operator
 * sees it on every restart. Per-call failures still fail-open (we
 * return a soft error envelope instead of throwing) so a transient
 * mpm blip doesn't kill the turn.
 *
 * Transport: `mpm call <tool> --payload '<json>'` via spawn. mpm
 * emits one zap-style log line to stderr and a single JSON envelope
 * to stdout. The parser scans for the last `{...}` line. See
 * parseLastJsonLine below.
 */

import { spawn } from "node:child_process";
import { tool } from "@opencode-ai/plugin";
import type { Plugin, PluginInput, PluginModule } from "@opencode-ai/plugin";
import { withWorkspace } from "./workspace.js";
import type { Model } from "@opencode-ai/sdk";
import { resolveMpmBinary, type DiscoveryAttempt } from "./resolve-mpm-binary.js";

// --------------------------------------------------------------------------
// MPM binary resolution
// --------------------------------------------------------------------------
//
// See ./resolve-mpm-binary.ts for the full algorithm. We compute the
// resolved path once at module load (the OpenCode plugin process has
// stable env) and audit-log the discovery attempts so the boot
// warning can name the exact paths tried.

const _discoveryAttempts: DiscoveryAttempt[] = [];
const RESOLVED_MPM_BINARY: string = resolveMpmBinary(
	process.env,
	undefined,
	_discoveryAttempts,
);

// --------------------------------------------------------------------------
// Subprocess adapter
// --------------------------------------------------------------------------

const DEFAULT_TIMEOUT_MS = 30_000;
const HEALTH_CHECK_TIMEOUT_MS = 2_000;
const MP_MEMORY_PATH_PREFIX = "mpm://"; // reserved for any future virtual-path use

// Session wake context cache — only inject once per session
const wakeContextCache = new Map<string, string>();

interface MpmCallResult {
	success: boolean;
	payload: unknown;
	raw: string;
	stderr: string;
	timedOut: boolean;
	spawnError: string | null;
}

/**
 * Spawn `mpm call <tool> --payload <json>` and return the parsed envelope.
 * mpm emits one zap-style log line to stderr (e.g. "time=... level=INFO msg=...")
 * and a single JSON object to stdout on success. We find the JSON object
 * on stdout by scanning lines for one that parses cleanly.
 */
function callMpm(
	bin: string,
	toolName: string,
	payload: Record<string, unknown>,
	opts: { timeoutMs?: number; env?: Record<string, string> } = {},
): Promise<MpmCallResult> {
	const timeoutMs = opts.timeoutMs ?? DEFAULT_TIMEOUT_MS;
	const json = JSON.stringify(payload);

	return new Promise((resolve) => {
		let stdout = "";
		let stderr = "";
		let timedOut = false;
		let settled = false;
		const finish = (r: MpmCallResult) => {
			if (settled) return;
			settled = true;
			resolve(r);
		};

		let child: ReturnType<typeof spawn>;
		try {
			child = spawn(bin, ["call", toolName, "--payload", json], {
				stdio: ["ignore", "pipe", "pipe"],
				env: withWorkspace(opts.env ?? {}),
			});
		} catch (err) {
			finish({
				success: false,
				payload: null,
				raw: "",
				stderr: "",
				timedOut: false,
				spawnError: err instanceof Error ? err.message : String(err),
			});
			return;
		}

		child.on("error", (err) => {
			finish({
				success: false,
				payload: null,
				raw: stdout,
				stderr,
				timedOut: false,
				spawnError: err.message,
			});
		});

		child.stdout?.on("data", (chunk: Buffer) => (stdout += chunk.toString()));
		child.stderr?.on("data", (chunk: Buffer) => (stderr += chunk.toString()));

		const timer = setTimeout(() => {
			timedOut = true;
			try {
				child.kill("SIGKILL");
			} catch {
				/* ignore */
			}
		}, timeoutMs);
		timer.unref();

		child.on("close", () => {
			clearTimeout(timer);
			const parsed = parseLastJsonLine(stdout);
			const success =
				!timedOut && parsed !== null && (parsed as { success?: boolean }).success !== false;
			finish({
				success,
				payload: parsed,
				raw: stdout.trim(),
				stderr: stderr.trim(),
				timedOut,
				spawnError: null,
			});
		});
	});
}

function parseLastJsonLine(s: string): unknown {
	if (!s) return null;
	const lines = s.split("\n");
	for (let i = lines.length - 1; i >= 0; i--) {
		const t = lines[i].trim();
		if (t.startsWith("{") && t.endsWith("}")) {
			try {
				return JSON.parse(t);
			} catch {
				// keep scanning
			}
		}
	}
	return null;
}

function formatFailure(toolName: string, r: MpmCallResult): string {
	if (r.spawnError) {
		return `${toolName}: mpm not reachable: ${r.spawnError}. Is the mpm binary on PATH?`;
	}
	if (r.timedOut) {
		return `${toolName}: mpm call timed out.`;
	}
	if (r.payload === null) {
		const tail = (r.stderr || r.raw).slice(-300);
		return `${toolName}: mpm returned no parseable JSON. tail: ${tail}`;
	}
	const payload = r.payload as { error?: string };
	if (payload?.error) {
		return `${toolName} error: ${payload.error}`;
	}
	return `${toolName}: mpm call failed.`;
}

function jsonToText(payload: unknown): string {
	if (payload === null || payload === undefined) return "(no payload)";
	const obj = payload as Record<string, unknown>;
	const text = JSON.stringify(obj, null, 2);
	return text.length > 8000 ? text.slice(0, 8000) + "\n…(truncated)" : text;
}

// --------------------------------------------------------------------------
// Wake context injection (OpenCode equivalent of Claude Code SessionStart hook)
// --------------------------------------------------------------------------

/**
 * Fetch wake context from MPM for system prompt injection.
 * Mirrors the Claude Code `mpm-wake.sh` script behavior.
 * Returns the human-readable context string, or empty string on failure.
 */
async function fetchWakeContext(bin: string): Promise<string> {
	const r = await callMpm(
		bin,
		"mpm_context",
		{ action: "read_wake_context", params: { format: "system-prompt" } },
		{ timeoutMs: 5_000 },
	);
	if (!r.success || r.payload === null) {
		return "";
	}
	// The mpm_context read_wake_context returns the context directly as a string
	// (not wrapped in an envelope). Extract the text content.
	const payload = r.payload as { context?: string; text?: string };
	return payload?.context ?? payload?.text ?? "";
}

/**
 * Build provenance environment variables for MPM calls.
 * Mirrors the Claude Code integration's MPM_PROVENANCE_* variables.
 * OpenCode doesn't have direct equivalents to CLAUDE_* runtime vars,
 * so we derive what we can from the plugin context and model info.
 */
function buildProvenanceEnv(model?: Model, sessionID?: string): Record<string, string> {
	const env: Record<string, string> = {
		MPM_PROVENANCE_FRAMEWORK: "opencode",
	};
	if (model?.id) {
		env.MPM_PROVENANCE_MODEL = model.id;
	}
	if (sessionID) {
		// Stage 2C.2: OpenCode's sessionID is the host's continuing
		// conversation/session identity, NOT an invocation-lineage
		// ancestor. Stamp it as MPM_PROVENANCE_FRAMEWORK_SESSION_ID so
		// the substrate records it as framework-owned session identity
		// on tool_invocations + artifact_provenance + handoffs. The
		// previous slot MPM_PROVENANCE_PARENT_INVOCATION_ID conflated
		// host session with invocation ancestry.
		env.MPM_PROVENANCE_FRAMEWORK_SESSION_ID = sessionID;
	}
	// Generate a unique invocation ID for this call. This is the
	// per-invocation correlation ID; MPM_PROVENANCE_PARENT_INVOCATION_ID
	// is intentionally NOT set — OpenCode does not expose a causal
	// parent invocation identifier, and conflating the two polluted
	// artifact_provenance.parent_invocation_id before Stage 2C.2.
	env.MPM_PROVENANCE_INVOCATION_ID = `inv_${crypto.randomUUID()}`;
	return env;
}

/**
 * Create a callMpm variant that includes provenance environment variables.
 */
function callMpmWithProvenance(
	bin: string,
	toolName: string,
	payload: Record<string, unknown>,
	opts: { timeoutMs?: number; model?: Model; sessionID?: string } = {},
): Promise<MpmCallResult> {
	const { model, sessionID, timeoutMs } = opts;
	const provenanceEnv = buildProvenanceEnv(model, sessionID);
	// process.env has string | undefined values; we need Record<string, string>
	const env: Record<string, string> = {};
	for (const [key, value] of Object.entries(process.env)) {
		if (value !== undefined) env[key] = value;
	}
	Object.assign(env, provenanceEnv);
	return callMpm(bin, toolName, payload, {
		timeoutMs,
		env: withWorkspace(env),
	});
}

// --------------------------------------------------------------------------
// Boot-time health check
// --------------------------------------------------------------------------

interface HealthCheckResult {
	ok: boolean;
	reason: string;
}

/**
 * Async ping `mpm call mpm_system action:health_check` with a 2s timeout.
 * Returns {ok, reason}. We DO NOT throw on failure — the caller decides
 * whether to log a warning or hard-fail the plugin load.
 *
 * Triggers DEGRADED on:
 *   - spawn / timeout / parse failure
 *   - payload.ok === false
 *   - payload.scheduler.state && payload.scheduler.state !== "ok"
 *   - payload.scheduler.last_status === "error"
 */
async function pingHealth(bin: string): Promise<HealthCheckResult> {
	const r = await callMpm(
		bin,
		"mpm_system",
		{ action: "health_check", params: {} },
		{ timeoutMs: HEALTH_CHECK_TIMEOUT_MS },
	);
	if (r.timedOut) {
		return { ok: false, reason: `health check timed out after ${HEALTH_CHECK_TIMEOUT_MS}ms` };
	}
	if (r.spawnError) {
		return { ok: false, reason: `spawn failed: ${r.spawnError}` };
	}
	if (r.payload === null) {
		return { ok: false, reason: `no parseable JSON in mpm stdout. tail: ${(r.stderr || r.raw).slice(-200)}` };
	}
	const payload = r.payload as {
		ok?: boolean;
		scheduler?: { state?: string; last_status?: string; last_error?: string };
	};
	if (payload.ok === false) {
		return { ok: false, reason: `mpm reported ok=false` };
	}
	const sched = payload.scheduler ?? {};
	if (sched.state && sched.state !== "ok") {
		return { ok: false, reason: `scheduler.state=${sched.state} (last_error=${sched.last_error || ""})` };
	}
	if (sched.last_status === "error") {
		return { ok: false, reason: `scheduler.last_status=error (last_error=${sched.last_error || ""})` };
	}
	return { ok: true, reason: "" };
}

/**
 * Emit a loud warning to the OpenCode boot log. The Plugin contract
 * returns Promise<Hooks>; we don't have a logger reference, so we
 * use console.warn which surfaces in the standard OpenCode log.
 *
 * Warning contract (2026-09-17 follow-up):
 *   The plugin resolves the MPM binary ONCE at module load and caches
 *   it for the lifetime of the process. Per-call tools still spawn
 *   the resolved binary (which is fine when resolution succeeded),
 *   but tools WILL NOT auto-recover during the same process if MPM
 *   is installed AFTER OpenCode already booted. The warning makes
 *   this explicit so the operator is not surprised by the failure.
 *   Restart OpenCode (or the affected workspace) after installing
 *   MPM to pick up the canonical binary.
 */
function emitBootWarning(bin: string, reason: string): void {
	// List the actual discovery paths we attempted so the operator can
	// diagnose "MPM is installed but the plugin can't find it" without
	// guessing which one of ~/.mpm/bin/mpm / ~/.local/bin/mpm / PATH is
	// the canonical install. The audit log is populated at module load
	// by resolveMpmBinary() above.
	const lines = [
		``,
		`⚠ mpm-opencode BOOT WARNING: mpm could not be resolved at OpenCode startup`,
		`  reason: ${reason}`,
		`  resolved mpm: ${bin}`,
		`  discovery audit:`,
		..._discoveryAttempts.map(
			(a) => `    - [${a.reason}] ${a.candidate}` +
				` (exists=${a.exists}, executable=${a.executable}` +
				(a.resolved ? `, resolved=${a.resolved}` : "") +
				")",
		),
		`  action: install/repair MPM at one of the paths above, then restart OpenCode.`,
		`  note: tools fail-open on each call (soft error envelope) until mpm is reachable.`,
		`  note: this process will not auto-rediscover mpm if it is installed later —`,
		`        the resolved binary is cached at module load.`,
		``,
	];
	for (const line of lines) console.warn(line);
}

// --------------------------------------------------------------------------
// Domain Tool schema + registration helper
//
// All 13 Domain Tools use the same "Fat RPC" shape: {action, params}.
// The action enum and per-action parameters are documented in each
// tool's description; validation happens in the mpm backend, which
// returns a descriptive error envelope on a bad action / missing field.
// --------------------------------------------------------------------------

function domainToolSchema() {
	return {
		action: tool.schema
			.string()
			.describe("Which operation to run on this domain. See the tool description for the valid actions."),
		params: tool.schema
			.object({})
			.optional()
			.describe("Free-form parameters for the chosen action. See the tool description for required/optional fields."),
	};
}

interface DomainToolSpec {
	name: string;
	description: string;
}

function registerDomainTool(
	bin: string,
	tools: Record<string, ReturnType<typeof tool>>,
	spec: DomainToolSpec,
): void {
	tools[spec.name] = tool({
		description: spec.description,
		args: domainToolSchema(),
		async execute(args, ctx) {
			const { action, params: body } = args as { action: string; params?: Record<string, unknown> };
			// Pass model and sessionID for provenance tracking
			const model = (ctx as { model?: Model }).model;
			const sessionID = (ctx as { sessionID?: string }).sessionID;
			const r = await callMpmWithProvenance(bin, spec.name, { action, params: body ?? {} }, { model, sessionID });
			if (!r.success) {
				return formatFailure(spec.name, r);
			}
			return jsonToText(r.payload);
		},
	});
}

// --------------------------------------------------------------------------
// Plugin entry
// --------------------------------------------------------------------------

const OpenCodeMpmPlugin: Plugin = async (_ctx: PluginInput) => {
	// Use the cached, deterministic MPM binary resolution. The same
	// path is used by every tool call and the boot health check, so
	// the operator sees a consistent resolution across the process.
	// (See resolveMpmBinary() above for the discovery algorithm.)
	const bin = RESOLVED_MPM_BINARY;

	// Boot-time health check. Logs to console.warn on failure so the
	// operator sees it on every OpenCode restart. Per-call failures
	// still fail-open (each tool returns a soft error envelope), so a
	// transient mpm blip doesn't kill the turn.
	const health = await pingHealth(bin);
	if (!health.ok) {
		emitBootWarning(bin, health.reason);
	}

	// ----- 2026-08-13 hardening: DB path invariant -----
	// Catch the silent-orphan-db failure mode by refusing to boot
	// against an unexpected db_path. Set MPM_REQUIRED_DB_PATH to a
	// canonical absolute path to activate the gate; when unset the
	// check is skipped so ad-hoc dev environments still work.
	const requiredDbPath = process.env.MPM_REQUIRED_DB_PATH;
	if (requiredDbPath && requiredDbPath.length > 0) {
		const r = await callMpm(bin, "mpm_system", { action: "health_check", params: {} }, {
			timeoutMs: HEALTH_CHECK_TIMEOUT_MS,
		});
		const payload = (r.payload ?? {}) as { db_path?: string; ok?: boolean };
		const live = payload.db_path;
		if (!live) {
			emitBootWarning(bin, "MPM_REQUIRED_DB_PATH is set but health_check did not surface db_path. The mpm server is too old to be gated.");
			throw new Error("mpm-opencode: db_path invariant — health_check missing db_path");
		}
		if (live !== requiredDbPath) {
			emitBootWarning(
				bin,
				`refusing to boot — DB path invariant violated.\n` +
				`  expected: ${requiredDbPath}\n` +
				`  actual:   ${live}\n` +
				`This usually means two mpm installs on the same host, or a stale scratch db.\n` +
				`Run \`mpm status\` to see which workspace is current.`,
			);
			throw new Error("mpm-opencode: db_path invariant violated");
		}
		console.warn(`mpm-opencode: db_path invariant satisfied (${live})`);
	}

	const tools: Record<string, ReturnType<typeof tool>> = {};

	// ---------- 13 Unified Domain Tools (Fat RPC) -------------------------

	registerDomainTool(bin, tools, {
		name: "mpm_memory",
		description: `Memory CRUD and lifecycle. Literal actions:
  save — Required params.fact. Optional: params.collection, params.tags, params.weight, params.ttl.
  query — Search memories (FTS5 + semantic). Required params.query. Optional: params.limit, params.collection, params.scope ("all"|"local"|"shared").
  show — Fetch ONE memory by id. Required params.memory_id (the legacy camelCase alias memoryId is still accepted). Use this instead of a search when you already know the id.
  delete — Reversible soft-delete. Required params.memory_id. Undo it with action=restore.
  restore — Undo a soft-delete. Required params.memory_id.
  reinforce — Bump weight. Required params.memory_id. Optional: params.delta (default 1).
  weaken — Reduce weight. Required params.memory_id. Optional: params.delta (default 1).
  snooze — Suppress from retrieval for N days. Required params.memory_id. Optional: params.days (default 1).
  set_weight — Set explicit weight 0-100. Required params.memory_id, params.weight.
  patch — JSON-Patch metadata (RFC 6902). Required params.memory_id, params.patch.
  promote — Mark as long-term. Required params.memory_id.
  review — List memories due for spaced repetition. Optional: params.days (default 30), params.limit (default 20).
  synthesize — LLM dedup/merge. Required params.memory_id.
  challenge — Weaken + create theory from contradiction. Required params.memory_id, params.evidence.
  restore_challenge — Undo a challenge. Required params.memory_id.
  commit_milestone — Narrative milestone. Required params.summary (>=50 chars). Optional: params.flavor, params.tags.
There is NO params.shred: permanent shredding is operator-only and is refused on every agent transport. Use action=delete for a reversible removal.`,
	});

	registerDomainTool(bin, tools, {
		name: "mpm_theories",
		description: `Theory lifecycle. Literal actions:
  propose — Required params.hypothesis. Optional: params.validation_criteria, params.tags, params.dependencies, params.source_ids.
  resolve — Resolve a pending theory. Required params.id (alias params.theoryId), params.conclusion (free text — what the evidence showed) and params.status ("proven"|"disproven"; alias params.newStatus) — except on the arbitration branch, where params.winner_id (alias params.winnerId) selects the outcome instead.
  show — Fetch one theory by id. Required params.id.
  list — List theories. Optional: params.status ("pending"|"all"|"proven"|"disproven"|"resolved"; default "pending"), params.tags, params.limit (default 50).
  query — Search theories. Required params.query. Optional: params.limit (default 50).`,
	});

	registerDomainTool(bin, tools, {
		name: "mpm_decisions",
		description: `Decision recording and lifecycle. Literal actions:
  record — Record a decision. Required params.choice. Optional: params.context, params.rationale, params.outcome, params.tags, params.source_ids.
  supersede — Replace a decision, preserving the original's history. Required params.id (the decision being superseded) and params.choice (the replacement decision). Optional: params.context, params.rationale, params.outcome, params.tags, params.source_ids.
  invalidate — Retire a decision as invalid. Required params.id. Optional: params.reason.
  show — Fetch one decision by id. Required params.id.
  list — List decisions. Optional: params.status, params.tags, params.limit (default 50).
  query — Search decisions. Required params.query. Optional: params.limit (default 50).`,
	});

	registerDomainTool(bin, tools, {
		name: "mpm_lessons",
		description: `Lesson lifecycle. Literal actions:
  propose — Record a PENDING lesson proposal for operator review. Required params.fact. Optional: params.type ("warning"|"practice"|"insight"), params.tags. A proposal is NOT a trusted lesson: it stays out of lesson search, lesson list and the wake context until an operator runs 'mpm lesson promote <id>'. Creating a trusted lesson directly is operator-only and is refused on every agent surface.
  search — Search lessons by FTS5. Required params.query.
  list — List lessons. Optional: params.type.
  delete — Reversible soft-delete of a lesson. Required params.id (the alias lesson_id is also accepted).
  restore — Undo a soft-delete. Required params.id (the alias lesson_id is also accepted).`,
	});

	registerDomainTool(bin, tools, {
		name: "mpm_topics",
		description: `Topic clustering. Literal actions:
  create — Required params.name. Optional: params.description.
  search — Required params.query. Optional: params.limit (default 20).
  link — Link a memory to a topic. Required params.memory_id, params.topic_id. Optional: params.relevance (0-1).
  unlink — Unlink a memory from a topic. Required params.memory_id, params.topic_id.
  list — List topics. Optional: params.limit (default 20).
  show — Fetch one topic by id. Required params.id.`,
	});

	registerDomainTool(bin, tools, {
		name: "mpm_references",
		description: `Reference document management — a SEPARATE corpus from memories, so an empty memory search says nothing about it. Literal actions:
  add — Ingest ONE external document. Required EITHER params.filepath (a local .md/.txt/.html/.pdf/.epub) OR params.url (an http(s) page MPM fetches); supplying both is an error. Optional: params.title, params.tags, params.reason, params.chunk_size.
  import — Ingest a CORPUS. Required EITHER params.documents (inline list of {path|url, tags, reason, title, chunk_size}) OR params.manifest (a path to a JSON manifest). Optional: params.tags, params.reason, params.chunk_size.
  read — Read the ingested document itself. Required params.id. Read the source, not the search summary.
  search — Search ingested references by content. Required params.query. Optional: params.limit (default 20), params.offset, params.vector_weight.
  list — Enumerate the ingested corpus. Optional: params.limit (default 50), params.offset.
To record a URL for later WITHOUT fetching it, use mpm_evidence action=add with params.reference_url.`,
	});

	registerDomainTool(bin, tools, {
		name: "mpm_evidence",
		description: `Evidence management. Literal actions:
  add — Attach evidence to an artifact. Required params.artifact_id, params.type ("observation"|"test"|"reproduction"|"challenge"|"decision_outcome"|"external_reference"), params.source_group, params.created_by. Optional: params.artifact_type, params.notes, params.strength (-1..1), params.independence_factor.
  list — List evidence for an artifact. Required params.artifact_id AND params.artifact_type (the type selects the evidence row set; it is not optional).
  source_groups — Enumerate the accepted source_group vocabulary. No params.`,
	});

	registerDomainTool(bin, tools, {
		name: "mpm_confidence",
		description: `Confidence inspection and audit. Literal actions:
  show — Current confidence. Required params.artifact_id. Optional: params.artifact_type.
  recompute — Force recompute from evidence. Required params.artifact_id. Optional: params.artifact_type.
  explain — Factor breakdown + history trace. Required params.artifact_id. Optional: params.artifact_type.
  history — Confidence timeline. Required params.artifact_id. Optional: params.artifact_type, params.limit (default 50).
  changes — Change events (delta + trigger). Optional: params.artifact_id, params.artifact_type, params.since, params.since_seconds_ago, params.limit.
  trend — Linear fit over window. Required params.artifact_id. Optional: params.artifact_type, params.window_days (default 30).
  quality — Per-source quality stats. No params.`,
	});

	registerDomainTool(bin, tools, {
		name: "mpm_context",
		description: `Agent state and routing. Literal actions:
  read_wake_context — Session state, active mode, recent memories. Optional: params.format ("system-prompt" returns the host's prose body), params.projection ("compact" returns a small id+summary envelope and omits orientation). Default is the full WakeContextData JSON.
  read_directives — Active behavioral directives. No params.
  proactive_recall_hint — Surface conversation-relevant memories. Required params.conversation_text. Optional: params.max_hints (default 3), params.min_score.
  query_global_rules — Query shared rules. Optional: params.query, params.limit.
  record_global_rule — Write a shared rule. Required params.fact, params.confirm (true). Optional: params.tags, params.weight, params.provenance.
  promote_to_global — Copy local memory to shared DB. Required params.memory_id, params.confirm (true).
  route — Evaluate mode/persona routing. Required params.prompt.
  retire_global_rule — Retire a shared rule. Required params.rule_id, params.confirm (true). Optional: params.reason.
  recent_activity — The factual semantic-activity feed: newest successful mutating actions across the mpm tools. Optional: params.limit, params.since (unix seconds), params.actor_kind ("agent"|"human"|"unknown"|"all"), params.framework_name, params.session_id, params.artifact_type, params.result_status, params.include_system.
  contextual_candidates — The bounded, pointer-first candidate set: "what artifacts might matter to me right now, and why?". Optional: params.artifact_ids, params.work_ids, params.topic_ids, params.query_text, params.limits.
  contextual_selection — The deterministic, bounded pointer projection of the candidate set. Optional: params.artifact_ids, params.work_ids, params.topic_ids, params.selection_limits.
  contextual_materialization — The bounded detail envelope for a selection. Optional: params.artifact_ids, params.work_ids, params.topic_ids, params.materialization_limits.`,
	});

	registerDomainTool(bin, tools, {
		name: "mpm_skills",
		description: `Skill management. Literal actions:
  save — Required params.name, params.version, params.content. Optional: params.author, params.force.
  read — Fetch skill by name. Required params.name. Optional: params.version.
  list — List skills. Optional: params.scope ("local"|"shared"|"all").
  delete — Soft-delete a skill. Required params.skill_id.
  promote_to_global — Share a skill globally. Required params.skill_id, params.confirm (true).
  workshop — Run the skill-improvement workshop over a skill. Optional: params.skill_id, params.mode, params.intent, params.change_type, params.proposal, params.task_context, params.workflow_description, params.failure_recovery, params.recent_actions, params.evidence, params.workshop_key.
  files — List a skill package's files (metadata only). Required params.skill_id, or params.name AND params.version.
  read_file — Read one package file. Required params.skill_id, or params.name AND params.version, plus params.path (package-relative, never a filesystem path). Optional: params.offset, params.limit, params.max_bytes, params.raw.
  verify — Verify a package's integrity. Required params.skill_id, or params.name AND params.version.`,
	});

	registerDomainTool(bin, tools, {
		name: "mpm_wakes",
		description: `Wake scheduling and inspection. Literal actions:
  schedule — Required params.reason, params.target_time (epoch/duration/ISO-8601). Optional: params.theory_id, params.metadata. For recurring workflows use upsert_task (cron).
  check — Pull due wakes. Optional: params.kinds (array; default notification-only; ["*"] for all).
  check_pending_event — Pull event wakes for this session. Optional: params.session_id.
  list — List scheduled wakes. Optional: params.include_fired, params.overdue_only, params.limit.
  digest — Compact overdue wake summary. Optional: params.top_n (default 5).
  upsert_task — Create/update a cron task. Required params.id, params.name, params.cron_expr, params.directive_id, params.status.
  list_tasks — List all scheduled tasks. No params.
  delete_task — Hard-delete a task. Required params.id.
  resolve — Resolve a fired wake. Required params.wake_id (id / wakeId are also accepted) and params.reason ("reconciled"|"obsolete"|"superseded"|"already_satisfied"). Optional: params.result_reference. Every ownership refusal returns success=false with a status and leaves the row untouched. A scheduler-owned or unknown kind is refused with status not_a_wake. A row whose metadata is present, non-empty and not a parseable JSON document is refused with status corrupt_metadata: its owner cannot be determined, so the agent may not retire it. Metadata that is absent or empty is not corrupt — it reads as untagged, which is agent-owned.`,
	});

	registerDomainTool(bin, tools, {
		name: "mpm_handoff",
		description: `Inter-session communication: write, read, and audit handoff records. Literal actions:
  write — Write a handoff for the next session. Required params.summary. Optional: params.session_id, params.state ("clean"|"crashed"|"interrupted"|"force_end"), params.commitments, params.open_questions. There is NO params.note: the write surface persists only summary, session_id, state, commitments and open_questions, and any other params key is accepted and SILENTLY DROPPED — so put the next actions in params.commitments and the blockers in params.open_questions.
  read — Read the LATEST handoff, or a specific one with params.handoff_id (alias params.id). Optional: params.unread (latest unread only), params.mark_read. There is no session_id filter on read.
  list — List handoffs. Optional: params.unread, params.limit (default 10). There is no session_id filter on list.
  shred — Hard-delete a handoff by params.handoff_id (aliases params.id or params.session_id). Cannot be undone.`,
	});

	registerDomainTool(bin, tools, {
		name: "mpm_scratchpad",
		description: `Intra-session volatile working memory for thoughts, partial conclusions, and working context that may not survive to the next session. Literal actions:
  flush — Overwrite the scratchpad for a session. Required params.session_id, params.thesis. Optional: params.supporting.
  read — Read scratchpad for a session. Required params.session_id.
  discard — Delete scratchpad without promoting. Required params.session_id.
  promote — Promote scratchpad to memory, then delete. Required params.session_id.`,
	});

	registerDomainTool(bin, tools, {
		name: "mpm_system",
		description: `Maintenance, audit, and diagnostics. Literal actions:
  gc_run — Lifecycle decay sweep. Optional: params.dry_run (default true), params.aggressive, params.max_age_hours (default 24).
  compact — Drain eligible raw memories into LESSON PROPOSALS in sequential batches of at most 50 (the LLM context safeguard); each batch is independently atomic. TRUST: the drain records its synthesis as a PENDING proposal, not a trusted lesson — the raw memories it reads are agent-writable and it is invoked only through the agent's own tool surface, so an operator must review the derivation. The operator promotes it with 'mpm lesson promote <id>'; until then it is invisible to every trusted read path. lessons_created is therefore always 0; read proposals_created and proposal_ids. force=false (default) RELIEVES pressure — the drain stops as soon as raw_count <= threshold and may leave eligible raw memories remaining. force=true DRAINS everything — the threshold gate is bypassed and the drain continues until the substrate is empty or the per-invocation cap is hit. force does NOT widen the 50-item per-batch limit. Optional params: force (default false), max_batches (default 8, hard cap 8, silently clamped) — a budget of SEMANTIC STAGES, not batches: a successful batch costs 1 stage, a refused batch costs 3 (the attempt plus up to two split children). Response envelope: success (false ONLY on mid-drain failure), batches_processed, raw_processed, lessons_created (always 0 — see TRUST above), proposals_created, raw_remaining, proposal_ids, stop_reason ("no_work" | "completed" | "threshold_reached" | "max_batches_reached" | "failure"), skipped_reason (set on no_work / threshold_reached only), and failed_batch + failure_reason on "failure". Inspect stop_reason (not success) to determine whether the substrate is fully drained.
  health_check — SQLite integrity + domain counts. No params.
  migrate — Import from markdown/JSON. Required params.confirm=true (boolean literal; only true authorizes this bulk write). Required params.from_path unless commit_batch or undo_batch is supplied. Optional: params.format, params.label, params.dry_run, params.commit, params.commit_batch, params.undo_batch.
  query_audit_log — Query anomaly ledger. Optional: params.level, params.component, params.days (default 7), params.limit (default 20).
  logs — Read-only unified diagnostic logs over fixed MPM sources (audit, watchdog, invocations, activation, gateway, coordination; local-only mirror/update metadata and fixed journal tails are CLI-only). Optional: params.source/params.sources, params.severity, params.since, params.until, params.session, params.limit (default 25, max 100), params.cursor. Results are redacted, bounded, newest-first with per-source statuses and an opaque cursor.
  list_clusters — List active audit clusters. No params.
  snooze_cluster — Temporarily hide a cluster. Required params.cluster_key, params.snooze_until. Optional: params.reason.
  resolve_cluster — Permanently dismiss a cluster. Required params.cluster_key. Optional: params.reason.
  annotate_cluster — Append forensic annotation. Required params.cluster_key, params.annotation. Optional: params.reason.
  unsnooze_cluster — Undo a cluster snooze. Required params.cluster_key. Optional: params.reason.
  critic_findings — The critic's recorded findings. Optional: params.limit (default 50).
  event_ingest — Ingest one host event. Required params.event (an object), params.schema_version.
  event_counters — The observable rejection/stored counters. No params.
  compaction_wake_status — Fixed-Omega read-only epistemic pressure gauge plus recent cron:epistemic-compaction wake inventory (full ids, age/staleness, durable disposition summary). No compaction, retirement or acknowledgement.
  compaction_wake_dispose — Fixed-Omega disposition of one exact cron:epistemic-compaction wake: stale (>24h) wakes retire without compacting; timely wakes run one bounded force=false drain (max_batches 1..8, default 5) with a durable replay-safe receipt. Required params.wake_id (wk-<32 hex>); optional params.max_batches.`,
	});

	// ---------- 3 Standalone Tools ----------------------------------------

	tools.mpm_retrieval_diagnose = tool({
		description:
			"Run a standard FTS search and return a per-node diagnostic breakdown: Base FTS Match score, Reuse Count, Last Retrieved timestamp, and Success Count. The retrieval ordering is identical to mpm_memory/query — it layers observability on top without altering ranking. Use when you want to understand WHY a result ranked where it did.",
		args: {
			query: tool.schema.string().describe("The FTS query string (same contract as mpm_memory query)."),
			limit: tool.schema.number().optional().describe("Max results to diagnose (default 10)."),
			collection: tool.schema.string().optional().describe("Optional collection filter (memories, lessons, decisions, theories, skills)."),
			scope: tool.schema.enum(["all", "local", "shared"]).optional().describe("Optional scope filter."),
			trace: tool.schema.boolean().optional().describe("When true, returns the 3-stage pipeline diagnostic."),
		},
		async execute(args, ctx) {
			const model = (ctx as { model?: Model }).model;
			const sessionID = (ctx as { sessionID?: string }).sessionID;
			const r = await callMpmWithProvenance(bin, "mpm_retrieval_diagnose", (args as Record<string, unknown>) ?? {}, { model, sessionID });
			if (!r.success) return formatFailure("mpm_retrieval_diagnose", r);
			return jsonToText(r.payload);
		},
	});

	tools.mpm_log_to_changelog = tool({
		description: "Self-report agent work as a changelog entry tied to a git commit SHA.",
		args: {
			fact: tool.schema.string().describe("The work performed to record."),
			commit_hash: tool.schema.string().describe("Git commit SHA to associate."),
			tags: tool.schema.union([tool.schema.string(), tool.schema.array(tool.schema.string())]).optional().describe("Tags as comma-separated string OR a JSON array of strings."),
		},
		async execute(args, ctx) {
			const model = (ctx as { model?: Model }).model;
			const sessionID = (ctx as { sessionID?: string }).sessionID;
			const r = await callMpmWithProvenance(bin, "mpm_log_to_changelog", (args as Record<string, unknown>) ?? {}, { model, sessionID });
			if (!r.success) return formatFailure("mpm_log_to_changelog", r);
			return jsonToText(r.payload);
		},
	});

	tools.mpm_request_review = tool({
		description:
			"Concurrent multi-component review. Fetch artifact bodies from memory ids in 'artifacts' and send the same prompt + artifact to every component in 'components'. Strategy must be 'parallel' (v0.1). Returns rendered Markdown with one section per component. Independent results: one component's failure does not abort the others.",
		args: {
			components: tool.schema.array(tool.schema.string()).describe("Substrate component names to review (e.g. ['memory','critic'])."),
			prompt: tool.schema.string().describe("The instruction sent to every component."),
			artifacts: tool.schema.array(tool.schema.string()).optional().describe("Optional memory ids to pass as pre-resolved text."),
			strategy: tool.schema.literal("parallel").optional().describe("Must be 'parallel' (v0.1)."),
			timeout_secs: tool.schema.number().optional().describe("Optional total timeout in seconds."),
		},
		async execute(args, ctx) {
			const model = (ctx as { model?: Model }).model;
			const sessionID = (ctx as { sessionID?: string }).sessionID;
			const r = await callMpmWithProvenance(bin, "mpm_request_review", (args as Record<string, unknown>) ?? {}, { model, sessionID });
			if (!r.success) return formatFailure("mpm_request_review", r);
			return jsonToText(r.payload);
		},
	});

	// ---------- Hooks: Wake context injection & Provenance ------------------

	/**
	 * Hook: experimental.chat.system.transform
	 * Injects MPM wake context into the system prompt at session start.
	 * This is the OpenCode equivalent of Claude Code's SessionStart hook
	 * that runs `mpm-wake.sh` to inject wake context.
	 *
	 * Only injects once per session (cached by sessionID).
	 */
	async function systemTransform(input: { sessionID?: string; model: Model }, output: { system: string[] }) {
		if (!input.sessionID) return;
		if (wakeContextCache.has(input.sessionID)) return;

		const context = await fetchWakeContext(bin);
		if (context) {
			wakeContextCache.set(input.sessionID, context);
			output.system.push(context);
		}
	}

	/**
	 * Hook: shell.env
	 * Sets MPM_PROVENANCE_* environment variables for shell commands.
	 * Mirrors the Claude Code integration's provenance env vars.
	 * This ensures that any mpm calls made via shell (e.g., user typing
	 * `mpm call ...` directly) have proper provenance tracking.
	 */
	async function shellEnv(input: { cwd: string; sessionID?: string; callID?: string }, output: { env: Record<string, string> }) {
		// We don't have model info here, but we can at least set the framework
		// and session ID. The model-specific vars are set in callMpmWithProvenance
		// for programmatic tool calls.
		const provenanceEnv = buildProvenanceEnv(undefined, input.sessionID);
		Object.assign(output.env, provenanceEnv);
		// Pin MPM_WORKSPACE so shell-spawned `mpm call ...` resolves to the
		// canonical workspace even when the agent runtime did not export
		// it. Audit M-1 (post-M3, 2026-08-31).
		output.env.MPM_WORKSPACE = output.env.MPM_WORKSPACE ?? withWorkspace().MPM_WORKSPACE;
	}

	return {
		tool: tools,
		"experimental.chat.system.transform": systemTransform,
		"shell.env": shellEnv,
	};
};

export default {
	id: "mpm-opencode",
	server: OpenCodeMpmPlugin,
} satisfies PluginModule;
