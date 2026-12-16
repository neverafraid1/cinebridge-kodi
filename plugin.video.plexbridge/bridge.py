"""Local connection to the backend owned by Kodi's service."""
import json
import hashlib
import tempfile
import os
import socket
import time

import xbmcaddon
import xbmcvfs


def socket_path(profile):
    path = os.path.join(profile, "service.sock")
    if len(os.fsencode(path)) <= 100:
        return path
    digest = hashlib.sha256(os.fsencode(profile)).hexdigest()
    return os.path.join(tempfile.gettempdir(), f"plexbridge-{os.getuid()}", digest + ".sock")


def connect(action, *args):
    profile = xbmcvfs.translatePath(xbmcaddon.Addon().getAddonInfo("profile"))
    path = socket_path(profile)
    deadline = time.monotonic() + 10
    while True:
        client = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        try:
            client.connect(path)
            client.sendall((json.dumps({"action": action, "args": args}) + "\n").encode())
            return client
        except OSError:
            client.close()
            if time.monotonic() >= deadline:
                raise
            time.sleep(0.1)


def call(action, *args, timeout=30):
    with connect(action, *args) as client:
        client.settimeout(timeout)
        with client.makefile("rb") as stream:
            return json.loads(stream.readline(8 * 1024 * 1024))
