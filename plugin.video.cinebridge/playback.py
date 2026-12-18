"""Direct playback preparation, play queue, Plex PIN auth, and sync settings."""
import json
import select
import time

import xbmc
import xbmcaddon
import xbmcgui

import bridge
from i18n import tr


QUEUE_PROPERTY = "pb.play_queue"


class RequestError(Exception):
    """User-facing backend or playback preparation error."""


def _addon_title():
    try:
        return xbmcaddon.Addon().getAddonInfo("name") or "CineBridge"
    except (AttributeError, RuntimeError):
        return "CineBridge"


def _log_warn(msg):
    fn = getattr(xbmc, "log", None)
    if fn is None:
        return
    redact = getattr(bridge, "redact_sensitive", None)
    safe = redact(msg) if callable(redact) else str(msg)
    fn(f"CineBridge: {safe}", getattr(xbmc, "LOGWARNING", 3))


def fetch(action, *args, timeout=20):
    result = bridge.call(action, *args, timeout=timeout)
    status = result.get("status")
    if status == "storage_error":
        raise RequestError(tr("本机存储读写失败。"))
    if status == "overloaded":
        raise RequestError(tr("后端繁忙，请稍后重试。"))
    if status == "reauth":
        raise RequestError(tr("登录已失效，请重新登录。"))
    return result


def link_plex(title=None):
    """Run Plex PIN device-link flow with a cancellable progress dialog."""
    heading = title or _addon_title()
    monitor = xbmc.Monitor()
    progress = xbmcgui.DialogProgress()
    progress.create(heading, tr("正在获取 Plex 授权码…"))
    client = None
    try:
        client = bridge.connect("link")
        pending = b""
        code = None
        ttl = 1
        start = time.monotonic()
        while not monitor.abortRequested() and not progress.iscanceled():
            if select.select([client], [], [], 0.25)[0]:
                chunk = client.recv(4096)
                if not chunk:
                    return "link_error"
                pending += chunk
                while b"\n" in pending:
                    line, pending = pending.split(b"\n", 1)
                    event = json.loads(line)
                    if "status" in event:
                        return event["status"]
                    code, ttl = event["code"], event["seconds"]
                    start = time.monotonic()
            if code:
                elapsed = int(time.monotonic() - start)
                progress.update(
                    min(100, elapsed * 100 // max(1, ttl)),
                    tr("请用手机打开 plex.tv/link[CR]输入授权码    [B]{code}[/B]").format(code=code),
                )
    finally:
        progress.close()
        if client:
            client.close()
    return None


def run_sync_settings_dialog(title=None):
    """Native Kodi dialog for Add-on Settings -> Sync scope action."""
    heading = title or _addon_title()
    dialog = xbmcgui.Dialog()
    options = fetch("sync_options")
    if options.get("status") == "login":
        dialog.ok(heading, tr("请先登录并选择服务器。"))
        return False
    if options.get("status") != "sync_options":
        dialog.ok(heading, tr("无法读取同步设置，请检查连接。"))
        return False
    libraries = options.get("sections") or []
    selected = options["selected"]
    current = 0 if selected is None else (1 if selected else 2)
    modes = [tr("全部媒体库（包括以后新增的库）"), tr("指定媒体库"), tr("仅在线浏览")]
    choice = dialog.select(options["name"] + " · " + tr("同步范围"), modes, preselect=current)
    if choice < 0:
        return False
    keys = []
    if choice == 1:
        labels = [
            lib["title"] + " · " + (tr("电影") if lib["type"] == "movie" else tr("剧集"))
            for lib in libraries
        ]
        labels = [
            label + " #" + lib["key"] if labels.count(label) > 1 else label
            for label, lib in zip(labels, libraries)
        ]
        initial = [i for i, lib in enumerate(libraries) if selected is None or lib["key"] in selected]
        result = dialog.multiselect(tr("选择要同步的媒体库"), labels, preselect=initial)
        if result is None:
            return False
        if not result:
            dialog.ok(heading, tr("请至少选择一个库，或使用仅在线浏览。"))
            return False
        keys = [libraries[i]["key"] for i in result]
    status = fetch("sync_save", options["revision"], ("all", "selected", "none")[choice], *keys)["status"]
    if status != "ok":
        dialog.ok(heading, tr("未保存，请重新打开同步设置。"))
        return False
    dialog.notification(heading, tr("同步范围已保存。"))
    return True


def _apply_row_metadata(item, row):
    if not row:
        return
    info = item.getVideoInfoTag()
    kind = row.get("type")
    if row.get("title"):
        info.setTitle(row["title"])
    if row.get("summary"):
        info.setPlot(row["summary"])
    if kind in ("movie", "show", "season", "episode"):
        info.setMediaType({"movie": "movie", "show": "tvshow", "season": "season", "episode": "episode"}[kind])
    for source, target in (
        ("year", "setYear"),
        ("viewCount", "setPlaycount"),
        ("originalTitle", "setOriginalTitle"),
        ("contentRating", "setMpaa"),
        ("tagline", "setTagLine"),
        ("originallyAvailableAt", "setPremiered"),
        ("grandparentTitle", "setTvShowTitle"),
        ("parentIndex", "setSeason"),
    ):
        if row.get(source) is not None:
            getattr(info, target)(row[source])
    if "index" in row and kind in ("season", "episode"):
        (info.setEpisode if kind == "episode" else info.setSeason)(row["index"])
    if row.get("duration"):
        info.setDuration(int(row["duration"]) // 1000)
    if row.get("rating"):
        info.setRating(float(row["rating"]), 0, "default", True)
    for source, target in (("Genre", "setGenres"), ("Director", "setDirectors"), ("Writer", "setWriters")):
        values = [entry["tag"] for entry in (row.get(source) or []) if entry.get("tag")]
        if values:
            getattr(info, target)(values)
    art = {}
    poster = row.get("thumb") or row.get("parentThumb") or row.get("grandparentThumb")
    if poster:
        art["thumb"] = poster
        art["poster"] = poster
    fanart = row.get("art") or row.get("parentArt") or row.get("grandparentArt")
    if fanart:
        art["fanart"] = fanart
    if art:
        item.setArt(art)


def build_list_item(result, row=None, resume=False, is_trailer=False):
    label = ""
    if row:
        if row.get("type") == "episode" and "parentIndex" in row and "index" in row:
            label = f"S{row['parentIndex']:02d}E{row['index']:02d}   {row.get('title', '')}"
        else:
            label = row.get("title") or ""
    item = xbmcgui.ListItem(label=label, path=result["url"])
    item.setProperty("IsPlayable", "true")
    _apply_row_metadata(item, row)
    if not (row or {}).get("duration") and result.get("duration") and not is_trailer:
        item.getVideoInfoTag().setDuration(int(result["duration"]) // 1000)
    if result.get("subtitles"):
        item.setSubtitles(result["subtitles"])
    resume_ms = max(0, int(result.get("offset", 0))) if (resume and not is_trailer) else 0
    if resume_ms > 0:
        duration_ms = max(resume_ms, int(result.get("duration", 0)))
        resume_sec = resume_ms / 1000.0
        item.setProperty("StartOffset", f"{resume_sec:.3f}")
        if duration_ms:
            item.getVideoInfoTag().setResumePoint(resume_sec, duration_ms / 1000.0)
    else:
        item.setProperty("StartOffset", "0")
    return item


def _stage_sticky_tracks(result, series_key, server):
    if not series_key:
        return
    streams = result.get("streams") or []
    if not streams:
        return
    import prefs
    from presentation import track_index

    audios = [s for s in streams if s.get("streamType") == 2]
    subs = [s for s in streams if s.get("streamType") == 3]
    choices = {}
    sticky_a = prefs.match_series_track(series_key, "audio", audios, server=server)
    if sticky_a:
        try:
            choices["audio"] = track_index(streams, 2, sticky_a)
        except ValueError:
            pass
    sticky_s = prefs.match_series_track(series_key, "subtitle", subs, server=server)
    if sticky_s:
        try:
            choices["subtitle"] = track_index(streams, 3, sticky_s)
        except ValueError:
            pass
    if choices:
        xbmcgui.Window(10000).setProperty("pb.tracks", json.dumps(dict(choices, session=result["id"])))


def stage_playback_state(result, server="", is_trailer=False, explicit_tracks=None, series_key=""):
    sid = result.get("id")
    window = xbmcgui.Window(10000)
    if sid and (is_trailer or result.get("markers") or result.get("nextEpisode")):
        meta = {"session": sid, "server": server, "is_trailer": is_trailer}
        if not is_trailer:
            if result.get("markers"):
                meta["markers"] = result["markers"]
            if result.get("nextEpisode"):
                meta["nextEpisode"] = result["nextEpisode"]
        window.setProperty("pb.playback_meta", json.dumps(meta))
    if explicit_tracks:
        from presentation import track_index
        try:
            choices = {
                name: track_index(result.get("streams") or [], typ, explicit_tracks[name])
                for name, typ in (("audio", 2), ("subtitle", 3))
                if name in explicit_tracks
            }
        except ValueError:
            raise RequestError(tr("音轨或字幕已变化"))
        if choices:
            window.setProperty("pb.tracks", json.dumps(dict(choices, session=result["id"])))
    elif not is_trailer:
        _stage_sticky_tracks(result, series_key, server)


def prepare_playback(
    server,
    key,
    row=None,
    resume="ask",
    version=None,
    tracks=None,
    series_key="",
    is_trailer=False,
    queued=False,
    title=None,
    interactive=True,
):
    """Call backend play_prepare and resolve version/resume prompts.

    Returns (result, should_resume, explicit_tracks, resolved_series_key) or None on cancel.
    When interactive=False and multiple versions require user choice, returns
    ("choose_version", info_dict, resolved_series_key) so the caller can show a custom UI modal.
    """
    heading = title or _addon_title()
    resolved_series = series_key or ((row or {}).get("grandparentRatingKey") or "")
    if is_trailer:
        result = fetch("play_prepare", server, key)
        if result.get("status") == "play_details":
            versions = (result.get("details") or {}).get("versions") or []
            if not versions:
                if not interactive:
                    raise RequestError(tr("该片暂无预告片"))
                xbmcgui.Dialog().ok(heading, tr("该片暂无预告片"))
                return None
            result = fetch("play_prepare", server, key, str(versions[0]["id"]))
        if result.get("status") != "prepared":
            raise RequestError(tr("准备播放失败。"))
        return result, False, None, ""

    if version:
        result = fetch("play_prepare", server, key, str(version))
        if result.get("status") != "prepared":
            raise RequestError(tr("准备播放失败。"))
        should_resume = resume is True or resume == "resume"
        return result, should_resume, (dict(tracks) if tracks else None), resolved_series

    details = fetch("play_prepare", server, key)
    if details.get("status") == "prepared":
        should_resume = (resume is True or resume == "resume") and bool(details.get("offset"))
        return details, should_resume, None, resolved_series
    if details.get("status") != "play_details":
        raise RequestError(tr("获取播放信息失败。"))
    info = details["details"]
    resolved_series = info.get("grandparentRatingKey") or resolved_series
    versions = info.get("versions") or []
    if not versions:
        if not interactive:
            raise RequestError(tr("此项目没有可直接播放的单文件版本。"))
        xbmcgui.Dialog().ok(heading, tr("此项目没有可直接播放的单文件版本。"))
        return None
    chosen = 0
    if len(versions) > 1 and not queued:
        if not interactive:
            return ("choose_version", info, resolved_series)
        from presentation import version_label
        labels = [version_label(v) for v in versions]
        chosen = xbmcgui.Dialog().select(tr("选择版本"), labels)
        if chosen < 0:
            return None
    offset = int(info.get("viewOffset") or 0)
    if resume in (True, "resume"):
        should_resume = offset > 0
    elif resume in (False, "start"):
        should_resume = False
    elif offset > 0:
        if queued:
            should_resume = True
        elif not interactive:
            return ("choose_resume", info, resolved_series, str(versions[chosen]["id"]))
        else:
            choice = xbmcgui.Dialog().select(tr("选择播放位置"), [tr("从上次位置继续播放"), tr("从头播放")])
            if choice < 0:
                return None
            should_resume = choice == 0
    else:
        should_resume = False
    result = fetch("play_prepare", server, key, str(versions[chosen]["id"]))
    if result.get("status") != "prepared":
        raise RequestError(tr("准备播放失败。"))
    return result, should_resume, None, resolved_series


def abort_prepared_playback(result):
    """Best-effort release of an unstarted prepared playback session."""
    sid = (result or {}).get("id") if isinstance(result, dict) else result
    if not isinstance(sid, str) or len(sid) != 32:
        return
    try:
        bridge.call("play_abort", sid, timeout=2)
    except (OSError, ValueError, RuntimeError):
        pass


def play_prepared(
    result,
    server,
    row=None,
    resume=False,
    explicit_tracks=None,
    series_key="",
    is_trailer=False,
    player=None,
    clear_queue=True,
):
    if clear_queue:
        clear_play_queue()
    try:
        stage_playback_state(
            result,
            server=server,
            is_trailer=is_trailer,
            explicit_tracks=explicit_tracks,
            series_key=series_key,
        )
        item = build_list_item(result, row=row, resume=resume, is_trailer=is_trailer)
        (player or xbmc.Player()).play(result["url"], item)
    except BaseException:
        abort_prepared_playback(result)
        raise
    return True


def play_item(
    server,
    key,
    row=None,
    resume="ask",
    version=None,
    tracks=None,
    series_key="",
    is_trailer=False,
    queued=False,
    player=None,
    clear_queue=True,
    title=None,
):
    prepared = prepare_playback(
        server,
        key,
        row=row,
        resume=resume,
        version=version,
        tracks=tracks,
        series_key=series_key,
        is_trailer=is_trailer,
        queued=queued,
        title=title,
    )
    if not prepared:
        return False
    result, should_resume, explicit_tracks, resolved_series = prepared
    return play_prepared(
        result,
        server=server,
        row=row,
        resume=should_resume,
        explicit_tracks=explicit_tracks,
        series_key=resolved_series,
        is_trailer=is_trailer,
        player=player,
        clear_queue=clear_queue,
    )


def _slim_queue_entry(entry):
    keep = ("ratingKey", "type", "title", "summary", "year", "duration", "index", "parentIndex",
            "grandparentTitle", "grandparentRatingKey", "thumb", "parentThumb", "grandparentThumb",
            "art", "parentArt", "grandparentArt")
    return {k: entry[k] for k in keep if k in entry}


def set_play_queue(server, items, series_key=""):
    window = xbmcgui.Window(10000)
    if not items:
        window.clearProperty(QUEUE_PROPERTY)
        return
    payload = {
        "server": server,
        "series": series_key or "",
        "items": [_slim_queue_entry(item) for item in items],
    }
    window.setProperty(QUEUE_PROPERTY, json.dumps(payload))


def clear_play_queue():
    try:
        xbmcgui.Window(10000).clearProperty(QUEUE_PROPERTY)
    except (AttributeError, RuntimeError, KeyError) as err:
        _log_warn(f"clear_play_queue failed: {err}")


def _read_play_queue():
    try:
        raw = xbmcgui.Window(10000).getProperty(QUEUE_PROPERTY)
    except (AttributeError, RuntimeError) as err:
        _log_warn(f"read_play_queue failed: {err}")
        return None
    if not raw:
        return None
    try:
        data = json.loads(raw)
    except ValueError as err:
        _log_warn(f"corrupt play_queue discarded: {err}")
        clear_play_queue()
        return None
    if not isinstance(data, dict) or not data.get("server") or not data.get("items"):
        clear_play_queue()
        return None
    return data


def has_play_queue():
    return _read_play_queue() is not None


def peek_play_queue(expected_key=None):
    """Read the next queued item without removing it from the queue."""
    data = _read_play_queue()
    if not data:
        return None
    head = dict(data["items"][0])
    if expected_key is not None and head.get("ratingKey") != expected_key:
        return None
    return data["server"], data.get("series") or "", head


def pop_play_queue(expected_key=None):
    """Pop the next queued item, optionally matching expected_key."""
    data = _read_play_queue()
    if not data:
        return None
    items = list(data["items"])
    head = items[0]
    if expected_key is not None and head.get("ratingKey") != expected_key:
        return None
    rest = items[1:]
    if rest:
        xbmcgui.Window(10000).setProperty(
            QUEUE_PROPERTY,
            json.dumps({"server": data["server"], "series": data.get("series") or "", "items": rest}),
        )
    else:
        clear_play_queue()
    return data["server"], data.get("series") or "", head


def commit_play_queue(expected_key=None):
    """Commit removal of the head queued item once its playback session actually starts."""
    return pop_play_queue(expected_key=expected_key)


def advance_next_episode(player, server, entry, series_key="", advance_token=None):
    """Prepare and launch a queued/Up Next episode while keeping the queue intact on failure."""
    key = str((entry or {}).get("ratingKey") or "")
    if not key:
        return False
    token = advance_token
    if token is None and player is not None and hasattr(player, "begin_queue_advance"):
        token = player.begin_queue_advance(key)
        if token is None:
            return False
    try:
        prepared = prepare_playback(
            server,
            key,
            row=entry,
            resume=False,
            series_key=(entry or {}).get("grandparentRatingKey") or series_key,
            queued=True,
        )
        if not prepared:
            if token is not None and player is not None and hasattr(player, "cancel_queue_advance"):
                player.cancel_queue_advance(token=token)
            return False
        result, should_resume, explicit_tracks, resolved_series = prepared
        if token is not None and player is not None and hasattr(player, "bind_queue_advance"):
            if not player.bind_queue_advance(token, result.get("id") or ""):
                abort_prepared_playback(result)
                return False
        return play_prepared(
            result,
            server=server,
            row=entry,
            resume=should_resume,
            explicit_tracks=explicit_tracks,
            series_key=resolved_series,
            player=player,
            clear_queue=False,
        )
    except BaseException:
        if token is not None and player is not None and hasattr(player, "cancel_queue_advance"):
            player.cancel_queue_advance(token=token)
        raise


def collect_season_queue(server, season_key, first_key="", title=None):
    """Collect playable episodes in a season starting at first_key."""
    heading = title or _addon_title()
    found = not first_key
    progress = xbmcgui.DialogProgress()
    progress.create(heading, tr("正在准备播放队列…"))
    rows, start, size, pages, scanned = [], 0, 50, 0, 0
    monitor = xbmc.Monitor()
    try:
        while not monitor.abortRequested() and not progress.iscanceled():
            data = fetch("page", server, "episode", season_key, str(start), str(size), "", "", "", "")
            if data.get("status") != "page":
                raise RequestError(tr("获取播放队列失败。"))
            page = data["page"]
            for entry in page.get("items", []):
                scanned += 1
                if scanned > 2000:
                    xbmcgui.Dialog().notification(heading, tr("播放队列过长，请缩小范围。"))
                    return None
                if not found and entry.get("ratingKey") == first_key:
                    found = True
                if found and entry.get("type") in ("movie", "episode"):
                    rows.append(entry)
            pages += 1
            progress.update(min(99, scanned // 20), tr("正在准备播放队列…"))
            if monitor.abortRequested() or progress.iscanceled():
                return None
            next_start = page.get("next", 0)
            if not next_start:
                break
            next_size = page.get("size", size)
            if (pages >= 100 or type(next_start) is not int or next_start <= start or
                    type(next_size) is not int or not 1 <= next_size <= 50):
                raise RequestError(tr("播放队列分页异常。"))
            start, size = next_start, next_size
        else:
            return None
    finally:
        progress.close()
    if not found or not rows:
        xbmcgui.Dialog().notification(heading, tr("播放队列为空。"))
        return None
    return rows
