package inventoryremote

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"tosub2-go-port/internal/accountplan"
	"tosub2-go-port/internal/authmaterial"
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

type cpaAdvanceKey struct{}

// WithCPAAdvanceEvidence preserves a digest of a project marker already
// present in the list. It never requests additional file downloads.
func WithCPAAdvanceEvidence(ctx context.Context) context.Context {
	return context.WithValue(ctx, cpaAdvanceKey{}, true)
}

// CPAFileReference is the opaque ID returned when a listing doesn't
// establish ownership of a specific file.
func CPAFileReference(name string) string { return "file-" + hash("cpa-file", name) }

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
	if ctx.Value(cpaAdvanceKey{}) == true {
		for i, row := range rows {
			// Include duplicate notes even on unusable records. Identity
			// and health are checked independently by the clock owner.
			note := str(row.fields["note"])
			if inventory.ValidProjectMarker(note) {
				if o.CPAAdvanceDigests == nil {
					o.CPAAdvanceDigests = make(map[string]string)
				}
				o.CPAAdvanceDigests[o.Records[i].RemoteID] = digest([]byte(note))
			}
		}
	}
	o.Complete = true
	return o, nil
}

func (s *cpaTarget) probe(ctx context.Context, row cpaRow, strategy string) (result Record, err error) {
	f := row.fields
	now := time.Now().UTC()
	ref := CPAFileReference(row.name)
	bound := str(f["note"])
	emailName := authmaterial.IsEmailFilename(row.name)
	if bindingPattern.MatchString(bound) && (row.name == bound+".json" || emailName) {
		ref = row.name
	} else {
		bound = ""
	}
	claims := mapping(f["id_token"])
	r := Record{RemoteID: ref, InScope: true, Email: safeEmail(str(f["email"])), AccountID: safeID(str(claims["chatgpt_account_id"])), Plan: accountplan.Normalize(str(claims["plan_type"])), Source: "cpa_codex_wham", ObservedAt: now, State: Unknown, Reason: "scheduler_state_unconfirmed", Binding: bound}
	projectMarker := str(f["note"])
	if !wantsProjectMarker(ctx, projectMarker) || (!emailName && !cpa.IsLegacyAuthFilename(row.name)) {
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
	if str(f["account_type"]) != "oauth" || row.index == "" || f["use_siwc"] == true || !cpa.CompatibleListingClient(f) {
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
		if err != nil || status != 200 || !cpaFileIdentity(&r, body, first(bound, projectMarker)) ||
			emailName && row.name != authmaterial.EmailFilename(r.Email) {
			r.State, r.Reason = Conflict, "file_identity_unconfirmed"
			r.Binding, r.ProjectMarker = "", ""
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
	allowUpstream := ctx.Value(cpaUpstreamCleanupKey{}) == true && bound != "" && str(f["id"]) != "" &&
		f["source"] == "file" && f["runtime_only"] == false && mapping(f["refresh_error"])["code"] != "refresh_outcome_unknown"
	quotaBlocked := f["quota_blocked"] == true
	if quotaBlocked && !allowUpstream {
		r.State, r.Reason = Limited, "remote_quota_blocked"
		return r, nil
	}
	if quotaBlocked {
		// The manager has independently established zero current capacity.
		// An optional cleanup probe can add dated HTTP evidence, but an
		// inconclusive query cannot erase that scheduling fact.
		defer func() {
			switch result.State {
			case Unknown, Failed, Stale:
				result.State, result.Reason = Limited, "remote_quota_blocked"
			}
		}()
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
	body, hasBody := forward["body"].(string)
	if e != nil || !hasBody || !ok || code < 100 || code > 599 {
		r.State, r.Reason = Failed, "invalid_forward_receipt"
		r.Short, r.Week = emptyWindows("failed", r.Source)
		return r, nil
	}
	received := time.Now().UTC()
	stamp, freshDirect := forwardTime(mapping(forward["header"]), received)
	if !stamp.IsZero() {
		r.ObservedAt = stamp
		r.UpstreamStatus = int(code)
	}
	if !provedTime(stamp, received) {
		r.State, r.Reason = Stale, "forward_observation_stale"
		r.Short, r.Week = emptyWindows("stale", r.Source)
		r.Short.UpdatedAt, r.Week.UpdatedAt = stamp, stamp
		return r, nil
	}
	errorState := cpaUpstreamErrorState(r.UpstreamStatus)
	switch {
	case code == http.StatusOK:
		if quotaBlocked {
			r.State, r.Reason = Limited, "remote_quota_blocked"
			break
		}
		applyWham(&r, []byte(body), stamp)
		if r.State == Normal && (f["status"] != "active" || f["disabled"] != false || f["unavailable"] != false || f["requires_sign_in"] == true) {
			r.State, r.Reason = Unknown, "scheduler_state_unconfirmed"
		}
	case errorState != "":
		r.State, r.Reason = errorState, "upstream_"+strconv.FormatInt(code, 10)
		r.Short, r.Week = emptyWindows("failed", r.Source)
		if code == http.StatusUnauthorized && freshDirect {
			applyCPARefreshProof(&r, f, now)
		}
		if allowUpstream && freshDirect {
			// A 429 alone proves a scheduling block. Only a live, account-wide
			// exhaustion proof can also qualify it for optional cleanup.
			if code == http.StatusTooManyRequests {
				cpaQuotaCleanupProof(&r, []byte(body), f, row.index, received)
				break
			}
			r.CleanupStatus = cpaUpstreamConfirmed
			if r.State != Invalid {
				// The forward uses the runtime auth index, while DELETE uses the
				// filename. Recheck both ends of that mapping before removing it.
				r.CleanupProof, r.ProofAt = hash("cpa-wham-auth", str(f["id"]), row.index), stamp
			}
		}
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
	if err != nil || m["type"] != "codex" || m["note"] != marker || m["use_siwc"] == true || m["siwc"] != nil || !cpa.CompatibleListingClient(m) {
		return false
	}
	creds := copyFields(m, "access_token", "refresh_token", "id_token", "chatgpt_user_id", "chatgpt_account_id", "account_id", "email", "client_id")
	a := map[string]any{"platform": "openai", "type": "oauth", "credentials": creds, "extra": m["extra"]}
	claims, err := cpa.InspectAuthFile(a)
	if err != nil {
		return false
	}
	email, user, workspace, ok := grantIdentity(a, claims)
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
	renewal := mapping(f["refresh_error"])
	code := str(renewal["code"])
	at := instant(ev["occurred_at"])
	if r.Binding == "" || r.Generation == "" || r.UserID == "" || f["source"] != "file" || f["runtime_only"] != false ||
		f["requires_sign_in"] != true || ev["type"] != "renewal_sign_in_required" || str(ev["auth_id"]) == "" || ev["auth_id"] != f["id"] || !provedTime(at, now) {
		return
	}
	if _, ok := cpaGenerationAt(f, at, time.Nanosecond); !ok {
		return
	}
	switch code {
	case "refresh_token_invalidated", "refresh_token_expired", "refresh_token_reused", "token_revoked":
	case "invalid_grant":
		if !confirmedCPAInvalidGrant(renewal) {
			return
		}
	default:
		return
	}
	r.State, r.Reason, r.CleanupProof, r.ProofAt = Invalid, "terminal_renewal_and_current_401", code, at
}

// Runtime IDs survive a file replacement or grant rotation. Require the
// disk timestamp and check every reported adoption or renewal clock. Only
// the comparison uses the evidence's resolution, so a later recheck can
// still detect two generations reported within the same HTTP second.
func cpaGenerationAt(f map[string]any, at time.Time, resolution time.Duration) (clocks [5]time.Time, ok bool) {
	for i, key := range [...]string{"modtime", "created_at", "adopted_at", "last_refresh", "last_renewal_verified_at"} {
		if key != "modtime" && f[key] == nil {
			continue
		}
		clocks[i] = instant(f[key])
		if clocks[i].IsZero() || clocks[i].Truncate(resolution).After(at) {
			return clocks, false
		}
	}
	return clocks, true
}

// CPA derives invalid_grant by substring matching a diagnostic. Require the
// actual refresh endpoint's HTTP status and structured OAuth error to agree.
func confirmedCPAInvalidGrant(renewal map[string]any) bool {
	status, ok := positiveInt(renewal["http_status"])
	if !ok || (status != http.StatusBadRequest && status != http.StatusUnauthorized) {
		return false
	}
	body, ok := strings.CutPrefix(str(renewal["message"]), "token refresh failed with status "+strconv.FormatInt(status, 10)+": ")
	if !ok {
		return false
	}
	reply, err := object([]byte(body))
	return err == nil && (reply["error"] == "invalid_grant" || mapping(reply["error"])["code"] == "invalid_grant")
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
	return s.prepare(account, d)
}

func (s *cpaTarget) PrepareAccount(account map[string]any, op, projectMarker string) (Dispatch, error) {
	d, err := accountDispatchIdentity(account, op, projectMarker)
	if err != nil {
		return Dispatch{}, err
	}
	return s.prepare(account, d)
}

func (s *cpaTarget) prepare(account map[string]any, d Dispatch) (Dispatch, error) {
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
	d.Digest, d.RemoteID = digest(d.body), file.Filename
	return d, nil
}

func (s *cpaTarget) Create(ctx context.Context, d Dispatch) (string, error) {
	if !validateDispatch(d) || d.RemoteID != authmaterial.EmailFilename(d.Email) {
		return "", errors.Join(ErrUnsent, ErrIncompatible)
	}
	if d.Source == DispatchSourceAccount {
		ctx = WithProjectMarkers(ctx, []string{d.Binding})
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
	d.PreviousUploads = nil // Automatic replenishment only creates new resources.
	return s.CreateManual(ctx, d)
}

// CheckManualUpload reads the exact filename. An existing file is replaceable
// only when its stored marker and payload match this item's upload history.
func (s *cpaTarget) CheckManualUpload(ctx context.Context, d Dispatch) error {
	if !validateDispatch(d) || d.RemoteID != authmaterial.EmailFilename(d.Email) {
		return errors.Join(ErrUnsent, ErrIncompatible)
	}
	previous := d.PreviousUploads
	if d.Source == DispatchSourceAccount {
		previous = nil // Account replenishment never overwrites an existing file.
	}
	available, err := s.diskAvailable(ctx, d.RemoteID, previous)
	if err != nil {
		return errors.Join(ErrUnsent, err)
	}
	if !available {
		return ErrCPAFilenameConflict
	}
	return nil
}

func (s *cpaTarget) CreateManual(ctx context.Context, d Dispatch) (string, error) {
	// The destination can change while an upload waits for its quality probe.
	if err := s.CheckManualUpload(ctx, d); err != nil {
		return "", err
	}
	q := url.Values{"name": {d.RemoteID}}.Encode()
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
	allowUpstream := ctx.Value(cpaUpstreamCleanupKey{}) == true
	if !CPACleanupEligible(expected, allowUpstream, time.Now()) || expected.Generation == "" || expected.Email == "" || expected.UserID == "" || expected.AccountID == "" ||
		!bindingPattern.MatchString(expected.Binding) || (expected.RemoteID != expected.Binding+".json" && expected.RemoteID != authmaterial.EmailFilename(expected.Email)) {
		return errors.Join(ErrUnsent, ErrNotOwned)
	}
	o, err := s.Observe(ctx)
	if err != nil {
		return errors.Join(ErrUnsent, err)
	}
	for _, r := range o.Records {
		if r.RemoteID != expected.RemoteID {
			continue
		}
		now := time.Now()
		if !CPACleanupEligible(expected, allowUpstream, now) || !CPACleanupEligible(r, allowUpstream, now) ||
			r.CleanupProof != expected.CleanupProof || r.Binding != expected.Binding || r.UserID != expected.UserID ||
			r.AccountID != expected.AccountID || r.Email != expected.Email || r.Generation != expected.Generation {
			return errors.Join(ErrUnsent, ErrNotOwned)
		}
		if expected.State == Invalid {
			if r.State != Invalid || !r.ProofAt.Equal(expected.ProofAt) {
				return errors.Join(ErrUnsent, ErrNotOwned)
			}
		} else if r.CleanupStatus != cpaUpstreamConfirmed || r.UpstreamStatus != expected.UpstreamStatus {
			return errors.Join(ErrUnsent, ErrNotOwned)
		}
		if expected.UpstreamStatus == http.StatusTooManyRequests {
			// HTTP Date has second resolution. A response from a previous
			// second cannot confirm this selection, even within the TTL.
			if r.ObservedAt.Unix() < expected.ObservedAt.Unix() {
				return errors.Join(ErrUnsent, ErrNotOwned)
			}
			// Publishing the durable intent can cross a quota reset.
			before := ctx
			ctx = WithBeforeSend(before, func() error {
				if err := CheckBeforeSend(before); err != nil {
					return err
				}
				now := time.Now()
				if !CPACleanupEligible(expected, allowUpstream, now) || !CPACleanupEligible(r, allowUpstream, now) {
					return ErrNotOwned
				}
				return nil
			})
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
	return errors.Join(ErrUnsent, ErrNotOwned)
}

// Absent resolves an uncertain deletion by checking the complete live listing
// and the exact file on disk. A missing route, broken page or generic proxy 404
// has no evidentiary value.
func (s *cpaTarget) Absent(ctx context.Context, remoteID string) (bool, error) {
	legacy, hasSuffix := strings.CutSuffix(remoteID, ".json")
	if !authmaterial.IsEmailFilename(remoteID) && !(hasSuffix && bindingPattern.MatchString(legacy)) {
		return false, ErrNotOwned
	}
	listing, err := s.list(ctx)
	if err != nil {
		return false, err
	}
	if listing.names[remoteID] {
		return false, nil
	}
	return s.diskAvailable(ctx, remoteID, nil)
}
func (s *cpaTarget) diskAvailable(ctx context.Context, remoteID string, previous map[string]string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	body, status, err := cpa.ReadAuthFile(ctx, s.client, s.base+credentialsPath+"/download", remoteID, s.header, len(previous) > 0)
	if err != nil {
		return false, ErrIncomplete
	}
	switch status {
	case http.StatusNotFound:
		return true, nil
	case http.StatusOK:
		if len(previous) == 0 {
			return false, nil
		}
		file, err := object(body)
		if err != nil {
			return false, ErrIncomplete
		}
		binding := str(file["note"])
		return matchesCPAUpload(file, remoteID, binding, previous[binding])
	default:
		if err := managementStatus(status); err != nil {
			return false, err
		}
		return false, ErrIncomplete
	}
}

// ConfirmUpload checks the exact JSON sent under this operation's filename.
// Matching only the filename, account or copied note cannot confirm the grant.
func (s *cpaTarget) ConfirmUpload(ctx context.Context, remoteID, binding, expectedDigest string) (bool, error) {
	if !validCPAUploadReference(remoteID, binding) || expectedDigest == "" {
		return false, ErrIncompatible
	}
	path := credentialsPath + "/download?" + url.Values{"name": {remoteID}}.Encode()
	body, status, err := s.request(ctx, http.MethodGet, path, nil, false, 1<<20)
	if err != nil {
		return false, err
	}
	file, err := object(body)
	if status != http.StatusOK || err != nil {
		return false, ErrIncomplete
	}
	return matchesCPAUpload(file, remoteID, binding, expectedDigest)
}

func matchesCPAUpload(file map[string]any, remoteID, binding, expectedDigest string) (bool, error) {
	if expectedDigest == "" || !validCPAUploadReference(remoteID, binding) || file["note"] != binding || (remoteID != binding+".json" && remoteID != authmaterial.EmailFilename(str(file["email"]))) {
		return false, nil
	}
	// Prepare serializes a validated object using the same canonical key
	// ordering. The manager may change whitespace without changing the grant.
	canonical, err := json.Marshal(file)
	return err == nil && digest(canonical) == expectedDigest, err
}

func validCPAUploadReference(remoteID, binding string) bool {
	if bindingPattern.MatchString(binding) {
		return remoteID == binding+".json" || authmaterial.IsEmailFilename(remoteID)
	}
	return inventory.ValidProjectMarker(binding) && authmaterial.IsEmailFilename(remoteID)
}
