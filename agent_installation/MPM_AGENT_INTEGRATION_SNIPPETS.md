<!-- mpm_agent_integration_version: 6.0.0 -->

# MPM Agent Integration — Canonical Managed Instruction Snippets

> **Status:** canonical source. This file is the **single source of truth**
> for the **exact agent-facing instruction text** that host adapters place
> into their managed MPM section. Behavioural principles live in
> [`mpm-agent-protocol.md`](./mpm-agent-protocol.md); the wording and
> tool-invocation details that agents actually read live here.
>
> **Default assumption:** one universal managed block is shared across every
> supported host. Host-specific textual variants exist only where the
> implementation evidence proves them necessary. Tool-namespace prefixes
> are a transport fact (rendered into the installed block at install time)
> — not a textual variant of the block content. Host-specific file paths,
> hooks, recovery notes, and transport mechanics belong in the host
> adapter (header / footer), not in the universal block.
>
> **Tool surfaces (measured at the AR-001C baseline):** the default
> compact MCP surface exposes three tools (`mpm_memory`, `mpm_context`,
> `mpm_help`); `MPM_EXPOSE_ALL_TOOLS=1` exposes 28 (26 Registry entries
> plus the `mpm_help` and `mpm_route` closures). The OpenCode adapter
> registers 17 native tools; the HAL integration exposes a curated
> static subset of eight. Registry-backed operations not registered as
> native tools include `mpm_work`, `mpm_assignment`, `mpm_orientation`,
> `mpm_pigeonhole`, `mpm_resolve` and the blob operations. They remain
> reachable through `mpm_help list` discovery and the
> `mpm call <tool> --payload '…'` CLI fallback, the same path that
> lets a shell-only agent enumerate the surface without a hard-coded
> tool list (`mpm call mpm_help --payload '{"action":"list"}'`).
> `mpm_handoff` is reachable on the compact surface through
> `mpm_context action=write_handoff` / `read_handoff`.
>
> **The managed block below is a behaviour matrix.** Since contract
> `4.0.0` it names the **nine** write destinations — `mpm_memory`,
> `mpm_decisions`, `mpm_lessons`, `mpm_evidence`, `mpm_theories`,
> `mpm_work`, `mpm_skills`, `mpm_references`, `mpm_handoff` — and the
> action each one takes, plus the explicit "nothing" row that keeps
> persistence from becoming a reflex. It still does not restate tool
> documentation: the per-tool action catalogue and required params live
> in the tool-reference stability table further down this file, the full
> behavioural contract lives in `mpm-agent-protocol.md`, and anything
> else is reachable through `mpm_help` discovery. The matrix exists
> because the agent's most expensive mistake on this substrate is
> writing the *wrong kind of artifact*; naming the destination is
> cheaper than letting the agent guess it.
>
> **The OpenCode adapter registers its own 17 typed tools** through
> OpenCode's plugin API, so it is NOT bound by the compact `mpm-mcp`
> surface. Several tools the matrix and the wake text name are NOT
> native there (`mpm_work`, `mpm_orientation`, `mpm_pigeonhole`,
> `mpm_resolve`, assignment and blob operations); they use the
> documented `mpm_help` discovery and `mpm call` fallback.

---

# Copy/paste examples

Copy the complete block into the indicated file.

> The blocks below are produced by `scripts/render_managed_blocks.py`
> from the canonical managed block in this file. Drift detection tests
> (`tests/test_render_managed_blocks.py`) assert that each block below
> is byte-for-byte identical to the rendered canonical block, that each
> adapter template snippet matches the rendered version, and that the
> installer-written block matches the rendered version.
>
> OpenCode, Claude Code and Hermes are the supported hosts in this release.
> The Claude Code and Hermes copy/paste blocks use the actual MCP namespace
> (`mcp__mpm__`). The Pi and OpenClaw copy/paste blocks were removed with
> their adapters on 2026-10-27; the canonical managed block further down is
> host-neutral and unchanged.

## OpenCode

**Target file:** `<project>/AGENTS.md` (project scope) or
`~/.config/opencode/AGENTS.md` (user scope)
**Scope:** both project and user scopes supported; picker lives in
the plugin install hook
**Marker convention:** the block must sit between
`<!-- BEGIN MPM-MANAGED SECTION:opencode-instructions -->` and
`<!-- END MPM-MANAGED SECTION:opencode-instructions -->`.
**Manual verification (no installer):** the `mpm-opencode` plugin
reads `AGENTS.md` at session start AND injects wake context
automatically via its `ctx.session.hook("context")` hook.
Verify with `opencode run` against a project containing the file;
wake should appear in the system prompt before the first turn.

```markdown
<!-- BEGIN MPM-MANAGED SECTION:opencode-instructions -->
<!-- BEGIN MPM MANAGED BLOCK -->
<!-- source: agent_installation/MPM_AGENT_INTEGRATION_SNIPPETS.md -->

# MPM — durable knowledge for every agent

**Reusable knowledge belongs in shared MPM records** — shared across sessions.
**A handoff carries execution state, not knowledge**. Your session ends; your
knowledge need not. **Do not make your successors rediscover what you already
learned.**

| Situation | Record |
|---|---|
| Reusable fact | `mpm_memory` action `save` |
| Choice and rationale | `mpm_decisions` action `record` |
| Insight, warning or practice | `mpm_lessons` action `propose` — operator review |
| Supporting evidence or contradiction | `mpm_evidence` action `add` |
| Unverified hypothesis — never a fact or lesson | `mpm_theories` action `propose` |
| Objective spanning sessions | `mpm_work` action `create` |
| Proven procedure | `mpm_skills` action `save` |
| External document | `mpm_references` action `add` |
| Unfinished work or session transition | `mpm_handoff` action `write` |
| Routine or transient information | nothing |

**Tool surface.** The MCP server's default compact surface exposes only
`mpm_memory`, `mpm_context`, and `mpm_help` (discover with `mpm_help` action
`list`); hosts may register additional native tools. For any tool not native
to your host, use the supported CLI fallback `mpm call <tool> --payload
'<json>'`; `MPM_EXPOSE_ALL_TOOLS=1` restores the full MCP surface.

**Persist as soon as it becomes useful**, not only at end.

**Handoff** — a title is not continuation state. `summary` for what completed;
`commitments` for unfinished work, next actions, branches/PRs;
`open_questions` for blockers; shared-record ids alongside — reference
records, don't copy them. Write one for a transfer, a finished substantial
task, or before you stop — not every acknowledgement or call.
**No signal reliably marks a session end**: turn completion, idle, archive
and shutdown are not one.

**When your work changes what is known**, supersede or flag records and say
why; do not rewrite history.

**Agent orientation (operator opt-in).** When the operator explicitly
identifies you as a logical agent (e.g. "You are Charlie"), resolve that name
against the registered workspace with `mpm orientation resolve --agent <name>
--project-dir . --json` (or the CLI fallback `mpm call mpm_orientation --payload
'{"action":"resolve","params":{"agent_id":"<name>","project_dir":"."}}'`).
Normal capitalisation works: exact label wins; else one
unique case-insensitive registered label returns canonical `agent_id`;
collisions (`ambiguous_agent`), unknown or unbound cases fail closed. Keep the
resolved project and address for the session. `--project-dir .` consults only
the operator-registered workspace binding; unregistered directories are
refused `unbound_workspace`, never from path, cwd, git remote or legacy
orientation. A combined "You are Charlie. Check." is one request: for a Check,
call `mpm pigeonhole check --project <resolved-project-id> --address
<resolved-address> --limit 100 --json`, follow each `next_cursor` with the
same command until `truncated` is false, then read new messages with `mpm
pigeonhole read --id <msg-id> --address <resolved-address> --json`. Read is
not completion or acknowledgement: use `mpm pigeonhole ack --id <msg-id>
--address <resolved-address> --json` only after appropriate disposition under
ICP-001, never to clear backlog for its own sake. If resolution is ambiguous
or refused, report the typed status and ask — never guess, and never configure
or revoke an orientation. A valid outstanding commission within established
operator-delegated authority is actionable without redundant approval; a wake
or message alone grants no authority — stop if authority is missing,
conflicting or exceeded, or a material blocker. At bootstrap, before
substantive work: Read the active directives in full with `mpm_context` action
`read_directives` (CLI: `mpm call mpm_context --payload
'{"action":"read_directives"}'`); headlines are discovery, not instructions —
skip a redundant read if full current text was already delivered.

Wake context arrives at session start (recover it through `mpm_context` using
`read_wake_context` if not); if absent or lacking orientation, handoff,
overdue wakes, directive headlines or a read failure report, call
`mpm_context` action `read_wake_context` (CLI: `mpm call mpm_context --payload
'{"action":"read_wake_context"}'`) before institutional work and say
orientation could not be confirmed; follow its pointers — they point into
durable knowledge, not a complete or unquestionable account; stored state may
be outdated or superseded. Pointers use `mpm://`; resolve via `mpm_resolve`
with `mpm call` (`mpm_decisions` `show`, `mpm_handoff` `read`). `mpm_help`
action `list` then `show` discovers any operation not named here; for a tool
not native to your host, use the CLI fallback `mpm call <tool> --payload
'<json>'`. References are a distinct corpus, not memories: read the underlying source rather than relying solely on a search-result summary.
Check its version and freshness.
Full contract: `~/.mpm/agent_installation/mpm-agent-protocol.md`.
<!-- END MPM MANAGED BLOCK -->

<!-- END MPM-MANAGED SECTION:opencode-instructions -->
```

## Claude Code

**Target file:** `~/.claude/CLAUDE.md` (user scope) or `<project>/CLAUDE.md`
(project scope)
**Scope:** both user and project scopes supported
**Marker convention:** the block must sit between
`<!-- BEGIN MPM-MANAGED SECTION:claude-code-instructions -->` and
`<!-- END MPM-MANAGED SECTION:claude-code-instructions -->`.
**Manual verification (no installer):** run `mpm-claude-code/install.sh`;
the SessionStart hook injects verified wake context before the first model
turn. The explicit identity (`MPM_AGENT_ID`) and operator-registered
workspace binding for `CLAUDE_PROJECT_DIR` are required; missing or
ambiguous context is refused fail-closed and the hook tells the agent to
recover through explicit `read_wake_context` and `read_directives` calls.

```markdown
<!-- BEGIN MPM-MANAGED SECTION:claude-code-instructions -->
<!-- BEGIN MPM MANAGED BLOCK -->
<!-- source: agent_installation/MPM_AGENT_INTEGRATION_SNIPPETS.md -->

# MPM — durable knowledge for every agent

**Reusable knowledge belongs in shared MPM records** — shared across sessions.
**A handoff carries execution state, not knowledge**. Your session ends; your
knowledge need not. **Do not make your successors rediscover what you already
learned.**

| Situation | Record |
|---|---|
| Reusable fact | `mcp__mpm__mpm_memory` action `save` |
| Choice and rationale | `mpm_decisions` action `record` |
| Insight, warning or practice | `mpm_lessons` action `propose` — operator review |
| Supporting evidence or contradiction | `mpm_evidence` action `add` |
| Unverified hypothesis — never a fact or lesson | `mpm_theories` action `propose` |
| Objective spanning sessions | `mpm_work` action `create` |
| Proven procedure | `mpm_skills` action `save` |
| External document | `mpm_references` action `add` |
| Unfinished work or session transition | `mpm_handoff` action `write` |
| Routine or transient information | nothing |

**Tool surface.** The MCP server's default compact surface exposes only
`mcp__mpm__mpm_memory`, `mcp__mpm__mpm_context`, and `mcp__mpm__mpm_help` (discover with `mcp__mpm__mpm_help` action
`list`); hosts may register additional native tools. For any tool not native
to your host, use the supported CLI fallback `mpm call <tool> --payload
'<json>'`; `MPM_EXPOSE_ALL_TOOLS=1` restores the full MCP surface.

**Persist as soon as it becomes useful**, not only at end.

**Handoff** — a title is not continuation state. `summary` for what completed;
`commitments` for unfinished work, next actions, branches/PRs;
`open_questions` for blockers; shared-record ids alongside — reference
records, don't copy them. Write one for a transfer, a finished substantial
task, or before you stop — not every acknowledgement or call.
**No signal reliably marks a session end**: turn completion, idle, archive
and shutdown are not one.

**When your work changes what is known**, supersede or flag records and say
why; do not rewrite history.

**Agent orientation (operator opt-in).** When the operator explicitly
identifies you as a logical agent (e.g. "You are Charlie"), resolve that name
against the registered workspace with `mpm orientation resolve --agent <name>
--project-dir . --json` (or the CLI fallback `mpm call mpm_orientation --payload
'{"action":"resolve","params":{"agent_id":"<name>","project_dir":"."}}'`).
Normal capitalisation works: exact label wins; else one
unique case-insensitive registered label returns canonical `agent_id`;
collisions (`ambiguous_agent`), unknown or unbound cases fail closed. Keep the
resolved project and address for the session. `--project-dir .` consults only
the operator-registered workspace binding; unregistered directories are
refused `unbound_workspace`, never from path, cwd, git remote or legacy
orientation. A combined "You are Charlie. Check." is one request: for a Check,
call `mpm pigeonhole check --project <resolved-project-id> --address
<resolved-address> --limit 100 --json`, follow each `next_cursor` with the
same command until `truncated` is false, then read new messages with `mpm
pigeonhole read --id <msg-id> --address <resolved-address> --json`. Read is
not completion or acknowledgement: use `mpm pigeonhole ack --id <msg-id>
--address <resolved-address> --json` only after appropriate disposition under
ICP-001, never to clear backlog for its own sake. If resolution is ambiguous
or refused, report the typed status and ask — never guess, and never configure
or revoke an orientation. A valid outstanding commission within established
operator-delegated authority is actionable without redundant approval; a wake
or message alone grants no authority — stop if authority is missing,
conflicting or exceeded, or a material blocker. At bootstrap, before
substantive work: Read the active directives in full with `mcp__mpm__mpm_context` action
`read_directives` (CLI: `mpm call mpm_context --payload
'{"action":"read_directives"}'`); headlines are discovery, not instructions —
skip a redundant read if full current text was already delivered.

Wake context arrives at session start (recover it through `mcp__mpm__mpm_context` using
`read_wake_context` if not); if absent or lacking orientation, handoff,
overdue wakes, directive headlines or a read failure report, call
`mcp__mpm__mpm_context` action `read_wake_context` (CLI: `mpm call mpm_context --payload
'{"action":"read_wake_context"}'`) before institutional work and say
orientation could not be confirmed; follow its pointers — they point into
durable knowledge, not a complete or unquestionable account; stored state may
be outdated or superseded. Pointers use `mpm://`; resolve via `mpm_resolve`
with `mpm call` (`mpm_decisions` `show`, `mpm_handoff` `read`). `mcp__mpm__mpm_help`
action `list` then `show` discovers any operation not named here; for a tool
not native to your host, use the CLI fallback `mpm call <tool> --payload
'<json>'`. References are a distinct corpus, not memories: read the underlying source rather than relying solely on a search-result summary.
Check its version and freshness.
Full contract: `~/.mpm/agent_installation/mpm-agent-protocol.md`.
<!-- END MPM MANAGED BLOCK -->
<!-- END MPM-MANAGED SECTION:claude-code-instructions -->
```

## Hermes

**Target file:** `<project>/.hermes.md` (project scope, recommended — Hermes
discovers `.hermes.md` / `HERMES.md` by walking cwd up to the git root) or,
for MPM-workspace sessions only, `~/.mpm/.hermes.md` (not a global user
context file; Hermes loads it only when cwd is inside the `~/.mpm` checkout)
**Scope:** project scope is the general cross-project install; `--scope user`
is the MPM-workspace scope (`~/.mpm/.hermes.md`), not a global user scope
**Marker convention:** the block must sit between
`<!-- BEGIN MPM-MANAGED SECTION:hermes-instructions -->` and
`<!-- END MPM-MANAGED SECTION:hermes-instructions -->`.
**Manual verification (no installer):** run `mpm-hermes/install.sh`;
the `pre_llm_call` hook injects verified wake context before the first model
call. The explicit identity (`MPM_AGENT_ID`, e.g. `hermes`) and
operator-registered workspace binding for the Hermes session `cwd` are
required; missing or ambiguous context is refused fail-closed and the hook
tells the agent to recover through explicit `read_wake_context` and
`read_directives` calls. Hermes fires `pre_llm_call` on every turn; the hook
acts only when `extra.is_first_turn` is true. Install the block into each
project root with `--scope project`; the profile-global hook and
`mcp_servers.mpm.env` identity are managed separately.

```markdown
<!-- BEGIN MPM-MANAGED SECTION:hermes-instructions -->
<!-- BEGIN MPM MANAGED BLOCK -->
<!-- source: agent_installation/MPM_AGENT_INTEGRATION_SNIPPETS.md -->

# MPM — durable knowledge for every agent

**Reusable knowledge belongs in shared MPM records** — shared across sessions.
**A handoff carries execution state, not knowledge**. Your session ends; your
knowledge need not. **Do not make your successors rediscover what you already
learned.**

| Situation | Record |
|---|---|
| Reusable fact | `mcp__mpm__mpm_memory` action `save` |
| Choice and rationale | `mpm_decisions` action `record` |
| Insight, warning or practice | `mpm_lessons` action `propose` — operator review |
| Supporting evidence or contradiction | `mpm_evidence` action `add` |
| Unverified hypothesis — never a fact or lesson | `mpm_theories` action `propose` |
| Objective spanning sessions | `mpm_work` action `create` |
| Proven procedure | `mpm_skills` action `save` |
| External document | `mpm_references` action `add` |
| Unfinished work or session transition | `mpm_handoff` action `write` |
| Routine or transient information | nothing |

**Tool surface.** The MCP server's default compact surface exposes only
`mcp__mpm__mpm_memory`, `mcp__mpm__mpm_context`, and `mcp__mpm__mpm_help` (discover with `mcp__mpm__mpm_help` action
`list`); hosts may register additional native tools. For any tool not native
to your host, use the supported CLI fallback `mpm call <tool> --payload
'<json>'`; `MPM_EXPOSE_ALL_TOOLS=1` restores the full MCP surface.

**Persist as soon as it becomes useful**, not only at end.

**Handoff** — a title is not continuation state. `summary` for what completed;
`commitments` for unfinished work, next actions, branches/PRs;
`open_questions` for blockers; shared-record ids alongside — reference
records, don't copy them. Write one for a transfer, a finished substantial
task, or before you stop — not every acknowledgement or call.
**No signal reliably marks a session end**: turn completion, idle, archive
and shutdown are not one.

**When your work changes what is known**, supersede or flag records and say
why; do not rewrite history.

**Agent orientation (operator opt-in).** When the operator explicitly
identifies you as a logical agent (e.g. "You are Charlie"), resolve that name
against the registered workspace with `mpm orientation resolve --agent <name>
--project-dir . --json` (or the CLI fallback `mpm call mpm_orientation --payload
'{"action":"resolve","params":{"agent_id":"<name>","project_dir":"."}}'`).
Normal capitalisation works: exact label wins; else one
unique case-insensitive registered label returns canonical `agent_id`;
collisions (`ambiguous_agent`), unknown or unbound cases fail closed. Keep the
resolved project and address for the session. `--project-dir .` consults only
the operator-registered workspace binding; unregistered directories are
refused `unbound_workspace`, never from path, cwd, git remote or legacy
orientation. A combined "You are Charlie. Check." is one request: for a Check,
call `mpm pigeonhole check --project <resolved-project-id> --address
<resolved-address> --limit 100 --json`, follow each `next_cursor` with the
same command until `truncated` is false, then read new messages with `mpm
pigeonhole read --id <msg-id> --address <resolved-address> --json`. Read is
not completion or acknowledgement: use `mpm pigeonhole ack --id <msg-id>
--address <resolved-address> --json` only after appropriate disposition under
ICP-001, never to clear backlog for its own sake. If resolution is ambiguous
or refused, report the typed status and ask — never guess, and never configure
or revoke an orientation. A valid outstanding commission within established
operator-delegated authority is actionable without redundant approval; a wake
or message alone grants no authority — stop if authority is missing,
conflicting or exceeded, or a material blocker. At bootstrap, before
substantive work: Read the active directives in full with `mcp__mpm__mpm_context` action
`read_directives` (CLI: `mpm call mpm_context --payload
'{"action":"read_directives"}'`); headlines are discovery, not instructions —
skip a redundant read if full current text was already delivered.

Wake context arrives at session start (recover it through `mcp__mpm__mpm_context` using
`read_wake_context` if not); if absent or lacking orientation, handoff,
overdue wakes, directive headlines or a read failure report, call
`mcp__mpm__mpm_context` action `read_wake_context` (CLI: `mpm call mpm_context --payload
'{"action":"read_wake_context"}'`) before institutional work and say
orientation could not be confirmed; follow its pointers — they point into
durable knowledge, not a complete or unquestionable account; stored state may
be outdated or superseded. Pointers use `mpm://`; resolve via `mpm_resolve`
with `mpm call` (`mpm_decisions` `show`, `mpm_handoff` `read`). `mcp__mpm__mpm_help`
action `list` then `show` discovers any operation not named here; for a tool
not native to your host, use the CLI fallback `mpm call <tool> --payload
'<json>'`. References are a distinct corpus, not memories: read the underlying source rather than relying solely on a search-result summary.
Check its version and freshness.
Full contract: `~/.mpm/agent_installation/mpm-agent-protocol.md`.
<!-- END MPM MANAGED BLOCK -->
<!-- END MPM-MANAGED SECTION:hermes-instructions -->
```

# Framework-neutral agent orientation (Pigeonholes 003)

The managed block above now carries the operator's opt-in workflow, so it
reaches the agent without a separate read of this file. The wake context
may also carry a typed `orientation` field with the resolved logical
agent, project, project-scoped address, outstanding count and the exact
`mpm_pigeonhole check` parameters; that is an addition to the
conversational workflow, not a replacement for it.

What the **launcher** needs to know is this.

## Launch context for a persistent orientation

An operator can configure a logical agent once:

```
mpm orientation configure --agent charlie --project cpj-… --address charlie --current
```

and then launch the agent with an explicit context:

| Variable | Meaning |
|---|---|
| `MPM_AGENT_ID` | the logical agent label (1..64 bytes; exact-first, unique case-insensitive fallback) |
| `MPM_AGENT_PROJECT` | an optional exact `cpj-` project id |
| `MPM_AGENT_ADDRESS` | an optional project-scoped address assertion |

These variables are **explicit launch context**, not provenance. They are
read only when they are explicitly set: the default `mpm_cli` attribution
never selects an agent, and an explicitly empty value is an invalid input
rather than an absent one.

Which launch arrangements propagate them safely:

| arrangement | how the context reaches the resolver |
|---|---|
| a standalone CLI invocation | the launch environment, or an explicit `--agent` |
| `mpm call` | the `agent_id` parameter, or the launch environment |
| a running MCP server | the `agent_id` parameter, or the launch environment |
| the OpenCode adapter | the launch environment; the adapter does not derive the label from `mpm-worker`, `ctx.sessionID`, the model or the git remote |

**A launch environment is a PROCESS-level fact.** A server that serves
several clients shares one process environment, so the environment
fallback describes that process, not the connected client. Where
per-client context matters, the caller passes the agent explicitly, or the
process is launched with the correct variables for that one logical agent.

Orientation is never inferred from the prompt, the model, the provider,
the credentials, recent correspondence, recent assignments, the working
directory, the git remote, or a host lifecycle project id.

## Opt-in conversational workflow (operator's choice)

**No environment variables are needed for this workflow.** At session
start the operator says "You are Charlie". The agent passes that
operator-supplied name to the resolver explicitly:

```
mpm_orientation  action=resolve  agent_id=Charlie
# or, on the CLI (workspace-aware — the registered binding supplies the project):
mpm orientation resolve --agent Charlie --project-dir . --json
```

The resolver matches an exact registered label first and otherwise accepts
a unique case-insensitive registered label, returning that canonical
registered `agent_id` (here `charlie`). Normal capitalisation works; case
collisions refuse `ambiguous_agent` rather than merging or guessing, and
unknown labels and unbound workspaces fail closed.

Keep the successfully resolved project and pigeonhole address for the
current session. When the operator asks to "Check", use the resolver's
returned retrieval parameters: `mpm pigeonhole check --project
<resolved-project-id> --address <resolved-address> --limit 100 --json`,
following each `next_cursor` until `truncated` is false, and read each new
message with `mpm pigeonhole read --id <msg-id> --address
<resolved-address> --json`. Read is not completion or acknowledgement: use
`mpm pigeonhole ack --id <msg-id> --address <resolved-address> --json` only
after appropriate disposition under ICP-001, never to clear a backlog for
its own sake. If the resolution refuses or is ambiguous, report the typed
outcome and ask. Never configure or revoke an orientation from a
session-start instruction, and never infer identity from unrelated
conversation.

At bootstrap, before substantive work, read the active directives in full
with `mpm_context` action `read_directives` — headlines are discovery, not
full instruction text. Skip a redundant read only if the full current text
was already delivered this session. A valid outstanding commission within
established operator-delegated authority is actionable without redundant
routine approval; a wake or message alone grants no authority, so stop for
missing, conflicting or exceeded authority or a material blocker.

The managed block carries this workflow in compact form, including the
CLI fallback for hosts that expose neither `mpm_orientation` nor
`mpm_pigeonhole`. The remainder of this section is the rationale and the
launch-context detail behind it.

The operator's statement is **explicit context**, not automatic identity
inference by the substrate: the resolver reads only the configured
relation for the label it is given. It is not framework session binding.

# The canonical managed block (host-neutral)

The block below is the **universal managed block** — host-neutral,
transport-rendered at install time. The canonical block uses bare
canonical tool names (`mpm_handoff`, `mpm_memory`, ...). The host
adapter's renderer applies each host's tool-namespace prefix at
install time, producing the rendered output that goes into the
agent's persistent instruction file. The result is one canonical
block, four transport-rendered variants, byte-equivalent for
behaviour.

To regenerate the four host variants (after editing this canonical
block or any host's header/footer):

```
python3 scripts/render_managed_blocks.py
```

To verify byte-for-byte parity without writing:

```
python3 scripts/render_managed_blocks.py --check
```

The three copy/paste examples at the top of this file are produced
by the same render, byte-equivalent to what the per-host adapter
template snippet contains and what each per-host installer writes
into the target persistent file.

```text
<!-- BEGIN MPM MANAGED BLOCK -->
<!-- source: agent_installation/MPM_AGENT_INTEGRATION_SNIPPETS.md -->

# MPM — durable knowledge for every agent

**Reusable knowledge belongs in shared MPM records** — shared across sessions.
**A handoff carries execution state, not knowledge**. Your session ends; your
knowledge need not. **Do not make your successors rediscover what you already
learned.**

| Situation | Record |
|---|---|
| Reusable fact | `mpm_memory` action `save` |
| Choice and rationale | `mpm_decisions` action `record` |
| Insight, warning or practice | `mpm_lessons` action `propose` — operator review |
| Supporting evidence or contradiction | `mpm_evidence` action `add` |
| Unverified hypothesis — never a fact or lesson | `mpm_theories` action `propose` |
| Objective spanning sessions | `mpm_work` action `create` |
| Proven procedure | `mpm_skills` action `save` |
| External document | `mpm_references` action `add` |
| Unfinished work or session transition | `mpm_handoff` action `write` |
| Routine or transient information | nothing |

**Tool surface.** The MCP server's default compact surface exposes only
`mpm_memory`, `mpm_context`, and `mpm_help` (discover with `mpm_help` action
`list`); hosts may register additional native tools. For any tool not native
to your host, use the supported CLI fallback `mpm call <tool> --payload
'<json>'`; `MPM_EXPOSE_ALL_TOOLS=1` restores the full MCP surface.

**Persist as soon as it becomes useful**, not only at end.

**Handoff** — a title is not continuation state. `summary` for what completed;
`commitments` for unfinished work, next actions, branches/PRs;
`open_questions` for blockers; shared-record ids alongside — reference
records, don't copy them. Write one for a transfer, a finished substantial
task, or before you stop — not every acknowledgement or call.
**No signal reliably marks a session end**: turn completion, idle, archive
and shutdown are not one.

**When your work changes what is known**, supersede or flag records and say
why; do not rewrite history.

**Agent orientation (operator opt-in).** When the operator explicitly
identifies you as a logical agent (e.g. "You are Charlie"), resolve that name
against the registered workspace with `mpm orientation resolve --agent <name>
--project-dir . --json` (or the CLI fallback `mpm call mpm_orientation --payload
'{"action":"resolve","params":{"agent_id":"<name>","project_dir":"."}}'`).
Normal capitalisation works: exact label wins; else one
unique case-insensitive registered label returns canonical `agent_id`;
collisions (`ambiguous_agent`), unknown or unbound cases fail closed. Keep the
resolved project and address for the session. `--project-dir .` consults only
the operator-registered workspace binding; unregistered directories are
refused `unbound_workspace`, never from path, cwd, git remote or legacy
orientation. A combined "You are Charlie. Check." is one request: for a Check,
call `mpm pigeonhole check --project <resolved-project-id> --address
<resolved-address> --limit 100 --json`, follow each `next_cursor` with the
same command until `truncated` is false, then read new messages with `mpm
pigeonhole read --id <msg-id> --address <resolved-address> --json`. Read is
not completion or acknowledgement: use `mpm pigeonhole ack --id <msg-id>
--address <resolved-address> --json` only after appropriate disposition under
ICP-001, never to clear backlog for its own sake. If resolution is ambiguous
or refused, report the typed status and ask — never guess, and never configure
or revoke an orientation. A valid outstanding commission within established
operator-delegated authority is actionable without redundant approval; a wake
or message alone grants no authority — stop if authority is missing,
conflicting or exceeded, or a material blocker. At bootstrap, before
substantive work: Read the active directives in full with `mpm_context` action
`read_directives` (CLI: `mpm call mpm_context --payload
'{"action":"read_directives"}'`); headlines are discovery, not instructions —
skip a redundant read if full current text was already delivered.

Wake context arrives at session start (recover it through `mpm_context` using
`read_wake_context` if not); if absent or lacking orientation, handoff,
overdue wakes, directive headlines or a read failure report, call
`mpm_context` action `read_wake_context` (CLI: `mpm call mpm_context --payload
'{"action":"read_wake_context"}'`) before institutional work and say
orientation could not be confirmed; follow its pointers — they point into
durable knowledge, not a complete or unquestionable account; stored state may
be outdated or superseded. Pointers use `mpm://`; resolve via `mpm_resolve`
with `mpm call` (`mpm_decisions` `show`, `mpm_handoff` `read`). `mpm_help`
action `list` then `show` discovers any operation not named here; for a tool
not native to your host, use the CLI fallback `mpm call <tool> --payload
'<json>'`. References are a distinct corpus, not memories: read the underlying source rather than relying solely on a search-result summary.
Check its version and freshness.
Full contract: `~/.mpm/agent_installation/mpm-agent-protocol.md`.
<!-- END MPM MANAGED BLOCK -->

```

# Manual installation per host

The host installs the universal block by render-then-paste (or by running
the per-host installer, which does the same job). The target file, host
wrapper markers, and verification command for the host.

| Host | Target file | Marker convention | Verification command |
|---|---|---|---|
| OpenCode | `~/.config/opencode/AGENTS.md` (user) or `<project>/AGENTS.md` (project) | `<!-- BEGIN/END MPM-MANAGED SECTION:opencode-instructions -->` | open a project in OpenCode; agent's system prompt contains MPM wake content |
| Claude Code | `~/.claude/CLAUDE.md` (user) or `<project>/CLAUDE.md` (project) | `<!-- BEGIN/END MPM-MANAGED SECTION:claude-code-instructions -->` | run `mpm-claude-code/install.sh`; SessionStart hook injects verified wake context |
| Hermes | `<project>/.hermes.md` (project scope; loaded up to git root) — `~/.mpm/.hermes.md` only inside the MPM checkout | `<!-- BEGIN/END MPM-MANAGED SECTION:hermes-instructions -->` | run `mpm-hermes/install.sh --scope project`; `pre_llm_call` hook injects verified wake context on the first turn |

For the host, when editing the persistent file by hand:

- Keep the canonical managed block between the host wrapper markers.
- Do not edit the host wrapper markers themselves.
- Do not put MPM instructions in any persona file —
  persona and protocol are kept separate.
- Do not duplicate this block. Each target file receives one and only one
  MPM-managed section.

# Tool-reference stability contract

The block above pins the action enum values that agents see. Changes to
the underlying schema require regeneration of this file.

The table's **action column** is **pinned against the live registry** at
`internal/core/tools/registry_list.go`: every tool the registry registers
has a row here, every row names a tool the registry registers, and every
action in a row is an action the registry offers.
`agent_installation/tests/test_tool_reference_contract_pins_registry.py`
fails the build when the two drift apart, so a row here cannot name an
action that does not exist, cannot name a tool that does not exist, and a
tool that exists cannot be missing.

The **required-params column** is prose and is NOT machine-checked. The
registry publishes per-action required params for only one tool
(`mpm_theories`); for the aggregators the requirement lives in the
handler, not in the published schema. A claim in that column is therefore
held to the implementation by review rather than by a build gate — so it
changes with the handler, and a stale claim in it is a review finding.

The registry is the canonical vocabulary. The compact MCP wrappers
(`cmd/mpm-mcp/tools.go`) publish a deliberately smaller vocabulary for the
same tool — `mpm_memory` and `mpm_context` are the two compact cases —
and a transport may accept transport-specific actions the registry does
not list; the canonical protocol says which.

| Tool | Action values | Required params (by action) |
|---|---|---|
| `mpm_pigeonhole` | `send`, `check`, `read`, `ack`, `reply`, `address`, `sent`, `history`, `show`, `conversation`, `peek` | Durable, project-scoped addressed correspondence. The address is `(project_id, address)`, a caller-supplied label — not authenticated identity. `send` requires `project_id`, `sender`, `recipient`, `subject`, `body` or `reference`, and `idempotency_key`; `reply` requires `message_id`, `sender`, `body` or `reference`, and `idempotency_key`. `check` is pure (never marks read), lists outstanding envelopes newest first with deterministic versioned cursor pagination (legacy unversioned check cursors are refused with restart-from-fresh-check guidance), optional `state`/`sender`/`subject`/`reference`/`since` filters, and whole-mailbox split counts for all four read/ack combinations; `peek` requires exact `project_id`, `address` (a participant) and `message_id` and returns metadata plus a bounded body preview (default 1024, max 8192 bytes, explicit `body_truncated`) without changing read/ack state; `read` records first-read attribution; `ack` explicitly confirms receipt and is NOT assignment acceptance. No action creates or transitions an assignment, launches a runtime or triggers execution; there is no broadcast, delete or host-file action. `sent` lists what you sent with the recipient read/ack status; `history` lists acknowledged incoming mail (including acknowledged-without-read, with `read_at: null`); `show` returns a full message to its SENDER only and never marks it read; `conversation` traverses the `reply_to` thread (envelopes only, never bodies) and is bounded by depth 128 and a 10,000-node traversal budget. `sent`, `history`, `show`, `conversation` and `peek` are query-only: they never mark read, acknowledge or mutate. `read_wake_context` accepts the optional pair `pigeonhole_project_id` and `pigeonhole_address`; both or neither, at most three envelopes, no bodies. |
| `mpm_handoff` | `write`, `read`, `list`, `shred` | `write` requires `summary`. `state` enum: `clean` `crashed` `interrupted` `force_end`. No `note` parameter. |
| `mpm_scratchpad` | `flush`, `read`, `discard`, `promote` | `flush` requires `session_id` and `thesis`. |
| `mpm_memory` | `save`, `query`, `show`, `delete`, `restore`, `reinforce`, `weaken`, `snooze`, `set_weight`, `patch`, `promote`, `review`, `synthesize`, `challenge`, `restore_challenge`, `commit_milestone` | `query` defaults `projection: "summary"`; full via `projection: "full"`. `delete` is a reversible soft delete; `restore` clears the tombstone. Permanent shredding is operator-only (`mpm memory shred <id>` from a terminal) and is refused on every agent surface — no payload field, including `confirm=true`, unlocks it. |
| `mpm_theories` | `propose`, `resolve`, `show`, `list`, `query` | `propose` requires `hypothesis`. `resolve` requires `id` (alias `theoryId`) and `conclusion` (free text — what the evidence showed), plus `status` (`proven` or `disproven`; alias `newStatus`) — except on the arbitration branch, where `winner_id` (alias `winnerId`) selects the outcome instead. A theory is a testable claim with defined success conditions, not a guess — propose one rather than recording it as a fact. |
| `mpm_decisions` | `record`, `supersede`, `invalidate`, `show`, `list`, `query` | `record` requires `choice`. `supersede` requires the `id` of the decision being replaced plus the replacement `choice`. `invalidate` requires `id`. |
| `mpm_lessons` | `propose`, `search`, `list`, `delete`, `restore` | **Creating a trusted lesson is operator-only.** A lesson is trusted on arrival — the lesson surface has no pending state — so `save` is refused at the execution point on every agent surface, and no payload field unlocks it. Use `propose`: it records a PENDING proposal that an operator reviews and promotes with `mpm lesson promote <id>`. A proposal is NOT a lesson and does not appear in lesson search, lesson list, or the wake context until it is promoted. `propose` requires `params.fact`; optional `params.type` (valid: `"insight"`, `"warning"`, `"practice"`; defaults to `"insight"`), `params.tags`. Lifecycle: `delete` is reversible soft delete (sets tombstone), `restore` clears the tombstone. Permanent shredding is operator-only (`mpm lesson shred <id>`) and is refused on every agent surface. All lifecycle actions accept canonical `id` (alias: `lesson_id`). |
| `mpm_topics` | `create`, `search`, `link`, `unlink`, `list`, `show` | `create` requires `name`; `link` and `unlink` require `memory_id` and `topic_id`. |
| `mpm_references` | `add`, `import`, `read`, `search`, `list` | `add` ingests ONE document (`filepath`, `url` or `source` — supply exactly one); `import` ingests a CORPUS (`documents` or `manifest`). freshness surfaced as `current` `stale` `version-bound` `historical` `unknown` |
| `mpm_evidence` | `add`, `list`, `source_groups` | `add` requires `artifact_id`, `type`, `source_group` and `created_by`. `artifact_type` vocabulary is `memory`, `theory`, `decision`, `lesson`, `work`. `list` requires `artifact_id` AND `artifact_type` — neither is defaulted. `source_groups` enumerates the accepted `source_group` vocabulary. |
| `mpm_confidence` | `show`, `recompute`, `explain`, `history`, `changes`, `trend`, `quality` | `show`, `recompute`, `explain`, `history` and `trend` require `artifact_id`; `changes` and `quality` take none. |
| `mpm_context` | `read_wake_context`, `read_directives`, `proactive_recall_hint`, `query_global_rules`, `record_global_rule`, `retire_global_rule`, `promote_to_global`, `route`, `recent_activity`, `contextual_candidates`, `contextual_selection`, `contextual_materialization` | `read_wake_context` accepts `params.projection: "compact"` and the optional pair `pigeonhole_project_id` + `pigeonhole_address` (both or neither) for the bounded correspondence hint. `record_global_rule` and `retire_global_rule` require `confirm (true)`; `promote_to_global` requires `confirm (true)` and `memory_id`. The compact MCP wrapper publishes a smaller vocabulary for this tool — it adds `write_handoff` and `read_handoff`, and omits `retire_global_rule`, `promote_to_global`, `recent_activity` and the three `contextual_*` diagnostics; the canonical protocol says which surface it is talking about. |
| `mpm_skills` | `save`, `read`, `list`, `delete`, `promote_to_global`, `workshop`, `files`, `read_file`, `verify` | `workshop` requires `mode` (`form` | `refine`) and `decision_model.boundary` (`procedure` | `judgment` | `knowledge`); the four `decision_model` axis scores must be within 0..5. `refine` mode also requires `change_type` and `intent` (the existing skill's name). `task_context`, `workflow_description`, `failure_recovery`, `recent_actions` and `evidence` are size-capped, not required. The read-only package actions take `skill_id`, or `name` AND `version` (a name alone is refused); `read_file` also takes a PACKAGE-RELATIVE `path` (never a filesystem path) and optional `offset` / `limit` (lines), `max_bytes` (bytes) and `raw` (base64). Import and export are CLI-only — no agent-facing action accepts a filesystem path. |
| `mpm_wakes` | `schedule`, `check`, `check_pending_event`, `list`, `digest`, `resolve`, `upsert_task`, `list_tasks`, `delete_task` | `resolve` requires `wake_id` and `reason` (`reconciled`, `obsolete`, `superseded` or `already_satisfied`). It retires only the agent-owned kinds (notification, cascade, cron); a scheduler-owned or unknown kind is refused with status `not_a_wake`, and a row whose metadata is present, non-empty and not a parseable JSON document is refused with status `corrupt_metadata` — the agent may not retire it and the row is left untouched. |
| `mpm_work` | `create`, `list`, `show`, `update`, `complete`, `cancel`, `history`, `note`, `reopen`, `archive`, `unarchive`, `resolve_contradiction` | `complete` requires `work_id`; host session termination does NOT auto-trigger. `archive` and `unarchive` also require `work_id`; they move the item out of and back into the active list without deleting its ledger. |
| `mpm_assignment` | `inbox`, `show`, `history`, `tree`, `deliver`, `acknowledge`, `accept`, `refuse`, `claim`, `renew`, `start`, `complete`, `delegate`, `cancel`, `note`, `record-review`, `handoff` | The **agent-facing half** of Continuity 001. The writes that move an assignment present that assignment's current `claim_epoch` in `params.epoch`, and a stale epoch is refused; `delegate` and `note` do not move a state and take no epoch. Creating a project identity, creating a root assignment and recording an operator approval are **absent** from this tool and are reachable only through the operator's own CLI verbs (`mpm assignment create-project`, `mpm assignment create-root`, `mpm assignment record-approval`) — no payload field, including `confirm=true`, unlocks any of them. `delegate` fixes a reviewer's target through `params.payload.review_target`. |
| `mpm_resolve` | (no `action`) | `uri: mpm://...` |
| `mpm_blob_read` | (no `action`) | `id`, `offset`, `max_bytes` |
| `mpm_blob_search` | (no `action`) | `id`, `query` |
| `mpm_memory` action=`challenge` | `memory_id`, `evidence` | Weaken a memory; creates a pending theory contesting it. Companion: `restore_challenge` action undoes. |
| `mpm_retrieval_diagnose` | (no `action`) | `query`, `limit`, `collection`, `scope`, `trace` |
| `mpm_system` | `gc_run`, `compact`, `health_check`, `migrate`, `query_audit_log`, `list_clusters`, `snooze_cluster`, `unsnooze_cluster`, `resolve_cluster`, `annotate_cluster`, `critic_findings`, `event_ingest`, `event_counters`, `compaction_wake_status`, `compaction_wake_dispose` | `compact` drains raw memories into LESSON PROPOSALS, not into trusted lessons: the memories it reads are agent-writable, so a derivation needs operator review. `lessons_created` is always 0 — read `proposals_created` and `proposal_ids`. An operator promotes a derived lesson with `mpm lesson promote <id>`. `unsnooze_cluster` undoes a `snooze_cluster`. `compaction_wake_status` is the fixed-Omega read-only pressure gauge plus recent `cron:epistemic-compaction` wake inventory; `compaction_wake_dispose` retires a stale (>24h) compaction wake without compacting or runs one bounded `force=false` drain with a durable replay-safe receipt (fixed identity; no override). |

Companion standalones (transport-namespace may differ per host):

- `mpm_log_to_changelog` (`fact`, `commit_hash`, `tags`, plus optional `confirms_lesson_id`/`confirms_decision_id`/`confirms_theory_id` and `contradicts_lesson_id`/`contradicts_decision_id`/`contradicts_theory_id` for explicit epistemic assertions — see `docs/library/epistemic-confirmation.md`)
- `mpm_request_review` (`components`, `prompt`)

# Maintenance

Edit the canonical managed block above to change what every host
learns. Then run the render script to propagate. Drift detection
tests fail if the rendered output and the checked-in artifacts
diverge.

## Instruction budget policy

**Instruction budgets are optimisation safeguards, not correctness
constraints. Essential capability discovery and operational guidance
must never be omitted merely to satisfy an arbitrary size ceiling.**

The managed block exists to improve *total* agent efficiency, not to
minimise its own token count. A slightly longer instruction that
prevents repeated searches, unnecessary tool calls, incorrect
conclusions, or rediscovery of information MPM already holds is
strongly net-positive: each avoided misfire costs far more context
than the instruction ever will. An agent that concludes "MPM does not
have this documentation" because nothing told it references are a
separate subsystem will spend a long time re-deriving what is already
stored.

**What the always-on surface owes an agent.** The managed block is
delivered into *every* system prompt, so its cost is paid on every
turn, by every agent, forever. That is the constraint that made
contract `4.0.0` (2026-10-28) replace the 11,225-byte prose contract
with a 2,688-byte behaviour matrix: the ten prose responsibilities
were a good contract and a bad *always-on* surface.

**What the always-on surface does not owe.** The elaboration behind
each commitment. That lives in
[`mpm-agent-protocol.md`](./mpm-agent-protocol.md), which the block
names by path. The architecture is deliberately layered:

| Layer | Content | Cost |
|---|---|---|
| the managed block (always on) | the behaviour matrix, the persistence trigger, the uncertainty rule, the handoff contract, the wake/recovery path | paid every turn |
| the canonical protocol (on demand) | the full behavioural contract, maintenance semantics, recovery procedures, freshness rules | paid when the agent reads it |
| the tool-reference stability contract (in this file) | the per-tool action enums and required params | paid when the agent reads it |

The line between the layers is a judgement, and it is made on one
question: **would an agent that never opens the deeper layer get the
behaviour wrong?** If yes, the rule belongs in the managed block. If
no — because the deeper layer is consulted precisely when the agent
needs it — the rule belongs behind the pointer.

The current limits are **3,100 bytes and 460 words** for the
host-neutral canonical block. They are **maintainability warnings and
review triggers**, not budgets to optimise against:

* Do **not** remove useful guidance, compress an instruction until it
  is ambiguous, or sacrifice discoverability to stay under a ceiling.
* If an essential instruction genuinely needs the room, raise the
  ceiling. Say so in review. Do not mutilate the instruction instead.
* If the block is already correct and verbose, tighten the *wording* —
  that is a legitimate improvement. What is not legitimate is
  deleting a capability to buy headroom.

What the ceilings do still guard is **accidental** growth: duplicated
sentences, restated tool documentation, and mechanical reformatting
that balloons a one-line change. Those are the regressions a size
gate catches cheaply, and `test_render_managed_blocks.py` carries that
coverage (byte ceiling, word ceiling, duplicate-sentence detection,
and per-invariant concept anchors).

This policy governs every supported host: all adapters render from this
one canonical block, so it applies uniformly, and to the copy/paste
examples and README rendered from it.

## Updating the managed instructions

1. Edit the canonical managed block above.
2. Update the copy/paste examples at the top of this file to
   match the new canonical block (the render script verifies them
   byte-for-byte; it does not rewrite the surrounding prose).
3. Update the behavioural protocol
   ([`mpm-agent-protocol.md`](./mpm-agent-protocol.md)) if the
   underlying contract changed.
4. Run `python3 scripts/render_managed_blocks.py` to regenerate
   the host template snippets.
5. Run `python3 scripts/render_managed_blocks.py --check` for an
   idempotency assertion (no install required for verification).
6. Run `make test` (or the relevant Go test target) to cover the
   full parity + clean-install + cross-adapter test surface.

## Ownership rule

The render script's output is the **only** source of truth for the
text inside each host's managed section. Do not hand-edit the per-host
`templates/*.snippet` files or any installed persistent-file block —
those changes will be lost on the next render or install. If the
canonical block needs to change, edit it in this file.

Host-specific instructions (file paths, scope choices, hook wiring,
recovery notes) belong in the per-host adapter's header/footer
sections, **outside** the canonical managed block. Add or change
those directly in `scripts/render_managed_blocks.py` (the
`ADAPTERS` table carries per-host `header` and `footer` strings).

# Versioning

This file's top-of-file HTML comment carries the **managed-instruction
contract version**:

```
<!-- mpm_agent_integration_version: MAJOR.MINOR.PATCH -->
```

The version pins the contract that adapters render into each host's
managed section. It is independent of the MPM software release
version (e.g., `v0.1.0-alpha-final`). Parity byte-for-byte remains
the authoritative drift detector; the version marker is a coarse
signal for downstream adapters that want to pin to a known contract
shape.

## When to bump

- **patch** (1.0.0 → 1.0.1) — typo fixes, comment clarifications,
  formatting, prose tightening; no semantic change to the rendered
  contract. Example: fixing a wording glitch inside the canonical
  block.
- **minor** (1.0.0 → 1.1.0) — additive — new optional tool/param
  documented in the tool-reference stability contract table, new
  tool added, new host added, expanded examples; existing
  contracts still resolve under the old version.
- **major** (1.0.0 → 2.0.0) — breaking — managed-block marker
  convention changes, required field added to an existing tool,
  action rename, render-contract change that would force adapter
  re-verification. Host adapters MUST be re-verified against the
  new contract.

Bump this marker when the canonical managed block or the
tool-reference stability contract table changes in a way that
matters to consumers. The marker does **not** replace byte-for-byte
parity; the render script's `--check` mode remains the authoritative
drift detector.

### Why the current marker is `6.0.0`

It is `6.0.0` from 2026-12-24, when issue #364 aligned the managed block
with the actual host tool surfaces. The block now names the default
compact MCP tools and points non-native destinations at the supported
`mpm call <tool> --payload` fallback; the Claude Code renderer prefixes
only compact-native tools instead of publishing `mcp__mpm__mpm_*`
identifiers for tools the host does not expose. The rendered document
and render contract changed, so every adapter is re-verified and the
marker moves to `6.0.0`.

The contract was `3.0.0` from October 2026, when the managed block was
replaced wholesale by an inheritance-oriented contract: ten prose
responsibilities in place of the previous seven invariants.

It was `4.0.0` from 2026-10-28, when the managed block was replaced
wholesale again — this time by the **compact behaviour-matrix** block.
Two things changed at once, and both are major-bump criteria:

1. **The rendered block is a different document.** The ten prose
   responsibilities are gone from the always-on surface. They are not
   gone from the *contract*: each one is carried by the canonical
   behavioural protocol, and the compact block names the operational
   core — the behaviour matrix, the persistence trigger, the uncertainty
   rule, the handoff contract, and the wake/recovery path. The protocol
   is reachable from the block by path, so the detailed commitments are
   one read away rather than permanently in the system prompt.

2. **The block now enumerates nine write destinations and their
   actions.** Contract `3.0.0` was "deliberately behavioural rather than
   enumerative": it named only the tool it invoked (`mpm_context`, with
   `read_wake_context`) and left the per-tool action catalogue to
   `mpm_help` discovery. `4.0.0` replaces that with an explicit
   behaviour matrix, because the agent's most expensive mistake on this
   substrate is writing the *wrong kind of artifact* — a fact where a
   decision belonged, a theory where a lesson belonged. Naming the
   destination costs about 130 tokens and removes the guess.

This is a **major** bump, not a minor one. A minor bump means
"existing contracts still resolve under the old version"; they do not
here — the rendered block an adapter installs is a different document,
so each adapter must be re-verified against the new contract, which is
exactly the major-bump criterion. The MPM **product** version did not
move with it: this marker versions the behavioural contract, not the
software, and changing the text agents read is not a release of the
binaries.

It was `5.0.0` from 2026-10-30, when the **lesson trust boundary**
changed the lesson surface's contract. Two things changed at once, and
both were major-bump criteria:

1. **An action was renamed.** `mpm_lessons` action `save` is now
   `propose`. The old action is refused at the execution point on every
   agent surface — a lesson is trusted on arrival and the lesson surface
   has no pending state — so an agent that still sends `save` does not
   get a lesson; it gets a refusal. No payload field unlocks it, because
   a value the caller supplies is not operator intent. The
   tool-reference stability contract table carries the new name.

2. **A new state exists.** A proposal is a PENDING artifact in its own
   table, invisible to every trusted read path until an operator
   promotes it with `mpm lesson promote <id>`. The compaction drain
   matches: it records its synthesis as a proposal, so `lessons_created`
   is always 0 and the result is read from `proposals_created` and
   `proposal_ids`.

Both are breaking. A host adapter verified against `4.0.0` resolves a
different document, and an agent that sends `save` receives a refusal
rather than a lesson. That is the major-bump criterion exactly — "action
rename, render-contract change that would force adapter re-verification"
— so the marker moved to `5.0.0` and every host adapter had to be
re-verified against the new contract. The MPM **product** version did
not move with it, for the same reason as before: this marker versions
the behavioural contract, not the software.

## Installed-block provenance (added at install time)

An installed managed block records where it came from. Immediately after
the inner `<!-- BEGIN MPM MANAGED BLOCK -->` marker, the installer
writes one HTML comment whose fields are:

| Field | Meaning |
|---|---|
| `version` | the MPM **product** version of the build that wrote the block |
| `commit` | the exact **source commit** that build was made from |
| `protocol` | the behavioural protocol version — the `mpm_agent_integration_version` declared by this file |
| `applied` | the UTC moment the block was last applied or updated |

The comment's exact text is **not reproduced here on purpose**. This
file is the single source of truth for the exact agent-facing
instruction text, and it is guarded against carrying per-install
metadata — a per-build commit SHA or a timestamp baked into it would
make every byte-parity gate drift on every build, and a literal example
of the comment would put that metadata one copy-paste away from every
host. The rendered form is documented in
`agent_installation/README.md`, which is where the managed-block
convention lives. The mechanism itself is
`scripts/block_provenance.py`, and the prefix it emits is
`block_provenance.PROVENANCE_PREFIX`.

The `protocol` field carries the `mpm_agent_integration_version` from
the top of this file. It is **independent** of the product version: it
versions the behavioural contract, not the software, and the two move
on separate schedules. Neither is ever substituted for the other.

The product version and the source commit come from the environment
(`MPM_BUILD_VERSION` / `MPM_BUILD_COMMIT`), which `install.sh` and
`make refresh-installed` both export from the canonical build script
(`scripts/build-provenance.sh`). An adapter installer run on its own —
outside a build — may establish neither, and then it writes `unknown`
rather than claiming a version it cannot establish. It does not erase an
established value either: when the behavioural text is unchanged, the
value the block already carries is kept.

**The comment is not part of the canonical text.** It is per-install
metadata layered on top of it, and that is deliberate: the drift gates
(snippet, copy/paste, README, installed-drift) normalise the provenance
comment away on both sides of their comparison, so they still compare the
behavioural text — which is what they are about — byte for byte.

**The timestamp records the last change, not the last run.** It is
preserved when the version, the commit, the protocol version and the
behavioural text are all unchanged, and refreshed whenever any of them
changes. Re-running the installer with the same version, commit and
instructions is a genuine no-op: same bytes, same timestamp, no new
backup. (The same rule already governed the `<!-- generated: ... -->`
line.)

The mechanism lives in `scripts/block_provenance.py` and is shared by
every host adapter, so the convention is identical across all of them.