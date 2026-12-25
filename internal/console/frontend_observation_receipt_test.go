package console

import "testing"

// An explicit refresh is a partition of the submitted subjects, independent
// of paging and response order. Global probes have no client-side subject set.
func TestFrontendObservationReceiptPartitions(t *testing.T) {
	for _, module := range []string{"insightRefresh", "accountQuality"} {
		t.Run(module, func(t *testing.T) {
			vm := frontendBrowserVM(t, module)
			frontendPollingRun(t, vm, `
const probe=!!Browser.validateQualityReceipt;
const validate=Browser.validateQualityReceipt || Browser.validateInsightRefreshReceipt;
const key=probe?"checkId":"queryId", account="a".repeat(64), credential="credential:"+account;
const scope=[credential,"other",account];
const base={[key]:"synthetic-1",accepted:[account],merged:[credential],skipped:[{id:"other",reason:"不可用"}]};
const failures=[];
function check(name,patch,expected,ids=scope) {
  const value={...base,...patch}, before=JSON.stringify(value);
  let returned, failure;
  try {returned=validate(value,ids);} catch(error){failure=error;}
  if(expected ? returned!==value || failure : !failure || failure.outcome!=="unknown") failures.push(name);
  assert(JSON.stringify(value)===before,"receipt was mutated");
}
check("mixed",{},true);
check("explicit acceptance",{ok:true,uncertain:false,outcome:"accepted"},true);
check("reordered",{accepted:[credential,account],merged:[]},true);
check("full independent of page",{accepted:["off-page"]},true,null);
check("empty full",{[key]:probe?"":"synthetic-2",accepted:[],merged:[],skipped:[]},true,null);
check("skips without new probe",{[key]:"",accepted:[],merged:[]},probe,["other"]);
check("merges without new probe",{[key]:"",accepted:[],skipped:[]},probe,[credential]);
// Exhaust all 3^3 assignments. Drop one subject at a time, with the
// operation ID and the two remaining classifications unchanged.
const groups=["accepted","merged","skipped"];
for(let code=0;code<27;code++){
  const receipt={accepted:[],merged:[],skipped:[]};
  scope.forEach((id,i)=>{
    const group=groups[Math.floor(code/3**i)%3];
    receipt[group].push(group==="skipped"?{id,reason:"不可用"}:id);
  });
  check("partition "+code,receipt,true);
  for(const id of scope){
    const omitted=Object.fromEntries(groups.map(group=>[group,receipt[group].filter(entry=>(entry.id??entry)!==id)]));
    check("omission "+code+" "+id,omitted,false);
  }
}
for(const code of ["authorization_changed","observation_changed","observation_subjects_unavailable","MAINTENANCE_ACTIVE"]) check(code,{code},false);
for (const [name,patch] of Object.entries({
  unknown:{uncertain:true}, malformed:{uncertain:null}, refused:{ok:false}, invalidOK:{ok:0}, error:{error:"未受理"},
  badOutcome:{outcome:"unknown"}, failed:{outcome:"failed"}, notAccepted:{outcome:"not_accepted"}, nullOutcome:{outcome:null},
  missingId:{[key]:undefined},blankId:{[key]:" "},newWithoutId:{[key]:""},nullId:{[key]:null},
  missing:{merged:[]},empty:{accepted:[],merged:[],skipped:[]},outside:{accepted:["other-account"]},extra:{merged:[credential,"extra"]},
  duplicateAcross:{merged:[account]},duplicateAccepted:{accepted:[account,account]},duplicateMerged:{merged:[credential,credential]},
  duplicateSkip:{skipped:[...base.skipped,...base.skipped]},acceptedSkipped:{skipped:[{id:account,reason:"不可用"}]},
  nullArray:{accepted:null},nullRow:{skipped:[null]},blankReason:{skipped:[{id:"other",reason:" "}]}
})) check(name,patch,false);
check("full duplicate",{accepted:["one"],merged:["one"],skipped:[]},false,null);
check("full invalid subject",{accepted:["credential:bad"]},false,null);
check("full blank skip",{skipped:[{id:"",reason:"不可用"}]},false,null);
assert(!failures.length,"wrong receipt verdicts: "+failures.join(","));
`)
		})
	}
}

func TestFrontendObservationReceiptVerifiesOriginalSelectionWithoutReplay(t *testing.T) {
	for _, kind := range []string{"accountInsights", "accountQuality"} {
		t.Run(kind, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/"+kind+".js")
			frontendPollingRun(t, vm, qualityHookSetup+`
const probe=!!Insights.useAccountQuality, key=probe?"checkId":"queryId";
const ids=["one","two"], input={...(probe?qualityOptions:options),ids,selectedIds:ids};
const renderAction=()=>probe?renderQuality(input):renderHook(input);
const writes=()=>requests.filter(call=>call.options.method==="POST");
const verified=[],unknown=[];
function submit(hook,selected) {
  const result=selected===null?hook.submitAll():hook.submit(selected);
  result.then(value=>{if(value)verified.push(value);},error=>unknown.push(error));
}
function respond(index,data){writes()[index].resolve({ok:true,status:202,json:async()=>data});}
function readback() {
  if (probe) ok(requests.at(-1),qualityList(ids));
  else {
    ok(requests.filter(r=>r.url.startsWith("/api/account-insights?")).at(-1),{snapshots:{one:usageObservation("one"),two:usageObservation("two")}});
    ok(requests.filter(r=>r.url.startsWith("/api/account-insights/status")).at(-1),selectedRefreshStatus(...ids));
  }
}
renderAction();
`)
			frontendPollingRun(t, vm, `ok(requests[0],probe?qualityConfig:config);readback();`)
			frontendPollingRun(t, vm, `
const first=renderAction();
submit(first,["two","one","one"]);submit(first,ids);
assert(writes().length===1&&JSON.stringify(JSON.parse(writes()[0].options.body).ids)===JSON.stringify(ids),"duplicate or altered selection");
respond(0,{[key]:"p",accepted:["one"],merged:["outside"],skipped:[]});
`)
			frontendPollingRun(t, vm, `
const pending=renderAction();
assert(unknown.length===1&&unknown[0].outcome==="unknown"&&!verified.length,"a different selection confirmed this write");
assert(probe?pending.verificationRequired:pending.refreshPending,"unconfirmed admission unlocked early");
submit(first,ids);submit(pending,ids);
assert(writes().length===1,"a pending receipt was replayed");
readback();
`)
			frontendPollingRun(t, vm, `
const current=renderAction();
assert(writes().length===1,"verification resubmitted the write");
submit(current,ids);
assert(writes().length===2,"confirmed local state did not allow a new explicit request");
respond(1,{[key]:"q",accepted:["two"],merged:[],skipped:[{id:"one",reason:"不可用"}]});
`)
			frontendPollingRun(t, vm, `
assert(verified.length===1&&verified[0][key]==="q"&&unknown.length===1,"correct partition was not confirmed once");
readback();
`)
			if kind == "accountQuality" {
				frontendPollingRun(t, vm, `
submit(renderAction(),null);
assert(writes().length===3&&JSON.parse(writes()[2].options.body).all===true,"global probe was scoped to the page");
respond(2,{checkId:"all",accepted:["outside"],merged:[],skipped:[]});
`)
				frontendPollingRun(t, vm, `assert(verified.length===2&&verified[1].checkId==="all","global receipt was matched against a page");`)
			}
			frontendPollingRun(t, vm, `unmount();assert(timers.size===0,"pending work after unmount");`)
		})
	}
}
