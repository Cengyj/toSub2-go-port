package protocol

import (
	"context"
	"errors"
	"strings"
	"time"
)

// RunBPSOAuth logs directly into the BPS OAuth application. It does not visit
// ChatGPT or exchange the code through the Codex client.
func (f *Flow) RunBPSOAuth(ctx context.Context) (map[string]any, error) {
	if err := f.startLoginOperation(ctx); err != nil {
		return nil, err
	}
	var o map[string]any
	var current authPayload
	var pageURL string
	var emailRequestedAt time.Time
	passwordChoiceChecked := false
	f.emit("bps_login", "running", "正在使用 BPS 登录授权")
	p, err := newPKCE(64, 32)
	if err != nil {
		return nil, err
	}
	p.State = "bps." + p.State + ".PC"
	raw, err := BPSAuthorizationURL(f.Options.AuthBase, p)
	if err != nil {
		return nil, err
	}
	o = map[string]any{"codeVerifier": p.CodeVerifier, "state": p.State}
	// The first authorization navigation can issue an email code before the
	// username step, so capture the mailbox baseline before either route.
	if err := f.beforeEmailOTP(ctx); err != nil {
		return nil, err
	}
	authRequestedAt := time.Now().UTC()
	page, err := f.follow(ctx, raw, "")
	if err != nil {
		return nil, err
	}
	if f.isCallback(page.FinalURL) {
		return f.finishCallback(page.FinalURL, o)
	}
	pageURL = page.FinalURL
	f.deviceID = f.Client.Jar.Value("oai-did", f.Options.AuthBase+"/")
	if f.deviceID == "" {
		f.deviceID = randomUUID()
	}
	f.web = map[string]any{"deviceId": f.deviceID}
	if page.Response != nil && pathOf(pageURL) == "/choose-an-account" {
		id := ExtractSessionID(page.Response.Text())
		if id == "" {
			return nil, errors.New("SESSION_SELECTION_INVALID: BPS account session missing")
		}
		current, err = f.auth(ctx, "/api/accounts/session/select", map[string]any{"session_id": id}, pageURL, "")
		if err != nil {
			return nil, err
		}
	} else if pathOf(pageURL) == emailVerificationPath {
		if err := f.checkEmailPage(page); err != nil {
			return nil, err
		}
		emailRequestedAt = authRequestedAt
	} else if pathOf(pageURL) == "/log-in/password" && !f.confirmedPasswordPage(page) {
		return nil, passwordLoginUnavailable(false)
	} else if pathOf(pageURL) != "/log-in" && pathOf(pageURL) != "/log-in-or-create-account" && pathOf(pageURL) != "/log-in/password" {
		return nil, errors.New("BPS_LOGIN_PAGE_INVALID: unsupported login page")
	}
	o["pageURL"], o["current"] = pageURL, current
	f.recordProgress("bps_login", o)
	for steps := 0; steps < 12; steps++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var next authPayload
		var err error
		if err := f.checkEmailStep(current); err != nil {
			return nil, err
		}
		ref := continuation(current)
		if ref == "" && isEmailVerification(current) {
			// A type-only response must not reuse a previous password page.
			ref = f.Options.AuthBase + emailVerificationPath
		} else if ref == "" {
			ref = pageURL
		}
		if f.isCallback(ref) {
			return f.finishCallback(ref, o)
		}
		requestedAt := time.Now().UTC()
		if current == nil && (pathOf(pageURL) == "/log-in" || pathOf(pageURL) == "/log-in-or-create-account") {
			next, err = f.auth(ctx, "/api/accounts/authorize/continue", map[string]any{"username": map[string]any{"kind": "email", "value": f.Options.Email}}, pageURL, "authorize_continue")
		} else {
			switch {
			case pageType(current) == "login_password" || pathOf(ref) == "/log-in/password":
				next, err = f.verifyPassword(ctx, ref)
			case isEmailVerification(current) || steps == 0 && pathOf(ref) == emailVerificationPath:
				if f.Options.Password != "" && f.verifiedPassword == "" && !passwordChoiceChecked {
					passwordChoiceChecked = true
					passwordPage, choiceErr := f.selectPasswordLogin(ctx, ref)
					if choiceErr != nil {
						return nil, choiceErr
					}
					if passwordPage != "" {
						emailRequestedAt = time.Time{}
						ref = passwordPage
						next, err = f.verifyPassword(ctx, ref)
						break
					}
				}
				if !emailRequestedAt.IsZero() {
					f.emailOTPRequested(emailRequestedAt, f.emailLoginPrompt())
					emailRequestedAt = time.Time{}
				}
				next, err = f.verifyEmail(ctx, ref)
			case pageType(current) == "mfa_challenge" || strings.HasPrefix(pathOf(ref), "/mfa-challenge/"):
				next, err = f.verifyMFA(ctx, current, ref)
			case needsPhone(current):
				o["addPhoneUrl"] = ref
				f.recordProgress("phone_required", o)
				next, err = f.bindPhone(ctx, o)
			case pageType(current) == "workspace" || pathOf(ref) == "/workspace" || len(slice(payload(current["oai-client-auth-session"])["workspaces"])) > 0:
				o["current"] = current
				f.recordProgress("oauth_continue", o)
				return f.finishOAuth(ctx, current, o)
			default:
				return nil, errors.New("BPS_LOGIN_PAGE_INVALID: unsupported authorization step")
			}
		}
		if err != nil {
			return nil, err
		}
		if isEmailVerification(next) && emailRequestedAt.IsZero() {
			emailRequestedAt = requestedAt
		}
		current = next
		o["current"], o["pageURL"] = current, ref
		f.recordProgress("bps_continue", o)
	}
	return nil, errors.New("BPS_LOGIN_PAGE_INVALID: authorization step limit exceeded")
}
