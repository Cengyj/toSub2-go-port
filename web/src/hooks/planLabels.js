import { useEffect, useMemo, useRef, useState } from "react";
import { isCredentialSubject } from "../lib/accountSubject.js";
import { canEditPlanLabels, hasPlanValue, sameLabelRecord, savePlanMetadata } from "../lib/planLabels.js";

// Keep the dialog and each in-flight edit bound to the initiating record across
// directory polls. A credential's public ID includes its type prefix.
export function usePlanLabels({token, active, subjects, refresh, blocked}) {
  const session = useMemo(() => ({pending:new Map()}), [token]);
  const [editing, setEditing] = useState(null);
  const [states, setStates] = useState(new Map());
  const dialog = editing?.session === session && active ? editing : null;
  const view = useRef(null);
  const restoreFocus = useRef(null);
  view.current = {session, active, subjects, refresh, blocked, dialog, states};
  useEffect(() => () => {
    for (const request of session.pending.values()) request.abort();
    session.pending.clear();
    restoreFocus.current = null;
  }, [session]);
  useEffect(() => { if (!active) setEditing(null); }, [active]);
  useEffect(() => {
    const restore = restoreFocus.current;
    // A previous render's effect can run after the click, while the review
    // button is still mounted. Wait for its removal and the verified row.
    if (!restore || !refresh.verified || states.has(restore.subject.id)) return;
    restoreFocus.current = null;
    const {subject, trigger} = restore;
    if (active && trigger?.isConnected && document.activeElement === document.body &&
        sameLabelRecord(subject, subjects.get(subject.id))) trigger.focus({preventScroll:true});
  }, [active, refresh.verified, subjects, states]);

  function status(subject, state) {
    setStates(previous => {
      const next = new Map(previous);
      if (state) next.set(subject.id, {...state, subject, session});
      else next.delete(subject.id);
      return next;
    });
  }
  function stateFor(subject) {
    const state = view.current.states.get(subject.id);
    return state?.session === session && sameLabelRecord(subject, state.subject) ? state : {};
  }
  function problem(subject, field) {
    const latest = view.current;
    if (latest.session !== session || !latest.active || !latest.refresh.verified) return "请等待账号列表核实完成。";
    const current = latest.subjects.get(subject.id);
    if (!sameLabelRecord(subject, current)) return "记录已变化，请从列表重新打开。";
    if (!hasPlanValue(current, field)) return "记录已移出本页或数据不完整，请在列表中重新打开。";
    if (current[field] !== subject[field] || isCredentialSubject(subject) && current.revision !== subject.revision) {
      return "本地记录已更新，请核对最新值。";
    }
    if (!canEditPlanLabels(current)) return current.expirationEditUnavailableReason || "当前记录暂时无法编辑。";
    return latest.blocked(current) || "";
  }

  async function save(subject, change, trigger) {
    const {id} = subject;
    const field = Object.hasOwn(change, "rotationAt") ? "rotationAt" : "planDegraded";
    const last = stateFor(subject);
    if (session.pending.has(id) || dialog !== view.current.dialog || problem(subject, field) ||
        last.retry && last.retry !== change || last.recheck) return;
    const controller = new AbortController();
    session.pending.set(id, controller);
    const live = () => session.pending.get(id) === controller && view.current.session === session;
    status(subject, {busy:field});
    const timeout = window.setTimeout(() => controller.abort(), 10000);
    try {
      await savePlanMetadata(token, subject, change, controller.signal);
      if (!live()) return;
      status(subject, null);
      if (dialog) setEditing(previous => previous === dialog ? null : previous);
      // The directory owns both displayed fields and selection revisions.
      // Wait for its fresh snapshot before focusing a previously inert row.
      restoreFocus.current = {subject, trigger};
      view.current.refresh();
    } catch (error) {
      if (!live()) return;
      const unknown = !error.status || error.status >= 500 || error.outcome === "unknown" ||
        error.data?.outcome === "unknown" || error.data?.uncertain === true;
      const recheck = !unknown && !!dialog && error.status === 409 && !last.retry;
      // A read after a lost receipt doesn't prove durability. Keep the exact
      // submitted deadline, including an explicit clear, for a deliberate retry.
      status(subject, {field, recheck, retry:unknown || last.retry ? change : null, trigger,
        error:unknown ? "保存结果待核实" : error.message});
      if (unknown || error.status === 409) view.current.refresh();
    } finally {
      window.clearTimeout(timeout);
      if (live()) session.pending.delete(id);
    }
  }

  function verification(subject, state) {
    if (!state.retry) return null;
    const current = subjects.get(subject.id);
    const verified = refresh.verified && sameLabelRecord(subject, current) && hasPlanValue(current, state.field);
    return {
      change:state.retry, current:verified ? current : null, error:state.error,
      unavailable:refresh.verified && !verified ? problem(subject, state.field) : "",
      retry:verified && !problem(current, state.field) ? () => save(current, state.retry, state.trigger) : null,
      dismiss:() => {
        if (session.pending.has(subject.id) || stateFor(subject).retry !== state.retry) return;
        restoreFocus.current = {subject, trigger:state.trigger};
        status(subject, null);
        if (dialog) setEditing(null);
      },
    };
  }

  function forRow(subject) {
    const state = stateFor(subject);
    return {
      busy:state.busy, verification:dialog?.subject.id === subject.id ? null : verification(subject, state),
      error:state.field === "planDegraded" && !state.retry ? state.error : "",
      onEdit:event => {
        if (view.current.dialog || session.pending.has(subject.id) || stateFor(subject).retry || problem(subject, "rotationAt")) return;
        status(subject, null);
        setEditing({session, subject, trigger:event.currentTarget});
      },
      onToggle:event => save(subject, {planDegraded:!subject.planDegraded}, event.currentTarget),
    };
  }

  if (!dialog) return {forRow};
  const {subject} = dialog;
  const state = stateFor(subject);
  const current = subjects.get(subject.id);
  const issue = problem(subject, "rotationAt");
  const canReview = refresh.verified && sameLabelRecord(subject, current) && canEditPlanLabels(current) &&
    (state.recheck || current.rotationAt !== subject.rotationAt || current.revision !== subject.revision);
  return {forRow, rotation:{
    subject, busy:!!state.busy, blocked:!!issue || !!state.recheck, error:state.error || issue,
    verification:verification(subject, state),
    onReview:canReview ? () => {
      status(subject, null);
      setEditing({...dialog, subject:current});
    } : null,
    onSave:change => save(subject, change, dialog.trigger),
    onClose:() => { if (!session.pending.has(subject.id)) setEditing(null); },
  }};
}
