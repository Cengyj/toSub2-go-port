export const UPLOAD_TARGET_PREFERENCE_KEY = "tosub2.upload-target-v1";
export const sub2UploadEffect = "已有账号将更新授权，并按服务配置调整密钥可管理的号池。";

export function sub2UploadGroupDetail(groupIds) {
  if (!Array.isArray(groupIds) || !groupIds.every(id => /^\d+$/.test(id) && Number.isSafeInteger(Number(id)) && Number(id) > 0)) return "";
  const groups = [...new Set(groupIds.map(Number))];
  return groups.length ? "号池 " + groups.map(id => "#" + id).join("、") : "服务配置未指定号池";
}

export function normalizeUploadTarget(value) { return value === "cpa" ? "cpa" : "sub2api"; }
export function uploadTargetLabel(value) { return normalizeUploadTarget(value) === "cpa" ? "CPA" : "Sub2API"; }
export function readUploadTargetPreference() {
  try { return normalizeUploadTarget(window.localStorage.getItem(UPLOAD_TARGET_PREFERENCE_KEY)); }
  catch { return "sub2api"; }
}
export function saveUploadTargetPreference(value) {
  try { window.localStorage.setItem(UPLOAD_TARGET_PREFERENCE_KEY, normalizeUploadTarget(value)); return true; }
  catch { return false; }
}
export function uploadTargetConflict(target, authorizationMethod) {
  return (target === "cpa" || target === "sub2api") && authorizationMethod === "bps";
}
export function uploadAuthorizationHelp(target) {
  return target === "cpa"
    ? "CPA 仅支持 ChatGPT / Codex 授权。请选择 ChatGPT 授权方式，或关闭自动上传。"
    : "Sub2API 受限导入无法设置 BPS 路由。请选择 ChatGPT 授权方式，或关闭自动上传以保存本地 BPS 授权。";
}
