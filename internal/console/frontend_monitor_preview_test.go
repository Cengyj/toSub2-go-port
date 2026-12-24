package console

import (
	"encoding/json"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/replenish"
)

func frontendMonitorPreviewData(t *testing.T) string {
	t.Helper()
	at := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	local := 2
	preview := replenish.Run{Action: "preview", OperationID: "preview-original", Target: "cpa", At: at, FinishedAt: at.Add(time.Minute),
		Code: "plan_ready", Trigger: "count_low", Planned: 4, LocalCandidates: &local,
		AccountPlan: []replenish.AccountCandidate{
			{SourceID: "private-source-1", JobID: "private-job-1", AccountID: "private-account-1", Email: "private-1@example.invalid", AuthorizationID: "private-grant-1"},
			{SourceID: "private-source-2", JobID: "private-job-2", AccountID: "private-account-2", Email: "private-2@example.invalid", AuthorizationID: "private-grant-2"},
		},
		CandidatePlan: []inventory.Selection{{ID: "credential-b", Revision: 2}, {ID: "credential-a", Revision: 1}},
		PolicySnapshot: &replenish.RunPolicy{SourcePreference: "accounts_first",
			PreUploadReview: replenish.PreUploadReview{Enabled: true, Count: 2, IntervalSeconds: 10}},
	}
	limited := preview
	limited.Code, limited.Planned, limited.LocalCandidates = "inventory_limited", 1, new(int)
	limited.CandidatePlan, limited.AccountPlan = nil, preview.AccountPlan[:1]
	limited.StockShortfall = &replenish.StockShortfall{Total: 1, Paused: 1}
	data, err := json.Marshal([]replenish.Run{preview, limited})
	if err != nil {
		t.Fatal(err)
	}
	return "const [previewReceipt,accountLimited]=" + string(data) + ";" + `
function expandPreview(tree){
 if(!tree||typeof tree!=="object")return tree;
 if(Array.isArray(tree))return tree.map(expandPreview);
 if(typeof tree.type==="function"&&["CandidatePlan","PreviewResult"].includes(tree.type.name))return expandPreview(tree.type(tree.props));
 return {...tree,props:{...tree.props,children:expandPreview(tree.props?.children)}};
}
function checkCandidates(tree,expected){
 const list=findMatching(tree,n=>n.type==="ol"&&n.props["aria-label"]==="补充候选顺序");
 if(!expected.length){assert(!list,"invented a candidate plan");return;}
 assert(list,"candidate plan missing");
 const rows=list.props.children.flat(Infinity).filter(n=>n?.type==="li");
 assert(rows.length===expected.length,"candidate count omitted one source");
 for(const [index,name] of expected.entries()){
  const row=rows[index];
  assert(content(row).startsWith(String(index+1)+".")&&content(row).includes(name),"wrong position or identity: "+name);
  assert(row.props["data-candidate-id"]===(name.startsWith("credential-")?name:undefined),"credential binding lost or account exposed as inventory");
 }
 assert(!JSON.stringify(list).includes("private-"),"preview leaked account identity in text, title, key or attributes");
 assert(content(tree).includes("未登录")&&content(tree).includes("未发送")&&content(tree).includes("重新核实"),"preview implied login, dispatch or guaranteed execution");
}
`
}

func TestFrontendMonitorPreviewHistoryUsesSnapshotOrderAndAnonymousAccounts(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "inventory/runExpanded")
	frontendPollingRun(t, vm, frontendMonitorPreviewData(t)+`
function historyPreview(patch={}){
 const run={...previewReceipt,...patch};
 const before=JSON.stringify(run);
 const tree=expandPreview(RepairUI.RunExpandedBody({run,id:"preview-detail",headingId:"preview-heading",clockText:()=>"00:00"}));
 assert(JSON.stringify(run)===before,"history modified the original candidate order");
 return tree;
}
const credentials=["credential-b","credential-a"],accounts=["账号 1","账号 2"];
const mixed=historyPreview();
checkCandidates(mixed,[...accounts,...credentials]);
assert(content(mixed).includes("本次预览未执行上传")&&content(mixed).includes("4 条"),"existing preview receipt lost its delivery disclaimer or total");
for(const policySnapshot of [undefined,{}, {sourcePreference:""}, {sourcePreference:"credentials_first"}])
 checkCandidates(historyPreview({target:"sub2api",policySnapshot}),[...credentials,...accounts]);
checkCandidates(historyPreview({planned:2,localCandidates:0,candidatePlan:undefined}),accounts);
checkCandidates(historyPreview({planned:2,accountPlan:undefined}),credentials);
checkCandidates(historyPreview({planned:0,candidatePlan:[],accountPlan:[]}),[]);
for(const patch of [{accountPlan:[null,{}]}, {planned:3}, {policySnapshot:{sourcePreference:"unavailable"}}]){
 const malformed=historyPreview(patch);
 checkCandidates(malformed,[]);
 assert(content(malformed).includes("请重新预览"),"an incomplete or ambiguous plan was presented as authoritative");
}
for(const action of ["execute","automatic","cleanup-preview"])checkCandidates(historyPreview({action}),[]);
assert(requests.length===0,"rendering history performed a request");
`)
}

func TestFrontendMonitorPreviewShortfallCountsBothSources(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "inventory/runExpanded")
	frontendPollingRun(t, vm, frontendMonitorPreviewData(t)+`
function shortage(run,expected,stockText){
 const tree=expandPreview(RepairUI.RunExpandedBody({run,id:"short",headingId:"short-heading",clockText:()=>"00:00"}));
 checkCandidates(tree,expected);
 const text=content(tree);
 assert(text.includes(stockText),"credential stock totals were lost");
 assert(text.includes("只能补足部分缺口"),"missing partial plan explanation");
 assert(text.includes("可领取的凭证只能补足")===!run.accountPlan,"account contribution attributed to credential stock");
}
assert(!Object.hasOwn(accountLimited,"candidatePlan")&&accountLimited.localCandidates===0,"account-only receipt fixture lost its wire shape");
shortage(accountLimited,["账号 1"],"已暂停 1 条");
shortage({...accountLimited,stockShortfall:{total:0,pending:0,paused:0}},["账号 1"],"库存为 0 条");
shortage({...previewReceipt,code:"inventory_limited",stockShortfall:{total:3,pending:1,paused:0}},
 ["账号 1","账号 2","credential-b","credential-a"],"待启用 1 条");
shortage({...previewReceipt,code:"inventory_limited",planned:2,accountPlan:undefined,stockShortfall:{total:2,pending:0,paused:0}},
 ["credential-b","credential-a"],"本轮本地库存 2 条");
shortage({...accountLimited,stockShortfall:undefined},["账号 1"],"");
assert(requests.length===0,"shortfall presentation started work");
`)
}

func TestFrontendMonitorPreviewInlineUsesReceiptInsteadOfLivePreference(t *testing.T) {
	for _, first := range []string{"monitor-connection", "target-policy"} {
		t.Run(first, func(t *testing.T) {
			vm := frontendMonitorEditorVM(t)
			if err := vm.Set("targetFirst", first == "target-policy"); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, frontendMonitorPreviewData(t)+`
globalThis.crypto={randomUUID:()=>previewReceipt.operationId};
hook.reload();replyPool(0,poolReady);
`)
			frontendPollingRun(t, vm, `editor();`)
			frontendPollingRun(t, vm, `
const detail={running:false,policy:{...poolReady.inventoryPolicies.cpa,configRevision:"synthetic-at-last-save"},
 connection:{configured:true,revision:"synthetic-connection"}};
ok(requests[1],detail);
`)
			frontendPollingRun(t, vm, `
const trigger=findButton(editor(),"预览补充计划");
assert(!trigger.props.disabled,"fixture failed to reach preview");trigger.props.onClick();
assert(requests[2]?.url==="/api/inventory/targets/cpa/preview"&&requests[2].options.method==="POST","preview did not use the existing endpoint");
const body=JSON.parse(requests[2].options.body);
ok(requests[2],{...previewReceipt,...body,policySnapshot:{...previewReceipt.policySnapshot,sourcePreference:"credentials_first"}});
`)
			frontendPollingRun(t, vm, `
function panel(){return expandPreview(findMatching(editor(),n=>n.props?.id==="policy-preview-feedback"));}
const result=panel();
assert(content(result).includes("预计补充 4 条")&&content(result).includes("每条额外复核 2 次")&&findButton(result,"查看本次记录"),"existing preview readout or record link missing");
checkCandidates(result,["credential-b","credential-a","账号 1","账号 2"]);
`)
			frontendPollingRun(t, vm, `
assert(requests.length===4&&requests[3].url==="/api/inventory/targets/cpa"&&requests[3].options.method==="GET","candidate display added work beyond the normal status refresh");
hook.refresh();
assert(requests.length===5&&requests[4].url==="/api/pool-monitor","monitor refresh was not independent");
assert(content(panel()).includes("预计补充 4 条"),"matching preview disappeared during refresh");
const nextPool=poolWith(poolReady,"cpa",targetFirst?{revision:2,inventory:{revision:2}}:{cpaRevision:2,inventory:{configRevision:"synthetic-changed"}});
const nextDetail=targetFirst?{...detail,policy:{...detail.policy,revision:2}}:{...detail,connection:{configured:true,revision:"synthetic-changed"}};
if(targetFirst)ok(requests[3],nextDetail);else replyPool(4,nextPool);
`)
			frontendPollingRun(t, vm, `
function expectOutdated(){
 const view=panel();
 assert(content(view).includes("请重新预览")&&!content(view).includes("预计补充 4 条"),"old preview survived newer policy or connection");
 assert(findButton(view,"查看本次记录"),"outdated preview lost original receipt link");
 checkCandidates(view,[]);
}
expectOutdated();
if(targetFirst)replyPool(4,nextPool);else ok(requests[3],nextDetail);
`)
			frontendPollingRun(t, vm, `
expectOutdated();
assert(requests.length===5,"version changes started additional work");
unmount();
`)
		})
	}
}
