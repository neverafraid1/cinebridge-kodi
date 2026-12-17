"""Local connection to the backend owned by Kodi's service."""
import json
import hashlib
import tempfile
import os
import socket
import time

import xbmcaddon
import xbmcvfs


class BackendError(Exception):
    """Explicit non-OK status returned by the local Go backend."""

    def __init__(self, status, message=""):
        self.status = status or ""
        super().__init__(message or self.status)


_cached_addon_cls = None
_cached_sock_path = None


def socket_path(profile):
    path = os.path.join(profile, "service.sock")
    if len(os.fsencode(path)) <= 100:
        return path
    digest = hashlib.sha256(os.fsencode(profile)).hexdigest()
    return os.path.join(tempfile.gettempdir(), f"cinebridge-{os.getuid()}", digest + ".sock")


def _active_socket_path():
    global _cached_addon_cls, _cached_sock_path
    addon_cls = xbmcaddon.Addon
    if addon_cls is _cached_addon_cls and _cached_sock_path:
        return _cached_sock_path
    profile = xbmcvfs.translatePath(addon_cls().getAddonInfo("profile"))
    path = socket_path(profile)
    _cached_addon_cls, _cached_sock_path = addon_cls, path
    return path


def connect(action, *args, cancel=None):
    path = _active_socket_path()
    payload = (json.dumps({"action": action, "args": args}) + "\n").encode()
    # Allow a short cold start. Never resend a possibly delivered request.
    for attempt in range(5):
        if cancel is not None and cancel.is_set():
            raise OSError("service stopping")
        client = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        client.settimeout(2)
        try:
            client.connect(path)
        except (FileNotFoundError, ConnectionRefusedError):
            client.close()
            if attempt == 4:
                raise
            time.sleep(0.25)
            continue
        except OSError:
            client.close()
            raise
        try:
            client.sendall(payload)
            return client
        except OSError:
            client.close()
            raise


def call(action, *args, timeout=30, cancel=None):
    # Retry only an explicit refusal before execution. A lost reply may
    # already have committed a change, so never repeat it automatically.
    for delay in (0, 0.2):
        if delay:
            time.sleep(delay)
        with connect(action, *args, cancel=cancel) as client:
            client.settimeout(timeout)
            with client.makefile("rb") as stream:
                line = stream.readline(8 * 1024 * 1024)
        if not line:
            raise ConnectionResetError("backend closed connection")
        result = json.loads(line)
        if result.get("status") != "overloaded":
            return result
    return result
