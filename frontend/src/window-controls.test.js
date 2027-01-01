import test from "node:test";
import assert from "node:assert/strict";

globalThis.window = { runtime: {} };
const { api } = await import("./api.js");

test("restore exits fullscreen even when Wails also reports maximised", async () => {
  const calls = [];
  let fullscreen = true, maximised = true;
  window.runtime = {
    WindowIsFullscreen: async () => fullscreen,
    WindowIsMaximised: async () => maximised,
    WindowUnfullscreen() { calls.push("unfullscreen"); fullscreen = false; },
    WindowUnmaximise() { calls.push("unmaximise"); maximised = false; },
    WindowToggleMaximise() { calls.push("toggle"); },
  };
  await api.window.toggleMaximise();
  assert.deepEqual(calls, ["unfullscreen", "unmaximise"]);
  assert.equal(await api.window.isMaximised(), false);
  await api.window.toggleMaximise();
  assert.equal(calls.at(-1), "toggle");
});

test("Qt bridge can toggle without a fullscreen API", async () => {
  let toggled = false;
  window.runtime = { WindowToggleMaximise() { toggled = true; } };
  await api.window.toggleMaximise();
  assert.ok(toggled);
});
