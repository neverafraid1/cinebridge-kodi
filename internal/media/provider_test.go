package media

import (
	"encoding/json"
	"testing"
)

func TestValidKeyAndQuery(t *testing.T) {
	// Accepts both Plex numeric keys and Emby hex/UUID identifiers.
	for _, key := range []string{"1", "154733", "f137a2dd21bbc1b99aa5c0f6bf02a805", "movie-42_a"} {
		if !ValidKey(key) {
			t.Fatalf("expected valid key %q", key)
		}
		q := Query{Kind: "movie", Key: key, Size: 20}
		if !q.Valid() {
			t.Fatalf("expected valid query for key %q", key)
		}
	}
	for _, bad := range []string{"", "../1", "a/b", "a?b=1", "has space", "bad.dot"} {
		if ValidKey(bad) {
			t.Fatalf("expected invalid key %q", bad)
		}
	}
	for _, q := range []Query{
		{Kind: "movie", Key: "../1", Size: 1},
		{Kind: "episode", Key: "1", Size: PageSize + 1},
		{Kind: "other", Key: "1", Size: 1},
		{Kind: "episode", Key: "1", Size: 10, Genre: "5"},
		{Kind: "movie", Key: "1", Size: 10, Sort: "invalid"},
		{Kind: "movie", Key: "1", Size: 10, Filter: "invalid"},
	} {
		if q.Valid() {
			t.Fatalf("expected invalid query %+v", q)
		}
	}
}

func TestFlexTypesAndStreamUnmarshal(t *testing.T) {
	var s Stream
	raw := `{"id":"101","streamType":"2","channels":"6","selected":"1","forced":0,"DOVIPresent":"true","DOVIProfile":"8","codec":"eac3"}`
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		t.Fatal(err)
	}
	if s.ID != 101 || s.StreamType != 2 || s.Channels != 6 || !s.Selected || s.Forced || !s.DOVIPresent.Bool() || s.DOVIProfile != 8 {
		t.Fatalf("unexpected stream: %+v", s)
	}

	var srv Server
	if srv.ProviderKind() != ProviderPlex {
		t.Fatalf("expected legacy default provider plex, got %q", srv.ProviderKind())
	}
	srv.Provider = ProviderEmby
	if srv.ProviderKind() != ProviderEmby {
		t.Fatalf("expected emby provider, got %q", srv.ProviderKind())
	}
}
