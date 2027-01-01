"""Desktop-only setup and update operations, run under the shared session lock."""
import ctypes
import hashlib
import io
import os
from pathlib import Path
import re
import shutil
import subprocess
import tarfile
import tempfile

SERVICE = "gamesync-game-mode.service"
ENABLED = "steam-auto-launch.enabled"
DISABLED = "steam-integration.disabled"
REQUIRED = {"GameSync.sh", "gamesync.py", "maintenance.py", "game_mode.py", "mode_prompt.py",
            "gamesync-core", "bridge.js", "web/index.html", "icon.png", SERVICE,
            "install.sh", "THIRD_PARTY_NOTICES.md", "README.md"}


def preference(data):
    if (data / DISABLED).is_file():
        return False
    if (data / ENABLED).is_file():
        return True
    return None


def configure(data, here, armada, enable, run=subprocess.run):
    data.mkdir(parents=True, exist_ok=True)
    previous = preference(data)
    if not enable and previous:
        # Do not strand a Steam wrapper without a running preflight service.
        run([str(here / "gamesync-core"), "--clear-steam-options"], check=True, timeout=12)
    if armada:
        run(["/usr/bin/systemctl", "--user", "enable" if enable else "disable", SERVICE],
            check=True, timeout=12)
    (data / (ENABLED if enable else DISABLED)).touch(mode=0o600)
    (data / (DISABLED if enable else ENABLED)).unlink(missing_ok=True)
    (data / "steam-integration.prompted").touch(mode=0o600)


def unpack(receipt, data, stage):
    version = receipt["version"]
    if not re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", version):
        raise ValueError("版本号无效")
    archive = data / "updates" / version / f"GameSync-{version}-linux-arm64.tar.gz"
    if str(archive) != receipt["archivePath"] or not 0 < receipt["size"] <= 128 * 1024**2:
        raise ValueError("安装包信息无效")
    with archive.open("rb") as f:
        raw = f.read(receipt["size"] + 1)
    if len(raw) != receipt["size"] or hashlib.sha256(raw).hexdigest() != receipt["sha256"]:
        raise ValueError("安装包校验失败")
    # Never extract links, special files, absolute names or parent components.
    seen = set()
    total = 0
    with tarfile.open(fileobj=io.BytesIO(raw), mode="r:gz") as package:
        for entry in package:
            name = entry.name.removeprefix("GameSync-Desktop/")
            total += entry.size
            if (name == entry.name or not entry.isfile() or name in seen or entry.size <= 0
                    or total > 256 * 1024**2 or len(seen) >= 1024
                    or not re.fullmatch(r"(?:web/(?:assets/)?)?[a-zA-Z0-9_][a-zA-Z0-9._-]*", name)):
                raise ValueError("安装包结构无效")
            seen.add(name)
            out = stage / name
            out.parent.mkdir(parents=True, exist_ok=True)
            with package.extractfile(entry) as source, out.open("xb") as target:
                shutil.copyfileobj(source, target)
            out.chmod(0o700 if name in {"gamesync-core", "GameSync.sh", "install.sh"} else 0o600)
    if not REQUIRED.issubset(seen):
        raise ValueError("安装包不完整")
    index = (stage / "web/index.html").read_text(encoding="utf-8")
    assets = re.findall(r'(?:src|href)="\./(assets/[^"]+)"', index)
    if not assets or any("web/" + item not in seen for item in assets):
        raise ValueError("界面资源不完整")


def exchange(left, right):
    # Both directories are siblings on the same Linux filesystem. There is
    # never a moment when Steam's configured executable path is missing.
    swap = ctypes.CDLL(None, use_errno=True).renameat2
    if swap(-100, os.fsencode(left), -100, os.fsencode(right), 2) != 0:
        raise OSError(ctypes.get_errno(), "无法原子替换安装目录")


def install(receipt, data, here, run=subprocess.run):
    if here != Path.home() / ".local/opt/gamesync-desktop":
        raise ValueError("请先使用 install.sh 安装到当前用户目录")
    with tempfile.TemporaryDirectory(prefix=".gamesync-", dir=here.parent) as tmp:
        backup = here.with_name("gamesync-desktop.previous")
        if backup.is_symlink() or (backup.exists() and not (backup / ".gamesync-backup").is_file()):
            raise ValueError("旧版备份目录已被占用，请先移走该目录")
        stage = Path(tmp) / "desktop"
        stage.mkdir()
        unpack(receipt, data, stage)
        check = run([str(stage / "gamesync-core"), "--version"], check=True, timeout=10,
                    text=True, capture_output=True)
        if check.stdout.strip() != receipt["version"]:
            raise ValueError("安装包版本不匹配")
        run(["/usr/bin/python3", "-IB", str(stage / "gamesync.py"), "--check-installation"],
            check=True, timeout=20)
        exchange(here, stage)
        try:
            run([str(here / "install.sh"), "--register-only"], check=True, timeout=30)
            if backup.exists():
                backup.rename(Path(tmp) / "older")
            (stage / ".gamesync-backup").touch()
            stage.rename(backup)
        except Exception:
            exchange(here, stage)
            if (Path(tmp) / "older").exists():
                (Path(tmp) / "older").rename(backup)
            run([str(here / "install.sh"), "--register-only"], timeout=30)
            raise
