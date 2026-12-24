import React from "react";
import { CopyButton } from "./common.jsx";
import { accountDeliveryBinding, inventoryTime, reasonText, terminalAccountPreparation, terminalPreparationStatus, timeText } from "../../lib/inventory.js";
import { accountUploadStop, originalAccountSave } from "../../lib/replenishmentReceipt.js";
import { validJobId } from "../../lib/poolPipeline.js";

const preparationStates = {
  preparing:"正在准备账号", queued:"账号任务已排队", running:"账号任务执行中", waiting_input:"等待人工输入",
  finalizing:"账号任务正在收尾",
};
const publicText = value => typeof value === "string" ? value : "";
const identifier = value => typeof value === "string" && /^[A-Za-z0-9_-]{1,96}$/.test(value);

function preparation(attempt) {
  if (attempt.needsReview) return {label:"准备结果待核实", attention:true};
  const terminal = terminalPreparationStatus(attempt.status);
  if (!terminal && !Object.hasOwn(preparationStates,attempt.status)) return {label:"准备状态待核实", attention:true};
  if (attempt.settled === true && !terminal) return {label:"准备结案证据不一致", attention:true};
  if (terminalAccountPreparation(attempt)) {
    return {label:attempt.status === "not_admitted" ? "未受理，已结案" : "账号准备已完整结案", attention:false};
  }
  if (terminal) return {label:"账号准备尚未完整结案", attention:true};
  return {label:preparationStates[attempt.status], attention:false};
}

function deliveryResult(run, attempt) {
  const delivery = attempt.delivery;
  if (!accountDeliveryBinding(run,attempt)) return {label:"原上传绑定待核实", attention:true};
  const stop = accountUploadStop(run,attempt);
  if (stop) return {...stop,attention:true};
  if (delivery.outcome === "saved" && !publicText(delivery.remoteId)) return {label:"原上传目标记录待核实", attention:true};
  if (delivery.outcome === "saved" && !inventoryTime(delivery.uploadedAt)) return {label:"原上传保存时间待核实", attention:true};
  if (delivery.outcome === "saved") return originalAccountSave(run,delivery)
    ? {label:"原上传已确认保存", attention:false} : {label:"原上传结果待核实", attention:true, conflict:true};
  if (delivery.outcome === "unknown") return {label:"原上传结果待核实", attention:true};
  if (delivery.outcome === "rejected") return {label:"原上传已拒绝", attention:true};
  if (delivery.outcome === "not_sent") return {label:"未发送上传", attention:attempt.needsReview === true || delivery.code === "account_wait_ended_review"};
  return !delivery.outcome ? {label:"上传尚未结案", attention:false} : {label:"原上传结果码待核实", attention:true};
}

// These are the original account-source receipts. Login settlement, grant
// persistence and target delivery are independent facts, including after an
// operator ends the parent's wait.
export function AccountSourceAttempts({run}) {
  if (!Array.isArray(run.accountAttempts) || !run.accountAttempts.length) return null;
  return <section className="rf-upload-section" aria-label="账号补号准备与上传回执">
    <div className="rf-section-heading"><h3>账号补号准备与上传</h3><span>{run.accountAttempts.length} 条</span></div>
    <p className="rf-stage-note">账号准备结案与授权保存不代表上传成功。以下保留原准备任务、原上传响应和之后的只读核对结果。</p>
    <ul className="inventory-upload-results" aria-label="逐项账号补号回执">{run.accountAttempts.map((attempt,index) => {
      if (!attempt || typeof attempt !== "object") return <li key={index}><strong>原账号准备记录待核实</strong></li>;
      const prepared = preparation(attempt);
      const delivery = deliveryResult(run,attempt);
      const receipt = attempt.delivery || {};
      const unconfirmedGrant = receipt.code === "account_authorization_unconfirmed";
      const childId = publicText(attempt.childId), jobId = publicText(attempt.jobId);
      const uploadId = publicText(receipt.operationId), remoteId = publicText(receipt.remoteId), readbackId = publicText(attempt.readbackRemoteId);
      const readback = accountDeliveryBinding(run,attempt) && inventoryTime(attempt.readbackAt);
      return <li key={(childId || "unknown") + "/" + index} data-child-id={childId} data-job-id={jobId}>
        <div><bdi>{publicText(attempt.candidate?.email) || "原账号任务"}</bdi><strong>{prepared.label}</strong></div>
        <span>账号任务 <code>{jobId || "待核实"}</code>{validJobId(jobId) && <CopyButton value={jobId}/>}</span>
        <span>准备子任务 <code>{childId || "待核实"}</code>{identifier(childId) && <CopyButton value={childId}/>}</span>
        <span>{attempt.executionDone === true ? "执行已退出" : "执行尚未确认退出"} · {attempt.persistenceConfirmed === true ? "本地持久化已确认" : "本地持久化待核实"} · {unconfirmedGrant ? "本次授权待核实" : attempt.authorizationSaved === true ? "授权已保存" : "授权保存未确认"}</span>
        {attempt.code && !unconfirmedGrant && <span>准备记录：{reasonText(attempt.code,run.target)}</span>}
        <div><span>原上传响应</span><strong className={delivery.attention || prepared.attention ? "rf-pending-count" : undefined}>{delivery.label}</strong></div>
        {receipt.code && !delivery.conflict && !unconfirmedGrant && <span>{reasonText(receipt.code,run.target)}</span>}
        {uploadId && <span>原上传操作 <code>{uploadId}</code><CopyButton value={uploadId}/></span>}
        {remoteId && <span>原远端记录 <bdi>{remoteId}</bdi></span>}
        {inventoryTime(receipt.uploadedAt) && <span>原保存时间 {timeText(receipt.uploadedAt)}</span>}
        {attempt.transferPending && <span className="rf-pending-count">本地上传结案仍待核实，不会据此重复发送。</span>}
        {readback && <span>之后的只读核对：{reasonText(attempt.readbackCode,run.target)} · {timeText(attempt.readbackAt)}
          {readbackId && <> · 记录 <bdi>{readbackId}</bdi></>}</span>}
        {attempt.needsReview && <span className="rf-pending-count">原准备结果仍待核实；结束本轮等待不会改写该结果。</span>}
      </li>;
    })}</ul>
  </section>;
}
