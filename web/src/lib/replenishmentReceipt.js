import { accountDeliveryBinding, codeText, inventoryTime, isAccountWaitEnd, runInProgress, terminalAccountPreparation, uncertainCleanupReceipt, validItemId, validSub2AccountId } from "./inventory.js";
import { consistentSave } from "./manualUploadReceipt.js";

const accountStops = {
  quality_gate_blocked:"上传前质量检查未通过", quality_probe_blocked:"上传前质量检查未通过",
  quality_probe_http_402:"上传前模型检查返回 HTTP 402", quality_settings_unavailable:"上传质量策略不可读",
  remote_exists:"远端已有相同身份", identity_conflict:"身份冲突",
  material_invalid:"授权材料无效", account_guard_blocked:"账号操作受阻",
  account_authorization_unconfirmed:"无法确认是本次登录的新授权，该账号未上传。请核对登录结果。",
};
export const isAccountUploadStop = code => Object.hasOwn(accountStops,codeText(code));
const stopReason = d => isAccountUploadStop(d?.code) ? accountStops[d.code] : "";
const validDestination = (target,id) => typeof id === "string" && id.trim() && (target === "cpa" || target === "sub2api" && validSub2AccountId(id));
const successfulHTTP = row => row.httpStatus === undefined || row.httpStatus === 0 || row.httpStatus === 200;
function insideRun(run,time) {
  const at = inventoryTime(time), start = inventoryTime(run.at);
  return Boolean(at && (run.at === undefined || start && start <= at) && (run.finishedAt === undefined || at <= inventoryTime(run.finishedAt)));
}

// A login may have persisted even though no upload was sent. Keep the
// original response separate from a later, independently timed confirmation.
export function accountUploadStop(run,a) {
  const d = a?.delivery, reason = stopReason(d);
  if (!reason) return null;
  if (!accountDeliveryBinding(run,a) || !terminalAccountPreparation(a) || a.authorizationSaved !== true || a.transferPending ||
      d.outcome !== "not_sent" || d.uploadedAt !== undefined || d.confirmedAt !== undefined || d.confirmedRemoteId !== undefined ||
      d.remoteId !== undefined && !d.digest || a.readbackAt !== undefined || a.readbackRemoteId !== undefined || a.readbackCode !== undefined)
    return {label:"原上传结果待核实", conflict:true};
  if (d.code === "account_authorization_unconfirmed") return {label:reason};
  return {label:"登录授权已保存，" + reason + "，该账号未上传。"};
}

export function originalAccountSave(run,d) {
  return d.outcome === "saved" && d.code === "remote_accepted" &&
    successfulHTTP(d) && validDestination(run.target,d.remoteId) && insideRun(run,d.uploadedAt) &&
    d.confirmedAt === undefined && d.confirmedRemoteId === undefined;
}

function laterAccountSave(run,a) {
  const d = a.delivery;
  return ["unknown","dispatching"].includes(d.outcome) && !d.uploadedAt && insideRun(run,d.confirmedAt) &&
    validDestination(run.target,d.confirmedRemoteId) && (!d.remoteId || d.remoteId === d.confirmedRemoteId) &&
    a.readbackCode === "remote_binding_confirmed" && inventoryTime(a.readbackAt) === inventoryTime(d.confirmedAt) &&
    a.readbackRemoteId === d.confirmedRemoteId;
}

const replenishing = run => ["execute","automatic","auto-maintain"].includes(run.action);
const reportsSave = row => row?.outcome === "saved" || ["accepted","verified","quota_pending"].includes(row?.state) ||
  ["remote_accepted","remote_verified","remote_binding_confirmed","remote_quota_pending"].includes(row?.code);

function matchesClaim(row,claim) {
  return validItemId(claim?.id) && row?.id === claim.id && Number.isSafeInteger(claim.generation) && claim.generation > 0 &&
    typeof claim.operationId === "string" && /^[A-Za-z0-9_-]{8,96}$/.test(claim.operationId) && row.operationId === claim.operationId;
}

export function conflictingUploadSave(run,row,index) {
  if (!replenishing(run) || !reportsSave(row)) return false;
  return row.outcome !== "saved" || !consistentSave(row,run.target) || !validDestination(run.target,row.remoteId) ||
    !Array.isArray(run.claims) || !matchesClaim(row,run.claims[index]);
}

// Advance entries mirror a subset of the deliveries. Their position in that
// subset does not identify the original account or credential operation.
export function conflictingAdvanceSave(run,row) {
  if (!reportsSave(row)) return false;
  if (row.source === "account") {
    const a = Array.isArray(run.accountAttempts) && run.accountAttempts.find(a => a?.childId === row.operationId);
    if (!accountDeliveryBinding(run,a) || row.id !== a.delivery.sourceId || row.accountId !== a.delivery.accountId ||
        row.jobId !== a.jobId || row.email !== a.delivery.email || row.outcome !== a.delivery.outcome) return true;
    return row.outcome === "saved" ? !originalAccountSave(run,a.delivery) || row.remoteId !== a.delivery.remoteId
      : !laterAccountSave(run,a) || row.remoteId !== a.delivery.confirmedRemoteId;
  }
  if (row.source !== undefined && row.source !== "credentials" || !Array.isArray(run.results)) return true;
  const i = run.results.findIndex(result => result?.operationId === row.operationId);
  const result = run.results[i];
  return result?.outcome !== "saved" || result.remoteId !== row.remoteId ||
    conflictingUploadSave(run,result,i) || conflictingUploadSave(run,row,i);
}

// Only account deliveries and credential claims own uploads. Advance
// reservations and observations of these same operations add no saves.
function consistentReplenishment(run) {
  const {accountAttempts = [],claims = [],results = [],uploadReadback:check} = run;
  if (!Array.isArray(accountAttempts) || !Array.isArray(claims) || !Array.isArray(results) || claims.length !== results.length) return false;
  const owners = new Set([run.operationId]), items = new Set(), saved = new Set();
  const stage = run.replenishStage || run;
  let sent = 0, checked = false, confirmed = false;
  // A bounded read can end the round without confirming the last send.
  // It consumes one dispatch, not a save, and leaves earlier receipts intact.
  function unresolved(code,readCode,at) {
    // An account records a failed read on its own attempt. A credential
    // read error is also recorded on the stage and must agree with it.
    return run.pending > 0 && stage.pending > 0 && stage.code === code && insideRun(run,at) &&
      (readCode === code || codeText(readCode).trim() && !reportsSave({code:readCode}) &&
        (code === "account_upload_unknown" || readCode === stage.inspectionCode));
  }
  function remember(id) {
    if (saved.has(id)) return false;
    saved.add(id);
    return true;
  }
  for (const a of accountAttempts) {
    if (!accountDeliveryBinding(run,a) || owners.has(a.childId) || !terminalAccountPreparation(a) || a.transferPending ||
        accountUploadStop(run,a)?.conflict) return false;
    owners.add(a.childId);
    const d = a.delivery;
    if (d.outcome === "not_sent") continue;
    if (a.authorizationSaved !== true) return false;
    sent++;
    if (d.outcome === "rejected") continue;
    if (a === accountAttempts.at(-1) && d.outcome === "unknown" && d.code === "account_upload_unknown" &&
        d.uploadedAt === undefined && d.confirmedAt === undefined && d.confirmedRemoteId === undefined &&
        a.readbackRemoteId === undefined && unresolved(d.code,a.readbackCode,a.readbackAt)) continue;
    const later = laterAccountSave(run,a);
    if (later) confirmed = true;
    const id = originalAccountSave(run,d) ? d.remoteId : later ? d.confirmedRemoteId : "";
    if (!id || !remember(id)) return false;
  }
  for (const [i,c] of claims.entries()) {
    const row = results[i];
    if (!matchesClaim(row,c) || items.has(c.id) || owners.has(c.operationId)) return false;
    owners.add(c.operationId);
    items.add(c.id);
    if (reportsSave(row)) {
      if (conflictingUploadSave(run,row,i) || !remember(row.remoteId)) return false;
    } else if (row.outcome === "unknown") {
      if (i !== claims.length-1 || !["upload_unknown","dispatching","unconfirmed"].includes(row.state) ||
          !["upload_result_unknown","interrupted_check_receipts",""].includes(row.code) || row.remoteId ||
          check?.id !== c.id || check.generation !== c.generation || check.operationId !== c.operationId) return false;
      if (check.code === "remote_binding_confirmed") {
        if (!insideRun(run,check.checkedAt) || !successfulHTTP(check) ||
            !validDestination(run.target,check.remoteId) || !remember(check.remoteId)) return false;
        confirmed = true;
      } else if (row.code !== "upload_result_unknown" || check.remoteId !== undefined ||
          !unresolved(row.code,check.code,check.checkedAt)) return false;
      checked = true;
    } else if (row.outcome === "not_sent") continue;
    else if (row.outcome !== "rejected") return false;
    sent++;
  }
  return (check === undefined || checked) && [run,run.replenishStage].every(stage => !stage ||
    (stage.code !== "remote_binding_confirmed" || confirmed) &&
    (!["saved_waiting_quota_reading","count_satisfied_pending_visibility"].includes(stage.code) || saved.size > 0) &&
    (stage.pending === undefined || Number.isSafeInteger(stage.pending) && stage.pending >= 0) &&
    (stage.accepted === undefined ? !saved.size : stage.accepted === saved.size) &&
    (stage.dispatched === undefined ? !sent : stage.dispatched === sent));
}

// A pending counter alone can belong to an older operation or a health
// check. Only the original delivery or local commit can keep this write open.
export function pendingReplenishmentReason(run) {
  if (!replenishing(run) || runInProgress(run) || isAccountWaitEnd(run.code)) return "";
  const stage = run.replenishStage;
  if ([run.code,run.inspectionCode,stage?.code,stage?.inspectionCode].includes("local_commit_pending")) return "local_commit_pending";
  const code = stage?.code || run.code;
  return ["upload_result_unknown","account_upload_unknown","account_preparation_review"].includes(code) ? code : "";
}

export function replenishmentEvidence(run) {
  if (!replenishing(run) || runInProgress(run) || isAccountWaitEnd(run.code)) return null;
  const attempts = Array.isArray(run.accountAttempts) ? run.accountAttempts : [];
  const blocked = attempts.find(a => a?.delivery?.code === "account_authorization_unconfirmed") || attempts.find(a => stopReason(a?.delivery));
  const bound = [run,run.replenishStage].some(stage => stage && (stage.accepted > 0 ||
    ["remote_binding_confirmed","saved_waiting_quota_reading","count_satisfied_pending_visibility"].includes(stage.code))) ||
    attempts.some(a => a?.delivery?.outcome === "saved" || a?.delivery?.confirmedAt || a?.readbackCode === "remote_binding_confirmed") ||
    run.uploadReadback?.code === "remote_binding_confirmed" || Array.isArray(run.results) && run.results.some(reportsSave);
  const conflict = run.replenishmentConflict || uncertainCleanupReceipt(run) || uncertainCleanupReceipt(run.replenishStage) ||
    (blocked || bound) && !consistentReplenishment(run) ||
    Array.isArray(run.advanceUploads) && run.advanceUploads.some(row => conflictingAdvanceSave(run,row));
  return conflict || blocked || bound ? {blocked,conflict} : null;
}
