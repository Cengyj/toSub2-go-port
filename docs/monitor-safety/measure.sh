#!/bin/bash
# 只测本地只读接口、禁用策略的计时检查和回环模拟页面。基线源目录不受修改。
set -euo pipefail
if [[ $# != 3 ]]; then
  echo "usage: bash measure.sh BASELINE_SOURCE CHROME_EXECUTABLE NEW_RESULT_DIRECTORY" >&2
  exit 2
fi
root=$(cd "$(dirname "$0")/../.." && pwd -P)
base=$(cd "$1" && pwd -P)
chrome=$2
[[ "$chrome" = /* && -x "$chrome" && "$base" != "$root" ]]
if [[ ! -f "$base/internal/console/run_history_http_test.go" ]]; then
  echo "Baseline requires the original working tree including run_history_http_test.go" >&2
  exit 2
fi
mkdir -m 700 "$3"
out=$(cd "$3" && pwd -P)
work=$(mktemp -d "${TMPDIR:-/tmp}/monitor-measure.XXXXXXXX")
trap 'rm -rf "$work"' EXIT
mkdir "$work/home" "$work/tmp" "$work/old"
cp -R "$base/internal" "$base/web" "$base/go.mod" "$base/go.sum" "$work/old/"
for file in internal/console/pool_monitor_read_benchmark_test.go internal/replenish/monitor_idle_benchmark_test.go internal/console/frontend_monitor_browse_benchmark_test.go internal/console/frontend_browser_process_test.go web/test/monitor-browse.jsx; do
  cp "$root/$file" "$work/old/$file"
done
tool=$(go env GOROOT)
cache=$(go env GOCACHE)
modules=$(go env GOMODCACHE)
isolated() {
  /usr/bin/env -i PATH="$tool/bin:$PATH" HOME="$work/home" TMPDIR="$work/tmp/" LANG=en_US.UTF-8 USER="${USER:-tester}" \
    GOCACHE="$cache" GOMODCACHE="$modules" GOENV=off GOWORK=off GOPROXY=off GOSUMDB=off GOTOOLCHAIN=local \
    GOTELEMETRY=off GOMAXPROCS=6 GOFLAGS='-p=3' "$@"
}
isolated go version > "$out/toolchain.txt"
# Hash the source used by each measurement, including identical injected
# fixtures. Do not copy source, working tree paths or local settings to logs.
hash_sources() (
  cd "$1"
  export LC_ALL=C
  if command -v shasum >/dev/null; then hash=(shasum -a 256); else hash=(sha256sum); fi
  {
    printf '%s\n' go.mod go.sum
    find internal -type f -name '*.go'
    find web/src web/test -type f \( -name '*.jsx' -o -name '*.js' -o -name '*.css' \)
  } | sort | while IFS= read -r name; do printf '%s\0' "$name"; done |
    xargs -0 "${hash[@]}" | "${hash[@]}" | awk '{ print $1 }'
)
old_hash=$(hash_sources "$work/old")
new_hash=$(hash_sources "$root")
[[ ${#old_hash} == 64 && ${#new_hash} == 64 ]]
printf 'old\t%s\nnew\t%s\n' "$old_hash" "$new_hash" > "$out/sources.tsv"
printf 'trial\tversion\tcase\tn\tns/op\tp50-ns\tp95-ns\tcpu-ns/op\tB/op\tallocs/op\tbody-B\tcs/1k\tpeak-MiB\n' > "$out/local.tsv"
compile() (
  cd "$2"
  isolated go test -c -o "$work/$1.test" ./internal/console
  isolated go test -c -o "$work/$1-idle.test" ./internal/replenish
)
compile old "$work/old"
compile new "$root"
measure() (
  local version=$1 trial=$2 name=$3 pattern=$4 count=$5 suite=${6:-console}
  local program="$work/$version.test"
  if [[ "$suite" == "replenish" ]]; then program="$work/$version-idle.test"; fi
  if [[ "$version" == old ]]; then cd "$work/old"; else cd "$root"; fi
  cd "internal/$suite"
  local log="$out/$name-$trial-$version.txt"
  isolated "$program" -test.run '^$' -test.bench "$pattern" -test.benchtime "${count}x" -test.benchmem >"$log" 2>&1
  [[ $(grep -c '^BenchmarkMonitor' "$log") -eq 1 ]]
  awk -v t="$trial" -v v="$version" -v n="$name" '
    BEGIN {OFS="\t"}
    /^BenchmarkMonitor/ {
      for (i=3; i<NF; i+=2) field[$(i+1)]=$i
      if (n ~ /^idle-/) field["body-B"]=field["cs/1k"]=field["peak-MiB"]="NA"
      print t,v,n,$2,field["ns/op"],field["p50-ns"],field["p95-ns"],field["cpu-ns/op"],field["B/op"],field["allocs/op"],field["body-B"],field["cs/1k"],field["peak-MiB"]
    }
  ' "$log" >> "$out/local.tsv"
  grep '^BenchmarkMonitor' "$log"
)
browse() (
  local version=$1 trial=$2 baseline=0
  if [[ "$version" == old ]]; then cd "$work/old"; baseline=1; else cd "$root"; fi
  cd internal/console
  local log="$out/browse-$trial-$version.txt"
  isolated env TOSUB2_BROWSE_BASELINE="$baseline" "$work/$version.test" -test.run '^TestFrontendMonitorBrowseInBrowser$' -test.v -upload-browser "$chrome" >"$log" 2>&1
  grep -q 'monitor-browse {' "$log"
  awk -v t="$trial" -v v="$version" '/monitor-browse \{/ {
    sub(/^.*monitor-browse /, "")
    printf "{\"trial\":%d,\"version\":\"%s\",\"metrics\":%s}\n",t,v,$0
  }' "$log" >> "$out/browser.jsonl"
)
# 每组两次均用独立进程。相邻组交替先测基线或新版。
for trial in 1 2 3 4 5 6; do
  if (( trial % 2 )); then order=(old new); else order=(new old); fi
  for size in 0 1000 10000 50000; do
    for route in sub2api pool-monitor; do
      for version in "${order[@]}"; do
        pattern="^BenchmarkMonitorLocalRead$/^${size}$/^${route}$"
        if [[ "$route" == sub2api ]]; then pattern="$pattern/^monitor$"; fi
        measure "$version" "$trial" "$route-$size" "$pattern" 300
      done
    done
  done
  for version in "${order[@]}"; do
    measure "$version" "$trial" saved '^BenchmarkMonitorSavedRead$' 500
  done
  for version in "${order[@]}"; do
    if [[ "$version" == old ]]; then view=full; else view=summary; fi
    measure "$version" "$trial" history "^BenchmarkMonitorHistoryRead$/^${view}$" 80
  done
  for scenario in empty saved; do
    for version in "${order[@]}"; do
      measure "$version" "$trial" "idle-$scenario" "^BenchmarkMonitorIdleTick$/^${scenario}$" 1500 replenish
    done
  done
done
for trial in 1 2 3 4 5 6; do
  if (( trial % 2 )); then order=(old new); else order=(new old); fi
  for version in "${order[@]}"; do browse "$version" "$trial"; done
done
[[ $(wc -l < "$out/local.tsv") -eq 145 && $(wc -l < "$out/browser.jsonl") -eq 12 ]]
