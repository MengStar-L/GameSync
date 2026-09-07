import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import { createMockBackend } from "./mock.js";
import {
  webdavMigrationPresentation,
  webdavMigrationResumePayload,
} from "./webdav-storage.js";

const read = (relative) => readFileSync(fileURLToPath(new URL(relative, import.meta.url)), "utf8");

function persistedMigration(overrides = {}) {
  return {
    transactionId: "migration-persisted",
    sourceAccountId: "acc-1",
    targetAccountId: "acc-2",
    phase: "copying",
    sourceRevision: 42,
    generation: 2,
    items: [],
    updatedAt: new Date().toISOString(),
    ...overrides,
  };
}

test("persisted migration presentation distinguishes conflict, retryable, credential, and committed states", () => {
  const conflict = webdavMigrationPresentation(persistedMigration({
    conflictGameId: "g-1",
    lastError: "目标存储已有数据",
  }));
  assert.equal(conflict.status, "paused");
  assert.equal(conflict.canCancel, true);

  const retryable = webdavMigrationPresentation(persistedMigration({ lastError: "网络暂时不可用" }));
  assert.equal(retryable.status, "retryable");
  assert.equal(retryable.canCancel, true);

  const credentials = webdavMigrationPresentation(persistedMigration({ lastError: "恢复密码不能为空" }));
  assert.equal(credentials.status, "awaiting_credentials");
  assert.match(credentials.continueLabel, /设置密码/);

  const committed = webdavMigrationPresentation(persistedMigration({ phase: "source_committed" }));
  assert.equal(committed.canCancel, false);
});

test("persisted migration presentation restores target-change, cancel-cleanup, and unavailable states", () => {
  const targetChanged = webdavMigrationPresentation(persistedMigration({ targetChanged: true }));
  assert.equal(targetChanged.status, "target_changed");
  assert.match(targetChanged.continueLabel, /重新确认/);

  const cancelPending = webdavMigrationPresentation(persistedMigration({ phase: "cancel_pending_cleanup" }));
  assert.equal(cancelPending.status, "cancel_pending_cleanup");
  assert.equal(cancelPending.canCancel, false);
  assert.match(cancelPending.continueLabel, /清理/);

  const unavailable = webdavMigrationPresentation(persistedMigration({
    items: [
      { status: "unavailable", targetKey: "backups/missing.zip" },
      { status: "unavailable", discarded: true, targetKey: "backups/discarded.zip" },
    ],
  }));
  assert.equal(unavailable.status, "unavailable_backups");
  assert.deepEqual(unavailable.unavailableItems.map((item) => item.targetKey), ["backups/missing.zip"]);
});

test("migration resume payload preserves explicit consent fields", () => {
  assert.deepEqual(
    webdavMigrationResumePayload("tx", "", {
      conflictChoice: "local",
      discardUnavailableBackups: true,
    }),
    {
      transactionId: "tx",
      gameId: "",
      conflictChoice: "local",
      discardUnavailableBackups: true,
    },
  );
});

test("WebDAV page subscribes to persisted migration state and exposes continue and cancel controls", () => {
  const accountsSource = read("./views/accounts.js");
  const storeSource = read("./store.js");

  assert.match(storeSource, /storageMigration:\s*\(\)\s*=>\s*appState\(\)\.storageMigration/);
  assert.match(accountsSource, /store\.select\.storageMigration\(\)/);
  assert.match(accountsSource, /continuePersistedMigration/);
  assert.match(accountsSource, /cancelPersistedMigration/);
  assert.match(accountsSource, /使用本地数据继续/);
  assert.match(accountsSource, /lastRecoveryError/);
  assert.match(storeSource, /webdavMigrationResumePayload/);
  assert.match(storeSource, /switchStorage\(request\)[\s\S]*?taskCoordinator\.runOnce\("migration:storage"/);
  assert.match(storeSource, /resumeStorageMigration\(transactionId[\s\S]*?taskCoordinator\.runOnce\("migration:storage"/);
  assert.match(storeSource, /cancelStorageMigration\(transactionId\)[\s\S]*?taskCoordinator\.runOnce\("migration:storage"/);
});

test("a migration loaded after restart can be resumed with an explicit local conflict choice", async () => {
  const migration = persistedMigration({ conflictGameId: "g-1", lastError: "目标存储已有数据" });
  const backend = createMockBackend({
    wait: async () => {},
    initialStorageMigration: migration,
    initialStorageMigrationRequest: { existingAccountId: "acc-2", useLocalData: false },
  });

  const boot = await backend.call("Bootstrap");
  assert.equal(boot.state.storageMigration.transactionId, migration.transactionId);
  await backend.call("SetRecoveryPassword", "recovery");

  const completed = await backend.call("ResumeStorageMigration", {
    transactionId: migration.transactionId,
    conflictChoice: "local",
  });
  assert.equal(completed.status, "completed");
  assert.equal(completed.snapshot.state.storageMigration, null);
  assert.equal(completed.snapshot.state.accounts.find((account) => account.id === "acc-2")?.isPrimary, true);
});

test("a persisted migration can be cancelled after restart without changing the primary connection", async () => {
  const migration = persistedMigration({ lastError: "网络暂时不可用" });
  const backend = createMockBackend({
    wait: async () => {},
    initialStorageMigration: migration,
    initialStorageMigrationRequest: { existingAccountId: "acc-2", useLocalData: false },
  });

  const cancelled = await backend.call("CancelStorageMigration", migration.transactionId);
  assert.equal(cancelled.state.storageMigration, null);
  assert.equal(cancelled.state.accounts.find((account) => account.id === "acc-1")?.isPrimary, true);
  assert.equal(cancelled.state.accounts.find((account) => account.id === "acc-2")?.enabled, false);
});

test("setting recovery password leaves the transaction for one explicit resume call", async () => {
  const migration = persistedMigration({ lastError: "恢复密码不能为空" });
  const backend = createMockBackend({
    wait: async () => {},
    initialStorageMigration: migration,
    initialStorageMigrationRequest: { existingAccountId: "acc-2", useLocalData: false },
  });

  const afterPassword = await backend.call("SetRecoveryPassword", "recovery");
  assert.equal(afterPassword.state.storageMigration.transactionId, migration.transactionId);
  assert.equal((await backend.call("Bootstrap")).state.storageMigration.transactionId, migration.transactionId);

  const completed = await backend.call("ResumeStorageMigration", { transactionId: migration.transactionId });
  assert.equal(completed.status, "completed");
  assert.equal(completed.snapshot.state.storageMigration, null);
});

test("mock requires explicit local confirmation after the migration target changes", async () => {
  const migration = persistedMigration({
    targetChanged: true,
    lastError: "目标 WebDAV 在迁移期间发生变化",
  });
  const backend = createMockBackend({
    wait: async () => {},
    initialStorageMigration: migration,
    initialStorageMigrationRequest: { existingAccountId: "acc-2", useLocalData: false },
  });
  await backend.call("SetRecoveryPassword", "recovery");

  const blocked = await backend.call("ResumeStorageMigration", {
    transactionId: migration.transactionId,
  });
  assert.equal(blocked.status, "target_changed");
  assert.equal(blocked.snapshot.state.storageMigration.targetChanged, true);

  const completed = await backend.call("ResumeStorageMigration", {
    transactionId: migration.transactionId,
    conflictChoice: "local",
  });
  assert.equal(completed.status, "completed");
});

test("mock keeps unavailable migration items until discard consent is explicit", async () => {
  const migration = persistedMigration({
    items: [{
      kind: "backup",
      gameId: "g-1",
      sourceKey: "backups/source.zip",
      targetKey: "backups/target.zip",
      status: "unavailable",
      unavailableReason: "源连接不可用",
    }],
  });
  const backend = createMockBackend({
    wait: async () => {},
    initialStorageMigration: migration,
    initialStorageMigrationRequest: { existingAccountId: "acc-2", useLocalData: false },
  });
  await backend.call("SetRecoveryPassword", "recovery");

  const blocked = await backend.call("ResumeStorageMigration", {
    transactionId: migration.transactionId,
  });
  assert.equal(blocked.status, "unavailable_backups");
  assert.equal(blocked.snapshot.state.storageMigration.items.length, 1);

  const completed = await backend.call("ResumeStorageMigration", {
    transactionId: migration.transactionId,
    discardUnavailableBackups: true,
  });
  assert.equal(completed.status, "completed");
  assert.equal(completed.snapshot.state.storageMigration, null);
});

test("mock persists cancel cleanup failure and completes on a later Cancel retry", async () => {
  const migration = persistedMigration({ phase: "target_ready" });
  const backend = createMockBackend({
    wait: async () => {},
    cancelCleanupFailures: 1,
    initialStorageMigration: migration,
    initialStorageMigrationRequest: { existingAccountId: "acc-2", useLocalData: false },
  });

  await assert.rejects(
    backend.call("CancelStorageMigration", migration.transactionId),
    /清理失败/,
  );
  const pending = await backend.call("Bootstrap");
  assert.equal(pending.state.storageMigration.phase, "cancel_pending_cleanup");
  await backend.call("SetRecoveryPassword", "recovery");
  await assert.rejects(
    backend.call("ResumeStorageMigration", { transactionId: migration.transactionId }),
    /重试取消操作/,
  );

  const cancelled = await backend.call("CancelStorageMigration", migration.transactionId);
  assert.equal(cancelled.state.storageMigration, null);
});
