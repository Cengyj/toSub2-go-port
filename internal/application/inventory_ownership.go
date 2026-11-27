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
	if repo == nil {
		return
	}
	// Reject an already-owned grant before running an optional model probe.
	// Repeat the ownership check atomically with the local intent at dispatch.
	before := cfg.BeforeAuthorizationSync
	cfg.BeforeAuthorizationSync = func(ctx context.Context, account map[string]any) error {
		if err := repo.CheckLegacyUpload(ctx, account); err != nil {
			return sub2InventoryError(err)
		}
		if before != nil {
			return before(ctx, account)
		}
		return nil
	}
	cfg.StartGrantTransfer = func(ctx context.Context, account map[string]any) (func(error) error, error) {
		finish, err := repo.StartLegacyUpload(ctx, account)
		if err != nil {
			return nil, sub2InventoryError(err)
		}
		return func(uploadErr error) error {
			return sub2InventoryError(finish(legacyUploadOutcome(uploadErr, sub2api.IsMutationOutcomeUnknown)))
		}, nil
	}
	base := cfg.BaseURL
	cfg.LockScopedImport = func() (func() error, error) {
		unlock, err := repo.LockSub2Target()
		return unlock, sub2InventoryError(err)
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
		if i.Target == "sub2api" && i.Instance == instance && i.RemoteID != "" && i.State != "deleted" {
			bound[i.RemoteID] = true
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

func BeginCPAUpload(ctx context.Context, repo *inventory.Repository, base string, account map[string]any, file *cpa.AuthFile) (func(error) error, error) {
	instance, err := InventoryInstance("cpa", base)
	if err != nil {
		return nil, err
	}
	file.ProjectMarker, err = repo.ProjectUploadMarker(ctx, "cpa", instance, account, file.Filename)
	if err != nil {
		return nil, err
	}
	finish, err := repo.StartLegacyUpload(ctx, account)
	if err != nil {
		return nil, err
	}
	return func(uploadErr error) error {
		return finish(legacyUploadOutcome(uploadErr, cpa.IsMutationOutcomeUnknown))
	}, nil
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
