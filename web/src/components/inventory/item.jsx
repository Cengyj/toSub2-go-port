import React, { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { ChevronDown, CircleAlert, Download, FileText, History, RefreshCw, RotateCcw, Trash2, X } from "lucide-react";
import { DialogFrame, useConfirmation } from "../ui.jsx";
import { AccountExpiration, AccountExpirationEditor } from "../account-expiration.jsx";
import { PlanBadge } from "../PlanBadge.jsx";
import { DownloadFormatDialog } from "../upload-target.jsx";
import { useInventoryAction, useInventoryRead } from "../../hooks/inventory.js";
import { useAccountSubscription } from "../../hooks/accountSubscription.js";
import { apiFetch, credentialFilename, saveDownloadBlob } from "../../lib/console.js";
import { credentialResponseIsCurrent, inventorySubject } from "../../lib/accountSubject.js";
import { expirationInputValue } from "../../lib/accountExpiration.js";
import { describeSubscriptionObservation, subscriptionDisplayPlan } from "../../lib/accountSubscription.js";
import { codeText, inventoryItemState, inventoryRemovalBlocked, inventoryRequest, inventoryStates, reasonText, remoteState, targetName, timeText } from "../../lib/inventory.js";
import { CopyButton, Notice } from "./common.jsx";
import "./item.css";

const stateTone = {
  available:"good", verified:"good", deleted:"neutral", pending:"pending",
  claimed:"working", refreshing:"working", dispatching:"working", deleting:"working",
  save_pending:"warning", refresh_save_pending:"warning", refresh_unknown:"warning",
  upload_unknown:"warning", accepted:"warning", quota_pending:"warning", delete_unknown:"warning",
  needs_update:"warning", quarantined:"danger",
};
export function InventoryStateBadge({state, item, children}) {
  return <span className={"stock-status tone-" + (item?.removalRequestedAt ? "warning" : stateTone[state] || "neutral")}>{children ?? (item ? inventoryItemState(item) : inventoryStates[state] || "状态未知")}</span>;
}

// Intl captures the local zone when constructed. Share a pair for the
// currently displayed zone and replace it when a poll reports a change.
let formats;
function dateFormats(timeZone) {
  if (!formats || formats.timeZone !== timeZone) {
    formats = {
      timeZone,
      absolute:new Intl.DateTimeFormat("zh-CN", {dateStyle:"medium", timeStyle:"long", timeZone}),
      detail:new Intl.DateTimeFormat("zh-CN", {dateStyle:"short", timeStyle:"medium", hour12:false, timeZone}),
    };
  }
  return formats;
}

export function InventoryTime({value, source, full = false, timeZone}) {
  const today = value && !full ? new Date().toDateString() : "";
  const local = value && !timeZone ? new Date(value).toString() : "";
  const label = useMemo(() => {
    if (!value || String(value).startsWith("0001-")) return null;
    const date = new Date(value);
    if (Number.isNaN(date.getTime())) return null;
    const {absolute, detail} = dateFormats(timeZone);
    return <time dateTime={value} title={absolute.format(date)}>{full ? detail.format(date) : timeText(value)}</time>;
  }, [value, full, today, local, timeZone]);
  if (!label) return <span className="stock-no-record">—</span>;
  return <>{label}
    {source === "confirmation" && <small className="stock-time-source">核实时间</small>}</>;
}

export function InspectionState({inspection}) {
  if (!inspection) return <span className="stock-no-record">无巡检记录</span>;
  const {label, tone} = remoteState(inspection.state, inspection.reason);
  return <span className={"stock-inspection-state tone-" + (tone || "neutral")} title={inspection.reason ? reasonText(inspection.reason) : undefined}>
    {label}
  </span>;
}

function Facts({rows}) {
  return <dl className="stock-facts">{rows.map(([label, value]) =>
    <div key={label}><dt>{label}</dt><dd>{value === "" || value == null ? "—" : value}</dd></div>
  )}</dl>;
}

function Metadata({label, rows}) {
  return <details className="stock-identifiers">
    <summary><FileText size={16} aria-hidden="true"/>{label}<ChevronDown size={15} aria-hidden="true"/></summary>
    <Facts rows={rows}/>
  </details>;
}

function RemoteDetails({item,timeZone}) {
  const inspection = item.autoInspection;
  const identifiers = [
    ["目标实例", item.instance], ["远端关联", item.remoteId], ["操作编号", item.operationId],
    ...(item.configVersion ? [["派发配置版本", item.configVersion], ["派发策略版本", item.policyVersion ?? 0]] : []),
    ...(item.cleanupOperationId ? [["清理操作编号", item.cleanupOperationId], ["清理配置版本", item.cleanupConfigVersion ?? "未记录"], ["清理策略版本", item.cleanupPolicyVersion ?? "未记录"]] : []),
  ].filter(([, value]) => value != null && value !== "");
  const facts = [
    ...(item.target ? [["使用目标", targetName(item.target)]] : []),
    ...(item.uploadedAt ? [["上传时间", <InventoryTime timeZone={timeZone} value={item.uploadedAt} source={item.uploadTimeSource} full/>]] : []),
    ...(inspection ? [["自动巡检状态", <InspectionState inspection={inspection}/>]] : []),
    ...(inspection?.lastProblemAt ? [["最近发现问题时间", <InventoryTime timeZone={timeZone} value={inspection.lastProblemAt} full/>]] : []),
    ...(inspection?.observedAt ? [["巡检时间", <InventoryTime timeZone={timeZone} value={inspection.observedAt} full/>]] : []),
    ...(inspection?.reason ? [["状态原因", reasonText(inspection.reason)]] : []),
  ];
  if (!facts.length && !identifiers.length) return null;
  return <section className="stock-detail-section">
    <h3>派发与远端关联</h3>
    {facts.length > 0 && <Facts rows={facts}/>}
    {identifiers.length > 0 && <Metadata label="远端编号与配置版本" rows={identifiers}/>}
  </section>;
}

// The current snapshot remains visible while a refresh is in flight.
// Preserve the complete searchable journal until its data or zone changes.
const OperationHistory = React.memo(function OperationHistory({history = [],timeZone}) {
  if (!history.length) return <p className="stock-history-empty"><History size={15} aria-hidden="true"/>操作历史<span>暂无记录</span></p>;
  return <details className="stock-history-disclosure">
    <summary><History size={15} aria-hidden="true"/>操作历史<span className="stock-history-count">{history.length} 条</span><ChevronDown size={15} aria-hidden="true"/></summary>
    <ol className="stock-history" aria-label="最近操作在前">{[...history].reverse().map((event, index) => {
      const label = inventoryStates[event.state] || (event.state === "upload_failed" ? "上传失败" : "状态待核实");
      const title = <><strong>{label}</strong><InventoryTime timeZone={timeZone} value={event.at} full/></>;
      return <li key={history.length - index}>
        {event.target || event.code || event.operationId || event.cleanupOperationId ? <details className="stock-event-detail">
          <summary className="stock-history-line">{title}<ChevronDown size={13} aria-hidden="true"/></summary>
          <div className="stock-event-info">
            {event.target && <p>目标 <bdi>{targetName(event.target)}</bdi></p>}
            {event.code && <p>{reasonText(event.code, event.target)}</p>}
            {event.operationId && <p>操作 <code>{event.operationId}</code> <CopyButton value={event.operationId}/></p>}
            {event.cleanupOperationId && <p>清理 <code>{event.cleanupOperationId}</code> <CopyButton value={event.cleanupOperationId}/></p>}
            {codeText(event.code) && <p>结果码 <code>{event.code}</code></p>}
          </div>
        </details> : <div className="stock-history-line">{title}</div>}
      </li>;
    })}</ol>
  </details>;
});

function confirmsLocalVersion(item, revision) {
  return Number.isSafeInteger(item.revision) && item.revision >= revision &&
    typeof item.state === "string" && Object.hasOwn(inventoryStates,item.state);
}

export function ItemDialog({token, id, onClose, onActivity, onRecovered, onRemove, pendingRevision, onVerification, pendingReason = ""}) {
  const confirm = useConfirmation();
  const scope = useMemo(() => ({token, id, closed:false}), [token, id]);
  const currentScope = useRef(scope);
  currentScope.current = scope;
  const owner = useRef(scope);
  const inScope = () => currentScope.current === scope && owner.current === scope && !scope.closed;
  const activity = useRef({local:false, checking:false, expiration:false, subscription:false, callback:onActivity});
  activity.current.callback = onActivity;
  const [metadataBusy, setMetadataBusy] = useState(false);
  const reportActivity = useCallback((kind, value) => {
    if (currentScope.current !== scope || scope.closed) return;
    activity.current[kind] = value;
    if (kind === "expiration" || kind === "subscription") setMetadataBusy(activity.current.expiration || activity.current.subscription);
    activity.current.callback?.(activity.current.local || activity.current.checking || activity.current.expiration || activity.current.subscription);
  }, [scope]);
  const localActivity = useCallback(value => reportActivity("local", value), [reportActivity]);
  const isBusy = () => activity.current.local || activity.current.checking || activity.current.expiration || activity.current.subscription;
  useEffect(() => {
    currentScope.current = scope;
    scope.closed = false;
    return () => {
      if (currentScope.current !== scope) return;
      scope.closed = true;
      currentScope.current = null;
      activity.current.callback?.(false);
    };
  }, [scope]);
  const path = "items/" + encodeURIComponent(id);
  const details = useInventoryRead(token, path);
  const {timeZone} = details;
  const action = useInventoryAction(scope, localActivity);
  const [checking, setChecking] = useState(false);
  const [waitingForRecovery, setWaitingForRecovery] = useState(false);
  const [checkedRevision,setCheckedRevision] = useState(null);
  const verification = pendingRevision != null;
  const busy = action.busy || checking || metadataBusy;
  const [message, setMessage] = useState("");
  const [failed, setFailed] = useState(false);
  const [choosingFormat, setChoosingFormat] = useState(false);
  const mismatch = details.data && details.data.id !== id;
  const invalidVersion = verification && details.data && !confirmsLocalVersion(details.data, pendingRevision);
  const older = invalidVersion && Number.isSafeInteger(details.data.revision) && details.data.revision < pendingRevision;
  const item = mismatch || invalidVersion ? null : details.data;
  const subject = useMemo(() => item ? inventorySubject(item) : null, [item]);
  const [editItem, setEditItem] = useState(null);
  const [editorRevision, setEditorRevision] = useState(0);
  const [editorDraft, setEditorDraft] = useState(undefined);
  const [expirationDirty, setExpirationDirty] = useState(false);
  const [expirationUncertain, setExpirationUncertain] = useState(false);
  const expirationDraft = useRef(undefined);
  const dirty = useRef(false);
  const uncertainty = useRef(false);
  const reloadEditor = useRef(false);
  const view = useRef(null);
  view.current = {item, subject, editItem, editorRevision, details, verification, pendingReason};
  const expirationActivity = useCallback(value => {
    if (view.current.editorRevision !== editorRevision) return;
    reportActivity("expiration", value);
  }, [reportActivity, editorRevision]);
  const editSubject = useMemo(() => editItem ? inventorySubject(editItem) : null, [editItem]);
  const metadataChanged = editItem && item && (editItem.id !== item.id || editItem.revision !== item.revision || editItem.generation !== item.generation);
  const updateDirty = useCallback(value => {
    if (currentScope.current !== scope || scope.closed || view.current.editorRevision !== editorRevision) return;
    dirty.current = value; setExpirationDirty(value);
  }, [scope, editorRevision]);
  const updateDraft = useCallback(value => {
    if (currentScope.current !== scope || scope.closed || view.current.editorRevision !== editorRevision) return;
    expirationDraft.current = value;
  }, [scope, editorRevision]);
  const updateUncertain = useCallback(value => {
    if (currentScope.current !== scope || scope.closed || view.current.editorRevision !== editorRevision) return;
    uncertainty.current = value; setExpirationUncertain(value);
  }, [scope, editorRevision]);
  useLayoutEffect(() => {
    if (owner.current === scope) return;
    owner.current = scope;
    action.stopWaiting();
    activity.current.local = activity.current.checking = activity.current.expiration = activity.current.subscription = false;
    activity.current.callback?.(false);
    setMetadataBusy(false); setChecking(false); setWaitingForRecovery(false); setCheckedRevision(null);
    dirty.current = uncertainty.current = reloadEditor.current = false;
    expirationDraft.current = undefined;
    setEditorDraft(undefined);
    setExpirationDirty(false); setExpirationUncertain(false); setEditItem(null);
    setEditorRevision(value => value + 1); setMessage(""); setFailed(false); setChoosingFormat(false);
  }, [scope]);
  useLayoutEffect(() => {
    if (!item || !details.fresh || isBusy()) return;
    if (reloadEditor.current) {
      reloadEditor.current = false;
      // A read refreshes the real CAS baseline, but cannot confirm an unknown
      // write. Preserve the latest intent, including an explicit empty value.
      const restoredDraft = uncertainty.current ? expirationDraft.current : undefined;
      dirty.current = typeof restoredDraft === "string" && restoredDraft !== expirationInputValue(item.manualExpiresAt);
      setExpirationDirty(dirty.current);
      setEditorDraft(restoredDraft);
      setEditItem(item);
      setEditorRevision(value => value + 1);
    } else if (!dirty.current && !uncertainty.current) setEditItem(item);
  }, [item, details.fresh, busy]);
  const subscriptions = useAccountSubscription({token, enabled:true, subjects:subject ? [subject] : [],
    isCurrent:() => inScope() && view.current.details.fresh && !activity.current.local && !activity.current.checking && !activity.current.expiration,
    onUpdated:record => {
      if (!inScope()) return;
      view.current.details.confirmWrite(record);
      if (!dirty.current) setEditItem(record);
      onRecovered?.();
    },
    onVerify:() => { if (inScope()) view.current.details.reload(); },
  });
  const subscriptionState = subscriptions.states[subject?.id] || {};
  const subscriptionObservation = describeSubscriptionObservation(subject);
  async function refreshSubscription() {
    const current = view.current;
    if (!inScope() || isBusy() || dirty.current || uncertainty.current || current.verification || current.pendingReason || !current.details.fresh || current.subject?.canRefreshSubscription !== true) return;
    reportActivity("subscription", true);
    try { await subscriptions.refresh(current.subject); }
    finally { reportActivity("subscription", false); }
  }
  async function saveExpiration({expiresAt, timeZone, signal}) {
    const current = view.current;
    const submitted = editSubject;
    if (!inScope() || current.editorRevision !== editorRevision || !current.details.fresh || current.verification || current.pendingReason || activity.current.local || activity.current.checking || activity.current.subscription ||
        !submitted || current.subject?.canEditExpiration !== true || current.item.revision !== submitted.revision || current.item.generation !== submitted.generation) {
      const error = new Error("凭证版本或编辑条件已变化，请重新读取到期时间后再保存。");
      error.status = 409;
      throw error;
    }
    expirationDraft.current = expiresAt;
    try {
      const response = await apiFetch(token, "/api/inventory/" + path + "/expiration", {method:"POST", signal,
        body:JSON.stringify({revision:submitted.revision, generation:submitted.generation, expiresAt, timeZone})});
      if (!inScope()) throw new DOMException("已离开凭证详情", "AbortError");
      const manualExpiry = response?.item?.manualExpiresAt;
      const savedValue = typeof manualExpiry === "string" && (expiresAt ? manualExpiry && expirationInputValue(manualExpiry) === expiresAt.slice(0,16) : manualExpiry === "");
      if (!savedValue || !confirmsLocalVersion(response?.item, submitted.revision + 1) || !credentialResponseIsCurrent(response?.item, submitted, view.current.subject)) {
        throw new Error("保存结果的凭证身份、代际或版本未能确认，请重新读取到期时间核实。");
      }
      view.current.details.confirmWrite(response.item);
      setEditItem(response.item);
      onRecovered?.();
      return inventorySubject(response.item);
    } catch (error) {
      if (inScope()) view.current.details.reload();
      throw error;
    }
  }
  async function discardExpiration() {
    return !dirty.current || await confirm("到期时间的修改尚未保存，确认放弃本次修改吗？", {title:"放弃未保存的到期时间？", confirmLabel:"放弃更改"});
  }
  async function refreshLocal() {
    if (!inScope() || isBusy() || view.current.details.loading || (!uncertainty.current && !await discardExpiration()) || !inScope() || isBusy()) return;
    reloadEditor.current = true;
    view.current.details.reload();
  }
  async function close() {
    if (!inScope() || isBusy() || !await discardExpiration() || !inScope() || isBusy()) return;
    scope.closed = true;
    onClose();
  }
  async function removeLocal() {
    if (!inScope() || isBusy() || !await discardExpiration() || !inScope() || isBusy()) return;
    onRemove?.(view.current.item);
  }
  const downloadable = item?.actions?.download;
  const currentDownloadLabel = item?.actions?.currentUnconfirmed ? "下载最近保存的授权" : "下载本地当前授权";
  const cpaAvailable = !item?.compatible?.length || item.compatible.includes("cpa");
  function download(version, format) {
    if (!inScope() || !downloadable || isBusy()) return;
    const query = new URLSearchParams({version});
    if (format) query.set("format", format);
    setChoosingFormat(false);
    setMessage(""); setFailed(false);
    void action.perform(signal => inventoryRequest(token, path + "/download?" + query, {download:true,signal}), ({blob, filename}) => {
      saveDownloadBlob(blob, filename || credentialFilename(item.email));
      setMessage("已交给浏览器下载，请将授权文件保存在受保护的位置。");
    }, error => { setFailed(true); setMessage(error.message); });
  }
  const removalBlock = inventoryRemovalBlocked(item);
  const recoverable = item?.actions?.recover;
  function recover() {
    if (!inScope() || isBusy() || dirty.current || !recoverable || !details.fresh || verification || !confirmsLocalVersion(item,1)) return;
    setMessage(""); setFailed(false);
    void action.perform(() => {
      // A reload can interrupt the browser before either callback runs.
      setWaitingForRecovery(true);
      onVerification(id,item.revision);
      return inventoryRequest(token,path+"/recover",{method:"POST",body:{revision:item.revision}});
    }, value => {
      setWaitingForRecovery(false);
      const confirmed = value?.id === id && confirmsLocalVersion(value,item.revision);
      setFailed(!confirmed);
      setMessage(confirmed ? "本地恢复回执显示「" + inventoryItemState(value) + "」。" : "本地恢复回执待核实。");
      if (confirmed) onVerification(id,null);
      details.reload(); onRecovered();
    }, problem => {
      setFailed(true);
      setWaitingForRecovery(false);
      if (!problem.uncertain) onVerification(id,null);
      setMessage(problem.message);
      details.reload();
    });
  }
  function stopWaiting() {
    if (!action.stopWaiting()) return;
    setWaitingForRecovery(false);
    setFailed(waitingForRecovery);
    setMessage(waitingForRecovery ? "已结束等待。服务可能仍在处理，请核对本地恢复结果。" : "已停止读取下载文件。");
  }
  // Use the very same GET for the badge, action permissions and confirmation.
  // A failed, stale or mismatched read leaves the original recovery pending.
  function confirmReadback() {
    if (!inScope() || !verification || details.loading || isBusy()) return;
    setCheckedRevision(null);
    setMessage("");
    setChecking(true);
    reportActivity("checking", true);
    details.reload();
  }
  useLayoutEffect(() => {
    if (!checking) return;
    reportActivity("checking", true);
    return () => reportActivity("checking", false);
  }, [checking,reportActivity]);
  useLayoutEffect(() => {
    if (!verification || details.loading || action.busy) return;
    if (checking) setChecking(false);
    if (!details.fresh || !item) {
      setCheckedRevision(null);
      return;
    }
    // A newer revision can itself still require recovery. Polling before
    // an explicit read must not change the decision for that same response.
    if (!checking || item.actions?.recover) {
      if (item.revision > pendingRevision) onVerification(id,item.revision);
      if (checking) setCheckedRevision(item.revision);
      return;
    }
    onVerification(id,null);
    setFailed(false);
    setMessage("已核对本地状态 · " + inventoryItemState(item));
    onRecovered();
  }, [checking,verification,pendingRevision,action.busy,details.loading,details.fresh,item,id,onVerification,onRecovered]);
  const verifyButton = verification && <button type="button" className="secondary-button"
    disabled={busy || details.loading} onClick={confirmReadback}>核对本地恢复结果</button>;
  const checkedRecovery = verification && details.fresh && recoverable && checkedRevision === item.revision;
  const account = item && (item.email || item.userId || item.id);
  const localRemove = item && onRemove && !item.removedAt;
  const blockedReason = localRemove && (pendingReason || (removalBlock && reasonText(removalBlock)));
  const acceptedSummary = item?.state === "accepted" && item.code === "remote_accepted" && !item.removedAt && !item.removalRequestedAt;
  const needsAttention = !acceptedSummary && item && ["danger", "warning"].includes(stateTone[item.state]) && !item.removedAt;
  const canEditExpiration = subject?.canEditExpiration === true;
  const subscriptionBlocked = busy || !details.fresh || verification || !!pendingReason || expirationDirty || expirationUncertain || subject?.canRefreshSubscription !== true;
  const subscriptionHint = expirationDirty ? "请先保存或放弃到期时间修改" : expirationUncertain ? "请先核对上次到期时间的保存结果" :
    busy ? "请等待当前操作完成" : !details.fresh ? "请先读取最新凭证状态" : pendingReason || subject?.subscriptionRefreshUnavailableReason || "使用已保存授权查询当前套餐，不会重新登录";
  return <DialogFrame busy={busy} onClose={close}>
    <section className="batch-dialog inventory-dialog stock-detail" role="dialog" aria-modal="true" inert={choosingFormat && downloadable || undefined} aria-labelledby="inventory-item-title" aria-describedby={account ? "stock-account-name" : undefined}>
      <header className="dialog-header stock-detail-header">
        <div className="stock-detail-heading">
          <h2 id="inventory-item-title">凭证详情</h2>
          {account && <p id="stock-account-name" title={account}><bdi>{account}</bdi></p>}
        </div>
        <div className="stock-detail-tools">
          <button type="button" className="icon-button" aria-label="读取本地状态" title="读取本地状态" disabled={busy}
            aria-disabled={details.loading || undefined} onClick={details.loading ? undefined : refreshLocal}>
            <RefreshCw size={16} className={details.loading ? "spin" : ""} aria-hidden="true"/><span className="sr-only">读取本地状态</span>
          </button>
          <button type="button" className="icon-button" aria-label="关闭凭证详情" title="关闭" disabled={busy} onClick={close}><X size={17} aria-hidden="true"/><span className="sr-only">关闭</span></button>
        </div>
      </header>
      <div className="stock-detail-body">
        {item && <div className="stock-detail-state"><InventoryStateBadge state={item.state} item={item}>{acceptedSummary ? "远端已接受，健康与额度待核实" : undefined}</InventoryStateBadge><span className="stock-detail-source">{targetName(item.source)} 导入</span></div>}
        <Notice warning>{details.error ? details.error + (item ? " 当前显示上次读取的详情。" : "") :
          mismatch ? "返回的库存编号不符，请重新读取本地状态。" :
          older ? "库存版本或状态待核实。返回的版本低于此标签页已读到的版本，请检查是否切换了服务或恢复了旧备份。确认使用另一份库存后，请在新标签页重新打开控制台核对。" :
          invalidVersion && "库存版本或状态待核实，请重新读取本地状态。"}</Notice>
        {item ? <>
          {item.state === "local_only" && !item.removalRequestedAt && <p className="stock-detail-hint">旧凭证有使用记录或状态待核实。新凭证已单独保存，可下载或删除。旧凭证的远端关联可在操作历史中查看。</p>}
          {(recoverable || verification || (needsAttention && item.code)) && <div className="stock-detail-recovery">
            {needsAttention && item.code && <p><CircleAlert size={16} aria-hidden="true"/>{reasonText(item.code, item.target)}</p>}
            {recoverable && <button type="button" className="secondary-button" disabled={busy || expirationDirty || !details.fresh || verification || !confirmsLocalVersion(item,1)} onClick={recover}><RotateCcw size={14} aria-hidden="true"/>恢复本地记录</button>}
            {verifyButton}
            {checkedRecovery &&
              <button type="button" className="selection-text-button" disabled={busy} onClick={() => {
                setCheckedRevision(null); onVerification(id,null);
                setFailed(true); setMessage("已结束恢复核对。原操作仍可能生效，请核对当前状态。");
                details.reload(); onRecovered();
              }}>结束恢复核对</button>}
          </div>}
          <section className="stock-detail-section stock-subscription">
            <h3>套餐与到期时间</h3>
            <div className="stock-subscription-plan"><PlanBadge value={subscriptionDisplayPlan(subject, subscriptionState)}
              onRefresh={refreshSubscription} refreshDisabled={subscriptionBlocked} refreshing={subscriptionState.busy === true}
              accountLabel={account} refreshHint={subscriptionHint}/><span>{subscriptionObservation.text}</span></div>
            <Notice warning>{subscriptionState.error}</Notice>
            <Notice warning>{subscriptionState.warnings?.join("；")}</Notice>
            {expirationUncertain && <p className="expiration-verification-notice" role="status">上次保存的持久化结果尚未确认。重新读取仅显示服务当前记录，不代表已确认磁盘保存成功；核对后可明确重新保存。</p>}
            {expirationDirty && metadataChanged && <p className="stock-detail-hint" role="status">凭证记录已更新，当前到期时间草稿仍保留。请重新读取并核对后再保存。<button type="button" className="selection-text-button" disabled={busy || details.loading} onClick={refreshLocal}>重新读取并核对</button></p>}
            {editSubject && (canEditExpiration || expirationDirty || expirationUncertain) ? <AccountExpirationEditor key={editorRevision}
              subject={editSubject} token={token} saveExpiration={saveExpiration} initialDraft={editorDraft}
              refreshing={!details.fresh || details.loading || !!metadataChanged || !canEditExpiration || verification || !!pendingReason || action.busy || checking || activity.current.subscription}
              allowUnchangedSave={expirationUncertain} onRefresh={refreshLocal} onUncertainChange={updateUncertain}
              onDraftChange={updateDraft} onDirtyChange={updateDirty} onBusyChange={expirationActivity} onSaved={() => updateDirty(false)}/>
              : <AccountExpiration subject={subject}/>}
            {!canEditExpiration && subject?.expirationEditUnavailableReason && <p className="stock-detail-hint">{subject.expirationEditUnavailableReason}</p>}
          </section>
          <section className="stock-detail-section stock-overview">
            <h3>授权概览</h3>
            <Facts rows={[
              ["兼容目标", (item.compatible || []).map(targetName).join("、") || "待核实"],
              ["授权有效期", <InventoryTime timeZone={timeZone} value={item.expiresAt} full/>],
              ["授权代际", item.generation == null ? null : "第 " + item.generation + " 代"],
              ["导入时间", <InventoryTime timeZone={timeZone} value={item.importedAt} full/>],
            ]}/>
            <Metadata label="导入批次与身份编号" rows={[
              ["库存编号", item.id], ["导入批次", item.batchId],
              ["批次位置", item.fileIndex && item.itemIndex ? "文件 " + item.fileIndex + " · 第 " + item.itemIndex + " 项" : null],
              ["来源引用", item.scopedReferences ? (item.useTargetSettings ? "使用目标服务配置" : "分组或代理需要映射") : "无待映射引用"],
              ["邮箱", item.email], ["用户", item.userId], ["工作区", item.workspace], ["OAuth client", item.clientId],
              ["记录版本", item.revision],
            ]}/>
          </section>
          <RemoteDetails item={item} timeZone={timeZone}/>
          <OperationHistory history={item.history} timeZone={timeZone}/>
        </> : <><p className="stock-detail-empty" role="status">{details.error || mismatch || invalidVersion ? "详情待核实" : "正在读取库存详情…"}</p>{verifyButton}</>}
      </div>
      <footer className="stock-detail-footer">
        <Notice warning={checkedRecovery || failed}>{action.busy ? (waitingForRecovery ? "正在等待本地恢复结果…" : "正在读取下载文件…") :
          checkedRecovery ? "本地记录仍可恢复，原恢复请求可能仍在处理。可稍后再核对。" : message}</Notice>
        {downloadable && item.actions.currentUnconfirmed && <p className="stock-detail-hint">授权更新结果待核实。可下载本地最近保存的授权或原始导入材料。</p>}
        {blockedReason && <p className="stock-detail-hint" id="stock-remove-reason">{blockedReason}</p>}
        <div className="stock-detail-actions">
          {action.busy && <button type="button" className="secondary-button" onClick={stopWaiting}>结束等待</button>}
          {localRemove && <button type="button" className="secondary-button stock-remove" disabled={busy || !details.fresh || !!blockedReason} aria-describedby={blockedReason ? "stock-remove-reason" : undefined} onClick={removeLocal}><Trash2 size={15} aria-hidden="true"/>删除本地凭证</button>}
          {downloadable && <div className="stock-detail-downloads">
            <button type="button" className="secondary-button" disabled={busy} onClick={() => download("source")}><Download size={15} aria-hidden="true"/>下载原始导入材料</button>
            <button type="button" className="primary-button" disabled={busy} aria-haspopup="dialog" onClick={() => setChoosingFormat(true)}><Download size={15} aria-hidden="true"/>{currentDownloadLabel}</button>
          </div>}
        </div>
      </footer>
    </section>
    {choosingFormat && downloadable && <DownloadFormatDialog title={currentDownloadLabel} summary={account}
      cpaAvailable={cpaAvailable} initialFormat={item.source === "cpa" && cpaAvailable ? "cpa" : "sub2api"}
      onSubmit={format => download("current", format)} onClose={() => setChoosingFormat(false)} />}
  </DialogFrame>;
}
