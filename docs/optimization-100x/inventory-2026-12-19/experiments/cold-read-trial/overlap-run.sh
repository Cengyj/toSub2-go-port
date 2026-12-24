#!/bin/bash
set -euo pipefail
D="$R/cold17"
cd "$D"
export TMPDIR="$D/tmp/" N=10000 MODE=cold COUNT=1 CONCURRENT=1
exec >"$D/overlap.log" 2>&1
date -u
go version
if ! [ -x "$D/current.test" ] || ! [ -d "$D/db2" ]; then echo 'no base'; exit 2; fi
(
  cd "$D/overlap"
  gofmt -w internal/inventory/scan_darwin.go
  go test -race -count=2 -run '^Test(PublicInventoryList|DirectoryItemNeedsMatchingPrivateFile|InventoryCacheDropsRetiredDirectory|LegacyDeniedUploadRechecksReceiptOnWarmReads)' -timeout=3m ./internal/inventory
  go test -c -o "$D/overlap.test" ./internal/inventory
)
run_test(){
 SIDE="$1" "$D/$1.test" -test.run '^TestCold17$' -test.v -test.timeout=3m
}
for PASS in 1 2 3 4 5 6; do
 export PASS
 export TEST_ROOT="$D/db$((1+(PASS/2)%2))"
 order='current overlap'
 if ((PASS%2==0)); then order='overlap current'; fi
 for CONCURRENT in 1 3; do
  export CONCURRENT
  ORDER=0
  for tree in $order; do
   export ORDER=$((ORDER+1))
   MODE=cold COUNT=2 run_test "$tree"
   if [ "$PASS" -le 4 ]; then MODE=warm COUNT=16 run_test "$tree"; fi
  done
 done
done
date -u
