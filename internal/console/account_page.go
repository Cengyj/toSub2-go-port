package console

import (
	"maps"
	"net/http"
)

// This read replaces the page poll when no rows are visible. It must pass
// through the same maintenance admission and discovery throttle as a page.
func (s *Server) sendAccountSummary(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusBadRequest, "账号总数查询不接受筛选或分页参数")
		return
	}
	s.syncOutputs(r.Context(), false)
	if r.Context().Err() != nil {
		return
	}
	summary := s.jobs.PublicAccountSummary()
	if r.Context().Err() != nil {
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Total               int  `json:"total"`
		DiscoveryIncomplete bool `json:"discoveryIncomplete,omitempty"`
	}{summary.Total, summary.DiscoveryIncomplete})
}

type accountPageQuery struct {
	Emails         []string
	FilterActive   bool
	Page, PageSize int
}

// GET polling and POST email filtering consume one consistent account
// snapshot and one projection per matched account. History and secrets are
// never copied into this read model. Discovery is local and rate limited.
func (s *Server) sendAccountPage(w http.ResponseWriter, r *http.Request, q accountPageQuery) {
	mode, specified := r.URL.Query()["selection"]
	if specified && (len(mode) != 1 || mode[0] != "compact") {
		writeError(w, http.StatusBadRequest, "selection 仅支持单个 compact 值；省略时保留完整选择索引")
		return
	}
	compact := specified
	ctx := r.Context()
	s.syncOutputs(ctx, false)
	// The discovery owner finishes any already accepted replacement. An
	// abandoned reader no longer needs the page or the selection projection.
	if ctx.Err() != nil {
		return
	}
	list := s.jobs.PublicAccountsFiltered(q.Emails)
	if ctx.Err() != nil {
		return
	}
	matched := list.Accounts
	stats := map[string]int{"active": list.Stats.Active, "queued": list.Stats.Queued,
		"completed": list.Stats.Completed, "available": list.Stats.Available}
	if q.PageSize < 1 || q.PageSize > 100 {
		q.PageSize = 20
	}
	pages := max(1, (len(matched)+q.PageSize-1)/q.PageSize)
	q.Page = min(max(q.Page, 1), pages)
	start := (q.Page - 1) * q.PageSize
	end := min(start+q.PageSize, len(matched))
	visible := make([]map[string]any, 0, end-start)
	var fullSelection []map[string]any
	var compactSelection []accountSelection
	if compact {
		compactSelection = make([]accountSelection, 0, len(matched))
	} else {
		fullSelection = make([]map[string]any, 0, len(matched))
	}
	ids := make([]string, 0, len(matched))
	for _, item := range matched {
		ids = append(ids, item.Job.ID)
	}
	totp := s.jobs.TOTPListStates(ids)
	for i, item := range matched {
		if i%32 == 0 && ctx.Err() != nil {
			return
		}
		presentation := s.accountPresentation(item.Job, totp[item.Job.ID])
		onPage := i >= start && i < end
		if compact {
			compactSelection = append(compactSelection, presentation.selection)
			if !onPage {
				continue
			}
		}
		view := s.publicAccount(item, presentation)
		if onPage {
			visible = append(visible, view)
		}
		if !compact {
			if onPage {
				view = maps.Clone(view)
			}
			fullSelection = append(fullSelection, selectionDetails(view))
		}
	}
	response := map[string]any{"jobs": visible, "total": len(matched), "page": q.Page, "pageSize": q.PageSize, "pages": pages,
		"pagination": map[string]any{"page": q.Page, "pageSize": q.PageSize, "total": len(matched), "totalPages": pages, "totalAll": list.Total},
		"stats":      stats, "selection": fullSelection, "filter": map[string]any{"active": q.FilterActive, "requested": len(q.Emails), "matched": len(matched)}}
	response["cancellation"] = list.Cancellation
	if list.DiscoveryIncomplete {
		response["discoveryIncomplete"] = true
	}
	if compact {
		response["selection"], response["selectionMode"] = compactSelection, "compact"
	}
	if ctx.Err() == nil {
		writeJSON(w, http.StatusOK, response)
	}
}
