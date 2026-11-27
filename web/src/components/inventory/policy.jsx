import React, { useLayoutEffect, useRef, useState } from "react";
import { Check, ChevronDown, CircleHelp, FileText, RefreshCw, Send, Settings2, SlidersHorizontal, Trash2 } from "lucide-react";
import { useInventoryAction, useInventoryRead } from "../../hooks/inventory.js";
import { useConfirmation } from "../ui.jsx";
import { actionNames, inventoryRequest, matchesRun, operationId, reasonText, runFinished, safeFailure, sourceScopes, targetName } from "../../lib/inventory.js";
import { amount, outcome, quotaUnsupported, replenishPreview, stockShortfallText } from "../../lib/inventoryRunPresentation.js";
import { CopyButton, Notice } from "./common.jsx";
import { Observation, QuotaFormula } from "./observation.jsx";
import { fields, PolicyFields } from "./policyFields.jsx";
import "./policy.css";
import "./policySummary.css";

const switches = ["enabled","countEnabled","quotaEnabled","refreshEnabled","cleanupEnabled"];

function policyBody(draft, configRevision) {
  const result = {revision:draft.revision, configRevision, quotaBasis:"sum", sourceScope:draft.sourceScope || "all"};
  for (const key of switches) result[key] = draft[key] === true;
  for (const key of Object.keys(fields)) result[key] = Number(draft[key] ?? 0);
  return result;
}
function matchesPolicy(policy, desired) {
  return policy?.quotaBasis === desired.quotaBasis && policy.revision > desired.revision && policy.configRevision === desired.configRevision &&
    (policy.sourceScope || "all") === desired.sourceScope && [...switches, ...Object.keys(fields)].every(key => (policy[key] ?? 0) === desired[key]);
}

const numberFmt = new Intl.NumberFormat("zh-CN", {maximumFractionDigits: 4});

function runFeedbackArea(action) {
  if (action === "preview") return "preview";
  return action === "delete-account" ? "removal" : "run";
}

function readPendingRun(target) {
  try {
    const run = JSON.parse(sessionStorage.getItem("tosub2.inventory.policy-run." + target));
    if (run?.kind === "run" && run.target === target && typeof run.id === "string" && /^[A-Za-z0-9_-]{8,96}$/.test(run.id) &&
        Object.hasOwn(actionNames, run.action) && Number.isInteger(run.policyRevision) && typeof run.configRevision === "string") return run;
  } catch {}
  return null;
}

function SavedRule({title, value, unit, enabled}) {
  return <div className="policy-rule" data-enabled={enabled}>
    <dt>{title}</dt>
    <dd>{enabled ? "低于" : "未启用 · 已设"} <span className="policy-rule-limit"><strong>{numberFmt.format(value)}</strong> {unit}</span></dd>
  </div>;
}

function PreviewResult({run, children}) {
  const {title, reason} = replenishPreview(run);
  return <div className="policy-preview-result" role="status" aria-label="本次补充预览">
    <strong>{title}</strong>
    {reason && (reason !== "verification_pending" || !run.pending) && <span>{stockShortfallText(run) || reasonText(reason,run.target)}</span>}
    {run.pending > 0 && <span>待核实操作 {amount(run.pending,"条")}</span>}
    {children}
  </div>;
}

function Sub2AccountRemoval({observation, address, disabled, onRemove}) {
  const [id,setId] = useState("");
  const confirm = useConfirmation();
  const selectionCurrent = useRef(false);
  useLayoutEffect(() => {
    selectionCurrent.current = !disabled;
    return () => { selectionCurrent.current = false; };
  }, [disabled]);
  const rows = observation?.complete && observation.reason !== "observation_stale"
    ? (observation.records || []).filter(row => row.inScope === true && /^[1-9]\d*$/.test(row.remoteId)) : [];
  const selected = rows.find(row => row.remoteId === id);
  async function remove() {
    if (!selected || disabled) return;
    const name = selected.account?.name || "未命名账号";
    const accepted = await confirm(`从 ${address} 删除「${name}」(#${id})？此操作会移除该账号在所有号池中的记录。`,
      {title:"删除远端账号", confirmLabel:"确认删除", danger:true});
    if (accepted && selectionCurrent.current) { setId(""); onRemove(id, observation.at); }
  }
  return <div className="policy-operation-row">
    <div><p>可手动删除已观测的账号。管理密钥需要该账号的 accounts.delete 权限。</p>
      <p>{rows.length ? "删除作用于该账号所属的所有号池。" : "请先刷新远端观察，读取当前范围内可选择的账号。"}</p></div>
    <div className="policy-op-buttons policy-delete-controls">
      <select aria-label="要删除的远端账号" value={selected ? id : ""} onChange={event => setId(event.target.value)} disabled={disabled || !rows.length}>
        <option value="">选择账号</option>{rows.map(row => <option key={row.remoteId} value={row.remoteId}>#{row.remoteId} · {row.account?.name || "未命名账号"}</option>)}
      </select>
      <button type="button" className="secondary-button policy-cleanup-btn" disabled={disabled || !selected} onClick={remove}>
        <Trash2 size={15} aria-hidden="true"/>删除所选账号
      </button>
    </div>
  </div>;
}

function PolicyGuide({target}) {
  return <details className="policy-guide">
    <summary><CircleHelp size={15} aria-hidden="true"/>补充如何运行<ChevronDown size={14} aria-hidden="true"/></summary>
    <p>新导入的凭证默认加入自动补充，由兼容的目标共用。每派发一条就重新观察，所有已启用条件达标或派发结果待核实时停止。</p>
    <p>{target === "sub2api"
      ? "数量按号池内可见的 OAuth 记录计算，包括停用记录。额度条件需要独立账号的有效额度窗口。"
      : "数量和额度分别核实。额度未知时仍可按已核实的数量判断，远端列表不完整时暂停修改。"}</p>
    <p>“仅当前项目上传”按本地数据目录的上传绑定统计。实例级查重和远端总量上限覆盖完整可见记录。</p>
    <p>页面每 10 秒读取本地状态。远端观察由主动检查、执行或自动巡检更新。</p>
  </details>;
}

export function InventoryPolicy({token,target,targetSelectRef,onTargetChange,onActivity,onDirty,onConfigure,onViewStock,onViewRun,recovery}) {
  const path = "targets/" + target;
  const status = useInventoryRead(token, path);
  const action = useInventoryAction(token, onActivity);
  const [pending,updatePending] = useState(() => recovery.runs[target] || readPendingRun(target));
  const [editing,setEditing] = useState(pending?.kind === "policy");
  const editorHeading = useRef(null);
  const previewPanel = useRef(null);
  const focusPreview = useRef(false);
  const [draft,setDraft] = useState(null);
  const [message,setMessage] = useState("");
  const [feedbackArea,setFeedbackArea] = useState(pending?.kind === "run" ? runFeedbackArea(pending.action) : "policy");
  const [problem,setProblem] = useState(false);
  function rememberPending(value) {
    recovery.runs[target] = value;
    try {
      const key = "tosub2.inventory.policy-run." + target;
      if (value?.kind === "run") sessionStorage.setItem(key, JSON.stringify(value));
      else sessionStorage.removeItem(key);
    } catch {}
  }
  function setPending(value) {
    rememberPending(value);
    updatePending(value);
  }
  const [feedbackRun,setFeedbackRun] = useState(null);
  const record = feedbackRun?.receipt;
  const saved = status.data?.policy;
  const noQuotaReadings = target === "sub2api" && quotaUnsupported(status.data?.observation);
  const connection = status.data?.connection;
  const conflict = !!(draft && saved && draft.revision !== saved.revision);
  const dirty = Boolean(draft);
  const policy = draft || saved;
  useLayoutEffect(() => { onDirty(dirty); return () => onDirty(false); },[onDirty,dirty]);
  useLayoutEffect(() => {
    if (editing) editorHeading.current?.focus();
  }, [editing]);
  useLayoutEffect(() => {
    if (focusPreview.current && previewPanel.current && !previewPanel.current.hidden) {
      focusPreview.current = false;
      previewPanel.current.focus({preventScroll:true});
      previewPanel.current.scrollIntoView({block:"nearest"});
    }
  }, [feedbackArea,action.busy]);
  function edit(name, value) {
    setDraft(current => ({...(current || saved), [name]:value}));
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
    const body = policyBody(draft, connection?.revision || "");
    if (body.enabled && !body.countEnabled && !body.quotaEnabled) {
      setProblem(true); setMessage("请至少启用一个补充条件。"); return;
    }
    setMessage("");
    void action.perform(() => inventoryRequest(token,path + "/policy",{method:"PUT",body}), () => {
      setPending({kind:"policy",body}); setProblem(false); setMessage("正在读回已保存的策略。"); status.reload();
    }, e => error(e,{kind:"policy",body},"policy"));
  }
  useLayoutEffect(() => {
    if (pending?.kind === "policy" && status.fresh && matchesPolicy(saved,pending.body)) {
      setDraft(null); setPending(null); setMessage("策略已保存并读回确认。"); setProblem(false);
    }
  },[saved,pending,status.fresh]);
  function run(kind, selected) {
    const verifying = kind === "observe" && pending?.kind === "run";
    if (!status.fresh || dirty || pending && !verifying || status.data?.running || !connection?.configured) return;
    const id = operationId();
    const request = {operationId:id, policyRevision:saved.revision, configRevision:connection.revision, ...selected};
    const expected = {kind:"run", id, target, action:kind, policyRevision:saved.revision, configRevision:connection.revision, ...selected};
    const area = runFeedbackArea(verifying ? pending.action : kind);
    if (kind === "preview") {
      focusPreview.current = true;
      setProblem(false);
    }
    setFeedbackArea(area); setMessage(kind === "preview" ? "正在预览补充计划…" : ""); setFeedbackRun(null);
    void action.perform(() => {
      if (!verifying) rememberPending(expected);
      return inventoryRequest(token,path + "/" + kind,{method:"POST",body:request});
    }, value => {
      if (!matchesRun(value,expected)) {
        setPending(verifying ? pending : expected);
        setProblem(true); setMessage("回执与本次操作的编号或版本不符，请读取本地回执。");
        status.reload(); return;
      }
      setFeedbackRun(verifying ? {id:pending.id} : {id,receipt:value});
      if (!runFinished(value)) {
        setPending(verifying ? pending : expected); setProblem(false); setMessage("已提交操作，正在等候对应的最终回执。");
      } else if (verifying) {
        const observed = value.observation?.complete === true && value.code === value.observation.reason;
        const reconciled = observed && pending.action !== "delete-account" && (pending.interrupted || pending.missing) &&
          pending.configRevision === value.configRevision && value.pending === 0;
        if (reconciled) setPending(null);
        setMessage(reconciled ? "已刷新远端观察，当前目标没有待核实的派发。原操作结果仍按原编号核对。"
          : observed ? "已刷新远端观察，请继续按原编号核对回执。" : "观察未完成。" + reasonText(value.code,target));
        setProblem(!reconciled);
      } else {
        setPending(null);
        const deletion = kind === "delete-account";
        setProblem(deletion && value.code !== "delete_confirmed");
        setMessage(deletion ? reasonText(value.code,target) + (value.inspectionCode ? "刷新远端观察失败，可稍后重新读取。" : "") : stockShortfallText(value) || outcome(value).label + "。");
      }
      status.reload();
    }, e => {
      if (!verifying && !e.uncertain) setPending(null);
      error(e,verifying ? pending : expected,area);
    });
  }
  function verifyPending() {
    if (pending?.kind !== "run") { status.reload(); return; }
    const area = runFeedbackArea(pending.action);
    if (area === "preview") focusPreview.current = true;
    setFeedbackArea(area);
    const id = pending.id;
    void action.perform(() => inventoryRequest(token,"runs?" + new URLSearchParams({target,operationId:id,page:1,pageSize:1})), result => {
      const verified = result.items?.find(item => matchesRun(item,pending));
      if (runFinished(verified)) {
        setPending(null); setFeedbackRun({id,receipt:verified});
        setMessage(verified.action === "delete-account" ? reasonText(verified.code,target) : "已核对本次操作回执。");
        setProblem(verified.action === "delete-account" && verified.code !== "delete_confirmed");
      } else if (verified) {
        const interrupted = verified.code === "interrupted_check_receipts";
        setPending({...pending,missing:false,interrupted}); setProblem(interrupted);
        setMessage(interrupted ? "运行中断，请刷新远端观察以核实未决操作。" : "操作已受理，等待最终回执。");
      } else {
        setPending({...pending,missing:true}); setProblem(true);
        setMessage("尚未找到原操作编号。可再次读取回执，或刷新远端观察核实本目标有无未决操作。");
      }
      status.reload();
    }, e => error(e,pending,area));
  }
  const feedbackRunId = pending?.kind === "run" ? pending.id : feedbackRun?.id;
  const recordLink = feedbackRunId && <button type="button" className="selection-text-button policy-record-link" disabled={action.busy}
    onClick={() => onViewRun(feedbackRunId)}>查看本次记录</button>;
  const finishedPreview = record?.action === "preview" && !pending && runFinished(record);
  const currentPreview = finishedPreview && record.policyRevision === saved?.revision && record.configRevision === connection?.revision;
  const blocked = action.busy || !status.fresh || !connection?.configured || dirty || status.data?.running;
  const noConditions = policy?.enabled && !policy.countEnabled && !policy.quotaEnabled;
  const needsConnection = connection && !connection.configured && (policy?.enabled || policy?.cleanupEnabled);
  const verifyButton = <button type="button" className="secondary-button" disabled={action.busy} onClick={verifyPending}><FileText size={15} aria-hidden="true"/>核对本地回执</button>;
  const pendingReceipt = pending?.kind === "run" && <div className="policy-pending-id"><span>待核实操作编号</span><code>{pending.id}</code>
    <div className="inventory-actions"><CopyButton value={pending.id}/>{verifyButton}
      {(pending.missing || pending.interrupted) && <button type="button" className="selection-text-button" disabled={action.busy} onClick={() => {
        setPending(null); setFeedbackRun({id:pending.id}); setProblem(false); setFeedbackArea(runFeedbackArea(pending.action));
        setMessage("已结束核对。需要时可在运行记录中查询原编号 " + pending.id + "。");
      }}>结束核对</button>}
    </div></div>;
  const stockLink = ["inventory_empty", "inventory_limited"].includes(record?.code) &&
    <button type="button" className="selection-text-button" onClick={onViewStock}>查看库存</button>;
  const groups = connection?.sub2apiUpload?.groupIds || [];
  const unconfigured = status.error ? "读取失败" : !status.data ? "正在读取…" : "未配置";

  function actionButton(kind, Icon, style = "secondary-button") {
    const locked = blocked || (pending && (kind !== "observe" || pending.kind !== "run")) ||
      (kind === "cleanup" && !saved?.cleanupEnabled);
    const hint = kind === "execute" ? "按已保存策略补充。启用上传质量探测时可能消耗额度。" : undefined;
    return <button type="button" className={style} title={hint} aria-controls={kind === "preview" ? "policy-preview-feedback" : undefined} disabled={!!locked} onClick={() => run(kind)}>
      <Icon size={15} aria-hidden="true"/>{actionNames[kind]}
    </button>;
  }

  const observing = status.data?.running || (action.busy && feedbackArea !== "policy");
  const automationState = !status.fresh ? "状态待更新" : !connection?.configured ? "等待配置连接"
    : observing ? "本目标操作运行中" : saved?.enabled ? "自动补充已开启" : "自动补充已关闭";
  const automationTone = !status.fresh || !connection?.configured ? "attention" : saved?.enabled ? "enabled" : "off";
  const operationBlock = !status.fresh ? "正在更新本地状态，读取完成后可操作。" : !connection?.configured
    ? connection?.issue ? reasonText(connection.issue) : "先在服务配置中保存目标地址与管理密钥。"
    : dirty ? "有未保存的修改。保存或放弃草稿后，即可执行远端操作。"
    : pending ? "有待核实的操作，请先核对原始回执。" : observing ? "本目标已有操作运行中，请等待回执。" : "";

  return (
    <div className="policy-command inventory-policy-card">
      <div className="policy-sheet">
        <header className="policy-target-bar" aria-label="目标连接">
          <div className="policy-target-line">
            <h2>补充策略</h2>
            <label className="policy-target-picker"><span className="sr-only">管理目标</span>
              <select ref={targetSelectRef} value={target} disabled={action.busy} aria-label="管理目标"
                onChange={event => { if (event.target.value !== target) void onTargetChange(event.target.value); }}>
                <option value="cpa">CPA</option><option value="sub2api">Sub2API</option>
              </select>
            </label>
          </div>
          <div className="policy-connection inventory-connection">
            <span className="policy-connection-status" data-configured={!!connection?.configured}>{connection?.configured ? "连接已配置" : unconfigured}</span>
            {connection?.baseUrl && <bdi className="policy-target-url" dir="ltr">{connection.baseUrl}</bdi>}
            <span className="policy-target-scope">{target === "cpa" ? "实例内 Codex OAuth" :
              <span aria-label="服务配置号池">{!connection?.configured ? "待配置号池" : groups.length ? "号池 " + groups.map(id => "#" + id).join("、") : "未分组 OAuth"}</span>}</span>
          </div>
          <div className="policy-target-actions">
            <button type="button" className="secondary-button" aria-label="服务配置" title="服务配置" disabled={action.busy} onClick={() => onConfigure(target)}><Settings2 size={14} aria-hidden="true"/><span>服务配置</span></button>
            <button type="button" className="icon-button" title="读取本地状态" aria-label="读取本地状态" onClick={status.reload} disabled={!status.fresh && !status.error}><RefreshCw size={15} aria-hidden="true"/></button>
          </div>
        </header>
        <Notice warning>{status.error}</Notice>
        {!saved && !status.error && <p className="policy-loading" role="status">正在读取目标策略与本地观察…</p>}
        {saved && <section className="policy-saved-section" aria-label="已保存的补充策略">
          <div className="policy-saved-heading">
            <div className="policy-saved-title">
              <h3>策略设置</h3>
              <span className="policy-automation-state" data-tone={automationTone}>{automationState}</span>
            </div>
            <div className="policy-edit-actions">
              {dirty && <span className="policy-draft-badge" role="status">有未保存的修改</span>}
              {actionButton("preview", FileText)}
              <button type="button" className="secondary-button" aria-expanded={editing} aria-controls="policy-editor-section" onClick={() => setEditing(v => !v)}>
                <SlidersHorizontal size={14} aria-hidden="true"/>{editing ? "收起编辑" : "编辑策略"}
              </button>
            </div>
          </div>
          <section id="policy-preview-feedback" className="policy-preview-panel" aria-label="补充计划预览" ref={previewPanel} tabIndex={-1}
            hidden={!(feedbackArea === "preview" && message || pending?.action === "preview")}>
            <h4>补充计划预览</h4>
            {feedbackArea === "preview" && (currentPreview
              ? <PreviewResult run={record}>{stockLink}{recordLink}</PreviewResult>
              : message && <Notice warning={problem}>{finishedPreview ? "策略或连接已更新，请重新预览。" : message}{recordLink}</Notice>)}
            {pending?.action === "preview" && pendingReceipt}
          </section>
          <div className="policy-saved-grid">
            <section className="policy-saved-group">
              <h4>补充触发条件</h4>
              <dl className="policy-rule-list">
                <SavedRule title={target === "sub2api" ? "可见 OAuth 记录数" : "正常凭证数量"} value={saved.targetCount} unit="条" enabled={saved.countEnabled}/>
                <SavedRule title="合计剩余额度" value={saved.thresholdPercent} unit="%" enabled={saved.quotaEnabled}/>
              </dl>
              {saved.quotaEnabled && noQuotaReadings
                ? <p className="policy-condition-note">{saved.countEnabled ? "当前账号接口仅支持按数量触发。" : "当前账号接口未提供额度，单凭这项条件无法触发补充。"}</p>
                : saved.countEnabled && saved.quotaEnabled && <p className="policy-condition-note">满足其中一项即触发补充。</p>}
              {!saved.countEnabled && !saved.quotaEnabled && <p className="policy-condition-note">当前未启用补充条件。</p>}
            </section>
            <section className="policy-saved-group">
              <h4>巡检与上限</h4>
              <dl className="policy-saved-details">
                <div><dt>巡检间隔</dt><dd>{saved.intervalMinutes} 分钟</dd></div>
                <div><dt>两轮补充间隔</dt><dd>{saved.cooldownMinutes === 0 ? "无冷却" : saved.cooldownMinutes + " 分钟"}</dd></div>
                <div><dt>单轮补充上限</dt><dd>{saved.roundLimit} 条</dd></div>
                <div><dt>远端记录总量上限</dt><dd>{numberFmt.format(saved.totalLimit)} 条</dd></div>
              </dl>
            </section>
            <section className="policy-saved-group">
              <h4>统计与维护</h4>
              <dl className="policy-saved-details">
                <div><dt>统计来源</dt><dd>{sourceScopes[saved.sourceScope || "all"]}</dd></div>
                <div><dt>库存授权刷新</dt><dd>{saved.refreshEnabled ? "允许" : "关闭"}</dd></div>
                <div><dt>自动清理</dt><dd>{saved.cleanupEnabled ? "已开启" : "关闭"}</dd></div>
                <div><dt>策略版本</dt><dd>{saved.revision}</dd></div>
              </dl>
            </section>
          </div>
          {feedbackArea === "policy" && !editing && <Notice warning={problem}>{message}</Notice>}
        </section>}
      </div>
      {saved && <>
        <section id="policy-editor-section" className="policy-editor-section" hidden={!editing} aria-label="补充规则">
          <div className="policy-section-heading"><h2 ref={editorHeading} tabIndex={-1}>编辑补充规则</h2><span>{targetName(target)} · 基于版本 {policy.revision}</span></div>
          <form onSubmit={save} className="policy-editor-form">
            <PolicyFields target={target} policy={policy} noQuotaReadings={noQuotaReadings} disabled={action.busy || !!pending} onChange={edit}/>
            <Notice warning>{conflict && "已保存策略发生变化。草稿已保留，请放弃草稿后读取最新版本。"}</Notice>
            <Notice warning>{needsConnection && "请先在服务配置中保存目标地址和管理密钥。"}</Notice>
            <Notice warning>{noConditions && "请至少启用一个补充条件。"}</Notice>
            {feedbackArea === "policy" && <Notice warning={problem}>{message}</Notice>}
            {pending?.kind === "policy" && <div className="inventory-actions">{verifyButton}
              {status.fresh && !matchesPolicy(saved,pending.body) && <button type="button" className="secondary-button" disabled={action.busy}
                onClick={() => { setPending(null); setDraft(null); setProblem(false); setMessage("已采用服务端当前保存的策略版本，请核对设置。"); }}>采用当前保存版本 {saved?.revision}</button>}
            </div>}
            <div className="policy-editor-footer"><span className={dirty ? "is-dirty" : ""}>{dirty ? "有未保存的修改" : "与已保存策略一致"}</span>
              <div className="inventory-actions">{dirty && !pending && <button type="button" className="secondary-button" disabled={action.busy} onClick={() => { setDraft(null); setMessage(""); }}>放弃草稿</button>}
                <button className="primary-button" disabled={!dirty || !status.fresh || conflict || action.busy || !!pending || noConditions || needsConnection}><Check size={15} aria-hidden="true"/>保存策略</button>
              </div>
            </div>
          </form>
        </section>

        <div className="policy-workspace">
          <Observation policy={saved} observation={status.data?.observation} target={target} configured={Boolean(connection?.configured)}
            refreshButton={actionButton("observe", RefreshCw)}/>
          <section className="policy-operations" aria-label="手动操作">
            <div className="policy-operation-row">
              <div><h2>手动补充</h2><p>按已保存的阈值、冷却和上限执行。启用质量探测时可能消耗额度。</p></div>
              <div className="policy-op-buttons">{actionButton("execute", Send, "primary-button")}</div>
            </div>
            <Notice>{operationBlock}</Notice>
            {feedbackArea === "run" && message && <Notice warning={problem}>{message}{stockLink}{recordLink}</Notice>}
            {pending?.action !== "delete-account" && pending?.action !== "preview" && pendingReceipt}
          </section>
          <details className="policy-cleanup-section" aria-label="远端清理" open={feedbackArea === "removal" || (target === "cpa" && saved.cleanupEnabled)}>
            <summary><span>远端清理</span><small>{target === "sub2api" ? "按账号删除" : saved.cleanupEnabled ? "已开启" : "已关闭"}</small><ChevronDown size={15} aria-hidden="true"/></summary>
            {target === "sub2api" ? <Sub2AccountRemoval key={[connection?.revision,saved.revision,status.data?.observation?.at].join("/")}
              observation={status.data?.observation} address={connection?.baseUrl} disabled={blocked || !!pending}
              onRemove={(remoteId,observedAt) => run("delete-account",{remoteId,observedAt})}/> : <div className="policy-operation-row">
              <div><p>仅处理当前项目上传、绑定一致，且授权已被拒绝并在最近 10 分钟内确认无法刷新的记录。</p>
                <p>清理单独启停，与补充共用巡检间隔，每轮最多 {saved.cleanupLimit} 条。</p></div>
              <div className="policy-op-buttons">{actionButton("cleanup-preview", FileText)}{actionButton("cleanup", Trash2, "secondary-button policy-cleanup-btn")}</div>
            </div>}
            {feedbackArea === "removal" && message && <Notice warning={problem}>{message}{recordLink}</Notice>}
            {pending?.action === "delete-account" && pendingReceipt}
          </details>
          <div className="policy-help"><QuotaFormula/><PolicyGuide target={target}/></div>
        </div>
      </>}
    </div>
  );
}
