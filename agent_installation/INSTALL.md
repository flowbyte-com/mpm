# MPM Agent Integration Installation

> **Audience:** operators wiring MPM into a supported agent host.
> **Not this document:** the *orientation* overview is in
> [`README.md`](./README.md). The *behavioral* contract is in
> [`mpm-agent-protocol.md`](./mpm-agent-protocol.md). Host-specific deep
> dives (validation evidence, host quirks, recovery details) are in each
> host's own README or SKILL.md.

This document covers:

- Prerequisites (one MPM install, one DB)
- Per-host installation: what gets installed, exact commands, verification, uninstall
- Scope choices (user-level vs project-level) where they apply
- Host-specific caveats and recovery paths
- Updating existing installations
- Troubleshooting
- Safety / configuration preservation

---

## Installing MPM from an agent

> **OpenCode, Claude Code and Hermes are the officially supported agent hosts for
> this release.** If you are an agent reading this inside one of those hosts, use
> that host's section below plus the discipline in this section. If you are
> running inside another host, **fail closed** — see
> [If no adapter exists for your host](#if-no-adapter-exists-for-your-host).

### The procedure

1. **Discover, do not invent.** Look for an existing adapter before writing
   anything:

   ```bash
   ls agent_installation/
   ```

   `agent_installation/` is reserved for hand-reviewed, version-controlled
   integrations shipped with this repository. **Never scaffold a new adapter
   directory, never fabricate a plugin, and never write files under
   `agent_installation/`** — an auto-generated integration is exactly the
   kind of side-effect that pollutes the source tree and cannot be audited.
   If no adapter exists for your host, see
   [If no adapter exists for your host](#if-no-adapter-exists-for-your-host).

2. **Install MPM itself** (one install, one database). The canonical root is
   `~/.mpm`; see [`docs/INSTALL.md`](../docs/INSTALL.md) for the runtime
   reference and `docs/INSTALL.md` §5 for the path cheat sheet.

3. **Install the host adapter.** For OpenCode:

   ```bash
   cd ~/.mpm/agent_installation/mpm-opencode && ./install.sh
   ```

   The adapter builds the plugin payload, registers it in
   `~/.config/opencode/opencode.jsonc`, refreshes the managed
   behavioural block in `~/.config/opencode/AGENTS.md`, and installs the
   **isolated reviewer agent** at
   `~/.config/opencode/agents/mpm-reviewer.md`.

   The reviewer definition is MPM-owned state, refreshed from the
   canonical template on every install. It is what keeps a **review
   subagent** away from the production substrate: the reviewer's
   isolation is enforced by permission rules in that definition, so an
   installation without it would leave a review subagent with the
   parent's tool surface. See
   [`README.md`](./README.md#the-isolated-reviewer-agent).

4. **Never overwrite user working instructions.** Before touching
   `AGENTS.md`, inspect it. The installer preserves everything outside the
   managed-block markers; if the target has a malformed or partial managed
   section, follow the adapter's fail-closed behaviour rather than
   repairing it destructively.

5. **Verify behavioural adoption.** The installation is incomplete if the
   plugin exists but the agent's persistent instruction file does not
   contain the MPM contract. For a fresh session, confirm at least:

   ```text
   wake context delivered before the first model turn
   durable persistence instruction present
   handoff instruction present
   recovery/fallback instruction present
   ```

   The [OpenCode section](#opencode) below carries the exact commands and
   a verification block that exercises these paths.

6. **Verify idempotency.** Run the installation operation twice. The second
   run must not duplicate managed sections, overwrite user instructions,
   duplicate PATH entries, create duplicate configuration entries, or
   corrupt existing MPM state. The installers are written to preserve user
   content and manage only their own sections; use them rather than
   replacing them with ad-hoc edits.

7. **Verify safe failure behaviour.** If the integration cannot be used,
   report the missing prerequisite clearly and identify what must be fixed.
   **Failure must never destroy existing user files or databases.** Do not
   silently continue with a half-installed integration.

### The architecture-idempotency contract

Re-runs must not reintroduce deprecated architecture patterns, on first
install or on any re-run:

- **The retired session-boundary tool** — the single "session" tool that
  predates the split is retired. The current session-boundary surface is
  `mpm_handoff` (write/read/list/shred) and `mpm_scratchpad`
  (flush/read/discard/promote). A re-run must not produce any tool
  manifest, instruction snippet, or config file that references the
  retired name. This is **enforced, not merely advised**: the repository's
  drift guard (`TestNoRetiredMpmSessionReferences` in
  `cmd/mpm/template_drift_test.go`) fails the build if the retired name
  reappears in an installed surface or in the operational documentation.
- **Legacy Python MCP shims** — there is no Python wrapper layer between
  the host and `mpm-mcp`. A re-run must not recreate any `mpm_*.py` shim
  files or wrapper scripts under `agent_installation/`, the user's config
  directory, or anywhere on the resolved tool path.
- **Split-tool violations** — `mpm_handoff` and `mpm_scratchpad` are
  independent tools. Do not collapse them into a single "session" tool and
  do not write instruction text that presents them as a unified surface.
- **Shell rc mutation** — re-runs must not touch `.bashrc`, `.zshrc`,
  `.profile`, or any shell startup file. The `~/.local/bin` symlinks
  created on first install are the durable PATH surface.

Verify by grepping the installed instruction files for the failure modes
that can actually reach a user's file:

```bash
grep -rE 'python.*mcp.*shim|session\.py|mpm_handoff_scratchpad' \
    agent_installation/ "$HOME/.config/opencode" 2>/dev/null

# expected: no matches (or matches only in passive migration warnings
# under agent_installation/ — these are documentation, not active code)
```

Surface any active (non-documentation) hit as a regression and refuse to
declare the installation complete.

### If no adapter exists for your host

There is no supported adapter for your host in this release. Fail closed:
do not fabricate a native plugin, scaffold an adapter directory, or write
any files under `agent_installation/`.

The MPM substrate itself remains fully available to any host through the
host-independent surfaces — the `mpm` CLI, `mpm call <tool> --payload
'<json>'`, and the `mpm-mcp` stdio server. What an unsupported host lacks
is the *managed behavioural block* and the host-native wake-context
delivery; see [`mpm-agent-protocol.md`](./mpm-agent-protocol.md) for the
contract those provide and the documented manual fallback.

### Source-of-truth hierarchy

When instructions disagree, use this order:

```text
1. Current running MPM/tool registry and implementation
2. The matching adapter implementation under agent_installation/
3. agent_installation/mpm-agent-protocol.md
4. This document and the rest of agent_installation/ documentation
5. README/examples
6. Historical/archive material
```

Do not use an archived audit report to override current implementation, and
do not modify runtime behaviour merely to preserve a stale document.

---

## Prerequisites

MPM itself must be installed and running before any host integration.
The host adapters in this directory are *consumers* of MPM's
machine-facing interface; they do not include MPM itself.

### What "MPM installed" means

A working MPM install consists of:

1. **Runtime binaries in `$HOME/.mpm/bin/`** (or reachable on `$PATH`):
   `mpm`, `mpm-gateway`, `mpm-mcp`, `mpm-scheduler`, `mpm-critic`,
   `mpm-telemetry` (the gateway is optional and managed through
   `mpm gateway`).
2. **A working database** at `$HOME/.mpm/src/db/mpm.db` (or wherever
   `MPM_DB_PATH` / `MPM_WORKSPACE` resolves).
3. **The `mpm-mcp` stdio server** reachable by spawning the binary
   (no separate service required — the host launches it as a stdio
   child process).

### Verify MPM is installed

```bash
# From anywhere:
mpm --version                       # binary present
mpm ops health_check                # DB reachable, no FTS5 corruption
mpm-mcp < /dev/null                 # MCP server speaks JSON-RPC
```

If any of these fail, install MPM first:

```bash
git clone https://github.com/flowbyte-com/mpm ~/src/mpm
cd ~/src/mpm
./install.sh                # full install: build + binaries + systemd user unit + lingering
mpm ops init directives             # baseline cognitive bootstrap (idempotent)
```

`~/.mpm` is the canonical root: the Git checkout and the runtime root are the
same directory, and everything MPM writes there at runtime is gitignored.

**If `~/.mpm` already exists, do not clone over it.** See
[Deciding where the source goes](#deciding-where-the-source-goes) below — it
may already be a checkout, or it may contain a database you cannot recreate.

See [Technical specification §5 (Quick Start)](../docs/SPEC.md#5-quick-start) for the full MPM-side
install procedure.

### Deciding where the source goes

`~/.mpm` is the **runtime root** — database, blobs, backups, and the
provisioned `mode/`, `persona/`, `drills/` definitions. It is not a place a
checkout lives, and it will normally already exist on any machine that has run
MPM before. The question to ask is therefore about the *checkout*, not about
`~/.mpm`.

Work through these cases in order and stop at the first match:

| State of the checkout (`~/src/mpm` by convention) | What to do |
|---|---|
| **Does not exist** | `git clone https://github.com/flowbyte-com/mpm ~/src/mpm`, then install from there. |
| **Exists, and its `.git` is a valid MPM checkout** | **Reuse it.** Run `git -C ~/src/mpm pull` and re-run `./install.sh`. Never clone again. |
| **Exists, but is not a recognizable MPM checkout** | **Stop and report.** Do not delete, overwrite, or clone over it. Show the user what is there and ask. |
| **Exists and is not empty, contents unknown** | **Stop and report.** Treat as the ambiguous case above. |
| **An explicit alternate checkout was supplied** | Honour it. Source may live anywhere outside `~/.mpm`; runtime state and binaries still install under `~/.mpm` unless `MPM_WORKSPACE` says otherwise. |

Rules that matter most on a recovery or migration machine:

- **Never delete or overwrite `~/.mpm` to satisfy clone logic.** A `git clone`
  into a non-empty directory fails rather than merging, and forcing it (or
  `rm -rf` first) can destroy a database that cannot be recreated.
- **Never destroy a database because an install path expected an empty
  directory.** A user may already have a `mpm.db` backup staged at `~/.mpm`.
- `~/.mpm/src/db/` holding a database is evidence this is a live MPM
  workspace, not evidence that it is safe to overwrite.

To inspect before deciding:

```bash
ls -la ~/.mpm 2>/dev/null
git -C ~/.mpm rev-parse --is-inside-work-tree 2>/dev/null && echo "valid checkout"
ls -la ~/.mpm/src/db 2>/dev/null        # a database here means live data
```

### Verify FTS5 build flag

The `mpm-mcp` binary must be built with the FTS5 SQLite extension. The
Makefile in `~/.mpm` does this by default; if you build
manually, pass `-tags fts5 -DSQLITE_ENABLE_FTS5=1`. A binary built
without this flag will silently produce an FTS5-disabled `mpm.db` and
queries will degrade. Diagnose with:

```bash
file $HOME/.mpm/bin/mpm              # should be dynamically linked
mpm ops health_check | jq '.fts5_ok'
```

If `.fts5_ok` is `false`, rebuild from source with the FTS5 tag.

### One DB, many agents

All host adapters converge on the **same MPM database**. The DB path
invariance is enforced by `mpm_required_db_path` (set in
`~/.config/mpm/mpm.env` or as an env var); the boot-time health check
refuses to register if the live `db_path` does not match. Run any host
integration and inspect the `db_path` field of the health check:

```bash
mpm call mpm_system --payload '{"action":"health_check","params":{}}'
# {"ok":true,"db_path":"$HOME/.mpm/src/db/mpm.db",...}
```

---

## Canonical protocol

Every host adapter inherits the same six invariants from
[`mpm-agent-protocol.md`](./mpm-agent-protocol.md):

1. **Wake** at session start
2. **Persist** during work, not only at the end
3. **Skill discovery** before reinventing an established procedure
4. **Handoff** before genuine session closure
5. **MPM is the source of truth** for cross-session continuity
6. **Recovery / fallback** to `mpm call <tool> --payload ...` when the
   preferred integration breaks

OpenCode, Claude Code and Hermes are the supported hosts in this release; their
installers materialize the protocol into the host's persistent-instruction
surface (`~/.config/opencode/AGENTS.md`, `~/.claude/CLAUDE.md` and a
project's `.hermes.md`; `~/.mpm/.hermes.md` is the MPM-workspace target,
loaded only inside the `~/.mpm` checkout). The host-specific sections below
cover each integration.

### Installer vs copy/paste — same content

The per-host installer (e.g. `install_agents_instructions.py`) writes
the **same** managed block as the copy/paste example at the top of
[`MPM_AGENT_INTEGRATION_SNIPPETS.md`](./MPM_AGENT_INTEGRATION_SNIPPETS.md).
Both paths converge on:

  - The exact text of the universal canonical managed block, with the
    host's transport-namespace prefix applied to compact-native tools
    (bare for OpenCode; `mcp__mpm__` for `mpm_memory`, `mpm_context` and
    `mpm_help` on Claude Code and Hermes; non-native destinations stay bare
    for the `mpm call <tool> --payload ...` fallback).
  - The host-specific wrapper markers (`opencode-instructions` for OpenCode,
    `claude-code-instructions` for Claude Code, `hermes-instructions` for
    Hermes).

If you cannot or do not want to run the installer, copy the example
for your host from the top of the snippets file and paste it into the
target file inside the appropriate wrapper markers. The drift tests
in `tests/test_render_managed_blocks.py` pin byte-for-byte parity
between the copy/paste examples, the rendered adapter snippets, and
the output of `python3 scripts/render_managed_blocks.py`.

### Workshop invocation

The workshop is invoked through the universal machine interface:

```
mpm call mpm_skills --payload '{"action":"workshop","params":{...}}'
```

The workshop's three outcomes (`published` / `candidate` / `rejected`)
and the `save_payload` hand-off pattern are host-agnostic.

---

## Claude Code

The Claude Code adapter is [`mpm-claude-code/`](./mpm-claude-code/). See its
[README](./mpm-claude-code/README.md) for the complete identity/project-binding
contract, MCP registration, verification and uninstall procedure.

### What gets installed

- `~/.claude/CLAUDE.md` (or `<project>/CLAUDE.md` with `--scope project`):
  the managed behavioural block rendered by
  `scripts/render_managed_blocks.py` with the `mcp__mpm__` namespace on the
  compact-native tools (`mpm_memory`, `mpm_context`, `mpm_help`; other tools
  use bare canonical names with the `mpm call <tool> --payload ...` fallback).
- `~/.claude/hooks/mpm-session-start`: the SessionStart hook. It uses only
  explicit launch context (`MPM_AGENT_ID`, optional `MPM_AGENT_PROJECT` /
  `MPM_AGENT_ADDRESS` assertions that must match the registered binding) and
  the operator-registered workspace binding for `CLAUDE_PROJECT_DIR`. It
  verifies explicit orientation, previews first-turn wake content read-only,
  validates the wake orientation against the resolved binding, acknowledges
  the exact validated handoff only after validation, and emits an explicit
  fail-closed notice (never empty context) if verification fails.
- A `SessionStart` hook entry merged into `~/.claude/settings.json` while
  preserving all unrelated settings and hooks.

The MCP server is registered separately with the existing emitter
(`mpm integration export-mcp --framework claude-code`) through Claude Code's
own config mechanism. The adapter does not rewrite `~/.claude.json`.

### Install and verify

```bash
# Explicit identity is operator-supplied, never inferred:
#   put MPM_AGENT_ID in the per-project environment or launch with it.
# Register the workspace binding (operator action) for the project directory.
cd ~/.mpm/agent_installation/mpm-claude-code && ./install.sh
# Restart Claude Code, then verify:
grep -c 'BEGIN MPM-MANAGED SECTION:claude-code-instructions' ~/.claude/CLAUDE.md
test -x ~/.claude/hooks/mpm-session-start
MPM_AGENT_ID=bravo mpm orientation resolve --project-dir "$PWD" --json
```

If the SessionStart hook reports `MPM WAKE UNVERIFIED`, recover through
explicit `mpm call mpm_context --payload '{"action":"read_wake_context"}'`
and `read_directives` calls and state plainly that orientation could not be
confirmed.

### Uninstall

```bash
cd ~/.mpm/agent_installation/mpm-claude-code && ./install.sh --uninstall
```

Remove the MCP registration separately with Claude Code's own CLI.

---

## Hermes

The Hermes adapter is [`mpm-hermes/`](./mpm-hermes/). See its
[README](./mpm-hermes/README.md) for the complete identity/project-binding
contract, MCP registration, verification and uninstall procedure.

### What gets installed

- A project's `.hermes.md` (project scope, recommended; `--scope project
  --target <project>/.hermes.md` or run from the project root): the managed
  behavioural block rendered by `scripts/render_managed_blocks.py` with the
  `mcp__mpm__` namespace on the compact-native tools (`mpm_memory`,
  `mpm_context`, `mpm_help`; other tools use bare canonical names with the
  `mpm call <tool> --payload ...` fallback). Hermes discovers `.hermes.md`
  by walking cwd up to the git root. The `--scope user` target
  `~/.mpm/.hermes.md` is MPM-workspace scope only (loaded by Hermes sessions
  inside the `~/.mpm` checkout), **not a global user-level block**.
- `~/.hermes/agent-hooks/mpm-pre-llm-call` (or under `$HERMES_HOME`): the
  `pre_llm_call` hook. Hermes fires `pre_llm_call` on every turn; the hook
  acts only when `extra.is_first_turn` is true and emits `{}` on later turns
  and resumed sessions. It uses only explicit launch context (`MPM_AGENT_ID`,
  optional `MPM_AGENT_PROJECT` / `MPM_AGENT_ADDRESS` assertions that must
  match the registered binding) and the operator-registered workspace binding
  for the Hermes hook payload's `cwd`. It verifies explicit orientation,
  previews first-turn wake content read-only, validates the wake orientation
  against the resolved binding, acknowledges the exact validated handoff only
  after validation, and emits an explicit fail-closed notice (never empty
  context) if verification fails. Subprocess budgets fit inside the 45s
  Hermes hook timeout (10s orient + 15s wake + 8s ack; 38s global deadline).
- A `hooks.pre_llm_call` entry merged into `~/.hermes/config.yaml` (or
  `$HERMES_HOME/config.yaml`, honoring custom profiles) while preserving all
  unrelated settings and hooks. Unsupported YAML outside the conservative
  supported boundary (single block-style document, at most one standalone
  leading `---` with no inline content, no tab indentation, block
  mappings/sequences, plain unquoted simple keys; no anchors/aliases, merge
  keys `<<`, tags, explicit/complex keys `?`, quoted or escaped structural
  keys, document-end/multiple-document markers, or flow-style
  document/sequence nodes) fails closed before any write. Block scalars and
  ordinary flow values elsewhere are preserved untouched. The reconciler's `reconcile_if`
  probes resolve `HERMES_HOME` (fallback `~/.hermes`). The installer does not
  approve the hook in Hermes's allowlist; the operator approves it through
  Hermes's normal consent flow (or explicitly launches with `--accept-hooks`).

The MCP server is registered separately with the existing emitter
(`mpm integration export-mcp --framework hermes`) through Hermes's own
`mcp_servers` config or `hermes mcp add`. The emitted `mcp_servers.mpm.env`
carries explicit `MPM_AGENT_ID=hermes` / `MPM_AGENT_ADDRESS=hermes` (plus
optional `MPM_AGENT_PROJECT` from the caller environment) because Hermes
filters stdio MCP child environments to a safe-key whitelist plus the
server's own `env` map. The adapter does not rewrite the operator's MCP
server entries.

### Install and verify

```bash
# Explicit identity is operator-supplied, never inferred. The logical agent
# identity and address are independent of the underlying model:
#   MPM_AGENT_ID=hermes MPM_AGENT_ADDRESS=hermes hermes
# Register the workspace binding (operator action) for the project directory.
# Project scope is the recommended install (Hermes has no global user block):
cd ~/.mpm/agent_installation/mpm-hermes && ./install.sh --scope project --target "$PWD/.hermes.md"
# (For the ~/.mpm checkout itself only: ./install.sh writes ~/.mpm/.hermes.md)
# Restart Hermes, then verify (custom profiles: export HERMES_HOME first):
grep -c 'BEGIN MPM-MANAGED SECTION:hermes-instructions' ./.hermes.md
test -x "${HERMES_HOME:-$HOME/.hermes}/agent-hooks/mpm-pre-llm-call"
grep -n 'mpm-pre-llm-call' "${HERMES_HOME:-$HOME/.hermes}/config.yaml"
MPM_AGENT_ID=hermes mpm orientation resolve --project-dir "$PWD" --json
```

If the hook reports `MPM WAKE UNVERIFIED`, recover through explicit
`mpm call mpm_context --payload '{"action":"read_wake_context"}'` and
`read_directives` calls and state plainly that orientation could not be
confirmed.

### Uninstall

```bash
cd ~/.mpm/agent_installation/mpm-hermes && ./install.sh --scope project --target "$PWD/.hermes.md" --uninstall
# MPM workspace scope + profile-global hook/config entry:
cd ~/.mpm/agent_installation/mpm-hermes && ./install.sh --uninstall
```

Remove the MCP registration separately with Hermes's own CLI (`hermes mcp remove mpm`).

---

## OpenCode

### What gets installed

| File / dir | Managed by | Purpose |
|---|---|---|
| `~/.config/opencode/opencode.jsonc` → `plugins[]` entry | `mpm-opencode/install.sh` (via `scripts/jsonc_config.py`) | OpenCode plugin registration: a `file://` URL pointing at the plugin **package directory** (TypeScript, 17 typed tools — 14 Domain Tools + 3 Standalone Tools — + `mpm call` CLI fallback to the full MPM Registry) |
| `~/.mpm/agent_installation/mpm-opencode/dist/` | `mpm-opencode/install.sh` | The compiled plugin payload (`dist/index.v2.js`); a source build also records `dist/mpm-build-provenance.json` beside it |
| `~/.config/opencode/AGENTS.md` (or `<project>/AGENTS.md`) | `install_agents_instructions.py` (invoked by `install.sh`) | Persistent instructions: MPM behavioral protocol in a managed block |
| `~/.mpm/bin/mpm` | External (Makefile + install.sh) | `mpm` binary on `$PATH` |
| `~/.config/opencode/agents/mpm-reviewer.md` | `install_reviewer_agent.py` (invoked by `install.sh` and `make install`) | The **isolated reviewer agent**: the permission rules that keep a review subagent away from the production substrate |

> **No symlink is created.** The OpenCode 2 loader resolves a *directory*
> plugin from the `plugins` array in `opencode.jsonc`; a hand-made symlink
> under `~/.config/opencode/plugin/` is not what it reads. The installer
> writes the JSONC entry with `scripts/jsonc_config.py`, which preserves
> unrelated plugin entries, other config sections, comments and trailing
> commas byte-for-byte.

### User scope

`--scope user` writes to `~/.config/opencode/AGENTS.md`. Applies to all
OpenCode sessions for the user.

### Project scope

`--scope project` writes to `<cwd>/AGENTS.md` at install time. Applies
to OpenCode sessions launched from that directory or its descendants.
Per OpenCode docs, the project-level AGENTS.md takes precedence over
the user-level one when both exist.

### Installation

```bash
# 1. install (builds the payload, registers the plugin, refreshes AGENTS.md)
cd ~/.mpm/agent_installation/mpm-opencode
./install.sh

# 2. quit OpenCode fully and start it again — a new session is not
#    enough after a release switch. The plugin registers, emits the boot
#    health check and delivers wake context on the first turn.
#    Verify with the checklist under "Restart the host after an install
#    or update" below.
```

The installer performs four steps in order: build the payload (`npm ci`
against the committed `package-lock.json`, then `npm run build`), stage it
into `~/.mpm/agent_installation/mpm-opencode/dist/`, register it in
`~/.config/opencode/opencode.jsonc`, and refresh the managed behavioural
block in `~/.config/opencode/AGENTS.md`.

It is idempotent and non-destructive: re-running it refreshes the plugin
entry and the managed block without touching other plugins, other config
sections, or any text outside the managed-block markers.

The plugin resolves the MPM binary deterministically rather than trusting
`$PATH`: `MPM_BINARY` if set, else `$HOME/.mpm/bin/mpm`, else
`$HOME/.local/bin/mpm`, else `command -v mpm`. The resolved absolute path is
used for every subprocess invocation, so the integration does not depend on
`$PATH` being sane in the OpenCode runtime environment. `MPM_WORKSPACE`
defaults to `$HOME/.mpm` when unset.

### Restart the host after an install or update

A new session is **not** enough. OpenCode loads plugin code and the
persistent instruction file when the application process starts, so after
an MPM install or update — and in particular after `~/.mpm/current` moves
to a different release — quit OpenCode fully and start it again. A
long-running host can keep serving the previously loaded plugin: the
2026-12-02 incident left the host with no plugin instance after the
release switch even though new sessions were opened and the plugin files
were byte-identical.

After the full restart, verify:

| Check | How |
|---|---|
| Active plugin registration | `grep -n 'mpm-opencode' ~/.config/opencode/opencode.jsonc` — the entry belongs in `plugins[]` |
| Entrypoint resolves to the current release | `readlink -f ~/.mpm/agent_installation/mpm-opencode` must sit under the directory `readlink -f ~/.mpm/current` names |
| Fresh-session wake-context retrieval | the first turn's system prompt carries MPM wake content without a manual `read_wake_context`; the host log shows the plugin's context hook running |
| Actual available tool surface | `:tools` lists the `mpm_*` registrations. If a tool the managed block names is absent, use the block's CLI fallback — the workflow does not depend on the native tool |

A restart is necessary, not sufficient. It does not repair a broken plugin
path, a stale `plugins[]` entry or a host loader fault. If the checks
still fail after a full restart, investigate the local plugin path
(`~/.config/opencode/opencode.jsonc`, `~/.mpm/agent_installation`) and the
host's own plugin reload mechanism separately.

### Operational host readiness check

A successful installation does **not** establish that a running host loaded
the current plugin or delivered wake context. Use the read-only inspector:

```bash
python3 ~/.mpm/current/agent_installation/mpm-opencode/scripts/check_host_readiness.py \
  --workspace "$HOME/.mpm" \
  --config "${XDG_CONFIG_HOME:-$HOME/.config}/opencode/opencode.jsonc" \
  --host-log <path-to-current-host-log> \
  --session-id <current-opencode-session-id> \
  --run <current-host-run-id> \
  [--delivery-evidence <harness-summary.json>] [--json]
```

`--run` is required for a current-run association. Take it from the
`run=` value on the **latest** `mpm-opencode` plugin-load event in the
current host log, for example:

```bash
grep 'msg="loading plugin".*mpm-opencode' <current-host-log> | tail -n 1
# timestamp=... run=<current-host-run-id> msg="loading plugin" ...
```

Use the run that belongs to the host process you are checking. Do not pick
an arbitrary historical run to obtain a passing result; if the current run
cannot be established, C is UNVERIFIED. A load event without `run=`, or an
invocation without `--run`, is never associated by omission.

It reports five independently verified conditions: A release integrity,
B plugin registration/resolution, C loaded host revision, D fresh-session
wake retrieval and E model-facing delivery. Exit status: `0` only when all
five are VERIFIED; `1` when any condition is FAILED; `2` when nothing failed
but evidence is UNVERIFIED (for example a valid install awaiting a host
restart). The inspector never restarts a host, allocates a session,
consumes a handoff, writes domain records, creates a missing database or
modifies configuration.

A verifies the release-owned `config/runtime-assets.json` SHA-256 map, the
payload SHA-256 map in `agent_installation/runtime_payloads.json`, and that
the installed runtime binary reports the commit in `RELEASE.json`. It does not
claim content-hash coverage for files no declaration names (for example the
binaries beyond their reported commit, the schema preflight file, or
operator files added after installation).

Condition E cannot be established from installed state. Run the isolated
wake harness from a clean source checkout of the release commit, against
the installed plugin, and pass the summary JSON it writes
(`<run-root>/<label>/out/delivery-evidence.json`) via
`--delivery-evidence`:

```bash
# from the MPM source checkout at the release commit
RELEASE="$(readlink -f "$HOME/.mpm/current")"
WAKE_E2E_ROOT=/tmp/opencode/wake-evidence \
WAKE_E2E_MPM_BINARY="$RELEASE/bin/mpm" \
  bash agent_installation/mpm-opencode/measure/wake_continuity_e2e.sh \
    readiness-check "$RELEASE/agent_installation/mpm-opencode"
# summary: /tmp/opencode/wake-evidence/readiness-check/out/delivery-evidence.json
```

The harness is a source-tree measurement tool, not part of the installed
payload. It derives `WAKE_E2E_SOURCE_REVISION` and `WAKE_E2E_SOURCE_TREE`
from the checkout's `HEAD`; from an archive without git metadata, set both
explicitly. The plugin argument must be the absolute installed path
because the harness registers it as a `file://` URL. The harness writes
`run-metadata.json` beside the summary; the checker requires the summary
to agree with that run metadata, binds the source tree to the release's
`RELEASE.json.tree`, and re-derives the applicable completions and marker
counts from the recorded requests. A checksum alone is not accepted as
proof of the claimed markers. The evidence still describes isolated
harness capability, not outgoing traffic from a different installed host.
A substrate `read_wake_context` row or a
CLI precheck does not prove delivery into outgoing model requests.
Historical wakes, unrelated sessions and generic process reports are not
readiness evidence.

```bash
# Plugin loaded? List its typed tools in an OpenCode session:
opencode # then :tools — expect 17 tool registrations named `mpm_*`
# (the OpenCode adapter registers the bare canonical names; there is no
#  `mpm__` prefix — that prefix belongs to hosts that namespace MCP tools)

# AGENTS.md has exactly one managed block:
grep -c 'BEGIN MPM-MANAGED SECTION:opencode-instructions' \
  ~/.config/opencode/AGENTS.md
# expect: 1

# End-to-end via the plugin's exposed tool:
# (in OpenCode): "use mpm_memory action=save to remember that mpm-opencode integration smoke test passed"
mpm recall --semantic "mpm-opencode integration smoke test"
```

### Wake-context delivery — `ctx.session.hook("context")`

The OpenCode plugin delivers MPM wake context automatically via OpenCode
2's `ctx.session.hook("context")` lifecycle hook. Retrieval and delivery
are deliberately separate:

- **One successfully cached snapshot.** The first successful retrieval
  calls `mpm_context.read_wake_context` with `format: "system-prompt"`
  through a subprocess, validates the returned text, and caches it for
  that `sessionID`. Up to three failed attempts may be retried; ordinary
  repeated delivery does not re-read the substrate, so a cached snapshot's
  handoff consumption is not repeated.
- **Deliver on every request.** The hook runs for each model request and
  the host rebuilds its system array; each rebuilt array receives the
  cached text exactly once, including after tool results and on later
  turns. A cache hit is not a delivery — the text is pushed again into
  the array the host handed the hook.
- **Process-local lifetime.** The cache lives in the host process only.
  A full OpenCode restart clears it and the next session retrieves a
  fresh snapshot. No session identity or lifecycle subsystem is added.
- **Initial snapshot.** The cached text is what the substrate said at
  first retrieval; it is not a claim that state remains live. Agents
  retrieve current information through the existing tools.
- **Compaction.** No separate re-injection hook is added: the same context
  hook delivers the cached snapshot into the rebuilt system array on the
  first applicable request after compaction.
- **Failure and recovery.** An empty, malformed or throwing retrieval is
  not cached; a later request retries within a bounded attempt budget.
  A permanently failing substrate degrades to no wake rather than
  spawning a process on every request.
- **Handoff transport ambiguity.** `read_wake_context` can consume an
  unread handoff before the plugin receives its response. If the response
  is lost or times out, the next successful snapshot may no longer carry
  the dedicated `**Previous Session Handoff**` block. The durable handoff
  remains available through `mpm_handoff` `read`/`list`; contextual focus
  may reference it but does not guarantee the original block. Do not
  claim exactly-once delivery across arbitrary transport failures.

Manual refresh path is
`mpm call mpm_context --payload '{"action":"read_wake_context",…}'`
(or `mpm_context` typed tool action `read_wake_context`).

> The experimental hook `experimental.chat.system.transform` is the
> **OpenCode V1** name. The V1 plugin source is retained at
> `agent_installation/mpm-opencode/src/index.ts` as a historical reference;
> OpenCode 2 cannot load it. The loadable plugin is `src/index.v2.js`.

### Build (automatic)

The plugin payload is compiled by the **installer**, not by hand. When
`dist/index.v2.js` is missing — or was built from a different source
revision — the adapter's `install.sh` installs its build dependencies
(`npm ci`, against the committed `package-lock.json`) and compiles the
payload itself. `npm ci` is allowed to reach the npm registry: a fresh
machine has no npm cache, and assuming one is what made the old manual
workaround fail.

Requirements: **Node.js 20+ and npm** on `PATH` (the adapter's
`package.json` declares `engines.node: ">=20"`). If either is missing,
or the dependency install fails, the installer stops with a diagnostic
that names the missing prerequisite and registers nothing — a partially
installed plugin is never reported as a successful install.

The compiled payload's source revision is recorded in
`dist/mpm-build-provenance.json` next to it when a source build runs, so
the deployed payload can be tied back to a revision:

```bash
cat ~/.mpm/agent_installation/mpm-opencode/dist/mpm-build-provenance.json
```

An installed runtime package (a versioned release bundle) carries the
compiled payload without `src/`, `package-lock.json`, `node_modules/` or
necessarily a provenance sidecar. Before staging or registration,
reconciliation verifies every declared payload file against the release's
`agent_installation/runtime_payloads.json` sha256 map; a missing or
unreadable manifest, or any digest mismatch, fails closed. When valid,
reconciliation leaves the bundled payload untouched and never fabricates
a provenance record; a source checkout that has `src/` keeps the
fail-closed rebuild rule (missing or mismatched provenance rebuilds).

To confirm that the deployed payload was built from the deployed release:

```bash
cd ~/.mpm/agent_installation/mpm-opencode && ./install.sh --verify
# verify: deployed payload was built from revision <sha>
# verify: ok
```

To rebuild by hand while editing the plugin source:

```bash
cd ~/.mpm/agent_installation/mpm-opencode
npm ci
npm run build
```

### Uninstall

```bash
# Removes MPM's entry from ~/.config/opencode/opencode.jsonc (every
# historical shape: package dir, dist/index.js file url, the legacy
# hyphenated `opencode`-`mpm` form) AND strips the managed block from
# ~/.config/opencode/AGENTS.md. Unrelated plugins, other config sections,
# comments, and any AGENTS.md text outside the managed-block markers are
# preserved. A backup is written before any mutation.
cd ~/.mpm/agent_installation/mpm-opencode
./install.sh --uninstall

# For a project-scope managed block, repeat the instruction step:
python3 ~/.mpm/agent_installation/mpm-opencode/scripts/install_agents_instructions.py \
    --scope project --target <project>/AGENTS.md \
    --uninstall
```

---

## Installing only the behavioral protocol

A machine that already has the OpenCode plugin registered but lacks the
persistent behavioral instructions can run the snippet installer without
re-wiring the plugin:

```bash
python3 ~/.mpm/agent_installation/mpm-opencode/scripts/install_agents_instructions.py \
    --scope user \
    --snippet ~/.mpm/agent_installation/mpm-opencode/templates/AGENTS.md.snippet
```

For a host not yet in this directory, see
[If no adapter exists for your host](#if-no-adapter-exists-for-your-host):
the substrate is reachable through `mpm call`, and an adapter is a
hand-reviewed, version-controlled artefact — not something to improvise.

---

## Updating existing installations

The installers are idempotent. Re-running them with the same snippet
is a no-op; re-running them with an updated snippet replaces the
managed block in place (with backup).

```bash
# Standard update flow (any host):
# 1. pull the latest from the MPM repo
cd ~/.mpm && git pull
make build && make install

# 2. re-run the host's install command — the installer detects
#    the new snippet content and replaces the managed section.

# 3. quit OpenCode FULLY and start it again, then run the four checks
#    under "Restart the host after an install or update": registration,
#    entrypoint resolving into the active release, a fresh-session wake
#    fetch, and the actual tool surface. A new session alone is not
#    enough after a release switch.
```

If the host adapter's installer doesn't exist yet for your host, the
behavioral protocol can be re-materialized by hand-editing the host's
persistent-instruction file to point at the updated canonical
protocol — but prefer the installer to keep the managed-block
contract honest.

---

## Troubleshooting

| Symptom | Likely cause | Fix |
|---|---|---|
| `mpm-mcp` boots but tools/list returns 0 tools | Binary built without FTS5 tag | Rebuild with `-tags fts5 -DSQLITE_ENABLE_FTS5=1` |
| `db_path` in health_check differs across hosts | MPM_DB_PATH / MPM_WORKSPACE / symlink drift | Set `MPM_REQUIRED_DB_PATH` in `~/.config/mpm/mpm.env` to the canonical DB path; restart scheduler |
| OpenCode's `mpm_*` tools don't appear | Plugin not reloaded after install.sh, or the host is still serving the previous release's plugin | Quit OpenCode fully and start it again, then run the four checks under "Restart the host after an install or update". If they still fail, inspect `~/.config/opencode/opencode.jsonc` and the resolved plugin path — a restart does not repair a broken registration |
| Installer refuses to modify target file | Corrupted managed block (one marker without the other) | Restore from `~/.config/opencode/AGENTS.md.bak.<TS>` or hand-remove the orphan marker, then re-run installer |
| AGENTS.md missing after uninstall | Uninstall correctly unlinked an empty file | Re-run the installer's install command (not uninstall) to recreate |
| `mpm call` returns "session disposed" / "not connected" | MCP bundle disposed mid-session | Canonical protocol §5 fallback: `mpm call <tool> --payload '{"action":"<op>","params":{...}}'` |
| Health check reports `fts5: checksum mismatch` despite clean DB | Pre-fix health_check bug (validated 2026-08-21) | Rebuild `mpm-mcp` against the post-fix commit; verify with `mpm ops health_check` (CLI path) which uses a different code path |

---

## Safety / configuration preservation

All installers in this directory follow the same contract:

- **Backup before mutation.** Every modification writes
  `<target>.bak.YYYYMMDDTHHMMSSZ` alongside the target before any
  change. The backup is never overwritten — multiple `.bak.*` files
  accumulate over the lifetime of the target.
- **User content preservation.** Content *outside* the managed markers
  is never modified. The installers detect managed sections by marker
  pattern; user-written content above and below the markers is
  preserved across reinstalls and uninstalls.
- **Atomic writes.** New content is written via temp-file + rename to
  avoid partial-write states on filesystem errors.
- **No PATH or env drift.** The OpenCode installer resolves the `mpm`
  binary to an absolute path (`MPM_BINARY`, else `${HOME}/.mpm/bin/mpm`,
  else `${HOME}/.local/bin/mpm`, else `command -v mpm`) so the integration
  is PATH-independent.
- **Idempotence.** Re-running the installer with unchanged snippet
  content is a no-op (no backup created). Re-running with changed
  content replaces the managed section in place.

If the integration breaks (after a host upgrade, MPM upgrade, or
manual edit), the rollback path is: stop the host, restore from
`<target>.bak.<TS>`, restart. Backups are timestamped, so multiple
rollback points are available.

---

## See also

- [`README.md`](./README.md) — orientation, supported hosts, design principle
- [`mpm-agent-protocol.md`](./mpm-agent-protocol.md) — canonical behavioral protocol
- The shipped host's own README:
  - [`mpm-opencode/README.md`](./mpm-opencode/README.md)
