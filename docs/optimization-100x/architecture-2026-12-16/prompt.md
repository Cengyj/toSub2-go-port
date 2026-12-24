# toSub2 Go 架构优化执行提示词

你是本项目的 Go 架构师、React 工程师和可靠性负责人。请在当前工作树内完成一轮**有行为证据、有实测收益、可以逐步回退的架构改造**。用户应能用原来的入口和旧数据完成同样的操作，得到相同或更好的结果。以百倍为性能挑战，优先守住数据完整、结果可信、故障可恢复和交互时效。请交付实际代码、测试、测量记录与回退说明。分析结束后直接实施第一项安全改动，持续推进独立可做的工作。

## 一、在动代码之前锁定事实

1. 读取适用的 `AGENTS.md`、`README.md`、`README-Go.md`、`go.mod`、`scripts/verify.sh`、`.github/workflows/go.yml` 和相关功能台账。执行 `git status --short --branch -uall`、`git diff --stat`、`git diff --cached --stat`、`go list -json ./...`。核对未跟踪源码和两份前端产物。以实际工作树建立可复现的起点，保存受影响文件的原始副本与哈希。不得清空、覆盖、暂存、提交或推送用户改动。回退只撤本轮自己的变化。
2. 阅读 `docs/optimization-100x/round-2026-12-15/` 下的 `delivery.md`、`engineering.md`、`fallback.md`、`validation.md`，再看 `docs/optimization-100x/architecture-2026-12-16/` 下的[本轮诊断](review.md)与[复现实验](probes.md)。核实当前代码是否已变化。历史首页已有分组校验和有界索引，紧凑账号已有共享展示投影与可选 `loginMode` 校验，元数据已有编码缓存和恢复保护。保留这些已验证的成果，避免按旧方案重复开发。
3. 只使用临时数据目录、合成样本、内存替身、回环 HTTP 和独立浏览器配置。禁止接触真实账号、密钥库、用户运行目录、在线实例或外部业务服务。保持认证、权限、隐私、外部请求频率和副作用边界，不改造认证自动化、会话获取或凭证分发能力。不得执行真实迁移、发布或远端写入。
4. 先交付一张简表，列出用户动作、调用链、权威数据、状态所有者、失败语义、现有测试和待补证据。标明实测、源码推断和假设。先在旧实现上跑出反例或基线，再改实现。确定性的数据错误和恢复缺陷优先处理。

## 二、验收口径先锁定，禁止中途更换分母

| 验收项 | 目标与约束 |
| --- | --- |
| 历史首页累计百倍 | 固定 `BenchmarkLocalRunHistoryPage/rows-10000`。10,000 份已完成本地日志，`sub2api`，无编号，首页 15 条，预热一次。上轮锁定 P95 为 173.908375 ms，目标 **≤ 1.73908375 ms**。分配 91,055,286 B/op，目标 **≤ 910,552.86 B/op**。上轮交付 5.178875 ms、488,997 B/op，分别为 33.58×、186.21×。保住已取得的分配收益。 |
| 本轮实际增益 | 用当前工作树、同一夹具和同一时段做 A/B，单列新旧值及本轮倍率。不同机器或协议下把历史值列作参考。重点争取把单目标超限、双目标合并、子编号和未命中各自的 P95 降到本轮同场景的 1/100，逐项判定。不可把历史累计收益再次计入本轮。 |
| 完整应用的后台开销 | 1,000 个合成账号，首次同步后保持库存页可见 10 秒。复测所有维持账号状态的响应正文总量，争取降至同期基线的 1/100。本次观测为 6,888,596 B，对应上限 68,885 B。新摘要、推送或替代请求全部入账。另测初次加载、切回账号页和状态变化可见时间，不能把开销移出窗口。 |
| 可靠性与体验 | 每个受影响场景记录通过数、失败数与样本数。数据丢失、越权、泄露、重复副作用、假成功、静默陈旧、无法恢复和新增竞态均阻止交付。其他关键路径的 P95、内存、写放大或 CPU 重复恶化超过 5% 时扩样复查，确认后修正或撤回。基线为零时报绝对数。 |
| 架构与质量 | 用依赖变化、规则唯一来源、资源归属和真实变更的影响面举证。验证修改历史排序无需改 HTTP 或 React，修改展示文案无需改持久化，处理一次提交失败无需猜测全局上次错误。禁止把文件数、行数或主观评分折算成百倍。 |

主场景和准备宣称达标的路径，至少 5 轮 × 40 次，预热与冷启动分开。新旧版分轮交替，固定硬件、文件系统、工具链、编译选项、样本分布、随机种子与并发。沿用对应基准的分位数算法，报告各轮 P95 的中位数、范围和原始样本量。临界结果扩大至独立长轮。延迟、字节、分配用旧值除以新值，吞吐用新值除以旧值。不得混用不同目标、页面、命中类型、响应形状或计时层级。单项达标只按该项报告。 服务方法、回环 HTTP、真实浏览器分别计时。同步报告 P50、P95、B/op、allocs/op、实际文件访问、响应字节、CPU、峰值和 GC 后保留堆。明确列出冷启动、重建、写后首次读取和多读一写的代价。

## 三、目标架构与职责边界

保留单实例、模块化单体、Go 单程序交付、现有 CLI 与平台入口、Sobek 隔离边界、Go esbuild 和 `web/vendor`。沿真实用例逐步收窄依赖，先在现有包中实现，只有独立行为和明确依赖方向确实需要时才拆包。优先使用已有类型、纯函数和由调用方定义的小接口。新增常驻服务、数据库、队列、通用框架或 npm 链路必须有可复现的必要性证据及退出方案。

| 边界 | 唯一职责与可验证约束 |
| --- | --- |
| `cmd/tosub2/main.go`、`console.NewServer`、`lifecycle.go` | 装配、实例租约、恢复、启动、关停。逐步收拢组件创建与资源释放的对应关系，构造失败不启动后台任务。 |
| `internal/console` | 维持路由、权限、参数校验、取消、响应和错误映射。按用例依赖窄读写契约。处理器不维护第二套排序、持久化结论或业务状态机。 |
| `internal/application` 与已有业务包 | 跨组件流程放在确有协调职责的用例中。`replenish` 管历史语义，`inventory` 管库存记录，`jobs` 管状态与提交顺序。业务包不反向依赖控制台。无需所有路径都绕经统一服务。 |
| `internal/store`、`privatefile` 与查询索引 | 存储层负责文件验证、替换、同步和失败阶段。原始日志与已提交文档可独立重建读模型。读模型可丢弃、受预算限制，不保留可变响应、私密正文或文件句柄。 |
| `web/src/app.jsx`、页面与 hooks | App 管导航、跨页状态和草稿保护。页面按需订阅数据。读取有作用域与代次，命令有独立的受理和核对过程，写操作绝不交给轮询器重试。 |

每次只迁移一个可验证的调用链。先补特征测试，再以兼容入口接入新实现，对合成数据做差分，验证后清理失去用途的重复逻辑。仅允许对无副作用的计算做双算。含发现、提交或其他写入的路径不得双执行。用 `go list` 或现有架构测试守住实际依赖边界，避免只换目录、加转发层或把大对象复制成多个接口。

**代码审查要求。** 新增类型和接口要能指出真实调用方。状态转换列出前置条件、成功结果与失败后的恢复方式。只在协议边界做必要的动态解析，复用同一份展示与校验规则。给非显然的锁顺序、缓存失效和持久化先后写明原因。每次改动都要能独立测试、解释收益并单独撤回。

## 四、按下列顺序推进

### 1. 重构运行历史查询，先解决越过上限后的重复工作

追踪 `components/inventory/runs.jsx → hooks/inventory.js → console.inventoryAPI → replenish.RunsContext`。手动打开运行记录默认查两个目标，固定基准只查一个。两者分别验收。保持 `Runs` 兼容入口与 `scanRuns` 权威退路。先把范围校验、文件观察、变化组重读、全局排序切页、正文及实时证据补全分开测试。

- 复现单目标 16,384 → 16,385 条的 P95 从约 12.84 升至 371.16 ms。核对 `run_index.go`、`run_groups.go`、`run_order.go` 的三种查询范围、128 组摘要、`uint16` 排名和索引上限。测试 16,383、16,384、16,385、32,768 和更大规模，覆盖单侧集中、两侧均分、一侧为空和明显偏斜。
- 优先比较两种方案。其一，目标各自维护有界、不可变的排序信息，在一次受控读取内合成全局顺序，只加载最终页需要的正文及必要校验。其二，单目标超限时按固定总字节预算复用可验证的分组摘要，无法复用的部分重新读取。测首次构建、变更、保留堆、临时峰值、写入和关闭代价。禁止仅调大常量、截断记录或为每个筛选条件各建一份缓存。保留 `TestRunHistoryBoundedIndex` 的资源约束，如需调整内部表示，先建立同等或更严格的上界和等价性测试。
- **禁止直接拼接两个目标的第一页。** 临时实验在唯一时间戳下快约 24×，但在既有 56 条同时间夹具中，首页 15 个位置有 14 个变化，且 1 条原首页记录被挤出。用 `fullHistory` 逐页逐字段比对。保留目标顺序、含后缀文件名字典序输入和旧时间比较器的并列行为。无法证明等价时回退原排序，不能自行增加第二排序键。
- 保持读者固定顺序准入、等待可取消、目录前后核对、逐文件版本验证、有限重试及保守重读。避免在已持有读取许可时递归调用公开查询。并发替换时不发布撕裂结果，关闭后不再发布缓存。覆盖页外损坏、同名同尺寸原地改写并恢复时间、修复、增删、跨进程、索引损坏及无可靠版本的平台。目录时间、通知和 TTL 单独均不能证明新鲜度。
- 主编号在**每个目标内**优先直达。子编号只认 `Claims` 和 `Results` 的归属，`ReceiptChecks` 仅提及不算。为子编号和未命中单独评估有界候选摘要，证明不会漏报、不会遮蔽应返回的损坏错误，候选再用原文核实。保留多条归属、未命中空数组和直达性能。
- 继续动态区分 `started`、中断、完成及后续核对证据，`last.json` 仅作提示。检查 `Status` 中长读取的上下文传播，可保留包装入口。页面取消只停止可中止的读，已受理写入继续必要收尾。

### 2. 将全局状态与当前页详情分开，保留本地发现

沿 `app.jsx → useAccountPolling → sendAccountPage → PublicAccountsFiltered` 和 `console/discovery.go → jobs.SyncOutputs` 核对所有消费者。当前约 900 ms 的账号轮询还维持导航总数、连接状态和本地输出发现。列表 GET 可能经维护准入后写入新发现的元数据，不能直接关闭轮询或重复触发发现。

- 比较向后兼容的轻量摘要与基于可靠版本的条件读取。全局状态保留总数、连接、错误恢复和原发现时效。页面详情只在有消费者时读取。保留发现的限频、准入和排空。旧服务不支持新能力时自动回到现行方式。无法证明版本覆盖全部变化时保留完整读取。
- 切回账号页立即核实最新快照。维持默认与 `selection=compact`、GET 与只读 POST、规范化邮箱去重、全局统计、队列、跨页选择、明确的零值和可选字段。快照完整验证后一次发布，历史能力字段不能充当执行许可。离线、隐藏、重连、切页再返回、晚到响应、草稿及回收站变化都要测。
- 复用 `polling.js` 的单次在途、合并刷新、超时和清理。区分连接异常、当前页失败和提交未确认。用完整 App 测库存、设置、监控、回收站停留及返回账号页的请求、字节和交互时间。用独立真实时钟测性能，虚拟时间只验证行为与计数。

### 3. 让提交结果归属本次写入，降低读写耦合

检查 `jobs/metadata.go`、`metadata_projection.go`、`metadata_encoding.go`、`store/json_update.go` 与回收站路径。当前在管理器锁内同步编码并提交整个 v2 文档。按调用者分类梳理 `persistLocked()` 和 `lastPersistError`，先从 `jobs/trash.go` 中移入回收站的最后一次提交入手，让调用方直接获得这次提交的结果。写前失败应恢复原有记录和暂停标志，已替换但同步未确认时保留新状态并返回待核实，不能启动后续清理。保留供诊断和关闭使用的历史错误，禁止下次成功遮蔽上次失败。

- 先保留同步提交，分测投影、编码、文件同步、目录同步和 20 位读者的锁等待。若锁等待仍是主因，再比较只读不可变快照或有序提交方案。写清哪一刻可见、谁回滚、失败归谁、怎样拒绝过期提交，以及退出如何排空。禁止简单解锁后异步写或提前确认。
- 保留任务和回收站同一文档、256 MiB 对称上限、旧格式恢复、源文件变更复核与恢复失败禁写。区分替换前失败、替换后持久性未确认、确认成功以及成功后展示失败。保留 `store` 和 `privatefile` 两套错误链与 `errors.Is`。逐项检查 API、内存、文件、重启读回和副作用次数。
- 对 `inventory.Repository.List → scanRecords` 保留排除已删除项后的计数、筛选与排序、详情和列表隔离。无可靠文件版本时单列保守重读成本，禁止恢复已证明会漏报损坏的旧缓存。

### 4. 验证生命周期和整体体验

对照 `runConsole`、`Server.CloseContext`、`Manager.Shutdown` 和 `maintenance.Coordinator`。保持先恢复再启动，维护时阻止新工作、允许规定的收尾、排空后才持有独占租约。各组件共享退出截止时间，按依赖顺序释放，汇总全部失败。用可控屏障和故障注入覆盖取消、短写、磁盘满、替换及同步失败、恢复冲突、重复关闭和慢组件。对新增缓存或后台任务，至少做 5 次预热、持续读写、关闭和释放循环，比较各阶段的 goroutine、文件描述符、定时器、缓存和锁。

保留账号、回收站、配置、监控、库存、策略和运行记录的入口、默认值、旧数据和交互。用 320、390、1280、1440 像素视口验证窄屏与桌面、明暗主题、键盘焦点、滚动、展开、筛选、离线与重连。重复点击、请求已受理后丢响应和重启核对不得重复产生副作用。日志与指标仅含脱敏阶段、有限错误类别和必要关联信息。

## 五、验证与交付

从仓库根目录运行。先核对测试名和工具版本，按实际修改补充差分、故障注入、长稳与浏览器用例。竞态、剖析与计时分开执行。检查每项实际运行数量，区分未匹配、跳过、失败和通过。

```sh
go version
go env GOOS GOARCH CGO_ENABLED
go run ./cmd/build-web -check
go test -race -count=1 -timeout=10m -run '^Test(RunHistory|RunCommit|ReadWithInfo|PublicInventoryList|Metadata(Block|Commit|Projection|Log)|RestoreV2|RestoreFailureSurvives|RestoreUncertainty|RestoreChecksEvery|Trash(DurabilityUncertain|RestoreAndPurgeReject|PurgeFinalCommit)|JSONUpdate|AtomicTemporaryFile|Shutdown|Maintenance|OfflineMaintenance|PublicAccounts|AccountSnapshots|AccountSelectionCompact|Frontend(AccountRowLocal|AccountPolling|Polling|Maintenance)|ConsoleClose)' ./internal/replenish ./internal/jobs ./internal/console ./internal/store ./internal/inventory ./internal/maintenance
go test -run '^$' -bench '^BenchmarkLocalRunHistoryPage$/^rows-10000$' -benchmem -benchtime=40x -count=5 ./internal/replenish
go test -run '^$' -bench '^BenchmarkRunHistoryPaths$/^rows-10000$/^(direct|child|miss|deep)$' -benchmem -benchtime=40x -count=5 ./internal/replenish
go test -run '^$' -bench '^BenchmarkLocalRunHistoryHTTP$/^rows-10000$' -benchmem -benchtime=40x -count=5 ./internal/console
go test -run '^$' -bench '^Benchmark(ScaleMetadataCommit|MetadataCommitLockWait)$/^accounts-1000$/^(logs|readers)-20$' -benchmem -benchtime=40x -count=5 ./internal/jobs
go test -list '^TestFrontend.*InBrowser$' ./internal/console
```

若改前端，先保护已有产物，再用 `make frontend` 更新 `web/dist` 与 `cmd/tosub2/web/dist`，复查 `go run ./cmd/build-web -check`。禁止手改生成文件。用可用 Chrome 的实际路径执行下列示例。补齐 [复现实验](probes.md) 中的容量边界、同时间反例和完整应用场景。

```sh
browser='/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'
go test -count=1 -v -timeout=20m -run '^TestFrontend(CompactAccountPolling|Inventory|ProtectedSettings|JobLogProgress)InBrowser$' ./internal/console -args -upload-browser "$browser"
go test -count=5 -v -timeout=10m -run '^TestFrontendLocalReadTimingInBrowser$' ./internal/console -args -upload-browser "$browser"
git diff --check
git diff --cached --check
./scripts/verify.sh
```

检查新文件、最低 Go 版本兼容性、无 cgo 构建及受影响平台。脚本未自动开启浏览器专项。交叉编译和强制回退实验不能代替原生验收。每次改造给出可独立回退的说明，涉及格式变化时先在合成副本验证中断、重启和旧版读取。失败的方案保留最小反例，撤回自己的失败改动，继续验证下一种有依据的方案。

最后用中文交付四项内容。

1. 用户可感知的变化与行为对照，列出保留、改善、未验证的部分。
2. 改造前后依赖与状态归属图，附关键文件、简化的规则和一项真实变更影响面。
3. 同口径实测表，逐行给出规模、样本、前后值、范围、倍率、达标与否、冷启动及资源代价。明确区分历史累计值、本轮净提升和探索原型。
4. 测试结果、原始证据、失败反例、回退步骤、未覆盖平台及残留风险。任何百倍目标未达到都直写“未达标”，给出实际差距、瓶颈与下一项实验。不得用局部收益宣称整个系统提高百倍。
