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
  return <div className="inventory-page monitor-inventory-workspace">
    <InventoryPolicy key={target} token={token} target={target} active={active} recovery={recovery} reviewRun={reviewRun} runtime={children}
      automaticRevision={status?.revision}
      draft={policy.inventoryDrafts[target]} setDraft={update => policy.setInventoryDraft(target, update)}
      onActivity={policy.setInventoryActivity} onConfigure={onConfigure} onViewStock={onViewStock} onViewRun={onViewRun}
      unified={{ready:policy.loaded, loading:policy.loading, readError:policy.readError,
        saving:policy.saving || policy.resolving || policy.checking, applying:policy.saving, uncertain:policy.uncertain, conflict:policy.conflict, saveBlocked:status?.safety?.saveBlocked,
        runtimeSaveBlocked:status?.pipeline?.saveBlocked === true,
        appliedTarget:status?.target, draftEnabled:policy.draft?.enabled,
        repairOnly:status?.targets?.[target]?.repairOnly,
        repairRequired:status?.uncertain || Boolean(status?.configurationError),
        currentTargetPolicy:policy.currentTargetPolicy || status?.inventoryPolicies?.[target], controls,
        selectionDirty:policy.selectionDirty || policy.repairRequired, configurationDirty:policy.configurationDirty,
        targetConflict:policy.targetConflict,
        acknowledgeConnection:revision => policy.acknowledgeInventoryConnection(target, revision),
        savePolicy:policy.savePolicy, discardCurrent:policy.reload}}/>
  </div>;
}

export function MonitorInventoryHistory({token, target, selectedRun, onReviewWaiting}) {
  return <div className="inventory-page" aria-label="巡检历史">
    <InventoryRuns key={target + "/" + (selectedRun?.operationId || "")} token={token} fixedTarget={target} onReviewWaiting={onReviewWaiting}
      initialRun={selectedRun?.target === target ? selectedRun : {target}}/>
  </div>;
}
