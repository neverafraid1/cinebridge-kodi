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

    def _base_modules(self, bridge_call, dialog_cls, link_result="linked"):
        class DummyWindowXML:
            def __init__(self, *args, **kwargs):
                pass
        return {
            "xbmc": types.SimpleNamespace(
                log=lambda *a, **k: None, LOGERROR=4, LOGWARNING=3, executebuiltin=lambda *a: None,
                getCondVisibility=lambda *a: True,
                Monitor=lambda: types.SimpleNamespace(waitForAbort=lambda *a: False),
            ),
            "xbmcaddon": types.SimpleNamespace(Addon=lambda: types.SimpleNamespace(getAddonInfo=lambda k: "/tmp")),
            "xbmcgui": types.SimpleNamespace(WindowXML=DummyWindowXML, Dialog=dialog_cls, Window=lambda _: types.SimpleNamespace(getProperty=lambda k: "", setProperty=lambda *a: None, clearProperty=lambda k: None)),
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


if __name__ == "__main__":
    unittest.main()
