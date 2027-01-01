// ============================================================
// api.js —— 后端桥。Wails 环境用真实绑定；浏览器试驾自动换 mock。
// 视图/内核只经由本模块触达后端。
// ============================================================

import * as App from "../wailsjs/go/main/App.js";
import { ClipboardSetText } from "../wailsjs/runtime/runtime.js";
import { createMockBackend } from "./mock.js";

const isWails = Boolean(window.go?.main?.App || window.runtime);

const BINDING_NAMES = [
  "ApplyUpdateAndRestart",
  "Bootstrap",
  "CancelStorageMigration",
  "CheckForUpdates",
  "CleanupUnavailableGameBackup",
  "CreateGameBackup",
  "DeleteAccount",
  "DeleteGame",
  "DeleteGameBackup",
  "DiscoverSteamGames",
  "DownloadUpdate",
  "ExportAppBackup",
  "GetAppInfo",
  "GetUpdateCheckState",
  "GetGameBackups",
  "GetRAWGGame",
  "ImportAppBackup",
  "IsFirstLaunch",
  "LaunchAndMonitorGame",
  "ListSteamExecutableCandidates",
  "ManageSteamGame",
  "OpenPath",
  "PickFile",
  "PickFolder",
  "PrepareGameLaunch",
  "ReorderGames",
  "RequestDeleteGame",
  "ResolveCoverSource",
  "ResolveSteamSaveDirectoryHint",
  "RestoreFromPrimary",
  "RestoreGameBackup",
  "ResumeStorageMigration",
  "RunSync",
  "RunSyncAll",
  "SaveAccount",
  "SaveGame",
  "SavePreferences",
  "SearchRAWGGames",
  "SearchSteamGridDBGames",
  "SetRecoveryPassword",
  "SwitchStoragePrimary",
  "UnmanageSteamGame",
  "UpdateSidebarNavOrder",
  "UpdateTagOrder",
  "VerifyAccount",
];

const mock = isWails ? null : createMockBackend();

export const api = { isMock: !isWails };

for (const name of BINDING_NAMES) {
  api[name] = isWails
    ? (...args) => App[name](...args)
    : (...args) => mock.call(name, ...args);
}

api.copyText = async (value) => {
  const text = String(value ?? "");
  if (isWails) {
    const copied = await ClipboardSetText(text);
    if (!copied) throw new Error("无法写入系统剪贴板");
    return;
  }
  if (!navigator.clipboard?.writeText) throw new Error("当前浏览器不支持剪贴板写入");
  await navigator.clipboard.writeText(text);
};

/* ---------------- 事件订阅 ---------------- */

api.onEvent = (topic, handler) => {
  if (isWails) {
    // 动态取运行时，避免浏览器环境下模块副作用
    return window.runtime?.EventsOn?.(topic, handler) ?? (() => {});
  }
  return mock.on(topic, handler);
};

/* ---------------- 窗口控制 ---------------- */

api.window = {
  minimise: () => window.runtime?.WindowMinimise?.(),
  async toggleMaximise() {
    const rt = window.runtime;
    if (!await rt?.WindowIsFullscreen?.()) return rt?.WindowToggleMaximise?.();
    rt.WindowUnfullscreen?.();
    // On Windows a maximised window can also match the monitor bounds.
    if (await rt.WindowIsMaximised?.()) rt.WindowUnmaximise?.();
    if (await rt.WindowIsFullscreen?.() && !await rt.WindowIsMaximised?.()) {
      rt.WindowSetSize?.(1500, 960);
      rt.WindowCenter?.();
    }
  },
  async isMaximised() {
    return Boolean(await window.runtime?.WindowIsMaximised?.() || await window.runtime?.WindowIsFullscreen?.());
  },
  hide: () => window.runtime?.WindowHide?.(),
};

/* ---------------- 封面解析（缓存 + 并发去重） ---------------- */

const coverCache = new Map();
const coverInflight = new Map();

api.resolveCover = (ref) => {
  const key = String(ref || "");
  if (!key) return Promise.resolve("");
  if (/^(https?:|data:)/i.test(key)) return Promise.resolve(key);
  if (coverCache.has(key)) return Promise.resolve(coverCache.get(key));
  if (coverInflight.has(key)) return coverInflight.get(key);
  const req = Promise.resolve(api.ResolveCoverSource(key))
    .then((src) => {
      if (src) coverCache.set(key, src);
      coverInflight.delete(key);
      return src || "";
    })
    .catch((err) => {
      coverInflight.delete(key);
      throw err;
    });
  coverInflight.set(key, req);
  return req;
};

api.invalidateCover = (ref) => {
  coverCache.delete(String(ref || ""));
};
