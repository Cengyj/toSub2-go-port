# 凭证库存的目标协议与验收范围

库存读取已保存服务配置中的管理地址及密钥。CPA 使用 Bearer 管理鉴权，Sub2API 使用 x-api-key。库存观察、上传准备、上传回执、核实结果与清理回执分别记录。浏览器读取库存状态时只访问本地数据。

## 依据的源码

- Sub2API 对接 Cengyj 的 `production` 分支，版本 2.24.3，构建标记 `build-2.24.3-409-6b27cec`。受限管理密钥由 12 字节随机标识和 32 字节随机秘密生成，均使用小写十六进制。请求使用 `x-api-key`。[密钥生成](https://github.com/Cengyj/sub2api/blob/6b27cec7548e97bdea3e4b9ae07f347425acdd0d/backend/internal/service/custom_admin_keys.go) · [权限说明](https://github.com/Cengyj/sub2api/blob/6b27cec7548e97bdea3e4b9ae07f347425acdd0d/docs/admin-api-keys.md)
- CPA 核对版本为 8.0.76，源码包 SHA-256 为 `a5df3ea46a239893930f78c6f98cc1ab04fdfbdf2fcc534fa31cad1557c4189a`。[源码](https://github.com/router-for-me/CLIProxyAPI/tree/7df56074b252384d878ec4fca840552c6fb5236e)

## Sub2API 密钥配置

在 Sub2API 的「系统设置 → 安全 → 管理员访问密钥」创建受限密钥。将写入规则限制在 OpenAI、OAuth 和实际要管理的分组。未分组账号需要单独勾选。创建或轮换后复制一次性显示的完整密钥，到本控制台「服务配置 → Sub2API」输入并保存。使用环境配置的部署同步更新 `SUB2API_ADMIN_API_KEY`。保护存储保存的旧密钥需要替换。

| 操作 | 上游权限与范围 |
| --- | --- |
| 查询账户 | 资源规则 `accounts.read`。列表总数仅包含允许读取的记录。 |
| 库存范围核对 | 全站 `ops.read` 并开启运行监控与实时监控。运维接口提供 OpenAI 全部账户的 ID。混合账户类型的实例需单独配置 `accounts.read` 读取规则，覆盖 OpenAI 所有现有账户类型、所有分组和未分组账户。两侧 ID 对齐后仅将 OAuth 记录纳入库存统计。 |
| 导入 Codex OAuth | `accounts.create`、`accounts.credentials`、`accounts.schedule`。本控制台默认提交会话指纹，需 `accounts.network`，代理和 WebSocket 选项也使用该权限。模型白名单还需 `accounts.models.write`，更新时显式指定分组还需 `accounts.groups`。 |
| 读取分组或代理选项 | 对应的 `groups.models.read` 或全站 `groups.read`，以及 `proxies.read`。每项查询独立鉴权。 |

本地导入的库存供应凭证。补充策略统计的是 Sub2API 目标中的 OAuth 账号。实时监控总数包括其他 OpenAI 账号类型。所选分组的 OAuth 范围可独立核实，即使密钥看不到其他分组。全站覆盖不足时，可展开核对详情查看两项远端接口的差异数量。自动补充派发前仍须核对整个实例，以免与其他分组的现有凭证重复。

库存中的 Sub2API 手动上传使用服务配置保存的号池，通过逐条创建接口上传用户所选凭证。成功回执确认账号保存及远端 ID，健康与额度仍待核实。该版本的创建模式缺少实例级查重，上传前可在 Sub2API 核对账号是否已存在。库存记录保留本项目已派发凭证的使用状态。

运行记录从本版本开始保存本轮策略、首次及末次观察摘要，可回看读到的凭证数、确认正常数、合计剩余额度和当时的阈值。旧记录显示历史文件中已有的数值，缺失的读数或阈值标记为未记录。

账号管理的单条或批量上传逐账号调用受限导入，由 Sub2API 在写入时匹配身份，并分别返回新增或更新。曾被库存接管的实例可能存在被其他客户端改名或换绑的账号。由于受限导入无法指定期望更新的账号 ID，此时普通上传会在本机暂停，避免覆盖库存绑定。号池巡检可列出错误记录，返回字段不足以核对凭证身份时，需在目标服务核对。

## 观察、派发与清理

| 能力 | CPA 8.0.76 | Sub2API |
| --- | --- | --- |
| 列表与范围 | `GET /v8/management/credentials?page=…&page_size=100`。核对时间、页码、页大小、总数、has_more、每页实收条数及全程唯一文件名、auth_index。统计所有来源的 Codex OAuth。无分组参数。 | 受限列表返回 items、total、page、page_size。分页核对 ID 唯一性、条数和总数，再用全站运维可用性接口交叉核对。 |
| 可调度与健康 | 要求 account_type=oauth、status=active、disabled=false、unavailable=false，以及该授权的当前 WHAM 成功证据。遇 weight=0 时读取管理端 routing/strategy。加权轮询排除，普通轮询与 fill-first 继续核实。SIWC 多层授权保持未知。 | 可记录管理停用、不可调度、限流和过载。活跃标志缺少授权用户、workspace、代际及健康证据，相关条目仍待核实。 |
| 额度来源和副作用 | `POST /v8/management/requests/api-call`，转发固定的 `GET https://chatgpt.com/backend-api/wham/usage`，管理端用 auth_index 解析当前 Codex token，按当前目标代理设置出站。该版本对普通 Codex 取现有 token。接受外层管理状态、内层上游状态和 JSON 窗口三层校验。管理服务器的 HTTP 客户端有自己的重定向策略，操作者须信任该实例及其代理。 | 受限响应隐藏 extra 和每个窗口的用量。库存将窗口和汇总额度显示为未知。 |
| 单项身份与状态 | 完整列表接收目标 auth_index 与 workspace，当次 WHAM 的 user_id、account_id 确定独立容量。自有记录同时从 `/credentials/download?name=…` 读回最新源文件，在内存中核对 note、身份、client 和当前材料代际。外部文件名只投影摘要。 | 可读取脱敏账号和可见分组，账户名称和上传备注无法单独证明当前 OAuth 身份。 |
| 创建 | 取操作 ID 摘要构造 `tosub2-stock-<digest>.json`，设置相同的 note 绑定，再次查重并确认同名文件下载返回业务 404。单条 `POST /v8/management/credentials?name=…` 只接受精确 200 和单项 `{"status":"ok"}` 保存回执。 | 使用单项 POST /api/v1/admin/accounts/import/codex-session，显式传 group_ids。库存设置 update_existing=false，先核对完整平台范围和重复身份，若有无法排除的冲突则暂停。逐项动作和远端 ID 用于确认保存。 |
| 删除与恢复 | 限本功能的上传绑定、当前文件身份和材料摘要、当次上游 401，以及目标最近十分钟独立记录的 renewal_event，当前 requires_sign_in 与明确终态刷新错误须一致。发送前再查整表、单项文件及 WHAM。仅对精确文件名发送一次 DELETE。收据不明时，以新鲜完整列表和下载端点的单项业务 404 核实消失。 | 受限列表缺少绑定当前授权代际的终态证据，Sub2API 自动清理暂停，交由目标管理员核实。 |

管理 HTTP 401/403 暂停目标，HTTP 423 提示去目标控制台核实管理准入。CPA 完整列表、路由策略、逐条文件下载和 WHAM 转发的外层管理拒绝均中止整轮观察。CPA 内层 401/403 表示该授权被拒绝，429 表示限流。5xx、超时、管理端失败及一次授权拒绝均保留诊断。清理的终态代码限 `refresh_token_invalidated`、`refresh_token_expired`、`refresh_token_reused`、`token_revoked`。每轮重新检查该事件时间。重复读取旧缓存不会延长其期限。

CPA 删除前复核遇管理拒绝时，尚未发送 DELETE。实际 DELETE 的 401/403 或 423 是已发送后收到的管理拒绝。DELETE 的 404、5xx、取消或缺少规定的单项成功回执进入待核实状态，后续以完整名录和单项文件查询核对。CPA 8.0.76 会在文件已被移除但登记表更新失败时返回 500，单次错误回执无法单独决定远端状态。

CPA 采用内层 HTTP Date 和 Age 计算观察年龄。缺少有效 Date 时保留上游状态码与接收时间，健康及窗口时效待核实。终态清理另要求内层 Date 在一分钟内且无正数 Age。独立续期事件必须覆盖目标实际文件的修改时间，以及已知的创建、采纳、最近刷新和续期成功时间。缺少文件修改时间或文件替换晚于该事件时，保留远端文件并等待当代证据。

受限列表返回的账号 ID 稳定，但用户、workspace、OAuth client、授权代际与各窗口额度在该响应中不可见。运维可用性接口提供全站账户 ID、限流和过载状态。保存回执可以确认一次导入的动作与目标账号 ID，后续健康和额度等待独立证据。[受限账户投影](https://github.com/Cengyj/sub2api/blob/6b27cec7548e97bdea3e4b9ae07f347425acdd0d/backend/internal/handler/admin/custom_admin_key_accounts.go) · [Codex 导入](https://github.com/Cengyj/sub2api/blob/6b27cec7548e97bdea3e4b9ae07f347425acdd0d/backend/internal/handler/admin/custom_admin_key_codex_import.go) · [运维可用性接口](https://github.com/Cengyj/sub2api/blob/6b27cec7548e97bdea3e4b9ae07f347425acdd0d/backend/internal/handler/admin/ops_realtime_handler.go)

窗口剩余百分比用十进制有理数换算为万分位，四舍五入一次。各独立身份取适用窗口中的较低值，合计直接相加。例如 5%、10%、8% 合计为 23%。观察有效十分钟，窗口自身的更早重置时间提前结束有效期。CPA 按 18000 秒和 604800 秒窗口分别归类。一个窗口缺失时保留已观察的另一个。仅额度归属和两个计量窗口均可核实的正常独立身份进入完整总量。来源未声明的单窗口例外保持未知。credits、消耗金额、token 数和额外功能窗口另有计量单位。

## 格式转换与其他客户端

导入支持两种 Sub2API 导出头：`type=sub2api-data, version=1, accounts`，以及当前 2.24.3 导出的 `exported_at, proxies, accounts`（省略 type/version）。后一种要求有效的 RFC3339 导出时间和显式代理数组；显式声明了未知格式或版本时仍拒绝，不能借缺少标记绕过逐条 OAuth client 和身份校验。[导出结构与生成代码](https://github.com/Cengyj/sub2api/blob/6b27cec7548e97bdea3e4b9ae07f347425acdd0d/backend/internal/handler/admin/account_data.go)。账号里的 Unix 秒数到期时间与时间字符串均可解析。原文、未知扩展、大整数和显式零值保留在受保护源材料中，浏览器预览只统计可识别条目，正式导入逐条给出回执。

库存保护原始 CPA 原生文档或 Sub2API v1 源配置。派发只选取经验证的 Codex 授权、身份和目标支持字段。CPA 使用保存的优先级和权重。Sub2API 支持并发、优先级和自动暂停，受限新建允许默认计费倍率 1。目标分组、代理和指纹选项通过已保存配置解析。受限 Codex 导入字段白名单不含请求时区或 BPS 扩展配置。当前策略提供组 ID 时，单条派发加入此组。来源 URL、issuer、代理地址、模型路由、旧额度缓存与未知扩展只保留在受保护副本中。原始配置不参与管理请求 URL 或 WHAM 端点选择。

CPA 目标以文件名替换，Sub2API 创建缺少跨客户端强制唯一身份约束。操作绑定及发送前、发送后核对覆盖本程序的领取、投递与恢复。不同客户端在最后核对与请求落地之间仍可能修改远端，同主机租约不能约束这些客户端。每次派发独立保存实际请求材料摘要。授权刷新、远端已保存、健康状态、额度和删除分别核实。

## 隔离验收与规模

Sub2API 使用 2026-11-25 的限定范围列表及全站可用性协议，CPA 沿用 2026-11-24 的测量。在 Darwin 27.2.0 arm64、Apple M6、16 GiB、Go 1.27.4 下测量。每组 20 次完整观察，使用新建的 loopback HTTP 监听器、真实分页和投影代码、纯合成账户。累计分配与观察结束时的 Go 堆内存包含目标适配器和合成服务端。关闭耗时是观察结束后关闭本地夹具的时间。

| 目标与记录数 | HTTP 请求 / 轮 | 最大并行请求 | 观察 p50 / p95（ms） | 累计分配 p50 / p95（MiB） | 轮末堆内存 p50 / p95（MiB） | 夹具关闭 p50 / p95（ms） |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Sub2API 100 | 2 | 1 | 1.226 / 1.538 | 0.986 / 1.104 | 1.664 / 2.549 | 0.006 / 0.011 |
| Sub2API 1000 | 11 | 1 | 10.73 / 20.47 | 9.848 / 10.24 | 4.070 / 5.626 | 0.010 / 0.041 |
| CPA 100 | 101 | 4 | 7.343 / 7.681 | 7.819 / 8.088 | 2.118 / 2.550 | 0.006 / 0.008 |
| CPA 1000 | 1010 | 4 | 47.91 / 50.61 | 54.87 / 55.75 | 6.294 / 7.578 | 0.007 / 0.009 |

```sh
go test -count=1 -race ./internal/inventoryremote
go test -count=1 -run '^$' -bench BenchmarkInventoryObservation -benchtime=1x ./internal/inventoryremote
scripts/inventory-target-fixtures.sh cpa
scripts/inventory-target-fixtures.sh sub2api
```

发布版夹具使用临时配置和临时管理密钥，无对外端口。CPA 8.0.76 镜像前缀 `f6b9ed3d94b0` 在禁用外部网络的新容器完成空库读取、单条合成原始授权提交、目标生成绑定的读回。WHAM 转发因隔离网络不可达，得到查询失败，库存未假定有额度。Sub2API 隔离脚本使用当前 fork 的本地镜像 `sub2api-cengyj:6b27cec`、临时数据库及受限测试密钥。目标返回 423 时，脚本核对管理准入回执并报告已验收的边界。
