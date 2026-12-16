import hashlib
from pathlib import Path
import shutil
import struct
import subprocess
import tempfile
import unittest
import xml.etree.ElementTree as ET
import zipfile


class RepositoryBuild(unittest.TestCase):
    def test_repository_structure_and_package_architecture(self):
        source = Path(__file__).resolve().parents[1]
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            shutil.copy(source / "repository_build.py", root)
            for folder in ("plugin.video.plexbridge", "repository.plexbridge", "dist"):
                (root / folder).mkdir()
            for folder in ("plugin.video.plexbridge", "repository.plexbridge"):
                shutil.copy(source / folder / "addon.xml", root / folder)
            addon = ET.parse(root / "plugin.video.plexbridge" / "addon.xml").getroot()
            repo = ET.parse(root / "repository.plexbridge" / "addon.xml").getroot()
            binary = bytearray(64)
            binary[:4] = b"\x7fELF"
            struct.pack_into("<H", binary, 18, 183)
            package = root / "dist" / "plexbridge-linux-arm64.zip"
            with zipfile.ZipFile(package, "w") as z:
                z.write(root / "plugin.video.plexbridge" / "addon.xml", "plugin.video.plexbridge/addon.xml")
                z.writestr("plugin.video.plexbridge/icon.png", b"icon")
                z.writestr("plugin.video.plexbridge/plexbridge", binary)
            subprocess.run(["python3", str(root / "repository_build.py")], check=True, capture_output=True)
            out = root / "dist" / "repository-site"
            index = (out / "addons.xml").read_bytes()
            self.assertEqual((out / "addons.xml.md5").read_text(), hashlib.md5(index).hexdigest())
            self.assertEqual(ET.fromstring(index).find("addon").get("version"), addon.get("version"))
            self.assertEqual((out / addon.get("id") / (addon.get("id") + "-" + addon.get("version") + ".zip")).read_bytes(), package.read_bytes())
            repo_zip = repo.get("id") + "-" + repo.get("version") + ".zip"
            self.assertIn(f'href="{repo_zip}">{repo_zip}</a>', (out / "index.html").read_text())
            with zipfile.ZipFile(out / repo_zip) as z:
                manifest = ET.fromstring(z.read("repository.plexbridge/addon.xml"))
            self.assertIsNotNone(manifest.find("./extension[@point='xbmc.addon.repository']/dir/info"))
            struct.pack_into("<H", binary, 18, 62)
            with zipfile.ZipFile(package, "w") as z:
                z.write(root / "plugin.video.plexbridge" / "addon.xml", "plugin.video.plexbridge/addon.xml")
                z.writestr("plugin.video.plexbridge/icon.png", b"icon")
                z.writestr("plugin.video.plexbridge/plexbridge", binary)
            result = subprocess.run(["python3", str(root / "repository_build.py")], capture_output=True)
            self.assertNotEqual(result.returncode, 0)


if __name__ == "__main__":
    unittest.main()
