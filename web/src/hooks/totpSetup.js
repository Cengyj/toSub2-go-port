import { useEffect, useRef, useState } from "react";
import { runningAccountHeaders } from "../lib/accountSubject.js";
import { apiFetch } from "../lib/console.js";
import { createPollingTask } from "../lib/polling.js";

// Only retrieve an already-created seed. This hook never starts or repeats any
// 2FA operation, and keeps private material out of the shared account cache.
export function useTotpSetupSecret({ token, jobId, status, lastOperationAt, terminal, email, createdAt, accountRecordVersion, accountVersion }) {
  const identity = useRef(null);
  // The command version advances with normal progress. Only its presence
  // matters here, so a missing record version cannot fall back to a legacy read.
  const versioned = accountRecordVersion !== undefined || accountVersion !== undefined;
  const values = [token, jobId, status, lastOperationAt, terminal, email?.trim().toLowerCase(), createdAt, accountRecordVersion, versioned];
  if (!identity.current || values.some((value, index) => !Object.is(value, identity.current.values[index]))) identity.current = { values };
  const session = identity.current;
  const [result, setResult] = useState({ session, secret: "", error: "" });
  const reader = useRef(null);
  useEffect(() => {
    setResult({ session, secret: "", error: "" });
    if (!token || terminal || status !== "totp_setup_otp") return;
    let headers;
    try {
      headers = runningAccountHeaders({ accountRecordVersion, accountVersion, lastOperationAt });
    } catch (error) {
      setResult({ session, secret: "", error: error.message, invalid: true });
      return;
    }
    const task = createPollingTask({
      intervalMs: 1000, maxIntervalMs: 10000,
      request: signal => apiFetch(token, `/api/jobs/${encodeURIComponent(jobId)}/totp-setup`, { signal, headers, cache: "no-store" }),
      onData: data => {
        if (identity.current !== session) return;
        if (versioned && (data?.accountRecordVersion !== accountRecordVersion || data?.lastOperationAt !== lastOperationAt)) {
          // A changed owner is a precondition failure, not a transport retry.
          throw Object.assign(new Error("账号记录或操作未核实，请刷新账号列表。"), { status: 409 });
        }
        if (typeof data?.secret !== "string" || !data.secret.trim()) throw new Error("2FA 密钥读取响应不完整，请重新读取。");
        setResult({ session, secret: data.secret, error: "" });
        task.stop();
      },
      onError: error => { if (identity.current === session) setResult({ session, secret: "", error: error.message }); },
    });
    const currentReader = { task, session };
    reader.current = currentReader;
    return () => { task.stop(); if (reader.current === currentReader) reader.current = null; };
  }, [session]);
  // Clearing in an effect alone exposes the previous secret for one render.
  const current = result.session === session ? result : { secret: "", error: "" };
  const isCurrent = () => identity.current === session && reader.current?.session === session;
  return { secret: current.secret, error: current.error, isCurrent, retry: current.invalid ? null : () => { if (isCurrent()) reader.current.task.refresh(); } };
}
