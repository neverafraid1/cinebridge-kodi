import importlib.util
from pathlib import Path
import sys
import unittest
from unittest.mock import Mock, patch


ADDON_ROOT = Path(__file__).resolve().parents[1] / "plugin.video.cinebridge"


class LibrarySettings(unittest.TestCase):
    def test_selection_and_cancel(self):
        for choice, result, expected in [
            (1, [0], ("selected", "7")), (1, [], None), (1, None, None),
            (-1, None, None), (0, None, ("all",)), (2, None, ("none",)),
        ]:
            with self.subTest(choice=choice, result=result):
                modules = {name: Mock() for name in
                           ("xbmc", "xbmcgui", "xbmcaddon", "bridge", "i18n")}
                modules["i18n"].tr.side_effect = lambda s: s
                call = modules["bridge"].call
                call.side_effect = [
                    dict(status="sync_options", name="Server", revision="r", selected=["8"],
                         sections=[dict(key=k, title="Films", type="movie") for k in ("7", "8")]),
                    dict(status="ok"),
                ]
                dialog = modules["xbmcgui"].Dialog.return_value
                dialog.select.return_value = choice
                dialog.multiselect.return_value = result
                spec = importlib.util.spec_from_file_location("playback_sync", ADDON_ROOT / "playback.py")
                mod = importlib.util.module_from_spec(spec)
                with patch.dict(sys.modules, modules):
                    spec.loader.exec_module(mod)
                    mod.run_sync_settings_dialog("CineBridge")
                if choice == 1:
                    self.assertEqual(dialog.multiselect.call_args.kwargs["preselect"], [1])
                    self.assertEqual(len(set(dialog.multiselect.call_args.args[1])), 2)
                if expected:
                    call.assert_called_with("sync_save", "r", *expected, timeout=20)
                else:
                    call.assert_called_once_with("sync_options", timeout=20)
