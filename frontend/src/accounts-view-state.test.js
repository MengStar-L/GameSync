import test from "node:test";
import assert from "node:assert/strict";

import {
  createDisposalToken,
  createMigrationViewController,
  reconcileKeyedChildren,
} from "./accounts-view-state.js";

function fakeContainer() {
  return {
    children: [],
    append(child) {
      const current = this.children.indexOf(child);
      if (current >= 0) this.children.splice(current, 1);
      this.children.push(child);
    },
    removeChild(child) {
      this.children.splice(this.children.indexOf(child), 1);
    },
  };
}

test("account reconciliation patches a keyed card without replacing it", () => {
  const container = fakeContainer();
  const create = (account) => ({ key: account.id, account: { ...account } });
  const update = (card, account) => {
    card.account = { ...account };
  };

  reconcileKeyedChildren(container, [{ id: "acc-1", verificationState: "unverified" }], {
    keyOf: (account) => account.id,
    keyOfChild: (card) => card.key,
    create,
    update,
  });
  const card = container.children[0];
  reconcileKeyedChildren(container, [{ id: "acc-1", verificationState: "valid" }], {
    keyOf: (account) => account.id,
    keyOfChild: (child) => child.key,
    create,
    update,
  });

  assert.equal(container.children[0], card);
  assert.equal(card.account.verificationState, "valid");
});

test("keyed reconciliation removes stale cards and follows account order", () => {
  const container = fakeContainer();
  const options = {
    keyOf: (account) => account.id,
    keyOfChild: (card) => card.key,
    create: (account) => ({ key: account.id }),
    update: () => {},
  };
  reconcileKeyedChildren(container, [{ id: "a" }, { id: "b" }], options);
  const b = container.children[1];
  reconcileKeyedChildren(container, [{ id: "b" }, { id: "c" }], options);

  assert.deepEqual(container.children.map((card) => card.key), ["b", "c"]);
  assert.equal(container.children[0], b);
});

test("disposal token suppresses late async values and errors", async () => {
  const token = createDisposalToken();
  let resolve;
  const result = token.wait(new Promise((done) => { resolve = done; }));
  token.dispose();
  resolve("late");

  assert.deepEqual(await result, { active: false });
  assert.deepEqual(await token.wait(Promise.reject(new Error("late error"))), { active: false });
});

test("disposed migration flow ignores late target-change prompts", async () => {
  let prompts = 0;
  const flow = createMigrationViewController({
    confirm: async () => {
      prompts += 1;
      return true;
    },
  });
  flow.dispose();

  assert.deepEqual(
    await flow.handleResult({ status: "target_changed", transactionId: "tx" }),
    { ignored: true },
  );
  assert.equal(prompts, 0);
});

test("target-change confirmation resumes with the backend local choice", async () => {
  const flow = createMigrationViewController({ confirm: async () => true });

  assert.deepEqual(
    await flow.handleResult({ status: "target_changed", transactionId: "tx" }),
    { action: "resume", request: { transactionId: "tx", conflictChoice: "local" } },
  );
});

test("migration flow derives unavailable backup names from the persisted snapshot", async () => {
  let prompt = null;
  const flow = createMigrationViewController({
    confirm: async (options) => {
      prompt = options;
      return true;
    },
  });

  const result = await flow.handleResult({
    status: "unavailable_backups",
    transactionId: "tx",
    snapshot: {
      state: {
        storageMigration: {
          items: [
            { status: "unavailable", targetKey: "backups/before-boss.zip" },
            { status: "unavailable", sourceKey: "backups/auto-2.zip" },
            { status: "verified", targetKey: "backups/healthy.zip" },
          ],
        },
      },
    },
  });

  assert.equal(result.action, "discard_unavailable_backups");
  assert.deepEqual(result.request, { transactionId: "tx", discardUnavailableBackups: true });
  assert.match(prompt.message, /backups\/before-boss\.zip/);
  assert.match(prompt.message, /backups\/auto-2\.zip/);
  assert.doesNotMatch(prompt.message, /healthy\.zip/);
});
