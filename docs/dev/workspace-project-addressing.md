# Workspace-derived project addressing — operator instructions

Status: implementation at baseline `7027421e` on branch `wpa-project-binding`.
Commission: Omega `msg-25de8a3a00d9d88a`; contract review: Charlie decision
`510a41def13049cf` and addendum `msg-6cd18f10784e0d3a`. This file is a
session/design record and operator guide; `docs/SPEC.md` §6.20 owns the
public contract.

## What this adds

A session opened in a registered local project directory (or a linked
Git worktree of a registered repository) can receive the **exact existing
`cpj-` project** as explicit input to the existing orientation resolver.
It answers the case where the same logical label `alpha` is configured in
two projects: each bound workspace gets its own project-qualified mailbox
context. It does **not** derive a project from a path, add a second
registry, add an ACL, or change the gateway.

## Operator workflow

```bash
# 1. The project identities must already exist (operator-only).
mpm assignment create-project --id cpj-aaaa000000000001 --json
mpm assignment create-project --id cpj-bbbb000000000002 --json

# 2. Orient the same label in both projects (distinct addresses).
mpm orientation configure --agent alpha --project cpj-aaaa000000000001 \
    --address alpha --current --json
mpm orientation configure --agent alpha --project cpj-bbbb000000000002 \
    --address alpha-two --json

# 3. Register local identities (operator-only).
mpm assignment bind-project --project-id cpj-aaaa000000000001 \
    --dir /srv/mpm --json
mpm assignment bind-project --project-id cpj-bbbb000000000002 \
    --dir /srv/gateway --json

# 4. Inspect / change registrations.
mpm assignment list-bindings --json
mpm assignment resolve-binding --dir /srv/mpm --json
mpm assignment unbind-project --dir /srv/mpm --json
mpm assignment bind-project --project-id cpj-bbbb000000000002 \
    --dir /srv/mpm --rebind --json
```

A Git repository is keyed by its **common Git directory**, so a linked
worktree of `/srv/mpm` resolves to the same project without another
registration. An unrelated repository — even one with the same Git
remote — is unbound until registered. A non-Git directory is keyed by its
canonical path; a nested directory is matched by registered ancestors, and
two ancestors pointing at different projects produce `ambiguous_binding`
instead of a guess.

## Ordinary session-facing flow

```bash
mpm orientation resolve --agent alpha --project-dir /srv/mpm --json
# status=ok, project_id=cpj-aaaa000000000001, address=alpha

mpm call mpm_orientation --payload \
  '{"action":"resolve","params":{"agent_id":"alpha","project_dir":"/srv/gateway"}}'
# status=ok, project_id=cpj-bbbb000000000002, address=alpha-two
```

Without `--project-dir` the previous behaviour is unchanged: explicit
`--project`, then the single current orientation. No launch label still
produces `missing_agent_context`.

## Refusals

`unbound_workspace` (register the directory first), `ambiguous_binding`
(select a project explicitly), `conflicting_binding` (an explicit project
contradicts the registration), `invalid_project_dir`. A refusal carries
no project id, address or retrieval instruction. No project, orientation,
mailbox or assignment is ever created by a lookup.

## Constraints carried from the accepted contract

- A Git remote, an arbitrary `.mpm-project-id` file, a lifecycle `pj_` id,
  a directory basename and an unregistered cwd never independently select
  a `cpj-` project.
- The binding lives in the existing `projects` substrate; no second
  registry, name resolver, agent hierarchy, policy engine or ACL.
- Workspace/DB (`MPM_WORKSPACE`) remains the isolation boundary.
- The gateway keeps its single trusted identity; no multi-project gateway
  work, activation, occupancy (S2 P2/P3) or scheduler launch is in scope.
- Reply scope is unchanged: replies inherit the original message's
  project; a cross-project mismatch remains a storage refusal.

## Unrelated finding

`docs` defect filed as GitHub issue #302 (`GetMPMDir` doc comment contradicts
the code). Not fixed here because it is not a blocker.
