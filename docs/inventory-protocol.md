# 凭证库存的目标协议与验收范围

库存读取已保存服务配置中的管理地址及密钥。CPA 使用 Bearer 管理鉴权，Sub2API 使用 x-api-key。库存观察、上传准备、上传回执、核实结果与清理回执分别记录。浏览器读取库存状态时只访问本地数据。

## 依据的源码

- Sub2API 对接 Cengyj 的 `production` 分支，版本 2.25.0，提交 `d2b22bc5`。受限管理密钥由 12 字节随机标识和 32 字节随机秘密生成，均使用小写十六进制。请求使用 `x-api-key`。[密钥生成](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/service/custom_admin_keys.go) · [权限说明](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/docs/admin-api-keys.md)
- CPA 核对版本为 8.0.76，源码包 SHA-256 为 `a5df3ea46a239893930f78c6f98cc1ab04fdfbdf2fcc534fa31cad1557c4189a`。[源码](https://github.com/router-for-me/CLIProxyAPI/tree/7df56074b252384d878ec4fca840552c6fb5236e)

## Sub2API 密钥配置

在 Sub2API 的「系统设置 → 安全 → 管理员访问密钥」创建受限密钥。将写入规则限制在 OpenAI、OAuth 和实际要管理的分组。未分组账号需要单独勾选。创建或轮换后复制一次性显示的完整密钥，到本控制台「服务配置 → Sub2API」输入并保存。使用环境配置的部署同步更新 `SUB2API_ADMIN_API_KEY`。保护存储保存的旧密钥需要替换。

| 操作 | 上游权限与范围 |
| --- | --- |
| 查询账户 | 资源规则 `accounts.read`。列表总数仅包含允许读取的记录。 |
| 库存巡检 | 使用同一项 `accounts.read` 权限，在可见范围内按 OpenAI 平台和 OAuth 类型分页读取。指定号池时按响应中的可见 `group_ids` 筛选。 |
| 手动删除远端账号 | 读取候选需要 `accounts.read`，删除需要对该账号授予 `accounts.delete`。共享账号的删除会影响它所属的全部号池。 |
| 导入 Codex OAuth | `accounts.create`、`accounts.credentials`、`accounts.schedule`。本控制台默认提交会话指纹，需 `accounts.network`，代理和 WebSocket 选项也使用该权限。模型白名单还需 `accounts.models.write`，更新时显式指定分组还需 `accounts.groups`。 |
| 账号管理中更新已有授权 | 通过回执中的账号 ID 读取详情，需要该账号的 `accounts.read`。确认错误后调用 Sub2API 的清除错误操作，需要 `accounts.recover`。 |
| 读取分组或代理选项 | 对应的 `groups.models.read` 或全站 `groups.read`，以及 `proxies.read`。每项查询独立鉴权。 |

补充策略统计管理密钥可见、由 Sub2API 标为 OpenAI OAuth 且属于已保存号池范围的账号记录。服务配置选中多个号池时取并集，按远端账号 ID 计一次。服务配置未选号池时只统计可见的未分组 OAuth。在 2.25.0 中，有分组的账号必须至少命中一个授权分组才对密钥可见，响应中会带上命中的分组。未分组账号只有在密钥获准读取时才会出现在列表中。[上游分组授权](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/pkg/adminaccess/policy.go#L55-L99)

普通账号列表、库存巡检与自动派发前复核在每页请求中传入 `platform=openai&type=oauth`。号池错误检查另传 `status=error`。数据库先应用这两个类型条件和 `accounts.read` 可见范围，再对同一查询计数并按 ID 升序分页。受限列表接口只返回可见的 `group_ids`，库存取齐各页后按所选号池筛选。巡检只使用这个账号列表接口。[受限列表处理器](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/handler/admin/custom_admin_key_accounts.go#L79-L101) · [平台与类型条件](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/repository/account_repo.go#L1509-L1517) · [可见范围、计数与分页](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/repository/custom_admin_key_scope.go#L20-L51)

若响应意外包含其他类型，客户端按原始响应核对页码、页大小、总数、条数和 ID 唯一性，只保留明确匹配的 OAuth。整页都是其他类型时继续读取下一页。平台或类型缺失、分页矛盾、OAuth 分组数据无效时，巡检报告范围待核实并暂停自动修改。

每个远端编号对应一条数据库账号记录。上游支持与父账号共用授权的 Spark 影子账号，两者都可以标为 OAuth。受限列表隐藏父子关联与授权身份，策略按可见账号逐条计数。该列表未提供额度时，额度条件本轮不参与计算。名称或账号编号无法证明独立额度。[Spark 账号与授权归属](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/service/openai_quota_service.go#L20) · [受限响应字段](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/handler/admin/custom_admin_key_accounts.go#L18-L50)

若同一账号列表返回 Sub2API 完整响应，库存直接读取其中已有的 5 小时与 7 天用量快照。每个窗口使用远端测量时间，存在字段版本时核对用量与重置时间属于同一版本。窗口重置或测量满 10 分钟即过期。上游将零秒倒计时写为采样时刻的整秒；当该次实测用量也恰为零时，这条重置后的读数自采样时起有效 10 分钟。可调度账号按用户与工作区归并，取两窗口中较低的剩余百分比。缺少身份、窗口或重复身份读数冲突时保留逐项数据，合计待核实。此读取复用账号列表请求。[上游快照字段](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/service/openai_quota_service.go#L780-L814)

升级后的当前策略页等待按 OAuth 范围取得新观察。过去用 OpenAI 全站监控与账号列表比对的记录保存在运行历史。旧版因监控权限或范围差异产生的暂停会在下次操作时重新判断。管理连接实际返回的 401、403 或 423 仍需按提示核对。

库存中的 Sub2API 手动上传使用服务配置保存的号池，通过逐条创建接口上传用户所选凭证。成功回执确认账号保存及远端 ID，健康与额度仍待核实。该版本的创建模式缺少实例级查重，上传前可在 Sub2API 核对账号是否已存在。库存记录保留本项目已派发凭证的使用状态。

运行记录从本版本开始保存本轮策略、首次及末次观察摘要，可回看读到的凭证数、确认正常数、合计剩余额度和当时的阈值。旧记录显示历史文件中已有的数值，缺失的读数或阈值标记为未记录。

账号管理的手动上传和授权后的 Sub2API 同步使用受限导入，逐账号返回新增或更新。同一实例已有库存上传记录时，其他账号仍可正常同步。发送前会检查本地 token 指纹和授权身份。可刷新授权还要核对目标工作区与成员，同一工作区中的不同已知成员分别处理；缺少成员身份时，上游可能按工作区更新已有记录，因此仅暂停与该工作区库存绑定或待核实派发重合的同步。仅含 access token 的导入由上游按该 token 匹配。服务端在事务中选择并复核更新对象，受限协议无法预先指定候选账号 ID。若其他客户端改变远端记录的授权归属，本地只能根据已知绑定检查。号池巡检可列出错误记录，字段不足以核对授权身份时在目标服务核对。[上游候选匹配](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/repository/custom_admin_key_scope.go#L165-L251) · [事务内身份复核](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/handler/admin/custom_admin_key_codex_import.go#L132-L164)

账号管理的手动上传与授权后上传共用同一流程。收到 `updated` 后按远端 ID 检查账号，状态为 `error` 时调用 Sub2API 的 `clear-error`。完整账号详情能识别仍生效的 OAuth 401 临时冷却。受限详情隐藏冷却原因，显示 `active` 时只能确认账号的公开状态。停用或过期的账号保留现状。恢复接口会一并清除该账号当前的临时限流，持久调度开关由 Sub2API 保留。恢复回执不明确时只读复核，仍无法确认时显示“凭证已更新，状态待核实”。[Sub2API 恢复实现](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/service/admin_account.go)

如果更新回执中的远端编号已关联本地库存，账号管理会照实显示已更新的数量和需核对的编号。授权后同步也会把这个编号写入任务日志。核对使用同一次上传的回执和本地记录。

## 观察、派发与清理

| 能力 | CPA 8.0.76 | Sub2API 2.25.0 |
| --- | --- | --- |
| 列表与范围 | `GET /v8/management/credentials?page=…&page_size=100`。核对时间、页码、页大小、总数、has_more、每页实收条数及全程唯一文件名、auth_index。统计所有来源的 Codex OAuth。无分组参数。 | `GET /api/v1/admin/accounts?platform=openai&type=oauth&page=…&page_size=100`。逐页核对平台、类型、页码、条数、总数和唯一 ID。 |
| 可调度与健康 | 要求 account_type=oauth、status=active、disabled=false、unavailable=false，以及该授权的当前 WHAM 成功证据。遇 weight=0 时读取管理端 routing/strategy。加权轮询排除，普通轮询与 fill-first 继续核实。SIWC 多层授权保持未知。 | 预览按 `status` 展示已启用、已停用、异常或已到期，按 `schedulable` 单列调度开关。账号列表未提供 OAuth 授权健康、实时限流和过载的实测结果。 |
| 额度来源和副作用 | `POST /v8/management/requests/api-call`，转发固定的 `GET https://chatgpt.com/backend-api/wham/usage`，管理端用 auth_index 解析当前 Codex token，按当前目标代理设置出站。该版本对普通 Codex 取现有 token。接受外层管理状态、内层上游状态和 JSON 窗口三层校验。管理服务器的 HTTP 客户端有自己的重定向策略，操作者须信任该实例及其代理。 | 受限响应隐藏 extra 和窗口用量。可能参与调度的 OAuth 条目在身份、健康和期限内的窗口数据取得前保持未知。该巡检只读账号列表，额度查询、授权刷新和生成式探测的调用次数为零。 |
| 单项身份与状态 | 完整列表接收目标 auth_index 与 workspace，当次 WHAM 的 user_id、account_id 确定独立容量。自有记录同时从 `/credentials/download?name=…` 读回最新源文件，在内存中核对 note、身份、client 和当前材料代际。外部文件名只投影摘要。 | 可读取脱敏账号和可见分组，账户名称和上传备注无法单独证明当前 OAuth 身份。 |
| 创建 | 取操作 ID 摘要构造 `tosub2-stock-<digest>.json`，设置相同的 note 绑定，写入前确认该文件名的下载接口返回业务 404。自动补充另做全表查重，手动上传只核对此次操作的文件名。单条 `POST /v8/management/credentials?name=…` 只接受精确 200 和单项 `{"status":"ok"}` 保存回执。 | 使用单项 POST /api/v1/admin/accounts/import/codex-session，显式传 group_ids。库存设置 update_existing=false，自动派发前复核所有可见 OAuth，按可见记录数量判断缺口并检查操作绑定。逐项动作和远端 ID 用于确认保存。 |
| 删除与恢复 | 限本功能的上传绑定、当前文件身份和材料摘要、当次上游 401，以及目标最近十分钟独立记录的 renewal_event，当前 requires_sign_in 与明确终态刷新错误须一致。发送前再查整表、单项文件及 WHAM。仅对精确文件名发送一次 DELETE。收据不明时，以新鲜完整列表和下载端点的单项业务 404 核实消失。 | 手动选择并确认一个账号后，控制台按当前号池与来源重新观察，向 `DELETE /api/v1/admin/accounts/:id` 提交一次请求。受限列表缺少当前授权永久失效的证据，仅凭账号异常或停用无法触发自动删除。 |

Sub2API 删除成功时返回 HTTP 200、`code=0`、匹配的 `data.id` 和删除前的 `data.status`。控制台保存回执并刷新远端观察。403 表示删除未获准。404 可能表示账号已不存在或超出密钥的删除权限。请求发送后连接中断、返回 5xx 或成功回执与所选账号不符时，操作记为待核实。再次查询同一操作编号只读回已记录的结果。[上游受限删除处理器](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/handler/admin/custom_admin_key_accounts.go#L137-L183) · [事务内的账号权限检查](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/service/custom_admin_key_accounts.go#L175-L218)

管理 HTTP 401 表示密钥无效或已失效，403 表示权限不足，423 表示目标管理服务锁定。该轮停止后续请求，新操作使用当前服务配置。CPA 完整列表、路由策略、逐条文件下载和 WHAM 转发的外层管理拒绝均中止整轮观察。CPA 内层 401/403 表示该授权被拒绝，429 表示限流。5xx、超时、管理端失败及一次授权拒绝均保留诊断。清理的终态代码限 `refresh_token_invalidated`、`refresh_token_expired`、`refresh_token_reused`、`token_revoked`。每轮重新检查该事件时间。重复读取旧缓存不会延长其期限。

CPA 删除前复核遇管理拒绝时，尚未发送 DELETE。实际 DELETE 的 401/403 或 423 是已发送后收到的管理拒绝。DELETE 的 404、5xx、取消或缺少规定的单项成功回执进入待核实状态，后续以完整名录和单项文件查询核对。CPA 8.0.76 会在文件已被移除但登记表更新失败时返回 500，单次错误回执无法单独决定远端状态。

CPA 采用内层 HTTP Date 和 Age 计算观察年龄。缺少有效 Date 时保留上游状态码与接收时间，健康及窗口时效待核实。终态清理另要求内层 Date 在一分钟内且无正数 Age。独立续期事件必须覆盖目标实际文件的修改时间，以及已知的创建、采纳、最近刷新和续期成功时间。缺少文件修改时间或文件替换晚于该事件时，保留远端文件并等待当代证据。

受限列表返回的账号 ID 稳定，但用户、workspace、OAuth client、授权代际与各窗口额度在该响应中不可见。保存回执可以确认一次导入的动作与目标账号 ID，后续健康和额度等待独立证据。[受限账户投影](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/handler/admin/custom_admin_key_accounts.go) · [Codex 导入](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/handler/admin/custom_admin_key_codex_import.go)

窗口剩余百分比用十进制有理数换算为万分位，四舍五入一次。各独立身份取适用窗口中的较低值，合计直接相加。例如 5%、10%、8% 合计为 23%。观察有效十分钟，窗口自身的更早重置时间提前结束有效期。CPA 按 18000 秒和 604800 秒窗口分别归类。一个窗口缺失时保留已观察的另一个。仅额度归属和两个计量窗口均可核实的正常独立身份进入完整总量。来源未声明的单窗口例外保持未知。credits、消耗金额、token 数和额外功能窗口另有计量单位。

## 格式转换与其他客户端

导入支持两种 Sub2API 导出头：`type=sub2api-data, version=1, accounts`，以及当前 2.25.0 导出的 `exported_at, proxies, accounts`（省略 type/version）。后一种要求有效的 RFC3339 导出时间和显式代理数组；显式声明了未知格式或版本时仍拒绝，不能借缺少标记绕过逐条 OAuth client 和身份校验。[导出结构与生成代码](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/handler/admin/account_data.go)。账号里的 Unix 秒数到期时间与时间字符串均可解析。原文、未知扩展、大整数和显式零值保留在受保护源材料中，浏览器预览只统计可识别条目，正式导入逐条给出回执。

库存保护原始 CPA 原生文档或 Sub2API 源配置。CPA 使用保存的优先级和权重。Sub2API 手动上传和自动补充都使用“服务配置 → Sub2API”保存的全部目标号池、代理、并发、负载因子、优先级、模型和指纹设置。例如服务配置选中 7、19 两个号池，巡检读取两个号池内的可见 OAuth，上传请求带上 7、19。自动补充按密钥可见的完整 OAuth 列表检查远端总量上限。受限接口无法判断外部导入的两个账号是否共用一个 grant。目标支持自动暂停，受限新建允许默认计费倍率 1。请求时区和 BPS 扩展需按目标服务能力设置。来源 URL、issuer、代理地址、模型路由、旧额度缓存与未知扩展只保留在受保护副本中。

Sub2API 2.25.0 在创建时还会应用目标实例自己的 OAuth 初始化策略。该策略启用且匹配 OpenAI 时，可以覆盖请求中的号池、并发、优先级、负载因子与初始模型。创建回执只含动作与账号 ID。排查实存值时可用回执中的 ID 在目标账号详情核对，并查看该实例的 OAuth 初始化策略。[目标创建入口](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/service/admin_account.go#L555) · [上游初始化字段](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/service/oauth_auto_config.go#L229-L236)

CPA 目标以文件名替换，Sub2API 创建缺少跨客户端强制唯一身份约束。操作绑定及发送前、发送后核对覆盖本程序的领取、投递与恢复。不同客户端在最后核对与请求落地之间仍可能修改远端，同主机租约不能约束这些客户端。每次派发独立保存实际请求材料摘要。授权刷新、远端已保存、健康状态、额度和删除分别核实。

## 隔离验收与规模

Sub2API 的 2026-11-25 测量使用按 OAuth 类型过滤的分页接口，CPA 沿用 2026-11-24 的测量。在 Darwin 27.2.0 arm64、Apple M6、16 GiB、Go 1.27.4 下测量。每组 20 次完整观察，使用新建的 loopback HTTP 监听器、真实分页和投影代码、纯合成账户。累计分配与观察结束时的 Go 堆内存包含目标适配器和合成服务端。关闭耗时是观察结束后关闭本地夹具的时间。

| 目标与记录数 | HTTP 请求 / 轮 | 最大并行请求 | 观察 p50 / p95（ms） | 累计分配 p50 / p95（MiB） | 轮末堆内存 p50 / p95（MiB） | 夹具关闭 p50 / p95（ms） |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Sub2API 100 | 1 | 1 | 1.059 / 1.561 | 0.588 / 0.698 | 2.485 / 3.162 | 0.009 / 0.018 |
| Sub2API 1000 | 10 | 1 | 7.081 / 8.120 | 6.290 / 6.523 | 4.802 / 5.496 | 0.008 / 0.009 |
| CPA 100 | 101 | 4 | 7.343 / 7.681 | 7.819 / 8.088 | 2.118 / 2.550 | 0.006 / 0.008 |
| CPA 1000 | 1010 | 4 | 47.91 / 50.61 | 54.87 / 55.75 | 6.294 / 7.578 | 0.007 / 0.009 |

```sh
go test -count=1 -race ./internal/inventoryremote
go test -count=1 -run '^$' -bench BenchmarkInventoryObservation -benchtime=1x ./internal/inventoryremote
scripts/inventory-target-fixtures.sh cpa
```

Sub2API 2.25.0 的上传验收使用上述固定提交的源码和回环 HTTP 合成夹具。更新本地容器后，已在已配置目标只读核对 OAuth 分页、可见记录数量和本地观察读回。真实账号上传、目标对写入字段的最终处理、授权健康与剩余额度尚待外部验收。

早期发布版夹具使用临时配置和临时管理密钥。CPA 8.0.76 镜像前缀 `f6b9ed3d94b0` 在隔离网络内完成空库读取、单条合成授权提交和绑定读回。WHAM 转发因隔离网络不可达，窗口状态为查询失败。早期 Sub2API 发布版演练使用镜像 `sub2api-cengyj:6b27cec`、临时数据库及受限测试密钥，验证了管理端 423 的准入回执。
