#!/bin/bash
set -euo pipefail
D="$R/cold17"
cd "$D"
export TMPDIR="$D/tmp/" N=10000 MODE=warm COUNT=60 CONCURRENT=1
exec >"$D/warm.log" 2>&1
date -u
go version
for PASS in 1 2 3 4 5 6 7 8; do
 export PASS TEST_ROOT="$D/db$((1+(PASS/2)%2))"
 order='current slim'
 if ((PASS%2==0)); then order='slim current'; fi
 for CONCURRENT in 1 3; do
  export CONCURRENT
  ORDER=0
  for tree in $order; do
   export ORDER=$((ORDER+1))
   SIDE="$tree" "$D/$tree.test" -test.run '^TestCold17$' -test.v -test.timeout=3m
  done
 done
done
date -u
