# mpm-opencode

OpenCode plugin that wires MPM's cognitive substrate in as **17 typed
tools** (a curated subset of the full MPM Registry).

## Host lifecycle surface

OpenCode is the officially supported agent host for this release. The plugin
uses the **OpenCode 2 plugin API** (`@opencode/plugin`, `Plugin.define` +
`ctx.tool.transform`); the lifecycle surface is OpenCode's own, not another
host's:

| Behaviour | OpenCode 2 surface |
|---|---|
| Wake context delivered before the first model turn | `ctx.session.hook("context")` → push into `output.system` |
| `MPM_PROVENANCE_*` env vars for shell-spawned `mpm call` | `ctx.shell.hook("create.before")` |
| Provenance on every programmatic tool call | `callMpmWithProvenance` (per-call env) |
| Session End ≠ Claimed Complete (semantic contract) | Use `mpm_work complete` explicitly |

The plugin provides **automatic wake context injection** at session start (via
`ctx.session.hook("context")`) and **provenance tracking** for all MPM calls
(via `ctx.shell.hook("create.before")` and per-call env vars).

> **Naming.** `experimental.chat.system.transform` and `shell.env` are the
> **OpenCode V1** hook names. The V1 implementation is retained at
> `src/index.ts` as a historical reference only; it is not loadable by
> OpenCode 2. The loadable plugin is `src/index.v2.ts`, and the hook names
> above are the ones it actually registers.

## Coverage

**17 OpenCode tools registered**, in two layers:

| Layer | Count | Source |
|---|---|---|
| Unified Domain Tools ("Fat RPC") | 14 | `src/index.v2.ts` (hand-written) |
| Standalone tools | 3 | `src/index.v2.ts` (hand-written) |

### 14 Domain Tools

The 14 Domain Tools cover the **core cognitive surface** exposed by this
adapter. The current MPM Registry exposes every tool plus the
Registry entries + the `mpm_help` discovery closure registered via
`cmd/mpm-mcp`), so this adapter is a hand-curated 17-tool subset.
Tools in the full registry not registered here (`mpm_work`,
`mpm_orientation`, `mpm_pigeonhole`, `mpm_assignment`, `mpm_resolve`,
`mpm_blob_read`, `mpm_blob_search`) remain reachable via the canonical
`mpm call <tool> --payload '<json>'` CLI fallback.

The host's native `search` indexes only this adapter's 17 tools, so it
will not find the tools in that list. Discover them with
`mpm call mpm_help --payload '{"action":"list"}'`, then
`mpm call mpm_help --payload '{"action":"show","params":{"tool":"<name>"}}'`.
For `mpm://` pointers: `mpm_resolve` handles memory/work/lesson/theory/blob;
decision pointers use `mpm_decisions` `show`; handoff pointers use
`mpm_handoff` `read`.
Each registered Domain Tool dispatches on an `action` enum with
free-form `params`:

> The default initial MCP surface that hosts receive at session start
> is the compact 3-tool surface (`mpm_memory`, `mpm_context`,
> `mpm_help`); `MPM_EXPOSE_ALL_TOOLS=1` in the MCP env block restores
> the full registered MCP surface. The OpenCode plugin's typed tools
> (`mpm_handoff`, `mpm_scratchpad`, etc.) are exposed
> directly regardless of the MCP filter because the OpenCode plugin
> registers its own typed tools via OpenCode's plugin API, not via
> `mpm-mcp`'s `tools/list`.

| Domain | Actions |
|---|---|
| `mpm_memory` | save, query, show, delete, restore, reinforce, weaken, snooze, set_weight, patch, promote, review, synthesize, challenge, commit_milestone |
| `mpm_handoff` | write, read, list, shred | (also reachable on the default compact MCP surface as `mpm_context action=write_handoff` / `read_handoff`) |
| `mpm_scratchpad` | flush, read, discard, promote |
| `mpm_wakes` | schedule, check, check_pending_event, list, digest, upsert_task, list_tasks, delete_task |
| `mpm_theories` | propose, resolve |
| `mpm_lessons` | save, search, list |
| `mpm_decisions` | record |
| `mpm_topics` | create, search, link |
| `mpm_references` | add, search, list |
| `mpm_evidence` | add, list |
| `mpm_confidence` | show, recompute, explain, history, changes, trend, quality |
| `mpm_context` | read_wake_context, read_directives, proactive_recall_hint, query_global_rules, record_global_rule, promote_to_global, route |
| `mpm_skills` | save, read, list, delete, promote_to_global |
| `mpm_system` | gc_run, compact, health_check, migrate, query_audit_log, logs, list_clusters, snooze_cluster, resolve_cluster, annotate_cluster, compaction_wake_status, compaction_wake_dispose |

All 14 share the same `args` shape:

```ts
{
  action: string,            // required — which operation to run
  params?: Record<string, any> // optional — free-form, schema lives in mpm
}
```

### 3 Standalone Tools

These have their own narrower schemas (action dispatch is the wrong shape — they ARE the action):

| Tool | Purpose |
|---|---|
| `mpm_retrieval_diagnose` | Per-node diagnostic breakdown of a query (Base FTS Match, Reuse Count, Last Retrieved, Success Count). Layered on top of `mpm_memory/query` without altering ranking. |
| `mpm_log_to_changelog` | Self-report agent work tied to a git commit SHA. |
| `mpm_request_review` | Concurrent multi-component review. |

## Architecture

This is a **lightweight adapter**, not a port of the legacy 77-tool plugin.

> History: `src/index.ts` is the OpenCode V1 implementation
> (`@opencode-ai/plugin`, `tool({...})` hooks). OpenCode 2 cannot load it
> regardless of registration, and the V1 SDK is no longer resolvable from
> npm; it is kept as the historical reference for the tool surface. The
> loadable implementation is **`src/index.v2.ts`** — the V2 plugin API
> (`@opencode/plugin`, `Plugin.define` + `ctx.tool.transform`) — compiled
> to **`dist/index.v2.js`**, which is what the agent-visible table above
> describes.

```
┌──────────────┐   {action, params}     ┌──────────────────┐
│  OpenCode 2  │ ─────────────────────► │  mpm call <tool> │
│ editor.add() │ ◄───────────────────── │  --payload <json>│
└──────────────┘   JSON envelope         └──────────────────┘
```

Each tool is a thin transport shim that stringifies its payload and spawns `mpm call <tool> --payload '<json>'` as a subprocess. The mpm backend owns:
- Schema validation per action
- SQLite persistence
- Cross-domain invariants (e.g., what happens when a `mpm_lessons/save` cites a `mpm_memory` id)
- The FTS5 + semantic retrieval pipeline
- The scheduled wake / cognitive substrate infrastructure

The plugin deliberately holds **no domain logic** — no LLM calls, no caching, no state. It's an honest thin shim.

## Boot-time health check

On plugin initialization, the plugin pings `mpm call mpm_system action:health_check` with a **2s timeout**. If the ping fails or the response reports degraded scheduler/DB state, the plugin emits a loud warning to the OpenCode boot log:

```
⚠ mpm-opencode BOOT WARNING: mpm health check failed
  reason: spawn failed: spawn mpm ENOENT
  check that mpm exists and is healthy.
  tools will fail-open on each call until mpm is reachable.
```

This is a defensive boot hook: the plugin refuses to be silently broken. The check fires loud on every OpenCode restart so the operator sees it. Per-call failures still fail-open (each tool returns a soft error envelope) so a transient mpm blip doesn't kill the turn.

Triggers DEGRADED on:
- spawn / timeout / parse failure
- `payload.ok === false`
- `payload.scheduler.state !== "ok"`
- `payload.scheduler.last_status === "error"`

## Hooks: Wake Context & Provenance

### `ctx.session.hook("context")` — Wake Context Injection

This hook runs as part of OpenCode's chat-prompt preparation for each model request. Retrieval and delivery are separate: the first applicable request calls `mpm_context.read_wake_context` with `format: "system-prompt"`, validates and caches the text for that `sessionID`; every rebuilt `output.system` array then receives that cached text exactly once (after tool results and on later turns too).

- Retains one successfully cached initial snapshot per host-process session lifecycle; delivers it on every applicable model request. A cache hit still pushes into the current array and does not re-read the substrate.
- Up to three failed retrieval attempts are retried on later applicable requests. The cache is process-local: a full OpenCode restart retrieves a fresh snapshot. The snapshot is not live substrate state; use the existing tools for current information.
- **Handoff transport ambiguity.** `read_wake_context` may consume an unread handoff before its response reaches the plugin. If that response is lost or times out, the retry snapshot can be missing the dedicated `**Previous Session Handoff**` block even though the handoff was consumed. The durable row remains recoverable through `mpm_handoff` action `read`/`list`; contextual focus may reference it but is not guaranteed delivery of the original block. This is not exactly-once delivery across transport failures.
- This is OpenCode 2's native lifecycle surface. (The V1 plugin used the
  experimental hook `experimental.chat.system.transform`; V1 is not loadable
  by OpenCode 2 — see the naming note above.)
- The wake context includes: active mode, persona, pending work, recent memories, recent milestones, last handoff, overdue wakes, and the bounded `<available_skills>` catalogue.

### `ctx.shell.hook("create.before")` — Provenance Environment Variables

This hook sets `MPM_PROVENANCE_*` environment variables for shell commands, ensuring that any `mpm call` invoked directly from the shell (e.g., user typing commands) has proper provenance tracking. (The V1 plugin used the `shell.env` hook; V1 is not loadable by OpenCode 2.)

Variables set:
| Variable | Value |
|---|---|
| `MPM_PROVENANCE_FRAMEWORK` | `opencode` |
| `MPM_PROVENANCE_FRAMEWORK_SESSION_ID` | OpenCode `ctx.sessionID` |

Additionally, **every programmatic tool call** (via the 17 registered typed tools) includes provenance env vars via `callMpmWithProvenance`. Measured under the OpenCode V2 host (AR-001C):

| Surface | `framework_name` | `invocation_id` | Host `ses_…` id | Canonical MPM id | `model_name` |
|---|---|---|---|---|---|
| Native plugin tool call | `opencode` | set | set | set when an MPM session exists | empty |
| Wake retrieval | `opencode` | set | set | set when an MPM session exists | empty |
| Shell fallback (`mpm call`) | `opencode` | set | empty | set when an MPM session exists | empty |

The supported V2 surface does not expose a model id, so no model
attribution is claimed (`MPM_PROVENANCE_MODEL` is not emitted and
`model_name` stays empty). `MPM_PROVENANCE_PARENT_INVOCATION_ID` stays
empty unless the host exposes a true causal parent invocation.
`MPM_SESSION_ID` is process correlation metadata, not the canonical MPM
session identity; read paths never allocate a session. The host's
`ses_…` value is recorded as `tool_invocations.framework_session_id` on
native and wake calls, not on shell fallback calls;
`artifact_provenance` has its own `session_id` column and does not carry a
separate framework-session field.

These are measured limits of the host interface (F5/F15), not new identity
mechanisms. Inspect `tool_invocations` and `artifact_provenance` when exact
attribution matters.

### Framework-neutral agent orientation (Pigeonholes 003)

The OpenCode adapter does **not** derive the logical agent. It sets
provenance (`MPM_PROVENANCE_*`), which records who called; it does not
decide what project that caller belongs to.

If the operator has configured a persistent orientation for a logical
agent, the launcher may export the explicit orientation context:

| Variable | Meaning |
|---|---|
| `MPM_AGENT_ID` | the logical agent label (1..64 bytes; exact-first, unique case-insensitive fallback) |
| `MPM_AGENT_PROJECT` | an optional exact `cpj-` project id |
| `MPM_AGENT_ADDRESS` | an optional project-scoped address assertion |

These are **explicit launch context**, not provenance. `MPM_AGENT_ID` is
the same variable the substrate already uses for agent attribution, but
here it is read only when it is explicitly set: the default `mpm_cli`
attribution never selects an agent.

Do **not** derive the label from OpenCode's `mpm-worker` definition,
`ctx.sessionID`, the model, the git remote, or the lifecycle
`MPM_PROJECT_ID`. OpenCode's `MPM_PROJECT_ID` is a lifecycle-event
project identity in a different format (`pj_...`) from a different
authority, and it can never select a `cpj-` project.

The full wake context carries the resolved orientation in its typed
`orientation` field, so a session that needs to check its own mailbox
does not have to be handed a project id and an address.

**Process scope.** These variables belong to a process, not to a client or
a session. An OpenCode process serves one logical agent at a time, so the
process-level fallback is the right shape here; a server that serves
several clients must pass the agent explicitly instead.

**The operator's chosen workflow needs none of these variables.** At
session start the operator says "You are Charlie"; the agent resolves the
operator-supplied name against the registered workspace with `mpm orientation
resolve --agent Charlie --project-dir . --json` on the CLI (or `mpm_orientation`
action `resolve` with `agent_id` and `project_dir` where exposed), keeps the
resolved project and address for the session, and uses the returned retrieval
parameters with the paginated `mpm pigeonhole check` when the operator asks to
"Check". Normal capitalisation is safe: an exact registered label wins, else
a unique case-insensitive registered label returns the canonical `agent_id`;
case collisions refuse `ambiguous_agent`, unknown labels refuse `unknown_agent`,
and an unregistered directory is refused `unbound_workspace`. `mpm pigeonhole
read` is not completion or acknowledgement; acknowledge only after appropriate
ICP-001 disposition, never to clear a backlog for its own sake. A valid
outstanding commission within established operator-delegated authority is
actionable without redundant routine approval; a wake or message alone grants
no authority, and stop for missing, conflicting or exceeded authority or a
material blocker. The working directory is never an identity source, and the
label is explicit operator-supplied context, never an inference by the
substrate from the prompt, the model, `ctx.sessionID` or an earlier assignment.

This plugin's tool surface does not currently register `mpm_orientation`
or `mpm_pigeonhole`. The always-on managed block therefore names the CLI
fallbacks (`mpm orientation resolve --agent <name> --project-dir . --json`
and `mpm pigeonhole check --project ... --address ... --limit 100 --json`
with `next_cursor` pagination), which work on the CLI-only surface without
a plugin change.

**Wake-context elements.** The injected block carries the typed orientation
(or explicit `REFUSED`/`FAILED` status with its reason), the latest unread
handoff, overdue wakes, the active directive set in headline form with an
instruction to read full text via `read_directives` at bootstrap before
substantive work, and an explicit `read_failures` report whenever any
wake-context read failed. Headlines are discovery, not full instruction
text; skip a redundant read only when the full current text was already
delivered this session. When the launch has no explicit label the block
truthfully reports `missing_agent_context` instead of inventing identity; the
agent then follows the operator-provided resolver path above.

### Semantic Contract: Session End ≠ Claimed Complete

> **An OpenCode session ending does not automatically emit `claimed_complete`.**
> Only emit it when the agent explicitly closes work via `mpm call mpm_work` with `{"action":"complete","params":{"work_id":"..."}}`.

A session ending is a lifecycle event, not an epistemic one — the agent may have been interrupted, hit a timeout, or simply run out of context. Emitting `claimed_complete` on session end would silently undo the verification model.

The correct pattern:
```
OpenCode starts
    ↓
MPM wake context injected into session (via system.transform hook)
    ↓
OpenCode works; may record evidence via mpm call tools
    ↓
OpenCode explicitly calls: mpm call mpm_work --payload '{"action":"complete","params":{"work_id":"xyz"}}'
    ↓
MPM emits WorkEventTypeClaimedComplete
    ↓
Evidence accumulates in background
    ↓
MPM DeriveWorkVerification derives verification status
```

## What replaces

The legacy plugin (`agent-plugins/mpm-opencode-plugin` in pCloud) generated one tool per (action, artifact-type) pair — 18 tool definitions spanning memory / lessons / topics / references / wake / decisions / etc. It was bound to the **old 77-tool schema** that pre-dated the 13-aggregator collapse (2026-08-11). It is **dead code** and should be removed.

The lightweight adapter:
- 17 typed tools exposed by this plugin (a curated subset of the full MPM Registry; the legacy plugin named 18 individually: `query_long_term_memory`, `save_to_memory`, `challenge_memory`, etc. — note: `challenge_memory` is gone from the registry, use `mpm_memory` action=`challenge` instead)
- One Zod schema shape for the 14 Domain Tools (free-form `params` validated by mpm backend)
- No prompt bloat — the description strings are short, and the heavy `params` documentation lives in the mpm backend where it can be evolved without disrupting the plugin
- No domain logic — no LLM calls, no caching, no local state

## Install

The adapter ships its own installer. It performs four steps, in order:

```bash
cd ~/.mpm/agent_installation/mpm-opencode
./install.sh
```

1. **Build** the plugin payload (`npm ci` against the committed
   `package-lock.json`, then `npm run build`) into `dist/index.v2.js`,
   recording the source revision in `dist/mpm-build-provenance.json`.
2. **Stage** the payload into the runtime tree
   (`~/.mpm/agent_installation/mpm-opencode/dist/`).
3. **Register** the plugin in `~/.config/opencode/opencode.jsonc` by writing
   a `plugins` array entry that points at the plugin **package directory**.
4. **Refresh** the managed behavioural block in
   `~/.config/opencode/AGENTS.md` (delegating the content work to
   `scripts/install_agents_instructions.py`).

Then **quit OpenCode fully and start it again** — a new session is not
enough after a release switch. On a full restart the plugin registers,
emits the boot health check and delivers wake context on the first session
turn. Verify the registration, the entrypoint resolving into the active
release, a fresh-session wake fetch and the actual tool surface; the
checklist is under "Restart the host after an install or update" in
[`../INSTALL.md`](../INSTALL.md).

> **There is no symlink.** The OpenCode 2 loader resolves a *directory*
> plugin from the `plugins` array in `opencode.jsonc`; a hand-made symlink
> under `~/.config/opencode/plugin/` is not what the loader reads. The
> installer writes the JSONC entry with `scripts/jsonc_config.py`, which
> preserves unrelated plugin entries, comments and trailing commas
> byte-for-byte.

The installer is idempotent and non-destructive: re-running it refreshes the
plugin entry and the managed block without touching other plugins, other
config sections, or any text outside the managed-block markers. Use
`./install.sh --verify` to confirm the deployed payload was built from the
deployed revision, and `--uninstall` to reverse it.

The plugin reads `MPM_BINARY` from env (explicit per-call override)
and otherwise resolves the MPM binary deterministically via
`src/resolve-mpm-binary.ts` (canonical `$HOME/.mpm/bin/mpm` →
`$HOME/.local/bin/mpm` → last-resort `command -v mpm`). The resolved
absolute path is used by every subprocess invocation — boot health
check, tool calls, wake-context fetch — so the integration does not
depend on `$PATH` being sane in the OpenCode runtime env. The
`MPM_WORKSPACE` env defaults to `$HOME/.mpm` (computed by
`src/workspace.ts`).

The managed behavioural block is **required** for the agent to honor the MPM
persistent-state, skill-discovery, and handoff invariants. The plugin wires
wake-context injection automatically via `ctx.session.hook("context")`; the
AGENTS.md managed block delivers the rest of the protocol.

## The isolated reviewer agent

A review subagent runs in a child session with the parent's tool surface.
On 2026-11-15 a review subagent wrote a memory into the operator's
**live** MPM database through the `mpm_memory` tool, against an
explicit instruction not to touch it.

The reviewer definition is a FRAMEWORK PERMISSION definition, not an
operating-system boundary.

**1. The tool catalogue is DEFAULT-DENY.**
[`mpm-reviewer.md`](templates/agents/mpm-reviewer.md) denies
`action: "*"` for `resource: "*"`, and re-opens only the READ tools the
reviewer needs (`read`, `grep`, `glob`, `list`). An omitted permission rule
is not a closure, and a default deny makes the omission safe — a capability
the host adds later is closed on arrival.

**2. Everything that changes state is CLOSED.** No `write`, `edit`, `patch`,
shell, code execution, browser, network tools, subagents or MPM substrate
tools. That is what the agent framework enforces, and it is what keeps a
reviewer from rewriting the record it reviews.

**3. The install FAILS CLOSED.**
`mpm-opencode/scripts/install_reviewer_agent.py` parses the canonical
template, checks its **policy** (the default deny, the read allows, every
closed capability and every MPM tool), and **refuses** a definition that
does not satisfy it. It writes the copy atomically with mode `0600`, reads
it **back**, compares it byte-for-byte with the template, checks its policy
again, and exits **non-zero** if any of that fails.

**What MPM does NOT do.** MPM does not sandbox the reviewer. There is no
bubblewrap, no user or network namespace, no containment mount, no
`sandbox_exec` tool and no inference sidecar: those were removed. The
reviewer is an ordinary child process with the operator's environment, and
the agent framework plus the deployment environment (a container, a
dedicated user, a virtual machine) are where isolation belongs. An agent
with the operator's operating-system permissions can reach what the
operator can reach; MPM does not claim otherwise.

**Migration.** An environment that still exports the removed containment
variables (`MPM_OPENCODE_SIDECAR_KEY`, `MPM_OPENCODE_SIDECAR_UPSTREAM`,
`MPM_OPENCODE_SIDECAR_MODEL`, `MPM_OPENCODE_REVIEWER_KEY`,
`MPM_OPENCODE_PLUGIN`) is refused with a diagnostic naming them, until the
operator removes them or sets `MPM_CONTAINMENT_REMOVED_ACK=1` for one
transitional release.

**The evidence.** The installer refuses a definition that does not satisfy
the policy, and `agent_installation/tests/test_opencode_install.py` covers
the install flow.

## Verification

```bash
# Plugin loaded? List its typed tools in an OpenCode session:
#   :tools — expect 17 tool registrations named `mpm_*`
#   (the OpenCode adapter registers the bare canonical names — there is no
#    `mpm__` prefix; that prefix belongs to hosts that namespace MCP tools)

# AGENTS.md has exactly one managed block:
grep -c '<!-- BEGIN MPM-MANAGED SECTION:opencode-instructions -->' \
  ~/.config/opencode/AGENTS.md
# expect: 1

# Tool count — 17 typed tools registered by this adapter:
opencode # then :tools — count entries named `mpm_*`

# End-to-end via the plugin's exposed tool (in OpenCode):
#   "use mpm_memory action=save to remember that mpm-opencode integration smoke test passed"
mpm recall --semantic "mpm-opencode integration smoke test"
```

## Uninstall

```bash
~/.mpm/agent_installation/mpm-opencode/install.sh --uninstall
```

This reverses both halves of the install in one pass:

- **Config** — removes MPM's entry from `~/.config/opencode/opencode.jsonc`,
  including every historical shape (package directory, `dist/index.js` file
  url, the legacy hyphenated `opencode`-`mpm` form). Unrelated plugin
  entries, other config sections, comments and trailing commas are
  preserved; MPM's key is removed entirely only when it is left empty.
- **Instructions** — strips the managed block from
  `~/.config/opencode/AGENTS.md`, covering both the current
  `opencode-instructions` block and any legacy `MPM-MANAGED SECTION`
  block (without the `:opencode-instructions` suffix). If the file would
  be empty afterwards it is unlinked.

A backup is written before any mutation, and **text outside the managed-block
markers is never touched** — a user's own AGENTS.md content survives.

The installer's uninstall covers the **user** scope. For a **project**-scope
managed block, repeat the instruction step explicitly:

```bash
python3 ~/.mpm/agent_installation/mpm-opencode/scripts/install_agents_instructions.py \
    --scope project --target <project>/AGENTS.md --uninstall
```

## Build

```bash
npm ci        # preferred on a fresh checkout — uses the committed package-lock.json
# or:
npm install   # acceptable fallback if the lockfile is missing or out of date
npm run build
```

The build emits `dist/index.v2.js` (the V2 runtime payload) plus
`dist/index.js` (the historical V1 build, not staged) and `.d.ts`
declarations. **Registration does not go through `main`/`exports`:**
OpenCode 2 resolves a directory plugin by looking for a root-level
`server.*` / `index.*` module inside the registered DIRECTORY — it never
consults package.json, and a directory registered without such a root
entry is dropped *silently* (no warning; the plugin registry stays
all-builtin). `[adapter]/server.js` is that root entry: a one-line shim
re-exporting `./dist/index.v2.js`.

Registration shape (`~/.config/opencode/opencode.jsonc`, written by
`install.sh` via `scripts/jsonc_config.py`, JSONC-safe and idempotent):

```jsonc
{
  "plugins": [
    "file:///home/v/.mpm/agent_installation/mpm-opencode"
  ]
}
```

Before 2026-09-17 the namespace was the legacy `opencode`-`mpm`
hyphenated form; from 2026-09-17 through 2026-10-16 the installer registered
`file:///.../mpm-opencode/dist/index.js` — a FILE url, which OpenCode 2
refuses ("configured plugin path must be a directory") under an old
config schema and elsewhere drops silently. Both shapes are migrated to
the package directory on install and rejected by `--verify`.

## Verification tooling notes

The SDK specifier `@opencode/plugin` is provided by the OpenCode 2
loader itself (aliased for directory plugins) — no node_modules needed
to load. The ambient types in `src/opencode-sdk.d.ts` exist so `tsc`
can typecheck without vendoring the SDK; the runtime contract is pinned
by the isolated harness test, not by types. Note also that the V1 SDK
(`@opencode-ai/*`) is no longer resolvable from the npm registry, which
is why the historical source must not anchor the build.

## Manual smoke test

```bash
npm install && npm run build

# Offline check — needs the SDK resolvable in a sibling node_modules
# (the OpenCode 2 loader aliases this specifier for directory plugins):
NODE_PATH=$HOME/.opencode/node_modules node --input-type=module -e '
const { default: plugin } = await import("./server.js");
let added = 0;
await plugin.setup({
  tool: { transform: async (fn) => fn({ add: () => added++ }) },
  shell: { hook: async () => {} },
  session: { hook: async () => {} },
});
console.log("tools registered:", added);  // → 17
'
```

Expected: `id=mpm-opencode`, `tools registered: 17` (silent on a healthy
machine; emits BOOT WARNING on a broken mpm install). The authoritative
runtime check is the isolated plugin-host run — the only check that
proves runtime loading under a real OpenCode 2 server:

```bash
cd /tmp/opencode && opencode run --standalone --auto 'list your available mpm_* tools'
# the session must see mpm_memory/mpm_context/... and turning on at least
# one mpm tool call must land in mpm's tool_invocations table with
# framework_name=opencode. Against a RUNNING OpenCode service also:
opencode api GET /api/plugin
# must list a non-builtin plugin (an all-builtin result = NOT loaded).
```
