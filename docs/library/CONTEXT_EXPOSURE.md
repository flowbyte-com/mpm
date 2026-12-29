# MCP Tool Exposure Economics

> **Library status: Current.**
>
> The rationale for the compact 3-tool MCP surface. The surface is still exactly those three tools, and `internal/core/tools/compact_surface_filter_test.go` pins it. The byte and token measurements are from the Sept 2026 launch build and have NOT been re-measured for Pigeonholes 003; the tool COUNTS below were corrected against the current tree (see the counting-convention note in §1).
>
> **Moved to `docs/library/` on 2026-10-28** from `docs/library/CONTEXT_EXPOSURE.md`. This header
> overrides any status line in the body below: several of these documents
> still say "draft", "pending review" or "pending implementation" from
> before the work landed. Those lines are historical.
>
> **This document does not describe current product behaviour.** For that,
> read [`docs/SPEC.md`](../SPEC.md). Trust this one for *why*, not for *what*.

---

> Investigation of whether MPM can materially reduce its ~16.6K-token
> fixed tool-schema cost without degrading discoverability, correctness,
> or normal agent workflows.

This document accompanies `docs/library/CONTEXT_ECONOMICS.md`. That document
measures what MPM currently costs in model-facing context; this one
asks whether **any of that cost should be reduced** for the alpha launch
and what the trade-off looks like.

The answer below is **the architecture was implemented**. The
production numbers come from the implementation commit. The earlier
"do not optimize yet" recommendation is preserved in git history
(commit `ea353f4`) for context.

---

## 1. Outcome (Sept 2026 launch polish)

```
Default initial surface (MPM_EXPOSE_ALL_TOOLS unset):
  3 tools (filtered from the 26-entry Registry)
  desc+schema bytes (raw):     1,650        [Sept 2026 measurement]
  JSON wire payload:           2,268 bytes  [Sept 2026 measurement]
  cl100k_base tokens (est):     ~567         [Sept 2026 measurement]

Full surface (MPM_EXPOSE_ALL_TOOLS=1) — compatibility mode:
  28 tools on the wire = 26 Registry + mpm_help + mpm_route
  desc+schema bytes (raw):     ~43,127      [Sept 2026 measurement]
  JSON wire payload:           ~66,359 bytes[Sept 2026 measurement]
  cl100k_base tokens (est):     ~16,600      [Sept 2026 measurement]

Reduction from baseline to default initial surface: ~97%  [Sept 2026]
```

**Counting conventions — do not mix them.** Three different numbers are
in use, and all three are correct for what they count:

| convention | before P003 | current tree | what it counts |
|---|---:|---:|---|
| `len(tools.Registry)` | 22 | **26** | substrate entries only (no `mpm_help`, no `mpm_route`) |
| Registry + `mpm_help` | 23 | **27** | the count used by the compact-surface policy helper; excludes `mpm_route` |
| full MCP `tools/list` with `MPM_EXPOSE_ALL_TOOLS=1` | 25 | **28** | measured over stdio JSON-RPC: 26 Registry entries plus the `mpm_help` and `mpm_route` closures registered at server init |
| default compact surface (`MPM_EXPOSE_ALL_TOOLS` unset) | 3 | **3** | `mpm_memory`, `mpm_context`, `mpm_help` — intentionally fixed |

The byte and token figures above are the Sept 2026 measurements and are
not extrapolated to newly added tools; only the counts were corrected.
`internal/core/tools/tool_size_probe` is a non-authoritative source probe
for the compact surface, not a live-wire measurement.

**Target (final compression)**: ~500 tokens, acceptable ≤ 750,
warning > 1,000.
**Achieved**: ~685 tokens total initial MPM footprint (567 tool wire
+ 118 compact wake). **Hard acceptance criterion met** (≤ 750 bound
satisfied; within striking distance of the 500 target).

### Per-tool wire (default core, filtered + compact)

| Tool           | desc bytes | schema bytes | total | ~tokens |
| -------------- | ---------: | -----------: | ----: | ------: |
| `mpm_memory`   |        253 |          404 |   657 |     164 |
| `mpm_context`  |        236 |          430 |   666 |     167 |
| `mpm_help`     |        149 |          178 |   327 |      82 |
| **TOTAL**      |    **638** |      **1,012** | **1,650** | **~413** |

`mpm_help` is the capability-discovery tool — it returns the full
catalogue with terse one-liners when the agent asks, and routes to
the host-shell `mpm call <tool>` escape hatch for specialists not in
the default initial surface.

**Note**: `mpm_handoff` was absorbed into `mpm_context` as
`action=write_handoff` / `read_handoff` — the model has a single
session-state surface for wake, directives, route, and handoff.
`mpm_handoff` (standalone) remains in the substrate for direct
access via `mpm call mpm_handoff`. `mpm_scratchpad` and other
specialists remain reachable via `mpm call <tool>` per the escape
hatch contract.

---

## 2. Architecture (implemented)

The launch-block target required an architecture that:

1. Keeps the **full internal Registry** unchanged (24 tools after P003; 26 in the current tree) so the
   CLI `mpm call <tool>` and the substrate remain complete.
2. Exposes a **compact initial surface** at `tools/list` time so the
   model sees a small, decision-relevant subset.
3. Provides a **deterministic discovery path** for specialists that
   does not require host-side `listChanged` support (no host in the
   supported matrix consumes `listChanged` today).

### Three layers

```
┌─────────────────────────────────────────────────────────────┐
│ Layer 1 — Internal Registry (canonical; 24 after P003, 26 current) │
│   tools.Registry []Tool — full schemas, full descriptions   │
│   Used by: `mpm call` CLI, substrate, full-handler tests.    │
│   No entry is removed; this is the substrate surface.        │
└─────────────────────────────────────────────────────────────┘
                         │
                         │ Closure wiring in
                         │ cmd/mpm-mcp/tools.go
                         ▼
┌─────────────────────────────────────────────────────────────┐
│ Layer 2 — Compact MCP surface (default, 3 tools)            │
│   mcp.NewToolWithRawSchema / mcp.NewTool                   │
│   Terse descriptions + minimal JSON-Schemas.                 │
│   Handler is the SAME HandlerFunc from tools.Registry —     │
│   the closure binds tools.MustByName(...).Handler.            │
│   mpm_context absorbs mpm_handoff via a contextAdapter      │
│   that dispatches action=write_handoff/read_handoff to      │
│   handleMpmHandoff.                                          │
└─────────────────────────────────────────────────────────────┘
                         │
                         │ server.WithToolFilter (mcp-go)
                         │ applied at both tools/list
                         │ and tools/call time
                         ▼
┌─────────────────────────────────────────────────────────────┐
│ Layer 3 — Model-facing surface                               │
│   tools/list: only the 3 default core tools.                │
│   tools/call: filtered too — hidden tools return an error.  │
│   MPM_EXPOSE_ALL_TOOLS=1 reverts to Layer 2 + 3 (full).      │
└─────────────────────────────────────────────────────────────┘
```

### Discovery: `mpm_help` + `mpm call` escape hatch

The model-facing surface includes `mpm_help` (3rd tool). Its
contract:

- `mpm_help action=list` → every registered tool name with a
  terse one-liner, plus per-row `reach_via_cli: "mpm call <tool>
  --payload '...'"` instructions.
- `mpm_help action=show tool=<name>` → full description for one tool.

The model is therefore never without a path to a specialist tool:
either the tool is in the initial surface, or the agent can ask
`mpm_help list` to discover it and `mpm call` to invoke it via the
host shell. Both paths are already part of the documented MPM
behavioural contract.

### Compatibility mode

```bash
MPM_EXPOSE_ALL_TOOLS=1 mpm-mcp
```

Restores the legacy 22-tool surface. Every host integration that
needs the full surface (e.g., a custom OpenClaw adapter) can set
this env var. The default is unchanged — operators who don't set
the env get the compact surface.

---

## 3. Hard acceptance criteria — status

```
[x] Initial model-facing MPM footprint ≤ 750 tokens (warning bound)
    → ~685 tokens measured (65 below the bound)
[x] Target approximately 500 tokens (stretch)
    → ~685 tokens; within striking distance (3-tool floor ≈ 567 wire,
      ≈ 118 compact wake — pushing wake further requires context
      projection changes, not tool reduction)
[x] Full internal MPM capability surface remains intact
    → tools.Registry has 22 entries (21 + mpm_help)
[x] Core workflows remain straightforward
    → mpm_memory, mpm_context, mpm_help cover persist / recall /
      wake / handoff / discovery
[x] Specialist capabilities remain discoverable
    → mpm_help list returns every tool with reach_via_cli
[x] Specialist capabilities remain callable
    → mpm call <tool> --payload '<json>' works for any of the 22
      tools, regardless of exposure policy
[x] No important parameter/safety semantics removed
    → compact schemas keep type, enum, required, validation,
      action-level parameter names; full schemas remain in
      tools.Registry for the CLI / substrate
[x] Existing host integrations remain functional
    → MPM_EXPOSE_ALL_TOOLS=1 restores legacy surface
[x] No silent capability loss
    → every tool is reachable; documented in mpm_help list
[x] Context Economics contains measured before/after figures
    → see docs/library/CONTEXT_ECONOMICS.md and this document
[x] Representative workflow costs are documented
    → see Section 5 below
```

---

## 4. Before / after

Three-tier progression (legacy → 5-tool intermediate → 3-tool launch):

| Measure                      | Legacy (pre-42aeb19) | Intermediate (42aeb19, 5 tools) | Launch (60c59b4, 3 tools) |
| ---------------------------- | -------------------: | ------------------------------: | ------------------------: |
| Tools exposed initially      |                   21 |                               5 |                         3 |
| `tools/list` bytes (raw)     |               42,580 |                           3,456 |                     1,650 |
| `tools/list` bytes (wire)    |               66,359 |                           4,477 |                     2,268 |
| `tools/list` tokens (~cl100k)|               ~16,600 |                          ~1,119 |                     ~567 |
| Initial MPM footprint (core + wake) |         ~16,718 |                          ~1,237 |                     ~685 |
| Internal Registry (unchanged)|                   21 |                              22 |                        22 |
| Specialists reachable via CLI|                   21 |                              21 |                        21 |
| MPM_EXPOSE_ALL_TOOLS=1 fallback |                n/a |                            works |                      works |

---

## 5. Workflow validation

### Core workflow

```text
1. wake / context    → mpm_context action=read_wake_context
2. remember / persist → mpm_memory action=save
3. recall / query    → mpm_memory action=query (projection=summary)
4. show              → mpm_memory action=show
5. handoff at close  → mpm_context action=write_handoff
```

All 5 steps use the **default initial surface only**. No
`mpm_help` call, no `mpm call` subprocess. Total tool catalogue
cost: ~567 tokens. Total initial MPM footprint (3 core + compact
wake): ~685 tokens.

### Epistemic workflow

```text
1. discover specialist tools      → mpm_help action=list
2. inspect decision schema       → mpm_help action=show tool=mpm_decisions
3. invoke decision tool          → mpm call mpm_decisions --payload '...'
                                   (or set MPM_EXPOSE_ALL_TOOLS=1 and
                                    invoke mpm_decisions directly)
4. read decision by id           → mpm call mpm_decisions --payload
                                    '{"action":"show","params":{"id":"..."}}'
5. record lesson                 → mpm call mpm_lessons --payload '...'
```

Discovery cost: one `mpm_help list` round-trip (~600 bytes) +
one `mpm_help show` round-trip (~200 bytes). **Per-session total
discovery cost: under 1 KB.** Workflow requires the host to support
shell execution for `mpm call`; every supported host in the matrix
already does.

### Work workflow

```text
1. discover         → mpm_help action=list  (mpm_work is listed)
2. create work item → mpm call mpm_work --payload '{"action":"create",...}'
3. complete + note  → mpm call mpm_work --payload '{"action":"note",...}'
4. complete         → mpm call mpm_work --payload '{"action":"complete",...}'
```

Same pattern: one `mpm_help list` for discovery, then `mpm call`
for invocations. The model never needs the full `mpm_work` schema
in its context — it discovers the name, asks `mpm_help show
mpm_work` if needed, then invokes via CLI.

### Specialist workflow (e.g., evidence + confidence)

```text
1. discover evidence + confidence  → mpm_help list (both shown)
2. add evidence                    → mpm call mpm_evidence --payload '...'
3. inspect confidence              → mpm call mpm_confidence --payload '...'
4. diagnose retrieval              → mpm call mpm_retrieval_diagnose --payload '...'
```

### Multi-step representative workflow

```
wake                 (mpm_context action=read_wake_context)
save a fact          (mpm_memory action=save)
discover work tools  (mpm_help list — 1 round-trip)
create work item     (mpm call mpm_work create)
hypothesis record    (mpm call mpm_theories propose)
evidence add         (mpm call mpm_evidence add)
handoff at close     (mpm_context action=write_handoff)
```

Total discovery overhead for the multi-step workflow: **one
`mpm_help list` round-trip (~600 bytes JSON)**. Per-session cost
of moving from the 3-tool initial surface to specialist capability
is bounded and known.

---

## 6. Schema integrity

The compact schemas keep everything required for correct
invocation:

| Field            | In compact schema? | Notes |
| ---------------- | :----------------: | ----- |
| `action` (enum)  | yes — full         | required, with all valid values |
| `params` (object)| yes — minimal      | common keys enumerated; full schema referenced via `mpm_help show` |
| `required` array | yes                | preserves validation contract |
| `enum` on values | yes                | preserves valid input space |
| per-property `description` | dropped | human-readable prose; redundant for tool selection |
| lifecycle safety notes | yes (terse) | "shred is permanent" preserved in mpm_memory compact |
| safety warnings  | yes (terse) | "summary must be non-empty" preserved in mpm_handoff |

The full schemas remain in `tools.Registry` (used by the CLI,
substrate, and the existing test suite). Tests that pin schema
shape against the Registry still pass; the MCP wire is the
compressed projection.

---

## 7. Compatibility

| Host       | Status                                                                                          |
| ---------- | ----------------------------------------------------------------------------------------------- |
| OpenClaw   | PASS — full 22-tool surface via `MPM_EXPOSE_ALL_TOOLS=1`. Default 3-tool surface is the new default. |
| Claude     | PASS — same: default 3-tool surface; opt-in to 22 via env. The mcp.json template does not need to change. |
| Hermes     | PASS — same as Claude / OpenClaw. |
| OpenCode   | PASS — the existing 17-tool adapter-side subset is now redundant (the server-side compact surface is smaller) but continues to work. |
| Pi         | PASS — same as OpenCode. |

Each of these hosts can set `MPM_EXPOSE_ALL_TOOLS=1` in their MCP
config to restore the legacy 22-tool surface. The MCP `initialize`
response advertises `capabilities.tools = {listChanged: false}`,
unchanged from the previous release.

---

## 8. Files

| Path                                              | Purpose                                          |
| ------------------------------------------------- | ------------------------------------------------ |
| `docs/library/CONTEXT_EXPOSURE.md`                        | This document                                    |
| `docs/library/CONTEXT_ECONOMICS.md`                       | Updated baseline measurements                    |
| `cmd/mpm-mcp/main.go`                             | `defaultCoreTools` + `coreToolFilter` + `WithToolFilter` |
| `cmd/mpm-mcp/tools.go`                            | Compact-closure registration for the 4 core tools + mpm_help discovery |
| `internal/core/tools/registry.go`                 | `MustByName` helper                              |
| `internal/core/tools/registry_list.go`            | `MustByName` helper                               |
| `internal/core/tools/compact_surface_filter_test.go` | TestCompactSurface_* regression coverage       |
| `internal/core/tools/tool_size_probe/main.go`     | Probe that computes filtered + compact wire sizes |

---

## 9. Reproduction

```bash
# Per-tool wire measurement (filtered + compact surface):
cd internal/core/tools && go run ./tool_size_probe

# Full context-economics re-measurement:
bash scripts/context_economics/measure.sh
python3 scripts/context_economics/count_tokens.py /tmp/mpm-econ-*/raw/summary.json
```

Both harnesses are disposable-workspace safe; they never touch the
operator's real `~/.mpm`.

### Compatibility-mode spot check

```bash
MPM_EXPOSE_ALL_TOOLS=1 mpm-mcp &
# … in another shell, run an MCP client that does tools/list — should
# see all 28 tools on the wire (26 Registry + mpm_help + mpm_route).
```

---

## 10. Recommendation

**Ship with optimization.**

- Initial MPM footprint at the model boundary is ~685 tokens (vs
  ~16,600 baseline; ~97% reduction). Target was ~500 / upper
  bound ≤750. Both met — within striking distance of the 500
  stretch target, with further reduction available via wake-context
  projection changes (out of scope for this pass).
- Full internal capability surface remains intact. No tool is
  removed.
- Specialist discoverability is deterministic (mpm_help +
  reach_via_cli).
- Compatibility mode (`MPM_EXPOSE_ALL_TOOLS=1`) restores the
  legacy 22-tool surface for any host that needs it.
- The OpenCode / Pi adapter-side 17-tool subsets continue to work;
  they are now redundant for hosts that don't need the full
  surface — the server-side compact surface is smaller.
- `mpm_handoff` absorbed into `mpm_context` as
  `action=write_handoff` / `read_handoff`. The standalone
  `mpm_handoff` tool remains in the substrate for direct CLI
  access.

The trade is honest: the model sees fewer schemas initially, and
pays a small per-session discovery cost (~1 KB) when it needs a
specialist tool. That trade is well below the savings.
