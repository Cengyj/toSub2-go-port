package console

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestFrontendAccountQualityPresentationShowsOnlyActualCompletedHistory(t *testing.T) {
	vm := frontendInsightsVM(t, "components/account-quality.jsx")
	frontendPollingRun(t, vm, frontendUsageTreeQueries)
	frontendPollingRun(t, vm, `
const entries=[
 {id:"pass",kind:"candy",status:"success",verdict:"normal",score:1,total:1,model:"synthetic-pass",finishedAt:"2026-11-04T00:00:01Z"},
 {id:"low",kind:"candy",status:"success",verdict:"degraded",score:0,total:1,model:"synthetic-low",finishedAt:"2026-11-04T00:00:02Z"},
 {id:"draw",kind:"pelican",status:"success",model:"synthetic-drawing",finishedAt:"2026-11-04T00:00:03Z"},
 {id:"limit",kind:"candy",status:"failed",errorCode:"rate_limited",httpStatus:429,finishedAt:"2026-11-04T00:00:04Z"},
 {id:"fail",kind:"candy",status:"failed",httpStatus:503,finishedAt:"2026-11-04T00:00:05Z"},
 {id:"next",kind:"candy",status:"success",verdict:"normal",score:1,total:1,finishedAt:"2026-11-04T00:00:06Z"},
];
let opens=0;
for(const count of [1,2,3,4,5,6]){
 const snapshot={state:"eligible",probeHistory:entries.slice(0,count),persisted:true},before=JSON.stringify(snapshot);
 const tree=renderComponent("AccountQualityStatus",{snapshot,onOpen(){opens++;},accountLabel:"synthetic@example.invalid"});
 const cells=usageClass(tree,"quality-run-bar");
 const expected=snapshot.probeHistory.filter(item=>item.kind==="candy");
 assert(cells.length===expected.length&&usageClass(tree,"quality-run-track").length===1&&usageClass(tree,"quality-run-placeholder").length===5-expected.length,"history was padded or actual records were removed");
 assert(cells.map(cell=>cell.props["data-outcome"]).join()===["passed","incorrect","unknown","failed","passed"].slice(0,expected.length).join(),"completed attempts lost their individual verdict colors");
 assert(cells.map(cell=>cell.props["data-probe-id"]).join()===expected.map(item=>item.id).join(),"mixed probe kinds were merged or reordered");
 assert(cells.every(cell=>cell.type==="span"&&cell.props.role==="img"&&cell.props["data-caption"]&&cell.props["aria-label"].includes("2026-")),"history cell lost its non-color accessible explanation");
 assert(cells.every(cell=>collectUsageNodes(cell,node=>["Check","CircleAlert","X","Ban","svg"].includes(node.type)).length===0),"plain color cells recreated outcome icons");
 assert(tree.type==="button"&&tree.props.type==="button"&&usageNodes(tree,"button").length===1&&!tree.props.disabled,"history is not a single read-only native button");
 assert(tree.props["aria-label"].includes("synthetic@example.invalid")&&tree.props["aria-label"].includes("左旧右新")&&tree.props["aria-label"].includes("点击查看详情，不会自动发起检测"),"history lacks account, chronology or disclosure context");
 assert(!content(tree)&&!usageNodes(tree,"progress").length&&!usageClass(tree,"quality-meta-line").length,"compact grid recreated visible score/date/status placeholder text");
 tree.props.onClick();assert(JSON.stringify(snapshot)===before,"rendering or opening history mutated measurements");
}
assert(opens===6&&requests.length===0&&timers.size===0,"history presentation invoked model work");
`)
}

func TestFrontendAccountQualityPresentationActivityDoesNotOccupyHistory(t *testing.T) {
	vm := frontendInsightsVM(t, "components/account-quality.jsx")
	frontendPollingRun(t, vm, frontendUsageTreeQueries)
	frontendPollingRun(t, vm, `
const entries=Array.from({length:5},(_,i)=>({id:"saved-"+i,kind:"candy",status:"success",verdict:"normal",score:1,total:1,finishedAt:"2026-11-04T00:00:0"+i+"Z"}));
for(const [state,label] of [["queued","排队中"],["active","检测中"]])for(const probeHistory of [[],entries]){
 const snapshot={state,lastAttempt:{status:state==="active"?"running":"queued"},probeHistory,persisted:false},before=JSON.stringify(snapshot);
 const tree=renderComponent("AccountQualityStatus",{snapshot,onOpen(){}}),activity=usageClass(tree,"quality-run-activity");
 assert(usageClass(tree,"quality-run-bar").length===probeHistory.length&&activity.length===1&&content(activity[0])===label,"unfinished work replaced or invented completed history");
 assert(!activity[0].props["data-probe-id"]&&tree.props["data-state-label"]===label,"active or queued state claimed a completed result");
 assert(tree.props["aria-busy"]===(state==="active")&&JSON.stringify(snapshot)===before,"activity announcement or original snapshot changed");
}
assert(requests.length===0&&timers.size===0,"activity display scheduled probes");
`)
}

func TestFrontendAccountQualityPresentationUnknownCellsRemainEmpty(t *testing.T) {
	vm := frontendInsightsVM(t, "components/account-quality.jsx")
	frontendPollingRun(t, vm, frontendUsageTreeQueries)
	frontendPollingRun(t, vm, `
let opens=0;
for(const snapshot of [undefined,null,{}, {state:"eligible",lastAttempt:{status:"never"}}, {state:"unavailable",unavailableReason:"synthetic reason"}, {lastAttempt:{status:"failed",errorCode:"timeout"}}, {lastAttempt:{status:"unrecognized"}}, {probeHistory:[]}]){
 const tree=renderComponent("AccountQualityStatus",{snapshot,accountLabel:"synthetic@example.invalid",onOpen(){opens++;}});
 assert(!usageClass(tree,"quality-run-bar").length&&usageClass(tree,"quality-run-placeholder").length===5&&!content(tree),"missing history created a fake score or a visible result");
}
assert(opens===0&&requests.length===0&&timers.size===0,"empty presentation made network requests");
`)
}

func TestFrontendAccountQualityPresentationKeepsFullDiagnosticsInReadOnlyDetails(t *testing.T) {
	vm := frontendInsightsVM(t, "components/account-quality.jsx")
	frontendPollingRun(t, vm, frontendUsageTreeQueries)
	frontendPollingRun(t, vm, `
const result={model:"synthetic-diagnostic-model",ruleVersion:"candy-v1",verdict:"normal",score:1,total:1,checkedAt:"2026-11-04T00:00:00Z",durationMs:3200};
const reason="SYNTHETIC-DIAGNOSTIC: "+"完整合成失败信息需要保留在详情。".repeat(60);
let opens=0,closes=0,checks=0,cancels=0;
for(const historical of [false,true]){
 for(const [errorCode,label] of [["timeout","检测失败"],["invalid_response","结果未知"],["persistence_failed","检测失败"]]){
  const job={...observedAccount("synthetic-diagnostic"),email:"synthetic-diagnostic@example.invalid"};
  const snapshot={id:job.id,...observationProof(job.id),state:"eligible",persisted:errorCode!=="persistence_failed",lastAttempt:{status:"failed",errorCode,message:reason,httpStatus:503,startedAt:"2026-11-04T00:59:00Z",finishedAt:"2026-11-04T01:00:00Z"},lastResult:historical?result:undefined,probeHistory:[{id:"failure",kind:"candy",status:"failed",httpStatus:503,errorCode,finishedAt:"2026-11-04T01:00:00Z"}]},before=JSON.stringify(snapshot);
  const summary=renderComponent("AccountQualityStatus",{snapshot,onOpen(){opens++;},accountLabel:job.email});
  const cells=usageClass(summary,"quality-run-bar");
  assert(cells.length===1&&cells[0].props["data-outcome"]===(errorCode==="timeout"?"failed":"unknown")&&!content(summary),"latest recorded failure was hidden by an older passing measurement or visible status text");
  assert(!summary.props["aria-label"].includes("SYNTHETIC-DIAGNOSTIC")&&!cells[0].props["data-caption"].includes("SYNTHETIC-DIAGNOSTIC")&&summary.props["aria-label"].includes("点击查看详情"),"history tooltip exposed diagnostic paragraphs or lost its read-only disclosure");
  summary.props.onClick();
  const quality={snapshots:{[job.id]:snapshot},settings:{enabled:true,minimumScore:1,model:"synthetic-dialog-model",reasoningEffort:"high"},modelsAPI:async id=>({authorizationRevision:observationProof(id).authorizationRevision,models:[]}),settingsLoaded:true,actionBusy:"",error:"",verificationRequired:false,canSubmit(){return false;},async cancel(){cancels++;}};
  const dialog=renderComponent("AccountQualityDialog",{subject:job,quality,onClose(){closes++;},onCheck(){checks++;}}),diagnostic=usageClass(dialog,"quality-diagnostic")[0];
  assert(diagnostic&&content(usageNodes(diagnostic,"p")[0])===reason&&content(diagnostic).includes(errorCode),"read-only detail lost, shortened or misclassified the full latest diagnostic");
  assert(findButton(dialog,"开始检测").props.disabled&&!findButton(dialog,"取消"),"reading a terminal error gained an eligible invocation or cancellation");
  findMatching(dialog,node=>node.type==="button"&&node.props["aria-label"]==="关闭推理探针").props.onClick();
  assert(JSON.stringify(snapshot)===before,"moving diagnostics into details changed the retained observation");
 }
}
assert(opens===6&&closes===6&&checks===0&&cancels===0&&requests.length===0&&[...timers.values()].every(timer=>timer.delay===20000),"reading full diagnostic details invoked, cancelled or retried model content");unmount();assert(timers.size===0,"diagnostic details retained model metadata deadlines");
`)
}

func TestFrontendAccountQualityPresentationDialogRetainsExplicitActionsAndEligibility(t *testing.T) {
	vm := frontendInsightsVM(t, "components/account-quality.jsx")
	frontendPollingRun(t, vm, frontendUsageTreeQueries)
	frontendPollingRun(t, vm, `
renderComponent("AccountQualityDialog",{subject:observedAccount("synthetic-probe"),quality:{settings:{model:"synthetic-dialog-model",reasoningEffort:"high"},snapshots:{},modelsAPI:async id=>({authorizationRevision:observationProof(id).authorizationRevision,models:[]}),canSubmit(){return false;}},onCheck(){throw new Error("directory lookup started detection");},onClose(){}});
`)
	frontendPollingRun(t, vm, `
let checks=0,cancels=0,closes=0;
const nextAllowedAt="2026-11-04T12:00:00Z";
for(const [state,eligible,busy] of [["eligible",true,""],["coolingDown",false,""],["active",false,""],["active",false,"cancel"]]){
  const job={...observedAccount("synthetic-probe"),email:"synthetic@example.invalid"};
  const quality={snapshots:{[job.id]:{id:job.id,...observationProof(job.id),state,lastAttempt:{status:state==="active"?"running":"never"},nextAllowedAt,unavailableReason:state==="coolingDown"?"合成账号仍在冷却":""}},settings:{enabled:true,minimumScore:1,model:"synthetic-dialog-model",reasoningEffort:"high"},modelsAPI:async id=>({authorizationRevision:observationProof(id).authorizationRevision,models:[]}),settingsLoaded:true,actionBusy:busy,error:"",verificationRequired:false,canSubmit(ids){assert(ids.length===1&&ids[0]===job.id,"dialog checked a different account");return eligible;},async cancel(ids){assert(ids.length===1&&ids[0]===job.id,"dialog cancelled a different account");cancels++;}};
  const tree=renderComponent("AccountQualityDialog",{subject:job,quality,onClose(){closes++;},onCheck(){checks++;}});
  assert(requests.length===0&&[...timers.values()].every(timer=>timer.delay===20000),"opening details invoked model content or started probe polling");
  const trigger=findButton(tree,state==="active"?"检测中":"开始检测"),cancel=findButton(tree,"取消");
  assert(trigger&&trigger.props.disabled===!eligible,"dialog invocation bypassed qualification");
  assert(Boolean(cancel)===(state==="active"),"dialog removed or invented cancellation");
  if(cancel)assert(cancel.props.disabled===Boolean(busy),"dialog admitted duplicate cancellation");
  assert(content(tree).includes("下次可检测")&&content(tree).includes("题目与判定")&&content(tree).includes("结果仅供参考"),"details lost cooldown or score interpretation");
  if(state==="coolingDown")assert(content(tree).includes("合成账号仍在冷却"),"cooldown reason disappeared");
  if(state==="eligible")assert(content(tree).includes("消耗模型额度"),"explicit invocation lost cost disclosure");
  if(!trigger.props.disabled)trigger.props.onClick();
  if(cancel&&!cancel.props.disabled)cancel.props.onClick();
  const before=cancels;findMatching(tree,node=>node.type==="button"&&node.props["aria-label"]==="关闭推理探针").props.onClick();assert(cancels===before,"closing details cancelled accepted work");
}
assert(checks===1&&cancels===1&&closes===4&&requests.length===0&&[...timers.values()].every(timer=>timer.delay===20000),"dialog actions did not remain explicit and scoped");unmount();assert(timers.size===0,"model directory deadline survived close");
`)
}

// Browser hit targets, focus and visual fit are also checked with synthetic data.
func TestFrontendAccountQualityPresentationHistoryGridRemainsCompactAndAccessible(t *testing.T) {
	raw, err := os.ReadFile("../../web/src/components/account-quality.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(raw)
	row := regexp.MustCompile(`(?s)[.]account-quality[[:space:]]*[{]([^}]*)[}]`).FindStringSubmatch(css)
	if len(row) != 2 || regexp.MustCompile(`(?:^|;)[[:space:]]*(?:min-)?height[[:space:]]*:`).MatchString(row[1]) || strings.Contains(row[1], "grid-template-rows") {
		t.Fatal("empty probe rows reserve artificial placeholder lines")
	}
	for _, required := range []string{".quality-run-track", "repeat(5, 4px)", ".quality-run-bar", "width: 4px", "height: 14px", ".quality-state-summary:focus-visible", ".quality-run-activity", "prefers-reduced-motion", `data-outcome="passed"`, `data-outcome="incorrect"`, `data-outcome="failed"`} {
		if !strings.Contains(css, required) {
			t.Fatalf("missing grid affordance %q", required)
		}
	}
	for _, removed := range []string{".quality-history-grid", ".quality-history-cell", ".quality-verdict", ".quality-score", ".quality-result-pill", ".quality-meta-line", ".quality-label"} {
		if strings.Contains(css, removed) {
			t.Fatalf("obsolete single-result style remains: %s", removed)
		}
	}
}
