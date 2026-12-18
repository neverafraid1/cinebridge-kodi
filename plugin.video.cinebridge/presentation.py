"""Display metadata shared by the full-screen browser and Kodi lists."""
from functools import lru_cache
import unicodedata
from i18n import tr


def identity(person):
    if person.get("tagKey"):
        return "key:" + person["tagKey"]
    if person.get("id"):
        return "id:" + str(person["id"])
    return "name:" + person["tag"]


_DEFAULT_CREW_ROLES = {
    "Director": "director",
    "Writer": "writer",
    "Producer": "producer",
}


def people(row, series):
    result, seen = [], set()
    for field, label in (("Director", "导演"), ("Role", "演员"), ("GuestStar", "客串"),
                         ("Writer", "编剧"), ("Producer", "制片人")):
        for entry in (row, series):
            if field == "Role" and not entry.get("fullCredits") and (row.get("fullCredits") or series.get("fullCredits")) and not any(
                    p.get("tagKey") for p in entry.get(field, [])):
                continue
            for person in entry.get(field, []):
                if not person.get("tag"):
                    continue
                raw_role = (person.get("role") or "").strip()
                if not raw_role or raw_role.lower() == _DEFAULT_CREW_ROLES.get(field):
                    role = tr(label)
                else:
                    role = raw_role
                key = (identity(person), field, role)
                if key not in seen:
                    seen.add(key)
                    result.append(dict(person, role=role, person=key[0] if entry.get("fullCredits") else ""))
    return result


def scores(entry):
    # Plex can send one provider both as a primary field and in Rating[].
    result = {}
    sources = list(entry.get("Rating") or [])
    for name, kind in (("rating", "critic"), ("audienceRating", "audience")):
        if entry.get(name) and (entry.get(name + "Image") or not any(s.get("type") == kind for s in sources)):
            sources.append(dict(type=kind, image=entry.get(name + "Image") or "", value=entry[name]))
    for source in sources:
        value = source.get("value")
        if value is None:
            continue
        url = source.get("image") or ""
        provider = url.partition("://")[0].lower()
        audience = source.get("type") == "audience"
        if provider == "rottentomatoes":
            icon = {"ripe": "fresh", "rotten": "rotten", "upright": "popcorn", "spilled": "spilled"}.get(
                url.rsplit(".", 1)[-1], "popcorn" if audience else "fresh")
            result["audience" if audience else "critic"] = (icon, f"{value * 10:.0f}%")
        elif provider in ("imdb", "themoviedb"):
            result[provider] = ("imdb" if provider == "imdb" else "tmdb", f"{value:.1f}")
        else:
            name = provider or ("audience" if audience else "critic")
            result[name] = ("audience" if audience else "critic", f"{value:.1f}")
    if entry.get("userRating"):
        result["user"] = ("star", f'{entry["userRating"]:.1f}')
    return result


def badges(row, series):
    values = scores(row)
    from_series = False
    own_user = "user" in values
    has_critic = any(k != "user" for k in values)
    if not has_critic and series and series != row:
        series_values = scores(series)
        if series_values:
            user = values.get("user")
            values = dict(series_values)
            if user:
                values["user"] = user
            from_series = True
    return [{"icon": "pb-" + icon + ".png", "title": value, "series": from_series and not (key == "user" and own_user)}
            for key, (icon, value) in values.items()]


def primary_rating(entry):
    if not entry:
        return ""
    vals = scores(entry)
    for key in ("imdb", "themoviedb"):
        if key in vals:
            return f"★ {vals[key][1]}"
    val = entry.get("audienceRating") or entry.get("rating")
    if val:
        return f"★ {float(val):.1f}"
    for key in ("audience", "critic"):
        if key in vals:
            return vals[key][1]
    return ""


def brief_specs(entry):
    media = ((entry or {}).get("Media") or [None])[0]
    if not media:
        return []
    tags = []
    if (media.get("width") or 0) >= 3800 or (media.get("height") or 0) >= 2160:
        tags.append("4K")
    dr = dynamic_range(media)
    if dr:
        tags.append("DV" if dr == "Dolby Vision" else dr)
    return tags


def audio_only_format(media):
    if not media:
        return ""
    acodec_raw = (media.get("audioCodec") or "").lower()
    if not acodec_raw:
        return ""
    profile = (media.get("audioProfile") or "").strip().lower()
    channels = media.get("audioChannels") or 0
    kind = _detect_audio_kind(acodec_raw, profile, "")
    fmt = {
        "atmos": "Atmos", "truehd": "TrueHD", "dtsx": "DTS:X", "dtshdma": "DTS-HD MA",
        "dts": "DTS", "eac3": "DD+", "ac3": "DD", "aac": "AAC",
        "flac": "FLAC", "opus": "Opus", "pcm": "PCM", "lpcm": "PCM",
    }.get(kind, acodec_raw.upper())
    if kind == "atmos" and acodec_raw == "truehd":
        fmt = "TrueHD Atmos"
    elif kind == "atmos" and acodec_raw == "eac3":
        fmt = "DD+ Atmos"
    if kind in ("atmos", "dtshdma", "dtsx"):
        return fmt
    ch_str = "7.1" if channels >= 8 else ("5.1" if channels == 6 else ("2.0" if channels == 2 else ""))
    return " ".join(x for x in (fmt, ch_str) if x)


def dynamic_range(media):
    if not media:
        return ""
    dr = media.get("dynamicRange") or ""
    if dr:
        return dr
    for s in media.get("streams") or []:
        if s.get("streamType") != 1:
            continue
        label = (s.get("displayTitle") or "").lower()
        trc = (s.get("colorTrc") or "").lower()
        if s.get("DOVIPresent") or (s.get("DOVIProfile") or 0) > 0 or "dovi" in label or "dolby vision" in label:
            return "Dolby Vision"
        if "hdr10+" in label:
            return "HDR10+"
        if trc == "arib-std-b67" or "hlg" in label:
            return "HLG"
        if "hdr10" in label:
            return "HDR10"
        if trc == "smpte2084" or "hdr" in label:
            return "HDR"
        return ""
    return ""


def quality(media):
    width, height = media.get("width", 0), media.get("height", 0)
    resolution = ("uhd" if width >= 3800 or height >= 2160 else "fhd" if width >= 1920 or height >= 1080
                  else "hd" if width >= 1280 or height >= 720 else "")
    dynamic = {"Dolby Vision": "dv", "HDR10+": "hdrplus", "HDR10": "hdr10",
               "HDR": "hdr", "HLG": "hlg"}.get(dynamic_range(media), "")
    return tuple("pb-" + value + ".png" if value else "" for value in (resolution, dynamic))


def _detect_audio_kind(acodec_raw, stream_profile, disp_low):
    if "atmos" in stream_profile or "atmos" in disp_low:
        return "atmos"
    if acodec_raw == "truehd":
        return "truehd"
    if acodec_raw in ("dca", "dts"):
        if stream_profile == "x" or "dts:x" in stream_profile or "dts-x" in stream_profile or "dts:x" in disp_low or "dts-x" in disp_low:
            return "dtsx"
        if stream_profile == "ma" or "ma" in stream_profile.split() or "dts-hd" in stream_profile or "dts-hd" in disp_low or "hd ma" in disp_low:
            return "dtshdma"
        return "dts"
    return acodec_raw


def media_badges(media, audio_stream=None):
    vcodec_raw = (media.get("videoCodec") or "").lower()
    vcodec = {"hevc": "v-hevc", "h265": "v-hevc", "h264": "v-h264", "avc": "v-h264",
              "av1": "v-av1", "vp9": "v-vp9"}.get(vcodec_raw, "")
    if audio_stream:
        acodec_raw = (audio_stream.get("codec") or "").lower()
        stream_profile = (audio_stream.get("profile") or "").strip().lower()
        disp_low = (audio_stream.get("displayTitle") or "").lower()
        channels_num = audio_stream.get("channels") or 0
    else:
        acodec_raw = (media.get("audioCodec") or "").lower()
        stream_profile = (media.get("audioProfile") or "").strip().lower()
        disp_low = ""
        channels_num = media.get("audioChannels") or 0
    kind = _detect_audio_kind(acodec_raw, stream_profile, disp_low)
    acodec = {
        "atmos": "a-atmos", "truehd": "a-truehd", "dtsx": "a-dtsx", "dtshdma": "a-dtshdma",
        "dts": "a-dts", "eac3": "a-ddp", "ac3": "a-dd", "aac": "a-aac",
        "flac": "a-flac", "pcm": "a-pcm", "lpcm": "a-pcm", "opus": "a-opus",
    }.get(kind, "")
    channels = "ch-71" if channels_num >= 8 else ("ch-51" if channels_num == 6 else ("ch-20" if channels_num == 2 else ""))
    return tuple("pb-" + v + ".png" if v else "" for v in (vcodec, acodec, channels))


_LANG_NAMES = {
    "english": "英语", "eng": "英语", "en": "英语",
    "chinese": "中文", "chi": "中文", "zho": "中文", "zh": "中文",
    "mandarin": "国语", "cantonese": "粤语",
    "japanese": "日语", "jpn": "日语", "ja": "日语", "日本語": "日语",
    "korean": "韩语", "kor": "韩语", "ko": "韩语", "한국어": "韩语",
    "french": "法语", "fre": "法语", "fra": "法语", "français": "法语",
    "spanish": "西班牙语", "spa": "西班牙语", "español": "西班牙语",
    "german": "德语", "ger": "德语", "deu": "德语", "deutsch": "德语",
    "italian": "意大利语", "ita": "意大利语", "italiano": "意大利语",
    "russian": "俄语", "rus": "俄语", "русский": "俄语",
    "ukrainian": "乌克兰语", "ukr": "乌克兰语", "українська": "乌克兰语",
    "portuguese": "葡萄牙语", "por": "葡萄牙语", "português": "葡萄牙语",
    "thai": "泰语", "tha": "泰语", "ไทย": "泰语",
    "hindi": "印地语", "arabic": "阿拉伯语", "vietnamese": "越南语",
    "polish": "波兰语", "dutch": "荷兰语", "swedish": "瑞典语", "turkish": "土耳其语",
}

_SUB_ALIASES = {
    "simplified": "简中", "simplified chinese": "简中", "chinese (simplified)": "简中",
    "chs": "简中", "sc": "简中", "zh-cn": "简中", "zh-hans": "简中",
    "traditional": "繁中", "traditional chinese": "繁中", "chinese (traditional)": "繁中",
    "cht": "繁中", "tc": "繁中", "zh-tw": "繁中", "zh-hk": "繁中", "zh-hant": "繁中",
    "simplified & english": "简英双语", "chs&eng": "简英双语", "chs/eng": "简英双语",
    "traditional & english": "繁英双语", "cht&eng": "繁英双语", "cht/eng": "繁英双语",
}

_UNKNOWN_TOKENS = {"unknown", "und", "undetermined", "undefined", "none", "n/a", "def", "default", "default track"}


def _is_cjk(text):
    return any("\u4e00" <= ch <= "\u9fff" for ch in text)


def _has_audio_codec(text, stream):
    low = (text or "").lower()
    if not low:
        return False
    codec = (stream.get("codec") or "").lower()
    for token in ("atmos", "truehd", "dts", "dca", "eac3", "dd+", "ddp", "ac3", "dolby", "aac", "flac", "opus", "pcm", "lpcm", "mp3"):
        if token in low:
            return True
    return bool(codec and codec in low)


def _strip_sub_format(disp):
    out = (disp or "").strip()
    while out.endswith(")"):
        idx = out.rfind("(")
        if idx <= 0:
            break
        inner = out[idx + 1:-1].strip().lower()
        words = inner.split()
        if any(w in ("srt", "ass", "ssa", "vtt", "pgs", "vobsub", "subrip", "external", "forced", "sdh", "utf-8", "dvb", "tx3g", "mov_text") for w in words):
            out = out[:idx].strip()
        else:
            break
    return out


def _localize_lang(text):
    s = (text or "").strip()
    if not s:
        return ""
    low = s.lower()
    if low in _UNKNOWN_TOKENS:
        return ""
    if low in _SUB_ALIASES:
        return tr(_SUB_ALIASES[low])
    if low in _LANG_NAMES:
        return tr(_LANG_NAMES[low])
    return s


def _audio_format(stream):
    codec_raw = (stream.get("codec") or "").lower()
    stream_profile = (stream.get("profile") or "").strip().lower()
    disp_low = (stream.get("displayTitle") or "").strip().lower()
    kind = _detect_audio_kind(codec_raw, stream_profile, disp_low)
    fmt = {
        "atmos": "Atmos", "truehd": "TrueHD", "dtsx": "DTS:X", "dtshdma": "DTS-HD MA",
        "dts": "DTS", "eac3": "DD+", "ac3": "DD", "aac": "AAC",
        "flac": "FLAC", "opus": "Opus", "pcm": "PCM", "lpcm": "PCM",
    }.get(kind, codec_raw.upper())
    ch = stream.get("channels") or 0
    ch_str = "7.1" if ch >= 8 else ("5.1" if ch == 6 else ("2.0" if ch == 2 else ""))
    return " ".join(x for x in (fmt, ch_str) if x)


def stream_row(stream, kind):
    """Return (main_label, right_meta) for dropdowns and track pills.

    Audio tracks intentionally preserve the original raw track name verbatim
    (no rewriting, translation, or stripping). Subtitles localize generic
    English names (Simplified -> 简中) while preserving rich custom names.
    """
    if not stream:
        return (tr("关闭") if kind == "subtitle" else tr("默认"), "")
    title = (stream.get("title") or "").strip()
    disp = (stream.get("displayTitle") or "").strip()
    lang = (stream.get("language") or "").strip()
    if kind == "audio":
        main = title or disp or lang or tr("默认")
        fmt = "" if _has_audio_codec(main, stream) else _audio_format(stream)
        return main, fmt
    disp_clean = _strip_sub_format(disp) if not _is_cjk(disp) else disp
    title_low = title.lower()
    if title_low in _SUB_ALIASES:
        main = tr(_SUB_ALIASES[title_low])
    elif title_low in _UNKNOWN_TOKENS or not title:
        main = _localize_lang(disp_clean) or _localize_lang(lang) or tr("未知语言")
    elif title_low in _LANG_NAMES:
        main = tr(_LANG_NAMES[title_low])
    else:
        main = title
    tags = []
    codec = (stream.get("codec") or "").upper()
    if codec:
        tags.append(codec)
    if stream.get("external"):
        tags.append(tr("外挂"))
    if stream.get("forced") and tr("强制") not in main and "forced" not in main.lower():
        tags.append(tr("强制"))
    return main, " · ".join(tags)


def stream_label(stream, kind):
    if not stream:
        return tr("关闭") if kind == "subtitle" else tr("默认")
    main, meta = stream_row(stream, kind)
    if kind == "audio":
        return f"{main} · {meta}" if meta else main
    tags = []
    if stream.get("external"):
        tags.append(tr("外挂"))
    if stream.get("forced") and tr("强制") not in main and "forced" not in main.lower():
        tags.append(tr("强制"))
    return main + (" · " + "/".join(tags) if tags else "")


def track_index(streams, kind, selected):
    if selected == "off" and kind == 3:
        return -1
    tracks = [s for s in streams if s["streamType"] == kind]
    # Kodi appends external subtitle files after embedded tracks.
    tracks.sort(key=lambda s: bool(s.get("external")))
    for index, stream in enumerate(tracks):
        if str(stream["id"]) == selected:
            return index
    raise ValueError("stream changed")


def _char_units(ch):
    return 2.0 if unicodedata.east_asian_width(ch) in ("F", "W") else (1.35 if ch.isupper() else 1.05)


def visual_width(text):
    return sum(_char_units(ch) for ch in text)


_NO_LINE_START = set("，。、！？；：）》】」』”’,.!?;:)]}%~·…")


def _tokenize_plot(text):
    """Split text into atomic visual tokens so ASCII words/numbers never split mid-token."""
    tokens = []
    buf = ""
    for ch in text:
        if ch.isascii() and (ch.isalnum() or ch in ("'", "-", ".", "+", ":")):
            buf += ch
        else:
            if buf:
                tokens.append(buf)
                buf = ""
            tokens.append(ch)
    if buf:
        tokens.append(buf)
    return tokens


@lru_cache(maxsize=256)
def short_plot(text, max_units=56, max_lines=3):
    """Wrap plot text with CJK kinsoku and atomic ASCII tokens to prevent orphans."""
    text = " ".join((text or "").split())
    if not text:
        return "", False
    lines, line, width = [], "", 0.0
    for token in _tokenize_plot(text):
        units = visual_width(token)
        # Allow a single closing/kinsoku punctuation mark to hang slightly on the current line.
        is_kinsoku = len(token) == 1 and token in _NO_LINE_START
        if line and width + units > max_units and not (is_kinsoku and width + units <= max_units + 2.2):
            if len(lines) == max_lines - 1:
                out = line.rstrip(" ，、,;:·-")
                return "[CR]".join(lines + [out + " …"]), True
            lines.append(line.rstrip())
            line, width = "", 0.0
            if token == " ":
                continue
        if not line and token == " ":
            continue
        line += token
        width += units
    return "[CR]".join(lines + [line.rstrip()]), False


def remaining_text(row):
    offset = int((row or {}).get("viewOffset") or 0)
    duration = int((row or {}).get("duration") or 0)
    if offset <= 0 or duration <= offset:
        return ""
    mins = max(1, round((duration - offset) / 60000))
    return tr("剩 {n} 分钟").format(n=mins)


def _version_res(v):
    width, height = v.get("width") or 0, v.get("height") or 0
    if width >= 3800 or height >= 2160:
        return "4K"
    if width >= 1920 or height >= 1080:
        return "1080p"
    if width >= 1280 or height >= 720:
        return "720p"
    return f"{height}p" if height else ""


def _version_codec(v):
    vc = (v.get("videoCodec") or "").lower()
    if not vc:
        return ""
    return {"hevc": "HEVC", "h265": "HEVC", "h264": "H.264", "avc": "H.264", "av1": "AV1", "vp9": "VP9"}.get(vc, vc.upper())


def version_label(v):
    if not v:
        return ""
    parts = []
    res = _version_res(v)
    if res:
        parts.append(res)
    dr = dynamic_range(v)
    if dr:
        parts.append("DV" if dr == "Dolby Vision" else dr)
    bitrate = int(v.get("bitrate") or 0)
    if bitrate >= 1000:
        parts.append(f"{bitrate / 1000:.1f} Mbps")
    elif bitrate > 0:
        parts.append(f"{bitrate} kbps")
    vc = _version_codec(v)
    if vc:
        parts.append(vc)
    cont = (v.get("container") or "").upper()
    if cont:
        parts.append(cont)
    return "  ·  ".join(parts) if parts else f"#{v.get('id', '')}"


def version_row(v):
    """Return (main_label, right_meta) for the anchored Version dropdown."""
    if not v:
        return tr("版本"), ""
    main_parts = []
    res = _version_res(v)
    if res:
        main_parts.append(res)
    dr = dynamic_range(v)
    if dr:
        main_parts.append("DV" if dr == "Dolby Vision" else dr)
    vc = _version_codec(v)
    if vc:
        main_parts.append(vc)
    main = "  ·  ".join(main_parts) if main_parts else f"#{v.get('id', '')}"
    meta_parts = []
    bitrate = int(v.get("bitrate") or 0)
    if bitrate >= 1000:
        meta_parts.append(f"{bitrate / 1000:.1f} Mbps")
    elif bitrate > 0:
        meta_parts.append(f"{bitrate} kbps")
    cont = (v.get("container") or "").upper()
    if cont:
        meta_parts.append(cont)
    return main, " · ".join(meta_parts)


def version_pill_label(v, all_versions=None):
    """Return a concise, disambiguated active-version label for the detail capsule."""
    if not v:
        return tr("版本")

    def _base(ver):
        res = _version_res(ver)
        dr = dynamic_range(ver)
        dr_short = "DV" if dr == "Dolby Vision" else dr
        vc = _version_codec(ver)
        if res and dr_short:
            return f"{res} · {dr_short}"
        if res and vc:
            return f"{res} · {vc}"
        return res or dr_short or vc

    base = _base(v)
    pool = list(all_versions or [])
    if len(pool) > 1:
        idx = next(
            (i + 1 for i, cand in enumerate(pool) if cand is v or (v.get("id") and str(cand.get("id")) == str(v.get("id")))),
            1,
        )
        if not base:
            return f"{tr('版本')} {idx}"
        dups = [cand for cand in pool if _base(cand) == base]
        if len(dups) > 1:
            def _br_tag(ver):
                br = int(ver.get("bitrate") or 0)
                return f"{round(br / 1000)}M" if br >= 1000 else (f"{br}k" if br > 0 else "")
            br_tags = [_br_tag(cand) for cand in dups]
            my_br = _br_tag(v)
            if my_br and all(br_tags) and len(set(br_tags)) == len(dups):
                return f"{base} · {my_br}"
            conts = [(cand.get("container") or "").upper() for cand in dups]
            my_cont = (v.get("container") or "").upper()
            if my_cont and all(conts) and len(set(conts)) == len(dups):
                return f"{base} · {my_cont}"
            return f"{base} #{idx}"
    return base or tr("版本")


def media_info_sheet(row, versions=None, version_id=None):
    """Compose a concise multi-line technical specification sheet for the info modal."""
    lines = []
    vs = list(versions or row.get("Media") or [])
    if vs:
        v = next((x for x in vs if version_id and str(x.get("id")) == str(version_id)), None) or vs[0]
        vparts = []
        if v.get("width") and v.get("height"):
            vparts.append(f"{v['width']} × {v['height']}")
        dr = dynamic_range(v)
        if dr:
            vparts.append(dr)
        vc = (v.get("videoCodec") or "").upper()
        if vc:
            vparts.append({"H265": "HEVC", "H264": "H.264"}.get(vc, vc))
        br = int(v.get("bitrate") or 0)
        if br >= 1000:
            vparts.append(f"{br / 1000:.1f} Mbps")
        elif br > 0:
            vparts.append(f"{br} kbps")
        if v.get("container"):
            vparts.append(v["container"].upper())
        if vparts:
            lines.append(tr("视频") + "   " + "  ·  ".join(vparts))
        streams = v.get("streams") or []
        audios = [s for s in streams if s.get("streamType") == 2]
        subs = [s for s in streams if s.get("streamType") == 3]
        if audios:
            names = [stream_label(s, "audio") for s in audios[:6]]
            if len(audios) > 6:
                names.append(f"+{len(audios) - 6}")
            lines.append(tr("音轨") + "   " + "  /  ".join(names))
        if subs:
            names = []
            for s in subs[:8]:
                m, meta = stream_row(s, "subtitle")
                names.append(f"{m} ({meta})" if meta else m)
            if len(subs) > 8:
                names.append(f"+{len(subs) - 8}")
            lines.append(tr("字幕") + "   " + "  /  ".join(names))
        if len(vs) > 1:
            lines.append(tr("选择版本") + f"   {len(vs)} × " + " / ".join(version_label(x) for x in vs[:3]))
    if row.get("studio"):
        lines.append(row["studio"])
    return "\n\n".join(lines) if lines else tr("暂无内容")


def person_initials(name):
    s = (name or "").strip()
    if not s:
        return "?"
    if _is_cjk(s):
        return s[0]
    parts = [p for p in s.split() if p]
    if len(parts) >= 2:
        return (parts[0][0] + parts[-1][0]).upper()
    return s[:2].upper()
