#!/bin/sh
# Runs the tests of the packages that the given Go files belong to. lefthook passes the staged .go files.
set -eu

if [ "$#" -eq 0 ]; then
  exit 0
fi

dirs=$(for f in "$@"; do dirname "${f}"; done | sort -u | sed 's#^#./#')
# Leave out packages whose files all sit behind build tags, such as the live acceptance test: go test fails on them.
# shellcheck disable=SC2086 # One argument per package directory is intended.
pkgs=$(go list -e -f '{{if or .GoFiles .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}' ${dirs})
if [ -z "${pkgs}" ]; then
  exit 0
fi
# shellcheck disable=SC2086 # One argument per package is intended.
GOFLAGS="${GOFLAGS:--p=1}" go test ${pkgs}
