import React, { useState } from "react";
import { createRoot } from "react-dom/client";
import { ManualUploadDialog } from "../src/components/inventory/manualUpload.jsx";

const item = {id:"a".repeat(64), label:"progress@example.test", compatible:["cpa"], state:"available", revision:1, generation:1, scoped:false};
const select = [item];
const nativeFetch = window.fetch.bind(window);
const lost = innerWidth < 600;
const json = (value, status = 200) => new Response(JSON.stringify(value), {status, headers:{"Content-Type":"application/json"}});
const pause = ms => new Promise(resolve => setTimeout(resolve, ms));
const button = label => [...document.querySelectorAll("button")].find(node => node.textContent.trim() === label);
const text = () => document.querySelector("form")?.textContent || "";
const hiddenDiagnostic = "synthetic-private-diagnostic";
let operation, releasePost, postSignal, readCase = "missing";
let writes = 0, reads = 0, settled = 0, recovery = false;

function check(value, message) { if (!value) throw new Error(message); }
async function until(get, message) {
  parent.document.documentElement.dataset.inventoryCheck = message;
  for (let i = 0; i < 380; i++) {
    const value = get();
    if (value) return value;
    await pause(20);
  }
  throw new Error(message);
}

function runAt(state, code, outcome, finished = false) {
  const saved = outcome === "saved" ? 1 : 0;
  return {operationId:operation, action:"manual-upload", target:"cpa", configRevision:"connection-a",
    policyRevision:5, planned:1, accepted:saved, dispatched:saved, pending:saved, remaining:1-saved, code:finished ? "manual_upload_complete" : "started",
    ...(finished ? {finishedAt:"2026-12-07T00:00:00Z"} : {}),
    selections:[{id:item.id, revision:item.revision, useTargetSettings:false, expectedState:item.state}],
    claims:[{id:item.id,operationId:"manual-child",generation:1}],
    results:[{id:item.id, operationId:"manual-child", state, code, outcome, ...(saved ? {remoteId:"saved.json"} : {})}]};
}

window.fetch = async (url, options) => {
  const target = new URL(url, location.href);
  check(options.headers["X-Console-Token"] === "fixture" && options.cache === "no-store", "upload escaped the local private API");
  if (target.pathname === "/api/inventory/targets/cpa" && options.method === "GET") {
    return json({policy:{revision:4}, connection:{configured:true, baseUrl:"https://example.invalid", revision:"connection-a"}});
  }
  if (target.pathname === "/api/inventory/targets/cpa/manual-upload" && options.method === "POST") {
    writes++;
    const body = JSON.parse(options.body);
    check(writes === 1 && body.ids.length === 1 && body.ids[0].id === item.id && body.ids[0].expectedState === item.state, "unexpected manual submission");
    operation = body.operationId;
    postSignal = options.signal;
    if (lost) throw new Error(hiddenDiagnostic);
    await new Promise(resolve => { releasePost = resolve; });
    return json(runAt("paused", "identity_conflict", "not_sent", true));
  }
  check(target.pathname === "/api/inventory/runs" && options.method === "GET" &&
    target.searchParams.get("target") === "cpa" && target.searchParams.get("operationId") === operation &&
    target.searchParams.get("page") === "1" && target.searchParams.get("pageSize") === "1", "read outside the submitted operation");
  reads++;
  const final = runAt("accepted", "remote_accepted", "saved", true);
  let row;
  if (lost) {
    if (readCase === "missing") return json({items:[],total:0});
    if (readCase === "failed") return json({error:hiddenDiagnostic}, 503);
    if (readCase === "incomplete") {
      row = reads === 4 ? {...final, results:[]} : reads === 5 ? {...final, accepted:0} :
        {...final,selections:[{...final.selections[0],revision:item.revision+1}]};
    } else row = final;
  } else {
    const stages = [
      {...final, configRevision:"old-connection"},
      {...runAt("claimed", "quality_probe_started", "not_sent"),code:"running"},
      runAt("dispatching", "upload_intent", undefined),
      runAt("accepted", "remote_accepted", "saved"),
      {...final,results:[{...final.results[0],id:"b".repeat(64)}]},
      runAt("claimed", "CLAIMED", "not_sent"),
      runAt("accepted", "remote_accepted", "saved"),
      {...final,results:[{...final.results[0],operationId:"other-child"}],claims:[{...final.claims[0],operationId:"other-child"}]},
      final,
    ];
    row = stages[reads - 1];
  }
  return json({items:row ? [row] : [],total:row ? 1 : 0});
};

function Fixture() {
  const [pending, setPending] = useState({});
  const [busy, setBusy] = useState(false);
  return <>
    <button type="button" disabled={busy}>运行记录</button>
    <ManualUploadDialog token="fixture" selection={select} initialTarget="cpa" pendingUploads={pending}
      onActivity={setBusy} onClose={() => {}} onConfigure={() => {}} onReceipt={() => { settled++; }}
      onPending={(id, record) => { recovery = Boolean(record); setPending(record ? {[id]:record} : {}); }}/>
  </>;
}

// The item can already report CLAIMED while the parent journal is
// still adding that claim. Both local reads show the same progress.
async function verifyLateClaim(root, stop) {
  operation = "later-claim";
  const items = [item];
  const record = {id:operation,target:"cpa",action:"manual-upload",configRevision:"connection-a",items};
  const pending = runAt("claimed", "CLAIMED", "not_sent");
  const saved = runAt("accepted", "remote_accepted", "saved", true);
  const conflict = {...saved,claims:[{...saved.claims[0],generation:2}]};
  const snapshots = [{...pending,claims:undefined}, pending, conflict, conflict, conflict, saved];
  let cleared = false, resolved, parsed = 0;
  window.fetch = async (raw, options) => {
    const url = new URL(raw,location.href);
    if (options.method !== "GET") writes++;
    check(options.method === "GET" && url.origin === location.origin && url.pathname === "/api/inventory/runs" &&
      url.searchParams.get("target") === record.target && url.searchParams.get("operationId") === operation &&
      options.headers["X-Console-Token"] === "fixture" && options.cache === "no-store", "late claim left local readback");
    // The first read already paints “claimed”. A second fetch starting
    // does not imply its body was decoded before the user stopped waiting.
    const response = json({items:[snapshots[reads++]],total:1});
    const decode = response.json.bind(response);
    response.json = async () => {
      const data = await decode();
      parsed++;
      return data;
    };
    return response;
  };
  root.render(<ManualUploadDialog token="fixture" initialRecord={record} selection={items} pendingUploads={{[record.id]:record}}
    onPending={(_, value) => { cleared = !value; }} onReceipt={value => { resolved = value; }} onClose={() => {}}/>);
  const retry = () => button("核对上传回执");
  await until(() => reads === 2 && parsed === 2 && text().includes("已领取凭证"),"claim did not reach the same visible step");
  if (stop) {
    button("结束等待").click();
    (await until(retry,"cannot recheck after ending the wait")).click();
  }
  await until(() => resolved || retry() && text().includes("逐条回执尚不完整"),"late claim check remained busy");
  check(!resolved && !cleared && reads === 5 && parsed === 5 && !text().includes("上传成功"),"unchanged progress lost a newly observed generation");
  retry().click();
  await until(() => cleared && resolved && text().includes("上传成功"),"matching generation did not settle");
  check(reads === 6 && parsed === 6 && resolved.claims[0].generation === 1 && writes === 0,"late claim verification changed request or evidence");
}

async function verifyInterrupted(root) {
  // The first GET after a reload adds the child operation IDs and one
  // confirmed save without a preceding progress poll.
  const items = [item, {...item,id:"b".repeat(64)}];
  const record = {id:"interrupted",target:"cpa",action:"manual-upload",configRevision:"connection-b",items};
  const first = {id:items[0].id,operationId:"first-child",state:"accepted",code:"remote_accepted",outcome:"saved",remoteId:"first.json"};
  const second = {...first,id:items[1].id,operationId:"second-child",remoteId:"second.json"};
  const unknown = {id:items[1].id,operationId:"second-child",state:"upload_unknown",code:"upload_result_unknown",outcome:"unknown"};
  const run = {operationId:record.id,target:record.target,action:record.action,configRevision:record.configRevision,
    selections:items.map(({id,revision,state})=>({id,revision,expectedState:state,useTargetSettings:false})),
    claims:[first,second].map(({id,operationId})=>({id,operationId,generation:1})),
    code:"interrupted_check_receipts",planned:2,dispatched:2,accepted:2,pending:2,remaining:0,results:[first,second]};
  const snapshots = [
    {...run,accepted:1,results:[first,unknown]},
    {...run,results:[first,{...second,operationId:"different-child"}]},
    {...run,results:[{...first,remoteId:"different.json"},second]},
    {...run,code:"running"},
    run,
  ];
  let requests = 0, cleared = false, resolved;
  window.fetch = async (raw, options) => {
    const url = new URL(raw,location.href);
    if (options.method !== "GET") writes++;
    check(options.method === "GET" && url.origin === location.origin && url.pathname === "/api/inventory/runs" && url.searchParams.get("target") === record.target &&
      url.searchParams.get("operationId") === record.id && options.headers["X-Console-Token"] === "fixture" && options.cache === "no-store",
      "interrupted recovery left its authenticated local read");
    return json({items:[snapshots[requests++]],total:1});
  };
  root.render(<ManualUploadDialog token="fixture" initialRecord={record} selection={items} pendingUploads={{[record.id]:record}}
    onPending={(_, value) => { cleared = !value; }} onReceipt={value => { resolved = value; }} onClose={() => {}}/>);
  const retry = () => button("核对上传回执");
  const statuses = () => [...document.querySelectorAll(".inventory-upload-results strong")].map(node => node.textContent).join();
  (await until(() => statuses()==="上传成功,上传结果待核实" && retry(),"interrupted result unavailable")).click();
  await until(() => resolved || retry() && text().includes("逐条回执尚不完整"),"conflicting read remained busy");
  check(!resolved && !cleared,"conflicting or stale history replaced an interrupted receipt");
  check(requests === 4 && statuses()==="上传成功,上传结果待核实","conflicting read discarded prior delivery evidence");
  retry().click();
  await until(() => cleared && resolved && statuses()==="上传成功,上传成功","consistent original receipt did not settle");
  check(requests === 5 && resolved.results[1].operationId==="second-child" && writes===0,"interrupted verification repeated a write or changed the child");
}

async function verify() {
  const root = createRoot(document.getElementById("root"));
  if (innerWidth === 720) return verifyInterrupted(root);
  if (innerWidth === 840 || innerWidth === 960) return verifyLateClaim(root,innerWidth === 960);
  root.render(<Fixture/>);
  const send = await until(() => { const node = button("上传 1 条凭证"); return node && !node.disabled && node; }, "upload form unavailable");
  send.click();
  if (lost) {
    for (const [mode, next, reason] of [
      ["missing", "incomplete", "尚未取得与本次上传匹配的回执"],
      ["incomplete", "failed", "逐条回执尚不完整"],
      ["failed", "complete", "暂时无法读取本地上传回执"],
    ]) {
      const retry = await until(() => text().includes(reason) && button("核对上传回执"), "lost response remained busy after " + mode);
      check(recovery && !settled && !button("运行记录").disabled && !text().includes(hiddenDiagnostic), "read error settled, locked, or exposed the upload");
      readCase = next;
      retry.click();
    }
  } else {
    await until(() => text().includes("正在进行上传前模型检查") && text().includes(item.label), "model check and selected identity missing");
    await until(() => text().includes("正在等待目标保存回执"), "missing durable send intent");
    check(!text().includes("上传成功") && !text().includes("尚未发送") && recovery && button("运行记录").disabled, "dispatch intention classified as a delivery result");
    await until(() => text().includes("健康状态和剩余额度") && text().includes("已确认保存 1 / 1 条"), "confirmed save hidden during CPA observation");
    await until(() => reads === 6, "did not read the subsequent journal snapshots");
    check(!settled && !text().includes("已领取凭证") && text().includes("已确认保存 1 / 1 条"), "stale or unrelated receipt overwrote the confirmed save");
    await until(() => reads === 8, "did not follow the pending child's journal");
    check(!settled && recovery, "a different child operation settled an earlier save");
  }
  await until(() => settled === 1 && text().includes("上传成功") && !button("运行记录").disabled, "matching final receipt did not settle the original upload");
  check(!recovery && writes === 1 && !button("核对上传回执"), "settled receipt retained the operation or duplicated the POST");
  if (!lost) {
    check(!postSignal?.aborted, "journal settlement cancelled the write in flight");
    releasePost();
    await pause(25);
    check(settled === 1 && text().includes("上传成功") && !text().includes("身份冲突"), "late original POST replaced the final journal");
  }
  window.dispatchEvent(new Event("online"));
  await pause(30);
  check(reads === (lost ? 10 : 9) && writes === 1, "settled operation continued reading or writing");
}

verify().then(() => nativeFetch("/capture", {method:"POST",body:JSON.stringify({ok:true})}),
  error => nativeFetch("/capture", {method:"POST",body:JSON.stringify({ok:false,error:error.message})}));
