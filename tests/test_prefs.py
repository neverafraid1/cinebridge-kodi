import importlib.util
from pathlib import Path
import sys
import tempfile
import types
import unittest
from unittest.mock import patch


class TestPrefs(unittest.TestCase):
    def test_series_track_memory_and_recent_searches(self):
        script = Path(__file__).resolve().parents[1] / "plugin.video.cinebridge" / "prefs.py"
        with tempfile.TemporaryDirectory() as profile:
            addon = types.SimpleNamespace(getAddonInfo=lambda _: profile)
            with patch.dict(sys.modules, {
                "xbmcaddon": types.SimpleNamespace(Addon=lambda: addon),
                "xbmcvfs": types.SimpleNamespace(translatePath=str),
            }):
                spec = importlib.util.spec_from_file_location("prefs_test", script)
                prefs = importlib.util.module_from_spec(spec)
                spec.loader.exec_module(prefs)

                # Audio track memory matches next episode by raw title & language
                ep1_audio = {"id": 10, "title": "粤语", "language": "Cantonese", "languageCode": "yue", "displayTitle": "粤语 (DTS 5.1)"}
                prefs.remember_series_track("show1", "audio", stream=ep1_audio)
                ep2_streams = [
                    {"id": 20, "title": "国语", "language": "Chinese", "languageCode": "zho"},
                    {"id": 21, "title": "粤语", "language": "Cantonese", "languageCode": "yue"},
                ]
                self.assertEqual(prefs.match_series_track("show1", "audio", ep2_streams), "21")

                # Subtitle 'off' preference persists
                prefs.remember_series_track("show1", "subtitle", off=True)
                self.assertEqual(prefs.match_series_track("show1", "subtitle", [{"id": 30, "language": "Chinese"}]), "off")

                # Clearing preference back to Auto removes sticky override
                prefs.remember_series_track("show1", "subtitle", stream=None, off=False)
                self.assertIsNone(prefs.match_series_track("show1", "subtitle", [{"id": 30, "language": "Chinese"}]))

                # Recent searches deduplicate & cap at 6
                for q in ("007", "沙丘", "奥本海默", "007", "梁朝伟", "花样年华", "阿凡达", "盗梦空间"):
                    prefs.add_recent_search(q)
                recents = prefs.recent_searches()
                self.assertEqual(len(recents), 6)
                self.assertEqual(recents[0], "盗梦空间")
                self.assertIn("007", recents)


if __name__ == "__main__":
    unittest.main()
