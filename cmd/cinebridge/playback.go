package main

import (
	"container/list"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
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
	ValidImagePath(string) bool
}
type localImages struct {
	browseAPI
	dir string
}

// Only resolve an artwork endpoint if Kodi actually requests the image.
func (a localImages) OpenImage(ctx context.Context, srv media.Server, path, method string) (*http.Response, error) {
	// Public metadata CDN assets never require reading session.json or contacting cloud discovery.
	if strings.HasPrefix(path, "https://") {
		return a.Provider.OpenImage(ctx, srv, path, method)
	}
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
func (p *player) artwork(dir string, s session, prov media.Provider) imageSource {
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
	kind    media.ImageKind
	expires time.Time
	ctx     context.Context
}
type logoFlight struct {
	done chan struct{}
	path string
}

type player struct {
	posters    *posters.Cache
	preload    atomic.Bool
	paused     atomic.Bool
	posterWake chan struct{}
	discovery  *discovery
	imageSlots chan struct{}
	logoSlots  chan struct{}
	bgSlots    chan struct{}
	locks      itemLocks
	retired    map[string]*playbackSession
	db         *store.Store
	order      list.List
	images     map[string]imageSession

	logoMu      sync.Mutex
	logoFlights map[string]*logoFlight

	imageCtx    context.Context
	imageCancel context.CancelFunc
	mu          sync.Mutex
	sessions    map[string]*playbackSession
	listener    net.Listener
	capped      *cappedListener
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
	capped := &cappedListener{Listener: l, slots: make(chan struct{}, 28), done: make(chan struct{})}
	p := &player{
		posters:     posters.New(dir),
		posterWake:  make(chan struct{}, 1),
		imageSlots:  make(chan struct{}, 10),
		logoSlots:   make(chan struct{}, 4),
		bgSlots:     make(chan struct{}, 1),
		db:          db,
		listener:    l,
		capped:      capped,
		sessions:    map[string]*playbackSession{},
		images:      map[string]imageSession{},
		logoFlights: map[string]*logoFlight{},
		imageCtx:    imageCtx,
		imageCancel: imageCancel,
	}
	p.preload.Store(os.Getenv("CINEBRIDGE_PREFETCH_POSTERS") == "1")
	p.server = &http.Server{Handler: http.HandlerFunc(p.serveHTTP), IdleTimeout: 4 * time.Second, ReadHeaderTimeout: 5 * time.Second}
	go p.server.Serve(capped)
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
func imageIDFor(api imageSource, scope, server, path string) string {
	if scope == "" || server == "" || path == "" {
		return ""
	}
	if api != nil {
		if !api.ValidImagePath(path) {
			return ""
		}
	} else if strings.Contains(path, "..") || strings.ContainsAny(path, "\r\n\x00") || (!strings.HasPrefix(path, "/") && !strings.HasPrefix(path, "https://")) {
		return ""
	}
	// Scope is a fresh random secret on every login. The image path includes
	// its revision. Do not expose either value or any server token.
	mac := hmac.New(sha256.New, []byte(scope))
	mac.Write([]byte(server + "\x00" + path))
	return fmt.Sprintf("%x", mac.Sum(nil)[:16])
}
func imageID(scope, server, path string) string {
	return imageIDFor(nil, scope, server, path)
}
func (p *player) image(scope string, api imageSource, s media.Server, path string) string {
	return p.imageKind(scope, api, s, path, media.ImageOther)
}
func (p *player) imageKind(scope string, api imageSource, s media.Server, path string, kind media.ImageKind) string {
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
	p.images[id] = imageSession{scope: scope, node: node, server: s, api: api, path: path, kind: kind, expires: time.Now().Add(24 * time.Hour), ctx: p.imageCtx}
	return "http://" + p.listener.Addr().String() + "/image/" + id
}

// decoratePage proxies all artwork paths on a page using a single batched
// ClearLogo lookup instead of per-item N+1 SQLite queries.
func (p *player) decoratePage(ctx context.Context, scope string, api imageSource, s media.Server, page *media.Page) {
	if page == nil {
		return
	}
	var parentKeys []string
	if p.db != nil {
		for i := range page.Items {
			it := &page.Items[i]
			if it.ClearLogo != "" {
				continue
			}
			if it.Type == "episode" && it.GrandparentRatingKey != "" {
				parentKeys = append(parentKeys, it.GrandparentRatingKey)
			} else if it.Type == "season" && it.ParentRatingKey != "" {
				parentKeys = append(parentKeys, it.ParentRatingKey)
			}
		}
	}
	var logos map[string]string
	if len(parentKeys) > 0 && p.db != nil {
		logos, _ = p.db.ClearLogos(ctx, scope, s.ClientIdentifier, parentKeys)
	}
	for i := range page.Items {
		item := &page.Items[i]
		if item.ClearLogo == "" && len(logos) > 0 {
			parentKey := ""
			if item.Type == "episode" {
				parentKey = item.GrandparentRatingKey
			} else if item.Type == "season" {
				parentKey = item.ParentRatingKey
			}
			if parentKey != "" {
				item.ClearLogo = logos[parentKey]
			}
		}
		item.Thumb = p.imageKind(scope, api, s, item.Thumb, media.ImagePoster)
		item.ClearLogo = p.logoURL(scope, api, s, item.ClearLogo)
		item.Composite = p.imageKind(scope, api, s, item.Composite, media.ImagePoster)
		item.Art = p.imageKind(scope, api, s, item.Art, media.ImageBackdrop)
		item.ParentThumb = p.imageKind(scope, api, s, item.ParentThumb, media.ImagePoster)
		item.GrandparentThumb = p.imageKind(scope, api, s, item.GrandparentThumb, media.ImagePoster)
		item.ParentArt = p.imageKind(scope, api, s, item.ParentArt, media.ImageBackdrop)
		item.GrandparentArt = p.imageKind(scope, api, s, item.GrandparentArt, media.ImageBackdrop)
		for _, group := range item.CreditGroups() {
			for j := range group {
				group[j].Thumb = p.imageKind(scope, api, s, group[j].Thumb, media.ImageCast)
			}
		}
	}
	for i := range page.People {
		page.People[i].Thumb = p.imageKind(scope, api, s, page.People[i].Thumb, media.ImageCast)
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
		// Avoid starving /play/ and /subtitle/ behind idle image keep-alives during fast scroll.
		if p.capped != nil && p.capped.busy() {
			w.Header().Set("Connection", "close")
		}
		if image.kind == media.ImageLogo {
			diskPath := p.posters.LogoFile(image.scope, image.server.ClientIdentifier, id)
			if diskPath == "" {
				diskPath = p.posters.LogoPath(image.scope, image.server.ClientIdentifier, id)
			}
			if file, err := os.Open(diskPath); err == nil {
				defer file.Close()
				if info, e := file.Stat(); e == nil && info.Mode().IsRegular() && info.Size() > 0 {
					var head [512]byte
					n, _ := file.Read(head[:])
					_, _ = file.Seek(0, io.SeekStart)
					w.Header().Set("Content-Type", http.DetectContentType(head[:n]))
					w.Header().Set("X-Content-Type-Options", "nosniff")
					w.Header().Set("Cache-Control", "private, max-age=86400")
					http.ServeContent(w, r, filepath.Base(diskPath), info.ModTime(), file)
					return
				}
			}
			if r.Method == "GET" {
				if warmed := p.warmLogo(ctx, image.scope, image.api, image.server, image.path); warmed != "" {
					if file, err := os.Open(warmed); err == nil {
						defer file.Close()
						if info, e := file.Stat(); e == nil && info.Mode().IsRegular() && info.Size() > 0 {
							var head [512]byte
							n, _ := file.Read(head[:])
							_, _ = file.Seek(0, io.SeekStart)
							w.Header().Set("Content-Type", http.DetectContentType(head[:n]))
							w.Header().Set("X-Content-Type-Options", "nosniff")
							w.Header().Set("Cache-Control", "private, max-age=86400")
							http.ServeContent(w, r, filepath.Base(warmed), info.ModTime(), file)
							return
						}
					}
				}
				if ctx.Err() != nil {
					if r.Context().Err() == nil {
						http.Error(w, "image cancelled", http.StatusServiceUnavailable)
					}
					return
				}
			}
			select {
			case p.logoSlots <- struct{}{}:
				defer func() { <-p.logoSlots }()
			case <-ctx.Done():
				if r.Context().Err() == nil {
					http.Error(w, "image cancelled", http.StatusServiceUnavailable)
				}
				return
			}
			res, err := image.api.OpenImage(ctx, image.server, image.path, r.Method)
			if err != nil {
				http.Error(w, "image unavailable", 502)
				return
			}
			defer res.Body.Close()
			if r.Method == "GET" && res.StatusCode == 200 {
				data, readErr := io.ReadAll(io.LimitReader(res.Body, (2<<20)+1))
				if readErr != nil {
					http.Error(w, "image unavailable", 502)
					return
				}
				for _, key := range []string{"Content-Type", "ETag", "Last-Modified"} {
					if value := res.Header.Get(key); value != "" {
						w.Header().Set(key, value)
					}
				}
				w.Header().Set("X-Content-Type-Options", "nosniff")
				w.Header().Set("Cache-Control", "private, max-age=86400")
				if len(data) > 0 && len(data) <= 2<<20 {
					w.Header().Set("Content-Length", strconv.Itoa(len(data)))
					w.WriteHeader(200)
					_, _ = w.Write(data)
					_, _ = p.posters.SaveLogo(image.scope, image.server.ClientIdentifier, id, data)
					return
				}
				w.WriteHeader(200)
				if len(data) > 0 {
					_, _ = w.Write(data)
				}
				_, _ = io.Copy(w, res.Body)
				return
			}
			for _, key := range []string{"Content-Type", "Content-Length", "ETag", "Last-Modified"} {
				if value := res.Header.Get(key); value != "" {
					w.Header().Set(key, value)
				}
			}
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Cache-Control", "private, max-age=86400")
			w.WriteHeader(res.StatusCode)
			return
		}
		if image.kind == media.ImagePoster || image.kind == media.ImageOther {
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
			if r.Context().Err() == nil {
				http.Error(w, "image cancelled", http.StatusServiceUnavailable)
			}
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
	if errors.Is(err, os.ErrNotExist) {
		return map[string]any{"status": "login"}
	}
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
			if errors.Is(e, store.ErrMissing) {
				return map[string]any{"status": "invalid"}
			}
			if e != nil {
				return map[string]any{"status": "storage_error"}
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
	statusFor := func(err error) string {
		if errors.Is(err, media.ErrUnauthorized) {
			return "reauth"
		}
		if errors.Is(err, media.ErrUnsupported) {
			return "unsupported"
		}
		return "unavailable"
	}
	if request.Action == "rating_set" {
		if len(request.Args) != 3 || !media.ValidKey(request.Args[1]) {
			return map[string]any{"status": "invalid"}
		}
		rating, e := strconv.Atoi(request.Args[2])
		if e != nil || rating < -1 || rating > 10 {
			return map[string]any{"status": "invalid"}
		}
		api, srv, e := p.selectedServer(ctx, s, request.Args[0])
		if e != nil {
			return map[string]any{"status": statusFor(e)}
		}
		if e = api.SetRating(ctx, srv, request.Args[1], rating); e != nil {
			return map[string]any{"status": statusFor(e)}
		}
		if p.db.UpdateUserRating(ctx, s.Scope, s.LastServer, request.Args[1], rating) != nil {
			return map[string]any{"status": "saved_cache_error"}
		}
		return map[string]any{"status": "ok"}
	}
	if request.Action == "watch_mark" {
		if len(request.Args) != 3 || !media.ValidKey(request.Args[1]) || (request.Args[2] != "watched" && request.Args[2] != "unwatched") {
			return map[string]any{"status": "invalid"}
		}
		api, srv, e := p.selectedServer(ctx, s, request.Args[0])
		if e != nil {
			return map[string]any{"status": statusFor(e)}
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
			return map[string]any{"status": statusFor(e)}
		}
		item, e := api.ItemDetails(ctx, srv, request.Args[1])
		if e != nil || p.db.UpdateWatchState(ctx, s.Scope, s.LastServer, item.RatingKey, progress.Snapshot{Offset: item.ViewOffset, Count: item.ViewCount, LastViewed: item.LastViewedAt}) != nil {
			return map[string]any{"status": "saved_cache_error"}
		}
		return map[string]any{"status": "ok"}
	}
	if request.Action == "detail_bundle" {
		return p.detailBundle(ctx, dir, s, request.Args)
	}
	if request.Action == "detail_local" {
		return p.detailLocal(ctx, dir, s, request.Args)
	}
	if request.Action == "detail_enrich" {
		return p.detailEnrich(ctx, dir, s, request.Args)
	}
	if request.Action == "item_details" {
		if len(request.Args) != 2 || !media.ValidKey(request.Args[1]) {
			return map[string]any{"status": "invalid"}
		}
		if s.Token != "" && request.Args[0] == s.LastServer {
			if item, e := p.db.Item(ctx, s.Scope, s.LastServer, request.Args[1]); e == nil {
				prov, perr := openProvider(s)
				if perr != nil {
					return map[string]any{"status": "corrupt_session"}
				}
				page := media.Page{Items: []media.Item{item}}
				p.decoratePage(ctx, s.Scope, p.artwork(dir, s, prov), media.Server{Provider: s.providerKind(), ClientIdentifier: s.LastServer}, &page)
				return map[string]any{"status": "item_details", "item": page.Items[0]}
			} else if e != store.ErrMissing {
				return map[string]any{"status": "storage_error"}
			}
		}
		api, srv, e := p.selectedServer(ctx, s, request.Args[0])
		if e != nil {
			return map[string]any{"status": statusFor(e)}
		}
		item, e := api.ItemDetails(ctx, srv, request.Args[1])
		if e != nil {
			return map[string]any{"status": statusFor(e)}
		}
		page := media.Page{Items: []media.Item{item}}
		p.decoratePage(ctx, s.Scope, api, srv, &page)
		return map[string]any{"status": "item_details", "item": page.Items[0]}
	}
	if request.Action == "play_options" {
		if len(request.Args) != 2 || !media.ValidKey(request.Args[1]) {
			return view{Status: "invalid"}
		}
		api, srv, e := p.selectedServer(ctx, s, request.Args[0])
		if e != nil {
			return view{Status: statusFor(e)}
		}
		d, e := api.PlaybackDetails(ctx, srv, request.Args[1])
		if e != nil {
			return view{Status: statusFor(e)}
		}
		logo := d.ClearLogo
		if logo == "" && d.Type == "episode" && d.GrandparentRatingKey != "" {
			foundInDB := false
			if p.db != nil {
				logos, dbErr := p.db.ClearLogos(ctx, s.Scope, s.LastServer, []string{d.GrandparentRatingKey})
				if dbErr != nil {
					return view{Status: "storage_error"}
				}
				if l := logos[d.GrandparentRatingKey]; l != "" {
					foundInDB = true
					logo = l
				}
			}
			if !foundInDB {
				if parent, err := api.ItemDetails(ctx, srv, d.GrandparentRatingKey); err == nil {
					logo = parent.ClearLogo
					if p.db != nil && parent.RatingKey != "" {
						_ = p.db.SaveCredits(ctx, s.Scope, s.LastServer, []media.Item{parent})
					}
				}
			}
		}
		out := map[string]any{"status": "play_options", "versions": d.Versions}
		if len(d.Markers) > 0 {
			out["markers"] = d.Markers
		}
		if len(d.Extras) > 0 {
			out["extras"] = d.Extras
		}
		if proxied := p.logoURL(s.Scope, api, srv, logo); proxied != "" {
			out["clearLogo"] = proxied
		}
		return out
	}
	if request.Action == "play_prepare" {
		if (len(request.Args) != 2 && len(request.Args) != 3) || !media.ValidKey(request.Args[1]) {
			return map[string]any{"status": "invalid"}
		}
		version := ""
		if len(request.Args) == 3 {
			version = request.Args[2]
			if !media.ValidKey(version) {
				return map[string]any{"status": "invalid"}
			}
		}
		api, srv, e := p.selectedServer(ctx, s, request.Args[0])
		if e != nil {
			return map[string]any{"status": statusFor(e)}
		}
		details, part, subtitles, e := api.SelectPlayback(ctx, srv, request.Args[1], version)
		if e != nil {
			return map[string]any{"status": statusFor(e)}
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
		chosenVersion := version
		if chosenVersion == "" && len(details.Versions) == 1 {
			chosenVersion = details.Versions[0].ID
			streams = details.Versions[0].Streams
		} else {
			for _, v := range details.Versions {
				if v.ID == chosenVersion {
					streams = v.Streams
					break
				}
			}
		}
		reply := map[string]any{
			"streams":   streams,
			"version":   chosenVersion,
			"status":    "prepared",
			"id":        id,
			"url":       endpoint,
			"duration":  details.Duration,
			"offset":    details.ViewOffset,
			"subtitles": subtitleURLs,
		}
		if len(details.Markers) > 0 {
			reply["markers"] = details.Markers
		}
		// Resolve next episode from local SQLite for the Up Next overlay card.
		if p.db != nil && details.Type == "episode" && details.GrandparentRatingKey != "" && details.ParentIndex != nil && details.Index != nil {
			if nextEp, ne := p.db.NextEpisode(ctx, s.Scope, s.LastServer, details.GrandparentRatingKey, *details.ParentIndex, *details.Index); ne == nil {
				np := media.Page{Items: []media.Item{nextEp}}
				p.decoratePage(ctx, s.Scope, api, srv, &np)
				reply["nextEpisode"] = np.Items[0]
			}
		}
		return reply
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
			if p.db.Conflict(context.Background(), record.ID) != nil {
				return map[string]any{"status": "storage_error"}
			}
			return map[string]any{"status": "conflict"}
		}
		if e = ps.api.Timeline(ctx, ps.server, ps.key, pending.State, pending.Offset, pending.Duration); e != nil {
			if p.db.Conflict(context.Background(), record.ID) != nil {
				return map[string]any{"status": "storage_error"}
			}
			return map[string]any{"status": "conflict"}
		}
		remote, e = ps.api.PlaybackDetails(ctx, ps.server, ps.key)
		if e != nil {
			if p.db.Conflict(context.Background(), record.ID) != nil {
				return map[string]any{"status": "storage_error"}
			}
			return map[string]any{"status": "conflict"}
		}
		ps.base = progress.Snapshot{Offset: remote.ViewOffset, Count: remote.ViewCount, LastViewed: remote.LastViewedAt}
		// Timeline already committed on Plex; use a short bounded finalize context so
		// client disconnect doesn't leave a committed update un-acked as a false conflict.
		finCtx, finCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer finCancel()
		if e = p.db.UpdateWatchState(finCtx, ps.scope, ps.server.ClientIdentifier, ps.key, ps.base); e != nil {
			return map[string]any{"status": "storage_error"}
		}
		if e = p.db.Ack(finCtx, record.ID, pending.Seq); e != nil {
			return map[string]any{"status": "storage_error"}
		}
		return map[string]any{"status": "ok"}
	}
	if request.Action == "progress_compare" {
		if len(request.Args) != 1 {
			return map[string]any{"status": "invalid"}
		}
		r, e := p.db.Pending(ctx, request.Args[0])
		if errors.Is(e, store.ErrMissing) {
			return map[string]any{"status": "invalid"}
		}
		if e != nil {
			return map[string]any{"status": "storage_error"}
		}
		if r.Scope != s.Scope || r.Server != s.LastServer {
			return map[string]any{"status": "invalid"}
		}
		api, srv, e := p.selectedServer(ctx, s, r.Server)
		if e != nil {
			return map[string]any{"status": statusFor(e)}
		}
		info, e := api.PlaybackDetails(ctx, srv, r.Key)
		if e != nil {
			return map[string]any{"status": statusFor(e)}
		}
		return map[string]any{"status": "progress_compare", "revision": comparisonID(r, info), "title": info.Title, "local": r.Offset, "remote": info.ViewOffset, "remoteWatched": info.ViewCount > 0}
	}
	if request.Action == "progress_resolve" {
		if len(request.Args) != 3 {
			return map[string]any{"status": "invalid"}
		}
		r, e := p.db.Pending(ctx, request.Args[0])
		if errors.Is(e, store.ErrMissing) {
			return map[string]any{"status": "invalid"}
		}
		if e != nil {
			return map[string]any{"status": "storage_error"}
		}
		if r.Scope != s.Scope || r.Server != s.LastServer {
			return map[string]any{"status": "invalid"}
		}
		api, srv, e := p.selectedServer(ctx, s, r.Server)
		if e != nil {
			return map[string]any{"status": statusFor(e)}
		}
		info, e := api.PlaybackDetails(ctx, srv, r.Key)
		if e != nil {
			return map[string]any{"status": statusFor(e)}
		}
		if comparisonID(r, info) != request.Args[2] || p.playingItem(r.Scope, r.Server, r.Key) {
			return map[string]any{"status": "changed"}
		}
		switch request.Args[1] {
		case "remote":
			if p.db.Ack(ctx, r.ID, r.Seq) != nil {
				return map[string]any{"status": "storage_error"}
			}
			if p.db.UpdateWatchState(ctx, r.Scope, r.Server, r.Key, progress.Snapshot{Offset: info.ViewOffset, Count: info.ViewCount, LastViewed: info.LastViewedAt}) != nil {
				return map[string]any{"status": "storage_error"}
			}
		case "local":
			if e = api.Timeline(ctx, srv, r.Key, "stopped", r.Offset, r.Duration); e != nil {
				return map[string]any{"status": statusFor(e)}
			}
			if p.db.Ack(ctx, r.ID, r.Seq) != nil {
				return map[string]any{"status": "storage_error"}
			}
			if fresh, fe := api.PlaybackDetails(ctx, srv, r.Key); fe == nil {
				if p.db.UpdateWatchState(ctx, r.Scope, r.Server, r.Key, progress.Snapshot{Offset: fresh.ViewOffset, Count: fresh.ViewCount, LastViewed: fresh.LastViewedAt}) != nil {
					return map[string]any{"status": "storage_error"}
				}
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
