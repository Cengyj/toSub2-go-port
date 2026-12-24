#!/bin/bash
set -euo pipefail
D="$R/cold17"
cd "$D"
export TMPDIR="$D/tmp/" N=10000 MODE=cold COUNT=1 CONCURRENT=1
exec >"$D/slim.log" 2>&1
date -u
go version
(
 cd "$D/slim"
 gofmt -w internal/privatefile/{direct_read_darwin_test,read_darwin}.go internal/inventory/scan_darwin.go
 go test -race -count=3 -timeout=3m ./internal/privatefile
 go test -race -count=3 -run '^Test(PublicInventoryList|DirectoryItemNeedsMatchingPrivateFile|InventoryCacheDropsRetiredDirectory|LegacyDeniedUploadRechecksReceiptOnWarmReads)' -timeout=3m ./internal/inventory
 go test -c -o "$D/slim.test" ./internal/inventory
 for platform in linux windows; do
  for pkg in privatefile inventory; do
   GOOS="$platform" GOARCH=amd64 CGO_ENABLED=0 go test -c -o "$D/tmp/$platform-$pkg.test" ./internal/"$pkg"
   echo "compiled $platform-$pkg"
  done
 done
)
run_test(){
 SIDE="$1" "$D/$1.test" -test.run '^TestCold17$' -test.v -test.timeout=3m
}
for PASS in 1 2 3 4 5 6; do
 export PASS
 export TEST_ROOT="$D/db$((1+(PASS/2)%2))"
 order='current slim'
 if ((PASS%2==0)); then order='slim current'; fi
 for CONCURRENT in 1 3; do
  export CONCURRENT
  ORDER=0
  for tree in $order; do
   export ORDER=$((ORDER+1))
   MODE=cold COUNT=3 run_test "$tree"
   if [ "$PASS" -le 4 ]; then MODE=warm COUNT=15 run_test "$tree"; fi
  done
 done
done
date -u
