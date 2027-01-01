"""Cross-build the Linux ARM64 desktop client. Do not overwrite Wails' dist."""
from datetime import datetime, timezone
import hashlib
import io
import os
from pathlib import Path
import subprocess
import tarfile
import tempfile

ROOT = Path(__file__).resolve().parents[1]
OUTPUT = ROOT / "build/bin/linux"
FRONTEND = ROOT / "frontend"
NAME = "GameSync-Desktop-linux-arm64"


def build():
    OUTPUT.mkdir(parents=True, exist_ok=True)
    archive = OUTPUT / (NAME + ".tar.gz")
    env = dict(os.environ, GOOS="linux", GOARCH="arm64", CGO_ENABLED="0")
    date = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    version = os.environ.get("GAMESYNC_VERSION", "0.1.22")
    repo = os.environ.get("GITHUB_REPOSITORY", "MengStar-L/GameSync")
    commit = os.environ.get("GITHUB_SHA", "dev")
    flags = (f"-s -w -X gamesync/internal/core.Version={version} -X gamesync/internal/core.BuildDate={date}"
             f" -X gamesync/internal/core.Commit={commit} -X gamesync/internal/core.UpdateChannel=stable"
             f" -X gamesync/internal/core.UpdateRepo={repo}"
             f" -X gamesync/internal/core.UpdateManifestURL=https://github.com/{repo}/releases/latest/download/latest.json")
    with tempfile.TemporaryDirectory(dir=OUTPUT) as temp:
        binary = Path(temp) / "gamesync-core"
        web = Path(temp) / "web"
        subprocess.run(["node", "node_modules/vite/bin/vite.js", "build", "--config",
                        "vite.linux.config.js", "--outDir", str(web)], cwd=FRONTEND, check=True)
        subprocess.run(["go", "build", "-trimpath", "-buildvcs=false", "-ldflags", flags,
                        "-o", str(binary), "."], env=env, cwd=ROOT, check=True)
        package = Path(temp) / archive.name
        files = {name: ROOT / "linux" / name for name in
                 ("gamesync.py", "game_mode.py", "mode_prompt.py", "gamesync-game-mode.service",
                  "maintenance.py", "bridge.js", "GameSync.sh", "install.sh", "README.md")}
        files["icon.png"] = ROOT / "resource/im1.png"
        files["THIRD_PARTY_NOTICES.md"] = ROOT / "THIRD_PARTY_NOTICES.md"
        files[binary.name] = binary
        files.update({path.relative_to(temp).as_posix(): path for path in web.rglob("*") if path.is_file()})
        with tarfile.open(package, "w:gz", compresslevel=6) as tar:
            for name, path in files.items():
                content = path.read_bytes()
                if name.endswith((".sh", ".md", ".py", ".js", ".service")):
                    content = content.replace(b"\r\n", b"\n")
                entry = tarfile.TarInfo(f"GameSync-Desktop/{name}")
                entry.mode = 0o755 if name.endswith(".sh") or name == binary.name else 0o644
                entry.size = len(content)
                tar.addfile(entry, io.BytesIO(content))
        package.replace(archive)
    digest = hashlib.sha256(archive.read_bytes()).hexdigest()
    (OUTPUT / (archive.name + ".sha256")).write_text(f"{digest}  {archive.name}\n", encoding="ascii")
    print(archive, digest)


if __name__ == "__main__":
    build()
