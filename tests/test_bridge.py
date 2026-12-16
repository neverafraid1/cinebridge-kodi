import hashlib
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
        script = Path(__file__).resolve().parents[1] / "plugin.video.plexbridge" / "bridge.py"
        with patch.dict(sys.modules, {"xbmcaddon": types.SimpleNamespace(), "xbmcvfs": types.SimpleNamespace()}):
            spec = importlib.util.spec_from_file_location("bridge_test", script)
            module = importlib.util.module_from_spec(spec); spec.loader.exec_module(module)
            self.assertEqual(module.socket_path("/tmp/profile"), "/tmp/profile/service.sock")
            profile = "/tmp/" + "x" * 120
            digest = hashlib.sha256(os.fsencode(profile)).hexdigest()
            expected = os.path.join(tempfile.gettempdir(), f"plexbridge-{os.getuid()}", digest + ".sock")
            self.assertEqual(module.socket_path(profile), expected)
            self.assertLessEqual(len(os.fsencode(expected)), 107)

if __name__ == "__main__": unittest.main()
