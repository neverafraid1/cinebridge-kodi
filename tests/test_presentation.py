import importlib.util
from pathlib import Path
import sys
import types
import unittest
from unittest.mock import patch


with patch.dict(sys.modules, {"i18n": types.SimpleNamespace(tr=str)}):
    path = Path(__file__).resolve().parents[1] / "plugin.video.cinebridge" / "presentation.py"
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
        # Episode with its own score should not duplicate show IMDb/TMDB scores.
        ep = {"Rating": [{"image": "imdb://image.rating", "type": "audience", "value": 7.5}]}
        show = {"Rating": [{"image": "imdb://image.rating", "type": "audience", "value": 8.2},
                           {"image": "rottentomatoes://image.rating.ripe", "type": "critic", "value": 9.6}]}
        self.assertEqual([(r["icon"], r["title"]) for r in ui.badges(ep, show)], [("pb-imdb.png", "7.5")])
        self.assertEqual([(r["icon"], r["title"]) for r in ui.badges({}, show)],
                         [("pb-imdb.png", "8.2"), ("pb-fresh.png", "96%")])
        self.assertEqual(ui.quality({"height": 2160}), ("pb-uhd.png", ""))
        self.assertEqual(ui.media_badges({"videoCodec": "hevc", "audioCodec": "dca", "audioProfile": "ma", "audioChannels": 6}),
                         ("pb-v-hevc.png", "pb-a-dtshdma.png", "pb-ch-51.png"))
        self.assertEqual(ui.media_badges({"videoCodec": "h264", "audioCodec": "truehd", "audioProfile": "atmos", "audioChannels": 8}),
                         ("pb-v-h264.png", "pb-a-atmos.png", "pb-ch-71.png"))
        # Audio tracks preserve original raw track names verbatim (no rewriting/translation).
        self.assertEqual(ui.stream_label({"displayTitle": "粤语 (DCA 5.1)", "codec": "dca", "channels": 6}, "audio"),
                         "粤语 (DCA 5.1)")
        self.assertEqual(ui.stream_label({"displayTitle": "Unknown (EAC3 5.1)", "codec": "eac3", "channels": 6}, "audio"),
                         "Unknown (EAC3 5.1)")
        self.assertEqual(ui.stream_row({"displayTitle": "Unknown (EAC3 5.1)", "codec": "eac3", "channels": 6}, "audio"),
                         ("Unknown (EAC3 5.1)", ""))
        self.assertEqual(ui.stream_row({"title": "次世代公映国配", "displayTitle": "国语 (DCA 5.1)", "codec": "dca", "channels": 6}, "audio"),
                         ("次世代公映国配", "DTS 5.1"))
        self.assertEqual(ui.stream_label({"title": "Simplified", "displayTitle": "简中", "codec": "srt"}, "subtitle"),
                         "简中")
        self.assertEqual(ui.stream_label({"title": "Traditional", "displayTitle": "繁中", "codec": "srt"}, "subtitle"),
                         "繁中")
        self.assertEqual(ui.stream_row({"title": "简体特效字幕[画面内]", "displayTitle": "简中", "codec": "pgs"}, "subtitle"),
                         ("简体特效字幕[画面内]", "PGS"))
        self.assertEqual(ui.stream_row({"title": "简英特效", "displayTitle": "简英双语", "codec": "ass"}, "subtitle"),
                         ("简英特效", "ASS"))
        self.assertEqual(ui.stream_label({"title": "简体中文", "external": True}, "subtitle"),
                         "简体中文 · 外挂")

    def test_full_cast_and_crew(self):
        cast = [{"tag": f"Actor {i}", "tagKey": str(i)} for i in range(189)]
        row = {"Role": cast, "Director": [dict(cast[0], role="Director")], "fullCredits": True}
        merged = ui.people(row, row)
        self.assertEqual(len(merged), 190)
        self.assertEqual(ui.people(row, {})[0]["role"], "导演")
        self.assertEqual(ui.people(row, {})[0]["tag"], "Actor 0")
        self.assertEqual(ui.people(row, {})[1]["role"], "演员")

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

    def test_audio_and_subtitle_edge_cases(self):
        # Plain DTS in German/Mandarin must NOT false-positive as DTS-HD MA ("ma" substring)
        german_dts = {"codec": "dca", "profile": "dts", "channels": 6, "displayTitle": "German (DTS 5.1)", "language": "German"}
        self.assertEqual(ui.media_badges({}, german_dts), ("", "pb-a-dts.png", "pb-ch-51.png"))
        self.assertEqual(ui.stream_row(german_dts, "audio"), ("German (DTS 5.1)", ""))
        # Raw audio track title is shown verbatim without rewriting or codec duplication
        atmos = {"codec": "truehd", "profile": "atmos", "channels": 8, "title": "TrueHD 7.1 Atmos", "displayTitle": "English (TRUEHD 7.1)", "language": "English"}
        self.assertEqual(ui.stream_label(atmos, "audio"), "TrueHD 7.1 Atmos")
        # Short raw title 'def' keeps exact original name and appends technical format on the right
        def_track = {"codec": "eac3", "channels": 6, "title": "def", "displayTitle": "Unknown (EAC3 5.1)"}
        self.assertEqual(ui.stream_row(def_track, "audio"), ("def", "DD+ 5.1"))
        self.assertEqual(ui.stream_label(def_track, "audio"), "def · DD+ 5.1")
        # Subtitle displayTitle with parenthetical script + trailing format
        sub = {"codec": "srt", "external": True, "displayTitle": "Chinese (Simplified) (SRT External)", "language": "Chinese"}
        self.assertEqual(ui.stream_row(sub, "subtitle"), ("简中", "SRT · 外挂"))
        # Series fallback sets series=True
        series_row = {"rating": 8.2, "ratingImage": "imdb://image.rating"}
        ep_badges = ui.badges({"title": "Ep 1"}, series_row)
        self.assertTrue(ep_badges and ep_badges[0]["series"])

    def test_cinema_helpers(self):
        # CJK kinsoku: never start a new line with a comma/period, never split ASCII words/numbers
        sample = "在1997年的香港，特工007与Judi Dench共同化解了一场危机，彻底扭转了局势。"
        wrapped, _ = ui.short_plot(sample, max_units=20, max_lines=5)
        for line in wrapped.split("[CR]"):
            self.assertFalse(line.startswith(("，", "。", ",", ".")), wrapped)
        self.assertIn("1997", wrapped)
        self.assertIn("Judi", wrapped)
        # Remaining time, version labels, monogram initials
        self.assertEqual(ui.remaining_text({"viewOffset": 1800000, "duration": 4320000}), "剩 42 分钟")
        self.assertEqual(ui.remaining_text({"viewOffset": 0, "duration": 4320000}), "")
        self.assertEqual(ui.version_label({"width": 3840, "height": 2160, "dynamicRange": "Dolby Vision", "bitrate": 62400, "videoCodec": "hevc", "container": "mkv"}),
                         "4K  ·  DV  ·  62.4 Mbps  ·  HEVC  ·  MKV")
        self.assertEqual(ui.person_initials("Tom Cruise"), "TC")
        self.assertEqual(ui.person_initials("梁朝伟"), "梁")

    def test_episode_user_rating_preserves_series_badges(self):
        ep = {"title": "E01", "userRating": 9.0}
        show = {"Rating": [
            {"image": "imdb://image.rating", "type": "audience", "value": 8.8},
            {"image": "themoviedb://image.rating", "type": "audience", "value": 8.4},
        ]}
        got = ui.badges(ep, show)
        self.assertEqual([(r["icon"], r["title"], r["series"]) for r in got], [
            ("pb-imdb.png", "8.8", True),
            ("pb-tmdb.png", "8.4", True),
            ("pb-star.png", "9.0", False),
        ])

    def test_dynamic_range_fallback_and_version_selected_info_sheet(self):
        dv_media = {"height": 2160, "streams": [{"streamType": 1, "DOVIPresent": True, "DOVIProfile": 7}]}
        self.assertEqual(ui.dynamic_range(dv_media), "Dolby Vision")
        self.assertEqual(ui.quality(dv_media), ("pb-uhd.png", "pb-dv.png"))
        hdr10p = {"height": 2160, "streams": [{"streamType": 1, "displayTitle": "4K HDR10+ (HEVC Main 10)"}]}
        self.assertEqual(ui.dynamic_range(hdr10p), "HDR10+")
        self.assertEqual(ui.quality(hdr10p), ("pb-uhd.png", "pb-hdrplus.png"))
        hlg = {"height": 2160, "streams": [{"streamType": 1, "colorTrc": "arib-std-b67"}]}
        self.assertEqual(ui.dynamic_range(hlg), "HLG")
        versions = [
            {"id": 10, "width": 1920, "height": 1080, "videoCodec": "h264"},
            {"id": 20, "width": 3840, "height": 2160, "videoCodec": "hevc", "dynamicRange": "Dolby Vision"},
        ]
        sheet = ui.media_info_sheet({"title": "Sample"}, versions=versions, version_id="20")
        self.assertIn("3840 × 2160", sheet)
        self.assertIn("Dolby Vision", sheet)
        self.assertNotIn("1920 × 1080", sheet)

    def test_audio_only_format_and_home_brief_helpers(self):
        # Never leaks videoCodec ("HEVC") into the audio track pill placeholder!
        self.assertEqual(
            ui.audio_only_format({"videoCodec": "hevc", "audioCodec": "dca", "audioProfile": "ma", "audioChannels": 8}),
            "DTS-HD MA",
        )
        self.assertEqual(
            ui.audio_only_format({"videoCodec": "hevc", "audioCodec": "truehd", "audioProfile": "atmos", "audioChannels": 8}),
            "TrueHD Atmos",
        )
        self.assertEqual(
            ui.audio_only_format({"videoCodec": "h264", "audioCodec": "eac3", "audioChannels": 6}),
            "DD+ 5.1",
        )
        row = {
            "Rating": [{"image": "imdb://image.rating", "type": "audience", "value": 8.6}],
            "Media": [{"width": 3840, "height": 2160, "dynamicRange": "Dolby Vision"}],
        }
        self.assertEqual(ui.primary_rating(row), "★ 8.6")
        self.assertEqual(ui.brief_specs(row), ["4K", "DV"])

    def test_version_pill_and_dropdown_row_disambiguation(self):
        v_4k_dv = {"id": "10", "width": 3840, "height": 2160, "videoCodec": "hevc", "dynamicRange": "Dolby Vision", "bitrate": 68400, "container": "mkv"}
        v_1080 = {"id": "11", "width": 1920, "height": 1080, "videoCodec": "h264", "bitrate": 14200, "container": "mp4"}
        self.assertEqual(ui.version_row(v_4k_dv), ("4K  ·  DV  ·  HEVC", "68.4 Mbps · MKV"))
        self.assertEqual(ui.version_row(v_1080), ("1080p  ·  H.264", "14.2 Mbps · MP4"))
        self.assertEqual(ui.version_pill_label(v_4k_dv, [v_4k_dv, v_1080]), "4K · DV")
        self.assertEqual(ui.version_pill_label(v_1080, [v_4k_dv, v_1080]), "1080p · H.264")

        # Two versions with identical resolution + HDR disambiguate cleanly by bitrate, container, or index
        v_web = {"id": "12", "width": 3840, "height": 2160, "videoCodec": "hevc", "dynamicRange": "Dolby Vision", "bitrate": 24100, "container": "mp4"}
        self.assertEqual(ui.version_pill_label(v_4k_dv, [v_4k_dv, v_web]), "4K · DV · 68M")
        self.assertEqual(ui.version_pill_label(v_web, [v_4k_dv, v_web]), "4K · DV · 24M")
        v_c1 = {"id": "21", "width": 1920, "height": 1080, "videoCodec": "hevc", "container": "mkv"}
        v_c2 = {"id": "22", "width": 1920, "height": 1080, "videoCodec": "hevc", "container": "mp4"}
        self.assertEqual(ui.version_pill_label(v_c1, [v_c1, v_c2]), "1080p · HEVC · MKV")
        self.assertEqual(ui.version_pill_label(v_c2, [v_c1, v_c2]), "1080p · HEVC · MP4")
