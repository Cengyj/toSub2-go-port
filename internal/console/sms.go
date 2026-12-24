package console

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/providers"
)

type smsLease struct {
	owner       jobs.AccountAttempt
	provider    providers.SmsProvider
	lease       providers.NumberLease
	cancel      context.CancelFunc
	pollCancel  context.CancelFunc
	submitted   bool
	submittedAt time.Time
	seen        map[string]bool
	pendingCode string
	deadline    time.Time
	action      string
	pollStopped bool
	ready       bool
	retryPaused bool
	generation  uint64
}

func smsProviderName(id string) string {
	switch id {
	case "luban":
		return "LubanSMS"
	case "smsbower":
		return "SMSBower"
	case "custom":
		return "自定义接码"
	default:
		return id
	}
}

func (s *Server) smsPollTimeout() time.Duration {
	if s.cfg.SMSPollTimeoutMS > 0 || s.cfg.SMSPollTimeoutSet {
		return time.Duration(s.cfg.SMSPollTimeoutMS) * time.Millisecond
	}
	return 10 * time.Minute
}

func (s *Server) smsPollInterval() time.Duration {
	if s.cfg.SMSPollIntervalMS > 0 {
		return time.Duration(s.cfg.SMSPollIntervalMS) * time.Millisecond
	}
	if s.cfg.SMSPollIntervalSet {
		// Node setTimeout(0), like negative delays, yields for a minimum of 1 ms.
		return time.Millisecond
	}
	return 3 * time.Second
}

func (s *Server) initializeSMS() {
	s.smsCtx, s.smsStop = context.WithCancel(context.Background())
	s.smsLeases = map[string]*smsLease{}
	s.smsAcquiring = map[string]bool{}
	s.smsCompleting = map[string]bool{}
	s.smsTrashing = map[string]bool{}
	s.smsPools = map[string]*providers.CustomPool{}
	s.restoreSMSLeases()
}
func (s *Server) customSMSPool(value any) (*providers.CustomPool, error) {
	var entries []string
	switch v := value.(type) {
	case string:
		entries = strings.Split(strings.ReplaceAll(v, "\r\n", "\n"), "\n")
	case []string:
		entries = v
	case []any:
		for _, x := range v {
			if line, ok := x.(string); ok {
				entries = append(entries, line)
			}
		}
	}
	clean := []string{}
	for _, line := range entries {
		if strings.TrimSpace(line) != "" {
			clean = append(clean, strings.TrimSpace(line))
		}
	}
	hash := sha256.Sum256([]byte(strings.Join(clean, "\n")))
	key := hex.EncodeToString(hash[:])
	s.smsMu.Lock()
	if pool := s.smsPools[key]; pool != nil {
		s.smsMu.Unlock()
		return pool, nil
	}
	s.smsMu.Unlock()

	pool := providers.NewCustomPool(clean)
	if err := pool.Validate(); err != nil {
		return nil, err
	}
	if c, err := s.smsVaultLoad("sms-pool-" + key); err == nil {
		var state providers.CustomPoolState
		if json.Unmarshal([]byte(c.Password), &state) == nil {
			if err := pool.RestorePrivateState(state); err != nil {
				return nil, err
			}
		}
	}
	s.smsMu.Lock()
	defer s.smsMu.Unlock()
	if existing := s.smsPools[key]; existing != nil {
		return existing, nil
	}
	if len(s.smsPools) >= 64 {
		return nil, errors.New("too many custom SMS configurations")
	}
	s.smsPools[key] = pool
	return pool, nil
}
func (s *Server) acquireSMSNumber(w http.ResponseWriter, r *http.Request, id string) {
	var req struct {
		ProviderID string `json:"providerId"`
		Config     struct {
			APIKey       string `json:"apiKey"`
			ServiceID    string `json:"serviceId"`
			Service      string `json:"service"`
			Country      string `json:"country"`
			CountryLabel string `json:"countryLabel"`
			BaseURL      string `json:"baseUrl"`
			MaxPrice     string `json:"maxPrice"`
			Entries      any    `json:"entries"`
		} `json:"config"`
		APIKey    string `json:"apiKey"`
		ServiceID string `json:"serviceId"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if strings.HasSuffix(r.URL.Path, "/luban-number") {
		// The old alias always selects Luban and reads only the top-level
		// credentials. Conflicting modern fields cannot change its provider.
		req.ProviderID = "luban"
		req.Config.APIKey, req.Config.ServiceID = req.APIKey, req.ServiceID
		req.Config.BaseURL = ""
	}
	job, ok := s.jobs.Get(id)
	if !ok {
		writeError(w, 404, "job not found")
		return
	}
	if !checkRunningAccount(w, r, job) {
		return
	}
	selected := job
	if version := r.Header.Get("X-Account-Prompt-Version"); job.Status != "phone" || version != "" && version != job.PromptVersion() {
		writeError(w, 409, "只能在输入手机号阶段取号")
		return
	}
	if req.ProviderID == "" {
		req.ProviderID = "luban"
	}
	req.ProviderID = strings.ToLower(req.ProviderID)
	if req.Config.APIKey == "" {
		req.Config.APIKey = req.APIKey
	}
	if req.Config.ServiceID == "" {
		req.Config.ServiceID = req.ServiceID
	}
	if req.ProviderID != "custom" && !validProviderAPIKey(req.Config.APIKey) {
		writeError(w, 400, "请输入有效的接码平台 API Key")
		return
	}
	var p providers.SmsProvider
	serviceLabel := ""
	switch req.ProviderID {
	case "luban":
		serviceLabel = strings.TrimSpace(req.Config.ServiceID)
		p = &providers.HTTPProvider{ID: "luban", APIKey: req.Config.APIKey, Base: envOr(req.Config.BaseURL, os.Getenv("LUBAN_SMS_API_BASE")), Service: req.Config.ServiceID}
	case "smsbower":
		provider := providers.NewSMSBowerProvider(req.Config.APIKey, envOr(req.Config.BaseURL, os.Getenv("SMSBOWER_API_BASE")), req.Config.Service, req.Config.Country)
		provider.MaxPrice = req.Config.MaxPrice
		serviceLabel = req.Config.CountryLabel
		if serviceLabel == "" {
			serviceLabel = provider.Service + " / " + provider.Country
		}
		p = provider
	case "custom":
		pool, err := s.customSMSPool(req.Config.Entries)
		if err != nil {
			writeError(w, 400, safeProviderError(err))
			return
		}
		p = pool
		serviceLabel = fmt.Sprintf("%d 个号码", len(pool.PrivateState().Entries))
	default:
		writeError(w, 400, "unknown SMS provider")
		return
	}
	s.smsMu.Lock()
	if s.smsClosed || s.smsAcquiring[id] || s.smsCompleting[id] || s.smsTrashing[id] {
		s.smsMu.Unlock()
		writeError(w, 409, "取号操作正在进行或服务已关闭")
		return
	}
	// Recheck after acquiring the SMS gate; the HTTP request may have read an
	// active job before a concurrent recycle-bin operation completed.
	if current, exists := s.jobs.Get(id); !exists || !current.SameAccountPrompt(selected) {
		s.smsMu.Unlock()
		writeError(w, 409, "任务已离开手机号输入阶段")
		return
	}
	previous := s.smsLeases[id]
	s.smsAcquiring[id] = true
	s.smsWG.Add(1)
	s.smsMu.Unlock()
	defer func() { s.smsMu.Lock(); delete(s.smsAcquiring, id); s.smsMu.Unlock(); s.smsWG.Done() }()
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	stop := context.AfterFunc(s.smsCtx, cancel)
	defer stop()
	if previous != nil {
		s.finishSMS(id, previous, false, "")
	}
	if ctx.Err() != nil || !s.jobs.UpdateSMSForPrompt(selected, req.ProviderID, smsProviderName(req.ProviderID), "", "requesting", "", jobs.SanitizeSMSServiceLabel(serviceLabel, req.Config.APIKey)) {
		writeError(w, http.StatusConflict, "取号前账号或操作已变化，请重新读取")
		return
	}
	lease, err := p.GetNumber(ctx)
	if pool, ok := p.(*providers.CustomPool); ok {
		_ = s.saveCustomSMSPool(pool)
	}
	if err != nil {
		if !s.jobs.UpdateSMSForPrompt(selected, req.ProviderID, smsProviderName(req.ProviderID), "", "error", safeProviderError(err)) {
			writeError(w, http.StatusConflict, "手机号输入请求已变化，请重新读取")
			return
		}
		writeError(w, 502, safeProviderError(err))
		return
	}
	release := func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = p.Release(cleanup, lease)
	}
	job, ok = s.jobs.Get(id)
	if !ok || !job.SameAccountPrompt(selected) || ctx.Err() != nil {
		release()
		writeError(w, 409, "任务已离开手机号输入阶段")
		return
	}
	installed, accepted := s.startSMSLease(id, p, lease, selected)
	if installed == nil {
		release()
		writeError(w, 503, "服务正在关闭")
		return
	}
	if !accepted {
		s.finishSMS(id, installed, false, "")
		writeError(w, 409, "任务已离开手机号输入阶段")
		return
	}
	job, _ = s.jobs.Get(id)
	if !job.SameAccountAttempt(selected) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "outcome": "accepted", "job": nil,
			"message": "原任务已受理，账号记录或操作已变化，请刷新核对，不要重复提交。"})
		return
	}
	writeJSON(w, 200, map[string]any{"job": s.publicJob(job), "number": lease.Number})
}
func (s *Server) installSMSLease(id string, p providers.SmsProvider, lease providers.NumberLease) bool {
	_, accepted := s.startSMSLease(id, p, lease, nil)
	return accepted
}

// Subscribe before handing off the number so a fast worker cannot lose a
// verification event. Poll only once the original prompt has accepted it.
func (s *Server) startSMSLease(id string, p providers.SmsProvider, lease providers.NumberLease, selected *jobs.Job) (*smsLease, bool) {
	// A polling timeout pauses the attempt, not ownership of the number.
	// Manual input, resend, replacement and completion remain available.
	ctx, cancel := context.WithCancel(s.smsCtx)
	events, unsubscribe := s.jobs.Subscribe(512)
	l := &smsLease{provider: p, lease: lease, cancel: cancel, seen: map[string]bool{}}
	prompt := selected
	if prompt == nil {
		prompt, _ = s.jobs.Get(id)
	}
	if prompt == nil || prompt.ID != id {
		cancel()
		unsubscribe()
		return nil, false
	}
	l.owner = prompt.AccountAttempt()
	if prompt.PhoneRetryRequired {
		// A persisted uncertain write never authorizes replay of a saved OTP,
		// even if the protocol resumes before the event subscriber catches up.
		l.retryPaused = true
		l.pendingCode = ""
		s.jobs.UpdateSMSForPrompt(prompt, lease.Provider, smsProviderName(lease.Provider), lease.Number, "error", "手机号请求已暂停，请手动重试、输入验证码或更换号码")
	}
	s.smsMu.Lock()
	if s.smsClosed || s.smsTrashing[id] || s.smsCompleting[id] || s.smsLeases[id] != nil {
		s.smsMu.Unlock()
		cancel()
		unsubscribe()
		return nil, false
	}
	s.smsLeases[id] = l
	s.smsWG.Add(1)
	s.smsMu.Unlock()
	if err := s.saveSMSLease(id, l); err != nil && lease.Provider != "fake" {
		s.jobs.UpdateSMSForPrompt(prompt, lease.Provider, smsProviderName(lease.Provider), lease.Number, "number_acquired", "接码订单仅在本次运行中可用，无法安全持久保存")
	}
	if selected != nil {
		expected := jobs.InputExpectation{Stage: "phone", RecordVersion: selected.AccountRecordVersion(), OperationAt: selected.LastOperationAt, PromptVersion: selected.PromptVersion()}
		s.smsMu.Lock()
		accepted := s.smsLeases[id] == l && !s.smsClosed && s.jobs.InputForStageExpected(id, expected, map[string]any{"phone": lease.Number})
		if accepted {
			if current, exists := s.jobs.Get(id); exists && current.SameAccountAttempt(selected) {
				s.jobs.UpdateSMSForPrompt(current, lease.Provider, smsProviderName(lease.Provider), current.CurrentPhone, "number_acquired", current.SMSError)
			}
		}
		s.smsMu.Unlock()
		if !accepted {
			cancel()
			unsubscribe()
			s.smsWG.Done()
			return l, false
		}
	}
	go func() { defer s.smsWG.Done(); defer unsubscribe(); defer cancel(); s.runSMSLease(ctx, id, l, events) }()
	return l, true
}
func smsInputEvent(event jobs.JobEvent) bool {
	switch event.Status {
	case jobs.StatusWaitingInput, "awaiting_input":
		return true
	case "phone":
		return event.Stage == "phone"
	case "phone_otp", "sms_otp":
		return event.Stage == "phone_otp" || event.Stage == "sms_otp"
	default:
		return false
	}
}

func (s *Server) runSMSLease(ctx context.Context, id string, l *smsLease, events <-chan jobs.JobEvent) {
	interval := s.smsPollInterval()
	timer := time.NewTicker(interval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			s.smsMu.Lock()
			closed := s.smsClosed
			s.smsMu.Unlock()
			if closed {
				s.suspendSMS(id, l)
			} else {
				s.finishSMS(id, l, false, "短信轮询已停止")
			}
			return
		case event, open := <-events:
			if !open {
				s.finishSMS(id, l, false, "")
				return
			}
			if event.JobID != id {
				continue
			}
			if event.Stage == "phone_verified" || event.Stage == "phone" && smsInputEvent(event) {
				current, exists := s.jobs.Get(id)
				if !exists || !l.owner.Matches(current) {
					s.finishSMS(id, l, false, "")
					return
				}
				if event.Stage == "phone_verified" {
					s.finishSMS(id, l, true, "")
					return
				}
				if current.CurrentPhone != l.lease.Number || (!current.PhoneRetryRequired && current.Status == "phone") {
					s.finishSMS(id, l, false, "手机号未被接受，请选择其他号码")
					return
				}
			}
			if (event.Stage == "sms_otp" || event.Stage == "phone_otp") && smsInputEvent(event) {
				s.smsMu.Lock()
				if s.smsLeases[id] == l {
					// A zero-delay timer can observe phone_otp and submit before its
					// queued prompt arrives. Only a later prompt can reject/reset it.
					if l.submitted && !event.At.After(l.submittedAt) {
						s.smsMu.Unlock()
						continue
					}
					l.submitted = false
					l.pendingCode = ""
				}
				s.smsMu.Unlock()
			}
		case <-timer.C:
		}
		job, ok := s.jobs.Get(id)
		if !ok || !l.owner.Matches(job) {
			s.finishSMS(id, l, false, "")
			return
		}
		if job.SMSStatus == "verified" {
			s.finishSMS(id, l, true, "")
			return
		}
		switch job.Status {
		case jobs.StatusFailed, jobs.StatusCanceled, jobs.StatusSucceeded, "interrupted", "reauth_required":
			s.finishSMS(id, l, false, "")
			return
		}
		if s.syncSMSPhoneRetry(id, l, job) {
			continue
		}
		s.smsMu.Lock()
		owned := s.smsLeases[id] == l
		submitted := l.submitted
		trashing := s.smsTrashing[id]
		s.smsMu.Unlock()
		if !owned {
			return
		}
		if trashing {
			continue
		}
		if job.Status != "phone_otp" || submitted {
			continue
		}
		s.smsMu.Lock()
		if s.smsLeases[id] != l {
			s.smsMu.Unlock()
			return
		}
		if s.smsTrashing[id] {
			s.smsMu.Unlock()
			continue
		}
		if l.pendingCode != "" && !l.submitted {
			code := l.pendingCode
			l.submitted = true
			l.submittedAt = time.Now().UTC()
			accepted := s.jobs.InputAutomaticSMSForPrompt(id, code, job)
			if !accepted {
				if current, exists := s.jobs.Get(id); !exists || !current.PhoneRetryRequired {
					delete(l.seen, code)
				}
				l.pendingCode = ""
				l.submitted = false
			}
			s.smsMu.Unlock()
			if !accepted {
				_ = s.saveSMSLease(id, l)
			}
			continue
		}
		if l.pollStopped {
			s.smsMu.Unlock()
			continue
		}
		if current, exists := s.jobs.Get(id); !exists || current.PhoneRetryRequired || !current.SameAccountPrompt(job) {
			s.smsMu.Unlock()
			continue
		}
		pollTimeout := s.smsPollTimeout()
		if l.deadline.IsZero() || pollTimeout <= 0 {
			l.deadline = time.Now().Add(pollTimeout)
		}
		if !time.Now().Before(l.deadline) {
			l.pollStopped = true
			s.jobs.UpdateSMSForPrompt(job, l.lease.Provider, smsProviderName(l.lease.Provider), l.lease.Number, "error", "等待平台短信超时，可以手动输入验证码、重新发送或更换手机号")
			s.smsMu.Unlock()
			_ = s.saveSMSLease(id, l)
			continue
		}
		deadline := l.deadline
		// Allow four 12-second attempts plus three retry delays while retaining
		// the lease's overall deadline and immediate cancellation on replacement.
		if limit := time.Now().Add(51 * time.Second); limit.Before(deadline) {
			deadline = limit
		}
		pollCtx, pollCancel := context.WithDeadline(ctx, deadline)
		l.pollCancel = pollCancel
		generation := l.generation
		markReady := !l.ready
		l.ready = true
		if markReady {
			s.jobs.UpdateSMSForPrompt(job, l.lease.Provider, smsProviderName(l.lease.Provider), l.lease.Number, "waiting_sms", "")
		}
		s.smsMu.Unlock()
		if markReady {
			// Readiness is advisory and follows protocol acceptance of the number.
			if ready, ok := l.provider.(providers.ReadyProvider); ok {
				_ = ready.MarkReady(pollCtx, l.lease)
			}
		}
		code, err := l.provider.GetCode(pollCtx, l.lease)
		pollErr := pollCtx.Err()
		pollCancel()
		s.smsMu.Lock()
		l.pollCancel = nil
		owned = s.smsLeases[id] == l
		current, exists := s.jobs.Get(id)
		eligible := owned && !s.smsTrashing[id] && l.generation == generation && !l.submitted && pollErr == nil && exists && !current.PhoneRetryRequired && current.SameAccountPrompt(job)
		duplicate := eligible && err == nil && code != "" && l.seen[code]
		if eligible && err == nil && code != "" && !duplicate {
			l.seen[code] = true
			l.submitted = true
			l.submittedAt = time.Now().UTC()
			l.pendingCode = code
		} else {
			code = ""
		}
		stateChanged := code != ""
		if eligible {
			current, exists := s.jobs.Get(id)
			if exists && current.SameAccountPrompt(job) && current.SMSStatus != "verified" {
				switch {
				case code != "":
					// Keep input only in this operation; persist provider order bookkeeping.
				case duplicate:
					l.pollStopped = true
					stateChanged = true
					s.jobs.UpdateSMSForPrompt(job, l.lease.Provider, smsProviderName(l.lease.Provider), l.lease.Number, "error", "接码平台仍返回已提交过的验证码，已停止重复提交")
				case providers.IsTerminal(err):
					l.pollStopped = true
					stateChanged = true
					s.jobs.UpdateSMSForPrompt(job, l.lease.Provider, smsProviderName(l.lease.Provider), l.lease.Number, "error", "接码平台已停止轮询，请检查配置、手动输入验证码或更换号码")
				case err != nil && !errors.Is(err, providers.ErrWaiting) && !errors.Is(err, context.Canceled):
					s.jobs.UpdateSMSForPrompt(job, l.lease.Provider, smsProviderName(l.lease.Provider), l.lease.Number, "waiting_sms", "短信暂未可用，正在重试")
				case err == nil || errors.Is(err, providers.ErrWaiting):
					s.jobs.UpdateSMSForPrompt(job, l.lease.Provider, smsProviderName(l.lease.Provider), l.lease.Number, "waiting_sms", "")
				}
			}
		}
		s.smsMu.Unlock()
		if !owned {
			return
		}
		if stateChanged {
			_ = s.saveSMSLease(id, l)
			if pool, ok := l.provider.(*providers.CustomPool); ok {
				_ = s.saveCustomSMSPool(pool)
			}
		}
		if code != "" {
			rejected := false
			s.smsMu.Lock()
			if s.smsLeases[id] == l && !s.smsTrashing[id] && l.generation == generation && l.pendingCode == code {
				if s.jobs.InputAutomaticSMSForPrompt(id, code, job) {
					s.jobs.UpdateSMSForAttempt(l.owner, l.lease.Provider, smsProviderName(l.lease.Provider), &l.lease.Number, "submitted", "")
				} else {
					if current, exists := s.jobs.Get(id); !exists || !current.PhoneRetryRequired {
						delete(l.seen, code)
					}
					l.pendingCode = ""
					l.submitted = false
					rejected = true
				}
			}
			s.smsMu.Unlock()
			if rejected {
				_ = s.saveSMSLease(id, l)
			}
		}

	}
}

// syncSMSPhoneRetry uses canonical manager state, not queued event order. The
// paused lease remains owned, but no pending OTP or provider poll can resume
// until a successful protocol event explicitly clears the marker.
func (s *Server) syncSMSPhoneRetry(id string, l *smsLease, job *jobs.Job) bool {
	s.smsMu.Lock()
	if s.smsLeases[id] != l || s.smsTrashing[id] {
		s.smsMu.Unlock()
		return true
	}
	changed := false
	if job.PhoneRetryRequired {
		if !l.retryPaused || l.pendingCode != "" {
			l.retryPaused = true
			l.pendingCode = ""
			l.submitted = false
			l.generation++
			if l.pollCancel != nil {
				l.pollCancel()
			}
			s.jobs.UpdateSMSForPrompt(job, l.lease.Provider, smsProviderName(l.lease.Provider), l.lease.Number, "error", "手机号请求已暂停，请手动重试、输入验证码或更换号码")
			changed = true
		}
	} else if l.retryPaused {
		l.retryPaused = false
		l.pendingCode = ""
		l.submitted = false
		l.pollStopped = false
		l.deadline = time.Time{}
		l.ready = false
		s.jobs.UpdateSMSForPrompt(job, l.lease.Provider, smsProviderName(l.lease.Provider), l.lease.Number, "number_acquired", "")
		changed = true
	}
	s.smsMu.Unlock()
	if changed {
		_ = s.saveSMSLease(id, l)
	}
	return job.PhoneRetryRequired
}

func (s *Server) prepareSMSPhoneInput(id string, lease *smsLease, number string) {
	job, exists := s.jobs.Get(id)
	if exists && job.PhoneRetryRequired && job.CurrentPhone == number && lease.lease.Number == number {
		s.pauseSMSSubmission(id, lease, "r")
		return
	}
	s.finishSMS(id, lease, false, "")
}

func (s *Server) pauseSMSSubmission(id string, selected *smsLease, value string) {
	s.smsMu.Lock()
	l := s.smsLeases[id]
	if l != selected {
		s.smsMu.Unlock()
		return
	}
	if l != nil {
		l.submitted = true
		l.submittedAt = time.Now().UTC()
		l.pendingCode = ""
		l.generation++
		if value == "r" {
			l.pollStopped = false
			l.ready = false
			l.deadline = time.Time{}
			s.jobs.UpdateSMSForAttempt(l.owner, l.lease.Provider, smsProviderName(l.lease.Provider), &l.lease.Number, "number_acquired", "")
		} else if value != "p" {
			s.jobs.UpdateSMSForAttempt(l.owner, l.lease.Provider, smsProviderName(l.lease.Provider), &l.lease.Number, "manual_submitted", "")
		}
		if value != "r" && value != "p" {
			l.seen[value] = true
			l.pendingCode = value
		}
		if l.pollCancel != nil {
			l.pollCancel()
		}
	}
	s.smsMu.Unlock()
	if l != nil {
		_ = s.saveSMSLease(id, l)
	}
}
func (s *Server) finishSMS(id string, l *smsLease, complete bool, message string) {
	smsPersistenceMu.Lock()
	s.smsMu.Lock()
	if s.smsLeases[id] != l || s.smsTrashing[id] {
		s.smsMu.Unlock()
		smsPersistenceMu.Unlock()
		return
	}
	if s.smsCompleting == nil {
		s.smsCompleting = map[string]bool{}
	}
	s.smsCompleting[id] = true
	defer func() {
		s.smsMu.Lock()
		delete(s.smsCompleting, id)
		s.smsMu.Unlock()
	}()
	l.action = "release"
	if complete {
		l.action = "complete"
	}
	state, persistErr := s.snapshotSMSLocked(id, l)
	delete(s.smsLeases, id)
	l.cancel()
	s.smsMu.Unlock()
	if persistErr == nil {
		_ = s.writeSMSState(state)
	}
	smsPersistenceMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var err error
	status := "idle"
	if complete {
		err = l.provider.Complete(ctx, l.lease)
		status = "completed"
	} else {
		err = l.provider.Release(ctx, l.lease)
		if message != "" {
			status = "error"
		}
	}
	if pool, ok := l.provider.(*providers.CustomPool); ok {
		_ = s.saveCustomSMSPool(pool)
	}
	if err != nil {
		message = "接码订单状态更新未确认，请到接码平台核实；不会在重启后重复提交"
		status = "error"
	} else {
		s.deleteSMSLeaseState(id, l.lease.ID)
	}
	s.smsMu.Lock()
	if s.smsLeases[id] == nil {
		providerID, providerName := l.lease.Provider, smsProviderName(l.lease.Provider)
		var number *string
		if complete {
			number = &l.lease.Number
		}
		if status == "idle" {
			providerID, providerName = "", ""
		}
		s.jobs.UpdateSMSForAttempt(l.owner, providerID, providerName, number, status, message)
	}
	s.smsMu.Unlock()
}
func (s *Server) selectedSMSRelease(id string) func() {
	s.smsMu.Lock()
	l := s.smsLeases[id]
	s.smsMu.Unlock()
	if l == nil {
		return nil
	}
	return func() { s.finishSMS(id, l, false, "") }
}

func (s *Server) releaseSMS(id string) {
	if release := s.selectedSMSRelease(id); release != nil {
		release()
	}
}
func (s *Server) closeSMS() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = s.closeSMSContext(ctx)
}
func (s *Server) closeSMSContext(ctx context.Context) error {
	s.smsMu.Lock()
	s.smsClosed = true
	s.smsShutdownContext = ctx
	s.smsStop()
	s.smsMu.Unlock()
	done := make(chan struct{})
	go func() { s.smsWG.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
