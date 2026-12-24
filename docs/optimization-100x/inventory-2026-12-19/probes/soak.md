# 同一进程内的并发读取、取消、重启和调度收尾

在项目根目录按[复现说明](README.md)设置路径和隔离环境。开工版和第 19 版分别运行同一短测。把脚本和同目录的 `soak.gotxt` 一起保留，均无需加入 Go 模块。要求 macOS 或 Linux、项目约定版本的 Go 和已准备好的本地依赖。测量期间不同时运行构建或其他测试。竞态仪器会改变时间和内存，单独用较小规模验证。另对第 19 版延长负载以检查持续分配和资源收尾。

```sh
mkdir -p "$OUT/evidence"
python3 -B "$P/soak.py" --src "$OLD" --variant before --size 1000 --blocks 60 --cycles 200 --restarts 100 --stops 100 --output "$OUT/evidence/soak-before.jsonl"
python3 -B "$P/soak.py" --src "$NEW" --variant after --size 1000 --blocks 60 --cycles 200 --restarts 100 --stops 100 --output "$OUT/evidence/soak-after.jsonl"
python3 -B "$P/soak.py" --src "$NEW" --variant race --race --size 100 --blocks 6 --cycles 20 --restarts 10 --stops 10 --output "$OUT/evidence/soak-race.jsonl"
python3 -B "$P/soak.py" --src "$NEW" --variant extended --size 1000 --blocks 240 --cycles 2000 --restarts 300 --stops 300 --output "$OUT/evidence/extended.jsonl"
```

每次使用新的结果名。`soak.py` 在启动前独占创建同目录下的 `.partial` 文件。中断或校验失败会留下该文件。成功后用同一文件系统的硬链接发布完整结果，再移除临时名。请在支持硬链接的私有本地目录中测量。已有同名结果、中断文件和悬空链接都不会被覆盖。第 48 版复测前加了这项保护，Go 负载与采样检查不变。`python3 -B "$P/test_soak_output.py"` 可单独核对成功、失败与路径冲突。

每次新建隔离的 HOME、TMPDIR、测试账号锁命名空间和测试二进制，固定 GOMAXPROCS=4、GOGC=100、UTC。所有存储均在输出文件旁的私有临时目录。N 条凭证中 1 条真实走合成导入、随机内存保护器和文件提交，N−1 条只含公开字段。N 条固定时间、散列操作号的历史交替分给 CPA、Sub2API。模拟管理适配器完全驻留内存，没有外部服务、真实凭证、网络监听、上传或清理。

| 样本字段 | 每个观测值的起止点和断言 |
|---|---|
| baseline / closed | 前者先启动、预热和关闭一次，再比较全过程结束后的进程描述符及协程数。末次高于起点则拒绝发布正式数据。历史索引、活动请求、读闸门、目标锁和自动任务的取消句柄也必须得到释放。 |
| steady.five_reads | 每轮 4 个并发调用者共做 5 次生产服务层读取。库存首页与首条详情、按邮箱检索、双目标历史首页、CPA 状态。直至全部 4 个调用者结束。校验版本、状态、计数、顺序、绑定及详情历史长度。稳态阶段无数据变更，两个真实定时循环保持开启，策略均禁用，远端调用次数必须为零。 |
| steady.cancel_wait | 每组一次，先占用第二个目标的历史读闸门，待跨目标真实查询取得第一个闸门再取消。计时从请求取消到查到 context.Canceled 且第一个闸门已释放。闸门等待由探针确定性制造。 |
| restart.local_change | 真实暂停、启用交替进行，包含版本检查和同步落盘。每次必须新增一版，每次启用都要核实授权。 |
| restart.idle_close | 从请求正常关闭到两个定时循环收尾返回。每次额外验证重复关闭和关闭后不能重启同一个对象。 |
| restart.new_start / first_reads / new_to_ready | 在同一数据根目录重新创建仓库和补充服务、启动两个定时循环。分别计启动调用、首次完成 5 次并发读取、二者的完整连续用时。另在计时后解密下载原始合成材料，核实跨重启可读。 |
| blocked.start_to_observe | 独立空目录，按轮次交替指定 CPA 和 Sub2API 并启用真实自动策略。由 Start 触发到内存适配器收到首次观察。重复 Start 只能启动一轮，另一个服务实例必须在同一目标租约处被拒绝。 |
| blocked.cancel_read / drain_and_commit | 覆盖首次 Close 时调用者已经取消、后台观察仍在等待、服务发出取消、适配器收到取消、适配器返回后再次 Close 排空并同步写入结果。前一列只计 Close 至观察端确认取消，后一列只计放行适配器后的排空等待。 |
| blocked.reopen_and_verify | 重建同根服务后执行一次到期判断并读回历史。只允许原编号的唯一暂停回执、零派发、零删除、下次到期严格等于结束时刻加 5 分钟。整个场景只有一次内存观察。 |

JSONL 每行是一个阶段或一组观测。ns 保存原始纳秒数组，分位数按最近秩，少于 100 个样本时 P99 仅描述最大观测值。elapsed_ns 是整组执行时间，steady 含一次取消检查，restart 和 blocked 还包含辅助完整性检查。user_ns、system_ns、alloc_bytes、allocs、gc、gc_pause_ns 是这段期间的增量。每组末尾显式 GC 一次，放在操作计时区间之外。process_cpu_ns 是截至本次强制回收后的进程累计用户及内核 CPU 纳秒数，包括采样成本。heap_after_gc 与 heap_objects_after_gc 记录回收后仍存活的公开数据、测试框架及运行时对象，heap_before_gc 是本组操作结束时的堆大小。fd 取进程自身文件描述符目录并用 F_GETFD 核实，goroutines 为运行时协程数。rss 是每组回收后与测试进程握手时的驻留量，maxrss 为本测试进程至该组结束时的高水位，均按字节。disk_read、disk_write 为系统给出的进程累计设备字节，macOS 另记 footprint。文件缓存与设备写回会影响计数。

只在固定输入的 steady 阶段判断持续增长趋势。重启阶段正常增加了一条合成凭证的本地事件历史，阻塞测试使用新的任务命名空间。关闭后常驻内存可能因运行时保留页而不同于初始值。测试未清除操作系统文件缓存，没有重启操作系统、启动完整控制台进程、调用系统钥匙串、模拟断电或长时间无响应的真实网络。有限窗口没有观察到增长不能证明任意运行时长都不会泄漏。

## 离线核对稳定性记录

以下操作只读本地合成测量文件，使用 Python 3.9 及以上版本的标准库。在探针目录执行，`OUT` 指向新的结果目录。单个归档可独立汇总，支持以任意组合输入 `.jsonl` 和 `.jsonl.gz`。同一份记录只传一次。

```sh
(cd "$P" && python3 -B -O -m unittest -v test_soak_summary.py)
A="$P/../evidence/soak"
python3 -B "$P/soak_summary.py" --out "$OUT/soak" "$A/before.jsonl" "$A/after.jsonl" "$A/race.jsonl"
python3 -B "$P/soak_summary.py" --out "$OUT/extended" "$A/extended/raw.jsonl.gz"
for file in summary.md soak-latency.csv soak-stages.csv; do
  cmp "$A/$file" "$OUT/soak/$file"
  cmp "$A/extended/$file" "$OUT/extended/$file"
done
```

各文件单独列出，通过解压后原始 JSONL 字节的 SHA-256、二进制摘要、变体、参数和进程启动时刻区分。不同规模、竞态检测和额外长测都不合并，不推算加速比。

- `soak-latency.csv` 每个阶段的每项动作一行。汇集该动作的全部纳秒观测，按第 `ceil(p × N / 100)` 个值给出 P50、P95、P99。少于 20 或 100 个样本时分别标明 P95 或 P99 取最大值。五次读取按整组完成计时。重启总时间包含启动和首次读取，不能重复相加。`work_ns` 是这项动作耗时之和，汇总表中的次/秒取样本数除以相应秒数。
- `soak-stages.csv` 每阶段一行。区间耗时、用户态和内核态 CPU、分配量与垃圾回收计数按块累加。FD、协程、回收后堆、驻留量和进程高水位给出第一块、最后一块、最小和最大值。阶段第一块的采样在该块操作结束后。Linux 缺少 footprint 时留空。`*_end` 为阶段末进程累计计数，包含采样、强制 GC 及其间的辅助操作。相邻阶段相减也不能等同具体业务的磁盘开销。
- 按块顺序读取一次，检查运行配置一致、块编号连续、阶段和动作完整、时长及样本数有效、累计计数未倒退、末次 FD 和协程数未超过已预热起点。按块排序后只保留当前阶段的紧凑整数数组，归并取精确分位数。无法仅凭摘要和计数判定任意时长均不存在泄漏。

本轮 before 和 after 各为 1,000 条、60 块、每块 200 个并发读取样本、100 次重启和 100 次阻塞关闭。race 的实际参数为 `--race --size 100 --blocks 6 --cycles 20 --restarts 10 --stops 10`。
