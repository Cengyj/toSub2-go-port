import { useEffect, useRef, useState } from "react";
import { apiFetch } from "../lib/console.js";
import { subscriptionDisplayPlan, subscriptionResponseIsCurrent, subscriptionWarnings, validateSubscriptionRefresh } from "../lib/accountSubscription.js";
import { inventorySubject, isCredentialSubject, sameAccountOperation, subjectAuthorizationKey } from "../lib/accountSubject.js";

function subscriptionRequest(job) {
  if (isCredentialSubject(job)) return { revision: job.revision, generation: job.generation };
  const { id, email, createdAt, lastOperationAt, attempt, authorizationMethod, accountVersion } = job;
  // Old projections without an operation tuple use the original empty body.
  // Missing members in a versioned row must not downgrade its precondition.
  if (accountVersion === undefined && createdAt === undefined && lastOperationAt === undefined && attempt === undefined) return {};
  return { account: { id, email, createdAt, lastOperationAt, attempt, authorizationMethod, accountVersion } };
}

// A previous operation may still be finishing for this ID. Preserve its
// occupancy, without showing its diagnostics or plan on a replacement row.
function subscriptionStateFor(row, state) {
  return state?.requestJob && state.requestJob.accountVersion !== row.accountVersion
    ? { busy: state.busy } : state;
}

function visibleSubscriptionStates(states, rows) {
  if (!Object.keys(states).length) return states;
  let visible = states;
  for (const row of rows) {
    const state = subscriptionStateFor(row, states[row.id]);
    if (state === states[row.id]) continue;
    if (visible === states) visible = { ...states };
    visible[row.id] = state;
  }
  return visible;
}

// This action reads a saved authorization through one explicit server endpoint.
// It has no polling, token refresh, login, or retry fallback.
export function useAccountSubscription({ token, enabled = false, jobs = [], subjects, isCurrent, onUpdated, onVerify }) {
  const [states, setStates] = useState({});
  const identity = useRef({token, enabled});
  if (identity.current.token !== token || identity.current.enabled !== enabled) identity.current = {token, enabled};
  const session = identity.current, published = useRef(session);
  const authority = useRef(null);
  const pending = useRef(new Map());
  const mounted = useRef(true);
  authority.current = { token, session, enabled: enabled === true, jobs: subjects || jobs, isCurrent, onUpdated, onVerify };
  useEffect(() => {
    mounted.current = true;
    published.current = session;
    setStates({});
    return () => { mounted.current = false; for (const cancel of pending.current.values()) cancel(); pending.current.clear(); };
  }, [token, enabled]);

  async function refresh(requested) {
    const current = authority.current;
    if (current.session !== session) return null;
    const job = current.jobs.find(value => value.id === requested?.id);
    if ((requested?.type === "credential" || requested?.id?.startsWith("credential:")) && !isCredentialSubject(requested)) return null;
    if (!mounted.current || pending.current.has(requested?.id) || current.isCurrent?.(requested) === false) return null;
    if (isCredentialSubject(requested) && (!job || subjectAuthorizationKey(job) !== subjectAuthorizationKey(requested)
      || job.revision !== requested.revision || job.generation !== requested.generation)) return null;
    if (!isCredentialSubject(requested) && !sameAccountOperation(requested, job)) return null;
    const requestJob = { id: job.id, type: job.type, recordId: job.recordId, email: job.email, authorizationMethod: job.authorizationMethod,
      generation: job.generation, revision: job.revision, userId: job.userId, workspace: job.workspace,
      authorizationRevision: job.authorizationRevision, accountVersion: job.accountVersion,
      createdAt: job.createdAt, attempt: job.attempt, lastOperationAt: job.lastOperationAt };
    if (!current.token || !current.enabled || job?.canRefreshSubscription !== true) {
      setStates(previous => ({ ...previous, [job.id]: { ...subscriptionStateFor(job, previous[job.id]), requestJob,
        busy: false, failed: false, error: job.subscriptionRefreshUnavailableReason || "当前账号暂不可刷新套餐；不会重新登录。" } }));
      return null;
    }
    const controller = new AbortController();
    let timer, cancel;
    const live = () => mounted.current && authority.current.session === session && authority.current.enabled && pending.current.get(job.id) === cancel;
    setStates(previous => ({ ...previous, [job.id]: { ...subscriptionStateFor(job, previous[job.id]), requestJob, checkedAt: job.subscriptionPlanCheckedAt,
      busy: true, failed: subscriptionDisplayPlan(job, previous[job.id]) === "unknown", error: "", warnings: [], uncertain: false } }));
    const deadline = new Promise((_, reject) => {
      cancel = () => { controller.abort(); reject(new Error("套餐读取已取消，已保留上次结果。")); };
      pending.current.set(job.id, cancel);
      timer = window.setTimeout(() => { reject(Object.assign(new Error("套餐查询超时，请核实本地状态。"), { outcome: "unknown" })); controller.abort(); }, 30000);
    });
    try {
      const credential = isCredentialSubject(job);
      const path = credential ? `/api/inventory/items/${encodeURIComponent(job.recordId)}/refresh-subscription` : `/api/jobs/${encodeURIComponent(job.id)}/refresh-subscription`;
      const body = JSON.stringify(subscriptionRequest(job));
      const data = await Promise.race([apiFetch(current.token, path, { method: "POST", body, signal: controller.signal }), deadline]);
      const verified = validateSubscriptionRefresh(data, job);
      if (!live()) return null;
      const updated = verified.subject || verified.job;
      if (!subscriptionResponseIsCurrent(updated, job, authority.current.jobs.find(value => value.id === job.id))) {
        authority.current.onVerify?.();
        setStates(previous => ({ ...previous, [job.id]: { ...previous[job.id], busy: false, failed: false, error: "账号记录已变化，正在核对本地状态；未采用过期的查询响应。" } }));
        return null;
      }
      authority.current.onUpdated?.(verified.item || verified.job, job);
      setStates(previous => ({ ...previous, [job.id]: { requestJob, checkedAt: updated.subscriptionPlanCheckedAt, busy: false, failed: false, error: "", subscription: verified.subscription, warnings: subscriptionWarnings(verified.warnings) } }));
      return verified;
    } catch (error) {
      if (live()) {
        const persistencePending = error.data?.code === "persistence_uncertain" && error.data?.outcome === "unknown";
        const uncertain = error.outcome === "unknown" || error.data?.outcome === "unknown" || error.data?.uncertain === true;
        if (persistencePending) {
          const response = isCredentialSubject(job) ? inventorySubject(error.data.item) : error.data.job;
          if (subscriptionResponseIsCurrent(response, job, authority.current.jobs.find(value => value.id === job.id))) authority.current.onUpdated?.(error.data.item || error.data.job, job);
          else authority.current.onVerify?.();
        } else authority.current.onVerify?.();
        const message = persistencePending ? "套餐已查询，本地保存待核实；不会自动重复查询。"
          : uncertain ? "套餐刷新结果待核实，正在重新读取本地状态；不会自动重复查询。" : error.message || "套餐查询失败，已保留上次结果。";
        setStates(previous => ({ ...previous, [job.id]: { ...previous[job.id], busy: false, failed: true,
          checkedAt: persistencePending ? (error.data?.item || error.data?.job)?.subscriptionPlanCheckedAt || job.subscriptionPlanCheckedAt : job.subscriptionPlanCheckedAt,
          uncertain, error: message } }));
      }
      return null;
    } finally {
      window.clearTimeout(timer);
      if (pending.current.get(job.id) === cancel) pending.current.delete(job.id);
    }
  }
  return { states: published.current === session ? visibleSubscriptionStates(states, subjects || jobs) : {}, refresh };
}
