import { AUTHORIZATION_METHOD_PREFERENCE_KEY } from "./authorizationMethod.js";
import { UPLOAD_TARGET_PREFERENCE_KEY } from "./uploadTarget.js";
import { MONITOR_TARGET_PREFERENCE_KEY } from "./monitorTarget.js";

export const POLL_INTERVAL_MS = 900;
export const LUBAN_API_KEY_STORAGE_KEY = "chatgpt-onboarding.luban-api-key";
export const LUBAN_SERVICE_ID_STORAGE_KEY = "chatgpt-onboarding.luban-service-id";
export const SMS_PROVIDER_SETTINGS_KEY = "chatgpt-onboarding.sms-provider-settings-v1";
export const MAIL_REQUEST_SETTINGS_KEY = "chatgpt-onboarding.mail-request-settings-v1";
export const SUB2API_UPLOAD_SETTINGS_KEY = "chatgpt-onboarding.sub2api-upload-settings-v1";
export const DEFAULT_OPENAI_REQUEST_TIMEZONE = "America/Los_Angeles";
export const ACCOUNT_PROXY_STORAGE_KEY = "chatgpt-onboarding.account-proxy-v1";
export const TOTP_WORKFLOW_PREFERENCES_KEY = "tosub2.totp-workflow-preferences-v1";
export const THEME_STORAGE_KEY = "tosub2.console.theme";
export const INVENTORY_TARGET_PREFERENCE_KEY = "tosub2.inventory-target-v1";
export const BROWSER_SECRET_SETTINGS_KEYS = [
  LUBAN_API_KEY_STORAGE_KEY,
  LUBAN_SERVICE_ID_STORAGE_KEY,
  SMS_PROVIDER_SETTINGS_KEY,
  MAIL_REQUEST_SETTINGS_KEY,
  SUB2API_UPLOAD_SETTINGS_KEY,
  ACCOUNT_PROXY_STORAGE_KEY,
];
export const BROWSER_SETTINGS_KEYS = [
  ...BROWSER_SECRET_SETTINGS_KEYS,
  UPLOAD_TARGET_PREFERENCE_KEY,
  MONITOR_TARGET_PREFERENCE_KEY,
  INVENTORY_TARGET_PREFERENCE_KEY,
  TOTP_WORKFLOW_PREFERENCES_KEY,
  AUTHORIZATION_METHOD_PREFERENCE_KEY,
  THEME_STORAGE_KEY,
  "tosub2.relogin-workflow-preferences-v1",
];
export const SMS_PROVIDER_EXTERNAL_LINKS = {
  luban: {
    href: "https://lubansms.com/",
    label: "点击获取 API 密钥",
  },
  smsbower: {
    href: "https://smsbower.app/cabinet/profile",
    label: "点击获取 API 密钥",
  },
};
export const REGION_NAMES = typeof Intl.DisplayNames === "function"
  ? new Intl.DisplayNames(["zh-CN"], { type: "region" })
  : null;

export async function saveDownloadResponse(response, fallbackName, isCurrent = () => true) {
  const blob = await response.blob();
  if (!isCurrent()) return;
  saveDownloadBlob(blob, downloadFilename(response.headers.get("content-disposition")) || fallbackName);
}

export function saveDownloadBlob(blob, filename) {
  const objectUrl = URL.createObjectURL(blob);
  const link = document.createElement("a");
  try {
    link.href = objectUrl;
    link.download = filename;
    link.rel = "noreferrer";
    document.body.append(link);
    link.click();
  } finally {
    link.remove();
    window.setTimeout(() => URL.revokeObjectURL(objectUrl), 1_000);
  }
}

export function downloadFilename(contentDisposition) {
  if (!contentDisposition) return "";
  const encodedMatch = /filename\*\s*=\s*(?:UTF-8'')?([^;]+)/i.exec(contentDisposition);
  const plainMatch = /filename\s*=\s*(?:"([^"]+)"|([^;]+))/i.exec(contentDisposition);
  if (encodedMatch) {
    const raw = encodedMatch[1].trim().replace(/^"|"$/g, "");
    try { return decodeURIComponent(raw).replace(/[\\/]/g, "_"); } catch {}
  }
  return (plainMatch?.[1] || plainMatch?.[2] || "").trim().replace(/[\\/]/g, "_");
}

export function credentialFilename(email) {
  const name = (email || "").trim().toLowerCase().replace(/[<>:"/\\|?*\u0000-\u001f]/g, "_");
  return (name || "credentials") + ".json";
}

export function localTimestamp(date = new Date()) {
  const pad = (value) => String(value).padStart(2, "0");
  return `${date.getFullYear()}${pad(date.getMonth() + 1)}${pad(date.getDate())}-${pad(date.getHours())}${pad(date.getMinutes())}${pad(date.getSeconds())}`;
}

export function formatRelativeMonitorTime(value) {
  const elapsed = Date.now() - new Date(value).getTime();
  if (!Number.isFinite(elapsed) || elapsed < 0) return "刚刚检查";
  if (elapsed < 60_000) return "刚刚检查";
  if (elapsed < 60 * 60_000) return `${Math.floor(elapsed / 60_000)} 分钟前检查`;
  return `${Math.floor(elapsed / (60 * 60_000))} 小时前检查`;
}

export async function apiFetch(token, url, options = {}) {
  const { readOnly = false, ...requestOptions } = options;
  let response;
  try {
    response = await fetch(url, {
      ...requestOptions,
      headers: {
        "content-type": "application/json",
        "x-console-token": token,
        ...(options.headers || {}),
      },
    });
  } catch (cause) {
    if (cause.name === "AbortError") throw cause;
    const mutation = !readOnly && !["GET", "HEAD"].includes((options.method || "GET").toUpperCase());
    const error = new Error(mutation
      ? "请求连接中断，操作结果尚未确认；请先刷新并核实账号状态，避免重复提交"
      : "网络连接中断，暂时无法读取状态");
    error.outcome = mutation ? "unknown" : "read_failed";
    throw error;
  }
  return readResponse(response);
}

export async function readResponse(response) {
  if (response.status === 204 && response.ok) return {};
  let data;
  try {
    data = await response.json();
  } catch {
    const error = new Error(response.ok ? "服务响应格式异常，请刷新状态后确认结果" : `请求失败：HTTP ${response.status}（服务未返回有效 JSON）`);
    error.status = response.status;
    error.outcome = "unknown";
    throw error;
  }
  if (!response.ok) {
    const detail = typeof data?.error === "string" ? data.error : typeof data?.error?.message === "string" ? data.error.message : "";
    const error = new Error(detail || `请求失败：HTTP ${response.status}`);
    error.status = response.status;
    error.data = data;
    throw error;
  }
  if (!data || typeof data !== "object") throw new Error("服务响应格式异常，请刷新状态后确认结果");
  return data;
}

export function shortId(id) {
  return `任务 ${id.slice(0, 8)}`;
}

export function formatDateTime(value) {
  return localDateTime(value);
}

// An Intl formatter captures the default time zone. Share the two possible
// formats within one render only, never across polls or a viewer zone change.
export function createDateTimeFormatter() {
  const formats = Object.create(null);
  return value => localDateTime(value, formats);
}

function localDateTime(value, formats) {
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return "-";
  const now = new Date();
  const isToday = date.getFullYear() === now.getFullYear()
    && date.getMonth() === now.getMonth()
    && date.getDate() === now.getDate();
  if (formats?.[isToday]) return formats[isToday].format(date);
  const formatter = new Intl.DateTimeFormat("zh-CN", {
    ...(isToday ? {} : { month: "2-digit", day: "2-digit" }),
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
    hour12: false,
  });
  if (formats) formats[isToday] = formatter;
  return formatter.format(date);
}

export function operationLabel(type) {
  return ({
    account_import: "导入账号",
    initial_authorization: "首次授权",
    reauthorize: "重新授权",
    relogin: "重新登录并授权",
    automatic_relogin: "号池自动重登并授权",
    resume: "完成本地授权保存",
    setup_2fa: "设置 2FA",
    reset_2fa: "重置 2FA",
    add_password: "添加密码",
    account_update: "更新账号资料",
    proxy_update: "更新代理 IP",
  })[type] || "账号操作";
}

export function countBatchLines(value) {
  return String(value || "").split(/\r?\n/).filter((line) => line.trim()).length;
}

export function parseEmailFilter(value) {
  const lines = String(value || "")
    .split(/\r?\n/)
    .map((line) => line.trim().toLowerCase())
    .filter(Boolean);
  if (!lines.length) throw new Error("请至少输入一个筛选邮箱");
  if (lines.length > 500) throw new Error("一次最多筛选 500 个邮箱");
  lines.forEach((email, index) => {
    if (!/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(email) || email.length > 254) {
      throw new Error(`第 ${index + 1} 行邮箱格式错误`);
    }
  });
  return [...new Set(lines)];
}

export function extractResponseMessage(value) {
  const text = String(value || "").trim();
  const jsonAt = text.indexOf("{");
  if (jsonAt >= 0) {
    try {
      const payload = JSON.parse(text.slice(jsonAt));
      const message = payload?.error?.message || payload?.message;
      if (typeof message === "string" && message.trim()) return message.trim();
    } catch {}
  }
  const match = text.match(/"message"\s*:\s*"((?:\\.|[^"\\])*)"/i);
  if (match) {
    try {
      return JSON.parse(`"${match[1]}"`).trim();
    } catch {
      return match[1].replace(/\\"/g, '"').replace(/\\n/g, "\n").trim();
    }
  }
  return text;
}

export function readLocalSetting(key) {
  try {
    return window.localStorage.getItem(key) || "";
  } catch {
    return "";
  }
}

export function readLocalTextSetting(key) {
  let value = readLocalSetting(key).trim();
  for (let attempt = 0; attempt < 4 && value; attempt += 1) {
    if (!(value.startsWith('"') && value.endsWith('"'))) return value;
    try {
      const decoded = JSON.parse(value);
      if (typeof decoded !== "string") return value;
      value = decoded.trim();
    } catch {
      return value;
    }
  }
  return value;
}

export function readSmsProviderSettings() {
  try {
    const stored = JSON.parse(window.localStorage.getItem(SMS_PROVIDER_SETTINGS_KEY) || "null");
    if (stored && typeof stored === "object" && stored.configs && typeof stored.configs === "object") {
      return stored;
    }
  } catch {}
  return {
    selectedProviderId: "luban",
    configs: {
      luban: {
        apiKey: readLocalSetting(LUBAN_API_KEY_STORAGE_KEY),
        serviceId: readLocalSetting(LUBAN_SERVICE_ID_STORAGE_KEY),
      },
    },
  };
}

export function normalizeMailRequestSettings(value) {
  const stored = value && typeof value === "object" && !Array.isArray(value) ? value : {};
  let headersText = typeof stored.headersText === "string" ? stored.headersText : "";
  if (!headersText && stored.headers && typeof stored.headers === "object" && !Array.isArray(stored.headers)) {
    headersText = JSON.stringify(stored.headers, null, 2);
  }
  return {
    ...stored,
    method: String(stored.method || "GET").toUpperCase() === "POST" ? "POST" : "GET",
    url: typeof stored.url === "string" ? stored.url.trim() : "",
    headersText: headersText.trim() || "{}",
  };
}

export function readMailRequestSettings(value) {
  try {
    const stored = value || JSON.parse(window.localStorage.getItem(MAIL_REQUEST_SETTINGS_KEY) || "null");
    return normalizeMailRequestSettings(stored);
  } catch {
    return normalizeMailRequestSettings({});
  }
}

export function buildMailRequestConfig(settings) {
  const normalized = normalizeMailRequestSettings(settings);
  let headers;
  try {
    headers = JSON.parse(normalized.headersText || "{}");
  } catch {
    throw new Error("请求头必须是有效的 JSON 对象");
  }
  if (!headers || typeof headers !== "object" || Array.isArray(headers)) {
    throw new Error("请求头必须是 JSON 对象，例如 {\"Authorization\":\"Bearer ...\"}");
  }
  if (normalized.method === "POST") {
    try {
      const parsedUrl = new URL(normalized.url);
      if (!["http:", "https:"].includes(parsedUrl.protocol)) throw new Error();
    } catch {
      throw new Error("POST 模式必须填写有效的 HTTP 或 HTTPS 请求 URL");
    }
  }
  return {
    method: normalized.method,
    url: normalized.method === "POST" ? normalized.url : "",
    headers,
  };
}

export function formatMailRequestSummary(settings) {
  try {
    const config = buildMailRequestConfig(settings);
    const headerCount = Object.keys(config.headers).length;
    return `${config.method === "POST" ? "已配置统一 URL · " : ""}${headerCount} 个请求头`;
  } catch {
    return "配置需要检查";
  }
}

export const ACCOUNT_PLAN_OPTIONS = [
  { value: "free", label: "Free" },
  { value: "go", label: "Go" },
  { value: "plus", label: "Plus" },
  { value: "pro", label: "Pro" },
  { value: "prolite", label: "Pro Lite" },
  { value: "business_premium", label: "Business Premium" },
  { value: "team", label: "Team / Business" },
  { value: "enterprise", label: "Enterprise" },
  { value: "edu", label: "Edu" },
  { value: "unknown", label: "未知套餐" },
];

export function normalizeAccountPlan(value) {
  let plan = String(value || "").trim().toLowerCase().replace(/^chatgpt_/, "");
  if (["business", "self_serve_business"].includes(plan)) plan = "team";
  if (["pro-lite", "pro_lite"].includes(plan)) plan = "prolite";
  if (plan === "self_serve_business_prolite") plan = "business_premium";
  if (plan === "education") plan = "edu";
  return ACCOUNT_PLAN_OPTIONS.some((option) => option.value === plan) ? plan : "unknown";
}

export function accountPlanLabel(value) {
  return ACCOUNT_PLAN_OPTIONS.find((option) => option.value === normalizeAccountPlan(value)).label;
}

export function normalizeExcludedPlanTypes(value) {
  const selected = new Set(Array.isArray(value) ? value.flatMap((value) => {
    const raw = String(value || "").trim().toLowerCase();
    const plan = normalizeAccountPlan(raw);
    return plan !== "unknown" || raw === "unknown" ? [plan] : [];
  }) : []);
  return ACCOUNT_PLAN_OPTIONS.filter((option) => selected.has(option.value)).map((option) => option.value);
}

export function withMonitorSettings(settings, monitor) {
  return {
    ...settings,
    monitorEnabled: typeof monitor?.enabled === "boolean" ? monitor.enabled : settings.monitorEnabled,
    excludedPlanTypes: Object.prototype.hasOwnProperty.call(monitor || {}, "excludedPlanTypes")
      ? normalizeExcludedPlanTypes(monitor.excludedPlanTypes)
      : normalizeExcludedPlanTypes(settings.excludedPlanTypes),
    openaiRequestTimezone: Object.prototype.hasOwnProperty.call(monitor || {}, "openaiRequestTimezone")
      ? String(monitor.openaiRequestTimezone || "").trim() || DEFAULT_OPENAI_REQUEST_TIMEZONE
      : String(settings.openaiRequestTimezone || "").trim() || DEFAULT_OPENAI_REQUEST_TIMEZONE,
  };
}

export const sub2ApiKeyHelp = "请到 Sub2API「系统设置 → 安全 → 管理员访问密钥」创建并复制完整的受限管理密钥（adm_sc_）。";
export function isScopedSub2ApiKey(key) {
  return typeof key === "string" && /^adm_sc_[0-9a-f]{24}_[0-9a-f]{64}$/.test(key);
}
export function hasSub2ApiConnection(settings) {
  return Boolean(settings?.baseUrl?.trim() && isScopedSub2ApiKey(settings.adminApiKey));
}

export function normalizeSub2ApiSettings(value) {
  const stored = value && typeof value === "object" && !Array.isArray(value) ? value : {};
  const rawGroupIds = Array.isArray(stored.groupIds)
    ? stored.groupIds
    : String(stored.groupId || "").trim()
      ? [stored.groupId]
      : [];
  return {
    ...stored,
    baseUrl: String(stored.baseUrl || ""),
    adminApiKey: String(stored.adminApiKey || ""),
    groupIds: [...new Set(rawGroupIds.map((id) => String(id).trim()).filter(Boolean))],
    proxyId: String(stored.proxyId || ""),
    concurrency: String(stored.concurrency ?? ""),
    loadFactor: String(stored.loadFactor ?? ""),
    priority: String(stored.priority ?? ""),
    openaiRequestTimezone: String(stored.openaiRequestTimezone || "").trim() || DEFAULT_OPENAI_REQUEST_TIMEZONE,
    modelWhitelist: String(stored.modelWhitelist || ""),
    codexFingerprintMode: ["off", "device", "session", "full"].includes(stored.codexFingerprintMode)
      ? stored.codexFingerprintMode
      : "session",
    monitorEnabled: stored.monitorEnabled === true,
    excludedPlanTypes: normalizeExcludedPlanTypes(stored.excludedPlanTypes),
  };
}

export function readSub2ApiSettings(value) {
  try {
    const stored = value || JSON.parse(window.localStorage.getItem(SUB2API_UPLOAD_SETTINGS_KEY) || "null");
    if (stored && typeof stored === "object") return normalizeSub2ApiSettings(stored);
  } catch {}
  return normalizeSub2ApiSettings({});
}

export function normalizeTotpWorkflowPreferences(value) {
  const stored = value && typeof value === "object" && !Array.isArray(value) ? value : {};
  return {
    logoutAllDevicesAfterTotp: stored.logoutAllDevicesAfterTotp === true,
    reloginAfterTotp: stored.reloginAfterTotp === true,
    uploadAfterTotp: stored.reloginAfterTotp === true && stored.uploadAfterTotp === true,
  };
}

export function readTotpWorkflowPreferences() {
  try {
    return normalizeTotpWorkflowPreferences(JSON.parse(window.localStorage.getItem(TOTP_WORKFLOW_PREFERENCES_KEY) || "null"));
  } catch {
    return normalizeTotpWorkflowPreferences({});
  }
}

export function saveTotpWorkflowPreferences(value) {
  try {
    window.localStorage.setItem(TOTP_WORKFLOW_PREFERENCES_KEY, JSON.stringify(normalizeTotpWorkflowPreferences(value)));
    return true;
  } catch {
    return false;
  }
}

export function formatSub2ApiProxy(proxy) {
  const protocol = String(proxy.protocol || "http").replace(/:\/\/$/, "");
  const host = String(proxy.host || "");
  const port = proxy.port ? `:${proxy.port}` : "";
  const endpoint = host ? `${protocol}://${host}${port}` : "地址未知";
  const ip = String(proxy.ipAddress || "").trim();
  return `${proxy.name || `代理 ${proxy.id}`} | ${endpoint}${ip ? ` | 出口 IP：${ip}` : ""}`;
}

export function withSmsProviderDefaults(definitions, settings) {
  const configs = { ...(settings?.configs || {}) };
  definitions.forEach((provider) => {
    const current = { ...(configs[provider.id] || {}) };
    provider.fields.forEach((field) => {
      if ((current[field.key] == null || typeof current[field.key] === "string" && !current[field.key].trim()) && field.defaultValue) current[field.key] = field.defaultValue;
    });
    configs[provider.id] = current;
  });
  const selectedProviderId = definitions.some((provider) => provider.id === settings?.selectedProviderId)
    ? settings.selectedProviderId
    : definitions[0]?.id || settings?.selectedProviderId || "luban";
  return { ...settings, selectedProviderId, configs };
}

export function resolveSmsProvider(definitions, settings) {
  const normalized = withSmsProviderDefaults(definitions, settings || {});
  const definition = definitions.find((provider) => provider.id === normalized.selectedProviderId) || null;
  const config = definition ? normalized.configs[definition.id] || {} : {};
  const requiredFieldsReady = Boolean(definition) && definition.fields.every((field) => (
    field.required === false || String(config[field.key] || "").trim()
  ));
  const customEntries = definition?.id === "custom" ? inspectCustomSmsEntries(config.entries) : null;
  const ready = requiredFieldsReady && !customEntries?.error;
  const summary = definition?.id === "custom"
    ? (customEntries?.count ? `${customEntries.count} 个号码` : "")
    : definition
    ? definition.fields
      .filter((field) => field.summary || field.summaryKey)
      .map((field) => config[field.summaryKey || field.key])
      .filter(Boolean)
      .join(" / ")
    : "";
  return {
    id: definition?.id || "",
    name: definition?.name || "",
    definition,
    config,
    ready,
    summary,
  };
}

export function inspectCustomSmsEntries(value) {
  const lines = String(value || "").split(/\r?\n/).map((line) => line.trim()).filter(Boolean);
  if (!lines.length) return { count: 0, error: "请粘贴至少一条手机号和接码 API" };
  if (lines.length > 500) return { count: 0, error: "自定义接码一次最多导入 500 条" };
  const phones = new Set();
  for (let index = 0; index < lines.length; index += 1) {
    const delimiterAt = lines[index].indexOf("----");
    if (delimiterAt < 0) return { count: 0, error: `第 ${index + 1} 行格式错误，请使用 手机号----接码API` };
    const phone = lines[index].slice(0, delimiterAt).trim();
    const apiUrl = lines[index].slice(delimiterAt + 4).trim();
    if (!/^\+[1-9]\d{6,14}$/.test(phone)) {
      return { count: 0, error: `第 ${index + 1} 行手机号必须使用 +861871291167 这种国际格式` };
    }
    try {
      const parsed = new URL(apiUrl);
      if (!["http:", "https:"].includes(parsed.protocol)) throw new Error("invalid protocol");
    } catch {
      return { count: 0, error: `第 ${index + 1} 行接码 API 必须是有效的 HTTP 或 HTTPS 地址` };
    }
    phones.add(phone);
  }
  return { count: phones.size, error: "" };
}

export function formatSmsCountryName(option) {
  if (option.iso && REGION_NAMES) {
    try {
      return REGION_NAMES.of(option.iso) || option.title;
    } catch {}
  }
  return option.title || `国家 ${option.country}`;
}

export function formatSmsPriceOption(option) {
  const name = formatSmsCountryName(option);
  return `${name} | 价格 ${option.price} | 库存 ${option.count}`;
}

export function writeLocalJson(key, value) {
  try {
    window.localStorage.setItem(key, JSON.stringify(value));
    return true;
  } catch {
    return false;
  }
}

export function writeLocalTextSetting(key, value) {
  try {
    window.localStorage.setItem(key, String(value || ""));
    return true;
  } catch {
    return false;
  }
}

export function mergeJobs(...groups) {
  const unique = new Map();
  groups.flat().forEach((job) => {
    if (!unique.has(job.id)) unique.set(job.id, job);
  });
  return [...unique.values()];
}
