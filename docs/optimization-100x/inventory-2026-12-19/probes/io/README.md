# 文件操作计数的复现与边界

这项诊断复用性能矩阵里的库存、导入、运行历史和认证回环 HTTP 工作负载，保留数据生成、执行顺序、检查和失败条件。每个样本按原测试函数执行。仅用 Go 的 `-overlay` 在临时目录加计数和替换计时器，未在运行版本中加入探针。计数会增加开销，这组二进制不用于比较速度、内存或 CPU。

## 离线复核本次归档

[归档](../../evidence/io/README.md)分别保留开工版与第 19 版在 Darwin 上的六组 78 对逻辑计数、两个场景的持久化阶段计时、七项回退诊断。只需 Python 3.9 或更新版本，不会启动 Go、访问网络或修改原始数据。在项目根目录执行下列命令。

```sh
set -eu
D="$PWD/docs/optimization-100x/inventory-2026-12-19"
P="$D/probes"
I="$P/io"
A="$D/evidence/io"
python3 -B -O "$I/verify_results.py" "$A"
(cd "$I" && python3 -B -O -m unittest -v test_verify_results.py)
python3 -B -O "$I/verify_results.py" "$A" --sections stages,fallback
python3 -B "$I/io_report.py" "$A/poll-before.jsonl" "$A/poll-after.jsonl" --group observation --fields lstat,open,fstat,permission_checks,status_versions,content_reads,read_bytes
python3 -B "$I/io_report.py" "$A/large-before.jsonl" "$A/large-after.jsonl" --group runs --fields directory_open,open,open_file,openat,bulk_entries,content_reads,read_bytes
```

`verify_results.py` 默认要求八组齐全，核对已选原始文件的 SHA-256，再逐字节比较各组 Markdown 报表。完整归档共有 14 份 JSONL、两份 Go 测试日志和九张报表。可用 `--sections` 选择以逗号分隔的组名，与 `paired.py` 一致。名称重复、未知、缺少任意一侧、摘要或报表不符都会报错。仅检查子集时，成功只覆盖所选部分。旧计数归档可指定 `--sections common,more,extra,poll,body,large`。加 `--out` 和一个尚不存在的目录可保存选中组重建出的 Markdown。

- `common,more,extra,poll,body,large` 各有两份原始计数和一张对照表。核对场景数、规模、版本、平台、分组总计、提交、读取、权限、临时清理和条件响应，调用 `io_report.py` 复算表格。
- `stages` 每侧各有一份独立计时记录和一张报告。检查相同路径深度下的提交、祖先层级、同步次数和嵌套耗时，调用 `io_stage_report.py` 分别复算。此组计时包含插桩成本。
- `fallback` 各侧的 `.txt` 原样保留 Go 测试输出。校验七个具名子测试、父测试和包的通过标志，以及正文读取、提示文件检查、目录同步和回退枚举，再提取九列计数重建 `fallback.md`。日志含运行耗时，无法靠计数还原。诊断表仅使用原始日志已输出的字段，未打印的断言结果依赖测试通过标志。

### 从采集结果生成归档

完成下文的配对采集后，先在新目录核对，再发布。下面的命令沿用配对采集目录变量。原始采集目录含六张计数表和两张阶段表。回退对照表由归档程序生成。

```sh
set -eu
umask 077
dest=$(mktemp -d)
python3 -B -O "$I/verify_results.py" "$OUT/io" --archive "$dest/io"
python3 -B -O "$I/verify_results.py" "$dest/io" --out "$dest/rebuilt"
```

`--archive` 先核对原始文件和配套表，随后向新目录写入原始字节、排序后的 `SHA256SUMS` 及重建的报表。手写说明单独维护。输入若已有摘要清单，依然核验选中的记录。禁止同时使用 `--out` 与 `--archive`。只归档部分分组时，两条命令都加相同的 `--sections` 参数。核验器针对本次版本和实验条件，其他机器复测请用 `io_report.py` 和 `io_stage_report.py` 查看各自结果。时间戳、临时名称和目录项数可能变化。

## 独立重新采集

在含 `inventory_read.gotxt` 的探针目录设置 `P`。将下列脚本、`io_counter.gotxt` 和 `io_measure.gotxt` 放在同一目录 `I`，可以和 `P` 相同。明确指定开工源码副本 `OLD` 及完成版副本 `NEW`，二者须含当时未提交的变更。需从相同深度的临时根目录串行运行两版，祖先目录的同步次数与路径深度有关。若设置了共享测试锁，每次采集与编译前使用同一个锁。脚本生成单独 HOME、TMPDIR、XDG_CACHE_HOME，使用本地 Go 缓存及固定的 GOMAXPROCS=4、GOGC=100、UTC，清除 TOSUB2 和 AUDIT 开关并禁用代理取包。输出文件不得预先存在。当前格式为 `counter_schema=2`、`counter_detail=2`，每次都用同一版脚本为开工版和完成版各生成一份数据。旧的 schema 2 结果仍可比较原有指标。核对目录、读前核验、权限、显式系统调用重试或临时清理等新增指标时，报告要求双方都具备明细标记，防止把缺失的插桩点记为零。明细 1 和 2 均可用于原有明细。路径版本查询和 Linux 直接 Lstat 的新增明细需要两侧都为 2。

```sh
set -eu
umask 077
output=$(mktemp -d)
python3 -B "$I/io_counts.py" --src "$OLD" --variant before --probes "$P" --overlay-check --out "$output/before.jsonl"
python3 -B "$I/io_counts.py" --src "$NEW" --variant after  --probes "$P" --overlay-check --out "$output/after.jsonl"
python3 -B "$I/io_counts.py" --src "$OLD" --variant before --probes "$P" --size 1000 --writes 10 --out "$output/before.jsonl"
python3 -B "$I/io_counts.py" --src "$NEW" --variant after  --probes "$P" --size 1000 --writes 10 --out "$output/after.jsonl"
python3 -B "$I/io_report.py" "$output/before.jsonl" "$output/after.jsonl"
python3 -B "$I/io_report.py" "$output/before.jsonl" "$output/after.jsonl" --group items --fields unix_dir_open,openat,fstat,post_read_fstat,directory_lists,directory_names,bulk_calls,bulk_entries,bulk_record_bytes,read_bytes
python3 -B "$I/io_report.py" "$output/before.jsonl" "$output/after.jsonl" --group runs --fields directory_open,directory_close,openat,relative_close,pre_read_fstat,post_read_fstat,permission_checks,raw_fstat,raw_fstat_eintr,raw_read,raw_read_eintr,raw_read_bytes,read_bytes
python3 -B "$I/io_report.py" "$output/before.jsonl" "$output/after.jsonl" --fields renames,temp_cleanup_attempts,temp_cleanup_missing,temp_cleanup_errors,durable_removals
python3 -B "$I/io_report.py" "$output/before.jsonl" "$output/after.jsonl" --fields lstat,lstat_version,raw_lstat,raw_lstat_eintr,raw_lstat_errors,directory_open,directory_close,open,open_file
```

- `--size` 是读取、运行历史和 HTTP 中每种合成文件的数量，至少 100。追加 `--tests Read,History,HTTP` 可单测十万条。若要逐组释放资源，可每次仅运行一个 test。按 `--cases read.first,read.exact,history.first,http.workflow` 选子集，两版须保持一致。
- `--writes` 是每批真实临时受保护导入、停启、删除重导和下载的账号数，1 至 2,000。与规模为 `--size` 的纯读取分开。 `write.replay_real` 先实际导入，再用同一内存保护器重开仓库，按原操作号和字节重放。 `write.duplicate` 使用新操作号导入相同材料。默认完整序列中下载前已经执行重复导入。准备、预热、收尾、测试自身读写及显式执行区外的核对不计入。
- 可选 `--tests Policy,Lifecycle,Polling` 沿用矩阵的策略、管理流程和状态轮询探针。Policy 包括未到期定时任务、观察、预览及提前补充判断。未到期检查不会实际进行巡检。新增的广泛匹配、组合筛选、跨字段搜索，以及每样本连续 100 次未到期检查可用 `--tests Read,Policy --cases read.broad,read.multi,read.cross,policy.idle100` 单独选取。Lifecycle 根据 `--writes` 取批量大小，须不超过 100，且与样本数相乘不能超过 2,000。Polling 的 `--size` 受观察条数及存储容量限制，比较两版可用 10,000 条。输出中的 `http_traffic` 是本场景的请求计数，`http_workload_totals` 属于同一个轮询测试，包括预热和修改验证，在两行中共用，不能相加。重启和配置读写仅覆盖下列五个包的直接操作。
- 每行数字均为 `samples` 次完整场景之和。默认 1 次。双侧表格用箭头表示开工到完成版，未变化时只记一次，缺失计数为 0。 `io_report.py --group runs` 可单独看运行日志，`--fields content_reads,file_read_calls,read_bytes` 可切换指标。对比轮询可在两侧都加 `--tests Polling`，再向报告脚本传入 `--group observation --fields lstat,open,fstat,status_versions,status_version_misses,content_reads,file_read_calls,read_bytes`。JSONL 保留平台、测试二进制摘要、条数、样本、分组及合计，不记录绝对路径、凭证、密钥、账号或请求内容。

按调用时的路径归组。写入观察文件时，临时文件和父目录的操作归入 `control_other`，向最终路径发布的替换归入 `observation`。判断观察文件的发布次数可查 `observation.renames`。不应把该组缺少 `write_bytes` 读作没有写入。其他控制文件也使用相同目录，现有汇总无法单独还原观察文件的写入字节。Linux 历史枚举原用 `DirEntry.Info`，新版用 `LstatVersion`，比较时需对照 `handle.entry_info` 和 `runs.lstat_version`。两种接口的底层系统调用数不可直接从表内推断。

## 计数含义

| 字段 | 计量位置及限制 |
|---|---|
| `content_reads` | 已打开且通过私有文件检查后，进入内容读取的次数。重复读取同一个文件会重复计入。旧版用 LimitReader，新版元数据使用 ReadSized。私有状态计量受保护文件读入的封装字节。 |
| `file_read_calls`、`eof`、`read_bytes` | 对底层 Go Reader.Read 的调用、其中返回 EOF 的次数、实际返回字节总和。覆盖普通 os.File 和共享相对读取器，包含增长检测和确认 EOF 的零字节读取。一次内容读取可以包含多次 Read 调用。若观察结果以压缩封装持久化，计入从文件读出的封装长度，不测解压后内存长度，HTTP 响应正文另计。目录枚举、属性和文件系统预读均不计入 read_bytes。 |
| `file_writes`、`write_bytes` | 私有持久提交临时文件的 File.Write 调用和实际写入字节。密文按封装后的大小计。空锁文件的创建不写业务正文。 |
| `file_sync`、`dir_sync`、`renames`、`durable_removals` | 私有文件同步、目录同步、提交替换和持久移除的实际尝试。包括祖先确认、重放确认、移除后的再次确认。失败另计对应 `_errors`。创建或移除锁链接、清理临时文件均不计为持久替换或业务删除。 |
| `temp_cleanup_attempts`、`temp_cleanup_missing`、`temp_cleanup_errors` | 仅统计持久写入流程清理临时路径时实际执行的 os.Remove。旧实现使用 defer，计入返回前执行清理的时刻。路径已不存在及其他错误分开统计，二者互斥。成功清理次数等于尝试数减去两类错误。该清理不计入 durable_removals。 |
| `lstat`、`stat`、`fstat`、`entry_info` | 路径查询 os.Lstat 或直接实现相同查询的 LstatVersion、os.Stat，句柄查询 File.Stat 或 descriptorVersion，以及目录项 DirEntry.Info。含路径不存在。每次逻辑查询只计一次，目录项信息聚合到 `handle`。不推算 Go 标准库内部实际触发的系统调用数。 |
| `lstat_version`、`raw_lstat` | LstatVersion 取得当前路径类型和版本的次数，已包含在 lstat 中。Darwin 等平台由 os.Lstat 完成，Linux 在重试循环前计一次逻辑查询。raw_lstat 仅统计 Linux 该循环内显式调用 syscall.Lstat 的次数，EINTR 及其他错误另计 `raw_lstat_eintr` 和 `raw_lstat_errors`。核对文件时仍需按路径分别计入祖先目录检查。 |
| `pre_read_fstat`、`post_read_fstat` | Darwin 相对打开条目后，读取前和完成解码后分别核对身份和版本的次数。这两组均包含在 fstat 中。过渡版库存的权限检查另取一次 File.Stat，共享读取器使用读前已获取的模式。枚举目录本身也会调用 File.Stat。 |
| `permission_checks`、`permission_errors` | 每次实际执行私有普通文件及 0600 权限检查时计一，失败另计。包括普通文件读取、共享相对读取与私有文件创建后的验证。若先前的 Stat 失败而提前返回，不记作已经检查权限。 |
| `raw_fstat`、`raw_read`、`raw_read_bytes` | 仅记录 Darwin 共享读取器直接调用 syscall.Fstat 和 syscall.Read 的次数及读取的实际字节。每次 EINTR 和随后重试均计入尝试数，EINTR 另计 `_eintr`，其他错误另计 `_errors`。早期版本和普通 os.File 路径没有这些显式调用，零值无法反映其标准库内的底层 I/O。直接读取的字节已包含在 read_bytes 中。 |
| `open`、`open_file` | 显式的 os.Open 和 os.OpenFile 尝试，含目录、锁、临时文件与缺失路径。未计入 os.ReadDir 内部隐含的打开。 |
| `directory_open`、`directory_close` | 显式打开与关闭目录的尝试数，含限制目录权限、目录同步、库存枚举和历史枚举及冷读单独打开的目录。打开已计入 open、open_file 或 unix_dir_open，不能重复累加。Darwin 和 Linux 的运行历史枚举使用 os.OpenFile 时计入 open_file。os.ReadDir 内部隐含的句柄不计。 |
| `unix_dir_open`、`openat`、`relative_close` | Darwin 库存显式的 unix.Open 目录尝试、库存及运行记录以 unix.Openat 相对打开文件的尝试、这些文件句柄的关闭尝试。unix.Open 和 unix.Openat 均未计入 open。共享相对读取器只按目录句柄的 Name 归入 items 或 runs，普通路径读取仍按文件名归类。目录和相对打开、关闭失败另记对应 `_errors`。 |
| `status_versions`、`status_version_misses` | 目标状态响应验证实际求值的观察文件版本比较及其中不匹配的次数，均为逻辑检查，不能与文件调用相加。首次保存验证依据会比较读前与已读取版本。复用响应前先比较路径，再比较已打开的对象，仍执行权限校验。若短路或退回完整读取，只计实际走过的分支。 |
| `directory_lists`、`directory_names` | os.ReadDir 和 File.Readdirnames 调用及实际返回名称总数。 |
| `bulk_calls`、`bulk_entries`、`bulk_errors` | Darwin getattrlistbulk 系统调用，包括返回 0 条的收尾调用、成功返回的属性行数和调用失败次数。若随后降级为普通枚举，先前工作仍计入。批次数受文件系统和名称长度影响。 |
| `bulk_record_bytes` | Darwin 成功解析的目录属性记录字节总数，包括每条名称、元数据及其对齐填充。取原解析器已消费的长度，未按固定缓冲区容量估算。提前结束时尚未解析的记录不计。普通 os.ReadDir 未公开等价的底层字节数，所以旧路径的零值不代表目录没有 I/O。 |
| `body_bytes` | 继承原 HTTP 夹具中客户端实际读取的响应正文，不含报文头。本地仓库工作负载返回 0。 |

只插入 `inventory`、`replenish`、`privatefile`、`privatestate` 和 `accountlock` 五个包的非测试源码。按固定路径组件归类，控制根目录外的祖先同步计入 `other`。冷读创建仓库时会校验锁命名空间的祖先路径。临时根同级对象的数量会影响目录名称和条目信息的总数，可单独对照 `items` 与 `runs` 分桶。真实使用时间戳和随机临时对象，字节数存在少量自然变化。不跟踪 Go 标准库内部的遍历、隐式状态读取、创建目录、权限、关闭、随机源、系统锁、网络、日志等其他系统调用，不代表实际设备 IOPS 或块读写量。文件系统缓存、合并写与底层同步实现均会影响设备指标。目录和相对文件按分组检查成功打开数与关闭数。读前及读后核验、权限检查、实际读取字节和显式重试分别校对。所有成功提交场景同时核对临时清理次数与缺失次数。额外的失败注入应与正常矩阵分开运行。

保留每个原测试的结果断言。额外检查新导入的密文写入与读回次数、双阶段条目和批次提交数、同号重放不读材料、冷列表每条内容都被读到、完整枚举规模、按主号单条读取、成功提交的文件写入与同步及替换数相等、目录同步不缺失。新增验证覆盖相对打开与读后 Stat 的配对，以及未读观察正文时两次版本核对和文件权限检查均存在。精度不足的文件系统可能改用完整读取，再由响应摘要判断是否返回 304。仅据 304 或空响应不能推断文件未读。若实际调用链发生结构变动，应先用 `--overlay-check` 核对插入点，并与相应源码重新比对。新旧版本分别检查读取方式、目录枚举、相对打开、读后 Stat、观察版本比较的静态插入点数，失配会终止采集。

## 持久化阶段耗时

可选的 `--timings` 另建一份覆盖层，需将 `io_timing.gotxt`、`io_stage_measure.gotxt` 和 `io_stage_report.py` 一同置于 `I`。仅测成功的合成新导入与暂停，默认各一批。不能把该组时间当作未插桩的性能，不能与上面的文件操作计数混用。

```sh
python3 -B "$I/io_counts.py" --src "$NEW" --variant after --probes "$P" --timings --writes 10 --out "$output/stages.jsonl"
python3 -B "$I/io_stage_report.py" "$output/stages.jsonl"
```

每个样本沿用原工作负载的断言，以单调时钟计量实际调用。仅在成功路径验证新导入每批提交 `6N + 2` 个私有文件，暂停提交 `N` 个。文件同步、关闭、替换和最终目录同步须逐次完成。祖先同步从文件系统根开始逐层汇总，祖先次数加最终目录次数等于实际的目录 Sync 次数。同步阶段包括打开目录、同步及关闭。单独列出的 `directory_sync_only` 只计目录的 Sync 调用，已包含在祖先和最终目录耗时中。

`write` 包含完整的私有文件写入流程，内部的 `ensure_chain` 又包含 `ensure_parent` 和每层祖先同步。`ancestor_total` 是所有层之和。上层时间包含子阶段插桩，第一张表按嵌套关系相减，每个阶段只计一次。第二张表展示嵌套计时，不可累加。临时根深度、文件系统、目录创建情况和调度都会影响结果。相同层号可能对应不同目录。祖先同步的累计成本不能直接作为可消除的开销，新建目录和不确定写入后的重试仍需逐一确保持久性。

## 完整配对采集

使用[主探针说明](../README.md)中的目录变量。驱动自己申请跨进程文件锁，请勿在外面再次加同一把锁。

~~~sh
I="$P/io"
python3 -B "$I/paired.py" --before "$OLD" --after "$NEW" --out "$OUT/io" --lock "$OUT/test.lock"
~~~

可以用 `--sections common,body,fallback` 指定子集。common 覆盖 1,000 条规模常规读取和 10 条真实写批次，more 含管理流程及策略，extra 含组合搜索和一百次定时检查，poll 使用 10,000 条观察，body 使用一份包含 100,000 项的回执，large 同时构造 100,000 条规模的库存、历史与 HTTP 夹具，stages 单独计写入阶段，fallback 覆盖提示等值、空白变化、损坏、缺失、权限错误、权威文件不可读与目录回退。大回执会写入两份同内容文件。两份文件仍分别进行文件同步、替换和目录确认。已验证的状态 304 并不保证最近回执没有被重新读取。

输出目录含全量 JSONL、可直接查看的 Markdown 对照、分级写入耗时表和两份回退测试记录。一个场景若已采集，驱动可以跳过已有文件。修改探针或被测版本后必须使用新目录。
