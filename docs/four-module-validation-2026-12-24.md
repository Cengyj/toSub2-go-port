# 四模块决策与验收记录

本次复核始于 2026-12-24，跨至本机时间 2026-12-25。基线为 `a080288a2f23` 及开工时的工作树。原有未提交改动仅在 `docs/ai-functional-architecture-prompt.md`，未纳入本次修改。核对了近期提交、未跟踪文件和工作树差异。[功能复核](functional-review-2026-12-24.md)和[本地缺失复核](unified-monitor/absence-review-2026-12-24.md)用作回归索引，旧截图、旧容器、先前测得的耗时均不作为当前验证结果。

用户希望只对刚选定的对象和目标执行一次，并知道最终是否生效、还要等谁、怎样恢复。判断结果需要四类证据。

1. **对象和范围**来自账号目录、库存、已选目标、过滤条件和确认清单。原始编号相同不代表同一类对象。只有显式“全部”可以扩大到全部匹配项。
2. **允许执行**还要核对当时的配置代次、连接、授权、独占资格和可用数据。入口通过后，延迟到执行时会变的条件还要再查。
3. **产生效果**看实际调用、上传意图、写入、确认回执和释放。已受理、已排队、已发出、已结束和已可靠保存是不同事实。
4. **结束与恢复**看原操作号、当前版本与内容、权威清单和执行器退出。明确拒绝可以在条件解除后重新确认。超时、矛盾回执和持久性未知要先读回。只允许续办已知的原操作，避免重复提交。

## 按模块验收

表内的 95 项是追加本地防重规则之前的阶段结果。最新补号验证单列在“本地交付防重”一节。此前的定向结果来自当时工作树在 macOS 上开启竞态检测的 95 项测试。按主要判断规则归入一个模块，交叉场景只计一次。其余完整包、浏览器和隔离平台结果见末尾。

| 模块 | 触发、冲突与根因 | 修改前 → 修改后 | 证据与验证入口 | 剩余风险和回退 |
| --- | --- | --- | --- | --- |
| 号池监控 | 同一目标的保存、执行和恢复争用同一轮。旧页面混用代次，补号候选忽略了历史交付，授权保存标志无法证明文件属于本次登录 | 连续两轮重复发送同一账号、可接受旧导出、探针拒绝显示库存短缺 → 先按交付记录和成员去重，核对本次导出，在发送前复核，分别显示未上传、已确认和未知 | **50/50 通过** · [四轮补号](../internal/console/pool_account_scheduled_test.go#L19)、[表单](../internal/console/frontend_pool_submission_test.go#L158)、[发送边界](../internal/replenish/delivery_deadline_test.go#L47)、[历史](../internal/replenish/run_archive_receipts_test.go#L109) | 外部删除及未标记记录需核实。先结清旧轮和归档，整套回退协调器、库存与控制台 |
| 账号管理 | 身份、操作代次、授权与显示元数据共用过宽或过窄的判断。只看编号会错对象，只看更新时间会误阻 | 同编号换人有 9 条路径错误受理，任务数量相同时也会误停，收尾中会重复计入。仅改日期会打断查询 → 按确认范围和操作代次准入，跟随原在途任务，显示修改独立 | **24/24 通过** · [同号换人](../internal/console/account_action_version_test.go#L45)、[误停](../internal/console/account_action_version_test.go#L117)、[套餐](../internal/console/subscription_refresh_test.go#L257)、[授权](../internal/application/observation_acquisition_test.go#L22) | 兼容请求可能不传点击时的版本。前后端一并回退，旧程序可能重新把显示修改视为操作变更 |
| 回收站 | 整批确认和逐组执行之间可换目录。仅凭同名、单条公共日志或占用错误判断不足 | 首组落盘中断后，后组替换目录可能被删除，非首组部分回执能报成功 → 保留原证据并在清理前复核，只认按顺序提交的完整组，故障停轮 | **12/12 通过** · [目录](../internal/jobs/trash_batch_ownership_test.go#L156)、[回执](../internal/console/frontend_trash_evidence_test.go#L50)、[续扫](../internal/recyclebin/sweep_progress_test.go#L75) | 历史完全无区分证据时无法追溯外部换目录。备份隐藏标记及元数据，先安全处理清理中记录再考虑旧程序 |
| 服务配置 | 把保存、应用、外部可用和浏览器草稿混为一谈。HTTP 状态相同，服务端语义可以不同 | 应用成功后可能再写、另一页的新副本会被删、放弃后旧按钮可提交 → 按原版本和编辑代次核对，清理前比对副本，状态按配置项显示 | **9/9 通过** · [冲突](../internal/console/frontend_settings_reconciliation_test.go#L5)、[重复应用](../internal/console/frontend_settings_reconciliation_test.go#L247)、[导航](../internal/console/frontend_browser_settings_clear_test.go#L111) | CPA 公开读回无法证明密钥内容。保留受保护文件、浏览器副本及对应密钥，不能靠旧页面重新保存来回退 |

## 入口、默认值与责任

路径相对仓库根目录。表中的测试链接定位到本次验收的测试定义。`web/src/app.jsx` 组合各页面，`internal/console/server.go` 执行路由、访问和维护检查。`cmd/tosub2` 的启动、关闭和 CLI 走服务生命周期及本地占用检查。观察、预览和历史接口不启动账号登录、删除或上传。需要观察远端的预览可以读目标，读取本地历史不触达上游。

| 入口 | 无已存设置时的起点 | 负责执行与恢复的位置 |
| --- | --- | --- |
| 号池策略、状态、记录 | 默认 Sub2API、总开关关。已有旧配置先投影，唯一启用的 CPA 可成为旧目标。新配置两目标各自自动重登关、重登优先开、排除空、冷却 5 分钟。旧总开关按原账号模式或库存的补充与清理开关投影。旧重登项仅 CPA 在账号模式且原总开关开时为开，Sub2API 为关 | [表单](../web/src/hooks/poolMonitor.js) → [旧配置](../internal/console/pool_monitor.go)、[v3 协调](../internal/console/pool_pipeline.go)、[阶段](../internal/console/pool_pipeline_phases.go) → Jobs 和 Replenish。读回含目标、策略、连接和轮次版本 |
| 每个目标的补充策略 | 自动补充关。数量开，目标 10。额度关，按合计，阈值 30%。提前关，比例 50%，有效期和提前量起始 0。间隔 5 分钟、单轮 5、总量 100、冷却 5 分钟。全部来源，凭证优先。清理关、上限 5，CPA 默认 `terminal`。刷新关。上传前复核关，1 次、间隔 10 秒 | [策略](../internal/replenish/policy.go)、[装载](../internal/replenish/service.go)、[发送条件](../internal/replenish/delivery_condition.go)。这些开关不能相互替代。显式零冷却与旧值缺省分别处理 |
| 账号管理、账号详情、凭证详情、批量导入、历史 | 默认两类记录，未选择。手动到期和订阅到期均允许空。上传目标和库存浏览偏好独立，首次分别为 Sub2API、CPA | [目录](../internal/console/account_directory.go) → [账号投影](../internal/jobs/account_snapshot.go)、[库存](../internal/inventory/scan.go) → [带类型的主体](../web/src/lib/accountSubject.js)、[勾选](../web/src/components/inventory/warehouse.jsx) |
| 回收站和保留期 | 新策略 schema 1、修订号 1、保留 0 天。允许 0–3650 整天。启动唤醒，此后每分钟及策略变化时检查，单轮 30 秒、最多尝试 20 组 | [保留策略与扫描](../internal/recyclebin/service.go) 决定是否到期及何时停轮，[Jobs](../internal/jobs/trash.go) 提交状态和实际清理，[页面](../web/src/hooks/accountTrash.js) 显示已确认结果 |
| 服务配置、概览与维护 | 维护默认关。受保护存储按服务端能力启用。老客户端的浏览器配置不自动迁入。各分项默认值见服务配置表 | [总览](../web/src/components/shell.jsx) → [受保护配置](../internal/console/integration_settings.go)、[仓库](../internal/settings/repository.go)、[维护协调](../internal/maintenance/coordinator.go) 和各自的策略服务 |

## 号池监控

基本次序为先判断证据是否有效，再看是否产生缺口，随后检查准入和上限，最后以发送与回执核算。下表的“执行一次”指每个获准的操作或原子阶段。观察和复核的读请求另计。

| 入口与对象 | 依据、时点、触发或阻止 | 冲突优先级与调用次数 | 结果、提示与恢复 | 代码与回归 |
| --- | --- | --- | --- | --- |
| 浏览或编辑 Sub2API / CPA | 首次读回两目标。切换只取各自草稿，含 `false` 与 `0`。后台轮次进展只推进状态 | 草稿与已应用配置分别保存。切页、预览、读记录均不改配置，不派发登录、上传、删除或取消。预览可记录本地观察和历史 | 另一目标的草稿保留。原样恢复全部字段后可在当前视图执行，空数字、缺字段、连接已换仍需修正 | [前端](../web/src/hooks/poolMonitor.js) · [交替](../internal/console/frontend_pool_submission_test.go#L158) · [复原](../internal/console/frontend_pool_submission_test.go#L399) |
| v3 保存并应用 | 同次读取的目标、总开关、本目标全部重登与补充策略、连接及配置版本均匹配。页面两目标均发 `reloginFirst=true` | 占用或版本变化先拒绝，0 次策略替换。有效一次只改全局选择与当前目标。不得连改各独立开关 | 忙时保留原策略与草稿。提交前 A→B→A 使旧按钮失效，保存期间锁定编辑。回执矛盾或丢失时，核对修订号恰好加一及两端完整策略 | [保存](../internal/console/pool_policy_save.go) · [准入](../internal/console/pool_pipeline_authority.go) · [保留另一目标](../internal/console/pool_monitor_v3_migration_test.go#L241) · [旧按钮](../internal/console/frontend_pool_submission_test.go#L54) |
| v1/v2 装载、重启、迁移 | 旧文件按原读法和暂停状态运行，原始字节、独立文件和生效实例均参与判断。仅用户明确保存触发迁移 | 未结案原子任务、读失败或不同实例已迁移，均不得重启旧行为。旧配置原始字节随 v3 配置一次提交，保留空白及独立文件 | 失败或未知不重复覆盖归档。重读版本和备份。修改前后分别确认已暂停的自动功能仍暂停 | [配置](../internal/console/pool_monitor.go) · [投影](../internal/console/pool_monitor_v3_migration_test.go#L163) · [字节与失败](../internal/console/pool_monitor_v3_safety_test.go#L203) |
| 执行已保存巡检、定时到点 | 查看已启用生效目标且本目标无脏值。手动请求绑定所示目标、策略、连接和轮次。定时受总开关、到期、维护、执行占用约束 | 过时轮次、版本不符、重复点击不启动第二轮。其他目标草稿不构成冲突。已受理手动库存任务不因总开关关闭而丢失 | 返回原轮次或拒绝。定时刚完成后刷新再判。保留已有手动续办，显式库存操作仍按自身准入 | [调度](../internal/console/pool_pipeline.go) · [版本](../internal/console/pool_check_snapshot_test.go#L44) · [手动续办](../internal/console/pool_pipeline_test.go#L163) · [库存预览与实发](../internal/console/pool_account_source_test.go#L533) · [等待和保存](../internal/console/pool_manual_wait_test.go#L19) |
| 旧优先级、双开和原轮接管 | 新轮使用保存版。旧 `reloginFirst=false` 可先维护，但 Sub2API 自动重登与远端清理双开时先保护原 401。在途按已提交阶段及原有子任务的回执推进 | 先记录父轮次意图，每个新子任务最多派发一次。意图本身不能证明受理。等待输入、登录失败但未退出、取消收尾、未确认发布均不推进。接管不再派发 | 结案后重新观察，明确失败或跳过也要重新判断。旧阶段已执行只接续剩余工作。人工结束等待不补造成功 | [阶段](../internal/console/pool_pipeline_phases.go) · [旧顺序](../internal/console/pool_pipeline_test.go#L153) · [在途](../internal/console/pool_repair_cleanup_test.go#L223) · [完整结案](../internal/console/pool_pipeline_test.go#L108) · [失败后重查并补充](../internal/console/account_pool_repair_pipeline_test.go#L474) · [接管](../internal/console/account_pool_repair_pipeline_test.go#L553) |
| 数量、额度、提前 | 数量开且完整有效数量 < 目标。额度开且全部必要窗口完整有效且合计基点 < 阈值×100。任一满足即有普通缺口。提前还需配置、有效期和剩余批次，目标 ≤ 数量 < 目标 + 提前上限，取到点成员、剩余配额和总余量最小值 | 数量和额度等值不触发，提前时刻恰到可触发。未知不能补零。身份或清单不完整可使两项都未知，单独额度未知不否决独立数量。多命中仍只用一次容量 | 保留实际缺口、未知原因和触发依据。等新观测或下一轮。普通需求过期不能改占未预约的提前名额 | [计算](../internal/replenish/policy.go) · [两端矩阵](../internal/replenish/demand_matrix_test.go#L12) · [提前](../internal/replenish/delivery_deadline_test.go#L220) |
| 两来源共用补充 | 轮次、连接、来源顺序、库存资格、归属、未决回执、冷却、单轮上限和物理总量同时通过。等待期间重判可变条件 | 由 Replenish 唯一调度。准备账号不独立上传，纯凭证不登录。明确跳过或明确拒绝后有余量可继续，已发送的拒绝占单轮额度。未知交付不回退到另一来源。已确认未列出按同轮操作号只占一次 | 同一轮初始触发和最终缺口分别记录。未确认查原操作号及当前范围。冷却或占用解除且缺口仍在才继续 | [容量](../internal/replenish/round_capacity.go) · [拒绝后候选](../internal/replenish/mixed_source_integration_test.go#L470) · [限额](../internal/replenish/mixed_source_integration_test.go#L554) · [不可见](../internal/replenish/mixed_source_integration_test.go#L582) · [未知](../internal/replenish/mixed_source_integration_test.go#L633) |
| 补号账号是否已在目标 | 目录代表、按实例归属的本地交付记录、同轮保存及独立的创建冲突检查。预览与轮次共用筛选。显式邮箱或完整成员与工作区可阻止新建，仅显示名、通用用户字段、不同工作区不能推断同一成员 | 先过滤再取上限，实际授权再判，远端写前按新清单再判。A 已保存后仍缺 1 的两个轮次从 A、A 改为 A、B。CPA 可见 A 也不再挤掉 B。其他组参与防重但不抬高本组可用数 | 受限字段只可否决创建。缺少标记、身份及本地回执时不能识别外部同一人。先核对远端和原操作 | [候选](../internal/replenish/account_owners.go) · [跨轮及重启](../internal/replenish/account_duplicate_test.go#L38) · [远端成员](../internal/replenish/account_duplicate_test.go#L102) · [适配器](../internal/inventoryremote/sub2_test.go#L131) · [准备中改变](../internal/replenish/account_duplicate_test.go#L219) |
| 同一成员换来源、换编号、暂不可见 | 对已确认但清单未出现的同轮保存，两种来源都排除重复成员，只按原操作计一次容量。确定发送后被拒的同一成员本轮也不重新派发。账号的历史确认按实例防重，未知从不允许重放 | 两个目标均按本地交付历史排除已上传对象。远端缺席、人工删除、巡检清理和重启均不撤销记录。另做当前创建冲突检查 | 拒绝只花一次发送机会，独立 B 有名额可继续。即使有明确删除回执也不自动补回。其他实例独立判断 | [同成员](../internal/replenish/account_duplicate_test.go#L81) · [互换来源](../internal/replenish/account_duplicate_test.go#L329) · [拒绝](../internal/replenish/account_duplicate_test.go#L361) · [删除后仍排除](../internal/replenish/account_duplicate_test.go#L150) |
| 账号登录与实际导出 | 同一账号锁、父子号、操作代次、授权号、写方核实的文件路径和内容均匹配。新导出不能沿用上一份的访问或非空刷新材料，首次导入可以无旧文件。等待输入和执行器收尾都不通过 | 补号准备只负责本次登录，独立上传 0 次。旧文件只改格式、旧授权回滚、首次通知前后被替换、重复通知或缺少写方证明均不能触发上传。纯凭证不经过登录分支 | `account_authorization_unconfirmed` 表示未上传。按原编号核实，重启不能凭成功标志补造绑定。另一个合格候选仍可独立处理 | [写方](../internal/protocol/token_checkpoint_test.go#L20) · [原操作与重启](../internal/jobs/replenish_export_test.go#L16) · [旧格式](../cmd/tosub2/pool_account_login_test.go#L152) · [换文件](../internal/console/pool_account_freshness_test.go#L47) · [归属保护](../internal/replenish/account_duplicate_test.go#L316) |
| 登录后探针阻止 | 上传检查开关、阻止条件、授权有效期、配置版本。探针结束、记录落盘和发送意图提交后仍要核对。一次检测与多次本地版本核对分别计数 | 仅该项被拒时 `not_sent`，发送 0、确认 0、占用发送名额 0、冷却 0。合格候选单独受检。探针策略变更或无法读取停轮，拒绝跨版本改选。凭证恰到过期点 0 次发送 | 账号准备次数仍受限。未发出时只解除原意图。确定策略并开始新决策后才可发送。失败过的首项不永久占第一位 | [阻止](../internal/replenish/account_duplicate_test.go#L277) · [策略变化](../internal/console/pool_account_quality_guard_test.go#L20) · [凭证日志](../internal/accountquality/inventory_upload_test.go#L121) · [发送意图](../internal/replenish/delivery_commit_boundary_test.go#L15) · [无法读取](../internal/replenish/delivery_commit_boundary_test.go#L19) · [过期](../internal/replenish/delivery_deadline_test.go#L16) · [排序](../internal/console/pool_account_freshness_test.go#L18) |
| 直接返回、等待后核对、巡检历史 | 父任务、子任务和领取号去重，按每条原始发送、确认和后验读回核对汇总。未决优先，清理结果与补充结果独立 | 已保存授权不增加上传数。前项成功后末项未决，保留已确认数并阻止重提。回执矛盾不能按已完成释放，重复点击和旧闭包追加写入 0 次 | 展示「账号未上传」、其他候选实际确认数量或「补号回执待核实」。保留原操作号，重新核对时只读 | [未发出](../internal/console/frontend_monitor_account_outcome_test.go#L117) · [独立保存](../internal/console/frontend_monitor_account_outcome_test.go#L137) · [矛盾](../internal/console/frontend_monitor_account_outcome_test.go#L151) · [其他结果](../internal/console/frontend_monitor_account_outcome_test.go#L220) · [后验确认](../internal/console/frontend_monitor_account_outcome_test.go#L178) · [阶段](../internal/console/frontend_monitor_probe_followup_test.go#L8) · [末项未知](../internal/console/frontend_monitor_probe_followup_test.go#L27) · [重查](../internal/console/frontend_monitor_probe_followup_test.go#L78) |
| 连续额度、同轮恢复 | 按归属、测量来源、窗口保留最近已消费时刻。只有明确保存消耗额度基线，非额度保存会清除前一连续基线。等时异值、删除旧副本、A→B→A 原时间均不算新测量 | 单靠重复读数不再派发。重启恢复同一检查点。更新的已知读数、新归属或独立数量条件仍可用 | 两端及兼容窗口交替原有 8 个预检或恢复断言失败，修复后均阻止重复。超过预算时用保守截止时刻控制遗漏键 | [检查点](../internal/replenish/round_checkpoint.go) · [交替](../internal/replenish/demand_evidence_test.go#L273) · [边界](../internal/replenish/demand_evidence_test.go#L358) |
| 上传前复核、候选准备和最后发送 | 复核次数和间隔按选中策略。异步准备、质量检查、意图落盘后越过健康、临时阻断或额度截止时刻，用同次清单重新判断。截止等值即失效 | 准备前有缺口也不能替代发送时资格。两个来源各自从误发 1 次、读 3 次修正为写 0 次、读 2 次。独立条件仍有效才发。手选上传保留原语义 | 明确未发送才释放意图。确认新观察出现缺口后，同一来源可发 1 次。已发送且回执不明保持未决 | [发送](../internal/replenish/delivery_condition.go) · [截止](../internal/replenish/delivery_deadline_test.go#L47) · [独立条件](../internal/replenish/delivery_deadline_test.go#L167) · [等待重查](../internal/replenish/round_sources_test.go#L254) · [意图后换连接](../internal/replenish/delivery_commit_boundary_test.go#L123) |
| 管理失败、401、429、可调度 | 失败的管理请求不能指向某账号。普通 429 是受限，额度耗尽需要完整独立证据。调度状态、上游异常和清理授权分别判断 | 身份冲突禁止清理。有效的临时阻断仍排除该记录。期限到达后旧数据不能直接转可用。永久禁用不因时限自动解除。清错成功不代表恢复调度 | 旧版缺截止时间的冲突观察标待核实。重新读取目标。读取 CPA 本地状态的 304 不延长原健康或额度测量时刻 | [证据](../internal/inventoryremote/sub2_cleanup.go) · [调度](../internal/replenish/sub2_scheduling_conflict_test.go#L18) · [旧快照](../internal/replenish/sub2_scheduling_conflict_test.go#L109) · [额度](../internal/inventoryremote/sub2_quota_cleanup_test.go#L151) |
| 双开时原 401 的两条合法路径 | 已有账号须本轮登录明确被拒并完整结案。另一条必须本轮确认本地账号与纯凭证两者均不存在。未匹配登录、未知原因、仅令牌过期不成立 | 回收历史、纯凭证、未决交付、冲突归属、读取失败或在途子项优先阻止按缺失删除。缺失路径在写意图后最后复核，两类归属占用持续至请求返回或失败。独立记录仍可处理 | 请求结果未知时由未决记录阻止重发。重启后续办原轮即使重读也不能按缺失删除，必须在新轮重新发现、核实 | [缺失契约](unified-monitor/absence-review-2026-12-24.md) · [拒绝](../internal/console/pool_repair_cleanup_test.go#L20) · [缺失](../internal/console/pool_sub2_absence_test.go#L68) · [占用](../internal/console/pool_sub2_absence_test.go#L601) · [新旧轮](../internal/console/pool_sub2_absence_test.go#L510) |
| 单删和批量清理 | 手选单删允许正常对象，按原观察核对目标、连接、范围、绑定、账号及私有指纹。策略清理还需复核原异常。阻止可识别的同编号换人和缺少对应证据的旧观察 | 每条最多一次删除。HTTP 200 含待定、失败或矛盾标记不计成功。外层 `status` 可省略，出现时只收明确成功。内层 `data.status=error` 是原账号状态，仍须明确的对应删除回执 | 未知保留原操作号，只读核实。CPA 后续确认不存在与本次已删除分别展示，历史次数不追改 | [删除](../internal/replenish/remote_delete.go) · [身份](../internal/replenish/sub2_delete_fence_test.go#L164) · [旧版](../internal/replenish/remote_delete_test.go#L117) · [回执](../internal/inventoryremote/sub2_cleanup_test.go#L248) · [界面](../internal/console/frontend_cleanup_receipt_test.go#L133) |
| 预览、分页、历史清空 | 当前目标或全部目标，先按类型、实际活动与操作号过滤、合并父子，再分页。清空按目标范围覆盖各页及全部活动类型，逐条核实归属、原操作及结案，父项和维护子回执只计一条 | 读与归档均 0 次业务派发。未决、缺证据、工作未退出保留，父子归属矛盾可能拒绝读取。归档只改变显示集合，不改调度恢复 | 按原编号精确查回。原地替换、同号异主需检查存储。已确认的独立本地恢复可重新判定。清空响应丢失只刷新 | [历史](../internal/console/pool_pipeline_history.go) · [清空](../internal/console/pool_history_clear.go) · [跨页](../internal/console/pool_pipeline_history_archive_test.go#L49) · [归属](../internal/console/pool_history_clear_test.go#L171) · [原回执](../internal/console/pool_history_clear_test.go#L235) · [并发替换](../internal/console/pool_pipeline_history_archive_test.go#L309) · [浏览器](../internal/console/frontend_monitor_clear_browser_test.go#L14) |

数量与额度的“完整”依目标而定。CPA 按正常凭证的 `QuotaID` 去重，Sub2API 脱敏清单按合格 OAuth 行计数。额度按归属去重，每个归属的短窗和周窗都适用时取较小值，再按策略汇总。一窗明确不适用才可以只看另一窗。完整的 CPA 空清单可得到零基点，Sub2API 无任何额度快照时为不支持。两目标对 HTTP 400 的交付确定性不同。Sub2API 明确拒绝时，优先来源部分拒绝的两个顺序各发送 4 次，确认 3 次。CPA 相同状态若结果未知就停，不能按次数补发。

## 账号管理

| 入口与对象 | 依据、时点、触发或阻止 | 冲突优先级与调用次数 | 结果、提示与恢复 | 代码与回归 |
| --- | --- | --- | --- | --- |
| 目录、详情、历史、搜索 | 账号按规范化邮箱取最新创建时间，同时间按较大编号。凭证用 `credential:` 和库存编号，另核对成员、工作区和授权 | 不按邮箱把两类合并，不把账号某次历史替代另一条。列表只读不加载私密资料。私密详情先确认类别、创建时间与操作版本，返回前再核身份 | 读失败保留旧视图及警告，撤销依赖该次读取的操作资格。一次读回只解锁对应模块 | [目录](../internal/console/account_directory.go) · [代表](../internal/jobs/account_snapshot_test.go#L82) · [混合](../internal/console/account_directory_test.go#L54) · [读取失败](../internal/console/frontend_account_directory_test.go#L809) · [详情](../internal/console/account_info_identity_test.go#L54) |
| 单条与批量导入、重导 | 账号按同邮箱和完整资料处理。重要输入或代理改变走原重导校验。相同资料只编辑日期走到期更新。纯凭证文件单独审查与入库 | 回收中或同对象忙先阻止对应操作。仅日期变化不撤销进行中的查询、排队或自动子任务。持久性未决时不能把同值重试当已成功 | 结果分开显示新增、更新、跳过及本地持久性。显式重试只补需要的本地提交。纯凭证不产生登录 | [重复账号](../internal/jobs/unique_email.go) · [资料对照](../internal/jobs/duplicate_expiry_isolation_test.go#L24) · [同值](../internal/jobs/duplicate_expiry_isolation_test.go#L103) · [浏览器](../internal/console/frontend_account_directory_import_browser_test.go#L15) |
| 当前页、所有匹配、跨页勾选 | 可见行、所有匹配编号和已勾选集合分别决定范围。确认后核对原对象、顺序、能力与当前列表。选择时记录授权和操作事件数 | 同授权仅改到期或套餐可保留勾选，新的确认用新的库存修订号。代际、状态、资格、操作或同编号人员变更使旧确认失效 | 混选上传或删除须选本次处理的类型，另一类 0 次写入并保留。旧按钮、迟到查询不得恢复失效勾选 | [页面](../web/src/app.jsx) · [授权与元数据](../internal/console/frontend_credential_selection_metadata_test.go#L14) · [换人](../internal/console/frontend_account_directory_confirmation_test.go#L11) · [混选](../internal/console/frontend_account_directory_confirmation_test.go#L243) |
| 登录、重登、补密码、2FA、续办、取消 | 仅账号。能力由真实账号状态、正在运行的操作、安全恢复和授权形式决定。旧 `unsupported` 授权不能用于读取授权成果或重用流程 | 手动新登录可取得新授权。取消只作用于原任务。凭证不进入以上入口，历史停用和缺少资料均不能伪造可执行状态 | 等待人工输入和收尾保留占用。等待操作结束或按原号处理恢复。浏览和刷新不重派 | [判定](../internal/console/account_selection.go) · [能力](../internal/console/frontend_account_directory_test.go#L618) · [命令](../internal/console/frontend_account_commands_browser_test.go#L26) · [2FA 交互](../internal/console/frontend_totp_activity_browser_test.go#L19) |
| 单条与批量账号命令 | 新单条请求回送 `X-Account-Version`，新批量为每个明确编号回送 `accountVersions`。只改显示日期不换代。旧客户端可整体省略。头字段、范围缺失、显式空值或混用不同动作的条件均不能降级 | 整批受理前核对全部记录。有一个过期则 0 次入队。分项提交时 Jobs 在锁内再查，后续项若已变更按分项拒绝，不撤销已经受理的项。重复点击或同时到达只有一个能进入原队列 | 9 条同编号换人路径曾错误受理，现拒绝且元数据不变。切换工作须等原执行器释放，期间换人或新轮次都不接管。无版本旧请求只能从本次服务端读取时开始保护 | [命令](../web/src/hooks/accountCommands.js) · [选择](../internal/console/account_selection.go) · [入队](../internal/jobs/selected_action.go) · [换人](../internal/console/account_action_version_test.go#L45) · [日期和双击](../internal/console/account_action_version_test.go#L82) · [同时到达](../internal/jobs/selected_action_test.go#L75) · [收尾](../internal/jobs/selected_action_test.go#L38) · [页面](../internal/console/frontend_account_commands_test.go#L318) |
| 在途输入、取消和等待页私有信息 | 新页面以 `X-Account-Record-Version` 与 `X-Account-Operation-At` 固定记录与本次任务，输入还需对应阶段和 `X-Account-Prompt-Version`。离开再回到相同阶段会更换代次，普通进度不会清空草稿 | 错人、错操作或部分条件拒绝。准备后检查对象、任务和阶段。同一操作已受理但读回时换人，不返回另一人的资料，不重发。接码不得领用另一轮租用的号码 | 保留等待或收尾占用，维护时允许已有工作的必要输入和取消。停止请求已受理仍需等工作线程退出。2FA 日志存在、读取失败和明确不存在分别判断，异常只拦相关账号的导出 | [输入](../internal/console/account_input.go) · [两入口](../internal/console/account_input_identity_test.go#L16) · [前后复核](../internal/jobs/input_expectation_test.go#L137) · [等待代次](../internal/jobs/input_prompt_version_test.go#L5) · [相同阶段再次等待](../internal/console/frontend_input_identity_test.go#L138) · [原订单](../internal/console/account_prompt_version_test.go#L20) · [迟到取号](../internal/console/account_prompt_version_test.go#L93) · [等待页](../internal/console/account_action_version_test.go#L283) · [隐藏和复制](../internal/console/frontend_totp_read_test.go#L119) · [错版私有读取](../internal/console/frontend_totp_read_test.go#L68) · [已受理](../internal/console/account_input_identity_test.go#L98) · [刚启动](../internal/jobs/selected_action_test.go#L106) · [导出](../internal/jobs/totp_list_state_test.go#L66) |
| 当前执行器收尾期间另有启动请求 | 同邮箱资料变化需要执行器退出后接续，原操作时间不变。每次被受理的改动独立更新 `restartVersion`。单行停止回送 `X-Account-Restart-Version`，全局范围也包含这次变更 | 先停止时不能阻止随后合法提交。先提交时，旧行或旧范围不得撤销新启动，HTTP 409，拒绝后新任务只运行一次。排队转执行不改变原意图 | 完整读取后新确认可撤销重启，旧执行器仍须正常收尾。仅在有相关状态时传新字段，进程重启不重放该意图 | [服务端与 A→B→A](../internal/console/account_action_version_test.go#L189) · [执行器收尾](../internal/jobs/selected_action_test.go#L126) · [页面](../internal/console/frontend_input_identity_test.go#L173) · [无效字段](../internal/console/frontend_input_identity_test.go#L204) |
| 停止全部 | 目录按邮箱选代表。停止数取同一快照中仍可停止的任务和待重启意图，跨页、跨筛选，含非代表记录。仅旧版回退到行统计。新页面回送 `X-Account-Cancellation-Version` | 排队集合变化即使数量相同也须重新确认。旧确认 0 次取消，原集合进入运行不影响停止。只释放本次取消涉及的原接码订单。已停止待退出时保留占用，不重复计入停止数。另有待重启意图时可刷新后撤回 | 成功只提示已提交停止请求与尚需收尾，保留独立勾选。数量、范围版本或待核实标记矛盾时不重发，先重新读取。目录缺少新停止范围时只限制这一入口 | [两页与同数量替换](../internal/console/account_action_version_test.go#L117) · [非代表任务](../internal/console/account_action_version_test.go#L172) · [浏览器逻辑](../internal/console/frontend_account_commands_test.go#L204) · [并发停止](../internal/console/cancellation_scope_test.go#L19) · [保存失败](../internal/console/cancellation_persistence_test.go#L16) |
| 用量、批量探针、单条探针 | `all=true` 与显式清单互斥，显式空清单、空值、重复或未知字段不能扩大范围。账号用所见操作和可核实的授权版本，凭证必须带授权版本。取得读取权限后再比对 | 改版前的按钮 0 请求，已排队但换授权 0 上游请求。合并只能归到原工作。返回的受理、合并、跳过须互斥且恰好覆盖显式集合，全部合并或跳过允许没有新任务号 | HTTP 202 只证明受理。未知、漏项、重复或错对象只核实。全量允许页外项目。一个范围读取失败不借用另一个范围的计数 | [接口](../internal/console/account_quality_request.go) · [范围](../internal/console/account_observation_scope_test.go#L13) · [回执划分](../internal/console/frontend_observation_receipt_test.go#L7) · [两次换版](../internal/console/frontend_observation_version_test.go#L35) · [租约](../internal/accountquality/provider_test.go#L308) |
| 同一目录授权、排队、接管 | `accountVersion` 对应记录及操作，`authorizationRevision` 对应所见授权。页面从当前状态接口的 `selectionAccounts` 取得显式清单的配对值，提交时覆盖每个账号。纯凭证只走原授权路径 | 排队、取占用、发出和提交时都不可借用换人后的同版授权。上传前检查只接管原账号、同授权与同一组参数的任务。正例共用一次，换人或换授权后旧任务 0 次执行 | 账号批量请求缺字段、空值或混入其他主体须重新读取。释放后新任务可执行一次。旧无条件请求仍走兼容校验 | [读与发](../internal/console/account_observation_binding_test.go#L19) · [同版换人](../internal/console/account_observation_binding_test.go#L140) · [用量队列](../internal/accountinsight/provider_test.go#L359) · [探针接管](../internal/accountquality/provider_test.go#L339) · [页面恢复](../internal/console/frontend_observation_account_version_test.go#L133) |
| 模型列表和手动探针 | 打开只读目录及局部历史，启动须显式选择。已知授权与所示目录一致。后来的同版快照不再重复加载。按原请求号和授权取消或核实 | 授权变化前的点击与回车不能改新列表。已确认取消仍在收尾时 0 次重复取消。旧任务在途报忙，完结后当前版可读空闲，保留原冷却 | 旧结果不展示到新授权，原号仍可查。请求号相同但版本不同不能接管。清单不明保持警告 | [后端](../internal/application/account_quality_manual.go) · [当前与原号](../internal/application/account_quality_manual_revision_test.go#L116) · [取消](../internal/console/frontend_probe_authorization_test.go#L154) · [目录](../internal/console/account_observation_binding_test.go#L98) · [同版换人](../internal/application/account_quality_manual_revision_test.go#L72) · [原号](../internal/console/frontend_manual_probe_selection_test.go#L11) |
| 刷新套餐 | 使用已存授权，独立于自动用量查询。账号请求回传身份、操作时间、尝试、方式及操作版本，老客户端可发 `{}`。凭证带库存修订与代际。只接受原主体、已核实套餐、来源及同一观测时刻 | 同对象在途只发一次。失效、换代、安全恢复、过期均不重新登录。迟到或矛盾不采用。持久性未知不带回另一代账号，已结束租约不能重复提交 | 保留最近可靠记录。页面显示失败或待核实，读回后才用新值。正例新旧请求各一次读取、一次释放 | [入口](../internal/console/subscription_refresh.go) · [抢占](../internal/console/subscription_refresh_test.go#L121) · [提交](../internal/console/subscription_refresh_test.go#L257) · [凭证](../internal/console/frontend_credential_observations_test.go#L306) |
| 到期、清空与重启 | 手动到期优先，清空回退到已知订阅到期。未知保持未知。令牌到期只影响授权资格。旧手动值与身份在保存前重新比较 | 仅显示编辑保留查询依据，重启仅在 `display_update.at` 与保存的更新时间相符时沿用。代理、操作或安全状态变化仍撤销相关旧结果。提醒本身 0 次停用、删除、上传 | 明确空值和浏览器时区一并提交。回执未知保留草稿，先读回。新值不会反推其他到期 | [版本](../internal/jobs/query_accounts.go) · [重启](../internal/jobs/account_observation_metadata_test.go#L12) · [交错](../internal/jobs/account_observation_metadata_test.go#L36) · [清空](../internal/console/frontend_credential_observations_test.go#L425) |
| 下载、上传与移除 | 账号下载、导出和上传按同序确认清单复核身份、保存授权、当前操作和目标连接。纯凭证核实修订、代际、库存状态、未决回执和资格。下载须为当前可读取成果 | 下载不启动登录。执行前同编号换人、连接变化或等待清理阻止该对象。回收只影响本地账号组，凭证按库存独立移除，两者 0 次联动远端删除 | 成功项与未决项分别读回，回执丢失按原操作号核实。移入回收站仍保有本地归属 | [账号检查](../internal/jobs/account_snapshot.go) · [整单](../internal/console/account_batch_identity_test.go#L178) · [结果换版](../internal/console/account_batch_identity_test.go#L239) · [输入读完再查](../internal/jobs/credential_display_read_test.go#L14) · [上传版](../internal/console/sub2_upload_revision_test.go#L50) · [移除](../internal/inventory/removal_test.go#L203) |
| 当前与回收日志、分页和复制 | 活动日志按 `accountRecordVersion`，不随同一任务新增日志而失效。归档按组编号与历史编号。读前、读完及页面回执检查原身份 | 与清理、恢复、同编号重导交错时，失效读取 0 条新对象数据。日志归档自身必须属于本记录，父目录有证明不能代替子目录 | 迟到结果不得合并到另一记录。换人收起旧行，当前记录重新请求。无版本的旧页面无法核对点击时未传的身份 | [跨请求](../internal/console/account_log_identity_test.go#L63) · [重导](../internal/jobs/log_archive_owner_test.go#L158) · [新页](../internal/console/frontend_log_identity_test.go#L24) · [复制](../internal/console/frontend_log_identity_test.go#L106) |

## 回收站

| 入口与对象 | 依据、时点、触发或阻止 | 冲突优先级与调用次数 | 结果、提示与恢复 | 代码与回归 |
| --- | --- | --- | --- | --- |
| 移入整组、同邮箱再导入 | 确认当时的代表记录，锁定规范化邮箱及所含全部历史。暂停和归档前复查异常清理标记。恢复和永久清理另查完整目录归属 | 新导入不能接管在回收站的账号。移入时取消该组查询及排队和执行中的任务，等执行器退出才提交。重复操作只发布一次，无关账号仍可用 | 全批元数据成功才报告移入，失败保留原资料。组数按账号，历史编号数可更多 | [Jobs](../internal/jobs/trash.go) · [并发](../internal/jobs/trash_safety_test.go#L377) · [迟到](../internal/jobs/trash_safety_test.go#L583) · [同邮箱](../internal/jobs/trash_identity_test.go#L13) |
| 整批恢复与永久清理竞争 | 仅 `trashed` 完整组能恢复。重验编号、目录和恢复占用，核查前次中断留下的本组标记 | 恢复先提交则旧清理选择失效。清理已提交 `purging` 后禁止恢复。仅恢复历史及资料，0 次旧任务登录或上传 | 拒绝部分恢复。重启和旧暂停字段缺失时仍暂停自动恢复与旧同步。后续新操作须显式发起 | [目录](../internal/jobs/trash_directory.go) · [结案](../internal/jobs/trash_safety_test.go#L126) · [暂停](../internal/jobs/trash_batch_ownership_test.go#L234) |
| 已确认分组的彻底删除 | 初检所有选择，可靠写入不可逆标记及目录复核清单，随后逐组核实、删除、结算。存储未确认不得执行新的破坏动作 | 清理按请求顺序，错误即停。只计本次已确认完整前缀，不能按历史编号数、选择数或乱序回执报成功。额外清单写失败不再为写错误提示而重放 | 未决留在列表。若 `purging` 已提交，只能续清。原提交未确认先读回状态，不能假设可以恢复 | [提交](../internal/jobs/trash.go) · [故障注入](../internal/jobs/trash_batch_ownership_test.go#L546) · [部分结果](../internal/console/frontend_trash_evidence_test.go#L196) · [前缀](../internal/console/frontend_trash_evidence_test.go#L50) |
| 原目录被换、旧日志及重启 | 同名不足以证明归属。明确 owner 按原规则核对。仅日志时同时核对摘要中所有结构化事件、未配对文本与重复次数。无摘要旧目录用绑定原移入时间、组号与记录号的私有标记 | 他组标记、无法验证的同级文件、摘要内容不符先阻止。删除前和错误处理时再查。标记独占创建，不覆盖。目录本就不存在可以处理 | 归属异常保留数据。根状态仍为 `trashed` 可核实后恢复。已提交只续清。先备份再安全移出冲突资料或恢复证据 | [复核](../internal/jobs/trash_directory.go) · [换组](../internal/jobs/trash_directory_binding_test.go#L15) · [中断](../internal/jobs/trash_directory_binding_test.go#L177) · [先前副本](../internal/jobs/account_directory_ownership_test.go#L854) |
| 新归档、无摘要和交换目录 | 随 `operation-logs` 保存私有 `owner-v1`，根记录保留 `log_archive_origin`。移入前、暂停后、追加前、读取及实际清理时验证。合法旧无标记记录按历史证据判断 | 相同摘要、同编号新人、仅替换子目录或在钩子中换目录都不能取得原归属。初检失败时 0 次清理。已运行钩子后发现换目录则不删目录，保留清理中 | 停止写入及展示他组内容。整个日志目录缺失时保留已归档回收摘要并显示警告。备份并还原正确目录后，按原状态恢复或只续清。旧库无独立证据时不能推断事前换目录 | [归属](../internal/jobs/log_archive_owner.go) · [次序和重启](../internal/jobs/log_archive_owner_test.go#L17) · [旧入口](../internal/jobs/log_archive_owner_test.go#L195) · [损坏和兼容](../internal/jobs/log_archive_owner_test.go#L245) · [暂停时替换](../internal/jobs/log_archive_owner_test.go#L495) · [同时移入](../internal/jobs/log_archive_owner_test.go#L606) · [旧零时间](../internal/jobs/log_archive_owner_test.go#L663) · [缺目录时警告](../internal/console/account_log_identity_test.go#L17) |
| 彻底删除补查同邮箱旧目录 | 在本地清理前补查未入册历史。主元数据、结果文件、授权与恢复日志按原归属优先级读。文件不存在、路径为链接与实际存储异常有区别 | 读取故障优先于本项可清理，0 次清理钩子，不移除墓碑。无关账号或符号链接不授权清理 | 原误报完成、重启复活改为保留 `purging`。修复存储，重启重读后仅续清一次 | [发现](../internal/jobs/restore.go) · [四来源](../internal/jobs/trash_discovery_read_test.go#L40) · [存储](../internal/jobs/trash_discovery_read_test.go#L100) · [链接](../internal/jobs/trash_discovery_read_test.go#L137) |
| 保留策略和截止日期 | `原移入 UTC 时刻 + 天数 × 24h`，恰到即符合。修改天数从原时刻重算。0 天停止新增到期，已提交清理仍可续清 | 维护暂停或本进程持久性未确认，先停自动清理。版本相同但天数不同、旧响应晚到、读失败不能覆盖较新设置或直接提交缩短期限 | 保留列表和草稿，无法确认时不推算截止。明确读回当前修订及天数后恢复保存 | [服务](../internal/recyclebin/service.go) · [边界](../internal/recyclebin/service_test.go#L92) · [零天](../internal/recyclebin/service_test.go#L164) · [读序](../internal/console/frontend_trash_session_test.go#L111) |
| 保留期持久性未知后确认 | 已写却无法证实，先暂停自动清理。确认前再读原文件。权限、类型、过大或读中换文件与已完整读取的格式损坏分开 | 明确读故障 0 写入、0 清理。读到更新版要求先复核。确认当前可修复版一次写入并完整读回版本和天数 | 原来能把第 6 版的 0 天改成第 4 版的 1 天。现保留磁盘原值与警告。修复后显式确认 0 天只续清已提交组 | [设置](../internal/recyclebin/service.go) · [不可读](../internal/recyclebin/policy_confirmation_test.go#L56) · [新版](../internal/recyclebin/policy_confirmation_test.go#L172) · [回读](../internal/recyclebin/policy_confirmation_test.go#L15) |
| 21 组到期，前 20 组持续忙 | 每轮至多尝试 20 组，忙也计入。下一轮按稳定顺序从后继继续，按当前状态、策略及维护重新判断 | 单组忙可让其他组推进。若同时发生目录证据丢失、上下文结束或持久性故障，优先停轮。暂停和改策略发生后不能沿用上轮资格 | 正常续扫第 21 组有机会处理。故障排除后复查原位置，解除占用后原组仍可处理 | [扫描](../internal/recyclebin/service.go) · [续扫](../internal/recyclebin/sweep_progress_test.go#L75) · [改策略](../internal/recyclebin/sweep_progress_test.go#L152) · [暂停](../internal/recyclebin/sweep_progress_test.go#L129) · [故障](../internal/recyclebin/sweep_progress_test.go#L188) · [叠加](../internal/jobs/trash_directory_binding_test.go#L124) |


## 服务配置

[配置概览与分项](../web/src/components/shell.jsx)汇总各自可证明的结果。[通用回执](../web/src/lib/settingsOutcome.js)负责判断是否受理和是否要先核实，具体策略的内容、版本、清空语义由所属服务校验。有本机保存记录不能推出外部服务可用。以下初值针对空目录、空浏览器、未提供环境配置。保留旧存储时从读回值开始。

| 入口与对象 | 依据、时点、触发或阻止 | 冲突优先级与调用次数 | 结果、提示与恢复 | 代码与回归 |
| --- | --- | --- | --- | --- |
| 总提示、分项、配置概览 | 按当前会话与分项区分尚在读取、仅本浏览器、仅本次运行、读取失败、需修复、待核实、已保存未应用和已就绪 | 影响安全的未知结果优先于冲突和可重试提示。只影响当前分项和汇总。切换干净编辑器、取消或读回为 0 次保存 | 旧导航确认不能关闭后开的编辑器。保存占用同步生效，双击只发 1 次。丢弃后旧按钮和旧读取都失效 | [导航](../web/src/app.jsx) · [分项](../internal/console/frontend_configuration_status_test.go#L7) · [历史导航](../internal/console/frontend_browser_settings_clear_test.go#L111) · [旧回调](../internal/console/frontend_settings_editor_generation_test.go#L8) · [双击](../internal/console/frontend_settings_admission_test.go#L36) |
| 接码、邮件、代理和 Sub2API 受保护保存 | 根据 `/api/integration-settings/{scope}` 私有快照的修订号完整保存。加载失败不能用空默认值覆盖。未知扩展字段按所属编辑器保留 | 同为 409，`SETTINGS_BUSY` 明确拒绝后保留草稿供手动重试，`SETTINGS_CONFLICT` 必须先取新版本并选择。若伴随不确定、超时、成功与错误并存，优先核实。无自动写重试 | 用原提交版本、预期下一版及规范化内容核实，匹配才允许确认。读回不符或修订倒退不能报成功。确认 A 不覆盖保存中改出的 B 或后来再次改成的 A | [编辑](../web/src/hooks/protectedIntegrationSettings.js) · [提交](../internal/settings/repository.go) · [竞争](../internal/settings/repository_test.go#L49) · [矛盾](../internal/console/frontend_settings_authority_test.go#L5) · [回转](../internal/console/frontend_settings_reconciliation_test.go#L183) · [落盘](../internal/settings/repository_test.go#L126) |
| 旧浏览器副本与外观、数据 | 默认浅色，账号筛选全部。受保护模式先读服务端，无记录时可显示旧副本。显式保存或选择使用服务端版本后，核实成功且相应副本仍等于已检查值才可清理 | 初次 GET、写失败、待核实、另一页改过副本、会话切换，均不得删除该副本。清除浏览器偏好需在确认后复查当前会话、页面、批量操作与写入占用。只读选项请求不阻止清理 | 清理偏好不删服务端账号、后台策略和受保护来源。浏览器存储失败保留已确认的服务端结论，另提示本地处理 | [范围](../web/src/app.jsx) · [新副本](../internal/console/frontend_protected_settings_test.go#L44) · [清理失败](../internal/console/frontend_protected_settings_test.go#L126) · [范围复查](../internal/console/frontend_browser_settings_clear_test.go#L47) · [服务不变](../internal/console/frontend_browser_settings_clear_test.go#L5) |
| 接码平台 | 首选 `luban`，各提供方保留各自字段。自定义条目需通过校验。有默认值的字段可回退，清空必填密钥不能保存。服务轮询缺省 10 分钟超时、3 秒间隔 | 读取选项和价格检查来源。保存只提交当前配置。显式零超时与缺省不同，零间隔有 1 毫秒下界。回收遇到获取和收尾占用须等释放 | 保存不会重放历史操作。已有短信工作计入维护排空。原订单按执行代次核实，收尾不能改写后续任务。恢复不会重放旧动作 | [页面](../web/src/hooks/smsSettings.js) · [来源](../internal/console/frontend_settings_edits_test.go#L107) · [零值](../internal/console/sms_zero_settings_test.go#L18) · [在途](../internal/console/sms_trash_test.go#L168) · [收尾回执](../internal/console/sms_finalization_identity_test.go#L45) · [同编号](../internal/console/sms_finalization_identity_test.go#L117) · [未知不重发](../internal/console/sms_action_restart_test.go#L23) · [恢复](../internal/console/sms_trash_test.go#L92) |
| 邮件 API | 默认 GET 取逐账号地址，POST 要求有效地址。空请求头对象可覆盖旧头。保护模式使用服务端版本，旧模式用浏览器记录。手动更改和清空需按当前模式确认 | 私有保存一次，不能附带旧应用写。兼容应用校验所选版本与内容，先释放占用再回响应。批量导入指定格式仅用于本批 | 在途出现新草稿时保留。冲突可选服务端版本。失败不能关闭重编辑面板或清除新副本 | [保存](../internal/console/frontend_protected_settings_test.go#L140) · [兼容](../internal/console/settings_apply_binding_test.go#L105) · [迟到](../internal/console/frontend_settings_reconciliation_test.go#L232) · [导入](../internal/console/frontend_expiration_interaction_test.go#L273) |
| Sub2API 地址、密钥、分组、代理与上传参数 | 初始地址和密钥空，组为空，时区 `America/Los_Angeles`。显式含 `baseUrl` 的连接在 PUT 前复用上传设置解析器，保留数字精度。空或不合法的显式地址不能覆盖旧配置。兼容仅含旧键的无地址记录 | 完整连接地址携带用户信息、查询或非空片段，分组非精确整数、错误类型或越界参数均 0 次落盘。选项读取失败不丢原选择。草稿换址先隐藏旧密钥，未重填时读取选项和保存均为 0 次。回到原规范地址仍可使用，明确保存移除旧别名。旧模式在结果未知后重读发现换址时会清空密钥 | 保存前失败按原版本修正。连接换代、修复或迁移需复核上一来源。在途任务保留原快照或拒绝继续，不能悄悄换目标 | [PUT](../internal/console/integration_settings.go) · [后端 11 类反例](../internal/console/integration_settings_test.go#L122) · [地址](../internal/console/frontend_connection_equivalence_test.go#L98) · [分组](../internal/console/frontend_sub2api_group_picker_test.go#L72) · [两模式换址](../internal/console/frontend_sub2api_key_binding_test.go#L8) · [首次填写](../internal/console/frontend_sub2api_key_binding_test.go#L63) · [同机变更](../internal/console/sub2_connection_authority_test.go#L55) |
| Sub2API 保存、确认与仅应用 | 存储返回 `applied=true` 且对应已核实保存版时，0 次额外应用。保存成功但应用受阻，只能对核实过的版本补应用。相同草稿不重复 PUT | `verificationRequired` 表示先核实本次提交。`repairRequired` 提示当前代次不能直接采用。仅普通 GET 的 `verified=false` 不能推断未决。服务端应用锁内只读已保存版 | 忙时保留待应用。应用结果不明先重读，不能借更新版补旧动作。重启按存储重新判断，不能靠旧成功提示重建已确认状态 | [表单](../web/src/hooks/sub2apiSettings.js) · [读回](../internal/console/sub2_settings_publication_test.go#L41) · [不重复写](../internal/console/frontend_settings_reconciliation_test.go#L108) · [只应用](../internal/console/frontend_settings_reconciliation_test.go#L247) · [版本锁](../internal/console/settings_apply_binding_test.go#L36) · [版本回退](../internal/settings/sub2_admission_test.go#L148) |
| CPA 连接及参数 | 初始未连接，优先级 0、权重 1。合法权重含 0。相同规范地址允许密钥留空沿用，首次或换址需新密钥。仅空白地址可清空，`/` 或 `///` 不能当成空白。标准管理路径与协议大小写按后端归一 | 存储 1 次，保留统一监控策略。清空时优先级和权重复位并关闭兼容监控。确认版本正好加一、地址、优先级、权重和连接标志。公开 GET 只能表明有无密钥，不能证明保存的密钥内容。错误引用不静默复用或删除 | 结果未知清除输入框的密钥，先读取再决定。明确拒绝保留草稿。内存模式仅本次进程有效。重启、连接异常、公开状态互相矛盾分别显示 | [编辑](../web/src/hooks/cpaSettings.js) · [清空](../internal/console/frontend_connection_equivalence_test.go#L168) · [公开状态](../internal/console/frontend_settings_reconciliation_test.go#L301) · [修复](../internal/console/cpa_connection_destination_test.go#L28) · [重启](../internal/console/plaintext_settings_test.go#L26) · [在途](../internal/console/cpa_test.go#L244) |
| 独立账号查询 | 初值禁用，自动选项开，间隔 15 分钟，排除为空，额外额度采集关。定时须启用且打开自动，手动按对象授权判断。号池总开关不替代查询策略 | 轮询和策略保存有各自顺序。旧轮询不能回滚新提交。当前权威读取较旧要暂停依赖该版本的新写入，保留手动合法功能 | 明确修复后才可覆盖异常设置。策略更新不会把缺省值或旧显示值当成已保存整单 | [查询](../web/src/hooks/accountInsights.js) · [缺省](../internal/console/account_insights_test.go#L114) · [先后](../internal/console/frontend_settings_authority_test.go#L214) · [边界](../internal/console/frontend_settings_authority_test.go#L25) · [整单](../internal/console/frontend_settings_authority_test.go#L84) |
| 推理探针、模型与上传前检查 | 启用和上传前检查初始均关，模型空，推理强度 high，最低 1，超时 90 秒、冷却 60 秒、有效期 900 秒。默认阻止降级和失败。手动单次可覆盖已确认参数，不改策略 | 自动检查须两个开关都开。手动探针仍需当前授权和可信配置。检查关时也要保留上传资格与占用。拦阻整批时远端写入 0 次 | 读取和保存版本不得落后于已见配置。临时探针不能冒充默认策略已通过。取消和执行器退出分开判断 | [策略](../internal/accountquality/types.go) · [手动](../internal/accountquality/manual_policy_test.go#L16) · [开关关](../internal/application/account_quality_test.go#L93) · [拦截](../internal/console/frontend_account_quality_upload_test.go#L5) · [旧读](../internal/console/frontend_settings_authority_test.go#L103) |
| 回收站保留、网络代理 | 保留期独立于维护及号池，见上表。账号代理默认空，支持 HTTP、HTTPS、SOCKS5、SOCKS5H。服务端或旧浏览器选用各自保存路径 | 浏览器确认持久化后才显示应用。新任务以服务端受理时读到的保存文件为准，替换后同步未确认时它可能已是新版。旧按钮、读取失败和冲突不把草稿写进运行态。显式清空不能删在途任务已取的配置 | 冲突先读版本再选择。保存中后续编辑保留。回收站以已保存、读回可信的策略决定自动动作 | [代理](../web/src/hooks/proxySettings.js) · [确认](../internal/console/frontend_app_test.go#L185) · [旧模式](../internal/console/frontend_settings_editor_generation_test.go#L231) · [冲突](../internal/console/frontend_configuration_status_test.go#L82) · [回收站](../internal/recyclebin/policy_confirmation_test.go#L15) |
| 维护、准入、排空与恢复 | 初始关、修订 0。维护后拒绝新工作和会触达上游的模型目录。保留本地目录查询、经核实的单项下载、输入、取消、退出和必要收尾 | 先暂停准入，再同时核实已受理请求、任务排队、运行、账号变更、查询占用、独立查询、探针、短信、回收、库存和巡检活动，最后取得排他占用。CLI 忙继续等，无法取得占用状态单独提示 | `drainUnavailable=true` 只表示无法核实排空，保留已确认维护版本并允许退出。占用解除后重读。可停止任务为零不能推定已排空，活动全部为零仍须服务端确认 `drained`，确认后也需正常停服再备份 | [入口](../internal/console/maintenance.go) · [输入](../internal/console/maintenance_test.go#L37) · [路径](../internal/console/maintenance_test.go#L14) · [采样](../internal/console/maintenance_test.go#L104) · [故障恢复](../internal/console/maintenance_receipt_test.go#L17) · [2048 组合](../internal/console/frontend_maintenance_test.go#L54) |

## 边界、反例与取舍

### 怎样区分触发、执行和确认

[数量与额度的独立预期](../internal/replenish/demand_matrix_test.go#L12)覆盖 2 个目标 × 6 种证据 × 5 组额度值 × 3 个数量目标 × 4 种开关，共 720 组。构造两项合格记录后，分别改变数量目标 1、2、3，额度 0、1999、2000、2001 基点及阈值 0 或 20%。预期直接写为两个独立条件的逻辑或。这里只判断普通需求是否成立。实际派发取决于每次复核及剩余容量。

| 数量条件 | 额度条件 | 普通需求 | 边界与禁止动作 |
| --- | --- | --- | --- |
| 真 | 真 | 成立 | 数量和额度均可记作原因，不能开两轮或拿两份容量 |
| 真 | 关、等值、高于或未知 | 成立 | 额度窗口缺失或刚过期不抹去独立的数量证据 |
| 关、等值或高于 | 真 | 成立 | 仍需单轮和物理上限允许。总容量已满时 0 次上传 |
| 关、等值、高于或未知 | 关、等值、高于或未知 | 不成立 | 不能把未知额度当 0。只有独立成立的提前条件可以另行触发 |
| 身份资格或基础清单不完整、已过期 | 依赖同一批不完整记录 | 不成立 | 这种输入下两项同时失去依据，不能强行只改变一项。补全后按新观察重算 |

一次触发不会直接产生上传。先核对本轮和来源，再扣除已占名额，复核冷却、资格与最后有效时刻。发送前证据失效，确认没有发送才释放意图。明确拒绝仍占本轮已尝试名额，接受但结果不明时不能递补。同编号但归属不同、已列出或未列出，见[物理与交付可见性](../internal/replenish/round_visibility_test.go#L14)和[已保存名额](../internal/replenish/mixed_source_integration_test.go#L582)。[复核时刻](../internal/replenish/delivery_deadline_test.go#L167)只检验数量和额度证据的有效性。

以下用实际请求数区分被允许和已经发生。

* [来源排序和回退](../internal/replenish/mixed_source_integration_test.go#L470)按同轮余量逐次派发。[额度与提前同时命中](../internal/replenish/quota_and_advance_test.go#L50)在两种顺序下均实发 1 次、确认 1 次、提前额度消耗 0。[同轮冷却对照](../internal/replenish/round_sources_test.go#L85)从首次到续办共写 2 次，中间插入较新的独立冷却后共写 1 次。
* [每次发送前复查](../internal/replenish/pre_upload_review_test.go#L111)的可控时钟在第 20、40 秒分别放行一次。预览 1 读 0 写。[最后一次观察否决](../internal/replenish/pre_upload_review_test.go#L168)为 3 读 0 写。[管理请求 401](../internal/console/account_pool_repair_pipeline_test.go#L402)整轮停止，[未决交付重启](../internal/console/account_pool_repair_pipeline_test.go#L631)不重复派发。
* [旧页面发请求](../internal/console/frontend_pool_submission_test.go#L365)与[服务端已拒绝旧轮次](../internal/console/pool_check_snapshot_test.go#L44)是两层证据。后者在原实现已有 HTTP 409、额外上游调用 0 次的保护。修复后过期页面也不会发起该请求。

| 交错操作 | 先后、同时与解除 | 失败前后对照和复现 |
| --- | --- | --- |
| 定时、手动、保存 | 定时先完成使旧轮次失效。手动先占用则保存不得抢占。并发启动只准一个所有者，退出后重新读取再启动 | [浏览另一草稿](../internal/console/frontend_pool_submission_test.go#L158) · [并发与再启动](../internal/console/pool_pipeline_lifecycle_test.go#L21) · [保留晚编辑](../internal/console/frontend_pool_submission_test.go#L233) |
| 同一账号查询与上传前检查 | 先排队后换授权、先换账号后送原请求均不会把旧检查移到新人。版本相同的请求只做一次检查。真实退出后新请求才可推进 | 修前换人和授权变化两条路径各多执行 1 次，修后均 0 次。[受理与取得占用](../internal/application/account_quality_manual_revision_test.go#L17) · [接管](../internal/accountquality/provider_test.go#L339) |
| 确认、换人、收尾与停止 | 单条和批量从同一视图取得操作版本。预检通过后换人，锁内拒绝。取消只跟进原操作，排队刚交接执行器仍可停止。全部停止只作用于原集合，同数替换也要重读 | 修前 9 条单批路径返回 200 并改动本地队列，修后 409 且磁盘字节相同。未启动业务执行器。[入队前](../internal/jobs/selected_action_test.go#L23) · [浏览器换人](../internal/console/frontend_account_polling_browser_test.go#L28) · [同数换队列](../internal/console/account_action_version_test.go#L117) |
| 账号与纯凭证混选、回收与重导 | 仅编辑到期不撤勾。换人使旧确认失效。移入仍保留归属。清理后同编号重导，原日志请求不能拼入新人数据 | [跨页换人](../internal/console/frontend_account_directory_confirmation_test.go#L11) · [本地归属](../internal/jobs/account_absence_test.go#L358) · [迟到读取](../internal/console/account_log_identity_test.go#L63) |
| 移入、恢复和清理 | 占用未释放时不能提前归档。并发重复只发布一次。恢复后旧组失效。已开始清理时恢复无权撤销。早期未决组和后续组各自保留证据 | [等待退出](../internal/jobs/trash_safety_test.go#L583) · [同时操作](../internal/jobs/trash_safety_test.go#L377) · [持久性故障](../internal/jobs/trash_safety_test.go#L494) |
| 日志同名、交换、补查和重启 | 新旧摘要相同，或只替换日志子目录，仍须检查原归属。旧无标记档案在首次清理时绑定子目录。明确拒绝回滚新标记，未知保留。补查同邮箱历史沿用已证明的创建时刻 | 修前四种移入或替换时序能误报 1 组且删除另一组日志。修后初检拒绝，事后替换时保留目录。还原原目录后恢复或续清。[跨暂停](../internal/jobs/log_archive_owner_test.go#L495) · [跨重启](../internal/jobs/log_archive_owner_test.go#L343) · [补查](../internal/jobs/log_archive_owner_test.go#L441) |
| 分项配置占用、冲突、矛盾和迟到 | 明确忙可稍后重试。版本冲突先重新读取再选择。结果未知、矛盾或缺证据优先核实，确认按原修订和内容。允许保存时编辑的分项中，A→B→A 仍属于后续编辑。号池策略保存期间则锁定编辑 | [确认范围](../internal/console/frontend_settings_reconciliation_test.go#L5) · [未知优先](../internal/console/frontend_settings_reconciliation_test.go#L45) · [规范化编辑](../internal/console/frontend_settings_reconciliation_test.go#L183) · [已应用不再写](../internal/console/frontend_settings_reconciliation_test.go#L108) |
| 修改地址再读取或保存 | 受保护模式与兼容模式分别验证。原密钥不能随新地址发出，返回原规范地址或明确重填后才继续。直接 API 调用仍由调用者明确提供整份连接 | 旧页面 2 模式 × 2 入口均误派发，修后 0 请求。只应用已核实版本仍可继续。[地址与密钥](../internal/console/frontend_sub2api_key_binding_test.go#L8) · [只应用](../internal/console/frontend_sub2api_key_binding_test.go#L96) |

### 本地交付防重

本次追加修正适用于两个目标。用户删除有问题的账号后，自动补充应寻找其他合格候选。判断有没有上传过，只查同一目标实例的本地交付记录。云端清单负责当前缺口和写入冲突，不参与确认或撤销过去的成功。原来的删除后放行规则已移除。

| 入口和交错顺序 | 之前的偏差 | 现在的依据和预期 | 复现 |
| --- | --- | --- | --- |
| 手动单条、批量、登录后同步 → 重新启动 → 空清单 | 标记在发送前生成，成功与未发送难以区分。A 仍可再次上传 | 在已有转移占用内先记未决。每条按本次回执结算。已保存或结果未知的 A 不自动重发，明确拒绝只撤销本次占用。其他实例独立判断 | [Sub2API 逐项及部分完成](../internal/replenish/manual_sub2_duplicate_test.go) · [本地持久性与取消](../internal/inventory/project_delivery_test.go) |
| 手动或自动上传 A → 人工或巡检删除 A → 仍有缺口 | 删除回执或 CPA 原文件缺失可把 A 放回来 | 本地成功保持有效。匹配 A 的额外发送为 0。CPA 核对已上传历史的远端文件读取为 0。可以补独立的 B | [同一实例](../internal/replenish/account_duplicate_test.go#L38) · [两类删除](../internal/replenish/account_duplicate_test.go#L150) · [CPA 文件删除](../internal/replenish/manual_cpa_duplicate_test.go#L17) |
| 账号和纯凭证交换来源，或改用另一邮箱 | 账号历史可以被凭证队列绕开，改前两个目标各发生一次额外发送 | 共用本地交付索引。能在筛选时确认的对象不再登录，其余在取得授权后按成员和工作区复核。已确认对象的新增发送为 0 | [两个方向](../internal/replenish/account_duplicate_test.go#L384) · [空订阅日期和旧凭证](../internal/inventory/legacy_upload_guard_test.go) |
| 手动 CPA 在自动发送前完成 | 最后一次观察到取得成员占用之间仍可多发 1 次 | Sub2API 共用目标占用。CPA 在持有成员占用时复核本地证据，明确未发送并结束占用。手动上传 1 次，自动上传 0 次 | [交错提交](../internal/replenish/manual_cpa_duplicate_test.go#L116) |

追加验证使用合成材料、临时目录和回环服务。按包和顶层测试名去重，竞态检查 82 项通过、0 项失败、0 项跳过，其中补号 24 项、库存 14 项、应用层 10 项、控制台 34 项。四包静态检查和隔离目录生产编译通过。规则调整前启动的整库测试、竞态与验证脚本已停止，未计作本版整库通过。新版未部署。

旧版仅有预建标记或全局令牌指纹时，不能还原特定实例曾经确认的交付。缺少可靠成员身份时不能仅凭邮箱合并本地记录。遇到结果未知应保留原始回执，明确核对后再进行人工处理。回退到不识别 `delivery` 的程序前应先暂停自动补充，保留全部原始数据。

```sh
go test -p=1 -count=1 -race ./internal/replenish -run '^Test(ManualSub2UploadGuardsReplenishment|ManualCPAUploadStaysExcludedAfterFileDeletion|AccountReplenishment|LocalUpload)'
go test -p=1 -count=1 -race ./internal/inventory -run '^Test(ProjectUpload|LegacyUpload|AutomaticUpload)'
```

### 自动补号的连续反例

可从[定时轮次测试](../internal/console/pool_account_scheduled_test.go#L19)直接复现。临时 v3 配置的目标数为 3，每轮上限为 1，清单始终为空来模拟写后可见性延迟。切换到下一次到期时刻才算新的轮次。真实协调器、任务管理器、落盘、探针策略和补号服务参与，登录结果和外部 HTTP 使用合成输入。每轮都同时核对父记录、准备子任务、补充阶段和实际创建次数。

| 轮次 | 决定事实 | 新登录任务 | 探针调用 | 实际上传 | 已确认 | 应看到的结果 |
| --- | --- | --- | --- | --- | --- | --- |
| 1 | A 新授权已保存，探针返回 401，阻止策略开启 | 1 | 1 | 0 | 0 | A 未上传。授权保存与上传回执分开 |
| 2 | B 此前未尝试，独立检查通过 | 1 | 1 | 1 | 1 | 只确认 B。A 仍可在后续轮次再判断 |
| 3 | B 暂未列出，已有该实例确认记录。A 开始另一项登录，得到新授权 | 1 | 1 | 1 | 1 | 只确认 A。沿用先前被拦的授权会使测试失败 |
| 4 | 清单仍未列出 A、B，仍存在缺口 | 0 | 0 | 0 | 0 | 两人均由历史回执排除。若有其他合格成员，按当时的实际名额判断 |

另外分别改变一个前提，区分原本正确的限制和本次修复。

- [同一轮只有账号](../internal/replenish/account_duplicate_test.go#L277)在两个目标上均实测探针阻止后已发送 0、已确认 0、未决 0。只增加一个独立合格凭证时，实发 1、确认 1，原账号仍未发送，原号读回不变。旧服务在稳定策略下已有此计数规则。旧界面可能只显示库存不足或读回完成，也可能把矛盾的成功汇总当作有效结果。
- [在探针执行期间修改策略](../internal/console/pool_account_quality_guard_test.go#L20)原先可能按旧策略拒绝 A 后，改用放宽后的策略发送另一来源。修复后探针 1 次、上传 0 次，要求按新策略重新判断。保持策略不变时，两次候选检查只允许通过的那一项上传。把变更挪到意图提交期间，原先两种来源各误发 1 次，修复后都为 0，未额外探测。仅设置不可读取的对照验证原意图可释放，恢复后新操作可以继续。
- [两次登录之间更换文件](../internal/console/pool_account_freshness_test.go#L47)先有旧 A 文件，第二次任务声明已保存。分别保持旧文件、在写入 B 后通知前改成 C、保存后再换回 A。此前只核对任务和新授权编号能取得错误文件的租约。现在三个对照均拒绝，只有本次写方已确认的 B 通过。该故障注入证明了校验缺口，不能推定现场一定发生了替换或跳过登录。
- [旧操作号的首屏和重查](../internal/console/frontend_monitor_probe_followup_test.go#L78)分别加入等待、汇总矛盾、持久性待确认、末项未决和无新字段的旧记录。原按钮重复调用、重新渲染后的旧回调都不能再发第二个 POST。只读核对后，新按钮按当前状态恢复。先有一项已确认、末项待核实的结果保留 1，末项原绑定只读确认后才变为 2。

设计上保留一个负责创建的父轮次。把防重只放在调度器会漏掉手动执行补充和在途续办。只看邮箱会误认别名，也不能解决旧导出。候选层先应用已知的否决条件，准备后按实际成员复查，适配器执行最后一次清单核对。确认和拒绝使用原有回执，不建立新的定时器、后台服务或跨轮常驻缓存。每次新观察顺序读取同一实例的交付记录，按需建立临时索引，历史越长本地核对成本越高。保留原私有文件与回执、恢复到能识别它们的版本即可复核，不能通过删除日志或自动重放来消除未知状态。

### 责任划分和回退影响

| 选择 | 解决的冲突与收益 | 成本、替代方案与退回条件 |
| --- | --- | --- |
| 由现有协调器推进父轮，库存服务提交补充和交付回执 | 避免两个来源各自补足完整缺口。等待和接管保留原操作号，结果确认后才重算。历史视图不能反向决定调度 | 需要保存基线及同轮回执。分开调度要额外解决共享额度和失败续办，更难复原。回退前需结清未决、核对归档及保存原策略 |
| Jobs 提供稳定记录与操作版本，业务服务保留各自授权版，执行器持有租约 | 操作与显示编辑分离。单人查找只读取该账号，避免跨请求缓存失效。页面完整行和跨页索引共享同次投影 | 新字段增加少量传输。保留已有授权修订格式与旧客户端，不强制迁移缓存。只按邮箱或只按授权版本均无法区分重导。旧客户端缺少前提时不能证明点击对象 |
| 回收服务判断保留与调度，Jobs 发布整组状态并逐组清理，日志目录保存独立证明 | 操作前、排队后、钩子后与重启可复核同一资料。新增字段只用于本地恢复。归属未证实即保留数据 | 首次归档需一次独占私有文件创建和同步。若只把文件标记放在父目录，重启后无法识别被换过的子目录。旧程序可能忽略新证据，退回时需保留整份目录、标记和根元数据 |
| 配置持久性、运行时应用、外部状态与草稿分别判断 | 共用失败分类和修订校验，保留 CPA 公开读回、Sub2API 私有设置和各策略的不同能力。维护以完整活动及执行占用为准 | 需要更细的提示和读回。统一用 HTTP 409 或一次 GET 无法决定是否可重试。退回前保存对应配置版本、密钥存储和浏览器副本，避免旧界面重复写入 |

### 新增的重叠与缺失反例

* [上传意图之后换连接](../internal/replenish/delivery_commit_boundary_test.go#L123)是原本正确、交叉检查时缺少的对照。等本地能够回读意图才切换到第二个模拟目标。同时提交的同号请求被拒绝。旧目标 2 读 0 写，新目标 0 读 0 写。原意图按 `not_sent` 结案，条目解除占用。重启后原号只读，不能借原号改目标。新操作重新观察，向新目标 3 读 1 写，保留原回执。
* [阻塞收尾时两次停止](../internal/console/cancellation_scope_test.go#L19)原先两次均返回 200，第三次又落盘。接码订单只释放 1 次。现在同一带版本范围只返回一次 200，另一次与重放都是 409。原执行器仍计入活动数，可停止数从 1 降至 0。再有一条排队任务时只停止新任务，返回准确编号。无版本重放返回 0，已确认的状态不再写盘。有未确认的持久化错误时仍允许显式补存。上面两项与排队转执行、待重启、持久化故障、旧接口等合计 13 项定向竞态测试，各重复 5 次通过。
* 旧日志目录在暂停窗口被换入，取消恰好触发溢出归档。修复前，外来目录中的文件从 1 增至 203，移入仍被确认。修复后，取消、保留摘要和工作线程共用暂停前的目录身份，发现替换就停止，本轮向外来目录写入 0 个文件。另一组仍可操作。旧绑定创建时间为零时，恢复候选保留经核实的原时间。已移入的整份日志目录缺失时，旧接口会把摘要当成完整历史，现显示警告，找回原目录后再读解除。
* 原删除适配器仅排除了已知负面状态。两种成功数据格式下叠加 8 个待定或空的外层状态，修前均误判为成功。修后[41 组删除回执](../internal/inventoryremote/sub2_cleanup_test.go#L248)各发一次受限的本地模拟请求，12 组明确成功、29 组待核实。内层原账号错误状态与外层管理状态独立。[重启后按原操作读取](../internal/replenish/remote_delete_test.go#L158)不重发删除。
* 等待页原先仅按编号、操作时间和提示阶段保留输入。在同号、同阶段、同操作时间的合成换人条件下，两种输入都返回了 200，且上一记录的草稿会出现在新行。增加记录前置条件后，两条路由均拒绝，已开始的输入准备也会在提交时复核。只读私有内容遇到错版或迟到即隐藏，正常更新保留草稿。试验只使用合成占位内容。
* 前一页面的停止请求遇上同一执行器正在为后续新启动收尾时，单条与全部停止原来都返回 200，撤销了新意图。现在在 API 判断与锁内各核对一次，A→B→A 的三次资料修改会使前一确认依次失效。重复进入同一等待阶段时，旧换号原来返回 200 并释放了新订单一次。保留独立提示代次后，旧换号、重发、输入和取号均拒绝，不能释放、暂停或替换新订单。单条与全局停止分别在修改前、修改后及同时到达时测试，锁内最多一个顺序成立。
* 保持原订单的完成或释放请求在途，启动第二次合成任务再放行。原先成功会把旧号码和“已完成”写入新任务，释放结果未知则把上一轮的错误写入新任务。现在每种情况都只发原请求一次，接收回执时按原记录和执行代次复核，新任务公开字段与落盘字节不变。独立的私有订单快照也不能从同编号新对象借用已核实状态。
* 全局停止确认一条隐藏的排队任务时，原页面把三条独立勾选都清掉。相同队列和非代表任务两种顺序均重现。现在只呈现已提交请求数，保留勾选。按具体编号上传或提交的批次仍按已确认的逐项回执处理。[浏览器验证](../internal/console/frontend_account_commands_browser_test.go#L26)检查四个宽度下的停止、选中项和写入次数。
* [执行器上下文测试](../internal/jobs/context_lifecycle_test.go#L10)曾在 150 次竞态重复中有 5 次提前提交下一任务。终态和上下文结束均早于执行占用释放。依赖接续执行或排空的测试现在在同一把锁下核对结果和占用，原调用不重试。修复后同口径 150 次通过。相邻的迟到事件测试在 120 轮中复现 1 次，补齐相同释放前提后与维护、接续及旧操作校验共四项各重复 120 轮通过。[阻塞收尾的对照](../internal/jobs/automatic_child_lifecycle_test.go#L45)仍在占用期间主动发起操作并要求被拒绝。生产环境的占用边界保持不变。

### 定向复现

在仓库根运行。测试自行创建临时数据，远端请求只到本地模拟端点。耗时较长的全库与历史容量检查另列。旧行为的证据来自每项修复前对同一个合成场景的运行。引入新字段或新辅助方法的测试依赖本次契约，不能将全部新测试原样放到旧提交后把编译失败当作业务反例。

```sh
go test -p=1 -race -count=1 ./internal/console -run '^Test(PoolAccountScheduledProbeBlockAndDelayedVisibility|PoolAccountSourceBindsNewOutputToLogin|PoolAccountSourceQualityChangeDuringProbeStopsFallback|FrontendMonitorProbe)'
go test -p=1 -race -count=1 ./internal/replenish -run '^Test(AccountReplenishment|QualityRevisionChangesDuringUploadIntent|QualityUnavailableDuringUploadIntent|CredentialExpiresExactlyAtIntentCommit)'
go test -count=1 ./internal/replenish -run '^Test(IndependentCountAndQuotaDemand|DemandQuotaAlternatingEvidence|DeliveryDeadlineAfterPreflight|RoundPhysicalAndDeliveryVisibility)$'
go test -race -count=1 ./internal/accountquality ./internal/accountinsight -run '^Test(AccountUploadCannotRetargetQueuedProbe|InsightOwnerChangeDoesNotReuseEqualGrantRevision)$'
go test -race -count=1 ./internal/jobs ./internal/recyclebin -run '^Test(LogArchiveOwnershipSurvivesMoveAndRestart|MoveRetainsUnmarkedArchiveAcrossPause|DiscoveredArchiveRetainsOriginAcrossPurgeRetry|LegacyArchiveBindingAtPurgeCommit|TrashPurgePreservesUnreadableDiscoveryEvidence|RetentionRepairCannotReplaceUnreadablePolicy)$'
go test -count=1 ./internal/console -run '^Test(FrontendPoolSubmissionAcrossTimerAndHiddenDraft|LogPageDiscardsReadAfterOwnerChanged|PrivateSelectionTracksResultChangesButNotExpiry|FrontendSub2ApiKeyFollowsOnlyItsDestination|FrontendProtectedSettingsNormalizedEditRoundTrip|MaintenanceDrainDistinguishesBusyFromUnavailableLease)$'
```



## 复验范围与复现条件

主机为 macOS arm64，Go 1.27.4。测试使用单独的 HOME、临时目录、合成记录、内存凭据存储和本地 HTTP / TLS 夹具。Go 模块使用本机缓存，`GOPROXY=off`。命令在仓库根目录执行。`verify.sh` 以包并行度 2、`GOMAXPROCS=2` 运行。最后的 `make test` 与 `make race` 分别以包并行度 1、`GOMAXPROCS=2` 运行。重型容量测试分别单核。不同构建和产物检查顺序执行。浏览器使用隔离用户目录。脚本中的临时 HOME 不应替换正在运行的实例配置。

### 从定向回归扩展到整库

```sh
# 在隔离的测试环境中使用本机已有的 Go 模块缓存
export GOPROXY=off GOMAXPROCS=2
export GOFLAGS='-p=2 -timeout=140m'
make frontend
go run ./cmd/build-web -check
diff -qr web/dist cmd/tosub2/web/dist
GOFLAGS='-p=1 -count=1 -timeout=140m' make test
GOFLAGS='-p=1 -count=1 -timeout=140m' make race
make vet
./scripts/verify.sh
```

浏览器按 CI 的 5 项入口和其余页面分开执行。重置页只测试隔离夹具产生的公开页面及剪贴板，未对本机实例执行重置。使用 macOS 的短临时路径，避免测试浏览器的本机套接字路径过长。

```sh
browser='/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'
export TMPDIR="$(mktemp -d /tmp/tos2.XXXXXX)"
export GOMAXPROCS=3 GOFLAGS='-p=1 -timeout=75m'
go test -count=1 ./internal/console \
  -run '^TestFrontend(Inventory(Protocol|Removal)?|ManualUpload|ProtectedSettings)InBrowser$' -upload-browser "$browser"
go test -count=1 ./internal/console -run '^TestFrontend.*InBrowser$' \
  -skip '^TestFrontend(Inventory(Protocol|Removal)?|ManualUpload|ProtectedSettings|ResetClipboard|LocalResetClipboard)InBrowser$' \
  -upload-browser "$browser"
pages=$(mktemp -d "$TMPDIR/pages.XXXXXX")
go test -count=1 ./cmd/tosub2 \
  -run '^TestReset(ConsoleRequestLedger|ConsoleCompletesLocalBindings|StorageCheckpointsAndOfflineContinuation|CancellationAndInterruptedRestore)$' \
  -reset-public-pages="$pages"
go test -count=1 ./internal/console -run '^TestFrontendResetClipboard$' -reset-public-pages="$pages"
go test -count=1 ./internal/console -run '^TestFrontend(Reset|LocalReset)ClipboardInBrowser$' \
  -reset-public-pages="$pages" -reset-browser="$browser"
```

另行启用的计时、容量和协议测试可以分别复现。历史容量测试需要额外临时磁盘空间。规模测试在临时目录中导入合成条目。本地文件导入另用两个合成条目生成私有文件，不依赖真实导出文件。随附的 `repeat-import-check.sh` 仅在生成临时输入时使用测试覆盖文件，导入时用实际包及其原有测试。

```sh
TOSUB2_HISTORY_MATRIX=1 TOSUB2_HISTORY_CAPACITY=1 GOMAXPROCS=1 \
  go test -p=1 -count=1 -timeout=4h ./internal/replenish \
    -run '^TestRunHistory(CapacityMatrix|WorkingSet|OversizePageTransitions|InteriorOrder)$'
TOSUB2_INVENTORY_SCALE=1 GOMAXPROCS=1 \
  go test -p=1 -count=1 -timeout=30m ./internal/inventory -run '^TestInventoryScale$'
TOSUB2_LONG_MONITOR_TEST=1 TOSUB2_SLOW_HTTP_TEST=1 TOSUB2_LONG_TRANSPORT_TEST=1 \
  go test -p=1 -count=1 -timeout=25m ./cmd/tosub2 ./internal/transport \
    -run '^Test(ConsoleDefaultFiveMinuteMonitorAndInflightShutdown|ConsoleLongSub2APIResponseKeepsLegacyTimeout|TransportConfiguredBudgetCanExceedThirtySeconds)$'
go test -count=1 ./internal/protocol -run '^$' -fuzz '^FuzzAccountInsightsParsers$' -fuzztime=5s -parallel=2
```


### Linux 隔离检查

在已有本机 Linux arm64 镜像中替换入口，运行从当前源码编译的测试程序。仅使用临时数据和本地模拟端点。网络关闭，未启动业务实例。仓库命令为 `./scripts/test-container.sh tosub2-go:local`。随附的 `repeat-linux-checks.sh --selected` 复测 95 个跨平台场景和 3 个 Linux 文件系统场景，`--packages` 按包运行这次修改过的全部 13 个 Go 包。测试程序和本次前端源码、受版本管理的依赖及合成协议样本副本只读挂载，运行数据使用内存文件系统。容器内 `CGO_ENABLED=0`、`GOMAXPROCS=1`。另按完整包运行的覆盖检查只用来定位未触达分支，不能证明分支真值组合齐全。


### 判读范围

两个旧复核文档共提取 348 个不同的 `Test…` 名称。`TestFrontend`、`TestReset` 是命令中的过滤前缀。历史的 `TestProductionPendingRefreshCannotBecomeLoginAfterMethodChange` 对应[现行冲突测试](../cmd/tosub2/refresh_identity_review_test.go#L133)。其余逐项核对测试定义和最终结果。以下数字按包和顶层测试名去重，不把两份索引的重复项、子测试、竞态复跑或对照脚本重复相加。旧索引只说明场景来源。



### 失败、校正和未覆盖项

- 追加补号核查期间，先前启动的 `make race` 与新增候选文件交叠，链接到了不同版本，按失败处理。一次 95 项定向整合只有 93 项通过。到期编辑器间接加载整套历史展示，测试环境没有数字格式化器，4 项到期编辑测试复现。把回执判断独立到 [replenishmentReceipt.js](../web/src/lib/replenishmentReceipt.js)，恢复了编辑器边界。另一个新增测试在 Promise 发起刷新前就尝试读取该请求，改为按异步边界逐步核对。相关 28 项竞态复验通过。更新前端期间中止了刚启动的旧版临时验证。上述检查属于早期阶段，末次补号规则调整后的结果以本地交付防重一节为准。

- 首轮整库出现临时路径末尾重复分隔符导致的路径断言失败，规范化隔离目录后通过。原回收站夹具没有文件归属证据，更新为先断言 409 和原资料保留，再补齐所属记录，验证可恢复及可清理。一个中途启动的构建使用了旧 Jobs 包与新的控制台入口，无法链接，按完整工作树重跑。
- 两次整库中间运行分别出现过一次本地模拟请求失败。普通测试 `TestTOTPResetProductionRunner/logout-private-fields` 在一次请求发出前停止，转入人工核对。竞态测试 `TestFourIndependentTOTPResetsUseFreshLoginAndDeduplicateIntents` 第三轮在变更前停止。两次运行均计失败。第一项单独复测 15 次通过。临时 Go overlay 仅在传输层添加错误类型及系统错误号统计，两项再各跑 5 次竞态测试全部通过。未复现原传输故障，不能由此确定其底层原因。未改变网络重试、超时、业务判定或正式日志。
- 浏览器原来可能匹配到隐藏的账号表单。现在等待活动页面的可见入口，保留多主题、多宽度检查。待核实清理夹具曾同时宣称清理成功，已分别测试真实未决和矛盾回执。紧凑请求增加一项版本字段，同步核对字段总数、字段值与新旧操作冲突。上下文终止前后的时序反例见前表。
- 复测期间主机负载短时升高。停止了一次旧工作树的竞态检查和上述两次已有失败的整库检查，后续全库分别将同时测试的包数限制为 1。旧版和中止的检查不计入最终结果。一次 Chrome 扩展组的 `TestFrontendAccountVisibilityInBrowser/1280/light` 收到成功页面回执后浏览器退出码为 2，仍按失败处理。再次独立运行四种宽度和两种主题，八项全部通过。随后整组 26 项复验通过。没有仅凭负载变化认定进程异常的原因。
- 长耗时选项使用临时目录和本地模拟服务，涵盖默认五分钟巡检、65 秒本地响应、超过三十秒的传输预算、100 和 1,000 个合成条目，以及 65,537 条索引记录的不同分布。汇总计时日志时，一次临时脚本因没有匹配到失败行而返回 1。改为核对每个测试和包的终态后，再跑三项并核对前后两份记录，均通过。5 秒解析器模糊测试完成 85,246 次执行。以上均为本次运行中的功能和边界检查，不据此推算吞吐倍率。
- Windows 与 Linux 的 amd64 目标均以 `CGO_ENABLED=0` 编译主程序，并各编译 34 个测试程序。Linux arm64 使用断网临时容器，另跑了文件时间戳、目录枚举和持久化相关测试。Windows amd64、Linux arm64 交叉 `go vet ./...` 和两处独立测试夹具的静态检查均通过。未进行 Windows 原生运行、Linux amd64 运行、Linux 竞态检查，也没有验证平台服务管理和真实系统凭据库。macOS 本机实例、真实钥匙串和安装状态未操作。
- 第一次扩展 Linux 检查时，隔离目录缺少前端源码，控制台构建用例无法找到 `web/src/app.jsx`。增加只读的受版本管理的前端输入副本后，同一用例、定向组与包级运行全部通过。另做覆盖率检查时，镜像没有 shell，改用只负责启动测试并取回覆盖报告的临时 Go 程序。未改变应用或镜像。
- 未接入任何真实账号、真实接码服务、外部 Sub2API / CPA、发布环境或远端 SDK。未运行依赖原生 launchd、独立发布实例、外取 SDK 文件或联网漏洞库的检查。子进程专用辅助入口在普通顶层运行中会跳过，部分由其父测试在隔离进程内调用。所有跳过项单列，不作为独立通过。


## 仍需注意和如何回退

- **旧客户端。** 兼容入口允许省略旧协议没有的版本。能核实从服务端第一次读取到实际提交之间的变化，不能重构更早的旧页面选择。新版前端和 Go 服务应一起使用。部分标头、显式空值或版本矛盾会被拒绝。使用旧页面时请在操作前刷新，尤其是停止全部、重复等待和同号记录替换。
- **旧归档和存储故障。** 首次建立归属证据前，历史无标记目录若已被替换且没有任何可区分信息，无法从现存数据推断原状。遇到缺失、读取失败、归属冲突或不可确认的持久化结果，应保留原目录，恢复可读性后再读原操作。已写入 `purging` 的组只能按原身份继续清理。目录标记、归档状态和未决回执不能手工清掉。
- **远端证据。** 本次核验的是协议与合成响应。两个目标均保留已确认的本地历史，云端删除不会解除自动防重。没有历史且未暴露任何显式身份或项目标记的外部上传无法可靠识别。远端超时、状态矛盾、缺少删除回执和超出精确额度读数保留范围的旧测量，都可能让部分操作停在待核实状态。先查实际服务与原操作号。CPA 公开字段不能证明密钥内容，Sub2API 只有已核实的保存版本才能补应用。
- **源代码回退。** 本次修改包含两个产物目录和新增测试。只在匹配本次修改的工作树检查交付补丁能否反向应用。先备份后续改动，执行 `git apply --reverse --check <补丁文件>`。通过后如确需退回，再反向应用该补丁，并复核两份前端。补丁不含开工前已有的文档编辑。代码回退不会回滚已落盘的数据或远端操作。
- **实际安装的回退。** 本次没有部署。若以后在有业务数据的环境回退，先进入维护，核实排空、原轮恢复、未决交付和清理中的组，再按[本机操作说明](local-macos.md)正常停服并完整保护数据、独立设置、私有存储与隐藏标记。先用隔离副本核验旧版本兼容性。若旧程序不能识别新的清理证据、补号导出绑定、已消费的额度读数或未决操作，应留在能识别这些证据的版本处理完毕。不得把恢复到旧文件当作撤销远端发送或删除的办法。
