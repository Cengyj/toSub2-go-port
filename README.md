# toSub2-go-port

[账号管理统一展示账号和纯凭证](docs/account-directory.md)，两者使用同一列表、导入弹窗和详情界面，按记录类型开放适用操作。已有授权的用量、探针、套餐及到期信息均可在这里查看；纯凭证禁止登录、密码和 2FA 操作。全部策略和巡检历史统一在号池监控查看。

[号池监控](docs/unified-monitor/README.md)在同一页管理 Sub2API 和 CPA。右上角切换服务时只浏览和编辑草稿，点击“保存并应用”才切换生效目标。只读取完整的 v3 策略。新建配置默认关闭巡检，旧版或不完整的配置会阻止自动运行和覆盖保存。巡检状态和执行入口只在“策略配置”页显示。“巡检记录”页先显示账号查询概览，再列出明细。查看[桌面版截图与验证](docs/unified-monitor/evidence/desktop-layout/README.md)或[v3 统一调度的初次验证](docs/unified-monitor/evidence/pipeline-v3/testing-summary.json)。

Sub2API 同时开启自动重登和远端自动清理时，能登录的账号先尝试重登。确认本地既无账号也无纯凭证且归属无冲突的 401 会跳过重登。两条路径都要复核原账号、范围、版本和 401，再按上限决定是否清理。已有账号还须取得本轮明确的登录拒绝。单看“未匹配本地登录账号”无法判断是否已删除，请查看[逐条清理结果](docs/unified-monitor/automatic-repair.md#自动重登与远端清理)。

Sub2API 账号报 401 时，在“重登授权”中勾选“成功后自动上传 Sub2API”。确认原账号的 401 已清除后，系统会重新开启调用开关（调度）并读回核实，包括此前手动关闭的开关。v3 巡检自动重登也会恢复原账号调度。单独上传和 2FA 后上传保留原开关。调度关闭的账号仍显示在号池中，可用数量和额度均不包含它。[查看核实方法](docs/inventory-protocol.md#401-清除后账号仍未参与调度)

toSub2 的 Go 迁移项目。当前认证、HTTP/TLS、任务调度、控制台及动态脚本宿主均由 Go 实现，动态 JavaScript 通过嵌入的 Sobek 引擎执行。项目不再保留 Node、Python 或 Chromium 自动化运行路径。普通浏览器只用于打开网页控制台。

本地账号密码、2FA、服务配置密钥（含 CPA）、凭证库存和操作恢复记录采用私有权限的明文 JSON 文件保存，不再额外加密。无需 Keychain、DPAPI 或 Linux 主密钥；旧加密存储及其导入、解密兼容已移除，原文件不会自动转换。详见 [凭据与恢复](README-Go.md#批量导入凭据与恢复) 和 [Docker 部署](docs/go-deployment.md#docker)。

账号管理中可直接手动[查询用量与状态](docs/pure-go-runtime/account-insights.md)或运行[推理探针](docs/pure-go-runtime/account-quality.md)。定时查询和上传前检查默认关闭，手动操作无需开启。探针会消耗模型额度。

自动补号选择账号时，须由本次登录生成并保存新授权。纯凭证不登录。开启上传前检查后，探针拦截的账号会显示“未上传”，不计入已补充数量。若其他候选独立通过检查，只有它们的确认回执才计数。同一数据目录内，Sub2API 和 CPA 共用补号排除记录。只要本地有已确认或未决的交付，预览、巡检补号和“执行补充”都会跳过该对象。切换服务、更换地址或删除云端记录都不会解除这项保护。[补号去重和恢复](docs/unified-monitor/README.md#账号补号与重复上传)

[账号回收站](docs/pure-go-runtime/recycle-bin.md)：删除默认保留同邮箱全部历史、日志、凭据与授权文件，可恢复或明确彻底删除。服务配置可设置 1–3650 天后自动清理，默认 0 天表示关闭自动清理。回收策略必须明确填写保留天数。现有文件缺少该字段或值为 `null` 时拒绝启动清理。

服务配置显示任务占用时，本次未保存，待任务结束后可用原草稿重试。若版本已变，请先读取最新版本，再选择使用服务端配置或保存自己的草稿。响应中断时先核对保存结果，页面不会自动重发写入。Sub2API 保存成功后还需确认当前服务已应用该版本，必要时只点击“应用已保存配置”。本地保存不能证明外部服务可用。详见[四模块规则与验收记录](docs/functional-review-2026-12-24.md)。

在账号管理中导入 CPA / Sub2API OAuth 文件后，条目标记为“纯凭证”，正常显示邮箱等资料，可手动上传或加入自动补充库存；纯凭证不提供登录、重登、密码或 2FA 操作。原独立凭证管理页面已合并，策略、刷新与清理继续由号池监控配置。[使用与部署](docs/credential-inventory.md)

## 构建与启动

安装 Go 1.26.0 或更高版本：

```sh
make build
./bin/tosub2 --host=127.0.0.1 --port=4399
```

打开 `http://127.0.0.1:4399`。`make build` 使用 Go esbuild API 构建 React 网页，再编译嵌入静态资源的 Go 可执行文件；构建和运行都不需要外部脚本运行时。分发二进制时请附上生成的第三方许可证。

批量导入只保存账号。选择账号并点击“开始授权”才启动认证。导入时不能追加到期时间。

新账号和新导入的纯凭证默认在 **5 小时后提醒轮转**。点击[套餐名称后的“轮转”](docs/pure-go-runtime/account-plans.md#账号列表中的套餐胶囊)，可按小时调整、指定日期和时分，或切换为长效。重复导入保留原设置。点击同一枚胶囊内的星芒可切换标记，实心双星表示不降智，带向下箭头的橙色星芒表示降智。两项分别保存在本地，均不改变右侧的到期时间。

在账号的“更多 → 下载授权文件”或“批量下载”中选择 **Sub2API** 或 **CPA** 格式。一个账号下载为 `邮箱.json`，多个账号打包为 ZIP，每个账号单独一个 JSON 文件。下载使用本地已保存的授权，无需配置目标服务。

支持选择推送到 **Sub2API 或 CLIProxyAPI（CPA）**：在“服务配置 → CPA”保存管理地址与管理密钥，在账号页或重登／2FA 弹窗选择推送目标。Sub2API 使用 Cengyj 的受限管理密钥。两端只推送 ChatGPT/Codex 授权。旧账号的授权不受支持时，请手动重登获取新授权。单条、批量及授权后自动推送使用相同目标规则，详见 [CPA 推送配置](docs/pure-go-runtime/cpa-upload.md)。

控制台提供账号管理、回收站、服务配置和号池监控页面，支持暖灰、纯白、深色及跟随系统的主题。接码平台、邮件 API、Sub2API、CPA 和代理在服务配置中编辑；账号行直接提供重登授权、重置 2FA、移入回收站、上传和日志按钮，账号资料卡、下载等操作位于“更多”中，批量操作位于顶部工具栏。账号套餐以徽章展示，号池策略和目标变更须显式保存；独立的重登、补充和清理开关仍各自生效。重登授权支持成功后自动上传，重置 2FA 可选择退出所有设备后重登并自动上传。Sub2API 全权兼容接口支持核实身份后的自动 401 重登及原 ID 回写；资料不足的账号跳过，CPA 同样须满足身份和登录条件，详见[自动重登边界](docs/unified-monitor/automatic-repair.md)。组件结构与既有验证记录见 [前端重构](docs/pure-go-runtime/frontend-refactor.md)。

## macOS 本地测试

```sh
./scripts/local-legacy-macos.sh start
./scripts/local-legacy-macos.sh status
# 源码更新后，构建前端并更新同一实例：
make frontend
TOSUB2_LOCAL_REBUILD=1 ./scripts/local-legacy-macos.sh restart
./scripts/local-legacy-macos.sh stop
# 永久删除该实例的运行文件、账号资料：
./scripts/local-legacy-macos.sh clean --yes
```

默认地址为 `http://127.0.0.1:4401`。`stop` 保留资料；`clean` 不删除源码或运行目录之外的备份。范围及站点配置清理见 [本地测试与卸载](docs/local-macos.md)，实际部署验收见 [本地部署记录](docs/pure-go-runtime/local-deployment.md)。

## 测试和文档

[四模块行为与本地验收](docs/four-module-validation-2026-12-24.md)汇总号池监控、账号管理、回收站和服务配置的触发条件、核实入口、回归测试与回退边界。

```sh
go test ./...
go test -race ./...
go vet ./...
```

- [运行、配置和故障排查](README-Go.md)
- [账号模型质量检测、candy-v1 单题规则与上传门禁](docs/pure-go-runtime/account-quality.md) · [历史实施与验证](docs/pure-go-runtime/account-quality-2026-11-03.md)
- [当前功能、契约与验证台账](docs/refactor-ledger.json) · [历史维护记录](docs/maintenance-review-2026-11-10.md)
- [2026-10-31 质量优化与验收（历史）](docs/quality-review-2026-10-31.md)
- [2026-10-31 第二轮：取消持久化、授权边界与轮询故障](docs/quality-review-2026-10-31-round2.md)
- [部署说明](docs/go-deployment.md)
- [Go 运行方式与会话恢复边界](docs/legacy-runtime.md)
- [纯 Go 动态脚本宿主及验证边界](docs/pure-go-runtime/README.md)

[重置 2FA、可选退出所有设备及后续重登上传](docs/pure-go-runtime/totp-reset.md)、账号资料卡和原始信息导出均已实现；重置成功后查看和导出使用当前保存的新 2FA 密钥。本地合成测试不能替代真实账号、当前线上 challenge、第三方服务或 Windows 专有功能验收。旧分支源码、工具及部署说明已清理，历史副本仅在外部备份中保留。
