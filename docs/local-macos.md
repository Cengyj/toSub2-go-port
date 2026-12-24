# macOS 本地测试与卸载

当前只有 Go 认证实现。`scripts/local-legacy-macos.sh` 保留原有 4401 实例的名称和数据位置，脚本名中的 legacy 不代表可选择的旧运行分支。普通浏览器打开网页控制台，服务不启动浏览器自动化。实际部署与二进制核验见 [本地部署记录](pure-go-runtime/local-deployment.md)。

## 启动、升级与清理

使用当前登录的 macOS 桌面用户：

```sh
cd /absolute/path/to/toSub2-go-port
./scripts/local-legacy-macos.sh start
./scripts/local-legacy-macos.sh status
./scripts/local-legacy-macos.sh stop
./scripts/local-legacy-macos.sh restart
# 前端或 Go 源码更新后：
TOSUB2_LOCAL_REBUILD=1 ./scripts/local-legacy-macos.sh restart
# 永久删除此测试实例及其资料：
./scripts/local-legacy-macos.sh clean --yes
```

默认地址为 `http://127.0.0.1:4401`。`start` 和 `status` 在确认本实例拥有监听端口且健康接口通过后显示可访问地址。进程已启动但 HTTP 就绪待确认时，`status` 显示对应状态，重复执行 `start` 返回错误并提示检查日志。`restart` 先等待旧服务与 worker 退出，再启动。缺少本地二进制时使用已构建的 `bin/tosub2` 或 Go 工具链。显式 rebuild 需要 Go。

`restart` 没有业务任务排空或维护期提交封锁能力。升级前须遵循 [安全升级](go-deployment.md#可重复验证与安全升级) 的维护窗口要求；不能仅凭瞬时空闲计数自动重启正在使用的实例。

`TOSUB2_LOCAL_PORT=4418 ./scripts/local-legacy-macos.sh restart` 可改端口，仍使用同一数据目录。批量导入只保存账号，不触发登录；重启保留业务资料，将旧排队和运行意图标为中断，不自动重放登录或远端修改。已启用的巡检及自动查询仍按原策略运行；升级前须核对任务与开关，不能将启动当作无副作用的健康探测。首次构建及 `TOSUB2_LOCAL_REBUILD=1` 使用正式的前端与 Go 构建入口，共用工作区构建锁，在独立候选全部成功后才安装。

## 运行目录与删除范围

4401 实例目录格式（实际路径由 `status` 显示）：

```text
$HOME/Library/Application Support/toSub2-local/<project-hash>-legacy
```

launchd 标签为 `com.tosub2.local.<project-hash>.legacy`。标识来自源项目规范绝对路径的 SHA-256 前 16 位；移动源码前应在原路径完成清理。示例中的占位符须替换为实际实例标识，不能作为命令直接执行。

运行目录集中保存 `bin/`、`data/credentials/`、任务、OAuth 授权和纯本地业务结果、导出、`logs/`、`tmp/`、内部 `launchd/` 和归属标记。目录及可执行文件权限为 0700，私有数据与日志为 0600。worker 临时输入位于内部 TMPDIR。脚本只注册当前 GUI 会话，不向 `~/Library/LaunchAgents` 安装登录自启动配置。

`stop` 保留资料。`clean --yes` 先在 30 秒总预算内停止本实例，确认所属进程已退出，再删除整个运行目录，不访问或清理系统钥匙串。内部 `archive/` 与升级回退副本也属于删除范围；运行目录之外的项目备份保持不变。

凭据与业务恢复记录为私有明文文件，无需 Keychain。旧加密格式及旧凭据导入已经移除，当前程序不转换原文件，也不操作已有系统密钥。需要保留资料时使用 `stop`，先按 [备份与恢复演练](go-deployment.md#备份与恢复演练) 核对同时间点的完整私有目录；不要把 `clean` 当作升级、备份前整理或恢复故障排查步骤。

停止超时、归属不匹配或链接异常时，脚本报错并保留目录。不要先手工删除归属标记。专属父目录 `toSub2-local` 只在为空时移除，其他实例的数据不受影响。

源码、原始功能参考项目、系统工具链、共享缓存及其他应用凭据不属于实例清理范围。需要连 Go 源码一起删除时，先成功 clean，再将源码目录移到废纸篓。

网页的 localStorage 位于用户浏览器站点存储，服务 clean 不操作它。需要清除时使用网页配置清除操作，或在浏览器中清除 `127.0.0.1:4401` 的站点数据；改过端口时同时处理相应地址。

## 另一个本地实例

`scripts/local-macos.sh` 默认端口 4400，也运行相同 Go 程序，使用不带 `-legacy` 的目录：

```text
$HOME/Library/Application Support/toSub2-local/<project-hash>
```

它的 launchd 标签不带 `.legacy`。管理命令与上文一致，只需使用 `local-macos.sh`。两个入口只隔离实例资料；不提供不同认证实现。清理其中一个不会删除另一个。

## 凭据目录

凭据只保存到本实例输出目录下的 `data/credentials`，各实例按输出目录隔离。启动配置不再传递 `TOSUB2_MAC_KEYCHAIN_SERVICE` 或 `TOSUB2_MAC_CREDENTIAL_ROOT`，也不提供 `import-credentials` 命令。旧系统钥匙串、旧密文和外部备份保持原样，当前版本不读取、迁移或清理它们。

## 验证边界

脚本测试使用隔离的临时目录、合成账号与 mock 系统命令，覆盖启停、重启、无 Go 工具链启动、不访问系统密钥、重复 clean 和停止失败时保留资料。实际 4401 部署状态以独立部署记录为准。脚本或本地 fixture 通过不代表真实账号、第三方服务或 Windows 专有功能已经验收。

另有使用原生 launchd 的独立合成验收，需要当前非 root 桌面用户、Go 工具链和 macOS 的 `launchctl`、`sandbox-exec` 等系统工具：

```sh
TOSUB2_LAUNCHD_TEST=1 go test -count=1 ./cmd/tosub2 \
  -run '^TestNativeLaunchdConsoleLifecycle$' -timeout=5m -v
```

2026-11-24 的历史专项以 `CGO_ENABLED=0` 编译临时二进制，保留部署模板的退出、重启和权限策略，用唯一服务名、独立目录及 Keychain namespace 临时注册当前 GUI 会话。运行环境不继承业务配置，认证地址指向本地拒绝请求的服务，并由系统 sandbox 限制外部网络。它验证空启动、健康检查、纯邮箱仅保存、两次 SIGTERM 正常退出、显式重启后资料恢复及锁释放；不安装长期 LaunchAgent，也不操作现有 4400/4401 实例。退出后确认服务与进程消失，再清理本次临时目录和精确的合成 Keychain 身份，保留 OS 锁文件；清理未确认时保留现场并使测试失败。

2026-11-24 的历史检查点已完成上述原生闭环，合成上游请求为零。纯邮箱场景未写入密码或 2FA，不替代独立 Keychain 凭据验收。默认未设置开关时跳过这项测试；跳过不代表原生服务通过。三次先前夹具接线失败与最终通过均记录在[功能台账](refactor-ledger.json)。
