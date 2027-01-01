import { readFileSync } from "node:fs";
import { defineConfig } from "vite";

// Use exactly the same API as the generated Wails wrappers without requiring
// Wails or WebKitGTK on a Linux build machine.
const api = readFileSync(new URL("./src/api.js", import.meta.url), "utf8");
const names = api.match(/const BINDING_NAMES = \[([\s\S]+?)\];/)[1].match(/"\w+"/g);
export default defineConfig({
  base: "./",
  plugins: [{
    name: "linux-qt-bindings",
    enforce: "pre",
    resolveId(id) {
      if (id === "../wailsjs/go/main/App.js") return "\0gamesync:app";
      if (id === "../wailsjs/runtime/runtime.js") return "\0gamesync:runtime";
    },
    load(id) {
      if (id === "\0gamesync:runtime") return "export const ClipboardSetText = text => window.runtime.ClipboardSetText(text)";
      if (id === "\0gamesync:app") {
        return 'if (!window.gamesyncLinux || !window.go?.main?.App) throw Error("Qt bridge unavailable");\n'
          + names.map(name => JSON.parse(name)).map(name => "export const " + name + " = (...args) => window.go.main.App." + name + "(...args)").join(";\n");
      }
    },
  }],
});
