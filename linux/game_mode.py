#!/usr/bin/python3
"""Own the shared Pad/desktop lock without loading Qt WebEngine in Gamescope."""
import os
from pathlib import Path
import subprocess
import sys

from PySide6.QtCore import QCoreApplication, QLockFile

os.umask(0o077)
root = Path(os.environ.get("XDG_DATA_HOME", ""))
if not root.is_absolute():
    root = Path.home() / ".local/share"
ticket = root / "gamesync-desktop/game-mode-launch.json"
if (not (ticket.parent / "state.json").is_file()
        or not (ticket.parent / "steam-auto-launch.enabled").is_file()
        or (ticket.parent / "steam-integration.disabled").exists()):
    sys.exit(0)
(root / "gamesync-pad").mkdir(parents=True, exist_ok=True)
app = QCoreApplication(["GameSync"])
lock = QLockFile(str(root / "gamesync-pad/running.lock"))
lock.setStaleLockTime(0)
if not lock.tryLock(45000):
    print("上一会话仍在使用 GameSync，已取消游戏启动。", file=sys.stderr)
    ticket.unlink(missing_ok=True)
    sys.exit(1)
with subprocess.Popen([str(Path(__file__).resolve().parent / "gamesync-core"), "--game-mode"],
                      stdin=subprocess.DEVNULL) as child:
    code = child.wait()
lock.unlock()
sys.exit(code)
