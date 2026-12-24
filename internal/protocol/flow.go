package protocol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/transport"
)

const DefaultCodexClientID = "app_EMoamEEZ73f0CkXaXp7hrann"
const DefaultCodexRedirectURI = "http://localhost:1455/auth/callback"

// FlowOptions keeps authentication progress in memory. Only an already-issued
// OAuth grant may be written for local export finalization.
type FlowOptions struct {
	AuthorizationMethod                                       string
	OutputMode                                                string
	ChatGPTBase, AuthBase, Email, Password, TOTPSecret, Phone string
	// TOTPFactorID binds the configured seed to the factor that issued or
	// successfully verified it. A displayed/default factor is not that binding.
	TOTPFactorID                      string
	ClientID, RedirectURI, OutputPath string
	WorkspaceID                       string
	AccountName                       string
	Concurrency, Priority             int
	RateMultiplier                    float64
	Input                             func(context.Context, string, string) (string, error)
	Event                             func(stage, status, prompt string)
	// EventData, when configured, receives every event in place of Event.
	// Data contains only explicitly public state, never codes or credentials.
	EventData func(stage, status, prompt string, data map[string]any)
	Sentinel  func(context.Context, string, string, string) (http.Header, error)
	GrantPath string
	SaveGrant func(SavedOAuthGrant) error
	// Profile may contain an authorized account's name and birthdate. When
	// absent, incomplete accounts receive the legacy generated adult profile.
	Profile        map[string]any
	AuthStep       func(requirement string, automatic bool)
	TOTPEnrollment func(context.Context, string, string) error
	// Reset callbacks must durably quarantine the old credential before removal,
	// and save/read back the replacement only after valid activation confirmation.
	TOTPResetBeforeDisable    func(context.Context) error
	TOTPResetPersist          func(context.Context, string, string) error
	TOTPResetBeforeLogout     func(context.Context) error
	LogoutAllDevicesAfterTOTP bool
	// TOTPVerified commits a candidate seed only after the server accepts a
	// code generated from it. Manually entered codes cannot prove that seed.
	TOTPVerified func(context.Context, string) error
	// TOTPFactorVerified records the seed and the exact accepted factor together.
	// When configured, it takes precedence over the legacy TOTPVerified callback.
	TOTPFactorVerified func(context.Context, string, string) error
	// PasswordVerified commits the exact password accepted by the server,
	// including manual input after a rejected stored candidate.
	PasswordVerified func(context.Context, string) error
	// EmailOTPRequested preserves the original request time for mail polling;
	// page navigation and browser challenges can take longer than a poll window.
	EmailOTPRequested func(time.Time)
	// BeforeEmailOTP snapshots existing mailbox candidates before a request
	// can send a new OTP. Waiting for an outstanding OTP in this operation does
	// not take another snapshot.
	BeforeEmailOTP func(context.Context) error
}

type Flow struct {
	Client     *Client
	Options    FlowOptions
	checkpoint *Checkpoint
	web        map[string]any
	deviceID   string
	// Retained only in memory; an accepted password can resolve an interrupted
	// password-add result after the rest of that login has completed.
	verifiedPassword string
	resetCapture     *resetCapture
	resetLog         *resetDiagnostics // display only; never read by mutation/recovery decisions
}
type FlowResult struct {
	Web    map[string]any
	OAuth  map[string]any
	Export Sub2APIOAuthExport
}
type authPayload map[string]any

func NewFlow(client *Client, options FlowOptions) *Flow {
	if client == nil {
		client = NewClient(nil, nil, "")
	}
	if options.ChatGPTBase == "" {
		options.ChatGPTBase = "https://chatgpt.com"
	}
	if options.AuthBase == "" {
		options.AuthBase = "https://auth.openai.com"
	}
	options.ChatGPTBase = strings.TrimRight(options.ChatGPTBase, "/")
	options.AuthBase = strings.TrimRight(options.AuthBase, "/")
	if options.ClientID == "" {
		options.ClientID = DefaultCodexClientID
	}
	if options.RedirectURI == "" {
		options.RedirectURI = DefaultCodexRedirectURI
	}
	_ = ApplyAuthorizationMethod(&options)
	return &Flow{Client: client, Options: options}
}

func (f *Flow) emit(stage, status, prompt string) {
	f.emitData(stage, status, prompt, nil)
}
func (f *Flow) emitData(stage, status, prompt string, data map[string]any) {
	if f.Options.EventData != nil {
		f.Options.EventData(stage, status, prompt, data)
		return
	}
	if f.Options.Event != nil {
		f.Options.Event(stage, status, prompt)
	}
}
func (f *Flow) ask(ctx context.Context, stage, prompt string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	f.emit(stage, "awaiting_input", prompt)
	if f.Options.Input == nil {
		return "", fmt.Errorf("INPUT_REQUIRED: %s", stage)
	}
	v, err := f.Options.Input(ctx, stage, prompt)
	if err != nil {
		return "", err
	}
	// Passwords are opaque credentials: leading/trailing whitespace can be
	// intentional. Codes and phone numbers keep the legacy trimmed input.
	if stage != "password" {
		v = strings.TrimSpace(v)
	}
	if strings.EqualFold(v, "q") {
		return "", errors.New("flow stopped by user")
	}
	f.emit(stage, "running", "")
	return v, nil
}
func (f *Flow) sentinel(ctx context.Context, flow string) (http.Header, error) {
	if f.Options.Sentinel == nil {
		return nil, fmt.Errorf("AUTH_RUNTIME_REQUIRED: dynamic Sentinel token for %s requires the Go authentication runtime", flow)
	}
	h, e := f.Options.Sentinel(ctx, f.Options.AuthBase, f.deviceID, flow)
	if e != nil {
		return nil, e
	}
	if h.Get("Openai-Sentinel-Token") == "" {
		return nil, errors.New("SENTINEL_TOKEN_MISSING: authentication runtime returned no token")
	}
	return h, nil
}
func (f *Flow) recordProgress(stage string, oauth map[string]any) {
	if oauth != nil {
		oauth = payloadCopy(oauth)
		oauth["clientId"], oauth["redirectUri"] = f.Options.ClientID, f.Options.RedirectURI
	}
	f.checkpoint = &Checkpoint{Stage: stage, Web: f.web, OAuth: oauth}
}

// Restore rejects the removed persistent login format without importing it.
func (f *Flow) Restore(any) error { return ErrLoginPersistenceRemoved }

// Run starts a new authorization transaction. Waiting for user input continues
// within this call; no login state or unredeemed code survives the operation.
func (f *Flow) Run(ctx context.Context) (FlowResult, error) {
	if err := ApplyAuthorizationMethod(&f.Options); err != nil {
		return FlowResult{}, err
	}
	if f.Options.OutputMode != "" && f.Options.OutputMode != "sub2api" {
		return FlowResult{}, ErrLoginPersistenceRemoved
	}
	if f.Options.Email == "" {
		return FlowResult{}, errors.New("email is required")
	}
	if err := validateOAuthResultPaths(f.Options); err != nil {
		return FlowResult{}, err
	}
	if err := f.startLoginOperation(ctx); err != nil {
		return FlowResult{}, err
	}
	var oauth map[string]any
	var err error
	for attempt := 0; ; attempt++ {
		if f.Options.AuthorizationMethod == AuthorizationMethodBPS {
			oauth, err = f.RunBPSOAuth(ctx)
		} else {
			f.web, err = f.LoginWeb(ctx)
			if err == nil {
				oauth, err = f.RunOAuth(ctx)
			}
		}
		if err == nil {
			break
		}
		if attempt != 0 || ctx.Err() != nil || !isExpiredSession(err) {
			return FlowResult{}, err
		}
		if err = f.resetExpiredSession(ctx); err != nil {
			return FlowResult{}, err
		}
	}
	if err = ctx.Err(); err != nil {
		return FlowResult{}, err
	}
	cb, err := ParseOAuthCallback(str(oauth["callbackUrl"]), str(oauth["state"]))
	if err != nil {
		return FlowResult{}, err
	}
	tok, err := ExchangeOAuthCode(ctx, f.Client, f.Options.AuthBase, f.Options.ClientID, cb.Code, str(oauth["codeVerifier"]), f.Options.RedirectURI)
	if err != nil {
		return FlowResult{}, err
	}
	// Preserve an issued, one-use grant before honoring cancellation. The
	// receipt excludes Cookie, code, verifier and all login continuation data.
	grant := f.oauthGrant(tok)
	if err = f.saveOAuthGrant(grant); err != nil {
		return FlowResult{}, err
	}
	result, err := FinalizeSavedOAuthGrant(ctx, grant, f.Options)
	if err != nil {
		return FlowResult{}, err
	}
	f.emit("completed", "succeeded", "")
	return result, nil
}

func (f *Flow) auth(ctx context.Context, path string, body any, referer, flow string) (authPayload, error) {
	if referer == "" {
		referer = f.Options.AuthBase + "/"
	}
	var h http.Header
	var err error
	if flow != "" {
		h, err = f.sentinel(ctx, flow)
		if err != nil {
			return nil, err
		}
	}
	h = h.Clone()
	if h == nil {
		h = make(http.Header)
	}
	if token := f.authPageToken(referer); token != "" {
		h.Set("OpenAI-Auth-Page", token)
	}
	var out authPayload
	_, err = f.Client.JSON(ctx, http.MethodPost, f.Options.AuthBase+path, body, RequestOptions{Headers: h, Origin: f.Options.AuthBase, Referer: referer}, &out)
	if failure, ok := err.(*HTTPError); ok && failure.explicitLoginRejection(path) {
		// Keep the generic request observer's error unchanged.
		rejected := *failure
		rejected.LoginRejected = true
		return out, &rejected
	}
	return out, err
}
func (f *Flow) follow(ctx context.Context, raw, referer string) (*transport.FollowResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if f.isCallback(raw) {
		return &transport.FollowResult{FinalURL: raw}, nil
	}
	return f.Client.Follow(ctx, raw, RequestOptions{Referer: referer, StopAt: f.isCallback})
}
func (f *Flow) continueFlow(ctx context.Context, p authPayload) (string, error) {
	if isEmailVerification(p) {
		return "", unconfirmedEmailResult()
	}
	raw := continuation(p)
	if raw == "" {
		return "", errors.New("AUTH_CONTINUE_MISSING: no continuation URL")
	}
	r, e := f.follow(ctx, raw, "")
	if e != nil {
		return "", e
	}
	if f.isLoginURL(r.FinalURL) {
		return "", expiredSession("AUTH_LOGIN_REQUIRED")
	}
	if pathOf(r.FinalURL) == emailVerificationPath {
		return "", unconfirmedEmailResult()
	}
	return r.FinalURL, nil
}
func (f *Flow) isCallback(raw string) bool {
	u, e := url.Parse(raw)
	v, ve := url.Parse(f.Options.RedirectURI)
	return e == nil && ve == nil && u.User == nil && u.Fragment == "" && u.Scheme == v.Scheme && u.Host == v.Host && u.Path == v.Path
}

func (f *Flow) LoginWeb(ctx context.Context) (map[string]any, error) {
	var pageURL, loginMethod string
	var authRequestedAt time.Time
	var authenticated authPayload
	if err := f.startLoginOperation(ctx); err != nil {
		return nil, err
	}
	loginPrompt := "正在确认登录步骤"
	if f.Options.Password != "" {
		loginPrompt = "正在使用账号密码登录"
	}
	f.emit("login", "running", loginPrompt)
	if _, e := f.follow(ctx, f.Options.ChatGPTBase+"/", f.Options.ChatGPTBase+"/"); e != nil {
		return nil, e
	}
	if _, e := f.Client.JSON(ctx, "GET", f.Options.ChatGPTBase+"/api/auth/providers", nil, RequestOptions{Referer: f.Options.ChatGPTBase + "/"}, nil); e != nil {
		return nil, e
	}
	var csrf struct {
		Token string `json:"csrfToken"`
	}
	if _, e := f.Client.JSON(ctx, "GET", f.Options.ChatGPTBase+"/api/auth/csrf", nil, RequestOptions{Referer: f.Options.ChatGPTBase + "/"}, &csrf); e != nil {
		return nil, e
	}
	if csrf.Token == "" {
		return nil, errors.New("CSRF_MISSING: login CSRF token missing")
	}
	f.ensureDeviceID()
	f.web = map[string]any{"deviceId": f.deviceID, "authSessionLoggingId": randomUUID()}
	q := url.Values{"prompt": {"login"}, "ext-oai-did": {f.deviceID}, "auth_session_logging_id": {str(f.web["authSessionLoggingId"])}, "screen_hint": {"login_or_signup"}, "login_hint": {f.Options.Email}}
	var signin struct {
		URL string `json:"url"`
	}
	if e := f.beforeEmailOTP(ctx); e != nil {
		return nil, e
	}
	_, e := f.Client.JSON(ctx, "POST", f.Options.ChatGPTBase+"/api/auth/signin/openai?"+q.Encode(), nil, RequestOptions{Origin: f.Options.ChatGPTBase, Referer: f.Options.ChatGPTBase + "/", Form: url.Values{"callbackUrl": {f.Options.ChatGPTBase + "/"}, "csrfToken": {csrf.Token}, "json": {"true"}}}, &signin)
	if e != nil {
		return nil, e
	}
	if signin.URL == "" {
		return nil, errors.New("AUTHORIZE_URL_MISSING")
	}
	authRequestedAt = time.Now().UTC()
	page, e := f.follow(ctx, signin.URL, f.Options.ChatGPTBase+"/")
	if e != nil {
		return nil, e
	}
	pageURL = page.FinalURL
	if authenticated == nil {
		switch pathOf(pageURL) {
		case "/log-in/password":
			if !f.confirmedPasswordPage(page) {
				return nil, passwordLoginUnavailable(false)
			}
			loginMethod = "password"
			f.recordProgress("web_password", map[string]any{"pageURL": pageURL, "loginMethod": loginMethod})
			var e error
			authenticated, e = f.verifyPassword(ctx, pageURL)
			if e != nil {
				return nil, e
			}
		case emailVerificationPath:
			if err := f.checkEmailPage(page); err != nil {
				return nil, err
			}
			passwordPage := ""
			if f.Options.Password != "" {
				passwordPage, e = f.selectPasswordLogin(ctx, pageURL)
				if e != nil {
					return nil, e
				}
			}
			if passwordPage != "" {
				pageURL = passwordPage
				loginMethod = "password"
				f.recordProgress("web_password", map[string]any{"pageURL": pageURL, "loginMethod": loginMethod})
				authenticated, e = f.verifyPassword(ctx, pageURL)
			} else {
				loginMethod = "email_otp"
				f.emailOTPRequested(authRequestedAt, emailDirectPrompt)
				f.recordProgress("web_email_otp", map[string]any{"pageURL": pageURL, "loginMethod": loginMethod})
				authenticated, e = f.verifyEmail(ctx, pageURL)
			}
			if e != nil {
				return nil, e
			}
		default:
			if f.isCompletedWebLogin(pageURL) {
				loginMethod = "existing_session"
				authenticated = authPayload{"continue_url": pageURL}
			} else {
				// Even a path without its query can carry one-use login material.
				// Do not turn an unrecognized upstream URL into a public diagnostic.
				return nil, errors.New("UNEXPECTED_LOGIN_PAGE: unsupported login page")
			}
		}
		f.recordProgress("web_continue", map[string]any{"pageURL": pageURL, "loginMethod": loginMethod, "payload": authenticated})
	}
	// Password authentication may require email verification.
	// Keep the email wait in this operation's memory without the password
	// response payload; continuing input must not resubmit the accepted password.
	if loginMethod == "password" && isEmailVerification(authenticated) {
		pageURL = continuation(authenticated)
		if pageURL == "" {
			pageURL = f.Options.AuthBase + emailVerificationPath
		}
		f.emailOTPRequested(time.Now().UTC(), emailPasswordPrompt)
		f.recordProgress("web_email_otp", map[string]any{"pageURL": pageURL, "loginMethod": loginMethod})
		var e error
		authenticated, e = f.verifyEmail(ctx, pageURL)
		if e != nil {
			return nil, e
		}
		f.recordProgress("web_continue", map[string]any{"pageURL": pageURL, "loginMethod": loginMethod, "payload": authenticated})
	}
	mfaRequired := pageType(authenticated) == "mfa_challenge" || strings.HasPrefix(pathOf(continuation(authenticated)), "/mfa-challenge/")
	previouslyVerified, _ := f.web["mfaVerified"].(bool)
	if mfaRequired {
		f.recordProgress("web_mfa", map[string]any{"pageURL": pageURL, "loginMethod": loginMethod, "payload": authenticated})
		var e error
		authenticated, e = f.verifyMFA(ctx, authenticated, pageURL)
		if e != nil {
			return nil, e
		}
		if f.web == nil {
			f.web = map[string]any{"deviceId": f.deviceID}
		}
		f.web["mfaVerified"] = true
		f.recordProgress("web_continue", map[string]any{"pageURL": pageURL, "loginMethod": loginMethod, "payload": authenticated})
	}
	if profileRequired(authenticated) {
		var e error
		authenticated, e = f.completeProfile(ctx, authenticated)
		if e != nil {
			return nil, e
		}
		f.recordProgress("web_continue", map[string]any{"pageURL": pageURL, "loginMethod": loginMethod, "payload": authenticated})
	}
	if pageType(authenticated) == "workspace" || pathOf(continuation(authenticated)) == "/workspace" {
		id := f.workspace(authenticated)
		if id == "" && len(slice(payload(authenticated["oai-client-auth-session"])["workspaces"])) > 0 {
			return nil, errors.New("WORKSPACE_UNAVAILABLE: no matching workspace in authenticated session")
		}
		if id != "" {
			var e error
			ref := continuation(authenticated)
			if ref == "" {
				ref = f.Options.AuthBase + "/workspace"
			}
			authenticated, e = f.auth(ctx, "/api/accounts/workspace/select", map[string]any{"workspace_id": id}, ref, "")
			if e != nil {
				return nil, e
			}
			f.recordProgress("web_continue", map[string]any{"pageURL": pageURL, "loginMethod": loginMethod, "payload": authenticated})
		}
	}
	callback, e := f.continueFlow(ctx, authenticated)
	if e != nil {
		return nil, e
	}
	if f.web == nil {
		f.web = map[string]any{"deviceId": f.deviceID}
	}
	f.web["callbackUrl"] = callback
	f.web["emailVerified"] = true
	f.web["loginMethod"] = loginMethod
	f.web["mfaVerified"] = mfaRequired || previouslyVerified
	f.recordProgress("email_verified", nil)
	return f.web, nil
}

func (f *Flow) isCompletedWebLogin(raw string) bool {
	u, err := url.Parse(raw)
	base, _ := url.Parse(f.Options.ChatGPTBase)
	return err == nil && sameOrigin(u, base) && u.Path == "/"
}
func (f *Flow) verifyPassword(ctx context.Context, ref string) (authPayload, error) {
	password := f.Options.Password
	prompt := "登录服务要求账号密码，但此任务没有可用密码。请输入账号密码，或取消后重新导入完整账号资料（q 退出）"
	if f.Options.AuthStep != nil {
		f.Options.AuthStep("password", password != "")
	}
	for {
		if password == "" {
			var e error
			password, e = f.ask(ctx, "password", prompt)
			if e != nil {
				return nil, e
			}
		}
		if password == "" {
			// The legacy prompt treats empty input as cancellation, before
			// creating a Sentinel browser session or submitting a credential.
			return nil, errors.New("flow stopped before password validation")
		}
		submittedPassword := password
		p, e := f.auth(ctx, "/api/accounts/password/verify", map[string]any{"password": submittedPassword}, ref, "password_verify")
		password = ""
		if e == nil {
			if err := f.checkEmailStep(p); err != nil {
				return nil, err
			}
			if !f.authenticationAdvanced(p, "login_password", ref) {
				return nil, errors.New("PASSWORD_RESULT_UNKNOWN: password response did not confirm authentication progress")
			}
			if f.Options.PasswordVerified != nil {
				if err := f.Options.PasswordVerified(ctx, submittedPassword); err != nil {
					return nil, err
				}
			}
			f.verifiedPassword = submittedPassword
			return p, nil
		}
		if !rejected(e, "password") {
			return nil, e
		}
		prompt = "登录服务拒绝了已提交的账号密码。请输入正确的账号密码，或取消后更新导入资料（q 退出）"
	}
}

var digits6 = regexp.MustCompile(`^\d{6}$`)
var phoneDigits = regexp.MustCompile(`^\d{4,8}$`)
var phoneE164 = regexp.MustCompile(`^\+[1-9]\d{6,14}$`)

func (f *Flow) verifyEmail(ctx context.Context, ref string) (authPayload, error) {
	p, err := f.verifyEmailCode(ctx, ref, f.emailLoginPrompt())
	if err == nil && len(p) == 0 {
		// Only password enrollment has a documented empty-response fallback.
		return nil, unconfirmedEmailResult()
	}
	return p, err
}

func (f *Flow) verifyEmailCode(ctx context.Context, ref, prompt string) (authPayload, error) {
	for {
		code, e := f.ask(ctx, "email_otp", prompt)
		if e != nil {
			return nil, e
		}
		if strings.EqualFold(code, "r") {
			if e := f.beforeEmailOTP(ctx); e != nil {
				return nil, e
			}
			requestedAt := time.Now().UTC()
			resent, resendErr := f.auth(ctx, "/api/accounts/email-otp/resend", map[string]any{}, ref, "")
			e = resendErr
			if e != nil {
				return nil, e
			}
			if authenticationReceiptRejected(resent) {
				return nil, &authenticationReceiptError{code: "EMAIL_RESEND_RESULT_REJECTED", message: "email resend was not accepted"}
			}
			prompt = emailResendPrompt
			f.emailOTPRequested(requestedAt, prompt)
			if f.checkpoint != nil && (f.checkpoint.Stage == "web_email_otp" || strings.HasPrefix(f.checkpoint.Stage, "bps_")) {
				f.recordProgress(f.checkpoint.Stage, f.checkpoint.OAuth)
			}
			continue
		}
		if !digits6.MatchString(code) {
			continue
		}
		p, e := f.auth(ctx, "/api/accounts/email-otp/validate", map[string]any{"code": code}, ref, "email_otp_validate")
		if e == nil {
			// Empty replies remain supported by the password-enrollment
			// reauthentication contract. An explicit rejection must never
			// authorize its fallback or trigger profile completion.
			if verified, present := p["verified"]; authenticationReceiptRejected(p) || present && verified != true {
				return nil, &authenticationReceiptError{code: "EMAIL_OTP_RESULT_REJECTED", message: "email verification was not accepted"}
			}
			if isEmailVerification(p) {
				// Returning to the same page is neither proof of completion nor
				// confirmation that another message was requested.
				return nil, unconfirmedEmailResult()
			}
			return p, nil
		}
		if !rejected(e, "otp") {
			return nil, e
		}
		prompt = "邮箱验证码未通过，请输入新验证码或重发"
		f.emit("email_otp_rejected", "running", prompt)
	}
}
func (f *Flow) beforeEmailOTP(ctx context.Context) error {
	if f.Options.BeforeEmailOTP != nil {
		return f.Options.BeforeEmailOTP(ctx)
	}
	return ctx.Err()
}
func (f *Flow) emailOTPRequested(at time.Time, prompt string) {
	if f.web == nil {
		f.web = map[string]any{}
	}
	f.web["emailOtpRequestedAt"] = at.UTC().Format(time.RFC3339Nano)
	f.emit("email_otp_requested", "running", prompt)
	if f.Options.EmailOTPRequested != nil {
		f.Options.EmailOTPRequested(at)
	}
}
func (f *Flow) verifyMFA(ctx context.Context, p authPayload, ref string) (authPayload, error) {
	id, err := selectTOTPLoginFactor(p, f.Options.TOTPFactorID)
	if err != nil {
		return nil, err
	}
	// Password verification can advance the provider's page token. Both MFA
	// requests must use that continuation, not the preceding password page.
	if next := continuation(p); f.authPageToken(next) != "" && strings.HasPrefix(pathOf(next), "/mfa-challenge/") {
		ref = next
	}
	f.emit("mfa_factor_selected", "running", "已匹配本次登录的 2FA 验证器，正在验证")
	if _, e := f.auth(ctx, "/api/accounts/mfa/issue_challenge", map[string]any{"type": "totp", "id": id, "force_fresh_challenge": false}, ref, ""); e != nil {
		return nil, e
	}
	var code string
	automatic := false
	prompt := "2FA OTP (6 digits, q=quit)"
	generatedSecret := f.Options.TOTPSecret
	if f.Options.AuthStep != nil {
		f.Options.AuthStep("mfa", f.Options.TOTPSecret != "")
	}
	if f.Options.TOTPSecret != "" {
		code, err = GenerateTOTP(f.Options.TOTPSecret, time.Now())
		if err != nil {
			return nil, err
		}
		automatic = true
	}
	for {
		if code == "" {
			automatic = false
			code, err = f.ask(ctx, "totp", prompt)
			if err != nil {
				return nil, err
			}
		}
		if !digits6.MatchString(code) {
			code = ""
			automatic = false
			continue
		}
		// The continuation can name the server's default factor, which may be
		// different from the factor bound to this seed.
		challengeURL := f.withAuthPage(f.Options.AuthBase+"/mfa-challenge/"+url.PathEscape(id), ref)
		flowName := "password_verify"
		if f.Options.AuthorizationMethod == AuthorizationMethodBPS {
			flowName = ""
		}
		out, e := f.auth(ctx, "/api/accounts/mfa/verify", map[string]any{"type": "totp", "id": id, "code": code}, challengeURL, flowName)
		code = ""
		if e == nil {
			if !f.authenticationAdvanced(out, "mfa_challenge", challengeURL) {
				return nil, errors.New("MFA_RESULT_UNKNOWN: verification response did not confirm authentication progress")
			}
			if automatic {
				if f.Options.TOTPFactorVerified != nil {
					if err := f.Options.TOTPFactorVerified(ctx, generatedSecret, id); err != nil {
						return nil, err
					}
				} else if f.Options.TOTPVerified != nil {
					if err := f.Options.TOTPVerified(ctx, generatedSecret); err != nil {
						return nil, err
					}
				}
				f.Options.TOTPFactorID = id
			}
			if f.resetCapture != nil {
				f.resetCapture.verifiedLoginFactor = id
			}
			return out, nil
		}
		if !rejected(e, "totp") {
			return nil, e
		}
		message := "2FA verification code rejected; enter a current code"
		prompt = "2FA 验证码被拒绝，请输入当前有效的 6 位验证码（q 退出）"
		if automatic {
			message = "Code generated from the configured 2FA key was rejected; enter a current code manually"
			prompt = "使用保存的 2FA 密钥生成的验证码被拒绝，请手动输入验证器当前显示的 6 位验证码（q 退出）"
		}
		automatic = false
		f.emit("mfa_code_rejected", "running", message)
	}
}

// Credential verification needs the endpoint's next-step evidence. An empty
// HTTP 200 or contradictory rejection cannot replace a previously stored
// password/seed. URLs must belong to this flow and leave the submitted input
// page; following them later cannot undo an already committed credential.
func (f *Flow) authenticationAdvanced(p authPayload, previousPage, ref string) bool {
	if p == nil || jsonTruthy(p["error"]) {
		return false
	}
	if success, present := p["success"]; present && success != true {
		return false
	}
	if pageType(p) == previousPage || pageType(p) == "login_password" {
		return false
	}
	if next := continuation(p); next != "" {
		u, err := url.Parse(next)
		if err != nil || next != strings.TrimSpace(next) || u.User != nil || u.Fragment != "" || u.Opaque != "" || u.Path == "" && !u.IsAbs() {
			return false
		}
		if _, err := url.ParseQuery(u.RawQuery); err != nil {
			return false
		}
		auth, err := url.Parse(f.Options.AuthBase + "/")
		if err != nil || auth.Host == "" {
			return false
		}
		chat, _ := url.Parse(f.Options.ChatGPTBase + "/")
		current, err := url.Parse(ref)
		if err != nil || !sameOrigin(current, auth) {
			current = auth
		}
		u = current.ResolveReference(u)
		if u.Scheme != "http" && u.Scheme != "https" {
			return false
		}
		if f.isCallback(u.String()) {
			// BPS may complete directly from password/MFA verification. Its
			// current in-memory OAuth state must bind that callback first.
			if f.checkpoint == nil {
				return false
			}
			_, err := ParseOAuthCallback(u.String(), str(f.checkpoint.OAuth["state"]))
			return err == nil
		}
		if !sameOrigin(u, auth) && !sameOrigin(u, chat) {
			return false
		}
		u.Path, u.RawPath = path.Clean(u.Path), ""
		if f.isLoginURL(u.String()) || sameOrigin(u, current) && u.Path == path.Clean(current.Path) {
			return false
		}
		return previousPage != "mfa_challenge" || u.Path != "/mfa-challenge" && !strings.HasPrefix(u.Path, "/mfa-challenge/")
	}
	switch pageType(p) {
	case "email_verification", "email_otp_verification", "mfa_challenge", "workspace", "about_you", "add_phone":
		return true
	}
	return false
}

func (f *Flow) RunOAuth(ctx context.Context) (map[string]any, error) {
	f.emit("oauth", "running", "")
	pkce, e := NewPKCE()
	if e != nil {
		return nil, e
	}
	raw, e := AuthorizationURL(f.Options.AuthBase, f.Options.ClientID, f.Options.RedirectURI, pkce)
	if e != nil {
		return nil, e
	}
	page, e := f.follow(ctx, raw, "")
	if e != nil {
		return nil, e
	}
	oauth := map[string]any{"codeVerifier": pkce.CodeVerifier, "state": pkce.State}
	if f.isCallback(page.FinalURL) {
		return f.finishCallback(page.FinalURL, oauth)
	}
	id := ExtractSessionID(page.Response.Text())
	if id == "" {
		if f.isLoginURL(page.FinalURL) {
			return nil, expiredSession("CODEX_AUTH_LOGIN_REQUIRED")
		}
		return nil, errors.New("SESSION_SELECTION_INVALID: account session missing; restart authorization")
	}
	current, e := f.auth(ctx, "/api/accounts/session/select", map[string]any{"session_id": id}, f.Options.AuthBase+"/choose-an-account", "")
	if e != nil {
		return nil, e
	}
	oauth["sessionId"] = id
	oauth["addPhoneUrl"] = continuation(current)
	if needsPhone(current) {
		if str(oauth["addPhoneUrl"]) == "" {
			oauth["addPhoneUrl"] = f.Options.AuthBase + "/add-phone"
		}
		f.recordProgress("phone_required", oauth)
		current, e = f.bindPhone(ctx, oauth)
		if e != nil {
			return nil, e
		}
	} else if len(slice(payload(current["oai-client-auth-session"])["workspaces"])) == 0 && !f.isCallback(continuation(current)) {
		return nil, errors.New("SESSION_SELECTION_INVALID: expected phone verification, workspace or OAuth callback")
	}
	oauth["current"] = current
	f.recordProgress("oauth_continue", oauth)
	return f.finishOAuth(ctx, current, oauth)
}

// ResumeOAuth rejects externally supplied login progress. OAuth continuation
// within Run is handled by the current call's authenticated control flow.
func (f *Flow) ResumeOAuth(context.Context, any) (map[string]any, error) {
	return nil, ErrLoginPersistenceRemoved
}
func (f *Flow) finishOAuth(ctx context.Context, current authPayload, o map[string]any) (map[string]any, error) {
	if f.isCallback(continuation(current)) {
		return f.finishCallback(continuation(current), o)
	}
	id := f.workspace(current)
	if id == "" && len(slice(payload(current["oai-client-auth-session"])["workspaces"])) > 0 {
		return nil, errors.New("WORKSPACE_UNAVAILABLE: no matching workspace in authenticated session")
	}
	if id != "" {
		var e error
		ref := continuation(current)
		if ref == "" {
			ref = f.Options.AuthBase + "/sign-in-with-chatgpt/codex/consent"
		}
		current, e = f.auth(ctx, "/api/accounts/workspace/select", map[string]any{"workspace_id": id}, ref, "")
		if e != nil {
			return nil, e
		}
		o["workspaceId"] = id
		o["current"] = current
		f.recordProgress("oauth_continue", o)
	}
	callback, e := f.continueFlow(ctx, current)
	if e != nil {
		return nil, e
	}
	return f.finishCallback(callback, o)
}
func (f *Flow) finishCallback(callback string, o map[string]any) (map[string]any, error) {
	if !f.isCallback(callback) {
		return nil, errors.New("OAUTH_CALLBACK_INVALID: unexpected redirect URI")
	}
	if _, e := ParseOAuthCallback(callback, str(o["state"])); e != nil {
		return nil, e
	}
	out := map[string]any{"callbackUrl": callback, "codeVerifier": o["codeVerifier"], "state": o["state"], "workspaceId": o["workspaceId"]}
	f.recordProgress("callback_ready", out)
	return out, nil
}
func (f *Flow) workspace(p authPayload) string {
	ws := slice(payload(p["oai-client-auth-session"])["workspaces"])
	var first string
	for _, v := range ws {
		w := payload(v)
		id := str(w["id"])
		if id == "" {
			continue
		}
		if f.Options.WorkspaceID != "" {
			if id == f.Options.WorkspaceID {
				return id
			}
			continue
		}
		if first == "" {
			first = id
		}
		if str(w["kind"]) == "organization" {
			return id
		}
	}
	return first
}
func (f *Flow) bindPhone(ctx context.Context, o map[string]any) (authPayload, error) {
	raw := str(o["addPhoneUrl"])
	page, e := f.follow(ctx, raw, raw)
	if e != nil {
		return nil, e
	}
	if f.isLoginURL(page.FinalURL) {
		return nil, expiredSession("PHONE_LOGIN_REQUIRED")
	}
	ref := page.FinalURL
	phone := f.Options.Phone
	phoneRef := ""
	if o["phoneRetryRequired"] == true {
		// A saved temporary error requires an explicit decision after restart.
		// In particular, a configured phone must not replay an uncertain send.
		stage := "phone_send_deferred"
		if phoneRef == "" {
			phone = ""
		} else {
			stage = "sms_otp_deferred"
		}
		f.phoneDeferredEvent(stage, str(o["phone"]), "Phone request paused; retry manually when ready, change number or cancel")
	}
	for {
		if phoneRef == "" {
			if phone == "" {
				phone, e = f.ask(ctx, "phone", "Phone number, E.164 format (q=quit)")
				if e != nil {
					return nil, e
				}
				if strings.EqualFold(phone, "p") {
					return nil, errors.New("flow stopped by user")
				}
			}
			if !phoneE164.MatchString(phone) {
				phone = ""
				continue
			}
			sent, err := f.sendPhone(ctx, phone, ref)
			if err != nil {
				if !retryPhoneInput(ctx, err) {
					f.phoneEvent("phone_rejected", "", phoneFailureMessage(err, "Phone number was not accepted; choose another number"), errors.Is(err, ErrBrowserChallenge))
					return nil, err
				}
				if deferredPhoneFailure(err) {
					// Do not discard the leased number or automatically repeat a
					// possibly accepted write after an uncertain request outcome.
					o["phone"] = phone
					o["phoneRetryRequired"] = true
					delete(o, "phoneReferer")
					f.recordProgress("phone_required", o)
					f.phoneDeferredEvent("phone_send_deferred", phone, phoneFailureMessage(err, "Phone request did not complete successfully; retry manually, change number or cancel"))
				} else {
					f.phoneEvent("phone_rejected", "", phoneFailureMessage(err, "Phone number was not accepted; choose another number"), false)
				}
				phone = ""
				continue
			}
			phoneRef = continuation(sent)
			if phoneRef == "" {
				phoneRef = f.Options.AuthBase + "/phone-verification"
			}
			o["phone"] = phone
			o["phoneReferer"] = phoneRef
			delete(o, "phoneRetryRequired")
			f.phoneEvent("phone_sent", phone, "", false)
			f.recordProgress("phone_otp", o)
		}
		code, err := f.ask(ctx, "sms_otp", "Phone OTP (r=resend, p=change phone, q=quit)")
		if err != nil {
			return nil, err
		}
		switch strings.ToLower(code) {
		case "p":
			phone = ""
			phoneRef = ""
			delete(o, "phone")
			delete(o, "phoneReferer")
			delete(o, "phoneRetryRequired")
			f.phoneEvent("phone_changed", "", "", false)
			f.recordProgress("phone_required", o)
			continue
		case "r":
			if _, e = f.sendPhone(ctx, phone, ref); e != nil {
				if deferredPhoneFailure(e) && retryPhoneInput(ctx, e) {
					o["phoneRetryRequired"] = true
					f.recordProgress("phone_otp", o)
					f.phoneDeferredEvent(phoneDeferredStage(e, "sms_resend_deferred", "sms_resend_failed"), phone, phoneFailureMessage(e, "SMS resend did not complete successfully; enter a code, retry manually or change number"))
				} else {
					f.phoneEvent("sms_resend_failed", phone, phoneFailureMessage(e, "SMS resend was not accepted; enter a code, retry or change number"), errors.Is(e, ErrBrowserChallenge))
				}
				if !retryPhoneInput(ctx, e) {
					return nil, e
				}
			} else {
				delete(o, "phoneRetryRequired")
				f.recordProgress("phone_otp", o)
				f.phoneEvent("sms_resent", phone, "", false)
			}
			continue
		}
		if !phoneDigits.MatchString(code) {
			continue
		}
		p, err := f.auth(ctx, "/api/accounts/phone-otp/validate", map[string]any{"code": code}, phoneRef, "")
		if err == nil {
			err = f.phoneVerificationReceipt(p, phoneRef)
		}
		if err == nil {
			delete(o, "phoneRetryRequired")
			f.phoneEvent("phone_verified", phone, "", false)
			return p, nil
		}
		if deferredPhoneFailure(err) && retryPhoneInput(ctx, err) {
			o["phoneRetryRequired"] = true
			f.recordProgress("phone_otp", o)
			f.phoneDeferredEvent(phoneDeferredStage(err, "sms_otp_deferred", "sms_otp_rejected"), phone, phoneFailureMessage(err, "SMS verification did not complete successfully; enter a code manually, resend or change number"))
		} else {
			f.phoneEvent("sms_otp_rejected", phone, phoneFailureMessage(err, "SMS code rejected; enter another code, resend or change number"), errors.Is(err, ErrBrowserChallenge))
		}
		if isExpiredSession(err) {
			return nil, err
		}
		if !retryPhoneInput(ctx, err) {
			return nil, err
		}
	}
}
func (f *Flow) phoneEvent(stage, phone, message string, securityCheck bool) {
	data := map[string]any{"currentPhone": phone, "phoneError": message, "securityCheckRequired": securityCheck}
	switch stage {
	case "phone_sent", "sms_resent", "phone_verified", "phone_changed", "phone_rejected":
		data["phoneRetryRequired"] = false
	}
	f.emitData(stage, "running", message, data)
}
func (f *Flow) phoneDeferredEvent(stage, phone, message string) {
	f.emitData(stage, "running", message, map[string]any{"currentPhone": phone, "phoneError": message, "securityCheckRequired": false, "phoneRetryRequired": true})
}

// Known number/code rejections retain their existing input handling. An
// unclassified HTTP response (including 400/409/422) does not prove a number
// was rejected or a write was ignored, so pause the automatic provider too.
func deferredPhoneFailure(err error) bool {
	var h *HTTPError
	if !errors.As(err, &h) {
		return true
	}
	if rejected(err, "otp") || rejected(err, "phone") {
		return false
	}
	if h.StatusCode == 400 || h.StatusCode == 409 || h.StatusCode == 422 {
		switch h.Code {
		case "invalid_phone", "phone_number_invalid", "invalid_channel":
			return false
		case "invalid_state":
			return h.StatusCode != 400
		}
	}
	return true
}

// Keep the existing structured rejection stages for ordinary 400/409/422
// responses, while adding the explicit pause flag when their outcome is unknown.
func phoneDeferredStage(err error, deferred, legacy string) string {
	var h *HTTPError
	if errors.As(err, &h) && (h.StatusCode == 400 || h.StatusCode == 409 || h.StatusCode == 422) {
		return legacy
	}
	return deferred
}
func phoneFailureMessage(err error, fallback string) string {
	var receipt *authenticationReceiptError
	if errors.As(err, &receipt) {
		return receipt.message
	}
	if errors.Is(err, ErrBrowserChallenge) {
		return "Security check could not complete; retry authorization"
	}
	var h *HTTPError
	if errors.As(err, &h) {
		if h.StatusCode == http.StatusTooManyRequests {
			return "Phone requests are temporarily rate limited; retry later"
		}
		if h.Code == "invalid_auth_step" || h.Code == "invalid_authorization_step" {
			return "Phone authorization step is no longer valid; restart authorization"
		}
	}
	return fallback
}
func (f *Flow) sendPhone(ctx context.Context, phone, ref string) (authPayload, error) {
	p, e := f.auth(ctx, "/api/accounts/add-phone/send", map[string]any{"phone_number": phone, "channel": "sms"}, ref, "")
	var h *HTTPError
	if e != nil && errors.As(e, &h) && (h.StatusCode == 400 || h.StatusCode == 409) && (h.phoneWithoutChannel || h.Code == "invalid_channel" || h.Code == "invalid_state" || h.Code == "session_expired" || h.Code == "session_invalid" || h.Code == "invalid_session") {
		p, e = f.auth(ctx, "/api/accounts/add-phone/send", map[string]any{"phone_number": phone}, ref, "")
	}
	if e == nil {
		e = f.phoneSendReceipt(p)
	}
	return p, e
}

func retryPhoneInput(ctx context.Context, err error) bool {
	// The transport has its own request deadline. Only the task context proves
	// that the job ended; a request timeout can follow an accepted phone write.
	if err == nil || ctx.Err() != nil || errors.Is(err, ErrBrowserChallenge) ||
		errors.Is(err, ErrSessionExpired) {
		return false
	}
	// Joined errors may contain both a provider status and evidence that the
	// bound session can no longer be used. The hard boundary takes precedence.
	var probe *transport.ProfileProbeError
	if errors.As(err, &probe) || phoneSessionUnavailable(err) {
		return false
	}
	var h *HTTPError
	if errors.As(err, &h) {
		// Explicit authorization loss stays terminal regardless of the status
		// used by an intermediary. HTTP 400 invalid_state retains its legacy
		// number-input exception; SMS validation still checks expiry separately.
		switch h.Code {
		case "invalid_auth_step", "invalid_authorization_step", "session_expired", "session_invalid", "invalid_session", "login_required":
			return false
		case "invalid_state":
			if h.StatusCode != http.StatusBadRequest {
				return false
			}
		}
		if h.StatusCode == http.StatusProxyAuthRequired || h.Code == "" && h.sessionExpiredText {
			return false
		}
		return !isExpiredSession(err) || h.StatusCode == 400 && h.Code == "invalid_state"
	}
	return true
}

// Local configuration/session errors must not be turned into a prompt for a new
// number. Inspect only closed transport diagnostics and exact local markers,
// never remote response text or broad matches for words such as TLS/proxy.
func phoneSessionUnavailable(err error) bool {
	if err == nil {
		return false
	}
	if diagnostic, ok := err.(*transport.TransportError); ok {
		switch diagnostic.Error() {
		case "request canceled", "request timed out", "DNS lookup failed", "connection refused",
			"network is unreachable", "connection closed before HTTP headers",
			"TLS response body read failed", "TLS transport request failed before HTTP headers":
			return false
		default:
			return true
		}
	}
	message := err.Error()
	for _, prefix := range []string{
		"PROXY_RISK_CONTROL:", "PROXY_CONNECTION_RETRY:",
		"LEGACY_RUNTIME_", "GO_JS_RUNTIME:", "AUTH_RUNTIME_REQUIRED:",
		"SENTINEL_", "CHECKPOINT_SESSION_",
	} {
		if strings.HasPrefix(message, prefix) {
			return true
		}
	}
	switch message {
	case "invalid or unsupported proxy configuration", "requested TLS profile is not bundled",
		"TLS transport initialization failed", "TLS certificate validation failed",
		"HTTPS proxy certificate validation failed", "TLS handshake or protocol failed",
		"HTTPS proxy TLS handshake failed", "proxy authentication rejected (HTTP 407)",
		"proxy connection refused", "proxy DNS lookup failed", "proxy network is unreachable",
		"proxy connection timed out", "proxy connection failed", "proxy CONNECT request failed",
		"proxy connectivity attempts exhausted", "native proxy connectivity attempts exhausted",
		"invalid TLS request", "invalid HTTP request URL",
		"nil protocol client", "nil transport client":
		return true
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, cause := range joined.Unwrap() {
			if phoneSessionUnavailable(cause) {
				return true
			}
		}
		return false
	}
	return phoneSessionUnavailable(errors.Unwrap(err))
}

func continuation(p authPayload) string {
	if v := str(p["continue_url"]); v != "" {
		return v
	}
	return str(payload(payload(p["page"])["payload"])["url"])
}
func pageType(p authPayload) string { return str(payload(p["page"])["type"]) }
func needsPhone(p authPayload) bool {
	return pageType(p) == "add_phone" || pathOf(continuation(p)) == "/add-phone"
}
func pathOf(raw string) string {
	u, e := url.Parse(raw)
	if e != nil {
		return ""
	}
	return u.Path
}
func str(v any) string { s, _ := v.(string); return s }
func payload(v any) authPayload {
	switch p := v.(type) {
	case authPayload:
		return p
	case map[string]any:
		return authPayload(p)
	default:
		return nil
	}
}
func slice(v any) []any { a, _ := v.([]any); return a }
func rejected(err error, kind string) bool {
	var e *HTTPError
	if !errors.As(err, &e) {
		return false
	}
	// A provider can reject a credential/code with 403 as well as 400. Only
	// recognized rejection codes keep the current authentication step open;
	// permission loss, challenges, rate limiting and server errors remain errors.
	if e.StatusCode != 400 && e.StatusCode != 401 && e.StatusCode != 403 && e.StatusCode != 422 {
		return false
	}
	switch kind {
	case "password":
		return e.Code == "invalid_password" || e.Code == "incorrect_password" || e.Code == "wrong_password"
	case "otp":
		return e.Code == "wrong_email_otp_code" || e.Code == "invalid_email_code" || e.Code == "invalid_otp" || e.Code == "invalid_code" || e.Code == "incorrect_code" || e.Code == "wrong_code"
	case "totp":
		return e.Code == "invalid_totp" || e.Code == "invalid_otp" || e.Code == "invalid_code" || e.Code == "incorrect_code" || e.Code == "wrong_code"
	case "phone":
		return e.Code == "invalid_phone" || e.Code == "phone_number_invalid"
	}
	return false
}

var sessionPatterns = []*regexp.Regexp{regexp.MustCompile(`"session_id"\s*:\s*"(us_[^"]+)"`), regexp.MustCompile(`session_id\\",\\"(us_[^"\\]+)`), regexp.MustCompile(`name="session_id"[^>]+value="(us_[^"]+)"`), regexp.MustCompile(`value="(us_[^"]+)"[^>]+name="session_id"`), regexp.MustCompile(`\b(us_[A-Za-z0-9_-]{10,})\b`)}

func ExtractSessionID(text string) string {
	text = html.UnescapeString(text)
	for _, re := range sessionPatterns {
		if m := re.FindStringSubmatch(text); len(m) > 1 {
			return m[1]
		}
	}
	return ""
}

// DefaultOutputPath keeps the legacy per-job output filename.
func DefaultOutputPath(dir string) string { return filepath.Join(dir, "sub2api-import-oauth.json") }

// HTTPError exposes only a validated provider error code; arbitrary response
// bodies (which can echo passwords, codes or tokens) must never enter logs.
type HTTPError struct {
	StatusCode int
	Code       string
	// LoginRejected requires an exact structured code from a login step.
	// Code alone may be a display classification inferred from prose.
	LoginRejected bool `json:"-"`
	exactCode     bool
	// Derive legacy control-flow decisions before discarding remote text.
	// These flags cannot echo server messages, request credentials or tokens.
	phoneWithoutChannel bool
	sessionExpiredText  bool
}

func (e *HTTPError) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("HTTP %d", e.StatusCode)
	}
	return fmt.Sprintf("HTTP %d: %s", e.StatusCode, e.Code)
}

func (e *HTTPError) explicitLoginRejection(path string) bool {
	if !e.exactCode || (e.StatusCode != 400 && e.StatusCode != 401 && e.StatusCode != 403) {
		return false
	}
	switch path {
	case "/api/accounts/password/verify", "/api/accounts/email-otp/validate", "/api/accounts/mfa/verify":
	default:
		return false
	}
	switch e.Code {
	case "account_deactivated", "account_deleted", "account_suspended", "account_disabled",
		"user_deactivated", "user_deleted", "user_suspended", "user_disabled":
		return true
	case "invalid_password", "incorrect_password", "wrong_password":
		return path == "/api/accounts/password/verify"
	}
	return false
}

func newHTTPError(status int, b []byte) *HTTPError {
	candidates, exact := providerErrorCandidates(b)
	failure := &HTTPError{StatusCode: status}
	for _, candidate := range candidates {
		failure.phoneWithoutChannel = failure.phoneWithoutChannel || legacyPhoneRetryText.MatchString(candidate)
		failure.sessionExpiredText = failure.sessionExpiredText || legacyExpiredSessionText.MatchString(candidate)
	}
	classified := func(code string) *HTTPError {
		failure.Code = code
		failure.exactCode = code == exact
		return failure
	}
	for _, candidate := range candidates {
		s := strings.ToLower(candidate)
		for _, code := range []string{"account_deactivated", "account_deleted", "account_suspended", "account_disabled", "user_deactivated", "user_deleted", "user_suspended", "user_disabled", "access_denied", "permission_denied", "forbidden", "wrong_email_otp_code", "invalid_authorization_step", "invalid_auth_step", "invalid_password", "incorrect_password", "wrong_password", "invalid_email_code", "invalid_otp", "invalid_totp", "invalid_code", "incorrect_code", "wrong_code", "invalid_phone", "phone_number_invalid", "invalid_channel", "registration_disallowed", "session_expired", "session_invalid", "invalid_session", "invalid_state", "login_required"} {
			if strings.Contains(strings.NewReplacer(" ", "_", "-", "_").Replace(s), code) {
				return classified(code)
			}
		}
		if match := permanentAccountPattern.FindStringSubmatch(s); len(match) == 2 {
			return classified("account_" + match[1])
		}
		if strings.Contains(s, "do not have an account because it has been deleted") || strings.Contains(s, "account has been deleted or deactivated") {
			return classified("account_deleted")
		}
		for _, rule := range safeRejectionPatterns {
			if rule.re.MatchString(s) {
				return classified(rule.code)
			}
		}
	}
	return failure
}

func providerErrorCandidates(b []byte) ([]string, string) {
	var body any
	if json.Unmarshal(b, &body) != nil {
		// Some legacy auth endpoints return a short plain-text rejection.
		// Never classify HTML challenge documents by incidental script text.
		message := strings.TrimSpace(string(b))
		// A truncated JSON document is a parsing failure, never a plain-text
		// rejection. Its incidental code must not prompt a second submission.
		if len(message) <= 4096 && !strings.HasPrefix(message, "{") && !strings.HasPrefix(message, "[") && !strings.HasPrefix(message, `"`) && !strings.ContainsAny(message, "<>") {
			return []string{message}, ""
		}
		return nil, ""
	}
	if authmaterial.ValidateUnambiguousJSON(b) != nil {
		return nil, ""
	}
	switch value := body.(type) {
	case string:
		return []string{value}, ""
	case map[string]any:
		exact, _ := value["code"].(string)
		if nested, ok := value["error"].(map[string]any); ok {
			nestedCode, _ := nested["code"].(string)
			if outer, present := value["code"]; present && outer != nestedCode {
				nestedCode = ""
			}
			// Explicit provider codes take precedence over descriptive text.
			return []string{str(nested["code"]), str(value["code"]), str(nested["message"]), str(value["message"]), str(value["error_description"])}, nestedCode
		}
		if _, present := value["error"]; present {
			exact = ""
		}
		return []string{str(value["error"]), str(value["code"]), str(value["message"]), str(value["error_description"])}, exact
	default:
		return nil, ""
	}
}

// protocol-login.mjs:2180-2193 used these message-level signals for bounded
// same-call phone handling and add-phone/send's single channel-less compatibility
// retry. Retain their meaning without retaining the raw response in errors.
var legacyPhoneRetryText = regexp.MustCompile("(?i)channel|invalid_state|no longer valid|session")
var legacyExpiredSessionText = regexp.MustCompile("(?i)no longer valid|session.+(?:invalid|expired)|expired.+session")

var safeRejectionPatterns = []struct {
	re   *regexp.Regexp
	code string
}{
	{regexp.MustCompile(`(?:invalid|incorrect|wrong)[_\s-]*password|password[_\s-]*(?:invalid|incorrect|wrong)`), "invalid_password"},
	{regexp.MustCompile(`(?:invalid|incorrect|wrong)[_\s-]*(?:email[_\s-]*)?(?:totp|otp|code)|(?:totp|otp|code)[_\s-]*(?:invalid|incorrect|wrong)`), "invalid_code"},
	{regexp.MustCompile(`(?:unexpected|invalid|unsupported)[_\s-]+channel|channel[_\s-]+(?:field[_\s-]+)?(?:unexpected|invalid|unsupported)`), "invalid_channel"},
}

var permanentAccountPattern = regexp.MustCompile(`\b(?:(?:your|this|the)\s+)?(?:openai\s+|chatgpt\s+)?(?:account|user)\s+(?:has been|is|was)\s+(?:permanently\s+)?(deactivated|deleted|suspended|disabled)\b`)

func mfaHeaders(origin, token, device, path string) http.Header {
	h := http.Header{}
	h.Set("Authorization", "Bearer "+token)
	h.Set("Oai-Device-Id", device)
	h.Set("Oai-Session-Id", randomUUID())
	h.Set("Oai-Language", "zh-CN")
	h.Set("X-Openai-Target-Path", path)
	h.Set("X-Openai-Target-Route", path)
	h.Set("Origin", origin)
	return h
}

func extractAccessToken(s string) string {
	for _, raw := range []string{s, html.UnescapeString(s)} {
		re := regexp.MustCompile(`["']accessToken["']\s*:\s*["']((?:\\.|[^"'\\])+)`)
		if m := re.FindStringSubmatch(raw); len(m) > 1 {
			var v string
			if json.Unmarshal([]byte(`"`+m[1]+`"`), &v) == nil && len(v) >= 20 {
				return v
			}
		}
	}
	return ""
}
