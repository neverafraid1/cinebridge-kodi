package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
	"github.com/neverafraid1/cinebridge-kodi/internal/store"
)

func TestDiscoveryIsolation(t *testing.T) {
	var c discovery
	calls := 0
	load := func(scope string, force bool) int {
		rows, e := c.load(context.Background(), scope, force, func() ([]media.Server, error) { calls++; return []media.Server{{ClientIdentifier: scope}}, nil })
		if e != nil || rows[0].ClientIdentifier != scope {
			t.Fatal("wrong account")
		}
		return calls
	}
	if load("a", false) != 1 || load("a", false) != 1 || load("b", false) != 2 || load("b", true) != 3 {
		t.Fatal("unexpected discovery reuse")
	}
	c.until = time.Now().Add(-time.Second)
	if load("b", false) != 4 {
		t.Fatal("expired discovery reused")
	}
	c.clear()
	if load("b", false) != 5 {
		t.Fatal("discovery survived logout")
	}
}

func TestDiscoveryStaleWhileRevalidate(t *testing.T) {
	var c discovery
	ctx := context.Background()
	initial := []media.Server{{ClientIdentifier: "s1", Name: "v1"}}
	updated := []media.Server{{ClientIdentifier: "s1", Name: "v2"}}
	rows, err := c.loadWithRefresh(ctx, "acct", false, func() ([]media.Server, error) { return initial, nil }, nil)
	if err != nil || len(rows) != 1 || rows[0].Name != "v1" {
		t.Fatal(rows, err)
	}
	// Expire soft TTL only; hard TTL still valid -> must return v1 immediately and refresh in background.
	c.mu.Lock()
	c.softUntil = time.Now().Add(-time.Second)
	c.mu.Unlock()
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	rows, err = c.loadWithRefresh(ctx, "acct", false,
		func() ([]media.Server, error) { t.Error("foreground fetch called during SWR"); return nil, media.ErrUnavailable },
		func(context.Context) ([]media.Server, error) { close(started); <-release; defer close(done); return updated, nil },
	)
	if err != nil || len(rows) != 1 || rows[0].Name != "v1" {
		t.Fatal("stale read did not return cached value immediately:", rows, err)
	}
	<-started
	close(release)
	<-done
	// Wait briefly for goroutine to commit new cache value.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		rows, err = c.loadWithRefresh(ctx, "acct", false, func() ([]media.Server, error) { return nil, media.ErrUnavailable }, nil)
		if err == nil && len(rows) == 1 && rows[0].Name == "v2" {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("background SWR did not update cached servers")
}

func TestRecoverDamagedSession(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.json")
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if browse(ctx, dir, "home", nil).Status != "corrupt_session" || browse(ctx, dir, "reset_session", nil).Status != "login" {
		t.Fatal("recovery failed")
	}
	s, e := readSession(dir)
	if e != nil || s.ClientID == "" || s.Token != "" {
		t.Fatal("bad recovery")
	}
	s.Token = "test"
	s.Scope = "other"
	if err := save(path, s); err != nil {
		t.Fatal(err)
	}
	browse(ctx, dir, "reset_session", nil)
	if got, e := readSession(dir); e != nil || got != s {
		t.Fatal("stale reset erased a valid login")
	}
}

func TestDecoratePagePreservesSharedEpisodeCastAvatars(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p, err := newPlayer(db, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()

	actor := media.Person{Tag: "Actor One", TagKey: "p1", Thumb: "/library/people/1/thumb/1"}
	if err := db.SaveCredits(ctx, "scope", "srv", []media.Item{
		{Type: "episode", RatingKey: "e1", GrandparentRatingKey: "s1", UpdatedAt: 1, Role: []media.Person{actor}},
		{Type: "episode", RatingKey: "e2", GrandparentRatingKey: "s1", UpdatedAt: 1, Role: []media.Person{actor}},
	}); err != nil {
		t.Fatal(err)
	}
	page := media.Page{Items: []media.Item{
		{Type: "episode", RatingKey: "e1", GrandparentRatingKey: "s1"},
		{Type: "episode", RatingKey: "e2", GrandparentRatingKey: "s1"},
	}}
	if err := db.AttachCredits(ctx, "scope", "srv", page.Items); err != nil {
		t.Fatal(err)
	}
	p.decoratePage(ctx, "scope", &proxyFake{}, media.Server{ClientIdentifier: "srv"}, &page)
	for i, it := range page.Items {
		if len(it.Role) != 1 || it.Role[0].Thumb == "" {
			t.Fatalf("episode %d cast thumb wiped: %+v", i, it.Role)
		}
	}
}

func TestImageEviction(t *testing.T) {
	p, e := newPlayer(nil, "")
	if e != nil {
		t.Fatal(e)
	}
	defer p.close()
	image := func(i int) string {
		return p.image("scope", &proxyFake{}, media.Server{ClientIdentifier: "s"}, fmt.Sprintf("/library/metadata/%d/thumb/1", i))
	}
	first, second := image(1), image(2)
	for i := 3; i <= 20000; i++ {
		image(i)
	}
	if image(1) != first || image(20001) == "" || image(1) != first {
		t.Fatal("unexpected image eviction")
	}
	if _, exists := p.images[second[len(second)-32:]]; exists || image(2) != second {
		t.Fatal("old entry retained or ID changed")
	}
	if len(p.images) != 20000 || p.order.Len() != 20000 {
		t.Fatal("unbounded image cache")
	}
}

func TestDiscoverySWRTransientBackoffAndUnauthorizedClear(t *testing.T) {
	c := discovery{parent: context.Background()}
	initial := []media.Server{{ClientIdentifier: "s1", Name: "v1"}}
	if _, err := c.loadWithRefresh(context.Background(), "acct", false, func() ([]media.Server, error) { return initial, nil }, nil); err != nil {
		t.Fatal(err)
	}
	// Expire soft TTL -> transient bgFetch failure should set backoff and avoid request storms.
	c.mu.Lock()
	c.softUntil = time.Now().Add(-time.Second)
	c.mu.Unlock()
	calls := 0
	done := make(chan struct{})
	rows, err := c.loadWithRefresh(context.Background(), "acct", false,
		func() ([]media.Server, error) { t.Error("unexpected foreground fetch"); return nil, media.ErrUnavailable },
		func(context.Context) ([]media.Server, error) {
			calls++
			defer close(done)
			return nil, media.ErrUnavailable
		},
	)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	<-done
	// Wait for bgFetch goroutine to commit backoff softUntil in future.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		ready := c.bgCancel == nil && time.Now().Before(c.softUntil)
		c.mu.Unlock()
		if ready {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Second read during backoff must NOT spawn another bgFetch.
	_, err = c.loadWithRefresh(context.Background(), "acct", false,
		func() ([]media.Server, error) { return nil, media.ErrUnavailable },
		func(context.Context) ([]media.Server, error) { calls++; return nil, media.ErrUnavailable },
	)
	if err != nil || calls != 1 {
		t.Fatalf("expected backoff to suppress second bgFetch: calls=%d err=%v", calls, err)
	}
	// ErrUnauthorized in bgFetch must clear cached servers.
	c.mu.Lock()
	c.softUntil = time.Now().Add(-time.Second)
	c.mu.Unlock()
	done401 := make(chan struct{})
	_, _ = c.loadWithRefresh(context.Background(), "acct", false,
		func() ([]media.Server, error) { return nil, media.ErrUnavailable },
		func(context.Context) ([]media.Server, error) { defer close(done401); return nil, media.ErrUnauthorized },
	)
	<-done401
	deadline = time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		cleared := c.bgCancel == nil && c.scope == "" && len(c.servers) == 0
		c.mu.Unlock()
		if cleared {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("ErrUnauthorized during bgFetch did not clear discovery cache")
}

func TestProviderPoolReusesAndResets(t *testing.T) {
	resetProviders()
	defer resetProviders()
	p1, err := openProvider(session{Provider: "plex", ClientID: "cid-1"})
	if err != nil {
		t.Fatal(err)
	}
	p2, err := openProvider(session{Provider: "plex", ClientID: "cid-1"})
	if err != nil {
		t.Fatal(err)
	}
	if p1 != p2 {
		t.Fatal("expected pooled provider reuse for identical (kind, clientID)")
	}
	resetProviders()
	p3, err := openProvider(session{Provider: "plex", ClientID: "cid-1"})
	if err != nil {
		t.Fatal(err)
	}
	if p3 == p1 {
		t.Fatal("expected resetProviders() to evict cached provider")
	}
}
