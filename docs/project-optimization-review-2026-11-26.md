# 当前项目审查与优化提示词依据

审查日期：2026-11-26。基于当前工作区（含未提交修改），HEAD 为 `69eadc8`。本轮产出是项目诊断和可执行提示词，未修改业务代码、未操作真实凭证或真实目标服务。

可直接执行的完整提示词见 [ai-autonomous-optimization-prompt.md](ai-autonomous-optimization-prompt.md)。

## 项目结构和近期演进

项目为 Go 模块化单体，React 页面由 Go esbuild 构建并嵌入可执行程序，动态 JavaScript 使用 Sobek。凭证主链路是：`cmd/tosub2` 装配 → `internal/console` API → `internal/replenish` 编排 → `internal/inventoryremote` 远端适配与 `internal/inventory` 本地材料。原账号管理经 jobs/application/protocol，与库存通过身份、材料使用记录及并发协调关联。

近期主要变化：

- `45f56f9`：账号工作流、恢复及控制台诊断强化。
- `ba919dd`：增加受保护凭证库存与按额度补充。
- `efa1c02`：增加所选库存凭证的手动上传。
- `6f87ec0`、`f0f2ef7`：强化恢复、增加浏览器回归、新版 Sub2API 导入及本地删除。
- `694d0f3`、`bc33cbd` 等：巡检与策略、服务配置、号池范围及本地导入解耦。
- 随后大量提交集中于上传弹窗、运行记录和策略交互；当前仍有未提交的界面、连接配置与测试修改。

主要问题不是缺少分层，而是不同层共享了过重的生命周期规则：一次上传失败会改变凭证总体状态，随后下载、删除、重传又从同一状态与历史推导资格。

## 错误密钥导致隔离的已确认链路

| 环节 | 代码位置（本次快照） | 行为 |
| --- | --- | --- |
| 手动入口 | `internal/replenish/service.go:603`、`manual_upload.go:58` | Sub2API 直接进入手动创建，先领取所选凭证 |
| 发送意图 | `internal/replenish/operations.go:308` | 发送前落盘 dispatching/upload_intent 与绑定信息 |
| 管理端拒绝 | `internal/inventoryremote/common.go:111` | 423 为管理锁定，401/403 合并为管理拒绝 |
| 凭证隔离 | `internal/replenish/operations.go:327` | 管理端错误变成 quarantined；明确业务拒绝也进入隔离 |
| 目标限制 | `internal/replenish/service.go:443` | 同时保留与配置版本关联的 management-denied 限制 |
| 界面状态 | `web/src/lib/inventory.js:9` | 显示“已隔离” |

其后果并非只影响提示：

- **重传受阻**：`internal/inventory/operations.go:97` 仅允许 pending/paused/available 手动领取。
- **下载受阻**：`internal/console/credential_inventory.go:328` 和 `web/src/components/inventory/item.jsx:62` 仅允许四种状态下载。
- **本地删除受阻**：`internal/inventory/removal.go:47` 回溯 dispatching 历史，管理拒绝不属于其例外；前端 `web/src/lib/inventory.js:19` 又复制一套判断。
- **没有恢复出口**：`internal/replenish/service.go:759` 的恢复分支不接受 quarantined；状态迁移表也没有其出边。
- **改好密钥仍不够**：目标限制可能解除，但凭证隔离状态不随之恢复；重新导入相同材料只得到重复回执。

因此必须处理状态模型、操作绑定、旧使用标记和既有误隔离记录，不能只改一个状态字符串。明确未发送发生于意图已写入之后时，也可能被隔离，属于同类缺陷。

## 最值得简化的部分

| 当前设计 | 优化方向 |
| --- | --- |
| Item 同时表达本地状态、自动资格、上传结果、远端健康、额度和恢复 | 用少量清楚维度解耦；连接故障属于目标及本次操作 |
| 自动库存的一次领取规则约束所有手动操作 | 自动防重复与用户主动重传分别处理 |
| 本地下载依赖“未上传”状态 | 可读的本地材料可主动导出，标明原始材料与当前材料的区别 |
| 删除被历史远端不确定性永久阻塞 | 本地删除处理真正活动任务和本地数据；远端操作记录独立保留 |
| 前端解析历史自行计算资格 | 业务规则收敛到一处，UI 展示可操作性及具体原因 |
| 多层错误字典把信息变成“原因待核实” | 保留 HTTP 状态、业务原因和必要上下文 |
| 通用脱敏改变普通业务信息 | 仅对真正秘密定点处理，主动查看/下载保持完整 |

脱敏具体证据：`internal/logging/redact.go:121` 对所有匹配 URL 整体遮盖；`:142` 对独立六位数字遮盖；`:16` 将 code、state、headers 等通用字段视为敏感。`internal/jobs/security.go` 和 `metadata_projection.go` 又在写入、投影等阶段处理日志与字段。需要沿出口简化，而不是继续补正则和缓存。

`internal/inventoryremote/sub2.go:44` 的 `IdentitiesRedacted` 则还表示上游受限管理接口根本不返回完整身份/授权/额度。它不能靠取消本地脱敏修复。自动补充在受限列表非空时的阻断（`service.go:641`）应重新核对产品需要的统计口径与协议能力；不能用虚构的健康或额度数据绕过判断。

现有未提交 `service.go` 已取消旧策略绑定连接版本的执行要求，新操作使用已保存连接，运行中仍保留启动版本。应保留该简化。`docs/credential-inventory.md` 中仍同时有“必须重新保存策略”和“无需再次确认”的矛盾表述。

基本原子写入、避免同时覆盖、保存刷新返回的新材料以及区分确定拒绝和结果未知，属于数据正确性。它们可以被简化，但不应因删除业务门禁而导致丢材料或假报成功。现有加密存储也不能在没有兼容读取方案时直接移除。

## 测试现状和缺口

已经有三种有价值的测试设施：Go 服务/协议测试、真实 Chrome 中 mock fetch 的 React 用户交互测试、生产 React → 原生 fetch → Go API → 本地存储 → httptest 目标的协议场景。可以扩展现有基础，无需新建大型测试框架。

当前缺少完整的“错误 key → 失败提示 → 下载/删除 → 修正 key → 重传”端到端覆盖。现有协议夹具将错误 key 当作 unexpected 请求，不能证明故障后的可恢复性。

一些旧测试固化了应当调整的产品行为：

- `web/test/inventory-protocol.jsx:176` 断言已使用凭证没有下载按钮。
- 同文件 `:296` 及 `web/test/inventory-removal.jsx:99` 将已使用条目不能再上传作为预期。
- `internal/replenish/service_test.go:426` 将发送删除后管理拒绝进入隔离作为预期。
- `web/test/inventory-browser.jsx:463` 要求未知错误码不显示。

这解释了为什么“测试通过”仍可能存在明显体验问题。新的提示词要求先定义新的行为契约，再修改旧期望和实现，而非机械维护旧限制。

浏览器测试只有传 `-upload-browser` 才运行。`scripts/verify.sh` 未提供这个参数，因此常规全仓验证通过不能代替实际浏览器验收。完整库存筛选还需要包含当前新增的 Policy 场景。

## 本轮实际验证

只在本地合成测试中执行，未测试真实目标写入：

```sh
go test -count=1 ./internal/replenish \
  -run '^(TestManual|TestUnresolvedDispatchSurvivesRestart|TestCleanupManagementStageAndFence)'

go test ./internal/replenish \
  -run 'Test(CleanupManagementStageAndFence|ManualUpload|Sub2)' -count=1

go test ./internal/inventoryremote \
  -run 'Test(ScopedSingleImportReceipt|SubPaginationAndManagerErrorsFenceCreation)' -count=1

go test -count=1 -v ./internal/console \
  -run '^TestFrontendInventoryProtocolInBrowser$' \
  -args -upload-browser '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'
```

上述均通过；生产协议浏览器命令用时约 8.35 秒。未执行全仓验证，未编写或运行新的错误密钥恢复场景，未声称问题已经修复。通过的是现有行为测试，其中部分限制正是下一轮要改变的对象。

首轮实施应以错误密钥失败恢复、旧误隔离数据恢复、本地下载/删除解耦为验收；随后处理手动重传、策略恢复、诊断信息、重复逻辑和基于测量的性能优化。
