#!/bin/sh
# Claude Code PostToolUse hook for Edit and Write. It formats the edited file and runs that file type's fast check.
# The edit has already happened, so exit 2 doesn't undo it; it shows the findings to Claude, who then fixes them.
set -eu

cd "${CLAUDE_PROJECT_DIR:?Claude Code sets CLAUDE_PROJECT_DIR for hooks}"

file=$(jq -r '.tool_input.file_path // .tool_response.filePath // empty')
case "${file}" in
  "${PWD}"/*) rel=${file#"${PWD}"/} ;;
  *) exit 0 ;; # Outside this repo.
esac
if [ ! -f "${rel}" ]; then
  exit 0
fi

out=$(mktemp)
trap 'rm -f "${out}"' EXIT
status=0

case "${rel}" in
  *_templ.go | internal/store/db/*)
    exit 0 # Generated; its source is what gets checked.
    ;;
  *.go)
    # A file behind a build constraint, such as //go:build integration, is vetted with its tags on; otherwise vet would
    # skip it, or fail when every file in the package has the constraint. Negated tags are left off.
    tags=$(sed -n 's#^//go:build ##p' "${rel}" | head -n 1 | tr '()&|' '    ' | tr -s ' ' '\n' | grep -v -e '^!' -e '^$' \
      | paste -s -d , - || true)
    bin/golangci-lint fmt "${rel}" >"${out}" 2>&1 || status=$?
    if [ "${status}" -eq 0 ]; then
      GOFLAGS=-p=1 go vet -tags="${tags}" "./$(dirname "${rel}")" >"${out}" 2>&1 || status=$?
    fi
    # Plain English in the comments. Only errors block; warnings show up in `make lint-prose`.
    if [ "${status}" -eq 0 ]; then
      bin/vale --minAlertLevel=error "${rel}" >"${out}" 2>&1 || status=$?
    fi
    ;;
  *.templ)
    {
      go tool templ fmt "${rel}" \
        && go tool templ generate -f "${rel}" \
        && GOFLAGS=-p=1 go vet "./$(dirname "${rel}")"
    } >"${out}" 2>&1 || status=$?
    ;;
  *.sh)
    {
      go tool -modfile=tools/go.mod shfmt -w -s -i 2 -ci -bn "${rel}" \
        && bin/shellcheck -o all -S style -x "${rel}"
    } >"${out}" 2>&1 || status=$?
    ;;
  *.dockerignore)
    exit 0
    ;;
  Dockerfile | */Dockerfile | */Dockerfile.*)
    bin/hadolint "${rel}" >"${out}" 2>&1 || status=$?
    ;;
  *.md)
    {
      e2e/node_modules/.bin/markdownlint-cli2 "${rel}" \
        && bin/typos "${rel}" \
        && bin/vale --minAlertLevel=error "${rel}"
    } >"${out}" 2>&1 || status=$?
    ;;
  e2e/*.ts | e2e/*.mjs)
    (cd e2e && node_modules/.bin/eslint "${rel#e2e/}") >"${out}" 2>&1 || status=$?
    ;;
  *)
    exit 0
    ;;
esac

if [ "${status}" -ne 0 ]; then
  {
    echo "Checks on ${rel} found problems. Fix them:"
    tail -n 60 "${out}"
  } >&2
  exit 2
fi
