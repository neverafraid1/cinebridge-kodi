import importlib.util
import json
from pathlib import Path
import sys
import types
import unittest
from urllib.parse import parse_qs, urlparse
from unittest.mock import patch


class KodiNavigation(unittest.TestCase):
    def test_show_seasons_episodes_and_pagination(self):
        items = []
        ends = []
        requests = []
        responses = [
            {"status": "sections", "name": "Server", "server": "a", "sections": [{"key": "1", "title": "Shows", "type": "show"}]},
            {"status": "page", "server": "a", "page": {"items": [{"ratingKey": "10", "type": "show", "title": "Series"}], "next": 1, "size": 1}},
            {"status": "page", "server": "a", "page": {"items": [{"ratingKey": "11", "type": "season", "title": "Specials", "index": 0}]}},
            {"status": "page", "server": "a", "page": {"items": [{"ratingKey": "12", "type": "episode", "title": "Episode", "index": 1}]}},
        ]
        class ListItem:
            def __init__(self, label): self.label = label
            def getVideoInfoTag(self): return types.SimpleNamespace(**{name: lambda *args: None for name in ("setTitle", "setPlot", "setMediaType", "setSeason", "setEpisode", "setTvShowTitle")})
            def setProperty(self, *args): pass
            def addContextMenuItems(self, *args): pass
            def setArt(self, *args): pass
        class Addon:
            def getAddonInfo(self, key): return {"name": "test", "path": "/tmp", "profile": "/tmp"}[key]
        class Dialog:
            def notification(self, *args): pass
            def input(self, *args, **kwargs): return "中文 & film"
            def select(self, *args): return 2
        modules = {
            "xbmc": types.SimpleNamespace(),
            "i18n": types.SimpleNamespace(tr=lambda text: text),
                   "bridge": types.SimpleNamespace(),
            "xbmcaddon": types.SimpleNamespace(Addon=Addon),
            "xbmcgui": types.SimpleNamespace(ListItem=ListItem, Dialog=Dialog),
            "xbmcplugin": types.SimpleNamespace(addDirectoryItem=lambda h, url, item, isFolder: items.append((url, item.label, isFolder)),
                setPluginCategory=lambda *args: None, setContent=lambda *args: None,
                endOfDirectory=lambda *args, **kwargs: ends.append(kwargs)),
            "xbmcvfs": types.SimpleNamespace(translatePath=lambda x: x),
        }
        addon = Path(__file__).resolve().parents[1] / "plugin.video.cinebridge" / "default.py"
        def run(query, response):
            items.clear()
            result = types.SimpleNamespace(stdout=json.dumps(response).encode())
            class Conn:
                def __enter__(self): return self
                def __exit__(self, *args): pass
                def settimeout(self, value): pass
                def makefile(self, mode):
                    import io
                    return io.BytesIO(result.stdout + b"\n")
            modules["bridge"].connect = lambda *args: Conn()
            modules["bridge"].call = lambda *args, **kwargs: requests.append(args) or response
            with patch.dict(sys.modules, modules), patch.object(sys, "argv", ["plugin://test", "1", query]):
                spec = importlib.util.spec_from_file_location("addon_under_test", addon)
                spec.loader.exec_module(importlib.util.module_from_spec(spec))
            self.assertFalse(ends[-1]["updateListing"])
            return list(items)
        current = run("?action=select&server=a", responses[0])
        hubs = [item for item in current if parse_qs(urlparse(item[0]).query).get("action") == ["hub"]]
        self.assertEqual(len(hubs), 2)
        section = next(item for item in current if parse_qs(urlparse(item[0]).query).get("action") == ["page"])
        playlist_link = next(item for item in current if parse_qs(urlparse(item[0]).query).get("action") == ["playlists"])
        self.assertTrue(section[2])
        playlist_rows = run("?" + urlparse(playlist_link[0]).query, {"status": "playlists", "server": "a", "page": {
            "items": [{"ratingKey": "50", "type": "playlist", "playlistType": "video", "title": "List", "composite": "poster"}]}})
        self.assertTrue(playlist_rows[0][2])
        self.assertEqual(parse_qs(urlparse(playlist_rows[0][0]).query)["kind"], ["items"])
        playlist_items = run("?" + urlparse(playlist_rows[0][0]).query, {"status": "playlists", "server": "a", "page": {
            "items": [{"ratingKey": "51", "type": "episode", "title": "Episode", "index": 1}]}})
        self.assertFalse(playlist_items[0][2])
        self.assertEqual(parse_qs(urlparse(playlist_items[0][0]).query)["action"], ["play"])
        playlist_queue = next(item for item in playlist_items if parse_qs(urlparse(item[0]).query).get("action") == ["queue_play"])
        self.assertFalse(playlist_queue[2])
        self.assertEqual(parse_qs(urlparse(playlist_queue[0]).query)["source"], ["playlist"])
        mixed = run("?" + urlparse(hubs[0][0]).query, {"status": "hub", "server": "a", "page": {
            "items": [{"ratingKey": "20", "type": "movie", "title": "Movie"},
                      {"ratingKey": "21", "type": "season", "title": "Season", "parentTitle": "Series"},
                      {"ratingKey": "22", "type": "episode", "title": "Episode", "index": 1, "parentIndex": 2, "grandparentTitle": "Series"}],
            "next": 3, "size": 3}})
        self.assertEqual([parse_qs(urlparse(item[0]).query)["action"][0] for item in mixed[:4]], ["play", "page", "play", "hub"])
        self.assertEqual([item[2] for item in mixed[:3]], [False, True, False])
        self.assertEqual([item[1] for item in mixed[1:3]], ["Series · Season", "Series · S02E01 · Episode"])
        search = run("?action=search_all&server=a", {"status": "hub", "server": "a", "page": {
            "items": [{"ratingKey": "20", "type": "movie", "title": "Movie"}], "next": 1, "size": 1}})
        self.assertEqual(requests[-1], ("hub", "a", "search", "0", "50", "中文 & film"))
        self.assertEqual(parse_qs(urlparse(search[1][0]).query)["search"], ["中文 & film"])
        current = run("?" + urlparse(section[0]).query, responses[1])
        self.assertEqual(parse_qs(urlparse(current[0][0]).query)["kind"], ["season"])
        self.assertEqual(parse_qs(urlparse(current[1][0]).query)["start"], ["1"])
        collection_link = next(item for item in current if parse_qs(urlparse(item[0]).query).get("action") == ["collections"])
        genres_link = next(item for item in current if parse_qs(urlparse(item[0]).query).get("action") == ["genres"])
        genres = run("?" + urlparse(genres_link[0]).query, {"status": "genres", "server": "a", "page": {
            "items": [{"ratingKey": "5", "type": "genre", "title": "Drama"}]}})
        selected_genre = parse_qs(urlparse(genres[1][0]).query)
        self.assertEqual(selected_genre["genre"], ["5"])
        filtered = run("?" + urlparse(genres[1][0]).query, {"status": "page", "server": "a", "page": {
            "items": [{"ratingKey": "10", "type": "show", "title": "Series"}], "next": 1, "size": 1}})
        self.assertEqual(requests[-1][-1], "5")
        self.assertEqual(parse_qs(urlparse(filtered[1][0]).query)["genre"], ["5"])
        run("?action=filter&server=a&kind=show&key=1&start=0&size=50&genre=5", responses[1])
        self.assertEqual(requests[-1][-2:], ("watched", "5"))
        collection_rows = run("?" + urlparse(collection_link[0]).query, {"status": "collections", "server": "a", "page": {
            "items": [{"ratingKey": "40", "type": "collection", "title": "Set", "thumb": "poster"}]}})
        self.assertTrue(collection_rows[0][2])
        self.assertEqual(parse_qs(urlparse(collection_rows[0][0]).query)["kind"], ["items"])
        collection_items = run("?" + urlparse(collection_rows[0][0]).query, {"status": "collections", "server": "a", "page": {
            "items": [{"ratingKey": "41", "type": "movie", "title": "Movie"}]}})
        self.assertFalse(collection_items[0][2])
        self.assertEqual(parse_qs(urlparse(collection_items[0][0]).query)["action"], ["play"])
        show_url, next_url = current[0][0], current[1][0]
        next_page = run("?" + urlparse(next_url).query, {"status": "page", "server": "a", "page": {
            "items": [{"ratingKey": "30", "type": "show", "title": "Another"}], "next": 2, "size": 1}})
        previous = parse_qs(urlparse(next_page[1][0]).query)
        self.assertEqual(previous["start"], ["0"])
        self.assertEqual(previous["size"], ["50"])
        self.assertEqual(parse_qs(urlparse(next_page[2][0]).query)["history"], ["0:50,1:1"])
        current = run("?" + urlparse(show_url).query, responses[2])
        self.assertEqual(parse_qs(urlparse(current[0][0]).query)["kind"], ["episode"])
        current = run("?" + urlparse(current[0][0]).query, responses[3])
        self.assertEqual(current[0][1], "01  Episode")
        self.assertFalse(current[0][2])
        season_queue = next(item for item in current if parse_qs(urlparse(item[0]).query).get("action") == ["queue_play"])
        self.assertFalse(season_queue[2])
        self.assertEqual(parse_qs(urlparse(season_queue[0]).query)["source"], ["season"])

if __name__ == "__main__": unittest.main()
