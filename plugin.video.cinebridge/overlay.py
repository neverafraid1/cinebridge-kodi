"""Transparent playback overlay for Skip Intro / Credits and Apple TV+ Up Next."""
import time

import xbmc
import xbmcaddon
import xbmcgui
import xbmcvfs

from i18n import tr
import playback

BTN_SKIP = 501
BTN_NEXT = 502
PROGRESS_BAR = 503

# Playback keys forwarded cleanly instead of swallowed while overlay is visible.
_PASSTHROUGH_ACTIONS = {
    1: "StepBack",
    2: "StepForward",
    3: "BigStepForward",
    4: "BigStepBack",
    11: "OSD",
    12: "Pause",
    13: "Stop",
    20: "StepForward",
    21: "StepBack",
    22: "BigStepForward",
    23: "BigStepBack",
    24: "OSD",
    79: "PlayPause",
    229: "Pause",
}


class PlaybackOverlay(xbmcgui.WindowXMLDialog):
    """Non-intrusive bottom-right pill/card overlaid on native Kodi playback."""

    def __init__(self, *args, mode="skip", label="", end_sec=0.0, next_ep=None, server="", countdown=12):
        super().__init__(*args)
        self.mode = mode
        self.label = label
        self.end_sec = end_sec
        self.next_ep = next_ep or {}
        self.server = server
        self.countdown = max(1, int(countdown))
        self.action_taken = None
        self.ready = False
        self.target_btn = BTN_SKIP if mode == "skip" else BTN_NEXT

    def onInit(self):
        self.setProperty("pb.ov_mode", self.mode)
        if self.mode == "skip":
            self.setProperty("pb.ov_label", self.label or tr("跳过片头"))
        else:
            ep = self.next_ep
            code = "S%02dE%02d" % (ep.get("parentIndex", 0), ep.get("index", 0))
            self.setProperty("pb.ov_eyebrow", f"{tr('即将播放')}  ·  {code}")
            self.setProperty("pb.ov_title", ep.get("title") or "")
            self.setProperty("pb.ov_thumb", ep.get("thumb") or ep.get("art") or "")
            self.setProperty("pb.ov_cta", tr("立即播放"))
            self.update_countdown(float(self.countdown))
        self.ready = True
        self.ensure_focus()

    def ensure_focus(self):
        if not self.ready:
            return
        if xbmc.getCondVisibility("Control.IsVisible(%d)" % self.target_btn) and not xbmc.getCondVisibility(
            "Control.HasFocus(%d)" % self.target_btn
        ):
            try:
                self.setFocusId(self.target_btn)
            except RuntimeError:
                pass

    def update_countdown(self, remaining):
        secs = max(0, int(round(remaining)))
        self.setProperty("pb.ov_count", f"{secs}s")
        pct = max(0.0, min(100.0, 100.0 * remaining / max(1, self.countdown)))
        try:
            self.getControl(PROGRESS_BAR).setPercent(pct)
        except (RuntimeError, AttributeError):
            pass

    def onClick(self, control_id):
        if control_id == BTN_SKIP:
            self.action_taken = "skip"
            self.close()
        elif control_id == BTN_NEXT:
            self.action_taken = "play_next"
            self.close()

    def onAction(self, action):
        key = action.getId()
        if key in (9, 10, 92, 110):
            self.action_taken = "dismiss"
            self.close()
            return
        forwarded = _PASSTHROUGH_ACTIONS.get(key)
        if forwarded:
            self.action_taken = "dismiss"
            self.close()
            xbmc.executebuiltin(f"Action({forwarded})")


def _matches_active_session(player, session_id):
    if not session_id:
        return True
    cur_sid = getattr(player, "session", None)
    if cur_sid is not None and cur_sid != session_id:
        return False
    get_file = getattr(player, "getPlayingFile", None)
    if callable(get_file):
        try:
            playing = get_file() or ""
            if playing and session_id not in playing:
                return False
        except RuntimeError:
            return False
    return True


def show_skip_prompt(player, marker, label, session_id=""):
    """Display the Skip Intro/Credits pill while playback stays within marker bounds."""
    addon_path = xbmcvfs.translatePath(xbmcaddon.Addon().getAddonInfo("path"))
    end_sec = marker["endMs"] / 1000.0
    dlg = PlaybackOverlay("CineBridgeOverlay.xml", addon_path, "Default", "1080i",
                          mode="skip", label=label, end_sec=end_sec)
    dlg.show()
    monitor = xbmc.Monitor()
    try:
        while dlg.action_taken is None and not monitor.waitForAbort(0.05):
            if not player.isPlaying() or not _matches_active_session(player, session_id):
                break
            if xbmc.getCondVisibility("Window.IsActive(videoosd)"):
                dlg.action_taken = "dismiss"
                break
            dlg.ensure_focus()
            try:
                cur = player.getTime()
            except RuntimeError:
                break
            if cur >= end_sec - 0.5 or cur < (marker["startMs"] / 1000.0) - 2.0:
                break
    finally:
        dlg.close()
    if dlg.action_taken == "skip" and player.isPlaying() and _matches_active_session(player, session_id):
        player.seekTime(end_sec)
        return "skipped"
    return dlg.action_taken or "expired"


def show_up_next(player, server, next_ep, countdown=12, session_id=""):
    """Display the Apple TV+ Up Next floating card with pause-aware countdown auto-advance."""
    addon_path = xbmcvfs.translatePath(xbmcaddon.Addon().getAddonInfo("path"))
    dlg = PlaybackOverlay("CineBridgeOverlay.xml", addon_path, "Default", "1080i",
                          mode="next", next_ep=next_ep, server=server, countdown=countdown)
    dlg.show()
    monitor = xbmc.Monitor()
    auto_fire = False
    remaining = float(max(1, int(countdown)))
    last_tick = time.monotonic()
    try:
        while dlg.action_taken is None and not monitor.waitForAbort(0.05):
            now = time.monotonic()
            dt = max(0.0, now - last_tick)
            last_tick = now
            if not player.isPlaying():
                # If playback reached natural EOF while Up Next was active & undismissed, still advance.
                if session_id and hasattr(player, "was_ended") and player.was_ended(session_id):
                    auto_fire = True
                break
            if xbmc.getCondVisibility("Window.IsActive(videoosd)"):
                dlg.action_taken = "dismiss"
                break
            dlg.ensure_focus()
            if not xbmc.getCondVisibility("Player.Paused"):
                remaining -= dt
                dlg.update_countdown(remaining)
                if remaining <= 0:
                    auto_fire = True
                    break
    finally:
        dlg.close()
    if dlg.action_taken == "play_next" or auto_fire:
        try:
            played = playback.advance_next_episode(
                player,
                server,
                next_ep,
                series_key=next_ep.get("grandparentRatingKey") or "",
            )
            return "played" if played else "dismissed"
        except (playback.RequestError, OSError, ValueError, RuntimeError) as err:
            log_warn = getattr(playback, "_log_warn", None)
            if callable(log_warn):
                log_warn(f"Up Next play failed: {err!r}")
            elif getattr(xbmc, "log", None):
                xbmc.log(f"CineBridge Up Next play failed: {err!r}", getattr(xbmc, "LOGWARNING", 3))
            xbmcgui.Dialog().notification("CineBridge", tr("准备播放失败。"))
            return "advance_failed"
    return "dismissed"
