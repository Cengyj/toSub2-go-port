package application

import (
	"cmp"
	"context"
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"

	"tosub2-go-port/internal/cpa"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/sub2api"
)

var ErrInventoryOwned = errors.New("远端资源已由凭证库存管理或有未决派发，请查看凭证管理的关联记录")

// InventoryInstance is the stable management destination used in both live
// ownership checks and persisted resource bindings.
func InventoryInstance(target, base string) (string, error) {
	u, e := url.Parse(strings.TrimSpace(base))
	if e != nil || u.Hostname() == "" {
		return "", errors.New("无法确认目标服务身份")
	}
	u.Scheme = strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port != "" && !(u.Scheme == "https" && port == "443") && !(u.Scheme == "http" && port == "80") {
		u.Host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		u.Host = "[" + host + "]"
	} else {
		u.Host = host
	}
	u.Path = strings.TrimRight(u.Path, "/")
	if target == "cpa" {
		u.Path = strings.TrimSuffix(strings.TrimSuffix(u.Path, "/v0/management"), "/v8/management")
	}
	return u.String(), nil
}

func TrackSub2GrantTransfers(repo *inventory.Repository, cfg *sub2api.Config) {
	trackSub2GrantTransfers(repo, cfg, false)
}

func trackSub2GrantTransfers(repo *inventory.Repository, cfg *sub2api.Config, autoRepair bool) {
	if repo == nil {
		return
	}
	base := cfg.BaseURL
	check := repo.CheckLegacyUpload
	start := func(ctx context.Context, account map[string]any) (func(inventory.LegacyUploadOutcome) error, error) {
		instance, err := InventoryInstance("sub2api", base)
		if err != nil {
			return nil, err
		}
		return repo.StartProjectUpload(ctx, "sub2api", instance, account, "")
	}
	if autoRepair {
		// Manual resubmission is explicit. A repair cannot replay a used
		// token or replace an unresolved transfer for the same identity.
		check, start = repo.CheckAutomaticUpload, repo.StartAutomaticUpload
	}
	// Reject an already-owned grant before running an optional model probe.
	// Repeat the ownership check atomically with the local intent at dispatch.
	before := cfg.BeforeAuthorizationSync
	cfg.BeforeAuthorizationSync = func(ctx context.Context, account map[string]any) error {
		if err := check(ctx, account); err != nil {
			return sub2InventoryError(err)
		}
		if before != nil {
			return before(ctx, account)
		}
		return nil
	}
	cfg.StartGrantTransfer = func(ctx context.Context, account map[string]any) (func(error) error, error) {
		finish, err := start(ctx, account)
		if err != nil {
			return nil, sub2InventoryError(err)
		}
		return func(uploadErr error) error {
			return sub2InventoryError(finish(legacyUploadOutcome(uploadErr, sub2api.IsMutationOutcomeUnknown)))
		}, nil
	}
	cfg.LockScopedImport = func() (func() error, error) {
		unlock, err := repo.LockSub2Target()
		return unlock, sub2InventoryError(err)
	}
	if autoRepair {
		return
	}
	cfg.BeforeScopedImport = func(ctx context.Context, account map[string]any) error {
		// These are the normalized credential fields sent by BuildScopedCodexImport.
		// Access-only grants match by exact token, even with a workspace in the DTO.
		creds, _ := account["credentials"].(map[string]any)
		field := func(key string) string {
			value, _ := creds[key].(string)
			return strings.TrimSpace(value)
		}
		if field("refresh_token") == "" || cmp.Or(field("client_id"), protocol.DefaultCodexClientID) != protocol.DefaultCodexClientID {
			return nil
		}
		instance, err := InventoryInstance("sub2api", base)
		if err != nil {
			return err
		}
		workspace := cmp.Or(field("chatgpt_account_id"), field("account_id"))
		user := cmp.Or(field("chatgpt_user_id"), field("user_id"))
		owned, err := repo.HasScopedImportConflict(ctx, instance, workspace, user)
		if err != nil {
			return sub2InventoryError(err)
		}
		if owned {
			return &sub2api.AuthorizationGateError{Reason: "inventory_binding"}
		}
		return nil
	}
	cfg.ProjectUploadMarker = func(ctx context.Context, account map[string]any, remoteID string) (string, error) {
		instance, err := InventoryInstance("sub2api", base)
		if err != nil {
			return "", err
		}
		return repo.ProjectUploadMarker(ctx, "sub2api", instance, account, remoteID)
	}
}

func sub2InventoryError(err error) error {
	switch {
	case err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
		return err
	case errors.Is(err, inventory.ErrGrantOwned):
		return &sub2api.AuthorizationGateError{Reason: "inventory_grant"}
	case errors.Is(err, inventory.ErrConflict):
		return &sub2api.AuthorizationGateError{Reason: "inventory_busy"}
	default:
		return &sub2api.AuthorizationGateError{Reason: "inventory_storage"}
	}
}

// The scoped importer identifies the updated resource only after committing.
// A different remote client may have rebound a stock row since its upload.
// Report that concrete overlap without changing the confirmed upload outcome.
func Sub2UploadReceiptNotice(ctx context.Context, repo *inventory.Repository, base string, result any) string {
	ids, _ := sub2api.PublicUploadResult(result)["updated_account_ids"].([]int64)
	if repo == nil || len(ids) == 0 {
		return ""
	}
	instance, err := InventoryInstance("sub2api", base)
	if err != nil {
		return "Sub2API 已确认更新，本地未能核对目标绑定"
	}
	items, err := repo.Snapshot(ctx)
	if err != nil {
		return "Sub2API 已确认更新，本地库存绑定暂不可读取"
	}
	bound := make(map[string]bool)
	for _, i := range items {
		for event := range i.TargetUses("sub2api", instance, false) {
			if event.RemoteID != "" {
				bound[event.RemoteID] = true
			}
		}
	}
	var matches []string
	for _, id := range ids {
		key := strconv.FormatInt(id, 10)
		if bound[key] {
			matches = append(matches, "#"+key)
			delete(bound, key)
		}
	}
	if len(matches) == 0 {
		return ""
	}
	return "Sub2API 已更新账号 " + strings.Join(matches, "、") + "。本地库存也关联该编号，请核对远端账号归属。"
}

// UploadCPAAccount holds the item's transfer lease only after the destination
// and final local policy have been checked. Return the network and journal
// results separately: a failed local receipt cannot undo a confirmed POST.
func UploadCPAAccount(ctx context.Context, repo *inventory.Repository, cfg cpa.Config, account map[string]any, file cpa.AuthFile, beforeSend func() error) (attempted bool, uploadErr, receiptErr error) {
	instance, err := InventoryInstance("cpa", cfg.BaseURL)
	if err != nil {
		return false, err, nil
	}
	file.ProjectMarker, err = repo.ProjectUploadMarker(ctx, "cpa", instance, account, file.Filename)
	if err != nil {
		return false, err, nil
	}
	var finish func(inventory.LegacyUploadOutcome) error
	uploadErr = cpa.New(cfg).UploadGuarded(ctx, file, func() error {
		if beforeSend != nil {
			if err := beforeSend(); err != nil {
				return err
			}
		}
		finish, err = repo.StartProjectUpload(ctx, "cpa", instance, account, file.Filename)
		return err
	})
	if finish == nil {
		return false, uploadErr, nil
	}
	return true, uploadErr, finish(legacyUploadOutcome(uploadErr, cpa.IsMutationOutcomeUnknown))
}

// MatchCPARepair verifies the provenance of the listed filename before
// admitting a repair and again before writing back to the same file.
func MatchCPARepair(ctx context.Context, repo *inventory.Repository, base string, account map[string]any, remote cpa.RemoteAuthFile, email, accountID string) (bool, error) {
	if !inventory.ValidProjectMarker(remote.Note) || cpa.IsLegacyAuthFilename(remote.Filename) {
		return remote.MatchesIdentity(email, accountID, ""), nil
	}
	instance, err := InventoryInstance("cpa", base)
	if err != nil {
		return false, err
	}
	marker, err := repo.ExistingProjectUploadMarker(ctx, "cpa", instance, account, remote.Filename)
	return err == nil && remote.MatchesIdentity(email, accountID, marker), err
}

func CheckInventoryOwnership(ctx context.Context, repo *inventory.Repository, target, base, email string, remoteIDs ...string) error {
	if repo == nil {
		return nil
	}
	instance, e := InventoryInstance(target, base)
	if e != nil {
		return e
	}
	owned, e := repo.Owned(ctx, email, target, instance, remoteIDs...)
	if e != nil {
		return errors.New("库存归属记录不可读取，请核实后再同步")
	}
	if owned {
		return ErrInventoryOwned
	}
	return nil
}

func legacyUploadOutcome(err error, unknown func(error) bool) inventory.LegacyUploadOutcome {
	if err == nil {
		return inventory.LegacyUploadSaved
	}
	if unknown(err) {
		return inventory.LegacyUploadUnknown
	}
	return inventory.LegacyUploadRejected
}
