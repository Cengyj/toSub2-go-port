# 跨页勾选后编辑搜索条件

批量校验的输入是选中项及未结案的凭据。编辑搜索草稿不改变已有选择。第 45 版把九处 `find`、`some` 和 `every` 判定放在组件正文中，即使未提交搜索，每次输入也会重复访问选中项。交付版将这部分判定集中到 [selectionOptions](../../../../../web/src/components/inventory/warehouse.jsx)，只在选择对象、选择次序、恢复项、启停或删除的待核实集合、映射设置变化时重新执行。忙碌、超限、列表是否新鲜仍在每次提交时独立检查。该优化只保留当前组件的一份结果，不缓存先前选中项集合或凭证材料。

## 重复两对的结果

在第 45 版的其余代码上只替换仓库组件。先旧后新，再先新后旧。分别使用[旧一](samples/old1/result.json)、[新一](samples/new1/result.json)、[新二](samples/new2/result.json)、[旧二](samples/old2/result.json)。同版结果完全一致。Chrome 依次装入 2,025 条合成项的实际分页，选择 0、25 或 2,000 条，在每档逐字输入 12 个字符，随后切换当前页第一项两次。测试禁止业务写入和查询提交，定时重复读取只在计数试验中关闭。每次回放 82 次分页读取、零写入、零错误。另核对版本变化撤销勾选、同项未结案的提示优先级、不同项按勾选顺序选取阻止原因、移除首个阻止项后余下的状态。

| 已选择 | 输入时数组判定启动次数，旧 → 新 | 输入时访问选项次数，旧 → 新 | 两次重新勾选的访问次数，旧 → 新 |
|---:|---:|---:|---:|
| 0 | 96 → 0 | 0 → 0 | 8 → 8 |
| 25 | 96 → 0 | 2,112 → 0 | 345 → 345 |
| 2,000 | 96 → 0 | 168,012 → 0 | 27,995 → 27,995 |

数组判定保留短路行为，故九处表达式中并非每次都执行九处。这里统计元素回调次数，不给每次回调假设固定耗时。两侧输入各 12 次提交，勾选各 2 次提交。数组复制、Map 操作、页面中 25 条实际渲染及重读副作用不计入访问数。这一计数不能换算成延迟或端到端倍率。连续响应丢失、批量核对和切换操作由[真实组件测试](../../../../../web/test/inventory-batch-read.jsx)覆盖。

## 复现

先按[复现说明](../../probes/README.md)准备 `OUT`、`D`、`FINAL` 及 `CHROME`。下列命令只使用临时 web 副本和测试覆盖层，不能与计时试验同时运行。

~~~sh
f="$D/experiments/selection"
mkdir "$OUT/selection"
for trial in old1 new1 new2 old2; do
  warehouse="$OUT/pair/stage45/web/src/components/inventory/warehouse.jsx"
  case "$trial" in
    new*) warehouse="$FINAL/web/src/components/inventory/warehouse.jsx" ;;
  esac
  python3 -B "$f/selection.py" --src "$OUT/pair/stage45" --chrome "$CHROME" \
    --output "$OUT/selection/$trial" --warehouse "$warehouse"
done
python3 -B -O "$f/expected.py" "$OUT/selection"
~~~

仅复算已发布的四份结果可运行 `python3 -B -O "$D/experiments/selection/expected.py" "$D/experiments/selection/samples"`。
