package console

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"

	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/maintenance"
	"tosub2-go-port/internal/replenish"
)

// accountSourceHooks exposes real account preparation to the unified run.
// The run owns target capacity, source ordering and the only remote create.
func (s *Server) accountSourceHooks() *replenish.AccountSourceHooks {
	return &replenish.AccountSourceHooks{
		Available: s.poolAccountSourceAvailable, Candidates: s.poolAccountCandidates,
		Prepare: s.preparePoolAccount, Inspect: s.inspectPoolAccount, Confirm: s.confirmPoolAccount,
		Inactive: s.inactivePoolAccount, Acquire: s.acquirePoolAccount,
	}
}

// Only a published v3 policy includes accounts in replenishment. Manual
// work remains independent of the automatic master switch. The service still
// confirms the durable policy and connection under the target lease.
func (s *Server) poolAccountSourceAvailable() bool {
	gate, snapshot := s.poolMonitorGate.Load(), s.poolSnapshot.Load()
	return gate != nil && gate.Pipeline && gate.Target != "" && snapshot != nil && snapshot.confirmed && snapshot.settings.Version == 3
}

func (s *Server) checkPoolAccountSource(ctx context.Context, request replenish.AccountSourceRequest) error {
	if ctx == nil {
		return jobs.ErrAutomaticChildInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.jobs == nil || s.inventory == nil || s.replenish == nil || s.quality == nil || request.OperationID == "" || request.PolicyRevision < 0 || request.ConfigRevision == "" || request.BaseURL == "" || request.Target != "sub2api" && request.Target != "cpa" {
		return jobs.ErrAutomaticChildInvalid
	}
	connection := s.inventoryConnection(request.Target)
	if !connection.Configured || connection.Revision != request.ConfigRevision || connection.BaseURL != request.BaseURL {
		return jobs.ErrAutomaticChildChanged
	}
	return nil
}

func accountSourceCandidate(job *jobs.Job) replenish.AccountCandidate {
	return replenish.AccountCandidate{SourceID: "account:" + job.ID, AccountID: job.ID, JobID: job.ID, Email: job.Email, OperationAt: job.LastOperationAt, AuthorizationID: job.OAuthResultID}
}

// Replenishment can start a newly imported account. Its material requirements
// are independent of 401 repair's historical fully-automated-login condition.
func (s *Server) poolAccountLoginEligible(ctx context.Context, job *jobs.Job) bool {
	if job == nil || job.LastOperationAt.IsZero() || job.AuthorizationMethod != jobs.AuthorizationMethodChatGPT ||
		job.AutoRepairBlocked || job.AutoRepairSyncPaused || job.RecoveryPaused || job.SecurityCheckRequired || totpRecoveryBlocked(job) ||
		job.TOTPWorkflowStatus == "running" || job.TOTPWorkflowStatus == "pending" || job.Status == jobs.StatusQueued || jobs.IsActiveStatus(job.Status) {
		return false
	}
	input, ok := s.jobs.InputCopy(job.ID)
	if !ok {
		return false
	}
	password, _ := input["password"].(string)
	mail, _ := input["mailApiUrl"].(string)
	totp, _ := input["totpSecret"].(string)
	proxy, _ := input["proxyUrl"].(string)
	saved, err := s.jobs.LoadCredentialsContext(ctx, job.ID)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false
	}
	password, mail, totp, proxy = firstNonEmpty(password, saved.Password), firstNonEmpty(mail, saved.MailAPIURL), firstNonEmpty(totp, saved.TOTPSecret), firstNonEmpty(proxy, saved.ProxyURL)
	if password == "" && mail == "" ||
		(job.HasPassword || job.LastAuthRequirements["password"]) && password == "" ||
		job.LastAuthRequirements["emailOtp"] && mail == "" ||
		(job.HasTOTPKey || job.TOTPKnownEnabled || job.LastAuthRequirements["mfa"]) && totp == "" || job.ProxyConfigured && proxy == "" {
		return false
	}
	return s.quality.CheckAccountLoginTransfer(ctx, job.ID, s.inventory.CheckReplenishmentLogin) == nil
}

func (s *Server) poolAccountCandidates(ctx context.Context, request replenish.AccountSourceRequest) ([]replenish.AccountCandidate, error) {
	if err := s.checkPoolAccountSource(ctx, request); err != nil {
		return nil, err
	}
	blocked, err := s.replenish.AccountSourceBlocklist(ctx)
	if err != nil {
		return nil, err
	}
	accounts := s.jobs.ReplenishmentAccounts(request.Target)
	out := make([]replenish.AccountCandidate, 0)
	for _, account := range accounts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if strings.TrimSpace(account.Email) == "" || request.SkipAccount(account.ID, account.Email) {
			continue
		}
		if blocked[account.ID] || blocked["account:"+account.ID] || account.Executing || account.RecoveryBlocked || account.Status == jobs.StatusQueued || jobs.IsActiveStatus(account.Status) || account.AuthorizationMethod != jobs.AuthorizationMethodChatGPT {
			continue
		}
		job, exists := s.jobs.Get(account.ID)
		if !exists || !s.poolAccountLoginEligible(ctx, job) {
			continue
		}
		out = append(out, accountSourceCandidate(job))
		if request.Limit > 0 && len(out) >= request.Limit {
			break
		}
	}
	return out, nil
}

func poolAccountRef(request replenish.AccountSourceRequest, childID string) jobs.AutomationRef {
	return jobs.AutomationRef{CycleID: request.OperationID, ChildID: childID, Purpose: jobs.AutomaticPurposeReplenishAccount,
		Target: request.Target, ConfigRevision: request.ConfigRevision, PolicyRevision: request.PolicyRevision}
}

func poolAccountPreparation(candidate replenish.AccountCandidate, state jobs.AutomaticChildState) replenish.AccountPreparation {
	return replenish.AccountPreparation{Candidate: candidate, ChildID: state.Ref.ChildID, JobID: state.JobID, OperationAt: state.OperationAt,
		Status: state.Status, Settled: state.ConfirmedTerminal(),
		ExecutionDone: state.ExecutionDone, PersistenceConfirmed: state.PersistenceConfirmed,
		AuthorizationSaved: state.AuthorizationSaved && state.ExecutionDone && state.PersistenceConfirmed, AuthorizationID: state.OAuthResultID,
		NeedsReview: state.NeedsReview || state.ExecutionDone && !state.PersistenceConfirmed, Code: state.Code}
}

func validPoolAccountChild(p replenish.AccountPreparation) bool {
	return p.JobID != "" && p.ChildID != "" && p.JobID == p.Candidate.JobID &&
		p.Candidate.AccountID == p.JobID && p.Candidate.SourceID == "account:"+p.JobID
}

// Inspect is local observation, including after a connection or policy change.
// It cannot create a missing admission receipt or reopen a finished child.
func (s *Server) inspectPoolAccount(ctx context.Context, request replenish.AccountSourceRequest, prepared replenish.AccountPreparation) (replenish.AccountPreparation, error) {
	if ctx == nil || s.jobs == nil || !validPoolAccountChild(prepared) {
		return replenish.AccountPreparation{}, jobs.ErrAutomaticChildInvalid
	}
	state, err := s.jobs.AutomaticChild(ctx, poolAccountRef(request, prepared.ChildID))
	if err != nil {
		return replenish.AccountPreparation{}, err
	}
	if state.JobID != prepared.JobID {
		return replenish.AccountPreparation{}, jobs.ErrAutomaticChildChanged
	}
	return poolAccountPreparation(prepared.Candidate, state), nil
}

// Confirm may publish only a completed worker's local receipt. A missing
// admission is never a reason to enter the preparation path again.
func (s *Server) confirmPoolAccount(ctx context.Context, request replenish.AccountSourceRequest, prepared replenish.AccountPreparation) (replenish.AccountPreparation, error) {
	if ctx == nil || s.jobs == nil || !validPoolAccountChild(prepared) || !prepared.ExecutionDone || prepared.PersistenceConfirmed {
		return replenish.AccountPreparation{}, jobs.ErrAutomaticChildInvalid
	}
	state, err := s.jobs.ConfirmAutomaticChild(ctx, poolAccountRef(request, prepared.ChildID))
	if err != nil {
		return replenish.AccountPreparation{}, err
	}
	if state.JobID != prepared.JobID {
		return replenish.AccountPreparation{}, jobs.ErrAutomaticChildChanged
	}
	return poolAccountPreparation(prepared.Candidate, state), nil
}

func (s *Server) inactivePoolAccount(ctx context.Context, request replenish.AccountSourceRequest, prepared replenish.AccountPreparation) (bool, error) {
	if ctx == nil || s.jobs == nil || !validPoolAccountChild(prepared) {
		return false, jobs.ErrAutomaticChildInvalid
	}
	return s.jobs.AutomaticChildInactive(ctx, poolAccountRef(request, prepared.ChildID))
}

// A context check can stop the first preparation before Queue is called.
// Never apply this to confirmation or recovery of an existing child.
func beforePoolAdmission(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return errors.Join(replenish.ErrAccountNotStarted, err)
	}
	return err
}

func (s *Server) preparePoolAccount(ctx context.Context, request replenish.AccountSourceRequest, candidate replenish.AccountCandidate, childID string) (replenish.AccountPreparation, error) {
	if err := s.checkPoolAccountSource(ctx, request); err != nil {
		if errors.Is(err, jobs.ErrAutomaticChildChanged) {
			return replenish.AccountPreparation{}, errors.Join(replenish.ErrAccountNotStarted, replenish.ErrRevision, err)
		}
		return replenish.AccountPreparation{}, beforePoolAdmission(err)
	}
	if candidate.JobID == "" || candidate.SourceID != "account:"+candidate.JobID || candidate.AccountID != candidate.JobID || candidate.OperationAt.IsZero() {
		return replenish.AccountPreparation{}, jobs.ErrAutomaticChildInvalid
	}
	prepared, err := s.inspectPoolAccount(ctx, request, replenish.AccountPreparation{Candidate: candidate, ChildID: childID, JobID: candidate.JobID})
	if err == nil {
		if prepared.ExecutionDone && !prepared.PersistenceConfirmed {
			return s.confirmPoolAccount(ctx, request, prepared)
		}
		return prepared, nil
	}
	if !errors.Is(err, jobs.ErrAutomaticChildNotFound) {
		return replenish.AccountPreparation{}, beforePoolAdmission(err)
	}
	blocked, err := s.replenish.AccountSourceBlocked(ctx, candidate.SourceID, candidate.JobID)
	if err != nil {
		return replenish.AccountPreparation{}, beforePoolAdmission(err)
	}
	if blocked {
		return replenish.AccountPreparation{}, errors.Join(replenish.ErrAccountNotStarted, inventory.ErrGrantOwned)
	}
	job, exists := s.jobs.FindByEmail(candidate.Email)
	if !exists || job.ID != candidate.JobID || job.Email != candidate.Email || !job.LastOperationAt.Equal(candidate.OperationAt) || job.OAuthResultID != candidate.AuthorizationID || !s.poolAccountLoginEligible(ctx, job) {
		return replenish.AccountPreparation{}, errors.Join(replenish.ErrAccountNotStarted, jobs.ErrAutomaticChildChanged, ctx.Err())
	}
	state, err := s.jobs.QueueAutomaticChild(ctx, jobs.AutomaticChildRequest{Ref: poolAccountRef(request, childID), JobID: candidate.JobID, Backend: request.BaseURL, DeferUpload: true,
		ExpectedOperationAt: candidate.OperationAt, ExpectedOAuthResultID: candidate.AuthorizationID,
		Values: map[string]any{"uploadAfterRelogin": false, "uploadAfterTotp": false, "resetTotp": false}})
	if errors.Is(err, jobs.ErrAutomaticChildNotAdmitted) && !errors.Is(err, jobs.ErrAutomaticChildStorage) {
		switch {
		case !state.Admitted && state.ConfirmedTerminal():
			err = nil // a durable refusal is a real child outcome
		case state == (jobs.AutomaticChildState{}):
			// These checks precede the first admission write. Contention
			// for the child ID itself can have a different owner.
			switch {
			case errors.Is(err, jobs.ErrAdmissionPaused), errors.Is(err, maintenance.ErrPaused):
				return replenish.AccountPreparation{}, errors.Join(replenish.ErrAccountNotStarted, replenish.ErrPaused, err)
			case errors.Is(err, jobs.ErrAutomaticChildChanged), errors.Is(err, jobs.ErrAccountQueryBusy):
				return replenish.AccountPreparation{}, errors.Join(replenish.ErrAccountNotStarted, err)
			}
			return replenish.AccountPreparation{}, beforePoolAdmission(err)
		}
	}
	return poolAccountPreparation(candidate, state), err
}

func (s *Server) acquirePoolAccount(ctx context.Context, request replenish.AccountSourceRequest, prepared replenish.AccountPreparation) (*replenish.AccountGrantLease, error) {
	if err := s.checkPoolAccountSource(ctx, request); err != nil {
		return nil, err
	}
	if !validPoolAccountChild(prepared) || !prepared.Settled || !prepared.AuthorizationSaved || prepared.NeedsReview || prepared.AuthorizationID == "" || prepared.OperationAt.IsZero() {
		return nil, jobs.ErrAutomaticChildChanged
	}
	if prepared.AuthorizationID == prepared.Candidate.AuthorizationID {
		return nil, errors.Join(jobs.ErrAutomaticChildChanged, replenish.ErrAccountAuthorizationUnconfirmed)
	}
	ref := poolAccountRef(request, prepared.ChildID)
	currentChild := func() error {
		state, err := s.jobs.AutomaticChild(ctx, ref)
		if err != nil {
			return err
		}
		if state.JobID != prepared.JobID || !state.OperationAt.Equal(prepared.OperationAt) || state.OAuthResultID != prepared.AuthorizationID || !state.Admitted || !state.ConfirmedTerminal() || !state.AuthorizationSaved {
			return jobs.ErrAutomaticChildChanged
		}
		job, exists := s.jobs.FindByEmail(prepared.Candidate.Email)
		if !exists || job.ID != prepared.JobID {
			// A settled receipt still belongs to the original child. An
			// identity conflict precludes delivery only for this candidate.
			return errors.Join(jobs.ErrAutomaticChildChanged, inventoryremote.ErrConflict)
		}
		if job.Automation != ref || job.Email != prepared.Candidate.Email || !job.LastOperationAt.Equal(prepared.OperationAt) || job.OAuthResultID != prepared.AuthorizationID {
			return jobs.ErrAutomaticChildChanged
		}
		return nil
	}
	authorization, err := s.quality.AcquirePreparedAccount(ctx, prepared.JobID, prepared.OperationAt, prepared.AuthorizationID, currentChild)
	if err != nil {
		// A query can take this email after the child settles. Only plain
		// contention is candidate-local; lock or storage failures stop the run.
		if err == jobs.ErrAccountQueryBusy {
			return nil, errors.Join(replenish.ErrBusy, err)
		}
		if errors.Is(err, application.ErrInsightGrantIdentity) {
			return nil, errors.Join(replenish.ErrAccountAuthorizationUnconfirmed, err)
		}
		return nil, err
	}
	repository := s.inventory
	preparer, ok := s.inventoryConnection(request.Target).Adapter.(inventoryremote.AccountPreparer)
	if !ok {
		authorization.Release()
		return nil, jobs.ErrAutomaticChildChanged
	}
	if err := repository.CheckReplenishmentUpload(ctx, authorization.Account); err != nil {
		authorization.Release()
		return nil, err
	}
	validate := func() error {
		if s.inventory != repository {
			return jobs.ErrAutomaticChildChanged
		}
		if err := s.checkPoolAccountSource(ctx, request); err != nil {
			return err
		}
		return authorization.Validate()
	}
	var mu sync.Mutex
	var finish func(inventory.LegacyUploadOutcome) error
	var qualityGuard func() error
	var completionErr error
	var completionDelivery replenish.AccountDelivery
	released, completed := false, false
	lease := &replenish.AccountGrantLease{Account: authorization.Account, ExpiresAt: authorization.ExpiresAt, Validate: validate}
	lease.Quality = func(ctx context.Context, admission func() error) (func() error, error) {
		if err := validate(); err != nil {
			return nil, err
		}
		if err := repository.CheckReplenishmentUpload(ctx, authorization.Account); err != nil {
			return nil, err
		}
		guard, err := authorization.Quality(ctx, func() error {
			if err := validate(); err != nil {
				return err
			}
			if admission != nil {
				return admission()
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		mu.Lock()
		defer mu.Unlock()
		if released || completed || finish != nil {
			return nil, jobs.ErrAutomaticChildChanged
		}
		qualityGuard = guard
		return guard, nil
	}
	lease.BeforeSend = func(ctx context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		if released || completed || finish != nil || qualityGuard == nil {
			return jobs.ErrAutomaticChildChanged
		}
		if err := validate(); err != nil {
			return err
		}
		if err := qualityGuard(); err != nil {
			return err
		}
		var err error
		finish, err = repository.StartReplenishmentUpload(ctx, authorization.Account)
		return err
	}
	lease.Complete = func(_ context.Context, delivery replenish.AccountDelivery) error {
		mu.Lock()
		defer mu.Unlock()
		if completed {
			if delivery != completionDelivery {
				return errors.Join(jobs.ErrAutomaticChildChanged, completionErr)
			}
			return completionErr
		}
		if released {
			return jobs.ErrAutomaticChildChanged
		}
		completed = true
		completionDelivery = delivery
		if finish == nil {
			if delivery.Outcome != "not_sent" {
				completionErr = jobs.ErrAutomaticChildChanged
			}
			return completionErr
		}
		outcome := inventory.LegacyUploadUnknown
		expected, dispatchErr := preparer.PrepareAccount(authorization.Account, prepared.ChildID, delivery.Marker)
		if delivery.OperationID != prepared.ChildID || delivery.ParentOperationID != request.OperationID ||
			delivery.PolicyRevision != request.PolicyRevision || delivery.ConfigRevision != request.ConfigRevision ||
			delivery.SourceID != prepared.Candidate.SourceID || delivery.AccountID != prepared.Candidate.AccountID || delivery.JobID != prepared.JobID ||
			delivery.Target != request.Target || delivery.Instance != request.BaseURL || dispatchErr != nil || delivery.Digest != expected.Digest ||
			!strings.EqualFold(delivery.Email, expected.Email) || delivery.UserID != expected.UserID || delivery.WorkspaceID != expected.AccountID ||
			delivery.Outcome == "saved" && (delivery.RemoteID == "" || delivery.UploadedAt.IsZero() || expected.RemoteID != "" && delivery.RemoteID != expected.RemoteID) ||
			delivery.Outcome != "saved" && !delivery.UploadedAt.IsZero() {
			completionErr = jobs.ErrAutomaticChildChanged
		} else {
			switch delivery.Outcome {
			case "saved":
				outcome = inventory.LegacyUploadSaved
			case "not_sent", "rejected":
				outcome = inventory.LegacyUploadRejected
			case "unknown":
			default:
				completionErr = jobs.ErrAutomaticChildChanged
			}
		}
		completionErr = errors.Join(completionErr, finish(outcome))
		finish = nil
		return completionErr
	}
	lease.Release = func() {
		mu.Lock()
		defer mu.Unlock()
		if released {
			return
		}
		released = true
		if finish != nil {
			// A dropped caller is an unknown delivery, never permission to
			// send this grant through the next candidate or source.
			completionErr = errors.Join(completionErr, finish(inventory.LegacyUploadUnknown))
			finish = nil
		}
		authorization.Release()
	}
	return lease, nil
}
