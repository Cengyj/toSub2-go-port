package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/store"
)

func TestCLISuboperationExitReflectsOperationNotOAuthAvailability(t *testing.T) {
	for _, test := range []struct {
		name, operation      string
		existingOutput, fail bool
		cli                  config.CLIConfig
	}{
		{"totp-success-without-oauth", "setup-totp", false, false, config.CLIConfig{SetupTOTP: true}},
		{"password-success-without-oauth", "add-password", false, false, config.CLIConfig{AddPassword: true}},
		{"totp-failure-with-oauth", "setup-totp", true, true, config.CLIConfig{SetupTOTP: true}},
		{"password-failure-with-oauth", "add-password", true, true, config.CLIConfig{AddPassword: true}},
	} {
		t.Run(test.name, func(t *testing.T) {
			st, err := store.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			manager := jobs.NewManager(context.Background(), 1, st, nil)
			manager.SetRunner(func(ctx context.Context, job *jobs.Job, _ func(jobs.JobEvent)) error {
				if test.existingOutput {
					manager.UpdateResult(job.ID, true, "")
				}
				if test.fail {
					return errors.New("fixture operation failed")
				}
				return nil
			})
			job, err := manager.Submit(jobs.Spec{Email: "fixture@example.test", Operation: test.operation})
			if err != nil {
				t.Fatal(err)
			}
			manager.Start()
			defer manager.Shutdown(context.Background())
			deadline := time.After(2 * time.Second)
			for {
				current, _ := manager.Get(job.ID)
				if current.FinishedAt != nil {
					err := cliTaskError(test.cli, current)
					if (err != nil) != test.fail {
						t.Fatalf("status=%s error=%q CLI error=%v; expectedFailure=%v", current.Status, current.Error, err, test.fail)
					}
					return
				}
				select {
				case <-deadline:
					t.Fatal("operation did not finish")
				case <-time.After(time.Millisecond):
				}
			}
		})
	}
}

func TestCLIOperationPrivateDefaultsAndExplicitPaths(t *testing.T) {
	if cliOperationResultPath(config.CLIConfig{}, true) != filepath.ToSlash("tmp/chatgpt-totp-setup.json") || cliOperationResultPath(config.CLIConfig{}, false) != "tmp/chatgpt-password-add-result.json" {
		t.Fatal("legacy private output defaults changed")
	}
	cfg := config.CLIConfig{TOTPResult: "private/totp.json", PasswordAddResult: "private/password.json"}
	if cliOperationResultPath(cfg, true) != cfg.TOTPResult || cliOperationResultPath(cfg, false) != cfg.PasswordAddResult {
		t.Fatal("explicit private output ignored")
	}
}

func TestCLICredentialDeliveryPersistsInLocalFiles(t *testing.T) {
	clearCLISensitiveEnvironment(t)
	t.Setenv("CHATGPT_LOGIN_PASSWORD", "synthetic-cli-password")
	for _, test := range []struct {
		name, operation, resultFlag string
	}{
		{"totp-default", "--setup-totp", ""},
		{"password-default", "--add-password", ""},
		{"totp-explicit", "--setup-totp", "--totp-result="},
		{"password-explicit", "--add-password", "--password-add-result="},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			args := []string{"--email=cli-persistence@example.test", "--output-root=" + filepath.Join(root, "jobs"), test.operation}
			if test.resultFlag != "" {
				args = append(args, test.resultFlag+filepath.Join(root, "result.json"))
			}
			cfg, err := config.Parse(args)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			const stopped = "fixture stopped before authentication"
			handled, err := runCLIWithRunnerFactory(ctx, cfg, nil, strings.NewReader(""), io.Discard, func(cfg config.Config, manager *jobs.Manager, logger *slog.Logger) jobs.Runner {
				if _, err := makeJobRunner(cfg, manager, logger); err != nil {
					return func(context.Context, *jobs.Job, func(jobs.JobEvent)) error { return err }
				}
				// The real factory installs its persistent store. Stop the job
				// after submission, before any authentication can take place.
				return func(context.Context, *jobs.Job, func(jobs.JobEvent)) error { return errors.New(stopped) }
			})
			if !handled || err == nil || !strings.Contains(err.Error(), stopped) {
				t.Fatal("CLI rejected the operation before persistent runner admission", err)
			}
			fresh, err := credentials.NewSecureFileStore(filepath.Join(cfg.OutputRoot, "credentials"))
			if err != nil {
				t.Fatal(err)
			}
			saved, err := fresh.Load("cli-persistence@example.test")
			if err != nil || saved.Password != "synthetic-cli-password" {
				t.Fatal("CLI submission lost its credential instead of persisting it in its private file root", err)
			}
		})
	}
}
