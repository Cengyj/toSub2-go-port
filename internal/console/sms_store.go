package console

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"time"

	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/providers"
)

var smsPersistenceMu sync.Mutex

type privateSMSState struct {
	Version      int                        `json:"version"`
	JobID        string                     `json:"jobId"`
	Email        string                     `json:"email"`
	Provider     string                     `json:"provider"`
	APIKey       string                     `json:"apiKey,omitempty"`
	Base         string                     `json:"base,omitempty"`
	Service      string                     `json:"service,omitempty"`
	ServiceLabel string                     `json:"serviceLabel,omitempty"`
	Country      string                     `json:"country,omitempty"`
	MaxPrice     string                     `json:"maxPrice,omitempty"`
	Lease        providers.NumberLease      `json:"lease"`
	PollStopped  bool                       `json:"pollStopped,omitempty"`
	TrashPaused  bool                       `json:"trashPaused,omitempty"`
	Deadline     time.Time                  `json:"deadline"`
	Action       string                     `json:"action,omitempty"`
	Custom       *providers.CustomPoolState `json:"custom,omitempty"`
}

// A private order is a local record, never an instruction to replay a
// provider action. Reject unknown fields instead of rewriting older orders.
func readSMSState(raw, id string, out *privateSMSState) bool {
	data := []byte(raw)
	var fields, lease map[string]json.RawMessage
	var state privateSMSState
	if authmaterial.ValidateUnambiguousJSON(data) != nil ||
		json.Unmarshal(data, &fields) != nil || !completeSettingsFields(fields, reflect.TypeFor[privateSMSState]()) ||
		json.Unmarshal(fields["lease"], &lease) != nil || !completeSettingsFields(lease, reflect.TypeFor[providers.NumberLease]()) ||
		json.Unmarshal(data, &state) != nil || state.Version != 1 || state.JobID != id || strings.TrimSpace(state.Email) == "" ||
		strings.TrimSpace(state.Lease.ID) == "" || strings.TrimSpace(state.Lease.Number) == "" || state.Provider != state.Lease.Provider ||
		(state.Action != "" && state.Action != "release" && state.Action != "complete") {
		return false
	}
	switch state.Provider {
	case "luban", "smsbower":
		if state.Custom != nil {
			return false
		}
	case "custom":
		if state.Custom == nil || !strings.HasPrefix(state.Lease.ID, "custom-") {
			return false
		}
		// CustomPoolState has already checked the cursor bounds. An order
		// cannot refer to an entry the pool has never allocated.
		found := false
		for _, entry := range state.Custom.Entries[:state.Custom.Next] {
			if number, _, ok := strings.Cut(entry, "----"); ok && number == state.Lease.Number {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	default:
		return false
	}
	*out = state
	return true
}

func smsCredentialID(id string) string { return "sms-job-" + id }
func (s *Server) smsCredentialContext() (context.Context, context.CancelFunc) {
	s.smsMu.Lock()
	parent := s.smsShutdownContext
	s.smsMu.Unlock()
	if parent == nil {
		parent = context.Background()
	}
	return context.WithTimeout(parent, 3*time.Second)
}
func (s *Server) smsVaultLoad(id string) (credentials.Credentials, error) {
	if s.monitorVault == nil {
		return credentials.Credentials{}, credentials.ErrUnavailable
	}
	ctx, cancel := s.smsCredentialContext()
	defer cancel()
	if v, ok := s.monitorVault.(credentials.ContextStore); ok {
		return v.LoadContext(ctx, id)
	}
	return s.monitorVault.Load(id)
}
func (s *Server) smsVaultSave(id string, v credentials.Credentials) error {
	if s.monitorVault == nil {
		return credentials.ErrUnavailable
	}
	ctx, cancel := s.smsCredentialContext()
	defer cancel()
	if vault, ok := s.monitorVault.(credentials.ContextStore); ok {
		return vault.SaveContext(ctx, id, v)
	}
	return s.monitorVault.Save(id, v)
}
func (s *Server) smsVaultDelete(id string) error {
	if s.monitorVault == nil {
		return credentials.ErrUnavailable
	}
	ctx, cancel := s.smsCredentialContext()
	defer cancel()
	if vault, ok := s.monitorVault.(credentials.ContextStore); ok {
		return vault.DeleteContext(ctx, id)
	}
	return s.monitorVault.Delete(id)
}
func (s *Server) snapshotSMSLocked(id string, l *smsLease) (privateSMSState, error) {
	state := privateSMSState{Version: 1, JobID: id, Email: l.owner.Email, Lease: l.lease, Deadline: l.deadline, PollStopped: l.pollStopped, Action: l.action}
	if j, ok := s.jobs.Get(id); ok && l.owner.Matches(j) {
		state.ServiceLabel = j.SMSServiceLabel
		if j.SMSStatus == "verified" {
			state.Action = "complete"
		}
	}
	switch p := l.provider.(type) {
	case *providers.HTTPProvider:
		state.Provider = "luban"
		state.APIKey = p.APIKey
		state.Base = p.Base
		state.Service = p.Service
	case *providers.SMSBowerProvider:
		state.Provider = "smsbower"
		state.APIKey = p.APIKey
		state.Base = p.Base
		state.Service = p.Service
		state.Country = p.Country
		state.MaxPrice = p.MaxPrice
	case *providers.CustomPool:
		state.Provider = "custom"
		snapshot := p.PrivateState()
		state.Custom = &snapshot
	default:
		return state, errors.New("SMS provider cannot persist lease state")
	}
	return state, nil
}
func (s *Server) writeSMSState(state privateSMSState) error {
	b, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return s.smsVaultSave(smsCredentialID(state.JobID), credentials.Credentials{Password: string(b)})
}
func (s *Server) saveSMSLease(id string, l *smsLease) error {
	smsPersistenceMu.Lock()
	defer smsPersistenceMu.Unlock()
	s.smsMu.Lock()
	if s.smsLeases[id] != l {
		s.smsMu.Unlock()
		return nil
	}
	state, err := s.snapshotSMSLocked(id, l)
	s.smsMu.Unlock()
	if err != nil {
		return err
	}
	return s.writeSMSState(state)
}
func (s *Server) deleteSMSLeaseState(id, leaseID string) {
	smsPersistenceMu.Lock()
	defer smsPersistenceMu.Unlock()
	c, err := s.smsVaultLoad(smsCredentialID(id))
	if err != nil {
		return
	}
	var state privateSMSState
	if readSMSState(c.Password, id, &state) && state.Lease.ID == leaseID {
		_ = s.smsVaultDelete(smsCredentialID(id))
	}
}
func (s *Server) suspendSMS(id string, l *smsLease) {
	smsPersistenceMu.Lock()
	defer smsPersistenceMu.Unlock()
	s.smsMu.Lock()
	if s.smsLeases[id] != l {
		s.smsMu.Unlock()
		return
	}
	state, err := s.snapshotSMSLocked(id, l)
	delete(s.smsLeases, id)
	l.cancel()
	s.smsMu.Unlock()
	if err == nil {
		err = s.writeSMSState(state)
	}
	if err != nil {
		s.jobs.UpdateSMSForAttempt(l.owner, l.lease.Provider, l.lease.Provider, &l.lease.Number, "interrupted", "当前系统无法安全恢复接码订单，请重新配置接码或手动输入")
	}
}
func (s *Server) smsRestoreFailed(job *jobs.Job, reason string) {
	// Completed orders normally have no remaining private record. Only stale
	// unfinished state needs a warning and must stop looking like live polling.
	switch job.SMSStatus {
	case "", "idle", "unavailable", "completed":
		return
	}
	s.jobs.UpdateSMS(job.ID, job.SMSProviderID, job.SMSProviderName, job.CurrentPhone, "error", reason+"，自动收短信已停止，可手动输入验证码或换号")
}

func (s *Server) restoreSMSLeases() {
	for _, job := range s.jobs.List() {
		if job.SMSProviderID == "" {
			s.smsRestoreFailed(job, "接码订单无法从本地记录恢复")
			continue
		}
		c, err := s.smsVaultLoad(smsCredentialID(job.ID))
		if err != nil {
			s.smsRestoreFailed(job, "接码订单无法从本地记录恢复")
			continue
		}
		var state privateSMSState
		if !readSMSState(c.Password, job.ID, &state) || !strings.EqualFold(state.Email, job.Email) || state.Provider != job.SMSProviderID {
			s.smsRestoreFailed(job, "接码订单恢复数据无效")
			continue
		}
		if state.TrashPaused {
			// Restoration retains the private archive, never an old OTP or
			// provider action. A new SMS session requires an explicit request.
			s.jobs.UpdateSMS(job.ID, job.SMSProviderID, job.SMSProviderName, job.CurrentPhone, "interrupted", "回收站接码记录已保留，不会自动重放，请手动重新配置接码")
			continue
		}
		if state.Custom != nil {
			pool, err := s.customSMSPool(state.Custom.Entries)
			if err != nil || pool.RestorePrivateState(*state.Custom) != nil {
				s.smsRestoreFailed(job, "接码订单恢复数据无效")
				continue
			}
		}
		if job.SMSServiceLabel == "" && state.ServiceLabel != "" {
			s.jobs.UpdateSMS(job.ID, job.SMSProviderID, job.SMSProviderName, job.CurrentPhone, job.SMSStatus, job.SMSError, jobs.SanitizeSMSServiceLabel(state.ServiceLabel, state.APIKey))
		}
		if state.Action == "" && job.SMSStatus != "verified" && job.SMSStatus != "completed" {
			s.jobs.UpdateSMS(job.ID, job.SMSProviderID, job.SMSProviderName, job.CurrentPhone, "interrupted", "历史接码订单已保留；新登录请重新配置接码，不续接旧验证码")
			continue
		}
		// Action records intent before the remote request, not whether it was
		// sent. A lost response or failed local cleanup can leave the same
		// record after success. Neither the action nor phone verification is
		// evidence that a provider mutation is safe to replay after restart.
		status, message := "interrupted", "历史接码订单状态更新未确认，请到接码平台核实；记录已保留，不会重复提交"
		if job.SMSStatus == "completed" {
			status, message = "completed", "接码订单已完成；本地历史记录已保留，不会重复提交"
		}
		s.jobs.UpdateSMS(job.ID, job.SMSProviderID, job.SMSProviderName, job.CurrentPhone, status, message)
	}
}

func customPoolStorageKey(entries []string) string {
	hash := sha256.Sum256([]byte(strings.Join(entries, "\n")))
	return "sms-pool-" + hex.EncodeToString(hash[:])
}

func (s *Server) saveCustomSMSPool(pool *providers.CustomPool) error {
	smsPersistenceMu.Lock()
	defer smsPersistenceMu.Unlock()
	state := pool.PrivateState()
	b, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return s.smsVaultSave(customPoolStorageKey(state.Entries), credentials.Credentials{Password: string(b)})
}
