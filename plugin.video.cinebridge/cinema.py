"""Full-screen remote UI. Kodi owns focus and rendering, Go owns the catalogue."""
from concurrent.futures import ThreadPoolExecutor
import json
import os
import sys
import threading
import time

_ADDON_DIR = os.path.dirname(os.path.abspath(__file__))
if _ADDON_DIR not in sys.path:
    sys.path.insert(0, _ADDON_DIR)

import xbmc
import xbmcaddon
import xbmcgui
import xbmcvfs

import bridge
from cinema_detail import DetailController
from cinema_modal import ModalController
from cinema_search import SearchController
from cinema_wall import WallController
import playback
from presentation import (
    brief_specs,
    identity,
    person_initials,
    primary_rating,
    remaining_text,
    short_plot,
)
from i18n import tr


LIBRARIES, MODAL, MODAL_SCROLL, CONTINUE, RECENT, TOP_UNWATCHED = 100, 102, 104, 110, 120, 130
WALL, JUMP, SCRUB, WALL_MODES, PEOPLE = 200, 204, 205, 206, 208
SEASONS, EPISODES, CAST, RELATED, COLLECTION = 310, 320, 330, 350, 360
SEARCH_KEYPAD, SEARCH_RECENTS, SEARCH_BACK, SEARCH_PEOPLE, SEARCH_RESULTS = 400, 404, 405, 410, 420
SEARCH_BTN_BKSP, SEARCH_BTN_CLEAR, SEARCH_BTN_KBD = 401, 402, 403
DETAIL_ACTION_BTNS = (301, 305, 311, 306, 307, 303, 308, 309, 304)

SCRUB_STEPS = 27
MAX_CAST_ITEMS = 60
WALL_DENSITIES = (6, 7, 8, 9, 10)
BATCH = {EPISODES: 24, SEASONS: 30, SEARCH_RESULTS: 40}
MARGIN = {EPISODES: 5, SEASONS: 7, SEARCH_RESULTS: 15}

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
    if control == SEARCH_KEYPAD:
        return xbmcgui.ListItem(label=row.get("key", ""), offscreen=True)
    if control == SEARCH_RECENTS:
        return xbmcgui.ListItem(label=row.get("label", ""), label2=row.get("sub", ""), offscreen=True)
    if control in (CAST, PEOPLE, SEARCH_PEOPLE):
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
    elif control in (TOP_UNWATCHED, SEARCH_RESULTS):
        parts = []
        if row.get("year"):
            parts.append(str(row["year"]))
        score = primary_rating(row)
        if score:
            parts.append(score)
        if control == TOP_UNWATCHED and "4K" in brief_specs(row):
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
    elif control in (WALL, SEARCH_RESULTS, RECENT, TOP_UNWATCHED, COLLECTION, RELATED) and kind == "episode":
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
    card = staticmethod(card)
    _card_watch_props = staticmethod(_card_watch_props)
    title = staticmethod(title)
    facts = staticmethod(facts)
    season_progress_text = staticmethod(season_progress_text)
    read = staticmethod(read)
    _format_error = staticmethod(_format_error)

    def __init__(self, *args, **kwargs):
        super().__init__(*args, **kwargs)
        self.search_query = ""
        self.search_section = None
        self.pending_search = None
        self.modals = ModalController(self)
        self.wall_view = WallController(self)
        self.detail_view = DetailController(self)
        self.search_view = SearchController(self)

    def _clear_all_pending(self):
        with self._lock:
            self.pending_art = self.pending_hero = self.pending_wallart = None
            self.pending_cast = self.pending_opts = self.pending_scrub = self.pending_tab = None
            self.pending_season = self.pending_wall_mode = self.pending_search = None
            self.pending_rail = self.pending_loading = None

    def _reset_session_fields(self, home):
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
        self.search_query = ""
        self.search_section = None
        self.wall_total = 0
        self.wall_refocus = True
        self.jump_target_pos = None
        self.hero_art = self.detail_art = self.wall_art = self.wall_logo = ""
        self.track_key = None
        self.tracks = {}
        self.version = None
        self.default_version = None
        self.default_tracks = {}
        self.cached_versions = []
        self.versions_loaded = False
        self.active_audio_stream = None
        self.trailer = None
        self.collection_tag = ""
        self.current = None
        self.series = None
        self.active_season = None
        self.resume_hint = {}
        self.pending_origin_focus = None
        self.home_initialized = False
        self._wall_watch_dirty = False
        self._clear_all_pending()

    def reset_for_server(self, home):
        if self.modal:
            self.close_modal(refocus=False)
        with self._lock:
            all_keys = list(self.jobs.keys())
        self._cancel_jobs(all_keys)
        self._clear_loading()
        for key in (
            CONTINUE, RECENT, TOP_UNWATCHED, WALL, JUMP, SCRUB, WALL_MODES, PEOPLE,
            SEASONS, EPISODES, CAST, COLLECTION, RELATED,
            SEARCH_RECENTS, SEARCH_PEOPLE, SEARCH_RESULTS,
        ):
            self.sources.pop(key, None)
            if key in self.rows:
                self.bind(key, [])
        self._reset_session_fields(home)
        self._set_detail_backdrop("")
        self.text("screen", "home")
        self.text("wall_tabbed", "")
        self.text("wall_at_top", "yes")
        self.text("action_btn", "301")
        self.text("server", home.get("name"))
        for prop in (
            "hero", "herologo", "feature", "featureinfo", "featureplot",
            "wallart", "walllogo", "wall_count", "can_shuffle", "empty",
            "poster", "logo", "has_trailer", "multi_version", "version_active", "col_title",
            "search_input", "search_heading", "search_count", "search_empty",
        ):
            self.text(prop, "")
        self._bind_top_tabs(home.get("sections", []), active_key="home")
        self.submit("avatar", lambda: read("avatar", self.server).get("path"),
                    lambda path: self.text("avatar", path))
        self.focus_on(LIBRARIES if self.rows.get(LIBRARIES) else 101)
        self.load_home(initial=True)
        if home.get("chooseSync"):
            self.open_sync_settings()

    def start(self, home):
        self._lock = threading.RLock()
        self._wake = threading.Event()
        self._ui_thread_id = threading.get_ident()
        self.rows = {}
        self.positions = {}
        self.sources = {}
        self.jobs = {}
        self._dom_gen = {}
        self._props = {}
        self.focus = LIBRARIES
        self.focus_request = None
        self.modal = None
        self.modal_stack = []
        self.modal_seq = 0
        self.toast_until = 0
        self.busy_since = 0
        self.back_exit_until = 0
        self.alive = True
        self.ready = False
        self.initialized = False
        saved_cols = xbmcaddon.Addon().getSettingInt("wall_columns")
        self.wall_cols = saved_cols if saved_cols in WALL_DENSITIES else 7
        self.reduce_motion = bool(xbmcaddon.Addon().getSettingBool("reduce_motion"))
        self.art_slot = 0
        self.refresh_after_play = False
        self.play_sync_seen = ""
        self.play_sync_pending = False
        self._reset_session_fields(home)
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
                            self.pending_search,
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
            psrch = self.pending_search if self.pending_search and now >= self.pending_search[0] else None
            if psrch:
                self.pending_search = None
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
        if psrch and self.screen == "search" and not self.modal:
            self.search_view.execute_query(psrch[1])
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
        if self.screen == "search":
            return SEARCH_KEYPAD if self.rows.get(SEARCH_KEYPAD) else SEARCH_BTN_KBD
        if self.screen == "wall":
            if self.rows.get(WALL):
                return WALL
            if self.rows.get(PEOPLE):
                return PEOPLE
            return WALL_MODES if self.rows.get(WALL_MODES) else 203
        if self.screen == "detail":
            if self.rows.get(EPISODES):
                return EPISODES
            if len(self.rows.get(SEASONS) or []) > 1:
                return SEASONS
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
        if control in DETAIL_ACTION_BTNS:
            self.text("action_btn", str(control))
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

    def open_modal(self, *args, **kwargs):
        return self.modals.open_modal(*args, **kwargs)

    def open_text_modal(self, *args, **kwargs):
        return self.modals.open_text_modal(*args, **kwargs)

    def close_modal(self, *args, **kwargs):
        return self.modals.close_modal(*args, **kwargs)

    def pop_modal(self):
        return self.modals.pop_modal()

    def onFocus(self, control):
        if control in DETAIL_ACTION_BTNS:
            self.text("action_btn", str(control))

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
            ("search", "搜索"), ("back", "返回"), ("version", "版本"), ("audio", "音轨"), ("subtitle", "字幕"), ("sort", "排序"),
            ("filter", "筛选"), ("info", "详情"), ("cast", "演职人员"), ("related", "相关推荐"),
            ("continue", "继续观看"), ("recent", "最近添加"), ("top_unwatched", "高分未看"),
            ("people_heading", "相关演员"), ("queue", "连播"), ("trailer", "预告片"), ("shuffle", "随便看"),
            ("search_scope", "搜索"), ("search_placeholder", "首字母 / 拼音 / 片名"),
            ("search_bksp", "退格"), ("search_clear", "清空"), ("search_kbd", "全键盘"),
            ("search_recent_heading", "最近搜索"),
        ):
            self.text(key, tr(label))
        self.text("server", self.home.get("name"))
        self.text("cols", str(self.wall_cols))
        self.text("reduce_motion", "yes" if self.reduce_motion else "")
        self.submit("avatar", lambda: read("avatar", self.server).get("path"),
                    lambda path: self.text("avatar", path))
        self.text("screen", "home")
        self.text("wall_tabbed", "")
        self.text("wall_at_top", "yes")
        self.text("action_btn", "301")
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
        elif self.screen == "search":
            self.search_view.refresh()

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
                safe = bridge.redact_sensitive(repr(err)) if hasattr(bridge, "redact_sensitive") else repr(err)
                xbmc.log(f"CineBridge job {control!r} failed: {safe}", xbmc.LOGWARNING)
                self.toast(str(err))
                continue
            except (OSError, bridge.BackendError) as err:
                status = err.status if isinstance(err, bridge.BackendError) else "network_error"
                safe = bridge.redact_sensitive(repr(err)) if hasattr(bridge, "redact_sensitive") else repr(err)
                xbmc.log(f"CineBridge job {control!r} failed: {safe}", xbmc.LOGWARNING)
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
        if control == SEASONS:
            self.text("multi_season", "yes" if len(rows) > 1 else "")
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

    def open_search(self, section=None, initial_query="", origin_focus=None):
        return self.search_view.open_search(section=section, initial_query=initial_query, origin_focus=origin_focus)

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
        if self.screen == "search" and screen != "search":
            with self._lock:
                self.pending_search = None
            self._cancel_jobs(("search_live",))
        parent = None
        if self.screen in ("detail", "search") or (self.screen == "wall" and screen != "detail"):
            with self._lock:
                self.pending_art = self.pending_cast = self.pending_opts = self.pending_season = None
                self.pending_wall_mode = self.pending_search = None
            self._cancel_jobs((WALL, JUMP, 202, SEASONS, EPISODES, RELATED, COLLECTION,
                               "details", "detail_enrich", 306, 307, 311, "open_season", "search_live"))
            parent = (
                self.section, self.wall_mode, self.wall_tabbed, self.collection_key, self.collection_title,
                self.search, self.sort, self.filter, self.genre, self.genre_title,
                self.actor, self.actor_id, self.actor_thumb, self.wall_total,
                self.series, self.active_season, self.current, self.collection_tag,
                self.track_key, self.tracks.copy(), self.version,
                self.default_version, self.default_tracks.copy(),
                self.cached_versions, self.active_audio_stream, self.trailer,
                self._props.get("action_btn", "301"),
                self.search_query, self.search_section,
                (
                    self._props.get("search_heading", ""),
                    self._props.get("search_count", ""),
                    self._props.get("search_empty", ""),
                ),
                self.sources.copy(),
                {k: (self.rows[k], self.positions.get(k, 0), getattr(self, "_dom_gen", {}).get(k, 0)) for k in
                 (WALL, JUMP, SCRUB, WALL_MODES, PEOPLE, SEASONS, EPISODES, CAST, COLLECTION, RELATED,
                  SEARCH_KEYPAD, SEARCH_RECENTS, SEARCH_PEOPLE, SEARCH_RESULTS)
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
            controls = (SEASONS, EPISODES, CAST, COLLECTION, RELATED, "details", "detail_enrich", 306, 307, 311, "open_season", "play", "next_up")
        elif self.screen == "search":
            with self._lock:
                self.pending_search = None
            self.search_query = ""
            self.search_section = None
            for k in ("search_input", "search_heading", "search_count", "search_empty"):
                self.text(k, "")
            controls = (SEARCH_PEOPLE, SEARCH_RESULTS, "search_live", "play", "next_up")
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
            self.pending_season = self.pending_wall_mode = self.pending_search = None
        self.detail_art = ""
        self.jump_target_pos = None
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
                saved_action_btn,
                self.search_query, self.search_section, saved_search_meta,
                self.sources, lists,
            ) = parent
            self.text("wall_tabbed", "yes" if self.wall_tabbed else "")
            self.text("series", "yes" if self.series else "")
            self.text("col_title", self.collection_tag)
            self.text("has_trailer", "yes" if self.trailer else "")
            self.text("action_btn", saved_action_btn or "301")
            dom_gen = getattr(self, "_dom_gen", {})
            for key, entry in lists.items():
                if key == WALL_MODES:
                    continue
                rows, pos = entry[0], entry[1]
                saved_gen = entry[2] if len(entry) > 2 else 0
                if saved_gen and dom_gen.get(key) == saved_gen and self.rows.get(key) is rows:
                    self.positions[key] = pos
                    self.text("has" + str(key), "yes" if rows else "")
                    if key == SEASONS:
                        self.text("multi_season", "yes" if len(rows) > 1 else "")
                    if rows:
                        try:
                            self.getControl(key).selectItem(min(max(0, pos), len(rows) - 1))
                        except RuntimeError:
                            self.bind(key, rows, pos)
                else:
                    self.bind(key, rows, pos)
            if self.screen == "wall" or (self.screen != "search" and self.section):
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
            elif self.screen == "search":
                sh, sc, se = saved_search_meta
                self.text("search_heading", sh)
                self.text("search_count", sc)
                self.text("search_empty", se)
                self.search_view.restore_from_snapshot()
                if self.focus in (SEARCH_PEOPLE, SEARCH_RESULTS) and not self.rows.get(self.focus):
                    self.focus = SEARCH_KEYPAD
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

    # ── Composed Screen & Modal Delegations ────────────────────────────────

    def open_wall(self, *args, **kwargs):
        return self.wall_view.open_wall(*args, **kwargs)

    def _commit_wall(self, *args, **kwargs):
        return self.wall_view._commit_wall(*args, **kwargs)

    def _load_wall(self, *args, **kwargs):
        return self.wall_view._load_wall(*args, **kwargs)

    def _apply_wall_mode(self, *args, **kwargs):
        return self.wall_view._apply_wall_mode(*args, **kwargs)

    def wall_header(self):
        return self.wall_view.wall_header()

    def reload_wall(self, *args, **kwargs):
        return self.wall_view.reload_wall(*args, **kwargs)

    def wall_highlight(self, *args, **kwargs):
        return self.wall_view.wall_highlight(*args, **kwargs)

    def set_wall_cols(self, cols):
        return self.wall_view.set_wall_cols(cols)

    def shuffle_wall(self, *args, **kwargs):
        return self.wall_view.shuffle_wall(*args, **kwargs)

    def ensure_scrub(self):
        return self.wall_view.ensure_scrub()

    def sync_wall_rail(self):
        return self.wall_view.sync_wall_rail()

    def jump_wall(self, *args, **kwargs):
        return self.wall_view.jump_wall(*args, **kwargs)

    def commit_rail_jump(self, *args, **kwargs):
        return self.wall_view.commit_rail_jump(*args, **kwargs)

    def extend(self, *args, **kwargs):
        return self.wall_view.extend(*args, **kwargs)

    def _bind_cast(self, cast):
        return self.detail_view._bind_cast(cast)

    def season(self, *args, **kwargs):
        return self.detail_view.season(*args, **kwargs)

    def detail(self, *args, **kwargs):
        return self.detail_view.detail(*args, **kwargs)

    def _prepare_local_tracks(self, row):
        return self.detail_view._prepare_local_tracks(row)

    def _refresh_series_in_place(self):
        return self.detail_view._refresh_series_in_place()

    def refresh_title(self, key):
        return self.detail_view.refresh_title(key)

    def describe(self, *args, **kwargs):
        return self.detail_view.describe(*args, **kwargs)

    def load_play_options(self, key):
        return self.detail_view.load_play_options(key)

    def update_active_tracks(self, *args, **kwargs):
        return self.detail_view.update_active_tracks(*args, **kwargs)

    def choose_version(self, *args, **kwargs):
        return self.detail_view.choose_version(*args, **kwargs)

    def choose_track(self, *args, **kwargs):
        return self.detail_view.choose_track(*args, **kwargs)

    def open_sort_menu(self, *args, **kwargs):
        return self.modals.open_sort_menu(*args, **kwargs)

    def open_filter_menu(self, *args, **kwargs):
        return self.modals.open_filter_menu(*args, **kwargs)

    def context_menu(self):
        return self.modals.context_menu()

    def _sync_item_watch_state(self, src_row):
        return self.modals._sync_item_watch_state(src_row)

    def _propagate_watch_state(self, key, watched):
        return self.modals._propagate_watch_state(key, watched)

    def toggle_watched(self, row, state):
        return self.modals.toggle_watched(row, state)

    def rate_item(self, *args, **kwargs):
        return self.modals.rate_item(*args, **kwargs)

    def open_account_menu(self):
        return self.modals.open_account_menu()

    def open_sync_settings(self, *args, **kwargs):
        return self.modals.open_sync_settings(*args, **kwargs)

    # ── Input & Playback ───────────────────────────────────────────────────

    def _quick_play_focused(self):
        return self.detail_view._quick_play_focused()

    def onAction(self, action):
        key = action.getId()
        if self.modal:
            if key in BACK_ACTIONS:
                self.pop_modal()
            elif self.modal.get("mode") == "text" and key == ACTION_SELECT_ITEM and self.getFocusId() == MODAL_SCROLL:
                self.pop_modal()
            return
        if key == 110 and self.screen == "search" and self.search_query:
            self.search_view.backspace()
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
        prev_focus = self.focus
        control = self.getFocusId()
        self.focus = control
        if control in DETAIL_ACTION_BTNS:
            self.text("action_btn", str(control))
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
        old_pos = self.positions.get(control, 0)
        row = self.selected(control)
        if not row:
            return
        if control == LIBRARIES:
            if key in (1, 2):
                is_other = row.get("key") != self.active_tab
                with self._lock:
                    self.pending_tab = (time.monotonic() + 0.14, row) if is_other else None
                if is_other:
                    self._notify()
            return
        if control == WALL_MODES:
            if key in (1, 2):
                is_other = row.get("id") != self.wall_mode
                with self._lock:
                    self.pending_wall_mode = (time.monotonic() + 0.16, row["id"]) if is_other else None
                if is_other:
                    self._notify()
            return
        if control == SEASONS:
            if key in (1, 2):
                is_other = row.get("ratingKey") != (self.active_season or {}).get("ratingKey")
                with self._lock:
                    self.pending_season = (time.monotonic() + 0.18, row) if is_other else None
                if is_other:
                    self._notify()
            return
        if control in (CONTINUE, RECENT, TOP_UNWATCHED):
            self.highlight(row)
        if control == SEARCH_RESULTS:
            self.wall_highlight(row)
        if control == WALL:
            with self._lock:
                ps = self.pending_scrub
                self.pending_scrub = None
            if ps:
                self.commit_rail_jump(ps[1], refocus_wall=True)
                return
            if prev_focus in (JUMP, SCRUB) and key == 1:
                wall_rows = self.rows.get(WALL) or []
                target = self.jump_target_pos
                self.jump_target_pos = None
                if target is not None and 0 <= target < len(wall_rows):
                    self.positions[WALL] = target
                    try:
                        self.getControl(WALL).selectItem(target)
                    except RuntimeError:
                        pass
                    row = wall_rows[target]
                self.wall_highlight(row)
                return
            self.jump_target_pos = None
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
            if pos >= len(self.rows[control]) - margin and src["next"]:
                self.extend(control, 1)
            elif src["start"]:
                if control == WALL:
                    cols = max(1, self.wall_cols)
                    if key == 3 and old_pos < cols and pos == old_pos:
                        self.extend(WALL, -1, step_offset=-cols)
                    elif key == 1 and old_pos == 0 and pos == 0:
                        self.extend(WALL, -1, step_offset=-1)
                    elif key in (5, 104) and pos < cols * 2:
                        self.extend(WALL, -1, step_offset=-cols * 2)
                elif pos < MARGIN[control]:
                    self.extend(control, -1)

    def play(self, *args, **kwargs):
        return self.detail_view.play(*args, **kwargs)

    def play_trailer(self):
        return self.detail_view.play_trailer()

    def start_season_queue(self):
        return self.detail_view.start_season_queue()

    def onClick(self, control):
        if self.modal:
            if control == MODAL:
                self.selected(MODAL)
                pos = self.positions.get(MODAL, 0)
                self.modal["on_select"](pos)
            elif control == MODAL_SCROLL and self.modal.get("mode") == "text":
                self.pop_modal()
            return
        if control == 101:
            self.open_search(origin_focus=101)
        elif control == 203:
            if self.actor or self.collection_key:
                self.back()
                return
            if self.section and self.search:
                self.search = ""
                self.reload_wall()
                return
            self.open_search(section=self.section, origin_focus=203)
        elif control == SEARCH_BTN_BKSP:
            self.search_view.backspace()
        elif control == SEARCH_BTN_CLEAR:
            self.search_view.clear()
        elif control == SEARCH_BTN_KBD:
            self.search_view.open_system_keyboard()
        elif control == SEARCH_BACK:
            self.back()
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
        elif control == 311:
            self.choose_version()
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
            elif control == SEARCH_KEYPAD:
                self.search_view.append_char(row["key"])
            elif control == SEARCH_RECENTS:
                self.search_view.activate_recent(row)
            elif control in (CAST, PEOPLE, SEARCH_PEOPLE):
                if control == SEARCH_PEOPLE:
                    self.search_view.remember_current_query()
                self.open_wall(actor=row["tag"], person=row.get("person") or identity(row), thumb=row.get("thumb", ""))
            elif control == WALL and self.wall_mode == "collections" and not self.collection_key:
                self.open_wall(collection_key=row["ratingKey"], collection_title=row.get("title", ""))
            else:
                if control == SEARCH_RESULTS:
                    self.search_view.remember_current_query()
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
        except (AttributeError, RuntimeError):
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
            safe = bridge.redact_sensitive(repr(err)) if hasattr(bridge, "redact_sensitive") else repr(err)
            xbmc.log(f"CineBridge sync_settings failed: {safe}", xbmc.LOGERROR)
            xbmcgui.Dialog().ok("CineBridge", tr("无法启动 CineBridge 或请求超时。"))
        return
    is_startup = len(sys.argv) > 1 and sys.argv[1] == "startup"
    addon = xbmcaddon.Addon()
    try:
        home = _ensure_ready(is_startup=is_startup)
    except (OSError, ValueError) as err:
        safe = bridge.redact_sensitive(repr(err)) if hasattr(bridge, "redact_sensitive") else repr(err)
        xbmc.log(f"CineBridge startup home call failed: {safe}", xbmc.LOGERROR)
        xbmcgui.Dialog().notification("CineBridge", tr("读取失败，请重试。"))
        return
    if not home:
        return
    window = Cinema("CineBridge.xml", xbmcvfs.translatePath(addon.getAddonInfo("path")), "Default", "1080i")
    window.start(home)


if __name__ == "__main__":
    main()
