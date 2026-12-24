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

function checkedAccountVersion(value) {
  if (typeof value !== "string" || !value || value !== value.trim() || /[\r\n\0]/.test(value)) {
    throw new Error("账号版本不完整，请重新读取列表后确认。");
  }
  return value;
}

// A new command needs the selection's complete operation version. Progress
// within a running operation must not invalidate input or a stop request.
export function accountCommandHeaders(job) {
  return job.accountVersion === undefined ? {} : { "X-Account-Version": checkedAccountVersion(job.accountVersion) };
}

export function confirmedAccountVersions(jobs) {
  return Object.fromEntries(jobs.map(job => [job.id, checkedAccountVersion(job.accountVersion)]));
}

// Only old snapshots use account counts. One account can have an earlier
// worker which is absent from the directory's representative rows.
export function cancellationScope(stats = {}) {
  if (stats.cancellation === undefined) return { count: (stats.active || 0) + (stats.queued || 0) };
  const scope = stats.cancellation;
  if (!Number.isSafeInteger(scope?.count) || scope.count < 0 || typeof scope.version !== "string"
    || !/^[A-Za-z0-9_-]{1,256}$/.test(scope.version) || (scope.version === "empty") !== (scope.count === 0)) return null;
  return scope;
}

export function runningAccountHeaders(job, action) {
  const input = action === "input" || action === "sms-number";
  const version = input ? job.promptVersion : action === "cancel" ? job.restartVersion : undefined;
  if (job.accountRecordVersion === undefined && job.accountVersion === undefined && version === undefined) return {};
  const headers = {
    "X-Account-Record-Version": checkedAccountVersion(job.accountRecordVersion),
    "X-Account-Operation-At": checkedAccountVersion(job.lastOperationAt),
  };
  if (version !== undefined) {
    // Compare the canonical decimal uint64 without rounding through Number.
    if (typeof version !== "string" || !/^[1-9][0-9]{0,19}$/.test(version) ||
      (version.length === 20 && version > "18446744073709551615")) {
      throw new Error("等待输入或重新启动的版本无效，请重新读取列表后确认。");
    }
    headers[input ? "X-Account-Prompt-Version" : "X-Account-Restart-Version"] = version;
  }
  return headers;
}

export function sameAccountOperation(a, b) {
  return sameAccountRecord(a, b) && a.authorizationMethod === b.authorizationMethod &&
    a.attempt === b.attempt && a.lastOperationAt === b.lastOperationAt &&
    a.accountVersion === b.accountVersion && (a.accountVersion === undefined ||
      typeof a.accountVersion === "string" && Boolean(a.accountVersion.trim()));
}

// Old directory rows can omit operation fields present on the detail GET.
// A version on either side always requires the complete current operation.
export function sameAccountDetail(a, b) {
  return a?.accountVersion === undefined && b?.accountVersion === undefined
    ? sameAccountRecord(a, b) : sameAccountOperation(a, b);
}

export function subjectAuthorizationKey(subject) {
  const credential = isCredentialSubject(subject);
  return JSON.stringify([subject?.type || "account", subject?.id || "", subject?.authorizationMethod || "",
    subject?.authorizationRevision ?? (credential ? subject.generation : ""),
    ...(!subject || credential ? [] : [accountEmail(subject), subject.createdAt, subject.attempt, subject.lastOperationAt, subject.accountVersion])]);
}

// A directory identity and an observed authorization are separate facts.
// Only older account directories lack the version needed to compare them.
export function matchesAccountVersion(subject, observation) {
  if (subject?.accountVersion === undefined || isCredentialSubject(subject)) return true;
  return typeof subject.accountVersion === "string" && Boolean(subject.accountVersion.trim())
    && observation?.accountVersion === subject.accountVersion
    && (observation.id === undefined || observation.id === subject.id)
    && (!subject.authorizationRevision || observation.authorizationRevision === subject.authorizationRevision)
    && typeof observation.authorizationRevision === "string" && Boolean(observation.authorizationRevision.trim());
}

// The server's observation ID can be reused by a later account operation.
// Keep the directory identity at publication with each row, outside its JSON.
const observedSubject = Symbol("observedSubject");

export function subjectSnapshot(subject, snapshot) {
  if (!subject || snapshot?.id !== subject.id || snapshot.authorizationMethod !== undefined && snapshot.authorizationMethod !== subject.authorizationMethod) return undefined;
  if (!matchesAccountVersion(subject, snapshot)) return undefined;
  if (observedSubject in snapshot && snapshot[observedSubject] !== subjectAuthorizationKey(subject)) return undefined;
  if (isCredentialSubject(subject) && (typeof subject.authorizationRevision !== "string" || !subject.authorizationRevision
    || snapshot.authorizationRevision !== subject.authorizationRevision)) return undefined;
  if (subject.authorizationRevision && snapshot.authorizationRevision !== subject.authorizationRevision) return undefined;
  return snapshot;
}

export const indexSubjects = subjects => subjects instanceof Map ? subjects : new Map((subjects || []).map(subject => [subject.id, subject]));

export function subjectSnapshots(subjects, snapshots, {requireAuthorizationMethod = false} = {}) {
  const index = indexSubjects(subjects);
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

// Account rows carry the operation, while each local observation also knows
// the grant it inspected. Bind only evidence from this row and this service.
// Credentials always require a revision issued by the directory itself.
export function subjectWithObservation(subject, snapshot) {
  if (!subject || subject.authorizationRevision || isCredentialSubject(subject)) return subject;
  const revision = subjectSnapshot(subject, snapshot)?.authorizationRevision;
  return typeof revision === "string" && revision ? { ...subject, authorizationRevision: revision } : subject;
}

export function sameObservationRevisions(ids, displayed, current) {
  return !ids || ids.every(id => displayed[id]?.authorizationRevision === current[id]?.authorizationRevision
    && displayed[id]?.accountVersion === current[id]?.accountVersion);
}

// Bind every selected account, including rows the service may skip. The
// persisted grant revision alone cannot distinguish a reused directory ID.
export function subjectRefreshConditions(subjects, ids, snapshots = {}, selectionAccounts) {
  const index = indexSubjects(subjects);
  const grants = [], accounts = [];
  for (const id of ids || []) {
    const subject = index.get(id);
    if (subject?.accountVersion !== undefined && !isCredentialSubject(subject)) {
      const evidence = selectionAccounts === undefined ? snapshots[id] : selectionAccounts?.[id];
      if (!matchesAccountVersion(subject, evidence)) throw new Error("账号身份或授权尚未核实，请重新读取后操作。");
      accounts.push([id, subject.accountVersion]);
      grants.push([id, evidence.authorizationRevision]);
      continue;
    }
    const revision = subjectWithObservation(subject, snapshots[id])?.authorizationRevision;
    if (typeof revision === "string" && revision) grants.push([id, revision]);
    else if (id.startsWith("credential:")) throw new Error("凭证授权版本尚未核实，请先重新读取列表。");
  }
  const conditions = {};
  if (grants.length) conditions.authorizationRevisions = Object.fromEntries(grants);
  if (accounts.length) conditions.accountVersions = Object.fromEntries(accounts);
  return conditions;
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
