# MPM Agent Protocol — Host-Independent Canonical Reference

> **Status:** canonical. This document is the **single source of truth** for
> the MPM behavioral contract. The OpenCode and Claude Code adapters (the
> `AGENTS.md` / `CLAUDE.md` managed blocks, rendered from
> [`MPM_AGENT_INTEGRATION_SNIPPETS.md`](./MPM_AGENT_INTEGRATION_SNIPPETS.md))
> are **derived** from this file and MUST NOT diverge from it on the
> principles below.
>
> **OpenCode and Claude Code are the supported hosts in this release.** The
> Pi, Hermes and OpenClaw adapters were retired on 2026-10-27 and their
> directories are gone. The principles in this file are host-independent and
> remain the correct contract for any host that speaks MPM's machine
> interface, but MPM ships and supports no adapter for those hosts.
>
> **Do not duplicate large blocks of text in host adapters.** Reference
> this canonical file by path or by link, or copy a clearly-marked
> `<BEGIN/END MPM-CANONICAL-BLOCK>` excerpt. Host-specific bindings
> (recovery commands, MCP runtime quirks, names) live in the host adapter,
> not here.
>
> **Render contract:** the host-rendered instruction text that agents
> actually read is generated from
> [`MPM_AGENT_INTEGRATION_SNIPPETS.md`](./MPM_AGENT_INTEGRATION_SNIPPETS.md),
> not hand-edited per host. That snippets file is the **canonical source
> for the exact wording** placed into each host's managed section; this
> protocol file is the **principles** that wording conveys. The file-based
> adapter snippets (one per supported host) are derived by
> [`scripts/render_managed_blocks.py`](./scripts/render_managed_blocks.py),
> which substitutes each host's tool prefix and inserts the host-specific
> notes. Drift detection tests in
> [`tests/test_render_managed_blocks.py`](./tests/test_render_managed_blocks.py)
> verify byte-for-byte parity between the checked-in snippets and the
> rendered output. When you change a behavioural principle here, also
> update the canonical block in the snippets file and re-run the render
> script — the drift test will fail otherwise.
>
> **Layering (contract 4.0.0, 2026-10-28).** The managed block carries the
> *operational core* — the behaviour matrix, the persistence trigger, the
> uncertainty rule, the handoff contract, the wake/recovery path — because
> those must apply without the agent reading anything else. This protocol
> carries the *full contract*, and its
> [behavioural commitments](#the-behavioural-commitments) section states
> all twelve of them in one place. The always-on block is small because it
> is paid for on every turn; the commitments are here because a contract
> that only lives in the always-on block has nowhere to elaborate.

---

## 1. SESSION START — Wake

At the beginning of a new agent session, **before any substantive work**:

- Read the MPM wake context — the bounded orientation surface
  (active mode and persona, typed orientation, active directive headlines,
  recent topics, memories, milestones, last handoff, overdue wakes,
  available-skills inventory, any per-read failures in `read_failures`, and
  the additive `contextual_focus` projection — §1.1). The full field list
  lives on the `WakeContextData` struct in `internal/core/wake_context.go`.
- The injected/system-prompt wake block carries the active directive set in
  headline form with an instruction to fetch full text
  (`mpm_context` action `read_directives`). Headlines are discovery, not full
  instruction text: at bootstrap, before substantive work, read the active
  directives in full. Avoid a redundant read when the full current directive
  text was already delivered this session. The block also carries an explicit
  `read_failures` report whenever any wake-context read failed, and an
  explicit `REFUSED` (or `FAILED`) orientation status with its reason when
  orientation did not resolve. If the injected block lacks any of those
  elements, use the explicit `read_wake_context` fallback and state plainly
  that native orientation could not be confirmed.
- The wake payload already includes inherited working awareness —
  `contextual_candidates` / `_selection` / `_materialization` are
  **diagnostic** surfaces for inspecting the routing pipeline; the
  integrated result is in `contextual_focus`. Do not chain them at
  session start.
- When the wake payload points you at a specific artifact, follow
  the pointer with the appropriate domain tool (`mpm_decisions
  show`, `mpm_lessons search`, `mpm_memory show`, `mpm_work show`,
  `mpm_resolve`, or whatever the artifact class warrants). Bulk
  listing every substrate category at session start is not the
  contract.
- Acknowledge local substrate state (e.g. daemon uptime) when
  relevant.

**Why this matters:** Skipping wake means arriving amnesic and forcing
the user to re-explain context already on file. The wake protocol is
**how future-me starts**.

### 1.1 `contextual_focus` — Inherited working awareness

`contextual_focus` is the integrated delivery surface of the routing
pipeline (Stage 2D discovery → 2E.1 selection → 2E.2 materialization →
2E.3 packaging). Per-item fields (envelope / "why surfaced" /
"what to know" / supplementary) are declared on `WakeContextData` in
`internal/core/wake_context.go`; this section pins the interpretation
contract, not the schema.

Interpret `contextual_focus` as:

- **Bounded inherited working awareness**, not unquestionable truth.
  Selection routes awareness; it does not replace reasoning or
  evidence. Evaluate the item against current task state and
  authoritative substrate rows before treating it as load-bearing.
- A **durable pointer to investigate**, not a self-contained claim.
  When `detail` is sufficient, proceed. When it is not, follow the
  `pointer` / `artifact_id` with the appropriate domain tool.
- **Preserved through graceful degradation.** Per-item status
  (`materialized`, `pointer_only`, `missing`, `unsupported`,
  `error`) describes whether bounded authoritative detail was
  available — never whether the item mattered. A `missing` item
  still carries the pointer and `why_now` so the agent can decide
  whether to investigate deliberately. Do not discard items because
  detail was unavailable.
- **Preserved across work surface area.** Items include direct
  obligations (open work, overdue wakes), continuity (recent handoff,
  same-session activity), epistemic state (decisions, theories,
  lessons), and supporting context. The selection order is preserved
  exactly; do not re-rank or re-order.

When `contextual_focus.status == "degraded"`, the projection
pipeline itself failed. Continue using the legacy wake context
(mode/persona/recent topics/recent memories/recent milestones/last
handoff/open work/etc.); investigate MPM health only if the missing
focus materially blocks work. Do NOT automatically invoke all three
diagnostic `contextual_*` actions on a degraded focus — that would
create an expensive failure cascade.

When `contextual_focus.status == "available"` but the items array is
empty, no item met the selection bar. That is not an error; continue
from the legacy wake context and current task.

### 1.2 The three `contextual_*` actions are diagnostic

`mpm_context contextual_candidates`, `mpm_context contextual_selection`,
and `mpm_context contextual_materialization` exist for diagnostic
inspection of the routing pipeline. They are NOT part of the normal
session-start workflow; their integrated result is in
`contextual_focus`.

Use them when:

- Debugging a routing decision ("why did this candidate surface?" /
  "why did this candidate get selected?" / "what would this selection
  materialize to?").
- Writing tests or operator diagnostics that need to inspect the
  pipeline directly.
- Validating a substrate schema change against the canonical policy.

Do not call them to compensate for a degraded or empty focus. Do
not call them to "see what MPM thinks" at session start — that is
what `contextual_focus` is for.

### 1.3 Handoff in the wake payload

`read_wake_context` may mark the current unread handoff read
according to existing lifecycle semantics. On a **successful response**,
the returned context is built from pre-consumption state, so the
receiving agent still receives the handoff (in `last_handoff` and as a
focus item where selection chooses it) **before** the consumption
mutation happens.

**Transport ambiguity — do not read this as exactly-once delivery.** If
the response is lost, times out or is malformed **after** the substrate
has consumed the handoff, the plugin never receives the prose. A later
retry within the bounded attempt budget may succeed with a snapshot that
no longer contains the dedicated `**Previous Session Handoff**` block.
The durable handoff row still exists and is recoverable with the existing
`mpm_handoff` `read`/`list` operations. Contextual focus may still
reference it, but that is not guaranteed delivery of the original block.
No new handoff lifecycle state, delivery acknowledgement or automatic
restoration exists; ordinary repeated delivery does not repeat retrieval.

Do not call `mpm_handoff` separately before `read_wake_context` —
the wake delivery path already includes handoff continuity.
Do not manually call `contextual_materialization` to preserve handoff
visibility — the focus is already part of the wake payload.

Explicit handoff tools (`mpm_handoff` action `write` / `read`)
remain available for deliberate investigation, archival, or
post-session creation.

### 1.4 Agent orientation in the wake payload

The full wake payload carries a typed `orientation` field: the logical
agent's project, its project-scoped mailbox address, the outstanding
correspondence count and the exact retrieval parameters for it. The
status distinguishes **missing context** (no launch context was
supplied), a **successful resolution**, a **typed refusal** (unknown
agent, ambiguous project, withdrawn project, conflicting configuration,
stale session binding, and the invalid-input variants), an **operational
failure**, and a **budget-induced omission**.

**Orientation is correspondence orientation, not permission.** Resolving
an orientation grants no assignment, no lease, no claim, no attempt, no
merge and no execution. It tells you where your mail is; it does not
authorise you to act.

The compact projection does not carry orientation. If the full payload
reports `budget_omitted`, the orientation is recoverable at any time
through `mpm orientation resolve` (or the read-only `mpm_orientation`
tool) — you never need a stale copy of it.

An orientation is **never inferred** from your prompt, your model, your
provider, your credentials, recent correspondence, recent assignments,
your working directory, your git remote, or a host lifecycle project
id. Those are different identity domains, and none of them may select
a project. The launch context is explicit — `MPM_AGENT_ID`,
`MPM_AGENT_PROJECT`, `MPM_AGENT_ADDRESS`, or the `agent_id` parameter
of the resolver — and it is **process-level**: a server that serves
several clients describes its process, not the connected client. If
your identity is per client, pass it explicitly.

If the orientation is missing or refused, say so and ask. Do not guess a
project, and do not treat a refused orientation as an empty mailbox.

#### 1.4.1 The simple opt-in workflow (operator's choice)

The operator has chosen the simple **opt-in** workflow. **No environment
variables are required for it.** The agent name is supplied explicitly in
the conversation at session start.

When the operator says **"You are Charlie"** (or otherwise explicitly
identifies a logical agent), call the resolver with that operator-supplied
label. The always-on managed block carries this workflow in compact form
for every host, including the CLI fallbacks used where the host's tool
surface lacks `mpm_orientation` or `mpm_pigeonhole`; this section is the
full contract behind it.

```
mpm_orientation  action=resolve  agent_id=Charlie  project_dir=.
```

or, through the CLI:

```
mpm orientation resolve --agent Charlie --project-dir . --json
```

The resolver matches an exact registered label first. When no exact label
exists, it accepts a unique case-insensitive registered label and returns
that canonical registered `agent_id` (normal capitalisation — e.g. `Charlie`
for registered `charlie` — works safely). Multiple case-distinct matches
refuse `ambiguous_agent` rather than merging or guessing; unknown labels
refuse `unknown_agent`; unbound workspaces fail closed. Labels are never
trimmed or silently rewritten.

The registered workspace is resolved through the operator-registered
project binding (`mpm assignment bind-project`); the working directory is
never an identity source. An unregistered directory is refused with the
typed `unbound_workspace` status, not resolved from the path, git remote
or the legacy current-orientation fallback.

Retain the successfully resolved project and pigeonhole orientation for
the **current session**. When the operator later asks you to **"Check"**,
use the exact retrieval parameters the resolver returned — do not
reconstruct a project id or an address from memory, from the conversation
or from a guess. The authoritative outstanding-inbox path is
`mpm pigeonhole check --project <resolved-project-id> --address
<resolved-address> --limit 100 --json`; follow each returned `next_cursor`
with the same command until `truncated` is false, then read each new message
with `mpm pigeonhole read --id <msg-id> --address <resolved-address> --json`.
Read is not completion and never implies acknowledgement: acknowledge with
`mpm pigeonhole ack --id <msg-id> --address <resolved-address> --json` only
after appropriate disposition under ICP-001, never to clear a backlog for its
own sake. At bootstrap, before substantive work, read the active directives
in full with `mpm_context` action `read_directives` (CLI: `mpm call
mpm_context --payload '{"action":"read_directives"}'`); headlines are
discovery, not full instruction text, and a redundant read is skipped only
when the full current text was already delivered this session.

If the resolution refuses or is ambiguous, report the typed outcome and
ask for the clarification you need. Do **not** automatically configure or
revoke an orientation: those are deliberate operator actions, never a
consequence of a session-start instruction. Do not infer identity from
unrelated conversation — a remark about another agent, a model name, an
assignment or a previous task is not an identity claim.

**Explicitly supplied operator context is not automatic identity
inference by the substrate.** "You are Charlie" is an operator statement
that the agent passes to the resolver as an explicit `agent_id`; the
substrate does not infer an identity from the sentence, the conversation,
the model, the provider or the credentials. It only reads the configured
relation for the label it was given. Do not describe this workflow as
framework session binding or as automatic identity inference.

### 1.5 Correspondence lifecycle and delegated authority

`mpm pigeonhole read` records first-read attribution; it is not completion,
acceptance or acknowledgement. `mpm pigeonhole ack` confirms receipt only and
is not assignment acceptance. Acknowledge a message according to the ICP-001
lifecycle after appropriate disposition — never infer completion from a read
flag, and never clear a backlog for its own sake.

An outstanding valid commission within established operator-delegated
authority is actionable without a redundant routine approval. A wake or
message alone grants no authority: if authority is missing, conflicting or
exceeded, or a material blocker exists, stop and report it rather than
acting.

---

## 2. DURING WORK — Persist meaningful state

Persist to MPM **during** the session, not only at the end. Use MPM as the
storage layer for any durable knowledge that a future session would
otherwise have to re-derive:

- Important facts discovered
- Decisions (with the reasoning, not just the verdict)
- Discoveries, surprises, novel findings
- Lessons (what worked, what didn't, what to avoid)
- Significant work state (in-progress items, blockers)
- Useful conclusions the agent reached
- Reference material future sessions would otherwise need to reconstruct

**Heuristic:** if losing this on session-end would force the agent to
rediscover it next time, **persist now** via the host's MPM interface.

Use the host's native MPM integration where available (MCP, plugin, etc.).
Fall back to the documented `mpm call <tool> --payload '{...}'` CLI path
when native integration is unavailable. Do not invent new commands or
bypass the substrate.

### 2.1 A lesson is proposed, not asserted

A **lesson** is trusted on arrival: the lesson surface has no pending
state, so a lesson row is immediately inside the trusted retrieval set —
the FTS index, lesson search, lesson list, and the wake context. An
agent therefore cannot write one, and the substrate refuses the attempt
at the execution point. No payload field changes that.

To record a lesson, an agent **proposes** it:

```text
mpm_lessons(action="propose", params={"fact": "...", "type": "warning"})
```

The proposal is pending operator review. It is **not** a lesson yet: it
does not appear in lesson search, lesson list, or the wake context, and
it must not be presented to a later session as established knowledge. An
operator accepts it with `mpm lesson promote <id>` (or declines it with
`mpm lesson reject <id>`).

**Capture is not trust.** The agent still records what it learned; the
operator decides whether it becomes knowledge. A proposal that is
never promoted is not a loss — the record is kept, and it can be
reviewed later.

**The compaction drain follows the same rule.** `mpm_system action=compact`
synthesizes a lesson from raw memories — and those memories are the
agent's own writing. The drain therefore records a **pending proposal**,
not a trusted lesson; `lessons_created` in its envelope is always 0 and
`proposals_created`/`proposal_ids` carry the result. An operator promotes
a derived lesson exactly like any other proposal. The agent should expect
its compaction output to need review, and should not present a proposal as
established knowledge.

If the agent needs a fact to be *available now* rather than *trusted*,
write a **memory** (`mpm_memory` action `save`), which carries its own
confidence and review lifecycle.

---

## 3. SKILL DISCOVERY

When the task appears likely to benefit from a previously learned
procedure or workflow, query MPM's proactive skill discovery surface
**before reinventing an established procedure**.

The wake payload already includes a bounded catalogue of available
skills (top 20 by weight, each with `name`, `version`, and a
`when_to_use` hint). Use that as the inventory.

When the current task context suggests a specialized procedure, invoke
the discovery surface explicitly:

```bash
mpm call mpm_context --payload '{"action":"proactive_recall_hint","params":{"conversation_text":"<recent task summary>"}}'
```

The surface returns a list of skill hints. For each hint, read the
skill with `mpm call mpm_skills --payload '{"action":"read","params":{"name":"<skill-name>"}}'`
and follow its procedure.

**What `when_to_use` means.** The field is a case-insensitive keyword
taxonomy; the discovery surface matches keywords from your conversation
text against it. It is not semantic understanding — write `when_to_use`
to enumerate the contexts where a human would say "this looks like
the kind of thing I've handled before." A skill with no `when_to_use`
hint can still be invoked explicitly via `mpm_skills read`.

**Catalog fallback.** Discovery is proactive; the full catalog is
reactive — `mpm_skills(action="list", scope="all")` for inventory or
when the skill name is already known.

**No per-turn auto-scan.** Discovery is **context-triggered**, not
mechanically repeated. Each call costs context; only invoke when the
task context suggests a remembered procedure would apply. The
`<available_skills>` field in the wake payload is the same inventory;
discovery adds a context-driven filter, it does not invent new
skills.

### 3.1 SKILL FORMATION

The Skill Workshop is the structured workflow for turning a repeated,
non-obvious experience into a durable, reusable skill. The workshop
extends `mpm__mpm_skills` with a single `workshop` action; the
underlying persistence and validation architecture is unchanged.

**When to invoke the workshop** — four trigger categories:

1. Repeated manual procedure (you've executed the same steps ≥ 3 times across sessions)
2. Non-obvious debugging sequence (the resolution path is not documented anywhere)
3. Successful recovery pattern (you fixed a failure that would recur)
4. Recurring operational process (setup, integration, or maintenance that recurs)

**When NOT to invoke:**

- Trivial commands or one-line fixes
- One-off events or single observations
- Procedures already covered by an existing skill (use proactive discovery first)
- Facts or preferences (use `mpm memory save` instead)

**Decision model.** The workshop scores the candidate on four
0–5 axes plus a `boundary` (procedure | judgment | knowledge); the
total is 0–20. The validator in `internal/core/skill_workshop.go`
enforces the same shape, so what the protocol states here must
match what the code accepts:

- **Reusability 0–5** — how broadly the procedure applies across
  future sessions
- **Non-obviousness 0–5** — how non-obvious the steps are (a
  documented procedure scores low; an undocumented debugging
  sequence scores high)
- **Stability 0–5** — how stable the procedure is over time
- **Leverage 0–5** — how much it accelerates future work
- **Boundary** — `procedure` | `judgment` | `knowledge`

The publication gate is **total ≥ 6 AND boundary = `procedure`**;
anything else returns as `candidate` or `rejected`. The full
proposal payload (name, version, domain, description, `when_to_use`,
steps, constraints, evidence) is the workshop's response under
`validation.status == "passed_with_warnings"` or `"failed"` — pass
it back verbatim to `mpm_skills(action="save", params=<save_payload>)`
to publish a candidate. The exact field-by-field template lives in
the workshop's runtime contract (`mpm__mpm_skills` action `workshop`
description); this protocol only fixes the gating rule and the axis
shape the validator enforces.

**The 3 outcomes:**

- `published` — live and surfaced in `<available_skills>`. Read via `mpm_skills read`.
- `candidate` — proposal generated, not published. Inspect `decision_model`,
  `duplicate_check`, `validation`, `proposal`. Accept by dispatching the
  `save_payload` back via `mpm_skills(action="save", ...)`.
- `rejected` — not skill-worthy. Optionally save a memory, or propose a lesson.

**Prefer refinement over creation.** When `duplicate_check.close_matches`
is non-empty (combined score > 0.6), dispatch `mode: "refine"` with the
matching skill name and supply `change_type` (`correction`/`extension`/
`restructuring`/`purpose_change`) so the workshop derives the version
bump. Do not choose the version directly.

---

## 4. SESSION END — Handoff

Before genuine session closure, write a useful handoff to MPM capturing:

- What was done
- Important decisions (with reasoning)
- Unresolved work / open questions
- Relevant artifact/tool pointers
- Next recommended action
- Anything future-me would otherwise have to rediscover

**Wake is how future-me starts.** **Handoff is how future-me receives the
previous session.** They are the same loop, closed from both sides.

Do **not** write a handoff on every conversational acknowledgement
(`ok`, `thanks`, `ty`, `ack`). Avoid flooding the handoff table — write a
handoff when substantial work has occurred since the last one, or when a
session-closing trigger fires.

**Session-closing triggers** (write handoff before responding):

- User signals completion: `done`, `wrap up`, `ship it`, `next`
- User opens a new session to clear context
- User goes silent after a substantial exchange

**Mid-session acknowledgements** are not session-closing — they are
conversational acks within an ongoing exchange.

### 4.1 Work tracking is distinct from session closure

The current protocol keeps three lifecycle surfaces split. They are **not
the same event** and an installer/agent that collapses them is a contract
violation:

```text
session ended
    !=
work completed
    !=
work verified
```

- **Session closure** ends the conversational loop. It emits a handoff
  via `mpm_context` action `write_handoff` on the default compact MCP
  surface (the surface exposed by `mpm-mcp`; see
  `cmd/mpm-mcp/tools.go`, and `internal/core/tools/compact_surface_filter_test.go`
  for the three-tool pin — the older `cmd/mpm-mcp/tools.go` reference
  is gone from the tree). On the OpenCode plugin, `mpm_handoff` is a
  native tool. On the substrate, the same record is reached as
  `mpm_handoff` (action `write`) via the `mpm call mpm_handoff` CLI
  escape hatch — note that `mpm call mpm_context` does **not** accept
  `write_handoff`, because the CLI enforces the registered action enum.
  A handoff is **observation**, not a claim of completion.
- **Work completion** is an explicit agent action via `mpm_work` (action
  `complete`) for a specific `work_id`. The agent decides when work is
  done — the host runtime terminating the session does **not** decide
  for it.
- **Work verification** is a separate event (evidence accumulation +
  `mpm_work` action `resolve_contradiction`); it follows completion, not
  session end.

When work spans sessions, the agent must:

1. Create the work item via `mpm_work` (action `create`).
2. Update it via `mpm_work` (action `update`, `note`) during the session.
3. Mark it complete only when the agent decides it is done
   (`mpm_work` action `complete` with `work_id`).
4. Write the handoff separately via `mpm_context` action `write_handoff`
   on the compact MCP surface, or `mpm call mpm_handoff --payload '{"action":"write",...}'`
   via the substrate CLI.

**Do not** tell the agent that a closing session has completed any work.
**Do not** infer `mpm_work` completion from `session_end` hooks. Host
adapters MUST NOT auto-emit work completion on session termination.

The session boundary is conversational. The work boundary is
epistemic. The two boundaries are independent.

---

## 5. MPM AS SOURCE OF TRUTH

MPM is the **source of truth for cross-session continuity**. Durable state
should live in MPM rather than only in transient conversation context.

This does not mean MPM replaces the model's working context — it means
anything that should survive across sessions is in MPM.

Provenance (who/when/which-framework produced an artifact) is **observational,
not authoritative**. Artifact correctness must remain independent of
provenance availability; a missing or incorrect provenance row must never
block or poison a write.

---

## 6. RECOVERY / FALLBACK

If the preferred MPM integration becomes unavailable mid-session, fall
back to the **documented CLI path**:

```bash
mpm call <tool> --payload '{"action":"<op>","params":{...}}'
# or via heredoc:
mpm call <tool> --payload-file /tmp/payload.json
```

`mpm call` is the canonical escape hatch across all hosts. It speaks the
exact same shape as the host-native MCP tools and writes to the same
artifact_provenance rows — the registry, the handlers, and the
provenance mechanism are shared. What differs by transport is the
actor attribution: a write made through the CLI is recorded as the CLI
actor, not the host's agent.

**Capability discovery travels the same path.** A shell-only agent — no
host-native tool surface, or one whose MCP transport is the thing that
broke — does not need a hard-coded tool list to find out what MPM
offers:

```bash
mpm call mpm_help --payload '{"action":"list"}'
mpm call mpm_help --payload '{"action":"show","params":{"tool":"mpm_memory"}}'
```

The CLI and the native MCP surface serve the same catalogue, so an
agent discovers the same tools and the same discovery payloads whichever
transport it uses. Discovery is read-only: it does not create, open or
mutate a database.

`action=show` returns the tool's full description **and** its
registered JSON input schema under `input_schema` — the action
vocabulary, the required fields and the nested `params` properties, as
a JSON object rather than a string. Read the schema before you call an
unfamiliar operation: a description says what a tool is for, while the
schema documents the contract's actions and fields. The schema is
discovery, not runtime enforcement: handlers validate payloads and
remain authoritative at call time.

`input_schema` is the tool's **registered** schema — the CLI and
substrate vocabulary for this path. It is not a claim that
every tool's registered schema is the schema its native compact MCP
wrapper publishes: those wrappers publish simplified schemas of their
own, and a compact wrapper may accept transport-specific actions the
registered schema does not list. `mpm_context` is the concrete case —
its compact wrapper accepts `write_handoff` and `read_handoff`, which
the registered `mpm_context` action enum does not contain. When you
need one of those actions, use the surface that advertises them.

Do not abandon persistence when the preferred integration breaks — use
the fallback until the host recovers.

**Discovery scope and pointers.** The OpenCode adapter's native `search`
indexes only its 17 registered tools. Orientation, correspondence, work,
pointer resolution, blobs and assignment are deliberately **not** native
tools; discover them with `mpm_help` `action=list`, then `action=show`
with `tool`, through `mpm call`, and invoke them through the same CLI
fallback. The managed block names the corresponding commands. This is an
intentional surface difference, not an omission to repair by expanding the
native surface.

Wake and diagnostic payloads emit `mpm://` URIs. Resolve `memory`, `work`,
`lesson`, `theory` and `blob` pointers with `mpm_resolve` through
`mpm call` (it is not a native adapter tool). `decision` pointers are read
with `mpm_decisions` action `show`; `handoff` pointers with `mpm_handoff`
action `read` and the `handoff_id` from the URI. A pointer is an
identifier, not a claim: the resolved record may be stale — see §8.

**Host-specific recovery details** (e.g., gateway-restart commands,
MCP-bundle disposal recovery, runtime-quirk workarounds for a specific
framework's tool runtime) belong in the host adapter's own documentation,
**not** in this canonical protocol.

---

## 7. ARTIFACT DISCOVERY & INTERPRETATION

MPM holds several kinds of durable knowledge. They are not interchangeable.
The agent must interpret each artifact according to its type, not as a
generic "memory item." Treating a theory as a fact, or a decision as an
immutable truth, or a reference as current authority — silently
corrupts downstream work.

### 7.1 Interpretation contract

| Artifact   | When to look                                              | How to interpret                                                                                                       |
| ---------- | --------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------- |
| memory     | prior knowledge / observation relevant to current task    | durable observed information. Trust the content; reinforcement and weight signal reliability but do not auto-promote it to other artifact types. |
| decision   | before making or revisiting a choice                      | prior rationale, **not** immutable truth. A decision may be superseded (`metadata.superseded_by`) or invalidated. Always check before re-deciding. |
| theory     | investigating uncertain / unexplained behavior            | **hypothesis, not fact.** Status is `pending → proven` / `pending → disproven`. Pending theories are unresolved beliefs; do not act on them as established truth. |
| lesson     | recurring failure / success / setup pattern               | learned constraint. Type is `warning | practice | insight`. Lessons are experience-derived; respect them, but they may be stale. |
| skill      | repeatable non-obvious workflow                           | reusable procedure. Skills are *approved for reuse*; their `when_to_use` is the trigger taxonomy. A stale skill is still actionable. |
| reference  | domain-specific investigation (API doc, framework manual, spec, vendor doc) | consultable external/imported material. **Verify freshness before relying** — see §8. Reference ≠ current authority. |
| topic      | need broader retrieval across artifacts                   | organizational / retrieval context. Topics group memories, decisions, theories, lessons, skills, and references. Use topics to widen a query without knowing IDs. |
| work       | task continuity                                            | current lifecycle state (`open / done / cancelled`) plus verification (`unverified / verified / partial / contradicted`). Work is *state*, not knowledge. |
| handoff    | session transition                                        | previous session's continuation state. Wake reads `last_handoff`; handoff writes are how the next session starts oriented. |

### 7.2 Discovery triggers (when to look)

Discovery is **context-triggered**, not mechanically repeated. Each call
costs context; only invoke when the task context suggests the artifact
class is relevant.

| Signal in task context                              | Probe first                                                  |
| --------------------------------------------------- | ------------------------------------------------------------ |
| "We've done this before" / "Is there a skill for..." | `proactive_recall_hint` (skills surface with `when_to_use` matching) |
| "What did we decide about X?" / "Before I decide..." | `mpm_memory query` with `collection=decisions`              |
| "Why does X behave this way?" / "We suspect..."     | `mpm_memory query` with `collection=theories`               |
| "We keep hitting this same error"                   | `mpm_lessons search` (tag filter if known)                  |
| "I need to check the WordPress / vendor / API doc"  | `mpm_references list` (then `read`/`search` for the relevant doc) |
| "What work is outstanding / what did I just ship"   | `mpm_work` list with `status=open` (or `done`)              |
| "Where did we leave off last session?"              | `read_wake_context` (handoff is already in the payload)     |

**Do not invoke all of these every turn.** That is a discovery storm.
Probe the one or two artifact classes the task signal points at, then
inspect the bounded result before retrieving full content.

### 7.3 Discovery is not authority

Finding something relevant does not make it true, current, or safe to
execute. The interpretation column above is the contract; the
probing rules are convenience. If a decision is superseded, follow the
supersede pointer — do not re-decide. If a theory is pending, treat it
as a hypothesis — do not act on it. If a reference is stale or
version-bound, verify against current authority before relying on it.

---

## 8. REFERENCE FRESHNESS CONTRACT

References are external or imported material (PDFs, specs, whitepapers,
vendor docs, framework manuals). They are not skill procedures — they
are material to **consult**, not commands to execute.

A reference can be relevant without being current. The system must make
that distinction visible before an agent turns an old document into a
new mistake.

### 8.1 The five freshness states

| State             | Meaning                                                                  | Safe to act on as authority? |
| ----------------- | ------------------------------------------------------------------------ | ---------------------------- |
| `current`         | Recently re-ingested or explicitly tagged verified / current              | yes — within scope of what the reference says |
| `stale`           | Last ingested more than `FreshnessAgeThreshold` (default 90 days) ago with no override signal | no — verify against current authority first |
| `version-bound`   | Tag or import_reason identifies a specific upstream version (e.g. `WordPress 6.7`, `v6.7`, `version-bound:WordPress 6.7`) | only for that recorded version |
| `historical`      | Explicitly tagged or import_reason indicates past-state / as-of material | no — useful for context, not current authority |
| `unknown`         | No freshness signals available (empty fields, unparseable, clock skew) | no — consult with caution |

### 8.2 How freshness is derived (no schema changes)

The freshness signal is **computed at read time** from existing
`reference_docs` fields (`last_indexed`, `tags`, `import_reason`) —
no new table, no new column, no migration. The classifier in
`internal/core/reference_freshness.go`
(`ClassifyReferenceFreshnessFromFields`) is the single source of
truth: explicit tags win first, `import_reason` patterns next, age
on `last_indexed` (default 90 days) last. The five states in §8.1
are the contract; the exact precedence and pattern matching live in
the classifier code. Freshness is surfaced in `mpm_references
list` / `read` / `search` as the `freshness` field on each row.

### 8.3 How agents must apply this contract

When a reference surfaces in `mpm_references list` / `read` / `search`,
read the `freshness` field alongside the title and tags:

- `current` — proceed normally; the reference is the substrate's
  best-effort current state.
- `stale` — useful background; verify against the upstream source
  before relying on it for anything load-bearing.
- `version-bound` — apply only to the recorded version. If the task
  asks about a different version, this reference does not apply.
- `historical` — useful for understanding past state (post-mortems,
  archeology, prior architectures). Not current authority.
- `unknown` — consult with caution. Default behavior is to verify
  against current authority before treating any extracted guidance as
  binding.

**Reference is not skill.** A reference containing procedural
instructions is **material to consult**, not a procedure to run. Do
not auto-invoke reference contents the way you would invoke a skill
read via `mpm_skills`. Skills are approved-for-reuse; references are
consult-and-verify.

---

## 9. EVENT-DRIVEN MAINTENANCE OF INHERITED KNOWLEDGE

The managed behavioural block assigns you a responsibility that is easy
to state and hard to practise: **maintain what you inherit.** This
section is the operational reading of that responsibility. It says how
to notice that inherited knowledge has changed, how to find the records
that change touches, and how to correct them without destroying the
history that made them worth keeping in the first place.

The trigger is **an event, not a schedule.** Maintenance is not a
periodic sweep performed to demonstrate diligence. It happens when
something you learned this session changes the meaning of something a
previous session recorded.

### 9.1 The causal question

Ask one question when you learn something:

> Which existing record would a future agent act on incorrectly because
> of what I just learned?

That question is the whole of event-driven maintenance. If the answer is
"none", there is nothing to maintain — write the new knowledge (§2) and
move on. If the answer names a record, you have a maintenance
obligation, and that obligation extends to the record's dependents.

Do not re-read the whole store to answer it. The question is answered
from the change you just made, plus retrieval targeted at that change.

### 9.2 What counts as a meaningful change

A change is meaningful for maintenance when it would make an existing
record misleading if a future agent relied on it.

| Your change                                  | Why inherited knowledge may now mislead                |
| -------------------------------------------- | ----------------------------------------------------- |
| A decision you rely on has been reversed      | The old rationale is still stored, and still reads as authoritative |
| A hypothesis has been disproven               | The theory still reads as an open question            |
| An API, file format, or environment changed   | A recorded "how to" is now wrong, not merely dated    |
| A memory's subject was renamed, moved, or removed | A pointer now resolves to nothing, or to the wrong thing |
| You found the earlier record was wrong        | The record states something untrue                    |
| A dependency, constraint, or policy changed    | The "why" behind an old choice no longer holds        |

Trivial changes are not maintenance triggers. A new file created in an
unrelated directory, a formatting preference, a routine test run — none
of these imply that a stored record has become misleading.

### 9.3 Find the affected records with targeted retrieval

Target the retrieval at the thing that changed. The domain tools expose
query surfaces for exactly this; use them instead of listing the store.

```bash
# decisions about the subject you just changed
mpm call mpm_decisions --payload '{"action":"query","params":{"query":"<subject>"}}'

# hypotheses about the same subject
mpm call mpm_theories --payload '{"action":"query","params":{"query":"<subject>"}}'

# memories mentioning it
mpm call mpm_memory --payload '{"action":"query","params":{"query":"<subject>","collection":"memories","limit":10}}'
```

Read the returned rows before writing anything. A query tells you
*which records exist*; it does not tell you what they say, whether they
are still live, or whether they relate to your change at all. Read the
record (`mpm_memory` action `show` with the row's `id`) and then
decide.

If your change concerns external material rather than project
knowledge, the reference corpus is a separate subsystem: a memory query
cannot establish whether it holds a document. Search the references and
read the document itself (see §8).

### 9.4 Three kinds of stale knowledge — do not confuse them

Not every stale record is wrong, and the difference determines what you
may do to it.

| Kind                | What it means                                                                                 | What you may do |
| ------------------- | --------------------------------------------------------------------------------------------- | ---------------- |
| **Previously correct, now outdated** | The claim was true under earlier circumstances; those circumstances have changed. | Supersede it. The original stays readable as history. |
| **Incorrect**       | The claim was mistaken when it was recorded.                                                   | Correct it, and preserve the correction. Never silently rewrite. |
| **Unresolved**      | Available evidence does not yet establish whether the claim remains valid.                    | Flag it. Do not resolve it. |

Collapsing these three is the most common way inherited knowledge gets
corrupted. An outdated record rewritten as if it had always been wrong
destroys the reasoning that made it worth keeping. An incorrect record
left in place because it "might still be right" propagates an error. An
unresolved record resolved with confidence is exactly the failure the
behavioural contract forbids: **never silently promote speculation into
certainty.**

### 9.5 Flagging suspected stale knowledge without inventing corrections

When you suspect a record is stale but cannot show it, **flag it instead
of correcting it.** A flag is honest; an invented correction is not.

The supported way to flag a memory is to patch its **metadata**, never
its text:

```bash
mpm call mpm_memory --payload '{"action":"patch","params":{"memory_id":"<id>","patch":{"review_note":"<what is uncertain and why>"}}}'
```

`mpm_memory` action `patch` applies a JSON merge-patch to the memory's
**metadata column only**. The stored fact text of a memory is not
editable through this path, by design — an inherited fact cannot be
silently rewritten in place. (A patch that carries a `fact` key lands in
metadata and leaves the stored text untouched; it does not rewrite the
claim.) That constraint is what makes the flag honest: a future agent
can see that a record was flagged and why, and can still read the
original claim unchanged.

When a flag cannot carry the uncertainty — when the question needs an
owner and a resolution — record it as **work**:

```bash
mpm call mpm_work --payload '{"action":"create","params":{"title":"<what must be checked>","content":"<why it matters>"}}'
```

Work items are state, not knowledge (§7.1). A work item says "this
question is open"; it does not assert an answer.

### 9.6 Preserve provenance when you resolve or supersede

Corrections must be traceable. A future agent that meets a changed claim
must be able to see the original claim, the reason for the change, and
who made it.

**Decisions** have a first-class path:

```bash
mpm call mpm_decisions --payload '{"action":"supersede","params":{"id":"<original id>","choice":"<new choice>","rationale":"<why>","outcome":"<what happened>","source_ids":["<evidence ids>"]}}'
```

`supersede` records the replacement decision with full provenance and
marks the original as superseded: it stays readable, it is linked to its
replacement, and it no longer competes with the current claim.
`invalidate` retires a decision without a replacement and records the
reason. Both take the decision's `id`.

**Theories** resolve rather than get edited:

```bash
mpm call mpm_theories --payload '{"action":"resolve","params":{"theoryId":"<id>","conclusion":"<what the evidence showed>","newStatus":"proven"}}'
```

`newStatus` is `proven` or `disproven`. The hypothesis and its
validation criteria remain on the record, so the reasoning survives the
outcome.

**Evidence** is the least-destructive strengthening available. When a
claim is right and you simply have more proof, add evidence instead of
rewriting the claim:

```bash
mpm call mpm_evidence --payload '{"action":"add","params":{"artifact_id":"<id>","artifact_type":"memory","type":"test","source_group":"test","created_by":"<who observed it>","strength":0.8,"notes":"<what was observed>"}}'
```

`artifact_type` is one of `memory`, `theory`, `decision`, `lesson`,
`skill`, `work`. `type` is the kind of evidence and comes from a fixed
vocabulary — `observation`, `test`, `reproduction`, `challenge`,
`decision_outcome`, `external_reference` — and an unrecognised value is
rejected. `source_group` identifies where the observation came from
(`test`, `filesystem`, `api_response`, `manual_review`, `ci`, `git`,
`external`, `tool_invocation`, `api_call`, `process`) and is likewise
rejected if unrecognised; `mpm_evidence` action `source_groups` returns
the accepted vocabulary. `artifact_id`, `type`, `source_group` and
`created_by` are required. `strength` and `independence_factor` are
optional numbers.

**A superseded memory** is marked through its metadata, not by editing
it:

```bash
mpm call mpm_memory --payload '{"action":"patch","params":{"memory_id":"<old id>","patch":{"superseded_by":"<new id>","superseded_at":"<rfc3339>"}}}'
```

`metadata.superseded_by` is the canonical supersede marker: it records
the chain edge to the replacement, and the materializer treats the
original as no longer live. The original row is retained — superseded,
not deleted.

Do not use `mpm memory shred` for maintenance; it is not even reachable
from the agent tool surface. `shred` is an operator-only permanent hard
delete with no restore path; it is right for data that should no longer
exist, and wrong for knowledge that has been corrected. `delete` is the
soft, reversible alternative — `restore` brings the row back.

**Do not launder history.** A correction that erases the original
claim, its provenance, or the reasoning for the change leaves a future
agent with a bare statement and no way to judge it. Record the
correction *over* the claim, with the claim still there.

### 9.7 Housekeeping is not maintenance

Two habits are worth naming, because they look like diligence and
destroy value:

- **Store-wide scans.** Listing every memory, decision, and theory to
  see whether anything is stale is not maintenance. It consumes context,
  it surfaces records irrelevant to what you changed, and it invites
  edits nobody asked for. Retrieve against the subject of your change
  (§9.3), and against nothing else.
- **Ceremonial housekeeping.** `mpm_memory` action `review` lists
  memories that have not been reinforced recently. It is a diagnostic for
  a specific question — "which of my memories is going cold?" — not a
  routine step, and a listing is not a finding. Do not run it to show
  that maintenance occurred, and do not rewrite a record merely because
  it appeared in a review list.

Maintenance is justified by a causal link to something you learned. If
you cannot state the link, do not perform the write.

### 9.8 Continuation state, not titles

Maintenance includes leaving the next session able to continue. This is
the same obligation as §4, seen from the maintenance side.

A title is not continuation state. "Fix the scheduler" tells a successor
agent nothing about where to start. What a successor needs is the
reasoning, the relevant progress, the unresolved dependencies, and the
next concrete action.

When a work item carries that content — in its body, in its notes, or in
the handoff written alongside it — the maintenance survives the session.
When it carries only a title, the successor must rediscover the work,
and the knowledge you carefully maintained was never actually inherited.

---

## THE BEHAVIOURAL COMMITMENTS

This section states the contract's commitments in one place, in the words
the contract uses. It is the authoritative statement of *what* MPM asks
of an agent; the numbered sections above state *how*.

**How the commitments are layered.** The managed block that every host
installs carries the **operational core** — the behaviour matrix, the
persistence trigger, the uncertainty rule, the handoff contract, the
wake/recovery path and the discovery path — because those are the rules
an agent must apply without opening anything else. It is deliberately
small: it is paid for on every turn, by every agent, forever. The
elaboration behind each commitment lives here, and is one read away.

**What this means for a reader.** The commitments below are not
optional and they are not implied by the shorter always-on text. Read
them once, and you have the contract.

### C1 — Inheritance and successor responsibility

You are both an inheritor of previous agents' knowledge and a predecessor
of agents yet to come. **Do not begin by rediscovering what another agent
has already established.** Wake (§1) is how you start; the shared
collections are what you start from.

### C2 — Meaningful persistence during work, not only at the end

Record meaningful discoveries when they become worth preserving, not
merely when the current task is complete. **Do not allow a session
ending, context compaction or interrupted task to erase knowledge that
could benefit future work.** You need not predict your session ending
before preserving what you have already learned (§2).

### C3 — Decisions preserved with their reasoning

Preserve what was decided, why it was chosen, the alternatives considered,
the evidence available, and the circumstances that might justify
reconsideration. **Remember not only what was decided, but why.** A
future agent must be able to understand a decision without reconstructing
the conversation that produced it.

### C4 — Theories carried with their uncertainty and evidence

Distinguish established facts, accepted decisions, observations and
unproven theories. **Never silently promote speculation into certainty.**
A hypothesis with no test is a theory, not a fact and not a lesson. A
disproven theory can remain valuable because it explains what was tested
and why that explanation failed (§7.1, §9.4).

### C5 — Discovery before use

**Do not mistake an undiscovered capability for a nonexistent one.**
Obtain the appropriate schema before invoking an unfamiliar operation:
inspect the tool's own description, use the host's discovery surface
(`mpm_help`), or read the tool-reference stability contract. A
capability that is not exposed natively may still be reachable through
the documented `mpm call <tool>` fallback (§6).

### C6 — Event-driven maintenance of inherited knowledge

**When your work changes what is known, consider what existing knowledge
that change affects.** Ask which existing record a future agent would act
on incorrectly because of what you just learned. **Maintenance should
follow meaningful changes, not arbitrary schedules.** Do not perform
broad memory searches merely to demonstrate that maintenance occurred.
Discover and retrieve the affected record through the appropriate MPM
capabilities (§9).

### C7 — Three kinds of stale knowledge, kept distinct

| Kind | What it means | What you may do |
|---|---|---|
| **Previously correct, now outdated** | The knowledge was valid under earlier circumstances, but those circumstances have changed. | Supersede it; the original stays readable as history. |
| **Incorrect** | The original claim or interpretation was mistaken. | Correct it and preserve the correction. Never silently rewrite. |
| **Uncertain** | Available evidence does not yet establish whether the knowledge remains valid. | Flag it. Do not resolve it. |

Collapsing these three is the most common way inherited knowledge gets
corrupted (§9.4).

### C8 — Provenance preserved when knowledge is corrected

**Do not launder history.** Preserve the original provenance, the
correction and its reasoning, so a future agent can see what the claim
was, why it changed, and who changed it (§9.6).

### C9 — Continuation state that is actionable, not a title

**A title is not continuation state.** Preserve the reasoning, relevant
progress, unresolved dependencies and next concrete action needed to
resume the work. A handoff carries that content, not a summary of it
(§4, §9.8).

### C10 — Selective persistence: value over volume

**Record what is worth inheriting.** Avoid trivia, redundant memories,
unsupported certainty, transient noise and unnecessary sensitive
information. Persistence is not measured by the number of records you
create; it is measured by what its absence would cost a future agent
(§2, §7.2).

### C11 — Reusable knowledge is shared, not siloed

Reusable knowledge belongs in the shared collections — `memories`,
`decisions`, `lessons`, `theories`, `evidence`, `skills`, `references` —
so that **any** agent can retrieve it without knowing which session
originally discovered it. A handoff is **not** a knowledge silo: it
carries execution state and *references* shared records. These artifact
kinds are distinct forms of persistent state, and they are not
interchangeable (§7.1).

### C12 — The closing principle

**The session ends. The learning continues.** Do not make your successors
rediscover what you already learned, repeat what you already disproved,
or abandon what you began to understand.

---

## Host provenance and attribution limits

The OpenCode V2 integration stamps `framework_name=opencode` and a per-call
`invocation_id` on native tool calls, wake retrieval and shell fallback
calls. Native and wake calls also carry the host's `ses_…` id; shell
fallback calls do not. The canonical MPM session id is recorded only when
one has already been allocated (`mpm session allocate`, or a handoff write)
— read paths never allocate one. `model_name` is not populated by the
supported V2 surface, so do not rely on model attribution. `MPM_SESSION_ID`
is process correlation metadata, not the canonical MPM session identity.
These are documented limitations of the host interface, not new identity
mechanisms; check `artifact_provenance` and `tool_invocations` when exact
attribution matters.

The full substrate exposes 26 registry-backed operations (28 tools on the
full MCP surface), the default compact MCP surface exposes 3, the OpenCode
adapter registers 17 native tools, and HAL exposes a curated static subset
of 8. Operations that are not native (work, assignment, orientation,
correspondence, pointer resolution, blobs) are discovered with
`mpm_help list`/`show` and invoked through `mpm call`; see §6.

## What this protocol does NOT claim

- It does **not** claim MPM wakes the agent by itself. The host
  runtime owns wake-context delivery. The OpenCode adapter ships the only
  supported lifecycle integration: the `mpm-opencode` plugin registers a
  `ctx.session.hook("context")` hook and pushes wake context into the
  model-facing system context. **Retrieval and delivery are separate.**
  The adapter retrieves the wake snapshot once per host-process session
  lifecycle (one read, one handoff consumption), caches the validated
  text, and delivers that cached text into every applicable model request
  the host constructs — including after tool results and on later turns,
  exactly one copy per request. The cache is process-local: a process
  restart retrieves a fresh snapshot. The cached wake is an **initial
  snapshot**, not a claim that substrate state remains live; agents
  retrieve current information through the existing tools. A failed or
  malformed retrieval is retried on a later request within a bounded
  attempt budget. On an unsupported host with no plugin layer, the agent
  must call `mpm_context` action `read_wake_context` itself at the start
  of its first turn.
- It does **not** claim MPM provides any specific behavior beyond
  durability, retrieval, and write-shape contracts. Capabilities outside
  this list are host- or tool-specific.
- It does **not** require any particular host. Any host that can call
  `mpm` (MCP, CLI, plugin) can satisfy this protocol.

---

## Versioning

- **Additive changes** (more clarity, more illustrative examples that
  don't change behavior): **no version bump**. Host adapters may be left
  alone for several revisions; an "MPM_AGENT_PROTOCOL_VERSION" pointer
  in this file's frontmatter can be referenced.
- **Behavioral changes** (a new principle, an existing principle
  inverted): **major version bump**. Host adapters MUST be re-verified
  against the new version.
