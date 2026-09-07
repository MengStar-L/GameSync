import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import { createMockBackend } from "./mock.js";

const apiSource = readFileSync(fileURLToPath(new URL("./api.js", import.meta.url)), "utf8");
const mockSource = readFileSync(fileURLToPath(new URL("./mock.js", import.meta.url)), "utf8");
const storeSource = readFileSync(fileURLToPath(new URL("./store.js", import.meta.url)), "utf8");
const steamViewSource = readFileSync(
  fileURLToPath(new URL("./views/steam.js", import.meta.url)),
  "utf8",
);

const STEAM_BINDINGS = [
  "DiscoverSteamGames",
  "ListSteamExecutableCandidates",
  "ManageSteamGame",
  "ResolveSteamSaveDirectoryHint",
  "UnmanageSteamGame",
];

test("Steam Wails bindings and browser mocks stay in lockstep", () => {
  for (const name of STEAM_BINDINGS) {
    assert.match(apiSource, new RegExp(`"${name}"`), `${name} missing from api bindings`);
    assert.match(mockSource, new RegExp(`async\\s+${name}\\s*\\(`), `${name} missing from mock backend`);
  }
});

test("Steam history remains addressable without entering the active game library", () => {
  assert.match(storeSource, /allGames:\s*\(\)/);
  assert.match(storeSource, /gameRecord:\s*\(id\)/);
  assert.match(storeSource, /games:\s*\(\)[\s\S]*?isGameManagementActive/);
});

test("Steam management submissions carry the discovery association snapshot", () => {
  assert.match(steamViewSource, /expectedManagedGameId:\s*item\.managedGameId/);
  assert.match(steamViewSource, /expectedManagementState:\s*item\.managementState/);
  assert.match(steamViewSource, /expectedAssociationSource:\s*item\.associationSource/);
});

test("Steam save directory hints and picker defaults stay observable in the browser mock", async () => {
  const backend = createMockBackend();
  const hint = await backend.call("ResolveSteamSaveDirectoryHint", "367520");

  assert.equal(hint, "C:/Program Files (x86)/Steam/userdata/39746131/367520/remote");
  assert.equal(await backend.call("ResolveSteamSaveDirectoryHint", "999001"), "");
  assert.equal(
    await backend.call("PickFolder", {
      title: "选择「空洞骑士」Steam 游戏存档目录",
      defaultDirectory: hint,
    }),
    hint,
  );
});

test("clipboard writes use the Wails runtime with a browser fallback", () => {
  assert.match(apiSource, /ClipboardSetText/);
  assert.match(apiSource, /navigator\.clipboard\??\.writeText/);
});

test("Steam mock rejects every stale management association field before writing", async () => {
  const backend = createMockBackend();
  const discovery = await backend.call("DiscoverSteamGames");
  const item = discovery.items.find((candidate) => candidate.appId === "367520");
  const request = {
    appId: item.appId,
    executablePath: `${item.installDir}/hollow_knight.exe`,
    savePath: "C:/Users/player/Saves/Hollow Knight",
    syncEnabled: false,
    storageAccountId: "",
    conflictStrategy: "manual",
    expectedManagedGameId: item.managedGameId,
    expectedManagementState: item.managementState,
    expectedAssociationSource: item.associationSource,
  };

  for (const [field, staleValue] of [
    ["expectedManagedGameId", "stale-game"],
    ["expectedManagementState", "managed"],
    ["expectedAssociationSource", "app-id"],
  ]) {
    await assert.rejects(
      backend.call("ManageSteamGame", { ...request, [field]: staleValue }),
      /关联已变化/,
      `${field} mismatch must stop the write`,
    );
  }

  await assert.doesNotReject(backend.call("ManageSteamGame", request));
});
