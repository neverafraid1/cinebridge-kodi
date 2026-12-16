package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
	"github.com/neverafraid1/cinebridge-kodi/internal/progress"
	"github.com/neverafraid1/cinebridge-kodi/internal/store"
	"github.com/neverafraid1/cinebridge-kodi/internal/syncer"
)

type syncManager struct {
	player        *player
	events        *notifications
	mu            sync.Mutex
	cancel        context.CancelFunc
	done          chan struct{}
	scope, server string
	db            *store.Store
	control       sync.Mutex
	progressMu    *itemLocks
	active        func(progress.Record) bool
	state         string
	credits       string
	lists, items  int
}

type cachedSession struct {
	mtime int64
	size  int64
	sess  session
}

var (
	sessionCacheMu sync.RWMutex
	sessionCache   = map[string]cachedSession{}
)

func invalidateSessionCache(path string) {
	sessionCacheMu.Lock()
	delete(sessionCache, path)
	sessionCacheMu.Unlock()
}

func readSession(dir string) (session, error) {
	path := filepath.Join(dir, "session.json")
	info, err := os.Stat(path)
	if err != nil {
		invalidateSessionCache(path)
		return session{}, err
	}
	mtime := info.ModTime().UnixNano()
	size := info.Size()
	sessionCacheMu.RLock()
	cached, ok := sessionCache[path]
	sessionCacheMu.RUnlock()
	if ok && cached.mtime == mtime && cached.size == size {
		return cached.sess, nil
	}
	var s session
	b, e := os.ReadFile(path)
	if e != nil {
		invalidateSessionCache(path)
		return s, e
	}
	if e = json.Unmarshal(b, &s); e != nil {
		invalidateSessionCache(path)
		return s, e
	}
	sessionCacheMu.Lock()
	if len(sessionCache) >= 16 {
		clear(sessionCache)
	}
	sessionCache[path] = cachedSession{mtime: mtime, size: size, sess: s}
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
	m.mu.Unlock()
	go func() {
		defer close(done)
		defer events.stop()
		api, err := openProvider(s)
		if err != nil {
			m.mu.Lock()
			m.state = "error"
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
			m.state = "running"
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
				stats, err = syncer.Refresh(ctx, api, m.db, s.Scope, srv, batch, func(v syncer.Stats) { m.mu.Lock(); m.lists, m.items = v.Lists, v.Items; m.mu.Unlock() })
			}
			if err == nil && (batch == nil || stats.Lists > 0) {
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
			if err != nil {
				m.state = "error"
			} else {
				m.state = "complete"
			}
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
				db.Conflict(ctx, record.ID)
				return
			}
			if e = api.Timeline(ctx, srv, record.Key, "stopped", record.Offset, record.Duration); e != nil {
				db.Conflict(context.Background(), record.ID)
				return
			}
			db.Ack(ctx, record.ID, record.Seq)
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
	if err == store.ErrMissing || err == nil && name == "" {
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

func (m *syncManager) syncRequest(parent, ctx context.Context, dir string, force bool) any {
	if force {
		m.control.Lock()
		defer m.control.Unlock()
	}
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
	if force {
		m.stop()
		err := m.db.ForceSync(ctx, current.Scope, current.LastServer)
		m.start(parent, current)
		if err != nil {
			return view{Status: "storage_error"}
		}
	}
	return m.status()
}
