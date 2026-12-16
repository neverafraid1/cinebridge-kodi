"""Publish a committed release to the independent GitHub Pages branch."""
from pathlib import Path
import shutil
import re
import subprocess
import tempfile
import xml.etree.ElementTree as ET

root = Path(__file__).resolve().parent


def git(*args, cwd=root):
    return subprocess.check_output(["git", *args], cwd=cwd, text=True).strip()


def version_key(value):
    if not re.fullmatch(r"[0-9]+(?:\.[0-9]+)*", value):
        raise SystemExit("Invalid release version")
    parts = list(map(int, value.split(".")))
    while parts and parts[-1] == 0:
        parts.pop()
    return tuple(parts)


changes = git("status", "--porcelain", "--untracked-files=all").splitlines()
if any(line not in ("?? PLAN.md", "?? docs/AGY_HANDOFF.md") for line in changes):
    raise SystemExit("Commit or remove all release source changes before publishing.")
head = git("rev-parse", "HEAD")
remote_main = git("ls-remote", "--heads", "origin", "refs/heads/main").split()
if not remote_main or remote_main[0] != head:
    raise SystemExit("Push the release commit to origin/main before publishing.")
remote = git("remote", "get-url", "origin")
name, email = git("config", "user.name"), git("config", "user.email")
subprocess.run(["python3", "package.py"], cwd=root, check=True)
subprocess.run(["python3", "repository_build.py"], cwd=root, check=True)
site = root / "dist" / "repository-site"
addon = ET.parse(root / "plugin.video.cinebridge" / "addon.xml").getroot()
repo = ET.parse(root / "repository.cinebridge" / "addon.xml").getroot()
addon_zip = Path(addon.get("id")) / (addon.get("id") + "-" + addon.get("version") + ".zip")
assets = [Path(addon.get("id")) / node.text for node in addon.findall("./extension/assets/*")]
repo_zip = repo.get("id") + "-" + repo.get("version") + ".zip"
with tempfile.TemporaryDirectory(prefix="cinebridge-publish-") as tmp:
    checkout = Path(tmp) / "site"
    existing = git("ls-remote", "--heads", "origin", "refs/heads/gh-pages")
    if existing:
        subprocess.run(["git", "clone", "--quiet", "--no-tags", "--single-branch", "--branch", "gh-pages", remote, str(checkout)], check=True)
    else:
        subprocess.run(["git", "init", "-q", "-b", "gh-pages", str(checkout)], check=True)
        git("remote", "add", "origin", remote, cwd=checkout)
    # The source checkout may have a repository-local credential helper. Preserve
    # it in this temporary checkout without storing any credentials ourselves.
    helper = subprocess.run(["git", "config", "--get-urlmatch", "credential.helper", remote],
                            cwd=root, text=True, capture_output=True)
    if helper.returncode == 0 and helper.stdout.strip():
        git("config", "credential.helper", helper.stdout.strip(), cwd=checkout)
    if (checkout / addon_zip).exists():
        raise SystemExit("This version is already published; increase the add-on version first.")
    if existing:
        tree = ET.parse(checkout / "addons.xml").getroot()
        if tree.tag != "addons":
            raise SystemExit("Existing addons.xml is malformed.")
        old = tree.find("./addon[@id='plugin.video.cinebridge']")
        if old is not None and version_key(addon.get("version")) <= version_key(old.get("version")):
            raise SystemExit("Release version must be newer than the published version.")
    for relative in (Path("index.html"), Path("addons.xml"), Path("addons.xml.md5"), Path(".nojekyll"), Path(repo_zip), addon_zip, *assets):
        target = checkout / relative
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(site / relative, target)
    git("add", "--", "index.html", "addons.xml", "addons.xml.md5", ".nojekyll", repo_zip, str(addon_zip), *map(str, assets), cwd=checkout)
    git("-c", "user.name=" + name, "-c", "user.email=" + email, "commit", "-m", "Publish CineBridge " + addon.get("version"), cwd=checkout)
    subprocess.run(["git", "push", "origin", "gh-pages"], cwd=checkout, check=True)
print("Published CineBridge", addon.get("version"))
