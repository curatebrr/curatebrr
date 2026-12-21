#!/usr/bin/env bash
# Repository skills live once, in .agents/skills, for Claude Code and Codex.
# Claude Code finds skills only under .claude/skills, so each entry there must
# be a relative symlink to its .agents/skills directory, never a copy that can
# drift from it.
set -euo pipefail
shopt -s nullglob
cd "$(dirname "$0")/../.."

status=0
for skill in .agents/skills/*/; do
  name=$(basename "$skill")
  if [ ! -L ".claude/skills/$name" ]; then
    echo ".claude/skills/$name must be a symlink to ../../.agents/skills/$name" >&2
    status=1
  fi
done
for entry in .claude/skills/*; do
  [ -e "$entry" ] || [ -L "$entry" ] || continue
  name=$(basename "$entry")
  target=$(readlink "$entry" || true)
  if [ "$target" != "../../.agents/skills/$name" ] || [ ! -f "$entry/SKILL.md" ]; then
    echo "$entry must be a symlink to ../../.agents/skills/$name, which must hold SKILL.md" >&2
    status=1
  fi
done
exit "$status"
