import React, { useEffect, useState } from "react";
import { useInventoryAction, useInventoryRead } from "../../hooks/inventory.js";
import { actionNames, inventoryRequest, operationId, safeFailure, targetName } from "../../lib/inventory.js";
import { CopyButton, Notice, RunDetail } from "./common.jsx";
import { Observation } from "./observation.jsx";

const numbers = [
  ["targetCount", "目标正常数量 N", 1], ["thresholdPercent", "合计剩余额度阈值（%）", 0],
  ["intervalMinutes", "巡检间隔（分钟）", 1], ["roundLimit", "单轮补充上限", 1],
  ["totalLimit", "远端记录总量上限", 1], ["cooldownMinutes", "两轮补充间隔（分钟）", 0],
  ["cleanupLimit", "单轮清理上限", 1],
];
const switches = [
  ["enabled", "启用自动补充"], ["countEnabled", "按正常凭证数量补充"], ["quotaEnabled", "按汇总剩余额度补充"],
  ["refreshEnabled", "允许补充所需的本地库存 token 刷新"], ["cleanupEnabled", "启用本目标的远端自动清理"],
];
function policyBody(draft) {
  const result = {revision:draft.revision, configRevision:draft.configRevision, quotaBasis:"sum"};
  for (const [key] of switches) result[key] = draft[key] === true;
  for (const [key] of numbers) result[key] = Number(draft[key]);
  result.groupId = Number(draft.groupId || 0);
  return result;
}
function matchesReceipt(run, expected) {
  return run?.operationId === expected.id && run.target === expected.target && run.action === expected.action && run.policyRevision === expected.policyRevision && run.configRevision === expected.configRevision;
}
function finished(run) {
  return typeof run?.finishedAt === "string" && Number.isFinite(Date.parse(run.finishedAt)) &&
    !run.finishedAt.startsWith("0001-") && typeof run.code === "string" && run.code.length > 0 &&
    run.code !== "started" && run.code !== "interrupted_check_receipts";
}
function matchesPolicy(policy, desired) {
  return policy?.quotaBasis === desired.quotaBasis && policy.revision > desired.revision && policy.configRevision === desired.configRevision && [...switches, ...numbers, ["groupId"]].every(([key]) => (policy[key] ?? 0) === desired[key]);
}

export function InventoryPolicy({token,target,onActivity,onDirty,onConfigure,recovery}) {
  const path = "targets/" + target;
  const status = useInventoryRead(token, path);
  const action = useInventoryAction(token, onActivity);
  const [draft,setDraft] = useState(null);
  const [message,setMessage] = useState("");
  const [problem,setProblem] = useState(false);
  const [pending,updatePending] = useState(recovery.runs[target] || null);
  function setPending(value) { recovery.runs[target] = value; updatePending(value); }
  const [receipt,setReceipt] = useState(null);
  const saved = status.data?.policy;
  const connection = status.data?.connection;
  const bindingChanged = Boolean(saved?.configRevision && connection?.configured && saved.configRevision !== connection.revision);
  const conflict = !!(draft && saved && (draft.revision !== saved.revision || draft.configRevision !== connection?.revision));
  const dirty = Boolean(draft);
  const policy = draft || saved;
  useEffect(() => { onDirty(dirty); return () => onDirty(false); },[onDirty,dirty]);
  function edit(name, value) {
    setDraft(current => ({...(current || saved), configRevision:current?.configRevision ?? connection?.revision, [name]:value}));
    setMessage("");
  }
  function error(problem, candidate) {
    setProblem(true); setMessage(safeFailure(problem));
    if (problem.uncertain) setPending(candidate);
    status.reload();
  }
  function save(event) {
    event.preventDefault();
    if (!dirty || conflict || pending || !status.fresh) return;
    const body = policyBody(draft);
    if ((body.enabled && !body.countEnabled && !body.quotaEnabled) || !Number.isSafeInteger(body.groupId)) {
      setProblem(true); setMessage("请核对补充条件与分组编号。"); return;
    }
    setMessage("");
    void action.perform(() => inventoryRequest(token,path + "/policy",{method:"PUT",body}), () => {
      setPending({kind:"policy",body}); setProblem(false); setMessage("正在读回已保存的策略。"); status.reload();
    }, e => error(e,{kind:"policy",body}));
  }
  useEffect(() => {
    if (pending?.kind === "policy" && status.fresh && matchesPolicy(saved,pending.body)) {
      setDraft(null); setPending(null); setMessage("策略已保存并读回确认。"); setProblem(false);
    }
  },[saved,pending,status.fresh]);
  const requiresBinding = kind => kind === "execute" || kind === "cleanup";
  function run(kind) {
    const verifying = kind === "observe" && pending?.kind === "run";
    if (!status.fresh || dirty || pending && !verifying || (bindingChanged && requiresBinding(kind)) || status.data?.running || !connection?.configured) return;
    const id = operationId();
    const request = {operationId:id, policyRevision:saved.revision, configRevision:connection.revision};
    const expected = {kind:"run", id, target, action:kind, policyRevision:saved.revision, configRevision:connection.revision};
    setMessage(""); setReceipt(null);
    void action.perform(() => inventoryRequest(token,path + "/" + kind,{method:"POST",body:request}), value => {
      if (!matchesReceipt(value,expected)) {
        setPending(verifying ? pending : expected);
        setProblem(true); setMessage("回执与本次操作的编号或版本不符，请读取本地回执。");
        status.reload();
        return;
      }
      setReceipt(value);
      if (!finished(value)) {
        setPending(verifying ? pending : expected); setProblem(false); setMessage("已提交操作，正在等候对应的最终回执。");
      } else if (verifying) {
        // A completed, bound observation can settle an interrupted run after
        // the server has reconciled every possibly sent item in its journal.
        const reconciled = (pending.interrupted || pending.missing) && pending.configRevision === value.configRevision &&
          value.observation?.complete === true && value.code === value.observation.reason && value.pending === 0;
        if (reconciled) setPending(null);
        setMessage(reconciled ? "已取得新鲜观察，当前目标没有待核实的远端派发。原操作结果以逐项回执为准。" : "已读回远端观察，请继续按原编号核对回执。");
        setProblem(!reconciled);
      } else {
        setProblem(false); setMessage("已收到本次操作记录。");
      }
      status.reload();
    }, e => error(e,verifying ? pending : expected));
  }
  function verifyPending() {
    if (pending?.kind !== "run") { status.reload(); return; }
    const id = pending.id;
    void action.perform(() => inventoryRequest(token,"runs?" + new URLSearchParams({target,operationId:id,page:1,pageSize:1})), result => {
      const verified = result.items?.find(item => matchesReceipt(item,pending));
      if (finished(verified)) {
        setPending(null); setReceipt(verified); setMessage("已核对本次操作回执。"); setProblem(false);
      } else if (verified) {
        const interrupted = verified.code === "interrupted_check_receipts";
        setPending({...pending,interrupted}); setReceipt(verified); setProblem(interrupted);
        setMessage(interrupted ? "运行中断，请刷新远端观察以核实未决操作。" : "操作已受理，等待最终回执。");
      } else {
        setPending({...pending,missing:true}); setProblem(true);
        setMessage("尚未找到原操作编号。可再次读取回执，或刷新远端观察核实本目标有无未决操作。");
      }
      status.reload();
    }, e => error(e,pending));
  }
  const visibleReceipt = [receipt, status.data?.lastRun].find(run => run && run.target === target && run.configRevision === connection?.revision && run.policyRevision === saved?.revision);
  const blocked = action.busy || !status.fresh || !connection?.configured || dirty || status.data?.running;
  return <div className="inventory-stack">
    <section className="section-card inventory-panel">
      <div className="inventory-title"><h2>{targetName(target)} 补充策略</h2><button type="button" className="secondary-button" onClick={status.reload}>读取本地状态</button></div>
      <div className="inventory-connection"><span>已保存目标 <strong>{connection?.baseUrl || (connection ? "未配置" : "正在读取")}</strong></span><button type="button" className="selection-text-button" onClick={() => onConfigure(target)}>服务配置</button></div>
      <Notice warning>{status.error}</Notice>
      {bindingChanged && <div className="inventory-actions"><Notice warning>连接已变更。确认当前目标并保存策略后，自动补充与清理才能恢复。</Notice>
        {!dirty && <button type="button" className="secondary-button" disabled={action.busy || !!pending || !status.fresh} onClick={() => setDraft({...saved,configRevision:connection.revision})}>使用当前目标连接</button>}</div>}
      {policy && <form onSubmit={save}>
        <fieldset disabled={action.busy || !!pending}><legend>触发规则与运行限制</legend>
          <div className="inventory-switches">{switches.map(([key,label]) => <label key={key}><input type="checkbox" checked={policy[key] === true} onChange={e => edit(key,e.target.checked)}/>{label}</label>)}</div>
          <div className="inventory-fields">{numbers.map(([name,label,min]) => <label key={name}>{label}<input type="number" required min={min} step="1" value={policy[name] ?? ""} onChange={e => edit(name,e.target.value)}/></label>)}
            {target === "sub2api" && <label>目标分组（0 为全部）<input type="number" required min="0" step="1" value={policy.groupId ?? 0} onChange={e => edit("groupId",e.target.value)}/></label>}
          </div>
        </fieldset>
        <Notice warning>{conflict && "已保存策略或目标连接发生变化。草稿已保留，请放弃草稿后读取最新版本。"}</Notice>
        <div className="inventory-actions"><button className="primary-button" disabled={!dirty || !status.fresh || conflict || action.busy || !!pending}>保存策略</button>
          {dirty && !pending && <button type="button" className="secondary-button" disabled={action.busy} onClick={() => setDraft(null)}>放弃草稿</button>}
          <span className="inventory-muted">{saved?.enabled ? "已开启自动补充" : "自动补充已关闭"} · 策略版本 {saved?.revision ?? "—"}</span>
        </div>
      </form>}
    </section>
    <section className="section-card inventory-panel"><h2>检查与执行</h2>
      <p className="inventory-muted">{target === "cpa" ? "观察通过管理端读取目标当前授权的用量。" : "观察读取目标已有的调度状态和短周期、周额度快照。"} 补充时若配置了模型质量门禁，探测可能消耗模型额度。</p>
      <details><summary>目标协议能力与限制</summary>{target === "sub2api" ?
        <p>Sub2API 分页读取 OpenAI 账号与已保存的用量窗口，支持分组。2.24.1 还读取 AI 调度范围及 performance 暂停状态，目标可能填充展示缓存。每个额度窗口需要独立的百分比、匹配的时长和更新时间。</p> :
        <p>CPA 读取全部 Codex 授权文件，通过目标持有的授权向固定用量端点查询。管理转发需要单独核对上游状态。分组筛选不可用。删除还需近期不可恢复的刷新证据、当前授权拒绝与匹配的上传绑定。</p>}
      </details>
      <div className="inventory-actions">{["observe","preview","execute","cleanup-preview","cleanup"].map(kind => <button key={kind} type="button" className="secondary-button" disabled={blocked || Boolean(pending && (kind !== "observe" || pending.kind !== "run")) || (bindingChanged && requiresBinding(kind)) || (kind === "cleanup" && !saved?.cleanupEnabled)} onClick={() => run(kind)}>{actionNames[kind]}</button>)}</div>
      <p className="inventory-muted">{target === "cpa"
        ? "CPA 清理前重新核实本功能的文件绑定、当前授权拒绝和目标最近 10 分钟内记录的不可恢复刷新失败。其他来源需在目标中手动处理。"
        : "已核对的 Sub2API 2.24.1 与 0.2.24 缺少绑定当前授权的独立永久失效证据。清理预览会列出可核实的数量，账号删除请在目标控制台处理。"}</p>
      <Notice>{(action.busy || status.data?.running) && "本目标操作正在运行…"}</Notice>
      <Notice warning={problem}>{message}</Notice>
      {pending && <div className="inventory-actions">{pending.id && <><code>{pending.id}</code><CopyButton value={pending.id}/></>}
        <button type="button" className="secondary-button" disabled={action.busy} onClick={verifyPending}>核对本地回执</button>
        {pending.kind === "policy" && status.fresh && !matchesPolicy(saved,pending.body) && <button type="button" className="secondary-button" disabled={action.busy} onClick={() => { setPending(null); setDraft(null); setMessage("已采用服务端当前保存的策略版本，请核对设置。"); }}>采用当前保存版本 {saved?.revision}</button>}</div>}
      {visibleReceipt && <RunDetail run={visibleReceipt}/>}
      {receipt && !visibleReceipt && <Notice>本次回执属于此前的策略或连接版本，可在运行记录中查看。</Notice>}
    </section>
    {saved && <Observation key={status.data?.observation?.at || "observation"} policy={saved} observation={status.data?.observation} target={target}/>}
  </div>;
}
