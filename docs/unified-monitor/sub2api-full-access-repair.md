# Sub2API 全权模式自动重登修复

## 问题及依据

用户部署为 Sub2API 0.2.32、全权兼容模式，号池设置页却显示“Sub2API 受限接口不能核实账号身份，暂不可用”。此提示并非连接探测结果：原 `pool_monitor_v3.go` 固定返回不支持，`pool_repair.go` 遇到 Sub2API 立即返回，`monitor.go` 把执行策略置空，前端又按目标名称禁用开关。

旧判断将受限 DTO 的缺失字段推广到了所有权限模式，也忽略了专用的原 ID OAuth 更新接口。公开 v0.2.32 代码能证明全权 DTO 提供账号级错误、OAuth 身份和更新时间，并存在 `POST /api/v1/admin/accounts/:id/apply-oauth-credentials`。源码版本、字段及并发边界见[自动重登边界](automatic-repair.md#sub2api)。调研未访问用户在用服务。

## 实施前后

| 环节 | 原实现 | 当前实现 |
| --- | --- | --- |
| 设置页 | 所有 Sub2API 固定不可用 | 使用服务端能力契约；说明逐账号核实条件 |
| 候选发现 | 不查询、不产生候选 | 所选组内读取错误账号，核对具体 401、成员及工作区身份 |
| 策略授权 | 一直关闭 | 连接或策略发布撤销旧许可；父任务派发时绑定已核实的连接代次 |
| 登录 | 没有 v3 Sub2API 修复链 | 复用统一子任务；实际登录前在账号锁内重验原授权、未决交付和远端状态 |
| 回写 | 未接通，历史回传暂停 | 专用 OAuth 接口限定原 ID；发送前后复核，不兜底创建 |
| 结案 | 没有完整的新链 | 确定成功、无新授权的确定登录失败可结案；未知写入或保存继续暂停 |
| 人工处理 | 全批 ID 集合可能错归属 | 单个规范邮箱对应的已更新原 ID 回执才能结清暂停 |

自动登录资格由 CPA 与 Sub2API 共用同一个检查函数。目标适配器分别保留文件更新与账号 ID 更新的协议差异。没有增加后台调度器；任务仍由原统一巡检拥有。Sub2API 派发直接重新读取对应 ID，避免每个候选重复扫描完整错误列表。

实现职责分别落在[目标协议适配器](../../internal/sub2api/repair.go)、[候选发现与派发](../../internal/console/pool_repair_sub2.go)、[应用回写入口](../../internal/application/sub2_auto_repair.go)和[任务授权与结案](../../internal/jobs/sub2_auto_repair.go)。接口数据的完整性由适配器判断，业务策略由统一巡检判断，实际执行所有权由 Jobs 判断，材料的未决交付仍由库存记录。

未改变独立开关、草稿和显式保存语义；未启用用户当前策略，未重启在用实例。旧版监控和旧未决回传不会自动恢复。纯凭证仍不能登录。后续版本在 v3 自动重登清错后增加了[调度开关恢复与核实](automatic-repair.md#sub2api)。

## 独立复核中补充的修复

- 换密钥后的旧任务许可不能继续使用；派发及 worker 绑定同一配置代次。
- 新授权回写开始前持久化暂停栅栏；取消、重启、异常退出及未确认持久化保留原 ID，不重发。
- 同一身份的第二代手动上传也会建立未决栅栏，避免旧代的成功记录掩盖新一代未知结果。明确拒绝恢复旧证据，人工重传权保留；存储格式不变。
- 更新请求遇到 transport 或回调 panic 时释放锁，同时保留未知交付证据。
- 回执和复查若返回明确相反的身份、分组或未脱敏令牌，不计成功。
- 批量人工上传按账号逐项绑定回执，不以其他账号的 ID 或新建回执结清旧目标；已保存授权的取消任务可在执行完全退出后接受严格匹配的人工成功回执。

## 共享文件边界

以下共享文件进行了必要的窄改；没有修改账号列表、分页、筛选、详情、回收站或账号专属前端：

- `cmd/tosub2/job_runner.go`、`pool_account_login.go`：生产登录入口的锁内前置检查。
- `internal/application/upload.go`、`inventory_ownership.go`：自动修复分流和自动上传意图，普通手动调用保留原语义。
- `internal/jobs/automatic_child.go`、`auto_repair.go`、`execution.go`、`relogin_upload.go`、`restore.go`：原 ID 绑定、上传结案、取消和恢复；新增 `sub2_auto_repair.go` 封装特有规则。
- `internal/jobs/totp_list_state_test.go`：仅修正两项测试在终态后等待执行所有权释放的同步条件，保留原断言，未更改账号列表或 TOTP 的运行行为。
- `internal/inventory/legacy_upload.go`：完整身份的未决交付记录，未改文件结构。
- `internal/sub2api/client.go`、`upsert.go`：进程内的逐账号成功更新通知；公开上传结果结构不变。
- `internal/console/server.go`：手动处理修复记录时匹配连接及逐账号回执；`integration_settings.go`：连接保存后撤销旧自动执行许可。
- `web/src/components/shell.jsx`、`hooks/poolMonitor.js`、`lib/poolPipeline.js`：号池能力显示和状态说明；两份 dist 同步生成。
- `README.md`、`README-Go.md`：同步自动重登能力说明，纠正仅按受限模式描述全权兼容部署的问题。

## 验证

本次验证使用临时目录、合成账号、本地 HTTP 服务与隔离 Chrome 配置。不能以此前架构审视的测试快照代替本次验证。

新增和扩充的回归覆盖以下边界：

- 完整及缺失字段响应、空分组、跨组、明确账号级 401、身份与版本变化、脱敏令牌、原 ID 更新、回执矛盾和发送结果未知。
- 登录前持有账号锁时复查旧授权、库存归属及第二代未决交付；自动派发幂等、独立开关、连接换密钥。
- worker 快照绑定、取消前后、保存失败、重启，以及严格人工回执结案；其他账号或新建账号的回执不得清除原账号暂停。
- 设置页的草稿、保存、刷新和 Sub2API/CPA 策略隔离。三个 Chrome 套件共 11 个宽度/主题场景已通过，其中统一监控覆盖 1440、390 和 320 像素宽度。首次统一监控测试因旧断言仍要求 Sub2API 开关关闭而失败；同步契约断言后该套件重新通过。

完整竞态检查曾触发 `TestTOTPListSetupOwnershipDoesNotChangeExistingJournalGate/setup-totp` 的断言失败，没有出现数据竞争报告。独立复核确认：公共任务先发布终态，再完成上下文清理并释放执行所有权；原测试只等待 `StatusImported`，随后过早断言没有执行者。现在仅该文件的两项相关测试同时等待终态与执行所有权释放，不修改生产收尾流程或全局测试 helper。两项测试各重复 20 次的竞态复验已通过。

`GOMAXPROCS=2 GOFLAGS=-p=1 ./scripts/verify.sh` 在普通全量测试阶段退出 1：33 个包通过，控制台包唯一失败为 `TestFrontendIndicatorsUseReadableFlatHierarchy`。该测试在 `internal/console/frontend_indicator_contract_test.go:42` 要求 `.operation-summary` 的 `align-content: start`，而 `web/src/styles.css:542` 是 `center`。这是本次未改动的账号界面样式，不覆盖其他会话的设计，也不修改断言以掩盖差异。脚本因此未执行后续步骤，已单独补跑；完整竞态命令仅排除这项样式测试。

本轮最终记录见[验证结果与构建摘要](evidence/sub2api-full-access-repair/validation.json)。环境为 macOS arm64、Go 1.27.4，Go 命令使用 `GOMAXPROCS=2 GOFLAGS=-p=1`。主要高负载检查串行执行。

| 检查 | 结果 |
| --- | --- |
| `./scripts/verify.sh` 中的普通全量测试 | 退出 1，仅上述账号样式契约失败；其余 33 个包通过 |
| `go test -count=1 -race ./... -skip '^TestFrontendIndicatorsUseReadableFlatHierarchy$'` | 首次退出 1，仅上述 TOTP 测试等待断言失败；其余 33 个包通过，未报告数据竞争 |
| 两项 TOTP 列表测试的 `-count=20 -race` 复验 | 通过；仅修正局部测试等待条件，未重跑整条全量竞态命令 |
| 三个 Chrome 套件 | 合并首次通过项与修正后复验，共 11 个宽度/主题场景通过 |
| `go vet ./...` | 通过 |
| `TOSUB2_LEGACY_RUNTIME_TEST=1 go test -count=1 -race ./internal/jshost ./internal/legacyruntime ./cmd/tosub2` | 通过 |
| `engine-probe` 嵌套模块的 `go test -count=1 ./...` 与 `go vet ./...` | 使用同一 Go 工具链，两条命令通过 |
| `make build`、随后 `go run ./cmd/build-web -check` | 通过；已生成 `bin/tosub2`，两份前端产物一致 |
| `gofmt -l`、`git diff --check` | 通过 |

验证期间记录的 1,666 个代码、测试及生成输入中，最终仅两项测试文件相对初始快照改变：统一监控浏览器的旧开关断言，以及 TOTP 列表测试的退出等待。不能将这一限定输入清单视为全仓所有文件的快照。构建产物摘要和本地原始日志位置保存在验证记录中。

没有将 `verify.sh` 标记为整体通过；账号样式契约差异仍未解决。未进行性能或内存基准测试，不宣称速度或资源使用改善。

## 已知边界

Sub2API 0.2.32 的原 ID 更新没有授权版本的原子比较条件。本机锁及发送前后核验不能阻止独立远端管理员在最后一次 GET 与 POST 之间修改账号。其清错和 token 缓存失效还有目标内部的尽力而为步骤；当前代码可复核账号状态，但不能由此证明所有缓存已失效。

未实际登录或修复用户的错误账号。其他 Sub2API 版本、缺失身份字段的账号、原生 Windows/Linux 运行行为与真实服务仍需独立验收。
