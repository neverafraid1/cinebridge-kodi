package main

import (
	"container/list"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
	"github.com/neverafraid1/cinebridge-kodi/internal/posters"
	"github.com/neverafraid1/cinebridge-kodi/internal/progress"
	"github.com/neverafraid1/cinebridge-kodi/internal/store"
)

type imageSource interface {
	OpenImage(context.Context, media.Server, string, string) (*http.Response, error)
}
type localImages struct {
	browseAPI
	dir string
}

// Only resolve an artwork endpoint if Kodi actually requests the image.
func (a localImages) OpenImage(ctx context.Context, srv media.Server, path, method string) (*http.Response, error) {
	current, e := readSession(a.dir)
	if e != nil || current.Scope != a.scope || current.LastServer != srv.ClientIdentifier || current.Token == "" {
		return nil, media.ErrUnavailable
	}
	servers, e := a.Servers(ctx, current.Token)
	if e != nil {
		return nil, e
	}
	for _, s := range servers {
		if s.ClientIdentifier == srv.ClientIdentifier {
			return a.Provider.OpenImage(ctx, s, path, method)
		}
	}
	return nil, media.ErrUnavailable
}
func (p *player) artwork(dir string, s session) imageSource {
	prov, err := openProvider(s)
	if err != nil {
		return nil
	}
	return localImages{browseAPI{Provider: prov, cache: p.discovery, scope: s.Scope}, dir}
}

type mediaSource interface {
	OpenPart(context.Context, media.Server, string, string, string) (*http.Response, error)
	OpenImage(context.Context, media.Server, string, string) (*http.Response, error)
	OpenSubtitle(context.Context, media.Server, string, string) (*http.Response, error)
	PlaybackDetails(context.Context, media.Server, string) (media.PlaybackDetails, error)
	Timeline(context.Context, media.Server, string, string, int64, int64) error
}
type playbackSession struct {
	server    media.Server
	api       mediaSource
	part, key string
	duration  int64
	scope     string
	base      progress.Snapshot
	lastSeq   int64
	subtitles []media.Subtitle
	cancel    context.CancelFunc
	ctx       context.Context
	expires   time.Time
}
type imageSession struct {
	scope   string
	node    *list.Element
	server  media.Server
	api     imageSource
	path    string
	expires time.Time
	ctx     context.Context
}
type player struct {
	posters    *posters.Cache
	preload    atomic.Bool
	paused     atomic.Bool
	posterWake chan struct{}
	discovery  *discovery
	imageSlots chan struct{}
	logoSlots  chan struct{}
	locks      itemLocks
	retired    map[string]*playbackSession
	db         *store.Store
	order      list.List
	images     map[string]imageSession

	imageCtx    context.Context
	imageCancel context.CancelFunc
	mu          sync.Mutex
	sessions    map[string]*playbackSession
	listener    net.Listener
	server      *http.Server
}

// Keep loopback URLs stable across restarts when possible. The port is
// optional and never participates in locating a poster on disk.
func listenLocal(dir string) (net.Listener, error) {
	file := filepath.Join(dir, "proxy.port")
	if dir != "" {
		if b, e := os.ReadFile(file); e == nil {
			if port, e := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 16); e == nil && port >= 1024 {
				if l, e := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port)); e == nil {
					return l, nil
				}
			}
		}
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err == nil && dir != "" {
		// A failed port save must not prevent playback.
		if f, e := os.CreateTemp(dir, ".proxy-port-"); e == nil {
			_, writeErr := fmt.Fprintln(f, l.Addr().(*net.TCPAddr).Port)
			if closeErr := f.Close(); writeErr == nil && closeErr == nil {
				_ = os.Rename(f.Name(), file)
			}
			_ = os.Remove(f.Name())
		}
	}
	return l, err
}

func newPlayer(db *store.Store, dir string) (*player, error) {
	l, err := listenLocal(dir)
	if err != nil {
		return nil, err
	}
	imageCtx, imageCancel := context.WithCancel(context.Background())
	p := &player{posters: posters.New(dir), posterWake: make(chan struct{}, 1), imageSlots: make(chan struct{}, 3), logoSlots: make(chan struct{}, 4), db: db, listener: l, sessions: map[string]*playbackSession{}, images: map[string]imageSession{}, imageCtx: imageCtx, imageCancel: imageCancel}
	p.preload.Store(os.Getenv("CINEBRIDGE_PREFETCH_POSTERS") == "1")
	p.server = &http.Server{Handler: http.HandlerFunc(p.serveHTTP), IdleTimeout: 4 * time.Second, ReadHeaderTimeout: 5 * time.Second}
	go p.server.Serve(&cappedListener{Listener: l, slots: make(chan struct{}, 12), done: make(chan struct{})})
	return p, nil
}
func (p *player) clear() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.retired = nil
	for id, s := range p.sessions {
		s.cancel()
		delete(p.sessions, id)
	}
}
func (p *player) clearImages() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.imageCancel()
	p.imageCtx, p.imageCancel = context.WithCancel(context.Background())
	p.order.Init()
	p.images = map[string]imageSession{}
}

// Caller holds p.mu.
func (p *player) dropImage(id string) {
	img := p.images[id]
	delete(p.images, id)
	p.order.Remove(img.node)
}
func imageID(scope, server, path string) string {
	return imageIDFor(nil, scope, server, path)
}
func imageIDFor(api imageSource, scope, server, path string) string {
	if scope == "" || server == "" {
		return ""
	}
	if v, ok := api.(interface{ ValidImagePath(string) bool }); ok {
		if !v.ValidImagePath(path) {
			return ""
		}
	} else if !validImagePath(path) {
		return ""
	}
	// Scope is a fresh random secret on every login. The image path includes
	// its revision. Do not expose either value or any server token.
	mac := hmac.New(sha256.New, []byte(scope))
	mac.Write([]byte(server + "\x00" + path))
	return fmt.Sprintf("%x", mac.Sum(nil)[:16])
}
func (p *player) image(scope string, api imageSource, s media.Server, path string) string {
	if api == nil {
		return ""
	}
	id := imageIDFor(api, scope, s.ClientIdentifier, path)
	if id == "" {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if img, ok := p.images[id]; ok && time.Now().After(img.expires) {
		p.dropImage(id)
	}
	node := p.images[id].node
	if node == nil {
		if len(p.images) >= 20000 {
			p.dropImage(p.order.Front().Value.(string))
		}
		node = p.order.PushBack(id)
	} else {
		p.order.MoveToBack(node)
	}
	p.images[id] = imageSession{scope: scope, node: node, server: s, api: api, path: path, expires: time.Now().Add(24 * time.Hour), ctx: p.imageCtx}
	return "http://" + p.listener.Addr().String() + "/image/" + id
}
func (p *player) decorate(scope string, api imageSource, s media.Server, item *media.Item) {
	if item.ClearLogo == "" && p.db != nil {
		parentKey := ""
		if item.Type == "episode" && item.GrandparentRatingKey != "" {
			parentKey = item.GrandparentRatingKey
		} else if item.Type == "season" && item.ParentRatingKey != "" {
			parentKey = item.ParentRatingKey
		}
		if parentKey != "" {
			if parent, err := p.db.Item(context.Background(), scope, s.ClientIdentifier, parentKey); err == nil && parent.ClearLogo != "" {
				item.ClearLogo = parent.ClearLogo
			}
		}
	}
	item.Thumb = p.image(scope, api, s, item.Thumb)
	item.ClearLogo = p.image(scope, api, s, item.ClearLogo)
	item.Composite = p.image(scope, api, s, item.Composite)
	item.Art = p.image(scope, api, s, item.Art)
	item.ParentThumb = p.image(scope, api, s, item.ParentThumb)
	item.GrandparentThumb = p.image(scope, api, s, item.GrandparentThumb)
	item.ParentArt = p.image(scope, api, s, item.ParentArt)
	item.GrandparentArt = p.image(scope, api, s, item.GrandparentArt)
	for _, group := range item.CreditGroups() {
		for i := range group {
			group[i].Thumb = p.image(scope, api, s, group[i].Thumb)
		}
	}
}
func (p *player) close() { p.clear(); p.clearImages(); p.server.Close() }
func (p *player) add(parent context.Context, api mediaSource, s media.Server, part, key, scope string, details media.PlaybackDetails, subtitles []media.Subtitle) (string, string, error) {
	id, err := randomID()
	if err != nil {
		return "", "", err
	}
	ctx, cancel := context.WithCancel(parent)
	p.mu.Lock()
	// Revoke the previous stream immediately. Keep recent event targets until
	// Kodi's asynchronous stop callback arrives, without retaining stream access.
	now := time.Now()
	for old, ps := range p.retired {
		if now.After(ps.expires) {
			delete(p.retired, old)
		}
	}
	for old, ps := range p.sessions {
		ps.cancel()
		delete(p.sessions, old)
		if p.retired == nil {
			p.retired = make(map[string]*playbackSession)
		}
		ps.expires = now.Add(2 * time.Minute)
		p.retired[old] = ps
	}
	p.sessions[id] = &playbackSession{server: s, api: api, part: part, key: key, duration: details.Duration, subtitles: subtitles, scope: scope, base: progress.Snapshot{Offset: details.ViewOffset, Count: details.ViewCount, LastViewed: details.LastViewedAt}, cancel: cancel, ctx: ctx, expires: time.Now().Add(12 * time.Hour)}
	p.mu.Unlock()
	return id, "http://" + p.listener.Addr().String() + "/play/" + id + media.Extension(part), nil
}
func (p *player) eventTarget(id string) *playbackSession {
	p.mu.Lock()
	defer p.mu.Unlock()
	ps := p.sessions[id]
	if ps == nil {
		ps = p.retired[id]
	}
	if ps != nil && time.Now().Before(ps.expires) {
		return ps
	}
	return nil
}
func (p *player) end(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if ps := p.sessions[id]; ps != nil {
		ps.cancel()
		delete(p.sessions, id)
	}
	delete(p.retired, id)
}
func (p *player) get(id string) *playbackSession {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.sessions[id]
	if s != nil && time.Now().After(s.expires) {
		s.cancel()
		delete(p.sessions, id)
		return nil
	}
	return s
}
func (p *player) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" && r.Method != "HEAD" {
		http.Error(w, "method not allowed", 405)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/image/") {
		id := strings.TrimPrefix(r.URL.Path, "/image/")
		p.mu.Lock()
		image, ok := p.images[id]
		if ok && time.Now().After(image.expires) {
			p.dropImage(id)
			ok = false
		}
		p.mu.Unlock()
		if !ok || r.URL.RawQuery != "" {
			http.NotFound(w, r)
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		defer context.AfterFunc(image.ctx, cancel)()
		isLogo := strings.Contains(image.path, "/clearLogo/")
		if checker, ok := image.api.(interface{ IsLogoPath(string) bool }); ok {
			isLogo = checker.IsLogoPath(image.path)
		}
		if isLogo {
			if file, err := os.Open(p.posters.LogoPath(image.scope, image.server.ClientIdentifier, id)); err == nil {
				defer file.Close()
				if info, e := file.Stat(); e == nil && info.Mode().IsRegular() && info.Size() > 0 {
					var head [512]byte
					n, _ := file.Read(head[:])
					_, _ = file.Seek(0, io.SeekStart)
					w.Header().Set("Content-Type", http.DetectContentType(head[:n]))
					w.Header().Set("X-Content-Type-Options", "nosniff")
					w.Header().Set("Cache-Control", "private, max-age=86400")
					http.ServeContent(w, r, "logo.png", info.ModTime(), file)
					return
				}
			}
			select {
			case p.logoSlots <- struct{}{}:
				defer func() { <-p.logoSlots }()
			case <-ctx.Done():
				return
			}
			res, err := image.api.OpenImage(ctx, image.server, image.path, r.Method)
			if err != nil {
				http.Error(w, "image unavailable", 502)
				return
			}
			defer res.Body.Close()
			for _, key := range []string{"Content-Type", "Content-Length", "ETag", "Last-Modified"} {
				if value := res.Header.Get(key); value != "" {
					w.Header().Set(key, value)
				}
			}
			w.Header().Set("Cache-Control", "private, max-age=86400")
			if r.Method == "GET" && res.StatusCode == 200 {
				data, readErr := io.ReadAll(io.LimitReader(res.Body, (2<<20)+1))
				if readErr == nil && len(data) > 0 && len(data) <= 2<<20 {
					_ = p.posters.SaveLogo(image.scope, image.server.ClientIdentifier, id, data)
					w.Header().Set("Content-Length", strconv.Itoa(len(data)))
					w.WriteHeader(200)
					_, _ = w.Write(data)
					return
				}
				w.WriteHeader(res.StatusCode)
				if len(data) > 0 {
					_, _ = w.Write(data)
				}
				_, _ = io.Copy(w, res.Body)
				return
			}
			w.WriteHeader(res.StatusCode)
			return
		}
		isPoster := strings.Contains(image.path, "/thumb/")
		if checker, ok := image.api.(interface{ IsPosterPath(string) bool }); ok {
			isPoster = checker.IsPosterPath(image.path)
		}
		if isPoster {
			if file, err := os.Open(p.posters.Path(image.scope, image.server.ClientIdentifier, id)); err == nil {
				defer file.Close()
				if info, e := file.Stat(); e == nil && info.Mode().IsRegular() && info.Size() > 0 {
					w.Header().Set("Content-Type", "image/jpeg")
					w.Header().Set("Cache-Control", "private, max-age=3600")
					http.ServeContent(w, r, "poster.jpg", info.ModTime(), file)
					return
				}
			}
		}
		select {
		case p.imageSlots <- struct{}{}:
			defer func() { <-p.imageSlots }()
		case <-ctx.Done():
			return
		}
		res, err := image.api.OpenImage(ctx, image.server, image.path, r.Method)
		if err != nil {
			http.Error(w, "image unavailable", 502)
			return
		}
		defer res.Body.Close()
		for _, key := range []string{"Content-Type", "Content-Length", "ETag", "Last-Modified"} {
			if value := res.Header.Get(key); value != "" {
				w.Header().Set(key, value)
			}
		}
		w.Header().Set("Cache-Control", "private, max-age=3600")
		w.WriteHeader(res.StatusCode)
		if r.Method == "GET" {
			io.Copy(w, res.Body)
		}
		return
	}
	if strings.HasPrefix(r.URL.Path, "/subtitle/") {
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/subtitle/"), "/")
		if len(parts) != 2 || r.URL.RawQuery != "" {
			http.NotFound(w, r)
			return
		}
		ps := p.get(parts[0])
		if ps == nil {
			http.NotFound(w, r)
			return
		}
		dot := strings.IndexByte(parts[1], '.')
		if dot <= 0 {
			http.NotFound(w, r)
			return
		}
		index, err := strconv.Atoi(parts[1][:dot])
		if err != nil || index < 0 || index >= len(ps.subtitles) || parts[1] != subtitleName(index, ps.subtitles[index]) {
			http.NotFound(w, r)
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		defer context.AfterFunc(ps.ctx, cancel)()
		res, err := ps.api.OpenSubtitle(ctx, ps.server, ps.subtitles[index].Path, r.Method)
		if err != nil {
			http.Error(w, "subtitle unavailable", 502)
			return
		}
		defer res.Body.Close()
		for _, key := range []string{"Content-Type", "Content-Length"} {
			if value := res.Header.Get(key); value != "" {
				w.Header().Set(key, value)
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(res.StatusCode)
		if r.Method == "GET" {
			io.Copy(w, res.Body)
		}
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/play/")
	if len(id) < 32 || r.URL.RawQuery != "" {
		http.NotFound(w, r)
		return
	}
	id = id[:32]
	s := p.get(id)
	if s == nil || r.URL.Path != "/play/"+id+media.Extension(s.part) {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer context.AfterFunc(s.ctx, cancel)()
	res, err := s.api.OpenPart(ctx, s.server, s.part, r.Method, r.Header.Get("Range"))
	if err != nil {
		http.Error(w, "media unavailable", 502)
		return
	}
	defer res.Body.Close()
	for _, key := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "Last-Modified", "ETag"} {
		if v := res.Header.Get(key); v != "" {
			w.Header().Set(key, v)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(res.StatusCode)
	if r.Method == "GET" {
		io.Copy(w, res.Body)
	}
}
func (p *player) selectedServer(ctx context.Context, s session, id string) (media.Provider, media.Server, error) {
	api, err := openProvider(s)
	if err != nil {
		return nil, media.Server{}, media.ErrUnavailable
	}
	if s.Token == "" || s.LastServer == "" || s.LastServer != id {
		return api, media.Server{}, media.ErrUnavailable
	}
	servers, err := (browseAPI{Provider: api, cache: p.discovery, scope: s.Scope}).Servers(ctx, s.Token)
	if err != nil {
		return api, media.Server{}, err
	}
	for _, srv := range servers {
		if srv.ClientIdentifier == id {
			return api, srv, nil
		}
	}
	return api, media.Server{}, media.ErrUnavailable
}

func (p *player) playingItem(scope, server, key string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, active := range p.sessions {
		if active.scope == scope && active.server.ClientIdentifier == server && active.key == key && time.Now().Before(active.expires) {
			return true
		}
	}
	return false
}

func comparisonID(r progress.Record, remote media.PlaybackDetails) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s/%d/%d/%d/%d/%d", r.ID, r.Seq, r.Offset, remote.ViewOffset, remote.ViewCount, remote.LastViewedAt))))
}
func (p *player) command(ctx context.Context, dir string, request serviceRequest) any {
	s, err := readSession(dir)
	if err != nil {
		return map[string]any{"status": "storage_error"}
	}

	key := ""
	switch request.Action {
	case "play_prepare", "watch_mark", "rating_set":
		if len(request.Args) >= 2 {
			key = request.Args[1]
		}
	case "play_event":
		if len(request.Args) > 0 {
			if ps := p.eventTarget(request.Args[0]); ps != nil {
				key = ps.key
			} else {
				return map[string]any{"status": "invalid"}
			}
		}
	case "progress_resolve":
		if len(request.Args) > 0 {
			r, e := p.db.Pending(ctx, request.Args[0])
			if e != nil {
				return map[string]any{"status": "invalid"}
			}
			key = r.Key
		}
	}
	if key != "" {
		release, e := p.locks.acquire(ctx, mediaKey{s.Scope, s.LastServer, key})
		if e != nil {
			return map[string]any{"status": "cancelled"}
		}
		defer release()
	}
	if request.Action == "rating_set" {
		if len(request.Args) != 3 {
			return map[string]any{"status": "invalid"}
		}
		rating, e := strconv.Atoi(request.Args[2])
		if e != nil || rating < -1 || rating > 10 {
			return map[string]any{"status": "invalid"}
		}
		api, srv, e := p.selectedServer(ctx, s, request.Args[0])
		if e != nil || api.SetRating(ctx, srv, request.Args[1], rating) != nil {
			return map[string]any{"status": "unavailable"}
		}
		if p.db.UpdateUserRating(ctx, s.Scope, s.LastServer, request.Args[1], rating) != nil {
			return map[string]any{"status": "saved_cache_error"}
		}
		return map[string]any{"status": "ok"}
	}
	if request.Action == "watch_mark" {
		if len(request.Args) != 3 || (request.Args[2] != "watched" && request.Args[2] != "unwatched") {
			return map[string]any{"status": "invalid"}
		}
		api, srv, e := p.selectedServer(ctx, s, request.Args[0])
		if e != nil {
			return map[string]any{"status": "unavailable"}
		}
		if p.playingItem(s.Scope, s.LastServer, request.Args[1]) {
			return map[string]any{"status": "busy"}
		}
		pending, e := p.db.PendingForScope(ctx, s.Scope, s.LastServer)
		if e != nil {
			return map[string]any{"status": "storage_error"}
		}
		for _, r := range pending {
			if r.Key == request.Args[1] {
				if p.db.Conflict(ctx, r.ID) != nil {
					return map[string]any{"status": "storage_error"}
				}
			}
		}
		if e = api.MarkWatched(ctx, srv, request.Args[1], request.Args[2] == "watched"); e != nil {
			return map[string]any{"status": "unavailable"}
		}
		item, e := api.ItemDetails(ctx, srv, request.Args[1])
		if e == nil {
			p.db.UpdateWatchState(ctx, s.Scope, s.LastServer, item.RatingKey, progress.Snapshot{Offset: item.ViewOffset, Count: item.ViewCount, LastViewed: item.LastViewedAt})
		}
		return map[string]any{"status": "ok"}
	}
	if request.Action == "item_details" {
		if len(request.Args) != 2 || !media.ValidKey(request.Args[1]) {
			return map[string]any{"status": "invalid"}
		}
		if s.Token != "" && request.Args[0] == s.LastServer {
			if item, e := p.db.Item(ctx, s.Scope, s.LastServer, request.Args[1]); e == nil {
				if art := p.artwork(dir, s); art != nil {
					p.decorate(s.Scope, art, media.Server{Provider: s.providerKind(), ClientIdentifier: s.LastServer}, &item)
				}
				return map[string]any{"status": "item_details", "item": item}
			} else if e != store.ErrMissing {
				return map[string]any{"status": "storage_error"}
			}
		}
		api, srv, e := p.selectedServer(ctx, s, request.Args[0])
		if e != nil {
			return map[string]any{"status": "unavailable"}
		}
		item, e := api.ItemDetails(ctx, srv, request.Args[1])
		if e != nil {
			return map[string]any{"status": "unavailable"}
		}
		p.decorate(s.Scope, api, srv, &item)
		return map[string]any{"status": "item_details", "item": item}
	}
	if request.Action == "play_options" {
		if len(request.Args) != 2 {
			return view{Status: "invalid"}
		}
		api, srv, e := p.selectedServer(ctx, s, request.Args[0])
		if e != nil {
			return view{Status: "unavailable"}
		}
		d, e := api.PlaybackDetails(ctx, srv, request.Args[1])
		if e != nil {
			return view{Status: "unavailable"}
		}
		logo := d.ClearLogo
		if logo == "" && d.Type == "episode" && d.GrandparentRatingKey != "" {
			if p.db != nil {
				if parent, err := p.db.Item(ctx, s.Scope, s.LastServer, d.GrandparentRatingKey); err == nil && parent.ClearLogo != "" {
					logo = parent.ClearLogo
				}
			}
			if logo == "" {
				if parent, err := api.ItemDetails(ctx, srv, d.GrandparentRatingKey); err == nil {
					logo = parent.ClearLogo
				}
			}
		}
		out := map[string]any{"status": "play_options", "versions": d.Versions}
		if proxied := p.image(s.Scope, api, srv, logo); proxied != "" {
			out["clearLogo"] = proxied
		}
		return out
	}
	if request.Action == "play_prepare" {
		if len(request.Args) != 2 && len(request.Args) != 3 {
			return map[string]any{"status": "invalid"}
		}
		var version int64
		if len(request.Args) == 3 {
			version, err = strconv.ParseInt(request.Args[2], 10, 64)
			if err != nil || version <= 0 {
				return map[string]any{"status": "invalid"}
			}
		}
		api, srv, e := p.selectedServer(ctx, s, request.Args[0])
		if e != nil {
			return map[string]any{"status": "unavailable"}
		}
		details, part, subtitles, e := api.SelectPlayback(ctx, srv, request.Args[1], version)
		if e != nil {
			return map[string]any{"status": "unsupported"}
		}
		if part == "" {
			return map[string]any{"status": "play_details", "details": details}
		}
		id, endpoint, e := p.add(context.Background(), api, srv, part, details.RatingKey, s.Scope, details, subtitles)
		if e != nil {
			return map[string]any{"status": "unavailable"}
		}
		var subtitleURLs []string
		for i, sub := range subtitles {
			subtitleURLs = append(subtitleURLs, "http://"+p.listener.Addr().String()+"/subtitle/"+id+"/"+subtitleName(i, sub))
		}
		var streams []media.Stream
		if version == 0 && len(details.Versions) == 1 {
			streams = details.Versions[0].Streams
		} else {
			for _, v := range details.Versions {
				if v.ID == version {
					streams = v.Streams
					break
				}
			}
		}
		return map[string]any{"streams": streams, "status": "prepared", "id": id, "url": endpoint, "duration": details.Duration, "offset": details.ViewOffset, "subtitles": subtitleURLs}
	}
	if request.Action == "play_event" {
		if len(request.Args) != 4 {
			return map[string]any{"status": "invalid"}
		}
		ps := p.eventTarget(request.Args[0])
		if ps == nil || ps.scope != s.Scope || ps.server.ClientIdentifier != s.LastServer {
			return map[string]any{"status": "invalid"}
		}
		state := request.Args[1]
		offset, e1 := strconv.ParseInt(request.Args[2], 10, 64)
		seq, e2 := strconv.ParseInt(request.Args[3], 10, 64)
		if e1 != nil || e2 != nil || (state != "playing" && state != "paused" && state != "stopped") || offset < 0 || ps.duration <= 0 {
			return map[string]any{"status": "invalid"}
		}
		if seq <= ps.lastSeq {
			return map[string]any{"status": "invalid"}
		}
		if state == "stopped" {
			defer p.end(request.Args[0])
		}
		offset = min(offset, ps.duration)
		record := progress.Record{ID: request.Args[0], Scope: ps.scope, Server: ps.server.ClientIdentifier, Key: ps.key, State: state, Offset: offset, Duration: ps.duration, Seq: seq, Base: ps.base}
		pending, e := p.db.Queue(ctx, record)
		if e != nil {
			return map[string]any{"status": "storage_error"}
		}
		ps.lastSeq = seq
		if pending.Conflict {
			return map[string]any{"status": "conflict"}
		}
		remote, e := ps.api.PlaybackDetails(ctx, ps.server, ps.key)
		if e != nil {
			return map[string]any{"status": "pending"}
		}
		observed := progress.Snapshot{Offset: remote.ViewOffset, Count: remote.ViewCount, LastViewed: remote.LastViewedAt}
		if !observed.Equal(pending.Base) {
			p.db.Conflict(ctx, record.ID)
			return map[string]any{"status": "conflict"}
		}
		if e = ps.api.Timeline(ctx, ps.server, ps.key, pending.State, pending.Offset, pending.Duration); e != nil {
			p.db.Conflict(context.Background(), record.ID)
			return map[string]any{"status": "conflict"}
		}
		remote, e = ps.api.PlaybackDetails(ctx, ps.server, ps.key)
		if e != nil {
			p.db.Conflict(context.Background(), record.ID)
			return map[string]any{"status": "conflict"}
		}
		ps.base = progress.Snapshot{Offset: remote.ViewOffset, Count: remote.ViewCount, LastViewed: remote.LastViewedAt}
		if e = p.db.UpdateWatchState(ctx, ps.scope, ps.server.ClientIdentifier, ps.key, ps.base); e != nil {
			return map[string]any{"status": "storage_error"}
		}
		if e = p.db.Ack(ctx, record.ID, pending.Seq); e != nil {
			return map[string]any{"status": "storage_error"}
		}
		return map[string]any{"status": "ok"}
	}
	if request.Action == "progress_compare" {
		if len(request.Args) != 1 {
			return map[string]any{"status": "invalid"}
		}
		r, e := p.db.Pending(ctx, request.Args[0])
		if e != nil || r.Scope != s.Scope || r.Server != s.LastServer {
			return map[string]any{"status": "invalid"}
		}
		api, srv, e := p.selectedServer(ctx, s, r.Server)
		if e != nil {
			return map[string]any{"status": "unavailable"}
		}
		info, e := api.PlaybackDetails(ctx, srv, r.Key)
		if e != nil {
			return map[string]any{"status": "unavailable"}
		}
		return map[string]any{"status": "progress_compare", "revision": comparisonID(r, info), "title": info.Title, "local": r.Offset, "remote": info.ViewOffset, "remoteWatched": info.ViewCount > 0}
	}
	if request.Action == "progress_resolve" {
		if len(request.Args) != 3 {
			return map[string]any{"status": "invalid"}
		}
		r, e := p.db.Pending(ctx, request.Args[0])
		if e != nil || r.Scope != s.Scope || r.Server != s.LastServer {
			return map[string]any{"status": "invalid"}
		}
		api, srv, e := p.selectedServer(ctx, s, r.Server)
		if e != nil {
			return map[string]any{"status": "unavailable"}
		}
		info, e := api.PlaybackDetails(ctx, srv, r.Key)
		if e != nil {
			return map[string]any{"status": "unavailable"}
		}
		if comparisonID(r, info) != request.Args[2] || p.playingItem(r.Scope, r.Server, r.Key) {
			return map[string]any{"status": "changed"}
		}
		switch request.Args[1] {
		case "remote":
			if p.db.Ack(ctx, r.ID, r.Seq) != nil {
				return map[string]any{"status": "storage_error"}
			}
		case "local":
			if e = api.Timeline(ctx, srv, r.Key, "stopped", r.Offset, r.Duration); e != nil {
				return map[string]any{"status": "unavailable"}
			}
			if p.db.Ack(ctx, r.ID, r.Seq) != nil {
				return map[string]any{"status": "storage_error"}
			}
		default:
			return map[string]any{"status": "invalid"}
		}
	}
	if request.Action == "progress_pending" || request.Action == "progress_resolve" {
		records, e := p.db.PendingForScope(ctx, s.Scope, s.LastServer)
		if e != nil {
			return map[string]any{"status": "storage_error"}
		}
		return map[string]any{"status": "progress_pending", "records": records}
	}

	return map[string]any{"status": "invalid"}
}

func subtitleName(index int, sub media.Subtitle) string {
	lang := strings.ToLower(sub.Language)
	if len(lang) < 2 || len(lang) > 3 {
		lang = "und"
	}
	for _, c := range lang {
		if c < 'a' || c > 'z' {
			lang = "und"
			break
		}
	}
	suffix := ""
	if sub.Forced {
		suffix = ".forced"
	}
	return strconv.Itoa(index) + "." + lang + suffix + "." + sub.Extension
}
