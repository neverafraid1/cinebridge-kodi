"""Modal popovers, filter/sort menus, context actions, and settings controllers for Cinema."""
import xbmcaddon
import xbmcgui

from i18n import tr
import prefs
from presentation import media_info_sheet


LIBRARIES, MODAL, MODAL_SCROLL, CONTINUE, RECENT, TOP_UNWATCHED = 100, 102, 104, 110, 120, 130
WALL, JUMP, SCRUB, WALL_MODES, PEOPLE = 200, 204, 205, 206, 208
SEASONS, EPISODES, CAST, RELATED, COLLECTION = 310, 320, 330, 350, 360
WALL_DENSITIES = (6, 7, 8, 9, 10)


class ModalController:
    """Manages modal sheets, search/filter/sort popovers, item mutations, and settings."""

    def __init__(self, win):
        self.win = win

    def _render_modal(self, state):
        w = self.win
        norm = state["items"]
        anchor = state["anchor"]
        subtitle = state["subtitle"]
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
        w.modal = state
        w.text("modal_anchor", anchor)
        w.text("modal_rows", rows_bucket)
        w.text("modal_title", state["title"])
        w.text("modal_sub", subtitle)
        w.text("modal_body", state["body"])
        w.text("modal", "yes")
        w.bind(MODAL, norm, state.get("preselect", 0))
        w.focus_on(MODAL)

    def open_modal(self, title_text, items, on_select, preselect=0, subtitle="", mode="list", body="", keep_focus=False, anchor="center", replace=False):
        w = self.win
        norm = [x if isinstance(x, dict) else {"label": str(x)} for x in items]
        if not hasattr(w, "modal_stack"):
            w.modal_stack = []
        if mode == "text":
            anchor = "text"
        if w.modal and keep_focus:
            ret = w.modal["return_focus"]
            is_same = replace or (
                w.modal.get("title") == title_text
                and w.modal.get("mode") == mode
                and w.modal.get("anchor") == anchor
            )
            if not is_same:
                w.selected(MODAL)
                cur_pos = w.positions.get(MODAL, w.modal.get("preselect", 0))
                w.modal_stack.append(dict(w.modal, preselect=cur_pos))
        else:
            w.modal_stack.clear()
            if w.modal and w.modal.get("return_focus"):
                ret = w.modal["return_focus"]
            else:
                cur = w.getFocusId()
                ret = cur if (cur and cur not in (MODAL, MODAL_SCROLL)) else w.focus
            if not ret or ret in (MODAL, MODAL_SCROLL):
                ret = w.focus if (w.focus and w.focus not in (MODAL, MODAL_SCROLL)) else w._fallback_focus()
        state = dict(
            title=title_text,
            subtitle=subtitle,
            mode=mode,
            body=body,
            items=norm,
            on_select=on_select,
            return_focus=ret,
            anchor=anchor,
            preselect=preselect,
        )
        self._render_modal(state)

    def open_text_modal(self, title_text, body, subtitle="", keep_focus=False):
        w = self.win
        w.open_modal(
            title_text,
            [{"label": tr("关闭"), "centered": True, "accent": True}],
            lambda _idx: w.pop_modal(),
            preselect=0,
            subtitle=subtitle,
            mode="text",
            body=body,
            keep_focus=keep_focus,
            anchor="text",
        )

    def pop_modal(self):
        w = self.win
        stack = getattr(w, "modal_stack", None)
        if not stack:
            self.close_modal()
            return
        w.modal_seq += 1
        prev = stack.pop()
        self._render_modal(prev)

    def close_modal(self, refocus=True):
        w = self.win
        w.modal_seq += 1
        if hasattr(w, "modal_stack"):
            w.modal_stack.clear()
        if not w.modal:
            return
        ret = w.modal["return_focus"]
        w.modal = None
        for key in ("modal", "modal_anchor", "modal_rows",
                    "modal_title", "modal_sub", "modal_body"):
            w.text(key, "")
        w.bind(MODAL, [])
        if refocus and ret:
            w.focus_on(ret)

    def open_search_popover(self):
        w = self.win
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
            origin = (w.modal or {}).get("return_focus") or 101
            if idx == 0:
                w.close_modal(refocus=False)
                term = xbmcgui.Dialog().input(tr("搜索标题"), "")
                term = term.strip()
                if term:
                    prefs.add_recent_search(term)
                    w.pending_origin_focus = origin
                    w.open_wall(search=term, origin_focus=origin)
                else:
                    w.focus_on(origin)
                return
            if idx == 1:
                w.close_modal(refocus=False)
                sec = w._first_section("movie")
                if sec:
                    w.pending_origin_focus = origin
                    w.open_wall(section=sec, initial_filter="uhd", origin_focus=origin)
                else:
                    w.focus_on(origin)
                return
            if idx == 2:
                w.close_modal(refocus=False)
                if w.rows.get(TOP_UNWATCHED):
                    if w.screen != "home" and w.rows.get(LIBRARIES):
                        w.positions[LIBRARIES] = 0
                        try:
                            w.getControl(LIBRARIES).selectItem(0)
                        except RuntimeError:
                            pass
                        w.activate_tab(w.rows[LIBRARIES][0], focus_content=False)
                    w.focus_on(TOP_UNWATCHED)
                else:
                    sec = w._first_section("movie")
                    if sec:
                        w.pending_origin_focus = origin
                        w.open_wall(section=sec, initial_filter="unwatched", initial_sort="rating", origin_focus=origin)
                    else:
                        w.focus_on(origin)
                return
            term = recents[idx - 3]
            w.close_modal(refocus=False)
            prefs.add_recent_search(term)
            w.pending_origin_focus = origin
            w.open_wall(search=term, origin_focus=origin)

        w.open_modal(tr("搜索"), items, picked, anchor="top")

    def choose_density(self, keep_focus=False, from_settings=False):
        w = self.win
        items = [{"label": tr("{n} 列").format(n=n), "checked": n == w.wall_cols} for n in WALL_DENSITIES]
        pre = WALL_DENSITIES.index(w.wall_cols)

        def picked(idx):
            if 0 <= idx < len(WALL_DENSITIES):
                w.set_wall_cols(WALL_DENSITIES[idx])
                if from_settings:
                    if getattr(w, "modal_stack", None):
                        w.modal_stack.pop()
                    self.open_plugin_settings(keep_focus=True, preselect=3, replace=True)
                else:
                    w.close_modal()

        w.open_modal(tr("每行海报数"), items, picked, preselect=pre, keep_focus=keep_focus, anchor="top")

    def choose_genre(self, keep_focus=False):
        w = self.win
        if not w.section:
            return
        section = w.section
        seq = w.modal_seq

        def pick(page):
            if w.screen != "wall" or w.section != section or w.modal_seq != seq:
                return
            items = page.get("items") or []
            if not items:
                w.toast(tr("暂无内容"))
                return
            labels = [tr("全部类型")] + [entry["title"] for entry in items]
            keys = [""] + [entry["ratingKey"] for entry in items]
            preselect = keys.index(w.genre) if w.genre in keys else 0
            rows = [{"label": lbl, "checked": keys[i] == w.genre} for i, lbl in enumerate(labels)]

            def picked(choice):
                if choice < 0 or choice >= len(keys):
                    return
                w.genre = keys[choice]
                w.genre_title = "" if choice == 0 else labels[choice]
                if w.wall_mode == "collections":
                    w.wall_mode = "all"
                w.pending_origin_focus = (w.modal or {}).get("return_focus")
                w.close_modal(refocus=False)
                w.reload_wall()

            w.open_modal(tr("按类型筛选"), rows, picked, preselect=preselect, keep_focus=keep_focus, anchor="top")

        w.submit(202, lambda: w.read("genres", w.server, section["type"], section["key"], "0", "50")["page"], pick)

    def open_sort_menu(self, keep_focus=False):
        w = self.win
        options = (("", "默认"), ("title", "标题"), ("year", "年份"), ("recent", "最近添加"), ("rating", "评分"))
        keys = [x[0] for x in options]
        pre = keys.index(w.sort) if w.sort in keys else 0
        items = [{"label": tr(x[1]), "checked": x[0] == w.sort} for x in options]

        def picked(choice):
            if 0 <= choice < len(keys):
                w.sort = keys[choice]
                if w.wall_mode == "collections":
                    w.wall_mode = "all"
                w.pending_origin_focus = (w.modal or {}).get("return_focus")
                w.close_modal(refocus=False)
                w.reload_wall()

        w.open_modal(tr("排序"), items, picked, preselect=pre, keep_focus=keep_focus, anchor="top")

    def open_filter_menu(self, keep_focus=False):
        w = self.win
        options = [
            ("", "全部", ""),
            ("unwatched", "未观看", ""),
            ("watched", "已观看", ""),
        ]
        if w.section and w.section.get("type") == "movie":
            options.append(("uhd", "4K", ""))
        options.extend([
            ("__genre__", "按类型筛选", w.genre_title),
            ("__density__", "每行海报数", tr("{n} 列").format(n=w.wall_cols)),
        ])
        if w.search or w.sort or w.filter or w.genre:
            options.append(("__clear__", "清除搜索与筛选", ""))
        keys = [x[0] for x in options]
        pre = keys.index(w.filter) if w.filter in keys else 0
        items = [{"label": tr(x[1]), "sub": x[2], "checked": x[0] == w.filter} for x in options]

        def picked(choice):
            if choice < 0 or choice >= len(keys):
                return
            kind = keys[choice]
            if kind == "__genre__":
                self.choose_genre(keep_focus=True)
            elif kind == "__density__":
                self.choose_density(keep_focus=True)
            elif kind == "__clear__":
                w.search = w.sort = w.filter = w.genre = w.genre_title = ""
                w.wall_mode = "all"
                w.pending_origin_focus = (w.modal or {}).get("return_focus")
                w.close_modal(refocus=False)
                w.reload_wall()
            else:
                w.filter = kind
                w.wall_mode = kind if kind in ("unwatched", "uhd") else "all"
                w.pending_origin_focus = (w.modal or {}).get("return_focus")
                w.close_modal(refocus=False)
                w.reload_wall()

        w.open_modal(tr("筛选"), items, picked, preselect=pre, keep_focus=keep_focus, anchor="top")

    def context_menu(self):
        w = self.win
        control = w.getFocusId()
        row = None
        if w.screen == "home" and control in (CONTINUE, RECENT, TOP_UNWATCHED):
            row = w.selected(control)
        elif w.screen == "wall" and control == WALL:
            row = w.selected(WALL)
        elif w.screen == "detail":
            row = w.selected(control) if control in (EPISODES, COLLECTION, RELATED) else w.current
        if not row or not row.get("ratingKey"):
            return
        kind = row.get("type")
        actions = []
        if w.screen == "home" and control == CONTINUE and kind == "episode":
            actions.append((tr("前往剧集"), lambda origin: w.detail(row, origin_focus=origin), "nav"))
        elif (w.screen in ("home", "wall") or (w.screen == "detail" and control in (COLLECTION, RELATED))) and kind != "collection":
            actions.append((tr("详情"), lambda origin: w.detail(row, origin_focus=origin), "nav"))
        if kind in ("movie", "episode"):
            if w.screen == "home" or (w.screen == "detail" and control == EPISODES):
                actions.append((tr("从头播放"), lambda _o: w.play(row, False), "stay"))
            if w.screen == "detail" and control == EPISODES:
                actions.append((tr("音轨"), lambda _o: w.choose_track("audio", keep_focus=True), "modal"))
                actions.append((tr("字幕"), lambda _o: w.choose_track("subtitle", keep_focus=True), "modal"))
            if w.screen == "detail" and control not in (COLLECTION, RELATED):
                use_cached = row.get("ratingKey") == w.track_key
                actions.append((tr("媒体信息"), lambda _o: w.open_text_modal(
                    tr("媒体信息"),
                    media_info_sheet(row, w.cached_versions if use_cached else None, version_id=w.version if use_cached else None),
                    subtitle=w.title(row), keep_focus=True,
                ), "modal"))
            watched = bool(row.get("viewCount"))
            actions.append((tr("标为未观看") if watched else tr("标为已观看"),
                            lambda _o: w.toggle_watched(row, "unwatched" if watched else "watched"), "stay"))
        if kind in ("movie", "show", "episode"):
            actions.append((tr("设置评分"), lambda _o: w.rate_item(row, keep_focus=True), "modal"))
        if w.screen == "wall" and w.section and not w.collection_key:
            actions.append((tr("排序"), lambda _o: w.open_sort_menu(keep_focus=True), "modal"))
            actions.append((tr("筛选"), lambda _o: w.open_filter_menu(keep_focus=True), "modal"))
            if w.wall_mode != "collections":
                actions.append((tr("随便看"), lambda origin: w.shuffle_wall(origin_focus=origin), "nav"))
        if not actions:
            return
        items = [{"label": label} for label, _, _ in actions]

        def picked(idx):
            if idx < 0 or idx >= len(actions):
                return
            origin = (w.modal or {}).get("return_focus") or control
            _, fn, mode = actions[idx]
            if mode == "nav":
                w.pending_origin_focus = origin
                w.close_modal(refocus=False)
            elif mode == "stay":
                w.close_modal(refocus=True)
            fn(origin)

        w.open_modal(w.title(row), items, picked)

    def _sync_item_watch_state(self, src_row):
        w = self.win
        if not src_row or not src_row.get("ratingKey"):
            return
        key = src_row["ratingKey"]
        if getattr(w, "screen", "") != "wall":
            w._wall_watch_dirty = True

        def apply_fields(target):
            for fld in ("viewCount", "viewOffset", "progress", "duration", "leafCount", "viewedLeafCount", "lastViewedAt"):
                if fld in src_row and src_row[fld] is not None:
                    target[fld] = src_row[fld]
                elif fld in ("viewCount", "viewOffset", "progress"):
                    target.pop(fld, None)

        for cid in (WALL, EPISODES, SEASONS, COLLECTION, RELATED):
            rows = w.rows.get(cid)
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
                ctrl = w.getControl(cid)
                size_fn = getattr(ctrl, "size", None)
                ctrl_len = size_fn() if callable(size_fn) else len(rows)
                for idx, r in hits:
                    if idx < 0 or idx >= ctrl_len:
                        raise ValueError("listitem index out of range")
                    li = ctrl.getListItem(idx)
                    if li is None:
                        raise ValueError("missing listitem")
                    w_prop, p_prop = w._card_watch_props(r)
                    li.setProperty("watched", w_prop)
                    li.setProperty("progress", p_prop)
            except (RuntimeError, AttributeError, ValueError, TypeError):
                updated_in_place = False
            if not updated_in_place:
                w.bind(cid, rows, w.positions.get(cid, 0))
        for _scr, _foc, parent in w.stack:
            if not parent:
                continue
            lists = parent[-1]
            for _cid, entry in lists.items():
                for r in entry[0]:
                    if r.get("ratingKey") == key:
                        apply_fields(r)

    def _propagate_watch_state(self, key, watched):
        self.win._sync_item_watch_state({"ratingKey": key, "viewCount": 1 if watched else 0})

    def toggle_watched(self, row, state):
        w = self.win
        key = row["ratingKey"]
        was_watched = bool(row.get("viewCount"))
        now_watched = state == "watched"

        def done(reply):
            row["viewCount"] = 1 if now_watched else 0
            row.pop("viewOffset", None)
            row.pop("progress", None)
            w.toast(tr("观看状态已保存，本地缓存稍后更新。") if reply.get("status") == "saved_cache_error" else tr("已更新观看状态"))
            w.wall_cache.clear()
            w.load_home(initial=False)
            w._propagate_watch_state(key, now_watched)
            if w.screen == "wall" and w.filter in ("unwatched", "watched", "progress"):
                w.reload_wall(focus_wall=False)
            elif w.screen == "detail" and w.current:
                if row.get("type") == "episode" and was_watched != now_watched:
                    delta = 1 if now_watched else -1
                    if w.active_season:
                        cur_v = int(w.active_season.get("viewedLeafCount") or 0)
                        total_l = int(w.active_season.get("leafCount") or len(w.rows.get(EPISODES) or []))
                        w.active_season["viewedLeafCount"] = max(0, min(total_l, cur_v + delta))
                        if w.rows.get(SEASONS):
                            w.bind(SEASONS, w.rows[SEASONS], w.positions.get(SEASONS, 0))
                        ep_src = w.sources.get(EPISODES) or {}
                        ep_rows = w.rows.get(EPISODES) or []
                        w.text("season_progress", w.season_progress_text(
                            w.active_season, ep_rows,
                            complete=bool(ep_rows) and ep_src.get("start", 0) == 0 and not ep_src.get("next")))
                    if w.series and w.series.get("leafCount"):
                        s_cur = int(w.series.get("viewedLeafCount") or 0)
                        s_tot = int(w.series["leafCount"])
                        w.series["viewedLeafCount"] = max(0, min(s_tot, s_cur + delta))
                        w._sync_item_watch_state(w.series)
                w.describe(w.current, immediate_art=True)

        w.submit("watch", lambda: w.read("watch_mark", w.server, key, state, allowed=("ok", "saved_cache_error")), done)

    def rate_item(self, row, keep_focus=False):
        w = self.win
        key = row["ratingKey"]

        def show_picker():
            choices = [tr("清除评分")] + [f"{value / 2:.1f} ★" for value in range(1, 11)]
            current = row.get("userRating")
            preselect = max(0, min(10, round(float(current)))) if current else 0
            items = [{"label": lbl, "checked": i == preselect and (i > 0 or not current)} for i, lbl in enumerate(choices)]

            def picked(choice):
                if choice < 0 or choice >= len(choices):
                    return
                w.close_modal()
                score = -1 if choice == 0 else choice

                def done(reply):
                    if score < 0:
                        row.pop("userRating", None)
                    else:
                        row["userRating"] = float(score)
                    w.toast(tr("评分已保存，本地缓存稍后更新。") if reply.get("status") == "saved_cache_error" else tr("评分已保存"))
                    if w.screen == "detail" and w.current:
                        w.describe(w.current, immediate_art=True)

                w.submit("rate", lambda: w.read("rating_set", w.server, key, str(score), allowed=("ok", "saved_cache_error")), done)

            w.open_modal(tr("设置评分"), items, picked, preselect=preselect, subtitle=w.title(row), keep_focus=keep_focus)

        if "userRating" not in row and "Media" not in row and "summary" not in row:
            seq = w.modal_seq

            def loaded(item):
                if w.modal_seq != seq and not keep_focus:
                    return
                if item and "userRating" in item:
                    row["userRating"] = item["userRating"]
                show_picker()

            w.submit("modal", lambda: w.read("item_details", w.server, key)["item"], loaded)
            return
        show_picker()

    def open_account_menu(self):
        w = self.win
        items = [
            {"label": tr("同步范围")},
            {"label": tr("同步状态")},
            {"label": tr("切换服务器")},
            {"label": tr("插件设置")},
            {"label": tr("退出登录")},
        ]

        def picked(choice):
            if choice == 0:
                w.open_sync_settings(keep_focus=True)
            elif choice == 1:
                self.show_sync_status(keep_focus=True)
            elif choice == 2:
                self.switch_server(keep_focus=True)
            elif choice == 3:
                self.open_plugin_settings(keep_focus=True)
            elif choice == 4:
                confirm_items = [
                    {"label": tr("取消")},
                    {"label": tr("退出登录"), "accent": True},
                ]

                def confirmed(idx):
                    if idx != 1:
                        w.pop_modal()
                        return
                    w.close_modal(refocus=False)

                    def logged_out(_reply):
                        w.alive = False
                        w._notify()
                        w.close()

                    w.submit("logout", lambda: w.read("logout", allowed=("login",)), logged_out)

                w.open_modal(
                    tr("退出登录"),
                    confirm_items,
                    confirmed,
                    preselect=0,
                    subtitle=tr("将清除本机授权、媒体缓存和待同步进度"),
                    keep_focus=True,
                    anchor="top",
                )

        w.open_modal(w.home.get("name") or "CineBridge", items, picked, anchor="top")

    def choose_startup_delay(self, keep_focus=False):
        w = self.win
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
                if getattr(w, "modal_stack", None):
                    w.modal_stack.pop()
                self.open_plugin_settings(keep_focus=True, preselect=1, replace=True)

        w.open_modal(tr("启动延迟"), items, picked, preselect=pre, keep_focus=keep_focus, anchor="top")

    def open_plugin_settings(self, keep_focus=False, preselect=0, replace=False):
        w = self.win
        addon = xbmcaddon.Addon()

        def delay_label():
            try:
                sec = max(0, min(30, int(addon.getSettingInt("cinema_startup_delay"))))
            except (AttributeError, TypeError, ValueError):
                sec = 0
            return tr("立即") if sec == 0 else tr("{n} 秒").format(n=sec)

        def render(pre=0, in_place=False):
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
                    "sub": tr("{n} 列").format(n=w.wall_cols),
                },
                {
                    "label": tr("减弱动态效果（防眩晕）"),
                    "sub": tr("已开启") if w.reduce_motion else tr("已关闭"),
                    "checked": w.reduce_motion,
                },
            ]

            def picked(idx):
                if idx == 0:
                    addon.setSettingBool("cinema_startup", not addon.getSettingBool("cinema_startup"))
                    render(pre=0, in_place=True)
                elif idx == 1:
                    self.choose_startup_delay(keep_focus=True)
                elif idx == 2:
                    addon.setSettingBool("prefetch_posters", not addon.getSettingBool("prefetch_posters"))
                    render(pre=2, in_place=True)
                elif idx == 3:
                    self.choose_density(keep_focus=True, from_settings=True)
                elif idx == 4:
                    w.reduce_motion = not w.reduce_motion
                    addon.setSettingBool("reduce_motion", w.reduce_motion)
                    w.text("reduce_motion", "yes" if w.reduce_motion else "")
                    render(pre=4, in_place=True)

            w.open_modal(
                tr("插件设置"),
                items,
                picked,
                preselect=pre,
                keep_focus=True if pre or keep_focus or in_place else False,
                anchor="top",
                replace=in_place,
            )

        render(preselect, in_place=replace)

    def open_sync_settings(self, keep_focus=False):
        w = self.win
        seq = w.modal_seq

        def pick(options):
            if w.modal_seq != seq:
                return
            libraries = options.get("sections") or []
            selected = options["selected"]
            current = 0 if selected is None else (1 if selected else 2)
            modes = [tr("全部媒体库（包括以后新增的库）"), tr("指定媒体库"), tr("仅在线浏览")]
            mode_items = [{"label": lbl, "checked": i == current} for i, lbl in enumerate(modes)]

            def save_sync(mode_idx, keys):
                w.close_modal()

                def saved(reply):
                    if reply.get("status") == "changed":
                        w.toast(tr("未保存，请重新打开同步设置。"))
                        return
                    w.toast(tr("同步范围已保存。"))
                    w.wall_cache.clear()
                    w.load_home(initial=False)

                w.submit("sync", lambda: w.read("sync_save", options["revision"], ("all", "selected", "none")[mode_idx], *keys, allowed=("ok", "changed")), saved)

            def open_library_multiselect():
                picked_keys = {lib["key"] for lib in libraries if selected is None or lib["key"] in selected}

                def render(pre=0, in_place=False):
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
                                w.toast(tr("请至少选择一个库，或使用仅在线浏览。"))
                                return
                            save_sync(1, [lib["key"] for lib in libraries if lib["key"] in picked_keys])
                            return
                        lib = libraries[idx - 1]
                        if lib["key"] in picked_keys:
                            picked_keys.remove(lib["key"])
                        else:
                            picked_keys.add(lib["key"])
                        render(pre=idx, in_place=True)

                    w.open_modal(tr("选择要同步的媒体库"), rows, toggled, preselect=pre, subtitle=sub, keep_focus=True, replace=in_place)

                render(0)

            def mode_picked(choice):
                if choice < 0 or choice >= len(modes):
                    return
                if choice == 1:
                    open_library_multiselect()
                else:
                    save_sync(choice, [])

            w.open_modal(tr("同步范围"), mode_items, mode_picked, preselect=current, subtitle=options.get("name", ""), keep_focus=keep_focus, anchor="top")

        w.submit("modal", lambda: w.read("sync_options"), pick)

    def show_sync_status(self, keep_focus=False):
        w = self.win
        seq = w.modal_seq

        def show(data):
            if w.modal_seq != seq:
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
            w.open_text_modal(tr("同步状态"), "\n\n".join(lines), subtitle=w.home.get("name") or "", keep_focus=keep_focus)

        w.submit("modal", lambda: w.read("sync_status"), show)

    def switch_server(self, keep_focus=False):
        w = self.win
        seq = w.modal_seq

        def pick(data):
            if w.modal_seq != seq:
                return
            servers = data.get("servers") or []
            if not servers:
                w.close_modal()
                w.toast(tr("无法连接 Plex，请检查网络。"))
                return
            rows = []
            preselect = 0
            for i, srv in enumerate(servers):
                label = srv["name"]
                if sum(1 for other in servers if other["name"] == srv["name"]) > 1:
                    label += " · " + srv["id"][-6:]
                is_cur = srv["id"] == w.server
                if is_cur:
                    preselect = i
                tags = []
                if srv.get("offline"):
                    tags.append(tr("离线"))
                rows.append({"label": label, "sub": " · ".join(tags), "checked": is_cur})

            def picked(choice):
                if choice < 0 or choice >= len(servers):
                    return
                if servers[choice]["id"] == w.server:
                    w.close_modal()
                    return
                target = servers[choice]["id"]
                w.close_modal(refocus=True)
                w.submit("modal", lambda: w.read("select", target, allowed=("sections",)), w.reset_for_server)

            w.open_modal(tr("选择 Plex 服务器"), rows, picked, preselect=preselect, keep_focus=keep_focus)

        w.submit("modal", lambda: w.read("servers", allowed=("servers", "unavailable")), pick)
