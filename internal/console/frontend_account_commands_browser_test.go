package console

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/evanw/esbuild/pkg/api"

	"tosub2-go-port/internal/replenish"
)

// Actual App/React lifecycles and DOM interactions, with loopback-only API
// fixtures. The exported connection hook is wrapped solely to deliver synthetic
// token generations; no account-command state or handlers are injected.
func TestFrontendAccountCommandsInBrowser(t *testing.T) {
	if *uploadBrowser == "" {
		t.Skip("opt-in real browser requires -upload-browser")
	}
	if !filepath.IsAbs(*uploadBrowser) {
		t.Fatal("browser path must be absolute")
	}
	web, err := filepath.Abs("../../web")
	if err != nil {
		t.Fatal(err)
	}
	alias := map[string]string{"react": "react/react.production.js", "react-dom": "react-dom/react-dom.production.js", "react-dom/client": "react-dom/react-dom-client.production.js", "lucide-react": "lucide-react/index.js", "scheduler": "scheduler/scheduler.production.js"}
	for name, path := range alias {
		alias[name] = filepath.Join(web, "vendor", path)
	}
	connection := filepath.Join(web, "src/hooks/consoleConnection.js")
	plugin := api.Plugin{Name: "synthetic-connection-generation", Setup: func(build api.PluginBuild) {
		build.OnResolve(api.OnResolveOptions{Filter: `/hooks/consoleConnection\.js$`}, func(args api.OnResolveArgs) (api.OnResolveResult, error) {
			if args.Namespace == "synthetic-connection" {
				return api.OnResolveResult{Path: connection}, nil
			}
			return api.OnResolveResult{Path: connection, Namespace: "synthetic-connection"}, nil
		})
		build.OnLoad(api.OnLoadOptions{Filter: ".*", Namespace: "synthetic-connection"}, func(args api.OnLoadArgs) (api.OnLoadResult, error) {
			source := fmt.Sprintf(`import {useEffect} from "react";import {useConsoleConnection as actual} from %q;
export function useConsoleConnection(){const state=actual();useEffect(()=>{const change=event=>state.setToken(event.detail);window.addEventListener("synthetic-console-token",change);return()=>window.removeEventListener("synthetic-console-token",change)},[state.setToken]);useEffect(()=>{document.documentElement.dataset.connectionGeneration=state.token},[state.token]);return state}`, connection)
			return api.OnLoadResult{Contents: &source, Loader: api.LoaderJS, ResolveDir: web}, nil
		})
	}}
	built := api.Build(api.BuildOptions{AbsWorkingDir: web, Stdin: &api.StdinOptions{Contents: accountCommandBrowserDriver, ResolveDir: web, Loader: api.LoaderJSX}, Bundle: true, Alias: alias, Plugins: []api.Plugin{plugin}, Outfile: "app.js", Write: false, Define: map[string]string{"process.env.NODE_ENV": `"production"`}, LogLevel: api.LogLevelSilent})
	if len(built.Errors) != 0 {
		t.Fatal("could not bundle production account commands", built.Errors)
	}
	assets := map[string][]byte{}
	for _, output := range built.OutputFiles {
		assets[filepath.Base(output.Path)] = output.Contents
	}
	for _, test := range []struct {
		width int
		theme string
	}{{1440, "light"}, {1280, "dark"}, {390, "dark"}, {320, "light"}} {
		t.Run(fmt.Sprintf("%d/%s", test.width, test.theme), func(t *testing.T) {
			for _, scenario := range []string{"commands", "navigation", "stop"} {
				t.Run(scenario, func(t *testing.T) {
					verifyAccountCommandsBrowser(t, assets, test.width, test.theme, scenario)
				})
			}
		})
	}
}

func verifyAccountCommandsBrowser(t *testing.T, assets map[string][]byte, width int, theme, scenario string) {
	t.Helper()
	var mu sync.Mutex
	counts := map[string]int{}
	var unexpected []string
	result := make(chan struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}, 1)
	jobs := []accountSelection{}
	for _, id := range []string{"first", "second"} {
		account := browserCompletedAccount(id, id+"@example.invalid")
		account.CanForceRelogin, account.CanResetTOTP = true, true
		jobs = append(jobs, account)
	}
	page := browserCompletedAccountPage(jobs)
	// A queued history entry absent from the representative rows is stoppable.
	page["cancellation"] = map[string]any{"count": 1, "version": "hidden-queue"}
	monitor := newManualInventoryTestServer(t)
	monitorState := frontendRequest(monitor, http.MethodGet, "/api/pool-monitor", nil, monitor.token)
	if monitorState.Code != http.StatusOK {
		t.Fatal("missing v3 policy", monitorState.Code)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; connect-src 'self'; style-src 'self' 'unsafe-inline'")
		if r.Method == "GET" {
			switch r.URL.Path {
			case "/":
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><iframe title="Synthetic console" style="border:0;width:%dpx;height:844px" src="/app?width=%d&amp;theme=%s&amp;scenario=%s"></iframe>`, width, width, theme, scenario)
				return
			case "/app":
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				io.WriteString(w, `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><link rel="stylesheet" href="/app.css"></head><body><div id="root"></div><script src="/app.js"></script></body></html>`)
				return
			case "/app.js", "/app.css":
				w.Header().Set("Content-Type", map[string]string{"/app.js": "text/javascript", "/app.css": "text/css"}[r.URL.Path])
				w.Write(assets[strings.TrimPrefix(r.URL.Path, "/")])
				return
			case "/favicon.ico":
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		write := func(value any) { _ = json.NewEncoder(w).Encode(value) }
		switch r.Method + " " + r.URL.Path {
		case "GET /api/bootstrap":
			write(map[string]any{"token": "A", "features": map[string]bool{"sub2apiUpload": true, "bulkActions": true, "forceRelogin": true, "reloginAutoUpload": true, "totpReset": true, "cancelAll": true, "credentialInventory": true}})
		case "GET /api/inventory/items":
			write(map[string]any{"items": []any{}, "total": 0, "counts": map[string]int{}, "page": 1, "pageSize": 25})
		case "GET /api/pool-monitor":
			write(json.RawMessage(monitorState.Body.Bytes()))
		case "GET /api/inventory/targets/cpa", "GET /api/inventory/targets/sub2api":
			write(replenish.Status{Policy: replenish.DefaultPolicy()})
		case "GET /api/jobs":
			write(page)
		case "GET /api/account-insights/settings":
			write(map[string]any{"schemaVersion": 1, "enabled": false, "automatic": false, "intervalMinutes": 5, "revision": 1, "includeResetCredits": false, "excludedAccountIds": []string{}})
		case "GET /api/account-insights":
			write(map[string]any{"snapshots": map[string]any{}})
		case "GET /api/account-insights/status":
			aggregate := map[string]int{"total": 0, "eligible": 0, "queued": 0, "active": 0, "coolingDown": 0, "unavailable": 0, "retryAfterSeconds": 0}
			write(map[string]any{"enabled": false, "automatic": false, "refreshAvailable": true, "refresh": aggregate, "selection": aggregate})
		case "GET /api/integration-settings/mail", "GET /api/integration-settings/sms", "GET /api/integration-settings/proxy", "GET /api/integration-settings/sub2api":
			if scenario == "navigation" && r.URL.Path == "/api/integration-settings/mail" {
				w.WriteHeader(http.StatusBadRequest)
				write(map[string]string{"error": "合成邮件配置读取失败"})
				return
			}
			write(browserConnectionSnapshot(r.URL.Path))
		case "POST /api/jobs/first/setup-2fa":
			var body struct {
				Reset  bool   `json:"resetTotp"`
				Intent string `json:"totpIntentId"`
			}
			mu.Lock()
			counts["totp"]++
			number := counts["totp"]
			if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&body) != nil || !body.Reset || body.Intent == "" || r.Header.Get("x-console-token") != "A" || r.Header.Get("X-Account-Version") != "seen-first" {
				unexpected = append(unexpected, "invalid single TOTP request")
			}
			mu.Unlock()
			outcome := "unknown"
			if scenario == "navigation" {
				if number == 3 {
					w.WriteHeader(http.StatusConflict)
					write(map[string]string{"error": "合成账号已有进行中的 2FA 操作"})
					return
				}
				outcome = "queued"
			}
			write(map[string]any{"job": jobs[0], "outcome": outcome})
		case "POST /api/jobs/cancel-all":
			mu.Lock()
			counts["cancel"]++
			if r.Header.Get("X-Account-Cancellation-Version") != "hidden-queue" {
				unexpected = append(unexpected, "missing cancellation scope")
			}
			mu.Unlock()
			if scenario == "stop" {
				write(map[string]any{"canceled": 1, "cancellationVersion": "hidden-queue"})
			} else {
				write(map[string]any{"canceled": 1, "cancellationVersion": "hidden-queue", "outcome": "unknown"})
			}
		case "POST /api/jobs/relogin-batch", "POST /api/sub2api/upload", "POST /api/jobs/batch":
			kind := map[string]string{"/api/jobs/relogin-batch": "relogin", "/api/sub2api/upload": "upload", "/api/jobs/batch": "import"}[r.URL.Path]
			var body struct {
				Versions           map[string]string       `json:"accountVersions"`
				IDs                []string                `json:"ids"`
				Accounts           accountCommandSelection `json:"accounts"`
				Text               string                  `json:"text"`
				UploadAfterRelogin bool                    `json:"uploadAfterRelogin"`
			}
			if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&body) != nil || kind == "upload" && (len(body.Accounts) != 2 || r.Header.Get("X-Sub2API-Revision") != "1") || r.Header.Get("x-console-token") != "A" || kind != "import" && strings.Join(body.IDs, ",") != "first,second" && strings.Join(body.IDs, ",") != "second,first" {
				mu.Lock()
				unexpected = append(unexpected, "wrong request scope/token: "+kind)
				mu.Unlock()
				w.WriteHeader(http.StatusBadRequest)
				write(map[string]string{"error": "invalid synthetic request"})
				return
			}
			mu.Lock()
			if kind == "upload" {
				for i, row := range body.Accounts {
					if row.ID != body.IDs[i] || string(row.AccountVersion) != "seen-"+row.ID {
						unexpected = append(unexpected, "unverified upload selection")
					}
				}
			}
			if kind == "relogin" && !maps.Equal(body.Versions, map[string]string{"first": "seen-first", "second": "seen-second"}) {
				unexpected = append(unexpected, "incomplete account operation versions")
			}
			counts[kind]++
			n := counts[kind]
			if kind == "relogin" && n == 1 && (!body.UploadAfterRelogin || r.Header.Get("X-Sub2API-Revision") != "1") {
				unexpected = append(unexpected, "missing confirmed relogin upload or connection revision")
			}
			mu.Unlock()
			switch kind {
			case "relogin":
				if n == 1 {
					write(map[string]any{"ok": false, "outcome": "partial", "selected": 2, "queued": 1, "skipped": 0, "failed": 0, "unknown": 1, "uncertain": true, "jobs": jobs[:1], "failures": []map[string]any{{"id": "second", "uncertain": true, "error": "合成受理结果未知"}}})
				} else if n == 2 {
					write(map[string]any{"ok": true, "outcome": "queued", "selected": 2, "queued": 2, "skipped": 0, "failed": 0, "unknown": 0, "uncertain": false, "failures": []any{}, "jobs": jobs})
				} else {
					write(map[string]any{"ok": true, "outcome": "queued", "selected": 2, "queued": 2, "skipped": 0, "failed": 0, "unknown": 0, "uncertain": false, "failures": []any{}, "jobs": []map[string]any{{"id": "foreign"}, {"id": "second"}}})
				}
			case "upload":
				if n == 1 {
					write(map[string]any{"ok": true, "selected": 2, "uploaded": 2, "skipped": 0, "result": map[string]int{"created": 0, "updated": 2, "success": 2}})
				} else {
					write(map[string]any{"ok": false, "outcome": "partial", "uncertain": true, "selected": 2, "uploaded": 2, "skipped": 0, "result": map[string]int{"created": 1, "updated": 0, "success": 1, "unknown": 1}})
				}
			case "import":
				if body.Text != "new@example.invalid----  private password  \nnext@example.invalid" {
					mu.Lock()
					unexpected = append(unexpected, "import trimmed password whitespace")
					mu.Unlock()
				}
				w.WriteHeader(http.StatusConflict)
				write(map[string]any{"ok": false, "outcome": "partial", "selected": 2, "completed": 1, "created": 1, "updated": 0, "failed": 0, "unknown": 1, "unprocessed": 0, "uncertain": true, "jobs": []map[string]any{{"id": "new", "email": "new@example.invalid", "status": "imported"}}, "error": "已保存 1 条；另 1 条保存结果待核实"})
			}
		case "GET /ledger":
			mu.Lock()
			write(counts)
			mu.Unlock()
		case "POST /capture":
			var receipt struct {
				OK    bool   `json:"ok"`
				Error string `json:"error"`
			}
			if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&receipt) == nil {
				select {
				case result <- receipt:
				default:
				}
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			mu.Lock()
			unexpected = append(unexpected, r.Method+" "+r.URL.Path)
			mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			write(map[string]string{"error": "unexpected fixture route"})
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, *uploadBrowser, "--headless", "--no-first-run", "--no-default-browser-check", "--disable-sync", "--disable-extensions", "--disable-background-networking", "--disable-component-update", "--password-store=basic", "--use-mock-keychain", "--proxy-server=http://127.0.0.1:9", "--proxy-bypass-list=127.0.0.1", "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1, EXCLUDE localhost", "--user-data-dir="+t.TempDir(), "--window-size=1600,1000", "--dump-dom", "--virtual-time-budget=15000", server.URL)
	if err := runFrontendBrowserCommand(cmd); err != nil {
		t.Fatal("isolated Chromium failed", err)
	}
	select {
	case receipt := <-result:
		if !receipt.OK {
			t.Fatal("production account commands:", receipt.Error)
		}
	default:
		t.Fatal("browser did not finish account command checks")
	}
	mu.Lock()
	defer mu.Unlock()
	expected := map[string]int{"relogin": 3, "upload": 2, "import": 1, "totp": 1, "cancel": 1}
	if scenario == "navigation" {
		expected = map[string]int{"totp": 3, "cancel": 1}
	} else if scenario == "stop" {
		expected = map[string]int{"cancel": 1}
	}
	if len(unexpected) > 0 || !maps.Equal(counts, expected) {
		t.Fatalf("unexpected requests or mutation replay: counts=%v, unexpected=%v", counts, unexpected)
	}
}

const accountCommandBrowserDriver = `
const params=new URLSearchParams(location.search);
localStorage.setItem("tosub2.console.theme",params.get("theme"));location.hash="accounts";
// Delay receipt delivery after draining the real loopback response. Holding an
// open network request stalls Chromium's virtual clock, preventing UI timers.
const rawFetch=window.fetch.bind(window),responseCounts={},held=new Map();
const delayedReceipts = new Map([["/api/jobs/relogin-batch", ["relogin", 2]], ["/api/sub2api/upload", ["upload", 1]]]);
if (params.get("scenario") === "navigation") {
 delayedReceipts.set("/api/jobs/first/setup-2fa", ["totp", 2, 3]);
 delayedReceipts.set("/api/jobs/cancel-all", ["cancel", 1]);
}
window.fetch=async (url,options)=>{
 const response=await rawFetch(url,options),delay=delayedReceipts.get(url);
 if (delay) {
   const [kind, ...occurrences] = delay;
   responseCounts[kind] = (responseCounts[kind] || 0) + 1;
   if (occurrences.includes(responseCounts[kind])) {
     const body = await response.json();
     Object.defineProperty(response, "json", {value: () => new Promise(resolve => held.set(kind, () => resolve(body)))});
   }
 }
 return response;
};
async function release(kind){await waitFor(()=>held.get(kind),"delayed receipt missing: "+kind);held.get(kind)();held.delete(kind)}
const sleep=()=>new Promise(resolve=>setTimeout(resolve,25));
const require=(condition,message)=>{if(!condition)throw new Error(message)};
const one=selector=>document.querySelector(selector),button=label=>[...document.querySelectorAll("button")].find(node=>node.textContent.trim()===label);
const selected=id=>one('input[aria-label="选择 '+id+'@example.invalid"]');
const dialog=()=>one('[role="dialog"][aria-labelledby="relogin-action-title"]');
async function waitFor(test,message){for(let i=0;i<200;i++){const value=await test();if(value)return value;await sleep();}throw new Error(message)}
async function ledger(kind,count){await waitFor(async()=>{const value=await fetch("/ledger").then(response=>response.json());return value[kind]===count},"mutation count differs: "+kind)}
async function openRelogin(){const trigger=button("重登授权");trigger.focus();trigger.click();await waitFor(dialog,"relogin dialog missing");const rect=dialog().getBoundingClientRect();require(rect.left>=0&&rect.right<=innerWidth+1,"relogin dialog overflows viewport");require(document.documentElement.dataset.theme===params.get("theme"),"theme lost");return trigger}
async function submitRelogin(){const submit=dialog().querySelector('button[type="submit"]');submit.click();submit.click();await sleep()}
async function setToken(token){window.dispatchEvent(new CustomEvent("synthetic-console-token",{detail:token}));await waitFor(()=>document.documentElement.dataset.connectionGeneration===token,"token generation did not render")}
const totpDialog=()=>one('[role="dialog"][aria-labelledby="totp-action-title"]');
async function submitTotp() {
 one('button[aria-label="重置 2FA first@example.invalid"]').click();
 const modal = await waitFor(totpDialog, "single TOTP dialog missing");
 const submit = modal.querySelector('button[type="submit"]');
 submit.click();
 submit.click();
}
async function submitCancelAll() {
 one('button[aria-label="打开其他批量操作菜单"]').click();
 (await waitFor(()=>button("停止全部"), "global cancellation entry missing")).click();
 await waitFor(()=>one('[aria-labelledby="confirmation-title"]'), "cancel confirmation missing");
 button("确认执行").click();
}
const visible = element => element?.checkVisibility();
const feedback = (role, message) => [...document.querySelectorAll('[role="'+role+'"]')].find(node=>visible(node) && node.innerText.includes(message));
async function openPage(label) {
 if (innerWidth <= 768) {
   one('button[aria-label="切换导航菜单"]').click();
   await waitFor(()=>one('#main-navigation[aria-modal="true"]'), "mobile navigation did not open");
 }
 one('#main-navigation button[title="'+label+'"]').click();
 await waitFor(()=>one('.topbar h1').innerText === label || button("放弃更改并离开"), "navigation did not settle");
 if (button("放弃更改并离开")) button("放弃更改并离开").click();
 await waitFor(()=>one('.topbar h1').innerText === label, "failed to switch to " + label);
}
async function checkNavigationFeedback() {
 const receipt = "已加入 1 个账号的 2FA 流程";
 const preferenceWarning = "浏览器未能记住本次选择";
 const mailError = "合成邮件配置读取失败";
 const themeWarning = "主题已在本页生效，但浏览器未能保存";
 const commandError = "操作回执不完整";

 await submitTotp();
 await waitFor(()=>feedback("status", receipt), "accepted TOTP not acknowledged on accounts");
 require(!feedback("alert", mailError), "background mail error leaked into accounts");
 await openPage("号池监控");
 await waitFor(()=>one('.monitor-inventory-workspace'), "inventory did not load");
 require(!feedback("status", receipt), "completed TOTP receipt leaked into inventory");
 await openPage("账号管理");
 require(feedback("status", receipt), "original TOTP receipt missing when returning to accounts");
 feedback("status", receipt).querySelector('button').click();
 await waitFor(()=>!feedback("status", receipt), "TOTP receipt was not dismissed");

 await submitTotp();
 await waitFor(()=>held.has("totp"), "second TOTP response was not held");
 // During modal submission a browser history/address change can still switch routes.
 location.hash = "monitor";
 await waitFor(()=>one('.monitor-inventory-workspace'), "inventory stock did not load during TOTP submission");
 require(!visible(totpDialog()), "pending account dialog covers inventory");
 location.hash = "monitor";
 await waitFor(()=>one('.monitor-inventory-workspace'), "unified credential policy did not load");
 const targetGroup = await waitFor(()=>one('[role="radiogroup"][aria-label="目标服务"]'), "unified target group missing");
 require(targetGroup.querySelectorAll('input[type="radio"][name="pool-monitor-target"]').length === 2 && !one('select[aria-label="目标服务"]'), "duplicate or incomplete target controls");
 const target = await waitFor(()=>targetGroup.querySelector('input[type="radio"][name="pool-monitor-target"]:checked:enabled'), "unified target selection missing");
 target.focus();
 require(document.activeElement === target, "hidden account dialog retained keyboard focus on inventory");
 const save = Storage.prototype.setItem;
 let inventoryWrites = 0;
 Storage.prototype.setItem = function(key, value) {
   if (key === "tosub2.inventory-target-v1") inventoryWrites++;
   if (key === "tosub2.inventory-target-v1" || key === "tosub2.console.theme") throw new DOMException("Synthetic storage failure", "QuotaExceededError");
   return save.call(this, key, value);
 };
 try {
   const destination = await waitFor(()=>targetGroup.querySelector('input[type="radio"][name="pool-monitor-target"][value="sub2api"]:enabled'), "inventory destination unavailable");
   destination.focus();
   destination.click();
   await waitFor(()=>targetGroup.querySelector('input[type="radio"][name="pool-monitor-target"]:checked')?.value === "sub2api", "inventory view did not change");
   require(!inventoryWrites && !feedback("status", preferenceWarning), "browsing wrote the separate inventory preference");
   const theme = one('select[aria-label="外观主题"]');
   theme.value = "auto";
   theme.dispatchEvent(new Event("change", {bubbles:true}));
   await waitFor(()=>feedback("status", themeWarning), "global theme warning missing on inventory");
 } finally { Storage.prototype.setItem = save; }
 await release("totp");
 await waitFor(()=>!sessionStorage.getItem("tosub2.totp-intent.first"), "late TOTP receipt was not consumed");
 require(!feedback("status", preferenceWarning) && !feedback("status", receipt) && feedback("status", themeWarning), "late TOTP receipt leaked onto inventory or replaced global feedback");
 await openPage("账号管理");
 await waitFor(()=>feedback("status", receipt), "late TOTP receipt missing on accounts");
 require(!feedback("status", preferenceWarning), "inventory warning leaked into accounts");
 require(feedback("status", themeWarning), "global theme warning missing on accounts");
 await openPage("服务配置");
 const mailTab=await waitFor(()=>button("邮件 API"),"mail settings tab missing");mailTab.click();
 await waitFor(()=>feedback("alert", mailError), "private read error missing from mail editor");
 require(!feedback("status", receipt) && !feedback("status", preferenceWarning) && feedback("status", themeWarning), "settings displayed another page's receipt or hid global feedback");
 await openPage("账号管理");
 require(feedback("status", receipt) && !feedback("alert", mailError), "return from settings lost account receipt or leaked mail error");

 one('input[aria-label="选择当前页全部记录"]').click();
 await waitFor(()=>selected("first").checked && selected("second").checked, "account selection missing");
 await submitCancelAll();
 await waitFor(()=>held.has("cancel"), "cancellation response was not held");
 await openPage("号池监控");
 await release("cancel");
 // The originating account section stays mounted while hidden. Its toolbar becomes
 // available again when the pending cancellation has processed its invalid response.
 await waitFor(()=>!button("重登授权").disabled, "late cancellation error was not consumed");
 require(!feedback("alert", commandError) && !feedback("status", preferenceWarning) && feedback("status", themeWarning), "delayed account error leaked into inventory or cleared global feedback");
 await openPage("账号管理");
 await waitFor(()=>feedback("alert", commandError), "late cancellation error missing on accounts");
 require(selected("first").checked && selected("second").checked, "navigation cleared original selection");

 await submitTotp();
 await waitFor(()=>held.has("totp"), "failed TOTP response was not held");
 location.hash = "monitor";
 await waitFor(()=>one('.monitor-inventory-workspace'), "inventory did not open during rejected TOTP submission");
 await release("totp");
 await waitFor(()=>!button("重登授权").disabled, "failed TOTP response was not consumed");
 const rejection = "合成账号已有进行中的 2FA 操作";
 require(!feedback("alert", rejection), "late TOTP rejection leaked into inventory");
 await openPage("账号管理");
 await waitFor(()=>feedback("alert", rejection), "late TOTP rejection missing on accounts");
}
(async()=>{
 await import("./src/main.jsx");await waitFor(()=>selected("first"),"accounts missing");require(innerWidth===Number(params.get("width")),"wrong viewport");
 if (params.get("scenario") === "navigation") {
   await checkNavigationFeedback();
   await fetch("/capture",{method:"POST",body:JSON.stringify({ok:true})});
   return;
 }
 if (params.get("scenario") === "stop") {
   one('input[aria-label="选择当前页全部记录"]').click();
   await waitFor(()=>selected("first").checked && selected("second").checked, "initial selection missing");
   await submitCancelAll();
   await waitFor(()=>feedback("status", "已提交 1 条停止请求。执行中的任务还需等待收尾。"), "stop receipt missing");
   require(selected("first").checked && selected("second").checked, "stopping hidden work cleared other account selections");
   await fetch("/capture",{method:"POST",body:JSON.stringify({ok:true})});
   return;
 }
 one('input[aria-label="选择当前页全部记录"]').click();await sleep();await openRelogin();
 const syncOption=await waitFor(()=>dialog()?.querySelector('input[aria-label="成功后自动上传 Sub2API"]:enabled')?.closest("label"),"Sub2API relogin option unavailable");
 require(syncOption.innerText.includes("401")&&syncOption.innerText.includes("手动关闭")&&syncOption.innerText.includes("调用开关"),"relogin did not explain scheduling before submission");
 require(syncOption.scrollWidth<=syncOption.clientWidth+1&&dialog().scrollWidth<=dialog().clientWidth+1,"scheduling notice overflows the dialog");
 syncOption.click();await waitFor(()=>syncOption.querySelector("input").checked,"relogin sync not selected");
 await submitRelogin();
 await waitFor(()=>!dialog()&&document.body.textContent.includes("结果待核实"),"partial batch result not presented");require(!selected("first").checked&&selected("second").checked,"partial receipt lost an unconfirmed selection");await ledger("relogin",1);
 selected("first").click();await sleep();one('button[aria-label="上传 Sub2API"]').click();await ledger("upload",1);
 selected("first").click();await sleep();selected("first").click();await sleep();
 await release("upload");await waitFor(()=>document.body.textContent.includes("Sub2API · 同步已完成"),"upload response did not finish");require(selected("first").checked&&selected("second").checked,"upload receipt cleared new selection of the same IDs");
 await openRelogin();await submitRelogin();await ledger("relogin",2);
 await setToken("B");await waitFor(()=>!dialog(),"old generation dialog survived");await setToken("A");await openRelogin();const fresh=dialog();
 await release("relogin");await sleep();await sleep();
 require(dialog()===fresh&&selected("first").checked&&selected("second").checked,"A-B-A response closed new dialog or cleared selection");require(!fresh.querySelector('[role="alert"]'),"old response injected a new dialog error");
 document.dispatchEvent(new KeyboardEvent("keydown",{key:"Escape",bubbles:true}));await waitFor(()=>!dialog(),"Escape did not dismiss current dialog");require(document.activeElement===button("重登授权"),"dialog close did not restore focus");
 await openRelogin();await submitRelogin();await waitFor(()=>dialog()?.textContent.includes("操作回执不完整"),"foreign-ID receipt was accepted");require(selected("first").checked&&selected("second").checked,"malformed receipt cleared account selection");await ledger("relogin",3);
 dialog().querySelector('button[aria-label="关闭重登授权窗口"]').click();await waitFor(()=>!dialog(),"malformed result dialog could not close");
 one('button[aria-label="上传 Sub2API"]').click();await waitFor(()=>document.body.textContent.includes("Sub2API · 部分同步 · 结果待核实"),"HTTP200 unknown upload not visible");require(selected("first").checked&&selected("second").checked,"aggregate partial upload invented success IDs");await ledger("upload",2);
 await submitTotp();const intent=sessionStorage.getItem("tosub2.totp-intent.first");require(intent,"TOTP intent missing");
 await waitFor(()=>totpDialog()?.textContent.includes("操作回执不完整"),"explicit unknown single TOTP receipt was acknowledged");require(sessionStorage.getItem("tosub2.totp-intent.first")===intent&&selected("first").checked&&selected("second").checked,"unknown single TOTP result cleared intent or selection");await ledger("totp",1);totpDialog().querySelector('button[aria-label="关闭窗口"]').click();await waitFor(()=>!totpDialog(),"TOTP error dialog did not close");
 await submitCancelAll();
 await waitFor(()=>one('.global-error')?.textContent.includes("操作回执不完整"),"explicit unknown cancellation receipt was accepted");require(selected("first").checked&&selected("second").checked,"unknown cancellation cleared original selection");await ledger("cancel",1);
 button("批量导入").click();await waitFor(()=>one("#batch-input"),"import dialog missing");const input=one("#batch-input"),draft="new@example.invalid----  private password  \nnext@example.invalid";Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype,"value").set.call(input,draft);input.dispatchEvent(new Event("input",{bubbles:true}));await sleep();const submit=input.closest("form").querySelector('button[type="submit"]');submit.click();submit.click();
 await waitFor(()=>one('[aria-labelledby="batch-title"]')?.textContent.includes("避免重复导入"),"partial import did not retain recovery instructions");require(one("#batch-input").value===draft,"partial import lost private whitespace or draft");await ledger("import",1);
 await fetch("/capture",{method:"POST",body:JSON.stringify({ok:true})});
})().catch(async error=>{await fetch("/capture",{method:"POST",body:JSON.stringify({ok:false,error:error.message})});});
`
