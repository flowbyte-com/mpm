# MPM Technical Specification

> **License:** [AGPL-3.0](../LICENSE) — copyleft with network-use clause. See [LICENSE](../LICENSE) for the full text.

> **Looking to install?** See [`agent_installation/INSTALL.md`](../agent_installation/INSTALL.md) for the supported agent hosts (OpenCode and Claude Code) or jump to [§5 Quick Start](#5-quick-start) for MPM-only install.

MPM is an observable substrate for long-lived autonomous systems. Persistent memory is just one capability. Work, provenance, decisions, theories, and execution telemetry are all governed by the same self-observing foundation. The substrate is closed under observation: every operation on MPM is itself observable through MPM's own tools.

Traditional memory systems answer one question:

> *What does the agent remember?*

MPM answers four:

* What does the agent know?
* What is it trying to accomplish?
* Who/what produced this?
* What actually happened?

Those questions lead to a different architecture.

Instead of storing conversations, MPM stores reasoning.

Instead of assigning arbitrary confidence scores, confidence is derived from evidence.

Instead of rewriting memories, beliefs evolve while history remains intact.

One persistent cognitive substrate. One SQLite database. Five cooperating binaries. No vector database. No distributed infrastructure. No web UI.

`mpm` runs continuously in the background: a hardened SQLite data plane, an autonomous 03:00 UTC diagnostic critic, and an MCP server (`mpm-mcp`) for machine-to-machine integration. Three surfaces share one substrate: the human-facing CLI (`mpm <verb>` cognitive vocabulary), the agent-facing JSON-RPC (`mpm call <tool>`), and the MCP server (`mpm-mcp`) for AI agents. A fourth sibling — `mpm-telemetry` — records raw LLM invocation economics into its own `telemetry.db` without touching the MPM substrate. See [§6.6](#66-telemetry-sidecar-mpm-telemetry).

MPM models reasoning processes — belief formation, evidence weighting, theory tracking, self-correction. It does not claim to reproduce human cognition. "Cognitive" describes *what kind of object is being persisted*, not a claim about machine minds.

> **MPM is not designed to maximize recall. It is designed to preserve intellectual progress.**

---

## Reading Guide

This is one document. It is long because MPM covers ground. Read by audience:

| If you are… | Read first | Then |
|---|---|---|
| **A curious reader** evaluating MPM | §1 — §3 | §6 (skim) |
| **A new operator** wiring MPM into an agent | §1, §5 (Quick Start) | §8 (CLI), §9 (Runtime) |
| **A contributor** reading code or writing patches | §1 — §7 | Appendices A, B, C, F |
| **An agent author** integrating via MCP or `mpm call` | §5, §6.4 (MCP), §6.5 (Shared Epistemology) | §8 (CLI parity table) |
| **Future me** returning after months away | §3 (axioms), §10 (reliability) | Appendix C (enforcement patterns) |
| **An operator on call** chasing a stuck queue or a broken skill | §9 (Runtime), §10 (Reliability) | Appendix D (cascades), Appendix E (capabilities) |

Every section is self-contained enough to read in isolation. This document is the whole contract — the architecture, the operator reference, and the implementation specifications are all here. Nothing in it defers to a document you have to go and find.

### Table of Contents

1. [What is MPM?](#1-what-is-mpm)
2. [Why this isn't a memory system](#2-why-this-isnt-a-memory-system)
3. [The Cognitive Model](#3-the-cognitive-model)
4. [Belief Lifecycle](#4-belief-lifecycle)
5. [Quick Start](#5-quick-start)
6. [System Architecture](#6-system-architecture)
   - 6.1 [Core vs Runtime](#61-core-vs-runtime)
   - 6.2 [Confidence Engine](#62-confidence-engine)
   - 6.3 [Retrieval Architecture](#63-retrieval-architecture)
   - 6.4 [MCP Integration](#64-mcp-integration)
   - 6.5 [Multi-Agent Shared Epistemology (Layers 0–4)](#65-multi-agent-shared-epistemology-layers-04)
   - 6.6 [Telemetry Sidecar (mpm-telemetry)](#66-telemetry-sidecar-mpm-telemetry)
   - 6.7 [Epistemic Compaction](#67-epistemic-compaction)
   - 6.8 [Skill Package Storage (P1 — storage only)](#68-skill-package-storage-p1--storage-only)
   - 6.9 [Project-Scoped Continuity Storage (Stage 1 — storage only)](#69-project-scoped-continuity-storage-stage-1--storage-only)
   - 6.10 [Skill Package Import (P4 — directory import and the export loss marker)](#610-skill-package-import-p4--directory-import-and-the-export-loss-marker)
   - 6.11 [Skill Package Archive Import (P5 — the `.skill` ZIP adapter)](#611-skill-package-archive-import-p5--the-skill-zip-adapter)
   - 6.12 [Skill Package Retrieval (P6 — the read-only retrieval and verification API)](#612-skill-package-retrieval-p6--the-read-only-retrieval-and-verification-api)
   - 6.13 [Skill Package Export (P7 — the deterministic `.skill` writer and the complete skills export)](#613-skill-package-export-p7--the-deterministic-skill-writer-and-the-complete-skills-export)
   - 6.14 [Durable Assignment Storage (Continuity 001, PR 1 — storage only)](#614-durable-assignment-storage-continuity-001-pr-1--storage-only)
   - 6.18 [Pigeonholes (durable, project-scoped addressed correspondence)](#618-pigeonholes-durable-project-scoped-addressed-correspondence)
   - 6.19 [Agent Orientation (persistent, framework-neutral)](#619-agent-orientation-persistent-framework-neutral)
   - 6.20 [Workspace-derived project addressing](#620-workspace-derived-project-addressing)
   - 6.21 [Gateway consolidation (issue #315)](#621-gateway-consolidation-issue-315)
   - 6.22 [Bounded Omega remote activation (issue #317)](#622-bounded-omega-remote-activation-issue-317)
   - 6.24 [Local-only mpm bash runner and bounded history (issue #325)](#624-local-only-mpm-bash-runner-and-bounded-history-issue-325)
   - 6.25 [Restricted remote Bash for fixed Omega/project through gateway (issue #327)](#625-restricted-remote-bash-for-fixed-omegaproject-through-gateway-issue-327)
   - 6.26 [Omega durable working-context continuity (issue #336)](#626-omega-durable-working-context-continuity-issue-336)
   - 6.27 [Fixed-Omega remote epistemic-compaction wake disposition (issue #347)](#627-fixed-omega-remote-epistemic-compaction-wake-disposition-issue-347)
   - 6.28 [Unified read-only diagnostic logs (issue #381)](#628-unified-read-only-diagnostic-logs-issue-381)
7. [Core Stability](#7-core-stability)
8. [CLI Reference](#8-cli-reference)
9. [Runtime Services](#9-runtime-services)
10. [Reliability](#10-reliability)
11. [Glossary](#11-glossary)
- [Appendix A: Shared Epistemology Implementation](#appendix-a-shared-epistemology-implementation)
- [Appendix B: Arc 2 (Active Dissemination) Implementation](#appendix-b-arc-2-active-dissemination-implementation)
- [Appendix C: Enforcement Patterns](#appendix-c-enforcement-patterns)
- [Appendix D: Epistemic Cascades — Operator Reference](#appendix-d-epistemic-cascades--operator-reference)
- [Appendix E: Capability Lifecycle — Specification](#appendix-e-capability-lifecycle--specification)
- [Appendix F: CLI & Command Architecture](#appendix-f-cli--command-architecture)
- [Community & Security](#community--security)
- [License](#license)

---

## 1. What is MPM?

MPM is a unified substrate deployed as a primary CLI (`mpm`) with companion daemon binaries (`mpm-mcp`, `mpm-scheduler`, `mpm-critic`, `mpm-telemetry`) — everything stored in one SQLite database with FTS5 full-text search. The persistent cognitive substrate is a single SQLite file; no separate vector database, no distributed infrastructure, no remote SaaS service is required. Semantic embeddings can be delegated to a locally running **Ollama** inference provider (the default model is `nomic-embed-text`); Ollama performs inference, it is not the MPM persistence layer.

It is the reasoning layer for AI agents. It tracks not just *what* the agent knows, but *why* it decided to act, *how* it chose to act, and *what it believes but hasn't proven yet*.

### What MPM is not

MPM is not a workflow engine, an orchestration framework, a planning system, an agent runtime, a distributed database, or an infinitely extensible plugin framework. Those things may be built *on top of* MPM. They are not part of MPM.

This is the project's most important self-defense against feature creep. The regret log (see §7) is the empirical record of pressure to absorb adjacent problems; the non-goals are the standing answer. **The discipline must survive success** — the temptation to make MPM absorb an adjacent problem only grows as more people use it.

At the implementation level, the exclusions are concrete:

- **Not an HTTP server.** No request/response REST surface; machine integration is stdio-only via `mpm-mcp`. The CLI is for operators, not for serving web traffic.
- **Not generic storage.** Built for AI agent cognition: weighted recall, decay, epistemology, proactive hints.
- **Three surfaces, one substrate.** The CLI is the human-facing cognitive interface (`mpm remember`, `mpm learn`, `mpm decide`, ...); `mpm call` and MCP are the agent-facing tool surfaces. All map to the same `internal/core/tools` registry.
- **Not a vector database.** A SQLite-native ANN index handles semantic recall. No Pinecone, no Qdrant, no MPM-managed embeddings service (a locally running Ollama instance may be used as the embedding inference provider — see §6.3).
- **Not a knowledge graph.** Relationships are first-class artifacts (decisions, theories, evidence, lessons), not edges in a graph store.

---

## 2. Why this isn't a memory system

Most AI memory systems focus on retrieval. An agent stores information, retrieves information, and continues operating. The problem is that real cognition involves more than facts.

Consider a software engineering agent:

- **Fact:** WordPress strips inline style tags.
- **Decision:** Store widget CSS in `wp_options`.
- **Hypothesis:** The CLI parser fails when `--json` appears before positional arguments.
- **Evidence:** Unit tests confirm the parser bug.
- **Conclusion:** Flag ordering caused the issue.

Most memory systems flatten these into generic notes. Months later the agent remembers the conclusion but not the reasoning. The result: repeated investigations, reopened decisions, contradictory conclusions, lost institutional knowledge.

### The distinction

| Capability | Traditional Memory | MPM |
|---|---|---|
| Fact Storage | ✓ | ✓ |
| Long-Term Recall | ✓ | ✓ |
| Semantic Search | ✓ | ✓ |
| Decision Tracking | ✗ | ✓ |
| Hypothesis Management | ✗ | ✓ |
| Evidence Chains | ✗ | ✓ |
| Knowledge Challenges | ✗ | ✓ |
| Reasoning Persistence | ✗ | ✓ |

MPM does not merely remember *what* was decided. It preserves the reasoning that produced the decision — the alternatives considered, the evidence weighed, the hypotheses pending, the challenges raised and resolved.

That distinction transforms memory from passive storage into persistent reasoning.

The goal is not simply remembering information. **The goal is preserving intellectual progress.**

The reasoning behind that goal — why continuity of accumulated knowledge is a
different thing from continuity of a mind, and what follows from it — is stated
in [`PRINCIPLE-OF-INHERITED-INTELLIGENCE.md`](./PRINCIPLE-OF-INHERITED-INTELLIGENCE.md).
That document is the project's standing intellectual commitment; this section
is the product behaviour it licenses.

---

## 3. The Cognitive Model

Every persistent object inside MPM exists because it answers a different cognitive question.

### 3.1 The Artifacts

| Artifact | Purpose |
|---|---|
| Memory | Something observed or learned |
| Decision | A choice and its rationale |
| Theory | A testable hypothesis |
| Work | A tracked unit of work with immutable event history |
| Reference | External material for the agent to consult |
| Lesson | Reusable knowledge |
| Skill | A reusable procedure ("how to act") |
| Evidence | Information supporting or challenging another artifact |

The distinction matters.

The artifacts interlock through **provenance edges** (`source_ids`, `trigger_evidence_id`). When a load-bearing artifact is invalidated, **epistemic cascades** (§4.8) propagate the invalidation to every downstream decision or theory that depended on it — surfacing a pending theory for each one rather than silently rewriting the artifact.

A decision is not a memory.

A theory is not a lesson.

Evidence is not a conclusion.

Each has its own lifecycle.

#### Memory

General facts, observations, and synthesized insights.

> Germany leads Group E with +6 goal differential.

Memories are weighted, searchable, reinforced, challenged, and eventually archived.

#### Decision

Choices captured together with context and rationale.

```
CONTEXT: Need CSS injection that survives wp_kses filtering.
CHOICE: Store widget CSS in wp_options.
RATIONALE: WordPress strips inline style tags.
```

This allows agents to reconstruct previous reasoning instead of re-evaluating the same problems repeatedly.

#### Theory

Hypotheses that have not yet been proven.

```
HYPOTHESIS: Flag ordering causes parser failure.
VALIDATION: Run parser tests with positional-first and flag-first inputs.
STATUS: pending
```

Theories create a structured workflow for experimentation and debugging.

#### Work

A tracked unit of work with an immutable event-sourced history. Every state change is recorded as an append-only event; the current state (`status`, `completed_at`, `updated_at`) is derived at read time via `RecomputeWorkProjection`.

```
mpm call mpm_work --payload '{"action":"create","params":{"title":"Fix the parser bug","note":"Suspect flag ordering in cli.go"}}'
mpm call mpm_work --payload '{"action":"complete","params":{"work_id":"<id>"}}'
mpm call mpm_work --payload '{"action":"history","params":{"work_id":"<id>"}}'
mpm call mpm_work --payload '{"action":"note","params":{"work_id":"<id>","note":"Confirmed: --json before positional causes parse failure"}}'
mpm call mpm_work --payload '{"action":"reopen","params":{"work_id":"<id>"}}'
mpm call mpm_work --payload '{"action":"archive","params":{"work_id":"<id>"}}'
mpm call mpm_work --payload '{"action":"unarchive","params":{"work_id":"<id>"}}'
```

The same surface over the CLI:

```
mpm work item archive   <work_id> [--note <text>]
mpm work item unarchive <work_id> [--note <text>]
mpm work item list [--status <s>] [--visibility <v>] [--limit <n>]
mpm work item purge <work_id> --reason-code <enum> [--note <text>] [--backup <path>] [--force]
```

`purge` is **CLI-only**. It is deliberately absent from the `mpm_work` and `mpm_system` MCP surfaces, because both are agent-reachable and an agent-reachable irreversible delete is a different tool with a different risk profile — the same reasoning that keeps destructive modes on `mpm gc` rather than in an MCP handler.

New agents should use `complete`, `cancel`, and `reopen` directly. The v1 `update` action with `status` param is preserved for backward compatibility but maps to the appropriate event type internally.

**Archive lifecycle.** Archiving removes a finished item from the operational surfaces without deleting anything. It is a visibility operation, expressed as a projection of two new ledger events (`archived`, `unarchived`) into `works.archived_at`; `NULL` means active. Archiving is **terminal-only** — `archive` refuses work whose `status` is still `open`, because an open commitment is a live obligation an agent is still acting on. A second `archive` is a no-op success that reports `already_archived` rather than an error or a duplicate event. `unarchive` restores visibility and nothing else: it never reopens work, so a `cancelled` item unarchived stays `cancelled` and never becomes `open`. Unarchiving a non-archived item is an error. Neither operation touches `verification`.

**Phase 2 verification model.** The `complete` action emits `WorkEventTypeClaimedComplete` — an event recording that an agent *claimed* completion, not that the work is verified. Verification is derived separately via `DeriveWorkVerification`, which aggregates evidence rows (git observations, test results, file artifacts, manual review) into one of four epistemic states:

| State | Meaning |
|-------|---------|
| `unverified` | No evidence collected (default) |
| `partial` | Audit evidence present (e.g. git commit) but no outcome evidence |
| `verified` | Outcome evidence confirms the claimed completion |
| `contradicted` | Evidence contradicts the claim |

`claimed_complete` changes the work's `status` to `done`; it does not change `verification`. The `evidence_observed` event type records that evidence was attached. The `status` column and the `verification` column are orthogonal — `status=done, verification=unverified` is a valid, expected state immediately after `complete` is called with no evidence yet attached.

**Status and visibility are separate filters.** `status` is the lifecycle axis (`open` / `done` / `cancelled` / `all`); `visibility` is the operational axis (`active` / `archived` / `all`, default `active`). Neither is derived from the other: an archived item still has whatever `status` it had, and a `done` item can be active or archived. Both compose on every listing, so the four meaningful combinations are all reachable — `status=done, visibility=archived` is "finished and filed away", and `--status all --visibility all` is the complete set.

All seven default operational surfaces exclude archived work: `mpm wake` open works, `mpm wake` completed refs, `mpm work` list, `mpm context` focus, contextual candidates, session work references, and the `ListWorks` / `ListAllWorks` core queries. Explicit by-id access is unchanged and deliberately *not* visibility-filtered — `show`, `history`, and `get` still resolve an archived item, because archive hides an item from the operational view, it does not make it unretrievable. The `mpm_work` list envelope echoes both filters it applied, so an empty result is distinguishable from a filtered one.

**Purge is logical deletion, not erasure.** `mpm work item purge` removes a work item from the active substrate. It is the administrative counterpart to `archive`: archive hides a live record, purge removes the record and its ledger. It is *not* a secure-deletion facility, and **MPM has no secure-erasure capability in v1.** Purge is logical removal at the SQLite layer, and it makes no guarantee about the bytes that may remain in `mpm.db` pages, the WAL, a rollback journal, pre-existing backups (`backups/critic-pre/` rotates at 7, so a snapshot taken before the purge retains the content until it rotates out), `mpm backup` dumps, filesystem snapshots, or content already transcribed into a handoff summary, a memory body, or the operator's own note. Every purge report — dry run and forced alike — prints that residual-exposure list rather than leaving it to the help text. There is deliberately no `privacy` reason code: v1 has no privacy-grade or forensic use case, and advertising one would promise a guarantee MPM cannot keep.

| Aspect | Behaviour |
|--------|-----------|
| Default | Dry run. Without `--force` nothing is written; the report states what a forced run would remove. |
| `--reason-code` | Required, on dry runs and forced runs alike, and constrained by a CHECK to `test_debris` \| `accidental` \| `corrupted` \| `migration_cleanup` \| `administrative` \| `other`. There is no free-text `--reason` — that name belongs to `resolve-contradiction` and carries a different meaning. |
| Preflight | Structural references only: a memory's `dependencies` array, `epistemic_provenance` rows **citing** the item, foreign `evidence` rows, and pending `epistemic_cascade_outbox` entries. Prose mentions of the id are not references. Any referrer refuses the purge and is enumerated by kind and id. |
| Citation direction | `epistemic_provenance.source_id` is the artifact being relied on; `downstream_id` is the artifact doing the relying. A row with `source_id = work` is an inbound reference and **refuses** the purge; a row with `downstream_id = work` is a citation the work itself made, is work-owned, and is **deleted with the work**. Only the inbound direction blocks. |
| Cascade | None. There is no `--cascade` flag and no code path rewrites a referring record. A refused purge changes nothing. |
| Transaction | One. Referrers are re-checked inside the transaction, `works` deletion is asserted to affect exactly one row, and success is confirmed by post-write read-back. |
| Audit | `work_purge_audit` records the work id, timestamp, reason code, operator, delete counts, and the operator's `--note`. No field is populated from the work artifact; the note is independent input and survives the purge. |
| `--backup <path>` | Explicit and opt-in; purge creates no backup of its own. The dump is written *before* the delete and only for a purge that will actually run, so a refused purge does not leave a copy of the content behind. It contains the material being purged, and the output says so. |

`tool_invocations` and the system audit history are left intact: the record of the purge is not part of what the purge removes.

#### Reference

External material ingested for the agent to consult — documentation, specs, articles, code. Reference artifacts are distinct from Memory: Memory is what the agent synthesises internally; Reference is what the agent can look up. References are ingested from a local file path, stored with their section markers and ingestion timestamp, and searchable via the same FTS5 index as memories. Identity is canonical: one source is one document regardless of the path spelling used to name it (§7.6). References are ingested from a local path or an http(s) URL; URL retrieval is a guarded fetch (SSRF-boundary checks, bounded size/time/redirects, no credential forwarding) documented in §7.6. When an ingested document needs a durable pointer back to where it came from, the reference row itself carries `source_url` / `requested_url`, and an `evidence` row can additionally carry a `reference_url` (§4.2).

#### Lesson

Reusable knowledge that survives across tasks — best practices, warnings, patterns, and insights.

#### Skill

Procedural memory: "how to act." A skill is a markdown document with YAML frontmatter (name, version, when_to_use, domain, constraints, steps) describing a procedure the agent can run. Skills live in `collection='skills'`, are scanned by the secret/poison scanner on every write, and are surfaced via three discovery tiers (list, read, mpm_context action=proactive_recall_hint). New and revised procedures can be evaluated through the **Skills Workshop** before publication; see §9 for the full authoring and discovery surface.

**Multi-file skill packages.** The storage for a multi-file package — an entrypoint plus references, scripts and assets — is specified in [§6.8](#68-skill-package-storage-p1--storage-only). The **directory importer** and the export loss marker are specified in [§6.10](#610-skill-package-import-p4--directory-import-and-the-export-loss-marker). The **archive importer** is specified in [§6.11](#611-skill-package-archive-import-p5--the-skill-zip-adapter). A package can now be imported from a directory and stored atomically; the read API and its CLI/MCP surface are specified in [§6.12](#612-skill-package-retrieval-p6--the-read-only-retrieval-and-verification-api); the **deterministic `.skill` export** and the **complete skills export** are specified in [§6.13](#613-skill-package-export-p7--the-deterministic-skill-writer-and-the-complete-skills-export), so a package's bytes can now leave the substrate as a deterministic archive and re-enter as the same package. The read-only **agent-facing package surface** (`files`, `read_file`, `verify`) and the CLI commands over it are specified in §6.12 (stage P8); import remains operator-only, and a skill saved the ordinary way is unaffected.

#### Evidence

Information that supports or challenges another artifact. Evidence is the substrate from which confidence is derived, never an artifact-level assertion of truth.

**Calling-framework provenance.** When a non-MPM caller (an MCP host such as OpenCode, or a custom agent) invokes `mpm call`, MPM reads the following environment variables to record the calling framework's identity in its audit trail:

| Env var | Purpose | Default |
|---------|---------|---------|
| `MPM_PROVENANCE_FRAMEWORK` | Caller identity | `mpm-cli` |
| `MPM_PROVENANCE_MODEL` | Model name | _(empty)_ |
| `MPM_PROVENANCE_INVOCATION_ID` | This invocation's unique ID | _(auto-generated)_ |
| `MPM_PROVENANCE_PARENT_INVOCATION_ID` | Parent invocation for agent-of-agent tracing | _(empty)_ |

These populate `tool_invocations.framework_name` and `artifact_provenance.model_name`. Provenance records *how an artifact was created* — it does not assert that the artifact is correct or true.

### 3.2 Design Principles

MPM follows a small number of architectural rules. These are stated once here. The rest of the document references them; it does not re-explain them.

1. **History is immutable.** A memory records what was believed. The original artifact is never rewritten.
2. **Interpretation is mutable.** Confidence changes. Evidence accumulates. The original artifact does not.
3. **Truth is external.** Reality determines truth. MPM only maintains its current estimate.
4. **Reasoning is persistent.** Decisions, theories, and evidence are first-class objects — the same permanence as facts.
5. **The contract is stable; the implementation is not.** Formulas, storage, and algorithms may change. The properties, the guarantees, the semantics — these are what matter. The implementation can change; the meaning survives.
6. **Simplicity beats infrastructure.** SQLite provides persistence, transactions, FTS5, JSON, WAL, and indexing. Adding another service is a last resort, not a default.
7. **Keep it boring.** Boring infrastructure is reliable infrastructure. The interesting problems in MPM live in the cognitive model, not in the deployment surface.
8. **Minimize moving parts.** Every component added is a component that must be reasoned about, debugged, secured, and explained. We earn each new piece through usage evidence, not architectural enthusiasm.
9. **Sympathy for unknown unknowns.** We do not know what MPM will be used for in three years. The architecture favors reversible, conservative choices over clever, brittle ones.

### 3.3 Confidence

Confidence is not user input.

Confidence is derived.

```
confidence
  = initial(type)
  + supporting evidence
  − contradicting evidence
  − decay(time)

bounded to [0, 1]
```

The exact formula may change. The properties do not: more positive evidence never decreases confidence; decay never increases it. The formula is a tool for satisfying the properties; the properties are what the system means by "belief."

For the deeper mechanics (atomic recompute, evidence registry, trigger wiring, source-of-truth/cache split), see §6.2 and **Appendix C** (Enforcement Patterns).

> **Implementation note:** The properties are enforced by property tests in `internal/core/confidence_test.go`. The tests describe what the formula means, not what it currently is. The implementation can change; the meaning survives.

### 3.4 Reframe, not rename

MPM (Managed Persistent Memory) — a memory aid, not a memory store. The on-disk tables (`memories`, `topics`, `lessons`) keep their historical names for schema stability: renaming them would be a destructive migration across every existing database.

Where the choice is open, prefer:

- "Cognitive artifact" or "reasoning record" over "memory"
- "Belief" over "stored fact" when the artifact has confidence
- "Epistemology" over "knowledge management" when the lifecycle matters
- "Substrate" over "database" when the system is the point

### 3.5 What MPM maintains

MPM maintains two classes of durable state around an agent.

**Persistent agent state** — what the agent carries between sessions:

| Dimension | Question it answers |
|---|---|
| **Memory** | What does the agent know? |
| **Work** | What is it trying to accomplish? |
| **Reference** | What should it consult? |
| **Persona / Mode** | How should the agent behave? |
| **Directives** | What rules or instructions govern its behaviour? |

**Execution record** — what MPM observes about what happened:

| Dimension | Question it answers |
|---|---|
| **Provenance** | Who or what produced this? |
| **Evidence** | What actually happened? |

The distinction between the five state primitives matters:

- **Memory** is what the agent synthesises internally.
- **Reference** is external material ingested for consultation — distinct from Memory.
- **Persona** describes *how* the agent should present or conduct itself.
- **Mode** describes *the operating context or behavioural regime*.
- **Directive** expresses *an explicit constraint, instruction, or rule the agent should follow*.

For example:

```
Persona:   careful investigator
Mode:       debugging
Directive:  never modify production data
Reference:  database migration specification
Work:       investigate migration failure
Memory:     previous migration failures
```

Provenance and Evidence are not state the agent controls — they are the substrate's own observation of execution. Together they give MPM a causal chain from instruction through execution to observable outcome:

```
Directive
    ↓
Agent behaviour (Persona / Mode)
    ↓
Work
    ↓
Execution
    ├── Provenance  (who/what/under what config)
    └── Evidence    (git state, verification, what actually happened)
```

This is why MPM can answer questions ordinary memory systems cannot: not just "what did the agent remember?" but "what instruction governed that action, what execution produced it, and what observable evidence confirms it?"

**Architectural test:** Every MPM primitive fits one of five categories — state, instruction, context, execution, or evidence. Proposed features that don't fit one of these deserve suspicion before they become new tables.

### 3.6 The epistemic snapshot

Every memory saved through `mpm-mcp` carries a `metadata._epistemic_snapshot`
block — a system-stamped envelope that captures the epistemic environment
at the exact moment the memory was written. Five sub-blocks under one JSON
key (the leading underscore signals system-owned; agents and operators
should treat the block as substrate-internal):

| Sub-block | What it captures |
|---|---|
| `execution` | Active mode + persona + agent's self-assessment (`confidence_band`, `reasoning_depth`) |
| `provenance` | The tool observation that preceded this save, if any (within a 60-second window) |
| `context` | Literal snapshot of the agent's working goal text at save time (≤200 chars) |
| `creator` | Agent ID + session ID + runtime model |
| `validation` | Current evidence-based epistemic state (unvalidated / corroborated / contradicted), with `trigger_evidence_id` pointing at the row that flipped the state *(omitted when unvalidated)* |

Why this exists: without the snapshot, debugging a strange decision weeks
later requires walking the audit log, the evidence table, and the session
scratchpad to reconstruct "what was the agent thinking when it wrote
this?". With the snapshot, the answer is in the row itself.

**Privacy stance.** `goal_snapshot` is captured by default and may
contain sensitive context (the agent's working goal text at save time).
Operators running MPM on multi-tenant hosts should review this field.
The resolver does not redact — redaction is a v0.2 concern. Operators
who need to suppress the snapshot can call `SaveMemoryWithContext`
instead of `SaveMemoryWithContextAndSnapshot` (the legacy entry point
still works and never stamps a snapshot).

**Observation window.** Tool calls older than 60 seconds are dropped
from `provenance` — claiming "this memory was inspired by that file"
requires the tool call to have happened recently. Stale calls are
dropped, never weakened. Tunable per install via
`system_config.epistemic_snapshot.max_observation_window_ms`
(default `60000`).

**CLI vs MCP asymmetry.** The CLI (`mpm call mpm_memory --payload '{"action":"save",...}'`) does
not stamp `provenance` by default — it has no persistent tool buffer.
The MCP server, being long-lived, instruments every tool invocation
through `internal/core/tools/registry_intercept.go` and attributes saves
back to the observation that inspired them. Both paths stamp
`execution`, `context`, and `creator`.

**Schema versioning.** The block carries a `schema_version` field (currently
`1.0.0`) stamped at write time. Future format changes will bump it; readers
must skip unknown fields and refuse to deserialize a future MAJOR version.

---

## 4. Belief Lifecycle

This is the section that explains how beliefs form, get tested, get updated, and get retired. The underlying subsystem is called the **Epistemology Engine**, but the section title describes what it actually does: a lifecycle for beliefs, not an academic treatise on epistemology.

### 4.1 The cognitive sequence

The forward flow is a typical cognitive sequence — what the agent does over time, not the only possible flow:

```
Observation → Memory → Decision → Theory → Retrieval → New Observation
```

Notice what never happens. The original memory is never edited. Only confidence changes. That distinction allows historical reasoning to remain inspectable months later.

### 4.2 Evidence is cross-cutting

The cognitive sequence above shows how artifacts come into being. The relationship below shows how their truth gets refined over time. The two are different things; conflating them is what made the earlier single-diagram view misleading.

**`source_group` vocabulary (validated at write time).** Every evidence write (`mpm_evidence action=add`, `mpm evidence add`) validates `source_group` against the same registry the work verifier classifies with. Accepted values: outcome sources `filesystem`, `test`, `api_response`, `manual_review`; audit sources `git`, `ci`, `external`; action sources `tool_invocation`, `api_call`, `process`. Unknown values are rejected with an error enumerating the accepted set (discoverable via `mpm_evidence action=source_groups`) and leave no partial state. This closes the failure mode where unrecognized source groups were stored, silently ignored by the verifier, and permanently capped verification.

**`reference_url` (optional, evidence rows only).** Every evidence row may carry a `reference_url`: an absolute `http`/`https` URL of at most 2048 characters, supplied by hand, answering one question — *what external reference did this claim come from?* MPM stores and returns it **verbatim** — no normalization, no query or fragment stripping, no parameter reordering — and **never fetches, resolves, redirects, verifies, or endorses it**. A stored reference is a claim by the author that the document exists and is relevant; it is not evidence that MPM checked, and not an assertion that the document is correct. Accepted on `mpm_evidence action=add` and `mpm evidence add --reference-url`; omitting it is the common case and is always valid. A malformed or non-`http`/`https` value is rejected with an error naming the accepted set and leaves no partial state. **It carries no evidentiary weight:** it is not read by the confidence formula, does not affect a `source_group`'s outcome/audit/action class, and cannot move a work's derived verification. An evidence row with a URL and an otherwise identical row without one derive identical confidence. It is also scanned by the same secret/poison scanner as every other user-supplied evidence field, since a URL query string is a common place for a credential to leak.


`mpm_memory action=save` does not persist an `evidence` parameter. The tool's params object is action-agnostic, and `evidence` belongs to `action=challenge`; rather than silently discarding a supplied value, save refuses a non-empty `evidence` and points at `mpm_evidence action=add` after the memory exists. Free text is never promoted to evidence without a source group.

A piece of evidence can support or challenge **any** artifact — memory, decision, or theory — not just the most recently created one. The artifacts that have evidence attached accumulate that evidence over time. Decay reduces confidence over time. Retrieval surfaces artifacts; new observations restart the cycle.

```
                    Evidence
                       │
            ┌──────────┼──────────┐
            │          │          │
            ▼          ▼          ▼
         Memory    Decision    Theory
            │          │          │
            └──────────┼──────────┘
                       │
                       ▼
                  Confidence ◄── Decay
                       │
                       ▼
                  Retrieval
                       │
                       ▼
              New Observation
```

A memory can be challenged by a new observation. A decision can be challenged by a new test. A theory can be challenged by an independent reproduction. The evidence ledger doesn't care which kind of artifact it attaches to.

The forward flow is creation; the cross-cutting arrow is refinement. Both run continuously, and both are required for belief revision to work.

### 4.3 Decision Ledger

An append-only audit trail of architectural choices. Captures the context, the choice made, and the reasoning — so weeks later, the agent can reconstruct *why* a particular approach was taken instead of blindly second-guessing itself.

```bash
mpm record_decision "CONTEXT: We needed a CSS injection mechanism that survives wp_kses filtering
CHOICE: Route all widget CSS through agentshell_register_widget → wp_options → widgets.php <head> injection
RATIONALE: WordPress strips <style> blocks from post content via wp_kses_post() even for admins. The widget init JS also needs a footer injection point. Both requirements pointed to wp_options as the store."

mpm decisions
```

**Invalidation / supersession.** A corrected choice must be distinguishable from stale knowledge without deleting history:

```bash
# Record a replacement; the original is tagged superseded/superseded-by:<new-id>
# (HybridSearch discounts superseded rows to 0.25x score) and carries
# metadata superseded=true, superseded_by=<new-id>.
mpm call mpm_decisions --payload '{"action":"supersede","params":{"original_id":"<id>","choice":"<new choice>","rationale":"<why>"}}'

# Retire a decision with no replacement:
mpm call mpm_decisions --payload '{"action":"invalidate","params":{"decision_id":"<id>","reason":"<why>"}}'
```

Superseding an already-superseded decision is rejected — supersede the current reading instead. Every intermediate stays inspectable via its `superseded_by` pointer.

Both actions are **trust demotions**: they drop the artifact's cached confidence to the "no evidence" baseline, and that value is not restored by a recomputation. Only fresh evidence re-elevates it — the same contract the challenge cycle follows (§4.5). The bounded confidence-decay pass (§6.2) and the operator's manual recompute both re-derive from the evidence ledger, and neither may undo a demotion.

### 4.4 Theory Tracker

A hypothesis ledger for debugging and design. When the agent forms a causal assumption ("I think X is causing Y"), it logs the hypothesis and a concrete validation test before writing the fix. This forces the assumption to be testable, and often collapses a false hypothesis before it wastes an hour.

```bash
mpm propose_theory "HYPOTHESIS: passing --json before the positional arg causes the parse bug
VALIDATION_CRITERIA: write a unit test — invoke mpm with --json flag first vs positional-first, compare parse error rate
STATUS: pending"

mpm theories                    # List all theories with status chips
mpm theories pending            # Pending only

mpm resolve_theory abc123 "proven: flag order matters, --json consumed before positional processing"
```

### 4.5 Cognitive Immune System (Challenge Lifecycle)

Knowledge becomes obsolete. Most memory systems never address this problem. MPM introduces a challenge workflow:

```
Memory
    ↓
Challenge
    ↓
Theory
    ↓
Evidence Collection
    ↓
Proven / Disproven
```

When new evidence appears, a memory is challenged, a theory is created, evidence is gathered, the theory is resolved, and knowledge is updated. This is the mechanism by which the agent actively questions and overturns its own outdated knowledge.

**Challenge lifecycle (atomic transactions):**

```
challenge ─────────────────────────────────────────────────▶ [pending theory]
    │
    ├── challenge restore ──────────────────────────▶ [theory: disproven, if resolvable]
    │
    └── shred ─────────────────────────────────────▶ [theory: deleted]
```

- **`mpm challenge <id> "<evidence>"`** — atomic: apply the challenge state, create the theory with a back-link, neutralize the memory's existing evidence. The challenge state is written by the same shared primitive the other two challenge writers use (see the challenge recovery contract below), so it records the pre-challenge values a restore needs and records `challenged_via: challenge_theory`. The `mpm_memory action=challenge` tool additionally weakens the stored weight by 2 and records the pre-challenge value in metadata (`challenged_prior_weight`). A negative or inverted reduction is rejected outright — challenging knowledge can never increase its rank.
- **`mpm challenge restore <id>`** — atomic: the memory half clears the challenged flags and puts back every column the challenge recorded a prior for; the theory half resolves the linked theory as disproven. The memory half runs first inside the single transaction, so a theory-side failure rolls the memory half back rather than committing a half-reversal. Restoring the recorded pre-challenge weight returns the memory to its prior *ranking*; it does not re-promote *belief* — confidence stays at the challenged floor and fresh evidence must re-earn it (see the state ledger below). The two halves report separately, because only one of them is always recoverable (see below).

  **Partial-success semantics.** A restore needs a `challenged_theory_id` to resolve, and memories challenged by paths that predate that contract (notably the retired auto-challenge defect) store prose in that field instead of an id. There is no theory row to resolve in that case, and MPM does not go looking for a plausible substitute — guessing which theory an operator meant is how an unrelated theory gets marked disproven. The memory half still runs (the pre-challenge weight is genuinely recorded, so reinstating it is safe), and the result reports `complete: false` with `theory_resolution: "not_found"` and a `theory_warning` naming the offending reference. `theory_status` is `disproven` only when a theory row was actually updated. The CLI prints the partial outcome and exits 0; a machine caller should branch on `complete` / `theory_resolved` rather than on exit status. Refusing the restore outright would leave exactly those memories unrecoverable, which is the condition the operator is trying to repair.

**Challenge recovery contract.**

Three paths set `status=challenged` on a memory. All three share one primitive (`internal/core/challenge_state.go`) that applies the metadata and the reduction as a single statement inside the caller's transaction, so the record of what changed cannot drift from what changed.

| Writer | Store | Changes | `challenged_via` | Theory link |
|---|---|---|---|---|
| `mpm challenge`, `mpm_memory action=challenge`, `ChallengeMemoryWithTheory` | `memories` | reduces `weight`; overwrites `confidence` with the challenged floor; expires the memory's `evidence` rows; resets the `runtime_*` decay accumulators | `challenge_theory` | `challenged_theory_id` → a pending theory a restore marks disproven |
| `--apply` on a decisive-margin row (`applyResolution`) | `shared.memories` | reduces `weight` and `retrieval_priority` | `contradiction_resolution` | none — there is no theory to disprove, and none is fabricated |
| `ResolveArbitrationTheory` (`applyArbitrationResolution`) | `shared.memories` | reduces `weight` and `retrieval_priority` | `operator_arbitration` | none; the arbitrated theory is recorded under `arbitration_theory` and was already closed as `resolved` by the operator |

A writer records a baseline (`challenged_prior_*`) for **every column it reduces and only those columns**. A restore reads what is present and puts back exactly that: an absent key is not a lost value, it is the claim that this challenge never moved the column. So the challenge surfaces — which reduce weight but not retrieval priority — do not record a retrieval-priority baseline, and a restore cannot clobber an unrelated later adjustment to it. A restore clears **every** `challenged_prior_*` key it finds, so a memory that is no longer challenged never carries a leftover baseline.

**What a challenge changes, and what a restore puts back.** This is the complete ledger, because "restorable" is not the same as "restored":

| State a challenge changes | After a restore | Why |
|---|---|---|
| `weight` | **restored** to the recorded prior | the slash is the thing being reversed |
| `retrieval_priority` (Arc 2 writers) | **restored** to the recorded prior | ditto |
| `confidence` | **reset to the challenged floor, not restored** | F7.1: a restoration re-establishes standing but refuses to re-promote belief |
| `evidence.expires_at` on the memory's supporting rows | **not reversed** | the same F7.1 rule — the evidence that produced the prior confidence must not come back with it. The rows stay in place as the audit trail |
| `last_accessed_at`, `runtime_seconds_since_access`, `runtime_last_accrued_at` | **not restored** | time-derived operational state. Rewinding the decay clock would grant decay credit the memory never earned, and a stale access stamp would misreport when the memory was last touched |
| `updated_at`, `challenged_at` | **stamped, not restored** | ordinary operational timestamps |

`challenged_prior_confidence` is therefore recorded but **forensic only**: only that key's *presence* is load-bearing, and it tells the restore to reset the column to the floor rather than reinstate the prior. Restoring that prior — or un-expiring the evidence behind it — would re-promote precisely the belief an operator flagged as doubtful, which is why the two behaviours are one policy and not two. Fresh evidence re-earns confidence.

The floor holds against the substrate's own machinery, not just against the restore path. The bounded confidence-decay pass (§6.2) and the operator's manual recompute both re-derive a value from the evidence ledger, and for a challenge-pinned artifact that ledger is empty — so the formula would return the *initial* confidence and overwrite the floor. It does not: a recompute may never raise a trust-demoted artifact's confidence, and only a fresh evidence event may do that.

The recorded baseline is the **first** one. A repeated challenge on an already-challenged memory still restores to where the memory stood before the first one, because any later value already includes the earlier slash.

`mpm challenge restore` reaches all three writers and both stores: it locates the memory in the local table first and then in `shared.memories` when the shared DB is attached, reports which one it acted on as `memory_store`, and echoes the writer as `challenge_via`. `weight_restored`, `retrieval_priority_restored` and `confidence_reset` say which columns were actually put back.

**Theory-free challenges restore completely.** A challenge with no theory reference yields `theory_resolution: "not_applicable"` and `complete: true`. That is a distinct outcome from `not_found` — reporting it as a failure would send an operator looking for a theory that was never created.

**Historical rows are not retroactively repaired.** Memories challenged before this contract existed carry `status=challenged` with no recorded baseline. A restore of such a row fails with an explicit "cannot be reversed through MPM" error naming the writer, rather than the misleading `is not challenged`, and MPM never reconstructs a prior value it never stored — the memory may have been reinforced since, and an invented value would be a number that never existed. Recovering those rows is an out-of-band decision, not something `mpm challenge restore` can do for you.
- **`mpm shred <id>`** — atomic: cascade-delete memory + linked theory + topic memberships.
- **`mpm ops gc --shred-negative`** — shreds only memories with weight<0 AND a proven theory exists. Negative weight alone is never sufficient — the theory provides the evidence chain.

**Auto-resolution on memory save (the implicit path).** Theories can also be closed out without an explicit `mpm resolve_theory` call. When `mpm_memory action=save` writes a memory carrying the tags `theory:<id>` AND `outcome:proven` (or `outcome:disproven`), the theory is atomically resolved in the same transaction as the memory insert. The result envelope returns `theory_resolutions_applied: ["<id>"]` when this fires; the resolved theory row carries `resolved_by=mpm_memory action=save:theory_resolve_hook` as the forensic marker. This is the preferred path for closing out a theory you've just verified — the evidence and the conclusion land in the same row, and the audit trail is the row itself rather than a separate `mpm resolve_theory` invocation.

### 4.5.1 Save idempotency and bounded responses

**Duplicate saves are deterministic, not background-magic.** Identity for a memory is the tuple *(collection, SHA-256 of content, tags, stable metadata)* — write-path stamps (`created`, `timestamp`, `source`, tag mirrors) and observation telemetry (`_epistemic_snapshot`, `weight_intent`) are excluded. An identical re-save returns the **existing row's id** with `duplicate: true` instead of writing a second indistinguishable row; the same identity rule is enforced inside both low-level insert paths. Content that differs in provenance metadata (human vs model capture) remains legitimately distinct — that distinction feeds the contradiction workflows.

**Agent-facing payloads are bounded by design.** `mpm_memory save` echoes content up to 2 KB (override with `MPM_MAX_INLINE_CONTENT_BYTES`), flags larger echoes with `content_truncated: true` + `content_bytes`, and always returns an `mpm://memory/<id>` pointer; the full payload is persisted unchanged and retrievable by id or via `projection: "full"` (or `full_content: true` on the legacy `mode` alias). Memory query and show each honor the same `projection: "summary" | "full"` parameter — default `"summary"` keeps the wire echo bounded, `"full"` returns the complete stored body. Truncation is always explicit — a bounded echo can never be mistaken for complete content.

### 4.5.2 Memory lifecycle: delete vs shred, weaken floor, projection

The memory surface exposes four lifecycle verbs whose names and effects must stay distinct:

| Verb | Effect | Reversible? | Distinct from |
|---|---|---|---|
| `mpm memory delete <id>` (CLI) / `mpm_memory action=delete` (tool) | Soft-delete: sets `deleted_at`. Row stays in substrate with full content + history preserved. | **Yes** — `mpm memory restore <id>` / `mpm_memory action=restore` clears the tombstone and re-adds the FTS5 entry. | `shred` (permanent) |
| `mpm memory restore <id>` (CLI) / `mpm_memory action=restore` (tool) | Reverse a soft-delete. Idempotent on live rows (errors with "not soft-deleted"). | n/a | `mpm challenge restore` (only clears the `challenged` status flag, not the `deleted_at` tombstone) |
| `mpm memory shred <id>` (CLI, operator-only) / ~~`mpm_memory action=shred`~~ | Permanent removal from active state. Broad sweep across topic_memberships, memory_revisions, evidence, confidence_history, artifact_provenance, synth_runs. The tool action is refused on every agent surface (MCP, `mpm call`): a hard delete requires the CLI verb. | **No.** | `delete` (soft, reversible) |
| `mpm shred <id>` (CLI, no `memory` subcommand) | Same as `mpm memory shred` — hard delete with cascade. | **No.** | `delete` (soft, reversible) |
| `mpm shred session <id>` / `mpm session shred <id>` | **Soft delete** — sets `deleted_at`; row stays in substrate with full content + history. The verb "shred" in the subcommand is the historical name; the *operation* is reversible and the success message says "Session soft-deleted" so the truth is visible at the response layer. | **Yes** — `mpm memory restore <id>` clears the tombstone. | The hard-delete `mpm shred <id>` (cascaded removal from active state). The two are reachable through the same dispatcher; the only difference is the collection (`session` vs default) and the verb truthfulness at the success-message layer. |

#### What "shred" guarantees — and what it does not

**`shred` means: remove the object from active MPM state and run the cascades defined for its type. It is not secure erasure, and MPM has no secure-erasure capability.**

The word "secure delete" is therefore not used for any `shred` surface. Two different operations in the repo carry the erasure-flavoured vocabulary, and they must not be conflated:

| Operation | Guarantee | Attempts byte overwrite? |
|---|---|---|
| `mpm … shred <id>` (per object, all types) | Hard DELETE from the active substrate + defined cascades, in one transaction. Not reachable again through MPM; not restorable. | **No.** |
| `mpm work item purge <id>` (CLI-only) | Logical purge from the active substrate. Explicitly *not* erasure (see "Purge is logical deletion, not erasure" under **Work**). | **No.** |
| `uninstall.sh --shred` | Best-effort secure overwrite of every regular file under the data roots, then removal. Self-disclosed as best-effort: SSD, CoW, snapshot, journaled and virtualised storage are not guaranteed to be physically erased. | **Yes, best-effort.** |

**Residual copies outside every `shred` guarantee.** After a per-object shred, the following may still contain the content and are deliberately *not* rewritten:

- `system_audit_log` rows (and the `epistemic_provenance` edges citing the dead id — pruned later by a periodic `gc` sweep).
- `mirror.jsonl` / `watchdog.jsonl`, including rotated `.gz` copies. A per-ID shred appends a content-free v2 `memory_shredded` envelope (`preview: ""`, no `digest`, no `content_sha256`); rotations are not rewritten. The two streams have distinct roles — mirror is the cognitive journal (what was learned), watchdog is the operational black box (what went wrong) — and they are governed by separate retention policies; see *Auxiliary logs* below.
- Database backups and `mpm backup` dumps, which are separate files shred never opens.
- The SQLite WAL, and free pages in the main DB file. A deleted row's bytes remain until SQLite reuses the page. MPM issues no `PRAGMA secure_delete`, no `VACUUM`, and no `wal_checkpoint` on any shred path, so removal of the bytes is incidental to later page reuse and maintenance, never a shred guarantee.
- Filesystem snapshots, and any copy already transcribed into a handoff summary, another memory body, or an operator's own notes.
- `raw_memories` staging rows that predate the durable source linkage. Promotion records which memory a staging row became (`raw_memories.memory_id`), and a shred deletes exactly that linked row — by identity, never by text matching. Rows imported before the linkage existed carry no `memory_id`, cannot be attributed to this memory, and are deliberately left untouched; the shred report discloses that they may remain.

The distinction that matters operationally: **a shredded object is no longer reachable through MPM and is not restorable — it is not gone from the storage medium.**

**Bulk shred forms.** `mpm shred` also accepts a target word instead of an object id. These operate on *every* object of a type, so each one is gated on an explicit `-f`/`--force` confirmation and refuses without it, saying so and deleting nothing. The flag is consumed by the router before the handler runs and republished as `MPM_FORCE=1`; handlers read it through the single `forceRequested()` accessor, which accepts only the exact value `1`. Handlers must not scan `argv` for the token — it is guaranteed never to arrive.

| Form | Status | Effect |
|---|---|---|
| `mpm shred topics -f` | Available | Deletes every topic and every topic membership, in one transaction. Content of the underlying memories is untouched; only the grouping is lost. Structural anchors (decisions/theories) are recreated by the next backfill. |
| `mpm shred modes -f` | Available, **refuses inside a Git worktree** | Deletes all mode files. |
| `mpm shred personas -f` | Available, **refuses inside a Git worktree** | Deletes all persona files. |
| `mpm shred sessions` | **Not available** | — |
| `mpm shred memories` | **Not available** | — |
| `mpm shred database -f` | **Available, refuses without `-f`** | Active-substrate reset: validates-before-mutate, retains the previous `mpm.db` as `mpm.db.pre-shred-<nanos>` for one cycle, rolls back on any failure, preserves `mirror.jsonl` / `watchdog.jsonl` / `telemetry.db` / backups / `mode/` / `persona/` / blobs / the install prefix. Refuses while another live MPM process holds the substrate lock. The second reset consumes the first recovery handle. |

The Git-worktree refusal is not a force check and force cannot reach it: the guard lives inside `ModeManager.RemoveAll` / `PersonaManager.RemoveAll`, downstream of the confirmation. `mode/` and `persona/` are runtime state in the runtime root — provisioned from the source checkout at install time and then operator-owned — so a pure runtime root keeps the bulk delete. The guard still applies in the co-located case where the runtime root is still a checkout and those files are tracked source; there, remove them with `git rm`. The shred reaches only the workspace it was given, so a source checkout elsewhere is never touched.

The two unavailable forms are **disabled, not awaiting a flag**, and no value of `-f`/`--force` enables them. Each prints what it would actually have done and what to use instead:

- `shred sessions` / `shred memories` — the underlying `DeleteAllByCollection` / `DeleteAllMemories` are `UPDATE`s that rename the collection to `<name>_inactive` and set a metadata flag. No row, FTS entry or topic membership is removed and the content stays searchable, so reporting the result as a deletion would be false. Use `mpm memory shred <id>` / `mpm shred <id>`.

`shred database` was redesigned on 2026-10-04 from a destructive stub into the active-substrate reset described in the table. The pre-redesign form was a known defect — it deleted `mpm.db` and then failed to rebuild it because `internal.NewMemoryStore` discards its path argument and never opens a database, so the workspace would have been left holding no database at all while the `-wal`/`-shm` sidecars, `telemetry.db`, the mirror and watchdog logs, and every backup were left intact. The replacement preserves the content the previous form ignored and gives a recovery handle rather than a tombstone. For complete removal of MPM state including backups and logs, `uninstall.sh --purge` (or `--shred` for best-effort overwrite first) remains the only path.

**Weaken floor.** `mpm memory weaken <id>` / `mpm_memory action=weaken` uses the symmetric formula `weight_loss = (delta+1)/2`, decrements `reinforcement_count` by `delta`, and floors weight at **1** — repeated weaken calls can never drive weight negative or below 1. The response payload includes `weight_loss`, `reinforcement_delta`, `weight`, `reinforcement_count`, and `floor_hit: true` when the call landed at the floor.

**Projection semantics.** `projection: "summary"` (default on save/show / query) bounds the inline content echo and flags `content_truncated: true` for the larger-than-bound case. `projection: "full"` returns the complete stored body and clears the truncation markers. Projection is a wire-format choice — the stored content is **never** mutated by projection. Unknown projection values are rejected at the handler boundary with the canonical-list error `[summary, full]`.

**Save response.** The save response distinguishes persisted content from inline preview: `content` is the bounded echo, `content_bytes` is the stored size (truthful even when bounded), and `content_truncated: true` means only the *returned* representation was bounded — the stored memory is complete. Re-call `show` with `projection: "full"` (or resolve the `pointer`) for the unabridged body.

### 4.6 Proactive Recall

Traditional memory systems wait for a search query. MPM actively surfaces relevant knowledge before it is requested.

```bash
mpm kb hint "discussing the CSS injection approach for the widget system"
# → 💡 [Recall] You decided: Route all widget CSS through agentshell_register_widget...
#    RATIONALE: WordPress strips <style> blocks from post content...
```

FTS5 keyword extraction detects semantic overlap with the current context and pushes a low-latency recall hint — with STATUS and RATIONALE displayed directly, not just the content. The `mpm_context action=proactive_recall_hint` tool surfaces the most relevant epistemology memory after a context shift. It is *advisory*: the agent decides whether to act on the hint, and no host adapter is required to call it.

### 4.7 What happens when MPM is wrong?

MPM models reasoning under uncertainty. Mistakes happen. The system is designed around explicit recovery — every bad outcome has a paper trail and a documented path back. Nothing is silently overwritten.

Six canonical failure modes and the mechanism that handles each:

**Bad evidence corrupting a decision.** A memory was anchored to evidence that turned out to be misread, fabricated, or context-dependent; the decision now rests on a false foundation. *Recovery:* `mpm challenge <id> "<why this is wrong>"` atomically creates a back-linked theory in pending status and preserves the original artifact; the tool surface (`mpm_memory action=challenge`) also weakens the stored weight by 2, recording the pre-challenge value for exact restoration. The memory is not deleted — the original artifact is preserved. A future operator can audit *why* the memory was believed, *when* it was challenged, and *what* eventually resolved the dispute.

**Premature theory confirmation.** A theory was marked proven with thin evidence, or new evidence has since emerged that contradicts it. *Recovery:* the challenge lifecycle is non-monotonic. A proven theory can be challenged again, re-entering the evidence-collection state with a fresh back-link. There is no "settled science" path — theories are revisable for the lifetime of the database.

**Conflicting shared rules.** Agent A writes `Always use snake_case for DB columns`; Agent B writes `Always use camelCase for DB columns`. *Recovery:* an explicit `mpm ops resolve-contradictions --propose` scan produces near-miss candidates against existing rules via `shared.contradiction_log` — **not** automatically on every write or query, because cosine similarity cannot distinguish a contradiction from a near-duplicate. Candidates carry a protobuf-shape score combining confidence, freshness, and reinforcement. The operator is presented with both rules and chooses via `ResolveArbitrationTheory`; MPM does not silently overwrite either side.

**Confidence decay drift.** A memory's weight decayed to a wrong value because the lifecycle sweep ran in an unexpected state, or because the underlying evidence ledger had a bug. *Recovery:* §10.1 Self-Healing Integrity Loop. Concept-drift detection quarantines affected memories (`concept_drift: true`), proposes pending theories, and survives restarts via SQLite-native dedup. The system errs on the side of *escalating to a theory* rather than silently fixing — wrong weight corrections are far more dangerous than visible ones.

**Embedding model change.** Operator upgrades from one embedding model to another; cosine similarities shift; "similar to X" links become noisy. *Recovery:* this is the hardest case. Mitigations: (1) BM25 keyword search is independent of embeddings, so the recall path still works for exact-term queries; (2) embedding backfill is a separate phase (`mpm ops backfill-embeddings`) and can be re-run on demand; (3) the hybrid score weights keyword ranking alongside semantic recall, so semantic noise degrades gracefully rather than breaking recall outright. There is no automatic re-embedding-on-model-change — this remains an operator-driven migration.

**Dependency collapse via cascade.** A foundational memory (or rule) was disproven or shredded, and downstream decisions or theories that depended on it now rest on a false foundation. A naïve system would silently leave the downstream artifacts holding outdated context. *Recovery:* §4.8 Epistemic Cascades. Invalidating a foundation atomically enqueues an `epistemic_cascade_outbox` intent for every downstream decision or theory (lessons and global rules are deliberately excluded). `mpm cascade materialize` then drains the outbox into pending theories challenging the downstream artifacts — depth-capped at 3, with a CRITICAL audit at depth 4. The cascade envelope is durable; a crash mid-materialize leaves the outbox intact for the next run.

The common pattern: every recovery path leaves a theory, a log entry, or a `concept_drift` flag. History is the system.

### 4.8 Epistemic Cascades

*The upstream-side complement to the challenge lifecycle: when a foundation collapses, every downstream artifact that depended on it gets a pending theory.*

The challenge lifecycle (§4.5) handles a single artifact at a time: one memory is challenged, one theory is created. But reasoning is a graph. A foundational memory underpins many decisions and theories; a decision rests on memories that may themselves be invalidated later. When a load-bearing artifact collapses, the downstream artifacts that *referenced it* through provenance edges (`source_ids`, `trigger_evidence_id`) become stale — but they don't know it yet.

**Epistemic cascades** solve this by propagating invalidations. When a foundation is disproven or shredded, the substrate autonomously spawns pending theories challenging every downstream decision or theory that depended on it. The downstream artifacts are not edited — they get a back-linked theory in pending status, exactly like a manual `mpm challenge`, and the operator (or the next agent) decides what to do with each one.

**What's in scope, and what isn't.**

| In scope (cascaded) | Out of scope (not cascaded) | Why |
|---|---|---|
| Decisions | Lessons | Lessons are reusable cross-task knowledge; they outlive the artifact that inspired them. Stale-flagging a lesson on a foundation collapse would be a regression — the lesson may still apply to other contexts. |
| Theories | Global rules | House rules are operator-gated and frequently cross-project. Silently invalidating a rule from a downstream artifact would bypass the `record_global_rule` operator gate. |

**The architecture: transactional outbox + bounded materializer.**

The cascade is split into two phases because the invalidation path is hot (every challenge could trigger a cascade) and the materialization path is cold (creating theories is LLM+DB work).

```
  Invalidation event                  Materialization
  ─────────────────                   ──────────────
  foundation disproven / shredded
        │
        ▼
  SELECT descendants      ◀── atomic ──▶  mpm cascade materialize
  via provenance edges                                                │
        │                                                            │
        ▼                                                            ▼
  INSERT epistemic_cascade_outbox                             claim → process → retry
  (status='pending')                                       (depth ≤ 3, audit at 4)
        │
        ▼
  return to caller in <1ms
```

The invalidation transaction writes the intent (`status='pending'`) and returns within the same atomic transaction as the trigger. Materialization is asynchronous: `cascade_drain` runs as a registered tick handler on `mpm-scheduler`, claiming and draining pending intents under a per-tick wall-clock budget. There is no hidden per-CLI background drain and no latency tax on the write path. `mpm cascade materialize` is the foreground escape hatch for one-shot drains and post-incident catch-up — see [Appendix D.2](#d2-how-the-outbox-gets-drained).

**Depth limit and the depth-4 audit.**

The cascade recurses: invalidating a downstream artifact may itself be a foundation for further artifacts. The depth is capped at **3** (`MaxCascadeDepth`) — beyond that, the substrate still records the intent but appends a CRITICAL audit entry and suppresses the spawn, preventing pathological fan-out from a single root invalidation. The audit log carries the chain so an operator can examine what was suppressed and decide whether to widen the cap.

**The wake throttle.**

When cascade intents materialize into pending theories, the change must surface to the agent's wake context. `check_wakes` caps **cascade-kind wakes at 3 per call** (`MaxCascadeWakePerCheck`) — so a 50-intent cascade materialization doesn't flood the agent on the next call. Non-cascade wakes (notification, cron, system) are interleaved normally and unaffected by the cap; the throttle is per-call, not global.

**Why a scheduler tick, not a standalone daemon.** The watch daemon was deprecated in commit `6588cb8` and hard-removed in `215fd09`. The drain now rides the scheduler you are already running for wakes and system tasks, rather than adding a second moving part — and when you are not running the scheduler at all, `mpm cascade materialize` drains the queue in the foreground and exits.

**Inspecting dead letters.**

Reasons a cascade intent might end up dead-lettered (`status='failed'`): the scanner rejected the synthesized theory, the FTS5 insert failed, the SQLite write was retried past `MaxRetries` (default 3), or the intent exceeded the depth cap. Inspect with `mpm cascade list-dead-letters` — both the failed intent's `terminal_error` and the outbox summary (`pending / processing / materialized / failed`) are surfaced for the operator.

```
mpm cascade materialize            # drain the outbox (default: until empty)
mpm cascade materialize --once     # process one batch and exit
mpm cascade list-dead-letters      # show failed intents and outbox summary
```

The outbox is durable; a crash mid-materialize leaves the row with `status='processing'` and the next materialization reclaims it via stale-recovery (`updated_at` filter), preserving `attempt_count` so a poison pill still dead-letters instead of retrying forever.

Cascades also run in a **positive** direction: when a foundation crosses the proven threshold, downstream artifacts that explicitly declared they *assume the foundation is false* are surfaced for re-evaluation too. That opt-in is explicit and never inferred. The outbox schema, the queries, every tunable constant, the polarity contract, and the troubleshooting path are in [Appendix D](#appendix-d-epistemic-cascades--operator-reference).

---

## 5. Quick Start

Five minutes from zero to first decision. Choose your depth:

- **§5.1 Try it** — CLI only, no daemons. Best for evaluating MPM or one-off scripting.
- **§5.2 Run it as a daemon** — full autonomous operation: opportunistic wake dispatch, system-kind scheduled tasks (critic audits, snapshots, GC, broadcasts), and machine-to-machine integration via MCP.
- **§5.3 First commands** — the cognitive loop in eight lines.

### 5.1 Try it (CLI only — no daemons)

```bash
git clone https://github.com/flowbyte-com/mpm ~/src/mpm
cd ~/src/mpm
make build           # produces .build/bin/{mpm,mpm-gateway,mpm-mcp,mpm-scheduler,mpm-critic,mpm-telemetry,mpm-update}
```

`~/.mpm` is the canonical **runtime** root. The checkout is a separate directory that may live anywhere outside it (`~/src/mpm` is the suggested convention); a checkout colocated at `~/.mpm` still works. The runtime root requires no repository content — no `.git/`, no Go source, no Makefile — and everything MPM writes there at runtime is runtime state, so updating code with a `git pull` in the checkout cannot touch your data.

The single binary lives at `.build/bin/mpm` after `make build`. Build output is
checkout-local and disposable; it is never installed and never executed by a
service. Try it without installing anything — no daemon setup, no service registration, no config files. (`make install` is the explicit promotion step; it copies the six runtime binaries (including `mpm-gateway`) from `.build/bin/` to `$HOME/.mpm/bin` — the canonical install prefix, and the only thing that writes it. For a full systemd install, run `./install.sh` — the canonical path. The companion daemons `mpm-mcp` and `mpm-scheduler` install together when you want autonomous operation — see §5.2.)

### 5.2 Run it as a daemon

This section shows the daemon + systemd setup manually, for transparency and for operators who want to customize individual steps. If you don't need that control, run `./install.sh` instead — it does most of the below (build, install to `~/.mpm/bin`, `make service-scheduler`, `systemctl --user enable --now`, and the eCryptfs autostart workaround) in one idempotent step. `mpm ops init directives` (see the "Seed the baseline cognitive directives" step in [§5.2](#52-run-it-as-a-daemon)) is **not** part of `install.sh`: the baseline is seeded automatically when the database is created, so the command is a re-run / recovery path rather than a required install step. `make service-telemetry` likewise is a separate manual step. Use the manual steps below when you need to pin a specific version, point a unit at a non-canonical install path, or otherwise deviate from the canonical layout.

For autonomous operation — the scheduler dispatches system-kind wakes (critic audits, snapshots, GC, broadcasts) on a 60s ticker, and `mpm-mcp` exposes MPM to any MCP host over stdio:

```bash
git clone https://github.com/flowbyte-com/mpm ~/src/mpm
cd ~/src/mpm
make build           # produces .build/bin/{mpm,mpm-gateway,mpm-mcp,mpm-scheduler,mpm-critic,mpm-telemetry,mpm-update}
make install         # optional — verifies/syncs the six runtime binaries to $HOME/.mpm/bin (no sudo)
```

**Install the scheduler as a systemd user service:**

```bash
make service-scheduler                              # copies unit to ~/.config/systemd/user/
systemctl --user daemon-reload                      # (make service-scheduler already does this)
systemctl --user enable --now mpm-scheduler         # enable + start
systemctl --user status mpm-scheduler               # verify
journalctl --user -u mpm-scheduler -f               # follow logs

make service-telemetry                             # copies telemetry unit to ~/.config/systemd/user/
mkdir -p ~/.mpm/run
systemctl --user enable --now mpm-telemetry         # enable + start
systemctl --user status mpm-telemetry               # verify
journalctl --user -u mpm-telemetry -f              # follow logs
```

> **eCryptfs encrypted-home autostart workaround.** When `/home` is eCryptfs-encrypted
> AND `loginctl enable-linger` is set, the user manager boots at ~08:01 (before
> PAM unwraps eCryptfs on the first login at ~08:17). Unit files inside the
> encrypted tree are invisible at that point — `default.target` is reached before
> `Wants=mpm-scheduler.service` can be evaluated, so `Restart=` does not help.
> The fix is a `~/.config/autostart/mpm-post-decrypt.desktop` entry that runs
> `systemctl --user daemon-reload && systemctl --user start mpm-scheduler.service`
> on every graphical login (post-decrypt). `install.sh` detects this case
> via `mount` + `findmnt` + the `/home/.ecryptfs/$USER` marker and writes the
> autostart entry automatically; `uninstall.sh` removes it.
>
> Operators on systems without an agent wake path (cron-driven unattended tasks,
> headless deployments) can opt out by removing the autostart entry and instead
> adding `ExecStartPre=/bin/bash -c 'until mountpoint -q $HOME; do sleep 1; done'`
> to `mpm-scheduler.service` via `systemctl --user edit`.

The default unit targets the canonical layout — `WorkingDirectory=%h/.mpm`,
`ExecStart=%h/.mpm/bin/mpm-scheduler`, and `MPM_WORKSPACE=%h/.mpm`, with
`%h/.mpm` as the only writable path. To point a unit somewhere else, override
via either:

- **Drop-in** (preferred for path changes): `systemctl --user edit mpm-scheduler`
- **Env file** (preferred for DB / backup paths): write `~/.config/mpm/mpm.env` with `MPM_DB_PATH=...`, `MPM_BACKUP_DIR=...`, `MPM_CRITIC_BIN=...` — it's sourced as `EnvironmentFile=-` in the unit.

**Subprocess binaries are named, not looked up.** For `gc_run` and
broadcast wakes the scheduler execs `MPM_BIN`, defaulting to
`%h/.mpm/bin/mpm`; the critic binary is `MPM_CRITIC_BIN`. Neither is
resolved through `PATH`. A user unit's `PATH` is the systemd manager's,
not the operator's shell's, so a bare `mpm` would resolve to whatever came
first there — a stale build, a developer's artifact, or nothing. If
`MPM_BIN` is set to a path that cannot be executed, the scheduler fails
the wake with an error naming the variable rather than falling back to a
`PATH` lookup: a missing installed binary must be visible, not silently
papered over by an unrelated one. `MPM_BIN` unset is the ad-hoc case
(`mpm-scheduler` run by hand) and resolves to a bare `mpm`; the installed
unit always sets it.

**Helper binaries resolve the same way, and never through `PATH`.**
`mpm-critic` (both the `ExecCLI` finding writer and the telemetry hunt's
`mpm_provenance` / `mpm_lessons` calls) and `mpm-telemetry observe` shell out
to `mpm call ...`. They resolve that binary in one order:

1. an explicitly configured path — `ExecCLI.MPMPath`, or
   `mpm-telemetry observe --mpm`;
2. `MPM_BIN`, the same variable the scheduler unit sets;
3. the sibling named `mpm` beside the running `mpm-critic` / `mpm-telemetry`
   executable;
4. otherwise fail, naming what was tried.

There is deliberately no final bare-`"mpm"` fallback. Every candidate must be
an explicit path that exists, is a regular file, and carries an execute bit; a
*configured* candidate that fails any of those is an error rather than a
reason to fall through, so an operator who named a binary and got it wrong
finds out. Sibling resolution is what makes a non-standard `PREFIX` install
work — `make install PREFIX=/opt/mpm` keeps the runtime binaries together — and
nothing here assumes `~/.mpm`. The scheduler-launched critic inherits the
scheduler's `MPM_BIN`, so step 2 is what normally serves it; an operator
running `mpm-telemetry observe` by hand from an installed prefix gets step 3.

`mpm-telemetry observe` resolves *lazily*: `--dry-run`, and any run whose
hunt finds nothing to report, never shells out and therefore never requires a
resolvable binary. The error surfaces the moment a call is actually needed.

**Git evidence requires an explicitly named repository.** MPM records a work
item's Git state as audit evidence, and it will only do so for a repository
the caller named. It does not discover one: not from the process working
directory, not from the workspace, not by walking parents, and never on the
assumption that the `MPM` source checkout is the repository a piece of work
belongs to. Given no repository, no Git evidence is recorded.

The reason is that a `git` evidence row classifies as *audit* evidence, so
one row is enough to move a work item to `partial` verification. Inferring the
repository from ambient process state therefore let an unrelated checkout
assert, on its own behalf, that an arbitrary work item had been observed — and
that assertion is indistinguishable downstream from a real one. Missing
evidence is strictly better: absence is visible and can be supplied later by a
caller that actually knows the repository, whereas a fabricated observation is
trusted. Nothing in the work model carries a repository identity today, so
there is no automatic path to take: `MPM` does not expose an API that would
associate Git evidence with a work item on its own initiative. To record real
Git evidence, use the explicit observation route
(`mpm_evidence action=add source_group=git`).

**The working directory is not a workspace.** No `MPM` process resolves
runtime state from the current directory. The workspace is
`$MPM_WORKSPACE`, else `$HOME/.mpm`; the database is
`$MPM_WORKSPACE/src/db/mpm.db`. Running any `MPM` command from inside a
source checkout therefore reads and writes the canonical runtime, never
the checkout — which is what makes it safe for the checkout to live
somewhere else entirely.

**Seed the baseline cognitive directives** (optional — the baseline is already seeded when the database is created):

```bash
mpm ops init directives
```

MPM provides advanced cognitive machinery — wake-context surfacing, audit-cluster detection, session-end triage — but that machinery requires specific agent behaviors to close the loop. These seed directives are the **Baseline Cognitive Bootstrap**: the "batteries-included" operating manual for that machinery. Without them, the scheduler will dispatch wakes but the cognitive loop won't close.

The baseline is applied **automatically** when the database is created, so a fresh install already carries the five reference directives. The command above re-runs the same idempotent seed — useful after an accidental shred, or to seed the shared database of a multi-agent workspace. On a fresh install it reports `0 created, 5 skipped`, because the rows are already there. Idempotent — safe to re-run; local edits are preserved.

**Wire up an MCP host** (if you are not using the OpenCode plugin). `mpm-mcp` is spawned by the host as a stdio child process — no separate service to manage. Example `.mcp.json`:

```json
{
  "mcpServers": {
    "mpm": {
      "command": "/path/to/mpm/bin/mpm-mcp",
      "env": {
        "MPM_DB_PATH": "/path/to/mpm/src/db/mpm.db"
      }
    }
  }
}
```

### 5.3 First commands

```bash
# Store
mpm add Germany leads Group E with +6 goal differential

# Retrieve
mpm World Cup prediction
mpm recall --semantic "为什么德国队表现这么好"

# Decide
mpm record_decision "CONTEXT: ...
CHOICE: ...
RATIONALE: ..."

# Theorize
mpm propose_theory "HYPOTHESIS: ...
VALIDATION_CRITERIA: ...
STATUS: pending"

# Challenge
mpm challenge <id> "recent data contradicts this"

# Status
mpm status
mpm ops stats
mpm wake               # last session context

# Swap the LLM provider — e.g. OpenRouter (any model, including the free tier):
mpm config profile add router --model openai/gpt-4o-mini --base-url https://openrouter.ai/api/v1
mpm config profile set router provider openrouter
mpm config profile set router api_key                     # hidden prompt (no echo)
                                                        # or: printf '%s' "$KEY" | mpm config profile set router api_key --stdin
mpm config component set memory router                   # bind memory writes to the new profile
                                                        # (endpoint and authentication scheme are inferred from base_url;
                                                        #  pin the scheme explicitly with `mpm config profile set <name> auth_scheme bearer`)

# Free tier is just a model suffix — `meta-llama/llama-3.3-70b-instruct:free`:
mpm config profile set router model meta-llama/llama-3.3-70b-instruct:free
```

Done. That's the cognitive loop: observe, decide, theorize, challenge, and (with the bootstrap) keep reasoning alive across sessions and vacations. The rest of this document explains how each piece works and how to operate the system at scale.

### 5.4 Customize your agent's persistent instructions

The cognitive machinery in §5.2 runs without customization. But the agent that
runs it is generic — it does not know who you are, what you prefer, or how you
like to work. On OpenCode, the persistent instruction surfaces are:

| Surface | What it shapes | When to edit |
|---|---|---|
| `~/.config/opencode/AGENTS.md` (user scope) | Behaviour for every project on this machine, including the MPM managed block | Written by the MPM installer. Edit only **outside** the managed-block markers |
| `<project>/AGENTS.md` (project scope) | Project conventions, commands and red lines | As the project's workflow stabilises |
| `~/.config/opencode/opencode.jsonc` | Which plugins load (including `mpm-opencode`) | When changing the integration; the installer owns the MPM entry |

The MPM managed block inside `AGENTS.md` is **generated** from a canonical
source — do not hand-edit it. See
[`agent_installation/README.md`](../agent_installation/README.md) for the
reconciliation rules, and
[`agent_installation/INSTALL.md`](../agent_installation/INSTALL.md) for the
install and uninstall procedures.

**Start simple. Iterate as the agent does work.** You do not need to fill these
in upfront — they co-evolve with the agent over sessions:

1. Run the agent for a week on the defaults.
2. Notice where it's _generic_ (no opinions, no preferences, no knowledge of you).
3. Edit the relevant file to capture the gap.
4. Repeat.

**Three memory layers, three different jobs.**

- **Persistent instructions** — how the agent should behave
  (`AGENTS.md`, plus the MPM managed block).
- **MPM prime directives** — how MPM's machinery hooks in (DB-side, rows in the
  `directives` table, seeded automatically when the database is created).
- **MPM memories** — what the agent _believes_ (DB-side,
  `mpm_memory action=save` / `mpm_memory action=query`, scales to thousands of
  rows).

Use persistent instructions for "how should this agent behave". Use MPM
directives for "how does MPM's machinery actually fire". Use MPM memories for
"what does the agent believe, why, and with what evidence". All three are
required for the closed cognitive loop.

---

> **From here on, the document describes how the system is built.** §1–§5 cover what MPM is, why it isn't a memory system, the cognitive model, the belief lifecycle, and how to operate it. The remaining sections and appendices explain how it works — for readers writing patches or evaluating the architecture.

## 6. System Architecture

MPM intentionally separates persistent cognition from runtime behaviour.

### 6.1 Core vs Runtime

*The architectural boundary between what the agent knows (stable) and how it behaves (evolvable).*

```
                    MPM
                     │
        ┌────────────┴────────────┐
        │                         │
        ▼                         ▼

    CORE                    RUNTIME

    Memories                Wake Context
    Decisions               Scheduling
    Theories                Personas
    Lessons                 Modes
    Evidence                Directives
    Confidence              Routing
                            Session Handoffs
```

The distinction is important. The Core describes what the agent knows. The Runtime describes how the agent behaves. Runtime systems may evolve. The Core should change very slowly.

Mature systems often owe their longevity to having a very small, stable core. Every feature that lives in Core must earn its place through years of usage evidence, not through the effort it took to build. Features that fail to justify themselves are removed. Engineers are sentimental about code; the regret log and disciplined review break that sentiment.

#### Execution Profile Routing

The substrate's LLM consumption is mediated through a five-layer routing chain:

```
   Skill              says 'reviewer'    (portable, install-agnostic)
     ↓
   Capability         says 'critic'      (operator-bound)
     ↓
   Component          says 'review profile' (substrate function)
     ↓
   Profile            says 'gpt-4o, tmp 0.2' (provider + params)
     ↓
   Provider                                (openai / ollama / ...)
```

**Motivating principle:** different cognitive functions have different model requirements. Memory synthesis wants strong reasoning and long context; the critic wants analytical and cheap; the scheduler wants cheap and reliable. One model doesn't fit every cognitive task, so operators configure each profile to be the model that fits its role.

**Why this matters:** skills are portable across installs. A skill references the capability `reviewer`; the install decides whether `reviewer` maps to `critic` (the substrate's term) or to an operator-named component. The runtime does the lookup. No code changes when operators rename their components.

The execution-profile abstraction is the substrate's primitive for this routing:

- `Config.ProfileFor(component)` — resolves a component name to a Profile.
- `Config.CapabilityFor(name)` — resolves a capability name to a component name.

The CLI surface (`mpm config profile|component|capability`) lets operators configure the routing without writing code. The MCP surface (`mpm call mpm_request_review ...`) lets agents invoke multi-component reviews against the same routing — the substrate's first orchestration primitive.

**No hard-coded component names.** Nothing in the substrate, and nothing in a skill, may name an operator's component directly. A skill names a *capability*; the install maps that capability to a component; the component maps to a profile; the profile names the provider and model. Every layer of that chain is resolved at runtime, which is what makes a skill portable across installs that named their components differently.

The command surface built on top of this routing — the two CLI personalities, the layered Stores → Services → Formatters → Encoders → Renderers → Commands stack, and the help taxonomy — is specified in [Appendix F](#appendix-f-cli--command-architecture).

### 6.2 Confidence Engine

*How the system derives belief from evidence rather than arbitrary LLM scoring.*

The Confidence Engine computes and tracks the system's belief in each artifact. The principles are stated in §3.3. This section is the **shape** — the evidence registry, the source-of-truth split, and the operations the agent can call. The mechanics (recompute atomicity, trigger wiring, transaction boundaries) live in Appendix C.

#### Evidence Registry

| Type | Default strength | Meaning |
|---|---|---|
| `observation` | 0.4 | Direct observation of an event |
| `test` | 0.7 | Result of an automated test |
| `reproduction` | 0.85 | Independently reproduced result |
| `challenge` | −0.6 | Evidence against an artifact |
| `decision_outcome` | 0.95 | Outcome of a recorded decision |
| `external_reference` | 0.6 | Cited source from outside the agent, named by the row's `reference_url` |

Override the default with `--strength`. Artifact types are a strict enum — the LLM cannot invent categories.

Initial confidence is also fixed by artifact type:

| Artifact type | Initial |
|---|---|
| memory | 0.8 |
| theory | 0.5 |
| decision | 0.6 |
| lesson | 0.7 |

#### Source of truth + cache

The stored `confidence` column is a performance cache. The evidence ledger is the source of truth. If they disagree, the cache is wrong. `mpm ops confidence recompute` triggers a manual recompute; `mpm_confidence action=history` derives its view from evidence, not the cached column.

**Time decay is maintained, not implied.** The formula subtracts `λ · days` of elapsed time, but a cache does not change by itself. A bounded maintenance pass keeps it honest: `mpm ops confidence decay` (also run by the `confidence_decay` scheduler task, cadence-gated and **off by default** — see *The scheduled pass is OFF by default* below) recomputes at most `confidence.decay.limit` due artifacts per invocation, and only those not checked within `confidence.decay.min_age_hours`. Each artifact is recomputed and its `confidence_checked_at` watermark advanced in one transaction, so a failure retries exactly that artifact and a completed pass is a no-op until the minimum age elapses. An unchanged result advances the watermark but appends no `confidence_history` row; a changed result goes through the same authoritative path as an evidence event, including cascade crossings. Participants are memory, theory and decision rows (the `memories` table). Lessons (`lessons_base`) are not part of this pass: their cached confidence is not consulted by any gate, and adding a second watermark surface is a follow-up rather than a silent omission.

**The scheduled pass is OFF by default.** The mechanism exists; the *schedule* is an operator decision. A substrate that decays confidence unattended changes the value a retrieval ranking sees, without anyone asking — and the defaults that made it run were selected silently, with no operator decision recorded anywhere. The approved policy (issue #92, operator decision 2026-10-29) is:

| key | value | meaning |
|---|---|---|
| `confidence.decay.enabled` | **0** | the scheduled pass is **off**; it runs only on an explicit opt-in |
| `confidence.decay.interval_hours` | 6 | minimum time between two passes |
| `confidence.decay.limit` | 100 | artifacts recomputed per pass (hard cap 1000) |
| `confidence.decay.min_age_hours` | 24 | artifacts checked more recently than this are skipped |

The four numbers live in `internal/core` (`DefaultConfidenceDecayEnabled`, `DefaultConfidenceDecayInterval`, `DefaultConfidenceDecayLimit`, `DefaultConfidenceDecayMinAge`) because the core owns the pass; the scheduler reads them from there, so the code, this document and the tests cannot drift apart.

**How to enable it.** Set `confidence.decay.enabled = 1` in `system_config` (the authoritative record of an operator's decision), or export `MPM_CONFIDENCE_DECAY_ENABLED=1` for the scheduler's environment when the key is absent from `system_config`. **How to disable it:** set the key to `0`, or unset the variable.

**Configuration precedence.** `system_config` is read first, then the environment, then the built-in default. So an **absent** key means "the operator never chose" and takes the default (off); an **explicit** value in `system_config` always wins, including an explicit `0`; and the environment variable is a *fallback*, not an override — an operator who exported `MPM_CONFIDENCE_DECAY_ENABLED=1` against an install that already had `confidence.decay.enabled = 0` is ignored.

**What an upgrade changes.** Nothing is written to `system_config` by the upgrade, so nothing can be clobbered. An install that never chose a value had **no** row for `confidence.decay.enabled` and therefore starts **off** after the upgrade — that is the intended consequence of the decision, because the old default was selected silently and there is no operator intent to preserve. An install that *did* choose (explicit `1` or explicit `0`) keeps its choice.

**The manual command is not the schedule.** `mpm ops confidence decay` is an explicit, on-demand operator action and is not gated by `confidence.decay.enabled` — the operator typed it, so it runs. It remains subject to every trust-boundary rule below; what the switch controls is the *unattended* pass.

**Decay is not evidence, so the pass may never promote on the strength of elapsed time.** Time decay is a decay: it moves a confidence value *down*, and it creates no evidence while doing so. A recompute whose derived value would exceed the stored one is therefore not necessarily a recomputation — it may be a promotion, and a promotion belongs to the evidence path alone. Three rules, all enforced in `recomputeConfidenceAt` rather than in each caller:

* **No recompute except an evidence event may undo a trust demotion.** An artifact whose confidence was set by a trust-boundary action rather than by the formula keeps that value: a memory whose status is `challenged`, a memory restored from a challenge (the restore clears the status but leaves the confidence at the floor, so the restored memory is a participant of the maintenance pass), a superseded decision, and an invalidated decision. For the first three the evidence ledger is empty or neutralised — a challenge expires the memory's evidence rows, so a challenged or restored memory has none — so the formula would derive the *initial* confidence and the pass would promote them. An **invalidated** decision is the exception: invalidation does not touch the evidence table, so its ledger can still be live. There the derived value is justified by real evidence, and it is the demotion marker itself that holds the value down. The guard clamps *raises* only: a decay that moves the value down is still applied, because lower confidence is the conservative direction and freezing the value would reintroduce exactly the stored/derived divergence this pass exists to remove. An evidence event is exempt, because fresh evidence is what re-elevates a demoted artifact — without that exemption the challenge cycle would be permanent.
* **The maintenance pass may not promote an artifact that has no live evidence.** The formula's value for such an artifact is the *absence-of-evidence* baseline — the per-type initial confidence, decayed from the artifact's creation — rather than a statement about support. The pass may still reconcile a cached value that its live evidence supports; that is a repair, not a promotion. The operator's manual recompute is a repair tool and is deliberately not bound by this rule, but it is bound by the rule above.
* **The maintenance pass never triggers the upward "foundation proven" crossing.** "This foundation is now solid" is a statement about evidence, and the pass creates none: it only notices that a cached value moved. Letting it emit that event would let unattended maintenance declare a theory proven — the automatic approval of an uncertain finding, and a coupling to the critic-arming surface that maintenance has no business with. The downward crossing is inherited unchanged: a decay that crosses the invalidation threshold enqueues the same `confidence_floor` intent an evidence-driven recompute would.

The pass is also **cancellable**. It observes cancellation at the artifact boundary: the artifact in flight completes, the ones not reached keep their old watermark and stay due, and the cadence marker is not advanced — gating an unfinished backlog behind the interval would hide it for no reason.

This is one of the four enforcement patterns that make MPM's guarantees stick. See **Appendix C** for the rest (property tests, AST guard rails, self-heal whitelist + escalation).

### 6.3 Retrieval Architecture

*Combines lexical and semantic signals into a single ranking — because no single signal is sufficient.*

MPM combines two retrieval signals:

- **Keyword ranking** — SQLite FTS5 with BM25.
- **Semantic similarity** — 768-dim embeddings, cosine distance.

The hybrid score is a weighted blend of BM25 and cosine similarity:

```
combined_score = vector_weight × normalized_cosine + (1 - vector_weight) × sigmoid(BM25)
```

with `vector_weight = 0.5` by default. Use `--semantic` to drop BM25 and search by embedding similarity alone.

**What the current ranker does NOT consume.** `weight`, `reinforcement_count`, and `last_accessed_at` are stored on every memory but **do not influence ranking order** today. They are surfaced in the projected payload so agents can reason about provenance ("this memory was reinforced 4 times") and in `formatRationaleForMemory` to render the human-readable `weight N · Mx ref` string, but they are not part of `combined_score`. The `DefaultRanker` returns the FTS / hybrid score unchanged — see `internal/core/hybrid_search.go::HybridSearch`. Future rankers can consult `retrieval_metadata` to blend a reuse-adjusted score; today this is aspirational.

> **If you want a memory to surface higher, write better content.** Lexical match and semantic similarity respond to the words you put in. `mpm reinforce` increases the displayed `reinforcement_count` but does not change retrieval order.

> **FTS5 tokenization contract.** The `lessons_fts` and `memories_fts` indexes use SQLite's FTS5 with the `porter unicode61` tokenizer (English stemming, ASCII case-folding). Hyphens, underscores, and dots are SPLIT — `"lazy-start"` becomes two tokens `lazy` and `start`. Queries are auto-expanded with prefix wildcards per token (`lazy* AND start*`), so the FTS5 contract is implicit-AND across all tokens. FTS5 special characters (`"`, `(`, `)`, `*`, `+`, `-`, `:`) are stripped from query input; agents querying MPM should pass natural-language query strings rather than raw FTS5 syntax. The contract is enforced in `internal/core/fts5_query.go::BuildFTS5Query` and taught in the `mpm_lessons action=search` / `mpm_memory action=query` tool descriptions so the agent doesn't have to memorise the tokenizer's quirks.

> **Implementation note:** The hybrid scoring function lives in `internal/core/hybrid_search.go`. The default embedding model is `nomic-embed-text` (768-dim), served by a **locally running Ollama instance** as the supported embedding inference provider. Ollama performs inference and returns vectors to MPM — the vectors are then persisted in the same SQLite database (alongside the memories they describe), partitioned into Voronoi cells by the shared IVF index (§6.5 Layer 1). Ollama is an inference dependency, not a separate persistence substrate or vector database; the configured embedding component can also be set to `"disabled"` (NullProvider) when semantic recall is not required.

#### Retrieval provenance in the query response

*A result set that does not say how it was found cannot be weighed — because "five results" and "five relevant results" are different claims.*

`mpm_memory action=query` returns a `retrieval` envelope alongside `memories`, and every row carries a `retrieval_source`:

| Field | Meaning |
|---|---|
| `retrieval.mode` | `hybrid` when an embedding provider is configured and the semantic arm ran; `lexical_only` when it did not. A `lexical_only` mode means a zero-hit cannot be blamed on semantic retrieval — no semantic retrieval was attempted. |
| `retrieval.sources` | Count of returned rows per channel (`hybrid`, `fts5`, `vector`, `lexical`). |
| `retrieval.semantic_only` | `true` when **every** returned row came from the vector arm with no lexical match. `false` when there are no rows. |
| `retrieval.vector_weight` / `retrieval.retrieval_threshold` | The scoring configuration in force, so an unexpected ordering can be attributed to a ranking choice rather than a data problem. |
| `memories[].retrieval_source` | Per-row channel: `hybrid`, `fts5`, `vector`, or `lexical` (full-text fallback path). |

`sources` and `mode` are deliberately not derivable from one another. "No embedding provider configured" and "provider configured, nothing matched" both yield a lexical-only result set, but they call for opposite responses from the caller — fix the configuration, versus rephrase the query.

`semantic_only` is the field that carries the weight. A `vector` row is an embedding near-neighbour, not a match against the query's terms, and with a cosine-similarity arm such rows can be returned for queries with no meaningful relationship to their content. When `semantic_only` is true, the result count should be read as *"N nearest neighbours"*, not *"N answers"*.

**Zero-hit diagnostic.** When a query returns zero rows and carries more than one FTS5 term, the response includes a `hint` naming the terms FTS5 ANDed together and stating that the failure is a match failure rather than a score filter. It is deliberately narrow: lexical-only rows are exempt from `retrieval_threshold` (BM25 is naturally negative, so a floor would delete nearly every useful lexical hit) and the default `-3.0` cannot fire against the vector arm at all (cosine similarity in `[0,1]` scaled by a `[0,1]` weight). A zero-hit is therefore a **match** failure with one unmatchable term, and the recovery is to reduce the query — not to adjust a threshold that was never applied.

**Memory provenance (`mpm recall --why`):** every result can be annotated with the score breakdown that retrieved it. Pass `--why` to see per-result `[why]` lines showing the FTS5 terms that matched, the cosine similarity (when vector search contributed), and the stored weight / reinforcement_count metadata. The metadata fields are surfaced for **provenance / display only** — they are not part of the ranking score, so changes in `reinforcement_count` do not move a memory up or down the list. Useful for "why did the agent pick this memory?" introspection without re-running the search.

> **Retrieval ranking determines what is surfaced. Confidence determines what is believed.** A frequently retrieved artifact is not necessarily a trusted artifact.
>
> The hybrid score above ranks by relevance; it says nothing about how strongly the system believes the surfaced artifact. Confidence is derived from the evidence ledger (§6.2) and evolves through the challenge lifecycle (§4.5). An artifact can be top of the recall list with low confidence, or low in the list with high confidence — both states are common and correct. Conflating the two axes is the most common read of retrieval output; it is also wrong.

**LTM promotion:** `weight ≥ 10` OR explicit `mpm promote` OR auto-ingested `.md` file.

#### Semantic recall contract — `mpm recall --semantic`

*A ranked candidate is not a verified answer — because a vector-nearest-neighbour search says "these are the closest rows", not "these rows answer the question".*

`mpm recall --semantic` ranks by embedding similarity alone. Its JSON output carries an explicit, machine-readable statement of what that output *is*:

| Field | Meaning |
|---|---|
| `count` | The actual number of returned entries. |
| `retrieval_status` | `no_candidates` — the ranker returned nothing. `candidates_unverified` — the ranker returned ranked candidates whose relevance to the query has **not** been established. |
| `search_mode` | `hybrid`. Unchanged by this contract. |
| `memories` | Always an array — `[]` when nothing was returned, never `null`, never absent. |

The contract rules:

1. **The envelope is always valid.** `mpm recall --semantic --json` exits 0 and emits a parseable JSON object whether or not the ranker produced candidates. An empty result is a successful, fully-described outcome, not a silent plain-text message.
2. **`no_candidates` and `candidates_unverified` are different claims.** The first says there was nothing to rank. The second says there *was* something to rank and its relevance is unverified. A consumer that collapses them will read a nearest-neighbour list as an answer set.
3. **A high similarity score never means "verified relevant".** `score` and `vector_similarity` are **ranking signals** — not probabilities, and not answerability confidences. MPM ships no calibrated answerability classifier: none could be measured to be supportable without sacrificing legitimate answerable queries, paraphrase queries among them (see the calibration note in `internal/core/hybrid_search.go` for the rejected threshold and gap policies and the recall cost they carried).
4. **An embedding-provider failure is an error, not an empty result.** If the provider fails, returns an empty vector, or the vector channel errors, `mpm recall --semantic` exits non-zero with a diagnostic. It never reports "nothing found" for a retrieval that could not be performed. That is the difference between *nothing matched* and *we could not look*.
5. **The human-readable path says the same thing.** The text output labels the list *"Ranked candidates — relevance not established"* and reports an empty result as *"No candidates returned for: …"*.
6. **The lexical path is unchanged.** `mpm recall` without `--semantic` keeps its existing envelope and existing behaviour; `count` and `retrieval_status` are additions to the *semantic* envelope only.

**What this contract does not do.** It does not identify unanswerable queries. A nonsense query still returns its nearest neighbours — now labelled explicitly as unverified candidates instead of presented as answers. Calibrated abstention was measured and rejected; the measurements and the reason are recorded in the calibration note in `internal/core/hybrid_search.go` and in `docs/ISSUE-15-PHASE-A-REPORT.md`.

**Scope of the contract.** `retrieval_status` is a field of the **CLI semantic-recall** envelope. The MCP envelope does not carry it — that surface already has its own provenance contract (`retrieval.mode`, `retrieval.sources`, `retrieval.semantic_only`, per-row `memories[].retrieval_source`) and extending it is a separate decision. Likewise, the pre-existing `HybridSearch` callers keep the legacy behaviour of degrading a vector-channel failure to a lexical result set rather than erroring; only the CLI semantic path reports such a failure as an error. These are deliberate scope boundaries, not omissions.

#### Concept Drift Detection

Concept drift detection — autonomously identifying paradigm shifts where historically trusted knowledge is decaying under a sudden barrage of new counter-evidence — is implemented as a **synchronous** operation that runs inline with `mpm_memory action=query` (no background ticker). The detection signature:

| Signal | Threshold |
|---|---|
| Baseline | Artifact achieved high status historically (`peak_confidence >= 0.85`) |
| Velocity | ≥ 2 recent challenges or negative-strength observations within the last 7 days |
| Delta | Confidence has dropped ≥ 0.25 and sits below the distrust threshold (`< 0.60`) |
| Lifetime | ≥ 3 total lifetime negative evidence pieces (prevents one-off flukes) |

When a drifting memory triggers this signature, the engine quarantines the memory (sets `concept_drift: true`), proposes a pending theory, and survives restarts via SQLite-native dedup. Drift detection is pure-SQLite — no separate process, no separate timer, no panic-recovery surface to maintain. A drift missed last query is just as catchable next query.

### 6.4 MCP Integration

*Bridges JSON-RPC from any MCP-aware host to the CoreDB contract — agents see tools, not SQL.*

MPM offers **two** host-facing transports over one substrate, and the distinction matters because they are not interchangeable:

| Transport | Binary / package | What the host gets | Status |
|---|---|---|---|
| **MCP over stdio** | `mpm-mcp` (Go) | The full registry as native tools, filtered by default to the compact 3-tool surface; `MPM_EXPOSE_ALL_TOOLS=1` restores the full set | Supported, host-agnostic |
| **OpenCode plugin** | `agent_installation/mpm-opencode` (TypeScript) | 17 typed tools registered directly in the host, with `mpm call` as the CLI fallback for the rest | Supported — this is what the OpenCode installer sets up |

The Go binary is the substrate for both: the plugin is a thin transport shim that stringifies its payload and spawns `mpm call <tool> --payload '<json>'`. It carries no domain logic, no LLM prompts and no caching.

Historical note: the 2026-06-23 migration replaced an earlier *per-agent* plugin model (one TypeScript wrapper per host, each calling the CLI via `child_process`) with the MCP server, and for a time `mpm-mcp` was the only integration surface. The 2026-10-16 OpenCode port reintroduced a single host-specific plugin — for one host, on purpose — after the MCP-only surface proved too small for daily use on that host. The two-transport model described above is the current contract.

For a step-by-step recipe for connecting OpenCode — including the plugin registration, the `MPM_PROVENANCE_*` environment variables, and the wake-context injection path — see [`agent_installation/mpm-opencode/README.md`](../agent_installation/mpm-opencode/README.md).

#### The isolated reviewer agent

A **review** subagent runs in a child session with the parent's tool surface. On 2026-11-15 a review subagent wrote a memory into the operator's **live** MPM database through the `mpm_memory` tool, against an explicit instruction not to touch it. A written instruction was not enough, and could not have been: the tool was still **registered** for the reviewer, so "do not call it" was the only thing standing between a review note and a write into the operator's substrate.

The first fix was a **permission layer** of pattern rules: deny the MPM tools by name, deny the binaries wherever they are named, deny the live workspace paths. Twenty-three independent reviews established that the pattern was never complete — a rule that does not name a route is not a closure, and a pattern matcher is not a boundary. The second fix is **capability removal**, and it is the one in force.

The canonical definition is [`agent_installation/mpm-opencode/templates/agents/mpm-reviewer.md`](../agent_installation/mpm-opencode/templates/agents/mpm-reviewer.md), installed by `agent_installation/mpm-opencode/scripts/install_reviewer_agent.py` into `~/.config/opencode/agents/mpm-reviewer.md`. The install is part of the **canonical install flow** (`agent_installation/mpm-opencode/install.sh` and `make install`), because a fresh install with no reviewer definition would run the review under the host's default surface. It is a **framework permission definition**, not an operating-system boundary.

**The architecture: framework permissions, no OS boundary.**

MPM-managed operating-system containment has been **removed**. There is no
bubblewrap namespace, no user/network namespace, no `sandbox_exec` tool, no
`reviewer_bwrap.py`, and no inference sidecar. The reviewer runs as an
ordinary child process under the configured agent framework, with the
operator's environment.

The shipped `mpm-reviewer` definition is a **permission definition**:
default-deny (`action: "*"`, `resource: "*"`, `effect: deny`) with the
READ tools (`read`, `grep`, `glob`, `list`) as its only allowed actions, and
every MPM substrate tool denied. That is what the agent framework enforces.
It is **not** an operating-system privilege boundary, and MPM does not
claim one: an agent with the operator's operating-system permissions can
reach what the operator can reach.

**What remains MPM's, and is unchanged.** The review runs in a disposable
checkout of the EXACT revision; the reviewed revision is read from that
snapshot by the host; the findings are captured from the native message
stream and only assistant-authored text can be transcribed as a verdict;
the session's reported model is checked against the configured one; and the
reviewer never runs in the worker's workspace or under the worker's agent
definition.

**Responsibility split.** Tool permissions and agent execution policy
belong to the agent framework. Filesystem, network, credential and
privilege isolation belong to the deployment environment — an externally
managed container, a dedicated user account or a virtual machine. MPM
neither manages nor certifies that isolation. See
[`docs/dev/continuity-001-containment-removal-amendment.md`](dev/continuity-001-containment-removal-amendment.md).

**Migration.** An environment that still sets the removed containment
variables (`MPM_OPENCODE_SIDECAR_KEY`, `MPM_OPENCODE_SIDECAR_UPSTREAM`,
`MPM_OPENCODE_SIDECAR_MODEL`, `MPM_OPENCODE_REVIEWER_KEY`,
`MPM_OPENCODE_PLUGIN`) is refused with a diagnostic naming them, until the
operator removes them or sets `MPM_CONTAINMENT_REMOVED_ACK=1` for one
transitional release.

#### MCP tool surface

The MCP server exposes the full MPM substrate as native function calls. Adding a new tool is a single Go function — no plugin path, no shell wrapper, no parallel documentation.

The **default model-facing surface** is the compact 3-tool set: `mpm_memory`, `mpm_context`, `mpm_help` — **intentionally fixed**, not derived. Hosts receive this on session start; the model sees a small, stable surface covering the core loop: memorise and recall (`mpm_memory`), wake refresh, directives, routing and the activity feed (`mpm_context`), plus handoff through `mpm_context` action `write_handoff` (see the handoff table below), and capability discovery (`mpm_help`). It does **not** cover skills, work items, topics, references or the scratchpad — those need `MPM_EXPOSE_ALL_TOOLS=1` or the `mpm call` fallback. The OpenCode plugin is the exception: it registers 17 typed tools directly, so every one of them is native there. The block below lists the **Registry entries** — the internal substrate; the count is derived dynamically from the live Registry and grows or shrinks as tools are added or removed. The full registered MCP surface includes those Registry entries plus the `mpm_help` discovery closure and the `mpm_route` router (both registered at server init by `cmd/mpm-mcp`); the on-wire tool count is `len(Registry) + 2` — 28 with the 26 entries above. The agent discovers specialist tools on demand via `mpm_help`'s `list`/`show` actions; those same actions are reachable over the CLI fallback (`mpm call mpm_help --payload '{"action":"list"}'`), so a host with no native tool surface can still enumerate the surface instead of consulting a hard-coded tool list. Tools filtered out of the default `tools/list` are NOT directly callable over the compact MCP transport; reach them through `mpm call <tool> --payload '...'` (CLI fallback, every host) or by setting `MPM_EXPOSE_ALL_TOOLS=1` on the MCP env block to restore the full registered MCP surface natively.

```
<!-- tools:begin — auto-generated by `go generate ./internal/tools/`. Do not edit by hand. -->
mpm_memory               mpm_theories             mpm_decisions
mpm_lessons              mpm_topics               mpm_references
mpm_evidence             mpm_confidence           mpm_retrieval_diagnose
mpm_context              mpm_skills               mpm_wakes
mpm_handoff              mpm_scratchpad           mpm_system
mpm_log_to_changelog     mpm_request_review       mpm_resolve
mpm_blob_read            mpm_blob_search          mpm_work
mpm_assignment           mpm_pigeonhole           mpm_orientation
mpm_activation           mpm_continuity
<!-- tools:end — auto-generated by `go generate ./internal/tools/`. Do not edit by hand. -->
```

Wiring an unsupported host: add `mpm-mcp` to that host's MCP server config. The installed server binary is at `~/.mpm/bin/mpm-mcp`; a developer build lands in `.build/bin/mpm-mcp` and must be promoted with `make install` before it is used to serve an agent.

#### Supported integrations at a glance

**OpenCode and Claude Code are the supported agent hosts in this release.**
The Pi, Hermes and OpenClaw adapters were retired on 2026-10-27; their
directories are gone from the tree. Retiring an adapter stops MPM from
*configuring* that host. It does not touch an integration an operator already
has, and the diagnostic no longer reports it. The Claude Code adapter was
restored on 2026-12-24 with explicit identity/project binding, a verified
SessionStart wake hook and fail-closed orientation handling.

| Host | Mechanism | Wake delivery |
|---|---|---|
| **OpenCode** | TypeScript plugin (17 typed tools + `mpm call` CLI fallback to the full registry) + the `AGENTS.md` managed block | Automatic (push into the system prompt before the first model call) |
| **Claude Code** | Canonical `mpm-mcp` stdio server + `CLAUDE.md` managed block + SessionStart hook with explicit identity/project binding | Verified automatic first-turn wake injection through `hookSpecificOutput.additionalContext`; fail-closed notice + explicit `read_wake_context` recovery when verification fails |

Both adapters propagate the host-owned native session id as
`MPM_PROVENANCE_FRAMEWORK_SESSION_ID` when the host exposes it: the Claude Code
SessionStart hook accepts a bounded printable `session_id` from its JSON stdin
payload (falling back to `CLAUDE_SESSION_ID`), and the OpenCode plugin attaches
`sessionID` on native tool and wake calls. OpenCode shell-tool invocations
receive no host session id from the host hook contract and are therefore not
attributed to a guessed session; their rows retain `framework_session_id =
NULL` rather than inventing one. `mpm call` and the MCP server both read
`MPM_PROVENANCE_FRAMEWORK_SESSION_ID` into `ActiveContext.FrameworkSessionID`;
the MCP server cannot observe a Claude Code session id that the host does not
place in its environment.

The mechanism details, installation steps and host-specific constraints live in
[`agent_installation/`](../agent_installation/README.md); the procedural manual
is [`agent_installation/INSTALL.md`](../agent_installation/INSTALL.md).

**Unsupported hosts.** The substrate is host-independent: `mpm`,
`mpm call <tool> --payload '<json>'` and the `mpm-mcp` stdio server work from any
host. What an unsupported host lacks is the managed behavioural block and
host-native wake-context delivery. Wiring one is a manual job — add `mpm-mcp` to
that host's MCP server configuration — and MPM neither ships nor supports an
adapter for it.

**Handoff, and why it has three spellings.** The record is `mpm_handoff`
(action `write`). How you reach it depends on which surface you are standing on,
and the three surfaces are genuinely different — not aliases of each other:

| Surface | Handoff call |
|---|---|
| OpenCode plugin | `mpm_handoff` — a native tool |
| Compact MCP surface (`mpm_memory`, `mpm_context`, `mpm_help`) | `mpm_context` action **`write_handoff`** / **`read_handoff`** — the MCP adapter routes them to the `mpm_handoff` handler |
| Registry / CLI (`mpm call <tool>`, `mpm_help`) | `mpm call mpm_handoff --payload '{"action":"write","params":{…}}'` |

The asymmetry is deliberate and it is the one thing to get right: the compact
MCP wrapper publishes a *shorter, different* action vocabulary than the
registered `mpm_context` entry. `mpm call mpm_context --payload
'{"action":"write_handoff"}'` therefore **fails** with `unknown action`,
because the CLI enforces the registered enum — use `mpm_handoff` there. The
MCP wrapper's vocabulary is documented at
`cmd/mpm-mcp/tools.go` (`CompactMpmContextActionVocabulary`), and
`internal/core/tools/compact_surface_filter_test.go` pins that the default
surface is exactly three tools.

#### Single source of truth: `internal/core/tools/registry.go`

Both the CLI (`mpm call <tool>`) and the MCP server iterate the same registry — a package-level `[]Tool` slice in `internal/core/tools/registry_list.go`. Each entry holds:

- `Name` — the tool identifier (used by both surfaces)
- `Description` — short prose shown to MCP clients
- `Schema` — JSON-Schema (raw bytes, parseable by both surfaces)
- `Handler` — `func(dm *DatabaseManager, ac *ActiveContext, payload map[string]interface{}) (interface{}, error)`. Same function called by both surfaces.

Adding a new tool: write `handleFoo` in `internal/core/tools/handlers.go` (one function), append a `Tool{...}` entry in `internal/core/tools/registry_list.go`. Both the CLI dispatcher and the MCP server pick it up automatically.

#### Partial results on the error path

A handler may return **both** a structured result and a non-nil error. `mpm_system action=compact` does this on a mid-drain batch failure, returning the full drain result — `batches_processed`, `raw_processed`, `lessons_created` (always 0 — the drain records pending proposals, not trusted lessons), `proposals_created`, `proposal_ids`, `raw_remaining`, `actionable_pending`, `semantic_stages_spent`, `rows_deferred`, `stop_reason`, `failed_batch`, `failure_reason` — alongside the error. That result is the only way a caller learns *which* batch failed and *how much* work already committed; earlier batches are durable and must not be re-attempted. The same projection is used on the success path and the failure path, so a field is never missing precisely when a caller most needs it.

Both transports preserve it:

- **CLI** (`mpm call`): the stdout envelope merges the diagnostic fields alongside `{"success":false,"error":…}`. The envelope stays a single line of parseable JSON, and the exit code stays `1`.
- **MCP**: the tool result stays `IsError: true` and its first content block remains the `"<tool> failed: <err>"` text. The structured diagnostic is **appended as an additional content block** under a `partial_result` key.

Two invariants hold on both surfaces:

1. **A failure is never reported as a success.** `success` is forced to `false` and `error` to the Go error text *after* the partial result is merged, so a handler cannot launder a failure into a success by setting those fields in its own payload. MCP likewise never returns a successful result merely to carry metadata.
2. **No result means no change.** A handler returning `(nil, err)` — the common case — produces exactly the pre-existing envelope. Nothing is added to the response.

Because the rule lives in the transport rather than in any one handler, it applies to every action that returns a partial result, not only `compact`.

#### MCP/CLI parity: what is exposed via both surfaces

Every `mpm call <tool>` entry has a matching MCP tool spec; both call the same `CoreDB` methods. The one tool that is not a Registry entry — the `mpm_help` discovery closure — is reachable through `mpm call mpm_help` as well, and both **discovery** transports serve the same catalogue, so discovery never reports a different schema depending on which discovery transport was used. (That parity is between the two ways of asking for discovery. It is not a claim that a tool's registered schema is the schema its native compact MCP wrapper publishes — see the `mpm_help` actions paragraph below.) The set of names `mpm call` can reach without a Registry entry is defined once (`tools.CallRoutedTools`) and is read both by the CLI dispatcher and by the agent-protocol documentation guard, so a name cannot be documented as reachable and then fail at call time. The full Registry has **26 entries** (the full MCP surface is 28 — those 26 plus the `mpm_help` discovery closure and the `mpm_route` router, both registered at server init by `cmd/mpm-mcp`; the default compact surface is 3). Of those 26:

- **20 aggregator tools** (`{action, params}` shape): `mpm_memory`, `mpm_theories`, `mpm_decisions`, `mpm_lessons`, `mpm_topics`, `mpm_references`, `mpm_evidence`, `mpm_confidence`, `mpm_context`, `mpm_skills`, `mpm_wakes`, `mpm_handoff`, `mpm_scratchpad`, `mpm_system`, `mpm_work`, `mpm_assignment`, `mpm_pigeonhole`, `mpm_orientation`, `mpm_activation`, `mpm_continuity`. These cover the daily cognitive workflow: read/write memory and the memory feedback loop (`mpm_memory` actions `save`/`query`/`show`/`delete`/`restore`/`reinforce`/`weaken`/`snooze`/`set_weight`/`patch`/`promote`/`review`/`synthesize`/`challenge`/`commit_milestone`; permanent shredding is operator-only on the CLI and refused here), lessons, topics, references, theories, decisions, evidence, confidence, route + wake + directives, cross-session handoff (`mpm_handoff` actions `write`/`read`/`list`/`shred`), intra-session scratchpad (`mpm_scratchpad` actions `flush`/`read`/`discard`/`promote`), work tracking (`mpm_work` — same Fat-RPC pattern), assignment coordination (`mpm_assignment` — the agent-facing half of Continuity 001; creating a project, creating a root and recording an operator approval are **absent** from it, and reachable only through the operator's own CLI verbs), and system maintenance + health.
- **6 standalone tools** (each with its own narrower schema): `mpm_retrieval_diagnose` (per-node BM25 diagnostic with 3-stage trace; CLI form `mpm call explain_retrieval`), `mpm_resolve` (resolves `mpm://blob/<id>` / `mpm://memory/<id>` / `mpm://lesson/<id>` / `mpm://theory/<id>` / `mpm://work/<id>` URI pointers with a default 512-byte cap for non-blob artifacts, a per-request `max_bytes` content ceiling, and `full=true` complete-content retrieval delivered in bounded `offset`/`next_offset`/`has_more` pages below the spill threshold), `mpm_blob_read` (raw blob fetch by id, 256 KiB server ceiling), `mpm_blob_search` (pointer search across the blobstore), `mpm_log_to_changelog` (self-report agent work tied to a git commit SHA), and `mpm_request_review` (concurrent multi-component review).

**`mpm_help` actions.** `list` enumerates every Registry entry with a one-line summary (bounded to at most 200 UTF-8 bytes; the full description stays available from `show`) and its `mpm call` form — a summary, deliberately carrying no schemas. `show` returns one tool's full description **and** its registered JSON input schema under `input_schema`: the action vocabulary, the required fields and the nested `params` properties, returned as a JSON object rather than an escaped JSON string. The schema is the Registry's own schema — the same object the MCP surface publishes, not a second hand-written summary — and it is the tool's published contract, not runtime enforcement: there is no JSON-schema validation in `mpm call`, the runtime dispatcher or the MCP server, and the handler remains authoritative for acceptance and refusal at call time. A description says what a tool is for; the schema documents which actions and fields the contract accepts, which is why `show` returns both. Per-action `oneOf` branches may carry a `description`, an `x-mpm-effect` annotation distinguishing read-only from state-changing actions, and `examples`; `show` returns those fields verbatim.

**CLI discovery page.** `mpm call <tool> --help` (and `-h`, or `mpm help <tool>`; `mpm help mpm_help` matches `mpm call mpm_help --help`) renders the same registered schema as an on-demand, human- and agent-readable page without opening a database, executing an action, writing a handoff, or consuming wake state: valid actions with their effect annotations, per-action `params` fields with required/optional markers (including required-only branches whose field definitions come from shared top-level `params` properties, and nested `params.oneOf` alternatives), types (including `array<string>`), defaults and accepted enum values, and the schema's concise valid examples as copyable `mpm call <tool> --payload '…'` invocations. `mpm call mpm_help --payload '{"action":"show","params":{"tool":"<name>"}}'` remains the machine-readable JSON path. Discovery is capability documentation, not authority — handler validation and refusal rules still apply at call time — and it is deliberately on demand: startup instructions and wake payloads do not embed the tool catalogue.

**What `input_schema` is, and what it is not.** It is the tool's **registered** schema: the CLI / substrate vocabulary that `mpm call` enforces. It is not the schema the native **compact** MCP wrapper for the same tool publishes. The compact wrappers deliberately publish simplified input schemas, and a compact wrapper may additionally accept transport-specific actions the registered action enum does not list. `mpm_context` is the concrete case: its compact wrapper accepts `write_handoff` and `read_handoff` — the session-continuity actions, which the compact adapter (`contextAdapter`) rewrites to `write`/`read` and routes to the `mpm_handoff` handler — while the registered `mpm_context` action enum does not contain them and the registered handler rejects them as unknown actions. The two surfaces are genuinely different contracts, and discovery reports the registered one. No tool's schema was changed to make the documentation look consistent: the distinction is documented, not erased.

A handful of CLI commands are intentionally **NOT** exposed via MCP/call because they are operationally distinct (destructive, cron-friendly, or human-gated):

| CLI command | Why CLI-only |
|---|---|
| `mpm ops doctor` | Diagnostic report; agents don't need to run it, scheduled cron does |
| `mpm ops lint` | Pre-commit / CI hook; agents should never invoke regex validation |
| `mpm ops backfill-embeddings` | Bulk operation; runs on a schedule, not per-request |
| `mpm ops synthesize` (bulk) | Per-memory synthesis IS exposed as `synthesize_memory`; bulk scan is human-initiated |
| `mpm ops gc --review` / `--purge` / `--shred-negative` | Destructive mass operations; core safe `gc_run` IS exposed |
| `mpm ops changelog build` | Release engineering; not an agent task |
| `mpm ops maintain` | Maintenance wrapper; individual ops below are exposed |

If an agent needs any of these, the operator should run it explicitly. Tool calls that could damage state are intentionally kept on the human-facing CLI where the cost of a misclick is bounded by the operator's attention.

#### Output policy and pointer mechanics — the four layered thresholds

MCP tool results pass through several size caps as they travel outward; the four numbers below are deliberate, not duplicates, and they operate at different stages. A reader of one file alone (e.g. only `output_policy.go`) would otherwise see one cap and not realize three others exist.

| Threshold | Value (default) | Where it lives | What it bounds | Override |
|---|---|---|---|---|
| MCP transport spill boundary | 20 480 B | `internal/core/tools/output_policy.go` (was 10240; raised 2026-09-05) | Marshalled tool result returned via `mcpAdapter`. If larger, the result is spilled to blobstore and a `mpm://blob/<id>` pointer envelope is returned. | env `MPM_MCP_MAX_RESULT_BYTES` |
| `BoundInlineContent` field echo | 2 048 B | `internal/core/output_limits.go:23` | Truncates an inline echo (e.g. `mpm_memory save` echoing the just-saved fact) and flags `content_truncated: true` so the caller can detect the cap. | not user-overridable |
| Pointer resolver default | 512 B | `cmd/mpm-mcp/tools.go` (`resolveMemory`, `resolveLesson`, `resolveTheory`, `resolveWork`) | Default `maxBytes` for `mpm://memory/<id>`, `mpm://lesson/<id>`, `mpm://theory/<id>`, `mpm://work/<id>` resolution via `mpm_resolve`. Caller can request more via `max_bytes`; `full=true` bypasses the projection/max_bytes cap. | caller-controlled per call |
| Pointer resolver response pagination | `DefaultOutputThresholdBytes() - 1024` (~19 KiB) | `internal/core/tools/handlers.go` (`resolvePageResponse`, `fitResolveResponseBudget`) | Every `mpm_resolve` response (including `full=true` and large `max_bytes`) is returned as UTF-8-safe bounded pages with `offset`, `bytes_returned`, `next_offset`, `total_bytes`, `has_more` and `bounded`. While `has_more` is true `next_offset` strictly advances (at least one whole rune, even when `max_bytes` is smaller than that rune). Metadata that cannot fit alongside a progress page is omitted with `metadata_truncated:true` and `metadata_bytes`. Follow `next_offset` while `has_more` is true; the MCP adapter refuses recursive spill rather than creating another blob pointer. | follows the MCP threshold/env; not separately overridable |
| `mpm_blob_read` server ceiling | 256 KiB | `internal/core/tools/handlers.go:handleMpmBlobRead` | Hard ceiling on explicit `max_bytes` requests; a caller asking beyond it has the request capped to serverMax. | not user-overridable |
| CLI `memory search/list` text snippet | 500 chars | `cmd/mpm/handlers_memory.go:527, 677` | CLI text-mode snippet cap; only present on the CLI surface, not on the MCP response. | not user-overridable |
| `mpm_lessons`/`mpm_memory` summary projection | 256 chars | `summarize.go:SummarizeBounded(content, 256)` | Hard rune-bounded `summary` field when `projection=summary` (the default). The `pointer` field returned alongside tells callers how to fetch full content. | `projection=full` opt-in |
| Wake-context gather cap | 32 KiB | `internal/core/wake_context.go:599` (`MaxWakeContextBytes`) | Hard cap on the JSON wire form of the wake-context payload. If a payload exceeds the cap, `EnforceSizeLimit` sheds in five-tier priority order — `orientation`, `pigeonholes`, `available_skills`, `recent_activity`, `recent_topics` — and each tier sets its truncation indicator so the agent can tell a cap-induced drop from "checked, none found": orientation becomes `budget_omitted` (`checked=false`, `truncated=true`) with the documented recovery reason; pigeonholes preserve `checked=true` when messages are shed; the array tiers set their `*_truncated` flags. A payload still over budget after all five tiers is returned with the residual oversize warning. Applied **before** the MCP transport spill check. | none — not env-overridable; changing requires a code change |
| `mpm_blob_search` server ceiling (matches) | 100 | `internal/core/tools/handlers.go:6119` (`serverMaxMatches`) | Hard ceiling on `max_matches` requests; a caller asking beyond it has the request capped to `serverMaxMatches`. The default of 20 is what most callers hit; the response payload is `matches × snippet-length` (~80 chars typical), so the actual response stays well under the 20 KiB spill threshold even at the 100-match ceiling. | not user-overridable |
| `mpm_blob_search` scan window (bytes) | 256 KiB | `internal/core/tools/handlers.go:6120` (`serverMaxBytes`) | **Scan window**, not response-size cap: the regex/literal search reads through this many bytes of the underlying blob per call. Default `max_bytes` is 50 KiB (50 × 1024); a caller asking beyond the 256 KiB ceiling has it capped to `serverMaxBytes`. The response itself is bounded by `max_matches × snippet-length`, so the 20 KiB spill boundary applies normally. | caller-controlled per call (within ceiling) |
| Memory query per-call `limit` ceiling | 200 | `internal/core/tools/handlers.go:6240` (`maxQueryLimit`) | Hard ceiling on the `limit` parameter for memory/lessons/theories/decisions searches via MCP. A caller asking beyond 200 has the request capped; this caps the response-count fan-out so a runaway `limit` can't trigger a massive FTS5 + vector scan. Documented default is 5 (no silent coercion; a `limit=0` request returns zero rows by design). | not user-overridable |

These are not in conflict — they are layered. A tool response above 20 KiB becomes a pointer envelope; the pointer then resolves bounded to 512 B by default; an explicit `mpm_blob_read` returns up to 256 KiB in one go (still gated by the 20 KiB envelope boundary at the response layer for MCP transport).

**`mpm_resolve` complete-content delivery.** `full=true` means the complete unabridged payload, not a single oversized response. `max_bytes` is a per-request content ceiling when `full=false` and is ignored when `full=true`; both modes remain page-addressable via `offset`. Content larger than the inline response budget is returned as a bounded page (`bounded:true`, `has_more:true`, `next_offset`) and the caller repeats the request with `offset=next_offset` until `has_more` is false. Every page must make progress while `has_more` is true: `next_offset > offset` and the page carries at least one whole UTF-8 rune, so a `max_bytes` smaller than the leading rune acts as a soft ceiling that admits that rune rather than stalling. `total_bytes` reports the complete resolved length. Response metadata shares the same envelope budget: when it cannot coexist with a progress-making page (or does not fit at the end offset), it is omitted with `metadata_truncated:true` and `metadata_bytes` (the original metadata JSON byte length) instead of being silently dropped or overflowing the bound. This response bound applies to every resolver route (blob/memory/lesson/theory/work, CLI fallback and MCP) and prevents recursive spill; if an oversize result still reaches the MCP output-policy backstop, it is refused with `offset`/`next_offset` (and `full=false` `max_bytes`) guidance rather than stored as a new blob pointer.

##### How the 20 KiB boundary was calibrated

The spill threshold was raised from 10 240 B to 20 480 B on 2026-09-05 after measuring the real spill distribution rather than guessing. The sample was 134 live blobs, tokenized with tiktoken-go (`cl100k_base`) — Anthropic's tokenizer is closed-source, and cl100k is the standard BPE reference, typically landing within ±15 % of Anthropic counts on mixed prose-and-JSON content.

| `source_tool` | n | bytes p50 | bytes p90 | bytes max | tokens p50 |
|---|---|---|---|---|---|
| `mpm_blob_read` | 39 | 20 868 | 76 641 | 236 751 | 6 672 |
| `mpm_context` | 36 | 14 503 | 15 514 | 16 012 | 4 405 |
| `mpm_handoff` | 1 | 10 407 | 10 407 | 10 407 | 2 796 |
| `mpm_lessons` | 3 | 145 963 | 145 963 | 145 963 | 37 316 |
| `mpm_memory` | 1 | 19 358 | 19 358 | 19 358 | 4 786 |
| `mpm_resolve` | 51 | 16 313 | 27 476 | 150 768 | 4 817 |
| `mpm_work` | 3 | 34 248 | 34 248 | 85 786 | 10 849 |

Against the old 10 240 B threshold: 3.7 % of spills were within 1.25×, 33.6 % within 1.5×, 73.9 % within 2×, and 6.7 % exceeded 10×.

Four conclusions shaped the current numbers:

1. **Token density on real MPM payloads is ~0.32 tokens per byte** — close to the `bytes/4` rule of thumb, slightly above it. Either is fine for rough sizing; the tokenizer is the source of truth.
2. **The old threshold sat well below the median spill.** The median spill was 1.6× the threshold, meaning the system was mostly spilling responses that had only just crossed the boundary — paying a round trip for payloads that would have been cheaper inline. Doubling the boundary keeps the pointer mechanism for genuinely large results and stops taxing moderate ones.
3. **`mpm_lessons` was the worst offender by an order of magnitude** — three blobs at ~146 KB each, ~37 K tokens per spill, from returning full lesson texts in batches. This is why `projection=summary` is the default for lessons and memory, with a 256-rune bound and a pointer alongside.
4. **`mpm_blob_read` is the only path that can chain.** Its own result can re-spill when a caller requests `max_bytes` above the threshold, producing resolver chasing rather than a single round trip. The 256 KiB server ceiling bounds the chain.

**Scanner parity.** Spilling cannot be used to dodge content scanning. The spill is a *return-side* mechanism: write-side scanning (`isSensitiveContent` + `isPoisoned`) runs at the substrate INSERT sites, before the bytes exist anywhere the spill could reach. There is no path by which input content of unknown provenance arrives at `blobstore.Put`.

**Blob file permissions.** The blobstore creates its directory with `os.MkdirAll(blobDir, 0o700)` and writes blob files at `0600`. Note that `os.MkdirAll` does not *correct* the mode of a directory that already exists, so an install whose blob directory predates that code can retain a looser mode. Blobs restored or copied by hand can likewise carry the permissions they were copied with. If you inherited a blob directory, check it:

```bash
stat -c '%a %n' ~/.mpm/blobs
find ~/.mpm/blobs -type f ! -perm 600 -printf '%m %p\n'
chmod 700 ~/.mpm/blobs && find ~/.mpm/blobs -type f -exec chmod 600 {} +
```

### 6.5 Multi-Agent Shared Epistemology (Layers 0–4)

*Federates house rules across operators via a separate DB — five layers from local cache to global arbitration, no IPC invented.*

Multiple agents on a single workstation can share a single source of truth for house rules, cross-project decisions, and durable conventions, while keeping their per-project tactical memories isolated. The substrate is SQLite `ATTACH DATABASE`. The behavior is a **five-layer stack** that turns the shared DB from passive storage into an active dissemination system.

**Why SQLite ATTACH, not Postgres, not a separate service.** The design contract is single-workstation scope. SQLite ATTACH gives the architecture without adding a server, a network boundary, or a new failure mode. The trade-off is no cross-DB transactions — accepted because rule writes are append-mostly and operator-gated.

#### Scope: `mpm.db` vs `shared.db`

These two databases solve different problems. Conflating them is the most common misread of the architecture.

- **`mpm.db`** is **host-shared** — one DB per host (`~/.mpm/src/db/mpm.db` by default, override via `MPM_WORKSPACE`). Every local MPM-aware client on that host (the OpenCode plugin, the `mpm-mcp` server, the scheduler, the critic, the `mpm` CLI) opens the same file. There is **no inter-agent federation required**; SQLite's single-writer WAL + `busy_timeout=5s` serialises writes without coordination.
- **`shared.db`** is **project- or organisation-shared** — a *separate* file that crosses host and team boundaries. It is what a repo's `.mpm/shared.db` looks like when committed to git, or what a CI cluster mounts as a shared volume. It is **not** the same thing as `mpm.db`, and it is **not** auto-created.

```
┌─────────────────── Single host ───────────────────┐
│   OpenCode    mpm-mcp    mpm CLI    scheduler   │
│       \          |         |          /         │
│        \         |         |         /          │
│         ────── mpm.db (host-local) ──────        │
└──────────────────────────────────────────────────┘

┌────── Cross-host / cross-team ──────┐
│  host A            host B           │
│  mpm.db            mpm.db           │
│    \                /               │
│     ── shared.db (ATTACHed) ──      │
│     (git, NFS, shared volume)       │
└─────────────────────────────────────┘
```

The host's `mpm.db` cannot be checked into git because it contains local file paths, private session handoffs, ephemeral scratchpads, and hundreds of daily write-churn rows. `shared.db` is the subset worth committing: vetted, high-value, operator-gated knowledge.

#### Why `shared.db` Exists

Three problems it solves that `mpm.db` alone cannot:

1. **Cross-Machine Collaboration.** Three developers (or five cloud worker nodes) on the same repo need an upstream knowledge base they can all read and write through the same substrate. They cannot share a single host-local `mpm.db`. They need a distributable file — `shared.db` — committed to the repo or mounted as a shared volume.
2. **Ephemeral vs Curated Knowledge Isolation.** `mpm.db` holds everything: untested hypotheses, working context, test runs, raw observations. `shared.db` holds only the subset that has earned its keep: org-wide prime directives, proven architectural theories, canonical lessons, resolution/arbitration memory. The 20× write-churn of local dev work does not pollute the 1× write-churn of curated knowledge.
3. **Read-Only Governance.** Operators can mount a company-wide or repo-wide `shared.db` as **read-only** (`MPM_SHARED_READONLY=1`). Local agents read organisational rules without having permission to pollute the shared source with hallucinated memories. Promotion to global (`promote_to_global`) is a separate operator-gated action that crosses the read-only boundary.

#### When `shared.db` Is Created

Not during standard single-user local dogfooding. The shared DB is instantiated when one of these operator actions happens:

- **Repository bootstrap** — a team lead commits `.mpm/shared.db` (gitignored or git-tracked by team convention) and sets `MPM_SHARED_DB` in the team's CI / dev-container config.
- **Promoting local knowledge upstream** — an operator runs `record_global_rule --confirm=true` against an existing local memory, which writes the first row into the shared DB and materialises the file on disk.
- **Multi-agent cluster / CI deployment** — a shared volume is provisioned and the orchestrator sets `MPM_SHARED_DB` for every node.

The default single-user install has no `shared.db`. Local agents run on `mpm.db` alone. The OpenCode smoke test's `shared_attached: false` is the canonical local-dogfooding state, not a defect.

#### How `shared.db` Is Created and Structured

There is no explicit `mpm ops init --shared` command. Creation happens implicitly on first boot:

1. Operator sets `MPM_SHARED_DB=/path/to/project/.mpm/shared.db`.
2. The next `mpm` / `mpm-mcp` / `mpm-scheduler` boot calls `attachShared(sharedPath)` in `internal/core/db.go`.
3. `attachShared` ensures the directory exists (`os.MkdirAll`, mode 0700), ATTACHes the file via `ATTACH DATABASE '<path>' AS shared` (creating it if absent — SQLite creates the file on first write), and runs the canonical `BaseTables` DDL (`CREATE TABLE IF NOT EXISTS`) plus `SafeMigrations` against the attached schema.
4. After boot, `mpm ops shared status` confirms: `MPM_SHARED_DB` value, `shared_attached: true|false`, `shared.memories` row count, `is_global=1` count, file size.

The shared DB uses the **same table schema** as the local DB (`memories`, `theories`, `evidence`, `directives`, etc.). Volatile host-only tables (`scheduled_wakes`, local `sessions`, transient `scratchpads`) are deliberately **excluded** from the shared schema — their lifecycle is host-local and would be wrong if cross-shared. The Project-Scoped Continuity tables (`projects`, `project_names`, `continuity_threads`, `continuity_checkpoints`) are excluded for the same reason: a project's identity is durable inside one workspace, and broadcasting it would give the same project id to unrelated work — see [§6.9](#69-project-scoped-continuity-storage-stage-1--storage-only). Cross-DB queries are plain SQL: `SELECT … FROM shared.memories WHERE …`. No IPC, no separate service.

#### How Agents Know to Use It

The agent doesn't. The routing lives entirely inside the MPM core.

```
Agent process (mpm-mcp / mpm CLI / scheduler)
        │
        │ reads MPM_SHARED_DB at boot
        ▼
internal/core/db.go attachShared()
        │
        ├── path exists?  ─── no ──→ local-only mode (shared_attached: false)
        │     │
        │     yes
        ▼
   ATTACH as 'shared', run BaseTables + SafeMigrations
        │
        ▼
shared_attached: true
        │
        │ every read tool (mpm_memory, mpm_context, …)
        │ unions local + shared transparently
        ▼
Agent sees one merged view
```

When the agent calls `mpm_memory action=query`, `mpm_context action=read_directives`, or any read tool, the core queries both sources and merges. For directives, `ReadDirectivesForFramework` reads the local baseline (the five baseline directives seeded into the *local* `mpm.db` when the database is created) and overlays the shared-database directives, deduplicating by `stable_id` (shared takes precedence — it is the operator-curated truth). For memory searches, FTS5 runs across both schemas and merges relevance scores with a multiplicative **Shared Premium** (1.20× for shared results, 1.35× when the shared row also matches a `query_global_rules` scan). House rules outrank noisy local memories without being able to *invent* matches.

The agent never makes a decision to "call shared.db". It calls `mpm_memory` or `mpm_context`, and MPM serves the union. The only agent-visible surface is the `shared_attached` boolean in `health_check` responses — present so operators can verify the wiring, not so agents need to branch on it.

#### Layer 0 — Federation

Each workspace has its own `mpm.db` (per-project tactical memory). An optional shared database, identified by the `MPM_SHARED_DB` environment variable, is ATTACHed as the `shared` schema when that env var is set. There is NO default path — if `MPM_SHARED_DB` is unset, mpm runs in local-only mode with no shared schema. Cross-DB queries become plain SQL. The convention `~/.mpm/shared/shared.db` is a reasonable default for operators who want one, but it must be opted into via the env var.

The shared DB uses the **same table schema** as the local DB. Migrations apply to both DBs at startup. FTS5 sync triggers keep the shared FTS5 mirror in lockstep with the shared tables. `getDB()` is a per-process singleton, so one ATTACH, one connection, no leak surface.

`mpm_memory action=query` federates across both DBs with a multiplicative Shared Premium: `score = base × 1.20` for shared results, `score = base × 1.35` when the shared row also matches a rule. The boost only applies to rows that already pass the base relevance threshold — house rules outrank noisy local memories without being able to invent matches.

Writing to shared (`record_global_rule`, `promote_to_global`) requires `confirm=true` in the tool payload. The agent cannot autonomously extend the shared rule set — only the operator can.

#### Layer 1 — Shared Vector Search

Local FTS5 is a keyword index. For semantic recall over the shared DB, MPM runs an in-SQLite IVF (Inverted File) ANN index — no separate vector database, no CGo, no parallel files. The index partitions the 768-dim embedding space into Voronoi cells, then restricts each query to the nearest few. A circuit breaker caps worst-case work.

#### Layer 2 — Conflict Detection

When two memories disagree, the system has to notice. `shared.contradiction_log` is the detection surface. Every shared write that produces a near-miss against an existing memory is logged with a protobuf-shape score (a weighted combination of confidence, freshness, and reinforcement). Detection runs **inside `mpm_memory action=query`'s result set** — opportunistic, not polled. There is no background ticker, no separate timer.

> **Superseded 2026-10-13 — detection no longer runs inside query.** The
> query-time detection described above was removed. Cosine similarity
> establishes that two memories are *related*; it cannot establish that their
> claims *conflict*. Running the scan inside every query meant a read
> persisted unverified candidates on every invocation, from every client,
> including diagnostics — measured at 78 proposals across 5 benchmark
> queries, with a single unrelated query producing 35, all of them pairs
> within one duplicate cluster and none resolved.
>
> Discovery is now an **explicit operator action**:
> `mpm ops resolve-contradictions --propose`. Semantic retrieval writes
> nothing to this queue. The scoring and arbitration described below are
> unchanged; only the trigger moved. See
> [`RECALL-MUTATION.md`](./RECALL-MUTATION.md).

> **Superseded 2026-10-14 — `--apply` no longer treats a queue row as its own
> justification.** `--apply` may penalise a memory only for a row an operator
> has explicitly **adjudicated**. Similarity is evidence of relatedness, not of
> logical contradiction, and a batch `--apply` over a freshly-proposed candidate
> queue cannot be the thing that decides 100 pairwise judgements at once.
> Unadjudicated rows now fail closed: no weight moves, no status flips, no
> resolution memory is written, and the row is reported as
> `NEEDS ADJUDICATION` rather than discarded or dumped as an error per row.
>
> Adjudication is its own explicit, per-row act —
> `mpm ops resolve-contradictions --adjudicate=ID:REASON`, with the reason
> mandatory because it is the audit trail. There is deliberately no force flag
> and no batch form. It is recorded as an additive `adjudicated:<reason>`
> segment on the row's existing `detected_by`, so no schema change, migration
> or backfill is involved and the detection provenance that brought the row to
> the queue stays legible next to the judgement made about it.
>
> Rows predating this change keep their original `detected_by` and are read
> exactly as written — which means they are *unverified*, and must be
> adjudicated before they may be applied. See
> [`RECALL-MUTATION.md`](./RECALL-MUTATION.md).
>
> **The contradiction slash is reversible from both adjudication paths.**
> Three writers set `status=challenged`, and all three now record the
> pre-challenge values a restore needs, through one shared primitive.
>
> | Path | Recorded |
> |---|---|
> | `mpm challenge` / `mpm_memory action=challenge` / `ChallengeMemoryWithTheory` | `challenged_theory_id`, `challenged_prior_weight` — **restored**; `challenged_prior_confidence` — **forensic only**, the restore resets confidence to the challenged floor rather than re-promoting it (F7.1) |
> | `--apply` on a decisive-margin row (`applyResolution`) | `challenged_by_resolution`, `challenged_prior_weight`, `challenged_prior_retrieval_priority` — **restorable** |
> | `ResolveArbitrationTheory` (`applyArbitrationResolution`) | `challenged_by_resolution`, `arbitration_theory`, `challenged_prior_weight`, `challenged_prior_retrieval_priority` — **restorable** |
>
> The two adjudication paths previously reduced the loser's `weight` and
> `retrieval_priority` through an inline `UPDATE shared.memories` that
> recorded no prior values and no theory reference, so `mpm challenge restore`
> rejected such a memory outright (`is not challenged`) — the same message an
> untouched memory got. `ResolveArbitrationTheory` was the more misleading of
> the two: it is the documented close-the-loop operator workflow and reads as a
> reversible decision. Adjudication gates *who* may trigger the slash; the
> slash is now reversible on both paths. See
> the challenge recovery contract in §4.5.
>
> Rows slashed before this contract existed are **not** retroactively
> restorable: their columns were reduced and nothing records what they were.
> `mpm challenge restore` refuses those with an explicit "cannot be reversed
> through MPM" error rather than guessing, and no backfill or migration
> rewrites them.
>
> **Superseded 2026-10-20 — the proposal scan is bounded and transactional
> (issue #21).** `--propose` used to compare every pair in the corpus and
> write each qualifying candidate through a `SELECT`-then-`INSERT` pre-check.
> That made an operator-triggered scan quadratic in the corpus and left two
> defects: a partial candidate set could be persisted by a scan that did not
> finish, and two concurrent proposals of the same fresh pair could both
> insert.
>
> The proposal now runs in two bounded phases, and each phase **refuses**
> rather than truncating:
>
> | Phase | Budgets | On refusal |
> |---|---|---|
> | Discovery | `--propose-limit` (100/source, max 2 000), `--compare-budget` (100 000, 1 000..10 000 000), `--candidate-cap` (10 000) | Nothing is persisted; the scan is reported as `compare_budget` / `candidate_cap`. |
> | Persistence | `--write-budget` (250 new rows) | Nothing is persisted; the batch is reported as `write_budget`. |
>
> `--propose-limit=all` is not supported and is rejected explicitly, and the
> four proposal-scoped budgets are refused when typed without `--propose`.
> Raising the scan limit never bypasses the other three budgets.
>
> The write is now a single transaction on a pinned connection
> (`BEGIN IMMEDIATE`), with the unresolved-pair check repeated *inside* it.
> The batch is all-or-nothing, the reported count is the number of
> **confirmed committed** rows (zero on every failure path, including the
> uncertain one), and concurrent proposers of the same pair are serialised
> by the write lock. No schema change is involved.
>
> `--json` now prints **exactly one** envelope per invocation — it used to
> print the proposal statistics as a separate document — with a nested
> `propose` object and a `queue_total_unresolved` count distinct from
> `queue_size`. The envelope is emitted on **every** path, including the
> failure paths: a total that could not be determined is reported as
> `null` with the reason in the envelope's `error` field, never as `0`.
> A failed proposal exits non-zero and stops before the
> review. The adjudication gate above is unchanged: a proposal still writes
> only unverified candidates, and only an adjudicated row may penalise a
> memory. See
> [`RECALL-MUTATION.md`](./RECALL-MUTATION.md) and
> [`ISSUE-21-PHASE-B-REPORT.md`](./ISSUE-21-PHASE-B-REPORT.md).
>
> **Updated 2026-10-20 — the proposal scan reads both sides of the corpus,
> and the adjudication write is reported request by request.** The scan used
> to read the shared side over the connection pool. SQLite's `ATTACH` is
> **per connection** and the pool is deliberately not limited to one
> connection, so the shared schema could be missing on the connection that
> served the read; the failure was then read as "no shared database", and the
> scan returned the **local half** as a successful result. The scan now pins
> a connection, verifies its shared attachment, and reads both sides on it.
> A shared source that is **configured but unreachable** is now an explicit
> **error** rather than a successful local-only scan; a shared source that
> is **not configured** remains local-only and remains a success, because an
> installation without a shared database is a normal installation.
>
> An adjudication is a **write**, so the envelope reports what happened to
> **each** `--adjudicate` request (`adjudications`: `adjudicated`, `failed`
> or `not_attempted`). An invocation whose earlier request succeeded and
> whose later one failed now exits non-zero with one envelope that reports
> both — the earlier write is a durable side effect and is not concealed.
> The outcomes are carried into **every** envelope the invocation emits
> after the adjudication has run — the normal completion, the empty-queue
> completion, and every later failure path — so an adjudication that
> succeeded is never reported as an empty adjudication history. The
> pre-adjudication envelopes (a refusal, a help request) are answered
> before any adjudication runs and carry an **empty** list. A
> `--help` request in `--json` mode is one JSON document like any other,
> with the help text inside the envelope; the human help path is unchanged.
> That holds at the **command line** too: `mpm` intercepts help requests
> before dispatch and would otherwise render the plain-text `mpm ops`
> family page on stdout, so a JSON-mode help request for this command is
> routed to the handler that owns the page. The human paths are untouched,
> and a JSON-mode help request is inert — it opens no database and writes
> no queue row.

If the two candidates land within a small margin of each other, the system **does not** auto-resolve. It writes a pending theory and waits for an operator. A clean winner can be auto-resolved — but only once an operator has adjudicated the pair; a coin-flip always escalates.

#### Layer 3 — Conflict Resolution + Arbitration Closure

When a contradiction resolves, the system doesn't just delete the loser. It writes a **resolution memory** capturing the choice and rationale, marks the queue resolved, and — as of the Arc 1 Closure epic — appends an evidence row to the winner.

**Resolution-as-evidence asymmetry.** Only the winner gets the `resolution_survived` evidence row. The loser is tagged with `operator_arbitration` and the originating theory ID in its metadata, then archived. A memory that has survived N contradictions accumulates 1.0×N supporting evidence in its confidence ledger — the system is literally rewarded for being right under pressure.

The arbitration auto-slash loop closes when the operator resolves a pending theory: the resolution memory, the queue update, the asymmetric evidence write, and the theory status flip all happen in one transaction. The loop is closed.

#### Layer 4 — Active Dissemination

Arc 1 made the shared DB write and self-heal. But receiving agents had no idea any of this happened unless they ran a search that surfaced the resolution. Arc 2 fixes that.

When an epistemic event lands (rule, resolution, arbitration), it **fans out** as a deterministic event-wake to every active session. Receiving agents see the new state on their next MPM call without going through the federated search at all. The shared DB is no longer passive; it actively pushes its own updates.

The dedup mechanism is a deterministic SHA-256 prefix used as the PRIMARY KEY of `shared.bcast_event_wakes`. `INSERT OR IGNORE` is the dedup mechanism — database-level, O(1), race-free. Re-broadcasting the same content is a no-op. A rule body text change fires a new wake; a metadata-only update does not.

Three operator commands (`record_global_rule --confirm=true`, `resolve-contradictions --apply`, `resolve_theory --winner=<id>`) trigger auto-broadcast as a strict side-effect of the explicit gate. Auto-broadcasts are **non-fatal**: a broadcast failure does NOT roll back the underlying write. The resolution is ground truth; the broadcast is the notification. Internal agent writes (without an operator gate) do NOT trigger broadcasts.

**The receive path:**

```bash
mpm call mpm_wakes --payload '{"action":"check_pending_event","params":{"session_id":"..."}}'
```

The dispatcher pulls pending event wakes after every handler returns, so the agent sees them on every MPM call without an explicit pull. New rules, resolutions, and arbitration verdicts surface inline as an `EventWakesPending` block in the response.

**Why push, not pull.** Federation is pull: an agent decides to query, the system responds. Event wakes are push: the shared DB has decided something changed, and the change is **already in the agent's wake context** on the next call. No search, no cold-start, no missed signal — even a fresh process picks up pending wakes immediately.

#### Operational notes

- Cross-DB transactions are NOT supported. Every shared write is its own atomic transaction on the shared DB.
- WAL mode on both DBs allows concurrent local writers without blocking.
- A drift missed last query is just as catchable next query. Detection and fan-out are both opportunistic.
- Cold-start does NOT replay old wakes. `mpm_memory action=query` handles history; event wakes are real-time push only.

For the DDL, fan-out algorithm, auto-broadcast hooks, tests, and smoke behind this stack, see **Appendix A** (Layers 0-3) and **Appendix B** (Layer 4).

### 6.6 Telemetry Sidecar (mpm-telemetry)

`mpm-telemetry` is a sibling binary that records **raw LLM invocation economics** — one record per `messages.create()` call (or equivalent), no derivation, no aggregation, no USD math. It is deliberately ignorant of MPM's cognitive substrate: a separate SQLite database (`$MPM_WORKSPACE/src/db/telemetry.db`, overridable with `MPM_TELEMETRY_DB`), no foreign keys to `mpm.db`, no new columns in `memories`, no dependency from `mpm` or `mpm-mcp` onto this binary. The two surfaces can be deployed, evolved, or removed independently.

**One path owns the store's location.** `internal/telemetry.ResolveStorePath` is the single resolver: `MPM_TELEMETRY_DB` wins, otherwise `$MPM_WORKSPACE/src/db/telemetry.db`. The collector, every reader and the critic's telemetry hunt all resolve through it, so a store written by one is found by the others. The result is **never** relative to the current working directory — a relative path resolves differently depending on where the process was started, so a writer and a reader can silently disagree. With neither a workspace nor an override, the resolution is a clear error that names both ways out. *(An earlier revision of this clause named the workspace root rather than `src/db/`. The code has written to `src/db/telemetry.db` since commit `2a082bc`, which moved it as an incidental side effect of an unrelated change; the code's path is authoritative — it is where the frames land.)*

**What gets recorded.** Per invocation: invocation_id, parent_invocation_id, session_id, framework + version, provider + model + revision, started_at, completed_at, status (completed / failed / cancelled / timed_out), stop_reason, the five token counters (input, output, cache_read, cache_write, reasoning), duration_ms, and an opaque provider_metadata blob. NULL means "not reported" — explicitly-zero means "zero". Token values come from the LLM provider's response; MPM does not second-guess them.

**What does NOT get recorded.** Prices, USD amounts, cost projections, vendor markups, ROI metrics. Pricing lives in an external, versioned JSON catalog (`internal/telemetry/testdata/one-model.json` is the canonical fixture; operators ship their own) and is applied at **read time** by `mpm-telemetry cost --pricing <file>`. The raw ledger is the source of truth; the projected cost is a derived view that can be re-run against any historical snapshot without re-ingesting frames.

**Wire format.** Frame bodies are newline-delimited JSON over a Unix socket (`$MPM_WORKSPACE/runtime/mpm-telemetry.sock`, override via `MPM_TELEMETRY_SOCKET`). The wire schema is versioned (`"schema_version":"v1"`). Unknown schema versions are rejected at the protocol boundary. Idempotent retries (same `invocation_id`, same payload) return `{"status":"ACCEPTED","inserted":false,...}`; conflicting duplicates (same id, different payload) return `{"status":"REJECTED","reason":"invocation_id_payload_conflict"}`. SQLite is the canonical store with WAL mode + 5s `busy_timeout` — the same single-connection-via-discipline that the MPM core uses. *(An earlier revision of this clause named `run/` rather than `runtime/`; the code unified on `runtime/` in commit `664081e`.)*

**Client-side push, non-blocking.** Agents emit frames via the `telemetry_adapter.py` library (`agent_installation/lib/telemetry_adapter.py`). The library is **host-independent** — it wraps one LLM call into one frame and has no dependency on any agent host. The adapter returns immediately; a background daemon thread drains a per-process ring buffer (capacity 1000) over the socket with a 100ms connect timeout. If the collector is absent, frames are evicted oldest-first on overflow and the agent is never blocked. Spec invariant: collector availability MUST NOT affect agent correctness.

**Subcommands.**

```
mpm-telemetry serve                       # Run the socket collector (default)
mpm-telemetry ping                        # Handshake: collector_version, protocol_version, schema_version, queue_depth, uptime_seconds
mpm-telemetry query invocation <id>       # Read one row
mpm-telemetry query session   <id>        # Aggregate rows for a session
mpm-telemetry query since     <unix-sec>  # Read rows newer than cutoff
mpm-telemetry cost --pricing <file>       # Apply external pricing at read time
mpm-telemetry observe [--since] [--threshold] [--min-invocations]
                                         # HighTokenNoArtifactHunt: anomaly detector
                                         # (observation, NOT ROI metric; human arbitrates)
```

**`observe` is a read-only diagnostic, and it writes nothing.** It aggregates token burn per session from the telemetry ledger, then counts the durable artifacts the substrate attributed to that session. The count is computed **in-process**, read-only, against the substrate's own attribution rule (`internal/attribution`): there is **no cross-DB subprocess**, because every `mpm call` writes a `tool_invocations` row — even a read — and a diagnostic must not write. Both stores are opened read-only (`mode=ro`); a missing telemetry ledger is a clear error, and a missing substrate is reported as such rather than silently counted as zero artifacts. A session with high token burn and zero new artifacts is REPORTED — as `observation: "high-token-no-artifact"`, with `status: "unverified-observation"` and `wrote: "nothing"` — and is stored nowhere. It is descriptive, not prescriptive, and it is not a lesson.

**There is no `mpm_provenance` tool.** An earlier revision of this section named one (`mpm call mpm_provenance --payload '{"action":"count_by_session"}'`), and the critic and telemetry sidecar both shelled out to it; the registry publishes 26 tools and none of them is `mpm_provenance`, so those calls failed on every qualifying session. The count is a substrate query, not a tool call: `internal/attribution.SessionArtifactCount` applies the same attribution rule the missed-opportunity hunt uses (`artifact_provenance.invocation_id` → invocation → framework session) against the critic's own connection. Do not reintroduce the shell-out — the in-process, read-only count above is what replaced it.

**An observation is not trusted knowledge.** This is the load-bearing distinction, and it is why the hunt reports rather than stores:

- **There is no resolvable evidence source.** The observation's own evidence — the token counts — lives in `telemetry.db`, and every citation type in MPM's vocabulary resolves *inside* `mpm.db`. There is no citation that can address it.
- **The observation is about an absence.** The hunt fires when a session recorded *no* artifacts, so the artifact the observation is about does not exist, and there is nothing in `mpm.db` to cite. Citing an unrelated artifact would be inventing a citation.

Consequently `observe` **never creates a trusted lesson and never creates a pending theory**. A trusted lesson (`lessons_base` has no status column, so a row there is trusted on arrival) would be an unsupported claim; a pending theory would be an unresolvable one. The observation is printed as an explicitly-labelled **unverified diagnostic**:

```json
{"observation": "high-token-no-artifact",
 "status": "unverified-observation",
 "session_id": "…", "invocations": 1,
 "input_tokens": 120000, "output_tokens": 0, "total_tokens": 120000,
 "artifacts": 0,
 "detail": "high-token-no-artifact: session … burned … tokens across … invocations with zero artifacts",
 "wrote": "nothing"}
```

It carries no `action` and no `type`: a diagnostic is not shaped like the write it is not permitted to perform, and it never claims a lesson type it has not been granted. **Arbitration is a human act** — an operator reads the report and decides what, if anything, to record, and records it through the ordinary surfaces, where the normal evidence rules apply.

`--dry-run` is retained as a **compatibility option**: it used to be the "do not write" mode, and it now means exactly what the default already means. `--mpm` is **deprecated**: it selected the binary the former cross-DB lookup shelled out to, and there is no subprocess any more, so it is accepted, ignored, and warns on stderr; it will be removed in the next release.

**Verification.** `scripts/smoke_telemetry.sh` is a hermetic end-to-end test: boots the collector in a temp dir, sends 3 synthetic frames + an idempotent retry + a conflicting duplicate + a bad-schema frame, runs `query` / `cost` / `observe`, asserts that a qualifying session is reported as an unverified observation, and asserts the ledger's row count via sqlite. Exits 0 on success.

**Why a separate binary.** Billing data has different retention, export, and access-control semantics than cognitive data. Mixing them would force operators to ship a single retention policy, single access control, single export pipeline. Keeping `telemetry.db` separate means finance/ops teams can ship their own retention without negotiating with cognitive-data stakeholders.

---

### 6.7 Epistemic Compaction

*Raw memories accumulate faster than any agent reads them; compaction drains the backlog into lessons — and a refusal from the model is a valid answer, not a failure to be retried forever.*

`mpm_system action=compact` drains eligible raw memories into lessons in sequential batches of at most **50** (the LLM context safeguard). Each batch is independently synthesized, validated, and committed. `force=false` (the default) **relieves** pressure — the drain stops as soon as `raw_count <= threshold` and may leave eligible rows remaining. `force=true` **drains everything** — the threshold gate is bypassed and the drain continues until the substrate is empty or the per-invocation cap is hit. `force` does **not** widen the 50-item per-batch limit.

#### A refusal is a valid terminal outcome

The synthesis prompt explicitly sanctions declining a batch. When the model does, it returns the sentinel `{"title":"", "body":"", "tags":[]}`. That is a **considered judgement** — "these rows do not constitute a lesson" — and MPM treats it as a successful outcome with a distinct type, not as a malformed response.

The distinction is load-bearing in both directions. A *near-miss* — a populated object whose title is empty, or one with a field the schema does not declare — is an **error**, because the model tried to answer and produced something unusable. Turning those into refusals would silently defer a broken response stream instead of surfacing it. Validation is unchanged for populated lessons: title, body, and tags are all still required.

#### Deferred rows

A refused batch is **deferred**, not retried. Each row in the group gets four `compaction_deferred_*` metadata keys — `at`, `reason`, `batch`, and a truncated `sample` — and a shared `compaction_deferred_batch` id, so an operator can see which rows were offered together and why they were declined. The whole group is written in one transaction: a fault midway leaves **zero** rows annotated, never a partial group.

Deferral is compaction-scoped and nothing more:

- The rows stay fully searchable and remain in the export population. A deferral records that the model declined, not that the memories are invalid.
- Deferral state is visible to an agent at two different granularities, and the distinction is a property of the surfaces rather than a policy. Looking a row up **by id** (`mpm_memory show`, `mpm_resolve mpm://memory/<id>`) returns the full metadata document, so all four `compaction_deferred_*` keys are inspectable. **Search** results (`mpm_memory query`) project a fixed field set that does not include `metadata`, so a search row shows that a memory matched but not that it is deferred — the only signal there is the aggregate `epistemic_pressure.deferred_count` / `actionable_pending`. An agent can therefore always see *how much* is deferred, and *which rows* are deferred when it already has the id.
- `compacted_into` is **never** written for a refused batch. That field is written only inside the same transaction that inserts the lesson it points at, and a refusal produces no lesson — so the row stays eligible to be re-offered once an operator requeues it.
- Errors are never recorded as refusals. A provider failure stops the drain and reports `failed_batch` / `failure_reason`; it does not annotate anything.

#### The pressure signal counts what is still offerable

`epistemic_pressure_v` exposes two counts over the same population:

```
raw_count        = actionable_pending + deferred_count
```

`raw_count` is unchanged in name and meaning — it still counts every un-compacted memory, including deferred ones. What is new is that the *trigger* no longer reads it. The wake/context compaction demand is computed from `actionable_pending`: rows the model has already declined cannot produce a lesson no matter how many times the drain runs, so a fully-deferred substrate reports pressure but does **not** demand compaction. Without this, the scheduled reflex fires forever against a substrate where compaction cannot succeed, and the loop the deferral design removes comes back one layer up.

`raw_remaining` in the result envelope includes deferred rows, so it is not a measure of remaining *work*. Read `actionable_pending` to know whether anything is still offerable.

#### Stage budget, not batch budget

`max_batches` bounds **semantic stages** — model synthesis attempts — not batches. A successful batch costs 1 stage; a refused batch costs 3, because MPM first attempts the whole batch and then, if refused, tries each half once more before deferring the group. The ceiling is **8 stages** (default 8, hard cap 8, silently clamped). The public parameter keeps its original name because renaming it would be a breaking wire change; the *unit* is documented rather than renamed, since "batch" and "stage" are different things and conflating them is what produced the old 20/100 documentation drift.

`semantic_stages_spent` in the result reports what the budget actually bought, which is not the same number as `batches_processed` on a refusing substrate.

#### Requeue is an operator action

Returning a deferred row to the pool is `mpm compact requeue-deferred` — **CLI only, and deliberately not exposed on the MCP surface**. A deferral is a machine decision; a requeue is a *human overriding a machine decision*, and an agent able to requeue could undo a refusal on its own judgement, putting the loop back just more slowly. The `compact` action's params schema is `additionalProperties: false`, so requeue is not merely undocumented there — it is unreachable.

The operator can always see what they are overriding: `mpm compact deferred` lists the deferred rows with their reason, batch, and a content sample. See [`mpm compact`](#compact--compaction-operator-surface) for the command surface.

### 6.8 Skill Package Storage (P1 — storage only)

MPM skills are single Markdown documents. The multi-file **skill package** format — an entrypoint plus supporting references, scripts and assets, distributed as a ZIP archive — is specified in the **Skill Packages design** (PR #222, *"MPM Skill Packages — a multi-file skill format"*), which is delivered in stages; **this section describes stage P1, which is storage only.**

#### What P1 adds

Three **additive** tables. No existing table, row, index or trigger is modified.

```sql
-- Content-addressed storage. One row per distinct byte sequence.
CREATE TABLE IF NOT EXISTS skill_package_blobs (
    sha256      TEXT PRIMARY KEY,
    size_bytes  INTEGER NOT NULL,
    content     BLOB NOT NULL,
    created_at  INTEGER NOT NULL DEFAULT (CAST(strftime('%s','now') AS INTEGER))
);

-- The package manifest. One row per skill version that has a package.
CREATE TABLE IF NOT EXISTS skill_packages (
    skill_id          TEXT PRIMARY KEY,
    name              TEXT NOT NULL,
    version           TEXT NOT NULL,
    declared_version  TEXT,
    version_source    TEXT NOT NULL,
    format            TEXT NOT NULL DEFAULT 'mpm-skill-package/1',
    entrypoint        TEXT NOT NULL,
    entrypoint_sha256 TEXT NOT NULL,
    manifest          TEXT NOT NULL,
    package_hash      TEXT NOT NULL,
    source_sha256     TEXT,
    is_global         INTEGER NOT NULL DEFAULT 0,
    created_at        INTEGER NOT NULL DEFAULT (CAST(strftime('%s','now') AS INTEGER)),
    updated_at        INTEGER,
    FOREIGN KEY (skill_id) REFERENCES memories(id) ON DELETE CASCADE
);

-- One row per file in a package.
CREATE TABLE IF NOT EXISTS skill_package_files (
    skill_id         TEXT NOT NULL,
    path             TEXT NOT NULL,
    sha256           TEXT NOT NULL,
    size_bytes       INTEGER NOT NULL,
    content_type     TEXT NOT NULL,
    role             TEXT NOT NULL,
    executable       INTEGER NOT NULL DEFAULT 0,
    secret_scanned   INTEGER NOT NULL DEFAULT 0,
    poison_scanned   INTEGER NOT NULL DEFAULT 0,
    raw_path         TEXT,
    PRIMARY KEY (skill_id, path),
    FOREIGN KEY (skill_id) REFERENCES skill_packages(skill_id) ON DELETE CASCADE,
    FOREIGN KEY (sha256) REFERENCES skill_package_blobs(sha256) ON DELETE NO ACTION
);

CREATE INDEX IF NOT EXISTS idx_skill_package_files_sha256
    ON skill_package_files(sha256);
```

The primary key of `skill_packages` **is** the skill id: there is no second identity space and no mapping table. `skill_package_files` is keyed on `(skill_id, path)`, where `path` is the **canonical** path — NFC-normalised, POSIX-separated, collision-checked — and it is the file's identity; `raw_path` is the name as it appeared in the source archive and is **display-only**. `secret_scanned` and `poison_scanned` record **which scanners actually ran** on a file: a binary asset carries `poison_scanned = 0`, a *disclosed skip* rather than a claim of safety. `ON DELETE NO ACTION` on the blob foreign key means a blob still referenced by a file row cannot be deleted, so a garbage collector must delete file rows first and unreferenced blobs second.

#### What P1 does **not** add

**No reader, writer, importer or exporter exists for these tables.** They are created empty and stay empty. There is no CLI command, no MCP action and no agent-facing surface for packages. A skill saved the ordinary way is still a single `memories` row in `collection='skills'` and behaves exactly as before.

> **Stage P4 has since added the writer.** This subsection describes **stage P1**, which is storage only. The **directory importer** — the first functional multi-file import — and the export loss marker are specified in [§6.10](#610-skill-package-import-p4--directory-import-and-the-export-loss-marker). The import is **internal**: no CLI command, no MCP action and no agent-facing import surface exists for it either; the read API and its read-only CLI/MCP surface are specified in [§6.12](#612-skill-package-retrieval-p6--the-read-only-retrieval-and-verification-api), and the full package export in [§6.13](#613-skill-package-export-p7--the-deterministic-skill-writer-and-the-complete-skills-export).

The later stages — canonicalisation, the importer, the read API, the export writer, the CLI and MCP surfaces — are described in §10 of the design document and are **not** part of this change. Several operator decisions in that design (the accepted archive layouts, the binary-asset default, cross-workspace sharing) are **open**, and this stage does not decide any of them.

**One of them is no longer open.** The prune exemption's *form* was decided after P1: the operator approved the **blanket** exclusion of `collection = 'skills'` from the age-based `PruneOlderThan` (operator decision **O17**), and P3 implemented it. The age-based prune therefore no longer removes ordinary skills exactly as it did before — it no longer removes **any** skill. The compatibility impact and the reasoning are in [Skills (Procedural Memory)](#skills-procedural-memory); the implementation is `SkillsExclusionClause` in `internal/core/skill_db.go`. P3 also added the package-immutability guard on the legacy write path and the transaction-aware skill writer the importer will use. The importer has since landed (P4 and P5), and the **read API** with it (P6 — [§6.12](#612-skill-package-retrieval-p6--the-read-only-retrieval-and-verification-api)); P8 exposes that API on the CLI and the MCP surface, and the export writer has landed as P7 ([§6.13](#613-skill-package-export-p7--the-deterministic-skill-writer-and-the-complete-skills-export)).

#### The tables are local-only

The shared database runs "the same table schema as the local DB", but only the tables in `BaseTables` reach it: `attachShared` rewrites every `CREATE TABLE` in that slice to `shared.<name>` and runs it against the attached file. The package tables are declared in their own schema slice, `SkillPackageTables` — a sibling of `ReferenceTables`, **not** a member of `BaseTables` — and are applied by the local schema-initialisation path outside the `attachShared` loops.

**Consequence: no shared database ever receives the package tables, not even empty ones.** A package's bytes live in the local substrate; the `.skill` archive is the portable artefact, not the shared schema. `internal/core/skill_package_schema_test.go` pins this, and pins the negative control that the shared-schema probe can tell a shared table from a local-only one.

#### The restore allow-list

The three tables are registered in `CanonicalMPMSchema`, so `mpm restore-db` **accepts** a dump that contains them. Without that registration every backup taken after this change would be rejected by `mpm restore-db` — a loud, immediate failure.

They are deliberately **not** on `RuntimeCanonicalSchema`: they are declared in Go source, and the source-checked half of the allow-list is the correct one.

The registration also has a second, deliberate consequence, described next.

#### The two rollbacks are different operations

| | **binary rollback (lossless, blind)** | **schema rollback (destructive)** |
|---|---|---|
| what it is | an old binary runs against a database that has the package tables | `DROP TABLE` on the three package tables |
| package bytes | **retained but invisible** — still in the file; they reappear when the new binary returns | **irreversibly destroyed**, including third-party files that exist nowhere else |
| everything else | untouched | untouched |
| operator-visible signal | none — there is no schema-version gate anywhere in the tree, so the old binary opens the newer database without complaint | the tables are gone |
| pre-condition | **export the packages first** | **export the packages first** — this is the only copy |

"Lossless" applies to the database, not to the operator's ability to use it. A binary rollback preserves the bytes on disk, but it also creates a restore incompatibility, and the two are not independent.

**"Blind" is the accurate word for the old binary's view.** An old binary has no way to know the three tables exist; it does not warn, it does not refuse, and it does not adapt. Nothing in the substrate would tell an operator that a package was present.

#### After a binary rollback, `mpm restore-db` of a new-binary backup fails closed

`mpm backup` is `sqlite3 .dump` — generic. It does not know which tables exist. So a backup taken by the **new** binary contains the three package tables, and an **old** binary's `mpm restore-db` rejects any dump naming a table that is not on its `CanonicalMPMSchema` allow-list — and the three package tables are not on it.

> **After a binary rollback, restoring a backup taken by the new binary fails closed.** The old binary can produce a backup it cannot restore, and it can refuse a backup it produced itself once the new binary has run.

**The allow-list is not weakened to hide this.** Relaxing `restore-db` to skip unknown tables with a warning would trade a loud, safe refusal for a silent, partial restore — exactly the class of failure the validator exists to prevent.

**The operator procedure is therefore mandatory, not advisory:**

1. **Before any binary rollback**, export every package to a `.skill` archive: `mpm skill export <name> --output <file>.skill` for each package. The P7 export writer and the P8 `mpm skill export` command are shipped.
2. Verify the exports exist and are non-empty.
3. Only then roll the binary back.
4. The old binary's `restore-db` will still refuse a new-binary dump. Restore with the **old** binary from a backup taken **before** packages existed, or restore with the new binary.

This is stated rather than designed away: making the old binary able to restore a package-bearing dump is impossible without changing the old binary, which by definition is not being changed. The incompatibility is a property of the rollback, not a defect to be papered over.

### 6.9 Project-Scoped Continuity Storage (Stage 1 — storage only)

MPM's substrate is organised around **artifacts** — memories, lessons, theories, evidence — and each artifact belongs to one session and one workspace. A **project** is a different grain: a durable identity that outlives every thread, every checkpoint and every session inside it. Project-Scoped Continuity adds that grain.

The architecture is specified in the **Continuity architecture document** (PR #224, *"Project-Scoped Continuity"*), which is delivered in stages; **this section describes stage 1, which is storage only.**

#### What stage 1 adds

Four **additive** tables. No existing table, row, index or trigger is modified, and no existing reader, writer, API or scheduler behaviour changes.

| table | what it holds |
|---|---|
| `projects` | the permanent stub: an identity that outlives every thread, every checkpoint and every session. `deleted_at IS NULL` means alive. |
| `project_names` | the resolution domain: every key that resolves to a project, with `name` case-insensitive (`COLLATE NOCASE`). |
| `continuity_threads` | an independent line of work inside a project; several may be active at once, each with its own `revision` for optimistic concurrency. |
| `continuity_checkpoints` | the append-only ledger of resume briefs. A checkpoint is never edited; it is superseded by a later one, and the thread's `last_checkpoint_id` names the current one. |

The DDL is authoritative in `internal/core/migration_continuity_project_model.go`, where it is a single literal transcribed byte-for-byte from the architecture document. A test pins its SHA-256, so the shipped schema cannot drift from the approved architecture without failing the build. It is deliberately **not** copied here: a second copy in prose is a second thing to keep in sync, and this document is the product contract, not the schema source.

Four properties are enforced by the database itself, not by convention:

- **No silent duplicate project creation.** At most one *live* holder of a name, case-insensitively; at most one *canonical* live name per project. A withdrawn name is history and does not occupy the name, so a name becomes reusable after its holder is deleted.
- **Containment is a storage property.** `continuity_checkpoints.project_id` is denormalised from the thread, and a composite foreign key keeps the denormalisation honest: a checkpoint cannot name a project other than its thread's. Every reference is `ON DELETE RESTRICT`, so a hard delete of a project with children is refused and the ledger cannot be destroyed by a cascade.
- **The resume pointer is sound.** A thread's `last_checkpoint_id` may only name a checkpoint of *that* thread, and a checkpoint's `supersedes` may only name a checkpoint of *its own* thread.
- **Focus is unique while live.** One live thread per normalised focus slug per project; a superseded or deleted thread releases its focus.

`created_by` / `deleted_by` carry the **writer identity**, not an owner: the workspace is a single-operator trust domain and there is no authorization model in this design.

#### What stage 1 does **not** add

**No reader, writer, project API, deletion operation or audit write exists for these tables.** They are created empty and stay empty. There is no CLI command, no MCP action and no agent-facing surface for projects.

Session-to-project binding, automatic checkpointing and pointer resolution are later stages. The stage-1 schema exists so that the later stages have somewhere to put state, and so that the containment guarantees are established at the storage boundary before any API can rely on them.

#### The tables are local-only

The shared database runs "the same table schema as the local DB", but only the tables in `BaseTables` reach it: `attachShared` rewrites every `CREATE TABLE` in that slice to `shared.<name>` and runs it against the attached file. The Continuity tables are **not** in `BaseTables` — they are created by a migration, in the local schema only.

**Consequence: no shared database ever receives the Continuity tables, not even empty ones.** A project's identity is durable inside *one* workspace; broadcasting it to every workspace that reads the shared store would give the same project id to unrelated work.

#### The restore allow-list

The four tables are registered in `CanonicalMPMSchema`, so `mpm restore-db` **accepts** a dump that contains them. Without that registration every backup taken after this change would be rejected by `mpm restore-db` — a loud, immediate failure.

They are deliberately **not** on `RuntimeCanonicalSchema`: they are declared in Go source, and the source-checked half of the allow-list is the correct one.

The registration has a second, deliberate consequence: an **old** binary's allow-list does not name them, so **restoring a backup taken by the new binary with an old binary fails closed** — the old binary refuses the dump. The allow-list is not weakened to hide this. Relaxing `restore-db` to skip unknown tables with a warning would trade a loud, safe refusal for a silent, partial restore — exactly the class of failure the validator exists to prevent.

---

### 6.10 Skill Package Import (P4 — directory import and the export loss marker)

The storage for a multi-file package is specified in [§6.8](#68-skill-package-storage-p1--storage-only). **Stage P4** adds the **directory importer** — the first functional multi-file import milestone — and the **export loss marker** that keeps the existing skills export honest while full package export does not yet exist.

The format and the stage plan are specified in the **Skill Packages design** (PR #222, *"MPM Skill Packages — a multi-file skill format"*), §5, §6.3, §7, §9, §10 and §13. **This section describes stage P4.**

#### What P4 adds

An **internal** importer — `DatabaseManager.ImportSkillPackageFromDir` — that takes an operator-selected directory containing `SKILL.md`, or a standalone `SKILL.md` as a one-file package, and stores the whole package **atomically**.

It is **internal**: there is no MCP action and no agent-facing import surface. The operator-facing `mpm skill import` command is specified in §6.12 (stage P8).

Five properties are load-bearing and are pinned by tests:

**1. The import directory is untrusted input, and the walk is confined to the root's OPENED directory.** The confinement rests on an **identity chain**, and the order of that chain is the guarantee:

> **original resolved identity → scanner preflight → opened descriptor → identity comparison → confined traversal**

The import root is resolved **once**, and its identity — the device and inode the operator's path named at that moment — is **captured at resolution**. The capture happens **before the scanner preflight**: the preflight reads the operator's toxic-phrase configuration, which is the one step of the plan that blocks on something outside the import root, and therefore the window in which the root's path can be re-pointed. The identity then travels with the plan.

The anchor **opens a descriptor** on the resolved path and **compares the opened descriptor's identity with the captured one** (`os.SameFile`). A disagreement means the path now names a different inode, and the import is refused (`changed_during_read`). Every inspection and every read is then issued **relative to that descriptor** (`os.Root`), so the bytes come from the inode the operator selected even if the paths underneath it are re-pointed while the walk runs.

The comparison is against the **captured** identity, never against a fresh lookup of the path. This is the load-bearing distinction: a fresh lookup would be a *second* observation taken after the substitution, so a path re-pointed at a different **real directory** — not merely at a symlink — would produce two observations that agree with each other, and the substitution would be adopted. Any replacement between the capture and the open is therefore refused, whether it is the root itself, an **ancestor** of the root, or a symlink in either position.

A **symlinked directory** is refused outright (`symlinked_directory`); a symlink whose target resolves **outside** the resolved import root is refused (`path_escapes_root`); a regular-file symlink whose target resolves **inside** the root is admitted, and its target's bytes are stored. The opened **file**'s identity and the opened **directory**'s identity are each compared with the inspected one, so a file or a directory swapped between the two is detected (`changed_during_read`). A standalone one-file package is covered equivalently: the identity of the file **and** of its parent directory — the anchor for that shape — are both captured at resolution and both compared with the opened descriptor.

**2. The limits are enforced during the traversal, not after the listing.** The file-count cap is checked before the file is read; the per-file and total byte caps are checked as the bytes are read. The walk **stops at the first violation** and never materialises the whole tree — the directory listing is read in bounded batches.

**3. The scanners fail closed, and the per-file scan status is truthful.** Every file is scanned before anything is stored. A file carrying a secret is refused (`scanner_secret`); a file carrying a toxic phrase is refused (`scanner_poison`). The poison scanner's configuration is an **operator-editable file**, so the importer checks that the file is **readable** before scanning: a scan that could not run must never be reported as a scan that passed, and an unreadable configuration refuses the **whole** import (`scanner_unavailable`). The stored `secret_scanned` / `poison_scanned` columns record **which scanners actually ran**: a binary asset carries `poison_scanned = 0`, a *disclosed skip* rather than a claim of safety.

**4. The write is one transaction, and it is verified after the commit.** A single transaction covers the projected `memories` skill row, the prior versions' `is_latest` changes, the content-addressed blob rows, the package manifest row, the per-file rows and the transactional provenance. Validation and scanning happen **before** the transaction opens, so a rejected package writes nothing at all; a failure inside the transaction rolls the whole import back. Because the P3 transaction writer defers its read-back assertion to the caller's commit, the importer performs a **post-commit verification**: the package row, the file rows, the blob rows and the projected skill row are read back and checked. The blobs are **content-verified**: the stored bytes are re-hashed and must hash to the address the file row records, because the store is content-addressed and the sha256 column *is* the address.

**5. A resurrection replaces the content, so it refreshes the attribution.** Reviving a soft-deleted skill rewrites its `memories.content` **in place**. The row's `artifact_provenance` therefore describes a writer who no longer wrote it, which is the false attribution the substrate's `refreshArtifactProvenance` exists to prevent — and which the legacy force path already avoids. The resurrection refreshes the provenance **inside the caller's transaction** (the tx-scoped `RecordArtifactProvenanceUpsert`, not `refreshArtifactProvenance`, which opens a transaction of its own and would contend with the caller's), so the content change and the attribution change commit together or not at all. A caller that supplies an `ActiveContext` with a provenance identity gets **that** identity; a caller that supplies an **empty** context gets the **ambient** identity, and the previous writer's attribution is **overwritten** rather than retained. A provenance write that fails rolls the resurrection back and is reported as `provenance_failed` — never as a successful resurrection with a stale writer.

**Imported content is never executed.** A script is stored and **flagged** (`executable = 1`); there is no code path from package bytes to process execution.

#### Version handling

The third-party `SKILL.md` bytes are **never rewritten**. What is derived is the `memories` **projection** — the row that discovery reads — and it differs from the original by exactly one inserted frontmatter line, and only when the package declares no version.

| case | effective version | `version_source` | the stored `SKILL.md` bytes | the projection |
|---|---|---|---|---|
| the entrypoint declares a version | the declared version | `declared` | unchanged | identical to the original (`projection_sha256 == entrypoint_sha256`) |
| the entrypoint declares none | `1.0.0-unversioned` | `package_declares_no_version` | unchanged | carries `version: 1.0.0-unversioned` |
| the entrypoint declares none and the operator overrides | the override | `package_declares_no_version` | unchanged | carries the override |

The effective version is a **pre-release** identifier, and that is load-bearing: a pre-release sorts below the corresponding release, so a later genuine `1.0.0` of the same name wins the `is_latest` flag and both packages coexist.

An effective-version override for a package that **declares** a version is **refused** (`version_override_conflict`), not silently ignored: the declared version *is* the effective one, so ignoring the operator's override would be worse than refusing it.

`entrypoint_sha256` describes the **original** entrypoint bytes; `projection_sha256` describes the **projected** bytes. Both are recorded, and neither is allowed to describe the other.

#### Idempotence, immutability and duplication

The package's identity is the skill's own id — `skill:<name>-v<version>` — so there is no second identity space.

| situation | outcome |
|---|---|
| the same `(name, version)` with the **same** package hash | `already_installed` — nothing is written |
| the same `(name, version)` with a **different** package hash | `version_conflict` — **there is no force escape**; a published package is immutable |
| the same package re-imported after a soft shred | `resurrected` — an explicit revival, not the legacy force path, so the `package_immutable` refusal does not apply to it |
| a **soft-deleted ordinary** skill occupying the id | `resurrected` — the import revives it with the package's projection. Nothing live is overwritten: the row was already deleted, and this is the substrate's existing resurrection semantics. A **live** ordinary skill occupying the id is **refused** instead |
| a **different** version of the same name | a new package; the prior version stays, and `is_latest` moves inside the same transaction |
| a file whose SHA-256 already exists in the blob table | stored **once** and shared — deduplication, not a duplicate-package signal |
| a **different** skill identity sharing content | the advisory `possible_duplicate_content` — **advisory only, never a block** |

A live skill that owns **no** package and already occupies the id is **refused** (`skill_id_conflict`): the importer does not overwrite an ordinary skill in place. That is the legacy force path's behaviour, and it is exactly the mutation the package immutability refusal exists to prevent.

#### The export loss marker (R11)

**P4 is the first stage in which a stored skill can carry files the existing skills export does not include.** Before the full package export writer exists (stage P7), `mpm export --collection skills` carries the **projected skill row only** — a package's reference files, scripts and assets are not in the export.

Those bytes exist nowhere else: the `.skill` archive is the transport, and the export writer is P7. So between P4 and P7 the skills export **is** a loss path, and the contract is that the loss is **never silent**:

- the export **response** carries a structured loss marker, naming every package that was not included, with the count;
- the CLI prints a **notice** on standard error naming the same packages.

The JSON document's shape is now an **object**, not a bare array:

```json
{
  "memories": [ ... ],
  "packages_omitted": {
    "count": 1,
    "packages": [
      {
        "skill_id": "skill:system-prompt-writer-v1.0.0",
        "name": "system-prompt-writer",
        "version": "1.0.0",
        "file_count": 3,
        "package_hash": "…"
      }
    ],
    "scope": { "total": 12, "selected": 9, "carried": 8 }
  }
}
```

`packages_omitted` is **always present**. It keeps the response's type stable, so a consumer never has to branch on whether the field exists. The marker's scope mirrors the export's own filters exactly, so it names precisely the packages that were **in the export's scope and whose content was not carried** — which is not quite the same set as "the packages whose skill rows were exported": a package can be in scope and still have no exported skill row, and the export names it too, with the reason `skill_row_not_exported`. The reason field says which.

**The marker's meaning changed with P7, and this section states the current one.** The count is the number of packages that were **selected and not carried** — the packages whose content this export could not carry. It is **not** the number of packages the export carried, and it is **not** the number of packages in the store. A count of zero is a positive statement only against a **known denominator**, which is why the marker carries a `scope` (`total`, `selected`, `carried`): "zero omitted out of twelve selected" is a complete export, while "zero omitted out of zero selected" says nothing about the packages that were never selected. The P7 section (§6.13) states the same rule from the export side.

The CSV format is unchanged; the marker is a notice on standard error.

##### The compatibility policy for the JSON shape

The shape change is a **breaking change to a CLI output contract**, so it is given an explicit policy rather than being left implicit.

**The structured object is the default.** It is the only shape that can carry the marker, and R11 requires the marker to be *in the response*.

**`--format json-array` is the deprecated legacy shape** — a bare JSON array, the shape the export had before the marker existed. It is kept for **one release**, for consumers that cannot yet read the object.

**The legacy shape is REFUSED whenever the export is PACKAGE-BEARING.** A bare array has nowhere to put the loss marker, so emitting one while content is being dropped would drop those bytes **silently** — the exact failure R11 exists to prevent, and the legacy shape would reintroduce it for precisely the consumers that have not migrated. So the legacy format is available only when there is **nothing to lose**: an export of any collection other than `skills`, or a skills export in which **no package is in scope**. The refusal is on the export being package-bearing, not on whether a package would actually be omitted: a package in scope is a package whose `.skill` archive and index entry the bare array cannot carry, whether or not the export managed to produce them. (This supersedes the P4-era condition, which refused only when content was actually dropped — that condition was correct when the export carried no archives at all, and is too weak now that the archives exist. §6.13 states the rule from the export side.) The deprecation is announced on standard error, so the document on standard output stays parseable.

**The `memories` key's coupling with `mpm migrate --from` is pinned by a test.** `mpm migrate --from <export.json>` reads a `memories` array, so the export's top-level key name is a real coupling between the export writer and the migrate parser — it was incidental, and a regression test now feeds the document the export actually emits to the substrate's own JSON parser and asserts the rows come back. An export file therefore remains a valid input for `mpm migrate --from` — **when it carries no package**. A document that carries package archives is refused, and so is a document that **dropped** a package (§6.13): the migration reads the projected rows only, and importing either would silently lose the packages' content.

**The marker's stream is a recorded deviation.** The design (§6.3, T44) says the marker appears *"in the response and on standard output"*. The implementation puts the CLI notice on **standard error** (`usererror.Notice`), which is the repository convention and keeps stdout parseable — a notice on stdout would corrupt a stdout-mode JSON document. The marker is still **in the response** (the response carries it structurally), so R11's substantive requirement is met. This is a deviation from the design's literal wording and is recorded here for the design owner's confirmation.

> **PROPOSAL, not an approved design change.** The compatibility policy above — the deprecated `json-array` format, the refusal when content would be omitted, and the one-release window — is a **proposal** put forward in response to the independent review of this PR. It requires **operator acceptance** before it becomes the design's contract. The structured object as the default satisfies R11 either way; what the proposal adds is the migration path for consumers of the old shape.

> **A pre-existing limitation, recorded and not changed here.** `mpm export --since` / `--until` compare the INTEGER `created_at` column against a TEXT date literal, and SQLite never compares an INTEGER against a TEXT value in the way the comparison intends — so **any** `--since` value matches no rows (the export is empty) and **any** `--until` value matches **every** row (the filter does nothing). This is a **pre-existing** defect in `GetMemoriesForExport` (identical at the commit before this stage), it is **not** introduced by P4 or by P7, and it is **not** fixed here: the fix changes shared read-path semantics that other consumers depend on, and it belongs in its own change with its own tests. Both the loss marker (P4) and the package scope (P7) mirror the export's filters **exactly** — the same comparison, against the same column — so the two surfaces cannot disagree about which packages this export covers, and no package is dropped relative to the selected rows. The consequence is that a date-filtered export is empty, with a notice on standard error.

#### Provisional operator decisions — not approvals

Three operator decisions in PR #222 remain **open**. P4 implements the design's **recommended** behaviour as a **provisional default**, and this section records it so it can be accepted or adjusted **before merge**. These are recommendations, **not** evidence of operator approval:

| decision | open question | P4's provisional default |
|---|---|---|
| **O3** | binary assets | **rejected by default**; an explicit opt-in stores them, and an executable binary (ELF, PE, Mach-O — detected whatever the extension claims) is refused unless the opt-in is given. Even with the opt-in the bytes are only **stored**, never executed |
| **O6** | file-count and byte limits | **512 files**, **32 MiB** total, **4 MiB** per file, **256 KiB** for the entrypoint. The limits are configurable per import; the zero value means the recommended default |
| **O10** | a missing `when_to_use` | a **warning**, not a block |

Two further decisions are **not** P4's to make: **O9** concerns the P5 archive layouts and does not complicate P4, and **O17** is already approved — the blanket skills prune exemption is preserved unchanged.

The content-type allow-list is **explicit and closed**: `.md .txt .json .yaml .yml .sh .py .js .rb .pl .png .jpg .jpeg .svg .pdf .woff2`. An extension that is not on it is **refused** (`content_type_not_allowed`), not guessed at: an unknown extension is an unknown content type, and an unknown content type has no defined scanner coverage, so storing it would mean storing a file whose scan coverage nobody specified.

#### What P4 does **not** add

**No ZIP import.** That is P5, and it has its own root-derivation rules.

**No full package export.** The export carries the projected skill row only, and says so (§6.10, the loss marker above). The package export writer is P7.

**No agent-facing import surface.** No MCP action, no agent-facing CLI. The importer is internal; the operator-facing command is a later stage.

**No new identity scheme.** The package's identity is the skill's own id. The existing skill IDs, frontmatter contract and semver ordering are reused unchanged.

**No change to ordinary skills.** A skill saved the ordinary way is still a single `memories` row in `collection='skills'` and behaves exactly as before.

### 6.11 Skill Package Archive Import (P5 — the `.skill` ZIP adapter)

The storage for a multi-file package is specified in [§6.8](#68-skill-package-storage-p1--storage-only). The **directory importer** is specified in [§6.10](#610-skill-package-import-p4--directory-import-and-the-export-loss-marker). **Stage P5** adds the **archive importer** — the `.skill` ZIP adapter — and it is the second half of the same pipeline.

The format and the stage plan are specified in the **Skill Packages design** (PR #222, *"MPM Skill Packages — a multi-file skill format"*), §5.3, §5.3.1, §5.4, §4.4 Rule 2, §7, §7.1, §10, §12.2 and §13. **This section describes stage P5.**

#### What P5 adds

An **internal** importer — `DatabaseManager.ImportSkillPackageFromArchive` — that takes an operator-selected `.skill` ZIP archive and stores the whole package **atomically**, through the **same** plan, the **same** transaction and the **same** post-commit verification the directory path uses.

It is **internal**, exactly as the P4 importer is: there is no MCP action and no agent-facing import surface. The operator-facing `mpm skill import` command is specified in §6.12 (stage P8).

The P5 property that everything else serves is **equivalence**: the same logical package produces the **same** canonical identity, the **same** file rows, the **same** per-file hashes, the **same** `package_hash` and the **same** stored content, whether it arrived as a directory or as a ZIP. The two layouts of the archive — flat and wrapped — produce **byte-identical** packages except for the display-only `raw_path`.

#### The ingestion architecture — one boundary, not two importers

P5 is an **adapter**, not a second importer. The pipeline is:

```
ZIP archive
    ↓  readPackageArchive          ← the ADAPTER: this is all P5 adds
       · open + identity check
       · EOCD pre-scan (entry count)
       · per-entry: type / encryption / count / path / size
       · read the bytes (bounded)
    ↓  packageImportSource          ← the SHARED validated representation
    ↓  planPackageImportFiles       ← P4's planner, unchanged
       · entrypoint cap · version derivation · semver · name
       · secret + poison scans · binary/executable rules
       · manifest · per-file hashes · package hash · identity
    ↓  commitPackageImport          ← P4's transaction, unchanged
    ↓  verifyPackageImport          ← P4's post-commit verification, unchanged
```

The boundary is drawn **after** the bytes are in memory, because that is where the two paths genuinely converge: once the bytes exist, the rules that decide whether a package may be stored are the **same** rules, and they are the rules the directory path has always applied. Every rule the mission lists as "reuse P4" — the frontmatter contract, the canonical path validation, the secret and poison scans, the binary and executable handling, the hashing and the manifest, the identity and semver, the idempotence and version-conflict rules, the transactional projection and provenance, the blob dedup and the post-commit verification — is applied **once**, in one place.

P4's planner was **split** to make that boundary explicit and testable. `planPackageImport` (the directory path) resolves the root, runs the scanner preflight, walks the tree and selects the entrypoint; it then hands a `packageImportSource` to `planPackageImportFiles`, which is the **whole** of the remaining logic. No rule was duplicated, and no protection was weakened.

**No package byte ever reaches the filesystem.** The archive is read **directly into the shared representation**; there is no temporary extraction tree, so there is nothing to clean up and no window in which an extracted file exists outside the database. This is **Rule 2** (§4.4) honoured literally, and it is what makes the next section's asymmetry safe.

#### The accepted layouts (O9) and the root derivation

**Exactly two** archive layouts are accepted, per the operator's decision **O9**:

| layout | shape | the package root |
|---|---|---|
| **flat** | `SKILL.md` at the archive's top level | the archive root |
| **wrapped** | one enclosing directory holding the whole package | that directory |

The root is derived from the **entrypoint's parent directory** (§5.3.1) — never from a count of directories. The derivation is **order-independent** and **hash-neutral**: a flat archive and a wrapped archive carrying the same package produce the **same** `package_hash`, and only the display-only `raw_path` differs.

The derivation is **not** a directory count, and that is load-bearing: a flat package may carry `references/`, `scripts/`, `assets/` and any number of other directories beside its entrypoint — those are **content directories of that package**, not competing roots. What is refused is a genuinely **competing package root**: more than one `SKILL.md` (`ambiguous_package_root`).

The rules are applied in the design's order:

1. **directory entries are skipped** — an entry whose name ends in `/` or whose attributes carry the MS-DOS directory bit is not a file, is not stored and does not participate in the derivation;
2. **the remaining entries are canonicalised** — and a duplicate, a unicode collision or a case collision is refused here, **before** the entrypoint's uniqueness is considered;
3. **the entrypoint is the file entry whose base name is exactly `SKILL.md`** — more than one is `ambiguous_package_root`; none is `entrypoint_not_found`;
4. **the package root is the entrypoint's parent directory**;
5. **every file entry must lie under the root** (`path_outside_root`) — otherwise an entry beside the wrapper belongs to a different tree, and nothing is dropped silently;
6. **the root segment is stripped by whole segment**, and the root itself is never stored — so `pkg-extra/x.md` is *outside* a root of `pkg`, not a sibling of `pkg`;
7. **the derivation is order-independent** — it uses the complete entry set, and the files are sorted by canonical path, so two archives carrying the same entries in a different order produce identical rows, manifests and hashes.

#### The security model — Rule 2 is the boundary, not the entry-type check

An archive entry's **type** is determined by an attacker-chosen header byte — the central directory's creator byte — so the type check is available only for a Unix-attribute archive:

| creator byte | a symlink / FIFO / device entry |
|---|---|
| **Unix** (3), **macOS** (19) | **refused** (`unsupported_entry_type`) |
| **FAT** (0), **NTFS** (11), **VFAT** (14) | **degrades to a regular file**, and the import **succeeds** |

That asymmetry is deliberate and safe **because of Rule 2** (§4.4): an import writes the bytes into a database column and never materialises them as a file. There is no filesystem object for a symlink to escape into, and no code path connects package content to execution. The entry-type check is **defence in depth**; Rule 2 is the boundary.

The **directory** entry is the exception, and it is detected under **both** creator bytes: a name ending in `/` identifies it on its own, and the MS-DOS directory attribute is a second, independent signal.

The rest of the hostile-archive handling:

| threat | refusal |
|---|---|
| a `..` segment (ZIP-slip) | `path_traversal` |
| a leading `/` | `absolute_path` |
| a drive-letter prefix (`C:`) | `drive_letter_prefix` |
| a UNC prefix | `unc_path` |
| a backslash separator | `backslash_separator` |
| a NUL byte or a control character | `nul_byte` / `control_character` |
| a `.` segment, an empty segment, a trailing slash | `dot_segment` / `empty_path_segment` / `trailing_slash` |
| two entries with the same canonical path | `duplicate_path` |
| two paths differing only by ASCII case | `path_case_collision` |
| two paths differing only by Unicode normalisation form | `path_unicode_collision` |
| an encrypted entry | `archive_encrypted` |
| a malformed structure, a truncated entry, a CRC failure | `archive_invalid` / `checksum_mismatch` |

The **path** codes are the canonical-path rules' **own** strings — the P2 path reasons, carried verbatim — so a caller branches on one vocabulary rather than on a second encoding of the same rule.

**The limits are enforced while reading**, never after a complete listing is collected. The **declared** size is checked against the per-file cap **before** the entry is decompressed, so a decompression bomb is refused without ever being materialised, and the cap is **also** enforced while the bytes are read, because a header can lie. The total-byte cap is checked as the bytes are read.

The **central directory is bounded before it is parsed.** `archive/zip` builds one header per central-directory record when the reader is created, and it validates the **declared** count only *afterwards*, so the declared count alone does not bound that allocation: an archive that declares two entries and carries 20 000 real records has all 20 000 parsed — and a header allocated for each — before the mismatch is noticed.

Three bounds are applied, and together they hold:

1. the **declared** count — the cheap check, which refuses an archive that plainly declares too many entries;
2. the **parse window's** byte extent — the bytes `archive/zip` may read as central-directory records, which bounds both the count walk below and the allocation that follows it (the allocation is proportional to the window's size — measured at between **4.8×** and **5.7×** — so this cap *is* the allocation bound);
3. the **record count**, obtained by walking the directory's records **before** the reader is built — an upper bound on the reader's count, and equal to it for every archive whose declared offsets are consistent.

The count must be the **real** record count, and that is a substantive point rather than a detail. A byte-derived *estimate* of it is far too pessimistic to refuse on: a record is at least 46 bytes, but its **name** is not, so the estimate counts a legitimate package's long paths as extra records. Measured, the legitimate worst case — 512 files and 511 directories, every name at the 511-byte archive-path maximum — has **1 023** real records but a byte-derived estimate of **12 387**, and an estimate-based cap that clears the real count would refuse the estimate. (The regression test uses a flatter fixture of the same shape — 246-byte directory paths and 251-byte file paths — whose real count is also 1 023 and whose estimate is 6 555; both exceed the 4 096 cap.) So the records are **counted**, not estimated, before the reader is built: the refusal then costs nothing, a lying header cannot defeat it, and no legitimate package is refused.

**The invariant the bound rests on is this: the count is never lower than the number of records `archive/zip` will parse, and it is equal to it for every well-formed archive** — every ordinary archive, and every self-extracting one. Two things together give it.

**First, the walk never under-counts.** It uses the same signature test and the same 46-bytes-plus-lengths advance as the reader, and it counts every record whose signature is right. `archive/zip` counts a *subset* of those, on **every** Go version: it additionally refuses a record whose name, extra field or comment runs past the end of the file, and — depending on the version — one whose ZIP64 extra field is malformed or whose size is saturated. So the walk stops no earlier than the reader does and counts no fewer records. The walk reads only what it needs — one 46-byte header at a time — so a start offset that is not a central directory costs 46 bytes and not the whole window.

**The walk is version-independent too**, and deliberately so: it applies the *structural* rule and nothing more, so it is a superset of every Go version's records rather than a copy of any one of them.

**Second, the count is taken over BOTH of the reader's candidate parse starts, and the larger is kept.** The reader's start is one of two: the **normal** start (the central directory's first byte) or the **fallback** start (the declared offset, which the reader uses only for an archive whose declared offsets are inconsistent). Taking the maximum over both makes the count an upper bound on the reader's own, whatever the fallback decision turns out to be — the reader's start is one of the two, and the walk never under-counts from either.

The price of that upper bound is that an archive whose declared offsets are **inconsistent** may be counted **higher** than the reader would count it — the reader takes the fallback and reads one record, while the normal start reaches the whole central directory. Such an archive is then **refused** with `file_count_limit`. It is a malformed archive, it fails closed, and the refusal is a clear reason rather than a silent miscount.

The fallback is **decided** by the same question `archive/zip` asks: is there a central-directory header at the declared offset? The importer answers it with the **structural** rule — the 46-byte fixed header is readable, the signature is the central-directory one, and the name, extra field and comment the header declares are readable — and **nothing more**.

**That is deliberate, and it is the whole point of the rule.** `archive/zip` applies further refinements on top of the structural rule, and they are **not stable across Go versions**:

- **Go 1.26.6** refuses a header whose compressed size or local-header offset is **saturated** and which carries no ZIP64 extra field — `if needCSize || needHeaderOffset { return ErrFormat }`;
- **Go 1.27.3** has no such check, but it refuses a header whose **second** ZIP64 extra field is shorter than the eight bytes it would need, because it does not clear the saturation when it resolves the first one.

So the two versions differ in **both** directions, no fixed rule mirrors both, and a mirror pinned to one version's internals would make the importer's behaviour depend on the toolchain it was built with. That is not hypothetical: it is exactly what this stage's CI caught, when the mirror — written against Go 1.27.3 — disagreed with the Go 1.26.6 reader the build actually used.

**What the bound needs is one direction only: the mirror must never be STRICTER than the reader.** It may be more permissive, and it is:

- the mirror says "valid" and the reader says "no" — the reader keeps the normal start, the importer takes the fallback, and the importer's window is therefore **larger** than the reader's. That is the safe direction.
- the mirror says "invalid" and the reader says "valid" — the reader takes the fallback, the importer keeps the normal start, and the importer's window would be **smaller** than the reader's. That is the unsafe direction, and the structural rule cannot produce it: every Go version refuses a header that is not structurally valid.

So the rule is version-independent by construction, and future-proof in the safe direction — a Go version that refuses more headers than this rule does only makes the importer more conservative.

The price of the permissive direction is stated here, because it is real. The rule is consulted only for an archive whose declared offsets are **inconsistent** — which for a legitimate archive means a **prefixed (self-extracting)** one. Such an archive's declared offset points into its prefix, and the prefix is arbitrary bytes: the rule accepts it only if the prefix happens to carry a central-directory signature at exactly that offset, with readable lengths. When it does, the importer takes the fallback and the parse window grows to cover the prefix. The archive is then **refused** if the grown window exceeds the parse-window cap — with `file_count_limit`, so it fails closed with a clear reason. A prefix small enough to stay under the cap is not refused on this ground; it is bounded like any other archive. That is a deliberate trade: a possible false refusal of a malformed archive, in exchange for a bound that does not depend on which Go version the binary was built with.

The structural rule is also what the **signature-only** test got wrong, in both directions. A **prefixed (self-extracting)** archive's declared offset points into its prefix, so a signature-only test would treat the whole prefix as parseable central directory. And a **crafted** header — the right signature, but lengths that run past the end of the file — is not a header the reader can parse, so a signature-only test would move the parse start onto it.

A regression test compares the two counts **directly**, over a range of archive shapes — the ordinary ones and the awkward ones (directory entries, maximum-length names, many entries, and archives whose declared offsets are inconsistent and point at a crafted header, with and without a malformed ZIP64 extra field) — and requires them to be equal.

A **differential fuzz** checks the invariant across the mutation classes that have historically diverged: the declared offset, the declared size, a crafted header with absurd lengths, a crafted header carrying a malformed ZIP64 extra field, and a lying declared count. It compares the importer's count against the reader's for every mutation the reader accepts, and requires the importer's count never to be lower. Because it measures the importer against `archive/zip` rather than against a hand-written expectation, it cannot disagree with the reader by construction.

A second regression pins the **mirror's rule** itself: over 200 000 randomised headers, the mirror's verdict must equal the structural rule, computed independently in the test — the fixed header readable, the signature right, the declared lengths within the file. The test also asserts that the mirror is **more permissive** than the refinements `archive/zip` applies: it accepts a saturated compressed size, a saturated local-header offset, every value saturated, and a short ZIP64 extra field. Those are exactly the refinements that differ between Go versions, so accepting all of them is what makes the rule version-independent. A mirror pinned to one version's internals would fail this test on the other.

A third regression checks the property the bound actually needs, against the **real** `archive/zip`: **the mirror never refuses a header the reader parses**. The oracle is the reader itself — the archive is built so that the reader's two possible parse starts give different results (the declared offset points at the candidate header, and the declared size makes the normal start land in the local-header region, where there is no record at all), so the reader's own count check decides whether it parsed the header. The mirror may refuse **less** than the reader; it must never refuse more.

> A note on how that oracle was arrived at, because the first version of it was wrong in a way that would have hidden a defect: a **transcription** of `archive/zip`'s `readDirectoryHeader` cannot be the oracle, because a transcription can encode the same wrong model as the code it checks — and that is exactly what happened twice. The earlier transcription read the local-header offset from the **first** eight bytes of the ZIP64 field, where the reader reads it from whichever eight bytes the cursor stands on; and it modelled the ZIP64 field as consumed at fixed offsets, where the reader consumes it **sequentially**. Both times the differential test agreed with itself and with nothing else. The oracle has to be the reader.

A fourth regression pins the **backstop** on its own: an archive whose declared offset points at a **valid** record spliced into the local-header region, so the reader's two candidate starts **disagree** — the reader takes the fallback and reads one record, while the normal start reaches the whole central directory. The importer's count must be the **larger** of the two.

A fifth regression builds the dangerous shape end to end: an archive whose declared count **lies**, whose declared offset points at a crafted ZIP64-extra header, and which carries 20 001 real records. The reader parses all 20 001 of them; the importer must refuse it **before** the reader is built, and the test asserts the allocation that proves it.

A ZIP64 locator is checked the way `archive/zip` checks it: it must name **disk zero** and a **single-disk** archive, and its offset is resolved **absolutely** — so a prefixed ZIP64 archive is refused rather than mis-parsed, the same behaviour `archive/zip` itself has, and it fails closed. An archive that declares ZIP64 fields but carries no usable locator is refused outright, before the reader is built.

#### The limits and their justification

The package's **content** limits are P4's, unchanged: **512 files**, **32 MiB** total, **4 MiB** per file, **256 KiB** for the entrypoint (O6). The archive path inherits them exactly, which is what makes the directory/ZIP equivalence hold.

P5 adds exactly **three** archive-level limits, and each is stated with its reason:

| limit | value | justification |
|---|---|---|
| `MaxArchiveBytes` | **64 MiB** | The on-disk size bounds the **central directory**, which `archive/zip` parses eagerly into one header per entry, and bounds the compressed payload a single entry may carry. A legitimate archive holds at most 32 MiB of content; DEFLATE never expands and STORED entries are the same size as their content, so 64 MiB — twice the content cap — accommodates every legitimate archive with room for the central directory and the local headers, while refusing an archive whose size is driven by something other than package content. |
| `MaxArchiveEntries` | **4096** | The entry count is what bounds `archive/zip`'s per-record header allocation, so this is the **policy** bound on how many records an archive may carry. The count it is compared against is the **real** record count — the records are counted by walking the directory before the reader is built, over both of the reader's candidate starts, and the count is never lower than the reader's — so the cap compares against a real number and cannot refuse a legitimate package. A legitimate package carries at most 512 files (P4's cap) and at most one directory entry per directory it contains, so at most about **1 023** entries; 4096 leaves four times that headroom. |
| `MaxParseWindowBytes` | **4 MiB** | The allocation `archive/zip` makes on the central directory is proportional to the **parse window**'s size — measured at between **4.8×** and **5.7×** the bytes, for the per-record header (`sizeof(zip.File)` = 168 bytes) and its index — so this cap is the **allocation** bound, stated in the unit the allocation is actually made in. For a well-formed archive the window is the central directory plus the End-of-Central-Directory record and its comment. The legitimate worst case — 512 files and 511 directories, every name at the 511-byte archive-path maximum — has a **569 811-byte** central directory; 4 MiB leaves seven times that headroom. |

All three are **read before the allocation they bound** — the file size before the archive is opened for parsing, and the parse window's byte extent and the record count before the central directory is parsed.

**The archive's *content* limits are P4's, inherited exactly**: 512 files, 32 MiB total, 4 MiB per file and 256 KiB for the entrypoint. The three limits above are **additional** archive-level limits, and they bound the *archive*, not the package's content — a package's own content is bounded by P4's limits, unchanged.

#### The reason codes P5 adds

The refusal vocabulary is **closed**. P5's additions are **additive** — every code the directory path already had keeps its meaning:

| code | meaning |
|---|---|
| `archive_invalid` | the archive's structure is unusable: not a ZIP, a truncated or malformed central directory, an entry whose declared size does not match its payload, or an entry cut short mid-stream |
| `checksum_mismatch` | an entry's bytes did not match the CRC-32 the archive declares |
| `path_outside_root` | a file entry does not lie under the derived package root (§5.3.1 rule 5) |
| `unsupported_archive_layout` | the package root is neither the archive root nor a **single** enclosing directory |
| `archive_encrypted` | an entry is encrypted, so its bytes cannot be validated by the scanners that guard every stored byte |

The path rules are reported with the **P2 path reasons verbatim** — `path_traversal`, `absolute_path`, `drive_letter_prefix`, `duplicate_path`, `path_case_collision`, `path_unicode_collision`, `nul_byte`, `control_character`, `backslash_separator`, `unc_path`, `dot_segment`, `empty_path_segment`, `trailing_slash`, `empty_path`, `path_too_long`, `path_too_deep` — and the mapping between the two vocabularies is **total**.

Every refusal on the archive path is **fail closed** in the same sense the directory path's refusals are: validation and scanning happen **before** the transaction opens, so a rejected archive writes **nothing** — no package row, no file row, no blob row, no projection, no provenance row.

#### The deviation — a nested wrapper is refused

§5.3.1's derivation would accept a package root **deeper than one segment** and treat the entrypoint's whole parent path as the root. **O9 accepts exactly two shapes** — the flat layout and the single-wrapper layout — so a root two segments deep is a **third** shape, and it is **refused** (`unsupported_archive_layout`) rather than silently reinterpreted.

This is the one place where the implementation is **narrower** than the design's derivation. The narrower rule is the operator's O9 instruction, and it is recorded here for the design owner's confirmation.

#### What P5 does **not** add

**No read APIs.** The package's read surface is P6.

**No export writer.** The `.skill` archive is the *transport*; the writer that produces one is P7.

**No CLI or MCP surface.** The importer is internal, exactly as P4's is. The operator-facing command is P8.

**No promotion or garbage collection.** P9.

**No second package database.** The storage is the one specified in §6.8, and the archive path writes to it through the same transaction as the directory path.

**No change to P4's rules.** Every protection the directory path applies — the confinement and the identity chain, the scanner preflight, the limits, the secret and poison scans, the binary and executable rules, the version derivation, the idempotence and version-conflict rules, the transactional projection and provenance, the blob dedup and the post-commit verification — is applied to an archive import **unchanged**. The archive path adds a way to **obtain** the bytes; it does not add a way to **decide** whether they may be stored.

---

### 6.12 Skill Package Retrieval (P6 — the read-only retrieval and verification API)

The storage for a multi-file package is specified in [§6.8](#68-skill-package-storage-p1--storage-only). The **directory importer** is specified in [§6.10](#610-skill-package-import-p4--directory-import-and-the-export-loss-marker). The **archive importer** is specified in [§6.11](#611-skill-package-archive-import-p5--the-skill-zip-adapter). **Stage P6** adds the **reader** — the read-only retrieval and integrity-verification API over the packages those two stages stored.

The format, the retrieval contract and the stage plan are specified in the **Skill Packages design** (PR #222, *"MPM Skill Packages — a multi-file skill format"*), §5.4, §5.5, §8.1–§8.7, §10, §13. **This section describes stage P6, and the read-only CLI/MCP surface stage P8 adds over it.**

#### What P6 adds

Three **read-only operations**, plus one accessor that the existing skill `read` action uses to attach the package provenance:

| operation | what it returns |
|---|---|
| `DatabaseManager.PackageFiles` | the package's file **metadata** — never content (§8.5 `files`) |
| `DatabaseManager.PackageReadFile` | **one** file's original bytes, optionally bounded (§8.5 `read_file`, §8.6) |
| `DatabaseManager.PackageVerify` | the package's **integrity report** (§8.5 `verify`) |
| `DatabaseManager.SkillPackageProvenance` | the §8.2.1 provenance object, or nothing at all for an ordinary skill |

P8 exposes the three operations on the **CLI** (`mpm skill files`, `mpm skill read-file`, `mpm skill verify`) and on the agent-facing **MCP** surface (`mpm_skills` actions `files`, `read_file`, `verify`), and widens the `CoreDB` interface so the tool layer reaches them; see [The CLI and MCP surface (P8)](#the-cli-and-mcp-surface-p8). Import and export stay operator-only: there is no agent-facing import or export action.

#### The reader is a reader, not a writer

The reader **never** creates, repairs, reimports, rescans or replaces anything. It never materialises a package on the filesystem, it never executes a stored script, and it never treats retrieved content as instructions — the bytes are **data**, whatever they say.

It is also deliberately **separate** from the import and archive paths: the importer owns the bytes, the reader only reads the rows the importer wrote. Every rule the reader needs is **reused**, not duplicated: the identity rules are P1's `SkillIDForNameAndVersion`, the path validation is P2's `CanonicalPackagePath`, the manifest hashing is P2's `VerifyPackageHash`, the role and content-type classes are P2's, and the manifest and file types are P2's own.

#### Every read re-hashes what it returns

The stored SHA-256 is **not** taken on trust. The reader re-hashes the blob on the way out, so a blob row whose content was mutated in place is **refused** with `content_hash_mismatch` rather than returned (§8.6, T34). The same code covers a size disagreement, because a size that does not describe the bytes is the same defect seen from another side.

There is exactly one exception, and it is a deliberate one: `SkillPackageProvenance` reports the **recorded** hashes and leaves the re-hashing to `verify`. The `read` action must stay a cheap retrieval, and `verify` is the operation that *proves* the package.

**The re-hash proves the bytes are the ones the ROW names; the manifest is what commits the package to its file list.** A blob is content-addressed, so re-hashing it proves nothing about the *file list*: a row repointed at another blob — with its size repointed too, so the row and the blob agree with each other — would otherwise be served, self-consistently, while the manifest says something else. So the row is reconciled against the manifest **before** the bytes are served, and refuses with `integrity_failure` when the two disagree.

**The two paths cannot differ, because there is one load path and one comparison.** Both `files` and `read_file` load the package through `loadPackageContext`, and both apply the **same** reconciliation — the listing's own `reconcilePackageFiles`, over the **whole** file set, not over the one path being asked for.

`loadPackageContext` refuses a stored manifest that `PackageManifest.Validate()` would refuse, and the rules it decides are the manifest module's **own**: the format; the name and the version (valid semver); the version provenance (the override record — its effective version is the version, its reason is a known one, it is valid semver — and the declared version); the well-formedness of `entrypoint_sha256` and of `projection_sha256`; the entrypoint (canonical, and carried by exactly one file); and, for every file, the canonical path (and no path twice), the SHA-256's well-formedness, the non-negative size, the non-empty content type and the role — plus the entrypoint file's role and its hash against `entrypoint_sha256`. They are all decided by the **same primitive the importer used** to accept the manifest in the first place. The importer validates every manifest before it writes one, so a stored manifest that fails validation can only have come from a tampered store.

**The reconciliation covers the whole file set, and that is deliberate.** A row deleted from a package the manifest still describes is **corruption**, and corruption is never reported as a missing file: the read of the deleted path would otherwise answer `file_not_found`, and the read of a healthy sibling would answer with bytes from a package the listing refuses. So the read reconciles the file set **first**, and only then looks for the path it was asked for. A path the package simply does not carry is still a **`file_not_found`** — the two are never confused.

So the guarantee is stated exactly: **a package the listing refuses is a package the read refuses.** `verify` is the one operation that does not refuse — it **reports** the damage under its own check names, because the caller asked whether the package is sound rather than for its contents.

#### The listing is metadata, and it is deterministic

`PackageFiles` returns each file's canonical path, SHA-256, size, content type, role, executable flag and **actual** scan status — the statuses the import recorded, which scanners really ran — plus the package hash and the file count. The files are returned in **canonical-path order**, every time, because the query orders them and the order is part of the contract.

It contains **no content**: the listing exists so a caller can decide what to ask for, and a listing that inlined the bytes would defeat the progressive retrieval the design is built on.

#### One consistent snapshot per read

Every read takes its metadata and its bytes from **one** read snapshot, so a package row and the blob it references can never come from two different database states. The snapshot is a **deferred, read-only** transaction: it takes a shared lock on its first read, holds it for the read and releases it at the end. It never takes a write lock.

A one-file request loads the package's file **rows** and **one** blob — never the package's content. The rows are metadata, and the manifest they are compared with is parsed in full on every read anyway; the **bytes** are still loaded one file at a time, which is what §8.7's "bytes loaded" column counts.

The **provenance accessor** was the one exception in P6, and it needed none: its read was a **single statement**, and a single statement sees one consistent snapshot on its own. That kept the `read` action's hot path free of a connection checkout and a `BEGIN`/`ROLLBACK`. The follow-up changed that — the accessor now reads the **manifest** for the recorded projection hash, and the `read` action reads its body and its provenance from **one** snapshot, so the accessor is no longer a single statement. See [The `read` action's body and its provenance come from ONE snapshot](#the-read-actions-body-and-its-provenance-come-from-one-snapshot) for the invariant and the measured cost.

#### The bounded read (§8.6, exactly)

The three parameters use three **different** units and are never converted into one another: `offset` and `limit` count **lines**, `max_bytes` counts **bytes**.

| rule | behaviour |
|---|---|
| the default byte cap | **64 KiB** (`max_bytes: 0` means the default) |
| the hard byte cap | **1 MiB** — a request above it is **refused** with `invalid_bounds`, never clamped |
| the line unit | a line **keeps its terminator**; `""` has zero lines, `"a\nb"` has the lines `"a\n"` and `"b"`, `"\n"` has the single line `"\n"` |
| the byte cap | applied **at a line boundary** — a line cut in half by the cap is **not** returned |
| `next_offset` | the index of the **first line that was not returned** — a **line** index, never a byte offset |
| `next_offset` when complete | **null** |
| the progress guarantee | every **non-terminal** truncated response satisfies `next_offset > offset` |

`limit: 0` means "no line-count bound", consistently with `max_bytes: 0` meaning "the default".

**The terminal case** (§8.6, T49): a file whose first line alone exceeds the cap returns **zero** lines, `truncated: true`, `next_offset == offset` and the reason code **`line_too_large`**. It is marked `terminal`, and it is the **only** response that may carry an unchanged `next_offset` — so a caller never has to infer that it must stop rather than resume. Raising `max_bytes`, up to the 1 MiB hard cap, is the only way forward.

**The continuation** (§8.6, T47): because a line keeps its terminator and the cap truncates at a line boundary, the concatenation of every successive window reproduces the requested file **byte for byte** — no gap, no repeated line, no altered byte.

#### Binary content is never carried through a text field by accident

The internal API always returns the **exact bytes**. The `raw` parameter decides how they are carried:

| `raw` | content | transport encoding |
|---|---|---|
| `false` (default) | the content must be **text-safe** — a binary asset, or bytes that are not valid UTF-8, is refused with `binary_requires_raw` | `utf-8` |
| `true` | the bytes themselves | `base64` |

So `raw` is meaningful for text as well as binary: it says "give me the bytes, do not interpret them", and the response's `Encoding` field names the lossless form. A future JSON layer **must** use the encoding the response names.

#### The integrity report (§8.5 `verify`)

`verify` is read-only and it **repairs nothing**: no row is rewritten, no blob is re-imported, no scanner is re-run, nothing is replaced. A corrupt package is **reported** as corrupt — never as verified.

The checks, each with a stable name:

| check | what it proves |
|---|---|
| `manifest_package_hash` | the canonical manifest matches the recorded package hash |
| `manifest_valid` | the stored manifest satisfies the manifest module's own rules — its format, its version provenance, its canonical paths, its roles, its hashes and its entrypoint |
| `manifest_identity` | the manifest and the package row describe the same name, effective version, declared version, format, entrypoint, entrypoint hash, and version source |
| `file_metadata_matches_manifest` | the file rows match the manifest |
| `blob_exists` | every referenced blob exists |
| `blob_content_hash` | every stored blob's content matches its recorded SHA-256 |
| `blob_size` | every stored size matches the actual byte length |
| `entrypoint_hash` | the entrypoint hash matches the **original** `SKILL.md` bytes |
| `projection_hash` | the skill projection matches the manifest's `projection_sha256` |
| `version_identity` | the package and the projection identify the expected skill version |

**The report names the checks that RAN.** `manifest_valid` and `manifest_identity` run only when the stored manifest parses — there is nothing to compare it against otherwise — so when it does not, the report names **eight** checks rather than ten, and the failure list is always a **subset** of the list the report names. A caller that wants to know whether a check ran reads `Checks`; a caller that wants to know whether the package is sound reads `Verified`.

Damage is a **result**, not an error: the caller asked whether the package is sound, and the answer is a structured list of what is not. Only "there is no such package", an unusable selector and a substrate failure are errors.

#### The provenance on `read` (R6 / T40)

The existing `mpm_skills` `read` action gains **one** object for a **packaged** skill, and **nothing** changes for an ordinary one:

```json
{
  "success": true,
  "id": "skill:system-prompt-writer-v1.0.0-unversioned",
  "body": "…",
  "is_global": false,
  "package": {
    "entrypoint": "SKILL.md",
    "entrypoint_sha256": "783ece4b…",
    "projection_sha256": "9a1f3c22…",
    "body_sha256": "5d7e9014…",
    "hash_origins": {"entrypoint_sha256": "recorded",
                     "projection_sha256": "recorded",
                     "body_sha256": "recomputed"},
    "file_count": 3,
    "package_hash": "…",
    "scanned": true,
    "scan_status": {"secret": true, "poison": true},
    "version_override": {"declared": null, "effective": "1.0.0-unversioned",
                         "reason": "package_declares_no_version"}
  }
}
```

The object is **mandatory** for a packaged skill. The `read` action inlines the entrypoint's projection body straight into the agent's context, so the one piece of package content most likely to carry an injection would otherwise come back with nothing the caller could check.

`entrypoint_sha256` is the hash of the **original** file bytes, as supplied — **not** the hash of the derived projection. (The two coincide for a package that declares a version, because §8.2 makes such a projection byte-identical to the original; they differ for a versionless package, and the distinction is pinned by a test.) `scanned` is `true` only when every scanner that applies to the entrypoint actually ran and passed — it is **not** a constant, and it is reported from the entrypoint file row's own status.

For a skill that is **not** a package the object is **absent** — not present and empty — so a caller of today's API sees today's response byte for byte.

The `read` action still returns the entrypoint **projection's** body only. No supporting file is ever inlined beside it: the agent must ask for a specific file.

**The three hashes, and which of them the store is claiming.** The `package` object carries **three** hashes, and they are not interchangeable. `entrypoint_sha256` and `projection_sha256` are **recorded** — they are claims the STORE makes, read out of the package's own records. `body_sha256` is **recomputed** — it is a measurement the READER takes, over the exact bytes the response carries. The `hash_origins` object says which is which, so a caller never has to guess whether it is holding a stored claim or a fresh observation.

| hash | covers | origin | what a caller can do with it |
|---|---|---|---|
| `entrypoint_sha256` | the **original** `SKILL.md`, frontmatter included | recorded | check that the body *derives from* the recorded file |
| `projection_sha256` | the complete **derived projection** — the original plus one inserted `version:` line, and only when the package declares no version (§5.2) | recorded | check that the projection the store holds is the one the store recorded |
| `body_sha256` | the exact UTF-8 bytes of the **`body` field this response returns** | recomputed | check the bytes it is holding, on its own |

**`body_sha256` has the same three origins, and they are stated rather than implied.** The hash is **recomputed** from the body the response carries — including when that body is **empty**, because the hash of an empty byte string is well defined and an empty body is a body *with* a hash. The origin is **`unavailable`** only when there is no body to hash at all: in the standalone accessor, a document whose frontmatter does not parse has no body, and the hash is empty rather than the hash of a body that was never found.

**`projection_sha256` is obtained from the manifest and validated.** It is not a hash this reader invents: the recorded value lives in the stored manifest, so the accessor reads the manifest, parses it, and applies the manifest module's **own** rules to it (`PackageManifest.Validate()` — the same primitive the importer used to accept the manifest, and the same one the reader's other paths use). It then compares the recorded value with the hash of the projection it is actually returning. A manifest that does not parse, or that does not validate, leaves no recorded value that could be validated: the read still returns the body — that is what `verify` is for — and the provenance reports the projection hash as **`unavailable`** (`hash_origins.projection_sha256 == "unavailable"`), not as an empty string that reads like a hash. A manifest that **does** validate and whose recorded projection hash **disagrees** with the projection the store holds is a positive claim of corruption, and the read **fails closed** on it with `integrity_failure`.

**The package's IDENTITY is checked first, and by the rule the reader's other paths already use.** Two records describe one package's identity: the package **row** carries a `package_hash`, and the manifest carries another. They must agree, and the manifest's claim must describe the manifest's **own** content — `package_hash` is the hash of the manifest's canonical form, so a manifest edited in place no longer describes itself. The reader re-derives that hash with the manifest module's **own** primitive (`VerifyPackageHash` — the same one `loadPackageContext` uses, and the same one the reader's `verify` reports as `manifest_package_hash`) and compares it with the row's.

The two tolerant cases above are the two tolerant cases for the identity too: a manifest that does not parse, and a manifest that does not validate, never reach this check, because a manifest the module would not accept carries no identity to check. A manifest that **does** validate and whose identity disagrees — with its own content, or with its row — is a positive claim of corruption, and the read **fails closed** on it with `integrity_failure`.

**This closes a gap the accessor had.** It used to discard the manifest's claimed `package_hash` and report the row's unchecked, so a manifest substituted from another package would have returned that other package's validated projection hash beside the first package's own `package_hash`, with nothing in the response saying which of the two recorded values was unchecked. `verify` caught it (`manifest_package_hash`); `read` did not. The accessor's tolerance list below is shorter by one entry because of it.

**`body_sha256` closes the gap the P6 spec named.** P6 stated that no hash in the response covered the body: a caller that hashed the returned `body` and compared it with `entrypoint_sha256` mismatched for **every** package, and could not reconstruct the document the hash covered. `body_sha256` is the hash of exactly the bytes the caller receives, so the caller can now check the one thing it is actually holding.

**The `scanned` boolean and the `scan_status` object are both kept.** `scanned` is the compatibility shape — a single boolean that says whether every scanner that applies ran and passed. `scan_status` is the **detail**: which scanner ran, per scanner (`{"secret": true, "poison": true}`). They always agree for an entrypoint, because `SKILL.md` is text and a binary asset's disclosed poison skip cannot arise for it; the disclosed-skip case is visible in the `files` listing. `scan_status` is an **additive extension** of §8.2.1's six-field object, and §8.2.1's own prose asks the object to carry *"the entrypoint's hash and its scan status"* — so it is recorded here, in the design of record, and the discrepancy with §8.5's `scanned`-as-object is reconciled by naming the two shapes: `scanned` is the **summary**, `scan_status` is the **detail**.

**The version override is read from the package row's own version provenance** (`declared_version`, `version`, `version_source`), which is the same record the manifest's `version_override` carries, because the importer writes both from the same plan.

**What the accessor does NOT check, and where it is checked.** The accessor's entrypoint hash is the **package row's** `entrypoint_sha256`, and the accessor does **not** apply the comparison `loadPackageContext` applies — the one that refuses when the manifest and the row disagree about the entrypoint's hash. (The comparison about the package's **identity** it does apply, and applies it the same way — see above.) The two paths therefore differ **deliberately, and not silently**: the accessor is a hot-path retrieval that reports the recorded provenance, while the read paths and `verify` are where a disagreement is judged (`verify`'s `entrypoint_hash` and `manifest_identity` checks both report it). A caller that needs the package *proved* calls `verify`; a caller that needs the *recorded* provenance calls `read`. The row-wins decision of record applies to the version provenance; it is **not** a claim that the row is right about the entrypoint's hash.

**`file_count` is the number of file ROWS the store holds.** The accessor counts `skill_package_files`, because the count is of the store's **rows**, not of the manifest's file list. So on a package whose rows do not match its manifest, `file_count` is the store's count and the manifest's is different: a deleted row lowers it **silently**, with no failure and no disagreement. The accessor's tolerance list is therefore **namely**: the recorded **entrypoint path**, the recorded **entrypoint hash**, the recorded **file count**, the recorded **version provenance**, and the entrypoint file row's **scan status** — none of them checked against the manifest. The recorded **package hash** is **not** on that list any more: it is checked, and a disagreement about it fails the read closed. The scan status is the one worth naming, because it is the field R6 exists for: `files` and `read_file` **refuse** a package whose row and manifest disagree about a file's scan status, while `read` reports the row's status unchecked. That is not an escalation — a row flipped to "scanned" cannot grant more trust than the manifest's own entry already implies, and the conservative direction is reported faithfully. `files` and `read_file` refuse such a package and `verify` reports it; `read` reports what is stored.

**The hashes the accessor DOES check against the manifest are the projection's and the package's own identity** — because it now reports them, and a recorded value that does not describe the bytes beside it would be a false claim. The asymmetry is deliberate and is stated rather than glossed: the accessor reports the **projection** hash it has validated, and reports the **entrypoint** hash the row claims. The package's identity is **established** rather than merely reported: it is checked against the manifest, and the package row's recorded `package_hash` is reported beside the three hashes — without an origin of its own, because it is not one of them. A package whose identity cannot be established is refused rather than described.

**The failure envelope is wider than it was, deliberately.** A substrate failure while determining whether the skill is a package now fails the `read`. That is the fail-closed direction: the reader cannot know whether the skill is a package, so it cannot know whether the provenance is mandatory, and returning a body without it would break R6. An ordinary skill is unaffected in the normal case — its lookup is one indexed `SELECT` that returns no rows.

#### The `read` action's body and its provenance come from ONE snapshot

P6 disclosed that the `read` action's body and its provenance came from **two** reads — the body from `memories`, the provenance from `skill_packages` — and that a package row removed between them would let a body come back with no `package` object, which is the one shape that would break R6. Every deletion path in the substrate removes the skill row and the package row together (the foreign key cascades), so the shape was a **race rather than a reachable path**. It is now **closed**.

`ReadSkillWithPackageProvenance` reads both halves inside **one** deferred read snapshot. The snapshot is taken at the first read and held until it is released, so a concurrent deletion is either **wholly visible** (both halves gone — the ordinary not-found answer) or **wholly invisible** (both halves present — a consistent pair). There is no state in which a body is returned without the provenance that describes it.

**The invariant, stated exactly:** *a successful read of a packaged skill cannot return its body without its package provenance because a concurrent deletion occurred between queries.* The result is always either a consistent skill/provenance pair or the appropriate not-found response.

The snapshot is **not** a full-package integrity scan. No blob is read and no package **file** byte is hashed: the read loads the skill's projection and the package's metadata, and hashes the **one** projection document the response is about, plus the stored **manifest**'s canonical form — a metadata document the read already holds, and the one the package's identity is computed from.

**What it cost, measured.** The P6 hot path was a skill read plus **one** statement. The combined read is a transaction plus three statements, a manifest parse, and the package's **identity** check. Every number below is produced by a benchmark in `internal/core/skill_package_provenance_followup_test.go`, so it can be re-measured rather than believed:

| shape | benchmark | ns/op (median) | observed range |
|---|---|---|---|
| P6 hot path (skill read + one statement) | `BenchmarkP6FollowupReadSkillOldShape` | 78,501 | 74,503 – 84,841 |
| **combined read (one snapshot)** | `BenchmarkP6FollowupReadSkillWithProvenance` | **141,623** | 137,342 – 143,497 |
| the accessor called separately (each call opens its own snapshot) | `BenchmarkP6FollowupReadSkillTwoStatements` | 207,185 | 183,850 – 226,728 |

**The identity check is the largest single cost in the read, and it is the price of the contract.** The same benchmarks, measured in the **same session on the same host** against the head **without** the identity check, give 79,293 / 114,805 / 148,288 ns/op — so the check adds **+26.8 µs** to the combined read (114,805 → 141,623), which matches its own component measurement of 29 µs below. The overhead over the P6 hot path is therefore **+63.1 µs (+80%)** with the check and **+35.5 µs (+45%)** without it; against calling the accessor separately it is **−65.6 µs (−32%)** with the check and **−33.5 µs (−23%)** without it. The accessor pays the same check — it is the same code path — which is why the third row moves by as much as the second.

**The absolute figures MOVE, and the table says so.** Measurement sessions on the same machine gave the overhead (before the identity check) as +31 µs (+37%), +55 µs (+57%) and +37 µs (+40%) — the host's load moves the read by tens of percent, because the read is a transaction with three statements in it. So the claim is the **order of magnitude and the sign**, not the figure: the combined read costs **tens of microseconds more** than the P6 shape, and **less** than calling the accessor separately, which opens a snapshot of its own. A reader who re-measures on a loaded machine will get a different number; that is why the range is quoted beside every figure. The identity check moves the read by a **fixed** amount, because it is a fixed piece of work: a manifest parse, a canonical round trip and a SHA-256.

**The third row is labelled for what it measures.** It is *not* "two independent reads": the accessor opens its **own** snapshot now — it has to, because it reads the manifest — so the shape it measures is a skill read on the pool plus an accessor call that takes a transaction of its own. That is the cost of the pre-follow-up arrangement *as it stands today*, not a hypothetical one.

The components are the **reproducible** part, because each is a small, self-contained operation:

| component | benchmark | ns/op (median) |
|---|---|---|
| the read snapshot itself (BEGIN, ROLLBACK, connection checkout) | `BenchmarkP6FollowupComponentTransaction` | 3,508 |
| the manifest `SELECT` **inside** a snapshot — which INCLUDES the snapshot's own cost, so this row already contains the row above | `BenchmarkP6FollowupComponentManifestSelectInSnapshot` | 17,888 |
| the manifest parse | `BenchmarkP6FollowupComponentManifestParse` | 5,662 |
| the manifest **validation** | `BenchmarkP6FollowupComponentManifestValidate` | 330 |
| the package's **identity** — the manifest parsed again, its canonical form re-derived, and the SHA-256 of that form compared with the hash the manifest claims | `BenchmarkP6FollowupComponentPackageIdentity` | **29,039** |

**The rows overlap, and the table says so.** The in-snapshot `SELECT` benchmark takes the snapshot around the statement, so it already pays the transaction's cost — the two rows are not additive. And the combined read issues its manifest `SELECT` **inside** the snapshot, never on the pool, so the pool variant (`BenchmarkP6FollowupComponentManifestSelect`, 6,547 ns here) is **not** part of the combined read's cost at all; it is quoted only as a comparison, and its ordering against the in-snapshot variant is **within the noise on this host** — two measurement sessions put them in opposite orders. The claim is the **order of magnitude** of each piece, not their ranking.

So the validation is **free** (0.3 µs against a 142 µs read), and the **identity** check is the one that is not: 29 µs, a fifth of the read, is what it costs to establish that the manifest and the package row describe one package. The measured components account for about **56 µs** of the overhead; the remainder is the per-statement cost the transaction adds and the read's own variance. The read is still **not** an unconditional integrity scan: no blob is read and no package **file** byte is hashed — the manifest's canonical form is a metadata document the read already holds.

**Measurement host and protocol.** The figures above were measured on the development host (Linux x86-64, 12 CPUs, Go 1.27.3, SQLite in WAL mode, the package's own disposable workspace) with `go test -bench 'BenchmarkP6Followup' -benchtime=5000x -count=7`, on an otherwise idle machine. The identity-check figures were measured on **2026-11-16**, against the corrected head and against the head without the check **in the same session, on the same host**, so the two columns are comparable. Absolute numbers are host- and load-specific; the benchmarks are in the repository so a reader can re-measure them on their own host.

**The skill-document loader was extracted so the guard covers it.** The combined read needs the skill-loading logic to run inside a caller's transaction, so it moved from `skill_db.go` into `skill_document.go`, written against the smallest read surface that both `*sql.DB` and `*sql.Tx` satisfy. That file is now part of the reader's **guarded set**: the write-guard walks it, so a write could not hide in the skill loader and go unseen. The loader is **one** implementation — `ReadSkill` and the combined read share it, so they cannot drift.


#### The reason vocabulary

The reader has its own **closed** vocabulary, mirroring the importer's. It is shared by two kinds of outcome, and the distinction matters: a **refusal** is an error, and the one **response classification** is not.

**The refusals** — an error, with a stable reason:

| reason | meaning |
|---|---|
| `package_not_found` | no package is published for the skill (including a skill that owns none) |
| `file_not_found` | the package carries no file at that canonical path |
| `invalid_path` | the requested path is not a canonical package path |
| `content_hash_mismatch` | the stored bytes are not the bytes that were recorded |
| `integrity_failure` | the stored package is not internally consistent |
| `unpublishable` | the package — or the ordinary skill — is intact, but it cannot be **published** under a safe file name. A skill's name is an identifier, and `a/b` is a legal one |
| `invalid_bounds` | the read's bounds are not admissible |
| `database_failure` | the substrate failed |
| `binary_requires_raw` | the content cannot be carried as text without loss |
| `selector_invalid` | the package was named in a way that does not identify one package |

**The one response classification** — not an error:

| reason | meaning |
|---|---|
| `line_too_large` | the first requested line alone exceeds the byte cap. The response is **terminal**, not a failure: it carries zero lines, `truncated: true` and an unchanged `next_offset` (§8.6, T49) |

Corruption is **never** reported as a missing file, and there is no fallback to the unverified projection or to unverified blob bytes. The reader fails closed.

#### The deviations

**The selector requires a version.** A package is named by its canonical skill id, **or** by a name **and** a version. A name alone does not identify one package, and the reader never picks a version silently — the design's parameter table says `name` + `version` as well. P8's CLI (`mpm skill files <name|id> [--version V]`) resolves a latest version itself, above this API.

**`truncated` means "the file was not fully returned".** When `limit` — rather than the byte cap — ends the read, the response is still `truncated: true` and still carries `next_offset`, because unread lines remain. A response is `truncated: false` only when the reader reached the end of the file.

**`verify` checks more than the design guarantees, and says so.** The design requires that a corrupt package is never reported as verified. The reader adds the checks that make that claim **demonstrable** — the per-blob content hash, the per-blob size, the manifest-to-rows reconciliation and the projection hash — and each is reported under its own stable name, so a caller can tell **which** guarantee failed rather than only that something did.

**The read path refuses a manifest the importer would not have written, and that is the decision of record.** `PackageManifest.Validate()` is the manifest module's rule set: the format, the version provenance, the canonical paths, the roles, the content types, the hashes and the entrypoint. The importer calls it on every manifest **before** it writes one, so a stored manifest that fails it can only have come from a tampered store. The reader therefore calls the **same primitive** on the manifest it reads, and refuses with `integrity_failure` — rather than carrying a second, partial rule set of its own. The alternative was to validate a subset and to publish the subset; the subset was the source of the asymmetry an independent review found (a manifest naming one path twice was refused by the listing and served by the read), so the full rule set is used instead. `verify` reports the same damage under the `manifest_valid` check rather than refusing, because a report is what that caller asked for.

**`Validate()` is now load-bearing for every read, and that has a consequence for the format.** The reader treats it as the arbiter of what a stored manifest may be, so a change to its rules that would refuse a manifest **already accepted** under `mpm-skill-package/1` would refuse packages that are already published. The decision of record: **such a change requires a format bump** — a new `mpm-skill-package/N` — or an explicit migration of the stored manifests, because the stored manifest is hashed (`package_hash`) and the reader compares the two. A rule that only refuses manifests the importer never wrote needs no bump: such a manifest was never valid. This change makes no such change — `Validate()` is P2's, unchanged, and P6 only **calls** it.

**The provenance's `version_override` comes from the PACKAGE ROW, and it is always present.** The row's `declared_version`, `version` and `version_source` are the same record the manifest's `version_override` carries — the importer writes both from the same plan — so the accessor reads the row and does not parse the manifest. For an importer-written package the two are identical.

**That is the decision of record for the disagreement case: the ROW wins.** If a row and its manifest ever disagree about the version provenance, the provenance reports the **row's** values and `verify` reports the disagreement as a `manifest_identity` failure. The row is what the package IS, in the store the reader reads; the manifest is what the package CLAIMS about itself. A reader that silently preferred the claim would be reporting the manifest's story rather than the package's state.

Because the row's `version` and `version_source` columns are `NOT NULL` (§6.8), the version provenance **always exists** for a packaged skill, and the accessor therefore always emits the object — including when the stored manifest does not parse. The accessor does not test the values for emptiness: a packaged skill with no version provenance would be a row that contradicts its own schema, and `verify` — not the provenance — is where such a contradiction is judged. That is a change from the first commit, where the override was recovered from the manifest and was therefore absent when the manifest was unreadable; it is disclosed here because it changes the `read` response's shape for a damaged package.

**The provenance accessor is tolerant where the rest of the reader is strict.** `read` must keep returning the entrypoint's projection even when the package's manifest is broken — that is what `verify` is for. The tolerance has a boundary, and the boundary is the package's **identity**: a manifest that does not parse and a manifest that does not validate are both tolerated, but a manifest that validates and carries a contradictory identity is refused with `integrity_failure`, because a package whose identity cannot be established is not a package the reader can describe. What the accessor never does is claim a scan that was not recorded: a missing entrypoint file row reports **no** scan.

**The wire shape is P8's.** The internal response types carry no JSON tags, deliberately. The design pins the `files` and `read_file` wire shapes (§8.5), but it also requires that a binary payload's JSON encoding be **explicit and lossless** — and `encoding/json`'s default handling of a `[]byte` is base64, which would silently decide that question for every file, text ones included. The reader therefore stays transport-agnostic and names the encoding explicitly in its `Encoding` field; **P8's mappers** (the tool layer and the CLI) write the shape against §8.5 and honour that field. The one exception is the file record itself, which is P2's `PackageManifestFile` — already carrying §5.5's own tags, so the mapper for it is empty.

**`max_bytes` bounds CONTENT bytes, not wire bytes.** A response carried as base64 is about four thirds of the cap in size, because the cap applies to the bytes the reader returned, not to their encoding. A caller that budgets the wire size must budget accordingly; the cap is a bound on the file content, which is what §8.6 specifies.

**`scanned` is a summary; `scan_status` is the detail.** `scanned` is true only when every scanner that applies to the entrypoint ran and passed. For an entrypoint the two always apply — `SKILL.md` is text, and a binary asset's disclosed poison skip can therefore never arise for it — so `scanned` is `scan_status.secret && scan_status.poison` and the two agree. The disclosed-skip case is visible in the `files` listing, where the per-scanner status is reported for every file.

**The read operations are on the `CoreDB` interface as of P8.** P6 left them on the concrete `*DatabaseManager`; P8 widened the interface so the tool layer, which holds a `CoreDB`, can reach them without a type assertion. The reader's implementations and its read-only guard are unchanged.

**The read snapshot's read-only nature rests on discipline, and the discipline is pinned.** The transaction is opened with `sql.TxOptions{ReadOnly: true}`, but the SQLite driver ignores that option and issues a plain (deferred) `BEGIN`. The snapshot therefore takes a shared lock and no write lock, and it is read-only because the reader issues no write.

That is pinned by an **AST walk** over the reader's own source — **both** reader files, not one — rather than by a hand-maintained list. The check is **statement-based**, and it is anchored on **SQLite's own grammar**, not on a keyword list.

- the **spaced** reading is SQLite's tokenization: SQLite treats a comment as **whitespace**, so `DELETE/*x*/FROM t` is two tokens — `DELETE` and `FROM` — and every **executable** write is visible in it;
- a statement must be a **single** statement — a `;` anywhere but at the very end means another statement follows, and a `;` inside a comment or a string literal is not a separator;
- a statement that begins with `SELECT` is a read, **full stop**: SQLite allows no DML in a subquery (`SELECT * FROM (DELETE …)` is a syntax error), none in a CTE body, and no `SELECT … INTO`;
- a statement that begins with `WITH` is read only if it carries **no write keyword at the top level**. SQLite's only legal main statements after a CTE list are `SELECT`, `INSERT`, `UPDATE`, `DELETE` and `REPLACE`, and the last four are write keywords; the main statement sits at the top level, so the top-level words carry it;
- anything else — `DELETE`, `INSERT`, `PRAGMA`, `EXPLAIN`, `END`, `VACUUM`, `REVOKE` — is refused, because the reader issues plain `SELECT`s and nothing else.

**The side effects a `SELECT` cannot have.** SQLite allows no DML in a subquery, none in a CTE body and no `SELECT … INTO`, so a `SELECT` cannot write **the database**. The two process-level side effects it could otherwise have are closed as well: the substrate registers **no user-defined function** (`RegisterFunc` appears only in comments explaining why it is avoided), and this build's SQLite is compiled with `SQLITE_OMIT_LOAD_EXTENSION`, so `SELECT load_extension(…)` is refused at run time. `TestP6TheGuardRefusesARouteSQLiteReallyExecutes` **pins** that, so a change to the build shows up in the test suite rather than in a security review.

The **removed** reading rejoins a keyword that a comment split, which SQLite does not do. It contributes exactly **one** rule: if its first word is a **write** keyword, the text is refused. That catches `DE/*x*/LETE` — which SQLite rejects as a syntax error, so refusing it costs nothing — **without** manufacturing a keyword out of two unrelated tokens, which is what would make `SELECT up/*x*/date` a false positive. A word immediately followed by `(` names a **function**, and a function call is never a statement keyword: `SELECT replace(x,'a','b')` is a read.

The walk closes these routes, and **every one of them is pinned in the repository**: the evasion matrix in `TestP6TheReadOnlyGuardCatchesEveryEvasion` splices each of them into a **copy** of the reader and requires the guard to report it, and `TestP6TheReadOnlyGuardRefusesNoLegitimateRead` splices the controls into a copy and requires the guard to stay silent. The matrix's **size** and its **historically-important routes** are pinned as well — the count is a constant, and the routes that have caught a real defect are pinned by name **and by the SHA-256 of their snippet** — so the matrix can be neither quietly shrunk nor quietly substituted: a name pin alone stops a deletion, and only the digest stops a swap. **The digest pin is a review aid, not an enforcement mechanism**: the pin lives in the same file as the snippet it pins, so a simultaneous edit of both is possible — and what it guarantees is that such an edit shows **two** changed lines in one hunk instead of one.

The table below gives the guard's message for each route, **up to the SQL it quotes**.

| evasion | what the guard says |
|---|---|
| a write through `ExecContext` | *"issues a write through ExecContext at line N: the reader must never write"* |
| a write through `Exec` | *"issues a write through Exec at line N: the reader must never write"* |
| a **method value** — `exec := db.ExecContext` | *"binds the database method ExecContext at line N: the reader must never bind a database method"* |
| a method value passed as an **argument** | *"binds the database method ExecContext at line N: the reader must never bind a database method"* |
| a write smuggled through `QueryContext` | *"issues a statement that is not a single read statement at line N: the statement begins with DELETE, not SELECT: \"…\""* |
| a write smuggled through `PrepareContext` | the same, at the prepare site — a prepared statement's SQL lives there |
| a write executed through a prepared statement | *"issues a write through ExecContext at line N: the reader must never write"* |
| a write in a constant, **used** | *"issues a statement that is not a single read statement at line N: the statement begins with DELETE, not SELECT: \"…\""* |
| a write in a constant, **unused** | *"the SQL constant X is not a single read statement: the statement begins with DELETE, not SELECT: \"…\""* |
| a write in a **concatenated** constant (`"DELETE " + "FROM …"`) | the same — the concatenation is resolved |
| a write in a `WITH … UPDATE` constant | *"…the statement carries the write keyword UPDATE: \"…\""* |
| a write in a **comment-prefixed** constant | *"…the statement begins with DELETE, not SELECT: \"…\""* — the comment is removed, not obeyed |
| a write behind a **comment-split keyword** (`DE/*x*/LETE`) | *"…the statement begins with DELETE, not SELECT: \"…\""* — the comment is removed whole |
| a write behind a **comment-split keyword**, line comment (`DE--x⏎LETE`) | the same |
| a write with a comment **between** its keywords (`DELETE/*x*/FROM t`) | *"…the statement begins with DELETE, not SELECT: \"…\""* — the comment is spaced, and the tokens stay separate |
| an `EXPLAIN DELETE` | *"…the statement begins with EXPLAIN, not SELECT"* |
| an `END` — a transaction control | *"…the statement begins with END, not SELECT"* |
| a `REVOKE` | *"…the statement begins with REVOKE, not SELECT"* |
| a statement whose SQL is a concatenation of literals | *"issues a statement whose SQL is neither a literal nor a constant at line N"* |
| a statement whose SQL is built at run time (`fmt.Sprintf`) | the same — the argument is neither a literal nor a constant |
| a **multi-statement** `"SELECT 1; DELETE …"` | *"…the statement carries more than one statement: \"…\""* |
| a **dead** SQL constant no statement uses | *"the SQL constant X is never used by a statement: \"…\""* |

That is **twenty-two routes**. The **seventeen controls** — the legitimate reads the guard must not refuse — are pinned beside them: a plain `SELECT` written as a raw backtick literal, the same written as a double-quoted literal, a trailing semicolon, a `UNION` subquery, a read-only CTE, a `'UPDATE'` string literal, a `last_update` column, a `;` inside a literal, a doubled quote inside a literal, a `--` inside a literal, a bracket identifier containing a `;`, a bracket identifier containing a write keyword, a `?` bind placeholder, a **function** whose name is a statement keyword (`replace(x,'a','b')`), a **column** named after a statement keyword, an identifier split by a comment, and a CTE whose body is a read.

**The matrix is not merely about the guard's classifier.** A statement SQLite rejects as a syntax error proves nothing, so one route is checked **against SQLite itself**: `TestP6TheGuardRefusesARouteSQLiteReallyExecutes` runs `DELETE/*x*/FROM skill_package_files` against a real in-memory database and asserts that the row it would have removed is **gone** — and that the guard refuses the same text. The live database is never opened.

**The scope of the claim.** The walk covers the reader's **own two files**: every statement they issue, every statement they declare as a constant, and every database method they bind. A string literal passed to a non-database function is not inspected — it is not a statement the reader issues — and a statement issued by a helper in another file of the package is outside the walk. The behavioural pin covers the rest: the census in `TestP6ReadsChangeNothing` shows the whole substrate unchanged after every read. The guard is a source-level regression pin, **not** a security boundary: it audits the reader's own SQL text, not what a user-defined function, an extension, or a future hand-written `db.Exec` in another file of the package would do.

**The residual over-strictness, stated as a rule.** A `WITH` statement is refused if **any top-level word is a write keyword** — except a word that names a **function**, which is never a statement keyword — even when SQLite would accept it. The identifier that trips it may be the CTE's own name (`WITH replace AS (SELECT 1) SELECT * FROM replace`), a column reference in the main statement (`… ORDER BY release`), or anything else at the top level; the same word inside the **column list** (`WITH x (release) AS …`) is not affected, because it sits inside parentheses. The guard cannot tell a write keyword in the main statement from one used as an identifier without SQLite's parser. **The reader's own statements contain no `WITH`**, so nothing it owns is affected, and the refusal fails **closed**.

#### The CLI and MCP surface (P8)

P8 exposes the P6 reader on the CLI and the MCP surface, and adds the operator-driven import/export commands. The **MCP** surface is read-only and deliberately narrow; importing and exporting are CLI-only.

| surface | command / action |
|---|---|
| CLI | `mpm skill import <path> [--version V] [--allow-binary] [--json]` — **operator-only** |
| CLI | `mpm skill export <name\|id> [--version V] [--output FILE] [--json]` — **operator-only** |
| CLI | `mpm skill files <name\|id> [--version V] [--json]` |
| CLI | `mpm skill read-file <name\|id> --path P [--offset N] [--limit N] [--max-bytes N] [--raw] [--version V] [--json]` |
| CLI | `mpm skill verify <name\|id> [--version V] [--json]` |
| MCP | `mpm_skills` action `files` — params `skill_id`, or `name` + `version` |
| MCP | `mpm_skills` action `read_file` — the same selector, plus `path` (required), `offset`, `limit`, `max_bytes`, `raw` |
| MCP | `mpm_skills` action `verify` — the same selector |

**Import and export are CLI-only.** `mpm skill import` accepts a directory, a `.skill` ZIP archive or a standalone `SKILL.md`; it keeps the arbitrary path because the CLI *is* the operator, and the importer still applies every path-confinement, size, entry-type and scanner rule it applied before. `mpm skill export` writes a deterministic `.skill` archive and verifies it before writing: a packaged skill exports its package, and a skill that is not a package exports as a one-file package. Neither is an MCP action: an agent cannot create a package and cannot cause a byte to be read from disk.

**Import reports the importer's own status vocabulary.** The `--json` response carries `imported`, `already_installed` or `resurrected` — the values the shipped importer produces — rather than inventing a second vocabulary at the CLI boundary.

**No command or action accepts a filesystem path on the agent-facing surface.** `read_file`'s `path` is a canonical **package-relative** name (for example `references/templates.md`), validated by the reader's own path rules before any row is looked up. A host path — absolute, traversing, or carrying a drive letter — is refused with `invalid_path` (R4, T39). The `path` of `import` is not exposed to agents at all.

**The shipped importer has no `--name` or `--entrypoint` override.** The package's frontmatter names the skill and the entrypoint is the `SKILL.md` at the package root. The commands accept neither flag merely to ignore it: they refuse it with an explanation.

**A name alone does not identify a package.** The MCP actions require `skill_id`, or `name` **and** `version`; a name without a version is refused with `selector_invalid`, because the reader never picks a version silently. The **CLI** may resolve a name to that name's latest version, because the CLI is the operator's own surface: it resolves the version **above** the reader (through the ordinary skill lookup) and still hands the reader one unambiguous package.

**The wire shapes are §8.5's.** `files` returns the package hash, the count and each file's metadata; a file record is P2's `PackageManifestFile`, whose own JSON tags already carry the shape. `read_file` returns one file's hash, size, content, `encoding`, `truncated`, `offset`, `next_offset`, `source` and per-scanner `scanned` status; `next_offset` is `null` when the read is complete, and the terminal response carries `terminal: true` and `reason: "line_too_large"`. `verify` returns `verified`, the names of the checks that ran, and the failures as `{check, path, detail}`. MCP refusals are `success:false` documents carrying the stable reason code, so a caller can branch on the vocabulary rather than on prose.

**The content's encoding is explicit.** A text read has `encoding: "utf-8"` and carries the text. A `raw` read has `encoding: "base64"` and carries the exact bytes, losslessly — the response names the form, and a caller MUST use it. A binary asset read without `raw` is refused with `binary_requires_raw`, so binary content never passes through a text field by accident.

**The CLI is honest about damage.** `mpm skill verify` prints the report and exits `0` when the package verified, `1` when it did not, so a script can act on the result. Damage remains a **result** on the MCP surface (`success: true`, `verified: false`), exactly as the P6 reader defines it.

#### What P6 does **not** add

**No P7 export writer.** The `.skill` archive is the transport; the writer that produces one is P7.

**No P8 CLI or MCP surface** — *superseded by stage P8, specified above*: `mpm skill import`, `mpm skill export`, `mpm skill files`, `mpm skill read-file` and `mpm skill verify`, and the `mpm_skills` actions `files`, `read_file` and `verify`, are the surface P8 adds. The reader itself adds none of them.

**No agent-facing import.**

**No P9 promotion, garbage collection or lifecycle mutation.**

**No automatic execution.** A stored script is stored and flagged, never run.

**No HAL integration.**

**No change to the shared model-configuration project.**

**No new table and no schema change.** The reader reads the three package tables §6.8 specifies — `skill_packages`, `skill_package_files` and `skill_package_blobs` — plus `memories`, which `verify` reads to check the projection's hash and its version. It touches nothing else.

### 6.13 Skill Package Export (P7 — the deterministic `.skill` writer and the complete skills export)

The storage for a multi-file package is specified in [§6.8](#68-skill-package-storage-p1--storage-only). The **directory importer** and the export loss marker are specified in [§6.10](#610-skill-package-import-p4--directory-import-and-the-export-loss-marker). The **archive importer** is specified in [§6.11](#611-skill-package-archive-import-p5--the-skill-zip-adapter). The **reader** is specified in [§6.12](#612-skill-package-retrieval-p6--the-read-only-retrieval-and-verification-api). **Stage P7** adds the **writer**: the deterministic `.skill` export, and the complete skills export that carries every package it selects.

The format, the export contract and the stage plan are specified in the **Skill Packages design** (PR #222, *"MPM Skill Packages — a multi-file skill format"*), §5.4, §5.5, §5.6, §6.3, §10 and §13. **This section describes stage P7.**

#### What P7 changes

Before P7 the skills export carried the **projected skill row only**, and the loss marker named every package whose content had been dropped. P7 makes the export **complete**: the packages' bytes are exported, and the marker names only what could **not** be carried.

That is a change in the marker's **meaning**, so the marker is stated again here:

| field | meaning in P7 |
|---|---|
| `packages_omitted.count` | the number of packages that were **selected and not carried** — zero when the export carried every one of them |
| `packages_omitted.packages[]` | each omitted package, **with its reason** (`integrity_failure`, `package_not_found`, `file_name_collision`, `skill_row_not_exported`, `database_failure`, `export_failed`) and a human-readable detail. Every entry also carries the package's **identity** — `file_count` and `package_hash` — because the hash is the identifier that names the lost bytes. Both are read on the SAME snapshot the archives are read from, and they are carried for the omissions the EXPORTER produced as well as the ones the SCOPE produced |
| `packages_omitted.scope.total` | the number of packages in the store, whatever the export's filters selected. It is counted on **every** path, including an export of a collection that selects no package: a report that says "0 packages are in the store" when three are is a false statement about the store |
| `packages_omitted.scope.selected` | the number of packages the export's filters chose — the denominator the omission count is measured against |
| `packages_omitted.scope.carried` | the number of `.skill` archives the export actually produced |

**The omission reason is a closed vocabulary, and it separates "the bytes are bad" from "the publication failed".** The six reasons are:

| reason | meaning |
|---|---|
| `integrity_failure` | the package did not verify — its bytes are inconsistent |
| `package_not_found` | the package row is gone |
| `file_name_collision` | another package in the same export derives the same published file name |
| `skill_row_not_exported` | the package is in the export's scope, but its skill row is not among the exported rows |
| `database_failure` | the substrate failed |
| `export_failed` | the **catch-all**: any other cause. A package that **verified** and could not be published under a safe file name is one of them — it is not an `integrity_failure`, because its bytes are consistent and only the publication failed |

The `detail` field names the cause in every case, so a consumer that needs to know WHICH failure occurred reads it rather than the reason.

**A zero omission count is a positive statement only in the light of the scope.** Zero omitted out of twelve selected packages is a *complete* export; zero omitted out of zero selected packages says nothing about the packages that were never selected. That is why the scope is part of the marker.

#### The deterministic writer

A `.skill` archive is the **transport** for a package: the bytes a package is moved in. Two exports of the same package must therefore produce the **same bytes**, or the transport has no identity of its own and an operator cannot tell a faithful copy from a tampered one.

Everything that could vary between two exports is pinned:

| field | value |
|---|---|
| **layout** | **flat** — every canonical path sits at the archive's top level, so `SKILL.md` is at the archive's top level and §5.3.1's rule 4 makes the archive root the package root |
| **order** | `SKILL.md` first, then the other canonical paths **sorted**. The comparator is a **strict weak ordering** — irreflexive, asymmetric and transitive — because Go does **not** validate the ordering it is handed to `sort` |
| **timestamp** | every entry carries **1980-01-01 00:00:00 UTC** — the ZIP epoch, and the earliest instant a DOS timestamp can express |
| **permissions** | `0644`; `0755` for a file the manifest marks executable |
| **compression** | **`Store`** — no compression at all |
| **header fields** | no extra field of the **caller's** own, no comment, no archive comment — Go's `archive/zip` writer appends its own Info-ZIP extended-timestamp field (`0x5455`) to every entry, and that field's value is the pinned epoch, so it is part of the deterministic shape |
| **content** | the **original** package bytes, never the derived projection |

**The compression choice is load-bearing, and it is measured rather than assumed.** Go's DEFLATE output is **not stable across Go releases**: the same bytes compressed by Go **1.26.6** and by Go **1.27.3** produce archives of **different sizes and different digests**. (The exact sizes and digests depend on the fixture, so neither is quoted here — the **digests differing** is the claim.) A deflate archive's identity would therefore depend on the **toolchain** that produced it, which defeats the purpose of a deterministic transport. `Store` makes the archive's bytes a function of the package's bytes and the pinned header fields alone, so the same package exports to the same bytes on **every** Go release. The cost is size: an archive is the sum of its files rather than a compressed fraction of it.

That claim is **pinned as a constant**, not as a comparison: `TestP7ExportArchiveBytesAreIdenticalAcrossGoReleases` asserts the archive's SHA-256 against a literal. A test that compared two exports of the same package would pass on **both** Go releases — and would not have caught the toolchain dependence the `Store` decision avoids. A constant catches both, because the constant is measured on one toolchain and CI runs the other.

#### Verify before export, in one snapshot

The exporter **verifies** a package before it serialises it, reusing **P6's own verification** (`verifyPackageInTx`) and the **P1/P2 manifest primitives**. A missing blob, a corrupted hash, a mismatched file size, an invalid manifest, or a projection that contradicts the manifest **refuses the export**. There is no "export what is there" mode: an archive is a claim that these are the package's bytes, and a damaged package cannot make that claim.

The verification and the serialisation read the **same snapshot**. A verify-then-export sequence across two snapshots would permit the content to change between the verification and the serialisation — which is exactly the window the verification exists to close.

The exporter never **repairs**, never **mutates** and never **rescans**. It reads the rows the importer wrote and serialises them.

#### The round trip

`stored package → deterministic .skill → P5 import → identical package_hash and file hashes`

The property holds because the manifest's per-file fields — path, sha256, size, content type, role, executable and the scan statuses — are all **re-derived identically** by the importer from the same bytes. The `executable` flag comes from the file's **extension** (the import's own allow-list), not from the archive's mode bits, so the mode bits are documentation rather than identity.

The round trip is pinned across: a version-declaring package; a **versionless** package (whose effective version is `1.0.0-unversioned`); the **original** `SKILL.md` versus the derived projection; markdown references; scripts; binary assets; **shared content-addressed blobs**; empty supporting files; and packages built from **differently ordered** sources — which must export to the same bytes.

#### The legacy single-document skill

An ordinary skill — one with no package — can be exported as a **one-file** `.skill` archive: a single `SKILL.md` entry holding the skill's own bytes. The archive is a valid package for the P5 importer, which is what makes an ordinary skill movable by the same transport a package uses.

**This is an internal interface, not a surface.** `ExportSkillDocument` is part of the export interface P8 calls; `mpm export` does not use it yet, and the batch export carries **packages**, not ordinary skills. The claim it makes is deliberately narrow, and it is **refused** rather than approximated whenever the narrow claim does not hold:

- a **packaged** skill is **refused**. The skill's row holds the **projection** of its package — the original plus, for a package that declares no version, one inserted `version:` line — and the package's other files (references, scripts, assets) live in their own rows and blobs. A one-file archive built from the row would carry the projection rather than the original bytes and would omit every other file, so the package would come back a **different** package, or no package at all. That is the silent loss §6.3 exists to prevent, so the exporter refuses and names the way out: export the package.

**The transport adaptation is named, not glossed.** The archive carries the skill's **original** document — the bytes the skill's row holds, which for an ordinary skill **are** the original document. On the way back in, the importer derives a projection from it, and because a document that declares a version projects to itself, the round trip is byte-exact.

There is **no versionless case** in this transport. The substrate **refuses** to store a skill whose document declares no version (§5.2's frontmatter rule, enforced at the door by `SaveSkill`), so every skill in the store declares a version, the one-file archive always carries one, and the exporter never has to insert a line. The `1.0.0-unversioned` effective version belongs to the **package** path, where the importer inserts it into the projection it stores; it is not something the one-file export invents. The exporter changes no document and writes nothing to the database.

#### The complete skills export

The operator accepted the design's **sibling-directory** approach. A batch skills export writes:

- the **export document** — the same JSON document the export has always written, with the `memories` array, the `packages_omitted` marker and the new `package_archives` index;
- a **sibling directory** named for that export — `<output-path>.packages` — holding one `<name>-<version>.skill` archive per packaged skill.

The `package_archives` index is **machine-readable**: it names the directory, and for each archive its file name, the skill id, the package hash, the archive's own SHA-256 and its size. An operator can therefore check every archive without re-deriving what it should contain.

**The file name is derived from the package's canonical identity, and the derivation is checked as a FILE NAME.** A skill name is an **identifier**, and an identifier may contain a path separator — `a/b` is a legal skill name, and `a/b-1.0.0.skill` is a path, not a file name. So the derived name is refused when it is not a single safe path component: no path separator, not `.` or `..`, no leading dot, no control character.

**The derivation is not injective, so a collision is possible.** The skill `a` at version `1.0.0-b-2.0.0` and the skill `a-1.0.0-b` at version `2.0.0` both derive `a-1.0.0-b-2.0.0.skill`. Two archives with one name cannot both be published — the second would overwrite the first — so the **first** archive in the canonical skill-id order keeps the name, and every other one is **named as an omission** with the reason `file_name_collision`. An export never silently overwrites an archive.

#### The destination policy

A package-bearing export needs a destination that can carry the archives **and** the index that names them.

| destination | package-bearing export | package-free export |
|---|---|---|
| `--output <path>` | the document and the sibling directory | the document alone |
| **standard output** | **refused** — before anything is emitted | unchanged |
| **`--format csv`** | **refused** | unchanged |
| **`--format json-array`** (deprecated) | **refused** | unchanged |

The refusals happen **before anything is written**, so a refused export has written nothing at all — not a truncated document, not a half-published directory. Standard output cannot carry the archives; neither can CSV or the deprecated bare array, and an export that dropped the archives silently would be the exact loss R11 exists to prevent.

**The deprecated `json-array` policy is preserved, not widened.** The bare array is still available for every export that has nothing to lose, and it is refused for the one that does. The compatibility shim is safe in the same shape it had before P7: a consumer that cannot yet read the structured object keeps working for every complete export, and is given a clear error — not silent data loss — for the one that is not.

#### The migration consumer fails closed

`mpm migrate --from` reads the document's **`memories` array** — the projected rows — and nothing else. Importing a package-bearing document would therefore write the projected rows and **silently drop** every package's reference files, scripts and assets. Those bytes exist nowhere else.

So the consumer **refuses**, with a diagnostic that says what is missing and where it is. The complete import path — the document's archives imported as packages — belongs with the package import surface (**P8**), not with the memory migration, so it is **deferred deliberately** rather than half-built.

**TWO numbers decide the refusal, not one.** The document carries two independent statements about its packages, and the consumer reads both:

| key | says |
|---|---|
| `package_archives.count` | the archives the export **produced** |
| `packages_omitted.count` | the packages the export could **not** carry |

Reading only the first is a **fail-open**: an export whose every package failed verification writes `package_archives.count = 0` and `packages_omitted.count = 1`, and a guard that reads the first number imports that document normally — the projected rows land and the package's content is left behind. That is the loss the refusal exists to prevent, and it is reachable from this export's own output. So a document that **dropped** anything is package-bearing, whether or not it also carries an index.

**A MALFORMED shape is refused too.** A count that cannot be read, a negative count, and a count that disagrees with the list it accompanies (`package_archives.count` against `package_archives.archives`, `packages_omitted.count` against `packages_omitted.packages`) all leave the number of packages **unknown** — and an unknown number is not zero. A string count, a fractional count, a missing count, a null count, and an index that is not an object at all are all refused, with a diagnostic that says the index is malformed. The safe reading of an unreadable index is the one that refuses; treating it as "no packages" would be a fail-open in a fail-closed design.

**The SCOPE's arithmetic is checked too.** The document carries a third and fourth number, inside the marker's `scope`: `selected` is how many packages the export was about, and `carried` is how many it actually carried. Those and the counts above are one identity — `selected == carried + omitted`, and `carried` is the same number as the archive index's `count`. A document that breaks either identity is contradicting **itself** about how many packages it holds, and is refused. The quiet case is the one that matters: a document that says *"five packages were selected, none were carried and none were omitted"* names no loss at all, and a guard that reads only the counts would import it — leaving five packages' content behind without a word. A document with **no** scope is a pre-P7 document; there is nothing to check its numbers against, so it is imported normally.

A document that carries **both** counts at zero — a complete export of a workspace with no packages — is imported normally.

#### The filesystem safety

Archives and export metadata are written through **private staging paths**:

- The staging directory is created with a **random** name **beside** the output, so the publication is a same-filesystem rename and a predictable name cannot be pre-created as a symlink. It is removed on every failure path.
- Nothing is published until every archive has been written **and** its digest re-read from the staged file and checked.
- The document is written to a temporary name and **renamed** over the output, so the output is never truncated before its content is known to be complete.
- A **symlink** is never followed: the output path and the sibling directory are inspected **without** following links, and a symlink in either place is refused.
- An existing sibling directory that holds files is **refused**. An export never silently overwrites an archive.
- Every **published** archive's digest is verified by reading it **back** from the published location.
- The **document** is published with the mode `0644` on **both** paths, and the mode is set **explicitly**, so it does not depend on the caller's umask. The package-free path and the package-bearing path use the **same** writer, and the writer sets the mode before the rename: a temporary file is `0600`, because that is what a temporary file is, and a rename publishes that mode. (Before P7 the package-free path published `0666 & ~umask`, which is `0600` under umask `077` and `0644` under umask `022` — so the mode it published depended on the operator's umask.) The **archives** stay private (`0600`, inside a `0700` directory): the document is a shareable artefact, and the packages' contents are not.

**The publication is NOT one atomic operation, and the design does not pretend otherwise.** The directory is published by a rename and the document by a second rename. The **order** makes the intermediate state harmless: the **directory is published first** and the **document second**, so a document is never published pointing at archives that are not there — a lie the consumer could not detect. The reverse — a directory with no document — points at nothing, and the recovery is to remove the directory and run the export again.

**The recovery path is tested, not assumed.** An interruption between the two renames leaves a directory of archives and no document. The test asserts that the archives the interruption left behind are **intact and importable** — the interruption damaged nothing — that the next export **refuses** to run into that directory and says how to recover, and that removing the directory and running the export again succeeds.

**A partial publication is reported honestly.** Every failure that happens *after* the directory rename says so: the error names the published directory, says it holds this export's archives, and says to remove it and run the export again. An error that said only "the export failed" would leave the operator with a directory they did not know was there.

#### What P7 does **not** add

**No `mpm skill export` command and no new `mpm_skills` MCP actions** — *superseded by stage P8*. P7 extends the existing `mpm export` command, because complete skills export is explicitly part of the P7 contract, and it exposes an **internal export interface** — `ExportSkillPackage` (one package), `ExportSkillPackages` (a set, for the batch export) and `ExportSkillDocument` (an ordinary skill, as a one-file archive) — that P8's CLI calls directly. P8 adds `mpm skill export <name|id>`, which uses `ExportSkillPackage` for a package and `ExportSkillDocument` for an ordinary skill; the MCP surface stays read-only and does not gain an export action.

**No new multi-package ZIP format.** One archive carries one package. The batch export's archives are separate files beside the document, named by the document's index.

**No P9 lifecycle management, no agent-executable package content and no HAL integration.** A stored script is stored and flagged, never run.

**No change to the database schema, and no write to the database at all.** The exporter reads the three package tables §6.8 specifies, plus `memories`. It writes nothing.

**No change to the importer.** The `.skill` archive the writer produces is accepted by the existing P5 importer **by construction** — the flat layout is what §5.3.1's root rule expects — and no importer change was needed to make it so.

---

### 6.14 Durable Assignment Storage (Continuity 001, PR 1 — storage only)

A **work item** (`works`) is a commitment. A **thread** (`continuity_threads`) is a line of conversation. Neither is an **assignment**: a unit of work addressed to a named agent, with an owner, a lease, a state and an evidence trail. Continuity 001 adds that grain, in storage.

This section describes **PR 1 of six**: the storage only. No API, no CLI, no agent-facing surface, no dispatcher and no OpenCode adapter exist for it yet — the tables are created empty and stay empty until PR 2. The design of record is `docs/dev/continuity-001-assignment-schema.md`; the DDL is authoritative in `internal/core/migration_agent_assignments.go`, where it is a single literal whose SHA-256 a test pins, so the shipped schema cannot drift from the design note without failing the build.

#### What PR 1 adds

Two **additive** tables, seven indexes and thirty triggers. No existing table, row, index or trigger is modified.

| table | what it holds |
|---|---|
| `agent_tasks` | the assignment: its project, its place in the delegation tree, its recipient and role, its state, its idempotency key, its lease, the root's budgets, and the evidence pointers. |
| `agent_task_events` | the append-only ledger of an assignment's transitions. The event index is `UNIQUE` per assignment and a trigger refuses an index that does not advance, so the ledger is ordered and **monotonic**. |

The project axis is **reused, not duplicated**: PR #224's Stage 1 already shipped `projects` in `main` (commit `d8b373fb`), so an assignment references `projects(id)` and inherits Stage 1's containment idiom — the project id is denormalised onto the assignment and held honest by a **composite** foreign key, so a child cannot name a root or a parent of another project.

#### The state machine

Ten states, and the separations are the point:

`enqueued` → `delivered` → `acknowledged` → `accepted` → `in_progress` → `completed` → `review_passed` → `awaiting_operator` → `operator_approved`, with `cancelled` as the universal withdrawal.

**Delivery is not acceptance, and completion is not approval.** An assignment that was delivered and never acknowledged is **re-deliverable**, not lost: delivery is a state transition with its own **ledger entry** — the `delivered` event in `agent_task_events` — never a side effect of the row having been read. This is deliberately *not* the wake path's semantics: `scheduled_wakes.fired` is set in the same transaction that surfaces the row, so a crash after the mark loses the wake permanently, and that at-most-once path is not promoted into a delivery queue here.

The transition path depends on the role, and the **database** knows it:

- an **implementer** follows the path above, and **cannot skip its independent review**: `completed → awaiting_operator` is refused;
- a **reviewer** follows the path to `in_progress` and ends at either `review_passed` (the verdict was passing) or `completed` (the review asked for changes). A reviewer never reaches the operator's gate: a reviewer approves nothing.

`cancelled` is legal from **every** state except itself, for **every** role — including `operator_approved`, because an operator may withdraw an approved assignment. `operator_approved` and `cancelled` are otherwise terminal.

The gate is a **hand-off, not a claim**: an assignment at `awaiting_operator` cannot be claimed, because the work is finished and the operator holds the decision. Only a live assignment can be claimed, and the refusal covers both sides of the statement — a claim that arrives with the cancellation in the same write is refused too.

`operator_approved` is a **record, not a grant**. MPM records an approval that was verified **outside** MPM — its source, the exact revision it covers and a pointer to the evidence — and never manufactures or authenticates one. The approval names the exact action and the exact revision, so a change to the head revision after the approval was recorded leaves the approval **stale**, and staleness is observable rather than implied. A transition into the gate must name the action it awaits, and a transition into the approval must name its action, its revision, its source **and its evidence pointer**: an approval with nothing behind it is a claim about what was authorised with nothing to check it against. The approval must name the **same** action the gate awaited: the row has to say what was approved relative to what was asked.

The transitions must **supply** those fields, not merely carry them: the awaited action is set by the transition into the gate and by nothing else, and the approval's fields are set by the transition that records it. Without that, a row could be given the whole gate and approval record in an earlier write and then walk the path without naming anything, and the record would not be attributable to the event that claims it.

And the records are **born empty**: an assignment is created with no gate and no approval. A row created carrying them would be permanently wedged — the immutability rules would refuse every attempt to supply the value the transition needs, and the "must supply" rules would refuse a transition that re-stated it.

Once the gate is reached, **neither record changes** — not to a different value and not to nothing. That covers the action the operator is asked to authorise and every column of the approval: its action, its revision, its source, its evidence pointer and the moment it was recorded. The rule holds on the statement that **leaves** the gate as well, so an assignment cannot be approved for one action while the row says it was asked for another, and it cannot be approved with its awaited action erased. And it holds on the assignment's **later** states: the protection is scoped to the record rather than to the row's current state, so a cancelled assignment's gate and approval records are still fixed.

#### The delegation tree, and the budgets it inherits

A **root** assignment is the operator-authorised one: it is its own root, it has no parent, and it **carries the budgets** — `max_depth`, `max_tasks`, `max_concurrency`, `max_resource_units`, `permitted_operations` and `eligible_recipients`.

A **child** is an agent's delegation: it names its root and its parent, and it carries **none** of the root's budgets — including no allow-list of its own. That is the important part, and it is **structural** — there is no column in which a child could widen what it was given, so inheritance is a property of the schema rather than a rule the code is trusted to apply. A root must also name at least one permitted operation, every element of both lists must be a non-null, non-empty string, and a root's own recipient must be among its eligible recipients: a root that may do nothing, or that is addressed to an agent the tree may not target, is a silent misconfiguration rather than a safe default.

The tree is a **tree**: the root must be a root of the same project, the parent must belong to the same tree, the parent's depth must be exactly one less, and nobody is their own parent — checked on the insert path and on the update path. The depth condition is what excludes a **cycle**: following the parent chain must strictly decrease the depth, so the chain cannot come back to where it started. That condition is only sound because **the depth is immutable** — a depth that never changes makes the chain strictly decreasing by construction, where a trigger that merely checked the parent would be satisfied by two statements that each change a depth. The depth's immutability also means a child cannot be promoted to a root.

A child **does** carry a `resource_units` figure — its own consumption against the root's cumulative budget. It carries no budget *limit*: the limit it must respect is the root's `max_resource_units`, and enforcing that is the dispatcher's job, not the schema's.

#### The lease and the fence

`claim_epoch` is the fencing token. It advances by **exactly one** on every claim; a claim leaves the row with an owner and a lease; the owner changes **only** on a claim. So the epoch cannot be skipped or reset, and an owner cannot be reassigned without the row ceasing to be a lease. Only a **live** assignment can be claimed — the terminal states and the gate are refused on both sides of the statement.

The lease is **new** on every claim: the lease is the claim's window, and a claim that inherited the last claim's window would have no window at all. A claimed assignment keeps its lease, and an unclaimed one cannot be given one.

The owner is required to be **present** after a claim, but the schema cannot require it to have *changed*: a claim that renews the same holder's lease leaves the owner unchanged, and a trigger cannot tell that from a takeover that forgot to write the new owner. So the guarantee is the one the database can make — the owner is present, and only a claim changes it — and the API carries the rest. An assignment is born **unclaimed** — epoch 0, no owner, no lease — and an assignment that was claimed, or that has a ledger, is cancelled and never deleted, so its id cannot be reused and a stale token cannot become current again.

The fence against a **stale** owner is the `WHERE` clause of the writing statement — `WHERE id = ? AND claim_epoch = ?` — because that comparison is atomic with the write. It is deliberately not a trigger: a trigger cannot see the epoch a caller *presented*. A lease that expires without a transition is recoverable; the next claim takes it and advances the epoch, which invalidates the previous holder.

#### Nothing is replaced, rewritten or reused

`INSERT OR REPLACE` is DELETE + INSERT, so it defeats every rule that is enforced by a `BEFORE UPDATE` or a `BEFORE DELETE` trigger: the update triggers never fire, and SQLite does not fire the delete triggers for REPLACE's implicit delete unless the `recursive_triggers` pragma is enabled, which MPM does not enable. The storage therefore refuses an INSERT whose id or whose idempotency key already exists, and an INSERT into the ledger whose id or whose `(task, index)` pair already exists. SQLite runs the insert trigger **before** the conflict resolution, so the conflicting row is still there and the replacement is refused as a whole: the existing row survives with its role, its state, its lease, its claim epoch and its approval record intact.

`UPDATE OR REPLACE` is the other half of the same hole: it resolves a uniqueness conflict by **deleting** the conflicting row, and the delete triggers do not fire for that implicit delete either — so without a guard a **claimed** assignment could be destroyed by an UPDATE that merely set a colliding idempotency key, its id freed and a stale token made current again.

And a collision is not the only way to free an id: a **rename** frees it without any conflict at all, and a fresh row can take the freed id, come back at epoch 0 and be claimed at epoch 1 — so the previous holder's stale token (`WHERE id = ? AND claim_epoch = ?`) matches the **new** row. The storage therefore makes the id and the idempotency key **immutable**. That closes the hole from both sides: the rename is refused, and a collision cannot arise, because the only two columns a uniqueness conflict can be resolved on are the two that no longer move.

The ledger's ids and indexes are guarded the same way, so a ledger entry cannot be destroyed by a replacement in either form, and the ledger's append-only property holds against an ordinary SQL statement and not only against an explicit `UPDATE` or `DELETE`.

#### What the database enforces

Thirty-four properties are enforced by the schema itself rather than by convention — the creation state, the unclaimed creation, the refusal to reuse an id or a key, the immutability of both, the tree's shape on both write paths, the depth's immutability, the role-aware state machine, the universal cancellation, the operator's gate and its approval record, the rule that each is written only by its own transition, the rule that both are born empty, the epoch discipline, the owner discipline, the refusal to claim anything terminal or at the gate, the lease's tie to the claim, the root/child budget shape, the one-project containment, the two lists' element types, the ledger's monotonicity, append-only nature and state vocabulary, the refusal to delete anything with children or a ledger by a DELETE statement, and the type of every identifier, key, number, pointer and JSON column.

The guarantees above are the ones a **database file** can make. A `DROP TABLE` destroys every row without any trigger firing, and `PRAGMA writable_schema` can remove the triggers themselves; a file under an adversary's control is not the threat model, and the substrate is not the boundary.

`docs/dev/continuity-001-assignment-schema.md` lists them one by one, **and names the six that the schema does not enforce** — the fence, the recipient membership, the depth limit, the tree budgets, the findings capture and the authorisation of a root — so that "the schema enforces it" and "the API enforces it" are never confused. It also records the two closed vocabularies — the role and the event type — and the fact that widening a `CHECK` on a live table in SQLite means rebuilding that table, so a later PR that needs a third role must plan for a rebuild.

Two boundaries are enforced **twice**, on purpose: the composite foreign keys hold the tree inside one project on the delete path, and the tree-shape triggers hold it on the insert and update paths; and the state vocabulary's `CHECK` sits behind the state machine's triggers. Both layers are measured by the negative controls, and the design note records which test is load-bearing for which.

#### The tables are local-only

They are created by a **migration**, not by `BaseTables`, so `attachShared` never propagates them into the cross-workspace `shared` schema. The migration runs inside the fatal migration transaction on every open, so a fresh database and an upgraded one take the same code path and the same DDL text, and the sentinel row is written **last** inside that transaction — a failure at the sentinel write rolls the DDL back with it.

#### The restore allow-list

Both tables are registered in `CanonicalMPMSchema`, so `mpm restore-db` **accepts** a dump that contains them. Without that registration every backup taken after this change would be rejected — a loud, immediate failure. The acceptance is proved through the **command**: `cmd/mpm/handlers_restore_assignment_test.go` builds a dump from the live schema — the real DDL of every table, index and trigger, plus real rows — and requires `mpm restore-db` to accept it and to restore the tables, the indexes, the triggers and the rows. A second test in that file proves the other shape: the one the **backup** command writes, because `mpm backup` is `sqlite3 .dump` — the data before the indexes, with the foreign keys turned off for the duration. Both restore. As with the Continuity tables, the registration also means an **old** binary refuses a dump taken by the new binary: the allow-list is not weakened to hide that.

### 6.15 The Assignment API (Continuity 001, PR 2 — the service, the CLI and the agent surface)

§6.14 shipped the **storage**. This section ships the **business logic** that writes those rows, and the two surfaces that drive it. The design of record is `docs/dev/continuity-001-assignment-api.md`; the service is `internal/core/assignment/`, the operator's CLI is `cmd/mpm/assignment_cmds.go`, and the agent-facing tool is `internal/core/tools/handlers_assignment.go`.

#### One implementation, two doors

The CLI and the MCP/`mpm call` surface are two doors into the **same** service. Every transition rule — the state machine, the fence, the delegation bounds, the review's independence, the operator's gate — lives in `internal/core/assignment/`, so there is no second copy of the logic to drift.

The service takes an **injected clock**, so the lease semantics are observed rather than waited for: no test sleeps, and an expired lease is reclaimed deterministically.

#### The authority boundary, and what it is not

Three operations are the **operator's**: creating a project identity, creating the root assignment, and recording an operator approval. None is an action of `mpm_assignment`, none appears in its schema, and none is reachable through `mpm call`. They are **absent**, not refused: there is nothing to dispatch to. The operator reaches them through three dedicated CLI verbs, `mpm assignment create-project`, `mpm assignment create-root` and `mpm assignment record-approval`. A project is `cpj-` and 16 lowercase hexadecimal characters; creation is idempotent for a live identity and refuses a withdrawn one.

That is stronger than a refusal at call time, and it is stronger than a confirmation flag. A boolean the caller sets cannot distinguish "the operator asked for this" from "the caller decided this" — and a flag that *did* distinguish them would be a secret available to any agent running under the same account, which is no secret at all.

The service's own defence is an interface with an **unexported method**: `OperatorAuthority` cannot be implemented outside the package, so no JSON payload and no agent-facing handler can fabricate one.

**Attribution is not identity.** Every write records who the caller *says* it is — `actor_address`, `actor_kind` — and nothing in the service branches on that attribution to grant authority. MPM runs in a single-operator trust domain: an agent under the operator's account can read the operator's files and run the operator's binaries. The recorded address is a **note about who wrote a row**, never a credential.

#### The fence

Every state change presents the caller's **current claim epoch**, and the write is `WHERE id = ? AND claim_epoch = ?` with the **presented** epoch. A stale holder's write therefore matches **no row**, atomically with the write itself.

There are **two** writes where the presented epoch is not a lease holder's claim about the world, and both are stated rather than left to be discovered: the **approval**, where the operator is not a lease holder and presents the epoch it *read*, so the approval lands only on the revision the operator actually read; and the reviewer's write on the **subject**, where the subject is a different assignment in a different row and the clause binds the subject's own current epoch — it says "the subject did not change under me" rather than fencing a stale writer. The reviewer's **own** row is fenced properly, and that is the fence the stale-reviewer test observes.

The fence is enforced **twice**, in two independent places: the service's check and the `WHERE` clause of the writing statement. The negative controls measure both halves separately — removing either one alone changes nothing, and removing both makes the suite fail. A fence carried by one line of code is a fence that one careless edit removes.

The **claim** is a compare-and-swap on the same principle: the caller presents the epoch it believes is current, the epoch advances by exactly one, and the write is conditioned on the presented epoch. Two simultaneous claims cannot both become the valid owner.

A **live lease is not stealable**, and an **expired** one is reclaimable: the reclaim advances the epoch, writes a new owner and a new lease, and fences the previous holder out. A **renewal advances the epoch too** — the lease changes only when the epoch advances, so a renewal that kept the epoch could not move the lease at all.

#### Delivery is at-least-once, and never exactly-once

The delivery transition is refused a second time — the state machine has one `delivered` state, and a second delivery would be a second state change. That is **not** the delivery being lost: the assignment stays in the **recipient's inbox** until somebody acknowledges it, so a second runtime addressed to the same recipient picks the work up rather than finding it gone; the refused delivery writes nothing; and the recovery is to continue from the current state. The guarantee is therefore at-least-once **over the recipient**, not over the runtime.

#### The delegation is bounded by the root, not by the child

A **root** carries the budgets: `max_depth`, `max_tasks`, `max_concurrency`, `max_resource_units`, `permitted_operations` and `eligible_recipients`. A **child** carries none of them — the schema makes that structural — and the service adds the two rules a `CHECK` cannot express:

* the child's **recipient** must be among the **root's** eligible recipients (N2), and
* the child's **depth** must be within the **root's** `max_depth` (N3) — the root's, not the parent's, because the parent is not the budget holder.

A refusal writes **nothing**: no row and no ledger entry.

**PR 2 does not require the delegator to hold the parent**, and the reason is stated rather than implied. MPM has no identity to check — it records who a caller *says* it is, and that is not authentication — so a "only the holder may delegate" rule could only check that the caller knows the parent's current epoch, which anyone who has read the assignment also knows. That would be theatre. What PR 2 enforces is the two bounds that are structural (the recipient list and the depth); what bounds the **number** of children is the root's `max_tasks`, and **PR 4** enforces that.

#### Idempotency, and the race it has to survive

The idempotency key identifies one logical assignment. PR 1 found that the before-insert trigger fires **before** the conflict resolution, so `ON CONFLICT DO NOTHING` aborts rather than resolving the duplicate. The service therefore **selects** rather than relying on the conflict resolution, and falls back to a read-back when the insert is the statement that loses the race. A repeated key resolves to the **existing** assignment; a repeated key describing a **different** assignment is a **conflict**, because handing back a row that does not match the request is worse than an error.

#### The review, and its independence

An implementer's assignment travels `completed → review_passed`, and somebody must perform that transition: the **independent reviewer**, a separate assignment with `role = 'reviewer'`. Its payload names the assignment it reviews — `{"review_target": "at-…"}` — so the delegation that created it **fixes** the target and the reviewer cannot be re-pointed afterwards.

The subject must be an implementer in the same tree, and it must not be an **ancestor** of the reviewer: a reviewer delegated *by* the work it reviews is refused. The walk terminates because the depth is immutable and therefore strictly decreasing. The other direction — a reviewer reviewing work it delegated itself — is not merely unchecked but **unreachable**: the reviewer's target is fixed by the delegation that created it, and a child's id is minted when the child is created, so a reviewer cannot delegate a child and then name it. The payload is immutable afterwards.

A **passing** verdict moves the subject to `review_passed` and the reviewer to `review_passed`; a **`changes_requested`** verdict leaves the subject where it is and leaves a **note** on its ledger, so a failed review is not invisible on the work it judges. The hand-off to the operator's gate is a **separate, explicit** operation, so reaching the gate is a decision rather than a side effect of the verdict.

**The rework is a new assignment.** PR 1's state machine is a forward path with no way back from `completed`, and PR 2 does not widen it: a `changes_requested` verdict leaves the subject `completed`, and the rework is a **child delegated from the subject** — a fresh assignment that walks the path from the beginning and is reviewed in its own turn.

#### The gate, and the approval MPM does not manufacture

`HandoffToOperator` moves `review_passed → awaiting_operator` and **supplies** the exact action the operator is being asked to authorise. `RecordApproval` moves `awaiting_operator → operator_approved` and supplies the action, the revision, the source **and** the evidence pointer — and the approval must name the **same** action the gate awaited.

**The approval is a fenced write.** The operator presents the claim epoch it read, and the write is `WHERE id = ? AND claim_epoch = ?` with that value — the same rule every other state change follows, and the one place where following it mattered most, because the approval **is** the gate. An approval that does not match the assignment as it stands does not land, and it leaves nothing behind: no state change and no ledger entry. An approval that names **no** epoch is refused separately — that is no claim about a revision at all — and the refusal names the epoch the assignment is actually at.

**MPM records an approval it did not manufacture.** The revision and the evidence pointer are the operator's claims about what was authorised, and the row says so. Nothing in PR 2 authenticates an approval, and no command in PR 2 merges a pull request, deploys, or changes any state outside the assignment ledger: the authority to merge and to deploy stays exactly where it was.

The staleness of an approval is **observable** because the row carries the revision it named — a reader compares it with the head revision and sees that they differ. MPM does not make that comparison itself: it does not know what the head revision is, and asking it to would mean asking it to authenticate the approval, which is the thing it must not do.

#### What PR 2 does not enforce

PR 1 deferred the tree's **aggregate** budgets to PR 4, and PR 2 leaves them there: `max_tasks`, `max_concurrency` and `max_resource_units` are recorded per assignment and **not summed**. PR 2 must not claim that protection is operational — **PR 4 enforces it.**

Nor does PR 2 supply an identity provider, an RBAC layer, a signing scheme or an approval broker. The epoch fences a **stale writer**, not a **hostile** one.

#### The negative controls, and the two defects they found

PR 2's controls live in `scripts/continuity-001-pr2-controls.py`. They mutate the **service's source** — PR 1's invariants lived in the database, PR 2's are code — and require the acceptance suite to notice. **Sixteen controls: fourteen are load-bearing, and two measure the defence in depth** by removing one half of the fence at a time and observing that nothing changes.

The harness's **exit code is the gate**, and it can fail: a load-bearing control that did not detect its removal, and a defence-in-depth control that broke the suite, are both refused. The gate asks **three** questions of a load-bearing control — the named test must fail; the control must break nothing it did not **declare** it would break, so a mutation that broke the statement (and failed the named test for the wrong reason) cannot read as a pass; and the control must not have broken more than a third of the **baseline** — the number of tests the suite runs when nothing is mutated, measured once before the controls run. A mutation that took the suite with it broke the build rather than removing an invariant, and a mutation that **aborted** the suite (a panic kills the test binary, so the other tests never ran) is caught by the same bound, because its run produced fewer tests than the baseline. The comparison is two-sided (a run that produced *more* tests than the baseline is not a run of this suite), the skips are watched by **identity** rather than by count (a skipped test did not run, so it neither passed nor failed, and only the *same* test skipping is innocent), and the boundary case is stated: **exactly** a third is accepted and more than a third is refused. The baseline is **required** — a missing one fails closed, because a measurement without a denominator is not a measurement — and it must be **fully green**: a baseline in which any test skipped is refused, because a skipped test cannot be part of the denominator. The third question is what stops the declaration from becoming an escape hatch. The exemptions are printed on every run, and the harness carries its own `--selftest` for all of this, which a test runs. The self-test's own cases are checked by **mutation**: each of the gate's mechanisms is removed one at a time in a scratch copy, and each removal that changes the gate's behaviour must make the self-test fail — a mechanism with no case that fails when it is removed would break the gate silently. The matrix lives in a **Go test**, outside the harness, because a mutation that neuters one of the harness's own checks cannot be caught by that check: the harness has no observer left, the check *is* the thing being neutered. The Go test copies the harness to a temporary directory, applies one mutation at a time, and requires the harness's own self-test to fail against the copy — so the matrix is an independent observer rather than a self-report.

The harness's **own gate** is checked the same way, by a **second** matrix: the harness's `main()` — the arithmetic that turns a run into a measurement, the verdict, the exit code and the module-level exit — was exercised by nothing in the tree, because every invocation used the self-test, which returns before `main()` is called. A mode of the harness now stubs the suite and the controls and goes through the module-level exit, and a Go test requires that mode to exit **non-zero**; every mutation of the gate's own path must make it exit zero. The harness's real gate is run by `make test-continuity-controls`, and by CI.

A case that derives its own boundary from the thing under test is not a case: the harness's bound — a third of the baseline — is exercised by a case that lands a control **exactly at the line** and one **exactly one past it**, and the line is a literal checked against the suite's real size rather than derived from the harness's own constant. The constants the harness publishes — the suite size, the bound's line, the count of checks — are themselves checked, from outside, by Go tests; a published number nobody checks drifts.

A question that can ask nothing is not a question: the gate's first question is "did the **named** test fail?", and a control that names **no** test makes it vacuous — so the gate refuses a control that names no test, every load-bearing control names one, and the self-test exercises both the "detected nothing" shape and the "names nothing" shape for **every** control.

A bound that is only meaningful relative to an unpinned selection is not a bound: the harness's bound is a third of the **measured** baseline, and the selection is what the baseline is measured over — so the selection is pinned, against the acceptance suite the bound is published for. A selection one edit wider would move the published line and weaken the bound without changing a single control.

A verdict that holds over whatever was measured is not a verdict: "every control that **ran** was load-bearing" is only a statement when the set of controls that ran is the set that was supposed to run — so the measurement carries a **floor**, the floor is stated by the production path, the baseline the bound is measured over must be the **published** suite size, and the production path itself is exercised by the self-test. A measurement over one control out of sixteen would otherwise be certified with an honest-looking "1/1" and a green exit code.

The harness's own checks are **predicates**, and each predicate is driven with a deliberately wrong value to prove it can fail. Every predicate also **records that it ran**, in a log the caller owns, and the self-test's published case count is that log's length — so a check that stops running, or a check whose call site is neutered, leaves the count short and the count's check fires. The count's own check is pinned from outside: a Go test mutates the published literal in a copy and requires the self-test to fail, so a copy whose count check has been disabled is caught by name. The self-test's case count is **published** and checked in two places: the harness compares its own count against the published literal, and a Go test compares the harness's *printed* count against the same figure, so a case added without the published figure being updated fails the suite.

A harness nobody asks to work is not a measurement, and neither is a harness asked to work the wrong thing. The **invocation** is a claim too: the Makefile's `test-continuity-controls` target must run the harness with **no** `--only` — `--only` selects a single control and the floor is one when it does, so a target that asked for one would certify one control out of sixteen and pass — and must not run the harness's self-check mode, which stubs the suite and the controls and therefore measures nothing. The CI step that runs that target must not **discard the harness's exit status**: the exit code is the gate, so a step ending in `|| true` or `exit 0` reports success whatever the harness said, and the step must invoke the target rather than the script. The suite the harness measures is the acceptance suite, so the harness's `go test` command must carry the **selection** and the **package** — a command that dropped `-run` would measure the whole package — and every control's mutation must land inside that package: a control that removed code the suite cannot see would measure nothing and be reported as load-bearing. The design note publishes every control and the test it must fail, and that table is compared with the harness **row by row**, so the table a reader can check is a table the build checks. What is **not** mechanical is the link between a control's mutation and the **invariant** it claims to break: that link is prose, it is read by a human reviewer, and it is recorded as open rather than claimed as closed.

A pin that cannot see is not a pin. The harness's structure is read as **code**, never as text: a commented-out expectation looks exactly like a control that names a test, and a commented-out command looks exactly like the command the harness runs, so the comments are stripped before the structure is read — and the stripper understands quoted strings, so a `#` inside one is not a comment. A mutator's reach is followed through the **helpers** it calls, because a helper can name a file the mutator's own body does not: every control's mutation must land inside the package the acceptance suite lives in, and the one control that would have reached outside it — by removing PR 1's epoch-discipline trigger, which this suite cannot observe and PR 1's own suite covers — no longer does. The note publishes three tables that a reader can check — the ten properties and their tests, the controls and the tests that must fail, and the extra tests each control's removal breaks — and all three are compared with the tree in **both** directions, so a test that was renamed, a row that names a test that does not exist, a row that dropped a test, and an exemption that was removed or invented are all caught. A step that could **never run** — a backgrounded command, a step-level condition, or `continue-on-error` in any spelling — discards the harness's verdict as surely as `exit 0` does, and none of them is permitted.

The controls are not decoration. Their first run found two defects in PR 2's own code and tests:

* the transition's `WHERE` clause bound the row's **current** epoch — read inside the same transaction — so it always matched and fenced **nothing**. The clause now binds the **presented** epoch, which is what makes it a fence at all.
* two tests presented a stale epoch to an assignment still in `enqueued`, so the **state machine** refused them before the fence was consulted. Both now put the assignment in a state where the transition is legal, so the refusal they observe is the fence's.

### 6.16 The dispatcher (Continuity 001, PR 4 — the bounded autonomous dispatcher)

§6.15 shipped the **service**; PR 3 shipped the **execution path**. Neither of them decides *which* assignment runs next, and neither of them was allowed to: a decision that picks work is a decision to spend real model budget, so it belongs to the operator.

PR 4 ships that decision, and it ships it **off**.

#### It is a coordinator, not a runtime

The dispatcher finds work MPM already knows about, proves the operator's root authorises it, claims it through the fenced claim API, and hands it to PR 3's existing OpenCode adapter. It never runs a model itself, never creates an assignment, and never grants an approval. It is a bounded `run once`: it dispatches at most its configured number of assignments, it never polls, and it never retries inside the call.

#### The switch is a file, and a missing file means off

Autonomous dispatch is off unless an operator writes a configuration file — `~/.mpm/dispatch.json` by default, or wherever `--dispatch-config` points. A **missing** file means off, and the disabled dispatcher reads no row, builds no runtime and starts no session. A file that is **present and enabled** must be **complete**: a configuration that names no lease, no runtime window, no workspace or no source repository is refused rather than completed with invented values. A file that is **present and broken** is refused too, and the refusal names the file: a broken configuration is not a reason to guess, and it is not a reason to dispatch.

An **unknown key** is refused as well. A silently ignored key is a typo the operator cannot see: they wrote `lease_second` and the dispatcher used the default, and the difference between the two is the difference between a lease that covers the runtime window and one that does not. So is **content after the object**, because a configuration whose meaning depends on where the reader stopped is not a configuration.

The paths the configuration names must be **absolute**: the sandbox roots are built from them and the containment resolves them against the filesystem, so a relative path would make the containment's own guarantee depend on the working directory. That is checked before anything is claimed, not discovered at the factory afterwards.

There is no environment variable that turns it on by accident, and "installed" is not "enabled".

#### The worktree is host-created, and the worker never owns Git

`workspace_root` names where one worktree per assignment lives, and `repository_path` names the source repository. The host creates a genuine Git worktree at the assignment's exact `base_sha`, on a branch derived from the assignment id, and verifies it before recovery reuse. A pre-existing path is adopted only if it is a **linked worktree of that repository**, on that branch, whose history contains the base, and whose Git metadata points back at this workspace; a bare directory, a full clone, a symlinked path, another repository's worktree, another branch, a moved worktree or a tampered pointer is **refused**. The two configured paths must be absolute, must not be the same or contain one another, and the repository must not be under `/usr` or `/usr/local` (which the worker's namespace binds). The repository is validated when the engine is built, before the first claim. **Recovery verifies an existing worktree and never creates one**: a missing worktree is reported as `recovery_required`, because an outstanding attempt implies a launch and a missing worktree is a fact for a human.

The worker remains **file-edit-only**. The worktree's `.git` is a pointer file whose target is the source repository's metadata. The configuration refuses a repository under `/usr` or `/usr/local`; the operator must also keep the source checkout outside the dispatch sandbox tree (`$MPM/opencode/runs/<assignment>`), whose subdirectories are bound read-write. Given those placements, the target is outside the worker's namespace: the worker can read the checked-out files and cannot reach or modify the Git metadata. The **host** stages and commits; tests run outside the namespace under operator or CI control, and a failing test reaches the worker only as a recorded, bounded note — never as a general shell.

#### Two verbs, and they are the operator's alone

`mpm assignment dispatch` performs one bounded pass and prints a machine-readable report. `mpm assignment dispatch-status` shows what is **pending**, what is **blocked** and what is **recoverable**, plus the budget picture of every tree involved, without dispatching anything.

Neither is an agent-facing action and neither is reachable through `mpm call`. Starting inference is the operator's decision, and the dedicated verbs are the boundary: the capability exists, and it exists only in the operator's own front door.

#### The scheduler may run a pass, and does nothing without the file

The scheduler registers one tick handler that runs the **same engine** with the **same configuration**. The handler reads the configuration file on every tick, so an operator can enable or disable the dispatcher without restarting the scheduler, and a missing file means the handler does nothing at all. An installed scheduler never dispatches on its own. The scheduler's own cadence, its existing handlers and its wake semantics are unchanged.

#### The aggregate budgets are now enforced — in the service

PR 2 recorded `max_tasks`, `max_concurrency` and `max_resource_units` on the root and deliberately deferred their enforcement. They are enforced now, and the enforcement lives in `internal/core/assignment`, **not** in the dispatcher: a dispatcher-side check protects only the dispatcher, while the service's check binds every caller — the dispatcher, the CLI and the MCP surface alike.

The count and the write are **one statement**. The `INSERT` that creates a child carries the task and resource conditions in its own `WHERE` clause, and the `UPDATE` that claims an assignment carries the concurrency condition in its own, so the database evaluates the count against the same snapshot the write lands on. A writer whose snapshot goes stale is refused with `SQLITE_BUSY_SNAPSHOT` and the transaction is retried against a fresh snapshot, which re-evaluates the count. A **live claim** is a claim whose lease has not expired and whose work is unfinished — a finished assignment keeps its lease, so counting leases alone would fill a tree with completed work and refuse the next real task.

**`resource_units` is a DECLARED RESERVATION, not a measured spend.** It is fixed once when the assignment is created, and it is what the assignment costs against the root's cumulative budget. MPM does not meter tokens and the framework's own usage reporting, where it exists, records request and response **sizes**, not cost, so this is a ceiling on the work the operator **authorised** and it must not be described as a verified monetary or token-spend ceiling. A **retry is not charged twice**: a retry is a new attempt on the same row, and the reservation lives on the row.

**The change to the claim's statement is measured, not asserted.** PR 2's negative controls pin the claim's **source text** — they mutate it and require the acceptance suite to notice — so putting the concurrency condition in that statement moved two of those pins. The pins follow the new text, the mutation they make is unchanged (the claim's `WHERE` clause stops presenting the epoch, and the value it binds goes with it, so the statement stays a statement and not a bind error), and the control is still load-bearing: `TestAPIClaimPresentingAStaleEpochIsRefused` fails under it, exactly as before. PR 4's own budget tests carry their probes too — moving the count outside the writing statement is what fails them, and that is the claim being made.

#### The lease, and why there is no renewal

The dispatcher does not renew during execution, and it cannot: a renewal advances the claim epoch, and PR 3's attempt writes are fenced on the epoch, so a renewal in the middle of a run would make the running attempt unable to record its result — and the next dispatch would duplicate the work. The lease is therefore sized **once**, up front, to cover the whole runtime window plus a margin for the adapter to observe the outcome and write it down; a configuration whose lease cannot cover that window is refused, and work that does not fit is refused rather than started.

**Every dispatch takes a claim, and a live lease is never reclaimed.** The dispatcher does not try to recognise "a lease I already hold" by the owner string: the operator's one-shot and the scheduler's tick share that string, and a second one would then resume an attempt the first one is still working on — both would prompt the same recorded session. PR 2's compare-and-swap decides instead: one claim per epoch, whoever asks first. An assignment under a live lease waits for it to expire, which is the safe direction in both directions: an expired lease is not evidence that the old process stopped, and a live lease is not evidence that it did.

#### Recovery observes; it never invents

A run can be interrupted after the claim, after the intent, during the execution, or after the runtime ended, and each leaves a different record. The dispatcher **observes** the recorded session through the runtime and reconciles through the **existing** fenced path — the adapter that owns a runtime's report is the only thing that records it.

What it never does: it never reclaims a **live lease**; it never turns "the runtime could not be asked" into a success — that is **ambiguous**, and an ambiguous attempt stays ambiguous until an operator explicitly reconciles it — a later observation alone does not clear it; and it never stops a session. **An ambiguous attempt is a hard execution barrier.** A missing native session, an expired lease and a newer claim epoch do not prove that it did no work. The adapter refuses a new launch for any non-record-only execution while an ambiguous attempt exists anywhere in the task's history, even behind a later failed or completed attempt; the dispatcher reports `recovery_required` before it claims. Only an explicit operator reconciliation may clear it. There is no verified host operation that safely ends an OpenCode session, so a session that may still be working is a **blocker**: the dispatcher refuses to put a second writer into the same workspace, records the state where the operator will see it, and says so.

**The inspection decides, not the epoch arithmetic — except for ambiguity.** A session recorded by a LAUNCHED attempt that the runtime has never heard of was never created, so re-running the objective cannot duplicate work. An **ambiguous** attempt is never treated as safe merely because its session is absent: it is the hard barrier above. a session that exists and has not reported an outcome may still be working, and that blocks; a runtime that cannot be asked at all blocks too, because nobody can then say whether the session is still running. The drain window is **real** time rather than the injected clock: the injected clock governs the lease, and a wait bounded by a clock that never advances is a wait that never ends.

**One assignment, one outcome — and no attempt is lost to a blocker.** An assignment can carry more than one outstanding attempt: PR 3's reconcile creates a new attempt when the epoch advances, and the older one stays outstanding. Every attempt is inspected, because an older session may still be working, and every reconcilable outcome is recorded — **a blocker is not a reason to lose another attempt's record**, because the reconciliation *is* the write that records a runtime's outcome. The **report** says one thing about the assignment: the blocker, because that is what the operator has to deal with.

**THE RECOVERY PASS NEVER LAUNCHES.** The adapter decides for itself whether to record an outcome, resume a recorded session, or mint a **new attempt and launch it** — and the third is what a recovery pass must never do, because a launch from the recovery path is a second writer into a workspace whose earlier session may still be working. So the recovery pass asks the adapter to **record only**, and the adapter **refuses** to resume or to mint an attempt when it cannot record. The refusal is loud.

The drain's two endings are kept apart too: the window closing is the drain's own end, and the caller cancelling is somebody stopping the run on purpose. A cancelled run is checked BEFORE an unreachable runtime, because a command on a cancelled context fails, and reporting that as "the runtime could not be asked" would be a lie about the runtime. A cancelled run writes **no** note, in either path: a note that says "recovery required" for a deliberate stop would train the operator to ignore the notes that matter.

And only a **recording** is ever described as one: an adapter refusal wrote nothing, so a report that says "was reconciled" about a refusal would be asserting a durable record that does not exist.

#### The reviewer stays separate

A reviewer runs only through PR 3's review path, under the pinned default-deny `mpm-reviewer` definition, as an ordinary child process of the configured agent framework. Tool permissions come from that definition and the framework's configuration; MPM provides no operating-system sandbox. Both the configured model and the session's own reported model are checked. The removed containment's credentials (`MPM_OPENCODE_REVIEWER_KEY`, the sidecar key) are no longer read, and an environment that still sets them is refused with a migration diagnostic. For a dispatcher-driven review, the host records the reviewer's evidence columns and its assistant-authored terminal `VERDICT: APPROVED` / `VERDICT: CHANGES REQUESTED` in one fenced transaction; the transcript file is an on-disk artifact retained for diagnosis. The separate `mpm assignment record-review` verb accepts a caller-supplied verdict and is not this transcription path. It never inherits the worker's context, workspace, model or agent definition, and the dispatcher's configuration refuses to name any definition but the pinned two, because the runtime's allow-list is pinned to them and a refusal that creates no attempt never trips the dispatch-attempt cap. That pin is also what proves the reviewer cannot be the worker: a configuration that named the same definition for both would name neither of them, so it is refused by the pin.

The reviewer's **model** is its own, and it has to be: an implementer and an independent reviewer should not be the same agent, and a different model is part of that independence. Both name ordinary provider/model identifiers read by the agent framework from the operator's configuration; MPM holds no provider credential. Four facts stay apart: the **runtime's** outcome, the review **evidence** the host captured, the review **verdict** transcribed from the reviewer's own terminal text under the reviewer's fence, and the **operator's** approval. The host records the first three and never the last.

#### One runtime per assignment, per pass

The factory builds **one runtime per assignment for the life of the pass**, and asking again returns the same one, so the recovery pass and the dispatch path agree about the assignment's state directory and the reviewer's snapshot.

#### The report is a value with a closed vocabulary

One pass returns a report — no live runtime, no open session — with counts (`dispatched`, `completed`, `failed`, `refused`, `deferred`, `ambiguous`) and a per-assignment reason drawn from a **closed set**: `dispatch_disabled`, `no_eligible_assignment`, `budget_exhausted`, `lease_held`, `lease_insufficient`, `stale_epoch`, `session_still_running`, `runtime_unavailable`, `ambiguous_execution`, `reviewer_unavailable`, `recovery_required`, `operator_gate_pending`, `dispatched`, `completed`, `refused`, `deferred`, `failed`. Every attempt counts against the run's concurrency whatever its outcome was: a dispatch that failed still spent a claim and a session. Nothing in the report carries a credential, a prompt or a transcript.

The counts mean what they say, and each one is a fact about the run:

| Count | Means |
|---|---|
| `dispatched` | the work was handed to the adapter by this pass |
| `completed` | the assignment reached its terminal state |
| `failed` | the attempt failed |
| `refused` | a rule said no, and it will not be tried again without the operator changing something |
| `deferred` | nothing was launched, and the work will be considered again |
| `ambiguous` | the runtime's outcome could not be determined |

`deferred` and `refused` are the two the operator acts on differently, so they are kept apart: a **live lease**, a **moved epoch** and a **session that may still be working** are WAITS, and a **spent budget** or an **unavailable runtime** are not. The status command says the same thing about the same state by listing it as blocked rather than pending.

The mapping is **one function**, used by the dispatch path, the preflight and the recovery path alike, so the same reason cannot count one way in one pass and another way in the next — the same live lease would otherwise be a refusal in one pass and a deferral in the next. It is also **total** over the assignment-level reasons: every one of them reaches at least one counter, because an outcome that no counter reflects is a fact the operator cannot see. The two run-level reasons — the dispatcher being off, and nothing being eligible — are not assignments and are not counted.

A **failed** attempt is a dispatch that did not complete — the work reached the adapter and failed there — so it is counted as `dispatched` and `failed`, and not as `refused`: nothing refused it. A **recovered** completion is counted as `completed` and not as `dispatched`, because the run that recovered it did not launch it: it only recorded what the runtime had already said. So `completed` can exceed `dispatched` in a run that only recovered. A recovered **failure** is counted as `failed` too — an outcome that no counter reflects is a fact the operator cannot see.

`lease_held` and `lease_insufficient` are different facts and are not folded together: the first says a **live lease blocks the claim**, whoever holds it — and the detail names the holder and the expiry — and the second says the lease the dispatcher holds is too short to record the result.

The selection is deterministic — `(created_at, id)` — so two dispatchers that see the same rows consider them in the same order, and a report is reproducible.

#### What the dispatcher does not do

It does not publish evidence anywhere (that is PR 5), merge, deploy or approve anything, create a root or a project, run a pilot, add a credential manager or a model router, replace OpenCode, or run a loop of its own. The design of record is `docs/dev/continuity-001-dispatcher.md`.

### 6.17 The engineering evidence and the read-only `check` (Continuity 001, PR 5)

PR 4 shipped the decision of *which* assignment runs next. What it did not ship is a way for **another session, a reviewer or an operator** to find that work and to check it — and the only way to find it, until now, was a pasted handover.

PR 5 ships that gap: a **versioned, machine-readable evidence record** of engineering work, **published to a location an independent reader can reach**, and a **read-only `check`** that reads the published evidence and verifies it against GitHub before anybody believes it.

MPM coordinates. GitHub is the externally inspectable engineering record. **Neither system may invent approval, review completion or successful execution**, and the whole design of this section is that neither can.

#### The four things that are not interchangeable

The evidence contract keeps four facts apart, because conflating them is how a queue becomes a fiction:

| fact | what it is | what it is not |
|---|---|---|
| a runtime reported success | the adapter's own report of an attempt | task completion |
| captured findings | bytes the HOST captured over what a reviewer produced | a review verdict |
| a review verdict | the reviewer's terminal text, transcribed by the host under the reviewer's fence | operator approval |
| an operator approval | a recorded decision with an action, a revision and an evidence pointer | a merge |

Each lives in its own field, and each carries a **provenance category**: `observed` (a fact about the outside world, checked against GitHub), `recorded` (a claim the assignment store makes about itself), or `decision` (somebody's verdict or somebody's approval). The categories are published **with** the record, so a reader never has to know this section's rules to know what it is reading.

**Unknown values are explicit.** An unknown SHA is the string `unknown` — never the current branch head, never an empty field a reader might mistake for a fact. A record that says `unknown` is telling the truth about a gap; a record that says the head instead is telling a lie about a review.

#### The published layout

The evidence lives on a branch of the repository it describes (`evidence` by default), so a reader needs nothing but a URL and a network:

```
index.json                 the MUTABLE pointer at the current snapshot
records/<id>.json          one IMMUTABLE evidence record
records/<id>.md            the same record, human-readable
summaries/queue.md         the engineering queue, human-readable
```

A record is named by the **digest of its own bytes**, so the same evidence always lands on the same file and a republication is invisible rather than noisy; a reader can download a record, hash it, and compare the hash with the name the index gave it. The **index** is the one mutable file: it names the current snapshot and says when it was published.

**The format is versioned, and the version covers the DERIVATIONS.** The queue's filing and the human renderings are rules of this contract, derived from the record — so a change to either changes what a reader must accept, and the version changes with it. A reader **refuses** an index whose version it does not understand, rather than checking its bytes against rules that version never used: an older publication is not a forgery, and the only compatibility signal must not stay silent.

**Nothing in the published content contains the SHA of the content that contains it.** The index names the records by their digests and the records do not name the index, so every digest a reader is given is one the reader can check.

The index also names the **human-readable artefacts** — every `records/<id>.md` and the queue summary — with their digests, so a reader can check the Markdown a person reads as exactly as they can check the record a machine reads. **`check` checks the digest the index published, and it re-renders the artefact where it can.** A record's page is re-rendered from the record it belongs to; the queue summary is re-rendered from the record set and the publication's own metadata when the records and the snapshot are established. A digest nobody checks is a claim, and an artefact that matches a forged index digest but is not the record's rendering would otherwise be invisible to a reader who trusted it. When the re-render **cannot** be computed — a record the check could not establish, or a summary whose snapshot is not the records' digest — the artefact is **not verified**: the report still checks its published digest and says the rendering could not be established. The layout is **exhaustive**: a rendering is the queue summary or a listed record's page, and nothing else. An artefact outside the layout has no record it could be the rendering of, so an index that named an extra page would be refused, not believed. A record is **established** when it decodes and its bytes hash to its identifier; a record the check could not establish is one whose bytes are not the ones the index names, or whose bytes are not a record at all. The page of an unestablished record is still **required**: the index must name it, its published digest is checked when it does, and it is **not verified** — there is nothing to re-render it from. A page the index does not name is reported as missing.

A publication that holds only **part** of the work **says so**: the index carries `truncated`, `scanned` and `scan_limit`. A reader that took a partial queue for the whole one would be misled, and a silent truncation is worse than a visible one. The flag means what it says: the publication reads one row past its bound, so it knows whether anything was actually dropped — a scan that merely *reached* the bound has truncated nothing. The bound sits **below** the store's own listing limit, because a store clamps every listing and a bound at the clamp could never see the row past it; the flag is decided while that row is still in hand. The flag reaches the **reader**, not only a machine file: `mpm check` prints a `partial` line, its JSON carries the three fields, and the queue summary says the publication holds part of the work.

Publication is **deterministic** for identical input evidence, apart from the publication timestamp, which is recorded as metadata in the index and never inside a record.

#### What is published, and what is not

The publisher publishes the assignment store's **claims** and GitHub's **observed facts**, and it never publishes a review nobody recorded or an approval nobody gave. Where the evidence is missing, the record says so.

A **reviewer finding captured from a real host session** may be published as host-captured evidence. It is **not** a GitHub review unless such a review actually exists, and the record keeps the two apart: the captured findings are a digest and a pointer, and a verdict is a separate field.

A **manifest supplied by an agent** cannot become authoritative because the agent wrote it: the publisher reads the assignment store and GitHub, and it verifies the digest of any host-captured evidence before publishing it.

A **captured digest is a claim**, and the publisher **checks it against the bytes** before it publishes either. The record says which of four things was found: `verified` (the bytes are there and they hash to the digest), `unverifiable` (the bytes are somewhere the publisher cannot read), `contradicted` (the bytes are there and they do **not** hash to the digest) or `none` (no digest was recorded, or nothing was captured yet). The status is published **with** the digest, so a reader can tell a checked digest from an unchecked one without looking anywhere else.

**A digest the publisher did not establish is published as the explicit unknown.** An `unverifiable` digest is an unchecked claim and a `contradicted` one is a refuted claim; publishing either would publish a claim the publisher cannot stand behind, inside the content-addressed bytes. So both become `unknown`, and the **status** says which of them happened.

Every captured digest is checked, whether or not a reviewer has recorded a verdict yet: a review in flight has findings whose digest was checked, and the record says so.

The **observed side is screened like the claims**. A pull request's title, a review's body and a workflow's or job's name are written by other people, and the substrate never saw them — so they go through the same redactor as the store's own text, and a withheld one becomes `unknown` with the **field named** and never its content. A record that somehow carries a credential in an observed field is **refused**, not published.

No **raw prompt, chat transcript, API key, environment dump, private filesystem path or unredacted runtime log** is published. The record has no field that carries model output at all — a review's findings are published as a digest and a pointer — and every string it does carry is screened for credentials, private paths, **absolute paths on the publishing machine** and transcript-shaped text before the record is hashed.

The **evidence pointer is screened like every other string**. The store records the capture where the host wrote it, which is an absolute path on the publishing machine: publishing it would put the operator's disk layout inside the content-addressed bytes, and it would make the checker fetch a path the record chose. So the pointer is withheld (`unknown`) while the digest and the capture status still say what the publisher established. A reader is not told the record **failed**: the publisher checked the digest against bytes it could read, so the check reports that the capture cannot be checked by anybody, and says what the publisher established.

#### The queue's own vocabulary

The published records are filed into the queue's sections, and the filing is **derived** from each record's own fields by one function, so the human report and the machine report cannot disagree about where a task sits.

| disposition | what it means |
|---|---|
| `active` | the work is in flight |
| `awaiting_review` | the work is finished and no reviewer has recorded a verdict |
| `awaiting_ci` | the work is finished and its CI is not green — or is not known |
| `awaiting_operator` | the work is waiting for a person |
| `blocked` | the work was cancelled, or a reviewer asked for changes |
| `ambiguous` | the outcome could not be determined — an unknown state, or a review of another revision |
| `completed` | the work finished, its CI is green and nothing is pending |

A finished task with **no verdict** is `awaiting_review`, not `awaiting_ci`: filing it under CI would tell an operator the queue is waiting on the wrong thing, and the reviewer would never be dispatched. A task in a state the publisher does not know is `ambiguous`, because a record that claimed a place for it would be inventing one.

A **reviewer's own record is filed by the review**: the rules above are the subject's rules, and a finished review is done work. The verdict it reached belongs to the subject it judged, and the subject's own record carries that verdict.

#### The read-only `check`

`mpm check` reports the latest engineering queue and verifies it:

```
MPM · Check

⚠  evidence   flowbyte-com/mpm @ evidence
   snapshot   sha256:…
   published  2026-11-22T09:00:00Z
   records    4 published · 4 missing

completed · 4
   ○  pr-262  implementer  completed
      https://github.com/flowbyte-com/mpm/pull/262 · head bb1bf630…
      ○ review_evidence: the review's bytes are not published, so the digest cannot be checked
```

The mark beside `evidence` is the report's `verified` flag: **⚠ when the corpus is not fully verified**, and ✓ only when every record in the whole corpus verified. An empty publication is not a verified one.

It reports the **active** assignments, the work **awaiting independent review**, the work **awaiting CI**, the work **awaiting the operator**, the **blocked or ambiguous** assignments, the **recently completed** work, and the **stale or contradictory** evidence — and `--json` emits the same records in machine form.

The report's `verified` flag covers the **whole published corpus**, not the filtered view: a reader who filtered to one project must not be told "verified" while another project's records are stale. The report says how many records the publication holds (`record_count`) and how many it **shows** (`shown_count` — the filtered view plus any record a filter may not hide), so a filtered view can never be mistaken for the whole thing. The states the report prints are the **shown** records' states, so the numbers on the line add up: the publication's count, the shown count, and the states of what is shown. When the filter excludes records that did not verify, the report says how many (`unverified_outside`): a ⚠ must not arrive without a reason. An index that contradicts its own source is reported as `index_detail`.

**A filter narrows what a reader looks at; it may not hide what the reader needs to know.** A record whose bytes do not hash to the identifier the index gave it is always reported, whatever the filters say — a reader who filtered it away would never learn that the evidence was tampered with. So is a record whose evidence is stale or contradicted: it is the cause of the report's ⚠, and hiding it would leave the warning without a reason. A filter that matches no records says so, and does not claim the queue is empty — and a broken artefact is still reported on that path, because it is a cause of the ⚠ too.

The flag is **strict**, and a corpus that cannot be fully verified says so. Two honest reasons a corpus is not verified: the review's bytes are not published, so the digest cannot be checked by anybody; and a store publication includes the **reviewer's own rows**, which name no pull request and therefore have nothing to check against GitHub. Neither is a failure of the publication — they are the state of the world, and the flag reports it rather than hiding it.

Three properties matter more than the shape:

- **It works without the operator's local MPM database.** The queue comes from the published evidence and from GitHub, so a fresh reviewer on a machine that has never had MPM installed can run it. It needs no publication credential either: a public repository is readable without one.
- **It is strictly read-only.** It writes nothing to the substrate, nothing to GitHub, and it starts nothing.
- **It does not report stale information as current.** If the published index cannot be retrieved or verified, the command reports that condition and exits **non-zero**. It never falls back to a local copy and calls it current. The exit status agrees with the report's own verdict: `0` exactly when the whole corpus verified, `1` otherwise — and the report is printed when the corpus was read; when it could not be read, the error is printed. A record whose bytes do not hash to the identifier the index gave it is reported as a record, a record whose bytes are not a record is reported as a record too, and an index whose record identifiers are not digests is refused before any path is built from them.

**The reader runs the publisher's own gates.** A record that is published but wrong is worse than a missing one, because it is believed — so `check` applies the same validity and redaction gates the publisher applies before it publishes (`Validate`, `AssertPublishable`), and it re-derives the queue's filing from the record's own fields: a record that files itself where its fields do not put it is **failed**, and the queue **files it where its fields put it** rather than under its claim. The human artefacts are re-rendered **from the records** and compared with what the index names, so the Markdown a person reads is bound to the record a machine verified rather than to the mutable pointer — and when the summary and the index's snapshot or truncation fields disagree, the report names that disagreement rather than blaming the artefact. The index's **entry fields** (root, task, pull request, disposition, title) must agree with the record they name, and its **`snapshot_id`** is recomputed from the records it lists: an index that lists one record or one artefact twice, lists **two records for one assignment**, names a snapshot the records do not hash to, or contradicts its own records, is not a verified corpus. When a record could not be established, the snapshot cannot be bound to the corpus: the report says so rather than checking the established subset's digest against the whole corpus's identifier. The index must also name the **source** it was published to (`repository`, `branch`): an index that omits it, or names another, is reported as a contradiction (`index_detail`) rather than verified.

The filters are the project's own dimensions — `--repo`, `--branch`, `--project`, `--role`, `--disposition` — and there is no dashboard.

#### The verification, against GitHub and not against the manifest

A published manifest is an **index of evidence**, not proof that its claims are still true. `check` therefore checks every material external assertion against GitHub itself: that the pull request exists and belongs to the expected repository, that its actual head equals the recorded head, that the reviewed SHA matches the intended revision, that each cited workflow run exists and belongs to the recorded commit, that a run is not described as passed while a required job is failed, pending or missing, that a merged pull request is distinguished from an open draft, and that a review or an operator decision is not invented by a missing source record.

The decision checks are **falsifiable**: a verdict for a revision the pull request has moved past is **stale**, not verified; an approval to merge a pull request that is not merged is **failed**, not verified; and each check's detail says explicitly what was not established.

The verifier looks for the review's bytes **in the repository the reader was told, on the branch the reader was told** — the evidence lives where the publication put it, and neither is the record's to name: a record names the repository the *work* is visible in, which is not necessarily where the evidence was published. And it fetches only **safe relative paths inside the evidence repository**. A published pointer is data, not a command. There is **no fallback** to the record's own repository: a record is data too, so a verifier that was not told where the evidence lives reports that the check could not be made rather than reading from wherever the record points.

Each check ends in one of five states: `verified`, `stale` (the record was true and the world has moved on), `failed` (GitHub says something else), `missing` (the thing could not be found) and `unverified` (GitHub could not be asked). **A network failure is never a successful verification**, and an unverified record is never presented as a verified one.

So if the head advances after a review, `check` shows the review as **stale for the new head**.

#### The publication authority

Publication is a **controlled evidence operation**, not another way for an agent to gain a privilege.

- The repository and the branch come from the **operator's configuration file** (`~/.mpm/evidence.json`). A missing configuration is an error, never a default: a publisher that invented a target would publish the evidence somewhere nobody chose. A **dry run** may be pointed at a target explicitly (`--repo`, `--branch`), because a rehearsal that needs a configuration file to exist cannot be run anywhere else — and a rehearsal writes nothing. A write always uses the configured target.
- The **write** goes through the operator's own `gh`, so the credential never enters MPM, never enters a record, and never reaches a contained worker or Charlie's isolated reviewer.
- The publication path is **explicit and has a dry run**: `mpm engineering publish --dry-run` builds the publication and writes nothing. It is the same plan, not a second rendering that might differ.
- No model-facing payload may select the repository, supply an operator approval, or replace independently captured reviewer evidence. There is no agent-facing action for publication at all: the operator's shell is the door.
- The read-only `check` path needs **no publication credentials** and works with read-only GitHub access.

#### The first corpus

The first published corpus is **Continuity 001's own work**: pull requests #259, #260, #261 and #262, reconstructed from the GitHub record, because that work predates the assignment store's use of it. The corpus is a **fixture** — a versioned set of claims — and the publisher reads the **observed facts** from GitHub at publication time, exactly as it does for the store's claims.

The reviews of those four pull requests happened in contained sessions whose findings were never published durably, so the corpus records them as **reported** reviews with **no digest**, and `check` says the evidence cannot be checked. That is the honest state, and the corpus is not a place where a missing digest becomes an approval.

A reported verdict carries **its own vocabulary** — `reported_approved` and `reported_changes_requested` — and never the service's `passed` and `changes_requested`. A reader can therefore tell a claim from a record without reading anything else, which is the whole point of keeping the two apart.

---

### 6.18 Pigeonholes (durable, project-scoped addressed correspondence)

A **pigeonhole message** is durable correspondence addressed to a stable
label inside one project. It is **not** an assignment: no operation here
creates or transitions `agent_tasks`, claims a lease, creates an attempt,
approves a merge, launches a runtime or triggers execution. MPM stores and
routes correspondence; agent frameworks execute tasks.

The stable address is `(project_id, address)`: an exact `cpj-` project id
plus a caller-supplied 1–64-byte label. It is independent of session,
process, framework, model and provider. It is a label in the existing
single-operator trust domain, not authenticated identity, and read/ack
require the caller-supplied address to equal the message recipient.

Storage is one local-only table, `pigeonhole_messages`, created by the
`pigeonholes_v1` migration. `body` is at most 65,536 bytes; a body or an
opaque `reference` is required; `reference` is never fetched or resolved.
Messages are retained indefinitely: ack is not deletion and there is no
TTL, content update or per-message delete. A composite
`(reply_to, project_id)` foreign key makes a cross-project reply a
storage refusal.

The `pigeonholes_history_v1` migration is **index-only**: it adds
`idx_pigeonhole_sent` (`project_id, sender, created_at, id`) and the
partial `idx_pigeonhole_acknowledged` (`project_id, recipient,
created_at, id` where `acknowledged_at IS NOT NULL`), and no table or
column. Sent, acknowledged and conversation views are projections of the
existing rows, not copies.

#### Correspondence history and conversation traversal

Four query-only operations extend the six lifecycle verbs:

- `sent` lists a sender's correspondence newest first, with the
  recipient's read/ack attribution and no body or reference. Delivery is
  the commit (`created_at`); there is no separate delivery state.
- `history` lists acknowledged incoming correspondence newest first. It
  includes acknowledged-without-read rows (`read_at: null`) and is
  disjoint from the default outstanding `check` by acknowledgement state.
- `show` returns one full message **to its sender only** and never
  records a read. A recipient must use `read`.
- `conversation` returns a flat, chronological page of the thread rooted
  at the focus's discovered root. Envelopes only: no body, no reference.
  Rows carry `reply_to` and `depth`; branches are parent links.

Traversal follows the stored immediate-parent `reply_to` edge. Every
traversed row must belong to the focus's project and must reverse its
immediate parent's sender and recipient (the Reply contract); self-
addressed correspondence reverses to itself. A cycle, missing parent,
cross-project parent or participant violation is
`pigeonhole_malformed_history` and the page is refused rather than
partially exposed. More than 128 ancestors is
`pigeonhole_history_too_deep`.

Three bounds are independent and are not conflated: `truncated` means the
page was cut by `limit`; `depth_limited` means traversal stopped at 128
levels; more than 10,000 traversed nodes is `pigeonhole_history_too_large`.
The node budget limits expansion (the child query is bounded by the
remaining budget), so a wide thread is refused rather than silently
truncated. Root discovery, validation and page construction share one
read-only snapshot.

Lists are newest first (`created_at DESC, id DESC`); a conversation is
chronological (`created_at ASC, id ASC`). The id is the stable tie-breaker,
so equal-second timestamps or a clock change may place a parent after its
child; `root_id` is authoritative and page one is not guaranteed to start
with the root row. `sent`, `history` and `conversation` cursors remain the
operation-scoped base64url `<kind>:<created_at>:<id>` positions, not
authenticated tokens and not frozen snapshots. The newest-first `check`
cursor is versioned: base64url `check:v2:<created_at>:<id>`, an opaque
position of at most 66 bytes (inside the gateway's 128-byte opaque-cursor
bound). A legacy unversioned `check` cursor — base64url
`<created_at>:<id>`, issued by the pre-upgrade ascending backend or an
unversioned descending build — is rejected fail-closed with
`pigeonhole_invalid` and guidance to discard it and restart from a fresh
`check` without a cursor; it is never reinterpreted as a descending
position. A cursor issued by another operation remains invalid for `check`
and vice versa.

A `check` walk in progress across an upgrade must restart from a fresh
`check` without a cursor. A gateway/backend pinned to an older mpm release
continues to serve its old ascending `check` and legacy unversioned cursors
until separately deployed; source changes alone do not update a pinned
gateway. The original `check` JSON fields (`project_id`, `address`,
`messages`, `count`, `next_cursor`, `truncated`) stay wire-compatible with
the additive `state`/`counts`, but callers must not carry an old backend's
cursor into an upgraded backend or assume newest-first ordering from an
unmodified pinned backend.

`check` pagination is a newest-first keyset walk. Its cursor names the last
row already returned, and continuation returns only rows strictly lower in
the `(created_at DESC, id DESC)` order (older `created_at`, or equal
`created_at` with a lower id). A page walk therefore never repeats a row
and never silently omits an older eligible row. A message committed
concurrently after a page was read whose key sorts before the cursor is not
retroactively inserted into that walk; a fresh `check` discovers it. A
concurrent message whose key sorts after the cursor may appear on a later
page. Equal timestamps are ordered deterministically by id DESC. When the
eligible set ends exactly on the page limit the final page is full,
`truncated: false` and `next_cursor` is empty; presenting a cursor at the
last row after exhaustion returns an empty, untruncated page.

`sent` and `history` refuse an unknown project with `pigeonhole_not_found`
instead of reporting an empty history. A withdrawn project remains readable
with `project_live: false`; new `send` and `reply` stay refused. `check`
refuses an unknown project with `pigeonhole_not_found` and a withdrawn
project with `pigeonhole_withdrawn`, so a stale project id is never reported
as an empty inbox; an existing live project with no correspondence remains
a successful empty page.

Lifecycle is explicit and non-consuming: `send` commits a message to the
recipient's inbox; `check` lists outstanding envelopes newest first
(`created_at DESC, id DESC`) by default (unacknowledged, i.e.
`acknowledged_at IS NULL`) and never marks read; `read` records first-read
attribution once; `ack` records explicit receipt once; `reply` creates a
new correlated message from the original recipient to the original
sender. Reading does not acknowledge, acknowledging does not accept an
assignment, and replying does not read or acknowledge the original.

`check` accepts an explicit `state` and optional filters. An empty state is
`outstanding` (accepted alias `unacked`, the unacknowledged view);
`unread` is the explicit `read_at IS NULL` view; and the four exact read/ack
combinations are selectable as `unread_unacknowledged`,
`read_unacknowledged`, `unread_acknowledged` and `read_acknowledged`. Every
response carries the canonical `state` plus whole-mailbox `counts` for the
exact `(project_id, address)`: `total`, `new_mail` (same value as
`unread_unacknowledged`), `outstanding` (`new_mail + read_unacknowledged`),
`unread` (`new_mail + unread_acknowledged`), and all four combination counts
(`unread_unacknowledged`, `read_unacknowledged`, `unread_acknowledged`,
`read_acknowledged`). Counts describe the whole mailbox and ignore state,
filters, cursor and limit; they are not page counts. Filters are `sender`
exact, `subject` ASCII case-insensitive substring (literal `%` and `_` are
escaped), `reference` exact, and `since` an inclusive `created_at` lower
bound in unix seconds. No subject/reference-based threading is inferred;
thread membership remains the explicit `reply_to` traversal. Thread
filtering, split wake counts and operator deletion/retention are
deliberately outside this slice; explicit operator batch acknowledgement is
specified below.

`peek` returns one message's metadata plus a bounded, UTF-8-safe
`body_preview` without changing any state. It requires the exact `project_id`
and a `message_id` visible to `address` (the sender or recipient in that
project); wrong project or address is `pigeonhole_not_found`, never a
partial response. The preview defaults to 1024 bytes, clamps above 8192
bytes, and reports `body_bytes` (full stored body), `preview_bytes` and
`body_truncated`. Peek never marks read, acknowledges, consumes a handoff or
creates a wake; ordinary `read` and `ack` remain explicit and separate.
`read` is not completion or acknowledgement; acknowledge according to the
ICP-001 lifecycle after appropriate disposition, never infer completion from a
read flag, and never clear a backlog for its own sake. An explicit `ack` may
carry `project_id` to require the exact message belongs to that project as
well as the recipient address; malformed or mismatched scope is refused as
not_found/invalid and never silently acknowledged. The MCP check handler
bounds its serialized response below the MCP output-policy spill threshold,
trimming pages with `next_cursor` continuation rather than spilling.

The CLI `ack` verb also provides the operator cleanup path for explicitly
selected completed correspondence. Repeating `--id` selects 1–100 exact
message ids in one exact `--project`/`--address` mailbox; `--dry-run`
previews that same selection without mutating. The exact project and address
are mandatory for preview or more than one id: no implicit current project,
no prefix/name matching and no filter- or read-state-based selection.
Duplicate ids collapse in first-seen order (`duplicates_removed`). The
preview is read-only and returns the exact scope, each selected message's
current metadata and status (`would_acknowledge` or
`already_acknowledged`), whole-mailbox `counts_before`, the projected
`counts_after`, and selected/would/newly/already counts. Apply is atomic and
read-back verified: any malformed, nonexistent, cross-project or
wrong-recipient id refuses the entire selection as
`pigeonhole_invalid`/`pigeonhole_not_found` and changes nothing.
Already-acknowledged items are idempotent successes with their original
timestamp preserved, and repeating the applied selection reports
`already_acknowledged` for every item. Unselected unread/outstanding mail is
preserved by default. Batch acknowledgement never deletes rows, changes
`reply_to`/thread edges, or touches another mailbox, and is CLI-only (the
`mpm_pigeonhole` MCP tool and gateway keep single-id `ack`). A single-id CLI
acknowledgement keeps its existing wire shape and optional `--project`
scope. `--dry-run` is accepted only by the `ack` verb; every other pigeonhole
verb refuses it (`pigeonhole_invalid`) before any write or read-side
attribution.

`send` and `reply` are idempotent per `(project_id, sender,
idempotency_key)`. An identical retry returns the existing durable
receipt with `duplicate: true`; a conflicting retry is refused with
`pigeonhole_conflict`. Committed receipts remain recoverable after the
project is withdrawn; **new** messages and replies are refused
(`pigeonhole_withdrawn`). The project-liveness predicate is part of the
insert statement, so a concurrent withdrawal cannot be raced into a new
row.

Surfaces: `mpm pigeonhole
send|check|read|ack|reply|address|sent|history|show|conversation|peek` and
the read-only-shape `mpm_pigeonhole` MCP tool with the same eleven actions.
Both call one service; the operator batch acknowledgement/preview flags on
the CLI `ack` verb are CLI-only and are not MCP or gateway actions. `check` keeps the original gateway-compatible JSON
fields (`project_id`, `address`, `messages`, `count`, `next_cursor`,
`truncated`) alongside the additive `state` and `counts`. The human empty
inbox prints exactly `GTFO`; JSON and MCP return an empty typed `messages`
array and never that literal. The
new views are not inboxes: they print explicit prose instead of the
sentinel. `mpm pigeonhole check` is the authoritative outstanding-inbox
path. The existing `mpm check` engineering-queue command is a different
command and is unchanged.

`read_wake_context` accepts the optional pair `pigeonhole_project_id` and
`pigeonhole_address` (both or neither). When supplied, the payload's
always-present `pigeonholes` field carries `checked: true`, the
outstanding count and at most three newest outstanding envelopes (id,
sender, subject, created_at, reply_to) — **no body and no reference**. It
never marks read or ack and never creates a wake. Without the pair the
field is present with `checked: false` and an empty `messages` array,
distinguishing "not checked" from "checked, none found". The hint is shed first if the 32 KB
wake-context budget is exceeded.

Durability is the existing database policy: WAL with
`PRAGMA synchronous=NORMAL` preserves committed state across process and
session crashes, but recent commits can be lost on host power loss. This
slice does not change the global durability policy. `mpm backup` /
`restore-db` carry the table as a normal passthrough table (no triggers);
an older dump restores and the migration adds the table on the next open.

### 6.19 Agent Orientation (persistent, framework-neutral)

An **agent orientation** records where a logical agent is pointed: the
project it belongs to and the project-scoped pigeonhole address it uses
there. A logical agent is independent of its MPM session, its native
framework session, its model, its provider, its credentials and its
current execution attempt. Orientation is **correspondence orientation,
not permission**: resolving it grants no assignment, no lease, no claim,
no attempt, no merge and no execution.

Storage is one local-only table, `agent_orientations`, created by the
`agent_orientation_v1` migration: `(agent_id, project_id)` is the primary
key, `address` is the project-scoped label, `is_current` is the explicit
current-project flag, and `withdrawn_at`/`withdrawn_by` are the soft
withdrawal. The project column is a foreign key to `projects`. The table
is not in `BaseTables`, so it is never broadcast into the shared schema,
and it is in `CanonicalMPMSchema`, so a legitimate backup dump declaring
it restores.

**Address continuity is a deliberate safeguard.** The project/address pair
is unique over **retained** rows, not only live ones, so a revoked
relationship keeps its address and another logical agent cannot acquire a
mailbox that already holds the first agent's historical correspondence. A
revoked relationship can be reactivated with its original address. Explicit
mailbox transfer, aliasing and address renaming are not supported: they
would need a different ownership model, and silently allowing them would
redirect history.

Configuration is operator-only and reuses the `assignment.OperatorAuthority`
boundary. That boundary is **not authentication** — MPM runs in a
single-operator trust domain, so an agent running as the operator's own uid
can reach the operator verbs through the operator's binaries. What the
boundary does is make the operator path explicit in the call and keep the
agent-facing surface structurally unable to choose it. An identical
configuration retry succeeds and changes nothing; omitting the current flag
never clears an existing current selection; a current switch is atomic;
revocation is soft and idempotent.

Resolution is one canonical read-only resolver. Its inputs are explicit:
the logical agent label, an optional exact project id, an optional address
assertion and an optional session assertion. Precedence is explicit
argument, then launch environment (`MPM_AGENT_ID`, `MPM_AGENT_PROJECT`,
`MPM_AGENT_ADDRESS`), then absent; an explicitly empty value is an invalid
input rather than an absent one. Orientation is never inferred from
natural-language instructions, provider or model, credentials, recent
correspondence, recent assignments, the working directory, the git remote,
the default `mpm_cli` attribution, or a host lifecycle project id.

Agent-label matching is exact-first and deterministic. When an exact
registered label exists, it wins. When no exact label exists, a
case-insensitive match is accepted only if it identifies exactly one
registered agent label; the resolution then returns that canonical
registered `agent_id` (so normal capitalisation such as `Charlie` for
registered `charlie` works safely). Several case-distinct matches refuse
`ambiguous_agent` rather than merging or guessing; unknown labels refuse
`unknown_agent`, and unbound workspaces fail closed. Labels are never
trimmed or otherwise rewritten, and no second identity registry exists.
Addresses remain strictly case-sensitive.

Selection is deterministic: an explicit project, else the configured
current selection, else the single selectable live-project orientation,
else a typed refusal. A non-revoked orientation may reference a withdrawn
project, and a withdrawn project is a refusal — **never** a reason to
select another one. The typed outcomes are `ok`,
`missing_agent_context`, `invalid_agent_context`, `unknown_agent`,
`ambiguous_agent`, `missing_project_context`, `ambiguous_project`,
`unknown_project`, `withdrawn_project`, `conflicting_configuration`,
`stale_session_binding`, `invalid_project_context`,
`invalid_address_context`, `invalid_session_context`,
`invalid_project_dir`, `unbound_workspace`, `ambiguous_binding` and
`conflicting_binding` (the last four belong to the workspace-aware path
of §6.20). A refusal carries no project, no address and no retrieval
instruction.

The session id is an **assertion**, never an identity selector: it is
compared with the read-only `CurrentMPMSessionID()` and a mismatch is
`stale_session_binding`. Resolution never allocates, rotates or persists a
session.

Surfaces: `mpm orientation configure|list|revoke|resolve` and the
read-only-shape `mpm_orientation` MCP tool with its single `resolve`
action. Both call the same resolver and return the same object. The
orientation surface has no `GTFO` sentinel — that convention belongs to
`mpm pigeonhole check` only, and a refusal must not look like an empty
mailbox.

`read_wake_context` carries the always-present typed `orientation` field.
Its status distinguishes missing context, a successful resolution, a typed
refusal, an operational failure and a budget-induced omission. The
existing `pigeonholes` field contract is unchanged, and the compact
projection does not carry orientation. Orientation is the first shed tier
of the 32 KB wake budget, because it is entirely recoverable through the
resolver; a shed field says so and names the recovery path. Orientation
introduces no new handoff consumption.

The full wake payload (`read_wake_context` JSON and prose) also carries the
always-present typed `activation` field for truthful scheduler-launch
identity correlation (issue #317). Its `status` is `matched`, `none`,
`unverified` or `ambiguous`. It is derived only by matching the host
adapter-supplied `MPM_PROVENANCE_FRAMEWORK_SESSION_ID` against exact
scheduler-owned `activation_attempts` rows (owner `mpm-scheduler`, matching
request/project/target/epoch) and returns a bounded list of exact
`receipt`, `message_id`, `attempt_id`, `owner`, `epoch`, `request_state` and
`attempt_state` pairs. A manual session with a different host identity sees
`none`; a missing host identity is `unverified`; conflicting rows or a
foreign owner are `ambiguous` with an empty request list. The same
correlation is rendered in the system-prompt prose as an explicit
`**Activation:**` line (`scheduler-launched by mpm-scheduler` with the exact
receipt/attempt/epoch data, `none`, `unverified` or `ambiguous`). Correlation
is never sourced from caller-supplied receipt/message/session ids, self-
assertion or wrapper fields, never lets a manual session impersonate a
scheduler receipt, and grants no authority beyond the active commission.
Matched launch correlation also does not prove commissioned work completed:
the native session outcome is the process-level result, and durable agent
report/review evidence remains separate. The compact projection does not
carry the activation block.

The wake payload also carries two always-present, non-nil arrays:

- `active_directives` — the active directive set (scope-filtered by the
  framework) in headline form: `{id, headline}` rows, bounded per headline.
  The system-prompt projection states that headlines are discovery, not full
  instruction text, and instructs the agent to read the active directives in
  full before substantive work via `mpm_context` action `read_directives`
  (skipping a redundant read only when the full current text was already
  delivered this session). Headlines are independent of the Recent Memories
  window, so a crowded memory stream cannot hide the active directive set.
- `read_failures` — one `{read, detail}` row for each non-fatal wake-context
  read that failed during the gather (`orientation`, `handoff`,
  `active_directives`, `overdue_wakes`, `epistemic_pressure`, etc.). The
  system-prompt projection renders a `Read Failures` section whenever the
  array is non-empty; a healthy gather emits an explicit empty array.

In the system-prompt projection, orientation refusals render as explicit
`REFUSED <status> — <reason>` (and operational failures as `FAILED
resolution_failed — <reason>`) rather than an ambiguous `<none>`, so all
five elements of the host-native delivery contract can be verified from the
injected block itself: orientation (or a typed refusal with reason), the
latest unread handoff with commitments and open questions, any overdue
wakes, active directive headlines with the fetch-full-text instruction, and
the per-read failure report. A missing launch label still truthfully
produces `missing_agent_context`; identity is never invented from the
prompt, the working directory or host metadata. The explicit fallback
resolves the operator-provided label against the registered workspace with
`mpm orientation resolve --agent <name> --project-dir . --json` and uses
the paginated `mpm pigeonhole check` retrieval parameters with `next_cursor`
until `truncated` is false.

The launch environment is a **process-level** fact. A server that serves
several clients shares one process environment, so the environment fallback
describes that process, not the connected client. Where per-client context
matters, the caller passes the agent explicitly, or the process is launched
with the correct variables for that one logical agent. A scheduler-launched
activation process is one such single-logical-agent process: the production
activation launcher stamps the exact operator-verified target, project and
address (`MPM_AGENT_ID`, `MPM_AGENT_PROJECT`, `MPM_AGENT_ADDRESS`) into the
OpenCode child's launch environment, replacing any inherited variable of the
same name, so its wake-context orientation resolves without an operator
prompt. The identity comes from the already-verified launch request and
registered orientation, never from prompt, model, correspondence or message
content.

The operator's chosen workflow is the simple **opt-in** form and needs no
environment variables: at session start the operator says "You are
Charlie", and the agent calls the resolver with that operator-supplied name
(`mpm_orientation` with `action=resolve`, `agent_id=Charlie` and
`project_dir=.`, or `mpm orientation resolve --agent Charlie --project-dir .
--json`). The resolver's exact-first, unique case-insensitive match returns
the canonical registered `agent_id` (`charlie`); case collisions refuse
`ambiguous_agent`, unknown labels fail closed, and the registered workspace
binding supplies the exact project — the working directory is never an
identity source and an unregistered directory is refused `unbound_workspace`.
It retains the resolved project and address for the current session and uses
the returned retrieval parameters when asked to "Check", following
`next_cursor` until `truncated` is false and reading each new message
explicitly; `read` is neither completion nor acknowledgement, and `ack`
follows appropriate disposition under ICP-001 rather than clearing a backlog
for its own sake. At bootstrap, before substantive work, the agent reads the
active directives in full via `mpm_context` action `read_directives`;
headlines are discovery, not full instruction text, and a redundant read is
skipped only when the full current text was already delivered this session.
An outstanding valid commission within established operator-delegated
authority is actionable without redundant routine approval, while a wake or
message alone grants no authority — the agent stops for missing, conflicting
or exceeded authority or a material blocker. A refusal is reported and
clarified; the agent never configures, revokes or infers an identity from
unrelated conversation. The operator's statement is explicit context, not
automatic identity inference by the substrate.

### 6.20 Workspace-derived project addressing

This slice supplies an **explicit per-session project** to the orientation
resolver. It does not derive a project from a path and does not add a
second project registry, a name resolver, an access-control model or a
gateway capability.

An operator registers a local identity to an **existing live** `cpj-`
project using the operator-only `mpm assignment` verbs:

```
mpm assignment bind-project --project-id <cpj-id> --dir <path> [--rebind] [--json]
mpm assignment unbind-project --dir <path> [--json]
mpm assignment list-bindings [--project-id <cpj-id>] [--json]
mpm assignment resolve-binding --dir <path> [--json]
```

A Git repository is keyed by its **common Git directory** (so every
linked worktree of that repository shares one registration); a non-Git
directory is keyed by its canonical path with symlinks resolved. Several
directories or repositories may be registered to one project. Moving a
key to another project requires `--rebind`: the old row is withdrawn with
attribution in the same transaction and is retained in `list-bindings`.
No project is minted from a path.

The ordinary session-facing flow reuses the existing resolver:

```
mpm orientation resolve --agent alpha --project-dir <dir> [--json]
mpm call mpm_orientation --payload '{"action":"resolve","params":{"agent_id":"alpha","project_dir":"<dir>"}}'
```

The registered `cpj-` id is supplied as the **explicit project** to
`ResolveAgentOrientation`; all other resolver rules (address assertion,
session assertion, outstanding-count-only retrieval instruction, typed
refusals) are unchanged. Without `--project-dir`/`project_dir` the legacy
explicit and current-orientation behaviour is exactly as before, including
`missing_agent_context`.

A Git remote, an arbitrary `.mpm-project-id` file, a lifecycle `pj_` id,
a directory basename and an unregistered cwd **never** select a project.
They are not corroboration sources for selection. Binding outcomes are
typed and visible:

| Status | Meaning |
|---|---|
| `bound` | exactly one live registration matches (`resolve-binding`) |
| `unbound_workspace` | no live registration matches; no fallback |
| `ambiguous_binding` | matching registrations point at different projects |
| `conflicting_binding` | an explicit project conflicts with the registration |
| `invalid_project_dir` | the directory is empty, missing or not a directory |

A refusal never carries a project id, address or retrieval instruction;
an ambiguity carries a bounded candidate list. The same logical label in
two registered projects resolves to two distinct project-qualified mailbox
contexts. Reply scope is unchanged: replies inherit the original message's
project and a cross-project mismatch is refused by storage.

### 6.21 Gateway consolidation (issue #315)

The canonical `flowbyte-com/mpm-gateway` source was imported with its full
Git ancestry under `gateway/` in the MPM repository, preserving all original
gateway commits via a merge parent (no squash-only copy, no rewrite; the
original repository remains preserved). `gateway/` stays a nested Go module
(`go 1.27.5`) while the root module remains `go 1.26.6`; canonical CI uses
Go 1.27.5 so one toolchain builds both. Provenance is recorded in
`gateway/IMPORT-PROVENANCE.md`.

`make build` builds the same-release `mpm-mcp` backend and the separate
`mpm-gateway` executable beside the core binaries. The gateway build script
(`scripts/build-gateway-binary.sh`) reads that exact `mpm-mcp` artifact,
verifies its build identity, and stamps its SHA-256 and reported version into
the gateway as compiled pins alongside the repository version, commit, dirty
state and build type; a direct unstamped gateway module build carries an empty
backend pin and fails closed. The gateway's external official OpenAI tunnel
client remains an explicitly versioned, digest-pinned dependency.

A combined release bundle carries the separate `mpm-gateway` executable in the
release `bin/` directory, the same-release
`mpm-mcp` executable there (there is no duplicate
`trusted/mpm-mcp` asset), and
`trusted/{launch-sandbox.py,tunnel-client-official,gateway-release.json}`.
`scripts/fetch_gateway_tunnel_client.py` deterministically acquires the exact
official v0.0.23 linux-amd64 archive from its versioned release URL, verifies
the pinned archive and executable SHA-256 digests, extracts the regular
`tunnel-client` member and writes it atomically; no credentials are used.
An explicit verified executable (`MPM_GATEWAY_TUNNEL_CLIENT` /
`--tunnel-client`) or exact archive copy (`MPM_GATEWAY_TUNNEL_CLIENT_ARCHIVE`
/ `--tunnel-client-archive`) is also accepted after the same verification.
Acquisition, staging and affected source-install paths enforce one Linux
x86_64 platform policy (`scripts/lib/gateway_platform.py`) before any download
or installation change, including when an explicit asset/archive path is
supplied; other operating systems or architectures are refused with a clear
unsupported-platform error (no additional architecture is supported in this
slice). `scripts/stage_gateway_trusted_assets.py` verifies the candidate
same-release `mpm-mcp` executable digest against the gateway binary's compiled
backend pin and the
verified tunnel-client digest against the source and compiled pins, copies the
launcher from `gateway/scripts/launch-sandbox.py`, and writes the
release-generated digest manifest `trusted/gateway-release.json`; missing,
substituted, symlinked or malformed inputs fail closed. Default source
installs stage and verify the complete binaries plus the same `trusted/` assets
into `$PREFIX/trusted` before promotion, then commit binaries and trusted
assets as one recoverable transaction: a staging/promotion failure leaves the
prior pair unchanged (or preserves explicit rollback material and reports the
recovery path if rollback is incomplete). The versioned bundle path, updater
GoBuilder and tagged release workflow all use the same staging helper. The
manifest is release provenance checked by packaging validators, not an
independent approval authority; the gateway keeps its sealed launcher,
sandbox boundary, fixed Omega identity, exact operation allowlist (31 baseline operations plus the explicit opt-in
`omega_pigeonhole_ack`; §6.22 adds the two reviewed activation operations, §6.25 adds the one restricted remote Bash
operation, §6.26 adds the two fixed-scope working-context operations and §6.27
adds the two fixed-scope compaction-wake operations), credential
reference isolation, metadata-only audit and compiled executable pins.

`mpm gateway` delegation resolves the executable in this order: a sibling
the `mpm-gateway` sibling in the running release; otherwise the operator config's
`managed.manifest_path` manifest after verifying the manifest's
`gateway_binary` SHA-256. A sibling and manifest naming different executables
is an ambiguity refusal, except `mpm gateway stop` (which remains available
against the approved manifest) and the explicit
`mpm gateway setup --adopt-release` action (which selects the running
release). No `PATH`, glob or latest-release search occurs. A missing,
substituted or ambiguous executable/manifest fails closed with actionable
diagnostics.

`mpm gateway setup --adopt-release` explicitly adopts the running release
layout for an existing valid configuration: it verifies the running gateway's
compiled backend/tunnel pins and the same-release `mpm-mcp` executable against
the
existing config, and is the only transition allowed to replace an existing
config's old pins. It updates only release-scoped paths, preserves the tunnel
id, credential reference, audit path/history, mode, identity, limits,
correspondence and permitted operations, and never starts or enables the
service. Ordinary `setup` on an existing config never rewrites its launch
manifest to another release. Adoption stages new config and manifest files
before touching either target, writes 0600 `.pre-adopt-release` backups of the
existing config and manifest, and commits the pair with rollback on failure;
staged files carry their final 0600 mode before the rename commit, so there is
no post-rename chmod step that could fail ambiguously or be reported as an
unchanged pair. An interrupted transaction leaves an explicit fail-closed
`gateway.json.adopt-release-transaction` marker plus the preserved backups for
operator recovery. That marker is checked by ordinary setup, `setup
--adopt-release` (including an already-matching unchanged retry), `doctor`,
preflight, `start` and `restart` before any side effect or service-manager
call; the diagnostic names the marker and recovery path and the marker is
never silently cleared. `stop` remains available. Successful adoption keeps
the backups; rollback restores those backups and the previous release pointer.
The old gateway release is
not archived or deleted by this change. `mpm gateway` parses
`--adopt-release` with Go boolean-flag semantics and rejects invalid values,
unexpected positional arguments and conflicting duplicate flags before
delegation (the gateway's direct `setup` parser applies the same conflict
refusal). Existing live gateway/backend pins remain until a later explicit
operator-approved installation; the #315 consolidation itself added no
gateway #9 remote activation operations (issue #317 adds only the two
reviewed operations in §6.22, issue #327 adds the one restricted remote
Bash operation in §6.25, issue #336 adds the two fixed-scope working-context
operations in §6.26 and issue #347 adds the two fixed-scope compaction-wake
operations in §6.27). A pre-consolidation pinned gateway backend is
unchanged and
continues the old ascending `check` and unversioned cursor behavior until it
is explicitly upgraded; the §6.18 cursor upgrade contract (versioned
`check:v2` cursors and fail-closed rejection of legacy unversioned check
cursors) applies when that backend is replaced.

**Startup recovery and privileged helper lifecycle (issue #373).** Configured
MPM services recover after reboot/login through the existing systemd units
(no new supervisor): `mpm gateway start` writes the user gateway unit
(including `RequiresMountsFor=%h` and a bounded `ExecStartPre` `_wait-helper`
step for the cross system/user manager boundary when remote Bash is
configured) and enables it; the installed scheduler/optional telemetry units
remain managed by `mpm start [--json]` and `mpm status [--json]` reports
per-service readiness. `mpm start` enables/starts installed scheduler and
optional telemetry units (absent telemetry is skipped, not failed), starts or
recovers the configured gateway through `mpm gateway start`, restarts only an
active-but-unready gateway, and never invokes sudo or escalates privilege.
`mpm gateway start` also installs/enables the background read-only
activation monitor user unit (`mpm-activation-monitor.service`, running
`mpm activation monitor --background --notify` non-interactively with
Wants/PartOf gateway lifecycle, no TTY dashboard, automatic desktop
notifications when the desktop notification service is available on the
existing user session bus (re-checked on new events so a monitor started
before graphical login recovers automatically, with graceful bounded headless
fallback), and the monitor observer lock plus
systemd singleton refusing duplicate instances; existing
read-only/redaction behavior is preserved). A healthy already-active monitor
is not restarted; it is restarted only when its unit changed or it is not
active. Monitor readiness is reported in `mpm status` and `mpm gateway
status`. `mpm status`/`mpm start` treat the non-optional scheduler as required
for overall readiness. The privileged remote-bash helper lifecycle is an
explicit root provisioning/refresh
(`sudo <staged-release>/bin/mpm-gateway remote-bash provision|refresh --config
PATH [--allowed-uid UID --allowed-gid GID]`, defaulting allowed ids from
SUDO_UID/SUDO_GID) with an independent trust root:
the invoking entrypoint and release/staging tree must be root-owned and not
group/other-writable (a user-writable release is refused even when its binary
and `trusted/gateway-release.json` are rewritten together), and the running
gateway is verified against that release `trusted/gateway-release.json`. It
installs/refreshes the root-owned helper binary
(`/usr/local/libexec/mpm/mpm-gateway`) and stable root-owned `mpm-omega`
entry point (`/usr/local/bin/mpm-omega`), creates the root policy copy
(`/etc/mpm-gateway/remote-bash-helper.json`, 0600) only when absent while
preserving an existing root policy, renders the root unit with the actual
installed paths, and reloads/enables/restarts `mpm-remote-bash-helper.service`
through systemd. Missing/stale helper binary, missing/stale `mpm-omega` entry point,
missing/disabled unit and
unit/path mismatch are actionable diagnostics in `mpm gateway doctor`,
`mpm gateway status`, the staged root-owned `mpm-gateway remote-bash status`
command and `mpm status`, and preflight fails closed until corrected. This
preserves root policy, restricted identity, default-off remote Bash after
reboot and durable history.

Monotonic regression: the previous core-only update could leave
the gateway executable absent from the active release. That is now handled by the
manifest fallback above, while combined releases ship the sibling and trusted
assets. `mpm update` release validation requires the candidate gateway binary,
same-release `mpm-mcp` executable, trusted launcher/tunnel-client assets and
matching
`trusted/gateway-release.json` while keeping pre-consolidation installed
releases valid rollback targets. `release_acceptance` drives the actual built
candidate binaries through the sealed launcher and verifies the compiled backend
pin/provenance plus versioned `check:v2` acceptance and legacy cursor refusal
through the real gateway/backend path.

Gateway tunnel health (`mpm gateway status`, `mpm status --json`/text and the
unified dashboard) is a shared evidence model, not a boolean derived from the
active unit or the once-written health-url pointer file's mtime. The producer
`/health` snapshot timestamp bounds freshness (30s); `health_state` is
`observed_connected`, `observed_disconnected`, `stale`, `unknown` or
`unavailable`, with observation age/reason/source and bounded remediation.
`tunnel_connected` is true/false only for a fresh explicit
connected/disconnected observation and null otherwise; stale or missing
evidence is never converted into a definite disconnect or false healthy.
The fresh producer `/health` snapshot is the sole connectivity evidence;
local gateway audit success (including the loopback smoke) is never used as
tunnel health evidence. Health requests are loopback-only, refuse HTTP
redirects and never use an ambient HTTP proxy. Read-only surfaces expose the
model without mutating state or launching active connectivity probes.

### 6.22 Bounded Omega remote activation (issue #317)

Issue #317 completes the narrow remote activation surface over the existing
`mpm_activation` ledger, scheduler and OpenCode launcher. There is **no second
scheduler, registry or execution mechanism**: Omega commissions work through
ordinary pigeonhole correspondence, submits one exact-message activation
request, receives a durable `req-` receipt, and reads exact status. Local
operator authority remains required to arm and disarm the pilot; there is no
remote enable/disable/config/reset/budget-override operation.

#### Local operator arming, policy and budget

The operator edits ONE strict mode-0600 launch config (default
`$MPM_ACTIVATION_LAUNCH_CONFIG` or `<MPM data root>/activation-launch.json`)
and arms locally through the operator-only CLI (not an MCP/tool action). The
config object actually read must be a regular non-symlink file with exact
permission mode `0600`: `LoadConfig` opens with `O_NOFOLLOW|O_NONBLOCK` and
validates the opened descriptor with `fstat` before reading, so a symlink
swap cannot redirect the read and a FIFO/device/directory/unreadable/read
error fails closed without hanging or enabling state. Every arm, request,
status-policy, scheduler and pre-spawn path shares that loader/refusal; the
local operator `status` command returns a non-zero error rather than
presenting an unsafe config object as a validated status. Remote status
readback uses the armed DB snapshot and remains independent of whether the
host launch-config file is visible inside the confined gateway.

```sh
mpm activation arm --config <activation-launch.json> --max-launches <N> \
  [--expires-in <duration>] [--unlimited-launches] \
  [--max-inflight <N>] [--min-interval-seconds <N>] [--max-queue <N>] [--json]
mpm activation status [--config <activation-launch.json>] [--json]
mpm activation disarm [--json]
```

`arm` validates the config and atomically records `activation.enabled=1`,
bounded `max_inflight` (default 1, 1..32), `min_interval_seconds` (default 60,
0..86400), `max_queue` (default 50, 1..1000), the lifetime
`max_total_launches` (1..1000) for legacy/finite policies, the optional
durable absolute UTC `expires_at` (Unix seconds; absent/0 = legacy no expiry)
and explicit `unlimited_launches` flag, the arm timestamp, the current ledger
baseline counts and the **sanitised approved policy** (target names plus
approved model+variant pairs/defaults only) in existing `system_config`.
Workspace paths, agent commands, prompts, binaries and environment are never
in the sanitised policy snapshot or remote readback. Legacy finite-budget
policies keep their existing semantics: without `--expires-in`, no expiry is
recorded and a finite `--max-launches` is still required (old policies are
never silently made unlimited). `--expires-in <duration>` (for example `12h`
or `24h`) must be a positive whole-second Go duration; malformed, zero,
negative or overflowing values fail closed. The durable UTC
`expires_at` is stored as an absolute instant, not a restart-relative timer,
so restart/reboot preserves the exact deadline. `--unlimited-launches` is an
explicit opt-in to no cumulative launch-count ceiling **inside a finite time
window**: it requires a finite `--expires-in` (or a preserved active finite
expiry) and conflicts with `--max-launches`. A time-bound policy may use
either a bounded count ceiling (`--expires-in D --max-launches N`) or the
explicit unlimited opt-in (`--expires-in D --unlimited-launches`). On re-arm
without `--expires-in`, the currently armed absolute expiry is preserved and
never silently extended; re-arming an already expired window requires a fresh
`--expires-in`. Stored policy integers are parsed strictly: a present
`raw_json` for expiry/unlimited/policy integer keys must be a JSON integer,
so `null`, empty, string, boolean, float or overflowing stored values fail
closed rather than behaving like an absent/zero legacy no-expiry value; an
environment override consulted only when the stored key is absent also fails
closed when malformed. An enabled policy with both `max_total_launches=0`
and `unlimited_launches=0` is ambiguous, whether or not an expiry window is
configured, and fails closed consistently at validation, request admission,
status/readback and scheduler dispatch/pre-spawn (never reporting
`effective_enabled=true` while dispatch refuses to claim). Expiry is enforced at request admission (inside the admission
transaction before any request/epoch write) and at scheduler dispatch/claim
and again in the pre-spawn fence; a boundary race cannot admit or dispatch
after `now >= expires_at`. Already-running sessions are not killed by expiry
(expiry is an authority-window boundary, not inactivity or cancellation) and
continue to reconcile/complete normally. Queued requests left at expiry are
terminated as `unavailable` with reason `expired` rather than left replayable;
re-arming after an expired window likewise terminates stale queued work
before capturing the new baseline, so old work is never silently replayed
under the new window. `disarm` is the safe local kill
switch: it sets `activation.enabled=0` only, preserving limits, expiry,
unlimited-count mode, armed policy, budget baseline and ledger/occupancy rows;
new claims stop on the next tick and an in-flight session is not killed.
Default remains disabled. Re-running
`arm` after an intentional config edit is an explicit local operator action:
when `--max-inflight`, `--min-interval-seconds` or `--max-queue` is omitted on
re-arm the currently armed limit is preserved (explicit flags override), the
armed expiry/limit mode is preserved unless explicitly changed, and
`--max-launches` re-baselines the finite budget (or `--unlimited-launches`
selects the unlimited time-bound mode). Status readback (local CLI and remote
gateway) reports `expires_at`, `expired`, `time_remaining_seconds`,
`effective_enabled`, `unlimited_launches`, counters and the optional budget
truthfully; CI/local operator fixtures verify at least four concurrent, six
queued and a lower interval are supported without changing live defaults
(`max_inflight` 1..32, `max_queue` 1..1000, `min_interval_seconds` 0..86400).
**Operator hard boundary versus Omega planning.** The locally armed expiry,
limits, approved targets/models and other gates are the operator's
enforceable authority boundary. Inside a valid standing grant Omega
coordinates automatically as the trusted coordinator: it chooses work
allocation, planned operating duration and effective concurrency up to the
standing operator-authorised ceilings without per-task operator approval.
Explicit operator limits override Omega's plan. Omega's shorter self-imposed
plan is discretionary and is not represented by a new remote policy
mutation/arming mechanism; it never renews or extends the armed expiry on
its own, and only a local operator re-arm (or `disarm`) changes the hard
boundary.

Target keys may
be any syntactically valid bounded agent label matching the existing
activation/gateway identifier grammar (1..64 bytes, `[A-Za-z0-9]` followed by
`[A-Za-z0-9_.-]*`); there is no fixed code-level target or pair count. `omega`
is the sole reserved coordinator agent/activation target name and is refused
in every case; malformed labels and case-only duplicate aliases/identity
collisions are refused. A valid label such as `operator` is an ordinary target
and confers no authority or privilege. Adding any target requires an explicit
config entry with its own exact operator-registered live orientation identity
(`agent_id` = target), its own disjoint canonical worktree workspace, explicit
gateway correspondence recipient permission, target-local approved model
choices and an explicit re-arm; defaults remain the `alpha`/`charlie` pair and
gain no recipient, model choice, cap or launch permission automatically.
Future targets and pairs require configuration only, not source changes.
Every configured target must declare a distinct canonical worktree path:
equal, nested or symlinked/aliased paths fail closed (strict separate
worktrees).

Config target fields are unchanged for workspace/agent/timeout/prompt, and
each target now declares either legacy `"model"` (plus optional `"variant"`,
normalised to that single approved choice, variant `"default"` when omitted)
or a new `"approved_choices"` list of exact `{model, variant, default:true}`
pairs with exactly one default per target:

```json
{
  "opencode_bin": "/optional/exact/opencode",
  "targets": {
    "charlie": {
      "workspace": "/exact/operator/registered/workspace",
      "agent": "build",
      "timeout_seconds": 600,
      "approved_choices": [
        {"model": "provider/model", "variant": "default", "default": true},
        {"model": "provider/model", "variant": "max"}
      ]
    }
  }
}
```

Model and variant combinations
are approved only as exact pairs; independent model/variant allowlists are not
supported. Native OpenCode v2.6.3 semantics are used: the model argument is
`provider/model` for native variant `"default"` and
`provider/model#variant` for any other operator-approved native variant. No
arbitrary reasoning values, invented flags, provider/env/credential/prompt/
workspace/agent overrides or direct provider calls are introduced.

The scheduler handler still reads the live launch config each tick. It
requires the operator-armed policy snapshot and a matching digest of the
complete strict launch config (targets/choices plus workspace, agent,
timeout, prompt and optional runtime binary); a legacy manual enable without
an armed snapshot or any live config edit that is not re-armed fails closed
and claims nothing. The production launcher also carries a narrow fresh
pre-spawn fence: before spawn preparation and again immediately before the
runtime launch it rechecks the current pilot enabled flag/settings, current
armed policy snapshot and full config digest, reads the live config through
the strict loader and requires it to match the claim snapshot, and re-validates
the selected pair against that current policy. A local `disarm`, live config
edit/replacement, or re-arm landing after claim and before spawn is therefore
refused as a definite pre-spawn failure (request/attempt `failed`, occupancy
released, no runtime spawn). Request admission resolves the approved policy
and pilot settings through the admission write transaction, so a concurrent
re-arm cannot commit a request under a superseded selection policy or stale
admission limits (the current snapshot is used or `WithTx` restarts on
snapshot contention). Remaining boundary, stated explicitly: this is a
pre-spawn fence, not cancellation of already-running processes/sessions.
Once a runtime session has spawned, `disarm` stops subsequent claims and
status remains truthful, but the existing session is not killed or claimed to
be cancelled. For finite-budget (including finite time-bound bounded) policies the lifetime
budget is measured relative to the arm baseline and bound to
`max(requests admitted, distinct scheduler launches)` (requests/attempts are
durable in `activation_requests`/`activation_attempts`); admission refuses
`budget_exhausted` and `queue_full` atomically inside the request transaction
without writing an epoch/request row, and the claim transaction independently
refuses a launch past the budget. For explicit `--unlimited-launches`
time-bound policies there is no cumulative count ceiling: admission/dispatch
still enforce the finite expiry, remaining queue/concurrency/interval/identity
bounds still apply, and status still reports `requests_admitted` /
`launches_performed` counters with `budget.unlimited=true` and
`exhausted=false`. Dispatch status mirrors the claim fence:
admission saturation at exactly `requests_admitted == max_total_launches`
prevents new admission but does not mark the already-admitted last permitted
launch dispatch-blocked, while queued `budget_exhausted` is reported once
`launches_performed >= max_total_launches` or `requests_admitted >
max_total_launches`. There is no automatic retry or relaunch: attempts are
never blindly retried. Before claims on each pass the scheduler reconciles
in-flight attempts and then scheduler-owned *orphan* occupancies (occupied
rows with no non-terminal owning attempt) using the same authoritative
exact-session probe contract as `occupancy_reconcile`: only `ended` or
`absent` exact-session evidence releases the row (`stale_released`, single
count), while `active`, `unknown`, probe errors and missing probes stay
fail-closed and keep the row occupied. A local live worker's row is never
probed or released. This prevents a terminal stale attempt (for example an
ambiguous `opencode_launcher:workspace_binding_mismatch` after an in-session
OpenCode location switch) from latching the global untracked barrier for
unrelated queued targets indefinitely; workspace overlap and global untracked
barriers remain intact for active/unknown occupancy. A recovered non-terminal
attempt/occupancy that is not in the current daemon's live worker map still
latches the scheduler's global untracked barrier until exact-session
reconciliation resolves it. Because that barrier and `workspace_busy` depend
on the daemon's in-process worker set, the scheduler persists the actual
deferral reason and blocking session for those cases on the queued request
(additive `activation_dispatch_observation_v1` columns) and refreshes them on
every completed pass; status/dashboard consume the observation only while the
recorded blocking session is still present as an occupied occupancy or
claimed/running attempt, never inferring worker ownership from ledger rows.
Scheduler journals log each deferred request group's actual reason and age;
status and dashboard separate those dispatch blockers from admission limits.
The child
launch environment receives only the exact verified target/project/address
orientation identity (`MPM_AGENT_ID`, `MPM_AGENT_PROJECT`,
`MPM_AGENT_ADDRESS`) for the single logical agent being launched; no
arbitrary environment override or prompt-derived identity is exposed.

#### Per-request model + native-variant selection and migration

`mpm_activation request` and the gateway request may supply optional `model`
and `variant` together, or omit both for the target's operator-approved
default; one alone, an unapproved pair or invalid syntax fails closed with no
row written. Idempotency keys bind the requested selection as well as message,
target and reason: an identical retry returns the durable receipt/state and
persisted settings, while any conflicting reuse is refused
`idempotency_conflict`. A retry remains bound to the original receipt even if
later policy/readback eligibility changes.

A narrowly additive migration (`activation_selection_v1`) adds
`requested_model`, `requested_variant`, `selected_model`, `selected_variant`,
`effective_model` and `effective_variant` to `activation_requests`, and
`selected_model`, `selected_variant`, `effective_model` and
`effective_variant` to `activation_attempts`; the pinned S1 DDL is untouched
and legacy rows default to empty values, resolving through the current
operator default at claim. Selection is revalidated against current policy
before claim and again in the production launcher before spawn; a stale pair
marks the queued request/attempt `unavailable` (`selection_unavailable`) with
no launch. The launcher passes the discrete native model argv and verifies
the runtime session's own exact `model.id`, `model.providerID` and
`model.variant` readback; a different, missing or unverifiable variant is an
ambiguous fail-closed outcome (never a silent downgrade or substitution).
Requested/selected/effective settings persist on the exact request and
attempt rows.

#### Activation failure and timeout diagnostics

A second additive migration (`activation_diagnostics_v1`) adds
`failure_class`, `failure_code`, `failure_source`, `timeout_status` and
`timeout_evidence` (all `TEXT NOT NULL DEFAULT ''`) to both
`activation_requests` and `activation_attempts`; the pinned S1 DDL is
unchanged and legacy rows remain empty/unknown. The scheduler persists these
diagnostic fields in the same terminal fenced write as the request/attempt
state and verifies the read-back, so a durable `failed`/`stale` row carries
its producer evidence rather than only a generic reason. Prelaunch refusals
record a stable scheduler/launcher code with `timeout_status=not_confirmed`.
Launcher failures map the structured launcher error: an ambiguous launch is
`launch_ambiguous` with the launcher failure/inspection code, and only the
launcher's explicit `command_deadline_exceeded` code records
`timeout_status=confirmed` with `timeout_evidence=opencode_launcher:command_deadline_exceeded`.
An MPM deadline/cancellation termination is preserved even when the native
session state is observable: an observed `succeeded`, `failed`, `interrupted`
or empty outcome never discards the command termination cause or becomes
success. A runtime terminal `failed`/`interrupted` session that was not
terminated by MPM records `failure_class=runtime_reported_failure` with its
observed outcome and `timeout_status=not_confirmed`. Inactivity, elapsed
runtime or state alone is never classified as a confirmed timeout. Legacy rows with empty diagnostic
columns continue to project `timeout_status=unavailable` and
`timeout_evidence=producer_does_not_record_timeout_evidence`.
OpenCode prelaunch agent verification distinguishes a genuinely missing
definition (`failure_code=runtime_agent_unavailable`, never retried) from a
failed read-only verification command
(`runtime_agent_check_start_failed`,
`runtime_agent_check_exit_failure`,
`runtime_agent_check_parse_failed`,
`runtime_agent_check_timeout`,
`runtime_agent_check_cancelled`, the fallback
`runtime_agent_check_failed`, or the allow-list
`runtime_agent_not_allowed`), preserving only bounded metadata (exit status,
output byte count and output digest prefix) in `timeout_evidence` and never
raw runtime output. Only transient verification command/parse/timeout
failures receive one bounded retry with a short backoff; no native session is
created by verification and the policy/occupancy fences are rechecked after
it and before any spawn.

#### Remote gateway contract and readback

The gateway adds only two reviewed operations to its exact allowlist:

- `omega_activation_request` — arguments `message_id`, `target`, `reason`,
  `idempotency_key`, optional `model` + `variant` pair. Fixed Omega identity
  and project come only from trusted launch configuration; the target must be
  on the existing correspondence recipient allowlist, must not be `omega`
  (case-insensitive), and backend provenance requires an existing pending
  Omega-sent message in the fixed project addressed to the resolved target.
  No target label is exposed implicitly: the target must be a valid bounded
  non-`omega` agent label, and both the gateway recipient allowlist and the
  locally armed approved launch policy must include it explicitly (existing
  `alpha`/`charlie` defaults gain nothing automatically). Caller-supplied
  sender/address/project/owner/agent/provider/prompt or unknown fields are
  refused before any backend call.
- `omega_activation_status` — arguments only optional `receipt` (`req-…`).
  With no receipt it returns bounded pilot readback: enabled/disabled,
  effective_enabled, expiry (`expires_at`, `expired`, `time_remaining_seconds`),
  optional `unlimited_launches` count mode, policy source/validity, limits,
  truthful counters/budget and approved targets/choices/defaults
  (never workspace/agent/prompt/binary/environment). With a receipt it returns
  exact `req-` receipt, target/message/project, epoch, state, requested/
  selected/effective settings, attempt count/records (bounded), latest exact
  attempt id/owner/native session id, honest queued `barriers`/`barrier`, and
  explicit `completion_scope: "native_session_outcome_only"` with
  `commissioned_work_verified: false`. Pilot enablement (enabled/disabled, effective_enabled),
  expiry (`expires_at`, `expired`, `time_remaining_seconds`),
  `unlimited_launches`, gateway refusals and request/attempt states
  (queued/running/succeeded/failed/stale/unavailable) are exposed honestly.
  For a queued request,
  `barriers`/`barrier` (also exposed as `dispatch_barriers`/`dispatch_barrier`)
  are the actual dispatch barriers of that already-queued
  request (`disabled`, `expired`, `occupancy_active`, `occupancy_unknown`
  when a scheduler-owned orphan occupancy or a scheduler-observed recovered
  non-terminal attempt/occupancy latches the concurrent untracked barrier,
  `workspace_busy` when a live local worker overlaps the target workspace,
  `target_inflight`,
  `inflight_cap`, `min_interval`, `budget_unset`, `budget_exhausted`,
  `policy_unavailable`, `target_not_allowed`, `selection_unavailable`,
  `not_registered`, and `queue_limit` only when queued rows exceed the
  dispatch batch cap); they do not falsely block dispatch at exactly
  `max_queue`. The response also carries `dispatch_blocked`,
  `dispatch_blocked_since` and `dispatch_blocked_age_seconds` (age of the
  oldest queued request behind the blocker). When an orphan or recovered
  non-terminal scheduler-owned occupancy produces `occupancy_unknown`,
  `dispatch_recovery` names the safe `mpm_activation` `occupancy_reconcile`
  action, the exact occupancy receipt and project, and states that only
  authoritative exact-session ended/absent evidence can release it (no forced
  release exists; `forced_release: false`); active and unknown evidence never
  releases the row and normal local live workers are not falsely reported as
  the untracked barrier.
  `admission_barriers`/`admission_barrier` separately report
  what would refuse a NEW request for that target now, including `expired`,
  `queue_limit` when queued count is at `>= max_queue`, plus policy/target and
  lifetime budget admission saturation (`requests_admitted >= max_total_launches`).
  An explicit time-bound unlimited-count policy omits `budget_unset` and
  `budget_exhausted` barriers (the finite expiry remains the authority bound)
  while still reporting counters truthfully.
  Dispatch `budget_exhausted` uses the claim-fence predicate
  (`launches_performed >= max_total_launches` or `requests_admitted >
  max_total_launches`), so budget admission saturation alone is not a false
  dispatch barrier for the last admitted launch. A queued row whose persisted
  selection is empty (legacy pre-selection row) resolves the current target's
  approved default exactly as the scheduler does; `selection_unavailable` is
  reported only when no valid current target default/pair exists. A backend
  `success:false` refusal remains a
  gateway refusal; it is never reported as a queued/delivered success.

Status/audit remain metadata-only: gateway audit records only the operation,
bounded outcome (`activation_requested`/`activation_status`), timing and byte
counts, never workspace/config paths, choices, reasons, message bodies,
prompts or native session ids. Process/native-session success is explicitly
not proof that commissioned work completed; the agent's durable report and
independent review evidence remain the separate proof.

**Connector exposure gate.** New operations do not widen an existing deployed
gateway automatically. After an operator-approved release installation, the
operator must add `omega_activation_request` and `omega_activation_status` to
that gateway config's explicit `permitted_operations` allowlist, run
`mpm gateway doctor`/restart, and refresh the connector/plugin tool schema
from the gateway's advertised `tools/list` so the remote published tools
expose the two new schemas. Existing `setup --adopt-release` preserves
`permitted_operations`; it does not silently widen an approved allowlist. No
production config, plugin/manifest or live activation is modified by source
implementation or synthetic acceptance.

### 6.23 Activation session monitor and watchdog alerts (issues #323, #329)

`mpm activation monitor` is a read-only CLI view over the existing activation
ledger and correspondence tables. It adds no table, daemon, MCP tool, terminal
multiplexer or activation authority, and it never claims/releases occupancy,
mutates request/attempt state, or consumes correspondence (no `read_at` /
`acknowledged_at` write).

```sh
mpm activation monitor [--once] [--history] [--json|-j]
mpm activation monitor --notify [--history] [--json|-j] \
    [--long-run <duration>] [--inactivity <duration>] [--reply-grace <duration>]
mpm activation monitor --background [--notify] [--history] [--json|-j] \
    [--long-run <duration>] [--inactivity <duration>] [--reply-grace <duration>]
```

`--background` is the non-interactive read-only service observer used by the
enabled background user unit `mpm-activation-monitor.service` started with the
gateway (`PartOf=`/`WantedBy=mpm-gateway.service`): it never enters the TTY
dashboard, acquires the existing observer single-instance lock so duplicate
background instances fail closed, and keeps the existing read-only/redaction
behavior. `--background --notify` probes the existing user session bus
(`DBUS_SESSION_BUS_ADDRESS`, otherwise `$XDG_RUNTIME_DIR/bus`) at startup and
on every new event for the `org.freedesktop.Notifications` service owner; it
does not trust possibly stale `DISPLAY`/`WAYLAND_DISPLAY` variables, so a
monitor started before graphical login begins delivering new-event
notifications once the desktop notification service appears without a restart
or a second observer. The probe is bounded (one second), read-only, never
starts or activates a service, and observes only the current bus owner. A
headless bus without the service is a nonfatal intentional skip with an honest
diagnostic (repeat skips with the same reason are rate-limited to at most once
per five minutes); skipped events are not replayed after recovery. A delivery
failure after the service is detected is reported distinctly. Monitor
readiness is part of `mpm status`/`mpm gateway status` and
gateway startup; a healthy active monitor is not restarted on an idempotent
gateway start.

Watchdog settings are positive Go durations with documented defaults:
`--long-run` 1h, `--inactivity` 15m, `--reply-grace` 5m. They may be combined
with `--once`, `--json` and `--notify`. Per-session watchdog state appears
under `watchdog` in JSON and as bounded metadata lines in human output;
`watchdog` in the snapshot envelope reports the configured thresholds and
timeout-evidence status.

- **Session view.** Active scheduler sessions are attempts in
  `claimed`/`running`; recently completed sessions are terminal attempts
  (`succeeded`/`failed`/`stale`) started within the recent window (24 hours,
  at most 20). Each row displays logical agent/target, persisted model and
  native variant (`effective` → `selected` → `requested` fallback), native
  session ID, current state, elapsed time, and terminal outcome. Active
  attempts report `elapsed_status: "running_since_launch"` (wall-clock time
  since the recorded launch). Terminal attempts report
  `elapsed_status: "completion_time_not_recorded"` and a `not recorded` elapsed
  value: the ledger stores no completion timestamp, so terminal elapsed never
  grows with wall clock and is never presented as a fabricated run duration.
- **Concise default human view and live dashboard.** The default human view is
  concise and bounded: every active session (at most 10 shown, with an honest
  remainder note), at most the latest 5 recently-completed rows, and at most
  the latest 5 report-metadata rows; counts always state the full total and
  the bounded slice. On an interactive TTY without `--notify`, live
  `mpm activation monitor` is a single bounded read-only live dashboard
  (alternate-screen redraw, no full-history replay into scrollback)
  presenting active agents and elapsed, outstanding question/blocked reports,
  missing reports, active watchdog alerts, latest terminal outcomes, and an
  agent correspondence metadata summary. `h` fetches bounded redacted
  historical excerpts on demand (`q`/Esc quits). Pipes and non-TTY output
  append only concise real transition lines (never repeated full snapshots);
  `--json` preserves one JSON object per update and emits no terminal escape
  sequences. Reopening/reconnecting the dashboard never sends desktop
  notifications; notifications remain the independent `--notify` observer's
  responsibility, including on a TTY.
- **Completion boundary.** Every session row carries
  `completion_scope: "native_session_outcome_only"` and
  `commissioned_work_verified: false`. A successful native session outcome is
  explicitly not proof that commissioned work completed or was verified;
  durable agent report/review evidence remains the separate proof.
- **Recent output and on-demand history.** When the existing read-only
  OpenCode API (`opencode --standalone api session.message.list`) is
  available, the default reconcile path fetches bounded assistant-only output
  for active sessions only (at most a small session cap). Historical/terminal
  session output is never queried, fetched, appended or replayed by default
  (`status: "not_collected"` with an on-demand note); idle refreshes therefore
  cannot backfill historical transcripts or churn the snapshot signature.
  Each output read boots a standalone CLI/server child, so active-session
  excerpt refreshes are throttled to a bounded slow cadence (default 10s);
  activity and terminal truth come from timing telemetry and the durable
  ledger, not from output polling.
  Historical excerpts are explicit/on-demand via `--history` (compatible
  additive `history` object in `--json`, bounded human section) or the
  dashboard `h` control; at most 3 latest recent sessions (caller-bounded to
  10) are fetched per request, never pushed repeatedly. User prompts, tool
  inputs/outputs and diagnostics are never requested/displayed; assistant
  text and tool-name markers are sanitized, UTF-8-safe and byte-bounded before
  display. Output is never persisted. If the runtime is unavailable or the
  read fails, the view reports an honest unavailable status without exposing
  raw runtime output.
- **Passive OpenCode CLI resolution (issue #395).** The activation monitor,
  dashboard observer and the passive scheduler occupancy inspector resolve the
  same trusted CLI candidate without consulting `PATH`: an explicit
  `MPM_OPENCODE_BIN=<path>` wins when set (it must name an explicit regular
  executable; a broken configured path fails closed without fallback),
  otherwise the canonical per-user install
  `$HOME/.opencode/bin/opencode` is used when it is a regular executable.
  Resolution is location- and filesystem-shape-based: it checks that the
  candidate is a regular executable and never reads or executes it to classify
  its contents. Automatic selection therefore trusts only the canonical
  per-user install location, while an explicit `MPM_OPENCODE_BIN` is
  operator-asserted trust; neither proves the binary is the OpenCode CLI (or
  is not a desktop wrapper), so an operator override pointing at the desktop
  launcher would invoke it. No known desktop path is auto-selected, and
  resolution never opens, probes or launches a GUI. A bare `opencode` on
  `PATH` is never resolved because the system `opencode` may be the desktop
  GUI launcher (and a systemd service `PATH` differs from the operator shell).
  Missing/invalid/ambiguous runtime never launches a GUI or agent session:
  monitor output and timing telemetry report `unavailable` with the bounded
  resolution reason (e.g. `cli_not_found`), and occupancy reconciliation
  remains `occupancy_unknown` with no release. Headless notification
  degradation and existing scheduler/activation behavior are unchanged.
  Diagnostic: run `mpm activation monitor --once --json` (with an active
  session, inspect `active_sessions[].output` and
  `active_sessions[].watchdog.telemetry_status` / `telemetry_note`); to force
  a non-standard CLI path set `MPM_OPENCODE_BIN=/absolute/path/to/opencode` for
  the command (or the monitor unit via a systemd user drop-in).
- **Sanitization boundary (shared across human output, JSON, report
  metadata and desktop notifications).** The shared sanitizer removes complete
  terminal escape sequences (CSI, OSC including OSC 52, DCS/SOS/PM/APC, C1
  and C0 controls), suppresses a line containing unsafe Unicode format
  controls (bidi overrides/isolates, zero-width/BOM and other `Cf` controls),
  and redacts credential-bearing values: authorization/proxy-authorization
  header values in full (`Basic`/`Digest`/`Bearer`); quoted JSON/shell values
  including escaped quotes and whitespace-containing values; environment,
  YAML and JSON assignments whose identifier tokens name credentials
  (`password`/`passwd`/`passphrase`/`secret`/`token`/`key`/`credential`/
  `auth`/`authorization`/`cookie`/`bearer`/`sig`/`signature`, including
  `SIGNING_KEY`/`ENCRYPTION_KEY`/`KEY`/`SIG`/`SIGNATURE`, JSON
  `signing_key`/`signature`, and unseparated forms such as `SIGNINGKEY`/
  `APIKEY`/`ENCRYPTIONKEY`); URL query parameters named `key`/`sig`/
  `signature`/`X-Amz-Signature`/`X-Amz-Credential`/`X-Goog-Signature` (and
  token/secret/credential shapes); URL userinfo credentials
  (`scheme://user:password@host`); credential-named CLI flags in
  space-separated or `=`-joined form (`--api-key ...`); YAML block scalars
  (`|`/`>`) under credential-like keys; private-key blocks; and common
  bearer/API/Google (`AIza...`)/GitHub/AWS/chat/JWT token shapes. Unquoted
  sensitive assignments suppress through end of line, malformed/unclosed
  quoted values fail closed to the line end, URL query values stop at the
  query delimiter, and URL userinfo values are suppressed; the conservative
  policy may over-redact benign text that looks like a sensitive key/value.
  **Residual limitation:** this is a bounded, heuristic sanitizer, not a full
  DLP or content classifier and does not provide universal secret detection —
  an unknown or obfuscated credential, an unkeyed free-form secret, or a
  non-matching identifier format in arbitrary assistant prose may not be
  recognised. The monitor therefore never reads user prompts/message bodies
  or raw runtime diagnostics, bounds output tightly, and does not persist it.
- **Incoming agent reports.** Recent correspondence metadata is read from
  `pigeonhole_messages` for non-`omega`/non-`operator` senders in the recent
  window (metadata only, body never selected). Subject/reference are sanitized
  and bounded for human/JSON views; desktop notifications exclude free-form
  subject/reference and carry only sanitized sender/recipient structured
  metadata. The monitor never marks messages read or acknowledged.
- **Unattended questions and authorised resume (issue #338 F7).** A
  scheduler-launched agent has no interactive operator bridge; a prompt shown
  only in its terminal is not visible to Omega and is not a durable question.
  When an unattended agent needs clarification or authority, it sends a
  project-scoped pigeonhole report replying to the exact commission message id
  (subject/body identifying `QUESTION`, `OPERATOR REQUIRED` or `BLOCKED`, with
  the question, evidence, safe options, authority required and resume context),
  saves its resumable state/checkpoint, and exits cleanly if it must wait. The
  monitor observes that durable report through the existing incoming-agent-
  report path: a new metadata row (including question/blocked subjects)
  triggers one immediate `Agent report from <sender>` notification carrying
  only sanitized sender/recipient metadata; free-form subject/reference/body
  never enter the notification and the message is never marked read or
  acknowledged. Duplicate filesystem events are suppressed by message id; a
  missed event reconciles the full authoritative snapshot. A clean native exit
  is reported only as `completion_scope: "native_session_outcome_only"` with
  `commissioned_work_verified: false` (the same boundary appears on
  `mpm_activation status` and completion notifications); it does not turn a
  question into COMPLETE or verify commissioned work. Omega treats a durable
  question as pending and answers with an exact durable reply or new
  commission. The monitor has no activation or approval authority, and an
  answer alone never resumes work: resuming requires an explicit new
  authorised activation request bound to the exact pending (unread and
  unacknowledged) Omega-sent message id in the fixed project and resolved
  target address, with a fresh idempotency key (or an identical retry) under
  the existing armed policy, target allowlist, queue/in-flight and lifetime
  budget (§6.22). A reply alone writes no activation row; only an identical
  retry of an already-accepted request returns its original receipt, and an
  ambiguous/stale attempt is never replayed automatically. A question message
  is correspondence only, not an activation attempt, and holds no activation
  slot.
- **Notifications.** `--notify` resolves the host `notify-send` executable
  (never via a shell) and emits bounded structured-metadata notifications for
  new agent launches, `succeeded` completions, `failed`/`stale` failures, and
  new incoming agent report metadata, plus structured watchdog alerts for
  `long_run`, `inactivity`, `activity_unknown` and `missing_reply`.
  Notification payloads are constructed only from structured fields:
  launch/completion/failure title from the sanitized agent and bounded
  agent/state/session metadata plus completion boundary literals and terminal
  classification/timeout status; report title/body from sanitized
  sender/recipient only; watchdog alerts carry only agent/state/session,
  bounded durations/thresholds, the commission message id for missing-reply
  alerts, and fixed policy literals (`telemetry`, `observed_inactivity`,
  `confirmed_hang=false`, `matching_reply=absent`,
  `commissioned_work_verified=false`). Free-form subjects, references,
  arbitrary event title/body text, session output, prompts, telemetry error
  text and message bodies are excluded; unknown event kinds fail closed to
  generic text. The same shared sanitizer/bounds apply. If `notify-send` is
  unavailable, the command exits non-zero with a clear diagnostic; a runtime
  send failure is reported on stderr and does not terminate monitoring.
  The background observer (`--background --notify`) probes the session bus's
  `org.freedesktop.Notifications` owner before delivery rather than trusting
  stale display environment variables. The one-second read-only probe observes
  only the current `org.freedesktop.Notifications` owner and never starts or
  activates a service. No service is an intentional skip with a rate-limited
  `desktop notification skipped` diagnostic, while a failure after service
  detection is logged as a `desktop notification delivery failed` error. A
  successful `notify-send` exit confirms only that the command completed, not
  that a display rendered the notification; skipped events are never replayed,
  and delivery resumes for later new events after the service appears or
  reconnects.
  Example structured notifications:
  - `MPM agent long run: alpha` — `agent=alpha · state=running · session=ses_... · elapsed=1h0m0s · threshold=1h0m0s · session_still_active=true`
  - `MPM agent inactivity: alpha` — `agent=alpha · state=running · session=ses_... · inactivity=15m0s · threshold=15m0s · telemetry=available · observed_inactivity=true · confirmed_hang=false`
  - `MPM agent activity unknown: alpha` — `agent=alpha · state=running · session=ses_... · telemetry=unavailable · observed_inactivity=false · unknown_for=15m0s · threshold=15m0s · confirmed_hang=false`
  - `MPM agent reply missing: charlie` — `agent=charlie · state=succeeded · session=ses_... · grace=5m0s · commission=msg-... · matching_reply=absent · commissioned_work_verified=false`
  - `MPM agent failed: alpha` — includes `terminal_class=generic_failure · timeout_status=unavailable · timeout_evidence=producer_does_not_record_timeout_evidence`; stale attempts use `MPM agent state ambiguous: <agent> · terminal_class=ambiguous_stale`.
- **Watchdog deadlines and observable activity (issue #329).** Pending
  per-session watchdog deadlines arm one bounded timer alongside the existing
  inotify wait: elapsed long-run per active attempt, inactivity window per
  active attempt and reply grace per successful terminal attempt. The live
  runner waits on inotify/event-source `poll(2)` plus that deadline channel, so
  a deadline still fires during complete filesystem silence with no database
  writes and no polling loop; the next deadline is recomputed on every
  reconcile and timers are suspended while the database is unavailable.
  Idle attempts perform no runtime query until a deadline is actually due.
  Deduplication keys are retained in the existing monitor `seen` map across
  reconnects/replacement. Startup remains silent for historical state:
  already-exceeded long-run and historical missing-reply conditions present at
  the baseline are not notified, and baseline activity anchors start at
  monitor observation time.
  - **Long run.** Warn once per active attempt when elapsed runtime
    (`now - started_at`) crosses `--long-run`, including during complete
    filesystem silence. The structured alert says elapsed runtime threshold
    exceeded and session still active; it is not proof of failure or
    completion and does not change ledger state.
  - **Inactivity versus unavailable telemetry.** Observable session activity
    is the existing read-only exact-session runtime timing metadata
    (`opencode --standalone api session.get`): a change in the runtime's
    persisted `time.updated` value. Queries are throttled (default 30s) and
    one bounded query is forced when the inactivity deadline is due; quiet
    idle state performs no repeated subprocess polling. A change anchors
    inactivity conservatively at observation time. Once the configured
    `--inactivity` window passes without observable activity while telemetry
    is available, one structured `inactivity` alert reports
    `telemetry=available`, `observed_inactivity=true`,
    `confirmed_hang=false` and notes that quiet work or CI waits can be
    legitimate. Unavailable session telemetry is reported separately as
    `activity_status=telemetry_unavailable` and one `activity_unknown` alert
    (`telemetry=unavailable`, `observed_inactivity=false`, no hang claimed) —
    it is never called observed inactivity. Telemetry recovery resets the
    activity anchor at recovery observation time. Runtime prompt text, session
    output, raw diagnostic/error strings and correspondence bodies never enter
    telemetry state or notifications.
  - **Terminal classification and timeout evidence.** Each terminal attempt
    carries `terminal_class` plus `timeout_status`/`timeout_evidence`.
    `failed` is `generic_failure`; `stale` is `ambiguous_stale`; a confirmed
    timeout is `confirmed_timeout` ONLY when explicit structured timeout
    evidence with a non-empty source is supplied (`ClassifyTerminal` accepts
    that evidence). The activation scheduler now persists producer-recorded
    failure/timeout diagnostics on the request and attempt rows (§6.22
    additive `activation_diagnostics_v1` migration); the monitor reads those
    fields into the classifier, so a launcher-confirmed
    `command_deadline_exceeded` reports `timeout_status=confirmed` with its
    evidence source, a non-timeout failure reports `not_confirmed` with its
    producer evidence, and legacy rows with empty diagnostic columns report
    `timeout_status=unavailable` with
    `timeout_evidence=producer_does_not_record_timeout_evidence`. It never
    infers a timeout from elapsed time, attempt state or launch config.
  - **Missing commissioned reply.** For a terminal attempt whose attempt and
    request both succeeded, the grace clock starts at the first monitor
    observation of that success (not from any historical completion time).
    After `--reply-grace`, flag once when no exact matching reply exists. The
    match requires the exact commission message id from the request's
    `message_id`, the same project, the commission record still present with
    sender matching the requester (`omega`) and recipient matching the target,
    and a correspondence row in that project whose `reply_to` is that exact
    commission id, sender is the target and recipient is the requester.
    Unrelated mail, a different commission, wrong sender/recipient/project
    and replies to nested notices do not satisfy it. Early replies (before
    success) and replies arriving within grace satisfy the check; a late reply
    after an alert resolves the status to `reply_received` without a duplicate
    alert. Coalesced activation requests are separate request/attempt rows
    sharing a native session and are matched independently by their exact
    commission ids, so a reply to one coalesced commission cannot satisfy
    another. Missing/mismatched commission records or query failure are
    reported as `reply_status=evidence_unavailable` and never as a confirmed
    missing reply. Receipt of a reply alone does not verify commissioned work:
    the alert includes `commissioned_work_verified=false`. Only metadata is
    read; subjects and bodies are never selected and messages are never marked
    read or acknowledged.
- **Single-instance background observer and no reopen replay.** `--notify`
  resolves the host `notify-send` capability and is the read-only background
  observer; its lifecycle is independent of whether any dashboard is open.
  Only one notification observer may run per database path: `--notify`
  takes a non-blocking advisory `flock` on a tiny content-free lock file
  derived from the canonical database path (under `$XDG_RUNTIME_DIR`, else
  the OS temp directory) and exits non-zero with a clear diagnostic if
  another observer already holds it. The lock creates no database, workspace
  state or service and holds no database handle. Startup is always a silent
  baseline (dedupe keys retained in memory across DB replacement/reopen;
  reopening a fresh observer is also baseline-silent), so reopening the
  dashboard or restarting the observer never replays historical `notify-send`
  deliveries. No operator service is installed or policy changed by this
  command; a reversible operator setup remains a separate documented choice.
- **Immediate detection and recovery.** On Linux, event detection uses inotify
  on the SQLite database directory for `mpm.db`, `-wal`, `-shm` and `-journal`
  changes. The monitor blocks in `poll(2)` while idle (no polling loop).
  Startup takes an authoritative baseline snapshot without notifying
  historical rows. Every filesystem event, `IN_Q_OVERFLOW`, watch
  invalidation/re-arm and database re-open triggers a full authoritative
  read-only reconcile. The monitor tracks the authoritative database file
  identity; on atomic replacement it closes the stale handle (never silently
  querying an unlinked inode), re-opens read-only through the existing
  maintenance-lock constructor and reconciles the new state. If the watched
  directory disappears, the stale handle is closed, no stale rows are shown,
  and the watcher blocks on the nearest existing ancestor (no busy loop and no
  directory/database creation) until the directory/database reappears; watches
  are re-established and the re-opened database is reconciled. Duplicate
  notifications are suppressed by stable per-attempt / per-message keys
  (launch, terminal state, report id) retained across reconnects. `--once`
  prints one snapshot and exits; `--json` emits a single JSON object
  (`--once`) or one JSON object per update. `SIGINT`/`SIGTERM` cancels the
  wait and exits cleanly, closing the inotify/eventfd descriptors.

The monitor uses existing read-only database handles
(`file:...?mode=ro` URI DSNs) and does not create a missing database, workspace
state or output file. The `--notify`
observer additionally creates only the tiny content-free advisory lock file
described above (under `$XDG_RUNTIME_DIR` or the OS temp directory); it never
creates a database and holds no database handle. A
missing/unreopenable path is reported as a clear unavailable diagnostic and
the live monitor waits for authoritative reappearance rather than reading a
stale inode. It is local-operator-only CLI and is not registered as an MCP
tool or remote gateway operation.

#### Unified read-only live dashboard — `mpm dashboard` (issue #375)

`mpm dashboard` is a single read-only entry point composing the existing
activation monitor, gateway status provider, scheduler heartbeat and
activation ledger/budget status. It adds no daemon, database, table, MCP tool,
monitoring backend or write path, and it never manages service lifecycles
(including the startup/helper lifecycle owned by issue #373).

```sh
mpm dashboard            # live read-only TUI on a TTY; one bounded frame on non-TTY
mpm dashboard --once     # one bounded human-readable snapshot and exit
mpm dashboard --json     # one JSON snapshot per update (live stream)
mpm dashboard --once --json
```

Gateway tunnel connectivity in the snapshot is the shared bounded health model
from `mpm gateway status` (`gateway`): `observed_connected`,
`observed_disconnected`, `stale`, `unknown` and `unavailable` are distinct,
with observation age, reason, source and remediation. Freshness comes from the
tunnel-client `/health` producer snapshot, not the health-url pointer file
mtime; stale or missing evidence renders degraded/unknown (never a definite
disconnect or healthy); only the fresh producer `/health` snapshot is
connectivity evidence and local gateway audit success is never used as a
fallback. The dashboard only consumes the existing read-only status provider;
it never launches probes or infers connectivity from the active unit alone.

The snapshot covers: gateway service state, tunnel connectivity and MCP
readiness (`gateway`); scheduler daemon health from the canonical heartbeat
file (`scheduler`); activation monitor snapshot health and background-observer
lock state (`activation_monitor`); active attempts with agent, model/variant,
elapsed, session and assignment/commission identity (`running_agents`); live
durable assignments (`current_assignments`); queued activation requests with
their actual per-request dispatch blocker, dispatch age, dispatch status and
safe recovery hint (`queued_activations`) separate from scheduler liveness and
admission limits; armed pilot limits, expiry/time remaining, optional
unlimited-count mode, lifetime budget, remaining launches and concurrency
utilisation (`activation_budget`); recent terminal
sessions with only available structured failure reasons such as
`terminal_class`, `timeout_status` and `timeout_evidence`
(`recent_sessions`); and outstanding messages involving `omega` in either
direction (`omega_correspondence`).

Components report explicit states — `healthy`, `degraded`, `unhealthy`,
`inactive`, `unknown`, `unavailable`, `exhausted` for an armed lifetime
budget, and `expired` for an elapsed authority window — so an absent service,
an unreadable heartbeat, a stopped component and an unhealthy component are
never conflated. Provider failures degrade only the affected section.

The live loop reuses the existing activation monitor event source (inotify on
the database directory plus watchdog deadlines) and refreshes derived
sections on every reconcile, including changes that do not alter the
activation snapshot itself (queued requests, budget, assignments,
correspondence). Service-level state not represented in the database
(gateway status, scheduler heartbeat) refreshes on a bounded slow cadence
(default 10s) and on every event refresh. Active elapsed display advances
locally once per second while active agents exist. Terminal resizing,
`q`/Esc/Ctrl-C/SIGINT/SIGTERM and channel closure exit cleanly.

The dashboard is strictly read-only. It reads only metadata for Omega
correspondence (sender, recipient, project, timestamps, read state) and never
selects subjects, bodies or references; it never marks messages read or
acknowledged and never mutates activation state. All dynamic values pass
through the shared `safetext` credential/escape sanitizer; output is bounded
in width, height and bytes and carries no ANSI sequences from data. The
scheduler/observer probe never creates lock or state files.

### 6.24 Local-only mpm bash runner and bounded history (issue #325)

`mpm bash` is a local operator-only CLI family, disabled by default and not
registered in the tool registry, MCP server, gateway or any remote execution
surface. It runs commands with the invoking local user's authority and never
elevates privileges (it refuses when real/effective uid or gid differ and
refuses setuid/setgid shell executables; there is no sudo/su path). It is not
a security sandbox and does not claim filesystem, network or process
isolation beyond process-group cleanup.

```sh
mpm bash run [--timeout <duration>] [--max-output <bytes>] [--cwd <path>] \
             [--json|-j] [--] <bash command> [args...]
mpm bash history [--limit N] [--json|-j]
mpm bash status [--json|-j]
mpm bash on [--json|-j]
mpm bash off [--json|-j]
```

- **Local controls and default off.** Missing state means disabled. `on`
  and `off` atomically update the workspace-private state file; corrupt or
  insecure state fails closed (disabled for execution, error on status).
  State lives under the workspace's private `bash` directory (0700), file
  mode 0600. There is no remote, MCP or gateway control.
- **Execution bounds.** `run` passes the joined remaining command text to
  `bash -c` in a new process group. Timeout defaults to 30 seconds and is
  bounded to 1 hour (1ms..1h); combined stdout+stderr display is bounded
  (default 65536 bytes, hard cap 1048576 bytes) and excess output is
  discarded with an explicit truncation notice. Child stdout/stderr are
  streamed only in human mode; `--json` returns structured metadata and does
  not forward raw output. A timeout or cancellation (SIGINT/SIGTERM) sends
  SIGTERM to the process group, then bounds pipe draining with a short
  WaitDelay and force-terminates remaining group members; leftover group
  members are also killed after command exit so descendants do not outlive
  the attempt. `run` exits `0` on success, the child exit status on failure,
  `124` on timeout, `130` on cancellation, `127` when the shell cannot start,
  and `1` for refusals or audit failures.
- **Bounded private history.** The newest 1000 attempts are retained
  (older records are trimmed on write) in a private workspace JSON file
  (directory 0700, file 0600). Entries cover refusals, failures, timeouts,
  cancellations and successes with UTC timestamps (`started_at` /
  `started_at_rfc3339`, `completed_at` / `completed_at_rfc3339`),
  `duration_ms`, `outcome`, optional child `exit_code` and reason, and the
  sanitized/redacted command string bounded to 2048 bytes. A running
  placeholder is persisted before execution and updated on completion; a
  crash may leave an honest `running` record. Child stdout/stderr,
  environment and working-directory paths are never retained in history.
- **Sanitize before persistence.** Command text is sanitized through the
  shared conservative credential/terminal-control sanitizer before any
  history write: terminal escape/control sequences are stripped, known
  credential shapes (environment/JSON/YAML/URL/header/CLI-option/private-key
  forms) are redacted, malformed or unterminated sensitive values are
  suppressed through the line end, and the result is UTF-8-safely bounded.
  **Residual limitation:** this is a heuristic sanitizer, not a full DLP
  classifier; unknown or obfuscated secrets or non-matching free-form text
  may not be recognized and the conservative rules may over-redact benign
  text. History also re-sanitizes on read/display. No raw output is stored,
  so accidental output secrets cannot enter history. The sanitizer governs
  persisted history only; the raw command is still passed to bash for local
  execution and may be visible to local OS process inspection as with any
  local shell command.
- **Permission, concurrency and audit failure.** History and state files are
  verified as regular non-symlink files owned by the current user with no
  group/other permissions; wider modes, ownership mismatches, symlinks or
  corrupt JSON fail closed. Writers hold an exclusive kernel `flock` on a
  0600 lock file plus an in-process mutex and replace files atomically via
  temp-file + fsync + rename, so concurrent `mpm bash run` processes cannot
  corrupt JSON or lose updates. Before a command is started, a running
  attempt record must be written successfully; if the private directory,
  state or history cannot be verified or written, the command is refused
  and not executed (fail closed on audit failure). A post-execution audit
  write failure is reported distinctly and exits non-zero.
- **Inspection.** `history` is newest-first, defaults to 50 rows and accepts
  `--limit` 1..1000; JSON reports `count` (page rows), `limit`, `total`
  (stored rows) and `entries`. `status` is read-only and creates no files;
  it reports enabled state, history count/limit, bounds, and the
  local-only/no-privilege-elevation policy.

### 6.25 Restricted remote Bash for fixed Omega/project through gateway (issue #327)

Issue #327 adds one strict gateway operation, `omega_bash_run`, for the fixed
authenticated Omega identity/project (`omega` / `cpj-f2fe1ca0fc4475d6` /
`omega`). It is **separate from the local `mpm bash on|off` switch**: local
Bash enablement never enables remote Bash. Issue #330 hardens the privileged
helper so operator enablement and mandatory history are enforced **inside the
root helper**, even for a same-UID gateway peer calling `helper.sock` outside
the normal gateway flow: peer UID/GID authenticates only the gateway-service
transport and never confers operator authority. Volatile authorization state
lives in the root-owned helper directory `<worker_helper>/state`, while the
single authoritative redacted history lives in the separate durable
root-protected `remote_bash.history_dir` (default
`/var/lib/mpm-remote-bash-helper`): both are `0700` root-owned directories
with `0600` root-owned files (`state.json`/`mode.json`/`.lock` and
`history.json`/`.lock`) under owner/mode/symlink/parent checks, and
`history_dir` must not overlap `worker_helper`. Missing state is default-off
and missing mode state is default `sandbox`; corrupt/insecure state, mode or
history fails closed. Only the root local operator CLI can toggle
enablement/mode; no remote operation or socket peer can enable/disable/change
mode or change policy, permissions, limits or identity. Privileged local
remote-bash commands must be invoked from a root-owned staged executable,
never a user-writable release tree. Because authorization is volatile under the
operator's `worker_helper` path (conventionally `/run`) while history is
separate under `/var/lib`, authorization defaults off after reboot or loss of
runtime state while redacted history survives gateway/helper restarts and
host reboots.

```sh
sudo <staged-release>/bin/mpm-gateway remote-bash on|off|mode sandbox|home|status|history [--config PATH] [--json] [--limit N]
```

The root-owned staged `mpm-gateway` entrypoint is invoked directly: a
user-installed `mpm` on `PATH` is refused under sudo, and the delegating
`mpm gateway remote-bash ...` form is usable only from a root-owned staged
`mpm` whose sibling gateway matches the approved launch manifest (an
unadopted staged sibling is refused as ambiguous).

**Stable routine commands (issue #392).** Explicit helper provisioning also
installs a stable root-owned release-independent entry point
`/usr/local/bin/mpm-omega` (a multi-call copy of the verified release gateway
binary; `mpm-gateway omega ...` is the same alias) for routine local toggling
without release paths or a long config argument:

```sh
sudo mpm-omega on|off|status [--json]
```

`mpm-omega` defaults to the canonical root-owned policy
`/etc/mpm-gateway/remote-bash-helper.json` (O_NOFOLLOW/root-owned/private/
parent trust validation), resolves the canonical operator config through the
existing validated `managed.config_path` binding, and uses the root policy's
`remote_bash.worker_helper`/`history_dir` (never the operator-writable copy
for privileged state paths); explicit `--config PATH` selects only a
root-owned non-writable policy copy for staging/testing (user-writable config
refused). It requires root local-operator authority and a root-owned
non-writable trusted entrypoint/parent chain (no setuid elevation, no
passwordless sudo, no remote surface), and reuses the existing helper
operator controls (no second state implementation). `on` fails closed with
nonzero exit and unchanged state unless the trusted root policy and canonical
operator config validate, helper lifecycle readiness, mode validity and the
real runtime prerequisites/isolation probe are verified, and reports the
effective usable mode; if post-enable verification fails it rolls back to
disabled and reports the result (including any rollback failure). `off`
safely writes/confirms disabled state using the trusted root policy's state
paths even when approved workspaces, the canonical operator config,
prerequisites, mode or helper lifecycle fail (or reports already-default-off
when the volatile helper directory is absent), preserving mode, root policy
and durable history; `status` is read-only and reports blockers and
effective-disabled truthfully even when canonical config/workspace
prerequisites fail, along with enabled/mode/mode_valid/effective,
usable/ready/readiness and actionable helper-lifecycle remediation. Default
off+sandbox behavior and the independent `remote-bash mode sandbox|home`
control are preserved. Upgrade and rollback refresh both the helper binary and
stable `mpm-omega` entry point through the existing verified `remote-bash
provision|refresh` workflow; missing/stale helper or `mpm-omega` entrypoint
(including unsafe owner/mode or digest failure) is an actionable diagnostic.

The operator owns a strict optional gateway config block
(`remote_bash`) containing the dedicated restricted OS identity, the
operator-approved workspace labels/paths and fixed limits. `mpm gateway
doctor` reports prerequisite blockers when the block is configured. Example:

```json
"remote_bash": {
  "identity": {"name": "mpm-remote-bash", "uid": 64100, "gid": 64100},
  "worker_helper": "/run/mpm-remote-bash-helper",
  "history_dir": "/var/lib/mpm-remote-bash-helper",
  "approved_workspaces": [{"name": "mpm", "path": "/home/v/projects/mpm"}],
  "limits": {
    "default_timeout_seconds": 30,
    "max_timeout_seconds": 600,
    "max_output_bytes": 4096,
    "max_command_bytes": 2048,
    "max_memory_bytes": 2147483648,
    "max_file_bytes": 67108864,
    "max_open_files": 256
  }
}
```

The remote operation accepts only `workspace` (an operator-approved label, not
a path) and bounded `command` (1..max command bytes; NUL and disallowed control
characters refused). Every override of project/sender/address/owner/identity/
uid/gid/enabled/policy/permissions/limits/timeout/output/path/approved
workspaces is refused before execution. There is no remote status/config/
history/enable/disable operation; history and status are local-operator-only.

**Operator prerequisites and fail-closed blockers.** The operator must
provision a dedicated restricted non-root, non-login OS identity distinct from
the invoking host user (for example a system account with shell
`/usr/sbin/nologin`), install bubblewrap with user namespaces enabled, list
only approved real non-symlink workspace directories writable by that dedicated
identity, install a **root-owned** helper executable from a verified
release staged under a root-owned non-writable tree (the entrypoint and
release/staging tree must be root-owned and not group/other-writable; a
user-writable release is refused even if its binary and manifest are rewritten
together) in a root-owned non-substitutable path, keep the strict gateway
policy in a **root-owned** config file outside operator-writable directories
(mode `0600`/`0644`, no group/other write, root-owned non-symlink parent
chain; e.g. `/etc/mpm-gateway/remote-bash-helper.json`), and run the
privileged helper as root. The supported explicit root lifecycle verifies the
trusted release tree and manifest, installs/refreshes the canonical
root-owned helper binary (`/usr/local/libexec/mpm/mpm-gateway`) and stable
`/usr/local/bin/mpm-omega` entry point, creates a root
policy copy only when absent (preserving an existing valid root policy),
renders the root systemd unit with actual paths, enables/restarts the unit
and reports diagnostics; it never auto-elevates privileges:

```sh
sudo /opt/mpm/release/<rev>/bin/mpm-gateway remote-bash provision --config <gateway.json> \
  [--allowed-uid <gateway-service-uid> --allowed-gid <gateway-service-gid>] [--json]
sudo /opt/mpm/release/<rev>/bin/mpm-gateway remote-bash refresh --config <gateway.json>
```

Missing/stale helper binary, missing/stale `mpm-omega` entry point,
missing/disabled root unit and unit/path mismatch
are detected with actionable remediation in `mpm gateway doctor`, status and
`mpm status`; after a release update or rollback, rerun `refresh`. The helper itself runs
as root (manual fallback: `mpm-gateway _remote-bash-helper --config
<root-owned-host-gateway.json> --allowed-uid <gateway-service-uid>
--allowed-gid <gateway-service-gid>`).

`remote_bash.worker_helper` names the helper's dedicated volatile directory
(for example `/run/mpm-remote-bash-helper`): it must be a real non-symlink
root-owned directory in a root-owned non-writable parent chain (no group/other
write; world-execute/traverse for the gateway peer, e.g. `0755`/`0711`). It
contains `helper.sock` (root helper; socket owned by the gateway service
identity, mode `0600`, peer `SO_PEERCRED` checked only as transport
authentication) and `state/` (`0700` root-owned; `state.json` and `.lock`
`0600` root-owned). `remote_bash.history_dir` names the separate durable
root-owned `0700` history directory (default
`/var/lib/mpm-remote-bash-helper`; provision it with the operator step
`sudo install -d -o root -g root -m 0700 /var/lib/mpm-remote-bash-helper` and
never inside `worker_helper`); it contains `history.json` and `.lock`
(`0600` root-owned) and is not bound into the gateway sandbox. The helper
validates ownership, modes, symlink status and parent paths of its config, own
executable, bubblewrap/bash/id executable dependencies, passwd database,
socket/helper directory, volatile state and durable history on startup and
every request; unsafe prerequisites are refused consistently by run, status
and doctor. The helper never trusts caller-supplied
identity, workspace paths, enablement or limits: it re-reads the root-owned
config per request and refuses root/nobody, login-shell, gateway-uid/gid or
mismatched identities. The trusted launcher also validates the helper
directory trust shape, binds the `worker_helper` directory into the outer
gateway boundary at `/run/mpm-remote-bash-helper`; approved workspaces are
bound at stable `/workspaces/<label>` paths and the worker policy is rewritten
to those sandbox paths. The helper config is a root-owned copy of the policy;
the gateway's operator-editable config may remain readable by the gateway
service, but the privileged helper never trusts a gateway-writable path.

**Host-kernel identity enforcement.** The unprivileged gateway worker cannot
switch host UID/GID itself. Every probe and command goes through the helper,
which revalidates the trusted root-owned paths, operator state and protected
history, then starts a restricted handshake worker with
real/effective/saved/fs host UID/GID set to the configured dedicated identity
(no supplementary groups). The worker verifies its actual host
`/proc/self/status` UID/GID fields, signals the helper, the helper
independently reads `/proc/<pid>/status` and verifies all UID/GID fields equal
the dedicated identity, and only then releases the worker to exec the nested
bubblewrap sandbox as that same host identity. The probe additionally creates a
host-visible file under the approved workspace and verifies its host-observed
owner UID/GID equals the dedicated identity; namespace-only UID mapping is
never accepted as proof. Each attempt verifies the configured identity against
`/etc/passwd` (matching name/uid/gid, restricted non-login shell, never host
uid/gid or root/nobody) and requires the helper probe plus host ownership
proof. A missing/invalid identity, missing helper directory/socket, helper
refusing the gateway service uid/gid, unverifiable host ownership, failed
probe, missing workspace, unsafe trusted path/mode/owner or any configuration
mismatch fails closed in run, status and doctor with `identity_unavailable` /
`isolation_unavailable` / `workspace_not_approved` / `config_invalid` and
never falls back to executing as the host or gateway user.

**Helper protocol and independent enablement.** The helper serves only
`validate` (static trust/state/history check plus the real runtime
identity/isolation/ownership probe, which always runs even while disabled and
is read-only: it writes no history/state, never enables anything and accepts
no caller command; status and doctor therefore never claim verified
readiness from a skipped probe), `probe` (runtime identity/isolation probe
requiring enabled state) and `run`. For every `run` the helper independently
checks the
root-owned state file, rejects missing/disabled/invalid authorization, records
refusals/failures/timeouts, writes the protected running attempt record before
any child execution (fail closed if that audit write fails), revalidates
trusted config/paths and state immediately before spawning, polls the state
during execution, and updates the same attempt record in place exactly once
(no duplicate records). Commands are sanitized/redacted before persistence;
stdout/stderr are never stored; the history is bounded to 1000 entries. Direct
same-UID socket peers can execute only through the same enabled state and
mandatory audited path, cannot issue operator control operations, and are
cancelled on disable just like gateway calls.

**Isolation and bounds.** In the default sandbox the nested sandbox runs as
the dedicated host identity and uses `bwrap --unshare-all --die-with-parent
--clearenv --new-session` with minimal read-only `/usr`, `/lib`, `/lib64`,
`/etc`, `/bin`, `/sbin`, only the selected workspace at `/workspace`, tmpfs
`/tmp`, `/proc`, `/dev`, explicit uid/gid and a minimal PATH/HOME/TMPDIR/LANG
environment (no host credentials, control plane, network or unapproved paths).
Home mode adds only the validated operator home (read-write) and operator
UID/GID as described above while keeping the same unshared/cleared/capability-
free boundary. Fixed operator limits bound wall-clock
timeout (default 30s, hard max 3600s), combined stdout+stderr output
(default 4096 bytes, validated against the gateway response cap so worst-case
JSON escaping cannot exceed it), command size, CPU seconds, virtual memory,
file size and open files; process-count `RLIMIT_NPROC` is deliberately not
used because it would count the shared host service user's processes. Output
is returned bounded to the remote caller and never persisted. No shell is
executed unless the pre-execution private history record is written
successfully (audit failure fails closed). Timeout/cancellation/disable sends
SIGTERM to the sandbox process group, then SIGKILL after a short grace period,
and `--die-with-parent`/nested PID namespace teardown plus process-group
cleanup removes descendants.

**Disable kills active work.** `sudo <staged-release>/bin/mpm-gateway
remote-bash off` atomically writes the disabled, root-owned state file; the
root helper polls that state
during every active probe/command execution and cancels the process
group and descendants (SIGTERM then SIGKILL), blocking new runs and marking the
active attempt cancelled with reason `disabled`. Gateway/worker restart with
missing state stays off; a crash of the gateway parent closes the helper
connection and the helper kills the sandbox process group;
`--die-with-parent`/nested PID namespace teardown removes descendants.

**Private redacted history and metadata-only audit.** The helper-owned
durable `<history_dir>/history.json` (for example
`/var/lib/mpm-remote-bash-helper/history.json`; separate root-owned 0700
directory with 0600 file, owner/symlink/mode/parent checks, flock + mutex +
atomic temp+fsync+rename) is the single authoritative history for normal
gateway and direct-helper requests. It retains the newest 1000 attempts across
gateway/helper restarts and host reboots, oldest entries trimmed first on
write, including successes, failures, refusals, timeouts and disable
cancellations, with UTC timestamps, outcome, optional exit code/reason,
workspace label, bounded redacted command text and output
byte count/truncation metadata. Only root (the privileged helper and the
root/sudo local operator CLI) can read it; the gateway service identity, a
same-UID socket peer and the restricted dedicated identity cannot traverse or
read the root-only directory, and the outer sandbox does not bind it. Stdout/
stderr, environment, output paths and raw output are never stored. Commands
are sanitized before persistence through the conservative
credential/terminal-control sanitizer (heuristic; may miss unknown/obfuscated
secrets and may over-redact benign text). Gateway audit adds only the
allowlisted metadata outcome `remote_bash_run`; no command, output, workspace
path, environment or raw error text is logged. Existing gateway security
boundaries (sealed launcher, outer bubblewrap, fixed identity, metadata-only
audit, pinned backend) are preserved; approved workspace binds are explicit
operator configuration and the remote command cannot see the gateway state,
database, audit log or other workspaces. A same-UID gateway peer has no
history read path and cannot read or modify the root-owned history directory
or files.

**Operator-only sandbox|home mode switch (issue #377).** Two independent
root-operator controls gate execution: existing `remote-bash on|off`
(`state.json`, default off) and `remote-bash mode sandbox|home`
(`mode.json`, default sandbox when absent, strict decode/version/owner/mode/
parent checks, atomic write under the state lock, volatile under
`worker_helper/state`). Clean stop/reboot clears `/run` so both reset to
off+sandbox; helper/gateway restarts preserve them; durable history survives.
Invalid/unknown/corrupt/unsafe/version-mismatched mode state fails closed for
run/status/doctor (`state_invalid`), never falling back to sandbox. Switching
mode cancels active probes/commands and descendants (SIGTERM then SIGKILL,
history reason `mode_changed`); switching back to `sandbox` restores the exact
restricted argv/identity/behavior with no home bind. The remote
`omega_bash_run` schema is unchanged (no remote mode/identity/path/enable
control).

`mode home` preflights and later revalidates the sole home target derived
only from the root helper's `--allowed-uid/--allowed-gid` and root-owned
`/etc/passwd`: matching non-root/non-nobody login account and gid, real
non-symlink home directory owned by that uid:gid, clean absolute path not
`/`/`/nonexistent`, and not overlapping trusted/system/state/history/helper
paths. Any failure refuses with `home_access_unavailable` and status/doctor
blockers; it never executes. Home mode retains the dedicated restricted
identity config (for sandbox/reversibility), host-kernel `/proc` identity and
mode-appropriate probe-file ownership checks (sandbox mode verifies a
disposable workspace probe file; home mode verifies a disposable operator-home
probe file, while the approved workspace remains bound at `/workspace` and may
be inaccessible when owned by the dedicated sandbox identity), and nested
bubblewrap isolation: same
`--unshare-all --die-with-parent --clearenv --new-session`, read-only
`/usr`,`/lib`,`/lib64`,`/etc`,`/bin`,`/sbin`, selected workspace at
`/workspace`, plus the validated operator home bound read-write at the same
path, running under the validated operator UID/GID (empty supplementary
groups, no network, no `/run`/privileged IPC, no inherited credentials,
`no_new_privs`, zero capabilities, no root/setuid elevation), with unchanged
time/output/memory/file/open bounds and mandatory root-owned redacted history.
Each history record and gateway audit carries a bounded `mode`
(`sandbox|home`) where known (old history without mode remains readable);
status/doctor report `enabled`, `mode`, `mode_valid`, `effective`
(`disabled|sandbox|home`), `mode_updated_at[_rfc3339]`, current mode blockers
and home target identity, and always run the mode-appropriate real probe even
while disabled. `effective` reports `sandbox|home` only when execution is
enabled and prerequisites plus the real probe are verified; otherwise it
remains `disabled` while blockers distinguish identity, workspace, home and
isolation failures. Failed probes clean up their disposable files and report
bounded diagnostics.

**HOME exposure and indirect-elevation limits.** Home mode intentionally
grants the remote command read/write access to all operator-user
readable/writable home files, including configuration, credentials, keys,
shell history/rc, `.ssh`/`.gnupg`, gateway config/tunnel runtime key, the MPM
repository/database/releases and audit/log files; the earlier "no credentials/
gateway DB/audit" containment claim does not hold in home mode. Omega can also
modify operator-writable startup/config/user-unit files that take effect later
as the operator. Kernel credentials/no_new_privs/userns prevent direct
privileged escalation inside the sandbox, but indirect elevation cannot be
structurally guaranteed: any later operator action that executes a
user-writable file as root (for example `sudo` on a user-writable release,
script, binary or PATH-resolved `mpm`) could execute Omega-influenced code.
Privileged commands therefore require a verified root-owned, non-writable
staged executable/release under sudo; never run a user-writable release or
PATH entry as root.

**Exposure gate.** Existing gateway configs with explicit
`permitted_operations` lists do not gain `omega_bash_run` automatically;
`setup` writes all 31 operations (including `omega_logs` from §6.28), while `setup --adopt-release` preserves an
existing list. After an approved release installation the operator adds
`omega_bash_run`, configures `remote_bash` including the privileged
host-identity helper service, runs `mpm gateway doctor`, and restarts the
gateway. No live enablement, account, gateway config, service, connector or
activation change is performed by the implementation.

### 6.26 Omega durable working-context continuity (issue #336)

Issue #336 adds a narrow, fixed-scope Stage-2 reader/writer over the existing
Stage-1 Project-Scoped Continuity tables (`continuity_threads` and
`continuity_checkpoints`): no new table, column, migration, datastore or
generic continuity API. Omega keeps one bounded rolling current checkpoint for
the fixed institutional thread `project_id=cpj-f2fe1ca0fc4475d6`,
`agent_id=omega`, focus `omega-current-context`. The fixed project must already
exist (operator-owned); first replacement lazily creates only the fixed thread
inside the transaction. Caller-supplied project/agent/thread overrides are
refused; reads never create a project, thread or checkpoint.

**Backend tool `mpm_continuity`.** Two actions only:

- `read` (non-consuming): returns the thread's current checkpoint named by
  `continuity_threads.last_checkpoint_id`, revision, thread state, writer
  metadata, created/age seconds and size bytes. Older checkpoints remain
  append-only history and are never returned as current.
- `replace`: requires `expected_revision` (CAS against
  `continuity_threads.revision`; 0 initial) and `idempotency_key` (1..128
  bytes), plus typed bounded content: `objective` (<=200 bytes),
  `verified_baseline`, `active_commissions`, `next_actions`,
  `authority_references`, `blockers`, `evidence_references` and optional
  `hypotheses`. Array/reference/commission caps apply and total canonical JSON
  content is capped at **4096 bytes**; oversize input is refused explicitly
  (`oversize`) and never silently truncated. The 500–1000 token range is a
  guideline, not a truncation target. References must be allowlisted `mpm://`
  pointers (`memory|work|lesson|theory|blob|assignment|handoff|decision|evidence`)
  or absolute `https://` URLs. `active_commissions` entries are typed:
  `status` plus optional `message_id`, `receipt`, `idempotency_key`, `target`,
  `reply_to`, `subject`, `body`, `reason`, `reference`, `model`, `variant`;
  each entry needs `message_id`, `receipt` or `idempotency_key`; all fields
  must be valid UTF-8 without control characters. Pending recovery entries
  require a status-specific minimally sufficient replay envelope validated
  identically by backend and gateway: `pending_send` requires
  `idempotency_key`, `target`, `subject` and a `body` or `reference` (and may
  not carry `reply_to`/`message_id`/`receipt`/`reason`/`model`/`variant`);
  `pending_reply` requires `idempotency_key`, `reply_to` and a `body` or
  `reference`, with optional `subject` (and may not carry `target`/
  `message_id`/`receipt`/`reason`/`model`/`variant`); `pending_activation`
  requires `idempotency_key`, `target`, `message_id` and `reason`, with `model`
  and `variant` supplied together or both omitted (and may not carry
  `reply_to`/`receipt`/`subject`/`body`/`reference`). Pending `pending_send`
  and `pending_reply` `reference` values are restricted to the
  correspondence-replayable allowlist (`memory`, `work`, `lesson`, `theory`,
  `blob`, `assignment`, `handoff`, or `https://`); `decision`/`evidence`
  pointers remain valid only as context-only references
  (`authority_references`, `evidence_references` and non-pending commission
  references).
  `pending_activation` `target` must match the activation target grammar
  (`[A-Za-z0-9][A-Za-z0-9_.-]{0,63}`) and clear the case-insensitive reserved
  `omega` check; recipient/target allowlists and activation policy/provenance
  remain action-time authority checks. Pending envelope field validation is a
  replay-safe subset of the actual gateway send/reply/activation field
  validation (types, byte bounds, trimming, formats, optional combinations,
  reserved labels). Partial, contradictory, whitespace-only or invalid UTF-8
  fields are refused.

**Atomicity, CAS and idempotency.** Replace runs in one transaction: insert
one new checkpoint (recording the pre-increment revision and supersedes
pointer), update the thread pointer/revision with
`WHERE ... revision = expected_revision` and read back both rows before
commit; any mismatch rolls back. The checkpoint id is deterministic from
`thread_id + NUL + idempotency_key` (`ck-<16 hex>`), which provides retry-safe
idempotency without a new column: an identical retry after a lost response
returns the original checkpoint id/revision with `duplicate:true` and writes
nothing; reusing the key with different content/expected revision is
`idempotency_conflict`; a stale expected revision is `revision_conflict`.
Both conflicts carry typed `current_revision`, `current_checkpoint_id` and
`current_age_seconds`; concurrent writers have exactly one winner. Writer
metadata (`mpm_session_id`, `framework_session_id`, `actor_kind`,
`framework_name`, `model_name`) is recorded on the checkpoint row.

**Gateway operations.** Two strict reviewed operations extend the exact
allowlist; identity comes only from trusted launch configuration and
caller-supplied identity/thread fields or unknown fields are refused before
any backend call:

- `omega_working_context_read` — no arguments; maps to `mpm_continuity/read`
  with the fixed trusted project/agent.
- `omega_working_context_replace` — arguments `expected_revision`,
  `idempotency_key`, `objective`, and optional bounded arrays/typed
  commissions; maps to `mpm_continuity/replace` with fixed identity. Input is
  bounded by the gateway request cap and the 4096-byte content cap; output is
  bounded by the response cap. Gateway audit records only metadata outcomes
  `working_context_read` / `working_context_replaced` (operation, tool/action,
  timings, byte counts, OK/refusal category) and never context content,
  objectives, bodies, references, keys, checkpoint ids or raw backend refusal
  detail. The replace operation is annotated non-read-only, non-destructive
  and idempotent; read stays read-only.

**Truthful mutating transport outcome.** A transport/backend error or
post-dispatch cancellation on a mutating call (`omega_working_context_replace`,
`omega_compaction_dispose`, `omega_pigeonhole_send`, `omega_pigeonhole_reply`,
`omega_pigeonhole_ack`, `omega_activation_request`) may occur after the commit
succeeded. The gateway
reports these distinctly as an **unknown outcome** (audit category
`backend_outcome_unknown`) and instructs the caller to retry the exact same
request with the same idempotency identity (idempotency key, the same
`message_id` for `omega_pigeonhole_ack`, or the same `wake_id` for the fixed
compaction-wake path) and never mint a new one; it does
not call them a confirmed refusal. Structured backend `success:false` envelopes
remain confirmed refusals with no durable write, and read-only backend
failures remain bounded `backend_unavailable` refusals.

**Recovery, write-through and reconciliation.** Working context is
informational state, never authority: operator directives, commissions,
activation provenance/ledger, assignment/work state and scope checks remain
authoritative, and stale context cannot grant a commission, activation, merge
or launch. Write-through happens at meaningful transitions (commission received
or accepted, plan/decision change, verified baseline change, report/review/
activation receipt, authority/constraint change, blocker appears/resolves, and
before likely context loss), not every turn. For an outgoing side effect, write
a durable checkpoint intent (`pending_send` / `pending_reply` /
`pending_activation`) carrying the exact stable idempotency key and retry
envelope before acting. Recovery after a crash or lost response proceeds in
this order:

1. `read` returns the current checkpoint only; inspect pending entries. The
   persisted intent is informational, not authority.
2. Reconcile live evidence and independently established operator authority
   from authoritative sources (operator directives/decisions/approvals,
   assignment/commission state, scope, trusted recipient allowlist, registered
   orientation, current activation policy/armed choices, provenance message
   state, and live MPM/GitHub evidence) **before any potentially mutating
   replay**. Stale, revoked, ambiguous or unproven authority blocks fresh
   action: record a blocker and keep the intent unresolved; do not replay it.
3. Classify outcome separately from authority: a known committed outcome
   proven by live read-only evidence (durable message id or activation
   receipt/status) is recorded as resolved without replay; an unresolved
   transport result keeps the stored exact key with no new key minted. An
   idempotent replay is a potentially mutating call, not a read: it may create
   a new side effect if the original did not commit. It is permitted only
   after step 2 establishes current authority. If the existing interface
   cannot discover the outcome without risking a new unauthorised action, keep
   the intent unresolved pending authorised reconciliation.
4. Only after live reconciliation and current authority, replay the exact
   stored operation with its exact stored envelope/key. Pigeonhole send/reply
   and activation request return the original `msg-` / `req-` receipt with
   `duplicate:true` and create no duplicate operation; conflicting key reuse is
   refused.
5. Replace the checkpoint with resolved ids/status and surface unresolved drift
   as a blocker; never infer authority from stale text. The current `read`
   returns only the newest checkpoint; superseded checkpoints remain
   append-only audit history.

**Non-goals and deployment.** No live context/policy/registry mutation, install,
service restart, provisioning or activation-limit change is performed by
implementation. Existing explicit `permitted_operations` allowlists do not gain
the two new operations automatically; after an independently reviewed release
installation the operator adds `omega_working_context_read` and
`omega_working_context_replace`, runs `mpm gateway doctor`, restarts the
gateway, refreshes the connector/plugin tool schema from gateway `tools/list`,
and runs an operator-approved recovery smoke test. Rollback removes the two
operations and restarts; created checkpoint rows remain harmless append-only
history and Stage-1 tables require no migration.

### 6.27 Fixed-Omega remote epistemic-compaction wake disposition (issue #347)

Issue #347 closes the observed gap where remote Omega received the timely
nightly `cron:epistemic-compaction` wake but the gateway connector exposed
neither a compaction operation nor a wake lifecycle path to disposition it. It
reuses existing host machinery: the scheduled `epistemic-compaction` task still
only injects/delivers the wake (the scheduler never compacts), the canonical
`epistemic_pressure_v` gauge and `CompactEpistemologyDrain` keep owning the
pressure gate, stop taxonomy and PENDING lesson proposals, and the existing
`scheduled_wakes` row/metadata owns the wake and its disposition receipt. There
is no new scheduler, table, column or migration.

#### Backend fixed-scope actions on `mpm_system`

- `compaction_wake_status` — read-only. Requires the fixed
  `project_id=cpj-f2fe1ca0fc4475d6` and `agent_id=omega` identity arguments;
  overrides are refused. Returns the canonical pressure gauge
  (`raw_count`, `lesson_count`, `deferred_count`, `actionable_pending`,
  `ratio`, `threshold`, `exceeded`, `last_compacted_at`) plus a bounded
  newest-first list of recent `cron:epistemic-compaction` wakes with their full
  `wk-<32 hex>` ids, target time, age/overdue seconds, stale flag (>24h), fired
  state and any durable disposition summary. It never folds, acknowledges,
  retires or compacts a wake (the normal opportunistic fold on the MCP response
  path is unchanged).
- `compaction_wake_dispose` — requires the same fixed identity arguments, an
  exact `wake_id` (`wk-<32 hex>`), and optional `max_batches` (1..8, default
  **5**; the existing semantic-stage budget). `force` is structurally absent
  and always false; no caller field can set it. The row must carry reason
  `cron:epistemic-compaction`, metadata `kind=cron` and
  `task_id=epistemic-compaction`; corrupt metadata or disposition is refused
  untouched. A wake older than **24 hours** is stale: it is retired with reason
  `obsolete` and **never compacted** — `outcome=stale_retired`, a durable
  receipt under metadata key `remote_compaction_disposition` preserving all
  existing keys (`kind`, `task_id`, `directive_id`, `expired`); a still-pending
  row is also marked `fired=1` with `fired_by=wake-resolver`, while an
  already-delivered row keeps its fold `fired_at`. A timely wake runs **one**
  `CompactEpistemologyDrain(force=false, max_batches)` invocation: the existing
  pressure threshold gate stops below-threshold work without synthesis; the
  drain records each synthesis as a **PENDING** `lesson_proposals` row
  (`lessons_created` stays 0; no promotion); it stops on the first
  non-continuing stop reason and reports truthful `drain.{stop_reason,
  skipped_reason, batches_processed, raw_processed, proposals_created,
  raw_remaining, actionable_pending, semantic_stages_spent, rows_deferred,
  raw_deferred, proposal_ids, failed_batch, failure_reason}`. `outcome` is
  `completed` (`stop_reason` no_work/completed), `stopped`
  (`threshold_reached`/`max_batches_reached`), `failed` (`failure`, with bounded
  `failure_reason` and partial counts), `stale_retired`, or `in_progress`.

Replay safety: before any synthesis, the disposition writes and commits an
`in_progress` claim (CAS on the row metadata) and reads it back; the final
receipt is written in a second transaction under the same claim token and read
back. Repeating the exact `wake_id` returns the stored receipt with
`duplicate:true` and never drains again; an interrupted or concurrent claim
returns truthful `outcome=in_progress` rather than retrying, so no duplicate
drain or retry loop exists. A first response has `duplicate:false`. The
dispose action's top-level `success:true` means the disposition receipt was
durably recorded; inspect `outcome`/`drain.stop_reason` for the compaction
result (a recorded `outcome=failed` is not a transport refusal).

#### Gateway operations

Two strict reviewed operations extended the exact allowlist at this slice (30 operations total
with the prior 28; 31 with §6.28 `omega_logs`):

- `omega_compaction_status` — no arguments; maps to
  `mpm_system/compaction_wake_status` with the fixed trusted project/agent.
  Audit outcome `compaction_status`.
- `omega_compaction_dispose` — required `wake_id` (`wk-<32 hex>`) and optional
  `max_batches` (1..8, default 5); maps to
  `mpm_system/compaction_wake_dispose` with the fixed trusted project/agent.
  Caller-supplied project/agent/identity/force/scope/unknown fields are refused
  before any backend call. It is classified mutating (non-read-only,
  non-destructive, idempotent): a backend/transport error or post-dispatch
  cancellation reports `backend_outcome_unknown` instructing exact-retry with
  the same `wake_id` (never another id). Audit outcome `compaction_disposed`
  is metadata-only and never logs pressure/wake payloads, proposal ids,
  failure text or wake metadata.

There is no generic Bash, project/identity override, force=true, generic
compact, requeue-deferred/operator promotion, arbitrary wake list/resolve,
scheduler takeover, live config/install/activation change or wider authority.

**Supported remote workflow.** (1) On a delivered `cron:epistemic-compaction`
wake (or when checking what is pending), call `omega_compaction_status`; use
the returned full wake id matched by the delivered notification's id prefix,
reason and overdue age. (2) Call `omega_compaction_dispose` with that exact
`wake_id` (omit `max_batches` for the documented default 5). (3) Inspect
`outcome` and `drain.stop_reason`/remaining backlog; a stale wake is already
retired without compaction. Do not retry a non-continuing stop reason inside
the same wake. (4) If the response was lost or the transport reported an
unknown outcome, repeat the exact same request with the same `wake_id`; the
recorded receipt returns with `duplicate:true` and no second drain runs.
(5) `omega_compaction_status` readback shows the durable disposition summary.

**Operator enablement (separate).** Existing explicit `permitted_operations`
allowlists do not gain these operations automatically; `setup` writes all 31
reviewed operations (including `omega_logs`). After an operator-approved release installation, the
operator backs up the gateway config, adds `omega_compaction_status` and
`omega_compaction_dispose` to `permitted_operations` (the same explicit
exposure gate as prior slices), runs `mpm gateway doctor`, restarts the
gateway, refreshes the connector/plugin tool schema from gateway `tools/list`,
and runs a read-only status check before the first disposition. Rollback removes
the two names and restarts; stored receipts on wake rows are harmless audit
metadata and require no schema change.

**Remaining remote limitations.** The gateway's `backend_timeout_ms` bounds the
synchronous drain; a timeout is an unknown outcome, leaves the durable
`in_progress` claim, and is deliberately not auto-retried. `status` returns only
the newest bounded wake list (10) and disposition summaries, while the full
receipt lives in the dispose envelope/wake metadata. The path still requires
the existing model provider for synthesis and an operator-exposed gateway
operation; it does not add `read_wake_context`/cluster triage (#338 F1),
activation-monitor changes (#349), wake-rendering changes (#352), scheduled
cleanup, or automatic lesson promotion.

### 6.28 Unified read-only diagnostic logs (issue #381)

Issue #381 consolidates **access**, not physical storage: existing logs remain
where they are, with their existing retention and authority unchanged. One
read-only projection (`internal/core/logs`) normalizes safe metadata from a
fixed source registry and backs three surfaces. There is no new daemon, no new
log database, no schema migration and no background cleanup. Reads never
write, rotate, purge, append or create a database/JSONL file.

**Fixed source registry.** Source names, scope and access are fixed; callers
never supply paths, journal units, agent selectors or arbitrary backends.
`scope` is `host`, `project` or `local`. Each response reports a truthful
per-source status (`ok`, `empty`, `unavailable`, `denied`, with a stable
reason code) so missing permission, corrupt input, missing configuration or
intentional exclusion is never silently omitted:

| Source | Storage reused | Gateway `omega_logs` |
|---|---|---|
| `audit` | `system_audit_log` metadata (level/component/event_code/sanitized message; no stack or raw context) | allowed as sanitized host metadata |
| `watchdog` | `watchdog.jsonl` + `.gz` rotations metadata and sanitized detail/error (no previews or SQL values) | allowed as sanitized host metadata |
| `invocations` | `tool_invocations` dispatch metadata + sanitized error | scoped to the gateway backend session and fixed-project activation sessions |
| `activation` | `activation_requests` / `activation_attempts` / `activation_occupancy` ledger metadata including persisted `failure_class`/`failure_code`/`failure_source`/`timeout_status`/`timeout_evidence`; occupancy agent derived only from a linked fixed-project attempt/request requester | fixed Omega project only; legacy rows without persisted diagnostics report `timeout_status=unavailable` and `terminal_class` from existing state, never inferred from elapsed silence |
| `gateway` | gateway metadata-only audit JSONL (existing allowlisted fields) | merged by the gateway-local handler |
| `coordination` | bounded workspace `coordination/history.json` (project-scoped) | fixed Omega project only |
| `mirror` | `mirror.jsonl` journal metadata only (`op`/`id`/`collection`/`digest`/`reason`; **no preview**) | denied (`operator_only`) |
| `update` | `update-history.jsonl` metadata only (no paths/backup dirs/fingerprints/detail) | denied (`operator_only`) |
| `scheduler-journal`, `gateway-journal`, `monitor-journal` | fixed user units `mpm-scheduler.service`, `mpm-gateway.service`, `mpm-activation-monitor.service` via bounded `journalctl --user -u UNIT -n 501 --no-pager` (newest 500 retained; older-tail overflow reported as `truncated`), redacted line-by-line | denied (`journal_local_only`); local CLI only |
| `bash-local`, `bash-remote`, `transcripts` | not exposed (commands/privileged helper history/transcripts remain on their existing surfaces) | denied with explicit reason |

**Projection, redaction and bounds.** Every displayed free-text/metadata field
passes the shared `safetext` redaction and is UTF-8/byte bounded. Allowlisted
fields only: raw command/output, stack traces, raw audit context, mirror
previews, mail bodies/subjects, checkpoint content, transcripts, arbitrary
paths and secrets are never copied into the unified response. Filters are
`source`, minimum `severity` (`debug|info|warn|error|critical`), `since`/`until`
(epoch seconds or RFC3339; default last 24h), exact `session`, `limit`, and
opaque keyset `cursor`. Ordering is deterministic newest-first
`(ts desc, source asc, id desc)`; a cursor encodes only `(ts, source, id)`,
its timestamp is canonicalized to the stored UTC nanosecond form, and invalid
cursors/unknown sources are refused. File-backed, journal and gateway-local
sources collect every candidate in their bounded scan before applying the
unified order, so same-timestamp ties paginate without gaps or duplicates; a
bounded scan/read that omits candidates reports `truncated` truthfully.
Missing required project/agent/session provenance fails closed per source and
scope (project-scoped records require exact fixed project/agent equality when
filtered; exact session equality includes absence); host metadata sources
(`audit`/`watchdog`) may omit project/agent while preserving that host
distinction, and no agent identity is invented. Responses carry `has_more`,
`next_cursor`, `truncated`, `read_only:true`, and per-source
`status`/`reason`/`returned`. The byte cap is hard: trimming uses cursor
continuation, and a single entry that would exceed `max_bytes` is field-bounded
and marked `truncated` rather than returned oversized. Oversized gzip
rotations retain their newest tail bytes (matching plain files), not the oldest
prefix. Activation subquery failures report `unavailable`
(`partial_query_failed`) truthfully instead of `ok`. Audit timestamp filters
use the same mixed-format epoch expression as audit retention/query so legacy
`system_audit_log.created_at` text timestamps and new integer epochs are both
handled; new audit and cluster-counter writes persist integer epoch seconds.

**Local CLI `mpm logs`.** Read-only unified local operator view:

```bash
mpm logs [--source <name|all>]... [--severity <min>]
         [--since <rfc3339|epoch>] [--until <rfc3339|epoch>]
         [--session <exact-id>] [--limit N] [--cursor <opaque>] [--json|-j]
mpm logs --sources
```

`--limit` defaults to 50 (max 500). Local operator access includes the
metadata-only `mirror`/`update` sources and the three fixed journal tails; no
caller-selected path/unit exists. `--sources` lists the fixed registry and
access policy without printing filesystem paths. Existing commands
(`mpm audit`, `mpm ops logs`, `mpm scheduler logs`, `mpm gateway logs`,
`mpm bash history`, `mpm activation monitor`, `mpm dashboard`) remain
unchanged.

**MCP/backend action `mpm_system action=logs`.** The same `internal/core/logs`
query backs the strict `mpm_system` action (`source`/`sources`, `severity`,
`since`, `until`, `session`, `limit` 1..100 default 25, `cursor`,
`project_id`, `agent_id`). It defaults to no journals and no local-only
sources. In gateway backend context (`framework=mpm-gateway`) project/agent are
fixed to `cpj-f2fe1ca0fc4475d6`/`omega`, foreign project overrides are refused,
foreign session filters return `denied` (`session_not_in_scope`), and the
backend result is capped at 16 KiB — below the 20,480-byte default MCP
output-policy spill threshold — so log reads do not recursively spill into a
blob pointer envelope.

**Gateway operation `omega_logs`.** One strict read-only operation in the
exact allowlist (31 operations with #347/#381) uses the existing gateway
authenticated transport, strict policy translation and metadata-only audit
(`outcome=logs_read`). It accepts only `source`, `severity`, `since`, `until`,
`session`, `limit` (1..25, default 25) and `cursor`; caller-supplied project,
agent, sender, path, unit, journal, backend, tool, workspace or max-byte
overrides and unknown fields are refused before any backend call. Fixed
identity/project comes from trusted config. The gateway-local handler calls
the backend with fixed identity and one extra candidate, merges its own
metadata-only audit JSONL with backend sources under the shared cursor, drops
defensively any foreign-project/foreign-agent/out-of-scope/non-allowlisted
source entry with truthful source status (missing required project/agent or
session provenance is `missing_required_provenance`; foreign/out-of-scope
content is `foreign_scope_omitted`; exact session equality includes absence),
and trims entries so the **complete** gateway envelope stays below both the configured
response limit and 16 KiB (below the MCP spill threshold and the 32 KiB
gateway ceiling). Cursor continuation is preserved across byte trimming; there
is no partial entry and no recursive spill. Existing explicit
`permitted_operations` lists are not auto-widened: the operator adds
`omega_logs` explicitly and restarts after an approved release.

**Coordination history and #379.** The reader integrates the fixed
bounded workspace file `$MPM_WORKSPACE/coordination/history.json` (directory
0700, file 0600, symlink/wide-permission/corrupt/oversize fail closed as
`unavailable`). Records are metadata-only: `id`, `ts`, `project_id`, `agent`,
`wake_id`/`trigger`, bounded `outcome` token, allowlisted evidence refs,
sanitized bounded summary/blocker and optional durable timeout/terminal fields.
Missing required `project_id`/`agent` is omitted fail-closed (never defaulted
to an invented agent identity); no command/output/mail/checkpoint content. The file retains at most the newest
1,000 records; writing uses the same bounded private atomic/flock replacement
pattern as Bash history. **#381 implements the read-only reader and storage
contract only**: no external wake/coordination writer or idempotent append
surface exists in this tree and none is fabricated here. #379
timeout/activity fields are passed through only when durably present; absent
evidence is reported `unavailable`/unknown, never inferred.

## 7. Core Stability



The following concepts define MPM. They should change rarely.

- Memories
- Decisions
- Theories
- Lessons
- Evidence
- Confidence

Everything else is considered Runtime.

The Core should evolve only when the model of cognition evolves.
Runtime should evolve whenever the operation of agents improves.

Runtime features may evolve rapidly without changing the cognitive model.

### Why this matters

A small, stable core is what makes the rest of the system safe to evolve. Every feature outside Core — wake, routing, personas, scheduling, synthesis, review, audit — can be redesigned, replaced, or removed without invalidating the agent's existing knowledge. Core changes require demonstrated usage evidence and survive only if the regret log proves the change carries weight.

### The discipline

Before adding a new feature or changing an existing one, the answer to these questions must be clear:

- What problem does this solve?
- Who has this problem?
- What is the cost of adding it?
- Will it survive the regret log?

Default to no. The threshold for adding is high. The threshold for removing is the same.

### The regret log

The agent maintains a private regret log of things it considered but didn't add, and things it added that turned out not to matter. It is the empirical record of feature-creep pressure and the source of truth for what to delete next.

---

## 8. CLI Reference

Three surfaces share one substrate (`internal/core/tools` registry):

- **Human-facing CLI** — `mpm <verb>` cognitive vocabulary (remember, learn, decide, theorize, ...). Designed for developer clarity in the terminal.
- **Agent-facing JSON-RPC** — `mpm call <tool> --payload JSON`. Designed for shell scripts and structured tool consumers.
- **MCP server** — `mpm-mcp` speaks the Model Context Protocol for AI agents. Registers every entry in the same registry.

### Daily Commands (root level)

```bash
mpm                # Readiness dashboard — verifies substrate is ready, auto-starts scheduler
mpm <unknown>      # Unknown command: exits nonzero with a suggestion — never an implicit search (use `mpm recall <query>`)
mpm add <text>     # Add a new memory
mpm add -i         # Interactive add — opens $EDITOR
mpm snooze <id>    # Bump a memory's relevance (no LTM promotion)
mpm ls             # List recent memories
mpm show <id>      # Show one memory
mpm rm <id>        # Soft delete
mpm wake           # Last session context (mode, persona, topics, recent memories)
mpm call <tool>    # Universal machine interface (JSON payload)
mpm status         # System status dashboard
mpm dashboard      # Read-only live runtime dashboard (--once, --json)
mpm version        # Version info
mpm help           # Progressive-disclosure help (~22 primary commands; --all for full catalogue)

# Cognitive verb aliases (noun-verb human surface)
mpm remember <text>     # Alias for add
mpm learn <text>        # Create a lesson (cognitive verb)
mpm decide              # Record a decision
mpm theorize            # Propose a theory
mpm decision add|resolve|help   # Decision ledger subcommands
mpm theory add|resolve|help     # Theory subcommands
mpm skill add|list|show|search|workshop|import|export|files|read-file|verify|help  # Skill management subcommands

# Session & context
mpm continue            # Session-resumption dashboard (working context, wake, stats)
mpm work status         # Working Context status (one-line summary)
mpm work show           # Working Context full content
mpm work clear          # Discard current Working Context
mpm work promote        # Promote Working Context to permanent memory

# Provenance & diagnostics
mpm why <id>            # Artifact provenance — evidence chain, confidence, retrieval stats
mpm doctor              # Active trust-signal diagnostics (now actively verifies configured model connectivity through real provider probes)
mpm status              # Compact dashboard — Uptime / Mode / Models / counts (Models line shows recent verified health; never probes network)
mpm info                # Installation identity — version, paths, models, skills, counts
mpm tour                # Interactive 6-step walkthrough of cognitive verbs
mpm tour --demo         # Auto-run each step with sample arguments

# Cross-component orchestration
mpm call mpm_request_review \
    --payload '{"components":["memory","critic"],"prompt":"is this consistent?","artifacts":["mem_abc123"]}'
                        # Concurrent multi-component review: each component resolves to a
                        # profile via ProfileFor; per-component model call fused into a
                        # Markdown render. Independent results — one component failing
                        # does not abort the others. (Engine: internal/core/orchestration.
                        # Renderer: internal/core/renderers. Adapter: tools/handlers.go.)

# Configuration
mpm config              # Interactive AI provider setup wizard (MiniMax, OpenAI, OpenRouter, Anthropic, Ollama, LM Studio, Custom)
mpm config show         # Print current config
mpm config get <key>    # Print one config value
mpm config set <k> <v>  # Set one config value and persist
mpm config edit         # Open runtime mpm_config.json (in $MPM_WORKSPACE) in $EDITOR
mpm config profile add|list|get|set|remove <name>  # Execution profiles (provider/model/temperature/...)
mpm config component list|get|set <component>     # Component bindings (memory → profile, etc.)
mpm config capability list|get|set <capability>   # Capability registry (operator-meaningful vocabulary)
mpm config validate                                # Structural validation (5 layers of checks; exit 0/1/2)
```

#### What the wizard records, and what it refuses

The wizard's public interface is deliberately vendor-neutral: the
operator picks a **protocol**, never a vendor, and no model or
provider catalogue is offered. What the wizard writes into
`mpm_config.json` is a different matter, and the two must not be
confused.

The **LLM** profile records `provider: "custom"`. That is meaningful:
the runtime infers the message protocol from the endpoint at
construction time (see *Model Connectivity Probes* below), so the
profile itself names no vendor.

The **embedding** profile records the **runtime provider** — the name
that selects a backend in the embedding resolver (`ollama`,
`openai-compatible`, `openai`, `openrouter`). The embedding resolver
has no inference step: the provider name *is* the backend selector, so
`"custom"` selects nothing and the resulting configuration is
rejected by the runtime (`provider "custom" is not implemented`). The
wizard's protocol picker is the translation point: each protocol it
offers maps onto exactly one implemented provider.

Two rules follow from that, and both are enforced before anything is
written:

* **The generated profile must resolve.** The wizard passes the
  profile it just built through the runtime's own embedding resolver
  before offering it for saving. A profile the runtime cannot act on
  is not offered.
* **The endpoint must be a usable URL.** A base URL must carry an
  explicit `http://` or `https://` scheme and a host. A value such as
  `http:://127.0.0.1:11434` — a hand-typed "http://" with the colon
  entered twice — is refused at the prompt, with the expected shape
  shown, rather than saved and left to fail later. An empty base URL
  stays legal: the providers normalise it to their own default
  endpoint.

The wizard does **not** ask for the model request timeout
(`timeout_seconds`). That is an advanced setting: it only matters in a
failure mode most operators never see, and it cannot be chosen
sensibly before they have watched a slow provider. What the wizard
does instead is make the value explicit and correct — a fresh profile
is written with the substrate default (300s), an existing configured
value is preserved unchanged, and an invalid existing value (zero or
negative) is replaced by the default with the replacement reported.
`timeout_seconds` remains a manually editable field in
`mpm_config.json` and remains settable from a terminal with
`mpm config profile set <name> timeout_seconds <value>`.

The default and the validation policy live in one place — see
`internal/core/config/timeout.go` — and the wizard, the generated
configuration and the runtime all resolve through it, so they cannot
disagree. Only a positive value is valid: Go's `http.Client` treats a
non-positive `Timeout` as unlimited, so a negative value would mean
"no timeout at all" rather than "not configured".

The CONNECTION-VERIFICATION timeout is a separate thing and is never
inherited from the profile: the probe uses its own bound, ONE number
for every verification surface — 15 seconds — and the whole
verification is bounded by a larger budget (40 seconds) that covers
the first attempt and the one bounded recovery attempt it may make.
A provider that does not answer in time is reported as a **timeout**,
never as an invalid credential.

The bound is a measurement, not a preference. Against the live MiniMax
Anthropic-compatible surface, the canonical probe path measured a
median of 560–700ms (`MiniMax-M3`) and 603–1007ms (`MiniMax-M2.7`), with a
slowest observed call of 4761ms. The bound this replaced was 1.5
seconds — below the slowest healthy call — so a valid credential was
reported as a timeout. A verification bound shorter than the
provider's own latency turns a working credential into a reported
failure, and on a credential surface an operator reads a timeout as
"my key is wrong".

A profile's `api_key` is a **literal secret**: it is presented to the
provider exactly as written and is never expanded. A value shaped like
an environment variable (`"$NAME"` / `"${NAME}"`) is the one
exception and is resolved as a **reference** — which is what stops a
placeholder like `"$MINIMAX_API_KEY"` from shadowing a perfectly good
environment credential and being reported as an invalid key. The
expansion is **closed** over the substrate's own table: a reference
resolves only when it names a credential variable the endpoint itself
declares, and a reference to anything else is refused rather than
expanded. MPM does not perform arbitrary environment expansion, and no
secret — the configured value, the resolved value, or a name the
operator typed — ever appears in a message. Every prompt that asks
for a credential states the distinction before it asks.

#### How a component resolves to a profile, and what Doctor reports

A generative component (memory, critic, …) resolves to a profile
through **one** chain, in this order:

1. an explicit binding in `components.<component>`;
2. the `default` profile;
3. the legacy `synth` block (a migration path for pre-profiles
   configurations).

An unbound component resolving to the `default` profile is **config
resolution, not failover**: once a component has resolved to profile
X, a provider failure on X must never cause a request to profile Y.
The wizard writes `profiles.default` — the canonical destination — and
does not write an explicit binding for every component.

Every consumer of that chain agrees: the dashboard, the onboarding
plan, the synthesis worker, and `mpm config component list`, which
renders the source as `(explicit)`, `(inherited, default)`,
`(inherited, legacy)` or `(explicit, invalid)`.

`mpm doctor`'s **Memory LLM** row is a binding check and resolves
through that same chain, so its verdict reflects what the runtime will
actually do:

| Configuration | Verdict | Row |
| --- | --- | --- |
| explicit binding → complete profile | PASS | `<model> · <Provider>` |
| no explicit binding, `default` profile present | PASS | `<model> · <Provider> (default profile)` |
| no explicit binding, legacy `synth` block present | PASS | `<model> · <Provider> (legacy synth block)` |
| explicit binding → missing profile (dangling) | WARN | `profile "<name>" not found`, naming the profile the runtime falls back to |
| no binding, no `default`, no legacy | WARN | `no profile configured` |
| resolved profile missing provider / model / base_url | WARN | `profile "<name>" incomplete (missing: …)` |
| `components.memory == "disabled"` | INFO | `intentionally disabled` |
| no `mpm_config.json` at all | INFO | `no config file present` |

Two consequences are deliberate:

* An **inherited** profile is never reported as an absent one. The
  fallback is made *visible* — the row names the profile it resolved
  to and says the resolution was inherited — rather than hidden, and
  it is never reported as a healthy explicit binding.
* A **dangling explicit binding** still WARNs even when the
  `default` profile happens to cover for it. The operator asked for a
  specific profile and the substrate cannot give it to them; a silent
  fallback would hide a configuration that does not do what was asked.

#### When the wizard commits, and what the onboarding report describes

The interactive wizard has **exactly one commit point**: the final
`Save?` confirmation at the end of the run. Every step before it —
the generative profile, the optional embedding profile, the optional
critic profile — mutates the in-memory configuration only. Declining
the final save therefore leaves the operator's configuration exactly as
it was, which is what "Aborted." means.

**An absent answer is a decline, not a consent.** The confirmation
prompt defaults to Yes on an empty line, so EOF and read errors are
handled as cancellation: pressing Ctrl-D at the `Save?` prompt — the
standard "I'm done" gesture — aborts the run and writes nothing.
An operator's abort must never be recorded as an approved commit. An
actual empty line (the operator pressing Enter) is a complete answer
and keeps the `[Y/n]` default; a read error is not an answer at all.

`mpm onboard` reports the same fact in two layers, because "the wizard
ran" and "the configuration changed" are different facts:

* The step outcome records **saved** — whether the configuration on
  disk actually changed. The wizard exits `0` whether it committed or
  the operator declined, so the exit code alone cannot answer this.
* The report is **re-collected** after a step that changed the
  configuration, and is marked as an after-state. A report of a
  configuration the run itself has just replaced describes a moment
  that no longer exists.

The two are separate on purpose. The step's own findings (what it
planned, what it left outstanding, what it could not do) are carried
across the re-collection; the collected rows and the collected
problems are replaced, so a problem the run resolved is not reported as
an open one.

Four states are distinguished, and the report never conflates them:

| State | Where it is shown |
| --- | --- |
| **saved** | the model step's outcome — the configuration on disk changed |
| **structurally valid** | the Models section — `mpm config validate`'s verdict |
| **runtime-resolvable** | the Models section — the profile each component resolves to |
| **live-verified** | *never* by onboarding — `mpm onboard` opens no endpoint; `mpm doctor` is what probes a provider |

### `version` — Build Provenance and Update Check

Every MPM binary carries its own build provenance, stamped in at link time.
The provenance answers three questions an operator asks when something
looks wrong: *which version is this*, *which source commit is it*, and
*was it built from a clean tree*.

#### The single version source

The product version lives in one place: the `VERSION` file at the
repository root. It is a Semantic Versioning string (`0.1.0-dev` at the
time of writing). The build reads it once and stamps the result into
every binary; the binary never re-derives it, and no second file, tag or
constant declares a competing version.

`mpm_agent_integration_version` (currently `3.0.0`) is a **different**
version — it versions the behavioural contract, not the software. It is
declared by the canonical managed-block source and moves on its own
schedule. Neither version is ever substituted for the other.

The two versions moved independently in October 2026. The managed
behavioural contract was replaced wholesale — a new inheritance-oriented
contract with ten responsibilities — and every host adapter was
regenerated from the new canonical source. Under the convention
documented in
[`agent_installation/MPM_AGENT_INTEGRATION_SNIPPETS.md`](../agent_installation/MPM_AGENT_INTEGRATION_SNIPPETS.md)
("major — breaking — … render-contract change that would force adapter
re-verification"), a wholesale contract replacement is a **major** bump:
`2.1.0` → `3.0.0`. It was not a minor bump, because a minor bump means
existing contracts still resolve under the old version, and this one does
not — the rendered block an adapter installs is a different document. The
product version did **not** move: the behavioural contract is not the
software, and changing the text agents read is not a release of the
binaries.

#### What is embedded

The canonical build (`scripts/build-provenance.sh`, driven by the
Makefile and by `install.sh`) stamps six values into the core binaries
(`mpm`, `mpm-mcp`, `mpm-scheduler`, `mpm-critic`, `mpm-telemetry`) and the
gateway binary (`mpm-gateway`, using its own `internal/version` package):

| Value | Meaning |
|---|---|
| product version | from the `VERSION` file |
| full commit SHA | the exact source commit the binary was built from |
| short commit SHA | the same commit, abbreviated to 8 characters |
| dirty indicator | `true` when the build contained uncommitted source changes; `false` when the tree matched its commit exactly; `unknown` when the build's source tree could not be compared against a revision |
| build type | `development` for an ordinary build, `release` for a build from a formally tagged release **built from a clean tree** |
| build epoch | the UTC Unix epoch second the build ran at |

The values are populated **at build time**, not by querying Git after
installation. A binary therefore reports its own provenance even when it
is executed outside a Git checkout — which is the normal case for an
installed binary. Normal builds, CI builds and `install.sh` all go
through the same script, so they cannot disagree.

**What "dirty" means, precisely.** Two things make a build dirty: a
**tracked** file differs from `HEAD` (staged or unstaged), or an
**untracked** file *would be compiled into the binary*. Only Go sources
count for the second case — a forensic artefact, a scratch file or a test
file is not linked into the shipped binary, so it must not make every
build look dirty. Files matched by `.gitignore` are excluded by Git
itself. A build whose source tree could not be compared against a
revision at all is **`unknown`**, not `false`: an exported source tree
has no baseline, and reporting it as clean would claim a certainty nobody
has.

**The build epoch** is captured once, when the build runs, and stamped
into the binary. It is never re-derived when the version command runs:
a binary that reported its build time from the clock at the moment it
was asked would claim a new build time on every invocation.
`SOURCE_DATE_EPOCH` takes precedence when it holds a non-negative
integer — the reproducible-builds convention — so that two builds of the
same source produce the same identity, and a builder who publishes the
source and the epoch can have their build matched exactly. A
`SOURCE_DATE_EPOCH` that is not a non-negative integer is reported as
`unknown`, with a warning; it is never silently replaced by the clock.

#### What the build may claim

The provenance is only as good as the evidence behind it, so the build
refuses to claim what it cannot establish.

**Only MPM's own checkout is evidence.** The build resolves its Git
metadata from the source tree it is building, and only when that tree
*is* an MPM source tree — the `go.mod` module directive is what makes
it one. Git resolves a repository by searching *parent* directories, so
an MPM source export dropped inside an unrelated repository would
otherwise inherit that repository's commit, and the binary would carry
a revision that has nothing to do with MPM. When the tree has no Git
metadata of its own, the commit and the dirty state are `unknown`: the
product version is still established (it comes from the `VERSION`
file), and the build still succeeds.

**A release is a tagged revision built from a clean tree.** The tag
says which revision the tree is based on; the working tree says whether
that revision is what was actually compiled. A locally modified tree on
a release tag is not the released artifact, so it is built and reported
as `development`. The binary enforces this independently: a build that
reports uncommitted source changes never reports itself as a release,
whatever it was stamped with.

#### The version surface

`mpm -v`, `mpm --version` and `mpm version` are all accepted and all
print the same block:

```console
$ mpm version
MPM 0.1.0-dev+g06c029ba.t1792679720
  binary:  mpm
  commit:  06c029ba11ce18c7f10aa60b0f0497ece2edda7c
  build:   development
  built:   2026-10-22T14:35:20Z
  dirty:   no
```

The first line is the **build identity**: the product version plus the
build metadata that says which commit the binary came from, whether the
source tree was clean, and when it was built. It is a Semantic
Versioning version with build metadata, so it can be compared and sorted
by ordinary SemVer tooling, and it is the one line an operator copies
into a bug report and another operator can match against their own
build.

The identity's components are:

| Component | Meaning |
|---|---|
| `<version>` | the product version from the `VERSION` file |
| `g<commit>` | the abbreviated source commit — at least 8 hexadecimal characters — or `gunknown` when the build had no Git metadata |
| `.dirty` | present only when the source tree differed from that commit; `.dirty-unknown` when the tree could not be compared against a revision at all |
| `.t<epoch>` | the UTC Unix epoch second the build ran at, or `tunknown` |

A **release** carries no build metadata at all: `MPM 0.1.0` identifies
it, which is the conventional stable-release output. The commit and the
build time are still reported in the detail lines and in the JSON form.

Nothing in the identity is ever invented. A commit the build could not
establish is `gunknown`, not a hash that looks real; a build time it
could not establish is `tunknown`, not the current clock. And an
unverifiable source tree is marked `.dirty-unknown` rather than being
presented as clean — "the tree was clean" and "the tree was never
checked" are different statements, and an operator reading the human
form has to be able to tell them apart.

The dirty line has three states: `no` (the tree was clean), `yes` (it
differed from the commit) and `unknown` (nobody could tell — an
exported source tree, or a binary that was never stamped). `unknown`
is deliberately not rendered as `no`.

Reporting the version is **fast, offline and side-effect-free**. The
command is intercepted before any other startup work, so it never runs
the permission sweep, never reads the scheduler health bridge, never
opens the database and never reads the configuration directory. It
works even when the installation is broken — which is when an operator
needs it most. The other four binaries answer the same way from their
own `binary:` field.

The identity survives installation because it is **stamped into the
binary at link time**, not derived from the environment when the command
runs. An installed binary normally executes outside any Git checkout;
resolving the commit by running Git at that point would report nothing
there, or — worse — the revision of whatever repository happened to
enclose the working directory. Ordinary `mpm -v` therefore runs **no
Git command at all**.

#### Machine-readable output

```console
$ mpm version --json
{
  "version": "0.1.0-dev",
  "commit": "06c029ba11ce18c7f10aa60b0f0497ece2edda7c",
  "short_commit": "06c029ba",
  "dirty": false,
  "dirty_state": "clean",
  "release": false,
  "build_type": "development",
  "repository": "flowbyte-com/mpm",
  "binary": "mpm",
  "build_epoch": 1792679720,
  "build_identity": "0.1.0-dev+g06c029ba.t1792679720"
}
```

The eleven keys above are the documented contract. `release` is `true`
only for a build from a formally tagged revision **built from a clean
tree**; `build_type` is the rawer form of the same fact
(`development` / `release`). `build_identity` is the identity the human
form prints, and `build_epoch` is the build time in Unix seconds — `0`
means no build time could be established. Machine-readable output never
depends on terminal rendering.

`dirty` and `dirty_state` are two views of one fact, kept side by side
for compatibility. `dirty` is the boolean an existing consumer already
reads, and it is `true` only when the build is *known* to contain
uncommitted source changes. `dirty_state` is the precise answer — one
of `clean`, `dirty`, `unknown` — and it is what distinguishes a
verified-clean build from a build nobody was able to verify. Changing
`dirty` itself from a boolean to a string would have been a breaking
change to a published contract, so the precise state was added beside
it instead; `dirty` keeps its type and its meaning.

#### Update check (`mpm version --check`)

The update check is **opt-in**. There is no automatic update checking
anywhere: no background task, no startup check, no phone-home. Ordinary
`mpm --version` never touches the network.

`mpm version --check` compares the embedded commit against the upstream
`main` branch and classifies the result:

| Status | Meaning |
|---|---|
| `current` | the installed commit **is** the upstream head |
| `behind` | upstream main is ahead of the installed commit |
| `ahead` | the installed commit is ahead of upstream main |
| `diverged` | the two revisions have diverged |
| `unknown` | the relationship could not be established |

```console
$ mpm version --check
MPM 0.1.0-dev+g06c029ba.t1792679720
  binary:  mpm
  commit:  06c029ba11ce18c7f10aa60b0f0497ece2edda7c
  build:   development
  built:   2026-10-22T14:35:20Z
  dirty:   no

Update: behind — 3 commit(s) behind upstream main (06c029ba → 4bbcaf65)
```

The commit distance is reported **only when it is supported by verified
Git ancestry** — specifically, by the upstream comparison API, which
computes it from the repository's commit graph. MPM never infers commit
distance by comparing SHA strings, by timestamps, or by semantic
version ordering; those order nothing.

Guarantees of the check:

* **Bounded.** The whole check is under an 8-second timeout, and
  response bodies are read under a hard size cap.
* **Credential-free.** It never requires GitHub credentials. Both calls
  it makes are public, unauthenticated reads.
* **Privacy-preserving.** It transmits the upstream repository name and
  two public source revision identifiers. It does **not** transmit MPM
  configuration, memories, database content, or any other user
  information.
* **Read-only.** It never fetches, pulls, installs, updates or modifies
  anything. It reports; it does not act.
* **Degrades cleanly.** Offline, an unreachable API, a rate limit, an
  unknown commit and a missing embedded commit all yield `unknown` with
  an explanation, never a guess and never a crash.

```console
$ mpm version --check --json
{
  "version": "0.1.0-dev",
  "commit": "06c029ba11ce18c7f10aa60b0f0497ece2edda7c",
  "short_commit": "06c029ba",
  "dirty": false,
  "dirty_state": "clean",
  "release": false,
  "build_type": "development",
  "repository": "flowbyte-com/mpm",
  "binary": "mpm",
  "build_epoch": 1792679720,
  "build_identity": "0.1.0-dev+g06c029ba.t1792679720",
  "update": {
    "status": "behind",
    "behind_by": 3,
    "ahead_by": 0,
    "upstream_commit": "4bbcaf6518...",
    "checked_at": "2026-10-21T18:04:11Z"
  }
}
```

The `update` object is present only when `--check` was requested. When
the status is `unknown`, `behind_by` and `ahead_by` are meaningless and
`error` explains why.

`MPM_UPDATE_CHECK_API_BASE` redirects the check at a different API root
(a GitHub Enterprise instance, or a local stand-in used by the tests).
It carries no user data.

### `kb` — Knowledge Base

Entity-centric interface to all MPM collections.

```bash
# Memory
mpm kb memory list
mpm kb memory search <query>
mpm kb memory show <id>
mpm kb memory add <content>
mpm kb memory shred <id>

# Topic
mpm kb topic list
mpm kb topic add <name> [description]
mpm kb topic search <query>
mpm kb topic show <id>
mpm kb topic shred <id>

# Lesson
mpm kb lesson list
mpm kb lesson list --type warning
mpm kb lesson add <content> [--type warning|practice|insight]
mpm kb lesson search <query>
mpm kb lesson get <id>
mpm kb lesson shred <id>
mpm kb lesson stats

# Session
mpm kb session list
mpm kb session search <query>
mpm kb session show <id>
mpm kb session shred <id>

# Reference library (PDF, EPUB, MD, TXT, HTML)
mpm kb reference add <file> [--tag tag1,tag2] [--reason "..."] [--chunk-size 512]
mpm kb reference add <https://…>       # fetch a documentation page (SSRF-guarded)
                                       # idempotent: same source → same document
mpm kb reference import <manifest.json|-> [--json]   # batch; per-document status [--json]   # batch; per-document status
mpm kb reference duplicates [--json]   # read-only: same-source groups + repair plan
mpm kb reference ls
mpm kb reference search <query>
mpm kb reference show <id>
mpm kb reference used                    # most-retrieved references
mpm kb reference interactions            # recent retrieval events
mpm kb reference admit [--limit N] [--dry-run]
mpm kb reference shred <id>

# Skill
mpm kb skill list
mpm kb skill search <query>
mpm kb skill show <id>
mpm kb skill add

# Epistemology
mpm kb theories [pending|resolved|all]
mpm kb decisions
mpm kb propose_theory <theoryId>
mpm kb resolve_theory <theoryId> <status>
mpm kb record_decision <decisionId>
mpm kb hint <topic>
```

### `ops` — Engine Room

Maintenance, diagnostics, synthesis, and power tools.

```bash
# Core engine
mpm ops doctor [--explain|--deep-scan]
mpm ops self-heal [--dry-run|--force|--quiet]
mpm ops maintain
mpm ops synthesize [--dry-run]
mpm ops synthesize status
mpm ops synthesize failures
mpm ops gc [--dry-run|--review|--purge|--shred-negative]
mpm blob gc [--dry-run]                   # Garbage collect expired and orphan blob files
mpm ops backfill-embeddings [--batch-size|--collection|--dry-run]
mpm ops dlq:review [review|clear|retry]
mpm ops lint [--dir <path>]... [--show-clean]
mpm ops changelog build [--since v1.0.0] [--release-version 1.1.0] [--legacy]
mpm call mpm_system --payload '{"action":"query_audit_log","params":{"level":"...","component":"...","days":7,"limit":20}}'
mpm call mpm_handoff --payload '{"action":"write","params":{"session_id":"...","summary":"...","commitments":[],"open_questions":[]}}'
mpm call mpm_handoff --payload '{"action":"read","params":{"handoff_id":"..."}}'
mpm call mpm_handoff --payload '{"action":"list","params":{"limit":10,"unread":false}}'
mpm call mpm_scratchpad --payload '{"action":"flush","params":{"session_id":"...","thesis":"...","supporting":"..."}}'
mpm call mpm_scratchpad --payload '{"action":"read","params":{"session_id":"..."}}'

# Diagnostics
mpm ops stats
mpm ops status
mpm ops prune [--older-than <n>d]

# Data
mpm ops export [--jsonl]
mpm ops backup [path]
mpm ops restore-db <path>
mpm ops ingest <path>

# Init (idempotent re-runs of the automatic bootstrap)
mpm ops init directives       # Re-run the baseline cognitive directive seed
mpm ops init skills           # Seed baseline skill library (status, health, etc.)
mpm ops init topics           # Link existing theories/decisions memories to their topics

# Context
mpm ops switch
mpm ops directives
mpm ops wake

# Mode & Persona
mpm ops mode [list|active|remove|clear]
mpm ops persona [list|active|set|clear]

# XITL Stance (runtime persona hot-swap — no restart)
mpm ops stance assume <mode> <persona> <rationale>
mpm ops stance synthesize <name> [flags]

# Multi-agent shared epistemology
mpm ops shared [status]
mpm ops resolve-contradictions [--propose] [--apply] [--json]  # Arc 1: dry-run inspect, explicit candidate scan, or apply resolutions
        [--adjudicate=ID:REASON]                             #    (per-row; only adjudicated rows may be applied)
        [--propose-limit=N] [--compare-budget=N]             #    proposal budgets (all require --propose)
        [--candidate-cap=N] [--write-budget=N]
mpm ops broadcast <memory_id>                          # Arc 2: fan-out an event wake
        [--kind=rule|resolution|arbitration|memory]    #    (auto-detected from collection if omitted)
        [--rationale="..."]                            #    (REQUIRED for kind=memory)
        [--to=agent_id,...]                             #    (targeted; otherwise full active fleet)
        [--dry-run] [--json]
mpm ops active-sessions [--json]                       # Arc 2: list the active fleet (last 24h)
mpm resolve_theory <id> <conclusion> --winner=<id>     # Arc 1 closure: arbitration auto-slash

# Entity ops
mpm ops topic|lesson|session|reference|memory|wake|gateway
```

**`mpm ops maintain` reports what actually happened.** It runs decay,
pruning and consolidation, and prints the statistics each one produced. Each
count is the work the run **actually changed**, not the work it attempted: a
soft-delete that matches no row — because another process removed or already
deleted it — is not counted as a consolidation.

If an operation **fails**, the statistics are still printed — the work that DID
happen is real — but the run is marked `completed WITH ERRORS`, the failed
operations are named, and the process **exits non-zero**. A clean run prints
`Self-maintenance complete` and exits 0.

The two signals are therefore separate and both truthful: the **counts** say
what was changed, and the **exit status** says whether every operation ran. A
routine race with a concurrent writer changes a count; it does not fail the run.

### `logs` — Unified Diagnostic Logs

Read-only unified view over the fixed source registry described in §6.28:

```bash
mpm logs [--source <name|all>]... [--severity <min>]
         [--since <rfc3339|epoch>] [--until <rfc3339|epoch>]
         [--session <exact-id>] [--limit N] [--cursor <opaque>] [--json|-j]
mpm logs --sources
```

JSON output is independent of terminal rendering. `--sources` lists fixed
names, scopes and local/gateway access without filesystem paths. Local CLI may
read metadata-only `mirror`/`update` and bounded redacted fixed-unit journal
tails (`scheduler-journal`, `gateway-journal`, `monitor-journal`); local-only,
command-content, privileged-helper and transcript sources are explicitly
denied elsewhere. Existing `mpm audit`/`mpm ops logs` surfaces are unchanged.

### `debug` — Low-Level Inspection

```bash
mpm debug history <memoryId>         # Version history for a memory
mpm debug diff <memoryId> <v1> <v2>  # Unified diff between two versions
mpm debug diff-lines <text1> <text2>
mpm debug patch-memory <id> <json>
mpm debug shred <id>
mpm debug show <id>
mpm debug gc [--dry-run]
```

### `cascade` — Epistemic Cascade Materializer

CLI surface for the cascade materializer (§4.8). The materializer drains pending `epistemic_cascade_outbox` intents into pending theories. Operators schedule from `cron` or `systemd` — each invocation drains the outbox and exits; there is no long-running daemon.

```bash
mpm cascade                                              # Show help
mpm cascade materialize [--once] [--max-iterations N] [--poll-interval T]
        # Drain the outbox. Default: loop until pending=0
        # --once          : process one batch and exit
        # --max-iterations: bound iterations (0=unbounded; exit 2 on timeout)
        # --poll-interval : sleep between empty-queue polls (5s default, min 1s)
mpm cascade list-dead-letters
        # Show failed intents (status='failed') with terminal_error, plus
        # an outbox summary: pending / processing / materialized / failed
```

**Exit codes**

| Code | Meaning |
|---|---|
| 0 | Outbox drained (no pending intents) |
| 1 | Runtime error (DB unavailable, scanner rejection, etc.) |
| 2 | Timeout — `--max-iterations` exceeded before drain |

**Drain confirmation.** The materializer polls the outbox and exits only when two consecutive polls confirm `pending=0 AND processing=0`. This prevents a race where a concurrent invalidation enqueues a new intent that the single confirmation miss would not catch.

**Operator pattern.** Schedule from `cron` every 5 minutes, or run from `systemd` on a 60s timer:

```cron
*/5 * * * * $HOME/.mpm/bin/mpm cascade materialize --max-iterations 50
```

The `--max-iterations` bound is a safety valve — the operator's job is to keep the outbox at zero (or near it), not to let a single invocation spend unbounded time churning through a blast-radius cascade.

### `compact` — Compaction operator surface

Operator surface for the deferral lifecycle (§6.7). The compaction drain itself is agent-reachable through `mpm_system action=compact`; these two subcommands are the parts that are deliberately *not* — requeue in particular, because returning a declined row to the pool is a human overriding a model decision.

```bash
mpm compact                                              # Show help
mpm compact deferred [--json]                            # List deferred rows + reasons (read-only)
mpm compact requeue-deferred [limit] [--limit N] [--json]
        # Return up to <limit> deferred rows to the compaction pool.
        # Default limit 50; oldest-first; capped at 1000. No unbounded mode.
```

**Exit codes**

| Code | Meaning |
|---|---|
| 0 | Command completed (including a requeue that found nothing to do) |
| 1 | Unknown subcommand, unknown flag, or a non-numeric limit — nothing is written |
| 2 | Runtime error (DB unavailable, scanner rejection, etc.) |

`requeue-deferred` clears exactly the four `compaction_deferred_*` keys and writes nothing else: content, weight, collection, `created_at`, and every other substantive column are untouched, so a requeued row is byte-identical to one that was never deferred. The exception is `updated_at`, which the requeue stamps — the row was modified, and a stale timestamp would make a requeued row look untouched to anything reading recency. It does **not** clear `compacted_into` — a row that carries both keys was compacted at some earlier point, and re-synthesising it would duplicate a lesson. Each call writes a `system_audit_log` row naming the row ids it cleared, so repeated requeues are reconstructible. That audit row is written **in the same transaction as the requeue**: if it cannot be written, the requeue is rolled back and the command reports failure. A requeue therefore never commits without leaving a record — the same guarantee purge holds.

Requeue returns the row to the pool; it does not schedule a synthesis. A requeued row is offered again on the next drain, spending stage budget like any other row.

**Not exposed over MCP.** `requeue-deferred` has no `mpm_system` counterpart and no `mpm call` equivalent — reach the drain itself through `mpm call mpm_system --payload '{"action":"compact",...}'` if you need the agent path. The `compact` action's params schema is `additionalProperties: false`, so a requeue parameter cannot be passed even by an agent that guesses the name.

### Operator attention — pending lesson proposals

`mpm lesson proposals` has always listed the review queue, but an operator had
to already know to run it. `mpm status` and `mpm doctor` now both surface the
backlog, from one canonical count, so a queue cannot accumulate silently.

**A pending lesson proposal is a DECISION, not a fault.** An agent may propose
a lesson; only an operator can accept it. The proposal sits between those two
facts, and the substrate's job is to make it visible without ever deciding it.

Three queues are deliberately distinct, and confusing them is the defect this
section exists to prevent:

| what you see | what it means | what clears it | is it a fault? |
|---|---|---|---|
| **Pending lesson proposals** | an agent proposed a lesson; the operator has not accepted or rejected it | `mpm lesson promote <id>` / `mpm lesson reject <id>` | **no** — an unmade decision |
| **Spaced memory review** (`mpm review`, Doctor's "Review backlog") | memories due for reinforcement under the spaced-repetition schedule | answering the review, or the window passing | no |
| **Doctor PASS/WARN/FAIL** | the substrate's own operational health | fixing the fault | **yes** — this is the only one of the three |

The first two never enter the health tally. An installation with a full review
queue is a healthy installation with work waiting.

#### `mpm status`

The dashboard carries its own `Attention` block, rendered even at zero so
"nothing is waiting" is visible rather than inferred:

```
Attention
  Lesson proposals : 3 pending review
        → Run `mpm lesson proposals` to review them.
```

```
Attention
  Lesson proposals : 0 pending
```

If the count cannot be established, the row says `unavailable` — never `0`.
Zero is the healthy answer, so a failed query must not be allowed to produce it.

`mpm status --json` carries the same number additively. Every pre-existing key
keeps its meaning:

```json
"lesson_proposals": { "pending": 3 }
```

```json
"lesson_proposals": { "pending": null, "unavailable": true }
```

#### `mpm doctor`

The same count appears in Doctor's existing `Attention` section, which is where
non-failing operator signals already live:

```
MPM · Attention

  Operational issues  0 in 7d
  Audit clusters      0 active
  Lesson proposals    3 pending review
        → Run `mpm lesson proposals` to review them.
```

JSON, under the existing `attention` object:

```json
"attention": {
  "operational_issues_7d": 0,
  "audit_clusters": [],
  "lesson_proposals": { "pending": 3 }
}
```

A pending proposal is not a `Check`: it contributes nothing to
`passed`/`warnings`/`failed`, cannot turn a PASS into a WARN, and does not
change Doctor's exit code. A count that fails degrades **only its own field**
to `unavailable`; it does not take the operational or cluster sections with it.

#### Reviewing the queue

```bash
mpm lesson proposals                      # pending only (the default)
mpm lesson proposals --status all         # every state, for audit
mpm lesson promote <id>                   # accept: becomes a TRUSTED lesson
mpm lesson reject <id>                    # decline: stays untrusted, forever
```

`mpm lesson proposals` is bounded (default 50 rows, `--limit` to narrow), so its
rendered `count` is the length of the LIST, not the size of the backlog. The
backlog total is `CountPendingLessonProposals()` in `internal/core`, which is
what Status and Doctor read.

**The trust boundary is unchanged.** Proposals remain untrusted until an
operator acts: they are invisible to lesson search, lesson lists and the wake
context, and promotion through the operator CLI is still the only path from a
proposal to a trusted lesson. Surfacing the queue — in Status, in Doctor, any
number of times, in text or JSON — reads the count and writes nothing.

### CLI-side input/output limits

CLI commands enforce byte and char caps on input payloads and rendered output, plus row-count defaults for `--limit` flags. These are distinct from the §6.4 MCP-output caps: this table is the user-facing CLI surface, where the operator (not the agent) sees the value. Inline per-command `fs.Int("limit", N, ...)` defaults are not listed here — they're already represented in the auto-generated Command Catalogue block below and the per-subcommand description prose.

| Limit | Value | Where it lives | What it bounds | Override |
|---|---|---|---|---|
| `mpm add --file` payload cap | 100 MiB | `cmd/mpm/handlers_memory.go:23` (`memoryMaxFileBytes`) | Hard cap on the size of `--file` payload accepted by `mpm add`. A file larger than this is rejected with an explicit error rather than silently truncated. | not user-overridable |
| `mpm add` inline content cap | 1 MiB | `cmd/mpm/simple_cmds.go:97` (`maxAddBytes`) | Cap on the inline content string passed to `mpm add` (the positional/argv form, distinct from `--file`). Larger content must use `--file` instead. | not user-overridable |
| Reference attachment cap | 100 MiB | `cmd/mpm/simple_cmds.go:921` (`maxRefBytes`) | Cap on reference attachment size accepted by `mpm kb reference admit` and related subcommands. | not user-overridable |
| Route-render body cap | 9 500 chars | `cmd/mpm/route_render.go:179` (`routeOutputCap`) | Total rendered body size for `mpm ops stance` output, deliberately under the 10 000-character stdout cap several agent hosts impose on hook output, so the directive isn't truncated mid-injection. | not user-overridable |
| Route-render mode hard cap | 9 000 chars | `cmd/mpm/route_render.go:180` (`routeModeHardCap`) | Hard ceiling on the mode portion of a rendered route — preserves room for persona content under the 9 500-char body cap when both are present. | not user-overridable |
| `mpm ops resolve-contradictions` default `--limit` | 100 | `cmd/mpm/ops_resolve_contradictions.go:40` (`defaultResolveLimit`) | Default row count for `mpm ops resolve-contradictions --limit`. Capped at 10× the default (1 000) regardless of caller-supplied limit. | caller-controlled (capped at 1 000) |
| `mpm ops resolve-contradictions --propose` scan limit | 100 per source | `cmd/mpm/ops_resolve_contradictions.go` (`defaultProposeScanLimit`) | How many memories each side of the corpus (local, shared) contributes to the proposal comparison window. Duplicated IDs are removed before any comparison. Raising it never bypasses the comparison, candidate or write budgets. | `--propose-limit=N` (1..2000; `all` is rejected) |
| `mpm ops resolve-contradictions --propose` comparison budget | 100 000 | `internal/core/similarity_candidates.go` (`DefaultCompareBudget`) | How many pairs the bounded discovery pass may evaluate. Exceeding it refuses the scan and persists nothing. | `--compare-budget=N` (1 000..10 000 000) |
| `mpm ops resolve-contradictions --propose` candidate cap | 10 000 | `internal/core/similarity_candidates.go` (`DefaultCandidateCap`) | How many qualifying candidates the scan may retain. Exceeding it refuses the scan and persists nothing. | `--candidate-cap=N` (1..10 000) |
| `mpm ops resolve-contradictions --propose` write budget | 250 | `internal/core/similarity_candidates_store.go` (`DefaultWriteBudget`) | How many **new** queue rows the write transaction may insert. Exceeding it refuses the batch before the first INSERT. | `--write-budget=N` (1..250) |
| `mpm decisions` (no-args) default row cap | 20 | `cmd/mpm/handlers_epistemology.go:839` (`defaultDecisionsListLimit`) | Hard-bounded row count for the no-args legacy `mpm decisions` listing. Replaces an unbounded listing that scaled linearly with collection size (per pointer-indirection sweep F-S-2). Use `mpm decisions list --limit N` for explicit pagination. | not user-overridable on the no-args path; `--limit` flag for paginated callers |

### Runtime namespaces — `telemetry`, `critic`, `scheduler`

MPM ships three operator-facing executables beside the CLI: `mpm-telemetry`
(the sidecar), `mpm-critic` (one audit cycle) and `mpm-scheduler` (the wake
daemon). Each gets a front door here, so an operator who knows `mpm` does not
have to know three other names. **Nothing is reimplemented**: every namespace
resolves the executable and hands it the operator's arguments, streams and
exit status.

| namespace | verbs | what it fronts |
|---|---|---|
| `mpm telemetry` | `ping`, `query`, `cost`, `observe`, `serve`, `version`, and the binary's own `--help` | the sidecar. A bare `mpm telemetry` prints the sidecar's catalogue — it opens no database, dials no socket and starts no collector |
| `mpm critic` | `run [--telemetry-hunt]`, `version` | the audit runner. **Only `run` audits.** `mpm critic`, `mpm critic --help` and `mpm critic version` never run a cycle |
| `mpm scheduler` | `status`, `logs`, `start`, `stop`, `restart`, `version` | the user systemd unit `mpm-scheduler.service`. **No verb executes the daemon.** `start`/`stop`/`restart` go through `systemctl --user`, which enforces the singleton |

**The delegated executable comes from the invoking `mpm`'s own runtime
bundle** — `filepath.Dir(os.Executable())`, which `/proc/self/exe` resolves to
`~/.mpm/releases/<rev>/bin` whatever path the operator typed. It does **not**
fall back to `PATH`. An `mpm` from one release must not be answered by a
binary from another, and a dev build beside a decoy must not silently borrow
the installed one. `systemctl` and `journalctl` are the opposite case and are
resolved from `PATH`: they are the host's tools, not MPM's.

**Exit contract for `mpm scheduler status`.** `systemctl status` reports state
through its exit code (0 running, 3 not running, 4 no such unit). A status
inspection that successfully reports "inactive" is a successful inspection, so
`3` is returned as `0`; only `4` — the unit is not installed — is an error.
`start`/`stop`/`restart` map `systemctl`'s `5` ("unit not found") to an
explicit "the unit is not installed" message naming `./install.sh`.

**`mpm critic run` strips the subcommand token.** `mpm-critic` parses flags
with the standard `flag` package, which stops at the first positional;
forwarding `run --telemetry-hunt` would leave the flag in `flag.Args()` and
skip the hunt without saying so. Dropping `run` keeps the critic's existing
interface and flag semantics exactly as they are, which is also why the
scheduler can keep invoking the binary directly.

<!-- cli:begin — auto-generated by `go run ./cmd/gen-cli`. Do not edit by hand. -->

### Command Catalogue (auto-generated)

Top-level commands registered in `cmd/mpm/router.go`. Subcommand surfaces (e.g. `mpm kb memory list`, `mpm ops gc`) are dispatched via `handlers_*.go` and documented manually in the subsections above. Regenerate this block with `go run ./cmd/gen-cli`.

- **`activation`** — Local operator-only bounded activation pilot arming and read-only session monitor (arm|status|disarm|monitor)
- **`add`** — Persist knowledge (prefix content with '-- ' if it starts with '-')
- **`assignment`** — Manage assignments (inbox|show|history|deliver|claim|delegate|record-review|handoff|create-project|create-root|record-approval)
- **`backup`** — Export database to SQL dump (optional path arg)
- **`bash`** — Local operator-only bash runner with bounded private attempt history (run|history|status|on|off)
- **`blob`** — Blob storage management (gc)
- **`call`** — Universal tool boundary (JSON): mpm call <tool> [--payload <json>] [--payload-file <path>] | (stdin); mpm call <tool> --help for tool discovery
- **`capability`** — Manage capabilities (seed, lifecycle, governance)
- **`cascade`** — Materialize cascade intents
- **`challenge`** — Flag memory as obsolete; 'list' enumerates challenged rows, 'restore <id>' undoes one (issue #20)
- **`check`** — Show the engineering queue and verify its evidence against GitHub (--json)
- **`compact`** — Operator commands for the compaction deferral lifecycle (deferred|requeue-deferred)
- **`config`** — Configure LLM and embedding profiles manually (wizard | show | get | set | profile | component | capability)
- **`continue`** — Resume previous session — composes working context, wake context, decisions, skills, theories
- **`critic`** — Audit runner — 'critic run [--telemetry-hunt]' audits, 'critic version' reports; never audits on its own
- **`dashboard`** — Live read-only runtime dashboard (gateway, scheduler, activation monitor, agents, budget, correspondence; --once, --json)
- **`debug`** — Low-level debugging tools
- **`decide`** — Record decision (cognitive verb for 'record_decision')
- **`decision`** — Decision CRUD
- **`decisions`** — List decisions
- **`directives`** — Show behavioral directives
- **`doctor`** _(aliases: doc)_ — Run substrate diagnostics (--explain for FTS5 query plan, --deep-scan for FTS/integrity audit, --deep-scan --fix to clean soft-delete ghosts)
- **`drills`** — Behavioural drill execution + compatibility matrix (list|show|run|report)
- **`engineering`** — Publish the engineering evidence (publish)
- **`evidence`** — Manage evidence (add|list) — confidence foundation
- **`export`** — Export memories to JSON (structured object with the package loss marker)
- **`gc`** — Run decay sweep (--dry-run, --review, --purge)
- **`handoff`** — Manage handoffs (write|read|list|shred)
- **`help`** — Show CLI catalogue
- **`hint`** — Surface context-relevant artifacts
- **`info`** — Show install identity (version, database, models, scheduler, skills, persona, counts)
- **`ingest`** — Import from external SQLite
- **`integration`** — Cross-framework config emitters (export-mcp)
- **`kb`** — Knowledge-base operations (memory|topic|lesson|reference)
- **`learn`** — Curate lesson (cognitive verb for 'mpm lesson add')
- **`lesson`** — Manage lessons
- **`lifecycle`** — Lifecycle asymmetry notes for artifact families
- **`lint`** — Validate router frontmatter (YAML + regex compile)
- **`list-skills`** — List skills (scope: all|local|shared)
- **`logs`** — Read-only unified diagnostic logs over fixed MPM sources (--source, --severity, --since, --until, --session, --limit, --cursor, --json, --sources)
- **`ls`** — List memories
- **`maintain`** — Run self-maintenance sweep
- **`maintenance`** — Reviewed maintenance manifest workflow
- **`memory`** — Manage memories
- **`migrate`** — Import from markdown/JSON (alias to ingest for non-SQLite sources)
- **`mode`** — Manage modes
- **`onboard`** — Guided setup and verification of an MPM installation
- **`ops`** — Engine-room operations (maintenance, diagnostics)
- **`orientation`** — Persistent, framework-neutral agent orientation (configure|list|revoke|resolve)
- **`patch-memory`** — Patch memory metadata
- **`persona`** — Manage personas
- **`pigeonhole`** — Durable project-scoped addressed correspondence (send|check|read|ack|reply|address|sent|history|show|conversation|peek)
- **`promote`** — Mark as durable (exempt from decay)
- **`propose_theory`** — Propose hypothesis
- **`provenance`** — Show artifact provenance (mpm provenance help for subcommands)
- **`prune`** — Prune expired memories
- **`read-skill`** — Read skill by name (or id) and optional version
- **`recall`** _(aliases: r)_ — Recall relevant context
- **`record_decision`** — Record decision (full substrate form: context, choice, rationale)
- **`reference`** — Manage reference documents
- **`reinforce`** — Record reinforcement (provenance/display; does not affect current retrieval ranking — see §6.3)
- **`remember`** — Persist knowledge (cognitive verb for 'mpm add')
- **`resolve_theory`** — Resolve theory
- **`restore`** — Restore soft-deleted memory
- **`restore-db`** — Restore database from SQL dump
- **`review`** — Start spaced-repetition review
- **`rm`** — Delete memory
- **`route`** — Route prompt to mode/persona (Claude Code hook input)
- **`save-skill`** — Save skill from markdown file (--file, --name, --version, --force)
- **`scheduler`** — Scheduler service management (status|logs|start|stop|restart|version) — never launches the daemon
- **`session`** — Manage sessions
- **`set-weight`** — Set stored weight 0–100 (decay/LTM/provenance; does not affect current retrieval ranking — see §6.3)
- **`show`** — Show memory details
- **`shred`** — Remove memory from active state (hard delete + cascades; not byte erasure)
- **`skill`** — Skill CRUD, workshop, package import/export and the read-only package surface
- **`snooze`** — Suppress from recall (temporary)
- **`start`** — Recover/start configured MPM services via existing systemd units (--json)
- **`stats`** — Show memory statistics
- **`status`** — Show system status (incl. lesson proposals awaiting operator review)
- **`switch`** — Switch persona/mode interactively
- **`synthesize`** — Merge near-duplicate memories
- **`tasks`** — Manage scheduled tasks (upsert|list|delete)
- **`telemetry`** — Telemetry sidecar (ping|query|cost|observe|serve|version) — delegates to mpm-telemetry
- **`theories`** — List theories [pending|resolved|all]
- **`theorize`** — Propose theory (cognitive verb for 'propose_theory')
- **`theory`** — Theory CRUD
- **`topic`** — Manage topics
- **`tour`** — Walk through cognitive verbs (--demo auto-runs each step; --step N jumps)
- **`update`** — Update the runtime to a newer release (check, apply, rollback)
- **`version`** — Show version + build identity
- **`wake`** — Show wake context (--json, --strict)
- **`weaken`** — Record weakening (provenance/display; does not affect current retrieval ranking — see §6.3)
- **`why`** — Show artifact provenance (evidence + confidence + retrieval)
- **`work`** — Working context scratchpad — status|show|clear|promote

<!-- cli:end — auto-generated by `go run ./cmd/gen-cli`. Do not edit by hand. -->

---

## 9. Runtime Services

The Runtime is where MPM evolves. Services documented here are intentionally decoupled from Core — they may be redesigned, replaced, or removed without invalidating existing knowledge.

Three groups organize the runtime substrate: **Scheduling** (when system work fires), **Behaviour** (what governs and holds the agent at runtime), **Infrastructure** (the substrate plumbing that the other two depend on). External interface surfaces (MCP, CLI, registry) live in §6.4 and §8.

### Scheduling

#### Scheduled Wakes (Stateless, Opportunistic by Default)

*One-off reminders that surface on the next MCP call — no separate process required for self-scheduled work.*

The agent can defer work to a future moment with `mpm call mpm_wakes --payload '{"action":"schedule",...}'` and have the reminder surface automatically on the next call. The database is the queue, the next call is the dispatcher — no scheduler process required for this path.

```
mpm call mpm_wakes --payload '{
  "action": "schedule",
  "params": {
    "reason": "Check WC2026 R32 result for Germany",
    "target_time": "24h",
    "theory_id": "7383f1572d73bc9a"
  }
}'
```

`target_time` accepts either an absolute unix-epoch integer, an RFC3339 timestamp, or a relative duration (`30s`, `5m`, `2h`, `1d`, `7d`). Resolves to absolute at insert time and is returned in `target_iso` for log clarity.

The "agent has initiative" effect: any subsequent `mpm call` (CLI or MCP) that lands after `target_time` surfaces the wake inline as a `WakesPending` block in the response. The agent sees it, evaluates the reason, optionally schedules the next round. No missed reminders even if the agent is asleep — the next call after the target picks it up, marked with `overdue_secs` for honest accounting.

Companion tools: `check_wakes`, `list_wakes`. Architecture: `scheduled_wakes` table + composite index `scheduled_wakes_due(fired, target_time)` + FTS5 virtual table for content search. `CheckPendingWakes` runs in a single transaction (idempotent across concurrent callers).

**Wakes are one-shot.** A wake fires once, gets marked `fired=1`, and is retired by GC. For *recurring* workflows, use `scheduled_tasks` (the Agentic Cron surface — see below). The `recurring_rule` field that historically lived on `schedule_wake` is retired as of 2026-10-04; see the migration note further down.

**A wake whose `metadata` is not a parseable JSON document belongs to no partition.** A row whose metadata is present, non-empty and malformed is *corrupt*: it is never delivered by the fold, never claimed by the scheduler, never retired by a retention sweep, and never resolved by an agent — `mpm_wakes resolve` refuses it with the status `corrupt_metadata`. Its original bytes are preserved, because they are the only evidence of what the row was (a truncated `{"kind": "cron"` names a cron wake that cannot be read back). Every surface that meets one rejects it individually, with a diagnostic carrying those bytes, and carries on with the healthy rows: one corrupt row never blocks, delays or rolls back work on any other row. The `wakes_corrupt_metadata` health counter counts them. A *valid* but non-object document (`null`, `42`, `[]`) is **not** corrupt — it parses, so it is normalised to an empty object plus the audit note.

**Trade-off vs. a real-time push daemon:** MCP has no server-initiated messages over stdio, so `mpm-mcp` cannot fire a wake back to a sleeping agent. The opportunistic fold is the next-best mechanism — at-most-once-on-next-contact, not real-time. For Wimbledon R1, WC2026 group stage, and monthly Meshal reminder use cases this is sufficient. Real-time push would require an SSE transport change and is deferred.
#### Autonomous wake execution (mpm-scheduler + mpm-critic)

*System-kind wakes (snapshot, critic, GC, broadcast) execute unattended via the 60s ticker — for the tasks the agent would forget.*

For system-level actions that must run unattended regardless of user presence (pre-flight snapshots, critic audits, GC sweeps, broadcasts), `cmd/mpm-scheduler` is a companion Go daemon that consumes `scheduled_wakes` on a 60s ticker. Wakes tagged with `metadata.kind=snapshot|critic_audit|gc|broadcast` are dispatched to registered handlers and execute inline; after each handler returns, the scheduler calls MarkFired (`fired=1`) which here records the system-kind terminal transition (the handler's completion is itself the terminal event — internal to the scheduler, no separate user/agent ack is needed). The agent-owned kinds — `notification` (explicitly or untagged), `cascade` and `cron` — pass through to the opportunistic fold unchanged, and the fold delivers and retires them. `cmd/mpm-critic` is the standalone runner for one audit cycle — the scheduler's `critic_audit` handler shells out to it. Build via `make build` (to `.build/bin/`); promote to the install prefix with `make install` or `./install.sh`; ship under systemd as a user service for persistence. Both binaries are first-class artifacts (Go, no shell wrappers). The two-way bridge with `mpm-mcp`: `CheckPendingWakes` filters the SCHEDULER-owned kinds out of the opportunistic fold so the two surfaces don't race for the same wake.

**Wake ownership.** A wake kind has exactly one owner, and the fold only ever retires what it owns.

* The **agent** owns `notification` (explicitly, or by being untagged), `cascade` and `cron`. The opportunistic fold delivers those to the agent and retires them when the agent acknowledges them. `cron` rows are the recurring-task bookkeeping the agent acts on: they carry the `directive_id` the agent has to consult, and the scheduler's ad-hoc claim deliberately excludes them.
* The **scheduler** owns every other kind — `snapshot`, `critic_audit`, `gc`, `broadcast`, `cascade_summary`, `drill`, and any kind a future binary introduces. The scheduler runs them through a registered handler and retires them after the handler returns. Registering a handler for an agent-owned kind is refused, because the fold would retire the wake before the handler could run it.

The agent's list is an allowlist, so the default is deny: an unknown kind is not the agent's. The practical consequence for the public surface is that `mpm_wakes check` with `kinds=["*"]` surfaces every AGENT-OWNED pending wake and no scheduler-owned wake, and a `kinds` list naming a scheduler-owned kind surfaces nothing. A scheduler-owned wake that is already persisted is never reclassified, deleted or retired by an agent-facing operation.

**The default fold and the wildcard fold are the same predicate.** `CheckPendingWakes`'s no-kinds branch — the one every CLI and MCP request runs — filters to the same agent-owned allowlist as `kinds=["*"]`. It used to match notification wakes only, which meant the two kinds the fold owns but the default omitted (`cascade` and `cron`) were delivered to nobody: a `cron` wake became due, was invisible on every agent surface, and was eventually retired by the cron retention sweep with its `directive_id` undelivered. The `cascade` wake had the same fate, although its producer documents "immediate delivery on next check_wakes" and `check_wakes` without a `kinds` argument uses the default branch. One predicate for "what the fold delivers" is the point of the allowlist: a kind the agent owns is delivered by the fold, and a kind the scheduler owns never is.

**The delivery-state axis is scheduler-dispatch only, and the cron wake is now on the other side of that line.** The axis (`delivery_state` / `claimed_by` / `claimed_at` / `delivered_at` / `lease_expires_at`) records what the **scheduler** dispatched. It does not record what the **agent** received, so a fold-delivered row keeps `delivery_state IS NULL` and `delivered_at IS NULL` — "retired, never delivered", in the delivery-state design's own words — even when the agent did receive it. The corrections this raises for the axis (a `presented` state, a claim/lease so a crashed fold is reclaimable, and the scope decision itself) are recorded in [`docs/dev/issue-178-delivery-state-errata-2026-11-06.md`](dev/issue-178-delivery-state-errata-2026-11-06.md). The design document itself is frozen and unedited.

**Arming authorisation.** Ownership is enforced in both directions. The agent-facing scheduling surface (`mpm_wakes schedule`) may arm only the kinds the agent owns — `notification` (explicitly or untagged), `cascade` and `cron`. A request naming a scheduler-owned kind (`drill`, `broadcast`, `snapshot`, `gc`, `critic_audit`, `cascade_summary`) or an unknown kind is refused and no wake row is created. The refusal names the kind and the armable set, so the caller can correct itself.

The gate is at the agent-facing boundary, not in the DB-layer producer: `ScheduleWake` is shared with the internal producers — the scheduler's ingest handler, the cascade materializer, the wake reconcile loop and the cron task runner — and those keep their existing capabilities, including the kinds the agent may not arm. A `metadata.kind` that is present but not a string is refused as malformed, because such a wake is delivered by nobody and dispatched by nobody.

**Resolution authorisation.** The same policy governs the explicit, audited retirement path. `mpm_wakes resolve` names one wake id and retires it (`fired=1`, `fired_by="wake-resolver"`, one audit row). It may retire only the kinds the agent owns — `notification` (explicitly or untagged), `cascade` and `cron`. A scheduler-owned kind is refused with status `not_a_wake`, the wake stays pending, and the scheduler dispatches it as usual: retiring one would set `fired=1`, the scheduler's due-wake query selects only `fired=0` rows, and the handler would never run. An unknown or malformed kind is refused the same way. The reason taxonomy, the idempotent re-resolve behaviour (`already_resolved`, no second audit row), the audit attribution and the response envelope are unchanged. A cron wake is a `scheduled_wakes` row the agent owns — not a `scheduled_tasks` row — so `delete_task` does not apply to it and is no longer named as guidance.

**Resolution under contention.** The resolver reads the wake row and then writes it, in one transaction. That read-then-write pair is what makes a deferred transaction vulnerable: the read takes the transaction's read snapshot, and the write has to upgrade it to the write lock. Under WAL, any commit by another connection between those two points invalidates the snapshot, and the upgrade fails with `SQLITE_BUSY_SNAPSHOT` — a class that shares its primary code and its `"database is locked"` message with ordinary lock contention, is never serviced by the busy handler (so `busy_timeout` does not wait on it), and cannot be cleared by retrying the statement inside the same transaction. The remedy is a transaction restart against a fresh snapshot, which the substrate's transaction layer performs under a bounded budget. Two concurrent resolutions of *different* agent-owned wakes therefore both succeed: the loser's transaction is restarted rather than failed with `resolve wake: update: database is locked`. If the budget is exhausted the resolution fails with status `update_failed` and the wake is left pending with no audit row. The audit row is written outside the transaction, so a restart cannot duplicate the audit call — and that is the whole of the guarantee: it is a guarantee about the *call*, not about the row's existence. A normal successful resolution attempts to write one audit event, but the audit write is a separate, best-effort write and is **not atomic with the settlement commit** — a crash between the commit and the write, or a failure of that write itself, can leave a committed resolution with **no** audit entry. The guarantee is therefore *at most one* audit row per successful resolution: one in the normal case, and none if the audit write was lost — not *exactly one*.

#### Agentic Cron (Recurring Tasks)

*Recurring workflows with fail-fast directive validation — catch typos at upsert, not silent wake drops at 3 AM.*

For work that should run **on a schedule** rather than once, `scheduled_tasks` is the registry of recurring agentic workflows. The `mpm-scheduler` daemon's 60s tick loop polls `scheduled_tasks WHERE status='active' AND next_run_at <= ?` and, for each due task, injects a standard `scheduled_wakes` row in the same transaction as the `next_run_at` rollover. A daemon crash between injection and rollover cannot double-fire. The injected wake surfaces to the agent on its next MCP call via the standard opportunistic fold.

The injected row carries `metadata.kind=cron`, so it is an agent-owned wake, and the default fold delivers it on the agent's next call. The row also carries `metadata.directive_id` — the prime directive the agent has to consult — and the fold's `<system_wake_notification>` block renders that `directive_id` for the agent, so the agent does not need a follow-up lookup to find it.

**The cron retention window is the delivery deadline.** The scheduler's cron retention sweep retires a `cron` row once `CronRetentionWindow` (one hour) has elapsed since its `target_time`. That window is how long the delivery opportunity stays open: inside it, the fold delivers the row; outside it, the row is retired as dead weight and the next tick supersedes it. The retirement is a compare-and-set on `fired=0`, so a row the fold settled in the meantime is skipped rather than overwritten, and it writes an `expired.reason=cron_1h_retention` audit note into the row's metadata. A cron tick is recurring — `scheduled_tasks.last_run_at` records that the task ran — so a tick whose wake was never delivered is not a lost obligation; that is why the cron window is an hour and not the notification sweep's seven days.

**The audit note belongs to the sweep, not to the fold.** A swept row is distinguishable from a delivered one because the sweep writes `expired.reason=cron_1h_retention` into the row's metadata. The fold writes no note, and the fold's pipeline is `selected → COMMIT(fired=1) → presented`, so a crash between the COMMIT and the presentation leaves a row that is byte-identical to a genuinely delivered one. There are therefore **three** states, not two:

| state | `fired` / `fired_at` | metadata |
|---|---|---|
| **LOST** (the fold settled it, then crashed before presenting it) | `1` / set | no note |
| **SWEPT** (the retention sweep retired an undelivered row) | `1` / set | `expired.reason=cron_1h_retention` |
| **DELIVERED** (the agent received it) | `1` / set | no note |

`LOST` and `DELIVERED` are **indistinguishable** in the substrate. Opportunistic delivery is **at-most-once and not crash-safe**: a wake lost in the fold's crash window is not re-delivered (the row is `fired=1`) and, for a cron wake, not re-injected (the next tick is a new row). The delivery axis needs a `presented` write by the fold, plus a claim/lease so a crashed fold is reclaimable, before a cron wake can be called a delivery obligation — that is Stage B/C work, and the axis (`delivery_state` / `delivered_at`) is **scheduler-dispatch only** today, so a fold-delivered row keeps `delivery_state IS NULL` and `delivered_at IS NULL` ("retired, never delivered", in the delivery-state design's own words).

**The retention window does not bound the fold's batch.** The fold's batch is bounded by the **pending backlog**, and the backlog is bounded only while `cron-tasks × 60 rows/hour ≤ sweep capacity per hour` — where the sweep capacity is `CronRetentionNormalLimit = 60`/hour normally and `CronRetentionCatchUpLimit = 180` on catch-up. One one-minute cron task produces exactly 60 rows/hour and the sweep retires exactly 60/hour: balanced at one task. The **second** one-minute task produces 120/hour against a 60/hour sweep and the backlog grows by 60 rows/hour; from the fourth task it grows even in catch-up mode (240 produced vs 180 retired). `CronRetentionNormalLimit` must therefore be re-derived — together with the doctor's escalation ladder (60/240) — when a second one-minute cron task is added. The fold's own per-call delivery budget bounds what the **agent** receives per call; it does not bound the backlog, and it does not make a backlog that outruns the sweep deliverable.

```
mpm tasks upsert epistemic-compaction \
  "Nightly epistemic compaction" \
  "0 3 * * *" \
  mpm-seed-epistemic-compaction active

mpm tasks list
mpm tasks delete epistemic-compaction
```

Three split tools (matches the `schedule_wake` / `list_wakes` pattern — discrete beats multiplexed):

| Tool | What |
|---|---|
| `upsert_scheduled_task` | Create or update a recurring task. **Fails fast** if `directive_id` does not exist in `memories WHERE collection='directives'` — a single indexed SELECT catches the typo at upsert time rather than silently dropping the wake at 3 AM. |
| `list_scheduled_tasks` | Read all tasks ordered by `next_run_at ASC`. |
| `delete_scheduled_task` | Hard-delete. Most operators should set `status='paused'` via upsert for soft-stop. |

**Five-field cron syntax.** Standard format (`minute hour dom month dow`). `0 3 * * *` = daily 03:00 UTC, `0 0 * * 1` = weekly Monday midnight, `*/15 * * * *` = every 15 minutes. Parsed at upsert time by `github.com/robfig/cron/v3`; the daemon never parses cron on the hot path — it just reads the pre-computed `next_run_at` from the index.

**Re-upsert semantics.** Calling `upsert_scheduled_task` with an existing id recalculates `next_run_at` from now and updates the cron/directive/status. The existing row's `created_at` and `last_run_at` are preserved. Status='paused' for six months then status='active' does NOT backfill missed fires — it waits for the next cron occurrence from the unpause moment.

**Poison-pill handling.** If `CalculateNextRun` fails at rollover time (operator typo, mid-flight cron corruption), the offending task is `paused` rather than deleted, and the loop continues. Better to halt than to spin.

**Atomic transactional pattern.** The polling function wraps three operations in a single SQLite transaction:

```sql
BEGIN;
  -- 1. SELECT due tasks
  SELECT id, cron_expr, directive_id FROM scheduled_tasks
    WHERE status='active' AND next_run_at <= ?;
  -- 2. INSERT wake rows (one per due task)
  INSERT INTO scheduled_wakes (id, target_time, reason, created_by, metadata)
    VALUES (?, ?, 'cron:<task_id>', 'mpm-scheduler',
            '{"kind":"cron","source":"cron","task_id":"<id>","directive_id":"<id>"}');
  -- 3. ROLLOVER next_run_at
  UPDATE scheduled_tasks
    SET last_run_at=?, next_run_at=?, updated_at=?
    WHERE id=?;
COMMIT;
```

The wake injected by the cron engine has `reason='cron:<task_id>'` and `metadata={kind:'cron', source:'cron', task_id, directive_id}`. The `kind` tag is what the `check_wakes` kinds taxonomy matches on (`kinds: ["cron"]`), and it is also what makes the row agent-owned, so the default opportunistic fold delivers it. The agent sees the wake on its next call, parses `cron:` prefix to recognize the source, reads `metadata.directive_id`, looks up the directive via `mpm_context action=read_directives`, executes. **No new wake-handling code path** — the cron engine plugs into the existing wake queue.

**Companion schema** (for the database-design curious):

```sql
CREATE TABLE scheduled_tasks (
  id           TEXT PRIMARY KEY,        -- semantic slug (e.g., 'epistemic-compaction')
  name         TEXT NOT NULL,            -- human label
  cron_expr    TEXT NOT NULL,            -- '0 3 * * *'
  directive_id TEXT NOT NULL,            -- FK target: memories.id where collection='directives'
  status       TEXT CHECK (status IN ('active','paused')),
  last_run_at  DATETIME,
  next_run_at  DATETIME NOT NULL,        -- pre-computed; daemon polls on this column
  created_at   DATETIME,
  updated_at   DATETIME
);
CREATE INDEX idx_scheduled_tasks_poll ON scheduled_tasks(status, next_run_at);
```

The composite index on `(status, next_run_at)` is the daemon's hot path: a single indexed lookup, never a table scan, even with thousands of registered tasks.

**Architecture choice — why pre-compute `next_run_at`.** Three options were considered:
1. **Compute `next_run_at` at upsert, query it on the hot path** ← chosen
2. Store `cron_expr`, parse and evaluate on every tick — simple but blocks the daemon on cron parsing
3. Cache `next_run_at` but invalidate on cron change — adds a "stale read" code path

Option 1 wins because the hot path is a single indexed lookup; option 2 wastes CPU on every tick; option 3 introduces cache invalidation correctness concerns. The cost is that re-upserting a task recomputes the schedule from now (documented behavior, not a bug).

**Migration note (2026-10-04, Tranche B §10).** The `recurring_rule` field on `schedule_wake` was retired from the public API. Sending `recurring_rule` now produces the error: `recurring_rule is no longer supported on wakes; use the scheduled_tasks surface (mpm_wakes action=upsert_task, or \`mpm tasks upsert\`) for recurring workflows`. The `scheduled_wakes.recurring_rule TEXT` physical column is **retained as inert legacy storage compatibility only** — it is no longer read, written, or returned by any code path. A future schema-version bump can drop the column. See `internal/scheduler/wake_recurring_rule_*_test.go` for the regression coverage that pins the inertness contract.
#### Event Wakes — Active Dissemination (Arc 2)

*Other-directed pushes (rule bodies, resolutions, arbitration verdicts) propagate via the shared DB — pull becomes push for known events.*

Local scheduled wakes (above) are **self-directed** — the agent schedules a reminder for itself. **Event wakes** are **other-directed** — when an epistemic event lands (a new house rule, a contradiction resolution, an arbitration verdict), the shared DB pushes a wake to every other active session on the fleet.

```
mpm call mpm_wakes --payload '{"action":"check_pending_event","params":{"session_id":"..."}}'
```

**Deterministic dedup.** `wake_id = sha256(memory_id + ":" + target_session + ":" + content_hash)[:12]` is the PRIMARY KEY of `shared.bcast_event_wakes`. `INSERT OR IGNORE` is the dedup mechanism — database-level, O(1), race-free, no app-level state. Re-broadcasting the same content is a no-op; a rule body text change fires a new wake; a metadata-only update (e.g., `status=challenged`) does not.

**Three-state wake table.**

| Column | Purpose |
|---|---|
| `wake_id` (PK) | Deterministic sha256 prefix → dedup |
| `target_session` | FK to `shared.bcast_sessions` |
| `source_agent` | Who broadcast (operator + agent ID) |
| `memory_id` | The artifact that triggered the wake |
| `kind` | `rule` / `resolution` / `arbitration` / `memory` |
| `content_hash` | Drift detection |
| `rationale` | The WHY (non-negotiable) |
| `created_at` | Unix epoch |
| `fired` | Boolean; flipped to 1 by `CheckPendingEventWakes` in a transaction |

**Why this is different from a pull-based `query_global_rules`.** Federation (Layer 0 in §6.5) is pull: an agent decides to query, the system responds. Event wakes are push: the shared DB has decided something changed, and the change is **already in the agent's wake context** on the next call. No search, no cold-start, no missed signal — even a fresh process picks up pending wakes immediately.

**Auto-broadcast hooks.** Three operator commands trigger automatic broadcasts as a strict side-effect of the explicit `--confirm` / `--apply` / `--winner` flag. Auto-broadcasts are **non-fatal**: a broadcast failure does NOT roll back the underlying write. The resolution is ground truth; the broadcast is the notification. See §6.5 Layer 4 for the architecture and §6.5 Layer 3 for how the underlying rule/resolution/arbitration actually lands.

**Why the deterministic ID is the entire architecture.** Without the PRIMARY KEY, dedup is an application-level check: SELECT then INSERT, with a TOCTOU race. With the PRIMARY KEY, dedup is a database-level guarantee: `INSERT OR IGNORE` is atomic, idempotent, and O(1). The whole receiver-correctness story is the deterministic ID; the rest is plumbing.

For the schema, fan-out algorithm, test matrix, and smoke behind this section, see **Appendix B**.
#### Spaced Reinforcement Review

*Surface forgotten LTM memories for re-touch — knowledge decays if not exercised.*

```bash
mpm ops review --stale              # List the memories whose review is DUE
mpm ops review --promoted           # Show recently elevated LTM memories (a different question)
mpm ops review --ack <id>           # Record the operator's review of one memory
mpm ops review --ack-all            # Record the operator's review of everything due
mpm ops review --stale --days 30    # Widen the review window
mpm ops review --stale --limit 5    # Bound the listing
mpm ops review --ack <id> --decision weaken   # Review it and weaken it
```

**The eligibility rule.** A memory is due for review when all of these hold:

1. it is not soft-deleted, and it is not a directive;
2. it is durable enough to be worth reviewing — `is_long_term = 1` or
   `weight >= 5`;
3. its **review clock** is older than the window.

The review clock is `COALESCE(reviewed_at, last_accessed_at, created_at)`:
an explicit operator review if there is one, else the last retrieval, else
the creation. The `created_at` fallback is what keeps a **brand-new,
never-accessed memory from being instantly due** — it is not stale, it is
new — while a genuinely old, never-accessed memory still is.

`last_accessed_at` is a *proxy*, not a review: an agent can retrieve a
memory a thousand times, and a backlog that an agent's retrieval can silently
clear is not an operator backlog. The explicit review is what clears it.

**The window is one constant** (14 days), shared by the doctor's backlog
check, the dashboard's readiness row, this command and the MCP
`ReviewMemories` tool. The operator who follows the doctor's recommendation
is therefore looking at the same set the doctor counted.

**A review is an explicit operator act.** Listing never marks anything
reviewed; only `--ack` / `--ack-all` write. The review is recorded durably in
the `memory_reviews` ledger. The decision is `keep` (the default: the memory
was reviewed and stands — its weight, reinforcement count and content are
untouched) or `weaken`, which routes through the existing `WeakenMemory`
path. There is deliberately **no "delete" decision**: deletion has its own
command, its own confirmation semantics and its own irreversibility.

The stale queue covers **memories**, not directives. A directive is standing
policy read at wake time; it is never a vector-search candidate, and its
`last_accessed_at` is never written, so a directive in the queue could never
be cleared by doing the work. Directives are therefore excluded from the
review candidate set by the canonical directive predicate — the same one the
active-memory metric uses — while ordinary high-weight memories stay in the
queue untouched.

The doctor reports the backlog as a **count**, not as the length of a
candidate sample, and its recommendation names both steps — list, then
record — because a recommendation that only names a lister does not clear
anything.


---


### Behaviour

#### Session Memory Context (`wake`)

*The bootstrap surface — `mpm wake` returns mode, persona, topics, recent memories so the agent starts each session with full context.*

`mpm wake` surfaces the last session's mode, persona, topics, and recent memories — the agent's bootstrap context on startup.
#### Ephemeral Scratchpad (Working Context)

*Per-session Working Context with security-scanner-gated promotion — tentative thoughts survive in a protected space until they’re ready to defend.*

A per-session Working Context for hypotheses, intermediate state, and execution tracking that aren't ready for permanent memory. Single-row-per-session, 24h decay, atomic promote. The scratchpad sits between "thought I had this turn" and "memory I'm willing to defend." Convention enforced via the `flush_scratchpad` MCP tool description (survives fresh install without a database-resident skill).

**The four verbs:**

| Verb | What it does |
|---|---|
| `flush_scratchpad` | Overwrite the Working Context for a session. Idempotent on `session_id`. The convention is to overwrite (not append) to keep the context concise and avoid context crunch. |
| `read_scratchpad` | Retrieve the agent's current Working Context. Use at session start to recover state, mid-task to verify the latest checkpoint. |
| `discard_scratchpad` | Hard-delete the scratchpad without promoting. |
| `promote_scratchpad` | Atomically promote the Working Context into a permanent memory. |

**Working Context template.** When starting a multi-step task, scaffold the scratchpad using this exact markdown structure so the next agent (or your future self after a context refresh) can pick up cleanly:

```
Working Context
Goal: [What are we trying to achieve?]
Current State: [What was the last action taken?]
Completed:
  - [x] Step 1
Next Actions:
  - [ ] Step 2
Open Questions:
  - [Unknowns to resolve]
Relevant Context: [IDs of memories/skills in use]
Exit Criteria: [What constitutes completion? When do we wipe this?]
```

The `Exit Criteria` line is the discipline that prevents context crunch: without an explicit completion definition, agents keep working past the goal and accrue context needlessly. When the Exit Criteria is met, **wipe the scratchpad clean by passing an empty string** to `flush_scratchpad`. If you learned something durable during the task, `mpm_lessons action=propose` before wiping.

**The atomic rollback is the entire point.** `promote_scratchpad` runs the security scanner against the synthesized memory *inside* the same transaction as the memory INSERT and the scratchpad DELETE. If the scanner rejects (poison-phrase match, sensitive content, etc.), the entire transaction aborts: the scratchpad row survives for the agent to amend, and no memory row is created. A thought that fails the scanner is **not lost** — it is preserved for revision.

**Wake-context orphan surfacing.** A scratchpad from a session that never promoted becomes an *orphan* on the next wake. `mpm_context action=read_wake_context` includes an aggregate header (Fresh / Dormant / Expired counts) and a truncated thesis preview for each orphan. The agent's options: `promote_scratchpad` (commit), `flush_scratchpad` (amend), or `discard_scratchpad` (abandon). This closes the "agent crashed mid-thought" gap — even a process kill between flush and promote doesn't lose the work.

**Decision boundary vs `mpm_memory action=save`:** the scratchpad is for *tentative* thoughts — working hypotheses, half-formed theories, intermediate conclusions that may need revision. `mpm_memory action=save` is for *committed* facts. The promote path is the gate: if you're not ready to defend a thought against the security scanner and future challenges, it belongs on the scratchpad first.

**Trade-off vs. auto-promote-on-flush:** `flush` never auto-creates a memory. The agent must explicitly `promote_scratchpad` and pass the scanner. This is the right friction: tentative thoughts should be deliberate before they become permanent knowledge. A flush that auto-promoted would silently double the agent's memory-write surface, bypassing the scanner's intent.
#### Retrieval Observability Layer & Provenance Proxy

*Per-node telemetry for adaptive retrieval — reuse and success counts credited automatically when nodes are pulled into agent working memory or cited as lesson sources.*

The `retrieval_metadata` table is a 1:1 mapping with any cognitive node (Memory, Lesson, Decision, Theory, Skill). It tracks two signals: how often a node was surfaced into agent working memory (`reuse_count`, `last_retrieved_at`), and how often it actively helped produce durable knowledge (`success_count`). The schema is observability only — search ranking, FTS sorting, and cognitive-object schemas are unchanged. Future rankers can consult `retrieval_metadata` to blend a reuse-adjusted score; today `DefaultRanker` returns the FTS score unchanged.

**Automatic instrumentation.** The agent never manages these stats explicitly. Every `mpm_context action=read_wake_context` boot, every `mpm_memory action=query` result, every `mpm_lessons action=search` result, and every `mpm_skills action=read` call increments `reuse_count` and updates `last_retrieved_at` via `RecordRetrieval` — fire-and-forget, errors swallowed so telemetry never blocks the user-facing path.

**Provenance Proxy via `mpm_lessons action=propose`.** When the agent distils a lesson, the optional `source_ids` array records each cited node on the proposal, and the promotion credits each cited node with a `success_count` increment via `IncrementSuccess` (INSERT-or-UPDATE). A node that was already retrieved has its `success_count` bumped; a node cited from prior-session memory but not surfaced this turn gets a fresh row with `success_count=1, reuse_count=0`. The "Provenance Proxy" name reflects the design intent: from any successful lesson, the system can trace back to the cognitive nodes that informed it, even when those nodes were never re-read in the session where the lesson was synthesized.

The credit lands at the **promotion**, not at the proposal. `success_count` means "this node helped produce durable knowledge", and a pending proposal is not durable knowledge — so a proposal that is never promoted must not inflate the retrieval signal of the nodes it drew on.

```json
{
  "fact": "When SaveSkill is force-overwriting an older version, the semver comparison must run — hardcoded is_latest=true via the metadata init was the production bug.",
  "type": "warning",
  "tags": ["mpm", "skills", "semver"],
  "source_ids": ["skill:agentshell-v1.0.0", "skill:agentshell-v2.0.0"]
}
```

The promotion resolves each cited id's `node_type` against the database (the artifact's own collection, or the lessons table) and falls back to `memory` for an id that names no known artifact. The promotion's response includes a `credited_sources` count so the operator can verify the provenance was wired.

**Diagnose with `explain_retrieval`.** The MCP tool `mpm call explain_retrieval --payload '{"query":"..."}'` runs a standard FTS search and returns a per-node diagnostic markdown block: Base FTS Match score, Reuse Count, Last Retrieved timestamp, Success Count. The retrieval ordering is identical to `mpm_memory action=query` — the `bm25()` rank is preserved. `explain_retrieval` layers observability on top; it does not alter ranking.

**Why observability first, ranking later.** The system records retrieval patterns for a month before any ranker consults them. Today, `reuse_count` and `success_count` are facts the operator can read; tomorrow, a future ranker can use the same data to promote frequently-cited memories and demote never-reused ones. The schema, the instrumentation, and the UPSERT path are the durable substrate; the ranker is the consumer that hasn't shipped yet.
#### XITL Stance Hot-Swap

*Runtime mode/persona switching without restart — the directive prints to stdout, the host injects it, the agent adopts it on the next turn.*

`mpm ops stance assume <mode> <persona> <rationale>` switches mode/persona at runtime with no restart. The new directive prints to stdout; the host captures it and injects it into the session, so the agent reads and adopts it on the very next turn. `mpm ops stance synthesize <name>` generates a JIT ephemeral persona from a prompt; `mpm ops stance promote` flushes it to a permanent `.md` file.
#### Security Scanning

*19 regex patterns gate every memory write — blocked content goes to the mirror log but never reaches the database.*

Content scanned against **19 regex patterns** (API keys, JWTs, SSH keys, connection strings, password patterns) before any database write. Blocked content goes to `mirror.jsonl` but never reaches the database. Coverage enforced by a static-analysis test that walks every function containing a literal `INSERT INTO memories` and verifies the function (or its caller) calls the scanner.
#### Directives (Prime Operating Principles)

*Prime operating principles stored as memories — non-negotiable behavioral rules that govern every turn.*

Directives are the agent's **prime directives** — non-negotiable behavioral principles that govern how it operates. Unlike modes (which govern retrieval parameters) and personas (which govern tone), directives are the hard rules: the things the agent must and must not do on every turn.
#### Reflex Engine — two-tier behavioral rules

| Tier | Lives in | Loaded | Examples |
|---|---|---|---|
| Prime Directives | SQLite `collection='directives'` | Always, via `mpm_context action=read_directives` | "Always log contradictions as challenge evidence, never overwrite" |
| Mode Directives | `mode/*.md` files | Only when the agent is in that mode | "Query confidence history on suspicious memories before debugging" |

Storage: `collection='directives'` (MCP path) or legacy `is_prime_directive = 1`. Both read paths query `WHERE (collection = 'directives' OR is_prime_directive = 1) AND deleted_at IS NULL`, so a directive is visible from every consumer regardless of which identifier was set.

Elevation: `mpm call mpm_memory --payload '{"action":"save","params":{"fact":"Always verify before acting","collection":"directives","tags":["prime_directive"]}}'`.

The `mpm_context action=proactive_recall_hint` engine also elevates directive-adjacent memories when the current conversation context matches their semantic territory.
#### Baseline Cognitive Bootstrap

MPM ships five reference directives that close the system's most important cognitive loops: wake-context reading, session-end cluster triage, wake triage, daemon health, and epistemic compaction.

They are seeded **automatically** when the database is first created — every production constructor applies the registry, so a fresh install is never directive-blind. `mpm ops init directives` re-runs the same idempotent seed; it is useful after an accidental shred, or to seed the shared database of a multi-agent workspace. Re-running is safe: local edits to a seeded directive are preserved, never silently overwritten.

Because the seed is automatic, a fresh install reports `0 created, 5 skipped` — the rows are already there. A skipped row is not a failure.

**Retention (policy, issue #59 — Option B).** **An active registry-backed bootstrap directive is standing system policy, not an ordinary memory. Its retention follows registry membership rather than age, access frequency or embedding status.**

Four rules, and the fourth is the one that is easy to get wrong.

**1. Active registry directives are protected from generic pruning.** Every automatic reclamation path in the substrate excludes directive rows through the canonical `DirectiveExclusionClause` — the never-accessed and low-weight rules in `AutoPrunePolicy`, the age-based `PruneOlderThan`, the legacy `PruneNeverAccessed`, the expiry-based rules in `AutoPrunePolicy` / `PruneExpired`, the cluster consolidation in `ConsolidateMemories`, and the `gc --purge` sweep. The exemption recognises both identifiers (`collection='directives'` and `is_prime_directive=1`), so operator-edited and legacy directive rows are covered alike.

The consolidation exclusion is load-bearing rather than decorative. A seeded directive carries `weight=10`, so it satisfies the consolidation query's `weight > 1`; it survived only because directives hold no vector by design and clustering compares two vectors. A protection that rests on "directives have no vector" is a protection that rests on embedding status — which this policy explicitly rejects. An embedding backfill, or a directive that arrived with one, would have made standing policy eligible for cluster consolidation.

**2. Never-accessed directives never become automatic deletion candidates.** The directive read path does not write `last_accessed_at`, so every directive is permanently "never accessed". An access-based rule would therefore select all of them, forever, and depend on boot-time revival to undo its own damage. Standing policy does not need reinforcement and is not a candidate for it.

**3. A directive removed from the registry becomes eligible for explicit, auditable cleanup.** Removing an entry from `SeedDirectives` is a code change, not a runtime event, so the substrate cannot observe the moment of de-registration — by the time the new build runs, the row is simply there and the registry no longer mentions it. What it *can* observe is the marker the seeder wrote: `metadata.provenance.source = 'baseline_cognitive_bootstrap'` distinguishes a row the baseline wrote from an operator-authored directive. `mpm ops init directives` reports the rows whose stable ID is no longer in the registry, so the operator can choose.

**The report carries no directive text by default.** The report is a log: it is printed to stdout, so it lands in a terminal scrollback and in CI output, and the directive text is the operator's own policy. The default line therefore names the candidate, its age, and any seeded task that still points at it — and nothing more. The content is one explicit flag away: `mpm ops init directives --show-content` includes a preview of each candidate's text. That split matters because a de-registered directive **cannot be distinguished from a customised one** — removing a registry entry is a code change, so there is no registry text left to compare the row against, and "pristine" and "customised" are unknowable after the fact. The operator can only tell by reading, so the reading must be *available*; and because it is the operator's own policy text, the reading must also be a deliberate act rather than a side effect of running a maintenance command.

**4. Eligibility is not authorisation.** This is the distinction the policy turns on. *Eligible* means the substrate can tell you that a row is former standing policy and you may act on that. *Authorised* means something actually deletes it. **MPM never conflates the two, and it never reclaims a directive automatically — whatever the registry status.** A de-registered directive is not reclaimed by age, by access, by expiry, by consolidation, or by any future sweep. It stays until an operator acts, through the explicit routes that already exist and are unaffected by registry membership: `mpm call mpm_memory action=delete` (reversible) and the operator-only shred (irreversible). There is deliberately no `--prune` flag: adding one would be introducing an automatic cleanup mechanism to close a policy question, which the question explicitly forbids.

**User-authored and customised directives are never at risk from a registry change.** The orphan report only selects rows that carry the seeder's provenance marker. A directive the operator wrote is policy the operator wants; registry membership says nothing about it, because it was never in the registry, so it is never reported as an orphan and never becomes eligible for cleanup. The same holds for a *customised* seeded directive that is still in the registry: it is protected as an active registry member, and the seeder preserves the operator's edit rather than overwriting it.

**The bootstrap and reseeding guarantees are unchanged.** The registry is still applied at every boot, still idempotent by stable ID, and still preserves operator edits — a drifted row is flagged, never overwritten, and a soft-deleted row is revived with the operator's content intact. Retention is a separate question from seeding, and the two do not interfere: registry membership decides *eligibility for the operator's explicit cleanup*, and nothing else.

> **Implementation note:** The reference directives live in `internal/core/seed/directives.go`. The bootstrap command detects existing directives by stable ID and skips them; local edits to a seeded directive are preserved, never silently overwritten. The registry-membership model — `RegistryDirectiveIDs`, `IsRegistryBackedDirective`, `OrphanedDirectives` — lives in `internal/core/seed/retention.go`, and the marker it reads is written by the single metadata builder in `internal/core/seed/engine.go`, so the writer and the reader cannot drift apart.

#### Multi-Framework Scope

Directives can target a specific agent framework, the whole substrate, or both at once. Scope lives in metadata JSON on the directive's `memories` row; evaluation is centralised in MPM core, not in agent plugins.

Grammar (flat, case-sensitive strings):

```text
scope = "global" | "framework:<id>"
```

- `"global"` — every agent framework receives this directive
- `"framework:<id>"` — only the named framework receives it. The id is an arbitrary string recorded from `MPM_PROVENANCE_FRAMEWORK`; `opencode` and `claude-code` are the ids the supported adapters set. Ids of retired adapters (`pi`, `hermes`, `openclaw`) remain valid vocabulary for existing rows.
- empty / unset — treated as `"global"` at materialisation time (legacy-row backward compat — rows seeded before scope existed match the same predicate)

How a framework identifies itself: the MCP host exports `MPM_PROVENANCE_FRAMEWORK=<id>` on the `mpm-mcp` child process env (the canonical name, same pattern as `MPM_ACTIVE_MODE`/`MPM_ACTIVE_PERSONA`). `mpmcli.ActiveContextFromEnv` reads `MPM_PROVENANCE_FRAMEWORK` first and falls back to the legacy alias `MPM_FRAMEWORK` (used by the shipped `agent_installation/` adapters for backward compatibility), populating `ActiveContext.FrameworkName` in either case. The MCP `handleReadDirectives` uses that to filter via `ReadDirectivesForFramework(fw)`. When both env vars are unset, `FrameworkName` defaults to `"mcp"` — existing single-MCP callers see no behaviour change.

Resolution model (additive union, evaluated by MPM):

```text
Active Directives = Global(Directives) ∪ MatchingScoped(Directives, fw)
```

Global directives always apply. Framework-scoped directives are added on top — they never replace global invariants, so a `framework:opencode` row can never accidentally swallow `mpm-seed-read-wake-context`. Within the active set, deterministic ordering by `StableID` ASC keeps the agent's wake context byte-stable across runs.

Operational example:

```bash
# 1. Tag the agent framework (the OpenCode adapter sets this for you)
export MPM_PROVENANCE_FRAMEWORK=opencode

# 2. Seed a framework-specific directive when that host's tool conventions diverge
mpm call mpm_memory --payload '{
  "action":"save",
  "params":{
    "fact":"OpenCode-specific behavioural rule",
    "collection":"directives",
    "tags":["prime_directive","opencode"],
    "metadata":{
      "scope":"framework:opencode",
      "stable_id":"opencode-tool-conventions-v1"
    }
  }
}'

# 3. Verify the wiring — the admin view shows every directive regardless of scope
mpm directives

# 4. Runtime agent wake context reflects only the applicable subset,
#    and the response envelope reports which scope was applied
mpm call mpm_context --payload '{"action":"read_directives","params":{}}'
# → response: { "success":true, "directives":[...], "count":N, "framework":"opencode" }
```

##### Precedence and conflicts

1. **Additive, not replacement.** Framework-specific directives augment global directives. They never overwrite or suppress a global invariant.
2. **Tiered overlay.** With a shared DB attached, `ReadDirectivesForFramework` returns the union of the local baseline and the shared overlay, deduplicated by id. On an id collision the **shared row wins** — the shared DB is the multi-agent authority. Sorting is by ascending id, so the returned set is byte-stable across runs.
3. **Deterministic ordering.** Within an active set, directives are ordered by ascending `StableID`.
4. **Conflict boundaries.** Two directives carrying contradictory behavioural rules are an authoring defect in the seed registry, not a runtime condition to resolve. There is no override weighting and no numerical priority field — deliberately, because a priority field turns every authoring mistake into a silent precedence puzzle.

##### Tiered fallback seeding

```text
Tier 1  LOCAL bootstrap  ── always seeded at NewDatabaseManager boot
Tier 2  SHARED overlay   ── union when MPM_SHARED_DB is attached
```

The constitutional baseline directives are auto-seeded into the **local** store at boot: `NewDatabaseManager` runs `seed.ApplyDirectives` after `initUnifiedSchema`, so a standalone runtime with no attached shared DB is never directive-blind. The hermetic test constructor (`NewDatabaseManagerForDB` + `InitSchema`) deliberately does not seed, so fixtures assert against their own rows.

Seeding is idempotent, keyed on stable id:

| Row state | Outcome |
|---|---|
| Live, content matches the seed | Skipped |
| Live, content has drifted | Operator's edit preserved, flagged `Updated` |
| Absent | Inserted (`Created`) |
| Soft-deleted | **Revived** with current seed content (`Created`) |

The revive case matters: a shredded baseline still occupies the stable-id primary key, so a plain `INSERT OR IGNORE` would be silently swallowed while reporting "Created". The baseline is non-negotiable, so re-init undeletes it. That makes `mpm ops init directives` the documented recovery path after an accidental shred or a decay sweep.

##### Liveness is sentinel-agnostic

Legacy installs wrote `deleted_at = 0`; current code writes `NULL` and soft-deletes with a Unix-epoch value. Both `ReadDirectivesForFramework` and the seed dedup treat liveness as `COALESCE(deleted_at, 0) = 0`, so a legacy database surfaces its directives instead of silently reporting an empty baseline. Operators with pre-2026-08-19 databases should normalize once:

```sql
UPDATE memories SET deleted_at = NULL WHERE deleted_at = 0;
```

This also restores visibility of any other `deleted_at = 0` memories, which every current reader treats as live.

##### Authoring rules

1. **Constitutional invariants must be global.** Any rule governing storage integrity, transaction safety, write read-backs, or audit retention uses `scope = "global"`.
2. **No framework assumptions in global directives.** Write them in third-person, framework-neutral language. Never reference a specific CLI flag, JSON-RPC envelope quirk, or harness hook in a global directive.
3. **Framework directives must be additive.** Keep them to integration mechanics, local context constraints, and tool-invocation ergonomics — never behaviour that belongs to every agent.

#### Skills (Procedural Memory)

*Markdown-frontmatter procedures stored as `collection='skills'` rows — discoverable via list / read / proactive_recall_hint, shareable to shared DB with operator consent.*

Skills are the fourth cognitive collection (alongside memories, lessons, directives). Where a directive says "always log contradictions as evidence" (a *rule*), a skill says "to handle an agentshell config update, call `agentshell_get_config`, then `agentshell_set_css_var`" (a *procedure*). Skills do not run on their own — the agent reads the steps and interprets them.

##### Format

A skill is a single markdown document with YAML frontmatter. Only `name` and `version` are required; the rest are surfaced to discovery tiers.

```markdown
---
name: agentshell
version: 2.0.0
description: Configure the AgentShell WordPress theme.
when_to_use: agentshell, theme, MCP config
domain: wordpress
constraints:
  - never edit header.php directly
  - always read get_config before writing
steps:
  - call: agentshell_get_config
  - call: agentshell_set_css_var
---
# AgentShell

Full markdown body. The agent reads the body for context; the steps
in frontmatter are guidance, not a workflow engine — the agent
interprets and adapts.
```

The complete frontmatter contract: `name` (required), `version` (required semver), `description`, `when_to_use` (discovery hook), `domain`, `constraints`, `steps` (each is `{call: string, args_from?: string}`). Invalid frontmatter (missing name or version, unterminated YAML block) is rejected at save time.

##### Authoring

Three paths exist, each routed through the secret/poison scanner — no write path bypasses `ScanContentForWrite`, enforced by both `TestScannerCoverage_AllMemoriesWritersScanContent` (static AST walk) and `TestScannerCoverage_SkillsWritePaths` (runtime end-to-end check):

| Path | When to use it |
|---|---|
| `mpm save-skill --file path/to/SKILL.md` | Operator curation from terminal — you have a finished markdown file with frontmatter |
| `mpm call mpm_skills --payload '{"action":"save","params":{...}}'` | Programmatic creation by the agent — the caller already has content and version |
| `mpm skill workshop --file request.json` | Guided formation or refinement — see the Skills Workshop section below |

The first two paths assume the caller already knows the skill is worth storing. The third path is the **formation/refinement gate**: it evaluates whether the proposed procedure actually belongs in the procedural-memory layer, derives a deterministic version when refining, and only writes when the decision model + validation + duplicate checks agree.

Saving the same `(name, version)` pair requires `force=true` — silent overwrites are rejected. Saving a new version for an existing name flips the prior version's `is_latest` to `0` in the same transaction and stamps `supersedes` linkage, so older versions remain queryable but no longer advertise themselves as current.

##### Package immutability — the `package_immutable` refusal

**A skill that owns a package cannot be overwritten through the legacy single-document write path.** `mpm save-skill --force`, `mpm skill add --force` and the MCP `mpm_skills save` action with `force: true` all refuse such a skill with the distinct `package_immutable` refusal, on both the CLI and the MCP surface.

The refusal is **fail closed**: nothing is written — not the content, not the metadata, not the provenance, not the package manifest, not the file rows, not the blobs. The old projection and the package entrypoint cannot diverge, because neither moves.

The reason is that the legacy force path replaces `memories.content` **in place**, under the same id. For a packaged skill that would give one id two documents: `read` would return the new body while `read_file(SKILL.md)` returned the old bytes, `projection_sha256` would stop describing `memories.content`, and the package row, the file rows and the blobs would all still describe the previous document. The refusal is the only outcome that keeps those two views identical.

The refusal applies to a **soft-deleted** packaged skill too. A soft shred preserves the skill row and — through the foreign key — the package row, so the package stays soft-shredded until it is explicitly re-imported; the legacy force path does not resurrect it.

A skill with **no** package row is unaffected. `force=true` still overwrites an ordinary skill in place, still resurrects a soft-deleted ordinary skill, and still refreshes its provenance.

The guard is transactionally safe: the check and the write share one transaction, and the `UPDATE` carries the guard's condition in its own `WHERE` clause, so the check and the write are one atomic statement even against a stale snapshot. There is no time-of-check/time-of-use window — a package row cannot appear between the check and the write.

##### The refusal covers every single-document write path, not just the force path

The refusal above guards `mpm save-skill --force` / `mpm skill add --force` / `mpm_skills save` with `force: true`. It also guards the two **public** single-document write paths, which perform the same in-place replacement under the same id.

| path | what it replaces | how it is reached |
|---|---|---|
| `DatabaseManager.UpdateMemory` | `memories.content`, the tags, the whole metadata column, the embedding and its provenance columns (`embedding_source`, `embedding_dimension`, `embedding_model`), the content hash and the timestamp | it is a **`CoreDB` interface method**, so it is reachable by the MCP substrate wiring, the `mpm call` internals and any downstream implementation of the interface |
| `MemoryStore.UpdateMemory` | the same set | it is the `MemoryStore` method; it is **not** a `CoreDB` method, and its signature differs from the manager's (`tags []string` rather than `tags map[string]interface{}`) |

Both raise the **same** refusal, with the same `package_immutable` classification, and both are fail closed: nothing is written — not the content, not the tags, not the metadata, not the embedding, not its provenance, not the content hash, not the timestamps. The guard's condition is folded into each `UPDATE`'s own `WHERE` clause, exactly as in the force path, so the check and the write are one atomic statement.

Both paths apply the **same embedding-provenance contract** (issue #256). When `EmbedText` produces a replacement vector, the same single `UPDATE` stores the vector and stamps `embedding_source = 'provider'`, `embedding_dimension = len(embedding)` and `embedding_model` from the active embedding fingerprint. When no replacement is available — an absent/disabled provider (`nil, nil`), a provider error, or an invalid zero-length vector, which `EmbedText` treats as an error — both the existing vector and its existing provenance columns are preserved unchanged. A stored stale or invalid dimension is therefore preserved on a no-replacement update and replaced with the actual vector length when a replacement is written. The two paths remain independent implementations, but these update/provenance semantics are pinned together by tests on both.

A skill with **no** package row is unaffected on every one of these paths: an ordinary skill and an ordinary memory are still updated in place, exactly as before.

**The guard reads the same database the write writes.** A `MemoryStore` can carry a `DatabaseManager` and its own handle, and `s.execTracked` prefers the manager's pool. The guard's read follows the same preference, so a store that carried both handles pointed at *different* databases could never have its write land in one database while its package check read the other.

**The local schema carries the package tables on every path.** The guard's condition names `skill_packages` in its own `WHERE` clause, so a schema without that table would make the guard's statement itself fail — breaking an *ordinary* write rather than protecting one. Both the managed path (`DatabaseManager.InitSchema`) and the standalone path (`MemoryStore.InitSQLite`) therefore install the same **local-only** package-table slice (`SkillPackageTables`), and neither installs it in the shared database.

##### The package's metadata contract — `package_metadata_immutable`

A packaged skill's projection row carries two metadata keys that are not decoration. They are the row's claims about the package, and they are part of its **identity**, **integrity** and **versioning** contract:

| key | what it claims | who reads it |
|---|---|---|
| `version` | the package's effective version | the verification's `version_identity` check compares it with the package row's version and with the version the skill id names; the name→latest resolution reads it from the metadata |
| `content_hash` | the projection's own content hash — the same SHA-256 the manifest records as `projection_sha256` | the skill read surfaces it for the dedup and drift checks |

So the legacy metadata patch path — `mpm_memory`'s `patch` action, `mpm patch-memory`, and the epistemology handlers — may not change either of them on a packaged skill. It raises a refusal with its **own** code, `package_metadata_immutable`, classified as a conflict like `package_immutable` and countable apart from it.

The refusal is **fail closed**: the guard runs inside the patch's own transaction, before the `UPDATE`, so not the metadata, not the timestamp and not the FTS index move.

The guard's row read mirrors the `UPDATE`'s own predicate (`deleted_at IS NULL`), so a **soft-deleted** row is not guarded: the `UPDATE` does not touch it, and the patch keeps its pre-guard behaviour — the refusal is "memory not found or deleted", not a metadata conflict.

**Its atomicity is the transaction's, not the `WHERE` clause's.** The two refusals are atomic with their writes by *different* mechanisms, and the difference is part of the contract:

- the **content** path folds the guard's condition into the `UPDATE`'s own `WHERE` clause (`AND NOT EXISTS (SELECT 1 FROM skill_packages WHERE skill_id = ?)`), so the check and the write are **one atomic statement**;
- the **metadata** path shares **one transaction** with the `UPDATE`, so the check and the write see **one snapshot**. A package row that appears after the check cannot be seen by the write either: SQLite refuses to promote a stale snapshot to a write (`SQLITE_BUSY_SNAPSHOT`), so the write cannot land on a state the check did not see.

The metadata path's transaction is the substrate's own **retrying** transaction (`DatabaseManager.WithTx`), not a bare `BEGIN DEFERRED`. The reason is the guard itself: the guard is a read, and a read is what establishes a transaction's snapshot, so a deferred transaction whose first statement is a read cannot later be promoted to a write if another connection committed in between. `WithTx` **restarts the whole transaction** on a snapshot conflict, which takes a fresh snapshot and replays the patch — and the patch is idempotent, so the replay is safe.

The guard is deliberately **narrow**, and the narrowness is part of the contract:

- it applies **only** to a row that owns a package row. An ordinary memory and an ordinary (unpackaged) skill keep every metadata key they always had;
- it applies **only** to the two keys above. A patch that touches any other key — `status`, `note`, `confidence`, anything — lands exactly as it always did;
- it applies **only** when the patch would actually **change** the key. A patch that names a protected key with the value it already holds leaves **the protected key** identical and is permitted — the patch's *other* keys land exactly as they always did. A blanket prohibition on the key's mere presence would refuse writes that change nothing, which is a broader prohibition than the contract requires.

A protected key that holds something other than a **string** — a number, an object, an array — is a **malformed** row: the contract's comparison cannot be made precisely on it (two distinct JSON numbers can be the same float64, and an object compares as its serialised text). A malformed row is refused **outright** — every patch on it is refused — because the alternative is to reason about a value the contract does not describe.

`is_latest` is deliberately **not** protected: it is the substrate's own semver bookkeeping across a skill's versions, no package verification check reads it, and the substrate's own save path owns it. `author`, `promoted_at` and `decay_floor_days` are attribution and retention policy, not the package's identity.

**The comparison is SQLite's, not Go's.** The guard compares the protected key's value before the patch with its value after the patch, and it asks the engine for both: the "after" value is computed by the very same `json_patch` the `UPDATE` applies, and both values are read with SQLite's `json_type` and `json_extract`. It does **not** decode the metadata document into a Go map, because a document can be valid JSON that a Go map cannot represent — a number outside float64's range, for instance — and a Go-side decode of the whole document would lose *every* key to that one undecodable value, missing a real change to `version`.

The type is compared as well as the value, so an **absent** key is distinguished from a key whose value is JSON `null`, and a text version is distinguished from a numeric one. A patch that replaces the metadata document with a non-object destroys every protected key the row carried, and is refused the same way.

##### Retention — skills are exempt from age-based pruning

**The age-based prune (`mpm prune --older-than <n>d`) never removes a skill.** The exclusion is a `collection` filter on the delete statement itself (`SkillsExclusionClause`), so it protects **every** skill — packaged or not, in every version.

The blast radius is wider than "packages", and it is stated here rather than discovered by an operator: **an operator who has been using `--older-than` to reclaim space from stale skills will find that it silently stops doing anything for skills.** There is no error, no warning, and no count of skipped rows. The reported deletion count remains exact — it counts the rows that were deleted, never the rows the statement skipped.

The exemption is **blanket** rather than package-aware, and that is deliberate. A package's bytes have no second copy, so an age-based delete of a packaged skill destroys content that exists nowhere else. A package-aware `NOT EXISTS` check would preserve age-based pruning for ordinary skills, but it puts a per-row check inside a bulk delete — which leaves a race between the check and the delete — and it is a larger change to a statement that carries exactly one exclusion clause. The blanket form mirrors the existing directive exemption (`DirectiveExclusionClause`), which is the precedent for a collection-scoped exemption in a hard delete.

The other pruning operations keep their existing contracts: `PruneNeverAccessed`, `PruneExpired` and both `AutoPrunePolicy` rules are unchanged. Skills are `is_long_term = 1` with a `NULL` `expires_at`, so no expiry rule reaches them either.

**Deliberate removal is unaffected.** `mpm skill delete` soft-shreds a skill and `mpm skill shred` hard-deletes it, cascading to the package row and the file rows; the blob becomes an unreferenced garbage-collection candidate. The exemption removes the unintentional, bulk, age-based destruction of content that exists nowhere else — it does not remove the operator's explicit routes.

##### Skills Workshop

The Skills Workshop is the formation/refinement gate for procedural knowledge — the missing layer between "we keep rediscovering this procedure" and "this skill is durable." It extends the existing `mpm_skills` tool with a single `workshop` action; the underlying persistence and validation architecture is unchanged. Both the CLI (`mpm skill workshop`) and the MCP aggregator (`mpm_skills` action `workshop`) call the same canonical `internal.RunWorkshop` pipeline — the CLI is a thin JSON-loading shim, not a duplicate pipeline.

The Workshop exists because *not every useful observation is a skill*. Skills compete for discovery attention, share the substrate with lessons and memories, and require maintenance. The Workshop gates publication so that:

- only a **procedure** (a "how to act" that the agent will repeat) is eligible to become a skill
- **judgment** (reasoning/choice guidance) and **knowledge** (information to recall) are rejected and routed elsewhere — to `mpm_lessons save` or `mpm_memory save`, not to the skill collection

The agent's role is to **form** or **refine**; the Workshop's role is to decide whether the proposal is skill-shaped and, if so, to write it.

**The decision model.** Each request carries a `decision_model` that scores the proposal along four axes (each integer 0..5) plus a `boundary` enum:

| Field | Range / values | Meaning |
|---|---|---|
| `reusability` | 0–5 | How often will this procedure recur across sessions or contexts? |
| `non_obviousness` | 0–5 | How hidden is this from existing documentation or skill catalog? |
| `stability` | 0–5 | How unlikely is the procedure to change materially in the near term? |
| `leverage` | 0–5 | How much downstream value does reusing this procedure unlock? |
| `boundary` | `procedure`, `judgment`, `knowledge` | What kind of knowledge is this? See below |

`boundary` is the gate that distinguishes a skill from a lesson or a memory:

- `procedure` — "how to act." Eligible for the skill layer.
- `judgment` — "how to choose." Reasoning/decision guidance; route to `mpm_lessons` or `mpm_decisions` instead.
- `knowledge` — "what to know." Information recall; route to `mpm_memory` instead.

The numeric total (`reusability + non_obviousness + stability + leverage`, range 0–20) is the *first* gate, but not the only one. The full outcome path is:

1. `boundary != procedure` → **rejected** (the workshop refuses to publish non-procedures regardless of score).
2. `total <= 3` → **rejected**.
3. `total 4..5` → **candidate** — return the proposal so the caller can decide whether to publish it via a direct `mpm_skills save`.
4. `total >= 6` → **published**, *subject to* later downgrade. The Workshop runs additional checks (when_to_use quality, duplicate detection against existing skills, frontmatter validation). Any of those checks can flip a `published` to `candidate` before the row is written.

`mpm skill workshop --help` is the exhaustive invocation reference (boundary vocabulary, change_type mapping, full JSON envelope).

**Form.** `mode: "form"` is the path for a *new* skill. The caller supplies a proposed procedure as the `proposal` (name, version, when_to_use, steps, constraints). Publication is not automatic merely because the caller requested a skill — the decision model + validation + duplicate checks decide. The three outcomes:

- **`published`** — the skill was written through the canonical skill persistence path (`SaveSkill` → secret/poison scanner → `collection='skills'` insert). `skill_id` is populated and the row appears in `<available_skills>` on subsequent wake contexts.
- **`candidate`** — the proposal was generated but did not pass every gate. The response carries a `save_payload` — the exact `params` dict to hand to `mpm_skills` action `save` if the caller wants to publish anyway. Candidates are *not* silently persisted.
- **`rejected`** — not skill-worthy. `reason` names the gate (e.g. `decision_total_below_threshold`, `non-procedure boundary: knowledge`, `refine_target_not_found`). The caller may save a memory or lesson instead.

Idempotence: a second `form` request with the same `(name, version)` and the same content hash returns the existing `skill_id` without rewriting — safe to retry on transient failures.

```bash
# Form — author a new skill
mpm skill workshop --file form.json
```
```json
// form.json
{
  "mode": "form",
  "decision_model": {
    "reusability": 2, "non_obviousness": 2, "stability": 2, "leverage": 2,
    "boundary": "procedure"
  },
  "proposal": {
    "name": "release-checklist",
    "version": "1.0.0",
    "domain": "release",
    "description": "Pre-release smoke checks for MPM changes",
    "when_to_use": "before cutting a release, smoke-checking migrations, scheduler, and CLI",
    "steps": [{"call": "run the smoke test"}],
    "constraints": []
  },
  "task_context": "Repeated pre-release sequence",
  "workflow_description": "check migrations, scheduler, CLI"
}
```

The MCP equivalent for agents:

```bash
mpm call mpm_skills --payload '{
  "action": "workshop",
  "params": { /* same fields as the form.json above */ }
}'
```

**Refine.** `mode: "refine"` is the path for changing an *existing* skill while preserving lineage. The caller supplies:

- `intent` — the name of the existing skill being refined.
- `change_type` — the kind of change, from a fixed enum. The Workshop derives the next semantic version deterministically; the caller does *not* supply the next version directly.

| `change_type` | Version effect |
|---|---|
| `correction` | patch (1.0.0 → 1.0.1) |
| `extension` | minor (1.0.0 → 1.1.0) |
| `restructuring` | minor (1.0.0 → 1.1.0) |
| `purpose_change` | major (1.0.0 → 2.0.0) |

If `proposal.version` does not match the deterministic bump, the Workshop surfaces a `version_bump_mismatch` and returns the proposal as a candidate rather than publishing a wrong-versioned row. The prior skill row stays queryable; the new version is inserted alongside it with `supersedes` linkage, and the prior row flips `is_latest=0` in the same transaction.

```bash
# Refine — bump a correction on an existing skill
mpm skill workshop --file refine.json
```
```json
// refine.json
{
  "mode": "refine",
  "intent": "release-checklist",
  "change_type": "correction",
  "decision_model": {
    "reusability": 2, "non_obviousness": 2, "stability": 2, "leverage": 2,
    "boundary": "procedure"
  },
  "proposal": {
    "name": "release-checklist",
    "version": "1.0.1",
    "description": "Pre-release smoke checks for MPM changes",
    "when_to_use": "before cutting a release, smoke-checking migrations, scheduler, and CLI",
    "steps": [{"call": "run the smoke test"}]
  }
}
```

**Where the Workshop fits in the lifecycle.** The Workshop is a layer in the existing skill lifecycle, not a separate subsystem:

```
experience / proposed procedure
            ↓
       Skills Workshop     ← gate: decision model + validation + duplicate check
            ↓
       published skill      ← saved through normal `mpm_skills` save path
            ↓
       discovery / read / proactive_recall_hint
```

The Workshop does not introduce a separate registry, persistence layer, or MCP tool. It is one action on `mpm_skills` and one CLI subcommand on `mpm skill`. Workshop-published rows immediately become eligible for subsequent wake and discovery results — the wake skill catalogue is bounded by weight, so a particular new row is not guaranteed to appear in the top N, but no separate catalog refresh is required.

##### Discovery

Three tiers, in increasing specificity:

1. **Inventory** — `mpm call mpm_skills --payload '{"action":"list","params":{"scope":"all"}}'` (CLI: `mpm list-skills`). Returns one row per name with the highest-version row's id, name, version, when_to_use, is_global, weight. Used by wake context to render an `<available_skills>` block bounded to the top 20 by weight.
2. **Read** — `mpm call mpm_skills --payload '{"action":"read","params":{"name":"agentshell"}}'` (or `"skill_id":"skill:agentshell-v2.0.0"`). Returns the full Skill struct with parsed frontmatter and body.
3. **Proactive** — `mpm_context action=proactive_recall_hint` surfaces a skill when conversation keywords overlap its `when_to_use`. Same scoring path as memories: FTS5 BM25 + cosine + Shared Premium for `is_global=1` rows. `weight` and `reinforcement_count` are surfaced in the hint metadata but do not influence the ranking order.

##### Versioning

Skill names are stable identifiers; versions are slug-suffixed in the row id. Saving `agentshell` v1.0.0 produces the row id `skill:agentshell-v1.0.0`; v2.0.0 produces `skill:agentshell-v2.0.0`. The id format `skill:<name>-v<semver>` is deterministic — re-running the save with the same args hits the same row, which is how `mpm ops init skills` detects drift (it computes `contentHash(seed)` and compares against the existing row's stored `metadata.content_hash`).

For revision via the Skills Workshop, `change_type` selects the bump deterministically (see Skills Workshop → Refine).

##### Sharing

`mpm call mpm_skills --payload '{"action":"promote_to_global","params":{"skill_id":"skill:agentshell-v2.0.0","confirm":true}}'` flips `is_global=1` on the canonical row in place. **Operator-gated**: `confirm` must be `true`; the privilege-escalation guard (`collection='skills'` filter on the existence check and UPDATE) prevents a non-skill id from being elevated through this path. The metadata patch stamps `derived_from_skill_id` and `promoted_at` for forensic tracing. Shared skills appear in the list with `scope="shared"` and get the Shared Premium boost (1.20× shared, 1.35× shared+rules) in hybrid-search scoring.

Removal is the soft-delete `mpm_skills` action `delete`: sets `deleted_at` on the row. The scanner treats `deleted_at IS NULL` as the live-row gate everywhere, so the row vanishes from every list/read/proactive path atomically without breaking foreign keys.

##### LTM by default

Skills are written with `is_long_term=1` so the existing long-term decay machinery (slow 0.01×days rate, floor at weight 1) applies — this IS the 90-day decay floor documented in the metadata's `decay_floor_days`. The floor lives in the LTM rate rather than a skill-specific sweep because (a) the same retrieval paths that already handle directives and lessons stay correct without special-casing, and (b) skill rows remain discoverable through the same query paths. The runtime test `TestSaveSkill_SetsIsLongTerm` pins the contract; `TestDecayFloor_SkillsSurviveAggressiveDecay` pins the decay behaviour.

#### Baseline Skill Library

For fresh installs, MPM ships a small set of reference skills that close the substrate's most-used procedural loops (status reporting, health diagnostics). Seed them once with:

```bash
mpm ops init skills
```

Idempotent. Local edits to a seeded skill are preserved and surfaced as drift in the report (Created / Skipped / Drifted buckets, same shape as the directives bootstrap). The reference registry lives in `internal/core/seed/skills.go`; the engine in `internal/core/seed/engine.go` routes new rows through `dm.SaveSkill(...)` so every seeded row passes through the scanner. Re-running is a no-op.

#### Capabilities (Executable Primitives)

*Stateful, executable artifacts with a lifecycle (draft → linted → validated → probation → active → degraded → fractured) — discoverable via `mpm capability <subcommand>`, sealed at the storage-layer CHECK constraint.*

Capabilities are MPM's answer to "how does an agent actually *do* something with the substrate, not just remember about it?" Where a skill says *how* (a procedure the agent interprets), a capability is the artifact that gets *invoked* — a typed source-code payload (bash / python / jq), a declared execution domain (sandbox / restricted / trusted / operator), and a telemetry trail that feeds the fracture detector. The full lifecycle — state machine, transition table, the four tables, the forge pipeline, the executor's per-domain `bwrap` contract, the fracture and rollback cascades, and the six-layer security model — is specified in [Appendix E](#appendix-e-capability-lifecycle--specification). This section is the operator-facing surface.

##### Bootstrapping the Tier 1 primitive set

Fresh installs get four read-only primitives (`list_capabilities`, `get_capability`, `capability_lineage`, `capability_health`) seeded into the `capabilities` table by:

```bash
mpm capability seed
```

Idempotent. The seed engine (`internal/core/seed/capabilities.go`, driven by `engine.go`) uses deterministic stable IDs (`cap.<name>`) so re-runs are clean no-ops against rows whose `source_code` still matches the bundle. Operator edits to a seeded primitive surface in the `Drifted` bucket and are never silently overwritten. A custom bundle can be merged in via `--sidecar <path>`, overriding shipped entries or adding new ones — the loader at `internal/core/seed/capabilities_loader.go` merges the sidecar into the compiled registry before the apply phase. After seeding, primitives live in `state='validated'`; the forge tick promotes them to `probation` on first invocation, then `probation` → `active` is earned by hitting the success threshold stamped at proposal time.

##### Operator-domain approval

The executor's operator-domain gate (the only execution_domain that can touch host resources outside the bwrap sandbox) refuses to invoke a capability unless `metadata.operator_approved_at` is non-zero. The bootstrap sequence is:

```bash
mpm capability seed                                     # 1. install Tier 1 primitives
mpm capability grant-operator cap.<name>                # 2. stamp operator_approved_at
                                                        #    (atomic: metadata + audit event in one tx)
mpm capability grant-operator cap.<name> --actor alice  #    optional: record who approved
                                              --reason "reviewed by sec-team"  #    optional: free-form rationale
```

`Store.MarkOperatorApproved` (`internal/core/capability/operator_approval.go`) writes both the metadata stamp and a `capability_events` row with `event_type='operator_approval'` in a single transaction, so the gate's metadata can never disagree with `mpm skill audit <id>`. Two metadata fields are stamped: `operator_approved_at` (int64 unix epoch — the field the executor's `int64FromMeta` gate reads) and `operator_approved_at_rfc3339` (human-readable sibling for the audit trail). Idempotent: re-running refreshes the timestamp + actor and writes a fresh event row. Refused on `retired` and `fractured` states (surface as `ErrOperatorApprovalRefused`, distinct from `ErrNotFound`); soft-deleted rows surface as `ErrNotFound`.

##### Storage-layer guarantees

The lifecycle matrix is enforced twice: once at runtime by `CapabilityState.CanTransitionTo`, and once at the storage layer by a `CHECK (state IN (...))` constraint generated from `AllCapabilityStates()`. The two MUST stay in sync — adding a state without updating the CHECK is a forge bug, caught by static-analysis tests in the capability package. Telemetry writes (success/failure counts, latency, invocation context) live in `capability_invocations`; synthetic state-change events live in `capability_events`. The hard separation keeps the metrics aggregation pipeline free of state-change filtering, and lets `mpm skill audit <id>` render a clean human-readable timeline without joining two tables.

##### Bootstrapping is the only way in

There is no auto-seed at install. The "Truth is external" + "no auto-noise" principles forbid silent state mutation, so an operator runs `mpm capability seed` when they want the baseline online. After CS-3 the bootstrapping sequence is complete: install primitives → review → grant-operator → invoke. Re-running `seed` is safe; re-running `grant-operator` is safe; both are idempotent and never overwrite operator drift.
#### Modes & Personas (File-Based)

*File-based retrieval parameters with auto-selection — no database, no compile step, hot-reload on mtime change.*

Modes and personas are `.md` files with YAML frontmatter. **No database, no compile step.** Filename is the identity. Each mode specifies retrieval parameters:

| Mode | retrieval_limit | retrieval_threshold |
|---|---|---|
| `debugging` | 3 | −2.5 |
| `research` | 20 | −1.0 |
| `architect` | 10 | −1.5 |
| `programming` | 5 | −2.0 |
| `standard` | 7 | −1.5 |
#### Auto-Selection (`route` tool)

Zero-latency heuristic router — scores incoming prompts against all loaded modes and personas without any LLM call, network latency, or external dependency.

```bash
mpm call route --payload '{"prompt": "I need to draft a whitepaper about our Q3 architecture"}'
```

Returns:

```json
{
  "selected_modes":   ["architect", "research", "write"],
  "selected_persona": "venkat",
  "scores": { ... }
}
```

Frontmatter schema (every `mode/*.md` and `persona/*.md`):

| Key | Type | Purpose | Routing impact |
|---|---|---|---|
| `name:` | string | Identity | none |
| `title:`, `creature:`, `vibe:`, `voice:` | string | Persona identity / voice | LLM context only |
| `patterns:` | string (regex fragments, comma-separated) | **When this component speaks** | +2 per match |
| `domain_out:` | string (regex fragments, comma-separated) | **When this component refuses** | −1 per match, logged |
| `voice_guards:` | string (prose, comma-separated) | **How this component sounds** | LLM context only |

Scoring: modes use threshold filtering (multi-select); personas use max-pooling (single-select, highest score wins, no implicit `default` fallback). Hot reload: directory mtimes monitored, no server restart needed.
#### Router Frontmatter Linter (`mpm ops lint`)

Proactive defense against the silent-failure class of bugs where hand-curated frontmatter compiles but never matches. Checks: YAML parses, regex compiles with `(?i)` prefix, raw-form `domain_out:` compiles without `regexp.QuoteMeta`. Wired into the pre-commit hook. 9 unit tests pin the contract.


### Infrastructure

#### Embedding Pipeline

*Auto-embeds on save so retrieval works without manual prep — no batch-of-one-by-one friction.*

Auto-embed on `mpm add` and on one-shot ingestion via `mpm ops ingest`. `mpm ops backfill-embeddings` provides batched, resume-safe backfill for existing memories. tiktoken (`cl100k_base`) drives token-aware chunking.

**Provider architecture.** Embeddings are generated by a configured embedding provider — the supported implementation is a locally running **Ollama** instance (default model `nomic-embed-text`, 768-dim). Ollama performs inference only; the resulting vectors are persisted inside MPM's SQLite substrate (no separate vector database, no remote service). The embedding component can also be set to `"disabled"` to opt out of semantic recall entirely. Resolution precedence is documented in `internal/core/embeddings.go` (profile → OLLAMA_* env fallback → null).
#### Memory Versioning

*Append-only revisions with `--as-of` time travel so claims are auditable, not silently rewritten.*

Every memory has an append-only version history. `mpm debug history` shows all revisions with timestamps. `mpm debug diff` computes unified diffs between any two versions. Terminal state is captured in `memory_revisions` for `--as-of` time-travel. The `--as-of` flag accepts either an RFC3339 timestamp or a unix-epoch integer (seconds).
#### Topic Auto-Suggestion

*Links new memories to existing topics automatically so the graph grows without bookkeeping.*

On `mpm add`, the system automatically suggests linking to semantically related existing topics. Topics are also auto-created for epistemology collections (`decisions`, `theories`).
#### Cross-Reference Linking

*Bounded bidirectional Memory↔Topic↔Reference edges — one source of truth, not three indexes to keep in sync.*

Bounded bidirectional Memory↔Topic↔Reference cross-refs. Links are created on save and surfaced on recall.
#### Synthesis Deduplication

*Near-duplicate memories collapse into the older one with provenance preserved — quality wins over quantity.*

Context-aware deduplication: synthesis deletes the triggering memory after LTM save, preserves oldest `created_at`, transfers topic_memberships, excludes epistemology collections, quality gate requires ≥2 candidates.
#### Reference Library

*A separate shelf of long-form sources, not promoted to memory on ingest — the operator decides what to commit.*

PDF, EPUB, HTML, Markdown ingestion with token-aware chunking (`--chunk-size`, 64–2048 tokens, default 512). Sources are diff-keyed by content hash: re-ingesting an unchanged document costs zero embedding work. Embedding is a separate phase from chunk insert, so slow embed calls never block ingest. Reference docs are a *shelf*, not a memory: they live in SQLite, are indexed for full-text and semantic search, and are surfaced to agents on demand. Admission (whether a pattern from a consulted reference is worth promoting to long-term memory) is a per-consult decision, not an ingest-time gate.

**Source identity.** A document's identity is its canonical source, not the string the caller typed:

| Source | Identity |
| --- | --- |
| Local file | absolute, `.`/`..`-cleaned path with symlinks resolved |
| URL | normalized URL (lowercased scheme/host, default port and fragment dropped; query and path preserved) |

**URL ingestion.** `mpm reference add <https://…>` (or `--url <…>`) fetches the page, extracts it, and stores it through the same pipeline as a local file. The URL may be supplied by an autonomous agent, so retrieval is a security boundary before it is a convenience:

| Control | Enforcement |
| --- | --- |
| Scheme allowlist (http, https) | URL parse + every redirect hop; `file:`, `data:`, `javascript:` and friends are refused, never treated as paths |
| Forbidden destinations (loopback, private, link-local/metadata, CGNAT, multicast, reserved, IPv4-mapped) | `net.Dialer.Control` — i.e. on the **resolved address immediately before connect**, not on the string |
| Redirect into a forbidden destination | the same dial check runs per hop; https→http downgrades are refused |
| Credentials in the URL | rejected at parse time and never stored |
| Credentials to a peer | never sent; a cross-origin redirect does not carry them |
| TLS verification | never disabled |
| Download size | 16 MiB ceiling on the **decompressed** body, then a clear error |
| Time / redirects | 20 s per fetch, 5 hops |
| Content type | allowlist (HTML/XHTML, Markdown, plain text, JSON); anything else is refused with the type named |

Because the destination check runs after DNS resolution on the socket address, an IP literal, a hostname that resolves to `169.254.169.254`, an IPv4-mapped IPv6 form and a rebinding answer are all judged by the address actually dialled. Tests exercise this through a loopback seam that is unexported and unavailable to production callers.

Markdown is requested via `Accept: text/markdown` and preferred when the publisher sends it; HTML is extracted structurally. HTTP provenance is stored on the document: effective `source_url`, `requested_url` (differs under redirect), `fetched_at`, `ETag` and `Last-Modified`. Those validators make a re-import a conditional request: a `304 Not Modified` keeps the stored document, its chunks and its embeddings untouched, and reports `unchanged`. Publishers that send no validators still converge by content hash.

Consequences, all deliberate:

- `menus.md`, `docs/menus.md`, `./docs/../docs/menus.md` and `/corpus/docs/menus.md` name one document. Before this rule each spelling created a separate document with its own chunks, and retrieval competed against its own copies.
- A symlink is an alias of its target, not a second document.
- **Content hashes are not identity.** Two publishers may ship identical text; merging them by hash would conflate their provenance. Hash equality decides only whether an identified document *changed*.
- Document ids are derived from the canonical identity, so two concurrent imports of one new source converge on the same row instead of racing two inserts.

**Outcomes.** Every ingest reports one of `imported`, `updated`, `unchanged` or `duplicate`, plus the chunk diff (`chunks_added`/`updated`/`reused`/`removed`), the embedding state (`embedded`, `pending_embeddings`), and separate `lexical_searchable` / `semantic_searchable` claims. `unchanged` writes no chunk rows, so chunk ids and vectors survive a re-import. `duplicate` means several existing documents already resolve to that source: nothing is written, the ids are returned, and the repair is an operator decision.

**Legacy rows.** Documents written before identity canonicalization keep their stored path, and a re-import recognises them by resolving the stored value against the ancestors of the imported file (and by URL canonicalization). A recognised legacy row is upgraded to its canonical path in place on that write. Existing duplicates are **not** merged automatically: `mpm reference duplicates` prints the groups, their confidence (`certain` when canonical paths agree, `probable` when a legacy relative path could only be matched by suffix), a suggested survivor and an explicit repair plan. Deleting the copies you do not want and re-importing is the supported repair; nothing is ever removed for you.

**Batch ingestion.** `mpm reference import <manifest.json|->` (and MCP `mpm_references action=import`) takes a list and reports each document separately:

```json
{"documents": [
  {"url": "https://developer.wordpress.org/reference/functions/wp_nav_menu/", "tags": ["wordpress", "menus"], "reason": "AgentShell development"},
  {"path": "./vendor/turnstile.md", "tags": ["cloudflare-turnstile"]}
]}
```

Local paths and URLs may be mixed. Each entry reports `imported` / `updated` / `unchanged` / `duplicate` / `failed` with its own error, and the batch's `ok` is false if anything failed or was ambiguous — a partial import is never reported as success. Processing is sequential (bounded to one fetch and one write at a time, no background system). Re-running the same manifest is the retry path: unchanged documents write nothing, so a corpus that failed in the middle resumes without duplicating the part that worked.

**Discovery.** The agent-facing contract is one tool (`mpm_references`) with the decision rule stated in its own description:

| Need | Action |
| --- | --- |
| existing source material | `search` → `read` |
| new source material (one) | `add` with `filepath` **or** `url` |
| new source material (many) | `import` with `documents` |
| what is in the corpus | `list` |

`mpm_help action=show tool=mpm_references` returns that tool's registered schema, and the CLI prints the same vocabulary from `mpm reference help`. An unknown action names both the valid actions and that discovery call, so an agent that guesses (`help`, `fetch`, `ingest`) is redirected instead of dead-ended.

A search hit carries `doc_title`, `section`, `source_path` (absolute path or effective URL), `source_kind`, `chunk_id` and `doc_id`, so a citation does not require a second call; `read` returns the stored document with its provenance and attribution.

**Structure and provenance.** Markdown chunks carry the heading path they live under (`Parameters › args`), so a retrieved chunk can be cited by section. HTML is extracted structurally — headings, fenced code with language hints, tables, callouts and absolute links retained; navigation, cookie banners, sidebars and footers removed — and the extraction notes disclose anything that was dropped or guessed. A leading front-matter block that would dominate the first chunk is removed and reported. Publisher attribution (`og:site_name`, author, licence) is kept as document metadata rather than prepended to chunk text.

## 10. Reliability

MPM is designed for long-running autonomous operation: SQLite WAL mode, dead-letter queues, synthesis isolation, retry pipelines, event replay buffers, watchdog telemetry, overflow protection, and a closed self-healing integrity loop.

> **The Reliability Model.** MPM's guarantees are not aspirational — they are encoded in four repeating patterns:
>
> - **Source-of-truth + cache.** If two values could disagree, exactly one is authoritative; the other is a derivable cache. (§6.2 example: `confidence` is a cache; the evidence ledger is the source of truth.)
> - **Property tests, not implementation tests.** Pin the *meaning*, not the *formula*. The decay function can change shape forever; "decay never increases confidence" stays true forever.
> - **AST guard rails.** Contracts that span JSON-Schema and a handler are enforced by tests, not the prose — the schema declares the params the handler reads, and the handler remains authoritative at runtime.
> - **Self-heal whitelist + escalation.** Auto-fix only what is known-safe. Everything else escalates to a pending theory for operator review.
>
> These patterns are documented in depth in **Appendix C**. Every "this is guaranteed" claim in the body of this document maps to one of them.
>
> These patterns exist because the next architectural threat is no longer bad design — it is implementation debt. Too many artifact types, too many lifecycle states, too many special cases, too much intelligence expected from the substrate. The antidote is the same as §7's: strict enums, invariants pinned by property tests, append-only records, boring storage. Default to no.

This section is the operator-facing view of the same model: what runs, when, and what to do when it fails.

### Model Connectivity Probes

`mpm` distinguishes four states for every configured model binding:

- **configured** — the profile JSON parses; provider / model / base_url are non-empty.
- **reachable** — a real HTTP transport completes against the configured endpoint.
- **working** — a real inference request (generation OR embedding) succeeds through the production provider adapter with non-empty, parseable output.
- **healthy** — `working == true` AND the result is fresh (≤ 5 min).

`configured ≠ working`. A profile with an API key and model name is not automatically healthy.

| Surface | Behaviour |
| --- | --- |
| `mpm doctor` | Performs an active real-network probe of every generative + embedding binding. Concurrent (4 fan-out), 12s per-probe timeout. Live results are rendered into the report but **NOT persisted** to `system_config[model_probe_results]` (the doctor is observational; probe results are surfaced in the report and refreshed on each invocation). |
| `mpm` / `mpm status` | Read-only on the probe cache. Renders `Models  ✓ N/N healthy · checked Ns ago`. Stale or missing cache surfaces `? not recently verified · run 'mpm doctor'`. **Never blocks on the network.** |
| `mpm config profile set <name> <material-field>` | After each material-field save that produces a structurally complete profile, fires a single best-effort probe and prints `✓ Connection verified · …` or `✗ Verification failed · … / Configuration was saved.` |
| Disabled (`Components["embedding"] == "disabled"`) | Reported as neutral — excluded from the health denominator. |

The probe exercises MPM's real inference path via `synth.SynthClient.DoLLMRequest` and the `EmbeddingProvider` factory — there is no second HTTP code path or alternative wire library. Failed probes never roll back valid configuration: provider outages (cold local models, transient rate limits, mid-provision credentials) are legitimate intermediate states.

#### Authentication is resolved separately from the message protocol

The **message protocol** (Anthropic-compatible / OpenAI-compatible / Ollama) and the **authentication scheme** (`Authorization: Bearer`, `X-Api-Key`, none) are independent. An endpoint may speak the Anthropic message format and still expect a bearer token — MiniMax's Anthropic-compatible surface at `https://api.minimax.io/anthropic/v1` does exactly that.

MPM resolves the scheme per request, first match wins:

1. the operator's explicit override — `mpm config profile set <name> auth_scheme bearer|x-api-key|none` (an empty value clears the override and returns the profile to derived resolution);
2. the endpoint's own documented rule, matched on the **parsed URL host** against an exact domain set — never a substring search over the whole URL, so `https://notminimax.io` is not mistaken for MiniMax;
3. a scheme negotiated during an explicitly approved connection verification, for this exact (endpoint, credential) pair;
4. the protocol default — OpenAI-compatible → `Authorization: Bearer`, Anthropic-compatible → `X-Api-Key`.

An `auth_scheme` the substrate does not implement is **refused, never silently approximated**. The value is validated wherever it enters the substrate — at the CLI, and in the configuration file — and an unrecognised value fails the request with an error naming the supported set, before any credential is transmitted. A hand-edited `auth_scheme: "basic"` used to be dropped in silence, the endpoint was authenticated with a derived scheme, and the operator saw a bare 401 with no explanation of what had actually been ignored. `mpm doctor` reports every profile whose `auth_scheme` is unusable, so the problem surfaces before a request fails.

The protocol default follows the URL's **host and path** — never its query string or fragment. A URL's query string is a request's parameters, not the endpoint's identity, and it must never decide the shape of the credential: `https://api.anthropic.com/v1?mirror=ollama` is Anthropic's own endpoint, and it is authenticated with `X-Api-Key`.

The MiniMax rule covers the **authentication** half only. MiniMax's Anthropic-compatible surface (`POST {base}/anthropic/v1/messages`) and its OpenAI-compatible surface (`POST {base}/v1/chat/completions`) both authenticate with `Authorization: Bearer`, and the domain rule sets Bearer for both. The **protocol** half is still inferred from the URL, so a base URL of `https://api.minimax.io/v1` selects the Anthropic message protocol and the `/messages` path — the OpenAI-compatible path is not reached by that URL. The two halves are resolved independently, and a correct MiniMax configuration names the surface it means.

Steps 1 and 2 are always tried before any alternative attempt. Step 3 exists only because a verification observed the endpoint refusing the scheme that was sent **and naming the one it wanted**; the retained scheme is invalidated when the endpoint or the credential changes, and it lasts for the life of the process. An operator who wants a discovered scheme to survive a restart pins it durably with `mpm config profile set <name> auth_scheme <scheme>` — a probe never writes into the operator's configuration on its own.

A bounded alternative attempt happens **only** during connection verification (the Doctor probe and the post-save verification probe), **only** on HTTP 401 / 403, **only** when the provider's response names a different authentication header, and **only** when the operator has **not** pinned a scheme.

Naming a header is not enough: the evidence is read from the **provider's own error message** (`error.message`, `error`, `message`, MiniMax's `base_resp.status_msg`), and the header must be named **as a requirement** — "missing …", "requires …", "must be …", "expected …", "carry the … in the … field", "… is required". A bare *mention* is not evidence: a front-end proxy's own 401 page (`401 Authorization Required`), a permission refusal ("your organization does not have authorization to use model X"), and a body that echoes the request back all leave the credential untouched, because none of them states which header the provider wants. An explicit override governs the whole request: the alternative attempt is MPM's guess about how the credential should be presented, and a pinned scheme is the operator's own answer to that question. `auth_scheme=none` therefore means no credential is transmitted to that endpoint, and MPM never negotiates its way back into an authenticated attempt — a provider that names `Authorization` in its refusal does not get to overrule the operator. A generic "invalid api key" is an invalid credential and is never retried; HTTP 402 (subscription) is never negotiated, because paying — not changing a header — is the remedy. Normal synthesis never negotiates, so no application start-up ever spends an extra provider call guessing.

A refusal names the scheme that was actually presented, so an operator can tell a pinned scheme from a derived one.

Authentication refusals stay distinguishable in the operator's report: an invalid credential, an unbilled subscription and an under-privileged key are three different problems with three different remedies.

The credential never leaves the configured origin. A redirect is followed **only** when it stays on the same origin — same scheme, same host, same *effective* port, where the effective port is the explicit port when the URL spells one out and the scheme's default (443 for `https`, 80 for `http`) when it does not. A redirect to a different host — including a **subdomain** of the configured host — a different port, or a different scheme (both the `https` → `http` downgrade, which would send the credential in cleartext, and the `http` → `https` upgrade, which is a different origin) is **refused** rather than followed. Go's own redirect handling is strictly weaker: it forwards `X-Api-Key` to any host and `Authorization` to any subdomain.

The same guard applies to the embedding providers, whose bearer token is a real API key.

A refused redirect is reported as a refusal, not as a reachability problem: the endpoint answered, MPM declined to follow the redirect, and the request is not retried — repeating the identical request would be refused identically. It surfaces in the operator's report as `redirect_refused`, with the guard's own explanation naming the difference that caused the refusal (host, scheme or port).

### Self-Healing Integrity Loop

Long-running databases accumulate drift. Soft-deleted memories leave ghost rows in FTS5 indexes. Cascade-deletes fail to clean up all related tables. Schema migrations introduce orphans. Without a closed feedback loop, this drift degrades search quality silently and compounds over time.

MPM ships an autonomous self-heal command that detects, classifies, and acts on integrity drift without any human in the loop:

```bash
mpm ops self-heal              # run with all defaults
mpm ops self-heal --dry-run    # report drift without taking action
mpm ops self-heal --force      # bypass the 24h cooldown
mpm ops self-heal --quiet      # silent on clean state (for cron)
```

The companion on-demand audit:

```bash
mpm doctor --deep-scan         # human-readable integrity report
mpm doctor --deep-scan --fix   # clean soft-delete ghosts in place
```

`--fix` is only valid alongside `--deep-scan`; on its own it is rejected,
because the standard report has no remediation path. `--all` is not
supported: `mpm doctor` already runs every available check. `--explain`
is a separate mode that prints the FTS5 query plan, and cannot be
combined with `--deep-scan`.

#### What the Doctor counts, and what it excludes

Several Doctor rows count "memories". They must count the same
population, or the report contradicts itself — as it did on a clean
install, where the coverage row read *6 memories, all provider-generated*
directly above an integrity row reading *6 live memories have no vector*.

**Coverage is measured from the stored body, not the label.** The
`memories.embedding_source` column defaults to `'provider'` and is not
set on the ordinary insert path, so counting the label counts
vector-less rows as covered. The **Stored embeddings** row therefore
counts a memory as covered only when it actually holds a vector.

**Bootstrap directives are excluded, and disclosed.** A directive is
standing policy, not a searchable memory: `mpm recall` searches
`collection='memories'` and the hybrid search filters on the same
collection, so a directive is never a vector-search candidate and its
missing vector is an expected policy choice rather than an indexing
gap. Directives are therefore excluded from the vector statistics, from
the active-memory counts and from the spaced-review queue — by the
canonical directive predicate — and the rows that exclude them say so,
rather than dropping them silently.

Excluding directives never hides a real gap: a genuine missing vector in
an ordinary memory still warns, and a genuine high-weight memory still
appears in the review queue. The exclusion is a difference of
*population*, not of *evidence*.


#### Doctor is observational

`mpm doctor` and `mpm ops doctor` are **observational by default**: the
standard report path opens the database through a read-only handle
(escaped `file:...?mode=ro` URI DSN) coordinated by a shared maintenance lease
(`LOCK_SH` on `<root>/src/db/mpm.db.lock`). The standard report must not
write to the database, the schema, the audit log, the probe cache, or
the filesystem. Specifically:

- no `WAL` checkpoint is issued;
- no row is written to `system_audit_log`;
- no probe result is written to `system_config[model_probe_results]`
  (the live probe results are still rendered into the report);
- no implicit backfill runs (topic memberships, etc.) — operators
  run `mpm ops init topics` explicitly when they want the topic
  memberships seeded;
- no migrations run, no log rotation is triggered, no FTS5 rebuild is
  initiated.

The only write path the doctor exposes is `mpm doctor --deep-scan
--fix`, which is the bounded soft-delete ghost cleanup. The fix path
uses the writable singleton and the exclusive maintenance lease.

On a fresh empty workspace the doctor refuses to coordinate the
inspection (the maintenance lease does not exist), surfaces a single
"Database: coordinated inspection unavailable" check, prints the
prescribed remediation hint (`Run a write command such as
\`mpm remember\` to establish the lock file, then re-run.`), and
exits 1. The exit code is the preserved missing-database code; the
JSON output mirrors the same shape with `failed: 1`.

#### How it works

```
                              cron / operator
                                    ↓
                          mpm ops self-heal
                                    ↓
                          runDeepScanCheck
                          (3 integrity queries)
                                    ↓
                ┌───────────────────┴────────────────────┐
                ↓                                        ↓
        known-safe drift                          unknown drift
        (soft-delete ghosts)               (FTS orphans, dangling
                ↓                             topic_memberships)
        auto-fix + lesson                           ↓
        (24h cooldown,                       pending theory
         max 1000/run)                       (theories collection)
                ↓                                        ↓
        audit trail in                              ↓
        lessons table                  next agent boot reads
                ↓                     read_wake_context, sees
        transparent.                  the theory, acts on it.
        silent.                               ↓
                                      self-healing.
                                      escalates.
```

#### Three drift classes detected

| Class | Detection query | Behavior |
|---|---|---|
| Soft-delete ghosts | `memories_fts` rows whose joined `memories` row has `deleted_at IS NOT NULL` | **Auto-fix** (known-safe) |
| FTS orphans | Any `*_fts` row whose rowid is missing from the source table | **Escalate** (unknown) |
| Dangling memberships | `topic_memberships` referencing non-existent topics | **Escalate** (unknown) |

#### Four safety boundaries on auto-fix

1. **Whitelist-only** — only soft-delete ghosts are auto-fixed.
2. **Bounded blast radius** — if ghost count exceeds `SelfHealMaxFix` (default 1000), refuse to auto-fix and escalate.
3. **Rate-limited** — 24h cooldown between same-signature auto-fixes.
4. **Audit trail** — every auto-fix writes a `lessons` table entry tagged `source=self-heal`.

#### Why known-safe vs unknown

The asymmetry is deliberate. Soft-delete ghosts are the only drift class where we have a precise model of the correct state AND a proven-safe mechanism that should have produced that state. For FTS orphans and dangling memberships, we cannot tell from inside the scan whether the FTS row is the bug or the source-table row is the bug. Auto-fixing novel drift is exactly the kind of guesswork that causes data corruption. Escalate.

The cognitive loop closes through the existing wake context: when self-heal escalates unknown drift, it injects a pending theory; the next `mpm call mpm_context --payload '{"action":"read_wake_context","params":{}}'` surfaces it; the agent acts on it. **No new wake code is needed.**

#### Recommended cron

```cron
0 4 * * 0 $HOME/.mpm/bin/mpm ops self-heal || echo "MPM drift detected: $(date)" | mail -s "MPM Self-Heal Alert" v
```

### Self-Audit Log

Runtime telemetry has historically lived in flat files (`watchdog.jsonl`, `mirror.jsonl`) — readable by humans grepping logs, blind to the agent. MPM moves that telemetry into the cognitive surface so the agent can see what went wrong across sessions.

```bash
mpm call mpm_system --payload '{"action":"query_audit_log","params":{"days":1,"limit":20}}'
mpm call mpm_system --payload '{"action":"query_audit_log","params":{"level":"error","days":7}}'
mpm call mpm_system --payload '{"action":"query_audit_log","params":{"component":"relay","days":1}}'
```

The wake context surfaces a single-line summary when errors or fatals were logged in the last 24h.
For read-only access across audit, watchdog, invocations, activation, gateway,
coordination and local metadata/journal sources, use `mpm logs` (or
`mpm_system action=logs`); see §6.28. Gateway exposes the same fixed-scope view
through `omega_logs`.

#### Runtime state ownership

MPM's runtime root holds a small number of files that are not rows in
the database and are not logs. Each has a distinct owner, and the
production layout is unaffected by that distinction — it is stated here
because the rule is what keeps an isolated database isolated.

**Auxiliary logs.** `watchdog.jsonl` and `mirror.jsonl` are properties of
a **database**, not of the workspace. Every `DatabaseManager` derives
both paths from the directory holding its own database file, so a manager
opened on `<root>/src/db/mpm.db` writes `<root>/src/db/{watchdog,mirror}.jsonl`
and nothing else. A manager wrapping an in-memory database has no
directory to own, so it writes no auxiliary log anywhere — there is no
ambient fallback to the operator's real workspace.

This matters for isolation rather than for the production layout, where
the two agree. Test databases (`NewTestDM` and friends) are in-memory or
live under a temp directory, and a workspace-derived path would have sent
every tracked query and every saved memory — content, metadata and all —
into the operator's live audit trail. A `MemoryStore` obtained from a
manager (`getSharedStore`) inherits the manager's mirror path rather than
re-deriving it from global config, and a `NewSession` manager inherits its
parent's.

Rotation, `0600` permissions, and the "a log failure never fails the
write that produced it" contract are unchanged: an empty mirror path is
a silent no-op, and an unwritable one is reported and swallowed.

The two files have distinct roles and distinct schemas, and the
distinction is the rule that keeps an operator reading them useful:

| File | Role | Audience | What earns a record |
|---|---|---|---|
| `mirror.jsonl` | Cognitive journal — what was learned, decided, contradicted, blocked, shredded | Human reading from a terminal | v2 envelope events with a bounded `preview` and short digest; tombstones for shreds; structural record for blocked attempts (no content) |
| `watchdog.jsonl` | Operational black box — what went wrong, what was slow, what the database was fighting | Human reading from a terminal AND the operator's `mpm ops logs` surface | A SQL statement that errored, retried, or exceeded the slow threshold; destructive actions; synthesis failures |

A line in either file answers one question in seconds: *what was
learned* (mirror) or *what went wrong* (watchdog). v1 mirror lines
embedded full content and 300-float embeddings; v1 watchdog lines
recorded every fast successful statement. Both behaviours are gone:
the shared append path (`internal/core/hitl_log.go`) is the only
writer, and the structural and content tests
(`internal/core/hitl_*_test.go`) enforce it.

**v2 envelope (mirror).** Every record carries `v:2`, an RFC3339 `ts`,
an `op` from a closed vocabulary (`memory_created`, `memory_revised`,
`memory_superseded`, `memory_reinforced`, `memory_weakened`,
`decision_created`, `decision_changed`, `theory_created`,
`theory_changed`, `lesson_created`, `contradiction_found`,
`contradiction_resolved`, `work_lifecycle`, `destructive_operation`,
`blocked_attempt`, `embedding_failure`, `memory_shredded`), the object
`id` and `collection` where they apply, a bounded `preview` (cap
240, hard max 280), and a short `sha256:` digest prefix. A `reason`
field carries the human explanation for blocked, contradiction,
resolved, embedding-failure, and destructive events. No embedding, no
full content, no metadata dump. A blocked attempt (F-4) carries the
sha256 of the rejected bytes, the pattern family label, and the
length — never a byte of the rejected content.

**v2 envelope (watchdog).** Every record carries `v:2`, an RFC3339
`ts`, a `level` (`warn` / `error`), an `op` (`exec`, `query`,
`query_row`, `synthesize_failed`, `destructive_operation`,
…; legacy `synthesize_error` / `queryrow` are read aliases), a
normalized `sql_shape` (SQL statements collapse parameter values to
`?`, quoted identifiers preserved, ≤ 120 chars, marked with `…` on
truncation), and an `error` (driver text, redacted at the writer).
Fast successful statements produce **no** record. The classifier's
precedence is `error` > `busy_retry` > `slow`; a statement that
qualifies on multiple axes produces one line at the highest level,
not several at lower ones.

**Retention (shared, enforced).** Rotation is `size ≥ SIZE_THRESHOLD`
OR `active age ≥ MAX_ACTIVE_AGE`, checked on every append and at
startup; rotated files are gzipped (`0600`) and the active file is
truncated. Expiry is age-based with a count cap as a safety bound
for burst weeks:

| Stream | SIZE_THRESHOLD | MAX_ACTIVE_AGE (rotate) | MAX_AGE (expire) | COUNT cap |
|---|---|---|---|---|
| `mirror.jsonl` | 5 MiB | 30 days | 365 days (enforced delete) | 12 newest |
| `watchdog.jsonl` | 2 MiB | 30 days | 90 days (enforced delete) | 5 newest |

A retention cap is not a rewrite — it deletes files older than
MAX_AGE and trims beyond COUNT, leaving each surviving file's bytes
untouched. On the first post-install write after this version,
historical rotations beyond the cap are trimmed; from then on,
steady state keeps the bounds.

**Destructive scope.**

- `mpm memory wipe` removes the active `mirror.jsonl` AND every
  rotation. It does **not** touch the database. The audit table and
  backups keep their own copies — that is a journal wipe, not a
  memory wipe pretending to be one. The wipe is documented in the
  user-facing message, not implied.
- `mpm ops logs purge --scope {mirror|watchdog}` empties the named
  log and removes its rotations. The other stream and the database
  are untouched. Path-literal scopes (`mpm.db`, an arbitrary path)
  are rejected by the CLI projection.
- A successful wipe or purge appends a `destructive_operation` line
  to `watchdog.jsonl` so the action is recorded in the surviving
  stream.

**Terminal usage.**

```bash
tail -F ~/.mpm/src/db/mirror.jsonl
jq 'select(.op == "blocked_attempt")' ~/.mpm/src/db/mirror.jsonl
jq 'select(.op == "contradiction_found")' ~/.mpm/src/db/mirror.jsonl
tail -F ~/.mpm/src/db/watchdog.jsonl
jq 'select(.level == "error" or (.duration_ms // 0) > 100)' ~/.mpm/src/db/watchdog.jsonl
mpm ops logs status           # sizes, oldest rotation age, current policy
mpm ops logs purge --scope mirror -f   # mirror only; refuses without -f
```

**Workspace state.** `active.json` and its cross-process lock
`active.json.lock` are properties of the **workspace that owns the
writing manager's database**. A handoff write allocates
`mpm_session_id` against its own database's `active.json` — never
against whatever the ambient environment currently resolves to. A manager
with no file-backed database owns no workspace and therefore no
`active.json`; it gets a process-local ID cached on the manager, which
preserves the "one lifecycle per session" contract for the lifetime of
the object.

`toxicphrases.txt` follows the same rule. It is workspace state that is
**generated** on first use from a built-in list of 20 phrases, and every
manager-scoped write — a memory save, a lesson, a work item or note, a
skill, an evidence record — is scanned against the phrase list belonging
to its own workspace. The scanner's phrase list is cached in memory
keyed by path, so a process serving two workspaces reads each file once
rather than letting whichever workspace asked first decide for both.

Package-level entry points with no manager behind them — the CLI's
pre-insert scan, skill frontmatter validation called directly — resolve
the ambient workspace's list, which is correct for a single-workspace
process.

**Scheduler-instance state.** `run/scheduler.state` is the heartbeat
bridge between one daemon and the CLI's `emitSchedulerHealthWarning`. A
`Scheduler` captures its heartbeat path at construction and writes
there for its lifetime, rather than re-resolving per tick; a scheduler
in a test process therefore cannot overwrite the live daemon's
liveness signal. The `<path>.tmp` sibling is part of the same artifact —
written and renamed away on every successful tick.

File formats, locking semantics, the scheduler protocol, active-context
semantics, and toxic-phrase behaviour are unchanged by any of this.


#### Storage

| Column | Type | Purpose |
|---|---|---|
| `id` | TEXT PK | Unique identifier |
| `level` | TEXT | `warn` / `error` / `fatal` (CHECK constraint) |
| `component` | TEXT | `relay`, `synthesis`, `security`, `cluster` |
| `message` | TEXT | Human-readable description |
| `stack_trace` | TEXT | Auto-captured Go stack at log point (truncated to 4KB) |
| `context` | JSON | Structured 3–5 field key-value pair |
| `created_at` | DATETIME | UTC timestamp in SQLite `YYYY-MM-DD HH:MM:SS` |

Indexes: `(level, created_at)`, `(component)`, `(created_at)`. 30-day retention enforced by the gc sweep.

#### Wired subsystems

| Component | Trigger |
|---|---|
| `security` | Poison phrase or sensitive content blocked during memory write |
| `relay` | Non-trivial HTTP error during SSE broadcast |
| `synthesis` | All LLM vendors failed; event routed to DLQ |
| `cluster` | Audit-cluster proposal raised / resolved / snoozed |

#### Why a SQLite table, not more jsonl files

The audit log is queryable from the agent via the JSON boundary, surfaceable in wake context, and pruneable by the existing gc sweep — all without new infrastructure.

#### Audit cluster proposals — three-layer self-healing

Raw audit events are the *nervous system* of the substrate, but a single error doesn't tell the agent what's been breaking. MPM runs a write-side cluster detector that aggregates repeated (component, message) pairs into structured proposals, then exposes them through the wake context and a dedicated MCP tool. The architecture is intentionally three layers so the agent can act on what it sees.

| Layer | What | Where |
|---|---|---|
| Write | Atomic UPSERT into `audit_cluster_proposals` on every `LogAudit` call. Rolling 7d window. Default threshold: 3 events. | `internal/core/audit.go::upsertClusterCounter` |
| Read | Deduped view partitioned into `known` (cluster_key in any pending theory / recent decision / resolved theory) vs `unknown`. Surfaced as a tiered string in `mpm_context action=read_wake_context`. | `internal/core/cluster_proposals.go::ActiveClusters` + `internal/core/wake_context.go::auditSummaryRich` |
| Act | `mpm call list_active_clusters` returns structured JSON (cluster_key strings) so the agent can triage at session end. Three management verbs (snooze / resolve / annotate) close the loop on each proposal. | `internal/core/tools/handlers.go::handleListActiveClusters` |

Tunables centralized in `internal/core/cluster_proposals.go`: `ClusterThreshold`, `ClusterWindowDays`, and the status constants (`active` / `snoozed` / `resolved`).

**Three management verbs — the handlers and published schemas enforce the distinction.** These are not interchangeable; the JSON-Schema for each is mutually exclusive (e.g. `snooze_until` is required for `snooze_cluster`, forbidden for `resolve_cluster`), and each handler rejects the other verbs' fields and missing requirements. The AST guard rail (Appendix C, Pattern 3) locks the published schema to the handlers.

| Verb | State change | Reversible? | When to use |
|---|---|---|---|
| `snooze_cluster` | `status='snoozed'`, auto-reactivates at `snooze_until` | yes (timer-based) | Known noisy signal that's distracting from real clusters right now |
| `resolve_cluster` | `status='resolved'` permanently | no (forensic-preserving) | Root cause is known and fixed; cluster will never re-surface |
| `annotate_cluster` | none — append-only audit row | n/a | Insight arrives on its own schedule; record it for forensics without changing disposition |

`annotate_cluster` is the unusual one: it **cannot** back-door a reactivation. The DM layer writes only to `system_audit_log`, never to `audit_cluster_proposals.status` / `snooze_until` / `count`. The invariant is enforced at the data layer and tested explicitly. This is the right shape for "I learned something about this cluster later" — the historical insight is preserved without altering the disposition the previous operator chose.

`snooze_until` accepts Go-relative (`24h`, `7d`, `1h30m`), ISO 8601 absolute, or a unix-epoch integer (seconds); the DB stores normalized unix-epoch seconds for filter comparison.

**Why three verbs?** Audit trail integrity. The cluster table is a forensic record of "what signals has the system seen and how were they disposed of?" — collapsing snooze and resolve into one verb loses the distinction between "I'm choosing not to see this for now" and "this is closed forever." Annotate preserves historical insight without altering disposition. The asymmetry is deliberate: there is no `reactivate_cluster` tool — resolve is final, and the path back to `active` runs through the underlying cause (which the original operator presumably fixed).

Read-side dedup uses `LIKE '%cluster_key%' ESCAPE '\'` against `memories.content` (free text in pending theories / recent decisions / resolved theories). It catches operators who paste the cluster_key into a theory's rationale without tagging a structured field. The schema has no `cluster_key` column by design — keeping the detection primitive as a side-effect of normal theory/decision writing avoids imposing a tagging convention.

```bash
mpm call list_active_clusters
# → {"known_clusters": [...], "unknown_clusters": [...], "count": {...}}

mpm call read_wake_context
# → "Audit Summary (Last 7 Days):\n- N errors, M warnings logged.\n
#    - Active Clusters (Unknown):\n  * [security] 4 events since 2026-07-02 (ID: security:...)"
```

### Observational writes do not block the agent

Every write MPM makes falls into one of four classes, and the class
decides **when** the write happens:

| class | examples | when |
|---|---|---|
| durable user state | the wake context's mark-read (`session_handoffs.read_at`), a memory save, a handoff write | **inline**, on the caller's goroutine, with the statement-level retry budget |
| essential audit evidence | the per-invocation `tool_invocations` row, the failure-path `system_audit_log` row | **deferred** (below) |
| best-effort telemetry | the `retrieval_metadata` reuse counters | **deferred** (below) |
| caller-visible failure | a handler's returned error | inline, and reported to the caller |

The rule is that a write which only *observes* — it records what
happened, it does not make it happen — must not be on the agent's
critical path. A contended SQLite write costs the substrate's busy
timeout on every attempt, so paying an observational write inline costs
the agent seconds it has no use for.

**Deferred does not mean dropped — and this is the precise contract.**

A deferred write is handed to the substrate's deferred durable-write
queue. The obligation stays pending until it lands, and the caller is
never told the write succeeded before it did. The queue's promise has
four parts, and each part is enforced by a test:

1. **An ACCEPTED obligation is retried until it lands.** The queue
   counts the obligation *being written* as well as the ones waiting, so
   the slot an in-flight obligation needs for its retry is **reserved**
   while it is in flight. A producer that wants that slot is refused,
   loudly, rather than taking it. Without this reservation a saturated
   queue silently discarded accepted obligations — the failure this
   contract exists to rule out.
2. **Only the *clearable* class of failure is retried.** Ordinary
   `SQLITE_BUSY` is a wait, and waiting clears it; a constraint
   violation or a closed database is not a wait, and retrying it forever
   would strand every other obligation behind it. Those are dropped,
   loudly, and **counted**.
3. **A REFUSED obligation was never accepted.** When the queue is full
   or closed it returns `false`, the write is **not** made, and the
   caller is told at the moment of refusal. A caller that ignores that
   result is claiming a write was queued when it was not; the substrate
   does not allow that to go unremarked.
4. **The queue is bounded.** 256 obligations, pending and in-flight
   together. A slice of that (64) is **reserved for audit evidence**:
   telemetry is losable by its own contract, audit evidence is not, so
   telemetry may not consume the reserve.

**The queue is memory-only, and is NOT crash-durable.** Nothing is
persisted, so a `SIGKILL` — or any death that does not run the shutdown
path — loses every pending obligation, with no report. That is
acceptable for telemetry and is **not** acceptable for audit evidence,
and this contract does not pretend otherwise. Closing that gap needs a
*different* mechanism (a durable obligation record), not a better
promise from this one; see
[`docs/dev/issue-178-observational-write-latency-2026-11-08.md`](dev/issue-178-observational-write-latency-2026-11-08.md)
§4.8 for what that mechanism would have to be, and why it is not part of
this slice.

**What is reported, and where.** The four outcomes are distinct and are
counted separately:

| outcome | meaning | reported by |
|---|---|---|
| **landed** | written successfully | the queue's counters |
| **accepted** | the queue took responsibility; still pending | the queue's counters |
| **rejected** | never accepted — the queue was full or closed | the caller is told at the refusal; a `WARN` line; the queue's counters |
| **lost** | accepted and then lost — a terminal failure, or the queue closing underneath it | a `WARN` line at the loss; the next `FlushDeferredWrites` reports it; the shutdown path reports the count at `ERROR` |

A lost **evidence** obligation is reported by the next
`FlushDeferredWrites` — a caller that treats a nil flush as "the audit
record is there" is not told a falsehood. A lost **telemetry**
obligation is counted and logged but does not fail that flush: telemetry
is losable by contract, and a caller waiting for audit evidence must not
be failed by a lost reuse counter.

This is **stronger** than the inline behaviour it replaces, not weaker.
The inline writes had a bounded retry budget and then lost the row:
under a held write lock the failure-path audit row cost ~33 s and
produced **no row at all**, and the telemetry rows cost ~25 s and
produced no rows. Deferred, they are retried until they land.

| write | inline cost under a held lock | deferred |
|---|---|---|
| retrieval telemetry (5 rows) | ~25 s, then lost | off the caller's goroutine, retried until it lands |
| failure-path audit row | ~33 s, then lost | off the caller's goroutine, retried until it lands |
| per-invocation audit row | ~33 s, then lost | off the caller's goroutine, retried until it lands |
| mark-read (durable user state) | ~33 s, durable | **unchanged** — inline and durable |

**What stays inline, and why.** The mark-read records that a handoff
has been delivered. The handoff is delivered exactly once, so the mark
must be durable before the agent is told the handoff was delivered, and
several substrate contracts assert the mark synchronously. It also
carries the substrate's documented write budget, so a recoverable
contention window of up to ~20 s is absorbed rather than lost.

**Measured effect.** One MCP wake request against a held SQLite write
lock: **124.47 s → 33.16 s** (73% reduction). The remainder is the
durable mark-read and nothing else.

That figure is for the **no-pending-wake** configuration, and the
configuration matters: `read_wake_context` calls the wake fold on every
request, and with no pending wake the fold's settlement write never
runs. With a pending wake the same request measures **39.42 s** — an
extra ~6.2 s for the fold's settlement, which meets the stale-snapshot
class and therefore fails fast instead of burning a full budget. The
wake is **delayed, not lost**: it stays pending (`fired = 0`) and a
later call delivers it, and it is never falsely settled.

| configuration | wall clock | vs. the 124.47 s baseline |
|---|---|---|
| no pending wake | 33.16 s | −73% |
| with a pending wake | 39.42 s | −68% |

The full measurement, the acceptance thresholds, and the mutation
controls are in
[`docs/dev/issue-178-observational-write-latency-2026-11-08.md`](dev/issue-178-observational-write-latency-2026-11-08.md).

**A deferred write still needs a transaction to be restart-tolerant.**
Introducing a second writer on the shared pool means any transaction
that reads and then writes can meet a stale snapshot
(`SQLITE_BUSY_SNAPSHOT`), which no statement-level retry can clear.
Such a transaction must run under `dm.WithTx`, which restarts it against
a fresh snapshot. A bare `dm.db.Begin()` plus a raw `tx.Exec` loses the
write — see `ResolveWake` and `CheckPendingWakes`, which are the two
places in the substrate that had that shape and now do not.

### Dispatch outcome classification

Every tool dispatch writes a row to `tool_invocations`. Alongside
`result_status` (`success` | `error`), the row carries two classification
fields:

| field | vocabulary | meaning |
|---|---|---|
| `outcome_class` | a closed set of nine categories (`ok`, `validation`, `not_found`, `conflict`, `degraded`, `substrate`, `integration`, `timeout`, `internal`) | the general category of the outcome |
| `outcome_code` | a bounded lowercase identifier within the class | the diagnostically meaningful subtype |

The class `internal` means **"MPM could not attribute this"**. It is the
fallback of last resort, and the code that accompanies it is
`unclassified`. A caller mistake must never land there: an operator
filtering on `outcome_class='internal'` is looking for a substrate fault,
and a class that also carries agent noise hides it.

#### The payload-shape family

A caller that sends the wrong JSON type for a field, puts a parameter
outside the `params` envelope, or sends a value outside a closed
enumeration has made a mistake, and the substrate is working exactly as
specified. Those errors are classified `validation` with a code that names
the shape that was violated:

| `outcome_code` | the violation |
|---|---|
| `invalid_array_shape` | a field declared as an array of strings received something else, or an element of it was not a string |
| `invalid_object_shape` | a field declared as a JSON object received a scalar, an array, or null |
| `invalid_numeric_field` | a field declared as a number received a non-numeric value |
| `invalid_params_envelope` | the top-level `{action, params}` contract was violated — a null payload, a field outside the envelope, a missing or non-string `action`, a non-object `params` |
| `invalid_type` | a field declared as a scalar (string, boolean) received a different JSON type |
| `invalid_enum_value` | a field declared as an enumeration received a value outside the closed set |

`invalid_params_envelope` is its own code because it is a different class
of mistake from a wrong field type: the host adapter put the parameters at
the wrong nesting level. An operator debugging that needs to see it counted
separately from "the value of `limit` was a string".

#### How the classification is decided

The classification is **typed, not textual**. A payload-shape rejection
carries a `*PayloadShapeError`, and the classifier recognises it by type.
The classifier's own contract forbids matching message bodies wholesale,
and the reason is operational: a substring rule over "must be a" would
also swallow a substrate error that happens to describe a shape, and it
could not tell "the caller sent the wrong JSON type" from "the substrate
mentioned a missing artifact in a sentence that has nothing to do with
one".

The caller-facing **message is unchanged** by this classification. Agents
that match on error text keep working; what moved is which class the
dispatch audit records.

#### The one CHECK-constraint exception

A SQL `CHECK constraint failed` is a system fault by default — it can mean
a schema defect or a broken internal invariant. Exactly one such failure
is a caller mistake, and it is handled at the boundary instead: the handoff
`ended_state` enumeration is validated before the write, naming its four
permitted values (`clean`, `crashed`, `interrupted`, `force_end`). The
table's `CHECK` constraint is the backstop for a write that bypassed the
validated path, and the classifier treats that one column's rejection as
`validation`/`invalid_enum_value`. Every other `CHECK` failure keeps its
system-fault classification.

#### Historical rows

The classification is computed **at write time** and nothing backfills
it. Rows written before the payload-shape family existed keep the
classification they were written with; the change applies to new
invocations only. Doctor reports the pre-existing rows under
`historical/unclassified` rather than reclassifying them, precisely
because it does not parse `error_message` to backfill a classification it
cannot verify.

### Supply-Chain Identity (Commit Signing)

Every commit to the MPM repo ships GPG-signed by default (`commit.gpgsign=true` is configured in `.git/config`). The signing key identity is the substrate's cryptographic commit author — not just a "developer" label. Without commit signatures, supply-chain attacks (compromised dev box, replayed commits) are undetectable at the substrate level.

A clean run of `git log --pretty=format:"%G? %h %s"` should show `G` (good signature) on every commit since signing was enabled. Anything else is a forensic event:

| Flag | Meaning | Action |
|---|---|---|
| `G` | Good signature | Trust as normal |
| `B` | Bad signature (key mismatch or tampered commit) | Do NOT merge; investigate |
| `N` | No signature | Pre-signing-era commit, or commit was forced without `--no-gpg-sign` |

**Verify a key against its expected identity** before trusting a clone:

```bash
git config --get user.signingkey                  # short key ID (e.g. 3C049C8EF8936F94)
gpg --list-keys --keyid-format=long <short-id>    # full fingerprint + uid
```

The uid on the key should match the project's documented author identity. A mismatch is either a config drift, a key rotation that wasn't documented, or an active impersonation attempt — investigate before pulling.

**Why this matters for an autonomous substrate:** the agent writes code that other agents and humans will eventually load. Combined with the four enforcement patterns above (source-of-truth + cache, property tests, AST guard rails, self-heal whitelist), commit identity closes the loop on *who* wrote the substrate, not just *what* it does.

---

## 11. Glossary

The conceptual vocabulary of MPM. Implementation-specific terms (decay, wake, LTM, recency, challenge lifecycle) are defined where they appear, not here. The glossary is for understanding the architecture, not for looking up every noun.

**Artifact.** A persistent cognitive object: Memory, Decision, Theory, Lesson, or Evidence. Each has its own lifecycle.

**Confidence.** A derived `[0, 1]` estimate of how much the system believes an artifact. Computed from supporting evidence minus contradicting evidence minus time decay. The stored `confidence` column is a cache; the evidence ledger is authoritative.

**Core.** The small, stable part of MPM: Memories, Decisions, Theories, Lessons, Evidence, Confidence. Changes here require demonstrated usage evidence.

**Decision.** A choice with explicit context, the choice made, and the rationale.

**Evidence.** A piece of information that supports or challenges another artifact. Confidence is derived from the evidence ledger.

**Memory.** A general fact, observation, or synthesized insight.

**Projection Principle.** MPM is *closed under observation*: every node, action, and lifecycle event is introspectable through the substrate itself. Maintaining that closure requires five commitments — the substrate records facts; it records facts about facts (events, invocations); it **never** records views of facts (projections, scores, summaries); every view is computed from authoritative state at read time; and commands and CLI surfaces may evolve, but truth may not. This is the principle the architecture is built on. The Projection Test below is its operational form, applied at PR review.

**Projection Test.** A design constraint applied before adding any new table, column, cache, score, or summary: if the value can be computed from authoritative state at read time, do not persist it. The burden of proof is on persistence. See CLAUDE.md.

**Runtime.** The evolvable part of MPM: wake, scheduling, personas, modes, directives, routing, audit, review. Changes here are cheap; changes to Core are not.

**Theory.** A testable hypothesis with explicit validation criteria. Theories have lifecycle states: pending → proven | disproven.

---

If you only care about *what* MPM is and *how to use it*, stop at §10. If you are extending MPM, writing tests, or reviewing invariants, continue.

---

## Appendices

## Appendix A: Shared Epistemology Implementation

**Cross-references:** §6.5 Layers 0-3, §10 (audit cluster proposals, where applicable).

This appendix is the deep dive behind §6.5. The narrative above says *what*; this section says *how*. The atomic-epic hashes in each section header let you find the original commit if a future change makes prose stale.

## A.1 Layer 0 — Federation

**Atomic epics:** `6aee1d7` (federation), `61a8418` (FTS sync + singleton), `433dd9f` (architecture split), `c4ba2aa` (singleton migration).

### The two databases

- **Local DB** — `~/.mpm/src/db/mpm.db`. Single canonical tactical-memory DB. Override the workspace root via `MPM_WORKSPACE` (the DB lives at `$MPM_WORKSPACE/src/db/mpm.db`). There is no `<workspace>` subdirectory tier — each MPM process opens one DB per workspace. The DB path is never derived from the current working directory, so running `mpm` from a source checkout cannot create or adopt a second database there.
- **Shared DB** — `$MPM_SHARED_DB` if set; no default path. Cross-project house rules, operator-gated. If the env var is unset (or the file at that path is missing), mpm runs in local-only mode. The convention `~/.mpm/shared/shared.db` is suggested but not enforced.

Each MPM process attaches both via `ATTACH DATABASE '<shared_path>' AS shared`. Cross-DB queries become plain SQL: `SELECT … FROM shared.memories WHERE …`. There is no separate service, no IPC, no serialization layer.

### Shared Premium (the score boost)

```
shared rule match:                score = base × 1.20
shared rule that also matches
  a query_global_rules scan:      score = base × 1.35
local memory:                     score = base × 1.00
```

The boost is multiplicative, not additive. House rules outrank noisy local memories without being able to *invent* matches — the boost only applies to rows that already pass the base relevance threshold. A bad rule can't bury good local facts by sheer score.

### FTS5 sync triggers

Local FTS5 is unaffected. Shared FTS5 (`shared.memories_fts`) is kept in lockstep with `shared.memories` via three triggers:

```sql
CREATE TRIGGER IF NOT EXISTS shared.shared_memories_ai
AFTER INSERT ON shared.memories
BEGIN
    INSERT INTO shared.memories_fts(rowid, content, tags) VALUES (new.rowid, new.content, new.tags);
END;

CREATE TRIGGER IF NOT EXISTS shared.shared_memories_ad
AFTER DELETE ON shared.memories
BEGIN
    INSERT INTO shared.memories_fts(shared.memories_fts, rowid, content, tags) VALUES('delete', old.rowid, old.content, old.tags);
END;

CREATE TRIGGER IF NOT EXISTS shared.shared_memories_au
AFTER UPDATE ON shared.memories
BEGIN
    INSERT INTO shared.memories_fts(shared.memories_fts, rowid, content, tags) VALUES('delete', old.rowid, old.content, old.tags);
    INSERT INTO shared.memories_fts(rowid, content, tags) VALUES (new.rowid, new.content, new.tags);
END;
```

The triggers are idempotent (`IF NOT EXISTS`) and live in the shared DB itself, so a fresh process picks them up at attach time without a separate migration step. The "already exists" warnings on subsequent attaches are harmless.

### The `is_global` column

`shared.memories.is_global` marks rows that originated as shared rules:

- Local writes always set `is_global = 0` (never the local write path).
- `record_global_rule` always sets `is_global = 1`.
- `promote_to_global` flips it on an existing memory.

This is the audit trail: any `is_global = 1` row was either created by the operator (`record_global_rule --confirm=true`) or explicitly promoted (`promote_to_global`).

### Configuration

| Env var | Effect |
|---|---|
| `MPM_SHARED_DB` | Path to the shared DB. If unset or path missing, shared features are disabled (local-only mode). |
| `MPM_SHARED_READONLY` | If `1`, attach in read-only mode. Default: read+write. |

### Concurrency

- **SQLite ATTACH is per-connection.** Each MPM instance attaches its own connection.
- **WAL mode on both DBs** allows concurrent local writers without blocking.
- **Cross-DB transactions are NOT supported.** Every shared write is its own atomic transaction on the shared DB. This is fine because shared writes are append-mostly and operator-gated.
- **`getDB()` singleton** (`c4ba2aa`) means one `DatabaseManager` per process, one ATTACH, one connection, no leak surface.

### What lives in shared vs local

| Lives in shared | Lives in local |
|---|---|
| House rules (cross-project conventions) | Project-specific facts |
| Cross-project decisions | Session state |
| Durable operator rules | Tactical context |
| Resolution/arbitration memory (the audit trail of "what we decided") | Theories tied to local artifacts |
| Federated contradiction log | Workspace-specific lessons |

## A.2 Layer 1 — Shared Vector Search

**Atomic epic:** `2ff0bda` (IVF).

### Why IVF in SQLite, not a vector DB

The shared DB holds house rules. Semantic recall over them is the operator's only escape hatch from "I know the rule exists but I don't remember the exact wording." The choices were:

1. Brute-force cosine over the shared DB.
2. An external vector database (Qdrant, Milvus, etc.).
3. An in-SQLite ANN index.

MPM chose (3). The constraint was to avoid parallel infrastructure — no new service, no second storage surface to back up, no second connection to coordinate. The in-SQLite IVF satisfies that: it lives in `shared.memory_vectors_ivf`, is queried via the same `DatabaseManager` connection, and survives restarts without re-loading.

### The IVF structure

```
nlist  = 16           # number of Voronoi cells
nprobe = 4            # cells visited per query
dim    = 768          # nomic-embed-text output
```

A query:

1. Computes the embedding of the query text (768d).
2. Finds the `nprobe=4` nearest centroids (out of 16 cells) by cosine distance.
3. Returns the union of `postings[centroid]` — the actual memory IDs in those cells.
4. Brute-force cosine within the returned set, sorted descending.

Speedup vs. brute-force: ~3-4× at this corpus size, with negligible recall loss (the nprobe/nlist ratio is tuned to the embedding model + corpus size).

### The VectorMatch circuit breaker

The `VectorMatch` circuit breaker refuses to start a vector scan that would touch more than `nlist × nprobe` centroids. The breaker caps worst-case work and prevents runaway scans if the index is corrupted or the centroids are wildly imbalanced.

## A.3 Layer 2 — Conflict Detection

**Atomic epic:** `3fb2b75` (Arc 1: Conflict Resolution loop).

### The detection surface

`shared.contradiction_log` is the queue. Every shared write that produces a near-miss against an existing memory is logged with:

- `memory_id_a`, `memory_id_b` (the symmetric pair, not winner/loser)
- The provenance link that flagged the near-miss
- The detection timestamp
- The protobuf-shape score for each side
- The resolution status (`pending` / `resolved` / `arbitration_needed`)

The detection runs **inside `mpm_memory action=query`'s result set**, not as a background ticker. This is opportunistic: detection happens exactly when an agent is looking at the shared DB anyway, so there is no separate timer, no panic-recovery surface.

> **Superseded 2026-10-13.** Query-time detection was removed. A queue row is
> a *review item*, not a finding, and cosine similarity cannot tell a
> contradiction from a duplicate. Rows are now added only by an explicit
> `--propose` scan; the queue is otherwise written only by resolution.
> Existing rows are preserved and read exactly as described here. See
> [`RECALL-MUTATION.md`](./RECALL-MUTATION.md).

### Protobuf-shape scoring

```
score = 0.5·confidence + 0.3·freshness + 0.2·reinforcement
```

Bounded to `[0, 1]`. The 50/30/20 split is intentional:

- **confidence (0.5)** dominates — what the system currently believes the artifact says.
- **freshness (0.3)** catches stale knowledge that hasn't been reinforced. A rule from 2024-01-01 with weight=5 scores lower on freshness than one from 2026-07-07 with the same weight.
- **reinforcement (0.2)** is a tiebreaker for facts that get re-surfaced often.

### The close-call margin

If the two candidates in a near-miss land within `0.10` of each other on the protobuf score, the system **does not** auto-resolve. It writes a `pending` row in `shared.theories` and waits for an operator. The asymmetry is deliberate:

- A clean winner can be auto-resolved (low risk).
- A coin-flip always escalates (high risk, operator judgment required).

## A.4 Layer 3 — Conflict Resolution + Arbitration Closure

**Atomic epics:** `3fb2b75` (Arc 1), `8bfe737` (Arc 1 Closure).

### applyResolution

When a contradiction resolves (either by auto-resolve or operator action), `applyResolution` performs four operations in a single transaction:

1. **Write a resolution memory** — captures the choice and rationale as a new `shared.memories` row.
2. **Mark the queue resolved** — UPDATE the `shared.contradiction_log` row with `resolved_at` and `resolution_memory_id`.
3. **Append evidence to the winner** — INSERT a `shared.evidence` row tagged `type='resolution_survived'`, `strength=1.0`, `source_group='resolution:<queue_id>'`, `independence_factor=1.0`. Asymmetric: only the winner, not the loser.
4. **Tag the loser with arbitration metadata** — patch the loser's metadata with `status='archived'`, `operator_arbitration=true`, and (if applicable) `arbitration_theory=<id>`.

The asymmetric evidence write is the entire reward mechanism. A memory that has survived N contradictions accumulates 1.0×N supporting evidence in its confidence ledger — the system is literally rewarded for being right under pressure.

### ResolveArbitrationTheory (the operator path)

When the operator resolves an arbitration theory via `mpm resolve_theory <id> <conclusion> --winner=<memory_id>`, the system does the same four operations, but:

- The metadata flip is done via `UpdateSharedMemoryMetadata` (not `applyResolution`'s path) because arbitration theories live in `shared.memories`, not in the local theories table.
- The loser is tagged with `operator_arbitration=true` and the originating `arbitration_theory` ID in its metadata.
- The theory status flips to `resolved` (or `disproven` depending on conclusion).

### JSON-merge gotcha

SQLite's `||` operator on JSON columns is **plain string concat**, not JSON merge. The naive `metadata = COALESCE(metadata, '{}') || ?` produces `{"status":"pending"}{"status":"resolved",…}` — invalid JSON, `json_extract` returns the old value.

Fix: read existing metadata, deep-merge in Go (`UpdateSharedMemoryMetadata` helper), write the merged result. Patch keys win on collision. This is the single most important SQLite-specific lesson from the Arc 1 closure; it's reapplied in `broadcast.go` for the same reason.

### The arbitration auto-slash loop

```
operator:  mpm resolve_theory <arbitration_id> <conclusion> --winner=<memory_id>
    ↓
mpm resolve_theory handler
    ↓
ResolveArbitrationTheory(arbitrationID, winnerID, conclusion)
    ↓ (single transaction)
    ├── write resolution memory
    ├── mark queue resolved
    ├── UpdateSharedMemoryMetadata(loser) → status=archived, operator_arbitration=true, arbitration_theory=<id>
    ├── UpdateSharedMemoryMetadata(winner) → confidence bump
    ├── Append resolution_survived evidence row
    └── UpdateSharedMemoryMetadata(arbitration_theory) → status=resolved
    ↓
Auto-broadcast hook (Appendix B, Layer 4)
    ↓
INSERT wake rows for every active session except the broadcaster
```

The loop closes. The auto-broadcast hook is the final step — every other piece of state is updated atomically; the broadcast is a side-effect notification.

## A.5 End-to-end smoke

End-to-end verification (8 steps, all green):

1. Seed two contradictory rules into the shared DB.
2. Run `mpm ops resolve-contradictions` (dry-run) — see the queue.
3. Adjudicate it with `--adjudicate=<queue_id>:"<why the claims conflict>"`, then apply with `--apply` — resolves, writes resolution memory, asymmetric evidence row. (`--apply` alone is refused for an unadjudicated row.)
4. Verify the winner has the `resolution_survived` evidence row.
5. Verify the loser has `status='archived'` and `operator_arbitration=true` in its metadata.
6. Create a close-call contradiction.
7. Run `mpm ops resolve-contradictions` on the close-call — should write a `pending` arbitration theory, not auto-resolve.
8. Operator resolves the arbitration theory with `mpm resolve_theory <id> <conclusion> --winner=<id>` — verifies the auto-slash loop.

## A.6 What "shared" means in practice

A memory is shared if `is_global = 1`. A contradiction is shared if its `memory_id_a` / `memory_id_b` both have `is_global = 1`. A resolution memory is shared if the originating queue was shared. A theory is shared if it was created from a shared contradiction.

The asymmetry: local contradictions are NOT written to `shared.contradiction_log`. They stay in the local theories table and are surfaced via local wake context. The shared log is exclusively for cross-project house rules, where one agent's local belief might contradict another's — that's the case that needs federated resolution.

---

## Appendix B: Arc 2 (Active Dissemination) Implementation

**Cross-references:** §6.5 Layer 4, §9 "Event Wakes."

This appendix is the runtime deep dive behind Arc 2. The narrative above says *what* the layer does; this section says *how* it does it.

Arc 2 is shipped at `efec046` (2026-07-07). All smoke tests + unit tests green. The pre-implementation design rationale is preserved in the commit message; this appendix supersedes it.

## B.1 Schema (as-built)

```sql
-- Active-agent registry. Every MPM call silently bumps last_heartbeat.
CREATE TABLE IF NOT EXISTS shared.bcast_sessions (
    session_id      TEXT PRIMARY KEY,
    agent_id        TEXT NOT NULL,
    hostname        TEXT,
    first_seen_at   TEXT NOT NULL,
    last_heartbeat  TEXT NOT NULL,
    total_calls     INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS shared.idx_bcast_sessions_heartbeat
    ON bcast_sessions(last_heartbeat);

-- The fan-out surface. PRIMARY KEY on wake_id → O(1) dedup.
CREATE TABLE IF NOT EXISTS shared.bcast_event_wakes (
    wake_id         TEXT PRIMARY KEY,    -- sha256(memory_id + ":" + target + ":" + content_hash)[:12]
    target_session  TEXT NOT NULL,
    source_agent    TEXT NOT NULL,
    memory_id       TEXT NOT NULL,
    kind            TEXT NOT NULL CHECK(kind IN ('rule','resolution','arbitration','memory')),
    content_hash    TEXT NOT NULL,
    rationale       TEXT NOT NULL,
    created_at      INTEGER NOT NULL,
    fired           INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS shared.idx_bcast_wakes_target
    ON bcast_event_wakes(target_session, fired);
CREATE INDEX IF NOT EXISTS shared.idx_bcast_wakes_memory
    ON bcast_event_wakes(memory_id, created_at);

-- Cross-reboot identity cache.
CREATE TABLE IF NOT EXISTS shared.bcast_agents (
    agent_id            TEXT PRIMARY KEY,
    first_seen_at       TEXT NOT NULL,
    last_session_id     TEXT,
    total_heartbeats    INTEGER NOT NULL DEFAULT 0,
    total_broadcasts    INTEGER NOT NULL DEFAULT 0
);
```

**Why the `bcast_` prefix.** `internal/core/schema.go` installs a local `sessions` table into the shared DB on attach via `rewriteTablePrefix(ddl, "shared.")`. Renaming Arc 2's tables with the `bcast_` prefix avoids a silent collision (CREATE TABLE IF NOT EXISTS would have been a no-op for the second one).

## B.2 The wake_id math

```
wake_id       = sha256(memory_id + ":" + target_session + ":" + content_hash)[:12]
content_hash  = sha256(content + "|" + sorted(tags))
```

- **48 bits of entropy** (`12 hex chars × 4 bits = 48 bits`) → ~10¹⁴ unique IDs before 50% collision probability (birthday bound).
- **PRIMARY KEY, not UNIQUE INDEX** → `INSERT OR IGNORE` is the dedup mechanism at the storage layer. No app-level check, no TOCTOU race.
- **content_hash includes only (content + sorted tags).** A rule body text change → new content_hash → new wake_id → new wake fires. A metadata-only update (e.g., `status=challenged`) does NOT change the content_hash, so re-broadcasts are no-ops. This matches the rule that the receiver doesn't need to re-hear the same content because of bookkeeping churn.

## B.3 Fan-out algorithm (Go-side)

```
func BroadcastMemory(memoryID string, opts BroadcastOpts) (BroadcastReport, error):
    1. Resolve memory: SELECT content, tags FROM shared.memories WHERE id = memoryID
    2. Compute content_hash = sha256(content + "|" + sorted(tags))
    3. Discover active sessions:
         a. With opts.ToAgents: lookup agent_id → session_id pairs; refuse any offline target
         b. Without:           SELECT session_id, agent_id FROM shared.bcast_sessions
                                 WHERE last_heartbeat > now - 24h
    4. For each active target:
         a. If target.session_id == opts.SourceSessionID: continue  (self-skip)
         b. wake_id = sha256(memoryID + ":" + target.session_id + ":" + content_hash)[:12]
         c. INSERT OR IGNORE INTO shared.bcast_event_wakes (..., fired=0)
         d. If rows affected == 0: deduped++; else new++
    5. Return BroadcastReport{MemoryID, Kind, ContentHash, Targets, NewWakes, DedupedWakes}
```

## B.4 Auto-broadcast hooks

Three operator commands trigger auto-broadcast as a strict side-effect of an explicit gate. **All three are non-fatal**: a broadcast failure does NOT roll back the underlying write. The resolution is ground truth; the broadcast is the notification.

| Command | What auto-broadcasts | Implementation site |
|---|---|---|
| `mpm ops record_global_rule --confirm=true` | The new rule (kind=rule) | `internal/core/tools/handlers.go::handleRecordGlobalRule` |
| `mpm ops resolve-contradictions --apply` | The resolution memory (kind=resolution, source=arc1-resolver) | `internal/core/contradiction_log.go::ResolveOneContradiction` |
| `mpm resolve_theory <id> <conclusion> --winner=<id>` | The arbitration verdict (kind=arbitration, source=arc1-arbitrator) | `internal/core/contradiction_log.go::ResolveArbitrationTheory` |

Internal agent writes (without an operator gate) do NOT trigger broadcasts. The asymmetry is deliberate — auto-broadcasts are a notification, not a control surface.

## B.5 Receive path

```
mpm call mpm_wakes --payload '{"action":"check_pending_event","params":{"session_id":"..."}}'
```

Mirrors `check_wakes`:

```sql
WITH pending AS (
    SELECT wake_id, ... FROM shared.bcast_event_wakes
    WHERE target_session = ? AND fired = 0
    ORDER BY created_at ASC LIMIT 100
)
UPDATE shared.bcast_event_wakes SET fired = 1
WHERE wake_id IN (SELECT wake_id FROM pending)
RETURNING *;
```

The CTE-updating-read pattern is atomic — concurrent callers see disjoint wake_id sets.

**Opportunistic fold.** `cmd/mpm/call.go` calls `CheckPendingEventWakes(ac.SessionID)` after every handler returns and folds the result into the `EventWakesPending` block on the response. So every MPM call surfaces pending event wakes automatically, without an explicit pull.

### Wake open_works ordering

`read_wake_context` surfaces at most five open work items ordered by `updated_at DESC` (created_at DESC as tiebreak): freshly created work and old-but-recently-touched work rank ahead of stale history, so a fresh agent sees current work instead of the five oldest items. Closed and cancelled work never appears, and neither does archived work (see §Work, "Status and visibility are separate filters"). Both JSON and system-prompt projections consume identical underlying data; the handoff block renders once (consuming read) unless you gather read-only. `read_wake_context` accepts `params.read_only=true` for a non-consuming preview of that same snapshot; with `format="system-prompt"` the envelope also carries `handoff_id` for the exact handoff rendered, so a host hook can validate the wake content and then acknowledge that exact handoff.

### mpm_work response envelopes

`mpm_work action=list` returns `{"success":true,"works":[...],"count":N,"status":"<applied>","visibility":"<applied>"}` and `action=history` returns `{"success":true,"work_id":"...","events":[...],"count":N}`. The list envelope echoes both filter axes it applied, because `count:0` with an unstated filter is indistinguishable from "no work exists". History events are enriched with `framework_name`/`model` resolved from authoritative provenance (`tool_invocations`, falling back to `artifact_provenance`) — absent optional metadata is omitted rather than fabricated. `works.session_id` is populated from the ActiveContext session when the caller omits it. `action=archive` returns the updated work; the idempotent case adds `already_archived:true`. `action=unarchive` returns the updated work with no `archived_at` key.

## B.6 Wake payload shape

| Field | Meaning |
|---|---|
| `wake_id` | Deterministic sha256 prefix — receiver uses for idempotency |
| `source_agent` | Who broadcast (operator + agent ID) |
| `memory_id` | What to fetch — receiver does its own `mpm query memory <id>` if it needs the full text |
| `kind` | `rule` / `resolution` / `arbitration` / `memory` |
| `content_hash` | Receiver-side drift detection |
| `rationale` | The WHY (non-negotiable) |
| `created_at` | Unix epoch |

The full memory content is NOT in the wake — signal, not transport. 100-target fan-out ≈ 100KB total, not 10MB. The receiving agent does its own `mpm query memory <id>` if it needs the full text. If we ever need a "firehose" mode, that's a separate `--include-content` flag and a separate review.

## B.7 Tests (12 unit tests, all green)

- Heartbeat lifecycle: `TestHeartbeat_FirstCallInserts` / `TestHeartbeat_SecondCallBumps` / `TestHeartbeat_ZeroHeartbeats`
- Discovery: `TestDiscoverActiveSessions_FiltersExpired` — 24h window
- Dedup: `TestBroadcastMemory_DeterministicID` — same input → same wake_id, dedupe counter
- Drift: `TestBroadcastMemory_DifferentContent` — content change → new wake_id
- Targeting: `TestBroadcastMemory_TargetedFanout` / `TestBroadcastMemory_RejectsOfflineTargets` — `--to` semantics
- Pickup: `TestCheckPendingEventWakes_MarksFired` — atomic pickup + idempotency
- Dry-run: `TestBroadcastMemory_DryRun` — populates report, writes 0 rows
- Rationale: `TestBroadcastMemory_AutoExtractResolutionRationale` — kind=resolution auto-builds rationale
- Validation: `TestBroadcastMemory_RejectsNoRationale` — kind=memory without `--rationale` refused
- Self-skip: `TestBroadcastMemory_SkipsSelf` — source session not in target list

End-to-end invariant (6 steps): heartbeat → seed → broadcast → dedup → cross-agent → pickup.

## B.8 SQLite limitations discovered

Documented in the Arc 2 implementation lesson:

1. `CREATE INDEX shared.idx ON shared.table(col)` is rejected when shared is attached ("near '.': syntax error"). Workaround: prefix INDEX NAME with `shared.`, use bare table name.
2. `CREATE TABLE IF NOT EXISTS shared.X` is ACCEPTED (the opposite of indexes — easy to confuse).
3. `FOREIGN KEY ... REFERENCES shared.X` is rejected with the same syntax error. Workaround: drop the FK, treat as advisory.
4. `sessions` and `agents` collide with the local BaseTables. The `bcast_` prefix avoids this.
5. SQLite `||` is plain string concat, not JSON merge. Already documented from Arc 1 closure — reapplied in `broadcast.go` for metadata writes.

## B.9 Operational notes

- **Cross-DB transactions are NOT supported.** Each `INSERT OR IGNORE` is its own transaction on the shared DB.
- **WAL mode on both DBs** allows concurrent local writers without blocking.
- **Heartbeat is passive.** Every MPM call writes a heartbeat via `cmd/mpm/call.go`'s pre-handler. Optional `mpm ops heartbeat` exists for tooling that doesn't run agents.
- **Cold-start does NOT replay old wakes.** `mpm_memory action=query` handles history; event wakes are real-time push only.
- **Self-skip is by session_id, not agent_id.** An agent running in multiple sessions gets the wake in each one (except the broadcasting one).

---

## Appendix C: Enforcement Patterns

**Cross-references:** §3.2 (Design Principles), §6.2 (Confidence Engine), §10 (Reliability, audit cluster proposals, self-heal).

The specification states invariants in prose. This appendix is where the enforcement patterns live. Every claim of "this is guaranteed" in MPM maps to one of the patterns below. Once you have internalized these, the architecture reads differently — every "X is enforced" statement in the body of the document is one of these four patterns in a costume.

## C.1 Pattern 1: Source-of-truth + derived cache

**The principle:** If two values could disagree, exactly one of them is authoritative. The other is a derived cache that can be regenerated.

**The canonical example — confidence.**

The `confidence` column on `memories` is a performance cache. The evidence ledger (`shared.evidence` + `local.evidence`) is the source of truth. If they disagree, the cache is wrong.

How this is enforced:

- `mpm_evidence action=add` recomputes confidence in the same transaction as the evidence INSERT. If recompute fails (e.g., CHECK constraint on `confidence_history.trigger`), the entire transaction rolls back — no orphan evidence rows, no stale confidence.
- `mpm_confidence action=recompute` triggers a manual recompute from the evidence ledger.
- `mpm_confidence action=history` derives its view from evidence, not the cached column.

**The invariant:** `confidence = f(evidence, decay) at most-recent recompute`.

## C.2 Pattern 2: Property tests over implementation tests

**The principle:** Where the formula drifts but the meaning is fixed, test the meaning, not the formula.

**Why this matters.** If a property test says "decay never increases confidence" and you change the decay function from `linear` to `exponential`, the property test stays green. If a unit test says `assert(decay(0) == 1.0)`, it breaks the moment you tune the curve. The properties are forever-true; the formulas are forever-drifting.

**MPM properties pinned this way:**

- More positive evidence never decreases confidence.
- Decay never increases confidence.
- Cached confidence always matches `f(evidence, decay)` at most-recent recompute.
- `mpm ops gc` never shreds a memory with `weight >= 0` (regardless of the threshold).
- The decision ledger is append-only (no UPDATE on `mpm_decisions action=record` rows after insert).

The confidence properties are pinned in `internal/core/confidence_test.go`. When the formula changes, the tests stay green and the meaning survives.

## C.3 Pattern 3: AST guard rails

**The principle:** When a contract spans a JSON-Schema and a handler, a test enforces their agreement. A test asserts that the JSON-Schema declares the params the handler reads (and does not advertise phantom ones), so the published contract cannot drift from the implementation.

**The canonical example — audit cluster verbs.**

`snooze_cluster`, `resolve_cluster`, and `annotate_cluster` are three different verbs with three different state-transition semantics. A buggy JSON-Schema (e.g., accepting `snooze_until` on `resolve_cluster`) would let a caller confuse the two. The handler's validation is the runtime safety boundary; the schema is the published contract.

How this is enforced:

- `TestSchemaSupersetOfHandlerPayloadReads` walks every tool's JSON-Schema and every handler's payload reads, asserting the schema declares exactly the keys the handler reads.
- There is no runtime JSON-schema validation in MPM's Go code; handlers validate their payloads and remain authoritative. The guard keeps the published discovery contract honest, and `snooze_cluster`/`resolve_cluster`/`annotate_cluster` handlers each reject the other verbs' fields and missing required fields.

**Why this matters more than the example.** A reader of the audit-cluster code can reason about each verb in isolation; the AST guard is what keeps the published schema from drifting away from the verbs' handlers. The contract is encoded in tests, not the prose.

## C.4 Pattern 4: Self-heal whitelist + escalation

**The principle:** Auto-fix only what's known-safe. Escalate everything else.

**The canonical example — self-heal drift classification.**

`mpm ops self-heal` runs `runDeepScanCheck` and classifies drift into three classes:

| Class | Detection query | Behavior |
|---|---|---|
| Soft-delete ghosts | `memories_fts` rows whose joined `memories` row has `deleted_at IS NOT NULL` | **Auto-fix** (known-safe) |
| FTS orphans | Any `*_fts` row whose rowid is missing from the source table | **Escalate** (unknown) |
| Dangling memberships | `topic_memberships` referencing non-existent topics | **Escalate** (unknown) |

**Four safety boundaries on auto-fix:**

1. **Whitelist-only** — only soft-delete ghosts are auto-fixed.
2. **Bounded blast radius** — if ghost count exceeds `SelfHealMaxFix` (default 1000), refuse to auto-fix and escalate.
3. **Rate-limited** — 24h cooldown between same-signature auto-fixes.
4. **Audit trail** — every auto-fix writes a `lessons` table entry tagged `source=self-heal`.

**Why the asymmetry.** Soft-delete ghosts are the only drift class where we have a precise model of the correct state AND a proven-safe mechanism that should have produced that state. For FTS orphans and dangling memberships, we cannot tell from inside the scan whether the FTS row is the bug or the source-table row is the bug. Auto-fixing novel drift is exactly the kind of guesswork that causes data corruption. Escalate.

The cognitive loop closes through the existing wake context: when self-heal escalates unknown drift, it injects a pending theory; the next `mpm call mpm_context --payload '{"action":"read_wake_context","params":{}}'` surfaces it; the agent acts on it. **No new wake code is needed.**

## C.5 When to use which pattern

| Invariant type | Use |
|---|---|
| Value is derivable from another value | Pattern 1 (source-of-truth + cache) |
| Property holds across all formulas, current and future | Pattern 2 (property tests) |
| Contract spans JSON-Schema and handler | Pattern 3 (AST guard rail) |
| Drift detected in the substrate | Pattern 4 (whitelist + escalate) |

**Pattern 1 + Pattern 2 together:** confidence is a derived cache (Pattern 1), and the formula that derives it is pinned by property tests, not unit tests (Pattern 2). The combination means: even if someone rewrites the entire confidence engine, the system stays correct.

**Pattern 3 + Pattern 4 together:** audit clusters are protected from schema confusion (Pattern 3) and self-heal is protected from guesswork (Pattern 4). Both patterns reject the "let the system figure it out" trap.

## C.6 What these patterns reject

- **Auto-fix by inference.** "If the FTS row is missing, the source table must be the bug" — sometimes true, sometimes catastrophic. Pattern 4 rejects this.
- **Lying schemas.** A JSON-Schema that accepts `snooze_until` on `resolve_cluster` would let callers confuse the two. Pattern 3 rejects this.
- **Stale caches as truth.** A `confidence` column that disagrees with the evidence ledger is, by definition, a bug. Pattern 1 rejects this.
- **Brittle unit tests on forever-drifting formulas.** A test that pins `assert(decay(0) == 1.0)` breaks the moment the formula changes. Pattern 2 rejects this.

The discipline is the same in every case: when in doubt, escalate. The agent's wake context is the escalation surface. The user's attention is the final arbiter.

---

## Appendix D: Epistemic Cascades — Operator Reference

**Cross-references:** §4.8 (the conceptual model), Appendix C.4 (self-heal whitelist + escalation).

§4.8 says *what* a cascade is and *why* it exists. This appendix is the operator surface: the two cascade directions, the outbox schema, the queries you actually run, every tunable constant, and the troubleshooting path when nothing materialises.

### D.1 Two directions, one machine

Cascades run in two directions. Both share the outbox table, the materializer, the wake machinery, and the atomicity guarantees. They differ in trigger surface, polarity contract, and the hypothesis text the materializer writes.

| | Negative cascade | Positive cascade |
|---|---|---|
| Foundation event | becomes invalid / disproven | becomes proven / crosses the confidence ceiling |
| Trigger reasons | `theory_disproven`, `memory_shredded`, `confidence_floor` | `foundation_proven`, `confidence_ceiling` |
| Discovery path | `dependencies` JSON **or** `epistemic_provenance` rows (any polarity, including NULL) | `epistemic_provenance` rows **only**, filtered to `polarity='assumes_false'` |
| Downstream eligibility | decisions and theories | decisions and theories that explicitly opted in via `polarity='assumes_false'` |
| Hypothesis framing | "foundation invalidated; review whether the downstream conclusion still holds" | "foundation proven; review whether the downstream conclusion still holds now that the foundation is established" |

The trigger surfaces are deliberately *not* symmetric. Bare `dependencies` JSON entries cannot fire a positive cascade because the JSON carries no polarity field at all — they are structurally excluded from the positive discovery path, not merely NULL-defaulted. Opt-in via JSON is impossible by construction.

Every cascade event creates one **cascade intent** per downstream artifact. The materializer converts each intent into a **pending re-evaluation theory**, written through `ProposeTheoryWithExtras` — the standard theory write path, so the scanner and FTS5 apply exactly as they do to a hand-written theory. There is no parallel write surface.

### D.2 How the outbox gets drained

```
NORMAL OPERATION
mpm-scheduler
   → cascade_drain handler (registered tick handler)
   → claim pending intents (atomic claim inside BEGIN IMMEDIATE)
   → materialize each intent into a re-evaluation theory
   → schedule cascade wakes for the agent
```

`cascade_drain` is registered as a tick handler in `cmd/mpm-scheduler/main.go`. There is no auto-starting background goroutine on the `DatabaseManager`, and no second scheduling mechanism.

`mpm cascade materialize` is the **foreground escape hatch** — the same materializer with no time budget, because the operator has chosen to wait. Use it when you don't want to run `mpm-scheduler` for a one-shot drain, or when you need to clear a backlog outside the tick cycle (post-incident catch-up, manual cleanup, CI smoke test).

| Flag | Default | Description |
|---|---|---|
| `--once` | `false` | Run one batch and exit |
| `--max-iterations N` | `0` (unbounded) | Bound the number of batches; exits code `2` on timeout |
| `--poll-interval T` | `5s` | Sleep between empty-queue polls (minimum `1s`) |

| Exit code | Meaning |
|---|---|
| `0` | Queue drained successfully |
| `1` | Runtime error |
| `2` | `--max-iterations` exceeded |

```bash
mpm cascade materialize --once             # single batch
mpm cascade materialize --max-iterations 10  # bounded, with operator oversight
mpm cascade list-dead-letters              # failed intents + outbox summary
```

### D.3 Outbox schema

```sql
CREATE TABLE epistemic_cascade_outbox (
    id                       TEXT PRIMARY KEY,
    invalidation_event_id    TEXT NOT NULL,   -- stable event ID for causal tracing
    dead_artifact_id         TEXT NOT NULL,
    dead_artifact_type       TEXT NOT NULL,   -- 'memory' | 'decision' | 'theory'
    downstream_artifact_id   TEXT NOT NULL,
    downstream_artifact_type TEXT NOT NULL,   -- 'decision' | 'theory' only
    trigger_evidence_id      TEXT,
    cascade_depth            INTEGER NOT NULL DEFAULT 0,
    reason                   TEXT NOT NULL,   -- e.g. 'memory_shredded', 'theory_disproven'
    status                   TEXT NOT NULL,   -- 'pending' | 'processing' | 'materialized' | 'failed'
    materialized_theory_id   TEXT,            -- set after successful materialization
    attempt_count            INTEGER NOT NULL DEFAULT 0,
    next_retry_at            INTEGER,         -- unix epoch seconds; NULL = eligible now
    terminal_error           TEXT,
    created_at               INTEGER NOT NULL,
    updated_at               INTEGER NOT NULL
);

-- Idempotent dedup within one invalidation event
UNIQUE(dead_artifact_id, downstream_artifact_id, invalidation_event_id)
```

Indexes:

```sql
idx_epistemic_cascade_outbox_event        ON epistemic_cascade_outbox(invalidation_event_id);
idx_epistemic_cascade_outbox_dead         ON epistemic_cascade_outbox(dead_artifact_id);
idx_epistemic_cascade_outbox_status_retry ON epistemic_cascade_outbox(status, next_retry_at);
```

### D.4 Queries you will actually run

```sql
-- Pending intents waiting to be materialized
SELECT id, dead_artifact_id, downstream_artifact_id, cascade_depth, reason
FROM epistemic_cascade_outbox
WHERE status = 'pending'
ORDER BY created_at ASC;

-- Dead letters requiring operator review
SELECT id, dead_artifact_id, downstream_artifact_id, cascade_depth,
       terminal_error, attempt_count, created_at
FROM epistemic_cascade_outbox
WHERE status = 'failed'
ORDER BY updated_at DESC;

-- Outbox summary
SELECT status, COUNT(*) FROM epistemic_cascade_outbox GROUP BY status;

-- Every materialized cascade theory
SELECT id, metadata
FROM memories
WHERE collection = 'theories'
  AND json_extract(metadata, '$.cascade') = 1;
```

`mpm cascade list-dead-letters` wraps the second query and always exits `0`, printing the summary even when there are no dead letters:

```
CASCADE DEAD-LETTER INTENTS (status=failed)
ID              EVENT_ID  DEAD_TYPE  DOWN_TYPE  DOWN_ID    DEPTH  ATTEMPTS  TERMINAL_ERROR
intent-abc123   evt-xyz   memory     decision   abc123456  4      3         depth exceeded MaxCascadeDepth

Outbox summary — pending=2 processing=0 materialized=15 failed=1
```

### D.5 What a generated cascade theory looks like

The **subject** of the generated theory is always the downstream artifact. The hypothesis and validation criteria are written about `downstream_artifact_id`; the foundation is cited as a dependency, not reviewed as the subject.

The foundation appears in two places:

1. **`dependencies` column** — a JSON array containing `[dead_artifact_id]`. This is the discoverable citation that lets the theory participate in later cascades.
2. **`metadata.cascade.*`** — `cascade: true`, `cascade_version: 1`, `dead_artifact_id`, `dead_artifact_type`, `downstream_artifact_id`, `downstream_artifact_type`, `cascade_depth`, `generated_at` (RFC3339), and `trigger_evidence_id` when the trigger carried one.

The theory also gets a row in `artifact_provenance` with `parent_artifact_id = dead_artifact_id`, so the causal chain can be walked forensically.

**Polarity is absent, not defaulted.** The materializer writes the `artifact_provenance` row but never an `epistemic_provenance` row, so a generated cascade theory has *no* polarity row at all. It is invisible to the positive-direction discovery query. That is a deliberate safety property: even if a future change introduced a positive trigger that defaulted to `assumes_true`, generated cascade theories still could not be discovered through the polarity path, because the row does not exist.

**Recursion.** A generated cascade theory *can* be picked up by a later negative cascade — its `dependencies` JSON names the foundation, and the negative discovery path queries that JSON. It *cannot* be picked up by a later positive cascade, for the reason above. Recursion is bounded by `cascade_depth`:

| Depth | Meaning |
|---|---|
| 0 | Root invalidation event |
| 1 | Direct downstream cascade theory |
| 2 | Cascade of a depth-1 cascade theory |
| 3 | Final permitted recursive cascade |
| 4+ | Suppressed; `CRITICAL` audit event; intent enters dead-letter state |

### D.6 Polarity as a safety invariant

The `epistemic_provenance.polarity` column carries a CHECK constraint restricting it to NULL, `'assumes_true'`, or `'assumes_false'`.

| Value | Behaviour for positive cascades |
|---|---|
| NULL | Inert. Pre-existing citations and every call without an explicit polarity land here. |
| `'assumes_false'` | Explicit opt-in: "this downstream assumes the source is false." When the source is proven, the dependent surfaces for re-evaluation. |
| `'assumes_true'` | Stored per the storage contract, but no trigger surface fires on it today. Reserved. |

> Polarity is **never inferred** — not from citation content, not from keyword or negation detection in natural language, not from semantic similarity, not from dependency structure. The design is explicit-only.

A downstream that negates its foundation in plain English but never passes `polarity='assumes_false'` to `RecordProvenance` will not fire a positive cascade. That is the intended behaviour, not a gap.

### D.7 Threshold-crossing detectors

Cascades fire on the **crossing event**, not on arbitrary confidence movement. A decrease that stays above the floor does nothing; an increase that stays below the ceiling does nothing.

Negative (`internal/core/evidence_store.go`):

```go
crossed := (!hasOldConf || oldConf >= HardConfidenceInvalidationThreshold) &&
    conf < HardConfidenceInvalidationThreshold
```

Positive:

```go
ceilingCrossed := (!hasOldConf || oldConf < HardConfidenceProvenThreshold) &&
    conf >= HardConfidenceProvenThreshold
```

The `!hasOldConf` clause treats a brand-new confidence record as if its prior value sat on the safe side of the boundary. Once an artifact is below the floor, further recomputes that stay below do **not** re-trigger.

### D.8 Wake delivery cap

`CheckPendingWakes` bounds what it delivers in one call, **per kind**. There are two limits, and both are needed:

| limit | value | what it bounds |
|---|---|---|
| `MaxNotificationWakePerCheck` | 16 | notification-kind (and untagged) wake rows delivered per call |
| `MaxCronWakePerCheck` | 16 | cron-kind wake rows delivered per call |
| `MaxCascadeWakePerCheck` | 3 | cascade-kind wake rows delivered per call |
| `MaxWakeNotificationBytesPerKind` | 4096 | bytes each kind may contribute to the rendered `<system_wake_notification>` block |

> The cap throttles **delivery**, not intent creation. It never discards, suppresses, or coalesces pending intents — those live in `epistemic_cascade_outbox` and are unaffected. It only bounds how many wake rows surface to the agent in a single `check_wakes` call.

Nine pending cascade wakes drain over three `check_wakes` calls: 3, 3, 3.

The cap applies to the default (no-`kinds`) `check_wakes` call as well as to an explicit `kinds=["cascade"]` request, because the default fold selects the agent-owned allowlist and therefore includes `cascade`. The wakes beyond the cap stay pending (`fired=0`) and are delivered by a later call.

**The byte cap is a real bound, because every rendered field is itself bounded.** A cap measured on a batch bounds the *response* only if every member of the batch is bounded, and the row cap does not bound the members: the `directive_id` is caller-supplied, so one wake could carry a 200 KB `directive_id` and make the block fifty times its own cap. Measured at the head that carried the byte cap but not the field bounds: one wake with a 204,800-byte `directive_id` rendered a **204,957-byte** block against a 4,096-byte per-kind cap, and the same wake's *structured* row was **205,020 bytes**.

| bound | value | what it bounds |
|---|---|---|
| `MaxWakeRenderedIDBytes` | 8 | the rendered wake id |
| `MaxWakeRenderedReasonBytes` | 80 | the rendered reason, in **bytes** |
| `MaxWakeDirectiveIDBytes` | 256 | the rendered `directive_id`, in bytes |

Every cut is made at a **character** boundary. A byte cut can land inside a multi-byte character; the renderer then escapes the orphan byte as `\xNN`, which mangles the text the agent reads and makes the line's byte cost unpredictable. The reason is therefore quoted as *up to 80 bytes*, not *up to 80 chars*.

With those bounds in place a single rendered row is at most ~450 bytes, so **the per-kind byte cap is never exceeded** — not even by one row — and the block is bounded at `3 × 4096` bytes plus its fixed wrapper.

**The structured payload is a separate surface, with a separate bound.** The rendered block is not the only thing the agent receives. A tool whose handler consumes due wakes itself returns them in its own envelope (`WakesPending` / `wakes_pending`), and that payload carries the same caller-supplied fields. It is bounded by the delivered-row bounds, not by the rendered block's byte cap:

| bound | value | what it bounds |
|---|---|---|
| `MaxWakeDeliveredStringBytes` | 256 | each caller-supplied string in a delivered row — the reason, the `theory_id`, the `created_by`, and every string value in the metadata |
| `MaxWakeDeliveredMetadataBytes` | 512 | the marshalled metadata document of a delivered row |
| `MaxWakeDeliveredMetadataKeys` | 16 | the number of keys in a delivered row's metadata |
| `MaxWakeDeliveredIDBytes` | 64 | the wake id in a delivered row (defensive — the id is substrate-generated) |

A metadata key that did not fit is not silently lost: the delivered metadata carries a `_mpm_meta_truncated` marker naming how many keys were omitted. The **stored** row is not modified — the persisted value stays the source of truth and remains readable through `mpm_wakes list`. The bound is on the **delivered** view.

**The accounting: three quantities, three bounds, and they do not share one budget.**

| quantity | bound |
|---|---|
| the rendered wake block | `3 × MaxWakeNotificationBytesPerKind` + the block's fixed wrapper |
| the structured `WakesPending` payload | the row caps × the per-row delivered bounds above |
| the tool's own payload | the MCP output policy's own threshold, 20,480 bytes (`internal/core/tools/output_policy.go`) |
| the MCP **envelope** | the block **plus** the tool's payload — it MAY exceed the policy's threshold, even when neither part does |

The MCP adapter prepends the wake block to the tool's response **after** the output-policy spill decision, so the policy's threshold applies to the tool's payload **alone** and never bounded the wake block. The envelope is the sum of two independently bounded quantities. Measured over the real MCP transport: a 9,043-byte block beside a 54,965-byte tool payload — which the policy spilled on its own — is 1,393 bytes to the host.

**The arming path refuses what it cannot render.** The `directive_id` is the identifier the agent passes back to `read_directives`, so a shortened one would name no directive: the wake would be unusable rather than merely truncated. `mpm_wakes schedule` therefore **refuses** a `directive_id` longer than `MaxWakeDirectiveIDBytes` and says that no wake was created. The refusal is at the agent-facing boundary, so the internal producers keep their capabilities. A wake that reached the table by another route — an older binary, direct SQL, a future producer — is still bounded on delivery, and a `directive_id` that was cut says so: the marker names the original byte length.

**The budget is per kind, so no kind can starve another.** A single global budget applied in selection order would let the oldest kind consume the whole allowance on every call — with a 7-day notification backlog and a 1-hour cron backlog, the newer kind's share would be zero *forever*, which is a silent loss window. Per-kind limits give every kind an independent share, so every kind makes progress on every call.

**The budget throttles; it never drops.** A wake that does not fit stays **pending** (`fired=0`) and remains eligible for the next call, exactly as a cascade wake above `MaxCascadeWakePerCheck` already behaves. Nor can an oversized wake starve the wakes behind it: every rendered field is bounded, so an oversized wake costs only its *bounded* size against the budget, and the healthy wakes behind it are delivered in the **same** call. Before the field bounds, the oversized row consumed its kind's whole allowance and the ten rows behind it waited for the next call.

**Why 16.** The budget has to keep up with production: one one-minute cron task produces 60 wakes/hour, so 16 wakes per call keeps up with an agent that issues one request every four minutes, and has 16× headroom for an agent that issues one per minute. It also has to be small enough not to swamp the agent's triage — the seeded directive `mpm-seed-wake-triage-policy` tells the agent to alert the user for every entry with `overdue_secs <= 86400`, so a burst of 60 identical cron entries is 60 identical alerts. 16 is a page, not a wall.

**The budget does not bound the backlog.** The fold's batch is bounded by the pending backlog, and the backlog is bounded only while `cron-tasks × 60 rows/hour ≤ sweep capacity per hour` — see [the Agentic Cron section](#agentic-cron-recurring-tasks) for the arithmetic and for the requirement to re-derive `CronRetentionNormalLimit` when a second one-minute cron task is added.

```sql
-- The canonical kind predicate the budget's per-kind selection uses.
-- It reads the kind through the always-valid JSON expression, so a
-- corrupt metadata row cannot abort the statement and a row written
-- with different whitespace is classified identically.
SELECT * FROM scheduled_wakes
WHERE fired = 0
  AND (json_extract(CASE WHEN json_valid(metadata) THEN CASE WHEN json_type(metadata) = 'object' THEN metadata ELSE '{}' END ELSE '{}' END, '$.kind') = 'cascade')
ORDER BY target_time ASC, id ASC
LIMIT 3;
```

### D.8a Wake delivery is at-most-once and not crash-safe

The fold's pipeline is `selected → COMMIT(fired=1, fired_at) → presented to the agent`. A crash between the COMMIT and the presentation loses the wake: the row is `fired=1` with no metadata note, byte-identical to a genuinely delivered row (see [the Agentic Cron section](#agentic-cron-recurring-tasks) for the three states).

Consequences, stated plainly:

- Opportunistic delivery is **at-most-once**. A wake is delivered at most once, and a wake lost in the crash window is **not** re-delivered.
- The fold writes **no** delivery audit note. The `expired.reason=cron_1h_retention` note belongs to the **sweep** path alone; its absence proves nothing about the fold.
- The delivery axis (`delivery_state` / `delivered_at`) is **scheduler-dispatch only** today. A fold-delivered row keeps `delivery_state IS NULL` and `delivered_at IS NULL` — "retired, never delivered", in the delivery-state design's own words — even though the agent did receive it.

Before a cron wake can be called a delivery **obligation**, the axis needs a `presented`/`delivered_at` write by the fold, plus a claim/lease so a crashed fold is reclaimable. That is Stage B/C work and is not implemented here.

### D.9 Drain budget semantics

`cascade_drain` runs under a per-tick wall-clock budget and logs a `cascade drain yielded` line with one of four `yield_reason` values:

| `yield_reason` | Operational meaning |
|---|---|
| `queue_empty` | Outbox drained. Normal completion; handler exits until the next tick. |
| `budget_exhausted` | Budget consumed before the queue drained. Pending intents remain. Expected under load — the next tick resumes. |
| `context_cancelled` | Scheduler shut down mid-tick. Expected on daemon stop; the next start picks up where it left off. |
| `error` | Real handler or DB failure during a batch. An `AuditWarn` plus a structured `Error` line are written. Investigate. |

`budget_exhausted` is **not** a failure. If you see it consistently, either raise `CascadeDrainOptions.Budget` or look at why the backlog is large (`SELECT COUNT(*) FROM epistemic_cascade_outbox WHERE status='pending'`). The scheduler's 60s tick leaves 30s of headroom for the default drain budget.

### D.10 Retry, backoff, and atomicity

| Attempt | Backoff |
|---|---|
| 1 | 2 seconds |
| 2 | 4 seconds |
| 3 | 8 seconds |

After `MaxRetries = 3`, the intent enters dead-letter state (`status='failed'`) and a `CRITICAL` audit event records the intent ID, source and downstream IDs, attempt count, and terminal error.

| Failure | Behaviour |
|---|---|
| Outbox INSERT fails | Root mutation rolls back — invalidation and outbox can never diverge. |
| Theory creation fails | Exponential backoff; after `MaxRetries` → dead-letter + `CRITICAL` audit event. |
| Depth exceeds the limit | Intent suppressed at materialisation; dead-letter + `CRITICAL` audit event. |
| Materializer crashes mid-batch | Restart recovery: `status='processing'` rows older than the 5-minute staleness window reset to `pending` on the next claim. `attempt_count` is **preserved** across recoveries, so a poison pill that gets SIGKILL'd mid-process still accumulates retries and eventually dead-letters. |
| Wake insert fails after materialisation | `wake_scheduled` stays `0`; `ReconcileUnscheduledCascadeWakes` re-books it on the next sweep. The theory is durable; only the wake-booking is recoverable. |

Dedup is structural: `UNIQUE(dead_artifact_id, downstream_artifact_id, invalidation_event_id)` means one root invalidation cannot produce duplicate intents for the same downstream. `markMaterialized` is idempotent — re-running on an already-materialised row yields the same theory, since theory identity is `invalidation_event_id + downstream_artifact_id`.

### D.11 Dependency discovery

Negative cascades combine two edge sources when discovering downstream targets:

1. **Explicit `dependencies` JSON** — theories listing the dead artifact ID.
2. **Typed provenance citations** — `epistemic_provenance` rows created when `source_ids` are passed to `RecordDecision` or `ProposeTheory`.

Only `decision` and `theory` downstreams are eligible (`isEligibleCascadeType`). Lessons and global rules are excluded by design — see the scope table in §4.8.

Positive cascades use path 2 only. `discoverPositiveCascadeTargets` never consults the JSON path.

### D.12 Federation

With `MPM_SHARED_DB` attached, cascade intents are written atomically to both the local and shared `epistemic_cascade_outbox` tables. The local materializer processes the local outbox; the shared outbox is available to cross-agent shared-materializer instances. The `epistemic_provenance` federated read path surfaces citations from both databases.

### D.13 Configuration knobs

| Knob | Default | Notes |
|---|---|---|
| `MaxCascadeDepth` | `3` | Storage-level ceiling on `cascade_depth`. |
| `MaxCascadeWakePerCheck` | `3` | Wake delivery cap per `check_wakes` call. |
| `MaxRetries` | `3` | Retries before dead-letter. |
| `CascadeMaterializerOptions.WakeDelay` | `1s` | Delay before scheduling the cascade wake. `0` disables. |
| `CascadeMaterializerOptions.BatchSize` | `10` | Intents claimed per `MaterializeBatch` call. |
| `CascadeDrainOptions.Budget` | `30s` | Per-tick wall-clock budget for `cascade_drain`. |
| `CascadeDrainOptions.BatchSize` | `10` | Claim size per inner-loop iteration. |
| `HardConfidenceInvalidationThreshold` | `0.3` | Confidence floor for the negative trigger. |
| `HardConfidenceProvenThreshold` | `0.8` | Confidence ceiling for the positive trigger. |
| `PolarityAssumesTrue` | `"assumes_true"` | Storage contract; no trigger surface fires on it. |
| `PolarityAssumesFalse` | `"assumes_false"` | Opt-in polarity for `foundation_proven` / `confidence_ceiling`. |

All are constants in `internal/core/`; the materializer options are also settable via `NewCascadeMaterializer(dm, opts)`.

### D.14 Troubleshooting: "I shredded a root directive but nothing materialised"

1. Is `mpm-scheduler` running? Look for `cascade drain yielded` lines.
2. Is the outbox non-empty?
   ```bash
   sqlite3 src/db/mpm.db "SELECT COUNT(*) FROM epistemic_cascade_outbox WHERE status='pending';"
   ```
3. Is the handler yielding `budget_exhausted` every tick? Check `intents_materialized` per tick and raise `CascadeDrainOptions.Budget` if you need a faster drain after a large blast.
4. Are intents sitting in `status='failed'`? Inspect with `mpm cascade list-dead-letters`.

### D.15 Terminology

| Term | Meaning |
|---|---|
| foundation | The artifact whose epistemic state changed. Stored as `dead_artifact_id` even when the change is positive — the column name reflects the feature's negative-direction origin. |
| foundation invalidation | Negative-direction event: a foundation becomes invalid or disproven. |
| foundation proven | Positive-direction event: a foundation crosses the proven threshold. |
| downstream artifact | The artifact that cited or depended on the foundation and is now subject to re-evaluation. Used interchangeably with *dependent*. |
| cascade intent | One row in `epistemic_cascade_outbox`. `pending → processing → materialized \| failed`. |
| cascade theory | The pending theory materialised from an intent; identified by `cascade=true` in metadata. Also called a *re-evaluation theory*, because the downstream needs conscious re-assessment rather than automatic rewriting. |
| cascade wake | A wake row with `metadata.kind='cascade'` that surfaces the re-evaluation theory to the agent. |
| invalidation event | The causal event ID shared by every intent produced from one trigger invocation. Stable across the chain. |

---

## Appendix E: Capability Lifecycle — Specification

**Cross-references:** §9 (Capabilities — the operator-facing surface), Appendix D (the cascade machinery this subsystem reuses).

§9 describes what a capability is and how an operator bootstraps one. This appendix is the specification: the state machine, the four tables, the forge pipeline, the executor's sandbox contract, the two cascades, and the security model.

A capability is a **stateful artifact**, not an executable blob. Its lifecycle is enforced by a strict state machine in SQLite, and every transition is an auditable row in a dedicated events table. Trust is earned rather than granted: a capability proposes for `sandbox` or `restricted`, and `trusted` is reached only after track record accumulates in the lower domains. Execution is wrapped in `bwrap` per domain, and `source_hash` is verified on every invocation.

The design follows the same philosophy as the epistemic cascade: every state transition is an observable row, every cascade is an idempotent intent in an outbox, every escalation is a wake to a human or agent. **Failure is a state transition, not an exception.** No silent recovery, no magic constants, no unverified execution.

### E.1 The state machine

```
                      operator approval / auto (sandbox only)
                                   │
  ┌───────┐  lint   ┌────────┐ dry-run ┌───────────┐ probation ┌────────┐
  │ draft ├────────▶│ linted ├────────▶│ validated ├──────────▶│ active │
  └───┬───┘         └────┬───┘         └───────────┘           └───┬────┘
      │                  │                                         │
      │ update           │ dependency fracture                     │
      ▼                  ▼                                         │
  ┌───────┐        ┌────────────┐                                  │
  │ draft │        │   needs_   │◀──────────────┐                   │
  │ (rev) │        │  revision  │               │                   │
  └───────┘        └─────┬──────┘               │                   │
      ▲                  │ agent submits fix    │                   │
      └──────────────────┘                      │                   │
                                                │                   │
  ┌──────────┐ 3 fail/60s ┌───────────┐ tolerance breach            │
  │ degraded ├───────────▶│ fractured │                             │
  │          │◀───────────┤           │   ┌─────────────┐           │
  └──────────┘  recovery  └─────┬─────┘   │ rolled_back │◀──────────┘
                                │ operator└──────┬──────┘
                                ▼                ▼ lineage walk
                          ┌─────────┐      ┌──────────┐
                          │ retired │      │ ancestor │
                          └─────────┘      │ revived  │
                                           └──────────┘
```

| State | Description | Callable? | Cascade emitter? |
|---|---|---|---|
| `draft` | Initial state after `propose_skill`; awaiting forge validation | no | no |
| `linted` | Static analysis passed (shellcheck, `py_compile`, ruff) | no | no |
| `validated` | Dry-run in the `bwrap` sandbox passed; ready for the probation gate | no | no |
| `probation` | Receiving invocations to accumulate track record | yes (sandbox) | no |
| `active` | Live version; passed probation; observation window begins | yes (per domain) | yes (on fracture) |
| `degraded` | Failure rate exceeded the soft threshold; still callable | yes (with warning) | no |
| `fractured` | 3 failures in 60s; emits a cascade if `author_theory_id` is set | no | **yes** |
| `needs_revision` | Demoted from `fractured`; the agent can rewrite or abandon | no | no |
| `rolled_back` | A revision failed its observation window; lineage preserved | no | no |
| `retired` | Permanent end-of-life: superseded, abandoned, or operator-killed | no | no |

### E.2 Transition table

| From | To | Trigger | Side effects |
|---|---|---|---|
| `draft` | `linted` | forge lint pass | none |
| `linted` | `validated` | forge dry-run exit 0 in `bwrap` | none |
| `validated` | `probation` | operator approval, or automatic when `requested_domain='sandbox'` | snapshot predecessor → `metadata.baseline_at_proposal` (if a revision); set `A.superseded_by_id = B.id` |
| `probation` | `active` | `success_count >= probation_required_success_count` AND `failure_rate <= probation_max_failure_rate` | `promoted_at = now`; predecessor → `retired` |
| `active` | `degraded` | `failure_rate > soft_threshold` (default `0.20`) | none — still callable |
| `degraded` | `active` | `failure_rate < soft_threshold` for 5 consecutive invocations | none |
| `degraded` | `fractured` | 3 failures in 60s | emit cascade wake; if `author_theory_id` is set, write to `epistemic_cascade_outbox` |
| `active` | `needs_revision` | explicit operator flag | attach the operator note to `metadata.operator_notes` |
| `fractured` | `needs_revision` | automatic on detection | attach `last_failure_stderr` to `metadata.failure_trace` |
| `needs_revision` | `draft` | agent submits a fix (`propose_skill` with `created_from_id`) | old row → `retired`; revision lineage preserved |
| `active` | `rolled_back` | observation-window tolerance breach | full rollback transaction (E.7) including downstream shatter |
| `*` | `retired` | explicit operator action, or superseded by a successful promotion | none |

Any transition not in this table is a forge bug. The validator refuses it, and the storage-layer `CHECK` constraint refuses the state itself.

### E.3 Policy parameters

| Parameter | Default | Description |
|---|---|---|
| `probation_required_success_count` | `5` | Successful invocations needed to exit probation |
| `probation_max_failure_rate` | `0.10` | Failure-rate ceiling during probation |
| `soft_threshold_failure_rate` | `0.20` | Above this, `active` → `degraded` |
| `fracture_window_seconds` | `60` | Time window for the failure cluster |
| `fracture_count_threshold` | `3` | Failures within the window that trigger `fractured` |
| `observation_window_invocations` | `100` | Invocations after promotion during which rollback is possible |
| `observation_window_hours` | `24` | Time bound on the observation window |
| `success_rate_delta_tolerance` | `-0.02` | Minimum acceptable `success_rate` delta vs baseline |
| `latency_ratio_tolerance` | `2.0` | Maximum acceptable `avg_latency_ms` ratio vs baseline |
| `probation_max_hours` | `168` | Probation timeout; on expiry → `needs_revision`, reason `probation_timeout` |
| `invocation_ttl_sandbox_hours` | `24` | GC retention for sandbox-domain invocations |
| `invocation_ttl_restricted_hours` | `72` | GC retention for restricted-domain invocations |
| `invocation_ttl_trusted_hours` | `168` | GC retention for trusted-domain invocations |
| `invocation_ttl_operator_hours` | `0` | GC retention for operator-domain invocations (`0` = indefinite) |

Every parameter is stamped at proposal time into `metadata.policy_snapshot`. Runtime reads the column-stamped values, never live config — so changing a default never silently re-judges a capability that was proposed under the old policy.

### E.4 Schema

Four tables, all using INTEGER Unix-epoch seconds and the standard `created_at` / `updated_at` / `deleted_at` soft-delete pattern.

**`capabilities`** — the artifact itself.

```sql
CREATE TABLE capabilities (
    id              TEXT PRIMARY KEY,                -- ULID
    name            TEXT NOT NULL UNIQUE,            -- slug: ^[a-z][a-z0-9_]{2,63}$
    purpose         TEXT NOT NULL,                   -- 20–500 chars; dedup input
    source_code     TEXT NOT NULL,                   -- ≤64 KB, ≤500 lines
    source_language TEXT NOT NULL DEFAULT 'bash',    -- bash | python | jq
    source_hash     TEXT NOT NULL,                   -- SHA-256 at proposal time

    -- Lifecycle
    state            TEXT NOT NULL DEFAULT 'draft'
                     CHECK (state IN (
                         'draft','linted','validated','probation','active',
                         'degraded','needs_revision','fractured','rolled_back','retired'
                     )),
    execution_domain TEXT NOT NULL DEFAULT 'sandbox'
                     CHECK (execution_domain IN ('sandbox','restricted','trusted','operator')),
    state_changed_at INTEGER NOT NULL,

    -- Lineage (causal-graph participation)
    author_theory_id TEXT,                           -- optional FK → theories(id)
    author_agent     TEXT,
    created_from_id  TEXT,                           -- revision parent
    superseded_by_id TEXT,                           -- set on dedup or shadowing

    -- Empirical metrics
    success_count       INTEGER NOT NULL DEFAULT 0,
    failure_count       INTEGER NOT NULL DEFAULT 0,
    fracture_count      INTEGER NOT NULL DEFAULT 0,  -- distinct from failure_count
    last_invoked_at     INTEGER,
    last_failure_at     INTEGER,
    last_failure_stderr TEXT,                        -- surfaced in needs_revision
    avg_latency_ms      REAL NOT NULL DEFAULT 0,

    -- Probation policy (stamped at proposal; not magic constants)
    probation_required_success_count INTEGER NOT NULL DEFAULT 5,
    probation_max_failure_rate       REAL    NOT NULL DEFAULT 0.10,
    promoted_at                      INTEGER,

    -- Discovery (FTS5 + cosine dedup)
    embedding BLOB,
    tags      TEXT NOT NULL DEFAULT '[]',            -- JSON array

    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    deleted_at INTEGER,
    metadata   TEXT NOT NULL DEFAULT '{}',

    FOREIGN KEY (author_theory_id) REFERENCES theories(id)     ON DELETE SET NULL,
    FOREIGN KEY (created_from_id)  REFERENCES capabilities(id) ON DELETE SET NULL,
    FOREIGN KEY (superseded_by_id) REFERENCES capabilities(id) ON DELETE SET NULL
);
```

The canonical "live tool" lookup — the one the executor runs — is:

```sql
SELECT * FROM capabilities
WHERE name = ? AND state = 'active' AND superseded_by_id IS NULL AND deleted_at IS NULL
LIMIT 1;
```

**`capability_invocations`** — pure execution telemetry. Synthetic events never land here.

```sql
CREATE TABLE capability_invocations (
    id                  TEXT PRIMARY KEY,
    capability_id       TEXT NOT NULL,
    invoked_at          INTEGER NOT NULL,
    exit_code           INTEGER NOT NULL,
    duration_ms         INTEGER NOT NULL,
    stderr              TEXT,           -- truncated; full text in metadata
    invocation_context  TEXT,           -- JSON: caller, sanitized args
    cascade_invalidated BOOLEAN NOT NULL DEFAULT 0,
    FOREIGN KEY (capability_id) REFERENCES capabilities(id) ON DELETE CASCADE
);
```

**`capability_dependencies`** — the junction table whose reverse lookups power every cascade walker.

```sql
CREATE TABLE capability_dependencies (
    capability_id TEXT NOT NULL,
    depends_on_id TEXT NOT NULL,
    added_at      INTEGER NOT NULL,
    PRIMARY KEY (capability_id, depends_on_id),
    FOREIGN KEY (capability_id) REFERENCES capabilities(id) ON DELETE CASCADE,
    FOREIGN KEY (depends_on_id) REFERENCES capabilities(id) ON DELETE CASCADE
);
```

The recursive walker, used by both the fracture cascade and the downstream shatter:

```sql
WITH RECURSIVE downstream AS (
    SELECT capability_id, 0 AS depth FROM capability_dependencies
    WHERE depends_on_id = ?root
    UNION ALL
    SELECT cd.capability_id, d.depth + 1
    FROM capability_dependencies cd
    JOIN downstream d ON cd.depends_on_id = d.capability_id
    WHERE d.depth < ?max_depth
)
SELECT c.id, c.name, c.state, c.execution_domain, d.depth
FROM capabilities c JOIN downstream d ON c.id = d.capability_id
WHERE c.state IN ('active','degraded','probation')
ORDER BY d.depth ASC;
```

`max_depth` defaults to `5`; deeper transitive dependencies surface as operator warnings rather than being auto-shattered.

**`capability_events`** — state transitions and synthetic events, kept strictly separate from invocations so metrics aggregation never has to filter state changes out of telemetry.

```sql
CREATE TABLE capability_events (
    id            TEXT PRIMARY KEY,
    capability_id TEXT NOT NULL,
    event_type    TEXT NOT NULL,
    occurred_at   INTEGER NOT NULL,
    actor         TEXT NOT NULL,   -- 'forge' | 'scheduler' | 'operator:<id>' | 'agent:<id>'
    from_state    TEXT,
    to_state      TEXT,
    reason        TEXT,
    related_id    TEXT,            -- predecessor on rollback; dead dep on shatter
    metadata      TEXT NOT NULL DEFAULT '{}',
    FOREIGN KEY (capability_id) REFERENCES capabilities(id) ON DELETE CASCADE
);
```

| `event_type` | When emitted | Required fields |
|---|---|---|
| `promotion` | state → `active` from probation | `from_state`, `to_state`, `metadata.policy_snapshot` |
| `demotion` | any state regression not from the observation window | `from_state`, `to_state` |
| `fracture` | state → `fractured` | `metadata.failure_cluster`, `metadata.triggering_invocations` |
| `rollback` | observation-window tolerance breach | `related_id=predecessor.id`, `metadata.tolerance_breached` |
| `dependency_shatter` | downstream shatter | `related_id=upstream.id`, `metadata.cascade_depth` |
| `retirement` | state → `retired` | `from_state`, `metadata.reason` |
| `supersede` | shadow flag set during probation | `related_id=candidate.id` |
| `source_hash_mismatch` | runtime tamper detected | `metadata.observed_hash`, `metadata.expected_hash` |
| `operator_approval` | `mpm capability grant-operator` | actor, `metadata.reason` |

### E.5 The forge

The forge turns a `propose_skill` payload into a `linted → validated → probation` capability. Three entry points share one validation sequence wrapped in a single SQLite transaction:

- `mpm skill forge` — proposal intake (operator or agent)
- `mpm skill forge-now <id>` — urgent foreground validation, operator-gated
- `skill_forge_tick` on `mpm-scheduler` — 60s background sweep

**Payload shape:**

```json
{
  "name": "git_status_porcelain",
  "purpose": "Show git working tree status in porcelain v1 format, suitable for parsing",
  "source_code": "git status --porcelain",
  "source_language": "bash",
  "requested_domain": "restricted",
  "tags": ["git", "vcs", "status"],
  "depends_on": ["cap_abc123_git_auth_v1"],
  "author_theory_id": "theo_abc123",
  "expected_io": {
    "args": "none",
    "stdout_shape": "newline-delimited porcelain v1",
    "exit_codes": {"0": "ok", "128": "not a git repo"}
  },
  "metadata": {
    "rationale": "Agent repeatedly needs working tree state before commit",
    "failure_modes": ["not in git repo", "permission denied"]
  }
}
```

| Field | Required | Validation |
|---|---|---|
| `name` | yes | slug `^[a-z][a-z0-9_]{2,63}$`; unique against `state IN ('active','probation','linted','validated')` |
| `purpose` | yes | 20–500 chars. Too short is meaningless; too long is usually hallucination. Also the dedup input. |
| `source_code` | yes | ≤64 KB and ≤500 lines — a structural cap, not a style guide |
| `source_language` | yes | `bash` \| `python` \| `jq`. Each new language means a new validator; extend cautiously. |
| `requested_domain` | yes | `sandbox` \| `restricted` \| `trusted`. **Never `operator`** — agents cannot self-propose it. |
| `tags` | no | FTS5 surface; drives `list_skills` filters |
| `depends_on` | no | every ID must be `state='active'` at proposal time |
| `author_theory_id` | no | epistemic lineage; when set, `fractured` fires the epistemic cascade |
| `replaces_id` | no | bypasses the dedup check for that one ID (E.6); forge sets `created_from_id=replaces_id` |
| `expected_io` | no | contract declaration, compared against actual behaviour at probation |
| `metadata` | no | free-form; survives round-trip |

**The pipeline, in order, atomic** — each step must pass, and failure aborts the transaction:

| # | Step | Validator | On failure |
|---|---|---|---|
| 1 | Schema validation | Go struct tags + manual checks | reject with field-level errors |
| 2 | Name uniqueness | `SELECT 1 FROM capabilities WHERE name=? AND state NOT IN ('retired','rolled_back')` | reject, or accept as a revision if `created_from_id` is given |
| 3 | Source size cap | `len(source_code) <= 65536 AND line_count <= 500` | reject |
| 4 | Scanner pass | `isSensitiveContent` + `isPoisonedCode` patterns (E.9) | reject; mirror to `mirror.jsonl` |
| 5 | Linter pass | `shellcheck -f json` (bash); `python -m py_compile` + `ruff check` (python) | reject with lint errors |
| 6 | Dependency check | every `depends_on` ID exists and is `active` | reject, naming the dead dep |
| 7 | Domain policy | `requested_domain != 'trusted'` for drafts | reject |
| 8 | Dedup check | cosine similarity of the `purpose` embedding against `state IN ('active','probation')`, threshold `0.92`; bypassed for `replaces_id` only | return a `superseded_by` pointer to the existing capability |
| 9 | Dry-run | `bwrap` execution with dummy args; expect `exit_code=0` | reject |
| 10 | Source hash | `SHA-256(source_code)` → `source_hash` | — |
| 11 | Insert | `state='validated'` after a dry-run, or `'linted'` when the dry-run was skipped | — |
| 12 | Audit | `capability_events` row, `event_type='lint_pass'` or `'dry_run_pass'` | — |

Rejections are structured, mirroring the `mirror.jsonl` blocked-content pattern:

```json
{
  "status": "rejected",
  "capability_id": null,
  "reasons": [
    {"step": "scanner", "pattern": "rm_rf_variable", "line": 3, "snippet": "rm -rf $TARGET"},
    {"step": "domain_policy", "message": "draft cannot request domain=trusted"}
  ]
}
```

**Probation mechanics.** Each invocation increments `success_count` or `failure_count`. The forge checks both conditions on every invocation, and when both hold the state moves to `active`, `promoted_at` is stamped, and a `promotion` event is written. If probation criteria fail to materialise within `probation_max_hours`, the capability auto-transitions to `needs_revision` with `reason="probation_timeout"`.

### E.6 Revisions and forks

A revision (`mpm skill update <id>`) creates a **new** row with `created_from_id = parent.id` and re-enters the pipeline from step 1. The original stays `active` until the revision reaches `probation`, at which point `original.superseded_by_id = revision.id` is set as a shadow flag. When the revision reaches `active`, the original is `retired` with `metadata.reason='superseded_by_revision'`.

A fork (`replaces_id`) exists for the case where the agent has *diagnosed* a flaw that hasn't yet surfaced as a fracture. Without the field, the dedup check would permanently block the replacement, because the new capability's purpose necessarily scores above `0.92` against the flawed predecessor. Setting `replaces_id`:

1. bypasses dedup for that one ID — every other capability is still checked;
2. sets `created_from_id = replaces_id` automatically, giving the rollback walker a lineage path back to the predecessor;
3. otherwise flows through the standard pipeline with identical shadow and revive mechanics.

| Field | Agent intent | Database mechanics |
|---|---|---|
| `created_from_id` | Continuous iteration — small improvements and bug fixes on a working concept | New row; lineage walker finds the parent |
| `replaces_id` | Explicit fork — the existing capability is known-broken and the agent walks away from its lineage | New row; dedup bypass for that ID; lineage walker still finds the parent |

The mechanics are identical; the distinction lives in the agent's intent and in the audit log, where `retirement` records `metadata.reason` as `superseded_by_revision` or `superseded_by_fork`.

### E.7 The executor

One Go function turns a `(capability, args, env)` triple into a `(exit_code, stdout, stderr, duration_ms)` result. Every invocation — agent, scheduler, or operator — flows through it, and it enforces seven things in order:

1. the capability is live (`state='active'`, `superseded_by_id IS NULL`);
2. `source_hash` matches the DB row;
3. `execution_domain` matches the wrapper selection;
4. `bwrap` for sandbox and restricted, direct exec for trusted and operator;
5. the timeout from `metadata.max_runtime_ms` (default 30 000);
6. an invocation record is written and capability metrics are updated;
7. the fracture cluster (3-in-60s) is evaluated.

**sandbox** — the default for new proposals:

```
bwrap --ro-bind /usr /usr --ro-bind /lib /lib --ro-bind /bin /bin \
      --ro-bind /etc/resolv.conf /etc/resolv.conf \
      --tmpfs /tmp --tmpfs /home \
      --unshare-net --unshare-pid --new-session --die-with-parent \
      --chdir /tmp -- <script> <args>
```

**restricted** — sandbox plus the project bind mount and any capability-declared paths:

```
bwrap --ro-bind /usr /usr --ro-bind /lib /lib --ro-bind /bin /bin \
      --bind <project_dir> <project_dir> \
      --bind <declared_path_N> <declared_path_N> \
      --tmpfs /tmp --unshare-pid --new-session --die-with-parent \
      --chdir <project_dir> -- <script> <args>
```

Network stays unshared in restricted. The proposal declares `metadata.allowed_paths` listing every writable path; any other write attempt fails inside `bwrap`, and the executor maps that failure to a fracture-eligible error.

**trusted** and **operator** execute directly with `source_hash` still enforced. The operator domain additionally requires `metadata.operator_approved_at` to be non-zero, and the call site must present an operator token enforced at the CLI/MCP layer before `Invoke` is reached.

**`source_hash` verification is mandatory before every invocation, in every domain.** If the live source code doesn't match what the DB recorded at proposal time, the capability fractures immediately, a `source_hash_mismatch` event records observed versus expected, and the operator gets a wake. There is no skip-verification mode.

| Resource | Default | Configurable via |
|---|---|---|
| Wall clock | 30s | `metadata.max_runtime_ms` |
| Memory | 512 MB | `metadata.max_memory_mb` (`bwrap --rlimit-as`) |
| Open FDs | 256 | `metadata.max_fds` (`bwrap --rlimit-nofile`) |
| Output size | 16 MB | hard cap; stdout and stderr truncate beyond it |

A timeout emits `event_type='fracture'` with `metadata.reason='timeout'`. Memory and FD exhaustion behave the same way.

### E.8 The two cascades

Both are symmetric to the epistemic cascade in Appendix D: the upstream event writes an outbox intent, and a materializer drains it.

**Fracture cascade.** When a capability transitions to `fractured`:

1. If `author_theory_id` is set, write an `epistemic_cascade_outbox` row with `dead_artifact_id=<theory>` and `reason='capability_fractured'`. The existing cascade materializer handles it from there.
2. Always walk `capability_dependencies` for downstream capabilities. Each downstream in `state IN ('active','degraded','probation')` transitions to `needs_revision`, gets a `dependency_shatter` event with `related_id=<upstream>`, and — if it has its own `author_theory_id` — its own epistemic outbox row.
3. Emit a notification wake: *"Skill '<name>' fractured. Downstream skills demoted: <list>."*

The whole thing is one transaction: outbox row, state transitions, events, and wake commit together or not at all.

**Rollback cascade.** When an active capability breaches tolerance inside its observation window (`success_rate_delta < -0.02` or `latency_ratio > 2.0`), the substrate walks lineage backward via `created_from_id` to find the closest retired ancestor and revives it. The walk is cycle-safe — a depth cap of 32 plus a path-string revisit guard — and `ORDER BY depth ASC` selects the immediate parent rather than a sibling branch that happened to retire later. For a chain A→B→C where C rolls back, B is the revival target; if B is itself fractured the walk continues to A.

If the revival UPDATE returns `rowcount=0` — the "both broken" case — the transaction rolls back and a second one marks the revision `rolled_back` with `metadata.escalated=true`, writes a `rollback` event with `reason='predecessor_unavailable'`, and schedules a highest-priority operator wake. The `escalated` flag is observable via `mpm skill show <id>` but is deliberately **not** a separate state — the state enum stays clean, and the substrate refuses to silently pick a poison.

### E.9 Security model

Defense in depth. Each layer backstops the previous; none is sufficient alone.

| Layer | Mechanism | Role | Bypassable? |
|---|---|---|---|
| 1 | Regex scanner | Fast-fail heuristic; refuses obvious cases early to save compute | **Yes** — trivially, via string concatenation, indirect expansion, or encoding. Not a security boundary. |
| 2 | Linter | Catches semantic issues regex misses (unquoted vars, injection patterns) | **Yes** — same bypass class as layer 1 |
| 3 | Dry-run in `bwrap` | Catches runtime errors before promotion | Partial — catches crashes, not intent |
| 4 | `bwrap` execution wrapper | **The actual security boundary.** Read-only binds, `--unshare-net`, no writable paths outside declared surfaces | No — structural; the kernel enforces it |
| 5 | `source_hash` verification | Defeats runtime tampering of the source on disk | No — the comparison is deterministic |
| 6 | Domain ladder | Claimed scope versus granted scope; promotion requires track record | No — enforced at promotion time |

**The regex scanner is not the security boundary.** A hallucinated `TARGET="r"; TARGET+="m"; $TARGET -rf /` passes layer 1 (the literal string never appears), passes layer 2 (the linter sees a script building a string at runtime), and reaches layer 4 — where `bwrap` refuses to write outside the bind mounts and the script dies. The system stays safe even if every regex pattern is bypassed. The scanner's job is to refuse obvious cases cheaply; `bwrap`'s job is to make arbitrary damage impossible. Conflating the two is how security reviews go wrong.

The 19-pattern secret scanner that gates every memory write is extended with `isPoisonedCode` patterns for `source_code`:

| Pattern ID | Severity |
|---|---|
| `rm_rf_variable`, `rm_rf_root` | critical |
| `curl_pipe_sh`, `wget_pipe_sh` | critical |
| `reverse_shell_bash`, `reverse_shell_nc` | critical |
| `hardcoded_aws_key`, `hardcoded_private_key` | critical (already covered by the base scanner) |
| `dd_destructive`, `mkfs_unmounted` | critical |
| `absolute_path_write_root` | high |
| `chmod_777` | medium |

Blocked proposals are mirrored to `mirror.jsonl` with the `capability_source_code` tag and never reach the database.

**The domain ladder:**

```
sandbox
  │  50 successful invocations, failure_rate ≤ 0.05, no fractures
  ▼
restricted
  │  500 successful invocations, failure_rate ≤ 0.02, no fractures in 30d
  ▼
trusted
  ▲
  │  NEVER reachable by capability proposal
  │
operator  ◀──── mpm skill elevate (operator-only)
```

| Domain | Network | Filesystem writes |
|---|---|---|
| `sandbox` | none (`--unshare-net`) | none — read-only binds plus tmpfs |
| `restricted` | none | declared paths only |
| `trusted` | host network | full filesystem (operator-trusted) |
| `operator` | host network | full filesystem (operator-trusted) |

A capability that needs network access must reach `trusted` first, and the forge's domain policy makes that structurally enforced rather than merely documented.

### E.10 Command surface

```
mpm skill propose   --payload <json>              # submit a draft
mpm skill show      <id>                          # state, metrics, lineage
mpm skill list      [--state=X] [--domain=Y]      # filterable inventory
mpm skill audit     <id> [--limit=N] [--since=T]  # full lineage diff
mpm skill update    <id> --payload <json>         # propose a revision
mpm skill rollback  <id> [--reason=X]             # explicit operator rollback
mpm skill retire    <id> [--reason=X]             # explicit operator retirement
mpm skill forge-now <id>                          # urgent foreground validation
mpm skill invoke    <id> [args...]                # direct invocation (testing/operator)
mpm skill promote   <id>                          # operator override of the probation gate
mpm skill elevate   <id>                          # operator-only domain elevation
mpm skill gc                                      # invocation-table TTL sweep
```

---

## Appendix F: CLI & Command Architecture

**Cross-references:** §6.1 (execution-profile routing), §8 (the CLI reference itself).

§8 lists the commands. This appendix is the discipline behind them: why the CLI has two personalities, what a command is allowed to contain, and the layering that keeps the human surface from drifting away from the substrate.

The governing idea: **the CLI reflects the cognitive architecture, not the storage architecture.** It is an interface and discoverability surface, not a second implementation. Almost all of it is aliases, routing, help, and thin orchestration over handlers that already exist.

### F.1 The seven principles

These override implementation convenience.

**1. Stable contracts.** MCP tool names are API contracts — `record_decision`, `save_lesson`, `save_skill`, `read_wake_context`, `flush_scratchpad`. They do not get renamed. Compatibility beats aesthetics.

**2. Intent at the CLI.** Humans express intentions; agents integrate against contracts. So the CLI exposes intentions — `mpm remember`, `mpm continue`, `mpm recall`, `mpm why`, `mpm doctor` — and dispatches internally to the same handlers the MCP surface calls.

**3. One engine, two interfaces.** The human interface is small, discoverable, intent-driven, and for daily use. The operator interface is explicit, scriptable, complete, and stable. Both dispatch to one implementation. Business logic is never duplicated between them.

**4. Progressive disclosure.** The number of commands is not the problem; discoverability is. Default help exposes roughly eight primary commands, with everything else behind `mpm help <section>` and `mpm help --all`. Help output is **not** an API — operators who want scriptable discovery use `mpm help --json`. There is deliberately no `--legacy` flat-help mode, because maintaining a mirror of the old shape locks in drift.

**5. Prefer aliases over renames.** A better name is added, never substituted. The old command stays, documented under the operator interface.

**6. Composition discipline.** Human commands compose existing queries; they never reimplement them. `mpm continue` has no queries of its own for working context, recent decisions, or loaded skills — it calls the existing `wake`, `read_scratchpad`, `query_decisions`, and `list_skills` paths. If a contributor starts reimplementing those inside a human-mode command, stop them. Duplicated query logic is how a cognitive substrate rots silently: the CLI and the substrate quietly disagree about what "the same data" means.

**7. Commands are adapters, not dependencies.** The CLI mirrors the MCP-vs-substrate separation:

```
SQLite
   ↓
Stores      ← query types wrapping SQLite. One per major domain table cluster
               (working context, wake context, memories, decisions, skills,
               theories, status). They own ONLY queries; no behaviour.
   ↓
Services    ← behavioural units. Earn their existence by owning behaviour that
               crosses stores or carries rules (validation, expiry,
               orchestration, aggregation).
   ↓
Formatters  ← pure data transformation. Reshape a model into a presentation
               shape (WorkingContext → DashboardSection). Stateless.
   ↓
Encoders    ← serialisation. JSONEncoder, YAMLEncoder. NOT rendering.
   ↓
Renderers   ← output-medium adapters. TerminalRenderer, DashboardRenderer.
               Consume formatters (or models directly) and write to the terminal.
   ↓
Commands    ← tiny adapters (~30 LOC). Compose services; hand off to formatters,
               renderers, encoders. NEVER call another command. NEVER own SQL.
               NEVER own behaviour. NEVER own presentation.
```

### F.2 Services must pay for themselves

A service that merely wraps a store — `TheoryService{repo.ListRecent()}` — is accidental complexity. Delete it and inline the store call at every call site and nothing is lost. That is the test.

Real services own real behaviour:

- **WorkingContextService** — `Load()`, `Validate(state)`, `Expire()`, `Promote()`, `Clear()`. Behaviour spanning persistence, validation, lifecycle, and policy.
- **ContinueService** — `Compose(sectionOwners...)` orchestrates five subsystems into the `continue` dashboard. Composition *is* behaviour.
- **DoctorService** — `Check()` aggregates six-plus telemetry paths into one trust signal. Aggregation *is* behaviour.

Not services — these are stores, and should be named as such: anything of the shape `type FooService struct{}; func (s *FooService) Get() { return s.repo.Get() }`.

> **Commands do not compose commands. Commands compose services.**

### F.3 Two anti-patterns this forecloses

**The Unix trap.** `exec.Command("mpm", "work", "show")` and parsing stdout *feels* clean, because from the outside every CLI command is a program. Inside Go it is not: you end up negotiating stdout, exit codes, JSON-versus-text modes, recursive CLI invocation, and duplicated formatting paths. You script yourself. Git does not implement `git status` by shelling out to `git diff` and parsing output; both call the same plumbing.

**Model/rendering coupling.** A direct `work.Render()` call looks like the fix for the above, but it welds the model to one presentation. The moment `mpm work show --json` lands, or someone wants syntax highlighting in `work show` and compact Markdown in the `continue` dashboard, model and rendering have to be untangled with no clean migration path. The presentation layer is not the model.

Formatters, encoders, and renderers are three different concerns. A formatter reshapes for a presentation context; an encoder serialises to a machine-readable form; a renderer writes a presentation-shaped thing to a terminal. **JSON is serialisation, not rendering.**

```
mpm work show                  →  workingCtxSvc.Load()
                                  workingCtxFormatter.Format(model)   → MarkdownModel
                                  terminalRenderer.Render(markdownModel)

mpm work show --json           →  workingCtxSvc.Load()
                                  jsonEncoder.Encode(model)

mpm continue                   →  [services per section]
                                  [formatters reshaping for dashboard sections]
                                  dashboardRenderer.Render(sections...)
```

The command never sees the model raw. The service never sees a renderer. The renderer never sees a store.

### F.4 Help taxonomy

Default `mpm help` groups by cognitive function rather than by subsystem:

```
MPM

Daily              Knowledge          Working Context    Maintenance
-----              ---------          ---------------    -----------
continue           memory             work               backup
remember           lesson                                restore
recall             skill                                 review
doctor             decision
why                theory

Need more?  mpm help knowledge · mpm help work · mpm help --all
```

Dozens of commands at first contact is the failure mode this avoids.

### F.5 Non-goals

The CLI surface explicitly does not: rename MCP tools, redesign storage or the SQLite schema, change routing semantics, introduce workflow automation or planning behaviour, recommend actions, remove compatibility aliases, or maintain a flat-help compatibility mode.

---

## Community & Security

* **[Security Policy](SECURITY.md)** — how to report a vulnerability privately, what to expect back, supported versions, and the credential-handling rules specific to MPM.
* **[Contributing Guide](CONTRIBUTING.md)** — architecture invariants (Projection Test, scanner chokepoint, single-connection invariant, foreign-key posture), testing gates, schema discipline, and PR expectations.

This is an alpha release (`mpm-alpha`). APIs, CLI surfaces, on-disk formats, and schema may change without notice. Pin a commit SHA if you need a specific shape to stay that way.

## License

**License:** GNU Affero General Public License v3.0 (AGPL-3.0).
MPM is free software and may be used commercially. See [LICENSE](../LICENSE) for the complete terms.
