import importlib.util
from pathlib import Path
import sys
import types
import unittest
from unittest.mock import Mock, patch


class Item:
    def __init__(self, label="", path=""):
        self.label, self.path, self.properties, self.subtitles = label, path, {}, []
        self.info, self.art, self.tag = {}, {}, Tag()
    def setProperty(self, key, value): self.properties[key] = value
    def setSubtitles(self, values): self.subtitles = values
    def setInfo(self, kind, values): self.info = values
    def setArt(self, art): self.art = art
    def getVideoInfoTag(self): return self.tag
class Tag:
    def __init__(self): self.cast, self.ids, self.resume, self.rating, self.video, self.audio = [], {}, None, None, [], []
    def __getattr__(self, name):
        if name.startswith("set"): return lambda *args: None
        raise AttributeError(name)
    def setCast(self, cast): self.cast = cast
    def setUniqueIDs(self, ids): self.ids = ids
    def setRating(self, *args): self.rating = args
    def setUserRating(self, *args): pass
    def setResumePoint(self, *args): self.resume = args
    def addVideoStream(self, stream): self.video.append(stream)
    def addAudioStream(self, stream): self.audio.append(stream)
class Addon:
    def getAddonInfo(self, key): return {"name": "test", "path": "/tmp", "profile": "/tmp"}[key]
class Dialog:
    def yesno(self, *args): return True
    def select(self, *args): return 0
    def ok(self, *args): pass


class PlaybackUI(unittest.TestCase):
    def test_rating_choices_only_send_explicit_action(self):
        for selection, expected in ((7, "7"), (0, "-1"), (-1, None)):
            calls, builtins = [], []
            class RatingDialog(Dialog):
                def select(self, *args): return selection
                def notification(self, *args): pass
            modules = {"xbmc": types.SimpleNamespace(executebuiltin=lambda action: builtins.append(action)),
                       "i18n": types.SimpleNamespace(tr=lambda text: text),
                       "bridge": types.SimpleNamespace(call=lambda *args, **kwargs: calls.append(args) or {"status": "ok"}),
                       "xbmcaddon": types.SimpleNamespace(Addon=Addon),
                       "xbmcgui": types.SimpleNamespace(ListItem=Item, Dialog=RatingDialog),
                       "xbmcvfs": types.SimpleNamespace(), "xbmcplugin": types.SimpleNamespace()}
            script = Path(__file__).resolve().parents[1] / "plugin.video.plexbridge" / "default.py"
            with patch.dict(sys.modules, modules), patch.object(sys, "argv", ["plugin://test", "1", "?action=rate&server=a&key=1"]):
                spec = importlib.util.spec_from_file_location("rating_ui", script)
                spec.loader.exec_module(importlib.util.module_from_spec(spec))
            self.assertEqual(calls, [] if expected is None else [("rating_set", "a", "1", expected)])
            self.assertEqual(builtins, [] if expected is None else ["Container.Refresh"])

    def test_single_version_no_resume_needs_one_request(self):
        modules = {name: Mock() for name in
                   ("xbmc", "xbmcgui", "xbmcaddon", "xbmcplugin", "xbmcvfs", "bridge", "i18n")}
        call = modules["bridge"].call
        call.return_value = {"status": "prepared", "url": "http://127.0.0.1/x"}
        script = Path(__file__).resolve().parents[1] / "plugin.video.plexbridge" / "default.py"
        with patch.dict(sys.modules, modules), patch.object(sys, "argv", ["plugin://test", "1", "?action=play&server=a&key=1"]):
            spec = importlib.util.spec_from_file_location("single_playback", script)
            spec.loader.exec_module(importlib.util.module_from_spec(spec))
        call.assert_called_once_with("play_prepare", "a", "1", timeout=20)
        modules["xbmcgui"].Dialog.assert_not_called()
        self.assertTrue(modules["xbmcplugin"].setResolvedUrl.call_args.args[1])

    def test_cancel_resume_does_not_start_playback(self):
        actions, resolved = [], []
        def call(action, *args, **kwargs):
            actions.append(action)
            return {"status": "play_details", "details": {"viewOffset": 90000, "versions": [{"id": 8}]}}
        class CancelDialog(Dialog):
            def select(self, *args): return -1
        modules = {"xbmc": types.SimpleNamespace(), "i18n": types.SimpleNamespace(tr=lambda text: text),
                   "bridge": types.SimpleNamespace(call=call), "xbmcaddon": types.SimpleNamespace(Addon=Addon),
                   "xbmcgui": types.SimpleNamespace(ListItem=Item, Dialog=CancelDialog),
                   "xbmcvfs": types.SimpleNamespace(),
                   "xbmcplugin": types.SimpleNamespace(setResolvedUrl=lambda *args: resolved.append(args))}
        script = Path(__file__).resolve().parents[1] / "plugin.video.plexbridge" / "default.py"
        with patch.dict(sys.modules, modules), patch.object(sys, "argv", ["plugin://test", "1", "?action=play&server=a&key=1"]):
            spec = importlib.util.spec_from_file_location("cancel_resume_ui", script)
            spec.loader.exec_module(importlib.util.module_from_spec(spec))
        self.assertEqual(actions, ["play_prepare"])
        self.assertFalse(resolved[0][1])

    def test_resolved_url_latest_resume_and_subtitles(self):
        events = []
        def call(action, *args, **kwargs):
            if len(args) == 2:
                return {"status": "play_details", "details": {"viewOffset": 1000, "versions": [{"id": 8}]}}
            return {"status": "prepared", "url": "http://127.0.0.1/x", "offset": 3000, "duration": 60000,
                    "subtitles": ["http://127.0.0.1/sub.srt"]}
        modules = {"xbmc": types.SimpleNamespace(Actor=lambda *args: args, VideoStreamDetail=lambda **kwargs: kwargs, AudioStreamDetail=lambda **kwargs: kwargs),
                   "i18n": types.SimpleNamespace(tr=lambda text: text),
                   "bridge": types.SimpleNamespace(call=call),
                   "xbmcaddon": types.SimpleNamespace(Addon=Addon),
                   "xbmcgui": types.SimpleNamespace(ListItem=Item, Dialog=Dialog),
                   "xbmcvfs": types.SimpleNamespace(),
                   "xbmcplugin": types.SimpleNamespace(setResolvedUrl=lambda *args: events.append(args),
                                                         endOfDirectory=lambda *a, **k: self.fail("play ended directory"))}
        script = Path(__file__).resolve().parents[1] / "plugin.video.plexbridge" / "default.py"
        with patch.dict(sys.modules, modules), patch.object(sys, "argv", ["plugin://test", "1", "?action=play&server=a&key=1"]):
            spec = importlib.util.spec_from_file_location("playback_ui", script)
            module = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(module)
            item = events[0][2]
            self.assertTrue(events[0][1])
            self.assertEqual(item.tag.resume, (3.0, 60.0))
            self.assertEqual(item.path, "http://127.0.0.1/x")
            self.assertEqual(item.subtitles, ["http://127.0.0.1/sub.srt"])
            info = module.media_item({"type": "movie", "title": "Sample", "rating": 8.0,
                "thumb": "poster", "art": "background", "Guid": [{"id": "imdb://tt1"}],
                "Role": [{"tag": "Actor", "role": "Role"}], "viewOffset": 2000, "duration": 10000,
                "Media": [{"width": 3840, "height": 2160, "videoCodec": "hevc", "audioCodec": "truehd", "audioChannels": 8}]}, "movie")
            self.assertEqual(info.tag.rating, (8.0, 0, "default", True))
            self.assertEqual(info.art["poster"], "poster")
            self.assertEqual(info.tag.ids, {"imdb": "tt1"})
            self.assertEqual(info.tag.resume, (2.0, 10.0))
            self.assertEqual(len(info.tag.cast), 1)
            self.assertEqual(info.tag.video[0]["width"], 3840)
            self.assertEqual(info.tag.audio[0]["channels"], 8)
            series = module.media_item({"type": "show", "title": "Series", "leafCount": 20,
                                        "viewedLeafCount": 7, "childCount": 2}, "show")
            self.assertEqual(series.properties["TotalEpisodes"], "20")
            self.assertEqual(series.properties["WatchedEpisodes"], "7")
            self.assertEqual(series.properties["UnWatchedEpisodes"], "13")
            self.assertEqual(series.properties["TotalSeasons"], "2")

if __name__ == "__main__": unittest.main()
