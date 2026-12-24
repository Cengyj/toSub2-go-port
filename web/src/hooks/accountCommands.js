import { useEffect, useRef, useState } from "react";
import { apiFetch, countBatchLines, credentialFilename, localTimestamp, mergeJobs, saveDownloadResponse } from "../lib/console.js";
import { accountCommandHeaders, cancellationScope, confirmedAccountVersions, unsupportedGrant } from "../lib/accountSubject.js";
import { browserTimeZone } from "../lib/accountExpiration.js";
import { pendingTotpIntent, acknowledgeTotpIntent } from "../lib/totpIntent.js";
import { normalizeUploadTarget, uploadTargetLabel } from "../lib/uploadTarget.js";
import { describeBatchSubmission, describeUpload, uploadBlockedJob } from "../lib/jobPresentation.js";
import { decodeBatchSubmission, decodeCancellationReceipt, decodeImportReceipt, decodeSingleSubmission, decodeUploadReceipt } from "../lib/accountCommandOutcome.js";
import { useRemovedRowFocus } from "./removalFocus.js";

const emptyView = () => ({ email: "", batchOpen: false, batchScope: null, batchText: "", batchFormat: "auto", batchError: "", batchBusy: false, batchAction: "", totpAction: null, reloginAction: null, manualUploadAction: null, downloadAction: null });
const accountIdentity = job => JSON.stringify([job.id, job.email, job.createdAt, job.lastOperationAt, job.accountVersion, job.attempt, job.authorizationMethod, job.status, job.canResume]);
const changedAccount = () => new Error("账号状态或操作资格已变化，请关闭弹窗并重新选择账号后确认。");
const canDownload = job => job.canDownload;
const unverifiedAccounts = "账号列表待核实，请等待重新读取后再确认。";

// Keep the exact timestamps from the directory, including nanoseconds. Do
// not send the rest of the row (diagnostics, notes or other private fields).
function privateSelection(jobs) {
  if (!jobs.length || jobs.some(job => !job?.id || !job.email || !job.createdAt || !job.lastOperationAt || typeof job.canDownload !== "boolean")) throw changedAccount();
  if (jobs.some(job => job.accountVersion !== undefined) &&
      jobs.some(job => typeof job.accountVersion !== "string" || !job.accountVersion.trim())) throw changedAccount();
  return {
    ids: jobs.map(job => job.id),
    accounts: jobs.map(({ id, email, createdAt, lastOperationAt, accountVersion, canDownload }) => ({ id, email, createdAt, lastOperationAt, accountVersion, canDownload })),
  };
}

// Own the lifetime of explicit account commands. The server remains the
// authority for capabilities and admission; this hook binds a user's confirmed
// scope to one request and consumes only validated receipts. It never retries.
export function useAccountCommands({ token, features, accounts, settings, feedback, navigation, trash, confirm, headingRef, isBlocked }) {
  const [, render] = useState(0);
  const owner = useRef(null), latest = useRef(null);
  if (!owner.current || owner.current.token !== token) {
    const unconfirmed = Boolean(owner.current?.pending?.dispatched || owner.current?.unconfirmed);
    if (owner.current) owner.current.active = false;
    owner.current = { token, active: true, pending: null, unconfirmed, view: emptyView() };
  }
  const session = owner.current, view = session.view;
  latest.current = { accounts, settings, feedback, navigation, trash, features, confirm, isBlocked };
  useEffect(() => {
    session.active = true;
    if (session.unconfirmed) {
      session.unconfirmed = false;
      latest.current.feedback.setError("");
      latest.current.feedback.showNotice("控制台会话已变化，先前操作结果尚未在当前页面确认。请先核对账号与目标服务的状态，避免重复提交。", "warning");
    }
    return () => { session.active = false; };
  }, [session]);
  const removalFocus = useRemovedRowFocus(accounts.jobs, headingRef, Boolean(view.batchAction) || Boolean(trash.actionBusy) || trash.verificationRequired);
  const current = () => owner.current === session && session.active;
  function publish(patch) {
    if (!current()) return;
    session.view = { ...session.view, ...patch };
    render(value => value + 1);
  }
  function canOpen(needsRows = true) {
    const state = session.view;
    return current() && Boolean(token) && (!needsRows || latest.current.accounts.refresh.verified !== false) && !latest.current.isBlocked?.() && !session.pending && !state.totpAction && !state.reloginAction && !state.manualUploadAction && !state.downloadAction && !state.batchOpen;
  }
  function begin(kind) {
    if (!current() || !token || session.pending || latest.current.isBlocked?.() || !["import", "create"].includes(kind) && latest.current.accounts.refresh.verified === false) return null;
    const attempt = { kind, selection: latest.current.accounts.selectedJobIds, rows: latest.current.accounts.jobs };
    session.pending = attempt;
    publish({ batchAction: kind, batchBusy: kind === "import" });
    return attempt;
  }
  const owns = attempt => Boolean(attempt) && current() && session.pending === attempt;
  function finish(attempt) {
    if (!owns(attempt)) return;
    session.pending = null;
    publish({ batchAction: "", batchBusy: false });
  }
  function sending() {
    // A confirmation can outlive the last verified page. Check at dispatch,
    // without changing receipt ownership after this write invalidates it.
    if (!["import", "create"].includes(session.pending.kind) && latest.current.accounts.refresh.verified === false) throw new Error("账号状态待核实，本次操作未提交。请重新读取后再确认。");
    session.pending.dispatched = true;
    latest.current.accounts.refresh.invalidate?.();
  }
  // Keep the revision the user actually saw in this render. A callback from
  // an older confirmation must never silently adopt a newly read target.
  const cpaRevision = settings.cpa?.settings?.revision;
  const protection = settings.sub2api?.protection;
  const sub2Snapshot = protection?.snapshot;
  const sub2Revision = sub2Snapshot?.revision;
  function uploadConnectionChanged(target) {
    const active = latest.current.settings;
    if (target === "cpa") return !Number.isSafeInteger(cpaRevision) || cpaRevision < 0 || active.cpa?.settings?.revision !== cpaRevision;
    // Sub2API submits the saved object itself. Draft edits live separately.
    const latestProtection = active.sub2api?.protection;
    return settings.sub2api?.settings !== active.sub2api?.settings || protection?.enabled !== latestProtection?.enabled ||
      protection?.enabled && (!Number.isSafeInteger(sub2Revision) || sub2Revision < 0 ||
        sub2Revision !== latestProtection?.snapshot?.revision || latestProtection.isReady?.() === false);
  }
  async function submitAccountCommand(url, body, target, confirmed) {
    const headers = target === "cpa" ? { "X-CPA-Revision": String(cpaRevision) }
      : target === "sub2api" && protection?.enabled ? { "X-Sub2API-Revision": String(sub2Revision) } : {};
    if (confirmed?.some(job => job.accountVersion !== undefined)) {
      if (body.ids) {
        body = { ...body, accountVersions: confirmedAccountVersions(confirmed) };
      } else {
        Object.assign(headers, accountCommandHeaders(confirmed[0]));
      }
    }
    sending();
    try {
      return await apiFetch(token, url, { method: "POST", headers, body: JSON.stringify(body) });
    } catch (error) {
      if (current()) {
        const code = error.data?.code;
        if (target === "cpa" && error.status === 409 && code === "CPA_UPLOAD_CONFIG_CHANGED") settings.cpa.invalidateRevision(cpaRevision);
        const active = latest.current.settings.sub2api?.protection;
        // A refusal precedes task admission. Only the original protected
        // read needs reconciliation, even when the policy poll has changed.
        if (target === "sub2api" && protection?.enabled && active?.enabled && active.snapshot === sub2Snapshot && active.isReady?.() !== false) {
          if (error.status === 409 && code === "SETTINGS_CONFLICT") active.invalidateRevision(sub2Snapshot);
          if (error.status === 503 && (code === "SETTINGS_UNCERTAIN" || code === "SETTINGS_UNAVAILABLE")) active.rejectStoredApplication(sub2Snapshot, code);
        }
      }
      throw error;
    }
  }
  function adoptRows(attempt, received) {
    const baseline = new Map(attempt.rows.map(job => [job.id, job]));
    latest.current.accounts.setJobs(rows => {
      const currentRows = new Map(rows.map(job => [job.id, job]));
      // A poll or another completed operation can already have newer state.
      // A delayed creation/import receipt must not replace or resurrect it.
      const accepted = received.filter(job => currentRows.get(job.id) === baseline.get(job.id));
      return mergeJobs(accepted, rows).slice(0, 20);
    });
  }
  function removeConfirmed(attempt, ids) {
    const confirmed = new Set(ids);
    if (!confirmed.size || !owns(attempt)) return;
    latest.current.accounts.setSelectedJobIds(selection => {
      // A changed selection expresses a new user intention, including removing
      // and reselecting the same ID. An older receipt must not clear it.
      if (selection !== attempt.selection) return selection;
      return new Set([...selection].filter(id => !confirmed.has(id)));
    });
  }
  function lookup(ids, source = latest.current.accounts) {
    const { jobs, jobSelectionIndex } = source;
    // Scan each source once for a batch, preserving the submitted order and
    // the full command index's precedence over visible fallback rows.
    if (ids.length === 1) return [jobSelectionIndex.find(job => job.id === ids[0]) || jobs.find(job => job.id === ids[0])];
    const selected = new Map(ids.map(id => [id, null]));
    for (const job of jobs) if (selected.has(job.id)) selected.set(job.id, job);
    for (const job of jobSelectionIndex) if (selected.has(job.id)) selected.set(job.id, job);
    return ids.map(id => selected.get(id));
  }
  function capture(ids, eligible, jobs = lookup(ids)) {
    if (!ids.length || jobs.some(job => !job)) throw changedAccount();
    return jobs.map(job => ({ identity: accountIdentity(job), eligible: Boolean(eligible(job)) }));
  }
  function matchesSnapshot(action, eligible, jobs = lookup(action.ids)) {
    return jobs.length === action.snapshot.length && jobs.every((job, index) => job &&
      accountIdentity(job) === action.snapshot[index].identity && Boolean(eligible(job)) === action.snapshot[index].eligible);
  }
  function verify(action, eligible) {
    const jobs = lookup(action.ids);
    if (!matchesSnapshot(action, eligible, jobs) || !action.snapshot.some(job => job.eligible)) throw changedAccount();
    return jobs;
  }
  function bindAccountScope(kind) {
    const { selectedJobs, selectedJobIds } = latest.current.accounts;
    const saved = new Map(selectedJobs.map(job => [job.id, { identity: accountIdentity(job), downloadable: job.canDownload }]));
    return () => {
      const rows = latest.current.accounts.selectedJobs;
      return current() && rows.length === selectedJobIds.size && rows.every(job => {
        const prior = saved.get(job.id);
        return prior?.identity === accountIdentity(job) && (kind !== "upload" || prior.downloadable === job.canDownload);
      });
    };
  }
  function closeDialog(key, expected = view[key]) {
    if (current() && !session.pending && session.view[key] === expected) publish({ [key]: null });
  }
  function consumeBatch(data, action, label, attempt) {
    const receipt = decodeBatchSubmission(data, action.ids);
    removeConfirmed(attempt, receipt.confirmedIds);
    const message = describeBatchSubmission(receipt, label);
    latest.current.feedback.setError("");
    latest.current.feedback.showNotice(`${message.label}：${message.text}`, message.tone);
    return receipt;
  }
  function validateUploadWorkflow(target) {
    const { uploadTargets, cpa } = latest.current.settings;
    if (target === "cpa" && (!latest.current.features.cpaUpload || !cpa.configured)) throw new Error("请先读取并核对 CPA 配置，再提交自动上传。");
    if (!uploadTargets[target]?.ready || uploadConnectionChanged(target)) throw new Error("上传配置尚未核实，请先在配置页确认保存结果。");
  }

  function manualUploadProblem(ids, target) {
    const selected = lookup(ids), { uploadTargets, cpa, sub2api } = latest.current.settings;
    if (latest.current.accounts.refresh.verified === false) return unverifiedAccounts;
    if (!ids.length || selected.some(job => !job)) return "账号列表已变化，请关闭弹窗并重新选择账号。";
    if (selected.some(unsupportedGrant)) return "仅支持 ChatGPT / Codex 授权，请取消选择不受支持的账号。";
    if (selected.some(uploadBlockedJob)) return "请等待选中账号的当前流程结束或完成本地保存；2FA 结果未确认时需人工处理。";
    if (!selected.some(job => job.canDownload)) return "选中账号暂无可上传的授权，请先完成授权后重新选择。";
    if (!uploadTargets[target]?.available) return "当前服务不支持该上传目标，请重新选择。";
    if (target === "cpa" && selected.some(job => !job.canDownload)) return "CPA 需要每个选中账号都有已保存的授权，请取消选择尚无授权的账号。";
    const pending = session.view.manualUploadAction;
    if (pending && !matchesSnapshot(pending, canDownload, selected)) return changedAccount().message;
    if (!uploadTargets[target].ready) {
      if (target === "cpa") return cpa.loading || cpa.saving ? "CPA 配置正在读取或保存，请稍候。" : !cpa.loaded || cpa.uncertain || cpa.conflict || cpa.readFailed || cpa.settings?.error ? "CPA 配置尚未核实，请读取当前配置后再上传。" : "请先配置 CPA 管理地址和管理密钥。";
      return sub2api.saving ? "Sub2API 配置正在保存，请稍候。" : !sub2api.ready ? "暂时无法使用 Sub2API 连接，请在服务配置中查看读取或保存结果。" : "请先配置 Sub2API 后端地址、管理员 API Key 和目标号池。";
    }
    if (uploadConnectionChanged(target)) return "上传配置版本待核实，请重新读取配置并确认上传目标。";
    return "";
  }
  function requestManualUpload(ids) {
    if (!canOpen()) return;
    const selected = [...new Set(ids)];
    if (!selected.length) return;
    const { uploadTarget } = latest.current.settings, flags = latest.current.features;
    const target = flags.sub2apiUpload && flags.cpaUpload ? uploadTarget : flags.cpaUpload ? "cpa" : "sub2api";
    if (flags.sub2apiUpload && flags.cpaUpload) {
      const jobs = lookup(selected);
      if (jobs.some(job => !job)) { latest.current.feedback.setError(changedAccount().message); return; }
      const emails = jobs.map(job => job.email || "");
      publish({ manualUploadAction: { ids: selected, emails, target, snapshot: capture(selected, canDownload, jobs) } });
    } else void uploadSelected(selected, target);
  }
  function setManualUploadTarget(target) {
    if (current() && !session.pending && view.manualUploadAction && session.view.manualUploadAction === view.manualUploadAction && latest.current.settings.uploadTargets[target]?.available) publish({ manualUploadAction: { ...view.manualUploadAction, target } });
  }
  function submitManualUpload() {
    if (current() && view.manualUploadAction && session.view.manualUploadAction === view.manualUploadAction) void uploadSelected(view.manualUploadAction.ids, view.manualUploadAction.target);
  }
  async function uploadSelected(ids, target) {
    if (!current() || session.pending) return;
    const problem = manualUploadProblem(ids, target), { feedback, settings, navigation } = latest.current;
    if (problem) {
      feedback.showNotice(problem, "warning");
      if (!session.view.manualUploadAction && settings.uploadTargets[target]?.available && !settings.uploadTargets[target].ready) navigation.configure(target);
      return;
    }
    let selection;
    try { selection = privateSelection(lookup(ids)); }
    catch (error) { feedback.setError(error.message); return; }
    const attempt = begin("upload");
    if (!attempt) return;
    publish({ manualUploadAction: null });
    const saved = settings.selectUploadTarget(target);
    feedback.setError("");
    feedback.showNotice(`${saved ? "" : "浏览器未能保存目标偏好，本次上传不受影响。"}${target === "cpa" ? "正在推送 CPA 授权文件，请稍候。" : "正在同步 Sub2API：检查已有账号并更新授权，请稍候。"}`, "active");
    function consume(value, requestError) {
      const decoded = decodeUploadReceipt(value, ids, target);
      removeConfirmed(attempt, decoded.confirmedIds);
      const presentation = describeUpload(decoded.receipt, { error: requestError?.message || "", target });
      latest.current.feedback.setError("");
      latest.current.feedback.showNotice(`${uploadTargetLabel(target)} · ${presentation.label}：${presentation.text}`, presentation.tone);
    }
    try {
      const data = await submitAccountCommand(`/api/${target}/upload`, target === "cpa" ? selection : { ...selection, config: settings.sub2api.settings }, target);
      if (owns(attempt)) consume(data);
    } catch (requestError) {
      if (!owns(attempt)) return;
      try {
        if (!requestError.data?.result) throw requestError;
        consume(requestError.data, requestError);
      } catch (receiptError) {
        const presentation = describeUpload({ uncertain: !requestError.status || receiptError.outcome === "unknown" || requestError.data?.uncertain === true || requestError.data?.outcome === "unknown" }, { error: receiptError.message, target });
        latest.current.feedback.setError("");
        latest.current.feedback.showNotice(`${uploadTargetLabel(target)} · ${presentation.label}：${presentation.text}`, presentation.tone);
      }
    } finally { finish(attempt); }
  }

  function createJob(event) {
    event.preventDefault();
    if (canOpen(false) && session.view.email.trim()) publish({ reloginAction: { kind: "create", email: session.view.email.trim(), initial: true } });
  }
  async function createBatch(event) {
    event.preventDefault();
    if (!current() || !view.batchScope || session.view.batchScope !== view.batchScope || session.view.batchFormat !== view.batchFormat || session.view.batchFormat === "credential-json" || !session.view.batchText.trim()) return;
    const attempt = begin("import");
    if (!attempt) return;
    const { batchText: text, batchFormat } = session.view;
    function adopt(receipt) {
      if (receipt.jobs.length) {
        const currentAccounts = latest.current.accounts;
        latest.current.navigation.imported();
        currentAccounts.setPage(1);
        if (currentAccounts.page === 1) adoptRows(attempt, receipt.jobs);
      }
    }
    try {
      sending();
      const data = await apiFetch(token, "/api/jobs/batch", { method: "POST", body: JSON.stringify({ text, timeZone: browserTimeZone(), ...(batchFormat !== "auto" ? { importFormat: batchFormat } : {}) }) });
      if (!owns(attempt)) return;
      const receipt = decodeImportReceipt(data, countBatchLines(text));
      adopt(receipt);
      if (receipt.outcome !== "completed") {
        const error = new Error(receipt.error || "部分导入尚未完成");
        error.data = receipt;
        throw error;
      }
      const warnings = receipt.jobs.filter(job => typeof job.credentialWarning === "string" && job.credentialWarning).length;
      latest.current.feedback.showNotice(`已导入 ${receipt.created} 个账号${receipt.updated ? `，更新 ${receipt.updated} 个账号资料` : ""}。账号已加入列表，请勾选后手动选择要执行的功能。${warnings ? ` ${warnings} 条存在凭据存储提醒，私有资料保存需核对。` : ""}`, warnings ? "warning" : "success");
      if (warnings) publish({ batchError: "账号记录已导入，但部分私有资料未确认可靠保存。已保留导入内容，请先查看账号的凭据存储提醒并核对保存结果，避免重复导入。" });
      else if (session.view.batchText === text) publish({ batchText: "", batchError: "", batchOpen: false, batchScope: null });
      else publish({ batchError: "本次导入已保存；当前新编辑的内容已保留，尚未提交。" });
      latest.current.feedback.setError("");
    } catch (requestError) {
      if (!owns(attempt)) return;
      let message = requestError.message;
      if (requestError.data?.jobs) {
        try {
          const receipt = decodeImportReceipt(requestError.data, countBatchLines(text));
          adopt(receipt);
          latest.current.feedback.showNotice(message, "warning");
        } catch (receiptError) { message = receiptError.message; }
      }
      publish({ batchError: `${message.replace(/[。.!！?？；;\s]+$/u, "")}。已保留导入内容，请先核对账号列表与保存结果，避免重复导入；确认后只提交需要处理的资料。` });
    } finally {
      if (owns(attempt)) latest.current.accounts.refresh();
      finish(attempt);
    }
  }

  const canAuthorize = (job, kind) => {
    if (kind === "relogin") return job.canForceRelogin;
    if (unsupportedGrant(job)) return false;
    return kind === "reauthorize" ? job.canRegenerate || job.canRetry : kind === "retry" ? job.canRetry : job.canRegenerate;
  };
  function openAuthorization(ids, kind, batch = false) {
    if (!canOpen()) return;
    try {
      const selected = lookup(ids), first = selected[0];
      const snapshot = capture(ids, job => canAuthorize(job, kind), selected);
      const eligibleCount = snapshot.filter(job => job.eligible).length;
      if (!eligibleCount || kind === "reauthorize" && eligibleCount !== ids.length) return;
      publish({ reloginAction: { kind, ids, batch, snapshot, email: batch ? undefined : first.email, eligibleCount, skipped: ids.length - eligibleCount,
        initial: selected.some(job => job.status === "imported"), localCompletion: kind === "retry" && first.canResume } });
    } catch (error) { latest.current.feedback.setError(error.message); }
  }
  async function submitReloginAction(options) {
    const action = view.reloginAction;
    if (!current() || !action || session.view.reloginAction !== action || session.pending) return;
    const { ids, batch, kind = "relogin" } = action;
    const confirmed = kind === "create" ? null : verify(action, job => canAuthorize(job, kind));
    const { proxy, mail, uploadTarget, uploadTargets, sub2api } = latest.current.settings;
    const localCompletion = kind === "retry" && action.localCompletion;
    const target = normalizeUploadTarget(options.uploadTarget ?? uploadTarget);
    if (kind === "relogin" && options.uploadAfterRelogin) validateUploadWorkflow(target);
    const uploadAfterRelogin = Boolean(kind === "relogin" && latest.current.features.reloginAutoUpload && uploadTargets[target].available && options.uploadAfterRelogin && uploadTargets[target].configured);
    const attempt = begin(kind);
    if (!attempt) return;
    const label = `ChatGPT 授权${uploadAfterRelogin ? `（授权成功后自动上传 ${uploadTargetLabel(target)}）` : ""}`;
    try {
      const path = kind === "create" ? "/api/jobs" : batch ? `/api/jobs/${kind}-batch` : `/api/jobs/${ids[0]}/${kind}`;
      const body = localCompletion ? {} : {
        ...(kind === "create" ? { email: action.email, legacyMailConfig: mail.legacyConfig } : batch ? { ids } : {}),
        ...proxy.commandOptions,
        ...(kind === "relogin" ? { uploadAfterRelogin } : {}),
        ...(uploadAfterRelogin ? target === "cpa" ? { uploadTarget: "cpa" } : { sub2apiConfig: sub2api.settings } : {}),
      };
      const data = await submitAccountCommand(path, body, uploadAfterRelogin && target, confirmed);
      if (!owns(attempt)) return;
      if (batch) consumeBatch(data, action, label, attempt);
      else {
        const job = decodeSingleSubmission(data, kind === "create" ? { email: action.email } : { id: ids[0] });
        if (kind === "create") {
          const currentAccounts = latest.current.accounts;
          latest.current.navigation.imported();
          currentAccounts.setPage(1);
          if (currentAccounts.page === 1) adoptRows(attempt, [job]);
          if (session.view.email.trim() === action.email) publish({ email: "" });
        }
        latest.current.feedback.showNotice(localCompletion ? "已提交本地授权保存；不连接远端、不重新登录。" : `已提交 1 个账号的 ChatGPT 授权任务${uploadAfterRelogin ? `，成功后自动上传 ${uploadTargetLabel(target)}` : ""}。请在账号行查看进度。`, "info");
      }
      publish({ reloginAction: null });
      latest.current.feedback.setError("");
    } catch (error) {
      if (!owns(attempt)) return;
      if (!batch || !error.data?.jobs) throw error;
      consumeBatch(error.data, action, label, attempt);
      publish({ reloginAction: null });
    } finally { if (owns(attempt)) latest.current.accounts.refresh(); finish(attempt); }
  }

  const canTotp = (job, reset, complete) => complete ? job.canCompleteTotp : reset ? job.canResetTotp : job.canSetupTotp;
  function openTotp(ids, resetTotp, batch, completeOnly = false) {
    if (!canOpen()) return;
    try {
      const selected = lookup(ids), completeTotp = Boolean(!batch && completeOnly && selected[0]?.canCompleteTotp);
      const snapshot = capture(ids, job => canTotp(job, resetTotp, completeTotp), selected), eligibleCount = snapshot.filter(job => job.eligible).length;
      if (!eligibleCount) return;
      publish({ totpAction: { ids, snapshot, totpIntentId: resetTotp && !completeTotp ? pendingTotpIntent(ids) : undefined, resetTotp, completeTotp, batch, email: batch ? undefined : selected[0].email, eligibleCount, skipped: ids.length - eligibleCount } });
    } catch (error) { latest.current.feedback.setError(error.message); }
  }
  async function submitTotpAction(options) {
    const action = view.totpAction;
    if (!current() || !action || session.view.totpAction !== action || session.pending) return;
    const { ids, resetTotp, completeTotp, batch, totpIntentId } = action;
    const confirmed = verify(action, job => canTotp(job, resetTotp, completeTotp));
    const { proxy, uploadTarget, uploadTargets, sub2api } = latest.current.settings, flags = latest.current.features;
    const target = normalizeUploadTarget(options.uploadTarget ?? uploadTarget);
    const reloginAfterTotp = Boolean(!completeTotp && flags.forceRelogin && options.reloginAfterTotp);
    if (reloginAfterTotp && options.uploadAfterTotp) validateUploadWorkflow(target);
    const uploadAfterTotp = Boolean(uploadTargets[target].available && reloginAfterTotp && options.uploadAfterTotp && uploadTargets[target].configured);
    const attempt = begin(completeTotp ? "complete-2fa" : resetTotp ? "reset-2fa" : "setup-2fa");
    if (!attempt) return;
    function consume(data) {
      const receipt = batch ? consumeBatch(data, action, resetTotp ? "重置 2FA" : "设置 2FA", attempt) : (decodeSingleSubmission(data, { id: ids[0] }), null);
      if (totpIntentId && (!batch || receipt.queued === ids.length && !receipt.unknown)) acknowledgeTotpIntent(ids, totpIntentId);
      if (!batch) latest.current.feedback.showNotice(completeTotp ? "已提交本地保存；不连接远端、不重新登录、不修改 2FA。" : "已加入 1 个账号的 2FA 流程，当前状态见账号行，详细步骤见日志。", "info");
      publish({ totpAction: null });
      latest.current.feedback.setError("");
    }
    try {
      const path = completeTotp ? `/api/jobs/${ids[0]}/complete-2fa` : batch ? "/api/jobs/setup-2fa-batch" : `/api/jobs/${ids[0]}/setup-2fa`;
      const data = await submitAccountCommand(path, completeTotp ? {} : {
        ...(resetTotp ? { totpIntentId } : {}), ...(batch ? { ids } : {}), ...proxy.commandOptions, resetTotp,
        logoutAllDevicesAfterTotp: Boolean(resetTotp && flags.logoutAllDevicesAfterTotp && options.logoutAllDevicesAfterTotp), reloginAfterTotp,
        uploadAfterTotp,
        ...(uploadAfterTotp ? target === "cpa" ? { uploadTarget: "cpa" } : { sub2apiConfig: sub2api.settings } : {}),
      }, uploadAfterTotp && target, confirmed);
      if (owns(attempt)) consume(data);
    } catch (error) {
      if (!owns(attempt)) return;
      if (!batch || !error.data?.jobs) throw error;
      consume(error.data);
    } finally { finish(attempt); }
  }

  async function addPasswordSelected() {
    if (!canOpen() || !latest.current.accounts.canAddPasswordSelected) return;
    const { accounts, feedback, confirm } = latest.current;
    const ids = [...accounts.selectedJobIds], snapshot = capture(ids, job => job.canAddPassword);
    const eligibleCount = snapshot.filter(job => job.eligible).length, skipped = ids.length - eligibleCount;
    const attempt = begin("add-password");
    if (!attempt) return;
    try {
      if (!await confirm(`确定为选中的 ${eligibleCount} 个无密码账号生成并添加随机强密码吗？${skipped ? `另有 ${skipped} 个账号已有密码或不符合条件，将自动跳过。` : ""}`) || !owns(attempt)) return;
      const confirmed = verify({ ids, snapshot }, job => job.canAddPassword);
      const data = await submitAccountCommand("/api/jobs/add-password-batch", { ids, ...latest.current.settings.proxy.commandOptions }, null, confirmed);
      if (owns(attempt)) consumeBatch(data, { ids }, "添加密码", attempt);
    } catch (error) {
      if (!owns(attempt)) return;
      try {
        if (!error.data?.jobs) throw error;
        consumeBatch(error.data, { ids }, "添加密码", attempt);
      } catch (receiptError) { latest.current.feedback.setError(receiptError.message); }
    } finally { finish(attempt); }
  }

  function downloadSelection(action) {
    if (!action) return { jobs: [], problem: "" };
    if (latest.current.accounts.refresh.verified === false) return { jobs: [], problem: unverifiedAccounts };
    const jobs = lookup(action.ids);
    if (!matchesSnapshot(action, canDownload, jobs) || jobs.some(job => job.totpExportBlocked)) return { jobs: [], problem: changedAccount().message };
    return { jobs: jobs.filter(canDownload), problem: "" };
  }
  function requestDownload(id) {
    if (!canOpen()) return;
    const ids = id ? [id] : [...latest.current.accounts.selectedJobIds];
    const jobs = lookup(ids);
    if (jobs.some(job => !job || job.totpExportBlocked) || !jobs.some(canDownload)) return;
    publish({ downloadAction: { id, ids, snapshot: capture(ids, canDownload, jobs) } });
  }
  const { jobs: downloadJobs, problem: downloadProblem } = downloadSelection(view.downloadAction);
  function submitDownload(format) {
    const action = view.downloadAction;
    if (!current() || !action || session.view.downloadAction !== action || !["sub2api", "cpa"].includes(format)) return;
    const { jobs } = downloadSelection(action);
    if (!jobs.length) return;
    const filename = jobs.length > 1 ? "credentials.zip" : credentialFilename(jobs[0].email);
    return download("download", "/api/jobs/download-batch?format=" + format, jobs, filename);
  }
  function exportSelectedSource() {
    if (!canOpen()) return;
    const ids = [...latest.current.accounts.selectedJobIds];
    if (!ids.length) return;
    return download("source", "/api/jobs/export-source", lookup(ids), `chatgpt-account-source-${ids.length}-accounts-${localTimestamp()}.txt`);
  }
  async function download(kind, url, jobs, filename) {
    const attempt = begin(kind);
    if (!attempt) return;
    if (kind === "download") publish({ downloadAction: null });
    try {
      const options = { headers: { "x-console-token": token, "content-type": "application/json" },
        method: "POST", body: JSON.stringify(privateSelection(jobs)), cache: "no-store", redirect: "error" };
      const response = await fetch(url, options);
      if (!owns(attempt)) return;
      if (!response.ok) throw new Error((await response.json()).error || (kind === "source" ? "原始信息导出失败" : "授权文件下载失败"));
      await saveDownloadResponse(response, filename, () => owns(attempt));
      if (owns(attempt)) latest.current.feedback.setError("");
    } catch (error) { if (owns(attempt)) latest.current.feedback.setError(error.message); }
    finally { finish(attempt); }
  }
  async function deleteAccounts(ids, emailLabel = "") {
    if (!canOpen() || !ids.length || !latest.current.features.accountTrash || latest.current.trash.actionBusy || latest.current.trash.verificationRequired) return;
    const rows = lookup(ids, accounts);
    if (rows.some(job => !job?.email || !job.createdAt)) {
      latest.current.feedback.setError("账号身份不完整，请刷新列表后再确认移入回收站。");
      return;
    }
    // Preserve the exact RFC3339Nano string, including any sub-millisecond
    // precision. Reusing an ID after permanent removal creates a new account.
    const confirmed = rows.map(({id, email, createdAt}) => ({id, email, createdAt}));
    const snapshot = capture(ids, () => true, rows), trigger = removalFocus.capture(), attempt = begin("delete");
    if (!attempt) return;
    let focusOperation;
    try {
      if (!await latest.current.confirm("确定将" + (emailLabel ? "账号 " + emailLabel : "选中的 " + ids.length + " 条记录对应的账号") + "移入回收站吗？同邮箱的全部历史记录、日志、密码、2FA 与授权文件将一起保留，可在回收站恢复。Sub2API 中的账号不受影响。", { title: "移入回收站", confirmLabel: "移入回收站" }) || !owns(attempt)) return;
      verify({ ids, snapshot }, () => true);
      focusOperation = removalFocus.begin(trigger);
      sending();
      const receipt = await latest.current.trash.mutate("move", ids, confirmed);
      if (owns(attempt)) removalFocus.complete(focusOperation, receipt?.count > 0 || ["unknown", "partial"].includes(receipt?.outcome));
      else focusOperation?.guard.cancel();
      focusOperation = null;
    } catch (error) { if (owns(attempt)) latest.current.feedback.setError(error.message); }
    finally { removalFocus.complete(focusOperation, false); finish(attempt); }
  }
  const stopScope = cancellationScope(accounts.stats);
  async function cancelAllRunningJobs() {
    if (!canOpen() || !stopScope?.count) return;
    function stillSelected() {
      const now = cancellationScope(latest.current.accounts.stats);
      return now?.count === stopScope.count && now.version === stopScope.version;
    }
    if (!stillSelected()) return;
    const attempt = begin("cancel-all");
    if (!attempt) return;
    try {
      if (!await latest.current.confirm(`确定停止全部 ${stopScope.count} 条进行中和排队任务吗？包括当前筛选和页面以外的任务。`) || !owns(attempt)) return;
      if (!stillSelected()) throw new Error("排队或运行中的任务已变化，请重新确认停止范围。");
      sending();
      const headers = stopScope.version ? { "X-Account-Cancellation-Version": stopScope.version } : undefined;
      const data = await apiFetch(token, "/api/jobs/cancel-all", { method: "POST", headers });
      if (!owns(attempt)) return;
      // The global queue and the user's checked rows are independent sets.
      // A count-only stop receipt cannot confirm any selected row by ID.
      const { canceled } = decodeCancellationReceipt(data, stopScope);
      latest.current.feedback.setError("");
      latest.current.feedback.showNotice(canceled
        ? `已提交 ${canceled} 条停止请求。执行中的任务还需等待收尾。`
        : "没有需要停止的任务。");
    } catch (error) { if (owns(attempt)) latest.current.feedback.setError(error.message); }
    finally {
      if (owns(attempt) && attempt.dispatched) latest.current.accounts.refresh();
      finish(attempt);
    }
  }

  return { ...view,
    isBusy: () => current() && Boolean(session.pending || session.view.batchOpen || session.view.totpAction || session.view.reloginAction || session.view.manualUploadAction || session.view.downloadAction),
    batchIsCurrent: scope => current() && !!scope && session.view.batchOpen && session.view.batchScope === scope,
    canImportCredentials: scope => current() && !!token && !!scope && session.view.batchOpen && session.view.batchScope === scope && session.view.batchFormat === "credential-json" && !session.pending && !session.view.totpAction && !session.view.reloginAction && !session.view.manualUploadAction && !session.view.downloadAction && !latest.current.isBlocked?.(),
    openCredentialImport: () => { if (!canOpen(false)) return false; publish({batchOpen:true, batchScope:{}, batchFormat:"credential-json", batchError:""}); return true; },
    setEmail: email => publish({ email }), setBatchText: batchText => { if (view.batchScope === session.view.batchScope) publish({ batchText }); }, setBatchError: batchError => publish({ batchError }),
    setBatchFormat: value => { if (current() && !session.pending && !latest.current.isBlocked?.() && view.batchScope === session.view.batchScope) publish({ batchFormat: ["account", "mail-post", "credential-json"].includes(value) ? value : "auto" }); },
    setBatchOpen: batchOpen => { if (batchOpen ? canOpen(false) : current() && !session.pending && !latest.current.isBlocked?.() && view.batchScope === session.view.batchScope) publish({ batchOpen, batchScope: batchOpen ? {} : null, batchFormat: "auto" }); },
    clearDrafts: () => { if (current() && !session.pending) publish(emptyView()); },
    setTotpAction: () => closeDialog("totpAction"), setReloginAction: () => closeDialog("reloginAction"), setManualUploadAction: () => closeDialog("manualUploadAction"),
    createJob, createBatch, bindAccountScope, manualUploadProblem, requestManualUpload, submitManualUpload, setManualUploadTarget,
    reauthorizeSelected: () => openAuthorization([...latest.current.accounts.selectedJobIds], "reauthorize", true),
    forceReloginSelected: () => openAuthorization([...latest.current.accounts.selectedJobIds], "relogin", true),
    forceReloginAccount: job => openAuthorization([job.id], "relogin"), authorizeAccount: (job, kind) => openAuthorization([job.id], kind), submitReloginAction,
    setupTotpSelected: (reset = false) => openTotp([...latest.current.accounts.selectedJobIds], reset, true),
    setupTotpAccount: (job, reset, completeOnly) => openTotp([job.id], reset, false, completeOnly), submitTotpAction, addPasswordSelected,
    requestDownload, downloadJobs, downloadProblem, submitDownload, closeDownload: () => closeDialog("downloadAction"), exportSelectedSource, deleteAccounts,
    deleteSelected: () => deleteAccounts([...latest.current.accounts.selectedJobIds]), cancelAllRunningJobs, stopScope,
  };
}
