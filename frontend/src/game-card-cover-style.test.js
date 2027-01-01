import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

const css = readFileSync(
  fileURLToPath(new URL("../css/views/library.css", import.meta.url)),
  "utf8",
);

test("library, Steam and detail frames match 300x450 and 600x900 Steam covers", () => {
  assert.match(css, /\.lib-mode-overlay-hover \.lib-card,[\s\S]*?align-self: start;/);
  assert.match(css, /\.lib-card-cover\s*\{[^}]*aspect-ratio: 2 \/ 3;/);
  assert.doesNotMatch(css, /\.lib-mode-overlay-[\w-]+ \.lib-card-cover\s*\{[^}]*aspect-ratio:/);
  for (const [view, selectors] of [
    ["steam", ["steam-card-cover", "steam-managed-cover"]],
    ["game", ["gd-cover", "gd-cover-pick-img"]],
  ]) {
    const sheet = readFileSync(new URL("../css/views/" + view + ".css", import.meta.url), "utf8");
    for (const selector of selectors) {
      assert.match(sheet, new RegExp("\\." + selector + "\\s*\\{[^}]*aspect-ratio: 2 / 3;"));
    }
  }
  assert.match(css, /\.lib-mode-overlay-hover \.lib-card-cover \.cover img,[\s\S]*?object-fit: cover;[\s\S]*?object-position: center;/);
  assert.doesNotMatch(css, /aspect-ratio:\s*var\(/);
});

test("overlay metadata has no panel or cover mask", () => {
  assert.match(css, /\.lib-mode-overlay-hover \.lib-card-body,[\s\S]*?background: transparent;/);
  assert.match(css, /\.lib-mode-overlay-hover \.lib-card-body::before,[\s\S]*?content: none;/);
  assert.match(css, /\.lib-mode-overlay-hover \.lib-card:hover \.lib-card-cover::after,[\s\S]*?opacity: 0;/);
});

test("all game-card modes keep the frame stationary and zoom only the cover", () => {
  assert.match(
    css,
    /\.lib-card:hover,[\s\S]*?\.lib-card\.menu-pin[\s\S]*?transform: none;/,
  );
  assert.match(
    css,
    /\.lib-card:hover \.lib-card-cover \.cover img,[\s\S]*?\.lib-card\.menu-pin \.lib-card-cover \.cover img[\s\S]*?transform: scale\(1\.03\);/,
  );
});
