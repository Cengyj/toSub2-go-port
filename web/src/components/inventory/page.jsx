import React, { useCallback, useEffect, useRef, useState } from "react";
import { InventoryWarehouse } from "./warehouse.jsx";
import { Notice } from "./common.jsx";
import "./inventory.css";

export function InventoryPage({token, active = true, available, target, onGuardChange, onConfigure, onMonitor, onViewRecords, onViewRun}) {
  const [busy,setBusy] = useState(false);
  const recovery = useRef({runs:{}});
  const updateBusy = useCallback(value => {setBusy(value); onGuardChange({busy:value});},[onGuardChange]);
  useEffect(() => {
    if (!active) return;
    onGuardChange({busy,dirty:false});
    return () => onGuardChange({busy:false,dirty:false});
  },[busy,active,onGuardChange]);
  if (!active) return null;
  return <div className="inventory-page">
    {!available || !token ? <Notice>{token ? "当前服务未提供凭证库存接口。" : "正在读取控制台能力…"}</Notice> : <>
      {(onMonitor || onViewRecords) && <div className="inventory-navigation inventory-monitor-links">
        <p>策略配置与巡检记录统一在号池监控中查看。</p>
        <div className="inventory-actions">
          {onViewRecords && <button type="button" className="secondary-button" disabled={busy} onClick={onViewRecords}>查看巡检记录</button>}
          {onMonitor && <button type="button" className="secondary-button" disabled={busy} onClick={onMonitor}>前往号池监控</button>}
        </div>
      </div>}
      <InventoryWarehouse recovery={recovery.current} token={token} preferredTarget={target} onActivity={updateBusy}
        onConfigure={onConfigure} onViewRun={onViewRun}/>
    </>}
  </div>;
}
