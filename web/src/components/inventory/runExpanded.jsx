import React from "react";
import { ChevronDown, FileText } from "lucide-react";
import { canReviewAccountWait, codeText, cpaCleanupModeText, createReceiptTimeText, interruptedAccountTransfer, reasonText, remoteState, runInProgress, sourceScopes, timeText } from "../../lib/inventory.js";
import {
  accountWaitWarning, advanceAmount, amount, cleanupActions, cleanupPreview, comparison, countMetric, deficitReasons, inconsistentCleanup, maintenanceStage, numberText,
  observationBreakdown, observationValues, observedValue, outcome, quotaLabel, replenishPreview, replenishmentNotice, reviewProgressText, reviewSettingText, runDate, runReason, scopeText, stockShortfallText
} from "../../lib/inventoryRunPresentation.js";
import { CleanupResults, CopyButton, UploadResults } from "./common.jsx";
import { CandidatePlan } from "./candidatePlan.jsx";
import { AccountSourceAttempts } from "./accountAttempts.jsx";
import { fields, sourcePreferences } from "../../lib/inventoryPolicy.js";
import { closedPipelineWaiting, closedWaitingNote, pipelineCapabilityText, pipelineChildOutcome, pipelinePhaseLabels, pipelineReasonText, pipelineRepairMetrics } from "../../lib/poolPipeline.js";
import "./runExpanded.css";

const cleanupConflictNote = "本轮清理回执不完整或存在冲突，请按原操作编号核对远端记录，勿重复删除。";

function ExecutionFacts({run, cleanup, manual}) {
  const healthPending = runReason(run) === "cpa_saved_health_pending";
  const conflict = !cleanup && replenishmentNotice(run)?.conflict;
  const pendingLabel = healthPending ? "待核实凭证健康" : "待核实操作";
  const counts = [
    [manual ? "选中凭证" : "计划", run.planned],
    ...(cleanup ? [["清理已派发", run.cleanupDispatched], ["已清理", inconsistentCleanup(run) ? undefined : run.cleaned]]
      : [["实际派发", conflict ? undefined : run.dispatched], ["确认保存", conflict ? undefined : run.accepted]]),
    [pendingLabel, run.pending], ["未执行", run.remaining]
  ];
  return <div>
    <dl className="rf-exec-facts" aria-label="执行结果">{counts.map(([label, value]) =>
      <div key={label} data-attention={label === pendingLabel && value > 0}>
        <dt>{label}</dt><dd>{Number.isInteger(value) ? numberText.format(value) : "—"}</dd>
      </div>)}</dl>
    {!cleanup && Number.isInteger(run.localCandidates) && <p className="rf-pending-note">本轮库存筛选符合条件 {amount(run.localCandidates, "条")}，材料在实际领取时核对。</p>}
    {run.pending > 0 && !healthPending && <p className="rf-pending-note">待核实数可能包含此前的操作，与本轮已确认数可能重叠。</p>}
  </div>;
}

const receiptCheckReasons = {
  saved_outside_scope: "原上传已确认保存；最近核对为当前范围不可见，本轮完整列表仍未出现，不占当前数量，也不阻止补号。这不表示远端已删除。",
  saved_waiting_listing: "原上传已确认保存，但账号列表与单账号查询尚未一致。这是当时的核对结果。可在目标检查该账号的号池和可见权限。",
  saved_scope_check_failed: "原上传已确认保存，本轮未能核对它的可见范围。可检查管理连接和 accounts.read 权限。",
  upload_result_unknown: "原上传结果尚未确认。请按原操作编号读取回执并在目标核对；不会自动重发该上传。",
  cpa_saved_waiting_listing: "原上传已确认保存，本轮列表尚未发现对应文件。请在原 CPA 实例核对文件名，再刷新远端观察。",
  cpa_saved_binding_unconfirmed: "本轮发现同名文件或相同标记，文件与原上传回执的绑定仍待核实。请核对原回执和 CPA 文件身份。",
  cpa_delete_verification_pending: "此前的删除仍待核实。请刷新远端观察，再查看原清理记录。",
  cpa_saved_outside_current_scope: "本轮已匹配到原上传文件，但它处于本轮统计范围之外。请核对该策略的统计来源。",
  cpa_saved_quota_identity_pending: "CPA 已确认文件匹配且凭证健康，预览时未能确定其额度身份。请核对远端身份字段并刷新观察。",
  cpa_receipt_evidence_unavailable: "本轮未能读取本地核对记录。请检查数据目录和读取权限，再查原操作回执。"
};

const cpaCheckLabels = {
  cpa_saved_health_pending: "上传已保存，健康待核实",
  cpa_saved_waiting_listing: "上传已保存，列表未发现",
  cpa_saved_binding_unconfirmed: "上传已保存，文件绑定待核实",
  cpa_saved_outside_current_scope: "上传已保存，当前范围外",
  cpa_saved_quota_identity_pending: "上传已保存，额度身份待核实",
  cpa_delete_verification_pending: "删除结果待核实",
  cpa_receipt_evidence_unavailable: "核对记录暂不可读",
  upload_result_unknown: "上传结果待核实",
};

function ReceiptChecks({run}) {
  if (!run.receiptChecks?.length) return null;
  const cpa = run.target === "cpa";
  const stoppedBeforeSend = cpa && run.code === "verification_pending" && run.dispatched === 0 && ["automatic","execute"].includes(run.action);
  const hasUncertainSend = !cpa && run.receiptChecks.some(row => row.code === "upload_result_unknown");
  const title = cpa ? "库存凭证回执核对" : "历史上传核对";
  const checkedAt = createReceiptTimeText();
  return <section className="rf-upload-section" aria-label={title}>
    <div className="rf-section-heading"><h3>{title}</h3><span>{amount(run.receiptChecks.length, "条")}</span></div>
    {!cpa && <p className="rf-stage-note">{hasUncertainSend ? "含之前尚未取得交付结果的上传。可按原操作编号核对。" : "以下为当时的只读核对结果，未重新发送这些历史上传。"}</p>}
    <ul className="inventory-upload-results" aria-label={"逐条" + title}>
      {run.receiptChecks.map(row => {
        const cpaLabel = cpa && Object.hasOwn(cpaCheckLabels,row.code) && cpaCheckLabels[row.code];
        const label = row.state === "accounted" ? "已核对，不阻塞补号" : cpaLabel || "原操作待核实";
        const deletion = row.code === "cpa_delete_verification_pending";
        let explanation = Object.hasOwn(receiptCheckReasons,row.code) ? receiptCheckReasons[row.code] : reasonText(row.code,run.target);
        if (row.code === "cpa_saved_health_pending") {
          explanation = row.observationReason ? reasonText(row.observationReason,run.target)
            : row.observationState ? "本轮观察为" + remoteState(row.observationState).label + "。请刷新远端观察核对凭证健康。"
            : reasonText(row.code,run.target);
        }
        return <li key={row.id + "/" + row.operationId} data-operation-id={row.operationId} data-check-state={row.state}>
          <div><bdi title={row.id}>{row.email || "库存凭证 " + row.id}</bdi><strong>{label}</strong></div>
          {row.remoteId && <span>{cpa ? "CPA 文件 " : "远端账号 #"}{row.remoteId}</span>}
          <span>{explanation}</span>
          {stoppedBeforeSend && row.code === "cpa_saved_health_pending" && <span>本轮未派发。</span>}
          {row.upstreamStatus > 0 && <span>凭证上游 HTTP {row.upstreamStatus}</span>}
          {row.httpStatus > 0 && <span>只读查询 HTTP {row.httpStatus}</span>}
          {row.observedAt && <span>核对时间 {checkedAt(row.observedAt)}</span>}
          {row.operationId && <span>{deletion ? "原删除操作" : "原上传操作"} <code>{row.operationId}</code><CopyButton value={row.operationId}/></span>}
        </li>;
      })}
    </ul>
  </section>;
}

function CandidateSkips({run}) {
  if (!run.candidateSkips?.length) return null;
  return <section className="rf-upload-section" aria-label="本轮候选跳过原因">
    <div className="rf-section-heading"><h3>本轮候选跳过原因</h3><span>{amount(run.candidateSkips.length, "条")}</span></div>
    <p className="rf-stage-note">每个候选本轮最多尝试一次。未发送的候选不消耗发送名额，已发送并被拒绝的请求计入实际派发。</p>
    <ul className="inventory-upload-results">{run.candidateSkips.map(row =>
      <li key={row.id} data-candidate-id={row.id}>
        <div><bdi title={row.id}>{row.email || row.id}</bdi><strong>{row.outcome === "rejected" ? "已发送，远端拒绝" : "已跳过，未发送"}</strong></div>
        <span>{reasonText(row.code, run.target)}</span>
        {row.httpStatus > 0 && <span>{row.outcome === "rejected" ? "上传接口" : "发送前检查"} HTTP {row.httpStatus}</span>}
        {row.operationId && <span>本条操作 <code>{row.operationId}</code><CopyButton value={row.operationId}/></span>}
      </li>
    )}</ul>
  </section>;
}

function MaintenanceStages({run, running}) {
  return <div className="rf-stages" aria-label="本轮清理与补号">
    {[true, false].map(cleanup => {
      const stage = maintenanceStage(run, cleanup);
      const title = cleanup ? "远端清理" : "自动补号";
      const status = outcome(stage);
      const idle = stage.code === "automatic_disabled" || stage.code === "not_attempted";
      const reasonCode = runReason(stage);
      const reason = stage.cleanupConflict ? cleanupConflictNote : stage.code === "not_attempted"
        ? running ? "本阶段尚未执行。" : "本阶段未执行，请查看本轮其他阶段的结果。"
        : runInProgress(stage) ? "本阶段正在运行，结果将自动更新。"
        : reasonCode === "cpa_saved_health_pending" && stage.dispatched === 0 ? "CPA 已确认保存这些凭证，当前健康仍待核实，本轮未派发。"
        : stockShortfallText(stage) || reasonText(reasonCode, run.target);
      return <section key={title} className="rf-stage" aria-label={cleanup ? "清理阶段" : "补号阶段"}>
        <div className="rf-section-heading"><h3>{cleanup ? "1. " : "2. "}{title}</h3>
          <span className="rf-stage-status" data-tone={status.tone}>{status.label}</span></div>
        <p className="rf-stage-reason">{reason}</p>
        {!idle && <ExecutionFacts run={stage} cleanup={cleanup}/>}
        {stage.httpStatus > 0 && <p className="rf-stage-note">本阶段 HTTP {stage.httpStatus}</p>}
        {stage.inspectionCode && <p className="rf-stage-note">巡检状态 · {reasonText(stage.inspectionCode, run.target)}</p>}
        {cleanup && run.cleanupResults?.length > 0 && <div className="rf-upload-section" aria-label="本轮清理回执">
          <CleanupResults run={run}/>
        </div>}
        {!cleanup && run.results?.length > 0 && <div className="rf-upload-section" aria-label="本轮上传回执">
          <UploadResults run={stage}/>
        </div>}
        {!cleanup && <CandidateSkips run={stage}/>}
        {!cleanup && <ReceiptChecks run={stage}/>}
      </section>;
    })}
  </div>;
}

function ObservationNotes({observation, title, target, countIsVisible}) {
  const notes = [];
  if (!observation.complete && !countIsVisible) notes.push("范围待核实");
  if (observation.complete) {
    if (!observation.countComplete && !countIsVisible && observation.countBasis !== "eligible_oauth_records" && Number.isInteger(observation.normal)) {
      notes.push("已确认正常 " + amount(observation.normal, "条"));
    }
    for (const [label, value] of observationBreakdown(observation, target)) {
      if (Number.isInteger(value)) notes.push(label + " " + amount(value, "条"));
    }
  }
  const plans = Object.entries(observation.plans || {});
  if (plans.length) notes.push("套餐 " + plans.map(([plan, count]) =>
    (plan || "未知套餐") + " × " + numberText.format(count)).join(" · "));
  if (!notes.length) return null;
  return <p className="rf-obs-notes">
    {title && <strong>{title}</strong>}
    {notes.map(note => <span key={note}>{note}</span>)}
  </p>;
}

function ObservationCell({kind, observation, policy, showRules}) {
  if (kind === "records") return <td><span>{observedValue(observation)}</span></td>;
  const metric = comparison(observation, policy, kind);
  const partial = kind === "count" && observation.countBasis === "visible_oauth_records" &&
    !observation.complete;
  const partialValue = partial && Number.isInteger(observation.observedRecords)
    ? "已读 " + observedValue(observation) : null;
  return <td>
    <span>{partialValue || metric.value}</span>
    {partial && <small>范围待核实</small>}
    {showRules && metric.verdict && metric.verdict !== metric.value &&
      <small data-tone={metric.tone}>{metric.verdict}{metric.deficit && " · 还差 " + metric.deficit}</small>}
  </td>;
}

function ObservationTable({first, last, rechecked, lastLabel, policy, target, showRules, clockText}) {
  const samples = rechecked
    ? [["起始观察", first], [lastLabel, last]]
    : [["本轮观察", first]];
  const visibleCount = samples.every(([, obs]) => obs.countBasis === "visible_oauth_records");
  const rows = [
    ...(!visibleCount ? [["records", target === "sub2api" ? "可见 OAuth 账号" : "OAuth 记录"]] : []),
    ["count", visibleCount ? "可见 OAuth 账号" : countMetric(first).label],
    ["quota", quotaLabel(first, policy)]
  ];
  return <>
    <div className="rf-obs-scroll" data-rechecked={!!rechecked} tabIndex={rechecked ? 0 : undefined}
      role="region" aria-label={rechecked ? "两次观察数据对照，可横向滚动" : "本轮观察数据"}>
      <table className="rf-obs-table" aria-label="数量与额度对照">
        <caption className="sr-only">运行时取得的读数与当时的策略设定</caption>
        <thead><tr><th scope="col">观察项</th>
          {samples.map(([title, obs]) => {
            const clock = clockText(obs.at);
            return <th scope="col" key={title}>{title}
              {clock !== "—" && <time dateTime={obs.at} title={timeText(obs.at)}>{clock}</time>}
            </th>;
          })}
          {showRules && <th scope="col">当时设定</th>}
        </tr></thead>
        <tbody>{rows.map(([kind, label]) => <tr key={kind} data-metric={kind}>
          <th scope="row">{label}</th>
          {samples.map(([title, obs]) => <ObservationCell key={title} kind={kind} observation={obs} policy={policy} showRules={showRules}/>)}
          {showRules && <td className="rf-rule-value">{kind === "records" ? "—" : comparison(first, policy, kind).target}</td>}
        </tr>)}</tbody>
      </table>
    </div>
    {samples.map(([title, obs]) => <ObservationNotes key={title} observation={obs} target={target}
      countIsVisible={visibleCount} title={rechecked ? title : ""}/>)}
  </>;
}

function RunObservation({run, cleanup, running, clockText}) {
  const policy = run.policySnapshot;
  const first = run.initialObservation || run.observation;
  const last = run.observation;
  const rechecked = first && last && observationValues.some(key => first[key] !== last[key]);
  const scope = sourceScopes[policy?.sourceScope || first?.sourceScope] || "统计来源未记录";
  return <section className="rf-observation">
    <div className="rf-section-heading">
      <h3>{rechecked ? "观察前后对照" : "远端观察"}</h3>
      <span>{scopeText(run.target, policy)} · {scope}</span>
    </div>
    {first ? <ObservationTable first={first} last={last} rechecked={rechecked} policy={policy} clockText={clockText}
      target={run.target} lastLabel={run.dispatched > 0 ? "派发后核实" : "末次观察"} showRules={!cleanup}/> : <div className="rf-awaiting">
      <span>{running ? "正在获取远端观察…" : "本轮未取得远端观察数据"}</span>
      {policy && !cleanup && <span>当时设定 · 数量目标 {amount(policy.targetCount, "条")}{policy.countEnabled === false && "（已关闭）"}
        {" · 额度阈值 " + amount(policy.thresholdPercent, "%")}{policy.quotaEnabled === false && "（已关闭）"}</span>}
    </div>}
  </section>;
}

function AdvanceRun({run}) {
  const batch = run.advanceBatch;
  const advance = run.observation?.advance || run.initialObservation?.advance;
  const uploads = run.advanceUploads || [];
  const policy = run.policySnapshot;
  if (!batch && !advance && !uploads.length) return null;
  const preview = run.action === "preview";
  return <section className="rf-advance" aria-label="本次提前补充">
    <div className="rf-section-heading"><h3>提前补充</h3>
      <span>本批上限 {Number.isInteger(batch?.limit) ? amount(batch.limit, "条") : advanceAmount(advance, "limit")}</span></div>
    {policy?.advanceEnabled && <p className="rf-stage-note">当时设定 · 预计存活 {amount(policy.lifetimeMinutes, "分钟")} · 提前 {amount(policy.leadMinutes, "分钟")} · 比例 {amount(policy.advancePercent, "%")}</p>}
    {advance && <>
      <dl className="rf-exec-facts" aria-label="提前补充名额">
        <div><dt>已用名额</dt><dd>{advanceAmount(advance, "used")}</dd></div>
        <div><dt>尚未触发的临近账号</dt><dd>{advanceAmount(advance, "eligible")}</dd></div>
        <div><dt>本轮可提前补充</dt><dd>{advanceAmount(advance, "remaining")}</dd></div>
        {advance.unknownTime > 0 && <div><dt>上传时间未知</dt><dd>{advanceAmount(advance, "unknownTime")}</dd></div>}
      </dl>
      <p className="rf-stage-note">{reasonText(advance.reason, run.target)}</p>
    </>}
    {batch?.members?.length > 0 && <>
      <h4>{preview ? "本次计划覆盖的原账号" : "本批原账号"} · {amount(batch.members.length, "条")}</h4>
      <p className="rf-stage-note">{preview ? "预览未标记账号，也未上传凭证。" : "本批原账号共享提前补充上限，不会因其中一条失效而重复追加。"}</p>
      <ul className="rf-advance-members" aria-label={preview ? "计划标记账号" : "本批标记账号"}>
        {batch.members.map(member => <li key={member.remoteId} data-remote-id={member.remoteId}>
          <bdi>{member.email || "远端账号 #" + member.remoteId}</bdi>
          {member.email && <small>远端账号 #{member.remoteId}</small>}
          <small>确认上传 · <DiagnosticTime value={member.uploadedAt}/></small>
          <small>预计到期 · <DiagnosticTime value={member.estimatedAt}/></small>
        </li>)}
      </ul>
    </>}
    {uploads.length > 0 && <div className="rf-upload-section" aria-label="提前上传回执">
      <h4>本次提前上传结果</h4>
      <UploadResults run={{...run, results:uploads}} items={uploads.map(row => ({id:row.id,
        label:(row.email || "库存凭证 " + row.id) + (row.sourceRemoteId ? " · 触发账号 #" + row.sourceRemoteId : "")}))}/>
    </div>}
  </section>;
}

function DiagnosticTime({value, fallback = "未记录"}) {
  if (!runDate(value)) return fallback;
  return <time dateTime={value}>{timeText(value)}</time>;
}

function DiagnosticId({value, label}) {
  if (!value) return "—";
  return <div className="rf-id-value">
    <code dir="ltr" title={value}>{value}</code>
    <CopyButton value={value} iconOnly>{label}</CopyButton>
  </div>;
}

function RunDiagnostics({run, running, cleanup}) {
  const policy = run.policySnapshot;
  const hasLimits = policy && !["observe", "manual-upload", "delete-account"].includes(run.action);
  return <details className="rf-diagnostics">
    <summary><FileText size={14} aria-hidden="true"/><span>操作与凭证明细</span><ChevronDown size={14} aria-hidden="true"/></summary>
    <div className="rf-diagnostic-panel">
      <section>
        <h4>运行信息</h4>
        <dl className="rf-diagnostic-facts">
          <div className="rf-operation-id"><dt>操作编号</dt><dd><DiagnosticId value={run.operationId} label="复制操作编号"/></dd></div>
          <div><dt>结果码</dt><dd><code>{codeText(run.code) || "未取得"}</code></dd></div>
          {run.httpStatus > 0 && <div><dt>HTTP 状态</dt><dd>{run.httpStatus}</dd></div>}
          <div><dt>开始时间</dt><dd><DiagnosticTime value={run.at}/></dd></div>
          <div><dt>完成时间</dt><dd><DiagnosticTime value={run.finishedAt} fallback={running ? "运行中" : "未记录"}/></dd></div>
          {run.finishedAt && run.nextInspectionAt && <div><dt>结案时的下次巡检</dt><dd><DiagnosticTime value={run.nextInspectionAt}/></dd></div>}
          {run.inspectionCode && <div><dt>巡检状态</dt><dd>{reasonText(run.inspectionCode, run.target)}</dd></div>}
        </dl>
      </section>
      <section>
        <h4>策略配置</h4>
        <dl className="rf-diagnostic-facts">
          <div><dt>策略版本</dt><dd>{run.policyRevision ?? "—"}</dd></div>
          <div><dt>配置版本</dt><dd><DiagnosticId value={run.configRevision} label="复制配置版本"/></dd></div>
          {hasLimits && (cleanup || run.action === "auto-maintain") && <>
            <div><dt>单轮清理上限</dt><dd>{amount(policy.cleanupLimit, "条")}</dd></div>
            {run.target === "cpa" && <div><dt>CPA 清理条件</dt><dd>{cpaCleanupModeText(policy.cpaCleanupMode)}</dd></div>}
          </>}
          {hasLimits && !cleanup && <>
            {policy.preUploadReview && <div><dt>上传前复核</dt><dd>{reviewSettingText(policy.preUploadReview)}</dd></div>}
            <div><dt>单轮派发上限</dt><dd>{amount(policy.roundLimit, "条")}</dd></div>
            <div><dt>远端总量上限</dt><dd>{amount(policy.totalLimit, "条")}</dd></div>
            <div><dt>冷却时间</dt><dd>{amount(policy.cooldownMinutes, "分钟")}</dd></div>
          </>}
        </dl>
      </section>
    </div>
    {run.claims?.length > 0 && <section className="rf-claims">
      <h4>领取凭证 · {amount(run.claims.length, "条")}</h4>
      <div className="rf-claim-list" role="region" aria-label="领取凭证明细" tabIndex={0}>
        <table><thead><tr><th scope="col">库存编号</th><th scope="col">操作编号</th><th scope="col">授权代际</th></tr></thead>
          <tbody>{run.claims.map(claim => <tr key={claim.operationId}>
            <td data-label="库存编号"><DiagnosticId value={claim.id} label="复制库存编号"/></td>
            <td data-label="操作编号"><DiagnosticId value={claim.operationId} label="复制操作编号"/></td>
            <td data-label="授权代际">{claim.generation ?? "—"}</td>
          </tr>)}</tbody>
        </table>
      </div>
    </section>}
  </details>;
}

function PipelineRepair({pipeline, index}) {
  const {configuration, children} = pipeline;
  const closed = closedPipelineWaiting(pipeline);
  return <section className="rf-stage rf-pipeline-repair" aria-label="自动重登阶段">
    <div className="rf-section-heading"><h3>{index}. 账号重登与上传</h3><span>{configuration.autoReloginEnabled ? "当时已开启" : "当时已关闭"}</span></div>
    <p className="rf-stage-reason">{pipelineCapabilityText(pipeline.repairCapability)}</p>
    {pipeline.repairSummary && <dl className="rf-exec-facts" aria-label="重登检查统计">
      {Object.entries(pipelineRepairMetrics).filter(([key]) => ["checked", "started"].includes(key) || pipeline.repairSummary[key] > 0).map(([key, label]) =>
        <div key={key}><dt>{label}</dt><dd>{amount(pipeline.repairSummary[key], "条")}</dd></div>)}
    </dl>}
    {children.length ? <>
      <p className="rf-stage-note">结案表示原任务与本地保存已结束；具体登录、授权和上传结果须按原任务与回执核对。</p>
      <div className="rf-pipeline-children" role="region" aria-label="重登子任务结案记录" tabIndex={0}>
        <table><thead><tr><th scope="col">原任务</th><th scope="col">任务状态</th><th scope="col">持久化</th><th scope="col">结果</th></tr></thead>
          <tbody>{children.map(child => {
            const result = pipelineChildOutcome(child,closed);
            const purpose = child.purpose === "repair401" ? "401 修复重登" : child.purpose === "replenish-account" ? "补号前账号准备" : "用途待核实";
            return <tr key={child.childId} data-child-id={child.childId} data-job-id={child.jobId}>
              <td data-label="原任务"><span>{purpose}</span><DiagnosticId value={child.jobId} label="复制账号任务编号"/><small>子任务 <code>{child.childId}</code></small></td>
              <td data-label="任务状态"><span className="rf-stage-status" data-tone={result.tone}>{result.label}</span></td>
              <td data-label="持久化">{result.unstarted ? "—" : child.persistenceConfirmed ? "已确认" : "待核实"}</td>
              <td data-label="结果">{result.unstarted ? "未派发" : child.code ? <><span>{pipelineReasonText(child.code)}</span><code>{codeText(child.code)}</code></> : "未记录最终结果码"}</td>
            </tr>;
          })}</tbody>
        </table>
      </div>
    </> : <p className="rf-stage-note">本轮尚无重登子任务记录。</p>}
  </section>;
}

function PipelineMaintenance({run, id, headingId, clockText, index, repairFirst}) {
  const {pipeline, maintenanceRun} = run;
  const repairPending = pipeline.children.some(child => !child.settled || !child.persistenceConfirmed || child.needsReview);
  const skipped = closedPipelineWaiting(pipeline) && !maintenanceRun && (!pipeline.maintenanceOperationId || pipeline.maintenanceCode === "not_started");
  return <section className="rf-stage rf-pipeline-maintenance" aria-label="清理与补充阶段">
    <div className="rf-section-heading"><h3>{index}. 清理与补充</h3><span>{maintenanceRun ? outcome(maintenanceRun).label : skipped ? "本轮未执行" : pipeline.maintenanceOperationId ? "原回执尚未取得" : "尚未派发维护"}</span></div>
    {repairFirst && <p className="rf-stage-note">{pipeline.configuration.repairBeforeCleanup
      ? "本轮先处理重登。自动删除前须复查仍为同一 401。是否删除及保留原因请查看逐条清理结果。"
      : "当时设置为重登优先。"}补号前重新检查号池，重登结案本身不代表数量或额度已恢复。</p>}
    {pipeline.maintenanceOperationId && <p className="rf-stage-note">原维护操作 <code>{pipeline.maintenanceOperationId}</code> <CopyButton value={pipeline.maintenanceOperationId}/></p>}
    {maintenanceRun ? <RunExpandedBody run={maintenanceRun} id={id + "-maintenance"} headingId={headingId} clockText={clockText}/>
      : <p className="rf-stage-note">{skipped ? "本轮等待已结束，不会补跑清理与补充。" : repairFirst && repairPending
        ? "重登子任务仍未完整结案，尚未取得本阶段回执。"
        : pipeline.maintenanceCode ? pipelineReasonText(pipeline.maintenanceCode) : "尚未取得本阶段的执行结果。"}</p>}
  </section>;
}

function PipelineExpandedBody({run, id, headingId, clockText}) {
  const {pipeline} = run;
  const {configuration} = pipeline;
  const policy = configuration.policy;
  const current = outcome(run);
  const review = pipeline.needsReview || pipeline.children.some(child => child.needsReview);
  const resolved = pipeline.phase === "resolved" || pipeline.resolvedAt || pipeline.resolution === "finish-waiting";
  const closed = closedPipelineWaiting(pipeline);
  const repairFirst = configuration.repairBeforeCleanup === true || configuration.reloginFirst;
  const phases = repairFirst ? ["repair", "maintain"] : ["maintain", "repair"];
  return <div className="rf-body rf-pipeline-body" id={id} role="region" aria-labelledby={headingId} data-operation-id={run.operationId}>
    <div className="rf-detail-intro"><strong>{current.label}</strong>
      {!closed && <span>{pipelinePhaseLabels[pipeline.phase] || "阶段待核实"}</span>}
      {!closed && run.code && <span>{pipelineReasonText(run.code)}</span>}</div>
    {!Object.hasOwn(pipelinePhaseLabels, pipeline.phase) && <p className="rf-stage-note">未识别的阶段 <code>{codeText(pipeline.phase)}</code>，请核对本轮原记录。</p>}
    {closed ? <p className="rf-stage-note" role="status">{closedWaitingNote}</p>
      : resolved ? <p className="rf-pending-count" role="status">已明确结束本轮等待，原操作结果仍待核实。这不代表重登、上传或删除成功，也不会重新发送原请求。</p>
      : review && <p className="rf-pending-count" role="status">本轮仍有执行或持久化结果待核实。读取历史不会重发重登、上传或删除请求。</p>}
    <dl className="rf-exec-facts" aria-label="本轮时间">
      <div><dt>开始</dt><dd><DiagnosticTime value={run.at}/></dd></div>
      <div><dt>{resolved ? "结束等待" : "结案"}</dt><dd><DiagnosticTime value={pipeline.resolvedAt || run.finishedAt} fallback="尚未结案"/></dd></div>
    </dl>
    <section className="rf-pipeline-policy" aria-label="本轮策略快照">
      <div className="rf-section-heading"><h3>当时的执行设置</h3><span>号池配置版本 {run.policyRevision}</span></div>
      <dl className="rf-diagnostic-facts">
        <div><dt>自动重登</dt><dd>{configuration.autoReloginEnabled ? "开启" : "关闭"}</dd></div>
        <div><dt>执行顺序</dt><dd>{configuration.repairBeforeCleanup ? "先重登，再复查、清理与补号"
          : configuration.reloginFirst ? "重登结案后重新观察并判断补号" : "先清理与补充，再检查重登"}</dd></div>
        <div><dt>补号来源</dt><dd>{sourcePreferences[policy.sourcePreference]}</dd></div>
        <div><dt>重登冷却</dt><dd>{configuration.cooldownMinutes === 0 ? "不限制冷却" : configuration.cooldownMinutes + " 分钟"}</dd></div>
        <div><dt>跳过重登套餐</dt><dd>{configuration.excludedPlanTypes.length ? configuration.excludedPlanTypes.join("、") : "不按套餐跳过"}</dd></div>
        <div><dt>巡检间隔</dt><dd>{policy.intervalMinutes} 分钟，从整轮结案开始计时</dd></div>
        <div><dt>自动补充</dt><dd>{policy.enabled ? "开启" : "关闭"}</dd></div>
        <div><dt>远端自动清理</dt><dd>{policy.cleanupEnabled ? "开启" : "关闭"}</dd></div>
      </dl>
      <details className="rf-diagnostics"><summary><FileText size={14} aria-hidden="true"/><span>当时的补充与清理参数</span><ChevronDown size={14} aria-hidden="true"/></summary>
        <dl className="rf-diagnostic-facts">
          <div><dt>统计来源</dt><dd>{sourceScopes[policy.sourceScope]}</dd></div>
          <div><dt>数量条件</dt><dd>{policy.countEnabled ? "开启" : "关闭"}</dd></div>
          <div><dt>额度条件</dt><dd>{policy.quotaEnabled ? "开启" : "关闭"}</dd></div>
          <div><dt>提前补充</dt><dd>{policy.advanceEnabled ? "开启" : "关闭"}</dd></div>
          {Object.entries(fields).map(([name, [label, unit]]) => <div key={name}><dt>{label}</dt><dd>{amount(policy[name], unit)}</dd></div>)}
          <div><dt>授权刷新</dt><dd>{policy.refreshEnabled ? "允许" : "关闭"}</dd></div>
          <div><dt>上传前复核</dt><dd>{reviewSettingText(policy.preUploadReview)}</dd></div>
          {run.target === "cpa" && <div><dt>CPA 清理条件</dt><dd>{cpaCleanupModeText(policy.cpaCleanupMode)}</dd></div>}
        </dl>
      </details>
    </section>
    <div className="rf-stages" aria-label="整轮执行阶段">{phases.map((phase, index) => phase === "repair"
      ? <PipelineRepair key={phase} pipeline={pipeline} index={index + 1}/>
      : <PipelineMaintenance key={phase} run={run} index={index + 1} repairFirst={repairFirst} id={id} headingId={headingId} clockText={clockText}/>)}</div>
    <details className="rf-diagnostics"><summary><FileText size={14} aria-hidden="true"/><span>本轮编号与配置</span><ChevronDown size={14} aria-hidden="true"/></summary>
      <dl className="rf-diagnostic-facts">
        <div><dt>巡检编号</dt><dd><DiagnosticId value={run.operationId} label="复制巡检编号"/></dd></div>
        <div><dt>连接版本</dt><dd><DiagnosticId value={run.configRevision} label="复制连接版本"/></dd></div>
        <div><dt>补充策略版本</dt><dd>{policy.revision}</dd></div>
        <div><dt>阶段码</dt><dd><code>{codeText(pipeline.phase)}</code></dd></div>
        <div><dt>结果码</dt><dd><code>{codeText(pipeline.code) || "尚未取得"}</code></dd></div>
      </dl>
    </details>
  </div>;
}

// The filter draft belongs to the list. Typing should not recreate thousands
// of receipt rows when the run and the display calendar are unchanged.
export const RunExpandedBody = React.memo(function RunExpandedBody({run, id, headingId, clockText, undatedDeletion, onReviewWaiting, allowLegacyWait}) {
  if (run.action === "pool-inspection") return <PipelineExpandedBody run={run} id={id} headingId={headingId} clockText={clockText}/>;
  const maintenance = run.action === "auto-maintain";
  const manual = run.action === "manual-upload";
  const cleanup = cleanupActions.has(run.action);
  const observe = run.action === "observe";
  const preview = run.action === "preview" ? replenishPreview(run)
    : run.action === "cleanup-preview" ? cleanupPreview(run) : null;
  const running = runInProgress(run);
  const reason = run.code === "verification_pending" && preview?.reason ? preview.reason : runReason(run);
  return <div className="rf-body" id={id} role="region" aria-labelledby={headingId} data-operation-id={run.operationId}>
    <div className={"rf-detail-intro" + (preview ? " rf-preview" : "")}>
      {preview && <strong className="rf-plan-amount">{preview.title}</strong>}
      <span className="rf-reason">
        {run.action === "delete-account" && run.remoteId && <>远端账号 <bdi>#{run.remoteId}</bdi> · </>}
        {accountWaitWarning(run) || (inconsistentCleanup(run) ? cleanupConflictNote : interruptedAccountTransfer(run) ? "账号上传的本地交接未完成。请按原操作编号核对上传回执，勿重复发送。" :
          running ? run.code === "waiting_account" ? reasonText(run.code,run.target) : run.reviewProgress ? reviewProgressText(run.reviewProgress) : "本轮正在运行，结果将自动更新。" : stockShortfallText(run) || reasonText(reason, run.target))}
      </span>
      {undatedDeletion && <span className="rf-pending-count">旧回执缺少完成时间。请按原操作编号核对远端账号，勿重复删除。</span>}
      {observe && run.inspectionCode && <span>库存核对 · {reasonText(run.inspectionCode, run.target)}</span>}
      {preview && Number.isInteger(run.localCandidates) && <span>本轮库存筛选符合条件 {amount(run.localCandidates, "条")}</span>}
      {preview && <span>本次预览未执行{cleanup ? "清理" : "上传"}。</span>}
      {deficitReasons.has(run.trigger) && run.trigger !== reason &&
        <span>触发原因 · {reasonText(run.trigger, run.target)}</span>}
      {(observe || preview) && run.pending > 0 && <span className="rf-pending-count">待核实操作 {amount(run.pending, "条")}</span>}
    </div>
    {onReviewWaiting && canReviewAccountWait(run,allowLegacyWait) && <button type="button" className="secondary-button" onClick={() => onReviewWaiting(run)}>核对本轮补号等待</button>}
    {run.uploadReadback && <section className="rf-upload-section" aria-label="上传结果核对">
      <h3>上传结果核对</h3>
      <p>创建请求已发出，原响应未确认。{run.uploadReadback.code === "remote_binding_confirmed" && !replenishmentNotice(run)?.conflict ? "本轮只读核对已确认保存。"
        : running ? "正在核对原操作。" : "本轮已结束，该条结果仍待核实。"}</p>
      <p>原上传操作 <code>{run.uploadReadback.operationId}</code> · 材料代际 {run.uploadReadback.generation}
        {run.uploadReadback.remoteId && <> · 远端记录 <bdi>{run.uploadReadback.remoteId}</bdi></>}</p>
      {run.uploadReadback.checkedAt && <p>{reasonText(run.uploadReadback.code, run.target)}{run.uploadReadback.httpStatus > 0 && <> · 只读核对 HTTP {run.uploadReadback.httpStatus}</>}
        {" · "}<DiagnosticTime value={run.uploadReadback.checkedAt}/></p>}
    </section>}
    {maintenance && <MaintenanceStages run={run} running={running}/>}
    <AccountSourceAttempts run={run}/>
    <CandidatePlan run={run}/>
    {!maintenance && !cleanup && <CandidateSkips run={run}/>}
    {!maintenance && !cleanup && run.results?.length > 0 && <section className="rf-upload-section" aria-label="本轮上传回执">
      <div className="rf-section-heading"><h3>逐条上传结果</h3><span>{amount(run.results.length, "条")}</span></div>
      <UploadResults run={run}/>
    </section>}
    {cleanup && run.cleanupResults?.length > 0 && <section className="rf-upload-section" aria-label="本轮清理回执">
      <div className="rf-section-heading"><h3>逐条清理结果</h3><span>{amount(run.cleanupResults.length, "条")}</span></div>
      <CleanupResults run={run}/>
    </section>}
    {!maintenance && !observe && !preview && <ExecutionFacts run={run} cleanup={cleanup} manual={manual}/>}
    {!maintenance && <ReceiptChecks run={run}/>}
    {!manual && !cleanup && <AdvanceRun run={run}/>}
    {!manual && <RunObservation run={run} cleanup={cleanup} running={running} clockText={clockText}/>}
    <RunDiagnostics run={run} running={running} cleanup={cleanup}/>
  </div>;
});
