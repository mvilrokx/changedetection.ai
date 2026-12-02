#!/bin/sh
# Claude Code PreToolUse hook for Bash. It refuses commands that would skip the git hooks, so findings are fixed rather
# than bypassed. The deny rules in .claude/settings.json catch the plain forms; this also catches the combined ones.
# It is a guardrail against taking a shortcut, not a security boundary: make check before a merge is the real gate.
set -eu

cmd=$(jq -r '.tool_input.command // empty')
case "${cmd}" in
  *git* | *LEFTHOOK* | *lefthook*) ;;
  *) exit 0 ;;
esac

refuse() {
  echo "Skipping the git hooks isn't allowed in this repo. Fix what the hooks report instead." >&2
  exit 2
}

# git accepts any unambiguous start of a long option, so "--no-veri" means --no-verify. Config keys ignore case.
if printf '%s\n' "${cmd}" | grep -Eq -- '--no-v' \
  || printf '%s\n' "${cmd}" | grep -Eiq -- 'core\.hookspath' \
  || printf '%s\n' "${cmd}" | grep -Eq -- '(^|[[:space:];&|])LEFTHOOK(=(0|false)|_EXCLUDE=)' \
  || printf '%s\n' "${cmd}" | grep -Eq -- 'lefthook[[:space:]]+uninstall'; then
  refuse
fi

# The short flag -n, alone or in a cluster such as -qn or -nq, on any line of the input. Lines ending in a backslash are
# joined first. A word can't contain ; & or |, so a match stays within one command: "git log | grep -n commit" is fine.
word='[^[:space:];&|]+'
if printf '%s\n' "${cmd}" | sed -e ':a' -e '/\\$/N' -e 's/\\\n//' -e 'ta' \
  | grep -Eq -- "(^|[[:space:]])git([[:space:]]+${word})*[[:space:]]+commit([[:space:]]+${word})*[[:space:]]+-[a-zA-Z]*n[a-zA-Z]*([[:space:]]|$)"; then
  refuse
fi
