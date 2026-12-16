package main

import (
	"context"
	"testing"
	"time"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
)

func TestGenerationDrainsAndRejectsStaleCommit(t *testing.T) {
	s := sessions{parent: context.Background()}
	first := s.begin()
	other := s.begin()
	if first != other {
		t.Fatal("generation not shared")
	}
	other.active.Done()
	drained := make(chan struct{})
	go func() {
		<-first.ctx.Done()
		close(drained)
		first.active.Done()
	}()
	got := s.change(first, func() view {
		select {
		case <-drained:
		default:
			t.Fatal("old session still active")
		}
		return view{Status: "login"}
	})
	if got.Status != "login" {
		t.Fatal(got)
	}
	next := s.begin()
	defer next.active.Done()
	if next.ctx.Err() != nil || s.change(first, func() view { panic("stale commit") }).Status != "changed" {
		t.Fatal("stale switch accepted")
	}
}

func TestMediaLockCancellationAndIsolation(t *testing.T) {
	var locks itemLocks
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	a := mediaKey{"a", "server", "1"}
	done, e := locks.acquire(ctx, a)
	if e != nil {
		t.Fatal(e)
	}
	for _, key := range []mediaKey{{"b", "server", "1"}, {"a", "second", "1"}, {"a", "server", "2"}} {
		release, e := locks.acquire(ctx, key)
		if e != nil {
			t.Fatal(e)
		}
		release()
	}
	wait, stop := context.WithTimeout(ctx, 10*time.Millisecond)
	defer stop()
	if _, e := locks.acquire(wait, a); e != context.DeadlineExceeded {
		t.Fatal("same item ran concurrently", e)
	}
	done()
	if len(locks.entries) != 0 {
		t.Fatal("leaked item lock")
	}
}

func TestSlowDiscoveryRefreshDoesNotBlockCachedBrowse(t *testing.T) {
	var cache discovery
	ctx := context.Background()
	rows := []media.Server{{ClientIdentifier: "s"}}
	cache.load(ctx, "a", false, func() ([]media.Server, error) { return rows, nil })
	started, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		cache.load(ctx, "a", true, func() ([]media.Server, error) { close(started); <-release; return rows, nil })
	}()
	<-started
	hit := make(chan bool, 1)
	go func() {
		got, err := cache.load(ctx, "a", false, func() ([]media.Server, error) { return nil, media.ErrUnavailable })
		hit <- err == nil && len(got) == 1
	}()
	select {
	case ok := <-hit:
		if !ok {
			t.Error("cache miss")
		}
	case <-time.After(time.Second):
		t.Error("cached read blocked")
	}
	cache.clear()
	close(release)
	<-finished
	if len(cache.servers) != 0 {
		t.Fatal("late response repopulated cache")
	}
}

func TestAdmissionReservesPlayback(t *testing.T) {
	l := newLimits()
	for range 4 {
		release := l.admit("page")
		if release == nil {
			t.Fatal("early refusal")
		}
		defer release()
	}
	for range 10000 {
		if l.admit("home") != nil {
			t.Fatal("unbounded admission")
		}
	}
	for _, name := range []string{"play_prepare", "play_event"} {
		release := l.admit(name)
		if release == nil {
			t.Fatal("playback starved")
		}
		defer release()
	}
	if l.admit("play_prepare") != nil {
		t.Fatal("playback limit")
	}
}

func TestDelayedStopCannotRevokeNextEpisode(t *testing.T) {
	p, err := newPlayer(nil, "")
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	add := func(key string) string {
		id, _, e := p.add(context.Background(), &proxyFake{}, media.Server{}, "", key, "scope", media.PlaybackDetails{}, nil)
		if e != nil {
			t.Fatal(e)
		}
		return id
	}
	first := add("1")
	next := add("2")
	if p.get(first) != nil || p.eventTarget(first) == nil {
		t.Fatal("wrong permissions for retired stream")
	}
	p.end(first)
	if p.get(next) == nil || p.eventTarget(first) != nil {
		t.Fatal("wrong session ended")
	}
}

func TestMergeLibraryBurst(t *testing.T) {
	n := notifications{wake: make(chan struct{}, 1)}
	for i := range 10000 {
		n.add(media.LibraryEvent{Section: "1", Deleted: i == 0})
	}
	n.add(media.LibraryEvent{Section: "2"})
	if len(n.wake) != 1 {
		t.Fatal("too many wakeups")
	}
	batch := n.take()
	if len(batch) != 2 || !batch["1"] || batch["2"] || len(n.wake) != 0 {
		t.Fatal("lost deletion", batch)
	}
}
