"""Poster wall, sliding-window pagination, and alphabet/scrub rail controller for Cinema."""
import time

import xbmcaddon

from i18n import tr


LIBRARIES, MODAL, MODAL_SCROLL = 100, 102, 104
WALL, JUMP, SCRUB, WALL_MODES, PEOPLE = 200, 204, 205, 206, 208
SEASONS, EPISODES, CAST, RELATED = 310, 320, 330, 350
SEARCH_RESULTS = 420

SCRUB_STEPS = 27
WALL_DENSITIES = (6, 7, 8, 9, 10)
BATCH = {EPISODES: 24, SEASONS: 30, SEARCH_RESULTS: 40}


class WallController:
    """Manages media wall presentation, A-Z jump rail, and sliding-window pagination."""

    def __init__(self, win):
        self.win = win

    def open_wall(self, section=None, search="", actor="", person="", thumb="",
                  collection_key="", collection_title="", initial_filter="", initial_sort="",
                  origin_focus=None):
        w = self.win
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
        w._load_wall(spec, enter=True, tabbed=False, focus_wall=True,
                     origin_focus=origin_focus if origin_focus is not None else w.getFocusId())

    def _commit_wall(self, spec, page, letters_reply, enter=False, tabbed=False, focus_wall=True):
        w = self.win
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
        w.section = spec["section"]
        w.wall_mode = spec["wall_mode"]
        w.wall_tabbed = bool(tabbed)
        w.text("wall_tabbed", "yes" if w.wall_tabbed else "")
        w.collection_key = spec["collection_key"]
        w.collection_title = spec["collection_title"]
        w.search = spec["search"]
        w.sort = spec["sort"]
        w.filter = spec["filter"]
        w.genre = spec["genre"]
        w.genre_title = spec["genre_title"]
        w.actor = spec["actor"]
        w.actor_id = spec["actor_id"]
        w.actor_thumb = spec["actor_thumb"]
        w._set_detail_backdrop("")
        cur_focus = w.getFocusId()
        if not focus_wall and cur_focus not in (LIBRARIES, 101, 103, WALL_MODES, MODAL, MODAL_SCROLL):
            focus_wall = True
        with w._lock:
            w.pending_wallart = w.pending_scrub = w.pending_rail = w.pending_wall_mode = None
        w.wall_refocus = True
        w.jump_target_pos = None
        w.text("scrub_label", "")

        rows = page.get("items") or []
        people_hits = (page.get("people") or []) if kind == "search" else []
        w.bind(PEOPLE, people_hits)
        letters = (letters_reply.get("letters") or []) if letters_reply else []
        total = page.get("total")
        if total is None and letters_reply and letters_reply.get("total") is not None:
            total = letters_reply["total"]
        w.wall_total = total or len(rows)
        w.sources[WALL] = dict(kind=kind, key=key, start=page.get("start", 0), next=page.get("next", 0), target={})
        w.text("wall_at_top", "" if page.get("start", 0) > 0 else "yes")
        w.wall_header()
        w.bind(WALL, rows, 0)
        w.bind(JUMP, letters if len(letters) > 1 else [])
        w.ensure_scrub()

        if rows:
            w.text("empty", "")
            w.wall_highlight(rows[0], immediate=True)
            w.sync_wall_rail()
            target_focus = WALL
        else:
            w.wall_art = w.wall_logo = ""
            w.text("wallart", "")
            w.text("walllogo", "")
            w.text("empty", "" if people_hits else tr("暂无内容"))
            target_focus = PEOPLE if people_hits else (WALL_MODES if w.rows.get(WALL_MODES) else 203)

        if enter or tabbed:
            w.text("screen", "wall")
        w._clear_loading()
        w.pending_origin_focus = None
        if focus_wall:
            w.focus_on(target_focus)
        elif cur_focus == WALL_MODES and w.rows.get(WALL_MODES):
            w.focus_on(WALL_MODES)

    def _load_wall(self, spec, enter=False, tabbed=False, focus_wall=True, origin_focus=None):
        w = self.win
        sec = spec["section"]
        wall_mode = spec["wall_mode"]
        col_key = spec["collection_key"]
        size = self.wall_batch()
        if col_key:
            page_args = ("collections", w.server, "items", col_key, "0", str(size))
        elif sec and wall_mode == "collections":
            page_args = ("collections", w.server, "list", sec["key"], "0", str(size))
        elif sec:
            kind, key = sec["type"], sec["key"]
            page_args = ("shelf", w.server, kind, key, "0", str(size),
                         spec["search"], spec["sort"], spec["filter"], spec["genre"])
        else:
            kind = "actor" if spec["actor"] else "search"
            page_args = ("hub", w.server, kind, "0", str(size), spec["actor"] or spec["search"])
            if spec["actor_id"]:
                page_args += (spec["actor_id"],)
        want_letters = bool(sec and not col_key and wall_mode != "collections" and spec["sort"] in ("", "title"))
        letters_args = ("letters", w.server, sec["type"], sec["key"],
                        spec["search"], spec["sort"], spec["filter"], spec["genre"]) if want_letters else None
        srv = w.server

        def fetch():
            page = w.read(*page_args)["page"]
            if not letters_args:
                return page, None
            if page.get("hasLetters"):
                return page, {"letters": page.get("letters") or [], "total": page.get("total")}
            return page, w.read(*letters_args)

        def commit(result):
            page, letters_reply = result
            if w.server != srv:
                return
            if tabbed and sec and w.active_tab != sec["key"]:
                return
            if enter:
                w.navigate("wall", show=False, origin_focus=origin_focus)
            elif tabbed:
                w.screen = "wall"
            elif w.screen != "wall":
                return
            if sec and not col_key and wall_mode == "all" and not any((spec["search"], spec["sort"], spec["filter"], spec["genre"])):
                w.wall_cache[(srv, sec["key"])] = (time.monotonic(), page, letters_reply)
            w._commit_wall(spec, page, letters_reply, enter=enter, tabbed=tabbed, focus_wall=focus_wall)

        w._cancel_jobs((WALL, JUMP))
        w._schedule_loading(0.15)
        w.submit("open_screen", fetch, commit)

    def _bind_wall_modes(self):
        w = self.win
        if not w.section or w.collection_key:
            w.text("wall_modes_n", "")
            w.bind(WALL_MODES, [])
            return
        modes = [
            {"id": "all", "label": tr("全部"), "active": w.wall_mode == "all"},
            {"id": "unwatched", "label": tr("未看"), "active": w.wall_mode == "unwatched"},
        ]
        if w.section.get("type") == "movie":
            modes.append({"id": "uhd", "label": tr("4K"), "active": w.wall_mode == "uhd"})
        modes.append({"id": "collections", "label": tr("合集"), "active": w.wall_mode == "collections"})
        active_idx = next((i for i, m in enumerate(modes) if m["active"]), 0)
        w.text("wall_modes_n", str(len(modes)))
        w.bind(WALL_MODES, modes, active_idx)

    def _set_active_wall_mode(self, mode_id):
        w = self.win
        modes = w.rows.get(WALL_MODES) or []
        try:
            ctrl = w.getControl(WALL_MODES)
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
        w = self.win
        with w._lock:
            w.pending_wall_mode = None
        if not mode or mode == w.wall_mode:
            if focus_wall and w.rows.get(WALL):
                w.focus_on(WALL)
            return
        w.wall_mode = mode
        if mode == "all":
            w.filter = ""
        elif mode == "unwatched":
            w.filter = "unwatched"
        elif mode == "uhd":
            w.filter = "uhd"
        elif mode == "collections":
            w.filter = ""
            w.search = ""
            w.sort = ""
            w.genre = ""
            w.genre_title = ""
        self._set_active_wall_mode(mode)
        w.reload_wall(focus_wall=focus_wall)

    def wall_header(self):
        w = self.win
        w.text("empty", "")
        heading = w.collection_title or (w.section["title"] if w.section else w.actor or w.search)
        w.text("heading", heading)
        is_sec = bool(w.section and not w.collection_key)
        w.text("local", "yes" if is_sec else "")
        w.text("can_shuffle", "yes" if (is_sec and w.wall_mode != "collections") else "")
        w.text("isactor", "yes" if w.actor else "")
        w.text("wall_back", "yes" if (w.actor or w.collection_key) else "")
        w.text("actorthumb", w.actor_thumb if w.actor else "")
        w.text("has_sort", "yes" if w.sort else "")
        w.text("has_filter", "yes" if (w.filter or w.genre) else "")
        w.text("has_wallsearch", "yes" if (is_sec and w.search) else "")
        action = "清除搜索" if is_sec and w.search else "搜索"
        w.text("wallsearch", tr("返回" if (w.actor or w.collection_key) else action))
        w.text("query", "  ·  ".join(x for x in (
            w.search if is_sec else "",
            w.genre_title if is_sec else "",
            tr({"title": "标题", "recent": "最近添加", "rating": "评分", "year": "年份"}.get(w.sort, "")),
            tr({"watched": "已观看", "unwatched": "未观看", "uhd": "4K"}.get(w.filter, "")),
        ) if x))
        self._update_wall_count()
        self._bind_wall_modes()

    def _update_wall_count(self):
        w = self.win
        if w.wall_total > 0:
            w.text("wall_count", tr("共 {n} 部").format(n=w.wall_total))
        else:
            w.text("wall_count", "")

    def reload_wall(self, focus_wall=True):
        w = self.win
        spec = dict(
            section=w.section, wall_mode=w.wall_mode,
            collection_key=w.collection_key, collection_title=w.collection_title,
            search=w.search, sort=w.sort, filter=w.filter,
            genre=w.genre, genre_title=w.genre_title,
            actor=w.actor, actor_id=w.actor_id, actor_thumb=w.actor_thumb,
        )
        w._load_wall(spec, enter=False, tabbed=w.wall_tabbed, focus_wall=focus_wall)

    def wall_highlight(self, row, immediate=False):
        w = self.win
        art = "" if w.reduce_motion else (row.get("art") or row.get("grandparentArt") or row.get("parentArt") or "")
        logo = row.get("clearLogo") or ""
        if art != w.wall_art or logo != w.wall_logo:
            # Always debounce invisible 1x1 GPU pre-warming so active wall scrolling
            # never triggers fanart/logo decode spikes.
            delay = 0.30 if immediate else 0.50
            with w._lock:
                w.pending_wallart = (time.monotonic() + delay, art, logo)
            w._notify()
        else:
            with w._lock:
                w.pending_wallart = None

    def wall_batch(self):
        return (50 // self.win.wall_cols) * self.win.wall_cols

    def set_wall_cols(self, cols):
        w = self.win
        if cols not in WALL_DENSITIES:
            return
        w.wall_cols = cols
        w.wall_cache.clear()
        w.text("cols", str(cols))
        xbmcaddon.Addon().setSettingInt("wall_columns", cols)
        if w.screen == "wall" and w.rows.get(WALL):
            pos = w.positions.get(WALL, 0)
            w.bind(WALL, w.rows[WALL], pos)
            w.ensure_scrub()

    def shuffle_wall(self, origin_focus=None):
        w = self.win
        if not w.section or w.wall_mode == "collections":
            w._restore_lost_focus()
            return
        sec = w.section
        args = ("random", w.server, sec["type"], sec["key"], w.search, w.filter, w.genre)

        def done(reply):
            w._clear_loading()
            if w.screen != "wall" or w.section != sec:
                return
            if reply.get("status") == "empty" or not reply.get("item"):
                w.toast(tr("未找到可随机播放的影片"))
                w._restore_lost_focus()
                return
            w.detail(reply["item"], origin_focus=origin_focus)

        w._schedule_loading(0.12)
        w.submit("shuffle", lambda: w.read(*args, allowed=("random", "empty")), done)

    def ensure_scrub(self):
        w = self.win
        if w.wall_total > self.wall_batch():
            if len(w.rows.get(SCRUB) or []) != SCRUB_STEPS:
                w.bind(SCRUB, [{"step": i} for i in range(SCRUB_STEPS)])
        elif w.rows.get(SCRUB):
            w.bind(SCRUB, [])

    def sync_wall_rail(self):
        w = self.win
        src = w.sources.get(WALL)
        if not src:
            return
        w.text("wall_at_top", "" if src.get("start", 0) > 0 else "yes")
        pos = w.positions.get(WALL, 0)
        global_idx = src.get("start", 0) + pos
        letters = w.rows.get(JUMP) or []
        if letters and w.getFocusId() != JUMP:
            active_i = 0
            for i, entry in enumerate(letters):
                if entry["offset"] <= global_idx:
                    active_i = i
                else:
                    break
            if w.positions.get(JUMP) != active_i:
                w.positions[JUMP] = active_i
                w.getControl(JUMP).selectItem(active_i)
        if w.wall_total > self.wall_batch() and w.rows.get(SCRUB) and w.getFocusId() != SCRUB:
            step = min(SCRUB_STEPS - 1, max(0, round(global_idx * (SCRUB_STEPS - 1) / max(1, w.wall_total - 1))))
            if w.positions.get(SCRUB) != step:
                w.positions[SCRUB] = step
                w.getControl(SCRUB).selectItem(step)

    def jump_wall(self, offset, refocus_wall=True):
        w = self.win
        src = w.sources.get(WALL)
        if not src:
            return
        max_start = max(0, w.wall_total - 1) if w.wall_total else offset
        offset = max(0, min(offset, max_start))
        # Align page start to a multiple of wall_cols so reverse-prepending never
        # shifts items horizontally into different columns.
        cols = max(1, w.wall_cols)
        page_start = (offset // cols) * cols
        target_pos = offset - page_start
        w.wall_refocus = refocus_wall
        w.jump_target_pos = None if refocus_wall else target_pos
        self.pages(WALL, src["kind"], src["key"], target={"pos": target_pos}, start=page_start, clear=False)

    def commit_rail_jump(self, source, refocus_wall=False):
        w = self.win
        if source == JUMP:
            row = w.selected(JUMP)
            if row:
                w.jump_wall(row["offset"], refocus_wall=refocus_wall)
        elif source == SCRUB and w.wall_total > 0:
            w.selected(SCRUB)
            step = w.positions.get(SCRUB, 0)
            offset = round(step * max(0, w.wall_total - w.wall_cols) / max(1, SCRUB_STEPS - 1))
            w.text("scrub_label", f"{offset + 1} / {w.wall_total}")
            w.jump_wall(offset, refocus_wall=refocus_wall)

    def pages(self, control, kind, key, target=None, start=0, clear=True):
        w = self.win
        if clear:
            w.bind(control, [])
        source = dict(kind=kind, key=key, start=start, next=start, target=target or {})
        w.sources[control] = source
        w.extend(control, 0)

    def extend(self, control, direction, step_offset=0):
        w = self.win
        src = w.sources[control]
        size = self.wall_batch() if control == WALL else BATCH[control]
        if direction > 0:
            start = src["next"]
        elif direction < 0:
            start = max(0, src["start"] - size)
            size = src["start"] - start
        else:
            start = src["start"]
        if control == SEARCH_RESULTS:
            query = src.get("query") or w.search_query
            if src["kind"] == "search":
                args = ("hub", w.server, "search", str(start), str(size), query)
            else:
                args = ("shelf", w.server, src["kind"], src["key"], str(start), str(size), query, "", "", "")
        elif src["kind"] in ("search", "actor"):
            args = ("hub", w.server, src["kind"], str(start), str(size), w.actor or w.search)
            if w.actor_id:
                args += (w.actor_id,)
        elif src["kind"] == "collections":
            args = ("collections", w.server, "list", src["key"], str(start), str(size))
        elif src["kind"] == "collection_items":
            args = ("collections", w.server, "items", src["key"], str(start), str(size))
        else:
            filters = (w.search, w.sort, w.filter, w.genre) if control == WALL else ()
            if not direction and control in (SEASONS, EPISODES):
                field = "parentRatingKey" if control == SEASONS else "ratingKey"
                filters = (src["target"].get(field) or "auto",)
            args = ("shelf" if control == WALL else "page", w.server, src["kind"], src["key"], str(start), str(size), *filters)
        w.submit(control, lambda: w.read(*args)["page"],
                 lambda page, s=src, step=step_offset: self.merge(control, page, direction, s, step_offset=step))

    def merge(self, control, page, direction, expected_src=None, step_offset=0):
        w = self.win
        src = w.sources.get(control)
        if src is None or (expected_src is not None and src is not expected_src):
            return
        if control == WALL and not direction and src["kind"] == "search":
            people_hits = page.get("people") or []
            w.bind(PEOPLE, people_hits)
        fresh = page.get("items") or []
        rows = w.rows.get(control, [])
        limit = max(self.wall_batch() * 40, 2000) if control == WALL else BATCH[control] * 6
        pos = w.positions.get(control, 0)
        if direction:
            w.selected(control)
            pos = w.positions.get(control, pos)
        else:
            rows = []
            pos = 0
            src["start"] = page.get("start", src["start"])
        append_in_place = False
        if direction < 0:
            if pos + len(fresh) >= limit:
                return
            rows = fresh + rows
            pos = max(0, min(pos + len(fresh) + step_offset, max(0, len(rows) - 1)))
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
            if control != WALL or w.screen == "wall":
                has_people = control == WALL and bool(w.rows.get(PEOPLE))
                w.text("empty", "" if has_people else tr("暂无内容"))
                if has_people:
                    w.focus_on(PEOPLE)
            if control == EPISODES:
                if len(w.rows.get(SEASONS) or []) > 1:
                    w.focus_on(SEASONS)
                else:
                    w.focus_on(CAST if w.rows.get(CAST) else (RELATED if w.rows.get(RELATED) else 302))
            elif control == SEASONS and w.screen == "detail":
                w.focus_on(CAST if w.rows.get(CAST) else (RELATED if w.rows.get(RELATED) else 302))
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
        if control != WALL or w.screen == "wall":
            w.text("empty", "")
        if append_in_place:
            w.selected(control)
            live_pos = min(max(0, w.positions.get(control, pos)), len(rows) - 1)
            w.rows[control] = rows
            if control == SEASONS:
                w.text("multi_season", "yes" if len(rows) > 1 else "")
            if hasattr(w, "_dom_gen"):
                w._dom_gen[control] = w._dom_gen.get(control, 0) + 1
            view = w.getControl(control)
            view.addItems([w.card(r, control) for r in fresh])
            # Kodi 22 resets <panel> cursor to 0 on addItems(); restore live_pos immediately.
            view.selectItem(live_pos)
            w.positions[control] = live_pos
        else:
            w.bind(control, rows, pos)
        if not direction:
            if control == SEASONS:
                w.season(rows[pos], src["target"])
            elif control == EPISODES:
                w.text("season_progress", w.season_progress_text(
                    w.active_season, rows, page.get("total"),
                    complete=src["start"] == 0 and not src["next"]))
                w.describe(rows[pos], immediate_art=not w.detail_art)
                w.focus_on(EPISODES)
            elif w.screen == "wall":
                if page.get("total") is not None:
                    w.wall_total = page["total"]
                    self._update_wall_count()
                    w.ensure_scrub()
                w.wall_highlight(rows[pos], immediate=True)
                w.sync_wall_rail()
                if w.wall_refocus:
                    w.focus_on(WALL)
                w.wall_refocus = True
        elif control == WALL and w.screen == "wall":
            w.sync_wall_rail()
