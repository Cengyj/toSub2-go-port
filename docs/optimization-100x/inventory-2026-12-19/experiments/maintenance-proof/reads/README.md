# 排空后读回批次、未完成日志和下载材料

[开工](before.txt)与[第 48 版](after.txt)各 15 次库存读取均通过。

[覆盖层](reads.gotxt)复用控制台内存保护器和临时输出根，在进程内调用已认证的 HTTP 处理器。没有启动调度器、监听网络端口或配置目标。只导入一个合成的 Sub2API 条目。进入维护前准备两个断点。

- 保留条目、密文、原批次号、摘要和序号，仅把批次信封重建为第 2 版的待保存快照。查询应根据已提交的条目返回 `complete` 和 `saved`，原始批次仍是 `pending`。
- 手动上传的日志为 `started`。首行刚登记选择检查，尚未领取，条目没有该操作的发送意图。按合并列表、主操作号和行操作号查询，均应返回同一未完成操作，行结果为 `not_attempted` 和 `not_sent`，发送数和接受数均为零。

先确认维护版本 1 已启用、无待核实标记且已排空。错误令牌的下载必须拒绝。随后连续做两轮，每轮读一次批次、一次条目、三种历史查询，并各下载一次来源与当前材料。核对条目身份、版本、代际、两个下载的合成授权和邮箱。仅四次授权下载可以包含合成令牌和附件头，所有库存响应均须禁止缓存。每轮后重新读取维护状态，活动数仍应为零。共 15 个库存请求，另有一次维护提交和两次维护查询。

每个请求完成后都与进入维护后的初始快照比较。在临时输出根内逐路径核对目录与文件集合、`os.SameFile`、权限及类型、修改时间和普通文件的 SHA-256。仅输出固定状态与计数，不记录响应体、凭证及文件摘要。

这项检查针对请求完成时可见的业务文件。不能排除两次快照之间已撤回的瞬时变化，也没有测量目录同步次数、物理写回或输出根以外的用户缓存锁文件。断点由夹具重建，未模拟断电、活动发送者或真实目标。即使已排空，成套离线备份前仍需停服。

## 复现

沿用[公共复现步骤](../../../probes/README.md#重建各版源码)设置 `D`、`OUT` 和隔离的工具链环境。`before` 是开工源码，`after` 是交付源码。依次执行并使用新的输出目录。

~~~bash
set -euo pipefail
umask 077
X="$D/experiments/maintenance-proof/reads"
work="$(mktemp -d "$OUT/drained-reads.XXXXXXXX")"
export GOWORK=off GOPROXY=off GOMAXPROCS=3 GOFLAGS="-p=1"
export GOCACHE="$(go env GOCACHE)" GOMODCACHE="$(go env GOMODCACHE)" GOPATH="$(go env GOPATH)"
for stage in before after; do
  tree="$OUT/pair/$stage"
  spec="$work/$stage.json"
  python3 -B - "$tree" "$X/reads.gotxt" "$spec" <<'PY'
from pathlib import Path
import json, sys
tree, src, spec = map(Path, sys.argv[1:])
dest = tree.resolve(strict=True) / "internal/console/zz_audit_drained_reads_test.go"
if dest.exists() or dest.is_symlink() or not src.is_file():
    raise SystemExit("unexpected overlay path")
with spec.open("x") as f:
    json.dump({"Replace": {str(dest): str(src.resolve(strict=True))}}, f)
PY
  (
    cd "$tree"
    export HOME="$work/$stage" TMPDIR="$work/$stage/tmp" XDG_CACHE_HOME="$work/$stage/cache"
    mkdir -p "$TMPDIR" "$XDG_CACHE_HOME"
    go test -mod=readonly -count=1 -race -v -timeout=3m -overlay="$spec" \
      -run '^TestAuditDrainedInventoryReads$' ./internal/console
  ) > "$work/$stage.txt" 2>&1
  grep -F 'reads=15 maintenance=drained batch=pending-to-complete run=not_sent downloads=4 denied=1 output=unchanged' "$work/$stage.txt"
  grep -F -- '--- PASS: TestAuditDrainedInventoryReads ' "$work/$stage.txt"
done
~~~
