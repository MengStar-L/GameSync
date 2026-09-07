// ============================================================
// mock.js —— 浏览器试驾用假后端：实现全部绑定 + 假事件流。
// 仅在非 Wails 环境（npm run dev 直接开浏览器）被 api.js 使用。
// ============================================================

import {
  firstMissingWebdavField,
  sameWebdavNamespace,
  webdavAccountPayload,
} from "./webdav-storage.js";

const delay = (ms) => new Promise((r) => setTimeout(r, ms));
const clone = (v) => JSON.parse(JSON.stringify(v));
const nowIso = () => new Date().toISOString();
const agoIso = (min) => new Date(Date.now() - min * 60000).toISOString();

function svgCover(c1, c2, label) {
  const svg = `<svg xmlns='http://www.w3.org/2000/svg' width='360' height='480'><defs><linearGradient id='g' x1='0' y1='0' x2='1' y2='1'><stop offset='0' stop-color='${c1}'/><stop offset='1' stop-color='${c2}'/></linearGradient></defs><rect width='360' height='480' fill='url(#g)'/><text x='24' y='444' font-family='Georgia' font-size='30' font-weight='700' fill='rgba(255,255,255,0.9)'>${label}</text></svg>`;
  return `data:image/svg+xml;utf8,${encodeURIComponent(svg)}`;
}

function makeGame(i, over = {}) {
  return {
    id: `g-${i}`,
    name: over.name || `游戏 ${i}`,
    installPath: over.installPath ?? (over.noPath ? "" : `D:/Games/game-${i}/start.exe`),
    savePath: over.savePath ?? (over.noPath ? "" : `C:/Users/player/Saves/game-${i}`),
    coverPath: over.cover || "",
    description: over.desc || "",
    released: over.released || "2023-04-12",
    rating: over.rating ?? 4.4,
    ratingTop: 5,
    metacritic: over.metacritic ?? 88,
    genres: over.genres || ["动作", "冒险"],
    platforms: ["PC"],
    isSteam: over.isSteam ?? true,
    steamAppId: over.steamAppId || "",
    managementDisabled: Boolean(over.managementDisabled),
    steamIntegrationUpdatedAt: over.steamIntegrationUpdatedAt || "",
    developers: over.dev || ["Studio Alpha"],
    publishers: over.pub || ["Publisher Beta"],
    website: "https://example.com",
    rawgId: 1000 + i,
    rawgSlug: `game-${i}`,
    rawgUrl: "",
    rawgTags: over.rawgTags || ["Singleplayer", "Atmospheric", "Great Soundtrack"],
    tags: over.tags || [],
    storageAccountId: "acc-1",
    backupStorageAccountId: "acc-1",
    backupCount: over.backupCount ?? 6,
    sync: { enabled: true, includePatterns: [], excludePatterns: [], conflictStrategy: over.conflict || "manual" },
    anchor: { lastRemoteVersion: 3, lastManifest: { version: 1, generatedAt: agoIso(600), files: [], totalBytes: 0, hash: "" } },
    lastSync: over.lastSync,
    playTime: over.playTime ?? 320,
    lastPlayed: over.lastPlayed,
  };
}

export function createMockBackend(options = {}) {
  const wait = typeof options.wait === "function" ? options.wait : delay;
  const listeners = new Map();
  const on = (topic, fn) => {
    if (!listeners.has(topic)) listeners.set(topic, new Set());
    listeners.get(topic).add(fn);
    return () => listeners.get(topic)?.delete(fn);
  };
  const emit = (topic, payload) => {
    listeners.get(topic)?.forEach((fn) => {
      try {
        fn(payload);
      } catch (e) {
        console.error(e);
      }
    });
  };

  const mockUpdateResult = {
    status: "available",
    currentVersion: "0.9.0",
    latestVersion: "1.0.0",
    channel: "stable",
    platform: "windows/amd64",
    notes: "· 全新 Paper Atelier 界面\n· 更快的同步引擎\n· 修复若干问题",
    publishedAt: nowIso(),
    asset: { url: "https://example.com/a.zip", sha256: "x", size: 48e6 },
    message: "发现新版本",
  };

  const steamScenario =
    typeof location === "undefined"
      ? "default"
      : new URLSearchParams(location.search).get("steam") || "default";
  const steamInstallations = [
    {
      appId: "1245620",
      name: "艾尔登法环",
      appType: "game",
      installDir: "D:/SteamLibrary/steamapps/common/ELDEN RING",
      sizeOnDisk: 62.4 * 2 ** 30,
      coverPath: svgCover("#8a7cc9", "#241d40", "ELDEN RING"),
      candidates: ["Game/eldenring.exe", "start_protected_game.exe"],
    },
    {
      appId: "413150",
      name: "星露谷物语",
      appType: "game",
      installDir: "D:/SteamLibrary/steamapps/common/Stardew Valley",
      sizeOnDisk: 680 * 2 ** 20,
      coverPath: svgCover("#69a06f", "#1c3a2a", "STARDEW"),
      candidates: ["Stardew Valley.exe"],
    },
    {
      appId: "1145360",
      name: "Hades",
      appType: "game",
      installDir: "E:/Steam/steamapps/common/Hades",
      sizeOnDisk: 14.8 * 2 ** 30,
      coverPath: svgCover("#d97757", "#4c1f30", "HADES"),
      candidates: ["x64/Hades.exe", "x64/HadesNoSteam.exe"],
    },
    {
      appId: "367520",
      name: "空洞骑士",
      appType: "demo",
      installDir: "E:/Steam/steamapps/common/Hollow Knight",
      sizeOnDisk: 8.7 * 2 ** 30,
      coverPath: svgCover("#5f93bd", "#122a44", "HOLLOW KNIGHT"),
      candidates: ["hollow_knight.exe"],
      saveDirectoryHint: "C:/Program Files (x86)/Steam/userdata/39746131/367520/remote",
    },
    {
      appId: "228980",
      name: "Steamworks Common Redistributables",
      appType: "tool",
      installDir: "D:/SteamLibrary/steamapps/common/Steamworks Shared",
      sizeOnDisk: 1.3 * 2 ** 30,
      coverPath: "",
      candidates: [],
    },
    {
      appId: "999001",
      name: "未分类的本地项目",
      appType: "unknown",
      installDir: "E:/Steam/steamapps/common/Unknown Project",
      sizeOnDisk: 2.1 * 2 ** 30,
      coverPath: "",
      candidates: ["UnknownProject.exe"],
    },
  ];

  const state = {
    device: { id: "dev-1", name: "DESKTOP-ATELIER", platform: "windows", lastStartedAt: nowIso() },
    accounts: [
      {
        id: "acc-1",
        name: "坚果云主连接",
        webdavUrl: "https://dav.jianguoyun.com/dav/",
        webdavUsername: "player@example.com",
        webdavPassword: "app-pass-mock",
        webdavRoot: "GameSync",
        isPrimary: true,
        enabled: true,
        usedBytes: 1.6 * 2 ** 30,
        lastVerifiedAt: agoIso(60),
        verificationState: "valid",
      },
      {
        id: "acc-2",
        name: "NAS 备用连接",
        webdavUrl: "https://nas.example.test/remote.php/dav/files/player/",
        webdavUsername: "player",
        webdavPassword: "nas-pass-mock",
        webdavRoot: "GameSync-Backup",
        isPrimary: false,
        enabled: false,
        usedBytes: 0.8 * 2 ** 30,
        lastVerifiedAt: agoIso(60 * 5),
        verificationState: "valid",
      },
    ],
    games: [
      makeGame(1, { name: "艾尔登法环", cover: svgCover("#8a7cc9", "#241d40", "ELDEN"), installPath: "D:/SteamLibrary/steamapps/common/ELDEN RING/Game/eldenring.exe", steamAppId: "1245620", steamIntegrationUpdatedAt: agoIso(120), tags: ["角色扮演", "魂类"], playTime: 5480, lastPlayed: agoIso(130), lastSync: { status: "success", message: "同步完成", uploaded: 128e6, downloaded: 0, conflicts: 0, syncedAt: agoIso(128) }, backupCount: 12 }),
      makeGame(2, { name: "星露谷物语", cover: svgCover("#69a06f", "#1c3a2a", "STARDEW"), installPath: "D:/SteamLibrary/steamapps/common/Stardew Valley/Stardew Valley.exe", steamAppId: "413150", steamIntegrationUpdatedAt: agoIso(90), tags: ["模拟经营", "像素"], playTime: 9210, lastPlayed: agoIso(60 * 26), lastSync: { status: "conflict", message: "本地与云端均有修改", uploaded: 0, downloaded: 0, conflicts: 1, syncedAt: agoIso(70) }, backupCount: 34 }),
      makeGame(3, { name: "哈迪斯 II", cover: svgCover("#d97757", "#4c1f30", "HADES II"), isSteam: false, tags: ["Roguelike", "动作"], playTime: 2130, lastPlayed: agoIso(8), backupCount: 8 }),
      makeGame(4, { name: "空洞骑士：丝之歌", cover: svgCover("#5f93bd", "#122a44", "SILKSONG"), tags: ["银河恶魔城", "动作"], playTime: 1240, lastPlayed: agoIso(60 * 74), lastSync: { status: "success", message: "同步完成", uploaded: 0, downloaded: 4.2e6, conflicts: 0, syncedAt: agoIso(60 * 74) }, backupCount: 21 }),
      makeGame(5, { name: "博德之门 3", cover: svgCover("#a678b8", "#301a42", "BG3"), tags: ["角色扮演", "CRPG"], playTime: 15320, lastPlayed: agoIso(60 * 24 * 9), backupCount: 17 }),
      makeGame(6, { name: "泰拉瑞亚", cover: svgCover("#7aa869", "#243d1e", "TERRARIA"), tags: ["沙盒", "像素"], playTime: 3450, lastPlayed: agoIso(60 * 24 * 21), backupCount: 9 }),
      makeGame(7, { name: "赛博朋克 2077", cover: svgCover("#c9b458", "#33291a", "CP2077"), tags: ["角色扮演", "开放世界"], playTime: 6110, lastPlayed: agoIso(60 * 24 * 40), backupCount: 14 }),
      makeGame(8, { name: "尚未配置的游戏", noPath: true, isSteam: false, tags: [], playTime: 0, lastPlayed: null, backupCount: 0 }),
      makeGame(9, { name: "Hades", cover: svgCover("#d97757", "#4c1f30", "HADES"), installPath: "E:/Steam/steamapps/common/Hades/x64/Hades.exe", savePath: "C:/Users/player/Saves/Hades", steamAppId: "1145360", managementDisabled: true, steamIntegrationUpdatedAt: agoIso(45), tags: ["Roguelike"], playTime: 4820, lastPlayed: agoIso(60 * 24 * 60), backupCount: 19 }),
    ],
    preferences: {
      autoSyncOnLaunch: true,
      startupSyncMode: "smart",
      conflictPolicy: "manual",
      backgroundSyncIntervalSeconds: 60,
      gameCardMode: "classic",
      gameCardModeUpdatedAt: agoIso(60),
      defaultInstallDir: "",
      defaultSaveDir: "",
      defaultSteamInstallDir: "",
      defaultSteamSaveDir: "",
      defaultThirdInstallDir: "",
      defaultThirdSaveDir: "",
      rawgApiKey: "demo-key",
      steamGridDbApiKey: "",
      favoriteGames: ["g-1", "g-3"],
      tagOrder: ["角色扮演", "动作", "像素"],
      pinnedTags: ["角色扮演", "像素"],
      sidebarNavOrder: [],
    },
    activities: [
      { id: "a-1", gameId: "g-1", gameName: "艾尔登法环", accountId: "acc-1", status: "success", message: "本地 → 云端，用时 6.1s", uploaded: 128e6, downloaded: 0, conflicts: 0, startedAt: agoIso(128), endedAt: agoIso(128) },
      { id: "a-2", gameId: "g-2", gameName: "星露谷物语", accountId: "acc-1", status: "conflict", message: "本地与云端均有修改，等待手动选择", uploaded: 0, downloaded: 0, conflicts: 1, startedAt: agoIso(70), endedAt: agoIso(70) },
      { id: "a-3", gameId: "g-4", gameName: "空洞骑士：丝之歌", accountId: "acc-1", status: "success", message: "云端 → 本地，用时 2.4s", uploaded: 0, downloaded: 4.2e6, conflicts: 0, startedAt: agoIso(60 * 74), endedAt: agoIso(60 * 74) },
      { id: "a-4", gameId: "g-7", gameName: "赛博朋克 2077", accountId: "acc-2", status: "failed", message: "网络错误，上传中断", uploaded: 0, downloaded: 0, conflicts: 0, startedAt: agoIso(60 * 30), endedAt: agoIso(60 * 30) },
    ],
    recoveryStatus: { hasRecoveryPassword: false, remoteCatalogAvailable: true, pendingCredentialBackup: false, lastCatalogSyncAt: agoIso(12) },
    catalogSync: { dirty: false, initialPullCompleted: true, lastKnownRevision: 42, lastSuccessAt: agoIso(12) },
    storageMigration: options.initialStorageMigration ? clone(options.initialStorageMigration) : null,
  };

  const activeMockGames = () => state.games.filter((game) => !game.managementDisabled);
  const steamGameForApp = (appId) =>
    state.games.find((game) => game.isSteam && String(game.steamAppId || "") === String(appId || ""));
  const steamInstallationForApp = (appId) =>
    steamInstallations.find((item) => item.appId === String(appId || ""));
  const steamPath = (installDir, relativePath) =>
    `${String(installDir || "").replace(/[\\/]+$/, "")}/${String(relativePath || "").replace(/^[\\/]+/, "")}`;
  const discoverableSteamItems = () =>
    steamInstallations.map(({ candidates: _candidates, saveDirectoryHint: _saveDirectoryHint, ...installation }) => {
      const game = steamGameForApp(installation.appId);
      return {
        ...installation,
        managedGameId: game?.id || "",
        managementState: game ? (game.managementDisabled ? "historical" : "managed") : "none",
        associationSource: game ? "app-id" : "none",
      };
    });

  const backupsByGame = new Map();
  const ensureBackups = (gameId) => {
    if (!backupsByGame.has(gameId)) {
      const game = state.games.find((g) => g.id === gameId);
      const n = Math.min(game?.backupCount || 0, 6);
      const list = [];
      for (let i = 0; i < n; i++) {
		const filename = `${gameId}-backup-${i}.zip`;
        const availability = i === 1 ? "unavailable" : i === 2 ? "unknown" : "available";
        list.push({
		  id: `dev-1:${filename}`,
          gameId,
          type: i % 3 === 0 ? "manual" : "auto",
          name: i % 3 === 0 ? `通关前备份 ${i}` : "",
		  filename,
          size: availability === "available" ? 40e6 + i * 7e6 : 0,
          storageAccountId: availability === "unknown" ? "missing-account" : "acc-1",
          createdAt: agoIso(60 * (i * 9 + 3)),
          sourceDeviceId: "dev-1",
          localExists: availability === "available" && i % 2 === 0,
          cloudExists: availability === "available",
          availability,
        });
      }
      backupsByGame.set(gameId, list);
    }
    return backupsByGame.get(gameId);
  };

  const snapshot = () => clone({ state, dataDir: "C:/Users/player/AppData/Roaming/GameSync", schemaVersion: 7 });

  const resolvedConflicts = new Set();
  let launchChoiceServed = false;

  const runSaveSync = (game, conflictChoice = "") => {
    let result;
    if (game.sync?.enabled === false) {
      result = { status: "disabled", message: "该游戏已禁用存档同步", uploaded: 0, downloaded: 0, conflicts: 0 };
    } else if (!game.savePath) {
      result = { status: "unconfigured", message: "当前设备未配置存档目录", uploaded: 0, downloaded: 0, conflicts: 0 };
    } else if (game.mockSyncFailure) {
      result = { status: "failed", message: String(game.mockSyncFailure), uploaded: 0, downloaded: 0, conflicts: 0 };
    } else if (game.name.includes("星露谷") && !conflictChoice && !resolvedConflicts.has(game.id)) {
      result = { status: "conflict", message: "本地与云端均有修改，请选择保留哪一侧", uploaded: 0, downloaded: 0, conflicts: 1 };
    } else {
      if (conflictChoice) resolvedConflicts.add(game.id);
      result = {
        status: "success",
        message: conflictChoice ? `已按「${conflictChoice === "local" ? "保留本地" : "保留云端"}」完成同步` : "同步完成",
        uploaded: 23e6,
        downloaded: 0,
        conflicts: 0,
      };
    }

    game.lastSync = { ...result, syncedAt: nowIso() };
    if (result.status === "success" || result.status === "conflict" || result.status === "failed") {
      state.activities.unshift({
        id: `a-${Date.now()}-${game.id}`,
        gameId: game.id,
        gameName: game.name,
        accountId: game.storageAccountId || "acc-1",
        ...result,
        startedAt: nowIso(),
        endedAt: nowIso(),
      });
    }
    return { gameId: game.id, gameName: game.name, ...result };
  };

  const rawgResult = (i, name) => ({
    id: 9000 + i,
    name,
    slug: name.toLowerCase().replaceAll(" ", "-"),
    released: `201${i % 10}-0${(i % 8) + 1}-15`,
    coverPath: svgCover(["#8a7cc9", "#d97757", "#5f93bd", "#69a06f"][i % 4], "#22203a", name.slice(0, 7)),
    coverOptions: [0, 1, 2].map((k) => svgCover(["#8a7cc9", "#d97757", "#5f93bd"][k], "#1c1a2e", `${name.slice(0, 5)} ${k + 1}`)),
    rating: 4 + (i % 10) / 10,
    metacritic: 78 + (i % 20),
  });

  let storageMigration = state.storageMigration
    ? {
        transactionId: state.storageMigration.transactionId,
        request: clone(options.initialStorageMigrationRequest || { existingAccountId: state.storageMigration.targetAccountId }),
      }
    : null;
  let cancelCleanupFailures = Math.max(0, Number(options.cancelCleanupFailures) || 0);

  const impl = {
    async Bootstrap() {
      await delay(420);
      return snapshot();
    },
    async IsFirstLaunch() {
      return new URLSearchParams(location.search).has("welcome");
    },
    async GetAppInfo() {
      return { version: "0.9.0-mock", commit: "abc1234", buildDate: nowIso(), updateChannel: "stable", updateRepo: "", updateManifestUrl: "", platform: "windows/amd64" };
    },
    async GetUpdateCheckState() {
      return { status: "succeeded", result: clone(mockUpdateResult), checkedAt: nowIso() };
    },
    async ResolveCoverSource(ref) {
      await delay(90);
      const game = state.games.find((g) => g.id === ref);
      return game?.coverPath || "";
    },
    async DiscoverSteamGames() {
      await delay(520);
      if (steamScenario === "missing") {
        return {
          found: false,
          steamRoot: "",
          items: [],
          warnings: [],
          skippedManifests: 0,
          classificationAvailable: false,
        };
      }
      if (steamScenario === "empty") {
        return {
          found: true,
          steamRoot: "C:/Program Files (x86)/Steam",
          items: [],
          warnings: [],
          skippedManifests: 0,
          classificationAvailable: true,
        };
      }
      const partial = steamScenario === "partial";
      const items = discoverableSteamItems().map((item) =>
        partial ? { ...item, appType: "unknown" } : item,
      );
      return clone({
        found: true,
        steamRoot: "C:/Program Files (x86)/Steam",
        items,
        warnings: partial ? ["一个 Steam 库不可读，已继续扫描其他库。", "本地应用类型索引不可用，列表可能包含工具。"] : [],
        skippedManifests: partial ? 2 : 0,
        classificationAvailable: !partial,
      });
    },
    async ListSteamExecutableCandidates(appId) {
      await delay(260);
      const installation = steamInstallationForApp(appId);
      if (!installation) throw new Error("Steam 游戏已移动或卸载，请刷新列表");
      return installation.candidates.map((relativePath) => ({
        path: steamPath(installation.installDir, relativePath),
        relativePath,
      }));
    },
    async ResolveSteamSaveDirectoryHint(appId) {
      await delay(120);
      const installation = steamInstallationForApp(appId);
      if (!installation) throw new Error("Steam 游戏已移动或卸载，请刷新列表");
      return installation.saveDirectoryHint || "";
    },
    async ManageSteamGame(request) {
      await delay(420);
      const appId = String(request?.appId || "");
      const installation = steamInstallationForApp(appId);
      if (!installation) throw new Error("Steam 游戏已移动或卸载，请刷新列表");
      const currentItem = discoverableSteamItems().find((item) => item.appId === appId);
      if (
        !currentItem ||
        request?.expectedManagedGameId !== currentItem.managedGameId ||
        request?.expectedManagementState !== currentItem.managementState ||
        request?.expectedAssociationSource !== currentItem.associationSource
      ) {
        throw new Error("Steam 管理关联已变化，请刷新列表");
      }
      const executablePath = String(request?.executablePath || "").trim();
      const savePath = String(request?.savePath || "").trim();
      if (!/\.exe$/i.test(executablePath)) throw new Error("请选择有效的 Steam 游戏启动文件");
      if (!executablePath.toLowerCase().startsWith(`${installation.installDir.toLowerCase()}/`)) {
        throw new Error("启动文件必须位于该 Steam 游戏安装目录内");
      }
      if (!savePath) throw new Error("请选择存档目录");
      if (!new Set(["manual", "local", "remote"]).has(request?.conflictStrategy)) {
        throw new Error("请选择有效的冲突策略");
      }
      if (request?.syncEnabled) {
        const account = state.accounts.find(
          (candidate) => candidate.id === request.storageAccountId && candidate.enabled,
        );
        if (!account) throw new Error("启用同步时请选择有效账号");
      }

      let game = steamGameForApp(appId);
      if (!game) {
        game = makeGame(Date.now(), {
          name: installation.name,
          installPath: executablePath,
          savePath,
          cover: installation.coverPath,
          isSteam: true,
          steamAppId: appId,
          steamIntegrationUpdatedAt: nowIso(),
          tags: [],
          playTime: 0,
          lastPlayed: null,
          backupCount: 0,
        });
        game.id = `g-steam-${appId}`;
        state.games.push(game);
      }
      game.name = installation.name;
      game.isSteam = true;
      game.steamAppId = appId;
      game.managementDisabled = false;
      game.steamIntegrationUpdatedAt = nowIso();
      game.installPath = executablePath;
      game.savePath = savePath;
      if (!game.coverPath) game.coverPath = installation.coverPath;
      game.storageAccountId = String(request?.storageAccountId || "");
      game.backupStorageAccountId = game.backupStorageAccountId || game.storageAccountId;
      game.sync = {
        enabled: Boolean(request?.syncEnabled),
        includePatterns: game.sync?.includePatterns || [],
        excludePatterns: game.sync?.excludePatterns || [],
        conflictStrategy: request?.conflictStrategy || "manual",
      };
      state.catalogSync = { ...state.catalogSync, dirty: true };
      return snapshot();
    },
    async UnmanageSteamGame(request) {
      await delay(360);
      const game = state.games.find(
        (candidate) =>
          candidate.id === String(request?.gameId || "") &&
          String(candidate.steamAppId || "") === String(request?.appId || ""),
      );
      if (!game) throw new Error("Steam 管理关联已变化，请刷新列表");
      game.managementDisabled = true;
      game.steamIntegrationUpdatedAt = nowIso();
      state.catalogSync = { ...state.catalogSync, dirty: true };
      return snapshot();
    },
    async SaveGame(game) {
      await delay(350);
      const idx = state.games.findIndex((g) => g.id === game.id);
      if (idx >= 0) state.games[idx] = { ...state.games[idx], ...game };
      else state.games.push({ ...makeGame(Date.now()), ...game, id: game.id || `g-${Date.now()}` });
      return snapshot();
    },
    async RequestDeleteGame(id) {
      await delay(200);
      emit("game:delete_queued", { id, name: state.games.find((g) => g.id === id)?.name });
      setTimeout(() => {
        state.games = state.games.filter((g) => g.id !== id);
        emit("game:delete_succeeded", { id });
        emit("state:updated", clone(state));
      }, 1400);
    },
    async DeleteGame(id) {
      await delay(300);
      state.games = state.games.filter((g) => g.id !== id);
      return snapshot();
    },
    async ReorderGames(ids) {
      await delay(150);
      state.games.sort((a, b) => ids.indexOf(a.id) - ids.indexOf(b.id));
      return snapshot();
    },
    async RunSync({ gameId, conflictChoice }) {
      const game = state.games.find((g) => g.id === gameId);
      if (!game) return snapshot();
      if (game.managementDisabled) throw new Error("该游戏已退出 GameSync 管理");
      emit("cover:sync_state", { gameId, status: "syncing", message: "正在同步游戏封面" });
      emit("cover:sync_state", {
        gameId,
        status: game.mockCoverPending ? "pending" : "skipped",
        message: game.mockCoverPending ? String(game.mockCoverPending) : "",
      });
      emit("sync:progress", { gameId, message: `正在比对 ${game.name} 的存档…` });
      await delay(900);
      runSaveSync(game, conflictChoice);
      return snapshot();
    },
    async RunSyncAll() {
      emit("sync:progress", { message: "正在同步游戏库与封面…" });
      await delay(900);
      const saves = [];
      const activeGames = activeMockGames();
      for (const game of activeGames) {
        emit("sync:progress", { gameId: game.id, message: `正在比对 ${game.name} 的存档…` });
        saves.push(runSaveSync(game));
      }
      state.catalogSync = {
        ...state.catalogSync,
        dirty: false,
        lastKnownRevision: (Number(state.catalogSync?.lastKnownRevision) || 0) + 1,
        lastSuccessAt: nowIso(),
      };
      const covers = activeGames.map((game) => ({
        gameId: game.id,
        gameName: game.name,
        status: game.mockCoverPending ? "pending" : "skipped",
        message: game.mockCoverPending ? String(game.mockCoverPending) : game.coverPath ? "封面内容未变化" : "未配置封面",
      }));
      for (const cover of covers) {
        emit("cover:sync_state", {
          gameId: cover.gameId,
          status: cover.status,
          message: cover.message,
        });
      }
      return {
        snapshot: snapshot(),
        catalog: { status: "success", revision: state.catalogSync.lastKnownRevision },
        covers,
        saves: clone(saves),
        stats: {
          enumeratedGames: activeGames.filter((game) => game.savePath && game.sync?.enabled !== false).length,
          stattedFiles: 0,
          hashedFiles: 0,
          uploadedObjects: saves.filter((result) => result.status === "success").length,
          downloadedObjects: 0,
        },
      };
    },
    async PrepareGameLaunch(gameId, conflictChoice) {
      const managedGame = state.games.find((game) => game.id === gameId);
      if (managedGame?.managementDisabled) throw new Error("该游戏已退出 GameSync 管理");
      await delay(700);
      if (!launchChoiceServed && !conflictChoice && state.games.find((g) => g.id === gameId)?.name.includes("哈迪斯")) {
        launchChoiceServed = true;
        return { status: "needs_choice", message: "云端存在更新的存档（来自 LAPTOP-B），请选择保留哪一侧。" };
      }
      return { status: "ready", message: "启动前存档检查完成", snapshot: snapshot() };
    },
    async LaunchAndMonitorGame(gameId) {
      await delay(400);
      const game = state.games.find((g) => g.id === gameId);
      if (game?.managementDisabled) throw new Error("该游戏已退出 GameSync 管理");
      // 可测钩子：无启动路径的游戏模拟"进程监控超时"（真实后端 60s 扫不到进程，
      // 不发 game:started/ended，不记时长不备份；控制台 __gs.api 可直接触发）
      if (game && !game.installPath) {
        setTimeout(() => emit("game:monitor_timeout", { gameId }), 3000);
        return;
      }
      emit("game:started", gameId);
      setTimeout(() => {
        if (game) {
          game.playTime = (game.playTime || 0) + 12;
          game.lastPlayed = nowIso();
        }
        emit("game:ended", { gameId });
        emit("game:backup_starting", gameId);
        setTimeout(() => {
          if (game) game.backupCount = (game.backupCount || 0) + 1;
          backupsByGame.delete(gameId);
          emit("game:backup_success", gameId);
          emit("state:updated", clone(state));
        }, 2000);
      }, 6000);
    },
    async GetGameBackups(gameId) {
      await delay(500);
      const backups = clone(ensureBackups(gameId));
      const partial = backups.some((backup) => backup.availability === "unknown");
      return {
        backups,
        partial,
        message: partial ? "部分备份账号暂时无法读取，未知状态的记录仍会保留" : "",
        failedAccounts: partial ? ["missing-account"] : [],
      };
    },
    async CreateGameBackup(gameId, backupType, name) {
      await delay(1200);
      const list = ensureBackups(gameId);
      const filename = `${gameId}-${Date.now()}.zip`;
      list.unshift({
        id: `dev-1:${filename}`,
        gameId,
        type: backupType || "manual",
        name: name || "",
        filename,
        size: 52e6,
        storageAccountId: "acc-1",
        createdAt: nowIso(),
        sourceDeviceId: "dev-1",
        status: "pending_upload",
        localExists: true,
        cloudExists: false,
        availability: "available",
      });
      const game = state.games.find((g) => g.id === gameId);
      if (game) game.backupCount = (game.backupCount || 0) + 1;
      const created = list[0];
      setTimeout(() => {
        const current = ensureBackups(gameId).find((backup) => backup.id === created.id);
        if (!current) return;
        current.status = "ready";
        current.cloudExists = true;
        emit("game:backup_upload_succeeded", {
          id: gameId,
          backupId: current.id,
          filename: current.filename,
        });
      }, 300);
      return clone(list[0]);
    },
    async RestoreGameBackup(gameId, backupId) {
	  await delay(1100);
	  const backup = ensureBackups(gameId).find((item) => item.id === backupId);
	  if (backup?.availability === "unavailable") throw new Error("备份文件不可用");
	},
    async CleanupUnavailableGameBackup(gameId, backupId) {
      await delay(300);
      const list = ensureBackups(gameId);
      const backup = list.find((item) => item.id === backupId);
      if (!backup) return;
      if (backup.availability === "unknown") throw new Error("云端状态未知，无法安全清理记录");
      if (backup.availability !== "unavailable") throw new Error("备份文件仍然存在，无法清理记录");
      backupsByGame.set(gameId, list.filter((item) => item.id !== backupId));
      const game = state.games.find((item) => item.id === gameId);
      if (game && game.backupCount > 0) game.backupCount -= 1;
      emit("state:updated", clone(state));
    },
    async DeleteGameBackup(gameId, backupId) {
	  await delay(600);
	  const backup = ensureBackups(gameId).find((b) => b.id === backupId);
	  backupsByGame.set(gameId, ensureBackups(gameId).filter((b) => b.id !== backupId));
	  const game = state.games.find((g) => g.id === gameId);
	  if (game && game.backupCount > 0) game.backupCount -= 1;
	  emit("game:backup_delete_succeeded", { id: gameId, backupId, filename: backup?.filename || "" });
	},
    async SaveAccount(account) {
      await delay(420);
      const idx = state.accounts.findIndex((candidate) => candidate.id === account.id);
      const current = idx >= 0 ? state.accounts[idx] : {};
      const payload = webdavAccountPayload(current, account);
      const missing = firstMissingWebdavField(payload);
      if (missing) throw new Error(`请填写 ${missing[1]}`);
      const duplicate = state.accounts.find(
        (candidate, index) => index !== idx && sameWebdavNamespace(candidate, payload),
      );
      if (duplicate) throw new Error("该 WebDAV 同步空间已经存在");
      if (idx >= 0) {
        state.accounts[idx] = { ...current, ...payload };
      }
      else {
        const isPrimary = state.accounts.length === 0;
        state.accounts.push({
          ...payload,
          id: `acc-${Date.now()}`,
          name: isPrimary ? "WebDAV 主连接" : `WebDAV 备用连接 ${state.accounts.length}`,
          isPrimary,
          enabled: isPrimary,
          usedBytes: 0,
          verificationState: "unverified",
        });
      }
      return snapshot();
    },
    async DeleteAccount(id) {
      await delay(300);
      state.accounts = state.accounts.filter((a) => a.id !== id);
      return snapshot();
    },
    async VerifyAccount(id) {
      await delay(1300);
      const acc = state.accounts.find((a) => a.id === id);
      if (acc) {
        acc.verificationState = "valid";
        acc.lastVerifiedAt = nowIso();
        acc.lastError = "";
      }
      return snapshot();
    },
    async SavePreferences(prefs) {
      await delay(220);
      state.preferences = { ...state.preferences, ...prefs };
      return snapshot();
    },
    async UpdateTagOrder(order) {
      await delay(150);
      state.preferences.tagOrder = order;
      return snapshot();
    },
    async UpdateSidebarNavOrder(order) {
      await delay(150);
      state.preferences.sidebarNavOrder = order;
      return snapshot();
    },
    async SearchRAWGGames(q) {
      await delay(750);
      if (!state.preferences.rawgApiKey) throw new Error("未配置 RAWG API Key");
      return [1, 2, 3, 4].map((i) => rawgResult(i, `${q} Result ${i}`));
    },
    async GetRAWGGame(id) {
      await delay(600);
      const r = rawgResult(id % 10, `RAWG Game ${id}`);
      return { rawgId: id, rawgSlug: r.slug, rawgUrl: "https://rawg.io", name: r.name, coverPath: r.coverPath, coverOptions: r.coverOptions, description: "这是一段来自 RAWG 的示例简介。黑暗奇幻世界中的动作冒险，探索、战斗与成长。\n\n支持多结局与丰富的支线。", released: r.released, rating: r.rating, ratingTop: 5, metacritic: r.metacritic, genres: ["动作", "角色扮演"], platforms: ["PC"], developers: ["Mock Studio"], publishers: ["Mock Pub"], website: "https://example.com", rawgTags: ["Singleplayer", "Souls-like", "Dark Fantasy", "Atmospheric"] };
    },
    async SearchSteamGridDBGames(q) {
      await delay(750);
      if (!state.preferences.steamGridDbApiKey) throw new Error("未配置 SteamGridDB API Key");
      return [1, 2].map((i) => ({ id: i, name: `${q} Grid ${i}`, types: ["static"], verified: i === 1, coverPath: svgCover("#3d5a92", "#141b2e", `GRID ${i}`), coverOptions: [0, 1, 2, 3].map((k) => svgCover(["#3d5a92", "#8a7cc9", "#d97757", "#69a06f"][k], "#10131f", `G${i}-${k}`)) }));
    },
    async PickFile(request) {
      await delay(300);
      if (String(request?.title || "").includes("Steam 游戏启动文件")) {
        const directory = String(request?.defaultDirectory || "").replace(/[\\/]+$/, "");
        return `${directory}/game.exe`;
      }
      return "D:/Games/demo/start.exe";
    },
    async PickFolder(request) {
      await delay(300);
      if (String(request?.title || "").includes("Steam 游戏路径")) return "D:/SteamLibrary/steamapps/common";
      if (String(request?.title || "").includes("Steam 游戏存档")) {
        return String(request?.defaultDirectory || "").trim() || "C:/Users/player/SteamSaves";
      }
      if (String(request?.title || "").includes("第三方游戏路径")) return "D:/Games";
      return "C:/Users/player/Saves/demo";
    },
    async OpenPath() {},
    async ExportAppBackup() {
      await delay(500);
    },
    async ImportAppBackup() {
      await delay(900);
    },
    async ExportWindowState() {
      return "{}";
    },
    async RestoreFromPrimary() {
      await delay(1200);
      return snapshot();
    },
    async SetRecoveryPassword() {
      await wait(400);
      state.recoveryStatus.hasRecoveryPassword = true;
      return snapshot();
    },
    // WebDAV 到 WebDAV 迁移：事件阶段与真实迁移协调器保持一致。
    async SwitchStoragePrimary(request) {
      if (!state.recoveryStatus.hasRecoveryPassword) throw new Error("恢复密码不能为空");
      const existingId = String(request?.existingAccountId || "").trim();
      const hasNew = Boolean(request?.newAccount);
      if (Boolean(existingId) === hasNew) throw new Error("请选择一个已有连接或填写一个新连接");

      const current = state.accounts.find((account) => account.isPrimary);
      const stored = existingId ? state.accounts.find((account) => account.id === existingId) : null;
      if (existingId && !stored) throw new Error("未找到对应的 WebDAV 连接");
      const account = webdavAccountPayload(
        existingId ? stored : { ...request.newAccount, id: `acc-${Date.now()}` },
      );
      const missing = firstMissingWebdavField(account);
      if (missing) throw new Error(`请填写 ${missing[1]}`);
      if (!current) throw new Error("当前 WebDAV 主连接不存在");
      if (sameWebdavNamespace(account, current)) throw new Error("目标 WebDAV 必须是另一个同步空间");

      const emitStage = (stage, message, current = 0, total = 0) =>
        emit("storage:switch_progress", { stage, message, current, total });
      emitStage("verify", "正在验证新存储账号的连通性与可写性...");
      await wait(600);
      const activeGames = activeMockGames();
      emitStage("source_sync", "正在同步当前连接中的游戏数据...", 1, Math.max(activeGames.length, 1));
      await wait(500);
      if (!request?.useLocalData) {
        const transactionId = `migration-${Date.now()}`;
        storageMigration = { transactionId, request: clone(request) };
        state.storageMigration = {
          transactionId,
          sourceAccountId: current.id,
          targetAccountId: account.id,
          phase: "copying",
          generation: 2,
          items: [],
          conflictGameId: activeGames[0]?.id || "",
          lastError: "目标存储已有数据",
          updatedAt: nowIso(),
        };
        return { snapshot: snapshot(), status: "paused", transactionId, conflictGameId: activeGames[0]?.id || "", message: "目标存储已有数据，请取消切换或使用本地数据。" };
      }

      emitStage("inventory", "正在生成存档、封面和历史备份清单...");
      await wait(350);
      const targets = activeGames.filter((game) => game.savePath && game.sync?.enabled !== false);
      const total = Math.max(targets.length, 1);
      for (const [index, game] of targets.entries()) {
        emitStage("copy", `正在迁移「${game.name}」的数据...`, index + 1, total);
        await wait(320);
      }
      emitStage("target", "正在发布并复核目标端目录...");
      await wait(350);
      emitStage("handoff", "正在提交存储连接交接...");
      await wait(350);
      emitStage("commit", "正在切换本地连接和同步路由...");
      await wait(300);
      for (const acc of state.accounts) {
        acc.enabled = false;
        acc.isPrimary = false;
      }
      const next = {
        ...account,
        name: account.name || "WebDAV 主连接",
        isPrimary: true,
        enabled: true,
        usedBytes: 0,
        lastVerifiedAt: nowIso(),
        verificationState: "valid",
        lastError: "",
      };
      const existingIndex = state.accounts.findIndex((candidate) => candidate.id === next.id);
      if (existingIndex >= 0) state.accounts[existingIndex] = next;
      else state.accounts.unshift(next);
      let secondaryNumber = 0;
      for (const candidate of state.accounts) {
        candidate.name = candidate.id === next.id ? "WebDAV 主连接" : `WebDAV 备用连接 ${++secondaryNumber}`;
      }
      for (const game of activeGames) {
        game.storageAccountId = next.id;
        game.backupStorageAccountId = next.id;
        game.anchor = { lastRemoteVersion: 0, lastManifest: null };
      }
      for (const [index, game] of targets.entries()) {
        emitStage("sync", `正在新连接同步「${game.name}」...`, index + 1, total);
        await wait(420);
        game.lastSync = { status: "success", message: "目标连接首次同步完成", uploaded: 18e6, downloaded: 0, conflicts: 0, syncedAt: nowIso() };
        state.activities.unshift({ id: `a-${Date.now()}-${index}`, gameId: game.id, gameName: game.name, accountId: next.id, status: "success", message: "存储切换：目标连接首次同步", uploaded: 18e6, downloaded: 0, conflicts: 0, startedAt: nowIso(), endedAt: nowIso() });
      }
      emitStage("done", "存储切换完成");
      storageMigration = null;
      state.storageMigration = null;
      emit("state:updated", clone(state));
      return { snapshot: snapshot(), status: "completed", transactionId: `migration-${Date.now()}`, message: "存储切换完成" };
    },
    async ResumeStorageMigration(request) {
      if (!state.recoveryStatus.hasRecoveryPassword) throw new Error("恢复密码不能为空");
      if (!storageMigration || storageMigration.transactionId !== request?.transactionId) throw new Error("迁移事务已变化");
      if (state.storageMigration?.phase === "cancel_pending_cleanup") {
        throw new Error("迁移取消正在等待收尾，请重试取消操作");
      }
      if (state.storageMigration?.targetChanged && request?.conflictChoice !== "local") {
        return {
          snapshot: snapshot(),
          status: "target_changed",
          transactionId: storageMigration.transactionId,
          message: state.storageMigration.lastError || "目标 WebDAV 在迁移期间发生变化，请重新确认后再继续",
        };
      }
      const unavailableItems = (state.storageMigration?.items || []).filter(
        (item) => item?.status === "unavailable" && !item?.discarded,
      );
      if (unavailableItems.length && !request?.discardUnavailableBackups) {
        return {
          snapshot: snapshot(),
          status: "unavailable_backups",
          transactionId: storageMigration.transactionId,
          message: `有 ${unavailableItems.length} 个历史备份不可用，请明确处理后再继续`,
        };
      }
      if (request?.discardUnavailableBackups && unavailableItems.length) {
        state.storageMigration.items = state.storageMigration.items.filter(
          (item) => !(item?.status === "unavailable" && !item?.discarded),
        );
      }
      if (state.storageMigration?.conflictGameId && request?.conflictChoice !== "local") {
        return { snapshot: snapshot(), status: "retryable", transactionId: storageMigration.transactionId, message: "请选择使用本地数据后继续。" };
      }
      if (request?.conflictChoice === "local" && state.storageMigration) {
        state.storageMigration.targetChanged = false;
        state.storageMigration.conflictGameId = "";
        state.storageMigration.lastError = "";
      }
      const pending = storageMigration;
      storageMigration = null;
      return impl.SwitchStoragePrimary({ ...pending.request, useLocalData: true });
    },
    async CancelStorageMigration(transactionId) {
      if (!storageMigration || storageMigration.transactionId !== transactionId) throw new Error("迁移事务已变化");
      if (cancelCleanupFailures > 0) {
        cancelCleanupFailures -= 1;
        state.storageMigration.phase = "cancel_pending_cleanup";
        state.storageMigration.lastError = "目标端临时交接标记清理失败";
        state.storageMigration.updatedAt = nowIso();
        emit("state:updated", clone(state));
        throw new Error(state.storageMigration.lastError);
      }
      storageMigration = null;
      state.storageMigration = null;
      await wait(200);
      emit("state:updated", clone(state));
      return snapshot();
    },
    async CheckForUpdates() {
      await delay(1100);
      return clone(mockUpdateResult);
    },
    async DownloadUpdate(req) {
      await delay(1800);
      return { version: req.version, archivePath: "C:/temp/update.zip", sha256: "x", size: 48e6 };
    },
    async ApplyUpdateAndRestart() {
      await delay(400);
    },
  };

  // 背景目录同步状态心跳：对齐真实后端词表 queued → syncing → succeeded
  setTimeout(() => emit("catalog:sync_state", { status: "queued", message: "目录变更已排队" }), 900);
  setTimeout(() => emit("catalog:sync_state", { status: "syncing", message: "正在同步云端目录" }), 1700);
  setTimeout(() => emit("catalog:sync_state", { status: "succeeded", message: "云端目录已同步" }), 2600);

  return {
    on,
    call(name, ...args) {
      const fn = impl[name];
      if (!fn) return Promise.reject(new Error(`mock 未实现: ${name}`));
      return fn(...args);
    },
  };
}
