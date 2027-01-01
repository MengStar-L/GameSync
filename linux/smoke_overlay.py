"""Use a private Gamescope display and a throwaway game folder."""
from pathlib import Path
import tempfile
import os
import subprocess
import runpy
import time

os.environ["QT_QPA_PLATFORM"] = "xcb"
module = runpy.run_path("mode_prompt.py")
app = module["QApplication"](["GameSync-test"])
base = module["QWidget"]()
base.setWindowTitle("Mock game")
subprocess.run(["xprop","-id",str(int(base.winId())),"-f","STEAM_GAME","32c","-set","STEAM_GAME","420110"],check=True)
base.showFullScreen()
for _ in range(10):
    app.processEvents()
    time.sleep(.05)
print("underlying game active",base.isActiveWindow(),flush=True)
toast = module["Toast"]({"name": "NEKOPARA Vol. 1", "toast": "正在检查云端存档"})
toast.present()
for _ in range(12):
    app.processEvents()
    time.sleep(.05)
props = subprocess.check_output(["xprop", "-id", str(int(toast.winId())), "STEAM_OVERLAY", "STEAM_INPUT_FOCUS"]).decode()
assert "STEAM_OVERLAY(CARDINAL) = 1" in props and props.count("= 1") == 1, props
assert toast.isVisible() and not toast.isActiveWindow() and base.isActiveWindow()
for _ in range(35):
    app.processEvents()
    time.sleep(.05)
assert not toast.isVisible()
print("verified click-through toast, focus retained, automatic dismissal", flush=True)
with tempfile.TemporaryDirectory() as tmp:
    save = Path(tmp) / "AppData/Roaming/NekoWorks/nekopara_vol2"
    save.mkdir(parents=True)
    (save / "slot.dat").write_bytes(b"test")
    data = {"name": "NEKOPARA Vol. 2", "install": tmp, "prefix": tmp, "account": "测试",
            "executables": [{"path": "test.exe", "relativePath": "test.exe"}], "new": True}
    w = module["Overlay"](data)
    w.present()
    for _ in range(15):
        app.processEvents()
        time.sleep(.05)
    props = subprocess.check_output(["xprop", "-id", str(int(w.winId())), "STEAM_OVERLAY", "STEAM_INPUT_FOCUS"]).decode()
    print(props, flush=True)
    assert props.count("= 1") == 2
    assert w.isVisible()
    print("input focus", w.isActiveWindow(), "size", w.width(), w.height(), flush=True)
    assert w.isActiveWindow()
    print(subprocess.check_output(["xprop", "-root", "GAMESCOPE_FOCUSED_APP","GAMESCOPE_FOCUSED_WINDOW"]).decode())
    for _ in range(2):
        w.next.click()
        app.processEvents()
    assert w.options.count() == 1
    w.next.click()
    assert w.isVisible() and w.result["action"] == "later"
    w.options.setCurrentRow(0)
    w.next.click()
    assert w.result == {"action": "manage", "save": str(save), "exe": "test.exe"}
    w = module["Overlay"](data)
    w.present()
    w.ignore.click()
    assert w.result == {"action": "ignore"}
    print("verified overlay, manual configuration, ignore", flush=True)
    for allow in (True, False):
        message = "网络不可达" if allow else "存档冲突"
        w = module["Overlay"]({"name": "启动前同步", "notice": message, "canPlay": allow})
        w.present()
        for _ in range(12):
            app.processEvents()
            time.sleep(.05)
        assert w.isActiveWindow() and w.caption.text() == message
        assert w.ignore.isVisible() and not w.later.isVisible()
        assert w.next.isVisible() == allow
        if allow:
            w.next.click()
            assert w.result == {"action": "local"}
        else:
            w.advance()
            assert w.isVisible() and w.result["action"] != "local"
            w.ignore.click()
            assert w.result == {"action": "ignore"}
    print("verified offline and conflict controls", flush=True)
