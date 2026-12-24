// Production App with native local reads. Only the pipeline response and its
// resolution receipt are controlled, so confirmation races are deterministic.
import "../src/main.jsx";
import { selectedMonitorTarget as target, monitorTargetChoice } from "./unified-monitor-controls.js";
history.replaceState(null,"",location.pathname+location.search+"#monitor");
const nativeFetch=window.fetch.bind(window);
const one=selector=>document.querySelector(selector);
const button=(text,parent=document)=>[...parent.querySelectorAll("button")].find(node=>node.getClientRects().length&&node.textContent.trim()===text);
const check=(value,message)=>{if(!value)throw new Error(message);};
const pause=()=>new Promise(resolve=>setTimeout(resolve,20));
const frame=()=>new Promise(resolve=>requestAnimationFrame(resolve));
const dialog=()=>one('[role="dialog"][aria-labelledby="confirmation-title"]');
const runtime=()=>one('[aria-label="自动巡检运行状态"]');
let reads=0,base,loseResponse=false;
const resolutions=[],mutations=[];
let pipeline={available:true,active:false,revision:4,cycleId:"cycle-original",target:"cpa",phase:"repair",state:"attention",needsReview:true,saveBlocked:true,
  children:[{childId:"child-original",jobId:"job-original",purpose:"automatic_relogin",state:"attention",settled:false,persistenceConfirmed:false,needsReview:true}],
  maintenanceOperationId:"original-maintenance"};
window.fetch=async(raw,options={})=>{
  const url=new URL(raw,location.href),method=options.method||"GET";
  if(url.pathname==="/api/pool-monitor"&&method==="GET"){
    const response=await nativeFetch(raw,options);base=await response.json();reads++;
    return new Response(JSON.stringify({...base,pipeline}),{status:response.status,headers:{"Content-Type":"application/json"}});
  }
  if(url.pathname==="/api/pool-monitor/resolve"&&method==="POST"){
    const body=JSON.parse(options.body);resolutions.push(body);
    check(body.cycleId===pipeline.cycleId&&body.revision===pipeline.revision&&body.action==="finish-waiting","stale pipeline resolution crossed confirmation boundary");
    pipeline={...pipeline,revision:pipeline.revision+1,active:false,saveBlocked:false,resolvedAt:"2026-12-20T00:00:00Z"};
    if(loseResponse){
      loseResponse=false;
      pipeline={...pipeline,phase:"settled",state:"attention",finishedAt:pipeline.resolvedAt,
        saveBlocked:true,reason:"recovery_unconfirmed"};
      throw new Error("synthetic resolution reply lost after commit");
    }
    return new Response(JSON.stringify({...base,pipeline,outcome:"waiting_ended"}),{headers:{"Content-Type":"application/json"}});
  }
  if(url.pathname.startsWith("/api/")&&method!=="GET")mutations.push(method+" "+url.pathname);
  return nativeFetch(raw,options);
};
async function until(read,message){for(let n=0;n<250;n++){const value=read();if(value)return value;await pause();}throw new Error(message);}
async function click(text,parent=document){const node=await until(()=>{const node=button(text,parent);return node&&!node.disabled&&node;},"missing control "+text);node.click();return node;}
function select(value){monitorTargetChoice(value).click();}
async function fresh(next,visiblePhase){pipeline={...pipeline,...next};const before=reads;window.dispatchEvent(new Event("online"));await until(()=>reads>before&&runtime()?.textContent.includes(visiblePhase),"new pipeline state did not render");await frame();await frame();}
async function openConfirmation(){await click("结束本轮等待");const prompt=await until(dialog,"confirmation missing");check(prompt.textContent.includes("不会重试")&&prompt.textContent.includes("不会把未知结果视为成功")&&button("保留记录并结束等待",prompt),"confirmation omitted preserved-evidence scope");return prompt;}
async function finishPrompt(){await click("保留记录并结束等待",await until(dialog,"confirmation missing"));await until(()=>!dialog(),"confirmation did not close");await frame();}
async function run(){
  await until(()=>target()?.value==="cpa"&&runtime()?.textContent.includes("重登与上传"),"initial waiting cycle missing");
  check(button("执行已保存巡检").disabled,"unfinished cycle allowed new check");
  await click("巡检记录");
  await until(()=>!runtime()&&button("前往策略配置核实"),"records duplicated the status card or lost the recovery link");
  check(!button("结束本轮等待")&&!button("执行已保存巡检"),"history exposed pipeline controls");
  await click("前往策略配置核实");
  await until(()=>runtime()?.textContent.includes("重登与上传")&&document.activeElement===one("#pool-monitor-config-tab"),"review link did not return to the original policy");
  check(target()?.value==="cpa"&&!dialog()&&!resolutions.length&&!mutations.length,"review navigation changed target or dispatched work");
  await openConfirmation();await click("取消",dialog());await until(()=>!dialog(),"cancelled prompt remained");check(resolutions.length===0,"cancelled prompt resolved cycle");
  await openConfirmation();await fresh({revision:5,phase:"maintain"},"清理与补充");await finishPrompt();check(resolutions.length===0,"old revision confirmation resolved newer state");
  await openConfirmation();await fresh({cycleId:"replacement-cycle",revision:6,phase:"observe"},"观察号池");await finishPrompt();check(resolutions.length===0,"old cycle confirmation resolved replacement cycle");
  await openConfirmation();
  // An already queued selector callback may arrive while the modal is open.
  // Native dispatch deliberately delivers it; the pending decision must expire.
  select("sub2api");await until(()=>target().value==="sub2api","queued target change not delivered");await finishPrompt();
  check(resolutions.length===0,"target change retained a stale confirmation");select("cpa");await until(()=>target().value==="cpa"&&button("结束本轮等待"),"original target did not return");
  await fresh({cycleId:"final-cycle",revision:8,phase:"repair"},"重登与上传");loseResponse=true;
  await openConfirmation();await finishPrompt();
  await until(()=>one(".monitor-page")?.textContent.includes("结束等待的结果待核实"),"lost resolution response claimed completion");
  check(resolutions.length===1&&resolutions[0].cycleId==="final-cycle"&&resolutions[0].revision===8&&button("结束本轮等待").disabled,"unknown resolution enabled replay or lost scope");
  button("结束本轮等待").click();window.dispatchEvent(new Event("online"));await frame();
  check(resolutions.length===1,"passive activity replayed resolution");await click("读取并核实");
  await until(()=>runtime()?.textContent.includes("原待核实结果仍保留")&&runtime().textContent.includes("已核实原周期结束等待")&&!one(".monitor-page").textContent.includes("结束等待的结果待核实"),"explicit read did not recover original resolution");
  check(runtime().textContent.includes("补号或调度回执")&&button("执行已保存巡检").disabled,"resolution cleared an independent recovery veto");
  check(!button("结束本轮等待")&&runtime().textContent.includes("1 项仍待核实")&&resolutions.length===1&&mutations.length===0,"resolution erased uncertain children, exposed replay, or wrote unrelated policy");
  check(document.documentElement.scrollWidth<=innerWidth+1,"confirmation workflow overflowed viewport");
  await nativeFetch("/capture",{method:"POST",body:JSON.stringify({ok:true,diagnostics:{resolutions:resolutions.length,unrelatedWrites:mutations.length}})});
}
run().catch(error=>nativeFetch("/capture",{method:"POST",body:JSON.stringify({ok:false,error:error.message})}));
