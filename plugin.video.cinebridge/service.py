"""Keep the backend and playback event monitor alive while Kodi is running."""
from collections import deque
import json
import os
import re
import subprocess
import threading
import time
from urllib.parse import urlparse

import xbmc
import xbmcaddon
import xbmcvfs
import bridge
from i18n import tr


class PlaybackMonitor(xbmc.Player):
    def __init__(self):
        super().__init__()
        self.lock = threading.RLock()
        self.session = None
        self.sequence = 0
        self.position = 0
        self.duration = 0
        self.state = "stopped"
        self.last_sent = 0

        self.pending = deque()
        self.ready = threading.Condition(self.lock)
        self.closing = False
        self.abandon = threading.Event()
        self.sender = threading.Thread(target=self._send, name="CineBridge progress", daemon=True)
        self.sender.start()

    def _send(self):
        notified = None
        while True:
            with self.ready:
                self.ready.wait_for(lambda: self.pending or self.closing)
                if self.abandon.is_set() or not self.pending:
                    return
                session, state, position, sequence = self.pending.popleft()
            try:
                result = bridge.call("play_event", session, state, position, sequence, timeout=35, cancel=self.abandon)
                if not self.abandon.is_set() and result.get("status") == "conflict" and notified != session:
                    xbmc.executebuiltin("Notification(CineBridge," + tr("观看进度存在冲突，已保留本机记录") + ")")
                    notified = session
            except (OSError, ValueError, RuntimeError):
                pass

    def close(self):
        with self.ready:
            self.finish(False)
            self.closing = True
            self.ready.notify()
        self.sender.join(timeout=3)
        # The service now terminates the Go child, which closes outstanding
        # sockets. Never reconnect to a replacement child with old events.
        self.abandon.set()

    def onAVStarted(self):
        try:
            parsed = urlparse(self.getPlayingFile())
            match = re.fullmatch(r"/play/([0-9a-f]{32})(?:\.[a-z0-9]+)?", parsed.path)
            if parsed.scheme != "http" or parsed.hostname != "127.0.0.1" or not match:
                return
            with self.lock:
                if self.closing or self.session == match.group(1):
                    return
                if self.session:
                    self.finish(False)
                self.session = match.group(1)
                self.sequence = 0
                self.position = 0
                self.duration = 0
                self.state = "playing"
                self.last_sent = time.monotonic()
                self._sample_locked()
            self.apply_tracks(match.group(1))
        except (RuntimeError, OSError, ValueError):
            pass

    def apply_tracks(self, session):
        import xbmcgui
        window = xbmcgui.Window(10000)
        raw = window.getProperty("pb.tracks")
        if not raw:
            return
        choices = json.loads(raw)
        if choices.get("session") != session:
            return
        window.clearProperty("pb.tracks")
        try:
            if "audio" in choices:
                index = choices["audio"]
                if not 0 <= index < len(self.getAvailableAudioStreams()):
                    raise ValueError()
                self.setAudioStream(index)
            if "subtitle" in choices:
                index = choices["subtitle"]
                if index >= 0:
                    if index >= len(self.getAvailableSubtitleStreams()):
                        raise ValueError()
                    self.setSubtitleStream(index)
                self.showSubtitles(index >= 0)
        except (ValueError, RuntimeError):
            xbmcgui.Dialog().notification("CineBridge", tr("无法切换音轨或字幕"))

    def _sample_locked(self, state="playing"):
        try:
            if self.session and self.isPlaying() and self.session in self.getPlayingFile():
                position = max(0, int(self.getTime() * 1000))
                duration = max(0, int(self.getTotalTime() * 1000))
                if state != "stopped" or position > 0 or not self.position:
                    self.position = position
                if duration:
                    self.duration = duration
        except RuntimeError:
            pass

    def emit(self, state, ended=False):
        with self.lock:
            if not self.session:
                return
            self._sample_locked(state)
            if ended and self.duration and self.position >= self.duration * 0.9:
                self.position = self.duration
            self.sequence += 1
            self.state = state
            self.last_sent = time.monotonic()
            event = (self.session, state, str(self.position), str(self.sequence))
            # Merge seek bursts. Preserve session boundaries and terminal updates.
            if self.pending and self.pending[-1][:2] == event[:2]:
                self.pending[-1] = event
            else:
                if len(self.pending) >= 16:
                    index = next((i for i, e in enumerate(self.pending) if e[1] != "stopped"), None)
                    if index is None:
                        if state != "stopped":
                            return
                        index = 0
                    del self.pending[index]
                self.pending.append(event)
            self.ready.notify()

    def onPlayBackPaused(self): self.emit("paused")
    def onPlayBackResumed(self): self.emit("playing")
    def onPlayBackSeek(self, time_value, seek_offset): self.emit(self.state)
    def onPlayBackStopped(self): self.finish(False)
    def onPlayBackEnded(self): self.finish(True)
    def onPlayBackError(self): self.finish(False)

    def finish(self, ended):
        with self.lock:
            if not self.session:
                return
            self.emit("stopped", ended)
            self.session = None
            self.state = "stopped"

    def tick(self):
        with self.lock:
            if not self.session:
                return
            self._sample_locked(self.state)
            due = self.state == "playing" and time.monotonic() - self.last_sent >= 15
            if due:
                self.emit("playing")



def main():
    addon = xbmcaddon.Addon()
    profile = xbmcvfs.translatePath(addon.getAddonInfo("profile"))
    binary = os.path.join(xbmcvfs.translatePath(addon.getAddonInfo("path")), "cinebridge")
    monitor = xbmc.Monitor()
    player = PlaybackMonitor()
    child = None
    last_restart = None
    startup = True
    startup_deadline = time.monotonic() + 45
    poster_mode = None
    poster_error_notified = False
    try:
        os.makedirs(profile, mode=0o700, exist_ok=True)
        if not os.access(binary, os.X_OK):
            os.chmod(binary, 0o755)
        while not monitor.abortRequested():
            if child is None or child.poll() is not None:
                if child is not None:
                    if last_restart is not None and time.monotonic() - last_restart < 60:
                        xbmc.executebuiltin("Notification(CineBridge," + tr("后端连续退出，已停止自动重启。") + ")")
                        break
                    last_restart = time.monotonic()
                env = dict(os.environ)
                env.pop("GODEBUG", None)
                env.setdefault("GOMAXPROCS", str(min(os.cpu_count() or 1, 2)))
                poster_mode = None
                poster_error_notified = False
                child = subprocess.Popen([binary, "serve", profile], stdout=subprocess.DEVNULL,
                                         stderr=subprocess.DEVNULL, env=env)
            if monitor.waitForAbort(1):
                break
            if child.poll() is not None:
                continue
            if startup:
                # A service restart must not reopen the UI later in the same Kodi session.
                import xbmcgui
                home = xbmcgui.Window(10000)
                flag = "CineBridge.StartupHandled"
                if home.getProperty(flag) or not addon.getSettingBool("cinema_startup") or player.isPlaying() or time.monotonic() > startup_deadline:
                    startup = False
                elif xbmc.getCondVisibility("Window.IsActive(home) + !System.HasActiveModalDialog + !System.HasVisibleModalDialog"):
                    startup = False
                    xbmc.executebuiltin("RunScript(plugin.video.cinebridge)")
                elif not xbmc.getCondVisibility("Window.IsActive(startup) | Window.IsActive(home) | Window.IsActive(loginscreen)"):
                    startup = False
                if not startup:
                    home.setProperty(flag, "1")
            player.tick()
            # Only forward user preference and activity. The backend owns
            # the files, download policy and scheduling.
            mode = None
            try:
                enabled = xbmcaddon.Addon().getSettingBool("prefetch_posters")
                mode = "off"
                if enabled:
                    mode = "pause" if player.isPlaying() or xbmc.getGlobalIdleTime() < 15 else "on"
                if mode != poster_mode:
                    if bridge.call("poster_mode", mode, timeout=2).get("status") != "ok":
                        raise RuntimeError("poster_mode")
                    poster_mode = mode
                    poster_error_notified = False
            except (OSError, RuntimeError, ValueError):
                if not poster_error_notified:
                    xbmc.executebuiltin("Notification(CineBridge," + tr("无法更新海报预下载状态。") + ")")
                    poster_error_notified = True
    finally:
        player.close()
        if child and child.poll() is None:
            child.terminate()
            try:
                child.wait(timeout=5)
            except subprocess.TimeoutExpired:
                child.kill()
                child.wait()
        player.sender.join(timeout=1)


if __name__ == "__main__":
    main()
