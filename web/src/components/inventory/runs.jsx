import React, { useLayoutEffect, useRef, useState } from "react";
import { FileText, RefreshCw, Search, X } from "lucide-react";
import { useInventoryRead } from "../../hooks/inventory.js";
import { Notice, Pager } from "./common.jsx";
import { RunInspector, RunListEntry } from "./runDetail.jsx";
import "./runs.css";

const dayFormat = new Intl.DateTimeFormat("zh-CN", {year:"numeric", month:"long", day:"numeric"});
function dayText(at) {
  const date = new Date(at);
  if (!at || String(at).startsWith("0001-") || !Number.isFinite(date.getTime())) return "时间未记录";
  return dayFormat.format(date);
}

export function InventoryRuns({token}) {
  const [page,setPage] = useState(1);
  const [target,setTarget] = useState("");
  const [draft,setDraft] = useState("");
  const [operationId,setOperationId] = useState("");
  const search = useRef(null);
  const heading = useRef(null);
  const detailScroll = useRef(null);
  const listPageScroll = useRef(0);
  const entries = useRef(new Map());
  const focusDetail = useRef(false);
  const [selection,setSelection] = useState(null);
  const scope = {token,target,operationId,page};
  const sameScope = selection && Object.keys(scope).every(key => scope[key] === selection[key]);
  const pageSize = 15;
  const runs = useInventoryRead(token,"runs?" + new URLSearchParams({target,operationId,page,pageSize}));
  const items = runs.data?.items || [];
  const total = runs.data?.total;
  const selected = (sameScope && items.find(run => run.target + "/" + run.operationId === selection.id)) || items[0];
  const selectedKey = selected ? selected.target + "/" + selected.operationId : "";
  const detailOpen = Boolean(sameScope && selection.open && selectedKey === selection.id);
  useLayoutEffect(() => {
    if (selected && (!sameScope || selectedKey !== selection.id)) {
      setSelection({...scope,id:selectedKey,open:false});
    }
  }, [selectedKey, sameScope]);
  useLayoutEffect(() => {
    if (detailScroll.current) detailScroll.current.scrollTop = 0;
  }, [selectedKey]);
  useLayoutEffect(() => {
    if (focusDetail.current && detailOpen) {
      heading.current?.focus({preventScroll:true});
      detailScroll.current?.scrollIntoView({block:"start"});
      focusDetail.current = false;
    }
  }, [detailOpen, selectedKey]);
  function select(run) {
    focusDetail.current = window.matchMedia("(max-width: 980px)").matches;
    if (focusDetail.current && !detailOpen) listPageScroll.current = window.scrollY;
    setSelection({...scope,id:run.target + "/" + run.operationId,open:true});
  }
  function back() {
    focusDetail.current = false;
    setSelection({...scope,id:selectedKey,open:false});
    requestAnimationFrame(() => {
      if (!entries.current.has(selectedKey)) return;
      entries.current.get(selectedKey).focus({preventScroll:true});
      window.scrollTo({top:listPageScroll.current,behavior:"instant"});
    });
  }
  function resetSelection() { setSelection(null); focusDetail.current = false; }
  function changePage(value) { resetSelection(); setPage(value); }
  function filter(event) {
    event.preventDefault();
    resetSelection(); setPage(1);
    if (operationId === draft.trim()) runs.reload();
    else setOperationId(draft.trim());
  }
  function clear() {
    resetSelection(); setPage(1); setDraft(""); setOperationId("");
    search.current?.focus();
  }
  return <section className="inventory-panel inventory-runs" aria-label="全部目标运行记录">
    <form className="inventory-run-filter" onSubmit={filter} role="search" aria-label="查找运行记录">
      <label className="inventory-run-target"><span className="sr-only">记录目标</span>
        <select value={target} onChange={event => {resetSelection(); setTarget(event.target.value); setPage(1);}}>
          <option value="">全部目标</option><option value="cpa">CPA</option><option value="sub2api">Sub2API</option>
        </select>
      </label>
      <div className="inventory-run-search">
        <label><span className="sr-only">按巡检操作编号查找</span>
          <input ref={search} type="text" value={draft} maxLength={96} pattern="[A-Za-z0-9_\-]{8,96}" placeholder="按操作编号查找" autoComplete="off" spellCheck={false} onChange={event => setDraft(event.target.value)}/>
        </label>
        {(operationId || draft) && <button type="button" className="icon-button" aria-label="清除筛选" title="清除筛选" onClick={clear}><X size={14} aria-hidden="true"/></button>}
        <button type="submit" className="icon-button inventory-run-submit" aria-label="查找记录" title="查找记录"><Search size={15} aria-hidden="true"/></button>
      </div>
      <button type="button" className="icon-button inventory-run-reload" aria-label="读取本地记录" title="读取本地记录" onClick={runs.reload}><RefreshCw size={16} aria-hidden="true"/></button>
    </form>
    <Notice warning>{runs.error}</Notice>
    {items.length > 0 ? <div className="inventory-run-workspace" data-detail-open={detailOpen} aria-busy={!runs.fresh && !runs.error}>
      <nav className="inventory-run-list" aria-label="运行列表">
        <div className="inventory-run-list-heading"><span>历史记录</span><span>{Number.isInteger(total) ? `${total} 条` : ""}</span></div>
        <div className="inventory-run-list-scroll">
          {items.map((run,index) => <React.Fragment key={run.target + "/" + run.operationId}>
            {(index === 0 || dayText(items[index - 1].at) !== dayText(run.at)) && <p className="inventory-run-day">{dayText(run.at)}</p>}
            <RunListEntry run={run} selected={selectedKey === run.target + "/" + run.operationId} onSelect={() => select(run)}
              entryRef={node => { const key=run.target + "/" + run.operationId; if(node) entries.current.set(key,node); else entries.current.delete(key); }}/>
          </React.Fragment>)}
        </div>
      </nav>
      <div className="inventory-run-detail-scroll" ref={detailScroll}>
        <RunInspector key={selectedKey} run={selected} headingRef={heading} onBack={back}/>
      </div>
    </div> : <div className="inventory-runs-empty" role="status"><FileText size={25} aria-hidden="true"/>
      <span>{runs.data ? operationId ? "未找到此操作编号的记录" : target ? "此目标尚无运行记录" : "尚无运行记录" : runs.error ? "暂时无法读取运行记录" : "正在读取记录…"}</span>
      {runs.data && !operationId && <small>巡检、手动上传与清理的结果会显示在这里</small>}
    </div>}
    {(page > 1 || Number.isInteger(total) && total > 0) && <footer className="inventory-runs-footer">
      <span role="status">{Number.isInteger(total) ? `共 ${total} 条` : "读取失败"}{items.length ? ` · 本页 ${(page - 1) * pageSize + 1}–${(page - 1) * pageSize + items.length}` : " · 本页暂无记录"}</span>
      <Pager page={page} total={total} pageSize={pageSize} onPage={changePage} disabled={!runs.fresh && !runs.error}/>
    </footer>}
  </section>;
}
