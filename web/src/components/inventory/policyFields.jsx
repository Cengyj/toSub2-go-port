import React, { useId } from "react";
import { ChevronDown } from "lucide-react";
import { sourceScopes } from "../../lib/inventory.js";
import "./policyFields.css";

import { fields, defaultReview, sourcePreferences } from "../../lib/inventoryPolicy.js";
export { fields, defaultReview } from "../../lib/inventoryPolicy.js";

const reviewFields = {count:["额外复核次数", "次", 1, 10], intervalSeconds:["复核间隔", "秒", 1, 60]};

export function reviewPolicyError(policy) {
  const review = policy?.preUploadReview || defaultReview;
  for (const [key, [label, unit, min, max]] of Object.entries(reviewFields)) {
    const value = Number(review[key]);
    if (!Number.isInteger(value) || value < min || value > max) return `${label}须为 ${min} 至 ${max} ${unit}的整数。`;
  }
  if (review.enabled && review.count * review.intervalSeconds * policy.roundLimit > 300) {
    return "额外复核次数 × 复核间隔 × 单轮补充上限须在 300 秒以内。";
  }
  return "";
}

export function advancePolicyError(policy) {
  if (!policy?.advanceEnabled) return "";
  const lifetime = Number(policy.lifetimeMinutes), lead = Number(policy.leadMinutes), percent = Number(policy.advancePercent ?? 50);
  if (!Number.isInteger(lifetime) || lifetime < 1 || lifetime > 5256000) return "请填写上传后预计存活时长，范围为 1 至 5256000 分钟。";
  if (!Number.isInteger(lead) || lead < 1 || lead >= lifetime) return "请填写大于 0 且小于预计存活时长的提前分钟数。";
  if (!Number.isInteger(percent) || percent < 0 || percent > 100) return "提前补充比例须为 0 至 100 的整数。";
  return "";
}

function NumberField({name, policy, onChange, hint, title, disabled, emptyZero, fallback, max:maximum, definition = fields[name]}) {
  const hintId = useId();
  const [label, unit, min, max] = definition;
  const value = policy[name] ?? fallback ?? "";
  return <label className="inventory-rule-number">
    <span>{title || label}</span>
    <span className="inventory-rule-value">
      <input type="number" name={name} inputMode="numeric" aria-label={title || label}
        aria-describedby={hint ? hintId : undefined} required disabled={disabled} min={min} max={maximum ?? max} step="1"
        value={emptyZero && Number(value) === 0 ? "" : value} placeholder={emptyZero ? "自定义" : undefined}
        onChange={event => onChange(name, event.target.value)}/>
      <span aria-hidden="true">{unit}</span>
    </span>
    {hint && <small id={hintId}>{hint}</small>}
  </label>;
}

function PolicyToggle({name, inputName = name, title, caption, hint, policy, onChange, checkedValue = true, uncheckedValue = false}) {
  const hintId = useId();
  return <label className="inventory-rule-switch">
    <span className="inventory-rule-copy"><span>{caption || title}</span>{hint && <small id={hintId}>{hint}</small>}</span>
    <span className="totp-option-switch">
      <input type="checkbox" name={inputName} role="switch" checked={policy[name] === checkedValue}
        aria-label={title} aria-describedby={hint ? hintId : undefined}
        onChange={event => onChange(name, event.target.checked ? checkedValue : uncheckedValue)}/>
      <span aria-hidden="true"/>
    </span>
  </label>;
}

function MoreSettings({title, summary, children}) {
  return <details className="inventory-rule-more" onInvalidCapture={event => { event.currentTarget.open = true; }}>
    <summary><span>{title}</span><small>{summary}</small><ChevronDown size={15} aria-hidden="true"/></summary>
    <div className="inventory-rule-settings">{children}</div>
  </details>;
}

export function PolicyFields({target, policy, noQuotaReadings, disabled, onChange, automation}) {
  const props = {policy, onChange};
  const review = policy.preUploadReview || defaultReview;
  const reviewProps = {policy:review, onChange:(name, value) => onChange("preUploadReview", {...review, [name]:value})};
  const scopeHint = useId();
  const preferenceHint = useId();
  const isSub2 = target === "sub2api";
  const limitBelowTarget = policy.countEnabled && Number(policy.totalLimit) > 0 && Number(policy.totalLimit) < Number(policy.targetCount);
  const advanceLimit = Math.floor(Number(policy.targetCount) * Number(policy.advancePercent ?? 50) / 100);

  const showAdvance = !automation || policy.advanceEnabled;
  const scope = <label className="inventory-rule-source">
    <span className="inventory-rule-copy"><span>统计数据来源</span><small id={scopeHint}>
      {isSub2 ? "未选号池时只统计未分组记录" : "按所选范围统计数量与额度"}
    </small></span>
    <select name="sourceScope" aria-label="统计数据来源" aria-describedby={scopeHint} value={policy.sourceScope || "all"}
      onChange={event => onChange("sourceScope", event.target.value)}>
      {Object.entries(sourceScopes).map(([value, label]) => <option key={value} value={value}>{label}</option>)}
    </select>
  </label>;
  const interval = <NumberField {...props} name="intervalMinutes" hint={automation ? "整轮结束后计时，错过的轮次不补跑" : "统一巡检间隔，从整轮巡检结案时开始计时。自动清理和补充都开启时先清理，再补充。"}/>;
  return <fieldset className="inventory-rule-fields" disabled={disabled}>
    <legend className="sr-only">{automation ? "自动巡检、账号重登与补号规则" : "触发规则与运行限制"}</legend>
    {automation ? React.cloneElement(automation, null, interval) :
      <div className="inventory-rule-section-heading"><h3>自动补号</h3><p>按已启用的条件与运行限制补充当前目标。</p></div>}
    <div className="inventory-rule-basics">
      <PolicyToggle {...props} name="enabled" title="启用自动补充" caption={automation && "自动补号"}
        hint={automation ? "关闭后仍可手动补充" : "总开关开启时按已启用条件定期补充；关闭后仍可手动执行。"}/>
      {!automation && interval}
      <label className="inventory-rule-source">
        <span className="inventory-rule-copy"><span>补号来源优先级</span><small id={preferenceHint}>只使用符合条件的账号或凭证</small></span>
        <select name="sourcePreference" aria-label="补号来源优先级" aria-describedby={preferenceHint} value={policy.sourcePreference || "credentials_first"}
          onChange={event => onChange("sourcePreference", event.target.value)}>
          {Object.entries(sourcePreferences).map(([value, label]) => <option key={value} value={value}>{label}</option>)}
        </select>
      </label>
      {!automation && scope}
    </div>

    <section className="inventory-rule-triggers" aria-label="补充触发条件">
      <header>
        <div><h3>补充触发条件</h3><p>{noQuotaReadings ? "暂无额度读数，其他条件仍可用" : "满足任一已开启的条件即可补充"}</p></div>
        {automation && scope}
      </header>
      <div className="inventory-rule-conditions">
        <div className="inventory-rule-condition">
          <PolicyToggle {...props} name="countEnabled" title={isSub2 ? "按可用 OAuth 账号数量补充" : "按正常凭证数量补充"}/>
          <NumberField {...props} name="targetCount" title={isSub2 ? "目标可用 OAuth 账号数" : undefined}
            hint={isSub2 ? "不计异常、停用及关闭调度的账号" : "同一身份的正常授权只计一次"}/>
        </div>
        <div className="inventory-rule-condition">
          <PolicyToggle {...props} name="quotaEnabled" title="按汇总剩余额度补充"/>
          <NumberField {...props} name="thresholdPercent" hint={noQuotaReadings
            ? "保留阈值，取得读数后再判断"
            : "各账号剩余额度合计，可超过 100%"}/>
        </div>
        <div className="inventory-rule-condition inventory-rule-advance">
          <PolicyToggle {...props} name="advanceEnabled" title="按上传时间提前补充"
            hint="按已确认的上传时间估算，不代表实际到期。"/>
          <div className="inventory-rule-advance-details" hidden={!showAdvance}>
            <div className="inventory-rule-advance-inputs">
              <NumberField {...props} name="lifetimeMinutes" disabled={!policy.advanceEnabled} emptyZero
                hint="自行填写预计存活时长，不使用 token 的到期时间。"/>
              <NumberField {...props} name="leadMinutes" disabled={!policy.advanceEnabled} emptyZero
                max={policy.lifetimeMinutes > 1 ? Number(policy.lifetimeMinutes) - 1 : undefined}
                hint="须小于预计存活时长。没有可靠上传时间的账号跳过此条件。"/>
              <NumberField {...props} name="advancePercent" disabled={!policy.advanceEnabled} fallback={50}
                hint="按目标数量乘以此比例，向下取整。"/>
            </div>
            <p className="inventory-rule-advance-limit" role="status">本批提前补充上限：<strong>{Number.isFinite(advanceLimit) ? Math.max(0, advanceLimit) : "—"}</strong> 条
              {advanceLimit === 0 && "；当前设置不会提前上传。"}</p>
            <p className="inventory-rule-advance-note">首次提前补充时，当前可用且上传时间已知的原账号归为同一批，共享此上限。原账号全部实际失效或确认移除后，新账号可进入下一批；实际数量不足仍按数量条件补足。</p>
          </div>
        </div>
      </div>
    </section>

    <MoreSettings title="补充上限与上传前复核" summary={`每轮最多 ${policy.roundLimit || "—"} 条 · 上传前复核${review.enabled ? "开启" : "关闭"}`}>
      <NumberField {...props} name="cooldownMinutes" hint="从上次派发计时，设为 0 可取消等待。"/>
      <NumberField {...props} name="roundLimit" hint="每轮最多补充 1 至 100 条。"/>
      <NumberField {...props} name="totalLimit" hint="按实例内全部可见记录计算。"/>
      <PolicyToggle {...reviewProps} name="enabled" inputName="preUploadReviewEnabled" title="上传前复核" hint="按策略补充时，每条上传前都等待并重新读取号池。"/>
      {Object.entries(reviewFields).map(([name, definition]) =>
        <NumberField key={name} {...reviewProps} name={name} definition={definition} disabled={!review.enabled}/>)}
      <p className="inventory-rule-advance-note">复核次数为初判后的额外次数，每条上传分别完成。次数 × 间隔 × 单轮补充上限最多 300 秒；关闭时仍保留发送前的最新检查。预览立即返回，不等待、不领取材料。</p>
    </MoreSettings>
    {limitBelowTarget && <p className="inventory-rule-limit-note" role="status">远端记录总量上限低于数量目标，补充可能提前停止。</p>}

    <MoreSettings title="授权刷新与远端清理" summary={`刷新${policy.refreshEnabled ? "开启" : "关闭"} · 清理${policy.cleanupEnabled ? "开启" : "关闭"}`}>
      <PolicyToggle {...props} name="refreshEnabled" title="允许刷新库存授权" hint="补充时可刷新本地过期授权，保存后再使用。"/>
      <PolicyToggle {...props} name="cleanupEnabled" title="启用本目标的远端自动清理" hint={isSub2
        ? "自动清理账号级 HTTP 401、402、403 或 429。429 仅清理已确认账号额度耗尽的记录，保留普通限流。同时开启自动重登时，401 须满足本轮登录被明确拒绝并结案，或确认本地既无账号也无纯凭证且归属无冲突。删除前须复查仍为同一 401。选择“不限来源”也可能删除外部导入的账号。"
        : "按所选规则清理本库存上传且绑定一致的 CPA 文件。关闭后仍可预览清理计划。"}/>
      {!isSub2 && <PolicyToggle {...props} name="cpaCleanupMode" title="按上游 HTTP 异常清理"
        checkedValue="upstream_status" uncheckedValue="terminal"
        hint="开启后，巡检和删除前复查确认同一代凭证返回相同的 401、402、403 或 429 时删除。429 还须确认账号额度耗尽，临时限流不删除。关闭时仅清理当前返回 401 且已确认续期永久失败的凭证。"/>}
      {isSub2 && <p>按已保存的号池和来源范围清理，无需逐条选择。删除会移除账号在所有号池中的记录，本地凭证材料保留。</p>}
      <NumberField {...props} name="cleanupLimit" hint="每轮最多清理 1 至 100 条。"/>
    </MoreSettings>
  </fieldset>;
}
