// Count declared account shapes only. The protected importer validates each original file.
const otherSub2Types = new Set(["apikey", "setup-token", "upstream", "gateway", "bedrock", "service_account"]);

function excludedAccount(entry) {
  if (typeof entry?.platform !== "string" || !entry.platform.trim()) return false;
  return otherSub2Types.has(entry.type) || (entry.type === "oauth" && entry.platform !== "openai");
}

function accountFormat(entry, inSub2Envelope) {
  if (!entry || typeof entry !== "object" || Array.isArray(entry)) return "";
  for (const field of ["platform", "provider"]) {
    if (Object.hasOwn(entry, field) && !["openai", "codex"].includes(entry[field])) return "";
  }
  if (entry.type === "codex" && !inSub2Envelope) return "CPA Codex";
  if (entry.type === "oauth" && entry.platform === "openai") return "Sub2API";
  return "";
}

function supportedSub2Envelope(doc) {
  if (Object.hasOwn(doc, "type") || Object.hasOwn(doc, "version")) {
    return doc.type === "sub2api-data" && doc.version === 1;
  }
  // Sub2API's current export omits type/version. This is a shape preview;
  // the server checks timestamps, unique fields and each grant before saving.
  return typeof doc.exported_at === "string" &&
    /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/.test(doc.exported_at) &&
    Number.isFinite(Date.parse(doc.exported_at)) && Array.isArray(doc.proxies);
}

function summarizeDocument(doc) {
  let entries, format;
  let inSub2Envelope = false;
  if (Array.isArray(doc)) {
    entries = doc;
    format = "JSON 数组";
  } else if (doc && typeof doc === "object" && Object.hasOwn(doc, "accounts")) {
    if (!supportedSub2Envelope(doc) || !Array.isArray(doc.accounts)) {
      return {reason: "账号文档格式或版本不受支持"};
    }
    entries = doc.accounts;
    format = "Sub2API";
    inSub2Envelope = true;
  } else {
    if (excludedAccount(doc)) return {format: "Sub2API", count: 0, entries: 1};
    format = accountFormat(doc, false);
    return format ? {format, count: 1, entries: 1} : {reason: "未识别到支持的账号格式"};
  }
  let count = 0, unrecognized = 0;
  for (const entry of entries) {
    if (accountFormat(entry, inSub2Envelope)) count++;
    else if (!excludedAccount(entry)) unrecognized++;
  }
  // The importer emits an ordinal even for unsupported and invalid entries.
  // This is the original array length, independent of the account estimate.
  return {format, entries: entries.length, count: count || !unrecognized ? count : null, unrecognized};
}

export function readImportPreview(file, onResult) {
  const reader = new FileReader();
  reader.onload = () => {
    try {
      // Preserve a leading BOM, which the Go importer's strict JSON reader also rejects.
      const text = new TextDecoder("utf-8", {fatal: true, ignoreBOM: true}).decode(reader.result);
      onResult(summarizeDocument(JSON.parse(text)));
    } catch {
      // A parser error can quote a token from the file. Only fixed messages leave this scope.
      onResult({reason: "无效的 UTF-8 JSON"});
    }
  };
  reader.onerror = () => onResult({reason: "无法读取文件内容"});
  try {
    reader.readAsArrayBuffer(file);
  } catch {
    onResult({reason: "无法读取文件内容"});
  }
  return () => {
    reader.onload = reader.onerror = null;
    if (reader.readyState === FileReader.LOADING) reader.abort();
  };
}
