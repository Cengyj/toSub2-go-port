#!/bin/bash
set -euo pipefail
D="$(cd "$(dirname "$0")" && pwd)"
ROOT="${1:?supply an isolated source tree}"
work="$(mktemp -d "$D/overlay.XXXXXX")"
export TMPDIR="$work/"
umask 077
export GOPROXY=off
trap 'rm -rf -- "$work"' EXIT
date -u
go version
python3 -B "$D/prepare.py" "$ROOT" "$work"
cd "$ROOT"
go test -overlay="$work/overlay.json" -count=1 -run '^TestHTTPListOverlap$' -timeout 6m -v ./internal/console > "$D/observations.txt"
tail -3 "$D/observations.txt"
date -u
