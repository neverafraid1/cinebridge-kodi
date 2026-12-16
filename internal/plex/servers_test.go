package plex

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestServerTokenAndPagination(t *testing.T) {
	calls := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/resources":
			if r.Header.Get("X-Plex-Token") != "account" {
				t.Error("account token missing")
			}
			fmt.Fprint(w, `[{"name":"S","clientIdentifier":"machine","provides":"server","accessToken":"server"}]`)
		case "/identity":
			if r.Header.Get("X-Plex-Token") != "" {
				t.Error("token leaked to identity")
			}
			fmt.Fprint(w, `{"MediaContainer":{"machineIdentifier":"machine"}}`)
		case "/library/sections/1/all":
			calls++
			if r.Header.Get("X-Plex-Token") != "server" {
				t.Error("wrong server token")
			}
			if r.Header.Get("X-Plex-Container-Size") != "2" {
				t.Error("bad size")
			}
			start := r.Header.Get("X-Plex-Container-Start")
			w.Header().Set("X-Plex-Container-Start", start)
			w.Header().Set("X-Plex-Container-Total-Size", "3")
			if start == "0" {
				fmt.Fprint(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"1","type":"movie","title":"One"},{"ratingKey":"2","type":"movie","title":"Two"}]}}`)
			} else {
				fmt.Fprint(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"3","type":"movie","title":"Three"}]}}`)
			}
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	a := API{id: "test", resources: srv.URL + "/resources", http: srv.Client()}
	servers, err := a.Servers(context.Background(), "account")
	if err != nil || len(servers) != 1 {
		t.Fatal(err, servers)
	}
	s := servers[0]
	s.Connections = []Connection{{URI: srv.URL, Local: true}}
	q := Query{Kind: "movie", Key: "1", Size: 2}
	p, err := a.Page(context.Background(), s, q)
	if err != nil || len(p.Items) != 2 || p.Next != 2 {
		t.Fatal(p, err)
	}
	q.Start = p.Next
	p, err = a.Page(context.Background(), s, q)
	if err != nil || len(p.Items) != 1 || p.Next != 0 || calls != 2 {
		t.Fatal(p, err, calls)
	}
	s.ClientIdentifier = "wrong"
	_, err = a.Page(context.Background(), s, q)
	if err == nil || calls != 2 {
		t.Fatal("wrong identity accepted")
	}
}

func TestPagingUnpagedAndInvalid(t *testing.T) {
	items := []Item{{RatingKey: "1", Type: "season", Title: "Specials"}, {RatingKey: "2", Type: "season", Title: "Season 1"}, {RatingKey: "3", Type: "season", Title: "Season 2"}}
	q := Query{Kind: "season", Key: "1", Start: 2, Size: 2}
	p, err := (&container{Metadata: items}).page(q, http.Header{})
	if err != nil || len(p.Items) != 1 || p.Items[0].RatingKey != "3" {
		t.Fatal(p, err)
	}
	for _, q := range []Query{{Kind: "movie", Key: "../1", Size: 1}, {Kind: "episode", Key: "1", Size: 51}, {Kind: "other", Key: "1", Size: 1}} {
		if q.Valid() {
			t.Fatal(q)
		}
	}
}

func TestVideoHubPagingAndIdentity(t *testing.T) {
	calls := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/identity":
			if r.Header.Get("X-Plex-Token") != "" {
				t.Error("token sent to identity")
			}
			fmt.Fprint(w, `{"MediaContainer":{"machineIdentifier":"machine"}}`)
		case "/hubs/continueWatching/items", "/library/recentlyAdded", "/library/search":
			calls++
			if r.URL.Path == "/library/search" && r.URL.Query().Get("query") != "中文 & film" {
				t.Error("search query not encoded correctly")
			}
			if r.Header.Get("X-Plex-Token") != "server" || r.Header.Get("X-Plex-Container-Size") != "3" {
				t.Error("missing hub credentials or pagination")
			}
			if r.URL.Path == "/library/search" {
				fmt.Fprint(w, `{"MediaContainer":{"size":2,"SearchResult":[{"Metadata":{"ratingKey":"9","type":"movie","title":"Movie"}},{"score":1}]}}`)
				return
			}
			fmt.Fprint(w, `{"MediaContainer":{"offset":0,"totalSize":4,"Metadata":[{"ratingKey":"1","type":"movie","title":"Movie"},{"ratingKey":"2","type":"track","title":"Music"},{"ratingKey":"3","type":"episode","title":"Episode"}]}}`)
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
		}
	}))
	defer srv.Close()
	a := API{id: "test", http: srv.Client()}
	s := Server{ClientIdentifier: "machine", AccessToken: "server", Connections: []Connection{{URI: srv.URL, Local: true}}}
	for _, hub := range []string{"continue", "recent"} {
		page, err := a.Hub(context.Background(), s, hub, "", 0, 3)
		if err != nil || len(page.Items) != 2 || page.Items[0].Type != "movie" || page.Items[1].Type != "episode" || page.Next != 3 {
			t.Fatal(hub, page, err)
		}
	}
	if result, err := a.Hub(context.Background(), s, "search", "中文 & film", 0, 3); err != nil || len(result.Items) != 1 || result.Items[0].RatingKey != "9" {
		t.Fatal(err)
	}
	if _, err := a.Hub(context.Background(), s, "search", "", 0, 3); err == nil {
		t.Fatal("accepted empty search")
	}
	if _, err := a.Hub(context.Background(), s, "../../identity", "", 0, 3); err == nil {
		t.Fatal("accepted arbitrary hub")
	}
	s.ClientIdentifier = "wrong"
	if _, err := a.Hub(context.Background(), s, "continue", "", 0, 3); err == nil || calls != 3 {
		t.Fatal("wrong identity accepted")
	}
}

func TestContinueWatchingFallsBackToOnDeck(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/identity":
			fmt.Fprint(w, `{"MediaContainer":{"machineIdentifier":"machine"}}`)
		case "/hubs/continueWatching/items":
			w.WriteHeader(http.StatusNotFound)
		case "/library/onDeck":
			if r.Header.Get("X-Plex-Token") != "server" {
				t.Error("incorrect token")
			}
			fmt.Fprint(w, `{"MediaContainer":{"size":1,"Metadata":[{"ratingKey":"1","type":"episode","title":"Episode"}]}}`)
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
		}
	}))
	defer srv.Close()
	a := API{id: "test", http: srv.Client()}
	s := Server{ClientIdentifier: "machine", AccessToken: "server", Connections: []Connection{{URI: srv.URL, Local: true}}}
	p, err := a.Hub(context.Background(), s, "continue", "", 0, 50)
	if err != nil || len(p.Items) != 1 || p.Items[0].Type != "episode" {
		t.Fatal(p, err)
	}
}

func TestCollectionsOnlyAcceptKnownPathsAndVideoRows(t *testing.T) {
	calls := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/identity" {
			fmt.Fprint(w, `{"MediaContainer":{"machineIdentifier":"machine"}}`)
			return
		}
		if r.Header.Get("X-Plex-Token") != "server" {
			t.Error("incorrect collection token")
		}
		calls++
		switch r.URL.Path {
		case "/library/sections/1/collections":
			fmt.Fprint(w, `{"MediaContainer":{"size":1,"Metadata":[{"ratingKey":"2","type":"collection","title":"Set"}]}}`)
		case "/library/collections/2/children":
			fmt.Fprint(w, `{"MediaContainer":{"size":2,"Metadata":[{"ratingKey":"3","type":"movie","title":"Movie"},{"ratingKey":"4","type":"track","title":"Music"}]}}`)
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
		}
	}))
	defer srv.Close()
	a := API{id: "test", http: srv.Client()}
	s := Server{ClientIdentifier: "machine", AccessToken: "server", Connections: []Connection{{URI: srv.URL, Local: true}}}
	list, err := a.Collections(context.Background(), s, "list", "1", 0, 50)
	if err != nil || len(list.Items) != 1 || list.Items[0].Type != "collection" {
		t.Fatal(list, err)
	}
	items, err := a.Collections(context.Background(), s, "items", "2", 0, 50)
	if err != nil || len(items.Items) != 1 || items.Items[0].Type != "movie" {
		t.Fatal(items, err)
	}
	if _, err := a.Collections(context.Background(), s, "items", "../2", 0, 50); err == nil || calls != 2 {
		t.Fatal("invalid collection key accepted")
	}
}

func TestVideoPlaylistsAndItems(t *testing.T) {
	calls := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/identity" {
			fmt.Fprint(w, `{"MediaContainer":{"machineIdentifier":"machine"}}`)
			return
		}
		if r.Header.Get("X-Plex-Token") != "server" {
			t.Error("incorrect token")
		}
		calls++
		switch r.URL.Path {
		case "/playlists":
			if r.URL.Query().Get("playlistType") != "video" {
				t.Error("missing video filter")
			}
			fmt.Fprint(w, `{"MediaContainer":{"size":2,"Metadata":[{"ratingKey":"1","type":"playlist","playlistType":"video","title":"Videos","composite":"/playlists/1/composite/100"},{"ratingKey":"2","type":"playlist","playlistType":"audio","title":"Audio"}]}}`)
		case "/playlists/1/items":
			fmt.Fprint(w, `{"MediaContainer":{"size":2,"Metadata":[{"ratingKey":"3","type":"episode","title":"Episode"},{"ratingKey":"4","type":"track","title":"Audio"}]}}`)
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
		}
	}))
	defer srv.Close()
	a := API{id: "test", http: srv.Client()}
	s := Server{ClientIdentifier: "machine", AccessToken: "server", Connections: []Connection{{URI: srv.URL, Local: true}}}
	list, err := a.Playlists(context.Background(), s, "list", "0", 0, 50)
	if err != nil || len(list.Items) != 1 || list.Items[0].PlaylistType != "video" {
		t.Fatal(list, err)
	}
	items, err := a.Playlists(context.Background(), s, "items", "1", 0, 50)
	if err != nil || len(items.Items) != 1 || items.Items[0].Type != "episode" {
		t.Fatal(items, err)
	}
	if _, err := a.Playlists(context.Background(), s, "items", "../1", 0, 50); err == nil || calls != 2 {
		t.Fatal("invalid playlist key accepted")
	}
	if !ValidImagePath("/playlists/1/composite/100") || ValidImagePath("/playlists/1/composite/../../private") {
		t.Fatal("playlist art allowlist incorrect")
	}
}

func TestGenresAndFilteredSection(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/identity" {
			fmt.Fprint(w, `{"MediaContainer":{"machineIdentifier":"machine"}}`)
			return
		}
		if r.Header.Get("X-Plex-Token") != "server" {
			t.Error("incorrect token")
		}
		switch r.URL.Path {
		case "/library/sections/1/genre":
			fmt.Fprint(w, `{"MediaContainer":{"offset":0,"totalSize":3,"size":2,"Directory":[{"key":"5","title":"Drama"},{"key":"invalid","title":"Bad"}]}}`)
		case "/library/sections/1/all":
			if r.URL.Query().Get("genre") != "5" || r.URL.Query().Get("title") != "test" {
				t.Error("genre or search missing")
			}
			fmt.Fprint(w, `{"MediaContainer":{"size":1,"Metadata":[{"ratingKey":"7","type":"movie","title":"Movie"}]}}`)
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
		}
	}))
	defer srv.Close()
	a := API{id: "test", http: srv.Client()}
	s := Server{ClientIdentifier: "machine", AccessToken: "server", Connections: []Connection{{URI: srv.URL, Local: true}}}
	genres, err := a.Genres(context.Background(), s, "1", 0, 2)
	if err != nil || len(genres.Items) != 1 || genres.Items[0].RatingKey != "5" || genres.Next != 2 {
		t.Fatal(genres, err)
	}
	page, err := a.Page(context.Background(), s, Query{Kind: "movie", Key: "1", Size: 50, Genre: "5", Search: "test"})
	if err != nil || len(page.Items) != 1 {
		t.Fatal(page, err)
	}
	for _, q := range []Query{{Kind: "movie", Key: "1", Size: 50, Genre: "../5"}, {Kind: "episode", Key: "1", Size: 50, Genre: "5"}} {
		if q.Valid() {
			t.Fatal("invalid genre accepted", q)
		}
	}
	q := Query{Kind: "movie", Key: "1", Size: 50, Filter: "watched"}
	if !strings.Contains(queryPath(q), "unwatched=0") {
		t.Fatal("watched filter missing")
	}
}

func TestGetRetriesTransientButNotUnauthorized(t *testing.T) {
	count := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count++
		if count == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(503)
			return
		}
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()
	a := API{id: "test", http: srv.Client()}
	var result struct{ OK bool }
	_, err := a.get(context.Background(), srv.URL, "server", &result, nil)
	if err != nil || !result.OK || count != 2 {
		t.Fatal(err, count)
	}
	count = 0
	unauth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { count++; w.WriteHeader(401) }))
	defer unauth.Close()
	_, err = a.get(context.Background(), unauth.URL, "server", &result, nil)
	if err != ErrUnauthorized || count != 1 {
		t.Fatal(err, count)
	}
}

func TestRejectUnverifiableLaterPage(t *testing.T) {
	q := Query{Kind: "movie", Key: "1", Start: 50, Size: 50}
	c := container{Metadata: []Item{{RatingKey: "1", Type: "movie", Title: "first"}}}
	if _, err := c.page(q, http.Header{}); err == nil {
		t.Fatal("accepted a repeated unverified page")
	}
}

func TestAccountTokenNeverFollowsRedirect(t *testing.T) {
	leaked := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { leaked = true }))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Plex-Token") != "private" {
			t.Error("token missing on account host")
		}
		http.Redirect(w, r, target.URL, 302)
	}))
	defer source.Close()
	a := API{id: "test", resources: source.URL, http: httpClient()}
	if _, err := a.Servers(context.Background(), "private"); err == nil || leaked {
		t.Fatal("redirect followed or accepted")
	}
}

func TestPrematureEmptyPage(t *testing.T) {
	c := container{Size: new(0), Offset: new(50), TotalSize: new(100)}
	if _, e := c.page(Query{Kind: "movie", Start: 50, Size: 50}, nil); e == nil {
		t.Fatal("premature end")
	}
	c.TotalSize = new(50)
	if _, e := c.page(Query{Kind: "movie", Start: 50, Size: 50}, nil); e != nil {
		t.Fatal(e)
	}
}
