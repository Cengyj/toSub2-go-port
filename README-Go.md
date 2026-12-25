# toSub2 Go

[统一号池监控 v3](docs/unified-monitor/README.md)按 Sub2API 和 CPA 分别保存策略，只有已应用的目标参与自动巡检。切换服务只修改页面草稿。只支持完整的 v3 文件，旧版策略不能运行、迁移或覆盖当前配置。控制台静态资源嵌入 Go 程序，发布时需要使用同一版生成资源重新编译。参见[桌面界面及发布验证](docs/unified-monitor/evidence/desktop-layout/README.md)和[v3 原始测试记录](docs/unified-monitor/evidence/pipeline-v3/testing-summary.json)。

[登录后重置 2FA](docs/pure-go-runtime/totp-reset.md)：保留本次密钥与因子绑定；网站明确确认激活后直接保存，不额外查询验证器列表。激活结果不明才只读核对，不重发激活。

账号凭据、服务配置密钥（含 CPA）、凭证库存和恢复记录统一保存为私有权限的明文 JSON，不再额外加密。新安装无需初始化主密钥；[早期 Linux 持久化修复](docs/pure-go-runtime/linux-credential-persistence-2026-11-17.md)保留为历史记录。旧加密格式的读取与导入兼容已移除，当前部署见 [部署说明](docs/go-deployment.md#docker)。

支持 [Sub2API / CLIProxyAPI（CPA）推送目标选择](docs/pure-go-runtime/cpa-upload.md)。在服务配置中保存 CPA 管理地址和管理密钥后，可手动单条／批量推送，或在重登、2FA 弹窗中选择授权后推送目标。两端只推送兼容的 ChatGPT/Codex 授权。CPA 密钥由服务端保护，不保存在浏览器中。

[账号用量与状态查询](docs/pure-go-runtime/account-insights.md)和[推理探针](docs/pure-go-runtime/account-quality.md)支持在自动功能关闭时手动执行。服务端定时采集和上传前检查需要分别在服务配置中显式开启。

当前功能契约、修改依据与实际验收状态见 [功能台账](docs/refactor-ledger.json)；[原维护台账](docs/maintenance-review-2026-11-10.md)、[第一轮质量优化](docs/quality-review-2026-10-31.md)及[第二轮增量优化](docs/quality-review-2026-10-31-round2.md)保留其历史版本的验收范围。升级、回退及故障恢复见 [部署说明](docs/go-deployment.md#可重复验证与安全升级)。

当前程序只使用 Go 认证：Go HTTP/TLS 与同一可执行文件中的 Sobek worker 执行原版协议流程。旧运行模式、选择参数、Node、Python 和 Chromium 自动化已移除。网页控制台仍在用户的普通浏览器中使用。

## 构建与运行

需要 Go 1.26.0 或更高版本：

模块保留 Go 1.26 最低兼容性，`toolchain go1.27.4` 固定当前生产构建工具链（修复已确认的标准库漏洞）。默认 Go 工具链选择会使用该版本；离线构建应先准备相同工具链。`GOTOOLCHAIN=go1.26.0` 仅用于最低版本兼容验证，不作为当前生产安全基线。

```sh
make build
./bin/tosub2 --host=127.0.0.1 --port=4399 --output-root=/absolute/path/to/private-data
```

`make build` 通过 `go run ./cmd/build-web -build-go`，先调用 Go esbuild API 从 `web/src` 与 `web/vendor` 构建网页，再以 `CGO_ENABLED=0` 编译主程序。`make frontend` 只更新 `web/dist` 与 `cmd/tosub2/web/dist`。浏览器库及许可证已保存在项目中，不需要包管理器安装。只验证并编译现有嵌入资源可运行 `go run ./cmd/build-web -check -build-go`；裸 `go build` 不参与此构建锁和一致性检查。

发布现有资源前用 `go run ./cmd/build-web -check` 检查两份产物与当前源码逐文件一致，检查不会覆盖产物。同一工作区的前端构建、检查和正式 Go 构建使用同一进程锁，持有到所有目标编译及候选发布结束；第二个并发命令明确失败。锁由操作系统在所有者退出时释放，不应删除 `.build-web.lock`。编译器读取私有模块副本中的源码和嵌入资源，输出暂存候选；编译失败保留原程序，普通发布失败回滚。强制终止所有者后，仍运行的编译器不能发布最终程序；其暂存目录可能保留，确认相关进程退出后才能清理。跨文件或两份前端目录的切换不具备进程崩溃原子性，中断后须重新构建并检查再发布。CI 同时拒绝遗漏提交的生成文件。

`TOSUB2_BUILD_DIR=/absolute/temporary/path ./scripts/build.sh`（交叉构建同样支持）可将候选程序及运行时许可证输出到独立目录；`scripts/verify.sh` 默认在临时目录构建，不覆盖工作区已有程序。输出目录须在 `cmd/tosub2`、`internal` 以外，避免把候选目录再次复制进源码。构建副本只包含当前模块的 `go.mod`、`go.sum`、`cmd/tosub2` 和 `internal`，不会复制运行数据；正式构建期间仍应停止编辑源码，构建锁不限制编辑器写入。

打开 `http://127.0.0.1:4399`。页面请求 `/api/bootstrap` 获取后续 API 使用的 token；可通过 `TOSUB2_CONSOLE_TOKEN` 指定 token，API 支持 `Authorization: Bearer TOKEN` 或 `X-Console-Token`。服务默认只监听 loopback。更新前端并重启后，应刷新已打开的页面。

macOS 默认 4401 的隔离测试实例：

```sh
./scripts/local-legacy-macos.sh start
./scripts/local-legacy-macos.sh status
./scripts/local-legacy-macos.sh stop
TOSUB2_LOCAL_REBUILD=1 ./scripts/local-legacy-macos.sh restart
./scripts/local-legacy-macos.sh clean --yes
```

前端源码有变化时先执行 `make frontend`。`stop` 保留资料；`clean --yes` 删除本实例账号、任务、导出、日志。运行目录外的备份保留。完整范围见 [本地测试与卸载](docs/local-macos.md)。Docker、Linux、Windows 服务见 [部署说明](docs/go-deployment.md)。

## 命令行账号流程

不提供账号操作参数时启动控制台。常用入口：

```sh
./bin/tosub2 --email you@example.com --output-mode sub2api
./bin/tosub2 --complete-oauth-grant private/oauth-grant-job-0123456789abcdef0123.json
./bin/tosub2 --refresh-sub2api private/sub2api-import-oauth.json
./bin/tosub2 --email you@example.com --setup-totp
./bin/tosub2 --email you@example.com --add-password
```

默认仅输出 OAuth 授权文件，支持 `--output-mode sub2api`、`--sub2api-out`、`--complete-oauth-grant`、`--totp-result`、`--password-add-result`、`--workspace-id` 等参数；完整列表见 `--help`。登录 checkpoint、旧会话续接、session 和 WebOnly 导出入口已经移除。TOTP 和添加密码的私有结果默认保存到 `tmp/chatgpt-totp-setup.json`、`tmp/chatgpt-password-add-result.json`。

密码、TOTP、新密码和邮箱 API 可通过 `CHATGPT_LOGIN_PASSWORD`、`CHATGPT_TOTP_SECRET`、`CHATGPT_NEW_PASSWORD`、`CHATGPT_MAIL_API_URL` 提供。手动验证码和手机号从标准输入读取，输入 `q` 取消。密码保留首尾空白；验证码和手机号去除首尾空白。输入接受后任务转为 working，重复提交返回 409。自动邮箱轮询期间网页允许人工覆盖，CLI 仅在明确人工提示时读取输入。输入只属于显示时的账号、操作和提示。读取期间提示已经变化时，CLI 会停止任务并丢弃这行输入。已结束的任务不能用补交输入重新启动。

## 批量导入、凭据与恢复

批量导入只保存资料，需显式开始操作。带分隔符的结构化行按本次资料替换密码、TOTP 和邮箱取码配置，未提供的相应字段清空；只含邮箱的行继续复用已保存资料。自动密码被拒绝后会等待新输入，只有验证成功才保存新的已验证密码。邮箱 API 与账号密码是不同资料，缺少密码不保证能自动转为邮箱验证码登录。

**为什么手动登录正常，账号管理却要求邮箱验证码？** 首次授权和重登会建立独立会话，不沿用浏览器的登录状态。账号旁的「密码 + 2FA」表示保存的资料。本次需要哪些验证，以登录服务返回的步骤为准。

**密码登录是默认主流程，无需开关。** 有保存的密码时，首次授权、重新授权以及设置／重置 2FA 前的登录都会优先使用密码，单账号和批量操作一致。即使先到邮箱验证页，也会读取当前会话提供的方式，确认支持密码后自动在同一会话切换。

没有保存密码，或登录服务明确只提供邮箱验证码时，按邮箱流程继续；直接进入密码页而缺少密码时仍提示输入。密码通过后要求的邮箱验证或 2FA 仍需完成，已配置的自动收码保持可用。完成本地保存保持无登录行为。抓包和协议依据见[密码登录主流程修复](docs/pure-go-runtime/password-login-switch-2026-12-15.md)。

- 「本次尚未提交密码」表示登录服务直接进入邮箱验证。不能据此判断密码错误或 2FA 密钥失效。
- 「密码已通过」表示本次密码验证成功后，登录服务又要求验证邮箱。邮箱码和验证器生成的动态码不能互换。
- 「已请求重发」只在明确重发后出现，邮件是否送达仍需查看收件箱。旧日志中的「登录服务要求邮箱验证」无法区分前两种情况。

若验证页面来源不符、步骤互相矛盾或提交后仍停在邮箱验证页，任务会停止，不会自动重发或把该步骤记为通过。排查时只需提供操作时间、阶段和脱敏提示，勿发送密码、验证码或 2FA 密钥。

账号文本可写为 `邮箱----密码----2FA`。导入不再接收到期时间或套餐标记。检测到旧格式的时间尾缀时会提示行号，整批不会写入。移除末尾时间字段后再导入。重复导入会保留已设置的轮转时间和降智标记。

新账号从创建时起、新纯凭证从首次入库时起，默认在 5 小时后提醒轮转。已有记录保持原设置。点击套餐旁的“轮转”或“长效”，可按浏览器时区指定日期和时分，也可选“按小时”从保存时刻重新计时，默认选中 5 小时。切回长效只清除轮转提醒。右侧到期时间始终独立，已有的手动到期时间不会转成轮转提醒。点击胶囊中的星芒可在实心双星（不降智）与带向下箭头的橙色星芒（降智）之间切换。这些本地标记不触发探针、登录、上传或自动停用。详见[轮转提醒与导入说明](docs/pure-go-runtime/account-actions.md#轮转提醒)。

账号行直接提供重登授权、重置 2FA、删除、上传和日志按钮，“更多”中可查看账号资料卡、下载授权等；批量操作位于顶部工具栏。重登授权可选择成功后自动上传 Sub2API。账号资料卡展示当前保存的邮箱、密码、2FA 和收码配置，敏感字段默认隐藏。

**授权与刷新。** 登录统一使用 ChatGPT/Codex。CLI 可省略 `--authorization-method`，保留该参数时只接受 `chatgpt`。自定义 Codex 客户端可通过 `--codex-client-id` 或 `CODEX_CLIENT_ID` 指定。刷新和本地补保存须核对原授权身份。刷新中断后，只有已写入的内容与本次回执对应的完整结果匹配，才会认定写入已完成。

账号目录将不支持的授权标为 `unsupported`，该授权不能用于刷新、用量查询、探针或上传。登录账号可手动重登，新授权保存成功后再执行相关操作。纯凭证不能登录，请按[凭证导入流程](docs/credential-inventory.md)提供有效授权。

普通任务元数据、日志和公开列表 API 不保存密码、TOTP、Cookie、验证码、OAuth token、代理密码或管理员 key。OAuth 授权文件、纯 token 保存结果与受保护的业务结果仍是私有资料，输出目录应保持私有。

Cookie 仅保留于当次操作的内存 CookieJar；取消、结束或退出后，不保存或恢复登录会话。包括原仓库在内的任务级 `login-checkpoint.json`、session 导出、共享账号 Cookie 仓库和跨任务旧 Cookie 复用均已移除。已取得 OAuth token、轮换 refresh grant 和已确认激活的新密钥仅允许纯本地补保存。详见 [登录会话与历史数据清理](docs/pure-go-runtime/authentication-session-removal-2026-11-08.md) 和 [三轮严格复审](docs/pure-go-runtime/authentication-session-review-2026-11-09.md)。

| 平台 | 敏感凭据存储 |
| --- | --- |
| macOS | 私有权限的明文 JSON |
| Windows | 当前用户专属 protected DACL 下的明文 JSON |
| Linux / Docker | 私有权限的明文 JSON，默认持久化到输出目录；无需主密钥或独立密钥卷 |

保存继续执行身份与用途绑定、原子替换、目录同步和读回校验。公开配置 API 和日志仍不返回密钥；需要恢复编辑内容的私有配置接口继续要求认证并禁止缓存，浏览器不额外持久化服务密钥。文件本身含敏感资料，应保持输出目录和备份私有。

旧加密格式、系统密钥服务、主密钥文件及离线旧凭据导入均不再支持；原文件不会自动转换，遇到旧格式时明确报错并保留原文件。凭据目录固定为输出目录下的 `credentials`，旧 `TOSUB2_MAC_CREDENTIAL_ROOT`、`TOSUB2_MAC_KEYCHAIN_SERVICE` 和 `TOSUB2_CREDENTIAL_KEY_FILE` 不再使用。默认 Compose 只保留数据卷；当前版本不操作已有 Keychain、主密钥或密钥卷。

需要持久存储的操作在后端不可用时明确报错。短信订单和自动取码恢复资料同样依赖本地私有文件；重启后不恢复旧登录或旧验证码提交；供应商订单管理不代表认证会话仍可续接。已发起但未确认的完成/释放请求不会在重启后自动重复；请先到供应商核实。Sub2API 监控默认每 5 分钟运行，支持冷却、永久跳过、按套餐排除自动重登和只处理尚未发起的待同步授权；自动回传开始后若中断或结果未全部确认，会保留授权与目标并暂停，请核对远端后手动上传，不会重登或自动重放修改；管理员 key 不写入监控 JSON。账号列表展示授权元数据中的套餐，设置入口与识别范围见 [套餐显示与排除规则](docs/pure-go-runtime/account-plans.md)。

当次 Go 认证保留代理、TLS profile、UA、设备和 OAuth state/PKCE/client/redirect 绑定。等待密码、邮箱验证码、TOTP 和兑换回调码都在当前内存流程中完成；进程重启后必须发起新登录，不加载已保存的 callback code 或登录阶段。

OAuth code 换取 token 后先保存不含 Cookie、回调码及 PKCE 的纯 token 结果，再写最终导出。控制台只会恢复与任务结果标识匹配的 `oauth-grant-<结果标识>.json`。固定名文件不会触发自动建号、恢复或重试，清理时仍会核实文件归属。CLI 可显式指定当前格式的结果文件。输出失败使用 `--complete-oauth-grant <结果文件>` 只做本地保存，不再次消费 code。refresh token 轮换成功后先写目标旁的 `.<文件名>.refresh-grant-recovery.json`；重复命令验证源和目标身份后保存已经取得的结果，不重复 grant。多账号 JSON 只刷新首项，保留其他账号、业务字段与大整数。`REFRESH_GRANT_UNSAVED` 表示连结果文件也无法保存，此时不能保证补保存，程序不会自动重复 grant。

## 配置和网络

| 配置 | 默认值或用途 |
| --- | --- |
| `ONBOARDING_HOST` / `--host` | `127.0.0.1` |
| `ONBOARDING_PORT` / `--port` | `4399` |
| `ONBOARDING_OUTPUT_ROOT` / `--output-root` | `tmp/chatgpt-onboarding-console` |
| `TOSUB2_MAX_ACTIVE_JOBS` | 最大活动任务数，默认 20 |
| `TOSUB2_AUTH_TLS_PROFILE` / `--auth-tls-profile` | 认证 TLS profile，默认 `chrome146` |
| `TOSUB2_TLS_PROFILE` / `--tls-profile` | 独立 HTTP 路径的 profile，默认 `auto` |
| `TOSUB2_SENTINEL_SDK_URL` / `--sentinel-sdk-url` | 默认公开 Sentinel loader；HTTPS，loopback fixture 可用 HTTP |
| `CHATGPT_PROXY_URL` / `CHATGPT_PROXY_URLS` | 固定代理或代理池 |
| `TOSUB2_REQUEST_TIMEOUT_MS` | 默认 30000 |
| `TOSUB2_SHUTDOWN_TIMEOUT_MS` | 默认 10000 |
| `SUB2API_BASE_URL` / `SUB2API_ADMIN_API_KEY` | Sub2API 后端地址及完整管理密钥，能力取决于目标授权模式 |

Sub2API 在目标的「系统设置 → 安全」创建管理密钥，然后在「服务配置 → Sub2API」保存完整密钥。密钥前缀不能区分受限模式与全权兼容模式；分组、代理和模型配置分别验权。受限导入支持指纹模式，目标默认处理请求时区。[权限与巡检范围](docs/inventory-protocol.md)。自动重登已按 Sub2API 0.2.32 的全权兼容接口接通：逐账号核实身份、401 错误与版本后，更新原 ID 的 OAuth 凭据。资料不足时跳过，不根据密钥前缀统一禁用，依据及边界见[自动重登说明](docs/unified-monitor/automatic-repair.md)。

认证 HTTP、动态 SDK 请求与 `document.cookie` 使用同一 Go transport 和权威 CookieJar；JS 无法读取 HttpOnly cookie 或响应中的 Set-Cookie。支持 HTTP、HTTPS、SOCKS5、SOCKS5h 代理。已有认证会话不得任意更换代理或 TLS 身份；修改代理后需显式重新登录。

本机代理使用实际 loopback 地址；Docker 内的 `127.0.0.1` 指容器本身，访问 Mac 宿主代理可用 `host.docker.internal`。HTTP 403/429 表示已收到 HTTP 响应，不能据此认定 TLS 不兼容。`context deadline exceeded` 只说明预算耗尽，需结合阶段、请求数和状态排查；日志不会打印动态脚本、Cookie 或完整请求内容。

### 保存服务配置后怎样核实

- 显示“尚未结案”且明确拒绝了提交时，保留草稿，等在途工作结束再手动保存。若提示版本变化，先读取服务端版本，再决定采用哪一份。写入超时、结果未知或回执矛盾时，请先点“核对保存结果”或分项中的读取按钮。核对前不要重复提交。
- 在 Sub2API 编辑器中更换目标地址后，原密钥会暂时隐藏。请明确填写该目标的管理密钥后再读取选项或保存。尚未重填时改回原地址，可继续使用原密钥。保存时只能使用 `adminApiKey` 和 `groupIds`。重登开关和排除套餐在号池监控单独保存。
- Sub2API 已保存但尚未生效时，核实版本后点“应用已保存配置”。它只应用已保存的版本。若已有其他页面改过连接，请重新读取。配置已保存或已应用都不能证明远端当前可用。
- CPA 保持原地址时可留空密钥。换地址需要填写新密钥。要断开请清空整个地址，单独输入斜线会被拒绝。读取当前配置只能核对公开参数及有无密钥。仅本次运行的配置重启后需要重设。
- 浏览器只保留界面偏好。接码、邮件、代理及上传连接从服务端读取，不读取或迁移旧浏览器配置。遇到未配置提示，请在服务配置中明确保存。
- 自定义号码池重启后只恢复已用位置，旧订单不会恢复轮询。旧格式、损坏或无法读取的记录会阻止使用对应号码池。不要删除进度文件来解除提示，否则可能再次使用已分配的号码。
- 维护时可继续输入和取消已受理任务。“排空待核实”表示暂时无法检查本机工作占用，请检查数据目录与权限后重新读取。计数全为零也应等到显示“当前工作已排空”，再正常停服、备份或升级。

## 测试与边界

[四模块验证记录](docs/four-module-validation-2026-12-24.md)列出合成夹具、交互检查、复测命令和未覆盖项。历史部署结果只适用于记录中的版本。

```sh
go test ./...
go test -race ./...
go vet ./...
TOSUB2_LEGACY_RUNTIME_TEST=1 go test -count=1 ./cmd/tosub2 -run TestLegacyRuntimeProductionLoginAndResume
./scripts/build-cross.sh
```

`scripts/verify.sh` 先检查源码与两份 dist 一致，再执行全仓普通/race/vet、显式运行时夹具与构建，并单独检查 engine-probe 嵌套模块的编译、vet 和格式。修改前端后应先执行 `make frontend`。`scripts/test-container.sh` 在已有生产镜像中执行无外网的 Go 合成 fixture。Windows 上使用 `scripts/test-windows.ps1`；交叉编译不能替代 DACL 和服务现场验收。长请求与监控测试有显式启用条件，跳过不算通过。

宿主覆盖范围和资源限制见 [纯 Go 运行时](docs/pure-go-runtime/README.md)。单个/批量重置 2FA 支持可选退出所有设备，再重登授权并自动上传 Sub2API；使用方式、恢复行为及模拟验证见 [重置 2FA](docs/pure-go-runtime/totp-reset.md)。账号资料卡与原始信息导出均读取当前保存的资料，重置成功后使用新 2FA 密钥。当前线上 challenge、真实账号、短信/邮箱服务与 Sub2API 完整流程需独立验收。旧分支历史报告仅在外部备份中保留。
