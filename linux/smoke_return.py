"""Exercise KDE re-entry with a simulated uploader in an isolated profile."""
import os
from pathlib import Path
import subprocess
import tempfile
import time

from PySide6.QtCore import QCoreApplication, QLockFile

app = QCoreApplication(["GameSync-return-test"])
with tempfile.TemporaryDirectory(prefix="gs-return-") as tmp:
    env = dict(os.environ, XDG_DATA_HOME=tmp, XDG_RUNTIME_DIR=tmp,
               QT_QPA_PLATFORM="offscreen", XDG_CONFIG_HOME=tmp, XDG_CACHE_HOME=tmp)
    cmd = ["./GameSync.sh", "--return-from-mode"]
    subprocess.run(cmd, env=env, timeout=3, check=True)
    note = Path(tmp) / "gamesync-desktop/game-mode-result.txt"
    note.parent.mkdir()
    note.write_text("waiting", encoding="utf-8")
    pad = Path(tmp) / "gamesync-pad"
    pad.mkdir()
    lock = QLockFile(str(pad / "running.lock"))
    assert lock.tryLock(0)
    proc = subprocess.Popen(cmd, env=env)
    try:
        time.sleep(2)
        assert proc.poll() is None and note.exists()
        assert not (note.parent / "state.json").exists()
        note.write_text("存档同步成功，上传 1 项。", encoding="utf-8")
        lock.unlock()
        for attempt in range(100):
            if not note.exists():
                break
            time.sleep(0.1)
        assert proc.poll() is None and not note.exists()
        print("ordinary login skipped, waited for uploader, report displayed")
    finally:
        proc.terminate()
        proc.wait(timeout=5)
