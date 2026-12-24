package application

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"tosub2-go-port/internal/accountquality"
	"tosub2-go-port/internal/jobs"
)

// PreparedAccountAuthorization owns an existing account job, its exact issued
// result and the host-wide account lease. It cannot log in, rotate a grant or
// create an inventory item. Keep ownership through remote receipt settlement.
type PreparedAccountAuthorization struct {
	Account   map[string]any                                            `json:"-"`
	ExpiresAt time.Time                                                 `json:"-"`
	Validate  func() error                                              `json:"-"`
	Quality   func(context.Context, func() error) (func() error, error) `json:"-"`
	Release   func()                                                    `json:"-"`
}

// CheckAccountLoginTransfer reads only the committed previous authorization.
// A newly imported account may have no grant. An existing but unreadable grant
// is never treated as proof that there is no pending transfer.
func (c *AccountQualityController) CheckAccountLoginTransfer(ctx context.Context, id string, check func(context.Context, map[string]any) error) error {
	if c == nil || c.manager == nil || check == nil || !ValidObservationSubject(id) {
		return ErrInsightGrantUnavailable
	}
	if _, credential := ParseCredentialSubject(id); credential {
		return ErrInsightGrantUnavailable
	}
	job, ok := c.manager.Get(id)
	if !ok {
		return ErrInsightGrantUnavailable
	}
	for _, name := range []string{".sub2api-import-oauth.json.refresh-grant-recovery.json", ".sub2api-data.json.refresh-grant-recovery.json"} {
		if _, err := os.Lstat(filepath.Join(c.cfg.OutputRoot, id, name)); !errors.Is(err, os.ErrNotExist) {
			return ErrInsightRecoveryPending
		}
	}
	if _, err := os.Lstat(filepath.Join(c.cfg.OutputRoot, id, "sub2api-import-oauth.json")); errors.Is(err, os.ErrNotExist) && !job.ResultSaved {
		return nil
	} else if err != nil {
		return ErrInsightGrantUnavailable
	}
	grant, err := LoadAccountInsightGrant(ctx, c.cfg.OutputRoot, c.manager, id)
	if err != nil {
		return err
	}
	defer grant.Release()
	account, err := preparedAccountMaterial(grant, c.cfg.OutputRoot, id)
	if err != nil {
		return err
	}
	if err := check(grant.Context(), account); err != nil {
		return err
	}
	return grant.Validate()
}

func preparedAccountMaterial(grant *AccountInsightGrant, root, id string) (map[string]any, error) {
	data, err := readInsightGrant(grant.Context(), root, id)
	if err != nil || sha256.Sum256(data) != grant.digest {
		return nil, jobs.ErrAccountQuerySuperseded
	}
	var document struct {
		Accounts []map[string]any `json:"accounts"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if decoder.Decode(&document) != nil || len(document.Accounts) != 1 || !qualityAccountMatches(grant, document.Accounts[0]) {
		return nil, ErrInsightGrantIdentity
	}
	return document.Accounts[0], nil
}

func (c *AccountQualityController) AcquirePreparedAccount(ctx context.Context, id string, operationAt time.Time, authorizationID string, currentChild func() error) (_ *PreparedAccountAuthorization, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if c == nil || c.manager == nil || c.Service == nil || operationAt.IsZero() || authorizationID == "" || currentChild == nil || !ValidObservationSubject(id) {
		return nil, ErrInsightGrantUnavailable
	}
	if _, credential := ParseCredentialSubject(id); credential {
		return nil, ErrInsightGrantUnavailable
	}
	if err := currentChild(); err != nil {
		return nil, err
	}
	grant, err := LoadAccountInsightGrant(ctx, c.cfg.OutputRoot, c.manager, id)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			grant.Release()
		}
	}()
	job := grant.Lease.Job()
	if job == nil || job.ID != id || !job.LastOperationAt.Equal(operationAt) || job.OAuthResultID != authorizationID || job.Status != jobs.StatusSucceeded || !job.ResultSaved || job.AuthorizationMethod != jobs.AuthorizationMethodChatGPT {
		return nil, jobs.ErrAccountQuerySuperseded
	}
	lease, ok := grant.Lease.(*jobs.AccountQueryLease)
	if !ok || !lease.MatchesReplenishExport(grant.digest) {
		return nil, errors.Join(jobs.ErrAutomaticChildChanged, ErrInsightGrantIdentity)
	}
	account, err := preparedAccountMaterial(grant, c.cfg.OutputRoot, id)
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(account)
	if err != nil {
		return nil, ErrInsightGrantUnavailable
	}
	digest := sha256.Sum256(encoded)
	validate := func() error {
		if err := grant.Validate(); err != nil {
			return err
		}
		if err := currentChild(); err != nil {
			return err
		}
		if grant.ExpiresAt != nil && !time.Now().Before(*grant.ExpiresAt) {
			return ErrInsightAuthorizationExpired
		}
		value, err := json.Marshal(account)
		if err != nil || sha256.Sum256(value) != digest {
			return ErrInsightGrantIdentity
		}
		return nil
	}
	if err := validate(); err != nil {
		return nil, err
	}
	prepared := &PreparedAccountAuthorization{Account: account, Validate: validate, Release: grant.Release}
	if grant.ExpiresAt != nil {
		prepared.ExpiresAt = *grant.ExpiresAt
	}
	prepared.Quality = func(ctx context.Context, admission func() error) (func() error, error) {
		if ctx == nil {
			ctx = grant.Context()
		}
		settings, err := c.Service.SettingsContext(ctx)
		if err != nil {
			return nil, err
		}
		guard := func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := validate(); err != nil {
				return err
			}
			if admission != nil {
				if err := admission(); err != nil {
					return err
				}
			}
			current, err := c.Service.SettingsContext(ctx)
			if err != nil {
				return err
			}
			if current.Revision != settings.Revision {
				return accountquality.ErrSuperseded
			}
			return nil
		}
		if err := guard(); err != nil {
			return nil, err
		}
		var probeErr error
		if settings.ChecksBeforeUpload() {
			probeErr = c.checkGrant(ctx, id, grant, account)
		}
		// A policy update can cancel the probe. Recheck the original policy
		// before treating any failure as local to this candidate and falling
		// back to another source under different settings.
		if err := guard(); err != nil {
			return nil, err
		}
		if probeErr != nil {
			return nil, probeErr
		}
		return guard, nil
	}
	return prepared, nil
}
