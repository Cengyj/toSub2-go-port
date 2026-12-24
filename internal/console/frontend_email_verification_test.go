package console

import (
	"strings"
	"testing"
)

func TestFrontendEmailVerificationUsesOnlyCurrentEvidence(t *testing.T) {
	vm := frontendBrowserVM(t, "jobPresentation")
	frontendPollingRun(t, vm, `
const base={lastOperationType:"relogin",stage:"email_otp",status:"email_otp",operationStatus:"waiting",loginMode:"password",hasTotpKey:true};
const help=view=>view.notices.find(n=>n.key==="email-verification");
for (const prompt of ["","Email OTP (r=resend, q=quit)","登录服务直接要求邮箱验证码，本次尚未提交密码","密码已通过，登录服务还要求邮箱验证码","自动收码等待超时，请手动输入邮箱验证码或重发"]) {
 const view=Browser.describeJob({...base,prompt});
 assert(!view.terminal&&view.status.code==="email_otp"&&help(view)?.details.includes("浏览器"),"current email step lost its explanation");
 if (!prompt||prompt.startsWith("Email OTP")) assert(view.summary==="登录服务要求邮箱验证码","old data invented password verification, new mail or CLI controls");
 else assert(view.summary===prompt,"specific prompt lost its evidence");
}
for (const outcome of ["canceled","interrupted"]) {
 const stopped=Browser.describeJob({...base,status:outcome,operationStatus:outcome,canDownload:true});
 assert(stopped.terminal&&stopped.status.code==="operation_"+outcome&&stopped.summary.includes("停在邮箱验证步骤")&&stopped.summary.includes("已有授权文件仍可下载")&&help(stopped),"stopped email step lost the actual outcome or existing grant");
}
for(const patch of [{status:"mfa_otp",stage:"totp"},{status:"working",operationStatus:"running"},{status:"completed",operationStatus:"succeeded"},{status:"completed",operationStatus:"failed",totpRecoveryPending:true},{status:"canceled",operationStatus:"canceled",stage:"oauth"}]) {
 const view=Browser.describeJob({...base,...patch});
 assert(!help(view)&&!view.summary.includes("邮箱验证步骤"),"historic email wait displaced authoritative status");
}
`)
}

func TestFrontendSavedFactorDoesNotImplyMailboxChallenge(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "accounts")
	frontendPollingRun(t, vm, `
const base={id:"fixture-otp",email:"fixture@example.invalid",hasTotpKey:true,lastOperationType:"relogin",status:"canceled",operationStatus:"canceled",stage:"email_otp"};
const badge=RepairUI.LoginMethodBadge({job:{...base,loginMode:"email_otp"}});
assert(content(badge)==="2FA"&&badge.props.title.includes("实际验证步骤"),"saved authenticator created a permanent email requirement");
const row=RepairUI.JobRow({job:{...base,loginMode:"password"},token:"fixture"});
assert(!findButton(row,"重发")&&!findMatching(row,n=>n.props?.placeholder==="6 位邮箱验证码"),"cancellation left an actionable code input");
assert(findMatching(row,n=>n.props?.className==="prompt-line").props.title.includes("停在邮箱验证步骤"),"account row did not explain where the action stopped");
assert(!requests.length&&!timers.size,"rendering the explanation issued requests");
`)
}

func TestJobLogsEmailChallengeDoesNotImplyResend(t *testing.T) {
	vm := jobLogsVM(t)
	for _, message := range []string{"email_otp_requested · running", "登录服务直接要求邮箱验证码，本次尚未提交密码", "密码已通过，登录服务还要求邮箱验证码", "已请求重发，请查收新的邮箱验证码"} {
		got := parseLogsFixture(t, vm, "", []map[string]any{{
			"stage": "email_otp_requested", "operation": "relogin", "status": "running", "message": message,
		}})
		want := message
		if strings.HasPrefix(message, "email_otp_requested") {
			want = "登录服务要求邮箱验证"
		}
		if len(got) != 1 || got[0].Kind != "progress" || got[0].Message != want || !strings.Contains(got[0].Raw, message) {
			t.Fatalf("unexpected challenge history: %+v", got)
		}
	}
}

func TestJobLogsPasswordFallbackRemainsVisibleProgress(t *testing.T) {
	vm := jobLogsVM(t)
	got := parseLogsFixture(t, vm, "", []map[string]any{{
		"stage": "password_login_unavailable", "operation": "reset-2fa", "status": "running",
		"operationStatus": "running", "level": "info", "message": "password_login_unavailable · running",
	}})
	if len(got) != 1 || got[0].Kind != "progress" || got[0].RoutineNetwork || got[0].Abnormal || got[0].PhaseLabel != "账号登录" || got[0].Message != "当前会话只提供邮箱验证，正在继续" {
		t.Fatal("available email-only method became a failure or hidden routine request", got)
	}
}
