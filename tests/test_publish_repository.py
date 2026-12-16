from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest
import xml.etree.ElementTree as ET


class PublishRepository(unittest.TestCase):
    def test_release_branch_updates_without_overwriting_existing_versions(self):
        source = Path(__file__).resolve().parents[1]
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            remote, checkout = root / "remote.git", root / "work"
            subprocess.run(["git", "init", "--bare", "-q", str(remote)], check=True)
            subprocess.run(["git", "init", "-q", "-b", "main", str(checkout)], check=True)
            def git(*args, cwd=checkout):
                return subprocess.run(["git", *args], cwd=cwd, check=True, capture_output=True, text=True).stdout.strip()
            git("config", "user.name", "Test")
            git("config", "user.email", "test@example.invalid")
            git("remote", "add", "origin", str(remote))
            for name in ("publish_repository.py", "repository_build.py"):
                shutil.copy(source / name, checkout)
            for name in ("plugin.video.cinebridge", "repository.cinebridge"):
                (checkout / name).mkdir()
                shutil.copy(source / name / "addon.xml", checkout / name)
            (checkout / "package.py").write_text('''from pathlib import Path
import struct, zipfile
Path("dist").mkdir(exist_ok=True)
b = bytearray(64)
b[:4] = b"\\x7fELF"
struct.pack_into("<H", b, 18, 183)
with zipfile.ZipFile("dist/cinebridge-linux-arm64.zip", "w") as z:
    z.write("plugin.video.cinebridge/addon.xml")
    z.writestr("plugin.video.cinebridge/icon.png", b"icon")
    z.writestr("plugin.video.cinebridge/cinebridge", b)
''')
            (checkout / ".gitignore").write_text("dist/\n")
            git("add", ".")
            git("commit", "-qm", "initial")
            git("push", "-q", "-u", "origin", "main")
            def publish():
                return subprocess.run(["python3", "publish_repository.py"], cwd=checkout, capture_output=True, text=True)
            self.assertEqual(publish().returncode, 0)
            self.assertIn("already published", publish().stderr)
            manifest = checkout / "plugin.video.cinebridge" / "addon.xml"
            version = ET.parse(manifest).getroot().get("version")
            next_version = version + ".1"
            manifest.write_text(manifest.read_text().replace('version="' + version + '"', 'version="' + next_version + '"', 1))
            git("add", str(manifest))
            git("commit", "-qm", "next release")
            self.assertNotEqual(publish().returncode, 0)  # committed but not pushed
            git("push", "-q", "origin", "main")
            self.assertEqual(publish().returncode, 0)
            manifest.write_text(manifest.read_text().replace('version="' + next_version + '"', 'version="0.0.0"', 1))
            git("commit", "-qam", "attempt downgrade")
            git("push", "-q", "origin", "main")
            self.assertIn("must be newer", publish().stderr)
            files = git("--git-dir", str(remote), "ls-tree", "-r", "--name-only", "gh-pages")
            self.assertIn("plugin.video.cinebridge/plugin.video.cinebridge-" + version + ".zip", files)
            self.assertIn("plugin.video.cinebridge/plugin.video.cinebridge-" + next_version + ".zip", files)


if __name__ == "__main__":
    unittest.main()
