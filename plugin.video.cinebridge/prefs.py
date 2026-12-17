"""Lightweight local UI preferences: per-series track memory & recent searches."""
import json
import os

try:
    import xbmc
except ImportError:
    xbmc = None
import xbmcaddon
import xbmcvfs

MAX_SERIES = 200
MAX_SEARCHES = 6

_cached_addon_cls = None
_cached_prefs_path = None
_cache_path = None
_cache_sig = None
_cache_data = None


def _empty():
    return {"series_tracks": {}, "recent_searches": []}


def _prefs_path():
    global _cached_addon_cls, _cached_prefs_path
    addon_cls = xbmcaddon.Addon
    if addon_cls is _cached_addon_cls and _cached_prefs_path:
        return _cached_prefs_path
    profile = xbmcvfs.translatePath(addon_cls().getAddonInfo("profile"))
    os.makedirs(profile, mode=0o700, exist_ok=True)
    path = os.path.join(profile, "ui_prefs.json")
    _cached_addon_cls, _cached_prefs_path = addon_cls, path
    return path


def _load():
    global _cache_path, _cache_sig, _cache_data
    path = _prefs_path()
    try:
        st = os.stat(path)
    except OSError:
        _cache_path, _cache_sig, _cache_data = path, None, _empty()
        return _cache_data
    sig = (st.st_mtime_ns, st.st_size)
    if _cache_path == path and _cache_sig == sig and _cache_data is not None:
        return _cache_data
    try:
        with open(path, "r", encoding="utf-8") as fh:
            data = json.load(fh)
    except (OSError, ValueError) as err:
        if xbmc is not None and hasattr(xbmc, "log"):
            xbmc.log(f"CineBridge ui_prefs read error, resetting: {err!r}", getattr(xbmc, "LOGWARNING", 3))
        data = _empty()
    if not isinstance(data, dict):
        data = _empty()
    data.setdefault("series_tracks", {})
    data.setdefault("recent_searches", [])
    _cache_path, _cache_sig, _cache_data = path, sig, data
    return data


def _save(data):
    global _cache_path, _cache_sig, _cache_data
    path = _prefs_path()
    tmp = path + ".tmp"
    with open(tmp, "w", encoding="utf-8") as fh:
        json.dump(data, fh, ensure_ascii=False)
    os.replace(tmp, path)
    try:
        st = os.stat(path)
        _cache_path, _cache_sig, _cache_data = path, (st.st_mtime_ns, st.st_size), data
    except OSError:
        _cache_path, _cache_sig, _cache_data = None, None, None


def _series_slot(series_key, server=""):
    return f"{server}:{series_key}" if server else str(series_key)


def remember_series_track(series_key, kind, stream=None, off=False, server=""):
    if not series_key or kind not in ("audio", "subtitle"):
        return
    data = _load()
    all_series = data["series_tracks"]
    slot = _series_slot(series_key, server)
    entry = all_series.pop(slot, None)
    if entry is None and server:
        entry = all_series.pop(str(series_key), {})
    elif entry is None:
        entry = {}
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
        all_series[slot] = entry
    while len(all_series) > MAX_SERIES:
        all_series.pop(next(iter(all_series)))
    _save(data)


def match_series_track(series_key, kind, streams, server=""):
    """Return ('off' | stream_id_str | None) matching the saved series preference."""
    if not series_key or kind not in ("audio", "subtitle"):
        return None
    all_series = _load()["series_tracks"]
    slot = _series_slot(series_key, server)
    pref = (all_series.get(slot) or (all_series.get(str(series_key)) if server else None) or {}).get(kind)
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
