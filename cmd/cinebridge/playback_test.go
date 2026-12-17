package main

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
	"github.com/neverafraid1/cinebridge-kodi/internal/store"
)

type proxyFake struct {
	called   int
	gotRange string
}

func (f *proxyFake) OpenPart(_ context.Context, _ media.Server, _ string, _ string, r string) (*http.Response, error) {
	f.called++
	f.gotRange = r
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
	id, _, err := p.add(ctx, &proxyFake{}, media.Server{ClientIdentifier: s.LastServer}, "", "1", s.Scope, media.PlaybackDetails{Duration: 100}, nil)
	if err != nil {
		t.Fatal(err)
	}
	res := p.command(ctx, dir, serviceRequest{Action: "play_event", Args: []string{id, "stopped", "20", "1"}}).(map[string]any)
	if res["status"] != "ok" || p.eventTarget(id) != nil {
		t.Fatal(res)
	}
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
