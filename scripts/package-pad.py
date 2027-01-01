"""Build the standalone Linux ARM64 package on Windows or Linux."""
import hashlib
import io
import os
from pathlib import Path
import subprocess
import tarfile
import tempfile

ROOT = Path(__file__).resolve().parents[1]
NAME = "GameSync-Pad-linux-arm64"
OUTPUT = ROOT / "build" / "bin" / "pad"
FILES = {
    "GameSync.sh": "pad/GameSync.sh",
    "install.sh": "pad/install.sh",
    "gamesync.py": "pad/gamesync.py",
    "icon.png": "resource/im1.png",
    "README.md": "pad/README.md",
    "THIRD_PARTY_NOTICES.md": "THIRD_PARTY_NOTICES.md",
}


def build():
    OUTPUT.mkdir(parents=True, exist_ok=True)
    archive = OUTPUT / (NAME + ".tar.gz")
    env = dict(os.environ, GOOS="linux", GOARCH="arm64", CGO_ENABLED="0")
    with tempfile.TemporaryDirectory(dir=OUTPUT) as temp:
        binary = Path(temp) / "gamesync-sync"
        subprocess.run(["go", "build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w",
                        "-o", str(binary), "./cmd/gamesync-pad"], env=env, cwd=ROOT, check=True)
        package = Path(temp) / archive.name
        with tarfile.open(package, "w:gz", compresslevel=6) as tar:
            for name, path in {**FILES, binary.name: binary}.items():
                content = (ROOT / path).read_bytes()
                if name.endswith((".sh", ".md", ".py")):
                    content = content.replace(b"\r\n", b"\n")
                entry = tarfile.TarInfo(f"GameSync-Pad/{name}")
                entry.mode = 0o755 if name.endswith(".sh") or name == binary.name else 0o644
                entry.size = len(content)
                tar.addfile(entry, io.BytesIO(content))
        package.replace(archive)
    digest = hashlib.sha256(archive.read_bytes()).hexdigest()
    (OUTPUT / (archive.name + ".sha256")).write_text(f"{digest}  {archive.name}\n", encoding="ascii")
    print(archive, digest)


if __name__ == "__main__":
    build()
