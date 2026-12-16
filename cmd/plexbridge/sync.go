package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/neverafraid1/plexbridge-kodi/internal/plex"
	"github.com/neverafraid1/plexbridge-kodi/internal/progress"
	"github.com/neverafraid1/plexbridge-kodi/internal/store"
	"github.com/neverafraid1/plexbridge-kodi/internal/syncer"
)

type syncManager struct {
	mu            sync.Mutex
	cancel        context.CancelFunc
	done          chan struct{}
	scope, server string
	db            *store.Store
	progressMu    *sync.Mutex
	active        func(progress.Record) bool
	state         string
	lists, items  int
}

func readSession(dir string) (session, error) {
	var s session
	b, e := os.ReadFile(filepath.Join(dir, "session.json"))
	if e != nil {
		return s, e
	}
	e = json.Unmarshal(b, &s)
	return s, e
}
func (m *syncManager) stop() {
	m.mu.Lock()
	cancel, done := m.cancel, m.done
	m.cancel = nil
	m.done = nil
	m.scope = ""
	m.server = ""
	m.state = "idle"
	m.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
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
	m.cancel = cancel
	m.done = done
	m.scope = s.Scope
	m.server = s.LastServer
	m.state = "running"
	m.lists, m.items = 0, 0
	m.mu.Unlock()
	go func() {
		defer close(done)
		api := plex.NewAPI(s.ClientID)
		for ctx.Err() == nil {
			m.mu.Lock()
			m.state = "running"
			m.mu.Unlock()
			servers, err := api.Servers(ctx, s.Token)
			stats := syncer.Stats{}
			found := false
			if err == nil {
				for _, srv := range servers {
					if srv.ClientIdentifier == s.LastServer {
						found = true
						recoverPendingWithGuard(ctx, m.db, api, s.Scope, srv, m.progressMu, m.active)
						stats, err = syncer.RunProgress(ctx, api, m.db, s.Scope, srv, func(v syncer.Stats) { m.mu.Lock(); m.lists, m.items = v.Lists, v.Items; m.mu.Unlock() })
						break
					}
				}
			}
			m.mu.Lock()
			m.lists, m.items = stats.Lists, stats.Items
			if err != nil || !found {
				m.state = "error"
			} else {
				m.state = "complete"
			}
			m.mu.Unlock()
			timer := time.NewTimer(15 * time.Minute)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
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
	return map[string]any{"status": "sync_status", "state": state, "lists": m.lists, "items": m.items}
}

type progressSource interface {
	PlaybackDetails(context.Context, plex.Server, string) (plex.PlaybackDetails, error)
	Timeline(context.Context, plex.Server, string, string, int64, int64) error
}

func recoverPending(ctx context.Context, db *store.Store, api progressSource, scope string, srv plex.Server) {
	recoverPendingWithGuard(ctx, db, api, scope, srv, nil, nil)
}

func recoverPendingWithGuard(ctx context.Context, db *store.Store, api progressSource, scope string, srv plex.Server, guard *sync.Mutex, active func(progress.Record) bool) {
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
				guard.Lock()
				defer guard.Unlock()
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
