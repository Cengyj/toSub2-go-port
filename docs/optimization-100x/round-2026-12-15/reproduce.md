# 在隔离副本上复算与回退

所有命令从候选版仓库根目录开始。只用本机缓存的 Go 依赖、临时目录、内存保护器、回环服务和独立浏览器配置。没有服务启动、迁移或发布步骤。Python 仅用于复算、诊断覆盖层和回退工具，交付程序及前端构建仍是 Go。先保留自己的后续修改。

## 直接复算本轮表格

```sh
d="$PWD/docs/optimization-100x/round-2026-12-15"
python3 "$d/check-evidence.py"
```

脚本重算所有配对 CSV，检查主表的用例名、每版轮数和样本数，断言主场景锁定 200 个旧版样本、600 个交付版样本。此外核对分组的工作量、文件访问、内存曲线、公开响应摘要和逐项测试结果。复跑任一测试组时，可用 `python3 "$d/test-events.py" group=PATH_TO_GO_TEST_JSON` 仅导出顶层测试名和状态，不记录子测试参数或日志正文。只复算主表时也可运行

```sh
tmp=$(mktemp -d)
python3 "$d/summary.py" "$d/evidence/current.json" "$d/evidence/initial-history.txt" > "$tmp/current.csv"
cmp "$d/evidence/current.csv" "$tmp/current.csv"
```

每个 JSON 以原始文件名为键，保留运行环境、先后次序及每轮的标准输出。Go 基准保留每轮指标，Chrome 还保留各次微秒样本。资源行的轮数指生命周期数，采样峰值是整组一次观测。CSV 的 `locked` 使用最先锁定的五轮读数，`main` 使用同期交替的旧版。除吞吐量外，此处的倍率均为旧值除以新值。吞吐量由每轮 `1e9 / ns/op` 得到，再以新值中位数除以旧值中位数。零值不算倍数。最后一列记录配对中超过 5% 的劣化次数，空白表示无配对或无有效分母。不同工作负载、不同响应模式之间不计算倍数。

## 重建开工源码

[changes.json](changes.json) 记录本轮涉及的源文件和生成物的开工、交付 SHA-256。它不以 Git HEAD 为基线。[rollback.patch](rollback.patch) 只含原有源码上的反向修改。新增文件、同名旧源码及生成物分别处理。工具会检查路径和内容，任一受影响文件被后续编辑就拒绝覆盖。请在静止的开发副本中运行，避免和编辑器、构建或自动文件同步竞争。

```sh
export GOPROXY=off GOTELEMETRY=off PYTHONDONTWRITEBYTECODE=1
d="$PWD/docs/optimization-100x/round-2026-12-15"
tmp=$(mktemp -d)
python3 "$d/replay.py" baseline "$tmp/original"
python3 "$d/replay.py" bench "$tmp/old"
python3 "$d/replay.py" before-buffer "$tmp/before-buffer"
python3 "$d/compatibility.py" "$tmp/original"
python3 "$d/http-equality.py" "$tmp/old"
python3 "$d/history-sequence.py" "$tmp/old"
python3 "$d/commit-boundary.py"
```

`baseline` 在新目录里恢复开工时的 cmd、internal、web、scripts、构建文件及两份旧前端，排除版本库、运行目录和系统生成的目录属性文件。`bench` 另带双方共用的测试夹具和真实时钟选项。另有 `before-buffer` 用[库存缓冲反向补丁](before-list-buffer.patch)在新目录中复原加入最后一次库存优化之前的源码，保留其他优化。三者都不写工作树。只在全新的临时目录上应用零上下文补丁，需要复原旧前端时用 `make frontend` 重建，两种前端都经过 `go run ./cmd/build-web -check` 校验。原始工作树已包含用户的增删、未跟踪源码和生成物，另检出的 HEAD 无法重现实验。

`compatibility.py` 只打开新建的临时合成 v2 文件。每次恢复后检查两个任务、历史、回收站、无调度和上一次保存的日期，再正常同步写入。新旧进程交替四次。`http-equality.py` 对 28 个固定的公开读取请求核对状态、no-store、响应长度及 SHA-256，输出只有序号、状态、字节数和摘要。另用 history-sequence.py 在两版独立临时目录依次跑同一种子 20261215 的 96 步增删改与 6 次重启，按生产接口请求两个目标和合并范围。每次逐字段比较全扫描结果，并将全部页和总数连同查询参数计算摘要。在原生支持索引的构建上，再用临时 Go 覆盖层单独选用便携枚举，以及枚举第一项后返回不支持错误的分支。四种读取结果必须相同。这两组仍运行在本机文件系统上，不能代替异平台原生验证。此项开启竞态检测，不用于计时。

[同一脚本](history-sequence.py)还对每个读取分支单独构造一份已结束、结果未知的本地历史，使用仅提供公开元数据的 Repository。预热两次后，依次替换合成的核对记录，覆盖匹配、五种身份或版本不符、不同确认结果、损坏、修复和服务重建。每步都在单目标与合并范围内各发起一次列表和一次主编号查询。脚本核对原始日志字节不变、返回值逐字段正确，并对调用方修改过的切片再次读取。导出内容只有阶段计数和摘要。

[提交阶段实验](commit-boundary.py)使用临时 Go 覆盖层，仅对测试新建的某一个 Store 注入故障。分别让本地到期时间编辑遇到取消、短写、磁盘满、文件同步失败、重命名失败、目录同步失败和确认成功。七组各运行三次，启用竞态检测并指定种子 20261215。观察 HTTP 状态、错误链、内存、可见文件和新 Manager 的恢复结果。重启输入来自关停前的逐字节副本，不包含退出时可能增加的同步。再提交一个新日期及它的重复请求，核对只发生一次替换，再从文件恢复。程序不打开实际服务，不执行账号任务。临时测试中每次同步只记录尝试次数，结果以错误链为准。

## 在同一台机器上重新计时

只运行列表读取夹具和临时文件写入基准。停止其他基准、竞态检查与剖析。使用同一个 Go 版本、磁盘、Chrome 路径、CPU 设置和构建参数。浏览器通过本地夹具使用临时用户目录、模拟钥匙串、仅回环地址和禁用后台联网的开关。不要传真实配置、生产数据目录或个人浏览器目录。

```sh
export BASELINE="$tmp/old"
export BROWSER='/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'
(cd "$BASELINE" && go test -run '^$' -bench '^BenchmarkLocalRunHistoryPage$' -benchmem -benchtime=40x -count=5 ./internal/replenish) > "$tmp/initial.txt"
RESULTS="$tmp/full" "$d/compare.sh"
RESULTS="$tmp/extra" "$d/compare.sh" extend-main
python3 "$d/archive.py" "$tmp/full" "$tmp/extra" > "$tmp/paired.json"
python3 "$d/summary.py" "$tmp/paired.json" "$tmp/initial.txt" > "$tmp/paired.csv"
for group in review-variance review-publication review-transport review-transfer review-ui review-small review-lookup review-resolution review-commit review-recovery review-restart review-guard review-cold review-first review-query; do
  RESULTS="$tmp/$group" "$d/compare.sh" "$group"
  python3 "$d/summary.py" "$tmp/$group" > "$tmp/$group.csv"
done
```

原实验在开始编辑前用 Go overlay 加载仓库附录，代码与 [run_history_benchmark_test.go](../../../internal/replenish/run_history_benchmark_test.go) 一致。数据按固定序号和秒生成，不使用随机分布。两棵树分别编译同样的测试二进制，`-buildvcs=false`。同组奇数轮旧→新，偶数轮新→旧。扩展轮从 8 开始，保留全部 15 轮。初次候选和中途反例保留在独立文件，不能替代交付版读数。复查计入独立样本组。定时阶段保持脚本和源代码静止，不修改正在执行的脚本。

- 每轮预热一次，服务主场景检查每次返回的总数、15 条记录的顺序、目标和结果码。页大小、响应类型和校验都不变。P50 取零基下标 `n/2`，P95 取 `floor((n-1)*.95)`。20 人锁等待沿用已有最近秩公式 `ceil(.95*n)-1`。先算各轮，再取中位数与最小至最大范围。基准短轮的分位点易受噪声影响。
- 深页、子编号、未命中、发布和重建用另一套同规模数据，在最早记录加一个合成子编号。重启为同一磁盘上重建 Service 后第一次读取，另报初始化和关闭。未清空操作系统页缓存。刚写入和并发读写的读写计时分列，B/op 和吞吐量按整次组合操作统计。并发每次为四个读者、一名写者。
- 历史 HTTP 使用真实回环客户端，计时从发起请求到读完并关闭响应体，逐次断言置于 HTTP 测量之外。账号 HTTP 使用仓库现有的 Handler 和 ResponseRecorder，包含请求构造与 JSON 编码。GET 返回 20 行及跨页索引，POST 匹配固定两项。响应字节指实体长度，排除传输头。另有 `review-transport` 为三种规模分别建立真实回环连接，在客户端 Read 返回处计入 HTTP/1.1 响应头、正文和分块开销，排除请求方向、TCP/IP 与 TLS。每种形状先校验全索引和行顺序，再在每次计时后核对完整响应 SHA-256 和固定传输大小。该组的分配包含客户端读取，不能和只使用 ResponseRecorder 的服务端基准互比。
- Chrome 使用生产 React 构建、实际组件和 Hook。历史从 fetch 前计至动画帧确认刷新已结束、按钮可用且行可见，首次加载另列。账号从 fetch 计到布局提交，解析段含读完响应体，渲染段从解析完成到布局提交，选中从点击到按钮对应状态提交。真实时钟受帧粒度和浏览器计时精度影响。每轮额外检查展开、翻页、失败和修复。历史有 44 次读取，账号有 41 次读取，没有额外后台轮询。这项测量不含打开浏览器、登录或导航到页面。
- 资源组独立运行。每版五轮，各 40 读、8 写、两次 Start、三次 Close。按次读完采 HeapAlloc 峰值，预热、稳态与关闭后做两次 GC 采样，同时记录 HeapInuse、goroutine 和打开描述符。数值不等同于 RSS 或操作中的瞬时最高值。元数据 retained-B 为首次同步提交前后 GC 后堆的差值。

## 诊断与反例

```sh
for root in "$BASELINE" "$PWD"; do
  (cd "$root" && python3 "$d/access.py")
  (cd "$root" && python3 "$d/stages.py")
  (cd "$root" && python3 "$d/history-cost.py")
done
python3 "$d/live-heap.py" "$BASELINE"
# macOS 或 Linux 上，强制选择无可靠文件版本时的重读分支
export PYTHONDONTWRITEBYTECODE=1
python3 "$d/portable-cost.py" "$BASELINE" "$tmp/no-versions-current" > "$tmp/no-versions-current.txt"
python3 "$d/portable-cost.py" "$BASELINE" "$tmp/no-versions-current-review" --review > "$tmp/no-versions-current-review.txt"
python3 "$d/portable-cost.py" "$BASELINE" "$tmp/no-versions-small" --review-small > "$tmp/no-versions-small.txt"
# 以下各组单独复原最后一项优化之前的对照端
(
  cd "$tmp/before-buffer" || exit 1
  python3 "$d/portable-cost.py" "$BASELINE" "$tmp/no-versions" > "$tmp/no-versions.txt"
  python3 "$d/portable-cost.py" "$BASELINE" "$tmp/no-versions-review" --review > "$tmp/no-versions-review.txt"
  python3 "$d/fallback-digest.py" "$BASELINE" "$tmp/fallback-digest" > "$tmp/fallback-digest.txt"
  python3 "$d/fallback-digest.py" "$BASELINE" "$tmp/fallback-buffer" --buffer > "$tmp/fallback-buffer.txt"
  python3 "$d/inventory-reopen.py" "$tmp/inventory-buffer" > "$tmp/inventory-buffer.txt"
  python3 "$d/inventory-reopen.py" "$tmp/inventory-buffer-review" > "$tmp/inventory-buffer-review.txt"
  python3 "$d/inventory-reopen.py" "$tmp/inventory-medium" --medium > "$tmp/inventory-medium.txt"
)
for group in no-versions-current no-versions-current-review no-versions-small no-versions no-versions-review fallback-digest fallback-buffer inventory-buffer inventory-buffer-review inventory-medium; do
  python3 "$d/archive.py" "$tmp/$group" > "$tmp/$group.json"
  python3 "$d/summary.py" "$tmp/$group.json" > "$tmp/$group.csv"
done
# 只在 macOS 上运行本地目录通知和批量属性对照
go run "$d/directory-events.go"
go run "$d/darwin-bulk.go"
go run "$d/darwin-stat.go"
go run "$d/darwin-resume.go"
python3 "$d/darwin-overlap.py" "$tmp/overlap"
python3 "$d/darwin-overlap.py" "$tmp/overlap-extended" --extended
python3 "$d/darwin-overlap.py" "$tmp/overlap-large" --large
for group in overlap overlap-extended overlap-large; do
  python3 "$d/summary.py" "$tmp/$group" > "$tmp/$group.csv"
done
```

这些程序只在临时目录写 Go 覆盖层。对用目录别名进入的临时副本，脚本把传给 Go 的 PWD 统一为实际工作路径，确保覆盖层文件与包路径相同。基准名未匹配会终止计时。文件访问计数为生产调用点的实际打开、Lstat、路径 Stat、已开文件 Stat、权限校验、ReadDir、批量系统调用和完整读取数（含本次请求的缓冲读取），不等于设备物理 I/O。每版分别构造 100、1,000、10,000 条。每个场景记录一次完整调用，子编号样本在新增和重建样本之后，含一份额外日志。阶段耗时内嵌，尤其投影内含比较与复制，不能相加当作总耗时。独立的版本遍历、轻量排序和响应编码只用于定位。目录通知实验使用已有文件同尺寸原地写并还原时间，再用原子替换作阳性对照。批量属性对照在同一个临时目录准备 10,000 个合成文件，轮换五种掩码或缓冲区组合，各执行 5 × 40 次。计时包含打开、批量系统调用、边界检查、计数与关闭，不含生产页面排序和正文验证。

[完整重读实验](portable-cost.py)先用临时 Go 覆盖层令交付版的 historyVersions 为 false，并使用 version_other.go 中返回空版本的实现。文件打开、权限检查、IO 和目录仍使用本机实现。交付版跑 9 个行为测试各两次，缓冲前的对照版本跑 7 个各两次，均开启竞态检测，再用 access.py 独立计数。最后编译无竞态检测、无计数的计时程序，每个规模 5 轮，每轮 40 次。history 和 list 两组将开工版与强制重读的交付版配对。both 组再令开工版的库存查找始终未命中且不存入缓存，对照两版都完整重读时的成本。三组独立标识，均不纳入原生热读主表。此方法不能模拟原生 Windows 的文件权限、磁盘或系统调用成本。

用 `--review` 将双方都重读的万条库存组单独扩到 7 轮、每轮 100 次。`--review-small` 将双方都重读的 100 条历史和库存分成两项，各跑 7 轮、每轮 500 次。另用[内容摘要实验](fallback-digest.py)比较加入请求内缓冲前的两种重读方式。旧端为完整重读，新端只在完整重读、验证权限并且文件 SHA-256 相同时复用已有公开投影。每端先用竞态检测运行两项列表测试各三次，再核对实际文件访问。每端五轮，每次计时前另起进程建立 10,000 项固定集合，分别在读前、一次读后、再读八次及释放 Repository 后强制两次 GC 采样。此时不写记录、不测延迟。计时进程使用每轮 40 次的原列表夹具。该实验仅测公开列表，不验证其他业务动作的可用性。

同一程序的 `--buffer` 选项改测扫描期间复用读取空间，保持每次打开、权限校验和完整读取。[原生库存对照](inventory-reopen.py)在 `before-buffer` 副本上，使用临时覆盖层加载交付版的一份 repository.go，旧端和新端共用相同夹具。新端只在 List 中创建和复用缓冲。两端各有 6 次竞态测试，另起进程预热一次，逐次核对计数、筛选、排序、每页 25 行的上限和公开字段。cold 每次重新创建 Repository，5 轮各 40 次。warm 和 filtered 保留读取器，各 7 轮每轮 120 次。完整重复一组，分别保留两批结果。以 `--medium` 独立扩测 1,000 条冷读，共 11 轮每轮 200 次。所有实验进程在本机临时目录独立串行运行。

[并行属性实验](darwin-stat.go)在独占时段另建 10,000 个同尺寸文件。先核对同名改写并还原 mtime、chmod、原子替换，再把已知名称和打开的目录交给 1、2、4、8、12 个读者。每轮轮换先后顺序，预热一次后计时 40 次，共五轮。每次只对已知名称执行相对目录的 fstatat 并核对类型、权限、设备、inode、大小、mtime 和 ctime。进程 CPU 为每轮 40 次的用户态和内核态总和，分配统计为相同轮次的运行时计数差额。没有发现新名称、校验正文、排序或投影，因此这组只能评估一种候选读取办法的成本，不能计入业务提速。

[目录位置实验](darwin-resume.go)先用单个描述符连续枚举，再用新描述符从头枚举并逐批核对两个结果。随后在没有写入的同一目录里，将上一次枚举的每批起始位置分别用于一个新描述符，连同 EOF 各重试三轮。程序只输出数量、匹配数、重复及缺失项，不输出文件名。这是用于否定一种捷径的诊断，不用于计时。

[双缓冲实验](darwin-overlap.py)仅在临时覆盖层替换 Darwin 的目录读取循环。顺序处理的交付版在该组称为 old，临时变体称为 new。每次只打开一个目录，两个 32 KiB 缓冲区轮换，工作协程顺序读取下一批，调用者验证上一批。无论结果、取消或失败，都在关闭描述符前等待读取者退出。测试先以 `-race -count=2 -shuffle=20261215` 跑历史用例，再分别编译去掉竞态检测的计时程序。在热读循环两端用 getrusage 取用户态和内核态 CPU 时间差。两端都增加相同的计数，未修改主测夹具或主表。三种模式依次为每规模 7 × 120、9 × 400 和仅万条 11 × 600。前两种另测写后读、四读一写和五轮启停。这个实验与开工分母独立。

剖析在独立进程中完成。示例为交付版历史。把 `-benchtime` 换为 25x 在旧树复做旧剖析，账号紧凑 GET 采用 120x，单条元数据提交采用 50x。剖析会捕获准备和清理过程，用函数累计量定位瓶颈，不使用其跑分计算提速。

```sh
go test -run '^$' -bench '^BenchmarkLocalRunHistoryPage$/^rows-10000$' -benchmem -benchtime=300x \
  -o "$tmp/history.test" -cpuprofile="$tmp/history.cpu" -memprofile="$tmp/history.mem" ./internal/replenish
for kind in cpu mem; do
  go tool pprof -top -cum -nodecount=75 "$tmp/history.test" "$tmp/history.$kind"
  go tool pprof -list 'replenish.walkRunFiles$' "$tmp/history.test" "$tmp/history.$kind"
done
```

## 需要实际撤回时

程序数据格式没有改变，不做数据逆迁移。先停止使用该开发副本的构建或写入，核对未确认的操作，保留当前完整数据和程序备份。**有显式空邮箱的本地任务、损坏元数据或未核实的替换时，先保留恢复保护，避免直接启动开工旧程序。** 它会跳过某些记录，且缺少失败后写入屏障。仅在合成副本验证了普通 v2 任务与回收站往返。不要用旧快照覆盖后续已提交数据，也不要自动重放未确认动作。

先用上面的 `baseline` 模式生成可审查的独立旧版。需要撤回工作树时才运行以下命令。备份目录必须不存在且在仓库外。该模式不修改 Git 暂存区、分支、文档或运行数据。

```sh
python3 "$d/replay.py" restore "$tmp/candidate-backup"
go run ./cmd/build-web -check
git diff --check
git diff --cached --check
```

恢复时逐文件核验、先备份，再逐个原子替换并删除本轮新增且内容匹配的文件。多文件切换不是一个原子事务。若中途断电或文件系统报错，保持停机，使用备份和清单逐项核对，只有哈希为 before 或 after 的文件才可按所选版本恢复。遇到第三种内容先保留差异。不要运行仓库级清理。复原后旧版纯 Go 专项和 65 秒回环测试的两个夹具问题也会随之恢复。

若只隔离一项性能优化，优先在新副本内操作。历史可把无编号读取也转到保留的 `scanRuns`，保留请求取消和错误分类。账号可按原 `account_page.go`、`account_selection.go`、`job_projection.go`、`totp_actions.go` 成组回退，JS 仍接受缺失字段的旧索引。行内日期展示可单独恢复原 `accounts.jsx`。库存回退时保留文件版本检查和嵌套值复制。元数据可恢复原 map 投影与 `WriteJSONWithLimit` 的完整同步编码，保留恢复屏障、短写检查、关停错误归属及回收站测试。任何前端源码变化都重新运行 `make frontend` 和 `-check`。
