#!/bin/bash
set -euo pipefail
umask 077
here="$(cd "$(dirname "$0")" && pwd)"
src="${1:?stage46 source directory}"
out="${2:?new directory}"
first="${3:?first overlay build}"
second="${4:?second overlay build}"
last="${5:-780}"
mkdir "$out"
cd "$src"
export GOWORK=off GOPROXY=off GOFLAGS=-p=2 GOMAXPROCS=3 GOGC=100 TZ=UTC
for mode in base stable fixed6 remainder;do
  dest="$out/$mode"
  args=(--src "$src" --out "$dest" --variant "$mode" --last "$last")
  case "$mode" in
    stable) args+=(--overlay "$first/stable/replenish.json") ;;
    fixed6) args+=(--overlay "$second/fixed/replenish.json") ;;
    remainder) args+=(--overlay "$second/extra/replenish.json") ;;
  esac
  python3 -B -O "$here/prepare.py" "${args[@]}"
  go test -mod=readonly -c -overlay="$dest/overlay.json" -o "$dest/donor.test" ./internal/replenish
  "$dest/donor.test" -test.run='^TestAuditRangeDonorEviction$' -test.v > "$dest/observed.txt" 2>&1 || { tail -20 "$dest/observed.txt";exit 1; }
  grep -q '^--- PASS: TestAuditRangeDonorEviction ' "$dest/observed.txt"
  grep -E 'DONOR .*(after-[12]-candidates|footprint=)' "$dest/observed.txt"
done
