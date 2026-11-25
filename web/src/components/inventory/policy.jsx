import React, { useEffect, useLayoutEffect, useState } from "react";
import { Check, ChevronDown, FileText, Layers3, RefreshCw, Send, Settings2, SlidersHorizontal, Trash2 } from "lucide-react";
import { useInventoryAction, useInventoryRead } from "../../hooks/inventory.js";
import { actionNames, inventoryRequest, matchesRun, operationId, reasonText, runFinished, safeFailure, sourceScopes, targetName } from "../../lib/inventory.js";
import { CopyButton, Notice } from "./common.jsx";
import { Observation } from "./observation.jsx";
import { fields, PolicyFields } from "./policyFields.jsx";
import { RunDetail } from "./runDetail.jsx";
import "./policy.css";

const switches = ["enabled","countEnabled","quotaEnabled","refreshEnabled","cleanupEnabled"];

function policyBody(draft) {
  const result = {revision:draft.revision, configRevision:draft.configRevision, quotaBasis:"sum", sourceScope:draft.sourceScope || "all"};
  for (const key of switches) result[key] = draft[key] === true;
  for (const key of Object.keys(fields)) result[key] = Number(draft[key] ?? 0);
  return result;
}
function matchesPolicy(policy, desired) {
  return policy?.quotaBasis === desired.quotaBasis && policy.revision > desired.revision && policy.configRevision === desired.configRevision &&
    (policy.sourceScope || "all") === desired.sourceScope && [...switches, ...Object.keys(fields)].every(key => (policy[key] ?? 0) === desired[key]);
}

export function InventoryPolicy({token,target,targetSelectRef,onTargetChange,onActivity,onDirty,onConfigure,recovery}) {
  const path = "targets/" + target;
  const status = useInventoryRead(token, path);
  const action = useInventoryAction(token, onActivity);
  const [editing,setEditing] = useState(Boolean(recovery.runs[target]?.kind === "policy"));
  const [draft,setDraft] = useState(null);
  const [message,setMessage] = useState("");
  const [feedbackArea,setFeedbackArea] = useState("policy");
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
  useLayoutEffect(() => { onDirty(dirty); return () => onDirty(false); },[onDirty,dirty]);
  function edit(name, value) {
    setDraft(current => ({...(current || saved), configRevision:current?.configRevision ?? connection?.revision, [name]:value}));
    setMessage("");
  }
  function error(problem, candidate, area) {
    setFeedbackArea(area);
    setProblem(true); setMessage(safeFailure(problem));
    if (problem.uncertain) setPending(candidate);
    status.reload();
  }
  function save(event) {
    event.preventDefault();
    if (!dirty || conflict || pending || !status.fresh) return;
    setFeedbackArea("policy");
    const body = policyBody(draft);
    if (body.enabled && !body.countEnabled && !body.quotaEnabled) {
      setProblem(true); setMessage("请至少启用一个补充条件。"); return;
    }
    setMessage("");
    void action.perform(() => inventoryRequest(token,path + "/policy",{method:"PUT",body}), () => {
      setPending({kind:"policy",body}); setProblem(false); setMessage("正在读回已保存的策略。"); status.reload();
    }, e => error(e,{kind:"policy",body},"policy"));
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
    setFeedbackArea("run"); setMessage(""); setReceipt(null);
    void action.perform(() => inventoryRequest(token,path + "/" + kind,{method:"POST",body:request}), value => {
      if (!matchesRun(value,expected)) {
        setPending(verifying ? pending : expected);
        setProblem(true); setMessage("回执与本次操作的编号或版本不符，请读取本地回执。");
        status.reload();
        return;
      }
      setReceipt(value);
      if (!runFinished(value)) {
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
    }, e => error(e,verifying ? pending : expected,"run"));
  }
  function verifyPending() {
    if (pending?.kind !== "run") { status.reload(); return; }
    setFeedbackArea("run");
    const id = pending.id;
    void action.perform(() => inventoryRequest(token,"runs?" + new URLSearchParams({target,operationId:id,page:1,pageSize:1})), result => {
      const verified = result.items?.find(item => matchesRun(item,pending));
      if (runFinished(verified)) {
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
    }, e => error(e,pending,"run"));
  }
  const visibleReceipt = [receipt, status.data?.lastRun].find(run => run && run.target === target && run.configRevision === connection?.revision && run.policyRevision === saved?.revision);
  const blocked = action.busy || !status.fresh || !connection?.configured || dirty || status.data?.running;
  const noConditions = policy?.enabled && !policy.countEnabled && !policy.quotaEnabled;
  const needsConnection = connection && !connection.configured && (policy?.enabled || policy?.cleanupEnabled);
  function actionButton(kind, Icon, style = "secondary-button") {
    const locked = blocked || (pending && (kind !== "observe" || pending.kind !== "run")) ||
      (bindingChanged && requiresBinding(kind)) || (kind === "cleanup" && !saved?.cleanupEnabled);
    const hint = kind === "execute" ? "按已保存策略补充。启用上传质量探测时可能消耗额度。" : undefined;
    return <button type="button" className={style} title={hint} disabled={!!locked} onClick={() => run(kind)}><Icon size={15} aria-hidden="true"/>{actionNames[kind]}</button>;
  }
  const verifyButton = <button type="button" className="secondary-button" disabled={action.busy} onClick={verifyPending}><FileText size={15} aria-hidden="true"/>核对本地回执</button>;
  const groups = connection?.sub2apiUpload?.groupIds || [];
  const unconfigured = status.error ? "读取失败" : !status.data ? "正在读取…" : "未配置";
  const scopeLabel = !connection?.configured ? unconfigured : connection.sub2apiUpload ? "未分组" : "配置待核实";
  const conditions = saved && [
    saved.countEnabled && "正常凭证低于 " + saved.targetCount + " 条",
    saved.quotaEnabled && "合计额度低于 " + saved.thresholdPercent + "%",
  ].filter(Boolean);
  return <div className="inventory-policy-workspace">
    <section className="inventory-panel inventory-policy-card" aria-label={targetName(target) + " 补充策略设置"}>
      <div className="inventory-policy-scope">
        <div className="inventory-target-identity">
          <label className="inventory-target-label"><span>管理目标</span>
            <select aria-label="管理目标" ref={targetSelectRef} value={target} disabled={action.busy}
              onChange={event => { void onTargetChange(event.target.value); }}>
              <option value="cpa">CPA</option><option value="sub2api">Sub2API</option>
            </select>
          </label>
          <div className="inventory-connection"><span className="sr-only">已保存服务地址</span><strong>{connection?.baseUrl || unconfigured}</strong></div>
          {target === "sub2api" && <span className="inventory-policy-pools" aria-label="服务配置号池">
            <Layers3 size={14} aria-hidden="true"/>号池
            {connection?.configured && groups.length > 0 ? groups.map(id => <bdi key={id}>#{id}</bdi>) : <strong>{scopeLabel}</strong>}
          </span>}
        </div>
        <div className="inventory-target-tools">
          <button type="button" className="selection-text-button" onClick={() => onConfigure(target)}><Settings2 size={15} aria-hidden="true"/>服务配置</button>
          <button type="button" className="icon-button inventory-local-reload" title="读取本地状态" aria-label="读取本地状态" onClick={status.reload} disabled={!status.fresh && !status.error}><RefreshCw size={15} aria-hidden="true"/></button>
        </div>
      </div>
      <Notice warning>{status.error}</Notice>
      {bindingChanged && <div className="inventory-connection-change"><Notice warning>连接已变更。确认当前目标并保存策略后，自动补充与清理才能恢复。</Notice>
        {!dirty && <button type="button" className="secondary-button" disabled={action.busy || !!pending || !status.fresh} onClick={() => { setEditing(true); setDraft({...saved,configRevision:connection.revision}); }}>使用当前目标连接</button>}</div>}
    </section>
    {saved && <div className="section-card inventory-policy-sheet">
      <div className="inventory-rule-summary" aria-label="已保存的补充策略">
        <div>
          <strong className="inventory-automation-state" data-enabled={saved.enabled}>{saved.enabled ? "自动补充已开启" : "自动补充已关闭"}</strong>
          <span className="inventory-rule-schedule">每 {saved.intervalMinutes} 分钟 · 单轮最多 {saved.roundLimit} 条</span>
          <p>{conditions.length ? conditions.join(" 或 ") : "数量与额度条件均已关闭"}<span className="inventory-summary-source">{sourceScopes[saved.sourceScope || "all"]}</span></p>
        </div>
        <div className="inventory-rule-edit">
          {!editing && dirty && <span role="status">有未保存的修改</span>}
          <button type="button" className="secondary-button" aria-expanded={editing} aria-controls="inventory-policy-editor"
            onClick={() => setEditing(value => !value)}><SlidersHorizontal size={15} aria-hidden="true"/>{editing ? "收起编辑" : "编辑策略"}</button>
        </div>
      </div>
      <section id="inventory-policy-editor" className="inventory-panel inventory-rule-card" aria-label="补充规则" hidden={!editing}>
        <form onSubmit={save} className="inventory-policy-form">
          <PolicyFields target={target} policy={policy} disabled={action.busy || !!pending} onChange={edit}/>
          <Notice warning>{conflict && "已保存策略或目标连接发生变化。草稿已保留，请放弃草稿后读取最新版本。"}</Notice>
          <Notice warning>{needsConnection && "请先在服务配置中保存目标地址和管理密钥。"}</Notice>
          <Notice warning>{noConditions && "请至少启用一个补充条件。"}</Notice>
          {feedbackArea === "policy" && <Notice warning={problem}>{message}</Notice>}
          {pending?.kind === "policy" && <div className="inventory-actions">{verifyButton}
            {status.fresh && !matchesPolicy(saved,pending.body) && <button type="button" className="secondary-button" disabled={action.busy} onClick={() => { setPending(null); setDraft(null); setProblem(false); setMessage("已采用服务端当前保存的策略版本，请核对设置。"); }}>采用当前保存版本 {saved?.revision}</button>}</div>}
          <div className="inventory-policy-footer">
            <span className={dirty ? "is-dirty" : ""}>{dirty ? "有未保存的修改" : "策略版本 " + (saved?.revision ?? "—")}</span>
            <div className="inventory-actions">{dirty && !pending && <button type="button" className="secondary-button" disabled={action.busy} onClick={() => { setDraft(null); setMessage(""); }}>放弃草稿</button>}
              <button className="primary-button" disabled={!dirty || !status.fresh || conflict || action.busy || !!pending || noConditions || needsConnection}><Check size={15} aria-hidden="true"/>保存策略</button>
            </div>
          </div>
        </form>
      </section>
      <section className="inventory-panel inventory-operations-card" aria-label="远端操作">
        {!connection?.configured && status.fresh && <Notice>{connection?.issue ? reasonText(connection.issue) : "请先保存目标连接，再刷新观察或执行远端操作。"}</Notice>}
        {dirty && !pending && <Notice>远端操作等待策略草稿保存或放弃。</Notice>}
        <Notice>{(status.data?.running || action.busy && feedbackArea === "run") && "本目标操作正在运行…"}</Notice>
        {feedbackArea === "run" && <Notice warning={problem}>{message}</Notice>}
        {pending?.kind === "run" && <div className="inventory-pending-receipt">
          <span>待核实的操作编号</span><div className="inventory-actions"><code>{pending.id}</code><CopyButton value={pending.id}/>{verifyButton}</div>
        </div>}
        <Observation policy={saved} observation={status.data?.observation} target={target} configured={Boolean(connection?.configured)}
          refreshButton={<div className="inventory-actions inventory-operation-tools">{actionButton("observe",RefreshCw)}{actionButton("preview",FileText)}{actionButton("execute",Send,"primary-button inventory-execute-button")}</div>}/>
        <details className="inventory-policy-disclosure inventory-cleanup-actions">
          <summary><Trash2 size={15} aria-hidden="true"/><span>远端清理</span><ChevronDown size={15} aria-hidden="true"/></summary>
          <p>{target === "cpa" ? "仅清理匹配上传绑定、当前授权被拒绝，且目标最近 10 分钟内确认无法刷新的凭证。" : "Sub2API 的受限接口缺少永久失效证据。可在目标管理台核对账号。"}</p>
          <div className="inventory-actions">{actionButton("cleanup-preview",FileText)}{actionButton("cleanup",Trash2,"secondary-button inventory-cleanup-button")}</div>
        </details>
        {visibleReceipt && <section className="inventory-latest-run" aria-label="最近操作回执"><RunDetail run={visibleReceipt}/></section>}
        {receipt && !visibleReceipt && <Notice>本次回执属于此前的策略或连接版本，可在运行记录中查看。</Notice>}
      </section>
    </div>}
  </div>;
}
