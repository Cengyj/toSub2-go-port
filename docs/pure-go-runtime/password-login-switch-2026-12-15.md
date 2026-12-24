# 邮箱验证页切换密码登录：抓包依据与修复

分析日期：2026-12-15。来源为用户复现后提供的 `auth.openai.com.har`，共 193 条请求。以下编号从 0 开始。分析只读取本地抓包及其保存的公开 JavaScript 文本，没有重放请求、执行脚本或使用抓包中的凭据登录。本文件只记录接口、字段结构及字段之间的关系，不记录邮箱、密码、Cookie、会话标识、`auth_page` 值或 MFA 因子标识。

## 实际发生的请求

| Entry | 请求 | 观察到的结果 |
| --- | --- | --- |
| 3–4 | `GET /oauth/authorize` → `GET /email-verification?auth_page=…` | 初始页面为邮箱验证页；请求成功不等于该账号只能使用邮箱验证码。 |
| 95 | `GET /api/accounts/client_auth_session_dump` | 当前会话的 `email_verification_mode` 为 `passwordless_login`；`login_methods` 同时包含 `{type: "passwordless_otp"}` 与 `{type: "password"}`。 |
| 107 | `POST /api/accounts/passwordless/send-otp` | 浏览器在邮箱页面发送一次验证码；响应类型为 `email_otp_verification`，仍返回相同的两种登录方式，并通过 `continue_url` 返回更新后的 `auth_page`。 |
| 133 | 加载密码页面的公开 JavaScript | 用户选择密码入口后加载密码路由。没有对应的 `GET /log-in/password` 文档请求，也没有单独的“切换登录方式”提交接口。 |
| 162 | `GET /api/accounts/client_auth_session_dump` | 同一会话仍明确提供密码方式。 |
| 164 | `POST /api/accounts/password/verify` | JSON 请求体只有 `password`；HTTP 200，响应类型为 `mfa_challenge`，继续地址进入 MFA 页面。可据此确认本次密码验证已推进到 MFA。 |
| 187 | `POST /api/accounts/mfa/issue_challenge` | HTTP 200，开始后续 MFA 验证。 |

抓包没有显示完成 MFA 验证、OAuth token 兑换或最终授权成功，因此不能用它证明完整授权已经完成。它足以证明本次邮箱页面存在密码登录选项，并且用户切换后成功提交密码、进入 MFA。

## 公开脚本补充的协议规则

Entry 32 的邮箱页面脚本使用本次 `client_auth_session` 中的 `email_verification_mode` 与 `login_methods` 决定是否展示密码入口。对于 `passwordless_login`，当方法列表明确包含 `password` 时，入口指向 `/log-in/password`。注册模式使用另一个密码页面，不能把注册和登录混为一谈。

Entry 33 的 `AuthSessionLink` 与 entry 7 的公共运行时代码一起说明：点击入口是前端路由切换，不会新建授权事务。链接会保留当前页面的 `auth_page` 查询参数。密码路由（entry 133）随后调用 `/api/accounts/password/verify`；没有必须先请求一次密码页 HTML 的步骤。

`auth_page` 是页面选择状态，必须按当前会话携带：

1. 初始邮箱页查询参数中的值用于 `client_auth_session_dump` 的 `OpenAI-Auth-Page` 请求头。
2. 前端路由从邮箱页切到密码页时保留同一个值；密码 API 的 URL 没有此查询参数，而是通过 `OpenAI-Auth-Page` 请求头传递。
3. 服务响应中的可信 `continue_url` 若返回新的 `auth_page`，下一页面使用新值。抓包中，entry 164 的请求头与 entry 107 的继续地址一致；entry 187 的请求头与 entry 164 的继续地址一致。
4. `client_auth_session_dump` 不提供单独的 `auth_page` 响应字段，本次响应头也不提供此值。不能从会话 ID 推导或随机生成它。

上述规则同时得到抓包字段关系与公开脚本的支持。单次抓包不能独立证明服务端在所有版本都拒绝缺少此请求头的请求；实现应遵循实际页面协议，不依赖其可省略。

密码请求还携带当前运行时生成的 `OpenAI-Sentinel-Token`。已有协议会话、设备、CookieJar 与动态脚本会话需要保持一致。抓包中的遥测追踪头不能作为认证凭据复制；抓包中的 Sentinel token、页面标识和 Cookie 也不能复用。

## 当前行为：密码登录是主流程

按用户明确要求，密码登录不再作为可选开关。授权弹窗、设置／重置 2FA 弹窗和提交参数均不再提供密码方式开关；协议层根据当前操作加载的密码执行统一规则。首次授权、重登、设置／重置 2FA 前的登录、2FA 完成后的重新授权，以及单条与批量操作都采用这条规则。ChatGPT 与 BPS 均支持自动选择当前会话提供的密码方式。

有保存的密码时，先到可信邮箱页会读取当前会话声明，核对账号、会话 ID、`passwordless_login` 模式及方法列表。明确提供 `password` 时，保留 Cookie、设备、`auth_page`，在原会话切换至密码路径并调用原密码验证流程。无需另开授权事务，也不为了切换而发送或重发邮箱验证码。

没有保存密码，或服务明确只提供邮箱验证码方式时，继续邮箱流程。直接到密码页但没有密码时，保留手动输入密码的原行为。会话身份不匹配、声明缺失或矛盾、读取失败、操作取消时，不猜测密码入口。

密码通过后要求的邮箱验证或 MFA 仍需完成，不能重新选择密码来绕过后续验证。已有邮箱自动取码功能继续可用；登录前保留邮箱基线读取，避免把旧验证码当成本次验证码。完成本地保存不建立登录会话。

`auth_page` 仅在本次操作内存中按可信继续地址传递，不跨来源发送、不进入公开日志、不持久化为可恢复登录会话。兼容抓包中的 `email_otp_verification` 页面类型和旧 `email_verification` 类型。

旧页面可能仍提交 `requirePasswordLogin`。支持登录和 2FA 的接口只兼容读取布尔值后丢弃，不保存为任务选择；即使旧页面发送 `false`，也不能关闭默认密码主流程。无关操作和非布尔参数仍按接口契约拒绝。任务清理中的旧字段删除仅用于兼容历史内存输入，不代表仍提供开关。

## 问题定位

原实现只按初始页面路径决定密码或邮箱，没有处理登录页同时提供多个方式的情况。最初修复将密码切换做成显式开关，又遗漏了重置 2FA 入口；用户北京时间 2026-12-15 12:05 的 `reset-2fa` 日志显示「正在按照登录页面的默认方式继续」，确认该次没有触发密码切换。

最终修复把决策下移到协议主流程，移除前端、runner 和 2FA 后续授权对开关的依赖。每次执行都使用当前已加载凭据，不再受单账号/批量入口、弹窗状态或旧开关值影响。

## 验证范围

回归使用合成账号及本地服务验证 console → workflow → production runner → 协议路径，覆盖有密码默认切换、无密码走邮箱、服务明确只提供邮箱、后续 MFA/邮箱验证、ChatGPT/BPS、2FA 与多账号 batch。真实 HAR 仅用于核验接口和字段关系，不作为可重放测试数据。

2026-12-15 完成验证：

- `internal/protocol`、`cmd/tosub2`、`internal/application`、`internal/console` 全包测试通过。
- Chrome 中的 2FA 活动展示、账号轮询回归通过；日志隐私和凭据更新重启的定向测试通过。
- `go run ./cmd/build-web -build-go`、`go run ./cmd/build-web -check` 和 `git diff --check` 通过。
- 确认无运行中任务后，已重新构建并重启本机 `http://127.0.0.1:4401`。健康检查通过，实际提供的 JavaScript 与两份构建产物字节一致，旧密码开关和请求字段已移除。
- 重启前后 6 个账号及其状态一致，没有自动发起真实账号操作。

本地测试通过不等于已替用户完成真实账号的登录或 2FA 重置；真实 HAR 仍仅用于只读协议核验。
