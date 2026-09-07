import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import { createMockBackend } from "./mock.js";
import {
  firstMissingWebdavField,
  sameWebdavNamespace,
  webdavAccountPayload,
  webdavMigrationCandidates,
} from "./webdav-storage.js";

const read = (relative) => readFileSync(fileURLToPath(new URL(relative, import.meta.url)), "utf8");
const runtimeStorageSources = [
  read("./views/accounts.js"),
  read("./views/welcome.js"),
  read("./views/settings.js"),
  read("./mock.js"),
  read("../css/views/accounts.css"),
  read("../css/views/welcome.css"),
  read("../index.html"),
].join("\n");

test("runtime storage UI is WebDAV-only and retains migration APIs", () => {
  assert.doesNotMatch(runtimeStorageSources, /Cloudflare|R2 Bucket|D1 Database|r2AccessKey|apiToken|provider/i);
  assert.match(runtimeStorageSources, /WebDAV/);
  const accountsSource = read("./views/accounts.js");
  assert.doesNotMatch(accountsSource, /onToggle|acc-toggle|type:\s*"checkbox"/);
  assert.match(accountsSource, /当前主连接/);
  assert.match(accountsSource, /已停用/);

  const apiSource = read("./api.js");
  for (const name of ["SwitchStoragePrimary", "ResumeStorageMigration", "CancelStorageMigration"]) {
    assert.match(apiSource, new RegExp(`"${name}"`));
  }
});

test("account submissions contain only the writable WebDAV contract", () => {
  const payload = webdavAccountPayload(
    {
      id: " acc-1 ",
      name: " 主连接 ",
      webdavUrl: " https://dav.example.test/root/ ",
      webdavUsername: " alice ",
      webdavPassword: " secret ",
      webdavRoot: " ",
      enabled: true,
      provider: "legacy",
      apiToken: "must-not-leak",
      r2Bucket: "must-not-leak",
    },
    { enabled: false },
  );

  assert.deepEqual(Object.keys(payload), [
    "id",
    "name",
    "webdavUrl",
    "webdavUsername",
    "webdavPassword",
    "webdavRoot",
    "enabled",
  ]);
  assert.equal(payload.webdavRoot, "GameSync");
  assert.equal(payload.webdavPassword, " secret ");
  assert.equal(payload.enabled, false);
  assert.deepEqual(firstMissingWebdavField(payload), null);
  assert.deepEqual(firstMissingWebdavField({ ...payload, webdavUsername: "" }), ["webdavUsername", "用户名"]);
});

test("migration targets are other WebDAV namespaces, including disabled saved connections", () => {
  const current = {
    id: "primary",
    webdavUrl: "HTTPS://DAV.EXAMPLE.TEST/root/",
    webdavUsername: "alice",
    webdavRoot: "GameSync",
  };
  const duplicate = { ...current, id: "duplicate", webdavUrl: "https://dav.example.test/root" };
  const disabledTarget = {
    id: "target",
    webdavUrl: "https://backup.example.test/dav",
    webdavUsername: "alice",
    webdavRoot: "GameSync",
    enabled: false,
  };
  const caseSensitivePath = { ...current, id: "case-sensitive", webdavUrl: "https://dav.example.test/ROOT" };

  assert.equal(sameWebdavNamespace(current, duplicate), true);
  assert.equal(sameWebdavNamespace(current, caseSensitivePath), false);
  assert.deepEqual(webdavMigrationCandidates([current, duplicate, disabledTarget], current), [disabledTarget]);
});

test("migration targets exclude account rows still deleted by a tombstone", () => {
  const current = {
    id: "primary",
    webdavUrl: "https://dav.example.test/root",
    webdavUsername: "alice",
    webdavRoot: "GameSync",
  };
  const active = {
    id: "active",
    webdavUrl: "https://active.example.test/dav",
    webdavUsername: "alice",
    webdavRoot: "GameSync",
    catalogUpdatedAt: "2026-09-02T09:00:00Z",
  };
  const retired = {
    id: "retired",
    webdavUrl: "https://retired.example.test/dav",
    webdavUsername: "alice",
    webdavRoot: "GameSync",
    catalogUpdatedAt: "2026-09-02T08:00:00Z",
  };
  const tombstones = { accounts: { retired: "2026-09-02T08:30:00Z" } };

  assert.deepEqual(webdavMigrationCandidates([current, active, retired], current, tombstones), [active]);
});

test("browser mock migrates from one WebDAV connection to another and keeps the source", async () => {
  const backend = createMockBackend({ wait: async () => {} });
  const initial = await backend.call("Bootstrap");
  assert.equal(initial.state.accounts.length, 2);
  assert.equal(initial.state.accounts.filter((account) => account.isPrimary).length, 1);
  assert.equal(initial.state.accounts.find((account) => !account.isPrimary)?.enabled, false);
  for (const account of initial.state.accounts) {
    assert.ok(account.webdavUrl);
    assert.ok(account.webdavUsername);
    assert.equal("provider" in account, false);
  }

  await backend.call("SetRecoveryPassword", "recovery");
  const target = initial.state.accounts.find((account) => !account.isPrimary);
  const paused = await backend.call("SwitchStoragePrimary", {
    existingAccountId: target.id,
    useLocalData: false,
  });
  assert.equal(paused.status, "paused");

  const retryable = await backend.call("ResumeStorageMigration", {
    transactionId: paused.transactionId,
  });
  assert.equal(retryable.status, "retryable");

  const completed = await backend.call("ResumeStorageMigration", {
    transactionId: paused.transactionId,
    conflictChoice: "local",
  });
  assert.equal(completed.status, "completed");
  assert.equal(completed.snapshot.state.accounts.length, 2);
  assert.equal(completed.snapshot.state.accounts.find((account) => account.id === target.id)?.isPrimary, true);
  assert.equal(completed.snapshot.state.accounts.find((account) => account.id !== target.id)?.enabled, false);
});

test("browser mock cancels a WebDAV migration without changing the primary connection", async () => {
  const backend = createMockBackend({ wait: async () => {} });
  const initial = await backend.call("Bootstrap");
  await backend.call("SetRecoveryPassword", "recovery");
  const primary = initial.state.accounts.find((account) => account.isPrimary);
  const target = initial.state.accounts.find((account) => !account.isPrimary);
  const paused = await backend.call("SwitchStoragePrimary", {
    existingAccountId: target.id,
    useLocalData: false,
  });

  const cancelled = await backend.call("CancelStorageMigration", paused.transactionId);
  assert.equal(cancelled.state.storageMigration, null);
  assert.equal(cancelled.state.accounts.find((account) => account.id === primary.id)?.isPrimary, true);
  assert.equal(cancelled.state.accounts.find((account) => account.id === target.id)?.enabled, false);
});
