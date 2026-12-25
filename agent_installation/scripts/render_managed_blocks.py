#!/usr/bin/env python3
r"""
render_managed_blocks.py — Generate per-adapter managed-block template
snippets from the canonical MPM_AGENT_INTEGRATION_SNIPPETS.md source.

The canonical file is the single source of truth for the universal managed
block. This script:

  1. Reads the canonical source.
  2. Extracts the universal managed block (the LAST occurrence of
     <!-- BEGIN MPM MANAGED BLOCK --> ... <!-- END MPM MANAGED BLOCK -->
     in the file — that one is host-neutral; the earlier occurrences
     inside host-specific copy/paste example sections are the
     pre-rendered host forms).
  3. Renders the canonical block into each adapter's tool-namespace
     prefix by word-boundary substitution on the leading `mpm_` of
     each canonical tool name (so `mpm_handoff` becomes
     `mcp__mpm__mpm_handoff` for Claude Code and Hermes, while
     remaining `mpm_handoff` for OpenCode).
  4. Composes each adapter's full template snippet (host header +
     rendered managed block + host footer) and writes it to
     `<adapter>/templates/<file>.snippet`.
  5. Renders the host-neutral canonical block into the root
     `README.md`'s managed example, so the README never carries a
     hand-maintained second copy of the block.
  6. Verifies byte-for-byte parity between each host's copy/paste
     example in the canonical source, the README managed example,
     and the rendered output.

Usage (developer workflow):

    # Regenerate all adapter template snippets in place:
    python3 render_managed_blocks.py

    # Verify drift (no writes; render in memory and diff each adapter
    # template snippet + each copy/paste example + the README example):
    python3 render_managed_blocks.py --check

    # Render one adapter only (debugging):
    python3 render_managed_blocks.py --only mpm-opencode

    # Print the universal canonical block to stdout and exit:
    python3 render_managed_blocks.py --dump canonical

Fails closed on missing markers, drift, or unknown adapter names.
"""

from __future__ import annotations

import argparse
import difflib
import re
import sys
from pathlib import Path
from typing import Iterable


# ---------------------------------------------------------------------------
# Adapter specs — one entry per persistent-file host.
# ---------------------------------------------------------------------------
#
# `tool_prefix` is the host's transport-namespace applied as a prefix to
# each canonical tool name. `snippet_path` is where the rendered template
# is written (relative to the adapter directory). `copy_paste_outer_*` is
# the host-specific wrapper used in the copy/paste example section of the
# canonical source — used for byte-equivalence verification only. Header
# and footer are host-specific prose; they live OUTSIDE the canonical
# managed block.

ADAPTERS: list[dict] = [
    {
        "name": "mpm-opencode",
        "tool_prefix": "",
        "snippet_path": "templates/AGENTS.md.snippet",
        "copy_paste_outer_begin": "<!-- BEGIN MPM-MANAGED SECTION:opencode-instructions -->",
        "copy_paste_outer_end": "<!-- END MPM-MANAGED SECTION:opencode-instructions -->",
        "header": (
            "> The mpm-opencode plugin handles session-start wake-context\n"
            "> injection automatically via its\n"
            "> `ctx.session.hook(\"context\")` hook. This AGENTS.md\n"
            "> section adds the **behavioral** layer (handoff discipline,\n"
            "> persist-during-work, recovery) that the hook can't reasonably\n"
            "> inject. The canonical source is the repository file\n"
            "> `agent_installation/MPM_AGENT_INTEGRATION_SNIPPETS.md`, NOT the\n"
            "> installed release copy. Regenerate with\n"
            "> `python3 agent_installation/scripts/render_managed_blocks.py`,\n"
            "> then refresh installed blocks with `make refresh-installed`.\n"
        ),
        "footer": (
            "\n"
            "## OpenCode-specific notes\n"
            "\n"
            "The mpm-opencode plugin's `ctx.session.hook(\"context\")` hook\n"
            "handles wake-context injection automatically — you do not\n"
            "need to call `read_wake_context` manually at session start.\n"
            "\n"
            "Provenance: `framework_name=opencode` and a per-call\n"
            "`invocation_id` are stamped on native calls, wake and shell\n"
            "fallback. Native and wake calls carry the host `ses_…` id;\n"
            "shell fallback does not. The canonical MPM session id is\n"
            "recorded only when already allocated; reads never allocate.\n"
            "Model attribution is unavailable on this host (`model_name`\n"
            "empty); the process-level correlation variable is not the\n"
            "canonical MPM session identity.\n"
            "\n"
            "Host-specific recovery details (OpenCode plugin lifecycle,\n"
            "system-prompt transformation quirks) are documented in the\n"
            "plugin's README.\n"
        ),
    },
    {
        "name": "mpm-claude-code",
        "tool_prefix": "mcp__mpm__",
        # The default compact MCP surface exposes only these tools
        # natively. Everything else is a canonical destination reached
        # through the CLI fallback `mpm call <tool> --payload ...`; it
        # must not be rendered as a fabricated `mcp__mpm__mpm_*` tool.
        "native_tools": ("mpm_memory", "mpm_context", "mpm_help"),
        "snippet_path": "templates/CLAUDE.md.snippet",
        "copy_paste_outer_begin": "<!-- BEGIN MPM-MANAGED SECTION:claude-code-instructions -->",
        "copy_paste_outer_end": "<!-- END MPM-MANAGED SECTION:claude-code-instructions -->",
        "header": (
            "> **mpm-claude-code adapter.** This managed section is\n"
            "> regenerated by `scripts/install_claude_instructions.py` from\n"
            "> `agent_installation/MPM_AGENT_INTEGRATION_SNIPPETS.md`.\n"
            "> Everything outside the markers is preserved. The Claude Code\n"
            "> tool namespace for the `mpm` MCP server is `mcp__mpm__`; the\n"
            "> canonical block is rendered with that prefix below.\n"
        ),
        "footer": (
            "\n"
            "## Claude Code integration notes\n"
            "\n"
            "### Compact MCP tool surface\n"
            "\n"
            "By default the `mpm` MCP server exposes only three native tools:\n"
            "`mcp__mpm__mpm_memory`, `mcp__mpm__mpm_context`, and\n"
            "`mcp__mpm__mpm_help`. Other MPM tool names in the managed block\n"
            "above are canonical destinations, not native Claude Code tools;\n"
            "reach them through the supported CLI fallback\n"
            "`mpm call <tool> --payload '{\"action\":\"<action>\",\"params\":{...}}'`.\n"
            "`mcp__mpm__mpm_help` action `list` then `show` lists every tool\n"
            "and its CLI route. Set `MPM_EXPOSE_ALL_TOOLS=1` in the MCP\n"
            "server environment to expose the full MCP surface.\n"
            "\n"
            "### Hook and correspondence\n"
            "\n"
            "The `mpm-claude-code` SessionStart hook\n"
            "(`~/.claude/hooks/mpm-session-start`) verifies first-turn wake\n"
            "delivery before the model's first turn. It uses only explicit\n"
            "launch context: `MPM_AGENT_ID` (plus optional `MPM_AGENT_PROJECT`\n"
            "/ `MPM_AGENT_ADDRESS` assertions that must match the registered\n"
            "binding) and the operator-registered workspace binding for Claude\n"
            "Code's `CLAUDE_PROJECT_DIR` (passed as `--project-dir` when set;\n"
            "an unbound workspace or conflicting assertion is refused). It\n"
            "never infers a logical agent or project from the prompt, model,\n"
            "provider, session id, working directory, git remote or host\n"
            "lifecycle id.\n"
            "\n"
            "If orientation is refused or wake delivery cannot be verified,\n"
            "the hook injects an explicit fail-closed notice. Recover with\n"
            "`mcp__mpm__mpm_context` action `read_wake_context` and\n"
            "`read_directives`, and state plainly that orientation could not\n"
            "be confirmed. Do not guess identity or authority.\n"
            "\n"
            "Correspondence follows ICP-001: check the complete inbox on\n"
            "activation, read new messages, and acknowledge only after\n"
            "appropriate disposition — never infer authority from a wake or\n"
            "message alone.\n"
        ),
    },
    {
        "name": "mpm-hermes",
        "tool_prefix": "mcp__mpm__",
        # The default compact MCP surface exposes only these tools
        # natively. Everything else is a canonical destination reached
        # through the CLI fallback `mpm call <tool> --payload ...`; it
        # must not be rendered as a fabricated `mcp__mpm__mpm_*` tool.
        "native_tools": ("mpm_memory", "mpm_context", "mpm_help"),
        "snippet_path": "templates/HERMES.md.snippet",
        "copy_paste_outer_begin": "<!-- BEGIN MPM-MANAGED SECTION:hermes-instructions -->",
        "copy_paste_outer_end": "<!-- END MPM-MANAGED SECTION:hermes-instructions -->",
        "header": (
            "> **mpm-hermes adapter.** This managed section is\n"
            "> regenerated by `scripts/install_hermes_instructions.py` from\n"
            "> `agent_installation/MPM_AGENT_INTEGRATION_SNIPPETS.md`.\n"
            "> Everything outside the markers is preserved. The Hermes\n"
            "> tool namespace for the `mpm` MCP server is `mcp__mpm__`; the\n"
            "> canonical block is rendered with that prefix below.\n"
        ),
        "footer": (
            "\n"
            "## Hermes integration notes\n"
            "\n"
            "### Compact MCP tool surface\n"
            "\n"
            "By default the `mpm` MCP server exposes only three native tools:\n"
            "`mcp__mpm__mpm_memory`, `mcp__mpm__mpm_context`, and\n"
            "`mcp__mpm__mpm_help`. Other MPM tool names in the managed block\n"
            "above are canonical destinations, not native Hermes tools;\n"
            "reach them through the supported CLI fallback\n"
            "`mpm call <tool> --payload '{\"action\":\"<action>\",\"params\":{...}}'`.\n"
            "`mcp__mpm__mpm_help` action `list` then `show` lists every tool\n"
            "and its CLI route. Set `MPM_EXPOSE_ALL_TOOLS=1` in the MCP\n"
            "server environment to expose the full MCP surface.\n"
            "\n"
            "### Hook and correspondence\n"
            "\n"
            "The `mpm-hermes` `pre_llm_call` hook\n"
            "(`~/.hermes/agent-hooks/mpm-pre-llm-call`) verifies first-turn\n"
            "wake delivery before the model call. Hermes fires `pre_llm_call`\n"
            "on every turn; the hook acts only when `extra.is_first_turn` is\n"
            "true and emits `{}` on later turns and resumed sessions. It uses\n"
            "only explicit launch context: `MPM_AGENT_ID` (plus optional\n"
            "`MPM_AGENT_PROJECT` / `MPM_AGENT_ADDRESS` assertions that must\n"
            "match the registered binding) and the operator-registered\n"
            "workspace binding for the Hermes hook payload's `cwd` (passed as\n"
            "`--project-dir`; an unbound workspace or conflicting assertion is\n"
            "refused). It never infers a logical agent or project from the\n"
            "prompt, model, provider, session id, working directory, git\n"
            "remote or host lifecycle id. The framework identity is `hermes`;\n"
            "the logical agent identity and address are operator-supplied\n"
            "(for example `MPM_AGENT_ID=hermes`, `MPM_AGENT_ADDRESS=hermes`),\n"
            "independently of the underlying model.\n"
            "\n"
            "If orientation is refused or wake delivery cannot be verified,\n"
            "the hook injects an explicit fail-closed notice. Recover with\n"
            "`mcp__mpm__mpm_context` action `read_wake_context` and\n"
            "`read_directives`, and state plainly that orientation could not\n"
            "be confirmed. Do not guess identity or authority.\n"
            "\n"
            "Hermes's `on_session_end` hook is observer-only and fires per\n"
            "turn, so this adapter does not auto-write handoffs. The existing\n"
            "MPM session-end handoff contract remains explicit: write one with\n"
            "`mpm_handoff` action `write` (or `mcp__mpm__mpm_context` action\n"
            "`write_handoff` on the compact surface) with `summary`,\n"
            "`commitments` and `open_questions`. The hook carries Hermes's\n"
            "native `session_id` as `MPM_PROVENANCE_FRAMEWORK_SESSION_ID` and\n"
            "the payload's `extra.model` as `MPM_PROVENANCE_MODEL`; it never\n"
            "populates `MPM_PROVENANCE_PARENT_INVOCATION_ID`.\n"
            "\n"
            "Correspondence follows ICP-001: check the complete inbox on\n"
            "activation, read new messages, and acknowledge only after\n"
            "appropriate disposition — never infer authority from a wake or\n"
            "message alone.\n"
        ),
    },
]


# ---------------------------------------------------------------------------
# Block extraction and rendering.
# ---------------------------------------------------------------------------
#
# The canonical-source managed block uses bare canonical tool names
# (`mpm_handoff`, `mpm_memory`, etc.). The block's `<!-- BEGIN MPM MANAGED
# BLOCK -->` markers are universal (one per host-form copy/paste example, plus
# the host-neutral bare canonical at the end).

# Per-token regex on canonical tool REFERENCES (not bare mentions).
# Matches only `` `mpm_X` `` wrapped in backticks, capturing the
# `mpm_X` portion. Prose mentions of bare `mpm_X` outside backticks
# are intentionally NOT matched, so they cannot be transformed by
# accident.
#
# Why backtick-bounded rather than bare-word: the canonical source
# already wraps every tool reference in backticks (consistent with
# the file's prose style), and prose mentions like `mpm_decisions` /
# `mpm_lessons` in the wake-payload description are likewise in
# backticks. Requiring backticks is a stronger guarantee than the
# prior bare-form regex (which matched any `mpm_X` substring).
_MPM_TOKEN_RE = re.compile(r"`(mpm_[a-z]\w*)`")

# Sentence-tail boundary marker: a `.`, `?`, or `!` followed by
# whitespace, newline, or end-of-string. Used to bound the sentence
# containing a given `mpm_X` token.
_SENTENCE_END_RE = re.compile(r"[.!?](?:\s|$)")

# The keyword that flags an invocation reference: `mpm_X action Y`.
# Both singular (`action`) and plural (`actions`) are matched so
# listings like "actions `flush`, `read`, ..." are caught.
_ACTION_RE = re.compile(r"\baction(?:s)?\b")

# Connector words that introduce an action identifier after a tool
# token: "using `read_wake_context`", "action `read_wake_context`",
# "via `read_wake_context`", "with `read_wake_context`". The approved
# behavioural contract (contract version 3.0.0) names the action
# directly — "recover it through `mpm_context` using
# `read_wake_context`" — so the connector word carries the invocation
# signal in place of the literal word "action".
_INVOCATION_CONNECTOR_RE = re.compile(
    r"\b(?:action|actions|using|via|through|with|call|calls|calling"
    r"|invoke|invokes|invoking)\b",
)

# A backticked token, capturing its content.
_BACKTICKED_RE = re.compile(r"`([^`\n]+)`")

# A backticked snake_case identifier names an ACTION of the tool it is
# attached to (e.g. `read_wake_context`). A tool name (`mpm_…`) is a
# second tool, not an action of the first, and is excluded.
_ACTION_IDENT_RE = re.compile(r"^[a-z][a-z0-9]*(?:_[a-z0-9]+)+$")

# The universal managed-block markers (used both in canonical source and in
# the per-host copy/paste examples inside the source).
_BARE_BLOCK_RE = re.compile(
    r"<!-- BEGIN MPM MANAGED BLOCK -->\n.*?<!-- END MPM MANAGED BLOCK -->\n",
    re.DOTALL,
)

# Matches the bold imperative header of a numbered item in the canonical
# managed block, e.g. `1. **Wake on session start.**`. Captures the
# header text inside the bold markers.
_ITEM_HEADER_RE = re.compile(r"^\d+\.\s+\*\*([^*]+?)\*\*\.?\s*", re.MULTILINE)

# Matches the first `` `mpm_X` `` tool reference inside an item, used
# to pair each imperative header with its primary tool reference for
# prose rewriting checks (see render_for_host).
_ITEM_TOOL_RE = re.compile(r"`(mpm_[a-z]\w*)`")

# Matches an explicit action name in an item, used by render_for_host
# to distinguish invocation references from prose references: an item
# that says `<tool> action \`<name>\`` (e.g. `mpm_context` action
# `write_handoff`) is an invocation, so its tool token receives the
# host's transport prefix. An item that mentions a tool in prose only
# (no `action` keyword in the same sentence) keeps the bare token.
# The original "primer bullet" wording is historical; the regex is
# still correct under that definition and the primer no longer exists.
_ITEM_ACTION_RE = re.compile(
    r"`(mpm_[a-z]\w*)`\s+action\s+`([a-z][a-z_]*[a-z])`"
)


# ---------------------------------------------------------------------------

def _names_action(span: str) -> bool:
    """Return True when `span` — the text between a tool token and the
    end of its sentence — names an ACTION of that tool.

    An action identifier is a backticked snake_case name that is not a
    tool name, introduced by an invocation connector word ("using",
    "action", "via", "with", ...). This is what makes the approved
    contract's phrasing — "recover it through `mpm_context` using
    `read_wake_context`" — an invocation reference, even though the
    sentence never says "action".
    """
    for m in _BACKTICKED_RE.finditer(span):
        ident = m.group(1)
        if ident.startswith("mpm_"):
            continue  # a second tool, not an action of the first
        if not _ACTION_IDENT_RE.match(ident):
            continue  # not an action-shaped identifier (a value, a path)
        if _INVOCATION_CONNECTOR_RE.search(span[:m.start()]):
            return True
    return False


def render_for_host(
    block: str,
    prefix: str,
    native_tools: Iterable[str] | None = None,
) -> str:
    """Return the canonical block rendered for one host.

    The renderer applies the host's transport-namespace prefix only to
    `` `mpm_X` `` tokens that occur in an invocation context within the
    same sentence. A token is in an invocation context when either:

      * the sentence carries the `action` keyword ("`mpm_X` action
        `Y`"), or
      * the sentence names a backticked action identifier attached to
        the token by an invocation connector ("`mpm_X` using `Y`").

    Tool references that appear in prose — with no invocation signal in
    the same sentence — are preserved (NOT rewritten) so the renderer
    does not accidentally transform names that happen to appear in
    explanatory prose.

    When ``native_tools`` is supplied, only those canonical tool names
    are prefixed; invocation references to other tools stay as bare
    canonical destinations (reached via the documented CLI fallback)
    instead of becoming tool identifiers the host does not expose.

    With an empty prefix (OpenCode, Pi), the result is byte-identical
    to the input block.
    """
    if not prefix:
        return block
    native = set(native_tools) if native_tools is not None else None
    out: list[str] = []
    cursor = 0
    for m in _MPM_TOKEN_RE.finditer(block):
        sentence_end_m = _SENTENCE_END_RE.search(block, m.end())
        sentence_end = sentence_end_m.start() if sentence_end_m else len(block)
        span = block[m.end():sentence_end]
        token = m.group(1)
        if native is not None and token not in native:
            continue
        if _ACTION_RE.search(block, m.end(), sentence_end) or _names_action(span):
            out.append(block[cursor:m.start()])
            out.append(f"`{prefix}{token}`")
            cursor = m.end()
        # else: prose mention — leave the original `` `mpm_X` `` in place
        # by NOT advancing the cursor past it. The trailing
        # out.append(block[cursor:]) below carries it through verbatim.
    out.append(block[cursor:])
    return "".join(out)


def render_adapter_block(block: str, adapter: dict) -> str:
    """Render the canonical block for one adapter specification."""
    return render_for_host(
        block, adapter["tool_prefix"], adapter.get("native_tools"),
    )


def extract_canonical_block(text: str) -> str:
    """Return the host-neutral canonical managed block — the LAST
    occurrence of the universal managed-block markers in the
    canonical source. The earlier occurrences are the pre-rendered
    per-host copies in the copy/paste example section."""
    matches = list(_BARE_BLOCK_RE.finditer(text))
    if not matches:
        raise ValueError(
            "no canonical managed block found (missing <!-- BEGIN/END "
            "MPM MANAGED BLOCK --> markers)",
        )
    return matches[-1].group(0)


def extract_copy_paste_block(
    text: str, outer_begin: str, outer_end: str, adapter_name: str,
) -> str:
    """Return the managed-block content inside the host-specific
    copy/paste example for one host. Used for byte-equivalence
    verification only — the example is hand-written prose and the
    rendered canonical block must equal its inner managed block.

    The outer wrapper markers may also appear in surrounding prose
    (e.g., "the block must sit between `<!-- BEGIN ... -->` and
    `<!-- END ... -->`"). We skip prose matches that do not contain
    an inner managed block and return the first match that does.
    """
    pat = re.compile(re.escape(outer_begin) + r"(.*?)" + re.escape(outer_end),
                     re.DOTALL)
    for m in pat.finditer(text):
        section = m.group(1)
        inner = _BARE_BLOCK_RE.search(section)
        if inner:
            return inner.group(0)
    raise ValueError(
        f"no copy/paste example with an inner managed block found "
        f"for {adapter_name} (looked for {outer_begin!r} ... "
        f"{outer_end!r} wrapper containing "
        f"<!-- BEGIN/END MPM MANAGED BLOCK -->)",
    )


def compose_snippet(block: str, header: str, footer: str) -> str:
    parts = [header, block, footer]
    return "".join(p if p.endswith("\n") else p + "\n" for p in parts).rstrip("\n") + "\n"


def render_all(canonical_path: Path, adapter_root: Path) -> dict[str, str]:
    """Render every adapter's template snippet."""
    text = canonical_path.read_text(encoding="utf-8")
    block = extract_canonical_block(text)
    return {
        a["name"]: compose_snippet(
            render_adapter_block(block, a), a["header"], a["footer"],
        )
        for a in ADAPTERS
    }


def copy_paste_rendered(canonical_path: Path) -> dict[str, str]:
    """Return the rendered canonical block for each host as it would
    appear inside that host's copy/paste example. Used for drift
    verification."""
    text = canonical_path.read_text(encoding="utf-8")
    block = extract_canonical_block(text)
    out = {}
    for a in ADAPTERS:
        out[a["name"]] = render_adapter_block(block, a)
    return out


def adapter_dir(adapter_root: Path, adapter: dict) -> Path:
    return adapter_root / adapter["name"]


def snippet_path(adapter_root: Path, adapter: dict) -> Path:
    return adapter_dir(adapter_root, adapter) / adapter["snippet_path"]


def copy_paste_example_path(canonical_path: Path, adapter: dict) -> None:
    """The copy/paste example lives inside the canonical source
    file (it is not a separate file). Path is virtual; the caller
    has already loaded the file."""
    return None


# ---------------------------------------------------------------------------
# README managed-block example.
# ---------------------------------------------------------------------------
#
# The root README documents the managed block so humans and agents
# onboarding to MPM can see it without reading the installer tree. That
# copy must never be hand-maintained: a second manual copy is exactly
# the drift the renderer exists to prevent.
#
# The README example is HOST-NEUTRAL: it renders the bare canonical
# block (no transport prefix, no host header/footer), because the
# README is not host documentation. A host-specific prefix here would
# teach readers to copy a block that does not match their own host.
#
# The renderer owns exactly the span between the two markers below.
# Everything outside them in README.md is human-authored and is never
# read or rewritten by this script.

README_BEGIN_MARKER = "<!-- BEGIN MPM-MANAGED README:managed-block -->"
README_END_MARKER = "<!-- END MPM-MANAGED README:managed-block -->"

README_RELATIVE_PATH = "README.md"


def readme_path(repo_root: Path) -> Path:
    """Locate the root README.md from the agent_installation dir."""
    return repo_root / README_RELATIVE_PATH


def render_readme_block(canonical_path: Path) -> str:
    """Return the full text the renderer owns inside README.md —
    markers included — for the host-neutral canonical managed block.

    The block is wrapped in a fenced ```markdown code block so the
    example renders as a copyable literal in the README rather than
    being interpreted as README formatting. The canonical block
    contains no triple-backtick fence of its own (asserted by the
    parity tests), so the fence is unambiguous.
    """
    block = extract_canonical_block(canonical_path.read_text(encoding="utf-8"))
    # `render_for_host(block, "")` is the identity transform by
    # contract. Calling it keeps the README copy on the same rendering
    # path as every adapter snippet rather than special-casing it.
    block = render_for_host(block, "")
    body = block.rstrip("\n")
    return (
        f"{README_BEGIN_MARKER}\n"
        f"<!-- Generated by agent_installation/scripts/"
        f"render_managed_blocks.py from\n"
        f"     agent_installation/MPM_AGENT_INTEGRATION_SNIPPETS.md.\n"
        f"     Do not edit between these markers. -->\n"
        f"```markdown\n"
        f"{body}\n"
        f"```\n"
        f"{README_END_MARKER}\n"
    )


def _split_readme(text: str) -> tuple[str, str, str] | None:
    """Return (before, owned, after) for the README's managed span.

    Returns None when the markers are missing or unbalanced — the
    caller treats that as drift and the write path re-creates the span.
    """
    begin = text.find(README_BEGIN_MARKER)
    if begin == -1:
        return None
    end = text.find(README_END_MARKER, begin + len(README_BEGIN_MARKER))
    if end == -1:
        return None
    end += len(README_END_MARKER)
    if text[end:end + 1] == "\n":
        end += 1
    return text[:begin], text[begin:end], text[end:]


def readme_drift(repo_root: Path, expected: str) -> str | None:
    """Return a human-readable drift report, or None when in parity."""
    path = readme_path(repo_root)
    if not path.is_file():
        return f"{path} does not exist"
    split = _split_readme(path.read_text(encoding="utf-8"))
    if split is None:
        return (
            f"{path} is missing the managed-block markers "
            f"({README_BEGIN_MARKER} ... {README_END_MARKER})"
        )
    _, actual, _ = split
    if actual == expected:
        return None
    diff = "".join(
        difflib.unified_diff(
            actual.splitlines(keepends=True),
            expected.splitlines(keepends=True),
            fromfile=f"checked-in:{path}",
            tofile="rendered:README managed-block example",
            n=3,
        )
    )
    return f"--- README DRIFT: {path} ---\n{diff}"


def write_readme_block(repo_root: Path, expected: str) -> bool:
    """Replace only the renderer's owned span in README.md.

    Returns True if the file was written, False if it was already in
    parity. Human-authored content outside the markers is preserved
    byte-for-byte: we never rewrite the `before`/`after` spans.
    """
    path = readme_path(repo_root)
    if not path.is_file():
        raise SystemExit(
            f"cannot render README managed block: {path} does not exist",
        )
    text = path.read_text(encoding="utf-8")
    split = _split_readme(text)
    if split is None:
        raise SystemExit(
            f"cannot render README managed block: {path} is missing or has "
            f"unbalanced markers ({README_BEGIN_MARKER} ... "
            f"{README_END_MARKER}). Add the markers, then re-run.",
        )
    before, actual, after = split
    if actual == expected:
        return False
    path.write_text(before + expected + after, encoding="utf-8")
    return True


# ---------------------------------------------------------------------------
# CLI
# ---------------------------------------------------------------------------

def _write_all(rendered: dict[str, str], adapter_root: Path) -> list[Path]:
    written = []
    for adapter in ADAPTERS:
        target = snippet_path(adapter_root, adapter)
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(rendered[adapter["name"]], encoding="utf-8")
        written.append(target)
    return written


def _diff_snippets(rendered: dict[str, str], adapter_root: Path) -> list[str]:
    diffs = []
    for adapter in ADAPTERS:
        target = snippet_path(adapter_root, adapter)
        existing = target.read_text(encoding="utf-8") if target.is_file() else ""
        expected = rendered[adapter["name"]]
        if existing == expected:
            continue
        diff = "".join(
            difflib.unified_diff(
                existing.splitlines(keepends=True),
                expected.splitlines(keepends=True),
                fromfile=f"checked-in:{target.name}",
                tofile=f"rendered:{adapter['name']}/{adapter['snippet_path']}",
                n=3,
            )
        )
        diffs.append(f"--- DRIFT: {adapter['name']} ({target}) ---\n{diff}")
    return diffs


def _diff_copy_paste(canonical_path: Path) -> list[str]:
    """Verify each host's copy/paste example matches the
    transport-rendered version of the bare canonical block."""
    text = canonical_path.read_text(encoding="utf-8")
    rendered_for_host = copy_paste_rendered(canonical_path)
    diffs = []
    for adapter in ADAPTERS:
        actual = extract_copy_paste_block(
            text,
            adapter["copy_paste_outer_begin"],
            adapter["copy_paste_outer_end"],
            adapter["name"],
        )
        expected = rendered_for_host[adapter["name"]]
        if actual == expected:
            continue
        diff = "".join(
            difflib.unified_diff(
                actual.splitlines(keepends=True),
                expected.splitlines(keepends=True),
                fromfile=f"copy/paste example:{adapter['name']}",
                tofile=f"rendered canonical block:{adapter['name']}",
                n=3,
            )
        )
        diffs.append(
            f"--- COPY/PASTE DRIFT: {adapter['name']} ---\n{diff}",
        )
    return diffs


def _print_block_for_dump(canonical_path: Path) -> int:
    text = canonical_path.read_text(encoding="utf-8")
    block = extract_canonical_block(text)
    sys.stdout.write(block)
    return 0


def _select_adapters(only: str | None) -> list[dict]:
    if not only:
        return list(ADAPTERS)
    matches = [a for a in ADAPTERS if a["name"] == only]
    if not matches:
        raise SystemExit(
            f"unknown adapter: {only}; choices: " + ", ".join(a["name"] for a in ADAPTERS),
        )
    return matches


def main(argv: Iterable[str] | None = None) -> int:
    here = Path(__file__).resolve().parent
    agent_installation_root = here.parent
    canonical_path = agent_installation_root / "MPM_AGENT_INTEGRATION_SNIPPETS.md"

    ap = argparse.ArgumentParser(description=__doc__.split("\n\n", 1)[0])
    ap.add_argument("--check", action="store_true",
                    help="Render in memory; diff against checked-in "
                         "snippets and copy/paste examples; exit 1 on drift.")
    ap.add_argument("--only", help="Render only the named adapter.")
    ap.add_argument("--dump", choices=("canonical",),
                    help="Print the universal canonical managed block to "
                         "stdout and exit.")
    ap.add_argument("--adapter-root", type=Path,
                    default=agent_installation_root,
                    help="Path to agent_installation/ (default: alongside "
                         "this script).")
    ap.add_argument("--repo-root", type=Path,
                    default=agent_installation_root.parent,
                    help="Repository root containing README.md (default: "
                         "the parent of agent_installation/).")
    ap.add_argument("--skip-readme", action="store_true",
                    help="Do not render or check the README managed-block "
                         "example (for adapter-only debugging).")
    args = ap.parse_args(list(argv) if argv is not None else None)

    if args.dump == "canonical":
        return _print_block_for_dump(canonical_path)

    selected = _select_adapters(args.only)
    global ADAPTERS
    original_adapters = ADAPTERS
    ADAPTERS = selected

    try:
        rendered = render_all(canonical_path, args.adapter_root)
        readme_rendered = (
            None if args.skip_readme
            else render_readme_block(canonical_path)
        )

        if args.check:
            diffs = _diff_snippets(rendered, args.adapter_root)
            cpdiffs = _diff_copy_paste(canonical_path)
            all_diffs = diffs + cpdiffs
            readme_ok = True
            if readme_rendered is not None:
                drift = readme_drift(args.repo_root, readme_rendered)
                if drift is not None:
                    all_diffs.append(drift)
                    readme_ok = False
            if all_diffs:
                sys.stderr.write("\n\n".join(all_diffs))
                sys.stderr.write(
                    f"\n\n[render_managed_blocks] {len(all_diffs)} drift(s) "
                    f"detected. Re-run without --check to regenerate.\n",
                )
                return 1
            readme_note = (
                "; README managed-block example in parity"
                if readme_ok else ""
            )
            print(
                f"[render_managed_blocks] {len(selected)} adapter(s) "
                f"in byte-for-byte parity with canonical source; "
                f"{len(ADAPTERS)} copy/paste example(s) in parity"
                f"{readme_note}.",
            )
            return 0

        written = _write_all(rendered, args.adapter_root)
        for p in written:
            print(f"[render_managed_blocks] wrote {p}")
        if readme_rendered is not None:
            if write_readme_block(args.repo_root, readme_rendered):
                print(
                    f"[render_managed_blocks] wrote managed-block example "
                    f"in {readme_path(args.repo_root)}",
                )
        # Also report copy/paste parity (informational only during write).
        cpdiffs = _diff_copy_paste(canonical_path)
        if cpdiffs:
            sys.stderr.write("\n\n".join(cpdiffs))
            sys.stderr.write(
                "\n[render_managed_blocks] WARNING: copy/paste examples "
                "diverged from canonical — edit them in the snippets file "
                "to match the rendered block.\n",
            )
        return 0
    finally:
        ADAPTERS = original_adapters


if __name__ == "__main__":
    sys.exit(main())
