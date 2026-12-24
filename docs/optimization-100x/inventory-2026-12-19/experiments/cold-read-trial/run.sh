#!/bin/bash
set -euo pipefail
D="$R/cold17"
cd "$D"
export TMPDIR="$D/tmp/" N=10000 MODE=seed COUNT=1 CONCURRENT=1
exec >"$D/base.log" 2>&1
date -u
go version
for tree in old current profile; do
 (
  cd "$D/$tree"
  if [ "$tree" == current ]; then go list -f '{{.GoFiles}}' ./internal/authmaterial; fi
  go test -c -o "$D/$tree.test" ./internal/inventory
 )
done
run_test(){
 SIDE="$1" "$D/$1.test" -test.run '^TestCold17$' -test.v -test.timeout=2m
}
for PASS in 1 2; do
 export PASS
 export TEST_ROOT="$D/db$PASS"
 MODE=seed COUNT=1 run_test current
 order='old current current old'
 if [ "$PASS" == 2 ]; then order='current old old current'; fi
 ORDER=0
 for tree in $order; do
  export ORDER=$((ORDER+1))
  MODE=cold COUNT=2 run_test "$tree"
 done
 MODE=cold COUNT=3 run_test profile
done
date -u
