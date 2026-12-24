# 完整应用同期交替测量

按要求停止后续轮次。下表为已完成五对独立进程的库存页。另有[未扩至五轮的设置页](evidence/testing/settings-partial.csv)，未计入验收。开发阶段的服务方法、HTTP 和组件对照列在[交付说明](delivery.md)与[开发阶段明细](development.md)。

本表由 tables.py 从[汇总 CSV](evidence/measurements/summary.csv)生成。[各轮结果](evidence/measurements/rounds.csv)、[执行次序](evidence/measurements/order.csv)、[原始采样](evidence/measurements/samples.jsonl.gz)可逐项复核。每行样本按单版计，十个进程均完整通过。倍率为旧值除以新值，方括号为各轮相同统计量的最小与最大值，无区间表示五轮值相同。

cold 是每轮首次进入到读完总数，enter 是此后 39 次重新进入，window 是实钟停留时长，frame 为切回账号页到首个可见帧，verified 为切回到完整核实。account 含全部账号维护接口，list 含列表及替代摘要，all 含所有业务 API。三列口径相互包含，不能相加。除逐轮冷启动以外，请求次数和正文按每轮各窗口的 P95 计算。

另列[所有观测之和与最差窗口](evidence/measurements/app-totals.csv)和[每轮各端点请求与字节](evidence/measurements/app-routes.csv)。whole 是同一观测的各阶段相加，不能与各独立阶段相加。变化组为各进程最后一次窗口结束后的额外核实。

| 页面与时段 | 每版样本 | 指标 | 旧中位数或旧 P95 | 新中位数或新 P95 | 旧 / 新 |
| --- | --- | --- | --- | --- | --- |
| inventory · 初载 | 5×1 | account requests | 4 | 4 | 1.00× |
| inventory · 初载 | 5×1 | account B | 626,653 | 432 | 1,450.59× |
| inventory · 初载 | 5×1 | all requests | 12 | 12 | 1.00× |
| inventory · 初载 | 5×1 | all B | 629,654 | 3,455 | 182.24× |
| inventory · 初载 | 5×1 | list requests | 1 | 1 | 1.00× |
| inventory · 初载 | 5×1 | list B | 626,236 | 15 | 41,749.07× |
| inventory · 再次进入 | 5×39 | account requests | 1 | 1 | 1.00× |
| inventory · 再次进入 | 5×39 | account B | 626,236 | 15 | 41,749.07× |
| inventory · 再次进入 | 5×39 | all requests | 3 | 2 | 1.50× |
| inventory · 再次进入 | 5×39 | all B | 626,636 | 73 | 8,584.05× |
| inventory · 再次进入 | 5×39 | list requests | 1 | 1 | 1.00× |
| inventory · 再次进入 | 5×39 | list B | 626,236 | 15 | 41,749.07× |
| inventory · 停留 | 5×40 | account requests | 11 [11–12] | 12 | 0.92× |
| inventory · 停留 | 5×40 | account B | 6,888,596 [6,262,499–6,888,735] | 304 | 22,659.86× |
| inventory · 停留 | 5×40 | all requests | 14 [14–15] | 15 | 0.93× |
| inventory · 停留 | 5×40 | all B | 6,889,338 [6,263,241–6,889,477] | 1,046 | 6,586.37× |
| inventory · 停留 | 5×40 | list requests | 11 [10–11] | 11 | 1.00× |
| inventory · 停留 | 5×40 | list B | 6,888,596 [6,262,360–6,888,596] | 165 | 41,749.07× |
| inventory · 切回 | 5×40 | account requests | 4 | 4 | 1.00× |
| inventory · 切回 | 5×40 | account B | 637,914 | 637,914 | 1.00× |
| inventory · 切回 | 5×40 | all requests | 4 | 4 | 1.00× |
| inventory · 切回 | 5×40 | all B | 637,914 | 637,914 | 1.00× |
| inventory · 切回 | 5×40 | list requests | 1 | 1 | 1.00× |
| inventory · 切回 | 5×40 | list B | 626,236 | 626,236 | 1.00× |
| inventory · cold | 5×1 | ms  | 64.50 [44.90–72.80] | 43.80 [36.90–49.40] | 1.47× |
| inventory · enter | 5×39 | ms p50 | 883.90 [883.60–884.40] | 17.20 [17.00–17.40] | 51.39× |
| inventory · enter | 5×39 | ms p95 | 900.20 [899.90–900.60] | 17.90 [17.80–19.30] | 50.29× |
| inventory · window | 5×40 | ms p50 | 10,001.40 [10,001.30–10,001.60] | 10,001.40 [10,001.30–10,002.30] | 1.00× |
| inventory · window | 5×40 | ms p95 | 10,002.60 [10,002.00–10,002.70] | 10,001.90 [10,001.80–10,002.80] | 1.00× |
| inventory · frame | 5×40 | ms p50 | 20.00 [14.30–23.40] | 18.70 [8.40–23.30] | 1.07× |
| inventory · frame | 5×40 | ms p95 | 29.80 [25.30–31.70] | 29.90 [20.60–38.10] | 1.00× |
| inventory · verified | 5×40 | ms p50 | 82.00 [80.70–97.40] | 36.80 [30.80–47.30] | 2.23× |
| inventory · verified | 5×40 | ms p95 | 916.00 [131.00–931.00] | 49.40 [47.40–64.30] | 18.54× |

