#!/bin/bash
set -euo pipefail
D="$R/cold17"
cd "$D"
export TMPDIR="$D/tmp/" N=10000 MODE=cold COUNT=1 CONCURRENT=1
exec >"$D/mixed.log" 2>&1
date -u
go version
(
 cd "$D/mixed"
 gofmt -w internal/privatefile/*.go internal/inventory/scan_darwin.go
 go test -race -count=2 -run '^Test(PublicInventoryList|DirectoryItemNeedsMatchingPrivateFile|InventoryCacheDropsRetiredDirectory|LegacyDeniedUploadRechecksReceiptOnWarmReads|Private|UnixPrivate|ReadVersionAt|VerifiedStat|ReadSized|Bulk)' -timeout=3m ./internal/privatefile ./internal/inventory
 go test -c -o "$D/mixed.test" ./internal/inventory
)
run_test(){
 SIDE="$1" "$D/$1.test" -test.run '^TestCold17$' -test.v -test.timeout=3m
}
for PASS in 1 2 3 4 5 6; do
 export PASS
 export TEST_ROOT="$D/db$((1+(PASS/2)%2))"
 case "$PASS" in
  1) order='current mixed raw';;
  2) order='mixed raw current';;
  3) order='raw current mixed';;
  4) order='raw mixed current';;
  5) order='mixed current raw';;
  6) order='current raw mixed';;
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
