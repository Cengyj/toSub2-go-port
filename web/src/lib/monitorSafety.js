// Only known, local messages are rendered, even if a response is malformed.
const reasons = new Map([
  ["mode_conflict", "两种模式都已开启自动任务。为避免同时执行，已暂停两种模式的新自动任务。已开始的操作仍可结案。"],
  ["account_unconfirmed", "账号监控配置无法核实，已阻止新的自动任务。请核对本地配置与版本。"],
  ["inventory_unconfirmed", "凭证策略或巡检目标无法核实，已阻止新的自动任务。请核对本地配置与权限。"],
  ["maintenance", "服务正在维护，新的自动任务已暂停。"],
]);

export function monitorPauseMessage(reason) {
  if (reason === undefined) return "";
  return reasons.get(reason) || null;
}

export function validMonitorSelection(value) {
  return Boolean(value && Number.isSafeInteger(value.revision) && (value.target === "" ? value.revision === 0 :
    ["cpa", "sub2api"].includes(value.target) && value.revision > 0));
}
