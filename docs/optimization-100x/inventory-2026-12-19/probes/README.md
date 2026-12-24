# 如何复核凭证管理实验

本目录包含测试用 Go 覆盖层、驱动程序和离线汇总脚本。业务服务不导入这里的代码。所有命令从可信任的完整项目根目录执行。首次复核建议先重算已有数据，重建全部测试数据会在本机创建大量文件并长时间占用磁盘。

## 先离线复算

只核对已存数据时，在项目根目录运行下列命令。需要 Bash、Python 3.9 或以上版本、Git、gzip、cmp、diff。脚本新建私有临时目录，不启动服务、浏览器或 Go 基准。退出时保留复算结果。

~~~bash
bash docs/optimization-100x/inventory-2026-12-19/probes/verify_evidence.sh
~~~

[离线核验脚本](verify_evidence.sh)固定源码清单和两份原始矩阵的摘要，重新生成覆盖清单、指标、逐对顺序、分类表和筛选表。保留缺失进程，只对第 19 版已配齐的四档七步流程另做完整验收。另查进程中断、文件 I/O、浏览器、并发读、调度暂停、选择和小规模分段等档案。未重新计时。摘要用于检查复算输入是否一致，不能证明实验环境或线上表现。

- `coverage.csv` 包含每次进程的版本、规模、轮次、采样起点和二进制摘要。`paired-rounds.csv` 用于识别同轮波动和异常负载。`comparison.csv` 给出每个工作负载、规模和两侧汇总。[第 19 版筛选表](../round19/tables/compare-zh.csv)和[第 47 版筛选表](../round47/tables/compare-zh.csv)按同一口径另标明完整配对、缺轮、仅容量和取样本最大值的分位数。`metrics.csv` 还列出用户态与内核态 CPU、GC 暂停、堆、驻留内存、上下文切换与磁盘计数。
- `network.csv` 记录有显式计数器的请求、正文和模拟远端操作。`browser.csv` 按进程保存 DOM、浏览器子进程与请求数。`capacity.csv` 记录达到原有上限或新增支持的负载。空单元格表示不适用或未测到。正文仅在显式计数的 HTTP、轮询、手动操作、模拟观察和状态编码场景列出。已测的 304 正文为零，未统计传输的服务调用留空。拒绝写入与成功操作之间不计算提速。
- `acceptance.py` 默认要求全部计划进程。`--core-only` 要求四档主流程的 80 个进程齐全。先核对未压缩文件摘要、全部计划项、每侧每包的二进制摘要唯一性、奇偶轮启动次序和单侧容量项，再用每档的 100 个实测纳秒数独立取第 95 项。用两个整数不等式分别判断整轮吞吐及 P95。显示的倍率截断至小数点后六位，未达标的数值不能靠四舍五入过线。
- [顺序与单对敏感性](workflow_sensitivity.py)保持每一对的两个进程完整。对奇偶轮分别计量，再轮流移去一整对，重算剩余 90 轮各侧的吞吐和 P95。只在对应档位十对都齐全后生成。另按各档实测时间计算 100 倍所需的单轮预算和仍需减少的百分比。此处用于识别运行时段波动对结论的影响，不从诊断列选择最快结果。
- [资源反向变化补充筛查](resource_review.md)逐项检查设备读写、GC 和暂停、驻留和活堆、抢占与响应正文。单独列出零基数新增、未测和不适用项。
- `report.py` 校验每个进程应有的指标、采样长度、计数、双目标请求量、回执与上限。对子集也检查同侧同包的二进制摘要及每对进程的启动顺序。开始时刻能识别逆序，不能单独证明串行或对应的源代码。只做局部复算时可指定 `--groups flow --sizes 1000`。用于调试的 `--partial` 允许缺进程，仍拒绝异常行和不完整进程，未配齐的组不参与倍率计算。

测量前清除会影响本地控制台的目标环境覆盖值。只在私有临时目录中运行。正式测试的临时目录在 `/private/tmp/<实验根>/tmp/` 下，每个测量进程再新建子目录。不同位置的路径深度会改变真实目录同步成本。主流程每轮四次提交，本次共 42 次目录同步。根目录每多一级会增加四次，复现时可用[文件操作计数](io/README.md)核对。保持前后两侧同一深度。

## 重建各版源码

使用 macOS、本项目指定的 Go 工具链和已准备好的模块缓存。本次主实验采用 Go 1.27.4、darwin/arm64。完整浏览器组还需本地 Chrome。旧版包含开工时的未提交文件，单独取 Git 提交会产生不同的对照。

下面的源码重建和各组实测命令需使用同一个新的 Bash 会话。后续各节可以按用途单独运行。

~~~bash
set -euo pipefail
umask 077
D="$PWD/docs/optimization-100x/inventory-2026-12-19"
P="$D/probes"
case "$(uname -s)" in
  Darwin) OUT=$(mktemp -d /private/tmp/inventory-validation.XXXXXXXX) ;;
  *) OUT=$(mktemp -d "${TMPDIR:-/tmp}/inventory-validation.XXXXXXXX") ;;
esac
python3 -B "$P/prepare_pair.py" --src "$PWD" --out "$OUT/pair" --round-trip --with-trials
OLD="$OUT/pair/before"
NEW="$OUT/pair/stage19"
IMPORT="$OUT/pair/stage18"
FINAL="$OUT/pair/stage47"
RELEASE="$OUT/pair/after"
SOCKET="${SOCKET:-$HOME/.docker/run/docker.sock}"
# Unset the project's exported settings, including optional native test inputs.
while IFS= read -r name; do
  case "$name" in
    TOSUB2_*|SUB2API_*|CPA_*|AUDIT_*|ONBOARDING_*|CHATGPT_*|AUTH_BASE|PROXY_CONNECTION_RETRY_BASE_MS|CODEX_CLIENT_ID|CODEX_REDIRECT_URI|MAIL_POLL_*|SMS_POLL_*|LUBAN_SMS_*|SMSBOWER_API_BASE) unset -v "$name" ;;
  esac
done < <(compgen -e)
unset GOEXPERIMENT
export GOFLAGS="-p=3" GOWORK=off GOPROXY=off GOTOOLCHAIN=go1.27.4 TZ=UTC GOMAXPROCS=4 GOGC=100
export GOPATH="$(go env GOPATH)" GOMODCACHE="$(go env GOMODCACHE)" GOCACHE="$(go env GOCACHE)"
mkdir -p "$OUT/home" "$OUT/tmp" "$OUT/evidence"
export HOME="$OUT/home" TMPDIR="$OUT/tmp/" XDG_CACHE_HOME="$OUT/home/cache"
CHROME='/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'
~~~

准备脚本只按清单复制文件，拒绝内容不符或符号链接。它在新建的隔离副本执行反向应用，按开工清单逐个核对 SHA-256。附加的 `--round-trip` 会再正向、反向各做一次。原项目和 Git 索引都不会被写入。若源码已继续变化，脚本会报出不匹配的文件，应使用本次交付时的完整副本。压缩补丁覆盖源码、测试、两份前端构建物与四篇操作说明。本报告自身不在清单内。

`--with-trials` 同时复原不同阶段的源码。`OLD` 为开工版，`NEW` 为第 19 版，`FINAL` 为第 47 版，`RELEASE` 为第 48 版即交付树。第 18 版累计导入先启动，期间未改其源码或测量方式。第 17 版用于对照 Darwin 冷读、Linux 读取、状态和日期分组等单项试验。第 16、13 版只作早期隔离试验和规则复核。第 21、29、35 版用于中途界面验证，第 43、44 版为两次空闲工作量对照的实际源码。交付版还包含后端恢复、本地历史和新增的回归测试。请勿把不同轮次的结果作为同一对照累计。

## 性能采集命令

以下为完整计划的重测方法。已归档的第 19 版有 682/744 个进程，第 47 版有 54/744 个进程。第 48 版没有独立四档验收数据。新执行的结果须与本轮档案分开。

驱动使用本地文件锁让两侧紧邻执行，一次只运行一个测试进程。每轮先准备两侧二进制，奇数轮先旧后新，偶数轮先新后旧。预热、建数、清理、测试结束后的强制 GC 计量另有边界。需要模拟低负载时，请在相同机器、卷、目录深度与工具链执行，避免与构建、备份或其他测量重叠。不要将任一输出参数指向现有服务的数据根。

~~~bash
for stage in 47 19; do
  case "$stage" in
    47) src="$FINAL" ;;
    19) src="$NEW" ;;
  esac
  run="$OUT/full$stage"
  test ! -e "$run" && test ! -L "$run" || exit 1
  test ! -e "$OUT/report$stage" && test ! -L "$OUT/report$stage" || exit 1
  python3 -B "$P/matrix.py" --before "$OLD" --after "$src" --out "$run" --list
  python3 -B "$P/matrix.py" --before "$OLD" --after "$src" --out "$run" --lock "$OUT/test.lock" --chrome "$CHROME" --rebuild
  python3 -B "$P/report.py" "$run/runs" "$OUT/report$stage"
  python3 -B "$P/acceptance.py" "$OUT/report$stage" > "$OUT/measured-$stage.json"
  python3 -B "$P/workflow_envelope.py" "$run/runs" > "$OUT/full-volume-$stage.json"
  python3 -B "$P/http_semantics.py" --before "$OLD" --after "$src" --out "$OUT/http$stage"
done
run="$OUT/core48"
report="$OUT/report48"
test ! -e "$run" && test ! -L "$run" || exit 1
test ! -e "$report" && test ! -L "$report" || exit 1
python3 -B "$P/matrix.py" --before "$OLD" --after "$RELEASE" --out "$run" \
  --groups flow --sizes 100,1000,10000,100000 --lock "$OUT/test.lock" --rebuild
python3 -B "$P/report.py" "$run/runs" "$report" --groups flow --sizes 100,1000,10000,100000
python3 -B "$P/acceptance.py" "$report" --core-only > "$OUT/measured-48.json"
python3 -B "$P/workflow_sensitivity.py" "$report/raw.jsonl.gz" > "$OUT/order-48.md"
python3 -B "$P/workflow_envelope.py" "$report/raw.jsonl.gz" > "$OUT/volume-48.json"
python3 -B "$P/http_semantics.py" --before "$OLD" --after "$RELEASE" --out "$OUT/http48"
~~~

仅复测核心工作负载时，按上面第 48 版命令给 `matrix.py` 和 `report.py` 同时增加 `--groups flow --sizes 100,1000,10000,100000`。首次小范围验证可给两者加 `--groups api --sizes 100`。完成一个进程后以原子替换发布其结果，重启时跳过已经存在的文件。运行中断后只有源码、探针和资源条件完全相同时才可继续使用原目录。修改任何一项后应换新目录，`--rebuild` 不会覆盖既有样本。

| 分组 | 一次操作的范围 |
|---|---|
| `flow`、`beyond` | 同一认证 HTTP 客户端发起七次顺序请求，含一次真实本地预览与提交、按号读回和合并历史核对。库存和历史各为表中规模。20 万条为额外压力测试。 |
| `api` | 单独测试首页、带详情的精确搜索、历史、手动上传前读取、完整目标状态、连读、选择回读。回读双方逐项核对，按协议批量或逐个请求。 |
| `stock`、`cold`、`larger` | 混合状态和墓碑的本地仓库。含首末页、多种搜索、单条、全部、目标归属、四路并发组与持久替换后再查。冷读新建仓库，操作系统页缓存未清空。 |
| `contest` | `read.mixed` 每次在四种列表和详情间轮换。`read.interleaved` 同时放行一次真实持久替换和三个查询，各页的计数、版本和内容须一致。随后详情和首页均须读到新版本。一次样本包含这组六项操作。 |
| `runs`、`split`、`init`、`journal` | 服务读取单目标或双目标日志，真实文件名和纳秒时间，按 15 条分页。覆盖中间页、未命中、子操作、追加与替换。`journal` 是 20 万份日志。 |
| `recent`、`body` | 单份运行记录包含 N 条明细，分别测服务结案、直读、最近记录和 HTTP 读取。与 N 份独立日志不同。 |
| `policy`、`calc`、`idle`、`ticks` | 观察与预览服务级计时包含落盘和读回。另测候选生成、CPA 和 Sub2API 统计、提前补充、未到期单次或连续 100 次检查。 |
| `parse`、`repeat`、`stored`、`commit`、`bulk` | 合法批次解析、同号重放、实际导入后重放、异号去重、下载、读取当前材料、持久导入、暂停、启用、删除和重新导入。每批最多 2,000 项，超出部分只做多批解析。 |
| `life` | 通过实际控制台处理器、管理适配器与回环模拟服务，完成双目标选择、导入、启停、下载、删除和恢复、手动操作、结果未知及进程内服务重建。表中规模为选择的项目数。 |
| `guard`、`restore` | 账号任务内存准入和落盘队列恢复分别测量。10 万条标准任务的 256 MiB 限制与凭证库存容量独立。 |
| `bound`、`poll`、`poll-large` | 完整观察的保存和状态读、变化前后 HTTP 轮询。超上限组记录实际失败和受支持的新容量。 |
| `remote`、`remote-limit` | 标准 HTTP/1.1 在独立内存连接上往返，保留原分页、并发和认证检查，统计列表和只读转发。10 万加一应拒绝。结果不含实际 TCP、TLS 或外部等待。 |
| `ui` | 独立 Chrome，真实应用和模拟 API。按生产 React 的挂载、翻页、输入、搜索、复位、选择、打开和关闭手动面板、进入策略、编辑、放弃与返回库存分别计时。 |

## 统计边界

- 最近秩按所有原始样本排序，取第 `ceil(p × N)` 个。少于 20 个样本的 P95、少于 100 个样本的 P99 均等于此次最大值。记录它们便于复核，不据此推断生产环境的尾部概率。
- 每秒操作数等于总样本数除以各轮计时循环耗时之和。CPU 等于进程用户态和内核态之和除以次数，包含并发工作。每次分配是累计分配增量，不能当作峰值。堆是在运行前和循环结束后强制回收的留存量。RSS 高水位包含建数和之前运行的子项，不能把各行相加。
- 物理磁盘读写来自测试进程在计时段两端的系统计数，缓存命中、合并写和延后刷写都会影响它。逻辑读写和目录同步另用 [I/O 覆盖层](io/README.md) 计数，插桩计时与正式结果分开。
- 浏览器记录动作开始至目标控件就绪、至第二次动画帧的两组延迟。挂载始于 React render，不含启动浏览器或 HTML 下载。适配器内部观察和浏览器单步只有延迟，不用倒数推算吞吐。正文长度不包括 HTTP 头与底层链路。虚拟时钟回归只能证明交互结果。
- 倍率按同一规模和同一操作计算。延迟、CPU、分配用旧值除以新值，吞吐用新值除以旧值。分母为零不计算倍率。未给各业务配权，不能把不同项相乘或平均成系统提速。

## 额外验证

- [并发、长循环、重复重建和关闭](soak.md) 使用同一组参数分别测两版。竞态检测单测，不参与速度对比。
- [版本互读和进程中断](compat/interchange.py) 运行 `python3 -B "$P/compat/interchange.py" --before "$OLD" --after "$NEW" --race`。在私有目录由两版分别写入合成快照，并用另一版真实读回。独立子进程在提交边界直接退出，父进程重新创建服务检查可见状态、原号重放和重新导入。仅新版库存用例加竞态插桩。没有模拟硬件断电。
- [恢复时间测量](compat/restart.py) 另编译两份均关闭竞态插桩的测试程序。每侧 20 轮，每轮 11 个退出点。不能把互读测试输出的单次时间混入此表。测量只覆盖子进程退出后重建本地仓库到原号重放核对的区间。
- [HTTP 逐字段核对](http_semantics.py) 在独立覆盖层记录并校验合成响应。离线脚本仅检查正式样本的字节和语义约束，不能从字节数恢复完整响应。
- [Linux 验证](linux_verify.py) 接受 `--src "$FINAL" --socket /path/to/local/docker.sock`。仅使用本地引擎，第 47 版运行五个包，第 48 版增加维护包和两个控制台维护用例，断网、非 root、只读和临时内存卷，不挂载宿主机用户目录。平台测试和开发机的性能数据分列。

## 补充对照与读表

- [控制台与 Chrome 联合测试](browser-http/README.md) 使用真实前端、回环 Go 服务和生产认证，测四档冷启动与连续交互。每档四轮，每轮一位新访客、三轮操作。这里的库存与历史各有 N 条。矩阵里的 ui 使用固定 50 条库存和 N 条模拟观察，计时起点、作用域与本组不同。
- [会话恢复与持久提交](multi-import/README.md) 在一个仓库中按合法批次累计，每个里程碑重开仓库并核对身份与历史。别名同步故障由测试覆盖层在临时目录单独注入。单次提交、仓库累计、HTTP 操作与多批解析不合并统计。
- [算法差分](compat/differential.py) 用 `python3 -B "$P/compat/differential.py" --src "$NEW" --race` 运行。覆盖导入歧义和别名、数量和额度、展示、记录隔离及项目归属。参考函数取自中间第 13 轮重构前的本地算法，使用候选版结构体。它证明该次规则重构在这些输入上的等价性，开工版与完成版另做文件互读及真实 HTTP 对照。
- [反向变化筛查](regressions.md) 检查所有可比的时延、吞吐、CPU、分配字节和次数。先用未舍入值判定，再核对每轮方向及绝对差额。离线表格生成器 `tables.py` 默认拒绝缺进程。仅查看部分记录时使用 `--subset`，未配齐的档位不显示倍率，重复场景和不匹配的计数仍被拒绝。
- [长历史与键盘焦点](../experiments/long-history/README.md)、[目录轮换与任务恢复限制](../experiments/retention/README.md)、[批量目录属性](../experiments/apfs/README.md)、[双缓冲](../experiments/overlap/README.md)和[三客户端错峰](../experiments/http-list-overlap/README.md)各有独立样本与复现命令。不同阶段的局部对照用于方案取舍，不能与开工版配对相乘。
- [观察切片的独占与借用](../experiments/observation-rows/README.md)和[大回执条件请求](../experiments/recent-status/README.md)分别核实单次请求内避免一次大数组复制和重复编码的效果。保留初测偏慢的样本及后续复核。

## 专项运行命令

以下命令沿用源码重建时定义的变量。累计导入按 100 批计划列出命令，本轮未完成该项。请先结束矩阵再逐条运行，或像本次测试一样让其他测试进程在同一把锁之外等待。驱动内部已经使用该锁的命令不可再包一层相同的锁。测量器自行固定调度处理器数量，编译只使用本机模块缓存。

~~~bash
python3 -B "$P/io/paired.py" --before "$OLD" --after "$NEW" --out "$OUT/io" --lock "$OUT/test.lock"
python3 -B "$P/cpu_profile.py" --src "$FINAL" --out "$OUT/profile/delivery" --variant after --size 100000 --samples 10
python3 -B "$P/cpu_profile.py" --src "$OLD" --out "$OUT/profile/before" --variant before --size 100000 --samples 1
python3 -B "$P/cpu_profile.py" --src "$NEW" --out "$OUT/profile/after" --variant after --size 100000 --samples 10
python3 -B "$P/compat/path_reuse.py" --before "$OLD" --after "$NEW"
python3 -B "$P/compat/restart.py" --before "$OLD" --after "$NEW" \
  --output "$OUT/recovery.jsonl" --lock "$OUT/test.lock" --rounds 20
python3 -B "$P/compat/restart_report.py" "$OUT/recovery.jsonl" "$OUT/measured-recovery"
python3 -B "$P/compat/restart.py" --before "$OLD" --after "$OUT/pair/stage46" --output "$OUT/recovery46.jsonl" --lock "$OUT/test.lock" --rounds 20
python3 -B "$P/compat/restart_report.py" "$OUT/recovery46.jsonl" "$OUT/measured-recovery46"
python3 -B "$P/multi-import/paired_import.py" --before "$OLD" --after "$IMPORT" \
  --probes "$P" --lock "$OUT/test.lock" --output-dir "$OUT/cumulative" \
  --target 100000 --batch 1000 --seconds 0 --reserve-mib 4096 --procs 3
python3 -B "$P/multi-import/paired_report.py" "$OUT/cumulative"
python3 -B "$P/multi-import/paired_sensitivity.py" "$OUT/cumulative"
python3 -B "$P/soak.py" --src "$NEW" --variant extended --size 1000 \
  --blocks 240 --cycles 2000 --restarts 300 --stops 300 --output "$OUT/extended.jsonl"
python3 -B "$P/soak.py" --src "$RELEASE" --variant extended48 --size 1000 --blocks 240 --cycles 2000 --restarts 300 --stops 300 --output "$OUT/extended48.jsonl"
python3 -B "$P/browser-http/run.py" --probes "$P" --before "$OLD" --after "$FINAL" --chrome "$CHROME" --sizes 100 1000 10000 100000 --rounds 4 --cycles 3 --out "$OUT/evidence/visit47"
~~~

- [I/O 口径](io/README.md)列出了其他详细计数的复算命令。CPU 采样只用于归因。因开工版单轮耗时很长，两份独立采样的循环次数不同，不据此求倍率。保留函数名和数值，临时测试二进制与原始 pprof 文件随采样目录清理。
- `path_reuse.py` 对开工版要求指定三个断言全失败，对新版本要求全部通过。编译错误、崩溃、竞态报告、测试缺失或其他失败都不能满足断言。
- [交替累计导入](multi-import/paired.md)的校验点及暂停边界与[离线核对](multi-import/paired-report.md)分开。旧格式小试没有单库文件块数。正式测量包含各自目录的逻辑长度和文件块数，不用卷剩余空间差估算单侧写入。另列[次序与单对慢批影响](multi-import/paired-sensitivity.md)。
- 单独复算第 17 版试验时参见 [Darwin 库存](../experiments/cold-read-trial/README.md)、[历史](../experiments/history-cold/README.md)、[Linux](../experiments/linux-read/README.md)、[日期分组](../experiments/date-groups/README.md)。[巡检索引](../experiments/inspection-cap/summary.md)、[缺少观察文件](../experiments/missing-observation/README.md)、[观察切片](../experiments/observation-rows/README.md)各自记录所需版本和对照。

## 工程检查

第 19 版覆盖 10 个相关包及大工作集。第 47 版和第 48 版各自运行工程验证。实际运行范围和跳过项以[工程验证记录](../evidence/validation/README.md)为准。使用 `bash`，测试 HOME 与真实 HOME 隔离。本机 Chrome 仅由项目测试驱动在新配置运行。不要把目录改成现有业务的数据根。Linux 运行命令的 `SOCKET` 在切换 HOME 之前取本机 Docker Unix socket 的绝对路径。没有运行容器的主机仍可独立交叉编译。

~~~bash
cp -R "$NEW" "$OUT/verify19"
cd "$OUT/verify19"
export GOMAXPROCS=3 GOFLAGS="-p=2" TOSUB2_VERIFY_VULN=0
packages=(./internal/{authmaterial,protocol,privatefile,credentials,cpa,jobs,inventory,inventoryremote,replenish,console})
GOTOOLCHAIN=go1.26.10 go test -timeout=45m -count=1 "${packages[@]}"
GOEXPERIMENT=nojsonv2 go test -timeout=45m -count=1 "${packages[@]}"
pattern='^TestFrontend(Inventory.*|ManualUpload|PrivateInfoAndManualResult|ProtectedSettings|JobLogProgress|CompactAccountPolling|Account(Return|Visibility|PageScope))InBrowser$'
go test -count=1 -v -timeout 1h -run "$pattern" ./internal/console -args -upload-browser "$CHROME"
TOSUB2_INVENTORY_SCALE=1 go test -count=1 -v -timeout 2h -run '^TestInventoryScale$' ./internal/inventory
TOSUB2_HISTORY_CAPACITY=1 go test -count=1 -v -timeout 2h -run '^TestRunHistory(WorkingSet|OversizePageTransitions|InteriorOrder)$' ./internal/replenish
for mode in one empty split skew; do
  TOSUB2_HISTORY_MATRIX=1 go test -count=1 -v -timeout 4h -run "^TestRunHistoryCapacityMatrix$/^$mode$" ./internal/replenish
done
cp -R "$FINAL" "$OUT/verify-final"
cd "$OUT/verify-final"
recheck='^Test(UploadCheckpoint.*|Readback.*|InventoryOwnedGrant.*|RunHistory.*|RunRecovery.*|LegacySub2.*|Scheduled.*|CPALostCreate.*|MaintenancePending.*|InterruptedRecovery.*|FrontendInventory.*)$'
GOTOOLCHAIN=go1.26.10 go test -count=1 -timeout 45m -run "$recheck" -skip 'InBrowser' ./internal/inventory ./internal/replenish ./internal/console ./cmd/tosub2
GOEXPERIMENT=nojsonv2 go test -count=1 -timeout 45m -run "$recheck" -skip 'InBrowser' ./internal/inventory ./internal/replenish ./internal/console ./cmd/tosub2
fixtures='^Test(UploadCheckpoint.*|Readback.*|RunHistory(WorkingSet|OversizePageTransitions|InteriorOrder|RechecksSelectionBeforeProjection|RawOwnerSurvivesInterruptedProjection|LargePageOwnsEachRow|ReselectsOwnerInSameRequest|ReadersDoNotImplyAnActiveWriter|LeaseAcrossProcesses)|RunRecovery.*|LegacySub2.*|Scheduled.*|MaintenancePending.*)$'
TOSUB2_HISTORY_CAPACITY=1 go test -count=1 -timeout=40m -run "$fixtures" -v ./internal/inventory ./internal/replenish
TOSUB2_HISTORY_MATRIX=1 go test -count=1 -mod=readonly -timeout=2h -v -run '^TestRunHistoryCapacityMatrix$' ./internal/replenish
TOSUB2_HISTORY_CAPACITY=1 go test -count=1 -mod=readonly -race -timeout=1h -v -run '^TestRunHistory(Range|PartialOrder|BudgetAnd|OversizePage|CombinedUses|WorkingSet|TimeBlock|LargeHead|StreamOrder|InteriorOrder|EdgeOrder|EqualTimes|ConcurrentReadersAndReplacement|RechecksSelectionBeforeProjection|Fallback)' ./internal/replenish
TOSUB2_INVENTORY_SCALE=1 go test -count=1 -mod=readonly -timeout=2h -v -run '^TestInventoryScale$' ./internal/inventory
python3 -B "$P/compat/status_boundary.py" --src "$FINAL"
python3 -B "$P/compat/differential.py" --src "$FINAL" --race
python3 -B "$P/compat/interchange.py" --before "$OLD" --after "$FINAL" --race
python3 -B "$P/http_semantics.py" --before "$OLD" --after "$FINAL" --out "$OUT/verified-final-http"
python3 -B "$P/soak.py" --src "$FINAL" --variant after --size 1000 --blocks 60 --cycles 200 --restarts 100 --stops 100 --output "$OUT/evidence/final-soak.jsonl"
python3 -B "$P/soak.py" --src "$FINAL" --variant race --race --size 100 --blocks 6 --cycles 20 --restarts 10 --stops 10 --output "$OUT/evidence/final-race.jsonl"
go test -count=1 -v -timeout 1h -run "$pattern" ./internal/console -args -upload-browser "$CHROME"
if [ -S "$SOCKET" ] && command -v docker >/dev/null 2>&1; then
  for arch in arm64 amd64; do
    python3 -B "$P/linux_verify.py" --src "$FINAL" --socket "$SOCKET" --arch "$arch"
  done
  for arch in arm64 amd64; do
    python3 -B -O "$P/linux_verify.py" --src "$RELEASE" --socket "$SOCKET" --arch "$arch" --packages privatefile,credentials,inventory,inventoryremote,replenish,maintenance,console
  done
else
  printf '%s\n' '缺少本地 Docker 或 Unix 套接字，未运行 Linux 容器检查。' >&2
fi
go run ./cmd/build-web -check -build-go -cross -build-dir "$OUT/cross"
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -o "$OUT/cross/tosub2-linux-arm64" ./cmd/tosub2
GOOS=windows GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -o "$OUT/cross/tosub2-windows-arm64.exe" ./cmd/tosub2
GOFLAGS="-p=2 -timeout=60m" ./scripts/verify.sh
cp -R "$RELEASE" "$OUT/verify-release"
cd "$OUT/verify-release"
python3 -B "$P/compat/differential.py" --src "$RELEASE" --race
python3 -B "$P/compat/interchange.py" --before "$OLD" --after "$RELEASE" --race
python3 -B "$P/http_semantics.py" --before "$OLD" --after "$RELEASE" --out "$OUT/verified-release-http"
python3 -B "$P/soak.py" --src "$RELEASE" --variant race --race --size 100 --blocks 6 --cycles 20 --restarts 10 --stops 10 --output "$OUT/evidence/release-race.jsonl"
go test -count=1 -v -timeout 1h -run "$pattern" ./internal/console -args -upload-browser "$CHROME"
go test -mod=readonly -count=3 -race -v ./internal/maintenance
go test -mod=readonly -count=1 -race -v -run '^(TestMaintenance.*|TestOfflineMaintenance.*|TestFrontendMaintenance.*|TestInventoryBackupRestoreAcrossInterruptedDispatch)$' ./internal/maintenance ./internal/console ./internal/inventory
GOTOOLCHAIN=go1.26.10 go test -count=1 -run '^Test(Maintenance.*|OfflineMaintenance.*|Scheduled.*|AutomaticTarget.*|TargetStatus.*)$' ./internal/maintenance ./internal/console ./internal/replenish
GOEXPERIMENT=nojsonv2 go test -count=1 -run '^Test(Maintenance.*|OfflineMaintenance.*|Scheduled.*|AutomaticTarget.*|TargetStatus.*)$' ./internal/maintenance ./internal/console ./internal/replenish
go run ./cmd/build-web -check -build-go -cross -build-dir "$OUT/cross-release"
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -o "$OUT/cross-release/tosub2-linux-arm64" ./cmd/tosub2
GOOS=windows GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -o "$OUT/cross-release/tosub2-windows-arm64.exe" ./cmd/tosub2
GOFLAGS="-p=2 -timeout=60m" ./scripts/verify.sh
PROOF="$D/experiments/maintenance-proof"
(cd "$PROOF" && python3 -B -O -m unittest -v test_verify.py)
python3 -B -O "$PROOF/verify.py" --before "$OLD" --after "$RELEASE" > "$OUT/release-maintenance.txt"
cmp "$PROOF/checked.txt" "$OUT/release-maintenance.txt"
~~~

`verify.sh` 的可选在线步骤关闭。默认的构建检查、完整单测、竞态、vet、旧运行时、嵌套模块和项目构建保留。交叉编译不证明相应平台运行时行为。
