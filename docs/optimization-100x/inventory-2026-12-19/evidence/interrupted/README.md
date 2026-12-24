# 已中断或被后续版本取代的测量

这些材料保留已写出的完整行，供检查中断和统计边界。所有原始数据都是合成测试，不能补写结束标记、缩小计划后认定成功或并入其他测量。

| 试验 | 截至中断时已写出的内容 | 处理 |
|---|---|---|
| 第 18 版和开工版的累计导入 | [交替顺序](import18/pairs.jsonl)共 22 对，每侧累计 22,000 条。[开工](import18/before.jsonl)、[第 18 版](import18/after.jsonl)均包含 1,000、10,000 两次重开检查。没有结束记录 | 整个仓库及进程生命周期是测量的一部分。重载后原进程已不再运行，新开两个仓库从零测量。 |
| 第 18 版累计导入重测 | 重新从空仓库开始，[交替顺序](import18-restart/pairs.jsonl)有 19 对。[开工](import18-restart/before.jsonl)和[第 18 版](import18-restart/after.jsonl)各 19,000 条，均在 1,000 和 10,000 条重开核对 | 无结束记录。两次均未达到同仓库 100 批的目标。不合并进度或计算全程吞吐。 |
| 第 19 版和开工版的进程中断 | [原始记录](recovery19/raw.jsonl)中已有 15 对、每侧 11 个退出点，共 330 行。原计划 20 对 | 本次中断不计入完整结果。重载后从头[重新完成 20 对](../recovery-19/summary.md)。 |
| 第 46 版与开工版的主流程 | [三对原始数据](flow46/raw.jsonl.gz)、[进程清单](flow46/coverage.csv)、[每侧观测](flow46/metrics.csv)及[逐轮结果](flow46/paired-rounds.csv)。小三档各一对，十万条第一对在开工版进程中中断，未发布 | 重载后核对到六个文件，续跑程序在等锁时因新发现的回执问题撤下。保留[未配齐的场景表](flow46/comparison.csv)。[第 47 版的部分进程](../../round47/tables/README.md)另行重测了开工侧。 |

第 19 版正式矩阵在重载前已写完 84 个完整进程，恰好是四个常规规模和二十万条的全部主流程，未留下半对。第 17 版的小规模验证保留 56 个完整进程，最后两个一万条配对另续。原始程序、测量器、临时目录层级、数据和锁均保持一致。续跑前按每个进程记录的 SHA-256 核对测试二进制，核对原清单和采样次序，保留已发布结果。没有把同一进程的前半段和后半段拼到一起。

## 离线检查

按[复现说明](../../probes/README.md)准备变量。下面前四项都应拒绝不完整的输入。最后一项只还原第 46 版三个小规模的首对，不能用于整体验收。

~~~sh
f="$D/evidence/interrupted"
if python3 -B "$P/multi-import/paired_report.py" "$f/import18"; then exit 1; fi
if python3 -B "$P/multi-import/paired_report.py" "$f/import18-restart"; then exit 1; fi
if python3 -B "$P/compat/restart_report.py" "$f/recovery19/raw.jsonl" "$OUT/partial-recovery"; then exit 1; fi
if python3 -B "$P/acceptance.py" "$f/flow46"; then exit 1; fi
python3 -B "$P/report.py" "$f/flow46/raw.jsonl.gz" "$OUT/first46" --groups flow --sizes 100,1000,10000 --rounds 1 \
  --expect-sha256 38b96c41341230596f84673ffaf435705393bd14bf2b5240e355094d16201339
for file in coverage.csv metrics.csv comparison.csv paired-rounds.csv raw.jsonl.sha256; do
  cmp "$f/flow46/$file" "$OUT/first46/$file"
done
~~~
