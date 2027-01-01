const GAME_TYPES = new Set(["game", "demo", "unknown", ""]);
const CONFLICT_STRATEGIES = new Set(["manual", "local", "remote"]);

const normalizedType = (item) => String(item?.appType || "").trim().toLowerCase();

function typeVisible(item, showTools) {
  return Boolean(showTools) || !isSteamTool(item);
}

export function isSteamTool(item) {
  return !GAME_TYPES.has(normalizedType(item));
}

const compareName = (left, right) =>
  String(left?.name || "").localeCompare(String(right?.name || ""), "zh-CN", {
    numeric: true,
    sensitivity: "base",
  }) || String(left?.appId || "").localeCompare(String(right?.appId || ""));

export function sortSteamItems(items, sortBy = "name") {
  return (items || [])
    .map((item, index) => ({ item, index }))
    .sort((left, right) => {
      const managementDifference =
        Number(right.item?.managementState === "managed") -
        Number(left.item?.managementState === "managed");
      if (managementDifference) return managementDifference;
      if (sortBy === "size") {
        const sizeDifference = (Number(right.item?.sizeOnDisk) || 0) - (Number(left.item?.sizeOnDisk) || 0);
        if (sizeDifference) return sizeDifference;
      }
      return compareName(left.item, right.item) || left.index - right.index;
    })
    .map(({ item }) => item);
}

export function isGameManagementActive(game) {
  return game?.managementDisabled !== true;
}

export function steamManagedGameNeedsSetup(item, game) {
  if (item?.managementState !== "managed" || !game) return false;
  return !String(game.installPath || "").trim() || !String(game.savePath || "").trim();
}

export function filterSteamItems(
  items,
  { query = "", management = "all", showTools = false, sortBy = "name" } = {},
) {
  const q = String(query).trim().toLocaleLowerCase("zh-CN");
  const filtered = (items || [])
    .filter((item) => typeVisible(item, showTools))
    .filter((item) => {
      if (management === "managed") return item?.managementState === "managed";
      if (management === "unmanaged") return item?.managementState !== "managed";
      return true;
    })
    .filter(
      (item) =>
        !q || String(item?.name || "").toLocaleLowerCase("zh-CN").includes(q),
    );
  return sortSteamItems(filtered, sortBy);
}

export function summarizeSteamItems(items, { showTools = false } = {}) {
  const visible = (items || []).filter((item) => typeVisible(item, showTools));
  return {
    installed: visible.length,
    managed: visible.filter((item) => item?.managementState === "managed").length,
  };
}

export function steamManagementMeta(state) {
  const managed = state === "managed";
  return {
    managed,
    historical: state === "historical",
    badgeLabel: managed ? "已加入" : "未加入",
    badgeIcon: managed ? "check" : "plus",
    badgeTone: managed ? "managed" : "unmanaged",
  };
}

export function validateSteamManageForm(form, enabledAccountIds = []) {
  const enabledAccounts = new Set(enabledAccountIds || []);
  const errors = {};
  const executablePath = String(form?.executablePath || "").trim();
  const savePath = String(form?.savePath || "").trim();
  const storageAccountId = String(form?.storageAccountId || "");
  const conflictStrategy = String(form?.conflictStrategy || "");

  if (!executablePath) errors.executablePath = "请选择启动文件";
  else if (!globalThis.gamesyncLinux && !/\.exe$/i.test(executablePath)) errors.executablePath = "启动文件必须是 .exe 文件";
  if (!savePath) errors.savePath = "请选择存档目录";
  if (form?.syncEnabled && !enabledAccounts.has(storageAccountId)) {
    errors.storageAccountId = "启用同步时请选择有效账号";
  }
  if (!CONFLICT_STRATEGIES.has(conflictStrategy)) errors.conflictStrategy = "请选择冲突策略";
  return errors;
}

export function resolveSteamExecutablePath(currentPath, candidates = []) {
  const current = String(currentPath || "").trim();
  if (current) return current;
  for (const candidate of candidates || []) {
    const path = String(candidate?.path || "").trim();
    if (path) return path;
  }
  return "";
}

export function steamSaveDialogDefault({
  savePath = "",
  hintPath = "",
  defaultSavePath = "",
  installDir = "",
} = {}) {
  return [savePath, hintPath, defaultSavePath, installDir]
    .map((path) => String(path || "").trim())
    .find(Boolean) || "";
}
