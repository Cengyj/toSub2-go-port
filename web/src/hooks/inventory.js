import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { inventoryRequest, safeFailure } from "../lib/inventory.js";
import { createPollingTask } from "../lib/polling.js";

// Only local GETs are scheduled. Each visit to a path gets a new scope, even
// when the user returns to it before the previous read finished.
export function useInventoryRead(token, path) {
  const [snapshot, setSnapshot] = useState(null);
  const [serial, setSerial] = useState(0);
  const readScope = useMemo(() => ({token, path}), [token, path]);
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
    const task = createPollingTask({
      intervalMs: 10000,
      request: signal => inventoryRequest(token, path, {signal}),
      onData: data => { if (matches()) setSnapshot({scope:readScope, serial, data, error: ""}); },
      onError: error => {
        if (!matches()) return;
        setSnapshot(previous => ({scope:readScope, serial, data: previous?.scope === readScope ? previous.data : null, error: safeFailure(error)}));
      },
    });
    return task.stop;
  }, [readScope, serial]);
  const same = snapshot?.scope === readScope;
  return {
    data: same ? snapshot.data : null,
    error: same ? snapshot.error : "",
    fresh: Boolean(same && snapshot.serial === serial && !snapshot.error),
    reload() { generation.current++; setSerial(value => value + 1); },
  };
}

// Async actions outliving a view must finish on the server. A result belongs
// only to the initiating view. No action is retried by this hook.
export function useInventoryAction(scope, onActivity) {
  const current = useRef(scope);
  const active = useRef(null);
  const [busy, setBusy] = useState(false);
  current.current = scope;
  useEffect(() => () => { current.current = null; active.current = null; }, []);
  async function perform(request, onResult, onError) {
    if (active.current || current.current !== scope) return;
    const operation = {};
    active.current = operation;
    setBusy(true);
    onActivity?.(true);
    try {
      const result = await request();
      if (current.current === scope && active.current === operation) onResult(result);
    } catch (error) {
      if (current.current === scope && active.current === operation && error.name !== "AbortError") onError(error);
    } finally {
      if (active.current === operation) {
        active.current = null;
        setBusy(false);
        onActivity?.(false);
      }
    }
  }
  return { busy, perform };
}
