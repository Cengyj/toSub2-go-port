import React, { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { CircleAlert, FileText, Filter, FolderInput, ListPlus, LoaderCircle, Pause, RefreshCw, Search, Send, Trash2, X } from "lucide-react";
import { useInventoryAction, useInventoryPage } from "../../hooks/inventory.js";
import { createRemovalFocusGuard } from "../../hooks/removalFocus.js";
import { inventoryGroups, inventoryRemovalBlocked, inventoryRequest, inventoryStates, readInventoryItems, reasonText, targetName, validItemId } from "../../lib/inventory.js";
import { activationResults, activationSummary, importSummary, maxImportFiles, maxLocalItems as maxSelection } from "../../lib/inventoryLocalReceipt.js";
import { Notice, Pager } from "./common.jsx";
import { droppedFiles, ImportDialog, isFileDrag } from "./import.jsx";
import { InspectionState, InventoryStateBadge, InventoryTime, ItemDialog } from "./item.jsx";
import { ManualUploadDialog } from "./manualUpload.jsx";
import { maxManualUpload } from "../../lib/manualUploadReceipt.js";
import { finalRemovalResult, InventoryRemovalDialog } from "./removal.jsx";
import { StockRowActions } from "./row-actions.jsx";
import "./warehouse.css";
import "./stockSelection.css";

const initialFilter = {q: "", source: "", state: "", batchId: ""};
const pageSize = 25;
const selectable = item => item.actions?.upload || item.actions?.activate || item.actions?.remove || item.canQuery || item.canCheck;
export const inventorySelectionItem = item => ({id:item.id, revision:item.revision, generation:item.generation, authorizationRevision:item.authorizationRevision,
  operationEvents:item.operationEvents, importedAt:item.importedAt,
  canQuery:item.canQuery === true, canCheck:item.canCheck === true, canRefreshSubscription:item.canRefreshSubscription === true,
  state:item.state, actions:item.actions, label:item.email || item.userId || item.id, workspace:item.workspace, userId:item.userId,
  compatible:item.compatible || [], removalRequestedAt:item.removalRequestedAt,
  scoped:item.scopedReferences === true && !item.useTargetSettings});
// A late legacy upload receipt can change the projected state and the repeat
// upload warning without changing the inventory file or its revision.
function changedSelection(pick, item, kind) {
  if (pick.recheckUpload) return false;
  if (pick.revision !== item.revision || pick.generation !== item.generation || pick.authorizationRevision !== item.authorizationRevision ||
    pick.workspace !== item.workspace || pick.userId !== item.userId || pick.label !== (item.email || item.userId || item.id) ||
    pick.state !== item.state || pick.removalRequestedAt !== item.removalRequestedAt) return true;
  if (kind === "removal") return !!inventoryRemovalBlocked(item);
  const uploadChanged = pick.scoped !== (item.scopedReferences === true && !item.useTargetSettings) ||
    ["upload","repeatUpload"].some(key => !!pick.actions?.[key] !== !!item.actions?.[key]);
  if (kind === "upload") return uploadChanged || !item.actions?.upload;
  const lostSelection = !selectable(item) && !pick.canQuery && !pick.canCheck;
  return lostSelection || uploadChanged || ["activate","remove"].some(key => !!pick.actions?.[key] !== !!item.actions?.[key]);
}

// Page checkboxes use the same identity and eligibility as an individual pick.
export function sameCredentialSelection(previous, current) {
  return previous.id === current.id && !changedSelection(inventorySelectionItem(previous), current);
}

// A newer item revision with the same nonempty journal can be a display
// edit. Only the checkbox follows it. Open dialogs keep their original CAS,
// including when an edit was undone before the next directory read.
function metadataOnlySelection(pick, item) {
  return Number.isSafeInteger(item.revision) && item.revision > pick.revision &&
    Number.isSafeInteger(pick.operationEvents) && pick.operationEvents > 0 && pick.operationEvents === item.operationEvents &&
    !!pick.importedAt && pick.importedAt === item.importedAt && !!pick.authorizationRevision &&
    pick.compatible.length === item.compatible?.length && pick.compatible.every(target => item.compatible.includes(target)) &&
    !changedSelection({...pick, revision:item.revision}, item);
}

// Only the directory's complete matching index proves absence. The legacy
// page lists visible items alone. Keep receipt readbacks independent of both.
function checkSelections(picks, data, kind) {
  const missing = data.selection && new Set(picks.keys());
  const compatible = kind === "upload" ? new Set(["cpa","sub2api"]) : null;
  const changed = [], updated = [];
  for (const item of data.selection || data.items) {
    const pick = picks.get(item.id);
    if (!pick) continue;
    missing?.delete(item.id);
    if (compatible) for (const target of compatible) if (!item.compatible?.includes(target)) compatible.delete(target);
    if (changedSelection(pick, item, kind)) {
      if (!kind && metadataOnlySelection(pick, item)) updated.push(inventorySelectionItem(item));
      else changed.push(item.id);
    }
    if (missing?.size === 0) break;
  }
  if (missing) for (const id of missing) if (!picks.get(id).recheckUpload) changed.push(id);
  return {changed, updated, compatible};
}
const cardGroups = inventoryGroups.filter(([label]) => ["待启用", "可领取", "已使用", "待核实"].includes(label));
const groupCount = (counts, states) => counts ? states.reduce((sum, state) => sum + (counts[state] ?? 0), 0) : "—";

// Only selection changes and unresolved receipts affect these checks.
// Page freshness and in-flight actions are checked separately on each render.
function selectionOptions(selectedItems, selected, recoveries, pendingActivationIds, pendingRemovalIds, mapSettings) {
  function pendingReason(id) {
    if (recoveries[id]) return "请在凭证详情中核对本地恢复结果";
    if (selected.get(id)?.recheckUpload) return "请先读取本地状态，核对上次上传所选凭证的当前版本";
    if (pendingActivationIds.has(id)) return "请先核对所选凭证的启用或暂停结果";
    if (pendingRemovalIds.has(id)) return "请先核对本地删除结果";
    return "";
  }
  const pendingItem = selectedItems.find(item => pendingReason(item.id));
  const selectionPending = pendingItem && pendingReason(pendingItem.id);
  const needsMapping = selectedItems.some(item => item.scoped && ["pending","paused"].includes(item.state));
  const canEnable = (!needsMapping || mapSettings) && selectedItems.every(item => item.actions?.activate && ["pending","paused"].includes(item.state));
  const canPause = selectedItems.every(item => item.actions?.activate && ["available","needs_update"].includes(item.state));
  const canRemove = selectedItems.every(item => !inventoryRemovalBlocked(item));
  const uploadIneligible = selectedItems.some(item => !item.actions?.upload);
  const mixedSelection = selectedItems.some(item => ["pending","paused"].includes(item.state)) && selectedItems.some(item => ["available","needs_update"].includes(item.state));
  const requiresUpdate = selectedItems.some(item => item.state === "needs_update");
  return {pendingReason, selectionPending, needsMapping, canEnable, canPause,
    canRemove, uploadIneligible, mixedSelection, requiresUpdate};
}

function StockEmpty({filtered, list}) {
  if (!list.data || list.error || list.loading) {
    const Icon = list.error ? CircleAlert : LoaderCircle;
    return <div className="stock-empty" role="status">
      <Icon size={22} className={list.error ? "" : "spin"} aria-hidden="true"/>
      <strong>{list.error ? "库存列表待核实" : "正在读取库存…"}</strong>
      {list.error && <button type="button" className="selection-text-button" disabled={list.loading} onClick={list.reload}>{list.loading ? "正在重新读取…" : "重新读取"}</button>}
    </div>;
  }
  const Icon = filtered ? Search : FolderInput;
  return <div className={"stock-empty" + (filtered ? "" : " stock-empty-drop")} role="status">
    <span className="stock-empty-icon"><Icon size={24} aria-hidden="true"/></span>
    <h3>{filtered ? "当前筛选下没有凭证" : "还没有导入凭证"}</h3>
    <p>{filtered ? "试试其他搜索词，或重置筛选。" : "将 CPA 或 Sub2API 的 JSON 文件拖到这里。"}</p>
  </div>;
}

// A tab can verify receipt coverage from the batch ID and file/entry
// counts. No names, account identities or file contents belong here.
const pendingRecoveryKey = "tosub2.inventory.pending-recoveries";
const pendingImportKey = "tosub2.inventory.pending-import";
const pendingRemovalKey = "tosub2.inventory.pending-removals";
const pendingUploadKey = "tosub2.inventory.pending-uploads";
const pendingActivationKey = "tosub2.inventory.pending-activation";
const validOperationId = id => typeof id === "string" && /^[a-zA-Z0-9][a-zA-Z0-9_-]{0,95}$/.test(id);

function readSession(key) {
  try { return JSON.parse(sessionStorage.getItem(key)); } catch { return null; }
}
function writeSession(key, value) {
  try {
    if (value == null) sessionStorage.removeItem(key);
    else sessionStorage.setItem(key,JSON.stringify(value));
  } catch {}
}
function readPendingRecoveries() {
  const saved = readSession(pendingRecoveryKey);
  if (!saved || typeof saved !== "object" || Array.isArray(saved)) return {};
  return Object.fromEntries(Object.entries(saved).filter(([id,revision]) =>
    validItemId(id) && Number.isSafeInteger(revision) && revision > 0));
}
function readPendingImport() {
  const value = readSession(pendingImportKey);
  if (!validOperationId(value?.id) || !Number.isInteger(value.count) || value.count < 0 || value.count > maxImportFiles) return null;
  const {id, count, entries} = value;
  if (entries !== undefined && (!Array.isArray(entries) || entries.length !== count ||
      !entries.every(n => n === null || Number.isSafeInteger(n) && n >= 0))) return null;
  return {id,count,entries};
}
function readPendingRemovals() {
  const saved = readSession(pendingRemovalKey);
  if (!Array.isArray(saved)) return {};
  const records = [];
  for (const record of saved) {
    if (!validOperationId(record?.id) || !Array.isArray(record.items) || !record.items.length) continue;
    const items = [], outcomes = {}, seen = new Set();
    for (const item of record.items) {
      if (!validItemId(item?.id) || !Number.isSafeInteger(item.revision) || item.revision < 1 || seen.has(item.id)) break;
      const {id, revision, state} = item;
      if (state !== undefined && (typeof state !== "string" || !Object.hasOwn(inventoryStates, state))) break;
      seen.add(id);
      items.push({id, revision, state});
      const row = record.outcomes?.[id];
      if (row?.id === id && finalRemovalResult(row)) outcomes[id] = {id, code:row.code};
    }
    if (items.length === record.items.length) records.push([record.id, {id:record.id, items, outcomes}]);
  }
  return Object.fromEntries(records);
}
// Keep only non-secret selection evidence. A previous client may have saved
// just the ordered IDs. Never restore a display label or address from storage.
const recoveryItem = ({id,revision,generation,state,scoped}) => ({id,revision,generation,state,scoped});
function readPendingUploads() {
  const saved = readSession(pendingUploadKey);
  if (!Array.isArray(saved)) return {};
  const records = saved.filter(record => validOperationId(record?.id) && ["cpa","sub2api"].includes(record.target) &&
    typeof record.configRevision === "string" && !!record.configRevision && Array.isArray(record.items) &&
    record.items.length > 0 && record.items.length <= maxManualUpload && record.items.every(item => validItemId(item?.id) &&
      (item.revision === undefined || Number.isSafeInteger(item.revision) && item.revision > 0) &&
      (item.generation === undefined || Number.isSafeInteger(item.generation) && item.generation > 0) &&
      (item.state === undefined || typeof item.state === "string" && Object.hasOwn(inventoryStates,item.state)) &&
      (item.scoped === undefined || typeof item.scoped === "boolean")) &&
    new Set(record.items.map(item => item.id)).size === record.items.length);
  return Object.fromEntries(records.map(({id,target,configRevision,items}) =>
    [id,{id,target,configRevision,items:items.map(recoveryItem),action:"manual-upload"}]));
}
function readPendingActivation() {
  const record = readSession(pendingActivationKey);
  if (!["available","paused"].includes(record?.state) || !Array.isArray(record.ids) || !record.ids.length ||
      record.ids.length > maxSelection || !record.ids.every(validItemId) || !Array.isArray(record.results)) return null;
  const ids = [...new Set(record.ids)];
  const expected = {ids, state:record.state};
  // Legacy pending selections contain only IDs. Never assign a version to
  // a different position in an invalid or repeated selection.
  if (Array.isArray(record.revisions) && ids.length === record.ids.length && record.revisions.length === ids.length &&
      record.revisions.every(n => Number.isSafeInteger(n) && n > 0)) expected.revisions = record.revisions;
  return {...expected, results:activationResults(expected, record.results)};
}

// Keep the full receipt in memory for recovery. A large closed receipt
// should not rebuild thousands of hidden rows as the stock page changes.
const ActivationReceipt = React.memo(function ActivationReceipt({rows}) {
  const [open, setOpen] = useState(false);
  return <details className="inventory-receipt stock-feedback" onToggle={event => setOpen(event.currentTarget.open)}>
    <summary>查看逐项状态{rows.length > pageSize && "（" + rows.length + " 条）"}</summary>
    {(open || rows.length <= pageSize) && <ul>{rows.map(row =>
      <li key={row.id}><code>{row.id}</code> · {row.observed ? "核对时的状态" : "操作回执"}
        {row.state && " · " + (inventoryStates[row.state] || "状态未知")}{row.code && " · " + reasonText(row.code)}</li>)}</ul>}
  </details>;
});

// The account directory supplies its credential slice here. This preserves
// the existing numbered operations and recovery flow without a second list
// request, selection controller, or table in the unified account view.
export function useInventoryWorkspace({token, onActivity, onConfigure, preferredTarget, recovery: suppliedRecovery, onViewRun, onImported, onOpenImport,
  list: externalList, active = true, blocked = false, isBlocked}) {
  const session = useMemo(() => ({token}), [token]);
  const currentSession = useRef(session);
  currentSession.current = session;
  const inSession = () => currentSession.current === session;
  const owner = useRef(session);
  const ready = owner.current === session;
  const localRecovery = useRef({session, value:{}});
  if (localRecovery.current.session !== session) localRecovery.current = {session, value:{}};
  const recovery = suppliedRecovery || localRecovery.current.value;
  const [page, setPage] = useState(1);
  const [filter, setFilter] = useState(initialFilter);
  const [draft, setDraft] = useState(initialFilter);
  const [filtersOpen, setFiltersOpen] = useState(false);
  const filtersButton = useRef(null);
  const search = useRef(null);
  const [selected, setSelected] = useState(() => new Map(
    [...(recovery.uploadSelection || [])].map(([id,pick]) => [id,{...pick,recheckUpload:true}])
  ));
  const selectedItems = useMemo(() => [...selected.values()], [selected]);
  const [mapSettings, setMapSettings] = useState(false);
  const [changedSelections, setChangedSelections] = useState(0);
  const [notice, setNotice] = useState("");
  const [warning, setWarning] = useState(false);
  const [results, setResults] = useState(null);
  const [unchangedActivation,setUnchangedActivation] = useState(false);
  const [unverified, updateUnverified] = useState(() => Object.hasOwn(recovery,"activation") ? recovery.activation : readPendingActivation());
  function setUnverified(value) {
    if (!inSession()) return;
    recovery.activation = value;
    writeSession(pendingActivationKey, value);
    updateUnverified(value);
  }
  // The dialog can close between a lost recovery response and its readback.
  // Keep only the item ID and the newest revision already seen in this tab.
  const [recoveries, setRecoveries] = useState(() => recovery.local || readPendingRecoveries());
  function rememberRecovery(id, revision) {
    if (!inSession()) return;
    const next = {...(recovery.local || recoveries)};
    if (revision == null) delete next[id];
    else next[id] = Math.max(next[id] || 0,revision);
    recovery.local = next;
    setRecoveries(next);
    writeSession(pendingRecoveryKey, Object.keys(next).length ? next : null);
  }
  const [itemId, setItemId] = useState("");
  const [upload, setUpload] = useState(null);
  const [removal, setRemoval] = useState(null);
  const [pendingRemovals, setPendingRemovals] = useState(() => recovery.removals || readPendingRemovals());
  const removalReturnFocus = useRef(null);
  const [pendingUploads, setPendingUploads] = useState(() => recovery.uploads || readPendingUploads());
  const uploadReturnFocus = useRef(null);
  const failedUploadCheckPage = useRef(null);
  const [importOpen, setImportOpen] = useState(false);
  // Admission must close before React renders the dialog. A sibling account
  // action can otherwise open another modal in the same event turn.
  const openDialog = useRef({session, kind:""});
  const isOpen = () => inSession() && openDialog.current.session === session && !!openDialog.current.kind;
  const initialFiles = useRef([]);
  const [dragging, setDragging] = useState(false);
  const dragDepth = useRef(0);
  const importButton = useRef(null);
  const [returnFocus, setReturnFocus] = useState(null);
  const focusGuard = useRef(null);
  const selectPage = useRef(null);
  const [pendingImport, updatePendingImport] = useState(() => Object.hasOwn(recovery,"importPending") ? recovery.importPending : readPendingImport());
  const importIntent = useRef(pendingImport);
  const notifiedImport = useRef("");
  const pendingBatch = pendingImport?.id || "";
  function setPendingBatch(value) {
    if (!inSession()) return;
    if (value?.count > 0) importIntent.current = value;
    recovery.importPending = value;
    updatePendingImport(value);
    writeSession(pendingImportKey, value);
  }
  const ownedList = useInventoryPage(externalList || !active ? "" : token, "items", {...filter, page, pageSize});
  const list = externalList || ownedList;
  const activity = useRef({action:false, dialog:false, callback:onActivity});
  activity.current.callback = onActivity;
  const [dialogBusy, setDialogBusy] = useState(false);
  const actionActivity = useCallback(value => {
    if (currentSession.current !== session) return;
    activity.current.action = value;
    activity.current.callback?.(value || activity.current.dialog);
  }, [session]);
  const dialogActivity = useCallback(value => {
    if (currentSession.current !== session) return;
    activity.current.dialog = value;
    setDialogBusy(value);
    activity.current.callback?.(value || activity.current.action);
  }, [session]);
  const action = useInventoryAction(session, actionActivity);
  const rows = list.data?.items || [];
  const busy = action.busy || dialogBusy || blocked || !!isBlocked?.();
  const confirmation = upload || removal;
  const confirmationState = useMemo(() => {
    if (!confirmation || confirmation.previous || !ready || !active || !list.fresh || !list.data?.items || confirmation.selectionChanged) return null;
    const picks = new Map(confirmation.selection.map(pick => [pick.id, pick]));
    return checkSelections(picks, list.data, upload ? "upload" : "removal");
  }, [confirmation, upload, ready, active, list.data, list.fresh]);
  const invalidConfirmation = confirmation?.selectionChanged || confirmationState?.changed.length > 0;
  const state = useRef(null);
  state.current = {active, token, session, busy, list, selected, blocked, isBlocked, onOpenImport, confirmation, invalidConfirmation, confirmationState};
  const available = () => ready && state.current.session === session && state.current.active && !!state.current.token &&
    !state.current.blocked && !state.current.isBlocked?.() && !activity.current.action && !activity.current.dialog && !isOpen();
  useLayoutEffect(() => {
    if (owner.current === session) return;
    owner.current = session;
    // A changed login must not inherit dialogs, selected versions or callbacks.
    // Stop only this tab's readback; submitted writes retain their saved receipt.
    action.stopWaiting();
    activity.current.action = false;
    activity.current.dialog = false;
    activity.current.callback?.(false);
    setDialogBusy(false);
    setPage(1); setFilter(initialFilter); setDraft(initialFilter); setFiltersOpen(false);
    setSelected(new Map([...(recovery.uploadSelection || [])].map(([id,pick]) => [id,{...pick,recheckUpload:true}])));
    setMapSettings(false); setChangedSelections(0); setNotice(""); setWarning(false); setResults(null); setUnchangedActivation(false);
    updateUnverified(Object.hasOwn(recovery,"activation") ? recovery.activation : readPendingActivation());
    setRecoveries(recovery.local || readPendingRecoveries());
    setPendingRemovals(recovery.removals || readPendingRemovals());
    setPendingUploads(recovery.uploads || readPendingUploads());
    const restoredImport = Object.hasOwn(recovery,"importPending") ? recovery.importPending : readPendingImport();
    updatePendingImport(restoredImport); importIntent.current = restoredImport; notifiedImport.current = "";
    openDialog.current = {session, kind:""};
    setItemId(""); setUpload(null); setRemoval(null); setImportOpen(false);
    initialFiles.current = []; dragDepth.current = 0; setDragging(false);
    removalReturnFocus.current = null; uploadReturnFocus.current = null; failedUploadCheckPage.current = null;
    focusGuard.current?.cancel(); focusGuard.current = null; setReturnFocus(null);
  }, [session, recovery]);
  useEffect(() => () => activity.current.callback?.(false), []);
  const filtered = Object.values(filter).some(Boolean);
  const advancedCount = [filter.source, filter.state, filter.batchId].filter(Boolean).length;
  const draftChanged = Object.keys(draft).some(key => draft[key].trim() !== filter[key]);
  const total = list.data?.total;
  const paged = page > 1 || total > pageSize;
  const counts = list.data?.counts;
  const inventoryTotal = counts ? Object.values(counts).reduce((sum, count) => sum + count, 0) : null;
  const firstResult = (page - 1) * pageSize + 1;
  const resultRange = rows.length ? `显示 ${firstResult}–${firstResult + rows.length - 1} 条，` : "";
  useEffect(() => {
    // The mounted dialog owns its queue and releases each file on removal or submission.
    initialFiles.current = [];
  }, [importOpen]);
  useEffect(() => {
    if (!externalList && list.fresh && Number.isInteger(total)) setPage(value => Math.min(value, Math.max(1, Math.ceil(total / pageSize))));
  }, [total, list.fresh, externalList]);
  useLayoutEffect(() => {
    if (!ready || !active || !list.fresh || !list.data?.items) return;
    if (invalidConfirmation && !confirmation.selectionChanged) {
      const update = upload ? setUpload : setRemoval;
      update({...confirmation, selectionChanged:true});
    }
    if (!selected.size) return;
    const {changed, updated} = checkSelections(selected, list.data);
    if (!changed.length && !updated.length) return;
    const next = new Map(selected);
    for (const pick of updated) {
      next.set(pick.id, pick);
      if (recovery.uploadSelection?.has(pick.id)) recovery.uploadSelection.set(pick.id, pick);
    }
    for (const id of changed) { next.delete(id); recovery.uploadSelection?.delete(id); }
    if (changed.length) {
      setMapSettings(false);
      setChangedSelections(count => count + changed.length);
    }
    setSelected(next);
  }, [ready, active, list.data, list.fresh, selected, confirmation, upload, invalidConfirmation]);
  // Check the live view again on click. A failed read can invalidate a
  // previously rendered button before React publishes the disabled state.
  function confirmationProblem(kind, intent, target) {
    const current = state.current;
    if (!inSession() || !current.active || current.confirmation !== intent || openDialog.current.kind !== kind || current.invalidConfirmation)
      return "所选凭证状态或版本已变化，请关闭窗口并重新选择。";
    if (!current.list.fresh || !current.confirmationState) return "凭证列表待核实，请等待重新读取后再确认。";
    if (target && !current.confirmationState.compatible.has(target)) return "所选凭证与当前目标不兼容，请更换目标或重新选择。";
    if (current.blocked || current.isBlocked?.()) return "请等待当前操作完成后再确认。";
    return "";
  }
  useEffect(() => {
    if (!ready || !active || !list.fresh || !list.data?.items) { failedUploadCheckPage.current = null; return; }
    // Completing some rows changes selected. Do not immediately refetch the
    // failed siblings until the next local page read or explicit reload.
    if (failedUploadCheckPage.current === list.data) return;
    failedUploadCheckPage.current = null;
    const picks = selectedItems.filter(pick => pick.recheckUpload);
    if (!picks.length) return;
    const rows = new Map((list.data.selection || list.data.items).map(item => [item.id,item]));
    const controller = new AbortController();
    const otherIds = picks.map(pick => pick.id).filter(id => !rows.has(id));
    void readInventoryItems(token, otherIds, controller.signal).then(other => {
      if (controller.signal.aborted || !inSession()) return;
      for (const item of other) rows.set(item.id,item);
      const next = new Map(selected);
      let checked = 0;
      let removed = 0;
      for (const pick of picks) {
        const item = rows.get(pick.id);
        if (!item || item.readError || !recovery.uploadSelection?.has(pick.id)) continue;
        checked++;
        if (item.actions?.upload && !item.removalRequestedAt && !item.removedAt && item.generation === pick.generation && item.state === pick.state) {
          const current = inventorySelectionItem(item);
          next.set(item.id,current);
          recovery.uploadSelection.set(item.id,current);
        } else {
          next.delete(item.id);
          recovery.uploadSelection.delete(item.id);
          removed++;
        }
      }
      if (checked < picks.length) failedUploadCheckPage.current = list.data;
      if (removed) setChangedSelections(count => count + removed);
      if (checked) setSelected(next);
    });
    return () => controller.abort();
  }, [ready,active,list.data,list.fresh,selected,selectedItems,token]);
  function changeFilter(key, value) { setDraft(current => ({...current, [key]: value})); }
  function replaceFilter(next) {
    recovery.uploadSelection = null;
    setFilter(next); setDraft(next);
    setPage(1); setSelected(new Map()); setMapSettings(false); setChangedSelections(0); setResults(null);
  }
  function applyFilter(event) {
    event.preventDefault();
    if (busy) return;
    if (draftChanged) replaceFilter({...draft, q: draft.q.trim(), batchId: draft.batchId.trim()});
    else if (!list.loading) list.reload();
    if (event.currentTarget.querySelector("#stock-filter-options")?.contains(document.activeElement)) filtersButton.current?.focus();
    setFiltersOpen(false);
  }
  function openImport(files = []) {
    if (!available()) return;
    stopDrag();
    importIntent.current = pendingImport;
    // The shared import shell owns admission when supplied. Do not acquire a
    // second modal lock before its account command controller opens that shell.
    if (state.current.onOpenImport) return state.current.onOpenImport(files);
    openDialog.current = {session, kind:"import"};
    initialFiles.current = files; setImportOpen(true);
  }
  function closeImport() {
    if (!inSession() || openDialog.current.kind !== "import") return;
    openDialog.current = {session, kind:""};
    initialFiles.current = []; setImportOpen(false);
  }
  function receiveImport(batch, completedImport, close = closeImport) {
    if (!inSession()) return;
    list.reload();
    // The dialog has already validated coverage. A submitted or recovered
    // import with saved material should become visible even after partial success.
    // Historical lookups and retained tombstones do not move the account view.
    if (importIntent.current?.id === batch.id && importIntent.current.count > 0 && notifiedImport.current !== batch.id &&
        batch.results.some(row => row.status === "saved" || row.status === "duplicate" && row.code?.toLowerCase() !== "removed_grant_retained")) {
      notifiedImport.current = batch.id;
      onImported?.(batch);
    }
    if (!completedImport) return;
    const summary = importSummary(batch.results);
    setWarning(summary.warning); setResults(null); setNotice(summary.message);
    close();
    restoreFocus(importButton.current);
  }
  // Only presentation is embedded. The same importer still owns file parsing,
  // numbered writes and receipt verification; the host supplies its session gate.
  function renderImport({embedded = true, active: paneActive = true, onClose: closeHost, initialFiles: files = [], canAct} = {}) {
    if (!ready) return null;
    const close = () => { if (inSession()) (closeHost || closeImport)(); };
    return <ImportDialog key={token} token={token} embedded={embedded} active={active && paneActive}
      canAct={() => inSession() && state.current.active && (!canAct || canAct())}
      initialFiles={files} pending={pendingImport} onPending={setPendingBatch} onActivity={dialogActivity}
      onReceipt={(batch, complete) => receiveImport(batch, complete, close)} onClose={close}/>;
  }
  function fileDrag(event) {
    return ready && state.current.session === session && state.current.active && !isOpen() && isFileDrag(event);
  }
  function stopDrag() {
    dragDepth.current = 0;
    setDragging(false);
  }
  function dragEnter(event) {
    if (!fileDrag(event)) return;
    event.preventDefault();
    if (!available() || pendingBatch) { event.dataTransfer.dropEffect = "none"; stopDrag(); return; }
    dragDepth.current++;
    setDragging(true);
  }
  function dragOver(event) {
    if (!fileDrag(event)) return;
    event.preventDefault();
    const allowed = available() && !pendingBatch;
    event.dataTransfer.dropEffect = allowed ? "copy" : "none";
    if (!allowed) stopDrag();
  }
  function dragLeave(event) {
    if (!fileDrag(event)) return;
    dragDepth.current = Math.max(0, dragDepth.current - 1);
    if (!dragDepth.current) setDragging(false);
  }
  function drop(event) {
    if (!fileDrag(event)) return;
    event.preventDefault();
    stopDrag();
    if (!available()) { event.dataTransfer.dropEffect = "none"; return; }
    if (pendingBatch) {
      setWarning(true); setNotice("上次导入结果待核实，请先读取原批次回执。");
      return;
    }
    const files = droppedFiles(event);
    if (!files.length) {
      setWarning(true); setNotice("未取得文件，请拖入 JSON 文件或点击导入凭证。");
      return;
    }
    importButton.current?.focus({preventScroll:true});
    openImport(files);
  }
  function toggle(items, check) {
    if (!available() || !state.current.list.fresh) return;
    for (const item of items) {
      recovery.uploadSelection?.delete(item.id);
    }
    setMapSettings(false);
    setChangedSelections(0);
    setSelected(previous => {
      const next = new Map(previous);
      for (const item of items) {
        if (!selectable(item)) continue;
        if (check && !next.has(item.id) && next.size >= maxSelection) continue;
        if (check) next.set(item.id, inventorySelectionItem(item));
        else next.delete(item.id);
      }
      return next;
    });
  }
  const checkable = rows.filter(selectable);
  const unchecked = checkable.filter(item => !selected.has(item.id)).length;
  const allChecked = checkable.length > 0 && !unchecked;
  const partialChecked = unchecked > 0 && unchecked < checkable.length;
  const slots = maxSelection - selected.size;
  useEffect(() => {
    if (selectPage.current) selectPage.current.indeterminate = partialChecked;
  }, [partialChecked, rows.length]);
  const removalRecords = useMemo(() => Object.values(pendingRemovals), [pendingRemovals]);
  const pendingRemovalIds = useMemo(() => {
    const ids = new Set();
    for (const record of removalRecords) {
      for (const item of record.items) if (!record.outcomes[item.id]) ids.add(item.id);
    }
    return ids;
  }, [removalRecords]);
  const uploadRecords = Object.values(pendingUploads);
  const pendingActivationIds = useMemo(() => {
    const ids = new Set(unverified?.ids);
    for (const row of unverified?.results || []) ids.delete(row.id);
    return ids;
  }, [unverified]);
  const {pendingReason, selectionPending, needsMapping, canEnable, canPause,
    canRemove, uploadIneligible, mixedSelection, requiresUpdate} = useMemo(
    () => selectionOptions(selectedItems, selected, recoveries, pendingActivationIds, pendingRemovalIds, mapSettings),
    [selectedItems, selected, recoveries, pendingActivationIds, pendingRemovalIds, mapSettings],
  );
  const batchDisabled = selected.size === 0 || slots < 0 || busy || !list.fresh || selectionPending;
  const uploadLimitReached = selected.size > maxManualUpload;
  function openUpload(event, items = selectedItems, previous = null) {
    if (!available() || !previous && !state.current.list.fresh) return;
    openDialog.current = {session, kind:"upload"};
    stopDrag();
    uploadReturnFocus.current = event?.currentTarget || importButton.current;
    setUpload({selection:items, target:previous?.target || preferredTarget, previous});
  }
  function rememberUpload(id, record) {
    if (!inSession()) return;
    const next = {...(recovery.uploads || pendingUploads)};
    if (record) next[id] = record;
    else delete next[id];
    recovery.uploads = next;
    setPendingUploads(next);
    const saved = Object.values(next).map(({id,target,configRevision,items}) => ({
      id,target,configRevision,items:items.map(recoveryItem),
    }));
    writeSession(pendingUploadKey, saved.length ? saved : null);
  }
  function restoreFocus(trigger) {
    if (!inSession()) return;
    focusGuard.current?.cancel();
    const guard = createRemovalFocusGuard(trigger || importButton.current, () =>
      trigger?.closest("tr")?.querySelector("[data-stock-details]:enabled") || importButton.current);
    focusGuard.current = guard;
    setReturnFocus({guard});
  }
  useEffect(() => () => focusGuard.current?.cancel(), []);
  useEffect(() => {
    if (!returnFocus || importOpen || itemId || upload || removal || busy || !list.fresh) return;
    // Restore after the closed dialog's focus trap has been removed. A frame
    // callback can run before React's passive cleanup and lose the focus again.
    // A receipt can arrive before the refreshed list. Wait for its row actions
    // to settle; the guard yields if the user acts elsewhere while waiting.
    returnFocus.guard?.check(true);
    focusGuard.current = null;
    setReturnFocus(null);
  }, [returnFocus, importOpen, itemId, upload, removal, busy, list.fresh]);
  function closeUpload() {
    if (!inSession() || openDialog.current.kind !== "upload") return;
    openDialog.current = {session, kind:""};
    setUpload(null);
    restoreFocus(uploadReturnFocus.current);
  }
  function openItem(event, id) {
    if (!available()) return;
    openDialog.current = {session, kind:"item"};
    stopDrag();
    removalReturnFocus.current = event?.currentTarget || importButton.current;
    setItemId(id);
  }
  function closeItem() {
    if (!inSession() || openDialog.current.kind !== "item") return;
    openDialog.current = {session, kind:""};
    setItemId(""); restoreFocus(removalReturnFocus.current);
  }
  function removeItem(item) {
    if (!inSession() || openDialog.current.kind !== "item") return;
    openDialog.current = {session, kind:"removal"};
    setItemId(""); setRemoval({selection:[inventorySelectionItem(item)]});
  }
  function openRemoval(event, items = selectedItems, previous = null) {
    if (!available() || !previous && !state.current.list.fresh) return;
    openDialog.current = {session, kind:"removal"};
    stopDrag();
    removalReturnFocus.current = event?.currentTarget || null;
    setRemoval({selection:items, previous});
  }
  function rememberRemoval(id, record) {
    if (!inSession()) return;
    const next = {...(recovery.removals || pendingRemovals)};
    if (record) next[id] = record;
    else delete next[id];
    recovery.removals = next; setPendingRemovals(next);
    const records = Object.values(next).map(({id,items,outcomes}) => ({id,outcomes,items:items.map(({id,revision,state}) => ({id,revision,state}))}));
    writeSession(pendingRemovalKey, records.length ? records : null);
  }
  function closeRemoval(removed, message) {
    if (!inSession() || openDialog.current.kind !== "removal") return;
    openDialog.current = {session, kind:""};
    setRemoval(null);
    if (message) {
      setWarning(false);
      setNotice(message);
      setResults(null);
    }
    const trigger = removalReturnFocus.current;
    restoreFocus(removed && trigger?.closest("tr") ? importButton.current : trigger);
  }
  function refreshAfterAction(items, run) {
    if (!inSession()) return;
    // A target refusal can advance the local revision while returning the
    // same grant to its prior queue state. Re-read these selected rows before
    // allowing a new confirmation, including after a visit to service settings.
    const retryIds = new Set(run?.results.filter(row =>
      row.outcome === "rejected" || (row.state === "not_attempted" && row.code === "not_attempted")
    ).map(row => row.id));
    const next = new Map(selected);
    for (const item of items) {
      recovery.uploadSelection?.delete(item.id);
      if (retryIds.has(item.id) && selected.has(item.id)) {
        const retry = {...selected.get(item.id),recheckUpload:true};
        next.set(item.id,retry);
        (recovery.uploadSelection ||= new Map()).set(item.id,retry);
      } else {
        next.delete(item.id);
      }
    }
    if (items.some(item => selected.has(item.id))) {
      setMapSettings(false);
      setSelected(next);
    }
    list.reload();
  }
  function activate(enabled) {
    if (!available() || state.current.selected !== selected || !state.current.list.fresh || batchDisabled || unverified || (enabled ? !canEnable : !canPause)) return;
    const ids = selectedItems.map(({id,revision,scoped,state}) => ({id,revision,expectedState:state,useTargetSettings:enabled && scoped && mapSettings}));
    const nextState = enabled ? "available" : "paused";
    const expected = {ids:ids.map(item => item.id), revisions:ids.map(item => item.revision), state:nextState, results:[]};
    setNotice(""); setResults(null);
    void action.perform(() => {
      setUnchangedActivation(false);
      setUnverified(expected);
      return inventoryRequest(token, "activation", {method: "POST", body: {ids,enabled}});
    }, response => {
      const receipt = activationResults(expected, response.results, ids);
      if (receipt.length !== ids.length) {
        setUnverified({...expected,results:receipt});
        setWarning(true); setNotice("逐项回执尚未核实，请读取其余凭证的当前状态。");
      } else {
        const summary = activationSummary(expected, receipt);
        setWarning(summary.warning); setNotice(summary.message);
        setUnverified(null); setResults(receipt);
      }
      for (const id of expected.ids) recovery.uploadSelection?.delete(id);
      setSelected(new Map()); list.reload();
    }, problem => {
      setNotice(problem.message); setWarning(true);
      if (!problem.uncertain) setUnverified(null);
      list.reload();
    });
  }
  function stopWaiting() {
    if (!action.stopWaiting()) return;
    setWarning(true);
    setNotice("已结束等待。服务可能仍在处理启用或暂停请求，请核对所选凭证状态。");
  }
  function verifySelection() {
    if (!available() || !unverified || action.isBusy()) return;
    setUnchangedActivation(false);
    void action.perform(signal => readInventoryItems(token, [...pendingActivationIds], signal), rows => {
      const confirmed = new Map(unverified.results.map(row => [row.id,row]));
      const submitted = new Map(unverified.ids.map((id,i) => [id,unverified.revisions?.[i]]));
      let unchanged = 0, older = 0;
      for (const item of rows) {
        if (item.readError) continue;
        // The original POST can still be queued. A GET of the unchanged
        // version must not silently release a pending, conflicting selection.
        const version = submitted.get(item.id);
        if (version && item.revision < version) { older++; continue; }
        if (version === item.revision && item.state !== unverified.state && !item.removalRequestedAt) { unchanged++; continue; }
        const removed = item.removedAt ? "local_removed" : item.removalRequestedAt ? "local_removal_pending" : "";
        confirmed.set(item.id, {id:item.id,state:removed ? "" : item.state,code:removed,observed:true});
      }
      const receipt = unverified.ids.map(id => confirmed.get(id)).filter(Boolean);
      const {message,warning,remaining} = activationSummary(unverified, receipt, true);
      const wait = unchanged ? "仍有 " + unchanged + " 条版本未变，原请求可能稍后生效。请稍后再核对。" : "";
      const stale = older ? "有 " + older + " 条早于提交版本，请检查服务和备份。" : "";
      setNotice(message + wait + stale + (rows.find(item => item.readError)?.readError || "")); setWarning(warning);
      setUnchangedActivation(remaining > 0 && unchanged === remaining);
      setUnverified(remaining ? {...unverified,results:receipt} : null);
      setResults(receipt); refreshAfterAction(rows);
    }, problem => { setWarning(true); setNotice(problem.message); });
  }
  const visibleResults = unverified?.results || results;
  function clearSelection() {
    if (!available()) return;
    recovery.uploadSelection = null;
    setSelected(new Map()); setMapSettings(false); setChangedSelections(0);
  }
  function configureFromDialog(target) {
    if (inSession() && state.current.active) onConfigure?.(target);
  }
  function viewRunFromDialog(operationId, target) {
    if (inSession() && state.current.active) onViewRun?.(operationId, target);
  }
  const feedback = <>      <div className="stock-batch-notes">
        {(slots <= 0 || unchecked > slots) && <p className="stock-batch-note" role="status">本地批量操作每次最多选择 {maxSelection} 条。{slots > 0 ? "还可逐条选择 " + slots + " 条。" : "请分批操作或先取消部分勾选。"}</p>}
        {mixedSelection && <p className="stock-batch-note">要加入或暂停自动补充，请分别选择相应状态的凭证。</p>}
        {(uploadLimitReached || requiresUpdate) && <p className="stock-batch-note">{uploadLimitReached ? "手动上传每次最多选择 " + maxManualUpload + " 条。" : "所选凭证中有授权需要更新，请先取消选择该项再手动上传。"}</p>}
        {uploadIneligible && !requiresUpdate && <p className="stock-batch-note">所选凭证中有材料暂不可上传，请查看凭证详情。</p>}
        {selectionPending && <p className="stock-batch-note">{selectionPending}。</p>}
        {needsMapping && <label className="inventory-mapping"><input type="checkbox" checked={mapSettings} disabled={busy} onChange={event => setMapSettings(event.target.checked)}/>派发时忽略源文件的分组和代理引用，使用目标服务已保存的配置。</label>}
      </div>
      <Notice warning>{changedSelections > 0 && "有 " + changedSelections + " 条凭证状态或版本已变化，已取消勾选。"}</Notice>
      <Notice warning>{list.error && (list.error + (list.data ? " 当前显示上次读取的库存。" : ""))}</Notice>
      <Notice warning={warning}>{action.busy || dialogBusy ? "正在处理所选凭证…" : notice}</Notice>
      {unverified && <div className="stock-recent"><span>{pendingActivationIds.size} 条{unverified.state === "paused" ? "暂停" : "启用"}结果待核实</span>
        {busy && <button type="button" className="selection-text-button" onClick={stopWaiting}>结束等待</button>}
        {unchangedActivation && <button type="button" className="selection-text-button" disabled={busy} onClick={() => {
          setUnchangedActivation(false); setUnverified(null);
          setWarning(true); setNotice("已结束启停核对。原请求仍可能生效，请重新读取库存后再操作。");
          list.reload();
        }}>结束启停核对</button>}
        <button type="button" className="secondary-button stock-verify" disabled={busy} onClick={verifySelection}><RefreshCw size={14} aria-hidden="true"/>核对所选凭证状态</button></div>}
      {Object.keys(recoveries).map(id => <div key={id} className="stock-recent">
        <span>本地恢复待核实 · <bdi title={id}>{id.slice(0,8)}…{id.slice(-4)}</bdi></span>
        <button type="button" className="selection-text-button" disabled={busy} onClick={event => openItem(event,id)}>查看恢复记录</button>
      </div>)}
      {removalRecords.map(record => <div key={record.id} className="stock-recent"><Trash2 size={14} aria-hidden="true"/><span>{record.items.length - Object.keys(record.outcomes).length} 条本地删除结果待核实</span>
        <button type="button" className="selection-text-button" disabled={busy} onClick={event => openRemoval(event,record.items,record)}>查看删除结果</button></div>)}
      {uploadRecords.map(record => <div key={record.id} className="stock-recent">
        <FileText size={14} aria-hidden="true"/><span>{targetName(record.target)} 手动上传回执待核实</span>
        <button type="button" className="selection-text-button" disabled={busy} onClick={event => openUpload(event,record.items,record)}>查看上传回执</button>
      </div>)}
      {visibleResults?.length > 0 && <ActivationReceipt rows={visibleResults}/>}
      {pendingBatch && <div className="stock-recent">
        <FileText size={14} aria-hidden="true"/><span>导入结果待核实</span>
        <button type="button" className="selection-text-button" disabled={busy} onClick={() => openImport()}>核对导入回执</button>
      </div>}
</>;
  const dialogs = ready && <>    {dragging && available() && <div className="stock-drop-overlay" role="status"><span><ListPlus size={24} aria-hidden="true"/>松开文件，查看待导入清单</span></div>}
    {upload && <ManualUploadDialog token={token} selection={upload.selection} confirmationProblem={target => confirmationProblem("upload", upload, target)} initialTarget={upload.target} initialRecord={upload.previous}
      pendingUploads={pendingUploads} onPending={rememberUpload} onActivity={dialogActivity} onClose={closeUpload} onConfigure={configureFromDialog}
      onReceipt={(run,items) => refreshAfterAction(items,run)} onViewRun={onViewRun ? viewRunFromDialog : undefined}/>}
    {itemId && <ItemDialog key={itemId} token={token} id={itemId} onClose={closeItem} onActivity={dialogActivity} onRecovered={() => { if (inSession()) list.reload(); }}
      pendingRevision={recoveries[itemId]} onVerification={rememberRecovery}
      pendingReason={pendingReason(itemId)} onRemove={removeItem}/>}
    {removal && <InventoryRemovalDialog token={token} selection={removal.selection} confirmationProblem={() => confirmationProblem("removal", removal)} previous={removal.previous} onPending={rememberRemoval}
      onActivity={dialogActivity} onClose={closeRemoval} onReceipt={() => refreshAfterAction(removal.selection)}/>}
    {importOpen && <ImportDialog token={token} initialFiles={initialFiles.current} pending={pendingImport}
      onPending={setPendingBatch} onReceipt={receiveImport} onClose={closeImport} onActivity={dialogActivity}/>}
</>;
  function renderWarehouse() {
  return <section className="stock-view" aria-label="库存" onDragEnter={dragEnter} onDragLeave={dragLeave} onDragOver={dragOver} onDrop={drop}>
    <dl className="stock-quantity-cards" aria-label="库存数量">
      {cardGroups.map(([label, states]) => <div key={label}><dt>{label}</dt><dd>{groupCount(counts, states)}</dd></div>)}
    </dl>
    <div className="section-card stock-collection">
      <form className="stock-filter" role="search" aria-label="筛选凭证" onSubmit={applyFilter}>
        <div className="stock-toolbar">
          <div className="stock-find-tools">
            <header className="stock-heading"><h2><span>共享凭证</span>库存</h2>
              <div className="stock-total" role="status">
                {selected.size ? <>
                  <span className="selection-count"><span className="sr-only">跨页</span>已选 <strong>{selected.size}</strong> 条</span>
                  <button type="button" className="selection-text-button" disabled={busy} title="清除选择" onClick={() => {recovery.uploadSelection = null; setSelected(new Map()); setMapSettings(false); setChangedSelections(0);}}><X size={13} aria-hidden="true"/><span className="sr-only">清除选择</span></button>
                </> : inventoryTotal !== null && <span aria-label={"库存总数 " + inventoryTotal}>{inventoryTotal} 条</span>}
              </div>
            </header>
            <div className="stock-filter-bar">
              <div className="stock-query">
                <button type="submit" disabled={busy} aria-label="搜索凭证" title="搜索凭证"><Search size={16} aria-hidden="true"/></button>
                <input ref={search} type="search" aria-label="搜索凭证" value={draft.q} onChange={e => changeFilter("q",e.target.value)} placeholder="邮箱、用户或库存编号" autoComplete="off" maxLength={256}/>
              </div>
              <button ref={filtersButton} type="button" className={"secondary-button stock-more-filters" + (advancedCount ? " filter-active" : "")} title="筛选条件" aria-label={"筛选条件" + (advancedCount ? `（${advancedCount}）` : "")} aria-expanded={filtersOpen} aria-controls="stock-filter-options" onClick={() => setFiltersOpen(open => !open)}><Filter size={15} aria-hidden="true"/><span>筛选条件</span>
                {advancedCount > 0 && <b className="stock-filter-count" aria-hidden="true">{advancedCount}</b>}
              </button>
              {(filtered || draftChanged) && <button type="button" disabled={busy} className="selection-text-button stock-reset" title="重置" onClick={() => { replaceFilter(initialFilter); search.current?.focus(); }}><X size={14} aria-hidden="true"/><span className="sr-only">重置</span></button>}
            </div>
          </div>
          <div className="stock-command-tools">
            <div className="stock-batch-actions bulk-actions account-batch-actions" role="group" aria-label="凭证批量操作">
              <button type="button" className="secondary-button bulk-button" title="手动上传" aria-label="手动上传" disabled={batchDisabled || uploadLimitReached || uploadIneligible} onClick={event => openUpload(event)}><Send size={15} aria-hidden="true"/><span><span className="stock-long-label">手动</span>上传</span></button>
              <button type="button" className="secondary-button bulk-button" title="加入自动补充库存" aria-label="加入自动补充库存" disabled={batchDisabled || !canEnable || !!unverified} onClick={() => activate(true)}><ListPlus size={15} aria-hidden="true"/><span>加入<span className="stock-long-label">自动补充</span>库存</span></button>
              <button type="button" className="secondary-button bulk-button" title="暂停所选" aria-label="暂停所选" disabled={batchDisabled || !canPause || !!unverified} onClick={() => activate(false)}><Pause size={15} aria-hidden="true"/><span>暂停<span className="stock-long-label">所选</span></span></button>
              <button type="button" className="delete-button bulk-button" title="删除所选" aria-label="删除所选" disabled={batchDisabled || !canRemove} onClick={event => openRemoval(event)}><Trash2 size={15} aria-hidden="true"/><span>删除<span className="stock-long-label">所选</span></span></button>
            </div>
            <div className="stock-main-tools">
              <button type="button" className="icon-button stock-reload" title="读取本地状态" aria-label="读取本地状态" aria-busy={list.loading} disabled={busy || list.loading} onClick={list.reload}><RefreshCw size={16} className={list.loading ? "spin" : ""} aria-hidden="true"/></button>
              <button ref={importButton} type="button" className="primary-button" title="导入凭证" aria-label="导入凭证" disabled={busy} onClick={() => openImport()}><ListPlus size={16} aria-hidden="true"/><span>导入<span className="stock-long-label">凭证</span></span></button>
            </div>
          </div>
        </div>
        <div id="stock-filter-options" className="stock-filter-options" hidden={!filtersOpen}>
          <label>来源<select value={draft.source} onChange={e => changeFilter("source",e.target.value)}><option value="">全部来源</option><option value="cpa">CPA</option><option value="sub2api">Sub2API</option></select></label>
          <label>库存状态<span className="stock-filter-caption">全库计数</span><select value={draft.state} onChange={e => changeFilter("state",e.target.value)}>
            <option value="">全部状态{inventoryTotal !== null && `（${inventoryTotal}）`}</option>
            {Object.entries(inventoryStates).map(([key,title]) => <option value={key} key={key}>{title}{counts && `（${counts[key] ?? 0}）`}</option>)}
          </select></label>
          <label>导入批次<input value={draft.batchId} onChange={e => changeFilter("batchId", e.target.value)} placeholder="批次编号" autoComplete="off" spellCheck={false} maxLength={96}/></label>
          <button disabled={busy} className="secondary-button" type="submit"><Filter size={14} aria-hidden="true"/>筛选</button>
          {filtersOpen && counts && <details className="stock-counts"><summary>查看全库状态汇总</summary>
            <dl>{inventoryGroups.map(([label, states]) => <div key={label}><dt>{label}</dt><dd>{groupCount(counts, states)}</dd></div>)}</dl>
            <p>同一凭证可同时计入已使用和待核实等分组。</p>
          </details>}
        </div>
      </form>
      {feedback}
      {rows.length ? <div className="stock-table-wrap"><table className="stock-table" aria-label="凭证库存列表"><thead><tr>
        <th scope="col"><input ref={selectPage} type="checkbox" aria-label="选择本页可操作凭证" checked={allChecked} disabled={busy || !list.fresh || !checkable.length || unchecked > slots} onChange={e => toggle(checkable,e.target.checked)}/></th>
        <th scope="col" className="stock-identity-col">邮箱</th>
        <th scope="col">导入时间</th><th scope="col">上传时间</th><th scope="col" className="stock-problem-col">最近发现问题时间</th>
        <th scope="col" className="stock-inspection-col">自动巡检状态</th><th scope="col" className="stock-state-col">库存状态</th><th scope="col">操作</th>
      </tr></thead><tbody>{rows.map(item => <tr key={item.id} className={selected.has(item.id) ? "is-selected" : undefined}>
        <td className="stock-select-cell"><input type="checkbox" checked={selected.has(item.id)} aria-label={"选择 " + (item.email || item.userId || item.id)} disabled={busy || !list.fresh || !selectable(item) || slots <= 0 && !selected.has(item.id)} onChange={e => toggle([item],e.target.checked)}/></td>
        <td className="stock-identity">
          <strong dir="auto">{item.email || "—"}</strong>
        </td>
        <td className="stock-time stock-imported" data-label="导入时间"><InventoryTime timeZone={list.timeZone} value={item.importedAt}/></td>
        <td className="stock-time stock-uploaded" data-label="上传时间"><InventoryTime timeZone={list.timeZone} value={item.uploadedAt} source={item.uploadTimeSource}/></td>
        <td className="stock-time stock-problem" data-label="最近发现问题时间"><InventoryTime timeZone={list.timeZone} value={item.autoInspection?.lastProblemAt}/></td>
        <td className="stock-inspection" data-label="自动巡检状态"><InspectionState inspection={item.autoInspection}/></td>
        <td className="stock-state"><InventoryStateBadge state={item.state} item={item}/>{recoveries[item.id] && <small>本地恢复待核实</small>}{item.target && <small>使用目标 · {targetName(item.target)}</small>}</td>
        <td className="stock-row-action"><StockRowActions item={item} busy={busy} fresh={list.fresh}
          pendingReason={pendingReason(item.id)}
          onUpload={event => openUpload(event,[inventorySelectionItem(item)])} onRemove={event => openRemoval(event,[inventorySelectionItem(item)])}
          onDetails={event => openItem(event,item.id)}/></td>
      </tr>)}</tbody></table></div> : <StockEmpty filtered={filtered} list={list}/>}
      {(paged || filtered && rows.length > 0) && <div className="stock-pagination">
        <span aria-live="polite">{list.error ? "本页结果待核实" : Number.isInteger(total) ? resultRange + "共 " + total + " 条" : "正在核对条数"}</span>
        {paged && <Pager page={page} total={list.fresh ? total : undefined} pageSize={pageSize} onPage={setPage} disabled={busy || list.loading}/>}
      </div>}
    </div>
    {dialogs}
  </section>;
  }
  return {
    list, rows, selected, selectedItems, setSelected, toggle, clearSelection, checkable,
    selectedCount:selected.size, allChecked, partialChecked, slots, fresh:ready && active && list.fresh,
    busy, isBusy:() => activity.current.action || activity.current.dialog, isOpen,
    batchDisabled:!ready || !active || batchDisabled, canEnable, canPause, canRemove, uploadIneligible, uploadLimitReached,
    needsMapping, mapSettings, setMapSettings, selectionPending, pendingReason,
    unverified, changedSelections, notice, warning, recoveries, pendingUploads, pendingImport,
    openImport, renderImport, openUpload, openItem, openRemoval, activate, importButton,
    dragHandlers:{onDragEnter:dragEnter, onDragLeave:dragLeave, onDragOver:dragOver, onDrop:drop},
    dragging, feedback, dialogs, renderWarehouse,
  };
}

export function InventoryWarehouse(props) {
  return useInventoryWorkspace(props).renderWarehouse();
}
