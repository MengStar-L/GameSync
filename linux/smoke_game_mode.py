"""Test the Armada launch confirmation against the packaged UI, with a dummy game."""
import json
import os
from pathlib import Path
import runpy
import sys
import tempfile

here = Path.cwd().resolve()
with tempfile.TemporaryDirectory(prefix="gamesync-mode-") as tmp:
    os.environ["XDG_DATA_HOME"] = tmp
    os.environ["QT_QPA_PLATFORM"] = "offscreen"
    data = Path(tmp) / "gamesync-desktop"
    data.mkdir()
    (data / "state.json").write_text(json.dumps({"games": [{
        "id": "offline-game", "name": "测试游戏", "isSteam": True,
        "steamAppId": "333600", "installPath": str(data / "never-launch.exe"),
        "sync": {"enabled": False}}], "accounts": []}))
    host = runpy.run_path(str(here / "gamesync.py"))
    assert host["ARMADA"]
    # JavaScript receives the real feature flag, but the Go process does not.
    # All launch requests are intercepted, and no executable exists.
    os.environ["GAMESYNC_ARMADA_MODE"] = "0"
    app = host["QApplication"](["GameSync-Mode-Test"])
    app.setQuitOnLastWindowClosed(False)
    w = host["Window"]()
    w.resize(1200, 820)
    w.show()
    later = host["QTimer"].singleShot
    requests = []
    original_write = w.bridge.write

    def intercept(raw):
        msg = json.loads(raw)
        method = msg.get("method")
        if method in ("PrepareGameLaunch", "LaunchAndMonitorGame"):
            requests.append(method)
            result = {"status": "ready"} if method == "PrepareGameLaunch" else None
            w.bridge.message.emit(json.dumps({"id": msg["id"], "result": result}))
        else:
            original_write(raw)

    w.bridge.write = intercept
    observed = []

    def js(script, callback=lambda result: None):
        w.page.runJavaScript(script, 0, callback)

    def click(text):
        js("Array.from(document.querySelectorAll('button')).find(b=>b.innerText.trim()===" +
           json.dumps(text) + ")?.click()")

    def confirm_again():
        if not requests:
            observed.append("cancelled")
        js("document.querySelector('.lib-quick')?.click()")
        later(300, lambda: click("进入游戏模式"))
        later(900, new_game)

    def new_game():
        w.bridge.message.emit(json.dumps({"event":"steam:unmanaged","args":[{"appId":"420110","name":"NEKOPARA Vol. 2"}]}))
        later(350, lambda: click("立即配置"))
        later(2300, lambda: js("document.body.innerText.includes('加入「NEKOPARA Vol. 2」')",
                               lambda ok: observed.append("setup") if ok else None))
        later(2700, w.quit)

    def cancel():
        js("document.body.innerText.includes('进入游戏模式') && document.body.innerText.includes('结束当前桌面会话')",
           lambda ok: observed.append("prompt") if ok else None)
        click("取消")
        later(600, confirm_again)

    later(1700, lambda: js("document.querySelector('.lib-quick')?.click()"))
    later(2100, cancel)
    later(11000, w.quit)
    app.exec()
    print("prompt", observed, "intercepted", requests)
    assert observed == ["prompt", "cancelled", "setup"]
    assert requests == ["PrepareGameLaunch", "LaunchAndMonitorGame"]
    assert not (data / "game-mode-launch.json").exists()
