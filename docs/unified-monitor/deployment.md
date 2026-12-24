# 本地容器部署记录

当前 4399 桌面版的发布和回退请查看[桌面版报告](evidence/desktop-layout/README.md#本机发布与回退)与[核验记录](evidence/desktop-layout/deployment.json)。本页保留 2026-12-22 双模式统一入口阶段的历史发布记录。其后的纯凭证授权基线见[账号目录部署说明](../account-directory.md#当前部署及降级边界)。v3 首发另有[部署记录](evidence/deployment/pipeline-v3-completion.json)、[测试汇总](evidence/pipeline-v3/testing-summary.json)和[证据索引](evidence/README.md)。

部署对象为 Docker Desktop 的 Compose 项目 `tosub2-go`，入口为 `http://127.0.0.1:4399`。macOS 原生 4401 隔离实例不属于本次发布对象。

## 统一策略版本

2026-12-22 已将整合版本部署至 `tosub2-go-console-1`，健康检查通过。部署前在克隆数据卷上以 `network_mode=none` 演练启动，确认原有 7 个账号、两目标库存接口、统一策略读取和前端资源可用；正式启动后核对可执行文件与前端资源的 SHA-256。

原数据、密钥及 v1 策略完整保留，部署没有提交模式或策略，也没有执行真实上传。维护开关在验证结束后恢复原来的关闭状态。v1 配置只会在用户明确“保存并应用”后迁入统一 v2。

保留的首次升级备份：

- 旧镜像：`tosub2-go:rollback-20261222-unified`。
- 数据卷：`tosub2-go-backup-20261222-unified-data`。
- 密钥卷：`tosub2-go-backup-20261222-unified-key`。
- 已部署的首版统一镜像：`tosub2-go:unified-monitor-20261222`。

Docker Hub 元数据请求超时，因此本次复用本机原运行时镜像，覆盖经过验证的 Linux/arm64 Go 程序及密钥初始化器，保留健康检查程序、非 root 用户和原有运行时限制。离线构建使用 `--pull=false --network=none`，未修改项目的标准 Dockerfile。

## 统一巡检记录入口版本

同日已将删除重复“运行记录”页签的最终版本部署到同一 4399 容器。维护 API 确认任务排空后停服，成套备份并逐字节比对成功；新容器健康后核对镜像、程序与发布资源，最后恢复原来的非维护状态（维护 revision 82 → 83 → 84）。

- 该阶段镜像：`tosub2-go:unified-records-20261222`，当时同时标记为 `tosub2-go:local`。
- 镜像 ID：`sha256:c610fd429d3e053d269b35dc7f389d8777f9c0baa5140cb2470aa47e05c65649`。
- 程序 SHA-256：`a378e3f2362ee6e9b933458cf8aadb7fa18b3403a7d2471e166d3690405d3968`。
- 本次回退镜像：`tosub2-go:rollback-20261222-records`（支持统一 v2 的首版整合程序）。
- 本次数据、密钥备份：`tosub2-go-backup-20261222-records-data`、`tosub2-go-backup-20261222-records-key`。

新程序实际加载 `/assets/index-2608484e91bb.js` 与 `/assets/index-2e16a122eaa1.css`，内容摘要与工作区发布文件一致。升级前后 CPA 1,766 条、Sub2API 10,286 条历史及 7 个账号数量一致；原策略文件、密钥逐字节不变。配置仍为原账号模式、Sub2API、v1，未替用户提交模式或迁移配置。

已在实际 4399 网页验证：凭证管理仅展示库存和手动功能，历史链接进入号池监控的凭证“巡检记录”，选中记录页签并正确转移键盘焦点。[镜像与数据验证证据](evidence/deployment/records-verification.json)。

## 更新和回退要求

后续更新先构建并验证候选版本；通过运行服务的维护 API 暂停新任务，确认 `drained=true` 后停止服务，再成套备份数据和密钥卷。重新创建服务后，核对健康、4399 端口、镜像、二进制及网页资源身份，然后恢复更新前的维护状态。运行中的服务不能通过直接修改维护文件来暂停。

仅回退本轮历史入口调整时，可使用同样支持统一 v2 的首版统一镜像，并保留最新数据和密钥。回退到不支持 v2 的更旧程序则必须遵守[配置兼容与回退要求](README.md#升级与回退)，不得用旧数据卷覆盖升级后产生的库存、回执和未决任务。

刷新已打开的网页后使用新版入口；浏览不会替用户保存模式或策略。
