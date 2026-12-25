# Sub2API 401 清理与巡检记录归档

2026 年 12 月 24 日 UTC。本文补充[四模块验收](../functional-review-2026-12-24.md)。原有 401 保护要求本轮重登出现明确拒绝。追加要求允许另一种情形，即本轮确认本地既无账号也无纯凭证，且远端复查仍为原 401。该变更只影响 v3 同时开启自动重登和远端自动清理时的新巡检。

## 为什么以前一直保留

重登按邮箱找可登录的账号。没有账号就没有登录子任务，也不可能得到本轮登录拒绝。旧版把所有跳过项留在保护名单中，因此“未匹配本地登录账号”会一直伴随保留结果。只要有纯凭证，跳过重登并保留就是正确行为。只看这个计数无法确认本地两类记录都缺失。

第一轮补充修复已把本地缺失与登录拒绝分开，但对带上传标记的账号要求本机签发。两条实际保留记录分别显示库存归属冲突、账号交付冲突。合成实验发现，合法唯一标记在本机从未出现时也会进入这两个分支。根据[来源契约](../inventory-protocol.md)，“不限来源”允许外部导入。最终实现区分“查无引用”和“存在引用但无法核实”。后者继续保留。查无引用也不能推断实际上传者是谁。

## 关键判断

下表每一行的候选都受当轮保存的版本、分组、来源、排除套餐和清理上限约束。任何保留原因都优先于新派发。首次检查、重新观察和发送前复查必须分别通过。

| 入口与对象 | 数据、时点与优先级 | 操作、结果和恢复 | 代表测试 |
| --- | --- | --- | --- |
| 新巡检的原 401 | 父轮固定目标和策略版本。只接受明确的账号级 401，不能用管理请求失败、状态文字、临时限制或历史失败代替 | 双开先重登，保留顺序偏好。已有登录账号只接受本轮明确拒绝且子任务已结案。等待输入、收尾、回传或保存不确定时继续等待 | `TestPoolSub2RepairPrecedesAutomaticCleanup`、`TestPoolSub2RepairAndRateLimitAreIndependent`、`TestSub2CleanupAccountStatusEvidence`、`TestAutoRepairTransferPauseAndPlanEvidenceSurviveRestore` |
| 未匹配登录账号 | Jobs 核对活动和回收记录、CLI、独立输出和授权历史。同一规范化邮箱，或同一成员与工作区，任一命中都保护。不同工作区不能抵消相同邮箱 | 不创建登录任务。回收或占用时保留，恢复、清理结案或解除占用后重新核实。不能从一次查找失败推定缺失 | `TestAccountAbsenceStatesShareDecisionWithHold`、`TestAbsentAccountsProtectsHistoryUntilPurge`、`TestAccountAbsenceDetachedAndSupersededIssuedGrants`、`TestAbsentAccountsBindsRenamedMemberToWorkspace` |
| 纯凭证与本地移除 | 库存检查当前索引、别名、材料和刷新目录的属主、移除记录、原始事件与未决转交。只有确认完成的移除才表示缺失 | 有纯凭证时不登录、不删除。缺索引的目录无法排除同邮箱异工作区，保留相关候选，不打开材料。补齐证据后再判断 | `TestPoolSub2CleanupRequiresConfirmedLocalAbsence`、`TestSub2CleanupAbsenceChecksRemovedOwnership`、`TestSub2CleanupAbsenceOrphanedLocalMaterial`、`TestSub2CleanupAbsenceUnindexedOwnerAcrossWorkspaces` |
| 不限来源与仅当前项目 | 在错误列表首次记录版本与签发关系。显式标记必须合法，并在重新观察和发送前的完整可见清单中唯一对应原编号，包括其他分组。仅当前项目仍需本机归属 | 不限来源可接纳查无本机引用的标记。已知签发者丢失、更换、重复、移位或本机曾拒绝该标记均保留。普通备注不证明本机归属 | `TestPoolSub2AbsenceChecksOwnershipInFullListing`、`TestSub2StockIssuerExternalRequiresExplicitPlanAndFreshOwner`、`TestSub2StockIssuerPinsOriginalSource`、`TestSub2CleanupAccountIssuerPinnedAcrossObservations` |
| 库存与账号上传相遇 | 核对原库存操作、独立回执、巡检索引、手动上传证明、账号交付及原父任务。具体标记跨连接复用有冲突，只有编号或邮箱在其他实例相同不构成冲突 | 历史只能否决。仅有父任务、缺子回执、转交未完成、同一编号换了标记类型时保留。原操作完成且相关证据一致后重查 | `TestSub2StockIssuerReceiptOnlyControls`、`TestSub2CleanupStockObservationIsOnlyAVeto`、`TestSub2CleanupAccountExternalMarker`、`TestSub2CleanupManualForeignMarkerIsNotExternal` |
| 同轮等待、重启和服务恢复 | 受保护编号随父轮持久化，缺失证据与版本摘要只留在本次运行内存。已有维护操作号优先 | 先等其他重登子任务全部结案。重启可续办原维护，不补发重登，也不沿用缺失授权，下一个新轮次再判 | `TestPoolSub2AbsenceWaitsForOtherChildAndDoesNotSurviveRestart`、`TestSub2AbsenceRequiresLiveCycleAndHeldProof`、`TestPoolSub2RepairProtectionSurvivesRestart` |
| 删除前与本地导入竞争 | 核对账号 ID、OAuth 身份、版本、分组、设置、标记和诊断。发布原操作意图后，在相关本地租约内重查两类记录和交付，持有至请求结束 | 先取得占用者继续。缺失候选确定未发且单项发生变化才让出名额。共享存储失败停轮，发送不确定按原号核实，不自动重发。独立 429 仍按原策略处理 | `TestPoolSub2AbsenceHoldsBothSourcesUntilResponse`、`TestPoolSub2LocalChangeReleasesSlotForIndependentRow`、`TestSub2DeletionIntentLocalVetoRequiresBoundReceipt`、`TestPoolSub2RepairChangedDiagnosticKeepsOriginalAccount` |
| 结果与页面读回 | 清理回执的 `repairDecision=local_absence` 只标明筛选时已确认缺失。确认删除须同时有原操作的 `outcome=deleted`、`code=delete_confirmed` | 未发送、被拒绝、未知和已确认分别展示。只读历史不触发远端请求。页面不从缺失计数推导删除成功 | `TestPoolSub2AbsenceRetainedReasonsAndRecovery`、`TestFrontendMonitorHistoryRejectsIncompleteOrCrossBoundPipelineRecords`、`TestFrontendInventoryProtocolInBrowser/sub2-cleanup/local-absence` |
| 已结案巡检列表归档 | 清单精确匹配类别、目标、操作号和 UTC 开始时间，并复核当前结案证据。匹配到未决、证据变化或清单损坏，保留可见 | 统一、兼容与摘要列表在分页前过滤。按原号查回和调度恢复仍读原始回执。维护时移开清单即可恢复显示 | `TestPoolHistoryArchiveFiltersListsBeforePagingAndKeepsExactReceipts`、`TestPoolHistoryArchiveNeverHidesPendingRunOnSameKey`、`TestRunHistoryArchiveAndAccountPositionsTrackValidatedGroups`、`TestRunHistoryArchiveUnconfirmedCPAProof` |
| 双目标历史和账号任务定位 | 按目录、原文件版本与完整性校验结果复用数据。只在有未结案记录、独立核实或账号任务的分组创建位置表。冲突时回读原文 | 常规首页不加载整份历史。修改内容或归属后旧标记失效。稀疏双目标测试保留 44 KiB 上限，最坏形态每目标 352 KiB | `TestRunHistoryArchiveSparseFootprint`、`TestRunHistoryWorkingSet`、`TestRunHistoryRangeFootprint`、`TestRunHistoryCapacityMatrix` |

## 回执与恢复

[控制台](../../internal/console/pool_sub2_absence.go)合并各处的否决理由。[库存](../../internal/inventory/sub2_cleanup.go)与[账号交付](../../internal/replenish/account_receipts.go)分别核对签发关系，使用[同一份本轮证据](../../internal/inventory/sub2_marker.go)。[清理服务](../../internal/replenish/sub2_cleanup.go)分配名额并提交结果，[目标适配器](../../internal/inventoryremote/sub2_cleanup.go)负责最后一次复查和唯一一次传输。后续如果来源范围调整，只需更改父轮给出的范围条件，两个上传来源仍独立核实原操作。

| 逐项原因码 | 含义与下一步 |
| --- | --- |
| `cleanup_account_retained`、`cleanup_account_output_match` | 账号或回收记录存在，或目录、CLI 和历史导出证明有关联。先核对相应本地资料 |
| `cleanup_account_occupied` | 已有操作占用相关账号，等其退出 |
| `cleanup_account_index_unavailable`、`cleanup_account_output_unavailable`、`cleanup_account_unavailable` | 索引、输出或其他账号状态不可确认，恢复可读性或等待提交完成 |
| `cleanup_credential_present`、`cleanup_credential_pending` | 有纯凭证或相关操作未结案。跳过重登，核对凭证和原操作 |
| `cleanup_credential_conflict`、`cleanup_credential_unavailable` | 库存归属或回执不符，或无法读取、确认库存。核对历史与存储。若观察阶段已经失败，可能只返回 `inventory_unavailable`，没有逐项回执 |
| `cleanup_delivery_conflict`、`cleanup_delivery_unavailable` | 账号交付或标记有冲突，或交付记录不可核实。核对父轮、子操作及手动上传记录 |
| `cleanup_identity_conflict`、`cleanup_identity_invalid` | 标记重复、移位或身份无效。核对完整可见列表及原账号身份 |
| `cleanup_local_unconfirmed`、`cleanup_relogin_not_failed` | 本地证据无法细分，或本轮没有取得足够清理依据。保留，下一轮重新观察 |
| `cleanup_account_changed`、`cleanup_local_changed`、`cleanup_local_unavailable` | 复核发现远端变化、本地归属变化或发送前本地资料不可用。最后一种停止后续派发 |
| `cleanup_limit_deferred`、`cleanup_verification_pending` | 本轮名额已用完，或上次删除仍待核实。前者等下一轮，后者先查原号 |

## 反例与开销

- 首次 28 个合成用例中，旧版有 3 个应当清理的正例始终未发送，6 个应进入发送前复核的反例过早被挡住。其余 19 个对照符合预期。新增测试还覆盖重启、等待、原始回执、来源、损坏和恢复。
- 含外部标记的全链路测试在中间版本有 9 个子场景失败，涉及两种未签发标记、重复标记、实际存在的纯凭证以及删除前的变化。另复现单项重复阻塞无关 429、同编号跨类型漏查、标记跨实例冲突和归档隐藏未决记录。
- 普通备注和无标记记录无需扫描独立库存标记回执。带标记且仍可清理的候选按批检查公开回执。账号父任务沿用运行历史的文件版本检查，各组只记录可能含账号子任务和未结案项的位置。位置碰撞增加核对次数。索引仍受每目标 352 KiB 上限约束，没有新调度器。目录很大、初次构建或版本不可用时仍需读取更多文件。
- 额外容量测试复现两份索引在追加与更新后合计 46,914 字节，超过原 44 KiB 上限。把固定分配改为按需分配，保持每张表 128 位。相同磁盘夹具重跑竞态检查，冷读合计 37,284 字节、更新后 40,834 字节。新增的默认内存夹具从 46,914 降到 40,802 字节。各组都有两张表、子项筛选和分段标签时，单目标最坏形态测试为 359,428 字节。这里按结构和底层数组容量计，不含分配器取整、临时工作区或进程总内存。
- 重登回传暂停的恢复测试曾在执行器尚未释放时提前继续，竞态模式复现 13/100 次。测试现在固定在收尾回调中尝试暂停并确认拒绝，释放后再暂停、重启和核对。业务准入保持不变，修正后普通和竞态各 100 次通过。

## 4399 的实际结果

2026-12-25 更新后，本机 4399 使用仓库的 [Dockerfile](../../Dockerfile) 和 [默认 Compose 配置](../../compose.yaml)。旧运行数据卷已删除，新实例只挂载新建的 `/data` 卷，使用私有权限的明文 JSON。未挂载密钥卷，未迁移旧数据。后续更新请按 [Docker 部署说明](../go-deployment.md#docker) 操作，保留现用数据卷。

以下是切换前使用加密存储镜像时的历史验收结果。相关账号、策略和回执未带入新实例。

1. 启用维护并确认排空，停服后备份数据卷并逐文件比较。密钥卷保持只读。仅增加[私有归档清单](../inventory-storage.md#巡检记录归档)。原有 12,124 条中，确认结案并从常规列表归档 12,110 条，其中 Sub2API 10,344 条、CPA 1,766 条。保留 12 条手动上传与 2 条旧自动操作的未完整回执。归档不释放磁盘空间。恢复调度后正常产生新记录。
2. 发布 401 规则修复版 r4 时，列表为 14 条保留记录加 51 条新记录。新旧程序的历史、兼容列表和摘要条数一致，原父子操作号可查。程序摘要、4 份静态资源、账号总数与配置核验通过，原自动巡检、重登、清理、来源和每轮 1 条的上限未变。
3. 恢复原定时巡检后，第一轮确认删除最早报告的 401，另一条因上限暂缓。第二轮确认删除另一条。两轮均为本地缺失，各发送一次，重登和待核实均为零。按原操作号读回两份确认回执，最新完整观察不再含这两个编号。第三轮发送和删除均为零。没有手动补发远端操作。

合成测试只用临时目录、模拟 HTTP 和测试密钥。上述实例结果仅限经授权的本机 4399。未导出账号、请求头、标记或业务原文。回退前先维护排空并保全最新回执，核实旧程序兼容当前格式，不用早期备份覆盖后续写入。远端已确认删除不可由本地备份撤回。上游只支持按编号删除，无法消除外部客户端在最后一次读取和删除之间修改记录的窗口。
