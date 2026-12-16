package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/neverafraid1/plexbridge-kodi/internal/plex"
	"github.com/neverafraid1/plexbridge-kodi/internal/store"
)

type proxyFake struct {
	called   int
	gotRange string
}

func (f *proxyFake) OpenPart(_ context.Context, _ plex.Server, _ string, _ string, r string) (*http.Response, error) {
	f.called++
	f.gotRange = r
	return &http.Response{StatusCode: 206, Header: http.Header{"Content-Range": []string{"bytes 1-3/10"}}, Body: io.NopCloser(strings.NewReader("abc"))}, nil
}
func (f *proxyFake) OpenImage(context.Context, plex.Server, string, string) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"image/png"}}, Body: io.NopCloser(strings.NewReader("image"))}, nil
}
func (f *proxyFake) OpenSubtitle(context.Context, plex.Server, string, string) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("subtitle"))}, nil
}
func (f *proxyFake) PlaybackDetails(context.Context, plex.Server, string) (plex.PlaybackDetails, error) {
	return plex.PlaybackDetails{}, nil
}
func (f *proxyFake) Timeline(context.Context, plex.Server, string, string, int64, int64) error {
	return nil
}
func TestLocalPlaybackCapabilities(t *testing.T) {
	db, e := store.Open(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	p, e := newPlayer(db)
	if e != nil {
		t.Fatal(e)
	}
	defer p.close()
	source := &proxyFake{}
	srv := plex.Server{ClientIdentifier: "id", AccessToken: "secret"}
	id, stream, e := p.add(context.Background(), source, srv, "/library/parts/1/2/a.mkv", "5", "scope", plex.PlaybackDetails{Duration: 1000}, []plex.Subtitle{{Path: "/library/streams/3", Extension: "srt", Language: "eng"}})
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
	art := p.image(source, srv, "/library/metadata/5/thumb/12")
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
