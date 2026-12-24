package console

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/evanw/esbuild/pkg/api"
	"github.com/grafana/sobek"
)

// Execute production App handlers with synthetic hooks and component boundaries.
// This is not a DOM renderer or a substitute for browser testing.
func frontendAppVM(t *testing.T, plugins ...api.Plugin) *sobek.Runtime {
	t.Helper()
	dir, err := filepath.Abs("../../web/src")
	if err != nil {
		t.Fatal(err)
	}
	built := api.Build(api.BuildOptions{
		EntryPoints: []string{filepath.Join(dir, "app.jsx")},
		Bundle:      true, Write: false, Format: api.FormatIIFE, GlobalName: "AppHarness", Platform: api.PlatformNeutral,
		Plugins: append(plugins, api.Plugin{Name: "synthetic-component-boundaries", Setup: func(build api.PluginBuild) {
			// Wrap exported application state hooks. Production source is bundled
			// unchanged; fixtures no longer inject variables at source anchors.
			build.OnResolve(api.OnResolveOptions{Filter: `/hooks/(accountCollection|consoleConnection|uploadPreference|serverState)\.js$`}, func(args api.OnResolveArgs) (api.OnResolveResult, error) {
				path := filepath.Join(dir, "hooks", filepath.Base(args.Path))
				if args.Namespace == "synthetic-app-state" {
					return api.OnResolveResult{Path: path}, nil
				}
				return api.OnResolveResult{Path: path, Namespace: "synthetic-app-state"}, nil
			})
			build.OnLoad(api.OnLoadOptions{Filter: ".*", Namespace: "synthetic-app-state"}, func(args api.OnLoadArgs) (api.OnLoadResult, error) {
				if filepath.Base(args.Path) == "serverState.js" {
					source := fmt.Sprintf("export * from %q; import { useAccountPolling as actual } from %q; export function useAccountPolling(props) { globalThis.accountPollingProps = props; return actual(props); }", args.Path, args.Path)
					return api.OnLoadResult{Contents: &source, Loader: api.LoaderJS, ResolveDir: dir}, nil
				}
				name := map[string]string{"accountCollection.js": "useAccountCollection", "consoleConnection.js": "useConsoleConnection", "uploadPreference.js": "useUploadPreference"}[filepath.Base(args.Path)]
				source := fmt.Sprintf("import { %s as actual } from %q; export function %s(...args) { const state = actual(...args); globalThis.appState = {...globalThis.appState, ...state}; return state; }", name, args.Path, name)
				return api.OnLoadResult{Contents: &source, Loader: api.LoaderJS, ResolveDir: dir}, nil
			})
			build.OnResolve(api.OnResolveOptions{Filter: `(^react$|^react-dom($|/)|^lucide-react$|/components/|\.css$)`}, func(args api.OnResolveArgs) (api.OnResolveResult, error) {
				return api.OnResolveResult{Path: args.Path, External: true}, nil
			})
		}}),
	})
	if len(built.Errors) != 0 || len(built.OutputFiles) != 1 {
		t.Fatalf("App bundle: %v", built.Errors)
	}
	vm := sobek.New()
	frontendPollingRun(t, vm, `
var Intl = {}, location = {hash: "#settings"}, requests = [], storage = new Map(), failStorage = false, confirmAccepted = false;
var timers = new Map(), nextTimer = 0;
var window = {
  localStorage: {
    getItem(key) {return storage.get(key) || null;},
    setItem(key, value) {if (failStorage) throw new Error("synthetic quota"); storage.set(key, value);},
    removeItem(key) {storage.delete(key);}
  },
  setTimeout(fn, delay) {const id = ++nextTimer; timers.set(id, {fn, delay}); return id;},
  clearTimeout(id) {timers.delete(id);}, scrollTo() {}
};
var sessionStorage = window.localStorage;
var AbortController = class {constructor() {this.signal = {aborted: false};} abort() {this.signal.aborted = true;}};
var fetch = (url, options) => new Promise((resolve, reject) => requests.push({url, options, resolve, reject}));
var hookSlots = [], hookCursor = 0;
function state(initial) {
  const id = hookCursor++;
  if (!hookSlots[id]) hookSlots[id] = {value: typeof initial === "function" ? initial() : initial};
  return [hookSlots[id].value, value => {hookSlots[id].value = typeof value === "function" ? value(hookSlots[id].value) : value;}];
}
function memo(factory, deps) {
  const id = hookCursor++, slot = hookSlots[id];
  if (!slot || deps.some((value, index) => !Object.is(value, slot.deps[index]))) hookSlots[id] = {value: factory(), deps};
  return hookSlots[id].value;
}
// This VM calls components directly. Reconciliation is tested in real React.
var React = {memo: component => component, useState: state, useRef: value => memo(() => ({current: value}), []), useMemo: memo, useCallback: (fn, deps) => memo(() => fn, deps), useEffect() {},
  Fragment: "Fragment", createElement(type, props, ...children) {
    const element={type,props:{...props,children}};
    // Render only the shared hook-free action presentation. Stateful component
    // boundaries stay explicit; these are the actual production button props.
    return typeof type==="function"&&["AccountRowActions","RowAction"].includes(type.name)?type(element.props):element;
  }};
var TrashReact = {...React};
// App composes the inventory workspace as a hook. Keep its component boundary
// explicit here; real selection and receipt behavior has separate hook and
// browser coverage. Expose navigation callbacks to composition tests.
var inventoryWorkspaceProps, inventoryWorkspace;
function useInventoryWorkspaceBoundary(props) {
  inventoryWorkspaceProps=props;
  const [selected,setSelected]=state(()=>new Map());
  inventoryWorkspace={selected,setSelected,selectedItems:[...selected.values()],ready:true,busy:false,isBusy:()=>false,isOpen:()=>false,slots:2000-selected.size,unchecked:0,checkable:[],importButton:{current:null},
    batchDisabled:false,uploadLimitReached:false,uploadIneligible:false,canEnable:true,canPause:true,canRemove:true,
    needsMapping:false,mapSettings:false,setMapSettings(){},pendingReason(){return "";},
    clearSelection(){setSelected(new Map());},toggle(items,checked){setSelected(current=>{const next=new Map(current);for(const item of items)checked?next.set(item.id,item):next.delete(item.id);return next;});},
    openUpload(){},openRemoval(){},openItem(){},openImport(){},renderImport(options){return React.createElement("InventoryImportBoundary",options);},activate(){},feedback:null,overlay:null,dialogs:null,dragHandlers:{}};
  return inventoryWorkspace;
}
function require(name) {
  if (name === "react") return React;
  if (name === "synthetic-trash-react") return TrashReact;
  const exports = name.endsWith("shell.jsx") ? {useTheme: () => ["light", () => {}, ""]}
    : name.endsWith("ui.jsx") ? {useConfirmation: () => async () => confirmAccepted}
    : name.endsWith("authorization-method.jsx") ? {normalizeAuthorizationMethod: value => value === "bps" ? "bps" : "chatgpt", authorizationMethodLabel: value => value === "bps" ? "BPS" : "ChatGPT"}
    : name.endsWith("inventory/warehouse.jsx") ? {useInventoryWorkspace:useInventoryWorkspaceBoundary,inventorySelectionItem:item=>item} : {};
  return new Proxy(exports, {get(target, key) {return key === "__esModule" ? false : target[key] || key;}});
}
function assert(value, message) {if (!value) throw new Error(message);}
var consoleInitialized = false;
function render() {
  hookCursor = 0; const tree = AppHarness.App();
  if (!consoleInitialized) { consoleInitialized = true; appState.setToken("synthetic-console-token"); hookCursor = 0; return AppHarness.App(); }
  return tree;
}
function find(tree, type) {
  return findMatching(tree, node => node.type === type);
}
function findMatching(tree, predicate) {
  if (!tree || typeof tree !== "object") return null;
  if (predicate(tree)) return tree;
  for (const child of (Array.isArray(tree) ? tree : tree.props?.children || [])) {
    const match = findMatching(child, predicate); if (match) return match;
  }
  return null;
}
function content(tree) {
  if (typeof tree === "string" || typeof tree === "number") return String(tree);
  return (Array.isArray(tree) ? tree : tree?.props?.children || []).map(content).join("");
}
function findButton(tree, label) {return findMatching(tree, node => node.type === "button" && content(node).trim() === label);}
function prepareBatch() {
  location.hash = "#accounts"; render();
  const jobs = ["queued", "failed", "skipped"].map(id => ({id, email: id + "@synthetic.invalid", createdAt:"2026-12-10T00:00:00Z", lastOperationAt:"2026-12-11T00:00:00Z", status: "completed", canForceRelogin: true, canResetTotp: true, canAddPassword: true, canDownload: true}));
  appState.setJobs(jobs); appState.setJobSelectionIndex(jobs); appState.setSelectedJobIds(new Set(jobs.map(job => job.id)));
  appState.setFeatures({bulkActions: true, forceRelogin: true, totpReset: true, passwordAdd: true});
  confirmAccepted = true;
  return render();
}
storage.set("chatgpt-onboarding.sub2api-upload-settings-v1", JSON.stringify({baseUrl: "https://synthetic.invalid", adminApiKey: "`+fixtureScopedKey+`"}));
`)
	frontendPollingRun(t, vm, string(built.OutputFiles[0].Contents))
	return vm
}

// Command/receipt composition tests install their account projection directly.
// Give only those tests an explicit verified polling boundary; frontendAppVM
// itself continues to use the real unread/unverified hook by default. Actual
// read validation, invalidation and session ownership have separate hook tests.
func frontendAppCommandVM(t *testing.T, plugins ...api.Plugin) *sobek.Runtime {
	t.Helper()
	serverStatePath, err := filepath.Abs("../../web/src/hooks/serverState.js")
	if err != nil {
		t.Fatal(err)
	}
	boundary := api.Plugin{Name: "app-command-verified-projection", Setup: func(build api.PluginBuild) {
		build.OnResolve(api.OnResolveOptions{Filter: `/hooks/serverState\.js$`}, func(args api.OnResolveArgs) (api.OnResolveResult, error) {
			if args.Namespace == "app-command-projection" {
				return api.OnResolveResult{Path: serverStatePath}, nil
			}
			return api.OnResolveResult{Path: serverStatePath, Namespace: "app-command-projection"}, nil
		})
		build.OnLoad(api.OnLoadOptions{Filter: ".*", Namespace: "app-command-projection"}, func(args api.OnLoadArgs) (api.OnLoadResult, error) {
			source := fmt.Sprintf(`export * from %q; export function useAccountPolling(props){globalThis.accountPollingProps=props;props.setConnected(true);const refresh=()=>{globalThis.appCommandRefreshCalls=(globalThis.appCommandRefreshCalls||0)+1;};Object.defineProperties(refresh,{loaded:{value:true},verified:{get:()=>globalThis.appCommandListVerified!==false}});return refresh;}`, serverStatePath)
			return api.OnLoadResult{Contents: &source, Loader: api.LoaderJS}, nil
		})
	}}
	return frontendAppVM(t, append(plugins, boundary)...)
}

func TestFrontendAppAllowsCancelingReadOnlySettingsRequest(t *testing.T) {
	vm := frontendAppVM(t)
	frontendPollingRun(t, vm, `
find(render(), "ConfigurationPage").props.onSectionChange("sub2api");
var dialog = find(render(), "Sub2ApiSettingsDialog");
dialog.props.loadSub2ApiOptions();
`)
	frontendPollingRun(t, vm, `
var tree = render();
assert(find(tree, "Sub2ApiSettingsDialog").props.sub2apiGroupsLoading, "synthetic read did not start");
find(tree, "Sub2ApiSettingsDialog").props.setSub2apiSettingsOpen(false);
assert(!find(render(), "Sub2ApiSettingsDialog"), "read-only request incorrectly blocked Cancel");
`)
}

func TestFrontendAppProxyPersistenceConfirmsBeforeApplying(t *testing.T) {
	vm := frontendAppVM(t)
	frontendPollingRun(t, vm, `
var page = find(render(), "ConfigurationPage");
assert(page.props.onProxySave("http://synthetic.invalid:8000") === true, "successful proxy save was reported as failure");
page = find(render(), "ConfigurationPage");
assert(page.props.proxy === "http://synthetic.invalid:8000", "successful proxy save was not applied");
failStorage = true;
assert(page.props.onProxySave("http://rejected.invalid:9000") === false, "failed proxy save was not reported");
page = find(render(), "ConfigurationPage");
assert(page.props.proxy === "http://synthetic.invalid:8000", "failed save replaced active proxy");
assert(storage.get("chatgpt-onboarding.account-proxy-v1") === "http://synthetic.invalid:8000", "failed save lost stored proxy");
`)
}

func TestFrontendBatchImportRetainsPartialReceiptAndDraftWithoutReplay(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		vm := frontendAppVM(t)
		if err := vm.Set("unknown", unknown); err != nil {
			t.Fatal(err)
		}
		frontendPollingRun(t, vm, `
location.hash="#accounts";var tree=render();
findButton(tree,"批量导入").props.onClick();
var draft="saved@example.invalid\nblocked@example.invalid\nunprocessed@example.invalid----  preserve password spaces  ";
findMatching(render(),node=>node.props?.id==="batch-input").props.onChange({target:{value:draft}});
var form=findMatching(render(),node=>node.type==="form"&&node.props["aria-label"]==="账号资料导入");
form.props.onSubmit({preventDefault(){}});form.props.onSubmit({preventDefault(){}});
assert(requests.length===1&&requests[0].url==="/api/jobs/batch","duplicate import was submitted before React rendered busy state");
assert(JSON.parse(requests[0].options.body).text===draft,"batch transport trimmed private input or the final password whitespace");
requests[0].resolve({ok:false,status:409,json:async()=>({ok:false,outcome:"partial",uncertain:unknown,selected:3,completed:1,created:1,updated:0,failed:unknown?0:1,unknown:unknown?1:0,unprocessed:1,stoppedAt:2,jobs:[{id:"saved",email:"saved@example.invalid",status:"imported"}],error:unknown?"已保存 1 条；第 2 条持久化结果待核实；尚未处理 1 条。":"已保存 1 条；第 2 条导入失败；尚未处理 1 条"})});
`)
		frontendPollingRun(t, vm, `
tree=render();
assert(findMatching(tree,node=>node.type==="JobRow"&&node.props.job.id==="saved"),"confirmed import receipt did not update the list");
assert(findMatching(tree,node=>node.props?.id==="batch-input").props.value===draft,"partial import erased private unsaved input");
assert(content(tree).includes("已保存 1 条")&&content(tree).includes("尚未处理 1 条")&&content(tree).includes("避免重复导入"),"partial receipt lost counts or replay guidance");
assert(!content(tree).includes("。。"),"import receipt duplicated its terminal punctuation");
assert(requests.length===1,"partial/unknown import automatically replayed input or started authorization");
`)
	}
}

func TestFrontendBatchImportCredentialWarningRetainsDraftAndDoesNotClaimSavedSecrets(t *testing.T) {
	vm := frontendAppVM(t)
	frontendPollingRun(t, vm, `
location.hash="#accounts";findButton(render(),"批量导入").props.onClick();
var draft="synthetic@example.invalid----private-synthetic-password";
findMatching(render(),node=>node.props?.id==="batch-input").props.onChange({target:{value:draft}});
findMatching(render(),node=>node.type==="form"&&node.props["aria-label"]==="账号资料导入").props.onSubmit({preventDefault(){}});
requests[0].resolve({ok:true,status:201,json:async()=>({created:1,updated:0,jobs:[{id:"one",email:"synthetic@example.invalid",status:"imported",credentialWarning:"系统凭据保存失败，登录资料仅保留于内存"}]})});
`)
	frontendPollingRun(t, vm, `
var tree=render();assert(findMatching(tree,node=>node.props?.id==="batch-input").props.value===draft,"credential warning erased input needed for later explicit repair");
assert(content(tree).includes("部分私有资料未确认可靠保存")&&content(tree).includes("避免重复导入"),"import implied credentials were durably saved");
assert(requests.length===1,"credential warning retried import or started login");
`)
}

func TestFrontendAppKeepsSaveAndDirtyNavigationGuards(t *testing.T) {
	vm := frontendAppVM(t)
	frontendPollingRun(t, vm, `
find(render(), "ConfigurationPage").props.onSectionChange("sub2api");
find(render(), "Sub2ApiSettingsDialog").props.saveSub2ApiSettings({preventDefault() {}});
`)
	frontendPollingRun(t, vm, `
var tree = render();
assert(find(tree, "ConfigurationPage").props.saving, "save request did not block navigation");
find(tree, "Sub2ApiSettingsDialog").props.setSub2apiSettingsOpen(false);
assert(find(render(), "Sub2ApiSettingsDialog"), "pending save was dismissed");
requests[0].resolve({ok: true, status: 200, json: async () => ({configured: true})});
`)
	frontendPollingRun(t, vm, `
find(render(), "ConfigurationPage").props.onSectionChange("sub2api");
find(render(), "Sub2ApiSettingsDialog").props.setSub2apiSettingsDraft(value => ({...value, baseUrl: "https://changed.invalid"}));
tree = render();
assert(find(tree, "ConfigurationPage").props.dirty, "draft change was not tracked");
find(tree, "Sub2ApiSettingsDialog").props.setSub2apiSettingsOpen(false);
tree = render();
assert(find(tree, "Sub2ApiSettingsDialog") && find(tree, "DialogFrame"), "dirty editor skipped discard confirmation");
`)
}

func TestFrontendAppBatchPartialSubmissionPreservesFailedSelection(t *testing.T) {
	for _, test := range []struct{ name, button, dialog, route string }{
		{"relogin", "重登授权", "ReloginActionDialog", "/api/jobs/relogin-batch"},
		{"totp", "重置 2FA", "TotpActionDialog", "/api/jobs/setup-2fa-batch"},
		{"password", "批量添加密码", "", "/api/jobs/add-password-batch"},
	} {
		t.Run(test.name, func(t *testing.T) {
			vm := frontendAppCommandVM(t)
			for name, value := range map[string]any{"actionButton": test.button, "actionDialog": test.dialog, "actionRoute": test.route} {
				if err := vm.Set(name, value); err != nil {
					t.Fatal(err)
				}
			}
			frontendPollingRun(t, vm, `
var tree = prepareBatch(), handlerErrors = [];
findButton(tree, actionButton).props.onClick();
if (actionDialog) find(render(), actionDialog).props.onSubmit({authorizationMethod:"chatgpt"}).catch(error => handlerErrors.push(error));
`)
			frontendPollingRun(t, vm, `
assert(requests.length === 1 && requests[0].url === actionRoute, "unexpected synthetic submission");
requests[0].resolve({ok:true,status:200,json:async () => ({ok:false,selected:3,queued:1,started:1,skipped:1,failed:1,outcome:"partial",jobs:[{id:"queued"}],failures:[{id:"failed",error:"合成持久化失败"}]})});
`)
			frontendPollingRun(t, vm, `
tree = render();
assert(handlerErrors.length === 0, "partial response escaped the App handler");
assert(content(tree).includes("已排队 1 个") && content(tree).includes("提交失败 1 个") && content(tree).includes("按条件跳过 1 个"), "partial queue result lost counts or was described as completion");
assert(content(tree).includes("合成持久化失败"), "safe per-account failure reason was hidden");
for (const id of ["queued", "failed", "skipped"]) {
  const row = findMatching(tree, node => node.type === "JobRow" && node.props.job.id === id);
  assert(row.props.selected === (id !== "queued"), "selection did not retain only unqueued accounts: " + id);
}
assert(!actionDialog || !find(tree, actionDialog), "partial result left the stale full-batch confirmation open");
assert(requests.length === 1, "partial failure was automatically retried");
`)
		})
	}
}

func TestFrontendAppBatchRefusalAndUnknownTransportKeepRetrySelection(t *testing.T) {
	for _, outcome := range []string{"failed", "skipped", "unknown"} {
		t.Run(outcome, func(t *testing.T) {
			vm := frontendAppCommandVM(t)
			if err := vm.Set("responseOutcome", outcome); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `
var tree = prepareBatch(), handlerErrors = [];
findButton(tree, "重登授权").props.onClick();
find(render(), "ReloginActionDialog").props.onSubmit({authorizationMethod:"chatgpt"}).catch(error => handlerErrors.push(error));
`)
			frontendPollingRun(t, vm, `
if (responseOutcome === "unknown") requests[0].reject(new Error("synthetic lost response"));
else requests[0].resolve({ok:false,status:409,json:async () => ({ok:false,selected:3,queued:0,started:0,skipped:responseOutcome === "skipped" ? 3 : 0,failed:responseOutcome === "failed" ? 3 : 0,outcome:responseOutcome,jobs:[],failures:responseOutcome === "failed" ? [{id:"failed",error:"合成持久化失败"}] : [],error:"没有任务被提交"})});
`)
			frontendPollingRun(t, vm, `
tree = render();
for (const id of ["queued", "failed", "skipped"]) assert(findMatching(tree, node => node.type === "JobRow" && node.props.job.id === id).props.selected, "unqueued or unconfirmed account lost selection");
if (responseOutcome === "unknown") {
  assert(find(tree, "ReloginActionDialog") && handlerErrors.length === 1 && handlerErrors[0].outcome === "unknown", "lost response did not preserve a cautious confirmation error");
} else {
  assert(!find(tree, "ReloginActionDialog") && handlerErrors.length === 0, "structured refusal was not shown by the App");
  assert(content(tree).includes(responseOutcome === "failed" ? "提交失败 3 个" : "按条件跳过 3 个"), "structured HTTP error lost failure/skip details");
}
assert(requests.length === 1, "refusal or unknown response was retried");
`)
		})
	}
}
