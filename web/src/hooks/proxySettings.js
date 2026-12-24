import { useEffect, useRef, useState } from "react";
import { ACCOUNT_PROXY_STORAGE_KEY, readLocalTextSetting, writeLocalTextSetting } from "../lib/console.js";
import { useProtectedIntegrationSettings } from "./protectedIntegrationSettings.js";

export function useProxySettings({ token, protectedStorage = false }) {
  const protection = useProtectedIntegrationSettings({ token, enabled: protectedStorage, scope: "proxy", legacyKeys: [ACCOUNT_PROXY_STORAGE_KEY] });
  const identity = useRef(null);
  if (!identity.current || identity.current.token !== token || identity.current.protectedStorage !== protectedStorage) identity.current = { token, protectedStorage, active: true };
  const session = identity.current, current = () => session.active && identity.current === session;
  const [value, setValue] = useState(() => readLocalTextSetting(ACCOUNT_PROXY_STORAGE_KEY));
  const [draft, updateDraft] = useState(value);
  const draftRef = useRef(draft);
  function replaceDraft(next) { draftRef.current = next; updateDraft(next); }
  function setDraft(next) {
    if (!current() || next === draftRef.current) return;
    protection.markEdited();
    replaceDraft(next);
  }
  useEffect(() => { session.active = true; return () => { session.active = false; }; }, [session]);
  useEffect(() => {
    if (!protection.adopted?.config) return;
    const next = typeof protection.adopted.config.url === "string" ? protection.adopted.config.url : "";
    if (protection.canReplaceDraft(draftRef.current === value)) replaceDraft(next);
    setValue(next);
  }, [protection.adopted]);
  function apply(next, submitted) {
    if (!current()) return false;
    setValue(next);
    if (draftRef.current === submitted) replaceDraft(next);
    return true;
  }
  function save(next) {
    if (!current()) return false;
    const submitted = draftRef.current;
    if (!protection.enabled) return writeLocalTextSetting(ACCOUNT_PROXY_STORAGE_KEY, next) && apply(next, submitted);
    if (!protection.canSave) return Promise.resolve(false);
    return protection.save({ ...(protection.snapshot?.config || {}), url: next }).then(result => Boolean(result) && apply(next, submitted));
  }
  function clear() { if (current()) { setValue(""); replaceDraft(""); } }
  const commandOptions = protectedStorage
    ? { useSavedProxy: true, ...(!protection.snapshot?.config && protection.migrationRequired ? { proxyUrl: readLocalTextSetting(ACCOUNT_PROXY_STORAGE_KEY).trim() } : {}) }
    : { proxyUrl: value.trim() };
  return { value, draft, setDraft, save, clear, commandOptions, protection, saving: protection.saving, isSaving: protection.isWriting };
}
