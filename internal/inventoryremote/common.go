package inventoryremote

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/mail"
	"regexp"
	"strings"
	"time"

	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/cpa"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/sub2api"
	"tosub2-go-port/internal/transport"
)

// ObservationTTL bounds the age of both live and persisted measurements.
// A provider's own reset can shorten a quota window.
const ObservationTTL = 10 * time.Minute
const whamUsageURL = "https://chatgpt.com/backend-api/wham/usage"
const bindingPrefix = "tosub2-stock-"

var bindingPattern = regexp.MustCompile("^tosub2-stock-[a-f0-9]{64}$")
var operationPattern = regexp.MustCompile("^[a-zA-Z0-9_-]{1,128}$")
var opaqueIDPattern = regexp.MustCompile("^[a-zA-Z0-9_:@|+-]{1,160}$")

type manager struct {
	base    string
	header  http.Header
	client  *http.Client
	timeout time.Duration
}

type observationCheckKey struct{}

// WithObservationCheck lets the controller recompute demand, membership and
// caps from the final listing before creation or Sub2API cleanup.
func WithObservationCheck(ctx context.Context, check func(Observation) error) context.Context {
	return context.WithValue(ctx, observationCheckKey{}, check)
}

func validateObservation(ctx context.Context, o Observation) error {
	if check, ok := ctx.Value(observationCheckKey{}).(func(Observation) error); ok && check != nil {
		if err := check(o); err != nil {
			return errors.Join(ErrUnsent, err)
		}
	}
	return nil
}

type deliveryContextKey struct{}

// WithDeliveryContext lets an automatic target switch cancel read-only preflight.
// A mutation that passes CheckBeforeSend uses the original operation context
// through its one physical attempt so the caller can retain its actual receipt.
func WithDeliveryContext(preflight, delivery context.Context) context.Context {
	return context.WithValue(preflight, deliveryContextKey{}, delivery)
}

type beforeSendKey struct{}

// WithBeforeSend installs the application's final fence. It runs after remote
// preflight and immediately before a single mutation enters the transport.
func WithBeforeSend(ctx context.Context, check func() error) context.Context {
	return context.WithValue(ctx, beforeSendKey{}, check)
}

func CheckBeforeSend(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return errors.Join(ErrUnsent, err)
	}
	if check, ok := ctx.Value(beforeSendKey{}).(func() error); ok && check != nil {
		if err := check(); err != nil {
			return errors.Join(ErrUnsent, err)
		}
	}
	return nil
}

func newManager(base, authHeader, authValue string, timeout time.Duration) manager {
	h := make(http.Header)
	h.Set(authHeader, authValue)
	h.Set("Accept", "application/json")
	h.Set("Cache-Control", "no-cache")
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return manager{base: base, header: h, client: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, timeout: timeout}
}

func managementUnavailable(err error) bool {
	return errors.Is(err, ErrManagementUnauthorized) || errors.Is(err, ErrManagementForbidden) || errors.Is(err, ErrManagementLocked)
}

func managementStatus(status int) error {
	switch status {
	case http.StatusUnauthorized:
		return &HTTPError{status, ErrManagementUnauthorized}
	case http.StatusForbidden:
		return &HTTPError{status, ErrManagementForbidden}
	case http.StatusLocked:
		return &HTTPError{status, ErrManagementLocked}
	}
	return nil
}

// request is a single physical attempt. Transport errors and malformed receipts
// after a write cannot establish a negative acknowledgement.
func (m manager) request(ctx context.Context, method, path string, body []byte, mutation bool, maxBody int64) ([]byte, int, error) {
	if ctx.Err() != nil {
		return nil, 0, errors.Join(ErrUnsent, ctx.Err())
	}
	h := m.header.Clone()
	if body != nil {
		h.Set("Content-Type", "application/json")
	}
	if mutation {
		if err := CheckBeforeSend(ctx); err != nil {
			return nil, 0, err
		}
		if delivery, ok := ctx.Value(deliveryContextKey{}).(context.Context); ok {
			ctx = delivery
		}
	}
	r, err := transport.DoHTTPWithRetry(ctx, m.client, transport.Request{Method: method, URL: m.base + path, Headers: h, Body: body, Timeout: m.timeout, SingleAttempt: true}, maxBody, 0, 0, nil)
	status := 0
	if r != nil {
		status = r.StatusCode
	}
	if refused := managementStatus(status); refused != nil {
		return nil, status, refused
	}
	if err != nil {
		if !mutation {
			return nil, status, ErrIncomplete
		}
		if transport.IsRequestDefinitelyUnsent(err) {
			return nil, status, ErrUnsent
		}
		return nil, status, ErrOutcomeUnknown
	}
	if status < 200 || status >= 300 {
		if !mutation {
			return nil, status, &HTTPError{status, ErrIncomplete}
		}
		return nil, status, &HTTPError{status, ErrOutcomeUnknown}
	}
	return r.Body, status, nil
}

func object(raw []byte) (map[string]any, error) {
	if authmaterial.ValidateUnambiguousJSON(raw) != nil {
		return nil, ErrIncomplete
	}
	var m map[string]any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if d.Decode(&m) != nil || m == nil {
		return nil, ErrIncomplete
	}
	return m, nil
}
func mapping(v any) map[string]any { m, _ := v.(map[string]any); return m }
func str(v any) string             { s, _ := v.(string); return s }
func positiveInt(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, e := n.Int64()
	return i, e == nil && i > 0
}
func instant(v any) time.Time { t, _ := time.Parse(time.RFC3339Nano, str(v)); return t.UTC() }
func hash(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}
func digest(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func safeEmail(s string) string {
	a, e := mail.ParseAddress(s)
	if e != nil || a.Address != s || len(s) > 254 {
		return ""
	}
	return strings.ToLower(s)
}
func safeID(s string) string {
	if !opaqueIDPattern.MatchString(s) || strings.HasPrefix(s, "sk-") || strings.HasPrefix(s, "eyJ") {
		return ""
	}
	return s
}
func quotaID(userID, accountID string) string {
	if userID == "" || accountID == "" {
		return ""
	}
	return hash("openai", protocol.DefaultCodexClientID, userID, accountID)
}
func provedTime(t, now time.Time) bool {
	return !t.IsZero() && !t.After(now.Add(30*time.Second)) && now.Before(t.Add(ObservationTTL))
}
func emptyWindows(status, source string) (Window, Window) {
	w := Window{Status: status, Source: source}
	return w, w
}

// Parse decimal percentages without binary rounding. More precise provider
// percentages are rounded to the nearest basis point exactly once.
func remainingBP(raw any) (int, bool) {
	n, ok := raw.(json.Number)
	if !ok || len(n.String()) > 20 {
		return 0, false
	}
	q, ok := new(big.Rat).SetString(n.String())
	if !ok || q.Sign() < 0 || q.Cmp(big.NewRat(100, 1)) > 0 {
		return 0, false
	}
	q.Sub(big.NewRat(100, 1), q)
	q.Mul(q, big.NewRat(100, 1))
	q.Add(q, big.NewRat(1, 2))
	return int(new(big.Int).Quo(q.Num(), q.Denom()).Int64()), true
}
func boundedWindow(value any, stamp, reset, now time.Time, src string) Window {
	w := Window{Source: src, Status: "missing", UpdatedAt: stamp}
	if value == nil {
		return w
	}
	bp, ok := remainingBP(value)
	if !ok || stamp.IsZero() || stamp.After(now.Add(30*time.Second)) {
		w.Status = "unknown"
		return w
	}
	w.RemainingBP = bp
	w.ValidUntil = stamp.Add(ObservationTTL)
	if !reset.IsZero() && reset.Before(w.ValidUntil) {
		w.ValidUntil = reset
	}
	if !now.Before(w.ValidUntil) {
		w.Status = "stale"
	} else {
		w.Status = "known"
	}
	return w
}

// Redacted remote listings can omit the client. A contradictory explicit
// client must never identify a quota owner or authorize remote cleanup.
func codexGrantClaims(creds, extra map[string]any) (protocol.OAuthExportClaims, bool) {
	claims, err := protocol.InspectCodexExport(creds, extra, "")
	return claims, err == nil
}

func identity(account map[string]any) (email, user, workspace string, ok bool) {
	claims, valid := codexGrantClaims(mapping(account["credentials"]), mapping(account["extra"]))
	if !valid {
		return
	}
	return grantIdentity(account, claims)
}

func grantIdentity(account map[string]any, claims protocol.OAuthExportClaims) (email, user, workspace string, ok bool) {
	creds, extra := mapping(account["credentials"]), mapping(account["extra"])
	meta := claims.Metadata
	email = safeEmail(first(str(creds["email"]), str(extra["email"]), meta.Email))
	workspace = safeID(first(str(creds["chatgpt_account_id"]), str(creds["account_id"]), str(extra["chatgpt_account_id"]), str(extra["account_id"]), meta.ChatGPTAccountID))
	// The general export metadata also falls back to OIDC sub and user_id.
	// These are distinct namespaces from a ChatGPT quota owner. Only combine
	// explicitly named person claims, just as the local inventory does.
	identifiers := []any{creds["chatgpt_user_id"], extra["chatgpt_user_id"]}
	for _, token := range []map[string]any{claims.Access, claims.ID} {
		for _, section := range []map[string]any{token, mapping(token["auth"]), mapping(token["https://api.openai.com/auth"])} {
			identifiers = append(identifiers, section["chatgpt_user_id"])
		}
	}
	for _, raw := range identifiers {
		if raw == nil {
			continue
		}
		id, isString := raw.(string)
		if !isString {
			return "", "", "", false
		}
		if id != "" {
			if safeID(id) == "" || user != "" && id != user {
				return "", "", "", false
			}
			user = id
		}
	}
	return email, user, workspace, email != "" && workspace != ""
}
func first(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
func dispatchIdentity(account map[string]any, op string) (Dispatch, error) {
	if !operationPattern.MatchString(op) {
		return Dispatch{}, ErrIncompatible
	}
	// Both targets require positive client evidence for local uploads.
	claims, err := cpa.InspectAuthFile(account)
	if err != nil {
		return Dispatch{}, ErrIncompatible
	}
	email, user, workspace, ok := grantIdentity(account, claims)
	if !ok || user == "" {
		return Dispatch{}, ErrIncompatible
	}
	return Dispatch{Email: email, UserID: user, AccountID: workspace, Binding: bindingPrefix + hash("stock-dispatch-v1", op)}, nil
}

func accountDispatchIdentity(account map[string]any, op, projectMarker string) (Dispatch, error) {
	if !inventory.ValidProjectMarker(projectMarker) {
		return Dispatch{}, ErrIncompatible
	}
	d, err := dispatchIdentity(account, op)
	if err != nil {
		return Dispatch{}, err
	}
	d.Source, d.Binding = DispatchSourceAccount, projectMarker
	return d, nil
}

func validateDispatch(d Dispatch) bool {
	validBinding := d.Source == "" && bindingPattern.MatchString(d.Binding) || d.Source == DispatchSourceAccount && inventory.ValidProjectMarker(d.Binding)
	return validBinding && d.Digest != "" && d.Digest == digest(d.body) && safeEmail(d.Email) != "" && safeID(d.UserID) != "" && safeID(d.AccountID) != ""
}

// CandidateConflict is the single-candidate check for the final adapter
// preflight and the reference for CandidateIndex. Scope does not narrow duplicate detection.
// Restricted Sub2API rows cannot prove grant identity from a display name.
func CandidateConflict(target, email, user, account string, records []Record) string {
	var member string
	for _, r := range records {
		if user != "" && user == r.UserID && account != "" && account == r.AccountID && email != "" && strings.EqualFold(email, r.Email) {
			return "remote_exists"
		}
		// Full Sub2API rows can identify a member without exposing grant
		// fields. This is only a veto on a create, never ownership evidence.
		mail, veto := r.candidateKeys(target)
		if veto != "" {
			if member == "" {
				member = quotaID(user, account)
			}
			if member == veto {
				return "identity_conflict"
			}
		}
		if r.UserID != "" && r.UserID == user && (account == r.AccountID || r.AccountID == "") ||
			mail != "" && strings.EqualFold(email, mail) ||
			target == "cpa" && r.UserID == "" && r.Email == "" && (r.AccountID == "" || account == r.AccountID) {
			return "identity_conflict"
		}
	}
	return ""
}

func checkCollision(records []Record, d Dispatch) error {
	for _, r := range records {
		if d.Binding == r.Binding || d.Binding == r.ProjectMarker || d.RemoteID != "" && d.RemoteID == r.RemoteID {
			return ErrConflict
		}
	}
	if CandidateConflict("cpa", d.Email, d.UserID, d.AccountID, records) != "" {
		return ErrConflict
	}
	return nil
}
func subReadError(err error) error {
	var response *sub2api.RemoteError
	if errors.As(err, &response) {
		if admission := managementStatus(response.StatusCode); admission != nil {
			return admission
		}
		return &HTTPError{response.StatusCode, ErrIncomplete}
	}
	return ErrIncomplete
}
