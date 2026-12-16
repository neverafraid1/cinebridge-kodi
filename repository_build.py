"""Create a static Kodi repository from an already-built local ARM64 package."""
import hashlib
from pathlib import Path
import shutil
import struct
import xml.etree.ElementTree as ET
import zipfile

root = Path(__file__).resolve().parent
output = root / "dist" / "repository-site"
package = root / "dist" / "cinebridge-linux-arm64.zip"
repo_file = root / "repository.cinebridge" / "addon.xml"
repo = ET.parse(repo_file).getroot()
if repo.get("id") != "repository.cinebridge":
    raise RuntimeError("Unexpected repository ID")
repo_version = repo.get("version")
with zipfile.ZipFile(package) as z:
    if z.testzip() is not None:
        raise RuntimeError("Invalid add-on package")
    manifest = z.read("plugin.video.cinebridge/addon.xml")
    addon = ET.fromstring(manifest)
    binary = z.read("plugin.video.cinebridge/cinebridge")
    if addon.get("id") != "plugin.video.cinebridge" or manifest != (root / "plugin.video.cinebridge" / "addon.xml").read_bytes():
        raise RuntimeError("Package does not match add-on manifest")
    if binary[:4] != b"\x7fELF" or struct.unpack_from("<H", binary, 18)[0] != 183:
        raise RuntimeError("Package does not contain a Linux ARM64 executable")
version = addon.get("version")
if not version or not repo_version or any(c not in "0123456789." for c in version + repo_version):
    raise RuntimeError("Invalid add-on version")

shutil.rmtree(output, ignore_errors=True)
output.mkdir(parents=True, exist_ok=True)
addon_dir = output / addon.get("id")
addon_dir.mkdir(exist_ok=True)
with zipfile.ZipFile(package) as z:
    for node in addon.findall("./extension/assets/*"):
        if node.text != "icon.png":
            raise RuntimeError("Unexpected asset path")
        (addon_dir / node.text).write_bytes(z.read(addon.get("id") + "/" + node.text))
shutil.copyfile(package, addon_dir / f"{addon.get('id')}-{version}.zip")
repo_zip = f"{repo.get('id')}-{repo_version}.zip"
with zipfile.ZipFile(output / repo_zip, "w", zipfile.ZIP_DEFLATED) as z:
    z.write(repo_file, "repository.cinebridge/addon.xml")
index = ET.Element("addons")
index.append(addon)
addons = ET.tostring(index, encoding="utf-8", xml_declaration=True)
(output / "addons.xml").write_bytes(addons)
(output / "addons.xml.md5").write_text(hashlib.md5(addons).hexdigest(), encoding="ascii")
(output / "index.html").write_text(
    '<!doctype html><html><head><meta charset="utf-8"><title>CineBridge</title></head>'
    f'<body><h1>CineBridge Kodi repository</h1><p><a href="{repo_zip}">{repo_zip}</a></p>'
    '<p>Preview: Kodi 20+, Linux ARM64.</p></body></html>\n', encoding="utf-8")
(output / ".nojekyll").touch()
print("Repository built:", output)
