package console

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"tosub2-go-port/internal/accountexpiry"
)

type accountSplit struct{ segments, separators []string }

// All patterns are fixed protocol grammar, never supplied by imported text.
// Compile once: account candidates repeatedly inspect overlapping spans.
var (
	accountHyphens    = regexp.MustCompile(`-+`)
	accountTOTPGroup  = regexp.MustCompile(`(?i)^[A-Z2-7=]{4,8}$`)
	accountDelimiters = []struct {
		name     string
		pattern  *regexp.Regexp
		priority int
	}{
		{"tab", regexp.MustCompile(`\t+`), 80},
		{"pipe", regexp.MustCompile(`\|+`), 70},
		{"colon", regexp.MustCompile(`:{2,}`), 65},
		{"semicolon", regexp.MustCompile(`[;；]+`), 60},
		{"comma", regexp.MustCompile(`[,，]+`), 55},
		{"spaces", regexp.MustCompile(` {2,}`), 40},
		{"repeat", regexp.MustCompile(`#{2,}`), 37},
		{"repeat", regexp.MustCompile(`~{2,}`), 37},
		{"repeat", regexp.MustCompile(`\^{2,}`), 37},
		{"repeat", regexp.MustCompile(`\*{2,}`), 37},
	}
	accountPasswordDelimiters = []*regexp.Regexp{
		regexp.MustCompile(`-{3,4}`), regexp.MustCompile(`\|+`),
		regexp.MustCompile(`:{2,}`), regexp.MustCompile(`[;；]+`),
		regexp.MustCompile(`[,，]+`), regexp.MustCompile(` {2,}`),
	}
)

func (s accountSplit) join(start, end int) string {
	v := s.segments[start]
	for i := start; i < end; i++ {
		v += s.separators[i] + s.segments[i+1]
	}
	return v
}
func splitMatches(line string, positions [][2]int) accountSplit {
	s := accountSplit{}
	cursor := 0
	for _, p := range positions {
		s.segments = append(s.segments, line[cursor:p[0]])
		s.separators = append(s.separators, line[p[0]:p[1]])
		cursor = p[1]
	}
	s.segments = append(s.segments, line[cursor:])
	return s
}
func splitPattern(line string, pattern *regexp.Regexp) accountSplit {
	matches := pattern.FindAllStringIndex(line, -1)
	positions := make([][2]int, len(matches))
	for i, m := range matches {
		positions[i] = [2]int{m[0], m[1]}
	}
	return splitMatches(line, positions)
}
func splitHyphens(line string, width int) accountSplit {
	var positions [][2]int
	for _, m := range accountHyphens.FindAllStringIndex(line, -1) {
		n := m[1] - m[0]
		// In email----password----TOTP, a single literal hyphen can touch
		// either separator. Anchor the split to the email and the final factor.
		if width == 4 && n == 5 && isEmail(line[:m[0]]) && !isTOTPSecret(line[m[1]:]) {
			positions = append(positions, [2]int{m[0], m[0] + 4})
		} else if width == 4 && n == 5 && len(positions) == 1 && isTOTPSecret(line[m[1]:]) {
			positions = append(positions, [2]int{m[1] - 4, m[1]})
		} else if width == 4 && n == 9 && isEmail(line[:m[0]]) && isTOTPSecret(line[m[1]:]) {
			positions = append(positions, [2]int{m[0], m[0] + 4}, [2]int{m[1] - 4, m[1]})
		} else if n == width || (width == 0 && (n == 3 || n == 4)) {
			positions = append(positions, [2]int{m[0], m[1]})
		} else if (width > 0 && n == width*2) || (width == 0 && n >= 6 && n <= 8) {
			a := width
			if a == 0 {
				a = 4
				if n == 6 {
					a = 3
				}
			}
			positions = append(positions, [2]int{m[0], m[0] + a}, [2]int{m[0] + a, m[1]})
		}
	}
	return splitMatches(line, positions)
}

type parseCandidate struct {
	entry             createRequest
	score, recognized int
	ambiguity         bool
}

func candidateSignature(c parseCandidate) string {
	b, _ := json.Marshal(struct {
		Email string
		Input map[string]any
	}{strings.ToLower(c.entry.Email), c.entry.Input})
	return string(b)
}
func smartAccount(line string) (createRequest, error) {
	// A dotted password can make the complete row look like an email address.
	prefix, _, separated := strings.Cut(line, "----")
	if isEmail(line) && !(separated && isEmail(prefix)) {
		return createRequest{Email: strings.TrimSpace(line), Input: map[string]any{}}, nil
	}
	candidates := []parseCandidate{}
	consider := func(s accountSplit, name string, priority int) error {
		c := parseAccountSplit(s, name, priority)
		if c.ambiguity {
			return fmt.Errorf("账号字段存在歧义，请使用 ---- 分隔")
		}
		if c.score > 0 {
			candidates = append(candidates, c)
		}
		return nil
	}
	for _, d := range []struct{ width, priority int }{{4, 110}, {3, 105}, {0, 100}} {
		if err := consider(splitHyphens(line, d.width), "hyphen", d.priority); err != nil {
			return createRequest{}, err
		}
	}
	for _, d := range accountDelimiters {
		if err := consider(splitPattern(line, d.pattern), d.name, d.priority); err != nil {
			return createRequest{}, err
		}
	}
	if len(candidates) == 0 {
		return createRequest{}, fmt.Errorf("无法识别独立邮箱和账号字段")
	}
	sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].score > candidates[j].score })
	best := candidates[0]
	for _, c := range candidates[1:] {
		if c.recognized == best.recognized && candidateSignature(c) != candidateSignature(best) {
			return createRequest{}, fmt.Errorf("字段分隔方式存在歧义，请使用 ---- 分隔")
		}
	}
	// Only trim for delimiter detection. Preserve outer whitespace in the result.
	password, _ := best.entry.Input["password"].(string)
	if trimmed := strings.TrimSpace(password); trimmed != "" {
		for _, pattern := range accountPasswordDelimiters {
			s := splitPattern(trimmed, pattern)
			if len(s.separators) > 0 {
				for _, part := range s.segments {
					if isHTTPURL(strings.TrimSpace(part)) || isTOTPSecret(part) {
						return createRequest{}, fmt.Errorf("混用了多种分隔符，请统一使用 ----")
					}
				}
			}
		}
	}
	return best.entry, nil
}
func parseAccountSplit(s accountSplit, name string, priority int) parseCandidate {
	if len(s.separators) == 0 || len(s.segments) > 64 {
		return parseCandidate{}
	}
	values := make([]string, len(s.segments))
	types := make([]string, len(values))
	emailCount := 0
	for i, v := range s.segments {
		values[i] = strings.TrimSpace(v)
		if isEmail(values[i]) {
			emailCount++
		}
	}
	if emailCount > 1 {
		return parseCandidate{ambiguity: true}
	}
	type span struct {
		start, end int
		value      string
	}
	ranges := []span{}
	for i := range values {
		for j := i; j < len(values); j++ {
			v := strings.TrimSpace(s.join(i, j))
			if strings.Count(v, "@") > 1 {
				break
			}
			if isEmail(v) {
				ranges = append(ranges, span{i, j, v})
			}
		}
	}
	eligible := []span{}
	for _, e := range ranges {
		if e.start == e.end {
			eligible = append(eligible, e)
		}
	}
	if len(eligible) == 0 {
		for _, e := range ranges {
			if e.start == 0 {
				eligible = append(eligible, e)
			}
		}
	}
	if len(eligible) == 0 {
		return parseCandidate{}
	}
	sort.SliceStable(eligible, func(i, j int) bool { return len(eligible[i].value) > len(eligible[j].value) })
	email := eligible[0]
	for i := email.start; i <= email.end; i++ {
		types[i] = "email"
	}
	urls := []int{}
	for i, v := range values {
		if types[i] == "" && isHTTPURL(v) {
			urls = append(urls, i)
		}
	}
	if len(urls) > 1 {
		return parseCandidate{}
	}
	if name == "comma" || name == "semicolon" {
		for _, i := range urls {
			for _, j := range []int{i - 1, i + 1} {
				if j >= 0 && j < len(values) && types[j] == "" && values[j] != "" {
					a, b := i, j
					if a > b {
						a, b = b, a
					}
					if isHTTPURL(s.join(a, b)) {
						return parseCandidate{ambiguity: true}
					}
				}
			}
		}
	}
	for _, i := range urls {
		types[i] = "url"
	}
	remaining, totps := []int{}, []int{}
	empty := false
	for i, v := range values {
		if v == "" {
			empty = true
		}
		if types[i] == "" && v != "" {
			remaining = append(remaining, i)
			if isTOTPSecret(v) {
				totps = append(totps, i)
			}
		}
	}
	totp := ""
	if len(totps) == 1 {
		candidate := totps[0]
		followsURL := len(urls) > 0 && urls[0] < candidate
		if len(remaining) > 1 || followsURL || empty {
			types[candidate] = "totp"
			totp = values[candidate]
		}
	} else if len(totps) > 1 {
		if name != "hyphen" || len(s.separators) != 2 || len(values) != 3 || email.start != 0 || email.end != 0 || len(urls) != 0 || len(totps) != 2 || totps[0] != 1 || totps[1] != 2 {
			return parseCandidate{}
		}
		types[2] = "totp"
		totp = values[2]
	}
	if totp == "" && name == "spaces" {
		groups := []span{}
		part := accountTOTPGroup
		for i := range values {
			if types[i] != "" || !part.MatchString(values[i]) {
				continue
			}
			for j := i + 1; j < len(values); j++ {
				if types[j] != "" || !part.MatchString(values[j]) {
					break
				}
				v := s.join(i, j)
				if isTOTPSecret(v) {
					groups = append(groups, span{i, j, v})
				}
			}
		}
		sort.SliceStable(groups, func(i, j int) bool { return groups[i].end-groups[i].start > groups[j].end-groups[j].start })
		if len(groups) > 0 {
			g := groups[0]
			outside := false
			for _, i := range remaining {
				if i < g.start || i > g.end {
					outside = true
				}
			}
			ambiguous := len(groups) > 1 && groups[1].end-groups[1].start == g.end-g.start
			if !ambiguous && (outside || len(urls) > 0 || empty) {
				totp = g.value
				for i := g.start; i <= g.end; i++ {
					types[i] = "totp"
				}
			}
		}
	}
	passwordFields := []int{}
	for i, v := range values {
		if types[i] == "" && (v != "" || s.segments[i] != "") {
			passwordFields = append(passwordFields, i)
		}
	}
	for i := 1; i < len(passwordFields); i++ {
		if passwordFields[i] != passwordFields[i-1]+1 {
			return parseCandidate{}
		}
	}
	password := ""
	if len(passwordFields) > 0 {
		// Whitespace is part of the password. Trimmed values are used only to
		// identify typed fields, never to rewrite an opaque credential.
		password = s.join(passwordFields[0], passwordFields[len(passwordFields)-1])
	}
	if password == "" && len(urls) == 0 && totp == "" {
		return parseCandidate{}
	}
	// Structured legacy imports replace the account's login credentials. Empty
	// values must remain explicit so an OTP-only row clears an older password,
	// TOTP seed, or mailbox body instead of silently preserving it. Bare-email
	// imports return an empty map in smartAccount and keep their old credentials.
	in := map[string]any{"password": "", "totpSecret": "", "mailApiUrl": "", "mailRequestBody": ""}
	recognized := 1 + len(urls)
	score := priority + recognized*1000
	if password != "" {
		in["password"] = password
		score += 100
	}
	if len(urls) > 0 {
		in["mailApiUrl"] = values[urls[0]]
	} else {
		// Clear a previous POST method along with the replaced mailbox body.
		in["mailRequestMethod"] = ""
	}
	if totp != "" {
		in["totpSecret"] = strings.ToUpper(strings.Join(strings.Fields(strings.ReplaceAll(totp, "=", "")), ""))
		recognized++
		score += 1000
	}
	if len(s.separators) > 3 {
		score -= len(s.separators) - 3
	}
	return parseCandidate{entry: createRequest{Email: email.value, Input: in}, score: score, recognized: recognized}
}

// A percent escape or an equals sign alone is common in passwords. Recognize
// only complete structured bodies, inspecting decoded copies, never rewriting input.
func structuredMailBody(s string) bool {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[") {
		return json.Valid([]byte(s))
	}
	if !strings.Contains(s, "=") {
		return false
	}
	mailbox := false
	for field := range strings.SplitSeq(s, "&") {
		key, value, ok := strings.Cut(field, "=")
		if !ok || key == "" || strings.ContainsAny(key, " \t\r\n") {
			return false
		}
		switch strings.ToLower(key) {
		case "mailbox", "mailbox_id":
			mailbox = mailbox || value != ""
		}
	}
	return mailbox
}

func encodedMailBody(v string) bool {
	s := strings.TrimSpace(v)
	if structuredMailBody(s) {
		return true
	}
	if strings.Contains(s, "%") {
		decoded, err := url.QueryUnescape(s)
		return err == nil && structuredMailBody(decoded)
	}
	for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := encoding.DecodeString(s); err == nil {
			return structuredMailBody(string(b))
		}
	}
	return false
}

// Plain opaque text can also be a password. Automatically recognize structured
// mailbox payloads, and allow the user to select POST for ambiguous text.
func hasEncodedMailboxBody(line string) bool {
	fields := strings.Split(line, "----")
	if len(fields) < 2 {
		return false
	}
	found := false
	for _, field := range fields {
		value := strings.TrimSpace(field)
		if isHTTPURL(value) {
			return false
		}
		// A padded Base32 TOTP seed may also look like a form assignment.
		if !isEmail(value) && !mailboxTOTPField(value) && encodedMailBody(value) {
			found = true
		}
	}
	return found
}

func mailboxTOTPField(value string) bool {
	return isTOTPSecret(value) && !strings.Contains(strings.TrimRight(strings.TrimSpace(value), "="), "=")
}

func postMailAccount(line string, explicit bool) (createRequest, error) {
	fields := strings.Split(line, "----")
	email := ""
	remaining := []string{}
	for _, v := range fields {
		if isEmail(strings.TrimSpace(v)) {
			if email != "" {
				return createRequest{}, fmt.Errorf("必须包含一个独立邮箱")
			}
			email = strings.TrimSpace(v)
		} else if v != "" {
			remaining = append(remaining, v)
		}
	}
	if email == "" || len(remaining) == 0 {
		return createRequest{}, fmt.Errorf("缺少邮箱或 POST 请求体")
	}
	in := map[string]any{"password": "", "totpSecret": ""}
	if len(remaining) >= 2 {
		matches := []int{}
		for i, v := range remaining {
			// A form body such as mailbox=synthetic can contain only Base32
			// letters after '=' removal. Padding is valid only at the end;
			// an embedded '=' belongs to the opaque POST body.
			if mailboxTOTPField(v) {
				matches = append(matches, i)
			}
		}
		if len(matches) == 1 {
			i := matches[0]
			in["totpSecret"] = strings.ToUpper(strings.Join(strings.Fields(strings.ReplaceAll(remaining[i], "=", "")), ""))
			remaining = append(remaining[:i], remaining[i+1:]...)
		}
	}
	if len(remaining) > 2 {
		return createRequest{}, fmt.Errorf("无法区分密码和 POST 请求体")
	}
	bodyIndex := len(remaining) - 1
	matches := []int{}
	for i, v := range remaining {
		if encodedMailBody(v) {
			matches = append(matches, i)
		}
	}
	if len(matches) > 1 && !explicit {
		return createRequest{}, fmt.Errorf("多个字段疑似收码请求体，请指定文本格式")
	}
	if len(matches) == 1 {
		bodyIndex = matches[0]
	}
	body := remaining[bodyIndex]
	if len(body) > 65536 {
		return createRequest{}, fmt.Errorf("POST 请求体不能超过64KB")
	}
	in["mailRequestBody"] = body
	for i, v := range remaining {
		if i != bodyIndex {
			in["password"] = v
		}
	}
	return createRequest{Email: email, Input: in}, nil
}
func parseBatchEntries(raw, operation string, common map[string]any, format string) ([]createRequest, error) {
	return parseBatchEntriesAt(raw, operation, common, format, "", time.Now())
}

// Keep one import date for the complete batch, including imports across midnight.
func parseBatchEntriesAt(raw, operation string, common map[string]any, format string, zone string, now time.Time) ([]createRequest, error) {
	if _, err := accountexpiry.Location(zone); err != nil {
		return nil, err
	}
	out := []createRequest{}
	seen := map[string]int{}
	count := 0
	for index, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		line = strings.TrimPrefix(line, "\ufeff")
		if strings.TrimSpace(line) == "" {
			continue
		}
		count++
		if count > 500 {
			return nil, fmt.Errorf("一次最多添加500条任务")
		}
		var entry createRequest
		var err error
		postBody := format == "mail-post" || format != "account" && hasEncodedMailboxBody(line)
		line, expiry, err := accountExpirySuffix(line, postBody, zone, now)
		if err != nil {
			return nil, fmt.Errorf("第%d行%s", index+1, err.Error())
		}
		if postBody && !isEmail(strings.TrimSpace(line)) {
			entry, err = postMailAccount(line, format == "mail-post")
			if err == nil {
				entry.Input["mailApiUrl"] = ""
				entry.Input["mailRequestMethod"] = http.MethodPost
			}
		} else {
			entry, err = smartAccount(line)
		}
		if err != nil {
			return nil, fmt.Errorf("第%d行%s", index+1, err.Error())
		}
		entry.Operation = operation
		merged := map[string]any{}
		for k, v := range common {
			merged[k] = v
		}
		for k, v := range entry.Input {
			merged[k] = v
		}
		if expiry != "" {
			merged["manualExpiresAt"] = expiry
		}
		entry.Input = merged
		key := strings.ToLower(entry.Email)
		if i, exists := seen[key]; exists {
			out[i] = entry
		} else {
			seen[key] = len(out)
			out = append(out, entry)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("请至少输入一行账号信息")
	}
	return out, nil
}

var expirySuffixShape = regexp.MustCompile(`^(?:[0-9]{1,2}[.:/-]|[0-9]{4}[-/])`)

// The new field is explicitly appended after TOTP using ----. Preserve the
// existing flexible credential grammar and never consume a two-field password
// that happens to look like a time. POST mail imports still require their body.
func accountExpirySuffix(line string, postBody bool, zone string, now time.Time) (string, string, error) {
	fields := strings.Split(line, "----")
	if len(fields) < 4 || (postBody && len(fields) < 5) {
		return line, "", nil
	}
	last := strings.TrimSpace(fields[len(fields)-1])
	prior := strings.TrimSpace(fields[len(fields)-2])
	// Split consumes the first four hyphens, leaving a password's trailing
	// hyphen on the factor. Only adjust the date check, never the original row.
	if !postBody && len(fields) == 4 && isEmail(strings.TrimSpace(fields[0])) {
		prior = strings.TrimPrefix(prior, "-")
	}
	emptyTOTP := len(fields) == 4 && prior == "" && isEmail(strings.TrimSpace(fields[0]))
	if !postBody && len(fields) == 4 && isEmail(strings.TrimSpace(fields[0])) && expirySuffixShape.MatchString(last) && !isTOTPSecret(prior) && !emptyTOTP {
		return "", "", fmt.Errorf("到期时间前的 2FA 密钥无效；无密钥时请保留空字段")
	}
	if (!isTOTPSecret(prior) && !emptyTOTP) || !expirySuffixShape.MatchString(last) {
		return line, "", nil
	}
	expiry, err := accountexpiry.ParseManual(last, zone, now)
	if err != nil {
		return "", "", err
	}
	return strings.Join(fields[:len(fields)-1], "----"), expiry.Format(time.RFC3339Nano), nil
}
