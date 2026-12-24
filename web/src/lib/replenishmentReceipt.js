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
const validDestination = (target,id) => typeof id === "string" && id.trim() && (target !== "sub2api" || validSub2AccountId(id));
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
  return d.outcome === "saved" && (d.code === undefined || d.code === "remote_accepted") &&
    successfulHTTP(d) && validDestination(run.target,d.remoteId) && insideRun(run,d.uploadedAt) &&
    d.confirmedAt === undefined && d.confirmedRemoteId === undefined;
}

function laterAccountSave(run,a) {
  const d = a.delivery;
  return ["unknown","dispatching"].includes(d.outcome) && !d.uploadedAt && insideRun(run,d.confirmedAt) &&
    validDestination(run.target,d.confirmedRemoteId) && (!d.remoteId || d.remoteId === d.confirmedRemoteId) &&
    (a.readbackCode === undefined && a.readbackAt === undefined && a.readbackRemoteId === undefined ||
      a.readbackCode === "remote_binding_confirmed" && inventoryTime(a.readbackAt) === inventoryTime(d.confirmedAt) &&
      a.readbackRemoteId === d.confirmedRemoteId);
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
  const claim = run.claims?.[index];
  // Compact histories could retain remote_accepted when the displayed
  // health state changed. A claim-bearing reply uses the precise wire code.
  const compact = run.claims === undefined && row.operationId === undefined;
  const oldQuota = compact && row.state === "quota_pending" && row.code === "remote_accepted" &&
    successfulHTTP(row) && row.remoteId === undefined;
  return row.outcome !== undefined && row.outcome !== "saved" || !oldQuota && !consistentSave(row,run.target) ||
    !compact && run.target !== "cpa" && ["verified","quota_pending"].includes(row.state) ||
    run.claims !== undefined && (!matchesClaim(row,claim) || !validDestination(run.target,row.remoteId));
}

// Only account deliveries and credential claims own uploads. Advance
// reservations and observations of these same operations add no saves.
function consistentReplenishment(run) {
  const {accountAttempts = [],claims = [],results = [],uploadReadback:check} = run;
  if (!Array.isArray(accountAttempts) || !Array.isArray(claims) || !Array.isArray(results) || claims.length !== results.length) return false;
  const owners = new Set([run.operationId]), items = new Set(), saved = new Set();
  const stage = run.replenishStage || run;
  let sent = 0, checked = false;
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
    const id = originalAccountSave(run,d) ? d.remoteId : laterAccountSave(run,a) ? d.confirmedRemoteId : "";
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
      } else if (row.code !== "upload_result_unknown" || check.remoteId !== undefined ||
          !unresolved(row.code,check.code,check.checkedAt)) return false;
      checked = true;
    } else if (row.outcome === "not_sent") continue;
    else if (row.outcome !== "rejected") return false;
    sent++;
  }
  return (check === undefined || checked) && [run,run.replenishStage].every(stage => !stage ||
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
  const bound = attempts.some(a => a?.delivery?.outcome === "saved" || a?.delivery?.confirmedAt) ||
    run.claims?.length && Array.isArray(run.results) && run.results.some(reportsSave);
  const conflict = run.replenishmentConflict || uncertainCleanupReceipt(run) || uncertainCleanupReceipt(run.replenishStage) ||
    (blocked || bound ? !consistentReplenishment(run) :
    Array.isArray(run.results) && run.results.some((row,i) => conflictingUploadSave(run,row,i)));
  return conflict || blocked || bound ? {blocked,conflict} : null;
}
