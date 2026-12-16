"""Full-screen remote UI. Kodi owns focus and rendering, Go owns the catalogue."""
from concurrent.futures import ThreadPoolExecutor
import threading
import time
from urllib.parse import urlencode

import xbmc
import xbmcaddon
import xbmcgui
import xbmcvfs

import bridge
from presentation import people, badges, quality, media_badges, stream_label, stream_row, short_plot, visual_width
from i18n import tr


ROOT = "plugin://plugin.video.cinebridge/"
LIBRARIES, MODAL, CONTINUE, RECENT = 100, 102, 110, 120
WALL, JUMP, SCRUB, SEASONS, EPISODES, CAST, RELATED = 200, 204, 205, 310, 320, 330, 350
SCRUB_STEPS = 27
WALL_DENSITIES = (6, 7, 8, 9, 10)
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
    elif control == MODAL:
        item = xbmcgui.ListItem(label=row.get("label", ""), label2=row.get("sub", ""), offscreen=True)
        if row.get("checked"):
            item.setProperty("checked", "1")
        if row.get("accent"):
            item.setProperty("accent", "1")
        if row.get("centered"):
            item.setProperty("centered", "1")
        return item
    elif control == JUMP:
        return xbmcgui.ListItem(label=row.get("key", "#"), offscreen=True)
    elif control == SCRUB:
        return xbmcgui.ListItem(label="", offscreen=True)
    elif control == CAST:
        label, extra = row.get("tag", ""), row.get("role", "")
    elif control == CONTINUE:
        label = row.get("grandparentTitle") or label
        extra = title(row) if row["type"] == "episode" else facts(row)
    elif control == EPISODES:
        label = "%02d   %s" % (row.get("index", 0), row["title"])
        extra = tr("{n} 分钟").format(n=round(row["duration"] / 60000)) if row.get("duration") else ""
    elif row.get("type") == "season" and control == RECENT:
        if row.get("parentTitle"):
            label, extra = row["parentTitle"], row.get("title", "")
        else:
            extra = ""
    elif row.get("type") == "episode":
        label = row.get("grandparentTitle") or label
        if control == RECENT:
            extra = ""
    elif control == RECENT:
        extra = ""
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
    elif row.get("viewCount") or (row.get("leafCount") and (row.get("viewedLeafCount") or 0) >= row["leafCount"]):
        item.setProperty("watched", "1")
    return item


def season_progress_text(season, episodes=None, total=None, complete=False):
    count = int((season or {}).get("leafCount") or 0)
    watched = int((season or {}).get("viewedLeafCount") or 0) if count > 0 else None
    if count <= 0 and complete and episodes:
        count = len(episodes)
        watched = sum(1 for row in episodes if row.get("viewCount"))
    elif count <= 0 and total:
        count = int(total)
    if count <= 0:
        return ""
    if watched is None:
        return tr("共 {total} 集").format(total=count)
    watched = max(0, min(count, watched))
    if watched >= count:
        return tr("已看完 · {total} 集").format(total=count)
    if watched > 0:
        return tr("已看 {watched} / {total} 集").format(watched=watched, total=count)
    return tr("共 {total} 集").format(total=count)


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
        self.actor = self.search = self.sort = self.filter = self.genre = self.genre_title = ""
        self.actor_thumb = ""
        self.rows = {}
        self.positions = {}
        self.sources = {}
        self.jobs = {}
        self._lock = threading.RLock()
        self.focus = LIBRARIES
        self.focus_request = None
        self.modal = None
        self.modal_seq = 0
        self.toast_until = 0
        self.busy_since = 0
        self.back_exit_until = 0
        self.alive = True
        self.ready = False
        self.initialized = False
        self.pending_art = self.pending_hero = self.pending_wallart = self.pending_cast = self.pending_opts = self.pending_scrub = None
        try:
            saved_cols = int(xbmcaddon.Addon().getSetting("wall_columns") or "7")
        except (ValueError, RuntimeError):
            saved_cols = 7
        self.wall_cols = saved_cols if saved_cols in WALL_DENSITIES else 7
        self.wall_total = 0
        self.wall_refocus = True
        self.hero_art = self.detail_art = self.wall_art = ""
        self.actor_id = ""
        self.track_key = None
        self.tracks = {}
        self.version = None
        self.default_version = None
        self.default_tracks = {}
        self.cached_versions = []
        self.active_audio_stream = None
        self.current = None
        self.series = None
        self.active_season = None
        self.resume_hint = {}
        self.refresh_after_play = False
        monitor = xbmc.Monitor()
        # Only socket reads run in workers. Window changes stay on this thread.
        self.pool = ThreadPoolExecutor(max_workers=2, thread_name_prefix="CineBridge browse")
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
                with self._lock:
                    req = self.focus_request
                if req:
                    target, deadline = req
                    if xbmc.getCondVisibility("Control.IsVisible(%d)" % target):
                        self.setFocusId(target)
                        with self._lock:
                            if self.focus_request == req:
                                self.focus_request = None
                    elif time.monotonic() >= deadline:
                        fallback = self._fallback_focus()
                        with self._lock:
                            if self.focus_request == req:
                                self.focus_request = None
                        if fallback and xbmc.getCondVisibility("Control.IsVisible(%d)" % fallback):
                            self.focus = fallback
                            self.setFocusId(fallback)
                self.drain()
                now = time.monotonic()
                with self._lock:
                    ph = self.pending_hero if self.pending_hero and now >= self.pending_hero[0] else None
                    if ph:
                        self.pending_hero = None
                    pa = self.pending_art if self.pending_art and now >= self.pending_art[0] else None
                    if pa:
                        self.pending_art = None
                    pw = self.pending_wallart if self.pending_wallart and now >= self.pending_wallart[0] else None
                    if pw:
                        self.pending_wallart = None
                    pc = self.pending_cast if self.pending_cast and now >= self.pending_cast[0] else None
                    if pc:
                        self.pending_cast = None
                    po = self.pending_opts if self.pending_opts and now >= self.pending_opts[0] else None
                    if po:
                        self.pending_opts = None
                    ps = self.pending_scrub if self.pending_scrub and now >= self.pending_scrub[0] else None
                    if ps:
                        self.pending_scrub = None
                if ph:
                    self.hero_art = ph[1] or ""
                    self.text("hero", self.hero_art)
                if pa:
                    self.detail_art = pa[1] or ""
                    self.text("art", self.detail_art)
                if pw:
                    self.wall_art = pw[1] or ""
                    self.text("wallart", self.wall_art)
                    self.text("walllogo", pw[2] or "")
                if pc:
                    cast = pc[1]
                    if self.screen == "detail" and cast != self.rows.get(CAST):
                        self.bind(CAST, cast)
                if po:
                    self.load_play_options(po[1])
                if ps and self.screen == "wall":
                    self.commit_rail_jump(ps[1], refocus_wall=False)
                if self.toast_until and now >= self.toast_until:
                    self.toast_until = 0
                    self.text("toast", "")
        finally:
            self.alive = False
            with self._lock:
                futures = [future for future, _ in self.jobs.values()]
                self.jobs.clear()
            for future in futures:
                future.cancel()
            self.pool.shutdown(wait=False, cancel_futures=True)
            if self.ready and xbmcgui.getCurrentWindowId() == self.window_id:
                self.close()

    def _fallback_focus(self):
        if self.modal:
            return MODAL
        if self.screen == "home":
            return LIBRARIES if self.rows.get(LIBRARIES) else 101
        if self.screen == "wall":
            return WALL if self.rows.get(WALL) else 203
        if self.screen == "detail":
            if self.rows.get(EPISODES):
                return EPISODES
            if self.rows.get(SEASONS):
                return SEASONS
            if self.current and self.current.get("type") in ("movie", "episode"):
                return 301
            if self.rows.get(CAST):
                return CAST
            if self.rows.get(RELATED):
                return RELATED
            return 302
        return 101

    def focus_on(self, control):
        # Set focus after Kodi has processed visibility changes and list binding.
        with self._lock:
            self.focus = control
            self.focus_request = (control, time.monotonic() + 0.8)

    def text(self, key, value):
        self.setProperty("pb." + key, str(value or ""))

    def toast(self, message, duration=2.4):
        self.text("toast", message)
        self.toast_until = time.monotonic() + duration

    def open_modal(self, title_text, items, on_select, preselect=0, subtitle="", mode="list", body="", keep_focus=False, anchor="center", skin="pb-glass-popover.png"):
        norm = [x if isinstance(x, dict) else {"label": str(x)} for x in items]
        ret = self.modal["return_focus"] if (self.modal and keep_focus) else (self.getFocusId() or self.focus)
        if ret == MODAL:
            ret = self.focus
        if mode == "text":
            anchor = "text"
        rows_bucket = str(max(2, min(6, len(norm))))
        self.modal = dict(mode=mode, items=norm, on_select=on_select, return_focus=ret, anchor=anchor)
        self.text("modal_mode", mode)
        self.text("modal_anchor", anchor)
        self.text("modal_rows", rows_bucket)
        self.text("modal_skin", skin)
        self.text("modal_title", title_text)
        self.text("modal_sub", subtitle)
        self.text("modal_body", body)
        self.text("modal", "yes")
        self.bind(MODAL, norm, preselect)
        self.focus_on(MODAL)

    def open_text_modal(self, title_text, body, subtitle="", keep_focus=False):
        self.open_modal(
            title_text,
            [{"label": tr("关闭"), "centered": True, "accent": True}],
            lambda _idx: self.close_modal(),
            preselect=0,
            subtitle=subtitle,
            mode="text",
            body=body,
            keep_focus=keep_focus,
            anchor="text",
        )

    def close_modal(self, refocus=True):
        self.modal_seq += 1
        if not self.modal:
            return
        ret = self.modal["return_focus"]
        self.modal = None
        self.text("modal", "")
        self.text("modal_mode", "")
        self.text("modal_anchor", "")
        self.text("modal_rows", "")
        self.text("modal_skin", "")
        self.text("modal_title", "")
        self.text("modal_sub", "")
        self.text("modal_body", "")
        self.bind(MODAL, [])
        if refocus and ret:
            self.focus_on(ret)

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
                           ("filter", "筛选"), ("info", "详情"), ("cast", "演职人员"), ("related", "相关推荐"),
                           ("continue", "继续观看"), ("recent", "最近添加"), ("queue", "连播")):
            self.text(key, tr(label))
        self.text("server", self.home.get("name"))
        self.text("cols", str(self.wall_cols))
        self.submit("avatar", lambda: read("avatar", self.server).get("path"),
                    lambda path: self.text("avatar", path))
        self.text("screen", "home")
        self.bind(LIBRARIES, self.home.get("sections", []))
        self.focus_on(LIBRARIES if self.rows[LIBRARIES] else 101)
        self.load_home()

    def submit(self, control, fn, done):
        with self._lock:
            old = self.jobs.pop(control, None)
            if old:
                old[0].cancel()
            if not self.jobs:
                self.busy_since = time.monotonic()
            self.jobs[control] = (self.pool.submit(fn), done)

    def _cancel_jobs(self, keys):
        with self._lock:
            for key in keys:
                old = self.jobs.pop(key, None)
                if old:
                    old[0].cancel()

    def drain(self):
        ready = []
        with self._lock:
            for control, (future, done) in list(self.jobs.items()):
                if not future.done() or self.jobs.get(control, (None,))[0] is not future:
                    continue
                self.jobs.pop(control, None)
                ready.append((control, future, done))
            has_jobs = bool(self.jobs)
        for control, future, done in ready:
            try:
                result = future.result()
            except (OSError, ValueError, KeyError, RuntimeError):
                if control in (CONTINUE, RECENT):
                    self.text(str(control), tr("暂时无法加载"))
                elif control in (307, JUMP, RELATED, "avatar"):
                    pass
                else:
                    self.toast(tr("读取失败，请重试。"))
                continue
            try:
                done(result)
            except (KeyError, ValueError, RuntimeError, TypeError):
                pass
        if self.busy_since and not has_jobs:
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
        if not rows and self.screen == "home":
            with self._lock:
                req_target = self.focus_request[0] if self.focus_request else None
            if self.focus == control or req_target == control or self.getFocusId() == control:
                alt = RECENT if control == CONTINUE and self.rows.get(RECENT) else (
                    LIBRARIES if self.rows.get(LIBRARIES) else 101)
                self.focus_on(alt)
        if rows and (control == CONTINUE or not self.rows.get(CONTINUE)):
            self.highlight(rows[self.positions[control]])
        if control == CONTINUE:
            self.resume_hint = {r["grandparentRatingKey"]: r for r in reversed(rows)
                                if r.get("grandparentRatingKey") and r["type"] == "episode"}

    def highlight(self, row, immediate=False):
        name = row.get("grandparentTitle") or row.get("parentTitle") or row["title"]
        self.text("feature", name)
        herologo = row.get("clearLogo") or ""
        self.text("herologo", herologo)
        if row["type"] == "episode":
            info = title(row)
        elif row["type"] == "season":
            info = "  ·  ".join(x for x in (row.get("title"), facts(row)) if x)
        else:
            info = facts(row)
        if herologo and name:
            prefix = f"[B][COLOR FFF5F7FA]{name}[/COLOR][/B]"
            info = f"{prefix}   ·   {info}" if info else prefix
        self.text("featureinfo", info)
        art = row.get("grandparentArt") or row.get("art") or row.get("parentArt") or ""
        if immediate or not self.hero_art:
            self.pending_hero = None
            self.hero_art = art
            self.text("hero", art)
        elif art != self.hero_art:
            self.pending_hero = (time.monotonic() + 0.12, art)
        else:
            self.pending_hero = None

    def wall_highlight(self, row, immediate=False):
        art = row.get("art") or row.get("grandparentArt") or row.get("parentArt") or row.get("thumb") or ""
        logo = row.get("clearLogo") or ""
        if immediate or not self.wall_art:
            self.pending_wallart = None
            self.wall_art = art
            self.text("wallart", art)
            self.text("walllogo", logo)
        elif art != self.wall_art or logo:
            self.pending_wallart = (time.monotonic() + 0.12, art, logo)
        else:
            self.pending_wallart = None

    def navigate(self, screen):
        # An actor wall reuses the same controls as its parent wall. Preserve
        # just the loaded page windows and cursors, never Kodi control objects.
        focus = self.getFocusId()
        parent = None
        if self.screen == "detail":
            with self._lock:
                self.pending_opts = None
            self._cancel_jobs((WALL, JUMP, SEASONS, EPISODES, RELATED, "details", 306, 307))
            parent = (self.section, self.search, self.sort, self.filter, self.genre, self.genre_title,
                      self.actor, self.actor_id, self.actor_thumb, self.wall_total,
                      self.series, self.active_season, self.current, self.sources.copy(),
                      {k: (self.rows[k], self.positions[k]) for k in
                       (WALL, JUMP, SCRUB, SEASONS, EPISODES, CAST, RELATED) if k in self.rows})
            # A movie opened from a series actor must not inherit its seasons.
            for key in (SEASONS, EPISODES, CAST, RELATED):
                self.sources.pop(key, None)
                if self.rows.get(key):
                    self.bind(key, [])
        self.modal_seq += 1
        self.back_exit_until = 0
        self.stack.append((self.screen, focus, parent))
        self.screen = screen
        self.text("screen", screen)

    def back(self):
        if not self.stack:
            focus = self.getFocusId()
            if focus in (CONTINUE, RECENT):
                self.back_exit_until = 0
                self.focus_on(LIBRARIES if self.rows.get(LIBRARIES) else 101)
                return
            now = time.monotonic()
            if now < self.back_exit_until:
                self.alive = False
            else:
                self.back_exit_until = now + 2.5
                self.toast(tr("再按一次返回退出"), 2.0)
            return
        self.modal_seq += 1
        self.back_exit_until = 0
        controls = (SEASONS, EPISODES, CAST, RELATED, "details", 306, 307) if self.screen == "detail" else (WALL, JUMP, SCRUB)
        self.screen, self.focus, parent = self.stack.pop()
        self.text("screen", self.screen)
        self._cancel_jobs(controls)
        for control in controls:
            self.sources.pop(control, None)
            if control in self.rows:
                self.bind(control, [])
        with self._lock:
            self.pending_art = self.pending_wallart = self.pending_cast = self.pending_opts = self.pending_scrub = None
        self.detail_art = ""
        self.text("art", "")
        self.text("empty", "")
        if parent:
            (self.section, self.search, self.sort, self.filter, self.genre, self.genre_title,
             self.actor, self.actor_id, self.actor_thumb, self.wall_total,
             self.series, self.active_season, self.current, self.sources, lists) = parent
            self.wall_header()
            self.text("series", "yes" if self.series else "")
            for key, (rows, pos) in lists.items():
                self.bind(key, rows, pos)
            ep_src = self.sources.get(EPISODES) or {}
            ep_rows = self.rows.get(EPISODES)
            self.text("season_progress", season_progress_text(
                self.active_season, ep_rows,
                complete=bool(ep_rows) and ep_src.get("start", 0) == 0 and not ep_src.get("next")))
            self.describe(self.current, immediate_art=True)
        elif self.screen == "wall" and self.rows.get(WALL):
            src = self.sources.get(WALL) or {}
            self.text("wall_prev", "yes" if src.get("start", 0) > 0 else "")
            pos = self.positions.get(WALL, 0)
            if 0 <= pos < len(self.rows[WALL]):
                self.wall_highlight(self.rows[WALL][pos], immediate=True)
        elif self.screen == "home":
            self.wall_art = ""
            self.text("wallart", "")
            self.text("walllogo", "")
            self.text("wallfocus", "")
            self.text("wall_prev", "")
        self.focus_on(self.focus)

    def open_wall(self, section=None, search="", actor="", person="", thumb=""):
        self.navigate("wall")
        self.actor, self.actor_id, self.actor_thumb = actor, person, thumb
        self.section = section
        self.search = search
        self.sort = self.filter = self.genre = self.genre_title = ""
        self.reload_wall()

    def wall_header(self):
        self.text("empty", "")
        self.text("heading", self.section["title"] if self.section else self.actor or self.search)
        self.text("local", "yes" if self.section else "")
        self.text("isactor", "yes" if self.actor else "")
        self.text("actorthumb", self.actor_thumb if self.actor else "")
        self.text("has_sort", "yes" if self.sort else "")
        self.text("has_filter", "yes" if (self.filter or self.genre) else "")
        self.text("has_wallsearch", "yes" if (self.section and self.search) else "")
        action = "清除搜索" if self.section and self.search else "搜索"
        self.text("wallsearch", tr("返回" if self.actor else action))
        self.text("query", "  ·  ".join(x for x in (
            self.search if self.section else "", self.genre_title if self.section else "",
            tr({"title": "标题", "recent": "最近添加", "rating": "评分", "year": "年份"}.get(self.sort, "")),
            tr({"watched": "已观看", "unwatched": "未观看"}.get(self.filter, ""))) if x))

    def reload_wall(self):
        self.pending_wallart = self.pending_scrub = None
        self.wall_art = ""
        self.wall_total = 0
        self.wall_refocus = True
        self.text("wallart", "")
        self.text("walllogo", "")
        self.text("wallfocus", "")
        self.text("wall_prev", "")
        self.text("jump_loupe", "")
        self.text("scrub_label", "")
        self.bind(JUMP, [])
        self.bind(SCRUB, [])
        self.wall_header()
        self.focus_on(203)
        if self.section:
            self.pages(WALL, self.section["type"], self.section["key"])
            if self.sort in ("", "title"):
                self.load_jump_index()
        else:
            self.pages(WALL, "actor" if self.actor else "search", "")

    def load_jump_index(self):
        sec = self.section
        if not sec:
            return
        args = ("letters", self.server, sec["type"], sec["key"], self.search, self.sort, self.filter, self.genre)
        def done(reply):
            if self.screen != "wall" or self.section != sec or self.sort not in ("", "title"):
                return
            letters = reply.get("letters") or []
            if reply.get("total") is not None:
                self.wall_total = reply["total"]
                self.ensure_scrub()
            if len(letters) > 1:
                self.bind(JUMP, letters)
                self.sync_wall_rail()
            else:
                self.bind(JUMP, [])
        self.submit(JUMP, lambda: read(*args), done)

    def wall_batch(self):
        return (50 // self.wall_cols) * self.wall_cols

    def set_wall_cols(self, cols):
        if cols not in WALL_DENSITIES:
            return
        self.wall_cols = cols
        self.text("cols", str(cols))
        try:
            xbmcaddon.Addon().setSetting("wall_columns", str(cols))
        except RuntimeError:
            pass
        if self.screen == "wall" and self.rows.get(WALL):
            pos = self.positions.get(WALL, 0)
            self.bind(WALL, self.rows[WALL], pos)
            self.ensure_scrub()

    def choose_density(self, keep_focus=False):
        items = [{"label": tr("{n} 列").format(n=n), "checked": n == self.wall_cols} for n in WALL_DENSITIES]
        pre = WALL_DENSITIES.index(self.wall_cols)
        def picked(idx):
            if 0 <= idx < len(WALL_DENSITIES):
                self.set_wall_cols(WALL_DENSITIES[idx])
                self.close_modal()
        self.open_modal(tr("每行海报数"), items, picked, preselect=pre, keep_focus=keep_focus, anchor="top")

    def ensure_scrub(self):
        if self.wall_total > self.wall_batch():
            if len(self.rows.get(SCRUB) or []) != SCRUB_STEPS:
                self.bind(SCRUB, [{"step": i} for i in range(SCRUB_STEPS)])
        elif self.rows.get(SCRUB):
            self.bind(SCRUB, [])

    def sync_wall_rail(self):
        src = self.sources.get(WALL)
        if not src:
            return
        pos = self.positions.get(WALL, 0)
        global_idx = src.get("start", 0) + pos
        letters = self.rows.get(JUMP) or []
        if letters and self.getFocusId() != JUMP:
            active_i = 0
            for i, entry in enumerate(letters):
                if entry["offset"] <= global_idx:
                    active_i = i
                else:
                    break
            if self.positions.get(JUMP) != active_i:
                self.positions[JUMP] = active_i
                try:
                    self.getControl(JUMP).selectItem(active_i)
                except RuntimeError:
                    pass
            self.text("jump_loupe", letters[active_i]["key"])
        if self.wall_total > self.wall_batch() and self.rows.get(SCRUB) and self.getFocusId() != SCRUB:
            step = min(SCRUB_STEPS - 1, max(0, round(global_idx * (SCRUB_STEPS - 1) / max(1, self.wall_total - 1))))
            if self.positions.get(SCRUB) != step:
                self.positions[SCRUB] = step
                try:
                    self.getControl(SCRUB).selectItem(step)
                except RuntimeError:
                    pass

    def jump_wall(self, offset, refocus_wall=True):
        src = self.sources.get(WALL)
        if not src:
            return
        max_start = max(0, self.wall_total - 1) if self.wall_total else offset
        offset = max(0, min(offset, max_start))
        self.wall_refocus = refocus_wall
        self.pages(WALL, src["kind"], src["key"], start=offset, clear=False)

    def commit_rail_jump(self, source, refocus_wall=False):
        if source == JUMP:
            row = self.selected(JUMP)
            if row:
                self.jump_wall(row["offset"], refocus_wall=refocus_wall)
        elif source == SCRUB and self.wall_total > 0:
            self.selected(SCRUB)
            step = self.positions.get(SCRUB, 0)
            offset = round(step * max(0, self.wall_total - self.wall_cols) / max(1, SCRUB_STEPS - 1))
            self.text("scrub_label", f"{offset + 1} / {self.wall_total}")
            self.jump_wall(offset, refocus_wall=refocus_wall)

    def pages(self, control, kind, key, target=None, start=0, clear=True):
        if clear:
            self.bind(control, [])
        source = dict(kind=kind, key=key, start=start, next=start, target=target or {})
        self.sources[control] = source
        self.extend(control, 0)

    def extend(self, control, direction):
        src = self.sources[control]
        size = self.wall_batch() if control == WALL else BATCH[control]
        if direction > 0:
            start = src["next"]
        elif direction < 0:
            start = max(0, src["start"] - size)
            size = src["start"] - start
        else:
            start = src["start"]
        if src["kind"] in ("search", "actor"):
            args = ("hub", self.server, src["kind"], str(start), str(size), self.actor or self.search)
            if self.actor_id:
                args += (self.actor_id,)
        else:
            filters = (self.search, self.sort, self.filter, self.genre) if control == WALL else ()
            if not direction and control in (SEASONS, EPISODES):
                field = "parentRatingKey" if control == SEASONS else "ratingKey"
                filters = (src["target"].get(field) or "auto",)
            args = ("shelf" if control == WALL else "page", self.server, src["kind"], src["key"], str(start), str(size), *filters)
        self.submit(control, lambda: read(*args)["page"],
                    lambda page, s=src: self.merge(control, page, direction, s))

    def merge(self, control, page, direction, expected_src=None):
        src = self.sources.get(control)
        if src is None or (expected_src is not None and src is not expected_src):
            return
        fresh = page.get("items") or []
        rows = self.rows.get(control, [])
        limit = (self.wall_batch() if control == WALL else BATCH[control]) * 3
        pos = self.positions.get(control, 0)
        if direction:
            self.selected(control)
            pos = self.positions.get(control, pos)
        else:
            rows = []
            pos = 0
            src["start"] = page.get("start", src["start"])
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
            elif control == SEASONS and self.screen == "detail":
                self.focus_on(CAST if self.rows.get(CAST) else (RELATED if self.rows.get(RELATED) else 302))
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
        if control == WALL and self.screen == "wall":
            self.text("wall_prev", "yes" if src.get("start", 0) > 0 else "")
        if not direction:
            if control == SEASONS:
                self.season(rows[pos], src["target"])
            elif control == EPISODES:
                self.text("season_progress", season_progress_text(
                    self.active_season, rows, page.get("total"),
                    complete=src["start"] == 0 and not src["next"]))
                self.describe(rows[pos], immediate_art=not self.detail_art)
                self.focus_on(EPISODES)
            elif self.screen == "wall":
                if page.get("total") is not None:
                    self.wall_total = page["total"]
                    self.ensure_scrub()
                self.wall_highlight(rows[pos], immediate=True)
                self.sync_wall_rail()
                if self.wall_refocus:
                    self.focus_on(WALL)
                self.wall_refocus = True
        elif control == WALL and self.screen == "wall":
            self.sync_wall_rail()

    def season(self, row, target=None):
        self.active_season = row
        self.text("season_progress", season_progress_text(row))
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
                   "art": target.get("grandparentArt"), "thumb": target.get("grandparentThumb"),
                   "clearLogo": target.get("clearLogo") or ""}
        elif row["type"] == "season" and row.get("parentRatingKey"):
            target = {"parentRatingKey": row["ratingKey"]}
            row = {"type": "show", "ratingKey": row["parentRatingKey"],
                   "title": row.get("parentTitle") or row["title"],
                   "art": row.get("parentArt") or row.get("art"), "thumb": row.get("parentThumb") or row.get("thumb"),
                   "clearLogo": row.get("clearLogo") or ""}
        self.series = row if row["type"] in ("show", "season") else None
        self.active_season = row if row["type"] == "season" else None
        self.text("series", "yes" if self.series else "")
        self.text("season_progress", season_progress_text(self.active_season))
        self.pending_art = self.pending_cast = self.pending_opts = None
        self.detail_art = ""
        self.text("art", "")
        self.text("logo", "")
        self.text("credits_line", "")
        self.bind(RELATED, [])
        self.describe(row, immediate_art=True)
        if row["type"] == "show":
            self.refresh_title(row["ratingKey"])
            self.load_related(row["ratingKey"])
            self.pages(SEASONS, "season", row["ratingKey"], target or self.resume_hint.get(row["ratingKey"]))
        elif row["type"] == "season":
            self.bind(SEASONS, [row])
            self.season(row)
        elif row["type"] in ("movie", "episode"):
            self.focus_on(301)
            self.refresh_title(row["ratingKey"])
            if row["type"] == "movie":
                self.load_related(row["ratingKey"])

    def load_related(self, key):
        def done(reply):
            if self.screen != "detail":
                return
            active_key = (self.series or self.current or {}).get("ratingKey")
            if active_key != key:
                return
            items = (reply.get("page") or {}).get("items") or []
            self.bind(RELATED, items)
        self.submit(RELATED, lambda: read("related", self.server, key), done)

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
        self.submit("details", lambda: read("item_details", self.server, key)["item"], update)

    def describe(self, row, immediate_art=False):
        self.current = row
        show = self.series or {}
        heading_title = title(row)
        self.text("title", heading_title)
        self.text("longtitle", "yes" if visual_width(heading_title) > 22 else "")
        heading = row.get("grandparentTitle") or show.get("title") or row.get("originalTitle")
        self.text("eyebrow", heading if heading != row["title"] else "")
        logo = row.get("clearLogo") or show.get("clearLogo") or ""
        self.text("logo", logo)
        self.update_facts(row, show, logo)
        # Concise Apple TV+ editorial credits line (Director · Starring)
        cred_parts = []
        directors = [d["tag"] for d in (row.get("Director") or show.get("Director") or [])[:2] if d.get("tag")]
        if directors:
            cred_parts.append(tr("导演") + "  " + " / ".join(directors))
        lead_cast = [r["tag"] for r in (row.get("Role") or show.get("Role") or [])[:3] if r.get("tag")]
        if lead_cast:
            cred_parts.append(tr("主演") + "  " + " / ".join(lead_cast))
        self.text("credits_line", "    ·    ".join(cred_parts))
        watched = bool(row.get("viewCount"))
        self.text("is_watched", "yes" if watched else "")
        self.text("watch_label", tr("标为未观看") if watched else tr("标为已观看"))
        self.text("is_rated", "yes" if row.get("userRating") else "")
        self.text("rate_label", tr("设置评分"))
        if row.get("ratingKey") != self.track_key:
            self.track_key = row.get("ratingKey")
            self.tracks, self.version = {}, None
            self.default_version, self.default_tracks = None, {}
            self.cached_versions, self.active_audio_stream = [], None
            self.text("audiochoice", "")
            self.text("subtitlechoice", "")
            self.text("has_audiochoice", "")
            self.text("has_subtitlechoice", "")
            self.text("audio_active", tr("音轨"))
            self.text("sub_active", tr("字幕"))
            if row["type"] in ("movie", "episode") and self.track_key:
                if immediate_art:
                    self.pending_opts = None
                    self.load_play_options(self.track_key)
                else:
                    self.pending_opts = (time.monotonic() + 0.22, self.track_key)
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
            if immediate_art or not self.rows.get(CAST):
                self.pending_cast = None
                self.bind(CAST, cast)
            else:
                self.pending_cast = (time.monotonic() + 0.18, cast)
        else:
            self.pending_cast = None

    def update_facts(self, row, show, logo):
        line = facts(row)
        if logo:
            name = (show.get("title") if self.series else row.get("title")) or ""
            if name:
                prefix = f"[B][COLOR FFF5F7FA]{name}[/COLOR][/B]"
                line = f"{prefix}   ·   {line}" if line else prefix
        self.text("facts", line)

    def load_play_options(self, key):
        def apply(reply):
            if self.screen != "detail" or self.track_key != key:
                return
            logo = reply.get("clearLogo") or ""
            if logo:
                if self.series:
                    self.series["clearLogo"] = logo
                elif self.current:
                    self.current["clearLogo"] = logo
                self.text("logo", logo)
                if self.current:
                    self.update_facts(self.current, self.series or {}, logo)
            self.cached_versions = reply.get("versions") or []
            self.update_active_tracks()
        self.submit(307, lambda: read("play_options", self.server, key), apply)

    def update_active_tracks(self):
        versions = self.cached_versions
        if not versions:
            self.text("audio_active", tr("音轨"))
            self.text("sub_active", tr("字幕"))
            return
        version = next((v for v in versions if v["id"] == self.version), None) or versions[0]
        streams = version.get("streams") or []
        audios = [s for s in streams if s.get("streamType") == 2]
        subs = [s for s in streams if s.get("streamType") == 3]
        audio_sel = self.tracks.get("audio")
        audio_s = next((s for s in audios if str(s["id"]) == audio_sel), None) if audio_sel else None
        if not audio_s:
            audio_s = next((s for s in audios if s.get("selected")), None) or (audios[0] if audios else None)
        sub_sel = self.tracks.get("subtitle")
        if sub_sel == "off":
            sub_s = None
            sub_text = tr("关闭")
        elif sub_sel:
            sub_s = next((s for s in subs if str(s["id"]) == sub_sel), None)
            sub_text = stream_label(sub_s, "subtitle") if sub_s else tr("关闭")
        else:
            sub_s = next((s for s in subs if s.get("selected")), None)
            sub_text = stream_label(sub_s, "subtitle") if sub_s else (tr("关闭") if subs else tr("无字幕"))
        self.text("audio_active", stream_label(audio_s, "audio") if audio_s else tr("无音轨"))
        self.text("sub_active", sub_text)
        if len(versions) == 1 and not self.version:
            self.default_version = version["id"]
            defaults = {}
            if audio_s:
                defaults["audio"] = str(audio_s["id"])
            if subs:
                defaults["subtitle"] = str(sub_s["id"]) if sub_s else "off"
            self.default_tracks = defaults
        else:
            self.default_version, self.default_tracks = None, {}
        self.active_audio_stream = audio_s
        if self.current:
            self.media_info(self.current, self.series or {})

    def media_info(self, row, show):
        score_rows = badges(row, show)[:8]
        self.text("has340", "yes" if score_rows else "")
        for i in range(8):
            prefix = f"r{i}."
            if i < len(score_rows):
                item = score_rows[i]
                self.text(prefix + "icon", item["icon"])
                self.text(prefix + "wide", "yes" if item["icon"] in ("pb-imdb.png", "pb-tmdb.png") else "")
                self.text(prefix + "val", item["title"])
                self.text(prefix + "series", "yes" if item["series"] else "")
                self.text(prefix + "more", "yes" if i + 1 < len(score_rows) else "")
            else:
                for k in ("icon", "wide", "val", "series", "more"):
                    self.text(prefix + k, "")
        versions = row.get("Media") or []
        chosen = next((v for v in versions if v.get("id") == self.version), None)
        media = chosen or (versions[0] if len(versions) == 1 else {})
        if not media and self.cached_versions:
            media = next((v for v in self.cached_versions if v.get("id") == self.version), None) or self.cached_versions[0]
        res, hdr = quality(media)
        vcodec, acodec, channels = media_badges(media, self.active_audio_stream)
        self.text("resolution", res)
        self.text("dynamic", hdr)
        self.text("vcodec", vcodec)
        self.text("acodec", acodec)
        self.text("channels", channels)
        if acodec in ("pb-a-atmos.png", "pb-a-truehd.png", "pb-a-ddp.png", "pb-a-dd.png"):
            audio_pill = "pb-pill-dolby.png"
        elif acodec in ("pb-a-dtshdma.png", "pb-a-dtsx.png", "pb-a-dts.png"):
            audio_pill = "pb-pill-dts.png"
        else:
            audio_pill = "pb-glass-pill.png"
        self.text("audio_pill", audio_pill)
        self.text("has_specs", "yes" if any((res, hdr, vcodec, acodec, channels)) else "")
        self.text("format", media_format(media))

    def choose_track(self, kind):
        key = self.track_key
        def choose(versions):
            if self.screen != "detail" or self.track_key != key:
                return
            self.cached_versions = versions
            if not versions:
                self.toast(tr("此项目没有可直接播放的单文件版本。"))
                return

            def open_version_picker(on_picked, keep_focus=False):
                items = []
                pre = 0
                for i, v in enumerate(versions):
                    is_cur = v["id"] == self.version
                    if is_cur:
                        pre = i
                    items.append({"label": facts({"Media": [v]}) or f"#{v['id']}", "checked": is_cur})
                def picked(idx):
                    if 0 <= idx < len(versions):
                        on_picked(versions[idx])
                self.open_modal(tr("选择版本"), items, picked, preselect=pre, keep_focus=keep_focus)

            def open_stream_picker(version, keep_focus=False):
                streams = [v for v in version.get("streams", []) if v["streamType"] == (2 if kind == "audio" else 3)]
                previous = self.tracks.get(kind, "")
                active_id = previous or self.default_tracks.get(kind, "")
                items = [{"label": tr("自动"), "sub": tr("默认"), "checked": previous == ""}]
                ids = [""]
                raw_labels = [tr("自动")]
                if kind == "subtitle":
                    items.append({"label": tr("关闭"), "checked": previous == "off"})
                    ids.append("off")
                    raw_labels.append(tr("关闭"))
                for v in streams:
                    sid = str(v["id"])
                    main, meta = stream_row(v, kind)
                    tags = [meta] if meta else []
                    if v.get("selected") and not previous:
                        tags.append(tr("当前"))
                    items.append({"label": main, "sub": " · ".join(tags), "checked": previous == sid})
                    ids.append(sid)
                    raw_labels.append(main)
                if len(ids) == 1 and len(versions) <= 1:
                    self.toast(tr("无可用音轨" if kind == "audio" else "无可用字幕"))
                    return
                if len(versions) > 1:
                    items.append({"label": tr("选择版本"), "sub": media_format(version), "accent": True})
                    ids.append("__version__")
                    raw_labels.append(tr("选择版本"))
                pre = ids.index(previous) if previous in ids else 0
                sub_parts = []
                if version and version.get("height"):
                    sub_parts.append(f"{version['height']}p")
                if version and media_format(version):
                    sub_parts.append(media_format(version))
                sub = "  ·  ".join(sub_parts)

                def picked(idx):
                    if idx < 0 or idx >= len(ids):
                        return
                    if ids[idx] == "__version__":
                        def swapped(v_new):
                            if v_new["id"] != version["id"]:
                                self.version = v_new["id"]
                                self.tracks = {}
                                for k in ("audio", "subtitle"):
                                    self.text(k + "choice", "")
                                    self.text("has_" + k + "choice", "")
                                self.update_active_tracks()
                            open_stream_picker(v_new, keep_focus=True)
                        open_version_picker(swapped, keep_focus=True)
                        return
                    self.version = version["id"]
                    if idx:
                        self.tracks[kind] = ids[idx]
                        self.text(kind + "choice", raw_labels[idx])
                        self.text("has_" + kind + "choice", "yes")
                    else:
                        self.tracks.pop(kind, None)
                        self.text(kind + "choice", "")
                        self.text("has_" + kind + "choice", "")
                    self.update_active_tracks()
                    self.close_modal()

                drop_anchor = ("audio_series" if self.series else "audio_movie") if kind == "audio" else ("sub_series" if self.series else "sub_movie")
                self.open_modal(tr("音轨" if kind == "audio" else "字幕"), items, picked, preselect=pre, subtitle=sub, keep_focus=keep_focus, anchor=drop_anchor)

            version = next((v for v in versions if v["id"] == self.version), None)
            if not version and len(versions) > 1:
                open_version_picker(lambda v: open_stream_picker(v, keep_focus=True))
                return
            open_stream_picker(version or versions[0])
        if self.cached_versions:
            choose(self.cached_versions)
        else:
            self.submit(306, lambda: read("play_options", self.server, key)["versions"], choose)

    def choose_genre(self, keep_focus=False):
        if not self.section:
            return
        section = self.section
        seq = self.modal_seq
        def pick(page):
            if self.screen != "wall" or self.section != section or self.modal_seq != seq:
                return
            items = page.get("items") or []
            if not items:
                self.toast(tr("暂无内容"))
                return
            labels = [tr("全部类型")] + [entry["title"] for entry in items]
            keys = [""] + [entry["ratingKey"] for entry in items]
            preselect = keys.index(self.genre) if self.genre in keys else 0
            rows = [{"label": lbl, "checked": keys[i] == self.genre} for i, lbl in enumerate(labels)]
            def picked(choice):
                if choice < 0 or choice >= len(keys):
                    return
                self.genre = keys[choice]
                self.genre_title = "" if choice == 0 else labels[choice]
                self.close_modal(refocus=False)
                self.reload_wall()
            self.open_modal(tr("按类型筛选"), rows, picked, preselect=preselect, keep_focus=keep_focus, anchor="top")
        self.submit(202, lambda: read("genres", self.server, section["type"], section["key"], "0", "50")["page"], pick)

    def context_menu(self):
        control = self.getFocusId()
        row = None
        if self.screen == "home" and control in (CONTINUE, RECENT):
            row = self.selected(control)
        elif self.screen == "wall" and control == WALL:
            row = self.selected(WALL)
        elif self.screen == "detail":
            row = self.selected(EPISODES) if control == EPISODES else self.current
        if not row or not row.get("ratingKey"):
            return
        kind = row.get("type")
        actions = []
        if self.screen in ("home", "wall"):
            actions.append((tr("详情"), lambda: self.detail(row), "nav"))
        if kind in ("movie", "episode"):
            if self.screen == "home" or (self.screen == "detail" and control == EPISODES):
                actions.append((tr("从头播放"), lambda: self.play(row, False), "stay"))
            if self.screen == "detail" and control == EPISODES:
                actions.append((tr("音轨"), lambda: self.choose_track("audio"), "modal"))
                actions.append((tr("字幕"), lambda: self.choose_track("subtitle"), "modal"))
            watched = bool(row.get("viewCount"))
            actions.append((tr("标为未观看") if watched else tr("标为已观看"),
                            lambda: self.toggle_watched(row, "unwatched" if watched else "watched", control), "stay"))
        if kind in ("movie", "show", "episode"):
            actions.append((tr("设置评分"), lambda: self.rate_item(row, keep_focus=True), "modal"))
        if not actions:
            return
        items = [{"label": label} for label, _, _ in actions]
        def picked(idx):
            if idx < 0 or idx >= len(actions):
                return
            _, fn, mode = actions[idx]
            if mode == "nav":
                self.close_modal(refocus=False)
            elif mode == "stay":
                self.close_modal(refocus=True)
            fn()
        self.open_modal(title(row), items, picked)

    def toggle_watched(self, row, state, source_control):
        key = row["ratingKey"]
        def done(reply):
            if reply.get("status") != "ok":
                self.toast(tr("更新观看状态失败。"))
                return
            row["viewCount"] = 1 if state == "watched" else 0
            row.pop("viewOffset", None)
            self.toast(tr("已更新观看状态"))
            self.load_home()
            if self.screen == "detail" and self.current:
                if source_control == EPISODES and self.rows.get(EPISODES):
                    self.bind(EPISODES, self.rows[EPISODES], self.positions.get(EPISODES, 0))
                self.describe(self.current, immediate_art=True)
            elif self.screen == "wall" and self.rows.get(WALL):
                self.bind(WALL, self.rows[WALL], self.positions.get(WALL, 0))
        self.submit("watch", lambda: bridge.call("watch_mark", self.server, key, state, timeout=15), done)

    def rate_item(self, row, keep_focus=False):
        key = row["ratingKey"]
        choices = [tr("清除评分")] + [f"{value / 2:.1f} ★" for value in range(1, 11)]
        current = row.get("userRating")
        preselect = max(0, min(10, round(float(current)))) if current else 0
        items = [{"label": lbl, "checked": i == preselect and (i > 0 or not current)} for i, lbl in enumerate(choices)]
        def picked(choice):
            if choice < 0 or choice >= len(choices):
                return
            self.close_modal()
            score = -1 if choice == 0 else choice
            def done(reply):
                status = reply.get("status")
                if status not in ("ok", "saved_cache_error"):
                    self.toast(tr("无法保存评分。"))
                    return
                if score < 0:
                    row.pop("userRating", None)
                else:
                    row["userRating"] = float(score)
                self.toast(tr("评分已保存，本地缓存稍后更新。") if status == "saved_cache_error" else tr("评分已保存"))
                if self.screen == "detail" and self.current:
                    self.describe(self.current, immediate_art=True)
            self.submit("rate", lambda: bridge.call("rating_set", self.server, key, str(score), timeout=15), done)
        self.open_modal(tr("设置评分"), items, picked, preselect=preselect, subtitle=title(row), keep_focus=keep_focus)

    def open_account_menu(self):
        items = [
            {"label": tr("同步范围")},
            {"label": tr("同步状态")},
            {"label": tr("切换服务器")},
            {"label": tr("插件设置")},
            {"label": tr("关闭"), "centered": True, "accent": True},
        ]
        def picked(choice):
            if choice == 0:
                self.open_sync_settings(keep_focus=True)
            elif choice == 1:
                self.show_sync_status(keep_focus=True)
            elif choice == 2:
                self.switch_server(keep_focus=True)
            elif choice == 3:
                self.open_plugin_settings(keep_focus=True)
            else:
                self.close_modal()
        self.open_modal(self.home.get("name") or "CineBridge", items, picked, anchor="top")

    def open_plugin_settings(self, keep_focus=False):
        addon = xbmcaddon.Addon()
        entries = (
            ("prefetch_posters", tr("预加载海报缩略图")),
            ("cinema_startup", tr("启动时自动进入影院界面")),
        )
        def render(pre=0):
            items = []
            for sid, label in entries:
                enabled = addon.getSettingBool(sid)
                items.append({
                    "label": label,
                    "sub": tr("已开启") if enabled else tr("已关闭"),
                    "checked": enabled,
                })
            items.append({
                "label": tr("媒体库每行海报数"),
                "sub": tr("{n} 列").format(n=self.wall_cols),
            })
            items.append({"label": tr("完成"), "centered": True, "accent": True})
            def picked(idx):
                if idx == len(entries):
                    self.choose_density(keep_focus=True)
                    return
                if idx < 0 or idx > len(entries):
                    self.close_modal()
                    return
                sid, _ = entries[idx]
                addon.setSettingBool(sid, not addon.getSettingBool(sid))
                render(pre=idx)
            self.open_modal(tr("插件设置"), items, picked, preselect=pre, keep_focus=True if pre or keep_focus else False, anchor="top")
        render(0)

    def open_sync_settings(self, keep_focus=False):
        seq = self.modal_seq
        def pick(options):
            if self.modal_seq != seq:
                return
            if options.get("status") != "sync_options":
                self.close_modal()
                self.toast(tr("无法读取同步设置，请检查连接。"))
                return
            libraries = options.get("sections") or []
            selected = options["selected"]
            current = 0 if selected is None else (1 if selected else 2)
            modes = [tr("全部媒体库（包括以后新增的库）"), tr("指定媒体库"), tr("仅在线浏览")]
            mode_items = [{"label": lbl, "checked": i == current} for i, lbl in enumerate(modes)]

            def save_sync(mode_idx, keys):
                self.close_modal()
                def saved(reply):
                    if reply.get("status") != "ok":
                        self.toast(tr("未保存，请重新打开同步设置。"))
                        return
                    self.toast(tr("同步范围已保存。"))
                    self.load_home()
                self.submit("sync", lambda: bridge.call("sync_save", options["revision"], ("all", "selected", "none")[mode_idx], *keys, timeout=15), saved)

            def open_library_multiselect():
                picked_keys = {lib["key"] for lib in libraries if selected is None or lib["key"] in selected}
                def render(pre=0):
                    sub = tr("已选 {n} / {total} 项").format(n=len(picked_keys), total=len(libraries))
                    rows = [{"label": tr("保存"), "centered": True, "accent": True}]
                    for lib in libraries:
                        kind_lbl = tr("电影") if lib["type"] == "movie" else tr("剧集")
                        rows.append({
                            "label": lib["title"],
                            "sub": kind_lbl,
                            "checked": lib["key"] in picked_keys,
                        })
                    def toggled(idx):
                        if idx == 0:
                            if not picked_keys:
                                self.toast(tr("请至少选择一个库，或使用仅在线浏览。"))
                                return
                            save_sync(1, [lib["key"] for lib in libraries if lib["key"] in picked_keys])
                            return
                        lib = libraries[idx - 1]
                        if lib["key"] in picked_keys:
                            picked_keys.remove(lib["key"])
                        else:
                            picked_keys.add(lib["key"])
                        render(pre=idx)
                    self.open_modal(tr("选择要同步的媒体库"), rows, toggled, preselect=pre, subtitle=sub, keep_focus=True)
                render(0)

            def mode_picked(choice):
                if choice < 0 or choice >= len(modes):
                    return
                if choice == 1:
                    open_library_multiselect()
                else:
                    save_sync(choice, [])

            self.open_modal(tr("同步范围"), mode_items, mode_picked, preselect=current, subtitle=options.get("name", ""), keep_focus=keep_focus, anchor="top")
        self.submit("modal", lambda: bridge.call("sync_options", timeout=15), pick)

    def show_sync_status(self, keep_focus=False):
        seq = self.modal_seq
        def show(data):
            if self.modal_seq != seq:
                return
            if data.get("status") != "sync_status":
                self.close_modal()
                self.toast(tr("无法读取同步设置，请检查连接。"))
                return
            labels = {"online": tr("仅在线浏览"), "idle": tr("尚未开始"), "running": tr("正在同步"),
                      "complete": tr("同步完成"), "error": tr("本轮同步失败，可手动重试")}
            lines = [labels.get(data.get("state"), tr("同步状态未知"))]
            if data.get("state") in ("running", "complete", "error"):
                lines.append(tr("本轮已处理 {lists} 个列表、{items} 个条目").format(
                    lists=data.get("lists", 0), items=data.get("items", 0)))
            if "websocket" in data:
                lines.append(tr("实时连接已建立" if data["websocket"] else "实时连接未建立"))
            self.open_text_modal(tr("同步状态"), "\n\n".join(lines), subtitle=self.home.get("name") or "", keep_focus=keep_focus)
        self.submit("modal", lambda: bridge.call("sync_status", timeout=15), show)

    def switch_server(self, keep_focus=False):
        seq = self.modal_seq
        def pick(data):
            if self.modal_seq != seq:
                return
            if data.get("status") not in ("servers", "unavailable"):
                self.close_modal()
                self.toast(tr("无法连接 Plex，请检查网络。"))
                return
            servers = data.get("servers") or []
            if not servers:
                self.close_modal()
                self.toast(tr("无法连接 Plex，请检查网络。"))
                return
            rows = []
            preselect = 0
            for i, srv in enumerate(servers):
                label = srv["name"]
                if sum(1 for other in servers if other["name"] == srv["name"]) > 1:
                    label += " · " + srv["id"][-6:]
                is_cur = srv["id"] == self.server
                if is_cur:
                    preselect = i
                tags = []
                if is_cur:
                    tags.append(tr("当前"))
                if srv.get("offline"):
                    tags.append(tr("离线"))
                rows.append({"label": label, "sub": " · ".join(tags), "checked": is_cur})
            def picked(choice):
                if choice < 0 or choice >= len(servers):
                    return
                if servers[choice]["id"] == self.server:
                    self.close_modal()
                    return
                target = servers[choice]["id"]
                self.close_modal(refocus=True)
                def switched(home):
                    if home.get("status") != "sections":
                        self.toast(tr("无法连接所选服务器，请重新选择。"))
                        self.focus_on(103)
                        return
                    self._cancel_jobs((WALL, JUMP, SEASONS, EPISODES, RELATED, "details", 306, 307))
                    for key in (WALL, JUMP, SCRUB, SEASONS, EPISODES, CAST, RELATED):
                        self.sources.pop(key, None)
                        if key in self.rows:
                            self.bind(key, [])
                    self.server = home["server"]
                    self.home = home
                    self.stack.clear()
                    self.screen = "home"
                    self.hero_art = self.detail_art = self.wall_art = ""
                    with self._lock:
                        self.pending_hero = self.pending_art = self.pending_wallart = self.pending_cast = self.pending_opts = self.pending_scrub = None
                    self.text("screen", "home")
                    self.text("server", home.get("name"))
                    self.text("hero", "")
                    self.text("feature", "")
                    self.text("featureinfo", "")
                    self.bind(LIBRARIES, home.get("sections", []))
                    self.submit("avatar", lambda: read("avatar", self.server).get("path"),
                                lambda path: self.text("avatar", path))
                    self.focus_on(LIBRARIES if self.rows[LIBRARIES] else 101)
                    self.load_home()
                self.submit("modal", lambda: bridge.call("select", target, timeout=15), switched)
            self.open_modal(tr("选择 Plex 服务器"), rows, picked, preselect=preselect, keep_focus=keep_focus)
        self.submit("modal", lambda: bridge.call("servers", timeout=15), pick)

    def onAction(self, action):
        key = action.getId()
        if self.modal:
            if key in (9, 10, 92, 110):
                self.close_modal()
            return
        if key in (9, 10, 92, 110):
            self.back()
            return
        if key in (11, 117):
            self.context_menu()
            return
        if self.focus_request or key not in (1, 2, 3, 4, 5, 6, 104, 105, 107):
            return
        self.back_exit_until = 0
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
            if self.pending_scrub:
                source = self.pending_scrub[1]
                self.pending_scrub = None
                self.commit_rail_jump(source, refocus_wall=True)
                return
            self.wall_highlight(row)
            self.sync_wall_rail()
        if control == JUMP:
            self.text("jump_loupe", row.get("key", ""))
            if key in (3, 4, 5, 6, 104, 105):
                self.pending_scrub = (time.monotonic() + 0.28, JUMP)
        if control == SCRUB and self.wall_total > 0:
            if key in (3, 4, 5, 6, 104, 105):
                step = self.positions.get(SCRUB, 0)
                offset = round(step * max(0, self.wall_total - self.wall_cols) / max(1, SCRUB_STEPS - 1))
                self.text("scrub_label", f"{offset + 1} / {self.wall_total}")
                self.pending_scrub = (time.monotonic() + 0.28, SCRUB)
            else:
                src = self.sources.get(WALL) or {}
                idx = src.get("start", 0) + self.positions.get(WALL, 0)
                self.text("scrub_label", f"{min(self.wall_total, idx + 1)} / {self.wall_total}")
        if control == EPISODES and self.current != row:
            self.describe(row)
        if control in self.sources and control not in self.jobs:
            src, pos = self.sources[control], self.positions[control]
            margin = self.wall_cols * 2 if control == WALL else MARGIN[control]
            if pos >= len(self.rows[control]) - margin and src["next"]:
                self.extend(control, 1)
            elif pos < margin and src["start"]:
                self.extend(control, -1)

    def play(self, row, resume=True):
        args = dict(action="play", server=self.server, key=row["ratingKey"],
                    position="resume" if resume else "start")
        if self.screen == "detail" and row["ratingKey"] == self.track_key:
            if self.version:
                args.update(version=self.version, **self.tracks)
            elif self.default_version:
                args.update(version=self.default_version, **self.default_tracks)
        path = ROOT + "?" + urlencode(args)
        item = xbmcgui.ListItem(label=title(row), path=path)
        item.setProperty("IsPlayable", "true")
        item.setProperty("ForceResolvePlugin", "true")
        self.refresh_after_play = True
        xbmc.Player().play(path, item)

    def onClick(self, control):
        if self.modal:
            if control == MODAL:
                self.selected(MODAL)
                pos = self.positions.get(MODAL, 0)
                self.modal["on_select"](pos)
            return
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
            self.open_account_menu()
        elif control in (306, 307):
            self.choose_track("audio" if control == 306 else "subtitle")
        elif control == 201:
            options = (("", "默认"), ("title", "标题"), ("year", "年份"), ("recent", "最近添加"), ("rating", "评分"))
            keys = [x[0] for x in options]
            pre = keys.index(self.sort) if self.sort in keys else 0
            items = [{"label": tr(x[1]), "checked": x[0] == self.sort} for x in options]
            def picked(choice):
                if 0 <= choice < len(keys):
                    self.sort = keys[choice]
                    self.close_modal(refocus=False)
                    self.reload_wall()
            self.open_modal(tr("排序"), items, picked, preselect=pre, anchor="top")
        elif control == 202:
            options = [
                ("", "全部", ""),
                ("unwatched", "未观看", ""),
                ("watched", "已观看", ""),
                ("__genre__", "按类型筛选", self.genre_title),
                ("__density__", "每行海报数", tr("{n} 列").format(n=self.wall_cols)),
            ]
            if self.search or self.sort or self.filter or self.genre:
                options.append(("__clear__", "清除搜索与筛选", ""))
            keys = [x[0] for x in options]
            pre = keys.index(self.filter) if self.filter in keys else 0
            items = [{"label": tr(x[1]), "sub": x[2], "checked": x[0] == self.filter} for x in options]
            def picked(choice):
                if choice < 0 or choice >= len(keys):
                    return
                kind = keys[choice]
                if kind == "__genre__":
                    self.choose_genre(keep_focus=True)
                elif kind == "__density__":
                    self.choose_density(keep_focus=True)
                elif kind == "__clear__":
                    self.search = self.sort = self.filter = self.genre = self.genre_title = ""
                    self.close_modal(refocus=False)
                    self.reload_wall()
                else:
                    self.filter = kind
                    self.close_modal(refocus=False)
                    self.reload_wall()
            self.open_modal(tr("筛选"), items, picked, preselect=pre, anchor="top")
        elif control in (301, 305):
            self.play(self.current, control == 301)
        elif control == 302:
            body = self.current.get("summary") or (self.series or {}).get("summary") or facts(self.current)
            self.open_text_modal(title(self.current), body, subtitle=facts(self.current))
        elif control == 303:
            self.refresh_after_play = True
            url = ROOT + "?" + urlencode(dict(action="queue_play", server=self.server, source="season",
                         key=self.sources[EPISODES]["key"], first=self.current["ratingKey"]))
            xbmc.executebuiltin("RunPlugin(" + url + ")")
        elif control == 308 and self.current and self.current.get("ratingKey"):
            watched = bool(self.current.get("viewCount"))
            self.toggle_watched(self.current, "unwatched" if watched else "watched", EPISODES if self.series else 301)
        elif control == 309 and self.current and self.current.get("ratingKey"):
            self.rate_item(self.current)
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
            elif control == JUMP:
                self.pending_scrub = None
                self.jump_wall(row["offset"], refocus_wall=True)
            elif control == SCRUB and self.wall_total > 0:
                self.pending_scrub = None
                step = self.positions.get(SCRUB, 0)
                offset = round(step * max(0, self.wall_total - self.wall_cols) / max(1, SCRUB_STEPS - 1))
                self.jump_wall(offset, refocus_wall=True)
            elif control == CAST:
                self.open_wall(actor=row["tag"], person=row.get("person", ""), thumb=row.get("thumb", ""))
            else:
                self.detail(row)


def main():
    addon = xbmcaddon.Addon()
    try:
        home = bridge.call("home", timeout=15)
    except (OSError, ValueError):
        xbmcgui.Dialog().notification("CineBridge", tr("读取失败，请重试。"))
        return
    if home.get("status") != "sections":
        xbmc.executebuiltin("ActivateWindow(Videos," + ROOT + ",return)")
        return
    window = Cinema("CineBridge.xml", xbmcvfs.translatePath(addon.getAddonInfo("path")), "Default", "1080i")
    window.start(home)


if __name__ == "__main__":
    main()
