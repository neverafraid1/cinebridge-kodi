import importlib.util
from pathlib import Path
import sys
import types
import unittest
from unittest.mock import patch
from urllib.parse import parse_qs, urlparse

from test_playback_ui import Addon, Dialog, Item


class QueueTests(unittest.TestCase):
    def run_queue(self, query, responses, cancel_on_update=False, cancelled=False):
        calls, added, plays, errors = [], [], [], []
        state = {"cleared": False, "closed": False, "cancelled": cancelled}

        class Progress:
            def create(self, *args): pass
            def iscanceled(self): return state["cancelled"]
            def update(self, *args):
                if cancel_on_update: state["cancelled"] = True
            def close(self): state["closed"] = True

        class QueueDialog(Dialog):
            def notification(self, *args): pass
            def ok(self, *args): errors.append(args)

        class Playlist:
            def clear(self): state["cleared"] = True
            def add(self, path, item): added.append((path, item))

        playlist = Playlist()
        def call(*args, **kwargs):
            calls.append(args)
            return responses[len(calls) - 1]

        modules = {
            "xbmc": types.SimpleNamespace(Monitor=lambda: types.SimpleNamespace(abortRequested=lambda: False),
                PlayList=lambda kind: playlist, PLAYLIST_VIDEO=1,
                Player=lambda: types.SimpleNamespace(play=lambda value: plays.append(value))),
            "i18n": types.SimpleNamespace(tr=lambda value: value),
            "bridge": types.SimpleNamespace(call=call),
            "xbmcaddon": types.SimpleNamespace(Addon=Addon),
            "xbmcgui": types.SimpleNamespace(ListItem=Item, Dialog=QueueDialog, DialogProgress=Progress),
            "xbmcvfs": types.SimpleNamespace(), "xbmcplugin": types.SimpleNamespace(),
        }
        script = Path(__file__).resolve().parents[1] / "plugin.video.plexbridge" / "default.py"
        with patch.dict(sys.modules, modules), patch.object(sys, "argv", ["plugin://test", "1", query]):
            spec = importlib.util.spec_from_file_location("queue_ui", script)
            spec.loader.exec_module(importlib.util.module_from_spec(spec))
        keys = [parse_qs(urlparse(path).query)["key"][0] for path, _ in added]
        return state, calls, keys, added, plays, errors

    def test_season_from_episode_across_pages(self):
        episode = lambda key: {"ratingKey": key, "type": "episode", "title": key}
        pages = [{"status": "page", "page": {"items": [episode("21"), episode("22")], "next": 2, "size": 2}},
                 {"status": "page", "page": {"items": [episode("23")]}}]
        state, calls, keys, items, plays, errors = self.run_queue(
            "?action=queue_play&server=a&source=season&key=10&first=22", pages)
        self.assertEqual(keys, ["22", "23"])
        self.assertEqual(calls[1][4:6], ("2", "2"))
        self.assertTrue(state["cleared"] and state["closed"])
        self.assertEqual(len(plays), 1)
        self.assertFalse(errors)
        self.assertTrue(all(item.properties["ForceResolvePlugin"] == "true" for _, item in items))

    def test_playlist_preserves_order_and_duplicates(self):
        entries = [{"ratingKey": key, "type": kind, "title": key}
                   for key, kind in (("1", "movie"), ("2", "episode"), ("1", "movie"))]
        state, _, keys, _, plays, _ = self.run_queue("?action=queue_play&server=a&source=playlist&key=5",
                                                      [{"status": "playlists", "page": {"items": entries}}])
        self.assertEqual(keys, ["1", "2", "1"])
        self.assertTrue(state["cleared"])
        self.assertEqual(len(plays), 1)

    def test_cancel_and_invalid_pages_do_not_replace_queue(self):
        entry = {"ratingKey": "1", "type": "episode", "title": "Episode"}
        page = {"status": "page", "page": {"items": [entry]}}
        repeated = {"status": "page", "page": {"items": [entry], "next": 1, "size": 1}}
        cases = [([page], {"cancelled": True}), ([page], {"cancel_on_update": True}),
                 ([repeated, repeated], {}), ([page], {"first": "999"})]
        for responses, options in cases:
            first = options.pop("first", "")
            query = "?action=queue_play&server=a&source=season&key=10" + ("&first=" + first if first else "")
            state, _, keys, _, plays, _ = self.run_queue(query, responses, **options)
            self.assertTrue(state["closed"])
            self.assertFalse(state["cleared"])
            self.assertFalse(keys or plays)


if __name__ == "__main__":
    unittest.main()
