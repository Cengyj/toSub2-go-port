#!/bin/zsh
GOMAXPROCS=2 go test -p 2 -race -count=1 -timeout=5m -json -run '^TestFrontendInventoryProtocolInBrowser$/^inventory-workflow$' ./internal/console -args -upload-browser '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome' > /tmp/tosub2-unified-history-final/protocol-recheck.jsonl 2>&1
