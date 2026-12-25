package console

import (
	"testing"

	"github.com/grafana/sobek"
)

func frontendCleanupPolicyVM(t *testing.T) *sobek.Runtime {
	t.Helper()
	vm := frontendMonitorEditorVM(t)
	frontendPollingRun(t, vm, `
const selectedAt="2026-12-24T01:02:03.000000001Z";
const observation={complete:true,sourceScope:"all",at:selectedAt,records:[{inScope:true,remoteId:"7",account:{name:"synthetic"}}]};
const connection={configured:true,baseUrl:"https://target.invalid",revision:"synthetic-connection",sub2apiUpload:{groupIds:[7]}};
const detail={policy:credentialPolicy,connection,running:false,observation};
let serial=0;
var crypto={randomUUID:()=>"cleanup-selection-"+(++serial)};
const writes=()=>requests.filter(r=>r.options.method==="POST");
function policyView(){
 hookCursor=0;hook=Insights.usePoolMonitor(poolOptions);
 const host=MonitorEditor.MonitorInventorySettings({token:"synthetic",target:"sub2api",policy:hook,recovery});
 const pane=findMatching(host,n=>n.type?.name==="InventoryPolicy");
 const tree=pane.type(pane.props);
 for(const fn of effectQueue.splice(0))fn();
 return tree;
}
hook.reload();replyPool(0,sub2PoolReady);
`)
	frontendPollingRun(t, vm, `policyView();`)
	frontendPollingRun(t, vm, `
assert(requests[1].url==="/api/inventory/targets/sub2api","incorrect target read");
const tag='"'+"a".repeat(64)+'"';
const headers={get:key=>key==="ETag"?tag:"no-store"};
requests[1].resolve({ok:true,status:200,headers,json:async()=>detail});
`)
	return vm
}

func TestFrontendCleanupSelectionStaysOnObservedScope(t *testing.T) {
	for _, change := range []string{"304", "same", "time", "source", "groups", "address"} {
		t.Run(change, func(t *testing.T) {
			vm := frontendCleanupPolicyVM(t)
			if err := vm.Set("change", change); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `
// Mimic keyed remounts for the one child rendered by this DOM-free fixture.
let mountedKey;
function removal(){
 const pane=findMatching(policyView(),n=>n.type?.name==="Sub2AccountRemoval");
 if(pane.props.key!==mountedKey){
   for(const slot of hookSlots.splice(hookCursor))slot.cleanup?.();
   mountedKey=pane.props.key;
 }
 const tree=pane.type(pane.props);
 for(const fn of effectQueue.splice(0))fn();
 return tree;
}
const picker=()=>find(removal(),"select"), remove=()=>findButton(removal(),"删除所选账号");
function choose(){picker().props.onChange({target:{value:"7"}});assert(!remove().props.disabled,"could not select synthetic row");}
let accept;
confirmAccepted=new Promise(resolve=>accept=resolve);
choose();remove().props.onClick();
fire(10000);
`)
			frontendPollingRun(t, vm, `
const refresh=requests.at(-1);
assert(refresh.options.method==="GET"&&refresh.options.headers["If-None-Match"]===tag,"selection caused a write or skipped conditional polling");
const next=JSON.parse(JSON.stringify(detail));
if(change==="time")next.observation.at="2026-12-24T01:02:03.000000002Z";
if(change==="source")next.observation.sourceScope="project";
if(change==="groups")next.connection.sub2apiUpload.groupIds=[9];
if(change==="address")next.connection.baseUrl="https://other.invalid";
if(change==="304")refresh.resolve({status:304,headers});else ok(refresh,next);
`)
			frontendPollingRun(t, vm, `
const unchanged=change==="304"||change==="same";
assert((picker().props.value==="7")===unchanged&&remove().props.disabled===!unchanged,"stale selection carried over or same read discarded selection");
accept(true);
`)
			frontendPollingRun(t, vm, `
if(!unchanged){
 assert(!writes().length,"open confirmation followed the new observation");
 choose();confirmAccepted=true;remove().props.onClick();
}
`)
			frontendPollingRun(t, vm, `
assert(writes().length===1&&writes()[0].url.endsWith("/delete-account"),"fresh choice did not submit exactly once");
const body=JSON.parse(writes()[0].options.body);
assert(body.observedAt===next.observation.at&&body.remoteId==="7"&&body.configRevision===next.connection.revision&&body.policyRevision===next.policy.revision,"selection lost observed version");
`)
		})
	}
}

func TestFrontendCleanupPolicyUsesOriginalReceipt(t *testing.T) {
	vm := frontendCleanupPolicyVM(t)
	frontendPollingRun(t, vm, `
const clean=findButton(policyView(),"执行清理");
assert(clean&&!clean.props.disabled,"missing cleanup action");
clean.props.onClick();clean.props.onClick();
assert(writes().length===1&&writes()[0].url.endsWith("/cleanup"),"repeated cleanup");
const original=JSON.parse(writes()[0].options.body);
const deleted={operationId:original.operationId,remoteId:"7",outcome:"deleted",code:"delete_confirmed"};
const final={...original,target:"sub2api",action:"cleanup",code:"cleanup_complete",cleaned:1,pending:0,
 cleanupDispatched:1,cleanupResults:[deleted],finishedAt:"2026-12-24T01:02:04Z"};
const conflict={...final,cleanupResults:[{...deleted,outcome:"unknown",code:"delete_unknown"}]};
ok(writes()[0],conflict);
function recheck(receipt){
 const tree=policyView(), button=findButton(tree,"核对本地回执");
 assert(button&&recovery.runs.sub2api?.id===original.operationId&&!content(tree).includes("清理巡检完成")&&findButton(tree,"执行清理").props.disabled,
  "contradiction cleared the pending operation or claimed cleanup completion");
 button.props.onClick();
 const read=requests.at(-1);
 assert(read.options.method==="GET"&&read.url.startsWith("/api/inventory/runs?")&&read.url.includes("operationId="+original.operationId),"wrong receipt read");
 ok(read,{items:[receipt],total:1});
}
`)
	frontendPollingRun(t, vm, `recheck(conflict);`)
	frontendPollingRun(t, vm, `recheck({...final,uncertain:true});`)
	frontendPollingRun(t, vm, `
const partial={...final,code:"delete_rejected",cleanupDispatched:2,cleanupResults:[deleted,{...deleted,remoteId:"8",outcome:"rejected",code:"delete_rejected",httpStatus:409}]};
recheck(partial);
`)
	frontendPollingRun(t, vm, `
const settled=policyView();
assert(!recovery.runs.sub2api&&!findButton(settled,"核对本地回执")&&content(settled).includes("拒绝删除")&&writes().length===1,
 "valid partial result blocked or a cleanup POST repeated");
`)
}

func TestFrontendCleanupSelectedReceiptRejectsContradictions(t *testing.T) {
	vm := frontendBrowserVM(t, "inventory")
	frontendPollingRun(t, vm, `
const at="2026-12-24T01:02:03.000000001Z";
const expected={id:"selected-delete",target:"sub2api",action:"delete-account",remoteId:"7",observedAt:at,policyRevision:4,configRevision:"original"};
const row={operationId:expected.id,remoteId:"7",observedAt:at,outcome:"deleted",code:"delete_confirmed"};
const result={...expected,operationId:expected.id,selectedAt:at,finishedAt:"2026-12-24T01:02:04Z",cleaned:1,cleanupDispatched:1,pending:0,code:row.code,cleanupResults:[row]};
for (const flags of [{uncertain:true},{ok:false},{success:false},{outcome:"unknown"},{outcome:"not_accepted"}]) {
 const receipt={...result,...flags};
 assert(!Browser.matchesRun(receipt,expected)&&!Browser.runFinished(receipt)&&!Browser.consistentSelectedDeletion(receipt),
  "contradictory selected deletion settled "+JSON.stringify(flags));
}
const confirmed={...result,uncertain:false,ok:true,success:true};
assert(Browser.matchesRun(confirmed,expected)&&Browser.runFinished(confirmed),"valid selected deletion was blocked");
`)
}

func TestFrontendCleanupUncertaintyOverridesAdmissionRefusal(t *testing.T) {
	vm := frontendBrowserVM(t, "inventory")
	frontendPollingRun(t, vm, `
const cases=[[409,true],[503,true],[503,false]], errors=[];
let sent=0;
var fetch=async()=>{
 const [status,uncertain]=cases[sent++];
 return {ok:false,status,json:async()=>({code:"busy",outcome:"not_accepted",uncertain})};
};
for (const test of cases) Browser.inventoryRequest("synthetic","targets/sub2api/delete-account",{method:"POST",body:{operationId:"selected-delete"}}).catch(e=>errors.push(e));
`)
	frontendPollingRun(t, vm, `
assert(sent===cases.length&&errors.length===sent,"failed requests were repeated or accepted");
for(const [i,[status,uncertain]] of cases.entries()){
 const e=errors[i];
 assert(e.status===status&&e.uncertain===uncertain&&e.message.includes(uncertain?"待核实":"未受理")&&(!uncertain||!e.message.includes("未受理")),
  "uncertainty lost at admission "+status+" "+e.message);
}
`)
}
