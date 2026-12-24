package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/mail"
	"tosub2-go-port/internal/settings"
)

func TestSavedMailConfigurationUsedByImportedPOSTBodyAtEmailStage(t *testing.T) {
	root := t.TempDir()
	cfg := sessionAuditConfig(root, "")
	cfg.MailPollTimeoutMS, cfg.MailPollIntervalMS = 2000, 10
	manager, _, _ := sessionAuditManager(t, cfg, credentials.NewMemoryStore())
	job, err := manager.Submit(jobs.Spec{ID: "post-mail", Email: "mail@example.invalid", Input: map[string]any{"totp": "234567"}})
	if err != nil {
		t.Fatal(err)
	}
	key, err := credentials.NewMemoryStateProtector()
	if err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int64
	const body = "opaque-imported-mailbox"
	mailbox := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil || string(b) != body || r.Method != http.MethodPost || r.Header.Get("X-Fixture") != "current" {
			t.Error("mail request lost saved endpoint configuration or imported body")
		}
		if hits.Add(1) == 1 {
			io.WriteString(w, "[]")
			return
		}
		io.WriteString(w, `[{"id":"new","subject":"Your OpenAI verification code is 654321"}]`)
	}))
	defer mailbox.Close()
	repo := settings.New(root, key)
	data, err := json.Marshal(map[string]string{"method": "POST", "url": mailbox.URL, "headersText": `{"X-Fixture":"current"}`})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Save(t.Context(), settings.Mail, 0, data); err != nil {
		t.Fatal(err)
	}
	input := newOperationInput(cfg, manager, job.ID, func(jobs.JobEvent) {}, "", mail.RequestConfig{Method: "POST", Body: body}, nil)
	input.mailSettings = settings.New(root, key)
	if _, err := input.read(t.Context(), "totp", ""); err != nil || hits.Load() != 0 || input.mailSettings == nil {
		t.Fatal("an unrelated input stage consumed mailbox configuration", err)
	}
	if err := input.beforeEmailOTP(t.Context()); err != nil || hits.Load() != 1 {
		t.Fatal("baseline did not reach configured mailbox", err)
	}
	input.emailOTPRequested(time.Now())
	value, err := input.read(t.Context(), "email_otp", "")
	if err != nil || value != "654321" || hits.Load() != 2 {
		t.Fatal("mailbox poll did not recover the new message", err)
	}

	// A POST credential must stay bound to the configured endpoint, even
	// when an unrelated account supplies its own mailbox URL.
	foreign := newOperationInput(cfg, manager, job.ID, func(jobs.JobEvent) {}, "https://other.example.invalid", mail.RequestConfig{Body: body}, nil)
	foreign.mailSettings = repo
	foreign.resolveMailbox(t.Context())
	if foreign.mailRequest.Headers["X-Fixture"] != "" || !strings.Contains(foreign.mailURL, "other.example.invalid") {
		t.Fatal("configured POST credentials crossed account endpoints")
	}
}

func TestOperationInputConsumesStageAliasesOnce(t *testing.T) {
	for _, tc := range []struct{ stage, alias, value, want string }{
		{"password", "password", " \tSynthetic Password9! ", " \tSynthetic Password9! "},
		{"email_otp", "emailOtp", " 123456 ", "123456"},
		{"totp", "mfa_otp", " 234567 ", "234567"},
		{"sms_otp", "phone_otp", " 345678 ", "345678"},
		{"totp_setup", "totp_setup_otp", " 456789 ", "456789"},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			cfg := sessionAuditConfig(t.TempDir(), "")
			manager, _, _ := sessionAuditManager(t, cfg, credentials.NewMemoryStore())
			job, err := manager.Submit(jobs.Spec{ID: "input", Email: "input@example.test", Input: map[string]any{tc.alias: tc.value}})
			if err != nil {
				t.Fatal(err)
			}
			var events []jobs.JobEvent
			var password string
			input := newOperationInput(cfg, manager, job.ID, func(event jobs.JobEvent) { events = append(events, event) }, "", mail.RequestConfig{}, func(value string) { password = value })
			value, err := input.read(t.Context(), tc.stage, "synthetic prompt")
			if err != nil || value != tc.want {
				t.Fatalf("stage input changed: %q, %v", value, err)
			}
			if _, exists := manager.ConsumeInput(job.ID, tc.alias); exists {
				t.Fatal("accepted code remained available for replay")
			}
			if len(events) != 1 || events[0].Status != jobs.StatusWaitingInput || events[0].Stage != tc.stage || events[0].Prompt != "synthetic prompt" {
				t.Fatal("manual input emitted incorrect or duplicate waiting events")
			}
			if tc.stage == "password" && password != tc.want || tc.stage != "password" && password != "" {
				t.Fatal("password update crossed input stages")
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			value, err = input.read(ctx, tc.stage, "retry prompt")
			if !errors.Is(err, context.Canceled) || value != "" || len(events) != 2 {
				t.Fatal("canceled repeat input reused a value or emitted extra events", err)
			}
		})
	}
}
