"""Keep the backend and playback event monitor alive while Kodi is running."""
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
        self.conflict_notified = False

    def onAVStarted(self):
        try:
            parsed = urlparse(self.getPlayingFile())
            match = re.fullmatch(r"/play/([0-9a-f]{32})(?:\.[a-z0-9]+)?", parsed.path)
            if parsed.scheme != "http" or parsed.hostname != "127.0.0.1" or not match:
                return
            with self.lock:
                self.session = match.group(1)
                self.sequence = 0
                self.position = 0
                self.duration = 0
                self.state = "playing"
                self.conflict_notified = False
                self.last_sent = time.monotonic()
        except (RuntimeError, OSError, ValueError):
            pass

    def emit(self, state, ended=False):
        with self.lock:
            if not self.session:
                return
            try:
                position = max(0, int(self.getTime() * 1000))
                duration = max(0, int(self.getTotalTime() * 1000))
                if state != "stopped" or position > 0 or not self.position:
                    self.position = position
                if duration:
                    self.duration = duration
            except RuntimeError:
                pass
            if ended and self.duration and self.position >= self.duration * 0.9:
                self.position = self.duration
            self.sequence += 1
            self.state = state
            self.last_sent = time.monotonic()
            try:
                result = bridge.call("play_event", self.session, state, str(self.position), str(self.sequence), timeout=35)
                if result.get("status") == "conflict" and not self.conflict_notified:
                    xbmc.executebuiltin("Notification(PlexBridge," + tr("观看进度存在冲突，已保留本机记录") + ")")
                    self.conflict_notified = True
            except (OSError, ValueError):
                pass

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
            try:
                bridge.call("play_end", self.session, timeout=5)
            except (OSError, ValueError):
                pass
            self.session = None
            self.state = "stopped"

    def tick(self):
        with self.lock:
            due = self.session and self.state == "playing" and time.monotonic() - self.last_sent >= 15
        if due:
            self.emit("playing")



def main():
    addon = xbmcaddon.Addon()
    profile = xbmcvfs.translatePath(addon.getAddonInfo("profile"))
    binary = os.path.join(xbmcvfs.translatePath(addon.getAddonInfo("path")), "plexbridge")
    monitor = xbmc.Monitor()
    player = PlaybackMonitor()
    child = None
    try:
        os.makedirs(profile, mode=0o700, exist_ok=True)
        if not os.access(binary, os.X_OK):
            os.chmod(binary, 0o755)
        while not monitor.abortRequested():
            if child is None or child.poll() is not None:
                env = dict(os.environ)
                env.pop("GODEBUG", None)
                child = subprocess.Popen([binary, "serve", profile], stdout=subprocess.DEVNULL,
                                         stderr=subprocess.DEVNULL, env=env)
            if monitor.waitForAbort(1):
                break
            player.tick()
    finally:
        player.finish(False)
        if child and child.poll() is None:
            child.terminate()
            try:
                child.wait(timeout=5)
            except subprocess.TimeoutExpired:
                child.kill()
                child.wait()


if __name__ == "__main__":
    main()
