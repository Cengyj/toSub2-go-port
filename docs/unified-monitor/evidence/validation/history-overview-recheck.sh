#!/bin/zsh
GOMAXPROCS=2 go test -p 2 -race -count=1 -timeout=5m -json -run '^TestFrontendMonitorOverviewInBrowser$' ./internal/console -args -upload-browser '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome' > /tmp/tosub2-unified-history-final/overview-recheck.jsonl 2>&1
