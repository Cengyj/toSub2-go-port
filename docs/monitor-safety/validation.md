# 号池监控的隔离验证与性能实测

2026 年 12 月 22 日，在 macOS 27.3、Apple M6、12 核、16 GiB 的同一台机器上验证。工具为 Go 1.27.4 darwin/arm64 和 Chrome 159.0.8154.113。两版性能对照均设 `GOMAXPROCS=6`，构建并发上限为 3，全仓竞态检测的包并发上限为 2，浏览器串行。额外的大目录、长时间、跨进程和相邻页面用例限制为 `GOMAXPROCS=2`。未部署到运行中的服务。

本报告覆盖[实际交付的本地视图、保存保护和冲突拒绝](README.md)。监控模式仅影响页面。没有实现或验收统一的凭证策略写入、持久化运行模式、自动交接或重放。原凭证策略编辑器仍在原页面。

## 验证结论

| 检查 | 结果 |
| --- | --- |
| 全仓普通测试 | 35 个包通过，2 个包无测试文件。3,197 个顶层用例通过，含子测试共 10,603 个通过、70 个跳过、0 个失败 |
| 全仓竞态检测 | 通过数和跳过数与普通测试相同，没有竞态报告 |
| 真实 Chrome | 主流程与相邻页面两批合计 18 组、98 个测试及子测试通过，无跳过。另有 3 个宽度的构建产物检查 |
| 静态与构建 | `go vet`、本次 Go 文件格式检查、前端构建及 `-check`、两份资源逐文件比对、本机 Go 编译链接和 `git diff --check` 均通过 |

[逐包统计](results/test-results.tsv)按 Go 测试事件计数，顶层与含子测试两列不可相加。默认跳过项包括独立浏览器测试、子进程入口、长时间及大规模测试，以及需要平台或外部条件的用例。下文单列实际补跑项目。没有接入真实凭证、原生钥匙串或线上目标，没有验证多主机锁或执行真实服务升级。

## 功能证据

| 场景 | 验证内容 |
| --- | --- |
| 账号管理 × Sub2API、CPA | 使用不同的合成统计值 13 和 27。切换查看目标后显示相应统计，已有规则草稿保持原值。旧响应只有一个目标时保留来源名称 |
| 凭证管理 × Sub2API、CPA | 一个目标有 17 条本地记录，分页为 15 和 2 条。另一目标为空。切换后不会串页或展示上一个目标的内容。该视图没有提交表单 |
| 模式浏览 | 保留账号草稿，单独记住凭证查看目标。不更改手动上传偏好。旧回调、在途读取和后台轮询不能从只读视图提交或确认账号更改 |
| 自动任务冲突与重启 | 账号目标 × 库存目标四种组合在重新创建服务前后均被拒绝。模拟远端计数为 0，没有新增自动回执。账号规则、库存策略和选择文件逐字节不变 |
| 排队、取消与收尾 | 单名额模拟队列中，受阻的自动工作保留原终态并记为跳过，其他手动任务可结束。已启动的模拟工作在取消后持有租约至终态处理完毕。双向检查对方尚未释放租约的情形 |
| 并发与落盘错误 | 同一版本的 16 个并发保存请求中 1 个成功，15 个返回冲突。两实例同时写入、同版本内容变化、文件丢失、过大、Unix 权限放宽和符号链接都不能覆盖原文件。模拟持久化未确认或虚假写成功时返回 503，并停止新的自动任务 |
| 历史兼容 | 库存 schema 1–7 在所支持的两个服务上共 12 组。每组读取两次，不改写策略，不创建缺失的目标选择。schema 4 只支持 Sub2API，6 只支持 CPA。独立开关和目标选择检查遍历 48 组输入 |
| 读回与异常 | 错版本、目标、间隔、丢失排除规则、保护状态降级或未知回执不会被当成已确认保存。原库存页面覆盖连接版本变化、跨目标草稿、未决操作、失联、重载和中断核实 |
| 脱敏与访问控制 | 历史摘要拒绝无效会话、写请求、跨目标或重名参数、负数及时间倒置。验证 200 与条件请求 304。正文不含操作编号、身份、私有表或自由文本。公开切片和结果指针与服务内部状态分离 |

主要用例见 [HTTP 与互斥](../../internal/console/pool_monitor_safety_test.go)、[跨进程锁](../../internal/console/pool_monitor_process_test.go)、[历史文件和开关](../../internal/replenish/automatic_overview_test.go)、[队列与终态](../../internal/jobs/automatic_guard_test.go)、[前端回执](../../internal/console/frontend_monitor_safety_test.go)和[真实浏览器](../../internal/console/frontend_monitor_overview_browser_test.go)。

### 单独执行的边界检查

- [真实定时与停服](../../cmd/tosub2/monitor_soak_test.go)使用回环模拟服务，首次返回空列表，第二次保持在途。两次请求相隔 5 分 0.041 秒。停服时请求被取消，没有第三次请求，落盘元数据仍可解析。
- [大目录分页](../../internal/replenish/run_matrix_test.go)、历史中部记录更新、超出索引上限的转换及工作集共 4 组 10 个测试和子测试通过，耗时 533.313 秒。底层历史读取在 4 种分布、5 种规模和 3 种筛选条件下比较了 6,180 次分页结果，最大为 65,537 条。每页 100 条的读取覆盖所有记录，每页 15 条核对首尾边界。这些是历史读取器的测试，未将全部页面逐一放进浏览器渲染。
- 跨进程用例让子进程分别持有共享、独占和配置写锁。每次持锁期间父进程尝试 5 次，子进程直接退出后再次核实。普通和竞态版本各连续运行 3 轮，每个版本均拒绝 45 次冲突，退出后均能重新取锁。用例没有启动执行器，没有访问外部服务。
- 对 4 个包中的 21 个保护用例使用固定种子 `20261222` 打乱顺序，带竞态检测重复 10 次，含子测试共 510 次通过。没有跳过或竞态报告。使用相同种子可以重现这一顺序，不能据此推断覆盖了所有并发交错。
- 新增的跨进程测试文件晚于性能采样和全仓测试启动，已单独复测，不计入下方性能源码摘要。它不含生产代码。

### 浏览器与生成包

真实 Chrome 使用独立浏览器配置、回环服务、合成记录和测试用受保护存储。指定的 13 个浏览器测试组共 77 个测试及子测试通过，无跳过，耗时 235.996 秒。常规 Go 测试未指定浏览器时跳过的项目另计。

- 新号池监控的完整交互序列在 1440、390、320 像素下各执行一次。每次有 1 个概览 GET、2 个 CPA 历史 GET、3 个 Sub2API 历史 GET 和 0 个写请求。这些计数只包含所列接口。没有请求库存明细、目标全文或完整运行记录。
- 可见时概览轮询间隔为 5 秒。打开凭证历史后才启动该目标的分页读取，通常每 10 秒读取一次。短交互序列不能代表长时间停留的请求总量。
- 相邻页面另有 5 组 21 个测试及子测试通过，无跳过，耗时 211.326 秒。在 1,000 条合成账号数据下，号池、库存和设置各停留约 10 秒。三个停留窗口分别发出 2、0、0 个号池概览 GET。号池窗口还发出 11 个既有全局账号计数 GET，没有调用账号列表全文，也没有预取凭证历史。
- 生成的 `web/dist` 另接只读测试服务，在三种宽度下各检查账号配置、凭证概览和历史，九个画面均无横向溢出或 API 写请求。截图为[桌面概览](1440-overview.png)、[窄屏冲突提示](320-overview.png)和[深色跨年历史](390-history.png)。
- 回归过程中修复了清除设置时的状态重置、旧回调覆盖草稿、告警遮住操作回执以及两个选择框在桌面错行的问题。浏览器测试进程的退出管道等待从 1 秒改为 2 秒，页面完成条件与失败断言保持不变。

## 如何理解对照

基线是开始修改时的本地源树快照，包含当时未提交和未跟踪的文件。其 Git 基点为 `52cf127380cc0c29d768f514603082f52fc78414`。仅检出这个提交会缺失 `internal/console/run_history_http_test.go` 等文件，无法精确还原本次基线。

每组用同一测量夹具，按旧版优先、新版优先交替执行 6 轮。Go 的每个用例和每个版本使用独立进程，浏览器每次用新配置。每批共 144 组 Go 观测、71,760 次计时操作和 12 组浏览器观测。先在每轮内按最近秩求 p50、p95，再对六轮相同指标取中位数。表中倍数用未舍入的旧 p50 除以新 p50。CPU 取进程用户与系统 CPU 时间之和的差值，包含计时边界与运行时开销。峰值 RSS 含夹具准备。单次分配字节数来自 Go 基准，与驻留内存含义不同。

### 本地状态读取

每轮每组 300 次。两张私有表分别写入表中的行数，公开统计不随之增大。新旧两版都通过相同的生产 HTTP 路由和内存响应记录器，计入请求构造、认证、序列化、正文读取与脱敏检查，不含网络往返。开关关闭，库存策略文件缺省。下表均为基线 → 新版，时间单位为微秒。

| 路由与每表行数 | p50 | p95 | CPU / 次 | 分配 B / 次 | 峰值 RSS MiB | p50 倍数 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Sub2API 0 | 4.81 → 4.38 | 8.42 → 9.54 | 8.20 → 8.16 | 9,898.5 → 9,799 | 27.44 → 27.39 | 1.10× |
| 号池概览 0 | 6.23 → 24.81 | 10.56 → 36.73 | 9.52 → 32.69 | 11,613 → 18,635.5 | 27.43 → 27.86 | 0.25× |
| Sub2API 1,000 | 51.46 → 4.38 | 193.77 → 8.38 | 130.22 → 7.98 | 223,473 → 9,799.5 | 28.59 → 27.79 | 11.76× |
| 号池概览 1,000 | 53.44 → 27.31 | 183.96 → 35.10 | 133.02 → 33.51 | 225,218 → 18,659.5 | 28.53 → 28.17 | 1.96× |
| Sub2API 10,000 | 515.77 → 4.63 | 885.50 → 6.77 | 1,063.88 → 5.12 | 1,716,611.5 → 9,790 | 34.71 → 29.60 | 111.52× |
| 号池概览 10,000 | 513.92 → 21.88 | 885.79 → 36.19 | 1,060.56 → 29.35 | 1,718,421 → 18,642 | 34.73 → 31.46 | 23.49× |
| Sub2API 50,000 | 2,817.73 → 4.56 | 3,656.65 → 5.62 | 4,439.11 → 4.76 | 6,835,082.5 → 9,790 | 51.68 → 40.69 | 617.65× |
| 号池概览 50,000 | 2,860.94 → 21.31 | 3,654.98 → 31.27 | 4,441.88 → 24.30 | 6,835,981 → 18,632.5 | 51.86 → 40.86 | 134.24× |

旧版复制两张私有表后再清除。新版只复制允许返回的字段。`/api/sub2api/monitor` 响应保持 342 B。`/api/pool-monitor` 增加了两端摘要和保护状态，响应从 460 B 增至 1,052 B，额外核实本地文件。空表的固定成本上升，大表收益来自省去与行数成正比的复制。只有部分大表读取达到 100 倍，不能外推到整页、真实账号数量、磁盘冷启动或任何自动操作。

### 配置、历史和空闲调度

| 场景及每轮次数 | p50 μs | p95 μs | CPU μs / 次 | 分配 B / 次 | 分配次数 / 次 |
| --- | ---: | ---: | ---: | ---: | ---: |
| 两份已保存策略的空表概览，500 | 6.02 → 63.63 | 11.42 → 90.73 | 10.45 → 75.36 | 11,611.5 → 21,630.5 | 108 → 185 |
| 500 条本地历史的首页，80 | 545.69 → 533.02 | 665.13 → 666.69 | 594.51 → 565.92 | 179,470.5 → 172,442 | 541 → 529 |
| 双目标空闲检查，缺省配置，1,500 | 3.85 → 3.79 | 5.21 → 5.04 | 4.36 → 4.24 | 3,536 → 3,600 | 28 → 28 |
| 双目标空闲检查，已保存关闭，1,500 | 26.90 → 28.79 | 37.83 → 39.10 | 30.74 → 32.85 | 5,855.5 → 5,952.5 | 46 → 54 |

- 已保存的概览测试含两个已关闭的库存策略及目标选择。旧版无此核验。新版响应为 1,053 B，进程峰值 RSS 从 27.74 MiB 到 28.36 MiB。没有用短期缓存跳过文件内容与权限检查。
- 历史对比旧完整记录和新脱敏摘要，均取 15 条。两种响应语义不同，正文从 4,599 B 到 1,536 B，下降 66.6%。两版 p95 接近，未对磁盘读取、校验和序列化分别计时。原完整记录接口保留。
- 双目标空闲检查为一次调用两个目标的到期判断，不含定时器睡眠。所有开关关闭，没有连接、执行或恢复。已保存策略增加了必填字段校验，空闲检查增加了分配。本轮没有证明所有路径的 CPU 和内存都不增加。调度样本中没有采集的指标以 `NA` 标记。

### 原凭证管理页面连续浏览 20 次

同一测试夹具分别打包两版应用源码，在真实 Chrome 中操作“管理目标”下拉框。回环服务只接受夹具规定的请求。两版打开页面均有 10 个初始 API GET。下表列出随后 20 次浏览的 API 增量，每次等待目标、可交互状态和独立的合成策略值全部匹配。CPU 统计覆盖 `/begin` 至 `/capture` 的整个浏览窗口，包含测试脚本和额外帧等待，不含页面初次加载。

| 指标 | 基线 | 新版 |
| --- | ---: | ---: |
| 目标详情 GET | 20 | 20 |
| 已保存目标 GET | 20 | 0 |
| 目标写入 PUT | 20 | 0 |
| DOM 就绪 p50 / p95 | 3.85 / 4.75 ms | 2.10 / 2.50 ms |
| 下一帧回调 p50 / p95 | 15.80 / 18.20 ms | 16.05 / 16.95 ms |
| 渲染线程 CPU | 96.90 ms | 57.91 ms |
| 渲染进程 CPU | 165.91 ms | 83.70 ms |
| JS 堆首尾快照 | 4,738,114 → 8,295,182 B | 4,826,474 → 6,274,228 B |

下一帧回调只表示浏览器调度到了回调，不能测量物理显示时间。JS 堆会受垃圾回收影响，首尾快照不能给出稳定内存降幅。两种实现的主要差异是浏览不再隐式提交，不能把减少的写请求归因于网络或后端速度。

## 原始数据与复算

最终版本的 [Go 数据](results/local.tsv)、[浏览器逐次样本](results/browser.jsonl)、[源码摘要](results/sources.tsv)和[工具链](results/toolchain.txt)均已保留。另附增加最后一组权限和历史兼容用例前的[第一批 Go 数据](reference/local.tsv)、[第一批浏览器样本](reference/browser.jsonl)及[源码摘要](reference/sources.tsv)。两批的生产代码相同。第一批号池概览各 50,000 条时为 125.65×，已保存两份策略的空表 p50 从 4.38 μs 增至 54.00 μs。两批均出现大表收益与空表回退。

在仓库根执行以下命令即可用标准库重新计算两批数据。脚本同时复核轮次、请求数和浏览器逐次分位。

```sh
python3 docs/monitor-safety/summarize.py
python3 docs/monitor-safety/summarize.py docs/monitor-safety/reference
```

完整重测需要开工前源树、匹配的 Go 工具链、已缓存依赖及 Chrome 可执行文件。指定一个尚不存在的结果目录。保持设备空闲，避免与构建、竞态检测和其他浏览器测试并行。

```sh
bash docs/monitor-safety/measure.sh "$BASELINE_SOURCE" "$CHROME_EXECUTABLE" "$NEW_RESULTS"
python3 docs/monitor-safety/summarize.py "$NEW_RESULTS"
```

[测量脚本](measure.sh)将基线源码复制到临时目录，再放入相同的测试文件。它不会改写原快照。源码摘要覆盖 `go.mod`、`go.sum`、`internal` 中的 Go 文件及 `web/src`、`web/test` 中的 JS、JSX 和 CSS，包含测试。脚本离线构建、分离 HOME 和临时文件，不含用户配置或真实材料。

## 回归命令

测试使用空的临时 HOME 与临时数据目录，关闭 Go 工作区、代理、校验和服务、遥测和工具链自动下载。仅使用本机已缓存的依赖。浏览器测试必须传入 Chrome 可执行文件的绝对路径。下面是本轮隔离环境中的核心命令。

```sh
go test -count=1 -timeout=25m -json ./...
go test -race -p=2 -count=1 -timeout=25m -json ./...
go test -p=1 -count=3 -run '^TestMonitorInterlockAcrossProcesses$' ./internal/console
go test -race -p=1 -count=3 -run '^TestMonitorInterlockAcrossProcesses$' ./internal/console
GOMAXPROCS=2 go test -race -p=1 -count=10 -shuffle=20261222 -timeout=12m \
  -run '^Test(MonitorInterlock(ConflictAndRestart|DrainAndReadFailures|RejectsUnconfirmedFileAndAmbiguousJSON|ConcurrentSaveAndUnknownCommit|RefusesStaleDiskAndUnverifiedCommit|MultipleInstancesDoNotOverwrite|RefusesNonPrivateFilesAndLinks)|MonitorHistory(IsAuthenticatedLocalAndRedacted|RejectsBrokenProjection)|AutomaticGuard.*|AutomaticOverview.*|AutomaticIntent.*|AutomaticVeto.*|PublicMonitorStateCopiesOnlyPublicData|FrontendMonitor(WriteNeedsMatchingAcknowledgement|InterlockPresentation|BrowsingStopsRetainedCallbacks|KnownGuardSurvivesPartialResponses|InvalidReadCannotVerifyUnknownSave))$' \
  ./internal/console ./internal/jobs ./internal/replenish ./internal/sub2api
TOSUB2_LONG_MONITOR_TEST=1 go test -p=1 -count=1 -v -timeout=8m \
  -run '^TestConsoleDefaultFiveMinuteMonitorAndInflightShutdown$' ./cmd/tosub2
TOSUB2_HISTORY_CAPACITY=1 TOSUB2_HISTORY_MATRIX=1 go test -p=1 -count=1 -parallel=1 -timeout=55m \
  -run '^TestRunHistory(InteriorOrder|CapacityMatrix|OversizePageTransitions|WorkingSet)$' ./internal/replenish
go test -timeout=40m -count=1 -p=1 -parallel=1 -v \
  -run '^TestFrontend(MonitorOverview|MonitorBrowse|ProtectedSettings|AccountCommands|Inventory(Policy|ManualProgress|Freshness|Conditional|Removal|Reimport|BatchRead|Protocol)?)InBrowser$' \
  ./internal/console -args -upload-browser "$CHROME_EXECUTABLE"
TOSUB2_APP_PAGES=monitor,inventory,settings go test -count=1 -p=1 -parallel=1 -v -timeout=12m \
  -run '^TestFrontend(AccountPageScope|AccountReturn|AccountVisibility|CompactAccountPolling|LocalReadTiming)InBrowser$' \
  ./internal/console -args -upload-browser "$CHROME_EXECUTABLE"
go vet -p=1 ./...
go run ./cmd/build-web -check
diff -qr web/dist cmd/tosub2/web/dist
CGO_ENABLED=0 go build -p=1 -mod=readonly -trimpath -o /dev/null ./cmd/tosub2
git diff --check
```
