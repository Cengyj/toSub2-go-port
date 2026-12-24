# 在当前工作树复现架构诊断

与 [诊断结论](review.md) 和 [原始读数](measurements.txt) 配套。以下均在仓库根目录执行。Go 的 `-overlay` 只把临时测试文件映射进本次构建，不向业务目录写文件。代码使用 2026-12-16 工作树已有的测试辅助函数。复测其他版本时先核对函数、断言及响应契约。

## 1. 现有基准和验证

本次环境为原生 macOS arm64、Go 1.27.4，项目含一个独立的嵌套 Go 模块。基准独占运行。短轮查询仅用于定位热点，将要用于验收时扩大样本。时间以各轮输出的 `p95-ns` 为准，`ns/op` 是基准框架的每次平均耗时。

```sh
go version
go env GOOS GOARCH CGO_ENABLED
go test -mod=readonly -run '^$' -bench '^BenchmarkLocalRunHistoryPage$/^rows-10000$' -benchmem -benchtime=40x -count=5 ./internal/replenish
go test -mod=readonly -run '^$' -bench '^BenchmarkRunHistoryPaths$/^rows-10000$/^(direct|child|miss|deep)$' -benchmem -benchtime=15x -count=5 ./internal/replenish
```

以下是 A 组定向检查的复跑命令。B 组按 [提示词](prompt.md) 的竞态命令增加三项回收站用例，另外带上 `-json` 统计。使用 `-json` 记录测试事件。按包和顶层测试名称统计 `pass`、`fail` 和 `skip`，避免把子用例或整包结果算作额外用例。Chrome 路径请按本机调整。

```sh
go test -race -count=1 -json -timeout=10m -run '^Test(RunHistory|RunCommit|ReadWithInfo|PublicInventoryList|Metadata(Block|Commit|Projection|Log)|RestoreV2|RestoreFailureSurvives|RestoreUncertainty|RestoreChecksEvery|JSONUpdate|AtomicTemporaryFile|Shutdown|Maintenance|OfflineMaintenance|PublicAccounts|AccountSnapshots|AccountSelectionCompact|Frontend(AccountRowLocal|AccountPolling|Polling|Maintenance)|ConsoleClose)' ./internal/replenish ./internal/jobs ./internal/console ./internal/store ./internal/inventory ./internal/maintenance
go vet ./...
gofmt -l cmd internal scripts docs/pure-go-runtime/engine-probe
go run ./cmd/build-web -check
diff -qr web/dist cmd/tosub2/web/dist
git diff --check
git diff --cached --check
(cd docs/pure-go-runtime/engine-probe && GOTOOLCHAIN=local go test -mod=readonly -count=1 ./... && GOTOOLCHAIN=local go vet -mod=readonly ./...)
browser='/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'
go test -count=1 -json -timeout=5m -run '^TestFrontendLocalReadTimingInBrowser$' ./internal/console -args -upload-browser "$browser"
```

## 2. 四项独立探针

需要本地 Go 工具链、Python 3 和临时目录空间。浏览器步骤另需 Chrome。下面整段可一次复制。默认顺序执行四项。也可先执行 `export ARCH_CASE=tie` 只跑反例，或选 `limit`、`merge`、`idle`、`all`。非默认 Chrome 路径通过环境变量 `ARCH_BROWSER` 指定。

| 探针 | 用途与读法 |
| --- | --- |
| `limit` | 在现有首页基准中只替换规模列表，比较 16,384 与 16,385 条。它不修改索引上限。 |
| `merge` | 两个目标交错且时间唯一。每轮 40 对，交替先后顺序，校验每次返回的 15 条记录和总数。两次独立读取仅为探索原型。 |
| `tie` | 使用现有 `TestRunHistoryEqualTimes` 的 56 条样本。先断言当前实现与完整扫描相同，再报告简单拼页有多少位置变化及多少旧页记录缺席。**测试通过只代表诊断完成**，差异数非零即否定拼页方案。 |
| `idle` | Chrome 挂载真正的 App，模拟启动能力、设置和库存。只有账号列表交给本地 Go 处理器。首次连接与总数就绪后计 10 秒虚拟时间，独立运行三次，记录 GET 数及响应正文字节。拒绝应用的非 GET 请求。浏览器回传结果的 `/capture` 仅属于测试工具。 |

```sh
sh <<'ARCH_PROBES'
set -eu
mode=${ARCH_CASE:-all}
browser=${ARCH_BROWSER:-/Applications/Google Chrome.app/Contents/MacOS/Google Chrome}
case "$mode" in
  all|limit|merge|tie|idle) ;;
  *) echo "ARCH_CASE must be all, limit, merge, tie or idle" >&2; exit 2 ;;
esac
work=$(mktemp -d "${TMPDIR:-/tmp}/tosub2-arch-probes.XXXXXXXX")
cleanup_arch_probes() {
  for name in merged_test.go tie_test.go idle_test.go rows_test.go overlay.json; do
    if [ -f "$work/$name" ]; then rm "$work/$name"; fi
  done
  rmdir "$work"
}
trap cleanup_arch_probes EXIT
cat > "$work/merged_test.go" <<'MERGED_GO'
package replenish

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"sort"
	"testing"
	"time"
)

func TestLocalMergedReadExperiment(t *testing.T) {
	const n, size = 16385, 15
	s := historyService(t, t.TempDir())
	for _, target := range []string{"cpa", "sub2api"} {
		if err := os.MkdirAll(s.runDir(target), 0700); err != nil {
			t.Fatal(err)
		}
	}
	row := func(i int) Run {
		r := historyRun(i)
		if i%2 == 0 {
			r.Target = "cpa"
		}
		return r
	}
	for i := range n {
		r := row(i)
		data, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(s.runPath(r.Target, r.OperationID), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	want := make([]Run, size)
	for i := range want {
		want[i] = row(n - 1 - i)
	}
	sample := func(split bool) int64 {
		start := time.Now()
		var rows []Run
		var total int
		if !split {
			var err error
			rows, total, err = s.Runs("", "", 1, size)
			if err != nil {
				t.Fatal(err)
			}
		} else {
			for _, target := range []string{"cpa", "sub2api"} {
				page, count, err := s.Runs(target, "", 1, size)
				if err != nil {
					t.Fatal(err)
				}
				total += count
				rows = append(rows, page...)
			}
			sort.Slice(rows, func(i, j int) bool { return rows[i].At.After(rows[j].At) })
			rows = rows[:size]
		}
		ns := time.Since(start).Nanoseconds()
		if total != n || !reflect.DeepEqual(rows, want) {
			t.Fatal("mismatched page or count")
		}
		return ns
	}
	sample(false)
	sample(true)
	for round := range 5 {
		var current, split []int64
		for i := range 40 {
			if (i+round)%2 == 0 {
				current = append(current, sample(false))
				split = append(split, sample(true))
			} else {
				split = append(split, sample(true))
				current = append(current, sample(false))
			}
		}
		slices.Sort(current)
		slices.Sort(split)
		t.Logf("round=%d n=40 current_p50_ns=%d current_p95_ns=%d split_p50_ns=%d split_p95_ns=%d", round+1, current[20], current[37], split[20], split[37])
	}
}
MERGED_GO
cat > "$work/tie_test.go" <<'TIE_GO'
package replenish

import (
	"reflect"
	"sort"
	"testing"
)

func TestLocalMergedReadTies(t *testing.T) {
	s := historyService(t, t.TempDir())
	for i := range 56 {
		r := historyRun(i)
		if i%3 == 0 {
			r.Target = "cpa"
		}
		r.At = historyRun(i % 4).At
		writeHistoryRun(t, s, r)
	}
	want := fullHistory(t, s, "", "")
	got, n, err := s.Runs("", "", 1, 15)
	if err != nil || n != len(want) || !reflect.DeepEqual(got, want[:15]) {
		t.Fatal("baseline disagrees with oracle")
	}
	var split []Run
	var count int
	for _, target := range []string{"cpa", "sub2api"} {
		rows, total, err := s.Runs(target, "", 1, 15)
		if err != nil {
			t.Fatal(err)
		}
		split = append(split, rows...)
		count += total
	}
	if count != n {
		t.Fatal("wrong total")
	}
	sort.Slice(split, func(i, j int) bool { return split[i].At.After(split[j].At) })
	split = split[:15]
	differences, absent := 0, 0
	for i, r := range got {
		if r.OperationID != split[i].OperationID || r.Target != split[i].Target {
			if differences == 0 {
				t.Logf("first different position=%d current=%s/%s split=%s/%s", i+1, r.Target, r.OperationID, split[i].Target, split[i].OperationID)
			}
			differences++
		}
		found := false
		for _, q := range split {
			if r.OperationID == q.OperationID && r.Target == q.Target {
				found = true
				break
			}
		}
		if !found {
			absent++
		}
	}
	t.Logf("total=%d different_positions=%d current_page_rows_absent_from_split=%d", count, differences, absent)
}
TIE_GO
cat > "$work/idle_test.go" <<'IDLE_GO'
package console

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestLocalAccountReadsWhileInventoryVisible(t *testing.T) {
	s := localReadConsole(t, 0, 1000)
	h := s.Handler()
	web, err := filepath.Abs("../../web")
	if err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(t.TempDir(), "probe.jsx")
	js := fmt.Sprintf(`
import React from "react";
import {createRoot} from "react-dom/client";
import {App} from %q;
import {ConfirmationProvider} from %q;
const nativeFetch=window.fetch.bind(window);
const delay=ms=>new Promise(resolve=>setTimeout(resolve,ms));
const json=x=>new Response(JSON.stringify(x),{headers:{"Content-Type":"application/json","Cache-Control":"no-store"}});
let rejected=0;
window.fetch=async (req,opts={})=>{
 const url=new URL(req,location.href);
 if(url.origin!==location.origin || (opts.method||"GET")!=="GET" || !url.pathname.startsWith("/api/")) {
   rejected++;
   throw new Error("unexpected request");
 }
 if(url.pathname==="/api/bootstrap")return json({token:"synthetic-token",features:{credentialInventory:true,protectedIntegrationSettings:true}});
 if(url.pathname.startsWith("/api/integration-settings/"))return json({version:1,scope:url.pathname.split("/").pop(),revision:0,config:null,credentialPersistence:"secure",verified:false,applied:false});
 if(url.pathname==="/api/jobs")return nativeFetch(req,opts);
 if(url.pathname==="/api/inventory/items")return json({items:[],counts:{},total:0,page:1,pageSize:25});
 return json({});
};
const ready=()=>location.hash==="#inventory" && !document.hidden && navigator.onLine
 && document.querySelector('.inventory-page section[aria-label="库存"]')?.getClientRects().length
 && document.querySelector('.connection-status.connected')
 && document.querySelector('.nav-count')?.textContent.trim()==="1000";
async function run() {
 const root=createRoot(document.querySelector("#root"));
 root.render(<ConfirmationProvider><App/></ConfirmationProvider>);
 for(let n=0;n<250 && !ready();n++)await delay(20);
 if(!ready())throw new Error("inventory or shell not ready");
 const start=await nativeFetch("/fixture/counts?phase=start");
 if(!start.ok)throw new Error("start failed");
 await delay(10000);
 const stop=await nativeFetch("/fixture/counts?phase=stop");
 if(!stop.ok || !ready() || rejected)throw new Error("stop="+stop.ok+" ready="+!!ready()+" rejected="+rejected);
 root.unmount();
}
const finish=v=>nativeFetch("/capture",{method:"POST",body:JSON.stringify(v)});
run().then(()=>finish({ok:true}),err=>finish({ok:false,error:err.message.slice(0,120)}));
`, filepath.Join(web, "src/app.jsx"), filepath.Join(web, "src/components/ui.jsx"))
	if err := os.WriteFile(entry, []byte(js), 0600); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(filepath.Join(web, "test"), entry)
	if err != nil {
		t.Fatal(err)
	}
	assets := inventoryBrowserAssets(t, filepath.ToSlash(rel))
	var mu sync.Mutex
	active, started, stopped := false, false, false
	calls, bodyBytes, other := 0, 0, 0
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/fixture/counts" {
			mu.Lock()
			defer mu.Unlock()
			switch r.URL.Query().Get("phase") {
			case "start":
				active = true
				started = true
			case "stop":
				active = false
				stopped = true
			default:
				other++
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/api/jobs" || r.URL.Query().Get("selection") != "compact" || r.URL.Query().Get("page") != "1" {
			mu.Lock()
			other++
			mu.Unlock()
			http.NotFound(w, r)
			return
		}
		out := httptest.NewRecorder()
		h.ServeHTTP(out, r)
		mu.Lock()
		if out.Code != http.StatusOK || out.Header().Get("Cache-Control") != "no-store" {
			other++
		}
		if active {
			calls++
			bodyBytes += out.Body.Len()
		}
		mu.Unlock()
		for k, v := range out.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(out.Code)
		_, _ = w.Write(out.Body.Bytes())
	})
	inventoryBrowserScenarioWithBudget(t, assets, 1280, "light", handler, 22000)
	mu.Lock()
	defer mu.Unlock()
	if !started || !stopped || active || other != 0 {
		t.Fatalf("invalid observation: start=%v stop=%v active=%v unexpected=%d", started, stopped, active, other)
	}
	t.Logf("inventory after initial sync: virtual_window_ms=10000 compact_jobs_gets=%d body_bytes=%d", calls, bodyBytes)
}
IDLE_GO
arch_probe_overlay() {
  python3 - "$1" "$work/$2" "$work/overlay.json" <<'OVERLAY_PY'
from pathlib import Path
import json, sys
src, temp, overlay = map(Path, sys.argv[1:])
assert src.parent.is_dir() and temp.is_file()
if src.name != 'run_history_benchmark_test.go' and src.exists():
    sys.exit('Real test file already exists. Choose another virtual file name.')
overlay.write_text(json.dumps({'Replace': {str(src.absolute()): str(temp.absolute())}}))
OVERLAY_PY
}
if [ "$mode" = all ] || [ "$mode" = limit ]; then
  src=internal/replenish/run_history_benchmark_test.go
  python3 - "$src" "$work/rows_test.go" <<'LIMIT_PY'
from pathlib import Path
import sys
s = Path(sys.argv[1]).read_text()
old = '[]int{100, 1000, 10000}'
if s.count(old) != 1:
    sys.exit('Benchmark layout changed. Recheck the fixture before running.')
Path(sys.argv[2]).write_text(s.replace(old, '[]int{16384, 16385}'))
LIMIT_PY
  arch_probe_overlay "$src" rows_test.go
  go test -mod=readonly -overlay="$work/overlay.json" -run '^$' -bench '^BenchmarkLocalRunHistoryPage$' \
    -benchmem -benchtime=40x -count=5 -timeout=15m ./internal/replenish
fi
if [ "$mode" = all ] || [ "$mode" = merge ]; then
  arch_probe_overlay internal/replenish/local_merged_read_experiment_test.go merged_test.go
  go test -mod=readonly -overlay="$work/overlay.json" -count=1 -v -timeout=15m \
    -run '^TestLocalMergedReadExperiment$' ./internal/replenish
fi
if [ "$mode" = all ] || [ "$mode" = tie ]; then
  arch_probe_overlay internal/replenish/local_merged_read_tie_test.go tie_test.go
  go test -mod=readonly -overlay="$work/overlay.json" -count=1 -v -timeout=2m \
    -run '^TestLocalMergedReadTies$' ./internal/replenish
fi
if [ "$mode" = all ] || [ "$mode" = idle ]; then
  if [ ! -x "$browser" ]; then echo "Set ARCH_BROWSER to a Chrome executable" >&2; exit 2; fi
  arch_probe_overlay internal/console/local_idle_account_read_test.go idle_test.go
  go test -mod=readonly -overlay="$work/overlay.json" -count=3 -v -timeout=5m \
    -run '^TestLocalAccountReadsWhileInventoryVisible$' ./internal/console -args -upload-browser "$browser"
fi
ARCH_PROBES
```

## 3. 如何解释结果

- `limit` 和 `merge` 的 P95 取排序后下标 `floor((n−1)×0.95)`。每轮 40 次时取下标 37，五轮再取中位数。`merge` 的计时包含两次查询、连接切片、排序和截取，结果比对在计时之后。原生基准沿用原有校验位置。两类夹具各自在组内比较。
- `idle` 统计服务端为 `GET /api/jobs?selection=compact&page=1` 生成的成功正文，不含请求、响应头和传输层。虚拟时钟只用于计数。浏览器闭环启动时使用模拟的受保护配置能力，避免触发旧配置路径的启动提交。无真实账户、外部服务或个人浏览器资料。
- 这些脚本用于复现旧行为。正式改造后，在保持上面基线的同时，另建覆盖新摘要、替代请求和全部消费者的测试。验证数据变动可见、断线恢复和切回页面，禁止仅让旧路由的计数变为零便宣称达标。
- 若旧原型意外变为等价，先核对工具链、排序器和数据分布。不同 Go 版本对无稳定性保证的排序可能表现不同。验收依据始终是同环境的权威路径和完整行为测试。
