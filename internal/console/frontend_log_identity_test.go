package console

import "testing"

func TestFrontendLogDisclosureDoesNotFollowReusedJobID(t *testing.T) {
	vm := frontendAppVM(t)
	frontendPollingRun(t, vm, `
location.hash="#accounts";render();
const original={id:"one",email:"synthetic@example.invalid",createdAt:"2026-12-01T00:00:00.000000001Z",accountVersion:"operation-A",accountRecordVersion:"record-A"};
function rowFor(row){appState.setJobs([row]);appState.setJobSelectionIndex([row]);return find(render(),"JobRow");}
const old=rowFor(original).props.onToggleLogs;old();
const live={...original,accountVersion:"operation-B",manualExpiresAt:"2030-01-01T00:00:00Z"};
assert(rowFor(live).props.expanded&&find(render(),"JobLogs").props.job===live,"live operation update closed the log disclosure");
const replaced={...live,createdAt:"2026-12-01T00:00:00.000000002Z",accountRecordVersion:"record-B"};
const next=rowFor(replaced);
assert(!next.props.expanded&&!find(render(),"JobLogs"),"replacement inherited expanded logs");
old();assert(!find(render(),"JobLogs"),"stale button selected another owner");
next.props.onToggleLogs();assert(find(render(),"JobLogs").props.job===replaced,"new owner could not explicitly open logs");
old();assert(find(render(),"JobLogs").props.job===replaced,"old click closed the new owner's logs");
const switched={...replaced,email:"other@example.invalid",accountRecordVersion:"record-C"};
assert(!rowFor(switched).props.expanded,"same timestamp with different email inherited old disclosure");`)
}

func TestFrontendLogReadKeepsHistoryBoundToOneRecord(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/jobLogs.js")
	frontendPollingRun(t, vm, frontendLogPagesHarness+`
options={...options,archiveId:"",job:{id:"one",email:"one@example.invalid",createdAt:"2026-12-01T00:00:00Z",status:"running",accountRecordVersion:"record-A",accountVersion:"operation-A"}};
function ownedLog(owner,text){return {...logPage(text,[],true,"cursor"),accountRecordVersion:owner};}
var hook=renderPages();`)
	frontendPollingRun(t, vm, `
assert(requests.length===1&&requests[0].url==="/api/jobs/one/logs"&&requests[0].options.headers["X-Account-Record-Version"]==="record-A","first page did not bind its stable owner");
ok(requests[0],ownedLog("record-A","initial"));`)
	frontendPollingRun(t, vm, `
options.job={...options.job,accountVersion:"operation-B"};var previous=renderPages();
assert(requests.length===1&&previous.logs==="initial","ordinary progress reset log history");
previous.loadEarlier();previous.loadEarlier();`)
	frontendPollingRun(t, vm, `
assert(requests.length===2&&requests[1].options.headers["X-Account-Record-Version"]==="record-A","cursor request lost owner or duplicated");
options.job={...options.job,email:"other@example.invalid",accountRecordVersion:"record-B"};hook=renderPages();
assert(!hook.logs&&requests[1].options.signal.aborted,"same job ID inherited history or old cursor");
previous.loadEarlier();previous.refresh();renderPages();`)
	frontendPollingRun(t, vm, `
assert(requests.length===3&&!requests[2].options.signal.aborted&&requests[2].options.headers["X-Account-Record-Version"]==="record-B","stale control affected current log read");
ok(requests[2],ownedLog("record-B","current"));ok(requests[1],ownedLog("record-A","late history"));`)
	frontendPollingRun(t, vm, `
hook=renderPages();assert(hook.logs==="current"&&!hook.historyLoaded,"late page crossed into replacement record");hook.loadEarlier();`)
	frontendPollingRun(t, vm, `ok(requests[3],{...ownedLog("record-A","wrong account"),hasMore:false,nextBefore:undefined});`)
	frontendPollingRun(t, vm, `
hook=renderPages();assert(hook.error&&hook.logs==="current"&&!hook.historyLoaded,"unrelated page was merged");
hook.refresh();renderPages();`)
	frontendPollingRun(t, vm, `ok(requests[4],{...ownedLog("record-B","wrong ID"),id:"other"});`)
	frontendPollingRun(t, vm, `
hook=renderPages();assert(hook.error&&hook.logs==="current","reply for another ID was adopted");
unmount();assert(!timers.size,"log timer leaked");`)
}

func TestFrontendLogReadRequiresDisplayedAccountAndStableVersion(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/jobLogs.js")
	frontendPollingRun(t, vm, frontendLogPagesHarness+`
options={...options,archiveId:"",job:{id:"one",email:"old@example.invalid",createdAt:"2026-12-01T00:00:00.000000001Z"}};
for(const bad of [undefined, null, "", " ", " record-A", "a".repeat(257)]) {
 options.job={...options.job,accountRecordVersion:bad};
 renderPages();const current=renderPages();
 assert(!requests.length&&!timers.size&&current.error&&!current.logs,"incomplete account version authorized a log read");
}
options.job={...options.job,id:"other",accountRecordVersion:"record-A"};renderPages();
assert(!requests.length&&renderPages().error,"a different displayed job authorized this read");
options.job={...options.job,id:"one"};renderPages();`)
	frontendPollingRun(t, vm, `ok(requests[0],logPage("old"));`)
	frontendPollingRun(t, vm, `
assert(renderPages().logs==="old","valid owner did not open");
options.job={...options.job,createdAt:"2026-12-01T00:00:00.000000002Z"};
assert(!renderPages().logs,"timestamp change kept old data");`)
	frontendPollingRun(t, vm, `
options.job={...options.job,email:"different@example.invalid"};renderPages();
assert(requests[1].options.signal.aborted,"account replacement did not retire first read");`)
	frontendPollingRun(t, vm, `ok(requests[2],logPage("new"));ok(requests[1],logPage("late"));`)
	frontendPollingRun(t, vm, `
assert(renderPages().logs==="new","late account read was adopted");
options.job={...options.job,accountRecordVersion:undefined};renderPages();
const incomplete=renderPages();assert(!incomplete.logs&&incomplete.error&&!timers.size&&requests.length===3,"unverified row kept earlier logs or polling");unmount();`)
}

func TestFrontendLogsRejectIncompleteOrMismatchedReceipts(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/jobLogs.js")
	frontendPollingRun(t, vm, frontendLogPagesHarness+`
const active={id:"one",accountRecordVersion:"record-A",logs:"current",entries:[],hasMore:false};
const archive={id:"one",archiveId:"archive-one",logs:"archived",entries:[],hasMore:false};
const mixed={...active,...archive};
for(const [row,selected,expected] of [
  [active,false,true],[archive,true,true],[active,true,false],[archive,false,false],[mixed,true,false],[mixed,false,false],
  [{...active,id:undefined},false,false],[{...archive,id:undefined},true,false],
  [{...active,accountRecordVersion:undefined},false,false],[{...active,accountRecordVersion:null},false,false],
  [{...archive,archiveId:"archive-two"},true,false],[{...archive,archiveId:null},true,false],
  [{...archive,archiveId:undefined},true,false],[{...active,accountRecordVersion:"record-B"},false,false],
  [{...active,entries:null},false,false],[{...active,entries:[null]},false,false],[{...archive,entries:[{message:"unverified"}]},true,false],
  [{...archive,hasMore:undefined},true,false],[{...active,hasMore:true},false,false],
  [{...active,nextBefore:"stale"},false,false],[{...archive,warning:1},true,false],
]){
 let accepted=true;
 try {Insights.validateLogPage(row,"one",selected?"archive-one":"",selected?undefined:"record-A")} catch {accepted=false}
 assert(accepted===expected,"typed log receipt did not match its selected source");
}
var hook=renderPages();`)
	frontendPollingRun(t, vm, `ok(requests[0],{...logPage("active"),accountRecordVersion:"active-record"});`)
	frontendPollingRun(t, vm, `
hook=renderPages();assert(hook.error&&!hook.logs,"active page was displayed in the recycle bin");
hook.refresh();renderPages();`)
	frontendPollingRun(t, vm, `ok(requests[1],{...logPage("wrong group"),archiveId:"archive-two"});`)
	frontendPollingRun(t, vm, `
hook=renderPages();assert(hook.error&&!hook.logs,"another recycle group was displayed");
hook.refresh();renderPages();`)
	frontendPollingRun(t, vm, `ok(requests[2],{...logPage("current",[],true,"older"),archiveId:"archive-one"});`)
	frontendPollingRun(t, vm, `hook=renderPages();assert(!hook.error&&hook.logs==="current","correct group was not accepted");hook.loadEarlier();`)
	frontendPollingRun(t, vm, `ok(requests[3],{...logPage("unbound"),archiveId:undefined});`)
	frontendPollingRun(t, vm, `hook=renderPages();assert(hook.logs==="current"&&hook.error&&hook.hasMore&&!hook.historyLoaded,"unbound earlier page changed confirmed logs");unmount();`)
}

func TestFrontendJobLogsStaleCopyHandlerCannotCopyOldAccount(t *testing.T) {
	vm := frontendInsightsVM(t, "components/job-logs.jsx")
	frontendPollingRun(t, vm, logProgressComponentFixture)
	frontendPollingRun(t, vm, `ok(requests[0],{id:"one",accountRecordVersion:"record-A",logs:"old owner",entries:[],hasMore:false});`)
	frontendPollingRun(t, vm, `
rerender();var oldCopy=findMatching(tree,n=>n.props?.["aria-label"]==="复制当前显示的日志").props.onClick;
props.job={...props.job,email:"new@example.invalid",accountRecordVersion:"new-record"};rerender();oldCopy();
assert(!copied.length,"old copy event reached the clipboard");`)
	frontendPollingRun(t, vm, `ok(requests[1],{id:"one",accountRecordVersion:"new-record",logs:"new owner",entries:[],hasMore:false});`)
	frontendPollingRun(t, vm, `rerender();oldCopy();rawCopy();`)
	frontendPollingRun(t, vm, `
assert(copied.length===1&&copied[0].includes("new owner")&&!copied[0].includes("old owner"),"copy used a retired record or stayed blocked");
unmount();assert(!timers.size,"copy left a timer");`)
}
