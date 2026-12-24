# 首次失流与两目标并列

[逐次计数](counts.csv) · [源文件摘要](sources.json) · [原稀疏版](sparse.txt) · [全分段](spans.txt) · [仅单目标新增分段](single.txt)

三种实现、两个组大小、追加前后各四种查询，共核对 48 页。全部返回内容与独立构造的时间排序一致。下表只计挑选排名时读取的正文。每一项双目标结果都包括恰好覆盖两条并列、仅取左端、仅取右端的三个独立查询，表中给出每一次的读取量。最终取回页内正文另计，每个结果只取一次。

| 时间容量 | 页面 | 组内去重 | 预存所有边界 | 仅单目标用新增边界 |
|---|---|---:|---:|---:|
| 超限前 | 全部 | 0 | 0 | 0 |
| 首个缺流组 32 条 | 单目标 | 32 | 1 | 1 |
| 首个缺流组 32 条 | 双目标并列 | 32 | 33 | 32 |
| 首个缺流组 4,089 条 | 单目标 | 4,089 | 4,089 | 4,089 |
| 首个缺流组 4,089 条 | 双目标并列 | 4,089 | 8,178 | 4,089 |

按 64 位结构容量计算，上述原稀疏路径没有保存分段。后两版会留一份 8,192 B 的完整结构，包含 128 组各 32 B 和 64 段各 64 B。32 行的首次超限另需 25 B 标签，4,089 行不能添加标签。这里的差额不同于将已有 32 段增至 64 段的 2,048 B 段头差额。

大组无法在 512 B 内给每个位置留出一位。全分段试验先开整组找出候选，发现跨目标并列后为保证原排序再次读了整组。限制新分段的适用范围后，合并页沿原入口读取一次。这个检查防止新增的重复读取。它没有消除原本就可能发生的并列回放。

### 两次独立的竞态验证

[完整边界测试](expanded.txt)通过 22 个顶层用例，连同子测试共 43 项。扩大组大小的回归版本加上[单目标标志校验](single-policy-test.patch)，要求首次超限前后都保留这个选择，翻转该位时索引摘要必须失效。该次并发检查不使用计数器。

[常规回归](regular.txt)通过 16 个顶层用例，连同子测试共 19 项。[较小的测试差异](light.patch)复用原来已准备的 620 和 509 条合成记录，独立复制时间流表来制造普通组容量不足，调用实际的增量插入。它复查标志、旧摘要、并列边界和排序次序，不再为普通测试另写 4,089 份文件。原来两次为比较合并结果而建立的完整排序参照只需建立一次。真实容量和正文次数仍用前面的独立实验覆盖。[两次验证的文件摘要](race-files.json)列出两个测试变体。

按[复现说明](../../probes/README.md)建立隔离环境，用 `--with-trials` 还原第 46 版。从项目根创建单独的副本，输入路径采用绝对路径。以下命令只改写此副本。完整回归用例只出现在第一轮中。

~~~sh
set -eu
X="$D/experiments/history-span-pair"
B=$(mktemp -d "$OUT/range-tests.XXXXXXXX")
cp -R "$OUT/pair/stage46/." "$B/"
cd "$B"
patch -s -p1 < "$D/experiments/history-spans/sparse.patch"
patch -s -p1 < "$D/experiments/history-spans/mixed-density.patch"
patch -s -p1 < "$D/experiments/history-single-spans/single-spans.patch"
F=internal/replenish/run_span_pair_test.go
test ! -e "$F"
cp "$X/run_span_pair_test.gotxt" "$F"
patch -s -p1 < "$X/single-policy-test.patch"
gofmt -w "$F"
TOSUB2_HISTORY_CAPACITY=1 go test -mod=readonly -race -count=1 -v \
  -run '^TestRunHistory(FirstLossAcrossTargets|Range|PartialOrder|CombinedUsesValidatedTargetOrders|BudgetAndUnretainedGroups|OversizePageTransitions|LargeHeadUsesTraversalPositions|StreamOrder|EqualTimes|EdgeOrder|ConcurrentReadersAndReplacement|Fallback|RechecksSelectionBeforeProjection)' ./internal/replenish
mv "$F" "$B/expanded.gotxt"
patch -s -p1 < "$X/light.patch"
go test -mod=readonly -race -count=1 -v \
  -run '^TestRunHistory(Range|PartialOrder|EqualTimes|CombinedUsesValidatedTargetOrders|BudgetAndUnretainedGroups|Fallback|ConcurrentReadersAndReplacement)' ./internal/replenish
~~~

`run_span_pair_test.gotxt` 是可脱离计数器使用的回归测试。它从两个目标的时间序列构造已验证分组，走真实刷新、排序、增量追加、分页和最终正文读取。在可复用版本和未失流组中使用合成元数据。仅把可能进入回放的组及 CPA 同时刻记录写入测试临时目录。它不测目录版本判定、读取闸门、稳定发布或整条 HTTP 路径。

每个分组的时间都在同一秒且纳秒非零。初始 39,219 行、128 个非空组，共用 `39219 * 5 + 128 * 4 = 196607` 字节。只剩 1 字节，追加一个严格较新的时刻会让第 0 组第一次没有时间流。分别试验追加后 32 行和 4,089 行，其中后者超过位置标签容量。每个阶段查询该时刻所在的单目标页和双目标页，并让并列记录分列页边或出现在同页。独立参照按目标、文件名顺序输入与现有全扫描相同的时间排序。

## 串行对照

沿用[主报告](../../probes/README.md)的 `D` 和 `OUT`。以恢复的第 46 版源码和相同离线 Go 环境执行，三份补丁按下面的相对位置保留。输出目录需为新建空目录。准备阶段只在输出目录生成覆盖文件，不会原地修改源文件。命令采用 POSIX shell 语法。

~~~sh
set -eu
X="$D/experiments/history-span-pair"
O=$(mktemp -d "$OUT/verify.XXXXXXXX")
python3 -B "$X/prepare.py" "$OUT/pair/stage46" "$O" sparse spans single
cd "$OUT/pair/stage46"
for v in sparse spans single; do
    PAIR_VARIANT="$v" GOWORK=off GOPROXY=off go test -mod=readonly \
        -overlay="$O/$v/overlay.json" -run '^TestRunHistoryFirstLossAcrossTargets$' \
        -count=1 -v ./internal/replenish > "$O/$v.log" 2>&1 || { cat "$O/$v.log"; exit 1; }
    cat "$O/$v.log"
done
~~~

| 名称 | 在 stage46 上按顺序应用的补丁 |
|---|---|
| sparse | `history-spans/sparse.patch` |
| spans | `history-spans/sparse.patch`、`history-full-spans/full-spans.patch` |
| single | `history-spans/sparse.patch`、`history-single-spans/single-spans.patch` |

对照额外在隔离覆盖文件的 `readJournal` 成功返回前按目标和编号计数，按选序和最终正文独立重置。日志中 `PAIR` 的 `ordered` 是排序阶段所有成功正文读取，`unique` 是不同文件数，`repeated` 是重复次数。每个 `BODIES` 是最终页重新取回的正文数，应当恰好逐个匹配页内结果。两阶段可能读取同一文件，不能把它们的重复口径混在一起。计数只反映成功的正文解码，不是物理磁盘读数或全部系统调用。计数器只适用于本条串行测试，禁止用于运行服务或并行测试。

## 逐请求断言

* 时间流完整时，三版选序均应读取 0 份正文。
* 首次失流后，单目标小组可从整组读缩为候选读取。超密组无法缩小，仍读 4,089 份。
* 双目标并列时，原版和单目标保护版应只回放一次缺流组。全分段候选将先选择候选，再为复现完整并列顺序又读取一次。超密组出现整组重读，小组出现部分重读。对照中 `spans` 要求明确捕获这个反例。
