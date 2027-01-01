"""Touch overlay for a single unknown Steam title. No access to the store."""
import json
import os
from pathlib import Path
import subprocess
import sys

from PySide6.QtCore import Qt, QTimer
from PySide6.QtWidgets import (QApplication, QFrame, QHBoxLayout, QLabel, QListWidget,
                               QPushButton, QScroller, QVBoxLayout, QWidget)


def folders(data):
    """Offer specific game folders, never the whole prefix or Steam library."""
    prefix = Path(data["prefix"])
    install = Path(data["install"])
    roots = [prefix / "AppData" / part for part in ("Roaming", "LocalLow", "Local")]
    roots.extend([prefix / "Documents", prefix / "Saved Games"])
    candidates = {}
    for root in roots:
        if root.is_symlink() or not root.is_dir():
            continue
        for folder, dirs, files in os.walk(root):
            path = Path(folder)
            depth = len(path.relative_to(root).parts)
            dirs[:] = [d for d in dirs if d.lower() not in {
                "microsoft", "windows", "temp", "crashdumps", "steam", "wine",
                "packages", "d3dscache", "cache", "nvidia", "cef", "logs", "webcache",
            }] if depth < 3 else []
            if depth and any(f.lower() != "desktop.ini" for f in files):
                candidates[path] = str(path.relative_to(prefix))
            if len(candidates) >= 60:
                break
    if install.is_dir():
        for path in install.iterdir():
            if path.name.lower() in {"save", "saves", "savedata", "saved", "savegame", "savegames"} and path.is_dir() and not path.is_symlink():
                candidates[path] = "游戏目录 / " + path.name
    if data.get("hint"):
        path = Path(data["hint"])
        if path.name == "remote" and path.is_dir() and not path.is_symlink():
            candidates[path] = "Steam 缓存 / " + path.parent.name + "/remote"
    return candidates


class Overlay(QWidget):
    def __init__(self, data):
        super().__init__()
        self.data = data
        self.result = {"action": "later"}
        self.setWindowFlags(Qt.FramelessWindowHint | Qt.WindowStaysOnTopHint)
        self.setAttribute(Qt.WA_TranslucentBackground)
        self.setWindowTitle("GameSync")
        size = QApplication.primaryScreen().geometry()
        self.setGeometry(size)
        scale = min(size.width()/1280, size.height()/720)
        self.setStyleSheet("""
            QFrame#panel {background:#faf7f0; border-radius:20px;}
            QWidget {color:#26231e; font-family:"Noto Sans CJK SC"; font-size:%dpx;}
            QLabel#title {font-size:%dpx; font-weight:bold;}
            QLabel#brand {color:#b83a14;font-weight:bold;}
            QPushButton {background:#ece6dc; border-radius:12px; padding:10px 20px;}
            QPushButton#primary {color:white; background:#cc461e;}
            QPushButton:pressed {background:#d2c5b0;}
            QPushButton:focus {border:2px solid #805333;}
            QListWidget {background:white;border:1px solid #dad4ca;border-radius:12px;}
            QListWidget::item {padding:10px;}
            QListWidget::item:selected {background:#fce3d5;color:#92340f;}
        """ % (max(15, int(21*scale)), max(20, int(30*scale))))
        outer = QVBoxLayout(self)
        self.panel = QFrame()
        self.panel.setObjectName("panel")
        self.panel.setFixedWidth(int(size.width() * .69))
        outer.addWidget(self.panel, 0, Qt.AlignCenter)
        self.layout_box = QVBoxLayout(self.panel)
        self.layout_box.setContentsMargins(32, 26, 32, 26)
        self.layout_box.setSpacing(15)
        self.label("GameSync    /    Steam 游戏模式", "brand")
        self.label(data["name"][:80], "title")
        self.caption = self.label("尚未配置这款游戏的存档。要加入管理并在退出游戏后同步吗？")
        self.options = QListWidget()
        self.options.setFixedHeight(int(size.height() * .29))
        QScroller.grabGesture(self.options.viewport(), QScroller.TouchGesture)
        self.layout_box.addWidget(self.options)
        self.options.hide()
        row = QHBoxLayout()
        self.layout_box.addLayout(row)
        self.ignore = QPushButton("本次忽略")
        self.later = QPushButton("回桌面再配")
        self.next = QPushButton("立即配置")
        self.next.setObjectName("primary")
        for button in (self.ignore, self.later, self.next):
            button.setMinimumHeight(max(46, int(scale*54)))
            row.addWidget(button)
        self.ignore.clicked.connect(lambda: self.finish("ignore"))
        self.later.clicked.connect(self.close)
        self.next.clicked.connect(self.advance)
        self.stage = 0
        self.timer = QTimer(self)
        self.timer.timeout.connect(self.close)
        self.timer.start(25000)
        if "notice" in data:
            self.caption.setText(data["notice"])
            self.later.hide()
            self.ignore.setText("取消启动" if data["canPlay"] else "知道了")
            self.next.setVisible(data["canPlay"])
            self.next.setText("使用本地存档")
            self.ignore.setFocus()
            self.timer.start(60000)

    def label(self, text, name=""):
        widget = QLabel()
        widget.setTextFormat(Qt.PlainText)
        widget.setText(text)
        widget.setWordWrap(True)
        widget.setObjectName(name)
        self.layout_box.addWidget(widget)
        return widget

    def finish(self, action):
        self.result["action"] = action
        self.close()

    def advance(self):
        if "notice" in self.data:
            if self.data["canPlay"]:
                self.finish("local")
            return
        self.timer.start(90000)
        if self.stage == 0:
            exes = self.data.get("executables") or []
            self.paths = folders(self.data)
            if not self.data["new"] or not self.data["account"] or not exes or not self.paths:
                self.caption.setText("需要核对现有记录、账号或游戏路径。请回桌面完成配置，本次不会改动存档。")
                self.next.hide()
                return
            self.caption.setText("选择启动程序")
            self.options.addItems([e["relativePath"] for e in exes])
            self.options.setCurrentRow(0)
            self.options.show()
            self.next.setText("选择存档")
            self.stage = 1
        elif self.stage == 1:
            self.result["exe"] = self.data["executables"][self.options.currentRow()]["path"]
            self.options.clear()
            self.options.addItems(list(self.paths.values()))
            self.options.setCurrentRow(-1)
            self.caption.setText("点选游戏专用存档目录。退出后将备份并同步至「%s」，冲突时等待手动处理。" % self.data["account"])
            self.next.setText("加入并同步")
            self.stage = 2
        elif self.options.currentRow() >= 0:
            self.result["save"] = str(list(self.paths)[self.options.currentRow()])
            self.finish("manage")
        else:
            self.caption.setText("请先点选实际存档目录。不确定时，请选「回桌面再配」。")

    def keyPressEvent(self, event):
        if event.key() == Qt.Key_Escape:
            self.finish("ignore")
        else:
            super().keyPressEvent(event)

    def present(self):
        # This window alone requests overlay input. Closing destroys both properties.
        for prop in ("STEAM_OVERLAY", "STEAM_INPUT_FOCUS"):
            subprocess.run(["/usr/bin/xprop", "-id", str(int(self.winId())), "-f", prop,
                            "32c", "-set", prop, "1"], check=True, timeout=2)
        self.show()
        self.raise_()
        # Steam may have its own dialog open. Never leave an inaccessible
        # input layer in front of the game.
        QTimer.singleShot(3500, lambda: None if self.isActiveWindow() else self.close())


class Toast(QWidget):
    """Gamescope status notice without an input or keyboard focus request."""
    def __init__(self, data):
        super().__init__()
        self.setWindowFlags(Qt.FramelessWindowHint | Qt.WindowStaysOnTopHint |
                            Qt.WindowTransparentForInput | Qt.WindowDoesNotAcceptFocus | Qt.Tool)
        self.setAttribute(Qt.WA_TranslucentBackground)
        self.setAttribute(Qt.WA_ShowWithoutActivating)
        self.setAttribute(Qt.WA_TransparentForMouseEvents)
        screen = QApplication.primaryScreen().geometry()
        self.setGeometry(screen)
        scale = min(screen.width() / 1280, screen.height() / 720)
        outer = QVBoxLayout(self)
        pad = max(14, round(22 * scale))
        outer.setContentsMargins(pad, pad, pad, pad)
        panel = QFrame()
        panel.setObjectName("notice")
        panel.setFixedWidth(min(screen.width() - pad * 2, max(340, int(395 * scale))))
        panel.setStyleSheet("""
            QFrame#notice {background:rgba(27,31,39,240); border-radius:14px; border:1px solid #586273;}
            QLabel {font-family:"Noto Sans CJK SC"; font-size:%dpx; color:#faf7f0;}
            QLabel#name {font-size:%dpx; font-weight:600; color:#ffb98c;}
        """ % (max(16, int(scale * 20)), max(13, int(scale * 15))))
        outer.addWidget(panel, 0, Qt.AlignRight | Qt.AlignTop)
        box = QVBoxLayout(panel)
        box.setContentsMargins(pad, pad // 2, pad, pad // 2)
        for title, text in [(True, "GameSync   ·   " + data["name"][:32]), (False, data["toast"])]:
            label = QLabel()
            label.setTextFormat(Qt.PlainText)
            label.setWordWrap(True)
            if title:
                label.setObjectName("name")
            label.setText(text)
            box.addWidget(label)

    def present(self):
        subprocess.run(["/usr/bin/xprop", "-id", str(int(self.winId())), "-f", "STEAM_OVERLAY",
                        "32c", "-set", "STEAM_OVERLAY", "1"], check=True, timeout=2)
        self.show()
        QTimer.singleShot(1800, self.close)


if __name__ == "__main__":
    os.environ["QT_QPA_PLATFORM"] = "xcb"
    app = QApplication(["GameSync"])
    data = json.load(sys.stdin)
    if "toast" in data:
        toast = Toast(data)
        toast.present()
        sys.exit(app.exec())
    if "notice" in data:
        data["name"] = "启动前同步"
    dialog = Overlay(data)
    dialog.present()
    app.exec()
    print(json.dumps(dialog.result))
