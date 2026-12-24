package settings

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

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
	for key := range cfg.Headers {
		switch strings.ToLower(strings.TrimSpace(key)) {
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
		MailRequest
		HeadersText string `json:"headersText"`
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		return MailRequest{}, errors.New("邮件请求配置格式无效")
	}
	if headers := strings.TrimSpace(stored.HeadersText); headers != "" {
		stored.Headers = nil // The editable JSON replaces any legacy header map.
		if json.Unmarshal([]byte(headers), &stored.Headers) != nil || stored.Headers == nil {
			return MailRequest{}, errors.New("请求头必须是由字符串组成的 JSON 对象")
		}
	}
	if strings.EqualFold(strings.TrimSpace(stored.Method), http.MethodGet) || strings.TrimSpace(stored.Method) == "" {
		// GET obtains the URL from each account. An inactive POST URL can
		// remain in a saved editor draft after switching request methods.
		stored.URL = ""
	}
	return stored.MailRequest.Normalize()
}
