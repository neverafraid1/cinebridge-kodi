import importlib.util
import json
from pathlib import Path
import sys
import types
import unittest
from unittest.mock import Mock, patch


ADDON_ROOT = Path(__file__).resolve().parents[1] / "plugin.video.cinebridge"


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
    def __init__(self):
        self.cast, self.ids, self.resume, self.rating, self.video, self.audio = [], {}, None, None, [], []
        self.title, self.plot, self.media_type, self.duration = "", "", "", 0
    def __getattr__(self, name):
        if name.startswith("set"): return lambda *args: None
        raise AttributeError(name)
    def setTitle(self, v): self.title = v
    def setPlot(self, v): self.plot = v
    def setMediaType(self, v): self.media_type = v
    def setDuration(self, v): self.duration = v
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
    def notification(self, *args): pass


def _load_playback(modules):
    spec = importlib.util.spec_from_file_location("playback_under_test", ADDON_ROOT / "playback.py")
    module = importlib.util.module_from_spec(spec)
    with patch.dict(sys.modules, modules):
        spec.loader.exec_module(module)
    return module


class PlaybackUI(unittest.TestCase):
    def test_single_version_no_resume_needs_one_request(self):
        played = []
        props = {}
        window = types.SimpleNamespace(
            getProperty=lambda k: props.get(k, ""),
            setProperty=lambda k, v: props.__setitem__(k, v),
            clearProperty=lambda k: props.pop(k, None),
        )
        call = Mock(return_value={"status": "prepared", "id": "a" * 32, "url": "http://127.0.0.1/x"})
        player = types.SimpleNamespace(play=lambda url, item: played.append((url, item)))
        modules = {
            "xbmc": types.SimpleNamespace(Player=lambda: player),
            "xbmcgui": types.SimpleNamespace(ListItem=Item, Dialog=Mock(return_value=Dialog()), Window=lambda _: window),
            "xbmcaddon": types.SimpleNamespace(Addon=Addon),
            "bridge": types.SimpleNamespace(call=call),
            "i18n": types.SimpleNamespace(tr=lambda text: text),
        }
        with patch.dict(sys.modules, modules):
            mod = _load_playback(modules)
            ok = mod.play_item("a", "1", resume=False)
        self.assertTrue(ok)
        call.assert_called_once_with("play_prepare", "a", "1", timeout=20)
        modules["xbmcgui"].Dialog.assert_not_called()
        self.assertEqual(len(played), 1)
        self.assertEqual(played[0][0], "http://127.0.0.1/x")
        self.assertEqual(played[0][1].properties["StartOffset"], "0")

    def test_cancel_resume_does_not_start_playback(self):
        actions, played = [], []
        def call(action, *args, **kwargs):
            actions.append(action)
            return {"status": "play_details", "details": {"viewOffset": 90000, "versions": [{"id": 8}]}}
        class CancelDialog(Dialog):
            def select(self, *args): return -1
        player = types.SimpleNamespace(play=lambda url, item: played.append((url, item)))
        modules = {
            "xbmc": types.SimpleNamespace(Player=lambda: player),
            "i18n": types.SimpleNamespace(tr=lambda text: text),
            "bridge": types.SimpleNamespace(call=call),
            "xbmcaddon": types.SimpleNamespace(Addon=Addon),
            "xbmcgui": types.SimpleNamespace(ListItem=Item, Dialog=CancelDialog, Window=lambda _: Mock()),
        }
        with patch.dict(sys.modules, modules):
            mod = _load_playback(modules)
            ok = mod.play_item("a", "1", resume="ask")
        self.assertFalse(ok)
        self.assertEqual(actions, ["play_prepare"])
        self.assertEqual(played, [])

    def test_direct_play_sets_start_offset_resume_subtitles_and_metadata(self):
        played = []
        props = {}
        window = types.SimpleNamespace(
            getProperty=lambda k: props.get(k, ""),
            setProperty=lambda k, v: props.__setitem__(k, v),
            clearProperty=lambda k: props.pop(k, None),
        )
        def call(action, *args, **kwargs):
            if len(args) == 2:
                return {"status": "play_details", "details": {"viewOffset": 1000, "versions": [{"id": 8}]}}
            return {
                "status": "prepared",
                "id": "b" * 32,
                "url": "http://127.0.0.1/x",
                "offset": 3000,
                "duration": 60000,
                "subtitles": ["http://127.0.0.1/sub.srt"],
                "markers": [{"type": "intro", "startMs": 1000, "endMs": 5000}],
            }
        player = types.SimpleNamespace(play=lambda url, item: played.append((url, item)))
        modules = {
            "xbmc": types.SimpleNamespace(Player=lambda: player),
            "i18n": types.SimpleNamespace(tr=lambda text: text),
            "bridge": types.SimpleNamespace(call=call),
            "xbmcaddon": types.SimpleNamespace(Addon=Addon),
            "xbmcgui": types.SimpleNamespace(ListItem=Item, Dialog=Dialog, Window=lambda _: window),
        }
        row = {
            "type": "movie",
            "title": "Sample",
            "summary": "Plot",
            "rating": 8.0,
            "duration": 60000,
            "thumb": "poster",
            "art": "background",
        }
        with patch.dict(sys.modules, modules):
            mod = _load_playback(modules)
            ok = mod.play_item("a", "1", row=row, resume="ask")
        self.assertTrue(ok)
        url, item = played[0]
        self.assertEqual(url, "http://127.0.0.1/x")
        self.assertEqual(item.path, "http://127.0.0.1/x")
        self.assertEqual(item.properties["StartOffset"], "3.000")
        self.assertEqual(item.tag.resume, (3.0, 60.0))
        self.assertEqual(item.subtitles, ["http://127.0.0.1/sub.srt"])
        self.assertEqual(item.tag.title, "Sample")
        self.assertEqual(item.tag.plot, "Plot")
        self.assertEqual(item.art["poster"], "poster")
        self.assertEqual(item.art["fanart"], "background")
        meta = json.loads(props["pb.playback_meta"])
        self.assertEqual(meta["session"], "b" * 32)
        self.assertEqual(meta["markers"][0]["type"], "intro")

    def test_explicit_tracks_stage_pb_tracks(self):
        played = []
        props = {}
        window = types.SimpleNamespace(
            getProperty=lambda k: props.get(k, ""),
            setProperty=lambda k, v: props.__setitem__(k, v),
            clearProperty=lambda k: props.pop(k, None),
        )
        call = Mock(return_value={
            "status": "prepared",
            "id": "c" * 32,
            "url": "http://127.0.0.1/y",
            "streams": [
                {"id": "10", "streamType": 2},
                {"id": "11", "streamType": 2},
                {"id": "20", "streamType": 3},
            ],
        })
        player = types.SimpleNamespace(play=lambda url, item: played.append((url, item)))
        sys_path = str(ADDON_ROOT)
        modules = {
            "xbmc": types.SimpleNamespace(Player=lambda: player),
            "i18n": types.SimpleNamespace(tr=lambda text: text),
            "bridge": types.SimpleNamespace(call=call),
            "xbmcaddon": types.SimpleNamespace(Addon=Addon),
            "xbmcgui": types.SimpleNamespace(ListItem=Item, Dialog=Dialog, Window=lambda _: window),
        }
        with patch.dict(sys.modules, modules), patch.object(sys, "path", [sys_path] + sys.path):
            mod = _load_playback(modules)
            ok = mod.play_item("a", "1", version="99", tracks={"audio": "11", "subtitle": "off"}, resume=False)
        self.assertTrue(ok)
        self.assertEqual(json.loads(props["pb.tracks"]), {"audio": 1, "subtitle": -1, "session": "c" * 32})

    def test_non_interactive_prepare_returns_choose_version_without_native_dialog(self):
        class ForbiddenDialog:
            def select(self, *args, **kwargs):
                raise AssertionError("Native Dialog.select must not be called when interactive=False")

            def ok(self, *args, **kwargs):
                raise AssertionError("Native Dialog.ok must not be called when interactive=False")

        calls = []

        def call(action, *args, **kwargs):
            calls.append((action, args))
            if args[1] == "empty_key":
                return {"status": "play_details", "details": {"versions": []}}
            return {
                "status": "play_details",
                "details": {
                    "viewOffset": 5000,
                    "grandparentRatingKey": "s10",
                    "versions": [{"id": 11, "width": 3840}, {"id": 12, "width": 1920}],
                },
            }

        modules = {
            "xbmc": types.SimpleNamespace(Player=lambda: None),
            "i18n": types.SimpleNamespace(tr=lambda text: text),
            "bridge": types.SimpleNamespace(call=call),
            "xbmcaddon": types.SimpleNamespace(Addon=Addon),
            "xbmcgui": types.SimpleNamespace(ListItem=Item, Dialog=ForbiddenDialog, Window=lambda _: None),
        }
        with patch.dict(sys.modules, modules):
            mod = _load_playback(modules)
            outcome = mod.prepare_playback("srv", "multi_key", resume=True, interactive=False)
            self.assertEqual(outcome[0], "choose_version")
            self.assertEqual(outcome[2], "s10")
            self.assertEqual(len(outcome[1]["versions"]), 2)
            with self.assertRaises(mod.RequestError):
                mod.prepare_playback("srv", "empty_key", resume=True, interactive=False)

    def test_overlay_forwards_hardware_play_and_stop_keys(self):
        builtins = []
        closed = []

        class FakeWindowXMLDialog:
            def __init__(self, *args, **kwargs):
                pass

            def close(self):
                closed.append(True)

        modules = {
            "xbmc": types.SimpleNamespace(executebuiltin=lambda cmd: builtins.append(cmd)),
            "xbmcaddon": types.SimpleNamespace(Addon=Addon),
            "xbmcgui": types.SimpleNamespace(WindowXMLDialog=FakeWindowXMLDialog),
            "xbmcvfs": types.SimpleNamespace(translatePath=lambda p: p),
            "i18n": types.SimpleNamespace(tr=lambda text: text),
            "playback": types.SimpleNamespace(),
        }
        overlay_path = ADDON_ROOT / "overlay.py"
        spec = importlib.util.spec_from_file_location("cinebridge_test_overlay", overlay_path)
        ov_mod = importlib.util.module_from_spec(spec)
        with patch.dict(sys.modules, modules):
            spec.loader.exec_module(ov_mod)
            dlg = ov_mod.PlaybackOverlay("CineBridgeOverlay.xml", "/tmp", "Default", "1080i")
            dlg.onAction(types.SimpleNamespace(getId=lambda: 79))
            self.assertEqual(dlg.action_taken, "dismiss")
            self.assertEqual(builtins[-1], "Action(PlayPause)")

            dlg2 = ov_mod.PlaybackOverlay("CineBridgeOverlay.xml", "/tmp", "Default", "1080i")
            dlg2.onAction(types.SimpleNamespace(getId=lambda: 13))
            self.assertEqual(dlg2.action_taken, "dismiss")
            self.assertEqual(builtins[-1], "Action(Stop)")
            self.assertEqual(len(closed), 2)


if __name__ == "__main__":
    unittest.main()
