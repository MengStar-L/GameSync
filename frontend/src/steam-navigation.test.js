import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import { routeForSearchInput } from "./navigation-search.js";

const html = readFileSync(fileURLToPath(new URL("../index.html", import.meta.url)), "utf8");
const mainSource = readFileSync(fileURLToPath(new URL("./main.js", import.meta.url)), "utf8");

test("top-level search remains on Steam and library pages", () => {
  assert.equal(routeForSearchInput("steam", "elden"), "steam");
  assert.equal(routeForSearchInput("library", "elden"), "library");
  assert.equal(routeForSearchInput("settings", "elden"), "library");
  assert.equal(routeForSearchInput("settings", ""), "settings");
});

test("Steam navigation is placed between library and tags", () => {
  const pages = [...html.matchAll(/data-page="([^"]+)"/g)].map((match) => match[1]);
  assert.deepEqual(pages.slice(0, 6), ["library", "steam", "tags", "accounts", "activity", "settings"]);
  assert.match(html, /css\/views\/steam\.css/);
  assert.match(mainSource, /views\/steam\.js/);
  assert.match(mainSource, /steam:\s*mountSteam/);
});
