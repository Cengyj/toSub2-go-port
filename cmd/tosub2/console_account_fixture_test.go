package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

// Only these six fields are part of the confirmed upload/download selection.
type fixtureAccountSelection struct {
	ID              string    `json:"id"`
	Email           string    `json:"email"`
	CreatedAt       time.Time `json:"createdAt"`
	LastOperationAt time.Time `json:"lastOperationAt"`
	AccountVersion  string    `json:"accountVersion"`
	CanDownload     bool      `json:"canDownload"`
}

type fixtureAccountView struct {
	fixtureAccountSelection
	AccountRecordVersion string
	Status               string
	PromptVersion        string
	RestartVersion       string
}

func readFixtureAccount(t *testing.T, id string, data []byte) fixtureAccountView {
	t.Helper()
	var account fixtureAccountView
	if json.Unmarshal(data, &account) != nil || account.ID != id || account.Email == "" ||
		account.AccountVersion == "" || account.AccountRecordVersion == "" {
		t.Fatal("account view missing the selected identity or its versions")
	}
	return account
}

func (request consoleFixtureRequest) account(t *testing.T, id string) fixtureAccountView {
	t.Helper()
	return readFixtureAccount(t, id, request(http.MethodGet, "/api/jobs/"+id, nil, http.StatusOK))
}

func (a fixtureAccountView) selection() map[string]any {
	return map[string]any{"ids": []string{a.ID}, "accounts": []fixtureAccountSelection{a.fixtureAccountSelection}}
}

// Active commands follow one attempt across progress events. New actions
// require the operation version displayed when the operator selected the job.
func (a fixtureAccountView) headers(action string) http.Header {
	h := make(http.Header)
	switch action {
	case "logs":
		h.Set("X-Account-Record-Version", a.AccountRecordVersion)
	case "cancel", "input", "totp-setup":
		h.Set("X-Account-Record-Version", a.AccountRecordVersion)
		h.Set("X-Account-Operation-At", a.LastOperationAt.Format(time.RFC3339Nano))
		if action == "cancel" && a.RestartVersion != "" {
			h.Set("X-Account-Restart-Version", a.RestartVersion)
		}
		if action == "input" && a.PromptVersion != "" {
			h.Set("X-Account-Prompt-Version", a.PromptVersion)
		}
	default:
		h.Set("X-Account-Version", a.AccountVersion)
		if action == "account-info" {
			h.Set("X-Account-Created-At", a.CreatedAt.Format(time.RFC3339Nano))
		}
	}
	return h
}
