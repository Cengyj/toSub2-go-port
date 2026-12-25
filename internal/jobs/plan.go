package jobs

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"tosub2-go-port/internal/accountplan"
)

// Read the tier and expiry from the same account in the current export.
// A matching row with no known expiry differs from a missing export.
func outputSubscriptionMetadata(root, id, email string) (plan, expiry string, found bool) {
	email = strings.TrimSpace(email)
	if email == "" {
		return "unknown", "", false
	}
	data, err := readPlanExport(filepath.Join(root, id, "sub2api-import-oauth.json"))
	if err != nil {
		return "unknown", "", false
	}
	var document struct {
		Type     string           `json:"type"`
		Accounts []map[string]any `json:"accounts"`
	}
	if json.Unmarshal(data, &document) != nil || document.Type != "sub2api-data" {
		return "unknown", "", false
	}
	for _, account := range document.Accounts {
		credentials, _ := account["credentials"].(map[string]any)
		extra, _ := account["extra"].(map[string]any)
		var identity outputAccountIdentity
		identity.Name, _ = account["name"].(string)
		identity.Credentials.Email, _ = credentials["email"].(string)
		identity.Extra.Email, _ = extra["email"].(string)
		if !strings.EqualFold(identity.email(), email) {
			continue
		}
		return accountplan.FromAccount(account), subscriptionExpiry(account, credentials, extra), true
	}
	return "unknown", "", false
}

// Plan inspection has a tighter bound than private recovery and never follows
// symlinks. The bounded read also handles files growing after the size check.
func readPlanExport(path string) ([]byte, error) {
	const maxSize = 2 << 20
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxSize {
		return nil, errors.New("invalid plan metadata source")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, errors.New("plan metadata source changed")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxSize {
		return nil, errors.New("plan metadata source is too large")
	}
	return data, nil
}
