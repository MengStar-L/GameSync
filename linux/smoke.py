"""Run under the installed Python on the tablet against an isolated XDG data root."""
import json
import os
from pathlib import Path
import runpy
import sys
import tempfile

HERE = Path.cwd().resolve()
with tempfile.TemporaryDirectory(prefix="gamesync-test-") as tmp:
    os.environ["XDG_DATA_HOME"] = tmp
    os.environ["QT_QPA_PLATFORM"] = "offscreen"
    host = runpy.run_path(str(HERE / "gamesync.py"))
    app = host["QApplication"](["GameSync-test"])
    app.setQuitOnLastWindowClosed(False)
    app.setFont(host["QFont"]("Noto Sans CJK SC", 10))
    host["Page"].javaScriptConsoleMessage = lambda self, level, msg, line, source: print("console", line, msg[:170])
    note = host["DATA"] / "game-mode-result.txt"
    note.parent.mkdir(parents=True, exist_ok=True)
    note.write_text("存档同步成功，上传 7 项，下载 0 项。自动备份已上传。", encoding="utf-8")
    w = host["Window"]()
    w.resize(1200, 820)
    w.show()
    timer = host["QTimer"]

    def js(script, callback=lambda result: None):
        w.page.runJavaScript(script, 0, callback)

    pages = ["library", "steam", "tags", "accounts", "activity", "settings"]
    done = []
    saves = Path(tmp) / "测试游戏存档"
    saves.mkdir()
    progress = saves / "进度 01.dat"
    progress.write_bytes(b"checkpoint")
    export = Path(tmp) / "backup.json"
    host["QFileDialog"].getExistingDirectory = lambda *args: str(saves)
    host["QFileDialog"].getSaveFileName = lambda *args: (str(export), "")

    def verify_backup():
        def check(value):
            if value == "saved":
                progress.write_bytes(b"temporary")
                js("""window.phase = 'restoring';
                      window.go.main.App.RestoreGameBackup(window.testGame, window.backupId)
                        .then(() => window.phase='restored')
                        .catch(err => window.phase=String(err));""")
            elif value == "restored":
                if progress.read_bytes() == b"checkpoint" and export.is_file():
                    done.append("save-backup-restore-export")
                w.quit()
                return
            elif value not in ("starting", "restoring"):
                print("backup check failed", value)
                w.quit()
                return
            timer.singleShot(150, lambda: js("window.phase", check))

        js("""window.phase = "starting";
            (async () => {
              const backend = window.go.main.App;
              const savePath = await backend.PickFolder({ title: "测试" });
              const snap = await backend.SaveGame({name:"测试游戏",savePath,sync:{enabled:false}});
              window.testGame = snap.state.games[0].id;
              await backend.CreateGameBackup(window.testGame, "manual", "存档回读");
              const listing = await backend.GetGameBackups(window.testGame);
              window.backupId = listing.backups[0].id;
              await backend.ExportAppBackup();
              window.phase = "saved";
            })().catch(err => window.phase=String(err));""")
        timer.singleShot(350, lambda: js("window.phase", check))

    def verify(name):
        def checked(result):
            print(name, result, flush=True)
            info = json.loads(result)
            if info["ok"] and info["tab"] and info["width"] <= 1201 and info["body"]:
                done.append(name)
            if name in ("library", "steam", "settings"):
                w.grab().save(str(HERE.parent / (name + ".png")))
            timer.singleShot(100, step)

        js("""JSON.stringify({ok:!!window.gamesyncLinux && !window.__gs && window.platform=="linux-arm64",
          tab:document.querySelector('.chrome-tab.active')?.dataset.page===%s,
          width:document.documentElement.scrollWidth,
          body:document.querySelector('#view').innerText.trim().slice(0,78)})""" % json.dumps(name), checked)

    def step():
        if not pages:
            verify_backup()
            return
        name = pages.pop(0)
        js("document.querySelector('[data-page=%s]').click()" % name)
        timer.singleShot(1600 if name == "steam" else 600, lambda: verify(name))

    def start():
        def report_checked(ok):
            if ok and not note.exists():
                done.append("session-report")
        js("""(() => {
            const report = document.querySelector('.session-report');
            if (!report?.innerText.includes('上传 7 项')) return false;
            report.querySelector('button:last-child').click();
            return !report.isConnected;
        })()""", report_checked)
        js("window.go.main.App.GetAppInfo().then(i=>window.platform=i.platform);")
        timer.singleShot(550, step)

    timer.singleShot(1800, start)
    timer.singleShot(16500, w.quit)
    app.exec()
    print("verified", done)
    sys.exit(0 if len(done) == 8 else 1)
