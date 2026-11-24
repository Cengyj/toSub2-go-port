import React, { useEffect, useLayoutEffect, useState } from "react";
import { Check, ChevronDown, CircleHelp, Clock3, FileText, Network, RefreshCw, Send, ShieldCheck, Trash2 } from "lucide-react";
import { useInventoryAction, useInventoryRead } from "../../hooks/inventory.js";
import { actionNames, inventoryRequest, operationId, safeFailure, sourceScopes, targetName } from "../../lib/inventory.js";
import { CopyButton, Notice, RunDetail } from "./common.jsx";
import { Observation } from "./observation.jsx";
import "./policy.css";

const fields = {
  targetCount: ["目标正常数量", "条", 1, 100000], thresholdPercent: ["合计剩余额度阈值", "%", 0, 1000000000],
  intervalMinutes: ["巡检间隔", "分钟", 1, 10080], cooldownMinutes: ["两轮补充间隔", "分钟", 0, 10080],
  roundLimit: ["单轮补充上限", "条", 1, 100], totalLimit: ["远端记录总量上限", "条", 1, 100000],
  cleanupLimit: ["单轮清理上限", "条", 1, 100], groupId: ["目标分组编号（0 为全部）", "", 0, Number.MAX_SAFE_INTEGER],
};
const switches = ["enabled","countEnabled","quotaEnabled","refreshEnabled","cleanupEnabled"];

function NumberField({name,policy,onChange}) {
  const [label,unit,min,max] = fields[name];
  return <label className="inventory-policy-number"><span>{label}</span>
    <span className="inventory-policy-input"><input type="number" required min={min} max={max} step="1" value={policy[name] ?? (name === "groupId" ? 0 : "")} onChange={event => onChange(name,event.target.value)}/>
      {unit && <span>{unit}</span>}
    </span>
  </label>;
}

function PolicyToggle({name,title,hint,policy,onChange}) {
  return <label className="inventory-policy-toggle">
    <span><strong>{title}</strong>{hint && <small>{hint}</small>}</span>
    <span className="totp-option-switch"><input type="checkbox" role="switch" checked={policy[name] === true} aria-label={title} onChange={event => onChange(name,event.target.checked)}/><span aria-hidden="true"/></span>
  </label>;
}

function policyBody(draft) {
  const result = {revision:draft.revision, configRevision:draft.configRevision, quotaBasis:"sum", sourceScope:draft.sourceScope || "all"};
  for (const key of switches) result[key] = draft[key] === true;
  for (const key of Object.keys(fields)) result[key] = Number(draft[key] ?? 0);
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
  return policy?.quotaBasis === desired.quotaBasis && policy.revision > desired.revision && policy.configRevision === desired.configRevision &&
    (policy.sourceScope || "all") === desired.sourceScope && [...switches, ...Object.keys(fields)].every(key => (policy[key] ?? 0) === desired[key]);
}

export function InventoryPolicy({token,target,targetSelectRef,onTargetChange,onActivity,onDirty,onConfigure,recovery}) {
  const path = "targets/" + target;
  const status = useInventoryRead(token, path);
  const action = useInventoryAction(token, onActivity);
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
    if ((body.enabled && !body.countEnabled && !body.quotaEnabled) || !Number.isSafeInteger(body.groupId)) {
      setProblem(true); setMessage("请核对补充条件与分组编号。"); return;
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
    }, e => error(e,verifying ? pending : expected,"run"));
  }
  function verifyPending() {
    if (pending?.kind !== "run") { status.reload(); return; }
    setFeedbackArea("run");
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
    }, e => error(e,pending,"run"));
  }
  const visibleReceipt = [receipt, status.data?.lastRun].find(run => run && run.target === target && run.configRevision === connection?.revision && run.policyRevision === saved?.revision);
  const blocked = action.busy || !status.fresh || !connection?.configured || dirty || status.data?.running;
  const noConditions = policy?.enabled && !policy.countEnabled && !policy.quotaEnabled;
  const needsConnection = connection && !connection.configured && (policy?.enabled || policy?.cleanupEnabled);
  function actionButton(kind, Icon, style = "secondary-button") {
    const locked = blocked || (pending && (kind !== "observe" || pending.kind !== "run")) ||
      (bindingChanged && requiresBinding(kind)) || (kind === "cleanup" && !saved?.cleanupEnabled);
    return <button type="button" className={style} disabled={!!locked} onClick={() => run(kind)}><Icon size={15} aria-hidden="true"/>{actionNames[kind]}</button>;
  }
  const verifyButton = <button type="button" className="secondary-button" disabled={action.busy} onClick={verifyPending}><FileText size={15} aria-hidden="true"/>核对本地回执</button>;
  return <div className="inventory-stack inventory-policy-workspace">
    <section className="inventory-panel inventory-policy-card" aria-label={targetName(target) + " 补充策略设置"}>
      <div className="inventory-policy-selects">
        <label className="inventory-field">管理目标<select ref={targetSelectRef} value={target} disabled={action.busy}
          onChange={event => { void onTargetChange(event.target.value); }}>
          <option value="cpa">CPA</option><option value="sub2api">Sub2API</option>
        </select></label>
        <label className="inventory-field">统计数据来源<select value={policy ? policy.sourceScope || "all" : ""}
          disabled={!policy || action.busy || !!pending} onChange={event => edit("sourceScope", event.target.value)}>
          {!policy && <option value="">{status.error ? "读取失败" : "正在读取…"}</option>}
          {Object.entries(sourceScopes).map(([value,label]) => <option key={value} value={value}>{label}</option>)}
        </select></label>
      </div>
      <header className="inventory-connection inventory-policy-connection">
        <Network size={16} aria-hidden="true"/>
        <span>已保存目标<strong>{connection?.baseUrl || (connection ? "未配置" : status.error ? "读取失败" : "正在读取…")}</strong></span>
        <button type="button" className="selection-text-button" onClick={() => onConfigure(target)}>服务配置</button>
        <button type="button" className="icon-button inventory-local-reload" title="读取本地状态" aria-label="读取本地状态" onClick={status.reload} disabled={!status.fresh && !status.error}><RefreshCw size={15} aria-hidden="true"/></button>
      </header>
      <Notice warning>{status.error}</Notice>
      {bindingChanged && <div className="inventory-actions"><Notice warning>连接已变更。确认当前目标并保存策略后，自动补充与清理才能恢复。</Notice>
        {!dirty && <button type="button" className="secondary-button" disabled={action.busy || !!pending || !status.fresh} onClick={() => setDraft({...saved,configRevision:connection.revision})}>使用当前目标连接</button>}</div>}
      {policy && <form onSubmit={save} className="inventory-policy-form">
        <fieldset disabled={action.busy || !!pending} className="inventory-policy-fields">
          <legend className="sr-only">触发规则与运行限制</legend>
          <PolicyToggle name="enabled" title="启用自动补充" hint="任一已启用的条件低于设定值时，按规则补充。" policy={policy} onChange={edit}/>
          <div className="inventory-trigger-rules">
            <div className="inventory-trigger-rule">
              <PolicyToggle name="countEnabled" title="按正常凭证数量补充" policy={policy} onChange={edit}/>
              <NumberField name="targetCount" policy={policy} onChange={edit}/>
            </div>
            <div className="inventory-trigger-rule">
              <PolicyToggle name="quotaEnabled" title="按汇总剩余额度补充" policy={policy} onChange={edit}/>
              <NumberField name="thresholdPercent" policy={policy} onChange={edit}/>
            </div>
          </div>
          <details className="inventory-policy-disclosure">
            <summary><Clock3 size={15} aria-hidden="true"/><span>巡检间隔与运行限制</span><small>{policy.intervalMinutes} 分钟 / 轮</small><ChevronDown size={15} aria-hidden="true"/></summary>
            <div className="inventory-policy-numbers">{["intervalMinutes","cooldownMinutes","roundLimit","totalLimit"].map(name =>
              <NumberField key={name} name={name} policy={policy} onChange={edit}/>)}
              {target === "sub2api" && <NumberField name="groupId" policy={policy} onChange={edit}/>}
            </div>
          </details>
          <details className="inventory-policy-disclosure">
            <summary><ShieldCheck size={15} aria-hidden="true"/><span>授权刷新与远端清理</span><small>刷新{policy.refreshEnabled ? "开" : "关"} · 清理{policy.cleanupEnabled ? "开" : "关"}</small><ChevronDown size={15} aria-hidden="true"/></summary>
            <div className="inventory-permission-options">
              <PolicyToggle name="refreshEnabled" title="允许刷新库存授权" hint="有补充需求时，可刷新本地仍持有的库存授权。" policy={policy} onChange={edit}/>
              <PolicyToggle name="cleanupEnabled" title="启用本目标的远端自动清理" hint="仅清理本功能上传、身份匹配且已确认不可恢复的凭证。" policy={policy} onChange={edit}/>
              <NumberField name="cleanupLimit" policy={policy} onChange={edit}/>
            </div>
          </details>
        </fieldset>
        <Notice warning>{conflict && "已保存策略或目标连接发生变化。草稿已保留，请放弃草稿后读取最新版本。"}</Notice>
        <Notice warning>{needsConnection && "请先在服务配置中保存目标地址和管理密钥。"}</Notice>
        <Notice warning>{noConditions && "请至少启用一个补充条件。"}</Notice>
        {feedbackArea === "policy" && <Notice warning={problem}>{message}</Notice>}
        {pending?.kind === "policy" && <div className="inventory-actions">{verifyButton}
          {status.fresh && !matchesPolicy(saved,pending.body) && <button type="button" className="secondary-button" disabled={action.busy} onClick={() => { setPending(null); setDraft(null); setProblem(false); setMessage("已采用服务端当前保存的策略版本，请核对设置。"); }}>采用当前保存版本 {saved?.revision}</button>}</div>}
        <div className="inventory-policy-footer">
          <span className={dirty ? "is-dirty" : ""}>{dirty ? "有未保存的修改" : saved?.enabled ? "已开启自动补充" : "自动补充已关闭"} · 策略版本 {saved?.revision ?? "—"}</span>
          <div className="inventory-actions">{dirty && !pending && <button type="button" className="secondary-button" disabled={action.busy} onClick={() => { setDraft(null); setMessage(""); }}>放弃草稿</button>}
            <button className="primary-button" disabled={!dirty || !status.fresh || conflict || action.busy || !!pending || noConditions || needsConnection}><Check size={15} aria-hidden="true"/>保存策略</button>
          </div>
        </div>
      </form>}
    </section>
    <section className="inventory-panel inventory-operations-card" aria-label="远端操作">
      {saved && <Observation policy={saved} observation={status.data?.observation} target={target} refreshButton={actionButton("observe",RefreshCw)}/>}
      <div className="inventory-remote-action">
        <div className="inventory-actions">{actionButton("preview",FileText)}{actionButton("execute",Send,"primary-button")}</div>
        <p>按已保存策略逐条派发。启用模型质量探测时可能消耗额度。</p>
      </div>
      <div className="inventory-remote-action">
        <div className="inventory-actions">{actionButton("cleanup-preview",FileText)}{actionButton("cleanup",Trash2,"secondary-button inventory-cleanup-button")}</div>
        <p>{target === "cpa" ? "仅清理匹配上传绑定、当前授权被拒绝，且目标最近 10 分钟内确认无法刷新的凭证。" : "已核实的 Sub2API 版本缺少永久失效证据。可预览清理范围，删除请在目标控制台处理。"}</p>
      </div>
      {!connection?.configured && status.fresh && <Notice>请先保存目标连接，再刷新观察或执行远端操作。</Notice>}
      {dirty && !pending && <Notice>远端操作等待策略草稿保存或放弃。</Notice>}
      <Notice>{(status.data?.running || action.busy && feedbackArea === "run") && "本目标操作正在运行…"}</Notice>
      {feedbackArea === "run" && <Notice warning={problem}>{message}</Notice>}
      {pending?.kind === "run" && <div className="inventory-pending-receipt">
        <span>待核实的操作编号</span><div className="inventory-actions"><code>{pending.id}</code><CopyButton value={pending.id}/>{verifyButton}</div>
      </div>}
      {visibleReceipt && <section className="inventory-latest-run" aria-label="最近操作回执"><RunDetail run={visibleReceipt}/></section>}
      {receipt && !visibleReceipt && <Notice>本次回执属于此前的策略或连接版本，可在运行记录中查看。</Notice>}
      <details className="inventory-policy-disclosure inventory-protocol"><summary><CircleHelp size={15} aria-hidden="true"/><span>目标协议能力与限制</span><ChevronDown size={15} aria-hidden="true"/></summary>
        <p>{target === "sub2api" ? "Sub2API 分页读取 OpenAI 账号与已保存的用量窗口，支持分组。2.24.1 还读取 AI 调度范围及 performance 暂停状态，目标可能填充展示缓存。每个窗口需有独立的剩余百分比、匹配的时长与更新时间。已核实的清理限制适用于 2.24.1 和 0.2.24。" :
          "CPA 读取全部 Codex 授权文件，通过目标当前持有的授权向固定用量端点查询，同时核对管理转发与上游响应。管理列表不支持分组筛选。"}</p>
      </details>
    </section>
  </div>;
}
