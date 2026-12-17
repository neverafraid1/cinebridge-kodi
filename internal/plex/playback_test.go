package plex

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPlaybackDetailAndRange(t *testing.T) {
	seen := 0
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/identity" {
			if r.Header.Get("X-Plex-Token") != "" {
				t.Error("identity contained token")
			}
			fmt.Fprint(w, `{"MediaContainer":{"machineIdentifier":"id"}}`)
			return
		}
		if r.Header.Get("X-Plex-Token") != "server-token" {
			t.Error("wrong token")
		}
		switch r.URL.Path {
		case "/library/metadata/5":
			fmt.Fprint(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"5","type":"movie","title":"Sample","Image":[{"type":"clearLogo","url":"/library/metadata/5/clearLogo/99"}],"guid":"plex://movie/test","Guid":[{"id":"imdb://tt123"}],"duration":10000,"viewOffset":1200,"rating":7.5,"Rating":[{"type":"audience","value":7.2}],"Media":[{"id":7,"container":"mkv","width":"1920","height":1080,"videoCodec":"h264","audioCodec":"aac","audioChannels":"2","Part":[{"key":"/library/parts/4/123/file.mkv","Stream":[{"id":3,"streamType":2,"language":"English"},{"id":4,"streamType":3,"codec":"srt","key":"/library/streams/99"}]}]},{"id":8,"Part":[{"key":"/evil"}]}]}]}}`)
		case "/library/streams/99":
			fmt.Fprint(w, "subtitle text")
		case "/library/metadata/5/thumb/12":
			w.Header().Set("Content-Type", "image/jpeg")
			fmt.Fprint(w, "image")
		case "/library/parts/4/123/file.mkv":
			seen++
			if r.Header.Get("Range") != "bytes=0-2" {
				t.Error("range not forwarded")
			}
			w.Header().Set("Content-Range", "bytes 0-2/6")
			w.WriteHeader(206)
			fmt.Fprint(w, "abc")
		default:
			t.Error("unexpected path")
			w.WriteHeader(404)
		}
	}))
	defer upstream.Close()
	a := API{id: "client", http: upstream.Client()}
	s := Server{ClientIdentifier: "id", AccessToken: "server-token", Connections: []Connection{{URI: upstream.URL, Local: true}}}
	d, err := a.PlaybackDetails(context.Background(), s, "5")
	if err != nil || len(d.Versions) != 1 || d.ViewOffset != 1200 || d.Versions[0].Streams[0].Language != "English" || d.ClearLogo != "/library/metadata/5/clearLogo/99" {
		t.Fatal(d, err)
	}
	item, err := a.ItemDetails(context.Background(), s, "5")
	if err != nil || len(item.Media) != 2 || item.Media[0].Width != 1920 || item.Media[0].AudioChannels != 2 || item.ClearLogo != "/library/metadata/5/clearLogo/99" {
		t.Fatal("missing sanitized media information", item, err)
	}
	selected, selectedPart, subs, err := a.SelectPlayback(context.Background(), s, "5", "7")
	if err != nil || len(subs) != 1 || selectedPart == "" || len(selected.Versions) != 1 || selected.Versions[0].Streams[1].Key != "" {
		t.Fatal("subtitle selection", selected, subs, err)
	}
	sr, err := a.OpenSubtitle(context.Background(), s, subs[0].Path, "GET")
	if err != nil {
		t.Fatal(err)
	}
	sb, _ := io.ReadAll(sr.Body)
	sr.Body.Close()
	if string(sb) != "subtitle text" {
		t.Fatal("bad subtitle")
	}
	ir, err := a.OpenImage(context.Background(), s, "/library/metadata/5/thumb/12", "GET")
	if err != nil {
		t.Fatal(err)
	}
	ir.Body.Close()
	if _, err = a.OpenImage(context.Background(), s, "https://bad.example/image", "GET"); err == nil {
		t.Fatal("external image accepted")
	}
	part := selectedPart
	res, err := a.OpenPart(context.Background(), s, part, "GET", "bytes=0-2", "Kodi/22.0")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 206 || string(body) != "abc" || seen != 1 {
		t.Fatal(res.Status, string(body))
	}
	if _, err = a.OpenPart(context.Background(), s, "/library/parts/4/1/../../secret", "GET", "", ""); err == nil {
		t.Fatal("invalid part accepted")
	}
	if _, _, _, err = a.SelectPlayback(context.Background(), s, "5", "8"); err == nil {
		t.Fatal("unsafe media accepted")
	}
	s.ClientIdentifier = "wrong"
	if _, err = a.OpenPart(context.Background(), s, part, "GET", "", ""); err == nil || seen != 1 {
		t.Fatal("identity bypass")
	}
	if strings.Contains(Extension(part), "/") {
		t.Fatal("unsafe extension")
	}
}

type captureTransport func(*http.Request) (*http.Response, error)

func (f captureTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestArtworkCDNNeverGetsToken(t *testing.T) {
	client := &http.Client{Transport: captureTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "metadata-static.plex.tv" || r.Header.Get("X-Plex-Token") != "" {
			t.Error("token sent to CDN")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("image"))}, nil
	})}
	a := API{http: client}
	s := Server{AccessToken: "secret"}
	res, err := a.OpenImage(context.Background(), s, "https://metadata-static.plex.tv/a/b.jpg", "GET")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	for _, u := range []string{"https://metadata-static.plex.tv.evil.test/a.jpg", "http://metadata-static.plex.tv/a.jpg", "https://metadata-static.plex.tv/a.jpg?X-Plex-Token=secret", "https://user@metadata-static.plex.tv/a.jpg", "https://metadata-static.plex.tv/../private"} {
		if ValidImagePath(u) {
			t.Fatal("unsafe image URL accepted")
		}
	}
}

func TestFlexibleStreamNumbers(t *testing.T) {
	var version rawVersion
	err := json.Unmarshal([]byte(`{"id":"7","width":"1920","height":1080,"bitrate":"4000","Part":[{"key":"/library/parts/4/123/file.mkv","Stream":[{"id":"9","streamType":"3","channels":"2","selected":1,"forced":"true","codec":"srt","key":"/library/streams/9"}]}]}`), &version)
	if err != nil || version.ID != 7 || version.Width != 1920 || len(version.Part) != 1 || len(version.Part[0].Stream) != 1 {
		t.Fatal(version, err)
	}
	stream := version.Part[0].Stream[0]
	if stream.ID != 9 || stream.StreamType != 3 || !stream.Selected || !stream.Forced || stream.Key != "/library/streams/9" {
		t.Fatal(stream)
	}
}

func TestExternalSubtitleExt(t *testing.T) {
	cases := map[string]string{
		"srt": "srt", "subrip": "srt", "ass": "ass", "SSA": "ssa",
		"vtt": "vtt", "webvtt": "vtt", "sup": "sup", "pgs": "sup",
		"sub": "sub", "smi": "smi", "unknown": "", "": "",
	}
	for in, want := range cases {
		if got := externalSubtitleExt(in); got != want {
			t.Fatalf("externalSubtitleExt(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMediaInfoContainsNoFilePaths(t *testing.T) {
	var item Item
	err := json.Unmarshal([]byte(`{"ratingKey":"5","type":"movie","title":"Sample","Media":[{"width":"3840","height":2160,"videoCodec":"hevc","audioCodec":"truehd","audioChannels":"8","Part":[{"file":"/private/movie.mkv","key":"/library/parts/secret","Stream":[{"key":"token-secret"}]}]}]}`), &item)
	if err != nil || len(item.Media) != 1 || item.Media[0].Width != 3840 || item.Media[0].AudioChannels != 8 {
		t.Fatal(item, err)
	}
	encoded, err := json.Marshal(item)
	if err != nil || strings.Contains(string(encoded), "/private/") || strings.Contains(string(encoded), "/library/parts/") || strings.Contains(string(encoded), "token-secret") {
		t.Fatal("sensitive media data leaked", err)
	}
}

func TestSetRatingUsesVerifiedServerAndValidRange(t *testing.T) {
	var ratings []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/identity":
			if r.Header.Get("X-Plex-Token") != "" {
				t.Error("identity received token")
			}
			fmt.Fprint(w, `{"MediaContainer":{"machineIdentifier":"machine"}}`)
		case "/:/rate":
			if r.Method != http.MethodPut || r.Header.Get("X-Plex-Token") != "server" || r.URL.Query().Get("key") != "5" || r.URL.Query().Get("identifier") != "com.plexapp.plugins.library" {
				t.Error("invalid rating request")
			}
			ratings = append(ratings, r.URL.Query().Get("rating"))
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
		}
	}))
	defer srv.Close()
	a := API{id: "test", http: srv.Client()}
	s := Server{ClientIdentifier: "machine", AccessToken: "server", Connections: []Connection{{URI: srv.URL, Local: true}}}
	for _, rating := range []int{8, -1} {
		if err := a.SetRating(context.Background(), s, "5", rating); err != nil {
			t.Fatal(err)
		}
	}
	if len(ratings) != 2 || ratings[0] != "8" || ratings[1] != "-1" {
		t.Fatal(ratings)
	}
	if a.SetRating(context.Background(), s, "../5", 8) == nil || a.SetRating(context.Background(), s, "5", 11) == nil {
		t.Fatal("invalid rating accepted")
	}
	s.ClientIdentifier = "other"
	if a.SetRating(context.Background(), s, "5", 8) == nil || len(ratings) != 2 {
		t.Fatal("identity check bypassed")
	}
}

func TestWriteFailureDoesNotReplayOnAnotherEndpoint(t *testing.T) {
	var writes int
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/identity") {
			fmt.Fprint(w, `{"MediaContainer":{"machineIdentifier":"id"}}`)
			return
		}
		writes++
		w.WriteHeader(503)
	}))
	defer ts.Close()
	a := API{id: "test", http: ts.Client()}
	s := Server{ClientIdentifier: "id", AccessToken: "test", Connections: []Connection{{URI: ts.URL}, {URI: ts.URL + "/alternate"}}}
	if a.Timeline(context.Background(), s, "1", "playing", 1, 3) == nil || a.SetRating(context.Background(), s, "1", 8) == nil || a.MarkWatched(context.Background(), s, "1", true) == nil || writes != 3 {
		t.Fatal(writes)
	}
}

func TestPreparePlaybackUsesOneMetadataRead(t *testing.T) {
	const version = `{"id":7,"Part":[{"key":"/library/parts/4/123/file.mkv","Stream":[{"streamType":3,"codec":"srt","key":"/library/streams/99"}]}]}`
	for _, tc := range []struct {
		name     string
		offset   int
		versions string
		ready    bool
	}{
		{"single", 0, version, true}, {"resume", 5000, version, false}, {"multiple", 0, version + "," + strings.Replace(version, "\"id\":7", "\"id\":8", 1), false}, {"unsupported", 0, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/identity":
					fmt.Fprint(w, `{"MediaContainer":{"machineIdentifier":"id"}}`)
				case "/library/metadata/5":
					reads++
					fmt.Fprintf(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"5","type":"movie","viewOffset":%d,"Media":[%s]}]}}`, tc.offset, tc.versions)
				default:
					t.Error("unexpected media request")
				}
			}))
			defer ts.Close()
			a := API{id: "test", http: ts.Client()}
			s := Server{ClientIdentifier: "id", AccessToken: "test", Connections: []Connection{{URI: ts.URL}}}
			_, part, subs, err := a.SelectPlayback(context.Background(), s, "5", "")
			if err != nil || reads != 1 || (part != "") != tc.ready || (len(subs) == 1) != tc.ready {
				t.Fatal(err, reads, part, subs)
			}
		})
	}
}

func TestVideoRange(t *testing.T) {
	for field, want := range map[string]string{
		`"DOVIPresent":true,"DOVIProfile":5,"colorTrc":"smpte2084"`: "Dolby Vision",
		`"colorTrc":"smpte2084","displayTitle":"4K HDR10"`:          "HDR10",
		`"colorTrc":"arib-std-b67"`:                                 "HLG",
		`"bitDepth":10,"displayTitle":"4K"`:                         "",
	} {
		var info MediaInfo
		err := json.Unmarshal([]byte(`{"Part":[{"Stream":[{"streamType":1,`+field+`}]}]}`), &info)
		if err != nil || info.DynamicRange != want {
			t.Fatal(field, info, err)
		}
	}
}

func TestPlaybackDetailsPopulatesVersionDynamicRangeAndAudio(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/identity":
			fmt.Fprint(w, `{"MediaContainer":{"machineIdentifier":"id"}}`)
		case "/library/metadata/42":
			fmt.Fprint(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"42","type":"movie","title":"DV Sample","Media":[{"id":9,"container":"mkv","width":3840,"height":2160,"videoCodec":"hevc","audioCodec":"truehd","audioProfile":"atmos","audioChannels":8,"Part":[{"key":"/library/parts/9/1/dv.mkv","Stream":[{"id":1,"streamType":1,"DOVIPresent":true,"DOVIProfile":7,"colorTrc":"smpte2084"},{"id":2,"streamType":2,"codec":"truehd","profile":"atmos","channels":8,"language":"English"}]}]}]}]}}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	a := API{id: "test", http: srv.Client()}
	s := Server{ClientIdentifier: "id", AccessToken: "tok", Connections: []Connection{{URI: srv.URL, Local: true}}}
	d, err := a.PlaybackDetails(context.Background(), s, "42")
	if err != nil || len(d.Versions) != 1 {
		t.Fatal(d, err)
	}
	v := d.Versions[0]
	if v.DynamicRange != "Dolby Vision" || v.DVProfile != 7 || v.AudioProfile != "atmos" || v.AudioChannels != 8 {
		t.Fatalf("version metadata missing HDR/DV/audio: %+v", v)
	}
}

func TestCreditsPartialBatchDoesNotAbort(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/identity":
			fmt.Fprint(w, `{"MediaContainer":{"machineIdentifier":"id"}}`)
		case "/library/metadata/1,2":
			// Only key "1" exists; key "2" was deleted/merged on Plex.
			fmt.Fprint(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"1","type":"movie","title":"Still Here","Role":[{"tag":"Actor","tagKey":"p1"}]}]}}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	a := API{id: "test", http: srv.Client()}
	s := Server{ClientIdentifier: "id", AccessToken: "tok", Connections: []Connection{{URI: srv.URL, Local: true}}}
	items, err := a.Credits(context.Background(), s, []string{"1", "2"})
	if err != nil || len(items) != 1 || items[0].RatingKey != "1" {
		t.Fatalf("partial batch should return surviving items without aborting: items=%+v err=%v", items, err)
	}
}

func TestOpenPartAndSubtitleRedirectsAndSSRFGuard(t *testing.T) {
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Plex-Token") != "" || r.Header.Get("X-Plex-Client-Identifier") != "" {
			t.Errorf("leaked Plex headers to cross-origin CDN: %v", r.Header)
		}
		if r.URL.Path == "/sub.srt" {
			fmt.Fprint(w, "redirected-subtitle")
			return
		}
		w.WriteHeader(404)
	}))
	defer cdn.Close()

	var gotPartUA string
	plexSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/identity" {
			fmt.Fprint(w, `{"MediaContainer":{"machineIdentifier":"id"}}`)
			return
		}
		if r.Header.Get("X-Plex-Token") != "secret-tok" {
			t.Errorf("missing token on Plex request %s", r.URL.Path)
		}
		switch r.URL.Path {
		case "/library/parts/1/2/cloud.mkv":
			gotPartUA = r.Header.Get("User-Agent")
			w.Header().Set("Location", cdn.URL+"/video.mkv?sign=abc")
			w.WriteHeader(http.StatusTemporaryRedirect)
		case "/library/parts/1/2/evil.mkv":
			w.Header().Set("Location", "file:///etc/passwd")
			w.WriteHeader(http.StatusFound)
		case "/library/streams/88.srt":
			w.Header().Set("Location", cdn.URL+"/sub.srt")
			w.WriteHeader(http.StatusFound)
		default:
			w.WriteHeader(404)
		}
	}))
	defer plexSrv.Close()

	client := plexSrv.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	a := API{id: "cid", http: client, verified: &endpointCache{}}
	s := Server{ClientIdentifier: "id", AccessToken: "secret-tok", Connections: []Connection{{URI: plexSrv.URL, Local: true}}}

	res, err := a.OpenPart(context.Background(), s, "/library/parts/1/2/cloud.mkv", "GET", "bytes=0-1023", "Kodi/22.0-ARM64")
	if err != nil {
		t.Fatal("OpenPart 307 failed:", err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusTemporaryRedirect || res.Header.Get("Location") != cdn.URL+"/video.mkv?sign=abc" {
		t.Fatalf("unexpected redirect response: status=%d loc=%q", res.StatusCode, res.Header.Get("Location"))
	}
	if gotPartUA != "Kodi/22.0-ARM64" {
		t.Fatalf("User-Agent not forwarded to Plex: got %q", gotPartUA)
	}

	// Unsafe non-HTTP redirect scheme MUST be rejected.
	if _, err := a.OpenPart(context.Background(), s, "/library/parts/1/2/evil.mkv", "GET", "", "Kodi/22.0"); err == nil {
		t.Fatal("expected file:// redirect Location to be rejected")
	}
	// Remote server redirecting to loopback MUST be rejected.
	remURL, _ := http.NewRequest("GET", "https://plex.example.com:32400/library/parts/1/2/a.mkv", nil)
	if _, ok := resolveRedirectURL(remURL.URL, "http://127.0.0.1:8080/jsonrpc"); ok {
		t.Fatal("expected remote->loopback redirect to be blocked")
	}

	// OpenSubtitle follows cross-origin 302 after stripping X-Plex-* headers.
	subRes, err := a.OpenSubtitle(context.Background(), s, "/library/streams/88.srt", "GET")
	if err != nil {
		t.Fatal("OpenSubtitle 302 failed:", err)
	}
	subBytes, _ := io.ReadAll(subRes.Body)
	subRes.Body.Close()
	if string(subBytes) != "redirected-subtitle" {
		t.Fatalf("unexpected subtitle body %q", string(subBytes))
	}

	// Same-hostname redirect to a different unverified port or HTTPS->HTTP downgrade MUST NOT forward X-Plex-Token!
	unverifiedPort := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Plex-Token") != "" {
			t.Errorf("leaked X-Plex-Token to unverified port/downgrade: %v", r.Header)
		}
		w.WriteHeader(200)
	}))
	defer unverifiedPort.Close()
	fromHTTPS, _ := http.NewRequest("GET", plexSrv.URL+"/library/parts/1/2/a.mkv", nil)
	targetDowngrade, _ := resolveRedirectURL(fromHTTPS.URL, unverifiedPort.URL+"/library/parts/1/2/a.mkv")
	if a.allowTokenRedirect(context.Background(), s, fromHTTPS.URL, targetDowngrade) {
		t.Fatal("HTTPS->HTTP downgrade allowed X-Plex-Token forwarding")
	}
}
