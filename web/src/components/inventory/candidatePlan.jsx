import React from "react";
import { sourcePreferences } from "../../lib/inventoryPolicy.js";
import { amount } from "../../lib/inventoryRunPresentation.js";

// The receipt stores two already-limited lists. Use only its preference and
// the account count, never account identifiers or the current editor draft.
export function CandidatePlan({run, inline = false}) {
  if (run.action !== "preview") return null;
  const credentials = run.candidatePlan ?? [], accounts = run.accountPlan ?? [];
  const preference = run.policySnapshot?.sourcePreference || "credentials_first";
  if (!Array.isArray(credentials) || !Array.isArray(accounts) ||
      credentials.some(row => typeof row?.id !== "string" || !row.id) ||
      accounts.some(row => !row || typeof row !== "object" || Array.isArray(row)) ||
      credentials.length && accounts.length && !Object.hasOwn(sourcePreferences, preference)) {
    return <p className="rf-stage-note">本次补充候选顺序待核实，请重新预览。</p>;
  }
  const total = credentials.length + accounts.length;
  if (!total) return null;
  if (Number.isInteger(run.planned) && total !== run.planned) {
    return <p className="rf-stage-note">本次补充候选与计划数量不一致，请重新预览。</p>;
  }
  const accountsFirst = preference === "accounts_first";
  const accountRows = accounts.map((_, index) =>
    <li key={"account-" + index}><span>{index + 1 + (accountsFirst ? 0 : credentials.length)}.</span>账号 {index + 1}</li>);
  const credentialRows = credentials.map(({id}, index) =>
    <li key={"credential-" + index} data-candidate-id={id}><span>{index + 1 + (accountsFirst ? accounts.length : 0)}.</span>凭证 <bdi title={id}>{id}</bdi></li>);
  const list = <ol className="inventory-upload-results" aria-label="补充候选顺序">
    {accountsFirst ? accountRows : credentialRows}
    {accountsFirst ? credentialRows : accountRows}
  </ol>;
  const note = <p className="rf-stage-note">预览未登录账号，也未发送上传请求。执行时将重新核实候选资格、授权材料和号池缺口。</p>;
  if (inline) return <div className="rf-upload-section">
    {note}
    <details><summary>补充候选顺序 · {amount(total, "条")}{accounts.length > 0 && credentials.length > 0 && " · " + sourcePreferences[preference]}</summary>{list}</details>
  </div>;
  return <section className="rf-upload-section">
    <div className="rf-section-heading"><h3>补充候选顺序</h3><span>{amount(total, "条")}</span></div>
    {note}
    {list}
  </section>;
}
