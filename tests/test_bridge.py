import hashlib
import io
import importlib.util
import os
from pathlib import Path
import sys
import tempfile
import types
import unittest
from unittest.mock import patch


class BridgePaths(unittest.TestCase):
    def test_short_and_long_profile_paths(self):
        script = Path(__file__).resolve().parents[1] / "plugin.video.cinebridge" / "bridge.py"
        with patch.dict(sys.modules, {"xbmcaddon": types.SimpleNamespace(), "xbmcvfs": types.SimpleNamespace()}):
            spec = importlib.util.spec_from_file_location("bridge_test", script)
            module = importlib.util.module_from_spec(spec); spec.loader.exec_module(module)
            self.assertEqual(module.socket_path("/tmp/profile"), "/tmp/profile/service.sock")
            profile = "/tmp/" + "x" * 120
            digest = hashlib.sha256(os.fsencode(profile)).hexdigest()
            expected = os.path.join(tempfile.gettempdir(), f"cinebridge-{os.getuid()}", digest + ".sock")
            self.assertEqual(module.socket_path(profile), expected)
            self.assertLessEqual(len(os.fsencode(expected)), 107)

    def test_only_retry_pre_dispatch_refusal(self):
        script = Path(__file__).resolve().parents[1] / "plugin.video.cinebridge" / "bridge.py"
        with patch.dict(sys.modules, {"xbmcaddon": types.SimpleNamespace(), "xbmcvfs": types.SimpleNamespace()}):
            spec = importlib.util.spec_from_file_location("bridge_retry_test", script)
            bridge = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(bridge)
        with patch.object(bridge, "connect") as connect, patch.object(bridge.time, "sleep"):
            client = connect.return_value.__enter__.return_value
            client.makefile.side_effect = [
                io.BytesIO(b'{"status":"overloaded"}'), io.BytesIO(b'{"status":"ok"}'),
                io.BytesIO(b'{"status":"busy"}'), io.BytesIO(b''),
            ]
            self.assertEqual(bridge.call("watch_mark")["status"], "ok")
            self.assertEqual(connect.call_count, 2)
            self.assertEqual(bridge.call("watch_mark")["status"], "busy")
            with self.assertRaises(ConnectionResetError):
                bridge.call("watch_mark")
            self.assertEqual(connect.call_count, 4)
            client.makefile.side_effect = [io.BytesIO(b'{"status":"overloaded"}') for _ in range(2)]
            self.assertEqual(bridge.call("watch_mark")["status"], "overloaded")
            self.assertEqual(connect.call_count, 6)

    def test_no_resend_after_broken_pipe(self):
        script = Path(__file__).resolve().parents[1] / "plugin.video.cinebridge" / "bridge.py"
        addon = types.SimpleNamespace(getAddonInfo=lambda _: "/tmp/profile")
        with patch.dict(sys.modules, {"xbmcaddon": types.SimpleNamespace(Addon=lambda: addon),
                                      "xbmcvfs": types.SimpleNamespace(translatePath=str)}):
            spec = importlib.util.spec_from_file_location("bridge_send_test", script)
            bridge = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(bridge)
        with patch.object(bridge.socket, "socket") as sock:
            sock.return_value.sendall.side_effect = BrokenPipeError
            with self.assertRaises(BrokenPipeError):
                bridge.call("rating_set")
            self.assertEqual(sock.call_count, 1)
            sock.return_value.close.assert_called_once()

    def test_redact_sensitive_scrubs_tokens_and_capabilities(self):
        script = Path(__file__).resolve().parents[1] / "plugin.video.cinebridge" / "bridge.py"
        with patch.dict(sys.modules, {"xbmcaddon": types.SimpleNamespace(), "xbmcvfs": types.SimpleNamespace()}):
            spec = importlib.util.spec_from_file_location("bridge_redact_test", script)
            bridge = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(bridge)
        sample = (
            "failed url=https://plex.example/part.mkv?X-Plex-Token=mysecret&foo=1 "
            "cdn=https://cdn.example/file.mkv?sig=signed999 "
            "local=http://127.0.0.1:41234/play/" + "a" * 32 + ".mkv"
        )
        redacted = bridge.redact_sensitive(sample)
        self.assertNotIn("mysecret", redacted)
        self.assertNotIn("signed999", redacted)
        self.assertNotIn("a" * 32, redacted)


if __name__ == "__main__": unittest.main()
