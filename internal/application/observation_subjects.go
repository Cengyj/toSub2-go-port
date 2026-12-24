package application

import (
	"context"
	"errors"
	"strings"

	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
)

const credentialSubjectPrefix = "credential:"

// CredentialSubjectID belongs only to observation APIs. Account mutation APIs
// continue to accept raw job IDs and cannot consume this separate namespace.
func CredentialSubjectID(id string) string {
	if !inventory.ValidItemID(id) {
		return ""
	}
	return credentialSubjectPrefix + id
}

func ParseCredentialSubject(id string) (string, bool) {
	raw, ok := strings.CutPrefix(id, credentialSubjectPrefix)
	return raw, ok && inventory.ValidItemID(raw)
}

func ValidObservationSubject(id string) bool {
	if _, ok := ParseCredentialSubject(id); ok {
		return true
	}
	if len(id) == 0 || len(id) > 128 || id == "." || id == ".." {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

// ObservationSubject is an authorization reference, never a job or login
// capability. Revision tracks the grant, independently of editable metadata.
type ObservationSubject struct {
	ID, Key, AuthorizationMethod, Revision string
	AccountVersion                         string
	CanQuery                               bool
	Reason                                 string
}

type ObservationSubjects struct {
	cfg        config.Config
	manager    *jobs.Manager
	repository func() *inventory.Repository
}

func NewObservationSubjects(cfg config.Config, manager *jobs.Manager, repository func() *inventory.Repository) *ObservationSubjects {
	return &ObservationSubjects{cfg: cfg, manager: manager, repository: repository}
}

func accountObservation(j AccountInventoryEntry) ObservationSubject {
	a := ObservationSubject{ID: j.ID, AccountVersion: j.AccountVersion(), AuthorizationMethod: j.AuthorizationMethod, Revision: j.Revision, CanQuery: true}
	a.Key = strings.ToLower(strings.TrimSpace(j.Email))
	if a.Key == "" {
		a.Key = j.ID
	}
	switch {
	case j.AuthorizationMethod != jobs.AuthorizationMethodChatGPT:
		a.CanQuery, a.Reason = false, "当前授权不受支持，请先重新登录"
	case !j.ResultSaved:
		a.CanQuery, a.Reason = false, "尚无已保存授权，不会自动登录"
	case j.RecoveryBlocked:
		a.CanQuery, a.Reason = false, "2FA 安全操作尚未完成，暂不可查询"
	case j.Status == jobs.StatusQueued || jobs.IsActiveStatus(j.Status) || j.Executing:
		a.CanQuery, a.Reason = false, "账号操作进行中，查询暂缓"
	case !j.ExportRegular:
		a.CanQuery, a.Reason = false, "已保存授权文件暂不可读取"
	}
	return a
}

func credentialObservation(item inventory.Item) ObservationSubject {
	a := ObservationSubject{ID: CredentialSubjectID(item.ID), AuthorizationMethod: jobs.AuthorizationMethodChatGPT, Revision: inventory.QueryRevision(item)}
	a.Key = a.ID
	code := inventory.QueryUnavailableReason(item)
	a.CanQuery = code == ""
	switch code {
	case "":
	case "busy":
		a.Reason = "凭证操作进行中，查询暂缓"
	case "recovery_pending":
		a.Reason = "凭证授权尚待确认，查询暂缓"
	case "authorization_expired":
		a.Reason = "当前 access token 已过期，请先更新授权；查询不会自动登录"
	case "invalid_credentials":
		a.Reason = "当前凭证查询身份不完整或不一致"
	default:
		a.Reason = "当前凭证授权暂不可查询"
	}
	return a
}

func (s *ObservationSubjects) List() ([]ObservationSubject, error) {
	if s == nil || s.manager == nil {
		return nil, ErrInsightGrantUnavailable
	}
	accounts := ReadOnlyAccountInventory(s.cfg.OutputRoot, s.manager)
	out := make([]ObservationSubject, 0, len(accounts))
	for _, account := range accounts {
		out = append(out, accountObservation(account))
	}
	if s.repository != nil {
		repo := s.repository()
		if repo == nil {
			return nil, inventory.ErrUnavailable
		}
		snapshot, err := repo.DirectorySnapshot(context.Background(), inventory.Query{})
		if err != nil {
			return nil, err
		}
		for _, item := range snapshot.Items {
			out = append(out, credentialObservation(item))
		}
	}
	return out, nil
}

func (s *ObservationSubjects) Lookup(id string) (ObservationSubject, bool, error) {
	if s == nil || s.manager == nil || !ValidObservationSubject(id) {
		return ObservationSubject{}, false, ErrInsightGrantUnavailable
	}
	if raw, credential := ParseCredentialSubject(id); credential {
		if s.repository == nil {
			return ObservationSubject{}, false, inventory.ErrUnavailable
		}
		repo := s.repository()
		if repo == nil {
			return ObservationSubject{}, false, inventory.ErrUnavailable
		}
		subject, err := repo.QuerySubject(context.Background(), raw)
		if errors.Is(err, inventory.ErrNotFound) {
			return ObservationSubject{}, false, nil
		}
		if err != nil {
			return ObservationSubject{}, false, err
		}
		if !subject.Item.RemovedAt.IsZero() {
			return ObservationSubject{}, false, nil
		}
		return credentialObservation(subject.Item), true, nil
	}
	account, ok := s.manager.QueryAccount(id)
	if !ok {
		return ObservationSubject{}, false, nil
	}
	return accountObservation(readOnlyAccountEntry(s.cfg.OutputRoot, account)), true, nil
}

func (s *ObservationSubjects) RetainedIDs() ([]string, error) {
	if s == nil || s.manager == nil {
		return nil, ErrInsightGrantUnavailable
	}
	ids := s.manager.RetainedAccountIDs()
	if s.repository != nil {
		repo := s.repository()
		if repo == nil {
			return nil, inventory.ErrUnavailable
		}
		retained, err := repo.QueryRetainedIDs(context.Background())
		if err != nil {
			return nil, err
		}
		for _, id := range retained {
			ids = append(ids, CredentialSubjectID(id))
		}
	}
	return ids, nil
}

func (s *ObservationSubjects) Acquire(ctx context.Context, id string) (*AccountInsightGrant, error) {
	if s == nil || s.manager == nil || !ValidObservationSubject(id) {
		return nil, ErrInsightGrantUnavailable
	}
	if raw, credential := ParseCredentialSubject(id); credential {
		if s.repository == nil {
			return nil, inventory.ErrUnavailable
		}
		repo := s.repository()
		grant, err := LoadCredentialInsightGrant(ctx, s.cfg, s.manager, repo, raw, 0, 0)
		if err != nil {
			return nil, err
		}
		validate := grant.queryValidate
		grant.queryValidate = func() error {
			if s.repository() != repo {
				return jobs.ErrAccountQuerySuperseded
			}
			return validate()
		}
		if err := grant.Validate(); err != nil {
			grant.Release()
			return nil, err
		}
		return grant, nil
	}
	return LoadAccountInsightGrant(ctx, s.cfg.OutputRoot, s.manager, id)
}
