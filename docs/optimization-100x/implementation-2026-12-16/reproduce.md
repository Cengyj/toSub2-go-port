# 如何在合成副本复测

起点取自 [开工清单](revisions.json) 中的 opening，包含当时未跟踪的源码与两处前端资源。仓库提交号只作参考。导出前校验本轮没有修改的每份文件，受影响的文件从只读原像恢复。若后来编辑过未归档的文件，导出会报告不匹配并停止。

**实际完成范围**　用户要求在当前轮结束并更新服务。最终版浏览器库存页按 5×40 完成，设置页在 3 轮后停止，其余成组命令作为复测入口保留。下面的完整复测清单不代表每项都在定版执行。交付时实际运行与未运行的步骤见[验证记录](validation.md)。开发中间版本另见[分组明细](development.md)。

## 环境

实测机为 Apple M6、Darwin arm64、16 GiB、macOS 27.3，临时文件位于本机数据卷。正式测量用 Go 1.27.4、GOMAXPROCS=12、默认 GC、无竞态插桩，Chrome 159.0.8154.59。Go 模块和工具链只用已缓存副本。请在**无真实配置、无真实密钥库访问权限、只准回环网络的测试环境**运行，机器负载尽量稳定。所有服务、账户、日志、命令和存储故障均来自测试夹具。不提供生产地址或运行目录。

以下命令从项目根目录执行。不要在服务进程使用的 shell 里复用测试环境变量。本地实验用空 HOME、系统凭据命令替身及进程沙箱。浏览器由仓库测试程序创建空用户配置，禁用同步、扩展、后台联网和默认钥匙串。页面仅允许同源请求，测试服务仅监听 127.0.0.1。每次使用全新的临时目录，保留源树和生成文件。

```sh
set -eu
D=docs/optimization-100x/implementation-2026-12-16
P=docs/optimization-100x/round-2026-12-15
L=$(mktemp -d)
export GOPATH="$(go env GOPATH)" GOMODCACHE="$(go env GOMODCACHE)" GOCACHE="$(go env GOCACHE)"
mkdir "$L/home" "$L/tmp" "$L/bin"
printf '%s\n' '#!/bin/sh' 'exit 44' > "$L/bin/security"
chmod 700 "$L/bin/security"
export HOME="$L/home" TMPDIR="$L/tmp" PATH="$L/bin:$PATH"
export GOWORK=off GOMAXPROCS=12 GOPROXY=off GOTELEMETRY=off
unset TOSUB2_LEGACY_RUNTIME_TEST TOSUB2_VERIFY_VULN TOSUB2_CONSOLE_TOKEN TOSUB2_CREDENTIAL_KEY_FILE ONBOARDING_OUTPUT_ROOT
export BROWSER_BIN='/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'
python3 -B "$D/rollback.py" --baseline "$L/opening"
go version
go env GOOS GOARCH CGO_ENABLED
go run ./cmd/build-web -check
```

原始文件集、进程顺序和观测值均单独记录。不能根据运行时间或样本数推断某条测试确实匹配，需检查名称、PASS、SKIP、FAIL 和实际迭代数。对未通过或数量不全的进程，驱动拒绝汇总。诊断插桩、普通计时、剖析与竞态测试分别执行。样本分布由递增合成编号和固定时间确定，没有随机选择运行记录。Go 的 map 遍历和系统调度不人为固定，依靠轮换顺序和扩样估计波动。

## 交替计时

[驱动](pair.py) 在各自树中运行 go test -c，使用 -buildvcs=false -mod=readonly。补入开工侧缺少的同一个夹具，通过临时 overlay 仅扩充测试规模，在计时区外保存数值。每个子组的奇数轮先旧后新，偶数轮相反，进程严格串行。go test 的一次校准不算样本。固定首页只查询一个 sub2api，空编号，首页 15 条，10,000 份已完成本地日志，预热一次。合并夹具通过空目标真实入口查询 8,193 份 cpa 与 8,192 份 sub2api。

```sh
set --
for name in main matrix dense cost transition interior status inventory fallback metadata mix stages network navigation \
            guard refresh stable scale-check status-check chrome-check walk large resources resource-check cycles \
            app app-settings app-monitor app-trash app-changes
do
  python3 -B "$D/pair.py" "$L/opening" "$L/$name" "$name"
  set -- "$@" "$name=$L/$name"
done
python3 -B "$D/report.py" "$L/measurements" "$@"
python3 -B "$D/app-totals.py" "$L/measurements"
python3 -B "$D/tables.py" "$L/measurements" > "$L/measurements.md"
```

- 原始单位由指标后缀给出。P50 为有序样本下标 n/2 取整。历史、账号和浏览器 P95 用 floor((n−1)×0.95)，锁等待沿用 ceil(0.95×n)−1。先求每轮分位，再取轮间中位数与最小最大值。没有把不同轮的样本直接混合。延迟、字节与分配以旧除以新，旧为零只报告绝对值。
- 浏览器模块的时钟是 performance.now。完整 App 头一次加载完成后开始第一个窗口，每次停留至少十秒，再切回账号页等待全量详情核实。一个浏览器进程跑 40 窗，下一轮重建配置。四页各跑 5 对进程。每轮收尾独立检查发现、移入和恢复。app-changes 单独跑 40 轮连续变化，每次加入不同合成记录，起始规模从 1,000 增至 1,039。该组不充当固定 1,000 账号的静止窗口。
- 由测试服务按请求发起阶段和路由汇总实际响应正文，包括替代请求、账号附属读取、所有业务 API 与返回时完整核实。正文不含传输头和前端 JS、CSS。wire-B 单列回环传输基准的响应头成本。虚拟时钟只验证行为与计数。
- resources 用 [独立采样器](metrics.gotxt) 统计 CPU、采样峰值堆、双 GC 后的存活堆及进程最大驻留集，不能用其延迟代替主表。浏览器使用下列独立采样命令，约每 100 ms 观测一次前台测试目标。进程 CPU、渲染任务时长和 JS 堆属于不同指标。
- [同文件复查](paired-reader.py) 保留两份独立二进制，共用一份只读日志，每 8 次交替，奇偶块相反。每版每轮 20 块，11 轮。前后比对名字、文件号、大小、修改与变更时间、权限和所有内容的 SHA-256。该组保留长期进程，是对独立进程差异的排查，不能替换原基准。

```sh
python3 -B "$D/paired-reader.py" "$L/opening" > "$L/paired-reader.jsonl"
python3 -B "$D/paired-reader.py" "$L/opening" --owners > "$L/owner-reader.jsonl"
python3 -B "$D/renderer.py" "$L/opening" > "$L/renderer.jsonl"
python3 -B "$D/renderer.py" "$L/opening" --settled > "$L/renderer-settled.jsonl"
python3 -B "$D/shape.py" > "$L/shape.txt"
python3 -B "$D/streams.py" > "$L/streams.csv"
go run "$P/darwin-bulk.go" > "$L/darwin-bulk.csv"
```

## 行为差分与故障

```sh
TOSUB2_HISTORY_CAPACITY=1 go test -race -json -count=1 -timeout=20m -run '^TestRunHistory(OversizePageTransitions|WorkingSet|InteriorOrder)$' ./internal/replenish > "$L/boundary.json"
TOSUB2_HISTORY_MATRIX=1 go test -json -count=1 -timeout=2h -run '^TestRunHistoryCapacityMatrix$' ./internal/replenish > "$L/matrix.json"
python3 -B "$D/test-counts.py" boundary="$L/boundary.json" matrix="$L/matrix.json"
python3 -B "$D/capacity-evidence.py" "$L/matrix.json" "$L/boundary.json" "$L/capacity"
python3 -B "$D/history-sequence.py" "$L/opening"
python3 -B "$D/access.py" "$L/opening"
python3 -B "$D/dense-access.py" "$L/opening"
python3 -B "$D/io-counts.py" "$L/opening"
python3 -B "$D/variants.py"
python3 -B "$D/trash-boundary.py"
python3 -B "$P/commit-boundary.py"
python3 -B "$P/compatibility.py" "$L/opening"
python3 -B "$P/http-equality.py" "$L/opening"
python3 -B "$P/live-heap.py" "$L/opening"
python3 -B "$D/check-rollback.py"
go run "$D/commit-sites.go" "$L/opening"
(cd -P "$L/opening" && go list -json ./...) > "$L/before.json"
go list -json ./... > "$L/after.json"
python3 -B "$D/dependencies.py" "$L/before.json" "$L/after.json"
```

容量矩阵对照 fullHistory 的逐字段结果，按每页 100 条读完全部记录，另查 15 条的前两页、末页和越界页。脚本从编号可被 401 与 373 整除这一夹具规则独立验算归属行数，去掉同时命中的交集。缺可靠版本的实验仅用于验证退路，Darwin 文件属性和访问计数探针依赖本机系统调用布局。模拟回退和交叉编译不能证明其他操作系统的原生行为。

## 仓库指定验证

下列命令沿用开头的测试环境。竞态和浏览器用例额外启用 -json，只为清点真正运行的测试与导出数值。test-counts.py 分别记录顶层和子测试。普通和竞态全仓测试默认跳过依赖外部条件的项目。Chrome、容量矩阵和各项故障注入有单独的执行记录。

```sh
go test -race -count=1 -timeout=10m -json -run '^Test(RunHistory|RunCommit|ReadWithInfo|PublicInventoryList|Metadata(Block|Commit|Projection|Log)|RestoreV2|RestoreFailureSurvives|RestoreUncertainty|RestoreChecksEvery|Trash(DurabilityUncertain|RestoreAndPurgeReject|PurgeFinalCommit)|JSONUpdate|AtomicTemporaryFile|Shutdown|Maintenance|OfflineMaintenance|PublicAccounts|AccountSnapshots|AccountSelectionCompact|Frontend(AccountRowLocal|AccountPolling|Polling|Maintenance)|ConsoleClose)' ./internal/replenish ./internal/jobs ./internal/console ./internal/store ./internal/inventory ./internal/maintenance > "$L/target.json"
python3 -B "$D/test-counts.py" target="$L/target.json" > "$L/target.csv"
go test -run '^$' -bench '^BenchmarkLocalRunHistoryPage$/^rows-10000$' -benchmem -benchtime=40x -count=5 ./internal/replenish
go test -run '^$' -bench '^BenchmarkRunHistoryPaths$/^rows-10000$/^(direct|child|miss|deep)$' -benchmem -benchtime=40x -count=5 ./internal/replenish
go test -run '^$' -bench '^BenchmarkLocalRunHistoryHTTP$/^rows-10000$' -benchmem -benchtime=40x -count=5 ./internal/console
go test -run '^$' -bench '^Benchmark(ScaleMetadataCommit|MetadataCommitLockWait)$/^accounts-1000$/^(logs|readers)-20$' -benchmem -benchtime=40x -count=5 ./internal/jobs
go test -list '^TestFrontend.*InBrowser$' ./internal/console
go test -count=1 -v -json -timeout=20m -run '^TestFrontend(CompactAccountPolling|Inventory|ProtectedSettings|JobLogProgress)InBrowser$' ./internal/console -args -upload-browser "$BROWSER_BIN" > "$L/chrome.json"
go test -count=5 -v -json -timeout=10m -run '^TestFrontendLocalReadTimingInBrowser$' ./internal/console -args -upload-browser "$BROWSER_BIN" > "$L/timing.json"
go test -count=1 -v -json -timeout=20m -run '^TestFrontend(AccountCommands|AccountVisibility|AccountReturn|InventoryManualProgress|InventoryPolicy|InventoryProtocol|InventoryRemoval|InventoryReimport)InBrowser$' ./internal/console -args -upload-browser "$BROWSER_BIN" > "$L/pages.json"
python3 -B "$D/browser-evidence.py" "$L" "$L/chrome-details"
python3 -B "$D/test-counts.py" chrome="$L/chrome.json" timing="$L/timing.json" pages="$L/pages.json" > "$L/browser.csv"
go test -json -count=1 -timeout=15m ./... > "$L/all.json"
go test -json -race -count=1 -timeout=20m ./... > "$L/race.json"
python3 -B "$D/test-counts.py" all="$L/all.json" race="$L/race.json" > "$L/whole.csv"
git diff --check
git diff --cached --check
./scripts/verify.sh
```

本轮修改了前端，在保存两处原资源并记录哈希后运行 make frontend，随后运行 go run ./cmd/build-web -check。复核生成结果只需要 -check。若要重建，请先保护当前版本的两处产物，使用独立副本运行 make frontend。只做回退预演时使用 [分组说明](rollback.md) 中不带 --apply 的命令。[验证记录](validation.md)列出分组结果。

无 cgo 复核只使用本机离线可用的工具链。下段为两版原生测试加六个编译目标，命令行和八份测试产物写入临时目录。交叉编译步骤不执行异平台文件。

```sh
for toolchain in go1.26.10 go1.27.4
do
  GOTOOLCHAIN=$toolchain go version
  GOTOOLCHAIN=$toolchain CGO_ENABLED=0 go test -json -mod=readonly -count=1 -timeout=20m ./... > "$L/$toolchain.json"
  GOTOOLCHAIN=$toolchain CGO_ENABLED=0 go build -mod=readonly -trimpath -o "$L/$toolchain.tosub2" ./cmd/tosub2
  GOTOOLCHAIN=$toolchain CGO_ENABLED=0 go run ./cmd/build-web -check
done
for target in darwin-amd64 darwin-arm64 linux-amd64 linux-arm64 windows-amd64 windows-arm64
do
  mkdir "$L/$target"
  GOOS=${target%-*} GOARCH=${target#*-} CGO_ENABLED=0 go build -mod=readonly -trimpath -o "$L/$target/tosub2" ./cmd/tosub2
  GOOS=${target%-*} GOARCH=${target#*-} CGO_ENABLED=0 go test -mod=readonly -buildvcs=false -c -o "$L/$target/" ./cmd/tosub2 ./internal/replenish ./internal/jobs ./internal/console ./internal/store ./internal/inventory ./internal/maintenance ./internal/privatefile
  file "$L/$target/"*
done
```

## 离线核对已交付数字

只检查同场数据时，下面的只读命令无需启动 Go 或 Chrome。核对脚本检查每对进程的先后、退出状态和样本量，重算主表 P50、P95、每项轮间中位数、范围、倍率和超过 5% 的轮数。资源诊断单独对照进程输出。它没有保存用作主测的原始延迟，不能以该组的分位数替代主测。测试原始输出包含临时环境细节，只导出必要的数值、阶段和测试名。

```sh
D=docs/optimization-100x/implementation-2026-12-16
python3 -B "$D/audit-evidence.py" "$D/evidence/measurements"
python3 -B "$D/audit-evidence.py" "$D/evidence/trials/measurements"
python3 -B "$D/audit-evidence.py" "$D/evidence/earlier" --earlier
python3 -B "$D/tables.py" "$D/evidence/measurements" | cmp - "$D/measurements.md"
python3 -B "$D/tables.py" "$D/evidence/earlier" --development | cmp - "$D/development.md"
```


## 原型和竞争方案

只在全新的临时目录复制待比较的生产文件。通过差异文件和 Go overlay 构建，原工作树保持只读。projection 的旧侧是每条记录都单独创建临时对象，owners 的旧侧是每位置仅一位候选，pipeline 的新侧是并行流水线。均为候选实验，不能与开工分母混用。时间排序实验从排序存储改造前的独立原像开始。window 只保留前部，packed、numeric、edges 分别比较压缩时间、复用分组位置和保留首尾位置。edges-review 扩大首页、写入和每次重建后跳页样本。edges-interior 对照中间页，promote-interior 以 edges 为旧侧，只比较首次中间页后保留密集排名的代价。每组也可追加 --compile-only 验证两个版本能构建。

```sh
for trial in projection owners pipeline window window-resources packed packed-resources numeric numeric-resources edges edges-resources edges-review edges-interior promote-interior
do
  python3 -B "$D/trial.py" "$trial" "$L/trial-$trial"
  python3 -B "$D/report.py" "$L/report-$trial" "$trial=$L/trial-$trial"
done
```


[同一份变更](paired-write.py) 使用三进程，每次只有一位写者发布，两个读者逐次轮换先后。每轮先创建 16,385 个相同分布的文件，各自预热一次，随后读者在每次发布后各读一次。整页字段在计时结束后验证。每种变化均有 9 轮、1,080 次写入和 2,160 次读回。写入为共用的绝对数，不存在两个写入版本。该实验专门复查两种索引对同一变更的反应，不替代独立目录的成本。

```sh
python3 -B "$D/paired-write.py" > "$L/paired-write.jsonl"
python3 -B "$D/publication-report.py" "$L/paired-write.jsonl" > "$L/publication.csv"
```

顺序核对版本把复查扩大到 13×160。中间页单独对照完整词法重排与按需复用。retirement 用临时测试编译统计两位既有调度者中 ticker 的创建和停止，持续读写时暂停真实调度动作，测试每轮对服务连续关闭三次。只记录数值。

```sh
python3 -B "$D/paired-write.py" --stream > "$L/paired-stream.jsonl"
python3 -B "$D/publication-report.py" "$L/paired-stream.jsonl" > "$L/stream.csv"
python3 -B "$D/paired-reader.py" "$L/opening" --interior > "$L/paired-interior.jsonl"
python3 -B "$D/diagnostics.py" "$L/interior.csv" interior="$L/paired-interior.jsonl"
python3 -B "$D/retirement.py" "$L/opening" > "$L/retirement.csv"
```
