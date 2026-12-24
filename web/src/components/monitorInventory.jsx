import React, { useEffect, useRef } from "react";
import { InventoryPolicy } from "./inventory/policy.jsx";
import { InventoryRuns } from "./inventory/runs.jsx";

// The full editor and receipt workflow is shared with the inventory domain.
// This adapter connects the atomic policy transaction and target drafts.
export function MonitorInventorySettings({token, target, policy, recovery, controls, children, onConfigure, onViewStock, onViewRun, reviewRun, active = true}) {
  const reportActivity = useRef(policy.setInventoryActivity);
  reportActivity.current = policy.setInventoryActivity;
  useEffect(() => () => reportActivity.current(false), []);
  const status = policy.status;
  const pauseMessage = status?.safety?.warning || (status && !status.enabled
    ? "自动巡检总开关已关闭。已保存的各项开关与规则保持不变。" : "");
  return <div className="inventory-page monitor-inventory-workspace">
    {status && status.editorVersion !== 3 && <p className="dialog-error" role="alert">当前服务尚未提供统一策略保存，请升级服务后重新读取。</p>}
    <InventoryPolicy key={target} token={token} target={target} active={active} recovery={recovery} reviewRun={reviewRun} runtime={children}
      automaticTarget={status?.target ?? null} automaticRevision={status?.revision}
      canSelectTarget={Boolean(policy.loaded && !policy.readError)} pauseMessage={pauseMessage}
      draft={policy.inventoryDrafts[target]} setDraft={update => policy.setInventoryDraft(target, update)}
      otherDraft={Boolean(policy.targetDrafts?.[target === "cpa" ? "sub2api" : "cpa"] || policy.inventoryDrafts[target === "cpa" ? "sub2api" : "cpa"])}
      onActivity={policy.setInventoryActivity} onConfigure={onConfigure} onViewStock={onViewStock} onViewRun={onViewRun}
      unified={{ready:Boolean(policy.loaded && status?.editorVersion === 3), loading:policy.loading, readError:policy.readError,
        saving:policy.saving || policy.resolving || policy.checking, applying:policy.saving, uncertain:policy.uncertain, conflict:policy.conflict, saveBlocked:status?.safety?.saveBlocked,
        runtimeSaveBlocked:status?.pipeline?.saveBlocked === true,
        appliedTarget:status?.target, appliedEnabled:status?.enabled === true, draftEnabled:policy.draft?.enabled,
        repairOnly:status?.targets?.[target]?.repairOnly && status.cpaRevision !== undefined,
        migrationRequired:status?.migrationRequired, repairRequired:status?.uncertain || Boolean(status?.configurationError),
        currentTargetPolicy:policy.currentTargetPolicy || status?.inventoryPolicies?.[target], controls,
        selectionDirty:policy.selectionDirty || policy.repairRequired, configurationDirty:policy.configurationDirty,
        targetConflict:policy.targetConflict,
        acknowledgeConnection:revision => policy.acknowledgeInventoryConnection(target, revision),
        savePolicy:policy.savePolicy, discardCurrent:policy.reload}}/>
  </div>;
}

export function MonitorInventoryHistory({token, target, selectedRun, onReviewWaiting, allowLegacyWait}) {
  return <div className="inventory-page" aria-label="巡检历史">
    <InventoryRuns key={target + "/" + (selectedRun?.operationId || "")} token={token} fixedTarget={target} allowAllTargets unified onReviewWaiting={onReviewWaiting} allowLegacyWait={allowLegacyWait}
      initialRun={selectedRun?.target === target ? selectedRun : {target}}/>
  </div>;
}
