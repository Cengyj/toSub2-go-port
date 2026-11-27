package inventoryremote

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"tosub2-go-port/internal/accountplan"
	"tosub2-go-port/internal/cpa"
	"tosub2-go-port/internal/inventory"
)

type cpaTarget struct {
	manager
	options cpa.UploadOptions
}

func NewCPA(cfg cpa.Config) (Adapter, error) {
	base, err := cpa.ValidateBaseURL(cfg.BaseURL)
	if err != nil || strings.TrimSpace(cfg.APIKey) == "" || len(cfg.APIKey) > 4096 || strings.ContainsAny(cfg.APIKey, "\r\n") || cfg.UploadOptions.Validate() != nil {
		return nil, ErrIncompatible
	}
	return &cpaTarget{newManager(base, "Authorization", "Bearer "+cfg.APIKey, cfg.Timeout), cfg.UploadOptions.Clone()}, nil
}

const credentialsPath = "/v8/management/credentials"
const cpaUsagePath = "/v8/management/requests/api-call"

type cpaRow struct {
	name, index string
	fields      map[string]any
}

type cpaListing struct {
	rows  []cpaRow
	names map[string]bool
}

func (s *cpaTarget) list(ctx context.Context) (*cpaListing, error) {
	var rows []cpaRow
	names, indices := map[string]bool{}, map[string]bool{}
	expected := -1
	for page := 1; page <= 1000; page++ {
		b, status, err := s.request(ctx, "GET", credentialsPath+"?page_size=100&page="+strconv.Itoa(page), nil, false, 8<<20)
		if err != nil {
			return nil, err
		}
		m, err := object(b)
		total, ok := m["total"].(json.Number)
		n, e := strconv.Atoi(string(total))
		items, itemsOK := m["files"].([]any)
		if err != nil || status != 200 || !ok || e != nil || n < 0 || n > 100000 || (expected >= 0 && n != expected) ||
			m["page"] != json.Number(strconv.Itoa(page)) || m["page_size"] != json.Number("100") ||
			!itemsOK || len(items) != min(100, n-(page-1)*100) || m["has_more"] != (page*100 < n) || !provedTime(instant(m["observed_at"]), time.Now()) {
			return nil, ErrIncomplete
		}
		expected = n
		for _, item := range items {
			f := mapping(item)
			name, index := str(f["name"]), str(f["auth_index"])
			if name == "" || names[name] || index != "" && indices[index] {
				return nil, ErrIncomplete
			}
			names[name] = true
			if index != "" {
				indices[index] = true
			}
			provider, kind := str(f["provider"]), str(f["type"])
			if kind == "" || provider != "" && provider != kind {
				return nil, ErrIncomplete
			}
			if kind != "codex" || f["account_type"] == "api_key" {
				continue
			}
			rows = append(rows, cpaRow{name: name, index: index, fields: f})
		}
		if n <= page*100 {
			return &cpaListing{rows: rows, names: names}, nil
		}
	}
	return nil, ErrIncomplete
}

func (s *cpaTarget) Observe(ctx context.Context) (Observation, error) {
	listing, err := s.list(ctx)
	if err != nil {
		return Observation{}, err
	}
	rows := listing.rows
	strategy := ""
	for _, row := range rows {
		if row.fields["weight"] == json.Number("0") {
			raw, _, err := s.request(ctx, "GET", "/v0/management/routing/strategy", nil, false, 16<<10)
			if managementUnavailable(err) {
				return Observation{}, err
			}
			m, _ := object(raw)
			strategy = str(m["strategy"])
			break
		}
	}
	now := time.Now().UTC()
	o := Observation{ObservedAt: now, Records: make([]Record, len(rows))}
	// Keep the request fan-out small and stop scheduling immediately on
	// management failure. A manager rejection invalidates the whole observation.
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	work := make(chan int)
	var wg sync.WaitGroup
	var once sync.Once
	var firstErr error
	for range min(4, len(rows)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range work {
				r, e := s.probe(run, rows[i], strategy)
				if e != nil {
					once.Do(func() { firstErr = e; cancel() })
					return
				}
				o.Records[i] = r
			}
		}()
	}
schedule:
	for i := range rows {
		select {
		case <-run.Done():
			break schedule
		case work <- i:
		}
	}
	close(work)
	wg.Wait()
	if firstErr != nil {
		return Observation{}, firstErr
	}
	if ctx.Err() != nil {
		return Observation{}, ctx.Err()
	}
	o.Complete = true
	return o, nil
}

func (s *cpaTarget) probe(ctx context.Context, row cpaRow, strategy string) (Record, error) {
	f := row.fields
	now := time.Now().UTC()
	ref := "file-" + hash("cpa-file", row.name)
	bound := str(f["note"])
	if bindingPattern.MatchString(bound) && row.name == bound+".json" {
		ref = row.name
	} else {
		bound = ""
	}
	claims := mapping(f["id_token"])
	r := Record{RemoteID: ref, InScope: true, Email: safeEmail(str(f["email"])), AccountID: safeID(str(claims["chatgpt_account_id"])), Plan: accountplan.Normalize(str(claims["plan_type"])), Source: "cpa_codex_wham", ObservedAt: now, State: Unknown, Reason: "scheduler_state_unconfirmed", Binding: bound}
	projectMarker := str(f["note"])
	if ctx.Value(projectSourcesKey{}) != true || !inventory.ValidProjectMarker(projectMarker) || !cpa.OwnedAuthFilename(row.name) {
		projectMarker = ""
	} else {
		r.RemoteID, r.ProjectMarker = row.name, projectMarker
	}
	r.Short, r.Week = emptyWindows("missing", r.Source)
	refresh := instant(f["last_refresh"])
	updated := instant(f["updated_at"])
	if !refresh.IsZero() || !updated.IsZero() {
		r.Generation = hash("cpa-runtime", row.index, refresh.Format(time.RFC3339Nano), updated.Format(time.RFC3339Nano))
	}
	if str(f["account_type"]) != "oauth" || row.index == "" || f["use_siwc"] == true {
		r.Reason = "oauth_scope_unconfirmed"
		return r, nil
	}
	if f["status"] == "refreshing" || f["recovery_stage"] == "refreshing" {
		r.Reason = "remote_refresh_in_progress"
		return r, nil
	}
	if bound != "" || projectMarker != "" {
		body, status, err := s.request(ctx, http.MethodGet, credentialsPath+"/download?"+url.Values{"name": {row.name}}.Encode(), nil, false, 1<<20)
		if managementUnavailable(err) {
			return Record{}, err
		}
		if err != nil || status != 200 || !cpaFileIdentity(&r, body, first(bound, projectMarker)) {
			r.State, r.Reason = Conflict, "file_identity_unconfirmed"
			r.Binding = ""
			return r, nil
		}
	}
	if f["disabled"] == true || f["status"] == "disabled" {
		r.State, r.Reason = Disabled, "manager_disabled"
		return r, nil
	}
	if f["weight"] == json.Number("0") {
		switch strategy {
		case "weighted-round-robin":
			r.State, r.Reason = Disabled, "weighted_routing_zero"
			return r, nil
		case "round-robin", "fill-first":
		default:
			r.Reason = "routing_strategy_unconfirmed"
			return r, nil
		}
	}
	if f["quota_blocked"] == true {
		r.State, r.Reason = Limited, "remote_quota_blocked"
		return r, nil
	}
	if row.index == "" || safeID(row.index) == "" || r.AccountID == "" {
		r.Reason = "authorization_binding_unavailable"
		return r, nil
	}
	h := map[string]string{"Authorization": "Bearer $TOKEN$", "Accept": "application/json", "Chatgpt-Account-Id": r.AccountID, "Cache-Control": "no-cache"}
	request, _ := json.Marshal(map[string]any{"auth_index": row.index, "method": "GET", "url": whamUsageURL, "header": h})
	raw, status, err := s.request(ctx, http.MethodPost, cpaUsagePath, request, false, 1<<20)
	if managementUnavailable(err) {
		return Record{}, err
	}
	if err != nil || status != 200 {
		r.State, r.Reason = Failed, "management_forward_failed"
		r.Short, r.Week = emptyWindows("failed", r.Source)
		return r, nil
	}
	forward, e := object(raw)
	code, ok := positiveInt(forward["status_code"])
	if e != nil || !ok || code < 100 || code > 599 {
		r.State, r.Reason = Failed, "invalid_forward_receipt"
		r.Short, r.Week = emptyWindows("failed", r.Source)
		return r, nil
	}
	received := time.Now().UTC()
	stamp, freshDirect := forwardTime(mapping(forward["header"]), received)
	r.UpstreamStatus = int(code)
	if !stamp.IsZero() {
		r.ObservedAt = stamp
	}
	if !provedTime(stamp, received) {
		r.State, r.Reason = Stale, "forward_observation_stale"
		r.Short, r.Week = emptyWindows("stale", r.Source)
		r.Short.UpdatedAt, r.Week.UpdatedAt = stamp, stamp
		return r, nil
	}
	switch code {
	case 200:
		applyWham(&r, []byte(str(forward["body"])), stamp)
		if r.State == Normal && (f["status"] != "active" || f["disabled"] != false || f["unavailable"] != false || f["requires_sign_in"] == true) {
			r.State, r.Reason = Unknown, "scheduler_state_unconfirmed"
		}
	case 401, 403:
		r.State, r.Reason = Rejected, "upstream_"+strconv.FormatInt(code, 10)
		r.Short, r.Week = emptyWindows("failed", r.Source)
		if code == 401 && freshDirect {
			applyCPARefreshProof(&r, f, now)
		}
	case 429:
		r.State, r.Reason = Limited, "upstream_429"
		r.Short, r.Week = emptyWindows("failed", r.Source)
	default:
		r.State, r.Reason = Failed, "upstream_query_failed"
		r.Short, r.Week = emptyWindows("failed", r.Source)
	}
	return r, nil
}

// The forwarded Date and Age refer to the credential's upstream response;
// the outer management Date is the envelope's transport time only.
func forwardTime(fields map[string]any, received time.Time) (time.Time, bool) {
	stamp := received
	var date, age string
	for key, raw := range fields {
		isDate, isAge := strings.EqualFold(key, "Date"), strings.EqualFold(key, "Age")
		if !isDate && !isAge {
			continue
		}
		values, ok := raw.([]any)
		if !ok || len(values) != 1 || str(values[0]) == "" {
			return time.Time{}, false
		}
		if isDate {
			if date != "" {
				return time.Time{}, false
			}
			date = str(values[0])
		} else {
			if age != "" {
				return time.Time{}, false
			}
			age = str(values[0])
		}
	}
	if date == "" {
		// Without an upstream Date the adapter cannot distinguish an old
		// forwarded response from one generated during this inspection.
		return time.Time{}, false
	}
	t, err := http.ParseTime(date)
	if err != nil || t.After(received.Add(30*time.Second)) {
		return time.Time{}, false
	}
	if t.Before(stamp) {
		stamp = t.UTC()
	}
	var seconds int64
	if age != "" {
		n, err := strconv.ParseInt(age, 10, 32)
		if err != nil || n < 0 {
			return time.Time{}, false
		}
		seconds = n
		cachedAt := received.Add(-time.Duration(n) * time.Second)
		if cachedAt.Before(stamp) {
			stamp = cachedAt
		}
	}
	return stamp, date != "" && seconds == 0 && !stamp.Before(received.Add(-time.Minute))
}

func cpaFileIdentity(r *Record, data []byte, marker string) bool {
	m, err := object(data)
	if err != nil || m["type"] != "codex" || m["note"] != marker || m["use_siwc"] == true || m["siwc"] != nil {
		return false
	}
	creds := copyFields(m, "access_token", "refresh_token", "id_token", "chatgpt_user_id", "chatgpt_account_id", "account_id", "email", "client_id")
	a := map[string]any{"platform": "openai", "type": "oauth", "credentials": creds}
	if _, err := cpa.BuildAuthFile(a); err != nil {
		return false
	}
	email, user, workspace, ok := identity(a)
	if !ok || user == "" || (r.Email != "" && email != r.Email) || (r.AccountID != "" && workspace != r.AccountID) {
		return false
	}
	r.Email, r.UserID, r.AccountID = email, user, workspace
	r.QuotaID = quotaID(user, workspace)
	r.Generation = hash("cpa-grant", str(m["access_token"]), str(m["refresh_token"]))
	return true
}
func applyCPARefreshProof(r *Record, f map[string]any, now time.Time) {
	// A refused access token and a separately dated terminal renewal event
	// must both describe the current ordinary Codex grant.
	ev := mapping(f["renewal_event"])
	code := str(mapping(f["refresh_error"])["code"])
	at := instant(ev["occurred_at"])
	if r.Binding == "" || r.Generation == "" || r.UserID == "" || f["source"] != "file" || f["runtime_only"] != false ||
		f["requires_sign_in"] != true || ev["type"] != "renewal_sign_in_required" || str(ev["auth_id"]) == "" || ev["auth_id"] != f["id"] || !provedTime(at, now) {
		return
	}
	// The event is keyed by the stable auth ID. That ID survives a file
	// replacement and grant rotation. The target gets the disk file's
	// modtime via stat, and separately reports its in-memory adoption and
	// renewal clocks. A later or indeterminate generation fences deletion.
	if disk := instant(f["modtime"]); disk.IsZero() || disk.After(at) {
		return
	}
	for _, key := range []string{"created_at", "adopted_at", "last_refresh", "last_renewal_verified_at"} {
		if raw := f[key]; raw != nil {
			when := instant(raw)
			if when.IsZero() || when.After(at) {
				return
			}
		}
	}
	switch code {
	case "refresh_token_invalidated", "refresh_token_expired", "refresh_token_reused", "token_revoked":
		r.State, r.Reason, r.CleanupProof, r.ProofAt = Invalid, "terminal_renewal_and_current_401", code, at
	}
}

func applyWham(r *Record, body []byte, now time.Time) {
	u, err := object(body)
	if err != nil {
		r.State, r.Reason = Failed, "invalid_quota_response"
		r.Short, r.Week = emptyWindows("failed", r.Source)
		return
	}
	for _, key := range []string{"account_id", "chatgpt_account_id"} {
		if v, exists := u[key]; exists && (safeID(str(v)) == "" || str(v) != r.AccountID) {
			r.State, r.Reason = Conflict, "quota_identity_mismatch"
			return
		}
	}
	if email := str(u["email"]); email != "" && r.Email != "" && safeEmail(email) != r.Email {
		r.State, r.Reason = Conflict, "quota_identity_mismatch"
		return
	}
	user := safeID(str(u["user_id"]))
	if user != "" && r.UserID != "" && user != r.UserID {
		r.State, r.Reason = Conflict, "quota_identity_mismatch"
		return
	}
	if user != "" {
		r.UserID = user
	}
	// Both the workspace and individual quota user must be echoed by the
	// usage response before treating this as an independent capacity.
	if str(u["account_id"]) == r.AccountID && user != "" {
		r.QuotaID = quotaID(user, r.AccountID)
	} else {
		r.QuotaID = ""
	}
	if r.Email == "" {
		r.Email = safeEmail(str(u["email"]))
	}
	if plan := accountplan.Normalize(str(u["plan_type"])); plan != "unknown" {
		r.Plan = plan
	}
	rate := mapping(u["rate_limit"])
	if rate == nil {
		r.Reason = "quota_contract_unknown"
		return
	}
	for _, key := range []string{"primary_window", "secondary_window"} {
		window := mapping(rate[key])
		if window == nil {
			continue
		}
		duration, ok := positiveInt(window["limit_window_seconds"])
		if !ok {
			continue
		}
		var reset time.Time
		validReset := true
		if raw, exists := window["reset_at"]; exists {
			sec, ok := positiveInt(raw)
			validReset = ok
			reset = time.Unix(sec, 0).UTC()
		}
		if raw, exists := window["reset_after_seconds"]; exists {
			value, numeric := raw.(json.Number)
			after, err := value.Int64()
			if !numeric || err != nil || after < 0 || after > 31536000 {
				validReset = false
			} else if relative := now.Add(time.Duration(after) * time.Second); reset.IsZero() || relative.Before(reset) {
				reset = relative
			}
		}
		w := boundedWindow(window["used_percent"], now, reset, now, r.Source)
		if !validReset {
			w = Window{Status: "unknown", UpdatedAt: now, Source: r.Source}
		}
		switch duration {
		case 5 * 3600:
			if r.Short.Status != "missing" {
				r.Short.Status = "unknown"
			} else {
				r.Short = w
			}
		case 7 * 86400:
			if r.Week.Status != "missing" {
				r.Week.Status = "unknown"
			} else {
				r.Week = w
			}
		}
	}
	if rate["allowed"] == false || rate["limit_reached"] == true || (r.Short.Status == "known" && r.Short.RemainingBP == 0) || (r.Week.Status == "known" && r.Week.RemainingBP == 0) {
		r.State, r.Reason = Limited, "upstream_quota_exhausted"
		return
	}
	if rate["allowed"] == true || rate["limit_reached"] == false || r.Short.Status == "known" || r.Week.Status == "known" {
		r.State, r.Reason = Normal, "current_upstream_authorized"
		return
	}
	r.State, r.Reason = Unknown, "unknown_quota_contract"
}

func (s *cpaTarget) Prepare(account map[string]any, op string) (Dispatch, error) {
	d, err := dispatchIdentity(account, op)
	if err != nil {
		return Dispatch{}, err
	}
	file, err := cpa.BuildAuthFile(account)
	if err != nil {
		return Dispatch{}, ErrIncompatible
	}
	body, err := object(file.Data)
	if err != nil {
		return Dispatch{}, ErrIncompatible
	}
	body["priority"], body["weight"], body["note"] = s.options.Priority, s.options.EffectiveWeight(), d.Binding
	// Preserve explicit identity when raw native tokens do not contain JWT metadata.
	body["client_id"], body["chatgpt_user_id"] = str(mapping(account["credentials"])["client_id"]), d.UserID
	d.body, err = json.Marshal(body)
	if err != nil {
		return Dispatch{}, ErrIncompatible
	}
	d.Digest, d.RemoteID = digest(d.body), d.Binding+".json"
	return d, nil
}

func (s *cpaTarget) Create(ctx context.Context, d Dispatch) (string, error) {
	if !validateDispatch(d) || d.RemoteID != d.Binding+".json" {
		return "", errors.Join(ErrUnsent, ErrIncompatible)
	}
	o, err := s.Observe(ctx)
	if err != nil {
		return "", errors.Join(ErrUnsent, err)
	}
	if err = checkCollision(o.Records, d); err != nil {
		return "", errors.Join(ErrUnsent, err)
	}
	if err = validateObservation(ctx, o); err != nil {
		return "", err
	}
	return s.CreateManual(ctx, d)
}

// A new manual operation has its own filename. Only a collision at that exact
// file could replace an existing grant, so no pool or usage query is required.
func (s *cpaTarget) CreateManual(ctx context.Context, d Dispatch) (string, error) {
	if !validateDispatch(d) || d.RemoteID != d.Binding+".json" {
		return "", errors.Join(ErrUnsent, ErrIncompatible)
	}
	q := url.Values{"name": {d.RemoteID}}.Encode()
	absent, readErr := s.diskAbsent(ctx, d.RemoteID)
	if readErr != nil {
		return "", errors.Join(ErrUnsent, readErr)
	}
	if !absent {
		return "", errors.Join(ErrUnsent, ErrConflict)
	}
	b, status, err := s.request(ctx, http.MethodPost, credentialsPath+"?"+q, d.body, true, 64<<10)
	if err != nil {
		return "", err
	}
	m, err := object(b)
	if err != nil || status != 200 || len(m) != 1 || m["status"] != "ok" {
		return "", ErrOutcomeUnknown
	}
	return d.RemoteID, nil
}

func (s *cpaTarget) Delete(ctx context.Context, expected Record) error {
	if !expected.InScope || expected.State != Invalid || expected.CleanupProof == "" || expected.Generation == "" || expected.UserID == "" || expected.AccountID == "" || !bindingPattern.MatchString(expected.Binding) || expected.RemoteID != expected.Binding+".json" || path.Base(expected.RemoteID) != expected.RemoteID {
		return ErrNotOwned
	}
	o, err := s.Observe(ctx)
	if err != nil {
		return errors.Join(ErrUnsent, err)
	}
	for _, r := range o.Records {
		if r.RemoteID != expected.RemoteID {
			continue
		}
		if r.State != Invalid || r.Binding != expected.Binding || r.UserID != expected.UserID || r.AccountID != expected.AccountID || r.Email != expected.Email || r.Generation != expected.Generation || r.CleanupProof != expected.CleanupProof || !r.ProofAt.Equal(expected.ProofAt) {
			return ErrNotOwned
		}
		b, status, err := s.request(ctx, http.MethodDelete, credentialsPath+"?"+url.Values{"name": {r.RemoteID}}.Encode(), nil, true, 64<<10)
		if status == http.StatusNotFound {
			// A generic 404 can come from a proxy or a concurrent removal.
			// Only Absent can confirm that this exact file disappeared.
			return ErrOutcomeUnknown
		}
		if err != nil {
			return err
		}
		m, err := object(b)
		if err != nil || status != 200 || len(m) != 1 || m["status"] != "ok" {
			return ErrOutcomeUnknown
		}
		return nil
	}
	return ErrNotOwned
}

// Absent resolves an uncertain deletion by checking the complete live listing
// and the exact file on disk. A missing route, broken page or generic proxy 404
// has no evidentiary value.
func (s *cpaTarget) Absent(ctx context.Context, remoteID string) (bool, error) {
	if !strings.HasSuffix(remoteID, ".json") || !bindingPattern.MatchString(strings.TrimSuffix(remoteID, ".json")) {
		return false, ErrNotOwned
	}
	listing, err := s.list(ctx)
	if err != nil {
		return false, err
	}
	if listing.names[remoteID] {
		return false, nil
	}
	return s.diskAbsent(ctx, remoteID)
}
func (s *cpaTarget) diskAbsent(ctx context.Context, remoteID string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+credentialsPath+"/download?"+url.Values{"name": {remoteID}}.Encode(), nil)
	if err != nil {
		return false, ErrIncomplete
	}
	req.Header = s.header.Clone()
	resp, err := s.client.Do(req)
	if err != nil {
		return false, ErrIncomplete
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return false, nil
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusLocked:
		return false, managementStatus(resp.StatusCode)
	case http.StatusNotFound:
		// The regular transport deliberately ignores all error bodies. For this
		// single read, distinguish the documented business result from a proxy
		// 404 without reading an existing grant's successful response body.
		b, err := io.ReadAll(io.LimitReader(resp.Body, 1025))
		if err != nil || len(b) > 1024 {
			return false, ErrIncomplete
		}
		m, decodeErr := object(b)
		if decodeErr == nil && len(m) == 1 && m["error"] == "file not found" {
			return true, nil
		}
	}
	return false, ErrIncomplete
}
