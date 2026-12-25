import { useEffect, useRef, useState } from "react";
import { normalizeMailRequestSettings, validateMailRequestSettings } from "../lib/console.js";
import { useProtectedIntegrationSettings } from "./protectedIntegrationSettings.js";

export function useMailSettings({ token }) {
  const protection = useProtectedIntegrationSettings({ token, scope: "mail" });
  const identity = useRef(null);
  if (!identity.current || identity.current.token !== token) identity.current = { token, active: true, writing: false };
  const session = identity.current, current = () => identity.current === session && session.active;
  const [mailRequestSettings, setMailRequestSettings] = useState(normalizeMailRequestSettings);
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
    if (!current() || session.writing || !protection.editIsCurrent() || !protection.canSave) return;
    try {
      validateMailRequestSettings(mailRequestSettingsDraft);
    } catch (requestError) {
      setMailRequestSettingsError(requestError.message);
      return;
    }
    session.writing = true;
    setMailRequestSettingsSaving(true);
    setMailRequestSettingsError("");
    try {
      const nextSettings = normalizeMailRequestSettings(mailRequestSettingsDraft);
      const stored = await protection.save(nextSettings);
      if (stored && current()) {
        setMailRequestSettings(nextSettings);
        if (protection.editIsCurrent()) replaceMailDraft(nextSettings);
      }
    } catch (requestError) {
      if (current()) setMailRequestSettingsError(requestError.message);
    } finally {
      session.writing = false;
      if (current()) setMailRequestSettingsSaving(false);
    }
  }

  return {
    settings: mailRequestSettings, isOpen: mailRequestSettingsOpen, open: openMailRequestSettings, close: closeMailRequestSettings,
    dirty: JSON.stringify(mailRequestSettingsDraft) !== JSON.stringify(mailRequestSettings),
    saving: mailRequestSettingsSaving || protection.saving, isSaving: () => session.writing || protection.isWriting(), protection,
    editor: { mailRequestSettingsSaving, saveMailRequestSettings, mailRequestSettingsDraft, setMailRequestSettingsDraft, mailRequestSettingsError, token, protection },
  };
}
