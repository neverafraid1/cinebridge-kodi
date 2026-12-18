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


def _log(msg, level=None):
    fn = getattr(xbmc, "log", None)
    if fn is None:
        return
    if level is None:
        level = getattr(xbmc, "LOGWARNING", 3)
    redact = getattr(bridge, "redact_sensitive", None)
    safe = redact(msg) if callable(redact) else str(msg)
    fn(f"CineBridge: {safe}", level)


class PlaybackMonitor(xbmc.Player):
    def __init__(self):
        super().__init__()
        self.lock = threading.RLock()
        self.session = None
        self.sequence = 0
        self.position = 0
        self.duration = 0
        self.state = "stopped"
        self.phase = "idle"
        self.last_sent = 0
        self.markers = []
        self.next_ep = None
        self.server = ""
        self.dismissed = set()
        self.overlay_active = False
        self.ended_session = None
        self._deferred_eof_session = None
        self._advance_seq = 0
        self._advance_active = None

        self.pending = deque()
        self.ready = threading.Condition(self.lock)
        self.closing = False
        self.flush_now = threading.Event()
        self.abandon = threading.Event()
        self.sender = threading.Thread(target=self._send, name="CineBridge progress", daemon=True)
        self.sender.start()

    def _send(self):
        notified = None
        while True:
            with self.ready:
                self.ready.wait_for(lambda: self.pending or self.closing)
                if self.flush_now.is_set():
                    while self.pending and self.pending[0][1] != "stopped":
                        self.pending.popleft()
                if self.abandon.is_set() or not self.pending:
                    return
                session, state, position, sequence = self.pending.popleft()
            max_attempts = 4 if state == "stopped" else (2 if state == "paused" else 1)
            cancel_ev = self.abandon if state == "stopped" else self.flush_now
            call_timeout = 2.5 if (state == "stopped" and self.closing) else 15
            result = None
            last_err = None
            for attempt in range(max_attempts):
                if cancel_ev.is_set():
                    break
                try:
                    result = bridge.call("play_event", session, state, position, sequence, timeout=call_timeout, cancel=cancel_ev)
                    st = result.get("status") if isinstance(result, dict) else None
                    retryable_status = st == "overloaded" or (state in ("paused", "stopped") and st == "storage_error")
                    if not retryable_status or attempt + 1 >= max_attempts:
                        last_err = None
                        break
                    last_err = RuntimeError(f"backend {st}")
                except (OSError, ValueError) as err:
                    last_err = err
                    result = None
                    if attempt + 1 >= max_attempts:
                        break
                if cancel_ev.wait(0.08 * (attempt + 1)):
                    break
            if last_err is not None:
                if not self.abandon.is_set() and not (state != "stopped" and self.flush_now.is_set()):
                    _log(f"play_event failed ({state} #{sequence}): {last_err}")
                continue
            if not isinstance(result, dict):
                continue
            status = result.get("status")
            if state == "stopped" and status in ("ok", "conflict") and not self.abandon.is_set():
                token = f"{session}:{time.monotonic()}"
                try:
                    import xbmcgui
                    xbmcgui.Window(10000).setProperty("pb.last_play_sync", token)
                except (AttributeError, RuntimeError, ImportError) as err:
                    _log(f"set last_play_sync property failed: {err}")
                notify_rpc = getattr(xbmc, "executeJSONRPC", None)
                if notify_rpc is not None:
                    try:
                        notify_rpc(json.dumps({
                            "jsonrpc": "2.0",
                            "method": "JSONRPC.NotifyAll",
                            "params": {
                                "sender": "plugin.video.cinebridge",
                                "message": "play_sync",
                                "data": token,
                            },
                            "id": 1,
                        }))
                    except (RuntimeError, TypeError, ValueError) as err:
                        _log(f"notify play_sync failed: {err}")
            if status == "storage_error" and state != "stopped":
                _log(f"transient storage_error during {state} #{sequence}; suppressed on-screen toast")
                continue
            if not self.abandon.is_set() and notified != session:
                if status == "conflict":
                    xbmc.executebuiltin("Notification(CineBridge," + tr("观看进度存在冲突，已保留本机记录") + ")")
                    notified = session
                elif status == "storage_error" and state == "stopped":
                    _log(f"terminal play_event storage_error after {max_attempts} attempts (#{sequence})")
                    xbmc.executebuiltin("Notification(CineBridge," + tr("本机存储读写失败。") + ")")
                    notified = session

    def close(self):
        with self.ready:
            self.closing = True
            self.finish(False)
            self.ready.notify()
        self.sender.join(timeout=0.5)
        if self.sender.is_alive():
            self.flush_now.set()
            with self.ready:
                self.ready.notify()
            self.sender.join(timeout=3.0)
        # The service now terminates the Go child, which closes outstanding
        # sockets. Never reconnect to a replacement child with old events.
        self.flush_now.set()
        self.abandon.set()

    def _consume_playback_meta(self, session):
        import xbmcgui
        window = xbmcgui.Window(10000)
        raw = window.getProperty("pb.playback_meta")
        if not raw:
            return {}
        try:
            meta = json.loads(raw)
        except ValueError:
            window.clearProperty("pb.playback_meta")
            return {}
        if meta.get("session") == session:
            window.clearProperty("pb.playback_meta")
            return meta
        return {}

    def _active_advance_locked(self):
        adv = self._advance_active
        if adv is not None and time.monotonic() >= adv["deadline"]:
            self._advance_active = None
            if not self.session:
                self.phase = "idle"
            return None
        return adv

    def begin_queue_advance(self, expected_key="", ttl=60.0):
        with self.lock:
            if self.closing or self._active_advance_locked() is not None:
                return None
            self._advance_seq += 1
            token = self._advance_seq
            self._advance_active = {
                "token": token,
                "key": str(expected_key or ""),
                "from_session": self.session,
                "target_session": None,
                "deadline": time.monotonic() + max(1.0, float(ttl)),
            }
            if not self.session:
                self.phase = "advancing"
            return token

    def bind_queue_advance(self, token, session_id):
        if not session_id:
            self.cancel_queue_advance(token=token)
            return False
        with self.lock:
            adv = self._active_advance_locked()
            if self.closing or adv is None or adv["token"] != token:
                return False
            adv["target_session"] = session_id
            self.phase = "advancing"
            return True

    def cancel_queue_advance(self, token=None, session_id=None):
        with self.lock:
            adv = self._advance_active
            if adv is None:
                return
            if token is not None and adv["token"] != token:
                return
            if session_id is not None and adv["target_session"] not in (None, "*", session_id):
                return
            self._advance_active = None
            if not self.session:
                self.phase = "idle"

    def mark_queue_advance(self, expected_key="", ttl=60.0):
        with self.lock:
            self._advance_active = None
            token = self.begin_queue_advance(expected_key=expected_key, ttl=ttl)
            if token is not None and self._advance_active is not None:
                self._advance_active["target_session"] = "*"
            return token

    def onAVStarted(self):
        try:
            parsed = urlparse(self.getPlayingFile())
        except RuntimeError:
            return
        match = re.fullmatch(r"/play/([0-9a-f]{32})(?:\.[a-z0-9]+)?", parsed.path)
        if parsed.scheme != "http" or parsed.hostname != "127.0.0.1" or not match:
            return
        sid = match.group(1)
        meta = self._consume_playback_meta(sid)
        if meta.get("is_trailer"):
            return
        matched_advance = False
        commit_key = None
        with self.lock:
            if self.closing or self.session == sid:
                return
            adv = self._active_advance_locked()
            if adv is not None and adv["target_session"] in (sid, "*"):
                matched_advance = True
                commit_key = adv["key"] or None
            if self.session:
                self.finish(False)
            self._advance_active = None
            self.session = sid
            self.sequence = 0
            self.position = 0
            self.duration = 0
            self.state = "playing"
            self.phase = "playing"
            self.last_sent = time.monotonic()
            self.markers = meta.get("markers") or []
            self.next_ep = meta.get("nextEpisode")
            self.server = meta.get("server") or ""
            self.dismissed = set()
            self.ended_session = None
            self._deferred_eof_session = None
            self._sample_locked()
        if matched_advance:
            try:
                import playback
                if hasattr(playback, "commit_play_queue"):
                    playback.commit_play_queue(expected_key=commit_key)
            except (AttributeError, RuntimeError, ValueError, ImportError) as err:
                _log(f"play_queue commit failed: {err!r}")
        self.apply_tracks(sid)

    def apply_tracks(self, session):
        import xbmcgui
        window = xbmcgui.Window(10000)
        raw = window.getProperty("pb.tracks")
        if not raw:
            return
        try:
            choices = json.loads(raw)
        except ValueError:
            window.clearProperty("pb.tracks")
            return
        if not isinstance(choices, dict) or choices.get("session") != session:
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
            if state in ("playing", "paused"):
                self.phase = state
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
    def onPlayBackError(self): self.finish(False, error=True)

    def finish(self, ended, error=False):
        should_advance = False
        should_clear = False
        aborted_target = None
        with self.lock:
            adv = self._active_advance_locked()
            if not self.session:
                if adv is None:
                    return
                if adv.get("target_session") not in (None, "*"):
                    aborted_target = adv["target_session"]
                self._advance_active = None
                self.phase = "idle"
                if not ended:
                    self._deferred_eof_session = None
                if not ended and not error and not self.closing:
                    should_clear = True
            else:
                sid = self.session
                self.emit("stopped", ended)
                if ended:
                    self.ended_session = sid
                else:
                    self._deferred_eof_session = None
                advancing = False
                if adv is not None:
                    if ended:
                        adv["from_session"] = None
                        advancing = True
                    elif error or self.closing:
                        if adv.get("target_session") not in (None, "*"):
                            aborted_target = adv["target_session"]
                        self._advance_active = None
                    elif adv["from_session"] == sid and adv["target_session"] is not None:
                        adv["from_session"] = None
                        advancing = True
                    else:
                        self._advance_active = None
                if ended and not advancing and not self.closing:
                    if self.overlay_active:
                        self._deferred_eof_session = sid
                    else:
                        should_advance = True
                elif not ended and not error and not advancing and not self.closing:
                    should_clear = True
                self.session = None
                self.state = "stopped"
                self.phase = "advancing" if advancing else "idle"
                self.markers = []
                self.next_ep = None
                self.dismissed = set()
        if aborted_target:
            try:
                bridge.call("play_abort", aborted_target, timeout=2)
            except (OSError, ValueError, RuntimeError, AttributeError):
                pass
        if should_clear:
            try:
                import playback
                playback.clear_play_queue()
            except (AttributeError, RuntimeError, ImportError) as err:
                _log(f"clear_play_queue failed: {err!r}")
        elif should_advance:
            self._advance_play_queue()

    def _advance_play_queue(self):
        try:
            import playback
            if hasattr(playback, "peek_play_queue"):
                nxt = playback.peek_play_queue()
            else:
                nxt = playback.pop_play_queue()
        except (AttributeError, RuntimeError, ValueError, ImportError) as err:
            _log(f"play_queue peek failed: {err!r}")
            return
        if not nxt:
            return
        server, series_key, entry = nxt
        key = str((entry or {}).get("ratingKey") or "")
        token = self.begin_queue_advance(key)
        if token is None:
            return

        def worker():
            try:
                if hasattr(playback, "advance_next_episode"):
                    playback.advance_next_episode(
                        self,
                        server,
                        entry,
                        series_key=(entry or {}).get("grandparentRatingKey") or series_key,
                        advance_token=token,
                    )
                else:
                    self.bind_queue_advance(token, "*")
                    if not playback.play_item(
                        server,
                        key,
                        row=entry,
                        resume=False,
                        series_key=(entry or {}).get("grandparentRatingKey") or series_key,
                        queued=True,
                        player=self,
                        clear_queue=False,
                    ):
                        self.cancel_queue_advance(token=token)
            except Exception as err:
                self.cancel_queue_advance(token=token)
                _log(f"play_queue advance failed: {err!r}")

        threading.Thread(target=worker, name="CineBridge queue", daemon=True).start()

    def was_ended(self, sid):
        with self.lock:
            return bool(sid) and self.ended_session == sid

    def tick(self):
        with self.lock:
            if not self.session:
                return
            self._sample_locked(self.state)
            due = self.state == "playing" and time.monotonic() - self.last_sent >= 15
            if due:
                self.emit("playing")

    def check_overlay(self):
        with self.lock:
            if not self.session or self.state != "playing" or self.overlay_active:
                return
            sid = self.session
            markers = list(self.markers)
            next_ep = self.next_ep
            server = self.server
            dismissed = set(self.dismissed)
        if not markers and not next_ep:
            return
        if not self.isPlaying():
            return
        if xbmc.getCondVisibility("Window.IsActive(videoosd) | System.HasActiveModalDialog | System.HasVisibleModalDialog | Player.Paused"):
            return
        try:
            cur_ms = int(self.getTime() * 1000)
            dur_ms = int(self.getTotalTime() * 1000)
        except RuntimeError:
            return
        # If Kodi is actively advancing a multi-item video playlist, don't clobber it with Up Next.
        has_playlist_next = False
        try:
            pl = xbmc.PlayList(xbmc.PLAYLIST_VIDEO)
            has_playlist_next = pl.size() > 1 and 0 <= pl.getposition() < pl.size() - 1
        except (AttributeError, RuntimeError):
            pass
        import overlay
        rem_sec = max(1.0, (dur_ms - cur_ms) / 1000.0) if dur_ms > cur_ms else 12.0
        up_next_cd = min(12, max(2, int(rem_sec) - 1))
        for m in markers:
            mtype = m.get("type")
            mkey = f"{mtype}:{m.get('startMs', 0)}"
            if mkey in dismissed:
                continue
            start_ms, end_ms = int(m.get("startMs") or 0), int(m.get("endMs") or 0)
            if mtype == "intro" and start_ms <= cur_ms < end_ms - 1500:
                self._run_overlay(mkey, lambda m=m: overlay.show_skip_prompt(self, m, tr("跳过片头"), session_id=sid))
                return
            if mtype == "credits" and start_ms <= cur_ms < end_ms - 1000:
                if next_ep and not has_playlist_next:
                    self._run_overlay(mkey, lambda: overlay.show_up_next(self, server, next_ep, countdown=up_next_cd, session_id=sid))
                else:
                    self._run_overlay(mkey, lambda m=m: overlay.show_skip_prompt(self, m, tr("跳过片尾"), session_id=sid))
                return
        has_credits = any(m.get("type") == "credits" for m in markers)
        if next_ep and not has_playlist_next and not has_credits and dur_ms >= 60000 and cur_ms >= dur_ms - 20000 and "upnext" not in dismissed:
            self._run_overlay("upnext", lambda: overlay.show_up_next(self, server, next_ep, countdown=up_next_cd, session_id=sid))

    def _run_overlay(self, key, fn):
        with self.lock:
            if self.overlay_active or not self.session or self.closing:
                return
            self.overlay_active = True
            self.dismissed.add(key)

        def worker():
            outcome = None
            try:
                outcome = fn()
            except Exception as err:
                _log(f"overlay failed ({key}): {err!r}")
            finally:
                need_advance = False
                with self.lock:
                    self.overlay_active = False
                    if (
                        self._deferred_eof_session is not None
                        and outcome not in ("played", "advance_failed")
                        and not self.session
                        and self._active_advance_locked() is None
                        and not self.closing
                    ):
                        need_advance = True
                    self._deferred_eof_session = None
                if need_advance:
                    self._advance_play_queue()

        threading.Thread(target=worker, name="CineBridge overlay", daemon=True).start()


def _log_backend_tail(log_path):
    try:
        with open(log_path, "rb") as fh:
            fh.seek(0, os.SEEK_END)
            size = fh.tell()
            fh.seek(max(0, size - 2048))
            tail = fh.read().decode("utf-8", errors="replace").strip()
        if tail:
            _log("backend stderr:\n" + tail, getattr(xbmc, "LOGERROR", 4))
    except FileNotFoundError:
        pass
    except OSError as err:
        _log(f"read backend log failed: {err}")


def main():
    addon = xbmcaddon.Addon()
    profile = xbmcvfs.translatePath(addon.getAddonInfo("profile"))
    binary = os.path.join(xbmcvfs.translatePath(addon.getAddonInfo("path")), "cinebridge")
    log_path = os.path.join(profile, "backend.log")
    monitor = xbmc.Monitor()
    player = PlaybackMonitor()
    child = None
    stderr_fh = None
    last_restart = None
    startup = True
    startup_home_at = None
    startup_deadline = time.monotonic() + 60
    poster_mode = None
    poster_error_notified = False
    try:
        os.makedirs(profile, mode=0o700, exist_ok=True)
        if not os.access(binary, os.X_OK):
            os.chmod(binary, 0o755)
        while not monitor.abortRequested():
            if child is None or child.poll() is not None:
                if child is not None:
                    code = child.poll()
                    if stderr_fh is not None:
                        stderr_fh.close()
                        stderr_fh = None
                    _log(f"backend exited with code {code}", getattr(xbmc, "LOGERROR", 4))
                    _log_backend_tail(log_path)
                    if last_restart is not None and time.monotonic() - last_restart < 60:
                        xbmc.executebuiltin("Notification(CineBridge," + tr("后端连续退出，已停止自动重启。") + ")")
                        break
                    last_restart = time.monotonic()
                env = dict(os.environ)
                env.pop("GODEBUG", None)
                env.setdefault("GOMAXPROCS", str(min(os.cpu_count() or 1, 2)))
                poster_mode = None
                poster_error_notified = False
                stderr_fh = open(log_path, "wb")
                child = subprocess.Popen([binary, "serve", profile], stdout=subprocess.DEVNULL,
                                         stderr=stderr_fh, env=env)
            if monitor.waitForAbort(0.5 if (player.session or startup) else 1):
                break
            if child.poll() is not None:
                continue
            if startup:
                # A service restart must not reopen the UI later in the same Kodi session.
                import xbmcgui
                home = xbmcgui.Window(10000)
                flag = "CineBridge.StartupHandled"
                live_addon = xbmcaddon.Addon()
                if home.getProperty(flag) or not live_addon.getSettingBool("cinema_startup") or player.isPlaying() or time.monotonic() > startup_deadline:
                    startup = False
                elif not xbmc.getCondVisibility("Window.IsActive(startup) | Window.IsActive(home) | Window.IsActive(loginscreen)"):
                    startup = False
                elif xbmc.getCondVisibility("Window.IsActive(home) + !System.HasActiveModalDialog + !System.HasVisibleModalDialog"):
                    if os.path.exists(bridge.socket_path(profile)):
                        try:
                            delay = max(0, min(30, int(live_addon.getSettingInt("cinema_startup_delay"))))
                        except (AttributeError, TypeError, ValueError):
                            delay = 0
                        now = time.monotonic()
                        if startup_home_at is None:
                            startup_home_at = now
                        if now - startup_home_at >= delay:
                            startup = False
                            xbmc.executebuiltin("RunScript(plugin.video.cinebridge, startup)")
                if not startup:
                    home.setProperty(flag, "1")
            player.tick()
            player.check_overlay()
            # Only forward user preference and activity once the backend socket is live.
            if not os.path.exists(bridge.socket_path(profile)):
                continue
            mode = None
            try:
                enabled = xbmcaddon.Addon().getSettingBool("prefetch_posters")
                mode = "off"
                if enabled:
                    mode = "pause" if player.isPlaying() or xbmc.getGlobalIdleTime() < 15 else "on"
                if mode != poster_mode:
                    reply = bridge.call("poster_mode", mode, timeout=2)
                    if reply.get("status") == "preparing":
                        continue
                    if reply.get("status") != "ok":
                        raise RuntimeError("poster_mode")
                    poster_mode = mode
                    poster_error_notified = False
            except (OSError, RuntimeError, ValueError) as err:
                _log(f"poster_mode update failed: {err}")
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
        if stderr_fh is not None:
            stderr_fh.close()
        player.sender.join(timeout=1)


if __name__ == "__main__":
    main()
