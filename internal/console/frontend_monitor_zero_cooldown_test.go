package console

import "testing"

func TestFrontendMonitorZeroCooldownRoundTrip(t *testing.T) {
	for _, target := range []string{"sub2api", "cpa"} {
		vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
		if err := vm.Set("selectedTarget", target); err != nil {
			t.Fatal(err)
		}
		frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`assert(hook.draft.cooldownMinutes==="5"&&!Object.hasOwn(hook.draft,"intervalMinutes"),"relogin draft gained a second inspection clock");hook.reload();replyPool(0,poolWith({...poolReady,target:selectedTarget},selectedTarget,{automation:{cooldownMinutes:5}}));`)
		frontendPollingRun(t, vm, `hook=renderPool();hook.setDraft(current=>({...current,cooldownMinutes:"0"}));hook=renderPool();assert(hook.dirty&&hook.draft.cooldownMinutes==="0","zero draft defaulted");savePool(hook);savePool(hook);assert(requests.length===2,"zero rejected or duplicated");const body=JSON.parse(requests[1].options.body);assert(body.automationPolicy.cooldownMinutes===0&&body.inventoryPolicy.intervalMinutes===(selectedTarget==="cpa"?17:5)&&body.target===selectedTarget&&body.revision===1,"zero changed independent clock or revision");var saved=poolAck(1,{...poolReady,target:selectedTarget});replyPool(1,saved);`)
		frontendPollingRun(t, vm, `hook=renderPool();assert(hook.status.automationPolicies[selectedTarget].cooldownMinutes===0&&hook.draft.cooldownMinutes==="0"&&!hook.dirty&&!hook.uncertain&&!hook.error,"zero acknowledgement rejected or defaulted");hook.reload();replyPool(2,saved);`)
		frontendPollingRun(t, vm, `hook=renderPool();assert(hook.draft.cooldownMinutes==="0"&&!hook.error,"zero lost on readback");hook.check();assert(requests.length===4&&requests[3].url==="/api/pool-monitor/check"&&JSON.parse(requests[3].options.body).revision===2,"zero policy could not check");replyPool(3,poolCheckAck(saved));`)
		frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.error&&!hook.uncertain&&hook.draft.cooldownMinutes==="0","check lost zero");unmount();`)
	}
}

func TestFrontendMonitorZeroCooldownPreservesIndependentTimingValidation(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`
assert(Insights.validatePoolMonitor(poolWith(poolReady,"cpa",{automation:{cooldownMinutes:0},inventory:{intervalMinutes:1,cooldownMinutes:0}})).automationPolicies.cpa.cooldownMinutes===0,"zero rejected");
const maximum=Insights.validatePoolMonitor(poolWith(poolReady,"cpa",{automation:{cooldownMinutes:1440},inventory:{intervalMinutes:10080,cooldownMinutes:10080}}));
assert(maximum.inventoryPolicies.cpa.intervalMinutes===10080&&maximum.automationPolicies.cpa.cooldownMinutes===1440,"independent timing maxima coupled");
for(const [scope,key,values] of [["inventory","intervalMinutes",[0,-1,10081,1.5,"1",null,undefined,NaN,Infinity]],["automation","cooldownMinutes",[-1,1441,0.5,"0",null,undefined,NaN,Infinity]]]){
 for(const value of values){let rejected=false;try{Insights.validatePoolMonitor(poolWith(poolReady,"cpa",{[scope]:{[key]:value}}));}catch{rejected=true;}assert(rejected,"malformed timing accepted: "+scope+"."+key+"="+String(value));}
}
hook.reload();replyPool(0,poolReady);
`)
	frontendPollingRun(t, vm, `hook=renderPool();for(const cooldownMinutes of ["-1","1441","0.5","1e2",""]){hook.setDraft(current=>({...current,cooldownMinutes}));hook=renderPool();savePool(hook);hook.check();assert(requests.length===1,"invalid cooldown wrote or checked");}hook.setDraft(current=>({...current,cooldownMinutes:"1440"}));hook=renderPool();for(const intervalMinutes of [0,10081,1.5,"1",null]){savePool(hook,{...hook.currentTargetPolicy,intervalMinutes});assert(requests.length===1,"invalid inspection interval bypassed final validation");}savePool(hook,{...hook.currentTargetPolicy,intervalMinutes:10080});assert(requests.length===2&&JSON.parse(requests[1].options.body).automationPolicy.cooldownMinutes===1440&&JSON.parse(requests[1].options.body).inventoryPolicy.intervalMinutes===10080,"valid independent maxima rejected");unmount();`)
}

func TestFrontendMonitorZeroCooldownCPASettingsCompatibility(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/cpaSettings.js")
	frontendPollingRun(t, vm, `
const ready={baseUrl:"https://cpa.synthetic.invalid",configured:true,hasApiKey:true,credentialPersistence:"plaintext",revision:1};
const defaults=Insights.validateCPASettings(ready);assert(defaults.intervalMinutes===5&&defaults.cooldownMinutes===5,"omitted CPA timing lost historical defaults");
assert(Insights.validateCPASettings({...ready,intervalMinutes:1,cooldownMinutes:0}).cooldownMinutes===0,"CPA zero response was rejected");
for(const [key,values] of [["intervalMinutes",[0,-1,1441,1.5,"1",null,NaN,Infinity]],["cooldownMinutes",[-1,1441,0.5,"0",null,NaN,Infinity]]]){
 for(const value of values){let rejected=false;try{Insights.validateCPASettings({...ready,[key]:value});}catch{rejected=true;}assert(rejected,"malformed CPA timing response accepted: "+key+"="+String(value));}
}
`)
	app := frontendAppVM(t)
	frontendPollingRun(t, app, frontendCPASetup+`cpaState().reload();respondCPA(0,{...cpaReady,intervalMinutes:5,cooldownMinutes:0});`)
	frontendPollingRun(t, app, `
assert(cpaState().loaded&&cpaState().settings.cooldownMinutes===0&&!cpaState().error,"CPA editor rejected saved zero policy");
cpaState().setDraft(current=>({...current,priority:"7"}));cpaState().save();
const body=JSON.parse(requests[1].options.body);assert(body.priority===7&&!("cooldownMinutes" in body)&&!("intervalMinutes" in body),"connection save changed shared timing");
respondCPA(1,{...cpaReady,revision:2,priority:7,intervalMinutes:5,cooldownMinutes:0});
`)
	frontendPollingRun(t, app, `assert(cpaState().settings.cooldownMinutes===0&&!cpaState().error,"CPA connection receipt lost zero cooldown");`)
}

func TestFrontendMonitorZeroCooldownFormKeepsSeparateInspectionInterval(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "shell")
	frontendPollingRun(t, vm, frontendPoolReady+`
var draft={target:"cpa",enabled:true,autoReloginEnabled:true,reloginFirst:false,excludedPlanTypes:[],cooldownMinutes:"5"};
const props={target:"cpa",status:poolReady,available:true,inventorySettings:{type:"synthetic-policy",props:{}},policy:{loaded:true,setDraft(update){draft=typeof update==="function"?update(draft):update;}}};
function renderTiming(){hookCursor=0;return monitorControls(RepairUI.MonitorPage({...props,policy:{...props.policy,draft}}));}
var tree=renderTiming(),cooldown=findMatching(tree,node=>node.type==="input"&&node.props.name==="pool-monitor-cooldown");
assert(Number(cooldown.props.min)===0&&Number(cooldown.props.max)===1440&&cooldown.props.value==="5"&&!findMatching(tree,node=>node.props?.name==="pool-monitor-interval"),"relogin form lost zero or retained second clock");
assert(content(tree).includes("0 表示不限制"),"zero meaning omitted");cooldown.props.onChange({target:{value:"0"}});tree=renderTiming();assert(draft.cooldownMinutes==="0"&&findMatching(tree,node=>node.props?.name==="pool-monitor-cooldown").props.value==="0"&&requests.length===0,"editing zero defaulted or wrote");
`)
	fields := frontendAutoRepairComponentVM(t, "inventory/policyFields")
	frontendPollingRun(t, fields, frontendPoolReady+`
var draft={...credentialPolicy},changes=[];
const tree=RepairUI.PolicyFields({target:"sub2api",policy:draft,onChange(name,value){changes.push([name,value]);}});
const interval=findMatching(tree,node=>typeof node.type==="function"&&node.type.name==="NumberField"&&node.props.name==="intervalMinutes");
assert(interval,"unified interval missing");const rendered=interval.type(interval.props),input=findMatching(rendered,node=>node.type==="input");
assert(Number(input.props.min)===1&&Number(input.props.max)===10080&&input.props.value===5,"inventory interval bounds coupled to relogin cooldown");
input.props.onChange({target:{value:"10080"}});assert(changes.length===1&&changes[0][0]==="intervalMinutes"&&changes[0][1]==="10080"&&requests.length===0,"interval edit altered another field or wrote");
`)
}
