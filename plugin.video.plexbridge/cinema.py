"""Full-screen remote UI. Kodi owns focus and rendering, Go owns the catalogue."""
from concurrent.futures import ThreadPoolExecutor
import time
from urllib.parse import urlencode

import xbmc
import xbmcaddon
import xbmcgui
import xbmcvfs

import bridge
from presentation import people, badges, quality, short_plot, visual_width
from i18n import tr


ROOT = "plugin://plugin.video.plexbridge/"
LIBRARIES, CONTINUE, RECENT = 100, 110, 120
WALL, SEASONS, EPISODES, CAST = 200, 310, 320, 330
BATCH = {WALL: 42, EPISODES: 24, SEASONS: 30}
MARGIN = {WALL: 14, EPISODES: 5, SEASONS: 7}


def title(row):
    if row.get("type") == "episode":
        return "S%02dE%02d   %s" % (row.get("parentIndex", 0), row.get("index", 0), row["title"])
    return row.get("title", "")


def facts(row):
    values = []
    if row.get("year"):
        values.append(str(row["year"]))
    if row.get("duration"):
        values.append(tr("{n} 分钟").format(n=round(row["duration"] / 60000)))
    if row.get("type") != "episode":
        genres = [g["tag"] for g in (row.get("Genre") or [])[:2] if g.get("tag")]
        if genres:
            values.append(" / ".join(genres))
    if row.get("contentRating"):
        values.append(row["contentRating"])
    media = row.get("Media") or []
    if len(media) == 1 and not row.get("ratingKey"):
        version = media[0]
        if version.get("height"):
            values.append(str(version["height"]) + "p")
        for key in ("videoCodec", "audioCodec"):
            if version.get(key):
                values.append(version[key].upper())
    return "  ·  ".join(values)


def media_format(media):
    if not media:
        return ""
    parts = []
    vcodec = media.get("videoCodec")
    if vcodec:
        parts.append({"hevc": "HEVC", "h264": "H.264", "av1": "AV1", "vp9": "VP9"}.get(vcodec.lower(), vcodec.upper()))
    acodec = media.get("audioCodec")
    if acodec:
        label = {"dca": "DTS", "eac3": "DD+", "ac3": "DD", "truehd": "TrueHD", "aac": "AAC", "flac": "FLAC"}.get(
            acodec.lower(), acodec.upper())
        profile = (media.get("audioProfile") or "").lower()
        channels = media.get("audioChannels") or 0
        if "atmos" in profile:
            label += " Atmos"
        elif "ma" in profile and label == "DTS":
            label = "DTS-HD MA"
        elif channels == 8:
            label += " 7.1"
        elif channels == 6:
            label += " 5.1"
        elif channels == 2:
            label += " 2.0"
        parts.append(label)
    return "  ·  ".join(parts)


def card(row, control):
    label = title(row)
    extra = str(row.get("year", ""))
    if control == 340:
        item = xbmcgui.ListItem(label=label, offscreen=True)
        item.setProperty("badge", row["icon"])
        if row["series"]:
            item.setProperty("series", "1")
        return item
    if control == LIBRARIES:
        extra = tr("电影") if row["type"] == "movie" else tr("剧集")
    elif control == CAST:
        label, extra = row.get("tag", ""), row.get("role", "")
    elif control == CONTINUE:
        label = row.get("grandparentTitle") or label
        extra = title(row) if row["type"] == "episode" else facts(row)
    elif control == EPISODES:
        label = "%02d   %s" % (row.get("index", 0), row["title"])
        extra = tr("{n} 分钟").format(n=round(row["duration"] / 60000)) if row.get("duration") else ""
    elif row.get("type") == "episode":
        label = row.get("grandparentTitle") or label
    item = xbmcgui.ListItem(label=label, label2=extra, offscreen=True)
    poster = row.get("thumb") or row.get("parentThumb") or row.get("grandparentThumb")
    if control in (WALL, RECENT) and row.get("type") == "episode":
        poster = row.get("grandparentThumb") or row.get("parentThumb") or poster
    if control == CONTINUE and row.get("type") == "movie":
        poster = row.get("art") or poster
    if poster:
        item.setArt({"thumb": poster})
    if row.get("viewOffset") and row.get("duration"):
        percent = max(1, min(99, int(100 * row["viewOffset"] / row["duration"])))
        item.setProperty("progress", str(percent))
    elif row.get("viewCount"):
        item.setProperty("watched", "1")
    return item


def read(action, *args):
    reply = bridge.call(action, *args, timeout=15)
    if reply.get("status") != ("page" if action == "shelf" else action):
        raise ValueError(reply.get("status"))
    return reply


class Cinema(xbmcgui.WindowXML):
    def start(self, home):
        self.server = home["server"]
        self.home = home
        self.screen = "home"
        self.stack = []
        self.section = None
        self.actor = self.search = self.sort = self.filter = ""
        self.actor_thumb = ""
        self.rows = {}
        self.positions = {}
        self.sources = {}
        self.jobs = {}
        self.focus = LIBRARIES
        self.focus_request = None
        self.busy_since = 0
        self.alive = True
        self.ready = False
        self.initialized = False
        self.pending_art = self.pending_hero = self.pending_wallart = None
        self.hero_art = self.detail_art = self.wall_art = ""
        self.actor_id = ""
        self.track_key = None
        self.current = None
        self.series = None
        self.resume_hint = {}
        self.refresh_after_play = False
        monitor = xbmc.Monitor()
        # Only socket reads run in workers. Window changes stay on this thread.
        with ThreadPoolExecutor(max_workers=2, thread_name_prefix="PlexBridge browse") as pool:
            self.pool = pool
            self.show()
            try:
                while self.alive and not monitor.waitForAbort(0.08):
                    if not self.ready:
                        continue
                    if xbmcgui.getCurrentWindowId() != self.window_id:
                        if not xbmc.Player().isPlaying() and xbmc.getCondVisibility("Window.IsActive(home)"):
                            break
                        continue
                    # Kodi processes property changes and list binds on its GUI
                    # thread. A callback can return before the new group is visible.
                    target = self.focus_request
                    if target and xbmc.getCondVisibility("Control.IsVisible(%d)" % target):
                        self.setFocusId(target)
                        self.focus_request = None
                    self.drain()
                    if self.pending_hero and time.monotonic() >= self.pending_hero[0]:
                        self.hero_art = self.pending_hero[1] or ""
                        self.text("hero", self.hero_art)
                        self.pending_hero = None
                    if self.pending_art and time.monotonic() >= self.pending_art[0]:
                        self.detail_art = self.pending_art[1] or ""
                        self.text("art", self.detail_art)
                        self.pending_art = None
                    if self.pending_wallart and time.monotonic() >= self.pending_wallart[0]:
                        self.wall_art = self.pending_wallart[1] or ""
                        self.text("wallart", self.wall_art)
                        self.pending_wallart = None
            finally:
                self.alive = False
                for future, _ in self.jobs.values():
                    future.cancel()
                if self.ready and xbmcgui.getCurrentWindowId() == self.window_id:
                    self.close()

    def focus_on(self, control):
        # Set focus after Kodi has processed visibility changes and list binding.
        self.focus = control
        self.focus_request = control

    def text(self, key, value):
        self.setProperty("pb." + key, str(value or ""))

    def onInit(self):
        self.window_id = xbmcgui.getCurrentWindowId()
        self.ready = True
        if self.initialized:
            for control, rows in self.rows.items():
                self.bind(control, rows, self.positions.get(control, 0))
            self.text("screen", self.screen)
            self.focus_on(self.focus)
            if self.refresh_after_play:
                self.refresh_after_play = False
                self.load_home()
                if self.screen == "detail" and self.current:
                    self.refresh_title(self.current["ratingKey"])
            return
        self.initialized = True
        for key, label in (("search", "搜索"), ("audio", "音轨"), ("subtitle", "字幕"), ("sort", "排序"),
                           ("filter", "筛选"), ("info", "详情"), ("cast", "演职人员"),
                           ("continue", "继续观看"), ("recent", "最近添加"), ("queue", "连播")):
            self.text(key, tr(label))
        self.text("server", self.home.get("name"))
        self.submit(103, lambda: read("avatar", self.server).get("path"),
                    lambda path: self.text("avatar", path))
        self.text("screen", "home")
        self.bind(LIBRARIES, self.home.get("sections", []))
        self.focus_on(LIBRARIES if self.rows[LIBRARIES] else 101)
        self.load_home()

    def submit(self, control, fn, done):
        if control in self.jobs:
            self.jobs.pop(control)[0].cancel()
        if not self.jobs:
            self.busy_since = time.monotonic()
        self.jobs[control] = (self.pool.submit(fn), done)

    def drain(self):
        for control, (future, done) in list(self.jobs.items()):
            if not future.done() or self.jobs.get(control, (None,))[0] is not future:
                continue
            del self.jobs[control]
            try:
                result = future.result()
            except (OSError, ValueError, KeyError, RuntimeError):
                if control in (CONTINUE, RECENT):
                    self.text(str(control), tr("暂时无法加载"))
                else:
                    xbmcgui.Dialog().notification("PlexBridge", tr("读取失败，请重试。"))
                continue
            done(result)
        if self.busy_since and not self.jobs:
            self.busy_since = 0
            self.text("busy", "")
        elif self.busy_since > 0 and time.monotonic() - self.busy_since > 0.6:
            self.busy_since = -1
            self.text("busy", tr("载入中…"))

    def bind(self, control, rows, pos=0):
        self.rows[control] = rows
        view = self.getControl(control)
        view.reset()
        self.text("has" + str(control), "yes" if rows else "")
        if rows:
            pos = min(max(0, pos), len(rows) - 1)
            view.addItems([card(r, control) for r in rows])
            view.selectItem(pos)
        self.positions[control] = pos

    def selected(self, control):
        # Kodi 22 caches Python control wrappers across skin reloads. The
        # wrapper's getSelectedPosition() dereferences the old native control.
        # CurrentItem resolves the live container and is absolute, one-based.
        index = xbmc.getInfoLabel("Container(%d).CurrentItem" % control)
        if not index.isdecimal():
            return None
        pos = int(index) - 1
        rows = self.rows.get(control, [])
        if 0 <= pos < len(rows):
            self.positions[control] = pos
            return rows[pos]
        return None

    def load_home(self):
        for control, kind in ((CONTINUE, "continue"), (RECENT, "recent")):
            self.text(str(control), "")
            self.submit(control, lambda k=kind: read("hub", self.server, k, "0", "24", "")["page"],
                        lambda page, c=control: self.fill_shelf(c, page))

    def fill_shelf(self, control, page):
        rows = page.get("items") or []
        self.bind(control, rows, self.positions.get(control, 0))
        self.text(str(control), "" if rows else tr("暂无内容"))
        if rows and (control == CONTINUE or not self.rows.get(CONTINUE)):
            self.highlight(rows[self.positions[control]])
        if control == CONTINUE:
            self.resume_hint = {r["grandparentRatingKey"]: r for r in reversed(rows)
                                if r.get("grandparentRatingKey") and r["type"] == "episode"}

    def highlight(self, row, immediate=False):
        name = row.get("grandparentTitle") or row["title"]
        self.text("feature", name)
        info = title(row) if row["type"] == "episode" else facts(row)
        self.text("featureinfo", info)
        art = row.get("grandparentArt") or row.get("art") or row.get("parentArt") or ""
        if immediate or not self.hero_art:
            self.pending_hero = None
            self.hero_art = art
            self.text("hero", art)
        elif art != self.hero_art:
            self.pending_hero = (time.monotonic() + 0.20, art)
        else:
            self.pending_hero = None

    def wall_highlight(self, row, immediate=False):
        art = row.get("art") or row.get("grandparentArt") or row.get("parentArt") or ""
        if immediate or not self.wall_art:
            self.pending_wallart = None
            self.wall_art = art
            self.text("wallart", art)
        elif art != self.wall_art:
            self.pending_wallart = (time.monotonic() + 0.20, art)
        else:
            self.pending_wallart = None
        info = facts(row)
        self.text("wallfocus", info)

    def navigate(self, screen):
        # An actor wall reuses the same controls as its parent wall. Preserve
        # just the loaded page windows and cursors, never Kodi control objects.
        focus = self.getFocusId()
        parent = None
        if self.screen == "detail":
            for key in (WALL, SEASONS, EPISODES, 301, 306):
                if key in self.jobs:
                    self.jobs.pop(key)[0].cancel()
            parent = (self.section, self.search, self.sort, self.filter, self.actor, self.actor_id, self.actor_thumb,
                      self.series, self.current, self.sources.copy(),
                      {k: (self.rows[k], self.positions[k]) for k in
                       (WALL, SEASONS, EPISODES, CAST) if k in self.rows})
            # A movie opened from a series actor must not inherit its seasons.
            for key in (SEASONS, EPISODES, CAST):
                self.sources.pop(key, None)
                if self.rows.get(key):
                    self.bind(key, [])
        self.stack.append((self.screen, focus, parent))
        self.screen = screen
        self.text("screen", screen)

    def back(self):
        if not self.stack:
            self.alive = False
            return
        controls = (SEASONS, EPISODES, CAST, 301, 306) if self.screen == "detail" else (WALL,)
        self.screen, self.focus, parent = self.stack.pop()
        self.text("screen", self.screen)
        for control in controls:
            if control in self.jobs:
                self.jobs.pop(control)[0].cancel()
            self.sources.pop(control, None)
            if control in self.rows:
                self.bind(control, [])
        self.pending_art = self.pending_wallart = None
        self.detail_art = ""
        self.text("art", "")
        self.text("empty", "")
        if parent:
            (self.section, self.search, self.sort, self.filter, self.actor, self.actor_id, self.actor_thumb,
             self.series, self.current, self.sources, lists) = parent
            self.wall_header()
            self.text("series", "yes" if self.series else "")
            for key, (rows, pos) in lists.items():
                self.bind(key, rows, pos)
            self.describe(self.current, immediate_art=True)
        elif self.screen == "wall" and self.rows.get(WALL):
            pos = self.positions.get(WALL, 0)
            if 0 <= pos < len(self.rows[WALL]):
                self.wall_highlight(self.rows[WALL][pos], immediate=True)
        elif self.screen == "home":
            self.wall_art = ""
            self.text("wallart", "")
            self.text("wallfocus", "")
        self.focus_on(self.focus)

    def open_wall(self, section=None, search="", actor="", person="", thumb=""):
        self.navigate("wall")
        self.actor, self.actor_id, self.actor_thumb = actor, person, thumb
        self.section = section
        self.search, self.sort, self.filter = search, "", ""
        self.reload_wall()

    def wall_header(self):
        self.text("empty", "")
        self.text("heading", self.section["title"] if self.section else self.actor or self.search)
        self.text("local", "yes" if self.section else "")
        self.text("isactor", "yes" if self.actor else "")
        self.text("actorthumb", self.actor_thumb if self.actor else "")
        action = "清除搜索" if self.section and self.search else "搜索"
        self.text("wallsearch", tr("返回" if self.actor else action))
        self.text("query", "  ·  ".join(x for x in (
            self.search if self.section else "", tr({"title": "标题", "recent": "最近添加",
            "rating": "评分", "year": "年份"}.get(self.sort, "")),
            tr({"watched": "已观看", "unwatched": "未观看", "progress": "继续观看"}.get(self.filter, ""))) if x))

    def reload_wall(self):
        self.pending_wallart = None
        self.wall_art = ""
        self.text("wallart", "")
        self.text("wallfocus", "")
        self.wall_header()
        self.focus_on(203)
        if self.section:
            self.pages(WALL, self.section["type"], self.section["key"])
        else:
            self.pages(WALL, "actor" if self.actor else "search", "")

    def pages(self, control, kind, key, target=None):
        self.bind(control, [])
        source = dict(kind=kind, key=key, start=0, next=0, target=target or {})
        self.sources[control] = source
        self.extend(control, 0)

    def extend(self, control, direction):
        src = self.sources[control]
        size = BATCH[control]
        start = src["next"] if direction > 0 else max(0, src["start"] - size)
        if direction < 0:
            size = src["start"] - start
        if src["kind"] in ("search", "actor"):
            args = ("hub", self.server, src["kind"], str(start), str(size), self.actor or self.search)
            if self.actor_id:
                args += (self.actor_id,)
        else:
            filters = (self.search, self.sort, self.filter, "") if control == WALL else ()
            if not direction and control in (SEASONS, EPISODES):
                field = "parentRatingKey" if control == SEASONS else "ratingKey"
                filters = (src["target"].get(field) or "auto",)
            args = ("shelf" if control == WALL else "page", self.server, src["kind"], src["key"], str(start), str(size), *filters)
        self.submit(control, lambda: read(*args)["page"],
                    lambda page: self.merge(control, page, direction))

    def merge(self, control, page, direction):
        src = self.sources[control]
        fresh = page.get("items") or []
        rows = self.rows[control]
        limit = BATCH[control] * 3
        pos = self.positions.get(control, 0)
        if direction:
            self.selected(control)
            pos = self.positions.get(control, pos)
        if direction < 0:
            # Ignore a late load if a reversal would evict the selected card.
            if pos + len(fresh) >= limit:
                return
            rows = fresh + rows
            pos += len(fresh)
            src["start"] = page["start"]
            if len(rows) > limit:
                rows = rows[:limit]
                src["next"] = src["start"] + len(rows)
        else:
            if pos < len(rows) + len(fresh) - limit:
                return
            src["next"] = page.get("next", 0)
            rows = rows + fresh
            if len(rows) > limit:
                trim = len(rows) - limit
                src["start"] += trim
                rows = rows[trim:]
                pos -= trim
        if not rows:
            if control != WALL or self.screen == "wall":
                self.text("empty", tr("暂无内容"))
            if control == EPISODES:
                self.focus_on(SEASONS)
            return
        if not direction and control != WALL:
            src["start"] = page["start"]
            target = src["target"]
            field = "parentRatingKey" if control == SEASONS else "ratingKey"
            match = next((i for i, r in enumerate(rows) if r["ratingKey"] == (page.get("focusKey") or target.get(field))), None)
            if match is None:
                if control == SEASONS:
                    match = next((i for i, r in enumerate(rows) if r.get("index") != 0 and
                                  (r.get("viewedLeafCount") or 0) < (r.get("leafCount") or 1)), 0)
                else:
                    match = next((i for i, r in enumerate(rows) if r.get("viewOffset")), None)
                    if match is None:
                        match = next((i for i, r in enumerate(rows) if not r.get("viewCount")), 0)
            pos = match
        if control != WALL or self.screen == "wall":
            self.text("empty", "")
        self.bind(control, rows, pos)
        if not direction:
            if control == SEASONS:
                self.season(rows[pos], src["target"])
            elif control == EPISODES:
                self.describe(rows[pos], immediate_art=not self.detail_art)
                self.focus_on(EPISODES)
            elif self.screen == "wall":
                self.wall_highlight(rows[pos], immediate=True)
                self.focus_on(WALL)

    def season(self, row, target=None):
        self.text("empty", "")
        self.focus_on(SEASONS)
        self.describe(self.series)
        self.pages(EPISODES, "episode", row["ratingKey"], target)

    def detail(self, row):
        self.navigate("detail")
        self.text("empty", "")
        # Recent/search results can be individual episodes. Open their
        # series at the exact episode without walking all preceding pages.
        target = None
        if row["type"] == "episode" and row.get("grandparentRatingKey") and row.get("parentRatingKey"):
            target = row
            row = {"type": "show", "ratingKey": target["grandparentRatingKey"],
                   "title": target.get("grandparentTitle") or target["title"],
                   "art": target.get("grandparentArt"), "thumb": target.get("grandparentThumb")}
        self.series = row if row["type"] in ("show", "season") else None
        self.text("series", "yes" if self.series else "")
        self.pending_art = None
        self.detail_art = ""
        self.text("art", "")
        self.describe(row, immediate_art=True)
        if row["type"] == "show":
            self.refresh_title(row["ratingKey"])
            self.pages(SEASONS, "season", row["ratingKey"], target or self.resume_hint.get(row["ratingKey"]))
        elif row["type"] == "season":
            self.bind(SEASONS, [row])
            self.season(row)
        elif row["type"] in ("movie", "episode"):
            self.focus_on(301)
            self.refresh_title(row["ratingKey"])

    def refresh_title(self, key):
        def update(item):
            if self.screen != "detail" or not self.current:
                return
            if self.series and self.series.get("ratingKey") == key:
                self.series.update(item)
                self.describe(self.current, immediate_art=not self.detail_art)
                return
            if self.current.get("ratingKey") != key:
                return
            # Omitted numeric fields mean zero after completing an episode.
            for field in ("viewOffset", "viewCount", "userRating"):
                self.current.pop(field, None)
            self.current.update(item)
            self.describe(self.current, immediate_art=not self.detail_art)
        self.submit(301, lambda: read("item_details", self.server, key)["item"], update)

    def describe(self, row, immediate_art=False):
        self.current = row
        show = self.series or {}
        heading_title = title(row)
        self.text("title", heading_title)
        self.text("longtitle", "yes" if visual_width(heading_title) > 22 else "")
        heading = row.get("grandparentTitle") or show.get("title") or row.get("originalTitle")
        self.text("eyebrow", heading if heading != row["title"] else "")
        self.text("facts", facts(row))
        if row.get("ratingKey") != self.track_key:
            self.track_key = row.get("ratingKey")
            self.tracks, self.version = {}, None
            self.text("audiochoice", "")
            self.text("subtitlechoice", "")
        self.media_info(row, show)
        summary = " ".join((row.get("summary") or show.get("summary") or "").split())
        plot, clipped = short_plot(summary, max_units=54, max_lines=3)
        self.text("plot", plot)
        self.text("clipped", "yes" if clipped else "")
        self.text("play", tr("继续观看") if row.get("viewOffset") else tr("播放"))
        self.text("resuming", "yes" if row.get("viewOffset") else "")
        self.text("restart", tr("从头播放"))
        self.text("playable", "yes" if row["type"] in ("episode", "movie") else "")
        self.text("poster", show.get("thumb") or row.get("thumb"))
        art = row.get("art") or row.get("grandparentArt") or row.get("parentArt") or show.get("art") or ""
        if immediate_art or not self.detail_art:
            self.pending_art = None
            self.detail_art = art
            self.text("art", art)
        elif art != self.detail_art:
            self.pending_art = (time.monotonic() + 0.18, art)
        else:
            self.pending_art = None
        cast = people(row, show)
        if cast != self.rows.get(CAST):
            self.bind(CAST, cast)

    def media_info(self, row, show):
        self.bind(340, badges(row, show))
        versions = row.get("Media") or []
        chosen = next((v for v in versions if v.get("id") == self.version), None)
        media = chosen or (versions[0] if len(versions) == 1 else {})
        res, hdr = quality(media)
        self.text("resolution", res)
        self.text("dynamic", hdr)
        self.text("format", media_format(media))

    def choose_track(self, kind):
        key = self.track_key
        def choose(versions):
            if self.screen != "detail" or self.track_key != key:
                return
            dialog = xbmcgui.Dialog()
            if not versions:
                dialog.notification("PlexBridge", tr("此项目没有可直接播放的单文件版本。"))
                return
            version = next((v for v in versions if v["id"] == self.version), None)
            if not version and len(versions) > 1:
                choice = dialog.select(tr("选择版本"), [facts({"Media": [v]}) for v in versions])
                if choice < 0:
                    return
                version = versions[choice]
            version = version or versions[0]
            streams = [v for v in version.get("streams", []) if v["streamType"] == (2 if kind == "audio" else 3)]
            labels = [tr("自动")] + ([tr("关闭")] if kind == "subtitle" else [])
            ids = [""] + (["off"] if kind == "subtitle" else [])
            for v in streams:
                label = v.get("displayTitle") or v.get("title") or v.get("language") or v.get("codec", "")
                labels.append(label + ("  ·  " + v["title"] if v.get("title") and v["title"] not in label else ""))
                ids.append(str(v["id"]))
            if len(labels) == 1:
                dialog.notification("PlexBridge", tr("无可用音轨"))
                return
            previous = self.tracks.get(kind, "")
            choice = dialog.select(tr("音轨" if kind == "audio" else "字幕"), labels,
                                   preselect=ids.index(previous) if previous in ids else 0)
            if choice < 0:
                return
            self.version = version["id"]
            if choice:
                self.tracks[kind] = ids[choice]
            else:
                self.tracks.pop(kind, None)
            self.text(kind + "choice", labels[choice])
            self.media_info(self.current, self.series or {})
        self.submit(306, lambda: read("play_options", self.server, key)["versions"], choose)

    def onAction(self, action):
        key = action.getId()
        if key in (9, 10, 92, 110):
            self.back()
            return
        if self.focus_request or key not in (1, 2, 3, 4, 5, 6, 104, 105, 107):
            return
        control = self.getFocusId()
        # onFocus fires for the XML default before onInit on a skin reload.
        # Remember navigation here so that transient focus cannot overwrite it.
        self.focus = control
        if control not in self.rows:
            return
        row = self.selected(control)
        if not row:
            return
        if control in (CONTINUE, RECENT):
            self.highlight(row)
        if control == WALL:
            self.wall_highlight(row)
        if control == EPISODES and self.current != row:
            self.describe(row)
        if control in self.sources and control not in self.jobs:
            src, pos = self.sources[control], self.positions[control]
            if pos >= len(self.rows[control]) - MARGIN[control] and src["next"]:
                self.extend(control, 1)
            elif pos < MARGIN[control] and src["start"]:
                self.extend(control, -1)

    def play(self, row, resume=True):
        args = dict(action="play", server=self.server, key=row["ratingKey"],
                    position="resume" if resume else "start")
        if self.screen == "detail" and row["ratingKey"] == self.track_key and self.version:
            args.update(version=self.version, **self.tracks)
        path = ROOT + "?" + urlencode(args)
        item = xbmcgui.ListItem(label=title(row), path=path)
        item.setProperty("IsPlayable", "true")
        item.setProperty("ForceResolvePlugin", "true")
        self.refresh_after_play = True
        xbmc.Player().play(path, item)

    def onClick(self, control):
        if control == 101 or control == 203:
            if control == 203 and self.actor:
                self.back()
                return
            if control == 203 and self.section and self.search:
                self.search = ""
                self.reload_wall()
                return
            term = xbmcgui.Dialog().input(tr("搜索标题"), self.search if control == 203 else "")
            if term.strip():
                if control == 203:
                    self.search = term.strip()
                    self.reload_wall()
                else:
                    self.open_wall(search=term.strip())
        elif control == 103:
            xbmcaddon.Addon().openSettings()
        elif control in (306, 307):
            self.choose_track("audio" if control == 306 else "subtitle")
        elif control in (201, 202):
            options = (("", "默认"), ("title", "标题"), ("year", "年份"), ("recent", "最近添加"), ("rating", "评分")) if control == 201 else (
                ("", "全部"), ("unwatched", "未观看"), ("watched", "已观看"), ("progress", "继续观看"))
            choice = xbmcgui.Dialog().select(tr("排序" if control == 201 else "筛选"), [tr(x[1]) for x in options])
            if choice >= 0:
                if control == 201:
                    self.sort = options[choice][0]
                else:
                    self.filter = options[choice][0]
                self.reload_wall()
        elif control in (301, 305):
            self.play(self.current, control == 301)
        elif control == 302:
            xbmcgui.Dialog().textviewer(title(self.current), self.current.get("summary") or (self.series or {}).get("summary") or facts(self.current))
        elif control == 303:
            self.refresh_after_play = True
            url = ROOT + "?" + urlencode(dict(action="queue_play", server=self.server, source="season",
                         key=self.sources[EPISODES]["key"], first=self.current["ratingKey"]))
            xbmc.executebuiltin("RunPlugin(" + url + ")")
        elif control in self.rows:
            row = self.selected(control)
            if not row:
                return
            if control == LIBRARIES:
                self.open_wall(row)
            elif control == SEASONS:
                self.season(row)
            elif control in (CONTINUE, EPISODES) and row["type"] in ("episode", "movie"):
                self.play(row)
            elif control == CAST:
                self.open_wall(actor=row["tag"], person=row.get("person", ""), thumb=row.get("thumb", ""))
            else:
                self.detail(row)


def main():
    addon = xbmcaddon.Addon()
    try:
        home = bridge.call("home", timeout=15)
    except (OSError, ValueError):
        xbmcgui.Dialog().notification("PlexBridge", tr("读取失败，请重试。"))
        return
    if home.get("status") != "sections":
        xbmc.executebuiltin("ActivateWindow(Videos," + ROOT + ",return)")
        return
    window = Cinema("PlexBridge.xml", xbmcvfs.translatePath(addon.getAddonInfo("path")), "Default", "1080i")
    window.start(home)


if __name__ == "__main__":
    main()
