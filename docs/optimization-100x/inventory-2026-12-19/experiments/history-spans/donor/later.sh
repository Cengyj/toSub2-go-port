#!/bin/bash
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
src="${1:?stage46}"
dest="${2:?new output directory}"
build="${3:?overlay directory}"
case "${4:?compact or sparse}" in
  compact) variant=distinct ;;
  sparse) variant=sparse ;;
  *) exit 1 ;;
esac
export GOPROXY=off GOMAXPROCS=3 GOGC=100 GOFLAGS=-p=2 GOWORK=off TZ=UTC
cd "$src"
umask 077
mkdir "$dest"
for n in 780 1;do
 d="$dest/$n"
 python3 -B -O "$here/prepare.py" --src "$src" --variant "$variant" --overlay "$build/$4/replenish.json" --last "$n" --out "$d"
 go test -mod=readonly -c -overlay="$d/overlay.json" -o "$d/donor.test" ./internal/replenish
 "$d/donor.test" -test.run='^TestAuditRangeDonorEviction$' -test.v > "$d/observed.txt" 2>&1 || { tail -15 "$d/observed.txt";exit 1; }
 grep -q '^--- PASS: TestAuditRangeDonorEviction ' "$d/observed.txt"
 grep -E 'DONOR .*(after-[12]-candidates|footprint=)' "$d/observed.txt"
done
