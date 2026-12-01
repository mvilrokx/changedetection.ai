#!/bin/sh
# Runs the tests of the packages that the given Go files belong to. lefthook passes the staged .go files.
set -eu

if [ "$#" -eq 0 ]; then
  exit 0
fi

pkgs=$(for f in "$@"; do dirname "${f}"; done | sort -u | sed 's#^#./#')
# shellcheck disable=SC2086 # One argument per package directory is intended.
GOFLAGS="${GOFLAGS:--p=1}" go test ${pkgs}
