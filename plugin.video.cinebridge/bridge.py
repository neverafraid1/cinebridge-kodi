"""Local connection to the backend owned by Kodi's service."""
import json
import hashlib
import re
import tempfile
import os
import socket
import time

import xbmcaddon
import xbmcvfs


_REDACT_QUERY_RE = re.compile(r"(?i)((?:x-plex-token|token|api_key|apikey|sig|signature|auth)=)[^&\s'\"]+")
_REDACT_LOCAL_CAP_RE = re.compile(r"(http://127\.0\.0\.1:\d+/(?:play|subtitle|image)/)[0-9a-f]{32}")
_REDACT_URL_QUERY_RE = re.compile(r"(https?://[^\s'\"?]+)\?[^\s'\"]+")


def redact_sensitive(text):
    """Scrub tokens, signed query strings, and local stream capability IDs from log strings."""
    s = str(text or "")
    s = _REDACT_QUERY_RE.sub(r"\1[REDACTED]", s)
    s = _REDACT_LOCAL_CAP_RE.sub(r"\1[REDACTED]", s)
    s = _REDACT_URL_QUERY_RE.sub(r"\1?[REDACTED]", s)
    return s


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


_MAX_LINE = 8 * 1024 * 1024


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
            if cancel is not None:
                if cancel.wait(0.25):
                    raise OSError("service stopping")
            else:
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


def _read_response_line(client, timeout, cancel=None):
    use_interruptible = cancel is not None and callable(getattr(client, "recv", None))
    if use_interruptible:
        try:
            fd = client.fileno() if callable(getattr(client, "fileno", None)) else -1
            use_interruptible = isinstance(fd, int) and fd >= 0
        except (OSError, ValueError):
            use_interruptible = False
    if not use_interruptible:
        client.settimeout(timeout)
        with client.makefile("rb") as stream:
            return stream.readline(_MAX_LINE)

    deadline = time.monotonic() + max(0.05, float(timeout))
    chunks = bytearray()
    while True:
        if cancel.is_set():
            raise OSError("service stopping")
        rem = deadline - time.monotonic()
        if rem <= 0:
            raise TimeoutError("backend response timed out")
        client.settimeout(min(0.05, rem))
        try:
            piece = client.recv(65536)
        except socket.timeout:
            continue
        if not piece:
            return bytes(chunks)
        nl = piece.find(b"\n")
        if nl >= 0:
            take = min(nl + 1, _MAX_LINE - len(chunks))
            chunks.extend(piece[:take])
            return bytes(chunks)
        if len(chunks) + len(piece) >= _MAX_LINE:
            chunks.extend(piece[: _MAX_LINE - len(chunks)])
            return bytes(chunks)
        chunks.extend(piece)


def call(action, *args, timeout=30, cancel=None):
    # Retry only an explicit refusal before execution. A lost reply may
    # already have committed a change, so never repeat it automatically.
    for delay in (0, 0.2):
        if delay:
            if cancel is not None:
                if cancel.wait(delay):
                    raise OSError("service stopping")
            else:
                time.sleep(delay)
        with connect(action, *args, cancel=cancel) as client:
            line = _read_response_line(client, timeout, cancel=cancel)
        if not line:
            raise ConnectionResetError("backend closed connection")
        result = json.loads(line)
        if result.get("status") != "overloaded":
            return result
    return result
