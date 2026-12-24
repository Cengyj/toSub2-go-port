package console

import "testing"

// Render the same saved values with changing evidence. A private editor's
// latest status, its overview card and the toolbar must agree.
func TestFrontendConfigurationFollowsScopedEvidence(t *testing.T) {
	for _, section := range []string{"sms", "mail", "sub2api", "network", "cpa", "insights", "quality", "trash", "maintenance"} {
		t.Run(section, func(t *testing.T) {
			vm := frontendAutoRepairComponentVM(t, "shell")
			if err := vm.Set("scope", section); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `
const titles={sms:"短信接码平台",mail:"邮件 API",sub2api:"Sub2API",network:"代理网络",cpa:"CPA",quality:"推理探针",insights:"账号用量与状态"};
const original=find(render(),"ConfigurationPage").props;
const good={enabled:true,loaded:true,ready:true,snapshot:{config:{},verified:true}};
const base={...original,cpaAvailable:true,qualityAvailable:true,trashAvailable:true,
  sms:{ready:true,name:"合成平台"},mail:{url:"https://example.invalid",method:"GET",headersText:"{}"},
  sub2api:{baseUrl:"https://example.invalid",adminApiKey:"sk-synthetic",groupIds:["5"]},
  proxy:"http://proxy.invalid",proxyDraft:"http://proxy.invalid",
  cpa:{loaded:true,configured:true,settings:{baseUrl:"https://example.invalid"}},
  quality:{settingsLoaded:true,settings:{enabled:true,beforeUpload:false}},insights:{settingsLoaded:true,settings:configForUsage()},
  connections:{sms:good,mail:good,network:good,sub2api:good}};
function configForUsage(){return {enabled:true,automatic:true,intervalMinutes:15};}
const header=tree=>content(findMatching(tree,n=>n.props?.className?.startsWith("configuration-state ")));
function card(tree,key){
 const node=findMatching(tree,n=>typeof n.type==="function"&&n.props?.title===titles[key]);
 assert(node,"missing overview card for "+key);
 return content(findMatching(node.type(node.props),n=>n.props?.className?.startsWith("config-card-status ")));
}
function page(section,fields){hookCursor=0;return RepairUI.ConfigurationPage({...base,section,...fields});}
const affected=scope==="maintenance"?"overview":scope;
function check(fields,label) {
 const current=page(affected,fields);
 assert(header(current)===label,scope+" expected "+label+", got "+header(current));
 const overview=page("overview",fields);
 assert(header(overview)===label,"overview ignored "+scope+" "+label);
 if(titles[scope])assert(card(overview,scope)===label,"card disagrees with the decision for "+scope);
 const other=scope==="network"?"mail":"network";
 assert(card(overview,other)==="已配置","an independent connection lost eligibility");
 assert(header(page(other,fields))==="无待保存更改","an unrelated editor inherited the warning");
}
if(scope in base.connections){
 const change=patch=>({connections:{...base.connections,[scope]:{...good,...patch}}});
 check(change({uncertain:true,conflict:true,verificationRequired:true}),"保存待核实");
 check(change({conflict:true,verificationRequired:true}),"版本已变化");
 check(change({conflict:true,verificationRequired:false}),"请选择版本");
 check(change({readFailed:true}),"读取失败");
 check(change({migrationRequired:true,snapshot:{config:null}}),"仅浏览器");
 if(scope==="sub2api"){
   check(change({repairRequired:true}),"配置需修复");
   check(change({repairRequired:true,readFailed:true}),"读取失败");
   check({sub2apiApplyPending:true},"待应用");
   check({sub2apiVerificationRequired:true,sub2apiApplyPending:true},"应用待核实");
 }
 const refused=page(scope,{...change({error:"任务占用"}),dirty:true});
 assert(header(refused)==="有未保存的更改","a refused write must leave the draft retryable");
} else if(scope==="maintenance"){
 check({maintenance:{enabled:true,verificationRequired:true}},"维护待核实");
 check({maintenance:{enabled:true,status:{enabled:true,drained:false,drainUnavailable:true}}},"排空待核实");
} else if(scope==="trash") {
 check({trash:{persistenceUnconfirmed:true}},"保存待核实");
 check({trash:{settings:{revision:2},settingsReadFailed:true}},"读取失败");
} else if(scope==="cpa") {
 check({cpa:{...base.cpa,uncertain:true,conflict:true}},"保存待核实");
 check({cpa:{...base.cpa,conflict:true}},"版本已变化");
 check({cpa:{...base.cpa,readFailed:true}},"读取失败");
 check({cpa:{...base.cpa,settings:{...base.cpa.settings,credentialPersistence:"memory_only"}}},"仅本次运行");
} else {
 check({[scope]:{...base[scope],uncertain:true}},"保存待核实");
 check({[scope]:{...base[scope],[scope==="quality"?"settingsVerificationRequired":"verificationRequired"]:true}},"配置待核实");
 check({[scope]:{...base[scope],settingsLoaded:false,settingsError:"配置读取失败"}},"读取失败");
 check({[scope]:{...base[scope],settingsReadFailed:true}},"读取失败");
}
assert(header(page(affected,{}))==="无待保存更改","confirmed read failed to clear state");
assert(requests.length===0,"reading the overview sent a request");`)
		})
	}
}

func TestFrontendConfigurationProxyConflictChoice(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "shell")
	frontendPollingRun(t, vm, `
const base=find(render(),"ConfigurationPage").props;
for(const [confirmed,conflict,enabled] of [[false,true,false],[true,true,true],[true,false,false]]){
 const proxyProtection={enabled:true,loaded:true,canSave:confirmed,conflict,verificationRequired:!confirmed};
 const tree=RepairUI.ConfigurationPage({...base,section:"network",proxy:"",proxyDraft:"",connections:{network:proxyProtection}});
 assert(!findButton(tree,"保存配置").props.disabled===enabled,"equal-value proxy draft lost explicit choice after a conflict");
}
assert(requests.length===0,"a choice triggered a write by rendering");`)
}
