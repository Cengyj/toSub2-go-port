export const UPLOAD_TARGET_PREFERENCE_KEY = "tosub2.upload-target-v1";
export const sub2UploadEffect = "已有账号将更新授权，并按服务配置调整密钥可管理的号池。";
export const cpaUploadEffect = "使用当前优先级和权重上传。已有同名授权文件时，仅更新本工具上传且账号身份匹配的文件。";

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
