#!/bin/bash
set -euo pipefail
umask 077
src="$1";second="$2";third="$3";out="$4"
mkdir "$out"
export GOMAXPROCS=3 TOSUB2_HISTORY_CAPACITY=1 TZ=UTC GOGC=100
cd "$src/internal/replenish"
versions=(base fixed extra compact)
if [[ -n "${5:-}" ]];then versions=(sparse);fi
for v in "${versions[@]}"; do
    bin="$second/$v/replenish.test"
    if [[ "$v" == compact ]]; then bin="$third/$v/replenish.test";fi
    if [[ "$v" == sparse ]];then bin="$5/sparse/replenish.test";fi
    "$bin" -test.run='^TestRunHistory(EdgeOrder|EqualTimes|ConcurrentReadersAndReplacement|RechecksSelectionBeforeProjection|Fallback)' -test.v >"$out/$v.txt"
    for req in EdgeOrder EqualTimes ConcurrentReadersAndReplacement RechecksSelectionBeforeProjection FallbackObservesOnePublication FallbackWaitCancellation FallbackRejectsContinuousChanges FallbackRestoredDirectoryTime; do
        grep -q "^--- PASS: TestRunHistory$req " "$out/$v.txt"
    done
    ! grep -q 'SKIP:\|FAIL:' "$out/$v.txt" || exit 1
    echo "$v passed"
done
