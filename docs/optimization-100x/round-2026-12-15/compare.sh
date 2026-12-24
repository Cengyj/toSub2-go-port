#!/bin/sh
# Run from the candidate root. BASELINE is the preserved working tree plus
# the same synthetic fixtures. Both trees and the browser must be local.
set -eu
: "${BASELINE:?path to original source with fixtures}"
: "${RESULTS:?new empty output directory}"
: "${BROWSER:?absolute path to Chrome or Chromium}"
case "$RESULTS" in /*) ;; *) echo 'RESULTS must be absolute' >&2; exit 2;; esac
case "$BROWSER" in /*) ;; *) echo 'BROWSER must be absolute' >&2; exit 2;; esac
test -x "$BROWSER"
mkdir "$RESULTS"
candidate=$(pwd -P)
mode=${1:-full}
baseline=$(cd "$BASELINE" && pwd -P)
test "$baseline" != "$candidate"
export GOPROXY=off GOTELEMETRY=off
tmp=$(mktemp -d "${TMPDIR:-/tmp}/tosub2-paired.XXXXXXXX")
trap 'rm -rf -- "$tmp"' EXIT
for version in old new; do
  root=$candidate
  if [ "$version" = old ]; then root=$baseline; fi
  for pkg in replenish console jobs inventory; do
    if [ "$pkg" = console ] && [ "$mode" = review-resolution ]; then
      python3 "$candidate/docs/optimization-100x/round-2026-12-15/clock-overlay.py" "$root" "$tmp/$version.json"
      (cd "$root" && go test -buildvcs=false -overlay="$tmp/$version.json" -c -o "$tmp/$version.$pkg" "./internal/$pkg")
    else
      (cd "$root" && go test -buildvcs=false -c -o "$tmp/$version.$pkg" "./internal/$pkg")
    fi
  done
done
{
  go version
  go env GOOS GOARCH CGO_ENABLED
} > "$RESULTS/environment.txt"

pair() {
  tag=$1 pkg=$2 rounds=$3 pattern=$4 iterations=$5
  round=${6:-1}
  while [ "$round" -le "$rounds" ]; do
    versions="old new"
    if [ $((round % 2)) -eq 0 ]; then versions="new old"; fi
    for version in $versions; do
      root=$candidate
      if [ "$version" = old ]; then root=$baseline; fi
      echo "$tag $round $version" >> "$RESULTS/order.txt"
      (
        cd "$root/internal/$pkg"
        if [ "$tag" = chrome ]; then
          "$tmp/$version.$pkg" -test.count=1 -test.v -test.timeout=4m -test.run="$pattern" -upload-browser "$BROWSER"
        elif [ "$tag" = resources ]; then
          TOSUB2_SYNTHETIC_HISTORY_RESOURCES=1 "$tmp/$version.$pkg" -test.count=1 -test.v -test.timeout=5m -test.run="$pattern"
        else
          "$tmp/$version.$pkg" -test.count=1 -test.run='^$' -test.bench="$pattern" -test.benchmem -test.benchtime="${iterations}x"
        fi
      ) > "$RESULTS/$tag-$round-$version.txt" 2>&1
      grep -q '^PASS$' "$RESULTS/$tag-$round-$version.txt"
      case "$tag" in
        chrome)
          grep -q 'real-clock-us' "$RESULTS/$tag-$round-$version.txt"
          if [ "$mode" = review-resolution ]; then
            grep -q 'isolated-clock-confirmed' "$RESULTS/$tag-$round-$version.txt"
          fi;;
        resources) grep -q 'peak_sampled_heap=' "$RESULTS/$tag-$round-$version.txt";;
        *) grep -q '^Benchmark' "$RESULTS/$tag-$round-$version.txt";;
      esac
    done
    round=$((round+1))
  done
}
case "$mode" in
  review-query)
    pair post console 15 '^BenchmarkLocalListTransport$/^rows-100$/^query-full$' 5000
    pair handler console 15 '^BenchmarkConsoleAccountPage$/^accounts-100$/^filter-true$' 5000
    exit 0;;
  review-cold)
    pair medium replenish 11 '^BenchmarkRunHistoryPaths$/^rows-1000$/^restart$' 200
    pair rebuild replenish 7 '^BenchmarkRunHistoryPaths$/^rows-10000$/^restart$' 60
    exit 0;;
  review-guard)
    pair post console 11 '^BenchmarkLocalListTransport$/^rows-(100|1000)$/^(query-compact|query-full)$' 2000
    pair direct replenish 11 '^BenchmarkRunHistoryPaths$/^rows-10000$/^direct$' 5000
    pair rebuild replenish 7 '^BenchmarkRunHistoryPaths$/^rows-10000$/^restart$' 40
    pair inventory inventory 7 '^BenchmarkPublicInventoryList$/^rows-100$/^(directory|cached-scan|filtered|list)$' 500
    pair medium inventory 7 '^BenchmarkPublicInventoryList$/^rows-1000$/^(directory|cached-scan|filtered|list)$' 200
    pair large inventory 7 '^BenchmarkPublicInventoryList$/^rows-10000$/^(directory|cached-scan|filtered|list)$' 60
    pair updates replenish 7 '^BenchmarkRunHistoryPaths$/^rows-1000$/^(write|after-write)$' 100
    pair accounts console 7 '^BenchmarkConsole(Compact)?AccountPage$/^accounts-1000$/^filter-true$' 1000
    pair cold replenish 7 '^BenchmarkRunHistoryPaths$/^rows-(100|1000)$/^restart$' 100
    exit 0;;
  review-first)
    pair chrome console 11 '^TestFrontendLocalReadTimingInBrowser$' 0
    pair http console 7 '^BenchmarkLocalRunHistoryHTTP$/^rows-10000$' 40
    exit 0;;
  review-transfer)
    pair transport console 7 '^BenchmarkLocalListTransport$/^rows-(100|1000)$/^(query-compact|query-full)$' 300
    pair lists console 7 '^BenchmarkLocalListTransport$/^rows-(100|1000)$/^(full|compact)$' 100
    exit 0;;
  review-lookup)
    pair paths replenish 11 '^BenchmarkRunHistoryPaths$/^rows-100$/^(child|miss)$' 500
    pair direct replenish 9 '^BenchmarkRunHistoryPaths$/^rows-(100|1000|10000)$/^direct$' 1000
    exit 0;;
  review-restart)
    pair recovery jobs 9 '^BenchmarkLocalMetadataRestore$/^accounts-100$' 40
    pair large jobs 5 '^BenchmarkLocalMetadataRestore$/^accounts-1000$' 20
    exit 0;;
  review-variance)
    pair main replenish 7 '^BenchmarkLocalRunHistoryPage$/^rows-10000$' 120
    exit 0;;
  review-transport)
    pair transport console 5 '^BenchmarkLocalListTransport$' 12
    exit 0;;
  review-publication)
    pair publish replenish 5 '^BenchmarkRunHistoryPublication$' 12
    exit 0;;
  review-recovery)
    pair recovery jobs 5 '^BenchmarkLocalMetadataRestore$' 12
    exit 0;;
  review-commit)
    pair metadata jobs 5 '^Benchmark(ScaleMetadataCommit|MetadataCommitLockWait)$/^accounts-1000$/^(logs|readers)-20$' 12
    pair mix jobs 5 '^BenchmarkMetadataCommitMix$' 12
    exit 0;;
  extend-main)
    pair main replenish 15 '^BenchmarkLocalRunHistoryPage$' 40 8
    exit 0;;
  review-writes)
    pair writes replenish 11 '^BenchmarkRunHistoryPaths$/^rows-10000$/^write$' 200
    exit 0;;
  review-resolution)
    pair chrome console 7 '^TestFrontendLocalReadTimingInBrowser$' 0
    exit 0;;
  review-small)
    pair inventory inventory 7 '^BenchmarkPublicInventoryList$/^rows-100$/^(directory|cached-scan|filtered|list)$' 500
    pair cold replenish 7 '^BenchmarkRunHistoryPaths$/^rows-(100|1000)$/^restart$' 60
    pair paths replenish 7 '^BenchmarkRunHistoryPaths$/^rows-100$/^(child|miss)$' 100
    pair writes replenish 7 '^BenchmarkRunHistoryPaths$/^rows-10000$/^write$' 80
    pair refresh replenish 5 '^BenchmarkRunHistoryPaths$/^rows-1000$/^after-write$' 40
    exit 0;;
  review-ui)
    pair accounts console 7 '^BenchmarkConsole(Compact)?AccountPage$/^accounts-(100|1000)$/^filter-true$' 600
    pair compact console 7 '^BenchmarkConsoleCompactAccountPage$/^accounts-100$/^filter-false$' 600
    pair chrome console 7 '^TestFrontendLocalReadTimingInBrowser$' 0
    exit 0;;
  review-accounts)
    pair accounts console 7 '^BenchmarkConsole(Compact)?AccountPage$/^accounts-1000$/^filter-true$' 600
    exit 0;;
  review-direct)
    pair paths replenish 9 '^BenchmarkRunHistoryPaths$/^rows-(100|1000|10000)$/^direct$' 1000
    exit 0;;
  review-paths)
    pair paths replenish 5 '^BenchmarkRunHistoryPaths$/^rows-(100|1000|10000)$/^(direct|write|concurrent)$' 24
    pair cold replenish 5 '^BenchmarkRunHistoryPaths$/^rows-(100|1000)$/^restart$' 60
    exit 0;;
  full) ;;
  *) echo 'usage: compare.sh [full|review-query|review-cold|review-guard|review-first|extend-main|review-variance|review-transport|review-transfer|review-publication|review-recovery|review-restart|review-lookup|review-commit|review-writes|review-resolution|review-small|review-ui|review-accounts|review-paths|review-direct]' >&2; exit 2;;
esac
pair main replenish 7 '^BenchmarkLocalRunHistoryPage$' 40
pair http console 5 '^BenchmarkLocalRunHistoryHTTP$' 40
pair chrome console 5 '^TestFrontendLocalReadTimingInBrowser$' 0
pair accounts console 5 '^BenchmarkConsole(Compact)?AccountPage$' 60
pair metadata jobs 5 '^Benchmark(ScaleMetadataCommit|MetadataCommitLockWait)$/^accounts-1000$/^(logs|readers)-20$' 12
pair mix jobs 3 '^BenchmarkMetadataCommitMix$' 12
pair inventory inventory 3 '^BenchmarkPublicInventoryList$' 20
pair paths replenish 5 '^BenchmarkRunHistoryPaths$' 8
pair resources replenish 1 '^TestRunHistoryResourceCycle$' 0
