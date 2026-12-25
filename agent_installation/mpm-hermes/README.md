# mpm-hermes

Hermes ↔ MPM integration: the persistent behavioural managed block in
`~/.mpm/.hermes.md` (or `<project>/.hermes.md`) plus a `pre_llm_call` hook
that verifies and injects first-turn wake context. MCP transport is the
canonical `mpm-mcp` stdio server, registered by the operator (see below).

## What this adapter enforces

1. **Explicit agent identity.** The hook reads `MPM_AGENT_ID` from the launch
   environment (and optional `MPM_AGENT_PROJECT` / `MPM_AGENT_ADDRESS`
   assertions, which must match the registered binding). It never infers an
   identity from the prompt, the model, provider, credentials, session id,
   working directory, git remote or host lifecycle id. The framework identity
   is `hermes`; the logical agent identity and address are operator-supplied
   (for example `MPM_AGENT_ID=hermes` and `MPM_AGENT_ADDRESS=hermes`),
   independently of whichever model Hermes is running.
2. **Project binding.** The Hermes hook payload's `cwd` is passed to
   `mpm orientation resolve --project-dir <dir>`. That path uses only an
   operator-registered workspace binding (`mpm assignment bind-project`); an
   unregistered directory is refused with `unbound_workspace` and never falls
   back to a guessed project.
3. **Verified first-turn wake.** Hermes fires `pre_llm_call` on every turn.
   The hook acts only when `extra.is_first_turn` is true (later turns and
   resumed sessions emit `{}` and make no MPM calls). Only after explicit
   orientation resolution succeeds, the hook calls `mpm call mpm_context`
   action `read_wake_context` with `format=system-prompt` and `read_only=true`
   to preview structured wake content without consuming the handoff. It
   validates that the wake orientation line names exactly the resolved agent,
   project and address, that active directive headlines are present, and that
   handoff content and metadata agree. Only after those checks pass does it
   acknowledge the exact returned `handoff_id` through `mpm call mpm_handoff`
   action `read` with `mark_read=true`, then injects the content through
   Hermes's `{"context": "..."}` hook output. A refused, mismatched, incomplete
   or otherwise unverified wake never consumes an unread handoff.
4. **Fail-closed authority.** When orientation is refused, the workspace is
   unbound, the identity is missing/invalid, the binary/workspace is absent,
   or wake output is malformed/empty/inconsistent, the hook emits an explicit
   **MPM WAKE UNVERIFIED — fail closed** notice (never an empty context). The
   notice tells the agent to recover through explicit `read_wake_context` and
   `read_directives` calls and to state plainly that orientation could not be
   confirmed. It never fabricates identity, project or authority.
5. **Session continuity and handoff contract.** The hook carries Hermes's
   native `session_id` as `MPM_PROVENANCE_FRAMEWORK_SESSION_ID` and the
   payload's `extra.model` as `MPM_PROVENANCE_MODEL`; it never populates
   `MPM_PROVENANCE_PARENT_INVOCATION_ID` (Hermes does not deliver
   `parent_session_id` to shell hooks). Hermes's `on_session_end` hook is
   observer-only and fires per turn, so the adapter does not auto-write
   handoffs: the existing MPM session-end handoff contract (`mpm_handoff`
   action `write`, or `mpm_context` action `write_handoff` on the compact
   surface, with `summary`, `commitments` and `open_questions`) remains
   explicit in the managed block.
6. **ICP-001.** The installed managed block is the current canonical block
   (protocol 6.0.0), which carries the orientation workflow and the ICP-001
   correspondence lifecycle (check the complete inbox on activation, read new
   messages, acknowledge only after appropriate disposition).

## Prerequisites

- MPM installed (`~/.mpm/bin/mpm`, `~/.mpm/bin/mpm-mcp`) and the workspace
  database reachable.
- An operator-configured logical-agent orientation for the identity you will
  use, for example:

  ```bash
  mpm orientation configure --agent hermes --project cpj-… --address hermes --current
  ```

- An operator-registered workspace binding for each project directory where
  Hermes will run (see `mpm assignment bind-project --help`). The hook passes
  the Hermes session `cwd` to `--project-dir`; an unregistered directory
  refuses `unbound_workspace`. `MPM_AGENT_PROJECT` is an optional assertion
  that must match the registered binding, not a substitute for one (a
  mismatch refuses `conflicting_binding`).
- The `mpm` MCP server registered for Hermes. This adapter does not rewrite
  the operator's MCP server entries; use the existing emitter:

  ```bash
  mpm integration export-mcp --framework hermes
  ```

  The emitted `mcp_servers.mpm` entry belongs in `~/.hermes/config.yaml`
  (Hermes's `mcp_servers` map) or can be added with Hermes's own CLI
  (`hermes mcp add mpm --command … --env …`). Hermes discovers the MPM tools
  through its native MCP client.

## Install

Explicit launch identity is supplied by the operator, not the adapter. Put
`MPM_AGENT_ID` (and optional project/address) in the launch environment, for
example:

```bash
MPM_AGENT_ID=hermes MPM_AGENT_ADDRESS=hermes hermes
```

Then install the behavioural block and hook:

```bash
cd ~/.mpm/agent_installation/mpm-hermes
./install.sh                 # user scope: ~/.mpm/.hermes.md + hook + config.yaml entry
# or project scope:
./install.sh --scope project --target ./.hermes.md
```

The installer is idempotent, backs up files before modifying them, preserves
everything outside its managed markers and all unrelated settings/hooks,
refreshes legacy Hermes blocks, and fails closed on malformed markers or an
unreadable/unsupported `config.yaml` (exit 2, no write). It does not approve
the hook in Hermes's allowlist: on the first session Hermes prompts for
consent, or the operator explicitly launches with `--accept-hooks` /
`HERMES_ACCEPT_HOOKS=1` / `hooks_auto_accept: true`.

Restart Hermes after installing or changing the hook or MCP registration. On
the next first turn, the hook resolves the explicit orientation and injects
the verified wake context before the model call. If it cannot verify the
wake, the fail-closed notice names the exact recovery commands.

## Verify

```bash
# Managed block is current and carries the Hermes namespace prefix:
grep -c 'BEGIN MPM-MANAGED SECTION:hermes-instructions' ~/.mpm/.hermes.md
grep -c 'mcp__mpm__mpm_context' ~/.mpm/.hermes.md

# Hook is executable and registered:
test -x ~/.hermes/agent-hooks/mpm-pre-llm-call
grep -n 'mpm-pre-llm-call' ~/.hermes/config.yaml

# Hermes sees the hook and its JSON output:
hermes hooks list
hermes hooks test pre_llm_call

# Explicit orientation resolves (operator-supplied identity only):
MPM_AGENT_ID=hermes mpm orientation resolve --project-dir "$PWD" --json
```

The first-turn wake is verified only when the injected block includes an
orientation line matching the resolved agent/project/address, active directive
headlines and any read-failure report, with consistent handoff metadata. If
orientation is refused, mismatched or otherwise unverified, the hook injects
the fail-closed notice without wake content and leaves the unread handoff
intact for explicit recovery; the agent must call `read_wake_context` (and
`read_directives` at bootstrap) explicitly and say orientation could not be
confirmed.

## Uninstall

```bash
cd ~/.mpm/agent_installation/mpm-hermes
./install.sh --uninstall
```

This removes the managed section, the hook entry in `config.yaml` (leaving
other hooks/settings intact) and the hook script, preserving backups. Remove
the MCP registration separately with Hermes's own CLI (`hermes mcp remove mpm`).

## Files

| File | Purpose |
|---|---|
| `templates/HERMES.md.snippet` | Generated managed-block template (rendered from `MPM_AGENT_INTEGRATION_SNIPPETS.md` with the `mcp__mpm__` namespace on compact-native tools) |
| `scripts/install_hermes_instructions.py` | Idempotent managed-block + hook/config installer |
| `scripts/mpm-pre-llm-call` | `pre_llm_call` hook (explicit identity/binding verification, fail-closed fallback) |
| `install.sh` | Operator entry point |
| `reconcile.json` | Reconciler manifest gated on an existing MPM Hermes integration |
