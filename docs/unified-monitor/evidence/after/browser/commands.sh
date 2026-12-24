#!/bin/zsh
set -eu
cd /Users/ceng/Downloads/toSub2-go-port-2026.11.17
export GOMAXPROCS=2
go test -p 2 -count=1 -v -run '^TestFrontendUnifiedMonitorBrowseInBrowser$' ./internal/console -args -upload-browser '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome' > /tmp/tosub2-unified-browse-final-20261222/browser-1.txt 2>&1
go test -p 2 -count=1 -v -run '^TestFrontendUnifiedMonitorBrowseInBrowser$' ./internal/console -args -upload-browser '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome' > /tmp/tosub2-unified-browse-final-20261222/browser-2.txt 2>&1
go test -p 2 -count=1 -v -run '^TestFrontendUnifiedMonitorBrowseInBrowser$' ./internal/console -args -upload-browser '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome' > /tmp/tosub2-unified-browse-final-20261222/browser-3.txt 2>&1
