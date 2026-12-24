package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"tosub2-go-port/internal/logging"
	"tosub2-go-port/internal/maintenance"
)

func TestConsoleLifecycleDoesNotLogPrivateRoot(t *testing.T) {
	cfg := lifecycleConfig(t)
	const marker = "private-root-fixture"
	cfg.OutputRoot = filepath.Join(cfg.OutputRoot, marker)
	if err := os.Mkdir(cfg.OutputRoot, 0700); err != nil {
		t.Fatal(err)
	}
	// Reopen on the same port and root. No desktop runtime or platform
	// account is needed. The ready hook cancels before the first request.
	for cycle := range 5 {
		var logs bytes.Buffer
		ctx, stop := context.WithCancel(t.Context())
		ready := 0
		err := runConsole(ctx, cfg, logging.NewWithWriter(&logs), func() { ready++; stop() })
		stop()
		if err != nil || ready != 1 {
			t.Fatal("lifecycle did not close cleanly", cycle, err)
		}
		if bytes.Contains(logs.Bytes(), []byte(marker)) || bytes.Contains(logs.Bytes(), []byte(cfg.StartupToken)) {
			t.Fatal("lifecycle diagnostics included a private value")
		}
		if !bytes.Contains(logs.Bytes(), []byte(cfg.Addr())) || !bytes.Contains(logs.Bytes(), []byte("toSub2 stopped")) {
			t.Fatal("missing startup address or stop stage")
		}
		release, err := maintenance.AcquireInstance(cfg.OutputRoot)
		if err != nil {
			t.Fatal("instance retained after close", err)
		}
		if err := release(); err != nil {
			t.Fatal(err)
		}
	}
}
