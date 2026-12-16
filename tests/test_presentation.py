import importlib.util
from pathlib import Path
import sys
import types
import unittest
from unittest.mock import patch


with patch.dict(sys.modules, {"i18n": types.SimpleNamespace(tr=str)}):
    path = Path(__file__).resolve().parents[1] / "plugin.video.plexbridge" / "presentation.py"
    spec = importlib.util.spec_from_file_location("presentation", path)
    ui = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(ui)


class Presentation(unittest.TestCase):
    def test_badges(self):
        row = {"Rating": [{"image": "rottentomatoes://image.rating.ripe", "type": "critic", "value": 8.7},
                          {"image": "rottentomatoes://image.rating.upright", "type": "audience", "value": 8.5},
                          {"image": "imdb://image.rating", "type": "audience", "value": 7.4},
                          {"image": "themoviedb://image.rating", "type": "audience", "value": 7.1}],
               "rating": 8.7, "audienceRating": 8.5, "userRating": 2}
        self.assertEqual([(r["icon"], r["title"]) for r in ui.badges(row, {})],
                         [("pb-fresh.png", "87%"), ("pb-popcorn.png", "85%"),
                          ("pb-imdb.png", "7.4"), ("pb-tmdb.png", "7.1"), ("pb-star.png", "2.0")])
        self.assertEqual(ui.badges({"audienceRating": 6.2}, {})[0]["icon"], "pb-audience.png")
        self.assertEqual(ui.quality({"height": 2160}), ("pb-uhd.png", ""))

    def test_full_cast_and_crew(self):
        cast = [{"tag": "A", "tagKey": str(i)} for i in range(189)]
        row = {"Role": cast, "Director": cast[:1], "fullCredits": True}
        self.assertEqual(len(ui.people(row, row)), 190)
        self.assertEqual(ui.people(row, {})[-1]["role"], "导演")

    def test_stream_index(self):
        streams = [{"streamType": 3, "id": 8, "external": True}, {"streamType": 3, "id": 3}]
        self.assertEqual(ui.track_index(streams, 3, "8"), 1)
        self.assertEqual(ui.track_index(streams, 3, "off"), -1)
        with self.assertRaises(ValueError):
            ui.track_index(streams, 3, "9")

    def test_short_plot_and_visual_width(self):
        self.assertGreater(ui.visual_width("浪客剑心：京都大火篇"), ui.visual_width("2046"))
        plot, clipped = ui.short_plot("简短简介", max_units=54, max_lines=3)
        self.assertFalse(clipped)
        self.assertEqual(plot, "简短简介")
        long_text = "王家卫这部突破性的第二部长片，标志着其标志性迷离风格的首次盛放。" * 5
        plot, clipped = ui.short_plot(long_text, max_units=54, max_lines=3)
        self.assertTrue(clipped)
        self.assertEqual(len(plot.split("[CR]")), 3)
        self.assertTrue(plot.endswith("…"))
