package main

import (
	"context"
	"net"
	"sync"
	"time"
)

// A generation owns requests for one account/server. Switching cancels the
// old requests and drains them before any credentials or capabilities change.
type generation struct {
	ctx    context.Context
	cancel context.CancelFunc
	active sync.WaitGroup
}
type sessions struct {
	mu      sync.Mutex
	current *generation
	parent  context.Context
}

func (s *sessions) begin() *generation {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current == nil {
		c, cancel := context.WithCancel(s.parent)
		s.current = &generation{ctx: c, cancel: cancel}
	}
	s.current.active.Add(1)
	return s.current
}

// Caller must release its own registration before changing generations.
func (s *sessions) change(expected *generation, commit func() view) view {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current != expected {
		return view{Status: "changed"}
	}
	expected.cancel()
	expected.active.Wait()
	s.current = nil
	return commit()
}

type mediaKey struct{ scope, server, key string }
type waiter struct {
	token chan struct{}
	refs  int
}

// The map only contains in-flight items. Waiters can leave on socket close.
type itemLocks struct {
	mu      sync.Mutex
	entries map[mediaKey]*waiter
}

func (g *itemLocks) acquire(ctx context.Context, key mediaKey) (func(), error) {
	g.mu.Lock()
	if g.entries == nil {
		g.entries = make(map[mediaKey]*waiter)
	}
	w := g.entries[key]
	if w == nil {
		w = &waiter{token: make(chan struct{}, 1)}
		g.entries[key] = w
	}
	w.refs++
	g.mu.Unlock()
	drop := func() {
		g.mu.Lock()
		w.refs--
		if w.refs == 0 {
			delete(g.entries, key)
		}
		g.mu.Unlock()
	}
	select {
	case w.token <- struct{}{}:
		if ctx.Err() == nil {
			return func() { <-w.token; drop() }, nil
		}
		<-w.token
	case <-ctx.Done():
	}
	drop()
	return nil, ctx.Err()
}

// Keep headroom for the playback monitor, fast local SQLite reads, and
// interactive navigation while isolating background detail enrichment.
type limits struct {
	normal   chan struct{}
	local    chan struct{}
	enrich   chan struct{}
	playback chan struct{}
	events   chan struct{}
}

func newLimits() limits {
	return limits{
		normal:   make(chan struct{}, 4),
		local:    make(chan struct{}, 8),
		enrich:   make(chan struct{}, 2),
		playback: make(chan struct{}, 1),
		events:   make(chan struct{}, 1),
	}
}
func (l limits) poolFor(action string) chan struct{} {
	switch action {
	case "play_event":
		return l.events
	case "play_prepare":
		return l.playback
	case "detail_enrich", "avatar":
		return l.enrich
	case "detail_local", "shelf", "letters", "hub", "home_shelves", "collections", "genres", "sync_status", "ready_status":
		return l.local
	default:
		return l.normal
	}
}
func (l limits) admit(action string) func() {
	if action == "poster_mode" || action == "ready_status" || action == "play_abort" {
		return func() {}
	}
	pool := l.poolFor(action)
	select {
	case pool <- struct{}{}:
		return func() { <-pool }
	default:
		return nil
	}
}
func (l limits) admitWait(ctx context.Context, action string, wait time.Duration) func() {
	if release := l.admit(action); release != nil {
		return release
	}
	if wait <= 0 || action == "play_prepare" {
		return nil
	}
	pool := l.poolFor(action)
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case pool <- struct{}{}:
		return func() { <-pool }
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return nil
	}
}

// priorityGate makes background library sync, credit indexing, pruning, and
// poster disk caching yield cleanly to active video playback and foreground UI
// requests without polling loops.
type priorityGate struct {
	mu          sync.Mutex
	fgInFlight  int
	lastFgAt    time.Time
	playing     bool
	initialSync bool
	changed     chan struct{}
	grace       time.Duration
}

func newPriorityGate(grace time.Duration) *priorityGate {
	return &priorityGate{
		changed: make(chan struct{}),
		grace:   grace,
	}
}

func (g *priorityGate) notifyLocked() {
	close(g.changed)
	g.changed = make(chan struct{})
}

func isForegroundAction(action string) bool {
	switch action {
	case "poster_mode", "ready_status", "sync_status", "detail_enrich", "avatar", "serve", "play_abort":
		return false
	default:
		return true
	}
}

func (g *priorityGate) enterForeground() func() {
	if g == nil {
		return func() {}
	}
	g.mu.Lock()
	g.fgInFlight++
	g.notifyLocked()
	g.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			if g.fgInFlight > 0 {
				g.fgInFlight--
			}
			g.lastFgAt = time.Now()
			g.notifyLocked()
			g.mu.Unlock()
		})
	}
}

func (g *priorityGate) setPlaying(active bool) {
	if g == nil {
		return
	}
	g.mu.Lock()
	if g.playing != active {
		g.playing = active
		g.notifyLocked()
	}
	g.mu.Unlock()
}

func (g *priorityGate) setInitialSync(active bool) {
	if g == nil {
		return
	}
	g.mu.Lock()
	if g.initialSync != active {
		g.initialSync = active
		g.notifyLocked()
	}
	g.mu.Unlock()
}

func (g *priorityGate) waitBackground(ctx context.Context) error {
	if g == nil {
		return ctx.Err()
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		g.mu.Lock()
		if g.initialSync {
			g.mu.Unlock()
			return nil
		}
		busy := g.playing || g.fgInFlight > 0
		var waitGrace time.Duration
		if !busy && !g.lastFgAt.IsZero() && g.grace > 0 {
			if elapsed := time.Since(g.lastFgAt); elapsed < g.grace {
				waitGrace = g.grace - elapsed
			}
		}
		ch := g.changed
		g.mu.Unlock()

		if !busy && waitGrace <= 0 {
			return nil
		}
		if busy {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ch:
			}
			continue
		}
		timer := time.NewTimer(waitGrace)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-ch:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// Apply backpressure before net/http spawns a connection handler.
type cappedListener struct {
	net.Listener
	slots chan struct{}
	done  chan struct{}
	once  sync.Once
}
type cappedConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *cappedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}
func (l *cappedListener) Accept() (net.Conn, error) {
	select {
	case l.slots <- struct{}{}:
	case <-l.done:
		return nil, net.ErrClosed
	}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.slots
		return nil, err
	}
	return &cappedConn{Conn: c, release: func() { <-l.slots }}, nil
}
func (l *cappedListener) busy() bool {
	return len(l.slots) >= cap(l.slots)-6
}
func (l *cappedListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return l.Listener.Close()
}
