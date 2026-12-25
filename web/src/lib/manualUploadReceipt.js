import { inventoryRequest, inventoryStates, inventoryTime, knownInventoryReason, matchesRun, readInventoryReceipt, runFinished, runInProgress, validItemId, validSub2AccountId } from "./inventory.js";
import { createPollingTask } from "./polling.js";

export const maxManualUpload = 100;
const positive = value => Number.isSafeInteger(value) && value > 0;
const savedStates = new Set(["accepted","verified","quota_pending"]);
const acceptedCodes = new Set(["remote_accepted","remote_binding_confirmed"]);
const refusalStatuses = {
  management_unauthorized:[401], management_forbidden:[403], management_locked:[423],
  upload_rejected:[200,400,422,429], upload_bad_request:[400], upload_unprocessable:[422], upload_rate_limited:[429],
};
const rejectedCodes = new Set(Object.keys(refusalStatuses));
const validOperation = id => typeof id === "string" && /^[A-Za-z0-9_-]{8,96}$/.test(id);

function consistentRefusal(row, target) {
  const status = row.httpStatus ?? 0;
  return ["dispatching","unconfirmed","upload_failed","available","paused","pending","needs_update"].includes(row.state) &&
    rejectedCodes.has(row.code) && (status === 0 || refusalStatuses[row.code].includes(status)) &&
    (target !== "cpa" || row.code.startsWith("management_") || row.code === "upload_rejected" && status === 0);
}
// The shared inventory dictionary also contains successes for imports,
// automatic plans, health checks and cleanup. None can settle a manual run.
const manualRunCodes = new Set([...rejectedCodes,
  "started","running","interrupted_check_receipts","manual_upload_complete","manual_upload_partial",
  "paused","run_timeout","revision_changed","policy_unreadable","inventory_unavailable","inventory_not_found",
  "inventory_conflict","material_missing","material_unreadable","local_write_failed","run_write_failed",
  "local_commit_pending","account_busy","account_guard_blocked","remote_exists","identity_conflict",
  "material_invalid","incompatible_material","dispatch_identity_mismatch","authorization_expired",
  "quality_settings_unavailable","quality_probe_http_402","quality_gate_blocked","cpa_filename_conflict",
  "observation_failed","range_incomplete","upload_unsent","upload_result_unknown"]);
const saved = row => row.outcome === "saved";

export function validUploadSelection(item) {
  return validItemId(item?.id) && positive(item.revision) && positive(item.generation) &&
    typeof item.state === "string" && Object.hasOwn(inventoryStates,item.state) && typeof item.scoped === "boolean";
}

function matchesSelection(pick, row, item) {
  return pick?.id === row.id && positive(pick.revision) && typeof pick.useTargetSettings === "boolean" &&
    (pick.expectedState === undefined || typeof pick.expectedState === "string" && Object.hasOwn(inventoryStates,pick.expectedState)) &&
    (!item || validUploadSelection(item) && item.id === pick.id && item.revision === pick.revision &&
      item.scoped === pick.useTargetSettings && item.state === pick.expectedState);
}

// A manager can confirm a save before its local projection is repaired. A
// later CPA health or quota check is separate from that delivery result.
export function consistentSave(row, target) {
  if (row.httpStatus !== undefined && row.httpStatus !== 0 && row.httpStatus !== 200) return false;
  if (typeof row.remoteId !== "string" || !row.remoteId || target === "sub2api" && !validSub2AccountId(row.remoteId)) return false;
  switch (row.state) {
    case "accepted": case "dispatching": case "unconfirmed": return acceptedCodes.has(row.code);
    case "verified": return target === "cpa" && row.code === "remote_verified";
    case "quota_pending": return target === "cpa" && row.code === "remote_quota_pending";
    default: return false;
  }
}

// A manual selection is fixed at admission. A claim is appended only after
// the item has been acquired, so a preflight refusal can have no claim.
export function consistentManualReceipt(run, items, prior) {
  if (run?.action !== "manual-upload" || !validOperation(run.operationId) || !["cpa","sub2api"].includes(run.target)) return false;
  const {results, selections, claims = [], planned, dispatched, accepted, pending, remaining, code} = run;
  if (!manualRunCodes.has(code) || run.inspectionCode !== undefined && !knownInventoryReason(run.inspectionCode) ||
      !positive(planned) || planned > maxManualUpload || !Array.isArray(results) || results.length !== planned ||
      !Array.isArray(selections) || selections.length !== planned || !Array.isArray(claims) || claims.length > planned ||
      items !== undefined && (!Array.isArray(items) || items.length !== planned) ||
      !Number.isInteger(dispatched) || dispatched < 0 || dispatched > planned ||
      !Number.isInteger(accepted) || accepted < 0 || accepted > dispatched ||
      !Number.isInteger(pending) || pending < 0 || pending > planned ||
      !Number.isInteger(remaining) || remaining < 0 || remaining > planned - dispatched) return false;
  const running = runInProgress(run);
  const interrupted = code === "interrupted_check_receipts";
  if (run.finishedAt !== undefined && (running || !inventoryTime(run.finishedAt))) return false;
  if (!running && !interrupted && (run.finishedAt === undefined || remaining !== planned - dispatched)) return false;
  if (code === "manual_upload_complete" && accepted !== planned ||
      accepted === planned && (code === "manual_upload_partial" || code === "upload_unsent" || code === "upload_result_unknown" || rejectedCodes.has(code))) return false;
  if (prior?.selections?.some((old,i) => old.id !== selections[i]?.id || old.revision !== selections[i].revision ||
      old.useTargetSettings !== selections[i].useTargetSettings || old.expectedState !== selections[i].expectedState) ||
      prior?.claims?.some((old,i) => old.id !== claims[i]?.id || old.generation !== claims[i].generation ||
        old.operationId !== claims[i].operationId)) return false;
  const ids = new Set(), operations = new Set([run.operationId]);
  let claimed = 0, confirmed = 0, rejected = 0, unknown = 0, awaitingHealth = 0;
  for (const [index,row] of results.entries()) {
    const item = items?.[index];
    if (!validItemId(row?.id) || ids.has(row.id) || items && !item || !matchesSelection(selections[index],row,item) ||
        typeof row.state !== "string" || !row.state || !knownInventoryReason(row.code)) return false;
    ids.add(row.id);
    const old = prior?.results[index];
    if (old && (old.id !== row.id || old.operationId && old.operationId !== row.operationId ||
        saved(old) && (!saved(row) || old.remoteId !== row.remoteId))) return false;
    if (row.operationId !== undefined) {
      if (!validOperation(row.operationId) || operations.has(row.operationId)) return false;
      operations.add(row.operationId);
    }
    const claim = claims[claimed];
    if (claim?.id === row.id) {
      if (!row.operationId || row.operationId !== claim.operationId || !positive(claim.generation) ||
          item && item.generation !== claim.generation) return false;
      claimed++;
    } else if (row.outcome !== "not_sent") return false;
    if (saved(row)) {
      if (!consistentSave(row,run.target)) return false;
      confirmed++;
      if (row.state !== "verified") awaitingHealth++;
      continue;
    }
    const reason = row.code.toLowerCase();
    if (savedStates.has(row.state) || acceptedCodes.has(reason) || reason === "remote_verified" ||
        reason === "remote_quota_pending" || reason === "manual_upload_complete" || row.remoteId) return false;
    switch (row.outcome) {
      case "rejected":
        if (!consistentRefusal(row,run.target)) return false;
        rejected++;
        break;
      case "not_sent":
        if (["upload_unknown","dispatching"].includes(row.state) || reason === "upload_result_unknown") return false;
        break;
      case "unknown":
        unknown++;
        break;
      default:
        // The intent is committed while the request is still in flight.
        if (row.outcome !== undefined || code !== "started" || row.state !== "dispatching" || reason !== "upload_intent") return false;
    }
  }
  // An interrupted before-send intent can be pending without a confirmed dispatch.
  const delivered = confirmed + rejected;
  return claimed === claims.length && confirmed === accepted && dispatched >= delivered && dispatched <= delivered + unknown &&
    pending === awaitingHealth + unknown;
}

export function manualRunEnded(run) {
  return run.code === "interrupted_check_receipts" || runFinished(run);
}

const stages = [
  ["selection_check", "正在复核所选凭证"],
  ["claimed", "已领取凭证，正在准备上传"],
  ["quality_probe_started", "正在进行上传前模型检查"],
  ["quality_probe_passed", "模型检查已通过，正在准备上传"],
  ["quality_probe_degraded_allowed", "模型检查结果降级，当前策略允许继续上传"],
  ["quality_probe_failed_allowed", "模型检查未通过，当前策略允许继续上传"],
  ["upload_intent", "已准备上传，正在等待目标保存回执"],
];

export function manualUploadProgress(run) {
  const rows = run.results;
  const savedIds = rows.filter(saved).map(row => row.id);
  // Unvisited rows are initialized as not_sent. That placeholder is not a
  // delivery result while the batch still owns its operation lease.
  const index = rows.findIndex(row => ["checking", "claimed", "dispatching"].includes(row.state) ||
    (row.state === "not_attempted" && row.code === "not_attempted"));
  if (index < 0) {
    const description = savedIds.length && run.target === "cpa"
      ? "正在核实 CPA 中已保存凭证的健康状态和剩余额度" : "正在整理逐条上传回执";
    return {savedIds, index:rows.length, step:0, description};
  }
  const row = rows[index];
  const step = stages.findIndex(([code]) => code === row.code.toLowerCase()) + 1;
  return {savedIds, index, step, description:step ? stages[step-1][1] : "正在处理所选凭证"};
}

const missingReceipt = "尚未取得与本次上传匹配的回执，可按原操作编号再次核对。";
const incompleteReceipt = "逐条回执尚不完整，可按原操作编号再次核对。";
const unreadableReceipt = "暂时无法读取本地上传回执，可按原操作编号再次核对。";

export async function waitForManualUpload(token, expected, {body, signal, evidence, onProgress, previous, previousReceipt}) {
  let timer, deadline, poll, abort;
  let closed = false;
  try {
    return await new Promise((resolve, reject) => {
      let misses = 0;
      const uncertain = message => Object.assign(new Error(message), {uncertain:true});
      function finish(run, error) {
        if (closed) return;
        closed = true;
        if (error) reject(error);
        else resolve(run);
      }
      function receive(run) {
        if (closed || signal.aborted) return;
        if (!matchesRun(run, expected)) return missingReceipt;
        if (!consistentManualReceipt(run, expected.items, previousReceipt || evidence.current)) return incompleteReceipt;
        if (manualRunEnded(run)) {
          finish(run);
          return;
        }
        if (previousReceipt || !runInProgress(run)) return incompleteReceipt;
        const next = manualUploadProgress(run);
        if (previous && (next.index < previous.index || next.index === previous.index && next.step < previous.step)) return incompleteReceipt;
        // A claim may arrive after the item already shows “claimed”.
        // Keep its generation even when there is no visible update.
        const {results,claims,selections} = run;
        evidence.current = {results,claims,selections};
        if (previous && next.index === previous.index && next.step === previous.step && next.savedIds.length === previous.savedIds.length) return;
        previous = next;
        onProgress(next);
      }
      function missed(message) {
        if (++misses >= 3) finish(null, uncertain(message));
      }
      function startReading() {
        if (poll || closed || signal.aborted) return;
        window.clearTimeout(timer);
        poll = createPollingTask({
          intervalMs:1500, maxIntervalMs:2500,
          request: async readSignal => {
            try { return await readInventoryReceipt(token, expected, readSignal); }
            catch (error) { if (error.status !== 404) throw error; }
          },
          onData(run) {
            const problem = receive(run);
            if (problem) missed(problem);
            else misses = 0;
          },
          onError(error, source) {
            const refused = error.status >= 400 && error.status < 500 && ![408,425,429].includes(error.status);
            if (source === "availability") finish(null, uncertain("浏览器已离线，联网后可按原操作编号再次核对。"));
            else if (refused) finish(null, uncertain(error.message + " 可按原操作编号再次核对。"));
            else missed(unreadableReceipt);
          },
        });
      }
      abort = () => finish(null, signal.reason);
      if (signal.aborted) { abort(); return; }
      signal.addEventListener("abort", abort, {once:true});
      // The server's upload run is limited to ten minutes. Leave time for its
      // last local commit, then release the view even for a stale running file.
      deadline = window.setTimeout(() => finish(null, uncertain("本次等待已超时，可按原操作编号继续核对上传回执。")), 11 * 60 * 1000);
      if (body) {
        // A slow write or a lost response can settle from the same local
        // journal. Only its GETs may be cancelled when the user leaves.
        timer = window.setTimeout(startReading, 1200);
        inventoryRequest(token, "targets/" + expected.target + "/manual-upload", {method:"POST", body}).then(run => {
          receive(run);
          startReading();
        }, error => {
          if (!error.uncertain && !previous) finish(null, error);
          else startReading();
        });
      } else {
        startReading();
      }
    });
  } finally {
    closed = true;
    window.clearTimeout(timer);
    window.clearTimeout(deadline);
    poll?.stop();
    signal.removeEventListener("abort", abort);
  }
}
