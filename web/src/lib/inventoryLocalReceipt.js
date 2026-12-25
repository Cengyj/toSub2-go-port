import { inventoryStates, validItemId } from "./inventory.js";

export const maxLocalItems = 2000;
export const maxImportFiles = 64;

const savedCodes = new Set(["SAVED_AVAILABLE", "LOCAL_GRANT_REPLACED", "LOCAL_MATERIAL_RESTORED",
  "refresh_rejected", "LEGACY_UPLOAD_INTENT", "LEGACY_UPLOAD_SAVED"]);

// Each file has one file-level rejection or a nonempty sequence of item rows.
export function matchesBatch(batch, id, fileCount, entries) {
  if (batch?.id !== id || !Array.isArray(batch.results) || !batch.results.length || batch.results.length > maxLocalItems) return false;
  let file = 0, item = 0, complete = 0, pending = 0;
  // Whole-file rejections supersede the preview (e.g. a duplicate wrapper
  // key). For itemized files, also check the last ordinal when available.
  const completeFile = () => item === 0 || entries?.[file-1] == null || item === entries[file-1];
  for (const row of batch.results) {
    if (!row || !Number.isInteger(row.itemIndex) || row.itemIndex < 0 || row.fileIndex > maxImportFiles ||
        typeof row.code !== "string" || !row.code ||
        row.id !== undefined && !validItemId(row.id)) return false;
    if (row.fileIndex === file + 1) {
      if (!completeFile()) return false;
      file++;
      if (row.itemIndex > 1) return false;
    } else if (row.fileIndex !== file || !item || row.itemIndex !== item + 1) return false;
    item = row.itemIndex;
    const code = row.code;
    switch (row.status) {
      case "saved": case "duplicate": {
        if (!item || !row.id || (row.status === "saved" ? !savedCodes.has(code) : code !== "DUPLICATE_GRANT")) return false;
        complete++;
        continue;
      }
      case "save_pending":
        if (!item || !row.id) return false;
        pending++;
        break;
      case "conflict": if (!item || code === "CONCURRENT_OPERATION") return false; break;
      case "rejected": if (item && code === "CONCURRENT_OPERATION") return false; break;
      default: return false;
    }
    if (savedCodes.has(code) || code === "DUPLICATE_GRANT") return false;
  }
  const total = batch.results.length;
  const status = complete === total ? "complete" : pending === total ? "pending" : !complete && !pending ? "rejected" : "partial";
  return status === batch.status && (!fileCount || file === fileCount) && completeFile();
}

// Restored credentials retain their earlier use or rejection.
export function importSummary(rows) {
  const counts = new Map();
  for (const row of rows) {
    const key = row.status === "duplicate" ? "duplicate" : row.code === "SAVED_AVAILABLE" ? "new" : row.code.toLowerCase();
    counts.set(key, (counts.get(key) || 0) + 1);
  }
  const notes = [];
  function add(key, describe) { if (counts.has(key)) notes.push(describe(counts.get(key))); }
  add("new", n => "新增 " + n + " 条");
  add("local_grant_replaced", n => "已保存 " + n + " 条重新登录后的新凭证，未自动启用");
  add("local_material_restored", n => "已恢复 " + n + " 条本地材料，保留原使用状态");
  add("duplicate", n => n + " 条已在库存中");
  add("legacy_upload_saved", n => n + " 条已有远端保存记录");
  const normal = notes.length;
  add("legacy_upload_intent", n => n + " 条已有上传记录，远端结果待核实");
  add("refresh_rejected", n => n + " 条已恢复，仍需更新授权");
  return {message:"导入完成，" + notes.join("，") + "。", warning:notes.length > normal};
}

const activationFailures = new Set(["revision_conflict", "state_conflict", "source_mapping_required",
  "inventory_invalid", "inventory_not_found", "inventory_conflict", "inventory_storage_unavailable",
  "inventory_material_missing", "inventory_material_unreadable", "legacy_upload_intent",
  "legacy_upload_saved", "legacy_refresh_intent"]);
const changedByUser = {available:"enabled_by_user", paused:"paused_by_user"};

// The state reported with a refusal can already match the user's goal.
// Preserve the refusal. Only the matching operation code confirms a change.
export function activationResults({ids, state:target}, rows, selections) {
  const received = new Map();
  for (const row of Array.isArray(rows) ? rows : []) {
    if (validItemId(row?.id)) received.set(row.id, received.has(row.id) ? null : row);
  }
  const receipt = [];
  for (const [index,id] of ids.entries()) {
    const row = received.get(id);
    if (!row || !(row.code || row.state)) continue;
    const {state, revision} = row;
    if (state !== undefined && state !== "" && (typeof state !== "string" || !Object.hasOwn(inventoryStates,state))) continue;
    if (row.code !== undefined && typeof row.code !== "string") continue;
    const code = row.code?.toLowerCase();
    if (!selections && row.observed === true) {
      if (state ? code : !["local_removed","local_removal_pending"].includes(code)) continue;
      receipt.push({id,state,code,observed:true});
      continue;
    }
    if (!code) continue;
    const changed = code === changedByUser[target];
    if (changed || code === "already_in_state") {
      if (state !== target || selections && revision !== selections[index].revision + Number(changed)) continue;
    } else if (!activationFailures.has(code)) continue;
    receipt.push({id,state,code});
  }
  return receipt;
}

export function activationSummary({ids,state}, rows, lookup = false) {
  let matched = 0, observed = 0, confirmed = 0, already = 0;
  for (const row of rows) {
    if (row.observed) {
      observed++;
      if (row.state === state) matched++;
    } else if (row.code === "already_in_state") already++;
    else if (row.code === changedByUser[state]) confirmed++;
  }
  const refused = rows.length - observed - confirmed - already;
  const remaining = ids.length - rows.length;
  const label = "「" + inventoryStates[state] + "」";
  let message = lookup ? "" : "已读取 " + rows.length + " 条回执。";
  if (confirmed) message += confirmed + " 条已改为" + label + "。";
  if (already) message += already + " 条已处于" + label + "。";
  if (refused) message += refused + " 条未按本次请求变更，请查看逐项回执。";
  if (observed) message += matched + " 条当前状态符合目标" + label + "。";
  if (matched < observed) message += (observed - matched) + " 条当前状态与目标不同，请核对后重新选择。";
  if (remaining) message += remaining + " 条仍待核实。";
  return {message,warning:remaining > 0 || matched < observed || refused > 0,remaining};
}
