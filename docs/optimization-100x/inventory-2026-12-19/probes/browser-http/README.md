# 浏览器与本地控制台联合验证

## 复现

需要已准备好模块缓存的 Go、Python 3.9 或以上版本及本机 Chrome。先按上级目录的说明准备基线和新版源码快照。命令在单机串行执行，请避开同机的构建、其他基准和大量磁盘活动。输出目录须未创建。

~~~sh
mkdir -p "$OUT/evidence"
export GOPROXY=off GOTOOLCHAIN=go1.27.4 TZ=UTC
export GOPATH="$(go env GOPATH)" GOCACHE="$(go env GOCACHE)" GOMODCACHE="$(go env GOMODCACHE)"
python3 -B "$P/browser-http/run.py" --probes "$P" --before "$OLD" --after "$FINAL" \
  --chrome "$CHROME" --sizes 100 1000 10000 100000 --rounds 4 --cycles 3 \
  --out "$OUT/evidence/visit"
python3 -B "$P/browser-http/summarize.py" "$OUT/evidence/visit/raw.jsonl" "$OUT/recount-visit"
for file in latency.csv requests.csv visits.csv; do cmp "$OUT/evidence/visit/$file" "$OUT/recount-visit/$file"; done
python3 -B "$P/browser-http/test_summary.py" "$OUT/evidence/visit/raw.jsonl"
python3 -B "$P/browser-http/visit_report.py" "$OUT/evidence/visit" > "$OUT/visit-summary.md"
~~~

上述命令测交付版。首轮和早期版本可分别改用 `"$NEW"` 和 `"$OUT/pair/stage17"`，每次选择新的输出目录。

离线重算可直接将最后四行命令中的 `"$OUT/evidence/visit"` 输入目录替换为 `"$D/evidence/browser-http"`。写入新目录。报告生成器先把三份 CSV 与原始数据重新生成的表格逐字节核对，再列出各次访问的资源、超时和已完成样本。

离线自检使用首个规模中至少有两轮完整连续操作的配对输入，检查三个表格可逐字节复算、八类异常输入被拒绝，以及模拟界面超时后不再计算缺失项目的倍率。脚本只修改内存副本，在临时目录写出复算结果。

每轮先在临时目录创建公开合成元数据。N 条本地库存和 N 条 CPA 运行记录与主 HTTP 探针采用相同生成器。两侧都从各自的源码、模板和随附依赖执行原始 cmd/build-web。生产版 JS、CSS 原样通过 Go 控制台的静态文件处理器提供。只在 HTML 中增加一段同源外置驱动脚本和合成预期值。驱动在应用入口前设置库存路由，计时包含这部分开销。

使用新的临时 HOME、数据目录和独立无头 Chrome 配置目录，只连接新建的回环测试服务。浏览器沿用原项目的隔离启动器，禁止后台联网、扩展、同步和外部名称解析，使用阻断代理。页面有同源内容安全策略。应用自己获取启动令牌、发起请求和处理响应，不替换 fetch 或定时器。控制台继续检查 Host、Origin 和令牌。外侧仅允许清单内的 GET，浏览器回执单独发给测试处理器。禁止上传、删除、写入业务配置。模拟适配器的观察、准备、创建、删除计数必须全为零。

## 样本与核对

- 每个规模的每个轮次，各使用一个新 Go 进程和新浏览器。奇数轮先基线，偶数轮先新版。使用 GOMAXPROCS=3、GOGC=100，编译并发限制为 2。
- cold/navigation 从浏览器导航的时间原点开始，直到已连接、启用搜索和详情控件、库存计数正确、首页 25 条邮箱顺序完整。包含 HTML、JS、CSS、认证和首批数据读取。Go 启动、批量生成测试文件、启动浏览器本身在此计时之前。未清空系统页缓存。
- first/sequence 从输入精确邮箱开始，完成搜索、查看详情、关闭、进入运行记录、展开最新记录、查看 CPA 策略、返回库存。首轮首次打开运行记录与策略。warm/sequence 在同一进程继续完整重复以上步骤，只使用正式应用自有的状态与缓存。
- cold/visit 从同一次导航的时间原点持续至首个完整序列结束。sequence 和 visit 直接取起止时戳之差，包含步骤间的页面帧等待。实际用例自动连续操作，不含人工阅读、打字间隔和网络公网延迟。
- 搜索只应返回指定邮箱。详情同时核对库存编号、邮箱与两条历史。运行记录校验总数、15 条编号的完整顺序、目标、操作类型和状态。展开后验证编号及未执行上传的提示。策略页检查 CPA、已配置标记和模拟实例地址。返回库存后再次核对初始列表与已清除的查询词。
- 每步记录首次满足 DOM 条件的 ready_us，以及随后第二个 requestAnimationFrame 回调的 frame_us。两者使用真实浏览器时钟。后者仅表示页面获得呈现机会，未测物理屏幕刷新。
- 产品原有的读取超时不变。出现页面“状态读取超时”时记录 ui_timeout、失败步骤、等待时长、已完成操作和请求，结束该次访问。为防止挂起，测试驱动另设每步 16 秒观察上限，达到这一上限或断言失败会使实验报错。未完成动作不计成功时延。缺少任一预定样本的指标不计算倍率。与其他端到端实验分别报告。

## 输出和边界

raw.jsonl 一行一个进程，附计时原值、请求、构建摘要和资源计数。latency.csv 按最近秩生成 P50、P95、P99。样本少于 20 或 100 时后两者分别等于最大值。共用一个浏览器的连续动作并非独立访客，不能据此推断生产尾部概率。requests.csv 记录每进程每路由的次数、正文大小、服务耗时总和、取消和 304 数量。visits.csv 列出每次访问结果和资源数据。

服务侧捕获允许清单内所有请求，包括应用自发轮询。字节是处理器向 HTTP 写入器成功提交的正文长度，未计协议开销或测试专用回执。浏览器一侧使用 Resource Timing，按请求启动时刻归属具体步骤，取提交回执前已产生的记录。取消、正在传输和页面关闭时的请求可能只体现在一侧。请求合计另列，保证这些差异可见。

进程 CPU 和 Go 分配覆盖启动浏览器、访问和关闭。Go 峰值 RSS 包含先前的合成数据准备。子进程 RSS 是平台返回的历史峰值，不能解释为浏览器所有进程同一时刻的内存之和。超时进程只做失败说明，不将其中止时的资源用量与完整的访问换算成提速。
