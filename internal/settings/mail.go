package settings

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/mail"
)

type MailRequest struct {
	Method  string
	URL     string
	Body    string
	Headers map[string]string
}

// A GET preference supplies headers for account URLs. POST preferences
// include a single endpoint and its request body and credentials.
func (cfg MailRequest) MatchesAccount(url, method string) bool {
	if method != "" && !strings.EqualFold(strings.TrimSpace(method), cfg.Method) {
		return false
	}
	return cfg.Method != http.MethodPost || url == "" || strings.TrimSpace(url) == strings.TrimSpace(cfg.URL)
}

func (cfg MailRequest) Normalize() (MailRequest, error) {
	cfg.Method = strings.ToUpper(strings.TrimSpace(cfg.Method))
	if cfg.Method == "" {
		cfg.Method = http.MethodGet
	}
	if cfg.Method != http.MethodGet && cfg.Method != http.MethodPost {
		return cfg, errors.New("邮件请求方式只能是 GET 或 POST")
	}
	if cfg.Method == http.MethodPost && !mail.ValidateURL(cfg.URL) {
		return cfg, errors.New("POST 模式必须填写有效的 HTTP 或 HTTPS 请求 URL")
	}
	if len(cfg.Headers) > 64 {
		return cfg, errors.New("请求头不能超过 64 个")
	}
	seen := make(map[string]bool, len(cfg.Headers))
	for key := range cfg.Headers {
		name := strings.ToLower(strings.TrimSpace(key))
		if name == "" || seen[name] {
			return cfg, errors.New("请求头名称不能为空或重复")
		}
		seen[name] = true
		switch name {
		case "connection", "content-length", "host", "keep-alive", "proxy-authorization", "proxy-connection", "te", "trailer", "transfer-encoding", "upgrade":
			return cfg, errors.New("请求头包含禁止覆盖的传输字段")
		}
	}
	if cfg.Headers == nil {
		cfg.Headers = map[string]string{}
	}
	return cfg, nil
}

func ParseMailRequest(raw json.RawMessage) (MailRequest, error) {
	var stored struct {
		Method      string `json:"method"`
		URL         string `json:"url"`
		Body        string `json:"body"`
		HeadersText string `json:"headersText"`
	}
	var fields map[string]json.RawMessage
	if authmaterial.DecodeMetadata(raw, &stored) != nil || json.Unmarshal(raw, &fields) != nil || fields == nil {
		return MailRequest{}, errors.New("邮件请求配置格式无效")
	}
	for key, value := range fields {
		if string(value) == "null" {
			return MailRequest{}, errors.New("邮件请求配置字段不能为空值")
		}
		switch key {
		case "method", "url", "body", "headersText":
		default:
			return MailRequest{}, errors.New("邮件请求配置字段无效，请使用当前控制台重新保存")
		}
	}
	cfg := MailRequest{Method: stored.Method, URL: stored.URL, Body: stored.Body}
	if headers := strings.TrimSpace(stored.HeadersText); headers != "" {
		var entries map[string]*string
		if authmaterial.ValidateUnambiguousJSON([]byte(headers)) != nil || json.Unmarshal([]byte(headers), &entries) != nil || entries == nil {
			return MailRequest{}, errors.New("请求头必须是由字符串组成的 JSON 对象")
		}
		cfg.Headers = make(map[string]string, len(entries))
		for key, value := range entries {
			if value == nil {
				return MailRequest{}, errors.New("请求头必须是由字符串组成的 JSON 对象")
			}
			cfg.Headers[key] = *value
		}
	}
	if strings.EqualFold(strings.TrimSpace(stored.Method), http.MethodGet) || strings.TrimSpace(stored.Method) == "" {
		// GET obtains the URL from each account. An inactive POST URL can
		// remain in a saved editor draft after switching request methods.
		cfg.URL = ""
	}
	return cfg.Normalize()
}
