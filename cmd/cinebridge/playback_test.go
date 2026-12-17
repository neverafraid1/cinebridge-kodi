package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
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

type proxyFake struct {
	called      int
	gotRange    string
	gotUA       string
	redirectURL string
	redirectSt  int
}

func (f *proxyFake) OpenPart(_ context.Context, _ media.Server, _ string, _ string, r, ua string) (*http.Response, error) {
	f.called++
	f.gotRange = r
	f.gotUA = ua
	if f.redirectURL != "" {
		code := f.redirectSt
		if code == 0 {
			code = http.StatusFound
		}
		return &http.Response{
			StatusCode: code,
			Header:     http.Header{"Location": []string{f.redirectURL}},
			Body:       http.NoBody,
		}, nil
	}
	return &http.Response{StatusCode: 206, Header: http.Header{"Content-Range": []string{"bytes 1-3/10"}}, Body: io.NopCloser(strings.NewReader("abc"))}, nil
}
func (f *proxyFake) OpenImage(context.Context, media.Server, string, string) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"image/png"}}, Body: io.NopCloser(strings.NewReader("image"))}, nil
}
func (f *proxyFake) ValidImagePath(p string) bool {
	return strings.HasPrefix(p, "/") || strings.HasPrefix(p, "https://")
}
func (f *proxyFake) OpenSubtitle(context.Context, media.Server, string, string) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("subtitle"))}, nil
}
func (f *proxyFake) PlaybackDetails(context.Context, media.Server, string) (media.PlaybackDetails, error) {
	return media.PlaybackDetails{}, nil
}
func (f *proxyFake) Timeline(context.Context, media.Server, string, string, int64, int64) error {
	return nil
}
func TestLocalPlaybackCapabilities(t *testing.T) {
	db, e := store.Open(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	p, e := newPlayer(db, "")
	if e != nil {
		t.Fatal(e)
	}
	defer p.close()
	source := &proxyFake{}
	srv := media.Server{ClientIdentifier: "id", AccessToken: "secret"}
	id, stream, e := p.add(context.Background(), source, srv, "/library/parts/1/2/a.mkv", "5", "scope", media.PlaybackDetails{Duration: 1000}, []media.Subtitle{{Path: "/library/streams/3", Extension: "srt", Language: "eng"}})
	if e != nil {
		t.Fatal(e)
	}
	req, _ := http.NewRequest("GET", stream, nil)
	req.Header.Set("Range", "bytes=1-3")
	res, e := http.DefaultClient.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 206 || string(body) != "abc" || source.gotRange != "bytes=1-3" {
		t.Fatal(res.Status, string(body), source.gotRange)
	}
	subtitle := "http://" + p.listener.Addr().String() + "/subtitle/" + id + "/0.eng.srt"
	res, e = http.Get(subtitle)
	if e != nil || res.StatusCode != 200 {
		t.Fatal(res, e)
	}
	res.Body.Close()
	art := p.image("scope", source, srv, "/library/metadata/5/thumb/12")
	res, e = http.Get(art)
	if e != nil || res.StatusCode != 200 {
		t.Fatal(res, e)
	}
	res.Body.Close()
	p.clear()
	p.clearImages()
	for _, url := range []string{stream, subtitle, art} {
		res, e = http.Get(url)
		if e != nil || res.StatusCode != 404 {
			t.Fatal(res, e)
		}
		res.Body.Close()
	}
	if source.called != 1 {
		t.Fatal("cleared capability reached backend")
	}
}

func TestLocalPosterIndependentOfPort(t *testing.T) {
	dir := t.TempDir()
	p, err := newPlayer(nil, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	srv := media.Server{ClientIdentifier: "server"}
	path := "/library/metadata/5/thumb/12"
	id := imageID("a", "server", path)
	if id == "" || id == imageID("b", "server", path) || id == imageID("a", "other", path) || id == imageID("a", "server", path+"3") {
		t.Fatal("poster key isolation")
	}
	if _, err = p.posters.Begin(context.Background(), "a", "server", nil); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(p.posters.Path("a", "server", id), []byte("local"), 0600); err != nil {
		t.Fatal(err)
	}
	// Hold the old port open to exercise fallback.
	q, err := newPlayer(nil, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer q.close()
	if q.listener.Addr().String() == p.listener.Addr().String() {
		t.Fatal("same port")
	}
	for scope, want := range map[string]string{"a": "local", "b": "image"} {
		url := q.image(scope, &proxyFake{}, srv, path)
		res, err := http.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || string(body) != want {
			t.Fatal(scope, string(body), err)
		}
	}
	// Untrusted /...*.jpg|.png strings not in p.posters MUST be wiped to "", never passed through as local paths!
	untrusted := filepath.Join(dir, "untrusted.jpg")
	if err := os.WriteFile(untrusted, []byte("nope"), 0600); err != nil {
		t.Fatal(err)
	}
	prov, _ := openProvider(session{Provider: media.ProviderPlex})
	pg := media.Page{Items: []media.Item{
		{Type: "movie", RatingKey: "1", Thumb: untrusted, ClearLogo: "/tmp/evil.png"},
		{Type: "collection", RatingKey: "2", Thumb: "/library/collections/12/composite/999?width=400&height=600"},
	}}
	q.decoratePage(context.Background(), "a", prov, srv, &pg)
	if pg.Items[0].Thumb != "" || pg.Items[0].ClearLogo != "" {
		t.Fatalf("untrusted local-looking paths leaked through decoratePage: %+v", pg.Items[0])
	}
	if !strings.HasPrefix(pg.Items[1].Thumb, "http://127.0.0.1:") {
		t.Fatalf("collection composite cover rejected by decoratePage: %+v", pg.Items[1])
	}
}

func TestStoppedEventReleasesSession(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := session{Scope: "account", ClientID: "client", Token: "test", LastServer: "srv"}
	if err := save(filepath.Join(dir, "session.json"), s); err != nil {
		t.Fatal(err)
	}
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
	id, streamURL, err := p.add(ctx, &proxyFake{}, media.Server{ClientIdentifier: s.LastServer}, "", "1", s.Scope, media.PlaybackDetails{Duration: 100}, nil)
	if err != nil {
		t.Fatal(err)
	}
	res := p.command(ctx, dir, serviceRequest{Action: "play_event", Args: []string{id, "stopped", "20", "1"}}).(map[string]any)
	if res["status"] != "ok" || p.get(id) != nil {
		t.Fatal(res)
	}
	httpRes, err := http.Get(streamURL)
	if err != nil {
		t.Fatal(err)
	}
	httpRes.Body.Close()
	if httpRes.StatusCode != http.StatusNotFound {
		t.Fatalf("stopped stream should be 404, got %d", httpRes.StatusCode)
	}
	// Duplicate terminal retry with same sequence must return ok idempotently.
	dup := p.command(ctx, dir, serviceRequest{Action: "play_event", Args: []string{id, "stopped", "20", "1"}}).(map[string]any)
	if dup["status"] != "ok" {
		t.Fatalf("expected idempotent ok on duplicate stopped, got %v", dup)
	}
	// Any subsequent non-matching event on a stopped session must be rejected.
	late := p.command(ctx, dir, serviceRequest{Action: "play_event", Args: []string{id, "playing", "30", "2"}}).(map[string]any)
	if late["status"] != "invalid" {
		t.Fatalf("expected invalid on post-stop heartbeat, got %v", late)
	}
	p.waitProgressSync()
	if _, err = db.Pending(ctx, id); err != store.ErrMissing {
		t.Fatal(err)
	}
}

func TestSyncPreferencesReadStoredSections(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := session{Scope: "a", ClientID: "c", Token: "test", LastServer: "srv"}
	if err := save(filepath.Join(dir, "session.json"), s); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.SaveLibraries(ctx, s.Scope, s.LastServer, "local", []media.Section{{Key: "1", Type: "movie"}}); err != nil {
		t.Fatal(err)
	}
	m := syncManager{db: db}
	opts := m.preferences(ctx, ctx, dir, serviceRequest{Action: "sync_options"})
	if opts["status"] != "sync_options" || opts["name"] != "local" {
		t.Fatal(opts)
	}
	if err = db.SaveLibraries(ctx, s.Scope, s.LastServer, "local", []media.Section{}); err != nil {
		t.Fatal(err)
	}
	res := m.preferences(ctx, ctx, dir, serviceRequest{Action: "sync_save", Args: []string{opts["revision"].(string), "selected", "1"}})
	if res["status"] != "changed" {
		t.Fatal(res)
	}
}

func TestDirectRedirectBypassesProxyAndCachesSessionBurst(t *testing.T) {
	var cdnHits int
	var cdnUAs, cdnRanges []string
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cdnHits++
		cdnUAs = append(cdnUAs, r.Header.Get("User-Agent"))
		cdnRanges = append(cdnRanges, r.Header.Get("Range"))
		w.Header().Set("Content-Range", "bytes 0-3/100")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("DATA"))
	}))
	defer cdn.Close()

	p, err := newPlayer(nil, "")
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()

	// Upstream returns 301 Moved Permanently: player MUST downgrade it to 302 (never permanent)
	// and coalesce subsequent ffmpeg Range probes without re-hitting OpenPart!
	source := &proxyFake{redirectURL: cdn.URL + "/signed.mkv?token=cdn123", redirectSt: http.StatusMovedPermanently}
	srv := media.Server{ClientIdentifier: "id", AccessToken: "secret"}
	_, stream, err := p.add(context.Background(), source, srv, "/library/parts/1/2/a.mkv", "5", "scope", media.PlaybackDetails{Duration: 1000}, nil)
	if err != nil {
		t.Fatal(err)
	}

	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req1, _ := http.NewRequest("GET", stream, nil)
	req1.Header.Set("User-Agent", "Kodi/22.0")
	req1.Header.Set("Range", "bytes=0-3")
	res1, err := noFollow.Do(req1)
	if err != nil {
		t.Fatal(err)
	}
	res1.Body.Close()
	if res1.StatusCode != http.StatusFound || res1.Header.Get("Location") != source.redirectURL {
		t.Fatalf("expected 301 downgraded to 302 -> %s, got %d -> %q", source.redirectURL, res1.StatusCode, res1.Header.Get("Location"))
	}
	if source.gotUA != "Kodi/22.0" {
		t.Fatalf("expected Kodi UA forwarded to OpenPart, got %q", source.gotUA)
	}

	// Simulate Kodi/ffmpeg following the redirect directly to CDN across 3 Range seeks:
	// OpenPart must NOT be hit again during the burst cache window!
	for _, rng := range []string{"bytes=0-3", "bytes=99000-99999", "bytes=4096-8191"} {
		req, _ := http.NewRequest("GET", stream, nil)
		req.Header.Set("User-Agent", "Kodi/22.0")
		req.Header.Set("Range", rng)
		res, e := http.DefaultClient.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusPartialContent || string(b) != "DATA" {
			t.Fatalf("expected direct CDN 206 DATA, got %d %q", res.StatusCode, string(b))
		}
	}
	if source.called != 1 {
		t.Fatalf("expected session redirect cache to coalesce 4 probes into 1 OpenPart call, got %d", source.called)
	}
	if cdnHits != 3 || cdnRanges[1] != "bytes=99000-99999" || cdnUAs[0] != "Kodi/22.0" {
		t.Fatalf("unexpected CDN hits=%d ranges=%v uas=%v", cdnHits, cdnRanges, cdnUAs)
	}
}

type slowRemoteFake struct {
	proxyFake
	gate      chan struct{}
	entered   chan struct{}
	once      sync.Once
	mu        sync.Mutex
	details   media.PlaybackDetails
	timelines []struct {
		state            string
		offset, duration int64
	}
}

func (f *slowRemoteFake) PlaybackDetails(ctx context.Context, _ media.Server, _ string) (media.PlaybackDetails, error) {
	f.once.Do(func() { close(f.entered) })
	select {
	case <-f.gate:
	case <-ctx.Done():
		return media.PlaybackDetails{}, ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.details, nil
}

func (f *slowRemoteFake) Timeline(ctx context.Context, _ media.Server, _, state string, offset, duration int64) error {
	select {
	case <-f.gate:
	case <-ctx.Done():
		return ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.timelines = append(f.timelines, struct {
		state            string
		offset, duration int64
	}{state: state, offset: offset, duration: duration})
	if state == "stopped" && duration > 0 && offset >= (duration*9)/10 {
		f.details.ViewOffset = 0
		f.details.ViewCount++
	} else {
		f.details.ViewOffset = offset
	}
	f.details.LastViewedAt++
	return nil
}

func TestSlowRemoteDoesNotBlockStoppedPersistenceOrLoseLocalProgress(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := session{Scope: "account", ClientID: "client", Token: "test", LastServer: "srv"}
	if err := save(filepath.Join(dir, "session.json"), s); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Seed local item "1" so local watch-state updates can be observed immediately.
	list := store.List{Scope: s.Scope, Server: s.LastServer, Kind: "movie", Key: "1", Section: "1"}
	scan, err := db.Begin(ctx, list)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Append(ctx, scan, []media.Item{{RatingKey: "1", Type: "movie", Title: "Slow Movie", Duration: 100000}}); err != nil {
		t.Fatal(err)
	}
	if err = db.Finish(ctx, scan); err != nil {
		t.Fatal(err)
	}

	p, err := newPlayer(db, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()

	remote := &slowRemoteFake{
		gate:    make(chan struct{}),
		entered: make(chan struct{}),
		details: media.PlaybackDetails{Duration: 100000},
	}
	id, _, err := p.add(ctx, remote, media.Server{ClientIdentifier: s.LastServer}, "/library/parts/1/2/a.mkv", "1", s.Scope, media.PlaybackDetails{Duration: 100000}, nil)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Heartbeat returns immediately even though remote Plex is hung.
	start := time.Now()
	r1 := p.command(ctx, dir, serviceRequest{Action: "play_event", Args: []string{id, "playing", "30000", "1"}}).(map[string]any)
	if r1["status"] != "ok" || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("playing blocked or failed: status=%v elapsed=%v", r1, time.Since(start))
	}
	<-remote.entered

	// 2. While seq=1 is STILL blocked on slow remote HTTP, terminal stopped arrives (e.g. Kodi exit).
	start = time.Now()
	r2 := p.command(ctx, dir, serviceRequest{Action: "play_event", Args: []string{id, "stopped", "72000", "2"}}).(map[string]any)
	if r2["status"] != "ok" || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("stopped blocked or failed: status=%v elapsed=%v", r2, time.Since(start))
	}

	// Both SQLite outbox AND local cached item MUST already hold 72000ms before remote unblocks!
	pending, err := db.Pending(ctx, id)
	if err != nil || pending.State != "stopped" || pending.Offset != 72000 || pending.Seq != 2 {
		t.Fatalf("expected stopped@72000 in outbox while remote hung, got %+v err=%v", pending, err)
	}
	localItem, err := db.Item(ctx, s.Scope, s.LastServer, "1")
	if err != nil || localItem.ViewOffset != 72000 {
		t.Fatalf("expected local watch offset 72000 immediately, got %+v err=%v", localItem, err)
	}

	// 3. Unblock remote and verify background sync flushes without false self-conflict.
	close(remote.gate)
	p.waitProgressSync()
	if _, err = db.Pending(ctx, id); err != store.ErrMissing {
		t.Fatalf("expected outbox drained after remote recovery, got err=%v", err)
	}
	remote.mu.Lock()
	gotTimelines := append([]struct {
		state            string
		offset, duration int64
	}(nil), remote.timelines...)
	finalOffset := remote.details.ViewOffset
	remote.mu.Unlock()
	if len(gotTimelines) == 0 || gotTimelines[len(gotTimelines)-1].state != "stopped" || finalOffset != 72000 {
		t.Fatalf("unexpected remote timeline sync: timelines=%+v finalOffset=%d", gotTimelines, finalOffset)
	}
}

func TestStoppedStorageFailurePreservesSessionForRetry(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := session{Scope: "account", ClientID: "client", Token: "test", LastServer: "srv"}
	if err := save(filepath.Join(dir, "session.json"), s); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	p, err := newPlayer(db, dir)
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	defer p.close()
	id, _, err := p.add(ctx, &proxyFake{}, media.Server{ClientIdentifier: s.LastServer}, "/library/parts/1/2/a.mkv", "1", s.Scope, media.PlaybackDetails{Duration: 100}, nil)
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	// Close DB first to simulate a SQLite write failure on stopped.
	db.Close()
	res := p.command(ctx, dir, serviceRequest{Action: "play_event", Args: []string{id, "stopped", "20", "1"}}).(map[string]any)
	if res["status"] != "storage_error" {
		t.Fatalf("expected storage_error, got %v", res)
	}
	if p.get(id) == nil || p.eventTarget(id) == nil {
		t.Fatal("failed SQLite write prematurely destroyed active session")
	}
}

func TestLogRedactionScrubsTokensAndSignedQueries(t *testing.T) {
	raw := `GET https://plex.example:32400/video.mkv?X-Plex-Token=secret123&part=1 redirect https://cdn.example/f.mkv?sig=abc999&exp=1`
	got := redactSensitiveLog(raw)
	if strings.Contains(got, "secret123") || strings.Contains(got, "abc999") {
		t.Fatalf("sensitive tokens leaked in redacted log: %s", got)
	}
}

func TestStaleConflictSupersededByLaterSyncedPlayback(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := session{Scope: "account", ClientID: "client", Token: "test", LastServer: "srv"}
	if err := save(filepath.Join(dir, "session.json"), s); err != nil {
		t.Fatal(err)
	}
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

	// 1. Session A plays to 10s, hits remote divergence -> marked conflict=1 in outbox.
	remote := &slowRemoteFake{
		gate:    make(chan struct{}),
		entered: make(chan struct{}),
		details: media.PlaybackDetails{Duration: 100000, ViewOffset: 5000, LastViewedAt: 10},
	}
	close(remote.gate)
	idA, _, err := p.addWithBase(ctx, remote, media.Server{ClientIdentifier: s.LastServer}, "/library/parts/1/2/a.mkv", "1", s.Scope,
		media.PlaybackDetails{Duration: 100000}, progress.Snapshot{Offset: 0}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = p.command(ctx, dir, serviceRequest{Action: "play_event", Args: []string{idA, "stopped", "10000", "1"}})
	p.waitProgressSync()
	pendA, err := db.Pending(ctx, idA)
	if err != nil || !pendA.Conflict {
		t.Fatalf("expected Session A to be conflicted, got %+v err=%v", pendA, err)
	}

	// 2. Session B plays to 75s against current remote baseline (5000, lastViewed=10) and syncs cleanly!
	idB, _, err := p.addWithBase(ctx, remote, media.Server{ClientIdentifier: s.LastServer}, "/library/parts/1/2/a.mkv", "1", s.Scope,
		media.PlaybackDetails{Duration: 100000, ViewOffset: 5000, LastViewedAt: 10}, progress.Snapshot{Offset: 5000, LastViewed: 10}, nil)
	if err != nil {
		t.Fatal(err)
	}
	resB := p.command(ctx, dir, serviceRequest{Action: "play_event", Args: []string{idB, "stopped", "75000", "1"}}).(map[string]any)
	if resB["status"] != "ok" {
		t.Fatalf("Session B failed: %v", resB)
	}
	p.waitProgressSync()

	// 3. Old Session A conflict MUST NOT survive or resurrect on Session C!
	if _, err = db.PendingForKey(ctx, s.Scope, s.LastServer, "1"); err != store.ErrMissing {
		t.Fatalf("expected outbox completely clean for item 1 after Session B ACK, got err=%v", err)
	}
	remote.mu.Lock()
	gotOffset := remote.details.ViewOffset
	remote.mu.Unlock()
	if gotOffset != 75000 {
		t.Fatalf("expected remote ViewOffset=75000, got %d", gotOffset)
	}
}

func TestSupersededOutboxWorkerExitsWithoutSpinning(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := session{Scope: "account", ClientID: "client", Token: "test", LastServer: "srv"}
	if err := save(filepath.Join(dir, "session.json"), s); err != nil {
		t.Fatal(err)
	}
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

	remote := &slowRemoteFake{
		gate:    make(chan struct{}),
		entered: make(chan struct{}),
		details: media.PlaybackDetails{Duration: 100000},
	}
	idA, _, err := p.add(ctx, remote, media.Server{ClientIdentifier: s.LastServer}, "/library/parts/1/2/a.mkv", "1", s.Scope, media.PlaybackDetails{Duration: 100000}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Session A queues seq=1 (blocks in remote PlaybackDetails), then seq=2 (stopped).
	_ = p.command(ctx, dir, serviceRequest{Action: "play_event", Args: []string{idA, "playing", "10000", "1"}})
	<-remote.entered
	_ = p.command(ctx, dir, serviceRequest{Action: "play_event", Args: []string{idA, "stopped", "15000", "2"}})

	// User rapidly replays same item (Session B), which supersedes Session A's row in outbox!
	idB, _, err := p.add(ctx, remote, media.Server{ClientIdentifier: s.LastServer}, "/library/parts/1/2/a.mkv", "1", s.Scope, media.PlaybackDetails{Duration: 100000}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = p.command(ctx, dir, serviceRequest{Action: "play_event", Args: []string{idB, "stopped", "25000", "1"}})

	// Unblock remote: BOTH Session A's worker and Session B's worker MUST terminate promptly without busy-spinning!
	close(remote.gate)
	done := make(chan struct{})
	go func() {
		p.waitProgressSync()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("progress sync worker hung or busy-spun after outbox superseding")
	}
}

func TestUnstartedPreparedSessionDoesNotBlockBusyOrKillActiveStream(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := session{Scope: "account", ClientID: "client", Token: "test", LastServer: "srv"}
	if err := save(filepath.Join(dir, "session.json"), s); err != nil {
		t.Fatal(err)
	}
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

	// 1. Start playing item "1" and activate it via real HTTP GET.
	id1, url1, err := p.add(ctx, &proxyFake{}, media.Server{ClientIdentifier: s.LastServer}, "/library/parts/1/2/a.mkv", "1", s.Scope, media.PlaybackDetails{Duration: 100}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.playingItem(s.Scope, s.LastServer, "1") {
		t.Fatal("unstarted session reported playingItem=true before HTTP stream or play_event")
	}
	res1, err := http.Get(url1)
	if err != nil {
		t.Fatal(err)
	}
	res1.Body.Close()
	if res1.StatusCode != 206 || !p.playingItem(s.Scope, s.LastServer, "1") {
		t.Fatalf("activated stream should report playingItem=true, status=%d", res1.StatusCode)
	}

	// 2. Preparing item "2" without starting it MUST NOT kill active stream "1" or report item "2" as playing!
	id2, _, err := p.add(ctx, &proxyFake{}, media.Server{ClientIdentifier: s.LastServer}, "/library/parts/2/2/b.mkv", "2", s.Scope, media.PlaybackDetails{Duration: 100}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.playingItem(s.Scope, s.LastServer, "2") {
		t.Fatal("unstarted prepared session 2 falsely reported playingItem=true")
	}
	if p.get(id1) == nil {
		t.Fatal("preparing session 2 prematurely killed actively streaming session 1")
	}

	// 3. Aborting unstarted session 2 cleans it up while leaving session 1 streaming!
	abortRes := p.command(ctx, dir, serviceRequest{Action: "play_abort", Args: []string{id2}}).(map[string]any)
	if abortRes["status"] != "ok" || p.get(id2) != nil || p.get(id1) == nil {
		t.Fatalf("play_abort unexpected state: res=%v id2=%v id1=%v", abortRes, p.get(id2), p.get(id1))
	}
}
