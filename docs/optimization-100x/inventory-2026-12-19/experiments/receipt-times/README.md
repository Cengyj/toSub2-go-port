# 单次渲染内复用回执时间格式器

`ReceiptChecks` 可包含不同时刻的健康观察。原来的相邻同值复用对一批相同时间很有效，但每条时刻不同就会反复创建本地日期格式器。现在同一次明细渲染最多创建“今天”和“其他日期”两种格式器。当日判定仍逐条按查看者的日期计算。只保存上一个时间结果。时区变化和跨日重绘会重建格式器，不跨挂载、轮询或用户复用。

[四轮实测](detail.jsonl)使用第 29 版前端源码和单独的[候选补丁](candidate.patch)。每个规模、每种时间分布、每个版本有四个新浏览器进程，各测一次。每档交替版本顺序。页面、明细文本、搜索、焦点、展开状态和读取次数保留。该组使用生产组件和模拟 API。表内前三列时间为动作至 DOM 就绪的中位数，CPU 为浏览器子进程合计时间的四轮均值，内存为子进程峰值记录的样本最大值。进程统计含前后其他动作。

| 时间分布 | 行数 | 打开 ms | 刷新 ms | 各步就绪耗时之和的中位数 ms | CPU ms | 峰值 MiB |
|---|---:|---:|---:|---:|---:|---:|
| 相同 | 100 | 4.9 → 4.9 | 4.1 → 4.1 | 23.8 → 22.7 | 1,274.8 → 1,259.0 | 197 → 200 |
| 相同 | 1,000 | 15.0 → 14.9 | 12.4 → 12.4 | 56.5 → 56.4 | 1,430.7 → 1,425.8 | 283 → 284 |
| 相同 | 10,000 | 118.6 → 117.3 | 92.9 → 93.1 | 376.3 → 375.7 | 3,125.6 → 3,123.2 | 1,153 → 1,153 |
| 不同 | 100 | 6.5 → 4.9 | 5.6 → 4.2 | 29.8 → 22.6 | 1,263.7 → 1,244.7 | 200 → 197 |
| 不同 | 1,000 | 29.1 → 15.6 | 26.6 → 12.7 | 101.6 → 60.6 | 1,478.3 → 1,436.3 | 372 → 284 |
| 不同 | 10,000 | 259.9 → 119.3 | 233.0 → 97.1 | 922.5 → 396.4 | 3,925.1 → 3,233.0 | 1,580 → 1,336 |

一万行不同时刻时，计至第二次动画帧的各步总耗时中位数为 2,080.1 → 1,499.9 ms。与同时间的 1,467.6 → 1,467.3 ms 分开看。这仍包含大批真实 DOM 的生成、布局和回收，不能作为 HTTP 或一般页面的倍率。原生浏览器查找需要完整文本，极长明细仍可能消耗大量内存。额外的[日历测试](calendar.jsonl)在纽约、利马与跨日后核对同一份数据。

## 复现与撤回

按[主探针说明](../../probes/README.md)准备完整快照。第 29 版仅作当时的隔离测试输入，浏览器从源码构建，不能直接部署其中旧的 dist。候选只涉及三份前端源码和一份单元测试。重新应用时以补丁匹配的源码为准，保留后续回执一致性校验。

~~~sh
X="$D/experiments/receipt-times"
Y="$D/experiments/long-history"
B="$OUT/pair/stage29"
T="$OUT/time-candidate"
cp -R "$B" "$T"
(cd "$T" && git apply --no-index --check "$X/candidate.patch" && git apply --no-index "$X/candidate.patch")
(cd "$T" && go test ./internal/console -count=1 -run '^TestFrontend(InventoryReceiptLocalTimes|InventoryLocalTimes|AccountRowLocalTimes)$')
python3 -B "$Y/run.py" --before "$B" --after "$T" --chrome "$CHROME" --calendar --output "$OUT/calendar.jsonl"
python3 -B "$Y/run.py" --before "$B" --after "$T" --chrome "$CHROME" --sizes 100,1000,10000 --samples 1 --kinds vary,receipt --rounds 4 --output "$OUT/time-detail.jsonl"
python3 -B "$Y/summarize.py" --by-round "$X/detail.jsonl" > "$OUT/time-by-round.jsonl"
python3 -B "$Y/summarize.py" "$X/detail.jsonl" > "$OUT/time-all.jsonl"
cmp "$X/summary.jsonl" "$OUT/time-by-round.jsonl"
cmp "$X/all.jsonl" "$OUT/time-all.jsonl"
~~~

[逐轮表](summary.jsonl)与[合并表](all.jsonl)还包括其他交互和两种时钟。四个样本的 P95、P99 都只是最大样本。若需撤回，在匹配的临时副本反向应用补丁后，核对全部受影响源码和两份重新生成的资源。
