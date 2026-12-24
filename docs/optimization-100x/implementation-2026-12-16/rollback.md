# 只撤销这轮改动

使用 [rollback.py](rollback.py)、[revisions.json](revisions.json) 和 [preimages.zip](preimages.zip)。本轮没有改磁盘格式、生成读索引文件、数据库或常驻任务。回退源码后依原入口重新构建和启动即可。脚本不修改数据、Git 索引或提交历史。已受理的业务变更必须通过正常业务流程核对，源码回退不会撤销这些数据。

从仓库根目录执行。以下两条只核对，不修改文件。

```sh
D=docs/optimization-100x/implementation-2026-12-16
python3 -B "$D/rollback.py" all
python3 -B "$D/rollback.py" comparison
```

| 回退组 | 负责的变化 | 在它之前需要先撤的组 |
| --- | --- | --- |
| `receipt-browser` | 完整 App 丢响应、核对和重启测试 | 无 |
| `web` | 账号作用域、提示、日志暂停、浏览器夹具和两套产物 | receipt-browser |
| `comparison` | 元数据比较和冷热等价测试 | 无 |
| `cli-errors` | 初始化和退出故障保留错误链，输出安全阶段 | 无 |
| `cli-close` | 入口关停流程和启动日志脱敏 | cli-errors |
| `lifecycle` | 关闭停止准入、监控终态错误、租约归属和对应测试 | 无 |
| `admitted` | 等待管理器锁期间的失败归属 | 无 |
| `drain` | 发现登记排空、关闭诊断和释放投影 | admitted |
| `expiry` | 手工到期日的本次写入结果 | admitted、drain 共用故障夹具 |
| `receipts` | 回收站、恢复、发现和提交结果归属 | receipt-browser、admitted、drain、expiry |
| `summary` | 账号总数、共用去重和发现异常 | receipt-browser、web、lifecycle、admitted、drain、expiry、receipts。lifecycle 的测试使用本组夹具 |
| `read-http` | 历史 GET 的窄读取契约和客户端取消 | 无 |
| `burst` | 连续替换后全扫的可取消等待和最终核实 | 无 |
| `stream` | 对照变化前后的未变化组次序，顺序还原时间 | 无 |
| `interior-promotion` | 进入中间页后按需保留密集排名 | burst |
| `order-storage` | 选择有界压缩或分组时间，保留并合并两端边界 | burst、interior-promotion、stream |
| `owner-filter` | 在每组原预算内增加子编号候选位 | burst、interior-promotion、stream、order-storage |
| `fence` | 全扫重试、取消和目录替换复核 | burst、interior-promotion、stream、order-storage |
| `completion` | 最近完成的权威回读与顺序 | burst、interior-promotion、stream、order-storage、owner-filter、fence |
| `history` | 每目标有界索引、合并、所有者候选和容量差分 | burst、interior-promotion、stream、order-storage、owner-filter、fence、completion |
| `cancel` | 目标状态的取消传播及初始回源 | burst、interior-promotion、stream、order-storage、owner-filter、fence、completion、history、read-http |

在没有并发源码编辑时执行。选中多组时可一次传入，工具按依赖检查。先看预演列表，实际应用需明确指定组并传 `--apply`。以下各组命令是独立示例，选用需要的范围。

```sh
python3 -B "$D/rollback.py" cli-errors --apply
python3 -B "$D/rollback.py" receipt-browser web --apply
python3 -B "$D/rollback.py" burst --apply
python3 -B "$D/rollback.py" burst interior-promotion stream order-storage --apply
python3 -B "$D/rollback.py" burst interior-promotion stream order-storage owner-filter fence completion history --apply
python3 -B "$D/rollback.py" receipt-browser admitted drain expiry receipts --apply
python3 -B "$D/rollback.py" all --apply
go run ./cmd/build-web -check
git diff --check
git diff --cached --check
```

工具按阶段核对每个文件的预期内容。只手工撤掉标记文件或在其上追加改动，都不足以证明整组已撤回。工具会再次核对依赖组的其余文件。路径逃逸、符号链接、归档损坏、未先处理的依赖和后续编辑会中止回退。针对每个文件先校验哈希和权限，再进行同目录替换。恢复原先不存在的路径时只删除哈希匹配的本轮文件。两处前端先恢复原资源，再恢复 HTML，最后撤销仅本轮新增的资源。不建议用 Git 的 HEAD、checkout、clean 或 reset 代替，因为开工就有未提交和未跟踪源码。

普通写入异常时脚本会尝试还原本次已改的文件。多文件变更不能保证遭遇断电或强制终止时原子完成。若中断，保留现场并在新目录导出开工文件作逐项对照。不要强行覆盖冲突。导出命令仅读取开工清单，未改文件从当前树校验后复制，受影响文件从原像归档恢复。若未改文件后来也被编辑，导出会明确报告无法重建的路径。

```sh
scratch=$(mktemp -d)
python3 -B "$D/rollback.py" --baseline "$scratch/opening"
```

[check-rollback.py](check-rollback.py) 在独立临时副本验证开工与回退后的文件集、权限和哈希，注入后续编辑、符号链接及错误顺序，检验拒绝时无部分覆盖。它还支持独立撤回、逐组反向执行和重复执行。当前交付做了文件级演练。默认完整模式还会逐步编译运行选定 Go 测试。全量撤回后这份说明、测量和归档仍留在本轮文档目录，便于复核。该目录不参与构建。
