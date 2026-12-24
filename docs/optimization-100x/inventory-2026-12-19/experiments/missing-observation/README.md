# 缺少观察文件时的大回执

在第 18 版单独测试一条没有合入的路径。每次都从私有文件完整读取、校验和解码最近完成的日志。候选在读取前后均确认观察文件不存在、没有提前补充计算、完整日志字节和其余公开状态的摘要均匹配时，免去为 304 重建整份响应的编码。文件出现、日志替换、时钟回拨和权限失败都不能沿用旧结果。

[全样本](results/all.md)和[仅无观察的独立复测](results/plain.md)中，规模是一份回执内的跳过条数。open 不提供先前标签，stable 提供匹配标签，changed 改变连接的 Issue 字段，未改日志。observed 使用完整观察，plain 省略观察文件。每种条件都先完成一次不计时的读取。观测值为认证回环 HTTP 请求，每版两轮交替顺序，单位和原始次数见各表。记录中的 MB 采用十进制。采样时各自核对完整响应的 ETag、关键状态及全部跳过项，离线比较正文长度和 HTTP 计数。

- 10 万条跳过明细的无观察复测，稳定请求 P50 从 59.806 降至 45.370 ms，每次累计分配从 162.036 降至 88.902 MB。无旧标签的完整读取从 95.129 升至 98.671 ms，变化请求从 95.973 升至 100.238 ms。每侧 32 次，P99 仅表示这组最大值。
- 正常的预览、自动补充和清理通过 `observeStock` 先成功提交观察，再生成大批跳过项。切换配置也保留文件，按版本隔离。只有日志恢复、文件被外部移走等情形容易遇到上述组合。通常可以没有观察的手动上传单次上限 100 项。小样本复测每侧 700 次，稳定请求的 P50 只减少 0.015 ms。
- 保留普通缺文件处理，免去额外的缺失证明和更新路径。正常存在观察文件时，用已合入的[状态校验](../recent-status/README.md)。

## 离线复算

只需 Python 3.9 或更新版本和 `cmp`。本目录的命令复用相邻目录的[大回执报告脚本](../recent-status/report.py)，两项实验使用相同的样本格式和核对规则。从本目录执行，两个比较均无输出且返回 0 时，表格与打包数据逐字一致。源码版本记录见 [sources.json](results/sources.json)。

~~~sh
python3 -B report.py results/results.jsonl | cmp results/all.md -
python3 -B report.py results/plain.jsonl | cmp results/plain.md -
~~~

## 重新运行实验

依照[主实验说明](../../probes/README.md)用 `--with-trials` 还原第 18 版，沿用其中的 `OUT`。从本目录执行。在新副本中应用候选后，驱动在临时目录反向恢复三个文件作为对照。工作项目不参与写入。

~~~sh
X="$PWD"
cp -R "$OUT/pair/stage18" "$OUT/no-observation"
(cd "$OUT/no-observation" && git apply "$X/candidate.patch")
python3 -B "$X/run.py" "$OUT/no-observation" "$OUT/no-observation-results"
python3 -B "$X/report.py" "$OUT/no-observation-results/results.jsonl"
python3 -B "$X/report.py" "$OUT/no-observation-results/plain.jsonl"
~~~
