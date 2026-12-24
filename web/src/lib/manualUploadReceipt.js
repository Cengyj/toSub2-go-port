import { inventoryRequest, inventoryStates, inventoryTime, knownInventoryReason, matchesRun, readInventoryReceipt, runFinished, runInProgress, validItemId, validSub2AccountId } from "./inventory.js";
import { createPollingTask } from "./polling.js";

export const maxManualUpload = 100;
const positive = value => Number.isSafeInteger(value) && value > 0;
const savedStates = new Set(["accepted","verified","quota_pending"]);
const acceptedCodes = new Set(["remote_accepted","remote_binding_confirmed"]);
const rejectedCodes = new Set(["management_unauthorized","management_forbidden","management_locked","management_denied",
  "upload_rejected","upload_bad_request","upload_unprocessable","upload_rate_limited"]);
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
const saved = row => row.outcome === "saved" || (!row.outcome && savedStates.has(row.state));

function matchesSelection(pick, row, item) {
  return pick?.id === row.id && positive(pick.revision) &&
    (item?.revision === undefined || item.revision === pick.revision) &&
    (pick.useTargetSettings === undefined || typeof pick.useTargetSettings === "boolean") &&
    (item?.scoped === undefined || item.scoped === (pick.useTargetSettings ?? false)) &&
    (pick.expectedState === undefined || typeof pick.expectedState === "string" && Object.hasOwn(inventoryStates,pick.expectedState) &&
      (item?.state === undefined || item.state === pick.expectedState));
}

// A manager can confirm a save before its local projection is repaired. A
// later CPA health or quota check is separate from that delivery result.
export function consistentSave(row, target) {
  if (row.httpStatus !== undefined && row.httpStatus !== 0 && row.httpStatus !== 200) return false;
  if (row.remoteId !== undefined && (typeof row.remoteId !== "string" || !row.remoteId ||
      target === "sub2api" && !validSub2AccountId(row.remoteId))) return false;
  switch (row.state) {
    case "accepted": case "dispatching": case "unconfirmed": return acceptedCodes.has(row.code);
    case "verified": return row.code === "remote_verified";
    case "quota_pending": return row.code === "remote_quota_pending";
    default: return false;
  }
}

// Current journals bind every selection and every claimed upload to a child
// operation. Older receipts and restored tabs may only have ordered item IDs.
// Check all evidence that is present, including counters, before accepting a
// POST response, a subsequent GET, or the corresponding history entry.
export function consistentManualReceipt(run, items, prior) {
  if (run?.action !== "manual-upload" || !["cpa","sub2api"].includes(run.target)) return false;
  const {results, selections, claims, planned, dispatched, accepted, pending, remaining, code} = run;
  const count = results?.length ?? planned;
  if (!manualRunCodes.has(code) ||
      run.inspectionCode !== undefined && !knownInventoryReason(run.inspectionCode) ||
      !positive(count) || count > maxManualUpload || planned !== undefined && planned !== count ||
      !Number.isInteger(dispatched) || dispatched < 0 || dispatched > count ||
      !Number.isInteger(accepted) || accepted < 0 || accepted > dispatched ||
      pending !== undefined && (!Number.isInteger(pending) || pending < 0 || pending > count) ||
      remaining !== undefined && (!Number.isInteger(remaining) || remaining < 0 || remaining > count - dispatched)) return false;
  const running = runInProgress(run);
  const interrupted = code === "interrupted_check_receipts";
  // Interrupted receipts may omit a completion time. An explicit malformed
  // time cannot confirm an interrupted or a still-running operation.
  if (run.finishedAt !== undefined && (running || !inventoryTime(run.finishedAt))) return false;
  if (!running && !interrupted && (run.finishedAt === undefined ||
      remaining !== undefined && remaining !== count - dispatched)) return false;
  if (code === "manual_upload_complete" && accepted !== count ||
      accepted === count && (code === "manual_upload_partial" || code === "upload_unsent" || code === "upload_result_unknown" || rejectedCodes.has(code))) return false;
  // An aggregate-only legacy history entry can still be displayed. It cannot
  // settle a pending selection, which requires one result per original item.
  if (results === undefined && !items && selections === undefined && claims === undefined) return true;
  if (!Array.isArray(results) || items && count !== items.length ||
      selections !== undefined && (!Array.isArray(selections) || selections.length !== count) ||
      claims !== undefined && (!Array.isArray(claims) || claims.length > count)) return false;
  // A restored tab can have IDs only. The journal fixes the selections
  // once and appends claims in order. Never lose that evidence on a retry.
  if (prior?.selections?.some((old,i) => old.revision !== selections?.[i]?.revision ||
      (old.useTargetSettings ?? false) !== (selections[i].useTargetSettings ?? false) ||
      old.expectedState !== undefined && old.expectedState !== selections[i].expectedState) ||
      prior?.claims?.some((old,i) => old.id !== claims?.[i]?.id || old.generation !== claims[i].generation)) return false;
  const byId = new Map(), operations = new Set([run.operationId]);
  let confirmed = 0, rejected = 0, unknown = 0, legacy = 0, awaitingHealth = 0;
  for (const [index,row] of results.entries()) {
    const item = items?.[index];
    if (!validItemId(row?.id) || byId.has(row.id) || items && item?.id !== row.id ||
        selections && !matchesSelection(selections[index],row,item) ||
        typeof row.state !== "string" || !row.state || !knownInventoryReason(row.code) ||
        row.outcome !== undefined && !["saved","rejected","not_sent","unknown"].includes(row.outcome)) return false;
    const old = prior?.results[index];
    if (old && (old.id !== row.id || old.operationId && old.operationId !== row.operationId ||
        saved(old) && (!saved(row) || old.remoteId && old.remoteId !== row.remoteId))) return false;
    byId.set(row.id,index);
    if (row.operationId !== undefined) {
      if (typeof row.operationId !== "string" || !/^[A-Za-z0-9_-]{1,96}$/.test(row.operationId) || operations.has(row.operationId)) return false;
      operations.add(row.operationId);
    }
    if (saved(row)) {
      if (!consistentSave(row,run.target) || selections && !row.operationId) return false;
      confirmed++;
      if (row.state !== "verified") awaitingHealth++;
    } else {
      const reason = row.code.toLowerCase();
      if (savedStates.has(row.state) || acceptedCodes.has(reason) || reason === "remote_verified" ||
          reason === "remote_quota_pending" || reason === "manual_upload_complete" || row.remoteId) return false;
      if (row.outcome === "rejected") {
        if (row.state === "upload_unknown" || !rejectedCodes.has(reason)) return false;
        rejected++;
      } else if (row.outcome === "not_sent") {
        if (row.state === "upload_unknown" || reason === "upload_result_unknown") return false;
      } else if (row.outcome === "unknown") unknown++;
      else legacy++;
    }
  }
  if (claims) {
    let last = -1;
    for (const claim of claims) {
      const index = byId.get(claim?.id);
      if (index === undefined || index <= last || !claim.operationId || claim.operationId !== results[index].operationId ||
          !positive(claim.generation) || items?.[index].generation !== undefined && items[index].generation !== claim.generation) return false;
      last = index;
      byId.delete(claim.id);
    }
    if (results.some(row => saved(row) && byId.has(row.id))) return false;
  }
  // An interrupted before-send intent may be pending without a confirmed
  // dispatch. A saved CPA item can still await a separate health reading.
  const delivered = confirmed + rejected;
  const awaiting = awaitingHealth + unknown;
  return confirmed === accepted && dispatched >= delivered && dispatched <= delivered + unknown + legacy &&
    (pending === undefined || pending >= awaiting && pending <= awaiting + legacy);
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
