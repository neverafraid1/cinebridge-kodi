"""Detail screen, season/episode browser, track/version selector, and playback launch controller."""
import time

import xbmc

from i18n import tr
import playback
import prefs
from presentation import (
    audio_only_format,
    badges,
    dynamic_range,
    media_badges,
    people,
    quality,
    remaining_text,
    short_plot,
    stream_label,
    stream_row,
    version_label,
    version_pill_label,
    version_row,
    visual_width,
)


CONTINUE, RECENT, TOP_UNWATCHED = 110, 120, 130
WALL = 200
SEASONS, EPISODES, CAST, RELATED, COLLECTION = 310, 320, 330, 350, 360
SEARCH_RESULTS = 420
DETAIL_ACTION_BTNS = ("301", "305", "311", "306", "307", "303", "308", "309", "304")
MAX_CAST_ITEMS = 60


class DetailController:
    """Manages movie/series detail rendering, season switching, stream selection, and playback."""

    def __init__(self, win):
        self.win = win

    def _sanitize_action_btn(self):
        w = self.win
        cur = w._props.get("action_btn") or "301"
        if cur not in DETAIL_ACTION_BTNS:
            cur = "301"
        elif cur == "305" and not w._props.get("resuming"):
            cur = "301"
        elif cur == "311" and not w._props.get("multi_version"):
            cur = "301"
        elif cur == "303" and not w._props.get("series"):
            cur = "301"
        elif cur == "304" and (w._props.get("series") or not w._props.get("has_trailer")):
            cur = "301"
        w.text("action_btn", cur)

    def _set_active_season(self, season_key):
        w = self.win
        seasons = w.rows.get(SEASONS) or []
        try:
            ctrl = w.getControl(SEASONS)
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
        w = self.win
        capped = (cast or [])[:MAX_CAST_ITEMS]
        existing = w.rows.get(CAST) or []
        sig_new = [(c.get("tag"), c.get("role"), c.get("thumb")) for c in capped]
        sig_old = [(c.get("tag"), c.get("role"), c.get("thumb")) for c in existing]
        if existing and sig_new == sig_old:
            w.rows[CAST] = capped
            return
        w.selected(CAST)
        pos = w.positions.get(CAST, 0) if existing else 0
        w.bind(CAST, capped, pos)

    def season(self, row, target=None, focus_episodes=True):
        w = self.win
        with w._lock:
            w.pending_season = None
        target_ep = (target or {}).get("ratingKey", "")
        season_key = row["ratingKey"]
        series_key = (w.series or {}).get("ratingKey")
        self._set_active_season(season_key)

        def fetch():
            local = w.read("detail_local", w.server, "season", season_key, "", target_ep,
                           allowed=("detail_local", "miss"))
            if local.get("status") == "detail_local":
                return local, True
            return w.read("detail_bundle", w.server, "season", season_key, "", target_ep), False

        def commit(result):
            bundle, is_local = result
            if w.screen != "detail" or not w.series or w.series.get("ratingKey") != series_key:
                return
            w.active_season = row
            self._set_active_season(season_key)
            w.text("empty", "")
            ep_page = bundle.get("episodes") or {}
            episodes = ep_page.get("items") or []
            e_idx = min(max(0, bundle.get("episodeIndex") or 0), len(episodes) - 1) if episodes else 0
            w.sources[EPISODES] = dict(
                kind="episode", key=season_key,
                start=ep_page.get("start", 0), next=ep_page.get("next", 0), target={},
            )
            w.bind(EPISODES, episodes, e_idx)
            w.text("season_progress", w.season_progress_text(
                row, episodes, ep_page.get("total"),
                complete=ep_page.get("start", 0) == 0 and not ep_page.get("next"),
            ))
            active_row = episodes[e_idx] if episodes else w.series
            if is_local:
                w._prepare_local_tracks(active_row)
                w.describe(active_row, immediate_art=True, fetch_opts=False)
                if active_row and active_row.get("type") == "episode" and active_row.get("ratingKey"):
                    w.load_play_options(active_row["ratingKey"])
            else:
                self._prepare_tracks_from_bundle(active_row, bundle)
                w.describe(active_row, immediate_art=True, fetch_opts=False)
            if focus_episodes:
                if episodes:
                    w.focus_on(EPISODES)
                elif len(w.rows.get(SEASONS) or []) > 1:
                    w.focus_on(SEASONS)
                else:
                    w.focus_on(w._fallback_focus())

        w._cancel_jobs((EPISODES, 306, 307, 311))
        with w._lock:
            w.pending_opts = None
        w.submit("open_season", fetch, commit)

    def detail(self, row, origin_focus=None):
        w = self.win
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
            hint = w.resume_hint.get(key) or {}
            target_season = hint.get("parentRatingKey", "")
            target_ep = hint.get("ratingKey", "")

        if origin_focus is None:
            origin_focus = w.getFocusId()
        srv = w.server

        def fetch():
            local = w.read("detail_local", srv, kind, key, target_season, target_ep,
                           allowed=("detail_local", "miss"))
            if local.get("status") == "detail_local":
                return local, True
            return w.read("detail_bundle", srv, kind, key, target_season, target_ep), False

        w._schedule_loading(0.12)
        w.submit("open_screen", fetch,
                 lambda res: self._commit_detail(res[0], kind, row, origin_focus, is_local=res[1]))

    def _sync_version_pill(self, row=None):
        w = self.win
        target = row if row is not None else w.current
        if w.cached_versions or getattr(w, "versions_loaded", False):
            pool = list(w.cached_versions or [])
        else:
            pool = list((target or {}).get("Media") or [])
        is_multi = len(pool) > 1
        w.text("multi_version", "yes" if is_multi else "")
        if is_multi:
            chosen = next((v for v in pool if w.version and str(v.get("id")) == str(w.version)), None) or pool[0]
            w.text("version_active", version_pill_label(chosen, pool))
        else:
            w.text("version_active", "")
        self._sanitize_action_btn()
        return is_multi

    def _prepare_local_tracks(self, row):
        w = self.win
        w.track_key = row.get("ratingKey") if row else None
        w.tracks, w.version = {}, None
        w.default_version, w.default_tracks = None, {}
        w.cached_versions = []
        w.versions_loaded = False
        w.active_audio_stream = None
        w.trailer = None
        w.text("has_trailer", "")
        w.text("sub_empty", "")
        first_media = ((row or {}).get("Media") or [None])[0]
        placeholder_audio = audio_only_format(first_media) if first_media else ""
        w.text("audio_active", placeholder_audio or tr("音轨"))
        w.text("sub_active", tr("字幕"))
        self._sync_version_pill(row)

    def _prepare_tracks_from_bundle(self, row, bundle):
        w = self.win
        w.track_key = row.get("ratingKey")
        w.tracks, w.version = {}, None
        w.default_version, w.default_tracks = None, {}
        w.cached_versions = bundle.get("versions") or []
        w.versions_loaded = True
        w.active_audio_stream = None
        extras = bundle.get("extras") or []
        w.trailer = next((e for e in extras if e.get("subtype") == "trailer"), extras[0] if extras else None)
        w.text("has_trailer", "yes" if w.trailer else "")
        w.update_active_tracks(refresh_media=False)

    def _enrich_detail(self, kind, item_key, play_key, want_related):
        w = self.win
        srv = w.server

        def apply(reply):
            if w.screen != "detail":
                return
            anchor = (w.series or w.current or {}).get("ratingKey")
            if anchor != item_key:
                return
            if reply.get("item"):
                upd = reply["item"]
                target_dict = None
                if w.series and w.series.get("ratingKey") == item_key:
                    target_dict = w.series
                elif w.current and w.current.get("ratingKey") == item_key:
                    target_dict = w.current
                if target_dict is not None:
                    for fld in (
                        "Role", "GuestStar", "Director", "Writer", "Producer", "fullCredits",
                        "Rating", "ratingImage", "audienceRatingImage", "Media", "Genre",
                        "Collection", "studio", "tagline", "contentRating",
                    ):
                        if fld in upd:
                            target_dict[fld] = upd[fld]
                if w.current:
                    cast = people(w.current, w.series or {})
                    if cast:
                        w._bind_cast(cast)
                        self.update_facts(w.current, w.series or {}, w._props.get("logo", ""))
            logo = reply.get("clearLogo") or ""
            if logo and not logo.startswith("http"):
                if w.series:
                    w.series["clearLogo"] = logo
                elif w.current:
                    w.current["clearLogo"] = logo
            col = (reply.get("collection") or {}).get("items") or []
            if col and not w.rows.get(COLLECTION):
                w.collection_tag = reply.get("collectionTag") or w.collection_tag
                w.text("col_title", w.collection_tag)
                w.bind(COLLECTION, col)
            rel = (reply.get("related") or {}).get("items") or []
            if rel and not w.rows.get(RELATED):
                w.bind(RELATED, rel)
            if play_key and w.track_key == play_key:
                extras = reply.get("extras") or []
                w.trailer = next((e for e in extras if e.get("subtype") == "trailer"), extras[0] if extras else None)
                w.text("has_trailer", "yes" if w.trailer else "")
                self._sanitize_action_btn()
                w.cached_versions = reply.get("versions") or []
                w.versions_loaded = True
                w.update_active_tracks(refresh_media=True)
                if w.current and len(w.cached_versions) > 1:
                    self.update_facts(w.current, w.series or {}, w._props.get("logo", ""))

        w.submit("detail_enrich", lambda: w.read("detail_enrich", srv, kind, item_key, play_key or "", "1" if want_related else "0"), apply)

    def _commit_detail(self, bundle, kind, fallback_row, origin_focus, is_local=False):
        w = self.win
        was_detail = w.screen == "detail"
        if was_detail and xbmc.getCondVisibility("Control.IsVisible(301)"):
            w.setFocusId(301)
        w.navigate("detail", show=False, origin_focus=origin_focus)
        w.text("empty", "")
        w.text("logo", "")
        w.text("action_btn", "301")
        with w._lock:
            w.pending_art = w.pending_cast = w.pending_opts = w.pending_season = None
        w.detail_art = ""

        item = dict(bundle.get("item") or fallback_row or {})
        logo_override = bundle.get("clearLogo") or ""
        if logo_override and not logo_override.startswith("http"):
            item["clearLogo"] = logo_override
        elif (item.get("clearLogo") or "").startswith("http"):
            item["clearLogo"] = ""

        is_series = kind in ("show", "season")
        w.series = item if is_series else None
        w.active_season = None
        w.collection_tag = bundle.get("collectionTag") or ""
        w.text("series", "yes" if is_series else "")
        w.text("col_title", w.collection_tag)
        w.bind(COLLECTION, (bundle.get("collection") or {}).get("items") or [])
        w.bind(RELATED, (bundle.get("related") or {}).get("items") or [])

        if is_series:
            seasons_page = bundle.get("seasons")
            seasons = (seasons_page or {}).get("items") or []
            s_idx = min(max(0, bundle.get("seasonIndex") or 0), len(seasons) - 1) if seasons else 0
            if kind == "show":
                for i, s_row in enumerate(seasons):
                    s_row["active"] = (i == s_idx)
                if seasons_page is not None:
                    w.sources[SEASONS] = dict(
                        kind="season", key=item["ratingKey"],
                        start=seasons_page.get("start", 0), next=seasons_page.get("next", 0), target={},
                    )
                w.bind(SEASONS, seasons, s_idx)
                w.active_season = seasons[s_idx] if seasons else None
            else:
                one_season = dict(fallback_row, active=True)
                w.bind(SEASONS, [one_season], 0)
                w.active_season = one_season

            ep_page = bundle.get("episodes")
            episodes = (ep_page or {}).get("items") or []
            e_idx = min(max(0, bundle.get("episodeIndex") or 0), len(episodes) - 1) if episodes else 0
            if w.active_season and ep_page is not None:
                w.sources[EPISODES] = dict(
                    kind="episode", key=w.active_season["ratingKey"],
                    start=ep_page.get("start", 0), next=ep_page.get("next", 0), target={},
                )
                w.bind(EPISODES, episodes, e_idx)
                w.text("season_progress", w.season_progress_text(
                    w.active_season, episodes, ep_page.get("total"),
                    complete=ep_page.get("start", 0) == 0 and not ep_page.get("next"),
                ))
            else:
                w.bind(EPISODES, [])
                w.text("season_progress", w.season_progress_text(w.active_season))

            active_row = episodes[e_idx] if episodes else item
            target_focus = (
                EPISODES if episodes else
                SEASONS if len(seasons) > 1 else
                301 if (active_row and active_row.get("type") in ("movie", "episode")) else
                CAST if people(active_row, w.series or {}) else
                RELATED if w.rows.get(RELATED) else 302
            )
        else:
            w.bind(SEASONS, [])
            w.bind(EPISODES, [])
            w.text("season_progress", "")
            active_row = item
            target_focus = 301

        if is_local:
            w._prepare_local_tracks(active_row)
        else:
            self._prepare_tracks_from_bundle(active_row, bundle)
        w.describe(active_row, immediate_art=True, fetch_opts=False)
        w._clear_loading()
        w.text("screen", "detail")
        w.focus_on(target_focus)
        if is_local:
            play_key = bundle.get("playKey") or (active_row.get("ratingKey") if active_row and active_row.get("type") in ("movie", "episode") else "")
            self._enrich_detail(kind, item["ratingKey"], play_key, want_related=not bool(w.rows.get(RELATED)))

    def _refresh_series_in_place(self):
        w = self.win
        if not w.series or not w.series.get("ratingKey"):
            return
        srv = w.server
        show_key = w.series["ratingKey"]
        season_key = (w.active_season or {}).get("ratingKey", "")
        ep_key = (w.current or {}).get("ratingKey", "")

        def fetch():
            local = w.read("detail_local", srv, "show", show_key, season_key, ep_key,
                           allowed=("detail_local", "miss"))
            if local.get("status") == "detail_local":
                return local, True
            return w.read("detail_bundle", srv, "show", show_key, season_key, ep_key), False

        def commit(res):
            bundle, is_local = res
            if w.screen != "detail" or not w.series or w.series.get("ratingKey") != show_key:
                return
            if bundle.get("item"):
                for fld in ("viewCount", "viewOffset", "viewedLeafCount", "leafCount", "userRating"):
                    w.series.pop(fld, None)
                w.series.update(bundle["item"])
                w._sync_item_watch_state(w.series)
            seasons_page = bundle.get("seasons") or {}
            seasons = seasons_page.get("items") or []
            if seasons:
                s_idx = min(max(0, bundle.get("seasonIndex") or 0), len(seasons) - 1)
                for i, s_row in enumerate(seasons):
                    s_row["active"] = (i == s_idx)
                w.active_season = seasons[s_idx]
                w.sources[SEASONS] = dict(
                    kind="season", key=show_key,
                    start=seasons_page.get("start", 0), next=seasons_page.get("next", 0), target={},
                )
                w.bind(SEASONS, seasons, s_idx)
            ep_page = bundle.get("episodes") or {}
            episodes = ep_page.get("items") or []
            e_idx = min(max(0, bundle.get("episodeIndex") or 0), len(episodes) - 1) if episodes else 0
            if w.active_season:
                w.sources[EPISODES] = dict(
                    kind="episode", key=w.active_season["ratingKey"],
                    start=ep_page.get("start", 0), next=ep_page.get("next", 0), target={},
                )
            w.bind(EPISODES, episodes, e_idx)
            w.text("season_progress", w.season_progress_text(
                w.active_season, episodes, ep_page.get("total"),
                complete=ep_page.get("start", 0) == 0 and not ep_page.get("next"),
            ))
            active_row = episodes[e_idx] if episodes else w.series
            if is_local:
                w._prepare_local_tracks(active_row)
            else:
                self._prepare_tracks_from_bundle(active_row, bundle)
            w.describe(active_row, immediate_art=not w.detail_art, fetch_opts=is_local)

        w.submit("open_season", fetch, commit)

    def refresh_title(self, key):
        w = self.win

        def update(item):
            w._sync_item_watch_state(item)
            if w.screen != "detail" or not w.current:
                return
            if w.series and w.series.get("ratingKey") == key:
                w.series.update(item)
                w.describe(w.current, immediate_art=not w.detail_art)
                return
            if w.current.get("ratingKey") != key:
                return
            for field in ("viewOffset", "viewCount", "userRating"):
                w.current.pop(field, None)
            w.current.update(item)
            w.describe(w.current, immediate_art=not w.detail_art)

        w.submit("details", lambda: w.read("item_details", w.server, key)["item"], update)

    def describe(self, row, immediate_art=False, fetch_opts=True):
        w = self.win
        w.current = row
        show = w.series or {}
        hero_name = (show.get("title") if w.series else row.get("title")) or row.get("title", "")
        w.text("title", hero_name)
        w.text("longtitle", "yes" if visual_width(hero_name) > 22 else "")
        eyebrow = (show.get("originalTitle") if w.series else row.get("originalTitle")) or ""
        w.text("eyebrow", eyebrow if eyebrow != hero_name else "")
        raw_logo = row.get("clearLogo") or show.get("clearLogo") or ""
        logo = raw_logo if (raw_logo and not raw_logo.startswith("http")) else ""
        w.text("logo", logo)
        self.update_facts(row, show, logo)
        watched = bool(row.get("viewCount"))
        w.text("is_watched", "yes" if watched else "")
        w.text("watch_label", tr("标为未观看") if watched else tr("标为已观看"))
        w.text("is_rated", "yes" if row.get("userRating") else "")
        w.text("rate_label", tr("设置评分"))

        if fetch_opts and row.get("ratingKey") != w.track_key:
            w.track_key = row.get("ratingKey")
            w.tracks, w.version = {}, None
            w.default_version, w.default_tracks = None, {}
            w.cached_versions, w.active_audio_stream = [], None
            w.versions_loaded = False
            w.trailer = None
            w.text("has_trailer", "")
            w.text("sub_empty", "")
            first_media = (row.get("Media") or [None])[0]
            placeholder_audio = audio_only_format(first_media) if first_media else ""
            w.text("audio_active", placeholder_audio or tr("音轨"))
            w.text("sub_active", tr("字幕"))
            if row["type"] in ("movie", "episode") and w.track_key:
                if immediate_art:
                    with w._lock:
                        w.pending_opts = None
                    w.load_play_options(w.track_key)
                else:
                    with w._lock:
                        w.pending_opts = (time.monotonic() + 0.12, w.track_key)
                    w._notify()

        is_multi = self._sync_version_pill(row)
        self.media_info(row, show)
        summary = " ".join((row.get("summary") or show.get("summary") or "").split())
        plot, clipped = short_plot(summary, max_units=54, max_lines=3)
        w.text("plot", plot)
        w.text("clipped", "yes" if clipped else "")
        resuming = bool(row.get("viewOffset"))
        w.text("play", tr("继续观看") if resuming else tr("播放"))
        w.text("resuming", "yes" if resuming else "")
        if resuming and row.get("duration"):
            pct = max(3, min(97, int(100 * row["viewOffset"] / row["duration"])))
            w.text("play_progress", str(pct))
        else:
            w.text("play_progress", "")
        w.text("restart", tr("从头播放"))
        w.text("playable", "yes" if row["type"] in ("episode", "movie") else "")
        w.text("poster", show.get("thumb") or row.get("thumb"))
        self._sanitize_action_btn()
        if w.screen == "detail" and not w.modal:
            cur_f = w.getFocusId()
            if not resuming and (w.focus == 305 or cur_f == 305):
                w.focus_on(301)
            elif not is_multi and (w.focus == 311 or cur_f == 311):
                w.focus_on(301)
            elif not clipped and (w.focus == 302 or cur_f == 302):
                w.focus_on(w._fallback_focus())

        art = row.get("art") or row.get("grandparentArt") or row.get("parentArt") or show.get("art") or ""
        if immediate_art or not w.detail_art:
            with w._lock:
                w.pending_art = None
            w._set_detail_backdrop(art)
        elif art != w.detail_art:
            with w._lock:
                w.pending_art = (time.monotonic() + 0.12, art)
            w._notify()
        else:
            with w._lock:
                w.pending_art = None

        cast = people(row, show)[:MAX_CAST_ITEMS]
        if cast != w.rows.get(CAST):
            if immediate_art or not w.rows.get(CAST):
                with w._lock:
                    w.pending_cast = None
                w._bind_cast(cast)
            else:
                with w._lock:
                    w.pending_cast = (time.monotonic() + 0.12, cast)
                w._notify()
        else:
            with w._lock:
                w.pending_cast = None

    def update_facts(self, row, show, logo):
        w = self.win
        rem = remaining_text(row)
        base = w.facts(row, versions_count=len(w.cached_versions))
        parts = []
        if logo:
            name = (show.get("title") if w.series else row.get("title")) or ""
            if name:
                parts.append(f"[B][COLOR FFF5F7FA]{name}[/COLOR][/B]")
        if w.series and row.get("type") == "episode":
            ep_title = w.title(row)
            if not logo:
                ep_title = f"[B][COLOR FFF5F7FA]{ep_title}[/COLOR][/B]"
            parts.append(ep_title)
        if base:
            parts.append(base)
        if rem:
            parts.append(rem)
        w.text("facts", "   ·   ".join(parts))

    def load_play_options(self, key):
        w = self.win

        def apply(reply):
            if w.screen != "detail" or w.track_key != key:
                return
            logo = reply.get("clearLogo") or ""
            if logo and not logo.startswith("http"):
                if w.series:
                    w.series["clearLogo"] = logo
                elif w.current:
                    w.current["clearLogo"] = logo
            extras = reply.get("extras") or []
            w.trailer = next((e for e in extras if e.get("subtype") == "trailer"), extras[0] if extras else None)
            w.text("has_trailer", "yes" if w.trailer else "")
            self._sanitize_action_btn()
            w.cached_versions = reply.get("versions") or []
            w.versions_loaded = True
            w.update_active_tracks()
            if w.current and len(w.cached_versions) > 1:
                self.update_facts(w.current, w.series or {}, w._props.get("logo", ""))

        w.submit(307, lambda: w.read("play_options", w.server, key), apply)

    def update_active_tracks(self, refresh_media=True):
        w = self.win
        versions = w.cached_versions
        is_multi = self._sync_version_pill()
        if w.screen == "detail" and not w.modal and not is_multi:
            cur_f = w.getFocusId()
            if w.focus == 311 or cur_f == 311:
                w.focus_on(301)
        if not versions:
            w.text("audio_active", tr("音轨"))
            w.text("sub_active", tr("字幕"))
            w.text("sub_empty", "")
            return
        version = next((v for v in versions if w.version and str(v["id"]) == str(w.version)), None) or versions[0]
        streams = version.get("streams") or []
        audios = [s for s in streams if s.get("streamType") == 2]
        subs = [s for s in streams if s.get("streamType") == 3]

        series_key = (w.series or {}).get("ratingKey")
        if series_key:
            if "audio" not in w.tracks and audios:
                sticky_a = prefs.match_series_track(series_key, "audio", audios, server=w.server)
                if sticky_a:
                    w.tracks["audio"] = sticky_a
            if "subtitle" not in w.tracks and subs:
                sticky_s = prefs.match_series_track(series_key, "subtitle", subs, server=w.server)
                if sticky_s:
                    w.tracks["subtitle"] = sticky_s

        audio_sel = w.tracks.get("audio")
        audio_s = next((s for s in audios if str(s["id"]) == audio_sel), None) if audio_sel else None
        if not audio_s:
            audio_s = next((s for s in audios if s.get("selected")), None) or (audios[0] if audios else None)

        sub_sel = w.tracks.get("subtitle")
        if sub_sel == "off":
            sub_s = None
            sub_text = tr("关闭")
        elif sub_sel:
            sub_s = next((s for s in subs if str(s["id"]) == sub_sel), None)
            sub_text = stream_label(sub_s, "subtitle") if sub_s else tr("关闭")
        else:
            sub_s = next((s for s in subs if s.get("selected")), None)
            sub_text = stream_label(sub_s, "subtitle") if sub_s else (tr("关闭") if subs else tr("无字幕"))

        w.text("audio_active", stream_label(audio_s, "audio") if audio_s else tr("无音轨"))
        w.text("sub_active", sub_text)
        w.text("sub_empty", "yes" if not subs else "")

        defaults = {}
        if audio_s:
            defaults["audio"] = str(audio_s["id"])
        if subs:
            defaults["subtitle"] = str(sub_s["id"]) if sub_s else "off"
        w.default_tracks = defaults
        w.default_version = str(version["id"]) if (version and version.get("id") and not w.version) else None

        w.active_audio_stream = audio_s
        if refresh_media and w.current:
            self.media_info(w.current, w.series or {})

    def media_info(self, row, show):
        w = self.win
        score_rows = badges(row, show)[:8]
        w.text("has340", "yes" if score_rows else "")
        for i in range(8):
            prefix = f"r{i}."
            if i < len(score_rows):
                item = score_rows[i]
                w.text(prefix + "icon", item["icon"])
                w.text(prefix + "wide", "yes" if item["icon"] in ("pb-imdb.png", "pb-tmdb.png") else "")
                w.text(prefix + "val", item["title"])
                w.text(prefix + "series", "yes" if item["series"] else "")
                if i < 7:
                    w.text(prefix + "more", "yes" if i + 1 < len(score_rows) else "")
            else:
                for k in ("icon", "wide", "val", "series"):
                    w.text(prefix + k, "")
                if i < 7:
                    w.text(prefix + "more", "")
        versions = row.get("Media") or []
        chosen = next((v for v in versions if w.version and str(v.get("id")) == str(w.version)), None)
        base_media = chosen or (versions[0] if versions else {})
        media = dict(base_media)
        if w.cached_versions:
            cached = next((v for v in w.cached_versions if w.version and str(v.get("id")) == str(w.version)), None) or w.cached_versions[0]
            if cached:
                merged = dict(base_media)
                merged.update({k: v for k, v in cached.items() if v not in (None, "", 0)})
                if not merged.get("dynamicRange"):
                    dr = dynamic_range(cached) or dynamic_range(base_media)
                    if dr:
                        merged["dynamicRange"] = dr
                media = merged
        res, hdr = quality(media)
        vcodec, acodec, channels = media_badges(media, w.active_audio_stream)
        w.text("resolution", res)
        w.text("dynamic", hdr)
        w.text("vcodec", vcodec)
        w.text("acodec", acodec)
        w.text("channels", channels)
        w.text("has_specs", "yes" if any((res, hdr, vcodec, acodec, channels)) else "")

    def choose_version(self, keep_focus=False):
        w = self.win
        key = w.track_key
        if not key:
            return

        def show_picker(versions):
            if w.screen != "detail" or w.track_key != key:
                return
            w.cached_versions = versions
            w.versions_loaded = True
            if not versions:
                self._sync_version_pill()
                w.toast(tr("此项目没有可直接播放的单文件版本。"))
                return
            if len(versions) <= 1:
                w.update_active_tracks()
                return
            active_ver = next((v for v in versions if w.version and str(v["id"]) == str(w.version)), None) or versions[0]
            active_id = str(active_ver["id"])
            items = []
            pre = 0
            for i, v in enumerate(versions):
                is_cur = str(v["id"]) == active_id
                if is_cur:
                    pre = i
                main, meta = version_row(v)
                items.append({"label": main, "sub": meta, "checked": is_cur})

            def picked(idx):
                if 0 <= idx < len(versions):
                    v_new = versions[idx]
                    new_id = str(v_new["id"])
                    if new_id != active_id:
                        w.version = new_id
                        w.tracks = {}
                    else:
                        w.version = new_id
                    w.update_active_tracks()
                w.close_modal()

            drop_anchor = "ver_series" if w.series else "ver_movie"
            w.open_modal(tr("选择版本"), items, picked, preselect=pre, keep_focus=keep_focus, anchor=drop_anchor)

        if w.cached_versions:
            show_picker(w.cached_versions)
        else:
            w.submit(311, lambda: w.read("play_options", w.server, key)["versions"], show_picker)

    def choose_track(self, kind, keep_focus=False):
        w = self.win
        key = w.track_key

        def choose(versions):
            if w.screen != "detail" or w.track_key != key:
                return
            w.cached_versions = versions
            w.versions_loaded = True
            if not versions:
                self._sync_version_pill()
                w.toast(tr("此项目没有可直接播放的单文件版本。"))
                return
            version = next((v for v in versions if w.version and str(v["id"]) == str(w.version)), None) or versions[0]
            streams = [v for v in version.get("streams", []) if v["streamType"] == (2 if kind == "audio" else 3)]
            if not streams:
                w.toast(tr("无可用音轨" if kind == "audio" else "无可用字幕"))
                return
            previous = w.tracks.get(kind, "")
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
            pre = ids.index(active_id) if active_id in ids else 0
            sub = version_label(version) if len(versions) > 1 else ""

            def picked(idx):
                if idx < 0 or idx >= len(ids):
                    return
                w.version = str(version["id"])
                chosen_id = ids[idx]
                w.tracks[kind] = chosen_id
                series_key = (w.series or {}).get("ratingKey")
                if series_key:
                    if chosen_id == "off":
                        prefs.remember_series_track(series_key, kind, off=True, server=w.server)
                    else:
                        prefs.remember_series_track(series_key, kind, stream=stream_by_id.get(chosen_id), server=w.server)
                w.update_active_tracks()
                w.close_modal()

            drop_anchor = ("audio_series" if w.series else "audio_movie") if kind == "audio" else ("sub_series" if w.series else "sub_movie")
            w.open_modal(tr("音轨" if kind == "audio" else "字幕"), items, picked, preselect=pre, subtitle=sub, keep_focus=keep_focus, anchor=drop_anchor)

        if w.cached_versions:
            choose(w.cached_versions)
        else:
            w.submit(306, lambda: w.read("play_options", w.server, key)["versions"], choose)

    def _quick_play_focused(self):
        w = self.win
        control = w.getFocusId()
        row = None
        if w.screen == "home" and control in (CONTINUE, RECENT, TOP_UNWATCHED):
            row = w.selected(control)
        elif w.screen == "wall" and control == WALL:
            row = w.selected(WALL)
        elif w.screen == "search" and control == SEARCH_RESULTS:
            row = w.selected(SEARCH_RESULTS)
            if row:
                w.search_view.remember_current_query()
        elif w.screen == "detail":
            if control in (EPISODES, COLLECTION, RELATED):
                row = w.selected(control)
            else:
                row = w.current
        if not row or not row.get("ratingKey"):
            return
        kind = row.get("type")
        if kind in ("movie", "episode"):
            w.play(row, resume=True)
        elif kind == "show":
            key = row["ratingKey"]
            hint = w.resume_hint.get(key)
            if hint and hint.get("ratingKey") and hint.get("type") == "episode":
                w.play(hint, resume=True)
                return

            def resolved(reply):
                if not w.alive or xbmc.Player().isPlaying():
                    return
                if reply.get("status") == "empty" or not reply.get("item"):
                    w.toast(tr("该剧暂无可播放分集"))
                    return
                w.play(reply["item"], resume=True)

            w.submit("next_up", lambda: w.read("next_up", w.server, key, allowed=("next_up", "empty")), resolved)

    def play(self, row, resume=True, version=None, tracks=None):
        w = self.win
        series_key = row.get("grandparentRatingKey") or ((w.series or {}).get("ratingKey") if row.get("type") == "episode" else "")
        if version is None and w.screen == "detail" and row["ratingKey"] == w.track_key:
            ver = w.version or w.default_version
            if ver:
                merged = dict(w.default_tracks)
                merged.update(w.tracks)
                version = ver
                tracks = merged
        server = w.server

        def work():
            return playback.prepare_playback(
                server,
                row["ratingKey"],
                row=row,
                resume=resume,
                version=version,
                tracks=tracks,
                series_key=series_key,
                interactive=False,
            )

        def done(prepared):
            if not prepared:
                return
            if isinstance(prepared, tuple) and prepared[0] == "choose_version":
                _, info, _ = prepared
                versions = info.get("versions") or []
                items = []
                for v in versions:
                    main, meta = version_row(v)
                    items.append({"label": main, "sub": meta})

                def on_pick(idx):
                    if 0 <= idx < len(versions):
                        chosen_id = str(versions[idx]["id"])
                        w.close_modal()
                        self.play(row, resume=resume, version=chosen_id)

                w.open_modal(tr("选择版本"), items, on_pick, preselect=0, subtitle=w.title(row))
                return
            if isinstance(prepared, tuple) and prepared[0] == "choose_resume":
                _, _, _, chosen_id = prepared
                pos_items = [{"label": tr("从上次位置继续播放")}, {"label": tr("从头播放")}]

                def on_pos(idx):
                    if idx in (0, 1):
                        w.close_modal()
                        self.play(row, resume=(idx == 0), version=chosen_id)

                w.open_modal(tr("选择播放位置"), pos_items, on_pos, preselect=0, subtitle=w.title(row))
                return
            result, should_resume, explicit_tracks, resolved_series = prepared
            w._arm_playback_refresh()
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
                w.refresh_after_play = False
                w.toast(str(err))

        w.submit("play", work, done)

    def play_trailer(self):
        w = self.win
        if not w.trailer or not w.trailer.get("ratingKey"):
            w.toast(tr("该片暂无预告片"))
            return
        trailer = dict(w.trailer)
        server = w.server

        def work():
            return playback.prepare_playback(
                server,
                trailer["ratingKey"],
                row=trailer,
                resume=False,
                is_trailer=True,
                interactive=False,
            )

        def done(prepared):
            if not prepared:
                return
            result, _, _, _ = prepared
            try:
                playback.play_prepared(result, server, row=trailer, resume=False, is_trailer=True)
            except playback.RequestError as err:
                w.toast(str(err))

        w.submit("play", work, done)

    def start_season_queue(self):
        w = self.win
        if not w.current or EPISODES not in w.sources:
            return
        server = w.server
        season_key = w.sources[EPISODES]["key"]
        first_key = w.current["ratingKey"]
        series_key = (w.series or {}).get("ratingKey") or w.current.get("grandparentRatingKey") or ""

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
            w._arm_playback_refresh()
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
                w.refresh_after_play = False
                playback.clear_play_queue()
                w.toast(str(err))

        w.submit("play", work, done)
