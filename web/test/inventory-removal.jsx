// Local-only browser fixture: deletion never contacts CPA, Sub2API or OAuth.
import React from "react";
import { createRoot } from "react-dom/client";
import { App } from "../src/app.jsx";
import { ConfirmationProvider } from "../src/components/ui.jsx";

const originalFetch = window.fetch.bind(window);
const fixedTime = "2026-11-25T02:22:00Z";
const items = Array.from({length:26}, (_, n) => ({id:String(n+1).padStart(64,"0"), email:`remove-${n+1}@example.invalid`,
  source:"sub2api", state:"pending", revision:1, generation:1, importedAt:fixedTime, compatible:["cpa","sub2api"],
  actions:{upload:true,remove:true,download:true,activate:true}}));
items[0].email = "long-" + "a".repeat(200) + "@example.invalid";
const previouslySent = {upload:true,repeatUpload:true,remove:true,download:true};
const active = {download:true,removeReason:"REMOVAL_BUSY"};
Object.assign(items[1], {state:"verified",actions:previouslySent});
Object.assign(items[2], {state:"upload_unknown",actions:previouslySent});
Object.assign(items[3], {state:"claimed",actions:active});
let mode = "success", releaseRemoval, remoteCalls = 0;
let unreadableItem = "";
const mutations = [];
const itemReads = [];
const json = value => new Response(JSON.stringify(value), {headers:{"Content-Type":"application/json","Cache-Control":"no-store"}});
const delay = (ms = 10) => new Promise(resolve => setTimeout(resolve, ms));
const one = selector => document.querySelector(selector);
const stock = () => one('section[aria-label="库存"]');
const dialog = () => one('[role="dialog"]');
const row = item => [...(stock()?.querySelectorAll('tbody tr') || [])].find(node => node.textContent.includes(item.email));
const button = (label, scope = document) => [...(scope?.querySelectorAll("button") || [])].find(node => node.textContent.trim() === label || node.getAttribute("aria-label") === label);
function check(ok, message) { if (!ok) throw new Error(message); }
async function until(predicate, message) {
  for (let i=0; i<300; i++) { const value=predicate(); if (value) return value; await delay(); }
  throw new Error(message);
}
function hit(label, scope = document) {
  const node = button(label, scope); check(node && !node.disabled, "control unavailable: " + label);
  node.focus(); node.click(); return node;
}
function escape() { document.dispatchEvent(new KeyboardEvent("keydown",{key:"Escape",bubbles:true})); }
const theme = new URL(location.href).searchParams.get("theme");
localStorage.setItem("tosub2.console.theme",theme);

window.fetch = async (raw, options = {}) => {
  const u=new URL(raw,location.href), method=options.method || "GET";
  check(u.origin===location.origin,"external request during local removal");
  if (u.pathname === "/api/bootstrap") return json({token:"synthetic",features:{credentialInventory:true}});
  if (u.pathname === "/api/jobs") return json({jobs:[],pagination:{total:0,page:1},selection:[]});
  if (!u.pathname.startsWith("/api/inventory/")) {check(method === "GET", "unexpected mutation"); return json({});}
  const path=u.pathname.slice("/api/inventory/".length);
  check(options.headers["X-Console-Token"] === "synthetic" && options.cache === "no-store", "missing private boundary");
  if (path.startsWith("targets/")) remoteCalls++;
  if (method !== "GET") mutations.push(path);
  if (path === "items") {
    const page=Number(u.searchParams.get("page"));
    const visible=items.filter(item=>!item.removedAt);
    const counts={}; visible.forEach(item=>{counts[item.state]=(counts[item.state]||0)+1;});
    return json({items:visible.slice((page-1)*25,page*25),total:visible.length,counts,page,pageSize:25});
  }
  if (/^items\/[a-f0-9]{64}$/.test(path)) {
    const item=items.find(item=>item.id===path.split("/")[1]);
    itemReads.push(item.id);
    if (item.id === unreadableItem) return new Response(JSON.stringify({code:"inventory_unavailable"}), {status:503});
    return json({...item,history:[{state:item.state,at:fixedTime,code:item.removedAt ? "LOCAL_REMOVED" : "SAVED_PENDING_ACTIVATION"}]});
  }
  if (path === "removal") {
    const {ids}=JSON.parse(options.body);
    check(ids.length && ids.every(pick=>Object.keys(pick).sort().join() === "id,revision"),"removal request leaked fields");
    const results=ids.map(pick=>{
      const item=items.find(item=>item.id===pick.id);
      check(item && pick.revision===item.revision,"removal lost revision");
      if (mode === "lost-unstarted") return {id:item.id,state:item.state,revision:item.revision,code:"INVENTORY_STORAGE_UNAVAILABLE"};
      if (mode === "partial" && item === items[5] || mode === "lost-partial" && item === items[8]) {
        item.revision++; item.state="claimed"; item.actions=active;
        return {id:item.id,state:item.state,revision:item.revision,code:"REVISION_CONFLICT"};
      }
      item.revision++; item.removalRequestedAt=fixedTime;
      const pending = mode === "pending" || (mode === "one-pending" && item === items[13]);
      if (!pending) item.removedAt=fixedTime;
      return {id:item.id,state:item.state,revision:item.revision,code:pending ? "INVENTORY_COMMIT_UNCERTAIN" : "LOCAL_REMOVED"};
    });
    if (mode.startsWith("lost")) { await new Promise(resolve=>{releaseRemoval=resolve;}); throw new Error("SYNTHETIC-SECRET-NETWORK-BODY"); }
    return json({results});
  }
  if (path === "runs") return json({items:[],total:0});
  throw new Error("unexpected inventory request " + path);
};

async function run() {
  createRoot(one("#root")).render(<ConfirmationProvider><App/></ConfirmationProvider>);
  await until(()=>row(items[0]),"inventory did not load");
  const controls = [...row(items[0]).lastElementChild.querySelectorAll("button")];
  const boxes = controls.map(node=>node.getBoundingClientRect());
  check(controls.map(node=>node.textContent.trim()).join() === "上传,详情,删除" &&
    controls.every(node=>node.getAttribute("aria-label").includes(items[0].email) && node.getAttribute("aria-haspopup")==="dialog") &&
    boxes.every(box=>box.width>=40 && box.height>=(innerWidth<600 ? 36 : 28) && box.right<=innerWidth+1) &&
    boxes.every((box,index)=>!index || box.left>=boxes[index-1].right && Math.abs(box.top-boxes[0].top)<1),
    "labelled row controls overlap, overflow or are too small");
  check(!button("上传凭证 " + items[2].email,row(items[2])).disabled && !button("删除本地凭证 " + items[2].email,row(items[2])).disabled,
    "lost remote receipt blocked deliberate retry or local removal");
  check(button("上传凭证 " + items[3].email,row(items[3])).disabled && button("删除本地凭证 " + items[3].email,row(items[3])).disabled &&
    !button("查看凭证详情 " + items[3].email,row(items[3])).disabled && row(items[3]).querySelector("input").disabled, "active row permits a mutation or hides details");
  hit("查看凭证详情 " + items[2].email,stock());
  await until(()=>button("删除本地凭证",dialog()),"item delete action missing");
  check(!button("删除本地凭证",dialog()).disabled && button("下载原始导入材料",dialog()),"unresolved remote result prevented local management");
  hit("关闭",dialog()); await until(()=>!dialog(),"detail did not close");

  row(items[1]).querySelector("input").click();
  await until(()=>button("删除所选",stock())?.disabled === false,"used item is not deletable");
  check(!button("手动上传",stock()).disabled && button("加入自动补充库存",stock()).disabled && button("暂停所选",stock()).disabled,"used credentials should permit a manual upload independently of activation");
  hit("清除选择",stock());
  hit("查看凭证详情 " + items[1].email,stock());
  await until(()=>button("删除本地凭证",dialog()) && !button("删除本地凭证",dialog()).disabled,"used detail cannot delete local material");
  hit("删除本地凭证",dialog());
  await until(()=>button("删除 1 条本地凭证",dialog()),"single delete confirmation missing");
  check(dialog().textContent.includes("使用历史") && dialog().textContent.includes("账号不受影响"),"scope of deletion missing");
  hit("取消",dialog()); await until(()=>!dialog(),"single cancel stuck");
  check(mutations.length===0 && !items[1].removedAt,"cancel deleted a credential");

  row(items[0]).querySelector("input").click();
  hit("下一页",stock()); await until(()=>row(items.at(-1)),"second page missing");
  row(items.at(-1)).querySelector("input").click();
  await until(()=>stock().textContent.includes("跨页已选 2 条"),"cross-page selection lost");
  const trigger=hit("删除所选",stock());
  await until(()=>button("删除 2 条本地凭证",dialog()),"batch deletion missing");
  check(dialog().querySelectorAll(".inventory-removal-items li").length===2 && dialog().textContent.includes(items[0].email),"cross-page identities missing");
  check(dialog().scrollWidth===dialog().clientWidth && document.documentElement.scrollWidth<=innerWidth+1,"removal dialog overflows");
  escape(); await until(()=>!dialog() && document.activeElement===trigger,"cancel did not restore trigger focus");
  hit("删除所选",stock()); await until(()=>dialog(),"batch reopen failed");
  mode="lost"; hit("删除 2 条本地凭证",dialog());
  await until(()=>releaseRemoval,"write did not start");
  check(button("关闭删除窗口",dialog()).disabled && button("核对删除结果",dialog()).disabled,"busy deletion status incorrect");
  escape(); check(!!dialog(),"active deletion dismissed");
  releaseRemoval(); await until(()=>button("核对删除结果",dialog()) && !button("核对删除结果",dialog()).disabled,"lost result not recoverable");
  check(!button("删除 2 条本地凭证",dialog()),"unknown result permits a duplicate submission");
  hit("关闭",dialog()); await until(()=>!dialog() && button("查看删除结果",stock()),"pending removal lost");
  hit("运行记录"); await until(()=>one('[aria-label="全部目标运行记录"]'),"history failed");
  hit("库存"); await until(()=>button("查看删除结果",stock()),"pending removal lost across tabs");
  hit("查看删除结果",stock()); await until(()=>button("核对删除结果",dialog()),"pending delete reopen failed");
  unreadableItem=items.at(-1).id;
  const firstLookup=itemReads.length;
  hit("核对删除结果",dialog());
  await until(()=>dialog()?.textContent.includes("HTTP 503"), "missing individual receipt read error");
  const outcomes=dialog().querySelector('[aria-label="本地删除凭证清单"]').children;
  check(outcomes[0].textContent.includes("本地授权材料已删除") && outcomes[1].textContent.includes("HTTP 503") &&
    !button("重试本地删除（1 条）",dialog()), "one failed read discarded the confirmed deletion or permitted a new delete");
  hit("关闭",dialog());
  await until(()=>stock().textContent.includes("1 条本地删除结果待核实"),"completed deletion stayed pending after a sibling read failed");
  unreadableItem="";
  hit("查看删除结果",stock()); await until(()=>button("核对删除结果",dialog()),"remaining delete receipt missing");
  hit("核对删除结果",dialog()); await until(()=>!dialog() && !button("查看删除结果",stock()),"confirmed removal did not close after readback");
  check(itemReads.slice(firstLookup).join() === [items[0].id,items.at(-1).id,items.at(-1).id].join(),
    "verification re-read an already confirmed deletion");
  await until(()=>row(items[4]) && !row(items[4]).querySelector("input").disabled && !row(items[0]) && !row(items.at(-1)),
    "stock did not finish refreshing after deletion readback");
  check(mutations.length===1,"readback replayed deletion");

  mode="partial";
  row(items[4]).querySelector("input").click(); row(items[5]).querySelector("input").click();
  await until(()=>stock().textContent.includes("跨页已选 2 条"),"partial selection missing");
  hit("删除所选",stock()); await until(()=>dialog(),"partial dialog missing"); hit("删除 2 条本地凭证",dialog());
  await until(()=>dialog()?.textContent.includes("已删除 1 条") && dialog().textContent.includes("库存版本已变化"),"partial deletion not expressed per item");
  hit("关闭",dialog()); await until(()=>!dialog(),"partial close failed");
  check(!row(items[4]) && row(items[5]).querySelector("input").disabled,"partial deletion hid an undeleted item");

  mode="pending";
  row(items[6]).querySelector("input").click(); await until(()=>button("删除所选",stock())?.disabled === false,"pending item selection missing");
  hit("删除所选",stock()); await until(()=>dialog(),"pending dialog missing"); hit("删除 1 条本地凭证",dialog());
  await until(()=>button("核对删除结果",dialog()) && !button("核对删除结果",dialog()).disabled,"pending local commit missing");
  hit("核对删除结果",dialog()); await until(()=>button("完成本地清理（1 条）",dialog()),"readback cannot resume committed local deletion");
  check(mutations.length===3,"readback retried local cleanup automatically");
  mode="success"; hit("完成本地清理（1 条）",dialog());
  await until(()=>!dialog() && !row(items[6]),"explicit local cleanup did not close and remove the credential");
  const unrelated = row(items[9]).querySelector("input");
  unrelated.click();
  const rowDelete = hit("删除本地凭证 " + items[1].email,row(items[1]));
  await until(()=>button("删除 1 条本地凭证",dialog()),"direct delete confirmation unavailable");
  check(dialog().querySelectorAll(".inventory-removal-items li").length===1 &&
    dialog().querySelector(".inventory-removal-items bdi").textContent===items[1].email, "direct delete included another selection");
  escape(); await until(()=>!dialog() && document.activeElement===rowDelete,"cancelling direct delete lost row focus");
  check(unrelated.checked && mutations.length===4,"cancelling direct delete changed inventory or selection");
  hit("删除本地凭证 " + items[1].email,row(items[1]));
  await until(()=>button("删除 1 条本地凭证",dialog()),"single confirmation unavailable");
  hit("删除 1 条本地凭证",dialog()); await until(()=>!dialog() && !row(items[1]),"single successful removal did not close");
  await until(()=>document.activeElement===button("导入凭证",stock()),"removed trigger lost focus without a fallback");
  check(unrelated.checked && !items[9].removedAt && mutations.length===5,"single deletion changed a different checked item");
  unrelated.click();
  mode="lost-partial"; releaseRemoval=null;
  row(items[7]).querySelector("input").click(); row(items[8]).querySelector("input").click();
  await until(()=>stock().textContent.includes("跨页已选 2 条"),"lost partial selection missing");
  hit("删除所选",stock()); await until(()=>dialog(),"lost partial dialog missing"); hit("删除 2 条本地凭证",dialog());
  await until(()=>releaseRemoval,"lost partial did not start"); releaseRemoval();
  await until(()=>button("核对删除结果",dialog()) && !button("核对删除结果",dialog()).disabled,"lost partial cannot verify");
  hit("核对删除结果",dialog());
  await until(()=>dialog()?.textContent.includes("其余所选版本已变化") && !button("核对删除结果",dialog()),"version conflict after lost response locked deletion forever");
  hit("关闭",dialog()); await until(()=>!dialog(),"lost partial cannot close");
  check(!button("查看删除结果",stock()),"settled partial stayed pending");
  row(items[9]).querySelector("input").click();
  await until(()=>button("删除所选",stock()) && !button("删除所选",stock()).disabled,"settled conflict prevented unrelated deletion");
  hit("清除选择",stock());
  mode="lost-unstarted"; releaseRemoval=null;
  row(items[10]).querySelector("input").click(); await until(()=>button("删除所选",stock())?.disabled === false,"unstarted selection missing");
  hit("删除所选",stock()); await until(()=>dialog(),"unstarted dialog missing"); hit("删除 1 条本地凭证",dialog());
  await until(()=>releaseRemoval,"unstarted request missing"); releaseRemoval();
  await until(()=>button("核对删除结果",dialog()) && !button("核对删除结果",dialog()).disabled,"unstarted cannot read");
  hit("核对删除结果",dialog()); await until(()=>dialog()?.textContent.includes("原请求仍可能迟到"),"same revision silently treated as a failed delete");
  hit("关闭",dialog()); await until(()=>!dialog() && button("查看删除结果",stock()),"unstarted recovery lost");
  row(items[11]).querySelector("input").click(); await until(()=>button("删除所选",stock())?.disabled === false,"unknown delete globally locks unrelated items");
  hit("清除选择",stock()); row(items[10]).querySelector("input").click();
  await until(()=>row(items[10]).querySelector("input").checked && stock().textContent.includes("跨页已选 1 条"),"pending selection missing");
  check(button("删除所选",stock()).disabled && button("手动上传",stock()).disabled,"unknown item permits duplicate deletion or upload");
  check(button("删除本地凭证 " + items[10].email,row(items[10])).disabled && button("上传凭证 " + items[10].email,row(items[10])).disabled &&
    !button("删除本地凭证 " + items[11].email,row(items[11])).disabled, "pending removal did not isolate its own row actions");
  hit("清除选择",stock());
  hit("查看删除结果",stock()); await until(()=>button("核对删除结果",dialog()),"unstarted removal receipt missing");
  hit("核对删除结果",dialog()); await until(()=>button("重试本地删除（1 条）",dialog()),"no retry for an unchanged local item");
  mode="success"; hit("重试本地删除（1 条）",dialog());
  await until(()=>!dialog() && !row(items[10]),"retried removal did not close and remove the credential");
  check(mutations.length===8 && mutations.every(path=>path==="removal") && remoteCalls===0,"local deletion performed remote work");
  mode="one-pending";
  row(items[12]).querySelector("input").click(); row(items[13]).querySelector("input").click();
  hit("删除所选",stock()); await until(()=>dialog(),"mixed receipt confirmation missing");
  hit("删除 2 条本地凭证",dialog());
  await until(()=>dialog()?.textContent.includes("已确认删除 1 条"),"confirmed deletion missing from the mixed receipt");
  const results = () => dialog().querySelector('[aria-label="本地删除凭证清单"]').children;
  check(results()[0].textContent.includes("本地授权材料已删除"), "mixed receipt hid the confirmed outcome");
  hit("关闭",dialog()); await until(()=>!dialog(),"mixed receipt did not close");
  await until(()=>stock().textContent.includes("1 条本地删除结果待核实"),"unresolved count includes a completed deletion");
  // The same material can be imported again using a new batch and revision.
  delete items[12].removalRequestedAt; delete items[12].removedAt; items[12].revision+=2;
  items[13].removedAt=fixedTime; items[13].revision++;
  hit("查看删除结果",stock()); await until(()=>button("核对删除结果",dialog()),"mixed receipt could not reopen");
  const readsBefore=itemReads.length;
  hit("核对删除结果",dialog()); await until(()=>!dialog() && !button("查看删除结果",stock()),"completed mixed receipt did not close");
  check(itemReads.slice(readsBefore).join()===items[13].id, "checking an unresolved deletion re-read the confirmed outcome");
  await until(()=>row(items[12]) && !row(items[13]), "reimported material was not retained");
  check(mutations.length===9 && mutations.every(path=>path==="removal") && remoteCalls===0, "settling the mixed result issued a write");
  check(!document.body.textContent.includes("SYNTHETIC-SECRET") && !JSON.stringify({...localStorage,...sessionStorage}).includes("SYNTHETIC-SECRET"),"error body leaked");
  check(document.documentElement.scrollWidth<=innerWidth+1,"inventory overflows");
}
run().then(()=>originalFetch("/capture",{method:"POST",body:JSON.stringify({ok:true})}),error=>originalFetch("/capture",{method:"POST",body:JSON.stringify({ok:false,error:String(error.message).slice(0,120)})}));
