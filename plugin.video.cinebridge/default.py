import json
import select
import sys
import time
from urllib.parse import parse_qs, urlencode

import xbmc
import bridge
from i18n import tr
import xbmcaddon
import xbmcgui
import xbmcplugin

addon = xbmcaddon.Addon()
title = addon.getAddonInfo("name")
handle = int(sys.argv[1])


def link():
    monitor = xbmc.Monitor()
    progress = xbmcgui.DialogProgress()
    progress.create(title, tr("正在获取 Plex 授权码…"))
    client = None
    try:
        client = bridge.connect("link")
        pending = b""
        code = None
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
                progress.update(min(100, elapsed * 100 // max(1, ttl)),
                                tr("请用手机打开 plex.tv/link[CR]输入授权码    [B]{code}[/B]").format(code=code))
    finally:
        progress.close()
        if client:
            client.close()


def add(label, action, **params):
    path = sys.argv[0] + "?" + urlencode(dict(action=action, **params))
    xbmcplugin.addDirectoryItem(handle, path, xbmcgui.ListItem(label=label), isFolder=True)


def add_command(label, action, **params):
    path = sys.argv[0] + "?" + urlencode(dict(action=action, **params))
    xbmcplugin.addDirectoryItem(handle, path, xbmcgui.ListItem(label=label), isFolder=False)


class RequestError(Exception):
    pass


def fetch(action, *args):
    result = bridge.call(action, *args, timeout=20)
    status = result.get("status")
    if status == "storage_error":
        raise RequestError(tr("本机存储读写失败。"))
    if status == "overloaded":
        raise RequestError(tr("后端繁忙，请稍后重试。"))
    if status == "reauth":
        raise RequestError(tr("登录已失效，请重新登录。"))
    return result


def media_item(entry, kind, mixed=False):
    label = entry.get("title", "")
    if kind == "episode" and "index" in entry:
        label = f"{entry['index']:02d}  {label}"
    if mixed and kind == "episode" and entry.get("grandparentTitle"):
        number = f"S{entry['parentIndex']:02d}E{entry['index']:02d}" if "parentIndex" in entry and "index" in entry else ""
        label = " · ".join(part for part in (entry["grandparentTitle"], number, entry.get("title", "")) if part)
    elif mixed and kind == "season" and entry.get("parentTitle"):
        label = entry["parentTitle"] + " · " + label
    item = xbmcgui.ListItem(label=label)
    if kind in ("show", "season") and "leafCount" in entry:
        total = max(0, int(entry["leafCount"]))
        item.setProperty("TotalEpisodes", str(total))
        if "viewedLeafCount" in entry:
            watched = min(total, max(0, int(entry["viewedLeafCount"])))
            item.setProperty("WatchedEpisodes", str(watched))
            item.setProperty("UnWatchedEpisodes", str(total - watched))
    if kind == "show" and "childCount" in entry:
        item.setProperty("TotalSeasons", str(max(0, int(entry["childCount"]))))
    info = item.getVideoInfoTag()
    info.setTitle(entry.get("title", ""))
    info.setPlot(entry.get("summary", ""))
    info.setMediaType({"movie": "movie", "show": "tvshow", "season": "season", "episode": "episode"}[kind])
    for source, target in (("year", "setYear"), ("viewCount", "setPlaycount"),
                           ("originalTitle", "setOriginalTitle"), ("titleSort", "setSortTitle"),
                           ("contentRating", "setMpaa"), ("tagline", "setTagLine"),
                           ("originallyAvailableAt", "setPremiered"), ("grandparentTitle", "setTvShowTitle"),
                           ("parentIndex", "setSeason")):
        if source in entry:
            getattr(info, target)(entry[source])
    if entry.get("rating"):
        info.setRating(float(entry["rating"]), 0, "default", True)
    if entry.get("studio"):
        info.setStudios([entry["studio"]])
    if "index" in entry and kind in ("season", "episode"):
        (info.setEpisode if kind == "episode" else info.setSeason)(entry["index"])
    if entry.get("duration"):
        info.setDuration(entry["duration"] // 1000)
    versions = entry.get("Media", [])
    if len(versions) == 1:
        media = versions[0]
        if media.get("width") or media.get("height") or media.get("videoCodec"):
            info.addVideoStream(xbmc.VideoStreamDetail(width=media.get("width", 0), height=media.get("height", 0),
                               duration=entry.get("duration", 0) // 1000, codec=media.get("videoCodec", "")))
        if media.get("audioChannels") or media.get("audioCodec"):
            info.addAudioStream(xbmc.AudioStreamDetail(channels=media.get("audioChannels", 0), codec=media.get("audioCodec", "")))
    for source, target in (("Genre", "setGenres"), ("Country", "setCountries"),
                           ("Director", "setDirectors"), ("Writer", "setWriters")):
        values = [value["tag"] for value in entry.get(source, []) if value.get("tag")]
        if values:
            getattr(info, target)(values)
    art = {}
    poster = entry.get("thumb") or entry.get("parentThumb") or entry.get("grandparentThumb")
    if poster:
        art.update({"thumb": poster, "poster": poster})
    background = entry.get("art") or entry.get("parentArt") or entry.get("grandparentArt")
    if background:
        art["fanart"] = background
    if art:
        item.setArt(art)
    actors = [xbmc.Actor(actor["tag"], actor.get("role", ""), i, actor.get("thumb", ""))
              for i, actor in enumerate(entry.get("Role", [])) if actor.get("tag")]
    if actors:
        item.getVideoInfoTag().setCast(actors)
    ids = {}
    for guid in entry.get("Guid", []):
        scheme, separator, value = guid.get("id", "").partition("://")
        if separator and scheme in ("imdb", "tmdb", "tvdb") and value:
            ids[scheme] = value
    if ids:
        item.getVideoInfoTag().setUniqueIDs(ids)
    if entry.get("audienceRating"):
        item.getVideoInfoTag().setRating(float(entry["audienceRating"]), 0, "audience", False)
    if entry.get("userRating"):
        item.getVideoInfoTag().setUserRating(max(0, min(10, round(entry["userRating"]))))
    if entry.get("viewOffset") and entry.get("duration"):
        item.getVideoInfoTag().setResumePoint(entry["viewOffset"] / 1000, entry["duration"] / 1000)
    return item


def add_media(entry, kind, server, mixed=False, season=""):
    item = media_item(entry, kind, mixed)
    details_url = sys.argv[0] + "?" + urlencode(dict(action="details", server=server, key=entry["ratingKey"]))
    context_items = [(tr("显示媒体详情"), "RunPlugin(" + details_url + ")")]
    if kind in ("movie", "show", "episode"):
        rating_url = sys.argv[0] + "?" + urlencode(dict(action="rate", server=server, key=entry["ratingKey"]))
        context_items.append((tr("设置评分"), "RunPlugin(" + rating_url + ")"))
    if kind in ("movie", "episode"):
        watched = not bool(entry.get("viewCount"))
        mark_url = sys.argv[0] + "?" + urlencode(dict(action="mark", server=server,
                   key=entry["ratingKey"], state="watched" if watched else "unwatched"))
        context_items.append((tr("标为已观看") if watched else tr("标为未观看"), "RunPlugin(" + mark_url + ")"))
    if kind == "episode":
        parent = str(entry.get("parentRatingKey") or season)
        if len(parent) <= 19 and parent.isascii() and parent.isdigit() and int(parent) > 0:
            queue_url = sys.argv[0] + "?" + urlencode(dict(action="queue_play", server=server, source="season", key=parent, first=entry["ratingKey"]))
            context_items.append((tr("从本集连续播放"), "RunPlugin(" + queue_url + ")"))
    item.addContextMenuItems(context_items)
    child = {"show": "season", "season": "episode"}.get(kind)
    if child:
        url = sys.argv[0] + "?" + urlencode(dict(action="page", server=server,
              kind=child, key=entry["ratingKey"], start=0, size=50))
        xbmcplugin.addDirectoryItem(handle, url, item, isFolder=True)
    else:
        item.setProperty("IsPlayable", "true")
        url = sys.argv[0] + "?" + urlencode(dict(action="play", server=server, key=entry["ratingKey"]))
        xbmcplugin.addDirectoryItem(handle, url, item, isFolder=False)


def add_pagination(action, query, page, **params):
    history = []
    raw = query.get("history", [""])[0]
    if len(raw) <= 2048:
        for part in filter(None, raw.split(",")):
            start, sep, size = part.partition(":")
            if not sep or not start.isascii() or not start.isdigit() or not size.isascii() or not size.isdigit():
                history = []
                break
            start, size = int(start), int(size)
            if start > 2147483647 or not 1 <= size <= 50 or (history and start <= history[-1][0]):
                history = []
                break
            history.append((start, size))
    current_start, current_size = int(query["start"][0]), int(query["size"][0])
    if history and history[-1][0] >= current_start:
        history = []
    def encode(entries):
        return ",".join(f"{start}:{size}" for start, size in entries[-100:])
    if history:
        previous_start, previous_size = history[-1]
        add(tr("上一页"), action, start=previous_start, size=previous_size, history=encode(history[:-1]), **params)
    if page.get("next"):
        add(tr("下一页"), action, start=page["next"], size=page["size"],
            history=encode(history + [(current_start, current_size)]), **params)


def sync_settings():
    dialog = xbmcgui.Dialog()
    options = fetch("sync_options")
    if options.get("status") == "login":
        dialog.ok(title, tr("请先登录并选择服务器。"))
        return False
    if options.get("status") != "sync_options":
        dialog.ok(title, tr("无法读取同步设置，请检查连接。"))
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
        labels = [lib["title"] + " · " + (tr("电影") if lib["type"] == "movie" else tr("剧集"))
                  for lib in libraries]
        labels = [label + " #" + lib["key"] if labels.count(label) > 1 else label
                  for label, lib in zip(labels, libraries)]
        initial = [i for i, lib in enumerate(libraries) if selected is None or lib["key"] in selected]
        result = dialog.multiselect(tr("选择要同步的媒体库"), labels, preselect=initial)
        if result is None:
            return False
        if not result:
            dialog.ok(title, tr("请至少选择一个库，或使用仅在线浏览。"))
            return False
        keys = [libraries[i]["key"] for i in result]
    status = fetch("sync_save", options["revision"], ("all", "selected", "none")[choice], *keys)["status"]
    if status != "ok":
        dialog.ok(title, tr("未保存，请重新打开同步设置。"))
        return False
    dialog.notification(title, tr("同步范围已保存。"))
    return True


def show():
    query = parse_qs(sys.argv[2].lstrip("?"))
    action = query.get("action", ["home"])[0]
    if action == "link":
        status = link()
        if status not in ("linked", "saved"):
            if status:
                xbmcgui.Dialog().ok(title, {"expired": tr("授权码已过期，请重试。"),
                                            "storage_error": tr("无法保存授权。")}.get(status, tr("授权失败，请检查网络。")))
            return False
        action = "home"
    if action == "reset_session":
        if not xbmcgui.Dialog().yesno(title, tr("重置损坏的授权文件并重新登录？")):
            return False
        if fetch("reset_session").get("status") != "login":
            xbmcgui.Dialog().ok(title, tr("本机存储读写失败。"))
            return False
        add(tr("登录 Plex"), "link")
        return True
    if action == "logout" and not xbmcgui.Dialog().yesno(title, tr("清除本机授权、服务器选择、媒体缓存和待发送的观看进度？")):
        return False
    if action == "search_all":
        text = xbmcgui.Dialog().input(tr("搜索所有媒体库"))
        if not text or not text.strip():
            return False
        query.update({"hub": ["search"], "search": [text], "start": ["0"], "size": ["50"]})
        action = "hub"
    if action in ("search", "sort", "filter", "clear"):
        if action == "search":
            text = xbmcgui.Dialog().input(tr("搜索标题"), defaultt=query.get("search", [""])[0])
            if not text:
                return False
            query["search"] = [text]
        elif action == "sort":
            choice = xbmcgui.Dialog().select(tr("排序"), [tr("默认"), tr("标题"), tr("年份"), tr("最近添加"), tr("评分")])
            if choice < 0:
                return False
            query["sort"] = [["", "title", "year", "recent", "rating"][choice]]
        elif action == "filter":
            choice = xbmcgui.Dialog().select(tr("筛选"), [tr("全部"), tr("未观看"), tr("已观看"), tr("继续观看")])
            if choice < 0:
                return False
            query["filter"] = [["", "unwatched", "watched", "progress"][choice]]
        else:
            query["search"], query["sort"], query["filter"], query["genre"] = [""], [""], [""], [""]
        query["start"] = ["0"]
        query.pop("history", None)
        action = "page"
    if action == "select":
        data = fetch(action, query["server"][0])
    elif action == "page":
        args = [query[k][0] for k in ("server", "kind", "key", "start", "size")]
        args += [query.get(k, [""])[0] for k in ("search", "sort", "filter", "genre")]
        data = fetch(action, *args)
    elif action == "genres":
        data = fetch(action, *[query[k][0] for k in ("server", "kind", "key", "start", "size")])
    elif action == "hub":
        data = fetch(action, *[query[k][0] for k in ("server", "hub", "start", "size")], query.get("search", [""])[0])
    elif action == "collections":
        data = fetch(action, *[query[k][0] for k in ("server", "kind", "key", "start", "size")])
    elif action == "playlists":
        data = fetch(action, *[query[k][0] for k in ("server", "kind", "key", "start", "size")])
    elif action in ("sync_status", "sync_now"):
        data = fetch(action)
    elif action == "progress":
        data = fetch("progress_pending")
    elif action == "progress_resolve":
        comparison = fetch("progress_compare", query["id"][0])
        if comparison.get("status") != "progress_compare":
            xbmcgui.Dialog().notification(title, tr("无法读取 Plex 上的进度，请检查网络。"))
            return False
        def clock(milliseconds):
            seconds = milliseconds // 1000
            return f"{seconds // 3600:02d}:{seconds // 60 % 60:02d}:{seconds % 60:02d}"
        remote = tr("已观看") if comparison.get("remoteWatched") else clock(comparison["remote"])
        choice = xbmcgui.Dialog().select(comparison.get("title", tr("选择观看进度")),
                 [tr("Plex 上的进度  ") + remote, tr("本机记录的进度  ") + clock(comparison["local"])])
        if choice < 0:
            return False
        data = fetch("progress_resolve", query["id"][0], "remote" if choice == 0 else "local", comparison["revision"])
        if data.get("status") == "changed":
            xbmcgui.Dialog().notification(title, tr("进度已变化或正在播放，请稍后重新选择。"))
            return False
    elif action in ("home", "servers", "logout"):
        data = fetch(action)
    else:
        return False
    status = data["status"]
    if status == "login":
        add(tr("登录 Plex"), "link")
        return True
    if status == "sections":
        if data.get("chooseSync"):
            sync_settings()
        xbmcplugin.setPluginCategory(handle, data["name"])
        add_command(tr("进入影院"), "cinema")
        add(tr("继续观看"), "hub", server=data["server"], hub="continue", start=0, size=50)
        add(tr("最近新增"), "hub", server=data["server"], hub="recent", start=0, size=50)
        add(tr("搜索所有媒体库"), "search_all", server=data["server"])
        add(tr("播放列表"), "playlists", server=data["server"], kind="list", key="0", start=0, size=50)
        for section in data.get("sections", []):
            add(section["title"], "page", server=data["server"], kind=section["type"],
                key=section["key"], start=0, size=50)
        if not data.get("sections"):
            xbmcgui.Dialog().notification(title, tr("当前账号没有可见的媒体库。"))
        add_command(tr("同步范围"), "sync_settings")
        add(tr("同步状态"), "sync_status")
        add(tr("待处理的观看进度"), "progress")
        add(tr("切换服务器"), "servers")
    elif status == "page":
        page = data["page"]
        if data.get("stale"):
            xbmcgui.Dialog().notification(title, tr("部分观看状态暂未更新。"))
        kind = query["kind"][0]
        xbmcplugin.setContent(handle, {"movie": "movies", "show": "tvshows",
                                       "season": "seasons", "episode": "episodes"}[kind])
        if page.get("title"):
            xbmcplugin.setPluginCategory(handle, page["title"])
        for entry in page.get("items", []):
            add_media(entry, kind, data["server"], season=query["key"][0] if kind == "episode" else "")
        refinements = {k: query.get(k, [""])[0] for k in ("search", "sort", "filter", "genre")}
        add_pagination("page", query, page, server=data["server"], kind=kind, key=query["key"][0], **refinements)
        if kind in ("movie", "show"):
            add(tr("合集"), "collections", server=data["server"], kind="list", key=query["key"][0], start=0, size=50)
            add(tr("按类型筛选"), "genres", server=data["server"], kind=kind, key=query["key"][0], start=0, size=50, **refinements)
            for label, operation in ((tr("搜索标题"), "search"), (tr("排序"), "sort"), (tr("筛选"), "filter"), (tr("清除搜索与筛选"), "clear")):
                add(label, operation, server=data["server"], kind=kind, key=query["key"][0],
                    start=0, size=50, **refinements)
        elif kind == "episode" and page.get("items"):
            add_command(tr("播放本季"), "queue_play", server=data["server"], source="season", key=query["key"][0])
        if not page.get("items") and not page.get("next"):
            xbmcgui.Dialog().notification(title, tr("没有更多项目。"))
    elif status == "genres":
        page = data["page"]
        xbmcplugin.setPluginCategory(handle, tr("按类型筛选"))
        refinements = {k: query.get(k, [""])[0] for k in ("search", "sort", "filter")}
        add(tr("全部类型"), "page", server=data["server"], kind=query["kind"][0], key=query["key"][0], start=0, size=50, **refinements)
        for entry in page.get("items", []):
            add(entry["title"], "page", server=data["server"], kind=query["kind"][0], key=query["key"][0],
                start=0, size=50, genre=entry["ratingKey"], **refinements)
        add_pagination("genres", query, page, server=data["server"], kind=query["kind"][0], key=query["key"][0], **refinements)
        if not page.get("items") and not page.get("next"):
            xbmcgui.Dialog().notification(title, tr("没有更多项目。"))
    elif status in ("collections", "playlists"):
        page = data["page"]
        kind = query["kind"][0]
        xbmcplugin.setPluginCategory(handle, page.get("title") or (tr("合集") if status == "collections" else tr("播放列表")))
        for entry in page.get("items", []):
            if kind == "list":
                item = xbmcgui.ListItem(label=entry.get("title", ""))
                item.getVideoInfoTag().setTitle(entry.get("title", ""))
                item.getVideoInfoTag().setPlot(entry.get("summary", ""))
                poster = entry.get("thumb") or entry.get("composite")
                art = {k: v for k, v in (("poster", poster), ("thumb", poster), ("fanart", entry.get("art"))) if v}
                if art: item.setArt(art)
                url = sys.argv[0] + "?" + urlencode(dict(action=status, server=data["server"], kind="items", key=entry["ratingKey"], start=0, size=50))
                xbmcplugin.addDirectoryItem(handle, url, item, isFolder=True)
            elif entry.get("type") in ("movie", "show", "season", "episode"):
                add_media(entry, entry["type"], data["server"], mixed=True)
        if status == "playlists" and kind == "items" and page.get("items"):
            add_command(tr("播放整个列表"), "queue_play", server=data["server"], source="playlist", key=query["key"][0])
        add_pagination(status, query, page, server=data["server"], kind=kind, key=query["key"][0])
        if not page.get("items") and not page.get("next"):
            xbmcgui.Dialog().notification(title, tr("没有更多项目。"))
    elif status == "hub":
        page = data["page"]
        categories = {"continue": tr("继续观看"), "recent": tr("最近新增"), "search": tr("搜索结果")}
        xbmcplugin.setPluginCategory(handle, categories[query["hub"][0]])
        for entry in page.get("items", []):
            kind = entry.get("type")
            if kind in ("movie", "show", "season", "episode"):
                add_media(entry, kind, data["server"], mixed=True)
        add_pagination("hub", query, page, server=data["server"], hub=query["hub"][0], search=query.get("search", [""])[0])
        if not page.get("items") and not page.get("next"):
            xbmcgui.Dialog().notification(title, tr("没有更多项目。"))
    elif status in ("servers", "unavailable"):
        xbmcplugin.setPluginCategory(handle, tr("选择 Plex 服务器"))
        if status == "unavailable":
            xbmcgui.Dialog().notification(title, tr("无法连接所选服务器，请重新选择。"))
        servers = data.get("servers", [])
        for srv in servers:
            label = srv["name"]
            if sum(1 for other in servers if other["name"] == srv["name"]) > 1:
                label += "  ·  " + srv["id"][-6:]
            if srv["id"] == data.get("last"):
                label += tr("  ·  上次使用")
            if srv["offline"]:
                label += tr("  ·  离线")
            add(label, "select", server=srv["id"])
        add(tr("刷新服务器列表"), "servers")
    elif status == "sync_status":
        labels = {"online": tr("仅在线浏览"), "idle": tr("尚未开始"), "running": tr("正在同步"), "complete": tr("同步完成"), "error": tr("本轮同步失败，可手动重试")}
        message = labels.get(data.get("state"), tr("同步状态未知"))
        if data.get("state") in ("running", "complete", "error"):
            message += " · " + tr("本轮已处理 {lists} 个列表、{items} 个条目").format(
                lists=data.get("lists", 0), items=data.get("items", 0))
        if "websocket" in data:
            message += " · " + tr("实时连接已建立" if data["websocket"] else "实时连接未建立")
        xbmcgui.Dialog().notification(title, message)
        add(tr("刷新同步状态"), "sync_status")
        add_command(tr("同步范围"), "sync_settings")
        if data.get("state") != "online":
            add(tr("重新同步当前服务器"), "sync_now")
    elif status == "progress_pending":
        for record in data.get("records", []):
            seconds = record["offset"] // 1000
            flag = tr("冲突") if record.get("conflict") else tr("待发送")
            add(f"{flag} · {record.get('title') or record['key']} · {seconds // 60}:{seconds % 60:02d}",
                "progress_resolve", id=record["id"])
        if not data.get("records"):
            xbmcgui.Dialog().notification(title, tr("没有待处理的观看进度。"))
    elif status == "reauth":
        xbmcgui.Dialog().notification(title, tr("授权已失效，请退出后重新登录。"))
    elif status == "corrupt_session":
        add(tr("重置损坏的授权文件"), "reset_session")
        return True
    else:
        xbmcgui.Dialog().notification(title, tr("无法连接 Plex，请检查网络。"))
        add(tr("重试"), "home")
    add(tr("退出登录"), "logout")
    return True


def show_details():
    query = parse_qs(sys.argv[2].lstrip("?"))
    data = fetch("item_details", query["server"][0], query["key"][0])
    if data.get("status") != "item_details":
        raise RequestError(tr("获取媒体详情失败。"))
    entry = data["item"]
    xbmcgui.Dialog().info(media_item(entry, entry["type"]))
    return True


def mark_watched():
    query = parse_qs(sys.argv[2].lstrip("?"))
    result = fetch("watch_mark", query["server"][0], query["key"][0], query["state"][0])
    status = result.get("status")
    if status == "saved_cache_error":
        xbmcgui.Dialog().notification(title, tr("观看状态已保存，本地缓存稍后更新。"))
    elif status != "ok":
        raise RequestError(tr("更新观看状态失败。"))
    xbmc.executebuiltin("Container.Refresh")
    return True


def rate():
    query = parse_qs(sys.argv[2].lstrip("?"))
    choices = [tr("清除评分")] + [f"{value / 2:.1f} ★" for value in range(1, 11)]
    choice = xbmcgui.Dialog().select(tr("设置评分"), choices)
    if choice < 0:
        return False
    result = fetch("rating_set", query["server"][0], query["key"][0], str(-1 if choice == 0 else choice))
    if result.get("status") == "saved_cache_error":
        xbmcgui.Dialog().notification(title, tr("评分已保存，本地缓存稍后更新。"))
    elif result.get("status") != "ok":
        xbmcgui.Dialog().notification(title, tr("无法保存评分。"))
        return False
    xbmc.executebuiltin("Container.Refresh")
    return True


def queue_play():
    query = parse_qs(sys.argv[2].lstrip("?"))
    server, source, key = (query[name][0] for name in ("server", "source", "key"))
    if source not in ("season", "playlist"):
        return False
    first = query.get("first", [""])[0]
    found = not first
    progress = xbmcgui.DialogProgress()
    progress.create(title, tr("正在准备播放队列…"))
    rows, start, size, pages, scanned = [], 0, 50, 0, 0
    monitor = xbmc.Monitor()
    try:
        while not monitor.abortRequested() and not progress.iscanceled():
            if source == "season":
                data = fetch("page", server, "episode", key, str(start), str(size), "", "", "", "")
                expected = "page"
            else:
                data = fetch("playlists", server, "items", key, str(start), str(size))
                expected = "playlists"
            if data.get("status") != expected:
                raise RequestError(tr("获取播放队列失败。"))
            page = data["page"]
            for entry in page.get("items", []):
                scanned += 1
                if scanned > 2000:
                    xbmcgui.Dialog().notification(title, tr("播放队列过长，请缩小范围。"))
                    return False
                if not found and entry.get("ratingKey") == first:
                    found = True
                if found and entry.get("type") in ("movie", "episode"):
                    rows.append(entry)
            pages += 1
            progress.update(min(99, scanned // 20), tr("正在准备播放队列…"))
            if monitor.abortRequested() or progress.iscanceled():
                return False
            next_start = page.get("next", 0)
            if not next_start:
                break
            next_size = page.get("size", size)
            if (pages >= 100 or type(next_start) is not int or next_start <= start or
                    type(next_size) is not int or not 1 <= next_size <= 50):
                raise RequestError(tr("播放队列分页异常。"))
            start, size = next_start, next_size
        else:
            return False
    finally:
        progress.close()
    if not found or not rows:
        xbmcgui.Dialog().notification(title, tr("播放队列为空。"))
        return False
    prepared = []
    for idx, entry in enumerate(rows):
        item = media_item(entry, entry["type"])
        item.setProperty("IsPlayable", "true")
        item.setProperty("ForceResolvePlugin", "true")
        params = dict(action="play", server=server, key=entry["ratingKey"], queued="1")
        if idx > 0:
            params["position"] = "start"
        path = sys.argv[0] + "?" + urlencode(params)
        prepared.append((path, item))
    playlist = xbmc.PlayList(xbmc.PLAYLIST_VIDEO)
    playlist.clear()
    for path, item in prepared:
        playlist.add(path, item)
    xbmc.Player().play(playlist)
    return True


def _apply_sticky_tracks(result, series_key, server):
    """Apply saved per-series audio/subtitle preferences when tracks aren't explicit."""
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


def play():
    query = parse_qs(sys.argv[2].lstrip("?"))
    server, key = query["server"][0], query["key"][0]
    is_trailer = query.get("trailer", [""])[0] == "1"
    is_queued = query.get("queued", [""])[0] == "1"
    if is_trailer:
        result = fetch("play_prepare", server, key)
        if result.get("status") == "play_details":
            versions = (result.get("details") or {}).get("versions") or []
            if not versions:
                xbmcgui.Dialog().ok(title, tr("该片暂无预告片"))
                return False
            result = fetch("play_prepare", server, key, str(versions[0]["id"]))
        if result.get("status") != "prepared":
            raise RequestError(tr("准备播放失败。"))
        return resolve_playback(result, False, server, is_trailer=True)
    if "version" in query:
        from presentation import track_index
        result = fetch("play_prepare", server, key, query["version"][0])
        if result.get("status") != "prepared":
            raise RequestError(tr("准备播放失败。"))
        try:
            choices = {name: track_index(result.get("streams") or [], typ, query[name][0])
                       for name, typ in (("audio", 2), ("subtitle", 3)) if name in query}
        except ValueError:
            raise RequestError(tr("音轨或字幕已变化"))
        if choices:
            xbmcgui.Window(10000).setProperty("pb.tracks", json.dumps(dict(choices, session=result["id"])))
        return resolve_playback(result, query.get("position", [""])[0] == "resume", server)
    details = fetch("play_prepare", server, key)
    if details.get("status") == "prepared":
        _apply_sticky_tracks(details, query.get("series", [""])[0], server)
        return resolve_playback(details, False, server)
    if details.get("status") != "play_details":
        raise RequestError(tr("获取播放信息失败。"))
    details = details["details"]
    versions = details.get("versions", [])
    if not versions:
        xbmcgui.Dialog().ok(title, tr("此项目没有可直接播放的单文件版本。"))
        return False
    chosen = 0
    if len(versions) > 1 and not is_queued:
        from presentation import version_label
        labels = [version_label(v) for v in versions]
        chosen = xbmcgui.Dialog().select(tr("选择版本"), labels)
        if chosen < 0:
            return False
    offset = details.get("viewOffset", 0)
    position = query.get("position", ["ask"])[0]
    resume = offset > 0 and position == "resume"
    if offset > 0 and position not in ("resume", "start"):
        if is_queued:
            resume = True
        else:
            choice = xbmcgui.Dialog().select(tr("选择播放位置"), [tr("从上次位置继续播放"), tr("从头播放")])
            if choice < 0:
                return False
            resume = choice == 0
    result = fetch("play_prepare", server, key, str(versions[chosen]["id"]))
    if result.get("status") != "prepared":
        raise RequestError(tr("准备播放失败。"))
    _apply_sticky_tracks(result, details.get("grandparentRatingKey") or query.get("series", [""])[0], server)
    return resolve_playback(result, resume, server)


def resolve_playback(result, resume, server="", is_trailer=False):
    sid = result.get("id")
    if sid and (is_trailer or result.get("markers") or result.get("nextEpisode")):
        meta = {"session": sid, "server": server, "is_trailer": is_trailer}
        if not is_trailer:
            if result.get("markers"):
                meta["markers"] = result["markers"]
            if result.get("nextEpisode"):
                meta["nextEpisode"] = result["nextEpisode"]
        xbmcgui.Window(10000).setProperty("pb.playback_meta", json.dumps(meta))
    resume_ms = max(0, int(result.get("offset", 0))) if resume else 0
    item = xbmcgui.ListItem(path=result["url"])
    item.setProperty("IsPlayable", "true")
    if result.get("subtitles"):
        item.setSubtitles(result["subtitles"])
    if resume_ms:
        duration_ms = max(resume_ms, int(result.get("duration", 0)))
        item.getVideoInfoTag().setResumePoint(resume_ms / 1000, duration_ms / 1000)
    xbmcplugin.setResolvedUrl(handle, True, item)
    return True


def open_cinema():
    xbmc.executebuiltin("RunScript(plugin.video.cinebridge)")
    return True


route = parse_qs(sys.argv[2].lstrip("?")).get("action", [""])[0]
is_play = route == "play"
try:
    actions = {"cinema": open_cinema, "details": show_details, "mark": mark_watched, "rate": rate,
               "queue_play": queue_play, "sync_settings": sync_settings}
    success = play() if is_play else actions.get(route, show)()
except RequestError as error:
    xbmcgui.Dialog().ok(title, str(error))
    success = False
except (ValueError, KeyError, json.JSONDecodeError) as error:
    if hasattr(xbmc, "log"):
        xbmc.log(f"CineBridge default.py protocol error: {error!r}", xbmc.LOGERROR)
    xbmcgui.Dialog().ok(title, tr("插件请求或响应格式异常。"))
    success = False
except OSError as error:
    if hasattr(xbmc, "log"):
        xbmc.log(f"CineBridge default.py transport error: {error!r}", xbmc.LOGERROR)
    xbmcgui.Dialog().ok(title, tr("无法启动 CineBridge 或请求超时。"))
    success = False
if is_play:
    if not success:
        xbmcplugin.setResolvedUrl(handle, False, xbmcgui.ListItem())
elif route not in actions:
    xbmcplugin.endOfDirectory(handle, succeeded=success, updateListing=False,
                              cacheToDisc=False)
