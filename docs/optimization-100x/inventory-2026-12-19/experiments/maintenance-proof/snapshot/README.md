# 已接收请求在取样时刚好结束

[控制台测试](snapshot.gotxt)在临时输出根持有一个请求，提交进入维护。只在 Go 测试覆盖层中，在读取各组件计数之后、调用 `HoldDrained` 之前释放这个请求。这样两次取样分别读到 1 和 0。两个版本的旧程序和修正后程序都在相同位置放置这个释放点，不依赖线程抢占或计时等待。原请求的释放器保证多次调用只释放一次。

| 版本 | 进入维护响应中的活动数与排空 | 下一次 GET | 结论 |
|---|---|---|---|
| [开工](before.txt) | 1，已排空 | 0，已排空 | 首个断言失败 |
| [第 47 版](stage47.txt) | 1，已排空 | 0，已排空 | 首个断言失败 |
| [第 48 版](after.txt) | 1，未排空 | 0，已排空 | 两个断言都通过 |

取样开始时仍有活动请求，该请求可能在接收组件给出计数后移交异步工作。覆盖层只证明原响应自相矛盾，不模拟该组件产生新的外部操作。修正后由 `maintenanceStatus.locallyIdle` 要求初次取样也没有活动请求，控制台等下次读回再确认。原有的最终检查仍能拦截取样后新到的输入或取消。[常规回归用例](../../../../../../internal/console/maintenance_test.go)固定了这两个方向的时序。

## 复现

按[公共步骤](../../../probes/README.md#重建各版源码)准备临时路径、隔离环境和全部中间版本。以下命令验证两次预期失败以及最终通过。

~~~bash
set -euo pipefail
umask 077
X="$D/experiments/maintenance-proof/snapshot"
work=$(mktemp -d "$OUT/maintenance-samples.XXXXXXXX")
for stage in before stage47 after; do
  tree="$OUT/pair/$stage"
  spec="$work/$stage.json"
  python3 -B - "$tree" "$spec" "$X" <<'PY'
import json, sys
from pathlib import Path
tree, spec, x = map(Path, sys.argv[1:])
package = tree.resolve(strict=True) / "internal/console"
test = package / "zz_drain_check_test.go"
source = package / "maintenance.go"
slot = "\tstate.Drained, _ = s.maintenance.HoldDrained("
data = source.read_text()
if test.exists() or test.is_symlink() or data.count(slot) != 1:
    raise ValueError("unexpected overlay location")
changed = spec.with_suffix(".go")
with changed.open("x") as f:
    f.write(data.replace(slot, "\tif auditFinishRequest != nil { auditFinishRequest() }\n" + slot))
    f.write("\nvar auditFinishRequest func()\n")
mapping = {str(source): str(changed), str(test): str((x / "snapshot.gotxt").resolve(strict=True))}
with spec.open("x") as f:
    json.dump({"Replace": mapping}, f)
PY
  rc=0
  log="$work/$stage.txt"
  (cd "$tree" && go test -mod=readonly -count=1 -race -v -overlay="$spec" \
    -run '^TestAuditDrainSnapshot$' ./internal/console) >"$log" 2>&1 || rc=$?
  if grep -Eq 'DATA RACE|SKIP|panic:' "$log"; then exit 1; fi
  grep -F 'GET active=0 drained=true' "$log"
  if [[ $stage == after ]]; then
    [[ $rc == 0 ]]
    grep -F 'POST active=1 drained=false' "$log"
    grep -F -- '--- PASS: TestAuditDrainSnapshot ' "$log"
  else
    [[ $rc == 1 && $(grep -c -- '--- FAIL:' "$log") == 1 ]]
    grep -F 'POST active=1 drained=true' "$log"
    grep -F 'drain on a busy snapshot' "$log"
    grep -F -- '--- FAIL: TestAuditDrainSnapshot ' "$log"
  fi
done
~~~
