"""Isolated release tests. Never access the user's Steam profile or systemd."""
import hashlib
import io
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest
from unittest.mock import Mock, patch

import maintenance as m


class MaintenanceTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.home = Path(temp.name)
        self.data = self.home / "data"
        self.here = self.home / ".local/opt/gamesync-desktop"
        self.here.mkdir(parents=True)
        self.version = os.environ.get("GAMESYNC_VERSION", "0.1.22")
        self.archive = self.data / "updates" / self.version / f"GameSync-{self.version}-linux-arm64.tar.gz"
        self.archive.parent.mkdir(parents=True)

    def receipt(self):
        raw = self.archive.read_bytes()
        return dict(version=self.version, archivePath=str(self.archive), size=len(raw),
                    sha256=hashlib.sha256(raw).hexdigest())

    def test_choices(self):
        run = Mock()
        self.assertIsNone(m.preference(self.data))
        m.configure(self.data, self.here, False, False, run)
        self.assertFalse(m.preference(self.data))
        run.assert_not_called()
        self.assertTrue((self.data / "steam-integration.prompted").is_file())
        m.configure(self.data, self.here, True, True, run)
        self.assertTrue(m.preference(self.data))
        self.assertIn("enable", run.call_args.args[0])
        run.side_effect = subprocess.CalledProcessError(1, "steam")
        with self.assertRaises(subprocess.CalledProcessError):
            m.configure(self.data, self.here, True, False, run)
        self.assertTrue(m.preference(self.data))
        run.side_effect = None
        m.configure(self.data, self.here, True, False, run)
        self.assertIn("--clear-steam-options", run.call_args_list[-2].args[0])
        self.assertIn("disable", run.call_args.args[0])
        self.assertFalse(m.preference(self.data))

    def test_reject_bad_archive(self):
        for filename, kind in [("../escape", tarfile.REGTYPE), ("web/assets/link", tarfile.SYMTYPE)]:
            with tarfile.open(self.archive, "w:gz") as t:
                entry = tarfile.TarInfo("GameSync-Desktop/" + filename)
                entry.type = kind
                entry.size = 1
                t.addfile(entry, io.BytesIO(b"x"))
            with self.assertRaisesRegex(ValueError, "结构"):
                m.unpack(self.receipt(), self.data, self.here)
            self.assertFalse((self.here.parent / "escape").exists())
        with self.assertRaisesRegex(ValueError, "校验"):
            m.unpack(dict(self.receipt(), sha256="0"*64), self.data, self.here)

    def test_release_package(self):
        package = Path(__file__).resolve().parents[1] / "build/bin/linux/GameSync-Desktop-linux-arm64.tar.gz"
        shutil.copyfile(package, self.archive)
        stage = self.home / "stage"
        m.unpack(self.receipt(), self.data, stage)
        for f in stage.glob("*.py"):
            compile(f.read_bytes(), str(f), "exec")
        self.assertEqual((stage / "gamesync-core").read_bytes()[18:20], b"\xb7\x00")
        for f in ["GameSync.sh", "install.sh"]:
            self.assertNotIn(b"\r", (stage / f).read_bytes())

    @unittest.skipUnless(sys.platform == "linux", "renameat2 is Linux-only")
    def test_swap_and_rollback(self):
        package = Path(__file__).resolve().parents[1] / "build/bin/linux/GameSync-Desktop-linux-arm64.tar.gz"
        shutil.copyfile(package, self.archive)
        (self.here / "old").touch()
        (self.data / "state.json").write_text("unchanged")
        version = subprocess.CompletedProcess([], 0, stdout=self.version)
        run = Mock(side_effect=[version, None, subprocess.CalledProcessError(1, "install"), None])
        with patch.object(Path, "home", return_value=self.home):
            with self.assertRaises(subprocess.CalledProcessError):
                m.install(self.receipt(), self.data, self.here, run)
            self.assertTrue((self.here / "old").is_file())
            m.install(self.receipt(), self.data, self.here, Mock(return_value=version))
        self.assertTrue((self.here.parent / "gamesync-desktop.previous/old").is_file())
        self.assertTrue((self.here / "gamesync-core").is_file())
        self.assertEqual((self.data / "state.json").read_text(), "unchanged")


if __name__ == "__main__":
    unittest.main(verbosity=2)
