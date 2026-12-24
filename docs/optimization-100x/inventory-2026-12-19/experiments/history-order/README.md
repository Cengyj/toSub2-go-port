# 运行记录冷索引的目录顺序诊断

本包用于回答一个问题。在 macOS 上首次打开运行记录页，单个读取者按原目录枚举顺序读取文件，能否减少磁盘读量、延迟和超时？候选只用于对照实验，旧冒烟数据仅用于核对脚本。

## 实际结果

[十万条原始记录](evidence/cold.jsonl)和[按轮复算表](evidence/cold.md)保留了完整的 ABBA 顺序。两版每轮分别新建十万条库存和十万条运行记录。前三轮均在进入历史页前触发原有请求时限，未测得历史耗时。最后一轮 A 成功，首屏 6,145.002 ms，历史 8,586.981 ms，其中打开及核验阶段 8,399.905 ms。历史阶段进程 CPU 2,465.765 ms，正文 34.9778 MB，进程磁盘读取增加 388.3254 MB。两种读量口径不同，不能把差额全部归给某个系统调用。

B 没有可配对的历史结果，因此无法判定改变遍历顺序能否改善冷读。保留单读者原顺序。这里也没有证据把前置请求超时归因于遍历顺序。后续把库存和历史从同一导航流程中拆开，确保第一次读取超时也能测量另一类文件。

## 两种版本

- A 为 stage19。按 CRC32 拆成 128 组后依次读取各组。
- B 为 stage19 临时应用 [directory.patch](directory.patch)。仅在没有旧索引且 Darwin 枚举提供了每一条的版本代数时，按目录枚举顺序逐个读取。每条额外记录一个字节的组号，另有切片扩容和分组内存遍历成本。仍须读取所有文件。单文件权限、版本、严格解码、组内签名和排序、目录复核、失败与取消条件保留。
- [directory-test.patch](directory-test.patch) 单列归属、顺序、取消及替换的候选测试，计时不注入该补丁。[inputs.json](inputs.json) 固定三份输入源码及补丁后的摘要、两份共享夹具与本包补丁和探针的摘要。脚本只复制所需的三个源码文件，在临时目录检查、应用并反向检查补丁，再通过 Go overlay 构建。无需额外候选源码树。

## 执行

在本包目录运行。将 `REPO` 设为项目根目录，`STAGE19` 设为未应用候选的 stage19 快照根目录。离线检查需要 Python 3.9+ 和 Git。实际测量还需要 macOS、可用的 Go 1.27.4 工具链和已缓存的项目依赖。输入与输出路径均可自行指定。

```sh
PROBES="$REPO/docs/optimization-100x/inventory-2026-12-19/probes"
python3 -B trial.py --src "$STAGE19" --probes "$PROBES" --check-only
```

以下命令按顺序独占测量时段。输出须用新文件名。支持 100、1000、10000、100000 四种规模，默认每次实验串行运行，固定 `GOMAXPROCS=3 GOFLAGS=-p=2 GOGC=100 TZ=UTC GOPROXY=off GOWORK=off GOVCS=*:off`。

```sh
python3 -B trial.py --src "$STAGE19" --probes "$PROBES" --size 100 --order AB --out smoke-new.jsonl
python3 -B trial.py --src "$STAGE19" --probes "$PROBES" --size 100000 --order ABBA --out cold.jsonl
```

## 离线汇总

完整对照要求给定次序、连续轮次、同一规模、同一版本内二进制摘要一致。单轮检查保留原轮次，输入本身只有一行时可省略 `--turn`。单轮通过不意味着整个批次通过。

```sh
python3 -B summarize.py --order ABBA --size 100000 evidence/cold.jsonl
python3 -B summarize.py --single --turn 2 --order B --size 100000 evidence/cold.jsonl
python3 -B summarize.py --order AB --size 100 evidence/portable-smoke.jsonl
python3 -B summarize.py --order AB --size 100 evidence/smoke.jsonl
python3 -B summarize.py --single --turn 2 --order B --size 100 evidence/smoke.jsonl
python3 -B check.py
```

归档程序另以 100 条各运行一次，完整走过两种版本，见[新版冒烟记录](evidence/portable-smoke.jsonl)和[复算表](evidence/portable-smoke.md)。单轮只检验程序与断言。

[原有冒烟表](evidence/smoke.md) 来自随包的 [旧 AB 样本](evidence/smoke.jsonl)。`check.py` 仅离线自检汇总器。此前的 [打开顺序微测和浏览器观测](evidence/observed.md) 说明提出假设的依据和样本局限，不能代替这次 ABBA 的独立测量。

## 口径与局限

每轮新建进程和临时目录，交错生成同规模的合成库存与 CPA 运行记录。控制台通过认证回环 HTTP 读取库存首屏、精确邮箱加可用状态筛选、详情和首个历史页，单次请求保留 10 秒上限。远端适配器仅为模拟桩，任何远端调用都会让探针失败。历史页核对总数及 15 行的编号、目标、动作、状态、时间和配置版本。这里不含浏览器渲染，不清除文件系统缓存，冷索引不保证磁盘冷读。

表内库存仅为首屏请求，历史包括请求、读响应和反序列化。历史 CPU、分配、GC 和进程读写量取历史请求前后差值，RSS 为进程累计峰值，含造数。MB 按十进制。每 4096 个完成严格读取的文件报告一次进度，最慢分块不含末尾不足一块的余数。打开阶段还包含组装与校验开销。进度由管道异步采集，块边界的磁盘计数可能稍有偏移。释放描述符只表明这一轮读取结束，整组签名、发布和 HTTP 返回均需另行确认。

`history_timeout` 和 `navigation_timeout` 分别记录历史与前置请求超时，未执行的阶段留空。取消后服务端可能继续短暂收尾，进度与客户端截止时间可能不同。其他错误中止实验，已写出的轮次保留，完整序列校验会拒绝缺轮。小样本不估算尾部分位数或提速倍数。
