/**
 * mpm-opencode — OpenCode 2.x plugin wiring MPM's cognitive
 * substrate in as typed tools over MPM's registry transport.
 *
 * This is the compiled-payload implementation staged under the plugin
 * package (see server.js at the package root: OpenCode resolves a
 * directory plugin by a root-level `server.*` module and never consults
 * package.json main/exports).
 *
 * History:
 *   src/index.ts     — the OpenCode V1 implementation (`@opencode-ai/plugin`).
 *                      NOT loadable by OpenCode 2 regardless of registration;
 *                      kept as the historical reference for the tool surface.
 *   src/index.v2.ts  — this module: the 2026-10-16 port to the OpenCode 2
 *                      plugin API (`@opencode/plugin`), runtime-verified
 *                      against opencode v2.0.30.
 *
 * Architectural mapping (V1 -> V2):
 *   - async plugin fn returning hooks  ->  Plugin.define({ id, setup(ctx) })
 *   - `tool` hook map (tool() helper)  ->  ctx.tool.transform(editor => editor.add(...))
 *   - experimental.chat.system.transform -> ctx.session.hook("context") and
 *                                        event.system.push({type:"text",...})
 *   - shell.env                        ->  ctx.shell.hook("create.before")
 *   - execute(args, ctx) with ctx.model/ctx.sessionID
 *                                      ->  execute(input, context) with
 *                                          context.sessionID / context.signal
 *                                          (V2 does not surface `model` on the
 *                                          tool context; provenance therefore
 *                                          stamps framework + invocation +
 *                                          framework session id, no model id.)
 *
 * Transport surface unchanged from V1: the 13 Fat-RPC Domain Tools
 * ({action, params}) plus the 3 Standalone Tools. Each execute() spawns
 * `mpm call <tool> --payload '<json>'` and returns text content (fail-open
 * error envelope on transport failure).
 *
 * Boot-time health check: on plugin load we ping
 * `mpm call mpm_system --payload '{"action":"health_check","params":{}}'`
 * with a 2s timeout. On degraded result we console.warn the discovery audit
 * so the operator sees it on every restart. Per-call failures fail-open.
 */
import { spawn } from "node:child_process";
import { appendFileSync } from "node:fs";
import { Plugin } from "@opencode/plugin";
import { withWorkspace } from "./workspace.js";
import { resolveMpmBinary, DiscoveryAttempt } from "./resolve-mpm-binary.js";
import {
  createWakeContextInjector,
  extractWakeContextText,
} from "./wake-context.js";
import {
  resolveAdapterVersion,
  resolveProjectIdentity,
} from "./event-envelope.js";
import {
  createLifecycleObserver,
  createMpmSystemTransport,
  createUnconfiguredTransport,
  summariseSnapshot,
  type EventTransport,
  type LifecycleObserver,
} from "./event-subscriber.js";
import type { HostEvent } from "./event-mapper.js";

/**
 * JSON decoded from mpm's stdout. Deliberately `any`-shaped: mpm's payload
 * envelope is the substrate's own contract, validated downstream by the
 * caller's field checks (and the whole point of the fail-open envelope).
 */
type MpmPayload = Record<string, any>;

interface CallResult {
  success: boolean;
  payload: MpmPayload | null;
  raw: string;
  stderr: string;
  timedOut: boolean;
  spawnError: string | null;
}

interface CallOptions {
  timeoutMs?: number;
  env?: Record<string, string>;
}

// --------------------------------------------------------------------------
// MPM binary resolution
// --------------------------------------------------------------------------
const _discoveryAttempts: DiscoveryAttempt[] = [];
const RESOLVED_MPM_BINARY = resolveMpmBinary(process.env, undefined, _discoveryAttempts);

// --------------------------------------------------------------------------
// Subprocess adapter (unchanged from V1)
// --------------------------------------------------------------------------
const DEFAULT_TIMEOUT_MS = 30_000;
const HEALTH_CHECK_TIMEOUT_MS = 2_000;

function callMpm(
  bin: string,
  toolName: string,
  payload: unknown,
  opts: CallOptions = {},
): Promise<CallResult> {
  const timeoutMs = opts.timeoutMs ?? DEFAULT_TIMEOUT_MS;
  const json = JSON.stringify(payload);
  return new Promise((resolve) => {
    let stdout = "";
    let stderr = "";
    let timedOut = false;
    let settled = false;
    const finish = (r: CallResult) => {
      if (settled) return;
      settled = true;
      resolve(r);
    };
    let child;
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
    child.stdout?.on("data", (chunk) => (stdout += chunk.toString()));
    child.stderr?.on("data", (chunk) => (stderr += chunk.toString()));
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
      const success = !timedOut && parsed !== null && parsed.success !== false;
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

function parseLastJsonLine(s: string): MpmPayload | null {
  if (!s) return null;
  const lines = s.split("\n");
  for (let i = lines.length - 1; i >= 0; i--) {
    const t = lines[i].trim();
    if (t.startsWith("{") && t.endsWith("}")) {
      try {
        return JSON.parse(t) as MpmPayload;
      } catch {
        // keep scanning
      }
    }
  }
  return null;
}

function formatFailure(toolName: string, r: CallResult): string {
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
  const payload = r.payload;
  if (payload?.error) {
    return `${toolName} error: ${payload.error}`;
  }
  return `${toolName}: mpm call failed.`;
}

function jsonToText(payload: MpmPayload | null): string {
  if (payload === null || payload === undefined) return "(no payload)";
  const obj = payload;
  const text = JSON.stringify(obj, null, 2);
  return text.length > 8000 ? text.slice(0, 8000) + "\n…(truncated)" : text;
}

// --------------------------------------------------------------------------
// Wake context injection (OpenCode V2 equivalent of Claude Code SessionStart)
// --------------------------------------------------------------------------
// The substrate returns the prose body under the envelope's `content` key
// for `format: "system-prompt"`. Reading `context`/`text` therefore yielded
// "" for every real response — the extractor (src/wake-context.ts) fixes
// that and keeps the alternate string shapes working. See that module for
// the full defect record.
async function fetchWakeContext(bin: string, sessionID?: string): Promise<string> {
  // Session-attributed: the wake fetch is a real MPM tool call and must
  // carry the host's session identity, exactly like every other tool call
  // the plugin makes.  Without it the substrate records the row with
  // framework_session_id = NULL and the traffic cannot be attributed to
  // any conversation - measured on the live database, 5748 of 5754
  // read_wake_context rows carried no session id for exactly this reason.
  const r = await callMpmWithProvenance(
    bin,
    "mpm_context",
    { action: "read_wake_context", params: { format: "system-prompt" } },
    { sessionID, timeoutMs: 5_000 },
  );
  if (!r.success || r.payload === null) {
    return "";
  }
  return extractWakeContextText(r.payload);
}

// --------------------------------------------------------------------------
// Provenance env
// --------------------------------------------------------------------------
function buildProvenanceEnv(
  model: { id?: string } | undefined,
  sessionID: string | undefined,
): Record<string, string> {
  const env: Record<string, string> = {
    MPM_PROVENANCE_FRAMEWORK: "opencode",
  };
  if (model?.id) {
    env.MPM_PROVENANCE_MODEL = model.id;
  }
  if (sessionID) {
    // OpenCode's sessionID is the host's continuing conversation/session
    // identity, NOT an invocation-lineage ancestor. Stamp it as
    // MPM_PROVENANCE_FRAMEWORK_SESSION_ID.
    env.MPM_PROVENANCE_FRAMEWORK_SESSION_ID = sessionID;
  }
  env.MPM_PROVENANCE_INVOCATION_ID = `inv_${crypto.randomUUID()}`;
  return env;
}

function callMpmWithProvenance(
  bin: string,
  toolName: string,
  payload: unknown,
  opts: { model?: { id?: string }; sessionID?: string; timeoutMs?: number } = {},
): Promise<CallResult> {
  const { model, sessionID, timeoutMs } = opts;
  const provenanceEnv = buildProvenanceEnv(model, sessionID);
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

async function pingHealth(
  bin: string,
): Promise<{ ok: boolean; reason: string }> {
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
  const payload = r.payload;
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

function emitBootWarning(bin: string, reason: string): void {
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
// Lifecycle observer (P4) — subscription, mapping, bounded delivery
// --------------------------------------------------------------------------
//
// The host event stream is an AsyncIterable (measured on v2.1.4:
// `ctx.event.subscribe({signal})`). Subscription is best-effort and the
// stream is volatile, so this is observation only: it maps an explicit
// allowlist, buffers with a bound, and hands envelopes to a transport.
//
// Core ingestion is P5. `MPM_EVENT_INGEST` selects the transport:
//   unset / anything else -> unconfigured (counted, nothing delivered)
//   "mpm_system"          -> the provisional P5 client (degrades cleanly
//                            while the endpoint does not exist)
type HostContextForEvents = {
  app?: { version?: string };
  location?: {
    directory?: string;
    project?: { id?: string; directory?: string };
  };
  event?: {
    subscribe(options?: { signal?: AbortSignal }): AsyncIterable<unknown>;
  };
};

function resolveEventTransport(bin: string): EventTransport {
  const mode = (process.env.MPM_EVENT_INGEST ?? "").trim().toLowerCase();
  if (mode !== "mpm_system") {
    return createUnconfiguredTransport();
  }
  return createMpmSystemTransport({
    call: async (toolName, payload) => {
      const r = await callMpm(bin, toolName, payload, { timeoutMs: 5_000 });
      return { success: r.success, payload: r.payload };
    },
    retryDelayMs: 50,
  });
}

function startLifecycleObserver(bin: string, ctx: HostContextForEvents): LifecycleObserver | null {
  if ((process.env.MPM_EVENT_OBSERVABILITY ?? "").trim().toLowerCase() === "off") {
    return null;
  }
  const stream = ctx.event;
  if (!stream || typeof stream.subscribe !== "function") {
    // A host without the event surface yields no events and no placeholder
    // (contract §4). This is a capability absence, not an error.
    if ((process.env.MPM_EVENT_DEBUG_DUMP ?? "").trim() !== "") {
      try {
        appendFileSync(
          (process.env.MPM_EVENT_DEBUG_DUMP as string).trim(),
          JSON.stringify({ kind: "observer.init", has_event_stream: false }) + "\n",
        );
      } catch {
        /* diagnostic only */
      }
    }
    return null;
  }

  const app = ctx.app ?? {};
  const location = ctx.location ?? {};
  const projectDir = location.project?.directory ?? location.directory;
  // A13: the host's id is adopted only when a git remote confirms it.
  const identity = resolveProjectIdentity({
    projectDir,
    hostProjectId: location.project?.id ?? null,
  });
  if (identity.note) {
    console.warn(`mpm-opencode lifecycle: ${identity.note}`);
  }

  const observer = createLifecycleObserver({
    subscribe: ({ signal }) => stream.subscribe({ signal }) as AsyncIterable<HostEvent>,
    transport: resolveEventTransport(bin),
    mapping: {
      hostVersion:
        typeof app.version === "string" && app.version !== "" ? app.version : "unknown",
      adapterVersion: resolveAdapterVersion(),
      projectId: identity.project_id,
      projectIdSource: identity.project_id_source,
    },
    debugDumpPath: (process.env.MPM_EVENT_DEBUG_DUMP ?? "").trim() || undefined,
  });
  observer.start();
  if ((process.env.MPM_EVENT_DEBUG_DUMP ?? "").trim() !== "") {
    try {
      appendFileSync(
        (process.env.MPM_EVENT_DEBUG_DUMP as string).trim(),
        JSON.stringify({
          kind: "observer.init",
          has_event_stream: true,
          transport: resolveEventTransport(bin).mode,
          project_id: identity.project_id,
          project_id_source: identity.project_id_source,
          host_version: app.version ?? null,
        }) + "\n",
      );
    } catch {
      /* diagnostic only */
    }
  }
  return observer;
}

// --------------------------------------------------------------------------
// Domain Tool specs (13 unified Fat-RPC tools) + standalone tools
// Descriptions copied verbatim from the V1 plugin (src/index.ts) so the
// agent-visible contract is identical. Ported from the runtime-verified
// dist artifact; the compiled output of this file must stay behaviourally
// identical to that artifact.
// --------------------------------------------------------------------------
type DomainToolSpec = { name: string; description: string };
type StandaloneToolSpec = { name: string; description: string; input: MpmPayload };
type DomainToolInput = { action?: string; params?: MpmPayload };

const DOMAIN_TOOLS: DomainToolSpec[] = [
    {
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
    },
    {
        name: "mpm_theories",
        description: `Theory lifecycle. Literal actions:
  propose — Required params.hypothesis. Optional: params.validation_criteria, params.tags, params.dependencies, params.source_ids.
  resolve — Resolve a pending theory. Required params.id (alias params.theoryId), params.conclusion (free text — what the evidence showed) and params.status ("proven"|"disproven"; alias params.newStatus) — except on the arbitration branch, where params.winner_id (alias params.winnerId) selects the outcome instead.
  show — Fetch one theory by id. Required params.id.
  list — List theories. Optional: params.status ("pending"|"all"|"proven"|"disproven"|"resolved"; default "pending"), params.tags, params.limit (default 50).
  query — Search theories. Required params.query. Optional: params.limit (default 50).`,
    },
    {
        name: "mpm_decisions",
        description: `Decision recording and lifecycle. Literal actions:
  record — Record a decision. Required params.choice. Optional: params.context, params.rationale, params.outcome, params.tags, params.source_ids.
  supersede — Replace a decision, preserving the original's history. Required params.id (the decision being superseded) and params.choice (the replacement decision). Optional: params.context, params.rationale, params.outcome, params.tags, params.source_ids.
  invalidate — Retire a decision as invalid. Required params.id. Optional: params.reason.
  show — Fetch one decision by id. Required params.id.
  list — List decisions. Optional: params.status, params.tags, params.limit (default 50).
  query — Search decisions. Required params.query. Optional: params.limit (default 50).`,
    },
    {
        name: "mpm_lessons",
        description: `Lesson lifecycle. Literal actions:
  propose — Record a PENDING lesson proposal for operator review. Required params.fact. Optional: params.type ("warning"|"practice"|"insight"), params.tags. A proposal is NOT a trusted lesson: it stays out of lesson search, lesson list and the wake context until an operator runs 'mpm lesson promote <id>'. Creating a trusted lesson directly is operator-only and is refused on every agent surface.
  search — Search lessons by FTS5. Required params.query.
  list — List lessons. Optional: params.type.
  delete — Reversible soft-delete of a lesson. Required params.id (the alias lesson_id is also accepted).
  restore — Undo a soft-delete. Required params.id (the alias lesson_id is also accepted).`,
    },
    {
        name: "mpm_topics",
        description: `Topic clustering. Literal actions:
  create — Required params.name. Optional: params.description.
  search — Required params.query. Optional: params.limit (default 20).
  link — Link a memory to a topic. Required params.memory_id, params.topic_id. Optional: params.relevance (0-1).
  unlink — Unlink a memory from a topic. Required params.memory_id, params.topic_id.
  list — List topics. Optional: params.limit (default 20).
  show — Fetch one topic by id. Required params.id.`,
    },
    {
        name: "mpm_references",
        description: `Reference document management — a SEPARATE corpus from memories, so an empty memory search says nothing about it. Literal actions:
  add — Ingest ONE external document. Required EITHER params.filepath (a local .md/.txt/.html/.pdf/.epub) OR params.url (an http(s) page MPM fetches); supplying both is an error. Optional: params.title, params.tags, params.reason, params.chunk_size.
  import — Ingest a CORPUS. Required EITHER params.documents (inline list of {path|url, tags, reason, title, chunk_size}) OR params.manifest (a path to a JSON manifest). Optional: params.tags, params.reason, params.chunk_size.
  read — Read the ingested document itself. Required params.id. Read the source, not the search summary.
  search — Search ingested references by content. Required params.query. Optional: params.limit (default 20), params.offset, params.vector_weight.
  list — Enumerate the ingested corpus. Optional: params.limit (default 50), params.offset.
To record a URL for later WITHOUT fetching it, use mpm_evidence action=add with params.reference_url.`,
    },
    {
        name: "mpm_evidence",
        description: `Evidence management. Literal actions:
  add — Attach evidence to an artifact. Required params.artifact_id, params.type ("observation"|"test"|"reproduction"|"challenge"|"decision_outcome"|"external_reference"), params.source_group, params.created_by. Optional: params.artifact_type, params.notes, params.strength (-1..1), params.independence_factor.
  list — List evidence for an artifact. Required params.artifact_id AND params.artifact_type (the type selects the evidence row set; it is not optional).
  source_groups — Enumerate the accepted source_group vocabulary. No params.`,
    },
    {
        name: "mpm_confidence",
        description: `Confidence inspection and audit. Literal actions:
  show — Current confidence. Required params.artifact_id. Optional: params.artifact_type.
  recompute — Force recompute from evidence. Required params.artifact_id. Optional: params.artifact_type.
  explain — Factor breakdown + history trace. Required params.artifact_id. Optional: params.artifact_type.
  history — Confidence timeline. Required params.artifact_id. Optional: params.artifact_type, params.limit (default 50).
  changes — Change events (delta + trigger). Optional: params.artifact_id, params.artifact_type, params.since, params.since_seconds_ago, params.limit.
  trend — Linear fit over window. Required params.artifact_id. Optional: params.artifact_type, params.window_days (default 30).
  quality — Per-source quality stats. No params.`,
    },
    {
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
    },
    {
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
    },
    {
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
    },
    {
        name: "mpm_handoff",
        description: `Inter-session communication: write, read, and audit handoff records. Literal actions:
  write — Write a handoff for the next session. Required params.summary. Optional: params.session_id, params.state ("clean"|"crashed"|"interrupted"|"force_end"), params.commitments, params.open_questions. There is NO params.note: the write surface persists only summary, session_id, state, commitments and open_questions, and any other params key is accepted and SILENTLY DROPPED — so put the next actions in params.commitments and the blockers in params.open_questions.
  read — Read the LATEST handoff, or a specific one with params.handoff_id (alias params.id). Optional: params.unread (latest unread only), params.mark_read. There is no session_id filter on read.
  list — List handoffs. Optional: params.unread, params.limit (default 10). There is no session_id filter on list.
  shred — Hard-delete a handoff by params.handoff_id (aliases params.id or params.session_id). Cannot be undone.`,
    },
    {
        name: "mpm_scratchpad",
        description: `Intra-session volatile working memory for thoughts, partial conclusions, and working context that may not survive to the next session. Literal actions:
  flush — Overwrite the scratchpad for a session. Required params.session_id, params.thesis. Optional: params.supporting.
  read — Read scratchpad for a session. Required params.session_id.
  discard — Delete scratchpad without promoting. Required params.session_id.
  promote — Promote scratchpad to memory, then delete. Required params.session_id.`,
    },
    {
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
    },
];

const DOMAIN_INPUT_SCHEMA: MpmPayload = {
    type: "object",
    properties: {
        action: {
            type: "string",
            description: "Which operation to run on this domain. See the tool description for the valid actions.",
        },
        params: {
            type: "object",
            additionalProperties: true,
            description: "Free-form parameters for the chosen action. See the tool description for required/optional fields.",
        },
    },
    required: ["action"],
    additionalProperties: false,
};

const STANDALONE_TOOLS: StandaloneToolSpec[] = [
    {
        name: "mpm_retrieval_diagnose",
        description: "Run a standard FTS search and return a per-node diagnostic breakdown: Base FTS Match score, Reuse Count, Last Retrieved timestamp, and Success Count. The retrieval ordering is identical to mpm_memory/query — it layers observability on top without altering ranking. Use when you want to understand WHY a result ranked where it did.",
        input: {
            type: "object",
            properties: {
                query: { type: "string", description: "The FTS query string (same contract as mpm_memory query)." },
                limit: { type: "number", description: "Max results to diagnose (default 10)." },
                collection: { type: "string", description: "Optional collection filter (memories, lessons, decisions, theories, skills)." },
                scope: { type: "string", enum: ["all", "local", "shared"], description: "Optional scope filter." },
                trace: { type: "boolean", description: "When true, returns the 3-stage pipeline diagnostic." },
            },
            required: ["query"],
            additionalProperties: false,
        },
    },
    {
        name: "mpm_log_to_changelog",
        description: "Self-report agent work as a changelog entry tied to a git commit SHA.",
        input: {
            type: "object",
            properties: {
                fact: { type: "string", description: "The work performed to record." },
                commit_hash: { type: "string", description: "Git commit SHA to associate." },
                tags: {
                    anyOf: [
                        { type: "string", description: "Comma-separated tags" },
                        { type: "array", items: { type: "string" } },
                    ],
                    description: "Tags as comma-separated string OR a JSON array of strings.",
                },
            },
            required: ["fact", "commit_hash"],
            additionalProperties: false,
        },
    },
    {
        name: "mpm_request_review",
        description: "Concurrent multi-component review. Fetch artifact bodies from memory ids in 'artifacts' and send the same prompt + artifact to every component in 'components'. Strategy must be 'parallel' (v0.1). Returns rendered Markdown with one section per component. Independent results: one component's failure does not abort the others.",
        input: {
            type: "object",
            properties: {
                components: { type: "array", items: { type: "string" }, description: "Substrate component names to review (e.g. ['memory','critic'])." },
                prompt: { type: "string", description: "The instruction sent to every component." },
                artifacts: { type: "array", items: { type: "string" }, description: "Optional memory ids to pass as pre-resolved text." },
                strategy: { type: "string", enum: ["parallel"], description: "Must be 'parallel' (v0.1)." },
                timeout_secs: { type: "number", description: "Optional total timeout in seconds." },
            },
            required: ["components", "prompt"],
            additionalProperties: false,
        },
    },
];

// --------------------------------------------------------------------------
// Plugin entry (OpenCode 2 API)
// --------------------------------------------------------------------------
export default Plugin.define({
    id: "mpm-opencode",
    async setup(ctx) {
        const bin = RESOLVED_MPM_BINARY;
        console.warn(`mpm-opencode (V2 port) loading; mpm binary: ${bin}`);

        // Boot-time health check (same semantics as V1).
        const health = await pingHealth(bin);
        if (!health.ok) {
            emitBootWarning(bin, health.reason);
        }

        // DB path invariant (2026-08-13 hardening, ported from V1).
        const requiredDbPath = process.env.MPM_REQUIRED_DB_PATH;
        if (requiredDbPath && requiredDbPath.length > 0) {
            const r = await callMpm(bin, "mpm_system", { action: "health_check", params: {} }, { timeoutMs: HEALTH_CHECK_TIMEOUT_MS });
            const payload = r.payload ?? {};
            const live = payload.db_path;
            if (!live) {
                emitBootWarning(bin, "MPM_REQUIRED_DB_PATH is set but health_check did not surface db_path. The mpm server is too old to be gated.");
                throw new Error("mpm-opencode: db_path invariant — health_check missing db_path");
            }
            if (live !== requiredDbPath) {
                emitBootWarning(bin, `refusing to boot — DB path invariant violated.\n` +
                    `  expected: ${requiredDbPath}\n` +
                    `  actual:   ${live}\n` +
                    `This usually means two mpm installs on the same host, or a stale scratch db.\n` +
                    `Run \`mpm status\` to see which workspace is current.`);
                throw new Error("mpm-opencode: db_path invariant violated");
            }
            console.warn(`mpm-opencode: db_path invariant satisfied (${live})`);
        }

        // ----- Tools: 13 Fat-RPC domain tools + 3 standalones ----------------
        await ctx.tool.transform((editor) => {
            for (const spec of DOMAIN_TOOLS) {
                editor.add({
                    name: spec.name,
                    description: spec.description,
                    input: DOMAIN_INPUT_SCHEMA,
                    async execute(input, toolCtx) {
                        const args = (input ?? {}) as DomainToolInput;
                        const { action, params: body } = args;
                        const r = await callMpmWithProvenance(bin, spec.name, { action, params: body ?? {} }, { sessionID: toolCtx?.sessionID });
                        if (!r.success) {
                            return { content: formatFailure(spec.name, r) };
                        }
                        return { content: jsonToText(r.payload) };
                    },
                });
            }
            for (const spec of STANDALONE_TOOLS) {
                editor.add({
                    name: spec.name,
                    description: spec.description,
                    input: spec.input,
                    async execute(input, toolCtx) {
                        const args = (input ?? {}) as MpmPayload;
                        const r = await callMpmWithProvenance(bin, spec.name, args, { sessionID: toolCtx?.sessionID, timeoutMs: spec.name === "mpm_request_review" ? 120_000 : undefined });
                        if (!r.success) {
                            return { content: formatFailure(spec.name, r) };
                        }
                        return { content: jsonToText(r.payload) };
                    },
                });
            }
        });

        // ----- Hook: wake context delivery ----------------------------------
        // V1: experimental.chat.system.transform. The context hook runs for
        // EVERY model request, and the host rebuilds the system array. The
        // injector therefore RETRIEVES the wake snapshot once per session and
        // DELIVERS that cached text into every rebuilt array (once per array).
        //
        // The rules (skip-without-session, per-session fetch dedup, bounded
        // retries, duplicate suppression, process-local cache lifetime) live
        // in src/wake-context.ts so they are testable without loading the host
        // module. A cache hit is NOT a delivery: the hook still pushes into
        // the array the host handed it.
        const wakeContext = createWakeContextInjector({
            fetch: (sessionID?: string) => fetchWakeContext(bin, sessionID),
        });
        await ctx.session.hook("context", async (event) => {
            await wakeContext.inject(event.sessionID, event.system);
        });

        // ----- Hook: shell provenance ---------------------------------------
        // V1: shell.env. The V2 ShellCreateBefore event carries no sessionID,
        // so we stamp the framework + invocation + MPM_WORKSPACE pin; the
        // session-id stamping happens on programmatic tool calls.
        await ctx.shell.hook("create.before", (event) => {
            const provenance = buildProvenanceEnv(undefined, undefined);
            for (const [key, value] of Object.entries(provenance)) {
                event.env[key] = value;
            }
        });

        // ----- Lifecycle events (P4) ----------------------------------------
        // Observes host session/tool/compaction events through the measured
        // AsyncIterable stream, maps an explicit allowlist, and buffers with a
        // bound. Emits nothing to storage: core ingestion is P5.
        const lifecycle = startLifecycleObserver(bin, ctx as unknown as HostContextForEvents);

        return () => {
            // cleanup: drop per-session wake cache (session store is process-local)
            wakeContext.clear();
            if (lifecycle) {
                // Bounded, best-effort flush. The host's cleanup contract is
                // a SYNCHRONOUS `() => void`, so nothing here can be awaited:
                // the process may exit before the flush completes, and the
                // summary line is diagnostic, not a receipt.
                //
                // What DOES survive an exit is the teardown reading the
                // observer writes synchronously inside `stop()`: it carries
                // the instantaneous `queued`/`in_flight` state alongside the
                // cumulative counters, so a reader can tell an in-flight
                // delivery from a lost one.
                void lifecycle
                    .stop({ timeoutMs: 750 })
                    .then((s) => console.warn(summariseSnapshot(s)))
                    .catch(() => undefined);
            }
        };
    },
});
