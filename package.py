"""Build a Linux ARM64 Kodi add-on and include linked dependency notices."""
import ast
import os
from pathlib import Path
import shutil
import struct
import subprocess
import xml.etree.ElementTree as ET
import zipfile

root = Path(__file__).resolve().parent
addon = root / "plugin.video.cinebridge"
assert ET.parse(addon / "addon.xml").getroot().get("id") == addon.name
sources = [addon / name for name in (
    "addon.xml",
    "playback.py",
    "service.py",
    "cinema.py",
    "cinema_modal.py",
    "cinema_wall.py",
    "cinema_detail.py",
    "cinema_search.py",
    "presentation.py",
    "bridge.py",
    "i18n.py",
    "prefs.py",
    "overlay.py",
)]
for path in sources[1:]:
    ast.parse(path.read_text(encoding="utf-8"))
ET.parse(addon / "resources/settings.xml")
sources.extend([addon / "icon.png", addon / "resources/settings.xml"])
skin = addon / "resources/skins/Default"
layout = skin / "1080i/CineBridge.xml"
overlay_layout = skin / "1080i/CineBridgeOverlay.xml"
ET.parse(layout)
ET.parse(overlay_layout)
sources.extend([layout, overlay_layout, *sorted((skin / "media").glob("*.png"))])
for locale in ("en_gb", "zh_cn"):
    sources.append(addon / "resources/language" / ("resource.language." + locale) / "strings.po")
out = root / "dist"
out.mkdir(exist_ok=True)
zig = shutil.which("zig") or str(Path.home() / ".local/share/plexbridge-dev/bin/zig")
if not Path(zig).is_file():
    raise RuntimeError("zig compiler not found; install zig to cross-compile static ARM64 SQLite")
go_bin = shutil.which("go") or str(Path.home() / ".local/share/plexbridge-dev/go/bin/go")
env = dict(
    os.environ,
    CGO_ENABLED="1",
    GOOS="linux",
    GOARCH="arm64",
    CC=f"{zig} cc -target aarch64-linux-musl",
    CGO_CFLAGS="-O3 -DSQLITE_ENABLE_FTS5",
    CGO_LDFLAGS="-static",
)
env.pop("GODEBUG", None)
binary = out / "cinebridge"
binary_tmp = out / ".cinebridge-build"
archive = out / "cinebridge-linux-arm64.zip"
archive_tmp = out / ".cinebridge-build.zip"
try:
    subprocess.run([go_bin, "build", "-tags", "sqlite_fts5", "-trimpath",
                    "-ldflags=-s -w -linkmode external -extldflags -static",
                    "-o", str(binary_tmp), "./cmd/cinebridge"], cwd=root, check=True, env=env)
    elf = binary_tmp.read_bytes()
    if len(elf) < 64 or elf[:4] != b"\x7fELF" or elf[4] != 2 or elf[5] != 1:
        raise RuntimeError("Built binary is not a 64-bit little-endian ELF executable")
    e_machine = struct.unpack_from("<H", elf, 18)[0]
    e_phoff = struct.unpack_from("<Q", elf, 32)[0]
    e_phentsize, e_phnum = struct.unpack_from("<HH", elf, 54)
    if e_machine != 183 or e_phoff == 0 or e_phentsize < 56 or e_phnum == 0:
        raise RuntimeError(f"Unexpected ELF64 AArch64 header (machine={e_machine}, phnum={e_phnum})")
    for idx in range(e_phnum):
        p_type = struct.unpack_from("<I", elf, e_phoff + idx * e_phentsize)[0]
        if p_type in (2, 3):  # PT_DYNAMIC=2, PT_INTERP=3
            raise RuntimeError(f"ARM64 binary is not purely static (found program header type {p_type})")
    listing = subprocess.check_output([
        go_bin, "list", "-tags", "sqlite_fts5", "-deps", "-f",
        "{{if .Module}}{{if not .Module.Main}}{{.Module.Path}}|{{.Module.Version}}|{{.Module.Dir}}{{end}}{{end}}",
        "./cmd/cinebridge"], cwd=root, env=env, text=True)
    modules = {tuple(line.split("|")) for line in listing.splitlines() if line}
    notices = []
    for name, version, directory in sorted(modules):
        files = [f for f in Path(directory).iterdir() if f.is_file() and
                 f.name.upper().startswith(("LICENSE", "NOTICE", "COPYING"))]
        if not files:
            raise RuntimeError(f"No license notice found for {name}@{version}")
        for file in sorted(files):
            notices.append((file, f"licenses/{name.replace('/', '_')}@{version}/{file.name}"))
    goroot = Path(subprocess.check_output([go_bin, "env", "GOROOT"], cwd=root, env=env, text=True).strip())
    notices.append((goroot / "LICENSE", "licenses/go/LICENSE"))
    with zipfile.ZipFile(archive_tmp, "w", zipfile.ZIP_DEFLATED) as z:
        for path in sources:
            z.write(path, path.relative_to(root).as_posix())
        z.write(binary_tmp, addon.name + "/cinebridge")
        for path, dest in notices:
            z.write(path, addon.name + "/" + dest)
    with zipfile.ZipFile(archive_tmp) as z:
        if z.testzip() is not None:
            raise RuntimeError("ZIP integrity check failed")
    os.replace(binary_tmp, binary)
    os.replace(archive_tmp, archive)
finally:
    binary_tmp.unlink(missing_ok=True)
    archive_tmp.unlink(missing_ok=True)
