#!/bin/sh
# Claude Code PreToolUse hook for Bash. It refuses commands that would skip the git hooks, so findings are fixed rather
# than bypassed. The deny rules in .claude/settings.json catch the plain forms; this also catches the combined ones.
set -eu

cmd=$(jq -r '.tool_input.command // empty')
case "${cmd}" in
  *git* | *LEFTHOOK*) ;;
  *) exit 0 ;;
esac

# Only the first line, so a commit message in a heredoc can't trigger the short-flag check.
first_line=$(printf '%s\n' "${cmd}" | sed -n '1p')

if printf '%s\n' "${cmd}" | grep -Eq -- '--no-verify|(^|[[:space:];&|])LEFTHOOK=(0|false)|core\.hooksPath' \
  || printf '%s\n' "${first_line}" | grep -Eq -- 'git([[:space:]]+-C[[:space:]]+[^[:space:]]+)?[[:space:]]+commit([[:space:]]+[^[:space:]]+)*[[:space:]]+-[a-zA-Z]*n([[:space:]]|$)'; then
  echo "Skipping the git hooks isn't allowed in this repo. Fix what the hooks report instead." >&2
  exit 2
fi
