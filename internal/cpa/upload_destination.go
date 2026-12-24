package cpa

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/protocol"
)

var (
	errFilenameConflict   = errors.New("CPA 已有同名文件，归属或工作区与本次授权不符，已停止覆盖")
	errDestinationUnknown = errors.New("无法确认 CPA 同名文件的当前状态，已停止上传")
)

// CPA's POST replaces any file at the supplied name. Email names can already
// belong to another workspace, an inventory operation or an external uploader.
func (c *Client) checkEmailDestination(ctx context.Context, cfg Config, file AuthFile) error {
	ctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()
	headers := make(http.Header)
	headers.Set("Authorization", "Bearer "+cfg.APIKey)
	body, status, err := ReadAuthFile(ctx, c.http, cfg.BaseURL+"/v0/management/auth-files/download", file.Filename, headers, true)
	if err != nil {
		return err
	}
	switch status {
	case http.StatusNotFound:
		if file.RequireExisting {
			return errDestinationUnknown
		}
		return nil
	case http.StatusOK:
	default:
		return &RemoteError{StatusCode: status}
	}
	var local codexAuth
	var existing map[string]any
	if json.Unmarshal(file.Data, &local) != nil || json.Unmarshal(body, &existing) != nil {
		return errDestinationUnknown
	}
	remote := RemoteAuthFile{Filename: file.Filename, Note: textValue(existing["note"]),
		Email: textValue(existing["email"]), AccountID: textValue(existing["account_id"])}
	if existing["type"] != "codex" || !strings.EqualFold(remote.Email, local.Email) || remote.AccountID != local.AccountID ||
		!remote.MatchesIdentity(local.Email, local.AccountID, local.Note) ||
		protocol.ValidateOAuthExportIdentity(existing, map[string]any{"client_id": protocol.DefaultCodexClientID, "chatgpt_user_id": local.UserID}, local.Email) != nil {
		return errFilenameConflict
	}
	return nil
}

// ReadAuthFile checks one exact CPA filename. A documented business 404 is
// distinct from a missing route. Presence-only callers never read grant bytes.
func ReadAuthFile(ctx context.Context, client *http.Client, endpoint, filename string, headers http.Header, readExisting bool) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+url.Values{"name": {filename}}.Encode(), nil)
	if err != nil {
		return nil, 0, errDestinationUnknown
	}
	req.Header = headers.Clone()
	req.Header.Set("Cache-Control", "no-cache")
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
		return nil, 0, errDestinationUnknown
	}
	defer resp.Body.Close()
	limit := int64(maxAuthFileBytes)
	switch resp.StatusCode {
	case http.StatusOK:
		if !readExisting {
			return nil, resp.StatusCode, nil
		}
	case http.StatusNotFound:
		limit = 1024
	default:
		return nil, resp.StatusCode, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(body)) > limit || authmaterial.ContainsLoginSessionJSON(body) {
		return nil, resp.StatusCode, errDestinationUnknown
	}
	if resp.StatusCode == http.StatusNotFound {
		var missing map[string]any
		if json.Unmarshal(body, &missing) != nil || len(missing) != 1 || missing["error"] != "file not found" {
			return nil, resp.StatusCode, errDestinationUnknown
		}
		return nil, resp.StatusCode, nil
	}
	return body, resp.StatusCode, nil
}
