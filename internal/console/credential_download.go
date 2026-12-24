package console

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/cpa"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
)

var (
	errDownloadFormat  = errors.New("下载格式必须为 Sub2API 或 CPA")
	errDownloadEmail   = errors.New("凭证缺少有效的账号邮箱，无法命名下载文件")
	errDownloadData    = errors.New("凭证文件格式不正确，无法下载")
	errDownloadArchive = errors.New("凭证压缩包生成失败")
)

func downloadFormat(r *http.Request) (string, error) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return "", errDownloadFormat
	}
	values, present := query["format"]
	if !present {
		return "", nil
	}
	if len(values) != 1 || (values[0] != jobs.UploadTargetSub2API && values[0] != jobs.UploadTargetCPA) {
		return "", errDownloadFormat
	}
	return values[0], nil
}

type downloadAttachment struct {
	name string
	data []byte
}

func (file downloadAttachment) write(w http.ResponseWriter) {
	contentType := "application/json; charset=utf-8"
	if strings.HasSuffix(file.name, ".zip") {
		contentType = "application/zip"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": file.name}))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(file.data)
}

// An empty format keeps the native file. Explicit Sub2API exports retain any
// saved wrapper extensions and account settings, including vendor JSON numbers.
func credentialAttachment(format, email string, account map[string]any, native []byte) (downloadAttachment, error) {
	name := authmaterial.EmailFilename(email)
	if name == "" {
		return downloadAttachment{}, errDownloadEmail
	}
	switch format {
	case "":
		return downloadAttachment{name, native}, nil
	case jobs.UploadTargetCPA:
		file, err := cpa.BuildDownloadAuthFile(account)
		if errors.Is(err, cpa.ErrUnsupportedAuthorization) {
			return downloadAttachment{}, errors.New("此凭证不兼容 CPA 的 ChatGPT / Codex 格式，请选择 Sub2API")
		}
		if err != nil || file.Filename != name {
			return downloadAttachment{}, errors.New("CPA 格式需要完整且身份一致的 ChatGPT / Codex 凭证")
		}
		return downloadAttachment{name, file.Data}, nil
	case jobs.UploadTargetSub2API:
		envelope := map[string]json.RawMessage{"type": json.RawMessage(`"sub2api-data"`), "version": json.RawMessage("1"), "proxies": json.RawMessage("[]")}
		if len(native) != 0 && json.Unmarshal(native, &envelope) != nil {
			return downloadAttachment{}, errDownloadData
		}
		if _, ok := envelope["exported_at"]; !ok {
			envelope["exported_at"], _ = time.Now().UTC().MarshalJSON()
		}
		account = maps.Clone(account)
		account["name"] = strings.ToLower(strings.TrimSpace(email))
		rows, err := json.Marshal([]map[string]any{account})
		if err != nil {
			return downloadAttachment{}, errDownloadData
		}
		envelope["accounts"] = rows
		data, err := json.Marshal(envelope)
		if err != nil {
			return downloadAttachment{}, errDownloadData
		}
		return downloadAttachment{name, data}, nil
	default:
		return downloadAttachment{}, errDownloadFormat
	}
}

func (s *Server) downloadJob(w http.ResponseWriter, r *http.Request, id string) {
	if !safePathID(id) {
		writeError(w, http.StatusBadRequest, "invalid job id")
		return
	}
	format, err := downloadFormat(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	job, ok := s.jobs.Get(id)
	if !ok {
		writeError(w, http.StatusNotFound, "job not found")
		return
	}
	if err := s.jobs.CheckTOTPExportContext(r.Context(), id); err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	file, err := s.jobDownloadFile(r.Context(), job, format)
	if err != nil {
		status := http.StatusConflict
		if errors.Is(err, errJobExportMissing) {
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return
	}
	if err := s.jobs.CheckTOTPExportContext(r.Context(), id); err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if !job.ResultSaved || !s.downloadStillSaved(job) {
		writeError(w, http.StatusConflict, "当前授权已失效或尚未保存，请重新登录授权后再下载")
		return
	}
	file.write(w)
}

func (s *Server) downloadBatch(w http.ResponseWriter, r *http.Request) {
	format, err := downloadFormat(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var req accountIDsRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	// Only the complete, explicit single-account confirmation replaces the
	// old local GET. Decide from the original scope before deduplication or
	// dropping unsaved rows. The same live checks still authorize the file.
	singleRead := format != "" && len(req.IDs) == 1 && len(req.JobIDs) == 0 && len(req.Accounts) == 1 &&
		req.IDs[0] == req.Accounts[0].ID && *req.Accounts[0].CanDownload
	if !singleRead {
		release := admitConsoleRequest(w, s.maintenance.Enter)
		if release == nil {
			return
		}
		defer release()
	}
	selected, ok := s.resolvePrivateSelection(w, req.IDs, req.Accounts)
	if !ok {
		return
	}
	var saved []*jobs.Job
	for _, job := range selected {
		if err := s.jobs.CheckTOTPExportContext(r.Context(), job.ID); err != nil {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		if job.ResultSaved {
			saved = append(saved, job)
		}
	}
	if len(saved) == 0 {
		writeError(w, http.StatusConflict, "选中的任务里没有已完成的导入文件")
		return
	}
	var file downloadAttachment
	switch {
	case format == "":
		file, err = s.mergedSub2Download(r.Context(), saved)
	case len(saved) == 1:
		file, err = s.jobDownloadFile(r.Context(), saved[0], format)
	default:
		file, err = s.zipCredentialDownloads(r.Context(), saved, format)
	}
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	for _, job := range selected {
		if err := s.jobs.CheckTOTPExportContext(r.Context(), job.ID); err != nil {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
	}
	for _, job := range saved {
		if !s.downloadStillSaved(job) {
			writeError(w, http.StatusConflict, "选中账号的授权已失效，请刷新后重新选择有效授权")
			return
		}
	}
	file.write(w)
}

func (s *Server) downloadStillSaved(job *jobs.Job) bool {
	return job.ResultSaved && s.jobs.MatchesAccountOperation(job)
}

func (s *Server) jobDownloadFile(ctx context.Context, job *jobs.Job, format string) (downloadAttachment, error) {
	data, doc, err := s.readJobExportData(ctx, job)
	if err != nil {
		return downloadAttachment{}, err
	}
	return credentialAttachment(format, job.Email, doc.Accounts[0].(map[string]any), data)
}

// Clients predating format selection consume one merged Sub2API document.
func (s *Server) mergedSub2Download(ctx context.Context, saved []*jobs.Job) (downloadAttachment, error) {
	var accounts, proxies []any
	for _, job := range saved {
		_, doc, err := s.readJobExportData(ctx, job)
		if err != nil {
			return downloadAttachment{}, err
		}
		accounts = append(accounts, doc.Accounts...)
		proxies = append(proxies, doc.Proxies...)
	}
	now := time.Now().UTC()
	name := "sub2api-import-oauth-" + strconv.Itoa(len(accounts)) + "-accounts-" + now.Format("20060102-150405") + ".json"
	if len(accounts) == 1 {
		name = authmaterial.EmailFilename(saved[0].Email)
		if name == "" {
			return downloadAttachment{}, errDownloadEmail
		}
	}
	data, err := json.Marshal(map[string]any{"type": "sub2api-data", "version": 1, "exported_at": now, "proxies": uniqueJSON(proxies), "accounts": accounts})
	if err != nil {
		return downloadAttachment{}, errDownloadData
	}
	return downloadAttachment{name, data}, nil
}

func (s *Server) zipCredentialDownloads(ctx context.Context, saved []*jobs.Job, format string) (downloadAttachment, error) {
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	seen := make(map[string]int, len(saved))
	for _, job := range saved {
		file, err := s.jobDownloadFile(ctx, job, format)
		if err != nil {
			return downloadAttachment{}, err
		}
		seen[file.name]++
		name := file.name
		// Separate repeat authorizations for the same email while retaining
		// the email basename in every extracted file.
		if n := seen[name]; n > 1 {
			name = strconv.Itoa(n) + "/" + name
		}
		header := &zip.FileHeader{Name: name, Method: zip.Deflate}
		header.SetMode(0600)
		entry, err := archive.CreateHeader(header)
		if err != nil {
			return downloadAttachment{}, errDownloadArchive
		}
		if _, err := entry.Write(file.data); err != nil {
			return downloadAttachment{}, errDownloadArchive
		}
	}
	if err := archive.Close(); err != nil {
		return downloadAttachment{}, errDownloadArchive
	}
	return downloadAttachment{"credentials.zip", buffer.Bytes()}, nil
}

func (s *Server) downloadInventoryCredential(w http.ResponseWriter, r *http.Request, id string) {
	format, err := downloadFormat(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid", "error": err.Error()})
		return
	}
	version := r.URL.Query().Get("version")
	if version == "" {
		version = "source"
	}
	if version != "current" && version != "source" {
		inventoryError(w, inventory.ErrInvalid)
		return
	}
	if version == "source" && format != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid", "error": "原始导入材料保留导入时的格式，请下载当前授权以选择格式"})
		return
	}
	material, email, err := s.inventory.DownloadMaterial(r.Context(), id)
	if err != nil {
		inventoryError(w, err)
		return
	}
	var account map[string]any
	var native []byte
	switch {
	case version == "source":
		native, err = material.Export()
	case format == "":
		native = material.Current
	default:
		account, err = material.Account()
	}
	if err != nil {
		inventoryError(w, err)
		return
	}
	file, err := credentialAttachment(format, email, account, native)
	if err != nil {
		code := "download_format_incompatible"
		if errors.Is(err, errDownloadEmail) {
			code = "download_email_missing"
		}
		writeJSON(w, http.StatusConflict, map[string]string{"code": code, "error": err.Error()})
		return
	}
	file.write(w)
}
