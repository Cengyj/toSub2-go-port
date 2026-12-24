# 维护切换没有持续生效时，不报告已排空

[原始用例的复查](../README.md) · [页面读回和重试](../view/README.md) · [控制台取消用例](console.gotxt) · [旧行为的三种反例](drain_check.gotxt)

管理员准备备份时，维护有三个不同的事实。当前进程能否接收新写入，排空租约能否阻止晚到的请求和同机命令行写者，以及重新启动后能否继续保持维护。只有已确认的维护文件和排空租约都生效，才报告已排空。

## 发生了什么

- 进入维护时先暂停进程。若在文件发布前取消或写入失败，进程仍暂停，磁盘可能从未开启维护。
- 若退出维护已经把关闭状态写到磁盘，但释放独占租约报错，进程也保持暂停。这时磁盘的修订已经向前推进。旧错误文案暗示原文件一定保留，已改为提示核实当前版本。
- 原来的状态读取只把进程暂停反映为启用，排空查询可在取得独占租约后直接显示已排空。首次进入、曾退出后的再次进入和退出时释放失败都出现了误报。点开[开工版](problem-before.txt)或[第 47 版](problem-stage47.txt)可复查旧行为。两次查询都返回了同一个错误结论。
- 第 48 版在进程暂停与已确认开关不一致时返回 `uncertain=true`。仍按原条件取得并保留独占租约，同时要求已持久启用才返回 `drained=true`。目录同步结果未知和文件损坏各自保留原有保护。若先前已成功保持维护，退出在写入前明确失败，原确认仍然有效。

| 取消首次进入维护后的控制台请求 | 开工版 | 第 47 版 | 第 48 版 |
|---|---|---|---|
| 初次请求 | HTTP 503，failed | HTTP 503，failed | HTTP 503，failed |
| 本次响应内的维护状态和后续两次 GET | 版本 0，已启用、已排空，无待核实标记 | 同左 | 版本 0，暂停、待核实、未确认排空 |
| 手动按版本 0 再次确认保持维护 | 版本 1，已启用、已排空 | 同左 | 同左 |

控制台用例通过取消真实请求上下文让私有文件写入在发布前退出，使用内存请求记录器，不经过公网。[开工](api-before.txt)、[第 47 版](api-stage47.txt)、[第 48 版](api-stage48.txt)均检查明确拒绝一次主动观察。两个旧版本保留未通过的断言。三种错误的交付回归另见[维护协调器测试](../../../../../../internal/maintenance/coordinator_test.go)。它用已取消上下文检查两种进入，包装原有释放方法，真正释放后返回模拟错误。重试时按磁盘版本操作，检查原句柄只用一次、命令行和晚到的输入仍被阻止，最后正常关闭并重建协调器。

未确认状态需要人工读回核实。该改动不重试任何业务请求，原有排空租约和准入检查仍生效，不新增文件或变更旧格式。当前进程仍暂停时，其他进程能否写入还取决于排空租约是否已取得以及磁盘模式。服务退出会释放进程锁，不能把锁当作持久配置。准备停服时，仍须重新核实维护和排空状态。恢复副本在首次启动前先检查维护文件。

## 复查三个副本

按[公共说明](../../../probes/README.md#重建各版源码)准备源码、隔离的临时根和工具链。脚本验证两份旧源码出现指定失败，以及新树的两组测试都通过。两份旧源码注入普通写入错误，新树的同名回归用已取消上下文复现写入前失败。三份源码的 HTTP 用例相同。

~~~bash
set -eu
X="$D/experiments/maintenance-proof/cancel"
for stage in before stage47 after; do
  tree="$OUT/pair/$stage"
  spec="$OUT/cancel-$stage.json"
  log="$OUT/cancel-$stage.txt"
  python3 -B - "$tree" "$spec" "$X" "$stage" <<'PY'
import json, sys
from pathlib import Path
tree, spec, x = map(Path, sys.argv[1:4])
tests = {"console": "console.gotxt"}
if sys.argv[4] != "after":
    tests["maintenance"] = "drain_check.gotxt"
mapping = {}
for package, source in tests.items():
    target = tree.resolve(strict=True) / "internal" / package / "zz_audit_drain_test.go"
    if target.exists() or target.is_symlink():
        raise ValueError("overlay path in use")
    mapping[str(target)] = str((x / source).resolve(strict=True))
with spec.open("x") as f:
    json.dump({"Replace": mapping}, f)
PY
  rc=0
  (cd "$tree" && go test -mod=readonly -count=1 -race -v -overlay="$spec" \
    -run '^Test(MaintenanceLocalPauseRequiresDurableConfirmation|AuditCancelledPauseReadback)$' \
    ./internal/maintenance ./internal/console) >"$log" 2>&1 || rc=$?
  if grep -Eq 'DATA RACE|SKIP|build failed' "$log"; then exit 1; fi
  test "$(grep -c 'enabled=true revision=1 uncertain=false drained=true' "$log")" = 1
  if [ "$stage" = after ]; then
    test "$rc" = 0
    test "$(grep -c '^--- PASS: ' "$log")" = 2
    test "$(grep -c 'enabled=true revision=0 uncertain=true drained=false' "$log")" = 3
  else
    test "$rc" = 1
    test "$(grep -c -e '--- FAIL: ' "$log")" = 5
    test "$(grep -c 'local pause reported as confirmed' "$log")" = 3
    test "$(grep -c 'drain reported without persistent pause' "$log")" = 6
    test "$(grep -c 'enabled=true revision=0 uncertain=false drained=true' "$log")" = 3
  fi
done
~~~
