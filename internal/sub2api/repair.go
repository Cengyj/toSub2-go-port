package sub2api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/transport"
)

// RepairAccount is a request-local projection. Persist only ID and the two
// digests in a repair intent. Neither an account name nor a note is identity.
type RepairAccount struct {
	ID           int
	Email        string `json:"-"`
	ClientID     string `json:"-"`
	UserID       string `json:"-"`
	Workspace    string `json:"-"`
	Note         string `json:"-"`
	InvalidNote  bool   `json:"-"`
	Identity     string
	Revision     string
	PlanType     string
	GroupIDs     []int
	NeedsRelogin bool
}

func repairDigest(parts ...any) string {
	b, _ := json.Marshal(parts) // Only strings, integers, booleans and group IDs.
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// RepairBackendIdentity binds the actual key as well as the destination.
// Restricted and full-access keys can have identical prefixes.
func RepairBackendIdentity(cfg Config) string {
	return "sub2api:" + repairDigest(cfg.BaseURL, cfg.APIKey)
}

func (i uploadIdentity) repairDigest() string {
	return repairDigest("sub2api-repair-v1", i.email, i.client, i.user, i.workspace)
}

var repairTokenFields = [...]string{"access_token", "refresh_token", "id_token"}

// The full v0.2.32 DTO omits sensitive keys. Some compatible responses
// instead include a placeholder, occasionally retaining a prefix or suffix.
func repairTokenMasked(token string) bool {
	switch strings.ToLower(strings.TrimSpace(token)) {
	case "", "redacted", "[redacted]", "<redacted>", "masked", "[masked]", "<masked>":
		return true
	}
	return strings.Contains(token, "***") || strings.Contains(token, "•••")
}

// RemoteCredentialEvidence skips placeholders only in remote DTOs. A masked
// JWT cannot prove or contradict identity. Treat the returned map as read-only.
func RemoteCredentialEvidence(creds map[string]any) map[string]any {
	var filtered map[string]any
	for _, key := range repairTokenFields {
		if token, ok := creds[key].(string); ok && token != "" && repairTokenMasked(token) {
			if filtered == nil {
				filtered = cloneMap(creds)
			}
			delete(filtered, key)
		}
	}
	if filtered != nil {
		return filtered
	}
	return creds
}

// A local export may need to recover missing metadata from its own claims.
// A remote row must identify the current grant in credentials itself. In
// particular the generic user_id and OIDC sub are different namespaces.
func repairIdentity(account map[string]any, local bool) (uploadIdentity, error) {
	creds, ok := account["credentials"].(map[string]any)
	extra, hasExtra := account["extra"].(map[string]any)
	if !ok || !hasExtra && account["extra"] != nil || account["platform"] != "openai" || account["type"] != "oauth" {
		return uploadIdentity{}, protocol.ErrOAuthExportIdentity
	}
	if !local {
		creds = RemoteCredentialEvidence(creds)
	}
	claims, err := protocol.InspectOAuthExport(creds, extra, "")
	if err != nil {
		return uploadIdentity{}, err
	}
	i := uploadIdentity{
		email:     stringValue(creds["email"]),
		client:    stringValue(creds["client_id"]),
		user:      stringValue(creds["chatgpt_user_id"]),
		workspace: oauthAccountID(creds, nil),
	}
	if local {
		i.email = cmp.Or(i.email, stringValue(extra["email"]), claims.Metadata.Email)
		i.workspace = cmp.Or(i.workspace, oauthAccountID(nil, extra), claims.Metadata.ChatGPTAccountID)
		i.client = cmp.Or(i.client, stringValue(extra["client_id"]))
		i.user = cmp.Or(i.user, stringValue(extra["chatgpt_user_id"]))
		for _, token := range []map[string]any{claims.Access, claims.ID} {
			i.client = cmp.Or(i.client, stringValue(token["client_id"]), stringValue(token["azp"]))
			for _, key := range []string{"auth", "https://api.openai.com/auth"} {
				auth, _ := token[key].(map[string]any)
				i.user = cmp.Or(i.user, stringValue(auth["chatgpt_user_id"]))
			}
			i.user = cmp.Or(i.user, stringValue(token["chatgpt_user_id"]))
		}
		i.client = cmp.Or(i.client, stringValue(claims.ID["aud"]))
	}
	i.email = strings.ToLower(strings.TrimSpace(i.email))
	if i.client != protocol.DefaultCodexClientID || i.email == "" || len(i.email) > 254 || emailRe.FindString(i.email) != i.email {
		return uploadIdentity{}, protocol.ErrOAuthExportIdentity
	}
	for _, value := range []string{i.client, i.user, i.workspace} {
		if value == "" || len(value) > 512 || strings.ContainsAny(value, " \t\r\n\x00") {
			return uploadIdentity{}, protocol.ErrOAuthExportIdentity
		}
	}
	return i, nil
}

func RepairIdentity(local map[string]any) (string, error) {
	i, err := repairIdentity(local, true)
	if err != nil {
		return "", err
	}
	return i.repairDigest(), nil
}

func repairGroups(row map[string]any) ([]int, error) {
	raw, present := row["group_ids"]
	if !present {
		// The full DTO omits an empty group_ids. A missing group list in
		// an unrecognized response cannot establish ungrouped membership.
		created, _ := time.Parse(time.RFC3339Nano, stringValue(row["created_at"]))
		if _, valid := nonnegativeInteger(row["current_concurrency"]); valid && !created.IsZero() {
			return nil, nil
		}
	}
	var n int
	switch groups := raw.(type) {
	case []any:
		for _, group := range groups {
			if _, text := group.(string); text {
				return nil, ErrScopedRepairIdentity
			}
		}
		n = len(groups)
	case []int:
		n = len(groups)
	default:
		return nil, ErrScopedRepairIdentity
	}
	ids, err := ParseGroupIDs(raw)
	if err != nil || len(ids) != n {
		return nil, ErrScopedRepairIdentity
	}
	slices.Sort(ids)
	return ids, nil
}

// AccountError401 matches the account error shared by repair and cleanup.
// An active account's temporary OAuth cooldown belongs to the target.
func AccountError401(message string) bool {
	for _, prefix := range []string{"Token revoked (401):", "Unauthorized (401):", "Authentication failed (401):", "OAuth 401 (no refresh_token):", "Custom error code 401: "} {
		if strings.HasPrefix(message, prefix) {
			return true
		}
	}
	return false
}

var temporary403Pattern = regexp.MustCompile(`^OpenAI 403 temporary cooldown \([1-9][0-9]*/[1-9][0-9]*\): Access forbidden \(403\):`)

// AccountDiagnostic gives a recognized account error precedence over a
// temporary cooldown. A live cooldown has a deadline and can veto cleanup,
// but only AccountError401 can establish a need for relogin.
func AccountDiagnostic(row map[string]any, now time.Time) (int, time.Time) {
	if row["status"] == "error" {
		if status := accountErrorStatus(stringValue(row["error_message"])); status != 0 {
			return status, time.Time{}
		}
	}
	deadline := stringValue(row["temp_unschedulable_until"])
	if deadline == "" {
		return 0, time.Time{}
	}
	until, err := time.Parse(time.RFC3339Nano, deadline)
	if err == nil && until.After(now) {
		if status := accountCooldownStatus(stringValue(row["temp_unschedulable_reason"])); status != 0 {
			return status, until.UTC()
		}
	}
	return 0, time.Time{}
}

// Recognize only prefixes generated by Sub2API itself. A status number in an
// arbitrary diagnostic sentence, account name or nested error body is not proof.
func accountErrorStatus(message string) int {
	if AccountError401(message) {
		return http.StatusUnauthorized
	}
	for _, prefix := range []string{"Payment required (402):", "Workspace deactivated (402):"} {
		if strings.HasPrefix(message, prefix) {
			return http.StatusPaymentRequired
		}
	}
	if strings.HasPrefix(message, "Access forbidden (403):") {
		return http.StatusForbidden
	}
	for _, status := range []int{402, 403, 429} {
		if strings.HasPrefix(message, "Custom error code "+strconv.Itoa(status)+": ") {
			return status
		}
	}
	return 0
}

func accountCooldownStatus(reason string) int {
	if strings.HasPrefix(reason, "OAuth 401:") || strings.HasPrefix(reason, "Authentication failed (401):") {
		return http.StatusUnauthorized
	}
	if temporary403Pattern.MatchString(reason) {
		return http.StatusForbidden
	}
	if authmaterial.ValidateUnambiguousJSON([]byte(reason)) != nil {
		return 0
	}
	var rule map[string]any
	decoder := json.NewDecoder(strings.NewReader(reason))
	decoder.UseNumber()
	if decoder.Decode(&rule) != nil {
		return 0
	}
	if scope, exists := rule["scope"]; exists && scope != "" && scope != "account" {
		return 0
	}
	switch rule["status_code"] {
	case json.Number("401"):
		return http.StatusUnauthorized
	case json.Number("402"):
		return http.StatusPaymentRequired
	case json.Number("403"):
		return http.StatusForbidden
	case json.Number("429"):
		return http.StatusTooManyRequests
	}
	return 0
}

func repairPrimaryRow(row map[string]any) bool {
	dimension := row["quota_dimension"]
	_, message := row["error_message"].(string)
	return row["parent_account_id"] == nil && (dimension == nil || dimension == "" || dimension == "global") &&
		(row["error_message"] == nil || message)
}

func InspectRepairAccount(row map[string]any) (RepairAccount, error) {
	id := intValue(row["id"])
	_, textID := row["id"].(string)
	updated, err := time.Parse(time.RFC3339Nano, stringValue(row["updated_at"]))
	status := stringValue(row["status"])
	if id <= 0 || textID || int64(int(id)) != id || err != nil || updated.IsZero() || status == "" || !repairPrimaryRow(row) {
		return RepairAccount{}, ErrScopedRepairIdentity
	}
	groups, err := repairGroups(row)
	if err != nil {
		return RepairAccount{}, err
	}
	i, err := repairIdentity(row, false)
	if err != nil {
		return RepairAccount{}, ErrScopedRepairIdentity
	}
	message := stringValue(row["error_message"])
	note, text := row["notes"].(string)
	a := RepairAccount{ID: int(id), Email: i.email, ClientID: i.client, UserID: i.user, Workspace: i.workspace,
		Note: note, InvalidNote: !text && row["notes"] != nil, Identity: i.repairDigest(), PlanType: AccountPlanType(row),
		GroupIDs: groups, NeedsRelogin: status == "error" && AccountError401(message)}
	a.Revision = repairDigest("sub2api-repair-row-v1", a.ID, a.Identity, a.PlanType, a.GroupIDs, status, message,
		updated.UTC().Format(time.RFC3339Nano), stringValue(row["created_at"]), stringValue(row["notes"]), row["schedulable"] == true)
	return a, nil
}

func (c *Client) RepairAccount(ctx context.Context, id int) (RepairAccount, error) {
	if intValue(id) == 0 {
		return RepairAccount{}, ErrScopedRepairIdentity
	}
	row, err := c.openAIOAuthDetail(ctx, strconv.Itoa(id))
	if err != nil {
		return RepairAccount{}, err
	}
	return InspectRepairAccount(row)
}

// RepairAccountInScope matches inventory observation: an empty selection
// covers only ungrouped accounts, otherwise any shared group suffices.
func RepairAccountInScope(account RepairAccount, groups []int) bool {
	if len(groups) == 0 {
		return len(account.GroupIDs) == 0
	}
	return groupsContain(account.GroupIDs, groups)
}

// RepairDiscovery separates candidates from skipped 401s. The latter
// can only veto cleanup in this cycle, even if the account changes group.
type RepairDiscovery struct {
	Accounts      []RepairAccount
	Missing       int
	Skipped401IDs []int64 `json:"-"`
}

// RepairAccounts lists confirmed 401 errors in the selected groups.
func (c *Client) RepairAccounts(ctx context.Context, groups []int) (RepairDiscovery, error) {
	rows, err := c.ErrorAccounts(ctx, nil)
	if err != nil {
		return RepairDiscovery{}, err
	}
	var found RepairDiscovery
	now := time.Now()
	for _, row := range rows {
		// Capture the list evidence before any detail fills an omitted field.
		status, _ := AccountDiagnostic(row, now)
		candidate, missing, err := c.repairCandidate(ctx, row, groups)
		if err != nil {
			return RepairDiscovery{}, err
		}
		if missing {
			found.Missing++
		}
		if candidate.NeedsRelogin {
			found.Accounts = append(found.Accounts, candidate)
		} else if status == http.StatusUnauthorized || missing && AccountError401(stringValue(row["error_message"])) {
			// ErrorAccounts checks that every ID is positive and unique.
			found.Skipped401IDs = append(found.Skipped401IDs, intValue(row["id"]))
		}
	}
	return found, nil
}

func (c *Client) repairCandidate(ctx context.Context, row map[string]any, groups []int) (candidate RepairAccount, missing bool, err error) {
	ids, err := repairGroups(row)
	if err != nil {
		return RepairAccount{}, true, nil
	}
	if !RepairAccountInScope(RepairAccount{GroupIDs: ids}, groups) {
		return RepairAccount{}, false, nil
	}
	message := stringValue(row["error_message"])
	if message != "" && !AccountError401(message) {
		return RepairAccount{}, false, nil
	}
	a, err := InspectRepairAccount(row)
	if err == nil && message != "" {
		return a, false, nil
	}
	// Fill an omitted field only. Never replace a conflicting
	// identity or promote a shadow account from another response.
	// Scoped v0.2.32 details omit the same fields as their list.
	if row["updated_at"] == nil || !repairPrimaryRow(row) || err != nil && (row["credentials"] != nil || message == "") {
		return RepairAccount{}, true, nil
	}
	detail, err := c.openAIOAuthDetail(ctx, strconv.FormatInt(intValue(row["id"]), 10))
	if err != nil {
		return RepairAccount{}, false, err
	}
	if row["credentials"] == nil {
		row["credentials"] = detail["credentials"]
	} else {
		row["error_message"] = detail["error_message"]
	}
	a, err = InspectRepairAccount(row)
	confirmed, detailErr := InspectRepairAccount(detail)
	if err != nil || detailErr != nil || a.Revision != confirmed.Revision || stringValue(detail["error_message"]) == "" {
		return RepairAccount{}, true, nil
	}
	return a, false, nil
}

// IsRepairNotSent distinguishes a failed preflight from both an explicit
// rejection and a write whose result still needs reconciliation.
func IsRepairNotSent(err error) bool {
	// An unsent readback following a confirmed update is never evidence
	// that the preceding POST was unsent.
	var recovery *UploadRecoveryError
	if errors.As(err, &recovery) {
		return false
	}
	if _, ok := err.(*uploadPreparationError); ok {
		return true
	}
	return transport.IsRequestDefinitelyUnsent(err)
}

func repairCredentials(local map[string]any, expected string) (map[string]any, error) {
	i, err := repairIdentity(local, true)
	if err != nil || i.repairDigest() != expected {
		return nil, protocol.ErrOAuthExportIdentity
	}
	creds := cloneMap(local["credentials"])
	creds["email"], creds["client_id"], creds["chatgpt_user_id"], creds["chatgpt_account_id"] = i.email, i.client, i.user, i.workspace
	for _, key := range []string{"access_token", "refresh_token"} {
		if value := stringValue(creds[key]); value == "" || strings.ContainsAny(value, " \t\r\n\x00") {
			return nil, protocol.ErrOAuthExportIdentity
		}
	}
	account := cloneMap(local)
	account["credentials"] = creds
	decoded, _, err := decodeOAuthUpload(map[string]any{"accounts": []any{account}})
	if err != nil {
		return nil, err
	}
	return decoded[0].account, nil
}

// RepairAccountCredentials never uses the importer's update-or-create path.
// The target has no conditional grant version on the dedicated OAuth action.
// Check the original ID again under the same lease as ordinary uploads, as
// late as possible after the potentially slow local quality check.
func (c *Client) RepairAccountCredentials(ctx context.Context, expected RepairAccount, local map[string]any, guard func(RepairAccount) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return &uploadPreparationError{stage: "authorization", cause: err}
	}
	if intValue(expected.ID) == 0 || expected.Revision == "" || expected.Identity == "" {
		return &uploadPreparationError{stage: "identity", cause: protocol.ErrOAuthExportIdentity}
	}
	account, err := repairCredentials(local, expected.Identity)
	if err != nil {
		return &uploadPreparationError{stage: "validation", cause: err}
	}
	backend, err := normalizeBaseURL(c.cfg.BaseURL)
	if err != nil {
		return &uploadPreparationError{stage: "validation", cause: err}
	}
	if err := c.checkAuthorizationSync(ctx, account); err != nil {
		return &uploadPreparationError{stage: "authorization", cause: err}
	}
	unlock, err := lockBackendUpload(ctx, backend)
	if err != nil {
		return &uploadPreparationError{stage: "authorization", cause: err}
	}
	defer unlock()
	if c.cfg.LockScopedImport != nil {
		release, err := c.cfg.LockScopedImport()
		if err != nil {
			return &uploadPreparationError{stage: "authorization", cause: err}
		}
		defer release()
	}
	// Another upload can keep this request waiting after its first check.
	// Match the ordinary upload's under-lock authorization revalidation.
	if err := c.checkAuthorizationSync(ctx, account); err != nil {
		return &uploadPreparationError{stage: "authorization", cause: err}
	}
	current, err := c.RepairAccount(ctx, expected.ID)
	if err != nil {
		return &uploadPreparationError{stage: "lookup", cause: err}
	}
	if !current.NeedsRelogin || !RepairAccountInScope(current, c.cfg.GroupIDs) ||
		current.Identity != expected.Identity || current.Revision != expected.Revision {
		return &uploadPreparationError{stage: "identity", cause: protocol.ErrOAuthExportIdentity}
	}
	if guard != nil {
		if err := guard(current); err != nil {
			return &uploadPreparationError{stage: "authorization", cause: err}
		}
	}
	if err := ctx.Err(); err != nil {
		return &uploadPreparationError{stage: "authorization", cause: err}
	}
	// Updating a known ID does not mint a new project marker. The server
	// merges only these authorization fields into the existing credentials.
	creds := account["credentials"].(map[string]any)
	fields := make(map[string]any)
	for _, key := range oauthCredentialFields {
		if value, ok := creds[key]; ok && value != "" {
			fields[key] = value
		}
	}
	if expiry, ok := nonnegativeInteger(fields["expires_at"]); ok {
		fields["expires_at"] = time.Unix(expiry, 0).UTC().Format(time.RFC3339)
	}
	id := strconv.Itoa(expected.ID)
	var finish func(error) error
	if c.cfg.StartGrantTransfer != nil {
		finish, err = c.cfg.StartGrantTransfer(ctx, account)
		if err != nil {
			return &uploadPreparationError{stage: "authorization", cause: err}
		}
	}
	// A transport or retry hook may panic after receiving the grant. Settle
	// its leases exactly once with an unknown outcome during unwinding.
	var finishErr error
	err = ErrMutationOutcomeUnknown
	func() {
		if finish != nil {
			defer func() { finishErr = finish(err) }()
		}
		err = c.applyRepair(ctx, id, fields, current)
	}()
	if err != nil {
		if finishErr != nil {
			return errors.Join(err, finishErr)
		}
		return err
	}
	// v0.2.32 treats the embedded clear-error and cache invalidation as
	// best-effort. Never issue a second write on an inconclusive readback.
	row, readErr := c.openAIOAuthDetail(ctx, id)
	if readErr != nil || finishErr != nil {
		return &UploadRecoveryError{stage: "verify", cause: errors.Join(readErr, finishErr)}
	}
	saved, ok := recoveredRepairAccount(row, current, fields)
	if !ok {
		return &UploadRecoveryError{stage: "verify"}
	}
	on, known := row["schedulable"].(bool)
	if !known {
		return &UploadRecoveryError{stage: "schedule_verify"}
	}
	if on {
		return nil
	}
	// The grant is already committed. Revalidate ownership and policy under
	// the same target lock, without starting a second grant transfer or probe.
	if guard != nil {
		if err := guard(saved); err != nil {
			return &UploadRecoveryError{stage: "schedule_blocked"}
		}
	}
	if err := ctx.Err(); err != nil {
		return &UploadRecoveryError{stage: "schedule_blocked", cause: err}
	}
	// Only the fresh detail can confirm the switch. Even a lost POST
	// response can be reconciled this way without replaying either write.
	err = c.request(ctx, http.MethodPost, "api/v1/admin/accounts/"+id+"/schedulable", map[string]bool{"schedulable": true}, nil)
	if err != nil && !IsMutationOutcomeUnknown(err) {
		return &UploadRecoveryError{stage: "schedule_refused", cause: err}
	}
	row, readErr = c.openAIOAuthDetail(ctx, id)
	if _, ok := recoveredRepairAccount(row, current, fields); readErr != nil || !ok || row["schedulable"] != true {
		return &UploadRecoveryError{stage: "schedule_verify", cause: errors.Join(err, readErr)}
	}
	return nil
}

func recoveredRepairAccount(row map[string]any, current RepairAccount, fields map[string]any) (RepairAccount, bool) {
	if row["status"] != "active" || stringValue(row["error_message"]) != "" || TemporaryOAuth401(row, time.Now()) {
		return RepairAccount{}, false
	}
	return matchRepairReceipt(row, current, fields)
}

func matchRepairReceipt(row map[string]any, current RepairAccount, fields map[string]any) (RepairAccount, bool) {
	saved, err := InspectRepairAccount(row)
	if err != nil || saved.ID != current.ID || saved.Identity != current.Identity || !slices.Equal(saved.GroupIDs, current.GroupIDs) {
		return RepairAccount{}, false
	}
	creds, _ := row["credentials"].(map[string]any)
	for _, key := range repairTokenFields {
		want, submitted := fields[key].(string)
		if !submitted || creds[key] == nil {
			continue
		}
		got, ok := creds[key].(string)
		if !ok || got != want && !repairTokenMasked(got) {
			return RepairAccount{}, false
		}
	}
	return saved, true
}

func (c *Client) applyRepair(ctx context.Context, id string, fields map[string]any, current RepairAccount) error {
	if err := ctx.Err(); err != nil {
		return &uploadPreparationError{stage: "authorization", cause: err}
	}
	body := map[string]any{"type": "oauth", "credentials": fields}
	var raw any
	if err := c.request(ctx, http.MethodPost, "api/v1/admin/accounts/"+id+"/apply-oauth-credentials", body, &raw); err != nil {
		return classifyMutationError(err)
	}
	row, ok := ScopedAccountData(raw, id)
	if _, matches := matchRepairReceipt(row, current, fields); !ok || !matches {
		return ErrMutationOutcomeUnknown
	}
	return nil
}
