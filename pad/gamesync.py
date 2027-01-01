#!/usr/bin/env python3
"""Touch client for GameSync. One short-lived Go process per operation."""
import json
import os
import subprocess
import sys
import tempfile
from collections import Counter
from datetime import datetime
from pathlib import Path

from PySide6.QtCore import QDir, QLockFile, QProcess, QSettings, Qt, QTimer, QUrl
from PySide6.QtGui import QColor, QDesktopServices, QFont, QFontDatabase, QFontMetrics, QIcon, QPixmap
from PySide6.QtWidgets import (
    QApplication, QCheckBox, QDialog, QFileDialog, QFrame, QHeaderView, QHBoxLayout, QLabel,
    QLineEdit, QListWidget, QListWidgetItem, QMessageBox, QPushButton, QScroller,
    QScrollArea, QStackedWidget, QTableWidget, QTableWidgetItem, QVBoxLayout, QWidget,
)

HERE = Path(__file__).resolve().parent
HELPER = HERE / ("gamesync-sync.exe" if os.name == "nt" else "gamesync-sync")
LOGO = HERE / "icon.png"
DATA = Path(os.environ.get("XDG_DATA_HOME", ""))
if not DATA.is_absolute():
    DATA = Path.home() / ".local/share"
DATA /= "gamesync-pad"
CREDS = Path("/usr/bin/systemd-creds")
SAVED = DATA / "webdav.cred"


def user_credential(operation, payload):
    return subprocess.run(
        [str(CREDS), "--user", "--name=gamesync-pad-webdav", "--no-ask-password",
         operation, "-", "-"],
        input=payload, capture_output=True, check=True, timeout=6,
    ).stdout


def save_login(account):
    # Store the destination with the password, so editing connection.ini
    # cannot direct a saved credential to a different server.
    if not account["webdavUrl"].startswith("https://"):
        raise ValueError("HTTPS required")
    payload = json.dumps(account, ensure_ascii=False).encode("utf-8")
    sealed = user_credential("encrypt", payload)
    if not sealed or user_credential("decrypt", sealed) != payload:
        raise ValueError("Credential verification failed")
    with tempfile.NamedTemporaryFile(dir=DATA, delete=False) as f:
        f.write(sealed)
    os.replace(f.name, SAVED)


def read_login(fields):
    account = json.loads(user_credential("decrypt", SAVED.read_bytes()))
    if (not isinstance(account, dict) or not isinstance(account.get("webdavPassword"), str)
            or not account["webdavPassword"] or not fields["webdavUrl"].startswith("https://")
            or any(account.get(k) != fields[k] for k in ("webdavUrl", "webdavRoot", "webdavUsername"))):
        raise ValueError("Connection changed")
    return account

STYLE = """
QWidget {color:#25304c;font-size:15px;}
QWidget#pad, QDialog {background:#f3f5fb;}
QFrame#card {background:white;border:1px solid #e1e5f1;border-radius:18px;}
QFrame#intro {background:#e6eafd;border-radius:18px;}
QLabel {background:transparent;}
QLabel#title {font-size:27px;font-weight:700;}
QLabel#heading {font-size:19px;font-weight:650;}
QLabel#caption {color:#606f89;font-size:14px;}
QLabel#step {font-size:15px;font-weight:600;color:#394a94;}
QLabel#badge {font-size:13px;color:#3c4ea3;background:#e9edff;
    border-radius:10px;padding:5px 10px;font-weight:600;}
QLineEdit {background:#f8f9fd;border:1px solid #dce1ed;border-radius:10px;
    padding:0px 12px;min-height:44px;selection-background-color:#5264c8;}
QLineEdit:focus {border:1px solid #6574d9;background:white;}
QPushButton {border:1px solid #d9deef;background:white;font-weight:600;
    padding:0px 16px;min-height:43px;border-radius:10px;}
QPushButton:pressed {background:#edf0fa;}
QPushButton#primary {background:#485bc1;color:white;border:1px solid #485bc1;}
QPushButton#primary:pressed {background:#3447a6;}
QPushButton#primary:disabled, QPushButton:disabled {background:#eceef6;color:#838ca5;border-color:#eceef6;}
QListWidget, QTableWidget {background:white;border:none;outline:none;alternate-background-color:#f6f7fc;}
QListWidget::item {padding:14px 12px;margin:2px 0;border-radius:10px;}
QListWidget::item:selected {background:#e9edff;color:#314398;}
QHeaderView::section {background:#f1f4fb;color:#566480;border:none;padding:8px;font-size:13px;}
QScrollArea {border:none;background:transparent;}
QScrollBar:vertical {width:10px;background:transparent;}
QScrollBar::handle:vertical {background:#cbd3e4;border-radius:5px;min-height:35px;}
QScrollBar::add-line:vertical,QScrollBar::sub-line:vertical {height:0px;}
"""

ACTIONS = {"upload":"上传到云端", "download":"下载到平板", "delete_local":"删除平板文件",
           "delete_remote":"删除云端文件", "conflict":"两边有冲突"}


def configure_font(app):
    # Some Qt platform plugins do not populate the system font database.
    families = QFontDatabase.families(QFontDatabase.WritingSystem.SimplifiedChinese)
    if not families:
        directory = Path("/usr/share/fonts/google-noto-sans-cjk-fonts")
        for style in ("Regular", "Bold"):
            QFontDatabase.addApplicationFont(str(directory / f"NotoSansCJK-{style}.ttc"))
        families = QFontDatabase.families(QFontDatabase.WritingSystem.SimplifiedChinese)
    preferred = ["Noto Sans CJK SC", "Noto Sans SC", "Source Han Sans SC", "Microsoft YaHei"]
    for family in preferred + families:
        if family in families:
            font = QFont(family)
            metrics = QFontMetrics(font)
            if all(metrics.inFont(c) for c in "中文游戏库存档同步GameSync"):
                app.setFont(font)
                return family
    raise RuntimeError("Chinese font unavailable. Please install Noto Sans CJK SC.")


def label(text, kind="", wrap=False):
    w = QLabel()
    w.setTextFormat(Qt.PlainText)
    w.setObjectName(kind)
    w.setWordWrap(wrap)
    w.setText(text)
    return w


def button(text, handler, primary=False):
    w = QPushButton(text)
    if primary:
        w.setObjectName("primary")
    w.clicked.connect(handler)
    return w


def card(padding=22, kind="card"):
    frame = QFrame()
    frame.setObjectName(kind)
    layout = QVBoxLayout(frame)
    layout.setSpacing(12)
    layout.setContentsMargins(padding, padding, padding, padding)
    return frame, layout


def line(*widgets):
    row = QHBoxLayout()
    row.setSpacing(10)
    for w in widgets:
        if w is None:
            row.addStretch(1)
        else:
            row.addWidget(w)
    return row


def touch_scroll(view):
    QScroller.grabGesture(view.viewport(), QScroller.TouchGesture)


def describe(item, detailed=False):
    if not item:
        return "无文件"
    try:
        fmt = "%Y-%m-%d %H:%M:%S" if detailed else "%m-%d %H:%M"
        when = datetime.fromisoformat(item["modifiedAt"]).astimezone().strftime(fmt)
    except (ValueError, OverflowError, OSError):
        when = ""
    size = item["size"]
    amount = f"{size} B" if size < 1024 else f"{size/1024:.1f} KB" if size < 1048576 else f"{size/1048576:.1f} MB"
    return f"{when}   {amount}" if detailed else f"{when}\n{amount}"


class PadWindow(QWidget):
    def __init__(self):
        super().__init__()
        self.setObjectName("pad")
        self.setWindowTitle("GameSync Pad")
        self.setWindowIcon(QIcon(str(LOGO)))
        self.setStyleSheet(STYLE)
        self.resize(1120, 744)
        self.settings = QSettings(str(DATA / "connection.ini"), QSettings.IniFormat)
        self.process = None
        self.account = {}
        self.games = []
        self.current = None
        self.token = ""
        self.choice = ""
        self.preview = []
        layout = QVBoxLayout(self)
        layout.setContentsMargins(26, 16, 26, 14)
        layout.setSpacing(16)
        logo = label("")
        logo.setPixmap(QPixmap(str(LOGO)).scaled(40, 40, Qt.KeepAspectRatio, Qt.SmoothTransformation))
        self.refresh = button("刷新游戏库", self.load)
        self.logout = button("断开连接", self.disconnect_account)
        self.refresh.hide()
        self.logout.hide()
        layout.addLayout(line(logo, label("GameSync", "heading"), label("PAD", "badge"),
                              None, self.refresh, self.logout))
        self.stack = QStackedWidget()
        layout.addWidget(self.stack, 1)
        self.status = label("使用 Windows 版相同的 WebDAV 主连接。", "caption", True)
        layout.addWidget(self.status)
        self.login_page()
        self.library_page()
        if SAVED.is_file():
            self.remember.setChecked(True)
            QTimer.singleShot(0, self.connect_account)

    def login_page(self):
        scroller = QScrollArea()
        scroller.setWidgetResizable(True)
        touch_scroll(scroller)
        self.stack.addWidget(scroller)
        box = QWidget()
        box.setStyleSheet("QWidget#body {background:#f3f5fb}")
        box.setObjectName("body")
        scroller.setWidget(box)
        layout = QHBoxLayout(box)
        layout.setContentsMargins(0, 0, 0, 0)
        layout.setSpacing(18)
        intro, left = card(30, "intro")
        artwork = label("")
        artwork.setPixmap(QPixmap(str(LOGO)).scaled(94, 94, Qt.KeepAspectRatio, Qt.SmoothTransformation))
        left.addStretch()
        left.addWidget(artwork)
        left.addSpacing(8)
        left.addWidget(label("在平板上接着玩", "title"))
        left.addSpacing(12)
        for number, title, detail in [
            ("01", "电脑上传", "退出游戏，在 Windows 版同步一次。"),
            ("02", "平板接收", "选择同一款游戏，指定平板存档目录。"),
            ("03", "玩完再同步", "回到电脑后，先同步再启动游戏。"),
        ]:
            left.addWidget(label(number + "   " + title, "step"))
            left.addWidget(label(detail, "caption", True))
            left.addSpacing(4)
        left.addStretch()
        layout.addWidget(intro, 4)
        form, right = card(30)
        right.addStretch()
        right.addWidget(label("连接游戏库", "title"))
        right.addWidget(label("从主连接读取已有游戏。登录时不会自动同步存档。", "caption", True))
        self.fields = {}
        for key, title, placeholder in [
            ("webdavUrl", "WebDAV 地址", "https://dav.example.com/"),
            ("webdavRoot", "根目录", "GameSync"),
            ("webdavUsername", "用户名", "WebDAV 用户名"),
            ("webdavPassword", "密码", "WebDAV 密码或应用专用密码")
        ]:
            field = QLineEdit()
            field.setPlaceholderText(placeholder)
            if key == "webdavPassword":
                field.setEchoMode(QLineEdit.Password)
                field.returnPressed.connect(self.connect_account)
            else:
                field.setText(self.settings.value(key, "GameSync" if key == "webdavRoot" else ""))
            right.addWidget(label(title))
            right.addWidget(field)
            self.fields[key] = field
        self.remember = QCheckBox("加密记住密码，下次自动连接（仅 HTTPS）")
        self.remember.setMinimumHeight(38)
        self.remember.setVisible(CREDS.is_file())
        right.addWidget(self.remember)
        right.addWidget(button("连接并读取游戏库", self.connect_account, True))
        right.addStretch()
        layout.addWidget(form, 5)

    def library_page(self):
        page = QWidget()
        self.stack.addWidget(page)
        layout = QHBoxLayout(page)
        layout.setContentsMargins(0, 0, 0, 0)
        layout.setSpacing(16)
        library, left = card(16)
        library.setMinimumWidth(230)
        library.setMaximumWidth(340)
        self.library_title = label("游戏库", "heading")
        left.addWidget(self.library_title)
        self.search = QLineEdit()
        self.search.setPlaceholderText("搜索游戏或 AppID")
        self.search.setClearButtonEnabled(True)
        self.search.textChanged.connect(self.filter_games)
        left.addWidget(self.search)
        self.items = QListWidget()
        self.items.setHorizontalScrollBarPolicy(Qt.ScrollBarAlwaysOff)
        self.items.setVerticalScrollMode(QListWidget.ScrollPerPixel)
        self.items.currentItemChanged.connect(self.select_game)
        touch_scroll(self.items)
        left.addWidget(self.items)
        layout.addWidget(library, 3)
        detail, right = card()
        self.title = label("", "title")
        self.title.setMinimumWidth(0)
        self.title.setWordWrap(True)
        self.title.setMaximumHeight(72)
        self.last = label("", "caption")
        right.addWidget(self.title)
        right.addWidget(self.last)
        self.path = QLineEdit()
        self.path.setPlaceholderText("选择该游戏实际使用的存档文件夹")
        self.path.textChanged.connect(self.reset_preview)
        self.path.setClearButtonEnabled(True)
        self.browse = button("浏览", lambda: self.choose_folder(self.path.text()))
        self.steam = button("Steam 目录", self.hints)
        right.addLayout(line(self.path, self.browse, self.steam))
        self.explain = label("", "caption", True)
        right.addWidget(self.explain)
        self.table = QTableWidget(0, 4)
        self.table.setHorizontalHeaderLabels(["操作", "文件路径", "平板", "云端"])
        self.table.setEditTriggers(QTableWidget.NoEditTriggers)
        self.table.setSelectionMode(QTableWidget.NoSelection)
        self.table.setShowGrid(False)
        self.table.setAlternatingRowColors(True)
        self.table.verticalHeader().hide()
        self.table.verticalHeader().setDefaultSectionSize(max(54, self.table.fontMetrics().height() * 2 + 8))
        self.table.horizontalHeader().setSectionResizeMode(1, QHeaderView.Stretch)
        self.table.setColumnWidth(0, 116)
        self.table.setColumnWidth(2, 124)
        self.table.setColumnWidth(3, 124)
        self.table.setMinimumHeight(112)
        self.table.setVerticalScrollMode(QTableWidget.ScrollPerPixel)
        self.table.cellClicked.connect(self.show_change)
        touch_scroll(self.table)
        right.addWidget(self.table, 1)
        self.note = label("", "step", True)
        right.addWidget(self.note)
        self.keep_pad = button("冲突保留平板", lambda: self.scan("local"))
        self.keep_cloud = button("冲突保留云端", lambda: self.scan("remote"))
        self.review = button("预览变化", lambda: self.scan(""), True)
        self.apply_btn = button("确认同步", self.confirm, True)
        self.backups = button("本地备份", self.open_backups)
        right.addLayout(line(self.backups, None, self.keep_pad, self.keep_cloud, self.review, self.apply_btn))
        layout.addWidget(detail, 8)
        self.select_game(None)

    def notify(self, text, error=False):
        self.status.setStyleSheet("color:#ad3745" if error else "color:#526485")
        self.status.setText(text)

    def call(self, payload, callback, message):
        if self.process is not None:
            return
        self.notify(message)
        self.stack.setEnabled(False)
        self.refresh.setEnabled(False)
        self.logout.setEnabled(False)
        process = self.process = QProcess(self)

        def done(*_):
            if self.process is not process:
                return
            self.process = None
            self.stack.setEnabled(True)
            self.refresh.setEnabled(True)
            self.logout.setEnabled(True)
            output = bytes(process.readAllStandardOutput())
            process.deleteLater()
            try:
                response = json.loads(output)
            except (ValueError, UnicodeError):
                response = {"error": "无法运行同步程序。请确认解压完整，并允许执行 gamesync-sync。"}
            if "error" in response:
                self.reset_preview()
                self.notify(response["error"], True)
            else:
                callback(response)

        process.finished.connect(done)
        process.errorOccurred.connect(lambda code: done() if code == QProcess.FailedToStart else None)
        process.start(str(HELPER), [])
        process.write(json.dumps(payload, ensure_ascii=False).encode("utf-8"))
        process.closeWriteChannel()

    def connect_account(self):
        self.account = {k: f.text() if k == "webdavPassword" else f.text().strip()
                        for k, f in self.fields.items()}
        if self.remember.isChecked() and not self.account["webdavPassword"] and SAVED.is_file():
            try:
                self.account = read_login(self.account)
            except (OSError, ValueError, subprocess.SubprocessError):
                self.notify("无法使用已保存的连接，请核对地址并重新输入密码。", True)
                return
        if not all(self.account[k] for k in ("webdavUrl", "webdavUsername", "webdavPassword")):
            self.notify("请填写地址、用户名和密码。", True)
            return
        if self.account["webdavUrl"].lower().startswith("http://"):
            if not self.ask("此连接使用 HTTP，账号和存档传输没有加密。确认使用这个地址吗？"):
                return
        self.load()

    def load(self):
        self.call({"action":"list", "account":self.account}, self.show_games, "正在读取云端游戏库…")

    def show_games(self, data):
        warning = ""
        if self.stack.currentIndex() == 0:
            try:
                if self.remember.isChecked() and self.fields["webdavPassword"].text():
                    save_login(self.account)
                elif not self.remember.isChecked():
                    SAVED.unlink(missing_ok=True)
            except (OSError, ValueError, subprocess.SubprocessError):
                warning = "已连接，但无法更新系统加密凭据，下次可能需要重新登录。"
        self.logout.setText("断开并忘记密码" if SAVED.is_file() else "断开连接")
        for k, v in self.account.items():
            if k != "webdavPassword":
                self.settings.setValue(k, v)
        self.settings.sync()
        self.fields["webdavPassword"].clear()
        self.games = data.get("games", [])
        self.stack.setCurrentIndex(1)
        self.logout.show()
        self.refresh.show()
        self.library_title.setText(f"游戏库   {len(self.games)}")
        self.filter_games()
        self.notify(warning or "已连接主存储。同步时请让两台设备上的游戏保持关闭。", bool(warning))

    def disconnect_account(self):
        if SAVED.is_file():
            if not self.ask("断开后会忘记平板保存的密码，游戏目录和存档不受影响。"):
                return
            try:
                SAVED.unlink()
            except OSError:
                self.notify("未能移除已保存的凭据。", True)
                return
        self.remember.setChecked(False)
        self.account.clear()
        self.games.clear()
        self.items.clear()
        self.search.clear()
        self.stack.setCurrentIndex(0)
        self.refresh.hide()
        self.logout.hide()
        self.notify("已断开连接，重新连接时请再次输入密码。")

    def filter_games(self):
        key = self.search.text().strip().casefold()
        active = self.current and self.current["id"]
        self.items.clear()
        which = 0
        for game in self.games:
            if key and key not in (game["name"]+" "+game["appId"]).casefold():
                continue
            if game["id"] == active:
                which = self.items.count()
            item = QListWidgetItem(game["name"] or game["id"])
            item.setData(Qt.UserRole, game["id"])
            item.setToolTip(game["name"])
            self.items.addItem(item)
        if self.items.count():
            self.items.setCurrentRow(which)
        else:
            self.select_game(None)

    def select_game(self, item, _previous=None):
        self.current = next((g for g in self.games if item and g["id"] == item.data(Qt.UserRole)), None)
        g = self.current or {}
        self.title.setText(g.get("name") or ("没有匹配的游戏" if self.games else "游戏库为空"))
        self.last.setText(("Steam  " + g["appId"] + "     " if g.get("appId") else "") +
                          ("上次同步  " + g["lastSync"] if g.get("lastSync") else "尚未在此平板同步"))
        self.path.setText(g.get("path", ""))
        self.steam.setVisible(bool(g.get("appId")))
        self.reset_preview()

    def reset_preview(self):
        self.token = self.choice = ""
        self.preview = []
        self.table.setRowCount(0)
        g = self.current or {}
        self.explain.setText(g.get("reason") or
            ("请选择存档子目录。首次接收电脑存档可选空文件夹。" if g else "请先在 Windows 版添加游戏并同步。"))
        self.note.setText("先预览文件变化，确认后才开始同步。" if g and not g["reason"] else "")
        self.keep_pad.hide()
        self.keep_cloud.hide()
        self.apply_btn.hide()
        self.review.show()
        for w in (self.browse, self.path, self.steam):
            w.setEnabled(bool(g) and not g["reason"])
        self.review.setEnabled(bool(g) and not g["reason"] and bool(self.path.text().strip()))

    def choose_folder(self, start):
        start = start if start and Path(start).is_dir() else str(Path.home())
        dialog = QFileDialog(self, "选择实际存档文件夹", start)
        dialog.setOption(QFileDialog.DontUseNativeDialog)
        dialog.setFileMode(QFileDialog.Directory)
        dialog.setFilter(QDir.AllDirs | QDir.Files | QDir.Hidden | QDir.NoDotAndDotDot)
        dialog.setViewMode(QFileDialog.List)
        dialog.setLabelText(QFileDialog.Accept, "选择此目录")
        dialog.setLabelText(QFileDialog.Reject, "取消")
        dialog.resize(min(self.width()-30, 930), min(self.height()-40, 600))
        if dialog.exec() and dialog.selectedFiles():
            self.path.setText(dialog.selectedFiles()[0])

    def hints(self):
        self.call({"action":"hints", "id":self.current["appId"]}, self.show_hints, "正在查找 Steam 和 Proton 目录…")

    def show_hints(self, result):
        hints = result.get("hints", [])
        if not hints:
            self.notify("未找到 Steam 存档目录。请先运行一次游戏并退出，或点「浏览」手动选择。")
            return
        self.notify("只选择游戏的存档子目录，避免选中整个 Proton 环境。")
        popup = QDialog(self)
        popup.setWindowTitle("选择浏览起点")
        box = QVBoxLayout(popup)
        box.addWidget(label("从这里继续查找存档文件夹", "heading"))
        for path in hints:
            box.addWidget(label(path, "caption", True))
            title = "浏览 Proton 用户目录" if "/compatdata/" in path else "浏览 Steam 用户存档"
            box.addWidget(button(title, lambda checked=False, p=path: (popup.accept(), self.choose_folder(p))))
        box.addWidget(button("取消", popup.reject))
        popup.resize(620, popup.sizeHint().height())
        popup.exec()

    def scan(self, choice):
        self.reset_preview()
        self.choice = choice
        self.call(self.request("preview"), self.show_preview, "正在比较平板和云端存档…")

    def request(self, action):
        return {"action":action, "account":self.account, "id":self.current["id"],
                "path":self.path.text(), "choice":self.choice, "token":self.token}

    def show_preview(self, result):
        self.token = result["token"]
        self.preview = changes = result.get("changes", [])
        counts = Counter(d["action"] for d in changes)
        self.table.setRowCount(len(changes))
        for row,d in enumerate(changes):
            for col,value in enumerate((ACTIONS[d["action"]], d["path"],
                                        describe(d.get("local")), describe(d.get("remote")))):
                cell = QTableWidgetItem(value)
                if col in (2, 3):
                    cell.setTextAlignment(Qt.AlignCenter)
                if col == 0:
                    colour = {"upload":"#2c6e64", "download":"#4055b7"}.get(d["action"], "#ae443d")
                    cell.setForeground(QColor(colour))
                self.table.setItem(row, col, cell)
        summary = "   ·   ".join(f"{ACTIONS[k]} {n}" for k,n in counts.items())
        self.explain.setText(summary or "平板与云端内容一致。确认后保存本机目录和同步记录。")
        conflict = bool(counts["conflict"])
        self.keep_pad.setVisible(conflict)
        self.keep_cloud.setVisible(conflict)
        self.apply_btn.setVisible(not conflict)
        self.review.setVisible(not conflict)
        self.apply_btn.setText("确认同步" if changes else "保存同步记录")
        if conflict:
            self.note.setText("请选择所有冲突文件保留哪边，再核对更新后的预览。")
        elif self.choice:
            self.note.setText("冲突文件将保留" + ("平板" if self.choice == "local" else "云端") + "版本。")
        elif changes:
            self.note.setText("点任一行查看详情。覆盖或删除平板存档前会自动备份。")
        else:
            self.note.setText("")
        self.notify("已完成比较，尚未传输存档。")

    def show_change(self, row, _col):
        d = self.preview[row]
        text = d["path"] + "\n\n平板    " + describe(d.get("local"), True) + "\n云端    " + describe(d.get("remote"), True)
        self.ask(text, title=ACTIONS[d["action"]], info=True)

    def ask(self, text, title="请确认", info=False):
        dialog = QMessageBox(self)
        dialog.setWindowTitle(title)
        dialog.setTextFormat(Qt.PlainText)
        dialog.setText(text)
        ok = dialog.addButton("知道了" if info else "继续", QMessageBox.AcceptRole)
        if not info:
            dialog.setDefaultButton(dialog.addButton("取消", QMessageBox.RejectRole))
        dialog.exec()
        return dialog.clickedButton() == ok

    def confirm(self):
        if not self.token:
            return
        risky = [d for d in self.preview if d["action"].startswith("delete") or
                 (d.get("local") and d.get("remote"))]
        if risky and not self.ask(f"将覆盖或删除 {len(risky)} 个文件。请确认游戏已退出，且预览中的方向正确。\n\n{self.explain.text()}"):
            return
        self.call(self.request("apply"), self.complete, "正在校验并同步，请勿关闭程序…")

    def complete(self, result):
        self.current.update(path=result["path"], lastSync=result["lastSync"])
        self.select_game(self.items.currentItem())
        self.note.setText(result["message"])
        self.notify("已保存同步前的平板存档，可在「本地备份」查看。" if result.get("backup")
                    else "同步记录已保存。换设备后，请在开始游戏前同步。")

    def open_backups(self):
        paths = list(DATA.glob("webdav-*/backups"))
        if not paths:
            self.notify("暂无备份。覆盖或删除平板存档前会自动创建 ZIP 备份。")
            return
        target = paths[0] if len(paths)==1 else DATA
        if self.current and (target / self.current["id"]).is_dir():
            target /= self.current["id"]
        QDesktopServices.openUrl(QUrl.fromLocalFile(str(target)))

    def closeEvent(self, event):
        if self.process is not None:
            self.notify("当前操作尚未结束，请稍候再关闭。", True)
            event.ignore()
        else:
            event.accept()


if __name__ == "__main__":
    os.umask(0o077)
    DATA.mkdir(parents=True, exist_ok=True)
    app = QApplication(sys.argv)
    try:
        configure_font(app)
    except RuntimeError as exc:
        QMessageBox.warning(None, "GameSync Pad", str(exc))
        sys.exit(1)
    app.setApplicationName("GameSync Pad")
    app.setDesktopFileName("gamesync-pad")
    lock = QLockFile(str(DATA / "running.lock"))
    lock.setStaleLockTime(0)
    if not lock.tryLock(0):
        QMessageBox.information(None, "GameSync Pad", "无法锁定本机记录，请检查是否已有窗口打开。")
        sys.exit(1)
    window = PadWindow()
    window.showMaximized()
    sys.exit(app.exec())
