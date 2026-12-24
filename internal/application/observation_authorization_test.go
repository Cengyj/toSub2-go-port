package application

import (
	"testing"

	"tosub2-go-port/internal/jobs"
)

func TestAccountObservationRequiresSupportedAuthorization(t *testing.T) {
	entry := AccountInventoryEntry{QueryAccount: jobs.QueryAccount{ID: "synthetic-account", ResultSaved: true, AuthorizationMethod: jobs.AuthorizationMethodUnsupported}, ExportRegular: true}
	if got := accountObservation(entry); got.CanQuery || got.Reason == "" {
		t.Fatal("unsupported authorization shown as usable")
	}
	entry.AuthorizationMethod = jobs.AuthorizationMethodChatGPT
	if got := accountObservation(entry); !got.CanQuery || got.Reason != "" {
		t.Fatal("supported grant not usable after independent reauthorization")
	}
}

func TestUploadPreflightRejectsUnsupportedAuthorization(t *testing.T) {
	values := map[string]any{"uploadTarget": "cpa", "cpaConfig": map[string]any{"baseUrl": "https://example.invalid", "adminApiKey": "synthetic"}}
	if err := validateWorkflowUploadSettings(values, jobs.AuthorizationMethodUnsupported); err == nil {
		t.Fatal("unsupported workflow provider accepted")
	}
	if err := validateWorkflowUploadSettings(values, jobs.AuthorizationMethodChatGPT); err != nil {
		t.Fatal(err)
	}
	values["authorizationMethod"] = jobs.AuthorizationMethodChatGPT
	if err := validateWorkflowUploadSettings(values, jobs.AuthorizationMethodUnsupported); err == nil {
		t.Fatal("request overrode the saved grant")
	}
	values["authorizationMethod"] = jobs.AuthorizationMethodUnsupported
	if err := ValidateUploadSettings(values); err == nil {
		t.Fatal("unsupported request accepted")
	}
}
