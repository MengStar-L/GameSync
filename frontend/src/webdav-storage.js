export const DEFAULT_WEBDAV_ROOT = "GameSync";

const requiredFields = [
  ["webdavUrl", "服务器地址"],
  ["webdavUsername", "用户名"],
  ["webdavPassword", "密码"],
];

const trimmed = (value) => String(value ?? "").trim();

function normalizedUrl(value) {
  const raw = trimmed(value);
  if (!raw) return "";
  try {
    const url = new URL(raw);
    url.protocol = url.protocol.toLowerCase();
    if (!["http:", "https:"].includes(url.protocol) || !url.hostname) return "";
    url.hostname = url.hostname.toLowerCase();
    url.username = "";
    url.password = "";
    url.hash = "";
    url.search = "";
    const pathParts = [];
    for (const part of url.pathname.split("/")) {
      if (!part || part === ".") continue;
      if (part === "..") pathParts.pop();
      else pathParts.push(part);
    }
    url.pathname = pathParts.length ? `/${pathParts.join("/")}` : "/";
    return url.toString().replace(/\/$/, "");
  } catch {
    return raw.replace(/\/+$/, "");
  }
}

function normalizedRoot(value) {
  const parts = trimmed(value || DEFAULT_WEBDAV_ROOT).replaceAll("\\", "/").split("/");
  const clean = [];
  for (const part of parts) {
    if (!part || part === ".") continue;
    if (part === "..") clean.pop();
    else clean.push(part);
  }
  return clean.join("/") || DEFAULT_WEBDAV_ROOT;
}

export function webdavAccountPayload(source = {}, patch = {}) {
  const value = { ...source, ...patch };
  return {
    id: trimmed(value.id),
    name: trimmed(value.name),
    webdavUrl: trimmed(value.webdavUrl),
    webdavUsername: trimmed(value.webdavUsername),
    webdavPassword: String(value.webdavPassword ?? ""),
    webdavRoot: normalizedRoot(value.webdavRoot),
    enabled: value.enabled !== false,
  };
}

export function firstMissingWebdavField(account) {
  return requiredFields.find(([key]) => !trimmed(account?.[key])) || null;
}

export function webdavNamespaceKey(account) {
  const url = normalizedUrl(account?.webdavUrl);
  const username = trimmed(account?.webdavUsername);
  if (!url || !username) return "";
  return [
    url,
    normalizedRoot(account?.webdavRoot),
    username,
  ].join("\n");
}

export function sameWebdavNamespace(left, right) {
  const leftKey = webdavNamespaceKey(left);
  return Boolean(leftKey) && leftKey === webdavNamespaceKey(right);
}

function webdavAccountRetired(account, tombstones) {
  const accountId = trimmed(account?.id);
  const deletedAt = accountId ? tombstones?.accounts?.[accountId] : "";
  const deletedAtMs = Date.parse(deletedAt);
  if (!deletedAt || !Number.isFinite(deletedAtMs) || /^0*1-01-01T/.test(String(deletedAt))) return false;
  const updatedAtMs = Date.parse(account?.catalogUpdatedAt);
  return !Number.isFinite(updatedAtMs) || updatedAtMs <= deletedAtMs;
}

export function webdavMigrationCandidates(accounts, current, tombstones = {}) {
  return (Array.isArray(accounts) ? accounts : []).filter(
    (account) => account?.id !== current?.id &&
      !sameWebdavNamespace(account, current) &&
      !webdavAccountRetired(account, tombstones),
  );
}

const committedMigrationPhases = new Set(["source_committed", "local_committed"]);
const recoverableMigrationStatuses = new Set([
  "paused",
  "retryable",
  "awaiting_credentials",
  "target_changed",
  "cancel_pending_cleanup",
  "unavailable_backups",
]);

export function webdavMigrationUnavailableItems(migration) {
  return (Array.isArray(migration?.items) ? migration.items : []).filter(
    (item) => String(item?.status || "").toLowerCase() === "unavailable" && !item?.discarded,
  );
}

export function webdavMigrationResumePayload(transactionId, conflictChoice = "", options = {}) {
  const optionChoice = trimmed(options?.conflictChoice);
  return {
    transactionId: trimmed(transactionId),
    gameId: trimmed(options?.gameId),
    conflictChoice: optionChoice || trimmed(conflictChoice),
    discardUnavailableBackups: Boolean(options?.discardUnavailableBackups),
  };
}

export function webdavMigrationNeedsRecoveryPassword(value) {
  return String(value || "").includes("恢复密码");
}

export function webdavMigrationPresentation(migration) {
  const transactionId = trimmed(migration?.transactionId);
  if (!transactionId) return null;

  const phase = trimmed(migration?.phase).toLowerCase();
  const explicitStatus = trimmed(migration?.status).toLowerCase();
  const conflictGameId = trimmed(migration?.conflictGameId);
  const lastError = trimmed(migration?.lastError || migration?.message);
  const unavailableItems = webdavMigrationUnavailableItems(migration);
  let status = recoverableMigrationStatuses.has(explicitStatus) ? explicitStatus : "retryable";
  if (phase === "cancel_pending_cleanup") status = "cancel_pending_cleanup";
  else if (migration?.targetChanged) status = "target_changed";
  else if (unavailableItems.length) status = "unavailable_backups";
  else if (!recoverableMigrationStatuses.has(explicitStatus)) {
    if (conflictGameId) status = "paused";
    else if (webdavMigrationNeedsRecoveryPassword(lastError)) status = "awaiting_credentials";
  }

  const copy = {
    paused: ["迁移已暂停", "目标连接需要确认后才能继续。", "处理并继续"],
    awaiting_credentials: ["迁移等待恢复密码", "设置恢复密码后，后端会从已保存的进度继续。", "设置密码并继续"],
    target_changed: ["目标连接已发生变化", "目标 WebDAV 在迁移期间发生变化，重新确认后才能继续。", "重新确认并继续"],
    cancel_pending_cleanup: ["取消等待收尾", "目标端临时交接标记尚未清理，程序会自动重试。", "立即重试清理"],
    unavailable_backups: ["存在不可恢复的历史备份", "需要明确保留或丢弃这些记录后才能继续迁移。", "查看并处理"],
    retryable: ["迁移尚未完成", "可以从已保存的进度继续，不会重新复制已校验的数据。", "继续迁移"],
  }[status];

  return {
    transactionId,
    phase,
    status,
    conflictGameId,
    unavailableItems,
    title: copy[0],
    message: lastError || copy[1],
    continueLabel: copy[2],
    canCancel: status !== "cancel_pending_cleanup" && !committedMigrationPhases.has(phase),
  };
}
