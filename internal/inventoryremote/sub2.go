package inventoryremote

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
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

// The manager supplies the account's label, group membership and scheduling
// settings. It omits the underlying grant, live health and quota measurements.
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
	for _, group := range s.options.GroupIDs {
		selected[int64(group)] = true
	}
	for _, a := range items {
		id, ok := positiveInt(a["id"])
		groups, valid := a["group_ids"].([]any)
		if !ok || a["type"] != "oauth" || !valid {
			return Observation{}, ErrIncomplete
		}
		inScope := len(selected) == 0 && len(groups) == 0
		seen := make(map[int64]bool, len(groups))
		groupIDs := make([]int64, 0, len(groups))
		for _, raw := range groups {
			gid, ok := positiveInt(raw)
			if !ok || seen[gid] {
				return Observation{}, ErrIncomplete
			}
			seen[gid] = true
			groupIDs = append(groupIDs, gid)
			if selected[gid] {
				inScope = true
			}
		}
		account := &AccountSettings{
			Name: logging.RedactLabel(strings.TrimSpace(str(a["name"]))), GroupIDs: groupIDs,
			Priority: optionalInt(a["priority"]), Concurrency: optionalInt(a["concurrency"]), LoadFactor: optionalInt(a["load_factor"]),
		}
		switch status := str(a["status"]); status {
		case "active", "inactive", "disabled", "error", "expired":
			account.Status = status
		}
		if schedulable, ok := a["schedulable"].(bool); ok {
			account.Schedulable = &schedulable
		}
		r := Record{RemoteID: strconv.FormatInt(id, 10), InScope: inScope, Account: account, State: Unknown, Reason: "scoped_grant_redacted", Source: scopedAccountSource, ObservedAt: now}
		r.Short, r.Week = emptyWindows("unknown", scopedAccountSource)
		notes := str(a["notes"])
		if bindingPattern.MatchString(notes) {
			r.Binding = notes
		} else if inventory.ValidProjectMarker(notes) {
			r.ProjectMarker = notes
		}
		if account.Status == "disabled" || account.Status == "inactive" || a["schedulable"] == false {
			r.State, r.Reason = Disabled, "manager_disabled"
		} else if a["status"] == "error" {
			r.Reason = "remote_error_without_current_grant_proof"
		}
		o.Records = append(o.Records, r)
	}
	o.Complete = true
	return o, nil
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
		return "", ErrIncompatible
	}
	o, err := s.Observe(ctx)
	if err != nil {
		return "", errors.Join(ErrUnsent, err)
	}
	if len(o.Records) > 0 {
		return "", errors.Join(ErrUnsent, ErrScopedIdentity)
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
	if status == http.StatusConflict {
		// The scoped importer may report a previous write still in progress.
		return "", ErrOutcomeUnknown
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

func (s *subTarget) Delete(context.Context, Record) error {
	// Scoped reads expose neither the current grant nor terminal evidence.
	return ErrNotOwned
}
