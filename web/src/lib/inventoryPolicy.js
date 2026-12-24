export const fields = {
  targetCount: ["目标正常数量", "条", 1, 100000],
  thresholdPercent: ["合计剩余额度阈值", "%", 0, 1000000000],
  intervalMinutes: ["巡检间隔", "分钟", 1, 10080],
  cooldownMinutes: ["两轮补充间隔", "分钟", 0, 10080],
  roundLimit: ["单轮补充上限", "条", 1, 100],
  totalLimit: ["远端记录总量上限", "条", 1, 100000],
  cleanupLimit: ["单轮清理上限", "条", 1, 100],
  lifetimeMinutes: ["上传后预计存活", "分钟", 1, 5256000],
  leadMinutes: ["提前补充时间", "分钟", 1, 5256000],
  advancePercent: ["提前补充比例", "%", 0, 100],
};

export const defaultReview = {enabled:false, count:1, intervalSeconds:10};
export const sourcePreferences = {credentials_first:"凭证优先", accounts_first:"账号优先"};

const switches = ["enabled","countEnabled","quotaEnabled","advanceEnabled","refreshEnabled","cleanupEnabled"];
const fieldDefault = key => key === "advancePercent" ? 50 : 0;
const numericFields = Object.entries(fields);
const optionalTime = (key, policy) => (key === "lifetimeMinutes" || key === "leadMinutes") && !policy.advanceEnabled;

// The unified editor, its save receipt and the parent inspection history all
// carry a complete policy. Never apply legacy form defaults to partial evidence.
export function validUnifiedInventoryPolicy(policy, target) {
  if (!policy || !Number.isSafeInteger(policy.revision) || policy.revision < 0 ||
    policy.configRevision !== undefined && typeof policy.configRevision !== "string" ||
    policy.quotaBasis !== "sum" || policy.advanceVersion !== 1 || !["all", "project"].includes(policy.sourceScope) ||
    typeof policy.sourcePreference !== "string" || !Object.hasOwn(sourcePreferences, policy.sourcePreference) ||
    switches.some(key => typeof policy[key] !== "boolean") ||
    target === "cpa" && !["terminal", "upstream_status"].includes(policy.cpaCleanupMode)) return false;
  for (const [key, [, , minimum, maximum]] of numericFields) {
    const value = policy[key];
    if (!Number.isInteger(value) || value < (optionalTime(key, policy) ? 0 : minimum) || value > maximum) return false;
  }
  const review = policy.preUploadReview;
  return typeof review?.enabled === "boolean" && Number.isInteger(review.count) && review.count >= 1 && review.count <= 10 &&
    Number.isInteger(review.intervalSeconds) && review.intervalSeconds >= 1 && review.intervalSeconds <= 60 &&
    (!review.enabled || review.count * review.intervalSeconds * policy.roundLimit <= 300) &&
    (!policy.advanceEnabled || policy.leadMinutes < policy.lifetimeMinutes) &&
    (!policy.enabled || policy.countEnabled || policy.quotaEnabled || policy.advanceEnabled);
}

// Saving can also be initiated outside the native form. Keep the same bounds
// there, including retained values in collapsed or disabled advanced fields.
export function inventoryPolicyError(policy, target) {
  if (!policy) return "";
  for (const [key, [label, unit, minimum, maximum]] of numericFields) {
    const raw = policy[key] ?? fieldDefault(key);
    const value = Number(raw);
    const optional = optionalTime(key, policy);
    const min = optional ? 0 : minimum;
    if ((!optional && raw === "") || !Number.isInteger(value) || value < min || value > maximum) {
      return `${label}须为 ${min} 至 ${maximum} ${unit}的整数。`;
    }
  }
  if (!["all", "project"].includes(policy.sourceScope || "all")) return "请选择有效的统计数据来源。";
  if (!Object.hasOwn(sourcePreferences, policy.sourcePreference || "credentials_first")) return "请选择有效的补号来源优先级。";
  if (target === "cpa" && !["terminal", "upstream_status"].includes(policy.cpaCleanupMode || "terminal")) return "请选择有效的 CPA 清理条件。";
  return "";
}

export function policyBody(target, draft, configRevision) {
  const result = {revision:draft.revision, configRevision, quotaBasis:"sum", sourceScope:draft.sourceScope || "all",
    sourcePreference:draft.sourcePreference || "credentials_first", advanceVersion:1};
  if (target === "cpa") result.cpaCleanupMode = draft.cpaCleanupMode || "terminal";
  const review = draft.preUploadReview || defaultReview;
  result.preUploadReview = {enabled:review.enabled === true, count:Number(review.count), intervalSeconds:Number(review.intervalSeconds)};
  for (const key of switches) result[key] = draft[key] === true;
  for (const [key] of numericFields) result[key] = Number(draft[key] ?? fieldDefault(key));
  return result;
}
export function matchesPolicy(policy, desired) {
  const savedReview = policy?.preUploadReview || defaultReview;
  return policy?.quotaBasis === desired.quotaBasis && policy.advanceVersion === desired.advanceVersion &&
    Object.entries(desired.preUploadReview || defaultReview).every(([key,value]) => savedReview[key] === value) &&
    Number.isSafeInteger(policy.revision) && policy.revision === desired.revision + 1 && policy.configRevision === desired.configRevision &&
    (!desired.cpaCleanupMode || (policy.cpaCleanupMode || "terminal") === desired.cpaCleanupMode) &&
    (!desired.sourcePreference || policy.sourcePreference === desired.sourcePreference) &&
    (policy.sourceScope || "all") === desired.sourceScope && switches.every(key => policy[key] === desired[key]) &&
    numericFields.every(([key]) => (policy[key] ?? fieldDefault(key)) === desired[key]);
}

