// Test-only pre-unification shell. It exercises current inventory components
// with their standalone adapters; this file is never part of production assets.
import React, { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { useConfirmation } from "../src/components/ui.jsx";
import { useInventoryAction, useInventoryRead } from "../src/hooks/inventory.js";
import { createRemovalFocusGuard } from "../src/hooks/removalFocus.js";
import { inventoryRequest, targetName } from "../src/lib/inventory.js";
import { monitorPauseMessage, validMonitorSelection } from "../src/lib/monitorSafety.js";
import { InventoryWarehouse } from "../src/components/inventory/warehouse.jsx";
import { InventoryPolicy } from "../src/components/inventory/policy.jsx";
import { Notice } from "../src/components/inventory/common.jsx";
import { InventoryRuns } from "../src/components/inventory/runs.jsx";
import "../src/components/inventory/inventory.css";

const views = [["stock", "库存"], ["policies", "策略设置"], ["runs", "运行记录"]];

function moveTabFocus(event) {
  const tabs = [...event.currentTarget.querySelectorAll('[role="tab"]')];
  const index = tabs.indexOf(event.target);
  if (index < 0) return;
  let next;
  switch (event.key) {
    case "ArrowRight": next = (index + 1) % tabs.length; break;
    case "ArrowLeft": next = (index + tabs.length - 1) % tabs.length; break;
    case "Home": next = 0; break;
    case "End": next = tabs.length - 1; break;
    default: return;
  }
  event.preventDefault();
  tabs[next].focus();
}

export function InventoryPage({token, active = true, available, target, onGuardChange, onConfigure}) {
  const [view,setView] = useState("stock");
  const [selectedRun,setSelectedRun] = useState(null);
  const [busy,setBusy] = useState(false);
  const [drafts,setDrafts] = useState({});
  const dirty = Boolean(drafts.cpa || drafts.sub2api);
  const confirm = useConfirmation();
  const tabList = useRef(null);
  const targetSelect = useRef(null);
  const targetRetry = useRef(null);
  const targetFocus = useRef(null);
  const recovery = useRef({runs: {}});
  const updateBusy = useCallback(value => {setBusy(value); onGuardChange({busy:value});},[onGuardChange]);
  const automatic = useInventoryRead(token, active && available && view === "policies" ? "automatic-target" : null);
  const selectionAction = useInventoryAction(token, updateBusy);
  const [checking,setChecking] = useState(null);
  const [targetMessage,setTargetMessage] = useState(null);
  const [localView,setLocalView] = useState(null);
  const snapshot = validMonitorSelection(automatic.data) ? automatic.data : null;
  const pauseMessage = monitorPauseMessage(snapshot?.pauseReason) ?? "自动任务状态无法核实，请重新读取。";
  // A malformed response is still known during a retry. Keep the fallback
  // editor mounted so an automatic reread cannot discard an unsaved draft.
  const selectionError = automatic.errorStatus === 404 ? "当前服务未提供自动巡检目标接口，请更新服务后重新读取。" :
    automatic.error || (automatic.data && !snapshot ? "自动巡检目标的记录格式未能确认。" : "");
  // The server supplies the initial view only. Looking at another target
  // changes neither the scheduled target nor the manual upload preference.
  const policyTarget = localView || snapshot?.target || target;
  useLayoutEffect(() => {
    if (!localView && (snapshot || selectionError)) setLocalView(policyTarget);
  },[localView,policyTarget,snapshot,selectionError]);
  // App confirms discarding edits before switching away from this page.
  useLayoutEffect(() => {
    if (!active && dirty) setDrafts({});
  },[active,dirty]);
  function changeDraft(next) {
    setDrafts(current => ({...current, [policyTarget]:typeof next === "function" ? next(current[policyTarget]) : next}));
  }
  function trackTargetFocus(trigger) {
    targetFocus.current?.cancel();
    targetFocus.current = createRemovalFocusGuard(trigger, () => targetRetry.current || targetSelect.current);
  }
  useLayoutEffect(() => () => {
    targetFocus.current?.cancel();
    targetFocus.current = null;
  },[active,available,token,view]);
  useLayoutEffect(() => {
    // The target can change a commit before the editor stops being inert.
    // A conflict can also leave the target unchanged. Wait for usable controls.
    const guard = targetFocus.current;
    if (!guard || busy || selectionAction.busy || automatic.loading || (checking && !selectionError)) return;
    targetFocus.current = null;
    guard.check(true);
  },[busy,selectionAction.busy,automatic.loading,checking,selectionError,snapshot,policyTarget]);
  useLayoutEffect(() => {
    if (!checking || !automatic.fresh || !snapshot) return;
    setChecking(null);
    setTargetMessage({revision:snapshot.revision, message:checking.reason + (snapshot.target ?
      " 已读回当前自动巡检目标 " + targetName(snapshot.target) + "。" : " 已读回服务设置，尚未指定自动巡检目标。")});
  },[checking,automatic.fresh,snapshot]);
  useEffect(() => {
    if (!active) return;
    onGuardChange({busy,dirty});
    return () => onGuardChange({busy:false,dirty:false});
  },[busy,dirty,active,onGuardChange]);
  async function leave(action) {
    if (busy) return false;
    if (dirty && !await confirm("放弃本页所有未保存的策略草稿并切换？", {confirmLabel:"放弃并切换"})) return false;
    if (dirty) setDrafts({});
    action();
    return true;
  }
  function browseTarget(next) {
    if (busy || checking || selectionAction.isBusy() || !["cpa","sub2api"].includes(next) || next === policyTarget) return;
    if (!selectionError) trackTargetFocus(targetSelect.current);
    setLocalView(next);
  }
  function applyAutomaticTarget(trigger) {
    const next = policyTarget;
    if (busy || checking || selectionAction.isBusy() || drafts[next] || !automatic.fresh || !snapshot || next === snapshot.target) return;
    trackTargetFocus(trigger);
    setTargetMessage(null);
    void selectionAction.perform(async () => {
      const value = await inventoryRequest(token,"automatic-target",{method:"PUT",body:{target:next,revision:snapshot.revision}});
      if (!validMonitorSelection(value) || value.target !== next || value.revision <= snapshot.revision)
        throw new Error("服务返回的自动巡检目标或版本未能确认。");
      return value;
    }, value => {
      automatic.confirmWrite(value);
    }, error => {
      setChecking({reason:error.uncertain ? "切换响应未能确认。" : error.message});
      automatic.reload();
    });
  }
  async function selectView(id, run = null) {
    if (id === view) return;
    if (!await leave(() => {
      setSelectedRun(run);
      setView(id);
      if (run) tabList.current?.querySelector("#inventory-tab-runs")?.focus();
    })) {
      tabList.current?.querySelector('[aria-selected="true"]')?.focus();
    }
  }
  if (!active) return null;
  return <div className="inventory-page">
    {!available || !token ? <Notice>{token ? "当前服务未提供凭证库存接口。" : "正在读取控制台能力…"}</Notice> : <>
      <div className="inventory-navigation"><div className="inventory-tabs" role="tablist" aria-label="凭证管理视图" ref={tabList} onKeyDown={moveTabFocus}>
        {views.map(([id,label]) => <button type="button" key={id} role="tab" id={"inventory-tab-"+id} aria-selected={view===id}
          tabIndex={view===id ? 0 : -1} aria-controls={"inventory-panel-"+id} disabled={busy} onClick={() => void selectView(id)}>{label}</button>)}
      </div></div>
      {views.map(([id]) => <div key={id} role="tabpanel" id={"inventory-panel-"+id} aria-labelledby={"inventory-tab-"+id} hidden={view!==id}>
        {view === id && (id === "stock" ? <InventoryWarehouse recovery={recovery.current} token={token} preferredTarget={target} onActivity={updateBusy} onConfigure={onConfigure}/>
          : id === "policies" ? <>
            {selectionError && <div className="inventory-notice warning" role="alert">自动巡检目标读取失败。{selectionError}
              <button ref={targetRetry} type="button" className="selection-text-button" disabled={automatic.loading}
                onFocus={event => trackTargetFocus(event.currentTarget)}
                onClick={event => { trackTargetFocus(event.currentTarget); automatic.reload(); }}>{automatic.loading ? "正在读取自动巡检目标…" : "重新读取自动巡检目标"}</button>
              {!checking && <button type="button" className="selection-text-button" disabled={busy}
                onClick={() => browseTarget(policyTarget === "cpa" ? "sub2api" : "cpa")}>仅查看 {policyTarget === "cpa" ? "Sub2API" : "CPA"} 策略</button>}</div>}
            {selectionAction.busy && <Notice>正在切换自动巡检目标，如有进行中的巡检，将等它结束后确认。</Notice>}
            {checking && <Notice warning={!!selectionError}>{checking.reason} {selectionError ? "请重新读取自动巡检目标以核对当前选择。" : "正在读取服务端当前目标。"}</Notice>}
            {!selectionError && targetMessage && targetMessage.revision === snapshot?.revision && <Notice>{targetMessage.message}</Notice>}
            {!snapshot && !selectionError && <Notice>正在读取自动巡检目标…</Notice>}
            {(snapshot || selectionError) && <div inert={selectionAction.busy || !!checking || undefined}><InventoryPolicy recovery={recovery.current} key={policyTarget} token={token} target={policyTarget}
              automaticTarget={selectionError ? null : snapshot.target} canSelectTarget={automatic.fresh && !!snapshot && !checking && !selectionAction.busy}
              pauseMessage={pauseMessage}
              targetSelectRef={targetSelect} onBrowseTarget={browseTarget} onApplyTarget={applyAutomaticTarget} automaticRevision={snapshot?.revision}
              draft={drafts[policyTarget]} setDraft={changeDraft} otherDraft={Boolean(drafts[policyTarget === "cpa" ? "sub2api" : "cpa"])}
              onActivity={updateBusy} onConfigure={onConfigure}
              onViewStock={() => selectView("stock")} onViewRun={(operationId,runTarget=policyTarget) => selectView("runs", {target:runTarget,operationId})}/></div>}
          </>
          : <InventoryRuns token={token} initialRun={selectedRun}/>)}
      </div>)}
    </>}
  </div>;
}
