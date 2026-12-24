package jobs

import (
	"context"
	"errors"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/store"
)

// The output tree is shared even when two commands use different service
// origins. This key protects exactly one mailbox under one physical root.
const accountPublicationOrigin = "https://account-publication.invalid"

// AcquireCLIAccount must precede creation of the standalone job directory.
// Retain the lease through worker shutdown and final output publication.
// Service operations still use their original, origin-specific account locks.
func AcquireCLIAccount(ctx context.Context, root, email string) (func() error, error) {
	key := emailKey(email)
	identity, err := accountlock.DirectoryIdentity(root)
	if err != nil || key == "" {
		return nil, ErrAdmissionPersistence
	}
	unlock, err := accountlock.AcquireShared(accountPublicationOrigin, identity+"/"+key)
	if err != nil {
		return nil, err
	}
	if err := checkCLIAccount(ctx, root, key); err != nil {
		_ = unlock()
		return nil, err
	}
	return unlock, nil
}

// The first CLI invocation may legitimately precede any console deployment.
// Use the same strict metadata and tombstone readers as startup, with no
// recovery, credential access or write to the console's aggregate.
func checkCLIAccount(ctx context.Context, root, key string) error {
	st := &store.Store{Root: root}
	var doc recoveryDocument
	if _, err := st.ReadJSONForUpdate(ctx, "job-meta.json", &doc, MetadataJSONLimit); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrAdmissionPersistence
	}
	version, err := recoveryVersion(doc)
	if err != nil || version == 2 && doc["jobs"][0] != '[' {
		return ErrAdmissionPersistence
	}
	_, _, trashed, err := decodeTrash(doc["trash"], version == 2)
	if err != nil {
		return ErrAdmissionPersistence
	}
	if trashed[key] {
		return ErrAccountInTrash
	}
	return ctx.Err()
}

// Called after reserving the local groups, before hooks or cancellations.
// Nonblocking OS locks make a multi-account request all-or-nothing.
func (m *Manager) claimTrashPublications(ctx context.Context, emails map[string]bool) (func(), error) {
	if m.store == nil {
		return func() {}, nil
	}
	identity, err := accountlock.DirectoryIdentity(m.store.Root)
	if err != nil {
		return nil, TrashCleanupFailure(ErrTrashInspection, err)
	}
	var releases []func() error
	release := func() {
		for _, f := range releases {
			_ = f()
		}
	}
	for key := range emails {
		if err := ctx.Err(); err != nil {
			release()
			return nil, err
		}
		end, err := accountlock.Acquire(accountPublicationOrigin, identity+"/"+key)
		if err != nil {
			release()
			if errors.Is(err, accountlock.ErrBusy) {
				return nil, TrashCleanupFailure(ErrTrashBusy, err)
			}
			return nil, TrashCleanupFailure(ErrTrashInspection, err)
		}
		releases = append(releases, end)
	}
	return release, nil
}
