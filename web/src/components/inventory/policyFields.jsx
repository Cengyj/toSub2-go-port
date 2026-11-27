import React, { useId } from "react";
import { ChevronDown } from "lucide-react";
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

function NumberField({name, policy, onChange, hint, title}) {
  const hintId = useId();
  const [label, unit, min, max] = fields[name];
  return <label className="inventory-rule-number">
    <span>{title || label}</span>
    <span className="inventory-rule-value">
      <input type="number" name={name} inputMode="numeric" aria-label={title || label}
        aria-describedby={hint ? hintId : undefined} required min={min} max={max} step="1"
        value={policy[name] ?? ""} onChange={event => onChange(name, event.target.value)}/>
      <span aria-hidden="true">{unit}</span>
    </span>
    {hint && <small id={hintId}>{hint}</small>}
  </label>;
}

function PolicyToggle({name, title, hint, policy, onChange}) {
  const hintId = useId();
  return <label className="inventory-rule-switch">
    <span className="inventory-rule-copy"><span>{title}</span>{hint && <small id={hintId}>{hint}</small>}</span>
    <span className="totp-option-switch">
      <input type="checkbox" name={name} role="switch" checked={policy[name] === true}
        aria-label={title} aria-describedby={hint ? hintId : undefined} onChange={event => onChange(name, event.target.checked)}/>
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

export function PolicyFields({target, policy, noQuotaReadings, disabled, onChange}) {
  const props = {policy, onChange};
  const scopeHint = useId();
  const isSub2 = target === "sub2api";
  const limitBelowTarget = policy.countEnabled && Number(policy.totalLimit) > 0 && Number(policy.totalLimit) < Number(policy.targetCount);

  return <fieldset className="inventory-rule-fields" disabled={disabled}>
    <legend className="sr-only">触发规则与运行限制</legend>
    <div className="inventory-rule-basics">
      <PolicyToggle {...props} name="enabled" title="启用自动补充" hint="定时检查当前目标。关闭后仍可手动执行。"/>
      <label className="inventory-rule-source">
        <span className="inventory-rule-copy"><span>统计数据来源</span><small id={scopeHint}>
          {isSub2 ? "按已选号池统计 OpenAI OAuth。未选号池时统计未分组记录。" : "筛选参与数量和额度统计的 Codex OAuth 记录。"}
        </small></span>
        <select name="sourceScope" aria-label="统计数据来源" aria-describedby={scopeHint} value={policy.sourceScope || "all"}
          onChange={event => onChange("sourceScope", event.target.value)}>
          {Object.entries(sourceScopes).map(([value, label]) => <option key={value} value={value}>{label}</option>)}
        </select>
      </label>
    </div>

    <section className="inventory-rule-triggers" aria-label="补充触发条件">
      <header><h3>补充触发条件</h3><p>{noQuotaReadings ? "当前连接可按数量判断是否补充。" : "任一已启用条件低于阈值时补充。"}</p></header>
      <div className="inventory-rule-conditions">
        <div className="inventory-rule-condition">
          <PolicyToggle {...props} name="countEnabled" title={isSub2 ? "按可见 OAuth 记录数量补充" : "按正常凭证数量补充"}/>
          <NumberField {...props} name="targetCount" title={isSub2 ? "目标 OAuth 记录数" : undefined}
            hint={isSub2 ? "每条范围内的记录计一次，含停用记录。" : "同一独立身份的正常授权只计一次。"}/>
        </div>
        <div className="inventory-rule-condition">
          <PolicyToggle {...props} name="quotaEnabled" title="按汇总剩余额度补充"/>
          <NumberField {...props} name="thresholdPercent" hint={noQuotaReadings
            ? "已设阈值会保留，取得有效额度后参与判断。"
            : "各独立正常身份的可用额度相加，合计可超过 100%。"}/>
        </div>
      </div>
    </section>

    <MoreSettings title="巡检与补充上限" summary={`每 ${policy.intervalMinutes || "—"} 分钟巡检 · 每轮最多 ${policy.roundLimit || "—"} 条`}>
      <NumberField {...props} name="intervalMinutes" hint="自动补充和自动清理共用此间隔。"/>
      <NumberField {...props} name="cooldownMinutes" hint="从上次派发计时，设为 0 可取消等待。"/>
      <NumberField {...props} name="roundLimit" hint="每轮最多补充 1 至 100 条。"/>
      <NumberField {...props} name="totalLimit" hint="按实例内全部可见记录计算。"/>
    </MoreSettings>
    {limitBelowTarget && <p className="inventory-rule-limit-note" role="status">远端记录总量上限低于数量目标，补充可能提前停止。</p>}

    <MoreSettings title="授权刷新与远端清理" summary={`刷新${policy.refreshEnabled ? "开启" : "关闭"} · 清理${policy.cleanupEnabled ? "开启" : "关闭"}`}>
      <PolicyToggle {...props} name="refreshEnabled" title="允许刷新库存授权" hint="补充时可刷新本地过期授权，保存后再使用。"/>
      <PolicyToggle {...props} name="cleanupEnabled" title="启用本目标的远端自动清理" hint={isSub2
        ? "自动清理需要授权永久失效的证据。账号列表提供管理状态，可在远端清理中选定账号手动删除。"
        : "独立巡检，只清理与本地绑定匹配且已确认无法恢复的记录。"}/>
      <NumberField {...props} name="cleanupLimit" hint="每轮最多清理 1 至 100 条。"/>
    </MoreSettings>
  </fieldset>;
}
