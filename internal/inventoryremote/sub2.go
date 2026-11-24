package inventoryremote

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/sub2api"
)

const scopedAccountSource = "sub2_scoped_account"
const scopedAvailabilityPath = "/api/v1/admin/ops/account-availability?platform=openai"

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

// The scoped DTO redacts grant identity, window measurements and generations.
// Names, notes, scheduler flags and operational error messages cannot prove them.
func (s *subTarget) Observe(ctx context.Context, groupID int64) (Observation, error) {
	if groupID < 0 {
		return Observation{}, ErrGroupUnsupported
	}
	items, err := s.reader.InventoryAccountList(ctx)
	if err != nil {
		return Observation{}, subReadError(err)
	}
	now := time.Now().UTC()
	o := Observation{ObservedAt: now, IdentitiesRedacted: true, Records: make([]Record, 0, len(items))}
	types := make(map[string]string, len(items))
	groupOAuthIDs := make(map[string]struct{})
	for _, a := range items {
		id, ok := positiveInt(a["id"])
		key := strconv.FormatInt(id, 10)
		kind := str(a["type"])
		groups, valid := a["group_ids"].([]any)
		if !ok || types[key] != "" || str(a["platform"]) != "openai" || kind == "" || !valid {
			return Observation{}, ErrIncomplete
		}
		types[key] = kind
		inScope := groupID == 0
		seen := make(map[int64]bool, len(groups))
		for _, raw := range groups {
			gid, ok := positiveInt(raw)
			if !ok || seen[gid] {
				return Observation{}, ErrIncomplete
			}
			seen[gid] = true
			if gid == groupID {
				inScope = true
			}
		}
		if kind != "oauth" {
			continue
		}
		if groupID > 0 && inScope {
			groupOAuthIDs[key] = struct{}{}
		}
		r := Record{RemoteID: key, InScope: inScope, State: Unknown, Reason: "scoped_grant_redacted", Source: scopedAccountSource, ObservedAt: now}
		r.Short, r.Week = emptyWindows("unknown", scopedAccountSource)
		notes := str(a["notes"])
		if bindingPattern.MatchString(notes) {
			r.Binding = notes
		} else if inventory.ValidProjectMarker(notes) {
			r.ProjectMarker = notes
		}
		if a["status"] == "inactive" || a["schedulable"] == false {
			r.State, r.Reason = Disabled, "manager_disabled"
		} else if a["status"] == "error" {
			r.Reason = "remote_error_without_current_grant_proof"
		}
		o.Records = append(o.Records, r)
	}

	// accounts.read silently filters both total and group memberships. ops.read
	// independently enumerates OpenAI IDs across the instance. A second global
	// query for a selected group detects memberships hidden on shared accounts.
	all, err := s.availability(ctx, 0)
	if err != nil {
		return o, err
	}
	o.ScopeMismatch = compareSub2Scope(0, types, all)
	if groupID == 0 && o.ScopeMismatch != nil {
		return o, ErrScopeUnconfirmed
	}
	if groupID > 0 {
		group, err := s.availability(ctx, groupID)
		if err != nil {
			return o, err
		}
		// Exclude only IDs whose non-OAuth type was confirmed in both
		// instance-wide reads. Unclassified IDs may be hidden OAuth accounts.
		for key := range group {
			if kind := types[key]; kind != "" && kind != "oauth" && all[key] != nil {
				delete(group, key)
			}
		}
		if mismatch := compareSub2Scope(groupID, groupOAuthIDs, group); mismatch != nil {
			o.ScopeMismatch = mismatch
			return o, ErrScopeUnconfirmed
		}
	}
	for i := range o.Records {
		r := &o.Records[i]
		ops := mapping(all[r.RemoteID])
		if r.State == Unknown && (ops["is_rate_limited"] == true || ops["is_overloaded"] == true) {
			r.State, r.Reason = Limited, "remote_cooldown"
		}
	}
	o.Complete = true
	return o, nil
}

func compareSub2Scope[T any](groupID int64, visible map[string]T, realtime map[string]any) *ScopeMismatch {
	matched := 0
	for key := range visible {
		if _, ok := realtime[key]; ok {
			matched++
		}
	}
	if matched == len(visible) && matched == len(realtime) {
		return nil
	}
	return &ScopeMismatch{
		GroupID: groupID, Visible: len(visible), Realtime: len(realtime),
		RealtimeOnly: len(realtime) - matched, VisibleOnly: len(visible) - matched,
	}
}

func (s *subTarget) availability(ctx context.Context, groupID int64) (map[string]any, error) {
	path := scopedAvailabilityPath
	if groupID > 0 {
		path += "&group_id=" + strconv.FormatInt(groupID, 10)
	}
	body, status, err := s.request(ctx, http.MethodGet, path, nil, false, 32<<20)
	if status == http.StatusForbidden {
		return nil, ErrScopedOpsRequired
	}
	if err != nil {
		return nil, err
	}
	env, err := object(body)
	data := mapping(env["data"])
	accounts := mapping(data["account"])
	if err != nil || status != http.StatusOK || env["code"] != json.Number("0") {
		return nil, ErrIncomplete
	}
	if data["enabled"] == false {
		return nil, ErrScopedOpsRequired
	}
	if data["enabled"] != true || accounts == nil || !provedTime(instant(data["timestamp"]), time.Now()) {
		return nil, ErrIncomplete
	}
	platform := mapping(data["platform"])
	total := int64(0)
	if info, exists := platform["openai"]; exists {
		row := mapping(info)
		count, valid := positiveInt(row["total_accounts"])
		if !valid || row["platform"] != "openai" {
			return nil, ErrIncomplete
		}
		total = count
	}
	if platform == nil || len(platform) > 1 || total == 0 && len(platform) != 0 || int64(len(accounts)) != total {
		return nil, ErrIncomplete
	}
	for key, value := range accounts {
		row := mapping(value)
		id, ok := positiveInt(row["account_id"])
		if !ok || strconv.FormatInt(id, 10) != key || row["platform"] != "openai" {
			return nil, ErrIncomplete
		}
	}
	return accounts, nil
}

func (s *subTarget) Prepare(account map[string]any, op string, groupID int64) (Dispatch, error) {
	d, err := dispatchIdentity(account, op, groupID)
	if err != nil {
		return Dispatch{}, err
	}
	opts := s.options
	if groupID > 0 {
		opts.GroupIDs = []int{int(groupID)}
	}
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
	o, err := s.Observe(ctx, d.groupID)
	if err != nil {
		return "", errors.Join(ErrUnsent, err)
	}
	if o.ScopeMismatch != nil {
		return "", errors.Join(ErrUnsent, ErrScopedDispatchScope)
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
