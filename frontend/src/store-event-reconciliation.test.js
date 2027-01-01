import test from "node:test";
import assert from "node:assert/strict";

const eventHandlers = new Map();
let createBackupResolve;
let cancelReject;

const initialMigration = {
  transactionId: "migration-1",
  phase: "copying",
  lastError: "网络暂时不可用",
};
const initialState = {
  games: [],
  accounts: [],
  preferences: {},
  storageMigration: initialMigration,
};

globalThis.window = {
  go: {
    main: {
      App: {
        Bootstrap: async () => ({ state: structuredClone(initialState), dataDir: "" }),
        GetUpdateCheckState: async () => ({ status: "idle", result: null }),
        CreateGameBackup: () => new Promise((resolve) => {
          createBackupResolve = resolve;
        }),
        CancelStorageMigration: () => new Promise((_, reject) => {
          cancelReject = reject;
        }),
      },
    },
  },
  runtime: {
    EventsOn(topic, handler) {
      eventHandlers.set(topic, handler);
      return () => eventHandlers.delete(topic);
    },
  },
  setTimeout,
};

const [{ store }, { applyBackupUploadOutcome }] = await Promise.all([
  import("./store.js"),
  import("./views/game.js"),
]);

await store.actions.boot();
store.actions.bindBackendEvents();

test("playtime persistence errors leave a visible warning instead of a recorded-session state", () => {
  const previousDocument = globalThis.document;
  globalThis.document = { getElementById: () => null };
  try {
    eventHandlers.get("game:session_error")({ id: "playtime-game", error: "Disk is full" });
    assert.equal(store.select.runtimeStatus("playtime-game").tone, "warn");
    assert.equal(store.select.runtimeStatus("playtime-game").detail, "Disk is full");
  } finally {
    globalThis.document = previousDocument;
  }
});

test("an upload event that beats CreateGameBackup keeps the authoritative outcome", async () => {
  const create = store.actions.createGameBackup("game-1", "manual", "slot");
  eventHandlers.get("game:backup_upload_succeeded")({
    id: "game-1",
    backupId: "device-1:slot.zip",
  });
  assert.equal(store.state.syncTasks["backup:upload:device-1:slot.zip"]?.status, "succeeded");

  const pendingRecord = {
    id: "device-1:slot.zip",
    status: "pending_upload",
    cloudExists: false,
    availability: "available",
  };
  createBackupResolve(pendingRecord);
  assert.equal((await create).status, "pending_upload");
  assert.equal(
    store.state.syncTasks["backup:upload:device-1:slot.zip"]?.status,
    "succeeded",
    "the late pending result must not overwrite an earlier success event",
  );

  assert.deepEqual(
    applyBackupUploadOutcome(pendingRecord, { status: "succeeded" }),
    {
      ...pendingRecord,
      status: "ready",
      cloudExists: true,
      availability: "available",
      lastError: "",
    },
  );

  eventHandlers.get("game:backup_upload_failed")({
    id: "game-1",
    backupId: "device-1:failed.zip",
    error: "WebDAV 暂时不可用",
  });
  assert.equal(store.state.syncTasks["backup:upload:device-1:failed.zip"]?.status, "pending");
  assert.deepEqual(
    applyBackupUploadOutcome(
      { id: "device-1:failed.zip", status: "pending_upload" },
      { status: "failed", error: "WebDAV 暂时不可用" },
    ),
    {
      id: "device-1:failed.zip",
      status: "upload_failed",
      lastError: "WebDAV 暂时不可用",
    },
  );
});

test("state updates retain retryable migrations and clear completed cancel cleanup", async () => {
  assert.equal(store.state.syncTasks["migration:storage"]?.status, "pending");

  eventHandlers.get("state:updated")({
    ...structuredClone(initialState),
    storageMigration: {
      ...initialMigration,
      lastError: "仍在等待网络",
    },
  });
  assert.equal(store.state.syncTasks["migration:storage"]?.status, "pending");
  assert.equal(store.state.syncTasks["migration:storage"]?.message, "仍在等待网络");

  const cancel = store.actions.cancelStorageMigration(initialMigration.transactionId);
  eventHandlers.get("state:updated")({
    ...structuredClone(initialState),
    storageMigration: {
      ...initialMigration,
      phase: "cancel_pending_cleanup",
      lastError: "目标端临时标记清理失败",
    },
  });
  assert.equal(store.state.syncTasks["migration:storage"]?.status, "pending");
  assert.equal(store.state.syncTasks["migration:storage"]?.message, "目标端临时标记清理失败");

  cancelReject(new Error("目标端临时标记清理失败"));
  await assert.rejects(cancel, /清理失败/);
  assert.equal(store.state.syncTasks["migration:storage"]?.status, "pending");

  eventHandlers.get("state:updated")({
    ...structuredClone(initialState),
    storageMigration: null,
  });
  assert.equal(
    store.state.syncTasks["migration:storage"],
    undefined,
    "automatic cancel cleanup completion must not leave a header task",
  );
});
