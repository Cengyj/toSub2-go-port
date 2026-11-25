import React, { useId } from "react";
import { ChevronDown, Clock3, ShieldCheck } from "lucide-react";
import { sourceScopes } from "../../lib/inventory.js";
import "./policyFields.css";

export const fields = {
  targetCount: ["目标正常数量", "条", 1, 100000],
  thresholdPercent: ["合计剩余额度阈值", "%", 0, 1000000000],
  intervalMinutes: ["巡检间隔", "分钟", 1, 10080],
  cooldownMinutes: ["两轮补充间隔", "分钟", 0, 10080],
  roundLimit: ["单轮补充上限", "条", 1, 100],
  totalLimit: ["远端记录总量上限", "条", 1, 100000],
  cleanupLimit: ["单轮清理上限", "条", 1, 100],
};

function NumberField({name, policy, onChange, hint}) {
  const hintId = useId();
  const [label, unit, min, max] = fields[name];
  return <label className="inventory-rule-number">
    <span className="inventory-rule-copy"><span>{label}</span>{hint && <small id={hintId}>{hint}</small>}</span>
    <span className="inventory-rule-value">
      <input type="number" name={name} inputMode="numeric" aria-label={label} aria-describedby={hint ? hintId : undefined}
        required min={min} max={max} step="1" value={policy[name] ?? ""}
        onChange={event => onChange(name, event.target.value)}/>
      <span aria-hidden="true">{unit}</span>
    </span>
  </label>;
}

function PolicyToggle({name, title, hint, policy, onChange, compact = false}) {
  const hintId = useId();
  return <label className={compact ? "inventory-rule-switch is-compact" : "inventory-rule-switch"}>
    <span className={compact ? "sr-only" : "inventory-rule-copy"}>
      <strong>{title}</strong>{hint && <small id={hintId}>{hint}</small>}
    </span>
    <span className="totp-option-switch">
      <input type="checkbox" name={name} role="switch" checked={policy[name] === true} aria-label={title}
        aria-describedby={hint ? hintId : undefined} onChange={event => onChange(name, event.target.checked)}/>
      <span aria-hidden="true"/>
    </span>
  </label>;
}

export function PolicyFields({target, policy, disabled, onChange}) {
  const props = {policy, onChange};
  const permissions = [policy.refreshEnabled && "刷新", policy.cleanupEnabled && "清理"].filter(Boolean);
  function revealInvalidField(event) {
    const disclosure = event.target.closest("details");
    if (disclosure) disclosure.open = true;
  }
  return <fieldset className="inventory-rule-fields" disabled={disabled} onInvalid={revealInvalidField}>
    <legend className="sr-only">触发规则与运行限制</legend>
    <div className="inventory-rule-editor-main">
      <div className="inventory-rule-automation">
        <PolicyToggle {...props} name="enabled" title="启用自动补充" hint="巡检时，任一已启用的条件不足就补充。"/>
      </div>
      <label className="inventory-rule-source">
        <span>统计数据来源</span>
        <select name="sourceScope" aria-label="统计数据来源" value={policy.sourceScope || "all"}
          onChange={event => onChange("sourceScope", event.target.value)}>
          {Object.entries(sourceScopes).map(([value, label]) => <option key={value} value={value}>{label}</option>)}
        </select>
      </label>
      <div className="inventory-rule-conditions">
        <div className="inventory-rule-condition">
          <NumberField {...props} name="targetCount" hint="补足至设定条数"/>
          <PolicyToggle {...props} name="countEnabled" title="按正常凭证数量补充" compact/>
        </div>
        <div className="inventory-rule-condition">
          <NumberField {...props} name="thresholdPercent" hint="独立凭证的剩余百分比相加"/>
          <PolicyToggle {...props} name="quotaEnabled" title="按汇总剩余额度补充" compact/>
        </div>
      </div>
    </div>
    <div className="inventory-rule-editor-limits">
      <details className="inventory-rule-disclosure">
        <summary><Clock3 size={15} aria-hidden="true"/><span>巡检与运行限制</span>
          {policy.intervalMinutes && <small>每 {policy.intervalMinutes} 分钟</small>}<ChevronDown size={14} aria-hidden="true"/></summary>
        <div className="inventory-rule-limits">
          {["intervalMinutes", "cooldownMinutes", "roundLimit", "totalLimit"].map(name => <NumberField {...props} key={name} name={name}/>)}
        </div>
      </details>
      <details className="inventory-rule-disclosure">
        <summary><ShieldCheck size={15} aria-hidden="true"/><span>授权刷新与清理</span>
          <small>{permissions.length ? "已启用" + permissions.join("、") : "均关闭"}</small><ChevronDown size={14} aria-hidden="true"/></summary>
        <div className="inventory-rule-permissions">
          <PolicyToggle {...props} name="refreshEnabled" title="允许刷新库存授权" hint="仅在需要补充时刷新本地持有的授权。"/>
          <PolicyToggle {...props} name="cleanupEnabled" title="启用本目标的远端自动清理"
            hint={target === "cpa" ? "仅清理已绑定且确认不可恢复的凭证。" : "当前 Sub2API 接口缺少永久失效证据，清理会暂停。"}/>
          <NumberField {...props} name="cleanupLimit"/>
        </div>
      </details>
    </div>
  </fieldset>;
}
