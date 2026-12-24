import { useEffect, useMemo, useState } from "react";
import { normalizeAuthorizationMethod } from "../lib/authorizationMethod.js";
import { sameAccountRecord } from "../lib/accountSubject.js";
import { uploadBlockedJob } from "../lib/jobPresentation.js";

// Publish the new command index and its remaining selections together. An
// effect would allow a render in which a replacement inherits a checked ID.
function replaceSelectionIndex(current, index) {
  const checked = current.selectedJobIds;
  if (!checked.size) return { ...current, jobSelectionIndex: index };
  const before = new Map();
  for (const job of current.jobSelectionIndex) if (checked.has(job.id)) before.set(job.id, job);
  let replaced = 0;
  const retained = new Set();
  for (const job of index) {
    const previous = before.get(job.id);
    if (!previous) continue;
    if (sameAccountRecord(job, previous)) retained.add(job.id);
    else replaced++;
  }
  // Retain the user's order and reference when only metadata changed.
  const selectedJobIds = retained.size === checked.size ? checked : new Set([...checked].filter(id => retained.has(id)));
  return { ...current, jobSelectionIndex: index, selectedJobIds, replacedSelections: current.replacedSelections + replaced };
}

// The server supplies account capabilities. This hook only aggregates the
// current selection, including accounts outside the visible page.
export function useAccountCollection() {
  const [jobs, setJobs] = useState([]);
  const [expandedJobId, setExpandedJobId] = useState(null);
  const [selection, setSelection] = useState(() => ({
    selectedJobIds: new Set(), jobSelectionIndex: [], selectionRevision: 0, replacedSelections: 0,
  }));
  const { selectedJobIds, jobSelectionIndex, selectionRevision, replacedSelections } = selection;
  const { setSelectedJobIds, setJobSelectionIndex } = useMemo(() => ({
    setSelectedJobIds: update => setSelection(current => {
      const ids = typeof update === "function" ? update(current.selectedJobIds) : update;
      if (ids === current.selectedJobIds) return current;
      return { ...current, selectedJobIds: ids, selectionRevision: current.selectionRevision + 1, replacedSelections: 0 };
    }),
    setJobSelectionIndex: update => setSelection(current =>
      replaceSelectionIndex(current, typeof update === "function" ? update(current.jobSelectionIndex) : update)),
  }), [setSelection]);
  const [page, setPage] = useState(1);
  const [pagination, setPagination] = useState({ page: 1, pageSize: 20, total: 0, totalPages: 1 });
  const [stats, setStats] = useState({ active: 0, queued: 0, completed: 0 });
  const pageJobIds = useMemo(() => jobs.map((job) => job.id), [jobs]);
  const selectedJobs = useMemo(
    () => jobSelectionIndex.filter((job) => selectedJobIds.has(job.id)),
    [jobSelectionIndex, selectedJobIds],
  );
  const downloadableSelectedCount = selectedJobs.filter((job) => job.canDownload).length;
  const selectedAuthorizationMethod = selectedJobs.length && selectedJobs.every((job) => normalizeAuthorizationMethod(job.authorizationMethod) === normalizeAuthorizationMethod(selectedJobs[0].authorizationMethod)) ? normalizeAuthorizationMethod(selectedJobs[0].authorizationMethod) : "chatgpt";
  const allPageSelected = pageJobIds.length > 0 && pageJobIds.every((id) => selectedJobIds.has(id));
  const canDownloadSelected = selectedJobs.length > 0 && selectedJobs.length === selectedJobIds.size
    && downloadableSelectedCount > 0 && selectedJobs.every((job) => !job.totpExportBlocked);
  const canReauthorizeSelected = selectedJobs.length > 0 && selectedJobs.length === selectedJobIds.size
    && selectedJobs.every((job) => job.canRegenerate || job.canRetry);
  const hasImportedSelected = selectedJobs.some((job) => job.status === "imported");
  const forceReloginSelectedCount = selectedJobs.filter((job) => job.canForceRelogin).length;
  const canForceReloginSelected = selectedJobs.length > 0 && selectedJobs.length === selectedJobIds.size
    && forceReloginSelectedCount > 0;
  const uploadBlockedSelected = selectedJobs.some(uploadBlockedJob);
  const canUploadSelected = selectedJobs.length > 0 && selectedJobs.length === selectedJobIds.size
    && downloadableSelectedCount > 0 && !uploadBlockedSelected;
  const totpSetupSelectedCount = selectedJobs.filter((job) => job.canSetupTotp).length;
  const canSetupTotpSelected = selectedJobs.length > 0 && selectedJobs.length === selectedJobIds.size
    && totpSetupSelectedCount > 0;
  const totpResetSelectedCount = selectedJobs.filter((job) => job.canResetTotp).length;
  const canResetTotpSelected = selectedJobs.length > 0 && selectedJobs.length === selectedJobIds.size
    && totpResetSelectedCount > 0;
  const passwordAddSelectedCount = selectedJobs.filter((job) => job.canAddPassword).length;
  const canAddPasswordSelected = selectedJobs.length > 0 && selectedJobs.length === selectedJobIds.size
    && passwordAddSelectedCount > 0;
  useEffect(() => {
    setExpandedJobId(null);
  }, [page]);

  function toggleJobSelection(jobId) {
    setSelectedJobIds((current) => {
      const next = new Set(current);
      if (next.has(jobId)) next.delete(jobId);
      else next.add(jobId);
      return next;
    });
  }

  function toggleAllOnPage() {
    setSelectedJobIds((current) => {
      const next = new Set(current);
      pageJobIds.forEach((id) => {
        if (allPageSelected) next.delete(id);
        else next.add(id);
      });
      return next;
    });
  }

  return { jobs, setJobs, expandedJobId, setExpandedJobId, selectedJobIds, setSelectedJobIds, jobSelectionIndex, setJobSelectionIndex, selectionRevision, replacedSelections, page, setPage, pagination, setPagination, stats, setStats,
    pageJobIds, selectedJobs, downloadableSelectedCount, selectedAuthorizationMethod, allPageSelected, canDownloadSelected, canReauthorizeSelected, hasImportedSelected, forceReloginSelectedCount, canForceReloginSelected, uploadBlockedSelected, canUploadSelected, totpSetupSelectedCount, canSetupTotpSelected, totpResetSelectedCount, canResetTotpSelected, passwordAddSelectedCount, canAddPasswordSelected, toggleJobSelection, toggleAllOnPage };
}
