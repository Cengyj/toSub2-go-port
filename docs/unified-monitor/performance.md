# 性能附录：范围、数据和复现

本页仅是 2026-12-22 双模式阶段的历史测量。无模式 v3 首发时已部署至本地 4399。该阶段没有可比较的前后性能基准，不声明任何性能倍率。浏览目标的单次隔离采样见[新阶段汇总](evidence/pipeline-v3/testing-summary.json)，其中浏览器 CPU／JS 堆不是服务器 CPU 或常驻内存；不能将下列旧倍率归入 v3。[v3 首发验证范围](README.md#历史验证范围)及[部署记录](evidence/deployment/pipeline-v3-completion.json)。

交付重点按用户最新要求放在架构、功能和 UI。以下仅保留已经完成的测量与限制，不作为继续优化的目标。

测量时间为 2026-12-22，机器 Apple M6、12 核、16 GiB，macOS 27.3、Go 1.27.4、Chrome 159。Go 测量限制 `GOMAXPROCS=2`、`-p 2`。正式采样时暂停本任务的其他测试及浏览器；无法排除操作系统和用户其他进程的噪声。未访问真实目标或账号。

原始证据在 [before](evidence/before) 与 [after](evidence/after)。表格取独立重复运行的中位数，不将先前项目已有优化计入本次收益。

## 暂停模式的调度检查

`BenchmarkUnifiedInactiveTick` 使用相同的两个已保存、自动关闭的目标策略。旧路径使用原先的策略/目标读取，新路径使用生产调度新增的 `AutomaticAllowed=false` 提前退出。每个 op 检查两个目标，两边都不连接远端、不创建记录、不改变调度时钟。真实准入仍由原完整守卫检查；测试另行证明允许分支不能绕过守卫。

5 轮，每轮两个独立测试进程，每进程 5,000 次。**不包含五秒 ticker 的等待和唤醒成本**。

| 指标 | 原检查路径 | 统一暂停路径 |
| --- | ---: | ---: |
| 时间/op | 31,723 ns | 214.7 ns |
| 进程 CPU/op | 32,008 ns | 199.2 ns |
| p50 | 27,917 ns | 166 ns |
| p95 | 53,458 ns | 167 ns |
| 分配/op | 5,896 B / 54 次 | 0 B / 0 次 |
| 独立测试进程峰值 RSS | 19.34 MiB | 15.69 MiB |
| 远端请求/op | 0 | 0 |

时间比为 **147.76 倍**，CPU 比为 160.68 倍，达到局部分支的 100 倍探索目标。绝对节省约 31.5 微秒/双目标检查；五秒一次时对整机 CPU 的影响很小。纳秒快速路径接近计时器量化尺度，不能外推为全系统、真实上传或全部调度开销的收益。峰值 RSS 是测试进程值，不代表生产服务常驻内存减少了同样数量。

原始十份日志为 `after/tosub2-inactive-*.log`；[汇总](evidence/after/tosub2-inactive-benchmark-summary.json)保留每轮值。

## 统一配置读取

`BenchmarkUnifiedMonitorSavedRead` 在同一最终实现内比较两份已保存策略的旧格式兼容读取和迁移后的 v2 读取。输入规则、关闭状态及公开语义一致，迁移和 fsync 不计入 GET 时间。这里比较的是最终代码的两种格式，不是把原版较快的旧读取当成升级后性能。最终旧格式还需核实中央文件以防其他实例已经迁移，故该兼容路径有额外校验成本。新概览用一次统一快照提供目标及两份策略，避免对同一权威文件重复做三次 provider 读取；提交和实际执行仍完整校验文件。

3 轮，每轮两种格式分别使用独立进程，1,000 次/op。

| 指标 | 三份旧配置兼容读取 | v2 统一配置读取 |
| --- | ---: | ---: |
| 时间/op | 130.418 µs | 50.406 µs |
| 进程 CPU/op | 134.499 µs | 54.707 µs |
| p50 | 109.667 µs | 44.542 µs |
| p95 | 234.500 µs | 89.291 µs |
| 分配/op | 27,819 B / 239 次 | 21,272 B / 159 次 |
| 独立进程峰值 RSS | 27.98 MiB | 28.02 MiB |
| 响应正文 | 1,132 B | 1,135 B |

该对照的时间改善为 2.59 倍，CPU 为 2.46 倍，分配次数减少约 33%。RSS 没有证明改善，两个进程峰值相差 0.04 MiB，不声称常驻资源下降。

另保留开工前后完全相同的 `BenchmarkMonitorSavedRead`、`LocalRead`、`HistoryRead` 命令（三轮 100 次）。它们仍生成旧格式，**不能代表迁移后的 v2**。其中旧格式保存策略 GET 的时间中位数从 67.722 µs 到 152.362 µs，CPU 从 71.830 µs 到 152.110 µs，正文从 1,053 B 到 1,132 B，分配次数从 183 到 240。新返回增加了模式与选择字段，并增加旧实例在同伴迁移后的权威文件校验；样本也存在明显时延波动；这一路径没有证明加速，不将其隐藏或归入统一读取收益。历史读取没有本轮算法变更，不宣称新收益。

[全部统计及范围](evidence/performance-summary.json) · [逐条命令](evidence/after/overview-commands.json)

## 浏览器切换

每轮连续浏览两个凭证目标 20 次，不保存。新测试使用生产 App、生产 Go 控制台、完整策略与临时输出目录；旧基线使用原策略页面组件和模拟 HTTP 服务。二者操作次数一致，宿主页面和后端工作量不同，不能孤立归因倍率。

| 3 轮中位数 | 原页面基线 | 新统一入口 |
| --- | ---: | ---: |
| DOM 更新 p50 / p95 | 2.2 / 2.4 ms | 2.2 / 3.0 ms |
| 20 次 renderer thread CPU | 61.593 ms | 70.887 ms |
| 20 次 renderer process CPU | 90.273 ms | 103.892 ms |
| 新增目标 GET | 20 | 20 |
| 业务 POST / PUT | 0 | 0 |
| 远端请求 | 0 | 0 |

**未证明浏览器切换加速。** 新入口的 frame p50/p95 为 15.8/16.4 ms。新三轮 JS heap 从约 4.39–4.62 MB 到 6.92–8.92 MB；这是没有强制 GC 的瞬时值，不是分配率或稳定常驻内存。完整原始前后值见 [comparison.json](evidence/after/browser/comparison.json)。测试还逐字节确认配置未改变。

产品减少了独立自动目标轮询，凭证配置只读取统一状态和当前目标状态；凭证配置与历史不同时轮询，隐藏页面沿用原暂停机制。原基线浏览已做到零写，因此本轮不能再把“避免意外写入”计算为新增请求收益。记录的 `/capture` POST 是测试仪表回传，不是业务写入。

## 复现

从仓库根执行；所有测试自行创建临时数据，不依赖生产目录：

```sh
GOMAXPROCS=2 go test -p 2 -count=1 -run '^$' -bench '^BenchmarkUnifiedInactiveTick/legacy-disabled$' -benchtime=5000x -benchmem ./internal/replenish
GOMAXPROCS=2 go test -p 2 -count=1 -run '^$' -bench '^BenchmarkUnifiedInactiveTick/unified-inactive$' -benchtime=5000x -benchmem ./internal/replenish
GOMAXPROCS=2 go test -p 2 -count=1 -run '^$' -bench '^BenchmarkUnifiedMonitorSavedRead/legacy$' -benchtime=1000x -benchmem ./internal/console
GOMAXPROCS=2 go test -p 2 -count=1 -run '^$' -bench '^BenchmarkUnifiedMonitorSavedRead/unified$' -benchtime=1000x -benchmem ./internal/console
GOMAXPROCS=2 go test -p 2 -count=1 -v -run '^TestFrontendUnifiedMonitorBrowseInBrowser$' ./internal/console -args -upload-browser '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'
```

分别重复调度五轮、读取及浏览器三轮。每种 Go 子基准单独进程才能比较峰值 RSS。执行期间不要并行编译、测试或另一份 Chrome。其他系统请使用实际 Chrome 路径；平台差异需要本机重测。
