package inventoryremote

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/logging"
	"tosub2-go-port/internal/sub2api"
)

const scopedAccountSource = "sub2_scoped_account"

type subTarget struct {
	manager
	reader  *sub2api.Client
	options sub2api.UploadOptions
}

func NewSub2API(cfg sub2api.Config, options sub2api.UploadOptions) (Adapter, error) {
	if err := sub2api.ValidateScopedAdminKey(cfg.APIKey); err != nil {
		return nil, err
	}
	base, err := sub2api.ValidateBaseURL(cfg.BaseURL)
	if err != nil || options.Validate() != nil {
		return nil, ErrIncompatible
	}
	return &subTarget{manager: newManager(base, "x-api-key", cfg.APIKey, cfg.Timeout), reader: sub2api.New(cfg), options: *options.Clone()}, nil
}

// The restricted list provides account settings. A full-access list can also
// carry cached Codex usage in the same response.
func (s *subTarget) Observe(ctx context.Context) (Observation, error) {
	items, err := s.reader.InventoryOAuthAccounts(ctx)
	if err != nil {
		return Observation{}, subReadError(err)
	}
	now := time.Now().UTC()
	o := Observation{ObservedAt: now, IdentitiesRedacted: true, Records: make([]Record, 0, len(items))}
	// The scoped list includes a grouped row only when at least one of its
	// groups matches accounts.read. The same rule exposes that group in the
	// DTO. A visible row with an explicit empty group_ids is ungrouped.
	selected := make(map[int64]bool, len(s.options.GroupIDs))
	guard, _ := ctx.Value(sub2RepairFailuresKey{}).(*sub2RepairGuard)
	for _, group := range s.options.GroupIDs {
		selected[int64(group)] = true
	}
	for _, a := range items {
		id, ok := positiveInt(a["id"])
		groupIDs, err := sub2GroupIDs(a)
		fullList := fullSub2Account(a)
		if !ok || a["type"] != "oauth" || err != nil {
			return Observation{}, ErrIncomplete
		}
		inScope := len(selected) == 0 && len(groupIDs) == 0
		for _, gid := range groupIDs {
			if selected[gid] {
				inScope = true
			}
		}
		account := &AccountSettings{
			Name: logging.RedactText(strings.TrimSpace(str(a["name"]))), GroupIDs: groupIDs,
			Priority: optionalInt(a["priority"]), Concurrency: optionalInt(a["concurrency"]), LoadFactor: optionalInt(a["load_factor"]),
		}
		// Read only the explicit email field, never tokens or error text. Some
		// restricted lists expose the email solely as the account's name.
		for _, value := range []string{str(mapping(a["credentials"])["email"]), str(mapping(a["extra"])["email"]), str(a["email"])} {
			if email := safeEmail(logging.RedactText(strings.TrimSpace(value))); email != "" {
				account.Email = email
				break
			}
		}
		account.Status = sub2AccountStatus(a)
		if schedulable, ok := a["schedulable"].(bool); ok {
			account.Schedulable = &schedulable
		}
		r := Record{RemoteID: strconv.FormatInt(id, 10), InScope: inScope, Account: account, State: Unknown, Reason: "scoped_grant_redacted", Source: scopedAccountSource, ObservedAt: now}
		r.sub2ExplicitMail = account.Email != ""
		if !r.sub2ExplicitMail {
			account.Email = safeEmail(account.Name)
		}
		r.Short, r.Week = emptyWindows("unknown", scopedAccountSource)
		readSub2QuotaSnapshot(&r, a, fullList, now)
		if r.QuotaID == "" {
			r.sub2CandidateID = explicitSub2Member(a)
		}
		if err := readSub2Selection(&r, a); err != nil {
			return Observation{}, err
		}
		if account.Status == "disabled" || account.Status == "inactive" || a["schedulable"] == false {
			r.State, r.Reason = Disabled, "manager_disabled"
		} else if a["status"] == "error" {
			r.Reason = "remote_error_without_current_grant_proof"
		}
		readSub2CleanupEvidence(&r, a, now)
		if r.UpstreamStatus == http.StatusUnauthorized && guard != nil {
			guard.bind401(&r, a)
		}
		o.Records = append(o.Records, r)
	}
	o.Complete = true
	return o, nil
}

// A restricted row can have explicit member fields without usage windows.
// Inspect only those fields. Never infer a grant from a display name or
// publish these private collision keys as an observed quota identity.
func explicitSub2Member(row map[string]any) string {
	creds, extra := mapping(row["credentials"]), mapping(row["extra"])
	if !primarySub2Member(row) || creds["chatgpt_user_id"] == nil && extra["chatgpt_user_id"] == nil {
		return ""
	}
	fields := func(m map[string]any) map[string]any {
		return copyFields(m, "client_id", "chatgpt_user_id", "chatgpt_account_id", "account_id")
	}
	_, user, workspace, _ := identity(map[string]any{"credentials": fields(creds), "extra": fields(extra)})
	return quotaID(user, workspace)
}

// A scoped deletion reports the former account state, using the same
// vocabulary as the list. In particular "error" is a valid account state.
func sub2AccountStatus(account map[string]any) string {
	switch status := str(account["status"]); status {
	case "active", "inactive", "disabled", "error", "expired":
		return status
	}
	return ""
}

// Only compare explicit identity fields, keeping the two workspace aliases
// separate so one cannot conceal a change to the other. Restricted lists can
// omit all of them. Do not fingerprint tokens or unrelated usage metadata.
func sub2SelectionIdentity(fields map[string]any) any {
	client, member := fields["client_id"], fields["chatgpt_user_id"]
	workspace, alias := fields["chatgpt_account_id"], fields["account_id"]
	if client == nil && member == nil && workspace == nil && alias == nil {
		return nil
	}
	return [4]any{client, member, workspace, alias}
}

// A changed grant can retain the same row ID, email, note and creation time.
// Both manual selection and automatic cleanup use this private fingerprint.
func readSub2Selection(r *Record, account map[string]any) error {
	note, text := account["notes"].(string)
	var foreign any
	switch {
	case bindingPattern.MatchString(note):
		r.Binding = note
	case inventory.ValidProjectMarker(note):
		r.ProjectMarker = note
	case note != "" || !text && account["notes"] != nil:
		r.UnrecognizedNote, foreign = true, account["notes"]
	}
	credentials := sub2SelectionIdentity(mapping(account["credentials"]))
	extra := sub2SelectionIdentity(mapping(account["extra"]))
	if created := account["created_at"]; created != nil || foreign != nil || credentials != nil || extra != nil {
		raw, err := json.Marshal([4]any{created, foreign, credentials, extra})
		if err != nil {
			return ErrIncomplete
		}
		sum := sha256.Sum256(raw)
		r.sub2SelectionDigest = &sum
		clear(raw)
	}
	return nil
}

func optionalInt(value any) *int64 {
	n, ok := value.(json.Number)
	if !ok {
		return nil
	}
	i, err := n.Int64()
	if err != nil {
		return nil
	}
	return &i
}

func (s *subTarget) Prepare(account map[string]any, op string) (Dispatch, error) {
	d, err := dispatchIdentity(account, op)
	if err != nil {
		return Dispatch{}, err
	}
	return s.prepare(account, d)
}

func (s *subTarget) PrepareAccount(account map[string]any, op, projectMarker string) (Dispatch, error) {
	d, err := accountDispatchIdentity(account, op, projectMarker)
	if err != nil {
		return Dispatch{}, err
	}
	return s.prepare(account, d)
}

func (s *subTarget) prepare(account map[string]any, d Dispatch) (Dispatch, error) {
	opts := s.options
	if hasSourceProxy(account) && opts.ProxyID == 0 || hasSourceGroups(account) && len(opts.GroupIDs) == 0 {
		return Dispatch{}, ErrIncompatible
	}
	clean := copyFields(account, "concurrency", "priority", "rate_multiplier", "load_factor", "auto_pause_on_expired", "expires_at")
	clean["name"], clean["platform"], clean["type"] = d.Email, "openai", "oauth"
	clean["credentials"] = copyFields(mapping(account["credentials"]), "access_token", "refresh_token", "id_token", "client_id", "email", "chatgpt_user_id", "chatgpt_account_id", "account_id", "organization_id", "plan_type", "expires_at")
	clean["extra"] = copyFields(mapping(account["extra"]), "openai_oauth_responses_websockets_v2_enabled", "openai_oauth_responses_websockets_v2_mode")
	creds := mapping(clean["credentials"])
	creds["email"], creds["chatgpt_user_id"], creds["chatgpt_account_id"] = d.Email, d.UserID, d.AccountID
	payload, err := sub2api.BuildUploadPayload([]map[string]any{clean}, opts)
	if err != nil {
		return Dispatch{}, ErrIncompatible
	}
	row := payload["accounts"].([]any)[0].(map[string]any)
	body, err := sub2api.BuildScopedCodexImport(row, false)
	if err != nil {
		return Dispatch{}, ErrIncompatible
	}
	body["notes"] = d.Binding
	d.body, err = json.Marshal(body)
	if err != nil {
		return Dispatch{}, ErrIncompatible
	}
	d.Digest = digest(d.body)
	return d, nil
}

func copyFields(src map[string]any, fields ...string) map[string]any {
	dst := make(map[string]any, len(fields))
	for _, k := range fields {
		if v, ok := src[k]; ok {
			dst[k] = v
		}
	}
	return dst
}
func hasSourceProxy(a map[string]any) bool {
	for _, k := range []string{"proxy_key", "proxy_id", "proxy_url", "proxy"} {
		if v := a[k]; v != nil && v != "" && v != json.Number("0") {
			return true
		}
	}
	return false
}
func hasSourceGroups(a map[string]any) bool {
	for _, k := range []string{"group_ids", "groups", "group_id", "group_key"} {
		switch v := a[k].(type) {
		case nil:
		case []any:
			if len(v) > 0 {
				return true
			}
		case []int:
			if len(v) > 0 {
				return true
			}
		default:
			if v != "" && v != json.Number("0") {
				return true
			}
		}
	}
	return false
}

func (s *subTarget) Create(ctx context.Context, d Dispatch) (string, error) {
	if !validateDispatch(d) || d.RemoteID != "" {
		return "", errors.Join(ErrUnsent, ErrIncompatible)
	}
	o, err := s.Observe(ctx)
	if err != nil {
		return "", errors.Join(ErrUnsent, err)
	}
	// Scoped reads expose unique record IDs and the operation note. They
	// cannot detect a grant placed there independently by another client.
	for _, row := range o.Records {
		if row.Binding == d.Binding || row.ProjectMarker == d.Binding {
			return "", errors.Join(ErrUnsent, ErrConflict)
		}
	}
	if CandidateConflict("sub2api", d.Email, d.UserID, d.AccountID, o.Records) != "" {
		return "", errors.Join(ErrUnsent, ErrConflict)
	}
	if err = validateObservation(ctx, o); err != nil {
		return "", err
	}
	return s.CreateManual(ctx, d)
}

// CreateManual sends one operator-selected create-only import. The scoped
// endpoint can confirm storage, but does not establish grant health or dedupe
// against OAuth credentials already present in the remote instance.
func (s *subTarget) CreateManual(ctx context.Context, d Dispatch) (string, error) {
	if !validateDispatch(d) || d.RemoteID != "" {
		return "", errors.Join(ErrUnsent, ErrIncompatible)
	}
	body, status, err := s.request(ctx, http.MethodPost, "/api/v1/admin/accounts/import/codex-session", d.body, true, 1<<20)
	// The single-entry importer validates its input and rate limit before
	// creating the account. A 409 can be an earlier transaction in progress.
	switch status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity, http.StatusTooManyRequests:
		return "", &HTTPError{status, ErrRejected}
	}
	if err != nil {
		return "", err
	}
	env, err := object(body)
	if err != nil || status != http.StatusOK {
		return "", ErrOutcomeUnknown
	}
	action, id, err := sub2api.ParseScopedImportReceipt(env)
	if errors.Is(err, sub2api.ErrMutationRejected) {
		return "", ErrRejected
	}
	if err != nil || action != "created" {
		return "", ErrOutcomeUnknown
	}
	return strconv.FormatInt(id, 10), nil
}

// ValidSub2AccountID accepts the canonical decimal ID used in scoped lists.
func ValidSub2AccountID(id string) bool {
	n, err := strconv.ParseInt(id, 10, 64)
	return err == nil && n > 0 && strconv.FormatInt(n, 10) == id
}

// Sub2DeleteRejected reports a definitive negative delete acknowledgement.
// The journal reader uses the same transport rules as the live adapter.
func Sub2DeleteRejected(status int) bool {
	switch status {
	case http.StatusBadRequest, http.StatusNotFound, http.StatusConflict, http.StatusTooManyRequests:
		return true
	}
	return false
}

// DeleteAccount sends one deletion after the caller has resolved its account
// against a fresh scoped observation, either by explicit selection or policy.
func (s *subTarget) DeleteAccount(ctx context.Context, id string) error {
	if !ValidSub2AccountID(id) {
		return ErrUnsent
	}
	body, status, err := s.request(ctx, http.MethodDelete, "/api/v1/admin/accounts/"+id, nil, true, 1<<20)
	if Sub2DeleteRejected(status) {
		// The scoped service hides missing accounts, out-of-scope accounts
		// and accounts.delete denial behind the same negative acknowledgement.
		return &HTTPError{status, ErrRejected}
	}
	if err != nil {
		return err
	}
	env, err := object(body)
	if err != nil || status != http.StatusOK || !confirmedSub2Deletion(env, id) {
		return &HTTPError{status, ErrOutcomeUnknown}
	}
	return nil
}

func confirmedSub2Deletion(env map[string]any, id string) bool {
	data, scoped := sub2api.ScopedAccountData(env, id)
	// Both response formats can omit the operation status. When present it
	// must confirm completion. The nested status and error_message describe
	// the account before deletion, including an account in the error state.
	if status, present := env["status"]; present {
		switch strings.ToLower(strings.TrimSpace(str(status))) {
		case "success", "succeeded", "ok", "completed", "deleted":
		default:
			return false
		}
	}
	// Never combine an ambiguous result with one positive field to release
	// the original operation.
	for _, fields := range [...]map[string]any{env, data} {
		for _, key := range [...]string{"ok", "success", "deleted"} {
			if value, present := fields[key]; present && value != true {
				return false
			}
		}
		for _, key := range [...]string{"uncertain", "pending", "failed", "rejected"} {
			if value, present := fields[key]; present && value != false {
				return false
			}
		}
		if value := fields["error"]; value != nil && value != "" {
			return false
		}
		if value, present := fields["outcome"]; present && value != "deleted" && value != "completed" {
			return false
		}
	}
	// Full-access keys return an exact, message-only acknowledgement.
	if len(data) == 1 && data["message"] == "Account deleted successfully" {
		return env["code"] == json.Number("0")
	}
	return scoped && sub2AccountStatus(data) != ""
}

// Only the full list response may omit group_ids for an ungrouped account.
func sub2GroupIDs(account map[string]any) ([]int64, error) {
	raw, present := account["group_ids"]
	groups, valid := raw.([]any)
	if !valid && (present || !fullSub2Account(account)) {
		return nil, ErrIncomplete
	}
	ids := make([]int64, 0, len(groups))
	seen := make(map[int64]bool, len(groups))
	for _, group := range groups {
		id, valid := positiveInt(group)
		if !valid || seen[id] {
			return nil, ErrIncomplete
		}
		seen[id] = true
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids, nil
}
