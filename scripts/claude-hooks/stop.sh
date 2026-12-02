#!/bin/sh
# Claude Code Stop hook. Before Claude finishes, it lints the Go code changed since the last commit and runs the tests
# of the packages that code belongs to. Exit 2 makes Claude carry on and fix what failed.
set -eu

cd "${CLAUDE_PROJECT_DIR:?Claude Code sets CLAUDE_PROJECT_DIR for hooks}"

# On the stop that follows a blocked stop, let Claude finish, so a problem it can't fix can't loop forever.
active=$(jq -r '.stop_hook_active // false')
if [ "${active}" = true ]; then
  exit 0
fi

go_changed=$(
  {
    git diff --name-only HEAD
    git ls-files --others --exclude-standard
  } | sort -u | grep -E '\.go$' | grep -vE '_templ\.go$|^internal/store/db/' || true
)
if [ -z "${go_changed}" ]; then
  exit 0
fi

out=$(mktemp)
trap 'rm -f "${out}"' EXIT
status=0

bin/golangci-lint run --new-from-rev=HEAD --whole-files ./... >"${out}" 2>&1 || status=$?

dirs=$(printf '%s\n' "${go_changed}" | while read -r f; do
  if [ -e "${f}" ]; then dirname "${f}"; fi
done | sort -u | sed 's#^#./#')
pkgs=""
if [ -n "${dirs}" ]; then
  # Leave out packages whose files all sit behind build tags, such as the live acceptance test: go test fails on them.
  # shellcheck disable=SC2086 # One argument per package directory is intended.
  pkgs=$(go list -e -f '{{if or .GoFiles .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}' ${dirs})
fi
if [ -n "${pkgs}" ]; then
  # shellcheck disable=SC2086 # One argument per package directory is intended.
  GOFLAGS=-p=1 go test ${pkgs} >>"${out}" 2>&1 || status=$?
fi

if [ "${status}" -ne 0 ]; then
  {
    echo "Lint or tests failed for the uncommitted Go changes. Fix them before finishing."
    echo "If they belong to a subagent that is still running, say so and wait for it instead."
    tail -n 80 "${out}"
  } >&2
  exit 2
fi
