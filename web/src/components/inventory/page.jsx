import React, { useCallback, useEffect, useRef, useState } from "react";
import { FileText, Filter, History, Layers3, Network, RefreshCw, Settings2, X } from "lucide-react";
import { useConfirmation } from "../ui.jsx";
import { useInventoryRead } from "../../hooks/inventory.js";
import { targetName } from "../../lib/inventory.js";
import { InventoryWarehouse } from "./warehouse.jsx";
import { InventoryPolicy } from "./policy.jsx";
import { Notice, Pager, RunDetail } from "./common.jsx";
import "./inventory.css";

const views = [["stock", "库存", Layers3], ["policies", "补充策略", Settings2], ["runs", "运行记录", History]];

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
  return <section className="section-card inventory-panel inventory-runs" aria-labelledby="inventory-runs-heading">
    <header className="inventory-title"><div><h2 id="inventory-runs-heading">{targetName(target)} 运行记录</h2>
      {Number.isInteger(runs.data?.total) && <p className="inventory-run-count">{operationId ? "匹配" : "共"} {runs.data.total} 条记录</p>}
    </div><button type="button" className="secondary-button" onClick={runs.reload}><RefreshCw size={15} aria-hidden="true"/>读取本地记录</button></header>
    <form className="inventory-run-filter" onSubmit={filter} role="search" aria-label="查找运行记录">
      <label className="inventory-field">按巡检操作编号查找<input type="text" value={draft} maxLength={96} pattern="[A-Za-z0-9_\-]{8,96}" placeholder="输入操作编号" autoComplete="off" spellCheck={false} onChange={event => setDraft(event.target.value)}/></label>
      <button type="submit" className="secondary-button"><Filter size={15} aria-hidden="true"/>查找记录</button>
      {(operationId || draft) && <button type="button" className="selection-text-button" onClick={() => { setPage(1); setDraft(""); setOperationId(""); }}><X size={14} aria-hidden="true"/>清除筛选</button>}
    </form>
    <Notice warning>{runs.error}</Notice>
    {runs.data?.items?.map(run => <RunDetail key={run.operationId} run={run}/>)}
    {!runs.data?.items?.length && <div className="inventory-runs-empty" role="status"><FileText size={23} aria-hidden="true"/>{runs.data ? operationId ? "该目标未找到此操作编号的记录" : "当前目标尚无运行记录" : runs.error ? "运行记录待核实" : "正在读取记录…"}</div>}
    {runs.data?.total > pageSize && <Pager page={page} total={runs.data.total} pageSize={pageSize} onPage={setPage}/>}
  </section>;
}

export function InventoryPage({token, active = true, available, onGuardChange, onConfigure}) {
  const [view,setView] = useState("stock");
  const [target,setTarget] = useState("cpa");
  const [busy,setBusy] = useState(false);
  const [dirty,setDirty] = useState(false);
  const confirm = useConfirmation();
  const recovery = useRef({runs: {}, activation: null, lastBatch: "", importPending: ""});
  const updateBusy = useCallback(value => {setBusy(value); onGuardChange({busy:value});},[onGuardChange]);
  useEffect(() => {
    if (!active) return;
    onGuardChange({busy,dirty});
    return () => onGuardChange({busy:false,dirty:false});
  },[busy,dirty,active,onGuardChange]);
  async function leave(action) {
    if (busy) return;
    if (dirty && !await confirm("放弃该目标未保存的策略草稿并切换？", {confirmLabel:"放弃并切换"})) return;
    setDirty(false); action();
  }
  if (!active) return null;
  return <div className="inventory-page">
    <header className="inventory-workspace-head"><h1>凭证管理</h1>
      {available && token && <div className="inventory-navigation"><nav className="settings-tabs" aria-label="凭证管理视图">
        {views.map(([id,label,Icon]) => <button type="button" key={id} className={view===id ? "active" : ""} aria-pressed={view===id} disabled={busy} onClick={() => view !== id && void leave(() => setView(id))}><Icon size={16} aria-hidden="true"/>{label}</button>)}
      </nav>
        {view !== "stock" && <label className="inventory-target-select"><Network size={15} aria-hidden="true"/>目标服务<select value={target} disabled={busy} onChange={event => {const value=event.target.value; void leave(() => setTarget(value));}}>
          <option value="cpa">CPA</option><option value="sub2api">Sub2API</option>
        </select></label>}
      </div>}
    </header>
    {!available || !token ? <Notice>{token ? "当前服务未提供凭证库存接口。" : "正在读取控制台能力…"}</Notice> : <>
      {view === "stock" && <InventoryWarehouse recovery={recovery.current} token={token} onActivity={updateBusy}/>}
      {view === "policies" && <InventoryPolicy recovery={recovery.current} key={target} token={token} target={target} onActivity={updateBusy} onDirty={setDirty} onConfigure={onConfigure}/>}
      {view === "runs" && <Runs key={target} token={token} target={target}/>}
    </>}
  </div>;
}
