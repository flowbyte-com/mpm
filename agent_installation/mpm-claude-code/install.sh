#!/usr/bin/env bash
# install.sh — Materialize the Claude Code managed behavioural block and
# verified SessionStart hook for MPM.
#
# The MCP server registration is host configuration owned by the operator:
# `mpm integration export-mcp --framework claude-code` prints the canonical
# `mcpServers.mpm` snippet (binary at ~/.mpm/bin/mpm-mcp, MPM_WORKSPACE and
# framework provenance env). This installer does not rewrite ~/.claude.json.
#
# Usage:
#   ./install.sh                    # user scope: ~/.claude/CLAUDE.md + hook
#   ./install.sh --scope project    # project scope: ./CLAUDE.md + ./.claude settings+hook
#   ./install.sh --uninstall        # remove managed block, hook and hook registration
#   ./install.sh --help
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
    TARGET="${HOME_DIR}/.claude/CLAUDE.md"
  else
    TARGET="$(pwd -P)/CLAUDE.md"
  fi
fi

ARGS=(--scope "$SCOPE" --home "$HOME_DIR" --target "$TARGET" --install-hook)
if [ "$UNINSTALL" = "1" ]; then
  ARGS+=(--uninstall)
else
  ARGS+=(--snippet "${SCRIPT_DIR}/templates/CLAUDE.md.snippet")
fi
exec python3 "${SCRIPT_DIR}/scripts/install_claude_instructions.py" "${ARGS[@]}"
