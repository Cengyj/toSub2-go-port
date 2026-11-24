import React, { useCallback, useEffect, useRef, useState } from "react";
import { PageHeader, useConfirmation } from "../ui.jsx";
import { useInventoryRead } from "../../hooks/inventory.js";
import { targetName } from "../../lib/inventory.js";
import { InventoryWarehouse } from "./warehouse.jsx";
import { InventoryPolicy } from "./policy.jsx";
import { Notice, Pager, RunDetail } from "./common.jsx";
import "./inventory.css";

const views = [["stock","库存"],["policies","补充策略"],["runs","运行记录"]];

function Runs({token,target}) {
  const [page,setPage] = useState(1);
  const [draft,setDraft] = useState("");
  const [operationId,setOperationId] = useState("");
  const runs = useInventoryRead(token,"runs?" + new URLSearchParams({target,operationId,page,pageSize:15}));
  function filter(event) {
    event.preventDefault();
    setPage(1);
    if (operationId === draft.trim()) runs.reload();
    else setOperationId(draft.trim());
  }
  return <section className="section-card inventory-panel">
    <div className="inventory-title"><h2>{targetName(target)} 运行记录</h2><button type="button" className="secondary-button" onClick={runs.reload}>读取本地记录</button></div>
    <form className="inventory-actions" onSubmit={filter}>
      <label className="inventory-field">按巡检操作编号查找<input type="text" value={draft} maxLength={96} pattern="[A-Za-z0-9_\-]{8,96}" placeholder="全部运行记录" autoComplete="off" spellCheck={false} onChange={event => setDraft(event.target.value)}/></label>
      <button type="submit" className="secondary-button">查找记录</button>
      {operationId && <button type="button" className="selection-text-button" onClick={() => { setPage(1); setDraft(""); setOperationId(""); }}>显示全部</button>}
    </form>
    <Notice warning>{runs.error}</Notice>
    {runs.data?.items?.map(run => <RunDetail key={run.operationId} run={run}/>)}
    {!runs.data?.items?.length && <p className="inventory-empty">{runs.data ? operationId ? "该目标未找到此操作编号的记录" : "当前目标尚无运行记录" : runs.error ? "运行记录待核实" : "正在读取记录…"}</p>}
    <Pager page={page} total={runs.data?.total} pageSize={15} onPage={setPage}/>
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
    <PageHeader title="凭证管理" description="导入并保护保存 OAuth 凭证，按目标管理共享库存、自动补充和运行回执。"/>
    {!available || !token ? <Notice>{token ? "当前服务未提供凭证库存接口。" : "正在读取控制台能力…"}</Notice> : <>
      <div className="inventory-navigation"><nav className="settings-tabs" aria-label="凭证管理视图">
        {views.map(([id,label]) => <button type="button" key={id} className={view===id ? "active" : ""} aria-pressed={view===id} disabled={busy} onClick={() => view !== id && void leave(() => setView(id))}>{label}</button>)}
      </nav>
        {view !== "stock" && <label className="inventory-target-select">目标<select value={target} disabled={busy} onChange={event => {const value=event.target.value; void leave(() => setTarget(value));}}>
          <option value="cpa">CPA</option><option value="sub2api">Sub2API</option>
        </select></label>}
      </div>
      {view === "stock" && <InventoryWarehouse recovery={recovery.current} token={token} onActivity={updateBusy}/>}
      {view === "policies" && <InventoryPolicy recovery={recovery.current} key={target} token={token} target={target} onActivity={updateBusy} onDirty={setDirty} onConfigure={onConfigure}/>}
      {view === "runs" && <Runs key={target} token={token} target={target}/>}
    </>}
  </div>;
}
