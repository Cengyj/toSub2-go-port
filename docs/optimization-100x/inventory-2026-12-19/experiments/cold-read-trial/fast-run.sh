#!/bin/bash
set -euo pipefail
D="$R/cold17"
cd "$D"
export TMPDIR="$D/tmp/" N=10000 MODE=cold COUNT=1 CONCURRENT=1
exec >"$D/fast.log" 2>&1
date -u
go version
for tree in verified raw; do
 ( cd "$D/$tree"
   gofmt -w internal/privatefile/*.go internal/inventory/{repository,scan_darwin}.go
   go test -race -count=2 -run '^Test(PublicInventoryList|DirectoryItemNeedsMatchingPrivateFile|InventoryCacheDropsRetiredDirectory|LegacyDeniedUploadRechecksReceiptOnWarmReads|Private|UnixPrivate|ReadVersionAt|VerifiedStat|ReadSized|Bulk)' -timeout=3m ./internal/privatefile ./internal/inventory
   go test -c -o "$D/$tree.test" ./internal/inventory
 )
done
run_test(){
 SIDE="$1" "$D/$1.test" -test.run '^TestCold17$' -test.v -test.timeout=3m
}
for PASS in 1 2 3 4 5 6; do
 export PASS
 export TEST_ROOT="$D/db$((1+(PASS/2)%2))"
 case "$PASS" in
  1) order='current verified raw';;
  2) order='verified raw current';;
  3) order='raw current verified';;
  4) order='raw verified current';;
  5) order='verified current raw';;
  6) order='current raw verified';;
 esac
 for CONCURRENT in 1 3; do
  export CONCURRENT
  ORDER=0
  for tree in $order; do
   export ORDER=$((ORDER+1))
   MODE=cold COUNT=3 run_test "$tree"
  done
 done
done
date -u
