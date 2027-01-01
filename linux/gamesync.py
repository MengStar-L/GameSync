#!/usr/bin/python3
"""Linux desktop host. A private pipe joins the same frontend and Go App as Windows."""
import json
import os
import subprocess
import sys
import time
from pathlib import Path

from PySide6.QtCore import (QFile, QIODevice, QLockFile, QObject, QProcess, QSettings,
                            QTimer, Qt, QUrl, Signal, Slot)
from PySide6.QtGui import QFont, QIcon
from PySide6.QtNetwork import QLocalServer, QLocalSocket
from PySide6.QtWebChannel import QWebChannel
from PySide6.QtWebEngineCore import (QWebEnginePage, QWebEngineProfile, QWebEngineScript,
                                    QWebEngineSettings, QWebEngineUrlRequestInterceptor,
                                    QWebEngineUrlRequestInfo)
from PySide6.QtWebEngineWidgets import QWebEngineView
from PySide6.QtWidgets import (QApplication, QFileDialog, QMainWindow, QMenu, QMessageBox,
                               QProgressDialog, QSystemTrayIcon)

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))  # -I omits the installed script directory.
import maintenance
sys.path.pop(0)
WEB = HERE / "web"
INDEX = WEB / "index.html"
CORE = str(HERE / "gamesync-core")
ROOT = Path(os.getenv("XDG_DATA_HOME", ""))
if not ROOT.is_absolute():
    ROOT = Path.home() / ".local/share"
DATA = ROOT / "gamesync-desktop"
PAD = ROOT / "gamesync-pad"
MANUAL = "--manual-session" in sys.argv
BACKGROUND = "--background" in sys.argv
ARMADA = (Path("/usr/libexec/armada/launch-steam").is_file()
          and Path("/usr/bin/steamos-session-select").is_file()
          and not os.environ.get("ARMADA_PLASMA_NESTED"))
os.environ["GAMESYNC_ARMADA_MODE"] = "1" if ARMADA else "0"
SOCKET = str(Path(os.environ["XDG_RUNTIME_DIR"]) / "gamesync-desktop.sock")


def setup_steam(force=False):
    enabled = maintenance.preference(DATA)
    if force or (not (DATA / "steam-integration.prompted").exists()
                 and not BACKGROUND and "--return-from-mode" not in sys.argv):
        box = QMessageBox()
        box.setWindowTitle("GameSync · Steam 集成")
        box.setText("是否启用全部 Steam 集成功能？")
        info = ("登录 KDE 后在托盘运行，自动检测 Steam 游戏。退出游戏后按设置备份和同步，"
                "未纳管游戏会提示配置。\n\nSteam 完全退出后，仅为本机已配置并启用同步的游戏"
                "自动写入启动选项，方便启动前检查云端存档。")
        if ARMADA:
            info += "\n\n进入游戏模式时将自动启动后台服务。"
        if enabled:
            info += "\n\n已检测到旧版集成。选择稍后决定会保留当前设置。"
        box.setInformativeText(info + "\n\n可在「设置 → Steam 集成」更改。")
        yes = box.addButton("全部启用", QMessageBox.ButtonRole.AcceptRole)
        no = box.addButton("不启用", QMessageBox.ButtonRole.DestructiveRole)
        box.addButton("稍后决定", QMessageBox.ButtonRole.RejectRole)
        box.exec()
        choice = box.clickedButton()
        if choice in (yes, no):
            try:
                maintenance.configure(DATA, HERE, ARMADA, choice == yes)
                enabled = choice == yes
            except (OSError, subprocess.SubprocessError):
                QMessageBox.warning(None, "GameSync", "未完成 Steam 集成设置。关闭集成前请先完全退出 Steam，"
                                    "并检查用户服务是否正常。可稍后在设置中重试。")
    return bool(enabled)


def import_pad():
    if DATA.exists() or not (PAD / "webdav.cred").exists():
        return
    settings = QSettings(str(PAD / "connection.ini"), QSettings.IniFormat)
    result = subprocess.run(
        ["/usr/bin/systemd-creds", "--user", "--name=gamesync-pad-webdav",
         "--no-ask-password", "decrypt", "-", "-"],
        input=(PAD / "webdav.cred").read_bytes(), capture_output=True, check=True, timeout=8)
    account = json.loads(result.stdout)
    for key in ("webdavUrl", "webdavRoot", "webdavUsername"):
        if account.get(key) != settings.value(key, "GameSync" if key == "webdavRoot" else ""):
            raise ValueError("连接已变更")
    # Only the sealed login is trusted. Do not pass credentials via Qt JS or argv.
    report = subprocess.run([CORE, "--import-pad"], input=result.stdout, capture_output=True,
                            check=True, timeout=85)
    print(report.stdout.decode().strip())


class Assets(QWebEngineUrlRequestInterceptor):
    def interceptRequest(self, info):
        url = info.requestUrl()
        kind = info.resourceType()
        types = QWebEngineUrlRequestInfo.ResourceType
        allowed = False
        if url.isLocalFile():
            path = Path(url.toLocalFile()).resolve()
            allowed = (path == INDEX and kind == types.ResourceTypeMainFrame
                       or path.is_relative_to(WEB / "assets") and kind != types.ResourceTypeSubFrame)
        elif url.scheme() in ("data", "blob", "https"):
            allowed = kind == types.ResourceTypeImage
        info.block(not allowed)


class Page(QWebEnginePage):
    def acceptNavigationRequest(self, url, kind, main):
        return main and url.isLocalFile() and Path(url.toLocalFile()).resolve() == INDEX

    def javaScriptConsoleMessage(self, level, message, line, source):
        # Console messages can include user data. Only keep location and severity.
        if level == QWebEnginePage.JavaScriptConsoleMessageLevel.ErrorMessageLevel:
            print("GameSync UI error at line", line, file=sys.stderr)


class Bridge(QObject):
    message = Signal(str)

    def __init__(self, window):
        super().__init__(window)
        self.window = window
        self.buffer = bytearray()
        self.core = QProcess(self)
        self.core.readyReadStandardOutput.connect(self.receive)
        self.core.readyReadStandardError.connect(self.core.readAllStandardError)
        self.core.finished.connect(self.stopped)
        self.core.start(CORE, ["--manual-session" if MANUAL else "--qt"])
        if not self.core.waitForStarted(5000):
            raise RuntimeError("后端启动失败")

    def write(self, raw):
        self.core.write(raw.encode("utf-8") + b"\n")

    @Slot(str)
    def request(self, raw):
        # Only JS RPC requests can go down this path. Native dialogs reply separately.
        obj = json.loads(raw)
        if (isinstance(obj.get("id"), int) and obj["id"] > 0
                and isinstance(obj.get("method"), str)
                and isinstance(obj.get("args"), list) and "dialog" not in obj):
            self.write(raw)

    @Slot(str, result=bool)
    def copy(self, text):
        QApplication.clipboard().setText(text)
        return True

    @Slot(result=bool)
    def maximised(self):
        return self.window.isMaximized() or self.window.isFullScreen()

    @Slot(str)
    def control(self, action):
        w = self.window
        if action == "toggle":
            w.showNormal() if self.maximised() else w.showMaximized()
        elif action == "minimise":
            w.showMinimized()
        elif action == "move" and not self.maximised():
            w.windowHandle().startSystemMove()
        elif action == "hide":
            w.close()
        elif action == "report-shown" and w.has_note:
            (DATA / "game-mode-result.txt").unlink(missing_ok=True)
            (DATA / "game-mode-setup.json").unlink(missing_ok=True)
            w.has_note = False

    def receive(self):
        self.buffer.extend(bytes(self.core.readAllStandardOutput()))
        while (end := self.buffer.find(b"\n")) >= 0:
            raw = self.buffer[:end].decode()
            del self.buffer[:end + 1]
            obj = json.loads(raw)
            if "dialog" in obj:
                QTimer.singleShot(0, lambda item=obj: self.dialog(item))
            elif obj.get("event") == "desktop:quit":
                self.window.quit()
            elif obj.get("event") == "desktop:show":
                self.window.reveal()
            elif obj.get("event") in ("desktop:install", "desktop:configure"):
                self.window.restart = (obj["event"], obj["args"][0])
                self.window.quit()
            else:
                self.message.emit(raw)

    def dialog(self, obj):
        options = obj["options"]
        start = Path(options["DefaultDirectory"] or Path.home())
        if options["DefaultFilename"]:
            start /= options["DefaultFilename"]
        args = (self.window, options["Title"], str(start))
        filters = ";;".join(f"{f['DisplayName']} ({f['Pattern']})" for f in options["Filters"] or [])
        if obj["mode"] == "folder":
            path = QFileDialog.getExistingDirectory(*args)
        elif obj["mode"] == "save":
            path = QFileDialog.getSaveFileName(*args, filters)[0]
        else:
            path = QFileDialog.getOpenFileName(*args, filters)[0]
        self.write(json.dumps({"dialog": obj["dialog"], "path": path}))

    def stopped(self, code, status):
        if not self.window.quitting:
            QMessageBox.critical(self.window, "GameSync", "本地服务已停止，请检查配置后再启动。")
        QApplication.quit()


class Window(QMainWindow):
    def __init__(self):
        super().__init__()
        self.quitting = False
        self.restart = None
        self.setWindowTitle("GameSync")
        self.setWindowFlag(Qt.WindowType.FramelessWindowHint)
        self.setMinimumSize(720, 510)
        self.resize(1152, 790)
        self.view = QWebEngineView(self)
        self.setCentralWidget(self.view)
        self.profile = QWebEngineProfile(self)
        self.assets = Assets(self.profile)
        self.profile.setUrlRequestInterceptor(self.assets)
        self.page = Page(self.profile, self.view)
        self.view.setPage(self.page)
        cfg = self.page.settings()
        for family in ("SansSerifFont", "StandardFont"):
            cfg.setFontFamily(getattr(QWebEngineSettings.FontFamily, family), "Noto Sans CJK SC")
        for name, value in {"JavascriptCanOpenWindows": False, "LocalContentCanAccessFileUrls": True,
                            "LocalContentCanAccessRemoteUrls": True, "AllowRunningInsecureContent": False,
                            "LocalStorageEnabled": True}.items():
            cfg.setAttribute(getattr(QWebEngineSettings.WebAttribute, name), value)
        self.channel = QWebChannel(self.page)
        self.bridge = Bridge(self)
        self.channel.registerObject("desktop", self.bridge)
        self.page.setWebChannel(self.channel)
        channel_js = QFile(":/qtwebchannel/qwebchannel.js")
        if not channel_js.open(QIODevice.OpenModeFlag.ReadOnly):
            raise RuntimeError("缺少 Qt WebChannel")
        script = QWebEngineScript()
        script.setInjectionPoint(QWebEngineScript.InjectionPoint.DocumentCreation)
        script.setWorldId(QWebEngineScript.ScriptWorldId.MainWorld)
        script.setRunsOnSubFrames(False)
        note = DATA / "game-mode-result.txt"
        self.has_note = note.is_file()
        report = note.read_text(encoding="utf-8")[:900] if self.has_note else ""
        pending = []
        setup = DATA / "game-mode-setup.json"
        if setup.is_file():
            try:
                pending = [{"appId": i, "name": n} for i, n in json.loads(setup.read_text()).items()
                           if i.isdecimal() and isinstance(n, str)]
            except (OSError, ValueError, AttributeError):
                pass
        script.setSourceCode(bytes(channel_js.readAll()).decode() + "\n;\n" +
                             (HERE / "bridge.js").read_text(encoding="utf-8") +
                             "\nwindow.gamesyncGameMode = " + json.dumps(ARMADA) + ";" +
                             "\nwindow.gamesyncSteamEnabled = " + json.dumps(bool(maintenance.preference(DATA))) + ";" +
                             "\nwindow.gamesyncLastSession = " + json.dumps(report) + ";" +
                             "\nwindow.gamesyncPendingSetup = " + json.dumps(pending) + ";" +
                             ("\nwindow.gamesyncManualSession = true;" if MANUAL else ""))
        self.page.scripts().insert(script)
        self.tray = QSystemTrayIcon(QApplication.windowIcon(), self)
        self.menu = QMenu(self)
        self.menu.addAction("显示 GameSync", self.reveal)
        if MANUAL:
            self.resume_action = self.menu.addAction("恢复定时同步", self.resume)
        self.menu.addAction("退出", self.quit)
        self.tray.setContextMenu(self.menu)
        self.tray.setToolTip("GameSync · 定时同步已暂停" if MANUAL else "GameSync")
        self.tray.activated.connect(self.activate_tray)
        if QSystemTrayIcon.isSystemTrayAvailable():
            self.tray.show()
        self.view.loadFinished.connect(self.loaded)
        self.view.load(QUrl.fromLocalFile(str(INDEX)))

    def loaded(self, ok):
        if not ok and not self.quitting:
            QMessageBox.critical(self, "GameSync", "无法加载本地界面，请重新安装完整的 Linux 包。")
            self.quit()

    def resizeEvent(self, event):
        super().resizeEvent(event)
        if hasattr(self, "view"):
            self.view.setZoomFactor(min(1.0, self.width() / 1200, self.height() / 780))

    def activate_tray(self, reason):
        if reason in (QSystemTrayIcon.ActivationReason.Trigger, QSystemTrayIcon.ActivationReason.DoubleClick):
            self.reveal()

    def reveal(self):
        if self.isMinimized():
            self.showNormal()
        self.show()
        self.raise_()
        self.activateWindow()

    def closeEvent(self, event):
        if self.quitting:
            event.accept()
        elif self.tray.isVisible() and QSystemTrayIcon.isSystemTrayAvailable():
            event.ignore()
            self.hide()
        else:
            event.ignore()
            self.quit()

    def resume(self):
        self.bridge.write(json.dumps({"method": "desktop:resume"}))
        self.resume_action.setVisible(False)
        self.tray.setToolTip("GameSync")

    def quit(self):
        if not self.quitting:
            self.quitting = True
            self.tray.hide()
            self.hide()
            self.bridge.core.closeWriteChannel()


def main():
    global ARMADA
    if "--check-installation" in sys.argv:
        return 0
    os.umask(0o077)
    app = QApplication(sys.argv[:1])
    app.setApplicationName("GameSync")
    app.setDesktopFileName("gamesync-desktop")
    app.setQuitOnLastWindowClosed(False)
    app.setFont(QFont("Noto Sans CJK SC", 10))
    app.setWindowIcon(QIcon(str(HERE / "icon.png")))
    PAD.mkdir(parents=True, exist_ok=True)
    lock = QLockFile(str(PAD / "running.lock"))
    lock.setStaleLockTime(0)
    waiting = None
    wait_until = time.monotonic() + 45
    while not lock.tryLock(150):
        if BACKGROUND and time.monotonic() < wait_until:
            time.sleep(0.35)
            continue
        if BACKGROUND:
            return 0
        client = QLocalSocket()
        client.connectToServer(SOCKET)
        if client.waitForConnected(150):
            client.disconnectFromServer()
            return 0
        # Gamescope can exit before the save upload finishes. Let the service
        # release the shared lock before opening the desktop store.
        if "--import-pad" not in sys.argv and (DATA / "game-mode-result.txt").is_file():
            if waiting is None:
                waiting = QProgressDialog("正在等待游戏模式后台完成备份和同步…", "稍后再看", 0, 0)
                waiting.setWindowTitle("GameSync")
                waiting.setMinimumWidth(400)
                waiting.show()
            app.processEvents()
            if waiting.wasCanceled():
                return 0
            continue
        if "--return-from-mode" in sys.argv:
            return 0
        if "--import-pad" not in sys.argv:
            QMessageBox.information(None, "GameSync", "游戏模式后台正在运行，或 GameSync Pad 尚未退出。请稍后再打开桌面版。")
        return 1
    if waiting:
        waiting.hide()
    if "--return-from-mode" in sys.argv and not (DATA / "game-mode-result.txt").is_file():
        return 0
    # Opening the desktop again cancels a switch that did not complete.
    (DATA / "game-mode-launch.json").unlink(missing_ok=True)
    try:
        import_pad()
    except (ValueError, OSError, subprocess.SubprocessError):
        if "--import-pad" in sys.argv:
            print("导入失败，原配置未改动。", file=sys.stderr)
            return 1
        if QMessageBox.question(None, "GameSync", "未能导入轻量版配置。要打开空白游戏库，稍后手动配置吗？",
                                QMessageBox.Yes | QMessageBox.No, QMessageBox.No) != QMessageBox.Yes:
            return 1
    if "--import-pad" in sys.argv:
        return 0
    enabled = setup_steam("--configure-steam" in sys.argv)
    if BACKGROUND and not enabled:
        return 0
    ARMADA = ARMADA and enabled
    os.environ["GAMESYNC_STEAM_INTEGRATION"] = "1" if enabled else "0"
    os.environ["GAMESYNC_ARMADA_MODE"] = "1" if ARMADA else "0"
    server = QLocalServer()
    server.removeServer(SOCKET)
    if not server.listen(SOCKET):
        return 1
    window = Window()

    def raise_window():
        peer = server.nextPendingConnection()
        if peer:
            peer.deleteLater()
        window.reveal()

    server.newConnection.connect(raise_window)
    if not BACKGROUND or window.has_note or not window.tray.isVisible():
        window.showMaximized()
    code = app.exec()
    if window.bridge.core.state() != QProcess.ProcessState.NotRunning:
        window.bridge.core.closeWriteChannel()
        window.bridge.core.waitForFinished(5000)
    server.close()
    if window.restart:
        event, receipt = window.restart
        if (window.bridge.core.state() != QProcess.ProcessState.NotRunning
                or window.bridge.core.exitCode() != 0):
            QMessageBox.warning(None, "GameSync", "后台未正常关闭，已取消本次操作。")
            return 1
        args = ["--manual-session"] if MANUAL else []
        if event == "desktop:install":
            try:
                maintenance.install(receipt, DATA, HERE)
            except Exception as error:
                QMessageBox.warning(None, "GameSync", "安装失败，请检查安装目录和下载包。\n" + str(error)[:200])
        else:
            args.append("--configure-steam")
        # Keep the shared lock through replacement. Start the new Qt host with
        # the same user, environment and manual-session preference.
        lock.unlock()
        os.chdir(HERE)
        os.execv(str(HERE / "GameSync.sh"), ["GameSync.sh", *args])
    return code


if __name__ == "__main__":
    sys.exit(main())
