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

    def test_queue_preserved_on_failure_and_committed_only_on_av_started(self):
        attempt_done = threading.Event()
        mode = ["prepare_fail"]
        queue = [
            ("srv", "series1", {"ratingKey": "202", "title": "E2"}),
            ("srv", "series1", {"ratingKey": "203", "title": "E3"}),
        ]
        commits = []

        class Player:
            file = "http://127.0.0.1:1234/play/" + "b" * 32 + ".mkv"
            def getPlayingFile(self): return self.file
            def isPlaying(self): return True
            def getTime(self): return 89.0
            def getTotalTime(self): return 90.0

        def fake_peek(expected_key=None):
            if not queue:
                return None
            if expected_key is not None and queue[0][2]["ratingKey"] != expected_key:
                return None
            return queue[0]

        def fake_commit(expected_key=None):
            if not queue:
                return None
            if expected_key is not None and queue[0][2]["ratingKey"] != expected_key:
                return None
            commits.append(queue[0][2]["ratingKey"])
            return queue.pop(0)

        def fake_advance(pl, server, entry, series_key="", advance_token=None):
            try:
                if mode[0] == "prepare_fail":
                    pl.cancel_queue_advance(token=advance_token)
                    raise RuntimeError("network down")
                pl.bind_queue_advance(advance_token, "c" * 32)
                return True
            finally:
                attempt_done.set()

        fake_playback = types.SimpleNamespace(
            peek_play_queue=fake_peek,
            commit_play_queue=fake_commit,
            clear_play_queue=lambda: queue.clear(),
            advance_next_episode=fake_advance,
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
            spec = importlib.util.spec_from_file_location("queue_peek_commit_service", path)
            service = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(service)
            player = service.PlaybackMonitor()
            try:
                # 1. Prepare failure leaves E2 at head of queue.
                player.onAVStarted()
                player.onPlayBackEnded()
                self.assertTrue(attempt_done.wait(1))
                self.assertEqual([q[2]["ratingKey"] for q in queue], ["202", "203"])
                self.assertEqual(commits, [])

                # 2. Prepare succeeds, but Kodi fires onPlayBackError before onAVStarted -> queue still preserved!
                attempt_done.clear()
                mode[0] = "ok"
                player.file = "http://127.0.0.1:1234/play/" + "b" * 32 + ".mkv"
                player.onAVStarted()
                player.onPlayBackEnded()
                self.assertTrue(attempt_done.wait(1))
                player.onPlayBackError()
                self.assertEqual([q[2]["ratingKey"] for q in queue], ["202", "203"])
                self.assertEqual(commits, [])

                # 3. Prepare succeeds AND onAVStarted fires for target session "c"*32 -> E2 committed once!
                attempt_done.clear()
                player.file = "http://127.0.0.1:1234/play/" + "b" * 32 + ".mkv"
                player.onAVStarted()
                player.onPlayBackEnded()
                self.assertTrue(attempt_done.wait(1))
                self.assertEqual([q[2]["ratingKey"] for q in queue], ["202", "203"])
                player.file = "http://127.0.0.1:1234/play/" + "c" * 32 + ".mkv"
                player.onAVStarted()
                self.assertEqual(commits, ["202"])
                self.assertEqual([q[2]["ratingKey"] for q in queue], ["203"])
            finally:
                player.close()

    def test_up_next_and_eof_race_advances_only_once(self):
        queue = [("srv", "series1", {"ratingKey": "202", "title": "E2"})]
        advances = []
        commits = []

        class Player:
            file = "http://127.0.0.1:1234/play/" + "a" * 32 + ".mkv"
            def getPlayingFile(self): return self.file
            def isPlaying(self): return True
            def getTime(self): return 89.0
            def getTotalTime(self): return 90.0

        fake_playback = types.SimpleNamespace(
            peek_play_queue=lambda expected_key=None: queue[0] if queue else None,
            commit_play_queue=lambda expected_key=None: commits.append(expected_key) or queue.pop(0),
            clear_play_queue=lambda: queue.clear(),
            advance_next_episode=lambda *a, **kw: advances.append(a) or True,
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
            spec = importlib.util.spec_from_file_location("queue_race_service", path)
            service = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(service)
            player = service.PlaybackMonitor()
            try:
                player.onAVStarted()
                # Up Next reserves advance token right before natural EOF fires:
                tok = player.begin_queue_advance("202")
                self.assertIsNotNone(tok)
                self.assertIsNone(player.begin_queue_advance("202"))
                player.onPlayBackEnded()
                # EOF must NOT spawn a competing _advance_play_queue worker!
                self.assertEqual(advances, [])
                self.assertTrue(player.bind_queue_advance(tok, "d" * 32))
                player.file = "http://127.0.0.1:1234/play/" + "d" * 32 + ".mkv"
                player.onAVStarted()
                self.assertEqual(commits, ["202"])
                self.assertEqual(queue, [])
            finally:
                player.close()

    def test_stalled_heartbeat_on_close_flushes_terminal_stopped(self):
        entered_playing = threading.Event()
        calls = []

        def send(*args, **kwargs):
            calls.append(args)
            if args[2] == "playing":
                entered_playing.set()
                cancel = kwargs.get("cancel")
                if cancel is not None:
                    cancel.wait(5)
                raise OSError("stalled heartbeat interrupted")
            return {"status": "ok"}

        class Player:
            def getPlayingFile(self): return "http://127.0.0.1/play/" + "e" * 32
            def isPlaying(self): return True
            def getTime(self): return 42.0
            def getTotalTime(self): return 90.0

        modules = {
            "xbmcgui": types.SimpleNamespace(Window=lambda _: types.SimpleNamespace(getProperty=lambda _: "", setProperty=lambda *a: None)),
            "xbmc": types.SimpleNamespace(Player=Player, executebuiltin=lambda *a: None),
            "xbmcaddon": types.SimpleNamespace(),
            "xbmcvfs": types.SimpleNamespace(),
            "i18n": types.SimpleNamespace(tr=str),
            "bridge": types.SimpleNamespace(call=send),
        }
        with patch.dict(sys.modules, modules):
            path = Path(__file__).resolve().parents[1] / "plugin.video.cinebridge" / "service.py"
            spec = importlib.util.spec_from_file_location("stalled_close_service", path)
            service = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(service)
            player = service.PlaybackMonitor()
            player.onAVStarted()
            player.onPlayBackResumed()
            self.assertTrue(entered_playing.wait(1))
            player.close()
        self.assertEqual(calls[-1][2], "stopped")

    def test_real_unix_socket_blocked_heartbeat_flushes_stopped_and_retries_storage_error(self):
        import socket
        import tempfile

        received = []
        first_accepted = threading.Event()
        stop_srv = threading.Event()
        open_conns = []
        stopped_attempts = [0]

        with tempfile.TemporaryDirectory() as profile:
            sock_path = Path(profile) / "service.sock"
            srv = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
            srv.bind(str(sock_path))
            srv.listen(8)
            srv.settimeout(0.1)

            def serve_loop():
                while not stop_srv.is_set():
                    try:
                        conn, _ = srv.accept()
                    except socket.timeout:
                        continue
                    except OSError:
                        break
                    open_conns.append(conn)
                    try:
                        raw = conn.recv(4096)
                        if not raw:
                            conn.close()
                            continue
                        req = json.loads(raw.decode("utf-8").strip())
                        received.append(req)
                        state = req["args"][1]
                        if state == "playing":
                            first_accepted.set()
                            # Intentionally hang without responding to block recv()!
                            continue
                        if state == "stopped":
                            stopped_attempts[0] += 1
                            if stopped_attempts[0] == 1:
                                conn.sendall(b'{"status":"storage_error"}\n')
                            else:
                                conn.sendall(b'{"status":"ok"}\n')
                            conn.close()
                    except OSError:
                        pass

            srv_thread = threading.Thread(target=serve_loop, daemon=True)
            srv_thread.start()
            try:
                class Addon:
                    def getAddonInfo(self, key): return profile

                class Player:
                    def getPlayingFile(self): return "http://127.0.0.1/play/" + "f" * 32
                    def isPlaying(self): return True
                    def getTime(self): return 63.0
                    def getTotalTime(self): return 120.0

                base_mods = {
                    "xbmcgui": types.SimpleNamespace(Window=lambda _: types.SimpleNamespace(getProperty=lambda _: "", setProperty=lambda *a: None)),
                    "xbmc": types.SimpleNamespace(Player=Player, executebuiltin=lambda *a: None),
                    "xbmcaddon": types.SimpleNamespace(Addon=Addon),
                    "xbmcvfs": types.SimpleNamespace(translatePath=str),
                    "i18n": types.SimpleNamespace(tr=str),
                }
                with patch.dict(sys.modules, base_mods):
                    b_path = Path(__file__).resolve().parents[1] / "plugin.video.cinebridge" / "bridge.py"
                    b_spec = importlib.util.spec_from_file_location("real_bridge_sock", b_path)
                    real_bridge = importlib.util.module_from_spec(b_spec)
                    b_spec.loader.exec_module(real_bridge)

                    with patch.dict(sys.modules, {"bridge": real_bridge}):
                        s_path = Path(__file__).resolve().parents[1] / "plugin.video.cinebridge" / "service.py"
                        s_spec = importlib.util.spec_from_file_location("real_sock_service", s_path)
                        service = importlib.util.module_from_spec(s_spec)
                        s_spec.loader.exec_module(service)
                        player = service.PlaybackMonitor()
                        player.onAVStarted()
                        player.onPlayBackResumed()
                        self.assertTrue(first_accepted.wait(2))
                        player.close()
            finally:
                stop_srv.set()
                srv.close()
                for c in open_conns:
                    try:
                        c.close()
                    except OSError:
                        pass
                srv_thread.join(timeout=1)

        states = [r["args"][1] for r in received if r.get("action") == "play_event"]
        self.assertIn("stopped", states)
        self.assertEqual(stopped_attempts[0], 2)
        self.assertEqual(states[-1], "stopped")

    def test_overlay_active_during_natural_eof_advances_queue_exactly_once(self):
        overlay_entered = threading.Event()
        overlay_exit = threading.Event()
        advances = []
        advanced_ev = threading.Event()

        class Player:
            file = "http://127.0.0.1:1234/play/" + "a" * 32 + ".mkv"
            def getPlayingFile(self): return self.file
            def isPlaying(self): return True
            def getTime(self): return 89.0
            def getTotalTime(self): return 90.0

        def fake_advance(*args, **kwargs):
            advances.append(args)
            advanced_ev.set()
            return True

        fake_playback = types.SimpleNamespace(
            peek_play_queue=lambda expected_key=None: ("srv", "series1", {"ratingKey": "202", "title": "E2"}),
            commit_play_queue=lambda expected_key=None: None,
            clear_play_queue=lambda: None,
            advance_next_episode=fake_advance,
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
            spec = importlib.util.spec_from_file_location("overlay_eof_service", path)
            service = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(service)
            player = service.PlaybackMonitor()
            try:
                player.onAVStarted()
                def fake_skip_overlay():
                    overlay_entered.set()
                    overlay_exit.wait(2)
                    return "expired"

                player._run_overlay("credits:80000", fake_skip_overlay)
                self.assertTrue(overlay_entered.wait(1))
                # Natural EOF fires while Skip Credits overlay is active:
                player.onPlayBackEnded()
                self.assertEqual(advances, [])
                # Now overlay closes -> must defer-advance queue ONCE!
                overlay_exit.set()
                self.assertTrue(advanced_ev.wait(1))
                self.assertEqual(len(advances), 1)
            finally:
                overlay_exit.set()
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

    def test_transient_playing_storage_error_silent_and_terminal_stopped_notifies_only_after_retries(self):
        notifications = []
        calls = []
        stop_fail_budget = [2]  # First stopped succeeds on attempt 3 -> silent; second session fails all 4 -> notifies!

        def fake_call(action, session, state, position, sequence, **kwargs):
            calls.append((session, state, sequence))
            if state in ("playing", "paused"):
                return {"status": "storage_error"}
            if stop_fail_budget[0] > 0:
                stop_fail_budget[0] -= 1
                return {"status": "storage_error"}
            if session.startswith("b"):
                return {"status": "storage_error"}
            return {"status": "ok"}

        class Player:
            file = "http://127.0.0.1/play/" + "a" * 32
            def getPlayingFile(self): return self.file
            def isPlaying(self): return True
            def getTime(self): return 30.0
            def getTotalTime(self): return 120.0

        window = types.SimpleNamespace(getProperty=lambda _: "", setProperty=lambda *a: None, clearProperty=lambda _: None)
        modules = {
            "xbmcgui": types.SimpleNamespace(Window=lambda _: window),
            "xbmc": types.SimpleNamespace(
                Player=Player,
                executebuiltin=lambda cmd: notifications.append(cmd),
                log=lambda *a, **k: None,
                LOGWARNING=3,
            ),
            "xbmcaddon": types.SimpleNamespace(),
            "xbmcvfs": types.SimpleNamespace(),
            "i18n": types.SimpleNamespace(tr=str),
            "bridge": types.SimpleNamespace(call=fake_call, redact_sensitive=str),
        }
        with patch.dict(sys.modules, modules):
            path = Path(__file__).resolve().parents[1] / "plugin.video.cinebridge" / "service.py"
            spec = importlib.util.spec_from_file_location("tiered_storage_error_service", path)
            service = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(service)
            player = service.PlaybackMonitor()
            try:
                # Session A: playing & paused get storage_error -> ZERO intrusive toast!
                # stopped fails twice with storage_error then succeeds on attempt 3 -> ZERO toast!
                player.onAVStarted()
                player.onPlayBackResumed()
                player.onPlayBackPaused()
                player.onPlayBackStopped()

                # Session B: persistent storage failure across all 4 terminal stopped attempts -> 1 toast!
                player.file = "http://127.0.0.1/play/" + "b" * 32
                player.onAVStarted()
                player.onPlayBackStopped()
            finally:
                player.close()

        # Paused retried twice on Session A, stopped retried 3 times on Session A and 4 times on Session B.
        a_paused = [c for c in calls if c[0].startswith("a") and c[1] == "paused"]
        a_stopped = [c for c in calls if c[0].startswith("a") and c[1] == "stopped"]
        b_stopped = [c for c in calls if c[0].startswith("b") and c[1] == "stopped"]
        self.assertEqual(len(a_paused), 2)
        self.assertEqual(len(a_stopped), 3)
        self.assertEqual(len(b_stopped), 4)
        self.assertEqual(notifications, ["Notification(CineBridge,本机存储读写失败。)"])

if __name__ == "__main__": unittest.main()
