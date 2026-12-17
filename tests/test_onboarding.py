import importlib.util
from pathlib import Path
import sys
import types
import unittest
from unittest.mock import Mock, patch
import xml.etree.ElementTree as ET


ADDON_ROOT = Path(__file__).resolve().parents[1] / "plugin.video.cinebridge"


def _load_cinema(modules):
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
        return {
            "xbmc": types.SimpleNamespace(
                log=lambda *a, **k: None, LOGERROR=4, LOGWARNING=3, executebuiltin=lambda *a: None,
                getCondVisibility=lambda *a: True,
                Monitor=lambda: types.SimpleNamespace(abortRequested=lambda: False, waitForAbort=lambda *a: False),
            ),
            "xbmcaddon": types.SimpleNamespace(Addon=lambda: types.SimpleNamespace(getAddonInfo=lambda k: "/tmp")),
            "xbmcgui": types.SimpleNamespace(WindowXML=DummyWindowXML, Dialog=dialog_cls, DialogProgress=Mock, Window=lambda _: types.SimpleNamespace(getProperty=lambda k: "", setProperty=lambda *a: None, clearProperty=lambda k: None)),
            "xbmcvfs": types.SimpleNamespace(translatePath=lambda p: p),
            "bridge": types.SimpleNamespace(call=bridge_call, BackendError=RuntimeError),
            "prefs": types.SimpleNamespace(),
            "i18n": types.SimpleNamespace(tr=lambda s: s),
            "presentation": types.SimpleNamespace(
                audio_only_format=Mock(), badges=Mock(), brief_specs=Mock(), dynamic_range=Mock(),
                identity=Mock(), media_badges=Mock(), media_info_sheet=Mock(), people=Mock(),
                person_initials=Mock(), primary_rating=Mock(), quality=Mock(),
                remaining_text=Mock(), short_plot=Mock(), stream_label=Mock(), stream_row=Mock(),
                version_label=Mock(), visual_width=Mock(),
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
        modules["presentation"].short_plot = lambda t, **kw: (t, False)
        modules["presentation"].people = lambda *a, **kw: []
        modules["presentation"].badges = lambda *a, **kw: []
        modules["presentation"].quality = lambda *a, **kw: ("", "")
        modules["presentation"].media_badges = lambda *a, **kw: ("", "", "")
        modules["presentation"].remaining_text = lambda *a, **kw: ""
        modules["presentation"].audio_only_format = lambda *a, **kw: ""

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


if __name__ == "__main__":
    unittest.main()
