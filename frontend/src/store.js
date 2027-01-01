// ============================================================
// store.js —— 状态容器 + 订阅 + 业务动作。
// 视图只消费 select/actions，不直接触达 api（弹窗流程除外均在此处理）。
// ============================================================

import { api } from "./api.js";
import { toast, confirm, conflictDialog } from "./ui.js";
import { isGameManagementActive } from "./steam-library.js";
import { deriveSyncStatus } from "./sync-state.js";
import { createTaskCoordinator } from "./task-coordinator.js";
import { hasUpdateNotice, mergeUpdateCheckState } from "./update-state.js";
import { webdavMigrationResumePayload } from "./webdav-storage.js";

const state = {
  snapshot: null, // DashboardSnapshot
  runtimeStatus: {}, // { [gameId]: { text, tone: 'playing'|'syncing'|'success'|'warn' } }
  netStatus: { state: "checking", message: "检测中" },
  syncTasks: {},
  updateCheck: { status: "idle", result: null, checkedAt: "" },
  search: "",
  libraryFilter: { kind: "all", tag: "" }, // 'all' | 'fav' | 'tag'
  pendingDeletes: new Set(), // 乐观隐藏中的游戏
  syncingAll: false,
  booted: false,
};

/* ---------------- 订阅（微任务合并） ---------------- */

const subscribers = new Set();
let notifyQueued = false;

function notify() {
  if (notifyQueued) return;
  notifyQueued = true;
  queueMicrotask(() => {
    notifyQueued = false;
    subscribers.forEach((fn) => {
      try {
        fn(state);
      } catch (e) {
        console.error(e);
      }
    });
  });
}

function subscribe(fn) {
  subscribers.add(fn);
  return () => subscribers.delete(fn);
}

const taskCoordinator = createTaskCoordinator({
  onChange(tasks) {
    state.syncTasks = tasks;
    recomputeSyncStatus();
  },
});

/* ---------------- 内部工具 ---------------- */

const appState = () => state.snapshot?.state || {};
const prefs = () => appState().preferences || {};

function applySnapshot(snap) {
  if (!snap) return;
  state.snapshot = snap;
  notify();
}

function applyAppState(appStateNext) {
  if (!state.snapshot || !appStateNext) return;
  const previousMigration = state.snapshot.state?.storageMigration || null;
  state.snapshot = { ...state.snapshot, state: appStateNext };
  reconcileStorageMigrationTask(previousMigration, appStateNext.storageMigration || null);
  notify();
}

function setRuntimeStatus(gameId, status) {
  if (!gameId) return;
  const prev = state.runtimeStatus[gameId];
  // 相同状态不重复通知，避免高频事件反复触发视图刷新
  if (
    status &&
    prev &&
    prev.text === status.text &&
    prev.tone === status.tone &&
    prev.source === status.source &&
    prev.detail === status.detail
  ) return;
  if (!status && !prev) return;
  if (status) state.runtimeStatus[gameId] = status;
  else delete state.runtimeStatus[gameId];
  notify();
}

function applyDerivedNetStatus(netState, message) {
  const prev = state.netStatus;
  const msg = message || "";
  if (prev.state === netState && prev.message === msg) return;
  state.netStatus = { state: netState, message: msg };
  notify();
}

function setUpdateCheckState(payload) {
  state.updateCheck = mergeUpdateCheckState(state.updateCheck, payload);
  notify();
}

function recomputeSyncStatus() {
  const next = deriveSyncStatus({ tasks: state.syncTasks });
  applyDerivedNetStatus(next.state, next.message);
}

function setTaskStatus(id, kind, resourceId, status, message = "", metadata = {}) {
  if (!id) return;
  if (!status) {
    taskCoordinator.clear(id);
    return;
  }
  if (status === "queued" || status === "syncing" || status === "running") {
    taskCoordinator.start({ id, kind, resourceId, status, message });
    return;
  }
  taskCoordinator.settle(id, status, message, { kind, resourceId, ...metadata });
}

function setCatalogSyncStatus(status, message) {
  setTaskStatus("catalog", "catalog", "catalog", status || "checking", message || "");
}

function setBackgroundSyncStatus(status, message) {
  setTaskStatus("background", "background", "background", status || "checking", message || "");
}

function setSaveSyncStatus(gameId, status, message = "", metadata = {}) {
  if (!gameId) return;
  setTaskStatus(`save:${gameId}`, "save", gameId, status, message, metadata);
}

function backupRecordId(record) {
  const filename = String(record?.filename || "").trim();
  if (!filename) return "";
  const deviceId = String(record?.sourceDeviceId || "").trim();
  return `${deviceId || "legacy"}:${filename}`;
}

function setBackupTaskStatus(action, backupId, gameId, status, message = "") {
  if (!backupId) return;
  setTaskStatus(`backup:${action}:${backupId}`, "backup", gameId || backupId, status, message);
}

function setMigrationTaskStatus(status, message = "") {
  setTaskStatus("migration:storage", "migration", "storage", status, message);
}

const ACTIVE_MIGRATION_TASK_STATUSES = new Set(["queued", "syncing", "running"]);

function reconcileStorageMigrationTask(previousMigration, nextMigration) {
  if (nextMigration?.transactionId) {
    const cancelPending = nextMigration.phase === "cancel_pending_cleanup";
    const current = taskCoordinator.get("migration:storage");
    if (cancelPending || !current || !ACTIVE_MIGRATION_TASK_STATUSES.has(current.status)) {
      setMigrationTaskStatus(
        "pending",
        nextMigration.lastError || (cancelPending ? "迁移取消等待收尾" : "WebDAV 迁移等待继续"),
      );
    }
    return;
  }

  // 取消清理会由后端自动重试。持久事务消失即表示收尾成功，不应留下顶栏任务。
  // 普通暂停/可重试迁移仍由显式 Resume/Cancel 的结果结算，不能因无关快照误清除。
  if (previousMigration?.phase === "cancel_pending_cleanup") {
    taskCoordinator.clear("migration:storage");
  }
}

function restorePersistentTasksFromSnapshot(snapshot) {
  const snapshotState = snapshot?.state || {};
  reconcileStorageMigrationTask(null, snapshotState.storageMigration || null);

  for (const game of snapshotState.games || []) {
    for (const record of game.backupRegistry || []) {
      const backupId = backupRecordId(record);
      if (!backupId) continue;
      if (record.status === "pending_upload") {
        setBackupTaskStatus("upload", backupId, game.id, "queued", "备份等待上传");
      } else if (record.status === "upload_failed") {
        setBackupTaskStatus("upload", backupId, game.id, "pending", record.lastError || "备份上传等待重试");
      } else if (record.status === "pending_delete") {
        setBackupTaskStatus("delete", backupId, game.id, "queued", "备份等待删除");
      } else if (record.status === "delete_failed") {
        setBackupTaskStatus("delete", backupId, game.id, "pending", record.lastDeleteError || record.lastError || "备份删除等待重试");
      }
    }
  }
}

function settleStorageMigrationResult(result) {
  const status = String(result?.status || "").toLowerCase();
  if (status === "completed") {
    setMigrationTaskStatus("succeeded", result?.message || "WebDAV 迁移完成");
    window.setTimeout(() => {
      if (taskCoordinator.get("migration:storage")?.status === "succeeded") {
        taskCoordinator.clear("migration:storage");
      }
    }, 3000);
    return;
  }
  if (["paused", "retryable", "target_changed", "unavailable_backups", "cancel_pending_cleanup"].includes(status)) {
    setMigrationTaskStatus("pending", result?.message || "WebDAV 迁移等待处理");
  }
}

function setCoverSyncStatus(payload) {
  const gameId = eventGameId(payload);
  if (!gameId) return;
  const status = payload?.status || "skipped";
  const message = payload?.message || "";
  if (status === "skipped") {
    taskCoordinator.clear(`cover:${gameId}`);
    if (state.runtimeStatus[gameId]?.source === "cover") setRuntimeStatus(gameId, null);
    return;
  }

  setTaskStatus(`cover:${gameId}`, "cover", gameId, status, message);
  if (status === "syncing") {
    setRuntimeStatus(gameId, { text: message || "正在同步游戏封面", tone: "syncing", source: "cover" });
  } else if (status === "pending") {
    setRuntimeStatus(gameId, { text: "封面等待重试", detail: message, tone: "warn", source: "cover" });
  } else if (status === "succeeded") {
    setRuntimeStatus(gameId, { text: message || "封面同步完成", tone: "success", source: "cover" });
    window.setTimeout(() => {
      if (taskCoordinator.get(`cover:${gameId}`)?.status === "succeeded") taskCoordinator.clear(`cover:${gameId}`);
      if (state.runtimeStatus[gameId]?.source === "cover" && state.runtimeStatus[gameId]?.tone === "success") {
        setRuntimeStatus(gameId, null);
      }
    }, 3000);
  }
}

function hasPendingCover(gameId) {
  return taskCoordinator.get(`cover:${gameId}`)?.status === "pending";
}

function restorePendingCoverStatus(gameId) {
  if (!hasPendingCover(gameId)) return false;
  setRuntimeStatus(gameId, {
    text: "封面等待重试",
    detail: taskCoordinator.get(`cover:${gameId}`)?.message || "",
    tone: "warn",
    source: "cover",
  });
  return true;
}

function refreshCatalogStatusFromSnapshot() {
  const catalog = appState().catalogSync || {};
  if (catalog.lastError) setCatalogSyncStatus("offline", catalog.lastError);
  else if (!catalog.dirty && catalog.lastSuccessAt) setCatalogSyncStatus("succeeded", "云端目录已同步");
}

function eventGameId(payload) {
  if (!payload || typeof payload === "string") return payload || "";
  return payload.gameId || payload.id || "";
}

// catalog:sync_failed 报错节流：message → 上次弹 toast 的时间戳
const catalogFailToastAt = new Map();

// 偏好写入串行链：payload 必须在前一次 applySnapshot 落地后再组装，
// 否则同机连点会基于同一份旧 prefs 整包提交、互相回滚
let prefsChain = Promise.resolve();
function queuePrefsWrite(task) {
  const run = prefsChain.then(task);
  prefsChain = run.catch(() => {});
  return run;
}

// Account RPCs return a complete dashboard snapshot. Apply them in request order
// so a slower, older response cannot replace a newer account state.
let accountMutationChain = Promise.resolve();
function queueAccountMutation(task) {
  const run = accountMutationChain.then(task);
  accountMutationChain = run.catch(() => {});
  return run;
}

function accountTaskId(action, accountOrId) {
  const accountId = typeof accountOrId === "string" ? accountOrId : accountOrId?.id;
  return `account:${action}:${String(accountId || "new").trim() || "new"}`;
}

const errMsg = (e) => e?.message || String(e || "未知错误");
const SAVE_RESULT_STATUSES = new Set(["success", "conflict", "failed", "unconfigured", "disabled"]);

/* ---------------- 选择器 ---------------- */

const select = {
  booted: () => state.booted,
  allGames: () => (appState().games || []).filter((g) => !state.pendingDeletes.has(g.id)),
  games: () => select.allGames().filter((g) => isGameManagementActive(g)),
  gameRecord: (id) => select.allGames().find((g) => g.id === id),
  game: (id) => {
    const game = select.gameRecord(id);
    return isGameManagementActive(game) ? game : undefined;
  },
  accounts: () => appState().accounts || [],
  tombstones: () => appState().tombstones || {},
  activities: () => appState().activities || [],
  preferences: prefs,
  device: () => appState().device || {},
  recoveryStatus: () => appState().recoveryStatus || {},
  storageMigration: () => appState().storageMigration || null,
  catalogSync: () => appState().catalogSync || {},
  dataDir: () => state.snapshot?.dataDir || "",
  favoriteIds: () => new Set(prefs().favoriteGames || []),
  runtimeStatus: (id) => state.runtimeStatus[id],
  netStatus: () => state.netStatus,
  search: () => state.search,
  libraryFilter: () => state.libraryFilter,
  syncingAll: () => state.syncingAll,
  updateCheck: () => state.updateCheck,
  hasUpdateNotice: () => hasUpdateNotice(state.updateCheck.result),

  filteredGames() {
    const q = state.search.trim().toLowerCase();
    const { kind, tag } = state.libraryFilter;
    const favs = select.favoriteIds();
    return select.games().filter((g) => {
      if (kind === "fav" && !favs.has(g.id)) return false;
      if (kind === "tag" && !(g.tags || []).includes(tag)) return false;
      if (q && !`${g.name}`.toLowerCase().includes(q)) return false;
      return true;
    });
  },

  heroGame() {
    const games = select.games();
    if (!games.length) return null;
    const played = games.filter((g) => g.lastPlayed);
    if (!played.length) return games[0];
    return played.reduce((a, b) => (new Date(a.lastPlayed) > new Date(b.lastPlayed) ? a : b));
  },

  tagSummaries() {
    const counts = new Map();
    for (const g of select.games()) {
      for (const t of g.tags || []) counts.set(t, (counts.get(t) || 0) + 1);
    }
    const order = prefs().tagOrder || [];
    const pinned = new Set(prefs().pinnedTags || []);
    return [...counts.entries()]
      .map(([name, count]) => ({ name, count, pinned: pinned.has(name) }))
      .sort((a, b) => {
        const ia = order.indexOf(a.name);
        const ib = order.indexOf(b.name);
        if (ia !== -1 || ib !== -1) return (ia === -1 ? 1e9 : ia) - (ib === -1 ? 1e9 : ib);
        return b.count - a.count || a.name.localeCompare(b.name, "zh");
      });
  },

  pinnedTags() {
    const existing = new Set(select.tagSummaries().map((t) => t.name));
    return (prefs().pinnedTags || []).filter((t) => existing.has(t));
  },
};

/* ---------------- 动作 ---------------- */

const actions = {
  async boot() {
    const snap = await api.Bootstrap();
    state.booted = true;
    applySnapshot(snap);
    restorePersistentTasksFromSnapshot(snap);
    const catalog = snap?.state?.catalogSync || {};
    if (catalog.lastError) setCatalogSyncStatus("offline", catalog.lastError);
    else if (catalog.lastSuccessAt) setCatalogSyncStatus("succeeded", "云端目录已同步");
    else if (catalog.dirty) setCatalogSyncStatus("pending", "等待连接云端");
    try {
      setUpdateCheckState(await api.GetUpdateCheckState());
    } catch {
      // 更新状态不可用时不阻塞游戏库启动，后台调度器会在后续事件中补齐。
    }
  },

  async checkForUpdates() {
    const result = await api.CheckForUpdates();
    setUpdateCheckState({ status: "succeeded", result, checkedAt: new Date().toISOString() });
    return result;
  },

  setSearch(q) {
    state.search = q;
    notify();
  },

  setLibraryFilter(filter) {
    state.libraryFilter = filter;
    notify();
  },

  /* ----- 同步 ----- */

  // 返回本次目标游戏状态，批量同步用它更新冲突处理后的结果。
  syncGame(gameId, conflictChoice = "", options = {}) {
    const game = select.game(gameId);
    if (!game) return Promise.resolve("skipped");
    if (state.syncingAll && !options.fromBatch) return Promise.resolve("busy");

    const run = async (choice) => {
      setRuntimeStatus(gameId, { text: "同步中", tone: "syncing" });
      setSaveSyncStatus(gameId, "syncing", `正在同步 ${game.name}`);
      try {
        applySnapshot(await api.RunSync({ gameId, conflictChoice: choice }));
      refreshCatalogStatusFromSnapshot();
      const updated = select.game(gameId);
      if (!updated) {
        setRuntimeStatus(gameId, null);
        setSaveSyncStatus(gameId, null);
        return "skipped";
      }
      const syncStatus =
        updated.sync?.enabled === false
          ? "disabled"
          : !updated.savePath
            ? "unconfigured"
            : updated.lastSync?.status || "success";
      if (syncStatus === "conflict") {
        setRuntimeStatus(gameId, { text: "存在冲突", tone: "warn" });
        setSaveSyncStatus(gameId, "conflict", updated.lastSync?.message || "检测到同步冲突，等待处理");
        if (!choice) {
          const choice = await conflictDialog(updated.lastSync?.message, { gameName: game.name });
          if (choice) return run(choice);
        }
        // 用户取消或后端未能解决冲突：清理挂起状态，避免卡片常驻异常状态。
        if (!restorePendingCoverStatus(gameId)) setRuntimeStatus(gameId, null);
        return "conflict";
      }
      if (syncStatus === "unconfigured" || syncStatus === "disabled") {
        setSaveSyncStatus(gameId, null);
        if (!restorePendingCoverStatus(gameId)) setRuntimeStatus(gameId, null);
        toast(syncStatus === "unconfigured" ? "当前设备未配置存档目录" : "该游戏已禁用存档同步", "info");
        return syncStatus;
      }
      if (syncStatus === "failed") {
        if (!restorePendingCoverStatus(gameId)) setRuntimeStatus(gameId, null);
        setSaveSyncStatus(gameId, "failed", updated?.lastSync?.message || "同步失败");
        toast(updated?.lastSync?.message || "同步失败", "err");
        return "failed";
      }
      setSaveSyncStatus(gameId, "succeeded", "同步完成", { supersede: ["background"] });
      if (!restorePendingCoverStatus(gameId)) setRuntimeStatus(gameId, { text: "同步完成", tone: "success" });
      window.setTimeout(() => {
        if (taskCoordinator.get(`save:${gameId}`)?.status === "succeeded") setSaveSyncStatus(gameId, null);
        if (!hasPendingCover(gameId) && state.runtimeStatus[gameId]?.tone === "success") setRuntimeStatus(gameId, null);
      }, 3000);
      return "success";
    } catch (e) {
      if (!restorePendingCoverStatus(gameId)) setRuntimeStatus(gameId, null);
      setCatalogSyncStatus("offline", errMsg(e));
      setSaveSyncStatus(gameId, "failed", errMsg(e));
      toast(`同步失败：${errMsg(e)}`, "err");
      return "failed";
      }
    };

    return taskCoordinator.runOnce(`save:${gameId}`, () => run(conflictChoice), {
      kind: "save",
      resourceId: gameId,
      message: `正在同步 ${game.name}`,
      autoSettle: false,
    });
  },

  syncAll() {
    return taskCoordinator.runOnce("save:all", async () => {
      state.syncingAll = true;
      for (const game of select.games()) setSaveSyncStatus(game.id, "syncing", `正在同步 ${game.name}`);
      notify();
      let batch = null;
      let results = [];
      const clearedConflictIds = new Set();
      try {
      batch = await api.RunSyncAll();
      if (batch?.snapshot) applySnapshot(batch.snapshot);
      setCatalogSyncStatus(
        batch?.catalog?.status === "failed" ? "offline" : "succeeded",
        batch?.catalog?.message || (batch?.catalog?.status === "failed" ? "游戏库目录同步失败" : "云端目录已同步"),
      );
      for (const cover of Array.isArray(batch?.covers) ? batch.covers : []) {
        setCoverSyncStatus({
          ...cover,
          status: cover?.status === "uploaded" ? "succeeded" : cover?.status,
        });
      }
      results = (Array.isArray(batch?.saves) ? batch.saves : []).map((result) => {
        const game = select.game(result?.gameId);
        const status = SAVE_RESULT_STATUSES.has(result?.status) ? result.status : "failed";
        return {
          ...result,
          gameId: result?.gameId || "",
          gameName: result?.gameName || game?.name || result?.gameId || "未知游戏",
          status,
          message: result?.message || "",
          uploaded: Number(result?.uploaded) || 0,
          downloaded: Number(result?.downloaded) || 0,
          conflicts: Number(result?.conflicts) || 0,
        };
      });

      for (const result of results.filter((item) => item.status === "conflict")) {
        if (!select.game(result.gameId)) continue;
        // 后端已完成全库流水线；这里只复用目标游戏分支处理用户选择。
        // eslint-disable-next-line no-await-in-loop
        const status = await actions.syncGame(result.gameId, "", { fromBatch: true });
        result.status = SAVE_RESULT_STATUSES.has(status) ? status : "failed";
        if (result.status === "conflict") clearedConflictIds.add(result.gameId);
        const latest = select.game(result.gameId)?.lastSync;
        if (latest?.status === result.status) {
          result.message = latest.message || result.message;
          result.uploaded = Number(latest.uploaded) || 0;
          result.downloaded = Number(latest.downloaded) || 0;
          result.conflicts = Number(latest.conflicts) || 0;
        }
      }
    } catch (e) {
      const failed = {
        gameId: "",
        gameName: "全部同步",
        status: "failed",
        message: errMsg(e),
        uploaded: 0,
        downloaded: 0,
        conflicts: 0,
      };
      results = [failed];
      for (const task of Object.values(state.syncTasks)) {
        if (task?.kind === "save" && task.resourceId) setSaveSyncStatus(task.resourceId, null);
      }
      setCatalogSyncStatus("offline", failed.message);
      setTaskStatus("save:all", "save", "all", "failed", failed.message);
      toast(`同步失败：${failed.message}`, "err");
    } finally {
      state.syncingAll = false;
      notify();
    }

    for (const result of results) {
      if (!result.gameId) continue;
      if (result.status === "success") {
        setSaveSyncStatus(result.gameId, "succeeded", result.message || "同步完成");
        if (!restorePendingCoverStatus(result.gameId)) {
          setRuntimeStatus(result.gameId, { text: "同步完成", tone: "success" });
        }
        window.setTimeout(() => {
          if (taskCoordinator.get(`save:${result.gameId}`)?.status === "succeeded") setSaveSyncStatus(result.gameId, null);
          if (!hasPendingCover(result.gameId) && state.runtimeStatus[result.gameId]?.tone === "success") {
            setRuntimeStatus(result.gameId, null);
          }
        }, 3000);
      } else if (result.status === "conflict") {
        setSaveSyncStatus(result.gameId, "conflict", result.message || "存在冲突");
        if (!clearedConflictIds.has(result.gameId)) {
          if (!restorePendingCoverStatus(result.gameId)) setRuntimeStatus(result.gameId, { text: "存在冲突", tone: "warn" });
        }
      } else if (result.status === "failed") {
        setSaveSyncStatus(result.gameId, "failed", result.message || "同步失败");
        if (!restorePendingCoverStatus(result.gameId)) setRuntimeStatus(result.gameId, { text: "同步失败", tone: "warn" });
      } else {
        setSaveSyncStatus(result.gameId, null);
        if (!restorePendingCoverStatus(result.gameId)) setRuntimeStatus(result.gameId, null);
      }
    }

    const successCount = results.filter((result) => result.status === "success").length;
    const incomplete = results.filter((result) => result.status === "failed" || result.status === "conflict");
    if (batch?.catalog?.status === "failed") {
      incomplete.push({
        gameId: "",
        gameName: "游戏库目录",
        status: "failed",
        message: batch.catalog.message || "游戏库目录同步失败",
      });
    }
    const pendingCovers = (Array.isArray(batch?.covers) ? batch.covers : []).filter(
      (cover) => cover?.status === "pending",
    );
    for (const cover of pendingCovers) {
      incomplete.push({
        gameId: cover.gameId || "",
        gameName: cover.gameName || select.game(cover.gameId)?.name || cover.gameId || "游戏封面",
        status: "pending",
        message: cover.message || "封面等待重试",
      });
    }
    const unconfiguredCount = results.filter((result) => result.status === "unconfigured").length;
    const disabledCount = results.filter((result) => result.status === "disabled").length;
    if (batch) {
      const parts = [`成功 ${successCount}`];
      if (unconfiguredCount) parts.push(`未配置 ${unconfiguredCount}`);
      if (disabledCount) parts.push(`已禁用 ${disabledCount}`);
      if (batch.catalog?.status === "failed") parts.push("目录失败");
      if (pendingCovers.length) parts.push(`封面待重试 ${pendingCovers.length}`);
      const incompleteSaveCount = results.filter(
        (result) => result.status === "failed" || result.status === "conflict",
      ).length;
      if (incompleteSaveCount) parts.push(`存档未完成 ${incompleteSaveCount}`);
      setTaskStatus(
        "save:all",
        "save",
        "all",
        incomplete.length ? "failed" : "succeeded",
        incomplete.length ? "部分游戏未完成同步" : "同步完成",
        incomplete.length ? {} : { supersede: ["background"] },
      );
      toast(`全部同步完成（${parts.join("，")}）`, incomplete.length ? "warn" : "ok");
    }
      return {
        busy: false,
        results,
        incomplete,
        catalog: batch?.catalog,
        covers: batch?.covers,
        stats: batch?.stats,
      };
    }, {
      kind: "save",
      resourceId: "all",
      message: "正在同步游戏库…",
      autoSettle: false,
    });
  },

  /* ----- 启动 ----- */

  async launchGame(gameId, conflictChoice = "") {
    const game = select.game(gameId);
    if (!game) return;
    if (!game.installPath) {
      toast("未配置启动文件，请先在详情页设置", "warn");
      return;
    }
    const gameMode = globalThis.gamesyncGameMode && game.steamAppId;
    if (gameMode && !conflictChoice && !await confirm({
      message: `启动《${game.name}》将结束当前桌面会话，请先保存其他工作。游戏退出后将留在游戏模式，GameSync 会在后台完成备份和同步。`,
      confirmText: "进入游戏模式",
      cancelText: "取消",
    })) return;
    let prepared = false;
    setTaskStatus(`launch:${gameId}`, "launch", gameId, "syncing", `正在检查 ${game.name} 的启动前存档…`);
    setRuntimeStatus(gameId, { text: "启动准备中", tone: "syncing" });
    try {
      const result = await api.PrepareGameLaunch(gameId, conflictChoice);
      if (result?.snapshot) applySnapshot(result.snapshot);
      if (result?.status === "needs_choice") {
        setRuntimeStatus(gameId, { text: "存在冲突", tone: "warn" });
        const choice = await conflictDialog(result.message || "检测到启动前存档冲突，请选择保留哪一侧。", { gameName: game.name });
        if (choice) return actions.launchGame(gameId, choice);
        setRuntimeStatus(gameId, null);
        taskCoordinator.clear(`launch:${gameId}`);
        return;
      }
      if (result?.status === "failed") throw new Error(result?.message || "启动前同步失败");
      setTaskStatus(`launch:${gameId}`, "launch", gameId, "succeeded", result?.message || "启动前存档检查完成");
      prepared = true;
      await api.LaunchAndMonitorGame(gameId);
    } catch (e) {
      if (prepared && gameMode) {
        setRuntimeStatus(gameId, null);
        setTaskStatus(`launch:${gameId}`, "launch", gameId, "failed", errMsg(e));
        toast(`切换失败：${errMsg(e)}`, "err");
        return;
      }
      const go = await confirm({
        message: `${errMsg(e)}\n继续启动将跳过本次启动前同步，是否继续？`,
        confirmText: "继续启动",
        cancelText: "取消",
      });
      if (go) {
        try {
          await api.LaunchAndMonitorGame(gameId);
          // 跳过预同步成功启动后清掉早前的"检查中"状态，避免顶栏卡"同步中"
          taskCoordinator.clear(`launch:${gameId}`);
          return;
        } catch (e2) {
          toast(`启动失败：${errMsg(e2)}`, "err");
        }
      }
      setRuntimeStatus(gameId, null);
      setTaskStatus(`launch:${gameId}`, "launch", gameId, "failed", errMsg(e));
    }
  },

  /* ----- 收藏 / 删除 / 保存 / 排序 ----- */

  async toggleFavorite(gameId) {
    return queuePrefsWrite(async () => {
      const favs = [...(prefs().favoriteGames || [])];
      const idx = favs.indexOf(gameId);
      if (idx >= 0) favs.splice(idx, 1);
      else favs.push(gameId);
      try {
        applySnapshot(await api.SavePreferences({ ...prefs(), favoriteGames: favs }));
        toast(idx >= 0 ? "已移出常玩" : "已加入常玩", "ok");
      } catch (e) {
        toast(errMsg(e), "err");
      }
    });
  },

  async deleteGame(gameId) {
    const game = select.game(gameId);
    if (!game) return;
    const yes = await confirm({
      message: `确定要删除「${game.name}」吗？\n云端存档备份将一并清理，此操作不可恢复。`,
      confirmText: "删除",
      tone: "danger",
    });
    if (!yes) return;
    state.pendingDeletes.add(gameId);
    setTaskStatus(`delete:${gameId}`, "delete", gameId, "queued", `等待删除 ${game.name}`);
    notify();
    try {
      await api.RequestDeleteGame(gameId);
      toast("已加入删除队列", "info");
    } catch (e) {
      state.pendingDeletes.delete(gameId);
      setTaskStatus(`delete:${gameId}`, "delete", gameId, "failed", errMsg(e));
      notify();
      toast(`删除失败：${errMsg(e)}`, "err");
    }
  },

  async saveGame(game) {
    applySnapshot(await api.SaveGame(game));
  },

  getGameBackups(gameId) {
    const taskId = `backup:list:${gameId}`;
    return taskCoordinator.runOnce(taskId, async () => {
      try {
        const result = await api.GetGameBackups(gameId);
        setTaskStatus(taskId, "backup", gameId, "succeeded", "备份列表已刷新");
        return result;
      } catch (error) {
        setTaskStatus(taskId, "backup", gameId, "failed", errMsg(error));
        throw error;
      } finally {
        window.setTimeout(() => taskCoordinator.clear(taskId), 3000);
      }
    }, {
      kind: "backup",
      resourceId: gameId,
      message: "正在读取备份列表",
      autoSettle: false,
    });
  },

  createGameBackup(gameId, backupType, name) {
    return taskCoordinator.runOnce(`backup:create:${gameId}`, async () => {
      const record = await api.CreateGameBackup(gameId, backupType, name);
      const uploadTaskId = record?.id ? `backup:upload:${record.id}` : "";
      if (record?.id && !taskCoordinator.get(uploadTaskId) && record.status === "pending_upload") {
        setBackupTaskStatus("upload", record.id, gameId, "queued", "备份等待上传");
      } else if (record?.id && !taskCoordinator.get(uploadTaskId) && record.status === "upload_failed") {
        setBackupTaskStatus("upload", record.id, gameId, "pending", record.lastError || "备份上传等待重试");
      }
      return record;
    }, {
      kind: "backup",
      resourceId: gameId,
      message: "正在创建备份",
      successMessage: "备份已创建",
    });
  },

  restoreGameBackup(gameId, backupId) {
    return taskCoordinator.runOnce(`backup:restore:${backupId}`, () => api.RestoreGameBackup(gameId, backupId), {
      kind: "backup",
      resourceId: gameId,
      message: "正在恢复备份",
      successMessage: "备份恢复完成",
    });
  },

  cleanupUnavailableGameBackup(gameId, backupId) {
    return taskCoordinator.runOnce(
      `backup:cleanup:${backupId}`,
      () => api.CleanupUnavailableGameBackup(gameId, backupId),
      {
        kind: "backup",
        resourceId: gameId,
        message: "正在清理失效备份记录",
        successMessage: "失效备份记录已清理",
      },
    );
  },

  deleteGameBackup(gameId, backupId) {
    const taskId = `backup:delete:${backupId}`;
    if (taskCoordinator.isRunning(taskId)) return Promise.resolve({ pending: true });
    return taskCoordinator.runOnce(taskId, async () => {
      setBackupTaskStatus("delete", backupId, gameId, "queued", "备份删除任务正在处理");
      try {
        await api.DeleteGameBackup(gameId, backupId);
      } catch (error) {
        setBackupTaskStatus("delete", backupId, gameId, "failed", errMsg(error));
        throw error;
      }
    }, {
      kind: "backup",
      resourceId: gameId,
      message: "正在提交备份删除任务",
      autoSettle: false,
    });
  },

  async manageSteamGame(request) {
    const snapshot = await api.ManageSteamGame(request);
    applySnapshot(snapshot);
    return snapshot;
  },

  async unmanageSteamGame(request) {
    const snapshot = await api.UnmanageSteamGame(request);
    const gameId = request?.gameId || "";
    if (gameId) {
      delete state.runtimeStatus[gameId];
      taskCoordinator.clear([`save:${gameId}`, `cover:${gameId}`]);
    }
    applySnapshot(snapshot);
    return snapshot;
  },

  async reorderGames(ids) {
    try {
      applySnapshot(await api.ReorderGames(ids));
    } catch (e) {
      toast(errMsg(e), "err");
    }
  },

  /* ----- 标签 ----- */

  async pinTag(name, on) {
    return queuePrefsWrite(async () => {
      const pinned = new Set(prefs().pinnedTags || []);
      if (on) pinned.add(name);
      else pinned.delete(name);
      try {
        applySnapshot(await api.SavePreferences({ ...prefs(), pinnedTags: [...pinned] }));
        toast(on ? `已固定「${name}」到库页筛选` : `已取消固定「${name}」`, "ok");
      } catch (e) {
        toast(errMsg(e), "err");
      }
    });
  },

  async reorderTags(names) {
    return queuePrefsWrite(async () => {
      try {
        applySnapshot(await api.UpdateTagOrder(names));
      } catch (e) {
        toast(errMsg(e), "err");
      }
    });
  },

  /* ----- WebDAV 连接 ----- */

  async saveAccount(account) {
    return taskCoordinator.runOnce(accountTaskId("save", account), () => queueAccountMutation(async () => {
      const snapshot = await api.SaveAccount(account);
      applySnapshot(snapshot);
      return snapshot;
    }), {
      kind: "account",
      resourceId: account?.id || "new",
      message: "正在保存 WebDAV 连接",
      successMessage: "WebDAV 连接已保存",
    });
  },

  async verifyAccount(id) {
    return taskCoordinator.runOnce(accountTaskId("verify", id), () => queueAccountMutation(async () => {
      const snapshot = await api.VerifyAccount(id);
      applySnapshot(snapshot);
      return snapshot;
    }), {
      kind: "account",
      resourceId: id,
      message: "正在验证 WebDAV 连接",
      successMessage: "WebDAV 连接有效",
    });
  },

  async deleteAccount(id) {
    return taskCoordinator.runOnce(accountTaskId("delete", id), async () => {
      const acc = select.accounts().find((a) => a.id === id);
      const yes = await confirm({
        message: `确定要删除 WebDAV 连接「${acc?.name || id}」吗？\n使用该连接的游戏将无法继续同步。`,
        confirmText: "删除",
        tone: "danger",
      });
      if (!yes) return false;
      return queueAccountMutation(async () => {
        const snapshot = await api.DeleteAccount(id);
        applySnapshot(snapshot);
        toast("WebDAV 连接已删除", "ok");
        return snapshot;
      });
    }, {
      kind: "account",
      resourceId: id,
      message: "正在删除 WebDAV 连接",
      successMessage: "WebDAV 连接操作已完成",
    }).catch((error) => {
      toast(errMsg(error), "err");
      return undefined;
    });
  },

  async setRecoveryPassword(password) {
    const snapshot = await api.SetRecoveryPassword(password);
    applySnapshot(snapshot);
    return snapshot;
  },

  /* ----- WebDAV 迁移 ----- */

  // 迁移主连接：验证目标/停用旧连接/游戏重挂/目录与存档同步全流程由后端一次完成，
  // 进度经 storage:switch_progress 事件由视图的进度对话框呈现；此处只负责调用与新快照落地。
  // 前置的"先同步旧云端"由视图编排（走既有交互式 syncAll）。
  async switchStorage(request) {
    return taskCoordinator.runOnce("migration:storage", async () => {
      try {
        const result = await api.SwitchStoragePrimary(request);
        if (result?.snapshot) applySnapshot(result.snapshot);
        settleStorageMigrationResult(result);
        return result;
      } catch (error) {
        setMigrationTaskStatus("failed", errMsg(error));
        throw error;
      }
    }, {
      kind: "migration",
      resourceId: "storage",
      message: "正在迁移 WebDAV",
      autoSettle: false,
    });
  },

  async resumeStorageMigration(transactionId, conflictChoice = "", options = {}) {
    return taskCoordinator.runOnce("migration:storage", async () => {
      try {
        const result = await api.ResumeStorageMigration(
          webdavMigrationResumePayload(transactionId, conflictChoice, options),
        );
        if (result?.snapshot) applySnapshot(result.snapshot);
        settleStorageMigrationResult(result);
        return result;
      } catch (error) {
        setMigrationTaskStatus("failed", errMsg(error));
        throw error;
      }
    }, {
      kind: "migration",
      resourceId: "storage",
      message: "正在继续 WebDAV 迁移",
      autoSettle: false,
    });
  },

  async cancelStorageMigration(transactionId) {
    return taskCoordinator.runOnce("migration:storage", async () => {
      try {
        const snapshot = await api.CancelStorageMigration(transactionId);
        applySnapshot(snapshot);
        setMigrationTaskStatus("succeeded", "迁移取消收尾已完成");
        window.setTimeout(() => {
          if (taskCoordinator.get("migration:storage")?.status === "succeeded") {
            taskCoordinator.clear("migration:storage");
          }
        }, 3000);
        return snapshot;
      } catch (error) {
        setMigrationTaskStatus("pending", errMsg(error));
        throw error;
      }
    }, {
      kind: "migration",
      resourceId: "storage",
      message: "正在取消 WebDAV 迁移",
      autoSettle: false,
    });
  },

  async savePreferences(patch) {
    return queuePrefsWrite(async () => {
      applySnapshot(await api.SavePreferences({ ...prefs(), ...patch }));
    });
  },

  /* ----- 后端事件绑定（main.js 启动时调用一次） ----- */

  bindBackendEvents() {
    api.onEvent("update:check_state", (payload) => setUpdateCheckState(payload));
    api.onEvent("steam:cancelled", id => setRuntimeStatus(id, null));
    api.onEvent("steam:launch-options", status => {
      toast(status === "pending" ? "Steam 退出后将自动更新游戏启动选项" : "Steam 启动选项已更新", "info");
    });
    api.onEvent("game:started", (p) => {
      setRuntimeStatus(eventGameId(p), { text: "游戏中", tone: "playing" });
      toast("游戏已启动", "ok");
    });
    api.onEvent("game:ended", (p) => {
      setRuntimeStatus(eventGameId(p), { text: "打包保存中", tone: "syncing" });
      toast("游戏进程已结束，时长已记录", "ok");
    });
    api.onEvent("game:session_error", (p) => {
      setRuntimeStatus(eventGameId(p), { text: "时长保存失败", tone: "warn", detail: p?.error });
      toast(`游玩时长保存失败：${p?.error || "未知错误"}`, "err");
    });
    api.onEvent("game:monitor_timeout", (p) => {
      // 进程监控超时：后端未记录时长、未做自动备份，仅清理界面挂起状态
      setRuntimeStatus(eventGameId(p), null);
      toast("未能识别游戏进程，本次未记录时长", "info");
    });
    api.onEvent("game:backup_starting", (p) => {
      const id = eventGameId(p) || "active";
      setTaskStatus(`backup:${id}`, "backup", id, "syncing", "正在上传游戏结束备份");
      toast("正在创建退出备份", "info");
    });
    api.onEvent("game:backup_success", (p) => {
      const id = eventGameId(p);
      setTaskStatus(`backup:${id || "active"}`, "backup", id || "active", "succeeded", "自动游戏保存完成");
      setRuntimeStatus(id, { text: "备份已上传", tone: "success" });
      toast("自动备份已上传", "ok");
      window.setTimeout(() => {
        if (state.runtimeStatus[id]?.tone === "success") setRuntimeStatus(id, null);
      }, 3000);
    });
    api.onEvent("game:backup_error", (p) => {
      const id = eventGameId(p) || "active";
      const message = p?.error || "未知错误";
      setTaskStatus(`backup:${id}`, "backup", id, "failed", message);
      setRuntimeStatus(eventGameId(p), null);
      toast(`自动存档发生错误：${message}`, "err");
    });
    api.onEvent("game:backup_upload_succeeded", (p) => {
      const backupId = String(p?.backupId || "").trim();
      const gameId = eventGameId(p);
      setBackupTaskStatus("upload", backupId, gameId, "succeeded", "备份上传完成");
    });
    api.onEvent("game:backup_upload_failed", (p) => {
      const backupId = String(p?.backupId || "").trim();
      const gameId = eventGameId(p);
      setBackupTaskStatus("upload", backupId, gameId, "pending", p?.error || "备份上传等待重试");
    });
    api.onEvent("game:backup_delete_succeeded", (p) => {
      const backupId = String(p?.backupId || "").trim();
      const gameId = eventGameId(p);
      setBackupTaskStatus("delete", backupId, gameId, "succeeded", "备份删除完成");
    });
    api.onEvent("game:backup_delete_failed", (p) => {
      const backupId = String(p?.backupId || "").trim();
      const gameId = eventGameId(p);
      setBackupTaskStatus("delete", backupId, gameId, "pending", p?.error || "备份删除等待重试");
    });
    api.onEvent("sync:progress", (p) => {
      if (!p?.message) return;
      if (p.gameId) {
        setSaveSyncStatus(p.gameId, "syncing", p.message);
        setRuntimeStatus(p.gameId, { text: p.message, tone: "syncing" });
      } else if (state.syncingAll) {
        setTaskStatus("save:all", "save", "all", "syncing", p.message);
      }
    });
    api.onEvent("cover:sync_state", (p) => setCoverSyncStatus(p));
    api.onEvent("cover:warning", (p) => {
      if (p?.message) toast(p.message, "warn");
    });
    api.onEvent("game:delete_queued", (p) => {
      const id = eventGameId(p) || "unknown";
      setTaskStatus(`delete:${id}`, "delete", id, "syncing", p?.name ? `正在删除：${p.name}` : "正在删除游戏");
    });
    api.onEvent("game:delete_succeeded", (p) => {
      const id = eventGameId(p);
      state.pendingDeletes.delete(id);
      setTaskStatus(`delete:${id}`, "delete", id, "succeeded", "游戏删除完成");
    });
    api.onEvent("game:delete_failed", (p) => {
      const id = eventGameId(p);
      if (p?.stage === "remote_cleanup") {
        state.pendingDeletes.delete(id);
        setTaskStatus(`delete:${id}`, "delete", id, "pending", p?.error || "云端清理等待重试");
        toast(p?.error || "游戏已从本机移除，但云端清理失败", "warn");
      } else {
        state.pendingDeletes.delete(id);
        setTaskStatus(`delete:${id}`, "delete", id, "failed", p?.error || "删除游戏失败");
        toast(p?.error || "删除游戏失败", "err");
      }
      notify();
    });
    api.onEvent("catalog:sync_state", (p) => {
      setCatalogSyncStatus(p?.status || "checking", p?.message || "");
    });
    api.onEvent("catalog:sync_failed", (p) => {
      setCatalogSyncStatus("offline", p?.message || "后台上传失败");
      // 后台失败会自动重试并反复上报，同一错误 5 分钟内只提示一次
      const msg = p?.message || "未知错误";
      const now = Date.now();
      const last = catalogFailToastAt.get(msg) || 0;
      if (now - last > 5 * 60 * 1000) {
        catalogFailToastAt.set(msg, now);
        toast(`后台上传数据库失败：${msg}`, "err");
      }
    });
    api.onEvent("sync:background_state", (p) => {
      const status = p?.status || "checking";
      const changedGameIds = Array.isArray(p?.changedGameIds) ? p.changedGameIds.filter(Boolean) : [];
      const conflictGameIds = new Set(Array.isArray(p?.conflictGameIds) ? p.conflictGameIds.filter(Boolean) : []);
      setBackgroundSyncStatus(status, p?.message || "");
      if (status === "checking") return;
      if (status === "offline") {
        for (const gameId of changedGameIds) {
          if (taskCoordinator.get(`save:${gameId}`)?.status === "syncing") setSaveSyncStatus(gameId, null);
          if (!restorePendingCoverStatus(gameId) && state.runtimeStatus[gameId]?.tone === "syncing") {
            setRuntimeStatus(gameId, null);
          }
        }
        return;
      }
      if (status === "syncing") {
        for (const gameId of changedGameIds) {
          setSaveSyncStatus(gameId, "syncing", "正在同步云端存档");
          setRuntimeStatus(gameId, { text: "同步中", tone: "syncing", source: "background" });
        }
        return;
      }
      if (["offline", "retrying"].includes(taskCoordinator.get("catalog")?.status)) {
        setCatalogSyncStatus("succeeded", "云端目录已同步");
      }
      for (const gameId of changedGameIds) {
        const game = select.game(gameId);
        const syncStatus = conflictGameIds.has(gameId) ? "conflict" : game?.lastSync?.status;
        if (syncStatus === "conflict") {
          const message = game?.lastSync?.message || "存档冲突，等待手动处理";
          setSaveSyncStatus(gameId, "conflict", message);
          setRuntimeStatus(gameId, { text: "存档冲突，等待处理", detail: message, tone: "warn", source: "background" });
        } else if (syncStatus === "failed") {
          const message = game?.lastSync?.message || "后台同步失败";
          setSaveSyncStatus(gameId, "failed", message);
          setRuntimeStatus(gameId, { text: "同步失败", detail: message, tone: "warn", source: "background" });
        } else {
          setSaveSyncStatus(gameId, "succeeded", game?.lastSync?.message || "同步完成");
          setRuntimeStatus(gameId, { text: "同步完成", tone: "success", source: "background" });
          window.setTimeout(() => {
            if (taskCoordinator.get(`save:${gameId}`)?.status === "succeeded") setSaveSyncStatus(gameId, null);
            if (state.runtimeStatus[gameId]?.source === "background" && state.runtimeStatus[gameId]?.tone === "success") {
              setRuntimeStatus(gameId, null);
            }
          }, 3000);
        }
      }
    });
    api.onEvent("storage:switch_progress", (p) => {
      if (p?.stage === "done") setMigrationTaskStatus("succeeded", p?.message || "WebDAV 迁移完成");
      else setMigrationTaskStatus("syncing", p?.message || "正在迁移 WebDAV");
    });
    api.onEvent("state:updated", (appStateNext) => {
      applyAppState(appStateNext);
    });
  },
};

export const store = { state, subscribe, select, actions };
