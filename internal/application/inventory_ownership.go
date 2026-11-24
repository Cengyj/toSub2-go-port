package application

import (
	"context"
	"errors"
	"net"
	"net/url"
	"strings"
	"tosub2-go-port/internal/cpa"
	"tosub2-go-port/internal/inventory"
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
	cfg.BeforeGrantTransfer = repo.BeginLegacyUpload
	base := cfg.BaseURL
	if repo != nil {
		cfg.LockScopedImport = repo.LockSub2Target
	}
	cfg.BeforeScopedImport = func(ctx context.Context, _ map[string]any) error {
		instance, err := InventoryInstance("sub2api", base)
		if err != nil {
			return err
		}
		owned, err := repo.HasScopedImportConflict(ctx, instance)
		if err != nil {
			return errors.New("库存归属记录不可读取，请核实后再同步")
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

func BeginCPAUpload(ctx context.Context, repo *inventory.Repository, base string, account map[string]any, file *cpa.AuthFile) error {
	if err := repo.BeginLegacyUpload(ctx, account); err != nil {
		return err
	}
	instance, err := InventoryInstance("cpa", base)
	if err != nil {
		return err
	}
	file.ProjectMarker, err = repo.ProjectUploadMarker(ctx, "cpa", instance, account, file.Filename)
	return err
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
