package console

import (
	"path/filepath"
	"testing"

	"github.com/evanw/esbuild/pkg/api"
	"github.com/grafana/sobek"
)

func TestFrontendAutomaticReloginPlanSkipIsTerminalWithoutSuccess(t *testing.T) {
	vm := frontendBrowserVM(t, "jobPresentation")
	frontendPollingRun(t, vm, `
const job = {status:"completed",lastOperationType:"automatic_relogin",operationStatus:"skipped",planType:"free",canDownload:true,autoRepairSkippedReason:"本地套餐 Free 已被排除，自动重登未执行"};
const result = Browser.describeJob(job);
assert(result.terminal && result.status.code === "automatic_relogin_skipped", "policy-skipped queue was still active or shown as completed");
assert(result.status.label === "自动重登已跳过" && result.status.tone !== "success" && result.status.tone !== "danger", "plan exclusion became an operation success or failure");
assert(result.summary.includes("未执行") && result.summary.includes("已有授权"), "skip lost unexecuted semantics or preserved authorization");
assert(result.summary.includes("本地套餐 Free"), "readable exclusion reason missing");
assert(!Browser.uploadBlockedJob(job), "plan exclusion incorrectly blocked manual synchronization");
assert(Browser.uploadBlockedJob({...job,totpRecoveryPending:true}), "plan skip bypassed credential recovery safety gate");
const canceled = Browser.describeJob({...job,status:"canceled",operationError:"synthetic skip persistence error",autoRepairLastError:"synthetic older monitor failure"});
assert(canceled.status.code === "automatic_relogin_skipped" && !canceled.summary.includes("取消"), "queue cleanup status hid plan exclusion");
assert(canceled.notices.some(notice => notice.text.includes("skip persistence error") && notice.tone === "warning"), "skip persistence failure warning was hidden");
assert(!canceled.notices.some(notice => notice.text.includes("older monitor failure")), "old failure was presented as a current exclusion error");
`)
}

func TestFrontendAutomaticReloginGenericSkipPreservesReasonAndStorageWarnings(t *testing.T) {
	vm := frontendBrowserVM(t, "jobPresentation")
	frontendPollingRun(t, vm, `
for (const reason of ["监控已关闭", "监控后端已切换", "服务重启，旧自动队列不再执行", ""]) {
  const result = Browser.describeJob({status:"canceled",lastOperationType:"automatic_relogin",operationStatus:"skipped",canDownload:true,autoRepairSkippedReason:reason,operationError:"合成跳过状态落盘失败",credentialWarning:"合成安全存储不可用"});
  assert(result.status.label === "自动重登已跳过" && result.status.tone === "neutral" && result.terminal, "generic skip was described as execution failure");
  assert(result.summary.includes("未执行") && result.summary.includes("已有授权") && (!reason || result.summary.includes(reason)), "generic skip lost its real reason or preserved grant");
  assert(!result.summary.includes("命中排除规则") && !result.status.label.includes("套餐"), "non-plan skip was mislabeled as a plan exclusion");
  for (const warning of ["合成跳过状态落盘失败", "合成安全存储不可用"]) assert(result.notices.some(notice => notice.text === warning && notice.tone === "warning"), "skip hid safety warning: " + warning);
}
`)
}

func TestFrontendMonitorAutoUploadPauseKeepsProgressAndRecoveryInstructions(t *testing.T) {
	vm := frontendBrowserVM(t, "jobPresentation")
	frontendPollingRun(t, vm, `
for (const data of [{checked:0,autoUploadPaused:1}, {checked:3,autoUploadPaused:1,excludedPlan:2}, {checked:4,started:1,updated:2,autoUploadPaused:1}]) {
  const result = Browser.describeMonitorResult(data);
  assert(result.code === "upload_paused" && result.tone === "warning" && !result.spinning, "pending saved authorization was presented as success or running");
  for (const text of ["自动回传暂停 1 条", "新授权与待处理记录已保留", "手动同步", "目标控制台核实"]) assert(result.text.includes(text), "pause lost recovery instruction: " + text);
  assert(!result.text.includes("未启动自动重登"), "saved authorization was described as never started");
  if (data.updated) assert(result.text.includes("已更新账号 2 条"), "pause hid completed update count");
  if (data.started) assert(result.text.includes("已排队自动重登 1 条"), "pause hid queued count");
  const monitor = Browser.describeMonitor({configured:true,enabled:true,lastResult:data});
  assert(JSON.stringify(monitor.resultPresentation) === JSON.stringify(result), "refresh changed persisted result presentation");
}
const failure = Browser.describeMonitorResult({autoUploadPaused:2,error:"合成后续巡检失败"});
const limited=Browser.describeMonitor({configured:true,enabled:true,lastResult:{checked:1,ineligible:1,repairLimitation:"受限密钥隐藏 OAuth 身份，请在目标控制台核对"}});assert(limited.status.code==="enabled"&&limited.resultPresentation.code==="attention"&&limited.resultPresentation.text.includes("请在目标控制台核对"),"complete scoped inspection was presented as a connection failure or hid its limitation");
assert(failure.code === "error" && failure.text.includes("自动回传暂停 2 条") && failure.text.includes("合成后续巡检失败"), "pause hid a separate inspection error");
const free = Browser.describeJob({status:"completed",lastOperationType:"automatic_relogin",operationStatus:"succeeded",planType:"free",canDownload:true});
assert(free.status.code === "operation_succeeded", "display inferred an exclusion without server evidence");
`)
}

// Bundle the production components with the same synthetic React boundaries as
// the App tests. Request callbacks are exercised; this does not emulate a DOM.
func frontendAutoRepairComponentVM(t *testing.T, component string) *sobek.Runtime {
	t.Helper()
	vm := frontendAppVM(t)
	entry, err := filepath.Abs("../../web/src/components/" + component + ".jsx")
	if err != nil {
		t.Fatal(err)
	}
	built := api.Build(api.BuildOptions{
		EntryPoints: []string{entry}, Bundle: true, Write: false, Format: api.FormatIIFE, GlobalName: "RepairUI", Platform: api.PlatformNeutral,
		Plugins: []api.Plugin{{Name: "synthetic-auto-repair-boundaries", Setup: func(build api.PluginBuild) {
			build.OnResolve(api.OnResolveOptions{Filter: `(^react$|^lucide-react$|/ui.jsx$|/PlanBadge.jsx$|\.css$)`}, func(args api.OnResolveArgs) (api.OnResolveResult, error) {
				return api.OnResolveResult{Path: args.Path, External: true}, nil
			})
		}}},
	})
	if len(built.Errors) != 0 || len(built.OutputFiles) != 1 {
		t.Fatalf("auto repair component bundle: %v", built.Errors)
	}
	frontendPollingRun(t, vm, `Intl.DateTimeFormat = function() {return {format() {return "合成时间";},resolvedOptions() {return {timeZone:"Asia/Shanghai"};}};};Intl.NumberFormat=function(){return {format(value){return String(value);}};};React.useId=()=>React.useRef("synthetic-hint-"+hookCursor).current;`)
	frontendPollingRun(t, vm, string(built.OutputFiles[0].Contents))
	frontendPollingRun(t, vm, frontendMonitorComponents)
	return vm
}

func TestFrontendPausedAutoRepairRowKeepsManualUploadAndAuthorizationActions(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "accounts")
	frontendPollingRun(t, vm, `
var uploads = 0, relogins = 0;
const job = {id:"synthetic-paused",email:"synthetic@example.invalid",status:"completed",lastOperationType:"automatic_relogin",operationStatus:"succeeded",canDownload:true,canForceRelogin:true,autoRepairPendingAccountIds:[7],autoRepairSkippedReason:"合成套餐排除，自动回传暂停"};
const props = {job,token:"synthetic",selectionSupported:true,sub2apiUploadAvailable:true,forceReloginAvailable:true,onUpload() {uploads++;},onRelogin() {relogins++;}};
var tree = RepairUI.JobRow(props);
const upload = findButton(tree, "上传"), relogin = findButton(tree, "重登授权");
assert(upload && !upload.props.disabled && relogin && !relogin.props.disabled, "automatic policy pause blocked manual recovery actions");
upload.props.onClick(); relogin.props.onClick();
assert(uploads === 1 && relogins === 1 && requests.length === 0, "manual recovery did not use existing action entry points");
const operation = findMatching(tree, node => typeof node.type === "function" && node.type.name === "AccountOperationSummary");
assert(operation && operation.props.presentation.status.code === "automatic_upload_paused" && content(tree).includes("新授权已保存"), "integrated operation state and execution summary disagree");
hookCursor = 0; tree = RepairUI.JobRow({...props,job:{...job,status:"canceled",operationStatus:"skipped"}});
assert(!findButton(tree, "上传").props.disabled && !findButton(tree, "取消任务"), "skipped queue still required cancellation before manual sync");
hookCursor = 0; tree = RepairUI.JobRow({...props,job:{...job,totpRecoveryPending:true}});
assert(findButton(tree, "上传").props.disabled, "manual action bypassed real credential recovery protection");
`)
}

func TestFrontendMonitorPageDisplaysPausedCountAndConfigurationEntry(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "shell")
	frontendPollingRun(t, vm, frontendPoolReady+`
var configureCalls=0;
const props={target:"sub2api",status:{...sub2PoolReady,targets:{...poolReady.targets,sub2api:{...poolReady.targets.sub2api,lastResult:{checked:3,ineligible:1,outsideGroups:0,autoUploadPaused:2}}}},policy:{loaded:true,draft:{target:"sub2api",enabled:true,autoReloginEnabled:false,reloginFirst:false,excludedPlanTypes:["free"],cooldownMinutes:"5"},setDraft(){}},inventorySettings:{type:"synthetic-policy",props:{onConfigure(){configureCalls++;}}},onCheck(){},available:true};
var tree=RepairUI.MonitorPage(props),fields=monitorControls(tree);assert(!content(fields).includes("受限接口不能核实")&&!findMatching(fields,node=>node.props?.name==="autoReloginEnabled").props.disabled,"Sub2API full-access repair was hard-coded as unsupported");
const slot=findMatching(tree,node=>node.type==="synthetic-policy");slot.props.onConfigure();assert(configureCalls===1,"unified editor lost service configuration entry");
monitorRecords(tree);hookCursor=0;tree=monitorPresentation(RepairUI.MonitorPage(props));
assert(findMatching(tree,node=>node.type==="div"&&content(node)==="2历史回传暂停"),"historical pending count missing");
const notice=findMatching(tree,node=>typeof node.type==="function"&&node.type.name==="MonitorResultNotice");assert(notice.props.presentation.code==="upload_paused","history notice and pending metric disagree");
`)
}

func TestFrontendSub2RepairCapabilityUsesServerContract(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "shell")
	if err := vm.Set("sub2RepairReason", poolRepairSub2Reason); err != nil {
		t.Fatal(err)
	}
	frontendPollingRun(t, vm, frontendPoolReady+`
const base={target:"sub2api",status:sub2PoolReady,available:true,policy:{loaded:true,draft:{target:"sub2api",enabled:true,autoReloginEnabled:false,reloginFirst:true,excludedPlanTypes:[],cooldownMinutes:"5"},setDraft(){}},inventorySettings:{type:"synthetic-policy",props:{}}};
function renderCapability(capability){hookCursor=0;return monitorControls(RepairUI.MonitorPage({...base,status:{...base.status,repairCapabilities:{sub2api:capability}}}));}
var fields=renderCapability({supported:true,code:"account_evidence_required",reason:"合成逐账号核实说明"});
assert(!findMatching(fields,node=>node.props?.name==="autoReloginEnabled").props.disabled&&content(fields).includes("合成逐账号核实说明"),"full-access contract was overridden by target name or hardcoded text");
fields=renderCapability({supported:true,code:"account_evidence_required",reason:sub2RepairReason});
assert(content(fields).includes("开启调度")&&content(fields).includes("手动关闭"),"missing automatic scheduling notice");
fields=renderCapability({supported:false,code:"unsupported_scoped_identity",reason:"合成旧服务端限制"});
assert(findMatching(fields,node=>node.props?.name==="autoReloginEnabled").props.disabled&&content(fields).includes("合成旧服务端限制"),"explicit unsupported server contract was ignored");
assert(!content(fields).includes("受限接口不能核实账号身份"),"frontend invented a remote capability diagnosis");
`)
}

func TestFrontendPlanExclusionSettingsDistinguishUnknownFromEmptySelection(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "shell")
	frontendPollingRun(t, vm, frontendPoolReady+`
var draft={target:"cpa",enabled:true,autoReloginEnabled:true,reloginFirst:true,excludedPlanTypes:["free"],cooldownMinutes:"5"};
const props={target:"cpa",status:poolReady,available:true,inventorySettings:{type:"synthetic-policy",props:{}},policy:{loaded:true,setDraft(update){draft=typeof update==="function"?update(draft):update;}}};
function renderSettings(){hookCursor=0;return monitorControls(RepairUI.MonitorPage({...props,policy:{...props.policy,draft}}));}
var tree=renderSettings();assert(content(tree).includes("未知不等于 Free"),"unknown conflated with Free");
const free=findMatching(tree,node=>node.type==="input"&&node.props["aria-label"]==="Free"),unknown=findMatching(tree,node=>node.type==="input"&&node.props["aria-label"]==="未知套餐");
assert(free&&unknown&&free.props.checked&&!unknown.props.checked,"Free implicitly selected unknown or controls missing");unknown.props.onChange({target:{checked:true}});assert(draft.excludedPlanTypes.join()==="free,unknown","unknown overwrote Free");tree=renderSettings();findButton(tree,"清空").props.onClick();assert(draft.excludedPlanTypes.length===0&&requests.length===0,"empty selection wrote or implicitly excluded unknown");
`)
}

func TestFrontendSub2ServiceFormRemovesMonitorPoliciesAndStatus(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "SettingsDialogs")
	frontendPollingRun(t, vm, `
const draft={baseUrl:"https://synthetic.invalid",adminApiKey:"`+fixtureScopedKey+`",excludedPlanTypes:["free"],groupIds:[],monitorEnabled:true};
const tree=RepairUI.Sub2ApiSettingsDialog({inline:true,features:{sub2apiMonitor:true},sub2apiSettingsDraft:draft,sub2apiGroups:[],sub2apiProxies:[],sub2apiMonitorStatus:{configured:true,enabled:true,lastResult:{checked:5}},setSub2apiSettingsDraft(){}});
for(const text of ["Sub2API 后端地址","管理员 API Key","目标号池","优先级","允许使用的模型"]) assert(content(tree).includes(text),"Sub2 service editor lost connection or upload setting: "+text);
for(const text of ["自动重登排除套餐","每 5 分钟监控异常账号","监控状态","立即检查"]) assert(!content(tree).includes(text),"Sub2 service editor retained monitoring UI: "+text);
assert(!findMatching(tree,node=>typeof node.type==="function"&&node.type.name==="MonitorResultNotice"),"Sub2 service editor retained inspection outcome panel");
`)
}

func TestFrontendAutomaticReloginSavedGrantPauseIsPartialAndActionable(t *testing.T) {
	vm := frontendBrowserVM(t, "jobPresentation")
	frontendPollingRun(t, vm, `
const job = {status:"completed",lastOperationType:"automatic_relogin",operationStatus:"succeeded",planType:"free",canDownload:true,resultSaved:true,autoRepairPendingAccountIds:[7,8],autoRepairSkippedReason:"新授权套餐 Free 已被排除，自动回传暂停"};
const result = Browser.describeJob(job);
assert(result.terminal && result.status.code === "automatic_upload_paused", "saved authorization pause lost its distinct outcome");
assert(result.status.label === "授权已保存 · 自动回传暂停" && result.status.tone === "warning", "paused automatic upload became full success");
for (const part of ["新授权已保存", "手动同步", "目标控制台核实"]) assert(result.summary.includes(part), "pause lost recovery instruction: " + part);
assert(result.notices.some(notice => notice.text.includes("新授权套餐 Free")), "pause lost its reason");
assert(result.authorization.available && !Browser.uploadBlockedJob(job), "pause disabled safely saved authorization or manual upload");
const manual = Browser.describeJob({...job,lastOperationType:"relogin"});
assert(manual.status.code === "operation_succeeded", "stale monitor reason overwrote a later manual operation");
const clean = Browser.describeJob({...job,autoRepairSkippedReason:""});
assert(clean.status.code === "operation_succeeded", "ordinary automatic authorization changed without a policy pause");
const synchronized = Browser.describeJob({...job,autoRepairPendingAccountIds:[]});
assert(synchronized.status.code === "operation_succeeded" && !synchronized.notices.some(notice => notice.key === "monitor-plan-skip"), "old reason kept a confirmed manual synchronization paused");
const recovering = Browser.describeJob({...job,totpRecoveryPending:true});
assert(recovering.status.code === "totp_manual_required", "plan pause hid credential recovery requirements");
`)
}
