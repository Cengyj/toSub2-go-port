import { useEffect, useRef, useState } from "react";
import { MAIL_REQUEST_SETTINGS_KEY, apiFetch, normalizeMailRequestSettings, readMailRequestSettings, buildMailRequestConfig, writeLocalJson } from "../lib/console.js";
import { useProtectedIntegrationSettings } from "./protectedIntegrationSettings.js";

export function useMailSettings({ token, onError, protectedStorage = false }) {
  const protection = useProtectedIntegrationSettings({ token, enabled: protectedStorage, scope: "mail", legacyKeys: [MAIL_REQUEST_SETTINGS_KEY] });
  const identity = useRef(null);
  if (!identity.current || identity.current.token !== token || identity.current.protectedStorage !== protectedStorage) identity.current = { token, protectedStorage, active: true, writing: false };
  const session = identity.current, current = () => identity.current === session && session.active;
  const [mailRequestSettings, setMailRequestSettings] = useState(readMailRequestSettings);
  const [mailRequestSettingsDraft, updateMailRequestSettingsDraft] = useState(mailRequestSettings);
  const mailRequestDraft = useRef(mailRequestSettingsDraft);
  function replaceMailDraft(value) {
    if (!current()) return;
    const next = typeof value === "function" ? value(mailRequestDraft.current) : value;
    mailRequestDraft.current = next;
    updateMailRequestSettingsDraft(next);
  }
  function setMailRequestSettingsDraft(value) {
    if (protection.markEdited()) replaceMailDraft(value);
  }
  const [mailRequestSettingsOpen, setMailRequestSettingsOpen] = useState(false);
  const [mailRequestSettingsError, setMailRequestSettingsError] = useState("");
  const [mailRequestSettingsSaving, setMailRequestSettingsSaving] = useState(false);
  useEffect(() => { session.active = true; setMailRequestSettingsSaving(false); return () => { session.active = false; }; }, [session]);
  useEffect(() => {
    if (!protection.adopted?.config) return;
    const next = normalizeMailRequestSettings(protection.adopted.config);
    if (protection.canReplaceDraft(JSON.stringify(mailRequestDraft.current) === JSON.stringify(mailRequestSettings))) replaceMailDraft(next);
    setMailRequestSettings(next); setMailRequestSettingsError("");
  }, [protection.adopted]);
  useEffect(() => {
    if (!token || protectedStorage) return;
    try {
      void apiFetch(token, "/api/mail-request-config", {
        method: "POST", body: JSON.stringify({ config: buildMailRequestConfig(mailRequestSettings) }),
      }).catch(requestError => { if (current()) onError(requestError.message); });
    } catch (requestError) { if (current()) onError(requestError.message); }
  }, [session, protectedStorage]);

  function openMailRequestSettings() {
    if (!current() || !protection.changeEditor()) return;
    replaceMailDraft({ ...mailRequestSettings });
    setMailRequestSettingsError("");
    setMailRequestSettingsOpen(true);
  }
  function closeMailRequestSettings() {
    if (mailRequestSettingsOpen && protection.changeEditor()) setMailRequestSettingsOpen(false);
  }

  async function saveMailRequestSettings(event) {
    event.preventDefault();
    if (!current() || session.writing || !protection.editIsCurrent() || protection.enabled && !protection.canSave) return;
    let config;
    try {
      config = buildMailRequestConfig(mailRequestSettingsDraft);
    } catch (requestError) {
      setMailRequestSettingsError(requestError.message);
      return;
    }
    session.writing = true;
    setMailRequestSettingsSaving(true);
    setMailRequestSettingsError("");
    try {
      const nextSettings = normalizeMailRequestSettings(mailRequestSettingsDraft);
      if (protection.enabled) {
        const stored = await protection.save(nextSettings);
        if (stored && current()) {
          setMailRequestSettings(nextSettings);
          if (protection.editIsCurrent()) replaceMailDraft(nextSettings);
        }
        return;
      }
      await apiFetch(token, "/api/mail-request-config", { method: "POST", body: JSON.stringify({ config }) });
      if (!current()) return;
      setMailRequestSettings(nextSettings);
      if (!writeLocalJson(MAIL_REQUEST_SETTINGS_KEY, nextSettings)) {
        setMailRequestSettingsError("邮件配置已在本地服务生效，但浏览器未能保存。刷新后可能恢复旧配置，请检查站点存储权限并重新保存。");
        return;
      }
      // A successful save confirms only its submitted draft. Keep edits made
      // while it was in flight visible and protected by the dirty-state guard.
      if (protection.editIsCurrent()) closeMailRequestSettings();
    } catch (requestError) {
      if (current()) setMailRequestSettingsError(requestError.message);
    } finally {
      session.writing = false;
      if (current()) setMailRequestSettingsSaving(false);
    }
  }

  function clear() {
    if (!protection.changeEditor()) return;
    const next = normalizeMailRequestSettings({});
    setMailRequestSettings(next); replaceMailDraft(next); setMailRequestSettingsOpen(false); setMailRequestSettingsError("");
  }
  return {
    settings: mailRequestSettings, isOpen: mailRequestSettingsOpen, open: openMailRequestSettings, close: closeMailRequestSettings, clear,
    dirty: JSON.stringify(mailRequestSettingsDraft) !== JSON.stringify(mailRequestSettings),
    saving: mailRequestSettingsSaving || protection.saving, isSaving: () => session.writing || protection.isWriting(), protection,
    legacyConfig: protectedStorage && protection.migrationRequired && !protection.snapshot?.config ? readMailRequestSettings() : undefined,
    editor: { mailRequestSettingsSaving, saveMailRequestSettings, mailRequestSettingsDraft, setMailRequestSettingsDraft, mailRequestSettingsError, token, protection },
  };
}
