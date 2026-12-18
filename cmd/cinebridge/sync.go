package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
	"github.com/neverafraid1/cinebridge-kodi/internal/progress"
	"github.com/neverafraid1/cinebridge-kodi/internal/store"
	"github.com/neverafraid1/cinebridge-kodi/internal/syncer"
)

type syncManager struct {
	player            *player
	prio              *priorityGate
	events            *notifications
	mu                sync.Mutex
	cancel            context.CancelFunc
	done              chan struct{}
	scope, server     string
	db                *store.Store
	control           sync.Mutex
	progressMu        *itemLocks
	active            func(progress.Record) bool
	state             string
	credits           string
	lists, items      int
	percent           int
	section           string
	secDone, secTotal int
	readySeq          uint64
	readyChanged      chan struct{}
}

func (m *syncManager) notifyReadyLocked() {
	m.readySeq++
	if m.readyChanged != nil {
		close(m.readyChanged)
		m.readyChanged = nil
	}
}

func (m *syncManager) readyChanLocked() (uint64, chan struct{}) {
	if m.readyChanged == nil {
		m.readyChanged = make(chan struct{})
	}
	return m.readySeq, m.readyChanged
}

type cachedSession struct {
	dev   uint64
	ino   uint64
	mtime int64
	ctime int64
	size  int64
	sess  session
}

var (
	errCorruptSession = errors.New("corrupt session")
	sessionCacheMu    sync.RWMutex
	sessionCacheGen   uint64
	sessionCache      = map[string]cachedSession{}
)

func sessionFileStamp(info os.FileInfo) (dev, ino uint64, mtime, ctime, size int64) {
	mtime = info.ModTime().UnixNano()
	size = info.Size()
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		dev = uint64(st.Dev)
		ino = uint64(st.Ino)
		ctime = st.Ctim.Sec*1e9 + st.Ctim.Nsec
	}
	return
}

func invalidateSessionCache(path string) {
	clean := filepath.Clean(path)
	sessionCacheMu.Lock()
	sessionCacheGen++
	delete(sessionCache, clean)
	sessionCacheMu.Unlock()
}

func readSession(dir string) (session, error) {
	path := filepath.Clean(filepath.Join(dir, "session.json"))
	info, err := os.Stat(path)
	if err != nil {
		invalidateSessionCache(path)
		return session{}, err
	}
	if info.IsDir() {
		invalidateSessionCache(path)
		return session{}, errors.New("session path is a directory")
	}
	dev, ino, mtime, ctime, size := sessionFileStamp(info)
	sessionCacheMu.RLock()
	cached, ok := sessionCache[path]
	gen := sessionCacheGen
	sessionCacheMu.RUnlock()
	if ok && cached.dev == dev && cached.ino == ino && cached.mtime == mtime && cached.ctime == ctime && cached.size == size {
		return cached.sess, nil
	}
	var s session
	f, e := os.Open(path)
	if e != nil {
		invalidateSessionCache(path)
		return s, e
	}
	fInfo, fErr := f.Stat()
	b, readErr := io.ReadAll(f)
	_ = f.Close()
	if fErr != nil {
		invalidateSessionCache(path)
		return s, fErr
	}
	if fInfo.IsDir() {
		invalidateSessionCache(path)
		return s, errors.New("session path is a directory")
	}
	if readErr != nil {
		invalidateSessionCache(path)
		return s, readErr
	}
	if e = json.Unmarshal(b, &s); e != nil {
		invalidateSessionCache(path)
		return s, fmt.Errorf("%w: %v", errCorruptSession, e)
	}
	dev, ino, mtime, ctime, size = sessionFileStamp(fInfo)
	sessionCacheMu.Lock()
	if sessionCacheGen == gen {
		if len(sessionCache) >= 16 {
			clear(sessionCache)
		}
		sessionCache[path] = cachedSession{dev: dev, ino: ino, mtime: mtime, ctime: ctime, size: size, sess: s}
	}
	sessionCacheMu.Unlock()
	return s, nil
}
func (m *syncManager) stop() {
	m.mu.Lock()
	cancel, done := m.cancel, m.done
	m.events = nil
	m.cancel = nil
	m.done = nil
	m.scope = ""
	m.server = ""
	m.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
	m.mu.Lock()
	m.state = "idle"
	m.credits = ""
	m.notifyReadyLocked()
	m.mu.Unlock()
}
func (m *syncManager) start(parent context.Context, s session) {
	if s.Token == "" || s.Scope == "" || s.LastServer == "" {
		return
	}
	m.mu.Lock()
	if m.cancel != nil && m.scope == s.Scope && m.server == s.LastServer {
		m.mu.Unlock()
		return
	}
	m.mu.Unlock()
	m.stop()
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	m.mu.Lock()
	events := &notifications{wake: make(chan struct{}, 1)}
	m.events = events
	m.cancel = cancel
	m.done = done
	m.scope = s.Scope
	m.server = s.LastServer
	m.state = "running"
	m.credits = ""
	m.lists, m.items = 0, 0
	m.percent = 0
	m.section = ""
	m.secDone, m.secTotal = 0, 0
	m.notifyReadyLocked()
	m.mu.Unlock()
	go func() {
		defer close(done)
		defer events.stop()
		api, err := openProvider(s)
		if err != nil {
			m.mu.Lock()
			m.state = "error"
			m.notifyReadyLocked()
			m.mu.Unlock()
			return
		}
		discoveryAPI := browseAPI{Provider: api, scope: s.Scope}
		if m.player != nil {
			discoveryAPI.cache = m.player.discovery
		}
		var posterServers chan media.Server
		if m.player != nil {
			posterServers = make(chan media.Server, 1)
			finished := make(chan struct{})
			go func() { defer close(finished); m.player.posterLoop(ctx, s, api, posterServers) }()
			defer func() { cancel(); <-finished }()
		}
		// A slow poster download must never block catalogue synchronization.
		publishServer := func(next media.Server) {
			if posterServers == nil {
				return
			}
			select {
			case <-posterServers:
			default:
			}
			posterServers <- next
		}
		creditJobs := make(chan media.Server, 1)
		creditDone := make(chan struct{})
		go func() {
			defer close(creditDone)
			for {
				select {
				case <-ctx.Done():
					return
				case server := <-creditJobs:
					m.mu.Lock()
					m.credits = "running"
					m.mu.Unlock()
					var err error
					if cs, ok := api.(media.CreditSource); ok {
						err = syncer.SyncCredits(ctx, cs, m.db, s.Scope, server)
					}
					if ctx.Err() == nil {
						m.mu.Lock()
						m.credits = "complete"
						if err != nil {
							m.credits = "error"
						}
						m.mu.Unlock()
					}
				}
			}
		}()
		defer func() { cancel(); <-creditDone }()
		var srv media.Server
		var batch map[string]bool
		var deadline time.Time
		retried := false
		bootBackoff := 5 * time.Second
		for ctx.Err() == nil {
			m.mu.Lock()
			if m.state != "running" {
				m.state = "running"
				m.notifyReadyLocked()
			}
			m.mu.Unlock()
			var err error
			if batch == nil || srv.ClientIdentifier == "" {
				servers, e := discoveryAPI.Servers(ctx, s.Token)
				err = e
				if e == nil || errors.Is(e, media.ErrUnauthorized) {
					srv = media.Server{}
					for _, candidate := range servers {
						if candidate.ClientIdentifier == s.LastServer {
							srv = candidate
							break
						}
					}
					if srv.ClientIdentifier == "" {
						events.stop()
						publishServer(media.Server{})
						_ = m.db.SaveLibraries(ctx, s.Scope, s.LastServer, "", nil)
						err = media.ErrUnavailable
					}
				}
				if err == nil {
					bootBackoff = 5 * time.Second
					selected, _, e := m.db.Selection(ctx, s.Scope, s.LastServer)
					err = e
					if err == nil {
						if watcher, ok := api.(media.Watcher); ok {
							events.follow(ctx, watcher, srv, selected)
						}
						publishServer(srv)
						recoverPendingWithGuard(ctx, m.db, api, s.Scope, srv, m.progressMu, m.active)
					}
				}
			}
			var stats syncer.Stats
			if err == nil {
				if m.prio != nil {
					sel, cfg, selErr := m.db.Selection(ctx, s.Scope, s.LastServer)
					explicitOnline := selErr == nil && cfg && sel != nil && len(sel) == 0
					doneSec, totalSec, _, initErr := m.db.InitialSyncProgress(ctx, s.Scope, s.LastServer)
					inInitial := !explicitOnline && initErr == nil && (totalSec == 0 || doneSec < totalSec)
					m.prio.setInitialSync(inInitial)
					if !inInitial {
						if wErr := m.prio.waitBackground(ctx); wErr != nil {
							return
						}
					}
				}
				stats, err = syncer.Refresh(ctx, api, m.db, s.Scope, srv, batch, func(v syncer.Stats) {
					m.mu.Lock()
					changed := m.items != v.Items || m.lists != v.Lists
					m.lists, m.items = v.Lists, v.Items
					if v.Percent > m.percent {
						m.percent = v.Percent
						changed = true
					}
					if v.Section != "" && v.Section != m.section {
						m.section = v.Section
						changed = true
					}
					if v.SectionsTotal > 0 && (m.secDone != v.SectionsDone || m.secTotal != v.SectionsTotal) {
						m.secDone, m.secTotal = v.SectionsDone, v.SectionsTotal
						changed = true
					}
					if changed {
						m.notifyReadyLocked()
					}
					m.mu.Unlock()
				})
				if m.prio != nil {
					doneSec, totalSec, onlineOnly, initErr := m.db.InitialSyncProgress(ctx, s.Scope, s.LastServer)
					m.prio.setInitialSync(initErr == nil && !onlineOnly && totalSec > 0 && doneSec < totalSec)
				}
			}
			m.mu.Lock()
			creditsComplete := m.credits == "complete"
			m.mu.Unlock()
			if err == nil && (stats.Lists > 0 || !creditsComplete) {
				select {
				case <-creditJobs:
				default:
				}
				creditJobs <- srv
			}
			if m.player != nil && stats.Lists > 0 {
				m.player.wakePosters()
			}
			if ctx.Err() != nil {
				return
			}
			m.mu.Lock()
			m.lists, m.items = stats.Lists, stats.Items
			if stats.Percent > m.percent {
				m.percent = stats.Percent
			}
			if stats.SectionsTotal > 0 {
				m.secDone, m.secTotal = stats.SectionsDone, stats.SectionsTotal
			}
			if err != nil {
				m.state = "error"
			} else {
				m.state = "complete"
			}
			m.notifyReadyLocked()
			m.mu.Unlock()
			if batch == nil {
				deadline = time.Now().Add(15 * time.Minute)
			}
			// Preserve pending deletion hints if a section was still refreshing.
			if err != nil && batch != nil && strings.Contains(err.Error(), "refreshing") {
				for sec, del := range batch {
					if del {
						events.add(media.LibraryEvent{Section: sec, Deleted: true})
					}
				}
			}
			if err != nil && ctx.Err() == nil {
				logWarnf("library sync pass failed (retried=%v): %v", retried, err)
			}
			// On cold boot before the server is reachable, retry with bounded backoff
			// instead of sleeping 15 minutes without a WebSocket.
			if err != nil && srv.ClientIdentifier == "" && !errors.Is(err, media.ErrUnauthorized) {
				wait := bootBackoff
				bootBackoff = min(bootBackoff*2, 5*time.Minute)
				select {
				case <-ctx.Done():
					return
				case <-time.After(wait):
					continue
				}
			}
			// A scan can race Plex importing media. Retry this batch once;
			// further failures wait for new events or the normal schedule.
			if err != nil && !retried {
				retried = true
				select {
				case <-ctx.Done():
					return
				case <-time.After(30 * time.Second):
					continue
				}
			}
			retried = false
			var ok bool
			batch, ok = events.wait(ctx, deadline)
			if !ok {
				return
			}
		}

	}()
}

func (m *syncManager) status() map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state
	if state == "" {
		state = "idle"
	}
	connected := false
	if m.events != nil {
		m.events.mu.Lock()
		connected = m.events.connected
		m.events.mu.Unlock()
	}
	return map[string]any{"status": "sync_status", "websocket": connected, "state": state, "credits": m.credits, "lists": m.lists, "items": m.items}
}

type progressSource interface {
	PlaybackDetails(context.Context, media.Server, string) (media.PlaybackDetails, error)
	Timeline(context.Context, media.Server, string, string, int64, int64) error
}

func recoverPending(ctx context.Context, db *store.Store, api progressSource, scope string, srv media.Server) {
	recoverPendingWithGuard(ctx, db, api, scope, srv, nil, nil)
}

func recoverPendingWithGuard(ctx context.Context, db *store.Store, api progressSource, scope string, srv media.Server, guard *itemLocks, active func(progress.Record) bool) {
	records, err := db.PendingForScope(ctx, scope, srv.ClientIdentifier)
	if err != nil {
		return
	}
	for _, candidate := range records {
		if ctx.Err() != nil {
			return
		}
		func() {
			if guard != nil {
				release, err := guard.acquire(ctx, mediaKey{scope, srv.ClientIdentifier, candidate.Key})
				if err != nil {
					return
				}
				defer release()
			}
			if ctx.Err() != nil || (active != nil && active(candidate)) {
				return
			}
			// The record may have changed while another playback command ran.
			record, err := db.Pending(ctx, candidate.ID)
			if err != nil || record.Scope != scope || record.Server != srv.ClientIdentifier {
				return
			}
			if record.Conflict {
				return
			}
			remote, e := api.PlaybackDetails(ctx, srv, record.Key)
			if e != nil {
				return
			}
			current := progress.Snapshot{Offset: remote.ViewOffset, Count: remote.ViewCount, LastViewed: remote.LastViewedAt}
			if !current.Equal(record.Base) {
				if record.Attempted && record.MatchesOutcome(current) {
					finCtx, finCancel := context.WithTimeout(context.Background(), 15*time.Second)
					defer finCancel()
					_, _ = db.AckOrAdvanceWatchState(finCtx, record.ID, record.Seq, current, scope, srv.ClientIdentifier, record.Key, true)
					return
				}
				_ = db.Conflict(ctx, record.ID)
				return
			}
			markCtx, markCancel := context.WithTimeout(context.Background(), 15*time.Second)
			_ = db.MarkAttempted(markCtx, record.ID, record.Seq)
			markCancel()
			if e = api.Timeline(ctx, srv, record.Key, "stopped", record.Offset, record.Duration); e != nil {
				if ctx.Err() == nil {
					_ = db.Conflict(context.Background(), record.ID)
				}
				return
			}
			finCtx, finCancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer finCancel()
			snap := progress.LocalSnapshot(record, time.Now().Unix())
			if after, re := api.PlaybackDetails(finCtx, srv, record.Key); re == nil {
				observed := progress.Snapshot{Offset: after.ViewOffset, Count: after.ViewCount, LastViewed: after.LastViewedAt}
				if observed != (progress.Snapshot{}) || record.Offset == 0 {
					snap = observed
				}
			}
			_, _ = db.AckOrAdvanceWatchState(finCtx, record.ID, record.Seq, snap, scope, srv.ClientIdentifier, record.Key, true)
		}()
	}
}

func (m *syncManager) preferences(parent, ctx context.Context, dir string, req serviceRequest) map[string]any {
	fail := func(status string) map[string]any { return map[string]any{"status": status} }
	s, err := readSession(dir)
	if err != nil || s.Token == "" || s.Scope == "" || s.LastServer == "" {
		return fail("login")
	}
	selected, _, err := m.db.Selection(ctx, s.Scope, s.LastServer)
	if err != nil {
		return fail("storage_error")
	}
	raw, _ := json.Marshal([]any{s.Scope, s.LastServer, selected})
	revision := fmt.Sprintf("%x", sha256.Sum256(raw))
	name, sections, err := m.db.Libraries(ctx, s.Scope, s.LastServer)
	if errors.Is(err, store.ErrMissing) || (err == nil && name == "") {
		return fail("unavailable")
	}
	if err != nil {
		return fail("storage_error")
	}
	if req.Action == "sync_options" {
		return map[string]any{"status": "sync_options", "name": name, "revision": revision, "sections": sections, "selected": selected}
	}
	if len(req.Args) < 2 || req.Args[0] != revision {
		return fail("changed")
	}
	var next store.Selection
	switch req.Args[1] {
	case "all", "none":
		if len(req.Args) != 2 {
			return fail("invalid")
		}
		if req.Args[1] == "none" {
			next = store.Selection{}
		}
	case "selected":
		if len(req.Args) < 3 {
			return fail("invalid")
		}
		allowed := map[string]bool{}
		for _, section := range sections {
			allowed[section.Key] = true
		}
		for _, key := range req.Args[2:] {
			if !allowed[key] {
				return fail("changed")
			}
			delete(allowed, key)
			next = append(next, key)
		}
	default:
		return fail("invalid")
	}
	m.control.Lock()
	defer m.control.Unlock()
	latest, _, err := m.db.Selection(ctx, s.Scope, s.LastServer)
	if err != nil {
		return fail("storage_error")
	}
	if !reflect.DeepEqual(latest, selected) {
		return fail("changed")
	}
	m.stop()
	defer m.start(parent, s)
	if m.db.SetSelection(ctx, s.Scope, s.LastServer, next) != nil {
		return fail("storage_error")
	}
	return fail("ok")
}

func (m *syncManager) initialize(ctx context.Context, s session, v *view, switched bool) bool {
	_, configured, err := m.db.Selection(ctx, s.Scope, s.LastServer)
	if err != nil || configured {
		return err == nil
	}
	var initial store.Selection
	if switched {
		initial = store.Selection{}
		v.ChooseSync = true
	}
	return m.db.SetSelection(ctx, s.Scope, s.LastServer, initial) == nil
}
func (m *syncManager) ensure(parent, ctx context.Context, s session, v *view) {
	m.control.Lock()
	defer m.control.Unlock()
	if !m.initialize(ctx, s, v, false) {
		v.Status = "storage_error"
		return
	}
	m.start(parent, s)
}

func (m *syncManager) syncRequest(ctx context.Context, dir string) any {
	current, e := readSession(dir)
	if e != nil || current.Token == "" || current.Scope == "" || current.LastServer == "" {
		return view{Status: "invalid"}
	}
	selected, _, e := m.db.Selection(ctx, current.Scope, current.LastServer)
	if e != nil {
		return view{Status: "storage_error"}
	}
	if selected != nil && len(selected) == 0 {
		return map[string]string{"status": "sync_status", "state": "online"}
	}
	return m.status()
}

func (m *syncManager) wakeRetry(parent context.Context, dir string) {
	s, err := readSession(dir)
	if err != nil || s.Token == "" || s.Scope == "" || s.LastServer == "" {
		return
	}
	m.mu.Lock()
	ev := m.events
	state := m.state
	running := m.cancel != nil && m.scope == s.Scope && m.server == s.LastServer
	if running && state == "error" {
		m.state = "running"
		m.notifyReadyLocked()
	}
	m.mu.Unlock()
	if !running {
		m.start(parent, s)
		return
	}
	if state == "error" && ev != nil {
		ev.add(media.LibraryEvent{Section: ""})
	}
}

func (m *syncManager) readinessSnapshot(ctx context.Context, dir string) (map[string]any, chan struct{}) {
	s, err := readSession(dir)
	if err != nil || s.Token == "" || s.Scope == "" || s.LastServer == "" {
		return map[string]any{"status": "ready"}, nil
	}
	// Subscribe to readyChanged BEFORE reading SQLite InitialSyncProgress so a
	// concurrent section commit between the DB read and a subsequent wait never
	// misses the wakeup broadcast.
	m.mu.Lock()
	state := m.state
	pct := m.percent
	section := m.section
	items := m.items
	seq, ch := m.readyChanLocked()
	m.mu.Unlock()
	done, total, onlineOnly, err := m.db.InitialSyncProgress(ctx, s.Scope, s.LastServer)
	if err != nil {
		return map[string]any{"status": "storage_error"}, nil
	}
	if onlineOnly || total == 0 || done >= total {
		return map[string]any{"status": "ready"}, nil
	}
	if state == "error" {
		return map[string]any{
			"status": "prepare_error",
			"phase":  "initial_sync",
			"done":   done,
			"total":  total,
			"items":  items,
		}, nil
	}
	if secPct := (done * 100) / total; secPct > pct {
		pct = secPct
	}
	if pct > 99 {
		pct = 99
	}
	return map[string]any{
		"status":  "preparing",
		"phase":   "initial_sync",
		"percent": pct,
		"section": section,
		"done":    done,
		"total":   total,
		"items":   items,
		"seq":     fmt.Sprintf("sync:%d:%d:%d", seq, done, total),
	}, ch
}

func (m *syncManager) readiness(ctx context.Context, dir string) map[string]any {
	rep, _ := m.readinessSnapshot(ctx, dir)
	return rep
}

func (m *syncManager) readinessWait(ctx context.Context, dir string, args []string) map[string]any {
	rep, ch := m.readinessSnapshot(ctx, dir)
	if rep["status"] != "preparing" || ch == nil || len(args) < 2 || args[0] != "wait" || args[1] == "" || rep["seq"] != args[1] {
		return rep
	}
	timer := time.NewTimer(300 * time.Millisecond)
	select {
	case <-ch:
	case <-timer.C:
	case <-ctx.Done():
		timer.Stop()
		return rep
	}
	timer.Stop()
	if ctx.Err() != nil {
		return rep
	}
	next, _ := m.readinessSnapshot(ctx, dir)
	return next
}
