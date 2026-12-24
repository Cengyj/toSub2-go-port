package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"tosub2-go-port/internal/logging"
	"tosub2-go-port/internal/privatefile"
)

// Log the exact error consumed by both foreground and service entry points.
// A path can contain an account name even when no credential was opened.
func TestConsoleLifecycleFailureKeepsStageAndHidesSource(t *testing.T) {
	for _, scenario := range []string{"store", "component", "restore"} {
		t.Run(scenario, func(t *testing.T) {
			cfg := lifecycleConfig(t)
			const marker = "operator-private-fixture"
			cfg.OutputRoot = filepath.Join(cfg.OutputRoot, marker)
			file, stage := cfg.OutputRoot, "store initialization failed"
			if scenario != "store" {
				if err := os.Mkdir(cfg.OutputRoot, 0700); err != nil {
					t.Fatal(err)
				}
				file = filepath.Join(cfg.OutputRoot, "inventory-control-v1")
				stage = "initialization failed"
				if scenario == "restore" {
					file = filepath.Join(cfg.OutputRoot, "job-meta.json")
					stage = "restore failed"
				}
			}
			original := []byte("fixture-invalid-document")
			if err := os.WriteFile(file, original, 0600); err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			logger := logging.NewWithWriter(&logs)
			ready := false
			err := runConsole(t.Context(), cfg, logger, func() { ready = true })
			if err == nil || ready || !strings.Contains(err.Error(), stage) {
				t.Fatal("missing startup failure stage")
			}
			if scenario != "restore" && !errors.Is(err, privatefile.ErrPermissions) {
				t.Fatal("lost filesystem cause")
			}
			logger.Error("console service failed", "error", err)
			if strings.Contains(err.Error(), marker) || bytes.Contains(logs.Bytes(), []byte(marker)) || bytes.Contains(logs.Bytes(), []byte(cfg.StartupToken)) {
				t.Error("startup error disclosed a private value")
			}
			if !bytes.Contains(logs.Bytes(), []byte(stage)) {
				t.Error("missing safe boundary stage")
			}
			if got, err := os.ReadFile(file); err != nil || !bytes.Equal(got, original) {
				t.Fatal("changed failed input")
			}
		})
	}
}

func TestConsoleLifecycleErrorChainIsNotLogText(t *testing.T) {
	private := errors.New("startup-private-marker")
	for _, tc := range []struct {
		cause error
		class string
	}{{context.DeadlineExceeded, "deadline exceeded"}, {context.Canceled, "canceled"}, {os.ErrPermission, "permission denied"}, {os.ErrNotExist, "missing file"}, {syscall.ENOSPC, "no space left"}} {
		e := &consoleStageError{"fixture", errors.Join(private, tc.cause)}
		if e.Error() != "fixture ("+tc.class+")" || !errors.Is(e, private) || !errors.Is(e, tc.cause) {
			t.Fatal("lost category or underlying cause", tc.class)
		}
	}
}
