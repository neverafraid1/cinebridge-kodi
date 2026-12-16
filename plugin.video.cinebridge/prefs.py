"""Lightweight local UI preferences: per-series track memory & recent searches."""
import json
import os

import xbmcaddon
import xbmcvfs

MAX_SERIES = 200
MAX_SEARCHES = 6


def _prefs_path():
    profile = xbmcvfs.translatePath(xbmcaddon.Addon().getAddonInfo("profile"))
    os.makedirs(profile, mode=0o700, exist_ok=True)
    return os.path.join(profile, "ui_prefs.json")


def _load():
    path = _prefs_path()
    if not os.path.exists(path):
        return {"series_tracks": {}, "recent_searches": []}
    with open(path, "r", encoding="utf-8") as fh:
        data = json.load(fh)
    if not isinstance(data, dict):
        return {"series_tracks": {}, "recent_searches": []}
    data.setdefault("series_tracks", {})
    data.setdefault("recent_searches", [])
    return data


def _save(data):
    path = _prefs_path()
    tmp = path + ".tmp"
    with open(tmp, "w", encoding="utf-8") as fh:
        json.dump(data, fh, ensure_ascii=False)
    os.replace(tmp, path)


def remember_series_track(series_key, kind, stream=None, off=False):
    if not series_key or kind not in ("audio", "subtitle"):
        return
    data = _load()
    all_series = data["series_tracks"]
    entry = all_series.pop(series_key, {})
    if off:
        entry[kind] = {"off": True}
    elif stream:
        entry[kind] = {
            "title": (stream.get("title") or "").strip(),
            "language": (stream.get("language") or "").strip(),
            "languageCode": (stream.get("languageCode") or "").strip(),
            "displayTitle": (stream.get("displayTitle") or "").strip(),
            "forced": bool(stream.get("forced")),
        }
    else:
        entry.pop(kind, None)
    if entry:
        all_series[series_key] = entry
    while len(all_series) > MAX_SERIES:
        all_series.pop(next(iter(all_series)))
    _save(data)


def match_series_track(series_key, kind, streams):
    """Return ('off' | stream_id_str | None) matching the saved series preference."""
    if not series_key or kind not in ("audio", "subtitle"):
        return None
    pref = _load()["series_tracks"].get(series_key, {}).get(kind)
    if not pref:
        return None
    if pref.get("off"):
        return "off" if kind == "subtitle" else None
    if not streams:
        return None
    want_title = (pref.get("title") or "").lower()
    want_disp = (pref.get("displayTitle") or "").lower()
    want_lang = (pref.get("language") or "").lower()
    want_code = (pref.get("languageCode") or "").lower()
    want_forced = bool(pref.get("forced"))
    best_score, best_id = 0, None
    for s in streams:
        score = 0
        st = (s.get("title") or "").strip().lower()
        sd = (s.get("displayTitle") or "").strip().lower()
        sl = (s.get("language") or "").strip().lower()
        sc = (s.get("languageCode") or "").strip().lower()
        if want_title and st == want_title:
            score += 6
        if want_disp and sd == want_disp:
            score += 4
        if want_code and sc == want_code:
            score += 3
        elif want_lang and sl == want_lang:
            score += 3
        if bool(s.get("forced")) == want_forced:
            score += 1
        if score > best_score and score >= 3:
            best_score, best_id = score, str(s["id"])
    return best_id


def recent_searches():
    return list(_load().get("recent_searches") or [])


def add_recent_search(term):
    term = (term or "").strip()
    if not term:
        return
    data = _load()
    items = [t for t in data.get("recent_searches") or [] if t != term]
    items.insert(0, term)
    data["recent_searches"] = items[:MAX_SEARCHES]
    _save(data)
