# 时区变化后继续操作同一条运行记录

本试验只测已经支持运行记录条件读取和动态时区的两份源码。对照仍以日期作为 React 分组键，候选保留已选条目所在分组的组件身份。它补充长历史试验中首条始终留在原日期组的样本。开工版不支持本试验要求的条件读取，不能作为这里的对照。

## 离线复算

在本目录用 Python 3.9 或更新版本执行。脚本只读取 `results/` 中的样本，按宽度和版本统计跨组次数、相邻标题焦点、GET 结果和无障碍树。按钮不可见时不统计坐标。页面内的操作顺序和请求范围由采样时的 [group.jsx](group.jsx) 断言。

```sh
python3 -B report.py
```

## 重新运行浏览器

按[主实验说明](../../probes/README.md)用 `--with-trials` 还原源码，沿用其中的 `OUT` 和 `CHROME`。对照取 stage17，含分组修复的版本取 stage19。为便于核对，web/src/components/inventory/runs.jsx 在两份源码中的 SHA-256 分别为 846f4904e84fef5fbf45a3ea436ccf477d40cee34465760f4b070abae0631c7a 和 6848578f14048ea6f273f75aebfbabbe527e63c9ae28da67f50cd7392f0abedd。下方的临时结构补丁需要对应版本的源文件。

复用[长历史浏览器探针](../long-history/README.md)的 run.py 与 long.gotxt。需要项目指定的 Go、本地模块缓存和 Chrome 或 Chromium。以下命令从本目录串行执行，输出文件须尚未存在。

```sh
LONG_DETAIL="$PWD/../long-history"
BEFORE="$OUT/pair/stage17"
AFTER="$OUT/pair/stage19"
for width in 1280 320; do
  python3 -B run.py --harness "$LONG_DETAIL" --before "$BEFORE" --after "$AFTER" --chrome "$CHROME" \
    --width "$width" --output "$OUT/guarded-$width.jsonl"
  python3 -B run.py --harness "$LONG_DETAIL" --before "$BEFORE" --after "$AFTER" --chrome "$CHROME" \
    --width "$width" --adjacent --output "$OUT/adjacent-$width.jsonl"
done
```

每组独立新建 Chrome 测试页面，用生产组件、样式和读取逻辑，页面内构造合成运行、回执和剪贴板。仅回环测试服务接收按键、时区切换指令及结果。测试浏览器通过临时 Go overlay 构建，不修改输入源码。每版每个宽度各跑一轮。取 steps[0].scenario 识别场景，外层 kind 和 n 是沿用长历史探针的启动参数，不能当作真实数据规模。

| 场景 | 选中记录的分组发生的变化 |
|---|---|
| split | 同一天的两条记录拆到不同日期 |
| merge | 原本单独一组的记录并入已有日期组 |
| existing | 原分组和目标分组都有其他记录 |
| direct | 从完整操作编号和目标直接打开单条记录 |

本地时钟先跨纽约午夜，检查诊断从只显示时刻改为同时显示月日。再移到冬季，使纽约和利马当前的 UTC 偏移相同。选中的夏季记录位于 UTC 7 月 15 日 04:31:20，切到利马后本地时间从 7 月 15 日 00:31:20 变为 7 月 14 日 23:31:20。之后切回纽约。除 direct 外还在列表开头插入另一天的记录。每次模拟上线事件只应有一次条件 GET，首次与插入应答 200，其他应答 304。直接定位共 6 次，其余场景各 7 次。页面拒绝非预期请求。

每次读前打开诊断，将复制按钮滚动到可见区，聚焦并通过 Enter 复制。读后检查日期、小时、顺序、目标、分组标题、展开项与 ARIA 关联。额外记录原有 DOM 节点、展开状态、复制反馈和焦点是否保留。visible 检查按钮在内层浏览器视口高度内且中心可点击。topDelta 记录与读前的纵向像素差，允许日期标题或页面高度改变带来的小幅位移。再用 Tab 到达复制配置版本按钮并按 Enter 验证值。更换日期后还验证收起和重开。split 与 existing 含相同操作编号的 CPA 和 Sub2API 两条记录，验证互切不会混用详情。

加 --adjacent 后只验 split、merge 和 existing。选中条目 A 的诊断打开并复制过操作编号，焦点已移到不同条目 B 的标题上。切换时区后检查 A 的诊断和复制提示仍在，B 仍获焦、出现在视口中并能接收 Enter 展开正确详情。peer 字段表示 B 的 DOM 身份，父日期组改变时允许重建。然后在两个新版本的应答中分别移出和重新插入 B，检查搜索输入框的焦点不会被抢走。每组预期五次 GET，状态依次为 200、304、304、200 和 200。

验收针对当前页内仍存在的已选条目。没有验证已选条目滚出分页、物理屏幕绘制或屏幕阅读器播报。按键和检查耗时包含浏览器往返，不能据此计算端到端加速倍数。

## 跨日实测

以下为 Chrome 159 的独立正确性试验，同一宽度下按场景交替两版顺序。每个场景正反各一次切换。分母是跨日期组的次数，未把同一记录的多项断言算成多次成功。原始记录保留在 results/guarded-*.jsonl 和 results/adjacent-*.jsonl。

| 视口 | 条件 | 对照 | 保留原生日期分组的候选 |
|---|---|---:|---:|
| 1,280 和 320 各自 | 选中行的诊断展开、复制反馈、焦点、可见且可继续 Tab 复制配置 | 0/8 | 8/8 |
| 1,280 和 320 各自 | 焦点在相邻行时，原记录诊断和复制反馈都保留 | 0/6 | 6/6 |
| 1,280 和 320 各自 | 相邻行仍获焦且按 Enter 能展开 | 6/6 | 6/6 |
| 1,280 和 320 各自 | 相邻行仍在视口中 | 5/6 | 6/6 |

两宽度合计每版各 84 次合成 GET，其中 32 次 200，52 次 304。选中条目在候选版跨组时的复制按钮最大纵向偏移为桌面 33 像素、窄屏 0 像素。对照版跨组后诊断折叠，此时没有可比的可见按钮坐标。两个宽度在原地刷新、纯跨午夜、插入新日期和切换两个同编号目标时均保持预期操作顺序与日期。

原项目 TestFrontendInventoryInBrowser 完整流程加上跨组和相邻标题回归后，1,280 和 320 两种宽度均通过，见 results/inventory.log。在候选源码根目录运行以下命令即可复测。

```sh
(cd "$AFTER" && go test -count=1 -timeout=5m -v -run '^TestFrontendInventoryInBrowser$/^(1280|320)$' ./internal/console -args -upload-browser "$CHROME")
```

中间版本只固定选中行所在分组的 React 键，保留了诊断，导致相邻行在桌面 6 次移动后均失去焦点和 Enter 操作能力，详见 results/intermediate-adjacent.jsonl。该版本没有最后移出和重新插入相邻行的两个 GET。最终候选仅在正在聚焦的标题拆卸时记住目标和操作编号，挂载同一标题时恢复，并在这次 React 提交结束前清空。没有跨请求保存焦点，也不会在之后同一行重新出现时抢走输入框焦点。选中条目仍沿用原有 DOM，相邻标题可以重建。

## 分组结构对照

另用相同的 1,280 像素样本、4 条运行和 3 天记录复测。原组和目标组均留有其他记录。仅对新建的测试页读取 Chrome 无障碍树，记录命名为日期的 region、日期 heading、所属条目的数量和读后布局。各版在该视口下的 4 行按钮均宽 1,263、高 44 像素，未发生横向溢出。每种结构各执行一次从纽约到利马的换区，没有据此推断屏幕阅读器的语音效果。

| 结构 | 日期标题 | 日期区域 | 区域内运行数 | 复制按钮可见 | 可继续 Tab |
|---|---:|---:|---:|---|---|
| 原实现 | 3 | 3 | 4 | 否 | 否 |
| 平级标题与行，按钮用 aria-describedby 指向日期 | 3 | 0 | 0 | 否 | 是 |
| 日期 section 用 aria-owns 关联平级行，以日期为键 | 3 | 3 | 4 | 否 | 是 |
| 日期 section 用 aria-owns 关联平级行，以首条运行为键 | 3 | 3 | 4 | 是 | 是 |
| 保留嵌套 section，复用已选分组 | 3 | 3 | 4 | 是 | 是 |

以日期为键的两种平级设计都使复制按钮纵移 574 像素并离开视口。aria-describedby 得到 4 个日期说明，仍失去日期区域导航。aria-owns 恢复了此 Chrome 版本中的区域和归属。改用当日首条运行标识作标题键后，原位置插入或删除标题，不再需要把聚焦的整条运行移到日期标题之后。该样本的位移降为 33 像素。

两种 aria-owns 版本中，4 条运行在 DOM 内均失去了最近的日期 section，原来从行向上查找日期区域的逻辑只能找到整个运行记录页。将日期归属改为依靠浏览器和辅助技术对 aria-owns 的支持，需要另行验证其他引擎和阅读器。这里选择保留嵌套原生分组。其区域归属从 7 月 15 日两条、14 日一条、13 日一条正确变成 15 日一条、14 日两条、13 日一条，复制按钮移动 33 像素，仍可点击。

layout 目录只用于隔离复现上述结构取舍。flat.patch、owned.patch 和 anchored.patch 均是未采用的中间试验，仅应用到临时源码副本。该目录的 measure.patch 给长历史探针副本加上只读无障碍树统计。下列命令从本文档所在目录执行，环境变量与上文一致。

```sh
work="$(mktemp -d)"
cp "$LONG_DETAIL/run.py" "$LONG_DETAIL/long.gotxt" layout/driver.jsx "$work/"
patch -d "$work" -p1 < layout/measure.patch
for variant in flat owned anchored; do
  mkdir -p "$work/$variant/web"
  cp -R "$BEFORE/web/src" "$work/$variant/web/src"
  patch -d "$work/$variant" -p1 < "layout/$variant.patch"
  python3 -B "$work/run.py" --before "$BEFORE" --after "$work/$variant" --chrome "$CHROME" --sizes 4 --samples 1 --kinds claim --output "$work/ax-$variant.jsonl"
done
python3 -B "$work/run.py" --before "$BEFORE" --after "$AFTER" --chrome "$CHROME" --sizes 4 --samples 1 --kinds claim --output "$work/ax-guarded.jsonl"
```
