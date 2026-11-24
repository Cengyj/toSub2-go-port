# 凭证库存的目标协议与验收范围

库存读取已保存服务配置中的管理地址及密钥。CPA 使用 Bearer 管理鉴权，Sub2API 使用 x-api-key。库存观察、上传准备、上传回执、核实结果与清理回执分别记录。浏览器读取库存状态时只访问本地数据。

## 依据的源码

| 目标 | 版本和提交 | 已核对的源码包 SHA-256 |
| --- | --- | --- |
| CLIProxyAPI | [8.0.76，7df5607](https://github.com/router-for-me/CLIProxyAPI/tree/7df56074b252384d878ec4fca840552c6fb5236e) | `a5df3ea46a239893930f78c6f98cc1ab04fdfbdf2fcc534fa31cad1557c4189a` |
| ranxi2001/sub2api | [2.24.1，0755d5e](https://github.com/ranxi2001/sub2api/tree/0755d5ef037f64d203828d0edcc513764b69e1d2) | `cd0650d4c7a1e1cc414130c69018e97907ff8057d03a16ca6b947b80f5537103` |
| Wei-Shaw/sub2api | [0.2.24，5c2982a](https://github.com/Wei-Shaw/sub2api/tree/5c2982a81b46e2142d0143d2f83c1ce9c4da1d24) | `264fa4d8bbab0b4a0323d0dc4bec31d5117e850e794fb3c1991cc405cf0ba213` |


## 观察、派发与清理

| 能力 | CPA 8.0.76 | Sub2API |
| --- | --- | --- |
| 列表与范围 | `GET /v8/management/credentials?page=…&page_size=100`。核对时间、页码、页大小、总数、has_more、每页实收条数及全程唯一文件名、auth_index。统计所有来源的 Codex OAuth。无分组参数。 | 复用账号完整分页器，要求 `/api/v1/admin/accounts` 业务 code=0、页码、页数、总数、逐页条数及全局唯一 ID。获取全部 OpenAI 记录后按 OAuth client、类型、group_ids 过滤。组外的身份也参与防重复检查。权限键 `adm_sc_` 可能只见到子集，库存无法核实全实例覆盖时停止自动操作。 |
| 可调度与健康 | 要求 account_type=oauth、status=active、disabled=false、unavailable=false，以及该授权的当前 WHAM 成功证据。遇 weight=0 时读取管理端 routing/strategy。加权轮询排除，普通轮询与 fill-first 继续核实。SIWC 多层授权保持未知。 | 检查 active、schedulable、禁调、配额重置时间、过载与自动暂停。最近独立的账户使用证据或有效的被动窗口支持健康判断。初建默认 active 的记录等待证据。父账号共享授权的 shadow 不另计数，使用 managed auth connections 的复合账户等待可证归属。 |
| 额度来源和副作用 | `POST /v8/management/requests/api-call`，转发固定的 `GET https://chatgpt.com/backend-api/wham/usage`，管理端用 auth_index 解析当前 Codex token，按当前目标代理设置出站。该版本对普通 Codex 取现有 token。接受外层管理状态、内层上游状态和 JSON 窗口三层校验。管理服务器的 HTTP 客户端有自己的重定向策略，操作者须信任该实例及其代理。 | 只读列表中的 `extra.codex_5h_used_percent`、`codex_7d_used_percent` 及各字段的 `codex_usage_field_versions` 纳秒时间。2.24.1 为合并后的字段提供独立版本。0.2.24 只有汇总更新时间时保留未知。普通 usage 查询可能发起生成式探测，2.24.1 的专用 `/openai/accounts/:id/quota` 可能取 token、保存快照和恢复调度。库存观察使用被动字段，可等待正常服务流量产生新观察。 |
| 单项身份与状态 | 完整列表接收目标 auth_index 与 workspace，当次 WHAM 的 user_id、account_id 确定独立容量。自有记录同时从 `/credentials/download?name=…` 读回最新源文件，在内存中核对 note、身份、client 和当前材料代际。外部文件名只投影摘要。 | 单项 `GET /api/v1/admin/accounts/:id` 可返回 Account DTO。库存使用带唯一 ID 的完整列表做组内/组外对账，兼容 detail-only 与 redacted DTO 的边界以实际字段为准。独立身份由目标凭证声明的用户、workspace 和 Codex client 联合区分。 |
| 创建 | 取操作 ID 摘要构造 `tosub2-stock-<digest>.json`，设置相同的 note 绑定，再次查重并确认同名文件下载返回业务 404。单条 `POST /v8/management/credentials?name=…` 只接受精确 200 和单项 `{"status":"ok"}` 保存回执。 | 使用 `POST /api/v1/admin/accounts` 单条创建，写入 notes 操作绑定和已确认目标分组，以响应中的正整数 ID、绑定、用户、workspace、邮箱及选定组核实保存。批量成功条数、模糊回执、5xx 保留待核实。创建时目标版本可执行自身的 OAuth 隐私设置逻辑。 |
| 删除与恢复 | 限本功能的上传绑定、当前文件身份和材料摘要、当次上游 401，以及目标最近十分钟独立记录的 renewal_event，当前 requires_sign_in 与明确终态刷新错误须一致。发送前再查整表、单项文件及 WHAM。仅对精确文件名发送一次 DELETE。收据不明时，以新鲜完整列表和下载端点的单项业务 404 核实消失。 | 两版均提供 `DELETE /api/v1/admin/accounts/:id`。普通 error_message 与 status 缺少当前 grant 绑定的独立终态证据，库存自动清理对这些版本返回“无法确认清理资格”。其他来源及此类记录可在目标控制台手动复核。 |

管理 HTTP 401/403 暂停目标，HTTP 423 提示去目标控制台核实管理准入。CPA 完整列表、路由策略、逐条文件下载和 WHAM 转发的外层管理拒绝均中止整轮观察。CPA 内层 401/403 表示该授权被拒绝，429 表示限流。5xx、超时、管理端失败及一次授权拒绝均保留诊断。清理的终态代码限 `refresh_token_invalidated`、`refresh_token_expired`、`refresh_token_reused`、`token_revoked`。每轮重新检查该事件时间。重复读取旧缓存不会延长其期限。

CPA 删除前复核遇管理拒绝时，尚未发送 DELETE。实际 DELETE 的 401/403 或 423 是已发送后收到的管理拒绝。DELETE 的 404、5xx、取消或缺少规定的单项成功回执进入待核实状态，后续以完整名录和单项文件查询核对。CPA 8.0.76 会在文件已被移除但登记表更新失败时返回 500，单次错误回执无法单独决定远端状态。

CPA 采用内层 HTTP Date 和 Age 计算观察年龄。缺少有效 Date 时保留上游状态码与接收时间，健康及窗口时效待核实。终态清理另要求内层 Date 在一分钟内且无正数 Age。独立续期事件必须覆盖目标实际文件的修改时间，以及已知的创建、采纳、最近刷新和续期成功时间。缺少文件修改时间或文件替换晚于该事件时，保留远端文件并等待当代证据。

两版 Sub2API 的 OAuth 轮换服务都会把新授权时间写入 `credentials._token_version`（Unix 毫秒）。库存逐窗比较这项时间、目标记录创建时间、最近使用时间以及目标快照时间。早于当前代际或记录创建的用量留作过期观察。只有较新的使用记录时可以核实健康，仍然需要各自的窗口证据才能计算额度。

2.24.1 的完整账号投影总是包含 `group_rate_multiplier`。该发布版的调度器在最终准入时还会读取性能监控和 AI 运维暂停位。库存对范围内初步正常的账号，读取一次 `GET /api/v1/admin/ops/ai/policy`，再每 100 项通过 `POST /api/v1/admin/accounts/performance` 读取当前性能暂停位并核对每个账号 ID。性能端点可能填充目标自身的展示缓存。AI 策略对存在未释放控制权的账号限制切换范围，范围外的账号可继续核实。范围内账号保留“运维暂停状态待核实”，性能检测已暂停的账号列为停用。接口拒绝和缺项都会阻止本轮自动修改。0.2.24 的调度与列表没有这套独立的运行时暂停契约。[最终准入](https://github.com/ranxi2001/sub2api/blob/0755d5ef037f64d203828d0edcc513764b69e1d2/backend/internal/repository/account_performance.go) · [只读查询及展示缓存](https://github.com/ranxi2001/sub2api/blob/0755d5ef037f64d203828d0edcc513764b69e1d2/backend/internal/repository/account_performance_display_cache.go) · [运维范围及所有权](https://github.com/ranxi2001/sub2api/blob/0755d5ef037f64d203828d0edcc513764b69e1d2/backend/internal/repository/ai_ops.go)

完整 DTO 的 OAuth 凭证可通过明文材料或脱敏的 `credentials_status.has_access_token` 核实远端持有情况。缺少这项证据时，近期缓存也无法证明当期授权。库存按最近实际用量的证据时间保存健康观察，核对分组时同时检查所提供的 `group_ids`、`groups` 和 `account_groups`。重复的组 ID、错误的所属账号和相互矛盾的组关系都会阻止分组派发。

窗口剩余百分比用十进制有理数换算为万分位，四舍五入一次。各独立身份取适用窗口中的较低值，合计直接相加。例如 5%、10%、8% 合计为 23%。观察有效十分钟，窗口自身的更早重置时间提前结束有效期。CPA 按 18000 秒和 604800 秒窗口分别归类。一个窗口缺失时保留已观察的另一个。仅额度归属和两个计量窗口均可核实的正常独立身份进入完整总量。来源未声明的单窗口例外保持未知。credits、消耗金额、token 数和额外功能窗口另有计量单位。

Sub2API 2.24.1 在没有时长时，会按 primary/secondary 的顺序推测窗口。因此计入公式还需要同一观察版本的 `codex_5h_window_minutes=300` 或 `codex_7d_window_minutes=10080`。时长缺失、异常或属于另一字段版本时，该窗口保留未知。CPA 同时提供绝对和相对重置时间时使用较早值，显式的相对零秒会立即结束这条窗口观察。[目标时长归类](https://github.com/ranxi2001/sub2api/blob/0755d5ef037f64d203828d0edcc513764b69e1d2/backend/internal/service/openai_gateway_service.go)

- CPA 列表生成、分页和状态字段见[管理列表](https://github.com/router-for-me/CLIProxyAPI/blob/7df56074b252384d878ec4fca840552c6fb5236e/internal/api/handlers/management/auth_files.go)。单条 CRUD、目标令牌解析和转发契约见[源文件 CRUD](https://github.com/router-for-me/CLIProxyAPI/blob/7df56074b252384d878ec4fca840552c6fb5236e/internal/api/handlers/management/auth_files_crud.go)及[管理转发](https://github.com/router-for-me/CLIProxyAPI/blob/7df56074b252384d878ec4fca840552c6fb5236e/internal/api/handlers/management/api_tools.go)。
- Sub2API 的独立快照时间和专用查询见[字段版本](https://github.com/ranxi2001/sub2api/blob/0755d5ef037f64d203828d0edcc513764b69e1d2/backend/internal/service/openai_codex_snapshot_contract.go)、[额度服务](https://github.com/ranxi2001/sub2api/blob/0755d5ef037f64d203828d0edcc513764b69e1d2/backend/internal/service/openai_quota_service.go)与[常规 usage 服务](https://github.com/ranxi2001/sub2api/blob/0755d5ef037f64d203828d0edcc513764b69e1d2/backend/internal/service/account_usage_service.go)。管理入参、路由和返回投影见[2.24.1 账户接口](https://github.com/ranxi2001/sub2api/blob/0755d5ef037f64d203828d0edcc513764b69e1d2/backend/internal/handler/admin/account_handler.go)及[0.2.24 账户接口](https://github.com/Wei-Shaw/sub2api/blob/5c2982a81b46e2142d0143d2f83c1ce9c4da1d24/backend/internal/handler/admin/account_handler.go)。

## 格式转换与其他客户端

库存保护原始 CPA 原生文档或 Sub2API v1 源配置。派发只选取经验证的 Codex 授权、身份和目标支持字段。CPA 使用保存的优先级和权重。Sub2API 支持并发、优先级、倍率、自动暂停及已核对的 OAuth 配置字段，保留显式 false 和 0。目标覆盖组、代理、时区和相关推送选项通过已保存配置解析。当前策略提供组 ID 时，单条派发加入此组。来源 URL、issuer、代理地址、模型路由、旧额度缓存与未知扩展只保留在受保护副本中。原始配置不参与管理请求 URL 或 WHAM 端点选择。

CPA 目标以文件名替换，Sub2API 创建缺少跨客户端强制唯一身份约束。操作绑定及发送前、发送后核对覆盖本程序的领取、投递与恢复。不同客户端在最后核对与请求落地之间仍可能修改远端，同主机租约不能约束这些客户端。每次派发独立保存实际请求材料摘要。授权刷新、远端已保存、健康状态、额度和删除分别核实。

## 隔离验收与规模

2026-11-24 在 Darwin 27.2.0 arm64、Apple M6、16 GiB、Go 1.27.4 下测量。每组 20 次完整观察，使用新建的 loopback HTTP 监听器、真实分页和投影代码、纯合成账户。累计分配与观察结束时的 Go 堆内存包含目标适配器和合成服务端。关闭耗时是观察结束后关闭本地夹具的时间。

| 目标与记录数 | HTTP 请求 / 轮 | 最大并行请求 | 观察 p50 / p95（ms） | 累计分配 p50 / p95（MiB） | 轮末堆内存 p50 / p95（MiB） | 夹具关闭 p50 / p95（ms） |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Sub2API 100 | 3 | 1 | 2.491 / 3.297 | 2.088 / 2.157 | 2.297 / 2.858 | 0.008 / 0.014 |
| Sub2API 1000 | 21 | 1 | 18.90 / 19.64 | 18.95 / 19.85 | 8.163 / 10.45 | 0.010 / 0.015 |
| CPA 100 | 101 | 4 | 7.343 / 7.681 | 7.819 / 8.088 | 2.118 / 2.550 | 0.006 / 0.008 |
| CPA 1000 | 1010 | 4 | 47.91 / 50.61 | 54.87 / 55.75 | 6.294 / 7.578 | 0.007 / 0.009 |

```sh
go test -count=1 -race ./internal/inventoryremote
go test -count=1 -run '^$' -bench BenchmarkInventoryObservation -benchtime=1x ./internal/inventoryremote
scripts/inventory-target-fixtures.sh cpa
scripts/inventory-target-fixtures.sh sub2api
```

发布版夹具使用临时配置和临时管理密钥，无对外端口。CPA 8.0.76 镜像前缀 `f6b9ed3d94b0` 在禁用外部网络的新容器完成空库读取、单条合成原始授权提交、目标生成绑定的读回。WHAM 转发因隔离网络不可达，得到查询失败，库存未假定有额度。Sub2API 0.2.24 镜像前缀 `1652ee3d1124` 和 ranxi2001/sub2api 2.24.1 发布镜像分别在独立的内部 Docker 网络、新数据库和 Redis 上启动，两版列表实际均返回 HTTP 423、`ADMIN_COMPLIANCE_ACK_REQUIRED`、`metadata.version=v2026.06.10`。逐条创建的预检在发送授权前停止。两版协议确认后的发布服务列表、创建和读回，以及实际 OAuth/WHAM、真实刷新、删除和生产实例行为，仍待使用相应授权环境验收。

GitHub 的 `v2.24.1` 注释标签指向提交 `0755d5ef037f64d203828d0edcc513764b69e1d2`。发布页 API 和校验清单均公布 Linux arm64 压缩包 SHA-256 为 `8602ca018b303453e2a19566e6f6d8db63955be38eb4248a3a0a4db279497f1a`。本次实际运行 GHCR 发布镜像，镜像索引 SHA-256 为 `f1b2333de7d6d432a15c253682a17d790f502ca80482c9bcb9d289f9f3cce162`。Docker 按下面的 Linux arm64 清单摘要获取并验证相应镜像内容，其 OCI revision 标签与上述源码提交一致。[发布版本](https://github.com/ranxi2001/sub2api/releases/tag/v2.24.1) · [部署准入契约](https://github.com/ranxi2001/sub2api/blob/0755d5ef037f64d203828d0edcc513764b69e1d2/backend/internal/server/middleware/admin_compliance.go)

```sh
inventory_release=ghcr.io/ranxi2001/sub2api@sha256:c795d4bd6acfae3365bec805ab86c31bd8b4b90321b6d99ebcfd87908419752b
docker pull --platform linux/arm64 "$inventory_release"
SUB2API_FIXTURE_IMAGE="$inventory_release" scripts/inventory-target-fixtures.sh sub2api
```

固定源码的合成协议验收可用 `go test -race -count=1 -run '^TestSub' ./internal/inventoryremote` 复现，覆盖完整分页、脱敏 DTO、窗口版本、运行时暂停、逐条创建回执与管理拒绝。
