import React, { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { useConfirmation } from "../ui.jsx";
import { InventoryWarehouse } from "./warehouse.jsx";
import { InventoryPolicy } from "./policy.jsx";
import { Notice } from "./common.jsx";
import { InventoryRuns } from "./runs.jsx";
import "./inventory.css";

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

export function InventoryPage({token, active = true, available, target, onTargetChange, onGuardChange, onConfigure}) {
  const [view,setView] = useState("stock");
  const [selectedRun,setSelectedRun] = useState(null);
  const [busy,setBusy] = useState(false);
  const [dirty,setDirty] = useState(false);
  const confirm = useConfirmation();
  const tabList = useRef(null);
  const targetSelect = useRef(null);
  const previousTarget = useRef(target);
  useLayoutEffect(() => {
    if (previousTarget.current !== target) targetSelect.current?.focus();
    previousTarget.current = target;
  },[target]);
  const recovery = useRef({runs: {}, uploads: {}, activation: null, importPending: null});
  const updateBusy = useCallback(value => {setBusy(value); onGuardChange({busy:value});},[onGuardChange]);
  useEffect(() => {
    if (!active) return;
    onGuardChange({busy,dirty});
    return () => onGuardChange({busy:false,dirty:false});
  },[busy,dirty,active,onGuardChange]);
  async function leave(action) {
    if (busy) return false;
    if (dirty && !await confirm("放弃该目标未保存的策略草稿并切换？", {confirmLabel:"放弃并切换"})) return false;
    setDirty(false); action();
    return true;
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
          : id === "policies" ? <InventoryPolicy recovery={recovery.current} key={target} token={token} target={target}
            targetSelectRef={targetSelect} onTargetChange={next => leave(() => onTargetChange(next))} onActivity={updateBusy} onDirty={setDirty} onConfigure={onConfigure}
            onViewStock={() => selectView("stock")} onViewRun={operationId => selectView("runs", {target,operationId})}/>
          : <InventoryRuns token={token} initialRun={selectedRun}/>)}
      </div>)}
    </>}
  </div>;
}
