package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
	"github.com/neverafraid1/cinebridge-kodi/internal/progress"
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
		func() ([]media.Server, error) {
			t.Error("foreground fetch called during SWR")
			return nil, media.ErrUnavailable
		},
		func(context.Context) ([]media.Server, error) {
			close(started)
			<-release
			defer close(done)
			return updated, nil
		},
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
		func() ([]media.Server, error) {
			t.Error("unexpected foreground fetch")
			return nil, media.ErrUnavailable
		},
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

func TestConcurrentSaveCreditsAsyncAndDecoratePageRaceAndNoLoopbackLeak(t *testing.T) {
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

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(iter int) {
			defer wg.Done()
			rk := fmt.Sprintf("m-%d", iter)
			full := media.Item{
				RatingKey: rk,
				Type:      "movie",
				UpdatedAt: 100,
				Role:      []media.Person{{Tag: "Actor A", TagKey: "pa", Thumb: "/library/people/1/thumb/1"}},
				Director:  []media.Person{{Tag: "Director B", TagKey: "pb", Thumb: "/library/people/2/thumb/2"}},
			}
			p.saveCreditsAsync("scope", "srv", full)
			var uiItem media.Item
			uiItem.RatingKey = rk
			uiItem.Type = "movie"
			uiItem.MergeCredits(&full)
			pg := media.Page{Items: []media.Item{uiItem}}
			p.decoratePage(ctx, "scope", &proxyFake{}, media.Server{ClientIdentifier: "srv"}, &pg)
		}(i)
	}
	wg.Wait()
	p.waitProgressSync()

	check := []media.Item{{RatingKey: "m-0", Type: "movie"}}
	if err := db.AttachCredits(ctx, "scope", "srv", check); err != nil {
		t.Fatal(err)
	}
	if len(check[0].Role) != 1 || strings.HasPrefix(check[0].Role[0].Thumb, "http://127.0.0.1:") || check[0].Role[0].Thumb != "/library/people/1/thumb/1" {
		t.Fatalf("persisted credits corrupted with loopback URL or missing: %+v", check[0].Role)
	}
}

type longSeasonOnlineFake struct {
	library
	episodes []media.Item
}

func (f *longSeasonOnlineFake) Page(_ context.Context, _ media.Server, q media.Query) (media.Page, error) {
	end := min(len(f.episodes), q.Start+q.Size)
	items := f.episodes[q.Start:end]
	next := 0
	if end < len(f.episodes) {
		next = end
	}
	total := len(f.episodes)
	return media.Page{Items: items, Start: q.Start, Size: q.Size, Next: next, Total: &total}, nil
}

func TestOnlineLongSeasonFocusedPageLocatesLateEpisode(t *testing.T) {
	eps := make([]media.Item, 80)
	for i := range eps {
		vc := 0
		if i < 60 {
			vc = 1
		}
		eps[i] = media.Item{
			RatingKey: fmt.Sprintf("ep-%d", i+1),
			Type:      "episode",
			ViewCount: vc,
		}
	}
	fake := &longSeasonOnlineFake{episodes: eps}
	// 1. "auto" focus skips 60 watched episodes across pages 0 & 1 and lands on page 2 (ep-61)!
	pg, err := fetchOnlineFocusedPage(context.Background(), fake, media.Server{}, media.Query{
		Kind: "episode", Key: "s1", Start: 0, Size: 30, FocusKey: "auto",
	})
	if err != nil || pg.FocusKey != "ep-61" || pg.Start != 60 {
		t.Fatalf("expected auto focus on ep-61 (start=60), got start=%d focus=%q err=%v", pg.Start, pg.FocusKey, err)
	}
	// 2. Explicit target episode "ep-75" also locates page 2!
	pg2, err := fetchOnlineFocusedPage(context.Background(), fake, media.Server{}, media.Query{
		Kind: "episode", Key: "s1", Start: 0, Size: 30, FocusKey: "ep-75",
	})
	if err != nil || pg2.FocusKey != "ep-75" || pg2.Start != 60 {
		t.Fatalf("expected explicit focus on ep-75 (start=60), got start=%d focus=%q err=%v", pg2.Start, pg2.FocusKey, err)
	}
}

func TestAtomicProgressIdempotentRetryAndPriorityGateYieldsToPlaybackAndForeground(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Seed a movie so QueueAndUpdateWatchState updates both outbox and catalogue item_meta/items.
	list := store.List{Scope: "sc", Server: "srv", Section: "1", Kind: "movie", Key: "1"}
	scan, err := db.Begin(ctx, list)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Append(ctx, scan, []media.Item{{
		RatingKey: "m1", Type: "movie", Title: "星际穿越", Duration: 100000,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := db.Finish(ctx, scan); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishSection(ctx, "sc", "srv", "1", "mk1", []store.ListKey{{Kind: "movie", Key: "1"}}, 100); err != nil {
		t.Fatal(err)
	}

	// 1. Same-sequence retry on Queue / QueueAndUpdateWatchState MUST be idempotent (never sql.ErrNoRows!).
	rec := progress.Record{
		ID: "sess1", Scope: "sc", Server: "srv", Key: "m1",
		State: "paused", Seq: 5, Offset: 42000, Duration: 100000,
		Base: progress.Snapshot{Offset: 1000, Count: 0, LastViewed: 10},
	}
	p1, err := db.QueueAndUpdateWatchState(ctx, rec, false, 200)
	if err != nil {
		t.Fatalf("first Queue failed: %v", err)
	}
	if err := db.MarkAttempted(ctx, "sess1", 5); err != nil {
		t.Fatal(err)
	}
	// Retry same seq=5 with updateCatalog=true (simulating retry after transient contention):
	p2, err := db.QueueAndUpdateWatchState(ctx, rec, true, 200)
	if err != nil {
		t.Fatalf("same-seq retry failed with %v (expected idempotent success)", err)
	}
	if p2.Base != p1.Base || !p2.Attempted {
		t.Fatalf("expected preserved baseline & attempted flag on same-seq retry: got %+v vs %+v", p2, p1)
	}
	item, err := db.Item(ctx, "sc", "srv", "m1")
	if err != nil || item.ViewOffset != 42000 {
		t.Fatalf("expected atomic catalogue ViewOffset=42000, got offset=%d err=%v", item.ViewOffset, err)
	}

	// 2. Enrich pool isolation: filling detail_enrich / avatar slots MUST NOT block hub/shelf/home/page/play_event.
	lim := newLimits()
	rEnrich1 := lim.admit("detail_enrich")
	rEnrich2 := lim.admit("avatar")
	if rEnrich1 == nil || rEnrich2 == nil || lim.admit("detail_enrich") != nil {
		t.Fatal("expected enrich pool capacity 2")
	}
	defer rEnrich1()
	defer rEnrich2()
	for _, act := range []string{"hub", "shelf", "detail_local", "home_shelves", "page", "home", "play_prepare", "play_event"} {
		rel := lim.admit(act)
		if rel == nil {
			t.Fatalf("background enrich pool starved foreground action %q", act)
		}
		rel()
	}

	// 3. priorityGate: yields during active playback & foreground UI requests, unthrottled during initialSync.
	gate := newPriorityGate(40 * time.Millisecond)
	db.SetBackgroundYield(gate.waitBackground)

	gate.setPlaying(true)
	gate.setInitialSync(true)
	// During initialSync, background writes do not block even if playing/fg flags are set.
	if err := db.YieldBackground(ctx); err != nil {
		t.Fatalf("initialSync should not block: %v", err)
	}
	gate.setInitialSync(false)

	bgDone := make(chan error, 1)
	go func() {
		bgDone <- db.YieldBackground(ctx)
	}()
	select {
	case err := <-bgDone:
		t.Fatalf("background task did not yield during active playback: %v", err)
	case <-time.After(35 * time.Millisecond):
	}

	// Hold foreground request while stopping playback -> background still yields until foreground + grace complete!
	leaveFg := gate.enterForeground()
	gate.setPlaying(false)
	select {
	case err := <-bgDone:
		t.Fatalf("background task resumed while foreground request was still in flight: %v", err)
	case <-time.After(25 * time.Millisecond):
	}
	leaveFg()

	select {
	case err := <-bgDone:
		if err != nil {
			t.Fatalf("expected clean resume after foreground grace, got %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("background task did not wake after foreground grace window")
	}

	// 4. PruneCredits fast read-only preflight (no orphans -> no error, and cleans orphans when list shrinks).
	if err := db.SaveCredits(ctx, "sc", "srv", []media.Item{
		{RatingKey: "m1", Type: "movie", UpdatedAt: 1, Director: []media.Person{{Tag: "诺兰", TagKey: "n1"}}},
		{RatingKey: "orphan-99", Type: "movie", UpdatedAt: 1, Director: []media.Person{{Tag: "幽灵导演", TagKey: "g1"}}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.PruneCredits(ctx, "sc", "srv"); err != nil {
		t.Fatal(err)
	}
	// Second call hits 0-orphan read-only preflight fast path.
	if err := db.PruneCredits(ctx, "sc", "srv"); err != nil {
		t.Fatal(err)
	}
	hits, err := db.SearchPeople(ctx, "sc", "srv", "幽灵导演", 5)
	if err != nil || len(hits) != 0 {
		t.Fatalf("expected orphan credit pruned, got hits=%+v err=%v", hits, err)
	}
}
