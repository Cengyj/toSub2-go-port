import React from "react";
import { CircleAlert, RefreshCw } from "lucide-react";

export function ProtectedSettingsNotice({ state, onApply, applyPending = false, applied = true }) {
  if (!state?.enabled) return null;
  const busy = state.loading || state.saving || applyPending;
  const needsApply = onApply && state.snapshot?.config && !applied && !busy && state.ready;
  const legacyDraft = state.loaded && state.migrationRequired && !state.snapshot?.config;
  if (!state.error && !state.notice && !state.uncertain && !state.conflict && !legacyDraft && !needsApply) return null;
  return <section className="protected-settings-notice" aria-label="配置状态">
    {legacyDraft && <p className="dialog-hint">已载入此浏览器的旧配置。点击保存后可在其他浏览器使用。</p>}
    {state.error && <p className="dialog-error" role="alert"><CircleAlert size={14} />{state.error}</p>}
    {state.notice && <p className="provider-ready" role="status">{state.notice}</p>}
    {needsApply && <p className="dialog-hint">当前服务尚未使用这份配置。</p>}
    {(state.error || state.conflict || state.uncertain || needsApply) && <div className="dialog-actions">
      {state.error && !state.uncertain && !state.conflict && <button type="button" className="secondary-button" disabled={busy} onClick={state.reload}><RefreshCw size={14} />重新读取</button>}
      {state.verificationRequired && <button type="button" className="secondary-button" disabled={busy} onClick={state.confirm}>核对保存结果</button>}
      {state.conflict && !state.verificationRequired && state.snapshot?.config && <button type="button" className="secondary-button" disabled={busy} onClick={state.adoptServer}>使用服务端版本</button>}
      {needsApply && <button type="button" className="secondary-button" onClick={onApply}>应用已保存配置</button>}
    </div>}
  </section>;
}
