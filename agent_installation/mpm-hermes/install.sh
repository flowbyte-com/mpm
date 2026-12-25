#!/usr/bin/env bash
# install.sh — Materialize the Hermes managed behavioural block and
# verified pre_llm_call hook for MPM.
#
# The MCP server registration is host configuration owned by the operator:
# `mpm integration export-mcp --framework hermes` prints the canonical
# `mcp_servers.mpm` snippet (binary at ~/.mpm/bin/mpm-mcp, MPM_WORKSPACE,
# framework provenance, and explicit MPM_AGENT_ID/MPM_AGENT_ADDRESS env —
# Hermes filters stdio MCP child environments). This installer does not
# rewrite the operator's MCP server entries.
#
# Usage:
#   ./install.sh                    # MPM workspace scope: ~/.mpm/.hermes.md + hook
#                                   # (loaded ONLY by Hermes sessions in ~/.mpm)
#   ./install.sh --scope project    # project scope: ./.hermes.md + hook
#                                   # (recommended for any other project)
#   ./install.sh --uninstall        # remove managed block, hook and hook registration
#   ./install.sh --help
#
# Hermes discovers .hermes.md from the session cwd up to the git root; it has
# no global user-level .hermes.md. Project scope is the general cross-project
# install. --scope user preserves its historical name and targets the MPM
# workspace (~/.mpm/.hermes.md), which Hermes loads only inside that checkout.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
HOME_DIR="${HOME:?HOME must be set}"
SCOPE="user"
TARGET=""
UNINSTALL=0

while [ $# -gt 0 ]; do
  case "$1" in
    --scope)
      [ $# -ge 2 ] || { echo "install.sh: --scope requires a value" >&2; exit 2; }
      SCOPE="$2"; shift 2 ;;
    --scope=*)
      SCOPE="${1#*=}"; shift ;;
    --target)
      [ $# -ge 2 ] || { echo "install.sh: --target requires a value" >&2; exit 2; }
      TARGET="$2"; shift 2 ;;
    --target=*)
      TARGET="${1#*=}"; shift ;;
    --uninstall)
      UNINSTALL=1; shift ;;
    --help|-h)
      sed -n '1,24p' "$0"; exit 0 ;;
    *)
      echo "install.sh: unknown argument: $1" >&2; exit 2 ;;
  esac
done

case "$SCOPE" in
  user|project) ;;
  *) echo "install.sh: --scope must be user or project" >&2; exit 2 ;;
esac

if [ -z "$TARGET" ]; then
  if [ "$SCOPE" = "user" ]; then
    # MPM workspace scope, not a global Hermes context file: Hermes only
    # discovers .hermes.md by walking cwd up to the git root.
    TARGET="${HOME_DIR}/.mpm/.hermes.md"
  else
    TARGET="$(pwd -P)/.hermes.md"
  fi
fi

ARGS=(--scope "$SCOPE" --home "$HOME_DIR" --target "$TARGET" --install-hook)
if [ -n "${HERMES_HOME:-}" ]; then
  ARGS+=(--hermes-home "$HERMES_HOME")
fi
if [ "$UNINSTALL" = "1" ]; then
  ARGS+=(--uninstall)
else
  ARGS+=(--snippet "${SCRIPT_DIR}/templates/HERMES.md.snippet")
fi
exec python3 "${SCRIPT_DIR}/scripts/install_hermes_instructions.py" "${ARGS[@]}"
