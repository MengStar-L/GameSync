import test from "node:test";
import assert from "node:assert/strict";

import {
  filterSteamItems,
  isSteamTool,
  isGameManagementActive,
  resolveSteamExecutablePath,
  sortSteamItems,
  steamSaveDialogDefault,
  steamManagedGameNeedsSetup,
  steamManagementMeta,
  summarizeSteamItems,
  validateSteamManageForm,
} from "./steam-library.js";

const items = [
  { appId: "20", name: "工具箱", appType: "tool", managementState: "none" },
  { appId: "30", name: "ELDEN RING 10", appType: "game", managementState: "managed" },
  { appId: "10", name: "Elden Ring 2", appType: "unknown", managementState: "historical" },
  { appId: "40", name: "星露谷物语", appType: "demo", managementState: "none" },
];

test("Steam search, management, and tool filters compose", () => {
  assert.deepEqual(
    filterSteamItems(items, { query: "ELDEN", management: "unmanaged" }).map((item) => item.appId),
    ["10"],
  );
  assert.deepEqual(
    filterSteamItems(items, { query: "星露" }).map((item) => item.appId),
    ["40"],
  );
  assert.deepEqual(
    new Set(filterSteamItems(items, { showTools: false }).map((item) => item.appId)),
    new Set(["10", "30", "40"]),
  );
  assert.deepEqual(
    new Set(filterSteamItems(items, { showTools: true }).map((item) => item.appId)),
    new Set(["10", "30", "20", "40"]),
  );
});

test("Steam sorting is natural and deterministic", () => {
  const sameName = [
    { appId: "2", name: "Game", appType: "game", managementState: "none" },
    { appId: "1", name: "Game", appType: "game", managementState: "none" },
  ];
  assert.deepEqual(filterSteamItems(sameName).map((item) => item.appId), ["1", "2"]);
  assert.deepEqual(sortSteamItems(sameName, "size").map((item) => item.appId), ["1", "2"]);
  assert.deepEqual(
    filterSteamItems(items, { query: "elden" }).map((item) => item.name),
    ["ELDEN RING 10", "Elden Ring 2"],
  );
});

test("Steam items sort managed games first without mutating discovery order", () => {
  const source = [
    { appId: "1", name: "Game 10", appType: "game", sizeOnDisk: 10, managementState: "none" },
    { appId: "2", name: "Game 2", appType: "game", sizeOnDisk: 30, managementState: "managed" },
    { appId: "3", name: "Game 1", appType: "game", sizeOnDisk: 20, managementState: "managed" },
    { appId: "4", name: "Game 0", appType: "game", sizeOnDisk: 200, managementState: "historical" },
  ];
  assert.deepEqual(sortSteamItems(source, "name").map((item) => item.appId), ["3", "2", "4", "1"]);
  assert.deepEqual(sortSteamItems(source, "size").map((item) => item.appId), ["2", "3", "4", "1"]);
  assert.deepEqual(source.map((item) => item.appId), ["1", "2", "3", "4"]);
});

test("Steam tool classification keeps games, demos, and unknown apps visible by default", () => {
  assert.equal(isSteamTool({ appType: "game" }), false);
  assert.equal(isSteamTool({ appType: "demo" }), false);
  assert.equal(isSteamTool({ appType: "unknown" }), false);
  assert.equal(isSteamTool({ appType: "tool" }), true);
  assert.equal(isSteamTool({ appType: "application" }), true);
});

test("Steam summaries ignore search filters but honor the tool toggle", () => {
  assert.deepEqual(summarizeSteamItems(items), { installed: 3, managed: 1 });
  assert.deepEqual(summarizeSteamItems(items, { showTools: true }), { installed: 4, managed: 1 });
});

test("historical Steam games look unjoined while retaining recovery context", () => {
  assert.deepEqual(steamManagementMeta("historical"), {
    managed: false,
    historical: true,
    badgeLabel: "未加入",
    badgeIcon: "plus",
    badgeTone: "unmanaged",
  });
  assert.deepEqual(steamManagementMeta("managed"), {
    managed: true,
    historical: false,
    badgeLabel: "已加入",
    badgeIcon: "check",
    badgeTone: "managed",
  });
});

test("archived games are inactive while legacy records remain active", () => {
  assert.equal(isGameManagementActive({}), true);
  assert.equal(isGameManagementActive({ managementDisabled: false }), true);
  assert.equal(isGameManagementActive({ managementDisabled: true }), false);
});

test("managed Steam records need setup only when a linked local path is missing", () => {
  const managed = { managementState: "managed" };
  const complete = { installPath: "E:/Steam/Game/game.exe", savePath: "C:/Saves/Game" };

  assert.equal(steamManagedGameNeedsSetup(managed, complete), false);
  assert.equal(steamManagedGameNeedsSetup(managed, { ...complete, installPath: "" }), true);
  assert.equal(steamManagedGameNeedsSetup(managed, { ...complete, savePath: "" }), true);
  assert.equal(steamManagedGameNeedsSetup(managed, { ...complete, savePath: "   " }), true);
  assert.equal(steamManagedGameNeedsSetup({ managementState: "none" }, {}), false);
  assert.equal(steamManagedGameNeedsSetup(managed, undefined), false);
});

test("Steam management form reports exact missing-field errors", () => {
  assert.deepEqual(
    validateSteamManageForm({ syncEnabled: true, conflictStrategy: "manual" }, ["acc-1"]),
    {
      executablePath: "请选择启动文件",
      savePath: "请选择存档目录",
      storageAccountId: "启用同步时请选择有效账号",
    },
  );
});

test("Steam management form accepts disabled sync without an account", () => {
  assert.deepEqual(
    validateSteamManageForm({
      executablePath: "D:/Steam/Game/game.exe",
      savePath: "C:/Users/player/Saves/Game",
      syncEnabled: false,
      storageAccountId: "",
      conflictStrategy: "manual",
    }),
    {},
  );
});

test("Steam management form rejects invalid executables, accounts, and strategies", () => {
  assert.deepEqual(
    validateSteamManageForm(
      {
        executablePath: "D:/Steam/Game/readme.txt",
        savePath: "C:/Users/player/Saves/Game",
        syncEnabled: true,
        storageAccountId: "disabled-account",
        conflictStrategy: "newest",
      },
      ["acc-1"],
    ),
    {
      executablePath: "启动文件必须是 .exe 文件",
      storageAccountId: "启用同步时请选择有效账号",
      conflictStrategy: "请选择冲突策略",
    },
  );
});

test("Steam executable defaults only when the current path is empty", () => {
  const candidates = [
    { path: "D:/Steam/Game/best.exe" },
    { path: "D:/Steam/Game/tool.exe" },
  ];

  assert.equal(resolveSteamExecutablePath("", candidates), "D:/Steam/Game/best.exe");
  assert.equal(
    resolveSteamExecutablePath("D:/Steam/Game/manual.exe", candidates),
    "D:/Steam/Game/manual.exe",
  );
  assert.equal(resolveSteamExecutablePath("", []), "");
  assert.equal(
    resolveSteamExecutablePath("", [{ path: "  " }, { path: "D:/Steam/Game/next.exe" }]),
    "D:/Steam/Game/next.exe",
  );
});

test("Steam save picker default follows current, hint, preference, then install directory", () => {
  assert.equal(
    steamSaveDialogDefault({
      savePath: "C:/Selected",
      hintPath: "C:/SteamHint",
      defaultSavePath: "C:/Preference",
      installDir: "D:/Install",
    }),
    "C:/Selected",
  );
  assert.equal(
    steamSaveDialogDefault({
      hintPath: "C:/SteamHint",
      defaultSavePath: "C:/Preference",
      installDir: "D:/Install",
    }),
    "C:/SteamHint",
  );
  assert.equal(
    steamSaveDialogDefault({ defaultSavePath: "C:/Preference", installDir: "D:/Install" }),
    "C:/Preference",
  );
  assert.equal(steamSaveDialogDefault({ installDir: "D:/Install" }), "D:/Install");
  assert.equal(steamSaveDialogDefault(), "");
});
