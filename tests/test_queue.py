import importlib.util
from pathlib import Path
import sys
import types
import unittest
from unittest.mock import patch

from test_playback_ui import Addon, Dialog, Item


ADDON_ROOT = Path(__file__).resolve().parents[1] / "plugin.video.cinebridge"


class QueueTests(unittest.TestCase):
    def run_collect(self, server, season_key, first_key, responses, cancel_on_update=False, cancelled=False):
        calls, errors = [], []
        state = {"closed": False, "cancelled": cancelled}

        class Progress:
            def create(self, *args): pass
            def iscanceled(self): return state["cancelled"]
            def update(self, *args):
                if cancel_on_update: state["cancelled"] = True
            def close(self): state["closed"] = True

        class QueueDialog(Dialog):
            def notification(self, *args): pass
            def ok(self, *args): errors.append(args)

        def call(*args, **kwargs):
            calls.append(args)
            return responses[len(calls) - 1]

        props = {}
        window = types.SimpleNamespace(
            getProperty=lambda k: props.get(k, ""),
            setProperty=lambda k, v: props.__setitem__(k, v),
            clearProperty=lambda k: props.pop(k, None),
        )
        modules = {
            "xbmc": types.SimpleNamespace(Monitor=lambda: types.SimpleNamespace(abortRequested=lambda: False)),
            "i18n": types.SimpleNamespace(tr=lambda value: value),
            "bridge": types.SimpleNamespace(call=call),
            "xbmcaddon": types.SimpleNamespace(Addon=Addon),
            "xbmcgui": types.SimpleNamespace(ListItem=Item, Dialog=QueueDialog, DialogProgress=Progress, Window=lambda _: window),
        }
        spec = importlib.util.spec_from_file_location("playback_queue", ADDON_ROOT / "playback.py")
        mod = importlib.util.module_from_spec(spec)
        with patch.dict(sys.modules, modules):
            spec.loader.exec_module(mod)
            try:
                rows = mod.collect_season_queue(server, season_key, first_key=first_key)
            except mod.RequestError as err:
                rows = None
                errors.append(str(err))
        keys = [r["ratingKey"] for r in (rows or [])]
        return mod, props, state, calls, keys, errors

    def test_season_from_episode_across_pages(self):
        episode = lambda key: {"ratingKey": key, "type": "episode", "title": key}
        pages = [
            {"status": "page", "page": {"items": [episode("21"), episode("22")], "next": 2, "size": 2}},
            {"status": "page", "page": {"items": [episode("23")]}},
        ]
        _, _, state, calls, keys, errors = self.run_collect("a", "10", "22", pages)
        self.assertEqual(keys, ["22", "23"])
        self.assertEqual(calls[1][4:6], ("2", "2"))
        self.assertTrue(state["closed"])
        self.assertFalse(errors)

    def test_cancel_and_invalid_pages_abort_cleanly(self):
        entry = {"ratingKey": "1", "type": "episode", "title": "Episode"}
        page = {"status": "page", "page": {"items": [entry]}}
        repeated = {"status": "page", "page": {"items": [entry], "next": 1, "size": 1}}
        cases = [
            ([page], {"cancelled": True}),
            ([page], {"cancel_on_update": True}),
            ([repeated, repeated], {}),
            ([page], {"first": "999"}),
        ]
        for responses, options in cases:
            first = options.pop("first", "")
            _, _, state, _, keys, _ = self.run_collect("a", "10", first, responses, **options)
            self.assertTrue(state["closed"])
            self.assertFalse(keys)

    def test_play_queue_persistence_and_expected_key_pop(self):
        props = {}
        window = types.SimpleNamespace(
            getProperty=lambda k: props.get(k, ""),
            setProperty=lambda k, v: props.__setitem__(k, v),
            clearProperty=lambda k: props.pop(k, None),
        )
        modules = {
            "xbmc": types.SimpleNamespace(),
            "i18n": types.SimpleNamespace(tr=lambda v: v),
            "bridge": types.SimpleNamespace(),
            "xbmcaddon": types.SimpleNamespace(Addon=Addon),
            "xbmcgui": types.SimpleNamespace(Window=lambda _: window),
        }
        spec = importlib.util.spec_from_file_location("playback_qprops", ADDON_ROOT / "playback.py")
        mod = importlib.util.module_from_spec(spec)
        with patch.dict(sys.modules, modules):
            spec.loader.exec_module(mod)
            mod.set_play_queue("srv", [{"ratingKey": "101", "title": "E1"}, {"ratingKey": "102", "title": "E2"}], series_key="50")
            self.assertTrue(mod.has_play_queue())
            # Mismatched expected_key leaves queue untouched
            self.assertIsNone(mod.pop_play_queue(expected_key="999"))
            self.assertEqual(mod.pop_play_queue(expected_key="101"), ("srv", "50", {"ratingKey": "101", "title": "E1"}))
            self.assertEqual(mod.pop_play_queue(), ("srv", "50", {"ratingKey": "102", "title": "E2"}))
            self.assertFalse(mod.has_play_queue())


if __name__ == "__main__":
    unittest.main()
