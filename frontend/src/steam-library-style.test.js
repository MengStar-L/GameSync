import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

const steamCss = readFileSync(
  fileURLToPath(new URL("../css/views/steam.css", import.meta.url)),
  "utf8",
);
const steamView = readFileSync(
  fileURLToPath(new URL("./views/steam.js", import.meta.url)),
  "utf8",
);
const chromeCss = readFileSync(
  fileURLToPath(new URL("../css/chrome.css", import.meta.url)),
  "utf8",
);
const componentsCss = readFileSync(
  fileURLToPath(new URL("../css/components.css", import.meta.url)),
  "utf8",
);
const settingsCss = readFileSync(
  fileURLToPath(new URL("../css/views/settings.css", import.meta.url)),
  "utf8",
);
const baseCss = readFileSync(
  fileURLToPath(new URL("../css/base.css", import.meta.url)),
  "utf8",
);

test("Steam page inherits the main library workspace width", () => {
  assert.match(baseCss, /\.page\s*\{[\s\S]*?max-width:\s*var\(--content-max\)/);
  assert.doesNotMatch(steamCss, /\.steam-page\s*\{[^}]*max-width:/);
});

test("Steam management filters replay the shared card stagger only on a real change", () => {
  assert.match(componentsCss, /\.stagger\s*>\s*\*\s*\{[\s\S]*?animation:\s*page-in/);
  assert.match(
    baseCss,
    /@media \(prefers-reduced-motion:\s*reduce\)[\s\S]*?animation-delay:\s*0\.01ms\s*!important/,
  );
  assert.match(steamView, /let animateNextGrid = true;/);
  assert.match(steamView, /if \(management === value\) return;/);
  assert.match(steamView, /management = value;\s*animateNextGrid = true;\s*render\(\);/);
  assert.match(steamView, /animateNextGrid \? " stagger" : ""/);
  assert.match(steamView, /contentBox\.append\(grid\);\s*animateNextGrid = false;/);
});

test("Steam cards inherit the library card mode without changing their grid density", () => {
  assert.match(steamCss, /\.steam-grid\s*{[\s\S]*?repeat\(auto-fill, minmax\(168px, 1fr\)\)/);
  assert.match(steamView, /normalizeGameCardMode/);
  assert.match(steamView, /lib-mode-\$\{cardMode\}/);
  assert.match(steamView, /lib-card-cover steam-card-cover/);
  assert.match(steamView, /lib-card-body steam-card-body/);
});

test("Steam overlay cards keep a fixed frame and readable cover metadata", () => {
  assert.match(steamCss, /\.steam-card:hover\s*{[\s\S]*?transform:\s*none/);
  assert.match(
    steamCss,
    /\.steam-card:hover \.steam-card-cover \.cover img\s*{[\s\S]*?scale\(1\.03\)/,
  );
  assert.match(steamView, /lib-card-name-text/);
  assert.match(steamView, /lib-card-sub/);
});

test("Steam overlay badges remain layered and keyboard-revealable", () => {
  assert.match(
    steamCss,
    /\.lib-mode-overlay-hover \.steam-platform-mark,[\s\S]*?visibility:\s*hidden/,
  );
  assert.match(
    steamCss,
    /\.lib-mode-overlay-hover \.steam-card:focus-visible \.steam-management-mark,[\s\S]*?visibility:\s*visible/,
  );
  assert.match(steamCss, /\.steam-management-mark\s*{[\s\S]*?position:\s*absolute/);
});

test("Steam cards expose explicit management state and unmanaged opacity", () => {
  assert.match(steamView, /meta\.managed \? "is-managed" : "is-unmanaged"/);
  assert.match(steamCss, /\.steam-card\.is-managed\s*{[\s\S]*?opacity:\s*1/);
  assert.match(steamCss, /\.steam-card\.is-unmanaged\s*{[\s\S]*?opacity:\s*0\.62/);
  assert.match(
    steamCss,
    /\.steam-card\.is-unmanaged:not\(\.is-busy\):hover,[\s\S]*?focus-visible[\s\S]*?opacity:\s*0\.9/,
  );
});

test("incomplete managed Steam records use the configuration completion flow", () => {
  assert.match(steamView, /steamManagedGameNeedsSetup/);
  assert.match(steamView, /完善「\$\{item\.name\}」Steam 配置/);
  assert.match(steamView, /已关联到游戏库记录；保存后会补全 Steam App ID 和本机路径，不会创建重复游戏。/);
  assert.match(steamView, /Steam 配置已完善/);
});

test("Steam management marks and loading controls keep stable dimensions", () => {
  assert.match(steamCss, /\.steam-management-mark\s*{[\s\S]*?height:\s*26px/);
  assert.match(steamCss, /\.steam-refresh\s*{[\s\S]*?width:\s*36px[\s\S]*?height:\s*36px/);
});

test("Steam filters and six-tab navigation scroll instead of crushing labels", () => {
  assert.match(
    steamCss,
    /@media \(max-width:\s*760px\)[\s\S]*?\.steam-toolbar-scroll[\s\S]*?overflow-x:\s*auto/,
  );
  assert.match(
    chromeCss,
    /@media \(max-width:\s*760px\)[\s\S]*?\.chrome-nav[\s\S]*?overflow-x:\s*auto/,
  );
});

test("Steam controls use the shared portal select without native select popups", () => {
  assert.doesNotMatch(steamView, /h\(\s*["']select["']/);
  assert.equal(steamView.match(/createCustomSelect\(\{/g)?.length, 4);
  assert.match(componentsCss, /\.custom-select-menu\s*\{[\s\S]*?position:\s*fixed/);
  assert.doesNotMatch(settingsCss, /\.set-select-menu/);
});

test("Steam install summary preserves icon centering and exposes copyable App ID", () => {
  assert.match(steamCss, /\.steam-install-icon\s*\{[\s\S]*?display:\s*grid[\s\S]*?place-content:\s*center/);
  assert.doesNotMatch(steamCss, /\.steam-install-summary\s+span\s*\{/);
  assert.match(steamView, /复制 Steam App ID/);
  assert.match(steamView, /api\.copyText\(item\.appId\)/);
  assert.match(steamView, /ResolveSteamSaveDirectoryHint\(item\.appId\)/);
});
