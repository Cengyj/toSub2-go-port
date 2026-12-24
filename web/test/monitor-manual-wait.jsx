// Real App and local configuration reads; deterministic original-receipt
// transport isolates confirmation/reload races from worker execution tests.
import "../src/main.jsx";
import { selectedMonitorTarget } from "./unified-monitor-controls.js";
history.replaceState(null,"",location.pathname+location.search+"#monitor");
const nativeFetch=window.fetch.bind(window);
const state=window.parent.monitorManualWaitFixture ||= {phase:0,posts:[],reads:[],writes:[],runs:{},last:"manual-original-a"};
const first="manual-original-a",second="manual-original-b",at="2026-12-20T00:00:00Z",finished="2026-12-20T00:01:00Z";
const legacy="legacy-automatic",legacyAction="auto-maintain";
const one=selector=>document.querySelector(selector);
const visible=node=>node?.getClientRects().length;
const button=(text,parent=document)=>[...parent.querySelectorAll("button")].find(node=>visible(node)&&node.textContent.trim()===text);
const check=(value,message)=>{if(!value)throw new Error(message);};
const pause=()=>new Promise(resolve=>setTimeout(resolve,20));
const frame=()=>new Promise(resolve=>requestAnimationFrame(resolve));
const card=()=>one(".inventory-policy-card");
const dialog=()=>one('[role="dialog"][aria-labelledby="confirmation-title"]');
const pending=id=>[...(card()?.querySelectorAll(".policy-pending-id")||[])].find(node=>node.querySelector("code")?.textContent===id);
const savedRuns=()=>JSON.parse(sessionStorage.getItem("tosub2.inventory.policy-runs.cpa")||"[]");
const response=value=>new Response(JSON.stringify(value),{headers:{"Content-Type":"application/json"}});
function seedRun(id,detail){
 const transfer=id===first;
 const run={operationId:id,target:"cpa",action:id===legacy?legacyAction:"execute",code:transfer?"interrupted_check_receipts":"waiting_account",
   at,policyRevision:detail.policy.revision,configRevision:detail.connection.revision,policySnapshot:detail.policy,
   planned:1,dispatched:transfer?1:0,accepted:0,pending:transfer?1:0,remaining:transfer?0:1};
 if(id===legacy)Object.assign(run,{scheduled:true,cleanupStage:{code:"automatic_disabled"},replenishStage:{code:"waiting_account"}});
 const candidate={sourceId:id+"-source",accountId:id+"-account",jobId:id+"-job",email:"synthetic@example.invalid"};
 const delivery={parentOperationId:id,operationId:id+"-child",target:"cpa",policyRevision:run.policyRevision,configRevision:run.configRevision,
   sourceId:candidate.sourceId,accountId:candidate.accountId,jobId:candidate.jobId,instance:"https://synthetic.invalid",
   marker:"tosub2-upload-v1-"+"a".repeat(64),outcome:"",code:""};
 const attempt={childId:delivery.operationId,jobId:candidate.jobId,candidate,delivery,status:"waiting_input",settled:false,authorizationSaved:false};
 if(transfer){
  Object.assign(attempt,{status:"completed",settled:true,executionDone:true,persistenceConfirmed:true,authorizationSaved:true,transferPending:true});
  Object.assign(delivery,{outcome:"unknown",code:"account_upload_unknown",digest:"c".repeat(64),email:candidate.email,userId:"fixture-user",workspaceId:"fixture-workspace"});
 }else if(id===legacy)Object.assign(attempt,{status:"",needsReview:true,code:"account_prepare_unconfirmed"});
 run.accountAttempts=[attempt];
 return run;
}
function endWait(original){
 const review=original.operationId!==second,code=review?"account_wait_ended_review":"account_wait_ended";
 const run={...original,code,finishedAt:finished};
 const a=original.accountAttempts[0];
 if(a.transferPending){
  // The original upload remains unknown. Preserve a later, independent readback.
  run.accountAttempts=[{...a,readbackAt:finished,readbackCode:"remote_binding_confirmed",readbackRemoteId:"synthetic-remote",
    delivery:{...a.delivery,confirmedAt:finished,confirmedRemoteId:"synthetic-remote"}}];
 }else{
  const updated=review?a:{...a,status:"failed",settled:true,executionDone:true,persistenceConfirmed:true};
  run.accountAttempts=[{...updated,delivery:{...a.delivery,outcome:"not_sent",code}}];
 }
 if(run.replenishStage)run.replenishStage={...run.replenishStage,code};
 return run;
}
window.fetch=async(raw,options={})=>{
 const url=new URL(raw,location.href),method=options.method||"GET";
 if(url.pathname==="/api/pool-monitor"&&method==="GET"&&state.phase===2){
  const reply=await nativeFetch(raw,options);
  return response({...await reply.json(),version:2});
 }
 if(url.pathname==="/api/inventory/targets/cpa"&&method==="GET"){
  const reply=await nativeFetch(raw,options),detail=await reply.json();
  state.runs[first] ||= seedRun(first,detail);state.runs[second] ||= seedRun(second,detail);
  if(state.phase===2)state.runs[legacy] ||= seedRun(legacy,detail);
  return response({...detail,running:false,activeInspection:null,lastRun:state.runs[state.last]});
 }
 if(["/api/inventory/runs","/api/pool-monitor/runs"].includes(url.pathname)&&method==="GET"){
  const id=url.searchParams.get("operationId"),target=url.searchParams.get("target");
  if(url.pathname==="/api/inventory/runs")state.reads.push(id);
  const items=target&&target!=="cpa"?[]:Object.values(state.runs).filter(run=>!id||run.operationId===id).map(run=>{
   if(run.operationId!==legacy||url.pathname!=="/api/pool-monitor/runs"||run.finishedAt)return run;
   // The listing can outlive the index. Only an exact, fresh read can
   // authorize resolution. The raw target summary never has this marker.
   if(id===legacy&&url.searchParams.get("pageSize")==="1"&&++state.legacyReads===1)return run;
   return {...run,legacyWait:true};
  });
  return response({items,total:items.length});
 }
 if(url.pathname==="/api/inventory/targets/cpa/finish-waiting"&&method==="POST"){
  const body=JSON.parse(options.body),original=state.runs[body.operationId];state.posts.push(body);
  if(body.operationId===legacy){
   check(body.expectedAction===legacyAction&&Object.keys(body).length===4&&body.configRevision===original.configRevision&&
     body.policyRevision===original.policyRevision,"legacy resolution changed its original action or revisions");
   if(state.posts.length===4)return new Response(JSON.stringify({code:"busy",outcome:"not_accepted"}),{status:409});
   state.runs[legacy]=endWait(original);
   throw new Error("synthetic legacy response lost after local resolution");
  }
  check(original&&Object.keys(body).sort().join()===["operationId","policyRevision","configRevision"].sort().join()&&body.policyRevision===original.policyRevision&&body.configRevision===original.configRevision,"finish-waiting changed original operation scope");
  if(state.posts.length===1)return new Response(JSON.stringify({code:"busy",outcome:"not_accepted"}),{status:409,headers:{"Content-Type":"application/json"}});
  state.runs[body.operationId]=endWait(original);
  if(body.operationId===first)throw new Error("synthetic end-waiting response lost after commit");
  return response(state.runs[body.operationId]);
 }
 if(url.pathname.startsWith("/api/")&&method!=="GET")state.writes.push(method+" "+url.pathname);
 return nativeFetch(raw,options);
};
async function until(read,message){for(let n=0;n<300;n++){const value=read();if(value)return value;await pause();}throw new Error(message);}
async function click(text,parent=document){const node=await until(()=>{const value=button(text,parent);return value&&!value.disabled&&value;},"missing control "+text);node.click();return node;}
async function prompt(){await click("结束本轮补号等待",card());const node=await until(dialog,"manual end-waiting confirmation missing");check(node.textContent.includes("保留原回执")&&node.textContent.includes("不会取消登录或上传")&&node.textContent.includes("不代表补号成功"),"manual confirmation omitted independent task/evidence scope");return node;}
async function accept(){await click("确认结束等待",await until(dialog,"manual prompt missing"));await until(()=>!dialog(),"manual prompt remained");await frame();}
async function records(){await click("巡检记录");return until(()=>one('[data-history="pool"]'),"unified history missing");}
async function run(){
 await until(()=>selectedMonitorTarget()?.value==="cpa"&&one('[aria-label="统一监控策略"][data-fresh="true"]'),"fresh unified CPA policy missing");
 if(state.phase===2){
  check(!button("核对未完成补号",card())&&!button("结束本轮补号等待",card()),"raw target summary authorized legacy resolution");
  const history=await records();const row=await until(()=>history.querySelector('[data-operation-id="'+legacy+'"] .rf-row'),"legacy history row missing");
  row.click();await click("核对本轮补号等待",history);
  await until(()=>pending(legacy)&&card().textContent.includes("无法核实这是可单独结束的旧版等待"),"missing marker was trusted");
  check(!button("结束本轮补号等待",card())&&state.posts.length===3,"stale marker authorized resolution");
  await click("核对本地回执",pending(legacy));await prompt();await accept();
  await until(()=>card().textContent.includes("本次未能结束补号等待"),"busy legacy operation appeared resolved");
  check(state.posts.length===4&&!button("结束本轮补号等待",card()),"busy legacy resolution was replayable");
  await click("核对本地回执",pending(legacy));await prompt();await accept();
  await until(()=>card().textContent.includes("结束等待的提交结果待核实"),"lost legacy result was trusted");
  check(state.posts.length===5&&savedRuns().some(row=>row.id===legacy&&row.action===legacyAction),"lost original legacy tuple");
  await click("核对本地回执",pending(legacy));await until(()=>!pending(legacy)&&!savedRuns().length,"failed to read the original legacy outcome");
  check(!button("结束本轮补号等待",card())&&card().textContent.includes("原结果仍待核实")&&state.posts.length===5&&
    state.legacyReads===3&&!state.reads.includes(legacy)&&!state.writes.length,"legacy recovery replayed or used the wrong authority");
  check(document.documentElement.scrollWidth<=innerWidth+1,"legacy waiting overflowed viewport");
  await nativeFetch("/capture",{method:"POST",body:JSON.stringify({ok:true,diagnostics:{posts:state.posts.length,originalReads:state.reads.length}})});
  return;
 }
 if(state.phase===0){
  check(state.posts.length===0&&!button("结束本轮补号等待",card()),"status lastRun authorized a mutation without exact receipt read");
  await click("核对未完成补号",card());await until(()=>pending(first)&&button("结束本轮补号等待",card()),"original manual wait was not recovered by read");
  await prompt();await click("取消",dialog());await until(()=>!dialog(),"cancelled manual prompt remained");check(state.posts.length===0,"cancelled manual prompt submitted");
  await prompt();await accept();await until(()=>card().textContent.includes("本次未能结束补号等待"),"busy refusal was not retained");
  check(!button("结束本轮补号等待",card())&&state.posts.length===1,"409 allowed replay without re-reading original receipt");
  await click("核对本地回执",pending(first));await until(()=>button("结束本轮补号等待",card()),"explicit original-ID read did not restore permission");
  await prompt();await accept();await until(()=>card().textContent.includes("结束等待的提交结果待核实"),"lost reply was treated as success");
  check(state.posts.length===2&&!button("结束本轮补号等待",card())&&savedRuns().some(run=>run.id===first),"unknown result lost original pending ID or enabled replay");
  window.dispatchEvent(new Event("online"));await frame();await frame();check(state.posts.length===2,"passive read repeated finish-waiting");
  const history=await records();const row=await until(()=>history.querySelector('[data-operation-id="'+second+'"] .rf-row'),"second original history row missing");row.click();
  await click("核对本轮补号等待",history);
  await until(()=>pending(second)&&button("结束本轮补号等待",card()),"history handoff did not read the second original tuple");
  check(savedRuns().length===2&&savedRuns().some(run=>run.id===first)&&savedRuns().some(run=>run.id===second)&&state.posts.length===2,"selecting another wait lost original unknown operation or posted");
  state.last=second;state.phase=1;location.reload();return;
 }
 check(savedRuns().length===2&&pending(first)&&pending(second)&&!button("结束本轮补号等待",card()),"reload lost one pending operation or reused old finish permission");
 const preserved=card().querySelector(".policy-preserved-runs");check(preserved,"other original receipt recovery missing");preserved.open=true;
 await click("核对此操作回执",pending(first));
 await until(()=>!savedRuns().some(run=>run.id===first)&&savedRuns().some(run=>run.id===second),"settling first original cleared another operation");
 check(state.posts.length===2&&[...card().querySelectorAll('[role="alert"]')].some(node=>node.textContent.includes("待核实")),"review result lost warning or was reposted");
 const remaining=card().querySelector(".policy-preserved-runs");if(remaining)remaining.open=true;
 await click("核对此操作回执",pending(second));await until(()=>button("结束本轮补号等待",card()),"second operation did not require its own exact read");
 await prompt();await accept();await until(()=>savedRuns().length===0&&!pending(second),"confirmed second wait did not clear its original pending record");
 const history=await records();const firstRow=await until(()=>history.querySelector('[data-operation-id="'+first+'"] .rf-row'),"ended review history missing");firstRow.click();
 const evidence=await until(()=>history.querySelector('[aria-label="账号补号准备与上传回执"]'),"original account evidence missing after resolution");
 check(firstRow.querySelector('[data-tone="low"]')&&evidence.textContent.includes("原上传结果待核实")&&evidence.textContent.includes("之后的只读核对")&&!evidence.textContent.includes("原上传已确认保存"),"resolved history rewrote original unknown upload as later readback success");
 check(state.posts.length===3&&state.posts.filter(post=>post.operationId===first).length===2&&state.posts.filter(post=>post.operationId===second).length===1&&state.writes.length===0,"manual recovery duplicated or misrouted mutation");
 check(state.reads.filter(id=>id===first).length>=3&&state.reads.filter(id=>id===second).length>=2,"recovery skipped original receipt authority");
 check(document.documentElement.scrollWidth<=innerWidth+1,"manual wait recovery overflowed viewport");
 state.last=legacy;state.legacyReads=0;state.phase=2;location.reload();
}
run().catch(error=>nativeFetch("/capture",{method:"POST",body:JSON.stringify({ok:false,error:error.message,diagnostics:{phase:state.phase,posts:state.posts.length,reads:state.reads}})}));
