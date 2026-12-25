import { apiFetch } from "./console.js";
import { parseNonzeroRFC3339 } from "./accountExpiration.js";
import { compareRequestTime } from "./accountHTTP.js";
import { credentialResponseIsCurrent, isCredentialSubject, sameAccountRecord } from "./accountSubject.js";
import { inventoryStates, validItemId } from "./inventory.js";

export function sameLabelRecord(subject, current) {
  if (!subject || !current || subject.type !== current.type) return false;
  if (!isCredentialSubject(subject)) return sameAccountRecord(subject, current);
  return subject.id === current.id && subject.generation === current.generation &&
    subject.authorizationRevision === current.authorizationRevision && subject.recordId === current.recordId &&
    subject.workspace === current.workspace && subject.userId === current.userId && subject.email === current.email;
}

// Off-page selection records carry identity, but omit editable display fields.
// They cannot prove that an override was cleared or a label is false.
export function hasPlanValue(subject, field) {
  if (field === "planDegraded") return typeof subject?.planDegraded === "boolean";
  return subject?.rotationAt === "" || !!parseNonzeroRFC3339(subject?.rotationAt);
}

export function canEditPlanLabels(subject) {
  if (!hasPlanValue(subject, "rotationAt")) return false;
  if (subject.type !== "credential") {
    return typeof subject.id === "string" && !!subject.id && typeof subject.email === "string" && !!subject.email.trim() &&
      typeof subject.createdAt === "string" && Number.isFinite(Date.parse(subject.createdAt));
  }
  return isCredentialSubject(subject) && subject.id === "credential:" + subject.recordId &&
    validItemId(subject.authorizationRevision) && subject.canEditExpiration === true &&
    Number.isSafeInteger(subject.revision) && subject.revision > 0 && Number.isSafeInteger(subject.generation) && subject.generation > 0;
}

// Relative hours measure elapsed time, even when the local clock jumps or repeats.
// Absolute picker values instead stay in local wall time for server-side DST checks.
export function rotationAfterHours(hours, now) {
  const count = Number(hours);
  if (!Number.isSafeInteger(count) || count <= 0) return "";
  const date = new Date(now + count * 3600000);
  return date.getUTCFullYear() <= 9999 && date.getFullYear() <= 9999 ? date.toISOString() : "";
}

function matchesRotation(saved, requested) {
  if (requested === "") return saved === "";
  if (!parseNonzeroRFC3339(saved)) return false;
  return !!parseNonzeroRFC3339(requested) && compareRequestTime(saved, requested) === 0;
}

// The plan controls have their own preconditions. Neither reads nor writes
// the separate manual or subscription expiration shown in the table.
export async function savePlanMetadata(token, subject, change, signal) {
  const credential = isCredentialSubject(subject);
  const rotation = Object.hasOwn(change, "rotationAt");
  if (!canEditPlanLabels(subject) || (!rotation && (typeof subject.planDegraded !== "boolean" || typeof change.planDegraded !== "boolean"))) {
    throw Object.assign(new Error("记录不完整，请重新读取后再修改。"), {status:409});
  }
  const {id, email, createdAt, rotationAt, planDegraded, revision, generation} = subject;
  const path = credential ? "/api/inventory/items/" + encodeURIComponent(subject.recordId) : "/api/jobs/" + encodeURIComponent(id);
  const expected = credential ? {revision, generation} : {account:{id, email, createdAt, ...(rotation ? {rotationAt} : {planDegraded})}};
  const value = rotation ? {rotationAt:change.rotationAt, timeZone:change.timeZone} : {planDegraded:change.planDegraded};
  const data = await apiFetch(token, path + (rotation ? "/rotation" : "/plan-degradation"), {
    method:"POST", signal, body:JSON.stringify({...expected, ...value}),
  });
  const saved = credential ? data?.item : data?.job;
  const identity = credential
    ? credentialResponseIsCurrent(saved, subject) && saved.revision === subject.revision + 1 &&
      typeof saved.state === "string" && Object.hasOwn(inventoryStates, saved.state)
    : sameAccountRecord(subject, saved);
  if (!identity || data.error || data.uncertain !== undefined && data.uncertain !== false ||
      data.ok !== undefined && data.ok !== true || data.outcome !== undefined && data.outcome !== "completed" ||
      !(rotation ? matchesRotation(saved.rotationAt, change.instant ?? value.rotationAt) : saved.planDegraded === value.planDegraded)) {
    throw new Error("保存回执与提交不符，请重新读取本地记录。");
  }
  return saved;
}
