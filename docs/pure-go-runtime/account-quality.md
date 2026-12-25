# 账号推理探针与上传门禁

账号和纯凭证都可使用已保存且符合条件的授权查看模型目录、运行糖果探针和手动绘图。纯凭证不创建账号任务，也不会触发登录、密码或 2FA 操作。

本文说明当前代码的操作与存储规则。文中的早期截图、交互回执及 [2026-11-09 糖果题诊断记录](candy-probe-diagnostic-2026-11-09.md)仅覆盖各自的历史版本，不能用来确认当前测试或部署状态。

## “推理探针”列表示什么

账号列表中的“推理探针”展示指定模型是否答对内置糖果题。完整整数答案 `21` 记为 `1/1`；其他完整整数记为 `0/1`。当前判定与比分收在同一结果区域内，测量时间、模型、规则版本、耗时和失败原因可在详情查看。排队、运行、失败、未知和历史结果继续区分；未可靠保存的结果显示“保存未确认”。点击结果只打开详情，不发起推理。

**这是固定题目的本地判题，不是标准 IQ、模型排名或上游降级鉴定。** `normal` 表示本次答对，`degraded` 表示本次返回了有效整数但没有答对。输出格式、模型随机行为和所选推理强度都会影响结果；单次回答不能证明模型身份或账号中其他模型的能力。手动“鹈鹕骑自行车”题提供 HTML／SVG 2D 动画供人查看，不计入糖果题分数，也不参与上传门禁。
检测会发送合成提示并产生实际模型推理，可能消耗账号额度、令牌或费用。不能保证每次消耗固定，尤其是较高推理强度。它与[账号用量查询](account-insights.md)的只读信息请求不同。关闭弹窗或取消本地等待不能保证撤销已经被上游受理的推理及其额度消耗。

## 规则与协议边界

规则版本为 `candy-v1`，完整提示和本地评分见 [rules.go](../../internal/modelprobe/rules.go)。糖果题与用户指定的 [ranxi2001/sub2api](https://github.com/ranxi2001/sub2api/blob/b50754c0facddce08ef13900dfc1302061d1710b/backend/internal/service/pelican_scheduled.go#L19) 内置题一致：

| 形状 | 苹果味 | 桃子味 | 西瓜味 |
| --- | --- | --- | --- |
| 圆形 | 7 | 9 | 8 |
| 五角星形 | 7 | 6 | 4 |

可凭手感分辨形状，并在活动前决定每种形状的取数。要求保证拿到不同形状的苹果味与桃子味配对。标准答案为 **21**：取 9 颗圆形和 12 颗五角星形；9 颗圆形必有苹果或桃子，12 颗五角星形必同时有苹果和桃子，因此能组成异形配对。本地测试枚举六格糖果数量，验证不存在更少的固定形状配额能保证成功。题义允许按形状选择；若完全随机盲抽、不区分形状，结论不同。

回答必须是完整、规范的非负十进制整数，仅允许前后空白。`21` 为 `1/1`，其他有效整数为 `0/1`。解释、JSON、Markdown、前导零、负数、空串、拒答、超时或未完成输出属于失败或未知，**没有分数**。当前策略的 `minimumScore` 固定为 1。不接受旧六题阈值，也不显示或折算旧六题分数。

推理探针只使用已保存的 ChatGPT/Codex 授权，通过 `POST https://chatgpt.com/backend-api/codex/responses` 调用模型。

服务读取与当前账号匹配的 OAuth access token 和账号 ID，不登录、不刷新令牌、不修改 2FA，不转用其他授权。一次请求提交一道糖果题，`stream=true`、`store=false`，不启用工具。只有确认 SSE 完整结束、终态为 completed、返回模型与所选模型相符、输出结构有效且流式片段相互一致后，才评分。HTTP 200、`[DONE]`、一段文字或部分输出均不足以判定完成。日期版本模型名可匹配所选基础名称；其他模型被拒绝。

网络层使用现有 Go transport，每次 POST 标记为 `SingleAttempt`。不重试、不跟随重定向、不重放 challenge、不跨账号或跨授权端点降级；调用受 context、超时和响应上限约束，糖果题为 1 MiB，手动绘图为 16 MiB。取消或结果未知后再次检测属于新的推理请求，可能再次消耗额度。

上述实现不保证每个账号拥有填写的模型及推理强度权限；401、403、限流、网络和未完成输出按真实失败显示。探针不会修改上传模型映射或上游权限。

## 账号列表与探针入口（2026-11-07）

账号和纯凭证的“推理探针”列显示等待数据、尚未检测、检测中、失败或已有结果。点击结果只打开详情。早期布局见[账号指标状态记录](account-metric-states-2026-11-07.md)。

从账号“更多”菜单可查看探针详情或发起探针。冷却、排队或检测失败时仍可查看详情，按 Escape 关闭后焦点回到原入口。用量列也显示探针已核实的 HTTP 错误。

历史摘要按主体存入快照，不参与当前评分、上传放行或重试。仅展示已保存的历史，不从最近一次尝试补建历史条目。早期验收见[用量与探针历史记录](usage-probe-history-2026-11-06.md)。

## 账号模型目录（只读）

`GET /api/account-quality/models` 使用 `id` 指定一个[观察主体](account-insights.md#标识缓存与授权版本)。账号传任务原始 ID 和 `accountVersion`。首次读取可省略 `authorizationRevision`，已取得时应同时回传。纯凭证传完整的 `credential:<库存 ID>` 和 `authorizationRevision`，不得传 `accountVersion`。同一参数只传一次。

读取目录只向上游发送一次 GET，上传前检查关闭时也可使用。该请求读取已保存授权，不会登录、刷新 token、发起模型推理或改写检测策略、授权文件与上传模型映射。读取期间持有查询租约，按当前主体和授权核实结果。授权或代理变化时丢弃过期响应。

| 已保存授权 | 官方目录 | 响应 `source` |
| --- | --- | --- |
| ChatGPT / Codex | `GET https://chatgpt.com/backend-api/codex/models?client_version=0.155.0` | `codex-models` |

成功响应包含 `authorizationRevision`、`models`、`source` 和 `fetchedAt`。每个模型提供 `id`、`displayName` 与上游声明的 `reasoningEfforts`。Codex 保留目录返回的有效模型，包括 `visibility: hide` 或 `model_picker_enabled: false` 的条目。这两个字段控制官方客户端选择器展示，不代表调用权限。只排除明确 `available: false`／`enabled: false` 的条目，转换方式参考 [sub2api 的 Codex manifest 投影](https://github.com/ranxi2001/sub2api/blob/b50754c0facddce08ef13900dfc1302061d1710b/backend/internal/service/openai_models_list.go#L114)。实时条目没有声明推理强度时返回空数组，不凭模型名称推测账号权限。

目录请求的 `client_version`、`Version` 与 `User-Agent` 版本统一为 `0.155.0`。[官方模型描述](https://github.com/openai/codex/blob/b1e72963c3b71a9265a551e54beff078384efed9/codex-rs/models-manager/models.json) 中 GPT-6.1 Sol／Astra 声明最低客户端版本 `0.153.0`，GPT-6 Sol／Luna 声明 `0.155.0`。目录版本协商与展示字段过滤分别处理，不改变已保存账号授权或模型配置。

Codex 成功响应另有可选 `suggestedModels`，提供账号目录未列出的常用模型；两类在 API 与页面状态中分别保存。选项参考 [sub2 默认模型](https://github.com/ranxi2001/sub2api/blob/b50754c0facddce08ef13900dfc1302061d1710b/backend/internal/pkg/openai/constants.go#L23) 与用户指定模型清单，包含 GPT-6.1 Sol／Terra 等。实时条目排前，常用条目带来源标记，选中后说明未列入账号目录；不要求用户手输 ID。按所有已返回 ID 去重，因此明确禁用的模型也不会被常用选项重新加入。GPT-6.1 Sol 的强度参考嵌入官方描述（low／medium／high／xhigh／max／ultra），Terra 参考 sub2 的配置选择（none／low／medium／high／xhigh／max）；这些是模型预设能力，不是账号权限验证。

有效的空目录返回 HTTP 200、`models: []` 和空目录说明，Codex 的常用选项仍独立可选；查询失败返回非 200、安全错误说明、稳定 `code`，必要时附上游 `httpStatus`，并清空旧实时与常用选项，不以预设伪装成读取成功。不使用旧目录补充权限。模型目录与常用选项均不等于已经验证推理成功，实际调用仍按提交时的上游结果处理。请求有独立超时和 1 MiB 上限，不重试、不跟随重定向、不跨授权路径降级。

## 探针卡片交互（2026-11-05）

卡片统一为题目、可搜索模型、推理强度组成的参数区，以及操作条、结果区和折叠详情，不使用题目页签。桌面三项同行，窄屏题目独占一行；长账号与模型有省略和完整标题提示。模型菜单支持搜索、方向键、Enter、Escape、自动滚动当前项，并按可视高度选择展开方向。读取目录失败或为空时如实提示，保留重读和显式输入入口。

单条糖果检测的 `POST /api/account-quality/refresh` 与手动绘图的 `POST /api/account-quality/manual` 支持可选 `options: {model, reasoningEffort}`。省略沿用已保存全局配置。提供时须完整包含两个字段。本次选择不写全局模型、上传策略或 revision，执行及缓存绑定本次参数。在途不同参数不合并，手动绘图使用同一 `requestId` 更换参数返回冲突。设置页选择仅更新草稿，点击保存后才更新默认策略。

参数不同的有效测量保留实际分数与模型，详情说明该结果不适用于默认上传策略。快照的 `staleReason` 区分结果过期（`expired`）、账号不可用（`account_unavailable`）、授权变化或结果绑定缺失（`authorization_changed`）及参数变化（`options_changed`）。运行、提交或结果待核实时锁定题目和模型，未知结果只读取核对，不自动重放。

2026-11-05 的历史合成截图及交互回执见 `ui/probe-layout-20261105-*`，覆盖宽屏、390/320px、低高度键盘长列表、绘图、取消、空/失败目录、单次参数与设置草稿。合成推理仅在 fixture 执行，不使用真实账号额度。

失败时结果卡直接展示原因、错误码和已取得的响应 HTTP 状态；账号行显示“查看错误详情”，点击即可打开。失败不会显示为待开始空态，上次有效成绩单独标明，本次失败卡使用本次尝试时间。手动绘图采用相同错误组件；没有具体消息时也能查看已保存的错误码和中文兜底原因。

`lastAttempt.httpStatus` 和手动记录的 `httpStatus` 只保留实际取得的 100–599 状态。HTTP 200 仅表示 HTTP 请求成功，流式或格式检查仍可能失败。没有保存状态码时不补造，也不重新推理取得错误信息。诊断只使用有限的中文分类，不保存凭据、请求头或原始上游正文。历史合成证据见 `ui/probe-errors-20261105-*`。

探针取得的 HTTP 401、402、403 等错误同时显示在“已用比例”列，使用危险色；HTTP 429 显示“HTTP 429 限流”，在用量列、用量详情和探针结果中统一使用提醒色。它表示请求限流，不推断账号封禁、授权失效或欠费。点击用量可查看糖果探针／鹈鹕绘图来源、观察时间及安全原因。实际用量百分比和下一次重置时间保持原值，两个额度窗口继续上下排列。查询与探针相同状态码在账号行合并并保留来源说明，不同状态码同时展示。

批量 `GET /api/account-quality?ids=...` 的 `snapshots[id].httpObservation` 为可选字段，包含 `status`、真实取得时的 `httpStatus`、`errorCode`、安全 `message`、`finishedAt`、`source: candy|pelican` 与 `model`。服务端从自动糖果与手动绘图中选择最新的明确观察，绑定当前账号授权与传输身份；授权变化或账号不可检测时隐藏。完整成功可清除此前的探针 HTTP 错误，排队、执行、取消、无响应和 HTTP 200 格式错误保留此前明确观察。用量查询成功不会清除探针错误，探针成功也不会清除独立的查询错误。

糖果探针的 HTTP 观察独立持久化并绑定原授权。失败观察需要明确的 300–599 状态码，不从错误分类或上次尝试推断。手动绘图的 HTTP 观察仅存于当前服务内存，不改写自动分数、上传策略或用量缓存。账号进入回收站后隐藏观察，恢复时重新核实授权。读取这些状态不会发起模型请求。历史交互证据见 `ui/usage-http-20261105-*`。

## 使用入口与配置

若本地写入失败，先重新读取配置。只有服务仍能核实原策略且明确允许重新保存时，页面才会保留草稿供手动修复。修复前探针仍暂停。文件损坏、版本倒退或同版内容不一致时，请先检查私有数据目录，页面不能用默认值覆盖原文件。保存成功须核实新版本及提交内容。保存期间继续编辑的值保留在草稿中，保存和重新读取均不发起模型检测。

在“服务配置 → 推理探针”选择模型目录来源，再搜索并保存检测模型。未提供目录时可切换来源或使用“输入模型”手动指定。配置由同一服务的浏览器共享。清除网页设置只影响浏览器偏好。未保存草稿不影响运行，遇到冲突或保存结果待核实时，请先重新读取、核对，再明确保存。

`GET /api/account-quality/settings` 读取当前策略。`PUT /api/account-quality/settings` 须完整提交 `schemaVersion=1`、读取到的正整数 `revision` 和下表全部字段。初始版本为 1，成功保存后递增。每个字段须按原名明确填写一次，关闭的开关传 `false`。

| 配置 | 默认值 | 含义与范围 |
| --- | --- | --- |
| 上传策略开关 `enabled` | 关闭 | 与 `beforeUpload` 共同控制上传前检查，不限制主动检测 |
| 上传前检查 `beforeUpload` | 关闭 | 只有它与 `enabled` 同时开启，上传才进入检测策略 |
| 检测模型 `model` | 空 | 批量和上传前检查需要已保存模型，单条可临时选择模型名称，最长 128 字符 |
| 推理强度 `reasoningEffort` | `high` | 支持 `none/minimal/low/medium/high/xhigh/max/ultra`；目录声明了强度时按模型筛选，是否可用由上游模型决定 |
| 通过阈值 `minimumScore` | `1` | 仅接受整数 `1`，表示答对唯一的糖果题 |
| 糖果题超时 `timeoutSeconds` | `90` 秒 | 1–300 秒，外层任务更短的取消期限仍有效；手动绘图独立使用 300 秒 |
| 重复检测冷却 `cooldownSeconds` | `60` 秒 | 0–86400 秒；冷却不是自动重试计划 |
| 结果有效期 `resultTTLSeconds` | `900` 秒 | 1–86400 秒；还必须满足相同授权、传输身份与规则等校验 |
| 低于阈值时不上传 `blockDegraded` | 开启 | 仅对得到有效分数但低于阈值的结果生效 |
| 检测失败或结果未知时不上传 `blockFailed` | 开启 | 对允许按失败策略处理的探针错误生效 |

页面只显示“上传前检查探针结果”一个开关。明确切换时才同步 `enabled` 与 `beforeUpload`，其他编辑保留原组合。关闭时，手动糖果题和鹈鹕绘图仍可使用。没有默认模型时，“发起推理探针”会先打开详情供选择模型和强度，点击开始才运行，单次选择不会改写全局策略。批量检测需先保存默认模型。没有定时模型检测，页面读取状态和轮询不会自行发起推理。

工具栏“更多”中的“所选账号探针”只提交已勾选的账号及纯凭证。“全部账号探针”请求服务端读取完整范围，不受当前分页或筛选限制。两者都由后端逐项核对资格、占用和冷却。回执中的 `accepted`、`merged`、`skipped` 分别表示新受理、合并和跳过。HTTP 202 不能证明检测已完成。

详情区区分未检测、排队、检测中、完成、失败、取消和跳过，并展示最新尝试原因。关闭详情只关闭界面，已经受理的检测继续执行；需要停止时使用“取消检测”。失败或取消后，最近有效测量作为历史保留，并同时说明最新尝试的真实状态。

`POST /api/account-quality/refresh` 提交糖果探针。单条和所选请求须带非空 `ids`，最多 1,000 项。`authorizationRevisions` 须且仅覆盖全部所选账号和纯凭证，`accountVersions` 须且仅覆盖全部所选普通账号。即使某项可能因冷却跳过也要带齐版本。只选纯凭证时省略 `accountVersions`。全部账号探针使用 `{"all":true}`，不能同时带 `ids` 或版本映射。范围校验见[用量查询](account-insights.md#所选范围全量和取消)。

`POST /api/account-quality/cancel` 只取消原任务。提交非空 `ids` 和逐项匹配的 `checkIds`。纯凭证还须在 `authorizationRevisions` 中提交原授权版本，普通账号如提供也须匹配。使用各主体快照的 `flightCheckId` 和 `flightAuthorizationRevision`，不要把批量回执的一个编号套用到所有主体。不要传 `accountVersions`、`options` 或全量范围。

同一邮箱的多条记录可能共用一个任务，`lastAttempt` 只表示本条记录的上次尝试。任一任务或版本不符时整批拒绝，同一任务只取消一次。维护期间仍可取消已有任务，收尾结束才算排空。

上传前检查只能接管同一账号、同一操作、同一授权和相同参数的排队探针。先前任务仍在退出时，等占用释放后再确认当前选择。目录读取失败时保留可查看的历史，不能用先前的状态放行新检测。

## 手动检测：鹈鹕骑自行车

打开账号的推理探针详情后，在“检测题目”中选择“鹈鹕骑自行车 · 2D 动画”，选择模型与强度，再点击“开始手动检测”。该固定题与目标 sub2api 项目一致，要求创建以 SVG 绘制的鹈鹕骑自行车 HTML 2D 动画，直接交付无外部依赖的独立 HTML。探针使用本次选择的模型和推理强度，以及全局冷却和已保存授权。绘图使用独立的 300 秒（5 分钟）超时，不沿用糖果题默认的 90 秒；页面提示绘图通常约需 3 分钟。主动取消、服务关闭和授权失效仍可提前终止，超时不自动重试。打开详情、切换题目和读取结果均不发送推理请求。

手动结果与糖果题评分、上传前缓存完全独立，不会将绘图成功当作推理通过。最多一个手动任务同时执行；请求 ID 在 24 小时内去重，失败或响应丢失不自动重试。任务受账号租约与服务生命周期管理，取消、回收账号或停止服务会结束活动任务，修改上传前检查开关不会取消已提交的绘图；关闭详情窗口只停止页面读取。聚合探针状态包含手动活动数，部署前须一并排空。

绘图 SSE 响应预算为 16 MiB，最终完整文档上限为 2 MiB。仅在收到完整一致的 completed 终态后才接受结果。超限或截断时不展示部分文档，不自动重试。完整的 HTML 或 SVG 均通过 `html` 字段返回，不再提供单独的 `svg` 字段。糖果题的响应预算仍为 1 MiB。

作品仅保存在当前服务内存中，重启后不保留。后端核对文档边界与大小，保留动画需要的内联 CSS 和脚本。前端用 `sandbox="allow-scripts"` 的独立 `iframe/srcdoc` 预览，不允许同源访问，CSP 禁止外部网络资源。可放大、按原始大小查看、查看源码或下载 HTML。

| 手动绘图操作 | 请求与版本要求 |
| --- | --- |
| 读取当前状态 | `GET /api/account-quality/manual` 传 `id`。普通账号须带 `accountVersion`，首次读取可省略 `authorizationRevision`。纯凭证须传 `authorizationRevision`，不传 `accountVersion` |
| 开始 | `POST /api/account-quality/manual` 提交 `id`、新 `requestId`、`task="pelican-svg"`、`authorizationRevision` 及可选的完整 `options`。普通账号还须传 `accountVersion`，纯凭证不得传此字段 |
| 读取原回执 | `GET /api/account-quality/manual` 传 `id`、原 `requestId` 和原 `authorizationRevision`。账号和纯凭证都不传 `accountVersion` |
| 取消 | `POST /api/account-quality/manual/cancel` 提交 `id`、原 `requestId` 和原 `authorizationRevision`。不传 `accountVersion`、`task` 或 `options` |

`requestId` 长 8–128 个字符，只能包含英文字母、数字、连字符或下划线。页面按原请求编号和原授权核对未知结果。取消已受理后，任务可能仍在收尾，继续读取同一编号即可。授权或账号操作已变化时，原作品不再展示。上次任务尚未退出时继续占用该主体，退出后仍须遵守冷却。

2026-11-05 的 HTML 动画预览历史验证见 `ui/pelican-html-20261105-*`。

## 上传前的两项独立策略

账号手动上传、重登后上传、2FA 后上传、巡检回传及库存凭证上传均核对检测策略。号池监控只使用 v3，启用巡检不会自动开启检测。身份、授权、其他独立开关和上传规则仍须分别核实。

在检测功能和上传前检查均开启的前提下：

| 预检结果 | 控制规则 |
| --- | --- |
| 有效分数达到阈值 | 此项检测通过，随后继续其他上传校验 |
| 有效分数低于阈值 | 由 `blockDegraded` 决定是否阻止 |
| 探针网络失败、超时、输出不完整、不支持等可配置失败 | 由 `blockFailed` 决定是否阻止；不会制造通过结果 |
| 账号/授权身份不符、已知授权到期、401、缺少授权、代理身份未确定、无安全 transport、非法配置、重定向 | 安全前提不成立，不能靠关闭失败策略放行 |
| 策略不可读取或持久性未确认、结果未可靠保存、账号忙、取消、授权或策略已变化 | 暂停本次上传，核实后再操作 |

两项阻止策略互不替代。关闭“低于阈值时不上传”不会同时允许超时或未知；关闭“检测失败或结果未知时不上传”也不会允许身份不符、到期授权、未可靠保存的结果等安全前提失败。允许某类失败只表示用户选择继续既有上传流程，界面仍保留该错误，不能改写为“检测通过”。

在号池补充中，登录授权已保存与上传已确认分开记录。按当前策略拦截时，这个候选没有发送、没有占用上传名额，也不会触发上传冷却。仍有缺口时允许其他合格候选独立接受检查。检测期间、结果写入期间或提交上传意图期间发现策略变化或无法读取时，停止本轮，避免其他来源沿用失效决定。发送前的策略复查只核对已读版本，不再次调用探针。详见[账号补号与重复上传](../unified-monitor/README.md#账号补号与重复上传)。

批量上传在任何 Sub2API 远端请求之前进行整批门禁检查。任一账号被策略拒绝，当前批次均不开始 Sub2API 请求；不会自动剔除失败账号后上传其余账号。用户应核对账号列与详情，再明确重新选择上传范围。**零 Sub2API 请求不等于零上游推理请求**：前面已执行的探针可能已经消耗额度。预检通过后的远端更新、创建和结果未知仍遵循原 Sub2API 同步语义，本功能不把远端失败改写为成功。

未装配检测控制器的独立上传入口也会读取持久策略。仅在策略文件确实缺失或策略有效关闭时才可跳过检测。若策略已启用、损坏或无法可靠读取，暂停该次上传。

## 账号锁、缓存与重启

主动检测取得查询租约，与同邮箱的登录、重登、刷新和安全操作互斥。纯凭证还须取得库存条目租约。账号手动上传保留占用到上传结束。新账号操作可取消在途任务，等待原租约释放后再开始。工作流内的自动上传沿用已持有的账号所有权，不递归申请同一把锁。取消后仍须等实际退出，迟到结果要重新核实身份。

普通账号的[授权版本](account-insights.md#标识缓存与授权版本)包括账号版本和授权文件元数据。更新前的普通账号探针缓存不能直接放行上传。

通过缓存须匹配授权版本、身份、代理和 TLS 设置、所选模型、推理强度、阈值和规则版本。成功结果由私有字段 `resultRevision` 绑定原授权，快照接口使用 `resultAuthorizationRevision` 返回该版本，不能借用最近一次尝试的 `accountRevision`。单题结果缺少绑定时按历史显示，不能用于放行。授权替换、传输身份或配置变化、结果超时或当前授权已到期时，原通过结果不再适用。

上传只能复用已可靠持久化、仍有效且最新尝试成功的匹配结果。**新尝试失败、取消或被取代后，不能借用更早的通过结果放行。** 最近有效结果仍可作为历史展示；历史展示与当前门禁资格是两件事。缓存读取损坏时保留原文件并显示不可读取，不以空记录或默认正常覆盖。

重启不会自动重放上次排队或执行中的推理。这类记录标为已中断/取消，用户可在核实后重新提交。已完成历史结果仍按当前身份和策略重新校验，不能仅因磁盘上有一个 normal 就视为可复用。

## 数据位置、权限与回收站

检测策略、观察快照与恢复记录均为私有权限的明文 JSON，保存在输出根下。

```text
<OutputRoot>/account-quality/settings.json
<OutputRoot>/account-quality/<主体 ID 的 SHA-256>.json
<OutputRoot>/account-quality/<主体 ID 的 SHA-256>.pending.json
```

普通账号按任务原始 ID 命名，纯凭证按完整的 `credential:<库存 ID>` 命名。计算文件名摘要时包含类型前缀。观察文件只包含规则结果、最近尝试、归一化错误、时间和身份绑定等元数据，不含 OAuth token、密码、Cookie、完整模型回答或提示回放日志。中断时先核对前一份可信结果，具体见[观察恢复规则](account-insights.md#升级与回退边界)。

文件沿用私有原子写入机制。Unix 系统目录要求 `0700`、私有文件要求 `0600`；Windows 使用现有私有 ACL 规则，并拒绝不满足规则的目录/文件和重解析路径。读取会检查普通文件、大小、身份、权限和 JSON 结构，不在只读判断时修复不可信权限。平台代码存在不代表已经完成本轮 Windows 原生验收。

只有策略文件真正不存在且没有已知持久化失败时，服务才采用关闭的默认策略。已有策略缺字段、字段重复、包含 `null`、版本或范围无效、权限异常时，不能当作已关闭。文件替换后持久性未确认时，先核实实际文件和存储状态，再明确保存。删除设置文件会丢失原上传限制。

账号移入[回收站](recycle-bin.md)时保留模型检测历史，回收账号不再具有主动检测资格；重启也会读取受保护的历史 ID。恢复不会重放原检测，旧结果继续接受账号修订与授权校验。

明确永久清理进入 `purging` 后，共用清理路径删除对应账号的哈希观察文件。仍活动的账号、未退出的检测或缓存删除/持久化失败会阻止宣称清理完成，并保留可重试的回收条目；不会把这些失败当作成功清空。永久清理单账号不删除全局检测策略，也不删除其他账号观察。

## 构建、升级与恢复

沿用现有纯 Go 单体服务、Go esbuild API 和受控 `web/vendor` 前端构建。认证动态 JavaScript 仍由 Go 内嵌 Sobek 执行；本功能没有新增 Node、Python、Chromium、外部评分服务或浏览器登录路径。构建及运行步骤见 [README](../../README.md)、[运行配置说明](../../README-Go.md) 和[部署说明](../go-deployment.md)。

升级前建立维护窗口并阻止新任务进入，排空账号任务、上传、模型检测、用量查询、巡检与回收清理。关闭检测服务会拒绝新任务、取消已受理检测，并等待运行与已受理写入退出；超时或取消错误不能当作安全停服完成。确认进程退出后，保存旧二进制、嵌入前端资源摘要和配置，再备份同一时间点的整个数据根。

备份须包含同一时间点的 `account-quality/`、用量缓存、账号与回收站目录、库存、`credentials/`、当前授权及恢复记录。账号凭据、服务密钥和恢复材料均按私有权限保存为明文 JSON。副本同样须限制访问。旧版密文不支持读取、导入、解密或自动转换。

恢复时先停服并保留当前完整副本，再整体恢复一致的元数据、策略、账号文件和所需安全凭据。不要用旧通过缓存搭配新账号文件，也不要为修复模型检测而覆盖升级后取得的一次性授权、刷新结果或新 2FA 密钥。先用合成账号与独立临时目录验证恢复流程；真实数据不用于探针或迁移实验。

升级后只读核对服务健康、实际运行二进制与前端版本、检测设置和账号状态。查看页面或读取状态不需要触发真实模型请求；真实模型可用性和计费结果不能由合成协议测试代替。

## 回退与卸载

回退前须在维护期间核对上传策略、结果绑定和待恢复记录。只替换二进制可能导致原上传限制失效。恢复快照前还须核实快照之后的授权轮换、上传和删除。

回退还要满足[回收站格式与暂停标记的限制](recycle-bin.md#回退限制)。恢复升级前完整备份会舍弃之后的变化，应单独确认影响，不将新旧元数据、授权、凭据和缓存随意混搭。

普通停止或移除程序保留数据。关闭上传前检查也会保留策略和历史。彻底卸载按[本地卸载说明](../local-macos.md)停服、解除自启动并处理完整数据根。另存备份与导出须单独确认。永久清理单个账号不删除全局策略，清除浏览器偏好也不会删除服务端记录。

## 参考来源与验证边界

糖果题及协议参考 [ranxi2001/sub2api](https://github.com/ranxi2001/sub2api/tree/b50754c0facddce08ef13900dfc1302061d1710b) 固定提交 `b50754c0facddce08ef13900dfc1302061d1710b`。糖果题与答案参考其 `pelican_scheduled.go` 和 `candy_answer.go`。本项目独立实现单次文本请求与本地判题，没有引入上游工具桥接、自动修复重试或运行依赖。

**历史核对。** 当时使用 `basketikun/infinite-canvas` 固定提交 `9cd3deacbcc598361807afc16c059a80dd18b6f9`。检查了完整文件树、README、许可证和全部 173 份 `web/src` TS/TSX/JSON 文件，并检索智商、降智、intelligence、benchmark、IQ test、模型检测/测试、评分等术语。在该范围未找到题库、评分算法或阈值实现。

参考项目的 [model-plugin.ts](https://github.com/basketikun/infinite-canvas/blob/9cd3deacbcc598361807afc16c059a80dd18b6f9/web/src/services/api/model-plugin.ts#L850) 提供的是用户 Base URL/API Key 下的通用 Responses 文本调用。[model-select-modal.tsx](https://github.com/basketikun/infinite-canvas/blob/9cd3deacbcc598361807afc16c059a80dd18b6f9/web/src/components/layout/model-select-modal.tsx#L62) 获取模型列表。这些不等于模型能力检测。早期六题使用本项目合成规则，之后改为 sub2api 内置糖果题。

该参考提交的 [LICENSE](https://github.com/basketikun/infinite-canvas/blob/9cd3deacbcc598361807afc16c059a80dd18b6f9/LICENSE) 为 MIT，版权标注 `Copyright (c) 2026 basketikun`；若后续复制实质代码，应保留对应版权和许可通知。当前探针未引入其框架、依赖或运行脚本。

下表列出主要实现和相关合成回归入口。

| 责任 | 代码与测试 |
| --- | --- |
| 单次请求、完整响应、糖果题本地评分 | [internal/modelprobe](../../internal/modelprobe) |
| 配置、队列、冷却、观察缓存、上传策略、回收清理 | [internal/accountquality](../../internal/accountquality) |
| 当前授权/代理绑定、账号租约、工作流与手动上传门禁 | [account_quality.go](../../internal/application/account_quality.go)、[account_quality_test.go](../../internal/application/account_quality_test.go) |
| 控制台接口和版本核对 | [探针入口](../../internal/console/account_quality.go)、[选择与取消规则](../../internal/console/account_quality_request.go)、[手动绘图](../../internal/console/account_quality_manual.go)、[模型目录](../../internal/console/account_quality_models.go) |
| 混合选择和回执验证 | [账号与纯凭证](../../internal/console/account_observation_binding_test.go)、[选择范围](../../internal/console/account_observation_scope_test.go)、[模型目录绑定](../../internal/console/account_quality_models_test.go) |
| 单账号、批量和详情展示、服务端策略表单 | [account-quality.jsx](../../web/src/components/account-quality.jsx) |

合成回归覆盖答案自校验、重复 JSON 字段、SSE 截断和矛盾输出、无重试、取消、凭据脱敏、授权替换、有效传输身份变化、并发清理、工作流借锁、到期缓存不得绕过门禁，以及失败批次不触发 Sub2API 请求。解析器另有模糊测试入口。以下命令用于独立开发环境。

```sh
go test -count=1 ./internal/console -run '^Test(AccountObservation|AccountQualityModelsAPI|FrontendObservation)'
go test ./internal/modelprobe ./internal/accountquality ./internal/application ./internal/sub2api
go test -race ./internal/modelprobe ./internal/accountquality ./internal/application ./internal/sub2api
go vet ./internal/modelprobe ./internal/accountquality ./internal/application ./internal/sub2api
go test ./internal/modelprobe -run '^$' -fuzz '^FuzzParseProbeStream$' -fuzztime=5s -parallel=2
go test ./internal/modelprobe -run '^$' -fuzz '^FuzzProbeAnswerJSON$' -fuzztime=5s -parallel=2
```

这些测试使用合成数据和模拟传输，无法确认真实账号的模型权限、线上结果或费用。构建和交叉编译也不能代替浏览器或平台原生验收。
