import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import { backupPresentation } from "./backup-presentation.js";
import { createMockBackend } from "./mock.js";

const apiSource = readFileSync(fileURLToPath(new URL("./api.js", import.meta.url)), "utf8");
const bindingSource = readFileSync(
  fileURLToPath(new URL("../wailsjs/go/main/App.js", import.meta.url)),
  "utf8",
);
const bindingTypes = readFileSync(
  fileURLToPath(new URL("../wailsjs/go/main/App.d.ts", import.meta.url)),
  "utf8",
);
const bindingModels = readFileSync(
  fileURLToPath(new URL("../wailsjs/go/models.ts", import.meta.url)),
  "utf8",
);
const gameViewSource = readFileSync(
  fileURLToPath(new URL("./views/game.js", import.meta.url)),
  "utf8",
);
const storeSource = readFileSync(
  fileURLToPath(new URL("./store.js", import.meta.url)),
  "utf8",
);
const gameCss = readFileSync(
  fileURLToPath(new URL("../css/views/game.css", import.meta.url)),
  "utf8",
);

test("backup presentation keeps confirmed loss distinct from unknown cloud state", () => {
  assert.deepEqual(backupPresentation({ availability: "available", size: 1024 }), {
    availability: "available",
    sizeKnown: true,
    badgeLabel: "",
    badgeTone: "",
    canRestore: true,
    deleteLabel: "删除",
    cleanupOnly: false,
  });
  assert.deepEqual(backupPresentation({ availability: "unavailable" }), {
    availability: "unavailable",
    sizeKnown: false,
    badgeLabel: "文件不可用",
    badgeTone: "err",
    canRestore: false,
    deleteLabel: "清理记录",
    cleanupOnly: true,
  });
  assert.deepEqual(backupPresentation({ availability: "unknown" }), {
    availability: "unknown",
    sizeKnown: false,
    badgeLabel: "文件状态未知",
    badgeTone: "warn",
    canRestore: true,
    deleteLabel: "删除",
    cleanupOnly: false,
  });
  assert.equal(
    backupPresentation({ availability: "available", localExists: true, size: 0 }).sizeKnown,
    true,
    "an explicitly present empty backup remains a real 0 B file",
  );
});

test("legacy backup payloads fail safe instead of being declared unavailable", () => {
  assert.equal(backupPresentation({ localExists: true }).availability, "available");
  assert.equal(backupPresentation({ cloudExists: true }).availability, "available");
  assert.equal(backupPresentation({ localExists: false, cloudExists: false }).availability, "unknown");
});

test("metadata cleanup stays in API, Wails bindings, and browser mock lockstep", () => {
  for (const source of [apiSource, bindingSource, bindingTypes]) {
    assert.match(source, /CleanupUnavailableGameBackup/);
  }
  assert.match(bindingModels, /availability:\s*string/);
  assert.match(bindingModels, /this\.availability = source\["availability"\]/);
});

test("game backup rows render backend availability without inferring loss from zero bytes", () => {
  assert.match(gameViewSource, /import \{ backupPresentation \}/);
  assert.match(gameViewSource, /restoreBtn\.disabled = deletePending \|\| !presentation\.canRestore/);
  assert.match(gameViewSource, /presentation\.sizeKnown \? fmtBytes\(b\.size\) : "—"/);
  assert.match(gameViewSource, /presentation\.cleanupOnly[\s\S]*?store\.actions\.cleanupUnavailableGameBackup/);
  assert.match(gameViewSource, /backupFailedAccounts = \[\.\.\.\(res\?\.failedAccounts \|\| \[\]\)\]/);
  assert.match(gameCss, /\.gd-bk-status/);
  assert.match(gameCss, /\.gd-bk-row\.is-unavailable/);
  assert.match(gameCss, /\.gd-bk-row\.is-unknown/);
});

test("queued backup deletion waits for backend events before mutating the list", () => {
  assert.match(gameViewSource, /pendingBackupDeletes\.add\(b\.id\)[\s\S]*?await store\.actions\.deleteGameBackup/);
  assert.match(
    gameViewSource,
    /onEvent\("game:backup_delete_succeeded"[\s\S]*?pendingBackupDeletes\.delete\(backupId\)[\s\S]*?filter\(\(backup\) => backup\.id !== backupId\)/,
  );
  assert.match(
    gameViewSource,
    /onEvent\("game:backup_delete_failed"[\s\S]*?pendingBackupDeletes\.delete\(backupId\)[\s\S]*?loadBackups\(\)/,
  );
  assert.match(gameViewSource, /deletePending \? "删除中" : presentation\.deleteLabel/);
  assert.doesNotMatch(
    gameViewSource,
    /await store\.actions\.deleteGameBackup\(gameId, b\.id\);\s*backups = \(backups \|\| \[\]\)\.filter/,
  );
});

test("game backup operations use stable coordinated store actions", () => {
  for (const action of [
    "getGameBackups",
    "createGameBackup",
    "restoreGameBackup",
    "cleanupUnavailableGameBackup",
    "deleteGameBackup",
  ]) {
    assert.match(gameViewSource, new RegExp(`store\\.actions\\.${action}`));
  }
  assert.doesNotMatch(
    gameViewSource,
    /api\.(?:Get|Create|Restore|CleanupUnavailable|Delete)GameBackup/,
  );
  assert.match(
    gameViewSource,
    /store\.actions\.createGameBackup\([\s\S]*?gameId,[\s\S]*?"manual",/,
  );
  assert.match(
    storeSource,
    /createGameBackup\(gameId, backupType, name\)[\s\S]*?api\.CreateGameBackup\(gameId, backupType, name\)/,
  );
  assert.match(storeSource, /getGameBackups\(gameId\)[\s\S]*?`backup:list:\$\{gameId\}`[\s\S]*?taskCoordinator\.runOnce\(taskId/);
  assert.match(storeSource, /createGameBackup\(gameId[\s\S]*?taskCoordinator\.runOnce\(`backup:create:\$\{gameId\}`/);
  assert.match(storeSource, /restoreGameBackup\(gameId, backupId\)[\s\S]*?taskCoordinator\.runOnce\(`backup:restore:\$\{backupId\}`/);
  assert.match(storeSource, /cleanupUnavailableGameBackup\(gameId, backupId\)[\s\S]*?taskCoordinator\.runOnce\([\s\S]*?`backup:cleanup:\$\{backupId\}`/);
  assert.match(storeSource, /deleteGameBackup\(gameId, backupId\)[\s\S]*?`backup:delete:\$\{backupId\}`[\s\S]*?taskCoordinator\.runOnce\(taskId/);
  assert.match(storeSource, /taskCoordinator\.isRunning\(taskId\)/);
  assert.match(
    storeSource,
    /setBackupTaskStatus\("delete", backupId, gameId, "queued"[\s\S]*?await api\.DeleteGameBackup\(gameId, backupId\)/,
  );
  assert.match(storeSource, /!taskCoordinator\.get\(uploadTaskId\)/);
});

test("game backup list reconciles upload events, including event-before-promise ordering", () => {
  assert.match(gameViewSource, /onEvent\("game:backup_upload_succeeded"/);
  assert.match(gameViewSource, /onEvent\("game:backup_upload_failed"/);
  assert.match(gameViewSource, /backupUploadStates\.set\(backupId, outcome\)/);
  assert.match(
    gameViewSource,
    /applyBackupUploadOutcome\(rec, backupUploadStates\.get\(rec\.id\)\)/,
  );
  assert.match(gameViewSource, /backupsReloadRequested = true/);
  assert.match(gameViewSource, /uploadPending[\s\S]*?"上传中"/);
  assert.match(gameViewSource, /uploadFailed[\s\S]*?"等待重试"/);
});

test("mock exposes all availability states and only cleans confirmed unavailable metadata", async () => {
  const backend = createMockBackend();
  const result = await backend.call("GetGameBackups", "g-1");
  const states = new Set(result.backups.map((backup) => backup.availability));
  assert.deepEqual(states, new Set(["available", "unavailable", "unknown"]));

  const unavailable = result.backups.find((backup) => backup.availability === "unavailable");
  const unknown = result.backups.find((backup) => backup.availability === "unknown");
  await assert.rejects(
    backend.call("CleanupUnavailableGameBackup", "g-1", unknown.id),
    /状态未知/,
  );
  await backend.call("CleanupUnavailableGameBackup", "g-1", unavailable.id);

  const refreshed = await backend.call("GetGameBackups", "g-1");
  assert.equal(refreshed.backups.some((backup) => backup.id === unavailable.id), false);
  assert.equal(refreshed.backups.some((backup) => backup.id === unknown.id), true);
});
