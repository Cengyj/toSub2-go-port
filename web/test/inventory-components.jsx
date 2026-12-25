// A synthetic host for delayed replies, hidden pages and remounts. The policy
// editor, its network hook and both receipt readers are the production ones.
import React, { useCallback, useRef, useState } from "react";
import { AppShell, MonitorPage, useTheme } from "../src/components/shell.jsx";
import { useConsoleConnection } from "../src/hooks/consoleConnection.js";
import { usePoolMonitor } from "../src/hooks/poolMonitor.js";
import { useConfirmation } from "../src/components/ui.jsx";
import { MonitorInventorySettings } from "../src/components/monitorInventory.jsx";
import { InventoryWarehouse } from "../src/components/inventory/warehouse.jsx";
import { InventoryRuns } from "../src/components/inventory/runs.jsx";
import "../src/styles.css";
import "../src/components/inventory/inventory.css";

const views = [["stock", "库存"], ["policies", "策略设置"], ["runs", "运行记录"]];

function moveTabFocus(event) {
  const tabs = [...event.currentTarget.querySelectorAll('[role="tab"]')];
  const index = tabs.indexOf(event.target);
  const next = {ArrowRight:index+1, ArrowLeft:index-1, Home:0, End:tabs.length-1}[event.key];
  if (index < 0 || next === undefined) return;
  event.preventDefault();
  tabs[(next+tabs.length)%tabs.length].focus();
}

export function InventoryPage({token, available, target, onConfigure}) {
  const [view,setView] = useState("stock");
  const [selectedRun,setSelectedRun] = useState(null);
  const [stockBusy,setStockBusy] = useState(false);
  const updateBusy = useCallback(value => setStockBusy(value),[]);
  const confirm = useConfirmation();
  const tabList = useRef(null);
  const recovery = useRef({runs:{}});
  const policy = usePoolMonitor({token,enabled:available,active:view==="policies"});
  const busy = stockBusy || policy.isSaving();
  async function selectView(id, run = null) {
    if (busy || id === view) return;
    if (Object.values(policy.targetDrafts).some(Boolean)) {
      if (!await confirm("放弃本页所有未保存的策略草稿并切换？", {confirmLabel:"放弃并切换"})) {
        tabList.current?.querySelector('[aria-selected="true"]')?.focus();
        return;
      }
      policy.resetDraft();
    }
    setSelectedRun(run);
    setView(id);
    if (run) tabList.current?.querySelector("#inventory-tab-runs")?.focus();
  }
  if (!available || !token) return null;
  return <div className="inventory-page" data-test-inventory-components>
    <div className="inventory-navigation"><div className="inventory-tabs" role="tablist" aria-label="凭证管理视图" ref={tabList} onKeyDown={moveTabFocus}>
      {views.map(([id,label]) => <button type="button" key={id} role="tab" id={"inventory-tab-"+id} aria-selected={view===id}
        tabIndex={view===id ? 0 : -1} aria-controls={"inventory-panel-"+id} disabled={busy} onClick={() => void selectView(id)}>{label}</button>)}
    </div></div>
    {views.map(([id]) => <div key={id} role="tabpanel" id={"inventory-panel-"+id} aria-labelledby={"inventory-tab-"+id} hidden={view!==id}>
      {view === id && (id === "stock" ? <InventoryWarehouse recovery={recovery.current} token={token} preferredTarget={target} onActivity={updateBusy} onConfigure={onConfigure}/>
        : id === "policies" ? <MonitorPage target={policy.target} status={policy.status} policy={policy} available={available}
          onTargetChange={policy.browse} onCheck={policy.check} checking={policy.checking} loading={policy.loading} onRefresh={policy.refresh}
          inventorySettings={<MonitorInventorySettings token={token} target={policy.target} policy={policy} recovery={recovery.current}
            onConfigure={onConfigure} onViewStock={() => selectView("stock")}
            onViewRun={(operationId,runTarget=policy.target) => selectView("runs",{target:runTarget,operationId})}/>}/>
        : <InventoryRuns token={token} initialRun={selectedRun}/>)}
    </div>)}
  </div>;
}

export function App() {
  const {token,features,connected}=useConsoleConnection();
  const [theme,setTheme]=useTheme();
  return <AppShell page="accounts" onNavigate={()=>{}} theme={theme} onThemeChange={setTheme} connected={connected} total={0}>
    <InventoryPage token={token} available={features.credentialInventory}
      target="cpa" onConfigure={()=>{}}/>
  </AppShell>;
}
