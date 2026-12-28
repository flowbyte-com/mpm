# mpm-claude-code

Claude Code ↔ MPM integration: the persistent behavioural managed block in
`~/.claude/CLAUDE.md` plus a SessionStart hook that verifies and injects
first-turn wake context. MCP transport is the canonical `mpm-mcp` stdio
server, registered by the operator (see below).

## What this adapter enforces

1. **Explicit agent identity.** The hook reads `MPM_AGENT_ID` from the launch
   environment (and optional `MPM_AGENT_PROJECT` / `MPM_AGENT_ADDRESS`
   assertions, which must match the registered binding). It never infers an
   identity from the prompt, `CLAUDE_MODEL`, provider, credentials,
   `CLAUDE_SESSION_ID`, working directory, git remote or host lifecycle id.
   The host-owned session id from the SessionStart JSON stdin payload (falling
   back to `CLAUDE_SESSION_ID`) is forwarded only as
   `MPM_PROVENANCE_FRAMEWORK_SESSION_ID` provenance, never as orientation or
   authority.
2. **Project binding.** In a Claude Code session, `CLAUDE_PROJECT_DIR` is
   passed to `mpm orientation resolve --project-dir <dir>`. That path uses
   only an operator-registered workspace binding (`mpm assignment
   bind-project`); an unregistered directory is refused with
   `unbound_workspace` and never falls back to cwd or a guessed project.
3. **Verified first-turn wake.** Only after explicit orientation resolution
   succeeds, the hook calls `mpm call mpm_context` action `read_wake_context`
   with `format=system-prompt` and `read_only=true` to preview structured wake
   content without consuming the handoff. It validates that the wake
   orientation line names exactly the resolved agent, project and address,
   that active directive headlines are present, and that handoff content and
   metadata agree. Only after those checks pass does it acknowledge the exact
   returned `handoff_id` through `mpm call mpm_handoff` action `read` with
   `mark_read=true`, then injects the content through Claude Code's required
   `hookSpecificOutput.additionalContext` JSON envelope. A refused, mismatched,
   incomplete or otherwise unverified wake never consumes an unread handoff.
4. **Fail-closed authority.** When orientation is refused, the workspace is
   unbound, the identity is missing/invalid, the binary/workspace is absent,
   or wake output is malformed/empty/inconsistent, the hook emits an explicit
   **MPM WAKE UNVERIFIED — fail closed** notice (never an empty context). The
   notice tells the agent to recover through explicit `read_wake_context` and
   `read_directives` calls and to state plainly that orientation could not be
   confirmed. It never fabricates identity, project or authority.
5. **ICP-001.** The installed managed block is the current canonical block
   (protocol 6.0.0), which carries the orientation workflow and the ICP-001
   correspondence lifecycle (check the complete inbox on activation, read new
   messages, acknowledge only after appropriate disposition).

## Prerequisites

- MPM installed (`~/.mpm/bin/mpm`, `~/.mpm/bin/mpm-mcp`) and the workspace
  database reachable.
- An operator-configured logical-agent orientation for the identity you will
  use, for example:

  ```bash
  mpm orientation configure --agent bravo --project cpj-… --address bravo --current
  ```

- An operator-registered workspace binding for each project directory where
  Claude Code will run (see `mpm assignment bind-project --help`). The hook
  always passes `CLAUDE_PROJECT_DIR` to `--project-dir` when set; an
  unregistered directory refuses `unbound_workspace`. `MPM_AGENT_PROJECT` is
  an optional assertion that must match the registered binding, not a
  substitute for one (a mismatch refuses `conflicting_binding`).
- The `mpm` MCP server registered for Claude Code. This adapter does not
  rewrite `~/.claude.json`; use the existing emitter:

  ```bash
  mpm integration export-mcp --framework claude-code
  ```

  and install the emitted `mcpServers.mpm` entry through Claude Code's own
  CLI (`claude mcp add mpm --scope user …`).

## Install

Explicit launch identity is supplied by the operator, not the adapter. Put
`MPM_AGENT_ID` (and optional project/address) in the per-project environment
or launch Claude Code with it, for example:

```bash
MPM_AGENT_ID=bravo claude
```

Then install the behavioural block and hook:

```bash
cd ~/.mpm/agent_installation/mpm-claude-code
./install.sh                 # user scope: ~/.claude/CLAUDE.md + hook + settings entry
# or project scope:
./install.sh --scope project --target ./CLAUDE.md
```

The installer is idempotent, backs up files before modifying them, preserves
everything outside its managed markers and all unrelated settings/hooks,
refreshes legacy `claude-code-instructions` blocks, and fails closed on
malformed markers or unreadable/malformed `settings.json` (exit 2, no write).

Restart Claude Code after installing or changing the hook or MCP
registration. On the next SessionStart, the hook resolves the explicit
orientation and injects the verified wake context before the first turn.
If it cannot verify the wake, the fail-closed notice names the exact
recovery commands.

## Verify

```bash
# Managed block is current and carries the Claude Code namespace prefix:
grep -c 'BEGIN MPM-MANAGED SECTION:claude-code-instructions' ~/.claude/CLAUDE.md
grep -c 'mcp__mpm__mpm_context' ~/.claude/CLAUDE.md

# Hook is executable and registered:
test -x ~/.claude/hooks/mpm-session-start
python3 - <<'PY'
import json, os
cfg = json.load(open(os.path.expanduser("~/.claude/settings.json")))
for e in cfg.get("hooks", {}).get("SessionStart", []):
    for h in e.get("hooks", []):
        if h.get("command", "").endswith("/mpm-session-start"):
            print("hook registered:", h)
PY

# Explicit orientation resolves (operator-supplied identity only):
MPM_AGENT_ID=bravo mpm orientation resolve --project-dir "$PWD" --json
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
cd ~/.mpm/agent_installation/mpm-claude-code
./install.sh --uninstall
```

This removes the managed section, the hook entry in `settings.json` (leaving
other hooks/settings intact) and the hook script, preserving backups. Remove
the MCP registration separately with Claude Code's own CLI
(`claude mcp remove mpm --scope user`).

## Files

| File | Purpose |
|---|---|
| `templates/CLAUDE.md.snippet` | Generated managed-block template (rendered from `MPM_AGENT_INTEGRATION_SNIPPETS.md` with the `mcp__mpm__` namespace on compact-native tools) |
| `scripts/install_claude_instructions.py` | Idempotent managed-block + hook/settings installer |
| `scripts/mpm-session-start` | SessionStart hook (explicit identity/binding verification, fail-closed fallback) |
| `install.sh` | Operator entry point |
| `reconcile.json` | Reconciler manifest gated on an existing MPM Claude Code integration |
