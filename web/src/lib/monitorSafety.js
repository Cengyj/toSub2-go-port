// Only known, local messages are rendered, even if a response is malformed.
const reasons = new Map([
  ["account_unconfirmed", "账号监控配置无法核实，已阻止新的自动任务。请核对本地配置与版本。"],
  ["maintenance", "服务正在维护，新的自动任务已暂停。"],
]);

export function monitorPauseMessage(reason) {
  if (reason === undefined) return "";
  return reasons.get(reason) || null;
}
