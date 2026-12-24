# 稳态分配来源

每档独立采样。累计分配和 CPU 来自运行时计数。末列来自各自的分配字节采样，按函数自身的占比列出。
采样和强制回收会影响这些数据，不能用它们代替各轮对照。

| 条目数 | 组数 | 分配 B/组 | 次数/组 | CPU ms/组 | GC 次数 | WalkVersions 自身占比 |
|---:|---:|---:|---:|---:|---:|---:|
| [100](../profiles/baseline-100/counts.json) | 2,400 | 535,361.17 | 1,070.09 | 0.760 | 709 | [60.64%](../profiles/baseline-100/alloc_space-flat.txt) |
| [1,000](../profiles/baseline-1000/counts.json) | 2,000 | 643,551.60 | 1,578.99 | 3.128 | 514 | [50.56%](../profiles/baseline-1000/alloc_space-flat.txt) |
| [10,000](../profiles/baseline-10000/counts.json) | 300 | 1,417,641.33 | 1,578.51 | 35.300 | 25 | [23.63%](../profiles/baseline-10000/alloc_space-flat.txt) |
