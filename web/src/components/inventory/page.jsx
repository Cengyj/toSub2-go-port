import React, { useCallback, useEffect, useRef, useState } from "react";
import { Check, FileText, Filter, RefreshCw, X } from "lucide-react";
import { useConfirmation } from "../ui.jsx";
import { useInventoryRead } from "../../hooks/inventory.js";
import { targetName } from "../../lib/inventory.js";
import { InventoryWarehouse } from "./warehouse.jsx";
import { InventoryPolicy } from "./policy.jsx";
import { Notice, Pager, RunDetail } from "./common.jsx";
import "./inventory.css";

const views = [["stock", "库存"], ["policies", "补充策略"], ["runs", "运行记录"]];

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

function Runs({token,target}) {
  const [page,setPage] = useState(1);
  const [draft,setDraft] = useState("");
  const [operationId,setOperationId] = useState("");
  const pageSize = 15;
  const runs = useInventoryRead(token,"runs?" + new URLSearchParams({target,operationId,page,pageSize}));
  function filter(event) {
    event.preventDefault();
    setPage(1);
    if (operationId === draft.trim()) runs.reload();
    else setOperationId(draft.trim());
  }
  return <section className="inventory-panel inventory-runs" aria-label={targetName(target) + " 运行记录"}>
    <form className="inventory-run-filter" onSubmit={filter} role="search" aria-label="查找运行记录">
      <label className="inventory-field">按巡检操作编号查找<input type="text" value={draft} maxLength={96} pattern="[A-Za-z0-9_\-]{8,96}" placeholder="输入操作编号" autoComplete="off" spellCheck={false} onChange={event => setDraft(event.target.value)}/></label>
      <button type="submit" className="secondary-button"><Filter size={15} aria-hidden="true"/>查找记录</button>
      {(operationId || draft) && <button type="button" className="selection-text-button" onClick={() => { setPage(1); setDraft(""); setOperationId(""); }}><X size={14} aria-hidden="true"/>清除筛选</button>}
      <div className="inventory-run-tools">
        {Number.isInteger(runs.data?.total) && runs.data.total > 0 && <span className="inventory-run-count">{operationId ? "匹配" : "共"} {runs.data.total} 条记录</span>}
        <button type="button" className="icon-button" aria-label="读取本地记录" title="读取本地记录" onClick={runs.reload}><RefreshCw size={16} aria-hidden="true"/></button>
      </div>
    </form>
    <Notice warning>{runs.error}</Notice>
    {runs.data?.items?.map(run => <RunDetail key={run.operationId} run={run}/>)}
    {!runs.data?.items?.length && <div className="inventory-runs-empty" role="status"><FileText size={23} aria-hidden="true"/>{runs.data ? operationId ? "该目标未找到此操作编号的记录" : "当前目标尚无运行记录" : runs.error ? "运行记录待核实" : "正在读取记录…"}</div>}
    {runs.data?.total > pageSize && <Pager page={page} total={runs.data.total} pageSize={pageSize} onPage={setPage}/>}
  </section>;
}

export function InventoryPage({token, active = true, available, target, onTargetChange, onGuardChange, onConfigure}) {
  const [view,setView] = useState("stock");
  const [busy,setBusy] = useState(false);
  const [dirty,setDirty] = useState(false);
  const confirm = useConfirmation();
  const tabList = useRef(null);
  const recovery = useRef({runs: {}, activation: null, lastBatch: "", importPending: ""});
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
  async function selectView(id) {
    if (id === view) return;
    if (!await leave(() => setView(id))) {
      tabList.current?.querySelector('[aria-selected="true"]')?.focus();
    }
  }
  if (!active) return null;
  return <div className="inventory-page">
    {!available || !token ? <Notice>{token ? "当前服务未提供凭证库存接口。" : "正在读取控制台能力…"}</Notice> : <>
      <div className="inventory-navigation"><div className="inventory-tabs" role="tablist" aria-label="凭证管理视图" ref={tabList} onKeyDown={moveTabFocus}>
        {views.map(([id,label]) => <button type="button" key={id} role="tab" id={"inventory-tab-"+id} aria-selected={view===id}
          tabIndex={view===id ? 0 : -1} aria-controls={"inventory-panel-"+id} disabled={busy} onClick={() => void selectView(id)}>{label}</button>)}
      </div>
        <div className="inventory-target">
          <span>管理目标</span>
          <div className="inventory-target-options" role="group" aria-label="管理目标">
            {["cpa", "sub2api"].map(id => <button key={id} type="button" aria-pressed={target === id} disabled={busy}
              onClick={() => { if (id !== target) void leave(() => onTargetChange(id)); }}>
              <Check size={13} aria-hidden="true"/>{targetName(id)}
            </button>)}
          </div>
        </div>
      </div>
      {views.map(([id]) => <div key={id} role="tabpanel" id={"inventory-panel-"+id} aria-labelledby={"inventory-tab-"+id} hidden={view!==id}>
        {view === id && (id === "stock" ? <InventoryWarehouse recovery={recovery.current} token={token} onActivity={updateBusy}/>
          : id === "policies" ? <InventoryPolicy recovery={recovery.current} key={target} token={token} target={target} onActivity={updateBusy} onDirty={setDirty} onConfigure={onConfigure}/>
          : <Runs key={target} token={token} target={target}/>)}
      </div>)}
    </>}
  </div>;
}
