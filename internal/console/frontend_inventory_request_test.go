package console

import "testing"

// Exercise the production fetch boundary. The same transport status can mean
// rejection before admission or an unresolved commit; only the API receipt
// distinguishes them, and arbitrary response text must never become a message.
func TestFrontendInventoryRequestUsesAdmissionEvidence(t *testing.T) {
	vm := frontendBrowserVM(t, "inventory")
	frontendPollingRun(t, vm, `
const secret = "synthetic-private-response";
const cases = [
  [503,{code:"MAINTENANCE_ACTIVE",outcome:"not_accepted"},false,"未受理"],
  [503,{code:"policy_unreadable",outcome:"not_accepted"},false,"策略文件不可读"],
  [503,{code:"write_failed",outcome:"not_accepted"},false,"未受理"],
  [503,{code:"storage_unavailable",outcome:"not_accepted"},false,"本地存储不可用"],
  [503,{code:"commit_unconfirmed",uncertain:true},true,"提交结果待核实"],
  [503,{code:"run_index_unconfirmed",outcome:"accepted",uncertain:true},true,"按原操作编号"],
  [409,{code:"revision_changed"},false,"重新核对"],
  [409,{code:"commit_unconfirmed",uncertain:true},true,"提交结果待核实"],
  [403,{code:"console_unauthorized",outcome:"not_accepted"},false,"控制台授权"],
  [403,{code:"console_origin_denied",outcome:"not_accepted"},false,"当前访问来源"],
  [502,{error:secret,code:secret},true,"提交结果待核实"],
];
var outcomes = [], calls = [];
var fetch = async (url, options) => {
  calls.push({url,options});
  const [status, body] = cases[calls.length-1];
  return {status,ok:false,json:async()=>({...body,error:secret})};
};
for (const [index, [status, body, uncertain, text]] of cases.entries()) {
  Browser.inventoryRequest("synthetic-console-token","targets/cpa/manual-upload",{method:"POST",body:{operationId:"original-operation"}})
    .then(()=>outcomes.push({index,unexpected:true}),error=>outcomes.push({index,message:error.message,uncertain:error.uncertain,status:error.status}));
}
`)
	frontendPollingRun(t, vm, `
assert(outcomes.length === cases.length && calls.length === cases.length,"request boundary retried or failed to settle");
for (const row of outcomes) {
  const [status, , uncertain, text] = cases[row.index];
  assert(!row.unexpected && row.status === status && row.uncertain === uncertain && row.message.includes(text),"wrong admission classification for case " + row.index);
  assert(!row.message.includes(secret),"raw private diagnostic escaped the request boundary");
}
assert(calls.every(({url,options})=>url==="/api/inventory/targets/cpa/manual-upload" && options.cache==="no-store" && options.headers["X-Console-Token"]==="synthetic-console-token"),"inventory write bypassed the console boundary");
`)
}

func TestFrontendInventoryRequestSeparatesReadFailureAndTargetReceipt(t *testing.T) {
	vm := frontendBrowserVM(t, "inventory")
	frontendPollingRun(t, vm, `
var failure, receipt, writes = 0;
const saved = {operationId:"original-operation",target:"cpa",action:"manual-upload",accepted:1,code:"manual_upload_complete",inspectionCode:"upstream_401",results:[{id:"item",outcome:"saved",state:"accepted",code:"remote_accepted"}]};
var fetch = async (url,options) => {
  if(options.method==="GET") return {status:503,ok:false,json:async()=>({code:"commit_unconfirmed",uncertain:true})};
  writes++; return {status:200,ok:true,json:async()=>saved};
};
Browser.inventoryRequest("test","runs?operationId=original-operation").catch(error=>failure=error);
Browser.inventoryRequest("test","targets/cpa/manual-upload",{method:"POST",body:{operationId:"original-operation"}}).then(value=>receipt=value);
`)
	frontendPollingRun(t, vm, `
assert(failure.status===503 && !failure.uncertain && !failure.message.includes("提交结果待核实"),"read failure was reported as another uncertain write");
assert(receipt===saved && receipt.results[0].outcome==="saved" && receipt.inspectionCode==="upstream_401" && writes===1,"inner OAuth failure erased the saved delivery or retried the upload");
assert(Browser.reasonText("upstream_401").includes("上游") && Browser.reasonText("management_unauthorized","cpa").includes("CPA 管理密钥"),"management and OAuth failures share a misleading reason");
`)
}
