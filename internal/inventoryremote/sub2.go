package inventoryremote

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"time"

	"tosub2-go-port/internal/accountplan"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/sub2api"
)

type subTarget struct {
	scopedKey bool
	manager
	reader  *sub2api.Client
	options sub2api.UploadOptions
}

func NewSub2API(cfg sub2api.Config, options sub2api.UploadOptions) (Adapter, error) {
	base, err := sub2api.ValidateBaseURL(cfg.BaseURL)
	if err != nil || strings.TrimSpace(cfg.APIKey) == "" || len(cfg.APIKey) > 512 || strings.ContainsAny(cfg.APIKey, "\r\n") || options.Validate() != nil {
		return nil, ErrIncompatible
	}
	return &subTarget{manager: newManager(base, "x-api-key", cfg.APIKey, cfg.Timeout), reader: sub2api.New(cfg), options: options, scopedKey: strings.HasPrefix(cfg.APIKey, "adm_sc_")}, nil
}

func (s *subTarget) Observe(ctx context.Context, groupID int64) (Observation, error) {
	// Scoped admin keys can return a silently filtered total. The reviewed
	// endpoints offer no attestation of coverage across all accounts.
	if s.scopedKey {
		return Observation{}, ErrScopeUnconfirmed
	}
	if groupID < 0 {
		return Observation{}, ErrGroupUnsupported
	}
	items, err := s.reader.InventoryAccountList(ctx)
	if err != nil {
		return Observation{}, subReadError(err)
	}
	now := time.Now().UTC()
	obs := Observation{ObservedAt: now, Records: make([]Record, 0, len(items))}
	var runtimeIndices []int
	hasRuntimeControls := false
	for _, a := range items {
		if ctx.Err() != nil {
			return Observation{}, ctx.Err()
		}
		platform, kind := str(a["platform"]), str(a["type"])
		if _, ok := positiveInt(a["id"]); !ok || platform == "" || kind == "" {
			return Observation{}, ErrIncomplete
		}
		// The full 2.24.1 DTO exposes this field. Its admission controls
		// apply to the instance, including any rows returned without it.
		if _, present := a["group_rate_multiplier"]; present {
			hasRuntimeControls = true
		}
		if platform != "openai" || kind != "oauth" {
			continue
		}
		// A shadow's main authorization/quota comes from its parent. Its
		// separately metered model dimension cannot be summed as a second grant.
		if parent := a["parent_account_id"]; parent != nil {
			if _, ok := positiveInt(parent); !ok {
				return Observation{}, ErrIncomplete
			}
			continue
		}
		creds, extra := mapping(a["credentials"]), mapping(a["extra"])
		client := subOAuthClient(creds, extra)
		if extra["openai_excel_bps"] == true || creds["openai_excel_bps"] == true || (client != "" && client != protocol.DefaultCodexClientID && protocol.ValidateOAuthExportIdentity(creds, extra, "") == nil) {
			continue
		}
		inScope, err := inSubGroup(a, groupID)
		if err != nil {
			return Observation{}, err
		}
		r := subRecord(a, now)
		r.InScope = inScope
		if extra["openai_connections_managed"] == true {
			r.State, r.Reason, r.QuotaID = Unknown, "managed_connections_unconfirmed", ""
			r.Short, r.Week = emptyWindows("unknown", "sub2_managed_connections")
		}
		if client == "" {
			r.State, r.Reason = Unknown, "oauth_client_unconfirmed"
			r.QuotaID = ""
		}
		if r.State == Normal && inScope {
			runtimeIndices = append(runtimeIndices, len(obs.Records))
		}
		obs.Records = append(obs.Records, r)
	}
	if hasRuntimeControls {
		if err := s.checkRuntimePauses(ctx, obs.Records, runtimeIndices); err != nil {
			return Observation{}, err
		}
	}
	obs.Complete = true
	return obs, nil
}

func subOAuthClient(creds, extra map[string]any) string {
	if declared := first(str(creds["client_id"]), str(extra["client_id"])); declared != "" {
		return declared
	}
	// Some legacy and third-party exports carry the application solely in
	// their grant. The common identity check rejects contradictory claims.
	access, _ := protocol.DecodeJWTClaims(str(creds["access_token"]))
	id, _ := protocol.DecodeJWTClaims(str(creds["id_token"]))
	client := first(str(access["client_id"]), str(access["azp"]), str(id["client_id"]), str(id["azp"]), str(id["aud"]))
	if client == "" {
		if audiences, ok := id["aud"].([]any); ok && len(audiences) == 1 {
			client = str(audiences[0])
		}
	}
	return client
}

func inSubGroup(a map[string]any, wanted int64) (bool, error) {
	if wanted == 0 {
		return true, nil
	}
	// The full DTO can expose the same membership as IDs, group objects
	// and account-group relations. Validate every supplied representation.
	var membership map[int64]bool
	for _, key := range []string{"group_ids", "groups", "account_groups"} {
		value, exists := a[key]
		if !exists {
			continue
		}
		list, ok := value.([]any)
		if !ok {
			return false, ErrIncomplete
		}
		current := make(map[int64]bool, len(list))
		for _, item := range list {
			switch key {
			case "groups":
				item = mapping(item)["id"]
			case "account_groups":
				group := mapping(item)
				if group["account_id"] != a["id"] {
					return false, ErrIncomplete
				}
				item = group["group_id"]
			}
			id, ok := positiveInt(item)
			if !ok || current[id] {
				return false, ErrIncomplete
			}
			current[id] = true
		}
		if membership != nil && !maps.Equal(current, membership) {
			return false, ErrIncomplete
		}
		membership = current
	}
	// The full Account DTO omits empty slices (omitempty).
	if membership == nil && (mapping(a["credentials"]) == nil || a["status"] == nil) {
		return false, ErrIncomplete
	}
	return membership[wanted], nil
}

func subRecord(a map[string]any, now time.Time) Record {
	id, _ := positiveInt(a["id"])
	r := Record{RemoteID: strconv.FormatInt(id, 10), Source: "sub2_account", ObservedAt: now, Plan: accountplan.FromAccount(a)}
	extra := mapping(a["extra"])
	if marker := str(extra[sub2api.ProjectMarkerField]); inventory.ValidProjectMarker(marker) {
		r.ProjectMarker = marker
	}
	if b := str(a["notes"]); bindingPattern.MatchString(b) {
		r.Binding = b
	}
	email, user, workspace, identityOK := identity(a)
	r.Email, r.UserID, r.AccountID = email, user, workspace
	r.QuotaID = quotaID(user, workspace)
	r.Short = subWindow(extra, "5h", 300, now)
	r.Week = subWindow(extra, "7d", 10080, now)
	lastUse := instant(a["last_used_at"])
	// Both audited refresh services persist the new grant's millisecond clock.
	// A cache field or a last-used event from before that grant cannot establish
	// its health. Likewise, imported observations can predate the target row.
	grantStart := instant(a["created_at"])
	credentials := mapping(a["credentials"])
	versionInvalid := false
	if v := credentials["_token_version"]; v != nil {
		ms, ok := positiveInt(v)
		version := time.UnixMilli(ms).UTC()
		versionInvalid = !ok || version.After(now.Add(30*time.Second))
		if version.After(grantStart) {
			grantStart = version
		}
	}
	if !grantStart.IsZero() {
		for _, w := range []*Window{&r.Short, &r.Week} {
			if w.Status == "known" && w.UpdatedAt.Before(grantStart) {
				w.Status = "stale"
				w.ValidUntil = grantStart
			}
		}
	}
	generation := first(str(credentials["refresh_token"]), str(credentials["access_token"]))
	if generation != "" {
		r.Generation = hash("sub2-grant", generation)
	} else if !versionInvalid && credentials["_token_version"] != nil {
		r.Generation = hash("sub2-grant-version", r.RemoteID, grantStart.Format(time.RFC3339Nano))
	} else if updated := instant(a["updated_at"]); !updated.IsZero() {
		r.Generation = hash("sub2-row", r.RemoteID, updated.String())
	}
	switch {
	case !identityOK:
		r.State, r.Reason = Conflict, "identity_unconfirmed"
		r.QuotaID = ""
	case versionInvalid:
		r.State, r.Reason = Unknown, "remote_grant_version_unconfirmed"
		r.Short, r.Week = emptyWindows("unknown", "sub2_codex_field_versions")
	case invalidSubSchedule(a):
		r.State, r.Reason = Unknown, "invalid_scheduler_fields"
	case str(a["status"]) == "inactive" || a["schedulable"] == false || a["performance_paused"] == true:
		r.State, r.Reason = Disabled, "manager_disabled"
	case str(a["status"]) == "error":
		r.State, r.Reason = Unknown, "remote_error_without_current_grant_proof"
	case str(a["status"]) != "active" || a["schedulable"] != true:
		r.State, r.Reason = Unknown, "scheduler_state_unconfirmed"
	case future(a["rate_limit_reset_at"], now) || future(a["overload_until"], now):
		r.State, r.Reason = Limited, "remote_cooldown"
	case future(a["temp_unschedulable_until"], now):
		r.State, r.Reason = subCooldownState(a, now)
	case a["auto_pause_on_expired"] == true && unixExpired(a["expires_at"], now):
		r.State, r.Reason = Disabled, "expired_schedule"
	case str(credentials["access_token"]) == "" && mapping(a["credentials_status"])["has_access_token"] != true:
		r.State, r.Reason = Unknown, "target_access_token_unconfirmed"
	case r.Short.Status == "known" && r.Short.RemainingBP == 0 || r.Week.Status == "known" && r.Week.RemainingBP == 0:
		r.State, r.Reason = Limited, "remote_quota_exhausted"
	case r.Short.Status == "known" || r.Week.Status == "known" || (provedTime(lastUse, now) && !lastUse.Before(grantStart)):
		r.State, r.Reason = Normal, "schedulable_and_recent_usage"
		// Local polling may encounter health evidence near the end of its
		// lifetime. Preserve that evidence's clock instead of restamping it.
		var healthAt time.Time
		if provedTime(lastUse, now) && !lastUse.Before(grantStart) {
			healthAt = lastUse
		}
		for _, w := range []Window{r.Short, r.Week} {
			if w.Status == "known" && w.UpdatedAt.After(healthAt) {
				healthAt = w.UpdatedAt
			}
		}
		if healthAt.Before(now) {
			r.ObservedAt = healthAt
		}
	case !lastUse.IsZero() || r.Short.Status == "stale" || r.Week.Status == "stale":
		r.State, r.Reason = Stale, "health_observation_stale"
	default:
		r.State, r.Reason = Unknown, "awaiting_remote_usage"
	}
	return r
}
func invalidSubSchedule(a map[string]any) bool {
	for _, key := range []string{"overload_until", "rate_limit_reset_at", "temp_unschedulable_until"} {
		if v := a[key]; v != nil && instant(v).IsZero() {
			return true
		}
	}
	for _, key := range []string{"schedulable", "performance_paused", "auto_pause_on_expired"} {
		if v := a[key]; v != nil {
			if _, ok := v.(bool); !ok {
				return true
			}
		}
	}
	if v := a["expires_at"]; a["auto_pause_on_expired"] == true && v != nil {
		if _, ok := positiveInt(v); !ok {
			return true
		}
	}
	return false
}

func subCooldownState(a map[string]any, now time.Time) (string, string) {
	reason := str(a["temp_unschedulable_reason"])
	// Both audited services record these fixed prefixes in the upstream-401
	// branch. Keep only the local reason enum, never the appended remote text.
	if reason == "Authentication failed (401): invalid or expired credentials" || strings.HasPrefix(reason, "OAuth 401: ") {
		return Rejected, "recorded_upstream_401"
	}
	if len(reason) <= 8192 && strings.HasPrefix(reason, "{") {
		f, err := object([]byte(reason))
		status, hasCode := positiveInt(f["status_code"])
		occurred, hasStart := positiveInt(f["triggered_at_unix"])
		until, hasEnd := positiveInt(f["until_unix"])
		if err == nil && hasCode && hasStart && hasEnd && f["scope"] == "account" && until == instant(a["temp_unschedulable_until"]).Unix() && provedTime(time.Unix(occurred, 0), now) {
			switch status {
			case 401, 403:
				return Rejected, "recorded_upstream_" + strconv.FormatInt(status, 10)
			case 429:
				return Limited, "recorded_upstream_429"
			}
		}
	}
	return Disabled, "temporarily_unschedulable"
}

func future(value any, now time.Time) bool { return instant(value).After(now) }
func unixExpired(value any, now time.Time) bool {
	i, ok := positiveInt(value)
	return ok && !time.Unix(i, 0).After(now)
}
func subWindow(extra map[string]any, label string, minutes int64, now time.Time) Window {
	key := "codex_" + label + "_used_percent"
	versions := mapping(extra["codex_usage_field_versions"])
	updated := versionTime(versions[key])
	resetKey := "codex_" + label + "_reset_at"
	var reset time.Time
	if updated.Equal(versionTime(versions[resetKey])) {
		reset = instant(extra[resetKey])
	}
	w := boundedWindow(extra[key], updated, reset, now, "sub2_codex_field_versions")
	if w.Status == "known" || w.Status == "stale" {
		// The target's Normalize may guess by relative length or field order
		// alone. Its canonical key cannot prove a 5h or a 7d duration.
		durationKey := "codex_" + label + "_window_minutes"
		duration, ok := positiveInt(extra[durationKey])
		if !ok || duration != minutes || !updated.Equal(versionTime(versions[durationKey])) {
			return Window{Status: "unknown", Source: w.Source, UpdatedAt: updated}
		}
		if raw, hasReset := extra[resetKey]; hasReset && updated.Equal(versionTime(versions[resetKey])) && instant(raw).IsZero() {
			return Window{Status: "unknown", Source: w.Source, UpdatedAt: updated}
		}
	}
	return w
}

// Only scheduling settings and provider fields whose behavior was checked for
// these versions enter the target payload. The complete source stays protected
// in the inventory. No source telemetry, headers, endpoints or proxy addresses
// become target configuration. Target IDs always come from saved target options.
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
	creds := copyFields(mapping(account["credentials"]), "access_token", "refresh_token", "id_token", "client_id", "email", "chatgpt_user_id", "chatgpt_account_id", "account_id", "organization_id", "plan_type", "expires_at", "subscription_expires_at")
	extra := copyFields(mapping(account["extra"]), "email", "chatgpt_user_id", "chatgpt_account_id", "account_id", "client_id", "plan_type", "openai_long_context_billing_enabled", "openai_oauth_responses_websockets_v2_enabled", "openai_oauth_responses_websockets_v2_mode", "privacy_mode")
	// Credentials may have been supplied via a raw CPA document.
	creds["email"], creds["chatgpt_user_id"], creds["chatgpt_account_id"] = d.Email, d.UserID, d.AccountID
	clean := copyFields(account, "concurrency", "priority", "rate_multiplier", "group_rate_multiplier", "load_factor", "auto_pause_on_expired", "expires_at")
	clean["name"], clean["platform"], clean["type"] = d.Email, "openai", "oauth"
	clean["credentials"], clean["extra"] = creds, extra
	payload, err := sub2api.BuildUploadPayload([]map[string]any{clean}, opts)
	if err != nil {
		return Dispatch{}, ErrIncompatible
	}
	rows := payload["accounts"].([]any)
	row := rows[0].(map[string]any)
	delete(row, "status")
	delete(row, "schedulable")
	row["notes"] = d.Binding
	row["upstream_billing_probe_enabled"] = false
	d.body, err = json.Marshal(row)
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
	if err = checkCollision(o.Records, d); err != nil {
		return "", err
	}
	if err = validateObservation(ctx, o); err != nil {
		return "", err
	}
	body, status, err := s.request(ctx, http.MethodPost, "/api/v1/admin/accounts", d.body, true, 1<<20)
	if err != nil {
		return "", err
	}
	e, err := object(body)
	if err != nil || status != 200 || e["code"] != json.Number("0") {
		return "", ErrOutcomeUnknown
	}
	item := mapping(e["data"])
	id, ok := positiveInt(item["id"])
	if !ok || str(item["notes"]) != d.Binding || str(item["platform"]) != "openai" || str(item["type"]) != "oauth" {
		return "", ErrOutcomeUnknown
	}
	email, user, workspace, match := identity(item)
	if !match || email != d.Email || user != d.UserID || workspace != d.AccountID {
		return "", ErrOutcomeUnknown
	}
	if d.groupID > 0 {
		in, err := inSubGroup(item, d.groupID)
		if err != nil || !in {
			return "", ErrOutcomeUnknown
		}
	}
	return strconv.FormatInt(id, 10), nil
}

func (s *subTarget) Delete(context.Context, Record) error {
	// Neither reviewed Sub2API version exposes structured terminal failure
	// evidence bound to a current grant. status=error and free-text diagnostics
	// can also refer to a previous grant, an HTTP error or a transient outage.
	return ErrNotOwned
}
