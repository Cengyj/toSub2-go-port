#!/bin/zsh
set -eu
cd /Users/ceng/Downloads/toSub2-go-port-2026.11.17
GOMAXPROCS=2 go test -p 2 -race -count=1 -timeout=20m -json -run '^TestFrontend(Inventory(InBrowser|PolicyInBrowser|FreshnessInBrowser|RemovalInBrowser|BatchReadInBrowser|ProtocolInBrowser)|Account(ReturnInBrowser|CommandsInBrowser)|UnifiedMonitorInBrowser|MonitorOverviewInBrowser)$' ./internal/console -args -upload-browser '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome' > /tmp/tosub2-unified-history-final/results.jsonl 2>&1
