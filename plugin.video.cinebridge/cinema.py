"""Full-screen remote UI. Kodi owns focus and rendering, Go owns the catalogue."""
from concurrent.futures import ThreadPoolExecutor
import json
import sys
import threading
import time

import xbmc
import xbmcaddon
import xbmcgui
import xbmcvfs

import bridge
import playback
import prefs
from presentation import (
    audio_only_format,
    badges,
    brief_specs,
    dynamic_range,
    identity,
    media_badges,
    media_info_sheet,
    people,
    person_initials,
    primary_rating,
    quality,
    remaining_text,
    short_plot,
    stream_label,
    stream_row,
    version_label,
    visual_width,
)
from i18n import tr


LIBRARIES, MODAL, MODAL_SCROLL, CONTINUE, RECENT, TOP_UNWATCHED = 100, 102, 104, 110, 120, 130
WALL, JUMP, SCRUB, WALL_MODES, PEOPLE = 200, 204, 205, 206, 208
SEASONS, EPISODES, CAST, RELATED, COLLECTION = 310, 320, 330, 350, 360

SCRUB_STEPS = 27
MAX_CAST_ITEMS = 60
WALL_DENSITIES = (6, 7, 8, 9, 10)
BATCH = {EPISODES: 24, SEASONS: 30}
MARGIN = {EPISODES: 5, SEASONS: 7}

ACTION_SELECT_ITEM = 7
ACTION_SHOW_INFO = 11
ACTION_PLAYER_PLAY = 79
ACTION_CONTEXT_MENU = 117
BACK_ACTIONS = (9, 10, 92, 110)
NAV_ACTIONS = (1, 2, 3, 4, 5, 6, 104, 105, 107)

_ERROR_MESSAGES = {
    "reauth": "登录已失效，请重新登录。",
    "corrupt_session": "授权文件损坏，请重新登录。",
    "storage_error": "本机存储读写失败。",
    "overloaded": "后端繁忙，请稍后重试。",
    "unsupported": "当前内容不支持此操作。",
    "unavailable": "网络连接失败，请检查网络。",
    "network_error": "网络连接失败，请检查网络。",
    "saved_cache_error": "已保存，本地缓存稍后更新。",
    "busy": "当前有任务正在执行，请稍后再试。",
    "changed": "内容已变化，请重试。",
    "invalid": "请求参数无效。",
    "cancelled": "操作已取消。",
}


def title(row):
    if row.get("type") == "episode":
        return "S%02dE%02d   %s" % (row.get("parentIndex", 0), row.get("index", 0), row["title"])
    return row.get("title", "")


def facts(row, versions_count=0):
    if not row:
        return ""
    values = []
    is_ep = row.get("type") == "episode"
    if is_ep and row.get("originallyAvailableAt"):
        values.append(str(row["originallyAvailableAt"]))
    elif row.get("year"):
        values.append(str(row["year"]))
    if row.get("duration"):
        values.append(tr("{n} 分钟").format(n=round(row["duration"] / 60000)))
    if not is_ep:
        genres = [g["tag"] for g in (row.get("Genre") or [])[:2] if g.get("tag")]
        if genres:
            values.append(" / ".join(genres))
    if row.get("contentRating"):
        values.append(row["contentRating"])
    if row.get("type") == "movie":
        directors = [d["tag"] for d in (row.get("Director") or [])[:1] if d.get("tag")]
        if directors:
            values.append(directors[0])
    v_count = versions_count or len(row.get("Media") or [])
    if v_count > 1:
        values.append(tr("{n} 个版本").format(n=v_count))
    return "  ·  ".join(values)


def _card_watch_props(row):
    leaf = int(row.get("leafCount") or 0)
    viewed = int(row.get("viewedLeafCount") or 0)
    if row.get("progress"):
        return "", str(row["progress"])
    if row.get("viewOffset") and row.get("duration"):
        return "", str(max(1, min(99, int(100 * row["viewOffset"] / row["duration"]))))
    if row.get("viewCount") or (leaf > 0 and viewed >= leaf):
        return "1", ""
    if leaf > 0 and 0 < viewed < leaf:
        return "", str(max(2, min(98, int(100 * viewed / leaf))))
    return "", ""


def card(row, control):
    if control == LIBRARIES:
        item = xbmcgui.ListItem(label=row.get("title", ""), offscreen=True)
        if row.get("active"):
            item.setProperty("active", "1")
        return item
    if control == MODAL:
        item = xbmcgui.ListItem(label=row.get("label", ""), label2=row.get("sub", ""), offscreen=True)
        for prop in ("checked", "accent", "centered"):
            if row.get(prop):
                item.setProperty(prop, "1")
        return item
    if control == WALL_MODES:
        item = xbmcgui.ListItem(label=row.get("label", ""), offscreen=True)
        if row.get("active"):
            item.setProperty("active", "1")
        return item
    if control == SEASONS:
        item = xbmcgui.ListItem(label=row.get("title", ""), offscreen=True)
        if row.get("active"):
            item.setProperty("active", "1")
        leaf = int(row.get("leafCount") or 0)
        viewed = int(row.get("viewedLeafCount") or 0)
        if row.get("viewCount") or (leaf > 0 and viewed >= leaf):
            item.setProperty("watched", "1")
        return item
    if control == JUMP:
        return xbmcgui.ListItem(label=row.get("key", "#"), offscreen=True)
    if control == SCRUB:
        return xbmcgui.ListItem(label="", offscreen=True)
    if control in (CAST, PEOPLE):
        name = row.get("tag", "")
        item = xbmcgui.ListItem(label=name, label2=row.get("role", ""), offscreen=True)
        if row.get("thumb"):
            item.setArt({"thumb": row["thumb"]})
        item.setProperty("initials", person_initials(name))
        return item

    label = title(row)
    extra = str(row.get("year", ""))
    kind = row.get("type")
    if control == CONTINUE:
        label = row.get("grandparentTitle") or label
        rem = remaining_text(row)
        base = title(row) if kind == "episode" else facts(row)
        extra = "  ·  ".join(x for x in (base, rem) if x)
    elif control == EPISODES:
        label = "%02d   %s" % (row.get("index", 0), row["title"])
        extra = tr("{n} 分钟").format(n=round(row["duration"] / 60000)) if row.get("duration") else ""
    elif control == RECENT and kind == "season":
        if row.get("parentTitle"):
            label, extra = row["parentTitle"], row.get("title", "")
        else:
            extra = ""
    elif kind == "episode":
        label = row.get("grandparentTitle") or row.get("title", "")
        if control == RECENT:
            extra = "S%02dE%02d" % (row.get("parentIndex", 0), row.get("index", 0))
        elif control == TOP_UNWATCHED:
            extra = ""
    elif control == TOP_UNWATCHED:
        parts = []
        if row.get("year"):
            parts.append(str(row["year"]))
        score = primary_rating(row)
        if score:
            parts.append(score)
        if "4K" in brief_specs(row):
            parts.append("4K")
        extra = "  ·  ".join(parts)
    elif control == RECENT:
        extra = str(row.get("year", ""))

    item = xbmcgui.ListItem(label=label, label2=extra, offscreen=True)
    poster = row.get("thumb") or row.get("composite") or row.get("parentThumb") or row.get("grandparentThumb")
    if control == CONTINUE:
        if kind == "episode":
            poster = row.get("thumb") or row.get("art") or row.get("grandparentArt") or row.get("parentArt") or row.get("grandparentThumb")
        else:
            poster = row.get("art") or poster
    elif control in (WALL, RECENT, TOP_UNWATCHED, COLLECTION, RELATED) and kind == "episode":
        poster = row.get("grandparentThumb") or row.get("parentThumb") or poster
    if poster:
        item.setArt({"thumb": poster})

    w_prop, p_prop = _card_watch_props(row)
    if p_prop:
        item.setProperty("progress", p_prop)
    elif w_prop:
        item.setProperty("watched", w_prop)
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


def read(action, *args, allowed=None):
    reply = bridge.call(action, *args, timeout=15)
    expected = allowed if allowed is not None else ("page" if action == "shelf" else action,)
    status = reply.get("status")
    if status not in expected:
        raise bridge.BackendError(status)
    return reply


def _format_error(err):
    if isinstance(err, bridge.BackendError):
        msg = _ERROR_MESSAGES.get(err.status)
        if msg:
            return tr(msg)
        return tr("读取失败，请重试。")
    return tr("网络连接失败，请检查网络。")


def _make_cinema_monitor(on_play_sync):
    base = xbmc.Monitor
    if isinstance(base, type):
        class _CinemaMonitor(base):
            def onNotification(self, sender, method, data):
                if sender == "plugin.video.cinebridge" and str(method).endswith("play_sync"):
                    on_play_sync(data)
        return _CinemaMonitor()
    mon = base()
    mon.onNotification = lambda sender, method, data: (
        on_play_sync(data)
        if sender == "plugin.video.cinebridge" and str(method).endswith("play_sync")
        else None
    )
    return mon


class Cinema(xbmcgui.WindowXML):
    def start(self, home):
        self.server = home["server"]
        self.home = home
        self.screen = "home"
        self.active_tab = "home"
        self.wall_tabbed = False
        self.wall_cache = {}
        self.stack = []
        self.section = None
        self.wall_mode = "all"
        self.collection_key = self.collection_title = ""
        self.actor = self.search = self.sort = self.filter = self.genre = self.genre_title = ""
        self.actor_thumb = self.actor_id = ""
        self.rows = {}
        self.positions = {}
        self.sources = {}
        self.jobs = {}
        self._dom_gen = {}
        self._props = {}
        self._lock = threading.RLock()
        self._wake = threading.Event()
        self._ui_thread_id = threading.get_ident()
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
        self.pending_art = self.pending_hero = self.pending_wallart = None
        self.pending_cast = self.pending_opts = self.pending_scrub = self.pending_tab = None
        self.pending_season = self.pending_wall_mode = None
        self.pending_rail = self.pending_loading = None
        saved_cols = xbmcaddon.Addon().getSettingInt("wall_columns")
        self.wall_cols = saved_cols if saved_cols in WALL_DENSITIES else 7
        self.reduce_motion = bool(xbmcaddon.Addon().getSettingBool("reduce_motion"))
        self.wall_total = 0
        self.wall_refocus = True
        self.hero_art = self.detail_art = self.wall_art = self.wall_logo = ""
        self.art_slot = 0
        self.track_key = None
        self.tracks = {}
        self.version = None
        self.default_version = None
        self.default_tracks = {}
        self.cached_versions = []
        self.active_audio_stream = None
        self.trailer = None
        self.collection_tag = ""
        self.current = None
        self.series = None
        self.active_season = None
        self.resume_hint = {}
        self.refresh_after_play = False
        self.pending_origin_focus = None
        self.play_sync_seen = ""
        self.play_sync_pending = False
        self.home_initialized = False
        self._wall_watch_dirty = False
        monitor = _make_cinema_monitor(self._on_play_sync_event)
        player = xbmc.Player()
        # Only socket reads run in workers. Window mutations stay on this thread.
        self.pool = ThreadPoolExecutor(max_workers=3, thread_name_prefix="CineBridge browse")
        self.show()
        try:
            while self.alive:
                if self.ready and xbmcgui.getCurrentWindowId() != self.window_id:
                    if not player.isPlaying() and xbmc.getCondVisibility("Window.IsActive(home)"):
                        break
                    if monitor.waitForAbort(0.10):
                        break
                    continue
                self._wake.clear()
                now = time.monotonic()
                with self._lock:
                    any_done = any(f.done() for f, _ in self.jobs.values())
                    has_focus_req = self.focus_request is not None
                    play_synced = self.play_sync_pending
                    deadlines = [
                        p[0] for p in (
                            self.pending_hero, self.pending_art, self.pending_wallart,
                            self.pending_cast, self.pending_opts, self.pending_scrub,
                            self.pending_tab, self.pending_season, self.pending_wall_mode,
                        ) if p
                    ]
                    if self.pending_rail:
                        deadlines.append(self.pending_rail)
                    if self.pending_loading:
                        deadlines.append(self.pending_loading)
                    if self.toast_until:
                        deadlines.append(self.toast_until)
                    if self.busy_since > 0 and self.jobs:
                        deadlines.append(self.busy_since + 0.6)
                if not any_done and not play_synced and self.alive:
                    if not self.ready:
                        wait = 0.005
                    elif has_focus_req:
                        wait = 0.015
                    elif deadlines:
                        wait = min(0.015, max(0.002, min(deadlines) - now))
                    else:
                        # 15ms wake wait + 1ms waitForAbort pumps Kodi's C++ callback queue
                        # at 60 Hz (1 frame) while worker futures wake in 0ms via self._wake.
                        wait = 0.015
                    self._wake.wait(wait)
                # MUST call monitor.waitForAbort (>0), NOT abortRequested(): in Kodi C++,
                # only waitForAbort / sleep / doModal call languageHook->MakePendingCalls()
                # to dispatch onInit / onAction / onClick / onNotification into Python.
                if monitor.waitForAbort(0.001):
                    break
                if not self.ready or xbmcgui.getCurrentWindowId() != self.window_id:
                    continue
                with self._lock:
                    do_play_sync = self.play_sync_pending
                    self.play_sync_pending = False
                if do_play_sync:
                    self._refresh_after_playback()
                self.drain()
                self._flush_debounced(time.monotonic())
                self._apply_focus_request()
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

    def _apply_focus_request(self):
        with self._lock:
            req = self.focus_request
        if not req:
            return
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

    def _flush_debounced(self, now):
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
            pt = self.pending_tab if self.pending_tab and now >= self.pending_tab[0] else None
            if pt:
                self.pending_tab = None
            psn = self.pending_season if self.pending_season and now >= self.pending_season[0] else None
            if psn:
                self.pending_season = None
            pwm = self.pending_wall_mode if self.pending_wall_mode and now >= self.pending_wall_mode[0] else None
            if pwm:
                self.pending_wall_mode = None
            pr = self.pending_rail if self.pending_rail and now >= self.pending_rail else None
            if pr:
                self.pending_rail = None
            pl = self.pending_loading if self.pending_loading and now >= self.pending_loading else None
            if pl:
                self.pending_loading = None
            loading_still_pending = ("open_screen" in self.jobs) or ("shuffle" in self.jobs)
        if ph:
            self.hero_art = ph[1] or ""
            self.text("hero", self.hero_art)
        if pa:
            art_val = pa[1] or ""
            if art_val:
                self.detail_art = art_val
                self.text("art", art_val)
            else:
                self._set_detail_backdrop("")
        if pw:
            self.wall_art = pw[1] or ""
            self.wall_logo = pw[2] or ""
            self.text("wallart", self.wall_art)
            self.text("walllogo", self.wall_logo)
        if pc:
            if self.screen == "detail":
                self._bind_cast(pc[1])
        if po:
            self.load_play_options(po[1])
        if ps and self.screen == "wall":
            self.commit_rail_jump(ps[1], refocus_wall=False)
        if pt and not self.stack and not self.modal:
            self.activate_tab(pt[1], focus_content=False)
        if psn and self.screen == "detail" and self.series and not self.modal:
            self.season(psn[1], focus_episodes=False)
        if pwm and self.screen == "wall" and not self.modal:
            self._apply_wall_mode(pwm[1], focus_wall=False)
        if pr and self.screen == "wall":
            self.sync_wall_rail()
        if pl and loading_still_pending and not self.modal:
            self.text("loading", tr("载入中…"))
        if self.toast_until and now >= self.toast_until:
            self.toast_until = 0
            self.text("toast", "")

    def _fallback_focus(self):
        if self.modal:
            return MODAL
        if self.screen == "home":
            return LIBRARIES if self.rows.get(LIBRARIES) else 101
        if self.screen == "wall":
            if self.rows.get(WALL):
                return WALL
            if self.rows.get(PEOPLE):
                return PEOPLE
            return WALL_MODES if self.rows.get(WALL_MODES) else 203
        if self.screen == "detail":
            for cid in (EPISODES, SEASONS):
                if self.rows.get(cid):
                    return cid
            if self.current and self.current.get("type") in ("movie", "episode"):
                return 301
            for cid in (CAST, COLLECTION, RELATED):
                if self.rows.get(cid):
                    return cid
            if self._props.get("clipped"):
                return 302
            return 308
        return 101

    def _notify(self):
        wake = getattr(self, "_wake", None)
        if wake is not None:
            wake.set()

    def focus_on(self, control):
        if getattr(self, "modal", None) and control not in (MODAL, MODAL_SCROLL):
            if control:
                with self._lock:
                    self.focus = control
                    self.modal["return_focus"] = control
            return
        with self._lock:
            if control and control not in (MODAL, MODAL_SCROLL):
                self.focus = control
            req = (control, time.monotonic() + 0.8)
            self.focus_request = req
        if control and self.ready and getattr(self, "_ui_thread_id", None) == threading.get_ident():
            if xbmc.getCondVisibility("Control.IsVisible(%d)" % control):
                self.setFocusId(control)
                with self._lock:
                    if self.focus_request == req:
                        self.focus_request = None
                return
        self._notify()

    def text(self, key, value):
        val = str(value or "")
        if self._props.get(key) == val:
            return
        self._props[key] = val
        self.setProperty("pb." + key, val)

    def _schedule_loading(self, delay=0.12):
        with self._lock:
            self.pending_loading = time.monotonic() + delay
        self._notify()

    def _clear_loading(self):
        with self._lock:
            self.pending_loading = None
        self.text("loading", "")

    def _set_detail_backdrop(self, art):
        """Place the detail backdrop into alternating root slots (pb.art_0 / pb.art_1)
        so Kodi frees the previous movie's GPU texture immediately and Movie A's
        backdrop can never ghost onto Movie B during fast switching."""
        art = art or ""
        self.text("art", "")
        if not art:
            self.detail_art = ""
            self.text("art_0", "")
            self.text("art_1", "")
            return
        if art == self.detail_art:
            return
        self.detail_art = art
        self.art_slot = 1 - self.art_slot
        active_key = f"art_{self.art_slot}"
        other_key = f"art_{1 - self.art_slot}"
        self.text(other_key, "")
        self.text(active_key, art)

    def toast(self, message, duration=2.4):
        self.text("toast", message)
        self.toast_until = time.monotonic() + duration
        self._notify()

    def open_modal(self, title_text, items, on_select, preselect=0, subtitle="", mode="list", body="", keep_focus=False, anchor="center"):
        norm = [x if isinstance(x, dict) else {"label": str(x)} for x in items]
        if self.modal and (keep_focus or self.modal.get("return_focus")):
            ret = self.modal["return_focus"]
        else:
            cur = self.getFocusId()
            ret = cur if (cur and cur not in (MODAL, MODAL_SCROLL)) else self.focus
        if not ret or ret in (MODAL, MODAL_SCROLL):
            ret = self.focus if (self.focus and self.focus not in (MODAL, MODAL_SCROLL)) else self._fallback_focus()
        if mode == "text":
            anchor = "text"
        anchored_sub = bool(subtitle and anchor not in ("center", "text"))
        if anchored_sub:
            if len(norm) > 6:
                rows_bucket = "6plus_sub"
            elif len(norm) == 6:
                rows_bucket = "6_sub"
            else:
                rows_bucket = str(max(2, len(norm) + 1))
        else:
            rows_bucket = "6plus" if len(norm) > 6 else str(max(2, len(norm)))
        self.modal = dict(mode=mode, items=norm, on_select=on_select, return_focus=ret, anchor=anchor)
        self.text("modal_anchor", anchor)
        self.text("modal_rows", rows_bucket)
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
        for key in ("modal", "modal_anchor", "modal_rows",
                    "modal_title", "modal_sub", "modal_body"):
            self.text(key, "")
        self.bind(MODAL, [])
        if refocus and ret:
            self.focus_on(ret)

    def onInit(self):
        self.window_id = xbmcgui.getCurrentWindowId()
        self.ready = True
        if self.initialized:
            prev_props = dict(self._props)
            self._props.clear()
            for k, v in prev_props.items():
                self.text(k, v)
            for control, rows in self.rows.items():
                self.bind(control, rows, self.positions.get(control, 0))
            self.text("screen", self.screen)
            self.focus_on(MODAL if self.modal else self.focus)
            if self.refresh_after_play:
                self.refresh_after_play = False
                cur = xbmcgui.Window(10000).getProperty("pb.last_play_sync")
                with self._lock:
                    if cur:
                        self.play_sync_seen = cur
                    self.play_sync_pending = False
                self._refresh_after_playback()
            self._notify()
            return
        self._notify()
        self.initialized = True
        for key, label in (
            ("search", "搜索"), ("audio", "音轨"), ("subtitle", "字幕"), ("sort", "排序"),
            ("filter", "筛选"), ("info", "详情"), ("cast", "演职人员"), ("related", "相关推荐"),
            ("continue", "继续观看"), ("recent", "最近添加"), ("top_unwatched", "高分未看"),
            ("people_heading", "相关演员"), ("queue", "连播"), ("trailer", "预告片"), ("shuffle", "随便看"),
        ):
            self.text(key, tr(label))
        self.text("server", self.home.get("name"))
        self.text("cols", str(self.wall_cols))
        self.text("reduce_motion", "yes" if self.reduce_motion else "")
        self.submit("avatar", lambda: read("avatar", self.server).get("path"),
                    lambda path: self.text("avatar", path))
        self.text("screen", "home")
        self.text("wall_tabbed", "")
        self._bind_top_tabs(self.home.get("sections", []), active_key="home")
        self.focus_on(LIBRARIES if self.rows.get(LIBRARIES) else 101)
        self.load_home(initial=True)
        if self.home.get("chooseSync"):
            self.open_sync_settings()

    def _bind_top_tabs(self, sections, active_key="home"):
        tabs = [{"key": "home", "title": tr("首页"), "type": "home", "active": active_key == "home"}]
        for sec in sections:
            tabs.append(dict(sec, active=(sec["key"] == active_key)))
        self.active_tab = active_key
        self.text("lib_track", "full" if len(tabs) > 12 else str(len(tabs)))
        active_idx = next((i for i, t in enumerate(tabs) if t["active"]), 0)
        self.bind(LIBRARIES, tabs, active_idx)

    def _set_active_tab(self, tab_key):
        self.active_tab = tab_key
        tabs = self.rows.get(LIBRARIES) or []
        try:
            ctrl = self.getControl(LIBRARIES)
        except (RuntimeError, AttributeError):
            ctrl = None
        for i, row in enumerate(tabs):
            is_act = row.get("key") == tab_key
            row["active"] = is_act
            if ctrl is not None:
                try:
                    ctrl.getListItem(i).setProperty("active", "1" if is_act else "")
                except RuntimeError:
                    pass

    def activate_tab(self, row, focus_content=False):
        with self._lock:
            self.pending_tab = self.pending_wall_mode = None
            self.pending_wallart = self.pending_scrub = self.pending_rail = None
        if not row:
            return
        self._set_detail_backdrop("")
        tab_key = row.get("key") or "home"
        if tab_key == "home":
            self._cancel_jobs((WALL, JUMP, 202, "open_screen", "shuffle"))
            self._clear_loading()
            self._set_active_tab("home")
            self.wall_tabbed = False
            self.section = None
            self.wall_total = 0
            self.text("wall_tabbed", "")
            for cid in (WALL, JUMP, SCRUB, WALL_MODES, PEOPLE):
                self.sources.pop(cid, None)
                if self.rows.get(cid):
                    self.bind(cid, [])
            self.screen = "home"
            self.text("screen", "home")
            self.wall_art = self.wall_logo = ""
            for key in ("wallart", "walllogo", "wall_count", "can_shuffle"):
                self.text(key, "")
            if focus_content:
                target = next((c for c in (CONTINUE, RECENT, TOP_UNWATCHED) if self.rows.get(c)), LIBRARIES)
                self.focus_on(target)
            return
        if self.screen == "wall" and self.wall_tabbed and self.section and self.section.get("key") == tab_key:
            self._set_active_tab(tab_key)
            if focus_content:
                target = WALL if self.rows.get(WALL) else (WALL_MODES if self.rows.get(WALL_MODES) else 203)
                self.focus_on(target)
            return
        self._set_active_tab(tab_key)
        self.wall_tabbed = True
        self.text("wall_tabbed", "yes")
        spec = dict(
            section=row, wall_mode="all",
            collection_key="", collection_title="",
            search="", sort="", filter="",
            genre="", genre_title="",
            actor="", actor_id="", actor_thumb="",
        )
        cached = self.wall_cache.get((self.server, tab_key))
        if cached is not None and time.monotonic() - cached[0] < 60.0:
            self._cancel_jobs((WALL, JUMP, 202, "open_screen", "shuffle"))
            self._clear_loading()
            self.screen = "wall"
            self._commit_wall(spec, cached[1], cached[2], enter=False, tabbed=True, focus_wall=focus_content)
            self.text("screen", "wall")
            return
        self._load_wall(spec, enter=False, tabbed=True, focus_wall=focus_content)

    def _arm_playback_refresh(self):
        cur = xbmcgui.Window(10000).getProperty("pb.last_play_sync")
        with self._lock:
            self.play_sync_seen = cur
            self.play_sync_pending = False
        self.refresh_after_play = True

    def _on_play_sync_event(self, raw_data):
        token = raw_data or ""
        if isinstance(token, str) and token.startswith('"'):
            try:
                token = json.loads(token)
            except ValueError:
                pass
        token = str(token or "")
        with self._lock:
            if token and token == self.play_sync_seen:
                return
            if token:
                self.play_sync_seen = token
            self.play_sync_pending = True
        self._notify()

    def _refresh_after_playback(self):
        self.wall_cache.clear()
        self.load_home(initial=False)
        if self.screen == "detail" and self.current:
            if self.series and self.series.get("ratingKey"):
                self._refresh_series_in_place()
            else:
                self.refresh_title(self.current["ratingKey"])
        elif self.screen == "wall" and self.rows.get(WALL):
            self.reload_wall(focus_wall=False)

    def submit(self, control, fn, done):
        with self._lock:
            old = self.jobs.pop(control, None)
            if old:
                old[0].cancel()
            if not self.jobs:
                self.busy_since = time.monotonic()
            fut = self.pool.submit(fn)
            self.jobs[control] = (fut, done)
        fut.add_done_callback(lambda _f: self._notify())
        self._notify()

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
            except playback.RequestError as err:
                xbmc.log(f"CineBridge job {control!r} failed: {err!r}", xbmc.LOGWARNING)
                self.toast(str(err))
                continue
            except (OSError, bridge.BackendError) as err:
                status = err.status if isinstance(err, bridge.BackendError) else "network_error"
                xbmc.log(f"CineBridge job {control!r} failed: {err!r}", xbmc.LOGWARNING)
                if status in ("reauth", "corrupt_session", "storage_error"):
                    self.toast(_format_error(err), 3.5)
                elif control in (CONTINUE, RECENT, TOP_UNWATCHED):
                    self.text(str(control), tr("暂时无法加载"))
                elif control not in (307, "detail_enrich", JUMP, RELATED, COLLECTION, "avatar"):
                    self.toast(_format_error(err))
                if control in ("open_screen", "shuffle"):
                    self._clear_loading()
                    self._restore_lost_focus()
                continue
            done(result)
        if self.busy_since and not has_jobs:
            self.busy_since = 0
            self.text("busy", "")
        elif self.busy_since > 0 and time.monotonic() - self.busy_since > 0.6:
            self.busy_since = -1
            self.text("busy", tr("载入中…"))

    def bind(self, control, rows, pos=0):
        self.rows[control] = rows
        if hasattr(self, "_dom_gen"):
            self._dom_gen[control] = self._dom_gen.get(control, 0) + 1
        view = self.getControl(control)
        view.reset()
        self.text("has" + str(control), "yes" if rows else "")
        if rows:
            pos = min(max(0, pos), len(rows) - 1)
            view.addItems([card(r, control) for r in rows])
            view.selectItem(pos)
        self.positions[control] = pos

    def selected(self, control):
        # Kodi 22 caches Python control wrappers across skin reloads.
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

    # ── Home ───────────────────────────────────────────────────────────────

    def _restore_lost_focus(self):
        origin = self.pending_origin_focus
        self.pending_origin_focus = None
        if self.modal:
            return
        cur = self.getFocusId()
        if not cur or cur == MODAL:
            self.focus_on(origin or self._fallback_focus())

    def load_home(self, initial=False):
        shelves = ((CONTINUE, "continue"), (RECENT, "recent"), (TOP_UNWATCHED, "top_unwatched"))
        srv = self.server
        is_batch = bool(initial or not self.home_initialized)
        for control, _ in shelves:
            self.text(str(control), "")

        def fetch_all():
            return read("home_shelves", srv, "24")["shelves"]

        def commit_all(results):
            if self.server != srv:
                return
            self.home_initialized = True
            for control, kind_name in shelves:
                entry = (results or {}).get(kind_name) or {}
                if entry.get("status") == "ok" and entry.get("page") is not None:
                    self.fill_shelf(control, entry["page"], highlight_mode="batch")
                else:
                    self.text(str(control), tr("暂时无法加载"))
            if is_batch or self.screen == "home":
                focused = self.getFocusId() if self.screen == "home" else 0
                if focused in (CONTINUE, RECENT, TOP_UNWATCHED) and self.rows.get(focused):
                    self.highlight(self.rows[focused][self.positions.get(focused, 0)], immediate=is_batch)
                else:
                    for control in (CONTINUE, RECENT, TOP_UNWATCHED):
                        rows = self.rows.get(control)
                        if rows:
                            self.highlight(rows[self.positions.get(control, 0)], immediate=is_batch)
                            break

        self.submit("home_init", fetch_all, commit_all)

    def fill_shelf(self, control, page, highlight_mode="refresh"):
        rows = page.get("items") or []
        self.bind(control, rows, self.positions.get(control, 0))
        self.text(str(control), "" if rows else (tr("暂无内容") if control == RECENT else ""))
        focused = self.getFocusId()
        moved_focus = False
        if not rows and self.screen == "home":
            with self._lock:
                req_target = self.focus_request[0] if self.focus_request else None
            if self.focus == control or req_target == control or focused == control:
                alt = next((c for c in (RECENT, TOP_UNWATCHED, LIBRARIES) if c != control and self.rows.get(c)), 101)
                self.focus_on(alt)
                focused = alt
                moved_focus = True
        if highlight_mode != "batch":
            if rows and (focused == control or (focused not in (CONTINUE, RECENT, TOP_UNWATCHED) and (
                control == CONTINUE or (control == RECENT and not self.rows.get(CONTINUE)) or (
                    control == TOP_UNWATCHED and not self.rows.get(CONTINUE) and not self.rows.get(RECENT)
                )
            ))):
                self.highlight(rows[self.positions[control]])
            elif not rows and (moved_focus or focused == control):
                for fallback_c in (CONTINUE, RECENT, TOP_UNWATCHED):
                    if self.rows.get(fallback_c):
                        self.highlight(self.rows[fallback_c][self.positions.get(fallback_c, 0)])
                        break
        if control == CONTINUE:
            self.resume_hint = {
                r["grandparentRatingKey"]: r
                for r in reversed(rows)
                if r.get("grandparentRatingKey") and r["type"] == "episode"
            }

    def highlight(self, row, immediate=False):
        name = row.get("grandparentTitle") or row.get("parentTitle") or row["title"]
        self.text("feature", name)
        raw_logo = row.get("clearLogo") or ""
        local_logo = raw_logo if (raw_logo and not raw_logo.startswith("http")) else ""
        self.text("herologo", local_logo)
        if raw_logo.startswith("http"):
            self.text("walllogo", raw_logo)
        rem = remaining_text(row)
        score = primary_rating(row)
        specs = " · ".join(brief_specs(row))
        if row["type"] == "episode":
            info = "  ·  ".join(x for x in (title(row), score, specs, rem) if x)
        elif row["type"] == "season":
            info = "  ·  ".join(x for x in (row.get("title"), score, facts(row)) if x)
        else:
            info = "  ·  ".join(x for x in (score, specs, facts(row), rem) if x)
        if local_logo and name:
            prefix = f"[B][COLOR FFF5F7FA]{name}[/COLOR][/B]"
            info = f"{prefix}   ·   {info}" if info else prefix
        self.text("featureinfo", info)
        raw_plot = (row.get("summary") or "").strip()
        one_line, _ = short_plot(raw_plot, max_units=62, max_lines=1) if raw_plot else ("", False)
        self.text("featureplot", one_line)
        art = row.get("grandparentArt") or row.get("art") or row.get("parentArt") or ""
        if immediate or not self.hero_art:
            with self._lock:
                self.pending_hero = None
            self.hero_art = art
            self.text("hero", art)
        elif art != self.hero_art:
            with self._lock:
                self.pending_hero = (time.monotonic() + 0.12, art)
            self._notify()
        else:
            with self._lock:
                self.pending_hero = None

    def open_search_popover(self):
        recents = prefs.recent_searches()
        items = [
            {"label": tr("输入搜索词…"), "sub": tr("搜索片名或演员"), "accent": True},
            {"label": tr("4K"), "sub": tr("筛选")},
            {"label": tr("高分未看"), "sub": tr("排序")},
        ]
        for term in recents:
            items.append({"label": term, "sub": tr("最近搜索")})

        def picked(idx):
            if idx < 0 or idx >= len(items):
                return
            origin = (self.modal or {}).get("return_focus") or 101
            if idx == 0:
                self.close_modal(refocus=False)
                term = xbmcgui.Dialog().input(tr("搜索标题"), "")
                term = term.strip()
                if term:
                    prefs.add_recent_search(term)
                    self.pending_origin_focus = origin
                    self.open_wall(search=term, origin_focus=origin)
                else:
                    self.focus_on(origin)
                return
            if idx == 1:
                self.close_modal(refocus=False)
                sec = self._first_section("movie")
                if sec:
                    self.pending_origin_focus = origin
                    self.open_wall(section=sec, initial_filter="uhd", origin_focus=origin)
                else:
                    self.focus_on(origin)
                return
            if idx == 2:
                self.close_modal(refocus=False)
                if self.rows.get(TOP_UNWATCHED):
                    if self.screen != "home" and self.rows.get(LIBRARIES):
                        self.positions[LIBRARIES] = 0
                        try:
                            self.getControl(LIBRARIES).selectItem(0)
                        except RuntimeError:
                            pass
                        self.activate_tab(self.rows[LIBRARIES][0], focus_content=False)
                    self.focus_on(TOP_UNWATCHED)
                else:
                    sec = self._first_section("movie")
                    if sec:
                        self.pending_origin_focus = origin
                        self.open_wall(section=sec, initial_filter="unwatched", initial_sort="rating", origin_focus=origin)
                    else:
                        self.focus_on(origin)
                return
            term = recents[idx - 3]
            self.close_modal(refocus=False)
            prefs.add_recent_search(term)
            self.pending_origin_focus = origin
            self.open_wall(search=term, origin_focus=origin)

        self.open_modal(tr("搜索"), items, picked, anchor="top")

    def _first_section(self, preferred_type="movie"):
        sections = self.home.get("sections") or []
        return next((s for s in sections if s.get("type") == preferred_type), sections[0] if sections else None)

    # ── Navigation Stack ───────────────────────────────────────────────────

    def navigate(self, screen, show=True, origin_focus=None):
        if self.modal:
            self.close_modal(refocus=False)
        focus = origin_focus if (origin_focus and origin_focus != MODAL) else self.getFocusId()
        if not focus or focus == MODAL:
            focus = self.focus if (self.focus and self.focus != MODAL) else self._fallback_focus()
        self.pending_origin_focus = None
        self._cancel_jobs(("shuffle", "play", "next_up"))
        if self.screen == "wall" and screen != "wall":
            with self._lock:
                self.pending_wallart = self.pending_scrub = self.pending_rail = self.pending_wall_mode = None
            self._cancel_jobs((WALL, JUMP, 202))
        parent = None
        if self.screen == "detail" or (self.screen == "wall" and screen == "wall"):
            with self._lock:
                self.pending_art = self.pending_cast = self.pending_opts = self.pending_season = None
                self.pending_wall_mode = None
            self._cancel_jobs((WALL, JUMP, 202, SEASONS, EPISODES, RELATED, COLLECTION,
                               "details", "detail_enrich", 306, 307, "open_season"))
            parent = (
                self.section, self.wall_mode, self.wall_tabbed, self.collection_key, self.collection_title,
                self.search, self.sort, self.filter, self.genre, self.genre_title,
                self.actor, self.actor_id, self.actor_thumb, self.wall_total,
                self.series, self.active_season, self.current, self.collection_tag,
                self.track_key, self.tracks.copy(), self.version,
                self.default_version, self.default_tracks.copy(),
                self.cached_versions, self.active_audio_stream, self.trailer,
                self.sources.copy(),
                {k: (self.rows[k], self.positions[k], getattr(self, "_dom_gen", {}).get(k, 0)) for k in
                 (WALL, JUMP, SCRUB, WALL_MODES, PEOPLE, SEASONS, EPISODES, CAST, COLLECTION, RELATED)
                 if k in self.rows},
            )
            if self.screen == "detail":
                for key in (SEASONS, EPISODES, CAST, COLLECTION, RELATED):
                    self.sources.pop(key, None)
                    if self.rows.get(key):
                        self.bind(key, [])
        if screen != "detail":
            self.text("poster", "")
            self.text("logo", "")
            self._set_detail_backdrop("")
        self.modal_seq += 1
        self.back_exit_until = 0
        self.stack.append((self.screen, focus, parent))
        self.screen = screen
        if show:
            self.text("screen", screen)

    def back(self):
        with self._lock:
            pending_open = ("open_screen" in self.jobs) or ("shuffle" in self.jobs)
        if pending_open:
            self._cancel_jobs(("open_screen", "shuffle", "play", "next_up"))
            self._clear_loading()
            self.busy_since = 0
            self.text("busy", "")
            self._restore_lost_focus()
            return
        if not self.stack:
            with self._lock:
                self.pending_tab = self.pending_wall_mode = None
            focus = self.getFocusId()
            if self.screen == "wall" and self.wall_tabbed and focus != LIBRARIES:
                self.back_exit_until = 0
                self.focus_on(LIBRARIES)
                return
            if self.screen == "home" and focus in (CONTINUE, RECENT, TOP_UNWATCHED):
                self.back_exit_until = 0
                self.focus_on(LIBRARIES if self.rows.get(LIBRARIES) else 101)
                return
            now = time.monotonic()
            if now < self.back_exit_until:
                self.alive = False
                self._notify()
            else:
                self.back_exit_until = now + 2.5
                self.toast(tr("再按一次返回退出"), 2.0)
            return
        self.modal_seq += 1
        self.back_exit_until = 0
        if self.screen == "detail":
            controls = (SEASONS, EPISODES, CAST, COLLECTION, RELATED, "details", "detail_enrich", 306, 307, "open_season", "play", "next_up")
        else:
            controls = (WALL, JUMP, SCRUB, WALL_MODES, PEOPLE, 202, "shuffle", "play", "next_up")
        self.screen, self.focus, parent = self.stack.pop()
        self._cancel_jobs(controls)
        for control in controls:
            self.sources.pop(control, None)
            if control in self.rows:
                self.bind(control, [])
        with self._lock:
            self.pending_art = self.pending_wallart = self.pending_cast = None
            self.pending_opts = self.pending_scrub = self.pending_rail = None
            self.pending_season = self.pending_wall_mode = None
        self.detail_art = ""
        self.text("empty", "")
        if parent:
            (
                self.section, self.wall_mode, self.wall_tabbed, self.collection_key, self.collection_title,
                self.search, self.sort, self.filter, self.genre, self.genre_title,
                self.actor, self.actor_id, self.actor_thumb, self.wall_total,
                self.series, self.active_season, self.current, self.collection_tag,
                self.track_key, self.tracks, self.version,
                self.default_version, self.default_tracks,
                self.cached_versions, self.active_audio_stream, self.trailer,
                self.sources, lists,
            ) = parent
            self.text("wall_tabbed", "yes" if self.wall_tabbed else "")
            self.text("series", "yes" if self.series else "")
            self.text("col_title", self.collection_tag)
            self.text("has_trailer", "yes" if self.trailer else "")
            dom_gen = getattr(self, "_dom_gen", {})
            for key, entry in lists.items():
                if key == WALL_MODES:
                    continue
                rows, pos = entry[0], entry[1]
                saved_gen = entry[2] if len(entry) > 2 else 0
                if saved_gen and dom_gen.get(key) == saved_gen and self.rows.get(key) is rows:
                    self.positions[key] = pos
                    self.text("has" + str(key), "yes" if rows else "")
                    if rows:
                        try:
                            self.getControl(key).selectItem(min(max(0, pos), len(rows) - 1))
                        except RuntimeError:
                            self.bind(key, rows, pos)
                else:
                    self.bind(key, rows, pos)
            if self.screen == "wall" or self.section:
                self.wall_header()
            if self.screen == "detail":
                ep_src = self.sources.get(EPISODES) or {}
                ep_rows = self.rows.get(EPISODES)
                self.text("season_progress", season_progress_text(
                    self.active_season, ep_rows,
                    complete=bool(ep_rows) and ep_src.get("start", 0) == 0 and not ep_src.get("next")))
                if self.cached_versions:
                    self.update_active_tracks(refresh_media=False)
                else:
                    self.track_key = None
                self.describe(self.current, immediate_art=True, fetch_opts=not self.cached_versions)
            elif self.screen == "wall":
                self.ensure_scrub()
                if self.rows.get(WALL):
                    pos = self.positions.get(WALL, 0)
                    if 0 <= pos < len(self.rows[WALL]):
                        self.wall_highlight(self.rows[WALL][pos], immediate=True)
                    self.sync_wall_rail()
                else:
                    self.wall_art = self.wall_logo = ""
                    self.text("wallart", "")
                    self.text("walllogo", "")
                    self.text("empty", "" if self.rows.get(PEOPLE) else tr("暂无内容"))
        elif self.screen == "wall":
            self.ensure_scrub()
            if self.rows.get(WALL):
                pos = self.positions.get(WALL, 0)
                if 0 <= pos < len(self.rows[WALL]):
                    self.wall_highlight(self.rows[WALL][pos], immediate=True)
            else:
                self.wall_art = self.wall_logo = ""
                self.text("wallart", "")
                self.text("walllogo", "")
                self.text("empty", "" if self.rows.get(PEOPLE) else tr("暂无内容"))
        elif self.screen == "home":
            self.wall_tabbed = False
            self.text("wall_tabbed", "")
            self.wall_art = self.wall_logo = ""
            for key in ("wallart", "walllogo", "wall_count", "can_shuffle"):
                self.text(key, "")
        if self.screen != "detail":
            self.text("poster", "")
            self.text("logo", "")
            self._set_detail_backdrop("")
        if self.screen == "home" and self.focus in (CONTINUE, RECENT, TOP_UNWATCHED) and not self.rows.get(self.focus):
            self.focus = next((c for c in (CONTINUE, RECENT, TOP_UNWATCHED, LIBRARIES) if self.rows.get(c)), 101)
        self.text("screen", self.screen)
        self.focus_on(self.focus)
        if self.screen == "wall" and getattr(self, "_wall_watch_dirty", False):
            self._wall_watch_dirty = False
            if self.filter in ("unwatched", "watched", "progress"):
                self.reload_wall(focus_wall=False)

    # ── Library / Search / Actor / Collection Wall ─────────────────────────

    def open_wall(self, section=None, search="", actor="", person="", thumb="",
                  collection_key="", collection_title="", initial_filter="", initial_sort="",
                  origin_focus=None):
        if initial_filter == "unwatched":
            wall_mode = "unwatched"
        elif initial_filter == "uhd":
            wall_mode = "uhd"
        else:
            wall_mode = "all"
        spec = dict(
            section=section, wall_mode=wall_mode,
            collection_key=collection_key, collection_title=collection_title,
            search=search, sort=initial_sort, filter=initial_filter,
            genre="", genre_title="",
            actor=actor, actor_id=person, actor_thumb=thumb,
        )
        self._load_wall(spec, enter=True, tabbed=False, focus_wall=True,
                        origin_focus=origin_focus if origin_focus is not None else self.getFocusId())

    def _commit_wall(self, spec, page, letters_reply, enter=False, tabbed=False, focus_wall=True):
        sec = spec["section"]
        wall_mode = spec["wall_mode"]
        col_key = spec["collection_key"]
        if col_key:
            kind, key = "collection_items", col_key
        elif sec and wall_mode == "collections":
            kind, key = "collections", sec["key"]
        elif sec:
            kind, key = sec["type"], sec["key"]
        else:
            kind, key = ("actor" if spec["actor"] else "search"), ""
        self.section = spec["section"]
        self.wall_mode = spec["wall_mode"]
        self.wall_tabbed = bool(tabbed)
        self.text("wall_tabbed", "yes" if self.wall_tabbed else "")
        self.collection_key = spec["collection_key"]
        self.collection_title = spec["collection_title"]
        self.search = spec["search"]
        self.sort = spec["sort"]
        self.filter = spec["filter"]
        self.genre = spec["genre"]
        self.genre_title = spec["genre_title"]
        self.actor = spec["actor"]
        self.actor_id = spec["actor_id"]
        self.actor_thumb = spec["actor_thumb"]
        self._set_detail_backdrop("")
        cur_focus = self.getFocusId()
        if not focus_wall and cur_focus not in (LIBRARIES, 101, 103, WALL_MODES, MODAL, MODAL_SCROLL):
            focus_wall = True
        with self._lock:
            self.pending_wallart = self.pending_scrub = self.pending_rail = self.pending_wall_mode = None
        self.wall_refocus = True
        self.text("scrub_label", "")

        rows = page.get("items") or []
        people_hits = (page.get("people") or []) if kind == "search" else []
        self.bind(PEOPLE, people_hits)
        letters = (letters_reply.get("letters") or []) if letters_reply else []
        total = page.get("total")
        if total is None and letters_reply and letters_reply.get("total") is not None:
            total = letters_reply["total"]
        self.wall_total = total or len(rows)
        self.sources[WALL] = dict(kind=kind, key=key, start=page.get("start", 0), next=page.get("next", 0), target={})
        self.wall_header()
        self.bind(WALL, rows, 0)
        self.bind(JUMP, letters if len(letters) > 1 else [])
        self.ensure_scrub()

        if rows:
            self.text("empty", "")
            self.wall_highlight(rows[0], immediate=True)
            self.sync_wall_rail()
            target_focus = WALL
        else:
            self.wall_art = self.wall_logo = ""
            self.text("wallart", "")
            self.text("walllogo", "")
            self.text("empty", "" if people_hits else tr("暂无内容"))
            target_focus = PEOPLE if people_hits else (WALL_MODES if self.rows.get(WALL_MODES) else 203)

        if enter or tabbed:
            self.text("screen", "wall")
        self._clear_loading()
        self.pending_origin_focus = None
        if focus_wall:
            self.focus_on(target_focus)
        elif cur_focus == WALL_MODES and self.rows.get(WALL_MODES):
            self.focus_on(WALL_MODES)

    def _load_wall(self, spec, enter=False, tabbed=False, focus_wall=True, origin_focus=None):
        sec = spec["section"]
        wall_mode = spec["wall_mode"]
        col_key = spec["collection_key"]
        size = self.wall_batch()
        if col_key:
            kind, key = "collection_items", col_key
            page_args = ("collections", self.server, "items", col_key, "0", str(size))
        elif sec and wall_mode == "collections":
            kind, key = "collections", sec["key"]
            page_args = ("collections", self.server, "list", sec["key"], "0", str(size))
        elif sec:
            kind, key = sec["type"], sec["key"]
            page_args = ("shelf", self.server, kind, key, "0", str(size),
                         spec["search"], spec["sort"], spec["filter"], spec["genre"])
        else:
            kind, key = ("actor" if spec["actor"] else "search"), ""
            page_args = ("hub", self.server, kind, "0", str(size), spec["actor"] or spec["search"])
            if spec["actor_id"]:
                page_args += (spec["actor_id"],)
        want_letters = bool(sec and not col_key and wall_mode != "collections" and spec["sort"] in ("", "title"))
        letters_args = ("letters", self.server, sec["type"], sec["key"],
                        spec["search"], spec["sort"], spec["filter"], spec["genre"]) if want_letters else None
        srv = self.server

        def fetch():
            page = read(*page_args)["page"]
            if not letters_args:
                return page, None
            if page.get("hasLetters"):
                return page, {"letters": page.get("letters") or [], "total": page.get("total")}
            return page, read(*letters_args)

        def commit(result):
            page, letters_reply = result
            if self.server != srv:
                return
            if tabbed and sec and self.active_tab != sec["key"]:
                return
            if enter:
                self.navigate("wall", show=False, origin_focus=origin_focus)
            elif tabbed:
                self.screen = "wall"
            elif self.screen != "wall":
                return
            if sec and not col_key and wall_mode == "all" and not any((spec["search"], spec["sort"], spec["filter"], spec["genre"])):
                self.wall_cache[(srv, sec["key"])] = (time.monotonic(), page, letters_reply)
            self._commit_wall(spec, page, letters_reply, enter=enter, tabbed=tabbed, focus_wall=focus_wall)

        self._cancel_jobs((WALL, JUMP))
        self._schedule_loading(0.15)
        self.submit("open_screen", fetch, commit)

    def _bind_wall_modes(self):
        if not self.section or self.collection_key:
            self.text("wall_modes_n", "")
            self.bind(WALL_MODES, [])
            return
        modes = [
            {"id": "all", "label": tr("全部"), "active": self.wall_mode == "all"},
            {"id": "unwatched", "label": tr("未看"), "active": self.wall_mode == "unwatched"},
        ]
        if self.section.get("type") == "movie":
            modes.append({"id": "uhd", "label": tr("4K"), "active": self.wall_mode == "uhd"})
        modes.append({"id": "collections", "label": tr("合集"), "active": self.wall_mode == "collections"})
        active_idx = next((i for i, m in enumerate(modes) if m["active"]), 0)
        self.text("wall_modes_n", str(len(modes)))
        self.bind(WALL_MODES, modes, active_idx)

    def _set_active_wall_mode(self, mode_id):
        modes = self.rows.get(WALL_MODES) or []
        try:
            ctrl = self.getControl(WALL_MODES)
        except (RuntimeError, AttributeError):
            ctrl = None
        for i, row in enumerate(modes):
            is_act = row.get("id") == mode_id
            row["active"] = is_act
            if ctrl is not None:
                try:
                    ctrl.getListItem(i).setProperty("active", "1" if is_act else "")
                except RuntimeError:
                    pass

    def _apply_wall_mode(self, mode, focus_wall=False):
        with self._lock:
            self.pending_wall_mode = None
        if not mode or mode == self.wall_mode:
            if focus_wall and self.rows.get(WALL):
                self.focus_on(WALL)
            return
        self.wall_mode = mode
        if mode == "all":
            self.filter = ""
        elif mode == "unwatched":
            self.filter = "unwatched"
        elif mode == "uhd":
            self.filter = "uhd"
        elif mode == "collections":
            self.filter = ""
            self.search = ""
            self.sort = ""
            self.genre = ""
            self.genre_title = ""
        self._set_active_wall_mode(mode)
        self.reload_wall(focus_wall=focus_wall)

    def wall_header(self):
        self.text("empty", "")
        heading = self.collection_title or (self.section["title"] if self.section else self.actor or self.search)
        self.text("heading", heading)
        is_sec = bool(self.section and not self.collection_key)
        self.text("local", "yes" if is_sec else "")
        self.text("can_shuffle", "yes" if (is_sec and self.wall_mode != "collections") else "")
        self.text("isactor", "yes" if self.actor else "")
        self.text("wall_back", "yes" if (self.actor or self.collection_key) else "")
        self.text("actorthumb", self.actor_thumb if self.actor else "")
        self.text("has_sort", "yes" if self.sort else "")
        self.text("has_filter", "yes" if (self.filter or self.genre) else "")
        self.text("has_wallsearch", "yes" if (is_sec and self.search) else "")
        action = "清除搜索" if is_sec and self.search else "搜索"
        self.text("wallsearch", tr("返回" if (self.actor or self.collection_key) else action))
        self.text("query", "  ·  ".join(x for x in (
            self.search if is_sec else "",
            self.genre_title if is_sec else "",
            tr({"title": "标题", "recent": "最近添加", "rating": "评分", "year": "年份"}.get(self.sort, "")),
            tr({"watched": "已观看", "unwatched": "未观看", "uhd": "4K"}.get(self.filter, "")),
        ) if x))
        self._update_wall_count()
        self._bind_wall_modes()

    def _update_wall_count(self):
        if self.wall_total > 0:
            self.text("wall_count", tr("共 {n} 部").format(n=self.wall_total))
        else:
            self.text("wall_count", "")

    def reload_wall(self, focus_wall=True):
        spec = dict(
            section=self.section, wall_mode=self.wall_mode,
            collection_key=self.collection_key, collection_title=self.collection_title,
            search=self.search, sort=self.sort, filter=self.filter,
            genre=self.genre, genre_title=self.genre_title,
            actor=self.actor, actor_id=self.actor_id, actor_thumb=self.actor_thumb,
        )
        self._load_wall(spec, enter=False, tabbed=self.wall_tabbed, focus_wall=focus_wall)

    def wall_highlight(self, row, immediate=False):
        art = "" if self.reduce_motion else (row.get("art") or row.get("grandparentArt") or row.get("parentArt") or "")
        logo = row.get("clearLogo") or ""
        if art != self.wall_art or logo != self.wall_logo:
            # Always debounce invisible 1x1 GPU pre-warming so active wall scrolling
            # never triggers fanart/logo decode spikes.
            delay = 0.30 if immediate else 0.50
            with self._lock:
                self.pending_wallart = (time.monotonic() + delay, art, logo)
            self._notify()
        else:
            with self._lock:
                self.pending_wallart = None

    def wall_batch(self):
        return (50 // self.wall_cols) * self.wall_cols

    def set_wall_cols(self, cols):
        if cols not in WALL_DENSITIES:
            return
        self.wall_cols = cols
        self.wall_cache.clear()
        self.text("cols", str(cols))
        xbmcaddon.Addon().setSettingInt("wall_columns", cols)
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

    def shuffle_wall(self, origin_focus=None):
        if not self.section or self.wall_mode == "collections":
            self._restore_lost_focus()
            return
        sec = self.section
        args = ("random", self.server, sec["type"], sec["key"], self.search, self.filter, self.genre)
        def done(reply):
            self._clear_loading()
            if self.screen != "wall" or self.section != sec:
                return
            if reply.get("status") == "empty" or not reply.get("item"):
                self.toast(tr("未找到可随机播放的影片"))
                self._restore_lost_focus()
                return
            self.detail(reply["item"], origin_focus=origin_focus)
        self._schedule_loading(0.12)
        self.submit("shuffle", lambda: read(*args, allowed=("random", "empty")), done)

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
                self.getControl(JUMP).selectItem(active_i)
        if self.wall_total > self.wall_batch() and self.rows.get(SCRUB) and self.getFocusId() != SCRUB:
            step = min(SCRUB_STEPS - 1, max(0, round(global_idx * (SCRUB_STEPS - 1) / max(1, self.wall_total - 1))))
            if self.positions.get(SCRUB) != step:
                self.positions[SCRUB] = step
                self.getControl(SCRUB).selectItem(step)

    def jump_wall(self, offset, refocus_wall=True):
        src = self.sources.get(WALL)
        if not src:
            return
        max_start = max(0, self.wall_total - 1) if self.wall_total else offset
        offset = max(0, min(offset, max_start))
        # Align page start to a multiple of wall_cols so reverse-prepending never
        # shifts items horizontally into different columns.
        cols = max(1, self.wall_cols)
        page_start = (offset // cols) * cols
        target_pos = offset - page_start
        self.wall_refocus = refocus_wall
        self.pages(WALL, src["kind"], src["key"], target={"pos": target_pos}, start=page_start, clear=False)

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
        elif src["kind"] == "collections":
            args = ("collections", self.server, "list", src["key"], str(start), str(size))
        elif src["kind"] == "collection_items":
            args = ("collections", self.server, "items", src["key"], str(start), str(size))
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
        if control == WALL and not direction and src["kind"] == "search":
            people_hits = page.get("people") or []
            self.bind(PEOPLE, people_hits)
        fresh = page.get("items") or []
        rows = self.rows.get(control, [])
        limit = max(self.wall_batch() * 40, 2000) if control == WALL else BATCH[control] * 6
        pos = self.positions.get(control, 0)
        if direction:
            self.selected(control)
            pos = self.positions.get(control, pos)
        else:
            rows = []
            pos = 0
            src["start"] = page.get("start", src["start"])
        append_in_place = False
        if direction < 0:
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
            if direction > 0 and rows and fresh and len(rows) + len(fresh) <= limit:
                append_in_place = True
            rows = rows + fresh
            if len(rows) > limit:
                chunk = (self.wall_batch() * 12) if control == WALL else BATCH[control] * 2
                trim = max(len(rows) - limit, min(chunk, max(0, pos)))
                src["start"] += trim
                rows = rows[trim:]
                pos = max(0, pos - trim)
        if not rows:
            if control != WALL or self.screen == "wall":
                has_people = control == WALL and bool(self.rows.get(PEOPLE))
                self.text("empty", "" if has_people else tr("暂无内容"))
                if has_people:
                    self.focus_on(PEOPLE)
            if control == EPISODES:
                self.focus_on(SEASONS)
            elif control == SEASONS and self.screen == "detail":
                self.focus_on(CAST if self.rows.get(CAST) else (RELATED if self.rows.get(RELATED) else 302))
            return
        if not direction and control == WALL:
            want_pos = (src.get("target") or {}).pop("pos", 0)
            pos = min(max(0, want_pos), len(rows) - 1)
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
            if control == SEASONS:
                for i, r in enumerate(rows):
                    r["active"] = (i == pos)
        if control != WALL or self.screen == "wall":
            self.text("empty", "")
        if append_in_place:
            self.selected(control)
            live_pos = min(max(0, self.positions.get(control, pos)), len(rows) - 1)
            self.rows[control] = rows
            if hasattr(self, "_dom_gen"):
                self._dom_gen[control] = self._dom_gen.get(control, 0) + 1
            view = self.getControl(control)
            view.addItems([card(r, control) for r in fresh])
            # Kodi 22 resets <panel> cursor to 0 on addItems(); restore live_pos immediately.
            view.selectItem(live_pos)
            self.positions[control] = live_pos
        else:
            self.bind(control, rows, pos)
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
                    self._update_wall_count()
                    self.ensure_scrub()
                self.wall_highlight(rows[pos], immediate=True)
                self.sync_wall_rail()
                if self.wall_refocus:
                    self.focus_on(WALL)
                self.wall_refocus = True
        elif control == WALL and self.screen == "wall":
            self.sync_wall_rail()

    # ── Detail Page ────────────────────────────────────────────────────────

    def _set_active_season(self, season_key):
        seasons = self.rows.get(SEASONS) or []
        try:
            ctrl = self.getControl(SEASONS)
        except (RuntimeError, AttributeError):
            ctrl = None
        for i, row in enumerate(seasons):
            is_act = row.get("ratingKey") == season_key
            row["active"] = is_act
            if ctrl is not None:
                try:
                    ctrl.getListItem(i).setProperty("active", "1" if is_act else "")
                except RuntimeError:
                    pass

    def _bind_cast(self, cast):
        capped = (cast or [])[:MAX_CAST_ITEMS]
        existing = self.rows.get(CAST) or []
        sig_new = [(c.get("tag"), c.get("role"), c.get("thumb")) for c in capped]
        sig_old = [(c.get("tag"), c.get("role"), c.get("thumb")) for c in existing]
        if existing and sig_new == sig_old:
            self.rows[CAST] = capped
            return
        self.selected(CAST)
        pos = self.positions.get(CAST, 0) if existing else 0
        self.bind(CAST, capped, pos)

    def season(self, row, target=None, focus_episodes=True):
        with self._lock:
            self.pending_season = None
        target_ep = (target or {}).get("ratingKey", "")
        season_key = row["ratingKey"]
        series_key = (self.series or {}).get("ratingKey")
        self._set_active_season(season_key)

        def fetch():
            local = read("detail_local", self.server, "season", season_key, "", target_ep,
                         allowed=("detail_local", "miss"))
            if local.get("status") == "detail_local":
                return local, True
            return read("detail_bundle", self.server, "season", season_key, "", target_ep), False

        def commit(result):
            bundle, is_local = result
            if self.screen != "detail" or not self.series or self.series.get("ratingKey") != series_key:
                return
            self.active_season = row
            self._set_active_season(season_key)
            self.text("empty", "")
            ep_page = bundle.get("episodes") or {}
            episodes = ep_page.get("items") or []
            e_idx = min(max(0, bundle.get("episodeIndex") or 0), len(episodes) - 1) if episodes else 0
            self.sources[EPISODES] = dict(
                kind="episode", key=season_key,
                start=ep_page.get("start", 0), next=ep_page.get("next", 0), target={},
            )
            self.bind(EPISODES, episodes, e_idx)
            self.text("season_progress", season_progress_text(
                row, episodes, ep_page.get("total"),
                complete=ep_page.get("start", 0) == 0 and not ep_page.get("next"),
            ))
            active_row = episodes[e_idx] if episodes else self.series
            if is_local:
                self._prepare_local_tracks(active_row)
                self.describe(active_row, immediate_art=True, fetch_opts=False)
                if active_row and active_row.get("type") == "episode" and active_row.get("ratingKey"):
                    self.load_play_options(active_row["ratingKey"])
            else:
                self._prepare_tracks_from_bundle(active_row, bundle)
                self.describe(active_row, immediate_art=True, fetch_opts=False)
            if focus_episodes:
                self.focus_on(EPISODES if episodes else SEASONS)

        self._cancel_jobs((EPISODES, 307))
        with self._lock:
            self.pending_opts = None
        self.submit("open_season", fetch, commit)

    def detail(self, row, origin_focus=None):
        kind = row["type"]
        key = row["ratingKey"]
        target_season = ""
        target_ep = ""
        if kind == "episode" and row.get("grandparentRatingKey") and row.get("parentRatingKey"):
            kind = "show"
            key = row["grandparentRatingKey"]
            target_season = row["parentRatingKey"]
            target_ep = row["ratingKey"]
        elif kind == "season" and row.get("parentRatingKey"):
            kind = "show"
            key = row["parentRatingKey"]
            target_season = row["ratingKey"]
        elif kind == "show":
            hint = self.resume_hint.get(key) or {}
            target_season = hint.get("parentRatingKey", "")
            target_ep = hint.get("ratingKey", "")

        if origin_focus is None:
            origin_focus = self.getFocusId()
        srv = self.server

        def fetch():
            local = read("detail_local", srv, kind, key, target_season, target_ep,
                         allowed=("detail_local", "miss"))
            if local.get("status") == "detail_local":
                return local, True
            return read("detail_bundle", srv, kind, key, target_season, target_ep), False

        self._schedule_loading(0.12)
        self.submit("open_screen", fetch,
                    lambda res: self._commit_detail(res[0], kind, row, origin_focus, is_local=res[1]))

    def _prepare_local_tracks(self, row):
        self.track_key = row.get("ratingKey") if row else None
        self.tracks, self.version = {}, None
        self.default_version, self.default_tracks = None, {}
        self.cached_versions = []
        self.active_audio_stream = None
        self.trailer = None
        self.text("has_trailer", "")
        self.text("sub_empty", "")
        first_media = ((row or {}).get("Media") or [None])[0]
        placeholder_audio = audio_only_format(first_media) if first_media else ""
        self.text("audio_active", placeholder_audio or tr("音轨"))
        self.text("sub_active", tr("字幕"))

    def _prepare_tracks_from_bundle(self, row, bundle):
        self.track_key = row.get("ratingKey")
        self.tracks, self.version = {}, None
        self.default_version, self.default_tracks = None, {}
        self.cached_versions = bundle.get("versions") or []
        self.active_audio_stream = None
        extras = bundle.get("extras") or []
        self.trailer = next((e for e in extras if e.get("subtype") == "trailer"), extras[0] if extras else None)
        self.text("has_trailer", "yes" if self.trailer else "")
        self.update_active_tracks(refresh_media=False)

    def _enrich_detail(self, kind, item_key, play_key, want_related):
        srv = self.server

        def apply(reply):
            if self.screen != "detail":
                return
            anchor = (self.series or self.current or {}).get("ratingKey")
            if anchor != item_key:
                return
            if reply.get("item"):
                upd = reply["item"]
                target_dict = None
                if self.series and self.series.get("ratingKey") == item_key:
                    target_dict = self.series
                elif self.current and self.current.get("ratingKey") == item_key:
                    target_dict = self.current
                if target_dict is not None:
                    for fld in (
                        "Role", "GuestStar", "Director", "Writer", "Producer", "fullCredits",
                        "Rating", "ratingImage", "audienceRatingImage", "Media", "Genre",
                        "Collection", "studio", "tagline", "contentRating",
                    ):
                        if fld in upd:
                            target_dict[fld] = upd[fld]
                if self.current:
                    cast = people(self.current, self.series or {})
                    if cast:
                        self._bind_cast(cast)
                        self.update_facts(self.current, self.series or {}, self._props.get("logo", ""))
            logo = reply.get("clearLogo") or ""
            if logo and not logo.startswith("http"):
                # Persist newly warmed ClearLogo for subsequent visits without
                # hot-swapping text title -> ClearLogo mid-view on an open page.
                if self.series:
                    self.series["clearLogo"] = logo
                elif self.current:
                    self.current["clearLogo"] = logo
            col = (reply.get("collection") or {}).get("items") or []
            if col and not self.rows.get(COLLECTION):
                self.collection_tag = reply.get("collectionTag") or self.collection_tag
                self.text("col_title", self.collection_tag)
                self.bind(COLLECTION, col)
            rel = (reply.get("related") or {}).get("items") or []
            if rel and not self.rows.get(RELATED):
                self.bind(RELATED, rel)
            if play_key and self.track_key == play_key:
                extras = reply.get("extras") or []
                self.trailer = next((e for e in extras if e.get("subtype") == "trailer"), extras[0] if extras else None)
                self.text("has_trailer", "yes" if self.trailer else "")
                self.cached_versions = reply.get("versions") or []
                self.update_active_tracks(refresh_media=True)
                if self.current and len(self.cached_versions) > 1:
                    self.update_facts(self.current, self.series or {}, self._props.get("logo", ""))

        self.submit("detail_enrich", lambda: read("detail_enrich", srv, kind, item_key, play_key or "", "1" if want_related else "0"), apply)

    def _commit_detail(self, bundle, kind, fallback_row, origin_focus, is_local=False):
        was_detail = self.screen == "detail"
        if was_detail and xbmc.getCondVisibility("Control.IsVisible(301)"):
            self.setFocusId(301)
        self.navigate("detail", show=False, origin_focus=origin_focus)
        self.text("empty", "")
        self.text("logo", "")
        with self._lock:
            self.pending_art = self.pending_cast = self.pending_opts = self.pending_season = None
        self.detail_art = ""

        item = dict(bundle.get("item") or fallback_row or {})
        logo_override = bundle.get("clearLogo") or ""
        if logo_override and not logo_override.startswith("http"):
            item["clearLogo"] = logo_override
        elif (item.get("clearLogo") or "").startswith("http"):
            item["clearLogo"] = ""

        is_series = kind in ("show", "season")
        self.series = item if is_series else None
        self.active_season = None
        self.collection_tag = bundle.get("collectionTag") or ""
        self.text("series", "yes" if is_series else "")
        self.text("col_title", self.collection_tag)
        self.bind(COLLECTION, (bundle.get("collection") or {}).get("items") or [])
        self.bind(RELATED, (bundle.get("related") or {}).get("items") or [])

        if is_series:
            seasons_page = bundle.get("seasons")
            seasons = (seasons_page or {}).get("items") or []
            s_idx = min(max(0, bundle.get("seasonIndex") or 0), len(seasons) - 1) if seasons else 0
            if kind == "show":
                for i, s_row in enumerate(seasons):
                    s_row["active"] = (i == s_idx)
                if seasons_page is not None:
                    self.sources[SEASONS] = dict(
                        kind="season", key=item["ratingKey"],
                        start=seasons_page.get("start", 0), next=seasons_page.get("next", 0), target={},
                    )
                self.bind(SEASONS, seasons, s_idx)
                self.active_season = seasons[s_idx] if seasons else None
            else:
                one_season = dict(fallback_row, active=True)
                self.bind(SEASONS, [one_season], 0)
                self.active_season = one_season

            ep_page = bundle.get("episodes")
            episodes = (ep_page or {}).get("items") or []
            e_idx = min(max(0, bundle.get("episodeIndex") or 0), len(episodes) - 1) if episodes else 0
            if self.active_season and ep_page is not None:
                self.sources[EPISODES] = dict(
                    kind="episode", key=self.active_season["ratingKey"],
                    start=ep_page.get("start", 0), next=ep_page.get("next", 0), target={},
                )
                self.bind(EPISODES, episodes, e_idx)
                self.text("season_progress", season_progress_text(
                    self.active_season, episodes, ep_page.get("total"),
                    complete=ep_page.get("start", 0) == 0 and not ep_page.get("next"),
                ))
            else:
                self.bind(EPISODES, [])
                self.text("season_progress", season_progress_text(self.active_season))

            active_row = episodes[e_idx] if episodes else item
            target_focus = (
                EPISODES if episodes else
                SEASONS if seasons else
                CAST if people(active_row, self.series or {}) else
                RELATED if self.rows.get(RELATED) else 302
            )
        else:
            self.bind(SEASONS, [])
            self.bind(EPISODES, [])
            self.text("season_progress", "")
            active_row = item
            target_focus = 301

        if is_local:
            self._prepare_local_tracks(active_row)
        else:
            self._prepare_tracks_from_bundle(active_row, bundle)
        self.describe(active_row, immediate_art=True, fetch_opts=False)
        self._clear_loading()
        self.text("screen", "detail")
        self.focus_on(target_focus)
        if is_local:
            play_key = bundle.get("playKey") or (active_row.get("ratingKey") if active_row and active_row.get("type") in ("movie", "episode") else "")
            self._enrich_detail(kind, item["ratingKey"], play_key, want_related=not bool(self.rows.get(RELATED)))

    def _refresh_series_in_place(self):
        if not self.series or not self.series.get("ratingKey"):
            return
        srv = self.server
        show_key = self.series["ratingKey"]
        season_key = (self.active_season or {}).get("ratingKey", "")
        ep_key = (self.current or {}).get("ratingKey", "")

        def fetch():
            local = read("detail_local", srv, "show", show_key, season_key, ep_key,
                         allowed=("detail_local", "miss"))
            if local.get("status") == "detail_local":
                return local, True
            return read("detail_bundle", srv, "show", show_key, season_key, ep_key), False

        def commit(res):
            bundle, is_local = res
            if self.screen != "detail" or not self.series or self.series.get("ratingKey") != show_key:
                return
            if bundle.get("item"):
                for fld in ("viewCount", "viewOffset", "viewedLeafCount", "leafCount", "userRating"):
                    self.series.pop(fld, None)
                self.series.update(bundle["item"])
                self._sync_item_watch_state(self.series)
            seasons_page = bundle.get("seasons") or {}
            seasons = seasons_page.get("items") or []
            if seasons:
                s_idx = min(max(0, bundle.get("seasonIndex") or 0), len(seasons) - 1)
                for i, s_row in enumerate(seasons):
                    s_row["active"] = (i == s_idx)
                self.active_season = seasons[s_idx]
                self.sources[SEASONS] = dict(
                    kind="season", key=show_key,
                    start=seasons_page.get("start", 0), next=seasons_page.get("next", 0), target={},
                )
                self.bind(SEASONS, seasons, s_idx)
            ep_page = bundle.get("episodes") or {}
            episodes = ep_page.get("items") or []
            e_idx = min(max(0, bundle.get("episodeIndex") or 0), len(episodes) - 1) if episodes else 0
            if self.active_season:
                self.sources[EPISODES] = dict(
                    kind="episode", key=self.active_season["ratingKey"],
                    start=ep_page.get("start", 0), next=ep_page.get("next", 0), target={},
                )
            self.bind(EPISODES, episodes, e_idx)
            self.text("season_progress", season_progress_text(
                self.active_season, episodes, ep_page.get("total"),
                complete=ep_page.get("start", 0) == 0 and not ep_page.get("next"),
            ))
            active_row = episodes[e_idx] if episodes else self.series
            if is_local:
                self._prepare_local_tracks(active_row)
            else:
                self._prepare_tracks_from_bundle(active_row, bundle)
            self.describe(active_row, immediate_art=not self.detail_art, fetch_opts=is_local)

        self.submit("open_season", fetch, commit)

    def refresh_title(self, key):
        def update(item):
            self._sync_item_watch_state(item)
            if self.screen != "detail" or not self.current:
                return
            if self.series and self.series.get("ratingKey") == key:
                self.series.update(item)
                self.describe(self.current, immediate_art=not self.detail_art)
                return
            if self.current.get("ratingKey") != key:
                return
            for field in ("viewOffset", "viewCount", "userRating"):
                self.current.pop(field, None)
            self.current.update(item)
            self.describe(self.current, immediate_art=not self.detail_art)
        self.submit("details", lambda: read("item_details", self.server, key)["item"], update)

    def describe(self, row, immediate_art=False, fetch_opts=True):
        self.current = row
        show = self.series or {}
        hero_name = (show.get("title") if self.series else row.get("title")) or row.get("title", "")
        self.text("title", hero_name)
        self.text("longtitle", "yes" if visual_width(hero_name) > 22 else "")
        eyebrow = (show.get("originalTitle") if self.series else row.get("originalTitle")) or ""
        self.text("eyebrow", eyebrow if eyebrow != hero_name else "")
        raw_logo = row.get("clearLogo") or show.get("clearLogo") or ""
        logo = raw_logo if (raw_logo and not raw_logo.startswith("http")) else ""
        self.text("logo", logo)
        self.update_facts(row, show, logo)
        watched = bool(row.get("viewCount"))
        self.text("is_watched", "yes" if watched else "")
        self.text("watch_label", tr("标为未观看") if watched else tr("标为已观看"))
        self.text("is_rated", "yes" if row.get("userRating") else "")
        self.text("rate_label", tr("设置评分"))

        if fetch_opts and row.get("ratingKey") != self.track_key:
            self.track_key = row.get("ratingKey")
            self.tracks, self.version = {}, None
            self.default_version, self.default_tracks = None, {}
            self.cached_versions, self.active_audio_stream = [], None
            self.trailer = None
            self.text("has_trailer", "")
            self.text("sub_empty", "")
            # Show instant audio-only placeholder from row metadata while scrolling episodes.
            first_media = (row.get("Media") or [None])[0]
            placeholder_audio = audio_only_format(first_media) if first_media else ""
            self.text("audio_active", placeholder_audio or tr("音轨"))
            self.text("sub_active", tr("字幕"))
            if row["type"] in ("movie", "episode") and self.track_key:
                if immediate_art:
                    with self._lock:
                        self.pending_opts = None
                    self.load_play_options(self.track_key)
                else:
                    with self._lock:
                        self.pending_opts = (time.monotonic() + 0.12, self.track_key)
                    self._notify()

        self.media_info(row, show)
        summary = " ".join((row.get("summary") or show.get("summary") or "").split())
        plot, clipped = short_plot(summary, max_units=54, max_lines=3)
        self.text("plot", plot)
        self.text("clipped", "yes" if clipped else "")
        resuming = bool(row.get("viewOffset"))
        self.text("play", tr("继续观看") if resuming else tr("播放"))
        self.text("resuming", "yes" if resuming else "")
        if resuming and row.get("duration"):
            pct = max(3, min(97, int(100 * row["viewOffset"] / row["duration"])))
            self.text("play_progress", str(pct))
        else:
            self.text("play_progress", "")
        self.text("restart", tr("从头播放"))
        self.text("playable", "yes" if row["type"] in ("episode", "movie") else "")
        self.text("poster", show.get("thumb") or row.get("thumb"))
        if self.screen == "detail" and not self.modal:
            cur_f = self.getFocusId()
            if not resuming and (self.focus == 305 or cur_f == 305):
                self.focus_on(301)
            elif not clipped and (self.focus == 302 or cur_f == 302):
                self.focus_on(self._fallback_focus())

        art = row.get("art") or row.get("grandparentArt") or row.get("parentArt") or show.get("art") or ""
        if immediate_art or not self.detail_art:
            with self._lock:
                self.pending_art = None
            self._set_detail_backdrop(art)
        elif art != self.detail_art:
            with self._lock:
                self.pending_art = (time.monotonic() + 0.12, art)
            self._notify()
        else:
            with self._lock:
                self.pending_art = None

        cast = people(row, show)[:MAX_CAST_ITEMS]
        if cast != self.rows.get(CAST):
            if immediate_art or not self.rows.get(CAST):
                with self._lock:
                    self.pending_cast = None
                self._bind_cast(cast)
            else:
                with self._lock:
                    self.pending_cast = (time.monotonic() + 0.12, cast)
                self._notify()
        else:
            with self._lock:
                self.pending_cast = None

    def update_facts(self, row, show, logo):
        rem = remaining_text(row)
        base = facts(row, versions_count=len(self.cached_versions))
        parts = []
        if logo:
            name = (show.get("title") if self.series else row.get("title")) or ""
            if name:
                parts.append(f"[B][COLOR FFF5F7FA]{name}[/COLOR][/B]")
        if self.series and row.get("type") == "episode":
            ep_title = title(row)
            if not logo:
                ep_title = f"[B][COLOR FFF5F7FA]{ep_title}[/COLOR][/B]"
            parts.append(ep_title)
        if base:
            parts.append(base)
        if rem:
            parts.append(rem)
        self.text("facts", "   ·   ".join(parts))

    def load_play_options(self, key):
        def apply(reply):
            if self.screen != "detail" or self.track_key != key:
                return
            logo = reply.get("clearLogo") or ""
            if logo and not logo.startswith("http"):
                if self.series:
                    self.series["clearLogo"] = logo
                elif self.current:
                    self.current["clearLogo"] = logo
            extras = reply.get("extras") or []
            self.trailer = next((e for e in extras if e.get("subtype") == "trailer"), extras[0] if extras else None)
            self.text("has_trailer", "yes" if self.trailer else "")
            self.cached_versions = reply.get("versions") or []
            self.update_active_tracks()
            if self.current and len(self.cached_versions) > 1:
                self.update_facts(self.current, self.series or {}, self._props.get("logo", ""))
        self.submit(307, lambda: read("play_options", self.server, key), apply)

    def update_active_tracks(self, refresh_media=True):
        versions = self.cached_versions
        if not versions:
            self.text("audio_active", tr("音轨"))
            self.text("sub_active", tr("字幕"))
            self.text("sub_empty", "")
            return
        version = next((v for v in versions if v["id"] == self.version), None) or versions[0]
        streams = version.get("streams") or []
        audios = [s for s in streams if s.get("streamType") == 2]
        subs = [s for s in streams if s.get("streamType") == 3]

        # Apply per-series sticky track memory when switching episodes.
        series_key = (self.series or {}).get("ratingKey")
        if series_key:
            if "audio" not in self.tracks and audios:
                sticky_a = prefs.match_series_track(series_key, "audio", audios, server=self.server)
                if sticky_a:
                    self.tracks["audio"] = sticky_a
            if "subtitle" not in self.tracks and subs:
                sticky_s = prefs.match_series_track(series_key, "subtitle", subs, server=self.server)
                if sticky_s:
                    self.tracks["subtitle"] = sticky_s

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
        self.text("sub_empty", "yes" if not subs else "")

        # Always compute default_tracks for the resolved version so selecting one
        # track (audio or subtitle) never discards the other default track on play.
        defaults = {}
        if audio_s:
            defaults["audio"] = str(audio_s["id"])
        if subs:
            defaults["subtitle"] = str(sub_s["id"]) if sub_s else "off"
        self.default_tracks = defaults
        self.default_version = version["id"] if (len(versions) == 1 and not self.version) else None

        self.active_audio_stream = audio_s
        if refresh_media and self.current:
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
                if i < 7:
                    self.text(prefix + "more", "yes" if i + 1 < len(score_rows) else "")
            else:
                for k in ("icon", "wide", "val", "series"):
                    self.text(prefix + k, "")
                if i < 7:
                    self.text(prefix + "more", "")
        versions = row.get("Media") or []
        chosen = next((v for v in versions if self.version and str(v.get("id")) == str(self.version)), None)
        base_media = chosen or (versions[0] if versions else {})
        media = dict(base_media)
        if self.cached_versions:
            cached = next((v for v in self.cached_versions if self.version and str(v.get("id")) == str(self.version)), None) or self.cached_versions[0]
            if cached:
                merged = dict(base_media)
                merged.update({k: v for k, v in cached.items() if v not in (None, "", 0)})
                if not merged.get("dynamicRange"):
                    dr = dynamic_range(cached) or dynamic_range(base_media)
                    if dr:
                        merged["dynamicRange"] = dr
                media = merged
        res, hdr = quality(media)
        vcodec, acodec, channels = media_badges(media, self.active_audio_stream)
        self.text("resolution", res)
        self.text("dynamic", hdr)
        self.text("vcodec", vcodec)
        self.text("acodec", acodec)
        self.text("channels", channels)
        if acodec in ("pb-a-atmos.png", "pb-a-truehd.png", "pb-a-ddp.png", "pb-a-dd.png"):
            audio_pill = "pb-pill-dolby-58.png"
        elif acodec in ("pb-a-dtshdma.png", "pb-a-dtsx.png", "pb-a-dts.png"):
            audio_pill = "pb-pill-dts-58.png"
        else:
            audio_pill = "pb-glass-pill-58.png"
        self.text("audio_pill", audio_pill)
        self.text("has_specs", "yes" if any((res, hdr, vcodec, acodec, channels)) else "")

    def choose_track(self, kind, keep_focus=False):
        key = self.track_key
        def choose(versions):
            if self.screen != "detail" or self.track_key != key:
                return
            self.cached_versions = versions
            if not versions:
                self.toast(tr("此项目没有可直接播放的单文件版本。"))
                return

            def open_version_picker(on_picked, keep_f=False):
                items = []
                pre = 0
                for i, v in enumerate(versions):
                    is_cur = v["id"] == self.version
                    if is_cur:
                        pre = i
                    items.append({"label": version_label(v), "checked": is_cur})
                def picked(idx):
                    if 0 <= idx < len(versions):
                        on_picked(versions[idx])
                self.open_modal(tr("选择版本"), items, picked, preselect=pre, keep_focus=keep_f)

            def open_stream_picker(version, keep_f=False):
                streams = [v for v in version.get("streams", []) if v["streamType"] == (2 if kind == "audio" else 3)]
                if not streams and len(versions) <= 1:
                    self.toast(tr("无可用音轨" if kind == "audio" else "无可用字幕"))
                    return
                previous = self.tracks.get(kind, "")
                default_s = next((v for v in streams if v.get("selected")), None)
                if not default_s and kind == "audio" and streams:
                    default_s = streams[0]
                default_id = str(default_s["id"]) if default_s else ("off" if kind == "subtitle" else "")
                valid_ids = {str(v["id"]) for v in streams}
                if kind == "subtitle":
                    valid_ids.add("off")
                active_id = previous if previous in valid_ids else default_id

                items = []
                ids = []
                stream_by_id = {}
                if kind == "subtitle":
                    off_sub = tr("默认") if default_id == "off" else ""
                    items.append({"label": tr("关闭"), "sub": off_sub, "checked": active_id == "off"})
                    ids.append("off")
                for v in streams:
                    sid = str(v["id"])
                    stream_by_id[sid] = v
                    main, meta = stream_row(v, kind)
                    if sid == default_id and tr("默认") not in meta:
                        meta = " · ".join(x for x in (meta, tr("默认")) if x)
                    items.append({"label": main, "sub": meta, "checked": sid == active_id})
                    ids.append(sid)
                if len(versions) > 1:
                    items.append({"label": tr("选择版本"), "sub": version_label(version), "accent": True})
                    ids.append("__version__")
                pre = ids.index(active_id) if active_id in ids else 0
                sub = version_label(version)

                def picked(idx):
                    if idx < 0 or idx >= len(ids):
                        return
                    if ids[idx] == "__version__":
                        def swapped(v_new):
                            if v_new["id"] != version["id"]:
                                self.version = v_new["id"]
                                self.tracks = {}
                                self.update_active_tracks()
                            open_stream_picker(v_new, keep_f=True)
                        open_version_picker(swapped, keep_f=True)
                        return
                    self.version = version["id"]
                    chosen_id = ids[idx]
                    self.tracks[kind] = chosen_id
                    series_key = (self.series or {}).get("ratingKey")
                    if series_key:
                        if chosen_id == "off":
                            prefs.remember_series_track(series_key, kind, off=True, server=self.server)
                        else:
                            prefs.remember_series_track(series_key, kind, stream=stream_by_id.get(chosen_id), server=self.server)
                    self.update_active_tracks()
                    self.close_modal()

                drop_anchor = ("audio_series" if self.series else "audio_movie") if kind == "audio" else ("sub_series" if self.series else "sub_movie")
                self.open_modal(tr("音轨" if kind == "audio" else "字幕"), items, picked, preselect=pre, subtitle=sub, keep_focus=keep_f, anchor=drop_anchor)

            version = next((v for v in versions if v["id"] == self.version), None)
            if not version and len(versions) > 1:
                open_version_picker(lambda v: open_stream_picker(v, keep_f=True), keep_f=keep_focus)
                return
            open_stream_picker(version or versions[0], keep_f=keep_focus)

        if self.cached_versions:
            choose(self.cached_versions)
        else:
            self.submit(306, lambda: read("play_options", self.server, key)["versions"], choose)

    # ── Menus, Settings & Actions ──────────────────────────────────────────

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
                if self.wall_mode == "collections":
                    self.wall_mode = "all"
                self.pending_origin_focus = (self.modal or {}).get("return_focus")
                self.close_modal(refocus=False)
                self.reload_wall()
            self.open_modal(tr("按类型筛选"), rows, picked, preselect=preselect, keep_focus=keep_focus, anchor="top")
        self.submit(202, lambda: read("genres", self.server, section["type"], section["key"], "0", "50")["page"], pick)

    def open_sort_menu(self, keep_focus=False):
        options = (("", "默认"), ("title", "标题"), ("year", "年份"), ("recent", "最近添加"), ("rating", "评分"))
        keys = [x[0] for x in options]
        pre = keys.index(self.sort) if self.sort in keys else 0
        items = [{"label": tr(x[1]), "checked": x[0] == self.sort} for x in options]
        def picked(choice):
            if 0 <= choice < len(keys):
                self.sort = keys[choice]
                if self.wall_mode == "collections":
                    self.wall_mode = "all"
                self.pending_origin_focus = (self.modal or {}).get("return_focus")
                self.close_modal(refocus=False)
                self.reload_wall()
        self.open_modal(tr("排序"), items, picked, preselect=pre, keep_focus=keep_focus, anchor="top")

    def open_filter_menu(self, keep_focus=False):
        options = [
            ("", "全部", ""),
            ("unwatched", "未观看", ""),
            ("watched", "已观看", ""),
        ]
        if self.section and self.section.get("type") == "movie":
            options.append(("uhd", "4K", ""))
        options.extend([
            ("__genre__", "按类型筛选", self.genre_title),
            ("__density__", "每行海报数", tr("{n} 列").format(n=self.wall_cols)),
        ])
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
                self.wall_mode = "all"
                self.pending_origin_focus = (self.modal or {}).get("return_focus")
                self.close_modal(refocus=False)
                self.reload_wall()
            else:
                self.filter = kind
                self.wall_mode = kind if kind in ("unwatched", "uhd") else "all"
                self.pending_origin_focus = (self.modal or {}).get("return_focus")
                self.close_modal(refocus=False)
                self.reload_wall()
        self.open_modal(tr("筛选"), items, picked, preselect=pre, keep_focus=keep_focus, anchor="top")

    def context_menu(self):
        control = self.getFocusId()
        row = None
        if self.screen == "home" and control in (CONTINUE, RECENT, TOP_UNWATCHED):
            row = self.selected(control)
        elif self.screen == "wall" and control == WALL:
            row = self.selected(WALL)
        elif self.screen == "detail":
            row = self.selected(control) if control in (EPISODES, COLLECTION, RELATED) else self.current
        if not row or not row.get("ratingKey"):
            return
        kind = row.get("type")
        actions = []
        if self.screen == "home" and control == CONTINUE and kind == "episode":
            actions.append((tr("前往剧集"), lambda origin: self.detail(row, origin_focus=origin), "nav"))
        elif (self.screen in ("home", "wall") or (self.screen == "detail" and control in (COLLECTION, RELATED))) and kind != "collection":
            actions.append((tr("详情"), lambda origin: self.detail(row, origin_focus=origin), "nav"))
        if kind in ("movie", "episode"):
            if self.screen == "home" or (self.screen == "detail" and control == EPISODES):
                actions.append((tr("从头播放"), lambda _o: self.play(row, False), "stay"))
            if self.screen == "detail" and control == EPISODES:
                actions.append((tr("音轨"), lambda _o: self.choose_track("audio", keep_focus=True), "modal"))
                actions.append((tr("字幕"), lambda _o: self.choose_track("subtitle", keep_focus=True), "modal"))
            if self.screen == "detail" and control not in (COLLECTION, RELATED):
                use_cached = row.get("ratingKey") == self.track_key
                actions.append((tr("媒体信息"), lambda _o: self.open_text_modal(
                    tr("媒体信息"),
                    media_info_sheet(row, self.cached_versions if use_cached else None, version_id=self.version if use_cached else None),
                    subtitle=title(row), keep_focus=True,
                ), "modal"))
            watched = bool(row.get("viewCount"))
            actions.append((tr("标为未观看") if watched else tr("标为已观看"),
                            lambda _o: self.toggle_watched(row, "unwatched" if watched else "watched"), "stay"))
        if kind in ("movie", "show", "episode"):
            actions.append((tr("设置评分"), lambda _o: self.rate_item(row, keep_focus=True), "modal"))
        if self.screen == "wall" and self.section and not self.collection_key:
            actions.append((tr("排序"), lambda _o: self.open_sort_menu(keep_focus=True), "modal"))
            actions.append((tr("筛选"), lambda _o: self.open_filter_menu(keep_focus=True), "modal"))
            if self.wall_mode != "collections":
                actions.append((tr("随便看"), lambda origin: self.shuffle_wall(origin_focus=origin), "nav"))
        if not actions:
            return
        items = [{"label": label} for label, _, _ in actions]
        def picked(idx):
            if idx < 0 or idx >= len(actions):
                return
            origin = (self.modal or {}).get("return_focus") or control
            _, fn, mode = actions[idx]
            if mode == "nav":
                self.pending_origin_focus = origin
                self.close_modal(refocus=False)
            elif mode == "stay":
                self.close_modal(refocus=True)
            fn(origin)
        self.open_modal(title(row), items, picked)

    def _sync_item_watch_state(self, src_row):
        if not src_row or not src_row.get("ratingKey"):
            return
        key = src_row["ratingKey"]
        if getattr(self, "screen", "") != "wall":
            self._wall_watch_dirty = True

        def apply_fields(target):
            for fld in ("viewCount", "viewOffset", "progress", "duration", "leafCount", "viewedLeafCount", "lastViewedAt"):
                if fld in src_row and src_row[fld] is not None:
                    target[fld] = src_row[fld]
                elif fld in ("viewCount", "viewOffset", "progress"):
                    target.pop(fld, None)

        for cid in (WALL, EPISODES, SEASONS, COLLECTION, RELATED):
            rows = self.rows.get(cid)
            if not rows:
                continue
            hits = []
            for idx, r in enumerate(rows):
                if r.get("ratingKey") == key:
                    apply_fields(r)
                    hits.append((idx, r))
            if not hits:
                continue
            updated_in_place = True
            try:
                ctrl = self.getControl(cid)
                size_fn = getattr(ctrl, "size", None)
                ctrl_len = size_fn() if callable(size_fn) else len(rows)
                for idx, r in hits:
                    if idx < 0 or idx >= ctrl_len:
                        raise ValueError("listitem index out of range")
                    li = ctrl.getListItem(idx)
                    if li is None:
                        raise ValueError("missing listitem")
                    w_prop, p_prop = _card_watch_props(r)
                    li.setProperty("watched", w_prop)
                    li.setProperty("progress", p_prop)
            except (RuntimeError, AttributeError, ValueError, TypeError):
                updated_in_place = False
            if not updated_in_place:
                self.bind(cid, rows, self.positions.get(cid, 0))
        for _scr, _foc, parent in self.stack:
            if not parent:
                continue
            lists = parent[-1]
            for _cid, entry in lists.items():
                for r in entry[0]:
                    if r.get("ratingKey") == key:
                        apply_fields(r)

    def _propagate_watch_state(self, key, watched):
        self._sync_item_watch_state({"ratingKey": key, "viewCount": 1 if watched else 0})

    def toggle_watched(self, row, state):
        key = row["ratingKey"]
        was_watched = bool(row.get("viewCount"))
        now_watched = state == "watched"
        def done(reply):
            row["viewCount"] = 1 if now_watched else 0
            row.pop("viewOffset", None)
            row.pop("progress", None)
            self.toast(tr("观看状态已保存，本地缓存稍后更新。") if reply.get("status") == "saved_cache_error" else tr("已更新观看状态"))
            self.wall_cache.clear()
            self.load_home(initial=False)
            self._propagate_watch_state(key, now_watched)
            if self.screen == "wall" and self.filter in ("unwatched", "watched", "progress"):
                self.reload_wall(focus_wall=False)
            elif self.screen == "detail" and self.current:
                if row.get("type") == "episode" and was_watched != now_watched:
                    delta = 1 if now_watched else -1
                    if self.active_season:
                        cur_v = int(self.active_season.get("viewedLeafCount") or 0)
                        total_l = int(self.active_season.get("leafCount") or len(self.rows.get(EPISODES) or []))
                        self.active_season["viewedLeafCount"] = max(0, min(total_l, cur_v + delta))
                        if self.rows.get(SEASONS):
                            self.bind(SEASONS, self.rows[SEASONS], self.positions.get(SEASONS, 0))
                        ep_src = self.sources.get(EPISODES) or {}
                        ep_rows = self.rows.get(EPISODES) or []
                        self.text("season_progress", season_progress_text(
                            self.active_season, ep_rows,
                            complete=bool(ep_rows) and ep_src.get("start", 0) == 0 and not ep_src.get("next")))
                    if self.series and self.series.get("leafCount"):
                        s_cur = int(self.series.get("viewedLeafCount") or 0)
                        s_tot = int(self.series["leafCount"])
                        self.series["viewedLeafCount"] = max(0, min(s_tot, s_cur + delta))
                        self._sync_item_watch_state(self.series)
                self.describe(self.current, immediate_art=True)
        self.submit("watch", lambda: read("watch_mark", self.server, key, state, allowed=("ok", "saved_cache_error")), done)

    def rate_item(self, row, keep_focus=False):
        key = row["ratingKey"]

        def show_picker():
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
                    if score < 0:
                        row.pop("userRating", None)
                    else:
                        row["userRating"] = float(score)
                    self.toast(tr("评分已保存，本地缓存稍后更新。") if reply.get("status") == "saved_cache_error" else tr("评分已保存"))
                    if self.screen == "detail" and self.current:
                        self.describe(self.current, immediate_art=True)
                self.submit("rate", lambda: read("rating_set", self.server, key, str(score), allowed=("ok", "saved_cache_error")), done)
            self.open_modal(tr("设置评分"), items, picked, preselect=preselect, subtitle=title(row), keep_focus=keep_focus)

        if "userRating" not in row and "Media" not in row and "summary" not in row:
            seq = self.modal_seq
            def loaded(item):
                if self.modal_seq != seq and not keep_focus:
                    return
                if item and "userRating" in item:
                    row["userRating"] = item["userRating"]
                show_picker()
            self.submit("modal", lambda: read("item_details", self.server, key)["item"], loaded)
            return
        show_picker()

    def open_account_menu(self):
        items = [
            {"label": tr("同步范围")},
            {"label": tr("同步状态")},
            {"label": tr("切换服务器")},
            {"label": tr("插件设置")},
            {"label": tr("退出登录")},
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
            elif choice == 4:
                self.close_modal()
                if not xbmcgui.Dialog().yesno("CineBridge", tr("清除本机授权、服务器选择、媒体缓存和待发送的观看进度？")):
                    return
                def logged_out(_reply):
                    self.alive = False
                    self._notify()
                    self.close()
                self.submit("logout", lambda: read("logout", allowed=("login",)), logged_out)
        self.open_modal(self.home.get("name") or "CineBridge", items, picked, anchor="top")

    def choose_startup_delay(self, keep_focus=False):
        addon = xbmcaddon.Addon()
        try:
            current = max(0, min(30, int(addon.getSettingInt("cinema_startup_delay"))))
        except (AttributeError, TypeError, ValueError):
            current = 0
        options = (0, 3, 5, 10, 15, 30)
        if current not in options:
            options = tuple(sorted(options + (current,)))
        items = [
            {
                "label": tr("立即") if sec == 0 else tr("{n} 秒").format(n=sec),
                "checked": sec == current,
            }
            for sec in options
        ]
        pre = options.index(current)

        def picked(idx):
            if 0 <= idx < len(options):
                addon.setSettingInt("cinema_startup_delay", options[idx])
                self.open_plugin_settings(keep_focus=True, preselect=1)

        self.open_modal(tr("启动延迟"), items, picked, preselect=pre, keep_focus=keep_focus, anchor="top")

    def open_plugin_settings(self, keep_focus=False, preselect=0):
        addon = xbmcaddon.Addon()

        def delay_label():
            try:
                sec = max(0, min(30, int(addon.getSettingInt("cinema_startup_delay"))))
            except (AttributeError, TypeError, ValueError):
                sec = 0
            return tr("立即") if sec == 0 else tr("{n} 秒").format(n=sec)

        def render(pre=0):
            auto_start = addon.getSettingBool("cinema_startup")
            prefetch = addon.getSettingBool("prefetch_posters")
            items = [
                {
                    "label": tr("开机自动进入影院"),
                    "sub": tr("已开启") if auto_start else tr("已关闭"),
                    "checked": auto_start,
                },
                {
                    "label": tr("启动延迟"),
                    "sub": delay_label(),
                },
                {
                    "label": tr("预加载海报缩略图"),
                    "sub": tr("已开启") if prefetch else tr("已关闭"),
                    "checked": prefetch,
                },
                {
                    "label": tr("媒体库每行海报数"),
                    "sub": tr("{n} 列").format(n=self.wall_cols),
                },
                {
                    "label": tr("减弱动态效果（防眩晕）"),
                    "sub": tr("已开启") if self.reduce_motion else tr("已关闭"),
                    "checked": self.reduce_motion,
                },
            ]

            def picked(idx):
                if idx == 0:
                    addon.setSettingBool("cinema_startup", not addon.getSettingBool("cinema_startup"))
                    render(pre=0)
                elif idx == 1:
                    self.choose_startup_delay(keep_focus=True)
                elif idx == 2:
                    addon.setSettingBool("prefetch_posters", not addon.getSettingBool("prefetch_posters"))
                    render(pre=2)
                elif idx == 3:
                    self.choose_density(keep_focus=True)
                elif idx == 4:
                    self.reduce_motion = not self.reduce_motion
                    addon.setSettingBool("reduce_motion", self.reduce_motion)
                    self.text("reduce_motion", "yes" if self.reduce_motion else "")
                    render(pre=4)

            self.open_modal(tr("插件设置"), items, picked, preselect=pre, keep_focus=True if pre or keep_focus else False, anchor="top")

        render(preselect)

    def open_sync_settings(self, keep_focus=False):
        seq = self.modal_seq
        def pick(options):
            if self.modal_seq != seq:
                return
            libraries = options.get("sections") or []
            selected = options["selected"]
            current = 0 if selected is None else (1 if selected else 2)
            modes = [tr("全部媒体库（包括以后新增的库）"), tr("指定媒体库"), tr("仅在线浏览")]
            mode_items = [{"label": lbl, "checked": i == current} for i, lbl in enumerate(modes)]

            def save_sync(mode_idx, keys):
                self.close_modal()
                def saved(reply):
                    if reply.get("status") == "changed":
                        self.toast(tr("未保存，请重新打开同步设置。"))
                        return
                    self.toast(tr("同步范围已保存。"))
                    self.wall_cache.clear()
                    self.load_home(initial=False)
                self.submit("sync", lambda: read("sync_save", options["revision"], ("all", "selected", "none")[mode_idx], *keys, allowed=("ok", "changed")), saved)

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
        self.submit("modal", lambda: read("sync_options"), pick)

    def show_sync_status(self, keep_focus=False):
        seq = self.modal_seq
        def show(data):
            if self.modal_seq != seq:
                return
            labels = {
                "online": tr("仅在线浏览"), "idle": tr("尚未开始"), "running": tr("正在同步"),
                "complete": tr("同步完成"), "error": tr("本轮同步失败，可手动重试"),
            }
            lines = [labels.get(data.get("state"), tr("同步状态未知"))]
            if data.get("state") in ("running", "complete", "error"):
                lines.append(tr("本轮已处理 {lists} 个列表、{items} 个条目").format(
                    lists=data.get("lists", 0), items=data.get("items", 0)))
            if "websocket" in data:
                lines.append(tr("实时连接已建立" if data["websocket"] else "实时连接未建立"))
            self.open_text_modal(tr("同步状态"), "\n\n".join(lines), subtitle=self.home.get("name") or "", keep_focus=keep_focus)
        self.submit("modal", lambda: read("sync_status"), show)

    def switch_server(self, keep_focus=False):
        seq = self.modal_seq
        def pick(data):
            if self.modal_seq != seq:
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
                    if self.modal:
                        self.close_modal(refocus=False)
                    with self._lock:
                        all_keys = list(self.jobs.keys())
                    self._cancel_jobs(all_keys)
                    self._clear_loading()
                    for key in (CONTINUE, RECENT, TOP_UNWATCHED, WALL, JUMP, SCRUB, WALL_MODES, PEOPLE, SEASONS, EPISODES, CAST, COLLECTION, RELATED):
                        self.sources.pop(key, None)
                        if key in self.rows:
                            self.bind(key, [])
                    self.resume_hint.clear()
                    self.section = self.current = self.series = self.active_season = None
                    self.wall_total = 0
                    self.server = home["server"]
                    self.home = home
                    self.home_initialized = False
                    self.wall_cache.clear()
                    self.wall_tabbed = False
                    self.stack.clear()
                    self.screen = "home"
                    self.track_key = None
                    self.tracks, self.version = {}, None
                    self.cached_versions, self.active_audio_stream = [], None
                    self.hero_art = self.detail_art = self.wall_art = self.wall_logo = ""
                    self._set_detail_backdrop("")
                    with self._lock:
                        self.pending_hero = self.pending_art = self.pending_wallart = None
                        self.pending_cast = self.pending_opts = self.pending_scrub = self.pending_tab = None
                        self.pending_season = self.pending_wall_mode = None
                    self.text("screen", "home")
                    self.text("wall_tabbed", "")
                    self.text("server", home.get("name"))
                    for prop in ("hero", "herologo", "feature", "featureinfo", "featureplot"):
                        self.text(prop, "")
                    self._bind_top_tabs(home.get("sections", []), active_key="home")
                    self.submit("avatar", lambda: read("avatar", self.server).get("path"),
                                lambda path: self.text("avatar", path))
                    self.focus_on(LIBRARIES if self.rows[LIBRARIES] else 101)
                    self.load_home(initial=True)
                    if home.get("chooseSync"):
                        self.open_sync_settings()
                self.submit("modal", lambda: read("select", target, allowed=("sections",)), switched)
            self.open_modal(tr("选择 Plex 服务器"), rows, picked, preselect=preselect, keep_focus=keep_focus)
        self.submit("modal", lambda: read("servers", allowed=("servers", "unavailable")), pick)

    # ── Input & Playback ───────────────────────────────────────────────────

    def _quick_play_focused(self):
        control = self.getFocusId()
        row = None
        if self.screen == "home" and control in (CONTINUE, RECENT, TOP_UNWATCHED):
            row = self.selected(control)
        elif self.screen == "wall" and control == WALL:
            row = self.selected(WALL)
        elif self.screen == "detail":
            if control in (EPISODES, COLLECTION, RELATED):
                row = self.selected(control)
            else:
                row = self.current
        if not row or not row.get("ratingKey"):
            return
        kind = row.get("type")
        if kind in ("movie", "episode"):
            self.play(row, resume=True)
        elif kind == "show":
            key = row["ratingKey"]
            def resolved(reply):
                if not self.alive or xbmc.Player().isPlaying():
                    return
                if reply.get("status") == "empty" or not reply.get("item"):
                    self.toast(tr("该剧暂无可播放分集"))
                    return
                self.play(reply["item"], resume=True)
            self.submit("next_up", lambda: read("next_up", self.server, key, allowed=("next_up", "empty")), resolved)

    def onAction(self, action):
        key = action.getId()
        if self.modal:
            if key in BACK_ACTIONS:
                self.close_modal()
            elif self.modal.get("mode") == "text" and key == ACTION_SELECT_ITEM and self.getFocusId() == MODAL_SCROLL:
                self.close_modal()
            return
        if key in BACK_ACTIONS:
            self.back()
            return
        if key == ACTION_PLAYER_PLAY:
            self._quick_play_focused()
            return
        if key == ACTION_SHOW_INFO:
            if self.screen == "home" and self.getFocusId() == CONTINUE:
                row = self.selected(CONTINUE)
                if row:
                    self.detail(row)
                    return
            self.context_menu()
            return
        if key == ACTION_CONTEXT_MENU:
            self.context_menu()
            return
        if self.focus_request or key not in NAV_ACTIONS:
            return
        self.back_exit_until = 0
        control = self.getFocusId()
        self.focus = control
        if control != LIBRARIES:
            with self._lock:
                pt = self.pending_tab
                self.pending_tab = None
            if pt and not self.stack:
                self.activate_tab(pt[1], focus_content=(key == 4))
                if key == 4:
                    return
        if control != WALL_MODES:
            with self._lock:
                pwm = self.pending_wall_mode
                self.pending_wall_mode = None
            if pwm and self.screen == "wall":
                self._apply_wall_mode(pwm[1], focus_wall=(key == 4))
                if key == 4:
                    return
        if control != SEASONS:
            with self._lock:
                psn = self.pending_season
                self.pending_season = None
            if psn and self.screen == "detail" and self.series:
                self.season(psn[1], focus_episodes=(key == 4))
                if key == 4:
                    return
        if control not in self.rows:
            return
        row = self.selected(control)
        if not row:
            return
        if control == LIBRARIES:
            if key in (1, 2) and row.get("key") != self.active_tab:
                with self._lock:
                    self.pending_tab = (time.monotonic() + 0.14, row)
                self._notify()
            return
        if control == WALL_MODES:
            if key in (1, 2) and row.get("id") != self.wall_mode:
                with self._lock:
                    self.pending_wall_mode = (time.monotonic() + 0.16, row["id"])
                self._notify()
            return
        if control == SEASONS:
            if key in (1, 2) and row.get("ratingKey") != (self.active_season or {}).get("ratingKey"):
                with self._lock:
                    self.pending_season = (time.monotonic() + 0.18, row)
                self._notify()
            return
        if control in (CONTINUE, RECENT, TOP_UNWATCHED):
            self.highlight(row)
        if control == WALL:
            with self._lock:
                ps = self.pending_scrub
                self.pending_scrub = None
            if ps:
                self.commit_rail_jump(ps[1], refocus_wall=True)
                return
            self.wall_highlight(row)
            with self._lock:
                self.pending_rail = time.monotonic() + 0.15
            self._notify()
        if control == JUMP:
            if key in (3, 4, 5, 6, 104, 105):
                with self._lock:
                    self.pending_scrub = (time.monotonic() + 0.28, JUMP)
                self._notify()
        if control == SCRUB and self.wall_total > 0:
            if key in (3, 4, 5, 6, 104, 105):
                step = self.positions.get(SCRUB, 0)
                offset = round(step * max(0, self.wall_total - self.wall_cols) / max(1, SCRUB_STEPS - 1))
                self.text("scrub_label", f"{offset + 1} / {self.wall_total}")
                with self._lock:
                    self.pending_scrub = (time.monotonic() + 0.28, SCRUB)
                self._notify()
            else:
                src = self.sources.get(WALL) or {}
                idx = src.get("start", 0) + self.positions.get(WALL, 0)
                self.text("scrub_label", f"{min(self.wall_total, idx + 1)} / {self.wall_total}")
        if control == EPISODES and self.current != row:
            self.describe(row)
        if control in self.sources and control not in self.jobs:
            src, pos = self.sources[control], self.positions[control]
            margin = self.wall_cols * 4 if control == WALL else MARGIN[control]
            rev_margin = self.wall_cols * 2 if control == WALL else MARGIN[control]
            if pos >= len(self.rows[control]) - margin and src["next"]:
                self.extend(control, 1)
            elif pos < rev_margin and src["start"] and (control != WALL or key in (1, 3, 5, 104)):
                self.extend(control, -1)

    def play(self, row, resume=True):
        series_key = row.get("grandparentRatingKey") or ((self.series or {}).get("ratingKey") if row.get("type") == "episode" else "")
        version = None
        tracks = None
        if self.screen == "detail" and row["ratingKey"] == self.track_key:
            ver = self.version or self.default_version
            if ver:
                merged = dict(self.default_tracks)
                merged.update(self.tracks)
                version = ver
                tracks = merged
        server = self.server

        def work():
            return playback.prepare_playback(
                server,
                row["ratingKey"],
                row=row,
                resume=resume,
                version=version,
                tracks=tracks,
                series_key=series_key,
            )

        def done(prepared):
            if not prepared:
                return
            result, should_resume, explicit_tracks, resolved_series = prepared
            self._arm_playback_refresh()
            try:
                playback.play_prepared(
                    result,
                    server,
                    row=row,
                    resume=should_resume,
                    explicit_tracks=explicit_tracks,
                    series_key=resolved_series,
                )
            except playback.RequestError as err:
                self.refresh_after_play = False
                self.toast(str(err))

        self.submit("play", work, done)

    def play_trailer(self):
        if not self.trailer or not self.trailer.get("ratingKey"):
            self.toast(tr("该片暂无预告片"))
            return
        trailer = dict(self.trailer)
        server = self.server

        def work():
            return playback.prepare_playback(
                server,
                trailer["ratingKey"],
                row=trailer,
                resume=False,
                is_trailer=True,
            )

        def done(prepared):
            if not prepared:
                return
            result, _, _, _ = prepared
            try:
                playback.play_prepared(result, server, row=trailer, resume=False, is_trailer=True)
            except playback.RequestError as err:
                self.toast(str(err))

        self.submit("play", work, done)

    def start_season_queue(self):
        if not self.current or EPISODES not in self.sources:
            return
        server = self.server
        season_key = self.sources[EPISODES]["key"]
        first_key = self.current["ratingKey"]
        series_key = (self.series or {}).get("ratingKey") or self.current.get("grandparentRatingKey") or ""

        def work():
            rows = playback.collect_season_queue(server, season_key, first_key=first_key)
            if not rows:
                return None
            first = rows[0]
            prepared = playback.prepare_playback(
                server,
                first["ratingKey"],
                row=first,
                resume=True,
                series_key=series_key or first.get("grandparentRatingKey") or "",
                queued=True,
            )
            if not prepared:
                return None
            return rows, prepared

        def done(payload):
            if not payload:
                return
            rows, (result, should_resume, explicit_tracks, resolved_series) = payload
            playback.set_play_queue(server, rows[1:], series_key=resolved_series)
            self._arm_playback_refresh()
            try:
                playback.play_prepared(
                    result,
                    server,
                    row=rows[0],
                    resume=should_resume,
                    explicit_tracks=explicit_tracks,
                    series_key=resolved_series,
                    clear_queue=False,
                )
            except playback.RequestError as err:
                self.refresh_after_play = False
                playback.clear_play_queue()
                self.toast(str(err))

        self.submit("play", work, done)

    def onClick(self, control):
        if self.modal:
            if control == MODAL:
                self.selected(MODAL)
                pos = self.positions.get(MODAL, 0)
                self.modal["on_select"](pos)
            elif control == MODAL_SCROLL and self.modal.get("mode") == "text":
                self.close_modal()
            return
        if control == 101:
            self.open_search_popover()
        elif control == 203:
            if self.actor or self.collection_key:
                self.back()
                return
            if self.section and self.search:
                self.search = ""
                self.reload_wall()
                return
            term = xbmcgui.Dialog().input(tr("搜索标题"), self.search)
            if term.strip():
                self.search = term.strip()
                if self.wall_mode == "collections":
                    self.wall_mode = "all"
                self.reload_wall()
        elif control == 103:
            self.open_account_menu()
        elif control == 201:
            self.open_sort_menu()
        elif control == 202:
            self.open_filter_menu()
        elif control == 207:
            self.shuffle_wall()
        elif control == 304:
            self.play_trailer()
        elif control in (306, 307):
            self.choose_track("audio" if control == 306 else "subtitle")
        elif control in (301, 305):
            self.play(self.current, control == 301)
        elif control == 302:
            body = self.current.get("summary") or (self.series or {}).get("summary") or facts(self.current, versions_count=len(self.cached_versions))
            self.open_text_modal(title(self.current), body, subtitle=facts(self.current, versions_count=len(self.cached_versions)))
        elif control == 303:
            self.start_season_queue()
        elif control == 308 and self.current and self.current.get("ratingKey"):
            watched = bool(self.current.get("viewCount"))
            self.toggle_watched(self.current, "unwatched" if watched else "watched")
        elif control == 309 and self.current and self.current.get("ratingKey"):
            self.rate_item(self.current)
        elif control in self.rows:
            row = self.selected(control)
            if not row:
                return
            if control == LIBRARIES:
                self.activate_tab(row, focus_content=True)
            elif control == WALL_MODES:
                self._apply_wall_mode(row["id"], focus_wall=True)
            elif control == SEASONS:
                if self.active_season and row.get("ratingKey") == self.active_season.get("ratingKey") and self.rows.get(EPISODES):
                    with self._lock:
                        self.pending_season = None
                    self.focus_on(EPISODES)
                else:
                    self.season(row, focus_episodes=True)
            elif control in (CONTINUE, EPISODES) and row["type"] in ("episode", "movie"):
                self.play(row)
            elif control == JUMP:
                with self._lock:
                    self.pending_scrub = None
                self.jump_wall(row["offset"], refocus_wall=True)
            elif control == SCRUB and self.wall_total > 0:
                with self._lock:
                    self.pending_scrub = None
                step = self.positions.get(SCRUB, 0)
                offset = round(step * max(0, self.wall_total - self.wall_cols) / max(1, SCRUB_STEPS - 1))
                self.jump_wall(offset, refocus_wall=True)
            elif control in (CAST, PEOPLE):
                self.open_wall(actor=row["tag"], person=row.get("person") or identity(row), thumb=row.get("thumb", ""))
            elif control == WALL and self.wall_mode == "collections" and not self.collection_key:
                self.open_wall(collection_key=row["ratingKey"], collection_title=row.get("title", ""))
            else:
                self.detail(row)


def _pick_server(home):
    if home.get("status") == "unavailable":
        xbmcgui.Dialog().notification("CineBridge", tr("无法连接所选服务器，请重新选择。"))
    servers = home.get("servers") or []
    labels = []
    for srv in servers:
        label = srv["name"]
        if sum(1 for other in servers if other["name"] == srv["name"]) > 1:
            label += "  ·  " + srv["id"][-6:]
        if srv["id"] == home.get("last"):
            label += tr("  ·  上次使用")
        if srv.get("offline"):
            label += tr("  ·  离线")
        labels.append(label)
    labels.append(tr("刷新服务器列表"))
    choice = xbmcgui.Dialog().select(tr("选择 Plex 服务器"), labels)
    if choice < 0:
        return None
    if choice == len(servers):
        return bridge.call("servers", timeout=20)
    return bridge.call("select", servers[choice]["id"], timeout=20)


def _format_preparing_message(state):
    if not state:
        return 0, tr("正在启动本地服务并准备数据…") + "\n" + tr("首次同步或升级建索引完成后将自动进入")
    pct = max(0, min(99, int(state.get("percent") or 0)))
    phase = state.get("phase") or ""
    done = int(state.get("done") or 0)
    total = int(state.get("total") or 0)
    lines = [tr("正在准备数据，请稍候…  {percent}%").format(percent=pct)]
    if phase == "db_migrate":
        stage = state.get("stage") or ""
        if stage == "item_index" and total > 0:
            lines.append(tr("正在建立媒体库索引（{done} / {total}）…").format(done=done, total=total))
        elif stage == "credit_index":
            if total > 0:
                lines.append(tr("正在建立演职员索引（{done} / {total}）…").format(done=done, total=total))
            else:
                lines.append(tr("正在建立演职员索引…"))
        else:
            lines.append(tr("正在升级本地数据库…"))
    elif phase == "initial_sync":
        section = state.get("section") or ""
        if section and total > 0:
            lines.append(tr("正在同步「{section}」（{done} / {total}）…").format(section=section, done=min(done + 1, total), total=total))
        elif total > 0:
            lines.append(tr("正在同步本地媒体库（{done} / {total}）…").format(done=done, total=total))
        items = int(state.get("items") or 0)
        if items > 0:
            lines.append(tr("已处理 {items} 项").format(items=items))
    else:
        lines.append(tr("正在启动本地服务并准备数据…"))
    lines.append(tr("首次同步或升级建索引完成后将自动进入"))
    return pct, "\n".join(lines)


def _wait_for_ready(initial=None):
    """Block entry with a live percentage progress dialog until data is ready."""
    dlg = xbmcgui.DialogProgress()
    pct, msg = _format_preparing_message(initial)
    dlg.create("CineBridge", msg)
    dlg.update(pct, msg)
    monitor = xbmc.Monitor()
    state = initial
    seq = str((initial or {}).get("seq") or "")
    transient_errors = 0
    try:
        while not monitor.abortRequested() and not dlg.iscanceled():
            if monitor.waitForAbort(0.001):
                return "cancelled"
            if dlg.iscanceled():
                return "cancelled"
            try:
                state = bridge.call("ready_status", "wait", seq, timeout=5)
                transient_errors = 0
            except (OSError, ValueError):
                transient_errors += 1
                if transient_errors >= 35:
                    dlg.close()
                    xbmcgui.Dialog().ok("CineBridge", tr("无法启动 CineBridge 或请求超时。"))
                    return "error"
                if monitor.waitForAbort(0.25):
                    return "cancelled"
                continue
            seq = str(state.get("seq") or "")
            status = state.get("status")
            if status == "ready":
                dlg.update(100, tr("正在准备数据，请稍候…  {percent}%").format(percent=100))
                return "ready"
            if status == "preparing":
                pct, msg = _format_preparing_message(state)
                dlg.update(pct, msg)
                continue
            if status == "storage_error":
                dlg.close()
                xbmcgui.Dialog().ok("CineBridge", tr("本机存储读写失败。"))
                return "error"
            dlg.close()
            xbmcgui.Dialog().ok("CineBridge", tr("准备数据失败，请检查网络连接后重试。"))
            return "error"
        return "cancelled"
    finally:
        try:
            dlg.close()
        except Exception:
            pass


def _ensure_ready(is_startup=False):
    """Resolve data preparation, login, server selection, and initial sync before opening Cinema."""
    try:
        home = bridge.call("home", timeout=15)
    except OSError:
        if _wait_for_ready(None) != "ready":
            return None
        home = bridge.call("home", timeout=15)
    if is_startup and home.get("status") == "unavailable" and not home.get("servers"):
        monitor = xbmc.Monitor()
        for _ in range(3):
            if monitor.waitForAbort(1.5):
                return None
            if not xbmc.getCondVisibility("Window.IsActive(home) | Window.IsActive(startup)"):
                return None
            home = bridge.call("home", timeout=15)
            if home.get("status") != "unavailable" or home.get("servers"):
                break
    for _ in range(12):
        status = home.get("status")
        if status == "preparing":
            if _wait_for_ready(home) != "ready":
                return None
            home = bridge.call("home", timeout=15)
            continue
        if status == "prepare_error":
            xbmcgui.Dialog().ok("CineBridge", tr("准备数据失败，请检查网络连接后重试。"))
            return None
        if status == "sections":
            if home.get("chooseSync"):
                try:
                    playback.run_sync_settings_dialog("CineBridge")
                except playback.RequestError as err:
                    xbmcgui.Dialog().ok("CineBridge", str(err))
                    return None
                home = bridge.call("home", timeout=15)
                continue
            return home
        if status == "login":
            result = playback.link_plex("CineBridge")
            if result in ("linked", "saved"):
                home = bridge.call("home", timeout=15)
                continue
            if result:
                xbmcgui.Dialog().ok(
                    "CineBridge",
                    {
                        "expired": tr("授权码已过期，请重试。"),
                        "storage_error": tr("无法保存授权。"),
                    }.get(result, tr("授权失败，请检查网络。")),
                )
            return None
        if status == "corrupt_session":
            if not xbmcgui.Dialog().yesno("CineBridge", tr("重置损坏的授权文件并重新登录？")):
                return None
            home = bridge.call("reset_session", timeout=15)
            if home.get("status") != "login":
                xbmcgui.Dialog().ok("CineBridge", tr("本机存储读写失败。"))
                return None
            continue
        if status == "reauth":
            if not xbmcgui.Dialog().yesno("CineBridge", tr("授权已失效，请退出后重新登录。")):
                return None
            home = bridge.call("logout", timeout=15)
            if home.get("status") != "login":
                xbmcgui.Dialog().ok("CineBridge", tr("本机存储读写失败。"))
                return None
            continue
        if status in ("servers", "unavailable") and home.get("servers"):
            nxt = _pick_server(home)
            if nxt is None:
                return None
            home = nxt
            continue
        if status == "storage_error":
            xbmcgui.Dialog().ok("CineBridge", tr("本机存储读写失败。"))
        elif status == "overloaded":
            xbmcgui.Dialog().ok("CineBridge", tr("后端繁忙，请稍后重试。"))
        else:
            xbmcgui.Dialog().ok("CineBridge", tr("无法连接 Plex，请检查网络。"))
        return None
    return None


def main():
    if len(sys.argv) > 1 and sys.argv[1] == "sync_settings":
        try:
            playback.run_sync_settings_dialog("CineBridge")
        except playback.RequestError as err:
            xbmcgui.Dialog().ok("CineBridge", str(err))
        except (OSError, ValueError) as err:
            xbmc.log(f"CineBridge sync_settings failed: {err!r}", xbmc.LOGERROR)
            xbmcgui.Dialog().ok("CineBridge", tr("无法启动 CineBridge 或请求超时。"))
        return
    is_startup = len(sys.argv) > 1 and sys.argv[1] == "startup"
    addon = xbmcaddon.Addon()
    try:
        home = _ensure_ready(is_startup=is_startup)
    except (OSError, ValueError) as err:
        xbmc.log(f"CineBridge startup home call failed: {err!r}", xbmc.LOGERROR)
        xbmcgui.Dialog().notification("CineBridge", tr("读取失败，请重试。"))
        return
    if not home:
        return
    window = Cinema("CineBridge.xml", xbmcvfs.translatePath(addon.getAddonInfo("path")), "Default", "1080i")
    window.start(home)


if __name__ == "__main__":
    main()
