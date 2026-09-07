import test from "node:test";
import assert from "node:assert/strict";

import { createTaskCoordinator } from "./task-coordinator.js";

test("task runOnce reuses an in-flight game sync", async () => {
  const tasks = createTaskCoordinator();
  let calls = 0;
  let release;
  const operation = () => {
    calls += 1;
    return new Promise((resolve) => {
      release = resolve;
    });
  };

  const first = tasks.runOnce("save:game-1", operation, {
    kind: "save",
    resourceId: "game-1",
    message: "syncing",
  });
  const second = tasks.runOnce("save:game-1", operation);

  assert.equal(first, second);
  assert.equal(calls, 1);
  release("ok");
  assert.deepEqual(await Promise.all([first, second]), ["ok", "ok"]);
});

test("backup and migration commands reuse their stable in-flight identity", async () => {
  for (const taskId of ["backup:delete:device-a:backup.zip", "migration:storage"]) {
    const tasks = createTaskCoordinator();
    let calls = 0;
    let release;
    const first = tasks.runOnce(taskId, () => {
      calls += 1;
      return new Promise((resolve) => {
        release = resolve;
      });
    });
    const duplicate = tasks.runOnce(taskId, () => {
      calls += 1;
    });

    assert.equal(duplicate, first);
    assert.equal(calls, 1);
    release("done");
    assert.deepEqual(await Promise.all([first, duplicate]), ["done", "done"]);
  }
});

test("active work outranks offline task history", () => {
  const tasks = createTaskCoordinator({ now: () => 100 });
  tasks.settle("background", "offline", "previous disconnect", { kind: "background" });
  tasks.start({ id: "delete:game-1", kind: "delete", resourceId: "game-1", message: "deleting" });

  assert.deepEqual(tasks.deriveOverallStatus(), { state: "syncing", message: "deleting" });
});

test("a successful manual sync can supersede stale background offline state", () => {
  const tasks = createTaskCoordinator({ now: () => 100 });
  tasks.settle("background", "offline", "old disconnect", { kind: "background" });
  tasks.start({ id: "save:game-1", kind: "save", resourceId: "game-1", message: "syncing" });
  tasks.settle("save:game-1", "succeeded", "synced", { supersede: ["background"] });

  assert.deepEqual(tasks.deriveOverallStatus(), { state: "succeeded", message: "synced" });
  assert.equal(tasks.get("background"), undefined);
});

test("completing one task cannot hide another active task", () => {
  const tasks = createTaskCoordinator({ now: () => 100 });
  tasks.start({ id: "save:game-1", kind: "save", resourceId: "game-1", message: "syncing game" });
  tasks.start({ id: "delete:game-2", kind: "delete", resourceId: "game-2", message: "deleting" });
  tasks.settle("delete:game-2", "succeeded", "deleted");

  assert.deepEqual(tasks.deriveOverallStatus(), { state: "syncing", message: "syncing game" });
});

test("task snapshots keep stable identity and lifecycle fields", () => {
  let tick = 40;
  const tasks = createTaskCoordinator({ now: () => ++tick });
  tasks.start({ id: "cover:game-1", kind: "cover", resourceId: "game-1", message: "uploading" });
  tasks.settle("cover:game-1", "pending", "retry later");

  assert.deepEqual(tasks.get("cover:game-1"), {
    id: "cover:game-1",
    kind: "cover",
    resourceId: "game-1",
    status: "pending",
    message: "retry later",
    startedAt: 41,
    endedAt: 42,
  });
});
