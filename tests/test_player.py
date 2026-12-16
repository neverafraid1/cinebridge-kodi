import importlib.util
from pathlib import Path
import sys
import types
import unittest
from unittest.mock import patch


class TestPlayer(unittest.TestCase):
    def test_only_own_playback_and_reports_callbacks(self):
        calls = []
        class Player:
            def getPlayingFile(self): return self.file
            def getTime(self): return 12.0
            def getTotalTime(self): return 90.0
        modules = {"xbmc": types.SimpleNamespace(Player=Player, executebuiltin=lambda *args: None),
                   "xbmcaddon": types.SimpleNamespace(), "xbmcvfs": types.SimpleNamespace(),
                   "i18n": types.SimpleNamespace(tr=lambda text: text),
                   "bridge": types.SimpleNamespace(call=lambda *args, **kw: calls.append(args) or {"status": "ok"})}
        with patch.dict(sys.modules, modules):
            spec = importlib.util.spec_from_file_location("service_under_test", Path(__file__).resolve().parents[1] / "plugin.video.plexbridge" / "service.py")
            service = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(service)
            player = service.PlaybackMonitor()
            player.file = "http://other.example/movie.mkv"
            player.onAVStarted()
            player.onPlayBackStopped()
            self.assertEqual(calls, [])
            player.file = "http://127.0.0.1:1234/play/" + "a" * 32 + ".mkv"
            player.onAVStarted()
            self.assertEqual(calls, [])
            player.onPlayBackPaused()
            player.onPlayBackResumed()
            player.onPlayBackStopped()
            self.assertEqual([c[2] for c in calls if c[0] == "play_event"], ["paused", "playing", "stopped"])
            self.assertEqual([c[4] for c in calls if c[0] == "play_event"], ["1", "2", "3"])
            self.assertEqual(calls[-1][0], "play_end")
            player.onPlayBackEnded()
            self.assertEqual(len(calls), 4)

class TestServiceEnvironment(unittest.TestCase):
    def test_removed_godebug_is_not_in_child_environment(self):
        import tempfile
        calls = []
        class Player: pass
        class Monitor:
            def abortRequested(self): return False
            def waitForAbort(self, interval): return True
        class Child:
            def poll(self): return None
            def terminate(self): pass
            def wait(self, timeout): pass
        with tempfile.TemporaryDirectory() as profile:
            class Addon:
                def getAddonInfo(self, key): return {"profile": profile, "path": profile}[key]
            modules = {"xbmc": types.SimpleNamespace(Player=Player, Monitor=Monitor),
                       "xbmcaddon": types.SimpleNamespace(Addon=Addon),
                       "xbmcvfs": types.SimpleNamespace(translatePath=lambda value: value),
                       "i18n": types.SimpleNamespace(tr=lambda text: text),
                   "bridge": types.SimpleNamespace()}
            script = Path(__file__).resolve().parents[1] / "plugin.video.plexbridge" / "service.py"
            with patch.dict(sys.modules, modules), patch.dict("os.environ", {"GODEBUG": "tlskyber=0"}), \
                 patch("subprocess.Popen", side_effect=lambda *a, **kw: calls.append(kw) or Child()), \
                 patch("os.access", return_value=True):
                spec = importlib.util.spec_from_file_location("service_environment", script)
                module = importlib.util.module_from_spec(spec); spec.loader.exec_module(module);module.main()
        self.assertEqual(len(calls), 1)
        self.assertNotIn("GODEBUG", calls[0]["env"])

if __name__ == "__main__": unittest.main()
