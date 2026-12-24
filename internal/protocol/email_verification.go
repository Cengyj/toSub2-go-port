package protocol

import (
	"net/http"
	"net/url"
	"strings"

	"tosub2-go-port/internal/transport"
)

const (
	emailVerificationPath = "/email-verification"
	emailDirectPrompt     = "登录服务直接要求邮箱验证码，本次尚未提交密码"
	emailPasswordPrompt   = "密码已通过，登录服务还要求邮箱验证码"
	emailEnrollmentPrompt = "添加密码前，登录服务要求验证邮箱"
	emailResendPrompt     = "已请求重发，请查收新的邮箱验证码"
)

// Only a password accepted during this login distinguishes an additional
// check from a direct email challenge. Stored credentials say nothing about
// the step the service selected for this session.
func (f *Flow) emailLoginPrompt() string {
	if f.verifiedPassword != "" {
		return emailPasswordPrompt
	}
	return emailDirectPrompt
}

func isEmailVerification(p authPayload) bool {
	return isEmailVerificationType(pageType(p)) ||
		pathOf(str(p["continue_url"])) == emailVerificationPath ||
		pathOf(str(payload(payload(p["page"])["payload"])["url"])) == emailVerificationPath
}

func isEmailVerificationType(typ string) bool {
	return typ == "email_verification" || typ == "email_otp_verification"
}

func unconfirmedEmailStep() error {
	return &authenticationReceiptError{code: "EMAIL_VERIFICATION_STEP_UNKNOWN", message: "无法确认登录服务返回的邮箱验证步骤，已停止本次操作"}
}

func unconfirmedEmailResult() error {
	return &authenticationReceiptError{code: "EMAIL_OTP_RESULT_UNKNOWN", message: "邮箱验证结果未确认，已停止本次操作，未自动重发"}
}

func passwordLoginUnavailable(emailFirst bool) error {
	reason := "未能确认本次登录的密码输入页"
	if emailFirst {
		reason = "登录服务先返回邮箱验证页，但当前会话未提供可确认的密码登录选项"
	}
	return &authenticationReceiptError{code: "PASSWORD_LOGIN_UNAVAILABLE", message: reason + "。本次已停止，未提交密码，也未改用邮箱验证码登录"}
}

// Validate a password page reached by ordinary document navigation. An email
// page may also offer the explicit SPA transition checked by selectPasswordLogin.
func (f *Flow) confirmedPasswordPage(page *transport.FollowResult) bool {
	if !completedLoginPage(page) {
		return false
	}
	base, err := url.Parse(f.Options.AuthBase)
	if err != nil || base.Host == "" {
		return false
	}
	u, err := url.Parse(page.FinalURL)
	return err == nil && u.User == nil && u.Fragment == "" && u.Path == "/log-in/password" && sameOrigin(u, base)
}

func completedLoginPage(page *transport.FollowResult) bool {
	if page == nil || page.Response == nil {
		return false
	}
	status := page.Response.StatusCode
	return status >= 200 && status < 300 && status != http.StatusNoContent && status != http.StatusResetContent
}

// A matching path alone is insufficient. A redirect may end on another
// site, and an incomplete redirect can still have a verification-like URL.
func (f *Flow) checkEmailPage(page *transport.FollowResult) error {
	if !completedLoginPage(page) || !f.validEmailURL(page.FinalURL) {
		return unconfirmedEmailStep()
	}
	return nil
}

func (f *Flow) validEmailURL(raw string) bool {
	base, err := url.Parse(f.Options.AuthBase + "/")
	if err != nil || base.Host == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || strings.TrimSpace(raw) != raw || u.User != nil || u.Fragment != "" || u.Opaque != "" || u.Path != emailVerificationPath {
		return false
	}
	_, err = url.ParseQuery(u.RawQuery)
	return err == nil && sameOrigin(base.ResolveReference(u), base)
}

// Check both signals before reporting a password as accepted or asking for
// a code. Never resolve a disagreement by choosing another login method.
func (f *Flow) checkEmailStep(p authPayload) error {
	if !isEmailVerification(p) {
		return nil
	}
	page := payload(p["page"])
	if typ := page["type"]; authenticationReceiptRejected(p) || typ != nil && typ != "" && !isEmailVerificationType(str(typ)) {
		return unconfirmedEmailStep()
	}
	for _, next := range []any{p["continue_url"], payload(page["payload"])["url"]} {
		if next != nil && next != "" && !f.validEmailURL(str(next)) {
			return unconfirmedEmailStep()
		}
	}
	return nil
}
