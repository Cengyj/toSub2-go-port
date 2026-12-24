# 怎样逐项核对功能与性能

[调用链](architecture.md)说明每一步由谁负责、依赖什么证据。[验收记录](evidence/validation/README.md)列出执行结果与失败复查。下表的分类计时均为开工版对第 19 版，除非另行标明。第 47 版的[七步样本](round47/tables/http.md)与第 48 版的[小规模插桩](experiments/small-http/stage48/results/report.md)各自独立。缺轮与仅容量的结果不计算倍率。下表按实际操作定位计时和验证范围，便于区分能直接比较的请求、单项计算和只验证行为的路径。

| 操作 | 可查的实测对照 | 核对重点和未覆盖的部分 |
|---|---|---|
| 导入、解析、识别、冲突和去重 | [解析与逐条提交](round19/tables/write.md)中的 `write.parse`、`write.fresh`、`write.duplicate`、`write.replay`、`write.replay_real`，[控制台操作](round19/tables/lifecycle.md)，[百条试跑](evidence/multi-import/paired-pilot/report.md)和[第 18 版两次未完成的累计导入](evidence/interrupted/README.md) | 文件、数组和批次上限不变。分开核对同号重放、同号不同字节、重开、别名及身份冲突。两次累计试验从空目录开始，每批 1,000 项，分别完成 22 批和 19 批。大规模解析没有假设可以用一笔超限导入完成 |
| 库存首页、末页、筛选、搜索、详情与排序 | [仓库](round19/tables/inventory.md)、[HTTP](round19/tables/http.md)、[分页取舍](architecture.md#从筛选结果取一页) | 覆盖精确、宽泛、跨字段、多条件、空结果，以及页外版本变化。单条详情与带总数的列表有不同的检查范围。即使只返回一页，后者仍须核对整个目录 |
| 暂停、启用、下载、本地移除、再次导入 | [直接持久化](round19/tables/write.md)、[控制台连续操作](round19/tables/lifecycle.md)、[本地回执](evidence/validation/README.md) | 核对版本、逐项结果、历史归属、下载内容和重开。旧服务缺少事件码时仍须拒绝矛盾证据。代码通过测试保护器读写，未计真实系统密钥服务的耗时 |
| 存储、版本、备份与恢复 | [维护与排空](experiments/maintenance-proof/README.md)、[格式互读](evidence/validation/stage47/interchange.txt)、[进程退出](evidence/recovery-46/summary.md)、[巡检容量](experiments/inspection-cap/summary.md) | 新旧读取器分别面对已有文件与超限新格式。按[备份及回退顺序](reliability.md#备份恢复与回退顺序)处理兼容边界。未对生产备份、真实钥匙串迁移或断电恢复计时 |
| CPA、Sub2API 和连接隔离 | [按目标操作](round19/tables/lifecycle.md)、[适配器和观察](round19/tables/observation.md)、[页面交互](round19/tables/browser.md) | 按连接、配置修订、目标和原操作核对。输入只来自内存或回环模拟。外部服务的授权结果、速率和等待未计入 |
| 手动上传确认、进度、回执、未知与重读 | [本地接口](round19/tables/http.md)的 `http.manual` 和 `http.recheck`、[模拟确认及中断](round19/tables/lifecycle.md)、[旧服务拒绝](experiments/legacy-read/README.md)、[浏览器反例](evidence/validation/README.md) | 区分公开确认读取、模拟提交、丢回复和只读核对。停止等待不撤销已受理的写入。同一弹窗内已核实的选择与领取约束后续读回，关闭后只按原会话内容恢复 |
| 计数、额度、提前补充和候选顺序 | [策略与调度](round19/tables/policy.md)、[完整七步请求](round19/tables/http.md)、[差分](evidence/validation/stage47/differential.txt) | 分开比较候选计算、观察、预览和回执。主流程核对完整模拟空观察，保留本地提交，不派发。纯计算节约不能直接外推到实际网络等待 |
| 自动巡检、定时任务、检查点与冷却 | [第 48 版暂停检查](experiments/maintenance-proof/paused/README.md)、[未到期检查](round19/tables/policy.md)的 `policy.idle` 和 `policy.idle100`、[巡检存储](experiments/inspection-cap/summary.md)、[中断与结案](evidence/validation/README.md) | 额外按同一原号检查重启后确认、后验健康和冷却。空闲检查不含到期后的整个巡检任务。真实第三方耗时和长期调度漂移未测 |
| 授权、到期、刷新及账号准入 | [任务查询与恢复](round19/tables/policy.md)、[观察和状态读取](round19/tables/observation.md)、[本地规则](reliability.md) | 区分材料代次、许可、过期时间、本次刷新与最近观察。检查时钟变化及未知状态，未测试真实登录、授权续期或外部账号可用性 |
| 本地删除与远端清理 | [本地写入](round19/tables/write.md)、[连续操作](round19/tables/lifecycle.md)、[逐项归属与恢复](reliability.md)、[旧回执](evidence/validation/README.md) | 本地移除、远端确认与观察分开。模拟测试覆盖陌生记录、证据改变、不完整结果和删除结案。未对真实删除计时，也不能替第三方提供原子比较后删除 |
| 运行历史、明细、操作追踪 | [单目标及合并分页](round19/tables/history.md)、[分段](experiments/history-spans/README.md)、[首次超限](experiments/history-single-spans/README.md)、[跨目标并列](experiments/history-span-pair/README.md)、[历史容量](evidence/validation/stage47/large.txt)、[长历史展开](experiments/long-history/README.md) | 核对父子号、同时间、排序边界、页外损坏、追加和每目标容量。运行日志文件数、单份记录的明细数与浏览器渲染行数各自计量 |
| 并发、重复提交、幂等与释放 | [并发读写](round19/tables/inventory.md)、[第 19 版持续运行](evidence/soak/extended/summary.md)、[第 48 版持续运行](evidence/soak/extended48/summary.md)、[竞争检测、进程锁与大夹具](evidence/validation/README.md) | 核对同号回读、原子替换、跨进程冲突、目录替换后的缓存回收和关闭。每个并发组包含多次读取，按整组报告耗时。文件级核验不提供跨全库事务 |
| 网络中断、部分失败、异常退出和重启 | [控制台中断](round19/tables/lifecycle.md)、[进程退出点](evidence/recovery-46/summary.md)、[重建到可读](experiments/reopen/README.md)、[超时记录](evidence/browser-http/visits.csv) | 同进程重新构造、进程退出和首次访问分别验证。读回失败保留未决，不将重读成功计作首次成功 |
| 页面加载、连续操作与焦点 | [浏览器组件与模拟 API](round19/tables/browser.md)、[第 47 版浏览器与 Go 联测](evidence/browser-http/summary.md)、[控件可用性](experiments/console-layout/README.md)、[跨页选择](experiments/selection/README.md) | 页面条件就绪、第二帧和整轮 HTTP 请求的含义不同。真实页面加模拟接口只测交互，浏览器与 Go 联测保留未进入的步骤。未在全部浏览器与辅助技术上实测 |
| 共享依赖、构建和维护成本 | [工程验证](evidence/validation/README.md)、[源码成本](evidence/source-cost.md)、[资源分解](performance.md) | 任务守卫、文件发布、严格解码、两份前端产物、跨平台编译与容器测试分别检查。编译成功不代表在该系统真实部署通过，代码量和依赖变化也不能证明长期维护工时下降 |

[原始未舍入指标](round19/paired/metrics.csv)和[各进程覆盖](round19/paired/coverage.csv)可按表内的标识查找。[中文分类表](round19/tables/README.md)同时列出各档 P50、P95、P99、吞吐和资源。对只有容量、错误、兼容性或状态断言的场景，不补造延迟分位和提升倍数。
