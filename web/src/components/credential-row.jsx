import React from "react";
import { Download, FileText, KeyRound, LogIn, RefreshCw, ShieldCheck, UserRound } from "lucide-react";
import { inventoryRemovalBlocked, inventoryStates, reasonText } from "../lib/inventory.js";
import { PlanLabels } from "./plan-labels.jsx";
import { PlanBadge } from "./PlanBadge.jsx";
import { InspectionState, InventoryStateBadge, InventoryTime } from "./inventory/item.jsx";
import { AccountRowActions } from "./AccountRowActions.jsx";
import { AccountInsightSummary } from "./account-insights.jsx";
import { AccountQualityStatus } from "./account-quality.jsx";
import { AccountExpiration } from "./account-expiration.jsx";
import { inventorySubject } from "../lib/accountSubject.js";
import { getInsightExpirationJob } from "../lib/accountInsights.js";
import { subscriptionDisplayPlan } from "../lib/accountSubscription.js";
import "./credential-row.css";

// Inventory has its own identity and operations. Keep this row independent of
// JobRow so rendering a saved grant never starts an account workflow.
export function CredentialRow({item, planLabels, selected, onToggleSelected, selectionSupported, busy, fresh,
  qualityAvailable, timeZone, pendingReason, onUpload, onRemove, onDetails,
  subject: suppliedSubject, insightSnapshot, onViewInsights, onRefreshInsights, insightEnabled = false, insightBusy = false,
  qualitySnapshot, qualityStateUncertain = false, onViewQuality, onCheckQuality, qualityCanCheck = false,
  subscriptionAvailable = false, subscriptionRefreshState = {}, onRefreshSubscription,
  forceReloginAvailable = true, totpResetAvailable = true, totpSetupAvailable = true, passwordAddAvailable = true, uploadAvailable = true}) {
  const subject = suppliedSubject || inventorySubject(item);
  const label = item.email || item.userId || item.workspace || "未提供邮箱";
  const checkable = item.actions?.upload || item.actions?.activate || item.actions?.remove || item.canQuery || item.canCheck;
  const accountOnly = "纯凭证没有登录资料，不能执行账号登录、密码或 2FA 操作";
  const blocked = busy ? "请等待当前操作完成" : !fresh ? "请先读取最新状态" : pendingReason;
  const uploadReason = blocked || (item.removalRequestedAt ? "本地删除待完成" : !item.actions?.upload ? inventoryStates[item.state] || "请先核对凭证状态" : "");
  const removalBlock = inventoryRemovalBlocked(item);
  const removeReason = blocked || (removalBlock && reasonText(removalBlock));
  return <tr className="job-row credential-row" data-entry-type="credential" data-entry-key={"credential:" + item.id} data-credential-id={item.id}>
    <td className="select-cell"><input type="checkbox" checked={!!selected} onChange={onToggleSelected}
      disabled={!selectionSupported || busy || !fresh || !checkable} aria-label={"选择纯凭证 " + label}/></td>
    <td><div className="account-cell">
      <strong title={label} dir="auto">{label}</strong>
      <div className="account-meta">
        <span className="credential-type"><KeyRound size={12} aria-hidden="true"/>纯凭证</span>
        <div className="account-plans">
          <PlanBadge value={subscriptionDisplayPlan(subject, subscriptionRefreshState)} short
            onRefresh={subscriptionAvailable ? onRefreshSubscription : undefined} refreshing={subscriptionRefreshState.busy}
            refreshDisabled={Boolean(blocked) || !subject.canRefreshSubscription} accountLabel={label}
            refreshHint={blocked || subscriptionRefreshState.error || subject.subscriptionRefreshUnavailableReason}/>
          <PlanLabels subject={subject} actions={planLabels} disabled={!!blocked || subscriptionRefreshState.busy} />
        </div>
      </div>
    </div></td>
    <td className="usage-cell"><AccountInsightSummary snapshot={insightSnapshot} qualitySnapshot={qualityAvailable ? qualitySnapshot : undefined} requestObservations={subject.accountRequestObservations} onOpen={onViewInsights} accountLabel={label}/></td>
    {qualityAvailable && <td className="quality-cell"><AccountQualityStatus snapshot={qualitySnapshot} onOpen={onViewQuality} accountLabel={label} stateUncertain={qualityStateUncertain}/></td>}
    <td className="expiration-cell"><AccountExpiration subject={getInsightExpirationJob(subject, insightSnapshot)} onEdit={subject.canEditExpiration ? onDetails : undefined}/></td>
    <td className="step-cell"><div className="credential-state">
      <InventoryStateBadge state={item.state} item={item}/>
      <InspectionState inspection={item.autoInspection}/>
      {pendingReason && <small className="credential-pending">{pendingReason}</small>}
      {item.autoInspection?.lastProblemAt && <small className="credential-problem">发现问题 <InventoryTime value={item.autoInspection.lastProblemAt} timeZone={timeZone}/></small>}
    </div></td>
    <td className="activity-time-cell">
      <div className="time-entry"><span>导入</span><InventoryTime value={item.importedAt} timeZone={timeZone}/></div>
      <div className="time-entry"><span>上传</span><InventoryTime value={item.uploadedAt} source={item.uploadTimeSource} timeZone={timeZone}/></div>
    </td>
    <td className="operation-type-cell"><span className="credential-unavailable">—</span></td>
    <td className="actions-cell"><AccountRowActions label={label}
      relogin={forceReloginAvailable && {disabled:true, title:accountOnly, ariaLabel:`重新登录并授权 ${label}`}}
      totp={totpResetAvailable && {disabled:true, title:accountOnly}}
      remove={{onClick:onRemove, disabled:!!removeReason, title:removeReason || "删除这条凭证的本地授权材料", ariaLabel:`删除本地凭证 ${label}`}}
      upload={uploadAvailable && {onClick:onUpload, disabled:!!uploadReason, title:uploadReason || "选择目标并上传这条凭证", ariaLabel:`上传凭证 ${label}`}}
      logs={{onClick:onDetails, disabled:busy, title:"查看凭证历史与详情", ariaLabel:`查看日志 ${label}`, details:true}}>
      <button type="button" className="secondary-button" onClick={onViewInsights} disabled={!onViewInsights}><FileText size={16}/>用量与状态</button>
      {qualityAvailable && <>
        <button type="button" className="secondary-button" onClick={onViewQuality} disabled={!onViewQuality}><FileText size={16}/>推理探针详情</button>
        <button type="button" className="secondary-button" onClick={!blocked && qualityCanCheck ? onCheckQuality : undefined} disabled={Boolean(blocked) || !qualityCanCheck} title={blocked || subject.checkUnavailableReason}><RefreshCw size={16}/>发起推理探针</button>
      </>}
      <button type="button" className="secondary-button" onClick={onRefreshInsights} disabled={Boolean(blocked) || !subject.canQuery || !insightEnabled || insightBusy || insightSnapshot?.canQuery === false} title={blocked || !insightEnabled ? blocked || "请先核对账号查询配置" : insightSnapshot?.unavailableReason || subject.queryUnavailableReason || "使用已保存授权查询，不会重新登录"}><RefreshCw size={16}/>更新用量与状态</button>
      <button type="button" className="secondary-button" disabled={busy} onClick={busy ? undefined : onDetails} data-stock-details title="查看凭证信息、下载与历史"><UserRound size={16}/>查看账号信息</button>
      <button type="button" className="secondary-button" disabled={busy || !item.actions?.download} onClick={busy || !item.actions?.download ? undefined : onDetails} aria-label={`下载授权文件 ${label}`} title="在详情中选择凭证格式后下载"><Download size={16}/>下载授权文件</button>
      <button type="button" className="secondary-button" disabled title={accountOnly}><LogIn size={16}/>开始授权</button>
      <button type="button" className="regenerate-button" disabled title={accountOnly}><RefreshCw size={16}/>重新授权</button>
      {totpSetupAvailable && <button type="button" className="secondary-button" disabled title={accountOnly}><ShieldCheck size={16}/>设置 2FA</button>}
      {passwordAddAvailable && <button type="button" className="icon-button" disabled title={accountOnly}><KeyRound size={16}/>添加密码</button>}
    </AccountRowActions></td>
  </tr>;
}
