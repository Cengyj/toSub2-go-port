import React, { useEffect, useState } from "react";
import { Check, ChevronDown, CircleAlert, Clock3, Hourglass, LoaderCircle, Plus, X } from "lucide-react";
import { browserTimeZone, describeExpiration, expirationInputValue } from "../lib/accountExpiration.js";
import { canEditPlanLabels, rotationAfterHours } from "../lib/planLabels.js";
import { DialogFrame } from "./ui.jsx";
import "./plan-labels.css";

function LongTermIcon() {
  return <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2" aria-hidden="true">
    <path d="M12 12C9 8 8 7 6 7a5 5 0 0 0 0 10c2 0 3-1 6-5s4-5 6-5a5 5 0 0 1 0 10c-2 0-3-1-6-5Z" />
  </svg>;
}

function PlanSpark({degraded}) {
  const star = "M0-7.35C1.15-2.65 2.25-1.32 6.85 0 2.25 1.32 1.15 2.65 0 7.35-1.15 2.65-2.25 1.32-6.85 0-2.25-1.32-1.15-2.65 0-7.35Z";
  return <svg className="plan-spark" width="16" height="16" viewBox="0 0 20 20" aria-hidden="true"
    fill="currentColor" stroke="currentColor" strokeLinecap="round" strokeLinejoin="round" data-degraded={degraded}>
    <g transform={degraded ? "translate(7.1 8.2) scale(.9)" : "translate(7.9 11.25)"}>
      <path d={star} strokeWidth="1.05" />
      <path d="M0-7.35C-1.15-2.65-2.25-1.32-6.85 0Q-.6-.55 0 7.35Z" fill="white" opacity=".24" stroke="none" />
    </g>
    {degraded ?
      <path className="spark-arrow" d="M15.25 10.65V18.1M11.8 14.65l3.45 3.45 3.45-3.45" strokeWidth="2.25" fill="none" /> :
      <path className="spark-companion" transform="translate(15.85 4.4) scale(.49)" strokeWidth="1.35" d={star} />}
  </svg>;
}

function recordLabel(subject) {
  if (subject.type !== "credential") return subject.email;
  const workspace = subject.workspace ? "工作区 " + subject.workspace : "编号 " + subject.recordId.slice(0, 8);
  return [subject.email || subject.userId, "纯凭证", workspace].filter(Boolean).join(" · ");
}

function PlanVerification({verification}) {
  const {error, change, current, retry, dismiss, unavailable} = verification;
  const rotation = Object.hasOwn(change, "rotationAt");
  const display = value => rotation ?
    (value ? (expirationInputValue(value) || value).replace("T", " ") : "长效") :
    <span className="plan-icon-status" role="img" title={value ? "降智" : "不降智"} aria-label={value ? "降智" : "不降智"}>
      <PlanSpark degraded={value} />
    </span>;
  return <div className="plan-verification" role="alert">
    <strong>{error}</strong>
    <div>上次提交　{display(rotation ? change.instant ?? change.rotationAt : change.planDegraded)}</div>
    <div>本地记录　{current ? display(rotation ? current.rotationAt : current.planDegraded) : unavailable || "待核对"}</div>
    <div>读取到相同的值仍无法确认已写入磁盘。</div>
    <div className="plan-verification-actions">
      <button type="button" className="text-action" onClick={dismiss}>结束核对</button>
      <button type="button" className="text-action" disabled={!retry} onClick={retry}>按原值重存</button>
    </div>
  </div>;
}

export function PlanLabels({subject, actions, disabled = false}) {
  const label = recordLabel(subject);
  const deadline = expirationInputValue(subject.rotationAt);
  const due = !!deadline && Date.parse(subject.rotationAt) <= Date.now();
  const lifetime = deadline ? "轮转" : "长效";
  const quality = subject.planDegraded ? "降智" : "不降智";
  const locked = disabled || !actions || !!actions.busy || !!actions.verification || !canEditPlanLabels(subject);
  const hint = deadline ? (due ? "已到轮转时间 " : "轮转时间 ") + deadline.replace("T", " ") + "，点击修改或切换为长效" : "长效，点击设置轮转时间";
  return <div className="plan-labels">
    <div className="plan-capsule" role="group" aria-label={label + " 的套餐标记"} data-mode={deadline ? "rotation" : "long"} data-due={due}>
      <button type="button" className="plan-degradation" aria-pressed={subject.planDegraded === true}
        aria-busy={actions?.busy === "planDegraded"} disabled={locked || typeof subject.planDegraded !== "boolean"}
        aria-label={label + " 的降智标记，当前" + quality} title={quality + " · 点击切换"}
        onClick={actions?.onToggle}>
        <PlanSpark degraded={subject.planDegraded} />
      </button>
      <button type="button" className="plan-lifetime" data-rotation-at={subject.rotationAt}
        aria-haspopup="dialog" aria-label={label + "，" + hint} title={label + "\n" + hint} disabled={locked} onClick={actions?.onEdit}>
        {lifetime}
      </button>
    </div>
    {actions?.error && <small role="alert">{actions.error}</small>}
    {actions?.verification && <PlanVerification verification={actions.verification} />}
  </div>;
}

const defaultRotationHours = 5;
const presetHours = [1, 3, defaultRotationHours, 8, 12, 24, 48, 72];
const clockOptions = Array.from({length:60}, (_, i) => String(i).padStart(2, "0"));
const dayNames = ["今天", "明天", "后天"];

function localDay(now, offset) {
  const day = new Date(now);
  day.setDate(day.getDate() + offset);
  return expirationInputValue(day.toISOString()).slice(0, 10);
}

function HourPicker({hours, setHours, invalid}) {
  const count = Number(hours);
  return <div className="rotation-hours">
    <div className="rotation-presets" role="group" aria-label="常用时长">
      {presetHours.map(value => <button key={value} type="button" aria-pressed={count === value} onClick={() => setHours(String(value))}>
        {value} 小时</button>)}
    </div>
    <div className="rotation-custom">
      <label htmlFor="rotation-hours">自定义时长</label>
      <div className="rotation-stepper">
        <button type="button" aria-label="减少一小时" disabled={!Number.isSafeInteger(count) || count <= 1} onClick={() => setHours(String(count - 1))}>
          <svg width="15" height="15" viewBox="0 0 16 16" stroke="currentColor" strokeWidth="1.5" aria-hidden="true"><path d="M2 8h12"/></svg>
        </button>
        <input id="rotation-hours" type="number" inputMode="numeric" required min="1" step="1" value={hours}
          aria-invalid={invalid} aria-describedby={invalid ? "rotation-unit rotation-warning" : "rotation-unit"}
          onChange={event => setHours(event.target.value)} onFocus={event => event.target.select()} />
        <span id="rotation-unit">小时</span>
        <button type="button" aria-label="增加一小时" onClick={() => setHours(String(Number.isSafeInteger(count) && count > 0 ? count + 1 : 1))}>
          <Plus size={15} aria-hidden="true" />
        </button>
      </div>
    </div>
  </div>;
}

function ClockSelect({label, value, limit, onChange}) {
  return <span className="rotation-clock-part">
    <select aria-label={label} value={value} onChange={event => onChange(event.target.value)}>
      {clockOptions.slice(0,limit).map(part => <option key={part}>{part}</option>)}
    </select>
    <ChevronDown size={13} aria-hidden="true" />
  </span>;
}

function clockFields(value) {
  return {date:value.slice(0, 10), hour:value.slice(11, 13), minute:value.slice(14, 16)};
}

function DateTimePicker({days, clock, onPick}) {
  const {date, hour, minute} = clock;
  return <div className="rotation-at">
    <div className="rotation-days" role="group" aria-label="快捷日期">
      {days.map((day, i) => <button type="button" key={day} aria-pressed={date === day} onClick={() => onPick({date:day})}>
        {dayNames[i]} <span>{day.slice(5).replace("-", "/")}</span>
      </button>)}
    </div>
    <div className="rotation-fields">
      <label>日期<input type="date" value={date} max="9999-12-31" required onChange={event => onPick({date:event.target.value})} /></label>
      <div>时间<span className="rotation-clock">
        <ClockSelect label="小时" value={hour} limit={24} onChange={hour => onPick({hour})} />
        <span aria-hidden="true">:</span>
        <ClockSelect label="分钟" value={minute} limit={60} onChange={minute => onPick({minute})} />
      </span></div>
    </div>
  </div>;
}

export function RotationDialog({subject, busy, blocked, error, verification, onReview, onSave, onClose}) {
  const [now, setNow] = useState(Date.now);
  const current = expirationInputValue(subject.rotationAt);
  const [mode, setMode] = useState(current ? "at" : "hours");
  const [draftHours, setHours] = useState(null);
  const hours = draftHours ?? String(defaultRotationHours);
  const [clock, setClock] = useState(() => ({
    ...clockFields(current || expirationInputValue(rotationAfterHours(defaultRotationHours, now))), edited:false,
  }));
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 10000);
    return () => window.clearInterval(timer);
  }, []);
  const timeZone = browserTimeZone();
  const days = dayNames.map((_, i) => localDay(now, i));
  const relative = mode === "hours";
  const localTime = clock.date + "T" + clock.hour + ":" + clock.minute;
  const localDate = relative ? null : new Date(localTime);
  const instant = relative ? rotationAfterHours(hours, now) : Number.isFinite(localDate.getTime()) ? localDate.toISOString() : "";
  const inputValue = expirationInputValue(instant);
  let invalid = "";
  if (relative && !instant) {
    const count = Number(hours);
    invalid = Number.isSafeInteger(count) && count > 0 ? "时长超出日期范围，请减少小时数。" : "请输入大于 0 的整数小时。";
  } else if (!relative && !timeZone) {
    invalid = "无法识别时区，请使用按小时设置。";
  } else if (!relative && (!clock.date || inputValue !== localTime)) {
    invalid = "请选择有效的本地日期和时间。";
  }
  const preview = !invalid && describeExpiration({expiresAt:instant, expiresAtSource:"manual"}, now);
  const dayIndex = days.indexOf(inputValue.slice(0, 10));
  const day = dayIndex < 0 ? "" : dayNames[dayIndex] + " · ";
  const unchanged = !relative && localTime === current;
  function chooseTime() {
    // Let a preset be the starting point for minute-level adjustments. Once
    // edited, each mode keeps its own draft through subsequent switches.
    if (relative && !clock.edited && inputValue && (!current || draftHours !== null)) setClock(clockFields(inputValue));
    setMode("at");
  }
  const submit = event => {
    event.preventDefault();
    if (!busy && !blocked && !verification && !invalid && !unchanged) {
      const submittedAt = Date.now();
      const rotationAt = relative ? rotationAfterHours(hours, submittedAt) : localTime;
      // An empty string is reserved for the explicit switch to long-term.
      if (!rotationAt) { setNow(submittedAt); return; }
      // Keep the previewed instant for receipt checks even if the device
      // changes time zone. Only the original wall time and zone go on the wire.
      onSave({rotationAt, timeZone, instant:relative ? rotationAt : instant});
    }
  };
  return <DialogFrame onClose={onClose} busy={busy}>
    <section className="batch-dialog rotation-dialog" role="dialog" aria-modal="true" aria-labelledby="rotation-title">
      <div className="dialog-header">
        <div className="account-dialog-heading">
          <span className="account-dialog-icon" aria-hidden="true"><Clock3 size={21} /></span>
          <div><h2 id="rotation-title">设置轮转时间</h2>
            <p dir="auto">{recordLabel(subject)}</p>
          </div>
        </div>
        <button type="button" className="icon-button" disabled={busy} onClick={onClose} aria-label="关闭轮转设置"><X size={18} /></button>
      </div>
      <form onSubmit={submit} noValidate>
        <fieldset disabled={busy || !!verification}>
          <div className="rotation-modes" role="group" aria-label="轮转时间设置方式">
            <button type="button" aria-pressed={relative} onClick={() => setMode("hours")}><Hourglass size={15} aria-hidden="true" />按小时</button>
            <button type="button" aria-pressed={!relative} onClick={chooseTime}><Clock3 size={15} aria-hidden="true" />指定时间</button>
          </div>
          {relative ? <HourPicker hours={hours} setHours={setHours} invalid={!!invalid} /> :
            <DateTimePicker days={days} clock={clock} onPick={part => setClock(previous => ({...previous, ...part, edited:true}))} />}
        </fieldset>
        {!verification && <div className="rotation-preview" data-expired={preview?.expired} role="status" aria-atomic="true">
          <div><span>预计轮转时间</span><span>{timeZone || "设备本地时间"}</span></div>
          {invalid ? <strong id="rotation-warning">{invalid}</strong> : <div>
            <time dateTime={preview.dateTime}>{preview.label}</time>
            <span>{day}{preview.expired ? "已到轮转时间" : relative ? Number(hours) + " 小时后" : preview.remaining}</span>
          </div>}
        </div>}
        {!verification && !blocked && <p className="rotation-note">{current ? "当前轮转时间 " + current.replace("T"," ") + "。切回长效仅清除轮转提醒。" :
          "轮转仅作本地提醒，不会改变到期时间或自动停用账号。"}</p>}
        {verification ? <PlanVerification verification={verification} /> : error && <div className="dialog-error" role="alert"><CircleAlert size={15} aria-hidden="true" />{error}
          {onReview && <button className="text-action" type="button" disabled={busy} onClick={onReview}>核对最新值</button>}
        </div>}
        <div className="dialog-footer">
          {current && <button type="button" className="rotation-reset text-action" disabled={busy || blocked || !!verification}
            onClick={() => onSave({rotationAt:"", timeZone})}><LongTermIcon />切换为长效</button>}
          <button type="button" className="cancel-button" disabled={busy} onClick={onClose}>取消</button>
          <button type="submit" className="primary-button" disabled={busy || blocked || !!verification || !!invalid || unchanged}>
            {busy ? <LoaderCircle className="spin" size={15} /> : <Check size={15} aria-hidden="true" />}{current ? "保存时间" : "设为轮转"}
          </button>
        </div>
      </form>
    </section>
  </DialogFrame>;
}
