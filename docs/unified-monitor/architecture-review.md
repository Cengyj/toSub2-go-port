# 号池监控架构审查与验证

本轮以开工时的工作树为比较基线。基线已包含 v3 协调器、按目标保存的策略、独立子回执和统一历史，也包含大量未提交文件。直接比较 Git HEAD 会把前序工作算入本轮。下文区分开工时的问题和重构过程中追加的防护，证据来自隔离合成场景。本文不代表新版本已经部署。

## 决策边界

一个业务操作可以跨 HTTP 请求、进程重启和人工输入。它的编号、目标、策略版本、连接、所用材料和回执必须始终对应。控制台只提交意图，协调器决定何时可以进入下一阶段。Jobs 证明执行与收尾，补充服务证明派发结果，库存证明材料归属与代际。任一方的“请求已返回”都不能替代其余证明。

| 问题 | 开工时的路径 | 现在的路径 |
| --- | --- | --- |
| 读策略 | 状态摘要、编辑器和兼容投影各自查权威文件 | 同一请求从 `AutomaticSnapshot` 分离公开摘要和编辑策略。执行准入另行核验 |
| 写策略 | 各格式的校验、互锁与发布分散，服务连接另有版本 | 一个保存事务验证请求形状、版本、连接、旧任务与当前轮次。保存成功后发布，HTTP 回包不占用写锁 |
| 启动与恢复 | 定时与显式检查共享部分逻辑，维护入口混合新建与续办 | 同一 leader 串行判断。首次启动、按原号继续、显式结束分别有入口。只有定时路径接续独立手动等待 |
| 来源和容量 | 候选回退、发送后观察与限制在多个分支反复组合 | 一次观察同时携带远端摘要、库存和可用名额。预览和执行按相同顺序选择来源，每次实际发送后重新观察 |
| 结案与历史 | 局部完成标记、摘要及页面索引可能来自不同时间点 | 控制路径核对原子任务和逐项证据。历史只展示同一归属快照，活跃状态优先于提前写出的同父档案 |

保留现有 Go 服务、私有文件原子替换、操作租约、前端轮询和两个目标的适配器。没有引入第二个自动执行者、定时器、外部队列、数据库、跨服务事务或新的凭据副本。原子性只覆盖单次文件发布。多文件操作通过先记意图、按原编号核实和幂等恢复衔接。

### 中断后以什么为准

| 中断位置 | 恢复时核对 | 核实前禁止的操作 |
| --- | --- | --- |
| 保存请求已发出，页面未收到结果 | 读取生效版本、目标、连接与完整规则，保留独立草稿 | 自动重发保存、用另一个目标的读回覆盖草稿 |
| 父轮次已记录子任务意图 | 以父轮次、子任务、目的、任务所属账号和版本查询原 Jobs 回执 | 另建任务替代未知结果、用终态文案代替退出和持久化证据 |
| 账号准备已完成，仍有补充需求 | 核实原授权归属、原派发与名额，再取得新观察 | 沿用登录前的缺口、将纯凭证送入登录、转交其他轮次补发 |
| 已提交上传或清理，响应或落盘结果未知 | 按原操作、目标、材料和远端编号核对独立回执 | 把未知当成明确拒绝、重发写入或自动释放保护 |
| 归档已写，父状态尚未确认替换 | 核对当前记录、归档版本与原操作的唯一归属。当前轮次优先 | 把一个父轮次显示两次、让另一父轮次接管或提前启动下一轮 |
| 已确认结束一个等待，仍有独立核验事项 | 返回该轮的归档，另按原目标复查排程和手动等待 | 把结束等待视为送达成功、清除其他任务的保存阻塞 |

### 哪些规则共用，哪些必须隔离

- **两个目标共用**策略事务、父轮次、账号准备与凭证的容量预算、发送前复核、等待索引和结案检查。计划顺序只影响先尝试哪个来源。资格、材料租约、身份、幂等和回执约束始终生效。
- **CPA** 的独立服务版本也保护仅内存连接。该连接只可在补充和清理均关闭时用于观察及具备资格的账号修复。CPA 的删除结果可由同一库存项、远端标识、原删除操作和配置版本对应的后验记录确认。
- **Sub2API** 的分组授权、受限能力、正整数远端账号编号和删除回执按其协议判断。受限响应缺少原账号身份时跳过该账号；v0.2.32 全权兼容响应可进入身份核实和原 ID 自动回写路径。接口没有跨客户端的授权版本条件，不能声称本地锁提供远端事务隔离。CPA 的后验删除证据不能用于 Sub2API。具体限制见[自动重登说明](automatic-repair.md)。
- **账号和纯凭证**分别沿用 Jobs 与库存。真实账号登录只准备授权，派发由同一补充轮次持有。纯凭证不能进入登录。补充用的账号关联标记不授予库存清理权。账号管理的手动选择和用量查询保持独立。

## 风险、根因与验收

P0 表示可能造成误派发、错误归属、覆盖配置或提前释放的风险，P1 表示容易阻断恢复、误导操作或长期造成逻辑分叉的风险。成本和回归风险为定性工程判断。每项列出的测试用例都能在本仓临时目录或本地模拟服务上运行。

### P0　配置和连接的写入权限

1. **旧连接覆盖新绑定。** 同一合成目录的两个 Server 中，旧实例仍可经旧监控接口返回 HTTP 200 并改变新文件。原因是检查了内存设置，却未把最初读到的绑定带到写凭据前的锁内。受保护配置在一次读取失败或消失后也可能回退到旧来源。实际启动还有实例锁，双 Server 场景验证同目录替换风险，未声称有两个线上实例同时运行。

   [连接来源核验](../../internal/console/sub2_connection_authority.go)按实际绑定比较，保留纯环境配置、旧格式、受保护设置和显式修复。[设置仓库](../../internal/settings/repository.go)分离私有恢复读取和可执行读取，未确认、回滚、删除不得恢复旧准入。正常历史统计变化不冒充连接修改。成本与回归风险较高，集中在多种旧格式和故障恢复。验收看 `TestSub2ConnectionRejectsStaleSavesBeforeVaultWrite`、`TestSub2ConnectionRepairRequiresUnchangedBrokenSource`、`TestSub2AdmissionRollbackRequiresNewSave`。旧写入应在凭据写前被拒绝，原文件保持，合法重存可恢复。

2. **草稿与两次 GET 之间发生连接变化。** 重构期间交叉审查复现过只改总开关或重登策略的旧草稿附上新连接的情形。独立请求完成顺序不同，单看最新字段会混淆编辑起点和当前连接。[草稿状态](../../web/src/hooks/poolMonitor.js)记录每个目标的编辑依据，[策略表单](../../web/src/components/inventory/policy.jsx)在两边读取不一致时暂停提交和执行，保留原回执核对。纯连接变化可明确核对，另有策略变化须重新读取。CPA 新客户端提交独立的 `cpaRevision`，旧调用方可省略。

   成本中等，主要风险是把未连接、正在加载、仅内存 CPA 和连接变化混为一谈，导致无法暂停。验收看 `TestFrontendMonitorSub2DraftConnectionRequiresExplicitReview`、`TestFrontendMonitorCPASavesBindOriginalConnectionRevision`、`TestFrontendMonitorMemoryOnlyCPAEditor`、`TestFrontendMonitorDisconnectedMasterAllowsDisabledPolicyOnly` 及 Chrome 的 `switch-target-during-inspection`。两种轮询顺序在未核对时均不得 POST，确认缺连接后仍可保存关闭状态。

3. **旧格式和新编辑器共用字段容易改变原行为。** v1／v2 运行时与 v3 编辑器可能实际使用不同的 Sub2API 连接。集成时曾用编辑器的 `configured` 覆盖运行状态，跨进程备份恢复测试暴露了该问题。不同版本的自动开关、间隔上限和空值规则也不同。把 v3 的一周间隔回写到最多一天的旧 CPA 配置会使原连接不可读。

   [策略投影](../../internal/console/pool_monitor_v3.go)区分运行时和编辑器，[事务入口](../../internal/console/pool_policy_save.go)分别校验格式，拒绝缺项、显式空值和越界版本。只有显式保存归档原始字节，独立文件保留，不复活原来已暂停的行为。总开关关闭仍完整验证并保存独立规则。成本中等，回归风险集中在迁移边界。验收看 `TestPoolMonitorV3LegacyProjectionAndExplicitMigration`、`TestPoolMonitorV3FirstMigrationFailureAndUnknownRetainExactLegacyArchive`、`TestPoolPolicyWeeklyIntervalDoesNotInvalidateCPAConnection`、`TestRecoveryIntegrityBackupAcrossProcesses`。读取不迁移，失败保留旧文件，两种运行路径各自反映真实连接。

### P0　任务准入、阶段交接与退出

4. **检查与实际执行之间可能已换策略。** 旧的请求层判断无法覆盖等待 leader 期间发生的保存、维护或任务占用。合成并发测试曾得到 200 或含义不清的 503。现在[定时与显式入口](../../internal/console/pool_pipeline.go)先取得 leader，再核对请求版本和配置，业务动作在共享策略租约下复验。显式检查不会顺带推进独立手动补充。写入竞争和未完成轮次返回 409，临时锁竞争不会永久拒绝排队子任务。关闭等待所有登记工作退出，调用方超时不另起常驻等待者。

   成本中等，回归风险是锁序、误取消或阻断修复。验收看 `TestPoolPipelineCheckAdmissionIsBoundToObservedPolicy`、`TestPoolPipelineChildRetriesOnlyTemporaryPolicyContention`、`TestPoolPipelineManualCheckHasNoUnrelatedContinuation`、`TestPoolPipelineCloseWaitsForExplicitResolutionCleanup`。配置异常且没有在途任务时仍可修复。

5. **阶段标记无法单独证明上一步已经完成。** 模拟在交接后重启并撤去原回执，曾出现未核实子任务就开始维护、未核实维护就派发重登的情况。现在[阶段推进](../../internal/console/pool_pipeline_phases.go)依据已确认的阶段确定下一步，[交接检查](../../internal/console/pool_pipeline_receipts.go)验证任务标识、执行退出、终态、持久化和未决上传。[Jobs](../../internal/jobs/automatic_child.go)的明确未受理和受理不确定分别处理。重登优先时，无论成功还是明确失败，补号前都必须取得新的观察。

   成本与回归风险较高，过严会让合法拒绝永远等待，过松会产生第二次派发。验收看 `TestPoolPipelineHandoffRechecksOriginalReceipts`、`TestPoolPipelineConfirmedNonAdmissionSurvivesPhaseInterruption`、`TestAutomaticChildRefusalRequiresDurableSecondaryReceipt`、`TestPoolPipelineOrdinaryWaitingDoesNotRewrite`。不完整证据不推进，未变的等待不重写，明确拒绝不再启动。

6. **派发意图、独立回执和材料使用记录分开提交。** 在发送前后中断，父记录可能仍像一个可继续的登录等待。现在[账号执行](../../internal/replenish/account_execution.go)在原有检查点设置 `transferPending`，材料使用完成后才清除。[交接恢复](../../internal/replenish/account_transfer_wait.go)只核对原操作和独立派发证据。原编号不存在、前序尚未收尾、目标或子任务不符均不能创建替代工作。显式结束只释放等待，原未知结果、冷却和防重保护继续有效。

   成本较高，重点风险是重复发送或把收尾失败当作成功。验收看 `TestAccountTransferIntentProtectsAbandonedSend`、`TestAccountTransferCheckpointKeepsPriorCredential`、`TestResumeRunNeverCreatesOrRebindsAnOperation`、`TestPoolTransferEndHTTPKeepsIndependentAccountFence`。中断后不得再触发新登录或相同上传，原编号和已确认前序保持不变。

### P0　混合来源和业务结案

7. **回退时的库存和额度基线不一致。** 账号准备或上传前复核更新了远端观察，旧分支可能继续用复核前的库存，曾出现有合格凭证却报告库存为空。等待后还会把最初的 `count_low` 改成 `satisfied`。现在[补充主循环](../../internal/replenish/round_sources.go)用一份 `roundObservation` 同步更新摘要、库存和限额，移除分散的账号回退和发送后观察分支。未发送可让出名额，已发送的明确拒绝仍消耗本轮发送次数。终止或达标也保留原操作的待核实计数。

   成本中等，回归风险是遗漏来源顺序、取消或候选资格。验收看 `TestRoundSourceReviewFallback`、`TestRoundSourceTriggerAfterWait`、`TestRoundSourceCanceledAfterUnsent`、`TestRoundSourceRefreshReceiptsAfterWait` 及 `TestAccountPoolRepairPipelineWaitsForRealTerminalBeforeFreshInspection`。同一轮换来源不越过新观察，不重启另一条上传链。

8. **一次保存可能被同一额度读数重复触发，或被提前批次重复扣减。** 数量、额度和提前条件可同时成立。旧判断把部分重叠情况当成提前补充，绕过额度读数去重。非空切片省略规则还会把实测空集合和未观测混为一谈。[容量核算](../../internal/replenish/round_capacity.go)同[发送前判断](../../internal/replenish/delivery_condition.go)共用需求和余量规则。普通缺口先处理，提前补充取剩余批次和实际余量中较小者。同轮未列出的已保存项预占余量，已列出但健康未知的项不重复预占。空读数集合沿用原字段保存为 `[]`。

   成本中等，回归风险是少补或过量补充。验收看 `TestQuotaAdvanceCachedOwnerDispatch`、`TestQuotaEmptyReadingSurvivesAccountWait`、`TestAdvanceHeadroomCountsEachUnlistedSaveOnce`、`TestAdvanceHeadroomAtReviewAndFinalObservation`。同一合成所有者的剩余额度连续为 5% 且同时命中提前条件，两种来源顺序均从两次写入变为一次，等待新读数，提前批次不扣减。

9. **顶层完成与逐项证据不等价。** 构造日志中，缺失原领取、读回属于另一代、代理错误被标为已保存、清理结果仍未知都可能被局部标记掩盖。[结案判定](../../internal/replenish/settlement.go)核对时间、阶段、账号准备与派发、按序的领取和回复、成功与发送计数上界，再按目标验证清理。旧版可缺少阶段或计数。送达后仍待健康检查、发送前明确拒绝、其他操作的历史占位都保留各自的含义。

   [控制读取](../../internal/replenish/control_receipt.go)按原操作投影后来确认的 CPA 删除和本地刷新证据。[轮换核对](../../internal/inventory/rotation.go)要求同一操作的领取、刷新意图、待保存、下一代确认和领取归还。材料保存与归还之间退出仍有待办。展示不触发该项私有结案检查，原始回执不改写。成本与回归风险较高，尤其要防止旧文件永久卡住。验收看 `TestSettlementRequiresOriginalBoundReceipts`、`TestSettlementPreflightRefusalDoesNotReopenAnUnsentRound`、`TestSettlementRequiresLocalRotationConfirmation`、`TestReadRecoveredRotationBindsOriginalDeferredSave`。双目标注入保存失败后只能本地恢复，整条路径一次刷新、零上传，原文件字节不变。

### P1　恢复、历史与维护成本

10. **独立等待的入口和权限原先不对称。** 仅从 `waiting_account` 推断无法区分旧自动补充、手动执行和 v3 父轮次内部维护。旧自动等待可能找不到处理入口，过宽的独立结束又会绕过原父轮次。现在[独立等待](../../internal/console/pool_manual_wait.go)要求原操作、动作、等待索引、策略和连接匹配，旧自动操作还核对运行格式与调度归属。v3 始终由[父轮次结束](../../internal/console/pool_pipeline_resolve.go)处理。收到响应前切换页面、响应丢失或用户确认期间状态变化，只能重新核对。

    成本中等，回归风险是误放行另一目标的任务。验收看 `TestPoolLegacyWaitRequiresBoundExplicitResolution`、`TestAccountWaitEndRechecksAllWorkers`、`TestFrontendMonitorInterruptedAccountTransferNeedsExactReadAndConsistentSummary`。真实等待输入、工作线程收尾和无法证明已退出的情况都不能结束。

11. **旧调度指针、当前文件和归档之间存在提交窗口。** 状态与归档分别写入，旧历史只校验部分文件，可能混合不同快照。后验凭据短暂不可读时，旧维护操作还有被另一个父轮次接管的风险。现在[调度引用](../../internal/replenish/schedule.go)区分有标记的计划、最早的无间隔旧记录与现代未标记操作。控制决策重新核对原指针和终态。[归属索引](../../internal/console/pool_pipeline_history_index.go)和[状态读取](../../internal/console/pool_pipeline_storage.go)检查文件身份、当前版本、原编号和唯一父归属。同父归档先落盘时以当前文件为准。恢复失败后的锁竞争和显式检查不能自行消除保存限制。

    成本中等偏高，回归风险是合法崩溃重试被拦截或旧时间被覆盖。验收看 `TestPoolPipelineHistoryChecksCurrentJournalVersion`、`TestPoolPipelineRestartsSameOwnerAfterArchiveBeforeState`、`TestPoolPipelineArchivedScheduleKeepsOneOwner`、`TestPoolPipelineRecoveryBlocksNewWorkUntilRechecked` 和 `TestScheduleResumeRechecksOwnershipUnderTargetLock`。同一目标和操作最多一个父归属，临时失去证据不新增归档、不重新派发，证明恢复后沿用原截止时间。

12. **重复读取和重复投影。** 旧页面为摘要、编辑器和兼容数据多次独立读主文件，既增加读取也扩大观察差异的窗口。[状态快照](../../internal/replenish/automatic_overview.go)复用一次确认的策略集合。v1 读完独立文件后再核对主文件，v2／v3 核对内存绑定。只有显式迁移读取待归档字节。公有摘要不序列化完整策略或归档。成本中等，回归风险在错误配置被误认为已关闭。验收看 `TestAutomaticOverviewUsesOneAuthorityEvenForLegacyFiles`、`TestAutomaticSnapshotDetachesEditorPoliciesFromPublicSummary` 及 `TestAutomaticOverviewDoesNotTreatPartialPoliciesAsDisabled`。

### 集成交叉检查追加的风险与回归

13. **P0　旧调度在连接未确认时仍可通过。** 合成的 Sub2API 连接保存未确认，v1 独立库存自动任务仍可执行，v2 重存策略后重新打开了执行许可。此前只检查部分账户路径和策略总开关。[生效连接核验](../../internal/console/sub2_connection_authority.go)以同一确认状态约束[自动调度](../../internal/console/pool_pipeline_authority.go)和[执行前守卫](../../internal/console/pool_monitor_safety.go)，按实际目标判断。v3 启用提交也必须拒绝，避免已保存设置看似可用。成本较低，风险在误伤独立目标或禁止用户暂停。验收看 `TestSub2ConnectionLegacyInventoryHonorsPendingConfirmation` 和 `TestSub2ConnectionUnconfirmedV3AllowsPauseAndIndependentCPA`。确认前 Sub2API 不能自动执行，关闭总开关和切换独立的 CPA 仍可用。

14. **P0　首次准备与恢复必须区分。** 首次手动补充与保存策略同时争锁，旧流程可能留下没有 Jobs 回执的永久等待。另一个反例是尚未获得子任务租约就把竞争当成明确拒绝。[首次准入](../../internal/jobs/automatic_child.go)与执行前共用守卫，只对取得策略租约时的临时竞争重新检查，允许取消。[准备接口](../../internal/console/pool_account_source.go)只在尚未受理且有明确本地拒绝证据时撤回临时尝试。持久化不确定、已有同编号工作或重启后的意图不能以此重新入队。

    成本中等，回归风险是产生第二份执行或永久等待。`TestAutomaticChildFirstGuardRetriesOnlyTransientConflicts`、`TestAutomaticChildLeaseConflictIsNotProofOfRefusal` 和 `TestPoolAccountSourceManualExecuteWhileMonitorDisabledAndPreviewNeverLogsIn` 覆盖并发保存、维护、取消及明确拒绝。竞争保存应返回 409，已占用目标的原操作只登录和派发一次。未入队的明确拒绝不得产生新等待。

15. **P0　恢复后需要核对冷却归属。** 旧流程凭本轮已有派发直接跳过冷却。合成例中 A 收到明确拒绝后等待，B 成功保存并随后不再可见，A 恢复时又写了第三次。[冷却检查](../../internal/replenish/round_sources.go)在重新取得目标租约时读取目标时钟，只豁免原账号的成功时间或原领取、代次、配置相符的库存保存时间。拒绝消耗发送次数但不拥有冷却。成本较低，风险是把同轮后续名额误拦截。`TestRoundSourceResumeHonorsInterveningCooldown` 和 `TestRoundSourceCooldownOnlyExemptsOriginalSave` 验收两个来源。上述例子只保留原两次写入，同轮独立名额仍可用。

16. **P0　账号时钟和批次需要当前身份。** CPA 的全部来源列表隐藏了文件名和项目备注，旧账号已保存仍可能显示时间未知。切换范围或更换文件时，原批次曾提前释放名额。Sub2API 的旧缓存缺少组外项目备注，切换提前开关后会把其他组上的同一标记误当作隐藏备注。后者复现于状态展示，实际发送前另有实时复核。

    [CPA 适配器](../../internal/inventoryremote/cpa.go)按需保留已有列表的标记摘要。[账号时钟](../../internal/replenish/account_receipts.go)与[批次](../../internal/replenish/advance.go)共同核实唯一标记、当前可用记录、实例和原回执。CPA 还要求本次身份、额度所有者和文件引用匹配。Sub2API [缓存](../../internal/replenish/observation_storage.go)检查范围外标记，旧缓存或摘要损坏时只限制缺少证据的账号时钟。库存绑定、已用名额和删除权限单独判断。成本中等偏高，风险是引入额外请求、错误归属或保守漏算。验收看 `TestAdvancePriorCPAAccountAcrossObservationAndRestart`、`TestAdvanceCPAMovedQuotaOwnerKeepsOriginalBatch`、`TestAdvanceSameCPAFileDoesNotTransferOriginalClockToAnotherIdentity`、`TestAdvanceCPAClockRequiresCurrentEvidenceAtSend`、`TestAdvanceSub2CachedHiddenNoteDoesNotIgnoreAnotherGroup` 及 `TestStatusAdvanceRetainsPrivateSub2SelectionEvidence`。跨组重复、异主和损坏证据不能用于提前补充。状态重读不发远端请求。

17. **P1　预览和历史要能复现原计划。** 旧预览在优先凭证已经足够时仍查询账号，一处无关读取失败会否定整份计划。界面分别展示两个来源，顺序和“库存不足”文案还可能来自当前草稿或旧版本连接。[候选规划](../../internal/replenish/round_sources.go)保留本地库存统计，按策略选到本轮上限，有错误不发布半份计划。[共用候选清单](../../web/src/components/inventory/candidatePlan.jsx)按回执快照显示，旧版缺快照沿用凭证优先，账号仅显示序号。实时预览核对两个请求返回的策略及连接版本，过期后保留历史入口。

    成本较低，风险在旧格式和两个 GET 的到达顺序。验收看 `TestRoundSourcePreviewOnlyRequiresSelectedSources`、`TestFrontendMonitorPreviewHistoryUsesSnapshotOrderAndAnonymousAccounts`、`TestFrontendMonitorPreviewInlineUsesReceiptInsteadOfLivePreference` 和 `TestFrontendMonitorPreviewShortfallCountsBothSources`。预览不登录、不派发，切换草稿不改写历史。

18. **P1　前序本地占位与真正的未知发送需要分别恢复。** 先前的提前预留 A 暂时不可读时，写入 B 的未知响应仍可留下 A 的原 HTTP 状态与远端编号。旧规则要求占位没有这些字段，恢复会一直失败。另一个边界是恢复只剩本地告警的预留时，可能丢失 HTTP 状态，或把后来的 CPA 健康状态配给旧操作。[回执定位](../../internal/replenish/response_evidence.go)检查原编号的唯一归属，[前序恢复](../../internal/replenish/recovery_receipts.go)仅接受与原预留相符的残留字段，随后用独立库存事件核对操作、策略、配置、代次、目的地及结果。仍须独立证明送达。

    成本中等，风险是误认成功或重复核实末项。`TestRunRecoveryPriorReadFailureDoesNotRepeatUnsuccessfulReadback` 覆盖两种中断时点与有无预留的组合。重复按原号读取时，B 的失败读回合计一次。`TestRepairEarlierAdvanceRequiresIndependentReceipt` 验收原拒绝 400、保存 200、状态冲突、重复编号、原始代次及独立回执。旧版本的结案兼容另由 `TestPoolPipelinePreUpgradeGapRecheckedResolution` 验证。旧父已结案但未记录明确未发送时，禁止自动推进。只有派生结案判断不同且确认无活动时，才可显式结束原等待。原回执和待核实告警保留，篡改结果码或时间会被拒绝。

19. **P0　等待恢复时，缺失预留会放大空位。** 原恢复逻辑只还原额度读数，直接沿用计数和 `RoundSaves`。[名额核算](../../internal/replenish/round_capacity.go)无法区分未保存和保存记录缺失。两端都复现了总量上限为 2、单轮上限为 3、首笔保存暂不可见时，删去预留便累计发送 3 笔。把该保存连同计数改记为未发送也能复现。这组试验模拟可解码的部分日志损坏，未证明正常关停会产生这种损坏。

    [离开等待](../../internal/replenish/account_resume.go)先核对未决子任务是否已有独立派发证据。只有可能继续派发时，[检查点核算](../../internal/replenish/round_checkpoint.go)才逐项匹配原领取、跳过、账号派发、保存和计数。结构矛盾时保留原等待及索引，不增加远端请求。进入已持久化的续办阶段后，首次新观察还会用同一库存快照的历史事件核实原操作、实例、代次、结果、绑定和远端编号。矛盾时停止后续派发，以后只按原号核对回执。显式结束等待仍单独核实执行是否退出。

    成本中等，主要风险是历史等待、明确拒绝、临时不可见或刷新后代次更新导致误停。验收看 `TestAccountWaitRefusesIncompleteRoundBudget`、`TestAccountWaitVerifiesPriorCredentialDelivery`、`TestAccountWaitVerifiesPriorAccountDelivery`、`TestAccountWaitKeepsSharedCapacityAcrossSuspension` 和 `TestRoundSourceResumeHonorsInterveningCooldown`。恢复完整记录后只发送到总量 2，已发送的拒绝仍占单轮名额。`TestAccountWaitKeepsRemovedCredentialReceipts` 在两个目标各模拟三笔已保存但暂不可见的凭证，移除最后一笔的本地材料后，仍按原回执核对冷却和已用名额，只补到第四笔。

20. **P1　候选回退和等待会重复计算同一份工作。** 同一名额发生账号占用或凭证本地拒绝后，旧分支可能对下个候选重复整段延时。若每次复核耗时 300 秒，两次就会用完 10 分钟的单次执行期限。这是按配置上限推导，实测使用 1 次、1 秒的复核。资格跳过早于领取，原先只从已尝试和已领取条目重建进度，恢复后同一过期凭证会展示两次。

    [主循环](../../internal/replenish/round_sources.go)将[延时复核](../../internal/replenish/pre_upload_review.go)的有效期绑定在当前名额。发送、等待或复核失败都不能传递一次通过结果。恢复时从原领取和逐项跳过重建本轮已尝试集合。成本较低，风险在新名额漏检、回退后缺口消失及新库存不再参与。验收看 `TestRoundSourceReviewPerSlot`、`TestRoundSourceReviewFallbackRechecksGapAtSend`、`TestRoundSourceReviewDoesNotSurviveWait` 和 `TestRoundSourceResumeKeepsSkippedCandidates`。每次实际发送仍有独立终检，已跳过的凭证只记一次。

21. **P0　页面状态覆盖了独立恢复的阻塞依据。** 集成时复现手动等待核实失败、配置短暂读取失败、配置恢复后立即检查的序列。原本只看页面发布状态，结果在没有重查手动等待时启动了新轮次。结束另一个父轮次也会覆盖这项阻塞。这个反例针对协调器的保存屏障和派发准入，实际写配置还要通过独立库存检查。

    [协调器](../../internal/console/pool_pipeline.go)分别保留手动等待与排程的核验结果，供保存、显式检查和[状态展示](../../internal/console/pool_pipeline_status.go)共用。父轮次只缓存已确认的状态，查询时叠加当前阻塞。两项核验结果只在当前进程内生效，重启仍按磁盘上的实际任务恢复。离线可复查原目标的本地排程，确认空闲后允许修复连接。单独的配置错误也允许修复。成本中等，主要风险是覆盖更早的失败或长期误阻塞。验收看 `TestPoolPipelineRecoverySurvivesUnrelatedConfigurationFailure`、`TestPoolPipelineRecoveryRequiresItsOwnEvidence`、`TestPoolPipelineCanceledRecoveryMatchesBarrier`、`TestPoolPipelineDistinguishesServiceFaultsFromParentCorruption` 和 `TestPoolPipelineUncertainPolicyCanBeRepairedAfterTick`。

    交叉复核又复现了两处边界。手动等待已核实、旧版检查被取消时，缓存的阻塞提示与保存屏障不一致。旧排程已读到、接管写入前取消或报错时，过早清除的标志让保存屏障返回空闲。现在接管成功后由原父轮次持有阻塞。写入结果不确定时，只接受同一目标、操作号和轮次号并通过目录持久性与归属核验的记录。读取本地排程同时返回部分内容与错误时，只记录需要重查的目标，不能凭部分内容建立新的接管关系。CPA 仅修复模式仍可在读回成功后独立观察。验收看 `TestPoolPipelineLegacyCancellationAfterManualConfirmation`、`TestPoolPipelineScheduleHandoffRequiresCommittedParent`、`TestPoolPipelineOfflineCanConfirmRepairedLocalSchedule` 和 `TestPoolPipelineRecoveryChecksOriginalSchedule`。接管写入失败时无派发，后续只按原号恢复或核实结束。

    [结束等待](../../internal/console/pool_pipeline_resolve.go)返回原轮次的归档。[页面](../../web/src/hooks/poolMonitor.js)只在目标、轮次、版本、结束时间和状态全部符合时确认成功。即使响应丢失，读回已结束的原轮次也不会把独立的 `recovery_unconfirmed` 阻塞误判为归档失败或允许再次调度。`TestFrontendMonitorResolutionKeepsIndependentRecoveryGate` 使用后端序列化结果验证正常返回和读回路径。

## 资源边界与复验方法

没有把吞吐量或跑分设为目标。下列数字只对应列出的样本和指标，不能外推到整机 CPU、内存或所有文件系统。

| 局部检查 | 实测 | 如何复核 |
| --- | --- | --- |
| 一次 `GET /api/pool-monitor` 的主配置全文读取 | v1 从 9 次到 2 次，v2 从 3 次到 1 次，v3 从 2 次到 1 次。每种版本连续两轮结果一致，上游请求为 0 | 在隔离副本用 Go overlay 给 `readPoolMonitor` 入口加原子计数，分别用三种合成配置，初始化后清零，再调用 `readPoolV3Editor` |
| 同一请求的堆分配 | v1 每次从 520 次降到 400 次，v2 从 356 次降到 337 次，v3 从 349 次降到 335 次。各版本前后响应长度相同，上游请求为 0 | 两版共用合成的 `newPoolV3LegacyFixture`，由 `frontendRequest` 访问实际处理器。计入本地 HTTP 测试封装，未计入浏览器 |
| 空闲和等待时的堆分配 | 每次空闲检查从 188,118–189,050 B 到 188,390–188,521 B，等待输入时从 197,652–198,638 B 到 197,940–198,340 B。区间重叠。单独读取单个子任务的状态卡均为 96 B、1 次分配 | 合成 `newPipelineFixture` 设定未来的下次时间或一个等待输入的子任务，复查版本、写盘及派发计数保持不变。模拟依赖不代表实际服务的全部成本 |
| 等待轮询 | 未变化的父轮次无新增写入，原编号和版本保持 | `TestPoolPipelineOrdinaryWaitingDoesNotRewrite`、`TestPoolPipelineWaitingJournalIsStableAndResumesUnderOriginalID` |
| 重复启停与关闭超时 | 两版连续启停 25 轮后均为 2 个协程、6 个文件描述符。保留一个尚未退出的操作，用已经取消的上下文调用 24 次关闭，协程数在原版从 2 变为 26，新版仍为 2。释放操作后两版均回到 2，全程观测到的文件描述符数为 6 | 以同一 `newPipelineFixture` 每轮调用两次 `Start` 和一次 `Stop`。以 `begin` 保持活动计数为 1，取消关闭等待后核对计数。单逻辑处理器，两次试验结果一致。原版的额外等待者在清理后退出，不能推断存在永久泄漏 |
| 启用一次延时复核的 Sub2API 单次发送 | 本地回退前后实测，一个账号占用时列表 5 次降为 4 次，两个账号占用时 6 次降为 4 次。凭证未发后回退账号亦从 5 次降为 4 次。两次实际发送共 7 次列表读取 | `TestRoundSourceReviewFallback`、`TestRoundSourceReviewPerSlot`。单次正常发送包括初判、延时复核、发送前检查和发送后观察 |
| 历史热页 | 100 和 1,000 个轮次各读取 15 条当前页正文。目录枚举、版本检查及冷启动建立索引仍有成本 | `TestPoolPipelineHistoryWarmPagesLoadOnlySelectedCycleBodies` |
| 同一观察内复用两份账本 | 在仅本项目范围，预览中账号和手动上传账本各从 2 读降至 1 读。一次含三次观察的执行各从 6 读降至 3 读。重启状态仍各 1 读 | 在 `TestAdvancePriorCPAAccountAcrossObservationAndRestart` 中分别计数账号与手动账本加载。只在一次清单范围内共用，跨观察重新读 |
| 预留投影 | 三个名额的 CPA 合成夹具中，凭证优先从 6 次投影降至 3 次，账号优先从 5 次降至 2 次。账号优先的额外逐项批次读从 5 次降至 0 次。两种顺序的模拟服务均保持 70 读、3 写 | 在三份已有账号的合成批次，计数 `advanceResult` 和批次核对直接调用的 `readAccountDelivery`。同轮已核实的末项健康状态同步到预留，重启仍核对独立回执 |
| 批次查找 | 同一已读账本中有 10,000 个等长 32 字符编号时，单次中间位置查询的堆分配从 14 次降为 0 次 | 用 `testing.AllocsPerRun` 对比按文件名二分查找的两种写法。等长编号直接比较，异长仍按完整文件名。共同前缀及不同实例由 `TestProjectReceiptLookupUsesExactFilenameAndInstance` 覆盖 |
| CPA 账号时钟 | 一次预览和重启状态读取合计，全部来源为 1 次列表、0 次下载、1 次额度查询，仅本项目为 1 次列表、1 次原有下载、1 次额度查询 | `TestAdvancePriorCPAAccountAcrossObservationAndRestart` 核对模拟服务请求计数 |
| 账号摘要校验 | 重构过程中把摘要解码改用固定缓冲区。该步前后，5 个账号的单次结案检查堆分配从 5 次降为 0 次，100 个从 103 次降为 3 次。100 条凭证仍为 6 次 | 隔离合成回执上用 `testing.AllocsPerRun` 对比该步，包含归属去重表。并非与开工版本整条执行链的对比 |
| 等待恢复的预算校验 | 同一新增校验的两种写法，复用原操作索引后，1 和 5 条未发送记录均为 672 B/次。100 条从 19,336 降至 9,024 B/次，1,000 条从 343,688 降至 153,104 B/次 | 用隔离的 `BenchmarkAuditRoundBudget` 合成未发送的凭证领取，固定 100 次，两轮 `-benchmem`。对比对象是核验索引的实现，不代表完整请求的分配或耗时 |

上述状态请求、空闲和等待的分配测量在开工副本和本轮副本分别运行两次。每次用单个 Go 逻辑处理器，先预热 4 次，再做 3 组各 20 次调用。每组开始前回收垃圾，组内暂停自动回收，取 `runtime.MemStats` 的 `TotalAlloc` 和 `Mallocs` 差值除以 20 后的整数。表中列出 6 组的范围。该指标是累计分配量，不能推算常驻内存。

为保证正确性，恢复时会重新检查本地原始证据。首次确认和文件替换可能需要同步目录，缺乏可靠文件版本的平台不能复用某些证明。旧父归属冲突或首次重启恢复可能读取历史头部。逐项结案使用随本轮条目数增长的临时去重集合。CPA 开启提前补充时检查现有清单中的标记，摘要表随匹配标记数量增长。Sub2API 增加范围外标记摘要和可选的检查标记，省去范围外纯创建时间摘要。只读复核时不构造不落盘的选择摘要。继续遵守原有观察和日志上限。上述调整可能改变单次核验的 CPU、内存或缓存字节数，没有对全部平台和负载证明资源总量恒定。

## 共享文件与兼容范围

号池专属的 `internal/console/pool_*.go`、`internal/replenish/`、监控 hook、监控表单及记录组件承担主体改动。下列文件会被其他功能或构建共同使用，便于并行开发时核对。

| 路径 | 本轮变更与边界 |
| --- | --- |
| `internal/console/server.go`、`monitor.go`、`sub2_connection_authority.go` | Sub2API 连接请求与绑定状态、分组精度、旧凭据迁移和原绑定核验，保留原路由。没有改动 CLI 启动行为 |
| `internal/console/cpa_settings.go`、`integration_settings.go`、`pool_connection_update.go` | 将连接写入、确认和回执采集限制在互锁内，返回 HTTP 前释放。沿用邮件、代理等配置原有校验 |
| `internal/console/credential_inventory.go` | 库存连接复核、分组和时区，独立等待增加可选 `expectedAction`。缺省保留手动 `execute`，旧版自动必须显式匹配 |
| `internal/jobs/automatic_child.go` | 仅自动子任务的首次准入、竞争、退出和持久化证据。普通手动任务和账号目录接口不变 |
| `internal/settings/repository.go` | 受保护 Sub2API 设置的发布确认、文件身份及版本回退保护。保留私有恢复读取，其他服务不使用这套发布状态 |
| `internal/inventory/rotation.go` | 增加只读方法 `ReadRecoveredRotation`，不改写库存条目和材料格式 |
| `internal/inventoryremote/cpa.go`、`types.go` | 在 CPA 提前补充读取上下文内保留标记摘要。新观察字段不序列化，原文件引用计算方式不变 |
| `internal/sub2api/monitor.go`、`upload_settings.go` | 兼容嵌套旧配置，拒绝歧义。共用完整分组校验，保留整数、整数字符串、去重和显式清空。含无效值的列表整项拒绝 |
| `internal/replenish/storage.go`、`observation_storage.go`、`manual_upload.go` | 沿用已有文件名和版本，区分空读数集合和缺失，观察新增私有可选信息。明确手动选择仍按用户选择执行，中断时按原操作投影 |
| `web/src/app.jsx`、`web/src/components/shell.jsx` | 监控页面的等待核对入口、目标与活动状态、恢复告警。未调整账号管理专属生产组件、列表、筛选、详情、批量或回收站操作 |
| `web/src/lib/inventory.js`、`inventoryPolicy.js`、`inventoryRunPresentation.js`、`poolPipeline.js` | 统一校验策略、阶段、原等待所属任务、回执时间、混合候选及中文提示。历史缺省字段在有独立证据时兼容 |
| `web/dist/`、`cmd/tosub2/web/dist/` | 由构建工具同步生成，更新两个入口和各自的带哈希脚本，移除被替代的脚本。未手改生成物 |
| `docs/inventory-protocol.md`、`docs/inventory-storage.md` | 同步接口、可选字段、证据使用范围和旧版本处理 |

补充并行分工要求前，已调整四个账号页测试夹具以使用当前统一目录、导航、行禁用和条件读取语义。分别为 `internal/console/frontend_account_page_scope_browser_test.go`、`internal/console/frontend_account_visibility_browser_test.go`、`web/test/account-page-scope.jsx`、`web/test/account-visibility.jsx`。分工后本轮未再编辑这些文件。另有 `internal/console/request_json_test.go` 和 `account_pool_repair_pipeline_test.go` 随共享回执入口迁移，仍检查错误脱敏和实际恢复结果。
