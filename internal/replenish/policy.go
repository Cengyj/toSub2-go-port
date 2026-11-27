// Package replenish coordinates inventory ownership and remote observations.
package replenish

import (
	"errors"
	"slices"
	"time"

	remote "tosub2-go-port/internal/inventoryremote"
)

const (
	SourceAll          = "all"
	SourceProject      = "project"
	sumQuotaBasis      = "sum"
	legacyMaxThreshold = 10000
	maxTargetCount     = 100000
	// The largest valid legacy threshold must survive conversion to a direct sum.
	maxSumThreshold = legacyMaxThreshold * maxTargetCount
)

type Policy struct {
	SourceScope      string `json:"sourceScope"`
	QuotaBasis       string `json:"quotaBasis"`
	Revision         int64  `json:"revision"`
	ConfigRevision   string `json:"configRevision,omitempty"` // connection at last policy save; not an execution binding
	Enabled          bool   `json:"enabled"`
	CountEnabled     bool   `json:"countEnabled"`
	QuotaEnabled     bool   `json:"quotaEnabled"`
	TargetCount      int    `json:"targetCount"`
	ThresholdPercent int    `json:"thresholdPercent"`
	IntervalMinutes  int    `json:"intervalMinutes"`
	RoundLimit       int    `json:"roundLimit"`
	TotalLimit       int    `json:"totalLimit"`
	CooldownMinutes  int    `json:"cooldownMinutes"`
	RefreshEnabled   bool   `json:"refreshEnabled"`
	CleanupEnabled   bool   `json:"cleanupEnabled"`
	CleanupLimit     int    `json:"cleanupLimit"`
	GroupID          int64  `json:"groupId,omitempty"` // historical Sub2API policy files
}

func DefaultPolicy() Policy {
	return Policy{SourceScope: SourceAll, QuotaBasis: sumQuotaBasis, TargetCount: 10, CountEnabled: true, ThresholdPercent: 30, IntervalMinutes: 5, RoundLimit: 5, TotalLimit: 100, CooldownMinutes: 5, CleanupLimit: 5}
}

func sourceScope(value string) string {
	if value == "" {
		return SourceAll
	}
	return value
}

var ErrQuotaBasis = errors.New("额度计算方式已更新，请重新加载控制台")
var ErrPolicy = errors.New("策略参数或目标范围无效")
var ErrRevision = errors.New("目标连接或策略已变化，请重新读取当前状态后操作")
var ErrWrite = errors.New("写入未提交，已停止操作")
var ErrStorage = errors.New("本地持久化或读回未确认，请核对操作记录")
var ErrBusy = errors.New("该目标已有操作正在进行")
var ErrPaused = errors.New("新操作已暂停")
var ErrConnection = errors.New("请在服务配置中确认并保存目标连接")

func (p Policy) valid(target string) bool {
	if p.SourceScope != SourceAll && p.SourceScope != SourceProject {
		return false
	}
	return p.Revision >= 0 && p.TargetCount > 0 && p.TargetCount <= maxTargetCount && p.ThresholdPercent >= 0 && p.ThresholdPercent <= maxSumThreshold && p.IntervalMinutes >= 1 && p.IntervalMinutes <= 10080 && p.RoundLimit >= 1 && p.RoundLimit <= 100 && p.TotalLimit >= 1 && p.TotalLimit <= 100000 && p.CooldownMinutes >= 0 && p.CooldownMinutes <= 10080 && p.CleanupLimit >= 1 && p.CleanupLimit <= 100 && p.GroupID >= 0 && (target == "sub2api" || p.GroupID == 0) && (!p.Enabled || p.CountEnabled || p.QuotaEnabled)
}

// Previous Sub2API receipts compared a heterogeneous operations feed to the
// account listing. Keep the original counts when reading historical runs.
type legacyScopeMismatch struct {
	GroupID      int64 `json:"groupId,omitempty"`
	Visible      int   `json:"visible"`
	Realtime     int   `json:"realtime"`
	RealtimeOnly int   `json:"realtimeOnly"`
	VisibleOnly  int   `json:"visibleOnly"`
}

type Summary struct {
	SourceScope        string               `json:"sourceScope,omitempty"`
	QuotaBasis         string               `json:"quotaBasis,omitempty"`
	At                 time.Time            `json:"at"`
	Complete           bool                 `json:"complete"`
	ScopeMismatch      *legacyScopeMismatch `json:"scopeMismatch,omitempty"`
	IdentitiesRedacted bool                 `json:"identitiesRedacted,omitempty"`
	ObservedRecords    *int                 `json:"observedRecords,omitempty"`
	AccountStatuses    map[string]int       `json:"accountStatuses,omitempty"`
	CountBasis         string               `json:"countBasis,omitempty"`
	CountComplete      bool                 `json:"countComplete"`
	QuotaComplete      bool                 `json:"quotaComplete"`
	QuotaAvailability  string               `json:"quotaAvailability,omitempty"`
	Normal             int                  `json:"normal"`
	Abnormal           int                  `json:"abnormal"`
	Unknown            int                  `json:"unknown"`
	Capacity           float64              `json:"capacity"`
	Percent            float64              `json:"percent"`
	CountLow           bool                 `json:"countLow"`
	QuotaLow           bool                 `json:"quotaLow"`
	Reason             string               `json:"reason"`
	Plans              map[string]int       `json:"plans"`
	Records            []remote.Record      `json:"records,omitempty"`
}

func (s Summary) policyCount() int {
	if s.CountBasis == "visible_oauth_records" && s.ObservedRecords != nil {
		return *s.ObservedRecords
	}
	return s.Normal
}

func known(w remote.Window, now time.Time) bool {
	return w.Status == "known" && w.RemainingBP >= 0 && w.RemainingBP <= 10000 && !w.UpdatedAt.IsZero() && !w.UpdatedAt.After(now) && now.Before(w.ValidUntil)
}
func effective(r remote.Record, now time.Time) (int, bool) {
	if known(r.Short, now) && known(r.Week, now) {
		return min(r.Short.RemainingBP, r.Week.RemainingBP), true
	}
	if r.Short.Status == "not_applicable" && known(r.Week, now) {
		return r.Week.RemainingBP, true
	}
	if r.Week.Status == "not_applicable" && known(r.Short, now) {
		return r.Short.RemainingBP, true
	}
	return 0, false
}

// Sub2API may include cached quota windows in a full account response. The
// quota owner can be shared by multiple account rows. A snapshot says nothing
// about the current grant's health, which is accounted for separately.
func sub2Quota(records []remote.Record, now time.Time) (int64, string) {
	owners := make(map[string]int)
	var sum int64
	var hasSnapshots, missing bool
	for _, row := range records {
		if !row.InScope {
			continue
		}
		snapshot := row.Short.Source == remote.Sub2QuotaSnapshotSource || row.Week.Source == remote.Sub2QuotaSnapshotSource
		hasSnapshots = hasSnapshots || snapshot
		if row.State == remote.Disabled {
			continue
		}
		if !snapshot || row.QuotaID == "" || row.Account == nil || row.Account.Status != "active" || row.Account.Schedulable == nil || !*row.Account.Schedulable {
			missing = true
			continue
		}
		value, ok := effective(row, now)
		if !ok {
			missing = true
			continue
		}
		if prior, found := owners[row.QuotaID]; found {
			if prior != value {
				missing = true
			}
			continue
		}
		owners[row.QuotaID] = value
		sum += int64(value)
	}
	switch {
	case !hasSnapshots:
		return 0, "unsupported"
	case missing:
		return 0, "incomplete"
	default:
		return sum, "available"
	}
}

func Evaluate(p Policy, o remote.Observation, now time.Time) Summary {
	s := Summary{SourceScope: sourceScope(p.SourceScope), QuotaBasis: sumQuotaBasis, At: o.ObservedAt, Complete: o.Complete, IdentitiesRedacted: o.IdentitiesRedacted, CountComplete: o.Complete, QuotaComplete: o.Complete, Plans: map[string]int{}, Records: o.Records}
	s.CountBasis = "verified_identities"
	if o.IdentitiesRedacted {
		s.CountBasis = "visible_oauth_records"
	}
	if o.Complete || o.Records != nil {
		count := 0
		for _, row := range o.Records {
			if !row.InScope {
				continue
			}
			count++
			if row.Account != nil && row.Account.Status != "" {
				if s.AccountStatuses == nil {
					s.AccountStatuses = make(map[string]int)
				}
				s.AccountStatuses[row.Account.Status]++
			}
		}
		s.ObservedRecords = &count
	}
	if !o.Complete || p.TargetCount <= 0 {
		s.Reason = "range_incomplete"
		return s
	}
	if !freshHealth(o.ObservedAt, now) {
		s.Complete, s.CountComplete, s.QuotaComplete = false, false, false
		s.Reason = "observation_stale"
		return s
	}
	type contribution struct {
		plan  string
		value int
		known bool
	}
	identities := map[string]contribution{}
	s.Records = slices.Clone(o.Records)
	for index := range s.Records {
		r := &s.Records[index]
		if r.State == remote.Normal && !freshHealth(r.ObservedAt, now) {
			r.State, r.Reason = remote.Stale, "health_observation_stale"
		}
		for _, w := range []*remote.Window{&r.Short, &r.Week} {
			if w.Status == "known" && !now.Before(w.ValidUntil) {
				w.Status = "stale"
			}
		}
		if !r.InScope {
			continue
		}
		switch r.State {
		case remote.Normal:
			if r.QuotaID == "" {
				s.QuotaComplete = false
				s.CountComplete = false
				s.Unknown++
				continue
			}
			value, ok := effective(*r, now)
			if prior, dup := identities[r.QuotaID]; dup {
				// Repeated remote grants can report different cache ages. Any uncertainty
				// keeps the normalized total incomplete; a consistent lower bound is safe.
				identities[r.QuotaID] = contribution{prior.plan, min(value, prior.value), prior.known && ok && prior.value == value && prior.plan == r.Plan}
			} else {
				identities[r.QuotaID] = contribution{r.Plan, value, ok}
			}
		case remote.Invalid, remote.Rejected, remote.Disabled, remote.Limited:
			s.Abnormal++
		default:
			s.Unknown++
			s.CountComplete = false
			s.QuotaComplete = false
		}
	}
	var sum int64
	for _, v := range identities {
		s.Normal++
		s.Plans[v.plan]++
		if v.known {
			sum += int64(v.value)
		} else {
			s.QuotaComplete = false
		}
	}
	if o.IdentitiesRedacted {
		s.CountComplete = true
		sum, s.QuotaAvailability = sub2Quota(s.Records, now)
		s.QuotaComplete = s.QuotaAvailability == "available"
	}
	s.Capacity = float64(sum) / 10000
	s.Percent = float64(sum) / 100
	s.CountLow = p.CountEnabled && s.CountComplete && s.policyCount() < p.TargetCount
	s.QuotaLow = p.QuotaEnabled && s.QuotaComplete && sum < int64(p.ThresholdPercent)*100
	switch {
	case s.CountLow && s.QuotaLow:
		s.Reason = "count_and_quota_low"
	case s.CountLow:
		s.Reason = "count_low"
	case s.QuotaLow:
		s.Reason = "quota_low"
	case p.CountEnabled && !s.CountComplete:
		s.Reason = "count_incomplete"
	case p.QuotaEnabled && s.QuotaAvailability == "unsupported":
		if p.CountEnabled {
			s.Reason = "count_satisfied_quota_unsupported"
		} else {
			s.Reason = "quota_unsupported"
		}
	case p.QuotaEnabled && !s.QuotaComplete:
		s.Reason = "quota_incomplete"
	default:
		s.Reason = "satisfied"
	}
	return s
}

func freshHealth(stamp, now time.Time) bool {
	return !stamp.IsZero() && !stamp.After(now.Add(30*time.Second)) && now.Before(stamp.Add(10*time.Minute))
}

// Re-evaluate live status from the saved per-identity evidence. Historical run
// receipts keep the percentage and calculation basis recorded at execution.
func displaySummary(p Policy, prior Summary, now time.Time) *Summary {
	if !prior.Complete {
		return &prior
	}
	o := remote.Observation{ObservedAt: prior.At, Complete: true, IdentitiesRedacted: prior.IdentitiesRedacted, Records: prior.Records}
	v := Evaluate(p, o, now)
	return &v
}
