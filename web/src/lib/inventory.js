import { formatDateTime } from "./console.js";

export const inventoryStates = {
  pending: "已保存，待加入自动补充库存", available: "可领取", paused: "已暂停",
  claimed: "已领取，准备上传", refreshing: "正在刷新库存授权", refresh_save_pending: "已取得新授权，等待本地补保存", refresh_unknown: "刷新结果待核实",
  needs_update: "需要更新授权", dispatching: "正在派发", upload_unknown: "上传结果待核实",
  accepted: "远端已接受，正在核实状态", verified: "已使用，远端状态已核实",
  quota_pending: "已使用，远端额度待更新", existing: "远端已有此身份",
  quarantined: "已隔离", deleting: "正在清理远端记录", delete_unknown: "清理结果待核实",
  deleted: "已使用，远端记录已清理", save_pending: "保护保存待核实",
};

export const inventoryGroups = [
  ["待启用", ["pending"]], ["可领取", ["available"]], ["处理中", ["claimed", "refreshing", "dispatching", "deleting"]],
  ["已使用", ["accepted", "verified", "quota_pending", "existing", "deleting", "delete_unknown", "deleted"]], ["待核实", ["save_pending", "accepted", "quota_pending", "upload_unknown", "refresh_unknown", "refresh_save_pending", "delete_unknown"]],
  ["需要更新", ["needs_update"]], ["已隔离", ["quarantined"]], ["已暂停", ["paused"]],
];

export function inventoryRemovalBlocked(item) {
  return item?.actions?.remove ? "" : item?.actions?.removeReason || "local_removed";
}

export const inventoryItemState = item => item?.removedAt ? "本地凭证已删除" : item?.removalRequestedAt ? "本地删除待完成" : inventoryStates[item?.state] || "状态未知";

export const targetName = target => ({ cpa: "CPA", sub2api: "Sub2API" })[target] || "未知目标";
export const sourceScopes = {all: "不限来源", project: "仅当前项目上传"};
const remoteStates = {
  normal: {label:"正常", tone:"good"},
  authorization_rejected: {label:"上游拒绝授权", tone:"danger"},
  irrecoverable: {label:"已确认不可恢复", tone:"danger"},
  disabled: {label:"已停用或不参与调度", tone:"warning"},
  quota_or_rate_limited: {label:"额度耗尽或临时限流", tone:"warning"},
  query_failed: {label:"查询失败"}, stale: {label:"观察过期"},
  identity_conflict: {label:"身份冲突"}, unknown: {label:"巡检待核实"},
  unavailable: {label:"巡检记录不可读"},
};
export const remoteState = (state,reason) => state === "unknown" && reason === "scoped_grant_redacted"
  ? {label:"授权健康未核实"} : Object.hasOwn(remoteStates, state) ? remoteStates[state] : remoteStates.unknown;
export const timeText = value => value && !String(value).startsWith("0001-") ? formatDateTime(value) : "—";
export const actionNames = {observe: "刷新远端观察", preview: "预览补充计划", execute: "执行补充", "manual-upload": "手动上传", "cleanup-preview": "预览清理", cleanup: "执行清理", "delete-account": "删除远端账号", automatic: "自动补充巡检", "auto-cleanup": "自动清理巡检"};

const reasons = {
  delete_confirmed: "所选远端账号已删除。",
  delete_account_unavailable: "所选账号或观察范围已变化。请刷新远端观察，再选择账号。",
  delete_account_not_found_or_forbidden: "Sub2API 返回 HTTP 404。请核对账号是否仍存在，以及密钥对该账号的删除权限。",
  delete_rejected: "Sub2API 拒绝删除所选账号。请核对目标返回的 HTTP 状态。",
  delete_unsent: "本次删除请求尚未发送。请重新读取目标状态。",
  delete_unknown: "删除结果待核实。请在 Sub2API 核对所选远端账号，或刷新远端观察。",
  inspection_read_failed: "本地巡检记录读取失败，请重新读取库存并检查数据目录。",
  inspection_write_failed: "本轮逐条巡检状态未能确认保存，请检查数据目录。",
  manual_upload_complete: "所选凭证已上传", manual_upload_partial: "本次手动上传已结束，部分凭证未上传",
  not_attempted: "未执行", selection_check: "正在复核所选凭证", target_incompatible: "凭证与上传目标不兼容",
  project_uploads_unavailable: "本项目的上传归属记录无法读取，请检查本地运行记录后重新观察",
  project_upload_scope_unconfirmed: "远端身份与项目上传记录无法唯一匹配，请核对目标账号后重新观察",
  management_scope_unconfirmed: "此次旧版巡检因范围未核实而暂停",
  scoped_dispatch_scope_unconfirmed: "此次旧版巡检在派发前暂停核对",
  scoped_ops_required: "此次旧版巡检缺少所需读取权限",
  scoped_identity_unavailable: "Sub2API 账号列表未返回 OAuth 用户和工作区，自动补充无法核对重复凭证",
  scoped_grant_redacted: "Sub2API 已返回账号设置，当前授权健康和剩余额度待核实",
  management_unauthorized: "管理密钥无效或已失效（HTTP 401），请在服务配置中更正密钥。",
  management_forbidden: "管理密钥权限不足（HTTP 403），请核对该密钥的操作权限。",
  management_locked: "目标管理服务已锁定（HTTP 423），请在目标实例恢复管理服务。",
  upload_bad_request: "目标拒绝了上传参数（HTTP 400），请核对服务配置和材料。",
  upload_unprocessable: "目标无法处理本次上传内容（HTTP 422），请核对材料和上传选项。",
  upload_rate_limited: "目标暂时限制上传频率（HTTP 429），请稍后重试。",
  remote_grant_version_unconfirmed: "远端授权代际时间不明确，请在目标实例核对授权记录后重新观察",
  gap_rechecked: "最新远端观察已无可确认缺口，停止派发",
  upload_group_outside_scope: "服务配置的上传号池未包含当前巡检号池。请将该号池加入上传目标，或调整补充策略的统计范围。",
  upload_settings_changed: "此次操作使用的服务配置已变更。",
  upload_settings_invalid: "Sub2API 已保存的上传选项无效，请在服务配置核对后保存。",
  upload_settings_unreadable: "无法读取 Sub2API 已保存的服务配置，请核对保护存储后重新读取。",
  ok: "已核实", saved: "已保护保存并读回", duplicate: "相同材料已导入", rejected: "静态校验未通过",
  conflict: "身份或授权代际冲突", save_pending: "需要核对保护保存结果",
  satisfied: "已启用的条件均已达标", quota_low: "汇总额度低于阈值", count_low: "凭证数量低于目标",
  inventory_empty: "本轮没有可用于此目标的自动补充凭证。可在库存查看启用状态、授权有效期和已使用记录。", inventory_limited: "本轮可领取的凭证只能补足部分缺口。",
  round_limit: "已达到单轮上限", total_limit: "已达到总量上限",
  cooldown: "等待冷却结束", disabled: "该目标策略已关闭", maintenance: "服务处于维护状态",
  running: "本轮正在运行", quota_incomplete: "本轮额度读数不完整", incomplete: "统计范围未完整读取",
  count_satisfied_quota_unsupported: "可见账号数量已达标，本轮按数量无需补充",
  quota_unsupported: "当前账号接口未提供剩余额度，无法按额度生成补充计划",
  management_denied: "目标拒绝管理请求，请核对管理密钥及其权限。", unauthorized: "授权被拒绝",
  rate_limited: "临时限流", depleted: "额度已耗尽", expired: "观察已过期", unknown: "待核实",
  quota_or_rate_limited: "额度耗尽或临时限流", authorization_rejected: "目标当前授权被拒绝",
  irrecoverable: "授权已确认不可恢复", query_failed: "查询失败，请刷新观察", range_incomplete: "统计范围未完整读取",
  count_and_quota_low: "数量与汇总额度均低于阈值", count_incomplete: "凭证数量尚未核实",
  verification_pending: "等待远端核实", plan_ready: "预览已生成", started: "操作已受理，等待最终回执",
  revision_changed: "目标配置或策略已更新，请重新核对", local_commit_pending: "远端操作之后的本地记录待恢复",
  observation_failed: "远端观察失败，请核对目标连接", inventory_unavailable: "当前库存不可读取", paused: "新操作已暂停",
  source_mapping_required: "请明确选择源分组与代理的目标覆盖策略",
  invalid: "输入格式或范围无效，请核对文件或设置", not_found: "未找到对应记录", busy: "目标已有操作正在运行",
  connection_required: "请先在服务配置中保存目标连接", storage_unavailable: "保护存储不可用，请检查平台密钥",
  material_unreadable: "解密或读回校验失败，请检查平台密钥与文件", material_missing: "受保护的材料文件缺失，请核对备份",
  save_unconfirmed: "保存待核实，请按批次读取回执", commit_unconfirmed: "本地提交待核实",
  commit_uncertain: "写入后的持久性待核实", earlier_import_unconfirmed: "之前的导入仍待核实，请检查原批次",
  invalid_file: "文件大小、JSON 字段或内容不符合导入要求", ambiguous_wrapper: "包装字段有冲突",
  unsupported_wrapper: "不支持此包装格式或版本", unsupported_format: "无法识别格式", empty_file: "文件没有条目",
  invalid_item: "单条材料不符合要求", unsupported_provider_or_format: "服务商或授权格式不兼容",
  invalid_extra: "extra 扩展配置格式无效", invalid_field_type: "字段类型无效", invalid_expiry: "到期时间无效",
  incompatible_oauth_client: "OAuth client 不兼容", invalid_grant_or_identity: "授权结构或身份声明有误",
  invalid_email: "邮箱声明无效", duplicate_grant: "相同授权已存在", identity_or_generation_conflict: "身份或授权代际冲突",
  user_identity_unknown: "无法确认用户身份，请核对来源", concurrent_operation: "相关记录正在处理，请读取回执",
  revision_conflict: "库存版本已变化，请重新选择", state_conflict: "当前库存状态不允许此操作",
  local_material_restored: "已恢复本地材料，保留此前的使用记录", saved_available: "导入时已加入自动补充库存", saved_pending_activation: "导入时已保存为待启用", enabled_by_user: "已由用户加入库存", paused_by_user: "已由用户暂停",
  local_removed: "本地授权材料已删除，使用历史已保留", local_removal_pending: "本地删除待完成，凭证已停止派发",
  removed_grant_retained: "本地材料已删除，使用或派发历史仍保留，不能重新领取",
  removal_busy: "凭证正在处理，请等待操作结束后再删除", removal_recovery_required: "仍有未决操作，请先核对恢复记录再删除",
  already_in_state: "已经处于目标状态", account_busy: "其他账号操作正在运行，等待收尾", claimed: "已领取",
  account_guard_blocked: "已有账号操作或恢复记录阻止派发，请检查账号历史", remote_exists: "远端已有相同身份",
  authorization_expired: "本地授权已过期，请更新库存材料", refresh_rejected: "刷新被明确拒绝，请核对授权",
  refresh_unsent: "刷新请求尚未发送，请核对策略、授权及有效代理", refresh_result_unknown: "刷新结果未知，请核对本地恢复记录", refresh_save_pending: "新授权待本地补保存",
  material_invalid: "派发材料无效", incompatible_material: "派发目标与材料不兼容",
  quality_gate_blocked: "上传前质量门禁未通过，请核对质量策略", upload_result_unknown: "上传结果待远端观察核实",
  upload_rejected: "目标拒绝本次上传", remote_accepted: "远端已接受保存，授权健康和额度暂未核实", upload_intent: "派发意图已保存",
  refresh_intent: "库存刷新意图已保存", delete_intent: "清理意图已保存", cleanup_plan_ready: "清理预览已生成",
  cleanup_complete: "清理巡检完成", cleanup_limit: "已达单轮清理上限", absence_confirmed: "已核实远端记录不存在",
  rotation_confirmed: "新授权代际已保护保存", rotation_recovered: "授权轮换的本地记录已恢复",
  claim_recovered: "派发前领取已收回", remote_binding_confirmed: "已核实远端归属",
  remote_verified: "已核实远端身份、健康状态和额度", remote_quota_pending: "已核实远端身份和健康状态，等待额度窗口更新",
  run_write_failed: "领取记录写入失败，请核对本地存储", write_failed: "写入未提交，请核对本地存储",
  upload_unsent: "派发前检查未通过，尚未发送上传", dispatch_identity_mismatch: "派发身份与库存记录不一致，请核对原材料",
  delete_result_unknown: "删除结果待核实，请刷新远端观察", cleanup_accepted: "远端已确认清理",
  cleanup_blocked: "清理条件已变化或目标拒绝请求，请核对本条记录",
  quality_probe_started: "已开始上传前的模型质量探测", quality_probe_passed: "模型质量探测通过",
  quality_probe_blocked: "质量策略已阻止上传", quality_probe_failed_allowed: "模型探测失败，已保存的策略允许继续",
  quality_probe_degraded_allowed: "模型探测结果降级，已保存的策略允许继续",
  interrupted_check_receipts: "运行中断，请核对逐项回执并刷新远端观察",
  observation_stale: "观察已过期，请重新刷新远端观察", refresh_identity_conflict: "刷新结果的身份不匹配，请核对来源",
  local_write_failed: "本地写入失败，请检查受保护目录和存储空间",
  invalid_grant: "授权已失效", pending: "等待远端核实", accepted: "远端已接受，正在核实状态",
  normal: "正常", inactive: "已停用或未参与调度", healthy: "正常", stale: "观察已过期",
  network_error: "未能连接目标", identity_conflict: "身份冲突", unavailable: "当前不可用",
  parsed: "材料已完成静态解析，等待保护保存", import_reserved: "已登记待保存材料",
  invalid_public_identity: "公开身份字段无效，请核对原授权", ambiguous_fields: "同一条材料含有重复或冲突字段",
  oauth_scope_unconfirmed: "目标未确认普通 Codex OAuth 类型，请核对目标记录",
  oauth_client_unconfirmed: "无法确认 OAuth client，请核对目标授权类型",
  target_access_token_unconfirmed: "目标未提供可核实的当前访问凭证，请核对远端授权状态后重新观察",
  remote_performance_paused: "目标的运行状态已暂停此账号的调度，请在目标恢复后重新观察",
  ai_scheduling_pause_unconfirmed: "目标的自动调度暂停状态无法核实，请核对目标管理权限与版本",
  legacy_upload_intent: "账号流程已尝试上传，远端结果待核实", legacy_upload_saved: "账号流程已确认远端保存",
  legacy_refresh_intent: "原账号流程已尝试轮换此授权，请核对最新授权及刷新恢复记录",
  managed_connections_unconfirmed: "由目标托管多个连接，当前记录的独立额度归属待核实",
  remote_refresh_in_progress: "目标正在刷新该授权，等待刷新完成后重新观察",
  file_identity_unconfirmed: "远端授权文件与绑定的身份无法核实，请核对该文件",
  identity_unconfirmed: "用户和工作区身份无法核实，请核对目标记录",
  authorization_binding_unavailable: "缺少可核对的授权索引或工作区，请核对目标记录",
  quota_identity_mismatch: "额度回执和远端记录的身份不一致，请核对该授权",
  manager_disabled: "目标管理员已停用或暂停调度", weighted_routing_zero: "目标的加权轮询将权重为零的凭证排除在调度外",
  routing_strategy_unconfirmed: "无法确认零权重在当前路由策略中的含义，请核对目标配置",
  scheduler_state_unconfirmed: "调度状态不完整，请在目标中核对账号是否参与调度",
  temporarily_unschedulable: "已被目标临时移出调度，等待恢复后重新观察",
  expired_schedule: "调度配置已到期，目标已暂停此账号",
  remote_cooldown: "目标限流或过载冷却中，等待恢复后重新观察",
  remote_error_without_current_grant_proof: "目标记录了错误，当前授权缺少独立失效证据，请在目标中核对",
  remote_quota_exhausted: "目标最新额度窗口已耗尽", remote_quota_blocked: "目标将此授权标记为额度受限",
  schedulable_and_recent_usage: "目标允许调度，并有近期用量或额度记录",
  awaiting_remote_usage: "尚无近期使用证据，等待目标产生新记录后重新观察",
  health_observation_stale: "健康证据已过期，请在目标更新后重新观察",
  management_forward_failed: "目标未能完成上游额度查询，请重新观察",
  invalid_forward_receipt: "管理转发回执缺少可靠的上游状态，请核对目标版本",
  forward_observation_stale: "上游观察已过期或时间无法核实，请重新观察",
  upstream_401: "上游拒绝此授权（401），请在目标中核对授权状态",
  upstream_403: "上游拒绝此授权（403），请在目标中核对授权权限",
  upstream_429: "上游暂时限流（429），等待冷却后重新观察",
  upstream_query_failed: "上游额度查询失败，请重新观察",
  terminal_renewal_and_current_401: "当前授权被拒绝，目标已记录不可恢复的刷新失败",
  invalid_quota_response: "额度响应格式无法核实，请核对目标版本",
  quota_contract_unknown: "额度响应缺少已确认的窗口契约，请核对目标版本",
  unknown_quota_contract: "额度响应无法确认当前授权状态，请核对目标版本",
  upstream_quota_exhausted: "上游额度已耗尽或当前不允许调度",
  current_upstream_authorized: "上游已接受目标当前持有的授权",
  inventory_invalid: "库存操作参数无效", inventory_not_found: "未找到对应库存",
  inventory_conflict: "库存状态已变化，请重新读取", inventory_storage_unavailable: "保护存储不可用，请检查平台密钥和目录",
  inventory_material_missing: "受保护的材料文件缺失，请核对备份", inventory_material_unreadable: "材料解密失败，请检查平台密钥与文件",
  inventory_commit_uncertain: "库存写入的持久性待核实，请重新读取", inventory_refresh_unsent: "尚未发送库存刷新请求",
};
export const codeText = code => typeof code === "string" ? code : "";
export function reasonText(code, target) {
  const key = codeText(code);
  if (!key) return "未记录原因";
  const value = key.toLowerCase();
  const reason = Object.hasOwn(reasons, value) ? reasons[value] : key;
  return target && ["management_unauthorized", "management_forbidden"].includes(value) ? targetName(target) + " " + reason : reason;
}

export function matchesRun(run, expected) {
  return run?.operationId === expected.id && run.target === expected.target && run.action === expected.action &&
    (expected.action !== "delete-account" || run.remoteId === expected.remoteId) &&
    (expected.action === "manual-upload" || run.policyRevision === expected.policyRevision) && run.configRevision === expected.configRevision;
}

export function runFinished(run) {
  // An interrupted selected deletion is terminal when its local operation
  // lease has ended. Its exact finish time is unavailable after a restart.
  if (run?.action === "delete-account" && (run.code === "delete_unknown" || run.code === "delete_unsent")) return true;
  return typeof run?.finishedAt === "string" && Number.isFinite(Date.parse(run.finishedAt)) &&
    !run.finishedAt.startsWith("0001-") && typeof run.code === "string" && run.code.length > 0 &&
    run.code !== "started" && run.code !== "interrupted_check_receipts";
}

export function operationId() {
  if (globalThis.crypto.randomUUID) return globalThis.crypto.randomUUID();
  return [...globalThis.crypto.getRandomValues(new Uint8Array(16))].map(value => value.toString(16).padStart(2, "0")).join("");
}

// Go stores target revisions as up to 60-bit integers. Item detail shows
// their original decimal spelling without passing them through Number.
const itemVersions = new Set(["configVersion","policyVersion","cleanupConfigVersion","cleanupPolicyVersion"]);
function readItemVersion(key, value, context) {
  if (!itemVersions.has(key) || typeof value !== "number") return value;
  if (context?.source && /^[0-9]+$/.test(context.source)) return context.source;
  return Number.isSafeInteger(value) ? String(value) : "当前浏览器无法精确显示此版本";
}

// Only the local, authenticated API receives material. Never promote service
// response bodies, filenames or upstream exception messages to diagnostics.
export async function inventoryRequest(token, path, { method = "GET", body, signal, download = false } = {}) {
  const isForm = typeof FormData !== "undefined" && body instanceof FormData;
  const write = method !== "GET";
  const headers = { "X-Console-Token": token };
  if (body !== undefined && !isForm) headers["Content-Type"] = "application/json";
  let response;
  try {
    response = await fetch("/api/inventory/" + path, {
      method, headers, signal, redirect: "error", cache: "no-store", credentials: "same-origin",
      body: body === undefined || isForm ? body : JSON.stringify(body),
    });
  } catch (error) {
    if (!write && signal?.aborted) throw error;
    throw requestError(0, write);
  }
  if (download && response.ok) {
    if (!response.headers.get("Content-Type")?.includes("application/json") ||
        !response.headers.get("Cache-Control")?.toLowerCase().includes("no-store")) throw requestError(0, false);
    try { return await response.blob(); } catch { throw requestError(0, false); }
  }
  let value;
  try {
    value = !write && /^items\/[a-f0-9]{64}$/.test(path)
      ? JSON.parse(await response.text(), readItemVersion)
      : await response.json();
  } catch { throw requestError(response.status, write); }
  if (!response.ok || !value || typeof value !== "object") {
    throw requestError(response.status, write, value?.code || value?.error?.code, value?.uncertain);
  }
  return value;
}

function requestError(status, write, code, reportedUnknown) {
  const uncertain = Boolean(write && (reportedUnknown || !status || status < 400 || status >= 500 || status === 408));
  const messages = {401: "控制台授权已过期，请重新连接。", 403: "当前操作权限不足。", 404: "暂未找到这条记录。", 409: "记录版本或活动状态已变化，请核对最新状态。", 413: "本批材料超过大小或条数上限。", 422: "提交内容未通过校验。"};
  const error = new Error(uncertain ? "提交结果待核实。请读取本地回执后再操作。" : messages[status] || (status ? "请求未完成（HTTP " + status + "）。" : "连接中断，暂时无法读取状态。"));
  error.status = status;
  error.uncertain = uncertain;
  error.code = codeText(code);
  return error;
}

export function safeFailure(error) {
  return error.code ? error.message + " " + reasonText(error.code) : error.message;
}
