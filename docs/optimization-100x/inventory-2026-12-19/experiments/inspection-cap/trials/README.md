# 巡检索引冷读与连续更新对照

本目录与 `../repro` 一起使用。原有容量和降级日志保留于 `../paired16`，跨代混合键日志保留于 `../retained16`。本组对照从已能保存超限索引的源码快照开始。较早的原版只用于分项测量和容量实验。

准备缓存了项目依赖的 Go 1.27.4、Python 3、Git 和互不相同的输出目录。脚本以 Go overlay 添加测试，仅在 coarse 试验中模拟文件系统不提供可靠版本。所有测试均为本地合成数据，不启用适配器、调度器、业务锁和真实仓库。迁移到其他机器时将下方占位路径改成源码和新的临时目录。所有命令串行执行。

```sh
cd /path/to/inspection-cap/trials
D=/path/to/new-trial
python3 -B prepare.py /path/to/source-before-these-two-changes "$D"
python3 -B run.py profile "$D/parts" /path/to/original-source "$D/base"
python3 -B aliases.py "$D/aliases" "$D/base" "$D/depth" "$D/lazy"
python3 -B collection-check.py "$D/legacy" "$D/base" "$D/lazy"
python3 -B run.py flow "$D/flow" "$D/base" "$D/lazy" "$D/depth"
python3 -B run.py adjacent "$D/adjacent" "$D/base" "$D/lazy" "$D/depth"
python3 -B run.py warm "$D/warm" "$D/base" "$D/lazy" "$D/depth"
for kind in retention coarse safety verify cross
do
  python3 -B run.py "$kind" "$D/$kind" "$D/base" "$D/lazy"
done
python3 -B summary.py "$D/parts" "$D/flow" "$D/adjacent" "$D/warm"
python3 -B distributions.py "$D/flow"
python3 -B ../repro/run.py /path/to/original-source "$D/lazy" "$D/capacity"
python3 -B capacity_table.py "$D/capacity"
python3 -B ../retained/run.py /path/to/original-source "$D/lazy" "$D/retained"
```

prepare.py 只复制 go.mod、go.sum 和 internal，在新目录应用两个独立差异。已有对应快照可以直接传给 run.py，避免重复应用。不同输入目录的末级名字必须不同。测试主进程 GOMAXPROCS=4、GOGC=100，编译并发上限 3，模块代理关闭。性能样本不带 race，安全性复核单独启用 race。每次单项样本开始前主动 GC，不包含夹具构造与逐项核验。时长及进程 CPU 为纳秒，分配为 Go 累计字节。CPU 取自 Linux/macOS 的 Getrusage，其他平台的零值表示没有采集。

- base 为两个试验前的快照。depth 只改变 Go 1.27 JSON 解码。普通日志额外的深度扫描不再维护第二份对象名称，紧随其后的完整语法、字段别名、解码后键名及类型检查仍严格拒绝歧义。单独 JSON 校验和有数量上限的集合扫描仍在初次遍历拒绝重复。仅当输入是有效 UTF-8 且不含 Unicode 转义时才让严格类型解码复用目标 map 验重，其他情况保留旧 Unicode 替换语义。
- lazy 在 depth 上增加写后复用。只允许已缓存、相同条数、同身份、能无损编码的新状态。原子提交成功后把上一代槽替换为新索引和 32 字节 SHA-256，不保存编码文件。下次使用前仍完整打开受保护的文件并读取全部字节。只有文件版本可靠且摘要相同时才可省去解压和解码。其余情况照常严格解码。
- profile 分别测读取、验证、类型解码、深度遍历与完整冷读。部分函数只用于成本拆解，不能替代正常的完整校验。pprof 文件统计的是混合诊断进程，单步数据看 JSONL。每组五次。
- flow 每次完整写入后，先由写入方首次读取，再热读，最后在新 Service 中冷读。1 万项更新六次，10 万项三次。同时断言全部项与独立预期及冷读一致。summary.csv 对同一次的写和首次读先相加再求中位数，冷读和热读单列，不能将单一读阶段的收益当作整轮收益。强制 GC 的开销未计入各阶段。
- adjacent 分别覆盖真实运行日志、观察文件、库存元数据和策略读取。每项五组，cost 是单组总成本，summary.csv 已按原始行的 loops 折算为单次成本。小样本每组为 100 次，百条为 20 次，万条为一次。warm 先运行万条样本，按反向规模顺序重复两轮，另行检查运行顺序与临时负载的影响。
- aliases 交叉核对默认和 nojsonv2 解码。覆盖大小写、别名、嵌套未知字段、原始 JSON、Unicode 代理字符、编码等价键、非字符串键和预填充 map。按相同构建模式比较输出摘要。语义上同一个整数的不同字符串表示单独对照，不强行统一两个工具链早已存在的行为。
- retention 对两个目标分别运行 40 次等量更新并采集两次 GC 后的活跃堆、对象数和索引槽位，另有连续四次无主动读回的写入。非操作系统 RSS。coarse 在不支持文件版本的条件下重复较小样本并断言零槽。safety 以四个并发读者和同目录两个 Service 验证替换、重写、权限改变、损坏、删除、重建及整代一致性。verify 以小数据和竞态检测复查基础更新与回退。
- cross 用独立测试子进程替换已写索引，保持文件长度和原修改时间，检查旧槽、不同代次和新增操作的证据。另测未触及历史项的 +00:00、非法 UTF-8、孤立代理、旧版单 ID 键扩容、非整分钟时区、单调时钟和损坏文件。
- distributions.py 只处理 flow 的等量更新行。P50 为中位数，P95 与 P99 为最近秩实测值。各组只有 6 次或 3 次，后两个分位均为本组最大值，不能预测长期尾部。每秒操作数按同一阶段的总次数除以总计时时间计算，排除夹具、强制 GC、核对以及其他阶段。写入与读回需相加时，先把同一条原始记录的两个阶段相加。
- collection-check.py 输出预声明 Title 与 title 同时存在时 TITLE 的匹配结果。默认兼容设置应为 upper="first" lower=""。试验中放弃了会影响此行为的另一种解码方式，包中只附它的观测日志。capacity_table.py 仅用于包含 before、after 和 downgrade 三份日志的容量试验。
- 这里的 profile 依赖 Go 1.27 默认 JSON 实现。Linux 的新写文件在 ctime 未满一秒时不会进入版本缓存。其他不提供可靠版本的平台同样会回退，因此不能把 macOS 上的首读耗时直接用于其他文件系统。
