# 小库存主流程的独立复测

[每侧结果](paired/comparison.csv) · [原始记录](paired/raw.jsonl.gz) · [逐轮顺序与负载](paired/paired-rounds.csv) · [反向变化复算](regressions/retest.csv) · [第 19 版矩阵](../../round19/paired/comparison.csv)

首次在 100 条看到 P95 变慢，按原计划单独复测 100 和 1,000 两档。开工程序和第 19 版程序的 SHA-256 与第 19 版矩阵中同侧的 `console.test` 相同。每档都是 10 对新进程，两侧先后交替，每个进程连续测 10 轮七次请求，初始各有 N 条库存和历史。本次只改变了测量时段和锁的持有跨度。没有更换程序、删样本或挑出两次实验中的快值。以下按每次实验、每版各 100 个样本分别统计。

| 库存和历史 | 批次 | 开工 P50 / P95 / P99 ms | 第 19 版 P50 / P95 / P99 ms | 吞吐轮/秒 | 吞吐比 | CPU ms/轮 | 分配 MB/轮 |
|---|---|---|---|---:|---:|---:|---:|
| 100 | 第 19 版矩阵 | 78.393 / 171.265 / 196.683 | 77.225 / 213.311 / 250.913 | 11.145 → 11.073 | 0.993 | 16.119 → 12.873 | 2.495 → 1.449 |
| 100 | 复测 | 36.100 / 50.052 / 81.327 | 30.283 / 41.915 / 46.611 | 28.695 → 34.576 | 1.205 | 10.264 → 7.358 | 2.522 → 1.455 |
| 1,000 | 第 19 版矩阵 | 112.261 / 147.153 / 158.926 | 98.269 / 145.923 / 156.856 | 9.411 → 10.283 | 1.093 | 35.320 → 23.133 | 12.227 → 1.801 |
| 1,000 | 复测 | 52.272 / 59.800 / 64.141 | 44.189 / 51.166 / 60.377 | 20.031 → 23.032 | 1.150 | 22.432 → 12.193 | 12.235 → 1.818 |

第 19 版矩阵 100 条 P95 由 171.265 升到 213.311 ms，P99 也上升。复测的方向相反，两个版本的绝对时间都发生很大变化。两个批次的 CPU 与分配均下降，仍不足以推出稳定的尾延迟收益。每轮多次落盘包含文件及目录同步，系统负载、磁盘写回、调度和缓存状态均可能影响时间。分项实验可以估算同步在该批中的占比，不能事后归因到另一批的某个样本。

[资源补充筛查](resources/resources.csv)的两档共 28 项均未出现超过 5% 的反向变化或零基数新增。第 19 版矩阵的 100 条档每轮平均设备读取为 19,988.48 → 23,633.92 B，增加 18.24%，但仅 3 对上升。同档自愿切换为 61.82 → 66.86 次，增加 8.15%，10 对中 5 对上升。1 万条档平均设备读数 0 → 2,129.92 B，只有第 3 对新增。设备计数可能受缓存与异步写回影响，不能据此推断业务读取文件次数。

## 从原始数据重新汇总

在本目录下运行。上述表格的第 19 版矩阵行另由[完整复算流程](../../probes/README.md)产生。

```sh
set -eu
umask 077
P=$(cd ../../probes && pwd)
OUT=$(mktemp -d "${TMPDIR:-/tmp}/inventory-repeat.XXXXXXXX")
python3 -B "$P/report.py" paired/raw.jsonl.gz "$OUT/paired" --groups flow --sizes 100,1000   --expect-sha256 "$(awk '{print $1}' paired/raw.jsonl.sha256)"
for file in paired/coverage.csv paired/metrics.csv paired/comparison.csv paired/paired-rounds.csv paired/raw.jsonl.sha256; do
  cmp "$file" "$OUT/$file"
done
python3 -B "$P/regressions.py" "$OUT/paired" "$OUT/regressions"
diff -qr regressions "$OUT/regressions"
python3 -B "$P/resource_review.py" "$OUT/paired" "$OUT/resources" --series repeat19 --subset
diff -qr resources "$OUT/resources"
```

## 在相同测量程序上重跑

先用同一版本的[矩阵驱动](../../probes/matrix.py)完成主试验的 flow 组。将 `MATRIX` 设为该次运行的输出根，`OLD` 与 `NEW` 分别设为开工与第 19 版源码。下列命令使用上一步的临时输出目录，运行期间避开其他测试、构建和系统写入高峰。

```sh
python3 -B "$P/matrix.py" --before "$OLD" --after "$NEW" --build-dir "$MATRIX" --out "$OUT/again" --groups flow --sizes 100,1000
python3 -B "$P/report.py" "$OUT/again/runs" "$OUT/again-report" --groups flow --sizes 100,1000
```
