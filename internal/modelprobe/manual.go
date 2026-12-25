package modelprobe

import (
	"context"
	"encoding/xml"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/net/html"

	"tosub2-go-port/internal/protocol"
)

const PelicanTask = "pelican-svg"

// PelicanTimeoutSeconds allows the full drawing to complete, independently of
// the shorter timeout configured for the scored candy probe.
const PelicanTimeoutSeconds = 300

// SSE includes reasoning, deltas and repeated terminal output. This budget is
// separate from the bounded document retained for the sandboxed preview.
const pelicanMaxResponseBytes = 16 << 20

// Match sub2api's built-in animation question and standalone delivery contract.
const PelicanPrompt = `创建一个 HTML，内容是 SVG 绘制一个鹈鹕骑自行车的 2D 动画，你不需要任何测试

所有账号使用相同交付约定：直接返回独立 HTML，不使用 Markdown 代码块或外部依赖。只输出 HTML，不要解释。`

const PelicanMaxDocumentBytes = 2 << 20

var pelicanDocumentFence = regexp.MustCompile("(?is)^```(?:html|svg|xml)?[ \\t]*\\r?\\n(.*)\\r?\\n```$")

type ManualResult struct {
	Model      string    `json:"model"`
	HTML       string    `json:"html"`
	CheckedAt  time.Time `json:"checkedAt"`
	DurationMS int64     `json:"durationMs"`
}

// Pelican generates a visual sample for human review. It does not create a
// reasoning score, a saved quality measurement, or an upload-policy decision.
func (c *Client) Pelican(ctx context.Context, creds protocol.InsightCredentials, opts Options) (ManualResult, error) {
	started := time.Now()
	opts, err := normalizeOptions(opts)
	if err != nil {
		return ManualResult{}, err
	}
	opts.TimeoutSeconds = max(opts.TimeoutSeconds, PelicanTimeoutSeconds)
	text, err := c.inferText(ctx, creds, opts, PelicanPrompt, "Return only the complete standalone HTML animation requested by the user. Use no external dependencies.", pelicanMaxResponseBytes)
	if err != nil {
		return ManualResult{}, err
	}
	document, err := PelicanDocument(text)
	if err != nil {
		return ManualResult{}, withHTTPStatus(err, http.StatusOK)
	}
	return ManualResult{Model: strings.TrimSpace(opts.Model), HTML: document, CheckedAt: time.Now().UTC(), DurationMS: time.Since(started).Milliseconds()}, nil
}

// PelicanDocument validates document boundaries and size; it does not sanitize
// active content. Callers must render it only in a sandboxed, network-disabled
// iframe, never by inserting it into the application's document.
func PelicanDocument(text string) (string, error) {
	bad := func() (string, error) { return "", &Error{Code: "invalid_response"} }
	text = strings.TrimSpace(text)
	if match := pelicanDocumentFence.FindStringSubmatch(text); match != nil {
		text = strings.TrimSpace(match[1])
	}
	if len(text) == 0 || len(text) > PelicanMaxDocumentBytes || !utf8.ValidString(text) || strings.ContainsRune(text, '\x00') {
		return bad()
	}
	if strings.HasPrefix(strings.ToLower(text), "<svg") {
		if completePelicanSVG(text) {
			return text, nil
		}
		return bad()
	}
	z := html.NewTokenizer(strings.NewReader(text))
	opened, closed, doctype := false, false, false
	active := ""
	nodes := 0
	for {
		kind := z.Next()
		if kind == html.ErrorToken {
			if z.Err() != io.EOF || !opened || !closed || active != "" {
				return bad()
			}
			return text, nil
		}
		token := z.Token()
		switch kind {
		case html.CommentToken:
			// The tokenizer repairs an EOF inside a comment. A completed response
			// must still include its closing delimiter, even after </html>.
			if raw := string(z.Raw()); strings.HasPrefix(raw, "<!--") && !strings.HasSuffix(raw, "-->") && !strings.HasSuffix(raw, "--!>") {
				return bad()
			}
			continue
		case html.DoctypeToken:
			if opened || closed || doctype || strings.ToLower(token.Data) != "html" || len(token.Attr) != 0 {
				return bad()
			}
			doctype = true
		case html.TextToken:
			if (!opened || closed) && strings.TrimSpace(token.Data) != "" {
				return bad()
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			nodes++
			if closed || nodes > 50000 || !opened && token.Data != "html" {
				return bad()
			}
			if token.Data == "html" {
				if opened || kind == html.SelfClosingTagToken {
					return bad()
				}
				opened = true
			}
			if token.Data == "script" || token.Data == "style" {
				if active != "" || kind == html.SelfClosingTagToken {
					return bad()
				}
				active = token.Data
			}
		case html.EndTagToken:
			if !opened || closed {
				return bad()
			}
			if token.Data == active {
				active = ""
			}
			if token.Data == "html" {
				if active != "" {
					return bad()
				}
				closed = true
			}
		}
	}
}

func completePelicanSVG(text string) bool {
	dec := xml.NewDecoder(strings.NewReader(text))
	depth, roots, nodes := 0, 0, 0
	for {
		token, err := dec.Token()
		if err == io.EOF {
			return roots == 1 && depth == 0
		}
		if err != nil {
			return false
		}
		switch token := token.(type) {
		case xml.StartElement:
			depth++
			nodes++
			if depth > 128 || nodes > 50000 {
				return false
			}
			if depth == 1 {
				roots++
				if roots != 1 || token.Name.Local != "svg" || token.Name.Space != "" && token.Name.Space != "http://www.w3.org/2000/svg" {
					return false
				}
			}
		case xml.EndElement:
			depth--
		case xml.Directive, xml.ProcInst:
			return false
		case xml.CharData:
			if depth == 0 && strings.TrimSpace(string(token)) != "" {
				return false
			}
		}
	}
}
