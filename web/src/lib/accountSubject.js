// A query subject contains authorization observations and capabilities only.
// Inventory records never become jobs or acquire login workflow operations.
export function inventorySubject(item) {
  if (!item) return null;
  const verified = typeof item.authorizationRevision === "string" && Boolean(item.authorizationRevision.trim())
    && item.authorizationMethod === "chatgpt";
  return {
    type: "credential", id: "credential:" + item.id, recordId: item.id,
    email: item.email || "", userId: item.userId || "", workspace: item.workspace || "",
    authorizationMethod: item.authorizationMethod,
    revision: item.revision, generation: item.generation, authorizationRevision: item.authorizationRevision,
    planType: item.plan, manualExpiresAt: item.manualExpiresAt,
    subscriptionExpiresAt: item.subscriptionExpiresAt,
    subscriptionPlanCheckedAt: item.subscriptionPlanCheckedAt,
    subscriptionPlanSource: item.subscriptionPlanSource, subscriptionPlanStale: item.subscriptionPlanStale,
    canDownload: item.actions?.download === true,
    canQuery: verified && item.canQuery === true, canCheck: verified && item.canCheck === true,
    canRefreshSubscription: verified && item.canRefreshSubscription === true,
    canEditExpiration: verified && item.canEditExpiration === true,
    queryUnavailableReason: item.queryUnavailableReason,
    checkUnavailableReason: item.checkUnavailableReason,
    subscriptionRefreshUnavailableReason: item.subscriptionRefreshUnavailableReason,
    expirationEditUnavailableReason: item.expirationEditUnavailableReason,
    accountRequestObservations: item.accountRequestObservations,
  };
}

// Only legacy account lists may omit the method. Explicitly unsupported
// grants can be replaced by a fresh login, never used for a new request.
export const unsupportedGrant = subject => subject?.authorizationMethod !== undefined && subject.authorizationMethod !== "chatgpt";

export const isCredentialSubject = subject => subject?.type === "credential" && /^credential:[a-f0-9]{64}$/.test(subject.id || "");

// Checkmarks belong to the record. An action or a result must additionally
// belong to the same operation. Never round the server's nanosecond times.
const accountEmail = job => (job.email || "").trim().toLowerCase();
export function sameAccountRecord(a, b) {
  return Boolean(a && b && a.id === b.id && a.createdAt === b.createdAt && accountEmail(a) === accountEmail(b));
}

export function sameAccountOperation(a, b) {
  return sameAccountRecord(a, b) && a.authorizationMethod === b.authorizationMethod &&
    a.attempt === b.attempt && a.lastOperationAt === b.lastOperationAt;
}

export function subjectAuthorizationKey(subject) {
  const credential = isCredentialSubject(subject);
  return JSON.stringify([subject?.type || "account", subject?.id || "", subject?.authorizationMethod || "",
    subject?.authorizationRevision ?? (credential ? subject.generation : ""),
    ...(!subject || credential ? [] : [accountEmail(subject), subject.createdAt, subject.attempt, subject.lastOperationAt])]);
}

// The server's observation ID can be reused by a later account operation.
// Keep the directory identity at publication with each row, outside its JSON.
const observedSubject = Symbol("observedSubject");

export function subjectSnapshot(subject, snapshot) {
  if (!subject || snapshot?.id !== subject.id || snapshot.authorizationMethod !== undefined && snapshot.authorizationMethod !== subject.authorizationMethod) return undefined;
  if (observedSubject in snapshot && snapshot[observedSubject] !== subjectAuthorizationKey(subject)) return undefined;
  if (isCredentialSubject(subject) && (typeof subject.authorizationRevision !== "string" || !subject.authorizationRevision
    || snapshot.authorizationRevision !== subject.authorizationRevision)) return undefined;
  if (subject.authorizationRevision && snapshot.authorizationRevision !== subject.authorizationRevision) return undefined;
  return snapshot;
}

export function subjectSnapshots(subjects, snapshots, {requireAuthorizationMethod = false} = {}) {
  const index = new Map((subjects || []).map(subject => [subject.id, subject]));
  const result = [];
  for (const [id, snapshot] of Object.entries(snapshots)) {
    const subject = index.get(id);
    if (!subject) {
      if (!index.size && !id.startsWith("credential:") && snapshot && !(observedSubject in snapshot)) result.push([id, snapshot]);
      continue;
    }
    if (requireAuthorizationMethod && snapshot?.authorizationMethod !== subject.authorizationMethod || !subjectSnapshot(subject, snapshot)) continue;
    result.push([id, observedSubject in snapshot ? snapshot : { ...snapshot, [observedSubject]: subjectAuthorizationKey(subject) }]);
  }
  return Object.fromEntries(result);
}

export function subjectAuthorizationRevisions(subjects, ids) {
  const index = new Map((subjects || []).map(subject => [subject.id, subject]));
  const entries = (ids || []).filter(id => id.startsWith("credential:")).map(id => {
    const revision = index.get(id)?.authorizationRevision;
    if (typeof revision !== "string" || !revision) throw new Error("凭证授权版本尚未核实，请先重新读取列表。");
    return [id, revision];
  });
  return entries.length ? { authorizationRevisions: Object.fromEntries(entries) } : {};
}

export function credentialResponseIsCurrent(item, submitted, latest = submitted) {
  return isCredentialSubject(submitted) && isCredentialSubject(latest) && item?.id === submitted.recordId
    && latest.id === submitted.id && item.generation === submitted.generation && latest.generation === submitted.generation
    && typeof submitted.authorizationRevision === "string" && Boolean(submitted.authorizationRevision)
    && item.authorizationRevision === submitted.authorizationRevision && latest.authorizationRevision === submitted.authorizationRevision
    && (item.userId || "") === submitted.userId && (item.workspace || "") === submitted.workspace
    && (item.email || "").trim().toLowerCase() === submitted.email.trim().toLowerCase()
    && Number.isSafeInteger(item.revision) && item.revision > submitted.revision && item.revision >= latest.revision;
}
