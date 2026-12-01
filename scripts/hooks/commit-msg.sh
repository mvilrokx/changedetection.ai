#!/bin/sh
# Rejects a commit whose subject isn't a conventional commit, such as "fix(proxy): refuse mapped addresses".
set -eu

msg_file=$1
subject=$(sed -n '1p' "${msg_file}")

case "${subject}" in
  fixup!* | squash!* | amend!*)
    exit 0
    ;;
  *) ;;
esac

if printf '%s\n' "${subject}" \
  | grep -Eq '^(feat|fix|docs|style|refactor|perf|test|build|ci|chore|revert)(\([a-z0-9/._-]+\))?!?: [^ ].*$'; then
  exit 0
fi

{
  echo "Commit subject isn't a conventional commit:"
  echo "  ${subject}"
  echo "Use <type>(<optional scope>): <summary>, with type one of"
  echo "feat, fix, docs, style, refactor, perf, test, build, ci, chore, revert."
} >&2
exit 1
