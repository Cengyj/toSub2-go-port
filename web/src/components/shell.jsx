import React, { useEffect, useRef, useState } from "react";
import {
  Activity, Check, CheckCircle2, ChevronDown, ChevronLeft, ChevronRight, CircleAlert, Clock3,
  HardDrive, History, Hourglass, Layers3, LayoutGrid, LoaderCircle,
  MailCheck, Menu, Monitor, Moon, Network, Palette, Pause, PhoneIncoming,
  RefreshCw, Send, Settings2, ShieldCheck, SlidersHorizontal, Sun, Trash2, UsersRound,
} from "lucide-react";
import {
  ACCOUNT_PLAN_OPTIONS, formatDateTime, formatMailRequestSummary,
  hasSub2ApiConnection, normalizeExcludedPlanTypes,
  readLocalTextSetting, writeLocalTextSetting, THEME_STORAGE_KEY,
} from "../lib/console.js";
import { StatCard, useConfirmation } from "./ui.jsx";
import { PlanOptionLabel } from "./PlanBadge.jsx";
import { describeMonitor } from "../lib/jobPresentation.js";
import { describeCPAMonitor } from "../lib/cpaMonitorPresentation.js";
import { MonitorResultNotice } from "./MonitorResultNotice.jsx";
import { ProtectedSettingsNotice } from "./protected-settings.jsx";
import { canResolvePipeline, closedPipelineWaiting, closedWaitingNote, pipelineChildSummary, pipelineReasonText, pipelineStateLabels, pipelinePhaseLabels, pipelineRepairMetrics } from "../lib/poolPipeline.js";
import "./monitor.css";

const themes = [
  { id: "light", label: "暖灰", icon: Sun },
  { id: "white", label: "纯白", icon: LayoutGrid },
  { id: "dark", label: "深色", icon: Moon },
  { id: "auto", label: "跟随系统", icon: Monitor },
];
const pages = [
  { id: "accounts", label: "账号管理", icon: UsersRound },
  { id: "trash", label: "回收站", icon: Trash2 },
  { id: "settings", label: "服务配置", icon: SlidersHorizontal },
  { id: "monitor", label: "号池监控", icon: Activity },
];

export function useTheme() {
  const [theme, setTheme] = useState(() => {
    const value = readLocalTextSetting(THEME_STORAGE_KEY);
    return themes.some((item) => item.id === value) ? value : "light";
  });
  const [error, setError] = useState("");
  useEffect(() => {
    document.documentElement.dataset.theme = theme;
  }, [theme]);
  const selectTheme = (value, persist = true) => {
    if (!themes.some((item) => item.id === value)) return;
    setTheme(value);
    setError(persist && !writeLocalTextSetting(THEME_STORAGE_KEY, value) ? "主题已在本页生效，但浏览器未能保存；刷新后可能恢复原主题。请检查站点存储权限。" : "");
  };
  return [theme, selectTheme, error];
}

export function AppShell({ page, onNavigate, theme, onThemeChange, connected, readFailure = false, total, children, trashAvailable = false, inventoryAvailable = false }) {
  const [collapsed, setCollapsed] = useState(false);
  const [mobileOpen, setMobileOpen] = useState(false);
  const mobileTrigger = useRef(null);
  const sidebar = useRef(null);
  const mainArea = useRef(null);
  const mainContent = useRef(null);
  const skipLink = useRef(null);

  useEffect(() => {
    const mobileViewport = window.matchMedia("(max-width: 768px)");
    const updateViewport = () => { if (!mobileViewport.matches) setMobileOpen(false); };
    mobileViewport.addEventListener("change", updateViewport);
    return () => mobileViewport.removeEventListener("change", updateViewport);
  }, []);

  useEffect(() => {
    if (!mobileOpen) return;
    const background = [mainArea.current, skipLink.current].filter(Boolean);
    const inertBefore = background.map((element) => element.hasAttribute("inert"));
    const overflowBefore = document.body.style.overflow;
    const controls = () => [...(sidebar.current?.querySelectorAll("button:not(:disabled), a[href], [tabindex='0']") || [])]
      .filter((element) => element.getClientRects().length && getComputedStyle(element).visibility !== "hidden");
    const focusNavigation = () => {
      const current = sidebar.current?.querySelector('[aria-current="page"]');
      (current || controls()[0] || sidebar.current)?.focus({ preventScroll: true });
    };

    focusNavigation();
    background.forEach((element) => element.setAttribute("inert", ""));
    document.body.style.overflow = "hidden";
    const keyboard = (event) => {
      if (event.key === "Escape") {
        event.preventDefault();
        setMobileOpen(false);
        return;
      }
      if (event.key !== "Tab") return;
      const items = controls();
      const first = items[0], last = items[items.length - 1];
      if (!first) { event.preventDefault(); return; }
      const inside = sidebar.current?.contains(document.activeElement);
      if (event.shiftKey && (!inside || document.activeElement === first)) {
        event.preventDefault();
        last.focus();
      } else if (!event.shiftKey && (!inside || document.activeElement === last)) {
        event.preventDefault();
        first.focus();
      }
    };
    document.addEventListener("keydown", keyboard);
    return () => {
      document.removeEventListener("keydown", keyboard);
      background.forEach((element, index) => {
        if (!inertBefore[index]) element.removeAttribute("inert");
      });
      document.body.style.overflow = overflowBefore;
      if (mobileTrigger.current?.getClientRects().length) mobileTrigger.current.focus({ preventScroll: true });
      else if (sidebar.current?.isConnected) focusNavigation();
    };
  }, [mobileOpen]);

  function skipToContent(event) {
    event.preventDefault();
    mainContent.current?.focus();
    mainContent.current?.scrollIntoView({ block: "start" });
  }

  return (
    <div className={`app-shell ${collapsed ? "sidebar-collapsed" : ""} ${mobileOpen ? "mobile-nav-open" : ""}`}>
      <a ref={skipLink} className="skip-link" href="#main-content" onClick={skipToContent}>跳转到主要内容</a>
      {mobileOpen && (
        <button
          type="button"
          className="sidebar-backdrop"
          aria-label="关闭导航菜单"
          tabIndex={-1}
          onClick={() => setMobileOpen(false)}
        />
      )}
      <aside
        ref={sidebar}
        id="main-navigation"
        className="sidebar"
        aria-label="主导航"
        role={mobileOpen ? "dialog" : undefined}
        aria-modal={mobileOpen ? true : undefined}
        tabIndex={-1}
      >
        <div className="sidebar-brand">
          <div className="brand-mark"><Layers3 size={22} aria-hidden="true" /></div>
          <div className="brand-name"><strong>toSub2</strong><span>ACCOUNT CONSOLE</span></div>
        </div>
        <span className="sidebar-label">工作空间</span>
        <nav className="sidebar-nav">
          {pages.filter(item => item.id !== "trash" || trashAvailable).map(({ id, label, icon: Icon }) => (
            <button
              key={id}
              type="button"
              className={`nav-link ${page === id ? "active" : ""}`}
              aria-current={page === id ? "page" : undefined}
              title={label}
              onClick={() => {
                onNavigate(id);
                setMobileOpen(false);
              }}
            >
              <Icon size={19} aria-hidden="true" /><span>{label}</span>
              {id === "accounts" && <span className="nav-count">{total}</span>}
            </button>
          ))}
        </nav>
        <div className="sidebar-footer">
          <span className="sidebar-label">本地工作空间</span>
          <div className="sidebar-local"><HardDrive size={16} aria-hidden="true" /><span>本地控制台</span></div>
          <p>账号授权与安全管理</p>
        </div>
        <button
          type="button"
          className="sidebar-collapse"
          onClick={() => setCollapsed((value) => !value)}
          aria-label={collapsed ? "展开侧栏" : "收起侧栏"}
          title={collapsed ? "展开侧栏" : "收起侧栏"}
        >
          {collapsed ? <ChevronRight size={16} /> : <ChevronLeft size={16} />}
          <span>{collapsed ? "展开侧栏" : "收起侧栏"}</span>
        </button>
      </aside>
      <div ref={mainArea} className="main-area">
        <header className="topbar">
          <div className="breadcrumb">
            <button
              ref={mobileTrigger}
              type="button"
              className="icon-button mobile-menu-button"
              onClick={() => setMobileOpen((value) => !value)}
              aria-label="切换导航菜单"
              aria-expanded={mobileOpen}
              aria-controls="main-navigation"
            >
              <Menu size={18} aria-hidden="true" />
            </button>
            <span>工作空间</span><ChevronRight size={13} />
            <h1>{pages.find((item) => item.id === page)?.label}</h1>
          </div>
          <div className="header-actions">
            <span className={`connection-status ${connected ? "connected" : "offline"}`}>
              {connected ? "服务已连接" : readFailure ? "读取异常" : "连接中断"}
            </span>
            <label className="theme-select">
              <Palette size={15} aria-hidden="true" />
              <select value={theme} onChange={(event) => onThemeChange(event.target.value)} aria-label="外观主题">
                {themes.map((item) => <option key={item.id} value={item.id}>{item.label}</option>)}
              </select>
            </label>
          </div>
        </header>
        <main ref={mainContent} className={`workspace${page === "accounts" ? " workspace-accounts" : ""}`} id="main-content" tabIndex={-1}>{children}</main>
      </div>
    </div>
  );
}

export function AccountsOverview({ stats, total, accountsIncluded = true, insightsEnabled = false, refreshSummary, refreshError = "", onVerifyRefresh }) {
  const description = refreshSummary?.description || "展示当前账号查询状态；可通过选中刷新或账号详情更新用量。";
  return (
    <section className="accounts-overview" aria-labelledby="account-status-title">
      <div className="accounts-overview-header">
        <div>
          <h2 id="account-status-title">{insightsEnabled ? "账号状态与用量" : "账号状态"}</h2>
          {insightsEnabled && <p role="status">{description}</p>}
        </div>
      </div>
      {insightsEnabled && refreshError && <div className="insight-refresh-warning" role="status"><span>刷新状态暂不可确认：{refreshError}。最近用量仍保留，核对状态不会重新提交查询。</span>{onVerifyRefresh && <button type="button" className="secondary-button" onClick={onVerifyRefresh}>核对刷新状态</button>}</div>}
    <div className="stats-grid" aria-label="账号与任务统计">
      <StatCard icon={UsersRound} label="全部账号" value={total ?? "—"} caption="当前工作空间" />
      <StatCard icon={Activity} label="进行中" value={accountsIncluded ? stats.active || 0 : "—"} caption="正在执行账号操作" tone="active" />
      <StatCard icon={Hourglass} label="排队中" value={accountsIncluded ? stats.queued || 0 : "—"} caption="等待执行账号操作" />
      <StatCard icon={CheckCircle2} label="授权可用" value={accountsIncluded ? stats.available ?? stats.completed ?? 0 : "—"} caption="已保存可下载的授权" tone="success" />
    </div>
    </section>
  );
}

const sections = [
  { id: "overview", label: "配置概览", icon: LayoutGrid },
  { id: "sms", label: "接码平台", icon: PhoneIncoming },
  { id: "mail", label: "邮件 API", icon: MailCheck },
  { id: "sub2api", label: "Sub2API", icon: Send },
  { id: "cpa", label: "CPA", icon: Send },
  { id: "insights", label: "账号查询", icon: Activity },
  { id: "quality", label: "推理探针", icon: Activity },
  { id: "trash", label: "回收站", icon: Trash2 },
  { id: "network", label: "代理网络", icon: Network },
  { id: "appearance", label: "外观与数据", icon: Palette },
];

// A saved value may still be visible during reconciliation. Use the same
// evidence for its badge and the toolbar, without blocking unrelated forms.
function connectionNotice(state) {
  if (!state?.enabled) return "";
  if (state.uncertain) return "保存待核实";
  if (state.conflict) return state.verificationRequired ? "版本已变化" : "请选择版本";
  if (state.verificationRequired) return "配置待核实";
  if (state.readFailed) return "读取失败";
  if (state.repairRequired) return "配置需修复";
  if (state.loading || !state.loaded) return "正在读取";
  if (state.migrationRequired && !state.snapshot?.config) return "仅浏览器";
  return "";
}

function policyNotice(state, needsReadback) {
  if (state?.uncertain || state?.persistenceWarning || state?.persistenceUnconfirmed) return "保存待核实";
  if (needsReadback) return "配置待核实";
  if (state?.settingsReadFailed || state?.settingsError && (state.settingsLoaded === false || !state.settings)) return "读取失败";
  return "";
}

function cpaNotice(state) {
  if (state?.uncertain) return "保存待核实";
  if (state?.conflict) return "版本已变化";
  if (state?.readFailed) return "读取失败";
  if (state?.settings?.error) return "配置待核实";
  if (state?.loading) return "正在读取";
  if (state?.configured && state.settings?.credentialPersistence === "memory_only") return "仅本次运行";
  return "";
}

function overviewNotice(notices) {
  const present = Object.values(notices);
  return ["保存待核实", "应用待核实", "维护待核实", "排空待核实", "版本已变化", "请选择版本", "配置待核实",
    "读取失败", "配置需修复", "待应用", "仅浏览器", "仅本次运行", "正在读取"].find(label => present.includes(label)) || present.find(Boolean);
}

function ConfigurationCard({ icon: Icon, title, description, summary, ready, notice, tone, onOpen }) {
  const confirmed = ready && !notice;
  return (
    <article className={`config-card tone-${tone}`}>
      <div className="config-card-head">
        <div className="config-card-icon"><Icon size={21} aria-hidden="true" /></div>
        <h2>{title}</h2>
        <span className={`config-card-status ${confirmed ? "ready" : "incomplete"}`}>
          {confirmed ? <Check size={12} /> : <CircleAlert size={12} />}
          {notice || (confirmed ? "已配置" : "待配置")}
        </span>
      </div>
      <div className="config-card-body">
        <p>{description}</p>
        <div className="config-summary">{summary}</div>
      </div>
      <div className="config-card-footer">
        <button type="button" className="text-action" onClick={onOpen} aria-label={`管理${title}配置`}>
          管理配置<ChevronRight size={15} />
        </button>
      </div>
    </article>
  );
}

export function ConfigurationPage({
  section, onSectionChange, dirty, saving, sms, mail, sub2api, cpaAvailable = false, cpa,
  proxy, proxyDraft, onProxyDraftChange, onProxySave, theme, onThemeChange,
  onClear, clearDisabled, clearError, children, insights, trashAvailable = false, trash, qualityAvailable = false, quality,
  connections = {}, sub2apiApplyPending, sub2apiVerificationRequired, maintenance,
}) {
  const [proxyError, setProxyError] = useState("");
  const [savedNotice, setSavedNotice] = useState(false);
  const proxyProtection = connections.network;
  const proxyContext = useRef(null);
  proxyContext.current = proxyProtection?.context;
  const notices = {
    sms: connectionNotice(connections.sms),
    mail: connectionNotice(connections.mail),
    network: connectionNotice(connections.network),
    sub2api: connectionNotice(connections.sub2api) || (sub2apiVerificationRequired ? "应用待核实" : sub2apiApplyPending ? "待应用" : ""),
    cpa: cpaAvailable && cpaNotice(cpa),
    insights: policyNotice(insights, insights?.verificationRequired),
    quality: qualityAvailable && policyNotice(quality, quality?.settingsVerificationRequired),
    trash: trashAvailable && policyNotice(trash),
    maintenance: maintenance?.enabled && (maintenance.verificationRequired || maintenance.status?.uncertain || maintenance.error
      ? "维护待核实" : maintenance.status?.drainUnavailable && "排空待核实"),
  };
  const notice = section === "overview" ? overviewNotice(notices) : notices[section];
  const insightSettings = insights?.settings;

  async function saveProxy(event) {
    event.preventDefault();
    const context = proxyContext.current;
    const value = proxyDraft.trim();
    try {
      if (value && !["http:", "https:", "socks5:", "socks5h:"].includes(new URL(value).protocol)) throw new Error();
    } catch {
      setProxyError("请输入有效的 HTTP、HTTPS、SOCKS5 或 SOCKS5H 代理地址。");
      return;
    }
    const saved = await onProxySave(value);
    if (context !== proxyContext.current || proxyProtection?.enabled) return;
    if (!saved) {
      setProxyError("浏览器未能保存代理配置，请检查站点存储权限后重试。现有配置未变更。");
      setSavedNotice(false);
      return;
    }
    setProxyError("");
    setSavedNotice(true);
  }

  return (
    <section className="configuration-page" aria-label="服务配置">
      <div className="page-toolbar configuration-toolbar">
      <nav className="settings-tabs" aria-label="配置分类">
        {sections.filter(item => (item.id !== "trash" || trashAvailable) && (item.id !== "quality" || qualityAvailable) && (item.id !== "cpa" || cpaAvailable)).map(({ icon: Icon, ...item }) => (
          <button
            type="button"
            key={item.id}
            className={section === item.id ? "active" : ""}
            aria-current={section === item.id ? "page" : undefined}
            title={notices[item.id] || undefined}
            disabled={saving}
            onClick={() => onSectionChange(item.id)}
          >
            <Icon size={15} aria-hidden="true" /><span>{item.label}</span>
            {(section === item.id && dirty || notices[item.id]) && <i className="dirty-dot" aria-hidden="true" />}
          </button>
        ))}
      </nav>
        <span className={`configuration-state ${saving ? "saving" : dirty || notice ? "dirty" : "synced"}`} role="status">
          {saving
            ? <LoaderCircle size={14} className="spin" aria-hidden="true" />
            : dirty || notice
              ? <CircleAlert size={14} aria-hidden="true" />
              : <CheckCircle2 size={14} aria-hidden="true" />}
          {saving ? "正在保存…" : notice || (dirty ? "有未保存的更改" : "无待保存更改")}
        </span>
      </div>
      {section === "overview" && (
        <>
          <div className="config-section-title">
            <h2>连接服务</h2>
            <p>配置用于之后发起的账号操作。</p>
          </div>
          <div className="config-grid">
            <ConfigurationCard
              icon={PhoneIncoming}
              tone="sms"
              title="短信接码平台"
              description="配置服务商、号码资源与短信验证码获取方式。"
              summary={sms.name || "尚未选择服务商"}
              ready={sms.ready}
              notice={notices.sms}
              onOpen={() => onSectionChange("sms")}
            />
            <ConfigurationCard
              icon={MailCheck}
              tone="mail"
              title="邮件 API"
              description="通过邮箱接口自动获取登录验证码。"
              summary={`${mail.method} · ${formatMailRequestSummary(mail)}`}
              ready={Boolean(mail.url || mail.headersText !== "{}" || mail.method === "POST")}
              notice={notices.mail}
              onOpen={() => onSectionChange("mail")}
            />
            <ConfigurationCard
              icon={Send}
              tone="sub2api"
              title="Sub2API"
              description="上传授权结果，设置目标号池与账号参数。"
              summary={sub2api.baseUrl || "尚未配置上传目标"}
              ready={hasSub2ApiConnection(sub2api)}
              notice={notices.sub2api}
              onOpen={() => onSectionChange("sub2api")}
            />
            {cpaAvailable && <ConfigurationCard icon={Send} tone="sub2api" title="CPA" description="推送 ChatGPT / Codex 授权到 CLIProxyAPI。" summary={cpa?.loaded ? cpa.settings?.baseUrl || "尚未配置推送目标" : "请读取服务端配置"} ready={Boolean(cpa?.configured)} notice={notices.cpa} onOpen={() => onSectionChange("cpa")} />}
            <ConfigurationCard
              icon={Network}
              tone="network"
              title="代理网络"
              description="为新任务指定出口，支持 HTTP 与 SOCKS 代理。"
              summary={proxy ? "已保存账号代理" : "当前使用本地网络"}
              ready={Boolean(proxy)}
              notice={notices.network}
              onOpen={() => onSectionChange("network")}
            />
            <ConfigurationCard icon={Activity} tone="sub2api" title="账号用量与状态" description="独立查询额度和订阅信息，不触发重新登录。" summary={!insights?.settingsLoaded ? insights?.settingsError ? "配置暂不可读，请进入核对" : "正在读取服务端配置…" : insightSettings?.enabled && insightSettings.automatic ? `自动查询 · 每 ${insightSettings.intervalMinutes} 分钟` : "仅手动查询"} ready={insights?.settingsLoaded} notice={notices.insights} onOpen={() => onSectionChange("insights")} />
            {qualityAvailable && <ConfigurationCard icon={Activity} tone="sub2api" title="推理探针" description="主动发送一道糖果推理题（candy-v1），检测模型表现并设置上传前策略。会消耗额度。" summary={!quality?.settingsLoaded ? quality?.settingsError ? "配置待核实" : "正在读取服务端配置…" : quality.settings.enabled && quality.settings.beforeUpload ? "手动检测和上传前检查" : "仅手动检测"} ready={quality?.settingsLoaded} notice={notices.quality} onOpen={() => onSectionChange("quality")} />}
          </div>
        </>
      )}
      {children}
      {section === "network" && (
        <form className="section-card settings-form" onSubmit={saveProxy}>
          <div className="card-header">
            <h2>账号代理</h2>
            <p>留空时使用本地网络。新配置用于之后发起的账号操作。</p>
          </div>
          <div className="card-body">
            <label className="settings-field">
              <span>代理地址</span>
              <input
                className="input"
                value={proxyDraft}
                onChange={(event) => {
                  onProxyDraftChange(event.target.value);
                  setSavedNotice(false);
                }}
                placeholder="socks5h://用户名:密码@主机:端口"
                autoComplete="off"
                spellCheck="false"
                aria-label="代理 IP 地址"
              />
            </label>
            <p className="dialog-hint">
              支持 http://、https://、socks5:// 和 socks5h://。用户名包含 -sid- 时自动轮换会话编号。
            </p>
            {proxyError && <p className="dialog-error" role="alert">{proxyError}</p>}
            <ProtectedSettingsNotice state={proxyProtection} />
            {savedNotice && (
              <p className="provider-ready" role="status"><Check size={14} />代理配置已保存</p>
            )}
          </div>
          <div className="dialog-footer">
            <button
              type="button"
              className="cancel-button"
              disabled={proxyDraft === proxy || proxyProtection?.saving}
              onClick={() => {
                onProxyDraftChange(proxy);
                setProxyError("");
              }}
            >
              放弃更改
            </button>
            <button type="submit" className="primary-button" disabled={proxyProtection?.enabled ? !proxyProtection.canSave || proxyDraft === proxy && !proxyProtection.migrationRequired && !proxyProtection.conflict : proxyDraft === proxy}>
              <Check size={15} />保存配置
            </button>
          </div>
        </form>
      )}
      {section === "appearance" && (
        <div className="settings-stack">
          <section className="section-card">
            <div className="card-header">
              <h2>界面外观</h2>
              <p>主题偏好保存在当前浏览器，切换后立即生效。</p>
            </div>
            <div className="card-body theme-options">
              {themes.map(({ icon: Icon, ...item }) => (
                <button
                  type="button"
                  key={item.id}
                  className={`theme-option ${theme === item.id ? "selected" : ""}`}
                  aria-pressed={theme === item.id}
                  onClick={() => onThemeChange(item.id)}
                >
                  <span className={`theme-preview ${item.id}`} aria-hidden="true"><i /><i /><i /></span>
                  <span><span className="theme-option-label"><Icon size={14} aria-hidden="true" />{item.label}</span>{theme === item.id && <Check size={15} aria-hidden="true" />}</span>
                </button>
              ))}
            </div>
          </section>
          <section className="section-card">
            <div className="card-header">
              <h2>本地配置</h2>
              <p>{proxyProtection?.enabled ? "清除当前浏览器的主题和账号操作偏好。服务端配置、任务和凭据，以及尚未迁移的浏览器秘密均会保留。" : "清除当前浏览器保存的接码平台、邮件 API、Sub2API、代理、主题和账号操作偏好。服务端任务与凭据需通过本地服务清理。"}</p>
            </div>
            <div className="card-body">
              <button type="button" className="secondary-button danger-outline" onClick={onClear} disabled={clearDisabled}>
                <Trash2 size={16} />{proxyProtection?.enabled ? "清除浏览器偏好" : "清除本机网页配置"}
              </button>
              {clearError && <p className="dialog-error" role="alert">{clearError}</p>}
            </div>
          </section>
        </div>
      )}
    </section>
  );
}

function MonitorAutomationFields({target, policy, status, children}) {
  const draft = policy.draft;
  const repairCapability = status?.repairCapabilities?.[target];
  const capability = repairCapability?.code || status?.targets?.[target]?.repairCapability || (status?.pipeline?.target === target ? status.pipeline.repairCapability : "");
  const unsupported = repairCapability?.supported === false || (!repairCapability && capability === "unsupported_scoped_identity");
  const excludedPlans = normalizeExcludedPlanTypes(draft.excludedPlanTypes);
  const edit = (name,value) => policy.setDraft(current => ({...current,[name]:value}));
  return <div className="monitor-automation-fields">
    <section className="monitor-schedule" aria-label="自动巡检">
      <label className="monitor-auto-toggle">
        <span className="monitor-toggle-copy"><strong>自动巡检</strong><small>仅对已应用的目标生效</small></span>
        <span className="totp-option-switch">
          <input type="checkbox" role="switch" aria-label="自动巡检总开关" name="pool-monitor-enabled" checked={Boolean(draft.enabled)}
            disabled={!status?.targets?.[target]?.configured && !draft.enabled} onChange={event => edit("enabled",event.target.checked)}/>
          <span aria-hidden="true"/>
        </span>
      </label>
      {children}
    </section>
    <section className="monitor-relogin" aria-label="账号自动重登">
      <label className="monitor-auto-toggle">
        <span className="monitor-toggle-copy"><strong>账号自动重登</strong><small>仅限可登录账号，纯凭证不参与</small></span>
        <span className="totp-option-switch">
          <input type="checkbox" role="switch" aria-label="启用自动重登" name="autoReloginEnabled" checked={draft.autoReloginEnabled}
            disabled={unsupported && !draft.autoReloginEnabled} onChange={event => edit("autoReloginEnabled",event.target.checked)}/>
          <span aria-hidden="true"/>
        </span>
      </label>
      {unsupported && <p className="monitor-capability-note" role="status"><CircleAlert size={15} aria-hidden="true"/>
        {repairCapability?.reason || "当前服务端未开放此目标的自动重登，请核对服务版本。"}
      </p>}
      {!unsupported && target === "sub2api" && <p className="monitor-capability-note" role="status"><CircleAlert size={15} aria-hidden="true"/>
        {repairCapability?.reason || "逐个核实账号的 401 错误和 OAuth 身份后重登，仅回写原账号；资料不足的账号跳过。"}
      </p>}
      <details className="inventory-rule-more monitor-relogin-options" onInvalidCapture={event => {event.currentTarget.open = true;}}>
        <summary><span>重登条件</span><small>冷却 {draft.cooldownMinutes || "—"} 分钟 · 排除 {excludedPlans.length} 类套餐</small><ChevronDown size={15} aria-hidden="true"/></summary>
        <div className="monitor-relogin-settings">
          <label className="inventory-rule-number"><span>重登冷却</span><span className="inventory-rule-value">
            <input type="number" name="pool-monitor-cooldown" aria-label="重登冷却（分钟）" min="0" max="1440" step="1" required value={draft.cooldownMinutes}
              onChange={event => edit("cooldownMinutes",event.target.value)}/><span aria-hidden="true">分钟</span>
          </span><small>同一账号从本次重登和回传结束后计时。0 表示不限制冷却，任务进行中仍不会重复派发。</small></label>
          <fieldset className="monitor-plan-picker" aria-labelledby="monitor-plan-title" aria-describedby="monitor-plan-help">
            <legend id="monitor-plan-title">自动重登排除套餐</legend>
            <div className="monitor-plan-toolbar"><span>{excludedPlans.length ? `已排除 ${excludedPlans.length} 类套餐` : "未选择，不排除任何套餐"}</span>
              <button type="button" disabled={!excludedPlans.length} onClick={() => edit("excludedPlanTypes",[])}>清空</button></div>
            <div className="monitor-plan-options">
              {ACCOUNT_PLAN_OPTIONS.map(plan => <label className="monitor-plan-option" key={plan.value}>
                <input type="checkbox" aria-label={plan.label} checked={excludedPlans.includes(plan.value)} onChange={event => edit("excludedPlanTypes",event.target.checked
                  ? [...excludedPlans,plan.value] : excludedPlans.filter(value => value !== plan.value))}/>
                <PlanOptionLabel value={plan.value}/><span className="monitor-plan-check" aria-hidden="true"><Check size={11}/></span>
              </label>)}
            </div>
            <p className="monitor-field-help" id="monitor-plan-help">本地、远端或新授权中任一已知套餐命中即跳过。未知不等于 Free；不限制手动重登或手动上传。</p>
          </fieldset>
        </div>
      </details>
    </section>
  </div>;
}

function MonitorPipeline({pipeline, target, appliedHere, enabled, loading, unverified, warning, onViewRun, onResolve, resolving, mutationBlocked, onBrowseTarget, summary, children}) {
  const confirm = useConfirmation();
  const current = useRef(null);
  current.current = {pipeline,target};
  useEffect(() => () => {current.current = null;},[]);
  async function finishWaiting(event) {
    const trigger = event.currentTarget;
    const expected = {cycleId:pipeline.cycleId,revision:pipeline.revision,target};
    const accepted = await confirm("结束本轮等待会保留原账号任务、上传回执和待核实记录。不会重试远端操作，也不会把未知结果视为成功。只有后台确认原执行已退出时才能结束；之后的新一轮会重新观察号池。", {
      title:"结束本轮等待",confirmLabel:"保留记录并结束等待",
    });
    const latest = current.current;
    if (!accepted || !trigger.isConnected || trigger.disabled || !latest || latest.target !== expected.target ||
      !canResolvePipeline(latest.pipeline,expected.target) || latest.pipeline.cycleId !== expected.cycleId || latest.pipeline.revision !== expected.revision) return;
    await onResolve?.(expected.cycleId,expected.revision);
  }
  const selected = pipeline?.target === target;
  const recoveryBlocked = pipeline?.reason === "recovery_unconfirmed";
  const legacyFailure = pipeline?.reason === "legacy_check_failed";
  const globalBlocked = Boolean(pipeline && (!pipeline.available || !pipeline.target && pipeline.saveBlocked && !recoveryBlocked));
  const state = selected ? pipeline.state : "idle";
  const active = selected && pipeline.active;
  const inProgress = selected && (active || ["queued", "running", "waiting_input", "finalizing"].includes(state));
  const unknown = unverified || globalBlocked;
  const initialRead = !unknown && loading && !pipeline;
  const closed = selected && closedPipelineWaiting(pipeline);
  const review = selected && !closed && (pipeline.needsReview || state === "attention");
  const {settled,pending,loginFailed,syncFailed,unstarted} = pipelineChildSummary(selected ? pipeline.children : [],closed);
  const attention = unknown || warning || review || recoveryBlocked || legacyFailure || loginFailed > 0 || syncFailed > 0;
  const spinning = !attention && (initialRead || inProgress && state !== "waiting_input");
  const StatusIcon = attention ? CircleAlert : spinning ? LoaderCircle : inProgress ? Hourglass : enabled ? ShieldCheck : Pause;
  const phaseLabel = pipelinePhaseLabels[pipeline?.phase];
  const label = unknown ? "运行状态待核实" : initialRead ? "正在读取"
    : inProgress || review ? [phaseLabel, pipelineStateLabels[state]].filter(Boolean).join(" · ")
    : recoveryBlocked ? "回执待核实" : legacyFailure ? "上次巡检未完成"
    : warning ? "自动任务已暂停" : closed ? "本轮等待已结束" : !appliedHere ? "当前目标未应用" : !enabled ? "自动巡检已暂停"
    : state === "settled" ? "本轮已结案" : "等待下一轮";
  const unavailable = unknown ? "待核实" : initialRead ? "读取中" : "";
  const startTime = selected && pipeline.startedAt ? formatDateTime(pipeline.startedAt) : unavailable || (selected ? "尚未执行" : "暂无本轮数据");
  const endTime = selected && pipeline.finishedAt ? formatDateTime(pipeline.finishedAt) : unavailable || (inProgress ? "等待全部任务结案" : "—");
  const nextTime = unavailable || (warning || recoveryBlocked || review && !pipeline.resolvedAt ? "待核实" : inProgress ? "本轮结案后计时"
    : !enabled ? "未安排" : selected && pipeline.nextInspectionAt ? formatDateTime(pipeline.nextInspectionAt) : "等待调度");
  return <section className="monitor-pipeline" aria-label="自动巡检运行状态">
    <div className="monitor-live-heading"><span className="monitor-live-label">巡检状态</span>
      <span className={`monitor-live-state ${attention ? "warning" : enabled && !inProgress && !initialRead ? "enabled" : ""}`}><StatusIcon size={15} className={spinning ? "spin" : ""} aria-hidden="true"/><strong>{label}</strong></span>
      {selected && pipeline.cycleId && <button type="button" className="text-action" onClick={() => onViewRun?.(pipeline.cycleId,target)}>查看本轮巡检记录<ChevronRight size={13}/></button>}
      {selected && !pipeline.cycleId && pipeline.maintenanceOperationId && <button type="button" className="text-action" onClick={() => onViewRun?.(pipeline.maintenanceOperationId,target)}>查看本轮补号记录<ChevronRight size={13}/></button>}
    </div>
    {summary}
    <dl className="monitor-live-times">
      <div><dt><History size={13} aria-hidden="true"/>本轮开始</dt><dd>{startTime}</dd></div>
      <div><dt><Clock3 size={13} aria-hidden="true"/>结案时间</dt><dd>{endTime}</dd></div>
      <div><dt><Clock3 size={13} aria-hidden="true"/>下次巡检</dt><dd>{nextTime}</dd></div>
    </dl>
    {selected && pipeline.repairSummary && <details className="monitor-repair-summary"><summary>本轮重登筛选：已检查 {pipeline.repairSummary.checked} 项 · 已排队 {pipeline.repairSummary.started} 项<ChevronDown size={13}/></summary>
      <dl className="monitor-repair-metrics">{Object.entries(pipelineRepairMetrics).map(([key,name]) => <div key={key}><dt>{name}</dt><dd>{pipeline.repairSummary[key]}</dd></div>)}</dl>
      <p className="monitor-field-help">排队和筛选统计不代表重登或上传成功，执行结果以逐项结案和原回执为准。</p>
    </details>}
    {selected && pipeline.children.length > 0 && <p className="monitor-pipeline-children">本轮重登：{settled} 项已完整结案。
      {loginFailed > 0 && <>{loginFailed} 项重登失败，未上传。</>}
      {syncFailed > 0 && <>{syncFailed} 项回传失败或未执行。</>}
      {unstarted > 0 && <>{unstarted} 项未执行。</>}
      {pending.length > 0 && <>{pending.length} 项{pending.some(child => child.needsReview || child.state === "attention") ? "仍待核实" : "等待完成"}。</>}
      {pending.some(child => child.state === "waiting_input") && "部分账号等待人工输入，请在账号管理处理。"}</p>}
    {globalBlocked && <p className="monitor-capability-note" role="status"><CircleAlert size={15} aria-hidden="true"/>自动巡检运行记录无法核实，新的自动任务与策略应用已暂停。请检查本地状态后重新读取，原任务与回执保持保留。</p>}
    {(recoveryBlocked || legacyFailure) && <p className="monitor-capability-note" role="status"><CircleAlert size={15} aria-hidden="true"/>{pipelineReasonText(pipeline.reason)}</p>}
    {selected && pipeline.resolvedAt && <p className="monitor-field-help">已于 {formatDateTime(pipeline.resolvedAt)} 结束本轮等待。{closed ? closedWaitingNote : "原待核实结果仍保留，未视为成功。"}</p>}
    {selected && pipeline.saveBlocked && !attention && <p className="monitor-field-help">本轮按已保存策略执行，完整结案后可应用新策略。当前可以浏览目标和编辑草稿。</p>}
    {review && !pipeline.resolvedAt && <p className="monitor-capability-note" role="status"><CircleAlert size={15} aria-hidden="true"/>存在尚未确认的执行或持久化结果，新任务与策略应用已暂停。请核对本轮原操作与上传回执，读取状态不会重试远端写入。</p>}
    {canResolvePipeline(pipeline,target) && <div className="inventory-actions"><button type="button" className="secondary-button"
      disabled={mutationBlocked || resolving} onClick={finishWaiting}>{resolving ? <LoaderCircle className="spin" size={14}/> : <CheckCircle2 size={14}/>}结束本轮等待</button></div>}
    {!selected && pipeline?.target && (pipeline.active || pipeline.saveBlocked && (!recoveryBlocked || pipeline.cycleId && !pipeline.finishedAt)) && <p className="monitor-field-help">{pipeline.target === "cpa" ? "CPA" : "Sub2API"} 有尚未结案的巡检。浏览本目标不会取消原任务。
      <button type="button" className="text-action" disabled={resolving} onClick={() => onBrowseTarget?.(pipeline.target)}>查看原目标状态</button></p>}
    {children}
  </section>;
}

function LegacyMonitorResult({target, snapshot}) {
  if (!snapshot?.lastResult && !snapshot?.lastError) return null;
  const isCPA = target === "cpa";
  const presentation = (isCPA ? describeCPAMonitor : describeMonitor)(snapshot);
  const metrics = isCPA ? [["checked","已检查授权文件"],["started","已排队重登"],["excludedPlan","按套餐跳过"],["cooldown","冷却中"],["busy","正在处理"],["ineligible","不符合重登条件"],["missing","未匹配本地账号"],["failed","入队失败"]]
    : [["checked","已检查异常记录"],["ineligible","身份待核实"],["outsideGroups","号池范围外"],["autoUploadPaused","历史回传暂停"]];
  return <details className="monitor-legacy-result section-card">
    <summary>历史账号巡检摘要<span>{snapshot.lastCheckAt ? formatDateTime(snapshot.lastCheckAt) : "原有最近一次结果"}</span><ChevronDown size={15}/></summary>
    <div className="monitor-record-section"><p className="monitor-field-help">保留整合前的最近一次统计。已排队不代表登录或上传已结案；完整运行记录从统一巡检启用后开始。</p>
      <MonitorResultNotice presentation={presentation.resultPresentation}/>
      {snapshot.lastResult && <div className={`monitor-metrics${isCPA ? " cpa-monitor-metrics" : ""}`} aria-label="历史账号巡检统计">
        {metrics.map(([key,label]) => <div key={key}><strong>{Number(snapshot.lastResult[key] || 0)}</strong><span>{label}</span></div>)}
      </div>}
    </div>
  </details>;
}

export function MonitorPage({target = "sub2api", onTargetChange, status, onCheck, checking, available, loading = false, error = "", notice = "", onRefresh,
  policy = {}, queryOverview, inventorySettings, inventoryHistory, recordRequest, onTabChange}) {
  const [monitorTab,setMonitorTab] = useState("config");
  const tabButtons = useRef({});
  useEffect(() => {onTabChange?.(monitorTab);},[monitorTab,onTabChange]);
  useEffect(() => {
    if (!recordRequest) return;
    const next = recordRequest.view === "config" ? "config" : "records";
    setMonitorTab(next); tabButtons.current[next]?.focus();
  },[recordRequest]);
  const tabs = [{id:"config",label:"策略配置",icon:SlidersHorizontal},{id:"records",label:"巡检记录",icon:History}];
  function handleTabKey(event,current) {
    const index = tabs.findIndex(tab => tab.id === current);
    const nextIndex = event.key === "Home" ? 0 : event.key === "End" ? tabs.length - 1
      : event.key === "ArrowRight" ? (index + 1) % tabs.length : event.key === "ArrowLeft" ? (index + tabs.length - 1) % tabs.length : -1;
    if (nextIndex < 0) return;
    event.preventDefault(); const next = tabs[nextIndex].id; setMonitorTab(next); tabButtons.current[next]?.focus();
  }
  const services = {sub2api:"Sub2API", cpa:"CPA"};
  const targetLabel = services[target];
  const appliedTarget = status?.target;
  const appliedLabel = services[appliedTarget];
  const activeDirty = policy.activeDirty;
  const warning = status?.safety?.warning;
  const appliedHere = appliedTarget === target;
  const runtimeBlocked = Boolean(status?.running || status?.pipeline?.active || status?.pipeline?.saveBlocked);
  const writing = policy.saving || policy.resolving || checking;
  const readWarning = policy.readError && `监控配置读取失败：${policy.readError} 本页已阻止保存策略和发起执行，原草稿与待核实操作编号仍保留。后台可能继续按原已保存规则运行，请重新读取核实。`;
  const alerts = [...new Set([warning,error,policy.error,policy.checkUnavailable].filter(message => message && message !== policy.readError).concat(readWarning || []))];
  const notices = [...new Set([notice,policy.notice].filter(Boolean))];
  const checkDisabled = !available || !policy.loaded || loading || writing || policy.inventoryBusy || activeDirty ||
    policy.uncertain || policy.conflict || policy.repairRequired || policy.readError || policy.checkUnavailable || warning || runtimeBlocked || !appliedHere || !status?.enabled || !status?.configured;
  const otherTarget = target === "cpa" ? "sub2api" : "cpa";
  const otherDraft = policy.targetDrafts?.[otherTarget];
  const unverified = Boolean(!available || policy.readError || policy.uncertain || status?.uncertain || status?.configurationError);
  const draftLabel = !appliedHere && !policy.configurationDirty ? "目标未应用" : "修改未保存";
  const appliedSummary = policy.loaded && appliedLabel ? (unverified ? "上次读取" : "已应用") + "：" + appliedLabel
    : unverified ? "生效目标待核实" : "正在读取生效目标";
  const records = monitorTab === "records";
  const summary = <div className="monitor-view-summary" id="monitor-target-help">
    <span>{appliedSummary}</span>
    {!appliedHere && policy.loaded && !unverified && <span>总开关{status?.enabled ? "开启" : "关闭"}</span>}
    {activeDirty && <p>未应用的草稿，保存后生效。</p>}
    {otherDraft && <p>{services[otherTarget]} 的草稿已保留。</p>}
  </div>;
  const runtime = records ? null : <MonitorPipeline target={target} pipeline={status?.pipeline} appliedHere={appliedHere}
    enabled={appliedHere && status?.enabled && !warning} loading={loading || !policy.loaded} unverified={unverified} warning={warning}
    onViewRun={inventorySettings?.props.onViewRun} onResolve={policy.resolvePipeline} resolving={policy.resolving} onBrowseTarget={onTargetChange}
    mutationBlocked={!available || loading || checking || policy.saving || policy.inventoryBusy || policy.uncertain || Boolean(policy.readError)}
    summary={summary}>
    <div className="monitor-live-actions" role="group" aria-label="巡检操作">
      <button className="secondary-button" type="button" onClick={policy.uncertain || policy.conflict ? policy.verify : onRefresh}
        disabled={!available || loading || writing || policy.inventoryBusy}><RefreshCw className={loading ? "spin" : ""} size={15}/>{policy.uncertain || policy.conflict ? "读取并核实" : "读取状态"}</button>
      <button className="primary-button" type="button" onClick={onCheck} disabled={Boolean(checkDisabled)}>
        {checking ? <LoaderCircle className="spin" size={15}/> : <Activity size={16} aria-hidden="true"/>}执行已保存巡检
      </button>
    </div>
    {notices.map(message => <p className="monitor-field-help" role="status" key={message}>{message}</p>)}
  </MonitorPipeline>;
  return <section className="monitor-page" aria-label="号池监控">
    <header className="monitor-toolbar">
      <div className="monitor-tabs" role="tablist" aria-label="号池监控视图">
        {tabs.map(({id,label,icon:Icon}) => <button key={id} type="button" role="tab" id={`pool-monitor-${id}-tab`} ref={node => {tabButtons.current[id] = node;}}
          aria-controls={`pool-monitor-${id}-panel`} aria-selected={monitorTab === id} aria-label={label} tabIndex={monitorTab === id ? 0 : -1}
          className={monitorTab === id ? "active" : ""} onClick={() => setMonitorTab(id)} onKeyDown={event => handleTabKey(event,id)}>
          <Icon size={15} aria-hidden="true"/><span>{label}</span>
          {id === "config" && activeDirty && <span className="monitor-tab-draft" title={draftLabel} aria-hidden="true"/>}
        </button>)}
      </div>
      <div className="monitor-service">
        <span className="monitor-service-caption" id={records ? "monitor-target-help" : undefined}>
          {records && (unverified || !appliedHere) ? appliedSummary : "目标服务"}
        </span>
        <div className="monitor-selectors" role="radiogroup" aria-label="目标服务" aria-describedby="monitor-target-help">
          {Object.entries(services).map(([value, name]) => <label className="monitor-target-field" key={value}>
            <input type="radio" name="pool-monitor-target" value={value} checked={target === value}
              disabled={writing || policy.inventoryBusy} onChange={() => onTargetChange?.(value)}/>
            <span>{value === "sub2api" ? <Layers3 size={15} aria-hidden="true"/> : <Network size={15} aria-hidden="true"/>}{name}</span>
          </label>)}
        </div>
      </div>
    </header>
    {!available && <p className="dialog-error" role="status">当前服务暂不支持 {targetLabel} 巡检。</p>}
    {alerts.map(message => <p className="dialog-error monitor-warning" role="alert" key={message}><CircleAlert size={16}/>{message}</p>)}
    {records && notices.map(message => <p className="dialog-hint" role="status" key={message}>{message}</p>)}
    <div role="tabpanel" id="pool-monitor-config-panel" aria-labelledby="pool-monitor-config-tab" hidden={records}>
      {inventorySettings ? React.cloneElement(inventorySettings,{active:!records,
        reviewRun:!records && recordRequest?.view === "config" && recordRequest.target === target ? recordRequest : null,controls:<MonitorAutomationFields target={target} policy={policy} status={status}/>},
        runtime) : runtime}
    </div>
    <div role="tabpanel" id="pool-monitor-records-panel" aria-labelledby="pool-monitor-records-tab" hidden={!records}>
      {records && <>
        {(policy.uncertain || policy.conflict || policy.readError || status?.pipeline?.needsReview && status.pipeline.saveBlocked) &&
          <div className="monitor-review-link">
            <button type="button" className="text-action" onClick={() => {setMonitorTab("config"); tabButtons.current.config?.focus();}}>
              前往策略配置核实<ChevronRight size={14} aria-hidden="true"/>
            </button>
          </div>}
        <div className="monitor-record-overview">
          {queryOverview}
          <LegacyMonitorResult target={target} snapshot={status?.targets?.[target]}/>
        </div>
        {inventoryHistory}
      </>}
    </div>
  </section>;
}
