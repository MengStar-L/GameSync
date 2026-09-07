import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";

const storeSource = readFileSync(new URL("./store.js", import.meta.url), "utf8");

test("WebDAV account snapshots are applied through one serial mutation chain", () => {
  assert.match(storeSource, /let accountMutationChain = Promise\.resolve\(\)/);
  assert.match(storeSource, /function queueAccountMutation\(task\)[\s\S]*?accountMutationChain\.then\(task\)/);
  assert.match(storeSource, /saveAccount\(account\)[\s\S]*?queueAccountMutation\([\s\S]*?api\.SaveAccount\(account\)/);
  assert.match(storeSource, /verifyAccount\(id\)[\s\S]*?queueAccountMutation\([\s\S]*?api\.VerifyAccount\(id\)/);
  assert.match(storeSource, /deleteAccount\(id\)[\s\S]*?queueAccountMutation\([\s\S]*?api\.DeleteAccount\(id\)/);
});

test("duplicate WebDAV account actions reuse task-coordinator promises", () => {
  for (const action of ["save", "verify", "delete"]) {
    assert.match(
      storeSource,
      new RegExp(`${action}Account\\([^)]*\\)[\\s\\S]*?taskCoordinator\\.runOnce\\(accountTaskId\\("${action}"`),
    );
  }
});
