"""Transparent playback overlay for Skip Intro / Credits and Apple TV+ Up Next."""
import time
from urllib.parse import urlencode

import xbmc
import xbmcaddon
import xbmcgui
import xbmcvfs

from i18n import tr

ROOT = "plugin://plugin.video.cinebridge/"
BTN_SKIP = 501
BTN_NEXT = 502


class PlaybackOverlay(xbmcgui.WindowXMLDialog):
    """Non-intrusive bottom-right pill/card overlaid on native Kodi playback."""

    def __init__(self, *args, mode="skip", label="", end_sec=0.0, next_ep=None, server="", countdown=12):
        super().__init__(*args)
        self.mode = mode
        self.label = label
        self.end_sec = end_sec
        self.next_ep = next_ep or {}
        self.server = server
        self.countdown = countdown
        self.action_taken = None
        self.deadline = time.monotonic() + countdown

    def onInit(self):
        self.setProperty("pb.ov_mode", self.mode)
        if self.mode == "skip":
            self.setProperty("pb.ov_label", self.label or tr("跳过片头"))
            self.setFocusId(BTN_SKIP)
        else:
            ep = self.next_ep
            code = "S%02dE%02d" % (ep.get("parentIndex", 0), ep.get("index", 0))
            self.setProperty("pb.ov_eyebrow", f"{tr('即将播放')}  ·  {code}")
            self.setProperty("pb.ov_title", ep.get("title") or "")
            self.setProperty("pb.ov_thumb", ep.get("thumb") or ep.get("art") or "")
            self.setProperty("pb.ov_cta", tr("立即播放"))
            self.update_countdown(self.countdown)
            self.setFocusId(BTN_NEXT)

    def update_countdown(self, remaining):
        secs = max(0, int(remaining))
        self.setProperty("pb.ov_count", f"{secs}s")
        pct = int(100 * max(0.0, min(1.0, remaining / max(1, self.countdown))))
        self.setProperty("pb.ov_pct", str(pct))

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


def show_skip_prompt(player, marker, label):
    """Display the Skip Intro/Credits pill while playback stays within marker bounds."""
    addon_path = xbmcvfs.translatePath(xbmcaddon.Addon().getAddonInfo("path"))
    end_sec = marker["endMs"] / 1000.0
    dlg = PlaybackOverlay("CineBridgeOverlay.xml", addon_path, "Default", "1080i",
                          mode="skip", label=label, end_sec=end_sec)
    dlg.show()
    monitor = xbmc.Monitor()
    try:
        while dlg.action_taken is None and not monitor.waitForAbort(0.25):
            if not player.isPlaying():
                break
            try:
                cur = player.getTime()
            except RuntimeError:
                break
            if cur >= end_sec - 0.5 or cur < (marker["startMs"] / 1000.0) - 2.0:
                break
    finally:
        dlg.close()
    if dlg.action_taken == "skip" and player.isPlaying():
        player.seekTime(end_sec)
        return "skipped"
    return dlg.action_taken or "expired"


def show_up_next(player, server, next_ep, countdown=12):
    """Display the Apple TV+ Up Next floating card with countdown auto-advance."""
    addon_path = xbmcvfs.translatePath(xbmcaddon.Addon().getAddonInfo("path"))
    dlg = PlaybackOverlay("CineBridgeOverlay.xml", addon_path, "Default", "1080i",
                          mode="next", next_ep=next_ep, server=server, countdown=countdown)
    dlg.show()
    monitor = xbmc.Monitor()
    auto_fire = False
    try:
        while dlg.action_taken is None and not monitor.waitForAbort(0.25):
            if not player.isPlaying():
                break
            remaining = dlg.deadline - time.monotonic()
            dlg.update_countdown(remaining)
            if remaining <= 0:
                auto_fire = True
                break
    finally:
        dlg.close()
    if dlg.action_taken == "play_next" or auto_fire:
        args = dict(action="play", server=server, key=next_ep["ratingKey"], position="start")
        path = ROOT + "?" + urlencode(args)
        item = xbmcgui.ListItem(label=next_ep.get("title") or "", path=path)
        item.setProperty("IsPlayable", "true")
        item.setProperty("ForceResolvePlugin", "true")
        player.play(path, item)
        return "played"
    return "dismissed"
