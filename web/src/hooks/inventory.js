import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { browserTimeZone } from "../lib/accountExpiration.js";
import { createInventoryReader, validInventoryPage } from "../lib/inventory.js";
import { createPollingTask } from "../lib/polling.js";

// Only local GETs are scheduled. Each visit to a path gets a new scope, even
// when the user returns to it before the previous read finished.
export function useInventoryRead(token, path, accept) {
  const [snapshot, setSnapshot] = useState(null);
  const [serial, setSerial] = useState(0);
  const readScope = useMemo(() => ({token, path, accept}), [token, path, accept]);
  const currentScope = useRef(null);
  const generation = useRef(0);
  useLayoutEffect(() => {
    currentScope.current = readScope;
    return () => { currentScope.current = null; };
  }, [readScope]);
  useEffect(() => {
    const {token, path} = readScope;
    if (!token || !path) return;
    const version = generation.current;
    const matches = () => currentScope.current === readScope && generation.current === version;
    let running = false;
    let failed = false;
    const task = createPollingTask({
      // A final receipt can be visible while its target lock is still closing.
      // Refresh active local status promptly; never repeat the operation.
      intervalMs: () => running ? 1000 : 10000,
      request: createInventoryReader(token, path, readScope.accept),
      onStart: () => {
        // A timer can retry the same serial. Keep the last error and any
        // stale data visible, but don't let a second click restart this GET.
        if (!failed || !matches()) return;
        failed = false;
        setSnapshot(previous => previous?.scope === readScope && previous.error
          ? {...previous, retrying:true} : previous);
      },
      onData: data => {
        if (!matches()) return;
        running = data?.running === true;
        // A validated 304 returns the same object. Refresh relative date
        // labels across local midnight or a zone change, and always clear
        // a suspension or error even if the response bytes did not change.
        const now = new Date();
        // Equal offsets today do not imply equal offsets on a historical date.
        const timeZone = browserTimeZone() || undefined;
        const day = now.toDateString() + "/" + now.getTimezoneOffset();
        setSnapshot(previous => previous?.scope === readScope && previous.serial === serial &&
          previous.data === data && previous.day === day && previous.timeZone === timeZone && !previous.suspended && !previous.error
          ? previous : {scope:readScope, serial, data, day, timeZone, error:""});
      },
      onSuspend: () => {
        if (!matches()) return;
        // Keep the last reading visible, but require a new GET before use.
        setSnapshot(previous => previous?.scope === readScope && !previous.suspended
          ? {...previous, suspended:true} : previous);
      },
      onError: error => {
        if (!matches()) return;
        failed = true;
        setSnapshot(previous => ({scope:readScope, serial, data: previous?.scope === readScope ? previous.data : null, timeZone:previous?.timeZone, error: error.message, status:error.status}));
      },
    });
    return task.stop;
  }, [readScope, serial]);
  const same = snapshot?.scope === readScope;
  const current = same && snapshot.serial === serial;
  return {
    data: same ? snapshot.data : null,
    timeZone: same ? snapshot.timeZone : undefined,
    error: same ? snapshot.error : "",
    errorStatus: same ? snapshot.status : undefined,
    loading: Boolean(token && path && (!current || snapshot.retrying || snapshot.suspended)),
    fresh: Boolean(current && !snapshot.error && !snapshot.suspended),
    confirmWrite(data) {
      // Discard any GET admitted before this confirmed write. The next
      // polling task reads the authoritative value again.
      generation.current++;
      setSnapshot({scope:readScope, serial:serial+1, data, timeZone:browserTimeZone() || undefined, error:""});
      setSerial(value => value + 1);
    },
    reload() { generation.current++; setSerial(value => value + 1); },
  };
}

export function useInventoryPage(token, resource, params) {
  const {page, pageSize, target, activity} = params;
  const accept = useCallback(value => validInventoryPage(value, resource, page, pageSize, target, activity),
    [resource, page, pageSize, target, activity]);
  return useInventoryRead(token, resource + "?" + new URLSearchParams(params), accept);
}

// Async actions outliving a view must finish on the server. A result belongs
// only to the initiating view. No action is retried by this hook.
export function useInventoryAction(scope, onActivity) {
  const current = useRef(scope);
  const active = useRef(null);
  const [busy, setBusy] = useState(false);
  current.current = scope;
  useEffect(() => () => {
    current.current = null;
    active.current?.abort();
    active.current = null;
  }, []);
  function finish(operation) {
    if (active.current !== operation) return;
    active.current = null;
    setBusy(false);
    onActivity?.(false);
  }
  function stopWaiting() {
    const operation = active.current;
    if (!operation || current.current !== scope) return false;
    finish(operation);
    // Only requests that use this signal are cancelled. A submitted write
    // can keep running while its initiating view waits for a separate receipt.
    operation.abort();
    return true;
  }
  async function perform(request, onResult, onError) {
    if (active.current || current.current !== scope) return;
    const operation = new AbortController();
    active.current = operation;
    setBusy(true);
    onActivity?.(true);
    try {
      const result = await request(operation.signal);
      if (current.current === scope && active.current === operation) onResult(result);
    } catch (error) {
      if (current.current === scope && active.current === operation && error.name !== "AbortError") onError(error);
    } finally {
      finish(operation);
    }
  }
  // Sibling actions need the same admission state before busy is rendered.
  return { busy, perform, stopWaiting, isBusy: () => active.current !== null, owns: signal => !!signal && active.current?.signal === signal };
}
