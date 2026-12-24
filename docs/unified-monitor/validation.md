# 功能验收与复测

本页保留 2026-12-22 双模式统一入口及历史入口整合阶段的实际验证。无模式 v3 已完成实现、验证并部署至本地 4399；新结果为 38 包、10,661 个叶测试通过、76 项条件跳过，71 个真实 Chrome 场景全部通过。准确覆盖、失败修复和跳过条件见[新阶段汇总](evidence/pipeline-v3/testing-summary.json)及[主文档](README.md#本阶段验证状态)，部署事实见[部署完成记录](evidence/deployment/pipeline-v3-completion.json)，新旧日志范围见[证据索引](evidence/README.md)。以下计数和历史阶段部署事实保持原样，不与 v3 相加。

全部业务验证使用临时数据根、合成凭证、模拟 Sub2API/CPA、内存保护密钥和回环 HTTP。浏览器使用临时 Chrome profile，实际运行生产 React；核心端到端还经过生产 Go API、持久化及调度器。未调用真实账号或生产服务。

## 最终结果

下表的全仓测试对应统一策略主体整合；之后删除重复历史入口的前端调整，另行执行下文的定向回归及容器验证。

| 检查 | 结果 |
| --- | --- |
| 全仓普通测试 `go test ./...` | 35 个包通过，10,715 条测试及子测试通过，0 失败 |
| 全仓竞态检测 `go test -race ./...` | 35 个包通过，10,715 条测试及子测试通过，0 失败，无竞态报告 |
| 最终队列、锁与权威读取补充复测 | 267 + 121 + 129 条测试及子测试通过（集合有重叠，不与全仓数量相加），无竞态报告 |
| 真实 Chrome + `-race` | 15 组、82 条测试及子测试最终通过，无跳过 |
| 前端构建与两份发布资源一致性 | 通过 |
| 全仓 `go vet` 和 Go 可执行程序构建 | 通过 |

全仓默认命令各有 72 条按项目原约定跳过的可选/环境依赖场景，包含未传 Chrome 参数的真实浏览器测试；本次相关真实浏览器另行完整启用。没有把默认跳过当作浏览器通过。专项浏览器初轮发现设置页旧测试仍期待“读取并核实”丢弃草稿，改为先确认草稿保留、再明确放弃，五个视口复测均通过；历史失败日志也保留。

全仓运行之后最后补强了准入锁边界、拒绝结果不可转成执行许可、旧实例在同伴迁移后的权威校验，以及故障提示文案；对受影响的 jobs/console/replenish 和 CLI 迁移路径再次执行上述专项竞态测试。随后重新构建和核对发布资源。

[普通测试结果](evidence/validation/final-test-summary.json) · [竞态结果](evidence/validation/final-race-summary.json) · [浏览器逐条结果](evidence/validation/browser-summary.tsv) · [最后权威读取复测](evidence/validation/final-authority-race-summary.json)。同目录保存 gzip 原始 JSON 日志、命令和构建结果。

## 验收矩阵

| 需求/反例 | 验证依据 |
| --- | --- |
| 账号/Sub2API、账号/CPA、凭证/Sub2API、凭证/CPA | `TestUnifiedPoolFourCombinationsRetainIndependentPoliciesAndRestart`；真实 `TestFrontendUnifiedMonitorInBrowser` |
| 浏览只改草稿，切回恢复三份规则 | 新入口真实浏览器，四组合与两目标字段各自保留，浏览业务写请求为零 |
| 单次原子应用、重复点击 | 每次保存只有一个统一 POST，重复点击不产生第二次提交；旧 PUT 计数为零 |
| 所选模式不强开独立功能 | 四组合后端逐字段核对 enabled、数量/额度/提前补充、refresh、cleanup、上传前复核等规则；全关闭时仍保持关闭 |
| 自动任务互斥、在途和人工等待 | 自动检查及 worker 持共享租约，凭证自动轮次持独占租约；`TestPoolMonitorUnifiedReviewWaitingWorkerKeepsItsLease` 检查等待人工的任务与文件不变 |
| 排队任务、保存失败与同模式保存 | `TestUnifiedPoolPublication…` 和 jobs `TestAutomaticPublication…`，暂时暂停不永久跳过；真切模式后按最终条件跳过 |
| 手动执行与切换 | `TestUnifiedPoolManualExecutionIsNotCanceledByModeChanges`；真实 Chrome 上传前复核中保存返回 409，浏览不取消，返回原目标仍能显式取消和核对原编号 |
| 并发 CAS、另一实例、跨进程锁 | 原 pool 并发/进程锁测试与 `TestPoolMonitorUnifiedReviewStaleInstanceCannotOverwriteOrRun` |
| 发布窗口的一致读取 | `TestPoolMonitorUnifiedReviewUnrelatedSaveKeepsInventoryReadsConsistent` 在 rename 后阻塞发布，核实不会假报损坏或死锁 |
| 明确保存失败、响应丢失、不确定持久化 | 注入写入失败、不确定提交、错误读回；原设置保留或暂停，新前端明确双读回核实，不自动重试 |
| 历史配置迁移 | v1 与凭证 schema 1–7 原验证保留；首次统一保存不改旧文件，损坏旧文件阻止覆盖；v2 后旧文件不再生效 |
| 残缺/null/别名/截断配置 | 独立 review 的字段矩阵、请求遗漏开关、`mode:null`、嵌套字段别名及整体损坏；不能回退旧启用策略 |
| 服务重启及未决回执 | 四组合重启恢复；`TestUnifiedPoolPendingReceiptSurvivesSwitchesAndRestartWithoutReplay` 用真实模拟发送产生 pending，切换及重启后 journal 字节不变、库存状态保留、远端发送仍只有一次 |
| 库存、导入、下载、手动上传与历史 | production inventory protocol 端到端；统一配置损坏时独立读取/材料/回执仍可用；原库存全包回归 |
| 视口及相邻导航 | 统一入口 1440/390/320；原库存多视口和账号/服务配置导航，迟到响应、焦点、草稿确认、首次进入恢复已保存模式 |

相关实际测试位于 `internal/console/pool_monitor_unified_test.go`、`pool_monitor_unified_review_test.go`、`internal/jobs/automatic_admission_test.go`、`internal/replenish/unified_control_test.go`、`cmd/tosub2/inventory_lifecycle_test.go`，浏览器入口为 `frontend_unified_monitor_browser_test.go` 及原库存协议测试。

保留的少量旧组件浏览器场景使用 **测试专用导航壳** `web/test/legacy-inventory-page.jsx`，继续验证现有 InventoryPolicy/Warehouse/Runs 的成熟操作与失败恢复分支。这不代表生产中保留旧策略入口。新统一 App、生产协议、迁移后相关小场景均使用真实新入口，无导航替换；报告分别说明，避免把组件兼容测试冒充最终入口验收。

## 删除重复历史入口后的补测

凭证管理已移除“运行记录”页签，历史统一至号池监控的“巡检记录”。2026-12-22 的本轮真实 Chrome 加竞态检测最终通过 10 个顶层测试、59 个叶场景，含父套件共 75 条通过结果，无跳过、无竞态报告。相关前端非浏览器竞态测试也通过，耗时 9.492 秒。前端重建、发布资源一致性检查及 Linux/arm64 程序构建通过。

补测覆盖库存页无重复页签、库存跳统一历史、手动上传按原目标及操作编号跳转、所有操作类型与逐项详情、当前及全部目标查询、跨目标精确编号搜索、分页、模式/目标切换清除旧编号、草稿保留及浏览零配置写入。深链进入时键盘焦点落在巡检记录页签。

首轮发现 Overview 和协议 workflow 两处测试仍断言已移除的旧“记录目标”控件；更新为“记录范围”并加入全部目标查询后，分别补测通过，耗时 4.502 秒和 6.322 秒。保留首轮失败与复测原始日志，没有将初轮失败隐藏或算作一次全绿执行。

[最终逐条汇总](evidence/validation/history-summary.tsv) · [统计和复测来源](evidence/validation/history-summary.json)。同目录保留 `history-*.jsonl.gz`、执行脚本和单元测试日志。

4399 本地容器更新后，实际浏览器确认库存页仅保留库存功能，历史链接进入“号池监控 → 凭证管理 → 巡检记录”，原 Sub2API 的 10,286 条历史可正常分页展示。接口核对 CPA 1,766 条与 Sub2API 10,286 条历史均与升级前相同，总计 12,052 条；7 个账号保留。正式策略与密钥逐字节核对不变，维护状态恢复为更新前的关闭状态。详见[部署记录](deployment.md)。

## 执行命令

```sh
GOMAXPROCS=2 go test -json -p 2 ./...
GOMAXPROCS=2 go test -race -json -p 2 ./...
GOMAXPROCS=2 ./scripts/build-frontend.sh
GOMAXPROCS=2 go run ./cmd/build-web -check
GOMAXPROCS=2 go test -p 2 -race -count=1 -timeout=20m -json \
  -run '^TestFrontend(Inventory.*InBrowser|Monitor.*InBrowser|UnifiedMonitor.*InBrowser|ProtectedSettingsInBrowser|AccountCommandsInBrowser)$' \
  ./internal/console -args -upload-browser '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'
```

普通全仓测试中的可选真实浏览器场景在未指定 Chrome 时按原约定跳过，因此单独执行最后一条命令。性能采样另行串行、与测试负载隔离，详见[性能报告](performance.md)。

## 实施中发现并修复的问题

- 保存临时关闭策略误伤已排队任务：短期受理暂停及可取消的争用重检，成功取得租约后才可执行。
- 先拒绝再重启用策略的交错被误当准入成功：拒绝结果始终为非授权；连接重新应用时，模式、策略和 gate 也在同一锁区间内判断。
- 手动 execute 在上传前复核期间被目标版本改变打断：凭证保存取得两目标现有运行锁，忙时无写入返回。
- 统一文件整体损坏时复活旧启用规则：只有确认合法的 v1 才允许历史读取，未知权威停止。
- 仍持旧 v1 的实例在另一实例迁移后重用旧手动策略：回退历史配置前也校验完整权威文件，陈旧实例拒绝读取而不启用旧规则。
- `mode:null` 被误当省略，遗漏开关静默清零及嵌套别名歧义：显式完整校验并测试反例。
- 首次从其他页面进入监控时默认草稿覆盖服务器模式：首次读回之前保持选择未初始化。
- 重复读取或跨模式放弃草稿解除账号冲突：独立保留账号冲突，仅明确丢弃该草稿后恢复。
- 浏览另一个目标后遗失原执行取消控制器：按原目标在页面内存保留，恢复原目标仍能显式取消，浏览本身不取消。

## 验证边界和剩余风险

- 真实目标的权限、网络、账号资格及远端行为由各服务决定；本次使用模拟协议与隔离数据，不宣称实测真实账号。
- 多进程互斥依赖同主机、同用户锁目录和同数据根的锁语义。旧程序、多主机独立锁域及外部直接改文件不属于受控提交者；升级须停止全部旧实例。
- 另一实例保存后，当前实例检测到陈旧权威会暂停，需核对并重启；没有引入跨进程热重载。故障时保留完整配置、材料和回执，不能删文件解锁。
- 运行中保存采用明确冲突语义，需要任务完成后再次显式应用；不会自动排队一次未来切换。
- CPA 账号最近一次统计仍是原有内存数据，重启后可能暂无统计；完整凭证运行历史继续落盘。
- 浏览器瞬时堆、单机微基准和模拟目标不能代表生产容量。只在暂停调度分支实测达到 100 倍；其他路径数据及无收益项完整列出。
