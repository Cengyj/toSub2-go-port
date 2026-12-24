import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  Ban,
  Check,
  ChevronLeft,
  ChevronRight,
  CircleAlert,
  Download,
  FileText,
  Filter,
  KeyRound,
  ListPlus,
  LoaderCircle,
  LogIn,
  Mail,
  Plus,
  RefreshCw,
  RotateCcw,
  Send,
  ShieldCheck,
  Trash2,
  X,
} from "lucide-react";
import "./styles.css";
import {
  BROWSER_SETTINGS_KEYS,
  BROWSER_SECRET_SETTINGS_KEYS,
  INVENTORY_TARGET_PREFERENCE_KEY,
  countBatchLines,
  hasSub2ApiConnection,
  parseEmailFilter,
  readLocalSetting,
} from "./lib/console.js";
import { browserTimeZone } from "./lib/accountExpiration.js";
import { inventorySubject, isCredentialSubject, sameAccountDetail, sameAccountOperation, sameAccountRecord, subjectAuthorizationKey, unsupportedGrant } from "./lib/accountSubject.js";
import { cpaUploadEffect, sub2UploadEffect, uploadTargetLabel } from "./lib/uploadTarget.js";
import { CPASettings } from "./components/cpa-settings.jsx";
import { DownloadFormatDialog, ManualUploadDialog } from "./components/upload-target.jsx";
import { useCPASettings } from "./hooks/cpaSettings.js";
import { usePoolMonitor } from "./hooks/poolMonitor.js";
import { useAccountPolling } from "./hooks/serverState.js";
import { useAccountInsights } from "./hooks/accountInsights.js";
import { useAccountSubscription } from "./hooks/accountSubscription.js";
import { subscriptionResponseIsCurrent } from "./lib/accountSubscription.js";
import { useAccountQuality } from "./hooks/accountQuality.js";
import { describeQualityReceipt } from "./lib/accountQuality.js";
import { AccountQualitySettings, AccountQualityDialog } from "./components/account-quality.jsx";
import { useNotice } from "./hooks/notice.js";
import { useAccountTrash } from "./hooks/accountTrash.js";
import { AccountTrashPage, AccountTrashSettings } from "./components/account-trash.jsx";
import { describeInsightSubmission, insightSnapshotForJob } from "./lib/accountInsights.js";
import { AccountInsightsSettings, AccountInsightsDialog, AccountInsightsMonitor } from "./components/account-insights.jsx";
import {
  EmptyState,
  TotpActionDialog,
  ReloginActionDialog,
  AccountInfoDialog,
  JobRow,
} from "./components/accounts.jsx";
import { JobLogs } from "./components/job-logs.jsx";
import {
  SmsSettingsDialog,
  MailSettingsDialog,
  Sub2ApiSettingsDialog,
} from "./components/SettingsDialogs.jsx";
import {
  AppShell,
  AccountsOverview,
  ConfigurationPage,
  MonitorPage,
  useTheme,
} from "./components/shell.jsx";
import {
  DialogFrame,
  ActionMenu,
  useConfirmation,
} from "./components/ui.jsx";

import { useSmsSettings } from "./hooks/smsSettings.js";
import { useMailSettings } from "./hooks/mailSettings.js";
import { useSub2ApiSettings } from "./hooks/sub2apiSettings.js";
import { useAccountCollection } from "./hooks/accountCollection.js";
import { useAccountCommands } from "./hooks/accountCommands.js";
import { useConsoleConnection } from "./hooks/consoleConnection.js";
import { useUploadPreference } from "./hooks/uploadPreference.js";
import { useProxySettings } from "./hooks/proxySettings.js";
import { useMaintenance } from "./hooks/maintenance.js";
import { MaintenanceSettings } from "./components/maintenance.jsx";
import { useInventoryWorkspace, inventorySelectionItem, sameCredentialSelection } from "./components/inventory/warehouse.jsx";
import { CredentialRow } from "./components/credential-row.jsx";
import { canReviewAccountWait, inventoryGroups, inventoryStates } from "./lib/inventory.js";
import { MonitorInventoryHistory, MonitorInventorySettings } from "./components/monitorInventory.jsx";

const directoryPreference = "tosub2.account-directory-type";
const emptyDirectoryFilter = type => ({type, q:"", source:"", state:"", batchId:""});
function initialDirectoryType() {
  return "all";
}

export function App() {
  const confirm = useConfirmation();
  const { connected, setConnected, token, features, connectionError, setConnectionError } = useConsoleConnection();
  const accounts = useAccountCollection();
  const { jobs, setJobs, expandedLogRecord, setExpandedLogRecord, selectedJobIds, setSelectedJobIds, setJobSelectionIndex, page, setPage, pagination, setPagination, stats, setStats,
    downloadableSelectedCount, canDownloadSelected, canReauthorizeSelected, hasImportedSelected, forceReloginSelectedCount, canForceReloginSelected, uploadBlockedSelected, canUploadSelected, totpSetupSelectedCount, canSetupTotpSelected, totpResetSelectedCount, canResetTotpSelected, canAddPasswordSelected, toggleJobSelection } = accounts;
  const { uploadTarget, setUploadTarget, uploadTargetSaved, setUploadTargetSaved, selectUploadTarget } = useUploadPreference();
  const [activePage, setActivePage] = useState(() => ["accounts", "trash", "settings", "monitor"].includes(location.hash.slice(1)) ? location.hash.slice(1) : "accounts");
  const [directoryFilter, setDirectoryFilter] = useState(() => emptyDirectoryFilter(initialDirectoryType()));
  const [directoryDraft, setDirectoryDraft] = useState(directoryFilter);
  const [credentialImportFiles, setCredentialImportFiles] = useState([]);
  const [credentialPaneScope, setCredentialPaneScope] = useState(null);
  const [closingImport, setClosingImport] = useState(null);
  const [directory, setDirectory] = useState(null);
  const [batchScopeAction, setBatchScopeAction] = useState(null);
  const batchScopeRef = useRef(null);
  const directorySession = useMemo(() => ({token}), [token]);
  useEffect(() => { try { sessionStorage.setItem(directoryPreference, directoryFilter.type); } catch {} }, [directoryFilter.type]);
  useEffect(() => { if (location.hash === "#inventory") history.replaceState(null, "", "#accounts"); }, []);
  const accountFeedback = useNotice();
  const settingsFeedback = useNotice();
  const pageFeedback = { accounts: accountFeedback, settings: settingsFeedback }[activePage];
  const accountsActive = activePage === "accounts";
  const [settingsTab, setSettingsTab] = useState("overview");
  const monitorRecovery = useRef({token, runs:{}});
  if (monitorRecovery.current.token !== token) monitorRecovery.current = {token, runs:{}};
  const [monitorRun, setMonitorRun] = useState(null);
  const monitorReviewRequest = useRef(0);
  useEffect(() => { setMonitorRun(null); }, [token]);
  const inventoryRecovery = useRef({token, runs:{}});
  if (inventoryRecovery.current.token !== token) inventoryRecovery.current = {token, runs:{}};
  const inventoryGuardRef = useRef({busy: false, dirty: false});
  const inventoryController = useRef(null);
  const [inventoryTarget, setInventoryTarget] = useState(() => readLocalSetting(INVENTORY_TARGET_PREFERENCE_KEY) === "sub2api" ? "sub2api" : "cpa");
  const [inventoryGuard, setInventoryGuard] = useState(inventoryGuardRef.current);
  const updateInventoryGuard = useCallback(change => {
    const next = {...inventoryGuardRef.current, ...change};
    if (next.busy === inventoryGuardRef.current.busy && next.dirty === inventoryGuardRef.current.dirty) return;
    inventoryGuardRef.current = next;
    setInventoryGuard(next);
  }, []);
  const [pendingNavigation, setPendingNavigation] = useState(null);
  const pendingDecision = useRef(null);
  const currentNavigation = useRef(null);
  const [theme, setTheme, themeStorageError] = useTheme();
  const [monitorView, setMonitorView] = useState("config");
  function selectMonitorTarget(value) {
    if (!["sub2api", "cpa"].includes(value) || poolMonitor.isSaving()) return;
    if (poolMonitor.browse(value) !== false) setMonitorRun(null);
  }
  const cpa = useCPASettings({ token, enabled: features.cpaUpload === true });
  const anyMonitorAvailable = Boolean(features.sub2apiMonitor || features.cpaUpload || features.credentialInventory);
  const poolMonitor = usePoolMonitor({ token, enabled: anyMonitorAvailable, active: activePage === "monitor" });
  const monitorTarget = poolMonitor.target;
  const monitorAvailable = features.credentialInventory === true || (monitorTarget === "cpa" ? features.cpaUpload === true : features.sub2apiMonitor === true);
  const uploadAvailable = uploadTarget === "cpa" ? features.cpaUpload === true : features.sub2apiUpload === true;
  const anyUploadAvailable = Boolean(features.sub2apiUpload || features.cpaUpload);
  const chooseManualUploadTarget = Boolean(features.sub2apiUpload && features.cpaUpload);
  const manualUploadTarget = chooseManualUploadTarget ? uploadTarget : features.cpaUpload ? "cpa" : "sub2api";
  const accountsHeadingRef = useRef(null);
  const [filterOpen, setFilterOpen] = useState(false);
  const [filterText, setFilterText] = useState("");
  const [filterError, setFilterError] = useState("");
  const [emailFilter, setEmailFilter] = useState([]);
  const [accountInfoJob, setAccountInfoJob] = useState(null);
  const [insightJob, setInsightJob] = useState(null);
  const [qualityJob, setQualityJob] = useState(null);
  const sms = useSmsSettings({ token, features, activePage, settingsTab });
  const protectedStorage = features.protectedIntegrationSettings === true;
  const mail = useMailSettings({ token, onError: settingsFeedback.setError, protectedStorage });
  const sub2api = useSub2ApiSettings({ token, enabled: features.sub2apiMonitor, activePage, settingsTab, protectedStorage });
  const proxy = useProxySettings({ token, protectedStorage });
  const { value: accountProxyUrl, draft: proxyDraft, setDraft: setProxyDraft, save: saveAccountProxy } = proxy;
  const [browserSettingsError, setBrowserSettingsError] = useState("");
  const settingsSection = sms.isOpen ? "sms" : mail.isOpen ? "mail" : sub2api.isOpen ? "sub2api" : settingsTab;
  const [accountTotal, setAccountTotal] = useState(0);
  // The quality editor uses the current rows for its model catalog selector.
  const needsRows = accountsActive || (activePage === "settings" && settingsSection === "quality" && features.accountQuality === true);
  const directoryAvailable = features.accountDirectory === true;
  const summaryOnly = (features.accountSummary === true || directoryAvailable) && !needsRows;
  const refreshAccounts = useAccountPolling({ token, page, emailFilter, summaryOnly, directory:directoryAvailable, directoryFilter, setDirectory, setTotal: setAccountTotal, setJobs, setJobSelectionIndex, setPagination, setStats, setConnected, setPage, setConnectionError });
  const latestAccountRefresh = useRef(refreshAccounts);
  latestAccountRefresh.current = refreshAccounts;
  const reloadDirectory = useCallback(() => latestAccountRefresh.current(), []);
  const trash = useAccountTrash({ token, enabled: features.accountTrash === true, active: activePage === "trash",
    onMutationStart: () => refreshAccounts.invalidate?.(),
    onMutation: receipt => {
      if (receipt?.action === "move" && receipt.affectedIds.length) {
        const affected = new Set(receipt.affectedIds);
        setJobs(current => current.filter(job => !affected.has(job.id)));
        setJobSelectionIndex(current => current.filter(job => !affected.has(job.id)));
        setSelectedJobIds(current => new Set([...current].filter(id => !affected.has(id))));
        setExpandedLogRecord(current => current && affected.has(current.id) ? null : current);
        setAccountInfoJob(current => current && affected.has(current.id) ? null : current);
        setInsightJob(current => current && affected.has(current.id) ? null : current);
        setQualityJob(current => current && affected.has(current.id) ? null : current);
      }
      refreshAccounts();
    },
  });

  const sub2Configured = hasSub2ApiConnection(sub2api.settings);
  const uploadConfigured = uploadTarget === "cpa" ? cpa.configured : sub2Configured;
  const uploadTargets = { sub2api: { available: Boolean(features.sub2apiUpload), configured: sub2Configured }, cpa: { available: features.cpaUpload === true, configured: cpa.configured } };
  uploadTargets.sub2api.ready = uploadTargets.sub2api.configured && sub2api.ready && !sub2api.saving;
  uploadTargets.sub2api.status = sub2api.saving ? "正在保存配置" : sub2api.protection?.repairRequired ? "配置需修复" : !sub2api.ready ? "配置待核实" : uploadTargets.sub2api.configured ? "已配置" : "未配置";
  uploadTargets.cpa.ready = cpa.configured && !cpa.loading && !cpa.saving && !cpa.readFailed;
  uploadTargets.cpa.detail = uploadTargets.cpa.ready ? `优先级 ${cpa.settings.priority} · 权重 ${cpa.settings.weight}` : "";
  uploadTargets.cpa.status = cpa.loading ? "正在读取配置" : cpa.saving ? "正在保存配置" : cpa.uncertain || cpa.conflict || cpa.readFailed || cpa.settings?.error ? "配置待核实" : !cpa.loaded ? "尚未读取配置" : cpa.configured ? "已配置" : "未配置";

  const commands = useAccountCommands({ token, features, accounts: { ...accounts, refresh: refreshAccounts },
    settings: { proxy, mail, sub2api, cpa, uploadTargets, uploadTarget, selectUploadTarget },
    feedback: accountFeedback, confirm, trash, headingRef: accountsHeadingRef,
    isBlocked: () => Boolean(batchScopeRef.current) || inventoryGuardRef.current.busy || inventoryController.current?.isBusy() || inventoryController.current?.isOpen?.(),
    navigation: { imported() { revealImportedRecords("accounts"); }, configure(target) { if (navigatePage("settings") !== false) selectSettingsSection(target); } },
  });
  const { email, setEmail, batchOpen, setBatchOpen, batchText, setBatchText, batchFormat, setBatchFormat, batchBusy, batchError, setBatchError, batchAction,
    totpAction, setTotpAction, reloginAction, setReloginAction, manualUploadAction, setManualUploadAction, setManualUploadTarget,
    createJob, createBatch, manualUploadProblem, requestManualUpload, submitManualUpload, downloadAction, downloadJobs, requestDownload, submitDownload, closeDownload, reauthorizeSelected,
    setupTotpSelected, setupTotpAccount, submitTotpAction, addPasswordSelected, forceReloginSelected, forceReloginAccount,
    authorizeAccount, submitReloginAction, exportSelectedSource, deleteAccounts, deleteSelected, cancelAllRunningJobs } = commands;
  const importPaneSequence = useRef(0);
  const importPaneKey = useMemo(() => ++importPaneSequence.current, [commands.batchScope]);
  function openCredentialImport(files = []) {
    if (!commands.openCredentialImport()) return false;
    setCredentialImportFiles(files);
    return true;
  }
  function closeBatchImport() {
    if (!inventoryGuardRef.current.busy && !batchBusy) setBatchOpen(false);
  }
  function closeCredentialImport(scope) {
    if (!commands.batchIsCurrent(scope)) return;
    setClosingImport({session:directorySession, scope});
  }

  const credentialPage = useMemo(() => directory ? {items:directory.credentials, selection:directory.credentialSelection,
    total:directory.credentialSelection.length, page:directory.pagination.page, pageSize:directory.pagination.pageSize, counts:directory.credentialCounts} : null, [directory]);
  const credentialList = useMemo(() => ({data:credentialPage,
    get fresh() { return directoryAvailable && accountsActive && refreshAccounts.verified; },
    get loading() { return !refreshAccounts.verified; },
    error:connectionError, reload:reloadDirectory, timeZone:browserTimeZone()}),
    [credentialPage, directoryAvailable, accountsActive, refreshAccounts.verified, connectionError, reloadDirectory]);
  const accountCommandBusy = Boolean(batchAction || batchOpen || totpAction || reloginAction || manualUploadAction || downloadAction || trash.actionBusy || trash.verificationRequired);
  const inventory = useInventoryWorkspace({token, onActivity:value => updateInventoryGuard({busy:value}), onConfigure:configureTargetService,
    preferredTarget:inventoryTarget, recovery:inventoryRecovery.current, active:accountsActive && directoryAvailable,
    list:credentialList, blocked:accountCommandBusy, isBlocked:() => Boolean(batchScopeRef.current) || commands.isBusy() || Boolean(trash.actionBusy || trash.verificationRequired),
    onOpenImport:openCredentialImport, onImported:() => revealImportedRecords(), onViewRun:(operationId, target) => openInventoryMonitor({operationId, target, records:true})});
  inventoryController.current = inventory;
  const credentialImportActive = batchOpen && batchFormat === "credential-json";
  useEffect(() => {
    if (credentialImportActive) setCredentialPaneScope(commands.batchScope);
    else if (!batchOpen) setCredentialPaneScope(null);
  }, [credentialImportActive, batchOpen, commands.batchScope]);
  useEffect(() => { if (credentialImportFiles.length) setCredentialImportFiles([]); }, [credentialImportFiles]);
  useEffect(() => {
    if (!closingImport) return;
    if (closingImport.session !== directorySession || !commands.batchIsCurrent(closingImport.scope)) { setClosingImport(null); return; }
    if (inventoryGuard.busy || batchBusy) return;
    setClosingImport(null);
    setBatchOpen(false);
  }, [closingImport, directorySession, commands.batchScope, inventoryGuard.busy, batchBusy]);
  const displayedJobs = new Map(jobs.map(job => [job.id, job]));
  const directoryRows = directoryAvailable ? (directory?.items || []).filter(row => row.type !== "account" || displayedJobs.has(row.account.id)) : jobs.map(account => ({type:"account", id:"account:" + account.id, account}));
  const credentialRows = directoryAvailable ? directory?.credentials || [] : [];
  const selectedCredentialCount = inventory.selected.size;
  const totalSelected = selectedJobIds.size + selectedCredentialCount;
  const mixedSelection = selectedJobIds.size > 0 && selectedCredentialCount > 0;
  const subjectIndex = useMemo(() => new Map([
    ...accounts.jobSelectionIndex.map(record => [record.id, record]),
    ...jobs.map(record => [record.id, record]),
    ...(directory?.credentialSelection || []).map(item => { const subject = inventorySubject(item); return [subject.id, subject]; }),
    ...credentialRows.map(item => { const subject = inventorySubject(item); return [subject.id, subject]; }),
  ]), [accounts.jobSelectionIndex, jobs, directory]);
  const selectedSubjectIDs = [...selectedJobIds, ...[...inventory.selected.keys()].map(id => "credential:" + id)];
  const observationSubjects = [...new Map([
    ...jobs.map(record => [record.id, record]),
    ...credentialRows.map(item => { const subject = inventorySubject(item); return [subject.id, subject]; }),
    ...[...selectedSubjectIDs, insightJob?.id, qualityJob?.id].filter(Boolean).flatMap(id => subjectIndex.has(id) ? [[id, subjectIndex.get(id)]] : []),
  ]).values()];
  const observationAuthority = useRef(null);
  observationAuthority.current = {session:directorySession, active:accountsActive, modelSettings:activePage === "settings" && settingsSection === "quality", index:subjectIndex, visible:displayedJobs};
  function accountRowCurrent(job) {
    const current = observationAuthority.current;
    return current.session === directorySession && current.active && latestAccountRefresh.current.verified &&
      sameAccountOperation(job, current.visible.get(job.id));
  }
  const sameLogRecord = (left, right) => sameAccountRecord(left, right) && left.accountRecordVersion === right.accountRecordVersion;
  function toggleJobLogs(job) {
    const current = observationAuthority.current;
    if (current.session !== directorySession || !current.active || !sameLogRecord(job, current.visible.get(job.id))) return;
    const { id, email, createdAt, accountRecordVersion } = job;
    setExpandedLogRecord(previous => sameLogRecord(previous, job) ? null : { id, email, createdAt, accountRecordVersion });
  }
  function observationsCurrent(ids, operation) {
    const current = observationAuthority.current;
    if (current.session !== directorySession || !(current.active || operation === "models" && current.modelSettings) || !latestAccountRefresh.current.verified
      || inventoryGuardRef.current.busy || commands.isBusy() || inventory.isBusy() || batchScopeRef.current) return false;
    return ids == null || ids.every(id => {
      const expected = subjectIndex.get(id), latest = current.index.get(id);
      if (!expected || !latest || subjectAuthorizationKey(expected) !== subjectAuthorizationKey(latest)) return false;
      // Batch and all-account requests receive per-subject eligibility from
      // the server. Keep single-row actions and model reads unavailable for
      // retired grants, without fencing cancellation of existing work.
      if (ids.length === 1 && operation !== "cancel" && unsupportedGrant(latest)) return false;
      if (!isCredentialSubject(latest)) return true;
      const pick = inventory.selected.get(latest.recordId);
      return !pick || pick.revision === latest.revision && pick.generation === latest.generation
        && (!pick.authorizationRevision || pick.authorizationRevision === latest.authorizationRevision);
    });
  }
  const rowIDs = refreshAccounts.loaded ? [...jobs.map(job => job.id), ...credentialRows.map(item => "credential:" + item.id), ...(insightJob ? [insightJob.id] : [])] : [];
  const insights = useAccountInsights({ token, ids: rowIDs, selectedIds: selectedSubjectIDs, subjects:observationSubjects,
    isCurrent:observationsCurrent, active: accountsActive, monitorActive: activePage === "monitor" && monitorView === "records" });
  const subscriptions = useAccountSubscription({ token, enabled: features.accountSubscription === true, subjects:observationSubjects,
    isCurrent:subject => observationsCurrent([subject?.id]),
    onVerify() { refreshAccounts.invalidate?.(); refreshAccounts(); }, onUpdated(updated, requested) {
      refreshAccounts.invalidate?.();
      if (isCredentialSubject(requested)) { refreshAccounts(); return; }
      const adopt = current => current?.id === updated.id && subscriptionResponseIsCurrent(updated, current, current) ? updated : current;
      setJobs(current => current.map(adopt)); setJobSelectionIndex(current => current.map(adopt));
      setInsightJob(adopt); setAccountInfoJob(adopt); refreshAccounts();
    } });
  const quality = useAccountQuality({ token, enabled: features.accountQuality === true, ids: rowIDs, selectedIds: selectedSubjectIDs,
    subjects:observationSubjects, isCurrent:observationsCurrent, detailId: qualityJob?.id,
    active: accountsActive && refreshAccounts.loaded, context: activePage });
  const querySettingsReady = insights.settingsLoaded && !insights.settingsLoading && !insights.verificationRequired && !insights.uncertain && !insights.saving;
  const needsProbeModel = quality.settingsLoaded && !quality.settings?.model?.trim();
  function rowProbeActions(subject) {
    const open = () => viewDetails(subject, setQualityJob);
    return {
      onViewQuality: open,
      onCheckQuality: needsProbeModel ? open : () => checkQuality([subject.id]),
      qualityCanCheck: needsProbeModel ? quality.canChooseModel(subject.id) : quality.canSubmit([subject.id]),
    };
  }
  async function checkQuality(ids = null, options) {
    if (!observationsCurrent(ids)) return;
    accountFeedback.setError("");
    try {
      const data = ids === null ? await quality.submitAll() : await quality.submit(ids, options);
      if (data) { const notice = describeQualityReceipt(data); accountFeedback.showNotice(notice.text, notice.tone, notice); }
    } catch (requestError) { accountFeedback.setError(requestError.message); }
  }
  async function refreshInsights(ids) {
    if (!observationsCurrent(ids)) return;
    accountFeedback.setError("");
    try {
      const data = await insights.submit(ids);
      if (data) { const notice = describeInsightSubmission(data); accountFeedback.showNotice(notice.text, notice.tone, notice); }
    } catch (requestError) { accountFeedback.setError(requestError.message); }
  }
  function viewDetails(subject, open) {
    const current = observationAuthority.current;
    if (current.session === directorySession && current.active && subject &&
      subjectAuthorizationKey(subject) === subjectAuthorizationKey(current.index.get(subject.id))) open(subject);
  }
  function currentDetail(subject) {
    if (!subject) return null;
    const row = subjectIndex.get(subject.id);
    if (!row && !refreshAccounts.verified) return subject;
    return row && subjectAuthorizationKey(row) === subjectAuthorizationKey(subject) ? row : null;
  }
  const currentInsightSubject = currentDetail(insightJob);
  const currentQualitySubject = currentDetail(qualityJob);
  const infoRecordChanged = Boolean(accountInfoJob && (refreshAccounts.verified || subjectIndex.has(accountInfoJob.id))
    && !sameAccountDetail(accountInfoJob, subjectIndex.get(accountInfoJob.id)));
  useEffect(() => {
    if (insightJob && !currentInsightSubject || qualityJob && !currentQualitySubject) {
      if (!currentInsightSubject) setInsightJob(null);
      if (!currentQualitySubject) setQualityJob(null);
      accountFeedback.setError("账号记录或授权已变化，请从当前列表重新打开详情。");
    }
  }, [insightJob, currentInsightSubject, qualityJob, currentQualitySubject]);

  const batchScopeState = useRef(null);
  batchScopeState.current = {session:directorySession, active:accountsActive, accounts:selectedJobIds, selectionRevision:accounts.selectionRevision, credentials:inventory.selected, refresh:refreshAccounts};
  const batchViewIsCurrent = () => batchScopeState.current.session === directorySession && batchScopeState.current.active &&
    batchScopeState.current.accounts === selectedJobIds && batchScopeState.current.credentials === inventory.selected;
  // Changing a selection revokes the dialog. A poll that only removed a
  // replaced account leaves the unrelated credential action available.
  const scopeIsCurrent = scope => !!scope && batchScopeRef.current === scope && batchScopeState.current.session === scope.session &&
    batchScopeState.current.active && batchScopeState.current.selectionRevision === scope.selectionRevision && batchScopeState.current.credentials === scope.credentials && batchScopeState.current.refresh.verified;
  const accountScopeCurrent = scopeIsCurrent(batchScopeAction) && batchScopeAction.accountsMatch();
  function closeBatchScope() { batchScopeRef.current = null; setBatchScopeAction(null); }
  useEffect(() => { closeBatchScope(); }, [directorySession, accountsActive]);
  function openBatchScope(kind, label, event, run) {
    if (!batchViewIsCurrent() || batchScopeRef.current || commands.isBusy() || inventory.isBusy() || inventory.isOpen() || !latestAccountRefresh.current.verified) return;
    const scope = {kind, label, session:directorySession, selectionRevision:accounts.selectionRevision, credentials:inventory.selected,
      accountIds:[...selectedJobIds], accountsMatch:commands.bindAccountScope(kind), credentialItems:inventory.selectedItems, trigger:event?.currentTarget, run};
    batchScopeRef.current = scope; setBatchScopeAction(scope);
  }
  function requestAccountAction(run, label, event) {
    if (!batchViewIsCurrent() || !selectedJobIds.size) return;
    if (selectedCredentialCount) openBatchScope("account", label, event, run);
    else run();
  }
  function requestSharedAction(kind, event) {
    if (!batchViewIsCurrent()) return;
    if (mixedSelection) { openBatchScope(kind, kind === "delete" ? "删除" : "上传", event); return; }
    if (selectedCredentialCount) {
      if (kind === "delete") inventory.openRemoval(event);
      else inventory.openUpload(event);
    } else if (selectedJobIds.size) {
      if (kind === "delete") void deleteSelected();
      else requestManualUpload([...selectedJobIds]);
    }
  }
  function chooseBatchScope(scope, type) {
    if (!scopeIsCurrent(scope) || type === "accounts" && !scope.accountsMatch()) return;
    closeBatchScope();
    if (scope.kind === "account") { scope.run(); return; }
    if (type === "accounts") {
      if (scope.kind === "delete") void deleteAccounts(scope.accountIds);
      else requestManualUpload(scope.accountIds);
    } else if (scope.kind === "delete") inventory.openRemoval({currentTarget:scope.trigger}, scope.credentialItems);
    else inventory.openUpload({currentTarget:scope.trigger}, scope.credentialItems);
  }
  const pageAccounts = features.bulkActions ? directoryRows.filter(row => row.type === "account").map(row => displayedJobs.get(row.account.id)) : [];
  const checkableCount = pageAccounts.length + inventory.checkable.length;
  const pageAllSelected = checkableCount > 0 && pageAccounts.every(job => selectedJobIds.has(job.id)) && inventory.checkable.every(item => inventory.selected.has(item.id));
  const pageExceedsSlots = !pageAllSelected && inventory.checkable.filter(item => !inventory.selected.has(item.id)).length > inventory.slots;
  const directoryBusy = inventoryGuard.busy || accountCommandBusy || Boolean(batchScopeAction);
  const pageSelectionDisabled = !refreshAccounts.verified || directoryBusy || !checkableCount || pageExceedsSlots;
  const selectionPage = useRef(null);
  selectionPage.current = {page, accounts:pageAccounts, credentials:inventory.checkable, disabled:pageSelectionDisabled};
  const accountSourceTotal = directoryAvailable ? directory?.counts.accounts ?? null : pagination.totalAll ?? pagination.total;
  const hasDirectoryFilter = directoryAvailable && (directoryFilter.type !== "all" || Boolean(directoryFilter.q || directoryFilter.source || directoryFilter.state || directoryFilter.batchId));
  const hasDirectoryDraft = directoryAvailable && (directoryDraft.type !== "all" || Boolean(directoryDraft.q.trim() || directoryDraft.source || directoryDraft.state || directoryDraft.batchId.trim()));
  const filtersActive = emailFilter.length > 0 || hasDirectoryFilter;
  function toggleDirectoryPage() {
    const current = selectionPage.current;
    if (!batchViewIsCurrent() || pageSelectionDisabled || current.disabled || current.page !== page ||
      !latestAccountRefresh.current.verified || batchScopeRef.current || inventory.isBusy() || commands.isBusy() ||
      current.accounts.length !== pageAccounts.length || pageAccounts.some((job, i) => !sameAccountRecord(job, current.accounts[i])) ||
      current.credentials.length !== inventory.checkable.length ||
      inventory.checkable.some((item, i) => !sameCredentialSelection(item, current.credentials[i]))) return;
    setSelectedJobIds(previous => {
      const next = new Set(previous);
      pageAccounts.forEach(({id}) => pageAllSelected ? next.delete(id) : next.add(id));
      return next;
    });
    inventory.toggle(current.credentials, !pageAllSelected);
  }
  function clearDirectorySelection() {
    if (inventory.isBusy() || commands.isBusy()) return;
    setSelectedJobIds(new Set()); inventory.clearSelection();
  }
  function toggleCredential(item) {
    const current = selectionPage.current;
    if (!batchViewIsCurrent() || current.page !== page || !latestAccountRefresh.current.verified ||
      !current.credentials.some(row => sameCredentialSelection(item, row))) return;
    inventory.toggle([item], !inventory.selected.has(item.id));
  }
  function changeDirectoryFilter(change) {
    if (inventory.isBusy() || commands.isBusy()) return false;
    const next = {...directoryFilter, ...change};
    if (change.type && change.type !== "credentials") next.source = next.state = next.batchId = "";
    if (next.source || next.state || next.batchId) next.type = "credentials";
    setDirectoryFilter(next); setDirectoryDraft(next); setPage(1); setExpandedLogRecord(null); clearDirectorySelection();
    return true;
  }
  function changeDirectoryDraft(change) {
    setDirectoryDraft(current => {
      const next = {...current, ...change};
      if (change.type && change.type !== "credentials") next.source = next.state = next.batchId = "";
      return next;
    });
  }
  function revealImportedRecords() {
    // A validated import receipt changes this view even while its own write
    // guard is closing. Clear prior filters so the saved domain is visible.
    if (directoryAvailable) setDirectoryFilter(emptyDirectoryFilter("all"));
    setDirectoryDraft(emptyDirectoryFilter("all")); setEmailFilter([]); setFilterText(""); setFilterError("");
    setPage(1); setExpandedLogRecord(null); setSelectedJobIds(new Set());
    if (inventoryController.current) inventoryController.current.setSelected(new Map());
    inventoryRecovery.current.uploadSelection = null;
    reloadDirectory();
  }
  function openCredentialInventory() {
    navigatePage("accounts", false, () => { if (hasDirectoryFilter || emailFilter.length) changeDirectoryFilter(emptyDirectoryFilter("all")); setEmailFilter([]); setFilterText(""); });
  }
  const maintenance = useMaintenance({ token, enabled: features.maintenance === true, active: activePage === "settings" && settingsSection === "overview" });
  // Only writes block navigation. Leaving a read-only editor cancels its scoped read.
  const settingsSaving = inventoryGuard.busy || poolMonitor.inventoryBusy || sms.saving || proxy.saving || mail.saving || sub2api.saving || maintenance.saving || insights.saving || trash.saving || quality.saving || cpa.saving || poolMonitor.saving || poolMonitor.checking;
  const settingsDirty = inventoryGuard.dirty || sms.isOpen && sms.dirty || mail.isOpen && mail.dirty || sub2api.isOpen && sub2api.dirty
    || (activePage === "settings" && settingsTab === "network" && proxyDraft !== accountProxyUrl)
    || (activePage === "settings" && settingsTab === "insights" && insights.dirty)
    || (activePage === "settings" && settingsTab === "trash" && trash.dirty)
    || (activePage === "settings" && settingsTab === "quality" && quality.dirty)
    || (activePage === "settings" && settingsTab === "cpa" && cpa.dirty)
    || (activePage === "monitor" && poolMonitor.dirty);

  function settingsWritePending() {
    return inventoryGuardRef.current.busy || settingsSaving || sms.isSaving() || proxy.isSaving() || mail.isSaving() || sub2api.isSaving() || maintenance.isSaving() || cpa.isSaving() || poolMonitor.isSaving();
  }
  // The set of keys covered by a browser-only confirmation changes when
  // protected storage becomes available, even on the same settings page.
  const clearDisabled = batchBusy || Boolean(batchAction) || settingsSaving;
  const editorScope = useMemo(() => ({}), [directorySession, protectedStorage, activePage, settingsSection]);
  const clearScope = useMemo(() => ({}), [editorScope, clearDisabled]);
  const latestClearScope = useRef(clearScope);
  latestClearScope.current = clearScope;
  const canClear = () => latestClearScope.current === clearScope && activePage === "settings" && !clearDisabled && !settingsWritePending();
  async function clearBrowserSettings() {
    if (!canClear()) return;
    if (!await confirm(protectedStorage ? "确定清除当前浏览器的主题和账号操作偏好吗？" : "请先备份需要保留的配置。确定清除当前浏览器保存的接码平台、邮件 API、Sub2API、代理、主题和账号操作偏好吗？服务端任务及号池监控配置需通过本地服务清理操作删除。")) return;
    if (!canClear()) return;
    try {
      for (const key of BROWSER_SETTINGS_KEYS) if (!protectedStorage || !BROWSER_SECRET_SETTINGS_KEYS.includes(key)) window.localStorage.removeItem(key);
      sessionStorage.removeItem(directoryPreference);
    } catch {
      setBrowserSettingsError("网页配置未能全部清除，请检查浏览器的站点存储权限后重试。");
      return;
    }
    if (!protectedStorage) { sms.clear(); mail.clear(); sub2api.clear(); proxy.clear(); }
    setUploadTarget("sub2api");
    setInventoryTarget("cpa");
    setDirectoryFilter(emptyDirectoryFilter("all")); setDirectoryDraft(emptyDirectoryFilter("all"));
    setUploadTargetSaved(true);
    setTheme("light", false);
    commands.clearDrafts();
    setAccountInfoJob(null);
    setExpandedLogRecord(null);
    setBrowserSettingsError("");
    settingsFeedback.showNotice(protectedStorage ? "已清除当前浏览器的主题和操作偏好；服务端配置、账号与后台功能保持不变。" : "已清除当前浏览器保存的网页配置及账号操作偏好。服务端数据请通过本地服务清理操作删除。", "success");
  }

  function leaveSettings(action) {
    if (settingsWritePending()) return false;
    if (inventoryGuardRef.current.dirty || settingsDirty || poolMonitor.isDirty?.()) {
      pendingDecision.current = { action, editorScope };
      setPendingNavigation(pendingDecision.current);
      return false;
    }
    if (pendingDecision.current) {
      pendingDecision.current = null;
      setPendingNavigation(null);
    }
    action();
    return true;
  }
  function decideNavigation(discard) {
    if (!pendingNavigation || pendingDecision.current !== pendingNavigation) return;
    pendingDecision.current = null;
    setPendingNavigation(null);
    const current = currentNavigation.current;
    if (discard && pendingNavigation.editorScope === current.editorScope && !current.settingsWritePending()) pendingNavigation.action();
  }
  function resetSettingsEditors() {
    insights.resetDraft();
    quality.resetDraft();
    trash.resetDraft();
    cpa.resetDraft();
    poolMonitor.resetDraft();
    sms.close();
    mail.close();
    sub2api.close();
    setSettingsTab("overview");
    setProxyDraft(accountProxyUrl);
  }
  function navigatePage(next, fromHistory = false, onArrive) {
    if (next === "inventory") return navigatePage("accounts", fromHistory, () => {
      if (hasDirectoryFilter || emailFilter.length) changeDirectoryFilter(emptyDirectoryFilter("all")); setEmailFilter([]); setFilterText("");
      onArrive?.();
      if (location.hash !== "#accounts") history.replaceState(null, "", "#accounts");
    });
    if (next === activePage) {
      if (onArrive && settingsWritePending()) {
        if (fromHistory) history.replaceState(null, "", `#${activePage}`);
        return false;
      }
      onArrive?.();
      return true;
    }
    // Restore the current route while a draft decision is pending.
    if (fromHistory && (settingsDirty || settingsWritePending() || inventoryGuardRef.current.dirty || poolMonitor.isDirty?.())) history.replaceState(null, "", `#${activePage}`);
    return leaveSettings(() => {
      resetSettingsEditors();
      setActivePage(next);
      if (next !== "monitor") setMonitorRun(null);
      onArrive?.();
      if (location.hash !== `#${next}`) location.hash = next;
      window.scrollTo({ top: 0 });
    });
  }
  function openInventoryMonitor({target = inventoryTarget, operationId, records = false} = {}) {
    return navigatePage("monitor", false, () => {
      if (poolMonitor.browse(target) === false) return;
      setMonitorRun(records ? {target, operationId} : null);
    });
  }
  const allowLegacyWait = Boolean(poolMonitor.status?.migrationRequired && !poolMonitor.readError && !poolMonitor.uncertain);
  function reviewMonitorWait(run) {
    if (!canReviewAccountWait(run, allowLegacyWait)) return false;
    return navigatePage("monitor", false, () => {
      if (poolMonitor.browse(run.target) === false) return;
      setMonitorRun({view:"config", target:run.target, operationId:run.operationId, action:run.action, legacyWait:run.legacyWait === true,
        policyRevision:run.policyRevision, configRevision:run.configRevision, reviewRequest:++monitorReviewRequest.current});
    });
  }
  function selectSettingsSection(next) {
    if (settingsSection === next) return;
    leaveSettings(() => {
      resetSettingsEditors();
      if (next === "sms") sms.open();
      else if (next === "mail") mail.open();
      else if (next === "sub2api") sub2api.open();
      else if (next === "cpa") { setSettingsTab(next); if (!cpa.loading && (!cpa.loaded || poolMonitor.status?.cpaRevision > cpa.settings?.revision)) void cpa.reload(); }
      else setSettingsTab(next);
    });
  }
  function closeSmsSettings() { leaveSettings(resetSettingsEditors); }
  function closeMailSettings() { leaveSettings(resetSettingsEditors); }
  function closeSub2ApiSettings() { leaveSettings(resetSettingsEditors); }
  function configureTargetService(target) {
    leaveSettings(() => {
      resetSettingsEditors();
      setActivePage("settings");
      location.hash = "settings";
      if (target === "sub2api") sub2api.open();
      else { setSettingsTab("cpa"); if (!cpa.loading) void cpa.reload(); }
      window.scrollTo({ top: 0 });
    });
  }
  // Opening a clean editor doesn't change the dirty flag. The browser's
  // retained listener still needs to close that editor and retire its buttons.
  currentNavigation.current = { navigatePage, editorScope, settingsWritePending };
  useEffect(() => {
    const onHash = () => {
      const requested = location.hash.slice(1);
      currentNavigation.current.navigatePage(["accounts", "trash", "settings", "monitor", "inventory"].includes(requested) ? requested : "accounts", true);
    };
    const onUnload = (event) => { if (settingsDirty || currentNavigation.current.settingsWritePending() || inventoryGuardRef.current.dirty || poolMonitor.isDirty?.()) { event.preventDefault(); event.returnValue = ""; } };
    window.addEventListener("hashchange", onHash);
    window.addEventListener("beforeunload", onUnload);
    return () => { window.removeEventListener("hashchange", onHash); window.removeEventListener("beforeunload", onUnload); };
  }, [activePage, settingsDirty, settingsSaving]);

  function applyEmailFilter(event) {
    event.preventDefault();
    if (directoryBusy) return;
    try {
      const emails = directoryAvailable && !filterText.trim() ? [] : parseEmailFilter(filterText);
      if (directoryAvailable && changeDirectoryFilter({...directoryDraft, q:directoryDraft.q.trim(), batchId:directoryDraft.batchId.trim()}) === false) return;
      setEmailFilter(emails);
      clearDirectorySelection();
      setExpandedLogRecord(null);
      setPage(1);
      setFilterError("");
      setFilterOpen(false);
    } catch (filterParseError) {
      setFilterError(filterParseError.message);
    }
  }

  function clearEmailFilter() {
    if (directoryBusy) return;
    if (directoryAvailable && changeDirectoryFilter(emptyDirectoryFilter("all")) === false) return;
    setEmailFilter([]);
    setFilterText("");
    clearDirectorySelection();
    setExpandedLogRecord(null);
    setPage(1);
    setFilterError("");
  }

  return (
    <AppShell page={activePage} trashAvailable={features.accountTrash === true} onNavigate={navigatePage} theme={theme} onThemeChange={setTheme} connected={connected} readFailure={refreshAccounts.readFailure} total={accountTotal}>
        {themeStorageError && (
          <div className="global-notice warning" role="status"><CircleAlert size={17} /><span>{themeStorageError}</span></div>
        )}
        {connectionError && (
          <div className="global-notice warning" role="status"><CircleAlert size={17} /><span>{refreshAccounts.readFailure ? (summaryOnly ? "账号总数未更新" : "账号列表未更新") : "状态同步暂时中断"}：{connectionError}。页面保留最近一次数据。</span>
            {token && <button type="button" onClick={refreshAccounts} aria-label="重新核实账号状态"><RefreshCw size={16} /></button>}</div>
        )}
        {refreshAccounts.discoveryIncomplete && !connectionError && (
          <div className="global-notice warning" role="status"><CircleAlert size={17} /><span>本地输出发现尚未完成，账号总数可能不全。系统会自动重新核实。</span></div>
        )}
        {sub2api.monitorConnectionError && !connectionError && (activePage === "settings" && settingsSection === "sub2api") && (
          <div className="global-notice warning" role="status"><CircleAlert size={17} /><span>Sub2API 监控状态暂未更新：{sub2api.monitorConnectionError}。页面保留最近一次巡检结果。</span></div>
        )}
        {activePage === "accounts" && insights.summaryError && !connectionError && <div className="global-notice warning" role="status"><CircleAlert size={17} /><span>账号查询摘要暂未更新：{insights.summaryError}。页面保留最近一次结果。</span></div>}
        {pageFeedback?.message && (
          <div className={pageFeedback.tone === "error" ? "global-error" : `global-notice ${pageFeedback.tone}`} role={pageFeedback.tone === "error" ? "alert" : "status"}>
            {pageFeedback.tone === "success" ? <Check size={17} /> : ["error", "warning"].includes(pageFeedback.tone) ? <CircleAlert size={17} /> : pageFeedback.tone === "active" ? <LoaderCircle className="spin" size={17} /> : <FileText size={17} />}
            <span>{pageFeedback.message}</span>
            <button type="button" onClick={pageFeedback.clearNotice} title="关闭"><X size={16} /></button>
          </div>
        )}

      {trash.notice && ["accounts", "trash"].includes(activePage) && <div className={"global-notice " + trash.notice.tone} role="status"><span>{trash.notice.message}</span><button type="button" onClick={trash.clearNotice} title="关闭"><X size={16} /></button></div>}
      {needsRows && !accountsActive && token && !refreshAccounts.verified && !connectionError && <div className="global-notice info" role="status"><LoaderCircle className="spin" size={17} /><span>正在核实账号列表…</span></div>}
      <section className="accounts-section" aria-label="账号管理" hidden={!accountsActive} aria-busy={!refreshAccounts.verified}
        {...(directoryAvailable && accountsActive ? inventory.dragHandlers : {})}>
        <AccountsOverview stats={stats} total={accountTotal} accountsIncluded={!directoryAvailable || directory?.counts.accounts != null}
          insightsEnabled={features.accountInsights === true && insights.settingsLoaded}
          refreshSummary={insights.refreshSummary}
          refreshError={insights.statusError} onVerifyRefresh={() => insights.reloadStatus?.()} />
        <div className="section-card account-list-card">
        <div className="account-list-header">
          <div className="account-list-title">
            <h2 ref={accountsHeadingRef} tabIndex={-1}>{features.accountQuality === true ? "账号信息与操作" : features.accountInsights === true && insights.settingsLoaded ? "账号用量与操作" : "账号列表"}</h2>
            <p role="status">{token && !refreshAccounts.verified ? (connectionError ? "账号列表待核实" : "正在核实账号列表…") : emailFilter.length || directoryAvailable && Boolean(directoryFilter.q || directoryFilter.source || directoryFilter.state || directoryFilter.batchId)
              ? `匹配 ${pagination.total} 条，共 ${pagination.totalAll ?? pagination.total} 条${!directoryAvailable || directoryFilter.type === "accounts" ? "任务" : "记录"}`
              : (pagination.total ? `共 ${pagination.total} 条${!directoryAvailable || directoryFilter.type === "accounts" ? "任务" : "记录"}` : !directoryAvailable || directoryFilter.type === "accounts" ? "添加邮箱或批量导入账号" : "添加账号或导入凭证")}</p>
          </div>
          <div className="account-list-tools">
        {(features.bulkActions || directoryAvailable) && directoryRows.length > 0 && (
            <div className="selection-summary" inert={!refreshAccounts.verified || directoryBusy || undefined}>
              <span className="selection-count" role="status">已选 <strong>{totalSelected}</strong> 条{selectedJobIds.size > 0 && selectedCredentialCount > 0 && <> · 账号 {selectedJobIds.size} / 纯凭证 {selectedCredentialCount}</>}</span>
              <button type="button" className="selection-text-button" onClick={toggleDirectoryPage} disabled={pageAllSelected || pageSelectionDisabled} title={pageExceedsSlots ? "本页凭证超过剩余可选数量，请逐条选择" : undefined}>
                本页全选
              </button>
              {totalSelected > 0 && (
                <button type="button" className="selection-text-button" onClick={clearDirectorySelection}>
                  清除选择
                </button>
              )}
            </div>
          )}
            <div className="account-action-tools">
          <form className="add-form account-add-form" onSubmit={createJob}>
            <div className="email-field">
              <Mail size={17} aria-hidden="true" />
              <input
                type="email"
                value={email}
                onChange={(event) => setEmail(event.target.value)}
                placeholder="输入邮箱地址"
                autoComplete="email"
                aria-label="邮箱地址"
                required
              />
            </div>
            <button className="primary-button" type="submit" disabled={!token || directoryBusy}>
              <Plus size={17} />
              添加账号
            </button>
            <button ref={directoryAvailable ? inventory.importButton : undefined} className="secondary-button" type="button" onClick={() => { setBatchError(""); setBatchOpen(true); }} disabled={!token || directoryBusy}>
              <ListPlus size={17} />
              批量导入
            </button>
            <button
              className={`secondary-button ${filtersActive ? "filter-active" : ""}`}
              type="button"
              aria-label="筛选账号"
              onClick={() => { setFilterError(""); setFilterText(emailFilter.join("\n")); setDirectoryDraft({...directoryFilter}); setFilterOpen(true); }}
              disabled={!token || directoryBusy}
            >
              <Filter size={17} />
              {emailFilter.length ? `筛选 ${emailFilter.length}` : "筛选账号"}
            </button>
            {filtersActive && (
              <button className="selection-text-button clear-filter-button" type="button" disabled={directoryBusy} onClick={clearEmailFilter}>
                清除筛选
              </button>
            )}
          </form>
        {(features.bulkActions || directoryAvailable) && directoryRows.length > 0 && (
            <div className="bulk-actions account-batch-actions" inert={!refreshAccounts.verified || inventoryGuard.busy || undefined} role="group" aria-label="账号批量操作">
              {features.forceRelogin && (
                <button type="button" className="relogin-button bulk-button" onClick={event => requestAccountAction(forceReloginSelected, "重登授权", event)} disabled={!canForceReloginSelected || Boolean(batchAction)} title={`选中账号中 ${forceReloginSelectedCount} 个可重登授权`}>
                  {batchAction === "relogin" ? <LoaderCircle className="spin" size={15} /> : <LogIn size={15} />}
                  重登授权
                </button>
              )}
              {features.totpReset && (
                <button type="button" className="secondary-button bulk-button" onClick={event => requestAccountAction(() => setupTotpSelected(true), "重置 2FA", event)} disabled={!canResetTotpSelected || Boolean(batchAction)} title={`选中账号中 ${totpResetSelectedCount} 个可重置；其他账号跳过`}>
                  {batchAction === "reset-2fa" ? <LoaderCircle className="spin" size={15} /> : <RotateCcw size={15} />}
                  重置 2FA
                </button>
              )}
              {anyUploadAvailable && (
                <button type="button" className="secondary-button bulk-button" aria-label={chooseManualUploadTarget ? "选择上传目标" : `上传 ${uploadTargetLabel(manualUploadTarget)}`} onClick={event => requestSharedAction("upload", event)} disabled={directoryBusy || (!canUploadSelected && (!selectedCredentialCount || inventory.batchDisabled || inventory.uploadLimitReached || inventory.uploadIneligible))} title={uploadBlockedSelected ? "请等待选中账号的当前流程结束或完成本地保存" : chooseManualUploadTarget ? "选择 Sub2API 或 CPA 后上传选中账号" : manualUploadTarget === "cpa" ? cpaUploadEffect : sub2UploadEffect}>
                  {batchAction === "upload" ? <LoaderCircle className="spin" size={15} /> : <Send size={15} />}
                  上传
                </button>
              )}
              {(features.accountTrash === true || directoryAvailable) && <button type="button" className="delete-button bulk-button" onClick={event => requestSharedAction("delete", event)} disabled={directoryBusy || !(selectedJobIds.size > 0 && features.accountTrash && !trash.actionBusy && !trash.verificationRequired) && !(selectedCredentialCount > 0 && inventory.canRemove && !inventory.batchDisabled)} title={mixedSelection ? "分别选择账号回收站或纯凭证本地删除范围" : selectedCredentialCount ? "删除所选凭证的本地授权材料" : "移入回收站，保留同邮箱账号资料和历史日志"}>
                {batchAction === "delete" ? <LoaderCircle className="spin" size={15} /> : <Trash2 size={15} />}
                删除
              </button>}
              <button type="button" className="secondary-button bulk-button" aria-label="刷新所选账号用量" aria-describedby="selected-insights-refresh-description" aria-busy={insights.selectedRefreshControl?.busy === true} disabled={!token || !connected || !selectedSubjectIDs.length || !querySettingsReady || insights.actionBusy || (insights.selectedRefreshControl?.disabled ?? true)} onClick={() => batchViewIsCurrent() && refreshInsights(selectedSubjectIDs)} title={insights.selectedRefreshControl?.description || "刷新所选账号的用量与状态；仅查询勾选账号，不触发授权或上传"}>{insights.selectedRefreshControl?.busy ? <LoaderCircle size={15} className="spin" aria-hidden="true" /> : <RefreshCw size={15} aria-hidden="true" />}{insights.selectedRefreshControl?.label || "刷新所选用量"}</button>
              <span id="selected-insights-refresh-description" className="sr-only" hidden={!selectedSubjectIDs.length}>{insights.selectedRefreshControl?.description}</span>
              <ActionMenu label="更多" ariaLabel="打开其他批量操作菜单">
              <p className="action-menu-note">已选 {totalSelected} 条 · 可批量下载 {downloadableSelectedCount} 条账号{selectedCredentialCount > 0 && ` · ${selectedCredentialCount} 条纯凭证可在各行更多中下载`}</p>
              {features.accountQuality === true && <>
                <button type="button" className="secondary-button" disabled={!token || !connected || !quality.canSubmit(null) || accountTotal === 0 || directoryBusy} onClick={() => checkQuality()} title="检测全部账号，不受筛选或分页限制；发送合成提示并消耗模型额度">全部账号探针</button>
                <button type="button" className="secondary-button" disabled={!token || !connected || !quality.canSubmit(selectedSubjectIDs) || directoryBusy} onClick={() => batchViewIsCurrent() && checkQuality(selectedSubjectIDs)}>所选账号探针</button>
                <button type="button" className="secondary-button" onClick={() => { if (navigatePage("settings") !== false) selectSettingsSection("quality"); }}>探针设置</button>
                <p className="action-menu-note" role="status">{quality.actionBusy ? "正在提交检测操作…" : quality.verificationRequired ? "正在核对受理结果…" : quality.status?.active || quality.status?.queued ? `${quality.status.active} 个检测中 · ${quality.status.queued} 个排队` : quality.settingsLoaded ? needsProbeModel ? "批量检测请先在探针设置中选择默认模型，单条检测可在详情中选择。" : "推理探针 · 非标准 IQ · 消耗模型额度" : quality.settingsError ? "检测配置待核实" : "正在读取检测配置…"}</p>
                {(quality.error || quality.settingsVerificationRequired) && <><p className="action-menu-note">{quality.error || quality.settingsError}</p><button type="button" className="secondary-button" disabled={Boolean(quality.actionBusy)} onClick={() => quality.settingsVerificationRequired ? void quality.reloadSettings() : void quality.reload()}>核对状态</button></>}
              </>}
              {directoryAvailable && <>
                <p className="action-menu-note">库存操作仅处理所选 {selectedCredentialCount} 条纯凭证，账号保持勾选。</p>
                <button type="button" className="secondary-button" disabled={!selectedCredentialCount || inventory.batchDisabled || !inventory.canEnable || !!inventory.unverified || directoryBusy} onClick={() => inventory.activate(true)}><ListPlus size={16}/>加入自动补充库存</button>
                <button type="button" className="secondary-button" disabled={!selectedCredentialCount || inventory.batchDisabled || !inventory.canPause || !!inventory.unverified || directoryBusy} onClick={() => inventory.activate(false)}><Ban size={16}/>暂停所选凭证</button>
              </>}
              {features.cancelAll && (
                <button
                  type="button"
                  className="stop-all-button"
                  onClick={cancelAllRunningJobs}
                  disabled={!commands.stopScope?.count || Boolean(batchAction)}
                  title={commands.stopScope === null ? "停止范围待核实，请重新读取账号列表" : undefined}
                >
                  {batchAction === "cancel-all" ? <LoaderCircle className="spin" size={16} /> : <Ban size={16} />}
                  停止全部
                </button>
              )}
              <button type="button" className="download-button" onClick={event => requestAccountAction(() => requestDownload(), "批量下载", event)} aria-haspopup="dialog" disabled={!canDownloadSelected || Boolean(batchAction)}>
                {batchAction === "download" ? <LoaderCircle className="spin" size={16} /> : <Download size={16} />}
                批量下载
              </button>
              {features.sourceExport && (
                <button type="button" className="secondary-button bulk-button" onClick={event => requestAccountAction(exportSelectedSource, "导出原始信息", event)} disabled={!selectedJobIds.size || Boolean(batchAction)}>
                  {batchAction === "source" ? <LoaderCircle className="spin" size={16} /> : <FileText size={16} />}
                  导出原始信息
                </button>
              )}
              <button type="button" className="regenerate-button bulk-button" onClick={event => requestAccountAction(reauthorizeSelected, "重新授权", event)} disabled={!canReauthorizeSelected || Boolean(batchAction)}>
                {batchAction === "reauthorize" ? <LoaderCircle className="spin" size={16} /> : <RefreshCw size={16} />}
                {hasImportedSelected ? "批量开始授权" : "批量重新授权"}
              </button>
              {features.totpSetup && (
                <button type="button" className="secondary-button bulk-button" onClick={event => requestAccountAction(() => setupTotpSelected(false), "设置 2FA", event)} disabled={!canSetupTotpSelected || Boolean(batchAction)} title="仅为尚未启用 2FA 的账号设置密钥">
                  {batchAction === "setup-2fa" ? <LoaderCircle className="spin" size={16} /> : <ShieldCheck size={16} />}
                  批量设置 2FA
                </button>
              )}
              {features.totpReset && selectedJobIds.size > 0 && (
                <p className="action-menu-note">2FA：{totpSetupSelectedCount} 个可设置，{totpResetSelectedCount} 个可重置；其余账号将跳过。</p>
              )}
              {features.passwordAdd && (
                <button type="button" className="secondary-button bulk-button" onClick={event => requestAccountAction(addPasswordSelected, "添加密码", event)} disabled={!canAddPasswordSelected || Boolean(batchAction)}>
                  {batchAction === "add-password" ? <LoaderCircle className="spin" size={16} /> : <KeyRound size={16} />}
                  批量添加密码
                </button>
              )}
              </ActionMenu>
            </div>
        )}
          </div>
          </div>
        </div>

        {accounts.replacedSelections > 0 && <p className="global-notice warning" role="status">有 {accounts.replacedSelections} 条账号的身份已变化，已取消勾选。请核对账号后重新选择。</p>}
        {directoryAvailable && inventory.feedback}
        {directoryRows.length > 0 && <p className="table-scroll-hint" data-quality={features.accountQuality === true}>左右滑动查看完整账号信息</p>}
        <div className="table-frame accounts-table-frame" aria-busy={!refreshAccounts.verified} role="region" aria-label="账号与凭证列表，可左右滚动查看全部操作" tabIndex={0}>
          <table className="accounts-table" data-quality={features.accountQuality === true} aria-label="账号与凭证">
            <thead>
              <tr>
                <th className="select-heading">
                  <input
                    type="checkbox"
                    checked={pageAllSelected}
                    onChange={toggleDirectoryPage}
                    disabled={pageSelectionDisabled}
                    aria-label="选择当前页全部记录"
                  />
                </th>
                <th className="account-heading">账号</th>
                <th className="usage-heading" title="各额度窗口独立显示已使用比例；额度重置时间与套餐到期时间相互独立">已用比例</th>
                {features.accountQuality === true && <th className="quality-heading" title="糖果题推理检测，不是标准 IQ">推理探针</th>}
                <th className="expiration-heading">到期时间</th>
                <th className="current-operation-heading">当前操作</th>
                <th className="activity-time-heading">操作时间</th>
                <th className="operation-type-heading">操作类型</th>
                <th className="actions-heading">操作</th>
              </tr>
            </thead>
            <tbody>
              {!directoryRows.length && <EmptyState type={directoryAvailable ? directoryFilter.type : "accounts"} filtered={emailFilter.length > 0 || Boolean(directoryFilter.q || directoryFilter.source || directoryFilter.state || directoryFilter.batchId)} columnCount={features.accountQuality === true ? 9 : 8} />}
              {directoryRows.map(row => {
                if (row.type === "credential") {
                  const item = row.credential, subject = subjectIndex.get(row.id);
                  return <CredentialRow key={row.id} item={item} selected={inventory.selected.has(item.id)} onToggleSelected={() => toggleCredential(item)}
                    selectionSupported={directoryAvailable && (inventory.selected.has(item.id) || inventory.slots > 0)} busy={directoryBusy} fresh={inventory.fresh}
                    qualityAvailable={features.accountQuality === true} forceReloginAvailable={Boolean(features.forceRelogin)} totpResetAvailable={Boolean(features.totpReset)} totpSetupAvailable={Boolean(features.totpSetup)} passwordAddAvailable={Boolean(features.passwordAdd)} uploadAvailable={anyUploadAvailable} timeZone={credentialList.timeZone} pendingReason={inventory.pendingReason(item.id)}
                    onUpload={event => inventory.openUpload(event,[inventorySelectionItem(item)])} onRemove={event => inventory.openRemoval(event,[inventorySelectionItem(item)])}
                    onDetails={event => inventory.openItem(event,item.id)}
                    subject={subject} insightSnapshot={insightSnapshotForJob(subject, insights.snapshots[subject.id])}
                    onViewInsights={() => viewDetails(subject, setInsightJob)} onRefreshInsights={() => refreshInsights([subject.id])}
                    insightEnabled={querySettingsReady}
                    insightBusy={insights.actionBusy || insights.refreshPending}
                    qualitySnapshot={quality.snapshots[subject.id]} qualityStateUncertain={Boolean(quality.verificationRequired || quality.uncertain || quality.error)}
                    {...rowProbeActions(subject)}
                    subscriptionAvailable={features.accountSubscription === true} subscriptionRefreshState={subscriptions.states[subject.id]}
                    onRefreshSubscription={() => { if (observationsCurrent([subject.id])) void subscriptions.refresh(subject); }}/>;
                }
                const job = displayedJobs.get(row.account.id);
                const logsExpanded = sameLogRecord(expandedLogRecord, job);
                return <React.Fragment key={JSON.stringify([row.id, job.createdAt, job.email])}>
                  <JobRow
                    job={job}
                    token={token}
                    stateVerified={refreshAccounts.verified}
                    isStateVerified={() => accountRowCurrent(job)}
                    expanded={logsExpanded}
                    onToggleLogs={() => toggleJobLogs(job)}
                    onError={accountFeedback.setError}
                    selected={selectedJobIds.has(job.id)}
                    onToggleSelected={() => { if (accountRowCurrent(job)) toggleJobSelection(job.id); }}
                    selectionSupported={Boolean(features.bulkActions)}
                    smsProviderAvailable={sms.definitions.length > 0}
                    smsProvider={sms.provider}
                    onUpload={() => { if (accountRowCurrent(job)) requestManualUpload([job.id]); }}
                    onDownload={() => { if (accountRowCurrent(job)) requestDownload(job.id); }}
                    sub2apiUploadAvailable={anyUploadAvailable}
                    uploadTarget={manualUploadTarget}
                    chooseUploadTarget={chooseManualUploadTarget}
                    totpSetupAvailable={Boolean(features.totpSetup)}
                    totpResetAvailable={Boolean(features.totpReset)}
                    onSetupTotp={(resetTotp, completeOnly) => { if (accountRowCurrent(job)) setupTotpAccount(job, resetTotp, completeOnly); }}
                    passwordAddAvailable={Boolean(features.passwordAdd)}
                    forceReloginAvailable={Boolean(features.forceRelogin)}
                    onRelogin={() => { if (accountRowCurrent(job)) forceReloginAccount(job); }}
                    onAuthorize={kind => { if (accountRowCurrent(job)) authorizeAccount(job, kind); }}
                    onDelete={() => { if (accountRowCurrent(job)) return deleteAccounts([job.id], job.email); }}
                    onViewAccount={() => viewDetails(job, setAccountInfoJob)}
                    deleteSupported={features.accountTrash === true}
                    accountInfoAvailable={Boolean(features.accountInfo)}
                    accountActionsBusy={!refreshAccounts.verified || inventoryGuard.busy || Boolean(batchAction) || Boolean(trash.actionBusy) || trash.verificationRequired}
                    accountProxyOptions={proxy.commandOptions}
                    insightSnapshot={insightSnapshotForJob(job, insights.snapshots[job.id])}
                    onViewInsights={() => viewDetails(job, setInsightJob)}
                    onRefreshInsights={() => refreshInsights([job.id])}
                    insightEnabled={querySettingsReady}
                    insightBusy={insights.actionBusy || insights.refreshPending}
                    subscriptionAvailable={features.accountSubscription === true}
                    subscriptionRefreshState={subscriptions.states[job.id]}
                    onRefreshSubscription={() => { if (accountRowCurrent(job)) void subscriptions.refresh(job); }}
                    qualityAvailable={features.accountQuality === true}
                    qualitySnapshot={quality.snapshots[job.id]}
                    qualityStateUncertain={Boolean(quality.verificationRequired || quality.uncertain || quality.error || quality.status?.active > 0)}
                    {...rowProbeActions(job)}
                  />
                  {logsExpanded && (
                    <tr className="log-row">
                      <td colSpan={features.accountQuality === true ? 9 : 8}><JobLogs token={token} jobId={job.id} job={job} active={accountsActive && refreshAccounts.verified} /></td>
                    </tr>
                  )}
                </React.Fragment>;
              })}
            </tbody>
          </table>
        </div>
        {(features.pagination || directoryAvailable) && pagination.totalPages > 1 && (
          <nav className="pagination" aria-label="列表分页">
            <button type="button" className="icon-button" onClick={() => setPage((current) => Math.max(1, current - 1))} disabled={page <= 1 || directoryBusy || !refreshAccounts.verified} title="上一页">
              <ChevronLeft size={17} />
            </button>
            <span>第 <strong>{pagination.page}</strong> / {pagination.totalPages} 页</span>
            <button type="button" className="icon-button" onClick={() => setPage((current) => Math.min(pagination.totalPages, current + 1))} disabled={page >= pagination.totalPages || directoryBusy || !refreshAccounts.verified} title="下一页">
              <ChevronRight size={17} />
            </button>
          </nav>
        )}
        </div>
      </section>
      {accountsActive && directoryAvailable && inventory.dialogs}
      {accountsActive && batchScopeAction && <DialogFrame onClose={closeBatchScope}>
        <section className="batch-dialog" role="dialog" aria-modal="true" aria-labelledby="batch-scope-title">
          <div className="dialog-header"><h2 id="batch-scope-title">{batchScopeAction.label}范围</h2><button type="button" className="icon-button" onClick={closeBatchScope} title="关闭"><X size={18}/></button></div>
          <p className="dialog-hint">已选 {batchScopeAction.accountIds.length} 条账号和 {batchScopeAction.credentialItems.length} 条纯凭证。</p>
          <p className="dialog-hint">{batchScopeAction.kind === "account" ? `本次仅处理 ${batchScopeAction.accountIds.length} 条账号；${batchScopeAction.credentialItems.length} 条纯凭证不参与并保持勾选。` : batchScopeAction.kind === "delete" ? "账号移入回收站；纯凭证删除本地授权材料。一次只处理选择的一组，另一组保持勾选，完成后可继续处理。" : "一次只上传选择的一组，并分别核对原流程的回执；另一组保持勾选，完成后可继续上传。"}</p>
          {!accountScopeCurrent && <p className="dialog-error" role="alert">{scopeIsCurrent(batchScopeAction) ? "所选账号已变化，请重新选择账号。" : "所选记录或状态已变化，请关闭并重新选择操作范围。"}</p>}
          <div className="dialog-footer">
            <button type="button" className="cancel-button" onClick={closeBatchScope}>取消</button>
            <button type="button" className="primary-button" disabled={!accountScopeCurrent || !batchScopeAction.accountIds.length || batchScopeAction.kind === "upload" && !canUploadSelected || batchScopeAction.kind === "delete" && !features.accountTrash} onClick={() => chooseBatchScope(batchScopeAction, "accounts")}>{batchScopeAction.kind === "delete" ? "移入回收站" : batchScopeAction.kind === "upload" ? "上传账号" : "继续处理账号"}（{batchScopeAction.accountIds.length} 条）</button>
            {batchScopeAction.kind !== "account" && <button type="button" className="secondary-button" disabled={!scopeIsCurrent(batchScopeAction) || !batchScopeAction.credentialItems.length || !!inventory.selectionPending || batchScopeAction.kind === "upload" && (inventory.uploadIneligible || inventory.uploadLimitReached) || batchScopeAction.kind === "delete" && !inventory.canRemove} onClick={() => chooseBatchScope(batchScopeAction, "credentials")}>{batchScopeAction.kind === "delete" ? "删除本地凭证" : "上传纯凭证"}（{batchScopeAction.credentialItems.length} 条）</button>}
          </div>
        </section>
      </DialogFrame>}
      {activePage === "trash" && <AccountTrashPage token={token} trash={trash} available={features.accountTrash === true} />}
      {pendingNavigation && (
        <DialogFrame onClose={() => decideNavigation(false)}>
          <section className="batch-dialog" role="dialog" aria-modal="true" aria-labelledby="unsaved-title">
            <div className="dialog-header"><h2 id="unsaved-title">放弃未保存的更改？</h2></div>
            <p className="dialog-hint">当前配置尚未保存。离开后，这些更改会丢失。</p>
            <div className="dialog-footer">
              <button type="button" className="cancel-button" onClick={() => decideNavigation(false)}>继续编辑</button>
              <button type="button" className="primary-button" onClick={() => decideNavigation(true)}>放弃更改并离开</button>
            </div>
          </section>
        </DialogFrame>
      )}
      {totpAction && <TotpActionDialog visible={accountsActive} uploadTarget={uploadTarget} onUploadTargetChange={selectUploadTarget} uploadTargets={uploadTargets} uploadTargetSaved={uploadTargetSaved} action={totpAction} logoutAvailable={Boolean(features.logoutAllDevicesAfterTotp)} reloginAvailable={Boolean(features.forceRelogin)} uploadAvailable={uploadAvailable} uploadConfigured={uploadConfigured} onConfigureUpload={(target = uploadTarget) => { setTotpAction(null); if (navigatePage("settings") !== false) selectSettingsSection(target); }} onSubmit={submitTotpAction} onClose={() => setTotpAction(null)} />}
      {accountsActive && downloadAction && <DownloadFormatDialog
        summary={downloadAction.ids.length === 1 && downloadJobs[0]?.email || `已选 ${downloadAction.ids.length} 个账号 · 可下载 ${downloadJobs.length} 个`}
        count={downloadJobs.length} problem={commands.downloadProblem}
        onSubmit={submitDownload} onClose={closeDownload} />}
      {accountsActive && manualUploadAction && <ManualUploadDialog action={manualUploadAction} targets={uploadTargets} problem={manualUploadProblem(manualUploadAction.ids, manualUploadAction.target)} onTargetChange={setManualUploadTarget} onSubmit={submitManualUpload} onClose={() => setManualUploadAction(null)} onConfigure={target => { setManualUploadAction(null); if (navigatePage("settings") !== false) selectSettingsSection(target); }} onReloadCPA={cpa.reload} cpaLoading={cpa.loading || cpa.saving} />}
      {reloginAction && <ReloginActionDialog visible={accountsActive} uploadTarget={uploadTarget} onUploadTargetChange={selectUploadTarget} uploadTargets={uploadTargets} uploadTargetSaved={uploadTargetSaved} action={reloginAction} uploadAvailable={Boolean(features.reloginAutoUpload && uploadAvailable)} uploadConfigured={uploadConfigured} onConfigureUpload={(target = uploadTarget) => { setReloginAction(null); if (navigatePage("settings") !== false) selectSettingsSection(target); }} onSubmit={submitReloginAction} onClose={() => setReloginAction(null)} />}
      {accountsActive && accountInfoJob && <AccountInfoDialog key={JSON.stringify([token, accountInfoJob.id, accountInfoJob.createdAt, accountInfoJob.email, accountInfoJob.accountVersion])} job={accountInfoJob} token={token} recordChanged={infoRecordChanged} insightSnapshot={infoRecordChanged ? undefined : insights.snapshots[accountInfoJob.id]} onExpirationSaved={(updatedJob) => {
        refreshAccounts.invalidate?.();
        const adopt = current => current?.id === updatedJob.id && subscriptionResponseIsCurrent(updatedJob, accountInfoJob, current) ? { ...current, ...updatedJob } : current;
        setJobs(current => current.map(adopt));
        setJobSelectionIndex(current => current.map(adopt));
        setAccountInfoJob(adopt);
        refreshAccounts();
      }} onClose={() => setAccountInfoJob(null)} />}
      {accountsActive && currentInsightSubject && <AccountInsightsDialog key={subjectAuthorizationKey(currentInsightSubject)} subject={currentInsightSubject} token={token} initialSnapshot={insights.snapshots[insightJob.id]} qualitySnapshot={features.accountQuality === true ? quality.snapshots[insightJob.id] : undefined} insights={insights} subscriptionAvailable={features.accountSubscription === true} subscriptionRefreshState={subscriptions.states[insightJob.id]} onRefreshSubscription={() => subscriptions.refresh(currentInsightSubject)} onClose={() => setInsightJob(null)} />}
      {accountsActive && currentQualitySubject && features.accountQuality === true && <AccountQualityDialog key={subjectAuthorizationKey(currentQualitySubject)} subject={currentQualitySubject} quality={quality} onClose={() => setQualityJob(null)} onCheck={options => checkQuality([qualityJob.id], options)} />}
      {activePage === "settings" && <ConfigurationPage
        section={settingsSection} onSectionChange={selectSettingsSection} dirty={settingsDirty} saving={settingsSaving}
        cpaAvailable={features.cpaUpload === true} cpa={cpa} qualityAvailable={features.accountQuality === true} quality={quality}
        trashAvailable={features.accountTrash === true} trash={trash} insights={insights} maintenance={maintenance}
        sms={sms.provider} mail={mail.settings} sub2api={sub2api.settings}
        connections={{sms:sms.protection, mail:mail.protection, sub2api:sub2api.protection, network:proxy.protection}}
        sub2apiApplyPending={sub2api.applyPending} sub2apiVerificationRequired={sub2api.verificationRequired}
        proxy={accountProxyUrl} proxyDraft={proxyDraft} onProxyDraftChange={setProxyDraft} onProxySave={saveAccountProxy}
        theme={theme} onThemeChange={setTheme} onClear={clearBrowserSettings}
        clearDisabled={clearDisabled} clearError={browserSettingsError}>
        {settingsSection === "overview" && <MaintenanceSettings maintenance={maintenance} />}
        {settingsSection === "cpa" && features.cpaUpload === true && <CPASettings cpa={cpa} />}
        {settingsSection === "insights" && <AccountInsightsSettings insights={insights} />}
        {settingsSection === "quality" && features.accountQuality === true && <AccountQualitySettings quality={quality} subjects={refreshAccounts.verified ? observationSubjects : []} />}
        {settingsSection === "trash" && features.accountTrash === true && <AccountTrashSettings trash={trash} />}
        {sms.isOpen && <SmsSettingsDialog inline {...sms.editor} setSmsSettingsOpen={closeSmsSettings} />}
        {mail.isOpen && <MailSettingsDialog inline {...mail.editor} setMailRequestSettingsOpen={closeMailSettings} />}
        {sub2api.isOpen && <Sub2ApiSettingsDialog inline {...sub2api.editor} features={features} setSub2apiSettingsOpen={closeSub2ApiSettings} onOpenQuality={() => selectSettingsSection("quality")} />}
      </ConfigurationPage>}
      {activePage === "monitor" && <MonitorPage target={monitorTarget}
        onTargetChange={selectMonitorTarget} onTabChange={setMonitorView}
        inventorySettings={<MonitorInventorySettings key={token} token={token} target={monitorTarget} policy={poolMonitor} recovery={monitorRecovery.current}
          onConfigure={configureTargetService}
          onViewStock={openCredentialInventory}
          onViewRun={(operationId, target = monitorTarget) => openInventoryMonitor({operationId, target, records:true})}/>}
        inventoryHistory={<MonitorInventoryHistory token={token} target={monitorTarget} selectedRun={monitorRun} onReviewWaiting={reviewMonitorWait} allowLegacyWait={allowLegacyWait}/>}
        recordRequest={monitorRun}
        policy={poolMonitor} status={poolMonitor.status}
        onCheck={poolMonitor.check} onRefresh={poolMonitor.refresh} checking={poolMonitor.checking}
        loading={poolMonitor.loading || monitorAvailable && !poolMonitor.loaded && !poolMonitor.error}
        available={monitorAvailable}
        queryOverview={<AccountInsightsMonitor embedded insights={insights} onConfigure={() => { if (navigatePage("settings") !== false) selectSettingsSection("insights"); }} />} />}
      {accountsActive && batchOpen && (
        <DialogFrame onClose={closeBatchImport} busy={batchBusy || inventoryGuard.busy}>
          <section className="batch-dialog unified-import-dialog" role="dialog" aria-modal="true" aria-labelledby="batch-title">
            <div className="dialog-header">
              <div>
                <h2 id="batch-title">批量导入</h2>
                <span>{credentialImportActive ? "导入凭证 JSON 文件，账号与凭证保留在同一列表" : `${countBatchLines(batchText)} 条，仅导入列表；稍后自行选择要执行的功能`}</span>
              </div>
              <button type="button" className="icon-button" onClick={closeBatchImport} disabled={batchBusy || inventoryGuard.busy} title="关闭">
                <X size={18} />
              </button>
            </div>
            <label className="settings-field">
              <span>导入格式</span>
              <select aria-label="导入格式" value={batchFormat} onChange={event => setBatchFormat(event.target.value)} disabled={batchBusy || inventoryGuard.busy}>
                <option value="auto">自动识别</option>
                <option value="account">账号密码格式</option>
                <option value="mail-post">指定 POST 收码请求体</option>
                {directoryAvailable && <option value="credential-json">凭证 JSON 文件</option>}
              </select>
            </label>
            <form onSubmit={createBatch} hidden={credentialImportActive} aria-label="账号资料导入">
            <label className="batch-label" htmlFor="batch-input">
              {batchFormat === "mail-post" ? "每行填写邮箱和请求体，可附带密码" : "每行一个账号，可填写邮箱、密码、2FA 和到期时间"}
            </label>
            <p className="batch-expiration-help" id="batch-expiration-help">
              <span><code>16.30</code> 或 <code>16:30</code> 表示导入当天 16:30；<code>7-18 08:00</code> 或 <code>7-18 8:00</code> 表示导入当年 7 月 18 日 08:00。已过则显示已到期，不顺延到明天或明年。也支持 <code>2026-12-31 16:30</code> 等完整日期时间。</span>
              <span>按当前浏览器时区{browserTimeZone() ? ` ${browserTimeZone()}` : "（暂未识别）"}解析。手动时间优先；未填时使用真实套餐到期时间，未知则如实显示。</span>
              <span>仍兼容原有邮箱收码 API / 编码请求体格式，可在末尾的 2FA 后追加到期时间；重复导入未填到期时间时保留原手动值，清除请在账号信息中操作。</span>
            </p>
            <textarea
              id="batch-input"
              value={batchText}
              onChange={(event) => setBatchText(event.target.value)}
              placeholder={batchFormat === "mail-post"
                ? "a@example.com----eyJtYWlsYm94X2lkIjoiaWQtYSJ9\nb@example.com----账号密码----mailbox_id%3Did-b"
                : "name@example.com----账号密码----BASE32二步验证密钥----16.30\nname2@example.com----账号密码----BASE32二步验证密钥----2026-12-31 16:30\nname3@example.com----https://mail.example/messages/name3----账号密码----BASE32二步验证密钥----2026-12-31T16:30"}
              aria-describedby="batch-expiration-help"
              spellCheck="false"
              autoFocus
            />
            {batchError && <div className="dialog-error" role="alert"><CircleAlert size={15} />{batchError}</div>}
            <div className="dialog-footer">
              <button type="button" className="cancel-button" onClick={closeBatchImport} disabled={batchBusy || inventoryGuard.busy}>取消</button>
              <button type="submit" className="primary-button" disabled={!batchText.trim() || batchBusy || countBatchLines(batchText) > 500}>
                {batchBusy ? <LoaderCircle className="spin" size={17} /> : <ListPlus size={17} />}
                导入 {countBatchLines(batchText)} 个账号
              </button>
            </div>
            </form>
            {directoryAvailable && (credentialImportActive || credentialPaneScope === commands.batchScope) && <React.Fragment key={importPaneKey}>{inventory.renderImport({embedded:true, active:credentialImportActive,
              onClose:() => closeCredentialImport(commands.batchScope), initialFiles:credentialImportFiles,
              canAct:() => accountsActive && commands.canImportCredentials(commands.batchScope)})}</React.Fragment>}
          </section>
        </DialogFrame>
      )}
      {accountsActive && filterOpen && (
        <DialogFrame onClose={() => setFilterOpen(false)}>
          <form className="batch-dialog filter-dialog" onSubmit={applyEmailFilter} role="dialog" aria-modal="true" aria-labelledby="filter-title">
            <div className="dialog-header">
              <div>
                <h2 id="filter-title">筛选账号</h2>
                <span>{countBatchLines(filterText)} 个邮箱</span>
              </div>
              <button type="button" className="icon-button" onClick={() => setFilterOpen(false)} title="关闭">
                <X size={18} />
              </button>
            </div>
            <label className="batch-label" htmlFor="filter-input">每行输入一个完整邮箱地址</label>
            <textarea
              id="filter-input"
              value={filterText}
              onChange={(event) => setFilterText(event.target.value)}
              placeholder={"name1@icloud.com\nname2@icloud.com"}
              spellCheck="false"
              autoFocus
            />
            {directoryAvailable && <details className="filter-extra-options">
              <summary>类型与库存筛选</summary>
              <div className="provider-config-grid">
                <label className="settings-field"><span>记录类型</span><select aria-label="记录类型" value={directoryDraft.type} disabled={directoryBusy} onChange={event => changeDirectoryDraft({type:event.target.value})}>
                  <option value="all">全部</option><option value="accounts">账号</option><option value="credentials">纯凭证</option></select></label>
                <label className="settings-field wide-settings-field"><span>搜索</span><input aria-label="搜索账号与凭证" value={directoryDraft.q} disabled={directoryBusy} onChange={event => changeDirectoryDraft({q:event.target.value})} placeholder="邮箱、用户或记录编号" maxLength={256}/></label>
                {directoryDraft.type === "credentials" && <>
                  <label className="settings-field"><span>来源</span><select aria-label="凭证来源" value={directoryDraft.source} disabled={directoryBusy} onChange={event => changeDirectoryDraft({source:event.target.value})}><option value="">全部来源</option><option value="cpa">CPA</option><option value="sub2api">Sub2API</option></select></label>
                  <label className="settings-field"><span>库存状态</span><select aria-label="凭证库存状态" value={directoryDraft.state} disabled={directoryBusy} onChange={event => changeDirectoryDraft({state:event.target.value})}><option value="">全部状态</option>{Object.entries(inventoryStates).map(([id,label]) => <option key={id} value={id}>{label}{directory?.credentialCounts ? ` (${directory.credentialCounts[id] || 0})` : ""}</option>)}</select></label>
                  <label className="settings-field wide-settings-field"><span>导入批次</span><input aria-label="凭证导入批次" value={directoryDraft.batchId} disabled={directoryBusy} onChange={event => changeDirectoryDraft({batchId:event.target.value})} maxLength={96}/></label>
                </>}
              </div>
              {directoryDraft.type === "credentials" && <p className="dialog-hint" aria-label="凭证库存统计" role="status">
                全部纯凭证库存：{inventoryGroups.filter(([label]) => ["待启用","可领取","已使用","待核实"].includes(label)).map(([label, states], index) =>
                  <span key={label}>{index > 0 && " · "}{label} {directory?.credentialCounts ? states.reduce((sum,state) => sum + (directory.credentialCounts[state] || 0), 0) : "—"}</span>)}
              </p>}
              <button type="button" className="selection-text-button" onClick={refreshAccounts} disabled={!token || directoryBusy} title="重新核实当前列表，不应用弹窗中的更改">读取状态</button>
            </details>}
            {filterError && <div className="dialog-error" role="alert"><CircleAlert size={15} />{filterError}</div>}
            <div className="dialog-footer">
              <button type="button" className="cancel-button" onClick={() => setFilterOpen(false)}>取消</button>
              <button type="submit" className="primary-button" disabled={directoryBusy || !filterText.trim() && (!directoryAvailable || !hasDirectoryFilter && !hasDirectoryDraft && !emailFilter.length) || countBatchLines(filterText) > 500}>
                <Filter size={17} />应用筛选
              </button>
            </div>
          </form>
        </DialogFrame>
      )}
    </AppShell>
  );
}
