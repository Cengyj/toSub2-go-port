#!/bin/zsh
set -eu
cd /Users/ceng/Downloads/toSub2-go-port-2026.11.17
GOMAXPROCS=2 go test -p 2 -race -count=1 -timeout=5m -json -run '^TestFrontendProtectedSettingsInBrowser$' ./internal/console -args -upload-browser '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome' > /tmp/tosub2-unified-final-browser/settings-recheck.jsonl 2>&1
