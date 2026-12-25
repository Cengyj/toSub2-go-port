package console

import "testing"

func TestFrontendAccountPollingSummaryScopeAndReturn(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/serverState.js")
	frontendPollingRun(t, vm, accountPollingScopeFixture)
	frontendPollingRun(t, vm, `ok(requests[0],snapshot("before")); `)
	frontendPollingRun(t, vm, `
var publishes=published, nav=-1;
props={...props,summaryOnly:true,setTotal:value=>nav=value};
refresh=renderAccounts();
`)
	frontendPollingRun(t, vm, `
assert(requests.length===2&&requests[1].url==="/api/account-summary"&&!requests[1].options.method,"hidden page still fetching selection");
ok(requests[1],{total:0});
`)
	frontendPollingRun(t, vm, `
assert(nav===0&&presented.connected&&published===publishes&&presented.jobs[0].id==="before","summary mutated detail or lost explicit zero");
fire(900);
`)
	frontendPollingRun(t, vm, `ok(requests[2],{total:-1})`)
	frontendPollingRun(t, vm, `
assert(!presented.connected&&presented.error&&nav===0&&published===publishes,"invalid summary appeared usable");
refresh();
`)
	frontendPollingRun(t, vm, `ok(requests[3],{total:82});`)
	frontendPollingRun(t, vm, `
assert(presented.connected&&!presented.error&&nav===82,"summary did not recover");
refresh();refresh();
`)
	frontendPollingRun(t, vm, `
assert(requests.length===5,"refresh overlap");
var stale=refresh;props={...props,summaryOnly:false,page:2,emailFilter:["current@example.test"]};refresh=renderAccounts(false);
ok(requests[4],{total:999});
`)
	frontendPollingRun(t, vm, `
assert(nav===82&&published===publishes,"late summary won during render");
for(const run of effectQueue.splice(0))run();stale();stale.invalidate();
`)
	frontendPollingRun(t, vm, `
assert(requests.length===6&&requests[5].options.method==="POST"&&requests[5].url==="/api/jobs/query?selection=compact","no immediate scoped page verification");
const after=snapshot("after",2);after.pagination.totalAll=90;ok(requests[5],after);
`)
	frontendPollingRun(t, vm, `
assert(nav===90&&presented.jobs[0].id==="after"&&presented.selection[1].id==="after","details not adopted together");
refresh=renderAccounts();assert(refresh.verified,"current page not verified");
refresh();
`)
	frontendPollingRun(t, vm, `props={...props,summaryOnly:true};refresh=renderAccounts();ok(requests[6],snapshot("stale-detail"));`)
	frontendPollingRun(t, vm, `
assert(nav===90&&presented.jobs[0].id==="after"&&requests[7].url==="/api/account-summary","stale full list replaced summary");
document.hidden=true;fireEvent("document:visibilitychange");
assert(requests[7].options.signal.aborted&&timers.size===0,"hidden summary leaked reads");
navigator.onLine=false;fireEvent("window:offline");
assert(!presented.connected&&presented.error.includes("离线"),"missing disconnect");
document.hidden=false;fireEvent("document:visibilitychange");
navigator.onLine=true;fireEvent("window:online");
`)
	frontendPollingRun(t, vm, `assert(requests.length===9,"reconnect duplicated a read");ok(requests[8],{total:51});`)
	frontendPollingRun(t, vm, `
assert(presented.connected&&nav===51,"reconnect did not recheck count");
unmount();assert(timers.size===0&&[...events.values()].every(e=>e.size===0),"subscription leaked");
`)
}

func TestFrontendAccountPollingSummaryRefusalNeverReadsDetails(t *testing.T) {
	for _, directory := range []bool{false, true} {
		for _, status := range []int{403, 404, 405} {
			vm := frontendInsightsVM(t, "hooks/serverState.js")
			if err := vm.Set("directory", directory); err != nil {
				t.Fatal(err)
			}
			if err := vm.Set("status", status); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, accountPollingScopeFixture)
			frontendPollingRun(t, vm, `ok(requests[0],snapshot("retained"));`)
			frontendPollingRun(t, vm, `
const route=directory?"/api/account-directory/summary":"/api/account-summary";
const prior=published;
props={...props,directory,summaryOnly:true};refresh=renderAccounts();`)
			frontendPollingRun(t, vm, `
assert(requests[1].url===route,"wrong summary route");
requests[1].resolve({ok:false,status,json:async()=>({error:"summary unavailable"})});`)
			frontendPollingRun(t, vm, `
assert(requests.length===2&&!presented.connected&&!timers.size,"summary refusal triggered a detail read or retry: "+route+" "+status);
assert(published===prior&&presented.jobs[0].id==="retained","summary refusal replaced verified details");
refresh();`)
			frontendPollingRun(t, vm, `
assert(requests.length===3&&requests[2].url===route,"refresh changed the summary contract");
props={...props,token:"new-token"};refresh=renderAccounts();`)
			frontendPollingRun(t, vm, `
assert(requests.length===4&&requests[3].url===route&&requests[2].options.signal.aborted,"summary owner was not replaced");
unmount();assert(!timers.size,"summary refusal leaked timers");`)
		}
	}
}

func TestFrontendAccountPollingPausesExpandedLogsWithoutLosingHistory(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/jobLogs.js")
	frontendPollingRun(t, vm, frontendLogPagesHarness)
	frontendPollingRun(t, vm, `
options={...options,archiveId:"",active:true,job:{id:"one",accountRecordVersion:"record-A",status:"running"}};
var logs=renderPages();`)
	frontendPollingRun(t, vm, `ok(requests[0],logPage("current",[],true,"earlier"));`)
	frontendPollingRun(t, vm, `logs=renderPages();fire(1800);`)
	frontendPollingRun(t, vm, `
options.active=false;renderPages();
assert(requests[1].options.signal.aborted && !timers.size,"background log polling continued");
ok(requests[1],logPage("late"));`)
	frontendPollingRun(t, vm, `options.active=true;logs=renderPages();assert(logs.logs==="current","hidden read overwrote logs");`)
	frontendPollingRun(t, vm, `ok(requests[2],logPage("verified",[],true,"earlier"));`)
	frontendPollingRun(t, vm, `logs=renderPages();logs.loadEarlier();`)
	frontendPollingRun(t, vm, `ok(requests[3],logPage("older",[],true,"oldest"));`)
	frontendPollingRun(t, vm, `options.active=false;renderPages();options.active=true;logs=renderPages();`)
	frontendPollingRun(t, vm, `
logs=renderPages();assert(!logs.loading && !timers.size && logs.logs==="older\nverified" && logs.pollingPaused && requests.length===4,"return lost a paused history");
logs.loadEarlier();`)
	frontendPollingRun(t, vm, `assert(requests[4].url.endsWith("before=oldest"),"original cursor not retained");ok(requests[4],logPage("oldest"));`)
	frontendPollingRun(t, vm, `logs=renderPages();logs.refresh();renderPages();`)
	frontendPollingRun(t, vm, `assert(requests.length===6 && requests[5].url==="/api/jobs/one/logs","explicit refresh did not resume");unmount();assert(!timers.size,"log read leaked");`)
}

func TestFrontendAccountPollingKeepsDiscoveryWarningSeparateFromConnection(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/serverState.js")
	frontendPollingRun(t, vm, accountPollingScopeFixture)
	frontendPollingRun(t, vm, `ok(requests[0],{...snapshot("saved"),discoveryIncomplete:true});`)
	frontendPollingRun(t, vm, `
refresh=renderAccounts();assert(refresh.discoveryIncomplete && presented.connected && !presented.error && presented.jobs[0].id==="saved","usable rows and incomplete discovery were conflated");
var nav=0;props={...props,summaryOnly:true,setTotal:n=>nav=n};refresh=renderAccounts();`)
	frontendPollingRun(t, vm, `ok(requests[1],{total:20,discoveryIncomplete:"false"});`)
	frontendPollingRun(t, vm, `
refresh=renderAccounts();assert(nav===0 && refresh.discoveryIncomplete && refresh.readFailure,"malformed warning published partial state");refresh();`)
	frontendPollingRun(t, vm, `ok(requests[2],{total:21});`)
	frontendPollingRun(t, vm, `refresh=renderAccounts();assert(nav===21 && !refresh.discoveryIncomplete && !refresh.readFailure && presented.connected, "successful scan did not release warning");unmount();`)
}

func TestFrontendAccountPollingMissingCompactStatisticsIsNotZero(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/serverState.js")
	frontendPollingRun(t, vm, accountPollingScopeFixture)
	frontendPollingRun(t, vm, `ok(requests[0],compactSnapshot());`)
	frontendPollingRun(t, vm, `
assert(presented.connected&&presented.stats.completed===1,"initial count");
var saved=published;
refresh();`)
	frontendPollingRun(t, vm, `ok(requests.at(-1),{...compactSnapshot(),stats:null});`)
	frontendPollingRun(t, vm, `
assert(!presented.connected && presented.stats.completed===1 && published===saved,"null compact statistics published as zeros");
refresh();`)
	frontendPollingRun(t, vm, `ok(requests.at(-1),{...compactSnapshot(),stats:undefined});`)
	frontendPollingRun(t, vm, `
assert(!presented.connected && presented.stats.completed===1 && published===saved,"missing compact statistics published");
refresh();`)
	frontendPollingRun(t, vm, `ok(requests.at(-1),{jobs:[]});`)
	frontendPollingRun(t, vm, `
assert(!presented.connected && presented.stats.completed===1 && published===saved,"unmarked response replaced verified statistics");unmount();`)
}

func TestFrontendAccountPollingResourceCycles(t *testing.T) {
	// Exercise setup, 40 alternating data passes, suspension, and release on
	// fresh mounted hooks. Keep timer deadlines separate from command state.
	for cycle := range 5 {
		vm := frontendInsightsVM(t, "hooks/serverState.js")
		frontendPollingRun(t, vm, accountPollingScopeFixture+`
var nav=0;
props={...props,setTotal:n=>nav=n};
const listenerCount=()=>[...events.values()].reduce((sum,list)=>sum+list.size,0);
`)
		for i := range 40 {
			frontendPollingRun(t, vm, `
assert(timers.size===1&&listenerCount()===3,"more than one deadline or listener set");
{ const r=requests.at(-1);
assert(!r.options.signal.aborted && !r.options.method,"inactive read or mutation");
ok(r, props.summaryOnly?{total:40}:snapshot("seen")); }`)
			frontendPollingRun(t, vm, `
assert(presented.connected && timers.size===1 && listenerCount()===3,"steady read leaked resources");
props={...props,summaryOnly:!props.summaryOnly};
refresh=renderAccounts();`)
			if i%5 == 4 {
				frontendPollingRun(t, vm, `
document.hidden=true;fireEvent("document:visibilitychange");
assert(requests.at(-1).options.signal.aborted&&timers.size===0,"deferred read kept a timer while suspended");
document.hidden=false;fireEvent("document:visibilitychange");`)
			}
		}
		frontendPollingRun(t, vm, `
assert(requests.length===49&&nav===40&&presented.jobs[0].id==="seen","missed refresh or duplicate dispatch");
unmount();
assert(requests.at(-1).options.signal.aborted&&timers.size===0&&listenerCount()===0,"unmount retained polling");
refresh();refresh.invalidate();fireEvent("window:online");
assert(requests.length===49,"dead owner dispatched a read");`)
		t.Logf("cycle=%d accepted_reads=40 dispatches=49 max_timers=1 active_listeners=3 stopped_timers=0 stopped_listeners=0", cycle+1)
	}
}
