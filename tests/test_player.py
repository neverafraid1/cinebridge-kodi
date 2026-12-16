import importlib.util
import json
from pathlib import Path
import sys
import types
import threading
import unittest
from unittest.mock import patch


class TestPlayer(unittest.TestCase):
    def test_only_own_playback_and_reports_callbacks(self):
        calls = []
        class Player:
            def getPlayingFile(self): return self.file
            def isPlaying(self): return True
            def getTime(self): return 12.0
            def getTotalTime(self): return 90.0
        properties = {"pb.tracks": json.dumps({"session": "a" * 32, "audio": 1, "subtitle": -1})}
        window = types.SimpleNamespace(getProperty=properties.get, clearProperty=properties.pop)
        modules = {"xbmcgui": types.SimpleNamespace(Window=lambda _: window),
                   "xbmc": types.SimpleNamespace(Player=Player, executebuiltin=lambda *args: None),
                   "xbmcaddon": types.SimpleNamespace(), "xbmcvfs": types.SimpleNamespace(),
                   "i18n": types.SimpleNamespace(tr=lambda text: text),
                   "bridge": types.SimpleNamespace(call=lambda *args, **kw: calls.append(args) or {"status": "ok"})}
        with patch.dict(sys.modules, modules):
            spec = importlib.util.spec_from_file_location("service_under_test", Path(__file__).resolve().parents[1] / "plugin.video.cinebridge" / "service.py")
            service = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(service)
            player = service.PlaybackMonitor()
            track_calls = []
            player.getAvailableAudioStreams = lambda: ["en", "zh"]
            player.setAudioStream = lambda index: track_calls.append(("audio", index))
            player.showSubtitles = lambda enabled: track_calls.append(("subs", enabled))
            player.file = "http://other.example/movie.mkv"
            player.onAVStarted()
            player.onPlayBackStopped()
            self.assertEqual(calls, [])
            player.file = "http://127.0.0.1:1234/play/" + "a" * 32 + ".mkv"
            player.onAVStarted()
            self.assertEqual(calls, [])
            self.assertEqual(track_calls, [("audio", 1), ("subs", False)])
            self.assertFalse(properties)
            player.onPlayBackPaused()
            player.onPlayBackResumed()
            player.onPlayBackStopped()
            player.close()
            self.assertEqual([c[2] for c in calls if c[0] == "play_event"], ["paused", "playing", "stopped"])
            self.assertEqual([c[4] for c in calls if c[0] == "play_event"], ["1", "2", "3"])
            self.assertEqual(calls[-1][2], "stopped")
            player.onPlayBackEnded()
            self.assertEqual(len(calls), 3)

    def test_seek_burst_with_blocked_sender(self):
        entered = threading.Event()
        resume = threading.Event()
        calls = []

        def send(*args, **kwargs):
            calls.append(args)
            entered.set()
            resume.wait(2)
            return {"status": "ok"}

        class Player:
            def getPlayingFile(self): return "http://127.0.0.1/play/" + "a" * 32
            def isPlaying(self): return True
            def getTime(self): return 15.0
            def getTotalTime(self): return 90.0

        modules = {"xbmcgui": types.SimpleNamespace(Window=lambda _: types.SimpleNamespace(getProperty=lambda _: "")),
                   "xbmc": types.SimpleNamespace(Player=Player), "xbmcaddon": types.SimpleNamespace(),
                   "xbmcvfs": types.SimpleNamespace(), "i18n": types.SimpleNamespace(tr=str),
                   "bridge": types.SimpleNamespace(call=send)}
        with patch.dict(sys.modules, modules):
            path = Path(__file__).resolve().parents[1] / "plugin.video.cinebridge" / "service.py"
            spec = importlib.util.spec_from_file_location("blocked_sender", path)
            service = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(service)
            player = service.PlaybackMonitor()
            try:
                player.onAVStarted()
                player.onPlayBackPaused()
                self.assertTrue(entered.wait(1))
                player.onPlayBackResumed()
                for i in range(1000):
                    player.onPlayBackSeek(i, 0)
                player.onPlayBackStopped()
                self.assertEqual(len(calls), 1)
                self.assertEqual(len(player.pending), 2)
            finally:
                resume.set()
                player.close()
            self.assertFalse(player.sender.is_alive())
            self.assertEqual([c[4] for c in calls], ["1", "1002", "1003"])
            self.assertEqual(calls[-1][2], "stopped")

    def test_play_queue_advances_on_end_and_clears_on_manual_stop(self):
        advanced = threading.Event()
        played_items = []
        cleared = []

        class Player:
            def getPlayingFile(self): return "http://127.0.0.1:1234/play/" + "b" * 32 + ".mkv"
            def isPlaying(self): return True
            def getTime(self): return 88.0
            def getTotalTime(self): return 90.0

        queue = [("srv", "series1", {"ratingKey": "202", "title": "Next Ep"})]

        def fake_pop():
            return queue.pop(0) if queue else None

        def fake_play_item(*args, **kwargs):
            played_items.append((args, kwargs))
            advanced.set()
            return True

        fake_playback = types.SimpleNamespace(
            pop_play_queue=fake_pop,
            clear_play_queue=lambda: cleared.append(True),
            play_item=fake_play_item,
        )
        window = types.SimpleNamespace(getProperty=lambda _: "", clearProperty=lambda _: None)
        modules = {
            "xbmcgui": types.SimpleNamespace(Window=lambda _: window),
            "xbmc": types.SimpleNamespace(Player=Player, executebuiltin=lambda *args: None),
            "xbmcaddon": types.SimpleNamespace(),
            "xbmcvfs": types.SimpleNamespace(),
            "i18n": types.SimpleNamespace(tr=str),
            "bridge": types.SimpleNamespace(call=lambda *a, **kw: {"status": "ok"}),
            "playback": fake_playback,
        }
        with patch.dict(sys.modules, modules):
            path = Path(__file__).resolve().parents[1] / "plugin.video.cinebridge" / "service.py"
            spec = importlib.util.spec_from_file_location("queue_advance_service", path)
            service = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(service)
            player = service.PlaybackMonitor()
            try:
                # 1. Natural EOF pops queue and launches next episode.
                player.onAVStarted()
                player.onPlayBackEnded()
                self.assertTrue(advanced.wait(1))
                self.assertEqual(played_items[0][0][:2], ("srv", "202"))
                self.assertFalse(cleared)

                # 2. Stop while advancing (e.g. Up Next clicked) does NOT clear queue.
                player.onAVStarted()
                player.mark_queue_advance()
                player.onPlayBackStopped()
                self.assertFalse(cleared)

                # 3. Manual stop clears queue.
                player.onAVStarted()
                player.onPlayBackStopped()
                self.assertEqual(len(cleared), 1)
            finally:
                player.close()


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
            script = Path(__file__).resolve().parents[1] / "plugin.video.cinebridge" / "service.py"
            with patch.dict(sys.modules, modules), patch.dict("os.environ", {"GODEBUG": "tlskyber=0"}), \
                 patch("subprocess.Popen", side_effect=lambda *a, **kw: calls.append(kw) or Child()), \
                 patch("os.access", return_value=True):
                spec = importlib.util.spec_from_file_location("service_environment", script)
                module = importlib.util.module_from_spec(spec); spec.loader.exec_module(module);module.main()
        self.assertEqual(len(calls), 1)
        self.assertNotIn("GODEBUG", calls[0]["env"])

    def test_startup_waits_for_socket_and_respects_delay(self):
        import tempfile
        builtins = []
        props = {}
        ticks = [0]

        class Player:
            def isPlaying(self): return False

        class Monitor:
            def abortRequested(self): return ticks[0] >= 4
            def waitForAbort(self, interval):
                ticks[0] += 1
                return ticks[0] >= 4

        class Child:
            def poll(self): return None
            def terminate(self): pass
            def wait(self, timeout): pass

        with tempfile.TemporaryDirectory() as profile:
            sock = Path(profile) / "service.sock"
            sock.write_text("")

            class Addon:
                def getAddonInfo(self, key): return {"profile": profile, "path": profile}[key]
                def getSettingBool(self, key): return key == "cinema_startup"
                def getSettingInt(self, key): return 5 if key == "cinema_startup_delay" else 0

            window = types.SimpleNamespace(
                getProperty=lambda k: props.get(k, ""),
                setProperty=lambda k, v: props.__setitem__(k, v),
            )
            now = [100.0]

            def monotonic():
                val = now[0]
                now[0] += 3.0
                return val

            modules = {
                "xbmc": types.SimpleNamespace(
                    Player=Player, Monitor=Monitor,
                    executebuiltin=lambda cmd: builtins.append(cmd),
                    getCondVisibility=lambda expr: True,
                    getGlobalIdleTime=lambda: 60,
                ),
                "xbmcgui": types.SimpleNamespace(Window=lambda _: window),
                "xbmcaddon": types.SimpleNamespace(Addon=Addon),
                "xbmcvfs": types.SimpleNamespace(translatePath=lambda value: value),
                "i18n": types.SimpleNamespace(tr=lambda text: text),
                "bridge": types.SimpleNamespace(
                    socket_path=lambda p: str(sock),
                    call=lambda *a, **kw: {"status": "ok"},
                ),
            }
            script = Path(__file__).resolve().parents[1] / "plugin.video.cinebridge" / "service.py"
            with patch.dict(sys.modules, modules), \
                 patch("subprocess.Popen", return_value=Child()), \
                 patch("os.access", return_value=True), \
                 patch("time.monotonic", side_effect=monotonic):
                spec = importlib.util.spec_from_file_location("service_startup_delay", script)
                module = importlib.util.module_from_spec(spec)
                spec.loader.exec_module(module)
                module.main()
        self.assertEqual(builtins, ["RunScript(plugin.video.cinebridge, startup)"])
        self.assertEqual(props.get("CineBridge.StartupHandled"), "1")

if __name__ == "__main__": unittest.main()
