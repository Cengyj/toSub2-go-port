# 号池、账号、回收站与服务配置核验记录

2026-12-24，macOS arm64，Go 1.27.4。对象为开工时的工作树，分支 `main`，基准提交 `52cf127`。开工时无暂存改动，已有 361 个修改、40 个删除和 2,532 个未跟踪文件。本记录按开工副本核对增量，历史部署记录不计入本轮结果。

下列数字和环境记录来自首轮四模块验收。后续经确认新增了本地无账号且无纯凭证的 401 清理规则和已结案巡检列表归档，见[追加规则与验收](unified-monitor/absence-review-2026-12-24.md)。

## 目标与完成条件

用户要对**自己确认过的对象和目标**执行一次操作，随后知道实际发生了什么。决定结果的是当前身份、授权和服务配置，独立开关、占用与剩余名额，以及当前操作的提交证据。页面可以展示上次读到的内容。执行依据需要在服务端重新取得。

- 浏览目标、预览和查看历史不提交策略或派发补充。主动查询和探针按各自开关受理，结果必须归属于原对象。重复点击、迟到响应、换连接和重启不构成重新执行的授权。
- 明确未发送或拒绝允许按原因修复后重新确认。已受理仍可能在等待输入、执行器退出、落盘或交付。部分完成只计可归属到本次的确认项。未知结果先按操作号、版本与内容或权威清单核实。
- 完成需要本地提交、用户看到的回执及重新读取的状态相符。服务配置的保存、运行时应用和外部服务可用性分别判断。外部条件写入能力、跨主机并发和真实服务的行为不能从本地模拟推断。

下表的“修”表示开工时或整合中复现偏差后修正，“验”表示保留已满足意图的行为并复核。每行最后一列列出可直接检索的代表测试。完整规则另见[监控 v3](unified-monitor/README.md)、[自动修复](unified-monitor/automatic-repair.md)、[目录](account-directory.md)、[回收站](pure-go-runtime/recycle-bin.md)、[协议](inventory-protocol.md)与[存储](inventory-storage.md)。

[生产启动](../cmd/tosub2/main.go)先取得实例所有权、恢复任务，再初始化控制台和各策略。初始化成功后才启动执行器、监控、查询、探针、库存和回收服务。退出时先停 HTTP，再关闭控制台资源，最后等 Jobs 提交。[CLI](../cmd/tosub2/cli.go)受同一数据根的维护租约限制。[应用层](../internal/application/account_insight_controller.go)负责使用当前授权并持有操作租约。页面不接管提交或恢复工作。

## 一、号池监控

页面由 [poolMonitor.js](../web/src/hooks/poolMonitor.js) 管理两份草稿。服务在 [pool_monitor_check.go](../internal/console/pool_monitor_check.go) 和 [pool_policy_save.go](../internal/console/pool_policy_save.go) 受理，定时器与手动巡检进入 [pool_pipeline.go](../internal/console/pool_pipeline.go)。Jobs 执行账号子任务，补充服务负责同轮的派发与回执。历史记录独立读取父轮次、子任务和维护记录。

| 入口与对象 | 权威数据和判定顺序 | 动作、结果与恢复 | 代表测试 |
| --- | --- | --- | --- |
| 验·切服务、页签、放弃草稿 | 两份草稿分别绑定连接和策略，浏览目标独立于生效目标、手动上传偏好、在途轮次 | 只读所选目标，迟到响应不得串页。不改开关、不取消任务。放弃仅重置当前草稿 | `TestFrontendPoolMonitorReadPreservesIndependentTargetDrafts`、`TestFrontendPoolMonitorTargetRoundTripRejectsLateReadsAndOldCallbacks` |
| 验·保存并应用 | 总版本、目标连接、两类策略版本需相符。忙、维护、未决持久化优先于切换。启用需连接，关闭可保留原规则 | 一次提交所选服务、总开关、完整的重登及补充策略。另一目标的已存策略、草稿及每个独立开关保留。失败查原因，未知读回核对 | `TestFrontendPoolMonitorUnifiedSavePreservesOtherTargetDrafts`、`TestFrontendPoolMonitorIndependentAutomaticSwitches`、`TestPoolMonitorV3IncompleteRequestsCannotDefaultSavedSwitches` |
| 验·旧配置读取、迁移及重启 | v1/v2 仍由原模式决定运行范围，v3 编辑器只投影。旧文件不可读或旧轮次未结束时不能迁移 | 只在显式保存时归档原始字节、保留旧独立文件及暂停状态。迁移后旧写入口不能覆盖 v3 | `TestPoolMonitorV3LegacyProjectionAndExplicitMigration`、`TestPoolMonitorV3FirstMigrationFailureAndUnknownRetainExactLegacyArchive`、`TestPoolMonitorV3LegacyClientsAndEntrypointsCannotDowngradeAuthority` |
| 验·已受理时保存、旧页面与旧写入口 | 同一策略、运行或连接正被占用时，保留原策略。无关手动任务不构成迁移阻塞。0 分钟按已选值持久化 | 拒绝时不取消任务，不动磁盘或草稿。接管、保存和旧写入串行。原租约结束后可重试 | `TestPoolMonitorCheckReservationRejectsConcurrentRuleAndConnectionEdits`、`TestPoolMonitorV3LegacyQueuedRepairBlocksMigrationUntilTerminal`、`TestPoolMonitorV3UnrelatedManualQueueDoesNotBlockMigration`、`TestPoolMonitorV3FirstMigrationAndLegacyWriterSerializeWithoutDowngrade`、`TestPoolMonitorZeroCooldownPersistsAcrossTargetsConnectionsAndRestart` |
| 修·执行已保存巡检 | 页面须为已应用目标、无本目标未存更改且已开启。服务在租约内复核目标、总版本、连接版本、轮次版本与策略。仅内存 CPA 按其连接版本 | 同一个旧按钮、换连接或另一轮已完成时 409，不重复观察。读最新状态后再执行，缺字段不可借旧入口降级 | `TestPoolCheckUsesObservedConnectionAndCycle`、`TestPoolCheckRequiresCompleteV3Scope`、`TestFrontendPoolCheckRequiresValidReceiptAndReadback` |
| 验·定时与已受理任务续办 | 到期且开启才建新轮。已有父轮、原维护操作号或未决回执优先。启动恢复先核对持久记录及所有者 | 单一协调器。接管维护只续办原任务，不重新派发重登。父轮提交确认后才移交下次时间 | `TestPoolPipelineScheduleHandoffRequiresCommittedParent`、`TestPoolPipelineHandoffRechecksOriginalReceipts`、`TestPoolPipelineRespectsLegacyDueAndManualContinuesWhenDisabled` |
| 验·新轮顺序与子任务结案 | Sub2API 双开自动重登和远端清理时强制重登优先，其余按顺序偏好。输入、排队、收尾、授权未保存、交付未决均阻止推进 | 保存原偏好。重登成功、明确失败或跳过后都重新观察，避免使用旧缺口。未决可看子任务、提供输入或核实原回执 | `TestPoolSub2RepairPrecedesAutomaticCleanup`、`TestAccountPoolRepairPipelineWaitsForRealTerminalBeforeFreshInspection`、`TestPoolPipelineResolveRejectsLiveAndFinalizingChildren` |
| 修·账号自动候选和交付 | 规范化邮箱对应最新创建时间，同刻按编号排序。选出后再登记、版本变化、恢复暂停、占用、套餐或冷却均单独阻止对应账号 | Jobs 在准入、开工、提交授权和交付前核实。保留已落盘授权及已发回执的原归属。历史可读，纯凭证不可进入登录 | `TestPoolAccountSourceRechecksLatestEmail`、`TestAutomaticChildEmailTieUsesSameOwnerAsDirectory`、`TestAutoRepairLegacyRechecksCurrentEmail`、`TestAutoRepairUploadRechecksCurrentEmailAndRetainsReceipt` |
| 验·生产执行器与恢复 | 进入执行器后复核已排队的归属、未决交付与授权版本。原子任务、回执或工作线程仍未结案时不发起下一项 | 只继续原操作。已退出且失败的登录若落盘失败仍保留等待。重启先核对原任务及保存状态 | `TestPoolAccountRunnerRechecksManualUnknownAfterQueueBeforeAnyNetwork`、`TestPoolRepairLoginRechecksQueuedGrantBeforeAuthentication`、`TestAccountWaitFailedLoginStorageErrorStaysOpen`、`TestAccountWaitConfirmOnlyOriginalFinishedWorker`、`TestAccountPoolRepairPipelineRestartSettlesOldQueueWithoutRelogin` |
| 验·管理拒绝、账号异常与恢复 | 管理请求拒绝先停止本次观察。账号级 401 要求明确依据，429 限流不触发重登。清错、已启用、调度开启、健康和额度分别取证 | 管理失败不派发登录。清错成功不替用户打开调度，不把缺失状态算成可用。看原上传回执及新观察 | `TestAccountPoolRepairPipelineManagement401StopsWholeCycle`、`TestPoolSub2RepairAndRateLimitAreIndependent`、`TestUpdatedUploadRecoversOnlyConfirmedOAuthAccount` |
| 修·双开且已有关联登录账号时自动清理原 401 | 保存本轮候选和跳过的编号，含有效临时账号级 401。只有本轮明确登录拒绝且无新授权或未决回传，重读和删除前都匹配原身份、范围、版本和 401 证据才放行 | 普通失败、超时、历史回执、改组或转成 402/403/429 都保留原账号，不占名额。独立 429 按原规则。重启延续本轮保护 | `TestPoolSub2RepairChangedDiagnosticKeepsOriginalAccount`、`TestPoolSub2RepairProtectionSurvivesRestart`、`TestRepairTemporary401OnlyVetoesCleanup`、`TestSub2CleanupGuardBelongsToOneObservationCycle` |
| 验·远端清理与手动删除 | 清理开关、范围、来源归属、证据及上限共同决定。CPA 默认终态失效和可选重复异常有不同依据。手动指定删除需另行确认 | 发送前复查，目标协议分别判断回执。未知保留原操作号，禁止盲重发。清理后重新观察再判断缺口 | `TestCPACleanupDistinguishesChangedCredentialFromManagementRefusal`、`TestSub2CleanupDeletesOnlyReconfirmedAccount`、`TestSub2AutomaticCleanupRechecksProjectScope` |
| 验·数量、额度与总量 | 各自开启、数据完整新鲜且严格低于阈值方可触发。独立额度取适用窗口低值再合计。等值、缺失、过期均不触发对应条件。可见总量单独计算 | 任一成立即可进入同一次补充，不能因双低多开一轮。数量可知而额度未知时仍可按数量判断 | `TestIndependentCountAndQuotaDemand`（720 组合）、`TestSummedRemainingQuota`、`TestSub2SnapshotQuotaStaysIndependentOfHealthAndRecordCount` |
| 验·提前补充、冷却、刷新 | 依据成功上传时间、寿命、提前量、比例、剩余批次及真实容量。普通缺口优先。刷新需有需求、明确开启且符合资格，冷却归原对象和动作 | 预测不虚增可用数。实际发送与等待使旧复核失效，续办重新核实冷却。未知刷新按原操作恢复，不另行尝试 | `TestAdvanceLimitsClocksAndPredictionDoNotChangeLiveCount`、`TestInventoryRefreshRequiresDemandAndExplicitPolicy`、`TestRoundSourceResumeHonorsInterveningCooldown` |
| 验·来源顺序、上传前复核 | 账号优先或凭证优先只改变顺序。两者共享单轮次数、总量余量、同一观察和回执。预检无权绕过归属或资格 | 每个发送名额复核一次，未发可换候选。账号准备本身不上传。等待后或发送前重新检查实际缺口，未知交付停止后续派发 | `TestRoundSourceReviewPerSlot`、`TestRoundSourceReviewFallbackRechecksGapAtSend`、`TestMixedSourceFallbackSharesRoundAndTotalBudget`、`TestMixedSourceUnknownReceiptStopsFallbackAndSurvivesRestart` |
| 验·名额预占 | 只计同轮已确认保存且尚未列出的对应资源。数量、可见总量、提前批次及不变额度证据分别核算 | 一条占一次，列出后按真实状态计入。拒绝、未发送和旧轮回执不能虚占本轮名额。未知先核实 | `TestMixedSourceSavedUnlistedReservesCapacityBeforeFallback`、`TestAdvanceHeadroomCountsEachUnlistedSaveOnce`、`TestCountReservationEndsWhenSavedAccountIsActuallyListed` |
| 验·等待后续办、容量和归属 | 以原操作号、目标、轮次预算、已用次数和原交付证据为准。目标变化、预算不全或仍在工作时阻止继续 | 两类来源使用原轮剩余名额，不能重置上限。旧记录缺少必要证据时先核实或明确结束等待 | `TestAccountWaitKeepsSharedCapacityAcrossSuspension`、`TestAccountWaitRefusesIncompleteRoundBudget`、`TestAccountWaitVerifiesPriorCredentialDelivery`、`TestAccountWaitVerifiesPriorAccountDelivery`、`TestAccountWaitRejectsChangedConnectionAndLiveFinish` |
| 修·丢响应及后续观察 | 读前后复核目标和配置版本。Sub2API 需完整新鲜列表、唯一远端编号和同一范围内唯一正确类型标记。CPA 核对文件、绑定和授权 | 组外、重复、矛盾备注不转已确认。明确保存后的可见性另算。核对原操作，禁止自动重发 | `TestMixedSourceUnknownReplyRequiresCurrentScopedEvidence`、`TestSub2UnknownDeliveryNeedsCurrentScopedObservation` |
| 验·预览、手动执行、历史、结束等待 | 预览按已存顺序规划，手动执行按原目标和权限受理。历史按父轮归并。结束等待须复核原轮可结案且没有实际工作 | 只读不登录。关闭定时不阻断合法手动操作。历史切页不提交，未证实结果不会被标成功 | `TestPoolAccountSourceManualExecuteWhileMonitorDisabledAndPreviewNeverLogsIn`、`TestPoolPipelineHistoryMergesParentsAcrossPagesAndTargets`、`TestFrontendMonitorManualWaitingRecoveryInBrowser` |

## 二、账号管理

[统一目录](../internal/console/account_directory.go)返回带类型的行和能力，账号由 Jobs 管理，纯凭证由库存管理。[页面](../web/src/app.jsx)和[账号操作](../web/src/hooks/accountCommands.js)固定本次选择，提交前核对当前范围。服务端用[账号选择](../internal/console/account_selection.go)、[连接版本](../internal/console/account_upload_revision.go)、库存条目版本和授权代际复核。

| 入口与对象 | 权威数据和判定顺序 | 动作、结果与恢复 | 代表测试 |
| --- | --- | --- | --- |
| 验·查看、筛选、翻页、目录统计 | 类型加原始编号。账号同邮箱取最新代表，纯凭证保留工作区与用户身份。匹配索引用于跨页，总数独立 | 不按邮箱合并两类，不因离开当前页丢选择。读失败保留上次可见内容并撤回操作资格，重新读取后恢复 | `TestAccountDirectoryMixedIdentityPaginationAndUnchangedJobContract`、`TestAccountDirectorySameEmailMultipleCredentialWorkspacesRemainSeparate`、`TestFrontendAccountDirectoryFailureAndSuspensionRevokeRetainedEvidence` |
| 修·单行、本页全选、跨页勾选 | 新索引与保留的选择一起更新。按记录身份保留勾选，页码、会话、原选择和两类可选记录均须相符。旧按钮还要匹配当前操作 | 同编号替换撤销对应勾选并提示，不误选新账号。旧行与旧全选回调无动作，其他行和无关元数据不受影响 | `TestFrontendAccountSelectionDoesNotFollowReusedIDAcrossPages`、`TestFrontendRetainedAccountRowChecksIdentityBeforeOpening`、`TestFrontendAccountPageSelectionChecksCurrentRowsAndSelection`、`TestFrontendCredentialPageSelectionUsesInventoryRules`、`TestFrontendCompactAccountPollingInBrowser` |
| 修·旧历史与邮箱分组 | Jobs 用去空白后的小写邮箱、编号和创建时刻匹配。暂停的旧历史缺日期，只有原字段也是零时间时才接受显式零值 | 缺失或 null 返回 400，确认对象变化返回 409。恢复不补日期、不重新排队 | `TestAccountConfirmationUsesDirectoryEmailGrouping`、`TestAccountConfirmationRequiresExplicitTimestampsOnLegacyHistory` |
| 验·新建、批量导入、重复导入 | 账号文本和授权文件按所选格式分流。邮箱、已有归属、回收状态和实际保存回执优先于提交意图 | 导入与开始授权分开。失败保留草稿，旧响应不覆盖新记录。纯凭证重导保留旧远端操作证据 | `TestFrontendAccountDirectoryImportsInBrowser`、`TestFrontendAccountImportReceiptDoesNotReplaceNewerAccountRead`、`TestLocalRemovalAndReimportPreserveRemoteEvidence` |
| 修·混选、选择类型、旧弹窗 | 先确认一种类型，再核对该类型的完整选择、会话、当前筛选和资格。选中对象变化需重选，无关对象不能被连带限制 | 上传或删除只进入一种流程。旧回调、旧选择和同号异类型均不能越过确认。结束等待不重复提交 | `TestFrontendAccountDirectoryMixedSharedActionsConfirmOneDomain`、`TestFrontendAccountDirectoryMixedScopeChecksAccountBeforeChoosingType`、`TestFrontendAccountDirectoryCredentialDialogRechecksScopeAtSubmit` |
| 修·账号专属操作、资料及任务输入 | 仅真实账号经服务端能力、当前操作、恢复状态与邮箱互斥判定。2FA 恢复阻止同邮箱相关操作，优先报告恢复原因。批量 `ids` 和 `jobIds` 同传须一致 | 登录、密码、2FA 不接收凭证行。取消与继续已有输入按原任务处理。明确失败可以重新确认，旧回执不清除重新勾选 | `TestBatchAccountCommandsRejectTypedDirectoryInput`、`TestAccountSelectionRejectsConflictingLegacyIDs`、`TestTOTPResetQuarantineBlocksEveryAccountEntryPointAndSurvivesRestart`、`TestFrontendAccountCommandsInBrowser`、`TestFrontendAccountDirectoryAppPureCredentialsDisableAccountCommands` |
| 修·下载、原始信息导出 | 当前页面只传已确认可下载子集，导出按所选账号。服务复核有序编号、邮箱、原始创建及操作时间、资格，输出前核对当前操作、授权和隔离状态 | 同号重用、少项、混入凭证或资格变化时不交付。单条与批量共用 POST。保留单条 JSON、多条 ZIP 和旧 GET 接口。资料仅显式读取 | `TestPrivateAccountSelectionChecksBeforeReadingOrSending`、`TestFrontendPrivateCommandsSendOnlyConfirmedRows`、`TestMatchesAccountOperationSeparatesMetadataAndReplacement`、`TestCredentialDownloadFormatsAndEmailFilenames` |
| 修·手动上传与授权后上传 | 选择的服务和版本由页面固定。手动上传另带账号确认范围。Sub2API 比对完整选项，CPA 读取同版配置。实际发送前核对已提交授权、归属和探针门禁 | 旧目标、占用、缺授权或不兼容按各协议拒绝或跳过。另一目标的编辑不干扰。已受理任务保留原配置，部分完成按明细呈现 | `TestManualSub2APIUploadBindsProtectedRevision`、`TestTaskSub2APIUploadBindsProtectedRevision`、`TestCPAUploadRequiresConfirmedDestination`、`TestCPAAutomaticUploadRequiresConfirmedDestination`、`TestFrontendAccountDirectoryRetainedUploadBindsOnlyChosenConnection` |
| 验·用量、探针、模型目录 | 按主体和授权版本核实。排队与执行中合并或拒绝冲突。元数据修改与授权更换分别处理 | 读取和打开详情不发起推理。更换授权使旧测量失效，普通元数据更新保留历史。同号账号和纯凭证互不覆盖，查询拒绝不会转登录 | `TestCredentialObservationsHTTPSameRawIDAndRestartKeepSourcesSeparate`、`TestCredentialObservationsHTTPAuthorizationReplacementInvalidatesOnlyCredentialCache`、`TestCredentialQualityGenerationAndMetadataFences`、`TestCredentialObservationsHTTPUpstreamRejectionNeverRefreshesOrLogsIn`、`TestAccountQualityModelsRecheckSharedSafetyBeforeDispatch` |
| 修·已发布快照、旧详情和按钮 | 观测绑定读取时的主体、授权方式与操作。旧选择不继承新身份，旧资格在下一次读回或读取失败时立即失效。检测请求有版本时须全部匹配 | 同编号替换后从当前行重新打开。探针一页共用一次资格判断所需的索引。最新可用的无关行仍可用 | `TestFrontendAccountDetailsCannotFollowReusedID`、`TestFrontendObservedAccountSnapshotsStayWithOriginalOperation`、`TestObservedAccountProbeRefreshChecksExplicitRevisions`、`TestFrontendQualityButtonsUsePublishedEligibility`、`TestFrontendQualityButtonsDoNotRescanEveryRow` |
| 修·取消查询和检测 | 当前页面带所见查询编号或检测编号及已有授权版本。先核对整批在途任务，共用槽位看当前检测编号。手动绘图使用自己的请求编号 | 冲突拒绝，不取消替代任务。同一任务只取消一次。维护中允许已有任务取消，传输与租约收尾仍计活动 | `TestObservedAccountQueryCancellationUsesCurrentTicket`、`TestObservedAccountProbeCancellationChecksEntireBatch`、`TestObservedAccountProbeSharedSlotSeparatesHistoryFromFlight`、`TestObservedAccountProbeReusedIDCannotTargetOldAccountSlot`、`TestObservationCancellationUsesSeenFlightDuringMaintenance`、`TestFrontendObservedAccountCancellationNeverFallsBackToBareIDs` |
| 修·套餐、订阅、迟到回执 | 当前主体和授权代际决定结果归属。账号另核对邮箱、创建时间、尝试次数、操作时间。单看更新时间可能误认迟到结果 | 新记录不收旧回执，新操作不收旧查询。部分请求失败单独展示。纯凭证手动到期独立比较条目版本和授权代际 | `TestFrontendSubscriptionRequiresSameAccountOperationEvenWithNewerTimestamp`、`TestFrontendAccountMetadataReadCannotReplaceNewerAccountState`、`TestFrontendCredentialObservationsSubscriptionRejectsChangedIdentityAndGeneration`、`TestFrontendCredentialObservationsExpirationDirtyPollingKeepsDraftAndRejectsOldSave`、`TestFrontendCredentialObservationsExpirationClearUsesInventoryCASAndSingleFlight` |
| 修·查看资料与编辑到期 | 先读公开身份和原手动值。私有读取前核实创建时间，返回前核实当前操作。手动值提交由 Jobs 同锁比较原记录和原值，不依赖私有读取成功 | 读失败或跨号禁用旧编辑。两页改同一日期只接受首次有效变更，另一页先重新读取。显式空串清除，回退订阅时间或未知。未确认不重放 | `TestAccountInfoBindsDirectoryCreationTime`、`TestFrontendAccountMetadataMustMatchBeforeFurtherAction`、`TestFrontendAccountExpiryChecksOriginalValueAndReceipt`、`TestAccountExpirySelectionRejectsReusedOrRemovedID`、`TestManualExpirySelectionSerializesEditorsAndIgnoresSubscriptionMetadata`、`TestManualExpirySelectionPersistenceAndExplicitReadback`、`TestFrontendPrivateInfoAndManualResultInBrowser`、`TestAccountExpiryHTTPPersistsEditsAndExplicitClearWithoutAuthorization`、`TestFrontendExpirationEditorSavesOnceAndClearsToSubscription` |
| 验·凭证启停、手动上传、下载、移除、历史 | 库存检查当前条目、授权代际、目标兼容性、占用和未结案回执。启停决定后续自动候选，手动选择保留原范围 | 只移除本地材料，保留操作证据。历史切目标不串操作号。恢复时核实原操作，不登录、不连带远端删除 | `TestFrontendInventoryLocalReceiptSeparatesActivationFromObservation`、`TestLocalRemovalDistinguishesLiveTasksFromSettledUnknownAndStaleSelection`、`TestFrontendInventoryRemovalInBrowser`、`TestFrontendCredentialHistoryNeverCarriesOperationFilterAcrossTargets` |

## 三、回收站

[页面状态](../web/src/hooks/accountTrash.js)校验组和历史，[接口](../internal/console/account_trash.go)协调查询、探针和短信资源，[Jobs](../internal/jobs/trash.go)提交整组元数据与逐项清理结果。[保留服务](../internal/recyclebin/service.go)只负责策略、到期选择及有界续扫，复用同一清理方法。

| 入口与对象 | 权威数据和判定顺序 | 动作、结果与恢复 | 代表测试 |
| --- | --- | --- | --- |
| 修·移入、旧批量删除、同邮箱再导入 | 页面对所选代表固定编号、规范化邮箱、创建时间。Jobs 在同一锁内核对当前代表与完整范围，再扩展全部历史。占用和暂停失败先于提交 | 一次移动选定的完整邮箱组。失效确认拒绝整批。未恢复或未彻底清理前不能同邮箱再导入。纯凭证和远端不变 | `TestTrashHTTPMoveRejectsReusedJobIDAfterPurge`、`TestTrashHTTPMoveRequiresCurrentRepresentativeAndAllowsMetadata`、`TestTrashCheckedDirectoryTieAndSameEmailAdmission` |
| 修·任务、查询、探针、短信冲突 | 同邮箱门禁与执行租约决定是否真正退出。取消请求本身不能证明退出。只释放本次持有的任务编号 | 等待结束或拒绝本次移动。响应写出前释放本地门禁，其他账号可继续。拒绝不得释放他人的短信占用 | `TestTrashCanceledWhileWaitingPreservesAccountUntilQueryReleases`、`TestQualityAdmissionReleasesRecycleFenceBeforeResponse`、`TestTrashHTTPMoveOnlyReleasesItsOwnSMSGates`、`TestTrashHTTPResponseReleasesGatesBeforeWrite` |
| 验·筛选、分页、查看日志、恢复 | 以回收组 ID 和状态为准，只有 `trashed` 可恢复。混入 `purging` 或选中组缺失就不能整批恢复 | 恢复历史和本地资料，不重放旧任务、短信或上传。中断后核对活动列表及回收站 | `TestTrashHTTPHistoryCarriesLastOperationOutcomeAndTime`、`TestFrontendTrashRefinementPurgingFilterRefusesRestoreAndClearsSearch`、`TestSMSTrashPauseRetainsSecretsAndNeverReplaysAfterRestore` |
| 修·明确永久删除、部分完成或重启 | 先取得组租约并可靠提交 `purging`，再逐组处理本地缓存、短信记录、账号目录和凭据。各组最终提交决定计数 | 失败保留待续清组，不能恢复。手动回执只计本次提交的组和历史，不能认领后台随后完成的组。未知先核对 | `TestTrashPurgeCommitsTombstoneBeforeCleanupAndRetriesAfterRestart`、`TestTrashActionResultsSeparatePublicationFromConfirmation`、`TestTrashHTTPPurgeDoesNotClaimAnAutomaticRetry` |
| 修·异常档案与共享存储 | 只接受可恢复且无清理时间，或已开始清理且有非零时间的记录。共享名称不能登记为账号目录，恢复和扫描也适用。回收组编号不充当目录 | 矛盾档案拒绝启动覆盖。共享状态不随单个邮箱移除。其他旧编号按实际归属处理 | `TestTrashStateRecoveryRejectsConflictingPurgeEvidence`、`TestTrashStateRecoveryRoundTripsSupportedMarkers`、`TestAccountDirectoryOwnershipAdmission`、`TestAccountDirectoryOwnershipSharedDirectories`、`TestAccountDirectoryOwnershipRecovery` |
| 修·历史目录的实际归属 | 旧任务文件不得给同一编号或邮箱赋予矛盾值。可识别的旧导出、授权记录或恢复日志与所属邮箱须一致。没有私有目录的导入记录仍可处理 | 发现矛盾先保留本地文件，不运行清理钩子。修复后可重试。未登记的同邮箱历史在清理前纳入已提交的待清理组 | `TestAccountDirectoryOwnershipConflictingHistory`、`TestTrashPurgeRemovesUnindexedSameEmailArtifactsAndRetainsOtherAccounts`、`TestTrashPurgeIncludesUnindexedTOTPOnlyRecoveryDirectory` |
| 修·登记旧任务与整目录清理 | 任务登记要核实编号及旧任务文件。单项续办由原执行器核实。导入和恢复按首行身份核对旧多账号文档，整目录清理再核实所有行 | 原首行账号可恢复和本地续办。重用编号不能认领其他邮箱。两种旧导出任一行身份不明或属于其他邮箱都不能整份删除 | `TestAccountDirectoryOwnershipLegacyDocumentHasSeparateCleanupScope`、`TestAccountDirectoryOwnershipDocumentRows`、`TestAccountDirectoryOwnershipImportDoesNotClaimDifferentPrimary`、`TestProductionPendingRefreshBypassesUnavailableDependencies`、`TestProductionPendingRefreshCannotBecomeLoginAfterMethodChange`、`TestProductionSavedGrantFinalizesWithoutBrowserProxyOrCredentialService` |
| 修·目录编号只有大小写不同 | 用已落盘元数据判断所在卷是否区分大小写。活动与回收历史不能同时占用同一目录。磁盘枚举名与原记录只是拼写不同时沿用原编号 | 同一路径不能再分给另一条记录。启动遇到两个已登记的所有者会保留原文件并停止恢复。可区分的路径仍按各自编号处理 | `TestAccountDirectoryOwnershipFilesystemAliases`、`TestAccountDirectoryOwnershipAliasesAtStartup`、`TestAccountDirectoryOwnershipDiskSpellingPreservesRecordedIdentity` |
| 修·清理时路径变化 | 真实目录、可用的历史身份、组归属和文件系统对象在清理前要一致。原路径缺失允许幂等完成。普通文件、链接或中途替换不能当作自己的目录 | 冲突不删，其他组可单独处理，自动检查按故障停轮。修复后重试同组。用户不可恢复已提交清理的组 | `TestAccountDirectoryOwnershipRecheckedBeforeRemoval`、`TestAccountDirectoryOwnershipPreservesGroupIDsAndRetriesMissingDirectories`、`TestTrashExtraDirectoryOwnershipIsRecheckedAtRetentionCommit` |
| 修·替换目录、失败续清与重启 | 钩子或删除失败后复核整组。把已发现冲突的历史编号记入该组私有 `purgeDirectoryReview`。只接受待清理组中不重复的自有编号 | 不把新一轮第一次看到的同名目录当作原件。重启仍需明确归属或确认路径已消失。仅修复其中一项无法解除其他冲突 | `TestAccountDirectoryOwnershipReplacementSurvivesRetry`、`TestAccountDirectoryOwnershipReplacementAtHookFailure`、`TestTrashDirectoryReviewRequiresOwnedPurgingHistory` |
| 修·检查失败、归属冲突与占用同时出现 | 先确认是否能完成文件检查，再报归属冲突或具体清理故障，单纯占用才可暂缓。读取历史失败不抵消已经观察到的目录变化 | Jobs 记录、手动回执与自动清理按同一优先级提示。检查恢复后仍须核实新目录，未变动目录可以续清 | `TestTrashDirectoryReplacementWithUnreadableMetadata`、`TestTrashHTTPConflictDuringBusyPurge`、`TestTrashCleanupHTTPPreservesSafeFailureStage`、`TestRetentionBusyEntryDoesNotBlockLaterCleanupAndResolvedStatusClears` |
| 修·混选旧清理组和新组 | 申请全部租约前不新建清理标记。原有未完成组与本次已确认数量分别记录，待清理标志必须与动作及剩余组数相符 | 只说明已开始清理的记录不可恢复。无法证实时查看当前列表，仍为 `trashed` 的组可以单独恢复。两种选择顺序结果一致 | `TestTrashHTTPBusyMixedPurgePreservesRestorableGroup`、`TestTrashHTTPPendingSelectionMissingGroupAndRejectedRestore`、`TestFrontendTrashReceiptChecksTransportAndConfirmedGroups` |
| 修·读回与提示 | 核对动作、结果、组数、受影响编号和所选完整历史。新请求每邮箱一代表，兼容请求可能同组多条 | 明确完成才移除相应行。矛盾或未知不显示成功，部分清理保留已确认明细。核实列表不重放 | `TestFrontendTrashCheckedMoveCountsDirectoryRepresentatives`、`TestFrontendTrashReceiptChecksTransportAndConfirmedGroups`、`TestTrashHTTPPartialPurgeKeepsIndividualOutcomes` |
| 验·到期、缩短保留期、关闭 | 到期点为原删除时刻加天数乘 24 小时，等值可清。1–3650 天，0 不新增到期清理，已提交 `purging` 可继续 | 每轮按当前已确认策略重算。维护暂停或本进程策略持久化待核实时均不自动清理。恢复或明确保存后重新判断 | `TestRetentionBoundaryAndUTCDays`、`TestRetentionSweepEligibilityByStateAndAge`、`TestRetentionPurgingResumesWhileDisabledBoundedAndStopsOnFailure`、`TestRetentionWriteFailureAndUncertainPause` |
| 修·启动、分钟定时、保存、退出维护 | 原有互斥门禁内合并已到达的唤醒。每轮最多 30 秒、20 次尝试，每项至多一次。每项前复查暂停或取消 | 不重复启动一批。只读组 ID、时间、状态，在当前排序按首个未检查位置继续，绕行最多一次。重启从头判断 | `TestRetentionSingleStartupAndWakeAfterMaintenance`、`TestRetentionTickWhilePolicyCommitsUsesOneNewBatch`、`TestRetentionAutomaticDeadlineStopsFurtherAttempts`、`TestRetentionSweepPausesBetweenAttempts` |
| 修·前缀长期忙、记录变动、存储故障 | 仅占用或核实确已消失才能让过。真实存储、同步或上下文失败优先，即使同时报告忙 | 20 条一直忙时第 21 条在第二轮获得机会。故障停轮，保留失败位置，修复后复查。若该记录已移走从后继继续 | `TestRetentionBusyPrefixCommitsOnlyFreeAccountAcrossRestart`、`TestRetentionSweepProgressAcrossBusyPrefix`、`TestRetentionSweepResumesAtSuccessorOnChangedList`、`TestRetentionSweepBusyDoesNotOverrideConcreteFailure` |
| 验·续扫时改策略、故障恢复及退出 | 游标只定位，不包含授权。新一轮重新取清单和已确认策略，停服须等待已受理操作释放门禁 | 缩短、延长与关闭均在下一轮按原删除时刻判断。失败修复后先复查原位置，再继续后继。超时退出不可视作安全停服 | `TestTrashSweepSnapshotOrderAndIsolation`、`TestRetentionSweepRechecksPolicyAfterBusyBatch`、`TestRetentionSweepStorageFailureAtResumeStopsRound`、`TestRetentionCloseWaitsForAdmittedOperations` |

## 四、服务配置与维护

[通用连接回执](../web/src/lib/settingsOutcome.js)统一解释业务结果和超时。[私有设置](../internal/console/integration_settings.go)与[存储](../internal/settings/repository.go)负责按作用域比较版本、提交及读回。各业务服务继续核实自身配置内容、能力和运行状态。配置维护入口并不证明外部服务已可用。

| 入口与对象 | 权威数据和判定顺序 | 动作、结果与恢复 | 代表测试 |
| --- | --- | --- | --- |
| 修·连接写入被拒绝 | 先看结果是否未知，再分业务码和状态。`SETTINGS_BUSY`、`SETTINGS_CONFLICT` 同为 409，前者没有修改，后者所见版本过期。存储无法核实为 503 | 忙保留原版本和草稿，解除后手动提交。冲突先读取核对，再选服务端版本或明确保存草稿。存储损坏仅限制相关配置 | `TestConnectionSettingsRefusalContract`、`TestSettingsFailureClassification`、`TestPoolStorageFailureIsNotContention`、`TestFrontendProtectedSettingsRefusalOutcomes` |
| 修·写后丢响应与矛盾回执 | HTTP 成功仍须核对结果、版本和配置。受保护的连接 PUT 只接受原版本加一及完全相符的内容。超时、断开、不确定提示优先 | 未知禁止重放。GET 后按精确版本向 `/confirm` 核实本地持久性，确认前保留旧浏览器副本。原版本同内容、多次更新均不能证明本次提交 | `TestFrontendProtectedSettingsLostResponseBindsNextRevisionAndContent`、`TestFrontendProtectedSettingsContradictorySuccessRetainsLocalCopy`、`TestFrontendProtectedSettingsInBrowser` |
| 修·保存或读回期间继续编辑 | 同一会话、配置作用域、草稿编辑序号决定是否可覆盖。输入从 A 到 B 再到 A 仍构成一次新编辑 | 初读、确认或选择服务端版本只更新其对应的旧草稿。后来改动继续显示待保存，旧连接回调不能清副本 | `TestFrontendProtectedEditorPreservesInterveningEdits`（36 场景）、`TestFrontendPolicySaveKeepsLaterEdits`、`TestFrontendProtectedSettingsStaleTokenCannotCleanOrCommit` |
| 修·接码平台 | 当前平台及服务、地址、密钥和编辑会话决定报价归属。已选国家及其他平台的独立草稿不改变当前来源 | 切来源立即失效，切回不复活旧报价，需重新读取。保存不取号。已有订单按原提供者和原任务收尾，恢复不重放 | `TestFrontendSMSPricesBelongToOneSource`、`TestSMSOrderRestartRetainsProviderDataWithoutLoginContinuation`、`TestSMSDeferredWhileProviderPollIsInFlightDropsLateCode` |
| 修·邮件 API | 新操作先取服务端保存版，无保存版才按兼容规则取旧配置。显式应用须绑定保存版与正规化的请求内容。`null` 版本不能转成旧写路径 | 版本或内容不符拒绝。更新配置不发送邮件请求。导入时保留原请求体，实际使用时按既有邮件协议处理 | `TestProtectedMailApplyBindsContentAndReleasesLeaseBeforeResponse`、`TestProtectedRevisionNullCannotSelectLegacyApplication`、`TestFrontendProtectedMailUsesLegacyOnlyWhenServiceHasNoSettings`、`TestSavedMailConfigurationUsedByImportedPOSTBodyAtEmailStage` |
| 修·Sub2API | 保存与本进程应用分开。应用仅提交保存版，服务持有该版本读取完整连接。兼容携带配置时也须一致。地址、密钥、组、优先级、并发、模型、时区等不得拼接旧值 | 回执核对已应用、版本、地址、组和时区。忙只重试应用，超时先读状态。被动状态不覆盖私有配置或新草稿。换连接需重新读选项 | `TestProtectedSub2ApplyUsesOnlyLeasedSettings`、`TestFrontendProtectedSub2ApplyBusyRetriesOnlyApplication`、`TestFrontendProtectedSub2ApplicationDeadlineRequiresReadback`、`TestFrontendProtectedSub2PassiveStatusCannotReplaceSavedTimezone` |
| 修·CPA | 首次设置或换地址须给新密钥，同址留空沿用。清空地址表示移除连接。优先级默认 0、权重默认 1，显式权重 0 有效。单独保留巡检策略 | 明确拒绝保留内存草稿，未知丢弃本次提交的密钥输入。公开读回只能证明可见字段与版本，无法确认具体密钥。仅内存模式重启后需重新核实 | `TestCPASettingsKeepSecretPrivateAndBindItToDestination`、`TestFrontendCPARefusalPreservesDraft`、`TestFrontendCPAWrongSuccessCannotBecomeCurrent`、`TestFrontendCPAServiceSaveDoesNotOverwriteMonitorPolicy` |
| 修·账号查询与排除名单 | 显式提交启用、自动、周期、重置信息及排除名单，空数组清空。旧文件允许缺失或 `null` 名单。写后逐字段、逐项和版本核实 | 不符时停止新查询，取消并等待在途任务释放。修复不得覆盖可见的新版本。清单、缓存清理和策略错误分别展示 | `TestConsoleSettingsReplacementRequiresExplicitValues`、`TestInsightSettingsWriteMustMatchVisiblePolicy`、`TestInsightSettingsRepairDoesNotOverwriteNewerPolicy`、`TestInsightSettingsAndCleanupKeepIndependentWarnings`、`TestFrontendInsightExclusionDoesNotSubmitOrDiscardPolicyDraft` |
| 验·定时与手动用量查询 | v3 查询开关、自动、周期、排除、冷却、有效授权与维护准入各自判断，号池总开关独立。v1/v2 仍守旧主体范围 | 号池关闭时合法的独立查询和手动操作可继续。查询租约保留到提交或取消收尾，拒绝不能被算作已完成 | `TestCredentialObservationAuthorityUnifiedTargetsKeepIndependentSwitches`、`TestCredentialObservationAuthorityRestartAndLegacyModeBoundary`、`TestInsightAutomaticLeaseHeldThroughCommitAndCancellation` |
| 修·推理探针 | 总开关与上传前检查同时开启才进入上传检查。低分拦截、失败拦截独立。模型、强度、阈值、冷却、超时、有效期及授权决定缓存适用性 | 关闭上传前检查时仍允许手动检测，读取状态不推理。只有写失败且原策略可核实时允许明确重存，损坏文件禁止覆盖。受理后释放回收门禁，仍须等实际执行退出 | `TestAccountQualityAPIManualNeedsModelAndReadsNeverGenerateContent`、`TestAccountQualityAPIRepairRequiresReadableSettings`、`TestQualitySettingsInvalidFileCannotBeOverwrittenByStaleEditor`、`TestQualityAdmissionReleasesRecycleFenceBeforeResponse` |
| 修·回收策略 | 完整模式版本、策略版本、保留天数均须显式提供。同值且已确认可返回原版，变更或未确认后的修复必须核对新版本 | 两个相同起点的不同保存只允许一个生效。写后断开继续做本地读回，未确认阻止自动清理。重启按磁盘有效配置 | `TestRetentionOnlyFirstConcurrentPolicySaveApplies`、`TestRetentionPolicyRequiresMatchingReadbackBeforeCleanup`、`TestRetentionDisconnectAfterCommitDoesNotReplayPolicy`、`TestFrontendTrashPolicyChecksSubmittedRevisionAndDays` |
| 修·重启读取和修复保留策略 | 旧文件可省略天数，写后核实时必须读到明确值。拒绝同字段多次赋值。修复时发现更高有效版本须先核对 | 不因后出现的重复天数把关闭改为启用。更新版本不被旧确认覆盖，维持暂停直至明确重存 | `TestRetentionStartupCannotChooseBetweenContradictoryPolicies`、`TestRetentionRepairCannotOverwriteNewlyVisibleVersion`、`TestRetentionRejectsIncompleteStoredPolicyBeforeCleanup`、`TestRetentionRevisionExhaustionPreservesPolicyAndRestart` |
| 验·代理网络 | 地址校验后显式保存，空串表示清空。按命令是否使用已保存代理，在受理时从服务端读取，读取失败不能静默套用另一配置 | 不修改在途操作的连接。保存期间的新草稿保留，浏览器存储失败不冒充已持久化。授权及传输身份变化令原查询证据失效 | `TestFrontendAppProxyPersistenceConfirmsBeforeApplying`、`TestFrontendProtectedProxyPreservesEditsMadeDuringSave`、`TestAccountInsightGrantProxySourcesAndInvalidation` |
| 验·外观与数据 | 主题、目标偏好和目录筛选属于浏览器。受保护模式只清偏好，旧本地模式按确认清所列网页配置 | 清除不触及服务端账号、策略和任务。取消不执行，站点存储失败提示。保留当前居中布局，并核对桌面和窄屏可点击高度 | `TestFrontendBrowserSettingsClearCompletesWithoutChangingServerState`、`TestFrontendBrowserSettingsClearRejectsPendingConnectionOptions`、`TestFrontendAccountVisibilityInBrowser` |
| 修·维护进入、排空、重申与退出 | 服务端按版本提交。暂停新工作后，已接请求、Jobs 排队和运行、查询、账号变更、探针、短信、清理、库存及轮次都须结束，且取得空闲租约 | 已有输入、取消及收尾仍可用。正活动计数或 Jobs 准入未关均不能显示已排空。丢响应、持久性未知和版本冲突先读取，再明确确认 | `TestMaintenanceHTTPClosesAdmissionAndDrainsExistingPrompt`、`TestMaintenanceDrainNeedsIdleSampleAndIdleLease`、`TestFrontendMaintenanceDrainRequiresEveryActivityToStop`（2,048 组合）、`TestFrontendMaintenanceFailedPauseAndConflictUseExplicitReadback`、`TestFrontendPolicyMaintenanceRefusalPreservesDraftAndRetry` |
| 修·维护中读取单条本地文件 | 已认证的原 GET 或当前显式格式、单一可下载账号的完整 POST 才走单条本地读取。其他批量仍需维护准入 | 排空前后合法单条均可读取，旧确认、权限不符、授权失效和恢复中均无附件。退出维护恢复合法批量 | `TestMaintenanceLocalReadFollowsAuthenticatedSingleDownload`、`TestMaintenanceLocalReadRequiresCurrentIdentityAndAuthority`、`TestMaintenanceLocalReadPreservesRecoveryGate` |
| 验·CLI、启动恢复和退出 | 同数据根已在执行的 CLI 任务须先释放租约。恢复元数据及组件初始化成功后才提供服务。退出等待所有者收尾 | 维护持久化失败继续暂停。恢复失败保留原字节，初始化失败不继续服务，退出失败明确报告 | `TestMaintenanceDrainsAcceptedRequestsAndLocalCLITasks`、`TestMaintenancePersistenceFailuresKeepAdmissionPaused`、`TestConsoleComponentInitializationFailureDoesNotServeOrKeepLease`、`TestConsoleFailedRestorePreservesMetadataAndClosesListener`、`TestCLIReportsShutdownPersistenceFailure` |

## 主要取舍与具体证据

| 冲突 | 本轮选择及原因 | 代价与反例 | 复现与回归 |
| --- | --- | --- | --- |
| 单靠 HTTP 状态判错 | 服务端给出已拒绝、冲突或未知，连接表单共用 `settingsFailure`，策略表单复用同一分类但保留无业务码的旧 409 语义 | 保存一份待核对的提交，增加必要读回。单改 busy 规则即可同时纠正 CPA、邮件和 Sub2API 的下一步。读回不会重发写入 | `TestSettingsFailureClassification`、`TestConnectionSettingsRefusalContract`、`TestFrontendCPARefusalPreservesDraft` |
| 页面已确认，服务端对象可能已换 | 从确认时的选择构造精确范围，服务端在访问私有文件前核对，Jobs 在响应或交付前复核。单条下载也走支持确认范围的原批量接口 | 请求多带选中行的公开字段，不为整个目录增加文件读取。开工版 9 个失效或不完整请求均到达本地模拟端，现为 0，合法确认只发 1 次 | `TestPrivateAccountSelectionChecksBeforeReadingOrSending` |
| 同一账号的诊断随时间变化 | 让账号诊断共用一处解析，把原 401 及跳过的编号保存在父轮。清理最终按本轮证据核实，来源和版本仍须匹配 | 可选字段 `skipped401Ids` 只随相关轮次增加。开工版 6 种诊断变化各误删原账号 1 次，独立 429 无名额。修复后原账号全部保留，每例仅处理独立 429 一次 | `TestPoolSub2RepairChangedDiagnosticKeepsOriginalAccount` |
| 前 20 条持续忙 | 在现有门禁下按删除时间和 ID 续扫，复查实时状态。新增调度器、提高轮次上限或单纯反转排序都不能同时满足预算与公平性 | 游标只保存在进程内。固定 21 条、前 20 忙时，开工版本 5 轮 100 次尝试，末条 0 次。前 19 忙为正例。修复后第 2 轮清理末条一次，重启剩 20 组可恢复。真实故障仍停轮 | `TestRetentionSweepProgressAcrossBusyPrefix`、`TestRetentionBusyPrefixCommitsOnlyFreeAccountAcrossRestart` |
| 手动操作与后台先后完成 | 恢复、永久清理直接回传 Jobs 本次提交的组与历史编号。删除前后两次查列表无法证明完成者 | 手动第一组成功、第二组失败、后台随后续清，开工版回执 1 组却含 2 个历史编号，修复后只含本次的 1 个。后续状态由列表提供 | `TestTrashHTTPPurgeDoesNotClaimAnAutomaticRetry` |
| 保存后继续输入或回执迟到 | 配置版本决定服务端值，编辑序号决定能否覆盖当前草稿。两个条件分别判断 | 增加每个编辑会话的内存计数。开工版四个编辑器 36 个场景中有 24 个覆盖新编辑，修复后均保留正确值 | `TestFrontendProtectedEditorPreservesInterveningEdits` |
| 按账号编号取消而任务已换 | 取消依据改为当前页面看到的在途编号。探针先在一把锁内核对整批，再取消每个不同任务 | 新增可选 `flightCheckId` 区分历史编号和当前任务。在维护中提交旧任务编号，查询与探针均从开工版的 200 变为 409。原在途编号仍可取消 | `TestObservationCancellationUsesSeenFlightDuringMaintenance` |
| 按行展示探针资格 | 把身份核对和索引构造放在列表发布处，每个按钮按编号读取同一结果。读失败或新结果到达时立即撤销旧资格 | 整合时新增身份核对后、建立索引前，检查 40 行合成列表额外读取 1,600 次邮箱字段，回归用例要求额外读取不超过 40 次。只计按钮判断阶段，不推断渲染耗时 | `TestFrontendQualityButtonsDoNotRescanEveryRow` |
| 到期编辑与另一页更改 | 只比较账号身份和原手动值。按整条更新时间判断会误拦无关套餐变动，只按编号判断会操作重用编号的新账号 | 页面多传原值。旧窗口编辑被重用的编号时开工版返回 200，编号已移除时返回 404，现均为 409。并发编辑、明确清空、未确认及重启均分别验证 | `TestAccountExpirySelectionRejectsReusedOrRemovedID` |
| 清理范围与共享目录 | 在 Jobs 区分账号目录和其他编号，扫描和清理共用保留名称规则。清理前核实目录归属以及文件系统对象 | 额外本地目录检查只在确有路径处理时执行。开工版在清理同邮箱旧记录时误删了 8 类共享目录里的合成哨兵，现均保留。新增根级存储时须维护[保留名称清单](../internal/jobs/account_directory.go) | `TestAccountDirectoryOwnershipSharedDirectories` |
| 一次拒绝与下一轮续清 | 路径冲突可能在整组清理失败后继续存在。失败时在原有落盘中记录全部已发现的替换，不记真实路径，不增加定时器 | 整合中的首次检查仅拦住第一次，同进程和重启后重试均误删了替换目录。两个目录同时替换、钩子同时报忙时也须全部核实。若冲突记录本身不能可靠落盘，先维护并核对存储 | `TestAccountDirectoryOwnershipReplacementSurvivesRetry`、`TestAccountDirectoryOwnershipReplacementAtHookFailure` |
| 读取文件失败掩盖目录替换 | 文件系统先返回目录身份，随后读取内部资料可能失败。分别记录替换和读取结果，错误提示共用 Jobs 的 `TrashCleanupStage` | 整合中发现，1 或 2 个目录被换且身份文件读失败时丢掉其中一处替换证据。4 个同进程或重启反例会删掉模拟的无关文件，修复后全部保留。2 个未替换对照在修复读故障后正常结束 | `TestTrashDirectoryReplacementWithUnreadableMetadata` |
| 浏览器菜单打开后自行消失 | 合成页面在虚拟时钟下完成了固定等待，上一帧的滚动事件仍可在点击后送达。保留页面的滚动关闭规则，两个测试共用定位、可点击性和焦点检查，等待绘制后确认菜单仍在 | 在 1440 像素窗口重现了先展开、收到滚动、再关闭的事件顺序。单次点击，未延长超时或重试点击 | `TestFrontendCredentialObservationsInBrowser`、`TestFrontendInventoryRemovalInBrowser` |
| 任务显示结束与后台退出 | 编辑资料和新的独立操作须等账号占用释放。保留收尾期间的拒绝逻辑，测试按实际持有状态等待 | 整合中针对保存警告的测试在 50 次竞态运行中有 8 次过早编辑，修正后普通和竞态各 100 次通过 | `TestCredentialPresentationTracksLatestSaveWarning`、`TestAutomaticChildCancelDuringCleanupPreventsRequestedRestart`、`TestFourIndependentTOTPResetsUseFreshLoginAndDeduplicateIntents` |

## 两个指定反例的对照实验

从[配置测试](../internal/console/settings_outcome_test.go)和[回收续扫测试](../internal/recyclebin/sweep_progress_test.go)只取对应函数和构造 21 组数据的 `fixedSweep`，放入开工副本的同名包。两边运行同一命令，使用各自原有的页面、模拟仓库和业务实现。开工版 15 个子用例中 5 个通过，10 个失败，修复后 15 个全部通过。

| 实验 | 开工版通过数 | 当前通过数 | 单独改变的条件与可观察结果 |
| --- | ---: | ---: | --- |
| 受保护的配置保存 | 2/7 | 7/7 | 同为 409，明确忙时保留草稿和原版本，允许手动重试。版本冲突必须先读取。未说明写入结果或明确待核实的响应不能绕过核实 |
| 写后断开 | 2/4 | 4/4 | 提交时版本为 7。只有读到版本 8 且内容相同才继续确认。7、9 或不同内容均不能证实本次保存。每例配置 PUT 仅一次 |
| CPA 保存 | 0/2 | 2/2 | 忙时仍用版本 1，冲突后必须读回再按新版本明确保存。草稿中的 0 权重保留，输入的密钥只在内存中 |
| 固定顺序的 21 组到期记录 | 1/2 | 2/2 | 前 19 条忙时两版均能处理末项。前 20 条忙时两版各尝试 100 次，旧版 5 轮没有清理末项，新版第 2 轮清理恰好一次 |

```sh
GOMAXPROCS=2 GOPROXY=off go test -v -count=1 -p 1 -timeout=10m -mod=readonly \
  -run '^Test(FrontendProtectedSettingsRefusalOutcomes|FrontendProtectedSettingsLostResponseBindsNextRevisionAndContent|FrontendCPARefusalPreservesDraft|RetentionSweepProgressAcrossBusyPrefix)$' \
  ./internal/recyclebin ./internal/console
```

这组对照只比较判定和尝试次数。另用真实的临时文件验证重启后还有 20 组可恢复，用本地 HTTP 处理器验证明确拒绝不会递增版本，释放占用后的一次有效写入才递增。

<details>
<summary>从交付的增量补丁复现开工版（只在临时副本中反向应用）</summary>

如使用包含 401 追加修复的工作树，请选用 `validated/` 中的累计补丁与同目录回放脚本。旧版补丁仅对应首轮交付快照。在仓库根目录将 `patch` 设为匹配当前快照的 `tosub2-worktree-2026-12-24.patch` 的绝对路径。以下命令只复制依赖清单和三个源码目录，向临时副本加入相同的四个测试及一个夹具。选择函数时按下一个 Go 函数分隔，避免截断测试内嵌的 JavaScript。使用本地已有的 Go 工具链和模块缓存。

```sh
(
set -eu
umask 077
prior=$(mktemp -d)
cp -R go.mod go.sum cmd internal web "$prior/"
(
  cd "$prior"
  git apply --reverse --check -p2 --include='cmd/*' --include='internal/*' --include='web/*' "$patch"
  git apply --reverse -p2 --include='cmd/*' --include='internal/*' --include='web/*' "$patch"
)
{
  printf 'package console\nimport "testing"\n'
  awk '/^func / { emit = $2 ~ /^TestFrontend(ProtectedSettingsRefusalOutcomes|ProtectedSettingsLostResponseBindsNextRevisionAndContent|CPARefusalPreservesDraft)\(/ } emit' \
    internal/console/settings_outcome_test.go
} > "$prior/internal/console/paired_regression_test.go"
{
  printf 'package recyclebin\nimport (\n"context"\n"errors"\n"fmt"\n"slices"\n"testing"\n"time"\n"tosub2-go-port/internal/jobs"\n)\n'
  awk '/^func / { emit = $2 ~ /^(fixedSweep|TestRetentionSweepProgressAcrossBusyPrefix)\(/ } emit' \
    internal/recyclebin/sweep_progress_test.go
} > "$prior/internal/recyclebin/paired_regression_test.go"
printf '开工副本位于 %s\n' "$prior"
cd "$prior"
GOMAXPROCS=2 GOPROXY=off go test -v -count=1 -p 1 -timeout=10m -mod=readonly \
  -run '^Test(FrontendProtectedSettingsRefusalOutcomes|FrontendProtectedSettingsLostResponseBindsNextRevisionAndContent|FrontendCPARefusalPreservesDraft|RetentionSweepProgressAcrossBusyPrefix)$' \
  ./internal/recyclebin ./internal/console
)
```

开工版应有 10 个子用例断言失败，进程退出码为 1。若出现编译错误或缺少依赖，本次对照无效。当前版直接运行上方测试命令，退出码应为 0。配对结果表逐项列出结果和回收各轮计数。本轮已从交付补丁重建临时副本，三个目录移植测试前与开工副本逐字节一致，复跑结果与原实验一致。

</details>

## 另外八组开工版对照

这组使用相同的合成输入、事件顺序和外部可观察断言，仅向开工副本移植测试与夹具。8 个顶层测试在开工版均至少有一处失败，按最末级场景统计为 14/66 通过，当前为 66/66。它们与上方两个指定反例分别计数。另有一些问题在引入新保护后才显现，取舍表已标注“整合中”，不计入开工版对照。

| 观察对象 | 开工版通过数 | 当前通过数 | 独立判据 |
| --- | ---: | ---: | --- |
| 原 401 的诊断、组或版本变化 | 0/6 | 6/6 | 检查本地模拟服务的删除次数。清理名额为 1，每例均不得删除原账号，独立的 429 应处理 1 次。开工版只比较调用次数，当前还检查新增的私有保护记录 |
| 旧页面取消查询或探针 | 0/2 | 2/2 | 旧任务号 409，实际在途任务仍可取消，执行器未退出不得报告已排空 |
| 下载、导出与两类上传 | 0/4 | 4/4 | 每个入口独立改变 4 种确认字段与 5 种异常范围。身份改变应为 409，确认不完整应为 400。9 次错误外发计数仅来自 Sub2API 本地模拟端 |
| 同编号重用或已移除后的到期编辑 | 0/3 | 3/3 | 同邮箱、不同邮箱、已不存在均须拒绝旧确认，持久记录不变 |
| 手动永久删除和后台续清 | 0/1 | 1/1 | 手动第一组完成后第二组失败，回执只能报告第一组的一个历史编号 |
| 重启、扫描与整组清理共享目录 | 0/3 | 3/3 | 8 个保留目录均不得当作账号，清理合格历史后哨兵仍在 |
| 邮件、代理、接码及 Sub2API 编辑 | 12/36 | 36/36 | 四个编辑器各覆盖 9 种读写次序，含改回初值。服务端值与用户后来输入的草稿分别检查 |
| 接码报价来源变动 | 2/11 | 11/11 | 改地址、平台、密钥、服务或会话，旧报价应失效。另一个平台的编辑不得清除当前报价 |

**同时复现两组对照**可使用随交付提供的独立核验脚本。把 `tosub2-replay-2026-12-24.py`、`tosub2-worktree-2026-12-24.patch` 与 `tosub2-paired-evidence-2026-12-24.tsv` 放在同一个目录，在交付版仓库根执行 `python3 "$dir/tosub2-replay-2026-12-24.py"`，其中 `dir` 指向该目录。脚本只在临时副本中复原开工版和加装测试，禁用 Go 模块下载，核对每项通过或失败及两版各 10 轮回收计数。核验结果应为开工副本 19/81、交付版 81/81。该脚本仅适用于此次增量，构建和运行应用均不依赖 Python。

## 回收清单的同口径测量

在同一份代码、同一个 Go 测试二进制中对比两种读取方式。完整列表供页面使用，后台只取回收组编号、原删除时刻和状态。两者都对同一份含 128 组、每组 2 条历史、每条 4 行日志的内存数据取快照、排序，按同一时刻筛出 64 个到期组。完整列表与精简清单在同一组数据上的排序、内容和快照隔离另有回归测试。

```sh
GOMAXPROCS=3 go test -p 1 -count=5 -run '^$' -bench '^BenchmarkTrashSweepSnapshot$' -benchmem -benchtime=250ms ./internal/jobs
```

Apple M6，macOS arm64，Go 1.27.4。以下为[基准](../internal/jobs/trash_sweep_test.go)最后一组五次运行中各列的中位数。

| 内存清单路径 | ns/op | B/op | 分配次数/op |
| --- | ---: | ---: | ---: |
| 完整历史 `PublicHistory` | 2,714,412 | 777,804 | 25,860 |
| 仅清理字段 `SweepOnly` | 7,503 | 8,192 | 1 |

本次完整历史与精简清单的中位耗时之比为 **361.8 倍**。此前两组同命令的结果分别为 2,870,258 与 7,762、2,372,634 与 5,907 ns/op。机器同时运行其他测试，单次时间会波动。测量不含磁盘扫描、占用、提交、删除、网络或页面渲染，不能推断整个清理轮次或系统的速度变化。

## 复核方法与执行结果

决策表共 67 行，其中 41 行修正了复现偏差，26 行核对后保留原行为。按开工副本比对，新增 185 个 Go 测试函数，原测试函数均保留。表内、取舍说明和下方补充索引共引用 311 个不同的测试函数。一个测试可以核实多条规则，不能把行数、函数数和离散场景数相加。

| 检查 | 结果 | 验证范围 |
| --- | --- | --- |
| 规则追溯 | 通过 | 311 个函数均能定位到唯一源码，含全部 185 个新增函数。302 个非浏览器用例、9 个浏览器用例均通过。随附索引另含补充检查，合计 425 个不同函数 |
| 前端构建和一致性 | 通过 | 按顺序重建、用源码校验、逐文件比对两份产物。构建脚本运行结束后再次核对，文件内容一致，保留构建锁。开工时两份产物已存在未提交改动，未套用 CI 的干净工作树断言 |
| Chrome 159，macOS arm64 | 最后一次 31/31 通过 | CI 范围 5 项，扩展 26 项，零跳过。真实浏览器使用合成页面和独立目录。此前菜单时序失败和输出收尾超时分别记录在下文 |
| Go 1.27.4 全量脚本 | 最后两轮退出码均为 0 | 最后一轮 34 个有测试的包分别通过普通和竞态测试，额外 3 个包开启旧运行时夹具后通过竞态测试。格式、差异、产物、静态检查和临时生产构建通过。嵌套探针模块仅编译和静态检查，无测试文件 |
| 最低版本 Go 1.26.0，macOS arm64 | 通过，部分选项跳过 | 使用同一份源码的独立副本、离线依赖、`GOTOOLCHAIN=local` 和 `go test -count=1 -mod=readonly -timeout=55m -p 2 ./...`。34 个有测试的包，3,941 个顶层项通过，含 8 组模糊测试种子。53 项跳过，含 30 个浏览器入口、9 个辅助入口和 14 个需显式开启的项目。另一个浏览器入口的子项也需开关。此版本未实测浏览器和竞态 |
| 元数据解析与跨平台编译 | 通过 | Go 1.27.4 的只读解析模糊测试运行 5 秒、2 个工作线程，共 115,520 次执行。关闭 cgo 后交叉构建 Linux amd64 和 Windows amd64，并核对二进制格式与编译目标 |
| 外部环境 | 未验证 | 未在原生 Linux 或 Windows 运行，未运行真实 launchd 生命周期、外部 SDK、隔离发布容器、在线漏洞检查或真实业务服务。未部署、停止或清理本机实例 |

从仓库根目录可以按文档中的完整函数名运行 302 个非浏览器用例。下列筛选已与源码索引逐项比较，12 个包的结果均通过，未跳过。

```sh
pattern=$(awk -F'`' '{ for (i=2; i<NF; i+=2) if ($i ~ /^Test[[:alnum:]_]+$/ && $i !~ /InBrowser$/) print $i }' \
  docs/functional-review-2026-12-24.md | LC_ALL=C sort -u | paste -sd '|' -)
GOMAXPROCS=2 go test -v -count=1 -timeout=25m -p 1 -run "^($pattern)$" \
  ./internal/console ./internal/application ./internal/replenish ./internal/jobs \
  ./internal/accountinsight ./internal/inventory ./internal/accountquality ./internal/sub2api \
  ./internal/recyclebin ./cmd/tosub2 ./internal/inventoryremote ./internal/maintenance
```

本机前端构建及 [CI](../.github/workflows/go.yml) 的 5 个 Chrome 入口如下。扩展验证还运行同包其余的 `InBrowser` 场景，其中两项须先按[复制验收说明](pure-go-runtime/totp-reset.md#本地验证)生成临时脱敏样例，同时传入 `-reset-browser` 和 `-reset-public-pages`。测试浏览器使用独立配置目录，复制动作在本地拦截。

```sh
make frontend
go run ./cmd/build-web -check
diff -rq web/dist cmd/tosub2/web/dist
browser='/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'
go test -count=1 -timeout=20m ./internal/console \
  -run '^TestFrontend(Inventory(Protocol|Removal)?|ManualUpload|ProtectedSettings)InBrowser$' \
  -upload-browser "$browser"
pages=$(mktemp -d)
go test -count=1 -timeout=20m ./cmd/tosub2 \
  -run '^TestReset(ConsoleRequestLedger|ConsoleCompletesLocalBindings|StorageCheckpointsAndOfflineContinuation|CancellationAndInterruptedRestore)$' \
  -reset-public-pages "$pages"
go test -count=1 -timeout=20m ./internal/console \
  -run '^TestFrontendResetClipboard$' -reset-public-pages "$pages"
GOMAXPROCS=4 go test -count=1 -timeout=45m ./internal/console \
  -run '^TestFrontend.*InBrowser$' \
  -skip '^TestFrontend(Inventory(Protocol|Removal)?|ManualUpload|ProtectedSettings)InBrowser$' \
  -upload-browser "$browser" -reset-browser "$browser" -reset-public-pages "$pages"
go test ./internal/protocol -run '^$' -fuzz '^FuzzAccountInsightsParsers$' -fuzztime=5s -parallel=2
GOMAXPROCS=4 GOFLAGS='-timeout=45m' ./scripts/verify.sh
```

以下检查覆盖跨模块冲突、大列表和旧版兼容。

- 151 个定向竞态用例全部通过。另固定 `-shuffle=20261224`，在竞态检查下将 23 个涉及提交、并发取消、等待、恢复和关闭的场景各运行 5 次，共通过 115 次。
- 旧版兼容测试实际等到 5 分钟调度并验证在途关闭，慢响应测试等待 65 秒，两种本地传输各等待 31 秒。均在竞态检查下通过。v3 的顺序、接管和交付另由号池决策表中的用例覆盖。
- 历史查询以全量扫描为独立参照，覆盖指定一个目标、另一个目标为空、均匀分布和偏斜分布。16,383、16,384、16,385、32,768、65,537 条分别比较全部记录、归属操作、仅提及操作三种筛选，共 60 组、6,180 次分页核对通过。每页 100 条逐页比较，每页 15 条比较首尾，均检查越界空页。另有 3 个历史容量和更新场景通过竞态检查。复现用 [分页矩阵](../internal/replenish/run_matrix_test.go) 的 `TOSUB2_HISTORY_MATRIX=1` 和 [容量测试](../internal/replenish/run_working_set_test.go) 的 `TOSUB2_HISTORY_CAPACITY=1`。
- 库存使用临时目录验证 100 和 1,000 条合成记录的分批提交、分页、筛选与锁竞争，列表读取没有额外打开私有材料。单独用两条合成记录生成临时导出文件，离线导入和读回通过，外发请求为零。

初次全量验证暴露了开工副本也失败的旧布局断言、加入确认范围后缺少身份字段的前端测试数据，以及恢复限制应优先于通用错误的路径。后续轮次发现两个测试在执行器退出前继续下一步，以及将整目录删除的检查误用于单个任务登记。已分别用真实布局、完整确认、恢复优先级、工作线程释放及分开核对登记与清理范围的用例回归。Chrome 扩展检查另有一次桌面菜单失败，按绘制完成时机修正后，相关两个场景各重复 3 次，共 18 个子场景通过。

真实 Chrome 的 1440 像素深色库存页另有一次输出管道收尾超时。即使页面已返回成功，该次仍按失败记录。未放宽[进程收尾时限](../internal/console/frontend_browser_process_test.go)，也未忽略退出错误。7 个进程模拟测试在竞态检查下各重复 3 次均通过，其中故意保留输出端时，约 2 秒后均按预期报告错误。随后用原条件重跑 31 项通过，仍有环境相关的偶发超时风险。

## 边界与回退

本轮只在开发工作树和独立临时目录中验证。合成记录可以证明流程和调用次数，但不能证明真实网络、外部服务和多主机并发的行为。以下是仍需保留的限制。

| 模块 | 需要留意的边界 | 回退前的核对 |
| --- | --- | --- |
| 号池监控 | 旧父轮没有保存完整的 `skipped401Ids`，无法推回当时跳过的全部身份。升级无法补写不存在的证据 | 先处理等待中的子任务及交付回执，确认旧程序能读当前配置、历史和保护记录。保留迁移前的逐字节归档及独立配置 |
| 账号管理 | 未带身份、版本或任务编号的旧请求不能证明页面原来看到的对象。兼容路径只保留各自原有能力 | 前后端配套切换，刷新旧页面并重新读取目录。不可用旧页面继续原选择或重放未核实请求 |
| 回收站 | 续扫位置只在内存中，频繁重启会回到开头。真实存储故障会阻塞后续自动清理。目录复查与操作系统删除调用之间仍须保证数据目录单写 | 确认保留策略持久性，先核实 `purgeDirectoryReview` 和已提交的 `purging`。旧程序可能忽略新增保护。不能通过删除标记、重启或调整保留天数来恢复已开始清理的组 |
| 服务配置 | 保留策略写入待核实引起的暂停仅在当前进程有效。CPA 公开读回不能证明密钥内容。服务端保存成功也不能证明真实服务可用 | 核对保存版、运行时应用版和所有未知结果，先修复存储。已受理操作退出后再切换，避免新旧版本同时写入 |

**仅撤销本轮源码**时，使用相对开工副本生成的增量补丁，包含两份前端产物和本轮新增、删除的文件。在仓库根目录将 `patch` 设为补丁的绝对路径，先用 `git apply --reverse --check -p2 "$patch"` 检查，确认不会影响后来的编辑后再执行相同命令并移除 `--check`。有冲突时逐项合并，不能把整个工作树退到提交版本。该补丁不涉及运行数据，也不会恢复已经删除的数据。

**将来若回退已运行的程序**，先进入维护，确认所有持有者实际退出，备份完整一致的状态，再按上表核实兼容性。不得让旧程序直接消费它不能识别的在途记录。本轮没有执行部署、实例维护或数据回退。

<details>
<summary>补充回归索引（展开查看决策表以外的相邻路径）</summary>

**号池**

- 执行范围缺失、旧回调、连接的独立编辑和版本降级。`TestFrontendPoolCheckCanRecoverMissingExecutionScope`、`TestFrontendPoolCheckStaleCallbacksAndIndependentConnectionEdits`、`TestPoolCheckCannotFallBackToLegacyAfterDowngrade`
- 在途归属、清理保护记录、冷却等值和读回前取消。`TestAutomaticChildOwnershipRecheckedAfterGuard`、`TestPoolSub2RepairProtectionJournal`、`TestRepairCooldownVetoExpiresAtDeadline`、`TestCanceledBeforeReadbackPreservesOriginalIntent`

**账号**

- 到期时间清空、旧时间戳、缺字段和类型混用。`TestAccountExpirySelectionAcceptsExplicitLegacyZeroCreation`、`TestAccountExpirySelectionCompareOriginalOverrideAndClear`、`TestAccountExpirySelectionRejectsMalformedConfirmations`、`TestAccountPrivateSelectionsRejectDirectoryKinds`
- 旧账号弹窗、凭证弹窗和跨页选择撤销。`TestFrontendAccountDirectoryAccountDialogBindsIdentity`、`TestFrontendAccountDirectoryCredentialDialogDiscardsObsoleteConfirmation`、`TestFrontendAccountDirectoryCredentialDisappearsFromSelection`
- 提交时的目标、连接不存在或不可读、租约释放和保留新草稿。`TestCPAUploadRejectsAmbiguousRevision`、`TestFrontendAccountSub2ProtectedUploadRevision`、`TestFrontendCPAUploadBindsConfirmedRevision`、`TestFrontendCPAUploadInvalidationPreservesNewerSettingsAndDraft`、`TestManualSub2APIUploadMissingOrUnreadableSettingsFailClosed`、`TestManualSub2APIUploadReleasesSettingsAtAdmission`
- 取消时核对所见任务、拒绝冲突字段。`TestFrontendObservedAccountCancelCarriesShownReceipt`、`TestObservationCancellationRejectsAmbiguousAccountFields`

**回收站**

- 暂停标志的证据与期限、回执数量、历史完整性。`TestFrontendTrashPauseCannotOutliveTheAcknowledgedWrite`、`TestFrontendTrashPauseRequiresServerEvidence`、`TestFrontendTrashReceiptUsesCommittedCount`、`TestFrontendTrashRejectsIncompleteGroupAuthority`
- 清单复查、结果副本、移入、待核实恢复和永久清理范围。`TestRetentionSweepRechecksIDsWithoutRebuildingSnapshot`、`TestTrashCheckedTargetIDsAndPublicationAreIndependent`、`TestTrashHTTPMoveRejectsMalformedOrMismatchedAccountScope`、`TestTrashHTTPPendingSelectionMissingGroupAndRejectedRestore`、`TestTrashHTTPPurgeDiscoveryKeepsConfirmedHistoryScope`

**服务配置与维护**

- 迟到回执、旧私有副本、应用后读回和跨目标保护。`TestFrontendProtectedApplyBindsReceiptAndAvoidsRepeatingPrivateConfig`、`TestFrontendProtectedSettingsOldConfirmationCannotReplaceNewerDraft`、`TestFrontendProtectedSettingsStaleSuccessCannotClearSource`、`TestFrontendProtectedSub2RuntimeReadDoesNotMixTargets`
- 查询排除名单、空集合、版本与完整替换。`TestConsoleLegacyQuerySettingsExposeExplicitEmptyExclusions`、`TestFrontendInsightExclusionControlFollowsDirectoryAuthority`、`TestFrontendInsightExclusionsRequireCurrentSubject`、`TestFrontendInsightsPartialSettingsCannotClearExclusions`、`TestFrontendInsightsPolicyChecksSubmittedRevisionAndContents`
- 读回副本、独立失败、旧版启动和未决保存时的收尾。`TestInsightSettingsReadbackDetachesExclusionsAndChecksEveryID`、`TestInsightSettingsReceiptIndependentOfInventoryAvailability`、`TestInsightSettingsStartupCompatibilityAndIncompleteSwitches`、`TestInsightSettingsUnverifiedSaveCancelsButWaitsForRunningQuery`
- 策略矛盾回执、探针版本、修复与内容匹配。`TestFrontendPolicyRejectsContradictorySuccess`、`TestFrontendQualitySaveMatchesSubmittedPolicy`、`TestFrontendQualityValidatedRecoveryOnly`、`TestQualitySettingsExplicitRecoveryUsesValidatedGeneration`、`TestQualitySettingsMismatchedReadbackCannotReportSuccess`
- 维护切换连接、仍有活动、迟到轮询、超时和提交确认。`TestFrontendMaintenanceConnectionChangeRetiresPendingWrite`、`TestFrontendMaintenanceDisplaysIndependentActivityAndPendingExit`、`TestFrontendMaintenanceStaleHandlersAndIncompletePollCannotAuthorizeChanges`、`TestFrontendMaintenanceTimeoutAndOldPollCannotReplaceConfirmedState`、`TestFrontendMaintenanceWriteChecksExactAcknowledgementBeforeAdoption`
- 维护排空前的准入条件及响应时机。`TestMaintenanceRequiresJobAdmissionPauseBeforeDrain`、`TestMaintenanceResponseReleasesDecisionLockBeforeWriting`

</details>
