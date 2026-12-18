import importlib.util
from pathlib import Path
import sys
import types
import unittest
from unittest.mock import Mock, patch
import xml.etree.ElementTree as ET


ADDON_ROOT = Path(__file__).resolve().parents[1] / "plugin.video.cinebridge"


def _load_cinema(modules):
    for sub in ("cinema_modal", "cinema_wall", "cinema_detail", "cinema_search"):
        sys.modules.pop(sub, None)
    spec = importlib.util.spec_from_file_location("cinema_under_test", ADDON_ROOT / "cinema.py")
    module = importlib.util.module_from_spec(spec)
    with patch.dict(sys.modules, modules):
        spec.loader.exec_module(module)
    return module


class DirectEntryTests(unittest.TestCase):
    def test_addon_manifest_launches_cinema_directly(self):
        root = ET.parse(ADDON_ROOT / "addon.xml").getroot()
        extensions = root.findall("extension")
        points = [ext.get("point") for ext in extensions]
        self.assertIn("xbmc.python.script", points)
        self.assertNotIn("xbmc.python.pluginsource", points)
        script = root.find("./extension[@point='xbmc.python.script']")
        self.assertEqual(script.get("library"), "cinema.py")
        provides = (script.findtext("provides") or "").split()
        self.assertIn("video", provides)
        self.assertIn("executable", provides)

        settings = ET.parse(ADDON_ROOT / "resources/settings.xml").getroot()
        action = settings.find(".//setting[@id='sync_settings']/data")
        self.assertEqual(action.text, "RunScript(plugin.video.cinebridge, sync_settings)")
        self.assertIsNotNone(settings.find(".//setting[@id='cinema_startup']"))
        self.assertIsNotNone(settings.find(".//setting[@id='cinema_startup_delay']"))

        pkg_src = (ADDON_ROOT.parent / "package.py").read_text(encoding="utf-8")
        for py_file in sorted(ADDON_ROOT.glob("*.py")):
            self.assertIn(f'"{py_file.name}"', pkg_src, f"{py_file.name} missing from package.py sources")

    def _base_modules(self, bridge_call, dialog_cls, link_result="linked"):
        class DummyWindowXML:
            def __init__(self, *args, **kwargs):
                pass
        settings_store = {"wall_columns": 7, "cinema_startup_delay": 0}
        fake_addon = types.SimpleNamespace(
            getAddonInfo=lambda k: "/tmp",
            getSettingBool=lambda k: bool(settings_store.get(k, False)),
            setSettingBool=lambda k, v: settings_store.__setitem__(k, bool(v)),
            getSettingInt=lambda k: int(settings_store.get(k, 0)),
            setSettingInt=lambda k, v: settings_store.__setitem__(k, int(v)),
        )
        recent_store = []
        def _add_recent(term):
            term = (term or "").strip()
            if term:
                recent_store[:] = [term] + [t for t in recent_store if t != term]
        return {
            "xbmc": types.SimpleNamespace(
                log=lambda *a, **k: None, LOGERROR=4, LOGWARNING=3, executebuiltin=lambda *a: None,
                getCondVisibility=lambda *a: True,
                getInfoLabel=lambda *a: "",
                Monitor=lambda: types.SimpleNamespace(abortRequested=lambda: False, waitForAbort=lambda *a: False),
            ),
            "xbmcaddon": types.SimpleNamespace(Addon=lambda: fake_addon),
            "xbmcgui": types.SimpleNamespace(WindowXML=DummyWindowXML, Dialog=dialog_cls, DialogProgress=Mock, Window=lambda _: types.SimpleNamespace(getProperty=lambda k: "", setProperty=lambda *a: None, clearProperty=lambda k: None)),
            "xbmcvfs": types.SimpleNamespace(translatePath=lambda p: p),
            "bridge": types.SimpleNamespace(call=bridge_call, BackendError=RuntimeError),
            "prefs": types.SimpleNamespace(
                recent_searches=lambda: list(recent_store),
                add_recent_search=_add_recent,
                match_series_track=lambda *a, **k: None,
                remember_series_track=lambda *a, **k: None,
            ),
            "i18n": types.SimpleNamespace(tr=lambda s: s),
            "presentation": types.SimpleNamespace(
                audio_only_format=Mock(), badges=Mock(), brief_specs=Mock(), dynamic_range=Mock(),
                identity=Mock(), media_badges=Mock(), media_info_sheet=Mock(), people=Mock(),
                person_initials=Mock(), primary_rating=Mock(), quality=Mock(),
                remaining_text=Mock(), short_plot=Mock(), stream_label=Mock(), stream_row=Mock(),
                version_label=Mock(), version_pill_label=Mock(), version_row=Mock(), visual_width=Mock(),
            ),
            "playback": types.SimpleNamespace(
                RequestError=RuntimeError,
                link_plex=Mock(return_value=link_result),
                run_sync_settings_dialog=Mock(return_value=True),
            ),
        }

    def test_ensure_ready_login_and_server_selection(self):
        replies = iter([
            {"status": "login"},
            {"status": "servers", "servers": [{"id": "s1", "name": "Home"}, {"id": "s2", "name": "NAS", "last": True}], "last": "s2"},
            {"status": "sections", "server": "s2", "name": "NAS", "sections": []},
        ])
        calls = []

        def bridge_call(action, *args, **kwargs):
            calls.append((action, args))
            return next(replies)

        class FakeDialog:
            def select(self, heading, options):
                return 1
            def ok(self, *args):
                raise AssertionError(f"unexpected ok: {args}")
            def notification(self, *args):
                pass

        modules = self._base_modules(bridge_call, FakeDialog, link_result="linked")
        with patch.dict(sys.modules, modules):
            cinema = _load_cinema(modules)
            home = cinema._ensure_ready()
        self.assertEqual(home["status"], "sections")
        self.assertEqual(home["server"], "s2")
        modules["playback"].link_plex.assert_called_once()
        self.assertEqual(calls, [("home", ()), ("home", ()), ("select", ("s2",))])

    def test_ensure_ready_corrupt_session_and_reauth(self):
        for initial, expected_action in (("corrupt_session", "reset_session"), ("reauth", "logout")):
            with self.subTest(initial=initial):
                replies = iter([
                    {"status": initial},
                    {"status": "login"},
                    {"status": "sections", "server": "s1", "name": "Home", "sections": []},
                ])
                calls = []

                def bridge_call(action, *args, **kwargs):
                    calls.append(action)
                    return next(replies)

                class FakeDialog:
                    def yesno(self, *args):
                        return True
                    def ok(self, *args):
                        raise AssertionError(f"unexpected ok: {args}")

                modules = self._base_modules(bridge_call, FakeDialog, link_result="saved")
                with patch.dict(sys.modules, modules):
                    cinema = _load_cinema(modules)
                    home = cinema._ensure_ready()
                self.assertEqual(home["status"], "sections")
                self.assertEqual(calls, ["home", expected_action, "home"])

    def test_main_sync_settings_argument(self):
        modules = self._base_modules(Mock(), Mock())
        with patch.dict(sys.modules, modules), patch.object(sys, "argv", ["cinema.py", "sync_settings"]):
            cinema = _load_cinema(modules)
            cinema.main()
        modules["playback"].run_sync_settings_dialog.assert_called_once_with("CineBridge")

    def test_startup_retries_transient_boot_network_unavailable(self):
        replies = iter([
            {"status": "unavailable"},
            {"status": "sections", "server": "s1", "name": "NAS", "sections": []},
        ])
        calls = []

        def bridge_call(action, *args, **kwargs):
            calls.append(action)
            return next(replies)

        modules = self._base_modules(bridge_call, Mock())
        with patch.dict(sys.modules, modules):
            cinema = _load_cinema(modules)
            home = cinema._ensure_ready(is_startup=True)
        self.assertEqual(home["status"], "sections")
        self.assertEqual(calls, ["home", "home"])

    def test_ensure_ready_blocks_during_preparing_with_percentage_then_enters(self):
        replies = iter([
            {"status": "preparing", "phase": "db_migrate", "stage": "credit_index", "percent": 25, "done": 50000, "total": 200000},
            {"status": "preparing", "phase": "db_migrate", "stage": "credit_index", "percent": 75, "done": 150000, "total": 200000},
            {"status": "ready"},
            {"status": "sections", "server": "s1", "name": "NAS", "sections": []},
        ])
        calls = []
        updates = []
        closed = []

        def bridge_call(action, *args, **kwargs):
            calls.append(action)
            return next(replies)

        class FakeProgress:
            def create(self, heading, msg):
                updates.append(("create", heading, msg))
            def update(self, pct, msg):
                updates.append(("update", pct, msg))
            def iscanceled(self):
                return False
            def close(self):
                closed.append(True)

        modules = self._base_modules(bridge_call, Mock())
        modules["xbmcgui"].DialogProgress = FakeProgress
        with patch.dict(sys.modules, modules):
            cinema = _load_cinema(modules)
            home = cinema._ensure_ready()
        self.assertEqual(home["status"], "sections")
        self.assertEqual(calls, ["home", "ready_status", "ready_status", "home"])
        pcts = [u[1] for u in updates if u[0] == "update"]
        self.assertEqual(pcts, [25, 75, 100])
        self.assertTrue(closed)

    def test_ensure_ready_cancel_during_preparing_blocks_entry(self):
        replies = iter([
            {"status": "preparing", "phase": "initial_sync", "percent": 12, "section": "电影", "done": 0, "total": 3, "items": 120},
        ])
        closed = []

        class CancelProgress:
            def create(self, heading, msg):
                pass
            def update(self, pct, msg):
                pass
            def iscanceled(self):
                return True
            def close(self):
                closed.append(True)

        modules = self._base_modules(lambda *a, **kw: next(replies), Mock())
        modules["xbmcgui"].DialogProgress = CancelProgress
        with patch.dict(sys.modules, modules):
            cinema = _load_cinema(modules)
            home = cinema._ensure_ready()
        self.assertIsNone(home)
        self.assertTrue(closed)

    def test_ensure_ready_first_install_choose_sync_then_initial_sync_gate(self):
        replies = iter([
            {"status": "sections", "server": "s1", "name": "NAS", "sections": [], "chooseSync": True},
            {"status": "preparing", "phase": "initial_sync", "percent": 40, "section": "国产剧", "done": 1, "total": 3, "items": 500},
            {"status": "ready"},
            {"status": "sections", "server": "s1", "name": "NAS", "sections": []},
        ])
        calls = []
        updates = []

        def bridge_call(action, *args, **kwargs):
            calls.append(action)
            return next(replies)

        class FakeProgress:
            def create(self, heading, msg):
                pass
            def update(self, pct, msg):
                updates.append((pct, msg))
            def iscanceled(self):
                return False
            def close(self):
                pass

        modules = self._base_modules(bridge_call, Mock())
        modules["xbmcgui"].DialogProgress = FakeProgress
        with patch.dict(sys.modules, modules):
            cinema = _load_cinema(modules)
            home = cinema._ensure_ready()
        self.assertEqual(home["status"], "sections")
        modules["playback"].run_sync_settings_dialog.assert_called_once_with("CineBridge")
        self.assertEqual(calls, ["home", "home", "ready_status", "home"])
        self.assertEqual([p for p, _ in updates], [40, 100])
        self.assertIn("国产剧", updates[0][1])

    def test_card_progress_and_wall_back_zero_rebuild_and_inplace_watch_mutation(self):
        class FakeListItem:
            def __init__(self, label="", label2="", offscreen=False):
                self.label = label
                self.label2 = label2
                self.props = {}
                self.art = {}
            def setArt(self, art):
                self.art.update(art)
            def setProperty(self, k, v):
                self.props[k] = v

        class FakeControl:
            def __init__(self):
                self.items = []
                self.resets = 0
                self.selected = 0
            def reset(self):
                self.resets += 1
                self.items = []
            def addItems(self, items):
                self.items.extend(items)
            def selectItem(self, pos):
                self.selected = pos
            def getListItem(self, idx):
                return self.items[idx]

        modules = self._base_modules(Mock(), Mock())
        modules["xbmcgui"].ListItem = FakeListItem
        pres_spec = importlib.util.spec_from_file_location("presentation", ADDON_ROOT / "presentation.py")
        real_pres = importlib.util.module_from_spec(pres_spec)
        with patch.dict(sys.modules, {"i18n": modules["i18n"]}):
            pres_spec.loader.exec_module(real_pres)
        modules["presentation"] = real_pres

        with patch.dict(sys.modules, modules):
            cinema = _load_cinema(modules)
            li = cinema.card({"ratingKey": "m1", "type": "movie", "title": "Avatar", "progress": 37}, cinema.WALL)
            self.assertEqual(li.props.get("progress"), "37")

            win = cinema.Cinema()
            controls = {cid: FakeControl() for cid in (
                cinema.WALL, cinema.JUMP, cinema.SCRUB, cinema.WALL_MODES, cinema.PEOPLE,
                cinema.SEASONS, cinema.EPISODES, cinema.CAST, cinema.COLLECTION, cinema.RELATED,
                cinema.MODAL,
            )}
            win.getControl = lambda cid: controls[cid]
            win.getFocusId = lambda: cinema.WALL
            win.setFocusId = lambda cid: None
            win.setProperty = lambda k, v: None
            win.describe = lambda *a, **kw: None
            win.sync_wall_rail = lambda: None
            win._dom_gen = {}
            win._props = {}
            win._lock = cinema.threading.RLock()
            win._wake = cinema.threading.Event()
            win.rows = {}
            win.positions = {}
            win.sources = {}
            win.jobs = {}
            win.stack = []
            win.modal = None
            win.modal_seq = 0
            win.back_exit_until = 0
            win.focus = cinema.WALL
            win.focus_request = None
            win.ready = True
            win.reduce_motion = True
            win.wall_art = win.wall_logo = win.detail_art = ""
            win.art_slot = 0
            win.wall_tabbed = False
            win.wall_cols = 7
            win.section = {"key": "1", "type": "movie", "title": "Movies"}
            win.wall_mode = "all"
            win.collection_key = win.collection_title = ""
            win.search = win.sort = win.filter = win.genre = win.genre_title = ""
            win.actor = win.actor_id = win.actor_thumb = ""
            win.wall_total = 2
            win.series = win.active_season = win.current = None
            win.collection_tag = ""
            win.track_key = win.version = win.default_version = win.active_audio_stream = win.trailer = None
            win.tracks = {}
            win.default_tracks = {}
            win.cached_versions = []

            wall_rows = [
                {"ratingKey": "m1", "type": "movie", "title": "Avatar", "progress": 45},
                {"ratingKey": "m2", "type": "movie", "title": "Batman", "viewCount": 0},
            ]
            win.screen = "wall"
            win.bind(cinema.WALL, wall_rows, 1)
            self.assertEqual(controls[cinema.WALL].resets, 1)

            # Wall -> Detail A -> Detail B -> mutate watch state on m1 -> Back -> Back -> Wall
            win.navigate("detail", show=False, origin_focus=cinema.WALL)
            win.current = wall_rows[0]
            win.navigate("detail", show=False, origin_focus=301)
            win.current = wall_rows[1]

            win._propagate_watch_state("m1", True)
            # In-place mutation: 0 extra resets on WALL, and ListItem 0 updated directly!
            self.assertEqual(controls[cinema.WALL].resets, 1)
            self.assertEqual(controls[cinema.WALL].getListItem(0).props.get("watched"), "1")
            self.assertEqual(controls[cinema.WALL].getListItem(0).props.get("progress"), "")

            win.back()  # Detail B -> Detail A
            self.assertEqual(win.screen, "detail")
            self.assertEqual(controls[cinema.WALL].resets, 1)

            win.back()  # Detail A -> Wall
            self.assertEqual(win.screen, "wall")
            self.assertEqual(controls[cinema.WALL].resets, 1)
            self.assertEqual(controls[cinema.WALL].selected, 1)

            # Modal focus invariant: focus_on(WALL) while modal is open must NEVER steal focus behind modal
            focused_ids = []
            win.setFocusId = lambda cid: focused_ids.append(cid)
            win.modal = {"return_focus": 101}
            win.focus_on(cinema.WALL)
            self.assertEqual(focused_ids, [])
            self.assertEqual(win.modal["return_focus"], cinema.WALL)
            win.modal = None

            # Context menu on RELATED (350) must target the focused RELATED card, never self.current!
            rel_card = {"ratingKey": "rel99", "type": "movie", "title": "The Dark Knight", "viewCount": 0}
            win.screen = "detail"
            win.current = {"ratingKey": "cur1", "type": "movie", "title": "Batman Begins"}
            win.bind(cinema.RELATED, [rel_card], 0)
            win.getFocusId = lambda: cinema.RELATED
            win.selected = lambda cid: rel_card if cid == cinema.RELATED else None
            opened_titles = []
            win.open_modal = lambda heading, items, on_sel, **kw: opened_titles.append((heading, [x["label"] for x in items]))
            win.context_menu()
            self.assertEqual(len(opened_titles), 1)
            self.assertEqual(opened_titles[0][0], "The Dark Knight")
            self.assertIn("详情", opened_titles[0][1])
            self.assertNotIn("媒体信息", opened_titles[0][1])

            # Event-driven play_sync notification wakes Cinema immediately without polling
            win._wake = cinema.threading.Event()
            win.play_sync_seen = "old:1"
            win.play_sync_pending = False
            mon = cinema._make_cinema_monitor(win._on_play_sync_event)
            mon.onNotification("plugin.video.cinebridge", "Other.play_sync", '"new:2"')
            self.assertTrue(win.play_sync_pending)
            self.assertEqual(win.play_sync_seen, "new:2")
            self.assertTrue(win._wake.is_set())

            # JUMP rail -> Left -> WALL must keep jumped row on Row 0 (no extend(-1)) and focus target_pos!
            win.screen = "wall"
            win.wall_cols = 7
            win.focus_request = None
            win.pending_tab = win.pending_wall_mode = win.pending_season = win.pending_scrub = None
            win.pending_rail = None
            win.wall_art = win.wall_logo = ""
            win.pending_wallart = None
            jumped_rows = [{"ratingKey": f"k{84 + i}", "type": "movie", "title": f"M{i}"} for i in range(42)]
            win.bind(cinema.WALL, jumped_rows, 2)
            win.sources[cinema.WALL] = {"kind": "movie", "key": "1", "start": 84, "next": 126, "target": {}}
            win.jump_target_pos = 2
            win.jobs = {}
            extend_calls = []
            win.extend = lambda ctrl, direction, step_offset=0: extend_calls.append((ctrl, direction, step_offset))

            class FakeAct:
                def __init__(self, aid):
                    self._aid = aid
                def getId(self):
                    return self._aid

            # Simulate Kodi C++ <onleft>200</onleft> snapping panel cursor to col 6 of row 1 (pos 13) before Python onAction:
            win.focus = cinema.JUMP
            win.getFocusId = lambda: cinema.WALL
            cur_panel_pos = [13]
            def fake_selected(cid):
                if cid == cinema.WALL:
                    win.positions[cinema.WALL] = cur_panel_pos[0]
                    return jumped_rows[cur_panel_pos[0]]
                return None
            win.selected = fake_selected
            win.onAction(FakeAct(1))  # Left from JUMP onto WALL
            self.assertEqual(extend_calls, [])
            self.assertEqual(win.positions[cinema.WALL], 2)
            self.assertEqual(controls[cinema.WALL].selected, 2)

            # Moving Left inside Row 0 (pos 3 -> pos 2) or Up from Row 1 -> Row 0 (pos 9 -> pos 2) must NOT trigger extend(-1)
            win.positions[cinema.WALL] = 3
            cur_panel_pos[0] = 2
            win.onAction(FakeAct(1))
            self.assertEqual(extend_calls, [])

            win.positions[cinema.WALL] = 9
            cur_panel_pos[0] = 2
            win.onAction(FakeAct(3))
            self.assertEqual(extend_calls, [])

            # Pressing Up while ALREADY on Row 0 (old_pos=2 -> pos=2) DOES trigger extend(WALL, -1, step_offset=-7)
            win.positions[cinema.WALL] = 2
            cur_panel_pos[0] = 2
            win.onAction(FakeAct(3))
            self.assertEqual(extend_calls, [(cinema.WALL, -1, -7)])

            # Rapid Right -> Left bounce on top LIBRARIES bar back onto active_tab MUST clear pending_tab!
            controls[cinema.LIBRARIES] = FakeControl()
            tabs = [{"key": "home", "title": "首页"}, {"key": "1", "title": "电影"}]
            win.active_tab = "home"
            win.bind(cinema.LIBRARIES, tabs, 0)
            win.focus = cinema.LIBRARIES
            win.getFocusId = lambda: cinema.LIBRARIES
            cur_tab_pos = [1]
            win.selected = lambda cid: tabs[cur_tab_pos[0]] if cid == cinema.LIBRARIES else None
            win.onAction(FakeAct(2))  # Right onto "1" -> arms pending_tab
            self.assertIsNotNone(win.pending_tab)
            cur_tab_pos[0] = 0
            win.onAction(FakeAct(1))  # Left back onto active "home" within 140ms -> clears pending_tab!
            self.assertIsNone(win.pending_tab)

            # Movie metadata facts line omits Director (shown first in the cast/crew avatar row instead)
            facts_line = cinema.facts({
                "type": "movie",
                "year": 2014,
                "duration": 169 * 60000,
                "Genre": [{"tag": "剧情"}, {"tag": "科幻"}],
                "contentRating": "PG-13",
                "Director": [{"tag": "克里斯托弗·诺兰"}],
            })
            self.assertEqual(facts_line, "2014  ·  169 分钟  ·  剧情 / 科幻  ·  PG-13")
            self.assertNotIn("诺兰", facts_line)

            # Single-version movie hides Version 311 pill; Multi-version movie shows it on Frame 1 and switches versions live
            single_movie = {
                "ratingKey": "501", "type": "movie", "title": "Single",
                "Media": [{"id": 1, "width": 3840, "height": 2160, "videoCodec": "hevc"}],
            }
            win._prepare_local_tracks(single_movie)
            self.assertEqual(win._props.get("multi_version"), "")
            self.assertEqual(win._props.get("version_active"), "")

            multi_movie = {
                "ratingKey": "502", "type": "movie", "title": "Multi",
                "Media": [
                    {"id": 101, "width": 3840, "height": 2160, "videoCodec": "hevc", "dynamicRange": "Dolby Vision"},
                    {"id": 102, "width": 1920, "height": 1080, "videoCodec": "h264"},
                ],
            }
            win.screen = "detail"
            win.series = None
            win.current = multi_movie
            win._prepare_local_tracks(multi_movie)
            self.assertEqual(win._props.get("multi_version"), "yes")
            self.assertEqual(win._props.get("version_active"), "4K · DV")

            # After versions load, default_version is armed immediately and clicking 311 switches version + tracks + badges
            win.cached_versions = [
                {
                    "id": "101", "width": 3840, "height": 2160, "videoCodec": "hevc", "dynamicRange": "Dolby Vision",
                    "bitrate": 62000, "container": "mkv",
                    "streams": [{"id": 1, "streamType": 2, "codec": "truehd", "profile": "atmos", "channels": 8, "title": "TrueHD Atmos", "selected": True}],
                },
                {
                    "id": "102", "width": 1920, "height": 1080, "videoCodec": "h264",
                    "bitrate": 12000, "container": "mp4",
                    "streams": [{"id": 2, "streamType": 2, "codec": "eac3", "channels": 6, "title": "DD+ 5.1", "selected": True}],
                },
            ]
            win.versions_loaded = True
            win.update_active_tracks()
            self.assertEqual(win.default_version, "101")
            self.assertEqual(win._props.get("resolution"), "pb-uhd.png")
            self.assertEqual(win._props.get("audio_active"), "TrueHD Atmos")

            del win.open_modal
            controls[cinema.MODAL] = FakeControl()
            win.onClick(311)
            self.assertIsNotNone(win.modal)
            self.assertEqual(win._props.get("modal_anchor"), "ver_movie")
            self.assertEqual(len(win.modal["items"]), 2)
            win.modal["on_select"](1)
            self.assertEqual(win.version, "102")
            self.assertEqual(win._props.get("version_active"), "1080p · H.264")
            self.assertEqual(win._props.get("resolution"), "pb-fhd.png")
            self.assertEqual(win._props.get("audio_active"), "DD+ 5.1")

            # Action Bar focus memory (pb.action_btn) + visibility sanitization
            win.onFocus(307)
            self.assertEqual(win._props.get("action_btn"), "307")
            win.onFocus(311)
            self.assertEqual(win._props.get("action_btn"), "311")
            win.cached_versions = []
            win.versions_loaded = False
            win._prepare_local_tracks(single_movie)
            self.assertEqual(win._props.get("multi_version"), "")
            self.assertEqual(win._props.get("action_btn"), "301")

            # Single-season vs multi-season focus bypass property (pb.multi_season)
            controls[cinema.SEASONS] = FakeControl()
            controls[cinema.EPISODES] = FakeControl()
            win.bind(cinema.SEASONS, [{"ratingKey": "s1", "title": "第 1 季", "active": True}])
            self.assertEqual(win._props.get("has310"), "yes")
            self.assertEqual(win._props.get("multi_season"), "")
            self.assertNotEqual(win._fallback_focus(), cinema.SEASONS)
            win.bind(cinema.SEASONS, [
                {"ratingKey": "s1", "title": "第 1 季", "active": True},
                {"ratingKey": "s2", "title": "第 2 季", "active": False},
            ])
            self.assertEqual(win._props.get("multi_season"), "yes")

            # Multi-level modal stack: Back steps up one level, in-place toggles don't bloat stack,
            # and sign-out confirmation uses frosted open_modal instead of native Dialog.yesno
            win.close_modal(refocus=False)
            win.home = {"name": "MyPlex", "sections": []}
            win.wall_cache = {}
            win.wall_cols = 7
            win.reduce_motion = False
            win.focus = 103
            win.open_account_menu()
            self.assertEqual(win._props.get("modal_title"), "MyPlex")
            self.assertEqual(len(win.modal_stack), 0)

            # Enter Plugin Settings (row 3)
            win.positions[cinema.MODAL] = 3
            win.modal["on_select"](3)
            self.assertEqual(win._props.get("modal_title"), "插件设置")
            self.assertEqual(len(win.modal_stack), 1)
            self.assertEqual(win.modal_stack[0]["preselect"], 3)

            # Toggle Reduce Motion twice in-place -> stack depth stays 1
            win.modal["on_select"](4)
            win.modal["on_select"](4)
            self.assertEqual(len(win.modal_stack), 1)

            # Enter Wall Density from Plugin Settings -> picking 8 cols returns to Plugin Settings (row 3)
            win.positions[cinema.MODAL] = 3
            win.modal["on_select"](3)
            self.assertEqual(win._props.get("modal_title"), "每行海报数")
            self.assertEqual(len(win.modal_stack), 2)
            win.modal["on_select"](2)  # 8 cols
            self.assertEqual(win.wall_cols, 8)
            self.assertEqual(win._props.get("modal_title"), "插件设置")
            self.assertEqual(len(win.modal_stack), 1)

            # Press Back -> returns to Account Menu at row 3
            back_act = types.SimpleNamespace(getId=lambda: 10)
            win.onAction(back_act)
            self.assertEqual(win._props.get("modal_title"), "MyPlex")
            self.assertEqual(win.positions.get(cinema.MODAL), 3)
            self.assertEqual(len(win.modal_stack), 0)

            # Click Sign Out (row 4) -> opens frosted confirmation modal (no native Dialog.yesno), Cancel pops back
            win.positions[cinema.MODAL] = 4
            win.modal["on_select"](4)
            self.assertEqual(win._props.get("modal_title"), "退出登录")
            self.assertEqual(len(win.modal_stack), 1)
            win.modal["on_select"](0)  # Cancel
            self.assertEqual(win._props.get("modal_title"), "MyPlex")
            self.assertEqual(win.positions.get(cinema.MODAL), 4)
            win.onAction(back_act)
            self.assertIsNone(win.modal)

            # Server switch via Cinema.reset_for_server must wipe all detail/wall/version/filter state cleanly
            controls[cinema.LIBRARIES] = FakeControl()
            win.default_version = "101"
            win.default_tracks = {"audio": "1"}
            win.versions_loaded = True
            win.trailer = {"ratingKey": "tr1"}
            win.collection_tag = "蝙蝠侠系列"
            win.search = "foo"
            win.filter = "uhd"
            win.sort = "rating"
            win.wall_mode = "uhd"
            win.pending_rail = 99.0
            win.text("multi_version", "yes")
            win.text("version_active", "4K · DV")
            win.text("has_trailer", "yes")
            win.text("action_btn", "307")
            win.submit = lambda *a, **k: None
            win.load_home = lambda **k: None
            win.reset_for_server({"server": "srv2", "name": "NewPlex", "sections": [{"key": "1", "title": "Movies", "type": "movie"}]})
            self.assertEqual(win.server, "srv2")
            self.assertIsNone(win.default_version)
            self.assertEqual(win.default_tracks, {})
            self.assertFalse(win.versions_loaded)
            self.assertIsNone(win.trailer)
            self.assertEqual(win.collection_tag, "")
            self.assertEqual(win.search, "")
            self.assertEqual(win.filter, "")
            self.assertEqual(win.sort, "")
            self.assertEqual(win.wall_mode, "all")
            self.assertIsNone(win.pending_rail)
            self.assertEqual(win._props.get("multi_version"), "")
            self.assertEqual(win._props.get("version_active"), "")
            self.assertEqual(win._props.get("has_trailer"), "")
            self.assertEqual(win._props.get("action_btn"), "301")

    def test_live_pinyin_search_screen_debounce_and_navigation_stack(self):
        class FakeListItem:
            def __init__(self, label="", label2="", offscreen=False):
                self.label = label
                self.label2 = label2
                self.props = {}
                self.art = {}

            def setProperty(self, k, v):
                self.props[k] = v

            def setArt(self, art):
                self.art.update(art)

        class FakeControl:
            def __init__(self):
                self.items = []
                self.selected_pos = 0

            def reset(self):
                self.items.clear()
                self.selected_pos = 0

            def addItems(self, items):
                self.items.extend(items)

            def selectItem(self, pos):
                self.selected_pos = pos

            def size(self):
                return len(self.items)

            def getListItem(self, idx):
                return self.items[idx]

        controls = {}
        mods = self._base_modules(Mock(), Mock())
        mods["xbmcgui"].ListItem = FakeListItem
        pres_spec = importlib.util.spec_from_file_location("presentation", ADDON_ROOT / "presentation.py")
        real_pres = importlib.util.module_from_spec(pres_spec)
        with patch.dict(sys.modules, {"i18n": mods["i18n"]}):
            pres_spec.loader.exec_module(real_pres)
        mods["presentation"] = real_pres
        mods["xbmc"].getInfoLabel = lambda expr: (
            str(controls[int(expr.split("(")[1].split(")")[0])].selected_pos + 1)
            if expr.startswith("Container(") and int(expr.split("(")[1].split(")")[0]) in controls
            and controls[int(expr.split("(")[1].split(")")[0])].items
            else "1"
        )

        with patch.dict(sys.modules, mods):
            prefs = mods["prefs"]
            cinema = _load_cinema(mods)

            for cid in (
                cinema.LIBRARIES, cinema.MODAL, cinema.CONTINUE, cinema.RECENT, cinema.TOP_UNWATCHED,
                cinema.WALL, cinema.JUMP, cinema.SCRUB, cinema.WALL_MODES, cinema.PEOPLE,
                cinema.SEASONS, cinema.EPISODES, cinema.CAST, cinema.COLLECTION, cinema.RELATED,
                cinema.SEARCH_KEYPAD, cinema.SEARCH_RECENTS, cinema.SEARCH_PEOPLE, cinema.SEARCH_RESULTS,
            ):
                controls[cid] = FakeControl()

            win = cinema.Cinema()
            win._lock = cinema.threading.RLock()
            win._props = {}
            win._dom_gen = {}
            win.rows = {}
            win.positions = {}
            win.sources = {}
            win.jobs = {}
            win.ready = True
            win.alive = True
            win.focus_request = None
            win.setProperty = lambda k, v: None
            win.setFocusId = lambda cid: setattr(win, "_focused_id", cid)
            win.getFocusId = lambda: getattr(win, "_focused_id", 101)
            win.getControl = lambda cid: controls.setdefault(cid, FakeControl())
            win.wall_cols = 7
            win.reduce_motion = False
            win.art_slot = 0
            win.modal = None
            win.modal_stack = []
            win.modal_seq = 0
            win.toast_until = 0
            win.busy_since = 0
            win.back_exit_until = 0

            home = {
                "server": "srv1",
                "name": "MyPlex",
                "sections": [{"key": "1", "title": "电影", "type": "movie"}],
            }
            win._reset_session_fields(home)

            # Seed TOP_UNWATCHED so opening Search shows instant discovery posters
            disc_movie = {"ratingKey": "d1", "type": "movie", "title": "盗梦空间", "year": 2010}
            win.bind(cinema.TOP_UNWATCHED, [disc_movie])

            calls = []

            def fake_submit(control, fn, done):
                calls.append(control)
                done(fn())

            def fake_read(action, *args, **kwargs):
                calls.append((action, *args))
                if action == "hub" and args[1] == "search":
                    q = args[4]
                    return {
                        "status": "hub",
                        "page": {
                            "start": 0,
                            "next": 40,
                            "total": 2,
                            "people": [{"tag": "克里斯托弗·诺兰", "person": "nolan"}],
                            "items": [
                                {"ratingKey": "m1", "type": "movie", "title": f"星际穿越({q})", "year": 2014},
                                {"ratingKey": "m2", "type": "movie", "title": "信条", "year": 2020},
                            ],
                        },
                    }
                if action == "shelf":
                    q = args[5]
                    return {
                        "status": "page",
                        "page": {
                            "start": 0,
                            "next": 0,
                            "total": 1,
                            "items": [{"ratingKey": "m3", "type": "movie", "title": f"库内({q})", "year": 2023}],
                        },
                    }
                if action == "detail_local":
                    return {
                        "status": "detail_local",
                        "item": {"ratingKey": args[2], "type": "movie", "title": "信条", "year": 2020, "Media": []},
                        "collection": {"items": []},
                        "related": {"items": []},
                    }
                if action == "detail_enrich":
                    return {"status": "detail_enrich", "versions": [], "extras": []}
                if action == "play_options":
                    return {"status": "play_options", "versions": []}
                raise AssertionError(f"Unexpected read: {action} {args}")

            win.submit = fake_submit
            win.read = fake_read

            # 1. Click top-bar search button 101 -> enters live search with 36-key keypad & instant discovery
            win.onClick(101)
            self.assertEqual(win.screen, "search")
            self.assertEqual(win._props.get("screen"), "search")
            self.assertEqual(len(win.rows[cinema.SEARCH_KEYPAD]), 36)
            self.assertEqual(win.rows[cinema.SEARCH_RESULTS][0]["title"], "盗梦空间")
            self.assertEqual(calls, [])  # 0 backend calls needed when TOP_UNWATCHED is cached!

            # 2. Rapidly tap X -> J -> C -> Y on keypad 400: 0ms input updates, single debounced query
            key_index = {r["key"]: idx for idx, r in enumerate(win.rows[cinema.SEARCH_KEYPAD])}
            for ch in "XJCY":
                controls[cinema.SEARCH_KEYPAD].selectItem(key_index[ch])
                win.onClick(cinema.SEARCH_KEYPAD)
            self.assertEqual(win.search_query, "XJCY")
            self.assertEqual(win._props.get("search_input"), "XJCY")
            self.assertEqual(calls, [])  # Still debouncing!

            win._flush_debounced(cinema.time.monotonic() + 1.0)
            self.assertIn(("hub", "srv1", "search", "0", "40", "XJCY"), calls)
            self.assertEqual(len(win.rows[cinema.SEARCH_PEOPLE]), 1)
            self.assertEqual(len(win.rows[cinema.SEARCH_RESULTS]), 2)
            self.assertEqual(win._props.get("search_count"), "共 2 部")
            self.assertIn(cinema.SEARCH_RESULTS, win.sources)

            # 3. Physical keyboard Backspace (110) deletes 1 char instead of leaving Search
            win.onAction(types.SimpleNamespace(getId=lambda: 110))
            self.assertEqual(win.screen, "search")
            self.assertEqual(win.search_query, "XJC")
            controls[cinema.SEARCH_KEYPAD].selectItem(key_index["Y"])
            win.onClick(cinema.SEARCH_KEYPAD)
            win._flush_debounced(cinema.time.monotonic() + 1.0)

            # 4. Select second movie in 420 -> records recent search "XJCY", opens Detail, and Back restores Search O(1)
            saved_gen = win._dom_gen[cinema.SEARCH_RESULTS]
            controls[cinema.SEARCH_RESULTS].selectItem(1)
            win._focused_id = cinema.SEARCH_RESULTS
            win.onClick(cinema.SEARCH_RESULTS)
            self.assertEqual(win.screen, "detail")
            self.assertEqual(prefs.recent_searches()[0], "XJCY")

            # Remote Back (92) from Detail -> restores Search screen, query, results & cursor without rebuild
            win.onAction(types.SimpleNamespace(getId=lambda: 92))
            self.assertEqual(win.screen, "search")
            self.assertEqual(win.search_query, "XJCY")
            self.assertEqual(win._props.get("search_input"), "XJCY")
            self.assertEqual(win.positions[cinema.SEARCH_RESULTS], 1)
            self.assertEqual(win._dom_gen[cinema.SEARCH_RESULTS], saved_gen)

            # Remote Back (92) on Search -> exits Search immediately in 1 press (even with non-empty query!)
            win.onAction(types.SimpleNamespace(getId=lambda: 92))
            self.assertEqual(win.screen, "home")
            self.assertEqual(win.search_query, "")

            # 5. Scoped library search via 203 -> sets scope "搜索 · 电影" and queries library shelf
            win.screen = "wall"
            win.section = {"key": "1", "title": "电影", "type": "movie"}
            win.rows[cinema.WALL] = [disc_movie]
            win.onClick(203)
            self.assertEqual(win.screen, "search")
            self.assertEqual(win._props.get("search_scope"), "搜索 · 电影")
            controls[cinema.SEARCH_KEYPAD].selectItem(key_index["A"])
            win.onClick(cinema.SEARCH_KEYPAD)
            win._flush_debounced(cinema.time.monotonic() + 1.0)
            self.assertIn(("shelf", "srv1", "movie", "1", "0", "40", "A", "", "", ""), calls)


if __name__ == "__main__":
    unittest.main()
