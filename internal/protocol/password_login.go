package protocol

import (
	"context"
	"net/http"
	"strings"
)

// selectPasswordLogin mirrors the provider's email-verification password CTA.
// The browser reads client_auth_session_dump and offers /log-in/password when
// login_methods includes password. Clicking that link is client-side routing:
// it neither sends an OTP nor starts another authorization transaction.
// Keep the server's session declaration transient; it contains private data.
// An empty successful result means the session explicitly offers email only.
func (f *Flow) selectPasswordLogin(ctx context.Context, ref string) (string, error) {
	f.emit("password_login_select", "running", "正在确认当前登录会话的密码登录入口")
	var result authPayload
	_, err := f.Client.JSON(ctx, http.MethodGet, f.Options.AuthBase+"/api/accounts/client_auth_session_dump", nil, RequestOptions{Referer: ref, Headers: f.authPageHeaders(ref)}, &result)
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	session := payload(result["client_auth_session"])
	if authenticationReceiptRejected(result) || authenticationReceiptRejected(session) ||
		jsonTruthy(session["is_missing_session"]) || strings.TrimSpace(str(session["session_id"])) == "" ||
		strings.TrimSpace(str(session["email"])) == "" ||
		!strings.EqualFold(strings.TrimSpace(str(session["email"])), strings.TrimSpace(f.Options.Email)) ||
		session["email_verification_mode"] != "passwordless_login" {
		return "", passwordLoginUnavailable(true)
	}
	methods, declared := session["login_methods"].([]any)
	if !declared {
		return "", passwordLoginUnavailable(true)
	}
	password, emailOTP := false, false
	for _, method := range methods {
		typ := str(payload(method)["type"])
		if typ == "" {
			return "", passwordLoginUnavailable(true)
		}
		switch typ {
		case "password":
			password = true
		case "passwordless_otp":
			emailOTP = true
		}
	}
	if password {
		f.emit("password_login_switch", "running", "登录页面支持密码登录，已在当前会话切换，准备验证密码")
		return f.withAuthPage(f.Options.AuthBase+"/log-in/password", ref), nil
	}
	if !emailOTP {
		return "", passwordLoginUnavailable(true)
	}
	f.emit("password_login_unavailable", "running", "当前登录会话未提供密码方式，继续完成邮箱验证码")
	return "", nil
}
