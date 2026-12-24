import { createDateTimeFormatter, downloadFilename, formatDateTime } from "./console.js";
import { pipelineInProgress, pipelineReasonText, validJobId, validPipelineRun } from "./poolPipeline.js";

export const inventoryStates = {
  pending: "已保存，待加入自动补充库存", available: "可领取", paused: "已暂停",
  claimed: "已领取，准备上传", refreshing: "正在刷新库存授权", refresh_save_pending: "已取得新授权，等待本地补保存", refresh_unknown: "刷新结果待核实",
  needs_update: "需要更新授权", dispatching: "正在派发", upload_unknown: "上传结果待核实",
  accepted: "已保存，远端状态待核实", verified: "已使用，远端状态已核实",
  quota_pending: "已保存，远端额度待更新", existing: "远端已有此身份",
  quarantined: "已隔离", deleting: "正在清理远端记录", delete_unknown: "清理结果待核实",
  deleted: "已使用，远端记录已清理", save_pending: "保护保存待核实", local_only: "仅本地保存",
};

export const inventoryGroups = [
  ["待启用", ["pending"]], ["可领取", ["available"]], ["处理中", ["claimed", "refreshing", "dispatching", "deleting"]],
  ["已使用", ["accepted", "verified", "quota_pending", "existing", "deleting", "delete_unknown", "deleted"]], ["待核实", ["save_pending", "accepted", "quota_pending", "upload_unknown", "refresh_unknown", "refresh_save_pending", "delete_unknown"]],
  ["需要更新", ["needs_update"]], ["已隔离", ["quarantined"]], ["已暂停", ["paused"]], ["仅本地保存", ["local_only"]],
];

export function inventoryRemovalBlocked(item) {
  return item?.actions?.remove ? "" : item?.actions?.removeReason || "local_removed";
}

export const inventoryItemState = item => item?.removedAt ? "本地凭证已删除" : item?.removalRequestedAt ? "本地删除待完成" : inventoryStates[item?.state] || "状态未知";

export const targetName = target => ({ cpa: "CPA", sub2api: "Sub2API" })[target] || "未知目标";
export const historyActivities = {any:"有操作", cleanup:"清理", replenish:"补充", relogin:"重登", other:"其他操作"};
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
const displayTime = (value, format) => value && !String(value).startsWith("0001-") ? format(value) : "—";
export const timeText = value => displayTime(value, formatDateTime);

export function createReceiptTimeText() {
  const format = createDateTimeFormatter();
  // Adjacent checks often share the exact timestamp of one observation.
  let previous, text;
  return value => {
    if (text === undefined || value !== previous) {
      text = displayTime(value, format);
      previous = value;
    }
    return text;
  };
}

export function cpaCleanupModeText(mode) {
  if (!mode || mode === "terminal") return "当前 401 且续期永久失败";
  return mode === "upstream_status" ? "上游 HTTP 401、402、403、429（仅账号额度耗尽）" : "清理条件待核实";
}
export const actionNames = {observe: "刷新远端观察", preview: "预览补充计划", execute: "执行补充", "manual-upload": "手动上传", "cleanup-preview": "预览清理", cleanup: "执行清理", "delete-account": "删除远端账号", automatic: "自动补充巡检", "auto-cleanup": "自动清理巡检", "auto-maintain": "自动巡检", "pool-inspection":"号池巡检"};

const reasons = {
  download_email_missing: "凭证缺少有效的账号邮箱，无法生成下载文件名。",
  download_format_incompatible: "当前授权无法转换为所选格式，请选择其他格式或下载原始导入材料。",
  automatic_complete: "本轮自动巡检已完成，清理和补号结果见下方。",
  automatic_attention: "本轮自动巡检已结束，部分阶段需要处理，请查看清理和补号的具体结果。",
  automatic_disabled: "本轮该功能已关闭。",
  automatic_target_changed: "自动巡检目标已切换，本轮已停止。",
  automatic_target_unreadable: "自动巡检目标的本地记录不可读，自动巡检已暂停。请恢复该记录后重新读取。",
  delete_confirmed: "所选远端账号已删除。",
  delete_account_unavailable: "所选账号或观察范围已变化。请刷新远端观察，再选择账号。",
  delete_account_not_found_or_forbidden: "Sub2API 返回 HTTP 404。请核对账号是否仍存在，以及密钥对该账号的删除权限。",
  delete_rejected: "目标管理接口拒绝删除。请核对删除接口的 HTTP 状态。",
  delete_unsent: "本次删除请求尚未发送。请重新读取目标状态。",
  delete_unknown: "删除结果待核实。请在目标服务核对该账号，或刷新远端观察。",
  inspection_read_failed: "本地巡检记录读取失败，请重新读取库存并检查数据目录。",
  saved_scope_check_failed: "历史上传的账号详情读取失败。可按原编号核对回执，并检查目标管理接口的读取权限和可用性。",
  cpa_saved_health_pending: "上传已确认保存，并已匹配到 CPA 文件。请核对该凭证的健康状态，再刷新远端观察。",
  inspection_write_failed: "本轮逐条巡检状态未能确认保存，请检查数据目录。",
  manual_upload_complete: "所选凭证已上传", manual_upload_partial: "本次手动上传已结束，部分凭证未上传",
  not_attempted: "未执行", selection_check: "正在复核所选凭证", target_incompatible: "凭证与上传目标不兼容",
  project_uploads_unavailable: "本项目的上传归属记录无法读取，请检查本地巡检记录后重新观察",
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
  upload_settings_unreadable: "无法读取 Sub2API 已保存的服务配置，请核对本地存储后重新读取。",
  policy_unreadable: "该目标的策略文件不可读。请检查该目标的 policy.json 权限或从备份恢复，再重新读取策略。",
  advance_version_changed: "提前补充设置已更新，请重新加载控制台后再保存策略。",
  advance_policy_invalid: "提前补充设置无效。请填写预计存活时长和提前分钟数，提前时间须小于存活时长，比例须为 0 至 100 的整数。",
  run_index_unconfirmed: "本次运行回执已保存，最近运行索引未确认。请按原操作编号读取回执。",
  maintenance_active: "控制台正在维护，请在维护结束后重新提交。",
  console_unauthorized: "控制台授权已过期，请刷新页面后重试。",
  console_origin_denied: "控制台拒绝了当前访问来源，请通过配置的控制台地址重新打开页面。",
  ok: "已核实", saved: "已保护保存并读回", duplicate: "相同材料已导入", rejected: "静态校验未通过",
  conflict: "身份或授权代际冲突", save_pending: "需要核对保护保存结果",
  satisfied: "已启用的条件均已达标", quota_low: "汇总额度低于阈值", count_low: "凭证数量低于目标",
  advance_ready: "账号进入预计到期的提前窗口，本批仍有提前补充名额。",
  advance_limit_zero: "按目标数量和比例向下取整后，提前补充上限为 0，本轮不提前上传。",
  advance_batch_limit: "本批已达到提前补充上限。原账号全部实际失效或确认移除后，新账号可进入下一批。",
  advance_waiting: "当前没有可触发提前补充的临近预计到期账号。",
  advance_time_unknown: "账号缺少可靠的上传成功时间，已跳过提前条件。数量和额度条件仍独立判断。",
  advance_already_handled: "符合时间条件的账号已由原批次处理，不会重复触发提前上传。",
  advance_headroom_full: "当前可用数量已达到目标数量加提前补充上限，无需继续提前上传。",
  advance_state_unavailable: "提前补充记录无法读取。请检查本地存储后重新巡检，避免重复上传。",
  advance_verification_pending: "本批已有上传结果待核实。请按原操作编号读取回执，不会重复发送。",
  advance_count_incomplete: "当前可用数量尚未完整核实，暂不能判断提前补充名额。请刷新远端观察。",
  advance_waiting_for_count: "当前可用数量低于目标，请先按数量条件补足，再判断提前补充。",
  advance_next_cycle: "本轮已处理一批提前补充，新批次将在下轮重新判断。数量和额度缺口仍按原条件处理。",
  inventory_empty: "本轮没有可用于此目标的自动补充凭证。可在库存查看启用状态、授权有效期和已使用记录。", inventory_limited: "本轮可领取的凭证只能补足部分缺口。",
  round_limit: "已达到单轮上限", total_limit: "已达到总量上限",
  cooldown: "等待冷却结束", disabled: "该目标策略已关闭", maintenance: "服务处于维护状态",
  running: "本轮正在运行", quota_incomplete: "本轮额度读数不完整", incomplete: "统计范围未完整读取",
  count_satisfied_quota_unsupported: "数量目标已达标，本轮按数量无需补充",
  quota_unsupported: "当前账号接口未提供剩余额度，无法按额度生成补充计划",
  management_denied: "目标拒绝管理请求，请核对管理密钥及其权限。", unauthorized: "授权被拒绝",
  rate_limited: "临时限流", depleted: "额度已耗尽", expired: "观察已过期", unknown: "待核实",
  quota_or_rate_limited: "额度耗尽或临时限流", authorization_rejected: "目标当前授权被拒绝",
  irrecoverable: "授权已确认不可恢复", query_failed: "查询失败，请刷新观察", range_incomplete: "统计范围未完整读取",
  count_and_quota_low: "数量与汇总额度均低于阈值", count_incomplete: "凭证数量尚未核实",
  verification_pending: "等待远端核实", plan_ready: "预览已生成", started: "操作已受理，等待最终回执",
  waiting_account: "等待账号准备与上传结案。请按原操作编号核对任务和上传回执。",
  account_prepare_unconfirmed: "账号准备任务的受理或结案结果待核实，请核对原任务。",
  account_preparation_mismatch: "账号准备回执与原任务不一致，请按原任务编号核对。",
  account_upload_unknown: "账号上传结果待核实，请核对原上传回执和远端记录，勿重复提交。",
  account_preparation_review: "账号准备结果仍需核实，请先核对原任务与本地保存结果。",
  account_recovery_complete: "账号补充记录已恢复。请按逐项回执确认实际上传结果。",
  account_wait_ended: "本轮补号等待已结束。原回执与已使用名额保留；此操作不代表登录或上传成功。",
  account_wait_ended_review: "本轮补号等待已结束，原结果仍待核实。原回执与已使用名额保留，请按原编号核对账号和上传结果。",
  revision_changed: "目标配置或策略已更新，请重新核对", local_commit_pending: "远端操作之后的本地记录待恢复",
  observation_failed: "远端观察失败，请核对目标连接", inventory_unavailable: "当前库存不可读取", paused: "新操作已暂停",
  source_mapping_required: "请明确选择源分组与代理的目标覆盖策略",
  invalid: "输入格式或范围无效，请核对文件或设置", not_found: "暂未找到对应记录。", busy: "目标已有操作正在运行",
  connection_required: "请先在服务配置中保存目标连接", storage_unavailable: "本地存储不可用，请检查目录权限和存储空间",
  material_unreadable: "材料读取或校验失败，请检查本地文件", material_missing: "本地材料文件缺失，请核对备份",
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
  local_replacement_pending: "新授权正在保存，等待核实本地写入结果", local_grant_replaced: "已保存同一账号的新授权，保留旧授权的使用记录，未自动启用",
  removed_grant_retained: "本地材料已删除，使用或派发历史仍保留，不能重新领取",
  removal_busy: "凭证正在处理，请等待操作结束后再删除", removal_recovery_required: "仍有未决操作，请先核对恢复记录再删除",
  already_in_state: "已经处于目标状态", account_busy: "该账号正在执行其他操作，请等待收尾", claimed: "已领取",
  account_guard_blocked: "已有账号操作或恢复记录阻止派发，请检查账号历史", remote_exists: "远端已有相同身份",
  cpa_filename_conflict: "CPA 已有同名文件，无法确认由当前库存凭证上传，本次未发送。",
  authorization_expired: "本地授权已过期，请更新库存材料", refresh_rejected: "刷新被明确拒绝，请核对授权",
  refresh_unsent: "刷新请求尚未发送，请核对策略、授权及有效代理", refresh_result_unknown: "刷新结果未知，请核对本地恢复记录", refresh_save_pending: "新授权待本地补保存",
  material_invalid: "派发材料无效", incompatible_material: "派发目标与材料不兼容",
  quality_gate_blocked: "上传前质量门禁未通过，请核对质量策略", upload_result_unknown: "上传结果待远端观察核实",
  quality_probe_http_402: "上传前模型检查返回 HTTP 402，本条凭证未发送。请核对账号的计费状态和工作区是否可用。",
  quality_settings_unavailable: "上传质量策略或其本地记录不可读取，本轮已停止。请检查质量设置和数据目录后重试。",
  run_timeout: "本轮已达到运行时限，停止后续派发；已发送条目的结果保留在原操作回执中。",
  upload_rejected: "目标拒绝本次上传", remote_accepted: "远端已接受保存，授权健康和额度暂未核实", upload_intent: "派发意图已保存",
  refresh_intent: "库存刷新意图已保存", delete_intent: "清理意图已保存", cleanup_plan_ready: "清理预览已生成",
  cleanup_complete: "清理巡检完成", cleanup_limit: "已达单轮清理上限", absence_confirmed: "已核实远端记录不存在",
  rotation_confirmed: "新授权代际已保护保存", rotation_recovered: "授权轮换的本地记录已恢复",
  claim_recovered: "派发前领取已收回", remote_binding_confirmed: "已核实远端归属",
  saved_waiting_quota_reading: "已保存，等待新额度读数。本轮已结束。",
  count_satisfied_pending_visibility: "本轮已保存的账号足以填补数量缺口，等待远端列表更新。",
  remote_verified: "已核实远端身份、健康状态和额度", remote_quota_pending: "已核实远端身份和健康状态，等待额度窗口更新",
  run_write_failed: "领取记录写入失败，请核对本地存储", write_failed: "写入未提交，请核对本地存储",
  upload_unsent: "派发前检查未通过，尚未发送上传", dispatch_identity_mismatch: "派发身份与库存记录不一致，请核对原材料",
  delete_result_unknown: "删除结果待核实，请刷新远端观察", cleanup_accepted: "远端已确认清理",
  cleanup_blocked: "清理条件已变化或目标拒绝请求，请核对本条记录",
  cleanup_unsupported: "此历史运行未支持自动清理。可按当前策略重新预览，或手动删除所选账号。",
  cleanup_evidence_unavailable: "本轮账号响应未提供可核实的错误状态码，无法按错误码自动清理。请让目标接口提供账号错误信息，或在远端清理中手动删除所选账号。",
  cleanup_verification_pending: "该账号上次删除结果仍待核实，请按原操作编号读取回执并在目标核对，不会自动重发删除。",
  cleanup_account_changed: "发送前复查发现账号状态或范围已变化，本次未发送删除；请重新巡检后查看清理计划。",
  cleanup_limit_deferred: "本轮已达清理上限，此账号未发送删除；下轮巡检重新核实后处理。",
  cleanup_quota_unconfirmed: "已保留账号。出现 429，但没有确认账号额度耗尽，普通限流不删除。",
  cleanup_relogin_not_failed: "本轮未能同时确认登录被明确拒绝和复查仍为同一 401，也未确认本地两类记录均缺失。已保留该账号。",
  cleanup_account_retained: "在本地账号或回收站中找到关联记录。已保留远端账号。",
  cleanup_account_output_match: "本地账号目录或历史导出中有同邮箱或同一成员与工作区的记录。已保留远端账号。",
  cleanup_account_occupied: "相关账号正被其他操作占用。已保留远端账号，待操作结束后重新巡检。",
  cleanup_account_index_unavailable: "无法读取或确认账号索引。已保留远端账号，请核对本地账号数据。",
  cleanup_account_output_unavailable: "无法核对账号目录或历史导出的归属。已保留远端账号，请检查本地导出记录。",
  cleanup_account_unavailable: "账号资料尚未就绪或无法确认保存状态。已保留远端账号，请稍后重新巡检。",
  cleanup_credential_present: "找到关联的本地纯凭证，已跳过重登。已保留远端账号。",
  cleanup_credential_pending: "关联纯凭证有未结案的操作。已保留远端账号，请核对原操作回执。",
  cleanup_credential_conflict: "库存归属或上传标记与本地回执不符。已保留远端账号，请核对凭证上传历史。",
  cleanup_credential_unavailable: "无法核实凭证库存或本地移除记录。已保留远端账号，请检查库存索引。",
  cleanup_delivery_conflict: "账号交付尚未确认，或项目标记与本机上传记录不符。已保留远端账号，请核对上传历史。",
  cleanup_delivery_unavailable: "无法读取或确认账号交付记录。已保留远端账号，请检查本地上传回执。",
  cleanup_identity_conflict: "远端归属标记重复或已移位。已保留远端账号，请核对目标列表。",
  cleanup_identity_invalid: "身份字段不足或相互冲突，无法排除本地关联。已保留远端账号。",
  cleanup_local_unconfirmed: "本地存在账号、纯凭证或关联记录，或无法确认本地缺失。已保留远端账号。",
  cleanup_local_changed: "发送前发现本地账号、纯凭证或交付记录变化或被占用。已保留远端账号。",
  cleanup_local_unavailable: "发送前无法读取本地账号、纯凭证或交付记录。已保留远端账号并停止本轮后续操作。",
  cleanup_planned: "符合本轮清理条件，已列入计划",
  cpa_cleanup_terminal_unconfirmed: "上游拒绝了授权，CPA 尚未确认续期永久失败。请核对该凭证的续期记录。",
  cpa_cleanup_payment_required: "上游要求付费。请核对该账号的订阅和计费状态。",
  cpa_cleanup_forbidden: "上游拒绝了该凭证的访问请求。请核对账号和工作区的访问权限。",
  cpa_cleanup_rate_limited: "已保留凭证。上游返回 429，临时限流或额度耗尽未确认。",
  cpa_cleanup_unowned: "无法把当前远端文件与本库存的上传绑定匹配。请核对原上传回执和 CPA 中的凭证文件。",
  cpa_cleanup_ownership_unconfirmed: "该文件的库存上传归属待核实。请检查本地上传回执，与 CPA 中的凭证文件核对后重新预览。",
  cpa_cleanup_status_unconfirmed: "未核实该状态码来自当前凭证的本次上游响应。请核对 CPA 转发的上游响应时间，再预览清理。",
  cpa_cleanup_stale: "该凭证缺少当次可核实的异常证据。请刷新远端观察。",
  quality_probe_started: "已开始上传前的模型质量探测", quality_probe_passed: "模型质量探测通过",
  quality_probe_blocked: "质量策略已阻止上传", quality_probe_failed_allowed: "模型探测失败，已保存的策略允许继续",
  quality_probe_degraded_allowed: "模型探测结果降级，已保存的策略允许继续",
  interrupted_check_receipts: pipelineReasonText("interrupted_check_receipts"),
  observation_stale: "观察已过期，请重新刷新远端观察", refresh_identity_conflict: "刷新结果的身份不匹配，请核对来源",
  local_write_failed: "本地写入失败，请检查本地目录权限和存储空间",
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
  manager_disabled: "目标账号已停用或调度开关已关闭", weighted_routing_zero: "目标的加权轮询将权重为零的凭证排除在调度外",
  routing_strategy_unconfirmed: "无法确认零权重在当前路由策略中的含义，请核对目标配置",
  scheduler_state_unconfirmed: "调度状态不完整，请在目标中核对账号是否参与调度",
  temporarily_unschedulable: "已被目标临时移出调度，等待恢复后重新观察",
  expired_schedule: "调度配置已到期，目标已暂停此账号",
  remote_cooldown: "目标限流或过载冷却中，等待恢复后重新观察",
  remote_error_without_current_grant_proof: "目标记录了错误，当前授权缺少独立失效证据，请在目标中核对",
  remote_account_http_error: "目标记录了此账号的上游 HTTP 错误，本轮不计入可用数量；开启自动清理后按错误码规则删除",
  remote_oauth_401_cooldown: "目标记录了仍生效的 OAuth 401 冷却，本轮不计入可用数量；请在目标核对授权",
  remote_quota_exhausted: "目标最新额度窗口已耗尽", remote_quota_blocked: "CPA 将此凭证标记为额度受限。请核对该账号的额度窗口和最近的上游响应。",
  schedulable_and_recent_usage: "目标允许调度，并有近期用量或额度记录",
  awaiting_remote_usage: "尚无近期使用证据，等待目标产生新记录后重新观察",
  health_observation_stale: "健康证据已过期，请在目标更新后重新观察",
  management_forward_failed: "目标未能完成上游额度查询，请重新观察",
  invalid_forward_receipt: "管理转发回执缺少可靠的上游状态，请核对目标版本",
  forward_observation_stale: "上游观察已过期或时间无法核实，请重新观察",
  upstream_401: "上游拒绝此授权（401），请在目标中核对授权状态",
  upstream_402: "上游要求付费（402），请核对该账号的订阅和计费状态",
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
  inventory_conflict: "库存状态已变化，请重新读取", inventory_storage_unavailable: "本地存储不可用，请检查目录权限和存储空间",
  candidate_unavailable: "领取时该候选已不符合条件，本轮已跳过。",
  inventory_material_missing: "本地材料文件缺失，请核对备份", inventory_material_unreadable: "材料读取或校验失败，请检查本地文件",
  inventory_commit_uncertain: "库存写入的持久性待核实，请重新读取", inventory_refresh_unsent: "尚未发送库存刷新请求",
};
export const codeText = code => typeof code === "string" ? code : "";
export const knownInventoryReason = code => typeof code === "string" && Object.hasOwn(reasons, code.toLowerCase());
export function reasonText(code, target) {
  const key = codeText(code);
  if (!key) return "未记录原因";
  const value = key.toLowerCase();
  const reason = Object.hasOwn(reasons, value) ? reasons[value] : key;
  return target && ["management_unauthorized", "management_forbidden"].includes(value) ? targetName(target) + " " + reason : reason;
}

// Go persists the selected observation in UTC. Keep all nine fractional
// digits when comparing it, even when two observations share a millisecond.
export function inventoryTime(value) {
  if (typeof value !== "string") return "";
  const fields = /^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?(Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$/.exec(value);
  if (!fields || fields[0] !== value) return "";
  const [, local, fraction = "", zone] = fields;
  const date = new Date(local + "Z");
  // Date.parse can normalize an impossible calendar date into the next month.
  if (!Number.isFinite(date.getTime()) || date.toISOString().slice(0,19) !== local) return "";
  const utc = zone === "Z" ? date : new Date(local + zone);
  if (!Number.isFinite(utc.getTime()) || utc.getUTCFullYear() < 1 || utc.getUTCFullYear() > 9999) return "";
  const time = utc.toISOString().slice(0,19) + "." + fraction.padEnd(9,"0");
  return time === "0001-01-01T00:00:00.000000000" ? "" : time;
}

// These are flags on the receipt itself. A legitimate partial result can
// still contain individual failed or pending rows with precise outcomes.
export function uncertainCleanupReceipt(run) {
  return run?.uncertain === true || run?.outcome === "unknown" || run?.outcome === "not_accepted" ||
    run?.ok === false || run?.success === false;
}

// Selection evidence (including an earlier 401) is never a deletion receipt.
// Old rows can omit the operation reference. A supplied reference must match
// unless CPA explicitly skipped work because of a previous deletion.
export function inconsistentCleanupRow(run, row) {
  if (!row || typeof row.remoteId !== "string" || !row.remoteId) return true;
  if (uncertainCleanupReceipt(run) || uncertainCleanupReceipt(run.cleanupStage)) return true;
  if (run.action === "delete-account") return !consistentSelectedDeletion(run);
  if (row.outcome !== "deleted" && row.code !== "delete_confirmed" && row.code !== "absence_confirmed") return false;
  if (run.target === "cpa" && row.outcome === "not_sent" && row.code === "delete_confirmed" &&
      row.operationId && row.operationId !== run.operationId) return false;
  if (run.action === "cleanup-preview" || row.outcome !== "deleted" ||
      row.operationId !== undefined && row.operationId !== run.operationId ||
      row.verificationCode !== undefined && row.verificationCode !== row.code) return true;
  if (run.target === "cpa" && row.code === "absence_confirmed") return false;
  if (row.code !== "delete_confirmed" || row.httpStatus !== undefined && row.httpStatus !== 0 && row.httpStatus !== 200) return true;
  if (run.target === "cpa") return false;
  return run.target !== "sub2api" || !validSub2AccountId(row.remoteId) ||
    row.repairDecision === "local_absence" && (!row.operationId || row.upstreamStatus !== 401 || !inventoryTime(row.observedAt));
}

// History must stand on its own evidence. A pending request additionally
// pins the account and the observation to the original selection.
export function consistentSelectedDeletion(run, expected) {
  if (uncertainCleanupReceipt(run) || run.target !== "sub2api" || !validSub2AccountId(run.remoteId) || expected && run.remoteId !== expected.remoteId) return false;
  const observed = inventoryTime(expected ? expected.observedAt : run.selectedAt ?? run.cleanupResults?.[0]?.observedAt);
  const matchesTime = value => value === undefined || Boolean(observed && inventoryTime(value) === observed);
  if (!matchesTime(run.selectedAt)) return false;
  if (run.cleanupResults !== undefined && (!Array.isArray(run.cleanupResults) || run.cleanupResults.length !== 1 || !run.cleanupResults[0])) return false;
  const row = run.cleanupResults?.[0];
  if (row && (row.remoteId !== run.remoteId || !matchesTime(row.observedAt))) return false;
  const pending = run.code === "delete_unknown";
  const unsent = run.code === "delete_unsent";
  if (run.code !== "delete_confirmed") {
    if (run.cleaned !== undefined && run.cleaned !== 0 || row?.outcome === "deleted" || row?.code === "delete_confirmed") return false;
    // A live intent can already be unknown. A blocked retry can refer to
    // the earlier operation that must be checked first.
    if (!pending && !unsent) return runInProgress(run) || row?.outcome !== "unknown" && row?.code !== "delete_unknown";
    const count = pending ? 1 : 0;
    if (run.pending !== undefined && run.pending !== count) return false;
    if (!row) return true; // Older counters predate per-account dispatches.
    if (run.cleanupDispatched !== undefined && run.cleanupDispatched !== count ||
        row.operationId !== undefined && row.operationId !== run.operationId) return false;
    return pending ? row.outcome === "unknown" && row.code === "delete_unknown" :
      row.outcome === "not_sent" && (row.code === "not_attempted" || row.code === "delete_unsent");
  }
  // A previous account health check (upstreamStatus) can legitimately
  // have failed. Only the deletion's own HTTP status certifies this result.
  const success = status => status === undefined || status === 0 || status === 200;
  if (run.cleaned !== 1 || run.pending !== undefined && run.pending !== 0 || !success(run.httpStatus)) return false;
  if (!row) return true;
  return (run.cleanupDispatched === undefined || run.cleanupDispatched === 1) &&
    row.operationId === run.operationId && row.outcome === "deleted" && row.code === run.code &&
    success(row.httpStatus) && (!row.verificationCode || row.verificationCode === run.code);
}

export function matchesRun(run, expected) {
  return run?.operationId === expected.id && run.target === expected.target && run.action === expected.action &&
    (expected.action !== "delete-account" || consistentSelectedDeletion(run, expected)) &&
    (expected.action === "manual-upload" || run.policyRevision === expected.policyRevision) && run.configRevision === expected.configRevision;
}

export const isLegacyWaitAction = action => action === "automatic" || action === "auto-maintain";
export const isAccountWaitEnd = code => code === "account_wait_ended" || code === "account_wait_ended_review";
const operationKey = id => typeof id === "string" && /^[A-Za-z0-9_-]{8,96}$/.test(id);
const nonempty = value => typeof value === "string" && value.trim() !== "";
const terminalStates = new Set(["","completed","succeeded","failed","canceled","skipped","interrupted","superseded","not_admitted"]);

// A history link carries only an operation reference. It can start an exact
// read, but cannot confer the right to end a wait on its own.
export function validAccountWaitReference(run, allowLegacyWait = false) {
  return (run?.target === "cpa" || run?.target === "sub2api") &&
    (run.action === "execute" || allowLegacyWait === true && run.legacyWait === true && isLegacyWaitAction(run.action)) &&
    operationKey(run.operationId) && Number.isSafeInteger(run.policyRevision) && run.policyRevision >= 0 && nonempty(run.configRevision);
}

// AccountPreparation omits false exit and persistence flags. An old blank
// display status still needs all three positive facts to prove settlement.
export const terminalPreparationStatus = status => terminalStates.has(status === undefined ? "" : status);
export const terminalAccountPreparation = attempt => terminalPreparationStatus(attempt.status) && attempt.settled === true &&
  attempt.executionDone === true && attempt.persistenceConfirmed === true && (attempt.needsReview === undefined || attempt.needsReview === false);

export function accountDeliveryBinding(run, attempt) {
  const d = attempt?.delivery, c = attempt?.candidate;
  return Boolean(d && c && operationKey(run.operationId) && ["cpa","sub2api"].includes(run.target) &&
    Number.isSafeInteger(run.policyRevision) && run.policyRevision >= 0 && nonempty(run.configRevision) &&
    nonempty(c.sourceId) && nonempty(c.accountId) && operationKey(attempt.childId) && validJobId(attempt.jobId) &&
    d.parentOperationId === run.operationId && d.operationId === attempt.childId && d.target === run.target &&
    d.policyRevision === run.policyRevision && d.configRevision === run.configRevision &&
    d.sourceId === c.sourceId && d.accountId === c.accountId && d.jobId === attempt.jobId && c.jobId === attempt.jobId);
}

// An unsent preparation has only its original owner. Once a send intent
// exists, the separately journaled delivery also binds the payload and user.
function waitDelivery(run, attempt) {
  if (!accountDeliveryBinding(run,attempt)) return false;
  const d = attempt.delivery;
  if (!nonempty(d.instance) || typeof d.marker !== "string" || !/^tosub2-upload-v1-[a-f0-9]{64}$/.test(d.marker)) return false;
  if (d.digest === undefined) {
    return (d.outcome === "" || d.outcome === "not_sent") && !attempt.transferPending &&
      d.remoteId === undefined && d.uploadedAt === undefined && d.confirmedAt === undefined && d.confirmedRemoteId === undefined &&
      attempt.readbackAt === undefined && attempt.readbackCode !== "remote_binding_confirmed";
  }
  if (typeof d.digest !== "string" || !/^[a-f0-9]{64}$/i.test(d.digest) || !nonempty(d.code) ||
      !nonempty(d.userId) || !nonempty(d.workspaceId) || !nonempty(d.email) || !nonempty(attempt.candidate.email) ||
      d.email.toLowerCase() !== attempt.candidate.email.toLowerCase()) return false;
  if (d.outcome === "saved") {
    if (!nonempty(d.remoteId) || !inventoryTime(d.uploadedAt)) return false;
  } else if (d.uploadedAt !== undefined || !["not_sent","unknown","rejected","dispatching"].includes(d.outcome)) return false;
  if (d.confirmedAt !== undefined || d.confirmedRemoteId !== undefined) {
    if (!inventoryTime(d.confirmedAt) || !nonempty(d.confirmedRemoteId) || !["unknown","dispatching"].includes(d.outcome) ||
        d.remoteId && d.remoteId !== d.confirmedRemoteId) return false;
  }
  return attempt.readbackCode !== "remote_binding_confirmed" || Boolean(d.confirmedAt &&
    inventoryTime(d.confirmedAt) === inventoryTime(attempt.readbackAt) && attempt.readbackRemoteId === d.confirmedRemoteId);
}

// An advance reservation and a credential claim must not take ownership
// of an unrelated account's child identifier.
function waitOwners(run, owners) {
  if (run.claims !== undefined && (!Array.isArray(run.claims) || run.claims.some(c => owners.has(c?.operationId)))) return false;
  if (run.advanceUploads === undefined) return true;
  if (!Array.isArray(run.advanceUploads)) return false;
  for (const row of run.advanceUploads) {
    if (row?.source !== "account") continue;
    const d = owners.get(row.operationId);
    if (!d || row.id !== d.sourceId || row.accountId !== d.accountId || row.jobId !== d.jobId || row.email !== d.email) return false;
    if (row.verificationCode === "remote_binding_confirmed" && (!d.confirmedAt || d.confirmedRemoteId !== row.remoteId)) return false;
    if (["saved","rejected"].includes(row.outcome) && (row.outcome !== d.outcome || row.remoteId !== d.remoteId ||
        row.httpStatus !== d.httpStatus || row.code !== d.code && row.code !== "local_commit_pending")) return false;
    owners.delete(row.operationId);
  }
  return true;
}

export const hasPendingAccountTransfer = run => Array.isArray(run?.accountAttempts) && run.accountAttempts.some(a => a?.transferPending === true);
const waitStage = value => Boolean(value && typeof value === "object" && !Array.isArray(value));

// A waiting login is the last, unsent child. An interrupted handoff needs
// the opposite proof: every worker exited and the last delivery is recorded.
// The server still checks its private index and live leases on explicit POST.
export function validAccountWaitReceipt(run) {
  const attempts = run?.accountAttempts;
  if (!Array.isArray(attempts) || !attempts.length || run.action !== "execute" && !isLegacyWaitAction(run.action) ||
      run.action === "auto-maintain" && (!waitStage(run.cleanupStage) || !waitStage(run.replenishStage))) return false;
  const ending = isAccountWaitEnd(run.code);
  if (ending) {
    const finished = inventoryTime(run.finishedAt), started = inventoryTime(run.at);
    if (!finished || !started || finished < started) return false;
  } else if (run.finishedAt !== undefined || !["waiting_account","interrupted_check_receipts"].includes(run.code)) return false;
  const owners = new Map(), last = attempts.at(-1);
  for (const a of attempts) {
    if (!waitDelivery(run,a) || owners.has(a.childId) || a.transferPending !== undefined && typeof a.transferPending !== "boolean") return false;
    owners.set(a.childId,a.delivery);
    if (a === last) continue;
    const prior = a.delivery;
    if (!terminalAccountPreparation(a) || a.transferPending || ["","unknown","dispatching"].includes(prior.outcome) ||
        prior.outcome === "not_sent" && prior.code === "not_attempted") return false;
  }
  if (!waitOwners(run,owners)) return false;
  const d = last.delivery;
  if (run.code === "waiting_account") return !last.transferPending && d.outcome === "";
  if (!d.outcome || d.outcome === "not_sent" && d.code === "not_attempted") return false;
  if (last.transferPending) {
    return (!ending || run.code === "account_wait_ended_review") && terminalAccountPreparation(last) &&
      last.authorizationSaved === true && d.outcome !== "dispatching";
  }
  if (!ending) return false;
  // An explicit release may discover an independent delivery or an absent
  // child. Only a review receipt can leave the original result uncertain.
  return run.code === "account_wait_ended_review" || terminalAccountPreparation(last) &&
    d.code !== "account_wait_ended_review" && (!["unknown","dispatching"].includes(d.outcome) || Boolean(d.confirmedAt));
}

export function interruptedAccountTransfer(run) {
  return run?.code === "interrupted_check_receipts" && validAccountWaitReceipt(run);
}

// Only the pending login can gain a new preparation and original response.
// Earlier results and the failed handoff are immutable. Later readbacks are
// independent of those facts and may supply additional evidence.
const sameFields = (a,b,fields) => fields.every(key => a[key] === b[key]);
export function sameAccountWait(original, current) {
  if (!validAccountWaitReceipt(original) || !validAccountWaitReceipt(current) ||
      !sameFields(original,current,["operationId","target","action","policyRevision","configRevision","at"]) ||
      original.accountAttempts.length !== current.accountAttempts.length) return false;
  return original.accountAttempts.every((a,index) => {
    const b = current.accountAttempts[index];
    if (a.childId !== b.childId || Boolean(a.transferPending) !== Boolean(b.transferPending) ||
        !sameFields(a.candidate,b.candidate,["sourceId","accountId","jobId","email","operationAt","authorizationId"]) ||
        !sameFields(a.delivery,b.delivery,["instance","marker"])) return false;
    if (index === original.accountAttempts.length-1 && original.code === "waiting_account") return true;
    return sameFields(a,b,["status","operationAt","authorizationId","authorizationSaved","code"]) &&
      sameFields(a.delivery,b.delivery,["digest","email","userId","workspaceId","outcome","code","httpStatus","remoteId","uploadedAt"]);
  });
}

export function canReviewAccountWait(run, allowLegacyWait = false) {
  return validAccountWaitReference(run,allowLegacyWait) && run.finishedAt === undefined && validAccountWaitReceipt(run);
}

export const validManualAccountWait = run => canReviewAccountWait(run);

export const runInProgress = run => run?.action === "pool-inspection" ? pipelineInProgress(run) : run?.code === "started" || run?.code === "running" || run?.code === "waiting_account";

export function runFinished(run) {
  if (run?.action === "delete-account" && !consistentSelectedDeletion(run)) return false;
  if (isAccountWaitEnd(run?.code)) return validAccountWaitReceipt(run);
  if (hasPendingAccountTransfer(run)) return false;
  // An interrupted selected deletion is terminal when its local operation
  // lease has ended. Its exact finish time is unavailable after a restart.
  if (run?.action === "delete-account" && run.finishedAt === undefined &&
      (run.code === "delete_unknown" || run.code === "delete_unsent")) return true;
  return typeof run?.code === "string" && run.code !== "" && run.code.trim() === run.code &&
    !runInProgress(run) && run.code !== "interrupted_check_receipts" && Boolean(inventoryTime(run.finishedAt));
}

// A target-scoped parent ID has at most one direct receipt. Some older
// readers omit total. Present counters must agree with the complete page.
export async function readInventoryReceipt(token, expected, signal) {
  const {target,id,action} = expected;
  const params = new URLSearchParams({target, operationId:id, page:1, pageSize:1});
  const resource = isLegacyWaitAction(action) ? "pool-runs" : "runs";
  const {items,total} = await inventoryRequest(token, resource + "?" + params, {signal});
  if (!Array.isArray(items) || items.length > 1 || total !== undefined && total !== items.length ||
      items.length && (!items[0] || typeof items[0] !== "object" || Array.isArray(items[0]))) {
    throw new Error("本地回执的条数或内容不符，请按原操作编号再次核对。");
  }
  const item = items[0];
  if (isLegacyWaitAction(action) && item?.action === "pool-inspection") {
    // A migrated cycle can own the original operation by the time its
    // response is read back. Only its exact child can settle this local
    // check. A nested receipt never grants independent resolution rights.
    if (!validPipelineRun(item,inventoryTime) || !matchesRun(item.maintenanceRun,expected)) {
      throw new Error("巡检记录与原补号回执不一致，请按原操作编号重新核对。");
    }
    const {legacyWait, ...receipt} = item.maintenanceRun;
    return receipt;
  }
  return item ?? null;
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

// A truncated page is not an empty page. The two lists share pagination,
// but run identifiers are scoped by target and a child search may return its parent.
export function validInventoryPage(value, resource, page, pageSize, target, activity = "") {
  const {items, total, counts} = value || {};
  // An older server may ignore a filter and return an unfiltered page.
  if (resource === "pool-runs" || resource === "runs") {
    if (activity === "" ? value?.activity !== undefined :
        typeof activity !== "string" || !Object.hasOwn(historyActivities, activity) || value?.activity !== activity) return false;
  }
  if (!Number.isSafeInteger(total) || total < 0 || !Array.isArray(items) ||
      items.length !== Math.min(pageSize, Math.max(0, total - (page - 1) * pageSize))) return false;
  const remaining = resource === "items" ? Object.create(null) : null;
  if (remaining) {
    if (value.page !== page || value.pageSize !== pageSize || !counts ||
        typeof counts !== "object" || Array.isArray(counts)) return false;
    let all = 0;
    for (const [state, n] of Object.entries(counts)) {
      if (!Number.isSafeInteger(n) || n < 0) return false;
      remaining[state] = n;
      all += n;
    }
    if (!Number.isSafeInteger(all) || all < total) return false;
  }
  const seen = new Set();
  for (const row of items) {
    if (resource === "items") {
      if (!validItemId(row?.id) || !Number.isSafeInteger(row.revision) || row.revision < 1 ||
          typeof row.state !== "string" || !row.state || !(remaining[row.state] > 0)) return false;
      // Counts cover the whole warehouse, even on a filtered page.
      remaining[row.state]--;
    } else if (!["cpa","sub2api"].includes(row?.target) || (target && row.target !== target) ||
               typeof row.operationId !== "string" || !row.operationId) return false;
    if (row?.action === "pool-inspection" && (resource !== "pool-runs" || !validPipelineRun(row, inventoryTime))) return false;
    const id = resource === "items" ? row.id : row.target + "/" + row.operationId;
    if (seen.has(id)) return false;
    seen.add(id);
  }
  return true;
}

// A reader belongs to one mounted path, token and refresh generation. The
// only retained object is the last view. It never enters browser storage.
export function createInventoryReader(token, path, accept) {
  const view = {accept};
  return signal => inventoryRequest(token, path, {signal, view});
}

// Only the local, authenticated API receives material. Never promote service
// response bodies, filenames or upstream exception messages to diagnostics.
export async function inventoryRequest(token, path, { method = "GET", body, signal, download = false, view } = {}) {
  const isForm = typeof FormData !== "undefined" && body instanceof FormData;
  const write = method !== "GET";
  const poolHistory = path === "pool-runs" || path.startsWith("pool-runs?");
  if (poolHistory && (write || download || body !== undefined)) throw new Error("巡检历史只支持读取，请重新打开记录页面。");
  const endpoint = poolHistory ? "/api/pool-monitor/runs" + path.slice("pool-runs".length) : "/api/inventory/" + path;
  const headers = { "X-Console-Token": token };
  const validate = view && !write && !download;
  const prior = validate && view.last;
  if (validate) headers["X-Inventory-Validate"] = "1";
  if (prior) headers["If-None-Match"] = prior.tag;
  if (body !== undefined && !isForm) headers["Content-Type"] = "application/json";
  let response;
  try {
    response = await fetch(endpoint, {
      method, headers, signal, redirect: "error", cache: "no-store", credentials: "same-origin",
      body: body === undefined || isForm ? body : JSON.stringify(body),
    });
  } catch (error) {
    if (!write && signal?.aborted) throw error;
    throw requestError(0, write);
  }
  const tag = validate && response.headers?.get?.("ETag");
  const noStore = tag && response.headers.get("Cache-Control")?.split(",").some(part => part.trim().toLowerCase() === "no-store");
  if (response.status === 304) {
    if (prior && noStore && tag === prior.tag && !signal?.aborted) return prior.data;
    throw requestError(0, write);
  }
  if (download && response.ok) {
    if (!response.headers.get("Content-Type")?.includes("application/json") ||
        !response.headers.get("Cache-Control")?.toLowerCase().includes("no-store")) throw requestError(0, false);
    try {
      return {blob: await response.blob(), filename: downloadFilename(response.headers.get("Content-Disposition"))};
    } catch { throw requestError(0, false); }
  }
  let value;
  try {
    value = !write && /^items\/[a-f0-9]{64}$/.test(path)
      ? JSON.parse(await response.text(), readItemVersion)
      : await response.json();
  } catch { throw requestError(response.status, write); }
  if (!response.ok || !value || typeof value !== "object") {
    throw requestError(response.status, write, value);
  }
  if (validate && !signal?.aborted) {
    if (view.accept && !view.accept(value)) throw new Error("列表内容或分页信息待核实，请重新读取。");
    view.last = noStore && /^"[0-9a-f]{64}"$/.test(tag) ? {tag, data:value} : null;
  }
  return value;
}

function requestError(status, write, receipt) {
  const code = codeText(receipt?.code || receipt?.error?.code);
  const notAccepted = receipt?.outcome === "not_accepted" && receipt?.uncertain !== true;
  const uncertain = write && !notAccepted && (receipt?.uncertain === true || receipt?.outcome === "unknown" ||
    !status || status < 400 || status >= 500 || status === 408);
  const messages = {401: "控制台授权已过期，请重新连接。", 403: "控制台拒绝了此请求，请核对访问权限。", 404: "暂未找到这条记录。", 413: "本批材料超过大小或条数上限。", 422: "提交内容未通过校验。"};
  const reason = knownInventoryReason(code) ? reasonText(code) : "";
  let message = reason || messages[status] || (status ? "请求未完成（HTTP " + status + "）。" : "连接中断，暂时无法读取状态。");
  if (notAccepted && write) message = "本次操作未受理。" + message;
  if (uncertain && !(receipt?.outcome === "accepted" && reason)) message = "提交结果待核实。请读取本地回执后再操作。" + reason;
  if (status >= 500 && !message.includes("HTTP " + status)) message += "（HTTP " + status + "）";
  const error = new Error(message);
  error.status = status;
  error.consoleDenied = (status === 401 || status === 403) && (code === "console_unauthorized" || code === "console_origin_denied");
  error.uncertain = uncertain;
  return error;
}

// Preserve the canonical int64 account ID. Converting it to Number can
// silently associate an upload or a selected deletion with another account.
export const validSub2AccountId = id => typeof id === "string" && /^[1-9]\d{0,18}$/.test(id) &&
  (id.length < 19 || id <= "9223372036854775807");
export const validItemId = id => typeof id === "string" && /^[a-f0-9]{64}$/.test(id);
const unverifiedItem = id => ({id, readError:"库存编号、版本或状态尚未核实。"});
const readFailureCodes = new Set(["inventory_not_found", "inventory_unavailable", "inventory_commit_uncertain"]);
function checkedItem(id, item, batched) {
  if (item?.id !== id) return unverifiedItem(id);
  if (Object.hasOwn(item,"readError")) {
    return readFailureCodes.has(item.readError) ? {id,readError:reasonText(item.readError)} : unverifiedItem(id);
  }
  const requested = item.removalRequestedAt === undefined ? undefined : inventoryTime(item.removalRequestedAt);
  const removed = item.removedAt === undefined ? undefined : inventoryTime(item.removedAt);
  if (!Number.isSafeInteger(item.revision) || item.revision < 1 || !Number.isSafeInteger(item.generation) || item.generation < 1 ||
      typeof item.state !== "string" || !Object.hasOwn(inventoryStates,item.state) ||
      requested === "" || removed === "" || removed && (!requested || removed < requested)) return unverifiedItem(id);
  if (batched) {
    const {actions,compatible} = item;
    if (typeof item.email !== "string" || !item.email || typeof item.scopedReferences !== "boolean" ||
        typeof item.useTargetSettings !== "boolean" || !actions ||
        !["upload","repeatUpload","download","remove","activate"].every(key => typeof actions[key] === "boolean") ||
        compatible !== null && (!Array.isArray(compatible) || !compatible.every(target => target === "cpa" || target === "sub2api")) ||
        item.removalRequestedAt && (actions.upload || actions.download || actions.activate || actions.remove !== !item.removedAt)) {
      return unverifiedItem(id);
    }
  }
  return item;
}

async function readIndividualItems(token, ids, signal) {
  const values = [];
  for (let offset = 0; offset < ids.length; offset += 8) {
    if (signal?.aborted) return [];
    const group = ids.slice(offset, offset + 8);
    let denied = "";
    const rows = await Promise.all(group.map(async id => {
      try {
        return checkedItem(id, await inventoryRequest(token,"items/" + id, {signal}), false);
      } catch (error) {
        if (error.consoleDenied) denied = error.message;
        return {id,readError:error.message};
      }
    }));
    values.push(...rows);
    // Only a console-wide denial can rule out the next group. Keep the
    // completed siblings and mark all unrequested positions as unread.
    if (denied) {
      for (let i = values.length; i < ids.length; i++) values.push({id:ids[i],readError:denied + "此项尚未读取。"});
      break;
    }
  }
  return signal?.aborted ? [] : values;
}

// The batch endpoint returns one result per position. An ambiguous or failed
// read must not confirm a deletion, a new version or a matching queue state.
export async function readInventoryItems(token, ids, signal) {
  if (signal?.aborted || !ids.length) return [];
  if (!ids.every(validItemId) || new Set(ids).size !== ids.length) return ids.map(unverifiedItem);
  if (ids.length <= 8) return readIndividualItems(token, ids, signal);
  const values = [];
  for (let offset = 0; offset < ids.length; offset += 100) {
    const group = ids.slice(offset, offset + 100);
    let response;
    try {
      response = await inventoryRequest(token,"item-states?ids=" + group.join(","), {signal});
    } catch (error) {
      if (signal?.aborted) return [];
      // Only an absent endpoint on an older console permits a fallback.
      if (offset === 0 && error.status === 404) return readIndividualItems(token, ids, signal);
      const denied = error.status === 401 || error.status === 403;
      for (const id of denied ? ids.slice(offset) : group) values.push({id,readError:error.message});
      if (denied) break;
      continue;
    }
    if (signal?.aborted) return [];
    const rows = Array.isArray(response.items) && response.items.length <= group.length ? response.items : [];
    const seen = new Set(), duplicates = new Set();
    for (const row of rows) {
      if (!row?.id) continue;
      if (seen.has(row.id)) duplicates.add(row.id);
      else seen.add(row.id);
    }
    for (const [i,id] of group.entries()) {
      values.push(duplicates.has(id) ? unverifiedItem(id) : checkedItem(id, rows[i], true));
    }
  }
  return values;
}
