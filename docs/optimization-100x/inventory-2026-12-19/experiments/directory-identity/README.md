# 目录标识与跨进程操作锁

在阻塞关闭和重开的独立采样中，每组累计分配从约 2,369,611 B 变到 2,319,895 B。开工版和第 19 版各测 30 组。分配空间采样里，`accountlock.DirectoryIdentity` 调用链分别占 [80.72%](profiles/blocked-before/alloc_space-cum.txt) 和 [82.52%](profiles/blocked-stage19/alloc_space-cum.txt)。采样窗口、强制回收和常规稳态测量不同。它们解释分配来源，不能替换主测试的数值。

这个锁键要跨进程保持一致，并处理尚不存在的末级目录、祖先符号链接、实际目录名、大小写和规范等价的 Unicode 拼写。当前实现按名称顺序检查目录项，选择与实际目标为同一文件的首个目录。直接使用调用者输入会漏掉真实拼写。按 inode 过滤会遇到挂载点与别名等问题，不能仅凭目录名就排除其他名字。

本次只在临时测试程序里用路径 `Lstat` 替代目录项自身的 `Info`。在一万个同级条目的末名场景，单次分配从 4,916.0 降至 3,252.9 KiB，P50 从 10.766 降至 10.204 ms。首名也要枚举并排序，P50 从 5.099 降至 5.029 ms。[四档结果](tables/summary.md)和[计量边界](lookup-report.md)列出了其他值及反向变化。

**保留原实现。** 静态目录下的别名检查通过，但目录改名并在同一路径创建新目录后，已经捕获的目录项可能保留原对象，新查路径看到的是另一个对象。[改名反例](raw/check.log)用固定快照模拟允许的目录项行为，未声称当前 APFS 总是会产生这种快照。不能在维护跨版本锁键时忽略这个区别。

## 复现

先按[主探针说明](../../probes/README.md)准备变量、路径与离线依赖。新建私有临时目录，只使用合成条目。数据和数据量都不代表生产用户目录。采样用不同的二进制，不能和时延测量并行。

~~~sh
X="$D/experiments/directory-identity"
python3 -B "$X/trial.py" --src "$NEW" --probes "$P" --out "$OUT/identity-live"
python3 -B "$X/lookup_report.py" --raw "$OUT/identity-live" --out "$OUT/identity-live-tables"
python3 -B -O "$X/lookup_report.py" --raw "$X/raw" --out "$OUT/identity-offline"
diff -qr "$X/tables" "$OUT/identity-offline"
for side in before after; do
  src="$OLD"
  if [ "$side" = after ]; then src="$NEW"; fi
  python3 -B "$X/profiles/profile.py" --src "$src" --probes "$P" --out "$OUT/identity-$side" --size 1000 --blocked 30
done
~~~
