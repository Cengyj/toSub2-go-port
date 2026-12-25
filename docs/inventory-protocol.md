# 凭证库存的目标协议与验收范围

库存读取已保存服务配置中的管理地址及密钥。CPA 使用 Bearer 管理鉴权，Sub2API 使用 x-api-key。库存观察、上传准备、上传回执、核实结果与清理回执分别记录。浏览器读取库存状态时只访问本地数据。

## 控制台本地读取协议

控制台通过 `GET /api/pool-monitor` 读取 v3 策略和巡检状态。`target` 表示已应用的服务，`enabled` 控制定时巡检。账号与纯凭证共用一套补充策略。`targets` 给出各服务连接及运行状态，`safety.inventory` 提供选择、开关、间隔、版本和本实例活动标记，`safety.reason` 给出阻止新自动任务的原因。浏览服务只改页面草稿。点击“保存并应用”才通过一次 `POST /api/pool-monitor` 提交所选服务、总开关和该服务的策略。没有独立的库存目标接口或分目标策略 PUT 接口。见[统一监控](unified-monitor/README.md)。

编辑器与运行配置都只接受 v3。读取时 `editorVersion` 和 `version` 均为 3。顶层 `configured` 对应已应用的服务，`targets[目标].configured` 对应各服务。保存须提交 `version=3`、`revision`、`target`、`enabled` 和所选目标完整的 `automationPolicy`、`inventoryPolicy`。选择 CPA 时还须回传读取时的 `cpaRevision`，选择 Sub2API 时省略该字段。不支持旧版模式、部分策略或以 `null` 代替明确值。另一目标的策略保留。

统一父轮次通过 `POST /api/pool-monitor/resolve` 结束等待，传原 `cycleId`、轮次 `revision` 和 `action: "finish-waiting"`。独立手动补充通过 `POST /api/inventory/targets/{target}/finish-waiting` 结束等待，须传原 `operationId`、`policyRevision`、`configRevision` 和 `expectedAction: "execute"`。服务端在锁内核实归属和执行退出。冲突后先读取原编号，不自动重放提交。

父轮次结束等待成功时返回 `outcome: "waiting_ended"`，`pipeline` 为原轮次的归档。若仍有独立的手动等待或排程无法核实，`pipeline.saveBlocked` 会继续为 `true`，`pipeline.reason` 为 `recovery_unconfirmed`。确认这类归档时，页面要求目标和轮次号相同、版本递增、记录可读且无活动，`phase` 为 `settled`、`state` 为 `attention`，并且 `finishedAt` 与 `resolvedAt` 均有效且相同。响应丢失后读回也按同一规则处理。该结果只确认原等待已结束，不保证原发送成功，也不解除其他工作的保护。

可选的 `pipeline.closedWaiting: true` 表示已核实原轮次结束等待，历史列表还会复核关联维护回执。子项 `loginFailed: true` 表示本次重登失败且跳过回传，`syncFailed: true` 表示新授权已保存但回传失败或跳过。两者互斥，仅随已结案子项返回。字段缺失不证明成功。清理原 401 仍须独立的拒绝或本地缺失证据。

v3 存在当前轮次时，状态接口省略 `pipeline.nextInspectionAt`。客户端应显示本轮结束后计时，不得将缺少时间解释为立即运行。整轮结案后才公布下次时间。账号子任务按操作回执的 `succeeded` 判断登录已成功，另查回传结果。账号列表中的 `completed` 不能代替子任务回执。

以下读取接口均在 `/api/inventory/` 下，使用原控制台的会话、来源与维护检查。管理连接信息仅返回公开字段。接口访问本机保存的数据，不会发起目标巡检、上传、刷新授权或删除。

| 读取 | 用途 | 约束 |
| --- | --- | --- |
| `GET items`、`GET items/{id}` | 库存分页与单条详情 | 列表按导入时间降序、编号升序。默认 25 条，最多 100 条。详情另含操作历史 |
| `GET item-states?ids=…` | 批量核对选择、启停和本地删除 | 逗号分隔 1–100 个互异的 64 位小写十六进制编号。返回 `items`，按提交顺序逐项读取，每行返回选择所需字段或 `id` 与 `readError`。没有跨条目事务快照，不包含材料、历史、目标绑定或巡检明细 |
| `GET targets/{target}?view=manual` | 显示手动上传前的目标信息 | 只含 `policy.revision`、`connection` 和 `running`。检查同一策略、连接、活动及调度记录。不含观察和最近完成记录。提交时重新判断准入 |
| `GET targets/{target}` | 策略和最新本地状态 | 保留完整表示。目标为 `cpa` 或 `sub2api`。当前观察与运行回执分别解释 |
| `GET runs` | 跨目标或单目标历史、主编号与子编号查询 | 每页最多 100 条。操作历史按开始时间排序，最近完成按结案时间判断 |
| `GET run-summary?target=cpa&page=1&pageSize=15` | 号池监控的本地历史摘要 | 三个必填参数各一次，可另传一次 `activity`，目标限 `cpa` 或 `sub2api`，页码 1–1000000，每页 1–100 条。返回时间、类别和待核实数，省略操作编号、身份、连接和自由文本 |

`GET /api/pool-monitor/runs`、`GET /api/inventory/runs` 和 `GET /api/inventory/run-summary` 支持相同的操作筛选。省略 `activity` 或传空值显示全部记录，`any` 表示有操作，`cleanup`、`replenish`、`relogin` 和 `other` 分别选择清理、补充、重登和其他操作。重复或不支持的值返回 HTTP 400。非空筛选值在响应顶层回显。按已执行的操作筛选后再计算 `total` 和分页。号池列表把子任务和内部维护归入所属轮次，同一轮只展示一次。筛选不改变归档可见性和精确编号查询的规则。

页面核对 8 条以内的选择时逐项读取。更多条目按每组最多 100 条顺序读取。批量接口返回 HTTP 404 也按读取失败处理，不改用逐条请求。取消、读取错误、缺行、重复编号、错序和结构矛盾均不能确认相应条目。启停、本地移除及手动上传的选择可带 `expectedState`，与版本一起核对。浏览器与后端请从同一构建部署。

`running` 反映本实例受理的操作以及能够通过调度记录识别的活动巡检。另一个进程发起的非调度操作可能尚未出现在这个读数中。提交时仍须取得目标独占锁，遇到冲突返回 HTTP 409。`scheduleRecoveryOperationId` 表示有中断巡检待核对，仅凭这个编号不能断言正在执行。`activeInspection` 也可能指向本实例内正在进行的手动操作，须结合 `action` 区分。

活动写入期间，`lastRun` 优先展示已通过原日志复核的上次完成记录。若上一轮已结案但最近记录索引未发布，这时返回的记录可能更早。空闲时重新检查各份日志的版本。核对本次结果请使用原操作编号和目标，不能用活动标志、最近记录或后来取得的健康读数代替该操作的回执。

监视型 GET 可以带 `X-Inventory-Validate: 1` 请求带强 `ETag` 的表示。标签为带双引号的小写 SHA-256 十六进制值，覆盖 JSON 正文，不计传输时追加的换行。下一次对同一路径的请求可通过 `If-None-Match` 原样携带单个标签。仅完全一致时返回无正文的 HTTP 304。弱标签、多个标签或通配符不会被当作本次确认。普通请求仍返回原有完整表示。下载、批量状态和写操作不走此复用路径。

条件读取始终要求认证，响应使用 `Cache-Control: no-store`。浏览器仅在当前视图和同一会话内保留上次已核实的对象。无先前正文、标签不符或指令缺失的 304 不能确认成功。目标状态仍核对策略、连接、调度、活动、最近运行和观察文件的可信版本及权限。时间越界、回拨、版本不可信或启用了依赖本地库存的提前补充时，重新读取和计算。条件读取不会延长观察的有效期。

操作历史和运行明细仍可在页面内检索。读取到相同数据时保留已展开内容。日期分组和时间按浏览器本地时区显示，跨日或更改时区后在下一次刷新时更新。目标观察与自动巡检的压缩存储只影响[本地存储格式](inventory-storage.md)，控制台与目标的请求格式保持不变。

## 服务连接与上传版本

首次保存服务配置时使用读取到的 `revision=0`，之后保存须回传当前版本。已保存连接的版本是正整数。服务地址、管理密钥和上传选项在“服务配置”中管理，密钥按私有权限保存为明文 JSON，不读取或导入旧密文。

| 操作 | 版本与请求要求 |
| --- | --- |
| 保存并应用 Sub2API 连接 | `PUT /api/integration-settings/sub2api` 提交 `revision` 和完整 `config`。应用时 `POST /api/sub2api/monitor` 只提交已保存的正整数 `protectedRevision`。核对响应中的版本和 `applied` |
| 保存 CPA 连接 | `POST /api/cpa/settings` 提交 `revision`、`baseUrl` 及所需的 `adminApiKey`、`priority`、`weight`。变更地址须提供对应密钥 |
| 账号上传 | `POST /api/sub2api/upload` 须带 `X-Sub2API-Revision` 和与已保存版本一致的 `config`。`POST /api/cpa/upload` 须带 `X-CPA-Revision`，使用已保存连接。两种请求都须带有序的 `ids` 和逐项对应的 `accounts`，每项包含 `id`、`email`、`createdAt`、`accountVersion`、`lastOperationAt` 和 `canDownload` |
| 纯凭证手动上传 | `POST /api/inventory/targets/{target}/manual-upload` 提交 `operationId`、`policyRevision`、`configRevision` 和有序的 `ids`。每项包含库存 `id`、`revision`，可附带 `expectedState` 及 `useTargetSettings` |

账号上传只接受一个对应服务的版本头，值须为已核实的正整数。库存操作使用目标状态返回的连接版本字符串及策略版本。连接变更或状态无法核实时，先重新读取并核对原选择。

## 删除与回执的证据边界

Sub2API 手动删除需要原观察的范围、时间、目标版本、唯一账号编号和本地选择证据。重新读取目标后再比对账号、绑定、创建信息和备注。自动清理依据本轮账号级错误和已保存的清理规则，再次读取清单核对。两条路径还会分别比对 `credentials` 与 `extra` 中可见的 `client_id`、`chatgpt_user_id`、`chatgpt_account_id` 和 `account_id`。即使编号与邮箱未变，任一字段变化、新出现或被隐藏都会阻止沿用原选择。受限清单始终省略这些字段时，仍核对其余可见证据。通用更新时间变化本身不会使手动选择失效。两种操作都受号池和来源范围限制。选择“不限来源”时，范围内由其他工具创建的账号也可能被删除。管理接口自身的错误不能充当账号失效证据。缺少证据时重新观察，不用同名账号或历史成功代替。目标若只支持按编号删除，最后一次核对与删除之间仍可能发生第三方替换。客户端无法把这两次请求合成目标端的原子条件删除。

收到 HTTP 成功只代表传输成功。服务分别记录已确认、明确拒绝、未发送、待核实和本地提交待完成。原始回执与后续只读核实结果分开保存。按原号读取或恢复不会重新执行已发出但结果未知的写操作。本地删除只移除本地材料。清理须核实原清理操作所用的版本，上传版本不能替代。Sub2API 单独删除只有汇总计数、缺少逐条结果时，不能解除后续删除限制或归档。

## 依据的源码

- Sub2API 对接 Cengyj 的 `production` 分支，版本 2.25.0，提交 `d2b22bc5`。受限管理密钥由 12 字节随机标识和 32 字节随机秘密生成，均使用小写十六进制。请求使用 `x-api-key`。[密钥生成](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/service/custom_admin_keys.go) · [权限说明](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/docs/admin-api-keys.md)
- CPA 核对版本为 8.0.76，源码包 SHA-256 为 `a5df3ea46a239893930f78c6f98cc1ab04fdfbdf2fcc534fa31cad1557c4189a`。[源码](https://github.com/router-for-me/CLIProxyAPI/tree/7df56074b252384d878ec4fca840552c6fb5236e)

## Sub2API 密钥配置

在 Sub2API 的「系统设置 → 安全 → 管理员访问密钥」创建受限密钥。将写入规则限制在 OpenAI、OAuth 和实际要管理的分组。未分组账号需要单独勾选。创建或轮换后复制一次性显示的完整密钥，到本控制台「服务配置 → Sub2API」输入并保存。核对页面已应用保存的版本。

| 操作 | 上游权限与范围 |
| --- | --- |
| 查询账户 | 资源规则 `accounts.read`。列表总数仅包含允许读取的记录。 |
| 库存巡检 | 使用同一项 `accounts.read` 权限，在可见范围内按 OpenAI 平台和 OAuth 类型分页读取。指定号池时按响应中的可见 `group_ids` 筛选。 |
| 手动删除远端账号 | 读取候选需要 `accounts.read`，删除需要对该账号授予 `accounts.delete`。共享账号的删除会影响它所属的全部号池。 |
| 导入 Codex OAuth | `accounts.create`、`accounts.credentials`、`accounts.schedule`。本控制台默认提交会话指纹，需 `accounts.network`，代理和 WebSocket 选项也使用该权限。模型白名单还需 `accounts.models.write`，更新时显式指定分组还需 `accounts.groups`。 |
| 账号管理中更新已有授权 | 通过回执中的账号 ID 读取详情，需要该账号的 `accounts.read`。确认错误后调用 Sub2API 的清除错误操作，需要 `accounts.recover`。 |
| 读取分组或代理选项 | 对应的 `groups.models.read` 或全站 `groups.read`，以及 `proxies.read`。每项查询独立鉴权。 |

补充策略统计管理密钥可见、由 Sub2API 标为 OpenAI OAuth 且属于已保存号池和来源范围的可用账号记录。只有 active 且调度未明确关闭的账号才可能计入数量。error、inactive、disabled、expired、明确关闭调度或具有已确认账号级 HTTP 401、402、403、429 错误证据的账号不计入数量或额度。无法判断可用性时，数量仍待核实。全部可见 OAuth 仍用于远端总量上限。服务配置选中多个号池时取并集，按远端账号 ID 计一次。服务配置未选号池时只统计可见的未分组 OAuth。在 2.25.0 中，有分组的账号必须至少命中一个授权分组才对密钥可见，响应中会带上命中的分组。未分组账号只有在密钥获准读取时才会出现在列表中。[上游分组授权](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/pkg/adminaccess/policy.go#L55-L99)

普通账号列表、库存巡检与自动派发前复核在每页请求中传入 `platform=openai&type=oauth`。号池错误检查另传 `status=error`。数据库先应用这两个类型条件和 `accounts.read` 可见范围，再对同一查询计数并按 ID 升序分页。受限列表接口只返回可见的 `group_ids`，库存取齐各页后按所选号池筛选。数量与额度巡检使用这个账号列表接口。[受限列表处理器](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/handler/admin/custom_admin_key_accounts.go#L79-L101) · [平台与类型条件](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/repository/account_repo.go#L1509-L1517) · [可见范围、计数与分页](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/repository/custom_admin_key_scope.go#L20-L51)

若响应意外包含其他类型，客户端按原始响应核对页码、页大小、总数、条数和 ID 唯一性，只保留明确匹配的 OAuth。整页都是其他类型时继续读取下一页。平台或类型缺失、分页矛盾、OAuth 分组数据无效时，巡检报告范围待核实并暂停自动修改。

每个远端编号对应一条数据库账号记录。上游支持与父账号共用授权的 Spark 影子账号，两者都可以标为 OAuth。受限列表隐藏父子关联与授权身份，策略按满足可用条件的账号逐条计数，原始可见数量单独保留。该列表未提供额度时，额度条件本轮不参与计算。名称或账号编号无法证明独立额度。[Spark 账号与授权归属](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/service/openai_quota_service.go#L20) · [受限响应字段](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/handler/admin/custom_admin_key_accounts.go#L18-L50)

若同一账号列表返回 Sub2API 完整响应，库存直接读取其中已有的 5 小时与 7 天用量快照。每个窗口使用远端测量时间，存在字段版本时核对用量与重置时间属于同一版本。窗口重置或测量满 10 分钟即过期。上游将零秒倒计时写为采样时刻的整秒；当该次实测用量也恰为零时，这条重置后的读数自采样时起有效 10 分钟。可调度账号按用户与工作区归并，取两窗口中较低的剩余百分比。缺少身份、窗口或重复身份读数冲突时保留逐项数据，合计待核实。此读取复用账号列表请求。[上游快照字段](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/service/openai_quota_service.go#L780-L814)

Sub2API 数量统计使用 `countBasis=eligible_oauth_records`。`observedRecords` 统计号池与来源范围内的全部可见 OAuth 记录，`eligibleRecords` 统计其中可用的记录。历史回执仅反映当时的统计口径。当前观察缓存须匹配连接版本、来源范围和数量、额度口径。完整清单还须有两张摘要表及身份检查标记，缺失时重新观察。详见[观察存储](inventory-storage.md#运行记录和大规模观察)。

库存中的 Sub2API 手动上传使用服务配置保存的号池，通过逐条创建接口上传用户所选凭证。成功回执确认账号保存及远端 ID，健康与额度仍待核实。该版本的创建模式缺少实例级查重，上传前可在 Sub2API 核对账号是否已存在。库存记录保留本项目已派发凭证的使用状态。

按策略运行的操作保存策略快照。有观察时，运行记录保留首次及末次摘要，可回看读到的凭证数、确认正常数和合计剩余额度。手动上传要求提交非负的 `policyRevision`，策略变更不会单独阻止上传。回执记录受理时的策略版本、有序选择及逐项结果，不含策略快照。连接版本仍须匹配。缺失的读数或阈值标记为未记录。

账号管理的手动上传和授权后的 Sub2API 同步使用受限导入，逐账号返回新增或更新。同一实例已有库存上传记录时，其他账号仍可正常同步。发送前会检查本地 token 指纹和授权身份。可刷新授权还要核对目标工作区与成员，同一工作区中的不同已知成员分别处理；缺少成员身份时，上游可能按工作区更新已有记录，因此仅暂停与该工作区库存绑定或待核实派发重合的同步。仅含 access token 的导入由上游按该 token 匹配。服务端在事务中选择并复核更新对象，受限协议无法预先指定候选账号 ID。若其他客户端改变远端记录的授权归属，本地只能根据已知绑定检查。号池巡检可列出错误记录，字段不足以核对授权身份时在目标服务核对。[上游候选匹配](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/repository/custom_admin_key_scope.go#L165-L251) · [事务内身份复核](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/handler/admin/custom_admin_key_codex_import.go#L132-L164)

账号管理的手动上传与授权后上传共用同一流程。收到 `updated` 后按远端 ID 检查账号，状态为 `error` 时调用 Sub2API 的 `clear-error`。完整账号详情能识别仍生效的 OAuth 401 临时冷却。受限详情隐藏冷却原因，显示 `active` 时只能确认账号的公开状态。停用或过期的账号保留现状。恢复接口会一并清除该账号当前的临时限流，持久调度开关由 Sub2API 保留。恢复回执不明确时只读复核，仍无法确认时显示“凭证已更新，状态待核实”。[Sub2API 恢复实现](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/service/admin_account.go)

### 401 清除后账号仍未参与调度

在“重登授权”中勾选“成功后自动上传 Sub2API”，单条和批量操作都会逐个检查原账号。只有导入回执确认 `updated`，且清错前原账号为 `error` 并明确报告账号级 401，才会恢复调用开关（调度），包括此前手动关闭的开关。管理请求的 HTTP 401、普通报错、临时 OAuth 冷却和单纯关闭调度都不会触发开启。单独上传、2FA 后上传和新增账号保留服务端的开关设置。

清错后按回执中的原 ID 重新读取账号。状态恢复为 `active`、错误消失且明确读到 `schedulable=false` 时，核实任务和库存归属后只向该 ID 提交一次 `POST /api/v1/admin/accounts/:id/schedulable`，请求体为 `{"schedulable":true}`。已经开启的账号跳过写入。重新读取同一账号，核对可见身份、分组、错误状态和开关。回执丢失时只读核实，不重发上传、清错或开关请求。v3 [巡检自动重登](unified-monitor/automatic-repair.md#sub2api)沿用独立的原账号更新和策略复核流程。

重登上传的 `reloginUploadStatus` 为 `scheduling_failed` 时，凭证已更新，开启调度被拒绝或未通过本地复核。请核对原账号的调用开关、管理权限和库存关联。若为 `recovery_unconfirmed`，凭证同样已更新，账号状态或调度结果仍待核实。两种情况都保留新授权，无需重新上传。先前已经清错的账号不会批量补开调度。

在账号管理中查看重登后的任务日志或手动上传结果，再到“号池监控 → Sub2API → 策略配置”刷新远端观察，展开账号核对调度开关。账号可以同时显示“已启用”和“调度关闭”。此时账号仍在可见总数内，可用数量和额度均不包含它。调度开关开启也无法单独证明授权有效。

`/api/sub2api/upload` 的 `result` 分开记录凭证更新、清除错误和调度开关。三个指标可重叠，不应相加。

| 字段 | 对已有账号的含义 |
| --- | --- |
| `updated` | 上游确认更新的条数 |
| `restored` | 已确认清除错误或临时 401 限制的条数 |
| `scheduling_on`、`scheduling_off` | 同一条更新的最终有效响应中，`schedulable` 明确为布尔值 `true`、`false` 的条数 |
| `recovery_unconfirmed` | 更新已确认，账号状态仍待核实的条数 |

单独上传时，清错前的开关值可能已过时。执行清错后，只采信对应账号的清错回执或已有的只读复核结果。未执行清错时使用更新后的账号详情。开关字段缺失或类型异常时显示未核实，回执缺少这两个计数时也不推断开关值。新增账号不参与这两个开关计数。单独上传不额外请求远端或改动开关。仅因调度关闭，无需重复上传。

如果更新回执中的远端编号已关联本地库存，账号管理会照实显示已更新的数量和需核对的编号。授权后同步也会把这个编号写入任务日志。核对使用同一次上传的回执和本地记录。

## 观察、派发与清理

| 能力 | CPA 8.0.76 | Sub2API 2.25.0 |
| --- | --- | --- |
| 列表与范围 | `GET /v8/management/credentials?page=…&page_size=100`。核对时间、页码、页大小、总数、has_more、每页实收条数及全程唯一文件名、auth_index。统计所有来源的 Codex OAuth。无分组参数。 | `GET /api/v1/admin/accounts?platform=openai&type=oauth&page=…&page_size=100`。逐页核对平台、类型、页码、条数、总数和唯一 ID。 |
| 可调度与健康 | 要求 account_type=oauth、status=active、disabled=false、unavailable=false，以及该授权的当前 WHAM 成功证据。遇 weight=0 时读取管理端 routing/strategy。加权轮询排除，普通轮询与 fill-first 继续核实。SIWC 多层授权保持未知。 | 预览按 `status` 展示已启用、已停用、异常或已到期，按 `schedulable` 单列调度开关。账号列表未提供 OAuth 授权健康、实时限流和过载的实测结果。 |
| 额度来源和副作用 | `POST /v8/management/requests/api-call`，转发固定的 `GET https://chatgpt.com/backend-api/wham/usage`，管理端用 auth_index 解析当前 Codex token，按当前目标代理设置出站。该版本对普通 Codex 取现有 token。接受外层管理状态、内层上游状态和 JSON 窗口三层校验。管理服务器的 HTTP 客户端有自己的重定向策略，操作者须信任该实例及其代理。 | 受限响应隐藏 extra 和窗口用量。可能参与调度的 OAuth 条目在身份、健康和期限内的窗口数据取得前保持未知。该巡检只读账号列表，额度查询、授权刷新和生成式探测的调用次数为零。 |
| 单项身份与状态 | 完整列表接收目标 auth_index 与 workspace，当次 WHAM 的 user_id、account_id 确定独立容量。自有记录同时从 `/credentials/download?name=…` 读回最新源文件，在内存中核对 note、身份、client 和当前材料代际。外部文件名只投影摘要。 | 可读取脱敏账号和可见分组，账户名称和上传备注无法单独证明当前 OAuth 身份。 |
| 创建 | 以 `邮箱.json` 为文件名，note 保存独立的操作绑定。首次写入前确认同名文件的下载接口返回业务 404。自动补充另做全表查重。手动重传同名文件时须核对原操作绑定和凭证身份。单条 `POST /v8/management/credentials?name=…` 只接受精确 200 和单项 `{"status":"ok"}` 保存回执。 | 使用单项 POST /api/v1/admin/accounts/import/codex-session，显式传 group_ids。库存设置 update_existing=false，自动派发前复核所有可见 OAuth，按可用记录数量判断缺口并检查操作绑定。逐项动作和远端 ID 用于确认保存。 |
| 删除与恢复 | 限本库存的上传绑定、当前文件身份和授权代际。默认要求当次上游 401、最近十分钟内的独立 renewal_event、requires_sign_in 与终态刷新错误一致。可选异常清理规则接受连续两次对同一代际的直接上游响应，HTTP 401、402、403、429 须两次相同。429 另须两次匹配账号额度耗尽证据，普通限流保留。发送前再查整表、单项文件及 WHAM。仅对精确文件名发送一次 DELETE。收据不明时，以新鲜完整列表和下载端点的单项业务 404 核实消失。 | 手动选择并确认一个账号后，控制台按当前号池与来源重新观察，向 `DELETE /api/v1/admin/accounts/:id` 提交一次请求。自动清理开关启用时，按当前号池、来源及上限，删除账号级 HTTP 401、402、403 及有独立额度耗尽证据的 429。读取 error_message 的上游固定格式、仍生效的 temp_unschedulable_reason 账号规则或 rate_limited_at/rate_limit_reset_at；普通 error 状态或管理 HTTP 错误不足以推导状态码。仅有限流起止时间不能证明账号额度耗尽，详见[429 复核](unified-monitor/automatic-repair.md#429-额度耗尽与普通限流)。受限 DTO 隐藏依据时返回 cleanup_evidence_unavailable。发送前重新读取并比对编号、分组、账号设置、绑定及错误指纹。指纹保留创建时间和实际错误依据，401 不依赖也会因普通探测或额度更新而变化的通用 updated_at。429 另绑定额度证据和可见的账号版本。每项先关联目标索引，再记录发送意图，最后发 DELETE；结果未知不重复发送。 |

Sub2API v3 远端自动清理与重登同时开启时，本轮发现过账号级 401 的编号受保护，包括当时有效的临时 401 和未获重登资格的记录。临时限制本身不触发重登。已有关联账号时，清理要求本轮已结案的明确登录拒绝。另一种情形是本轮已确认本地账号与纯凭证均不存在，交付和归属证据无冲突。该项跳过重登，仍要复核本地证据。两者的重新观察和删除前复查均须匹配原账号、分组范围和版本摘要，包含 OAuth 身份与 `updated_at`。原 401 改为 402、403、429 或移出范围也不会解除保护。重登证据不足时保留并记录 `cleanup_relogin_not_failed`。在“不限来源”下，本机查无引用的合法外部标记可以进入复核。仅当前项目上传仍须正面证明归属。前后两次完整清单都须确认显式标记唯一，签发关系与首次核对相同。检测到本机关联、冲突或资料不可读时，逐项结果按[保留原因表](unified-monitor/absence-review-2026-12-24.md#回执与恢复)分类。无法细分时使用 `cleanup_local_unconfirmed`。删除前单项本地归属变化或远端账号变化分别记录 `cleanup_local_changed` 和 `cleanup_account_changed`。发送前无法读取本地证据时记录 `cleanup_local_unavailable` 并停止后续操作。逐条回执可选的 `repairDecision=local_absence` 只描述筛选时确认缺失，删除仍须单独核对 `outcome`、`code` 和管理响应。独立的 429 仍按清理策略判断。详见[自动重登边界](unified-monitor/automatic-repair.md)。

上传后连接中断时，账号与纯凭证按原操作、目标实例和配置版本只读核实，读取前后均检查当前版本。Sub2API 的完整、新鲜列表中，远端编号和原操作标记都必须唯一，且命中同一条范围内记录。账号标记与库存绑定不能混用。组外、重复、无法识别的备注和已过期观察均不能确认交付。以后主动观察库存未决记录也遵守相同的范围要求。已获保存回执的记录另按可见性计算预占，不能把“暂未列出”解释为未发送并重传。

Sub2API 受限删除成功时返回 HTTP 200、`code=0`、匹配的 `data.id` 和删除前的 `data.status`。可识别的账号状态为 `active`、`inactive`、`disabled`、`error`、`expired`。其中 `error` 描述原账号状态。外层 `status` 是本次管理请求的结果，可省略。出现时只接受去除首尾空白且忽略大小写后的 `success`、`succeeded`、`ok`、`completed`、`deleted`。排队、执行中、空值及其他不能证明成功的内容均记为结果未知，不重发删除。完整权限处理器返回相同 HTTP 与业务码，`data` 仅含 `message="Account deleted successfully"`。错误编号、未知状态、模糊消息、显式失败或结果未定的标志均不能确认删除。控制台保存回执并刷新远端观察。403 表示删除未获准。404 可能表示账号已不存在或超出密钥的删除权限。请求发送后连接中断、返回 5xx 或成功回执与所选账号不符时，操作记为待核实。再次查询同一操作编号只读回已记录的结果。[上游受限删除处理器](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/handler/admin/custom_admin_key_accounts.go#L137-L183) · [事务内的账号权限检查](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/service/custom_admin_key_accounts.go#L175-L218)

管理 HTTP 401 表示密钥无效或已失效，403 表示权限不足，423 表示目标管理服务锁定。回执分别核对 `management_unauthorized`、`management_forbidden`、`management_locked` 和对应状态码。笼统的 `management_denied` 不能单独证明请求遭到明确拒绝。该轮停止后续请求，新操作使用当前服务配置。CPA 完整列表、路由策略、逐条文件下载和 WHAM 转发的外层管理拒绝均中止整轮观察。CPA 内层 401/403 表示该授权被拒绝，402 是计费或订阅响应，429 表示限流。5xx、超时、管理端失败及一次授权拒绝均保留诊断。CPA 默认清理规则接受的明确终态代码包括 `refresh_token_invalidated`、`refresh_token_expired`、`refresh_token_reused`、`token_revoked`。每轮重新检查该事件时间。普通 Codex 的结构化 invalid_grant 还须有刷新端点的 HTTP 400 或 401 及相同的独立失效证据。重复读取旧缓存不会延长其期限。

CPA 删除前复核遇管理拒绝时，尚未发送 DELETE。实际 DELETE 的 401/403 或 423 是已发送后收到的管理拒绝。DELETE 的 404、5xx、取消或缺少规定的单项成功回执进入待核实状态，后续以完整名录和单项文件查询核对。CPA 8.0.76 会在文件已被移除但登记表更新失败时返回 500，单次错误回执无法单独决定远端状态。

CPA 删除接口按文件名执行，不支持指定预期授权代际。控制台在提交前复核身份、授权和策略。最后一次读取与 DELETE 之间，外部程序仍有可能替换同名文件。

CPA 采用内层 HTTP Date 和 Age 计算观察年龄。缺少有效 Date 时保留上游状态码与接收时间，健康及窗口时效待核实。两种 CPA 清理规则均要求内层 Date 在一分钟内且无正数 Age。独立续期事件必须覆盖目标实际文件的修改时间，以及已知的创建、采纳、最近刷新和续期成功时间。缺少文件修改时间或文件替换晚于该事件时，保留远端文件并等待当代证据。

受限列表返回的账号 ID 稳定，但用户、workspace、OAuth client、授权代际与各窗口额度在该响应中不可见。保存回执可以确认一次导入的动作与目标账号 ID，后续健康和额度等待独立证据。当前补充策略直接使用本轮完整清单，不为缺席的历史已保存账号逐一请求详情。本轮刚保存但仍未列出的账号会预留名额。结果未知的上传保留原操作凭据。账号缺席不能单独证明删除成功。[受限账户投影](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/handler/admin/custom_admin_key_accounts.go) · [Codex 导入](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/handler/admin/custom_admin_key_codex_import.go)

窗口剩余百分比用十进制有理数换算为万分位，四舍五入一次。各独立身份取适用窗口中的较低值，合计直接相加。例如 5%、10%、8% 合计为 23%。观察有效十分钟，窗口自身的更早重置时间提前结束有效期。CPA 按 18000 秒和 604800 秒窗口分别归类。一个窗口缺失时保留已观察的另一个。仅额度归属和两个计量窗口均可核实的正常独立身份进入完整总量。来源未声明的单窗口例外保持未知。credits、消耗金额、token 数和额外功能窗口另有计量单位。

### 补号候选和发送回执

账号来源的 `accountAttempts[].authorizationSaved` 只描述准备结果。是否已发送看同项 `delivery.outcome`。探针拦截记为 `not_sent` 和 `quality_gate_blocked`，新授权无法核实为 `account_authorization_unconfirmed`，本地归属保护为 `account_guard_blocked`。它们都不能增加 `dispatched` 或 `accepted`。明确拒绝只增加发送数。确认保存或独立读回确认才增加已补充数，按原子任务或库存领取号计一次。回执与汇总矛盾时，保留操作号核实，不能自动重放。

补号预览和执行共用同一份本地交付检查。账号与纯凭证都检查同一数据目录里两种服务、所有实例的账号交付日志、账号管理逐项上传回执和库存历史。已知邮箱命中时在候选截取前排除，取得授权后还会核对成员与工作区，发送前再查本地记录。已确认或未决交付阻止再次补号。明确拒绝只排除本轮已尝试的成员，不能撤销其他操作的成功或未决记录。

跨目标历史只用于排除候选。原操作的核实、远端归属和删除仍须匹配原目标与绑定。上传冷却按服务类型计时，同一服务更换地址不会重置冷却。历史交付不计入本轮发送数、确认数或当前可用数。同轮已保存但暂未列出的记录仍按原操作占用一次容量。明确选定对象的手动上传与原账号的 401 修复保留各自的授权、占用和未决检查。独立接受回执缺少 `confirmedAt` 时保留待核实，不用本地时钟推定确认时间。

是否曾上传只取本地证据。远端观察另用于判断缺口并防止创建冲突。Sub2API 的分组范围只影响需求，范围外的显式邮箱、有效成员和工作区仍可阻止创建。CPA 保留写入前的同名文件保护。远端身份不能补造交付回执，清单缺席或文件不存在不能撤销历史上传。未留下本地证据且未暴露可辨身份的外部上传无法可靠识别。

## 格式转换与其他客户端

库存只接收兼容 ChatGPT/Codex 的授权。客户端或路由标记明确指向其他应用、身份相互冲突时，拒绝使用该凭证。导出中明确关闭的扩展标记不会单独使 Codex 凭证失效。请从原账号取得兼容授权，勿通过修改标记或客户端编号绕过身份核对。

导入支持两种 Sub2API 导出头：`type=sub2api-data, version=1, accounts`，以及当前 2.25.0 导出的 `exported_at, proxies, accounts`（省略 type/version）。后一种要求有效的 RFC3339 导出时间和显式代理数组；显式声明了未知格式或版本时仍拒绝，不能借缺少标记绕过逐条 OAuth client 和身份校验。[导出结构与生成代码](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/handler/admin/account_data.go)。账号里的 Unix 秒数到期时间与时间字符串均可解析。原文、未知扩展、大整数和显式零值保留在受保护源材料中，浏览器预览只统计可识别条目，正式导入逐条给出回执。

库存保护原始 CPA 原生文档或 Sub2API 源配置。CPA 使用保存的优先级和权重。Sub2API 手动上传和自动补充都使用“服务配置 → Sub2API”保存的全部目标号池、代理、并发、负载因子、优先级、模型和指纹设置。例如服务配置选中 7、19 两个号池，巡检读取两个号池内的可见 OAuth，上传请求带上 7、19。自动补充按密钥可见的完整 OAuth 列表检查远端总量上限。受限接口无法判断外部导入的两个账号是否共用一个 grant。目标支持自动暂停，受限新建允许默认计费倍率 1。请求时区需按目标服务能力设置。来源 URL、issuer、代理地址、模型路由、旧额度缓存与未知扩展只保留在受保护副本中。

Sub2API 2.25.0 在创建时还会应用目标实例自己的 OAuth 初始化策略。该策略启用且匹配 OpenAI 时，可以覆盖请求中的号池、并发、优先级、负载因子与初始模型。创建回执只含动作与账号 ID。排查实存值时可用回执中的 ID 在目标账号详情核对，并查看该实例的 OAuth 初始化策略。[目标创建入口](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/service/admin_account.go#L555) · [上游初始化字段](https://github.com/Cengyj/sub2api/blob/d2b22bc5520388ee435278f08d634ed0c878f75e/backend/internal/service/oauth_auto_config.go#L229-L236)

CPA 目标以文件名替换，Sub2API 创建缺少跨客户端强制唯一身份约束。操作绑定及发送前、发送后核对覆盖本程序的领取、投递与恢复。不同客户端在最后核对与请求落地之间仍可能修改远端，同主机租约不能约束这些客户端。每次派发独立保存实际请求材料摘要。授权刷新、远端已保存、健康状态、额度和删除分别核实。

## 隔离验收与规模

**历史记录。** 本节记录当时版本的测量、命令及外部验收范围，未覆盖后续代码变更。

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

Sub2API 2.25.0 的上传验收使用上述固定提交的源码和回环 HTTP 合成夹具。当时更新本地容器后，曾在已配置目标只读核对 OAuth 分页、可见记录数量和本地观察读回。真实账号上传、目标对写入字段的最终处理、授权健康与剩余额度未纳入该次验收。

早期发布版夹具使用临时配置和临时管理密钥。CPA 8.0.76 镜像前缀 `f6b9ed3d94b0` 在隔离网络内完成空库读取、单条合成授权提交和绑定读回。WHAM 转发因隔离网络不可达，窗口状态为查询失败。早期 Sub2API 发布版演练使用镜像 `sub2api-cengyj:6b27cec`、临时数据库及受限测试密钥，验证了管理端 423 的准入回执。

## 提前补充的证据

提前补充沿用相同的创建接口和发送前完整列表复核，不增加独立巡检循环。预测时钟仅来自匹配当前远端资源的本地成功上传记录；CPA 按当前正常独立身份合并重复文件，Sub2API 受限协议按可用 OAuth 账号记录处理。派发前重新检查批次名额、临近时间和目标数量加提前名额的上限。若此时实际出现普通数量或额度缺口，按原条件处理，不占提前名额；外部账号已补满时确认未发送并释放本地领取。

对账号来源，当前清单的项目标记必须能唯一归属到原操作，不能和独立上传共用同一标记。Sub2API 受限清单允许按已确认的远端编号识别隐藏备注，其他组上的同一标记、当前已有的其他备注或绑定都会阻止该回退。CPA 在全部来源视图中可用既有列表的标记摘要、精确文件引用和本次 WHAM 身份核对上传时间，不为确认时间额外下载文件。该摘要不参与授权、删除和写入回执确认。已打开的提前批次仍按当前可核实的身份与原预留管理，切换范围或更换显示名不等于释放名额。缓存证据要求见[观察存储](inventory-storage.md#运行记录和大规模观察)。
