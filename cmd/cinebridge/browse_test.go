package main

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/neverafraid1/cinebridge-kodi/internal/media"
	"github.com/neverafraid1/cinebridge-kodi/internal/progress"
	"github.com/neverafraid1/cinebridge-kodi/internal/store"
	"os"
	"path/filepath"
	"testing"
)

type sample struct {
	servers  []media.Server
	calls    int
	fail     bool
	sections []media.Section
}

type hubSample struct{ *sample }

type collectionsSample struct{ *sample }

type genresSample struct{ *sample }

func (f genresSample) Genres(_ context.Context, s media.Server, section string, start, size int) (media.Page, error) {
	if s.AccessToken != "SERVER_SECRET" {
		return media.Page{}, media.ErrUnavailable
	}
	return media.Page{Items: []media.Item{{RatingKey: "5", Type: "genre", Title: "Drama"}}, Start: start, Size: size}, nil
}

func TestGenresStayOnSelectedServer(t *testing.T) {
	api := genresSample{&sample{servers: []media.Server{{ClientIdentifier: "a", AccessToken: "SERVER_SECRET"}, {ClientIdentifier: "b", AccessToken: "other"}}}}
	s := session{Token: "ACCOUNT_SECRET", LastServer: "a"}
	if got := openGenres(context.Background(), api, s, "b", "1", 0, 50); got.Status != "invalid" {
		t.Fatal(got)
	}
	if got := openGenres(context.Background(), api, s, "a", "../1", 0, 50); got.Status != "invalid" {
		t.Fatal(got)
	}
	got := openGenres(context.Background(), api, s, "a", "1", 0, 50)
	if got.Status != "genres" || got.Page == nil || len(got.Page.Items) != 1 {
		t.Fatal(got)
	}
}

type playlistsSample struct{ *sample }

func (f playlistsSample) Playlists(_ context.Context, s media.Server, kind, key string, start, size int) (media.Page, error) {
	if s.AccessToken != "SERVER_SECRET" {
		return media.Page{}, media.ErrUnavailable
	}
	return media.Page{Items: []media.Item{{RatingKey: "1", Type: "playlist", Title: "Video"}}, Start: start, Size: size}, nil
}

func TestPlaylistsStayOnSelectedServer(t *testing.T) {
	api := playlistsSample{&sample{servers: []media.Server{{ClientIdentifier: "a", AccessToken: "SERVER_SECRET"}, {ClientIdentifier: "b", AccessToken: "other"}}}}
	s := session{Token: "ACCOUNT_SECRET", LastServer: "a"}
	if got := openPlaylists(context.Background(), api, s, "b", "list", "0", 0, 50); got.Status != "invalid" {
		t.Fatal(got)
	}
	if got := openPlaylists(context.Background(), api, s, "a", "items", "../1", 0, 50); got.Status != "invalid" {
		t.Fatal(got)
	}
	got := openPlaylists(context.Background(), api, s, "a", "list", "0", 0, 50)
	encoded, _ := json.Marshal(got)
	if got.Status != "playlists" || got.Page == nil || len(got.Page.Items) != 1 || bytes.Contains(encoded, []byte("SERVER_SECRET")) || bytes.Contains(encoded, []byte("ACCOUNT_SECRET")) {
		t.Fatal(got)
	}
}

func (f collectionsSample) Collections(_ context.Context, s media.Server, kind, key string, start, size int) (media.Page, error) {
	if s.AccessToken != "SERVER_SECRET" {
		return media.Page{}, media.ErrUnavailable
	}
	return media.Page{Items: []media.Item{{RatingKey: key, Type: "collection", Title: "Set"}}, Start: start, Size: size}, nil
}

func TestCollectionsStayOnSelectedServer(t *testing.T) {
	api := collectionsSample{&sample{servers: []media.Server{{ClientIdentifier: "a", AccessToken: "SERVER_SECRET"}, {ClientIdentifier: "b", AccessToken: "other"}}}}
	s := session{Token: "ACCOUNT_SECRET", LastServer: "a"}
	if got := openCollections(context.Background(), api, s, "b", "list", "1", 0, 50); got.Status != "invalid" {
		t.Fatal(got)
	}
	if got := openCollections(context.Background(), api, s, "a", "items", "../1", 0, 50); got.Status != "invalid" {
		t.Fatal(got)
	}
	got := openCollections(context.Background(), api, s, "a", "list", "1", 0, 50)
	encoded, _ := json.Marshal(got)
	if got.Status != "collections" || got.Page == nil || len(got.Page.Items) != 1 || bytes.Contains(encoded, []byte("SERVER_SECRET")) || bytes.Contains(encoded, []byte("ACCOUNT_SECRET")) {
		t.Fatal(got)
	}
}

func (f hubSample) Hub(_ context.Context, s media.Server, hub, search string, start, size int) (media.Page, error) {
	if s.AccessToken != "SERVER_SECRET" {
		return media.Page{}, media.ErrUnavailable
	}
	return media.Page{Items: []media.Item{{RatingKey: "1", Type: "episode", Title: hub}}, Start: start, Size: size}, nil
}

func TestHubStaysOnSelectedServer(t *testing.T) {
	api := hubSample{&sample{servers: []media.Server{{ClientIdentifier: "a", AccessToken: "SERVER_SECRET"}, {ClientIdentifier: "b", AccessToken: "other"}}}}
	s := session{Token: "ACCOUNT_SECRET", LastServer: "a"}
	if got := openHub(context.Background(), api, s, "b", "continue", "", 0, 50); got.Status != "invalid" {
		t.Fatal(got)
	}
	if got := openHub(context.Background(), api, s, "a", "other", "", 0, 50); got.Status != "invalid" {
		t.Fatal(got)
	}
	got := openHub(context.Background(), api, s, "a", "continue", "", 0, 50)
	encoded, _ := json.Marshal(got)
	if got.Status != "hub" || len(got.Page.Items) != 1 || bytes.Contains(encoded, []byte("SERVER_SECRET")) || bytes.Contains(encoded, []byte("ACCOUNT_SECRET")) {
		t.Fatal(got)
	}
}

func (f *sample) Servers(context.Context, string) ([]media.Server, error) { return f.servers, nil }
func (f *sample) Sections(_ context.Context, s media.Server) ([]media.Section, error) {
	f.calls++
	if f.fail {
		return nil, media.ErrUnavailable
	}
	if f.sections != nil {
		return f.sections, nil
	}
	return []media.Section{{Title: "电影", Key: "1"}}, nil
}
func (f *sample) Page(_ context.Context, _ media.Server, q media.Query) (media.Page, error) {
	if f.fail {
		return media.Page{}, media.ErrUnavailable
	}
	return media.Page{Items: []media.Item{{RatingKey: "1", Type: q.Kind, Title: "Test"}}}, nil
}
func TestRemember(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.json")
	f := &sample{servers: []media.Server{{Name: "same", ClientIdentifier: "1", AccessToken: "SECRET"}}}
	s := session{ClientID: "local", Token: "PRIVATE"}
	open := func(id string) view {
		v := openServer(context.Background(), f, path, s, id)
		data, _ := json.Marshal(v)
		if bytes.Contains(data, []byte("SECRET")) || bytes.Contains(data, []byte("PRIVATE")) {
			t.Fatal("token in UI")
		}
		return v
	}
	if v := open(""); v.Status != "servers" || len(v.Servers) != 1 || f.calls != 0 {
		t.Fatal(v)
	}
	f.servers = append(f.servers, media.Server{Name: "same", ClientIdentifier: "2"})
	if len(open("").Servers) != 2 {
		t.Fatal("missing server")
	}
	if open("2").Status != "sections" {
		t.Fatal("selection failed")
	}
	data, _ := os.ReadFile(path)
	if json.Unmarshal(data, &s) != nil || s.LastServer != "2" || open(s.LastServer).Status != "sections" {
		t.Fatal("not remembered")
	}
	if len(open("").Servers) != 2 {
		t.Fatal("switch did not list all")
	}
	f.fail = true
	if v := open("1"); v.Status != "unavailable" || len(v.Servers) != 2 {
		t.Fatal(v)
	}
	f.servers = f.servers[:1]
	if v := open("2"); v.Status != "unavailable" || len(v.Servers) != 1 {
		t.Fatal(v)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(data, after) {
		t.Fatal("failed selection overwrote session")
	}
	if browse(context.Background(), filepath.Dir(path), "logout", nil).Status != "login" {
		t.Fatal("logout")
	}
	after, _ = os.ReadFile(path)
	var cleared session
	if json.Unmarshal(after, &cleared) != nil || cleared.Token != "" || cleared.LastServer != "" {
		t.Fatal("credentials remain")
	}
}

func TestPageIsolation(t *testing.T) {
	f := &sample{servers: []media.Server{{Name: "A", ClientIdentifier: "a", AccessToken: "server"}, {Name: "B", ClientIdentifier: "b", AccessToken: "other"}}}
	s := session{Token: "account", LastServer: "a"}
	q := media.Query{Kind: "show", Key: "1", Size: 50}
	if v := openPage(context.Background(), f, s, "b", q); v.Status != "invalid" {
		t.Fatal(v)
	}
	v := openPage(context.Background(), f, s, "a", q)
	b, _ := json.Marshal(v)
	if v.Status != "page" || bytes.Contains(b, []byte("other")) || bytes.Contains(b, []byte("account")) {
		t.Fatal(string(b))
	}
	f.fail = true
	if v = openPage(context.Background(), f, s, "a", q); v.Status != "unavailable" || len(v.Servers) != 2 {
		t.Fatal(v)
	}
}

func TestCachedPageRequiresCurrentLibraryAccess(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	l := store.List{Scope: "scope", Server: "a", Kind: "movie", Key: "1", Section: "1"}
	scan, err := db.Begin(ctx, l)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Append(ctx, scan, []media.Item{{RatingKey: "2", Type: "movie", Title: "cached"}}); err != nil {
		t.Fatal(err)
	}
	if err = db.Finish(ctx, scan); err != nil {
		t.Fatal(err)
	}
	src := &sample{servers: []media.Server{{ClientIdentifier: "a", AccessToken: "server"}}, fail: true}
	s := session{Token: "account", Scope: "scope", LastServer: "a"}
	q := media.Query{Kind: "movie", Key: "1", Size: 50}
	if err := db.SaveLibraries(ctx, s.Scope, "a", "test", nil); err != nil {
		t.Fatal(err)
	}
	if got := openPageWithStore(ctx, src, s, "a", q, db); got.Status != "unavailable" {
		t.Fatal("cached page exposed without access", got)
	}
	if err := db.SaveLibraries(ctx, s.Scope, "a", "test", []media.Section{{Key: "1", Type: "movie"}}); err != nil {
		t.Fatal(err)
	}
	if got := openPageWithStore(ctx, src, s, "a", q, db); got.Status != "page" || got.Page.Items[0].Title != "cached" {
		t.Fatal(got)
	}
	src.fail = false
	q.Genre = "5"
	if got := openPageWithStore(ctx, src, s, "a", q, db); got.Status != "page" || got.Page.Items[0].Title == "cached" {
		t.Fatal("genre filter incorrectly used unfiltered cache", got)
	}
	q.Genre = ""
	if err := db.SetSelection(ctx, s.Scope, "a", store.Selection{}); err != nil {
		t.Fatal(err)
	}
	if got := openPageWithStore(ctx, src, s, "a", q, db); got.Status != "page" || got.Page.Items[0].Title == "cached" {
		t.Fatal("online-only used cache", got)
	}
	if err := db.SetSelection(ctx, s.Scope, "a", nil); err != nil {
		t.Fatal(err)
	}
	s.Scope = "other"
	if got := openPageWithStore(ctx, src, s, "a", q, db); got.Status != "page" || got.Page.Items[0].Title == "cached" {
		t.Fatal("cross-account cache", got)
	}
}

func TestCachedSeriesReadsLocalEpisodeCounts(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	list := store.List{Scope: "account", Server: "a", Kind: "show", Key: "1", Section: "1"}
	scan, err := db.Begin(ctx, list)
	if err != nil {
		t.Fatal(err)
	}
	old := media.FlexInt(3)
	if err = db.Append(ctx, scan, []media.Item{{RatingKey: "2", Type: "show", Title: "show", ViewedLeafCount: &old}}); err != nil {
		t.Fatal(err)
	}
	if err = db.Finish(ctx, scan); err != nil {
		t.Fatal(err)
	}
	result := openPageWithStore(ctx, nil, session{Token: "account", Scope: "account", LastServer: "a"}, "a", media.Query{Kind: "show", Key: "1", Size: 50}, db)
	if result.Status != "page" || len(result.Page.Items) != 1 || *result.Page.Items[0].ViewedLeafCount != 3 {
		t.Fatal(result)
	}
}

func TestCachedPageUsesCurrentWatchState(t *testing.T) {
	ctx := context.Background()
	db, e := store.Open(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	l := store.List{Scope: "account", Server: "a", Kind: "movie", Key: "1", Section: "1"}
	sc, e := db.Begin(ctx, l)
	if e != nil {
		t.Fatal(e)
	}
	if e = db.Append(ctx, sc, []media.Item{{RatingKey: "2", Type: "movie", Title: "cached"}}); e != nil {
		t.Fatal(e)
	}
	if e = db.Finish(ctx, sc); e != nil {
		t.Fatal(e)
	}
	s := session{Token: "account", Scope: "account", LastServer: "a"}
	q := media.Query{Kind: "movie", Key: "1", Size: 50}
	if e := db.UpdateWatchState(ctx, s.Scope, "a", "2", progress.Snapshot{Offset: 4300, Count: 1}); e != nil {
		t.Fatal(e)
	}
	got := openPageWithStore(ctx, nil, s, "a", q, db)
	if got.Status != "page" || got.Page.Items[0].ViewOffset != 4300 {
		t.Fatal(got)
	}
	if e := db.SaveLibraries(ctx, s.Scope, "a", "test", nil); e != nil {
		t.Fatal(e)
	}
	if _, err := db.Item(ctx, s.Scope, "a", "2"); err != store.ErrMissing {
		t.Fatal("removed library remained available", err)
	}
}

func TestStorageFailureDoesNotContactPlex(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	s := session{Scope: "a", LastServer: "s"}
	// A nil API catches any unexpected attempt to reach the server.
	v := openPageWithStore(context.Background(), nil, s, "s", media.Query{Kind: "movie", Key: "1", Size: 50}, db)
	if v.Status != "storage_error" {
		t.Fatal(v.Status)
	}
}
