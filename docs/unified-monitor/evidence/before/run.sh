#!/bin/zsh
set -eu
set -o pipefail
cd /Users/ceng/Downloads/toSub2-go-port-2026.11.17
export GOMAXPROCS=2
for round in 1 2 3; do
  go test -p 2 -count=1 -run '^$' -bench '^BenchmarkMonitor(SavedRead|LocalRead|HistoryRead)$' -benchtime=100x -benchmem ./internal/console 2>&1 | tee /tmp/tosub2-monitor-integration-baseline-20261222/console-$round.txt
  go test -p 2 -count=1 -run '^$' -bench '^BenchmarkMonitorIdleTick$' -benchtime=1000x -benchmem ./internal/replenish 2>&1 | tee /tmp/tosub2-monitor-integration-baseline-20261222/idle-$round.txt
  go test -p 2 -count=1 -v -run '^TestFrontendMonitorBrowseInBrowser$' ./internal/console -args -upload-browser '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome' 2>&1 | tee /tmp/tosub2-monitor-integration-baseline-20261222/browser-$round.txt
done
