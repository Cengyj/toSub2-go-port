# 工程记录与变更边界

## 现场与基线

2026 年 12 月 15 日，`main...origin/main [ahead 43]`，起点 `52cf127380cc0c29d768f514603082f52fc78414`。开工时有 166 个已修改文件、6 个删除、106 个未跟踪路径，暂存区无差异。已有 Git diff 统计为 172 个文件，9,114 行增加、2,718 行删除。检查了工作目录及父级适用的 AGENTS.md，没有找到额外指令。保留工作树现场和未跟踪源码，以开工副本加共用夹具对照。没有清空工作区、暂存、提交、推送、发布、迁移或访问生产数据。前端生成物开工校验通过，修改 JS 后只由 `make frontend` 更新两个嵌入目录。[开工清单](evidence/opening.txt)记录原始状态、未跟踪源码、两份差异统计和最近提交。文件前后哈希以开工现场为准。

开工时的五条提交为

```text
52cf127 Document the project review and optimization plan
62647e6 Fix Sub2API account recovery and quota replenishment, and update the inventory console
69eadc8 Redesign inventory run history with a dedicated list and detail workspace
8170819 Refine run history hierarchy with compact neutral log rows
d9a82c8 Redesign inventory run history as a lightweight activity list
```

参考 README、README-Go、go.mod、CI、verify.sh、现行库存、协议、部署文档和重构记录，按生产函数、当前测试和旧样本核实。旧提示和旧跑分没有进入验收分母。机器为 Apple M6，12 个逻辑 CPU，macOS 27.3 arm64，原生 Go 1.27.4，CGO_ENABLED=1，Chrome 159.0.8154.59。Go 模块和 CI 最低版本为 1.26.0。开发依赖用本地缓存，未启用网络公告检查。

| 用户动作 | 代码入口 | 必须保持的结果 | 已测事实 | 源码推断 | 起初待验证的假设 | 回归测试 |
|---|---|---|---|---|---|---|
| 查看记录、翻页、查编号 | runs.jsx → inventory.js → inventoryAPI → Runs | 目标隔离、详情和原始回执不丢，跨页无重复 | 10,000 条热读 173.908375 ms，91,055,286 B/op | 主编号可直查，子编号须区分所属与提及 | 只对变化日志解码，可避免重复完整排序 | TestRunHistoryPagesAndOwnership、EqualTimes、RefreshSameRankAndResort |
| 切换进度、重启、修复损坏记录 | readRun、resolveStarted、checkCPACleanupEvidence | 继续核对实时证据，页面外损坏可见 | 同名原地改写可保留目录时间且没有目录通知 | started 单靠文件版本不足以判定状态 | 同时核对每个文件版本和操作租约可保真 | TestRunHistoryCrossProcess、AtomicReplacementDuringEnumeration、ActiveInterruptedAndFinished |
| 轮询、筛选和跨页勾选 | serverState.js、accountCollection.js → sendAccountPage → PublicAccountsFiltered | 默认全量索引、紧凑全匹配索引、统计和最终能力一致 | 基线紧凑 GET 为 626,236 字节，投影出现大量页外分配 | 先构造完整 map 再断言回紧凑结构 | 类型化展示可减少页外构造 | TestAccountSelectionCompact、TestFrontendAccountPolling、TestFrontendCompactAccountPollingInBrowser |
| 浏览库存和详情 | Repository.List → scanRecords → cachedRecord | 计数先排除已删除，再筛选排序。列表不取受保护的正文 | 热读仍逐项检查，原有单文件缓存能漏报同尺寸损坏 | 列表丢弃绝大多数已复制的视图 | 只复制当前页并增加变更时间核对即可 | TestPublicInventoryListKeepsCountsOrderAndDetails、RejectsDamagedCachedRecord |
| 保存、重启、恢复回收站 | Manager.Restore、persistLocked → Store | v2 同步提交，旧格式可恢复，不重放 | 旧版新增反例能触发丢行和错误覆盖 | 恢复入口与退出写入存在衔接缺口 | 先验证整批并设置写入屏障，保留同步锁 | TestRestoreV2、TestRestoreFailureSurvivesDeferredShutdown、TestTrashDurabilityUncertain |
| 维护和退出 | runConsole → Server.CloseContext → Manager.Shutdown | 停准入、排空后才就绪、保留全部错误 | 模拟持有者未释放时，32 次取消使等待 goroutine 从 2 增到 34 | 每次调用都新建等待者 | 同一关闭周期共用排空信号 | TestShutdownTimeoutRetainsSingleWaiter、TestRunHistoryMultipleCloseWaiters、TestMaintenance |

## 先修可恢复性

[反例日志](evidence/pre-fix.txt)区分新增测试暴露的旧问题和迭代中间状态。损坏或缺失的 v2 任务集合、重复或冲突的标识、非法目录，原先有机会被跳过，随后以不完整集合覆盖源文件。恢复失败后，再调用 Shutdown 也可能把空状态写回。生产 runConsole 原本就会在恢复失败时直接返回，反例针对其他调用方可能执行的延迟关闭。

[restore.go](../../../internal/jobs/restore.go) 在解码前检查 JSON 重名字段，包括转义后重名和嵌套重名。v2 的任务标识、回收站条目、集合键发生冲突时，启动报错并保留原文件。单独出现的旧大小写拼法仍可读。Go 1.27 开启 jsonv2 时使用标准库 jsontext，其他构建沿用项目现有的逐 token 校验。只在初始化时反射 Job 字段结构，不缓存恢复值。先完整检查 v2 任务及回收站，检查全体任务目录后再处理单项，并在使用前复查。区分显式空邮箱的本地记录和缺失、null。空身份不读取凭据或恢复外部操作，瞬态任务转为中断。旧格式继续使用已有兼容解码。管理器锁保护未发布的恢复批次，失败时恢复旧内存视图。提交成功前保留写入屏障。取消、错误、延迟退出或新的准入请求都不能代替未完成的恢复。修复后可在空闲管理器重新读取。替换后存储未确认属于前次恢复，新请求在提交前被拒绝。

[json_update.go](../../../internal/store/json_update.go) 只用于恢复。它对实际解码的字节流计算 SHA-256，候选文件已同步、尚未替换时重新核对来源。来源消失、从无到有、同尺寸且恢复 mtime 的改写、原子替换成另一份内容均会在替换之前被拒绝。测试用回调把这些更改放在恢复读完和提交之间。普通提交不增加文件散列。仍需 runConsole 的单实例写租约，最后一次检查与 rename 之间没有操作系统提供的原子比较交换。不能让不遵守租约的程序同时写入。

| 存储阶段 | 可信事实 | 调用方与界面 |
|---|---|---|
| 编码超限、磁盘满、短写、取消或重命名失败 | 替换前失败，旧文件仍为依据，清理临时文件 | Store 返回实际原因。运行日志写失败使用 write_failed / not_accepted，禁止展示成功 |
| 已替换，目录同步失败 | 新文件已可见，崩溃后的耐久性未知 | 分别保留 store 和 privatefile 自己的 ErrDurabilityUncertain。运行日志错误链同时保留 ErrStorage，HTTP 503 commit_unconfirmed，用户可按编号查证 |
| 日志已写，最近记录提示文件更新失败 | 已受理业务结果可从原始日志读到 | HTTP 503 run_index_unconfirmed / accepted，保留操作编号与核对入口，不重发写入 |
| 文件与目录同步确认 | 本次提交成功 | 读者在管理器释放锁后可读。后续展示查询失败保留上次可用信息，不撤销已确认结果 |

[本地收尾](../../../internal/replenish/schedule.go) 保留原来的次数和等待间隔。首轮已经替换但目录未确认，随后取消或写前失败时，错误链仍带第一次未确认的证据。后续本地同步成功才确认本地状态。对已受理工作只返回相应阶段，避免把后一次写前拒绝误报为整次操作未受理。没有改变任何外部重试或发送规则。两个存储包保留各自的错误类型。旧接口仍可能在读取损坏日志时用通用的 commit_unconfirmed，页面据读取动作显示上次信息。普通错误文本不会附带底层路径。测试对照 `errors.Is`、HTTP 回执、内存、临时文件和重启读回。磁盘满和短写为可控注入，未填满主机磁盘，也未模拟物理断电。

## 第一轮　运行历史

- [run_history.go](../../../internal/replenish/run_history.go) 负责参数、主编号与子编号、分页和查询取消。[storage.go](../../../internal/replenish/storage.go) 负责单份日志的路径、权限、上限、无歧义 JSON、模式与归属验证。原始日志是事实依据，last.json 仍只服务最近记录。子编号只按 Claims 和 Results 归属，ReceiptChecks 的后续提及不构成所有权。未命中和子编号保留原来的扫描成本。
- [run_index.go](../../../internal/replenish/run_index.go) 管理读者、重试及发布。[run_groups.go](../../../internal/replenish/run_groups.go) 把请求内的文件名按 CRC32 分到 128 组。CRC 只决定分组，文件名相撞只会增加同组验证工作。组内把目标、带长度的完整文件名、代次和逐文件版本按实际遍历次序输入 SHA-256。内容或成员变化、顺序变化、无法判定版本、前次包含 started、打开文件与枚举看到的对象不符，这些情况都会重新打开整组，包括页外文件。组内身份或时间未变时复用原排名。当前页始终取本次请求已验证的原始日志。
- [run_order.go](../../../internal/replenish/run_order.go) 只跨请求保留组摘要与计数、遍历位置到排序位置的映射和无损时间差。用秒与纳秒分别表示时间，避免旧零值或 2262 年后溢出。为范围和整份索引计算独立校验摘要，缺失或校验不符时从文件重建。目录中同目标同名重复项触发重读。排序字段变化时，用未变组的排名还原原始时间，再把所有排序键按原版目录词法排序和时间排序。返回行保留原始字段、时区和可变切片。没有跨请求共享已解码正文。
- 三个索引分别供两个单目标和合并查询使用。每个索引最多 16,384 条，排名每条 2 字节，时间编码每条最多 14 字节，另有 128 组定长描述和整表校验。超出时当次仍返回正确页和总数，随后不留该范围的索引。每次读只暂留前 128 份不大于 8 KiB 的已验正文，避免小目录重复打开。没有旁路持久化文件、刷新线程或长期句柄。用户等待时间内同步完成校验和必要的重建，后台刷新工作为零。
- 每次重枚举目录并检查每个文件。macOS 用已有 x/sys 的批量属性读取，核对返回掩码、长度、偏移、类型、设备、inode、权限、大小、修改时间、变更时间和代次。未知布局、不可用的代次或系统调用不支持时走完整读取。Linux 用目录项逐个检查，对不到一秒和整秒精度的变更时间拒绝复用。其他系统用完整读取，避免把不充分的元数据当 ACL 证明。库存与巡检也使用 [privatefile.Version](../../../internal/privatefile/version.go) 核对已验证的文件对象。缺少可靠版本时放弃命中。
- 写入路径保持临时文件、文件同步、替换、目录同步的先后顺序，不主动发布内存历史。读者按 cpa 再 sub2api 的固定顺序取得可取消的目录读取许可，同目录读者排队，写者不取该许可。Service.mu 只保护索引指针与生命周期。读取前后检查目录变更，页内名次变化或目录替换最多重选三次，再用旧扫描语义。跨进程修改在下次枚举可见。索引只在成功校验后、服务尚未关闭时发布。连续外部并发变更没有跨文件事务快照保证。
- 当前页重新加载正文，started 即使版本不变也重新检查活跃租约及中断证据。完成回执的后续核对仍从当前证据读取。相同时间沿用旧目录词法输入顺序与原时间比较器。相同数据跨页稳定，新增或删除后不承诺相同时间组固定名次。调用者取消会终止排队、枚举和证据循环，不会取消已受理写入的收尾。单个正在执行的文件系统调用不能被 Go context 强制中断。

### 选型与放弃的方案

1. 原版 CPU 样本中 Runs 累计 4.58 s，readRun 4.42 s，ReadDir 130 ms。分配样本中列表增长 794.69 MB。只改为轻量排序键仍需全量验证，初试三轮 P95 中位数 170.908 ms。按文件检查版本的原型约 20.317 ms。目录通知实验中，同名改写保留目录时间，在 100 ms 观测窗内没有目录事件，原子替换有 1 个。仅靠目录时间或通知会漏掉前者。
2. [完整文件名索引](evidence/by-name.csv)曾保留名称和版本 map。预热后五轮稳态堆约从 1.01 MB 增到 3.19 MB，触发复查。[连续分块](evidence/index-review.csv)只存每 64 项摘要，新增名称会使后续块错位。新增后首次读取 P95 从 8.010 ms 增到 184.701 ms，四读一写的读者 P95 从 28.321 ms 增到 186.887 ms。撤回这版。
3. [固定名称分组](evidence/bucket-review.csv)让新增只影响相应组，仍会为仅结果变化重排。[区分排序输入](evidence/selected-review.csv)后，原型同一批次稳态堆由 3,188,248 B 降到 995,824 B。其代价是请求内暂存名称和签名，万条热读由 173,356 增到 506,669 B/op，同组变更要重读更多日志。以上三个原型对照的旧端都是完整名称索引，不能拿它们替换开工分母。原型另复现了重复目录项和超范围纳秒，交付版增加拒绝与重读测试。
4. 在[修改行日期前的独立轮次](evidence/before-row-time.csv)中，万条历史 5 个周期的稳态堆中位数从 1,006,560 B 变为 1,002,120 B。与不带索引的开工版相比，分配字节和采样峰值均下降。具体文件读数、冷读、并发和重建成本见[交付版测量](delivery.md)。原始定位数据在[剖析](evidence/profiles.txt)、[实验](evidence/experiments.txt)、[批量属性](evidence/attributes.csv)和[访问计数](evidence/diagnostics.txt)。
5. 交付版历史 CPU 采样中，Runs 累计 3.02 s，walkRunFiles 占 2.74 s，其中批量系统调用 2.73 s。原始两次剖析的迭代数不同，只比较各自的热点，不直接相除。
6. 在本机的五轮单独目录实验中，64 KiB 缓冲、完整属性、不做页面投影的 P95 中位数为 4.335875 ms，超过 1.73908375 ms 的整次请求目标。16 KiB、512 KiB 和减少属性均未给出可靠的百倍方案。这是本机观测，不能当作平台理论下界。同名原地改写反例要求逐项新鲜度证据。没有为达到倍率放弃这项保护。
7. 复用上次目录偏移量来并行读取不同批次的[实验](evidence/directory-positions.txt)即使没有并发写入也会漏项。新句柄从头读取的对照得到全部 10,000 项，使用旧偏移量时连续三次只读到 546 个不同名称。另一组[并行检查](evidence/parallel-stat.txt)即便给定全部名称，也需要至少 5.112458 ms 的分轮 P95 中位数。两者都没有进入产品。

### 文件系统差异

平台差异还会影响库存与巡检。Windows 等暂时取不到足够文件版本信息的平台会重新打开并解码公开记录，不能复用旧的单文件缓存。Linux 的最近一秒内、仅有整秒时间精度的文件也会重读。这里优先保证文件更换、内容损坏和权限变化能被发现，代价可能是这些平台上的列表更慢。macOS 上强制便携枚举和中途回退的回放只证明这两种读取分支的结果，未覆盖 Windows 的 ACL 或 Linux 的原生时间戳精度。异平台验收应先在原生临时卷上验证同尺寸改写和权限变化，再分开测刚写入、稳定后和恢复时的实际打开次数及延迟。

在[强制完整重读实验](fallback.md)中，单独量化了无可靠版本时的成本。库存失去旧缓存命中时会明显变慢。将两端都设为逐项重读可分离这部分代价。尝试复用相同文件内容的已解析投影，仍须每次打开、检查并读完全部文件，万条列表 P95 只改善 1.086 倍，额外常驻约 13.77 MB，未引入这条路径。旧命中能遮住同尺寸改写的损坏，已有[失败用例](evidence/pre-fix.txt)，不能恢复这种依据。

## 第二轮　账号与库存

[账号展示](../../../internal/console/account_selection.go)把行和命令索引需要的最终能力保存在一次性类型化对象。旧路径总是先构造完整视图，再从 map 对每个紧凑字段作类型断言。现在只有完整响应或当前页需要生成详细 map。以 loginMode 为例，旧版先在行投影补默认值，再在紧凑转换中取同名字符串，JS 仅检查别的字段。现在由 Go 一处确定展示值，两个响应共用，删除了从 map 反取的规则。JS 校验当前页与跨页索引的对应切片和字段，接收缺少 loginMode 的旧索引，提供时要求字符串且与行一致，未知字符串原样保留。这个兼容差异不作为线上故障计数。

[account_snapshot.go](../../../internal/jobs/account_snapshot.go)统一最新记录、同时间 ID 倒序与查找规则。只在 Manager.mu 内复用已清空的去重表，超过 4,096 个任务或关停就丢弃，表中不保留账号或作业指针。每次重建实时统计、队列位置和完整匹配索引。快照不参与执行许可。没有引入不变响应短路或新轮询器，原有单次在途、隐藏与离线暂停、超时、合并显式刷新、过期响应隔离和写入不重试保持不变。原版紧凑请求的内存剖析中，sendAccountPage 累计 1,687.87 MB，其中 publicAccount 累计 867.14 MB。第一版在大样本下的短筛选曾变慢，加入空表复用后重新配对，详见实测表。

[账号行日期](../../../web/src/components/accounts.jsx)单独做了前后对照。勾选时没有新时间值，原组件仍在 10 次重绘时重建了 20 个日期格式器。每个挂载的行现在只复用两个显示标签，按原时间值、本地日及该时间在本地时区的表示失效。仍用原来的 formatDateTime 和 dateTime 属性。没有全局时间缓存、定时器或额外请求。[行测试](../../../internal/console/frontend_row_time_test.go)覆盖勾选、新值、跨日、时区变化、缺少操作时间及非法日期。在相同的 Go 后端和数据下，只改变该组件的[七轮真实时钟复查](evidence/row-time-review.csv)中，勾选到按钮更新的 P95 由 1.915 降到 1.160 ms，解析后渲染由 2.280 降到 1.670 ms，各 280 次，两项各有 0/7 对反向超过 5%。这组只用来定位重绘原因，交付表另从开工副本配对。

[库存列表](../../../internal/inventory/repository.go)复用原来的单文件缓存，按请求持有独立的指针顺序，先统计、筛选、排序，再复制当前页。详情、快照和返回值分离切片与可变指针。没有引入第二个索引。10,000 条中每次热读仍枚举一次，10,004 次 Lstat，两版均零正文打开、零受保护材料读取。列表减少的工作来自页外构造和复制。

在打开全部记录的冷读和无可靠版本分支中，原来每次读文件都分配新的字节切片。先用[对照夹具](inventory-reopen.py)验证带来的分配，再只给 `List` 增加一个本次请求独有的 `bytes.Buffer`，由 `scanRecords` 传给单文件读取函数。只有没有命中的记录才使用它。逐份核对身份、权限，最多读取 4 MiB 加 1 字节，超限仍报错。JSON 反序列化后的字段独立于读缓冲。请求结束后缓冲即可释放，没有跨请求池、后台刷新或长期保留的大块内存。详情、快照等调用仍用原先的独立读取。`TestPublicInventoryListOwnsMixedSizeRows` 和 `TestPublicInventoryListReadLimitAndRecovery` 验证并发读者、不同长度、篡改返回值、边界、损坏与恢复。要隔离这一步，可在新目录用 `replay.py before-buffer` 复原，保留版本核对。[分组成本与取舍](fallback.md)单列。

## 第三轮　同步元数据与退出

[metadata_projection.go](../../../internal/jobs/metadata_projection.go)沿用完整源对象、脱敏输入集合及日志精确比较。只有未变的活动任务可复用已完成缩进和脱敏的行，活动与回收站互转时重新投影。每次仅保留当前集合。试留原始编码块把保留堆从约 14.81 MB 提到 16.56 MB，已撤回。改用项目既有 S2 依赖，仅在进程内保存压缩块，不同时缓存完整行 map。回收站保留原有投影。删除记录在下次重建时退出，编码失败清空缓存。

[metadata_encoding.go](../../../internal/jobs/metadata_encoding.go)核对长度、CRC 与总量预算，包括最后一个换行符。只拼接固定分隔符，所有动态数据仍由 encoding/json 生成。任务、回收站和 updated_at 使用原 v2 JSON 布局，读写上限仍是 256 MiB。没有追加日志数据库、异步确认、格式迁移或绕过 Store 同步。与旧格式逐字节比对时给定相同的时间和记录次序，实际 Go map 遍历顺序本来就不固定。

管理器锁覆盖投影、编码、原子替换和同步，读者仍要等提交完成。旧版提交的分配采样中，MarshalIndent 累计 1,907.88 MB，约占该次采样的 90.31%。交付版首要分配变成整份提交缓冲区，encodeMetadata 累计 456.30 MB，占其采样的 61.10%。[分阶段计时](evidence/diagnostics.txt)中，1,000 个任务各 20 条日志、每版 3 × 12 次，整文档编码段的轮内平均值中位数为 22.364885 → 1.680740 ms。投影段包括比较和变化行编码，由 3.877403 增至 4.112695 ms，约增加 6.1%。其中深比较为 3.348845 → 3.500010 ms。投影承担了部分过去在整文档编码时进行的工作。单次文件同步为 4.202479 → 3.978097 ms，目录同步为 3.588406 → 3.478031 ms。各段包含嵌套计时，不能相加。以相同提交的总耗时和读者等待为验收量，未从诊断样本推断同步提速。该路径沿用同步提交便于判定顺序和错误归属，慢系统调用可能超过关停期限，绝不在写入尚未完成时声称成功。

[runConsole](../../../cmd/tosub2/main.go)持有实例租约，在恢复成功和初始化完成后启动。维护协调器先关闭新准入，现有任务收尾，达到本地空闲并取得独占工作租约才就绪。HTTP、[Server.CloseContext](../../../internal/console/lifecycle.go) 和 Manager.Shutdown 共享截止时间。Server 仍并发取消各组件并汇合错误。Manager 和补货服务现在每次关停周期各只创建一个排空等待者，未释放的已有工作持有者退出后该等待者随之退出。重复关闭不创建额外常驻等待者，后一次成功也不能覆盖前一次同步提交失败。
