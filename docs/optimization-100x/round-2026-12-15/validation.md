# 验证范围与失败追踪

按 Go 的顶层测试结果计数。每个独立子测试另记，不与顶层相加。相同测试在普通、竞态、重复、不同工具链或配置下会多次出现，各组分列。[tests.json](evidence/tests.json) 保留包、组统计、跳过与失败明细，[逐项结果](evidence/test-events.tsv)含各次顶层用例名、通过或跳过及耗时，不保留业务响应、账号、文件正文或浏览器资料。下表中的跳过属于该次运行，其他组单独启用不会改写原计数。

| 运行组 | 顶层通过 | 跳过 | 测试失败 | 子项通过 / 跳过 / 失败 | 包失败 | 事件跨度 s |
|---|---:|---:|---:|---|---:|---:|
| 开工历史前缀 | 6 | 0 | 0 | 13 / 0 / 0 | 0 | 1.080 |
| 开工任务前缀 | 12 | 0 | 0 | 12 / 0 / 0 | 0 | 0.891 |
| 开工控制台前缀 | 30 | 0 | 0 | 40 / 0 / 0 | 0 | 1.486 |
| 开工存储、私有文件与维护 | 32 | 0 | 0 | 8 / 0 / 0 | 0 | 1.012 |
| 交付历史前缀 | 6 | 0 | 0 | 13 / 0 / 0 | 0 | 1.035 |
| 交付任务前缀 | 14 | 0 | 0 | 12 / 0 / 0 | 0 | 1.120 |
| 交付控制台前缀 | 31 | 0 | 0 | 40 / 0 / 0 | 0 | 1.356 |
| 交付存储、私有文件与维护 | 34 | 0 | 0 | 16 / 0 / 0 | 0 | 1.074 |
| 三次定向竞态，种子 20261215 | 348 | 0 | 0 | 315 / 0 / 0 | 0 | 44.718 |
| 指定 Chrome 竞态 | 8 | 0 | 0 | 42 / 0 / 0 | 0 | 187.231 |
| 补充 Chrome 竞态 | 4 | 0 | 0 | 23 / 0 / 0 | 0 | 25.972 |
| 账号展示 Chrome 竞态 | 2 | 0 | 0 | 4 / 0 / 0 | 0 | 9.178 |
| 合成公开日志页生成 | 4 | 0 | 0 | 54 / 0 / 0 | 0 | 78.332 |
| 公开日志组件复制 | 1 | 0 | 0 | 0 / 0 / 0 | 0 | 9.913 |
| 日志复制 Chrome 竞态 | 2 | 0 | 0 | 7 / 0 / 0 | 0 | 5.380 |
| Go 1.26.10 全仓 | 2,933 | 41 | 0 | 6431 / 17 / 0 | 0 | 371.050 |
| Go 1.27.4 全仓 | 2,933 | 41 | 0 | 6431 / 17 / 0 | 0 | 351.635 |
| Go 1.27.4 全仓竞态 | 2,933 | 41 | 0 | 6431 / 17 / 0 | 0 | 366.947 |
| 纯 Go 运行时专项竞态 | 325 | 7 | 0 | 633 / 0 / 0 | 0 | 188.881 |
| 长监控与慢响应竞态 | 3 | 0 | 0 | 2 / 0 / 0 | 0 | 366.620 |
| 嵌套引擎模块 | 0 | 0 | 0 | 0 / 0 / 0 | 1 | 0.000 |

四组定向入口开工 80 项、交付 85 项全部通过。用户指定的 14 个测试前缀在两版均有实际通过项，未匹配 0。指定浏览器 8 个入口及另外 8 个入口均实际运行，未匹配、跳过和失败均为 0。定向竞态验证覆盖 116 个不同顶层用例，每项运行 3 次。账号与元数据的两条指定基准命令分别得到 40 和 6 行非空基准输出，两版均无跳过。事件跨度来自 Go JSON 的首尾时刻，不含发出首个事件之前的编译时间。嵌套模块在测试发现前失败，所以其顶层通过数、失败数都是零。

主仓普通组中，有 15 个浏览器入口整项跳过。独立 Chrome 验收覆盖实际发现的全部 16 个入口，共 76 个子项。新增的两组还核对了账号行交互和合成日志显示。通过临时夹具生成 60 页已脱敏的本地响应，先用组件校验复制内容，再由 Chrome 对照。复制通过测试替身在内存或回环中捕获，未读写系统剪贴板。临时页与复制文本已清理。其他跳过项以 [tests.json](evidence/tests.json) 中各组的 details.skip 和 child_skip 为准，包含原生集成、单独运行的进程入口和需显式开关的用例。

普通全仓组中，TestFrontendInventoryProtocolInBrowser 虽然顶层显示通过，其中 17 个需浏览器的子项没有运行。实际浏览器结果以上面的独立组为准。Go 1.26.10 独占全仓复验的补货包耗时 362.594 秒，上限用例 2.13 秒。

## 兼容、构建与验证脚本

- 同一份合成 v2 文件在旧、新、旧、新四次实际恢复和同步写入中保留任务、回收站、前次修改和历史，4/4 通过。中断任务未进入执行队列。28/28 个公开 HTTP 响应的状态、no-store、长度及 SHA-256 一致，涵盖空页、越界、默认与紧凑 GET、筛选 POST、两种目标、合并范围、主编号、未命中及非法请求。
- 额外带竞态检测运行固定种子 20261215 的变更序列。开工版、交付版、强制便携枚举、读到第一条后强制返回枚举不支持，共 4 组，各 96 步、6 次重启、864 个请求。每次逐字段对照权威全扫描，4 份完整页面序列摘要相同。后两组只用临时 Go 覆盖层切换枚举函数，检验回退时能丢弃不完整结果。四组单列，不计入上方根模块测试数。
- 在同一组读取路径上另做[后续核对实验](history-sequence.py)。每组 12 步、48 次查询、1 次重启。已结束记录先预热，再只替换库存公开记录。目标、资源、配置版本、策略版本或操作编号不匹配时均不显示确认。证据损坏返回 local_commit_pending，修复及重启后重新显示 absence_confirmed。每次都逐字段核对原始结果仍为 unknown，并逐字节检查历史文件没有被改写。四组各 48 次均通过，摘要一致，见[诊断记录](evidence/diagnostics.txt)。
- [完整重读和缓冲实验](fallback.md)前两批重读路径与两组原型共 52 次竞态验证，交付版无可靠版本路径三批 54 次、原生冷读和热读对照三批 36 次、三种实现的混合长度及 4 MiB 边界 36 次，以上无跳过和失败。计时和竞态检测分开。独立核对每次打开、权限检查和读取次数，所有规模访问私密正文均为 0。详见[边界检查](evidence/buffer-tests.txt)及[访问计数](evidence/no-versions-current.txt)。
- 回退只在临时副本执行。清单内 76 个路径的前后摘要通过，独立旧版与计时版分别和开工副本的 1382 个路径逐个比对。人为加入的一处后续编辑在任何替换前被拒绝。完整还原后源码树、两份嵌入资源和开工版测试通过。另在独立临时目录演练 before-buffer，核对 76 条清单、读取实现、旧版测试集和实际计时夹具。
- macOS arm64 原生执行。Go 1.27.4 的主模块 vet、嵌入检查、普通与竞态通过。Go 1.26.0 本地没有完整工具链，离线选择失败。另用已缓存的 1.26.10 检查嵌入资源、全仓测试及原生 CGO_ENABLED=0 构建。其结果不能代替最低补丁版本。
- Go 1.27.4 下 CGO_ENABLED=0 主程序的 darwin、linux、windows 各 amd64/arm64 共 6 个目标构建通过。另对三个 amd64 目标分别交叉编译 replenish、privatefile、store、inventory、jobs、console 测试，18/18 通过。Linux、Windows、macOS Intel 均未原生执行，文件系统代次、权限、目录同步和原生服务行为待验。
- `./scripts/verify.sh` 的格式、差异、嵌入资源、全仓普通与竞态、主仓 vet 及纯 Go 专项执行完成。进入嵌套模块时缺少固定版本依赖，脚本退出 1，**整体未通过**。独立跑嵌套 test 和 vet 都在依赖解析阶段失败。没有跳过或修改脚本中的检查。脚本后段的生产构建已在临时位置独立执行，构建前后重新核对资源。可选网络公告扫描未启用。

交付版实际等待的长用例输出如下。使用本地服务和临时数据，没有把真实间隔缩短。

```text
--- PASS: TestTransportConfiguredBudgetCanExceedThirtySeconds/native (31.01s)
--- PASS: TestTransportConfiguredBudgetCanExceedThirtySeconds/fingerprint (31.01s)
monitor_soak_test.go:97: observed production monitor interval: 5m0.013896458s
sub2api_http_lifecycle_test.go:160: production console returned the slow group response after 1m5.001776834s
```

[完整命令记录](evidence/checks.txt)中的第一次验收及前端重建日志对应最后一次库存缓冲之前的 75 路径版本。标记 current delivery 后的验收对应本次 76 路径清单。两个阶段的验证脚本都在同一嵌套模块停止。

## 环境与入口

- 根模块从仓库根目录运行。定向测试开工和交付各执行一遍。所有要求的前缀均有匹配。构建检查和 16 个 Chrome 入口可见 [checks.txt](evidence/checks.txt)。
- 测试使用临时 HOME、TMPDIR、内存保护器和合成记录。Go 命令关闭代理及遥测。主仓测试还用系统沙箱限制网络为回环，拒绝执行真实钥匙串工具。macOS 的控制台进程冒烟测试在临时 PATH 使用无存储的替身。没有给真实程序写入配置或接管在用实例。
- 回环 Chrome 独立创建用户目录，使用模拟钥匙串，禁用后台网络并限制代理与解析。读耗时使用真实时钟。交互测试使用仓库原有的受控时钟与真实渲染器。`-race` 的时延不进入性能表。
- 普通和竞态全仓测试会跳过显式开关、原生凭据或服务集成、子进程专用入口、特定输入及真实浏览器。没有拿未匹配或跳过当成通过。未连接平台密钥库、个人配置、真实远端或启动系统服务。CI 的网络公告检查未启用。

## 最低矩阵与可核对结果

| 行为 | 直接证据 |
|---|---|
| 首页、末页、越界、双目标、同时间、主子编号与仅提及 | `TestRunHistoryPagesAndOwnership`、`TestRunHistoryEqualTimes`、`TestRunHistoryRefreshSameRankAndResort` 对照旧扫描并逐字段比较。第一次时间并列的次序在 [pre-fix.txt](evidence/pre-fix.txt) 中。相同数据全页串接等于整表。 |
| 状态变化、旧结构和损坏 | `TestRunHistoryActiveInterruptedAndFinished`、`TestRunHistoryLegacyShapeAndEmptyJournal`、`TestRunHistoryRechecksEveryJournal`、`TestRunHistoryMalformedRows` 核对原始日志、活动租约和后续读取。索引丢失、页外损坏、权限变化、替换、改名及修复单列验证。 |
| 并发与取消 | `TestRunHistoryCrossProcess`、`TestRunHistoryAtomicReplacementDuringEnumeration`、`TestRunHistoryConcurrentReadersAndReplacement` 使用实际子进程、枚举屏障及五读者。队列等待、枚举和实时状态推断处都可取消，取消后仍可刷新。 |
| 筛选、选择与草稿 | `TestAccountSelectionCompact*`、`TestFrontendAccountPolling*`、`TestFrontendPolling*` 验证行和全索引的完整性、迟到响应、离线、显式刷新、超时及定时器清理。Chrome 检查跨页选择、切换、键盘、焦点、弹窗、草稿和可操作状态。 |
| 元数据、回收站和版本 | `TestRestoreV2*`、`TestJSONUpdate*`、`TestMetadataBlock*`、`TestMetadataCommit*`、`TestTrashDurabilityUncertain*` 验证源数据冲突、空身份、歧义字段、内部缓存损坏、完整 v2 字节、活动任务与回收站的一致性。四次新旧程序轮换和 28 个请求摘要见 [diagnostics.txt](evidence/diagnostics.txt)。 |
| 失败归属 | `TestAtomicTemporaryFileShortWriteOrDiskFull`、`TestFailedRename*`、`TestDirectorySyncFailureReports*`、`TestRunCommit*` 分别在文件层、领域层及 HTTP 层核对替换阶段。错误注入使用临时文件和局部函数，没有占满实际磁盘。 |
| 操作结果及恢复 | 历史查询、库存协议、移除与重新导入夹具检查重复点击、丢响应后只读核对、旧批次、后续移除和重新导入。回执与当前状态分开，本地移除不发送外部删除。 |
| 准入与关停 | `TestConsoleFailedRestore*`、`TestConsoleProcess*`、`TestConsoleCancellationWaits*`、`TestConsoleClose*`、`TestShutdown*`、`TestMaintenance*` 覆盖旧数据、实例租约、端口占用、信号、维护排空、慢提交、截止时间、重入退出和再次启动。 |
| 真实页面 | 库存宽度与主题组合为 320 浅、390 深、1280 浅、1440 深。账号操作为 320 浅、390 深、1280 深、1440 浅。设置另有 390 浅。实际时钟的每轮额外检查明细展开、翻页、页外损坏提示、旧数据保留、修复、请求数和四种宽度。没有声称所有页面遍历了全部宽度与主题的笛卡尔积。 |

### 一次本地编辑从 HTTP 到重启

[同一条业务路径的可重放测试](commit-boundary.py)及[实际输出](evidence/commit-boundary.txt)覆盖本地修改到期日期，初始条件为一项活动记录、一项已移入回收站的记录及各自的历史。每种情况 3 次，使用竞态检测。替换和同步列为每次请求的计数，目录同步列只表示尝试。所有响应均为 no-store。

| 注入位置 | HTTP | 替换 | 目录同步 | 返回后的内存、文件及重启所见 |
|---|---:|---:|---:|---|
| 请求已取消 | 409 | 0 | 0 | 原值，未尝试写入 |
| 短写、磁盘满、临时文件同步或重命名失败，各自独立 | 409 | 0 | 0 | 原值，原文件逐字节相同 |
| 已替换后目录同步失败 | 503 | 1 | 1 | 新值可见，uncertain 为 true，崩溃后能否保留仍未知 |
| 目录同步确认 | 200 | 1 | 1 | 新值可见，返回更新后的行 |

21/21 条路径通过。每条在关停前复制当时可见的文件，用新 Manager 恢复。随后一次明确的新日期修改及一次同值重复合计只有一次替换，再读回该值。共 42 次恢复，额外重复写 0/21，残留临时文件 0/21，账号状态、尝试次数、活动记录与回收站历史均符合预期。这里的恢复使用独立目录和独立管理器，未模拟断电或磁盘控制器故障。此项是临时 Go 覆盖层，单列于常规 Go 测试数之外。

## 失败及处理

[阶段摘录](evidence/failures.txt) 中保留了先前的失败和重现次数，源头、触发过程与后续验证区分如下。

1. 在开工副本上，纯 Go 专项的回环夹具缺少当前调用的一条只读路由，单独重复两次均返回 HTTP 404。第一版模拟空结果仍未进入等待状态，连续失败 3/3。对照当前同类夹具后，仅向这一个合成取消场景返回明确状态，并断言只读一次，取消时没有后续请求。另一个 65 秒夹具响应缺少当前协议要求的成功码，开工副本也返回 HTTP 400。只修复测试夹具，未调整业务协议或超时。专项单测再次连续三次通过，慢响应独立复测通过。真实监控间隔 300.012125333 秒，另有两种传输夹具各 31.01 秒。
2. 一次指定 Chrome 组通过 7 项、失败 1 项。1280 浅色场景最后一次检查描述指向行焦点，但直接失败为浏览器进程退出，单凭描述不能确认为焦点断言失败。细分终态回执和进程退出，快照后先关闭自有的暂停页面，再关闭浏览器。叠加系统命令沙箱的诊断运行在虚拟时间 0 ms 断开 3 次。保持浏览器自身的隔离配置，取消额外命令沙箱后，同场景连续通过 3 次，随后重跑整个指定组。所有失败均保留，未将其归为通过。
3. Go 1.26.10 第一次全仓验证与其他构建及竞态检查重叠，补货包达到默认 10 分钟上限。该包当时在为索引上限测试创建 16,385 个文件，栈停在 `os.WriteFile`，该测试本身已运行约 75 秒。这个现象不足以断言原因。独占运行该上限测试 3/3 通过，约 2.06 至 2.08 秒。全仓复验单列。
4. 嵌套模块依赖 `github.com/dop251/goja@v0.0.0-20261011122007-9b0700c7e02e`。本地对应缓存只有锁文件，缺少模块、归档和解压目录，两处源码 vendor 路径也没有该模块。离线不能解析，详见[构建与离线检查](evidence/checks.txt)。保留原依赖与脚本，不对该模块声明通过。
5. 两次实验工具错误没有计成业务失败或成功。曾在对照脚本执行期间调整脚本，首批 78 份输出已写完，收尾报告找不到命令。原样保留为 [日期展示改动前](evidence/before-row-time.json) 的旁证，交付版使用不再编辑的副本从头交替重测。将计数夹具扩展到三个规模时，首次覆盖层编译缺少局部变量，已纠正并在两版重新完成所有计数。
6. 复放库存冷读时，macOS 临时目录的别名与 Go 覆盖层采用的物理路径不一致，夹具实际匹配 0 个，检查程序拒绝计时。用相同源码和同一临时目录复现，继承目录别名匹配 0 个，改用实际目录路径匹配 1 个。该次没有基准样本，随后从第一轮重测。详见[拒绝记录与路径对照](evidence/buffer-tests.txt)。

## 实际执行入口

下列命令从根目录在隔离环境中运行，使用临时 HOME、TMPDIR 和本地 Go 模块缓存。汇总时对测试增加 `-json` 保存每个顶层结果。下方路径皆为源码路径和临时构建位置。执行浏览器用例需要本机可执行文件，未使用现有浏览器窗口。

```sh
export GOPROXY=off GOTELEMETRY=off
go version
go env GOOS GOARCH CGO_ENABLED
go run ./cmd/build-web -check
go test -list '^TestFrontend.*InBrowser$' ./internal/console
go test -count=1 -json -run '^Test(ReadWithInfo|StatusRejectsMalformedRunIndex|ActiveStatusDoesNotRead)' ./internal/replenish
go test -count=1 -json -run '^Test(PublicAccounts|AccountSnapshots|Metadata(Log)?Projection|TrashDurabilityUncertain|ShutdownTimeoutRetains)' ./internal/jobs
go test -count=1 -json -run '^Test(AccountSelectionCompact|FrontendAccountPolling|FrontendPolling|ConsoleClose|Maintenance)' ./internal/console
go test -count=1 -json ./internal/store ./internal/privatefile ./internal/maintenance

go test -run '^$' -bench '^BenchmarkConsole(Compact)?AccountPage$' -benchmem -benchtime=60x -count=5 ./internal/console
go test -run '^$' -bench '^Benchmark(ScaleMetadataCommit|MetadataCommitLockWait)$/^accounts-1000$/^(logs|readers)-20$' -benchmem -benchtime=12x -count=3 ./internal/jobs

go test -race -count=3 -shuffle=20261215 -timeout=15m -json \
  -run '^Test(JSONUpdate|FrontendBrowserExitDiagnostic|RunHistory|ReadWithInfo|StatusRejectsMalformedRunIndex|ActiveStatusDoesNotRead|InspectionIndexRejects|RunCommit|PublicInventoryList|PublicAccounts|AccountSnapshots|AccountSelectionCompact|Metadata(Block|Commit|Projection|LogProjection)|Restore(V2|FailureSurvives|Uncertainty|ChecksEvery|MetadataFailure)|Shutdown(TimeoutRetains|SlowCommit|RetainsOwn)|TrashDurabilityUncertain|FrontendAccountRowLocalTimes|FrontendAccountPolling|FrontendPolling|ConsoleClose|Maintenance|AtomicTemporaryFileShortWrite|DirectorySyncFailureReports|FailedRename|DurableWriteFailureBeforeAndAfter|ConsoleProcessRestoreDownloadDelete|ConsoleFailedRestore|ConsoleCancellationWaits)' \
  ./internal/replenish ./internal/jobs ./internal/console ./internal/store ./internal/privatefile ./internal/inventory ./internal/maintenance ./cmd/tosub2

browser='/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'
go test -count=1 -race -v -json -timeout=20m \
  -run '^TestFrontend(CompactAccountPolling|JobLogProgress|Inventory(Policy|Removal|Reimport|ManualProgress|Protocol)?)InBrowser$' \
  ./internal/console -args -upload-browser "$browser"
go test -count=1 -race -v -json -timeout=20m \
  -run '^TestFrontend(AccountCommands|ProtectedSettings|LocalReadTiming|ManualUpload)InBrowser$' \
  ./internal/console -args -upload-browser "$browser"

go test -count=1 -race -v -json -timeout=10m \
  -run '^TestFrontend(PrivateInfoAndManualResult|TOTPActivity)InBrowser$' \
  ./internal/console -args -upload-browser "$browser"

# 新建独立的合成公开日志目录，验收后清理这些临时材料
pages=$(mktemp -d)
go test -count=1 -race -v -json -timeout=10m \
  -run '^Test(ResetConsoleRequestLedger|ResetConsoleCompletesLocalBindings|ResetStorageCheckpointsAndOfflineContinuation|ResetCancellationAndInterruptedRestore)$' \
  ./cmd/tosub2 -args -reset-public-pages "$pages"
go test -count=1 -race -v -json -timeout=10m -run '^TestFrontendResetClipboard$' \
  ./internal/console -args -reset-public-pages "$pages"
go test -count=1 -race -v -json -timeout=10m -run '^TestFrontend(Reset|LocalReset)ClipboardInBrowser$' \
  ./internal/console -args -reset-public-pages "$pages" -reset-browser "$browser"

go test -json -count=1 ./...
go test -json -count=1 -race ./...
go vet ./...
TOSUB2_LEGACY_RUNTIME_TEST=1 go test -json -race -count=1 ./internal/jshost ./internal/legacyruntime ./cmd/tosub2
TOSUB2_LONG_MONITOR_TEST=1 TOSUB2_SLOW_HTTP_TEST=1 TOSUB2_LONG_TRANSPORT_TEST=1 \
  go test -race -count=1 -json -timeout=12m \
  -run '^Test(ConsoleDefaultFiveMinuteMonitorAndInflightShutdown|ConsoleLongSub2APIResponseKeepsLegacyTimeout|TransportConfiguredBudgetCanExceedThirtySeconds)$' \
  ./cmd/tosub2 ./internal/transport
(cd docs/pure-go-runtime/engine-probe && GOTOOLCHAIN=go1.27.4 go test -json -count=1 ./...)
(cd docs/pure-go-runtime/engine-probe && GOTOOLCHAIN=go1.27.4 go vet ./...)
tmp=$(mktemp -d)
TOSUB2_BUILD_DIR="$tmp" ./scripts/build.sh
git diff --check
git diff --cached --check
./scripts/verify.sh
```

原始指定基准的开工结果见 [账号](evidence/initial-accounts.txt) 与 [提交和等待](evidence/initial-metadata.txt)，交付结果见 [standalone.txt](evidence/standalone.txt)。提速依据是独占、轮换先后顺序的[配对测量](delivery.md)，避免把不同时段的两套单独命令当作同一批配对结果。前端先校验已有两份资源，再运行 `make frontend`，随后重新校验。回退和新旧程序互读命令见[复现说明](reproduce.md)。
