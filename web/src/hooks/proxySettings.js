import { useEffect, useRef, useState } from "react";
import { useProtectedIntegrationSettings } from "./protectedIntegrationSettings.js";

export function useProxySettings({ token }) {
  const protection = useProtectedIntegrationSettings({ token, scope: "proxy" });
  const identity = useRef(null);
  if (!identity.current || identity.current.token !== token) identity.current = { token, active: true };
  const session = identity.current, current = () => session.active && identity.current === session;
  const [value, setValue] = useState("");
  const [draft, updateDraft] = useState(value);
  const draftRef = useRef(draft);
  function replaceDraft(next) { draftRef.current = next; updateDraft(next); }
  function setDraft(next) {
    if (!current() || next === draftRef.current || !protection.markEdited()) return;
    replaceDraft(next);
  }
  useEffect(() => { session.active = true; return () => { session.active = false; }; }, [session]);
  useEffect(() => {
    if (!protection.adopted?.config) return;
    const next = typeof protection.adopted.config.url === "string" ? protection.adopted.config.url : "";
    if (protection.canReplaceDraft(draftRef.current === value)) replaceDraft(next);
    setValue(next);
  }, [protection.adopted]);
  async function save(next) {
    if (!current() || !protection.canSave) return false;
    const saved = await protection.save({ ...(protection.snapshot?.config || {}), url: next });
    if (!saved || !current()) return false;
    setValue(next);
    if (protection.editIsCurrent()) replaceDraft(next);
    return true;
  }
  const commandOptions = { useSavedProxy: true };
  return { value, draft, setDraft, save, commandOptions, protection, saving: protection.saving, isSaving: protection.isWriting };
}
