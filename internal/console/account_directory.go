package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
)

// Directory keys are presentation identities only. The colon cannot occur in
// a valid Job ID, and no directory row is inserted into the job scheduler.
// Existing commands keep using their original typed payload's raw identifier.
type directoryEntry struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Account    any    `json:"account,omitempty"`
	Credential any    `json:"credential,omitempty"`
}

func directoryReadOnlyQuery(r *http.Request) bool {
	return r.Method == http.MethodPost && r.URL.Path == "/api/account-directory/query"
}

type directorySource struct {
	Available *bool `json:"available"`
	Included  bool  `json:"included"`
}

type directoryCounts struct {
	Accounts    *int `json:"accounts"`
	Credentials *int `json:"credentials"`
	Total       int  `json:"total"`
}

type directoryQuery struct {
	Type     string   `json:"type"`
	Page     int      `json:"page"`
	PageSize int      `json:"pageSize"`
	Emails   []string `json:"emails"`
	Search   string   `json:"q"`
	Source   string   `json:"source"`
	State    string   `json:"state"`
	BatchID  string   `json:"batchId"`
}

func (q *directoryQuery) UnmarshalJSON(data []byte) error {
	type plain directoryQuery
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode((*plain)(q)); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for _, value := range fields {
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return errors.New("directory query fields cannot be null")
		}
	}
	return nil
}

func (q *directoryQuery) normalize() error {
	if q.Type == "" {
		q.Type = "all"
	}
	if q.Type != "all" && q.Type != "accounts" && q.Type != "credentials" || q.Page < 0 || q.Page > 1000000 || q.PageSize < 0 || q.PageSize > 100 {
		return errors.New("目录类型或分页参数无效")
	}
	if q.Page == 0 {
		q.Page = 1
	}
	if q.PageSize == 0 {
		q.PageSize = 20
	}
	if len(q.Emails) > 500 || len(q.Search) > 1024 || len(q.Source) > 64 || len(q.State) > 64 || len(q.BatchID) > 128 {
		return errors.New("目录筛选条件过多或过长")
	}
	for _, email := range q.Emails {
		if !isEmail(strings.TrimSpace(email)) {
			return errors.New("目录邮箱筛选格式无效")
		}
	}
	q.Emails = normalizeQueryEmails(q.Emails)
	q.Search = strings.TrimSpace(q.Search)
	if q.Type != "credentials" && (q.Source != "" || q.State != "" || q.BatchID != "") {
		return errors.New("凭证来源、状态和批次筛选需要选择凭证类型")
	}
	return nil
}

func directoryGETQuery(values url.Values) (directoryQuery, error) {
	var q directoryQuery
	for key, value := range values {
		if len(value) != 1 {
			return q, errors.New("目录查询参数不能重复")
		}
		var err error
		switch key {
		case "type":
			q.Type = value[0]
		case "page":
			q.Page, err = strconv.Atoi(value[0])
		case "pageSize":
			q.PageSize, err = strconv.Atoi(value[0])
		case "email":
			if value[0] != "" {
				q.Emails = strings.Split(value[0], ",")
			}
		case "q":
			q.Search = value[0]
		case "source":
			q.Source = value[0]
		case "state":
			q.State = value[0]
		case "batchId":
			q.BatchID = value[0]
		case "token": // Existing authenticated local read contract.
		default:
			err = errors.New("目录查询参数无效")
		}
		if err != nil {
			return q, err
		}
	}
	return q, q.normalize()
}

type directoryRow struct {
	typeName string
	key      string
	at       time.Time
	account  *jobs.AccountSnapshot
	item     *inventory.Item
}

type directorySnapshot struct {
	rows             []directoryRow
	counts           directoryCounts
	credentialCounts map[string]int
	sources          map[string]directorySource
	stats            map[string]int
	cancellation     jobs.CancellationScope
	discovery        bool
}

func (s *Server) readAccountDirectory(r *http.Request, q directoryQuery, summary bool) (directorySnapshot, error) {
	out := directorySnapshot{
		rows: []directoryRow{}, sources: map[string]directorySource{"accounts": {}, "credentials": {}},
		stats: map[string]int{"active": 0, "queued": 0, "completed": 0, "available": 0},
	}
	ctx := r.Context()
	available := true
	if q.Type != "credentials" {
		s.syncOutputs(ctx, false)
		if err := ctx.Err(); err != nil {
			return out, err
		}
		out.sources["accounts"] = directorySource{Available: &available, Included: true}
		if summary {
			accounts := s.jobs.PublicAccountSummary()
			out.counts.Accounts, out.discovery = &accounts.Total, accounts.DiscoveryIncomplete
		} else {
			accounts := s.jobs.PublicAccountsFiltered(q.Emails)
			out.cancellation = accounts.Cancellation
			out.counts.Accounts, out.discovery = &accounts.Total, accounts.DiscoveryIncomplete
			out.stats = map[string]int{"active": accounts.Stats.Active, "queued": accounts.Stats.Queued,
				"completed": accounts.Stats.Completed, "available": accounts.Stats.Available}
			term := strings.ToLower(q.Search)
			for i := range accounts.Accounts {
				account := &accounts.Accounts[i]
				if term != "" && !strings.Contains(strings.ToLower(account.Job.Email), term) && !strings.Contains(strings.ToLower(account.Job.ID), term) {
					continue
				}
				out.rows = append(out.rows, directoryRow{typeName: "account", key: "account:" + account.Job.ID, at: account.Job.CreatedAt, account: account})
			}
		}
		out.counts.Total += *out.counts.Accounts
	}
	if q.Type != "accounts" {
		if s.inventory == nil {
			return out, inventory.ErrUnavailable
		}
		if summary {
			total, err := s.inventory.DirectoryCount(ctx)
			if err != nil {
				return out, err
			}
			out.counts.Credentials = &total
		} else {
			credentials, err := s.inventory.DirectorySnapshot(ctx, inventory.Query{Search: q.Search, Source: q.Source, State: q.State, BatchID: q.BatchID})
			if err != nil {
				return out, err
			}
			out.counts.Credentials = &credentials.TotalAll
			out.credentialCounts = credentials.Counts
			wanted := make(map[string]bool, len(q.Emails))
			for _, email := range q.Emails {
				wanted[email] = true
			}
			for i := range credentials.Items {
				item := &credentials.Items[i]
				if len(wanted) > 0 && !wanted[strings.ToLower(strings.TrimSpace(item.Email))] {
					continue
				}
				out.rows = append(out.rows, directoryRow{typeName: "credential", key: "credential:" + item.ID, at: item.ImportedAt, item: item})
			}
		}
		out.counts.Total += *out.counts.Credentials
		out.sources["credentials"] = directorySource{Available: &available, Included: true}
	}
	return out, ctx.Err()
}

// The credential command index is revision-bound and separate from account
// capabilities. A download permission here never becomes canDownload on a Job.
type directoryCredentialSelection struct {
	credentialObservationCapabilities
	ID                 string                 `json:"id"`
	Email              string                 `json:"email"`
	UserID             string                 `json:"userId,omitempty"`
	Workspace          string                 `json:"workspace"`
	Revision           int64                  `json:"revision"`
	Generation         int64                  `json:"generation"`
	State              string                 `json:"state"`
	Actions            inventory.LocalActions `json:"actions"`
	Compatible         []string               `json:"compatible"`
	ScopedReferences   bool                   `json:"scopedReferences"`
	UseTargetSettings  bool                   `json:"useTargetSettings"`
	ImportedAt         time.Time              `json:"importedAt"`
	RemovalRequestedAt time.Time              `json:"removalRequestedAt,omitzero"`
}

func credentialDirectorySelection(i inventory.Item) directoryCredentialSelection {
	return directoryCredentialSelection{credentialObservationCapabilities: credentialCapabilities(i),
		ID: i.ID, Email: i.Email, UserID: i.UserID, Workspace: i.Workspace,
		Revision: i.Revision, Generation: i.Generation, State: i.State, Actions: i.Actions, Compatible: i.Compatible,
		ScopedReferences: i.ScopedReferences, UseTargetSettings: i.UseTargetSettings,
		ImportedAt: i.ImportedAt, RemovalRequestedAt: i.RemovalRequestedAt}
}

func directoryIdentityInAccountInput[V any](fields map[string]V) error {
	for key := range fields {
		// These identify the new union projection. Legacy account inputs
		// never consumed them, so refusing them prevents an accidental typed
		// row from being converted into a login by copying its email.
		for _, reserved := range []string{"type", "entryType", "inventoryId", "credentialId", "account", "credential"} {
			if strings.EqualFold(key, reserved) {
				return errors.New("目录类型与凭证标识不能用于账号操作，请使用该类型的独立操作")
			}
		}
	}
	return nil
}

// The legacy account actions accept raw job IDs. A credential with the
// same raw ID must never be reinterpreted as an account by dropping its type.
type accountIDsRequest struct {
	IDs      []string                `json:"ids"`
	JobIDs   []string                `json:"jobIds"`
	Accounts accountCommandSelection `json:"accounts,omitempty"`
}

type accountSub2UploadRequest sub2APIRequest

// Older commands call the same selection jobIds. If a client supplies both,
// the lists must describe the same work in the same execution order. In
// particular, an explicit empty selection cannot fall back to a stale list.
func checkAccountSelection(fields map[string]json.RawMessage) error {
	if err := directoryIdentityInAccountInput(fields); err != nil {
		return err
	}
	var ids, jobIDs json.RawMessage
	for name, raw := range fields {
		switch {
		case strings.EqualFold(name, "ids"):
			ids = raw
		case strings.EqualFold(name, "jobIds"):
			jobIDs = raw
		}
	}
	if ids != nil && jobIDs != nil {
		var current, legacy []string
		if json.Unmarshal(ids, &current) != nil || json.Unmarshal(jobIDs, &legacy) != nil || !slices.Equal(current, legacy) {
			return errors.New("账号选择不一致，请刷新后重新选择")
		}
	}
	return nil
}

func decodeAccountOnlyRequest(raw []byte, request any) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if err := checkAccountSelection(fields); err != nil {
		return err
	}
	return json.Unmarshal(raw, request)
}

func (req *accountIDsRequest) UnmarshalJSON(raw []byte) error {
	type plain accountIDsRequest
	return decodeAccountOnlyRequest(raw, (*plain)(req))
}

func (req *accountSub2UploadRequest) UnmarshalJSON(raw []byte) error {
	return decodeAccountOnlyRequest(raw, (*sub2APIRequest)(req))
}

func (s *Server) annotateDirectoryPage(ctx context.Context, rows []directoryRow) error {
	items := make([]inventory.Item, 0, len(rows))
	for _, row := range rows {
		if row.item != nil {
			items = append(items, *row.item)
		}
	}
	if len(items) == 0 {
		return nil
	}
	if s.replenish == nil {
		return inventory.ErrUnavailable
	}
	if err := s.replenish.AnnotateAutoInspections(ctx, items); err != nil {
		return err
	}
	for i, n := 0, 0; i < len(rows); i++ {
		if rows[i].item != nil {
			rows[i].item = &items[n]
			n++
		}
	}
	return nil
}

func writeAccountDirectoryUnavailable(w http.ResponseWriter) {
	writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "凭证目录暂不可读，列表未更新；可选择账号类型继续管理账号，或核对本地凭证存储后重试", "code": "credential_directory_unavailable", "outcome": "not_accepted"})
}

func (s *Server) accountDirectoryAPI(w http.ResponseWriter, r *http.Request) {
	summary := r.URL.Path == "/api/account-directory/summary"
	query := r.URL.Path == "/api/account-directory/query"
	if r.URL.Path != "/api/account-directory" && !summary && !query {
		writeError(w, http.StatusNotFound, "unknown account directory route")
		return
	}
	method := http.MethodGet
	if query {
		method = http.MethodPost
	}
	if r.Method != method {
		w.Header().Set("Allow", method)
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var q directoryQuery
	var err error
	if query {
		if r.URL.RawQuery != "" {
			writeError(w, http.StatusBadRequest, "目录筛选只接受请求正文参数")
			return
		}
		if !decodeJSON(w, r, &q) {
			return
		}
		err = q.normalize()
	} else {
		var values url.Values
		values, err = url.ParseQuery(r.URL.RawQuery)
		if err == nil {
			q, err = directoryGETQuery(values)
		}
		if summary {
			for key := range values {
				if key != "type" && key != "token" {
					err = errors.New("目录总数查询不接受筛选或分页参数")
				}
			}
		}
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	snapshot, err := s.readAccountDirectory(r, q, summary)
	if r.Context().Err() != nil {
		return
	}
	if err != nil {
		writeAccountDirectoryUnavailable(w)
		return
	}
	response := map[string]any{"type": q.Type, "counts": snapshot.counts, "sources": snapshot.sources, "total": snapshot.counts.Total}
	if snapshot.discovery {
		response["discoveryIncomplete"] = true
	}
	if summary {
		writeJSON(w, http.StatusOK, response)
		return
	}
	sort.Slice(snapshot.rows, func(i, j int) bool {
		a, b := snapshot.rows[i], snapshot.rows[j]
		return a.at.After(b.at) || a.at.Equal(b.at) && a.key > b.key
	})
	pages := max(1, (len(snapshot.rows)+q.PageSize-1)/q.PageSize)
	q.Page = min(q.Page, pages)
	start := (q.Page - 1) * q.PageSize
	end := min(start+q.PageSize, len(snapshot.rows))
	if err := s.annotateDirectoryPage(r.Context(), snapshot.rows[start:end]); err != nil {
		if r.Context().Err() == nil {
			writeAccountDirectoryUnavailable(w)
		}
		return
	}
	ids := make([]string, 0, len(snapshot.rows))
	for _, row := range snapshot.rows {
		if row.account != nil {
			ids = append(ids, row.account.Job.ID)
		}
	}
	states := s.jobs.TOTPListStates(ids)
	selection := make([]directoryEntry, 0, len(snapshot.rows))
	visible := make([]directoryEntry, 0, end-start)
	for index, row := range snapshot.rows {
		if index%32 == 0 && r.Context().Err() != nil {
			return
		}
		entry := directoryEntry{Type: row.typeName, ID: row.key}
		if row.account != nil {
			presentation := s.accountPresentation(row.account.Job, states[row.account.Job.ID])
			entry.Account = presentation.selection
			selection = append(selection, entry)
			if index >= start && index < end {
				entry.Account = s.publicAccount(*row.account, presentation)
				visible = append(visible, entry)
			}
		} else {
			entry.Credential = credentialDirectorySelection(*row.item)
			selection = append(selection, entry)
			if index >= start && index < end {
				entry.Credential = s.publicCredential(*row.item)
				visible = append(visible, entry)
			}
		}
	}
	response["items"], response["selection"], response["selectionMode"] = visible, selection, "typed"
	response["total"] = len(snapshot.rows)
	response["pagination"] = map[string]int{"page": q.Page, "pageSize": q.PageSize, "total": len(snapshot.rows), "totalPages": pages, "totalAll": snapshot.counts.Total}
	response["stats"] = snapshot.stats
	if snapshot.sources["accounts"].Included {
		response["cancellation"] = snapshot.cancellation
	}
	response["credentialCounts"] = snapshot.credentialCounts
	response["filter"] = map[string]any{"active": len(q.Emails) > 0 || q.Search != "" || q.Source != "" || q.State != "" || q.BatchID != "", "requested": len(q.Emails), "matched": len(snapshot.rows)}
	writeJSON(w, http.StatusOK, response)
}
