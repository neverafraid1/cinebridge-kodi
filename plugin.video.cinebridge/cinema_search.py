"""In-app frosted liquid-glass Pinyin & alphanumeric live search controller."""
import time

import xbmcgui

from i18n import tr
import prefs


LIBRARIES, CONTINUE, RECENT, TOP_UNWATCHED = 100, 110, 120, 130
WALL = 200
SEARCH_KEYPAD, SEARCH_RECENTS, SEARCH_BACK, SEARCH_PEOPLE, SEARCH_RESULTS = 400, 404, 405, 410, 420
SEARCH_BTN_BKSP, SEARCH_BTN_CLEAR, SEARCH_BTN_KBD = 401, 402, 403

KEYPAD_KEYS = tuple("ABCDEFGHIJKLMNOPQRSTUVWXYZ1234567890")
SEARCH_BATCH = 40
DEBOUNCE_SECONDS = 0.14


class SearchController:
    """Manages the 6x6 keypad dock, 140ms debounced Pinyin/title/people queries, and discovery state."""

    def __init__(self, win):
        self.win = win

    def ensure_keypad(self):
        w = self.win
        if not w.rows.get(SEARCH_KEYPAD):
            w.bind(SEARCH_KEYPAD, [{"key": ch} for ch in KEYPAD_KEYS], 0)

    def refresh_recents(self):
        w = self.win
        recents = prefs.recent_searches()
        rows = [{"kind": "term", "term": term, "label": term, "sub": tr("最近搜索")} for term in recents]
        sec = w.search_section
        if sec is None or sec.get("type") == "movie":
            if len(rows) < 6:
                rows.append({"kind": "uhd", "label": tr("4K"), "sub": tr("快捷筛选")})
            if len(rows) < 6:
                rows.append({"kind": "top_unwatched", "label": tr("高分未看"), "sub": tr("快捷筛选")})
        w.text("search_recent_heading", tr("最近搜索") if recents else tr("快捷筛选"))
        pos = min(w.positions.get(SEARCH_RECENTS, 0), max(0, len(rows) - 1))
        w.bind(SEARCH_RECENTS, rows, pos)

    def remember_current_query(self):
        w = self.win
        q = (w.search_query or "").strip()
        if q:
            prefs.add_recent_search(q)
            self.refresh_recents()

    def _scope_title(self):
        sec = self.win.search_section
        if sec and sec.get("title"):
            return tr("搜索 · {name}").format(name=sec["title"])
        return tr("搜索")

    def open_search(self, section=None, initial_query="", origin_focus=None):
        w = self.win
        w._cancel_jobs(("search_live", "open_screen"))
        w._clear_loading()
        if w.screen != "search":
            w.navigate("search", show=False, origin_focus=origin_focus)
        with w._lock:
            w.pending_search = None
        w.search_section = dict(section) if section else None
        w.search_query = (initial_query or "").strip()
        w.text("search_scope", self._scope_title())
        w.text("search_input", w.search_query)
        w.text("search_empty", "")
        self.ensure_keypad()
        self.refresh_recents()
        if w.search_query:
            self.execute_query(w.search_query)
        else:
            self._show_discovery()
        w.text("screen", "search")
        w.focus_on(SEARCH_KEYPAD)

    def restore_from_snapshot(self):
        w = self.win
        self.ensure_keypad()
        w.text("search_scope", self._scope_title())
        w.text("search_input", w.search_query)
        self.refresh_recents()

    def refresh(self):
        w = self.win
        if w.screen != "search":
            return
        if w.search_query:
            self.execute_query(w.search_query, preserve_pos=True)
        else:
            self._show_discovery(preserve_pos=True)

    def append_char(self, ch):
        w = self.win
        if not ch or len(w.search_query) >= 48:
            return
        self.set_query(w.search_query + ch, immediate=False)

    def backspace(self):
        w = self.win
        if not w.search_query:
            return False
        self.set_query(w.search_query[:-1], immediate=False)
        return True

    def clear(self):
        w = self.win
        if not w.search_query:
            return
        self.set_query("", immediate=True)

    def open_system_keyboard(self):
        w = self.win
        prev = w.search_query
        term = xbmcgui.Dialog().input(self._scope_title(), prev)
        term = (term or "").strip()
        if not term:
            return
        prefs.add_recent_search(term)
        self.refresh_recents()
        self.set_query(term, immediate=True, focus_results=True)

    def activate_recent(self, row):
        w = self.win
        if not row:
            return
        kind = row.get("kind")
        if kind == "term":
            term = (row.get("term") or "").strip()
            if term:
                prefs.add_recent_search(term)
                self.refresh_recents()
                self.set_query(term, immediate=True, focus_results=True)
            return
        if kind == "uhd":
            sec = w.search_section or w._first_section("movie")
            if sec:
                w.open_wall(section=sec, initial_filter="uhd", origin_focus=SEARCH_RECENTS)
            return
        if kind == "top_unwatched":
            sec = w.search_section or w._first_section("movie")
            if sec:
                w.open_wall(section=sec, initial_filter="unwatched", initial_sort="rating", origin_focus=SEARCH_RECENTS)

    def set_query(self, query, immediate=False, focus_results=False):
        w = self.win
        query = (query or "").strip()
        w.search_query = query
        w.text("search_input", query)
        if not query:
            with w._lock:
                w.pending_search = None
            w._cancel_jobs(("search_live",))
            self._show_discovery()
            return
        if immediate:
            with w._lock:
                w.pending_search = None
            self.execute_query(query, focus_results=focus_results)
            return
        with w._lock:
            w.pending_search = (time.monotonic() + DEBOUNCE_SECONDS, query)
        w._notify()

    def _show_discovery(self, preserve_pos=False):
        w = self.win
        w.sources.pop(SEARCH_RESULTS, None)
        w.bind(SEARCH_PEOPLE, [])
        w.text("search_empty", "")
        sec = w.search_section
        if sec is not None:
            if (
                w.section
                and w.section.get("key") == sec.get("key")
                and w.wall_mode != "collections"
                and w.rows.get(WALL)
            ):
                items = list(w.rows[WALL][:20])
                pos = w.positions.get(SEARCH_RESULTS, 0) if preserve_pos else 0
                w.text("search_heading", sec.get("title") or tr("最近添加"))
                w.text("search_count", "")
                w.bind(SEARCH_RESULTS, items, pos)
                return
            srv = w.server
            sec_copy = dict(sec)

            def fetch_scoped():
                return w.read("shelf", srv, sec_copy["type"], sec_copy["key"], "0", "20", "", "", "", "")["page"]

            def commit_scoped(page):
                if w.screen != "search" or w.search_query or w.server != srv:
                    return
                if not w.search_section or w.search_section.get("key") != sec_copy.get("key"):
                    return
                rows = page.get("items") or []
                pos = w.positions.get(SEARCH_RESULTS, 0) if preserve_pos else 0
                w.text("search_heading", sec_copy.get("title") or tr("最近添加"))
                w.text("search_count", "")
                w.bind(SEARCH_RESULTS, rows, pos)
                w.text("search_empty", "" if rows else tr("暂无内容"))

            w.submit("search_live", fetch_scoped, commit_scoped)
            return

        if w.rows.get(TOP_UNWATCHED):
            heading, items = tr("高分未看"), list(w.rows[TOP_UNWATCHED][:20])
        elif w.rows.get(RECENT):
            heading, items = tr("最近添加"), list(w.rows[RECENT][:20])
        else:
            heading, items = tr("高分未看"), []

        if items:
            pos = w.positions.get(SEARCH_RESULTS, 0) if preserve_pos else 0
            w.text("search_heading", heading)
            w.text("search_count", "")
            w.bind(SEARCH_RESULTS, items, pos)
            return

        srv = w.server

        def fetch_global():
            return w.read("shelf", srv, "top_unwatched", "", "0", "20")["page"]

        def commit_global(page):
            if w.screen != "search" or w.search_query or w.search_section is not None or w.server != srv:
                return
            rows = page.get("items") or []
            pos = w.positions.get(SEARCH_RESULTS, 0) if preserve_pos else 0
            w.text("search_heading", tr("高分未看"))
            w.text("search_count", "")
            w.bind(SEARCH_RESULTS, rows, pos)
            w.text("search_empty", "" if rows else tr("暂无内容"))

        w.submit("search_live", fetch_global, commit_global)

    def execute_query(self, query, focus_results=False, preserve_pos=False):
        w = self.win
        query = (query or "").strip()
        if not query:
            self._show_discovery(preserve_pos=preserve_pos)
            return
        srv = w.server
        sec = dict(w.search_section) if w.search_section else None
        sec_key = sec.get("key") if sec else None

        def fetch():
            if sec:
                return w.read(
                    "shelf", srv, sec["type"], sec["key"], "0", str(SEARCH_BATCH), query, "", "", "",
                )["page"]
            return w.read("hub", srv, "search", "0", str(SEARCH_BATCH), query)["page"]

        def commit(page):
            if w.screen != "search" or w.server != srv or w.search_query != query:
                return
            cur_sec_key = w.search_section.get("key") if w.search_section else None
            if cur_sec_key != sec_key:
                return
            people = (page.get("people") or []) if sec is None else []
            items = page.get("items") or []
            total = page.get("total")
            if total is None:
                total = len(items)
            w.bind(SEARCH_PEOPLE, people, 0)
            pos = w.positions.get(SEARCH_RESULTS, 0) if preserve_pos else 0
            w.bind(SEARCH_RESULTS, items, pos)
            if items and page.get("next"):
                w.sources[SEARCH_RESULTS] = dict(
                    kind=sec["type"] if sec else "search",
                    key=sec["key"] if sec else "",
                    start=page.get("start", 0),
                    next=page.get("next", 0),
                    query=query,
                    target={},
                )
            else:
                w.sources.pop(SEARCH_RESULTS, None)
            w.text("search_heading", tr("搜索结果"))
            w.text("search_count", tr("共 {n} 部").format(n=total) if total else "")
            w.text("search_empty", "" if (items or people) else tr("未找到匹配内容"))
            if focus_results:
                if items:
                    w.focus_on(SEARCH_RESULTS)
                elif people:
                    w.focus_on(SEARCH_PEOPLE)

        w.submit("search_live", fetch, commit)
