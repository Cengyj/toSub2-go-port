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
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
)

func TestCLIInputPreservesPasswordAndWaitsForManualPrompt(t *testing.T) {
	clearCLISensitiveEnvironment(t)
	dir := t.TempDir()
	output := filepath.Join(dir, "result.json")
	cfg, err := config.Parse([]string{"--email=cli-input@example.test", "--output-root=" + filepath.Join(dir, "jobs"), "--output-mode=sub2api", "--sub2api-out=" + output})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	const password = " \tSynthetic-Password9! "
	var terminal strings.Builder
	_, err = runCLIWithRunnerFactory(ctx, cfg, nil, strings.NewReader(password+"\n \t123456 \n"), &terminal, func(cfg config.Config, m *jobs.Manager, _ *slog.Logger) jobs.Runner {
		return func(ctx context.Context, job *jobs.Job, emit func(jobs.JobEvent)) error {
			emit(jobs.JobEvent{JobID: job.ID, Stage: "email_otp", Status: jobs.StatusWaitingInput, Prompt: "Automatic mailbox", Data: map[string]any{"mailStatus": "polling"}})
			// Leave the CLI event loop time to process the automatic event. No
			// stdin line belongs to it; both lines belong to later prompts.
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(50 * time.Millisecond):
			}
			if _, ok := m.ConsumeInput(job.ID, "email_otp"); ok {
				t.Error("automatic polling consumed a later manual credential")
			}
			for _, step := range []struct{ stage, want string }{{"password", password}, {"email_otp", "123456"}} {
				emit(jobs.JobEvent{JobID: job.ID, Stage: step.stage, Status: jobs.StatusWaitingInput, Prompt: "Manual fixture input"})
				for {
					if value, ok := m.ConsumeInput(job.ID, step.stage); ok {
						if value != step.want {
							t.Errorf("input changed for stage %s", step.stage)
						}
						break
					}
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-time.After(time.Millisecond):
					}
				}
			}
			return protocol.WritePrivateJSON(filepath.Join(cfg.OutputRoot, job.ID, "sub2api-import-oauth.json"), map[string]any{"email": job.Email, "fixture": true})
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(terminal.String(), "（r 重发，q 退出）") != 1 || strings.Contains(terminal.String(), "123456") || strings.Contains(terminal.String(), password) {
		t.Fatal("CLI must show email controls only on the manual prompt and never echo credentials")
	}
}

type delayedCLIInput struct {
	ctx              context.Context
	started, release chan struct{}
}

func (r *delayedCLIInput) Read(dst []byte) (int, error) {
	if r.started == nil {
		return 0, io.EOF
	}
	close(r.started)
	r.started = nil
	select {
	case <-r.ctx.Done():
		return 0, r.ctx.Err()
	case <-r.release:
		return copy(dst, "stale-fixture\n"), nil
	}
}

func TestCLIDelayedLineCannotReachReopenedPrompt(t *testing.T) {
	clearCLISensitiveEnvironment(t)
	dir := t.TempDir()
	cfg, err := config.Parse([]string{"--email=delayed@example.test", "--output-root=" + filepath.Join(dir, "jobs"), "--output-mode=sub2api", "--sub2api-out=" + filepath.Join(dir, "result.json")})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started := make(chan struct{})
	reader := &delayedCLIInput{ctx: ctx, started: started, release: make(chan struct{})}
	var out strings.Builder
	_, err = runCLIWithRunnerFactory(ctx, cfg, nil, reader, &out, func(_ config.Config, m *jobs.Manager, _ *slog.Logger) jobs.Runner {
		return func(ctx context.Context, j *jobs.Job, emit func(jobs.JobEvent)) error {
			wait := jobs.JobEvent{JobID: j.ID, Stage: "password", Status: jobs.StatusWaitingInput, Prompt: "fixture"}
			emit(wait)
			select {
			case <-started:
			case <-ctx.Done():
				return ctx.Err()
			}
			emit(jobs.JobEvent{JobID: j.ID, Stage: "working", Status: jobs.StatusRunning})
			emit(wait)
			close(reader.release)
			for {
				if _, ok := m.ConsumeInput(j.ID, "password"); ok {
					t.Error("a line read for a closed prompt reached the next one")
					return errors.New("stale input")
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(5 * time.Millisecond):
				}
			}
		}
	})
	if err == nil || !strings.Contains(err.Error(), "输入提示已变化") || strings.Contains(out.String(), "stale-fixture") {
		t.Fatal("expected an explicit, private stale-input refusal")
	}
}
