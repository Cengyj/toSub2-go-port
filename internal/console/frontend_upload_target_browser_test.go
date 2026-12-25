package console

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/evanw/esbuild/pkg/api"
)

var uploadBrowser = flag.String("upload-browser", "", "opt-in: absolute Chromium path for synthetic manual-upload UI tests with a temporary profile")

const manualUploadLongEmail = "very-long-mailbox-for-the-selected-account-on-a-narrow-viewport@synthetic-domain.example.invalid"

// This test mounts the production App and drives its DOM. Only the loopback
// console API is synthetic; no fixture callback performs an upload for the App.
func TestFrontendManualUploadInBrowser(t *testing.T) {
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
	built := api.Build(api.BuildOptions{AbsWorkingDir: web, Stdin: &api.StdinOptions{Contents: manualUploadBrowserDriver, ResolveDir: web, Loader: api.LoaderJSX}, Bundle: true, Alias: alias, Outfile: "app.js", Write: false, Define: map[string]string{"process.env.NODE_ENV": `"production"`}, LogLevel: api.LogLevelSilent})
	if len(built.Errors) != 0 {
		t.Fatal("could not bundle production upload UI", built.Errors)
	}
	assets := map[string][]byte{}
	for _, output := range built.OutputFiles {
		assets[filepath.Base(output.Path)] = output.Contents
	}
	if len(assets["app.js"]) == 0 || len(assets["app.css"]) == 0 {
		t.Fatal("production UI bundle is incomplete")
	}
	for _, test := range []struct {
		width, height int
		theme         string
	}{{1440, 844, "light"}, {1140, 623, "light"}, {1140, 623, "white"}, {390, 844, "light"}, {390, 844, "dark"}, {320, 568, "dark"}} {
		t.Run(fmt.Sprintf("%dx%d/%s", test.width, test.height, test.theme), func(t *testing.T) {
			verifyManualUploadBrowser(t, assets, test.width, test.height, test.theme)
		})
	}
}

func verifyManualUploadBrowser(t *testing.T, assets map[string][]byte, width, height int, theme string) {
	t.Helper()
	type uploadRecord struct {
		Target string
		IDs    []string
	}
	var mu sync.Mutex
	var uploads []uploadRecord
	var unexpected []string
	var cpaReads int
	result := make(chan struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}, 1)
	page := browserCompletedAccountPage([]accountSelection{
		browserCompletedAccount("first", manualUploadLongEmail),
		browserCompletedAccount("second", "second@example.invalid"),
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; connect-src 'self'; style-src 'self' 'unsafe-inline'")
		if r.Method == "GET" {
			switch r.URL.Path {
			case "/":
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><iframe title="Synthetic console" style="border:0;width:%dpx;height:%dpx" src="/app?width=%d&amp;height=%d&amp;theme=%s"></iframe>`, width, height, width, height, theme)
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
			write(map[string]any{"token": "synthetic-console-token", "features": map[string]bool{"sub2apiUpload": true, "cpaUpload": true, "bulkActions": true}})
		case "GET /api/jobs":
			write(page)
		case "GET /api/cpa/settings":
			mu.Lock()
			cpaReads++
			firstRead := cpaReads == 1
			mu.Unlock()
			if firstRead {
				write(map[string]any{"baseUrl": "", "configured": false, "hasApiKey": false, "credentialPersistence": "plaintext", "revision": 0, "priority": 0, "weight": 1})
				return
			}
			write(map[string]any{"baseUrl": "https://cpa.example.invalid", "configured": true, "hasApiKey": true, "priority": 13, "weight": 27, "credentialPersistence": "plaintext", "revision": 1})
		case "GET /api/pool-monitor":
			write(map[string]any{"target": "sub2api", "enabled": false, "configured": true, "running": false, "intervalMinutes": 5, "cooldownMinutes": 5, "revision": 1})
		case "GET /api/account-insights/settings":
			write(map[string]any{"schemaVersion": 1, "enabled": false, "automatic": false, "intervalMinutes": 5, "revision": 1, "includeResetCredits": false, "excludedAccountIds": []string{}})
		case "GET /api/account-insights":
			write(map[string]any{"snapshots": map[string]any{}})
		case "GET /api/account-insights/status":
			aggregate := map[string]int{"total": 0, "eligible": 0, "queued": 0, "active": 0, "coolingDown": 0, "unavailable": 0, "retryAfterSeconds": 0}
			write(map[string]any{"enabled": false, "automatic": false, "refreshAvailable": true, "refresh": aggregate, "selection": aggregate})
		case "GET /api/integration-settings/sms", "GET /api/integration-settings/mail", "GET /api/integration-settings/proxy", "GET /api/integration-settings/sub2api":
			write(browserConnectionSnapshot(r.URL.Path))
		case "POST /api/cpa/upload", "POST /api/sub2api/upload":
			var body struct {
				IDs      []string                `json:"ids"`
				Accounts accountCommandSelection `json:"accounts"`
				Config   json.RawMessage         `json:"config"`
			}
			decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
			decoder.DisallowUnknownFields()
			if decoder.Decode(&body) != nil || len(body.IDs) == 0 || len(body.Accounts) != len(body.IDs) || r.URL.Path == "/api/cpa/upload" && (len(body.Config) != 0 || r.Header.Get("X-CPA-Revision") != "1") || r.URL.Path == "/api/sub2api/upload" && r.Header.Get("X-Sub2API-Revision") != "1" {
				mu.Lock()
				unexpected = append(unexpected, "invalid upload body")
				mu.Unlock()
				w.WriteHeader(http.StatusBadRequest)
				write(map[string]string{"error": "synthetic invalid upload body"})
				return
			}
			target := strings.Split(r.URL.Path, "/")[2]
			mu.Lock()
			for i, row := range body.Accounts {
				if row.ID != body.IDs[i] || string(row.AccountVersion) != "seen-"+row.ID {
					unexpected = append(unexpected, "unverified upload selection")
				}
			}
			uploads = append(uploads, uploadRecord{target, body.IDs})
			mu.Unlock()
			results := []map[string]string{}
			for _, id := range body.IDs {
				results = append(results, map[string]string{"id": id, "outcome": "succeeded"})
			}
			if target == "sub2api" {
				write(map[string]any{"ok": true, "uploaded": len(body.IDs), "result": map[string]int{
					"created": 1, "updated": 1, "success": 2, "restored": 1, "recovery_unconfirmed": 0,
					"scheduling_on": 0, "scheduling_off": 1,
				}})
				return
			}
			write(map[string]any{"ok": true, "outcome": "completed", "uploaded": len(body.IDs), "result": map[string]int{"created": len(body.IDs), "updated": 0, "success": len(body.IDs)}, "results": results})
		case "GET /ledger":
			mu.Lock()
			write(map[string]int{"uploads": len(uploads)})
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
	cmd := exec.CommandContext(ctx, *uploadBrowser, "--headless", "--no-first-run", "--no-default-browser-check", "--disable-sync", "--disable-extensions", "--disable-background-networking", "--disable-component-update", "--password-store=basic", "--use-mock-keychain", "--proxy-server=http://127.0.0.1:9", "--proxy-bypass-list=127.0.0.1", "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1, EXCLUDE localhost", "--user-data-dir="+t.TempDir(), "--window-size=1600,1000", "--dump-dom", "--virtual-time-budget=12000", server.URL)
	if err := runFrontendBrowserCommand(cmd); err != nil {
		t.Fatal("isolated Chromium failed", err)
	}
	select {
	case receipt := <-result:
		if !receipt.OK {
			t.Fatal("production upload UI:", receipt.Error)
		}
	default:
		t.Fatal("browser did not finish upload checks")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(unexpected) > 0 {
		t.Fatalf("unexpected fixture requests: %v", unexpected)
	}
	want := []uploadRecord{{"cpa", []string{"first"}}, {"sub2api", []string{"first", "second"}}}
	if !reflect.DeepEqual(uploads, want) {
		t.Fatal("fake console did not receive exactly the selected single CPA and batch Sub2API uploads")
	}
}

func browserConnectionSnapshot(path string) map[string]any {
	scope := strings.TrimPrefix(path, "/api/integration-settings/")
	receipt := map[string]any{"version": 1, "scope": scope, "revision": 0, "config": nil, "credentialPersistence": "plaintext", "verified": false, "applied": scope == "mail"}
	if scope == "sub2api" {
		receipt["revision"], receipt["applied"] = 1, true
		receipt["config"] = map[string]any{"baseUrl": "https://sub2.example.invalid", "adminApiKey": fixtureScopedKey, "groupIds": []string{"17"}}
	}
	return receipt
}

const manualUploadBrowserDriver = `
const params=new URLSearchParams(location.search);
const firstEmail="` + manualUploadLongEmail + `";
localStorage.setItem("tosub2.console.theme",params.get("theme"));
location.hash="accounts";
const sleep=()=>new Promise(resolve=>setTimeout(resolve,25));
const require=(condition,message)=>{if(!condition)throw new Error(message)};
const one=selector=>document.querySelector(selector);
const button=label=>[...document.querySelectorAll("button")].find(node=>node.textContent.trim()===label);
async function waitFor(test,message){for(let i=0;i<200;i++){const value=test();if(value)return value;await sleep();}throw new Error(message);}
async function ledger(expected){const value=await fetch("/ledger").then(response=>response.json());require(value.uploads===expected,"upload count changed before confirmation or repeated after completion");}
function dialog(){return one('[role="dialog"][aria-labelledby="manual-upload-title"]');}
function checkLayout() {
 const panel = dialog(), rect = panel.getBoundingClientRect();
 require(innerWidth === Number(params.get("width")) && innerHeight === Number(params.get("height")), "fixture viewport size differs");
 require(document.documentElement.dataset.theme === params.get("theme"), "requested theme was not applied");
 require(rect.left >= 0 && rect.right <= innerWidth + 1 && rect.top >= 0 && rect.bottom <= innerHeight + 1, "upload panel overflows viewport");
 require(panel.scrollWidth <= panel.clientWidth + 1, "upload panel scrolls horizontally");
 const title = document.getElementById(panel.getAttribute("aria-labelledby"));
 const summary = document.getElementById(panel.getAttribute("aria-describedby"));
 const radios = [...panel.querySelectorAll('input[type="radio"]')];
 const choices = radios.map(radio => radio.labels[0]);
 const submit = panel.querySelector('button[type="submit"]');
 require(title && summary && choices.length === 2 && choices.every(Boolean) && submit, "dialog is missing its title, summary, destinations or submit button");
 const group = radios[0].closest("fieldset");
 require(group && group.contains(radios[1]) && /推送目标\s*二选一/.test(group.querySelector("legend").innerText), "the shared destination legend is missing");
 require(choices[0].innerText.trim() === "Sub2API" && choices[1].innerText.trim() === "CPA", "destination labels should show only the service names");
 // Resolve the theme on real console controls outside the dialog so a local
 // gradient or self-consistent, separately themed palette cannot mask a regression.
 const reference = document.createElement("div");
 reference.className = "batch-dialog";
 reference.style.display = "none";
 const primary = document.createElement("button");
 primary.className = "primary-button";
 reference.append(primary);
 document.body.append(reference);
 require(getComputedStyle(panel).backgroundColor === getComputedStyle(reference).backgroundColor, "upload panel differs from the active console dialog surface");
 require(getComputedStyle(submit).backgroundColor === getComputedStyle(primary).backgroundColor &&
   getComputedStyle(submit).backgroundImage === getComputedStyle(primary).backgroundImage, "upload button differs from the active console primary action");
 reference.remove();
 const top = title.getBoundingClientRect(), footer = submit.getBoundingClientRect();
 require(top.top > rect.top && top.left > rect.left && footer.bottom < rect.bottom && footer.right < rect.right, "header or footer touches the outside of the panel");
 require(top.bottom <= choices[0].getBoundingClientRect().top && choices.every(choice => choice.getBoundingClientRect().bottom <= footer.top), "header, choices and footer overlap");
 const [first, second] = choices.map(choice => choice.getBoundingClientRect());
 require(first.right <= second.left && Math.abs(first.top - second.top) < 2 && Math.abs(first.bottom - second.bottom) < 2, "the destination options are not horizontally aligned");
 for (const control of [...choices, submit]) {
   const box = control.getBoundingClientRect();
   const hit = document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2);
   require(box.width > 0 && box.height > 0 && control.contains(hit), "a destination or the confirm button is covered or out of view");
 }
}
async function openRow() {
 const trigger = await waitFor(() => one('button[aria-label="选择上传目标 ' + firstEmail + '"]'), "row upload entry missing");
 trigger.focus();
 trigger.click();
 await waitFor(dialog, "row did not open target dialog");
 require(dialog().innerText.includes(firstEmail), "the single-account dialog did not identify the selected account");
 const identity = document.getElementById(dialog().getAttribute("aria-describedby")), bounds = identity.getBoundingClientRect();
 const emailText = document.createRange();
 emailText.selectNodeContents(identity);
 require([...emailText.getClientRects()].every(part => part.left >= bounds.left - 1 && part.right <= bounds.right + 1),
   "the long address is clipped inside the single-account identity");
 checkLayout();
 return trigger;
}
async function selectTarget(target) {
 const radio = dialog().querySelector('input[name="manual-upload-target"][value="' + target + '"]');
 radio.focus();
 radio.click();
 await waitFor(() => radio.checked && document.activeElement === radio, "changing destination lost the selected radio or keyboard focus");
}
(async()=>{
 await import("./src/main.jsx");
 const firstTrigger=await openRow();
 await waitFor(()=>button("上传到 Sub2API") && !button("上传到 Sub2API").disabled,"saved Sub2API configuration did not enable upload");
 require(!dialog().innerText.includes("已配置") && !dialog().innerText.includes("#17"), "Sub2API still shows the configured badge or saved pool number");
 require(!dialog().innerText.includes("27") && !dialog().innerText.includes("` + fixtureScopedKey + `"), "a stale parameter or a management key is visible");
 await selectTarget("cpa");
 await waitFor(()=>button("上传到 CPA")?.disabled && dialog().innerText.includes("未配置") && !dialog().innerText.includes("#17") && dialog().querySelector('[role="alert"]')?.innerText && button("配置 CPA"), "unconfigured CPA does not explain how to continue");
 button("上传到 CPA").click();
 await ledger(0);
 button("读取 CPA 配置").click();
 await waitFor(()=>button("上传到 CPA") && !button("上传到 CPA").disabled && dialog().innerText.includes("优先级 13") && dialog().innerText.includes("权重 27"),"a fresh settings read did not populate the CPA parameters");
 require(!dialog().innerText.includes("#17") && !dialog().innerText.split(/\s+/).includes("已配置"), "CPA selection shows a redundant badge or unselected pool");
 await selectTarget("sub2api");
 await waitFor(()=>button("上传到 Sub2API") && !dialog().innerText.includes("权重 27") && !dialog().innerText.includes("#17"),"switching back to Sub2API left stale or redundant configuration visible");
 await ledger(0);
 const close=one('button[aria-label="关闭上传目标选择"]');
 const submit=dialog().querySelector('button[type="submit"]');
 close.focus();document.dispatchEvent(new KeyboardEvent("keydown",{key:"Tab",shiftKey:true,bubbles:true}));require(document.activeElement===submit,"Shift+Tab escaped modal focus");
 submit.focus();document.dispatchEvent(new KeyboardEvent("keydown",{key:"Tab",bubbles:true}));require(document.activeElement===close,"Tab escaped modal focus");
 document.dispatchEvent(new KeyboardEvent("keydown",{key:"Escape",bubbles:true}));await waitFor(()=>!dialog(),"Escape did not close dialog");require(document.activeElement===firstTrigger,"closing dialog lost trigger focus");await ledger(0);
 await openRow();
 await selectTarget("cpa");
 await waitFor(()=>button("上传到 CPA") && !button("上传到 CPA").disabled && dialog().innerText.includes("同名授权文件"),"CPA selection did not show its confirmation and effect");
 require(!dialog().innerText.includes("密钥可管理的号池"), "the previous destination's action is still announced");
 button("取消").click();await waitFor(()=>!dialog(),"cancel did not close dialog");await ledger(0);require(!localStorage.getItem("tosub2.upload-target-v1"),"cancel saved an unconfirmed preference");
 await openRow();one('input[name="manual-upload-target"][value="cpa"]').click();const cpa=await waitFor(()=>button("上传到 CPA"),"CPA confirmation unavailable");await ledger(0);cpa.click();cpa.click();await waitFor(()=>!dialog()&&document.body.textContent.includes("CPA · 同步已完成"),"CPA upload did not complete");await ledger(1);
 const selectPage=await waitFor(()=>one('input[aria-label="选择当前页全部记录"]'),"page selection unavailable");
 selectPage.click();await sleep();
 const batch=one('button[aria-label="选择上传目标"]');require(batch&&!batch.disabled,"batch upload entry unavailable");batch.click();await waitFor(dialog,"batch did not open target dialog");checkLayout();require(/2\s*个账号/.test(dialog().textContent),"batch account count missing");await ledger(1);
 const selection = dialog().querySelector("details"), disclosure = selection?.querySelector("summary");
 require(disclosure && !selection.open, "bulk account selection must start with a collapsed disclosure");
 disclosure.click();
 await waitFor(() => selection.open && selection.innerText.includes(firstEmail) && selection.innerText.includes("second@example.invalid"), "the expanded list is missing selected addresses");
 require(dialog().scrollWidth <= dialog().clientWidth + 1 && selection.scrollWidth <= selection.clientWidth + 1, "long addresses overflow the expanded selection");
 await ledger(1);
 disclosure.click();
 one('input[name="manual-upload-target"][value="sub2api"]').click();const sub2=await waitFor(()=>button("上传到 Sub2API"),"Sub2 confirmation unavailable");await ledger(1);sub2.click();sub2.click();await waitFor(()=>!dialog()&&document.body.textContent.includes("Sub2API · 同步已完成"),"Sub2 upload did not complete");await ledger(2);
 require(document.body.textContent.includes("已清除 1 个账号的错误") && document.body.textContent.includes("1 个账号的调度开关关闭") && !document.body.textContent.includes("已恢复调度"),"cleared error concealed a closed scheduling switch");
 await fetch("/capture",{method:"POST",body:JSON.stringify({ok:true})});
})().catch(async error=>{await fetch("/capture",{method:"POST",body:JSON.stringify({ok:false,error:error.message})});});
`
